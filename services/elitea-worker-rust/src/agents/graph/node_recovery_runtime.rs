//! Attempt dispatch follows a fenced durable Started append.

use std::collections::BTreeMap;
use std::sync::Arc;

use adk_rust::graph::{Checkpoint, GraphError, Node, NodeContext, NodeOutput, State};
use async_trait::async_trait;
use ring::digest;
use serde::{Deserialize, Serialize};
use serde_json::Value;

use super::node_recovery::codec;
use super::node_recovery::{
    NodeAttemptLedger, NodeAttemptPhase, NodeFailure, NodeFailureClass, NodeRecoveryPolicy,
    RecoveryDecision, ReplaySafety,
};
use super::parallel::ParallelCheckpointAppender;
use crate::state::StateWriterLease;

const JOURNAL_KEY: &str = "elitea.pipeline.node-attempt-journal.v1";
const MAX_RESULT_BYTES: usize = 1024 * 1024;

#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct NodeAttemptActivation {
    pub(crate) root_thread_id: String,
    pub(crate) node_id: String,
    pub(crate) step: u64,
    pub(crate) node_digest: [u8; 32],
    pub(crate) input_digest: [u8; 32],
    /// The saved child visit this node runs in (FU-248), from the state the
    /// Agent node handed the child; `None` on the run root.
    pub(crate) visit: Option<[u8; 32]>,
}

impl NodeAttemptActivation {
    pub(crate) fn from_context(
        node: &str,
        node_digest: [u8; 32],
        context: &NodeContext,
    ) -> Result<Self, GraphError> {
        if !super::yaml::valid_graph_id(node)
            || context.config.thread_id.is_empty()
            || context.config.thread_id.len() > 1024
        {
            return Err(recovery_error("pipeline.node_recovery.invalid_activation"));
        }
        let input = serde_json::to_value(&context.state)
            .map_err(|_| recovery_error("pipeline.node_recovery.invalid_input"))?;
        let bytes = serde_json::to_vec(&input)
            .map_err(|_| recovery_error("pipeline.node_recovery.invalid_input"))?;
        if bytes.len() > 8 * 1024 * 1024 {
            return Err(recovery_error("pipeline.node_recovery.input_limit"));
        }
        Ok(Self {
            root_thread_id: context.config.thread_id.clone(),
            node_id: node.to_owned(),
            step: u64::try_from(context.step)
                .map_err(|_| recovery_error("pipeline.node_recovery.invalid_activation"))?,
            node_digest,
            input_digest: sha256(&bytes),
            visit: visit_from_state(&context.state)?,
        })
    }
}

/// The visit the Agent node stamped into a saved child's state: exactly 64
/// lowercase hex digits, or absent. Anything else is a broken activation.
fn visit_from_state(state: &adk_rust::graph::State) -> Result<Option<[u8; 32]>, GraphError> {
    let invalid = || recovery_error("pipeline.node_recovery.invalid_activation");
    match state.get(super::application::APPLICATION_VISIT_STATE_KEY) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(hex)) if hex.len() == 64 => {
            let mut visit = [0; 32];
            for (index, byte) in visit.iter_mut().enumerate() {
                let pair = hex.get(index * 2..index * 2 + 2).ok_or_else(invalid)?;
                if pair
                    .bytes()
                    .any(|digit| !matches!(digit, b'0'..=b'9' | b'a'..=b'f'))
                {
                    return Err(invalid());
                }
                *byte = u8::from_str_radix(pair, 16).map_err(|_| invalid())?;
            }
            Ok(Some(visit))
        }
        Some(_) => Err(invalid()),
    }
}

/// Only the journal owner creates this value after a durable Started record.
pub(crate) struct NodeAttemptAuthority {
    node_id: String,
    node_digest: [u8; 32],
    step: u64,
    attempt: u16,
    activation: [u8; 32],
    dispatch_activation: [u8; 32],
    recovering_started: bool,
    recovery_receipt_sha256: Option<[u8; 32]>,
}

impl NodeAttemptAuthority {
    fn committed(
        activation: &NodeAttemptActivation,
        scoped_activation: [u8; 32],
        attempt: u16,
        recovering_started: bool,
    ) -> Self {
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(b"elitea.pipeline.node-attempt-dispatch.v1\0");
        hash.update(&scoped_activation);
        hash.update(&attempt.to_be_bytes());
        Self {
            node_id: activation.node_id.clone(),
            node_digest: activation.node_digest,
            step: activation.step,
            attempt,
            activation: scoped_activation,
            dispatch_activation: finish(hash),
            recovering_started,
            recovery_receipt_sha256: None,
        }
    }
    pub(crate) fn matches(&self, node: &str, digest: [u8; 32], step: usize) -> bool {
        self.node_id == node
            && self.node_digest == digest
            && u64::try_from(step).ok() == Some(self.step)
            && self.attempt > 0
    }
    pub(crate) const fn dispatch_activation(&self) -> [u8; 32] {
        self.dispatch_activation
    }
    pub(crate) const fn recovering_started(&self) -> bool {
        self.recovering_started
    }
    pub(crate) const fn logical_activation(&self) -> [u8; 32] {
        self.activation
    }
    pub(crate) const fn node_digest(&self) -> [u8; 32] {
        self.node_digest
    }
    pub(crate) const fn attempt(&self) -> u16 {
        self.attempt
    }
    pub(crate) const fn recovery_receipt_sha256(&self) -> Option<[u8; 32]> {
        self.recovery_receipt_sha256
    }

    #[cfg(test)]
    pub(super) fn for_test_owner_projection(
        activation: &NodeAttemptActivation,
        scoped_activation: [u8; 32],
        attempt: u16,
        dispatch_activation: [u8; 32],
        receipt_sha256: [u8; 32],
    ) -> Self {
        Self {
            node_id: activation.node_id.clone(),
            node_digest: activation.node_digest,
            step: activation.step,
            attempt,
            activation: scoped_activation,
            dispatch_activation,
            recovering_started: true,
            recovery_receipt_sha256: Some(receipt_sha256),
        }
    }
}

/// Ephemeral safe diagnostics do not change the durable replay contract.
pub(crate) struct NodeAttemptReportedFailure {
    pub(crate) failure: NodeFailure,
    pub(crate) terminal_code: Option<&'static str>,
    pub(crate) failure_detail: Option<String>,
    /// Optional server `Retry-After` hint in milliseconds (5b-2). Honored
    /// within the policy's retry cap (`MAX_BACKOFF_MS`) and execution deadline.
    pub(crate) retry_after_ms: Option<u64>,
}

impl From<NodeFailure> for NodeAttemptReportedFailure {
    fn from(failure: NodeFailure) -> Self {
        Self {
            failure,
            terminal_code: None,
            failure_detail: None,
            retry_after_ms: None,
        }
    }
}

#[async_trait]
pub(crate) trait NodeAttemptBody: Node {
    /// Only the migration of an omitted stop policy may retain this identity.
    /// Explicit retry policies cannot inherit an old uncertain effect.
    fn legacy_dispatch_identity(&self, _: &NodeContext) -> Result<Option<[u8; 32]>, GraphError> {
        Ok(None)
    }
    /// Reuse the same authority to reconcile an interrupted attempt.
    async fn execute_attempt(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
    ) -> Result<NodeOutput, NodeFailure>;

    /// Preserve an optional safe cause until the failure append commits.
    async fn execute_attempt_reported(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
    ) -> Result<NodeOutput, NodeAttemptReportedFailure> {
        self.execute_attempt(context, authority)
            .await
            .map_err(Into::into)
    }

    /// Report only an already committed terminal stop. Pauses and retries retain control.
    async fn report_terminal_failure(
        &self,
        _: &NodeContext,
        _: &NodeAttemptAuthority,
        _: &'static str,
    ) -> Result<(), GraphError> {
        Ok(())
    }

    /// As [`Self::report_terminal_failure`], also given the committed
    /// failure's class (a finite, data-free enum) for the operator line (B2).
    async fn report_terminal_failure_classified(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
        code: &'static str,
        _class: NodeFailureClass,
    ) -> Result<(), GraphError> {
        self.report_terminal_failure(context, authority, code).await
    }

    /// Project a validated terminal class. Never execute, reconcile, or change authority.
    async fn report_restored_terminal_failure(
        &self,
        _: &NodeContext,
        _: NodeFailureClass,
    ) -> Result<(), GraphError> {
        Ok(())
    }

    /// Persist bounded failure detail strictly after a claim-fenced,
    /// non-continued terminal stop commits (SEC-5B1B-01 / #2240).
    async fn record_terminal_failure_detail(&self, _code: &'static str, _: Option<&str>) {}

    /// Remaining run-deadline budget and required attempt window for retry
    /// clamping (`record_failure_within`, PLAN §3.3). Returns
    /// `Some((remaining_ms, required_ms))` when a run deadline is bound.
    fn retry_deadline_budget(&self) -> Option<(u64, u64)> {
        None
    }

    /// Optional typed `GraphError` returned after a committed, non-continued
    /// terminal stop (e.g., FU-343 `model_gateway.*` code preservation for LLM).
    fn terminal_stop_graph_error(
        &self,
        _: &'static str,
        _: NodeFailureClass,
    ) -> Option<GraphError> {
        None
    }

    /// Optional typed `GraphError` returned when restoring a committed terminal
    /// stop from the journal (SEC-5B2-05: preserves FU-343 `model_gateway.*`
    /// classes across process replacement).
    fn restored_stop_graph_error(&self, _: NodeFailureClass) -> Option<GraphError> {
        None
    }
}

/// Read-only owning projection. It must never invoke an external operation.
pub(crate) trait NodeResultRecovery: Node {
    fn verify_no_effect_receipt(
        &self,
        _: &NodeContext,
        _: &NodeAttemptAuthority,
        _: &super::node_recovery_owner::NodeRecoveryOwnerProof,
        _: &[u8],
    ) -> Result<(), NodeFailure> {
        Err(NodeFailure::new(
            NodeFailureClass::AuthorizationDenied,
            super::node_recovery::ReplaySafety::NoExternalEffect,
        ))
    }
    fn project_committed_result(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
        proof: &super::node_recovery_owner::NodeRecoveryOwnerProof,
        receipt_wire: &[u8],
    ) -> Result<NodeOutput, NodeFailure>;
}

#[async_trait]
pub(crate) trait NodeRecoveryFactory: Send + Sync {
    async fn open(
        &self,
        activation: &NodeAttemptActivation,
        policy: &NodeRecoveryPolicy,
    ) -> Result<NodeAttemptJournal, GraphError>;
}

/// Lends a claim-fenced [`NodeRecoveryFactory`] scoped to one non-member
/// agent's saved-pipeline tool call (FU-358).
///
/// The returned factory opens node-attempt journals only for `call_thread` and
/// its statically admitted subgraph descendants, always requires a non-empty
/// visit, and fences every open and write against the run's current claim
/// writer row and live lease.
pub(crate) trait PipelineToolJournalAuthority: Send + Sync {
    fn for_pipeline_tool_call(
        &self,
        call_thread: String,
        admitted_descendants: std::collections::BTreeSet<String>,
    ) -> Result<Arc<dyn NodeRecoveryFactory>, GraphError>;
}

#[async_trait]
pub(crate) trait NodeRecoveryOperatorAuthorizer: Send + Sync {
    /// Authenticate the server-owned action and exact current receipt/fence.
    /// Business state and browser fields alone are never operator authority.
    async fn authorize_retry(
        &self,
        receipt: &super::node_recovery_receipt::NodeRecoveryRequiredReceipt,
        request: &super::node_recovery::OperatorRetryRequest,
    ) -> Result<(), GraphError>;
}

#[async_trait]
pub(crate) trait NodeRecoveryOwnerAuthorizer: Send + Sync {
    async fn authorize_verified_no_effect(
        &self,
        _: &super::node_recovery_receipt::NodeRecoveryRequiredReceipt,
        _: &super::node_recovery::OperatorRetryRequest,
        _: &super::node_recovery_owner::NodeRecoveryOwnerProof,
    ) -> Result<(), GraphError> {
        Err(recovery_error(
            "pipeline.node_recovery.no_effect_authority_missing",
        ))
    }
    async fn authorize_committed_result(
        &self,
        receipt: &super::node_recovery_receipt::NodeRecoveryRequiredReceipt,
        request: &super::node_recovery::OperatorRetryRequest,
        proof: &super::node_recovery_owner::NodeRecoveryOwnerProof,
    ) -> Result<(), GraphError>;
}

#[derive(Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct JournalRecord {
    schema: String,
    ledger: Value,
    // Output remains private checkpoint data. Never log this record.
    completed_updates: Option<BTreeMap<String, Value>>,
}

pub(crate) struct NodeAttemptJournal {
    checkpoints: Arc<dyn ParallelCheckpointAppender>,
    lease: Arc<dyn StateWriterLease>,
    thread_id: String,
    activation_id: [u8; 32],
    policy: NodeRecoveryPolicy,
}

pub(crate) struct NodeJournalSnapshot {
    checkpoint: Option<Checkpoint>,
    ledger: NodeAttemptLedger,
    updates: Option<BTreeMap<String, Value>>,
}

#[cfg(test)]
impl NodeJournalSnapshot {
    pub(super) const fn ledger_for_tests(&self) -> &NodeAttemptLedger {
        &self.ledger
    }
    pub(super) const fn updates_for_tests(&self) -> Option<&BTreeMap<String, Value>> {
        self.updates.as_ref()
    }
}

impl NodeAttemptJournal {
    /// Apply one exact owner tombstone. This grants no attempt execution.
    #[allow(
        clippy::too_many_arguments,
        reason = "Keep the existing authenticated identity fields explicit."
    )]
    #[allow(
        clippy::too_many_lines,
        reason = "Keep ordered authority checks and durable phases in one owner operation."
    )]
    pub(crate) async fn reconcile_verified_no_effect(
        &self,
        activation: &NodeAttemptActivation,
        context: &NodeContext,
        request: super::node_recovery::OperatorRetryRequest,
        proof: &super::node_recovery_owner::NodeRecoveryOwnerProof,
        owner_wire: &[u8],
        projector: &dyn NodeResultRecovery,
        authorizer: &dyn NodeRecoveryOwnerAuthorizer,
        now_ms: u64,
    ) -> Result<AppliedNodeRecoveryAction, GraphError> {
        self.ensure_current()?;
        if *activation
            != NodeAttemptActivation::from_context(
                &activation.node_id,
                activation.node_digest,
                context,
            )?
        {
            return Err(recovery_error(
                "pipeline.node_recovery.result_context_mismatch",
            ));
        }
        let snapshot = self.load().await?;
        let prior = codec::at_revision(&snapshot.ledger, request.expected_revision)
            .map_err(policy_error)?;
        let receipt = super::node_recovery_receipt::NodeRecoveryRequiredReceipt::from_ledger(
            activation, &prior,
        )
        .ok_or_else(|| recovery_error("pipeline.node_recovery.no_effect_denied"))?;
        if request.activation_id != self.activation_id
            || !receipt.matches(activation, &prior)
            || proof.kind
                != super::node_recovery_owner::NodeRecoveryOwnerProofKind::VerifiedNoEffect
            || !proof.validates(&proof.execution_id, proof.generation, &receipt)
            || !proof.matches_owner_receipt_bytes(owner_wire)
        {
            return Err(recovery_error("pipeline.node_recovery.no_effect_denied"));
        }
        authorizer
            .authorize_verified_no_effect(&receipt, &request, proof)
            .await?;
        self.ensure_current()?;
        let mut authority =
            NodeAttemptAuthority::committed(activation, self.activation_id, receipt.attempt, true);
        authority.recovery_receipt_sha256 = Some(recovery_receipt_hash(&receipt)?);
        projector
            .verify_no_effect_receipt(context, &authority, proof, owner_wire)
            .map_err(|_| recovery_error("pipeline.node_recovery.no_effect_invalid"))?;
        let effect = parse_hex_id(&proof.effect_id)?;
        let owner_hash = parse_hex_id(&proof.owner_receipt_sha256)?;
        let applied = if snapshot.ledger.revision() == request.expected_revision {
            let next = snapshot
                .ledger
                .reconcile_verified_no_effect(request, effect, owner_hash, now_ms)
                .map_err(policy_error)?;
            self.append(&snapshot, next, None).await?
        } else {
            if !codec::is_no_effect_replay(&snapshot.ledger, request, effect, owner_hash)
                .map_err(policy_error)?
            {
                return Err(recovery_error(
                    "pipeline.node_recovery.stale_operator_action",
                ));
            }
            snapshot
        };
        let mut result = AppliedNodeRecoveryAction::retry(request, applied.ledger.revision());
        match applied.ledger.phase() {
            NodeAttemptPhase::Failed(RecoveryDecision::Stop(
                super::node_recovery::StopReason::OperatorApprovalRequired,
            )) => {
                let continuation =
                    super::node_recovery_receipt::NodeRecoveryRequiredReceipt::from_ledger(
                        activation,
                        &applied.ledger,
                    )
                    .ok_or_else(|| {
                        recovery_error("pipeline.node_recovery.no_effect_continuation_invalid")
                    })?;
                if !continuation.validate() {
                    return Err(recovery_error(
                        "pipeline.node_recovery.no_effect_continuation_invalid",
                    ));
                }
                result.continuation_receipt = Some(continuation);
            }
            NodeAttemptPhase::Failed(RecoveryDecision::Stop(
                reason @ (super::node_recovery::StopReason::AttemptsExhausted
                | super::node_recovery::StopReason::ElapsedLimit
                | super::node_recovery::StopReason::NotRetryable
                | super::node_recovery::StopReason::RetryDisabled),
            )) => result.terminal_stop_reason = Some(reason),
            NodeAttemptPhase::Failed(RecoveryDecision::ErrorRoute { route_id, failed }) => {
                result.failure_route_continuation = Some(NodeRecoveryFailureRouteContinuation {
                    schema: "elitea.pipeline.node-recovery-failure-route.v1".into(),
                    route_id: hex_id(&route_id),
                    failed: NodeRecoveryFailureRouteFailure {
                        activation_id: hex_id(&failed.activation_id),
                        attempt: failed.attempt,
                        failure_class: failed.class,
                        stop_reason: failed.reason,
                    },
                });
            }
            _ => {
                return Err(recovery_error(
                    "pipeline.node_recovery.no_effect_continuation_invalid",
                ));
            }
        }
        Ok(result)
    }
    /// Owner-backed result restoration never dispatches another attempt.
    /// The owning node validates and projects exact immutable receipt bytes.
    #[allow(
        clippy::too_many_arguments,
        reason = "Keep the existing authenticated identity fields explicit."
    )]
    pub(crate) async fn resume_owner_result(
        &self,
        activation: &NodeAttemptActivation,
        context: &NodeContext,
        request: super::node_recovery::OperatorRetryRequest,
        proof: &super::node_recovery_owner::NodeRecoveryOwnerProof,
        receipt_wire: &[u8],
        projector: &dyn NodeResultRecovery,
        authorizer: &dyn NodeRecoveryOwnerAuthorizer,
        now_ms: u64,
    ) -> Result<AppliedNodeRecoveryAction, GraphError> {
        self.ensure_current()?;
        if *activation
            != NodeAttemptActivation::from_context(
                &activation.node_id,
                activation.node_digest,
                context,
            )?
        {
            return Err(recovery_error(
                "pipeline.node_recovery.result_context_mismatch",
            ));
        }
        let snapshot = self.load().await?;
        let prior = codec::at_revision(&snapshot.ledger, request.expected_revision)
            .map_err(policy_error)?;
        let receipt = super::node_recovery_receipt::NodeRecoveryRequiredReceipt::from_ledger(
            activation, &prior,
        )
        .ok_or_else(|| recovery_error("pipeline.node_recovery.owner_result_denied"))?;
        if request.activation_id != self.activation_id
            || !receipt.matches(activation, &prior)
            || proof.kind != super::node_recovery_owner::NodeRecoveryOwnerProofKind::CommittedResult
            || !proof.validates(&proof.execution_id, proof.generation, &receipt)
            || !proof.matches_result_bytes(receipt_wire)
        {
            return Err(recovery_error("pipeline.node_recovery.owner_result_denied"));
        }
        authorizer
            .authorize_committed_result(&receipt, &request, proof)
            .await?;
        self.ensure_current()?;
        let mut authority =
            NodeAttemptAuthority::committed(activation, self.activation_id, receipt.attempt, true);
        authority.recovery_receipt_sha256 = Some(recovery_receipt_hash(&receipt)?);
        let output = projector
            .project_committed_result(context, &authority, proof, receipt_wire)
            .map_err(|_| recovery_error("pipeline.node_recovery.owner_result_invalid"))?;
        if output.interrupt.is_some()
            || !output.events.is_empty()
            || output.goto.is_some()
            || output.goto_parent.is_some()
        {
            return Err(recovery_error("pipeline.node_recovery.unsupported_output"));
        }
        let updates = output.updates.into_iter().collect::<BTreeMap<_, _>>();
        let result_id = node_result_receipt(self.activation_id, &updates)?;
        let effect_id = parse_hex_id(&proof.effect_id)?;
        let owner_receipt_sha256 = parse_hex_id(&proof.owner_receipt_sha256)?;
        if snapshot.ledger.revision() != request.expected_revision {
            if codec::is_owner_result_replay(
                &snapshot.ledger,
                request,
                effect_id,
                owner_receipt_sha256,
                result_id,
            )
            .map_err(policy_error)?
                && snapshot.updates.as_ref() == Some(&updates)
            {
                return Ok(AppliedNodeRecoveryAction::retry(
                    request,
                    snapshot.ledger.revision(),
                ));
            }
            return Err(recovery_error(
                "pipeline.node_recovery.stale_operator_action",
            ));
        }
        let completed = snapshot
            .ledger
            .resume_owner_result(request, effect_id, owner_receipt_sha256, result_id, now_ms)
            .map_err(policy_error)?;
        let applied = self.append(&snapshot, completed, Some(updates)).await?;
        Ok(AppliedNodeRecoveryAction::retry(
            request,
            applied.ledger.revision(),
        ))
    }

    pub(crate) async fn verify_pending_receipt(
        &self,
        activation: &NodeAttemptActivation,
        receipt: &super::node_recovery_receipt::NodeRecoveryRequiredReceipt,
    ) -> Result<(), GraphError> {
        let snapshot = self.load().await?;
        if snapshot.ledger.revision() < receipt.journal_revision
            || snapshot.ledger.revision()
                > receipt
                    .journal_revision
                    .checked_add(1)
                    .ok_or_else(|| recovery_error("pipeline.node_recovery.invalid_revision"))?
        {
            return Err(recovery_error("pipeline.node_recovery.stale_receipt"));
        }
        let prior =
            codec::at_revision(&snapshot.ledger, receipt.journal_revision).map_err(policy_error)?;
        if !receipt.matches(activation, &prior) {
            return Err(recovery_error("pipeline.node_recovery.receipt_mismatch"));
        }
        Ok(())
    }

    pub(crate) async fn verify_applied_revision(&self, revision: u64) -> Result<(), GraphError> {
        let snapshot = self.load().await?;
        if snapshot.ledger.revision() != revision {
            return Err(recovery_error("pipeline.node_recovery.stale_receipt"));
        }
        Ok(())
    }

    pub(crate) fn bound(
        checkpoints: Arc<dyn ParallelCheckpointAppender>,
        lease: Arc<dyn StateWriterLease>,
        thread_id: String,
        activation_id: [u8; 32],
        policy: NodeRecoveryPolicy,
    ) -> Self {
        Self {
            checkpoints,
            lease,
            thread_id,
            activation_id,
            policy,
        }
    }
    fn ensure_current(&self) -> Result<(), GraphError> {
        self.lease
            .ensure_current()
            .map_err(|_| recovery_error("pipeline.node_recovery.writer_not_current"))
    }
    #[cfg(test)]
    pub(super) const fn activation_id_for_tests(&self) -> [u8; 32] {
        self.activation_id
    }
    #[cfg(test)]
    pub(super) async fn load_for_tests(&self) -> Result<NodeJournalSnapshot, GraphError> {
        self.load().await
    }
    #[cfg(test)]
    pub(super) async fn append_for_tests(
        &self,
        parent: &NodeJournalSnapshot,
        ledger: NodeAttemptLedger,
        updates: Option<BTreeMap<String, Value>>,
    ) -> Result<NodeJournalSnapshot, GraphError> {
        self.append(parent, ledger, updates).await
    }
    #[cfg(test)]
    pub(crate) async fn seed_operator_retry_pending_for_tests(
        &self,
        activation: &NodeAttemptActivation,
        now_ms: u64,
    ) -> Result<super::node_recovery_receipt::NodeRecoveryRequiredReceipt, GraphError> {
        let snapshot = self.load().await?;
        let started = snapshot
            .ledger
            .start_attempt(now_ms.saturating_sub(10))
            .map_err(policy_error)?;
        let snapshot = self.append(&snapshot, started, None).await?;
        let failed = snapshot
            .ledger
            .record_failure(
                NodeFailure::new(
                    NodeFailureClass::DependencyUnavailable,
                    ReplaySafety::NoExternalEffect,
                ),
                now_ms.saturating_sub(9),
            )
            .map_err(policy_error)?;
        let snapshot = self.append(&snapshot, failed, None).await?;
        super::node_recovery_receipt::NodeRecoveryRequiredReceipt::from_ledger(
            activation,
            &snapshot.ledger,
        )
        .ok_or_else(|| recovery_error("pipeline.node_recovery.operator_action_not_allowed"))
    }
    async fn load(&self) -> Result<NodeJournalSnapshot, GraphError> {
        self.ensure_current()?;
        let checkpoint = self.checkpoints.load(&self.thread_id).await?;
        let Some(checkpoint) = checkpoint else {
            return Ok(NodeJournalSnapshot {
                checkpoint: None,
                ledger: NodeAttemptLedger::new(self.activation_id, self.policy.clone())
                    .map_err(policy_error)?,
                updates: None,
            });
        };
        if checkpoint.thread_id != self.thread_id
            || !checkpoint.state.is_empty()
            || !checkpoint.pending_nodes.is_empty()
            || !checkpoint.attempts.is_empty()
            || !checkpoint.child_ledger.is_empty()
            || checkpoint.metadata.len() != 1
        {
            return Err(recovery_error("pipeline.node_recovery.corrupt_journal"));
        }
        let raw = checkpoint
            .metadata
            .get(JOURNAL_KEY)
            .ok_or_else(|| recovery_error("pipeline.node_recovery.corrupt_journal"))?;
        if serde_json::to_vec(raw)
            .map_err(|_| recovery_error("pipeline.node_recovery.corrupt_journal"))?
            .len()
            > MAX_RESULT_BYTES + codec::MAX_NODE_RECOVERY_BYTES
        {
            return Err(recovery_error("pipeline.node_recovery.result_limit"));
        }
        let stored: JournalRecord = serde_json::from_value(raw.clone())
            .map_err(|_| recovery_error("pipeline.node_recovery.corrupt_journal"))?;
        if stored.schema != JOURNAL_KEY {
            return Err(recovery_error("pipeline.node_recovery.corrupt_journal"));
        }
        let ledger = codec::decode(&stored.ledger, self.activation_id, &self.policy)
            .map_err(policy_error)?;
        if checkpoint.step
            != usize::try_from(ledger.revision())
                .map_err(|_| recovery_error("pipeline.node_recovery.corrupt_journal"))?
        {
            return Err(recovery_error("pipeline.node_recovery.corrupt_journal"));
        }
        validate_result(&ledger, stored.completed_updates.as_ref())?;
        Ok(NodeJournalSnapshot {
            checkpoint: Some(checkpoint),
            ledger,
            updates: stored.completed_updates,
        })
    }
    async fn append(
        &self,
        parent: &NodeJournalSnapshot,
        ledger: NodeAttemptLedger,
        updates: Option<BTreeMap<String, Value>>,
    ) -> Result<NodeJournalSnapshot, GraphError> {
        self.ensure_current()?;
        codec::require_successor(&parent.ledger, &ledger).map_err(policy_error)?;
        validate_result(&ledger, updates.as_ref())?;
        let mut checkpoint = Checkpoint::new(
            &self.thread_id,
            State::new(),
            usize::try_from(ledger.revision())
                .map_err(|_| recovery_error("pipeline.node_recovery.corrupt_journal"))?,
            Vec::new(),
        );
        checkpoint.metadata.insert(
            JOURNAL_KEY.to_owned(),
            serde_json::to_value(JournalRecord {
                schema: JOURNAL_KEY.to_owned(),
                ledger: codec::encode(&ledger).map_err(policy_error)?,
                completed_updates: updates.clone(),
            })
            .map_err(|_| recovery_error("pipeline.node_recovery.corrupt_journal"))?,
        );
        self.checkpoints
            .append_after(parent.checkpoint.as_ref(), &checkpoint)
            .await?;
        self.ensure_current()?;
        Ok(NodeJournalSnapshot {
            checkpoint: Some(checkpoint),
            ledger,
            updates,
        })
    }

    /// A recovery-only claim invokes this before the suspended graph can resume.
    #[allow(
        clippy::too_many_lines,
        reason = "Keep ordered authority checks and durable phases in one owner operation."
    )]
    pub(crate) async fn resume_operator_retry(
        &self,
        activation: &NodeAttemptActivation,
        request: super::node_recovery::OperatorRetryRequest,
        authorizer: &dyn NodeRecoveryOperatorAuthorizer,
        now_ms: u64,
    ) -> Result<AppliedNodeRecoveryAction, GraphError> {
        self.ensure_current()?;
        let snapshot = self.load().await?;
        if request.expected_revision.checked_add(1) == Some(snapshot.ledger.revision())
            && matches!(
                snapshot.ledger.phase(),
                NodeAttemptPhase::Failed(
                    RecoveryDecision::Stop(super::node_recovery::StopReason::ElapsedLimit)
                        | RecoveryDecision::ErrorRoute {
                            failed: super::node_recovery::FailedNodeOutput {
                                reason: super::node_recovery::StopReason::ElapsedLimit,
                                ..
                            },
                            ..
                        }
                )
            )
        {
            let prior = codec::at_revision(&snapshot.ledger, request.expected_revision)
                .map_err(policy_error)?;
            let receipt = super::node_recovery_receipt::NodeRecoveryRequiredReceipt::from_ledger(
                activation, &prior,
            )
            .ok_or_else(|| recovery_error("pipeline.node_recovery.operator_action_not_allowed"))?;
            if request.activation_id != self.activation_id {
                return Err(recovery_error(
                    "pipeline.node_recovery.stale_operator_action",
                ));
            }
            authorizer.authorize_retry(&receipt, &request).await?;
            self.ensure_current()?;
            return Ok(match snapshot.ledger.phase() {
                NodeAttemptPhase::Failed(RecoveryDecision::ErrorRoute { .. }) => {
                    AppliedNodeRecoveryAction::retry(request, snapshot.ledger.revision())
                }
                _ => AppliedNodeRecoveryAction::stopped(
                    request,
                    snapshot.ledger.revision(),
                    super::node_recovery::StopReason::ElapsedLimit,
                ),
            });
        }
        if let Some(prior) =
            codec::before_operator_request(&snapshot.ledger, request).map_err(policy_error)?
        {
            let receipt = super::node_recovery_receipt::NodeRecoveryRequiredReceipt::from_ledger(
                activation, &prior,
            )
            .ok_or_else(|| recovery_error("pipeline.node_recovery.operator_action_not_allowed"))?;
            authorizer.authorize_retry(&receipt, &request).await?;
            self.ensure_current()?;
            if request.expected_revision.checked_add(1) != Some(snapshot.ledger.revision()) {
                return Err(recovery_error(
                    "pipeline.node_recovery.action_already_advanced",
                ));
            }
            return Ok(AppliedNodeRecoveryAction::retry(
                request,
                snapshot.ledger.revision(),
            ));
        }
        let receipt = super::node_recovery_receipt::NodeRecoveryRequiredReceipt::from_ledger(
            activation,
            &snapshot.ledger,
        )
        .ok_or_else(|| recovery_error("pipeline.node_recovery.operator_action_not_allowed"))?;
        if receipt.allowed_actions != [super::node_recovery_receipt::NodeRecoveryAction::Retry]
            || request.activation_id != self.activation_id
            || request.expected_revision != snapshot.ledger.revision()
        {
            return Err(recovery_error(
                "pipeline.node_recovery.stale_operator_action",
            ));
        }
        authorizer.authorize_retry(&receipt, &request).await?;
        self.ensure_current()?;
        if let Some(expired) = snapshot.ledger.expire_wait(now_ms).map_err(policy_error)? {
            let error_route = match expired.phase() {
                NodeAttemptPhase::Failed(RecoveryDecision::ErrorRoute { .. }) => true,
                NodeAttemptPhase::Failed(RecoveryDecision::Stop(
                    super::node_recovery::StopReason::ElapsedLimit,
                )) => false,
                _ => {
                    return Err(recovery_error(
                        "pipeline.node_recovery.operator_action_not_allowed",
                    ));
                }
            };
            let applied = self.append(&snapshot, expired, None).await?;
            return Ok(if error_route {
                AppliedNodeRecoveryAction::retry(request, applied.ledger.revision())
            } else {
                AppliedNodeRecoveryAction::stopped(
                    request,
                    applied.ledger.revision(),
                    super::node_recovery::StopReason::ElapsedLimit,
                )
            });
        }
        let next = snapshot
            .ledger
            .operator_retry(request, now_ms)
            .map_err(policy_error)?;
        let applied = self.append(&snapshot, next, None).await?;
        Ok(AppliedNodeRecoveryAction::retry(
            request,
            applied.ledger.revision(),
        ))
    }
}

fn recovery_receipt_hash(
    receipt: &super::node_recovery_receipt::NodeRecoveryRequiredReceipt,
) -> Result<[u8; 32], GraphError> {
    let mut value = serde_json::to_value(receipt)
        .map_err(|_| recovery_error("pipeline.node_recovery.invalid_receipt"))?;
    value.sort_all_objects();
    Ok(sha256(&serde_json::to_vec(&value).map_err(|_| {
        recovery_error("pipeline.node_recovery.invalid_receipt")
    })?))
}
fn hex_id(value: &[u8; 32]) -> String {
    crate::sandbox::code_recovery::hex(value)
}
fn parse_hex_id(value: &str) -> Result<[u8; 32], GraphError> {
    crate::sandbox::code_recovery::decode_hex_32(value)
        .filter(|id| *id != [0; 32])
        .ok_or_else(|| recovery_error("pipeline.node_recovery.invalid_owner_identity"))
}

/// Issued only after an exact current-writer CAS, including its durable replay.
/// It cannot authorize graph dispatch; Main must ACK this precise transition.
pub(crate) struct AppliedNodeRecoveryAction {
    request_id: [u8; 32],
    activation_id: [u8; 32],
    expected_revision: u64,
    applied_revision: u64,
    terminal_stop_reason: Option<super::node_recovery::StopReason>,
    continuation_receipt: Option<super::node_recovery_receipt::NodeRecoveryRequiredReceipt>,
    failure_route_continuation: Option<NodeRecoveryFailureRouteContinuation>,
}
#[derive(Clone, serde::Serialize, serde::Deserialize, Eq, PartialEq)]
#[serde(deny_unknown_fields)]
pub(crate) struct NodeRecoveryFailureRouteContinuation {
    pub(crate) schema: String,
    pub(crate) route_id: String,
    pub(crate) failed: NodeRecoveryFailureRouteFailure,
}
#[derive(Clone, serde::Serialize, serde::Deserialize, Eq, PartialEq)]
#[serde(deny_unknown_fields)]
pub(crate) struct NodeRecoveryFailureRouteFailure {
    pub(crate) activation_id: String,
    pub(crate) attempt: u16,
    pub(crate) failure_class: super::node_recovery::NodeFailureClass,
    pub(crate) stop_reason: super::node_recovery::StopReason,
}
impl AppliedNodeRecoveryAction {
    fn retry(request: super::node_recovery::OperatorRetryRequest, applied_revision: u64) -> Self {
        Self {
            request_id: request.request_id,
            activation_id: request.activation_id,
            expected_revision: request.expected_revision,
            applied_revision,
            terminal_stop_reason: None,
            continuation_receipt: None,
            failure_route_continuation: None,
        }
    }
    fn stopped(
        request: super::node_recovery::OperatorRetryRequest,
        revision: u64,
        reason: super::node_recovery::StopReason,
    ) -> Self {
        Self {
            terminal_stop_reason: Some(reason),
            ..Self::retry(request, revision)
        }
    }
    pub(crate) fn terminal_stop_reason(&self) -> Option<super::node_recovery::StopReason> {
        self.terminal_stop_reason
    }
    pub(crate) fn continuation_receipt(
        &self,
    ) -> Option<&super::node_recovery_receipt::NodeRecoveryRequiredReceipt> {
        self.continuation_receipt.as_ref()
    }
    pub(crate) fn failure_route_continuation(
        &self,
    ) -> Option<&NodeRecoveryFailureRouteContinuation> {
        self.failure_route_continuation.as_ref()
    }
    pub(crate) fn matches(&self, request: super::node_recovery::OperatorRetryRequest) -> bool {
        self.request_id == request.request_id
            && self.activation_id == request.activation_id
            && self.expected_revision == request.expected_revision
            && self.expected_revision.checked_add(1) == Some(self.applied_revision)
    }
    pub(crate) fn applied_revision(&self) -> u64 {
        self.applied_revision
    }
}

struct RecoverableNodeSettings {
    admitted: Arc<super::compiler::AdmittedNodeSettings>,
    execution_id: Option<Arc<String>>,
}

pub(crate) struct RecoverableNode {
    body: Arc<dyn NodeAttemptBody>,
    node_digest: [u8; 32],
    policy: NodeRecoveryPolicy,
    journal_factory: Arc<dyn NodeRecoveryFactory>,
    error_route: Option<(String, String)>,
    clock: Arc<dyn NodeRecoveryClock>,
    legacy_first_attempt: bool,
    settings: Option<RecoverableNodeSettings>,
}

#[async_trait]
pub(crate) trait NodeRecoveryClock: Send + Sync {
    fn now_ms(&self) -> Result<u64, GraphError>;
    async fn wait_until(&self, target_ms: u64) -> Result<(), GraphError>;
}
struct NodeRecoverySystemClock;
#[async_trait]
impl NodeRecoveryClock for NodeRecoverySystemClock {
    fn now_ms(&self) -> Result<u64, GraphError> {
        now_ms()
    }
    async fn wait_until(&self, target_ms: u64) -> Result<(), GraphError> {
        let now = now_ms()?;
        if target_ms > now {
            tokio::time::sleep(std::time::Duration::from_millis((target_ms - now).min(100))).await;
        }
        Ok(())
    }
}

impl RecoverableNode {
    pub(crate) fn new(
        body: Arc<dyn NodeAttemptBody>,
        node_digest: [u8; 32],
        policy: NodeRecoveryPolicy,
        journal_factory: Arc<dyn NodeRecoveryFactory>,
        error_route: Option<(String, String)>,
    ) -> Self {
        Self {
            body,
            node_digest,
            policy,
            journal_factory,
            error_route,
            clock: Arc::new(NodeRecoverySystemClock),
            legacy_first_attempt: false,
            settings: None,
        }
    }
    pub(crate) fn with_legacy_first_attempt(mut self) -> Self {
        self.legacy_first_attempt = true;
        self
    }
    pub(crate) fn with_clock(mut self, clock: Arc<dyn NodeRecoveryClock>) -> Self {
        self.clock = clock;
        self
    }
    pub(crate) fn with_settings(
        mut self,
        admitted: super::compiler::AdmittedNodeSettings,
        execution_id: Option<Arc<String>>,
    ) -> Self {
        self.settings = Some(RecoverableNodeSettings {
            admitted: Arc::new(admitted),
            execution_id,
        });
        self
    }

    /// C1 / D6: only worker-settled node failures may continue under
    /// `settings.on_error`. Control stops, denials, run-deadline /
    /// deadline-admission stops (`DeadlineInsufficient` and `ElapsedLimit`),
    /// `Reconcile` and `OperatorApprovalRequired` never continue.
    fn can_settle_stop(
        &self,
        reason: super::node_recovery::StopReason,
        class: NodeFailureClass,
    ) -> bool {
        let Some(settings) = &self.settings else {
            return false;
        };
        if settings.admitted.settings.on_error
            == elitea_agent_runtime::graph::node_settings::OnNodeError::Stop
        {
            return false;
        }
        matches!(
            reason,
            super::node_recovery::StopReason::NotRetryable
                | super::node_recovery::StopReason::RetryDisabled
                | super::node_recovery::StopReason::AttemptsExhausted
        ) && !class.control_stop()
            && !class.denial()
            && !class.deadline()
    }

    /// Settle a committed `Stop` identically on both live and restore
    /// paths using only durable ledger facts (`class`, `history.len()`).
    fn settle_settings_failure(
        &self,
        context: &NodeContext,
        ledger: &NodeAttemptLedger,
        class: NodeFailureClass,
    ) -> Result<NodeOutput, GraphError> {
        let Some(settings) = &self.settings else {
            return Err(recovery_error("pipeline.node_recovery.failed"));
        };
        let attempts = u16::try_from(ledger.history().len()).unwrap_or(1).max(1);
        super::node_settings_runtime::settle_node_failure(
            &settings.admitted,
            settings.execution_id.as_deref().map(String::as_str),
            self.body.name(),
            context,
            super::node_settings_runtime::settled_failure_fault(settings.admitted.family, class),
            class.retry_condition().is_some(),
            attempts,
        )
    }

    #[allow(
        clippy::too_many_lines,
        reason = "Keep ordered authority checks and durable phases in one owner operation."
    )]
    async fn execute_inner(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        // D8: a revisit in the same turn runs no body, opens no journal, and
        // changes no state.
        if self
            .settings
            .as_ref()
            .is_some_and(|settings| settings.admitted.settings.execute_once)
            && elitea_agent_runtime::graph::node_settings::executed_once(
                context.get(elitea_agent_runtime::graph::node_settings::EXECUTED_ONCE_KEY),
                self.body.name(),
            )
            .is_some()
        {
            return Ok(NodeOutput::new());
        }
        let activation =
            NodeAttemptActivation::from_context(self.body.name(), self.node_digest, context)?;
        let journal = self.journal_factory.open(&activation, &self.policy).await?;
        let mut snapshot = journal.load().await?;
        loop {
            journal.ensure_current()?;
            if let Some(expired) = snapshot
                .ledger
                .expire_wait(self.clock.now_ms()?)
                .map_err(policy_error)?
            {
                snapshot = journal.append(&snapshot, expired, None).await?;
            }
            if context
                .config
                .parent_context
                .as_ref()
                .is_some_and(|parent| parent.is_cancelled())
            {
                // The writer can already be revoked. Never dispatch after that failure.
                if !matches!(snapshot.ledger.phase(), NodeAttemptPhase::Completed { .. }) {
                    let stopped = snapshot
                        .ledger
                        .record_control_stop(NodeFailureClass::Cancelled, self.clock.now_ms()?)
                        .map_err(policy_error)?;
                    journal.append(&snapshot, stopped, None).await?;
                }
                return Err(recovery_error("pipeline.node_recovery.cancelled"));
            }
            let recovering_started = snapshot.ledger.phase() == NodeAttemptPhase::Running;
            match snapshot.ledger.phase() {
                NodeAttemptPhase::Completed { .. } => {
                    let mut output =
                        output_from_updates(snapshot.updates.as_ref().ok_or_else(|| {
                            recovery_error("pipeline.node_recovery.corrupt_journal")
                        })?)?;
                    if let Some(settings) = &self.settings {
                        output = super::node_settings_runtime::fill_neutral_outputs(
                            &settings.admitted,
                            output,
                        );
                        output = super::node_settings_runtime::mark_node_executed_once(
                            &settings.admitted,
                            self.body.name(),
                            context,
                            output,
                            None,
                        )?;
                    }
                    return Ok(output);
                }
                // FU-248: a saved child's visit has no operator reconcile route
                // (Main's receipts name the run root). A call that may have
                // reached its tool ends typed and is never repeated.
                NodeAttemptPhase::Failed(
                    RecoveryDecision::Stop(
                        super::node_recovery::StopReason::OperatorApprovalRequired,
                    )
                    | RecoveryDecision::Reconcile { .. },
                ) if activation.visit.is_some() => {
                    return Err(recovery_error(CHILD_EFFECT_UNKNOWN_CODE));
                }
                NodeAttemptPhase::Failed(
                    RecoveryDecision::Stop(
                        super::node_recovery::StopReason::OperatorApprovalRequired,
                    )
                    | RecoveryDecision::Reconcile { .. },
                ) => {
                    let receipt =
                        super::node_recovery_receipt::NodeRecoveryRequiredReceipt::from_ledger(
                            &activation,
                            &snapshot.ledger,
                        )
                        .ok_or_else(|| recovery_error("pipeline.node_recovery.corrupt_journal"))?;
                    return Ok(NodeOutput::new().with_interrupt(adk_rust::graph::interrupt::Interrupt::Dynamic {
                        message: "Node recovery requires an authorized operator action.".to_owned(),
                        data: Some(serde_json::json!({ "guardrail_type": "pipeline_node_recovery", "receipt": receipt })),
                    }));
                }
                NodeAttemptPhase::Failed(RecoveryDecision::Stop(reason)) => {
                    let failure = snapshot.ledger.effective_failure().map_err(policy_error)?;
                    journal.ensure_current()?;
                    if self.can_settle_stop(reason, failure.class) {
                        return self.settle_settings_failure(
                            context,
                            &snapshot.ledger,
                            failure.class,
                        );
                    }
                    elitea_faults::fault!(
                        tracing::Level::ERROR,
                        code = elitea_faults::codes::PIPELINE_NODE_RECOVERY_STOPPED,
                        event = "pipeline_node_recovery_stopped",
                        node_id = self.body.name(),
                        graph_thread = context.config.thread_id.as_str(),
                        graph_step = context.step,
                        failure_class = ?failure.class,
                        stop_reason = ?reason,
                        restored = true
                    );
                    if failure.class != NodeFailureClass::LeaseLost {
                        self.body
                            .report_restored_terminal_failure(context, failure.class)
                            .await?;
                    }
                    if let Some(graph_error) = self.body.restored_stop_graph_error(failure.class) {
                        return Err(graph_error);
                    }
                    return Err(recovery_error("pipeline.node_recovery.failed"));
                }
                NodeAttemptPhase::ControlStopped { class, .. } => {
                    journal.ensure_current()?;
                    elitea_faults::fault!(
                        tracing::Level::ERROR,
                        code = elitea_faults::codes::PIPELINE_NODE_RECOVERY_STOPPED,
                        event = "pipeline_node_recovery_stopped",
                        node_id = self.body.name(),
                        graph_thread = context.config.thread_id.as_str(),
                        graph_step = context.step,
                        failure_class = ?class,
                        stop_reason = "ControlStopped",
                        restored = true
                    );
                    if class != NodeFailureClass::LeaseLost {
                        self.body
                            .report_restored_terminal_failure(context, class)
                            .await?;
                    }
                    if class == NodeFailureClass::Cancelled {
                        return Err(GraphError::Other(
                            "pipeline.node_recovery.failed: pipeline.node_recovery.cancelled"
                                .to_owned(),
                        ));
                    }
                    return Err(recovery_error("pipeline.node_recovery.failed"));
                }
                NodeAttemptPhase::Failed(RecoveryDecision::ErrorRoute { failed, .. }) => {
                    let (target, error_input) = self.error_route.as_ref().ok_or_else(|| {
                        recovery_error("pipeline.node_recovery.invalid_error_route")
                    })?;
                    return Ok(NodeOutput::new()
                        .with_update(
                            error_input,
                            serde_json::to_value(failed).map_err(|_| {
                                recovery_error("pipeline.node_recovery.invalid_error_route")
                            })?,
                        )
                        .with_goto([target.as_str()]));
                }
                NodeAttemptPhase::Failed(RecoveryDecision::RetryAt { not_before_ms, .. }) => {
                    let now = self.clock.now_ms()?;
                    if now < not_before_ms {
                        // Short waits observe cancellation and the current lease.
                        self.clock.wait_until(not_before_ms).await?;
                        continue;
                    }
                    let started = snapshot.ledger.start_attempt(now).map_err(policy_error)?;
                    snapshot = journal.append(&snapshot, started, None).await?;
                }
                NodeAttemptPhase::Ready => {
                    let started = snapshot
                        .ledger
                        .start_attempt(self.clock.now_ms()?)
                        .map_err(policy_error)?;
                    snapshot = journal.append(&snapshot, started, None).await?;
                }
                NodeAttemptPhase::Running => {}
            }
            let attempt = snapshot
                .ledger
                .history()
                .last()
                .ok_or_else(|| recovery_error("pipeline.node_recovery.corrupt_journal"))?
                .attempt;
            let mut authority = NodeAttemptAuthority::committed(
                &activation,
                journal.activation_id,
                attempt,
                recovering_started,
            );
            tracing::info!(
                node = self.body.name(),
                attempt,
                recovering = recovering_started,
                step = context.step,
                "Dispatching pipeline node execution attempt"
            );
            // A default-policy node keeps its pre-existing first identity. A later
            // attempt exists only as a platform re-run after a lost runtime and
            // uses the ordinal identity Main derives the same way.
            if self.legacy_first_attempt && attempt == 1 {
                authority.dispatch_activation = self
                    .body
                    .legacy_dispatch_identity(context)?
                    .ok_or_else(|| {
                        recovery_error("pipeline.node_recovery.invalid_legacy_attempt")
                    })?;
            }
            journal.ensure_current()?;
            let outcome = self
                .body
                .execute_attempt_reported(context, &authority)
                .await;
            match outcome {
                Ok(output) => {
                    if output.interrupt.is_some()
                        || !output.events.is_empty()
                        || output.goto.is_some()
                        || output.goto_parent.is_some()
                    {
                        return Err(recovery_error("pipeline.node_recovery.unsupported_output"));
                    }
                    let updates = output.updates.into_iter().collect::<BTreeMap<_, _>>();
                    let receipt = node_result_receipt(journal.activation_id, &updates)?;
                    let completed = snapshot
                        .ledger
                        .record_success(receipt, self.clock.now_ms()?)
                        .map_err(policy_error)?;
                    snapshot = journal.append(&snapshot, completed, Some(updates)).await?;
                }
                Err(failure) => {
                    let now = self.clock.now_ms()?;
                    let run_window =
                        self.body
                            .retry_deadline_budget()
                            .map(|(remaining_ms, required_ms)| {
                                (now.saturating_add(remaining_ms), required_ms)
                            });
                    let failed = if failure.retry_after_ms.is_some() {
                        snapshot
                            .ledger
                            .record_failure_with_retry_after(
                                failure.failure,
                                now,
                                failure.retry_after_ms,
                                run_window,
                            )
                            .map_err(policy_error)?
                    } else if let Some((run_deadline_ms, required_ms)) = run_window {
                        snapshot
                            .ledger
                            .record_failure_within(
                                failure.failure,
                                now,
                                run_deadline_ms,
                                required_ms,
                            )
                            .map_err(policy_error)?
                    } else {
                        snapshot
                            .ledger
                            .record_failure(failure.failure, now)
                            .map_err(policy_error)?
                    };
                    snapshot = journal.append(&snapshot, failed, None).await?;
                    elitea_faults::fault!(
                        tracing::Level::WARN,
                        code = elitea_faults::codes::PIPELINE_NODE_RECOVERY_ATTEMPT_FAILED,
                        event = "pipeline_node_recovery_attempt_failed",
                        node_id = self.body.name(),
                        graph_thread = context.config.thread_id.as_str(),
                        graph_step = context.step,
                        attempt = authority.attempt(),
                        failure_class = ?failure.failure.class,
                        replay_safety = replay_safety_tag(failure.failure.replay),
                        decision = recovery_phase_tag(snapshot.ledger.phase()),
                        terminal_code = failure.terminal_code.unwrap_or("none")
                    );
                    if let NodeAttemptPhase::Failed(RecoveryDecision::Stop(reason)) =
                        snapshot.ledger.phase()
                    {
                        if self.can_settle_stop(reason, failure.failure.class) {
                            journal.ensure_current()?;
                            return self.settle_settings_failure(
                                context,
                                &snapshot.ledger,
                                failure.failure.class,
                            );
                        }
                        if failure.failure.class != NodeFailureClass::LeaseLost
                            && reason != super::node_recovery::StopReason::OperatorApprovalRequired
                        {
                            journal.ensure_current()?;
                            elitea_faults::fault!(
                                tracing::Level::ERROR,
                                code = elitea_faults::codes::PIPELINE_NODE_RECOVERY_STOPPED,
                                event = "pipeline_node_recovery_stopped",
                                node_id = self.body.name(),
                                graph_thread = context.config.thread_id.as_str(),
                                graph_step = context.step,
                                attempt = authority.attempt(),
                                failure_class = ?failure.failure.class,
                                stop_reason = ?reason,
                                terminal_code = failure.terminal_code.unwrap_or("none"),
                                restored = false
                            );
                            if let Some(code) = failure.terminal_code {
                                self.body
                                    .record_terminal_failure_detail(
                                        code,
                                        failure.failure_detail.as_deref(),
                                    )
                                    .await;
                                self.body
                                    .report_terminal_failure_classified(
                                        context,
                                        &authority,
                                        code,
                                        failure.failure.class,
                                    )
                                    .await?;
                                if let Some(graph_error) = self
                                    .body
                                    .terminal_stop_graph_error(code, failure.failure.class)
                                {
                                    return Err(graph_error);
                                }
                                return Err(GraphError::Other(format!(
                                    "pipeline.node_recovery.failed: {code}"
                                )));
                            }
                            return Err(recovery_error("pipeline.node_recovery.failed"));
                        }
                    }
                }
            }
        }
    }
}

#[async_trait]
impl Node for RecoverableNode {
    fn name(&self) -> &str {
        self.body.name()
    }
    fn description(&self) -> &str {
        self.body.description()
    }
    fn capabilities(&self) -> adk_rust::AgentCapabilities {
        self.body.capabilities()
    }
    fn validate(&self) -> Result<(), GraphError> {
        self.body.validate()
    }
    fn validate_against(&self, parent: &adk_rust::graph::StateSchema) -> Result<(), GraphError> {
        self.body.validate_against(parent)
    }
    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        self.execute_inner(context).await
    }
}

fn validate_result(
    ledger: &NodeAttemptLedger,
    updates: Option<&BTreeMap<String, Value>>,
) -> Result<(), GraphError> {
    match (ledger.phase(), updates) {
        (NodeAttemptPhase::Completed { receipt_id }, Some(updates))
            if node_result_receipt(ledger.logical_activation(), updates)? == receipt_id =>
        {
            Ok(())
        }
        (NodeAttemptPhase::Completed { .. }, _) | (_, Some(_)) => {
            Err(recovery_error("pipeline.node_recovery.corrupt_result"))
        }
        (_, None) => Ok(()),
    }
}

fn node_result_receipt(
    activation: [u8; 32],
    updates: &BTreeMap<String, Value>,
) -> Result<[u8; 32], GraphError> {
    let bytes = serde_json::to_vec(updates)
        .map_err(|_| recovery_error("pipeline.node_recovery.invalid_result"))?;
    if bytes.len() > MAX_RESULT_BYTES || updates.len() > 256 {
        return Err(recovery_error("pipeline.node_recovery.result_limit"));
    }
    let mut hash = digest::Context::new(&digest::SHA256);
    hash.update(b"elitea.pipeline.node-result.v1\0");
    hash.update(&activation);
    hash.update(&bytes);
    Ok(finish(hash))
}
#[allow(
    clippy::unnecessary_wraps,
    reason = "Retain the typed failure contract used by recovery assembly."
)]
fn output_from_updates(updates: &BTreeMap<String, Value>) -> Result<NodeOutput, GraphError> {
    let mut output = NodeOutput::new();
    for (key, value) in updates {
        output = output.with_update(key, value.clone());
    }
    Ok(output)
}
fn now_ms() -> Result<u64, GraphError> {
    u64::try_from(
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map_err(|_| recovery_error("pipeline.node_recovery.invalid_clock"))?
            .as_millis(),
    )
    .map_err(|_| recovery_error("pipeline.node_recovery.invalid_clock"))
}
fn sha256(bytes: &[u8]) -> [u8; 32] {
    finish({
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(bytes);
        hash
    })
}
fn finish(hash: digest::Context) -> [u8; 32] {
    let mut value = [0; 32];
    value.copy_from_slice(hash.finish().as_ref());
    value
}
fn policy_error(_: super::node_recovery::NodeRecoveryError) -> GraphError {
    recovery_error("pipeline.node_recovery.invalid_transition")
}
/// A journaled call in a saved child's visit started and may have reached its
/// tool; there is no result to replay and it is never repeated (FU-248).
pub(crate) const CHILD_EFFECT_UNKNOWN_CODE: &str = "pipeline.node_recovery.child_effect_unknown";

pub(crate) fn recovery_error(code: &'static str) -> GraphError {
    GraphError::Other(code.to_owned())
}

const fn replay_safety_tag(safety: ReplaySafety) -> &'static str {
    match safety {
        ReplaySafety::NoExternalEffect => "no_external_effect",
        ReplaySafety::IdempotentEffectNotCommitted { .. } => "idempotent_effect_not_committed",
        ReplaySafety::CompletedExternalEffect { .. } => "completed_external_effect",
        ReplaySafety::UnknownExternalEffect { .. } => "unknown_external_effect",
        ReplaySafety::Unclassified => "unclassified",
    }
}

const fn recovery_phase_tag(phase: NodeAttemptPhase) -> &'static str {
    match phase {
        NodeAttemptPhase::Ready => "ready",
        NodeAttemptPhase::Running => "running",
        NodeAttemptPhase::Completed { .. } => "completed",
        NodeAttemptPhase::Failed(RecoveryDecision::RetryAt { .. }) => "retry_at",
        NodeAttemptPhase::Failed(RecoveryDecision::Reconcile { .. }) => "reconcile",
        NodeAttemptPhase::Failed(RecoveryDecision::ErrorRoute { .. }) => "error_route",
        NodeAttemptPhase::Failed(RecoveryDecision::Stop(_)) => "stop",
        NodeAttemptPhase::ControlStopped { .. } => "control_stopped",
    }
}

#[cfg(test)]
#[path = "node_recovery_runtime_tests.rs"]
pub(in crate::agents::graph) mod tests;
