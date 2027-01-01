//! Fixed declared branches. Dynamic item Map and Reduce have separate contracts.

use async_trait::async_trait;

use super::{
    AdmittedNodeSettings, FanoutChildRefusal, PipelineConfigurationError, PipelineDbActionBinding,
    PipelineDefinition, PipelineGraphBuilder, PipelineHttpActionBinding, PipelineNodeDefinition,
    PipelineNodeRuntimes, StateReducer, state_value_matches,
};
use crate::agents::graph::application::{
    APPLICATION_MESSAGES_STATE_KEY, APPLICATION_RESULT_STATE_KEY, APPLICATION_TASK_STATE_KEY,
    ApplicationNode, ApplicationNodeDefinition, PipelineApplicationResolver,
};
use crate::agents::graph::code::{CodeLanguage, CodeNodeDefinition};
use crate::agents::graph::code_runtime::{CodeNode, CodeSandboxRuntime, FanoutCodeAdmission};
use crate::agents::graph::db_action::DbActionNodeDefinition;
use crate::agents::graph::db_action_runtime::DbActionAttempt;
use crate::agents::graph::direct_tool::{
    DIRECT_TOOL_RESUME_STATE_KEY, DirectToolNode, DirectToolNodeDefinition, DirectToolNodeKind,
    PipelineDirectToolResolver,
};
use crate::agents::graph::fanout_control::FanoutCancellation;
use crate::agents::graph::fanout_source::{FanoutSource, MapSource};
use crate::agents::graph::floor_gate::{FloorGateNode, FloorQuestion, FloorSubject};
use crate::agents::graph::hitl::HITL_RESUME_STATE_KEY;
use crate::agents::graph::http_action::HttpActionNodeDefinition;
use crate::agents::graph::http_action_runtime::HttpActionAttempt;
use crate::agents::graph::llm::{
    LLM_TOOL_RESUME_STATE_KEY, LlmNode, LlmNodeDefinition, PARALLEL_LLM_INPUTS_STATE_KEY,
    PipelineLlmAgentFactory,
};
use crate::agents::graph::map_yaml::MapNodeDefinition;
use crate::agents::graph::node_events::{
    PIPELINE_NODE_EVENT_SCOPE_STATE_KEY, PipelineNodeEventSender,
};
use crate::agents::graph::node_settings_runtime::SettingsNode;
use crate::agents::graph::parallel::{
    AdkParallelBranchRuntime, DurableParallelNode, ParallelBranchExecution,
    ParallelBranchGraphFactory, ParallelBranchPause, ParallelBranchTerminal,
    ParallelCheckpointAuthority, ParallelDecision, ParallelOccurrenceCheckpointer,
    ParallelPauseCard,
};
use crate::agents::graph::state_modifier::{StateModifierNode, StateModifierNodeDefinition};
use crate::agents::graph::yaml::ParallelNodeDefinition;
use crate::agents::pipeline::saved_child_scope_provider::{
    RegisteredSavedChildScopeProvider, SavedChildPurpose, SavedChildRootIdentity,
    SavedChildScopeProvider, SavedChildScopeRegistrar,
};
use crate::toolkits::ToolAdmissionPolicy;
use adk_rust::graph::{
    Channel, Checkpoint, Checkpointer, CompiledGraph, END, GraphError, Node, NodeContext,
    NodeOutput, START, State, StateGraph, StateSchema,
};
use elitea_agent_runtime::graph::fanout::decision_hub::DecisionHub;
use elitea_agent_runtime::graph::fanout::run_budget::{CodeFanoutDemandGuard, RunFanoutBudget};
use elitea_agent_runtime::graph::fanout::runner::DecisionSource;
use elitea_agent_runtime::graph::node_settings::{
    EXECUTED_ONCE_KEY, NODE_ERRORS_KEY, bind_digest, settings_digest,
};
use ring::digest;
use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;

/// The run's root session, read when a saved Agent member's own pause is
/// decided (FU-246): its forwarded confirmation and history are the proof the
/// Agent's nested decision registry resumes from.
#[async_trait::async_trait]
pub(crate) trait RootSessionSource: Send + Sync {
    async fn root_session(&self) -> Result<Box<dyn adk_rust::session::Session>, GraphError>;
}

pub(crate) struct ParallelCompilerBinding {
    authority: Arc<dyn ParallelCheckpointAuthority>,
    occurrence: Arc<ParallelOccurrenceCheckpointer>,
    deadline: tokio::time::Instant,
    /// One latch per run, fired by the run's durable Stop.
    cancellation: Arc<FanoutCancellation>,
    /// Central per-run decision router wrapping the claim's fenced ledger
    /// (none: nothing is ever decided).
    decision_hub: Option<Arc<DecisionHub>>,
    /// Run-wide shared budget across all checkpointer families and runners.
    run_budget: Arc<RunFanoutBudget>,
    /// Enclosing fan-out depth (0 at run root).
    fanout_depth: usize,
    /// Total composition depth observed at this binding:
    /// `enclosing_composition_depth + local_scope_depth`.
    composition_depth: usize,
    /// Composition depth inherited from enclosing hops before the current
    /// graph root or `/pt1:` rebase.
    enclosing_composition_depth: usize,
    /// Fan-out-owned Agent node segments already accounted for in `fanout_depth`
    /// so `scope_depth(&application_scope_path)` does not double-count them.
    owned_scope_segments: usize,
    /// The run's root session (none: a saved Agent member's pause cannot be resumed).
    root_session: Option<Arc<dyn RootSessionSource>>,
}

tokio::task_local! {
    /// Active fan-out member's compiler binding so `ScopedAgent` forwards it
    /// to durable `/pt1:` tool pipelines on the same branch.
    static MEMBER_PARALLEL_BINDING: Arc<ParallelCompilerBinding>;
}

pub(crate) fn current_member_parallel_binding() -> Option<Arc<ParallelCompilerBinding>> {
    MEMBER_PARALLEL_BINDING.try_with(Clone::clone).ok()
}

fn scope_depth(path: &str) -> usize {
    path.split('/')
        .filter(|segment| !segment.is_empty())
        .count()
}

impl ParallelCompilerBinding {
    pub(crate) fn new(
        authority: Arc<dyn ParallelCheckpointAuthority>,
        deadline: tokio::time::Instant,
        decisions: Arc<dyn DecisionSource>,
    ) -> Arc<Self> {
        let run_budget = authority
            .run_fanout_budget()
            .unwrap_or_else(|| Arc::new(RunFanoutBudget::new()));
        Arc::new(Self::bound(
            authority,
            deadline,
            Arc::default(),
            Some(Arc::new(DecisionHub::new(decisions))),
            run_budget,
            0,
            0,
        ))
    }

    fn bound(
        authority: Arc<dyn ParallelCheckpointAuthority>,
        deadline: tokio::time::Instant,
        cancellation: Arc<FanoutCancellation>,
        decision_hub: Option<Arc<DecisionHub>>,
        run_budget: Arc<RunFanoutBudget>,
        fanout_depth: usize,
        composition_depth: usize,
    ) -> Self {
        Self {
            occurrence: Arc::new(ParallelOccurrenceCheckpointer::new(authority.clone())),
            authority,
            deadline,
            cancellation,
            decision_hub,
            run_budget,
            fanout_depth,
            composition_depth,
            enclosing_composition_depth: composition_depth,
            owned_scope_segments: 0,
            root_session: None,
        }
    }

    /// The run's root session, for resuming a saved Agent member's own pause.
    pub(crate) fn with_root_session(
        mut self: Arc<Self>,
        source: Arc<dyn RootSessionSource>,
    ) -> Arc<Self> {
        if let Some(binding) = Arc::get_mut(&mut self) {
            binding.root_session = Some(source);
        }
        self
    }

    /// The same run binding over a saved child pipeline's authority (FU-249):
    /// the child's Parallel shares the run's deadline, Stop, central
    /// `DecisionHub`, `RunFanoutBudget`, depth coordinates, and root session,
    /// and appends through the child's own checkpoint chain.
    pub(crate) fn rebased(&self, authority: Arc<dyn ParallelCheckpointAuthority>) -> Arc<Self> {
        Arc::new(Self {
            root_session: self.root_session.clone(),
            enclosing_composition_depth: self.enclosing_composition_depth,
            owned_scope_segments: self.owned_scope_segments,
            ..Self::bound(
                authority,
                self.deadline,
                Arc::clone(&self.cancellation),
                self.decision_hub.clone(),
                Arc::clone(&self.run_budget),
                self.fanout_depth,
                self.composition_depth,
            )
        })
    }

    /// Binding passed to a fan-out child branch: advances `fanout_depth` and
    /// records one owned Agent segment so `application_scope_path` does not
    /// double-count it against `composition_depth`.
    pub(crate) fn for_fanout_child(&self, fanout_depth: usize) -> Arc<Self> {
        Arc::new(Self {
            root_session: self.root_session.clone(),
            enclosing_composition_depth: self.enclosing_composition_depth,
            owned_scope_segments: self.owned_scope_segments.saturating_add(1),
            ..Self::bound(
                Arc::clone(&self.authority),
                self.deadline,
                Arc::clone(&self.cancellation),
                self.decision_hub.clone(),
                Arc::clone(&self.run_budget),
                fanout_depth,
                self.composition_depth,
            )
        })
    }

    /// Rebase this binding onto a durable `/pt1:` tool pipeline family. Since
    /// `/pt1:` restarts `application_scope_path` at `""`, advance
    /// `enclosing_composition_depth` by the current composition depth plus one
    /// hop and reset `owned_scope_segments` to `0`.
    pub(crate) fn for_tool_pipeline(
        &self,
        authority: Arc<dyn ParallelCheckpointAuthority>,
    ) -> Arc<Self> {
        let local_depth = self
            .composition_depth
            .saturating_sub(self.enclosing_composition_depth);
        let next_enclosing = self
            .enclosing_composition_depth
            .saturating_add(local_depth)
            .saturating_add(1);
        Arc::new(Self {
            root_session: self.root_session.clone(),
            enclosing_composition_depth: next_enclosing,
            owned_scope_segments: 0,
            ..Self::bound(
                authority,
                self.deadline,
                Arc::clone(&self.cancellation),
                self.decision_hub.clone(),
                Arc::clone(&self.run_budget),
                self.fanout_depth,
                next_enclosing,
            )
        })
    }

    /// Rebase this binding onto a durable tool pipeline at an explicit
    /// `enclosing_composition_depth` (e.g. `1` for `/pt1:` or `/orch-v1:`,
    /// `2` for `/orch-v1:.../pt1:`).
    pub(crate) fn for_tool_pipeline_at_depth(
        &self,
        authority: Arc<dyn ParallelCheckpointAuthority>,
        enclosing_composition_depth: usize,
    ) -> Arc<Self> {
        let next_enclosing = enclosing_composition_depth.max(self.enclosing_composition_depth);
        Arc::new(Self {
            root_session: self.root_session.clone(),
            enclosing_composition_depth: next_enclosing,
            owned_scope_segments: 0,
            ..Self::bound(
                authority,
                self.deadline,
                Arc::clone(&self.cancellation),
                self.decision_hub.clone(),
                Arc::clone(&self.run_budget),
                self.fanout_depth,
                next_enclosing,
            )
        })
    }

    /// The run's fan-out latch; the run's durable Stop fires it.
    pub(crate) fn cancellation(&self) -> Arc<FanoutCancellation> {
        Arc::clone(&self.cancellation)
    }

    /// Reserve a restore guard for a persisted nested fan-out occurrence
    /// thread on the run's shared `DecisionHub` before starting a wake Runner.
    pub(crate) fn reserve_nested_restore(
        &self,
        owner_thread: String,
    ) -> Result<
        Option<elitea_agent_runtime::graph::fanout::decision_hub::NestedRestoreGuard>,
        elitea_agent_runtime::graph::fanout::decision_hub::RunnerLimitExceeded,
    > {
        let Some(hub) = self.decision_hub.as_ref() else {
            return Ok(None);
        };
        hub.reserve_nested_restore(owner_thread).map(Some)
    }

    pub(crate) fn parent_checkpointer(&self) -> Arc<dyn Checkpointer> {
        self.authority.clone()
    }

    #[cfg(test)]
    pub(crate) fn check_composition_depth_for_test(
        &self,
    ) -> Result<(), elitea_agent_runtime::graph::fanout::run_budget::RunBudgetError> {
        self.run_budget
            .check_depth(self.fanout_depth, self.composition_depth)
    }

    #[cfg(test)]
    pub(crate) fn for_tests(
        authority: Arc<dyn ParallelCheckpointAuthority>,
        deadline: tokio::time::Instant,
        decisions: Option<Arc<dyn DecisionSource>>,
    ) -> Arc<Self> {
        let run_budget = authority
            .run_fanout_budget()
            .unwrap_or_else(|| Arc::new(RunFanoutBudget::new()));
        Arc::new(Self::bound(
            authority,
            deadline,
            Arc::default(),
            decisions.map(|source| Arc::new(DecisionHub::new(source))),
            run_budget,
            0,
            0,
        ))
    }
}

/// What an Agent node needs to run a saved child pipeline that holds a fixed
/// Parallel (FU-249): the run's binding, and the authority view of the
/// checkpointer the node is given.
pub(crate) struct ChildFanout {
    pub(crate) binding: Arc<ParallelCompilerBinding>,
    pub(crate) parent: Arc<dyn ParallelCheckpointAuthority>,
}

impl PipelineNodeRuntimes {
    /// The child fan-out of Agent node `node`, when the saved pipeline it runs
    /// (or one beneath it) holds a Parallel and the run bound one. The parent
    /// authority mirrors this graph's own checkpointer: its bound Parallel
    /// authority, else the run's authority behind this scope's receipts.
    pub(crate) fn child_fanout(
        &self,
        node: &str,
    ) -> Result<Option<ChildFanout>, PipelineConfigurationError> {
        let (Some(binding), Some(definitions)) =
            (self.parallel.as_ref(), self.composition_definitions())
        else {
            return Ok(None);
        };
        // The composition definitions are keyed relative to the pipeline these
        // runtimes compile (a saved child's own nodes at its root), not by the
        // absolute scope path (PM-2: a Parallel two Agent-node levels down).
        let descendants = format!("{node}/");
        if !definitions.iter().any(|(key, definition)| {
            (key == node || key.starts_with(&descendants)) && definition.has_fanout_nodes()
        }) {
            return Ok(None);
        }
        let parent = if self.parallel_authority_bound {
            Arc::clone(&binding.authority)
        } else {
            match self.application_scopes() {
                Some(scopes) => scopes
                    .wrap_parallel_authority(
                        &self.application_scope_path,
                        Arc::clone(&binding.authority),
                    )
                    .map_err(|_| {
                        PipelineConfigurationError::Invalid(
                            "the fixed Parallel scope is not admitted",
                        )
                    })?,
                None => Arc::clone(&binding.authority),
            }
        };
        Ok(Some(ChildFanout {
            binding: Arc::clone(binding),
            parent,
        }))
    }

    pub(crate) fn with_parallel_events(
        mut self,
        events: PipelineNodeEventSender,
    ) -> Result<Self, crate::agents::graph::application::ApplicationExecutionError> {
        if let Some(resolver) = self.application.as_ref() {
            self.application = Some(resolver.for_parallel_events(events.clone())?);
        }
        // An LLM node emits through its factory's sender: a member's saved
        // pipeline routes it through the branch's proved scope too.
        if let Some(factory) = self.llm.take() {
            self.llm = Some(Arc::new(ParallelLlmEvents {
                inner: factory,
                events: events.clone(),
            }));
        }
        self.events = Some(events);
        Ok(self)
    }

    pub(crate) fn with_parallel(mut self, binding: Arc<ParallelCompilerBinding>) -> Self {
        self.parallel = Some(binding);
        self
    }
}

/// An LLM factory whose node events go through a Parallel branch's sender.
struct ParallelLlmEvents {
    inner: Arc<dyn crate::agents::graph::llm::PipelineLlmAgentFactory>,
    events: PipelineNodeEventSender,
}

impl crate::agents::graph::llm::PipelineLlmAgentFactory for ParallelLlmEvents {
    fn build(
        &self,
        definition: &crate::agents::graph::llm::LlmNodeDefinition,
        input: &crate::agents::graph::llm::LlmExecutionInput,
        output_schema: Option<serde_json::Value>,
        replay: Option<&crate::agents::graph::llm::PipelineLlmReplayEnvelope>,
        scope: &crate::agents::graph::llm::PipelineModelScope,
    ) -> Result<
        crate::agents::graph::llm::PipelineLlmAgentBinding,
        crate::agents::graph::llm::LlmExecutionError,
    > {
        self.inner
            .build(definition, input, output_schema, replay, scope)
    }

    fn event_sender(&self) -> Option<PipelineNodeEventSender> {
        self.inner.event_sender().map(|_| self.events.clone())
    }

    fn for_fanout_branch(
        &self,
    ) -> Option<Arc<dyn crate::agents::graph::llm::PipelineLlmAgentFactory>> {
        self.inner.for_fanout_branch()
    }
}

/// An inline LLM Parallel branch's factory: its node events go through the
/// branch's member-scoped sender (PM-5).
struct InlineBranchEvents {
    inner: Arc<dyn crate::agents::graph::llm::PipelineLlmAgentFactory>,
    events: PipelineNodeEventSender,
}

impl crate::agents::graph::llm::PipelineLlmAgentFactory for InlineBranchEvents {
    fn build(
        &self,
        definition: &crate::agents::graph::llm::LlmNodeDefinition,
        input: &crate::agents::graph::llm::LlmExecutionInput,
        output_schema: Option<serde_json::Value>,
        replay: Option<&crate::agents::graph::llm::PipelineLlmReplayEnvelope>,
        scope: &crate::agents::graph::llm::PipelineModelScope,
    ) -> Result<
        crate::agents::graph::llm::PipelineLlmAgentBinding,
        crate::agents::graph::llm::LlmExecutionError,
    > {
        self.inner
            .build(definition, input, output_schema, replay, scope)
    }

    fn event_sender(&self) -> Option<PipelineNodeEventSender> {
        Some(self.events.clone())
    }

    fn for_fanout_branch(
        &self,
    ) -> Option<Arc<dyn crate::agents::graph::llm::PipelineLlmAgentFactory>> {
        None
    }
}

impl PipelineDefinition {
    pub(crate) fn has_parallel_nodes(&self) -> bool {
        self.nodes
            .iter()
            .any(|node| matches!(node, PipelineNodeDefinition::Parallel(_)))
    }

    /// Whether this pipeline holds a fan-out node (a Parallel or a Map): both
    /// bind the run's fan-out authority (T-2A3).
    pub(crate) fn has_fanout_nodes(&self) -> bool {
        self.has_parallel_nodes() || self.has_map_nodes()
    }

    /// The first fan-out node (a Parallel or a Map), by declaration order.
    pub(crate) fn first_fanout_node(&self) -> Option<&str> {
        self.nodes.iter().find_map(|node| match node {
            PipelineNodeDefinition::Parallel(_) | PipelineNodeDefinition::Map(_) => Some(node.id()),
            _ => None,
        })
    }

    pub(super) fn bind_parallel_authority(
        &self,
        checkpointer: Arc<dyn Checkpointer>,
        runtimes: &PipelineNodeRuntimes,
    ) -> Result<(Arc<dyn Checkpointer>, PipelineNodeRuntimes), PipelineConfigurationError> {
        let mut runtimes = runtimes.clone();
        // A Map runs on the same fan-out adapter and binds the same authority.
        if !self.has_fanout_nodes() {
            return Ok((checkpointer, runtimes));
        }
        let binding = runtimes
            .parallel
            .as_ref()
            .ok_or(PipelineConfigurationError::Unsupported(
                if self.has_parallel_nodes() {
                    "the fixed Parallel atomic checkpoint authority is not bound"
                } else {
                    "the Map fan-out checkpoint authority is not bound"
                },
            ))?;
        if !Arc::ptr_eq(&checkpointer, &binding.parent_checkpointer()) {
            return Err(PipelineConfigurationError::Invalid(
                "fixed Parallel parent and child authority do not share the admitted checkpointer",
            ));
        }
        let authority = match runtimes.application_scopes() {
            Some(scopes) => scopes
                .wrap_parallel_authority(
                    &runtimes.application_scope_path,
                    Arc::clone(&binding.authority),
                )
                .map_err(|_| {
                    PipelineConfigurationError::Invalid("the fixed Parallel scope is not admitted")
                })?,
            None => Arc::clone(&binding.authority),
        };
        let local_depth = scope_depth(&runtimes.application_scope_path)
            .saturating_sub(binding.owned_scope_segments);
        let composition_depth = binding
            .enclosing_composition_depth
            .saturating_add(local_depth);
        let bound = Arc::new(ParallelCompilerBinding {
            root_session: binding.root_session.clone(),
            enclosing_composition_depth: binding.enclosing_composition_depth,
            owned_scope_segments: binding.owned_scope_segments,
            ..ParallelCompilerBinding::bound(
                authority,
                binding.deadline,
                Arc::clone(&binding.cancellation),
                binding.decision_hub.clone(),
                Arc::clone(&binding.run_budget),
                binding.fanout_depth,
                composition_depth,
            )
        });
        let parent: Arc<dyn Checkpointer> = bound.occurrence.clone();
        runtimes.parallel = Some(bound);
        runtimes.parallel_authority_bound = true;
        Ok((parent, runtimes))
    }

    fn owned_parallel_branches(
        &self,
        definition: &ParallelNodeDefinition,
    ) -> Result<BTreeMap<String, OwnedBranch>, PipelineConfigurationError> {
        definition
            .branches()
            .iter()
            .map(|branch| {
                self.nodes
                    .iter()
                    .find_map(|node| match node {
                        PipelineNodeDefinition::Application(node) if node.id() == branch.node() => {
                            Some((branch.id().to_owned(), OwnedBranch::Agent(node.clone())))
                        }
                        PipelineNodeDefinition::Llm(node) if node.id() == branch.node() => {
                            Some((branch.id().to_owned(), OwnedBranch::Llm(node.clone())))
                        }
                        PipelineNodeDefinition::Code(node) if node.id() == branch.node() => Some((
                            branch.id().to_owned(),
                            OwnedBranch::Code(Box::new(self.code_child(node, None))),
                        )),
                        PipelineNodeDefinition::Http(node) if node.id() == branch.node() => Some((
                            branch.id().to_owned(),
                            OwnedBranch::Http(Box::new(self.http_child(node, None))),
                        )),
                        PipelineNodeDefinition::Db(node) if node.id() == branch.node() => Some((
                            branch.id().to_owned(),
                            OwnedBranch::Db(Box::new(self.db_child(node, None))),
                        )),
                        PipelineNodeDefinition::DirectTool(node)
                            if node.id() == branch.node()
                                && node.selection().kind() == DirectToolNodeKind::Toolkit =>
                        {
                            Some((
                                branch.id().to_owned(),
                                OwnedBranch::Toolkit(Box::new(self.toolkit_child(node))),
                            ))
                        }
                        _ => None,
                    })
                    .ok_or(PipelineConfigurationError::Invalid(
                        "the fixed Parallel owned node is missing",
                    ))
            })
            .collect()
    }

    pub(super) fn bind_parallel_node(
        &self,
        mut builder: PipelineGraphBuilder,
        definition: &ParallelNodeDefinition,
        runtimes: &PipelineNodeRuntimes,
        _: &Arc<dyn Checkpointer>,
    ) -> Result<PipelineGraphBuilder, PipelineConfigurationError> {
        let binding = runtimes
            .parallel
            .as_ref()
            .filter(|_| runtimes.parallel_authority_bound)
            .ok_or(PipelineConfigurationError::Unsupported(
                "the fixed Parallel authority was not composed",
            ))?;
        let owned = self.owned_parallel_branches(definition)?;
        reject_nested_parallel(&owned, runtimes)?;
        if runtimes.application.is_none()
            && owned
                .values()
                .any(|branch| matches!(branch, OwnedBranch::Agent(_)))
        {
            return Err(PipelineConfigurationError::Unsupported(
                "the fixed Parallel Agent resolver is unavailable",
            ));
        }
        if owned
            .values()
            .any(|branch| matches!(branch, OwnedBranch::Llm(_)))
            && runtimes
                .llm
                .as_ref()
                .is_none_or(|factory| factory.for_fanout_branch().is_none())
        {
            return Err(PipelineConfigurationError::Unsupported(
                "the fixed Parallel LLM branch runtime is not bound to this compiler",
            ));
        }
        require_code_runtime(owned.values(), runtimes)?;
        require_http_runtime(owned.values(), runtimes)?;
        require_db_runtime(owned.values(), runtimes)?;
        require_toolkit_runtime(owned.values(), runtimes)?;
        // The member tier shows the participant an Agent branch selects, and
        // the node id of an LLM branch (contract §3.3).
        let member_names = definition
            .branches()
            .iter()
            .map(|branch| match owned.get(branch.id()) {
                Some(OwnedBranch::Agent(node)) => node.selection().alias().to_owned(),
                Some(OwnedBranch::Llm(node)) => node.id().to_owned(),
                Some(OwnedBranch::StateModifier(node)) => node.id().to_owned(),
                Some(OwnedBranch::Code(child)) => child.node.id().to_owned(),
                Some(OwnedBranch::Http(child)) => child.node.id().to_owned(),
                Some(OwnedBranch::Db(child)) => child.node.id().to_owned(),
                Some(OwnedBranch::Toolkit(child)) => child.node.id().to_owned(),
                None => branch.node().to_owned(),
            })
            .collect();
        let fanout_depth = binding.fanout_depth.saturating_add(1);
        binding
            .run_budget
            .check_depth(fanout_depth, binding.composition_depth)
            .map_err(|_| {
                PipelineConfigurationError::Invalid("the fan-out exceeds the maximum nesting depth")
            })?;
        let factory = self.build_fanout_branches(owned, runtimes, binding, fanout_depth)?;
        let runtime = Arc::new(AdkParallelBranchRuntime::new(
            binding.authority.clone(),
            factory,
            Arc::clone(&binding.occurrence),
        ));
        let mut node = DurableParallelNode::new(definition.clone(), runtime);
        if let Some(hub) = &binding.decision_hub {
            node = node.with_decision_hub(Arc::clone(hub));
        }
        builder = builder.node(
            node.with_run_budget(
                Arc::clone(&binding.run_budget),
                fanout_depth,
                binding.composition_depth,
            )
            .with_deadline(binding.deadline)
            .with_cancellation(Arc::clone(&binding.cancellation))
            .with_node_events(runtimes.events.clone())
            .with_member_names(member_names)
            .with_output_reducer(self.state_reducers.get(definition.output_key()).copied()),
        );
        if let Some(target) = definition.transition() {
            builder = builder.edge(definition.id(), if target == "END" { END } else { target });
        }
        Ok(builder)
    }
}

impl PipelineDefinition {
    fn build_fanout_branches(
        &self,
        owned: BTreeMap<String, OwnedBranch>,
        runtimes: &PipelineNodeRuntimes,
        binding: &ParallelCompilerBinding,
        fanout_depth: usize,
    ) -> Result<Arc<CompilerParallelBranches>, PipelineConfigurationError> {
        let has_recovery =
            runtimes.node_recovery.is_some() || runtimes.direct_tool_recovery.is_some();
        let mut node_settings = BTreeMap::new();
        for branch in owned.values() {
            if let Some(admitted) = self.settings.get(branch.id()) {
                if !has_recovery
                    && matches!(
                        branch,
                        OwnedBranch::Code(_) | OwnedBranch::Http(_) | OwnedBranch::Db(_)
                    )
                {
                    return Err(PipelineConfigurationError::Unsupported(
                        "node recovery requires a current fenced durable writer",
                    ));
                }
                node_settings.insert(branch.id().to_owned(), admitted.clone());
            }
        }
        let saved_code = saved_code_languages(owned.values(), runtimes);
        let below_root = !runtimes.application_scope_path.is_empty()
            || runtimes.saved_child_scope_provider().is_some()
            || runtimes.saved_http_owner().is_some();
        Ok(Arc::new(CompilerParallelBranches {
            owned,
            node_settings,
            state_types: self.state.clone(),
            resolver: runtimes.application.clone(),
            llm: runtimes.llm.clone(),
            code: runtimes.code.clone(),
            code_recovery: has_recovery,
            below_root,
            saved_code,
            http_action: runtimes.http_action_binding(),
            db_action: runtimes.db_action_binding(),
            direct_tool: runtimes.direct_tool.clone(),
            execution_generation: runtimes.execution_generation(),
            saved_child_registrar: runtimes.saved_child_registrar(),
            root_source_identity: runtimes.root_source_identity(),
            parent_scope_provider: runtimes.saved_child_scope_provider().cloned(),
            events: runtimes.events.clone(),
            root_session: binding.root_session.clone(),
            // M1: a Map item's delegated sign-in pause meets the same
            // `credential_unavailable` gate a Parallel member does.
            delegated_servers: runtimes.delegated_servers(),
            tool_policy: runtimes.tool_policy().cloned(),
            execution_id: runtimes.execution_id(),
            execution_deadline: Some(fanout_execution_deadline(runtimes, binding)),
            run_budget: Arc::clone(&binding.run_budget),
            binding: binding.for_fanout_child(fanout_depth),
            composition_definitions: runtimes.composition_definitions().cloned(),
        }))
    }

    fn resolve_map_worker(
        &self,
        map: &crate::agents::graph::map_reduce::MapDefinition,
    ) -> Result<OwnedBranch, PipelineConfigurationError> {
        match self.nodes.iter().find(|node| node.id() == map.worker) {
            Some(PipelineNodeDefinition::Application(node)) => Ok(OwnedBranch::Agent(node.clone())),
            Some(PipelineNodeDefinition::Llm(node)) => Ok(OwnedBranch::Llm(node.clone())),
            Some(PipelineNodeDefinition::StateModifier(node)) => {
                Ok(OwnedBranch::StateModifier(node.clone()))
            }
            Some(PipelineNodeDefinition::Code(node)) => Ok(OwnedBranch::Code(Box::new(
                self.code_child(node, Some(map)),
            ))),
            Some(PipelineNodeDefinition::Http(node)) => Ok(OwnedBranch::Http(Box::new(
                self.http_child(node, Some(map)),
            ))),
            Some(PipelineNodeDefinition::Db(node)) => {
                Ok(OwnedBranch::Db(Box::new(self.db_child(node, Some(map)))))
            }
            Some(other) => Err(PipelineConfigurationError::FanoutChildUnsupported {
                node: other.id().to_owned(),
                refusal: FanoutChildRefusal::Kind,
            }),
            None => Err(PipelineConfigurationError::Invalid(
                "the Map owned worker is missing",
            )),
        }
    }

    /// T-2A3: a Map runs on the shared fan-out adapter: one child per source
    /// item, keyed by its index, every child running the Map's one owned
    /// worker (a State Modifier, a saved Agent or an LLM node).
    pub(super) fn bind_map_node(
        &self,
        mut builder: PipelineGraphBuilder,
        definition: &MapNodeDefinition,
        runtimes: &PipelineNodeRuntimes,
    ) -> Result<PipelineGraphBuilder, PipelineConfigurationError> {
        let binding = runtimes
            .parallel
            .as_ref()
            .filter(|_| runtimes.parallel_authority_bound)
            .ok_or(PipelineConfigurationError::Unsupported(
                "the Map fan-out authority was not composed",
            ))?;
        let map = definition.runtime();
        let worker = self.resolve_map_worker(map)?;
        // C1: a saved worker pipeline holding Code is refused by the worker's
        // name, as a Parallel branch is.
        reject_nested_parallel(
            &BTreeMap::from([(map.worker.clone(), worker.clone())]),
            runtimes,
        )?;
        if matches!(worker, OwnedBranch::Agent(_)) && runtimes.application.is_none() {
            return Err(PipelineConfigurationError::Unsupported(
                "the Map Agent worker resolver is unavailable",
            ));
        }
        if matches!(worker, OwnedBranch::Llm(_))
            && runtimes
                .llm
                .as_ref()
                .is_none_or(|factory| factory.for_fanout_branch().is_none())
        {
            return Err(PipelineConfigurationError::Unsupported(
                "the Map LLM worker runtime is not bound to this compiler",
            ));
        }
        require_code_runtime([&worker], runtimes)?;
        require_http_runtime([&worker], runtimes)?;
        require_db_runtime([&worker], runtimes)?;
        let member_name = match &worker {
            OwnedBranch::Agent(node) => node.selection().alias().to_owned(),
            other => other.id().to_owned(),
        };
        let worker_kind = Some(map_worker_kind(&worker));
        let owned = (0..map.max_items)
            .map(|index| (index.to_string(), worker.clone()))
            .collect();
        let fanout_depth = binding.fanout_depth.saturating_add(1);
        binding
            .run_budget
            .check_depth(fanout_depth, binding.composition_depth)
            .map_err(|_| {
                PipelineConfigurationError::Invalid("the fan-out exceeds the maximum nesting depth")
            })?;
        let factory = self.build_fanout_branches(owned, runtimes, binding, fanout_depth)?;
        let worker_digest = factory
            .owned_definition_digest(&crate::agents::graph::ParallelBranchDefinition::map_item(
                0,
                &map.worker,
            ))
            .map_err(|_| {
                PipelineConfigurationError::Unsupported("the Map worker identity is unproved")
            })?;
        let source = MapSource::new(map.clone(), worker_digest)
            .map_err(PipelineConfigurationError::Graph)?;
        let runtime = Arc::new(AdkParallelBranchRuntime::new(
            binding.authority.clone(),
            factory,
            Arc::clone(&binding.occurrence),
        ));
        let mut node = DurableParallelNode::from_source(FanoutSource::Map(source), runtime);
        if let Some(hub) = &binding.decision_hub {
            node = node.with_decision_hub(Arc::clone(hub));
        }
        builder = builder.node(
            node.with_run_budget(
                Arc::clone(&binding.run_budget),
                fanout_depth,
                binding.composition_depth,
            )
            .with_deadline(binding.deadline)
            .with_cancellation(Arc::clone(&binding.cancellation))
            .with_node_events(runtimes.events.clone())
            .with_member_names(vec![member_name; map.max_items])
            .with_output_reducer(self.state_reducers.get(&map.destination).copied())
            .with_worker_kind(worker_kind),
        );
        if let Some(target) = definition.transition() {
            builder = builder.edge(definition.id(), if target == "END" { END } else { target });
        }
        Ok(builder)
    }
}

fn llm_child_visit(branch_id: &str, node_id: &str, input: &State) -> Result<String, GraphError> {
    let ordered = input.iter().collect::<BTreeMap<_, _>>();
    let bytes = serde_json::to_vec(&ordered).map_err(|_| {
        GraphError::SerializationError("an LLM child input is not serializable".to_owned())
    })?;
    let mut hash = digest::Context::new(&digest::SHA256);
    hash.update(b"elitea.graph.fanout.llm-child-visit.v1\0");
    for field in [branch_id.as_bytes(), node_id.as_bytes(), &bytes] {
        hash.update(&u64::try_from(field.len()).unwrap_or(u64::MAX).to_be_bytes());
        hash.update(field);
    }
    Ok(crate::sandbox::code_recovery::hex(hash.finish().as_ref()))
}

fn fanout_execution_deadline(
    runtimes: &PipelineNodeRuntimes,
    binding: &ParallelCompilerBinding,
) -> tokio::time::Instant {
    match runtimes.execution_deadline() {
        Some(deadline) => deadline.min(binding.deadline),
        None => binding.deadline,
    }
}

/// FU-291 D-7: a member whose saved Agent calls a saved pipeline runs it on a
/// durable nested thread, except a pipeline that holds Code or an Agent node,
/// or one reached through another Agent: that member is refused by name, with
/// its cause, before the run starts (Map and Parallel alike).
fn reject_agent_calling_pipeline(
    owned: &BTreeMap<String, OwnedBranch>,
    runtimes: &PipelineNodeRuntimes,
) -> Result<(), PipelineConfigurationError> {
    let Some(resolver) = runtimes.application.as_ref() else {
        return Ok(());
    };
    for branch in owned.values() {
        if let OwnedBranch::Agent(node) = branch
            && let Some(cause) =
                resolver.agent_tool_pipeline_refusal(node.id(), node.selection().alias())
        {
            return Err(PipelineConfigurationError::FanoutChildUnsupported {
                node: format!("{}/{}", node.id(), node.selection().alias()),
                refusal: FanoutChildRefusal::AgentToolPipeline(cause),
            });
        }
    }
    Ok(())
}

/// Q2 (W3-2b): the Code nodes of the saved pipeline each Agent child runs,
/// read from the composition these runtimes compile (keyed relative to it).
/// A child whose saved pipeline holds no Code is absent.
fn saved_code_languages<'a>(
    owned: impl IntoIterator<Item = &'a OwnedBranch>,
    runtimes: &PipelineNodeRuntimes,
) -> BTreeMap<String, Vec<(CodeLanguage, bool)>> {
    let Some(definitions) = runtimes.composition_definitions() else {
        return BTreeMap::new();
    };
    owned
        .into_iter()
        .filter_map(|branch| match branch {
            OwnedBranch::Agent(node) => {
                let prefix = format!("{}/", node.id());
                let languages: Vec<_> = definitions
                    .iter()
                    .filter(|(key, _)| *key == node.id() || key.starts_with(&prefix))
                    .flat_map(|(_, def)| def.code_languages())
                    .collect();
                (!languages.is_empty()).then(|| (node.id().to_owned(), languages))
            }
            _ => None,
        })
        .collect()
}

/// A Code child needs the run's admitted sandbox runtime (W3-2).
fn require_code_runtime<'a>(
    owned: impl IntoIterator<Item = &'a OwnedBranch>,
    runtimes: &PipelineNodeRuntimes,
) -> Result<(), PipelineConfigurationError> {
    if runtimes.code.is_none()
        && owned
            .into_iter()
            .any(|branch| matches!(branch, OwnedBranch::Code(_)))
    {
        return Err(PipelineConfigurationError::Unsupported(
            crate::agents::graph::compiler::CODE_SANDBOX_UNAVAILABLE_MESSAGE,
        ));
    }
    Ok(())
}

/// 5d-3: an HTTP Request child needs the run's claim-scoped HTTP action runtime,
/// a current fenced durable writer, execution id + generation, and a matching
/// frozen snapshot entry.
fn require_http_runtime<'a>(
    owned: impl IntoIterator<Item = &'a OwnedBranch>,
    runtimes: &PipelineNodeRuntimes,
) -> Result<(), PipelineConfigurationError> {
    let http_children: Vec<&HttpChild> = owned
        .into_iter()
        .filter_map(|branch| match branch {
            OwnedBranch::Http(child) => Some(child.as_ref()),
            _ => None,
        })
        .collect();
    if http_children.is_empty() {
        return Ok(());
    }
    let binding = runtimes
        .http_action_binding()
        .ok_or(PipelineConfigurationError::Unsupported(
            "HTTP Request execution requires a claim-scoped HTTP action runtime",
        ))?;
    if runtimes.node_recovery.is_none() && runtimes.direct_tool_recovery.is_none() {
        return Err(PipelineConfigurationError::Unsupported(
            "HTTP Request execution requires a current fenced durable writer",
        ));
    }
    if runtimes.execution_id().is_none() {
        return Err(PipelineConfigurationError::Unsupported(
            "HTTP Request execution requires an execution identifier",
        ));
    }
    if runtimes.execution_generation().is_none() {
        return Err(PipelineConfigurationError::Unsupported(
            "HTTP Request execution requires an execution generation",
        ));
    }
    for child in http_children {
        binding
            .snapshot
            .binding_digest_for_node(&child.node)
            .map_err(|_| {
                PipelineConfigurationError::Invalid(
                    "the HTTP Request node does not match the frozen snapshot",
                )
            })?;
    }
    Ok(())
}

/// 5e-4: a DB Action child needs the run's claim-scoped DB action runtime,
/// a current fenced durable writer, execution id + generation, and a matching
/// frozen DB rule snapshot entry.
fn require_db_runtime<'a>(
    owned: impl IntoIterator<Item = &'a OwnedBranch>,
    runtimes: &PipelineNodeRuntimes,
) -> Result<(), PipelineConfigurationError> {
    let db_children: Vec<&DbChild> = owned
        .into_iter()
        .filter_map(|branch| match branch {
            OwnedBranch::Db(child) => Some(child.as_ref()),
            _ => None,
        })
        .collect();
    if db_children.is_empty() {
        return Ok(());
    }
    let binding = runtimes
        .db_action_binding()
        .ok_or(PipelineConfigurationError::Unsupported(
            "DB Action execution requires a claim-scoped DB action runtime",
        ))?;
    if runtimes.node_recovery.is_none() && runtimes.direct_tool_recovery.is_none() {
        return Err(PipelineConfigurationError::Unsupported(
            "DB Action execution requires a current fenced durable writer",
        ));
    }
    if runtimes.execution_id().is_none() {
        return Err(PipelineConfigurationError::Unsupported(
            "DB Action execution requires an execution identifier",
        ));
    }
    if runtimes.execution_generation().is_none() {
        return Err(PipelineConfigurationError::Unsupported(
            "DB Action execution requires an execution generation",
        ));
    }
    for child in db_children {
        let rule = binding
            .snapshot
            .resolve_for_node(&child.node)
            .map_err(|_| {
                PipelineConfigurationError::Invalid(
                    "the DB node does not match its frozen rule, mode, or dialect",
                )
            })?;
        if rule.binding_digest_bytes().is_none() {
            return Err(PipelineConfigurationError::Invalid(
                "the frozen DB action rule carries an invalid binding digest",
            ));
        }
    }
    Ok(())
}

/// A Toolkit branch needs the run's direct-tool resolver.
fn require_toolkit_runtime<'a>(
    owned: impl IntoIterator<Item = &'a OwnedBranch>,
    runtimes: &PipelineNodeRuntimes,
) -> Result<(), PipelineConfigurationError> {
    if runtimes.direct_tool.is_none()
        && owned
            .into_iter()
            .any(|branch| matches!(branch, OwnedBranch::Toolkit(_)))
    {
        return Err(PipelineConfigurationError::Unsupported(
            "the fixed Parallel Toolkit resolver is unavailable",
        ));
    }
    Ok(())
}

impl PipelineDefinition {
    /// A Code child: its definition pinned to this compiled definition as a
    /// root Code node is (`bind_code_node`), and the state types it reads. A
    /// Map worker also reads its item (any JSON, read-only) and its index.
    fn code_child(
        &self,
        node: &CodeNodeDefinition,
        map: Option<&crate::agents::graph::map_reduce::MapDefinition>,
    ) -> CodeChild {
        let mut bound = node.clone();
        bound.refresh_debug_compiler_digest(self.definition_digest);
        let mut types: BTreeMap<String, String> = self
            .state
            .iter()
            .filter(|(key, _)| !self.settings.owns_key(key))
            .map(|(key, value)| (key.clone(), value.clone()))
            .collect();
        if let Some(map) = map {
            types.insert(
                map.item.clone(),
                super::super::code_state::MAP_ITEM_INPUT_KIND.to_owned(),
            );
            types.insert(map.index.clone(), "int".to_owned());
        }
        CodeChild { node: bound, types }
    }

    /// 5d-3: an HTTP Request child and the state types it reads/writes (including
    /// a Map worker's item and index channels).
    fn http_child(
        &self,
        node: &HttpActionNodeDefinition,
        map: Option<&crate::agents::graph::map_reduce::MapDefinition>,
    ) -> HttpChild {
        let mut types: BTreeMap<String, String> = self
            .state
            .iter()
            .filter(|(key, _)| !self.settings.owns_key(key))
            .map(|(key, value)| (key.clone(), value.clone()))
            .collect();
        if let Some(map) = map {
            types.insert(
                map.item.clone(),
                super::super::code_state::MAP_ITEM_INPUT_KIND.to_owned(),
            );
            types.insert(map.index.clone(), "int".to_owned());
        }
        HttpChild {
            node: node.clone(),
            types,
        }
    }

    /// 5e-4: a DB Action child and the state types it reads/writes (including
    /// a Map worker's item and index channels).
    fn db_child(
        &self,
        node: &DbActionNodeDefinition,
        map: Option<&crate::agents::graph::map_reduce::MapDefinition>,
    ) -> DbChild {
        let mut types: BTreeMap<String, String> = self
            .state
            .iter()
            .filter(|(key, _)| !self.settings.owns_key(key))
            .map(|(key, value)| (key.clone(), value.clone()))
            .collect();
        if let Some(map) = map {
            types.insert(
                map.item.clone(),
                super::super::code_state::MAP_ITEM_INPUT_KIND.to_owned(),
            );
            types.insert(map.index.clone(), "int".to_owned());
        }
        DbChild {
            node: node.clone(),
            types,
        }
    }

    /// A direct Toolkit branch and the state types it reads/writes.
    fn toolkit_child(&self, node: &DirectToolNodeDefinition) -> ToolkitChild {
        let types: BTreeMap<String, String> = self
            .state
            .iter()
            .filter(|(key, _)| !self.settings.owns_key(key))
            .map(|(key, value)| (key.clone(), value.clone()))
            .collect();
        ToolkitChild {
            node: node.clone(),
            types,
        }
    }
}

fn reject_nested_parallel(
    owned: &BTreeMap<String, OwnedBranch>,
    runtimes: &PipelineNodeRuntimes,
) -> Result<(), PipelineConfigurationError> {
    reject_agent_calling_pipeline(owned, runtimes)?;
    // Wave C: pipeline roots and `/pt1:` tool pipelines admit direct `Code`
    // fan-out children below root via Main's 0152 saved-child scope registry,
    // and nested `Parallel`/`Map` inside Agent branches up to depth 6.
    // Non-graph roots (`!is_graph_path()`) stay refused via `refuse_child_parallel`
    // until PR 6b.
    Ok(())
}

/// FU-249: a Parallel binds its checkpoint authority to the started root only,
/// so a saved child pipeline (beneath an Agent node, a Parallel branch's
/// included) that holds one is refused by the path of its Parallel node.
pub(crate) fn refuse_child_parallel(
    runtimes: &PipelineNodeRuntimes,
) -> Result<(), PipelineConfigurationError> {
    let Some(definitions) = runtimes.composition_definitions() else {
        return Ok(());
    };
    for (path, definition) in definitions {
        if let Some(fanout) = definition.first_fanout_node() {
            return Err(PipelineConfigurationError::FanoutChildUnsupported {
                node: format!("{path}/{fanout}"),
                refusal: FanoutChildRefusal::ContainsParallel,
            });
        }
    }
    Ok(())
}

pub(super) fn validate_parallel_ownership(
    nodes: &[PipelineNodeDefinition],
    entry: &str,
    before: &[String],
    after: &[String],
) -> Result<BTreeSet<String>, PipelineConfigurationError> {
    let mut owned = BTreeSet::new();
    for parallel in nodes.iter().filter_map(|node| match node {
        PipelineNodeDefinition::Parallel(node) => Some(node),
        _ => None,
    }) {
        for branch in parallel.branches() {
            let (id, transition) = match nodes.iter().find(|node| node.id() == branch.node()) {
                Some(PipelineNodeDefinition::Application(node)) => (node.id(), node.transition()),
                // An inline LLM node runs as a branch too (T-2A D1).
                Some(PipelineNodeDefinition::Llm(node)) => (node.id(), node.transition()),
                // A Code node runs as a branch on its own (W3-2).
                Some(PipelineNodeDefinition::Code(node)) => (node.id(), node.transition()),
                // An HTTP Request node runs as a branch on its own (5d-3).
                Some(PipelineNodeDefinition::Http(node)) => (node.id(), node.transition()),
                // A DB Action node runs as a branch on its own (5e-4).
                Some(PipelineNodeDefinition::Db(node)) => (node.id(), node.transition()),
                // A direct Toolkit node runs as a fixed Parallel branch (never MCP).
                Some(PipelineNodeDefinition::DirectTool(node))
                    if node.selection().kind() == DirectToolNodeKind::Toolkit =>
                {
                    (node.id(), node.transition())
                }
                Some(PipelineNodeDefinition::Router(node)) => {
                    return Err(PipelineConfigurationError::FanoutChildUnsupported {
                        node: node.id().to_owned(),
                        refusal: FanoutChildRefusal::Router,
                    });
                }
                // Other kinds run as branches once Wave 3 admits them one by one.
                Some(other) => {
                    return Err(PipelineConfigurationError::FanoutChildUnsupported {
                        node: other.id().to_owned(),
                        refusal: FanoutChildRefusal::Kind,
                    });
                }
                None => {
                    return Err(PipelineConfigurationError::Invalid(
                        "fixed Parallel branches must own declared Agent nodes",
                    ));
                }
            };
            if transition.is_some()
                || id == entry
                || !owned.insert(id.to_owned())
                || before.iter().chain(after).any(|other| other == id)
            {
                return Err(PipelineConfigurationError::Invalid(
                    "a fixed Parallel owned Agent has conflicting topology",
                ));
            }
        }
    }
    if nodes.iter().any(|node| {
        node.route_targets()
            .iter()
            .any(|target| owned.contains(*target))
    }) {
        return Err(PipelineConfigurationError::Invalid(
            "a parent route cannot target a fixed Parallel owned Agent",
        ));
    }
    Ok(owned)
}

/// The node a fixed Parallel branch owns: a saved Agent or Pipeline, or an
/// inline LLM node.
#[derive(Clone)]
enum OwnedBranch {
    Agent(ApplicationNodeDefinition),
    Llm(LlmNodeDefinition),
    /// A Map's State Modifier worker (T-2A3); a fixed Parallel never owns one.
    StateModifier(StateModifierNodeDefinition),
    /// A Code node run on its own as a Map item or Parallel branch (W3-2).
    Code(Box<CodeChild>),
    /// An HTTP Request node run on its own as a Map item or Parallel branch (5d-3).
    Http(Box<HttpChild>),
    /// A DB Action node run on its own as a Map item or Parallel branch (5e-4).
    Db(Box<DbChild>),
    /// A direct Toolkit node run on its own as a fixed Parallel branch.
    Toolkit(Box<ToolkitChild>),
}

const fn map_worker_kind(worker: &OwnedBranch) -> &'static str {
    match worker {
        OwnedBranch::Agent(_) => "application",
        OwnedBranch::Llm(_) => "llm",
        OwnedBranch::StateModifier(_) => "state_modifier",
        OwnedBranch::Code(_) => "code",
        OwnedBranch::Http(_) => "http",
        OwnedBranch::Db(_) => "db",
        OwnedBranch::Toolkit(_) => "toolkit",
    }
}

/// A direct Toolkit child's definition and the state types it reads/writes.
#[derive(Clone)]
struct ToolkitChild {
    node: DirectToolNodeDefinition,
    types: BTreeMap<String, String>,
}

impl ToolkitChild {
    fn read_keys(&self) -> BTreeSet<String> {
        let mut keys = BTreeSet::new();
        for key in self.node.input_keys().iter().map(String::as_str) {
            if key != NODE_ERRORS_KEY {
                keys.insert(key.to_owned());
            }
        }
        for key in self.node.mapped_variables() {
            if key != NODE_ERRORS_KEY {
                keys.insert(key.to_owned());
            }
        }
        for key in self.node.template_keys() {
            if key != NODE_ERRORS_KEY
                && (self.types.contains_key(key)
                    || super::super::direct_tool::builtin_state_type(key).is_some())
            {
                keys.insert(key.to_owned());
            }
        }
        keys
    }
}

/// An HTTP Request child's definition and the state types it reads/writes.
#[derive(Clone)]
struct HttpChild {
    node: HttpActionNodeDefinition,
    types: BTreeMap<String, String>,
}

/// A DB Action child's definition and the state types it reads/writes.
#[derive(Clone)]
struct DbChild {
    node: DbActionNodeDefinition,
    types: BTreeMap<String, String>,
}

/// A Code child's pinned definition and the state types it reads.
#[derive(Clone)]
struct CodeChild {
    node: CodeNodeDefinition,
    types: BTreeMap<String, String>,
}

impl CodeChild {
    /// The channels the child reads (R1). An empty `input`, or exactly
    /// `[messages]`, means every business root, as for a root Code node
    /// (`CodeStateBoundary::input_json`): every typed channel but `messages`,
    /// a Map worker's item and index included. Otherwise its declared keys.
    fn read_keys(&self) -> Vec<String> {
        if self.reads_all() {
            self.types
                .keys()
                .filter(|key| key.as_str() != "messages")
                .cloned()
                .collect()
        } else {
            self.node.input_keys().to_vec()
        }
    }

    fn reads_all(&self) -> bool {
        let selected = self.node.input_keys();
        selected.is_empty() || selected == ["messages"]
    }
}

impl OwnedBranch {
    fn id(&self) -> &str {
        match self {
            Self::Agent(node) => node.id(),
            Self::Llm(node) => node.id(),
            Self::StateModifier(node) => node.id(),
            Self::Code(child) => child.node.id(),
            Self::Http(child) => child.node.id(),
            Self::Db(child) => child.node.id(),
            Self::Toolkit(child) => child.node.id(),
        }
    }

    fn output_keys(&self) -> &[String] {
        match self {
            Self::Agent(node) => node.output_keys(),
            Self::Llm(node) => node.output_keys(),
            Self::StateModifier(node) => node.output_keys(),
            Self::Code(child) => child.node.output_keys(),
            Self::Http(child) => child.node.output_keys(),
            Self::Db(child) => child.node.output_keys(),
            Self::Toolkit(child) => child.node.output_keys(),
        }
    }
}

struct CompilerParallelBranches {
    owned: BTreeMap<String, OwnedBranch>,
    /// 5b-5: admitted automatic-mode `settings:` for directly owned branches/workers.
    node_settings: BTreeMap<String, AdmittedNodeSettings>,
    state_types: BTreeMap<String, String>,
    /// Present whenever an Agent branch exists (checked at compile time).
    resolver: Option<Arc<dyn PipelineApplicationResolver>>,
    llm: Option<Arc<dyn PipelineLlmAgentFactory>>,
    /// Present whenever a Code child exists (checked at compile time).
    code: Option<Arc<dyn CodeSandboxRuntime>>,
    /// Whether the run journals its Code attempts (node recovery on): a
    /// Code child then journals through its branch family's writer.
    code_recovery: bool,
    /// True when compiled below the run root (saved child pipeline or `/pt1:`),
    /// where direct `Code` fan-out binds Main's `0152` saved-child scope.
    below_root: bool,
    /// Q2 (W3-2b): the Code nodes of the saved pipeline each Agent child
    /// runs, by the Agent node's id (language, platform client; each once).
    saved_code: BTreeMap<String, Vec<(CodeLanguage, bool)>>,
    /// 5d-3: claim-scoped HTTP action binding (present whenever an HTTP child exists).
    http_action: Option<Arc<PipelineHttpActionBinding>>,
    /// 5e-4: claim-scoped DB action binding (present whenever a DB child exists).
    db_action: Option<Arc<PipelineDbActionBinding>>,
    /// Direct toolkit resolver (present whenever a Toolkit branch exists).
    direct_tool: Option<Arc<dyn PipelineDirectToolResolver>>,
    /// 5d-3: Main claim generation for HTTP `effect_id` v3.
    execution_generation: Option<u64>,
    /// 5d-3: claim-scoped registrar for Main's `RegisterSavedChildScope` RPC (0152).
    saved_child_registrar: Option<Arc<dyn SavedChildScopeRegistrar>>,
    /// 5d-3: captured root `source_definition` identity for direct/member scope registration.
    root_source_identity: Option<Arc<SavedChildRootIdentity>>,
    /// 5d-3: enclosing registered scope provider when this fan-out runs below a parent scope.
    parent_scope_provider: Option<Arc<dyn SavedChildScopeProvider>>,
    events: Option<PipelineNodeEventSender>,
    root_session: Option<Arc<dyn RootSessionSource>>,
    /// FU-250: the servers the run holds a resolved token for.
    delegated_servers: Arc<BTreeSet<String>>,
    /// The run's tool policy: under the discovery floor a Code, HTTP or DB
    /// child asks before it runs, one card for each.
    tool_policy: Option<Arc<ToolAdmissionPolicy>>,
    /// 5b-5: the Main execution id for child-thread `node_errors` support refs.
    execution_id: Option<Arc<String>>,
    /// 5b-5: monotonic run deadline propagated to child retry/timeout settings.
    execution_deadline: Option<tokio::time::Instant>,
    /// Shared run-wide budget for sibling/outer active Code fan-out demand.
    run_budget: Arc<RunFanoutBudget>,
    /// Enclosing compiler binding (already incremented for child fan-outs).
    binding: Arc<ParallelCompilerBinding>,
    /// Composition definitions keyed relative to this pipeline (used to bind
    /// nested fan-out Agent branches with `ApplicationNode::new_in_fanout`).
    composition_definitions: Option<BTreeMap<String, PipelineDefinition>>,
}

impl CompilerParallelBranches {
    fn under_floor(&self) -> bool {
        self.tool_policy
            .as_ref()
            .is_some_and(|policy| policy.discovery_floor())
    }

    /// FU-246: a saved Agent member's own pause, decided. The ledger decision is
    /// bound to the confirmation the member forwarded into the root session
    /// (the same proof a browser continuation of a nested Agent uses), installed
    /// in the member scope's nested decision registry, and the branch re-enters
    /// its Agent node, which resumes the Agent with exactly that decision.
    async fn resume_agent_member(
        &self,
        definition: &crate::agents::graph::application::ApplicationNodeDefinition,
        pause: &ParallelBranchPause,
        decisions: &[ParallelDecision],
    ) -> Result<State, GraphError> {
        let [decision] = decisions else {
            return Err(parallel_decision_refused(
                "an Agent member's pause takes exactly one decision",
            ));
        };
        let proven = super::super::parallel_cards::child_card(pause)?;
        if decision.interrupt_id != proven.card.interrupt_id
            || decision.tool_call_id != proven.card.tool_call_id
            || !proven.kind.accepts(&decision.action)
        {
            return Err(parallel_decision_refused(
                "the decision does not answer the member's current pause",
            ));
        }
        let participant = self
            .resolver()?
            .resolve_node(
                definition.id(),
                definition.selection(),
                Arc::clone(&pause.checkpointer),
            )
            .map_err(|_| parallel_decision_refused("the member's Agent is unavailable"))?;
        let crate::agents::graph::application::ResolvedApplicationParticipant::ScopedAgent {
            scope,
            ..
        } = &participant
        else {
            return Err(parallel_decision_refused(
                "the member's Agent is not a scoped Agent",
            ));
        };
        let session = self
            .root_session
            .as_ref()
            .ok_or_else(|| parallel_decision_refused("the run's root session is unavailable"))?
            .root_session()
            .await?;
        let events = session.events().all();
        match proven.kind {
            super::super::parallel_cards::FanoutCardKind::StaticPause
            | super::super::parallel_cards::FanoutCardKind::PrinterPause => {
                Self::resume_agent_member_static(scope, &events, decision).await?;
            }
            kind @ (super::super::parallel_cards::FanoutCardKind::ToolGuard
            | super::super::parallel_cards::FanoutCardKind::AskUser
            | super::super::parallel_cards::FanoutCardKind::HitlNode) => {
                Self::resume_agent_member_guardrail(
                    scope,
                    session.as_ref(),
                    &events,
                    kind,
                    decision,
                )
                .await?;
            }
            super::super::parallel_cards::FanoutCardKind::DelegatedAuth => {
                return Err(parallel_decision_refused(
                    "a delegated sign-in decision is not supported on a nested Agent member",
                ));
            }
        }
        Ok(crate::agents::graph::resume::PipelineResume::empty().into_state())
    }

    async fn resume_agent_member_static(
        scope: &Arc<crate::agents::pipeline::scoped_runtime::PipelineApplicationNodeRuntime>,
        events: &[adk_rust::Event],
        decision: &ParallelDecision,
    ) -> Result<(), GraphError> {
        let mut matched = None;
        for event in events {
            let Some(candidate) = crate::agents::application_pipeline::static_pipeline_tool_pause(
                event,
            )
            .map_err(|_| parallel_decision_refused("the member's static pause is invalid"))?
            else {
                continue;
            };
            if candidate.pause_id == decision.interrupt_id && matched.replace(candidate).is_some() {
                return Err(parallel_decision_refused(
                    "the member's static pause is ambiguous",
                ));
            }
        }
        let pause = matched
            .ok_or_else(|| parallel_decision_refused("the member's static pause was not found"))?;
        let static_decision =
            crate::agents::graph::static_tool_pause::StaticToolDecision::for_fanout_member(
                &decision.interrupt_id,
                &pause.thread_id,
                &pause.parent_call_id,
                &decision.action,
                &decision.value,
            )
            .map_err(|_| parallel_decision_refused("the member's static decision is invalid"))?;
        scope
            .applications
            .install_scope_member_static_resume(events, vec![static_decision])
            .await
            .map_err(|error| {
                parallel_decision_refused(&format!(
                    "the member's static decision could not be installed ({})",
                    error
                        .cause()
                        .map_or("invalid_configuration", |cause| cause.code())
                ))
            })
    }

    async fn resume_agent_member_guardrail(
        scope: &Arc<crate::agents::pipeline::scoped_runtime::PipelineApplicationNodeRuntime>,
        session: &dyn adk_rust::session::Session,
        events: &[adk_rust::Event],
        kind: super::super::parallel_cards::FanoutCardKind,
        decision: &ParallelDecision,
    ) -> Result<(), GraphError> {
        let guardrail_type = match kind {
            super::super::parallel_cards::FanoutCardKind::ToolGuard => "sensitive_tool",
            super::super::parallel_cards::FanoutCardKind::AskUser => "clarifying_question",
            super::super::parallel_cards::FanoutCardKind::HitlNode => "pipeline_hitl",
            super::super::parallel_cards::FanoutCardKind::StaticPause
            | super::super::parallel_cards::FanoutCardKind::PrinterPause
            | super::super::parallel_cards::FanoutCardKind::DelegatedAuth => {
                return Err(parallel_decision_refused(
                    "the member pause kind is unsupported",
                ));
            }
        };
        let value = Some(decision.value.as_str()).filter(|value| !value.is_empty());
        let set = crate::agents::direct_hitl::DirectHitlDecisionSet::fanout_member_for_guardrail(
            &decision.interrupt_id,
            &decision.tool_call_id,
            guardrail_type,
            &decision.action,
            value,
        )
        .map_err(|error| parallel_decision_refused(error.code().as_str()))?;
        let crate::agents::direct_hitl::ResolvedDirectHitlStart::Nested(resolved) = set
            .resolve(session)
            .map_err(|error| parallel_decision_refused(error.code().as_str()))?
        else {
            return Err(parallel_decision_refused(
                "the decision is not a nested Agent decision",
            ));
        };
        scope
            .applications
            .install_scope_member_resume(events, resolved)
            .await
            .map_err(|error| {
                parallel_decision_refused(&format!(
                    "the member's nested decision could not be installed ({})",
                    error
                        .cause()
                        .map_or("invalid_configuration", |cause| cause.code())
                ))
            })
    }

    fn resolver(&self) -> Result<&Arc<dyn PipelineApplicationResolver>, GraphError> {
        self.resolver.as_ref().ok_or_else(|| {
            GraphError::InvalidGraph("the fixed Parallel Agent resolver is unavailable".to_owned())
        })
    }

    /// An inline LLM branch: the owned LLM node alone, with its input frozen
    /// with the branch and a factory that keeps its events, failures and D2
    /// recovery inside the branch.
    fn compile_llm_branch(
        &self,
        definition: &LlmNodeDefinition,
        execution: &ParallelBranchExecution,
    ) -> Result<CompiledGraph, GraphError> {
        let factory = self
            .llm
            .as_ref()
            .and_then(|factory| factory.for_fanout_branch())
            .ok_or_else(|| {
                GraphError::InvalidGraph(
                    "the fixed Parallel LLM branch runtime is unavailable".to_owned(),
                )
            })?;
        // PM-5: a root-level inline branch's model text and tool calls stream
        // under its member tier, through the same proved branch scope an Agent
        // member uses; the member sender keeps its failures as join data. A
        // branch inside a saved child pipeline does not stream yet (FU-260).
        let nested = super::super::node_events::PipelineNodeEventScope::from_state(
            execution.parent_event_scope_value(),
        )
        .map_err(|_| {
            GraphError::InvalidGraph("the fixed Parallel parent event scope is invalid".to_owned())
        })?
        .is_some();
        let factory = match self.events.as_ref().filter(|_| !nested) {
            Some(events) => {
                let events = events.for_inline_llm_branch(execution).map_err(|_| {
                    GraphError::InvalidGraph(
                        "the fixed Parallel event branch is unproved".to_owned(),
                    )
                })?;
                Arc::new(InlineBranchEvents {
                    inner: factory,
                    events,
                }) as Arc<dyn crate::agents::graph::llm::PipelineLlmAgentFactory>
            }
            None => factory,
        };
        let checkpointer = execution.checkpointer();
        let admitted = self.node_settings.get(definition.id());
        let mut node = LlmNode::new(definition.clone(), self.state_types.clone(), factory)
            .with_parallel_inputs()
            .with_execution_deadline(self.execution_deadline);
        if let Some(authority) = execution.node_recovery() {
            node = node.with_node_recovery(authority);
        }
        if let Some(admitted) = admitted {
            node = node.with_settings(admitted.clone(), self.execution_id.clone());
        }
        let mut channels = BTreeSet::from([
            "input".to_owned(),
            "messages".to_owned(),
            "session_id".to_owned(),
            LLM_TOOL_RESUME_STATE_KEY.to_owned(),
            PARALLEL_LLM_INPUTS_STATE_KEY.to_owned(),
            PIPELINE_NODE_EVENT_SCOPE_STATE_KEY.to_owned(),
            crate::agents::graph::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
        ]);
        channels.extend(definition.input_keys().iter().cloned());
        channels.extend(definition.output_keys().iter().cloned());
        let mut schema = StateSchema::new();
        for channel in channels {
            let typed = if admitted.is_some() && definition.output_keys().contains(&channel) {
                let default = self
                    .state_types
                    .get(&channel)
                    .map_or(serde_json::Value::Null, |kind| typed_default(kind));
                Channel::new(&channel).with_default(default)
            } else {
                Channel::new(&channel)
            };
            schema.channels.insert(channel, typed);
        }
        add_child_settings_channels(&mut schema, admitted);
        schema
            .channels
            .insert("messages".to_owned(), Channel::list("messages"));
        StateGraph::new(schema)
            .add_node(execution.wrap_node(BranchFrontierNode {
                node: Box::new(node),
                checkpointer: Arc::clone(&checkpointer),
                parallel_binding: None,
            }))
            .add_edge(START, definition.id())
            .add_edge(definition.id(), END)
            .compile()
            .map(|graph| {
                graph
                    .with_checkpointer_arc(checkpointer)
                    .with_max_concurrency(1)
                    .with_strict_channels()
            })
    }

    /// A Map item's State Modifier worker: one node over its declared inputs
    /// and outputs, with typed defaults for outputs it has not written yet.
    fn compile_item(
        &self,
        definition: &StateModifierNodeDefinition,
        execution: &ParallelBranchExecution,
    ) -> Result<CompiledGraph, GraphError> {
        let admitted = self.node_settings.get(definition.id());
        let mut channels = BTreeSet::from([
            "messages".to_owned(),
            "_pipeline_blocked".to_owned(),
            PIPELINE_NODE_EVENT_SCOPE_STATE_KEY.to_owned(),
        ]);
        channels.extend(definition.input_keys().iter().cloned());
        channels.extend(definition.output_keys().iter().cloned());
        let mut schema = StateSchema::new();
        for key in channels {
            let default = self
                .state_types
                .get(&key)
                .map_or(serde_json::Value::Null, |kind| typed_default(kind));
            schema
                .channels
                .insert(key.clone(), Channel::new(&key).with_default(default));
        }
        add_child_settings_channels(&mut schema, admitted);
        let graph = match admitted {
            Some(admitted) => {
                StateGraph::new(schema).add_node(execution.wrap_node(SettingsNode::new(
                    StateModifierNode::new(definition.clone()),
                    admitted.clone(),
                    self.execution_id.clone(),
                )))
            }
            None => StateGraph::new(schema)
                .add_node(execution.wrap_node(StateModifierNode::new(definition.clone()))),
        };
        graph
            .add_edge(START, definition.id())
            .add_edge(definition.id(), END)
            .compile()
            .map(|graph| {
                graph
                    .with_checkpointer_arc(execution.checkpointer())
                    .with_max_concurrency(1)
                    .with_strict_channels()
            })
    }

    /// A Code child (W3-2): the owned Code node alone, under the child's own
    /// thread. With node recovery on, its attempts journal through the
    /// branch family's fenced writer, scoped to the child's visit, and its
    /// Main visits name the child's owner scope (C1). It shares the run's
    /// Code runtime, so every attempt passes W3-1 admission and slots.
    fn code_child_scope_provider(
        &self,
        definition: &CodeNodeDefinition,
        execution: &ParallelBranchExecution,
    ) -> Result<Arc<dyn SavedChildScopeProvider>, GraphError> {
        let unavailable =
            |message: &str| GraphError::InvalidGraph(format!("graph.fanout.code_child: {message}"));
        if !self.below_root {
            return Ok(Arc::new(
                super::super::fanout_code_child::FanoutCodeChildScopeProvider::for_branch(
                    execution,
                    definition.id(),
                )?,
            ));
        }
        let (registrar, root_identity) = self
            .saved_child_registrar
            .as_ref()
            .zip(self.root_source_identity.as_ref())
            .ok_or_else(|| unavailable("the saved-child scope authority is unavailable"))?;
        let ordinal = u32::try_from(execution.branch_ordinal())
            .map_err(|_| unavailable("the branch ordinal is out of range"))?;
        let mut purposes = vec![SavedChildPurpose::CodeRecovery];
        if definition.debug() {
            purposes.push(SavedChildPurpose::CodeDebug);
        }
        if definition.has_workspace() {
            purposes.push(SavedChildPurpose::CodeWorkspace);
        }
        if definition.platform_client() {
            purposes.push(SavedChildPurpose::PlatformBroker);
        }
        Ok(Arc::new(
            RegisteredSavedChildScopeProvider::for_direct_fanout_child(
                Arc::clone(registrar),
                self.parent_scope_provider.clone(),
                root_identity,
                execution.is_map_item(),
                execution.activation_node_id(),
                definition.id(),
                execution.activation_step(),
                ordinal,
                execution.activation_root_thread_id(),
                execution.branch_thread_id(),
                &definition.validated_digest(),
                purposes,
            ),
        ))
    }

    fn compile_code_branch(
        &self,
        child: &CodeChild,
        execution: &ParallelBranchExecution,
    ) -> Result<CompiledGraph, GraphError> {
        let definition = &child.node;
        let admitted = self.node_settings.get(definition.id());
        let unavailable =
            |message: &str| GraphError::InvalidGraph(format!("graph.fanout.code_child: {message}"));
        let runtime = self
            .code
            .clone()
            .ok_or_else(|| unavailable("the Code runtime is unavailable"))?;
        let failure = super::super::fanout_code_child::failure_slot();
        let node: Box<dyn Node> = if self.code_recovery {
            let journals = execution
                .node_recovery()
                .ok_or_else(|| unavailable("the branch's node journal is unavailable"))?;
            let scope = self.code_child_scope_provider(definition, execution)?;
            let runtime = runtime.bind_saved_child_scope(scope)?;
            let body = CodeNode::new(definition.clone(), child.types.clone(), runtime)?
                .with_events(
                    self.events
                        .as_ref()
                        .map(|events| events.for_direct_fanout_member_branch(execution)),
                )
                .with_failure_slot(Arc::clone(&failure))
                .with_timeout_ms(admitted.and_then(|s| s.settings.timeout_ms));
            let policy = match admitted {
                Some(admitted) => admitted.settings.to_recovery_policy().map_err(|_| {
                    unavailable("Code node settings could not compile to a recovery policy")
                })?,
                None => super::super::node_recovery::NodeRecoveryPolicy::default(),
            };
            let settings_retry = admitted.is_some_and(|s| s.settings.retry_on_fail);
            let mut wrapper = super::super::node_recovery_runtime::RecoverableNode::new(
                Arc::new(body),
                definition.validated_digest(),
                policy,
                journals,
                None,
            );
            if !settings_retry {
                wrapper = wrapper.with_legacy_first_attempt();
            }
            if let Some(admitted) = admitted {
                wrapper = wrapper.with_settings(admitted.clone(), self.execution_id.clone());
            }
            Box::new(wrapper)
        } else if admitted.is_some() {
            return Err(unavailable(
                "node recovery requires a current fenced durable writer",
            ));
        } else {
            Box::new(
                CodeNode::new(definition.clone(), child.types.clone(), runtime)?
                    .with_events(
                        self.events
                            .as_ref()
                            .map(|events| events.for_direct_fanout_member_branch(execution)),
                    )
                    .with_failure_slot(Arc::clone(&failure)),
            )
        };
        let mut channels = BTreeSet::from([
            "messages".to_owned(),
            "_pipeline_blocked".to_owned(),
            PIPELINE_NODE_EVENT_SCOPE_STATE_KEY.to_owned(),
            crate::agents::graph::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
        ]);
        channels.extend(child.read_keys());
        channels.extend(definition.output_keys().iter().cloned());
        let question = FloorQuestion::of(
            self.tool_policy.as_ref(),
            FloorSubject::Code(definition.clone()),
            &child.types,
            admitted,
        );
        let mut schema = StateSchema::new();
        for key in channels {
            let default = child
                .types
                .get(&key)
                .map_or(serde_json::Value::Null, |kind| typed_default(kind));
            schema
                .channels
                .insert(key.clone(), Channel::new(&key).with_default(default));
        }
        add_child_settings_channels(&mut schema, admitted);
        compile_gated_child(
            schema,
            definition.id(),
            super::super::fanout_code_child::CodeBranchNode {
                inner: node,
                failure,
            },
            question,
            execution,
        )
    }

    fn http_child_scope_provider(
        &self,
        definition: &HttpActionNodeDefinition,
        execution: &ParallelBranchExecution,
        ordinal: u32,
    ) -> Option<Arc<dyn SavedChildScopeProvider>> {
        let graph_step = execution.activation_step();
        self.saved_child_registrar
            .as_ref()
            .zip(self.root_source_identity.as_ref())
            .map(|(registrar, root_identity)| {
                Arc::new(RegisteredSavedChildScopeProvider::for_direct_fanout_child(
                    Arc::clone(registrar),
                    self.parent_scope_provider.clone(),
                    root_identity,
                    execution.is_map_item(),
                    execution.activation_node_id(),
                    definition.id(),
                    graph_step,
                    ordinal,
                    execution.activation_root_thread_id(),
                    execution.branch_thread_id(),
                    &definition.config_digest(),
                    vec![SavedChildPurpose::NestedHttp],
                )) as Arc<dyn SavedChildScopeProvider>
            })
    }

    fn http_child_schema(
        child: &HttpChild,
        admitted: Option<&AdmittedNodeSettings>,
    ) -> StateSchema {
        let mut channels = BTreeSet::from([
            "messages".to_owned(),
            "_pipeline_blocked".to_owned(),
            PIPELINE_NODE_EVENT_SCOPE_STATE_KEY.to_owned(),
            crate::agents::graph::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
        ]);
        channels.extend(child.node.input_keys().iter().cloned());
        channels.extend(child.node.output_keys().iter().cloned());
        let mut schema = StateSchema::new();
        for key in channels {
            let default = child
                .types
                .get(&key)
                .map_or(serde_json::Value::Null, |kind| typed_default(kind));
            schema
                .channels
                .insert(key.clone(), Channel::new(&key).with_default(default));
        }
        add_child_settings_channels(&mut schema, admitted);
        schema
    }

    /// 5d-3: a direct HTTP Request child (`Parallel` branch or `Map` worker).
    ///
    /// Every attempt runs behind [`RecoverableNode`] on the child's own thread
    /// (`p1:` / `m1:`), scoped to the child's visit, and binds a registered
    /// `scope_ref` (`SavedChildPurpose::NestedHttp`, 0152). An uncertain Class C
    /// effect ends as `CHILD_EFFECT_UNKNOWN_CODE` inside [`HttpBranchNode`],
    /// stopping ONLY this child while siblings continue.
    fn compile_http_branch(
        &self,
        child: &HttpChild,
        execution: &ParallelBranchExecution,
    ) -> Result<CompiledGraph, GraphError> {
        let definition = &child.node;
        let admitted = self.node_settings.get(definition.id());
        let unavailable =
            |message: &str| GraphError::InvalidGraph(format!("graph.fanout.http_child: {message}"));
        let binding = self
            .http_action
            .as_ref()
            .ok_or_else(|| unavailable("the HTTP action runtime is unavailable"))?;
        let execution_id = self
            .execution_id
            .as_ref()
            .ok_or_else(|| unavailable("the execution identifier is unavailable"))?;
        let generation = self
            .execution_generation
            .ok_or_else(|| unavailable("the execution generation is unavailable"))?;
        let journals = execution
            .node_recovery()
            .ok_or_else(|| unavailable("the branch's node journal is unavailable"))?;
        let (binding_digest_bytes, binding_digest_hex) = binding
            .snapshot
            .binding_digest_for_node(definition)
            .map_err(|_| unavailable("the HTTP Request node does not match the frozen snapshot"))?;
        let ordinal = u32::try_from(execution.branch_ordinal())
            .map_err(|_| unavailable("the HTTP child ordinal is out of bounds"))?;
        let item_count = u32::try_from(execution.family_size())
            .map_err(|_| unavailable("the HTTP child family size is out of bounds"))?;
        if item_count == 0 || ordinal >= item_count || execution.owned_node() != definition.id() {
            return Err(unavailable("the HTTP child scope is unproved"));
        }
        let scope_provider = self.http_child_scope_provider(definition, execution, ordinal);
        let policy = match admitted {
            Some(admitted) => admitted.settings.to_recovery_policy().map_err(|_| {
                unavailable("HTTP Request node settings could not compile to a recovery policy")
            })?,
            None => super::super::node_recovery::NodeRecoveryPolicy::default(),
        };
        let attempt = HttpActionAttempt::new(
            definition.clone(),
            binding_digest_bytes,
            binding_digest_hex,
            child.types.clone(),
            Arc::clone(&binding.executor),
            (**execution_id).clone(),
            generation,
            admitted.and_then(|s| s.settings.timeout_ms),
            admitted.is_some_and(|s| s.settings.retry_on_fail),
            self.execution_deadline,
        )
        // Always fail closed if scope_provider is None — never fall back to root!
        .with_saved_child_scope(scope_provider, true);
        let mut wrapper = super::super::node_recovery_runtime::RecoverableNode::new(
            Arc::new(attempt),
            definition.config_digest(),
            policy,
            journals,
            None,
        );
        if let Some(admitted) = admitted {
            wrapper = wrapper.with_settings(admitted.clone(), Some(Arc::clone(execution_id)));
        }
        let schema = Self::http_child_schema(child, admitted);
        let question = FloorQuestion::of(
            self.tool_policy.as_ref(),
            FloorSubject::Http(definition.clone()),
            &child.types,
            admitted,
        );
        compile_gated_child(
            schema,
            definition.id(),
            HttpBranchNode {
                inner: Box::new(wrapper),
            },
            question,
            execution,
        )
    }

    fn db_child_scope_provider(
        &self,
        definition: &DbActionNodeDefinition,
        execution: &ParallelBranchExecution,
        ordinal: u32,
    ) -> Option<Arc<dyn SavedChildScopeProvider>> {
        let graph_step = execution.activation_step();
        self.saved_child_registrar
            .as_ref()
            .zip(self.root_source_identity.as_ref())
            .map(|(registrar, root_identity)| {
                Arc::new(RegisteredSavedChildScopeProvider::for_direct_fanout_child(
                    Arc::clone(registrar),
                    self.parent_scope_provider.clone(),
                    root_identity,
                    execution.is_map_item(),
                    execution.activation_node_id(),
                    definition.id(),
                    graph_step,
                    ordinal,
                    execution.activation_root_thread_id(),
                    execution.branch_thread_id(),
                    &definition.config_digest(),
                    vec![SavedChildPurpose::NestedDb],
                )) as Arc<dyn SavedChildScopeProvider>
            })
    }

    fn db_child_schema(child: &DbChild, admitted: Option<&AdmittedNodeSettings>) -> StateSchema {
        let mut channels = BTreeSet::from([
            "messages".to_owned(),
            "_pipeline_blocked".to_owned(),
            PIPELINE_NODE_EVENT_SCOPE_STATE_KEY.to_owned(),
            crate::agents::graph::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
        ]);
        channels.extend(child.node.input_keys().iter().cloned());
        channels.extend(child.node.output_keys().iter().cloned());
        let mut schema = StateSchema::new();
        for key in channels {
            let default = child
                .types
                .get(&key)
                .map_or(serde_json::Value::Null, |kind| typed_default(kind));
            schema
                .channels
                .insert(key.clone(), Channel::new(&key).with_default(default));
        }
        add_child_settings_channels(&mut schema, admitted);
        schema
    }

    /// 5e-4: a direct DB Action child (`Parallel` branch or `Map` worker).
    ///
    /// Every attempt runs behind [`RecoverableNode`] on the child's own thread
    /// (`p1:` / `m1:`), scoped to the child's visit, and binds a registered
    /// `scope_ref` (`SavedChildPurpose::NestedDb`, 0152). An uncertain Class C
    /// effect ends as `CHILD_EFFECT_UNKNOWN_CODE` inside [`DbBranchNode`],
    /// stopping ONLY this child while siblings continue.
    fn compile_db_branch(
        &self,
        child: &DbChild,
        execution: &ParallelBranchExecution,
    ) -> Result<CompiledGraph, GraphError> {
        let definition = &child.node;
        let admitted = self.node_settings.get(definition.id());
        let unavailable =
            |message: &str| GraphError::InvalidGraph(format!("graph.fanout.db_child: {message}"));
        let binding = self
            .db_action
            .as_ref()
            .ok_or_else(|| unavailable("the DB action runtime is unavailable"))?;
        let execution_id = self
            .execution_id
            .as_ref()
            .ok_or_else(|| unavailable("the execution identifier is unavailable"))?;
        let generation = self
            .execution_generation
            .ok_or_else(|| unavailable("the execution generation is unavailable"))?;
        let journals = execution
            .node_recovery()
            .ok_or_else(|| unavailable("the branch's node journal is unavailable"))?;
        let rule = binding
            .snapshot
            .resolve_for_node(definition)
            .map_err(|_| {
                unavailable("the DB node does not match its frozen rule, mode, or dialect")
            })?
            .clone();
        let binding_digest_bytes = rule.binding_digest_bytes().ok_or_else(|| {
            unavailable("the frozen DB action rule carries an invalid binding digest")
        })?;
        let target = crate::agents::sensitive_tools::database_target_text(&rule);
        let ordinal = u32::try_from(execution.branch_ordinal())
            .map_err(|_| unavailable("the DB child ordinal is out of bounds"))?;
        let item_count = u32::try_from(execution.family_size())
            .map_err(|_| unavailable("the DB child family size is out of bounds"))?;
        if item_count == 0 || ordinal >= item_count || execution.owned_node() != definition.id() {
            return Err(unavailable("the DB child scope is unproved"));
        }
        let scope_provider = self.db_child_scope_provider(definition, execution, ordinal);
        let policy = match admitted {
            Some(admitted) => admitted.settings.to_recovery_policy().map_err(|_| {
                unavailable("DB node settings could not compile to a recovery policy")
            })?,
            None => super::super::node_recovery::NodeRecoveryPolicy::default(),
        };
        let attempt = DbActionAttempt::new(
            definition.clone(),
            rule,
            binding_digest_bytes,
            child.types.clone(),
            Arc::clone(&binding.executor),
            Arc::clone(&binding.session_journal),
            (**execution_id).clone(),
            generation,
            admitted.and_then(|s| s.settings.timeout_ms),
            self.execution_deadline,
        )
        // Always fail closed if scope_provider is None — never fall back to root!
        .with_saved_child_scope(scope_provider, true);
        let mut wrapper = super::super::node_recovery_runtime::RecoverableNode::new(
            Arc::new(attempt),
            definition.config_digest(),
            policy,
            journals,
            None,
        );
        if let Some(admitted) = admitted {
            wrapper = wrapper.with_settings(admitted.clone(), Some(Arc::clone(execution_id)));
        }
        let schema = Self::db_child_schema(child, admitted);
        let question = FloorQuestion::of(
            self.tool_policy.as_ref(),
            FloorSubject::Db(definition.clone(), target),
            &child.types,
            admitted,
        );
        compile_gated_child(
            schema,
            definition.id(),
            DbBranchNode {
                inner: Box::new(wrapper),
            },
            question,
            execution,
        )
    }

    /// A direct Toolkit fixed Parallel branch: runs on its own child thread
    /// with visit-scoped recovery, strict channel schema, and no root events
    /// (so branch failures remain branch-scoped rather than killing the root).
    fn compile_toolkit_branch(
        &self,
        child: &ToolkitChild,
        execution: &ParallelBranchExecution,
    ) -> Result<CompiledGraph, GraphError> {
        let definition = &child.node;
        let admitted = self.node_settings.get(definition.id());
        let resolver = self.direct_tool.clone().ok_or_else(|| {
            GraphError::InvalidGraph(
                "the fixed Parallel Toolkit resolver is unavailable".to_owned(),
            )
        })?;
        let mut direct = DirectToolNode::new(definition.clone(), child.types.clone(), resolver)
            .with_events(None)
            .with_execution_deadline(self.execution_deadline);
        if let Some(authority) = execution.node_recovery() {
            direct = direct.with_node_recovery(authority);
        }
        if let Some(admitted) = admitted {
            direct = direct.with_settings(admitted.clone(), self.execution_id.clone());
        }
        let mut channels = BTreeSet::from([
            "messages".to_owned(),
            DIRECT_TOOL_RESUME_STATE_KEY.to_owned(),
            "_pipeline_blocked".to_owned(),
            PIPELINE_NODE_EVENT_SCOPE_STATE_KEY.to_owned(),
            crate::agents::graph::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
        ]);
        channels.extend(child.read_keys());
        channels.extend(
            definition
                .output_keys()
                .iter()
                .filter(|key| key.as_str() != "messages")
                .cloned(),
        );
        let mut schema = StateSchema::new();
        for key in channels {
            if key == DIRECT_TOOL_RESUME_STATE_KEY {
                schema.channels.insert(key.clone(), Channel::new(&key));
            } else if admitted.is_some()
                && key != "messages"
                && definition.output_keys().contains(&key)
            {
                let default = child
                    .types
                    .get(&key)
                    .map(String::as_str)
                    .or_else(|| super::super::direct_tool::builtin_state_type(&key))
                    .map_or(serde_json::Value::Null, typed_default);
                schema
                    .channels
                    .insert(key.clone(), Channel::new(&key).with_default(default));
            } else {
                schema.channels.insert(key.clone(), Channel::new(&key));
            }
        }
        add_child_settings_channels(&mut schema, admitted);
        schema
            .channels
            .insert("messages".to_owned(), Channel::list("messages"));
        StateGraph::new(schema)
            .add_node(execution.wrap_node(direct))
            .add_edge(START, definition.id())
            .add_edge(definition.id(), END)
            .compile()
            .map(|graph| {
                graph
                    .with_checkpointer_arc(execution.checkpointer())
                    .with_max_concurrency(1)
                    .with_strict_channels()
            })
    }

    fn definition(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
    ) -> Result<&OwnedBranch, GraphError> {
        self.owned
            .get(branch.id())
            .filter(|node| node.id() == branch.node())
            .ok_or_else(|| {
                GraphError::InvalidGraph(
                    "the fixed Parallel branch definition was not admitted".to_owned(),
                )
            })
    }
}

#[async_trait]
impl ParallelBranchGraphFactory for CompilerParallelBranches {
    fn delegated_credential(&self, server_url: &str) -> bool {
        self.delegated_servers.contains(server_url)
    }

    fn validate_branch(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
    ) -> Result<(), GraphError> {
        self.owned_definition_digest(branch).map(|_| ())
    }

    /// R3: an Agent or inline LLM child has an admitted family; a State
    /// Modifier, Code, or HTTP child has none. An unknown branch is treated as
    /// owning one, so its missing family is refused.
    fn requires_application_family(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
    ) -> bool {
        !matches!(
            self.definition(branch),
            Ok(OwnedBranch::StateModifier(_)
                | OwnedBranch::Code(_)
                | OwnedBranch::Http(_)
                | OwnedBranch::Db(_)
                | OwnedBranch::Toolkit(_))
        )
    }

    /// W3-2 (D3): a child with Code counts its Code nodes' time; a child
    /// without Code is not admitted here (it has no Code time to bound).
    fn admit_activation(
        &self,
        branches: &[crate::agents::graph::ParallelBranchDefinition],
        concurrency: u32,
        node_id: &str,
    ) -> Result<Option<CodeFanoutDemandGuard>, GraphError> {
        let Some(code) = &self.code else {
            return Ok(None);
        };
        let children = branches
            .iter()
            .filter_map(|branch| match self.owned.get(branch.id()) {
                Some(OwnedBranch::Code(child)) => {
                    Some(vec![(child.node.language(), child.node.platform_client())])
                }
                // Q2: a saved pipeline child's Code time is the sum over its
                // Code nodes, each once; a Router loop is guarded per attempt.
                Some(OwnedBranch::Agent(node)) => self.saved_code.get(node.id()).cloned(),
                _ => None,
            })
            .collect::<Vec<_>>();
        if children.is_empty() {
            return Ok(None);
        }
        code.admit_fanout(&FanoutCodeAdmission {
            node_id,
            children,
            concurrency,
            run_budget: Some(&self.run_budget),
        })
        .map_err(|_| crate::agents::graph::parallel::fanout_deadline_refusal())
    }

    fn owned_definition_digest(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
    ) -> Result<[u8; 32], GraphError> {
        let fold_settings = |node_id: &str, base: [u8; 32]| {
            let Some(admitted) = self.node_settings.get(node_id) else {
                return base;
            };
            let map = BTreeMap::from([(node_id.to_owned(), admitted.settings.clone())]);
            bind_digest(base, settings_digest(&map))
        };
        let declared = match self.definition(branch)? {
            OwnedBranch::Agent(node) => node,
            OwnedBranch::Llm(node) => {
                let mut digest = digest::Context::new(&digest::SHA256);
                digest.update(b"elitea.graph.parallel.owned-llm.v1\0");
                digest.update(&node.config_digest());
                let mut result = [0; 32];
                result.copy_from_slice(digest.finish().as_ref());
                return Ok(fold_settings(node.id(), result));
            }
            // The Map worker digest main binds into every item id.
            OwnedBranch::StateModifier(node) => {
                return Ok(fold_settings(node.id(), node.config_digest()));
            }
            OwnedBranch::Code(child) => {
                let mut digest = digest::Context::new(&digest::SHA256);
                digest.update(b"elitea.graph.fanout.owned-code.v1\0");
                digest.update(&child.node.validated_digest());
                let mut result = [0; 32];
                result.copy_from_slice(digest.finish().as_ref());
                return Ok(fold_settings(child.node.id(), result));
            }
            OwnedBranch::Http(child) => {
                let mut digest = digest::Context::new(&digest::SHA256);
                digest.update(b"elitea.graph.fanout.owned-http.v1\0");
                digest.update(&child.node.config_digest());
                let mut result = [0; 32];
                result.copy_from_slice(digest.finish().as_ref());
                return Ok(fold_settings(child.node.id(), result));
            }
            OwnedBranch::Db(child) => {
                let mut digest = digest::Context::new(&digest::SHA256);
                digest.update(b"elitea.graph.fanout.owned-db.v1\0");
                digest.update(&child.node.config_digest());
                let mut result = [0; 32];
                result.copy_from_slice(digest.finish().as_ref());
                return Ok(fold_settings(child.node.id(), result));
            }
            OwnedBranch::Toolkit(child) => {
                let mut digest = digest::Context::new(&digest::SHA256);
                digest.update(b"elitea.graph.fanout.owned-toolkit.v1\0");
                digest.update(&child.node.config_digest());
                let mut result = [0; 32];
                result.copy_from_slice(digest.finish().as_ref());
                return Ok(fold_settings(child.node.id(), result));
            }
        };
        let participant = self
            .resolver()?
            .fixed_parallel_definition_digest(declared.id())
            .map_err(|_| {
                GraphError::InvalidGraph(
                    "the fixed Parallel saved participant fingerprint is unproved".to_owned(),
                )
            })?;
        if participant == [0; 32] {
            return Err(GraphError::InvalidGraph(
                "the fixed Parallel saved participant fingerprint is missing".to_owned(),
            ));
        }
        let mut digest = digest::Context::new(&digest::SHA256);
        digest.update(b"elitea.graph.parallel.owned-agent.v1\0");
        digest.update(&declared.config_digest());
        digest.update(&participant);
        let mut result = [0; 32];
        result.copy_from_slice(digest.finish().as_ref());
        Ok(result)
    }

    fn project_input(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
        parent: &State,
    ) -> Result<State, GraphError> {
        let stripped;
        let parent_view =
            if parent.contains_key(elitea_agent_runtime::graph::node_settings::NODE_ERRORS_KEY) {
                stripped = parent
                    .iter()
                    .filter(|(key, _)| {
                        key.as_str() != elitea_agent_runtime::graph::node_settings::NODE_ERRORS_KEY
                    })
                    .map(|(key, value)| (key.clone(), value.clone()))
                    .collect::<State>();
                &stripped
            } else {
                parent
            };
        match self.definition(branch)? {
            OwnedBranch::Agent(node) => node.freeze_parallel_input(parent_view),
            OwnedBranch::Llm(node) => {
                let mut input = node.freeze_parallel_input(parent_view)?;
                let visit = llm_child_visit(branch.id(), node.id(), &input)?;
                input.insert(
                    crate::agents::graph::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
                    serde_json::Value::String(visit),
                );
                Ok(input)
            }
            // A State Modifier reads its declared inputs directly.
            OwnedBranch::StateModifier(node) => node
                .input_keys()
                .iter()
                .map(|key| {
                    parent_view
                        .get(key)
                        .map(|value| (key.clone(), value.clone()))
                        .ok_or_else(|| {
                            GraphError::InvalidGraph(
                                "a Map State Modifier input is missing from its item".to_owned(),
                            )
                        })
                })
                .collect(),
            // A Code child reads its declared inputs too, and carries its own
            // journal visit (W3-2): its thread is not the run root.
            OwnedBranch::Code(child) => {
                let node = &child.node;
                // R1: all-input semantics take what is present, as at the
                // root ("missing approved values are allowed"); declared
                // inputs must all be there.
                let reads_all = child.reads_all();
                let mut input = child
                    .read_keys()
                    .into_iter()
                    .filter_map(|key| match parent_view.get(&key) {
                        Some(value) => Some(Ok((key, value.clone()))),
                        None if reads_all => None,
                        None => Some(Err(GraphError::InvalidGraph(
                            "a Code child input is missing from its parent".to_owned(),
                        ))),
                    })
                    .collect::<Result<State, _>>()?;
                let visit = super::super::fanout_code_child::code_child_visit(
                    branch.id(),
                    node.id(),
                    &input,
                )?;
                input.insert(
                    crate::agents::graph::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
                    serde_json::Value::String(visit),
                );
                Ok(input)
            }
            // 5d-3: an HTTP child reads its referenced state keys from `parent_view`
            // (with `node_errors` stripped for C4 isolation) and carries its own
            // visit-scoped journal identity so per-child recovery stays isolated.
            OwnedBranch::Http(child) => project_visit_child_input(
                branch.id(),
                child.node.id(),
                child.node.input_keys().iter().map(String::as_str),
                parent_view,
                http_child_visit,
            ),
            // 5e-4: a DB child reads its referenced state keys from `parent_view`
            // (with `node_errors` stripped for C4 isolation) and carries its own
            // visit-scoped journal identity so per-child recovery stays isolated.
            OwnedBranch::Db(child) => project_visit_child_input(
                branch.id(),
                child.node.id(),
                child.node.input_keys().iter().map(String::as_str),
                parent_view,
                db_child_visit,
            ),
            OwnedBranch::Toolkit(child) => {
                let read_keys = child.read_keys();
                project_visit_child_input(
                    branch.id(),
                    child.node.id(),
                    read_keys.iter().map(String::as_str),
                    parent_view,
                    toolkit_child_visit,
                )
            }
        }
    }

    #[allow(
        clippy::too_many_lines,
        reason = "Keep branch dispatch, event/scope rebinding, checkpointer setup, and strict channel schema together."
    )]
    fn compile_branch(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
        execution: ParallelBranchExecution,
    ) -> Result<CompiledGraph, GraphError> {
        let definition = match self.definition(branch)? {
            OwnedBranch::Agent(node) => node.clone(),
            OwnedBranch::Llm(node) => return self.compile_llm_branch(node, &execution),
            OwnedBranch::StateModifier(node) => return self.compile_item(node, &execution),
            OwnedBranch::Code(child) => return self.compile_code_branch(child, &execution),
            OwnedBranch::Http(child) => return self.compile_http_branch(child, &execution),
            OwnedBranch::Db(child) => return self.compile_db_branch(child, &execution),
            OwnedBranch::Toolkit(child) => return self.compile_toolkit_branch(child, &execution),
        };
        let mut failure_events = None;
        let resolver = match self.events.as_ref() {
            Some(events) => {
                let parent = super::super::node_events::PipelineNodeEventScope::from_state(
                    execution.parent_event_scope_value(),
                )
                .map_err(|_| {
                    GraphError::InvalidGraph(
                        "the fixed Parallel parent event scope is invalid".to_owned(),
                    )
                })?;
                let events = events
                    .for_parallel_branch(&execution, parent)
                    .map_err(|_| {
                        GraphError::InvalidGraph(
                            "the fixed Parallel event branch is unproved".to_owned(),
                        )
                    })?;
                // A branch's typed refusal reaches the run's terminal (RECOVERY_REFUSED).
                failure_events = Some(events.clone());
                self.resolver()?.for_parallel_events(events).map_err(|_| {
                    GraphError::InvalidGraph(
                        "the fixed Parallel event resolver is unavailable".to_owned(),
                    )
                })?
            }
            None => Arc::clone(self.resolver()?),
        };
        let resolver = branch_journal_resolver(
            &execution,
            resolver,
            self.saved_child_registrar.as_ref(),
            self.root_source_identity.as_ref(),
            self.parent_scope_provider.as_ref(),
        );
        // A continued authored `after` pause re-arms only its proven checkpoint.
        let checkpointer = if execution.static_after_checkpoints().is_empty() {
            execution.checkpointer()
        } else {
            Arc::new(super::super::static_pause::StaticResumeCheckpointer::new(
                execution.checkpointer(),
                execution.static_after_checkpoints().clone(),
            ))
        };
        let frontier = Arc::clone(&checkpointer);
        let child_has_fanout = self.composition_definitions.as_ref().is_some_and(|defs| {
            let path = definition.id();
            let descendants = format!("{path}/");
            defs.iter().any(|(key, def)| {
                (key == path || key.starts_with(&descendants)) && def.has_fanout_nodes()
            })
        });
        let node = if child_has_fanout {
            let parent = execution.parallel_authority().ok_or_else(|| {
                GraphError::InvalidGraph(
                    "the nested fan-out checkpoint authority is unavailable".to_owned(),
                )
            })?;
            ApplicationNode::new_in_fanout(
                definition.clone(),
                self.state_types.clone(),
                resolver.as_ref(),
                checkpointer,
                ChildFanout {
                    binding: Arc::clone(&self.binding),
                    parent,
                },
            )
        } else {
            ApplicationNode::new(
                definition.clone(),
                self.state_types.clone(),
                resolver.as_ref(),
                checkpointer,
            )
        }
        .map_err(|_| {
            GraphError::InvalidGraph(
                "the fixed Parallel Agent participant is unavailable".to_owned(),
            )
        })?
        .with_parallel_inputs()
        .with_failure_events(failure_events);
        let mut channels = BTreeSet::from([
            "input".to_owned(),
            "messages".to_owned(),
            "session_id".to_owned(),
            "_pipeline_blocked".to_owned(),
            APPLICATION_TASK_STATE_KEY.to_owned(),
            APPLICATION_MESSAGES_STATE_KEY.to_owned(),
            APPLICATION_RESULT_STATE_KEY.to_owned(),
            super::super::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
            super::super::application::APPLICATION_INPUT_ORIGIN_STATE_KEY.to_owned(),
            super::super::model_prompt::TURN_ATTACHMENTS_STATE_KEY.to_owned(),
            super::super::model_prompt::INPUT_ORIGIN_STATE_KEY.to_owned(),
            super::super::application::PARALLEL_AGENT_INPUTS_STATE_KEY.to_owned(),
            HITL_RESUME_STATE_KEY.to_owned(),
            DIRECT_TOOL_RESUME_STATE_KEY.to_owned(),
            LLM_TOOL_RESUME_STATE_KEY.to_owned(),
            "hitl_decisions".to_owned(),
            PIPELINE_NODE_EVENT_SCOPE_STATE_KEY.to_owned(),
            super::super::static_pause::STATIC_AFTER_CHECKPOINTS_STATE_KEY.to_owned(),
            super::super::static_pause::STATIC_TEXT_RESUME_STATE_KEY.to_owned(),
        ]);
        channels.extend(definition.input_keys().iter().cloned());
        channels.extend(definition.output_keys().iter().cloned());
        channels.extend(definition.variable_channels());
        let mut schema = StateSchema::new();
        for channel in channels {
            schema
                .channels
                .insert(channel.clone(), Channel::new(&channel));
        }
        schema
            .channels
            .insert("messages".to_owned(), Channel::list("messages"));
        StateGraph::new(schema)
            .add_node(execution.wrap_node(BranchFrontierNode {
                node: Box::new(node),
                checkpointer: frontier,
                parallel_binding: Some(Arc::clone(&self.binding)),
            }))
            .add_edge(START, definition.id())
            .add_edge(definition.id(), END)
            .compile()
            .map(|graph| {
                graph
                    .with_checkpointer_arc(execution.checkpointer())
                    .with_max_concurrency(1)
                    .with_strict_channels()
            })
    }

    fn project_result(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
        state: &State,
    ) -> Result<ParallelBranchTerminal, GraphError> {
        crate::agents::graph::parallel::validate_state(state)?;
        if state.get("_pipeline_blocked").is_some_and(|blocked| {
            blocked.as_bool() == Some(true)
                || blocked.as_str().is_some_and(|message| !message.is_empty())
        }) {
            return Ok(ParallelBranchTerminal::Blocked);
        }
        let definition = self.definition(branch)?;
        let is_toolkit = matches!(definition, OwnedBranch::Toolkit(_));
        let mut outputs = serde_json::Map::new();
        for key in definition
            .output_keys()
            .iter()
            .filter(|key| key.as_str() != "messages")
        {
            let value = state.get(key).ok_or_else(|| {
                GraphError::SerializationError(
                    "a fixed Parallel declared output is missing".to_owned(),
                )
            })?;
            if let Some(kind) = self.state_types.get(key).map(String::as_str).or_else(|| {
                is_toolkit
                    .then(|| super::super::direct_tool::builtin_state_type(key))
                    .flatten()
            }) && !state_value_matches(kind, value)
            {
                return Err(GraphError::SerializationError(
                    "a fixed Parallel declared output has the wrong type".to_owned(),
                ));
            }
            outputs.insert(key.clone(), value.clone());
        }
        Ok(ParallelBranchTerminal::Completed(outputs))
    }

    fn pause_cards(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
        pause: &ParallelBranchPause,
    ) -> Result<Vec<ParallelPauseCard>, GraphError> {
        if !self.under_floor()
            && matches!(
                self.definition(branch)?,
                OwnedBranch::Code(_) | OwnedBranch::Http(_) | OwnedBranch::Db(_)
            )
        {
            // Without the discovery floor a Code, HTTP, or DB child never pauses: an
            // attempt that needs an operator ends typed in its visit-scoped journal
            // (W3-2, 5d-3, 5e-4).
            return Err(GraphError::InvalidGraph(
                "a Code, HTTP, or DB child has no pause card".to_owned(),
            ));
        }
        if let Some(nested) = super::super::parallel_cards::nested_fanout_cards(pause) {
            return Ok(nested
                .into_iter()
                .map(|card| ParallelPauseCard {
                    interrupt_id: card.interrupt_id,
                    tool_call_id: String::new(),
                })
                .collect());
        }
        Ok(vec![super::super::parallel_cards::child_card(pause)?.card])
    }

    async fn resume_input(
        &self,
        branch: &crate::agents::graph::ParallelBranchDefinition,
        pause: &ParallelBranchPause,
        decisions: &[ParallelDecision],
    ) -> Result<State, GraphError> {
        if super::super::parallel_cards::is_nested_fanout_pause(pause) {
            if !super::super::parallel_cards::is_nested_fanout_tool_pause(pause) {
                return Ok(State::new());
            }
            let OwnedBranch::Agent(definition) = self.definition(branch)? else {
                return Err(parallel_decision_refused(
                    "a nested fan-out tool pause requires an Agent branch",
                ));
            };
            let participant = self
                .resolver()?
                .resolve_node(
                    definition.id(),
                    definition.selection(),
                    Arc::clone(&pause.checkpointer),
                )
                .map_err(|_| {
                    GraphError::InvalidGraph(
                        "the fixed Parallel Agent participant is unavailable".to_owned(),
                    )
                })?;
            let crate::agents::graph::application::ResolvedApplicationParticipant::ScopedAgent {
                scope,
                ..
            } = &participant
            else {
                return Err(parallel_decision_refused(
                    "the member's Agent is not a scoped Agent",
                ));
            };
            let (application_call_id, routes) =
                super::super::parallel_cards::nested_fanout_tool_routes(pause)?;
            let session = self
                .root_session
                .as_ref()
                .ok_or_else(|| parallel_decision_refused("the run's root session is unavailable"))?
                .root_session()
                .await?;
            let events = session.events().all();
            scope
                .applications
                .install_scope_member_fanout_wake(&events, &application_call_id, &routes)
                .await
                .map_err(|error| {
                    parallel_decision_refused(&format!(
                        "the member's fan-out wake could not be installed ({})",
                        error
                            .cause()
                            .map_or("invalid_configuration", |cause| cause.code())
                    ))
                })?;
            return Ok(crate::agents::graph::resume::PipelineResume::empty().into_state());
        }
        let definition = match self.definition(branch)? {
            OwnedBranch::Agent(definition) => definition,
            OwnedBranch::Code(_) | OwnedBranch::Http(_) | OwnedBranch::Db(_)
                if !self.under_floor() =>
            {
                return Err(GraphError::InvalidGraph(
                    "a Code, HTTP, or DB child has no pause to resume".to_owned(),
                ));
            }
            // An LLM or Toolkit branch's pause, and the floor's question before a Code,
            // HTTP or DB child, is its own node's card: no authored catalog.
            OwnedBranch::Llm(_)
            | OwnedBranch::StateModifier(_)
            | OwnedBranch::Toolkit(_)
            | OwnedBranch::Code(_)
            | OwnedBranch::Http(_)
            | OwnedBranch::Db(_) => {
                return super::super::parallel_cards::child_resume(pause, None, None, decisions)
                    .await;
            }
        };
        if super::super::parallel_cards::is_application_member_pause(pause) {
            return self.resume_agent_member(definition, pause, decisions).await;
        }
        // The child participant's own authored pause catalog proves a static
        // pause; it is resolved from frozen saved versions, not from state.
        // By node, as the branch's own run resolves it: a fixed Parallel's
        // participants are scoped per owned node, not by alias.
        let participant = self
            .resolver()?
            .resolve_node(
                definition.id(),
                definition.selection(),
                Arc::clone(&pause.checkpointer),
            )
            .map_err(|_| {
                GraphError::InvalidGraph(
                    "the fixed Parallel Agent participant is unavailable".to_owned(),
                )
            })?;
        let (catalog, printer_catalog) = match &participant {
            crate::agents::graph::application::ResolvedApplicationParticipant::Pipeline {
                static_pauses,
                printer_pauses,
                ..
            } => (Some(static_pauses), Some(printer_pauses)),
            _ => (None, None),
        };
        super::super::parallel_cards::child_resume(pause, catalog, printer_catalog, decisions).await
    }
}

/// A one-node child graph whose node asks first when the discovery floor says
/// so. Only a child that asks has the channel its decided question resumes
/// through.
fn compile_gated_child<N: Node + 'static>(
    mut schema: StateSchema,
    id: &str,
    node: N,
    question: Option<FloorQuestion>,
    execution: &ParallelBranchExecution,
) -> Result<CompiledGraph, GraphError> {
    if question.is_some() {
        schema.channels.insert(
            DIRECT_TOOL_RESUME_STATE_KEY.to_owned(),
            Channel::new(DIRECT_TOOL_RESUME_STATE_KEY),
        );
    }
    StateGraph::new(schema)
        .add_node(execution.wrap_node(FloorGateNode::new(node, question)))
        .add_edge(START, id)
        .add_edge(id, END)
        .compile()
        .map(|graph| {
            graph
                .with_checkpointer_arc(execution.checkpointer())
                .with_max_concurrency(1)
                .with_strict_channels()
        })
}

/// 5b-5: isolated per-child-thread channels for `node_errors` and `execute_once`.
fn add_child_settings_channels(schema: &mut StateSchema, admitted: Option<&AdmittedNodeSettings>) {
    let Some(admitted) = admitted else {
        return;
    };
    if admitted.settings.uses_node_errors() {
        schema.channels.insert(
            NODE_ERRORS_KEY.to_owned(),
            Channel::new(NODE_ERRORS_KEY)
                .with_default(serde_json::json!([]))
                .with_reducer(StateReducer::Append.channel_reducer(NODE_ERRORS_KEY)),
        );
    }
    if admitted.settings.execute_once {
        schema.channels.insert(
            EXECUTED_ONCE_KEY.to_owned(),
            Channel::new(EXECUTED_ONCE_KEY),
        );
    }
}

/// The empty value of a declared state type, as the Map worker schema seeds it.
fn typed_default(kind: &str) -> serde_json::Value {
    match kind {
        "str" => serde_json::Value::String(String::new()),
        "list" => serde_json::json!([]),
        "dict" => serde_json::json!({}),
        "int" | "float" => serde_json::json!(0),
        "bool" => serde_json::Value::Bool(false),
        _ => serde_json::Value::Null,
    }
}

/// FU-248: an Agent member's child threads belong to its branch's family, so
/// the saved pipeline it runs journals its effectful direct nodes through it.
///
/// W3-2b + 5d-3: the saved pipeline or scoped Agent the member runs also binds
/// its owner scope for Code (`SavedCodeFanoutMember`) and HTTP (`NestedHttp`, 0152).
fn branch_journal_resolver(
    execution: &ParallelBranchExecution,
    resolver: Arc<dyn PipelineApplicationResolver>,
    registrar: Option<&Arc<dyn SavedChildScopeRegistrar>>,
    root_identity: Option<&Arc<SavedChildRootIdentity>>,
    parent_scope: Option<&Arc<dyn SavedChildScopeProvider>>,
) -> Arc<dyn PipelineApplicationResolver> {
    let resolver = execution
        .node_recovery()
        .and_then(|journals| resolver.for_branch_journals(journals))
        .unwrap_or(resolver);
    let resolver = execution
        .tool_pipelines()
        .and_then(|admission| resolver.for_tool_pipelines(admission))
        .unwrap_or(resolver);
    let resolver = crate::agents::pipeline::saved_code_child::SavedCodeFanoutMember::of(execution)
        .and_then(|member| resolver.for_saved_code_member(&member))
        .unwrap_or(resolver);
    match (registrar, root_identity) {
        (Some(registrar), Some(root_identity)) => resolver
            .for_saved_http_member(execution, registrar, root_identity, parent_scope)
            .unwrap_or(resolver),
        _ => resolver,
    }
}

/// 5d-3: the journal visit of an HTTP child: its branch key, its node, and its
/// frozen input, so every item of a Map and every branch of a Parallel has its
/// own visit-scoped recovery identity.
fn http_child_visit(branch_id: &str, node_id: &str, input: &State) -> Result<String, GraphError> {
    let ordered = input.iter().collect::<BTreeMap<_, _>>();
    let bytes = serde_json::to_vec(&ordered).map_err(|_| {
        GraphError::SerializationError("an HTTP child input is not serializable".to_owned())
    })?;
    let mut hash = digest::Context::new(&digest::SHA256);
    hash.update(b"elitea.graph.fanout.http-child-visit.v1\0");
    for field in [branch_id.as_bytes(), node_id.as_bytes(), &bytes] {
        hash.update(&u64::try_from(field.len()).unwrap_or(u64::MAX).to_be_bytes());
        hash.update(field);
    }
    Ok(crate::sandbox::code_recovery::hex(hash.finish().as_ref()))
}

const HTTP_CHILD_EFFECT_UNKNOWN_MESSAGE: &str = "The HTTP Request child was interrupted after it may have started, and its effect could not be proven. It was not run again.";

/// 5d-3: isolates an uncertain HTTP Request child effect (`CHILD_EFFECT_UNKNOWN_CODE`)
/// as a typed child `NodeExecutionFailed` with its `support_ref`, stopping ONLY
/// this child while siblings continue.
pub(super) struct HttpBranchNode {
    pub(super) inner: Box<dyn Node>,
}

#[async_trait]
impl Node for HttpBranchNode {
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn description(&self) -> &str {
        self.inner.description()
    }

    fn capabilities(&self) -> adk_rust::AgentCapabilities {
        self.inner.capabilities()
    }

    fn validate(&self) -> Result<(), GraphError> {
        self.inner.validate()
    }

    fn validate_against(&self, parent: &StateSchema) -> Result<(), GraphError> {
        self.inner.validate_against(parent)
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        let result = self.inner.execute(context).await;
        if matches!(&result, Err(GraphError::Other(code))
            if code == super::super::node_recovery_runtime::CHILD_EFFECT_UNKNOWN_CODE)
        {
            elitea_faults::fault!(
                tracing::Level::WARN,
                code = elitea_faults::codes::PIPELINE_NODE_RECOVERY_CHILD_EFFECT_UNKNOWN,
                event = "http_child_effect_unknown",
                node_id = self.inner.name(),
                support_ref = elitea_agent_runtime::graph::fanout::plan::support_ref_for(
                    &context.config.thread_id
                )
            );
            return Err(GraphError::NodeExecutionFailed {
                node: self.inner.name().to_owned(),
                message: format!(
                    "{}: {HTTP_CHILD_EFFECT_UNKNOWN_MESSAGE}",
                    super::super::node_recovery_runtime::CHILD_EFFECT_UNKNOWN_CODE
                ),
            });
        }
        result
    }
}

/// 5e-4: the journal visit of a DB child: its branch key, its node, and its
/// frozen input, so every item of a Map and every branch of a Parallel has its
/// own visit-scoped recovery identity.
fn db_child_visit(branch_id: &str, node_id: &str, input: &State) -> Result<String, GraphError> {
    let ordered = input.iter().collect::<BTreeMap<_, _>>();
    let bytes = serde_json::to_vec(&ordered).map_err(|_| {
        GraphError::SerializationError("a DB child input is not serializable".to_owned())
    })?;
    let mut hash = digest::Context::new(&digest::SHA256);
    hash.update(b"elitea.graph.fanout.db-child-visit.v1\0");
    for field in [branch_id.as_bytes(), node_id.as_bytes(), &bytes] {
        hash.update(&u64::try_from(field.len()).unwrap_or(u64::MAX).to_be_bytes());
        hash.update(field);
    }
    Ok(crate::sandbox::code_recovery::hex(hash.finish().as_ref()))
}

fn project_visit_child_input<'a>(
    branch_id: &str,
    node_id: &str,
    keys: impl IntoIterator<Item = &'a str>,
    parent_view: &State,
    visit_fn: fn(&str, &str, &State) -> Result<String, GraphError>,
) -> Result<State, GraphError> {
    let mut input = State::new();
    for key in keys {
        if let Some(value) = parent_view.get(key) {
            input.insert(key.to_owned(), value.clone());
        }
    }
    let visit = visit_fn(branch_id, node_id, &input)?;
    input.insert(
        crate::agents::graph::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
        serde_json::Value::String(visit),
    );
    Ok(input)
}

fn toolkit_child_visit(
    branch_id: &str,
    node_id: &str,
    input: &State,
) -> Result<String, GraphError> {
    let ordered = input.iter().collect::<BTreeMap<_, _>>();
    let bytes = serde_json::to_vec(&ordered).map_err(|_| {
        GraphError::SerializationError("a Toolkit child input is not serializable".to_owned())
    })?;
    let mut hash = digest::Context::new(&digest::SHA256);
    hash.update(b"elitea.graph.fanout.toolkit-child-visit.v1\0");
    for field in [branch_id.as_bytes(), node_id.as_bytes(), &bytes] {
        hash.update(&u64::try_from(field.len()).unwrap_or(u64::MAX).to_be_bytes());
        hash.update(field);
    }
    Ok(crate::sandbox::code_recovery::hex(hash.finish().as_ref()))
}

const DB_CHILD_EFFECT_UNKNOWN_MESSAGE: &str = "The DB child was interrupted after its write transaction may have started, and its effect could not be proven. It was not run again.";

/// 5e-4: isolates an uncertain DB child effect (`CHILD_EFFECT_UNKNOWN_CODE`)
/// as a typed child `NodeExecutionFailed` with its `support_ref`, stopping ONLY
/// this child while sibling branches/items continue.
pub(super) struct DbBranchNode {
    pub(super) inner: Box<dyn Node>,
}

#[async_trait]
impl Node for DbBranchNode {
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn description(&self) -> &str {
        self.inner.description()
    }

    fn capabilities(&self) -> adk_rust::AgentCapabilities {
        self.inner.capabilities()
    }

    fn validate(&self) -> Result<(), GraphError> {
        self.inner.validate()
    }

    fn validate_against(&self, parent: &StateSchema) -> Result<(), GraphError> {
        self.inner.validate_against(parent)
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        let result = self.inner.execute(context).await;
        if matches!(&result, Err(GraphError::Other(code))
            if code == super::super::node_recovery_runtime::CHILD_EFFECT_UNKNOWN_CODE)
        {
            elitea_faults::fault!(
                tracing::Level::WARN,
                code = elitea_faults::codes::PIPELINE_NODE_RECOVERY_CHILD_EFFECT_UNKNOWN,
                event = "db_child_effect_unknown",
                node_id = self.inner.name(),
                support_ref = elitea_agent_runtime::graph::fanout::plan::support_ref_for(
                    &context.config.thread_id
                )
            );
            return Err(GraphError::NodeExecutionFailed {
                node: self.inner.name().to_owned(),
                message: format!(
                    "{}: {DB_CHILD_EFFECT_UNKNOWN_MESSAGE}",
                    super::super::node_recovery_runtime::CHILD_EFFECT_UNKNOWN_CODE
                ),
            });
        }
        result
    }
}

/// A scoped Agent call proves itself against its own thread's frontier (the
/// graph-call receipt, `prepare_graph_call`). A fresh branch child has saved
/// nothing yet, so save the frontier the call is admitted at before the node
/// runs, as the root graph does for its entry (`with_initial_checkpoint`).
struct BranchFrontierNode {
    node: Box<dyn Node>,
    checkpointer: Arc<dyn Checkpointer>,
    parallel_binding: Option<Arc<ParallelCompilerBinding>>,
}

#[async_trait]
impl Node for BranchFrontierNode {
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

    fn validate_against(&self, parent: &StateSchema) -> Result<(), GraphError> {
        self.node.validate_against(parent)
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        let thread = &context.config.thread_id;
        if self.checkpointer.load(thread).await?.is_none() {
            let frontier = Checkpoint::new(
                thread,
                context.state.clone(),
                context.step,
                vec![self.node.name().to_owned()],
            );
            self.checkpointer.save(&frontier).await?;
        }
        match &self.parallel_binding {
            Some(binding) => {
                MEMBER_PARALLEL_BINDING
                    .scope(Arc::clone(binding), self.node.execute(context))
                    .await
            }
            None => self.node.execute(context).await,
        }
    }
}

fn parallel_decision_refused(reason: &str) -> GraphError {
    GraphError::NodeExecutionFailed {
        node: "parallel".to_owned(),
        message: format!("graph.parallel.decision_refused: {reason}"),
    }
}

#[cfg(test)]
#[path = "parallel_compiler_tests.rs"]
mod tests;

#[cfg(test)]
#[path = "parallel_cards_tests.rs"]
mod card_tests;

#[cfg(test)]
#[path = "parallel_compiler_map_tests.rs"]
mod map_tests;

#[cfg(test)]
#[path = "parallel_compiler_map_agent_tests.rs"]
mod map_agent_tests;
