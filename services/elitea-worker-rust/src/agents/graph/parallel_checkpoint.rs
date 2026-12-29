//! Lifecycle metadata inside the existing claim-fenced ADK checkpoints.

use std::collections::BTreeSet;
use std::sync::{Arc, Mutex};

use adk_rust::graph::checkpoint::RetentionPolicy;
use adk_rust::graph::interrupt::Interrupt;
use adk_rust::graph::{Checkpoint, Checkpointer, GraphError, Node, NodeContext, NodeOutput, State};
use async_trait::async_trait;
use elitea_agent_runtime::graph::fanout::run_budget::{ParkedOccurrenceKey, RunFanoutBudget};
use serde::{Deserialize, Serialize};

use super::{
    ParallelActivation, ParallelCheckpointAppender, ParallelCheckpointAuthority,
    ParallelChildOrigin, ParentHead, business_state, is_lease_lost, parallel_error, validate_state,
    validate_values,
};

/// V3 freezes children only: cards, decisions and denials live on the child
/// checkpoints and in Main's ledger, never on the parent.
pub(crate) const OCCURRENCE_KEY: &str = "elitea.graph.parallel.occurrence.v3";
/// Earlier formats: v1 froze no child identity; v2 kept a complete-set
/// decision record on the parent. Both are refused by type.
const LEGACY_OCCURRENCE_KEYS: [&str; 2] = [
    "elitea.graph.parallel.occurrence.v1",
    "elitea.graph.parallel.occurrence.v2",
];
const BRANCH_RECEIPT_KEY: &str = "elitea.graph.parallel.branch-receipt.v1";
/// The checkpoint a receipt was written for. ADK carries a loaded checkpoint's
/// metadata into the next save, so a receipt on any other checkpoint is a copy.
const BRANCH_RECEIPT_CHECKPOINT_KEY: &str = "elitea.graph.parallel.branch-receipt-checkpoint.v1";

#[derive(Clone, Debug, Deserialize, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(super) struct FrozenBranchInput {
    pub(super) branch_id: String,
    pub(super) node: String,
    pub(super) ordinal: usize,
    pub(super) owned_definition_digest: [u8; 32],
    pub(super) input_digest: [u8; 32],
    pub(super) input: State,
}

#[derive(Clone, Deserialize, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(super) struct FrozenOccurrence {
    pub(super) activation: ParallelActivation,
    pub(super) branches: Vec<FrozenBranchInput>,
    pub(super) origin: ParallelChildOrigin,
    pub(super) child_threads: Vec<String>,
}

pub(crate) use elitea_agent_runtime::graph::fanout_budget::MAX_PARENT_ROWS_PER_VISIT;

/// Acyclic RAII carrier keeping branch in-memory `ThreadReservationGuard`
/// leases alive until the join checkpoint transaction commits in Postgres.
///
/// Must NEVER retain `ParallelBranchRuntime` or `ParallelOccurrenceCheckpointer`
/// so no strong `Arc` cycle can form when a join save fails.
pub(crate) struct DeferredBranchLeases {
    stores: Vec<Arc<dyn Checkpointer>>,
    tool_pipelines:
        Vec<Arc<dyn crate::agents::graph::tool_pipeline_threads::ToolPipelineAdmission>>,
    run_budget: Option<Arc<RunFanoutBudget>>,
    parked_key: Option<ParkedOccurrenceKey>,
    live_threads: Vec<String>,
    committed: bool,
}

impl DeferredBranchLeases {
    pub(super) fn new(
        stores: Vec<Arc<dyn Checkpointer>>,
        tool_pipelines: Vec<
            Arc<dyn crate::agents::graph::tool_pipeline_threads::ToolPipelineAdmission>,
        >,
        run_budget: Option<Arc<RunFanoutBudget>>,
        parked_key: Option<ParkedOccurrenceKey>,
        live_threads: Vec<String>,
    ) -> Self {
        Self {
            stores,
            tool_pipelines,
            run_budget,
            parked_key,
            live_threads,
            committed: false,
        }
    }

    pub(crate) fn commit_and_release(mut self) {
        self.committed = true;
        if let (Some(budget), Some(key)) = (&self.run_budget, &self.parked_key) {
            let _ = budget.unretain_parked_occurrence(key);
        }
        self.tool_pipelines.clear();
        self.stores.clear();
    }
}

impl Drop for DeferredBranchLeases {
    fn drop(&mut self) {
        if !self.committed
            && let Some(budget) = &self.run_budget
            && !self.live_threads.is_empty()
        {
            // Pin before fields drop so refcount goes 1 -> 2 -> 1 with zero dip to 0.
            let _ = budget.retain_parked_threads(self.live_threads.iter().map(String::as_str));
        }
    }
}

/// One node visit's parent-write accounting and durable settlement metadata.
struct ParentVisit {
    activation: ParallelActivation,
    rows: usize,
    origin: ParallelChildOrigin,
    child_threads: Vec<String>,
}

/// Give this wrapper to both the parent graph and the branch runtime.
/// The inner store must supply atomic expected-parent append and writer fencing.
pub(crate) struct ParallelOccurrenceCheckpointer {
    inner: Arc<dyn ParallelCheckpointAppender>,
    visit: Mutex<Option<ParentVisit>>,
    deferred_join_leases: Mutex<Vec<(ParallelActivation, DeferredBranchLeases)>>,
}

impl ParallelOccurrenceCheckpointer {
    pub(crate) fn new(inner: Arc<dyn ParallelCheckpointAppender>) -> Self {
        Self {
            inner,
            visit: Mutex::new(None),
            deferred_join_leases: Mutex::new(Vec::new()),
        }
    }

    #[cfg(test)]
    pub(super) fn open_visit_for_test(
        &self,
        activation: &ParallelActivation,
        rows: usize,
        origin: ParallelChildOrigin,
        child_threads: Vec<String>,
    ) -> Result<(), GraphError> {
        self.open_visit(activation, rows, origin, child_threads)
    }

    fn open_visit(
        &self,
        activation: &ParallelActivation,
        rows: usize,
        origin: ParallelChildOrigin,
        child_threads: Vec<String>,
    ) -> Result<(), GraphError> {
        *self.visit.lock().map_err(|_| occurrence_error())? = Some(ParentVisit {
            activation: activation.clone(),
            rows,
            origin,
            child_threads,
        });
        Ok(())
    }

    /// Count one parent row against the open visit, refusing it past the budget.
    fn charge_row(&self, activation: &ParallelActivation) -> Result<(), GraphError> {
        let mut visit = self.visit.lock().map_err(|_| occurrence_error())?;
        if let Some(open) = visit.as_mut().filter(|open| open.activation == *activation) {
            if open.rows >= MAX_PARENT_ROWS_PER_VISIT {
                return Err(parallel_error(
                    "graph.parallel.parent_write_budget_exhausted",
                    "the parallel activation exceeded its parent checkpoint write budget",
                ));
            }
            open.rows += 1;
        }
        Ok(())
    }

    fn clear_visit(&self, activation: &ParallelActivation) {
        if let Ok(mut visit) = self.visit.lock()
            && visit
                .as_ref()
                .is_some_and(|open| open.activation == *activation)
        {
            *visit = None;
        }
    }

    pub(super) fn defer_join_leases(
        &self,
        activation: ParallelActivation,
        leases: DeferredBranchLeases,
    ) {
        let replaced = {
            let Ok(mut pending) = self.deferred_join_leases.lock() else {
                // Fail closed by dropping leases uncommitted outside the lock.
                return;
            };
            if let Some(pos) = pending
                .iter()
                .position(|(existing, _)| *existing == activation)
            {
                let (_, previous) = pending.remove(pos);
                pending.push((activation, leases));
                Some(previous)
            } else {
                pending.push((activation, leases));
                None
            }
        };
        drop(replaced);
    }

    fn take_deferred_join_leases(
        &self,
        activation: &ParallelActivation,
    ) -> Vec<DeferredBranchLeases> {
        let Ok(mut pending) = self.deferred_join_leases.lock() else {
            return Vec::new();
        };
        let mut matched = Vec::new();
        let mut index = 0;
        while index < pending.len() {
            if pending[index].0 == *activation {
                matched.push(pending.remove(index).1);
            } else {
                index += 1;
            }
        }
        matched
    }

    /// Settle durable writer rows for an occurrence that stopped or failed
    /// before joining. Clears `visit` only after durable settlement succeeds.
    pub(super) async fn settle_stopped(
        &self,
        activation: &ParallelActivation,
        extra_descendant_roots: &[String],
    ) -> Result<(), GraphError> {
        let snapshot = self
            .visit
            .lock()
            .map_err(|_| occurrence_error())?
            .as_ref()
            .filter(|open| open.activation == *activation)
            .map(|open| (open.origin.clone(), open.child_threads.clone()));
        let Some((origin, mut combined)) = snapshot else {
            return Ok(());
        };
        let mut seen: BTreeSet<String> = combined.iter().cloned().collect();
        for root in extra_descendant_roots {
            if seen.insert(root.clone()) {
                combined.push(root.clone());
            }
        }
        self.inner
            .settle_stopped_occurrence(&activation.root_thread_id, &origin, &combined)
            .await?;
        self.clear_visit(activation);
        Ok(())
    }

    /// Freeze the occurrence, or return the one already frozen. `admit` runs
    /// only before a first freeze (W3-2 D3): a refusal freezes, journals and
    /// starts nothing, and an occurrence frozen before a restart is never
    /// re-admitted (its children may have started).
    pub(super) async fn freeze<T>(
        &self,
        activation: &ParallelActivation,
        context: &NodeContext,
        branches: Vec<FrozenBranchInput>,
        origin: ParallelChildOrigin,
        child_threads: Vec<String>,
        admit: impl FnOnce() -> Result<T, GraphError> + Send,
    ) -> Result<(FrozenOccurrence, Option<T>), GraphError> {
        let expected = FrozenOccurrence {
            activation: activation.clone(),
            branches,
            origin,
            child_threads,
        };
        validate_state(&context.state)?;
        let latest = self.inner.load(&activation.root_thread_id).await?;
        if let Some(checkpoint) = latest.as_ref() {
            super::structure::validate_checkpoint(checkpoint)?;
            validate_freeze_parent(checkpoint, activation, context)?;
            if checkpoint.step == context.step {
                // Only this activation's own frontier can hold its legacy occurrence.
                refuse_legacy(checkpoint)?;
            }
            if checkpoint.step == context.step && checkpoint.metadata.contains_key(OCCURRENCE_KEY) {
                let frozen = occurrence_from(checkpoint, activation)?;
                if frozen.activation != expected.activation || frozen.branches != expected.branches
                {
                    return Err(occurrence_error());
                }
                self.open_visit(
                    activation,
                    0,
                    frozen.origin.clone(),
                    frozen.child_threads.clone(),
                )?;
                return Ok((frozen, None));
            }
        }
        validate_lineage(&expected, activation)?;
        let admitted = admit()?;
        let mut checkpoint = match latest.as_ref() {
            Some(checkpoint) if checkpoint.step == context.step => checkpoint.clone(),
            _ => Checkpoint::new(
                &activation.root_thread_id,
                context.state.clone(),
                context.step,
                vec![activation.node_id.clone()],
            ),
        };
        refresh_identity(&mut checkpoint);
        checkpoint.metadata.insert(
            OCCURRENCE_KEY.to_owned(),
            serde_json::to_value(&expected).map_err(|_| occurrence_error())?,
        );
        super::structure::validate_checkpoint(&checkpoint)?;
        self.inner
            .append_after(latest.as_ref(), &checkpoint)
            .await?;
        self.open_visit(
            activation,
            1,
            expected.origin.clone(),
            expected.child_threads.clone(),
        )?;
        Ok((expected, Some(admitted)))
    }

    async fn head_state(&self, head: &ParentHead) -> Result<State, GraphError> {
        if let Some(snapshot) = head.snapshot.as_deref() {
            return Ok(snapshot.state.clone());
        }
        let parent = self
            .inner
            .load_by_id(&head.checkpoint_id)
            .await?
            .filter(|parent| {
                parent.checkpoint_id == head.checkpoint_id && parent.thread_id == head.thread_id
            })
            .ok_or_else(occurrence_error)?;
        super::structure::validate_checkpoint(&parent)?;
        Ok(parent.state)
    }
}

fn validate_freeze_parent(
    checkpoint: &Checkpoint,
    activation: &ParallelActivation,
    context: &NodeContext,
) -> Result<(), GraphError> {
    if checkpoint.thread_id != activation.root_thread_id
        || checkpoint.step > context.step
        || (checkpoint.step == context.step
            && (checkpoint.pending_nodes.as_slice() != [activation.node_id.as_str()]
                || business_state(&checkpoint.state) != business_state(&context.state)))
    {
        return Err(occurrence_error());
    }
    Ok(())
}

pub(super) fn occurrence_from(
    checkpoint: &Checkpoint,
    activation: &ParallelActivation,
) -> Result<FrozenOccurrence, GraphError> {
    super::structure::validate_checkpoint(checkpoint)?;
    occurrence_in(
        &checkpoint.thread_id,
        checkpoint.step,
        &checkpoint.pending_nodes,
        &checkpoint.metadata,
        activation,
    )
}

/// The same proof from a parent head, which carries no business state.
fn occurrence_from_head(
    head: &ParentHead,
    activation: &ParallelActivation,
) -> Result<FrozenOccurrence, GraphError> {
    validate_values(head.metadata.values())?;
    occurrence_in(
        &head.thread_id,
        head.step,
        &head.pending_nodes,
        &head.metadata,
        activation,
    )
}

fn occurrence_in(
    thread_id: &str,
    step: usize,
    pending_nodes: &[String],
    metadata: &std::collections::HashMap<String, serde_json::Value>,
    activation: &ParallelActivation,
) -> Result<FrozenOccurrence, GraphError> {
    refuse_legacy_metadata(metadata)?;
    let raw = metadata.get(OCCURRENCE_KEY).ok_or_else(occurrence_error)?;
    let occurrence: FrozenOccurrence =
        serde_json::from_value(raw.clone()).map_err(|_| occurrence_error())?;
    if thread_id != activation.root_thread_id
        || occurrence.activation != *activation
        || u64::try_from(step).map_err(|_| occurrence_error())? != activation.step
        || pending_nodes != [activation.node_id.as_str()]
    {
        return Err(occurrence_error());
    }
    validate_lineage(&occurrence, activation)?;
    Ok(occurrence)
}

/// The previous occurrence format froze no child identity. Refuse it by type.
fn refuse_legacy(checkpoint: &Checkpoint) -> Result<(), GraphError> {
    refuse_legacy_metadata(&checkpoint.metadata)
}

fn refuse_legacy_metadata(
    metadata: &std::collections::HashMap<String, serde_json::Value>,
) -> Result<(), GraphError> {
    if LEGACY_OCCURRENCE_KEYS
        .iter()
        .any(|key| metadata.contains_key(*key))
    {
        return Err(parallel_error(
            "graph.parallel.unsupported_occurrence",
            "the parallel occurrence format is no longer supported",
        ));
    }
    Ok(())
}

fn validate_lineage(
    occurrence: &FrozenOccurrence,
    activation: &ParallelActivation,
) -> Result<(), GraphError> {
    occurrence
        .origin
        .validate()
        .map_err(|_| occurrence_error())?;
    let threads = &occurrence.child_threads;
    if threads.len() != occurrence.branches.len()
        || threads.iter().any(|thread| {
            thread.is_empty()
                || thread.len()
                    > crate::agents::pipeline::scoped_applications::MAX_CHECKPOINT_THREAD_BYTES
                || thread.chars().any(char::is_control)
                || *thread == activation.root_thread_id
        })
        || threads.iter().collect::<BTreeSet<_>>().len() != threads.len()
    {
        return Err(occurrence_error());
    }
    Ok(())
}

fn refresh_identity(checkpoint: &mut Checkpoint) {
    let fresh = Checkpoint::new(
        &checkpoint.thread_id,
        checkpoint.state.clone(),
        checkpoint.step,
        checkpoint.pending_nodes.clone(),
    );
    // A new Parallel revision consumes the prior graph-call append marker.
    // Its graph-call receipts remain owned by the same exact scope.
    checkpoint
        .metadata
        .remove(crate::agents::pipeline::scope_receipts::GRAPH_CALL_REVISION_METADATA_KEY);
    checkpoint.checkpoint_id = fresh.checkpoint_id;
    checkpoint.created_at = fresh.created_at;
}

#[async_trait]
impl Checkpointer for ParallelOccurrenceCheckpointer {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        // One head read replaces the by-id probe and full latest load.
        let probe = self
            .inner
            .probe_parent(&checkpoint.thread_id, &checkpoint.checkpoint_id)
            .await?;
        // An exact immutable replay must retain its original bytes. In particular,
        // do not attach a later occurrence envelope to a pre-freeze checkpoint ID.
        if probe.candidate_exists {
            return self.inner.append_after(None, checkpoint).await;
        }
        super::structure::validate_checkpoint(checkpoint)?;
        let mut candidate = checkpoint.clone();
        let latest = probe.latest;
        let mut closing_activation = None;
        if let Some(previous) = latest.as_ref() {
            validate_values(previous.metadata.values())?;
            if previous.thread_id != checkpoint.thread_id || checkpoint.step < previous.step {
                return Err(occurrence_error());
            }
            if let Some(raw) = previous.metadata.get(OCCURRENCE_KEY) {
                let occurrence: FrozenOccurrence =
                    serde_json::from_value(raw.clone()).map_err(|_| occurrence_error())?;
                occurrence_from_head(previous, &occurrence.activation)?;
                let step =
                    usize::try_from(occurrence.activation.step).map_err(|_| occurrence_error())?;
                if checkpoint.step == step
                    && checkpoint.pending_nodes.as_slice()
                        == [occurrence.activation.node_id.as_str()]
                {
                    // A re-save at the activation frontier (a pause) must keep the
                    // parent's business state. Only this rare path reads state.
                    let parent_state = self.head_state(previous).await?;
                    if business_state(&checkpoint.state) != business_state(&parent_state) {
                        return Err(occurrence_error());
                    }
                    // The pause row carries the frozen occurrence unchanged.
                    self.charge_row(&occurrence.activation)?;
                    candidate
                        .metadata
                        .insert(OCCURRENCE_KEY.to_owned(), raw.clone());
                } else {
                    // The join row closes the visit strictly after commit.
                    self.charge_row(&occurrence.activation)?;
                    closing_activation = Some(occurrence.activation);
                    candidate.metadata.remove(OCCURRENCE_KEY);
                }
            }
        }
        super::structure::validate_checkpoint(&candidate)?;
        let saved_id = self
            .inner
            .append_after_head(latest.as_ref(), &candidate)
            .await?;
        if let Some(activation) = closing_activation {
            self.clear_visit(&activation);
            let deferred = self.take_deferred_join_leases(&activation);
            for leases in deferred {
                leases.commit_and_release();
            }
        }
        Ok(saved_id)
    }

    async fn load(&self, thread: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.inner.load(thread).await
    }

    async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.inner.load_by_id(id).await
    }

    async fn list(&self, thread: &str) -> Result<Vec<Checkpoint>, GraphError> {
        self.inner.list(thread).await
    }

    async fn delete(&self, thread: &str) -> Result<(), GraphError> {
        self.inner.delete(thread).await
    }

    async fn prune(&self, thread: &str, policy: &RetentionPolicy) -> Result<usize, GraphError> {
        self.inner.prune(thread, policy).await
    }
}

#[derive(Clone, Deserialize, Serialize)]
#[serde(tag = "status", rename_all = "snake_case", deny_unknown_fields)]
pub(super) enum BranchReceipt {
    Completed,
    Paused { interrupt: Interrupt },
    Failed { code: String },
}

/// The last row this wrapper saved on its own thread. Saves are writer-fenced,
/// so a successful save proves the child's frontier without a reload.
#[derive(Clone)]
pub(super) struct SavedBranchRow {
    pub(super) checkpoint_id: String,
    pub(super) terminal: bool,
    pub(super) receipt: Option<BranchReceipt>,
}

pub(super) struct BranchReceiptCheckpointer {
    inner: Arc<dyn Checkpointer>,
    thread_id: String,
    captured: Mutex<Option<BranchReceipt>>,
    saved: Mutex<Option<SavedBranchRow>>,
    /// ADK probes an empty thread twice before its first save (resume probe,
    /// then state initialisation). The second probe reuses the first, fenced
    /// answer once; any save clears it.
    empty_probe: Mutex<bool>,
}

impl BranchReceiptCheckpointer {
    pub(super) fn new(inner: Arc<dyn Checkpointer>, thread_id: String) -> Self {
        Self {
            inner,
            thread_id,
            captured: Mutex::new(None),
            saved: Mutex::new(None),
            empty_probe: Mutex::new(false),
        }
    }

    pub(super) fn last_saved(&self) -> Result<Option<SavedBranchRow>, GraphError> {
        Ok(self.saved.lock().map_err(|_| receipt_error())?.clone())
    }

    fn capture(&self, receipt: BranchReceipt) -> Result<(), GraphError> {
        *self.captured.lock().map_err(|_| receipt_error())? = Some(receipt);
        Ok(())
    }

    /// Whether the checkpoint's receipt was carried from an earlier checkpoint:
    /// a resumed child saved past that pause (receipts without an owner predate it).
    pub(super) fn receipt_is_carried(checkpoint: &Checkpoint) -> bool {
        checkpoint
            .metadata
            .get(BRANCH_RECEIPT_CHECKPOINT_KEY)
            .is_some_and(|owner| owner.as_str() != Some(checkpoint.checkpoint_id.as_str()))
    }

    pub(super) fn receipt(checkpoint: &Checkpoint) -> Result<Option<BranchReceipt>, GraphError> {
        super::structure::validate_checkpoint(checkpoint)?;
        checkpoint
            .metadata
            .get(BRANCH_RECEIPT_KEY)
            .map(|raw| serde_json::from_value(raw.clone()).map_err(|_| receipt_error()))
            .transpose()
    }
}

#[async_trait]
impl Checkpointer for BranchReceiptCheckpointer {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        if checkpoint.thread_id != self.thread_id {
            return self.inner.save(checkpoint).await;
        }
        super::structure::validate_checkpoint(checkpoint)?;
        let receipt = self.captured.lock().map_err(|_| receipt_error())?.clone();
        let mut checkpoint = checkpoint.clone();
        if let Some(receipt) = receipt.as_ref() {
            if matches!(receipt, BranchReceipt::Completed) && !checkpoint.pending_nodes.is_empty() {
                return Err(receipt_error());
            }
            checkpoint.metadata.insert(
                BRANCH_RECEIPT_KEY.to_owned(),
                serde_json::to_value(receipt).map_err(|_| receipt_error())?,
            );
            checkpoint.metadata.insert(
                BRANCH_RECEIPT_CHECKPOINT_KEY.to_owned(),
                serde_json::Value::String(checkpoint.checkpoint_id.clone()),
            );
        }
        // Typed receipt wrappers add depth and values around pause data.
        // Validate what is actually saved, as replay validates the full metadata.
        super::structure::validate_checkpoint(&checkpoint)?;
        *self.empty_probe.lock().map_err(|_| receipt_error())? = false;
        let saved_id = self.inner.save(&checkpoint).await?;
        *self.saved.lock().map_err(|_| receipt_error())? = Some(SavedBranchRow {
            checkpoint_id: saved_id.clone(),
            terminal: checkpoint.pending_nodes.is_empty(),
            receipt,
        });
        Ok(saved_id)
    }

    async fn load(&self, thread: &str) -> Result<Option<Checkpoint>, GraphError> {
        if thread != self.thread_id {
            return self.inner.load(thread).await;
        }
        if std::mem::take(&mut *self.empty_probe.lock().map_err(|_| receipt_error())?) {
            return Ok(None);
        }
        let loaded = self.inner.load(thread).await?;
        *self.empty_probe.lock().map_err(|_| receipt_error())? = loaded.is_none();
        Ok(loaded)
    }

    async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.inner.load_by_id(id).await
    }

    async fn list(&self, thread: &str) -> Result<Vec<Checkpoint>, GraphError> {
        self.inner.list(thread).await
    }

    async fn delete(&self, thread: &str) -> Result<(), GraphError> {
        self.inner.delete(thread).await
    }

    async fn prune(&self, thread: &str, policy: &RetentionPolicy) -> Result<usize, GraphError> {
        self.inner.prune(thread, policy).await
    }
}

/// Compiler-owned branches contain exactly one wrapped Agent node.
/// The receipt is captured before ADK saves the pause or terminal checkpoint.
pub(crate) struct ParallelBranchExecution {
    checkpoint: Arc<BranchReceiptCheckpointer>,
    activation: ParallelActivation,
    owned_node: String,
    ordinal: usize,
    thread_id: String,
    admitted_threads: BTreeSet<String>,
    parent_event_scope: Option<serde_json::Value>,
    /// Authored `after` pauses this run continues (thread → checkpoint).
    static_after_checkpoints: std::collections::BTreeMap<String, String>,
    /// The branch family's node journals (FU-248).
    node_recovery:
        Option<Arc<dyn crate::agents::graph::node_recovery_runtime::NodeRecoveryFactory>>,
    /// FU-291: the family's admission of its Agent's nested pipeline threads.
    tool_pipelines:
        Option<Arc<dyn crate::agents::graph::tool_pipeline_threads::ToolPipelineAdmission>>,
    /// Unwrapped branch authority preserving `ParallelCheckpointAuthority` for
    /// nested fan-outs inside this branch.
    parallel_authority: Option<Arc<dyn ParallelCheckpointAuthority>>,
    /// How many children the frozen occurrence holds (W3-2: a Code child's
    /// owner scope names it); `0` when the caller did not set it.
    family_size: usize,
}

impl ParallelBranchExecution {
    #[allow(clippy::too_many_arguments)] // Preserve the exact factory proof separately from business input.
    pub(super) fn new(
        checkpoint: Arc<BranchReceiptCheckpointer>,
        activation: ParallelActivation,
        owned_node: String,
        ordinal: usize,
        thread_id: String,
        admitted_threads: BTreeSet<String>,
        parent_event_scope: Option<serde_json::Value>,
    ) -> Self {
        Self {
            checkpoint,
            activation,
            owned_node,
            ordinal,
            thread_id,
            admitted_threads,
            parent_event_scope,
            static_after_checkpoints: std::collections::BTreeMap::new(),
            node_recovery: None,
            tool_pipelines: None,
            parallel_authority: None,
            family_size: 0,
        }
    }

    /// Test-only constructor for resolver unit tests outside `graph::parallel`.
    #[cfg(test)]
    pub(crate) fn for_saved_http_member_test(
        activation: ParallelActivation,
        owned_node: String,
        ordinal: usize,
        family_size: usize,
        thread_id: String,
    ) -> Self {
        let admitted_threads = BTreeSet::from([thread_id.clone()]);
        let checkpoint = Arc::new(BranchReceiptCheckpointer::new(
            Arc::new(adk_rust::graph::MemoryCheckpointer::new()),
            thread_id.clone(),
        ));
        Self::new(
            checkpoint,
            activation,
            owned_node,
            ordinal,
            thread_id,
            admitted_threads,
            None,
        )
        .with_family_size(family_size)
    }

    /// The frozen occurrence's child count (W3-2).
    pub(super) const fn with_family_size(mut self, family_size: usize) -> Self {
        self.family_size = family_size;
        self
    }

    /// The authored `after` pauses the resumed input continues.
    pub(super) fn with_static_after_checkpoints(
        mut self,
        checkpoints: std::collections::BTreeMap<String, String>,
    ) -> Self {
        self.static_after_checkpoints = checkpoints;
        self
    }

    /// The branch family's node journals, lent to the saved pipelines its
    /// Agent member runs (FU-248).
    pub(super) fn with_node_recovery(
        mut self,
        node_recovery: Option<
            Arc<dyn crate::agents::graph::node_recovery_runtime::NodeRecoveryFactory>,
        >,
    ) -> Self {
        self.node_recovery = node_recovery;
        self
    }

    pub(crate) fn node_recovery(
        &self,
    ) -> Option<Arc<dyn crate::agents::graph::node_recovery_runtime::NodeRecoveryFactory>> {
        self.node_recovery.clone()
    }

    /// FU-291: the branch family's nested pipeline admission.
    pub(super) fn with_tool_pipelines(
        mut self,
        tool_pipelines: Option<
            Arc<dyn crate::agents::graph::tool_pipeline_threads::ToolPipelineAdmission>,
        >,
    ) -> Self {
        self.tool_pipelines = tool_pipelines;
        self
    }

    pub(crate) fn tool_pipelines(
        &self,
    ) -> Option<Arc<dyn crate::agents::graph::tool_pipeline_threads::ToolPipelineAdmission>> {
        self.tool_pipelines.clone()
    }

    pub(super) fn with_parallel_authority(
        mut self,
        parallel_authority: Option<Arc<dyn ParallelCheckpointAuthority>>,
    ) -> Self {
        self.parallel_authority = parallel_authority;
        self
    }

    pub(crate) fn parallel_authority(&self) -> Option<Arc<dyn ParallelCheckpointAuthority>> {
        self.parallel_authority.clone()
    }

    pub(crate) fn static_after_checkpoints(&self) -> &std::collections::BTreeMap<String, String> {
        &self.static_after_checkpoints
    }

    pub(crate) fn activation_root_thread_id(&self) -> &str {
        &self.activation.root_thread_id
    }
    /// The fan-out node this child belongs to.
    pub(crate) fn activation_node_id(&self) -> &str {
        &self.activation.node_id
    }

    pub(crate) const fn activation_step(&self) -> u64 {
        self.activation.step
    }
    /// Whether this child is a Map item (else a Parallel branch).
    pub(crate) const fn is_map_item(&self) -> bool {
        self.activation.map.is_some()
    }
    /// The frozen occurrence's child count; `0` when unknown.
    pub(crate) const fn family_size(&self) -> usize {
        self.family_size
    }
    pub(crate) fn branch_thread_id(&self) -> &str {
        &self.thread_id
    }
    pub(crate) fn owned_node(&self) -> &str {
        &self.owned_node
    }
    pub(crate) fn branch_ordinal(&self) -> usize {
        self.ordinal
    }
    pub(crate) fn admitted_threads(&self) -> &BTreeSet<String> {
        &self.admitted_threads
    }
    pub(crate) fn parent_event_scope_value(&self) -> Option<&serde_json::Value> {
        self.parent_event_scope.as_ref()
    }

    pub(crate) fn checkpointer(&self) -> Arc<dyn Checkpointer> {
        self.checkpoint.clone()
    }

    pub(crate) fn wrap_node<N: Node + 'static>(&self, node: N) -> ParallelBranchLifecycleNode<N> {
        ParallelBranchLifecycleNode {
            node,
            checkpoint: Arc::clone(&self.checkpoint),
        }
    }
}

pub(crate) struct ParallelBranchLifecycleNode<N> {
    node: N,
    checkpoint: Arc<BranchReceiptCheckpointer>,
}

#[async_trait]
impl<N: Node + 'static> Node for ParallelBranchLifecycleNode<N> {
    fn name(&self) -> &str {
        self.node.name()
    }

    fn description(&self) -> &str {
        self.node.description()
    }

    fn capabilities(&self) -> adk_rust::AgentCapabilities {
        self.node.capabilities()
    }

    fn validate(&self) -> Result<(), GraphError> {
        self.node.validate()
    }

    fn validate_against(&self, parent: &adk_rust::graph::StateSchema) -> Result<(), GraphError> {
        self.node.validate_against(parent)
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        validate_state(&context.state)?;
        match self.node.execute(context).await {
            Ok(output) => {
                validate_values(output.updates.values())?;
                if let Some(interrupt) = output.interrupt.as_ref() {
                    validate_interrupt(interrupt)?;
                }
                if output.goto_parent.is_some() {
                    return Err(parallel_error(
                        "graph.parallel.unsupported_parent_route",
                        "a parallel branch cannot route the parent graph",
                    ));
                }
                let receipt = output
                    .interrupt
                    .clone()
                    .map_or(BranchReceipt::Completed, |interrupt| {
                        BranchReceipt::Paused { interrupt }
                    });
                self.checkpoint.capture(receipt)?;
                Ok(output)
            }
            Err(GraphError::Interrupted(interrupted)) => {
                let interrupt = interrupted.interrupt;
                validate_interrupt(&interrupt)?;
                self.checkpoint.capture(BranchReceipt::Paused {
                    interrupt: interrupt.clone(),
                })?;
                Ok(NodeOutput::new().with_interrupt(interrupt))
            }
            Err(error) => {
                // Lease loss and cancellation are control stops: record nothing.
                if is_lease_lost(&error)
                    || context
                        .config
                        .parent_context
                        .as_ref()
                        .is_some_and(|parent| parent.is_cancelled())
                {
                    return Err(error);
                }
                let code = super::graph_error_code(&error).to_owned();
                self.checkpoint.capture(BranchReceipt::Failed { code })?;
                let checkpoint = Checkpoint::new(
                    &context.config.thread_id,
                    context.state.clone(),
                    context.step,
                    vec![self.name().to_owned()],
                );
                self.checkpoint.save(&checkpoint).await?;
                Err(error)
            }
        }
    }
}

fn occurrence_error() -> GraphError {
    parallel_error(
        "graph.parallel.stale_activation",
        "the parallel occurrence does not match its checkpoint",
    )
}

fn receipt_error() -> GraphError {
    parallel_error(
        "graph.parallel.corrupt_receipt",
        "the parallel child checkpoint receipt is invalid",
    )
}

fn validate_interrupt(interrupt: &Interrupt) -> Result<(), GraphError> {
    if let Interrupt::Dynamic {
        data: Some(value), ..
    } = interrupt
    {
        super::ensure_bounded_json(value, super::MAX_PAUSE_BYTES, "pause")?;
    }
    Ok(())
}

#[cfg(test)]
mod receipt_guard_tests {
    use super::*;
    use adk_rust::graph::MemoryCheckpointer;
    use serde_json::Value;

    #[tokio::test]
    async fn parallel_augmented_pause_receipt_rejects_raw_boundary_before_store_write() {
        let mut deep = Value::Null;
        for _ in 0..125 {
            deep = Value::Array(vec![deep]);
        }
        let wide = Value::Array(vec![Value::Null; 99_999]);
        for data in [deep, wide] {
            let store = Arc::new(MemoryCheckpointer::new());
            let checkpoint = BranchReceiptCheckpointer::new(store.clone(), "branch".into());
            let pause = Interrupt::Dynamic {
                message: "boundary".into(),
                data: Some(data),
            };
            validate_interrupt(&pause).unwrap();
            checkpoint
                .capture(BranchReceipt::Paused { interrupt: pause })
                .unwrap();
            let candidate = Checkpoint::new("branch", State::new(), 0, vec!["owned".into()]);
            super::super::structure::validate_checkpoint(&candidate).unwrap();
            assert!(checkpoint.save(&candidate).await.is_err());
            assert!(store.list("branch").await.unwrap().is_empty());
        }
    }

    struct GuardedStore {
        inner: MemoryCheckpointer,
        _lease: elitea_agent_runtime::graph::fanout::run_budget::ThreadReservationGuard,
    }

    #[async_trait]
    impl Checkpointer for GuardedStore {
        async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
            self.inner.save(checkpoint).await
        }
        async fn load(&self, thread: &str) -> Result<Option<Checkpoint>, GraphError> {
            self.inner.load(thread).await
        }
        async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
            self.inner.load_by_id(id).await
        }
        async fn list(&self, thread: &str) -> Result<Vec<Checkpoint>, GraphError> {
            self.inner.list(thread).await
        }
        async fn delete(&self, thread: &str) -> Result<(), GraphError> {
            self.inner.delete(thread).await
        }
        async fn prune(&self, thread: &str, policy: &RetentionPolicy) -> Result<usize, GraphError> {
            self.inner.prune(thread, policy).await
        }
    }

    #[test]
    fn deferred_branch_leases_pin_without_dip_on_uncommitted_drop_and_release_on_commit() {
        let budget = Arc::new(RunFanoutBudget::new());
        let root_lease = budget.reserve_thread_guarded("root").expect("root");
        let branch_lease = budget.reserve_thread_guarded("m1:b0").expect("branch");

        // Uncommitted drop retains m1:b0 before releasing the guard (zero dip to 0).
        let uncommitted = DeferredBranchLeases::new(
            vec![Arc::new(GuardedStore {
                inner: MemoryCheckpointer::new(),
                _lease: branch_lease,
            })],
            Vec::new(),
            Some(Arc::clone(&budget)),
            None,
            vec!["m1:b0".to_owned()],
        );
        assert_eq!(budget.thread_count(), 2);
        drop(uncommitted);
        assert_eq!(budget.thread_count(), 2);
        assert!(budget.contains_thread("m1:b0"));
        assert_eq!(budget.unretain_parked_threads(["m1:b0"]), 1);
        assert_eq!(budget.thread_count(), 1);

        // Committed release unretains parked occurrence and drops guard cleanly.
        let parked_key = ParkedOccurrenceKey {
            owner_thread: "root".to_owned(),
            node_id: "map_1".to_owned(),
            step: 1,
        };
        let branch_lease_2 = budget.reserve_thread_guarded("m1:b1").expect("branch 2");
        budget
            .retain_parked_occurrence(
                parked_key.clone(),
                ["m1:b1".to_owned()],
                ["m1:b1".to_owned()],
            )
            .expect("park occurrence");
        let committed = DeferredBranchLeases::new(
            vec![Arc::new(GuardedStore {
                inner: MemoryCheckpointer::new(),
                _lease: branch_lease_2,
            })],
            Vec::new(),
            Some(Arc::clone(&budget)),
            Some(parked_key),
            vec!["m1:b1".to_owned()],
        );
        committed.commit_and_release();
        assert_eq!(budget.thread_count(), 1);
        assert!(!budget.contains_thread("m1:b1"));
        drop(root_lease);
        assert_eq!(budget.thread_count(), 0);
    }
}
