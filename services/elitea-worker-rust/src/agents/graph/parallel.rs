//! Fixed Parallel as a planner on the shared fan-out runner (design
//! `services/elitea-worker-rust/docs/fanout-v2-runtime-design.md` §2).
//!
//! The node freezes its occurrence and restores every branch from its own
//! checkpoint in one batched preparation, then hands the branches to
//! [`FanoutRunner`] through [`ParallelChildren`]. Decisions arrive per
//! interrupt from a [`DecisionSource`]; the child's own checkpoint proves each
//! one. The parent is written at most twice per visit: freeze, then the join
//! or the ADK pause row.

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::io::{self, Write};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, OnceLock};

use adk_rust::graph::checkpoint::{Checkpointer, RetentionPolicy};
use adk_rust::graph::{
    Checkpoint, CompiledGraph, ExecutionConfig, GraphError, Node, NodeContext, NodeOutput, State,
};
use async_trait::async_trait;
use elitea_agent_runtime::graph::fanout::admission::ChildPermits;
use elitea_agent_runtime::graph::fanout::apply::{CardIdentity, ChildCheckpointView};
use elitea_agent_runtime::graph::fanout::decision_hub::{
    DecisionHub, NestedRestoreGuard, RunnerDecisionHandle,
};
use elitea_agent_runtime::graph::fanout::identity::{InterruptKeyInput, interrupt_key};
use elitea_agent_runtime::graph::fanout::plan::{self, ChildFailure, ChildTerminal, JoinOutcome};
use elitea_agent_runtime::graph::fanout::run_budget::{
    CodeFanoutDemandGuard, ParkedOccurrenceKey, RunFanoutBudget,
};
use elitea_agent_runtime::graph::fanout::runner::{
    ChildRun, DecisionSource, FanoutChildren, FanoutEvents, FanoutRunError, FanoutRunner,
    FanoutRunnerConfig, FanoutStop, FetchedDecision, NoDecisions, NoEvents, RestoredChild,
    RunnerOutcome,
};
use elitea_agent_runtime::graph::fanout_budget::{
    MAX_CHILD_RESULT_BYTES, MAX_DECISION_VALUE_CHARS, MAX_OPEN_INTERRUPTS,
};
use ring::digest;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

use super::fanout_control::{FanoutCancellation, is_lease_lost, latch_cancelled};
use super::fanout_frames::FanoutCardParts;
use super::fanout_source::FanoutSource;
use super::fanout_trace::{self, ActivationOutcome, ChildOutcome, ChildStart, FanoutKind};
use super::state_reducers::StateReducer;
use super::yaml::{ParallelBranchDefinition, ParallelNodeDefinition};
use tracing::Instrument as _;

#[path = "parallel_checkpoint.rs"]
mod checkpoint;
pub(crate) use checkpoint::{DeferredBranchLeases, OCCURRENCE_KEY};

/// FU-249: whether `checkpoint` is a frontier parked inside a fixed Parallel
/// occurrence: one pending node and the frozen occurrence in its metadata.
pub(crate) fn holds_parallel_occurrence(checkpoint: &Checkpoint) -> bool {
    checkpoint.pending_nodes.len() == 1
        && checkpoint.metadata.contains_key(checkpoint::OCCURRENCE_KEY)
}
use elitea_agent_runtime::graph::parallel_control as control;
#[path = "parallel_frames.rs"]
mod frames;
#[cfg(test)]
#[path = "parallel_map_identity_tests.rs"]
mod map_identity_tests;
#[path = "parallel_structure.rs"]
mod structure;
#[cfg(test)]
pub(crate) use checkpoint::MAX_PARENT_ROWS_PER_VISIT;
use checkpoint::{BranchReceipt, BranchReceiptCheckpointer, FrozenBranchInput};
pub(crate) use checkpoint::{ParallelBranchExecution, ParallelOccurrenceCheckpointer};
pub(in crate::agents::graph) use structure::{validate_state, validate_values};

const MAX_BRANCH_INPUT_BYTES: usize = 8 * 1024 * 1024;
const MAX_BRANCH_RESULT_BYTES: usize = MAX_CHILD_RESULT_BYTES;
const MAX_PAUSE_CARDS: usize = MAX_OPEN_INTERRUPTS;
const MAX_PAUSE_BYTES: usize = 512 * 1024;
const BRANCH_INPUT_DIGEST_DOMAIN: &[u8] = b"elitea.graph.parallel.branch-input.v1\0";
/// The parked interrupt payload (`libs/jsonschema/runtime/v1/fanout-parked.schema.json`).
pub(crate) const FANOUT_PARKED_SCHEMA: &str = "elitea.pipeline.fanout-parked.v1";
/// A branch whose Agent denied execution: a typed failure, never success.
pub(crate) const BRANCH_BLOCKED_CODE: &str = "graph.parallel.branch_blocked";
/// A branch an earlier process left inside an Agent call that may have started
/// an effect (D2): it fails typed and is never dispatched again.
pub(crate) const BRANCH_MAY_HAVE_STARTED_CODE: &str = "graph.fanout.may_have_started";
/// A member's Agent asked for a decision no card can take (a delegated sign-in,
/// or a pause deeper inside it); its own ask and approvals are cards (FU-246).
const BRANCH_AGENT_PAUSE_CODE: &str = crate::agents::application_tools::FANOUT_AGENT_PAUSE_CODE;
/// A branch whose saved pipeline holds a tool with external effects, which a
/// branch cannot run yet (FU-248): typed and readable, never "failed".
const BRANCH_TOOL_UNAVAILABLE_CODE: &str = "graph.fanout.child_tool_unavailable";
/// FU-250: an `authorize` decision whose credential Main could not resolve for
/// this run (none, expired or revoked before the wake): the branch never
/// resumes "authorized" without it; it ends typed and readable, nothing ran.
const BRANCH_CREDENTIAL_UNAVAILABLE_CODE: &str = "graph.fanout.credential_unavailable";
/// Earlier checkpoints of one child examined for an already answered pause.
const MAX_ANSWERED_PAUSE_SCAN: usize = 64;

/// Children running at once across this Worker process (every activation).
fn worker_child_permits() -> ChildPermits {
    static PERMITS: OnceLock<ChildPermits> = OnceLock::new();
    PERMITS.get_or_init(ChildPermits::default).clone()
}

/// Stable activation of one parallel node visit.
///
/// The ADK step is restored unchanged while the node remains pending and moves
/// forward before a later loop visit. The child checkpoint factory adds its
/// opaque definition scope and the occurrence's frozen origin before deriving a
/// child thread.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct ParallelActivation {
    pub(crate) root_thread_id: String,
    pub(crate) node_id: String,
    pub(crate) step: u64,
    pub(crate) config_digest: [u8; 32],
    /// The per-family identity input of a Map activation, not a Parallel
    /// concept: a Map child's thread id binds the worker and the frozen
    /// source as well (`map_children.rs`). Only `FanoutSource::Map` sets it;
    /// a Parallel activation never carries it, so its stored bytes stay as
    /// they were.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub(crate) map: Option<MapIdentity>,
}

/// The fields a Map child id binds beyond Parallel's activation fields.
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct MapIdentity {
    pub(crate) worker_digest: [u8; 32],
    pub(crate) source_digest: [u8; 32],
}

impl ParallelActivation {
    fn from_context(source: &FanoutSource, context: &NodeContext) -> Result<Self, GraphError> {
        if context.config.thread_id.is_empty()
            || context.config.thread_id.len()
                > crate::agents::pipeline::scoped_applications::MAX_CHECKPOINT_THREAD_BYTES
            || context.config.thread_id.chars().any(char::is_control)
        {
            return Err(parallel_error(
                "graph.parallel.invalid_invocation",
                "the root thread is malformed",
            ));
        }
        let step = u64::try_from(context.step).map_err(|_| {
            parallel_error(
                "graph.parallel.resource_exhausted",
                "the activation step exceeds its durable range",
            )
        })?;
        Ok(Self {
            root_thread_id: context.config.thread_id.clone(),
            node_id: source.id().to_owned(),
            step,
            config_digest: source.config_digest(),
            map: source.map_identity(context)?,
        })
    }
}

/// The execution identity under which an occurrence first froze its children.
/// Restores, continuations and reclaims reuse it; they never re-read their own.
/// One type for every fan-out family (Parallel branches and Map items).
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct FanoutChildOrigin {
    pub(crate) execution_id: String,
    pub(crate) generation: u64,
}

/// The Parallel name for the shared fan-out origin.
pub(crate) type ParallelChildOrigin = FanoutChildOrigin;

impl FanoutChildOrigin {
    pub(crate) fn validate(&self) -> Result<(), GraphError> {
        if self.execution_id.is_empty()
            || self.execution_id.len() > 256
            || self.execution_id.chars().any(char::is_control)
            || self.generation == 0
        {
            return Err(parallel_error(
                "graph.parallel.corrupt_occurrence",
                "the frozen child origin is invalid",
            ));
        }
        Ok(())
    }
}

/// A child-thread checkpointer minted from the current opaque graph authority.
///
/// The thread ID is safe routing metadata. The checkpointer remains the sole
/// state authority and is bound to that exact descendant thread.
pub(crate) struct ParallelChildCheckpoint {
    pub(crate) thread_id: String,
    pub(crate) checkpointer: Arc<dyn Checkpointer>,
    pub(crate) admitted_threads: BTreeSet<String>,
    /// Unwrapped branch authority preserving `ParallelCheckpointAuthority` for
    /// nested fan-outs inside this branch.
    pub(crate) parallel_authority: Option<Arc<dyn ParallelCheckpointAuthority>>,
    /// The branch family's own fenced node journals, for the effectful direct
    /// nodes of the saved pipelines its Agent member runs (FU-248).
    pub(crate) node_recovery: Option<Arc<dyn super::node_recovery_runtime::NodeRecoveryFactory>>,
    /// FU-291: the branch family's admission of the nested pipeline threads
    /// its Agent's pipeline tools run on, and the one set its projector reads.
    pub(crate) tool_pipelines: Option<Arc<dyn super::tool_pipeline_threads::ToolPipelineAdmission>>,
}

#[async_trait]
pub(crate) trait ParallelChildCheckpointerFactory: Send + Sync {
    /// Shared run-wide fan-out budget attached to this factory, if any.
    fn child_run_fanout_budget(&self) -> Option<Arc<RunFanoutBudget>> {
        None
    }

    /// The current claim's identity, used only when an occurrence first freezes.
    fn child_origin(
        &self,
        activation: &ParallelActivation,
    ) -> Result<ParallelChildOrigin, GraphError>;

    /// Pure derivation of a branch thread from a frozen origin. Activates nothing.
    fn branch_thread_id(
        &self,
        activation: &ParallelActivation,
        branch: &ParallelBranchDefinition,
        ordinal: usize,
        input_digest: &[u8; 32],
        origin: &ParallelChildOrigin,
    ) -> Result<String, GraphError>;

    /// Derive the thread from `origin`, then activate its writer under the
    /// current claim authority.
    async fn for_branch(
        &self,
        activation: &ParallelActivation,
        branch: &ParallelBranchDefinition,
        ordinal: usize,
        input_digest: &[u8; 32],
        origin: &ParallelChildOrigin,
    ) -> Result<ParallelChildCheckpoint, GraphError>;

    /// Activate every admitted child writer and read each child's latest
    /// checkpoint, in request order. A durable store batches this into one
    /// activation and one read transaction regardless of the child count.
    async fn prepare_children(
        &self,
        activation: &ParallelActivation,
        children: &[ParallelChildRequest<'_>],
        origin: &ParallelChildOrigin,
    ) -> Result<Vec<PreparedChildCheckpoint>, GraphError> {
        let mut prepared = Vec::with_capacity(children.len());
        for request in children {
            let child = self
                .for_branch(
                    activation,
                    request.branch,
                    request.ordinal,
                    request.input_digest,
                    origin,
                )
                .await?;
            let latest = child.checkpointer.load(&child.thread_id).await?;
            prepared.push(PreparedChildCheckpoint { child, latest });
        }
        Ok(prepared)
    }
}

/// One admitted child of a frozen occurrence.
pub(crate) struct ParallelChildRequest<'a> {
    pub(crate) branch: &'a ParallelBranchDefinition,
    pub(crate) ordinal: usize,
    pub(crate) input_digest: &'a [u8; 32],
    /// The owned node runs no application subgraph (State Modifier, Code), so
    /// an empty checkpoint family is its admitted family (R3).
    pub(crate) path_free: bool,
}

/// An activated child writer and the latest checkpoint it held at activation.
pub(crate) struct PreparedChildCheckpoint {
    pub(crate) child: ParallelChildCheckpoint,
    pub(crate) latest: Option<Checkpoint>,
}

/// The latest parent row without its business state: identity plus the
/// frontier and metadata an occurrence wrapper needs to stamp the next save.
#[derive(Clone, Debug)]
pub(crate) struct ParentHead {
    pub(crate) thread_id: String,
    pub(crate) checkpoint_id: String,
    /// The store's append order, when the store has one.
    pub(crate) save_ordinal: Option<i64>,
    pub(crate) step: usize,
    pub(crate) pending_nodes: Vec<String>,
    pub(crate) metadata: HashMap<String, Value>,
    /// The full row, kept only by stores that had to load it anyway, so the
    /// default append never loads it a second time.
    pub(crate) snapshot: Option<Box<Checkpoint>>,
}

impl ParentHead {
    pub(crate) fn of(checkpoint: Checkpoint) -> Self {
        Self {
            thread_id: checkpoint.thread_id.clone(),
            checkpoint_id: checkpoint.checkpoint_id.clone(),
            save_ordinal: None,
            step: checkpoint.step,
            pending_nodes: checkpoint.pending_nodes.clone(),
            metadata: checkpoint.metadata.clone(),
            snapshot: Some(Box::new(checkpoint)),
        }
    }

    /// The head as a checkpoint without business state, for metadata readers.
    pub(crate) fn stateless(&self) -> Checkpoint {
        let mut checkpoint = Checkpoint::new(
            &self.thread_id,
            State::new(),
            self.step,
            self.pending_nodes.clone(),
        );
        checkpoint.checkpoint_id.clone_from(&self.checkpoint_id);
        checkpoint.metadata.clone_from(&self.metadata);
        checkpoint
    }
}

/// What an occurrence wrapper needs before stamping one parent save.
pub(crate) struct ParentSaveProbe {
    /// The candidate id is already stored: an exact immutable replay.
    pub(crate) candidate_exists: bool,
    pub(crate) latest: Option<ParentHead>,
}

/// Atomic append on the existing parent checkpoint store. There is no fallback.
/// The implementation must prove the expected latest row under the same writer
/// lock as insertion. Rows are immutable per checkpoint id, so comparing the
/// latest row's identity is a complete comparison. For a new ID, `None`
/// requires no latest row. Exact immutable by-ID replay must return unchanged
/// without making it latest. The writer lock must also fence exact replay
/// before any parent comparison.
#[async_trait]
pub(crate) trait ParallelCheckpointAppender: Checkpointer {
    async fn append_after(
        &self,
        expected_latest: Option<&Checkpoint>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError>;

    /// One read for a wrapped parent save: whether `candidate_id` is already
    /// stored, and the latest row's head. A durable store reads no state.
    async fn probe_parent(
        &self,
        thread_id: &str,
        candidate_id: &str,
    ) -> Result<ParentSaveProbe, GraphError> {
        let candidate_exists = self.load_by_id(candidate_id).await?.is_some();
        let latest = self.load(thread_id).await?;
        Ok(ParentSaveProbe {
            candidate_exists,
            latest: latest.map(ParentHead::of),
        })
    }

    /// Append only while `expected` is still the latest row, by identity.
    async fn append_after_head(
        &self,
        expected: Option<&ParentHead>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        // The store's own atomic compare decides; a snapshot spares a reload.
        let Some(expected) = expected else {
            return self.append_after(None, candidate).await;
        };
        if let Some(snapshot) = expected.snapshot.as_deref() {
            return self.append_after(Some(snapshot), candidate).await;
        }
        let latest = self.load(&candidate.thread_id).await?;
        if latest.as_ref().map(|latest| latest.checkpoint_id.as_str())
            != Some(expected.checkpoint_id.as_str())
        {
            return Err(GraphError::CheckpointError(
                "checkpoint.conflict: the expected parent checkpoint is no longer latest"
                    .to_owned(),
            ));
        }
        self.append_after(latest.as_ref(), candidate).await
    }

    /// Settle durable budget writer rows for an occurrence that stopped or
    /// failed before joining, keeping writer rows intact as the stale-writer
    /// fence. Default is a no-op for in-memory test stores.
    async fn settle_stopped_occurrence(
        &self,
        _parent_thread_id: &str,
        _origin: &ParallelChildOrigin,
        _child_threads: &[String],
    ) -> Result<(), GraphError> {
        Ok(())
    }
}

/// One admitted authority supplies both parent append and branch capabilities.
/// Implement this only for the verified scoped holder. Do not add a blanket impl.
pub(crate) trait ParallelCheckpointAuthority:
    ParallelCheckpointAppender + ParallelChildCheckpointerFactory
{
    /// Run-wide shared budget carried by the root checkpointer family, if any.
    fn run_fanout_budget(&self) -> Option<Arc<RunFanoutBudget>> {
        None
    }
}

/// Compiler seam for one admitted, owned Agent definition.
/// Mapping reads business state only. Resume projection proves the descendant
/// card against its checkpoint and durable session before dispatch.
#[async_trait]
pub(crate) trait ParallelBranchGraphFactory: Send + Sync {
    fn validate_branch(&self, branch: &ParallelBranchDefinition) -> Result<(), GraphError>;

    /// Whether `branch`'s owned node runs an application subgraph (an Agent
    /// or an inline LLM node) and so must have an admitted checkpoint family
    /// (R3). Default: yes, fail closed.
    fn requires_application_family(&self, _branch: &ParallelBranchDefinition) -> bool {
        true
    }

    /// W3-2 (D3): admit a first activation of `branches` against the run's
    /// deadline, before it freezes. Only Code children are counted. Default:
    /// nothing to admit.
    fn admit_activation(
        &self,
        _branches: &[ParallelBranchDefinition],
        _concurrency: u32,
        _node_id: &str,
    ) -> Result<Option<CodeFanoutDemandGuard>, GraphError> {
        Ok(None)
    }

    fn owned_definition_digest(
        &self,
        branch: &ParallelBranchDefinition,
    ) -> Result<[u8; 32], GraphError>;

    fn compile_branch(
        &self,
        branch: &ParallelBranchDefinition,
        execution: ParallelBranchExecution,
    ) -> Result<CompiledGraph, GraphError>;

    fn project_input(
        &self,
        branch: &ParallelBranchDefinition,
        parent: &State,
    ) -> Result<State, GraphError>;

    fn project_result(
        &self,
        branch: &ParallelBranchDefinition,
        child: &State,
    ) -> Result<ParallelBranchTerminal, GraphError>;

    fn pause_cards(
        &self,
        branch: &ParallelBranchDefinition,
        pause: &ParallelBranchPause,
    ) -> Result<Vec<ParallelPauseCard>, GraphError>;

    async fn resume_input(
        &self,
        branch: &ParallelBranchDefinition,
        pause: &ParallelBranchPause,
        decisions: &[ParallelDecision],
    ) -> Result<State, GraphError>;

    /// FU-250: whether the run holds a Main-resolved token for this MCP
    /// server (the run's `mcp_tokens`, materialized from its references).
    fn delegated_credential(&self, _server_url: &str) -> bool {
        false
    }
}

pub(crate) enum ParallelBranchTerminal {
    Completed(serde_json::Map<String, Value>),
    Blocked,
}

pub(crate) enum ParallelNodeOutcome {
    /// Every admitted branch settled and the join landed on the output key.
    Completed(NodeOutput),
    /// Nothing can run and cards are open: the execution parks.
    Paused(NodeOutput),
}

#[derive(Clone)]
pub(crate) struct ParallelBranchPause {
    pub(crate) thread_id: String,
    pub(crate) checkpoint_id: String,
    pub(crate) interrupt: adk_rust::graph::interrupt::Interrupt,
    pub(crate) checkpointer: Arc<dyn Checkpointer>,
}

#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct ParallelPauseCard {
    pub(crate) interrupt_id: String,
    pub(crate) tool_call_id: String,
}

#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct ParallelDecision {
    pub(crate) interrupt_id: String,
    pub(crate) tool_call_id: String,
    pub(crate) action: String,
    pub(crate) value: String,
    /// FU-250: the decision named a credential reference (`authorize` only).
    /// Never the reference itself: the credential reaches the run only as a
    /// token Main resolved for the run's own actor.
    pub(crate) credential: bool,
}

/// What one branch invocation, or one branch restored from its own
/// checkpoint, ended with.
pub(crate) enum ParallelBranchOutcome {
    Completed {
        outputs: serde_json::Map<String, Value>,
        checkpoint_id: String,
    },
    Paused {
        pause: ParallelBranchPause,
        cards: Vec<ParallelPauseCard>,
    },
    /// Typed, data-free. A blocked branch is a failure with
    /// [`BRANCH_BLOCKED_CODE`]. `checkpoint_id` is the saved failure receipt.
    Failed {
        failure: ChildFailure,
        checkpoint_id: Option<String>,
    },
    Cancelled,
    /// The writer fence was lost. A control stop, never a branch outcome.
    LeaseLost(GraphError),
}

pub(crate) struct PreparedParallelBranch {
    branch: ParallelBranchDefinition,
    ordinal: usize,
    input: State,
    /// The branch thread's own fenced store (reads and the receipt wrapper).
    store: Arc<dyn Checkpointer>,
    thread_id: String,
    admitted_threads: BTreeSet<String>,
    node_recovery: Option<Arc<dyn super::node_recovery_runtime::NodeRecoveryFactory>>,
    tool_pipelines: Option<Arc<dyn super::tool_pipeline_threads::ToolPipelineAdmission>>,
    parallel_authority: Option<Arc<dyn ParallelCheckpointAuthority>>,
    /// True when the branch had a saved checkpoint with no terminal/paused
    /// replay (mid-run crash restore).
    restored_mid_run: bool,
    /// The frozen occurrence's child count (W3-2).
    family_size: usize,
    /// What the branch's own checkpoint already proves; `None` must run.
    replay: Option<ParallelBranchOutcome>,
}

impl PreparedParallelBranch {
    /// The same frozen child with nothing replayed: it runs when invoked.
    fn fresh(&self) -> Self {
        Self {
            branch: self.branch.clone(),
            ordinal: self.ordinal,
            input: self.input.clone(),
            store: Arc::clone(&self.store),
            thread_id: self.thread_id.clone(),
            admitted_threads: self.admitted_threads.clone(),
            node_recovery: self.node_recovery.clone(),
            tool_pipelines: self.tool_pipelines.clone(),
            parallel_authority: self.parallel_authority.clone(),
            restored_mid_run: false,
            family_size: self.family_size,
            replay: None,
        }
    }
}

fn map_source_unsupported() -> GraphError {
    parallel_error(
        "graph.parallel.invalid_configuration",
        "this fan-out runtime does not run a Map source",
    )
}

#[async_trait]
pub(crate) trait ParallelBranchRuntime: Send + Sync {
    fn validate(&self, definition: &ParallelNodeDefinition) -> Result<(), GraphError>;

    /// [`validate`](Self::validate) for any fan-out source. Only a Parallel
    /// source has a default: a runtime that runs other sources overrides it.
    fn validate_source(&self, source: &FanoutSource) -> Result<(), GraphError> {
        match source {
            FanoutSource::Parallel(definition) => self.validate(definition),
            FanoutSource::Map(_) => Err(map_source_unsupported()),
        }
    }

    /// Freeze the occurrence and restore every branch from its own checkpoint
    /// (one batched activation and one batched receipt read).
    async fn prepare(
        &self,
        activation: &mut ParallelActivation,
        definition: &ParallelNodeDefinition,
        context: &NodeContext,
    ) -> Result<Vec<PreparedParallelBranch>, GraphError>;

    /// [`prepare`](Self::prepare) for any fan-out source, with the same
    /// default rule as [`validate_source`](Self::validate_source).
    async fn prepare_source(
        &self,
        activation: &mut ParallelActivation,
        source: &FanoutSource,
        context: &NodeContext,
    ) -> Result<(Vec<PreparedParallelBranch>, Option<CodeFanoutDemandGuard>), GraphError> {
        match source {
            FanoutSource::Parallel(definition) => self
                .prepare(activation, definition, context)
                .await
                .map(|branches| (branches, None)),
            FanoutSource::Map(_) => Err(map_source_unsupported()),
        }
    }

    /// Run one branch, or return what its checkpoint already proves.
    async fn invoke(
        &self,
        activation: &ParallelActivation,
        branch: PreparedParallelBranch,
        context: &NodeContext,
    ) -> ParallelBranchOutcome;

    fn pause_cards(
        &self,
        branch: &ParallelBranchDefinition,
        pause: &ParallelBranchPause,
    ) -> Result<Vec<ParallelPauseCard>, GraphError>;

    fn project_result(
        &self,
        branch: &ParallelBranchDefinition,
        child: &State,
    ) -> Result<ParallelBranchTerminal, GraphError>;

    /// Resume controls built from exactly this child's decisions.
    async fn resume_input(
        &self,
        branch: &ParallelBranchDefinition,
        pause: &ParallelBranchPause,
        decisions: &[ParallelDecision],
    ) -> Result<State, GraphError>;

    /// FU-250: see [`ParallelBranchGraphFactory::delegated_credential`].
    fn delegated_credential(&self, _server_url: &str) -> bool {
        false
    }

    /// Hold branch in-memory leases until the join checkpoint commits. Test
    /// runtimes without an occurrence checkpointer release immediately.
    fn defer_join_leases(&self, _activation: &ParallelActivation, leases: DeferredBranchLeases) {
        leases.commit_and_release();
    }

    /// Settle durable writer rows for an occurrence that stopped or failed
    /// before joining.
    async fn settle_stopped(
        &self,
        _activation: &ParallelActivation,
        _extra_descendant_roots: &[String],
    ) -> Result<(), GraphError> {
        Ok(())
    }
}

/// ADK-native branch runner with one terminal checkpoint lineage per branch.
pub(crate) struct AdkParallelBranchRuntime {
    checkpoints: Arc<dyn ParallelChildCheckpointerFactory>,
    graphs: Arc<dyn ParallelBranchGraphFactory>,
    parent: Arc<ParallelOccurrenceCheckpointer>,
}

impl AdkParallelBranchRuntime {
    /// B2 (FU-299): one operator line per failed child, so a fan-out failure
    /// can be traced to the item that caused it. Only registered codes, the
    /// code's fixed sentence, identifiers and [`safe_graph_cause`] are
    /// written: never state, inputs, outputs or error text.
    fn log_child_failure(
        &self,
        activation: &ParallelActivation,
        item: &str,
        child_thread: &str,
        failure: &ChildFailure,
        error: &GraphError,
    ) {
        let execution_id = self
            .checkpoints
            .child_origin(activation)
            .map(|origin| origin.execution_id)
            .unwrap_or_default();
        write_child_failure_line(
            &execution_id,
            &activation.node_id,
            item,
            child_thread,
            failure,
            error,
        );
    }

    pub(crate) fn new(
        checkpoints: Arc<dyn ParallelChildCheckpointerFactory>,
        graphs: Arc<dyn ParallelBranchGraphFactory>,
        parent: Arc<ParallelOccurrenceCheckpointer>,
    ) -> Self {
        Self {
            checkpoints,
            graphs,
            parent,
        }
    }

    #[cfg(test)]
    pub(super) fn parent_checkpointer(&self) -> Arc<dyn Checkpointer> {
        self.parent.clone()
    }

    #[cfg(test)]
    pub(super) async fn invoke_branch_for_test(
        &self,
        activation: &ParallelActivation,
        branch: ParallelBranchDefinition,
        store: Arc<dyn Checkpointer>,
        thread_id: String,
    ) -> ParallelBranchOutcome {
        let admitted_threads = BTreeSet::from([thread_id.clone()]);
        self.invoke_branch_with_threads_for_test(
            activation,
            branch,
            store,
            thread_id,
            admitted_threads,
        )
        .await
    }

    #[cfg(test)]
    pub(super) async fn invoke_branch_with_threads_for_test(
        &self,
        activation: &ParallelActivation,
        branch: ParallelBranchDefinition,
        store: Arc<dyn Checkpointer>,
        thread_id: String,
        admitted_threads: BTreeSet<String>,
    ) -> ParallelBranchOutcome {
        let prepared = PreparedParallelBranch {
            branch,
            ordinal: 0,
            input: State::new(),
            store,
            admitted_threads,
            thread_id,
            node_recovery: None,
            tool_pipelines: None,
            parallel_authority: None,
            restored_mid_run: false,
            family_size: 1,
            replay: None,
        };
        let context = NodeContext::new(
            State::new(),
            ExecutionConfig::new(&activation.root_thread_id),
            1,
        );
        self.invoke(activation, prepared, &context).await
    }

    #[cfg(test)]
    pub(super) async fn restore_mismatched_branch_for_test(
        &self,
        activation: &ParallelActivation,
        branches: &[ParallelBranchDefinition],
        expected_thread: &str,
        origin: &ParallelChildOrigin,
    ) -> Result<(), GraphError> {
        let inputs: Vec<FrozenBranchInput> = branches
            .iter()
            .enumerate()
            .map(|(ordinal, branch)| FrozenBranchInput {
                branch_id: branch.id().to_owned(),
                node: branch.node().to_owned(),
                ordinal,
                owned_definition_digest: [0x22; 32],
                input: State::new(),
                input_digest: [0x11; 32],
            })
            .collect();
        let expected_threads: Vec<String> = branches
            .iter()
            .enumerate()
            .map(|(ordinal, _)| {
                if ordinal == 0 {
                    expected_thread.to_owned()
                } else {
                    format!("p1:b-{ordinal}")
                }
            })
            .collect();
        self.parent
            .open_visit_for_test(activation, 0, origin.clone(), expected_threads.clone())?;
        self.restore_branches(activation, branches, &inputs, origin, &expected_threads)
            .await
            .map(|_| ())
    }

    #[cfg(test)]
    pub(super) fn drop_active_guard_for_test(
        self: &Arc<Self>,
        budget: Arc<RunFanoutBudget>,
        activation: &ParallelActivation,
        branch: ParallelBranchDefinition,
        thread_id: String,
    ) {
        let prepared = vec![PreparedParallelBranch {
            branch,
            ordinal: 0,
            input: State::new(),
            store: Arc::new(adk_rust::graph::MemoryCheckpointer::new()),
            admitted_threads: BTreeSet::from([thread_id.clone()]),
            thread_id,
            node_recovery: None,
            tool_pipelines: None,
            parallel_authority: None,
            restored_mid_run: false,
            family_size: 1,
            replay: None,
        }];
        let children = Arc::new(
            ParallelChildren::new(
                Arc::clone(self) as Arc<dyn ParallelBranchRuntime>,
                FanoutKind::Parallel,
                activation.clone(),
                Arc::new(NodeContext::new(
                    State::new(),
                    ExecutionConfig::new(&activation.root_thread_id),
                    1,
                )),
                prepared,
                None,
            )
            .expect("parallel children"),
        );
        let guard = ActiveChildrenBudgetGuard {
            run_budget: Some(budget),
            children: Some(children),
        };
        drop(guard);
    }

    #[cfg(test)]
    pub(crate) fn occurrence_checkpointer(&self) -> Arc<ParallelOccurrenceCheckpointer> {
        Arc::clone(&self.parent)
    }
}

#[async_trait]
impl ParallelBranchRuntime for AdkParallelBranchRuntime {
    fn validate(&self, definition: &ParallelNodeDefinition) -> Result<(), GraphError> {
        self.validate_source(&FanoutSource::Parallel(definition.clone()))
    }

    async fn prepare(
        &self,
        activation: &mut ParallelActivation,
        definition: &ParallelNodeDefinition,
        context: &NodeContext,
    ) -> Result<Vec<PreparedParallelBranch>, GraphError> {
        self.prepare_source(
            activation,
            &FanoutSource::Parallel(definition.clone()),
            context,
        )
        .await
        .map(|(branches, _)| branches)
    }

    fn validate_source(&self, source: &FanoutSource) -> Result<(), GraphError> {
        source.validate()?;
        for branch in source.declared_children().unwrap_or_default() {
            self.graphs.validate_branch(branch)?;
        }
        Ok(())
    }

    async fn prepare_source(
        &self,
        activation: &mut ParallelActivation,
        source: &FanoutSource,
        context: &NodeContext,
    ) -> Result<(Vec<PreparedParallelBranch>, Option<CodeFanoutDemandGuard>), GraphError> {
        self.validate_source(source)?;
        let branches = source.children(context)?;
        // Children that come from state are checked here, at activation.
        // Validated once per distinct node: a Map's items all run its one
        // worker, so 64 items cost one worker check, not 64.
        if source.declared_children().is_none() {
            let mut checked = BTreeSet::new();
            for branch in branches.iter() {
                if checked.insert(branch.node()) {
                    self.graphs.validate_branch(branch)?;
                }
            }
        }
        let inputs = self.project_inputs(activation, source, &branches, &context.state)?;
        let (origin, threads) = self.mint_lineage(activation, &branches, &inputs)?;
        // W3-2 D3: the Code items must fit the run's deadline before anything
        // is frozen; a restored occurrence is never re-admitted.
        let node_id = activation.node_id.clone();
        let concurrency = source.max_concurrency();
        let (occurrence, code_demand) = self
            .parent
            .freeze(activation, context, inputs, origin, threads, || {
                self.graphs
                    .admit_activation(&branches, concurrency, &node_id)
            })
            .await?;
        let prepared = self
            .restore_branches(
                activation,
                &branches,
                &occurrence.branches,
                &occurrence.origin,
                &occurrence.child_threads,
            )
            .await?;
        Ok((prepared, code_demand.flatten()))
    }

    async fn invoke(
        &self,
        activation: &ParallelActivation,
        mut branch: PreparedParallelBranch,
        context: &NodeContext,
    ) -> ParallelBranchOutcome {
        if let Some(replay) = branch.replay.take() {
            return replay;
        }
        if is_cancelled(context) {
            return ParallelBranchOutcome::Cancelled;
        }
        let checkpoint = Arc::new(BranchReceiptCheckpointer::new(
            Arc::clone(&branch.store),
            branch.thread_id.clone(),
        ));
        let (branch_key, child_thread) = (branch.branch.id().to_owned(), branch.thread_id.clone());
        let result = self
            .invoke_inner(activation, branch, Arc::clone(&checkpoint), context)
            .await;
        // Lease loss outranks cancellation: the claim machinery must see it unchanged.
        match result {
            Err(error) if is_lease_lost(&error) => ParallelBranchOutcome::LeaseLost(error),
            _ if is_cancelled(context) => ParallelBranchOutcome::Cancelled,
            Ok(outcome) => outcome,
            Err(error) => {
                // A failed child saved a failure receipt before returning.
                let checkpoint_id = checkpoint
                    .last_saved()
                    .ok()
                    .flatten()
                    .filter(|saved| matches!(saved.receipt, Some(BranchReceipt::Failed { .. })))
                    .map(|saved| saved.checkpoint_id);
                let failure = branch_failure_of(&error);
                self.log_child_failure(activation, &branch_key, &child_thread, &failure, &error);
                ParallelBranchOutcome::Failed {
                    failure,
                    checkpoint_id,
                }
            }
        }
    }

    fn pause_cards(
        &self,
        branch: &ParallelBranchDefinition,
        pause: &ParallelBranchPause,
    ) -> Result<Vec<ParallelPauseCard>, GraphError> {
        let cards = self.graphs.pause_cards(branch, pause)?;
        validate_cards(&cards)?;
        Ok(cards)
    }

    fn project_result(
        &self,
        branch: &ParallelBranchDefinition,
        child: &State,
    ) -> Result<ParallelBranchTerminal, GraphError> {
        self.graphs.project_result(branch, child)
    }

    async fn resume_input(
        &self,
        branch: &ParallelBranchDefinition,
        pause: &ParallelBranchPause,
        decisions: &[ParallelDecision],
    ) -> Result<State, GraphError> {
        self.graphs.resume_input(branch, pause, decisions).await
    }

    fn delegated_credential(&self, server_url: &str) -> bool {
        self.graphs.delegated_credential(server_url)
    }

    fn defer_join_leases(&self, activation: &ParallelActivation, leases: DeferredBranchLeases) {
        self.parent.defer_join_leases(activation.clone(), leases);
    }

    async fn settle_stopped(
        &self,
        activation: &ParallelActivation,
        extra_descendant_roots: &[String],
    ) -> Result<(), GraphError> {
        self.parent
            .settle_stopped(activation, extra_descendant_roots)
            .await
    }
}

impl AdkParallelBranchRuntime {
    /// Propose the lineage a brand-new occurrence freezes. An existing
    /// occurrence keeps its own and ignores this.
    fn mint_lineage(
        &self,
        activation: &ParallelActivation,
        branches: &[ParallelBranchDefinition],
        inputs: &[FrozenBranchInput],
    ) -> Result<(ParallelChildOrigin, Vec<String>), GraphError> {
        let origin = self.checkpoints.child_origin(activation)?;
        let mut threads = Vec::with_capacity(inputs.len());
        for input in inputs {
            let branch = branches.get(input.ordinal).ok_or_else(|| {
                parallel_error(
                    "graph.parallel.corrupt_occurrence",
                    "a frozen branch ordinal is invalid",
                )
            })?;
            threads.push(self.checkpoints.branch_thread_id(
                activation,
                branch,
                input.ordinal,
                &input.input_digest,
                &origin,
            )?);
        }
        Ok((origin, threads))
    }

    fn project_inputs(
        &self,
        activation: &mut ParallelActivation,
        source: &FanoutSource,
        branches: &[ParallelBranchDefinition],
        parent: &State,
    ) -> Result<Vec<FrozenBranchInput>, GraphError> {
        // Validate before business-state cloning or any mapping/child admission.
        validate_input_state(parent)?;
        if let Some(inputs) = source.frozen_inputs(branches, parent) {
            // The digest is the source's own (a Map item's is main's
            // `map.item-input.v1` over the item); the child runs on its
            // worker's projection of that input, as a Parallel member does.
            let frozen = inputs?
                .into_iter()
                .zip(branches)
                .enumerate()
                .map(|(ordinal, (input, branch))| {
                    let projected = self
                        .graphs
                        .project_input(branch, &input.input)
                        .map_err(|error| source.child_input_error(branch.id(), error))?;
                    validate_state(&projected)?;
                    Ok(FrozenBranchInput {
                        branch_id: branch.id().to_owned(),
                        node: branch.node().to_owned(),
                        ordinal,
                        owned_definition_digest: input.owned_definition_digest,
                        input_digest: input.input_digest,
                        input: projected,
                    })
                })
                .collect::<Result<Vec<_>, GraphError>>()?;
            let serialized_inputs = serde_json::to_value(&frozen).map_err(|_| {
                parallel_error(
                    "graph.parallel.invalid_mapping",
                    "the branch inputs cannot be encoded",
                )
            })?;
            ensure_bounded_json(&serialized_inputs, MAX_BRANCH_INPUT_BYTES, "input")?;
            return Ok(frozen);
        }
        // Evaluate every mapping before any branch runs.
        let business = business_state(parent);
        let mut frozen = Vec::with_capacity(branches.len());
        let mut config = digest::Context::new(&digest::SHA256);
        config.update(b"elitea.graph.parallel.owned-config.v1\0");
        config.update(&activation.config_digest);
        for (ordinal, branch) in branches.iter().enumerate() {
            let input = self.graphs.project_input(branch, &business)?;
            validate_state(&input)?;
            if input != business_state(&input) {
                return Err(parallel_error(
                    "graph.parallel.invalid_mapping",
                    "branch business input contains continuation controls",
                ));
            }
            let owned_definition_digest = self.graphs.owned_definition_digest(branch)?;
            if owned_definition_digest == [0; 32] {
                return Err(parallel_error(
                    "graph.parallel.invalid_configuration",
                    "an owned branch definition digest is missing",
                ));
            }
            config.update(&owned_definition_digest);
            frozen.push(FrozenBranchInput {
                branch_id: branch.id().to_owned(),
                node: branch.node().to_owned(),
                ordinal,
                owned_definition_digest,
                input_digest: projected_input_digest(&input)?,
                input,
            });
        }
        activation
            .config_digest
            .copy_from_slice(config.finish().as_ref());
        let serialized_inputs = serde_json::to_value(&frozen).map_err(|_| {
            parallel_error(
                "graph.parallel.invalid_mapping",
                "the branch inputs cannot be encoded",
            )
        })?;
        ensure_bounded_json(&serialized_inputs, MAX_BRANCH_INPUT_BYTES, "input")?;
        Ok(frozen)
    }

    async fn restore_branches(
        &self,
        activation: &ParallelActivation,
        declared: &[ParallelBranchDefinition],
        inputs: &[FrozenBranchInput],
        origin: &ParallelChildOrigin,
        child_threads: &[String],
    ) -> Result<Vec<PreparedParallelBranch>, GraphError> {
        let branches = inputs
            .iter()
            .map(|input| {
                declared
                    .get(input.ordinal)
                    .ok_or_else(|| {
                        parallel_error(
                            "graph.parallel.corrupt_occurrence",
                            "a frozen branch ordinal is invalid",
                        )
                    })
                    .cloned()
            })
            .collect::<Result<Vec<_>, _>>()?;
        let requests = inputs
            .iter()
            .zip(&branches)
            .map(|(input, branch)| ParallelChildRequest {
                branch,
                ordinal: input.ordinal,
                input_digest: &input.input_digest,
                path_free: !self.graphs.requires_application_family(branch),
            })
            .collect::<Vec<_>>();
        // One batched activation and one batched receipt read for every child.
        let children = self
            .checkpoints
            .prepare_children(activation, &requests, origin)
            .await?;
        let mut fallback_threads: Vec<String> = children
            .iter()
            .flat_map(|prepared| prepared.child.admitted_threads.iter().cloned())
            .collect();
        let retained_leases: Vec<Arc<dyn Checkpointer>> = children
            .iter()
            .map(|prepared| Arc::clone(&prepared.child.checkpointer))
            .collect();
        let retained_tool_pipelines: Vec<
            Arc<dyn super::tool_pipeline_threads::ToolPipelineAdmission>,
        > = children
            .iter()
            .filter_map(|prepared| prepared.child.tool_pipelines.clone())
            .collect();
        let restored = self
            .validate_and_restore_prepared(inputs, branches, child_threads, children)
            .await;
        match restored {
            Ok(prepared) => Ok(prepared),
            Err(error) => {
                for admission in &retained_tool_pipelines {
                    fallback_threads.extend(admission.tool_threads().live_thread_ids());
                }
                let retain_fail_closed = || {
                    if let Some(budget) = self.checkpoints.child_run_fanout_budget() {
                        let _ = budget
                            .retain_parked_threads(fallback_threads.iter().map(String::as_str));
                    }
                };
                if is_lease_lost(&error) {
                    retain_fail_closed();
                    drop(retained_tool_pipelines);
                    drop(retained_leases);
                    return Err(error);
                }
                if let Err(settle_error) = self.parent.settle_stopped(activation, &[]).await {
                    retain_fail_closed();
                    tracing::warn!(
                        target: "elitea.graph.parallel",
                        node_id = %activation.node_id,
                        settle_code = graph_error_code(&settle_error),
                        "failed to settle stopped occurrence during restore; retaining threads fail-closed"
                    );
                    drop(retained_tool_pipelines);
                    drop(retained_leases);
                    if is_lease_lost(&settle_error) {
                        return Err(settle_error);
                    }
                    return Err(error);
                }
                drop(retained_tool_pipelines);
                drop(retained_leases);
                Err(error)
            }
        }
    }

    async fn validate_and_restore_prepared(
        &self,
        inputs: &[FrozenBranchInput],
        branches: Vec<ParallelBranchDefinition>,
        child_threads: &[String],
        children: Vec<PreparedChildCheckpoint>,
    ) -> Result<Vec<PreparedParallelBranch>, GraphError> {
        if children.len() != inputs.len() {
            return Err(parallel_error(
                "graph.parallel.invalid_child_scope",
                "the prepared child set does not match the frozen occurrence",
            ));
        }
        let mut prepared = Vec::with_capacity(inputs.len());
        for (position, ((input, branch), prepared_child)) in inputs
            .iter()
            .cloned()
            .zip(branches)
            .zip(children)
            .enumerate()
        {
            let PreparedChildCheckpoint { child, latest } = prepared_child;
            if child_threads.get(position) != Some(&child.thread_id) {
                return Err(parallel_error(
                    "graph.parallel.corrupt_occurrence",
                    "a restored branch does not match its frozen identity",
                ));
            }
            if !child.admitted_threads.contains(&child.thread_id)
                || child.admitted_threads.len() > 129
                || child.admitted_threads.iter().any(|thread| {
                    thread.is_empty()
                        || thread.len()
                            > crate::agents::pipeline::scoped_applications::MAX_CHECKPOINT_THREAD_BYTES
                        || thread.chars().any(char::is_control)
                })
            {
                return Err(parallel_error(
                    "graph.parallel.invalid_child_scope",
                    "the exact branch checkpoint family is invalid",
                ));
            }
            let had_latest = latest.is_some();
            let replay = match latest {
                Some(saved) => {
                    restored_replay(self, &branch, &child.thread_id, &child.checkpointer, saved)
                        .await?
                }
                None => None,
            };
            let restored_mid_run = had_latest && replay.is_none();
            prepared.push(PreparedParallelBranch {
                branch,
                ordinal: input.ordinal,
                input: input.input,
                store: child.checkpointer,
                thread_id: child.thread_id,
                admitted_threads: child.admitted_threads,
                node_recovery: child.node_recovery,
                tool_pipelines: child.tool_pipelines,
                parallel_authority: child.parallel_authority,
                restored_mid_run,
                family_size: inputs.len(),
                replay,
            });
        }
        Ok(prepared)
    }

    async fn invoke_inner(
        &self,
        activation: &ParallelActivation,
        branch: PreparedParallelBranch,
        checkpoint: Arc<BranchReceiptCheckpointer>,
        context: &NodeContext,
    ) -> Result<ParallelBranchOutcome, GraphError> {
        let graph = self.graphs.compile_branch(
            &branch.branch,
            ParallelBranchExecution::new(
                Arc::clone(&checkpoint),
                activation.clone(),
                branch.branch.node().to_owned(),
                branch.ordinal,
                branch.thread_id.clone(),
                branch.admitted_threads.clone(),
                context
                    .state
                    .get(super::node_events::PIPELINE_NODE_EVENT_SCOPE_STATE_KEY)
                    .cloned(),
            )
            .with_node_recovery(branch.node_recovery.clone())
            .with_tool_pipelines(branch.tool_pipelines.clone())
            .with_parallel_authority(branch.parallel_authority.clone())
            .with_family_size(branch.family_size)
            .with_static_after_checkpoints(
                branch
                    .input
                    .get(super::static_pause::STATIC_AFTER_CHECKPOINTS_STATE_KEY)
                    .and_then(|value| serde_json::from_value(value.clone()).ok())
                    .unwrap_or_default(),
            ),
        )?;
        let mut config = ExecutionConfig::new(&branch.thread_id)
            .with_recursion_limit(super::compiler::PIPELINE_RECURSION_LIMIT);
        if let Some(parent) = &context.config.parent_context {
            config = config.with_parent_context(Arc::clone(parent));
        }
        match graph.invoke_detailed(branch.input, config).await {
            Ok(outcome) => {
                if outcome.goto_parent.is_some() {
                    return Err(parallel_error(
                        "graph.parallel.unsupported_parent_route",
                        "a parallel branch cannot route the parent graph",
                    ));
                }
                // The fenced terminal save this branch just made is the proof.
                let saved = checkpoint.last_saved()?.ok_or_else(|| {
                    parallel_error(
                        "graph.parallel.corrupt_receipt",
                        "a completed child checkpoint is missing",
                    )
                })?;
                if !saved.terminal || !matches!(saved.receipt, Some(BranchReceipt::Completed)) {
                    return Err(parallel_error(
                        "graph.parallel.corrupt_receipt",
                        "the completed child checkpoint is not proven",
                    ));
                }
                validate_state(&outcome.state)?;
                let terminal = self.graphs.project_result(&branch.branch, &outcome.state)?;
                terminal_outcome(terminal, saved.checkpoint_id)
            }
            Err(GraphError::Interrupted(interrupted)) => {
                let saved = checkpoint.last_saved()?.ok_or_else(|| {
                    parallel_error(
                        "graph.parallel.corrupt_receipt",
                        "a paused child checkpoint is missing",
                    )
                })?;
                if saved.checkpoint_id != interrupted.checkpoint_id
                    || interrupted.thread_id != branch.thread_id
                    || !matches!(saved.receipt, Some(BranchReceipt::Paused { .. }))
                {
                    return Err(parallel_error(
                        "graph.parallel.corrupt_receipt",
                        "the paused child checkpoint is not proven",
                    ));
                }
                let pause = ParallelBranchPause {
                    thread_id: interrupted.thread_id,
                    checkpoint_id: interrupted.checkpoint_id,
                    interrupt: interrupted.interrupt,
                    checkpointer: Arc::clone(&branch.store),
                };
                let cards = self.pause_cards(&branch.branch, &pause)?;
                Ok(ParallelBranchOutcome::Paused { pause, cards })
            }
            Err(error) => Err(error),
        }
    }
}

/// Classify one child's saved checkpoint by its lifecycle receipt only.
/// `None`: not started or found mid-run, so the child must run.
/// `resuming`: a restore or continuation. A pause receipt carried onto a later
/// checkpoint there means the child was resumed past that pause (its decision
/// applied) when its process was lost: it continues from that checkpoint and is
/// never parked again on the answered pause.
fn restored_outcome(
    runtime: &dyn ParallelBranchRuntime,
    branch: &ParallelBranchDefinition,
    thread_id: &str,
    store: &Arc<dyn Checkpointer>,
    saved: Checkpoint,
    resuming: bool,
) -> Result<Option<ParallelBranchOutcome>, GraphError> {
    if saved.thread_id != thread_id {
        return Err(parallel_error(
            "graph.parallel.corrupt_receipt",
            "the child checkpoint belongs to another thread",
        ));
    }
    Ok(match BranchReceiptCheckpointer::receipt(&saved)? {
        Some(BranchReceipt::Paused { .. })
            if resuming
                && !saved.pending_nodes.is_empty()
                && BranchReceiptCheckpointer::receipt_is_carried(&saved) =>
        {
            None
        }
        Some(BranchReceipt::Completed) if saved.pending_nodes.is_empty() => Some(terminal_outcome(
            runtime.project_result(branch, &saved.state)?,
            saved.checkpoint_id,
        )?),
        Some(BranchReceipt::Paused { interrupt }) if !saved.pending_nodes.is_empty() => {
            let pause = ParallelBranchPause {
                thread_id: thread_id.to_owned(),
                checkpoint_id: saved.checkpoint_id,
                interrupt,
                checkpointer: Arc::clone(store),
            };
            let cards = runtime.pause_cards(branch, &pause)?;
            Some(ParallelBranchOutcome::Paused { pause, cards })
        }
        Some(BranchReceipt::Failed { code }) if valid_failure_code(&code) => {
            Some(ParallelBranchOutcome::Failed {
                failure: branch_failure(&code),
                checkpoint_id: Some(saved.checkpoint_id),
            })
        }
        None if saved.pending_nodes.is_empty() => {
            return Err(parallel_error(
                "graph.parallel.corrupt_receipt",
                "a terminal child has no lifecycle receipt",
            ));
        }
        None => None,
        Some(_) => {
            return Err(parallel_error(
                "graph.parallel.corrupt_receipt",
                "the child receipt contradicts its frontier",
            ));
        }
    })
}

/// FU-273: the child's own truth when its latest rows were saved by a resume
/// of a pause inside its saved pipelines that never reached a receipt of its
/// own (none, or one carried from that pause), and none of the pipelines the
/// pause names saved past its own paused checkpoint: nothing durable shows
/// the decision applied (its resume controls bind to the pause row).
///
/// The pause row is returned: the child stays parked there and its decision
/// is re-delivered against that row, so the paused call's node journal
/// decides. A lost attempt's newer row is never a frontier the child
/// continues from without its decision, and the decision is never answered
/// as applied. `None`: the latest row is the truth.
async fn unproven_resume(
    runtime: &dyn ParallelBranchRuntime,
    branch: &ParallelBranchDefinition,
    thread_id: &str,
    store: &Arc<dyn Checkpointer>,
    latest: &Checkpoint,
) -> Result<Option<Checkpoint>, GraphError> {
    if !resumed_without_receipt(latest)? {
        return Ok(None);
    }
    let history = store.list(thread_id).await?;
    let start = history.len().saturating_sub(MAX_ANSWERED_PAUSE_SCAN);
    let Some(saved) = history
        .into_iter()
        .skip(start)
        .rev()
        .filter(|saved| saved.thread_id == thread_id)
        .find_map(|saved| match resumed_without_receipt(&saved) {
            Ok(true) => None,
            Ok(false) => Some(Ok(saved)),
            Err(error) => Some(Err(error)),
        })
        .transpose()?
    else {
        return Ok(None);
    };
    let Some(BranchReceipt::Paused { interrupt }) = BranchReceiptCheckpointer::receipt(&saved)?
    else {
        return Ok(None);
    };
    let pause = ParallelBranchPause {
        thread_id: thread_id.to_owned(),
        checkpoint_id: saved.checkpoint_id.clone(),
        interrupt,
        checkpointer: Arc::clone(store),
    };
    // Proves the pause shape as a restore does.
    runtime.pause_cards(branch, &pause)?;
    let nested = super::parallel_cards::nested_pause_checkpoints(&pause);
    if nested.is_empty() {
        return Ok(None);
    }
    for (nested_thread, paused_at) in &nested {
        // A pipeline the pause names with no row at all is a broken state,
        // never progress: refused typed, not continued without the decision.
        let latest = store.load(nested_thread).await?.ok_or_else(|| {
            parallel_error(
                "graph.parallel.corrupt_receipt",
                "a pipeline the child's pause names has no checkpoint",
            )
        })?;
        if latest.checkpoint_id != *paused_at {
            return Ok(None);
        }
    }
    Ok(Some(saved))
}

/// The branch's checkpoints as they stood at its pause row: a decision
/// re-delivered after a lost resume binds to that row (FU-273). Read-only.
struct PauseRowView {
    inner: Arc<dyn Checkpointer>,
    pause: Checkpoint,
}

#[async_trait]
impl Checkpointer for PauseRowView {
    async fn save(&self, _checkpoint: &Checkpoint) -> Result<String, GraphError> {
        Err(read_only_pause())
    }

    async fn load(&self, thread: &str) -> Result<Option<Checkpoint>, GraphError> {
        if thread == self.pause.thread_id {
            return Ok(Some(self.pause.clone()));
        }
        self.inner.load(thread).await
    }

    async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.inner.load_by_id(id).await
    }

    async fn list(&self, thread: &str) -> Result<Vec<Checkpoint>, GraphError> {
        self.inner.list(thread).await
    }

    async fn delete(&self, _thread: &str) -> Result<(), GraphError> {
        Err(read_only_pause())
    }

    async fn prune(&self, _thread: &str, _policy: &RetentionPolicy) -> Result<usize, GraphError> {
        Err(read_only_pause())
    }
}

fn read_only_pause() -> GraphError {
    parallel_error(
        "graph.parallel.corrupt_occurrence",
        "a re-delivered decision's pause view is read-only",
    )
}

/// A restored child's replay: its pause when a lost resume left it unproven
/// (FU-273), otherwise its latest row.
async fn restored_replay(
    runtime: &dyn ParallelBranchRuntime,
    branch: &ParallelBranchDefinition,
    thread_id: &str,
    store: &Arc<dyn Checkpointer>,
    saved: Checkpoint,
) -> Result<Option<ParallelBranchOutcome>, GraphError> {
    match unproven_resume(runtime, branch, thread_id, store, &saved).await? {
        Some(pause) => restored_outcome(runtime, branch, thread_id, store, pause, false),
        None => restored_outcome(runtime, branch, thread_id, store, saved, true),
    }
}

/// A row saved mid-run: frontier left, and no receipt of its own.
fn resumed_without_receipt(saved: &Checkpoint) -> Result<bool, GraphError> {
    Ok(!saved.pending_nodes.is_empty()
        && match BranchReceiptCheckpointer::receipt(saved)? {
            None => true,
            Some(BranchReceipt::Paused { .. }) => {
                BranchReceiptCheckpointer::receipt_is_carried(saved)
            }
            Some(_) => false,
        })
}

/// The member ordinal is 1-based (contract §3.1).
fn card_identities(
    activation: &ParallelActivation,
    ordinal: usize,
    thread_id: &str,
    pause_checkpoint_id: &str,
    cards: &[ParallelPauseCard],
) -> Result<Vec<CardIdentity>, GraphError> {
    let config_digest =
        elitea_agent_runtime::graph::fanout::identity::lowercase_hex(&activation.config_digest);
    let ordinal = u64::try_from(ordinal + 1).map_err(|_| invalid_pause())?;
    Ok(cards
        .iter()
        .map(|card| CardIdentity {
            interrupt_key: interrupt_key(&InterruptKeyInput {
                root_thread: &activation.root_thread_id,
                fanout_node_id: &activation.node_id,
                step: activation.step,
                config_digest: &config_digest,
                ordinal,
                child_thread: thread_id,
                child_paused_checkpoint_id: pause_checkpoint_id,
                interrupt_id: &card.interrupt_id,
                tool_call_id: &card.tool_call_id,
            }),
            interrupt_id: card.interrupt_id.clone(),
            child_paused_checkpoint_id: pause_checkpoint_id.to_owned(),
        })
        .collect())
}

/// Active occurrence state owned across `drive`, `land`, `park`, or settle.
struct OutcomeAttempt {
    activation: ParallelActivation,
    parked_key: ParkedOccurrenceKey,
    children: Arc<ParallelChildren>,
    active_guard: ActiveChildrenBudgetGuard,
    clean_drain: bool,
}

/// Keeps in-flight child threads pinned fail-closed in `RunFanoutBudget` if
/// `execute_outcome_inner` is dropped externally before settling, landing, or
/// parking completes.
struct ActiveChildrenBudgetGuard {
    run_budget: Option<Arc<RunFanoutBudget>>,
    children: Option<Arc<ParallelChildren>>,
}

impl ActiveChildrenBudgetGuard {
    fn disarm(&mut self) {
        self.children = None;
    }
}

impl Drop for ActiveChildrenBudgetGuard {
    fn drop(&mut self) {
        if let (Some(budget), Some(children)) = (&self.run_budget, self.children.take()) {
            let live = children.live_budget_threads();
            if !live.is_empty() {
                let _ = budget.retain_parked_threads(live.iter().map(String::as_str));
            }
        }
    }
}

/// The planner's children as [`FanoutRunner`] sees them. Every future it
/// returns owns its inputs (`'static`).
struct ParallelChildren {
    runtime: Arc<dyn ParallelBranchRuntime>,
    /// The source's `kind`, carried by every child span.
    kind: FanoutKind,
    activation: ParallelActivation,
    context: Arc<NodeContext>,
    members: Vec<(String, String)>,
    branches: Vec<Arc<PreparedParallelBranch>>,
    /// Set while a child's batched preparation read is still its truth: its
    /// first run needs no second read (one fenced probe per fresh child).
    unread: Vec<AtomicBool>,
    restored: std::sync::Mutex<Option<Vec<RestoredChild>>>,
    /// The first infrastructure error a child adapter met; the node reports
    /// it instead of the runner's control code.
    fault: Arc<std::sync::Mutex<Option<GraphError>>>,
    /// Card frame parts of every proven pause (only when frames are sent).
    board: Option<Arc<CardBoard>>,
    /// Keeps `DecisionHub::any_initializing()` true until unjoined nested
    /// fan-out branches register their runners (SEC-09).
    nested_restore_guards: std::sync::Mutex<Vec<NestedRestoreGuard>>,
}

/// The frame parts of each card a child's proven pause opened, by interrupt
/// key: filled where the pause is proven (a run or a restore), taken once by
/// the frames adapter when the runner opens the card.
#[derive(Default)]
pub(crate) struct CardBoard(std::sync::Mutex<BTreeMap<String, FanoutCardParts>>);

impl CardBoard {
    fn record(
        &self,
        pause: &ParallelBranchPause,
        cards: &[CardIdentity],
    ) -> Result<(), GraphError> {
        // A pipeline child's pause holds exactly one card.
        let [card] = cards else {
            return Err(invalid_pause());
        };
        let parts = super::parallel_cards::card_parts(pause)?;
        self.0
            .lock()
            .map_err(|_| invalid_pause())?
            .insert(card.interrupt_key.clone(), parts);
        Ok(())
    }

    fn take(&self, interrupt_key: &str) -> Option<FanoutCardParts> {
        self.0.lock().ok()?.remove(interrupt_key)
    }
}

impl ParallelChildren {
    fn new(
        runtime: Arc<dyn ParallelBranchRuntime>,
        kind: FanoutKind,
        activation: ParallelActivation,
        context: Arc<NodeContext>,
        prepared: Vec<PreparedParallelBranch>,
        board: Option<Arc<CardBoard>>,
    ) -> Result<Self, GraphError> {
        let mut members = Vec::with_capacity(prepared.len());
        let mut restored = Vec::with_capacity(prepared.len());
        let mut branches = Vec::with_capacity(prepared.len());
        let mut unread = Vec::with_capacity(prepared.len());
        for mut branch in prepared {
            members.push((
                branch.branch.id().to_owned(),
                branch.branch.node().to_owned(),
            ));
            unread.push(AtomicBool::new(branch.replay.is_none()));
            restored.push(match branch.replay.take() {
                None => RestoredChild::Pending,
                Some(replay) => {
                    match to_child_run(&activation, &branch, replay, "", board.as_deref())? {
                        ChildRun::Settled { terminal, .. } => RestoredChild::Settled(terminal),
                        ChildRun::Paused {
                            checkpoint_id,
                            cards,
                            delegated_nested_fanout,
                        } => RestoredChild::Paused {
                            checkpoint_id,
                            cards,
                            delegated_nested_fanout,
                        },
                        ChildRun::LeaseLost | ChildRun::Cancelled => {
                            return Err(parallel_error(
                                "graph.parallel.corrupt_receipt",
                                "a restored child holds no lifecycle receipt",
                            ));
                        }
                    }
                }
            });
            branches.push(Arc::new(branch));
        }
        Ok(Self {
            runtime,
            kind,
            activation,
            context,
            members,
            branches,
            unread,
            restored: std::sync::Mutex::new(Some(restored)),
            fault: Arc::new(std::sync::Mutex::new(None)),
            board,
            nested_restore_guards: std::sync::Mutex::new(Vec::new()),
        })
    }

    fn set_nested_restore_guards(&self, guards: Vec<NestedRestoreGuard>) {
        if let Ok(mut slot) = self.nested_restore_guards.lock() {
            *slot = guards;
        }
    }

    fn child_roots(&self) -> Vec<String> {
        self.branches
            .iter()
            .map(|branch| branch.thread_id.clone())
            .collect()
    }

    fn deferred_leases(
        &self,
        run_budget: Option<Arc<RunFanoutBudget>>,
        parked_key: Option<ParkedOccurrenceKey>,
    ) -> DeferredBranchLeases {
        let stores = self
            .branches
            .iter()
            .map(|branch| Arc::clone(&branch.store))
            .collect();
        let tool_pipelines = self
            .branches
            .iter()
            .filter_map(|branch| branch.tool_pipelines.clone())
            .collect();
        let live_threads = self.live_budget_threads();
        DeferredBranchLeases::new(stores, tool_pipelines, run_budget, parked_key, live_threads)
    }

    fn take_fault(&self) -> Option<GraphError> {
        self.fault.lock().ok().and_then(|mut fault| fault.take())
    }

    /// Thread IDs currently leased by this fan-out's branch families and their
    /// admitted dynamic `/pt1:` pipeline tool calls.
    fn live_budget_threads(&self) -> Vec<String> {
        let mut threads = Vec::new();
        for branch in &self.branches {
            threads.extend(branch.admitted_threads.iter().cloned());
            if let Some(admission) = &branch.tool_pipelines {
                threads.extend(admission.tool_threads().live_thread_ids());
            }
        }
        threads
    }

    /// Record an adapter error and give the runner its control code.
    fn fault(&self, error: GraphError) -> FanoutRunError {
        let code = if is_lease_lost(&error) {
            FanoutRunError::LeaseLost
        } else {
            FanoutRunError::CorruptChild
        };
        record_fault(&self.fault, error);
        code
    }

    async fn view(&self, child: usize) -> Result<ChildCheckpointView, GraphError> {
        let branch = self.branch(child)?;
        let Some(saved) = branch.store.load(&branch.thread_id).await? else {
            return Ok(ChildCheckpointView::Running {
                checkpoint_id: None,
            });
        };
        let saved = unproven_resume(
            self.runtime.as_ref(),
            &branch.branch,
            &branch.thread_id,
            &branch.store,
            &saved,
        )
        .await?
        .unwrap_or(saved);
        let checkpoint_id = saved.checkpoint_id.clone();
        Ok(
            match restored_outcome(
                self.runtime.as_ref(),
                &branch.branch,
                &branch.thread_id,
                &branch.store,
                saved,
                false,
            )? {
                None => ChildCheckpointView::Running {
                    checkpoint_id: Some(checkpoint_id),
                },
                Some(ParallelBranchOutcome::Paused { pause, cards }) => {
                    let interrupt_ids = super::parallel_cards::nested_fanout_cards(&pause)
                        .map_or_else(
                            || cards.into_iter().map(|card| card.interrupt_id).collect(),
                            |nested| nested.into_iter().map(|card| card.interrupt_id).collect(),
                        );
                    ChildCheckpointView::Paused {
                        checkpoint_id: pause.checkpoint_id,
                        interrupt_ids,
                    }
                }
                Some(_) => ChildCheckpointView::Terminal { checkpoint_id },
            },
        )
    }

    fn branch(&self, child: usize) -> Result<&Arc<PreparedParallelBranch>, GraphError> {
        self.branches.get(child).ok_or_else(|| {
            parallel_error(
                "graph.parallel.corrupt_occurrence",
                "a fan-out child index is invalid",
            )
        })
    }

    async fn find_answered(
        &self,
        interrupt_key: &str,
    ) -> Result<Option<(usize, ChildCheckpointView)>, GraphError> {
        for (child, branch) in self.branches.iter().enumerate() {
            let history = branch.store.list(&branch.thread_id).await?;
            let start = history.len().saturating_sub(MAX_ANSWERED_PAUSE_SCAN);
            for saved in history.into_iter().skip(start) {
                if saved.thread_id != branch.thread_id || saved.pending_nodes.is_empty() {
                    continue;
                }
                let Some(BranchReceipt::Paused { interrupt }) =
                    BranchReceiptCheckpointer::receipt(&saved)?
                else {
                    continue;
                };
                let pause = ParallelBranchPause {
                    thread_id: branch.thread_id.clone(),
                    checkpoint_id: saved.checkpoint_id,
                    interrupt,
                    checkpointer: Arc::clone(&branch.store),
                };
                if super::parallel_cards::is_nested_fanout_pause(&pause) {
                    continue;
                }
                let cards = self.runtime.pause_cards(&branch.branch, &pause)?;
                let keys = card_identities(
                    &self.activation,
                    branch.ordinal,
                    &branch.thread_id,
                    &pause.checkpoint_id,
                    &cards,
                )?;
                if keys.iter().any(|card| card.interrupt_key == interrupt_key) {
                    return Ok(Some((child, self.view(child).await?)));
                }
            }
        }
        Ok(None)
    }
}

fn prepared_live_budget_threads(prepared: &[PreparedParallelBranch]) -> Vec<String> {
    let mut threads = Vec::new();
    for branch in prepared {
        threads.extend(branch.admitted_threads.iter().cloned());
        if let Some(admission) = &branch.tool_pipelines {
            threads.extend(admission.tool_threads().live_thread_ids());
        }
    }
    threads
}

fn record_fault(slot: &std::sync::Mutex<Option<GraphError>>, error: GraphError) {
    if let Ok(mut fault) = slot.lock() {
        fault.get_or_insert(error);
    }
}

#[async_trait]
impl FanoutChildren for ParallelChildren {
    fn members(&self) -> &[(String, String)] {
        &self.members
    }

    async fn restore(&self) -> Result<Vec<RestoredChild>, FanoutRunError> {
        self.restored
            .lock()
            .ok()
            .and_then(|mut restored| restored.take())
            .ok_or(FanoutRunError::CorruptChild)
    }

    async fn latest(&self, child: usize) -> Result<ChildCheckpointView, FanoutRunError> {
        self.view(child).await.map_err(|error| self.fault(error))
    }

    fn run(
        &self,
        child: usize,
        decisions: Vec<FetchedDecision>,
    ) -> adk_rust::futures::future::BoxFuture<'static, ChildRun> {
        let runtime = Arc::clone(&self.runtime);
        let activation = self.activation.clone();
        let kind = self.kind;
        let context = Arc::clone(&self.context);
        let fault = Arc::clone(&self.fault);
        let board = self.board.clone();
        let branch = self.branches.get(child).cloned();
        let unread = decisions.is_empty()
            && self
                .unread
                .get(child)
                .is_some_and(|unread| unread.swap(false, Ordering::AcqRel));
        Box::pin(async move {
            let Some(branch) = branch else {
                record_fault(
                    &fault,
                    parallel_error(
                        "graph.parallel.corrupt_occurrence",
                        "a fan-out child index is invalid",
                    ),
                );
                return ChildRun::Cancelled;
            };
            let span = fanout_trace::child_span(kind, &activation.node_id, branch.ordinal);
            let run = if unread {
                // Prepared without a receipt moments ago: run it.
                fanout_trace::child_admitted(&span, ChildStart::Fresh);
                let outcome = runtime
                    .invoke(&activation, branch.fresh(), &context)
                    .instrument(span.clone())
                    .await;
                to_child_run(&activation, &branch, outcome, "", board.as_deref())
            } else {
                run_child(
                    &*runtime,
                    &activation,
                    &context,
                    &branch,
                    decisions,
                    &span,
                    board.as_deref(),
                )
                .instrument(span.clone())
                .await
            };
            match run {
                Ok(run) => {
                    fanout_trace::child_finished(
                        &span,
                        match &run {
                            ChildRun::Settled {
                                terminal: ChildTerminal::Succeeded(_),
                                ..
                            } => ChildOutcome::Completed,
                            ChildRun::Settled { .. } => ChildOutcome::Failed,
                            ChildRun::Paused { .. } => ChildOutcome::Paused,
                            ChildRun::LeaseLost => ChildOutcome::LeaseLost,
                            ChildRun::Cancelled => ChildOutcome::Cancelled,
                        },
                    );
                    if matches!(run, ChildRun::LeaseLost) {
                        record_fault(&fault, lease_lost_error());
                    }
                    run
                }
                Err(error) => {
                    fanout_trace::child_finished(
                        &span,
                        if is_lease_lost(&error) {
                            ChildOutcome::LeaseLost
                        } else {
                            ChildOutcome::Failed
                        },
                    );
                    let lease_lost = is_lease_lost(&error);
                    record_fault(&fault, error);
                    if lease_lost {
                        ChildRun::LeaseLost
                    } else {
                        // Not a business outcome: the activation stops typed.
                        ChildRun::Cancelled
                    }
                }
            }
        })
    }

    async fn answered_pause(
        &self,
        interrupt_key: &str,
    ) -> Result<Option<(usize, ChildCheckpointView)>, FanoutRunError> {
        self.find_answered(interrupt_key)
            .await
            .map_err(|error| self.fault(error))
    }
}

/// One child run: replay what its own checkpoint proves, continue it, or
/// resume it with exactly its decisions.
async fn load_child_restored(
    runtime: &dyn ParallelBranchRuntime,
    branch: &PreparedParallelBranch,
    resuming: bool,
) -> Result<(String, Option<ParallelBranchOutcome>), GraphError> {
    let mut store = Arc::clone(&branch.store);
    let latest = match branch.store.load(&branch.thread_id).await? {
        Some(saved) => Some(
            match unproven_resume(
                runtime,
                &branch.branch,
                &branch.thread_id,
                &branch.store,
                &saved,
            )
            .await?
            {
                Some(pause) => {
                    store = Arc::new(PauseRowView {
                        inner: Arc::clone(&branch.store),
                        pause: pause.clone(),
                    });
                    pause
                }
                None => saved,
            },
        ),
        None => None,
    };
    let latest_id = latest
        .as_ref()
        .map(|saved| saved.checkpoint_id.clone())
        .unwrap_or_default();
    let restored = match latest {
        Some(saved) => restored_outcome(
            runtime,
            &branch.branch,
            &branch.thread_id,
            &store,
            saved,
            resuming,
        )?,
        None => None,
    };
    Ok((latest_id, restored))
}

async fn run_child(
    runtime: &dyn ParallelBranchRuntime,
    activation: &ParallelActivation,
    context: &NodeContext,
    branch: &PreparedParallelBranch,
    decisions: Vec<FetchedDecision>,
    span: &tracing::Span,
    board: Option<&CardBoard>,
) -> Result<ChildRun, GraphError> {
    let (latest_id, restored) = load_child_restored(runtime, branch, decisions.is_empty()).await?;
    if decisions.is_empty() {
        if let Some(replay) = restored {
            // A delegated nested fan-out branch wakes with empty decisions so
            // its inner runner re-enters and reads decided cards from the hub.
            let is_nested = matches!(
                &replay,
                ParallelBranchOutcome::Paused { pause, .. }
                    if super::parallel_cards::is_nested_fanout_pause(pause)
            );
            if !is_nested {
                // Settled or paused already: never run completed work again.
                fanout_trace::child_admitted(span, ChildStart::Restored);
                return to_child_run(activation, branch, replay, &latest_id, board);
            }
            if let ParallelBranchOutcome::Paused { pause, .. } = replay {
                let controls = runtime.resume_input(&branch.branch, &pause, &[]).await?;
                if controls.keys().any(|key| !is_resume_key(key)) {
                    return Err(parallel_error(
                        "graph.parallel.invalid_resume",
                        "a branch continuation contains a business update",
                    ));
                }
                fanout_trace::child_admitted(span, ChildStart::Resumed);
                let mut resumed = branch.fresh();
                resumed.input.extend(controls);
                let outcome = runtime.invoke(activation, resumed, context).await;
                return to_child_run(activation, branch, outcome, &pause.checkpoint_id, board);
            }
        }
        fanout_trace::child_admitted(span, ChildStart::Fresh);
        let outcome = runtime.invoke(activation, branch.fresh(), context).await;
        return to_child_run(activation, branch, outcome, &latest_id, board);
    }
    let Some(ParallelBranchOutcome::Paused { pause, cards }) = restored else {
        return Err(stale_decision());
    };
    let identities = card_identities(
        activation,
        branch.ordinal,
        &branch.thread_id,
        &pause.checkpoint_id,
        &cards,
    )?;
    let mut selected = Vec::with_capacity(decisions.len());
    for decision in &decisions {
        let card = identities
            .iter()
            .position(|identity| identity.interrupt_key == decision.interrupt_key)
            .and_then(|position| cards.get(position))
            .ok_or_else(stale_decision)?;
        selected.push(parallel_decision(card, decision)?);
    }
    if credential_unavailable(runtime, &pause, &selected) {
        fanout_trace::child_admitted(span, ChildStart::Resumed);
        return to_child_run(
            activation,
            branch,
            ParallelBranchOutcome::Failed {
                failure: branch_failure(BRANCH_CREDENTIAL_UNAVAILABLE_CODE),
                checkpoint_id: Some(pause.checkpoint_id.clone()),
            },
            &pause.checkpoint_id,
            board,
        );
    }
    let controls = runtime
        .resume_input(&branch.branch, &pause, &selected)
        .await?;
    if controls.keys().any(|key| !is_resume_key(key)) {
        return Err(parallel_error(
            "graph.parallel.invalid_resume",
            "a branch continuation contains a business update",
        ));
    }
    fanout_trace::child_admitted(span, ChildStart::Resumed);
    let mut resumed = branch.fresh();
    resumed.input.extend(controls);
    let outcome = runtime.invoke(activation, resumed, context).await;
    to_child_run(activation, branch, outcome, &pause.checkpoint_id, board)
}

/// FU-250: an `authorize` resumes only with its credential: the decision
/// named one and Main resolved the card's server's token for this run.
/// Otherwise the branch ends typed before anything resumes or runs.
fn credential_unavailable(
    runtime: &dyn ParallelBranchRuntime,
    pause: &ParallelBranchPause,
    decisions: &[ParallelDecision],
) -> bool {
    super::parallel_cards::delegated_auth_server(pause).is_some_and(|server_url| {
        decisions.iter().any(|decision| {
            decision.action == "authorize"
                && (!decision.credential || !runtime.delegated_credential(&server_url))
        })
    })
}

/// `fallback` names the checkpoint the child stood at when its run left no
/// newer receipt (a failure before any save).
fn to_child_run(
    activation: &ParallelActivation,
    branch: &PreparedParallelBranch,
    outcome: ParallelBranchOutcome,
    fallback: &str,
    board: Option<&CardBoard>,
) -> Result<ChildRun, GraphError> {
    Ok(match outcome {
        ParallelBranchOutcome::Completed {
            outputs,
            checkpoint_id,
        } => ChildRun::Settled {
            terminal: ChildTerminal::Succeeded(outputs),
            checkpoint_id,
        },
        ParallelBranchOutcome::Failed {
            failure,
            checkpoint_id,
        } => ChildRun::Settled {
            // The support reference names the frozen child, never the failure.
            terminal: ChildTerminal::Failed(ChildFailure {
                support_ref: Some(elitea_agent_runtime::graph::fanout::plan::support_ref_for(
                    &branch.thread_id,
                )),
                ..failure
            }),
            checkpoint_id: checkpoint_id.unwrap_or_else(|| fallback.to_owned()),
        },
        ParallelBranchOutcome::Paused { pause, cards } => {
            if let Some(nested_cards) = super::parallel_cards::nested_fanout_cards(&pause) {
                return Ok(ChildRun::Paused {
                    cards: nested_cards,
                    checkpoint_id: pause.checkpoint_id,
                    delegated_nested_fanout: true,
                });
            }
            let cards = card_identities(
                activation,
                branch.ordinal,
                &branch.thread_id,
                &pause.checkpoint_id,
                &cards,
            )?;
            if let Some(board) = board {
                board.record(&pause, &cards)?;
            }
            ChildRun::Paused {
                cards,
                checkpoint_id: pause.checkpoint_id,
                delegated_nested_fanout: false,
            }
        }
        ParallelBranchOutcome::Cancelled => ChildRun::Cancelled,
        ParallelBranchOutcome::LeaseLost(error) => return Err(error),
    })
}

/// A fetched decision for one card of this exact pause, bounded.
fn parallel_decision(
    card: &ParallelPauseCard,
    decision: &FetchedDecision,
) -> Result<ParallelDecision, GraphError> {
    let value = decision.value.clone().unwrap_or_default();
    if !matches!(
        decision.action.as_str(),
        "approve"
            | "reject"
            | "edit"
            | "block_with_comment"
            | "authorize"
            | "skip"
            | "answer"
            | "continue"
    ) || value.chars().count() > MAX_DECISION_VALUE_CHARS
        || value.contains('\0')
    {
        return Err(parallel_error(
            "graph.parallel.invalid_decision",
            "a fan-out decision is outside its contract",
        ));
    }
    Ok(ParallelDecision {
        interrupt_id: card.interrupt_id.clone(),
        tool_call_id: card.tool_call_id.clone(),
        action: decision.action.clone(),
        value,
        credential: decision.credential_ref.is_some(),
    })
}

/// ADK custom node implementing bounded, deterministic `wait: all`.
///
/// Every branch is a small independently checkpointed ADK graph. ADK writes its
/// empty-frontier terminal checkpoint before `invoke_detailed` returns. If the
/// parent process then dies, replaying the same activation loads completed
/// branches without invoking their nodes again. External effects still need a
/// stable effect identity because a process can die after an effect but before
/// the branch graph reaches its checkpoint.
pub(crate) struct DurableParallelNode {
    source: FanoutSource,
    runtime: Arc<dyn ParallelBranchRuntime>,
    deadline: Option<tokio::time::Instant>,
    cancellation: Option<Arc<FanoutCancellation>>,
    decisions: Arc<dyn DecisionSource>,
    decision_hub: Option<Arc<DecisionHub>>,
    run_budget: Option<Arc<RunFanoutBudget>>,
    fanout_depth: usize,
    composition_depth: usize,
    events: Arc<dyn FanoutEvents>,
    /// The run's event stream: card and member frames go out on it, and an
    /// On Error `stop` caused by a child that may have started ends the run
    /// with its registered reason.
    node_events: Option<super::node_events::PipelineNodeEventSender>,
    /// The member tier name per branch (§3.3); the branch node id by default.
    member_names: Vec<String>,
    permits: ChildPermits,
    /// The output key's declared reducer, if it declares one.
    output_reducer: Option<StateReducer>,
    /// Optional worker node kind (`application`, `llm`, `code`, ...) for Map.
    worker_kind: Option<&'static str>,
}

impl DurableParallelNode {
    pub(crate) fn new(
        definition: ParallelNodeDefinition,
        runtime: Arc<dyn ParallelBranchRuntime>,
    ) -> Self {
        Self::from_source(FanoutSource::Parallel(definition), runtime)
    }

    /// A fan-out node over any closed source (a Parallel or a Map).
    pub(crate) fn from_source(
        source: FanoutSource,
        runtime: Arc<dyn ParallelBranchRuntime>,
    ) -> Self {
        Self {
            source,
            runtime,
            deadline: None,
            cancellation: None,
            decisions: Arc::new(NoDecisions),
            decision_hub: None,
            run_budget: None,
            fanout_depth: 1,
            composition_depth: 0,
            events: Arc::new(NoEvents),
            node_events: None,
            member_names: Vec::new(),
            permits: worker_child_permits(),
            output_reducer: None,
            worker_kind: None,
        }
    }

    pub(crate) fn with_worker_kind(mut self, worker_kind: Option<&'static str>) -> Self {
        self.worker_kind = worker_kind;
        self
    }

    /// Supply the owner's cancellation latch. The owner fires it; the node never polls.
    pub(crate) fn with_cancellation(mut self, cancellation: Arc<FanoutCancellation>) -> Self {
        self.cancellation = Some(cancellation);
        self
    }

    /// Supply the deadline from root execution authority at assembly.
    pub(crate) fn with_deadline(mut self, deadline: tokio::time::Instant) -> Self {
        self.deadline = Some(deadline);
        self
    }

    /// Main's claim-fenced decision ledger. Default: nothing is decided.
    #[cfg(test)]
    pub(crate) fn with_decisions(mut self, decisions: Arc<dyn DecisionSource>) -> Self {
        self.decisions = decisions;
        self
    }

    /// Central per-run decision router shared across concurrent/nested runners.
    pub(crate) fn with_decision_hub(mut self, hub: Arc<DecisionHub>) -> Self {
        self.decision_hub = Some(hub);
        self
    }

    /// Shared run-wide fan-out budget and depth coordinates for this node.
    pub(crate) fn with_run_budget(
        mut self,
        budget: Arc<RunFanoutBudget>,
        fanout_depth: usize,
        composition_depth: usize,
    ) -> Self {
        self.run_budget = Some(budget);
        self.fanout_depth = fanout_depth;
        self.composition_depth = composition_depth;
        self
    }

    /// The run's event stream. Default: none (no frames; the node error only).
    pub(crate) fn with_node_events(
        mut self,
        events: Option<super::node_events::PipelineNodeEventSender>,
    ) -> Self {
        self.node_events = events;
        self
    }

    /// The member tier name of each branch, in declared order.
    pub(crate) fn with_member_names(mut self, names: Vec<String>) -> Self {
        self.member_names = names;
        self
    }

    /// Card and member frames. Default: none.
    #[cfg(test)]
    pub(crate) fn with_events(mut self, events: Arc<dyn FanoutEvents>) -> Self {
        self.events = events;
        self
    }

    /// The output key's typed reducer, checked against the join at compile time.
    pub(crate) fn with_output_reducer(mut self, reducer: Option<StateReducer>) -> Self {
        self.output_reducer = reducer;
        self
    }

    pub(crate) async fn execute_outcome(
        &self,
        context: &NodeContext,
    ) -> Result<ParallelNodeOutcome, GraphError> {
        let span = fanout_trace::activation_span(
            self.source.kind(),
            self.source.id(),
            context.step,
            self.source.declared_children().map(<[_]>::len),
            usize::try_from(self.source.max_concurrency()).unwrap_or(usize::MAX),
            false,
        );
        fanout_trace::activation_started(&span);
        let result = self
            .execute_outcome_inner(context)
            .instrument(span.clone())
            .await;
        fanout_trace::activation_finished(
            &span,
            match &result {
                Ok(ParallelNodeOutcome::Completed(_)) => ActivationOutcome::Joined,
                Ok(ParallelNodeOutcome::Paused(_)) => ActivationOutcome::Paused,
                Err(error) if is_lease_lost(error) => ActivationOutcome::LeaseLost,
                Err(GraphError::NodeExecutionFailed { message, .. })
                    if message.starts_with("graph.parallel.cancel") =>
                {
                    ActivationOutcome::Cancelled
                }
                Err(_) => ActivationOutcome::Failed,
            },
        );
        result
    }

    async fn execute_outcome_inner(
        &self,
        context: &NodeContext,
    ) -> Result<ParallelNodeOutcome, GraphError> {
        self.validate()?;
        validate_input_state(&context.state)?;
        self.check_running(context)?;
        // A Map over no items lands its empty collection: no activation, no
        // child (the runner admits 1-64 children).
        if let Some(update) = self
            .source
            .empty_update(context, self.output_reducer)
            .map_err(join_error)?
        {
            return Ok(ParallelNodeOutcome::Completed(
                NodeOutput::new().with_update(self.source.output_key(), update),
            ));
        }
        let _depth_guard = match &self.run_budget {
            Some(budget) => Some(
                budget
                    .enter_fanout(self.fanout_depth, self.composition_depth)
                    .map_err(|_| {
                        parallel_error(
                            "graph.fanout.depth_limit",
                            "the fan-out exceeds the maximum nesting depth",
                        )
                    })?,
            ),
            None => None,
        };
        let mut activation = ParallelActivation::from_context(&self.source, context)?;
        // Register with the run's decision hub before the children are
        // prepared: preparing awaits the database, and a sibling fan-out of
        // the same step that is already fetching must see this runner (still
        // initializing) and never acknowledge its restored cards as stale.
        let decision_handle = self
            .decision_hub
            .as_ref()
            .map(|hub| hub.register_runner_for_thread(Some(&activation.root_thread_id)))
            .transpose()
            .map_err(|_| runner_error(FanoutRunError::InvalidConfiguration, None))?;
        let (prepared, _code_demand) = self.prepare_reporting(&mut activation, context).await?;
        let live_threads = prepared_live_budget_threads(&prepared);
        let child_roots: Vec<String> = prepared
            .iter()
            .map(|branch| branch.thread_id.clone())
            .collect();
        let parked_key = ParkedOccurrenceKey {
            owner_thread: activation.root_thread_id.clone(),
            node_id: activation.node_id.clone(),
            step: activation.step,
        };
        let nested_guards = match self
            .acquire_nested_restore_guards(decision_handle.as_ref(), &prepared)
            .await
        {
            Ok(guards) => guards,
            Err(error) => {
                return Err(self
                    .settle_failed_occurrence(
                        &activation,
                        &parked_key,
                        &live_threads,
                        &child_roots,
                        true,
                        error,
                    )
                    .await);
            }
        };
        let stop = Arc::new(FanoutStop::default());
        let cancel_signal = Arc::new(AtomicBool::new(false));
        let built = self.check_running(context).and_then(|()| {
            self.build_runner(
                activation.clone(),
                prepared,
                context,
                &stop,
                &cancel_signal,
                decision_handle,
            )
        });
        let (children, runner) = match built {
            Ok(built) => built,
            Err(error) => {
                drop(nested_guards);
                return Err(self
                    .settle_failed_occurrence(
                        &activation,
                        &parked_key,
                        &live_threads,
                        &child_roots,
                        true,
                        error,
                    )
                    .await);
            }
        };
        children.set_nested_restore_guards(nested_guards);
        let mut attempt = self.outcome_attempt(activation, parked_key, children);
        let outcome = self.drive(runner, &stop, &cancel_signal).await;
        attempt.clean_drain = !stop.drain_timed_out();
        self.finish_outcome(attempt, context, outcome).await
    }

    fn outcome_attempt(
        &self,
        activation: ParallelActivation,
        parked_key: ParkedOccurrenceKey,
        children: Arc<ParallelChildren>,
    ) -> OutcomeAttempt {
        let active_guard = ActiveChildrenBudgetGuard {
            run_budget: self.run_budget.clone(),
            children: Some(Arc::clone(&children)),
        };
        OutcomeAttempt {
            activation,
            parked_key,
            children,
            active_guard,
            clean_drain: true,
        }
    }

    async fn settle_children_failure(
        &self,
        attempt: OutcomeAttempt,
        error: GraphError,
    ) -> GraphError {
        let OutcomeAttempt {
            activation,
            parked_key,
            children,
            mut active_guard,
            clean_drain,
        } = attempt;
        let live = children.live_budget_threads();
        let roots = children.child_roots();
        let settled_err = self
            .settle_failed_occurrence(&activation, &parked_key, &live, &roots, clean_drain, error)
            .await;
        active_guard.disarm();
        drop(children);
        settled_err
    }

    async fn finish_outcome(
        &self,
        mut attempt: OutcomeAttempt,
        context: &NodeContext,
        outcome: Result<RunnerOutcome, FanoutRunError>,
    ) -> Result<ParallelNodeOutcome, GraphError> {
        let outcome = match outcome {
            Ok(outcome) => outcome,
            Err(error) => {
                attempt.clean_drain =
                    attempt.clean_drain && !matches!(error, FanoutRunError::CancelCleanupExceeded);
                let graph_error = runner_error(error, attempt.children.take_fault());
                return Err(self.settle_children_failure(attempt, graph_error).await);
            }
        };
        // A stop that raced the last child still wins over its result.
        if is_cancelled(context)
            || self
                .cancellation
                .as_deref()
                .is_some_and(FanoutCancellation::is_cancelled)
        {
            return Err(self
                .settle_children_failure(attempt, cancelled_error())
                .await);
        }
        match outcome {
            RunnerOutcome::Settled(settled) => match self.land(settled, context).await {
                Ok(outcome) => {
                    let leases = attempt
                        .children
                        .deferred_leases(self.run_budget.clone(), Some(attempt.parked_key.clone()));
                    self.runtime.defer_join_leases(&attempt.activation, leases);
                    attempt.active_guard.disarm();
                    drop(attempt);
                    Ok(outcome)
                }
                Err(error) => Err(self.settle_children_failure(attempt, error).await),
            },
            RunnerOutcome::Parked {
                open,
                decision_revision_seen,
            } => {
                self.park_outcome(attempt, &open, decision_revision_seen)
                    .await
            }
        }
    }

    async fn park_outcome(
        &self,
        mut attempt: OutcomeAttempt,
        open: &[CardIdentity],
        decision_revision_seen: u64,
    ) -> Result<ParallelNodeOutcome, GraphError> {
        if let Some(budget) = &self.run_budget {
            let live = attempt.children.live_budget_threads();
            let roots = attempt.children.child_roots();
            if budget
                .retain_parked_occurrence(attempt.parked_key.clone(), roots, live)
                .is_err()
            {
                let error = parallel_error(
                    "graph.fanout.child_thread_limit",
                    "the run's child thread limit is exceeded while parking",
                );
                return Err(self.settle_children_failure(attempt, error).await);
            }
        }
        attempt.active_guard.disarm();
        drop(attempt);
        Ok(ParallelNodeOutcome::Paused(
            NodeOutput::interrupt_with_data(
                "Parallel branches paused.",
                json!({
                    "schema": FANOUT_PARKED_SCHEMA,
                    "decision_revision_seen": decision_revision_seen,
                    "pending": open
                        .iter()
                        .map(|card| json!({
                            "interrupt_key": card.interrupt_key,
                            "interrupt_id": card.interrupt_id,
                        }))
                        .collect::<Vec<_>>(),
                }),
            ),
        ))
    }

    async fn acquire_nested_restore_guards(
        &self,
        decision_handle: Option<&RunnerDecisionHandle>,
        prepared: &[PreparedParallelBranch],
    ) -> Result<Vec<NestedRestoreGuard>, GraphError> {
        let Some(handle) = decision_handle else {
            return Ok(Vec::new());
        };
        let hub = handle.hub();
        let mut guards = Vec::new();
        let mut reserved = BTreeSet::new();
        for branch in prepared {
            if !branch.restored_mid_run {
                continue;
            }
            for thread in &branch.admitted_threads {
                if thread == &branch.thread_id || reserved.contains(thread) {
                    continue;
                }
                if let Some(checkpoint) = branch.store.load(thread).await?
                    && holds_parallel_occurrence(&checkpoint)
                {
                    reserved.insert(thread.clone());
                    guards.push(
                        hub.reserve_nested_restore(thread.clone()).map_err(|_| {
                            runner_error(FanoutRunError::InvalidConfiguration, None)
                        })?,
                    );
                }
            }
            if let Some(admission) = &branch.tool_pipelines {
                let dynamic_threads = admission
                    .persisted_tool_pipeline_fanout_threads(&branch.admitted_threads)
                    .await?;
                for thread in dynamic_threads {
                    if thread == branch.thread_id || !reserved.insert(thread.clone()) {
                        continue;
                    }
                    guards.push(
                        hub.reserve_nested_restore(thread).map_err(|_| {
                            runner_error(FanoutRunError::InvalidConfiguration, None)
                        })?,
                    );
                }
            }
        }
        Ok(guards)
    }

    #[cfg(test)]
    pub(super) async fn settle_failed_occurrence_for_test(
        &self,
        activation: &ParallelActivation,
        parked_key: &ParkedOccurrenceKey,
        live_threads: &[String],
        child_roots: &[String],
        clean_drain: bool,
        original_error: GraphError,
    ) -> GraphError {
        self.settle_failed_occurrence(
            activation,
            parked_key,
            live_threads,
            child_roots,
            clean_drain,
            original_error,
        )
        .await
    }

    async fn settle_failed_occurrence(
        &self,
        activation: &ParallelActivation,
        parked_key: &ParkedOccurrenceKey,
        live_threads: &[String],
        child_roots: &[String],
        clean_drain: bool,
        original_error: GraphError,
    ) -> GraphError {
        if is_lease_lost(&original_error) || !clean_drain {
            if let Some(budget) = &self.run_budget {
                let _ = budget.retain_parked_threads(live_threads.iter().map(String::as_str));
            }
            return original_error;
        }
        let (parked_keys, extra_roots) = self.run_budget.as_ref().map_or_else(
            || (Vec::new(), Vec::new()),
            |budget| budget.descendant_parked_occurrences(child_roots),
        );
        match self.runtime.settle_stopped(activation, &extra_roots).await {
            Ok(()) => {
                if let Some(budget) = &self.run_budget {
                    let _ = budget.unretain_parked_occurrence(parked_key);
                    let _ = budget.unretain_parked_occurrences(&parked_keys);
                }
                original_error
            }
            Err(settle_error) => {
                if let Some(budget) = &self.run_budget {
                    let _ = budget.retain_parked_threads(live_threads.iter().map(String::as_str));
                }
                tracing::warn!(
                    target: "elitea.graph.parallel",
                    node_id = %activation.node_id,
                    settle_code = graph_error_code(&settle_error),
                    "failed to settle stopped fan-out occurrence; retaining threads fail-closed"
                );
                if is_lease_lost(&settle_error) {
                    settle_error
                } else {
                    original_error
                }
            }
        }
    }

    fn build_runner(
        &self,
        activation: ParallelActivation,
        prepared: Vec<PreparedParallelBranch>,
        context: &NodeContext,
        stop: &Arc<FanoutStop>,
        cancel_signal: &Arc<AtomicBool>,
        decision_handle: Option<RunnerDecisionHandle>,
    ) -> Result<(Arc<ParallelChildren>, FanoutRunner), GraphError> {
        let mut run_context =
            NodeContext::new(context.state.clone(), context.config.clone(), context.step);
        if let Some(parent) = &context.config.parent_context {
            run_context.config.parent_context =
                Some(Arc::new(control::ParallelInvocationContext::new(
                    Arc::clone(parent),
                    Arc::clone(cancel_signal),
                )));
        }
        // With the run's event stream, every activation raises its cards and
        // member lifecycle as frames (contract §4, §9).
        let (events, board) = match &self.node_events {
            Some(sender) => {
                let board = Arc::new(CardBoard::default());
                let frames = self.frames(sender, &board, &activation, &prepared, context)?;
                (Arc::new(frames) as Arc<dyn FanoutEvents>, Some(board))
            }
            None => (Arc::clone(&self.events), None),
        };
        let children = Arc::new(ParallelChildren::new(
            Arc::clone(&self.runtime),
            self.source.kind(),
            activation,
            Arc::new(run_context),
            prepared,
            board,
        )?);
        let max_concurrency = usize::try_from(self.source.max_concurrency()).map_err(|_| {
            parallel_error(
                "graph.parallel.invalid_configuration",
                "the parallel concurrency does not fit this platform",
            )
        })?;
        let mut runner = FanoutRunner::new(
            children.clone(),
            Arc::clone(&self.decisions),
            events,
            self.permits.clone(),
            Arc::clone(stop),
            FanoutRunnerConfig {
                max_concurrency,
                on_error: self.source.on_error(),
                deadline: self.deadline,
            },
        )
        .map_err(|error| runner_error(error, None))?;
        if let Some(handle) = decision_handle {
            runner = runner.with_decision_handle(handle);
        }
        if let Some(budget) = &self.run_budget {
            runner = runner.with_run_budget(Arc::clone(budget));
        }
        Ok((children, runner))
    }

    /// Prepare (and on a first activation freeze) the children. A refusal
    /// of W3-2 D3 ends the run with the registered fan-out deadline failure;
    /// its one WARN fault line is already written.
    async fn prepare_reporting(
        &self,
        activation: &mut ParallelActivation,
        context: &NodeContext,
    ) -> Result<(Vec<PreparedParallelBranch>, Option<CodeFanoutDemandGuard>), GraphError> {
        let prepared = self
            .runtime
            .prepare_source(activation, &self.source, context)
            .await;
        if let Err(error) = &prepared
            && is_fanout_deadline_refusal(error)
            && let Some(events) = &self.node_events
        {
            let _ = events
                .send_execution_failure(
                    crate::protocol::output::FANOUT_DEADLINE_INSUFFICIENT_UPSTREAM_CODE,
                )
                .await;
        }
        prepared
    }

    fn frames(
        &self,
        sender: &super::node_events::PipelineNodeEventSender,
        board: &Arc<CardBoard>,
        activation: &ParallelActivation,
        prepared: &[PreparedParallelBranch],
        context: &NodeContext,
    ) -> Result<frames::ParallelFrames, GraphError> {
        use elitea_agent_runtime::graph::fanout::plan::{JoinMode, OnError};
        let invocation = context
            .config
            .parent_context
            .as_ref()
            .map(|parent| parent.invocation_id().to_owned())
            .ok_or_else(|| {
                parallel_error(
                    "graph.parallel.invalid_invocation",
                    "the parallel frames have no owning invocation",
                )
            })?;
        let enclosing = super::node_events::PipelineNodeEventScope::from_state(
            context
                .state
                .get(super::node_events::PIPELINE_NODE_EVENT_SCOPE_STATE_KEY),
        )
        .map_err(|_| {
            parallel_error(
                "graph.parallel.invalid_invocation",
                "the parallel event scope is invalid",
            )
        })?;
        let members = prepared
            .iter()
            .map(|branch| frames::MemberInput {
                branch_id: branch.branch.id(),
                name: self
                    .member_names
                    .get(branch.ordinal)
                    .map_or_else(|| branch.branch.node(), String::as_str),
                child_thread: &branch.thread_id,
            })
            .collect::<Vec<_>>();
        let join = Some(match self.source.join() {
            JoinMode::Append => "append",
            JoinMode::Keyed => "keyed",
            JoinMode::Merge => "merge",
        });
        let on_error = Some(match self.source.on_error() {
            OnError::Continue => "continue",
            OnError::Stop => "stop",
        });
        let raw_destination = self.source.output_key();
        let destination = (!raw_destination.is_empty()
            && raw_destination.len() <= 128
            && !raw_destination.chars().any(char::is_control))
        .then(|| raw_destination.to_owned());
        let max_concurrency = Some(self.source.max_concurrency().clamp(1, 1024));
        let worker = self
            .source
            .worker()
            .filter(|w| !w.is_empty() && w.len() <= 128 && !w.chars().any(char::is_control))
            .map(ToOwned::to_owned);
        let initial = prepared
            .iter()
            .map(|branch| match branch.replay.as_ref() {
                None => super::fanout_frames::FanoutMemberCountState::Remaining,
                Some(ParallelBranchOutcome::Completed { .. }) => {
                    super::fanout_frames::FanoutMemberCountState::Completed
                }
                Some(ParallelBranchOutcome::Paused { .. }) => {
                    super::fanout_frames::FanoutMemberCountState::Paused
                }
                Some(ParallelBranchOutcome::Failed { .. }) => {
                    super::fanout_frames::FanoutMemberCountState::Failed
                }
                Some(ParallelBranchOutcome::Cancelled | ParallelBranchOutcome::LeaseLost(_)) => {
                    super::fanout_frames::FanoutMemberCountState::Cancelled
                }
            })
            .collect();
        frames::ParallelFrames::new(
            sender.clone(),
            &invocation,
            Arc::clone(board),
            activation,
            &members,
            enclosing.as_ref(),
            frames::FanoutSummaryConfig {
                join,
                destination,
                on_error,
                max_concurrency,
                worker,
                worker_kind: self.worker_kind,
                initial,
            },
        )
        .map_err(|error| runner_error(error, None))
    }

    /// Run the runner while relaying the owner's latch into the stop, and the
    /// stop into every child's cancellation flag. Nothing here polls.
    async fn drive(
        &self,
        runner: FanoutRunner,
        stop: &FanoutStop,
        cancel_signal: &AtomicBool,
    ) -> Result<RunnerOutcome, FanoutRunError> {
        let run = runner.run();
        tokio::pin!(run);
        let latch = self.cancellation.as_deref();
        let (mut latched, mut relayed) = (false, false);
        loop {
            tokio::select! {
                biased;
                () = latch_cancelled(latch), if !latched => {
                    latched = true;
                    stop.fire();
                }
                () = stop.fired(), if !relayed => {
                    relayed = true;
                    cancel_signal.store(true, Ordering::Release);
                }
                result = &mut run => return result,
            }
        }
    }

    async fn land(
        &self,
        settled: Vec<plan::SettledChild>,
        context: &NodeContext,
    ) -> Result<ParallelNodeOutcome, GraphError> {
        let settled = self.source.project_settled(settled);
        let entries = match plan::join(self.source.join_kind(), self.source.on_error(), settled)
            .map_err(join_error)?
        {
            JoinOutcome::Joined(entries) => entries,
            JoinOutcome::Failed { key, failure } => {
                if failure.code == BRANCH_MAY_HAVE_STARTED_CODE
                    && let Some(events) = &self.node_events
                    && let Some(stop) = events
                        .approved_call_stop(
                            crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE,
                            self.source.id(),
                        )
                        .await
                {
                    return Err(stop);
                }
                // FU-288: the run ends with the registered fan-out failure, so
                // the chat says a member failed under Stop, not "runtime failed".
                if let Some(events) = &self.node_events {
                    let _ = events
                        .send_execution_failure(
                            crate::protocol::output::FANOUT_MEMBER_FAILED_UPSTREAM_CODE,
                        )
                        .await;
                }
                return Err(GraphError::NodeExecutionFailed {
                    node: self.source.id().to_owned(),
                    message: self.source.child_failure(&key, &failure.code),
                });
            }
        };
        let output_key = self.source.output_key();
        if let Some(update) = self.source.legacy_update(&entries) {
            return Ok(ParallelNodeOutcome::Completed(
                NodeOutput::new().with_update(output_key, update),
            ));
        }
        let update = plan::land(
            self.source.join(),
            self.output_reducer,
            self.source.join_kind(),
            context.state.get(output_key),
            entries,
        )
        .map_err(join_error)?;
        Ok(ParallelNodeOutcome::Completed(
            NodeOutput::new().with_update(output_key, update),
        ))
    }

    fn check_running(&self, context: &NodeContext) -> Result<(), GraphError> {
        if is_cancelled(context)
            || self
                .cancellation
                .as_deref()
                .is_some_and(FanoutCancellation::is_cancelled)
        {
            return Err(cancelled_error());
        }
        if self
            .deadline
            .is_some_and(|deadline| deadline <= tokio::time::Instant::now())
        {
            return Err(deadline_error());
        }
        Ok(())
    }
}

#[async_trait]
impl Node for DurableParallelNode {
    fn name(&self) -> &str {
        self.source.id()
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        match self.execute_outcome(context).await? {
            ParallelNodeOutcome::Completed(output) | ParallelNodeOutcome::Paused(output) => {
                Ok(output)
            }
        }
    }

    fn validate(&self) -> Result<(), GraphError> {
        self.source.validate()?;
        self.runtime.validate_source(&self.source)
    }
}

/// Runner control codes as typed node errors. `fault` is the adapter's own
/// error, which names the real cause (a fenced write, a corrupt receipt).
fn runner_error(error: FanoutRunError, fault: Option<GraphError>) -> GraphError {
    match error {
        FanoutRunError::LeaseLost => fault.filter(is_lease_lost).unwrap_or_else(lease_lost_error),
        FanoutRunError::Cancelled
        | FanoutRunError::CancelCleanupExceeded
        | FanoutRunError::CorruptChild
            if fault.is_some() =>
        {
            fault.unwrap_or_else(cancelled_error)
        }
        FanoutRunError::Cancelled => cancelled_error(),
        FanoutRunError::CancelCleanupExceeded => parallel_error(
            "graph.parallel.cancellation_cleanup_failed",
            "parallel cancellation cleanup exceeded its bound",
        ),
        FanoutRunError::DeadlineExceeded => deadline_error(),
        FanoutRunError::TooManyOpenInterrupts => parallel_error(
            "graph.parallel.pause_resource_exhausted",
            "the parallel pause card count exceeds its bound",
        ),
        FanoutRunError::InvalidConfiguration => parallel_error(
            "graph.parallel.invalid_configuration",
            "the parallel runner configuration is invalid",
        ),
        FanoutRunError::CorruptChild => parallel_error(
            "graph.parallel.corrupt_receipt",
            "a parallel child checkpoint contradicts its card",
        ),
        FanoutRunError::FrameUndelivered => parallel_error(
            "graph.parallel.frame_undelivered",
            "a parallel card or member frame could not be delivered",
        ),
        FanoutRunError::LedgerFault => parallel_error(
            "graph.parallel.ledger_fault",
            "the decision ledger returned more decisions than its bound",
        ),
        FanoutRunError::LedgerUnavailable => parallel_error(
            "graph.parallel.ledger_unavailable",
            "the decision ledger could not be read before the parallel node could park",
        ),
    }
}

fn join_error(error: plan::FanoutPlanError) -> GraphError {
    parallel_error(
        &error.code(),
        "the parallel joined result cannot land on its output key",
    )
}

fn cancelled_error() -> GraphError {
    parallel_error(
        "graph.parallel.cancelled",
        "the parallel execution was cancelled",
    )
}

fn deadline_error() -> GraphError {
    parallel_error(
        "graph.parallel.deadline_exceeded",
        "the parallel execution exceeded its deadline",
    )
}

fn lease_lost_error() -> GraphError {
    super::fanout_control::lease_lost_error()
}

fn stale_decision() -> GraphError {
    parallel_error(
        "graph.parallel.stale_decision",
        "the decision does not answer the child's current pause",
    )
}

fn invalid_pause() -> GraphError {
    parallel_error(
        "graph.parallel.invalid_pause",
        "the branch pause card identity is invalid",
    )
}

/// A typed child failure with a fixed safe message per code.
/// A failed branch's entry. A member whose Agent asked for a decision keeps
/// the readable text naming its node (FU-246); others the code's fixed text.
fn branch_failure_of(error: &GraphError) -> ChildFailure {
    let code = graph_error_code(error);
    if code == BRANCH_AGENT_PAUSE_CODE
        && let GraphError::NodeExecutionFailed { message, .. } = error
        && let Some(text) = unwrap_node_failures(message)
            .strip_prefix(BRANCH_AGENT_PAUSE_CODE)
            .and_then(|rest| rest.strip_prefix(": "))
    {
        let mut text = text.to_owned();
        if let Some(first) = text.get_mut(..1) {
            first.make_ascii_uppercase();
        }
        return ChildFailure::new(code, &format!("{text}."));
    }
    branch_failure(code)
}

fn branch_failure(code: &str) -> ChildFailure {
    ChildFailure::new(
        code,
        match code {
            BRANCH_BLOCKED_CODE => "The branch was blocked.",
            BRANCH_MAY_HAVE_STARTED_CODE => {
                "The branch was interrupted while it may have been changing data. \
                 It was not run again; check the target system."
            }
            BRANCH_CREDENTIAL_UNAVAILABLE_CODE => {
                "The sign-in for this branch could not be used: it expired or was \
                 revoked before the run continued. Sign in again and run it once more."
            }
            BRANCH_TOOL_UNAVAILABLE_CODE => {
                "The branch's pipeline uses a tool that changes data directly, which a \
                 parallel branch cannot run yet. It did not run."
            }
            crate::protocol::output::CODE_DEADLINE_INSUFFICIENT_UPSTREAM_CODE => {
                "The Code item could not start: too little time was left before the run's deadline."
            }
            super::node_recovery_runtime::CHILD_EFFECT_UNKNOWN_CODE => {
                super::fanout_code_child::CHILD_EFFECT_UNKNOWN_MESSAGE
            }
            _ => elitea_faults::Code::lookup(code)
                .map_or("The branch failed.", elitea_faults::Code::sentence),
        },
    )
}

fn terminal_outcome(
    terminal: ParallelBranchTerminal,
    checkpoint_id: String,
) -> Result<ParallelBranchOutcome, GraphError> {
    match terminal {
        ParallelBranchTerminal::Completed(outputs) => {
            validate_values(outputs.values())?;
            ensure_bounded_json(
                &Value::Object(outputs.clone()),
                MAX_BRANCH_RESULT_BYTES,
                "branch result",
            )?;
            Ok(ParallelBranchOutcome::Completed {
                outputs,
                checkpoint_id,
            })
        }
        ParallelBranchTerminal::Blocked => Ok(ParallelBranchOutcome::Failed {
            failure: branch_failure(BRANCH_BLOCKED_CODE),
            checkpoint_id: Some(checkpoint_id),
        }),
    }
}

fn is_cancelled(context: &NodeContext) -> bool {
    context
        .config
        .parent_context
        .as_ref()
        .is_some_and(|parent| parent.is_cancelled())
}

fn is_resume_key(key: &str) -> bool {
    matches!(
        key,
        "hitl_decisions"
            | "__elitea_hitl_resume_v1"
            | "__elitea_tool_resume_v1"
            | "__elitea_llm_tool_resume_v1"
            | "__elitea_static_text_resume_v1"
            | "__elitea_static_after_checkpoints_v1"
    )
}

fn business_state(state: &State) -> State {
    state
        .iter()
        .filter(|(key, _)| {
            !is_resume_key(key) && key.as_str() != "__elitea_pipeline_node_event_scope_v1"
        })
        .map(|(key, value)| (key.clone(), value.clone()))
        .collect()
}

fn validate_cards(cards: &[ParallelPauseCard]) -> Result<(), GraphError> {
    let mut unique = BTreeSet::new();
    if cards.is_empty() || cards.len() > MAX_PAUSE_CARDS {
        return Err(parallel_error(
            "graph.parallel.invalid_pause",
            "the branch pause card count is invalid",
        ));
    }
    for card in cards {
        if !valid_interrupt_id(&card.interrupt_id)
            || (!card.tool_call_id.is_empty() && !valid_card_identity(&card.tool_call_id))
            || !unique.insert((&card.interrupt_id, &card.tool_call_id))
        {
            return Err(invalid_pause());
        }
    }
    Ok(())
}

/// An interrupt id is printable ASCII, 1–512 bytes (contract §3.2): Web and
/// Main key cards by it. A tool call id only excludes control characters.
fn valid_interrupt_id(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 512
        && value.bytes().all(|byte| (0x20..=0x7e).contains(&byte))
        && !value.starts_with(' ')
}

fn valid_card_identity(value: &str) -> bool {
    !value.is_empty() && value.len() <= 512 && !value.chars().any(char::is_control)
}

pub(in crate::agents::graph) fn ensure_bounded_json(
    value: &Value,
    maximum: usize,
    kind: &'static str,
) -> Result<(), GraphError> {
    validate_values([value])?;
    let mut writer = CappedJsonWriter::new(maximum);
    if serde_json::to_writer(&mut writer, value).is_err() {
        return Err(parallel_error(
            "graph.parallel.resource_exhausted",
            match kind {
                "branch result" => "a parallel branch result exceeds its resource bound",
                _ => "the parallel joined result exceeds its resource bound",
            },
        ));
    }
    Ok(())
}

pub(in crate::agents::graph) fn validate_input_state(state: &State) -> Result<(), GraphError> {
    validate_state(state)?;
    let mut writer = CappedJsonWriter::new(MAX_BRANCH_INPUT_BYTES);
    serde_json::to_writer(&mut writer, state).map_err(|_| {
        parallel_error(
            "graph.parallel.input_resource_exhausted",
            "the parallel business snapshot exceeds its resource bound",
        )
    })
}

pub(super) fn projected_input_digest(input: &State) -> Result<[u8; 32], GraphError> {
    validate_state(input)?;
    let ordered = input
        .iter()
        .map(|(key, value)| (key.as_str(), value))
        .collect::<BTreeMap<_, _>>();
    let mut writer = CappedDigestWriter::new(MAX_BRANCH_INPUT_BYTES);
    if serde_json::to_writer(&mut writer, &ordered).is_err() {
        return Err(parallel_error(
            "graph.parallel.input_resource_exhausted",
            "a projected parallel branch input exceeds its resource bound",
        ));
    }
    Ok(writer.finish())
}

struct CappedDigestWriter {
    context: digest::Context,
    written: usize,
    maximum: usize,
}

impl CappedDigestWriter {
    fn new(maximum: usize) -> Self {
        let mut context = digest::Context::new(&digest::SHA256);
        context.update(BRANCH_INPUT_DIGEST_DOMAIN);
        Self {
            context,
            written: 0,
            maximum,
        }
    }

    fn finish(self) -> [u8; 32] {
        let mut value = [0_u8; 32];
        value.copy_from_slice(self.context.finish().as_ref());
        value
    }
}

impl Write for CappedDigestWriter {
    fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
        if bytes.len() > self.maximum.saturating_sub(self.written) {
            return Err(io::Error::other(
                "parallel branch input JSON exceeds its resource bound",
            ));
        }
        self.context.update(bytes);
        self.written += bytes.len();
        Ok(bytes.len())
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}

struct CappedJsonWriter {
    written: usize,
    maximum: usize,
}

impl CappedJsonWriter {
    const fn new(maximum: usize) -> Self {
        Self {
            written: 0,
            maximum,
        }
    }
}

impl Write for CappedJsonWriter {
    fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
        if bytes.len() > self.maximum.saturating_sub(self.written) {
            return Err(io::Error::other("parallel JSON exceeds its resource bound"));
        }
        self.written += bytes.len();
        Ok(bytes.len())
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}

pub(super) fn graph_error_code(error: &GraphError) -> &'static str {
    // A child refusal that names its own registered cause keeps it, also
    // when an inner node's failure wraps it.
    if let GraphError::NodeExecutionFailed { message, .. } = error {
        let inner = unwrap_node_failures(message);
        // W3-2b: a saved child's own node failure is its bare code (an
        // Agent member's inner node), a Code child's carries its sentence.
        let names = |code: &str| {
            inner
                .strip_prefix(code)
                .is_some_and(|rest| rest.is_empty() || rest.starts_with(": "))
        };
        if names(crate::agents::pipeline::scoped_runtime::CALL_MAY_HAVE_STARTED_CODE) {
            return BRANCH_MAY_HAVE_STARTED_CODE;
        }
        if names(BRANCH_AGENT_PAUSE_CODE) {
            return BRANCH_AGENT_PAUSE_CODE;
        }
        if names(super::direct_tool::EFFECT_WRITER_UNAVAILABLE_CODE) {
            return BRANCH_TOOL_UNAVAILABLE_CODE;
        }
        // N1 (W3-2): a Code child refused by its own per-attempt deadline
        // check after the activation was admitted names that refusal.
        if names(crate::protocol::output::CODE_DEADLINE_INSUFFICIENT_UPSTREAM_CODE) {
            return crate::protocol::output::CODE_DEADLINE_INSUFFICIENT_UPSTREAM_CODE;
        }
        // D1: a Code child that may have started and has no owner proof.
        if names(super::node_recovery_runtime::CHILD_EFFECT_UNKNOWN_CODE) {
            return super::node_recovery_runtime::CHILD_EFFECT_UNKNOWN_CODE;
        }
        // FU-343: a fan-out member's typed model gateway failure keeps its
        // registered code instead of collapsing into graph.node_execution_failed.
        if let Some(code) = super::agent::model_gateway_code_in_message(inner) {
            return code;
        }
        // Preserve typed pipeline/graph codes emitted by DB, HTTP, DirectTool,
        // Application, and node-recovery nodes across fan-out branches.
        if let Some(code) = super::agent::typed_graph_code_in_message(inner) {
            return code;
        }
    }
    if let GraphError::Other(message) = error
        && let Some(code_part) = message.strip_prefix("pipeline.node_recovery.failed: ")
        && let Some(code) = super::agent::typed_graph_code_in_message(code_part.trim())
    {
        return code;
    }
    match error {
        GraphError::InvalidGraph(_) => "graph.invalid",
        GraphError::NodeNotFound(_) => "graph.node_not_found",
        GraphError::EdgeTargetNotFound(_) => "graph.edge_target_not_found",
        GraphError::NoEntryPoint => "graph.no_entry_point",
        GraphError::RecursionLimitExceeded(_) => "graph.recursion_limit",
        GraphError::Interrupted(_) => "graph.interrupted",
        GraphError::NodeExecutionFailed { .. } => "graph.node_execution_failed",
        GraphError::NodeTimedOut { .. } => "graph.node_timed_out",
        GraphError::FanInTimedOut { .. } => "graph.fan_in_timed_out",
        GraphError::SerializationError(_) => "graph.serialization",
        GraphError::CheckpointError(_) => "graph.checkpoint",
        GraphError::UndeclaredChannel { .. } => "graph.undeclared_channel",
        GraphError::SubgraphChannelMismatch { .. } => "graph.subgraph_channel_mismatch",
        GraphError::UnknownRouteTarget(_) => "graph.unknown_route_target",
        GraphError::IoError(_) => "graph.io",
        GraphError::JsonError(_) => "graph.json",
        GraphError::Other(_) => "graph.other",
    }
}

/// The innermost message of nested `Node '<id>' execution failed: ` wrappers.
/// A fixed Parallel resource-bound refusal, through any node-failure wrapping
/// (PM-3): the run's terminal keeps it as a typed resource limit.
pub(crate) fn is_parallel_resource_exhausted(message: &str) -> bool {
    let inner = unwrap_node_failures(message);
    [
        "graph.parallel.resource_exhausted: ",
        "graph.parallel.input_resource_exhausted: ",
    ]
    .iter()
    .any(|code| inner.starts_with(code))
}

pub(super) fn unwrap_node_failures(mut message: &str) -> &str {
    while let Some(rest) = message.strip_prefix("Node '")
        && let Some((node, inner)) = rest.split_once("' execution failed: ")
        && !node.contains('\'')
    {
        message = inner;
    }
    message
}

/// The one operator line of a failed fan-out child (B2, R7).
pub(super) fn write_child_failure_line(
    execution_id: &str,
    node_id: &str,
    item: &str,
    child_thread: &str,
    failure: &ChildFailure,
    error: &GraphError,
) {
    let cause =
        serde_json::to_string(&safe_graph_cause(error)).unwrap_or_else(|_| String::from("[]"));
    elitea_faults::fault!(
        tracing::Level::WARN,
        code = elitea_faults::codes::GRAPH_FANOUT_CHILD_FAILED,
        event = "fanout_child_failed",
        member_code = failure.code.as_str(),
        member_sentence = failure.message_safe.as_str(),
        cause = cause.as_str(),
        execution_id = execution_id,
        support_ref = execution_id,
        node_id = node_id,
        item = item,
        item_ref = elitea_agent_runtime::graph::fanout::plan::support_ref_for(child_thread)
    );
}

/// A child failure's cause chain, safe by construction: the error's kind,
/// each node id it passed through (pipeline identifiers, never values), and
/// the innermost message's leading code only when the FU-299 registry knows
/// it. Free text is never copied. Bounded like a FU-299 chain.
pub(super) fn safe_graph_cause(error: &GraphError) -> Vec<String> {
    let mut chain = vec![graph_error_code(error).to_owned()];
    let mut message = match error {
        GraphError::NodeExecutionFailed { node, message } => {
            chain.push(format!("node {node}"));
            message.as_str()
        }
        GraphError::CheckpointError(message) | GraphError::Other(message) => message.as_str(),
        _ => "",
    };
    while let Some(rest) = message.strip_prefix("Node '")
        && let Some((node, inner)) = rest.split_once("' execution failed: ")
        && !node.contains('\'')
        && chain.len() < elitea_faults::MAX_CAUSES - 1
    {
        let element = format!("node {node}");
        if chain.last() != Some(&element) {
            chain.push(element);
        }
        message = inner;
    }
    let message = message
        .strip_prefix("Checkpoint error: ")
        .unwrap_or(message);
    if let Some(code) = leading_dotted_code(message)
        && chain.first().map(String::as_str) != Some(code)
    {
        chain.push(code.to_owned());
    }
    chain.truncate(elitea_faults::MAX_CAUSES);
    for element in &mut chain {
        if element.len() > 128 {
            let mut end = 128;
            while !element.is_char_boundary(end) {
                end -= 1;
            }
            element.truncate(end);
        }
    }
    chain
}

/// The FU-299 registered code at the start of `message`, ended by `:` or the
/// end of the text (R7). A dotted prefix the registry does not know (a host
/// name such as `api.openai.com:`, a path) is never copied.
fn leading_dotted_code(message: &str) -> Option<&'static str> {
    let end = message.find(':').unwrap_or(message.len());
    elitea_faults::Code::lookup(&message[..end]).map(elitea_faults::Code::as_str)
}

fn valid_failure_code(code: &str) -> bool {
    matches!(
        code,
        "graph.invalid"
            | "graph.node_not_found"
            | "graph.edge_target_not_found"
            | "graph.no_entry_point"
            | "graph.recursion_limit"
            | "graph.interrupted"
            | "graph.node_execution_failed"
            | "graph.node_timed_out"
            | "graph.fan_in_timed_out"
            | "graph.serialization"
            | "graph.checkpoint"
            | "graph.undeclared_channel"
            | "graph.subgraph_channel_mismatch"
            | "graph.unknown_route_target"
            | "graph.io"
            | "graph.json"
            | "graph.other"
            | BRANCH_MAY_HAVE_STARTED_CODE
            | BRANCH_CREDENTIAL_UNAVAILABLE_CODE
            | BRANCH_AGENT_PAUSE_CODE
            | BRANCH_TOOL_UNAVAILABLE_CODE
            | crate::protocol::output::CODE_DEADLINE_INSUFFICIENT_UPSTREAM_CODE
            | super::node_recovery_runtime::CHILD_EFFECT_UNKNOWN_CODE
            | "pipeline.input_invalid"
            | "pipeline.input_limit"
            | "pipeline.result_invalid"
            | "pipeline.result_limit"
            | "pipeline.tool_failed"
            | "pipeline.tool_unavailable"
            | "pipeline.node_recovery.cancelled"
            | "pipeline.node_recovery.failed"
    ) || elitea_faults::Code::lookup(code).is_some()
        || super::agent::typed_graph_code_in_message(code) == Some(code)
}

/// The activation refusal of W3-2 D3: the registered code and sentence.
pub(super) fn fanout_deadline_refusal() -> GraphError {
    parallel_error(
        crate::protocol::output::FANOUT_DEADLINE_INSUFFICIENT_UPSTREAM_CODE,
        crate::protocol::output::FANOUT_DEADLINE_INSUFFICIENT_MESSAGE,
    )
}

fn is_fanout_deadline_refusal(error: &GraphError) -> bool {
    matches!(error, GraphError::NodeExecutionFailed { message, .. }
        if message.strip_prefix(crate::protocol::output::FANOUT_DEADLINE_INSUFFICIENT_UPSTREAM_CODE)
            .is_some_and(|rest| rest.starts_with(": ")))
}

pub(super) fn parallel_error(code: &str, message: &str) -> GraphError {
    GraphError::NodeExecutionFailed {
        node: "parallel".to_owned(),
        message: format!("{code}: {message}"),
    }
}

#[cfg(test)]
mod error_code_tests {
    use super::*;

    #[test]
    fn a_wrapped_may_have_started_refusal_keeps_its_code() {
        let inner = format!(
            "{}: it is not repeated",
            crate::agents::pipeline::scoped_runtime::CALL_MAY_HAVE_STARTED_CODE
        );
        for message in [
            inner.clone(),
            format!("Node 'application_scope' execution failed: {inner}"),
            format!("Node 'a' execution failed: Node 'b' execution failed: {inner}"),
        ] {
            let error = GraphError::NodeExecutionFailed {
                node: "second_call".to_owned(),
                message,
            };
            assert_eq!(graph_error_code(&error), BRANCH_MAY_HAVE_STARTED_CODE);
        }
        let other = GraphError::NodeExecutionFailed {
            node: "second_call".to_owned(),
            message: format!("provider said {inner}"),
        };
        assert_eq!(graph_error_code(&other), "graph.node_execution_failed");
    }

    struct NoopBranchRuntime;

    #[async_trait]
    impl ParallelBranchRuntime for NoopBranchRuntime {
        fn validate(&self, _: &ParallelNodeDefinition) -> Result<(), GraphError> {
            Ok(())
        }
        async fn prepare(
            &self,
            _: &mut ParallelActivation,
            _: &ParallelNodeDefinition,
            _: &NodeContext,
        ) -> Result<Vec<PreparedParallelBranch>, GraphError> {
            Ok(Vec::new())
        }
        async fn invoke(
            &self,
            _: &ParallelActivation,
            _: PreparedParallelBranch,
            _: &NodeContext,
        ) -> ParallelBranchOutcome {
            ParallelBranchOutcome::Cancelled
        }
        fn pause_cards(
            &self,
            _: &ParallelBranchDefinition,
            _: &ParallelBranchPause,
        ) -> Result<Vec<ParallelPauseCard>, GraphError> {
            Ok(Vec::new())
        }
        fn project_result(
            &self,
            _: &ParallelBranchDefinition,
            _: &State,
        ) -> Result<ParallelBranchTerminal, GraphError> {
            unreachable!("not used for failed receipt restoration")
        }
        async fn resume_input(
            &self,
            _: &ParallelBranchDefinition,
            _: &ParallelBranchPause,
            _: &[ParallelDecision],
        ) -> Result<State, GraphError> {
            unreachable!("not used for failed receipt restoration")
        }
    }

    #[tokio::test]
    async fn valid_failure_code_accepts_typed_graph_codes_only_and_restores_failed_receipt() {
        for code in [
            "pipeline.code_failed",
            "pipeline.code_cancelled",
            "pipeline.code_authorization_failed",
            "pipeline.code_preparation_failed",
            "pipeline.node_errors.exhausted",
            "pipeline.node_settings.invalid",
            "graph.fanout.member_failed",
            "graph.fanout.deadline_insufficient",
            "agent.recovery_refused",
        ] {
            assert!(
                valid_failure_code(code),
                "typed graph code {code} should be accepted by valid_failure_code"
            );
        }

        assert!(!valid_failure_code("hit the recursion limit while running"));
        assert!(!valid_failure_code("pipeline.code_failed: extra prose"));

        let store: Arc<dyn Checkpointer> = Arc::new(adk_rust::graph::MemoryCheckpointer::new());
        let child_thread = "branch-child-code-failed";
        let mut saved = Checkpoint::new(
            child_thread,
            State::default(),
            1,
            vec!["code_node".to_owned()],
        );
        let expected_checkpoint_id = saved.checkpoint_id.clone();
        saved.metadata.insert(
            "elitea.graph.parallel.branch-receipt.v1".to_owned(),
            serde_json::to_value(BranchReceipt::Failed {
                code: "pipeline.code_failed".to_owned(),
            })
            .expect("serialize failed receipt"),
        );
        saved.metadata.insert(
            "elitea.graph.parallel.branch-receipt-checkpoint.v1".to_owned(),
            Value::String(expected_checkpoint_id.clone()),
        );
        let branch = ParallelBranchDefinition::map_item(0, "code_node");

        let outcome = restored_outcome(
            &NoopBranchRuntime,
            &branch,
            child_thread,
            &store,
            saved,
            false,
        )
        .expect("pipeline.code_failed receipt should restore cleanly");

        match outcome {
            Some(ParallelBranchOutcome::Failed {
                failure,
                checkpoint_id,
            }) => {
                assert_eq!(failure.code, "pipeline.code_failed");
                assert_eq!(
                    checkpoint_id.as_deref(),
                    Some(expected_checkpoint_id.as_str())
                );
            }
            Some(_) => panic!("expected Failed outcome"),
            None => panic!("expected Failed outcome, got None"),
        }
    }
}
