//! Native DB Action pipeline node (`type: db`, T-5E step 5e-3).
//!
//! Runs PostgreSQL and MySQL statements strictly through typed sqlx `.bind()`
//! over `elitea-egress-guard` + verified TLS (`VerifyFull` / `VerifyIdentity`),
//! bounded by per-execution (`<= 4`) and per-Worker (`<= 32`) connection
//! semaphores. Read nodes execute inside `BEGIN READ ONLY` /
//! `START TRANSACTION READ ONLY` (Class I). Write nodes execute `1..=16`
//! statements plus an atomic `<marker_table>` insert inside one transaction,
//! persist the backend session id before statement 1, and reconcile unknown
//! outcomes via bounded (`<= 60s`) session-gone wait + marker lookup (R / I / C).

use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::{Duration, Instant};

use adk_rust::graph::{Checkpoint, GraphError, Node, NodeContext, NodeOutput, State};
use async_trait::async_trait;
use elitea_agent_runtime::canonical;
use elitea_agent_runtime::egress::RunEgress;
use elitea_agent_runtime::graph::db_action::{
    BoundDbParam, DB_RECONCILE_SESSION_WAIT_MS, DB_STATEMENT_TIMEOUT_MS,
    DB_WRITE_TRANSACTION_TIMEOUT_MS, DbActionError, DbActionFrozenRuleV1, DbActionLogFields,
    DbActionMode, DbActionNodeDefinition, DbResultContract, db_activation_id, db_effect_id,
    db_effect_id_hex, params_digest,
};
use elitea_agent_runtime::toolkits::{
    DbActionSqlClient, DbConnectionLimits, DbEgressPermitSet, DbReadOutcome, DbReconcileOutcome,
    DbWriteOutcome,
};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

use super::node_events::PipelineNodeEventSender;
use super::node_recovery::{NodeFailure, NodeFailureClass, ReplaySafety};
use super::node_recovery_owner::{
    DB_RECEIPT_AUDIENCE, NodeRecoveryOwnerProof, NodeRecoveryOwnerProofKind,
};
use super::node_recovery_runtime::{
    NodeAttemptAuthority, NodeAttemptBody, NodeAttemptReportedFailure, NodeResultRecovery,
};
use super::parallel::ParallelCheckpointAppender;
use crate::agents::graph::http_action::HttpActionError;
use crate::agents::pipeline::saved_child_http::SavedChildScopeRef;
use crate::agents::pipeline::saved_child_scope_provider::{
    SavedChildPurpose, SavedChildScopeProvider,
};
use crate::state::StateWriterLease;

const DB_SESSION_SCHEMA: &str = "elitea.pipeline.db-session.v1";
const DB_SESSION_KEY: &str = "elitea.pipeline.db-session.v1";
const DB_RECEIPT_SCHEMA: &str = "elitea.runtime.db-action-receipt.v1";
const DEFAULT_MAX_SCOPE_RETRIES: usize = 3;
const DEFAULT_SCOPE_RETRY_BASE_MS: u64 = 200;
const MAX_SCOPE_RETRY_BACKOFF_MS: u64 = 2_000;

/// Deterministic key identifying one DB write attempt's durable session record.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct DbSessionKey {
    pub(crate) thread_id: String,
    pub(crate) activation_id: String,
    pub(crate) attempt: u16,
    pub(crate) effect_id_hex: String,
}

impl DbSessionKey {
    fn checkpoint_thread(&self) -> String {
        format!(
            "db-session:{}:{}:{}",
            self.thread_id, self.activation_id, self.attempt
        )
    }
}

#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct StoredDbSession {
    schema: String,
    effect_id: String,
    session_id: u64,
}

/// Durable, claim-fenced journal storing the target database backend session id
/// (`pg_backend_pid()` / `CONNECTION_ID()`) before write statement 1 executes.
#[async_trait]
pub(crate) trait DbSessionJournal: Send + Sync {
    async fn record_session(
        &self,
        key: &DbSessionKey,
        session_id: u64,
    ) -> Result<(), DbActionError>;
    async fn load_session(&self, key: &DbSessionKey) -> Result<Option<u64>, DbActionError>;
}

/// Production [`DbSessionJournal`] backed by the claim-fenced checkpoint store.
pub(crate) struct CheckpointDbSessionJournal {
    checkpoints: Arc<dyn ParallelCheckpointAppender>,
    lease: Arc<dyn StateWriterLease>,
    fixed_thread: Option<String>,
}

impl CheckpointDbSessionJournal {
    pub(crate) fn with_thread(
        checkpoints: Arc<dyn ParallelCheckpointAppender>,
        lease: Arc<dyn StateWriterLease>,
        thread_id: String,
    ) -> Self {
        Self {
            checkpoints,
            lease,
            fixed_thread: Some(thread_id),
        }
    }

    fn target_thread(&self, key: &DbSessionKey) -> String {
        self.fixed_thread
            .clone()
            .unwrap_or_else(|| key.checkpoint_thread())
    }
}

#[async_trait]
impl DbSessionJournal for CheckpointDbSessionJournal {
    async fn record_session(
        &self,
        key: &DbSessionKey,
        session_id: u64,
    ) -> Result<(), DbActionError> {
        self.lease
            .ensure_current()
            .map_err(|_| DbActionError::Cancelled)?;
        let thread = self.target_thread(key);
        let existing = self
            .checkpoints
            .load(&thread)
            .await
            .map_err(|_| DbActionError::DependencyUnavailable)?;
        let next_step = existing.as_ref().map_or(1, |cp| cp.step.saturating_add(1));
        let mut cp = Checkpoint::new(&thread, State::new(), next_step, Vec::new());
        let record = StoredDbSession {
            schema: DB_SESSION_SCHEMA.to_owned(),
            effect_id: key.effect_id_hex.clone(),
            session_id,
        };
        cp.metadata.insert(
            DB_SESSION_KEY.to_owned(),
            serde_json::to_value(record).map_err(|_| DbActionError::InvalidResponse)?,
        );
        self.checkpoints
            .append_after(existing.as_ref(), &cp)
            .await
            .map_err(|_| DbActionError::DependencyUnavailable)?;
        self.lease
            .ensure_current()
            .map_err(|_| DbActionError::Cancelled)?;
        Ok(())
    }

    async fn load_session(&self, key: &DbSessionKey) -> Result<Option<u64>, DbActionError> {
        self.lease
            .ensure_current()
            .map_err(|_| DbActionError::Cancelled)?;
        let thread = self.target_thread(key);
        let Some(cp) = self
            .checkpoints
            .load(&thread)
            .await
            .map_err(|_| DbActionError::DependencyUnavailable)?
        else {
            return Ok(None);
        };
        let Some(raw) = cp.metadata.get(DB_SESSION_KEY) else {
            return Ok(None);
        };
        let stored: StoredDbSession =
            serde_json::from_value(raw.clone()).map_err(|_| DbActionError::InvalidResponse)?;
        if stored.schema != DB_SESSION_SCHEMA || stored.effect_id != key.effect_id_hex {
            return Err(DbActionError::InvalidResponse);
        }
        Ok(Some(stored.session_id))
    }
}

/// Execution boundary for DB Action nodes so Worker runtime tests can inject
/// deterministic PG/MySQL/crash doubles while production uses [`LiveDbActionExecutor`].
#[async_trait]
pub(crate) trait PipelineDbActionExecutor: Send + Sync {
    async fn execute_read(
        &self,
        rule: &DbActionFrozenRuleV1,
        sql: &str,
        params: &[BoundDbParam],
        result: &DbResultContract,
        timeout: Duration,
    ) -> Result<DbReadOutcome, DbActionError>;

    #[allow(
        clippy::too_many_arguments,
        reason = "Explicitly separate rule, statements, marker, effect id, budget, and session journal."
    )]
    async fn execute_write(
        &self,
        rule: &DbActionFrozenRuleV1,
        statements: &[(&str, &[BoundDbParam])],
        marker_table: &str,
        effect_id_hex: &str,
        tx_timeout: Duration,
        session_journal: &dyn DbSessionJournal,
        session_key: &DbSessionKey,
    ) -> Result<DbWriteOutcome, DbActionError>;

    async fn reconcile_write(
        &self,
        rule: &DbActionFrozenRuleV1,
        marker_table: &str,
        effect_id_hex: &str,
        session_id: Option<u64>,
        max_wait: Duration,
    ) -> Result<DbReconcileOutcome, DbActionError>;
}

/// Live DB Action executor backed by [`DbActionSqlClient`] + [`DbConnectionLimits`]
/// + `elitea-egress-guard` (`DbEgressPermitSet` + `RunEgress`).
pub(crate) struct LiveDbActionExecutor {
    limits: DbConnectionLimits,
    private_permits: Arc<DbEgressPermitSet>,
    egress: Arc<RunEgress>,
}

impl LiveDbActionExecutor {
    pub(crate) fn new(
        limits: DbConnectionLimits,
        private_permits: Arc<DbEgressPermitSet>,
        egress: Arc<RunEgress>,
    ) -> Self {
        Self {
            limits,
            private_permits,
            egress,
        }
    }
}

#[async_trait]
impl PipelineDbActionExecutor for LiveDbActionExecutor {
    async fn execute_read(
        &self,
        rule: &DbActionFrozenRuleV1,
        sql: &str,
        params: &[BoundDbParam],
        result: &DbResultContract,
        timeout: Duration,
    ) -> Result<DbReadOutcome, DbActionError> {
        let client = DbActionSqlClient::from_frozen_rule(
            rule,
            Arc::clone(&self.private_permits),
            Arc::clone(&self.egress),
        )?;
        client
            .execute_read(sql, params, result, timeout, &self.limits)
            .await
    }

    async fn execute_write(
        &self,
        rule: &DbActionFrozenRuleV1,
        statements: &[(&str, &[BoundDbParam])],
        marker_table: &str,
        effect_id_hex: &str,
        tx_timeout: Duration,
        session_journal: &dyn DbSessionJournal,
        session_key: &DbSessionKey,
    ) -> Result<DbWriteOutcome, DbActionError> {
        let client = DbActionSqlClient::from_frozen_rule(
            rule,
            Arc::clone(&self.private_permits),
            Arc::clone(&self.egress),
        )?;
        client
            .execute_write(
                statements,
                marker_table,
                effect_id_hex,
                tx_timeout,
                &self.limits,
                |session_id| async move {
                    session_journal
                        .record_session(session_key, session_id)
                        .await
                },
            )
            .await
    }

    async fn reconcile_write(
        &self,
        rule: &DbActionFrozenRuleV1,
        marker_table: &str,
        effect_id_hex: &str,
        session_id: Option<u64>,
        max_wait: Duration,
    ) -> Result<DbReconcileOutcome, DbActionError> {
        let client = DbActionSqlClient::from_frozen_rule(
            rule,
            Arc::clone(&self.private_permits),
            Arc::clone(&self.egress),
        )?;
        client
            .reconcile_write(
                marker_table,
                effect_id_hex,
                session_id,
                max_wait,
                &self.limits,
            )
            .await
    }
}

/// Single-attempt DB node body executed exclusively behind [`RecoverableNode`].
pub(crate) struct DbActionAttempt {
    definition: Arc<DbActionNodeDefinition>,
    rule: Arc<DbActionFrozenRuleV1>,
    binding_digest_bytes: [u8; 32],
    state_types: Arc<BTreeMap<String, String>>,
    executor: Arc<dyn PipelineDbActionExecutor>,
    session_journal: Arc<dyn DbSessionJournal>,
    execution_id: String,
    generation: u64,
    settings_timeout_ms: Option<u64>,
    execution_deadline: Option<tokio::time::Instant>,
    max_scope_retries: usize,
    scope_retry_base_ms: u64,
    /// 5e-4: claim-bound saved-child scope provider for `Parallel`/`Map` children,
    /// saved child pipelines, and Agent pipeline tools (`SavedChildPurpose::NestedDb`).
    scope_provider: Option<Arc<dyn SavedChildScopeProvider>>,
    /// 5e-4: when true, a missing/denied scope provider fails closed (`AuthorizationDenied`,
    /// 0 DB dials) rather than ever falling back to root authority.
    require_scope_ref: bool,
    events: Option<PipelineNodeEventSender>,
}

impl DbActionAttempt {
    #[allow(
        clippy::too_many_arguments,
        reason = "Explicitly separate node contract, frozen rule, executor, session journal, and deadline."
    )]
    pub(crate) fn new(
        definition: DbActionNodeDefinition,
        rule: DbActionFrozenRuleV1,
        binding_digest_bytes: [u8; 32],
        state_types: BTreeMap<String, String>,
        executor: Arc<dyn PipelineDbActionExecutor>,
        session_journal: Arc<dyn DbSessionJournal>,
        execution_id: String,
        generation: u64,
        settings_timeout_ms: Option<u64>,
        execution_deadline: Option<tokio::time::Instant>,
    ) -> Self {
        Self {
            definition: Arc::new(definition),
            rule: Arc::new(rule),
            binding_digest_bytes,
            state_types: Arc::new(state_types),
            executor,
            session_journal,
            execution_id,
            generation,
            settings_timeout_ms,
            execution_deadline,
            max_scope_retries: DEFAULT_MAX_SCOPE_RETRIES,
            scope_retry_base_ms: DEFAULT_SCOPE_RETRY_BASE_MS,
            scope_provider: None,
            require_scope_ref: false,
            events: None,
        }
    }

    pub(crate) fn with_events(mut self, events: Option<PipelineNodeEventSender>) -> Self {
        self.events = events;
        self
    }

    /// 5e-4: bind the saved-child scope provider for fan-out/nested DB execution.
    /// When `require_scope_ref` is true, absence of a provider fails closed with 0 DB dials.
    pub(crate) fn with_saved_child_scope(
        mut self,
        provider: Option<Arc<dyn SavedChildScopeProvider>>,
        require_scope_ref: bool,
    ) -> Self {
        self.scope_provider = provider;
        self.require_scope_ref = require_scope_ref;
        self
    }

    async fn resolve_scope_ref(
        &self,
        thread_id: &str,
    ) -> Result<Option<SavedChildScopeRef>, NodeFailure> {
        match &self.scope_provider {
            Some(provider) => {
                let scope = provider
                    .for_visit(thread_id, self.definition.id(), SavedChildPurpose::NestedDb)
                    .await
                    .map_err(|err| {
                        let class = match err {
                            HttpActionError::DependencyUnavailable | HttpActionError::Timeout => {
                                NodeFailureClass::DependencyUnavailable
                            }
                            HttpActionError::InvalidInput => NodeFailureClass::InvalidInput,
                            _ => NodeFailureClass::AuthorizationDenied,
                        };
                        tracing::warn!(
                            node_id = self.definition.id(),
                            reason = "registration_error",
                            failure_class = ?class,
                            "db saved-child scope resolution failed"
                        );
                        NodeFailure::new(class, ReplaySafety::NoExternalEffect)
                    })?;
                let registered = scope
                    .registered_scope_ref()
                    .filter(|r| r.validate())
                    .ok_or_else(|| {
                        tracing::warn!(
                            node_id = self.definition.id(),
                            reason = "invalid_scope_ref",
                            failure_class = ?NodeFailureClass::AuthorizationDenied,
                            "db saved-child scope resolution returned no valid scope_ref"
                        );
                        NodeFailure::new(
                            NodeFailureClass::AuthorizationDenied,
                            ReplaySafety::NoExternalEffect,
                        )
                    })?;
                Ok(Some(registered.clone()))
            }
            None if self.require_scope_ref => {
                tracing::warn!(
                    node_id = self.definition.id(),
                    reason = "scope_provider_missing",
                    failure_class = ?NodeFailureClass::AuthorizationDenied,
                    "db saved-child scope provider is missing for scoped node"
                );
                Err(NodeFailure::new(
                    NodeFailureClass::AuthorizationDenied,
                    ReplaySafety::NoExternalEffect,
                ))
            }
            None => Ok(None),
        }
    }

    async fn resolve_scope_ref_with_retry(
        &self,
        thread_id: &str,
        attempt_deadline: tokio::time::Instant,
    ) -> Result<Option<SavedChildScopeRef>, NodeFailure> {
        let mut retry = 0_usize;
        loop {
            match self.resolve_scope_ref(thread_id).await {
                Ok(scope_ref) => return Ok(scope_ref),
                Err(failure)
                    if failure.class == NodeFailureClass::DependencyUnavailable
                        && retry < self.max_scope_retries =>
                {
                    let backoff_ms = self
                        .scope_retry_base_ms
                        .saturating_mul(1_u64 << retry.min(10))
                        .min(MAX_SCOPE_RETRY_BACKOFF_MS);
                    let remaining =
                        attempt_deadline.saturating_duration_since(tokio::time::Instant::now());
                    if remaining <= Duration::from_millis(backoff_ms) {
                        return Err(failure);
                    }
                    tokio::time::sleep(Duration::from_millis(backoff_ms)).await;
                    retry += 1;
                }
                Err(failure) => return Err(failure),
            }
        }
    }

    fn remaining_budget(&self, max_ms: u64) -> Option<Duration> {
        let configured = self
            .settings_timeout_ms
            .map_or(max_ms, |ms| ms.min(max_ms))
            .max(1);
        let limit = Duration::from_millis(configured);
        match self.execution_deadline {
            Some(deadline) => {
                let remaining = deadline.checked_duration_since(tokio::time::Instant::now())?;
                if remaining.is_zero() {
                    None
                } else {
                    Some(limit.min(remaining))
                }
            }
            None => Some(limit),
        }
    }

    fn reconcile_budget(&self) -> Duration {
        let cap = Duration::from_millis(DB_RECONCILE_SESSION_WAIT_MS);
        match self.execution_deadline {
            Some(deadline) => deadline
                .checked_duration_since(tokio::time::Instant::now())
                .map_or(Duration::ZERO, |rem| cap.min(rem)),
            None => cap,
        }
    }

    fn emit_safe_log(&self, rows: u64, bytes: u64, started: Instant, digest_hex: &str) {
        let fields = DbActionLogFields {
            rule: self.rule.name(),
            rows,
            bytes,
            duration_ms: u64::try_from(started.elapsed().as_millis()).unwrap_or(u64::MAX),
            digest: digest_hex,
        };
        tracing::info!(
            event = "pipeline_db_action_completed",
            rule = fields.rule,
            rows = fields.rows,
            bytes = fields.bytes,
            duration_ms = fields.duration_ms,
            digest = fields.digest,
        );
    }

    async fn run_read(
        &self,
        bound: &[Vec<BoundDbParam>],
        started: Instant,
    ) -> Result<NodeOutput, NodeAttemptReportedFailure> {
        let Some(budget) = self.remaining_budget(DB_STATEMENT_TIMEOUT_MS) else {
            return Err(NodeFailure::new(
                NodeFailureClass::DeadlineInsufficient,
                ReplaySafety::NoExternalEffect,
            )
            .into());
        };
        let Some(stmt) = self.definition.statements().first() else {
            return Err(NodeFailure::new(
                NodeFailureClass::InvalidConfiguration,
                ReplaySafety::NoExternalEffect,
            )
            .into());
        };
        let params = bound.first().map_or(&[][..], Vec::as_slice);
        let outcome = self
            .executor
            .execute_read(
                &self.rule,
                &stmt.sql,
                params,
                self.definition.result(),
                budget,
            )
            .await
            .map_err(map_read_error)?;

        let (projected, row_count, byte_length) = match outcome {
            DbReadOutcome::Rows { rows, byte_length } => {
                let count = rows.len();
                (
                    json!({ "rows": rows, "row_count": count }),
                    count as u64,
                    byte_length as u64,
                )
            }
            DbReadOutcome::FirstRow { row, byte_length } => {
                let count = u64::from(row.is_some());
                (
                    row.map_or(Value::Null, Value::Object),
                    count,
                    byte_length as u64,
                )
            }
            DbReadOutcome::Scalar { value, byte_length } => {
                let count = u64::from(!value.is_null());
                (value, count, byte_length as u64)
            }
            DbReadOutcome::ArtifactJsonl { .. } => {
                return Err(map_read_error(DbActionError::InvalidConfiguration));
            }
        };
        let digest_hex = db_effect_id_hex(&self.definition.statements_digest());
        self.emit_safe_log(row_count, byte_length, started, &digest_hex);
        project_db_output(&self.definition, &self.state_types, projected).map_err(Into::into)
    }

    #[allow(
        clippy::too_many_lines,
        reason = "Keep crash reconciliation, write execution, and post-dispatch fallback in one linear flow."
    )]
    async fn run_write(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
        bound: &[Vec<BoundDbParam>],
        started: Instant,
    ) -> Result<NodeOutput, NodeAttemptReportedFailure> {
        let Some(marker_table) = self.rule.marker_table() else {
            return Err(NodeAttemptReportedFailure {
                failure: NodeFailure::new(
                    NodeFailureClass::InvalidConfiguration,
                    ReplaySafety::NoExternalEffect,
                ),
                terminal_code: Some(
                    elitea_faults::codes::PIPELINE_DB_MARKER_TABLE_MISSING.as_str(),
                ),
                failure_detail: None,
                retry_after_ms: None,
            });
        };
        let step = u64::try_from(context.step).map_err(|_| {
            NodeFailure::new(
                NodeFailureClass::InvalidInput,
                ReplaySafety::NoExternalEffect,
            )
        })?;
        let activation_id = db_node_activation_id(
            context,
            self.definition.id(),
            step,
            &self.binding_digest_bytes,
        );
        let stmt_digest = self.definition.statements_digest();
        let p_digest = params_digest(bound);
        let effect_id = db_effect_id(
            &self.execution_id,
            self.generation,
            &activation_id,
            &stmt_digest,
            &p_digest,
        );
        let effect_id_hex = db_effect_id_hex(&effect_id);
        let session_key = DbSessionKey {
            thread_id: context.config.thread_id.clone(),
            activation_id,
            attempt: authority.attempt(),
            effect_id_hex: effect_id_hex.clone(),
        };

        // Crash-recovery path: a prior worker appended Started and may have
        // recorded a backend session id before dying. Reconcile before ever
        // considering execution.
        if authority.recovering_started() {
            let recorded_session = self
                .session_journal
                .load_session(&session_key)
                .await
                .map_err(|_| {
                    NodeFailure::new(
                        NodeFailureClass::Unknown,
                        ReplaySafety::UnknownExternalEffect { effect_id },
                    )
                })?;
            let wait = self.reconcile_budget();
            if wait.is_zero() {
                return Err(NodeFailure::new(
                    NodeFailureClass::AttemptTimeout,
                    ReplaySafety::UnknownExternalEffect { effect_id },
                )
                .into());
            }
            match self
                .executor
                .reconcile_write(
                    &self.rule,
                    marker_table,
                    &effect_id_hex,
                    recorded_session,
                    wait,
                )
                .await
            {
                Ok(DbReconcileOutcome::Committed) => {
                    self.emit_safe_log(0, 0, started, &effect_id_hex);
                    return project_db_output(
                        &self.definition,
                        &self.state_types,
                        json!({ "committed": true, "affected_counts": Value::Null }),
                    )
                    .map_err(Into::into);
                }
                Ok(DbReconcileOutcome::VerifiedNoEffect) => {
                    // Marker absent and prior session gone: safe to execute once.
                }
                Ok(DbReconcileOutcome::MarkerTableMissing) => {
                    return Err(NodeAttemptReportedFailure {
                        failure: NodeFailure::new(
                            NodeFailureClass::InvalidConfiguration,
                            ReplaySafety::NoExternalEffect,
                        ),
                        terminal_code: Some(
                            elitea_faults::codes::PIPELINE_DB_MARKER_TABLE_MISSING.as_str(),
                        ),
                        failure_detail: None,
                        retry_after_ms: None,
                    });
                }
                Ok(DbReconcileOutcome::Undecidable) | Err(_) => {
                    return Err(NodeFailure::new(
                        NodeFailureClass::Unknown,
                        ReplaySafety::UnknownExternalEffect { effect_id },
                    )
                    .into());
                }
            }
        }

        let Some(budget) = self.remaining_budget(DB_WRITE_TRANSACTION_TIMEOUT_MS) else {
            return Err(NodeFailure::new(
                NodeFailureClass::DeadlineInsufficient,
                ReplaySafety::NoExternalEffect,
            )
            .into());
        };

        let stmt_pairs: Vec<(&str, &[BoundDbParam])> = self
            .definition
            .statements()
            .iter()
            .zip(bound.iter())
            .map(|(stmt, params)| (stmt.sql.as_str(), params.as_slice()))
            .collect();

        match self
            .executor
            .execute_write(
                &self.rule,
                &stmt_pairs,
                marker_table,
                &effect_id_hex,
                budget,
                self.session_journal.as_ref(),
                &session_key,
            )
            .await
        {
            Ok(outcome) => {
                let total_rows: u64 = outcome
                    .affected_counts
                    .iter()
                    .copied()
                    .fold(0_u64, u64::saturating_add);
                self.emit_safe_log(total_rows, 0, started, &effect_id_hex);
                project_db_output(
                    &self.definition,
                    &self.state_types,
                    json!({ "committed": true, "affected_counts": outcome.affected_counts }),
                )
                .map_err(Into::into)
            }
            Err(DbActionError::UnknownOutcome) => {
                // Connection dropped / timed out after session started: run
                // bounded reconciliation immediately before deciding R / I / C.
                // Never treat a journal read failure as "no recorded session":
                // fail closed to Class C so we never skip session-gone waiting.
                let recorded_session = self
                    .session_journal
                    .load_session(&session_key)
                    .await
                    .map_err(|_| {
                        NodeFailure::new(
                            NodeFailureClass::Unknown,
                            ReplaySafety::UnknownExternalEffect { effect_id },
                        )
                    })?;
                let wait = self.reconcile_budget();
                if !wait.is_zero()
                    && let Ok(outcome) = self
                        .executor
                        .reconcile_write(
                            &self.rule,
                            marker_table,
                            &effect_id_hex,
                            recorded_session,
                            wait,
                        )
                        .await
                {
                    match outcome {
                        DbReconcileOutcome::Committed => {
                            self.emit_safe_log(0, 0, started, &effect_id_hex);
                            return project_db_output(
                                &self.definition,
                                &self.state_types,
                                json!({ "committed": true, "affected_counts": Value::Null }),
                            )
                            .map_err(Into::into);
                        }
                        DbReconcileOutcome::VerifiedNoEffect => {
                            return Err(NodeFailure::new(
                                NodeFailureClass::DependencyUnavailable,
                                ReplaySafety::IdempotentEffectNotCommitted { effect_id },
                            )
                            .into());
                        }
                        DbReconcileOutcome::MarkerTableMissing => {
                            return Err(NodeAttemptReportedFailure {
                                failure: NodeFailure::new(
                                    NodeFailureClass::InvalidConfiguration,
                                    ReplaySafety::NoExternalEffect,
                                ),
                                terminal_code: Some(
                                    elitea_faults::codes::PIPELINE_DB_MARKER_TABLE_MISSING.as_str(),
                                ),
                                failure_detail: None,
                                retry_after_ms: None,
                            });
                        }
                        DbReconcileOutcome::Undecidable => {}
                    }
                }
                Err(NodeFailure::new(
                    NodeFailureClass::Unknown,
                    ReplaySafety::UnknownExternalEffect { effect_id },
                )
                .into())
            }
            Err(err) => Err(map_write_precommit_error(err)),
        }
    }
}

#[async_trait]
impl Node for DbActionAttempt {
    fn name(&self) -> &str {
        self.definition.id()
    }

    async fn execute(&self, _: &NodeContext) -> Result<NodeOutput, GraphError> {
        Err(GraphError::Other(
            "pipeline.db.recoverable_wrapper_required".to_owned(),
        ))
    }
}

impl DbActionAttempt {
    fn recovering_write_effect_id(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
        state_map: &BTreeMap<String, Value>,
    ) -> Option<[u8; 32]> {
        if self.definition.mode() != DbActionMode::Write || !authority.recovering_started() {
            return None;
        }
        let step = u64::try_from(context.step).unwrap_or(0);
        let activation_id = db_node_activation_id(
            context,
            self.definition.id(),
            step,
            &self.binding_digest_bytes,
        );
        let stmt_digest = self.definition.statements_digest();
        let p_digest = self
            .definition
            .resolve_bound_params(state_map)
            .map_or([0_u8; 32], |b| params_digest(&b));
        Some(db_effect_id(
            &self.execution_id,
            self.generation,
            &activation_id,
            &stmt_digest,
            &p_digest,
        ))
    }

    async fn verify_scope_before_dispatch(
        &self,
        thread_id: &str,
        recovering_write_effect: Option<[u8; 32]>,
    ) -> Result<(), NodeAttemptReportedFailure> {
        if self.scope_provider.is_none() && !self.require_scope_ref {
            return Ok(());
        }
        let max_ms = match self.definition.mode() {
            DbActionMode::Read => DB_STATEMENT_TIMEOUT_MS,
            DbActionMode::Write => DB_WRITE_TRANSACTION_TIMEOUT_MS,
        };
        let Some(budget) = self.remaining_budget(max_ms) else {
            let failure = if let Some(effect_id) = recovering_write_effect {
                NodeFailure::new(
                    NodeFailureClass::AttemptTimeout,
                    ReplaySafety::UnknownExternalEffect { effect_id },
                )
            } else {
                NodeFailure::new(
                    NodeFailureClass::DeadlineInsufficient,
                    ReplaySafety::NoExternalEffect,
                )
            };
            return Err(failure.into());
        };
        let attempt_deadline = tokio::time::Instant::now() + budget;
        if let Err(failure) = self
            .resolve_scope_ref_with_retry(thread_id, attempt_deadline)
            .await
        {
            let preserved = if let Some(effect_id) = recovering_write_effect {
                NodeFailure::new(
                    NodeFailureClass::Unknown,
                    ReplaySafety::UnknownExternalEffect { effect_id },
                )
            } else {
                failure
            };
            return Err(preserved.into());
        }
        Ok(())
    }
    async fn report_terminal_stop(
        &self,
        context: &NodeContext,
        code: &'static str,
        class: NodeFailureClass,
    ) -> Result<(), GraphError> {
        let fault_code = db_fault_for(Some(code), class);
        elitea_faults::fault!(
            tracing::Level::ERROR,
            code = fault_code,
            event = "pipeline_db_node_failed",
            node_id = self.definition.id(),
            graph_thread = context.config.thread_id.as_str(),
            graph_step = context.step,
            failure_class = ?class,
            error_code = code,
            execution_id = self.execution_id.as_str(),
            support_ref = self.execution_id.as_str()
        );
        if let Some(events) = &self.events {
            events.send_execution_failure(code).await.map_err(|_| {
                GraphError::Other("The pipeline failure channel closed.".to_owned())
            })?;
        }
        Ok(())
    }
}

#[async_trait]
impl NodeAttemptBody for DbActionAttempt {
    async fn execute_attempt(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
    ) -> Result<NodeOutput, NodeFailure> {
        self.execute_attempt_reported(context, authority)
            .await
            .map_err(|reported| reported.failure)
    }

    async fn execute_attempt_reported(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
    ) -> Result<NodeOutput, NodeAttemptReportedFailure> {
        self.execute_attempt_inner(context, authority)
            .await
            .map_err(with_db_terminal_code)
    }

    async fn report_terminal_failure(
        &self,
        context: &NodeContext,
        _: &NodeAttemptAuthority,
        code: &'static str,
    ) -> Result<(), GraphError> {
        self.report_terminal_stop(context, code, NodeFailureClass::Unknown)
            .await
    }

    async fn report_terminal_failure_classified(
        &self,
        context: &NodeContext,
        _: &NodeAttemptAuthority,
        code: &'static str,
        class: NodeFailureClass,
    ) -> Result<(), GraphError> {
        self.report_terminal_stop(context, code, class).await
    }

    async fn report_restored_terminal_failure(
        &self,
        context: &NodeContext,
        class: NodeFailureClass,
    ) -> Result<(), GraphError> {
        let fault_code = db_fault_for(None, class);
        let code = if class == NodeFailureClass::Cancelled {
            "pipeline.node_recovery.cancelled"
        } else {
            fault_code.as_str()
        };
        self.report_terminal_stop(context, code, class).await
    }

    fn retry_deadline_budget(&self) -> Option<(u64, u64)> {
        let deadline = self.execution_deadline?;
        let remaining_ms = deadline
            .checked_duration_since(tokio::time::Instant::now())
            .map_or(0, |d| u64::try_from(d.as_millis()).unwrap_or(u64::MAX));
        Some((remaining_ms, 1))
    }
}

impl DbActionAttempt {
    async fn execute_attempt_inner(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
    ) -> Result<NodeOutput, NodeAttemptReportedFailure> {
        if !authority.matches(
            self.definition.id(),
            self.definition.config_digest(),
            context.step,
        ) {
            return Err(NodeFailure::new(
                NodeFailureClass::InvalidInput,
                ReplaySafety::NoExternalEffect,
            )
            .into());
        }

        let started = Instant::now();
        let state_map = state_to_btree(&context.state);
        // SEC-5E4-02: compute `effect_id` upfront for crash-reclaimed writes so
        // pre-reconciliation failures never downgrade to `NoExternalEffect`.
        let recovering_write_effect =
            self.recovering_write_effect_id(context, authority, &state_map);

        if context
            .config
            .parent_context
            .as_ref()
            .is_some_and(|parent| parent.is_cancelled())
        {
            let failure = if let Some(effect_id) = recovering_write_effect {
                NodeFailure::new(
                    NodeFailureClass::Unknown,
                    ReplaySafety::UnknownExternalEffect { effect_id },
                )
            } else {
                NodeFailure::new(NodeFailureClass::Cancelled, ReplaySafety::NoExternalEffect)
            };
            return Err(failure.into());
        }

        self.verify_scope_before_dispatch(&context.config.thread_id, recovering_write_effect)
            .await?;

        let bound = self
            .definition
            .resolve_bound_params(&state_map)
            .map_err(|_| {
                if let Some(effect_id) = recovering_write_effect {
                    NodeFailure::new(
                        NodeFailureClass::Unknown,
                        ReplaySafety::UnknownExternalEffect { effect_id },
                    )
                } else {
                    NodeFailure::new(
                        NodeFailureClass::InvalidInput,
                        ReplaySafety::NoExternalEffect,
                    )
                }
            })?;

        match self.definition.mode() {
            DbActionMode::Read => self.run_read(&bound, started).await,
            DbActionMode::Write => self.run_write(context, authority, &bound, started).await,
        }
    }
}

/// SEC-5E4-03: derive the DB node's `activation_id`. At the pipeline root
/// (`APPLICATION_VISIT_STATE_KEY` absent/null) this returns the exact
/// `db_activation_id` unchanged; inside a saved child pipeline it folds the
/// per-visit `APPLICATION_VISIT_STATE_KEY` digest so parent-loop revisits on
/// the same `(thread_id, step)` produce distinct `activation_id`, `<marker_table>`
/// `effect_id`, and `d1:` `DbSessionJournal` keys.
pub(crate) fn db_node_activation_id(
    context: &NodeContext,
    node_id: &str,
    step: u64,
    binding_digest: &[u8; 32],
) -> String {
    let base = db_activation_id(&context.config.thread_id, node_id, step, binding_digest);
    let Some(visit) = context
        .state
        .get(super::application::APPLICATION_VISIT_STATE_KEY)
        .and_then(Value::as_str)
        .filter(|v| !v.is_empty())
    else {
        return base;
    };
    let mut ctx = ring::digest::Context::new(&ring::digest::SHA256);
    ctx.update(b"elitea.db_action.child_visit_activation.v1\0");
    ctx.update(base.as_bytes());
    ctx.update(b"\0");
    ctx.update(visit.as_bytes());
    let digest = ctx.finish();
    let mut out = String::with_capacity(64);
    for byte in digest.as_ref() {
        use std::fmt::Write as _;
        let _ = write!(&mut out, "{byte:02x}");
    }
    out
}

/// Read-only owning projector for DB Action recovery receipts
/// (`DB_RECEIPT_AUDIENCE`). Never dispatches any database query.
pub(crate) struct DbActionCommittedProjector {
    definition: DbActionNodeDefinition,
    state_types: BTreeMap<String, String>,
    execution_id: String,
    generation: u64,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct DbActionReceiptV1 {
    schema_version: String,
    effect_id: String,
    activation_id: String,
    binding_digest: String,
    state: String,
    #[serde(default)]
    output: Option<Value>,
}

impl DbActionCommittedProjector {
    pub(crate) fn new(
        definition: DbActionNodeDefinition,
        state_types: BTreeMap<String, String>,
        execution_id: String,
        generation: u64,
    ) -> Result<Self, &'static str> {
        if definition.output_keys().len() != 1 {
            return Err("DB node requires exactly one output key");
        }
        Ok(Self {
            definition,
            state_types,
            execution_id,
            generation,
        })
    }

    fn verify_receipt(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
        proof: &NodeRecoveryOwnerProof,
        receipt_wire: &[u8],
        expected_state: &str,
    ) -> Result<DbActionReceiptV1, NodeFailure> {
        let deny = || {
            NodeFailure::new(
                NodeFailureClass::AuthorizationDenied,
                ReplaySafety::NoExternalEffect,
            )
        };
        if proof.execution_id != self.execution_id
            || proof.generation != self.generation
            || !authority.matches(
                self.definition.id(),
                self.definition.config_digest(),
                context.step,
            )
        {
            return Err(deny());
        }
        let receipt: DbActionReceiptV1 =
            serde_json::from_slice(receipt_wire).map_err(|_| deny())?;
        if receipt.schema_version != DB_RECEIPT_SCHEMA
            || receipt.state != expected_state
            || receipt.effect_id != proof.effect_id
        {
            return Err(deny());
        }
        let binding_bytes = decode_hex_32(&receipt.binding_digest).ok_or_else(deny)?;
        let step = u64::try_from(context.step).map_err(|_| deny())?;
        let state_map = state_to_btree(&context.state);
        let bound = self
            .definition
            .resolve_bound_params(&state_map)
            .map_err(|_| deny())?;
        let expected_activation =
            db_node_activation_id(context, self.definition.id(), step, &binding_bytes);
        let expected_effect = db_effect_id_hex(&db_effect_id(
            &self.execution_id,
            self.generation,
            &expected_activation,
            &self.definition.statements_digest(),
            &params_digest(&bound),
        ));
        if receipt.activation_id != expected_activation || receipt.effect_id != expected_effect {
            return Err(deny());
        }
        Ok(receipt)
    }
}

#[async_trait]
impl Node for DbActionCommittedProjector {
    fn name(&self) -> &str {
        self.definition.id()
    }

    async fn execute(&self, _: &NodeContext) -> Result<NodeOutput, GraphError> {
        Err(GraphError::Other(
            "pipeline.db.committed_projector_read_only".to_owned(),
        ))
    }
}

impl NodeResultRecovery for DbActionCommittedProjector {
    fn verify_no_effect_receipt(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
        proof: &NodeRecoveryOwnerProof,
        owner_wire: &[u8],
    ) -> Result<(), NodeFailure> {
        let deny = || {
            NodeFailure::new(
                NodeFailureClass::AuthorizationDenied,
                ReplaySafety::NoExternalEffect,
            )
        };
        if proof.kind != NodeRecoveryOwnerProofKind::VerifiedNoEffect
            || !proof.matches_owner_receipt_bytes(owner_wire)
            || proof
                .owner_receipt_ref
                .as_ref()
                .is_none_or(|r| r.required_grant_audience != DB_RECEIPT_AUDIENCE)
        {
            return Err(deny());
        }
        let _ = self.verify_receipt(context, authority, proof, owner_wire, "verified_no_effect")?;
        Ok(())
    }

    fn project_committed_result(
        &self,
        context: &NodeContext,
        authority: &NodeAttemptAuthority,
        proof: &NodeRecoveryOwnerProof,
        receipt_wire: &[u8],
    ) -> Result<NodeOutput, NodeFailure> {
        let deny = || {
            NodeFailure::new(
                NodeFailureClass::AuthorizationDenied,
                ReplaySafety::NoExternalEffect,
            )
        };
        if proof.kind != NodeRecoveryOwnerProofKind::CommittedResult
            || !proof.matches_result_bytes(receipt_wire)
            || proof
                .result_ref
                .as_ref()
                .is_none_or(|r| r.required_grant_audience != DB_RECEIPT_AUDIENCE)
        {
            return Err(deny());
        }
        let receipt = self.verify_receipt(context, authority, proof, receipt_wire, "committed")?;
        let output = receipt
            .output
            .unwrap_or_else(|| json!({ "committed": true, "affected_counts": Value::Null }));
        project_db_output(&self.definition, &self.state_types, output)
    }
}

fn state_to_btree(state: &State) -> BTreeMap<String, Value> {
    state.iter().map(|(k, v)| (k.clone(), v.clone())).collect()
}

fn project_db_output(
    definition: &DbActionNodeDefinition,
    state_types: &BTreeMap<String, String>,
    projected: Value,
) -> Result<NodeOutput, NodeFailure> {
    let Some(output_key) = definition.output_keys().first() else {
        return Err(NodeFailure::new(
            NodeFailureClass::InvalidResult,
            ReplaySafety::NoExternalEffect,
        ));
    };
    let declared = state_types.get(output_key).map_or("any", String::as_str);
    let value = match declared {
        "str" => match projected {
            Value::String(s) => Value::String(s),
            other => {
                let bytes = canonical::to_vec(&other).map_err(|_| {
                    NodeFailure::new(
                        NodeFailureClass::InvalidResult,
                        ReplaySafety::NoExternalEffect,
                    )
                })?;
                let text = String::from_utf8(bytes).map_err(|_| {
                    NodeFailure::new(
                        NodeFailureClass::InvalidResult,
                        ReplaySafety::NoExternalEffect,
                    )
                })?;
                Value::String(text)
            }
        },
        "dict" => match projected {
            Value::Object(_) | Value::Null => projected,
            _ => {
                return Err(NodeFailure::new(
                    NodeFailureClass::InvalidResult,
                    ReplaySafety::NoExternalEffect,
                ));
            }
        },
        "list" => match projected {
            Value::Array(_) | Value::Null => projected,
            _ => {
                return Err(NodeFailure::new(
                    NodeFailureClass::InvalidResult,
                    ReplaySafety::NoExternalEffect,
                ));
            }
        },
        "int" => match projected {
            Value::Number(ref n) if n.is_i64() => projected,
            Value::Null => Value::Null,
            _ => {
                return Err(NodeFailure::new(
                    NodeFailureClass::InvalidResult,
                    ReplaySafety::NoExternalEffect,
                ));
            }
        },
        "bool" => match projected {
            Value::Bool(_) | Value::Null => projected,
            _ => {
                return Err(NodeFailure::new(
                    NodeFailureClass::InvalidResult,
                    ReplaySafety::NoExternalEffect,
                ));
            }
        },
        _ => projected,
    };
    Ok(NodeOutput::new().with_update(output_key, value))
}

fn db_fault_for(
    terminal_code: Option<&'static str>,
    class: NodeFailureClass,
) -> elitea_faults::Code {
    use elitea_faults::codes;
    match terminal_code {
        Some(code) if code == codes::PIPELINE_DB_RESULT_TOO_LARGE.as_str() => {
            codes::PIPELINE_DB_RESULT_TOO_LARGE
        }
        Some(code) if code == codes::PIPELINE_DB_MARKER_TABLE_MISSING.as_str() => {
            codes::PIPELINE_DB_MARKER_TABLE_MISSING
        }
        Some(code) if code == codes::PIPELINE_DB_EGRESS_REFUSED.as_str() => {
            codes::PIPELINE_DB_EGRESS_REFUSED
        }
        Some(code) if code == codes::PIPELINE_DB_UNAVAILABLE.as_str() => {
            codes::PIPELINE_DB_UNAVAILABLE
        }
        Some(code) if code == codes::PIPELINE_DB_TIMEOUT.as_str() => codes::PIPELINE_DB_TIMEOUT,
        _ => match class {
            NodeFailureClass::AuthorizationDenied | NodeFailureClass::AuthenticationDenied => {
                codes::PIPELINE_DB_EGRESS_REFUSED
            }
            NodeFailureClass::DependencyUnavailable => codes::PIPELINE_DB_UNAVAILABLE,
            NodeFailureClass::AttemptTimeout | NodeFailureClass::DeadlineInsufficient => {
                codes::PIPELINE_DB_TIMEOUT
            }
            _ => codes::PIPELINE_DB_FAILED,
        },
    }
}

fn with_db_terminal_code(mut reported: NodeAttemptReportedFailure) -> NodeAttemptReportedFailure {
    if reported.terminal_code.is_none() {
        let code = if reported.failure.class == NodeFailureClass::Cancelled {
            "pipeline.node_recovery.cancelled"
        } else {
            db_fault_for(None, reported.failure.class).as_str()
        };
        reported.terminal_code = Some(code);
    }
    reported
}

fn map_read_error(error: DbActionError) -> NodeAttemptReportedFailure {
    use elitea_faults::codes;
    let reported = |failure: NodeFailure, code: &'static str| NodeAttemptReportedFailure {
        failure,
        terminal_code: Some(code),
        failure_detail: None,
        retry_after_ms: None,
    };
    match error {
        DbActionError::PolicyDenied
        | DbActionError::EgressRefused
        | DbActionError::Authorization => reported(
            NodeFailure::new(
                NodeFailureClass::AuthorizationDenied,
                ReplaySafety::NoExternalEffect,
            ),
            codes::PIPELINE_DB_EGRESS_REFUSED.as_str(),
        ),
        DbActionError::Authentication => reported(
            NodeFailure::new(
                NodeFailureClass::AuthenticationDenied,
                ReplaySafety::NoExternalEffect,
            ),
            codes::PIPELINE_DB_EGRESS_REFUSED.as_str(),
        ),
        DbActionError::InvalidConfiguration
        | DbActionError::NotFound
        | DbActionError::MarkerTableMissing => reported(
            NodeFailure::new(
                NodeFailureClass::InvalidConfiguration,
                ReplaySafety::NoExternalEffect,
            ),
            codes::PIPELINE_DB_FAILED.as_str(),
        ),
        DbActionError::InvalidInput | DbActionError::UnsupportedType => reported(
            NodeFailure::new(
                NodeFailureClass::InvalidInput,
                ReplaySafety::NoExternalEffect,
            ),
            "pipeline.input_invalid",
        ),
        DbActionError::ResultTooLarge => reported(
            NodeFailure::new(
                NodeFailureClass::InvalidResult,
                ReplaySafety::NoExternalEffect,
            ),
            codes::PIPELINE_DB_RESULT_TOO_LARGE.as_str(),
        ),
        DbActionError::StatementTimeout => reported(
            NodeFailure::new(
                NodeFailureClass::AttemptTimeout,
                ReplaySafety::NoExternalEffect,
            ),
            codes::PIPELINE_DB_TIMEOUT.as_str(),
        ),
        DbActionError::DependencyUnavailable => reported(
            NodeFailure::new(
                NodeFailureClass::DependencyUnavailable,
                ReplaySafety::NoExternalEffect,
            ),
            codes::PIPELINE_DB_UNAVAILABLE.as_str(),
        ),
        DbActionError::Cancelled => reported(
            NodeFailure::new(NodeFailureClass::Cancelled, ReplaySafety::NoExternalEffect),
            "pipeline.node_recovery.cancelled",
        ),
        DbActionError::InvalidResponse | DbActionError::UnknownOutcome => reported(
            NodeFailure::new(
                NodeFailureClass::InvalidResult,
                ReplaySafety::NoExternalEffect,
            ),
            codes::PIPELINE_DB_FAILED.as_str(),
        ),
    }
}

fn map_write_precommit_error(error: DbActionError) -> NodeAttemptReportedFailure {
    match error {
        DbActionError::MarkerTableMissing => NodeAttemptReportedFailure {
            failure: NodeFailure::new(
                NodeFailureClass::InvalidConfiguration,
                ReplaySafety::NoExternalEffect,
            ),
            terminal_code: Some(elitea_faults::codes::PIPELINE_DB_MARKER_TABLE_MISSING.as_str()),
            failure_detail: None,
            retry_after_ms: None,
        },
        other => map_read_error(other),
    }
}

fn decode_hex_32(value: &str) -> Option<[u8; 32]> {
    if value.len() != 64 {
        return None;
    }
    let mut out = [0_u8; 32];
    for (index, byte) in out.iter_mut().enumerate() {
        let pair = value.get(index * 2..index * 2 + 2)?;
        if pair
            .bytes()
            .any(|digit| !matches!(digit, b'0'..=b'9' | b'a'..=b'f'))
        {
            return None;
        }
        *byte = u8::from_str_radix(pair, 16).ok()?;
    }
    if out.iter().all(|byte| *byte == 0) {
        return None;
    }
    Some(out)
}
