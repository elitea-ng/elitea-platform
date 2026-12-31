//! Bounded stored-pipeline document admission and ADK graph compilation.
//!
//! Node families are admitted only after their bounded business contract is
//! implemented. Unsupported Python branches still fail before graph or
//! credential construction.

#![allow(dead_code)] // Production pipeline assembly remains capability-gated.

#[path = "node_recovery_definition.rs"]
mod recovery_definition;
#[path = "node_settings_definition.rs"]
mod settings_definition;
pub(crate) use settings_definition::{AdmittedNodeFamily, AdmittedNodeSettings};

use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::fmt;
use std::sync::Arc;

use super::code::CodeNodeDefinition;
use super::code_runtime::{CodeNode, CodeSandboxRuntime};
use adk_rust::graph::{
    Channel, Checkpoint, Checkpointer, CompiledGraph, END, Edge, EdgeTarget, GraphAgent,
    GraphAgentBuilder, GraphError, Node, NodeContext, NodeOutput, Reducer, START, State,
    StateGraph, StateSchema,
};
use adk_rust::{Event, InvocationContext, Part};
use async_trait::async_trait;
use ring::digest;
use serde::Deserialize;
use serde::de::{Deserializer, SeqAccess, Visitor};
use serde_json::json;
use thiserror::Error;

use super::aggregate::{AggregateNode, AggregateNodeDefinition};
use super::application::{
    APPLICATION_MESSAGES_STATE_KEY, APPLICATION_RESULT_STATE_KEY, APPLICATION_TASK_STATE_KEY,
    APPLICATION_VISIT_STATE_KEY, ApplicationConfigurationError, ApplicationNode,
    ApplicationNodeDefinition, PipelineApplicationResolver, PipelineApplicationSelection,
};
use super::data_shaping::ShapingConfigurationError;
use super::db_action::{
    DbActionConfigurationError, DbActionFrozenSnapshotV1, DbActionNodeDefinition,
};
use super::db_action_runtime::{
    DbActionAttempt, DbActionCommittedProjector, DbSessionJournal, PipelineDbActionExecutor,
};
use super::decision::{DecisionConfigurationError, DecisionNode, DecisionNodeDefinition};
use super::direct_tool::{
    DIRECT_TOOL_RESUME_STATE_KEY, DirectToolConfigurationError, DirectToolInputMapping,
    DirectToolNode, DirectToolNodeDefinition, DirectToolSelection, PipelineDirectToolResolver,
};
use super::floor_gate::{FloorGateNode, FloorQuestion, FloorSubject};
use super::hitl::{HITL_RESUME_STATE_KEY, HitlConfigurationError, HitlNode, HitlNodeDefinition};
use super::http_action::{
    HttpActionConfigurationError, HttpActionFrozenSnapshotV2, HttpActionNodeDefinition,
};
use super::http_action_runtime::{
    HttpActionAttempt, HttpActionCommittedProjector, PipelineHttpActionExecutor,
};
use super::llm::{
    LLM_TOOL_RESUME_STATE_KEY, LlmConfigurationError, LlmNode, LlmNodeDefinition,
    LlmToolkitSelection, PARALLEL_LLM_INPUTS_STATE_KEY, PipelineLlmAgentFactory,
};
use super::node_events::{PIPELINE_NODE_EVENT_SCOPE_STATE_KEY, PipelineNodeEventSender};
use super::pipeline_result::{
    PIPELINE_RESULT_TRACE_STATE_KEY, RenderedResult, ResultTrace, ResultTraceNode,
    ResultTraceOutputs, render_state_value, render_traced_keys,
};
use super::printer::{
    PrinterConfigurationError, PrinterInputMapping, PrinterNode, PrinterNodeDefinition,
    PrinterPauseCatalog, PrinterResetNode,
};
use super::resume::PipelineResume;
use super::router::{RouterConfigurationError, RouterNode, RouterNodeDefinition};
use super::split_out::{SplitOutNode, SplitOutNodeDefinition};
use super::state_modifier::{
    StateModifierConfigurationError, StateModifierNode, StateModifierNodeDefinition,
};
use super::state_reducers::{ReducerGuard, StateReducer};
use super::static_pause::{StaticPauseCatalog, StaticResumeCheckpointer};
use super::yaml::{
    MAX_NODE_ID_BYTES, ParallelConfigurationError, ParallelNodeDefinition, valid_graph_id,
    valid_output_key,
};
use elitea_agent_runtime::bounded_yaml::{self, BoundedYamlError};
use elitea_agent_runtime::graph::fanout::plan::JoinMode;

#[path = "map_compiler.rs"]
mod map_compiler;
#[path = "parallel_compiler.rs"]
mod parallel_compiler;
use super::map_yaml::{
    MAP_JOIN_MERGE, MAP_REDUCTION_AND_JOIN, MAP_REDUCTION_AND_ON_ERROR, MapNodeDefinition,
    MapYamlError,
};
use super::model_prompt::{
    INPUT_ORIGIN_STATE_KEY, PipelineSource, PromptOrigins, TURN_ATTACHMENTS_STATE_KEY,
    turn_attachments_value,
};
use super::{pipeline_completed_event, pipeline_result_event};
use map_compiler::validate_map_ownership;
pub(crate) use parallel_compiler::refuse_child_parallel;
use parallel_compiler::validate_parallel_ownership;
#[allow(unused_imports)]
pub(crate) use parallel_compiler::{
    ChildFanout, ParallelCompilerBinding, RootSessionSource, current_member_parallel_binding,
};

pub(crate) const MAX_PIPELINE_YAML_BYTES: usize = 512 * 1024;
pub(crate) use elitea_agent_runtime::graph::PIPELINE_YAML_BUDGET;
// An alias-free document within the source bound stays inside the expansion budget
// (YAML escapes grow scalar text at most 1.5x).
const _: () = assert!(PIPELINE_YAML_BUDGET.scalar_bytes >= 2 * MAX_PIPELINE_YAML_BYTES);
const MAX_PIPELINE_NODES: usize = 128;
const MAX_PIPELINE_STATE_KEYS: usize = 256;
const MAX_STATIC_INTERRUPTS: usize = 128;
pub(super) const PIPELINE_RECURSION_LIMIT: usize = 100;
const SUBGRAPH_RESULT_NODE: &str = "__elitea_subgraph_result_v1";
const SUBGRAPH_ENTRY_NODE: &str = "__elitea_subgraph_entry_v1";
/// Root-only bookkeeping node that a finished thread re-enters instead of the
/// pipeline entry point; see [`FinishedTurnCheckpointer`].
const FINISHED_TURN_NODE: &str = "__elitea_finished_turn_v1";
pub(super) const PIPELINE_STATE_WRITERS_STATE_KEY: &str = "__elitea_pipeline_state_writers_v1";
const PIPELINE_DIGEST_DOMAIN: &[u8] = b"elitea.graph.pipeline.config.v1\0";

type ValidatedState = (
    BTreeMap<String, String>,
    BTreeMap<String, serde_json::Value>,
    Vec<String>,
    BTreeMap<String, StateReducer>,
);

const RUNTIME_STRING_CHANNELS: &[&str] = &[
    "input",
    "output",
    "result",
    "router_output",
    "elitea_response",
    "printer_output",
    "session_id",
];

const INTERNAL_RESULT_KEYS: &[&str] = &[
    "messages",
    "output",
    "input",
    "chat_history",
    "thread_id",
    "execution_finished",
    "context_info",
    "state_types",
    "hitl_decisions",
    "hitl_interrupt",
    "parallel_tasks",
    "parallel_parked",
    "parallel_dispatch",
    "dispatch_epoch",
    "elitea_response",
    "printer_output",
    "router_output",
    "_pipeline_blocked",
    "session_id",
    HITL_RESUME_STATE_KEY,
    DIRECT_TOOL_RESUME_STATE_KEY,
    LLM_TOOL_RESUME_STATE_KEY,
    super::static_pause::STATIC_AFTER_CHECKPOINTS_STATE_KEY,
    super::static_pause::STATIC_TEXT_RESUME_STATE_KEY,
    PIPELINE_RESULT_TRACE_STATE_KEY,
    TURN_ATTACHMENTS_STATE_KEY,
    INPUT_ORIGIN_STATE_KEY,
];

#[derive(Clone, Deserialize)]
#[serde(untagged)]
enum RawStateType {
    Name(String),
    Descriptor(RawStateTypeDescriptor),
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
struct RawStateTypeDescriptor {
    #[serde(rename = "type")]
    kind: String,
    #[serde(default)]
    value: Option<serde_json::Value>,
    #[serde(default)]
    reducer: Option<String>,
}

impl RawStateType {
    fn name(&self) -> &str {
        match self {
            Self::Name(name) => name,
            Self::Descriptor(descriptor) => &descriptor.kind,
        }
    }

    fn configured_value(&self) -> Option<&serde_json::Value> {
        match self {
            Self::Name(_) => None,
            Self::Descriptor(descriptor) => descriptor.value.as_ref(),
        }
    }

    fn reducer(&self) -> Option<&str> {
        match self {
            Self::Name(_) => None,
            Self::Descriptor(descriptor) => descriptor.reducer.as_deref(),
        }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawPipelineDefinition {
    #[serde(default)]
    state: serde_yaml_ng::Mapping,
    entry_point: String,
    #[serde(deserialize_with = "deserialize_nodes")]
    nodes: Vec<serde_yaml_ng::Value>,
    #[serde(default, deserialize_with = "deserialize_static_interrupts")]
    interrupt_before: Vec<String>,
    #[serde(default, deserialize_with = "deserialize_static_interrupts")]
    interrupt_after: Vec<String>,
}

fn deserialize_nodes<'de, D>(deserializer: D) -> Result<Vec<serde_yaml_ng::Value>, D::Error>
where
    D: Deserializer<'de>,
{
    struct NodesVisitor;

    impl<'de> Visitor<'de> for NodesVisitor {
        type Value = Vec<serde_yaml_ng::Value>;

        fn expecting(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
            formatter.write_str("between 1 and 128 pipeline node mappings")
        }

        fn visit_seq<A>(self, mut sequence: A) -> Result<Self::Value, A::Error>
        where
            A: SeqAccess<'de>,
        {
            let mut nodes = Vec::new();
            while let Some(node) = sequence.next_element()? {
                if nodes.len() == MAX_PIPELINE_NODES {
                    return Err(serde::de::Error::custom(
                        "the pipeline node count exceeds its resource bound",
                    ));
                }
                nodes.push(node);
            }
            Ok(nodes)
        }
    }

    deserializer.deserialize_seq(NodesVisitor)
}

fn deserialize_static_interrupts<'de, D>(deserializer: D) -> Result<Vec<String>, D::Error>
where
    D: Deserializer<'de>,
{
    struct InterruptsVisitor;

    impl<'de> Visitor<'de> for InterruptsVisitor {
        type Value = Vec<String>;

        fn expecting(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
            formatter.write_str("at most 128 pipeline node identifiers")
        }

        fn visit_seq<A>(self, mut sequence: A) -> Result<Self::Value, A::Error>
        where
            A: SeqAccess<'de>,
        {
            let mut nodes = Vec::new();
            while let Some(node) = sequence.next_element()? {
                if nodes.len() == MAX_STATIC_INTERRUPTS {
                    return Err(serde::de::Error::custom(
                        "the static interrupt count exceeds its resource bound",
                    ));
                }
                nodes.push(node);
            }
            Ok(nodes)
        }
    }

    deserializer.deserialize_seq(InterruptsVisitor)
}

/// Validated initial stored-pipeline document.
///
/// The definition contains no execution authority and can be retained across
/// claim attempts. Its digest is safe to bind into session/checkpoint lineage.
#[derive(Clone)]
pub(crate) struct PipelineDefinition {
    recovery: recovery_definition::RecoveryCatalog,
    /// Admitted non-default node `settings:` (5b-1); empty for most documents.
    settings: settings_definition::SettingsCatalog,
    entry_point: String,
    state: BTreeMap<String, String>,
    state_defaults: BTreeMap<String, serde_json::Value>,
    state_declaration_order: Vec<String>,
    /// Typed channel reducers; absent channels overwrite.
    state_reducers: Arc<BTreeMap<String, StateReducer>>,
    nodes: Vec<PipelineNodeDefinition>,
    parallel_owned_nodes: BTreeSet<String>,
    map_owned_nodes: BTreeSet<String>,
    definition_digest: [u8; 32],
    interrupt_before: Vec<String>,
    interrupt_after: Vec<String>,
    /// The definition names `chat_history` somewhere (#1913). Only a node
    /// naming it can read the context view there; without one the view is
    /// seeded once, at the head of `messages`.
    names_chat_history: bool,
}

/// Invocation-owned dependencies for executable pipeline node families.
#[derive(Clone, Default)]
pub(crate) struct PipelineNodeRuntimes {
    /// FU-250: the MCP servers the run holds a Main-resolved token for (the
    /// keys of its `mcp_tokens`); a fan-out `authorize` resumes only for one.
    delegated_servers: Option<Arc<BTreeSet<String>>>,
    /// The tool policy the pipeline runs under: the discovery floor of its
    /// nodes that are not tool calls (ADR-0080).
    tool_policy: Option<Arc<crate::toolkits::ToolAdmissionPolicy>>,
    events: Option<PipelineNodeEventSender>,
    llm: Option<Arc<dyn PipelineLlmAgentFactory>>,
    direct_tool: Option<Arc<dyn PipelineDirectToolResolver>>,
    application: Option<Arc<dyn PipelineApplicationResolver>>,
    code: Option<Arc<dyn CodeSandboxRuntime>>,
    node_recovery: Option<Arc<dyn super::node_recovery_runtime::NodeRecoveryFactory>>,
    /// The run's journals lent to a saved child for its direct tool nodes only
    /// (FU-248). Its Code nodes keep their own recovery rules.
    direct_tool_recovery: Option<Arc<dyn super::node_recovery_runtime::NodeRecoveryFactory>>,
    /// FU-291 D-6: a durable nested pipeline's visit, seeded into its first
    /// frontier so its direct nodes journal as a saved child's do.
    tool_visit: Option<Arc<String>>,
    saved_child_scope_provider: Option<
        Arc<dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider>,
    >,
    /// W3-2b: the saved pipeline Main froze for a root-level Agent node; its
    /// Code nodes name it, per use, as their owner scope.
    saved_code_owner: Option<Arc<crate::agents::pipeline::saved_code_child::SavedCodeOwner>>,
    /// W3-2b: the root fan-out member running that Agent node, if any.
    saved_code_member:
        Option<Arc<crate::agents::pipeline::saved_code_child::SavedCodeFanoutMember>>,
    checkpoint_catalog:
        Option<Arc<crate::agents::pipeline::composition::PipelineCheckpointCatalog>>,
    composition_definitions: Option<Arc<BTreeMap<String, PipelineDefinition>>>,
    parallel: Option<Arc<ParallelCompilerBinding>>,
    parallel_authority_bound: bool,
    application_scope_path: String,
    application_scopes:
        Option<Arc<crate::agents::pipeline::scoped_applications::PipelineApplicationScopeRegistry>>,
    /// ADR-0050 decision 9 (#1668): the root pipeline's own context view, as
    /// graph-state messages, seeded into `chat_history` on a first
    /// invocation only. A saved child pipeline has none: its parent maps
    /// what it reads.
    context_view: Option<Arc<Vec<serde_json::Value>>>,
    /// The Main execution id, generation, and deadline this graph runs for
    /// (5b-1/5b-2/5b-3/5d-2): a settled node failure's support reference names
    /// the id, HTTP `effect_id`s bind id + generation, and timeouts/retry waits
    /// are clamped by the run deadline.
    // One thin pointer: the runtimes ride inside participant enums.
    execution: Option<Arc<PipelineExecutionContext>>,
}

struct PipelineExecutionContext {
    id: Option<Arc<String>>,
    generation: Option<u64>,
    deadline: Option<tokio::time::Instant>,
    http_action: Option<Arc<PipelineHttpActionBinding>>,
    db_action: Option<Arc<PipelineDbActionBinding>>,
    saved_child_registrar: Option<
        Arc<dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeRegistrar>,
    >,
    root_source_identity:
        Option<Arc<crate::agents::pipeline::saved_child_scope_provider::SavedChildRootIdentity>>,
    saved_http_owner:
        Option<Arc<crate::agents::pipeline::saved_child_scope_provider::SavedChildHttpOwner>>,
}

pub(super) struct PipelineHttpActionBinding {
    pub(super) executor: Arc<dyn PipelineHttpActionExecutor>,
    pub(super) snapshot: Arc<HttpActionFrozenSnapshotV2>,
}

impl PipelineExecutionContext {
    fn clone_with(&self) -> Self {
        Self {
            id: self.id.clone(),
            generation: self.generation,
            deadline: self.deadline,
            http_action: self.http_action.clone(),
            db_action: self.db_action.clone(),
            saved_child_registrar: self.saved_child_registrar.clone(),
            root_source_identity: self.root_source_identity.clone(),
            saved_http_owner: self.saved_http_owner.clone(),
        }
    }

    fn empty() -> Self {
        Self {
            id: None,
            generation: None,
            deadline: None,
            http_action: None,
            db_action: None,
            saved_child_registrar: None,
            root_source_identity: None,
            saved_http_owner: None,
        }
    }
}

pub(super) struct PipelineDbActionBinding {
    pub(super) executor: Arc<dyn PipelineDbActionExecutor>,
    pub(super) session_journal: Arc<dyn DbSessionJournal>,
    pub(super) snapshot: Arc<DbActionFrozenSnapshotV1>,
}

impl PipelineNodeRuntimes {
    fn updated_execution(
        &self,
        mutate: impl FnOnce(&mut PipelineExecutionContext),
    ) -> Arc<PipelineExecutionContext> {
        let mut ctx = self.execution.as_deref().map_or_else(
            PipelineExecutionContext::empty,
            PipelineExecutionContext::clone_with,
        );
        mutate(&mut ctx);
        Arc::new(ctx)
    }

    /// 5b-1: bind the run's Main execution id for node settings.
    pub(crate) fn with_execution_id(mut self, execution_id: &str) -> Self {
        self.execution = Some(self.updated_execution(|ctx| {
            ctx.id = Some(Arc::new(execution_id.to_owned()));
        }));
        self
    }

    /// 5d-2: bind the run's Main claim generation for HTTP `effect_id` v3.
    pub(crate) fn with_execution_generation(mut self, generation: u64) -> Self {
        self.execution = Some(self.updated_execution(|ctx| {
            ctx.generation = Some(generation);
        }));
        self
    }

    /// 5b-2/5b-3: bind the run's execution deadline for LLM and direct-tool
    /// timeouts and retry clamping.
    pub(crate) fn with_execution_deadline(mut self, deadline: tokio::time::Instant) -> Self {
        self.execution = Some(self.updated_execution(|ctx| {
            ctx.deadline = Some(deadline);
        }));
        self
    }

    /// 5d-2: bind the claim-scoped HTTP action executor and Main-frozen snapshot.
    pub(crate) fn with_http_action(
        mut self,
        executor: Arc<dyn PipelineHttpActionExecutor>,
        snapshot: Arc<HttpActionFrozenSnapshotV2>,
    ) -> Self {
        self.execution = Some(self.updated_execution(|ctx| {
            ctx.http_action = Some(Arc::new(PipelineHttpActionBinding { executor, snapshot }));
        }));
        self
    }

    /// 5e-3: bind the DB action executor, claim-fenced session journal, and
    /// Main-frozen DB rule snapshot.
    pub(crate) fn with_db_action(
        mut self,
        executor: Arc<dyn PipelineDbActionExecutor>,
        session_journal: Arc<dyn DbSessionJournal>,
        snapshot: Arc<DbActionFrozenSnapshotV1>,
    ) -> Self {
        self.execution = Some(self.updated_execution(|ctx| {
            ctx.db_action = Some(Arc::new(PipelineDbActionBinding {
                executor,
                session_journal,
                snapshot,
            }));
        }));
        self
    }

    /// 5d-3: bind Main's claim-scoped `RegisterSavedChildScope` registrar.
    pub(crate) fn with_saved_child_registrar(
        mut self,
        registrar: Arc<
            dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeRegistrar,
        >,
    ) -> Self {
        self.execution = Some(self.updated_execution(|ctx| {
            ctx.saved_child_registrar = Some(registrar);
        }));
        self
    }

    /// 5d-3: bind Main's captured root `source_definition` identity.
    pub(crate) fn with_root_source_identity(
        mut self,
        identity: crate::agents::pipeline::saved_child_scope_provider::SavedChildRootIdentity,
    ) -> Self {
        self.execution = Some(self.updated_execution(|ctx| {
            ctx.root_source_identity = Some(Arc::new(identity));
        }));
        self
    }

    /// 5d-3: bind the Main-frozen saved child pipeline owner for HTTP (and later DB) scopes.
    pub(crate) fn with_saved_http_owner(
        mut self,
        owner: crate::agents::pipeline::saved_child_scope_provider::SavedChildHttpOwner,
    ) -> Self {
        self.execution = Some(self.updated_execution(|ctx| {
            ctx.saved_http_owner = Some(Arc::new(owner));
        }));
        self
    }

    pub(super) fn http_action_binding(&self) -> Option<Arc<PipelineHttpActionBinding>> {
        self.execution
            .as_ref()
            .and_then(|ctx| ctx.http_action.clone())
    }

    pub(super) fn db_action_binding(&self) -> Option<Arc<PipelineDbActionBinding>> {
        self.execution
            .as_ref()
            .and_then(|ctx| ctx.db_action.clone())
    }

    pub(crate) fn saved_child_registrar(
        &self,
    ) -> Option<
        Arc<dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeRegistrar>,
    > {
        self.execution
            .as_ref()
            .and_then(|ctx| ctx.saved_child_registrar.clone())
    }

    pub(crate) fn root_source_identity(
        &self,
    ) -> Option<Arc<crate::agents::pipeline::saved_child_scope_provider::SavedChildRootIdentity>>
    {
        self.execution
            .as_ref()
            .and_then(|ctx| ctx.root_source_identity.clone())
    }

    pub(crate) fn saved_http_owner(
        &self,
    ) -> Option<Arc<crate::agents::pipeline::saved_child_scope_provider::SavedChildHttpOwner>> {
        self.execution
            .as_ref()
            .and_then(|ctx| ctx.saved_http_owner.clone())
    }

    pub(super) fn execution_id(&self) -> Option<Arc<String>> {
        self.execution.as_ref().and_then(|ctx| ctx.id.clone())
    }

    pub(super) fn execution_generation(&self) -> Option<u64> {
        self.execution.as_ref().and_then(|ctx| ctx.generation)
    }

    pub(super) fn execution_deadline(&self) -> Option<tokio::time::Instant> {
        self.execution.as_ref().and_then(|ctx| ctx.deadline)
    }

    #[cfg(test)]
    pub(crate) fn execution_deadline_for_tests(&self) -> Option<tokio::time::Instant> {
        self.execution_deadline()
    }

    /// FU-250: the servers of the run's tokens, never the tokens themselves.
    pub(crate) fn with_delegated_servers(
        mut self,
        mcp_tokens: &serde_json::Map<String, serde_json::Value>,
    ) -> Self {
        self.delegated_servers = Some(Arc::new(mcp_tokens.keys().cloned().collect()));
        self
    }

    pub(super) const fn tool_policy(&self) -> Option<&Arc<crate::toolkits::ToolAdmissionPolicy>> {
        self.tool_policy.as_ref()
    }

    pub(super) fn delegated_servers(&self) -> Arc<BTreeSet<String>> {
        self.delegated_servers.clone().unwrap_or_default()
    }

    pub(crate) fn with_saved_child_scope_provider(
        mut self,
        provider: Arc<
            dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider,
        >,
    ) -> Self {
        if let Some(rebound) = self.application.as_ref().and_then(|application| {
            application.for_saved_child_scope_provider(Arc::clone(&provider))
        }) {
            self.application = Some(rebound);
        }
        self.saved_child_scope_provider = Some(provider);
        self
    }
    pub(crate) fn saved_child_scope_provider(
        &self,
    ) -> Option<
        &Arc<dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider>,
    > {
        self.saved_child_scope_provider.as_ref()
    }

    /// W3-2b: these runtimes compile a saved pipeline a root-level Agent node
    /// runs; Main froze and captured it as `owner`.
    pub(crate) fn with_saved_code_owner(
        mut self,
        owner: crate::agents::pipeline::saved_code_child::SavedCodeOwner,
    ) -> Self {
        self.saved_code_owner = Some(Arc::new(owner));
        self
    }

    /// W3-2b: the saved pipeline runs inside root fan-out `member`.
    pub(crate) fn with_saved_code_member(
        mut self,
        member: crate::agents::pipeline::saved_code_child::SavedCodeFanoutMember,
    ) -> Self {
        self.saved_code_member = Some(Arc::new(member));
        self
    }

    pub(crate) const fn has_saved_code_owner(&self) -> bool {
        self.saved_code_owner.is_some()
    }

    /// W3-2b + 5d-3: the runtimes of one use of the saved pipeline, by the Agent
    /// node `agent_node_id`: its Code nodes name that use's owner scope, and its
    /// HTTP nodes bind Main's registered saved-child scope (`NestedHttp`).
    /// If a fan-out member already bound a `RegisteredSavedChildScopeProvider`
    /// (`for_saved_http_member`), compose it with `SavedCodeChildScopeProvider`
    /// without widening either purpose.
    pub(crate) fn for_saved_code_use(mut self, agent_node_id: &str) -> Self {
        let code_provider: Option<
            Arc<dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider>,
        > = self.saved_code_owner.clone().map(|owner| {
            Arc::new(
                crate::agents::pipeline::saved_code_child::SavedCodeChildScopeProvider::new(
                    owner,
                    agent_node_id,
                    self.saved_code_member.clone(),
                ),
            )
                as Arc<
                    dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider,
                >
        });
        let registered_provider: Option<
            Arc<dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider>,
        > = self.saved_child_scope_provider.clone().or_else(|| {
            if self.saved_code_member.is_some() {
                // Inside a fan-out member, only `for_saved_http_member` may bind
                // the member's registered scope; never fall back to root-level
                // `agent_graph` registration.
                return None;
            }
            let owner = self.saved_http_owner()?;
            let registrar = self.saved_child_registrar()?;
            let purposes = owner.requested_purposes();
            Some(Arc::new(
                crate::agents::pipeline::saved_child_scope_provider::RootAgentSavedChildScopeProvider::new(
                    registrar,
                    agent_node_id,
                    owner,
                    purposes,
                ),
            )
                as Arc<
                    dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider,
                >)
        });
        self.saved_child_scope_provider = match (registered_provider.clone(), code_provider) {
            (Some(registered), Some(code)) => Some(Arc::new(
                crate::agents::pipeline::saved_child_scope_provider::CompositeSavedChildScopeProvider::new(
                    registered,
                    code,
                ),
            )),
            (Some(registered), None) => Some(registered),
            (None, Some(code)) => Some(code),
            (None, None) => None,
        };
        // W4: propagate ONLY `registered_provider` into child applications (never
        // `CompositeSavedChildScopeProvider`, whose `code` leg is depth-1 only).
        if let Some(provider) = registered_provider
            && let Some(rebound) = self
                .application
                .as_ref()
                .and_then(|application| application.for_saved_child_scope_provider(provider))
        {
            self.application = Some(rebound);
        }
        self
    }

    pub(crate) fn with_application_scope_path(mut self, path: String) -> Self {
        self.application_scope_path = path;
        self
    }
    fn scoped_checkpointer(
        &self,
        checkpointer: Arc<dyn Checkpointer>,
    ) -> Result<Arc<dyn Checkpointer>, PipelineConfigurationError> {
        if self.parallel_authority_bound {
            return Ok(checkpointer);
        }
        match self.application_scopes() {
            Some(scopes) => scopes
                .wrap_checkpointer(&self.application_scope_path, checkpointer)
                .map_err(|_| {
                    PipelineConfigurationError::Invalid(
                        "the graph application scope was not admitted",
                    )
                }),
            None => Ok(checkpointer),
        }
    }

    pub(crate) fn with_application_scopes(
        mut self,
        scopes: Arc<crate::agents::pipeline::scoped_applications::PipelineApplicationScopeRegistry>,
    ) -> Self {
        self.application_scopes = Some(scopes);
        self
    }

    /// The resolver of this pipeline's application nodes, if any.
    pub(crate) fn application_resolver(&self) -> Option<&Arc<dyn PipelineApplicationResolver>> {
        self.application.as_ref()
    }

    pub(crate) fn application_scopes(
        &self,
    ) -> Option<&crate::agents::pipeline::scoped_applications::PipelineApplicationScopeRegistry>
    {
        self.application_scopes.as_deref()
    }

    pub(crate) fn with_composition_definitions(
        mut self,
        definitions: BTreeMap<String, PipelineDefinition>,
    ) -> Self {
        self.composition_definitions = Some(Arc::new(definitions));
        self
    }

    pub(crate) fn checkpoint_catalog_arc(
        &self,
    ) -> Option<Arc<super::super::pipeline::composition::PipelineCheckpointCatalog>> {
        self.checkpoint_catalog.clone()
    }

    pub(crate) fn composition_definitions(&self) -> Option<&BTreeMap<String, PipelineDefinition>> {
        self.composition_definitions.as_deref()
    }

    pub(crate) fn with_checkpoint_catalog(
        mut self,
        catalog: crate::agents::pipeline::composition::PipelineCheckpointCatalog,
    ) -> Self {
        self.checkpoint_catalog = Some(Arc::new(catalog));
        self
    }

    pub(crate) fn checkpoint_catalog(
        &self,
    ) -> Option<&crate::agents::pipeline::composition::PipelineCheckpointCatalog> {
        self.checkpoint_catalog.as_deref()
    }

    pub(crate) fn with_node_recovery_authority(
        mut self,
        authority: Arc<dyn super::node_recovery_runtime::NodeRecoveryFactory>,
    ) -> Self {
        self.node_recovery = Some(authority);
        self
    }

    /// Whether this saved child's direct tool nodes were lent the run's journals.
    pub(crate) const fn has_direct_tool_recovery(&self) -> bool {
        self.direct_tool_recovery.is_some()
    }

    /// A saved child's direct tool nodes journal through the run's fenced
    /// writer, scoped to the child's visit (FU-248).
    pub(crate) fn with_direct_tool_recovery(
        mut self,
        authority: Arc<dyn super::node_recovery_runtime::NodeRecoveryFactory>,
    ) -> Self {
        self.direct_tool_recovery = Some(authority);
        self
    }

    /// FU-291 D-6 / D2a: a durable nested pipeline (a fan-out member's Agent
    /// called it as a tool) journals its direct tool nodes — and any saved
    /// pipeline subgraph beneath it — on its own nested thread family, under
    /// `visit`, through that family's fenced writer.
    pub(crate) fn with_tool_journals(
        mut self,
        journals: Arc<dyn super::node_recovery_runtime::NodeRecoveryFactory>,
        visit: String,
    ) -> Self {
        self.direct_tool_recovery = Some(Arc::clone(&journals));
        self.tool_visit = Some(Arc::new(visit));
        if let Some(rebound) = self
            .application
            .as_ref()
            .and_then(|application| application.for_pipeline_tool_journals(journals))
        {
            self.application = Some(rebound);
        }
        self
    }

    /// Track D2a: bind the member's durable `/pt1:` admission recursively onto
    /// nested saved pipelines and scoped Agent participants.
    pub(crate) fn with_tool_pipelines(
        mut self,
        admission: Arc<dyn super::tool_pipeline_threads::ToolPipelineAdmission>,
    ) -> Self {
        if let Some(rebound) = self
            .application
            .as_ref()
            .and_then(|application| application.for_tool_pipelines(admission))
        {
            self.application = Some(rebound);
        }
        self
    }

    /// FU-358: a non-member agent's saved pipeline tool journals its direct
    /// tool nodes — and any saved pipeline subgraph beneath it — through this
    /// call's claim-fenced journal factory, under `visit`.
    pub(crate) fn with_pipeline_tool_journals(
        mut self,
        journals: Arc<dyn super::node_recovery_runtime::NodeRecoveryFactory>,
        visit: String,
    ) -> Self {
        self.direct_tool_recovery = Some(Arc::clone(&journals));
        self.tool_visit = Some(Arc::new(visit));
        if let Some(rebound) = self
            .application
            .as_ref()
            .and_then(|application| application.for_pipeline_tool_journals(journals))
        {
            self.application = Some(rebound);
        }
        self
    }

    /// FU-358: bind a call-scoped journal factory onto a saved child pipeline
    /// (subgraph) beneath a pipeline tool, recursively. Each subgraph stamps
    /// its own visit from its `ApplicationNode` activation.
    pub(crate) fn with_nested_pipeline_tool_journals(
        mut self,
        journals: &Arc<dyn super::node_recovery_runtime::NodeRecoveryFactory>,
    ) -> Self {
        self.direct_tool_recovery = Some(Arc::clone(journals));
        if let Some(rebound) = self
            .application
            .as_ref()
            .and_then(|application| application.for_pipeline_tool_journals(Arc::clone(journals)))
        {
            self.application = Some(rebound);
        }
        self
    }

    /// FU-291 D2 in a durable nested pipeline: its LLM nodes resume their own
    /// model step and replay a read-only call batch, as an inline fan-out LLM
    /// branch does; a tool past its boundary is refused typed. Its events
    /// still stream to the member.
    pub(crate) fn with_member_llm_recovery(mut self) -> Self {
        if let Some(llm) = self
            .llm
            .as_ref()
            .and_then(|factory| factory.for_member_recovery())
        {
            self.llm = Some(llm);
        }
        self
    }

    /// A fan-out member's saved child, and every saved pipeline beneath it,
    /// journal their direct tool nodes through the member's branch family
    /// (FU-248 at the first level, FU-264 below it): this level's journals
    /// and its own Agent nodes' participants, recursively.
    pub(crate) fn with_branch_journals(
        mut self,
        journals: &Arc<dyn super::node_recovery_runtime::NodeRecoveryFactory>,
    ) -> Self {
        self.direct_tool_recovery = Some(Arc::clone(journals));
        if let Some(rebound) = self
            .application
            .as_ref()
            .and_then(|application| application.for_branch_journals(Arc::clone(journals)))
        {
            self.application = Some(rebound);
        }
        self
    }

    pub(in crate::agents) fn with_code(mut self, runtime: Arc<dyn CodeSandboxRuntime>) -> Self {
        self.code = Some(runtime);
        self
    }
    pub(crate) fn with_events(mut self, events: PipelineNodeEventSender) -> Self {
        self.events = Some(events);
        self
    }

    #[must_use]
    pub(crate) const fn new(
        llm: Option<Arc<dyn PipelineLlmAgentFactory>>,
        direct_tool: Option<Arc<dyn PipelineDirectToolResolver>>,
        application: Option<Arc<dyn PipelineApplicationResolver>>,
    ) -> Self {
        Self {
            delegated_servers: None,
            tool_policy: None,
            llm,
            direct_tool,
            application,
            events: None,
            code: None,
            node_recovery: None,
            direct_tool_recovery: None,
            tool_visit: None,
            saved_child_scope_provider: None,
            saved_code_owner: None,
            saved_code_member: None,
            checkpoint_catalog: None,
            composition_definitions: None,
            application_scopes: None,
            parallel: None,
            parallel_authority_bound: false,
            application_scope_path: String::new(),
            context_view: None,
            execution: None,
        }
    }

    /// The tool policy of the run: under the discovery floor a node that is
    /// not a tool call asks before it runs.
    #[must_use]
    pub(crate) fn with_tool_policy(
        mut self,
        policy: Arc<crate::toolkits::ToolAdmissionPolicy>,
    ) -> Self {
        self.tool_policy = Some(policy);
        self
    }

    /// ADR-0050 decision 9 (#1668): the reader's view, already admitted and
    /// shaped by `assembly::pipeline_state_history`, for the root graph's
    /// first invocation. An empty view seeds nothing.
    #[must_use]
    pub(crate) fn with_context_view(mut self, view: Vec<serde_json::Value>) -> Self {
        self.context_view = (!view.is_empty()).then(|| Arc::new(view));
        self
    }
}

/// The single registration point of every bound pipeline node.
///
/// `result_trace` maps each top-level node ID to its declared result outputs.
/// It is built once from the definition. A node found there is wrapped with
/// [`ResultTraceNode`]; runtime-owned helper nodes are bound unchanged.
struct PipelineGraphBuilder {
    target: PipelineGraphTarget,
    result_trace: BTreeMap<String, ResultTraceOutputs>,
    /// Present only when the definition declares a typed reducer; every bound
    /// node is then wrapped with [`ReducerGuard`].
    reducers: Option<Arc<BTreeMap<String, StateReducer>>>,
}

enum PipelineGraphTarget {
    Agent(Box<GraphAgentBuilder>),
    Direct(StateGraph),
    Subgraph {
        graph: StateGraph,
        terminal: &'static str,
    },
}

impl PipelineGraphBuilder {
    fn node<N>(self, node: N) -> Self
    where
        N: Node + 'static,
    {
        let tracked = StateWriterNode::new(node);
        match self.reducers.clone() {
            Some(reducers) => self.trace(ReducerGuard::new(tracked, reducers)),
            None => self.trace(tracked),
        }
    }

    fn trace<N>(mut self, node: N) -> Self
    where
        N: Node + 'static,
    {
        match self.result_trace.remove(node.name()) {
            Some(outputs) => self.bind(ResultTraceNode::new(node, outputs)),
            None => self.bind(node),
        }
    }

    fn bind<N>(self, node: N) -> Self
    where
        N: Node + 'static,
    {
        let target = match self.target {
            PipelineGraphTarget::Agent(builder) => {
                PipelineGraphTarget::Agent(Box::new((*builder).node(node)))
            }
            PipelineGraphTarget::Direct(graph) => PipelineGraphTarget::Direct(graph.add_node(node)),
            PipelineGraphTarget::Subgraph { graph, terminal } => PipelineGraphTarget::Subgraph {
                graph: graph.add_node(TerminalRedirectNode::new(node, terminal)),
                terminal,
            },
        };
        Self {
            target,
            result_trace: self.result_trace,
            reducers: self.reducers,
        }
    }

    fn edge(self, source: &str, target: &str) -> Self {
        let target = match self.target {
            PipelineGraphTarget::Agent(builder) => {
                PipelineGraphTarget::Agent(Box::new((*builder).edge(source, target)))
            }
            PipelineGraphTarget::Direct(graph) => {
                PipelineGraphTarget::Direct(graph.add_edge(source, target))
            }
            PipelineGraphTarget::Subgraph { graph, terminal } => PipelineGraphTarget::Subgraph {
                graph: graph.add_edge(source, terminal_target(target, terminal)),
                terminal,
            },
        };
        Self {
            target,
            result_trace: self.result_trace,
            reducers: self.reducers,
        }
    }

    /// Every traced node must have been bound under its own ID; an unclaimed
    /// entry would silently drop that node's result.
    fn ensure_result_trace_bound(&self) -> Result<(), PipelineConfigurationError> {
        if self.result_trace.is_empty() {
            Ok(())
        } else {
            Err(PipelineConfigurationError::Invalid(
                "a pipeline node was not bound to its result trace",
            ))
        }
    }

    fn into_agent(self) -> Result<GraphAgentBuilder, PipelineConfigurationError> {
        self.ensure_result_trace_bound()?;
        match self.target {
            PipelineGraphTarget::Agent(builder) => Ok(*builder),
            PipelineGraphTarget::Direct(_) | PipelineGraphTarget::Subgraph { .. } => {
                Err(PipelineConfigurationError::Invalid(
                    "an internal pipeline graph builder changed kind",
                ))
            }
        }
    }

    fn into_direct(self) -> Result<StateGraph, PipelineConfigurationError> {
        self.ensure_result_trace_bound()?;
        match self.target {
            PipelineGraphTarget::Direct(graph) => Ok(graph),
            PipelineGraphTarget::Agent(_) | PipelineGraphTarget::Subgraph { .. } => {
                Err(PipelineConfigurationError::Invalid(
                    "an internal pipeline graph builder changed kind",
                ))
            }
        }
    }

    fn into_subgraph(self) -> Result<StateGraph, PipelineConfigurationError> {
        self.ensure_result_trace_bound()?;
        match self.target {
            PipelineGraphTarget::Subgraph { graph, .. } => Ok(graph),
            PipelineGraphTarget::Agent(_) | PipelineGraphTarget::Direct(_) => {
                Err(PipelineConfigurationError::Invalid(
                    "an internal pipeline graph builder changed kind",
                ))
            }
        }
    }
}

struct StateWriterNode<N> {
    inner: N,
}

impl<N> StateWriterNode<N> {
    const fn new(inner: N) -> Self {
        Self { inner }
    }
}

#[async_trait]
impl<N> Node for StateWriterNode<N>
where
    N: Node,
{
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn validate_against(&self, parent: &StateSchema) -> Result<(), GraphError> {
        self.inner.validate_against(parent)
    }

    fn validate(&self) -> Result<(), GraphError> {
        self.inner.validate()
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        let mut output = self.inner.execute(context).await?;
        let writer = self.inner.name();
        if !writer.starts_with("__elitea_")
            && !writer.is_empty()
            && writer.len() <= 128
            && !writer.chars().any(char::is_control)
            && !output.updates.is_empty()
        {
            let mut writers = serde_json::Map::new();
            for key in output.updates.keys() {
                if key != PIPELINE_STATE_WRITERS_STATE_KEY
                    && !super::state_modifier_trace::is_omitted_trace_state_key(key)
                    && !key.is_empty()
                    && key.len() <= 128
                    && !key.chars().any(char::is_control)
                {
                    writers.insert(key.clone(), serde_json::Value::String(writer.to_owned()));
                }
            }
            if !writers.is_empty() {
                output.updates.insert(
                    PIPELINE_STATE_WRITERS_STATE_KEY.to_owned(),
                    serde_json::Value::Object(writers),
                );
            }
        }
        Ok(output)
    }
}

struct TerminalRedirectNode<N> {
    inner: N,
    terminal: &'static str,
}

impl<N> TerminalRedirectNode<N> {
    const fn new(inner: N, terminal: &'static str) -> Self {
        Self { inner, terminal }
    }
}

#[async_trait]
impl<N> Node for TerminalRedirectNode<N>
where
    N: Node,
{
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn validate_against(&self, parent: &StateSchema) -> Result<(), GraphError> {
        self.inner.validate_against(parent)
    }

    fn validate(&self) -> Result<(), GraphError> {
        self.inner.validate()
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        let mut output = self.inner.execute(context).await?;
        if let Some(targets) = output.goto.as_mut() {
            for target in targets {
                if target == END {
                    self.terminal.clone_into(target);
                }
            }
        }
        Ok(output)
    }
}

fn terminal_target<'a>(target: &'a str, terminal: &'a str) -> &'a str {
    if target == END { terminal } else { target }
}

/// Adds the optional single transition edge; an absent transition adds none.
fn bind_transition(
    builder: PipelineGraphBuilder,
    node_id: &str,
    transition: Option<&str>,
) -> PipelineGraphBuilder {
    match transition {
        Some("END") => builder.edge(node_id, END),
        Some(target) => builder.edge(node_id, target),
        None => builder,
    }
}

/// Keep transitions that meet at one node exclusive.
///
/// A stored pipeline runs one node at a time and a node has at most one
/// transition, so of several transitions into one node only the one on the
/// taken branch arrives. `StateGraph::compile` turns a node reached by two or
/// more direct edges into a wait-for-all join that would wait for the branches
/// not taken and end the run without it. Each such transition becomes a
/// single-route conditional edge, which ADK never joins. Parallel and Map nodes
/// join their own branches inside one node and are unaffected.
fn exclusive_transitions(mut graph: StateGraph) -> StateGraph {
    let mut arrivals = HashMap::<String, usize>::new();
    for edge in &graph.edges {
        match edge {
            Edge::Direct {
                target: EdgeTarget::Node(target),
                ..
            } => *arrivals.entry(target.clone()).or_default() += 1,
            Edge::Entry { targets } => {
                for target in targets {
                    *arrivals.entry(target.clone()).or_default() += 1;
                }
            }
            Edge::Direct { .. } | Edge::Conditional { .. } => {}
        }
    }
    for edge in &mut graph.edges {
        if let Edge::Direct {
            source,
            target: EdgeTarget::Node(target),
        } = edge
            && arrivals
                .get(target.as_str())
                .is_some_and(|count| *count > 1)
        {
            let target = std::mem::take(target);
            let route = target.clone();
            *edge = Edge::Conditional {
                source: std::mem::take(source),
                router: Arc::new(move |_: &State| route.clone()),
                targets: HashMap::from([(target.clone(), EdgeTarget::Node(target))]),
            };
        }
    }
    graph
}

#[derive(Clone)]
enum PipelineNodeDefinition {
    Code(CodeNodeDefinition),
    Application(ApplicationNodeDefinition),
    Parallel(ParallelNodeDefinition),
    Map(MapNodeDefinition),
    Decision(DecisionNodeDefinition),
    DirectTool(DirectToolNodeDefinition),
    Hitl(HitlNodeDefinition),
    Http(HttpActionNodeDefinition),
    Db(DbActionNodeDefinition),
    Llm(LlmNodeDefinition),
    Printer(PrinterNodeDefinition),
    Router(RouterNodeDefinition),
    StateModifier(StateModifierNodeDefinition),
    SplitOut(SplitOutNodeDefinition),
    Aggregate(AggregateNodeDefinition),
}

impl PipelineNodeDefinition {
    /// The stored `type` of the node.
    const fn wire_type(&self) -> &'static str {
        match self {
            Self::Code(_) => "code",
            Self::Application(_) => "agent",
            Self::Parallel(_) => "parallel",
            Self::Map(_) => "map",
            Self::Decision(_) => "decision",
            Self::DirectTool(node) => node.selection().kind().wire_name(),
            Self::Hitl(_) => "hitl",
            Self::Http(_) => "http",
            Self::Db(_) => "db",
            Self::Llm(_) => "llm",
            Self::Printer(_) => "printer",
            Self::Router(_) => "router",
            Self::StateModifier(_) => "state_modifier",
            Self::SplitOut(_) => "split_out",
            Self::Aggregate(_) => "aggregate",
        }
    }

    fn id(&self) -> &str {
        match self {
            Self::Code(node) => node.id(),
            Self::Application(node) => node.id(),
            Self::Parallel(node) => node.id(),
            Self::Map(node) => node.id(),
            Self::Decision(node) => node.id(),
            Self::DirectTool(node) => node.id(),
            Self::Hitl(node) => node.id(),
            Self::Http(node) => node.id(),
            Self::Db(node) => node.id(),
            Self::Llm(node) => node.id(),
            Self::Printer(node) => node.id(),
            Self::Router(node) => node.id(),
            Self::StateModifier(node) => node.id(),
            Self::SplitOut(node) => node.id(),
            Self::Aggregate(node) => node.id(),
        }
    }

    fn input_keys(&self) -> &[String] {
        match self {
            Self::Code(node) => node.input_keys(),
            Self::Application(node) => node.input_keys(),
            Self::Parallel(_) | Self::Map(_) | Self::Printer(_) => &[],
            Self::Decision(node) => node.input_keys(),
            Self::DirectTool(node) => node.input_keys(),
            Self::Hitl(node) => node.input_keys(),
            Self::Http(node) => node.input_keys(),
            Self::Db(node) => node.input_keys(),
            Self::Llm(node) => node.input_keys(),
            Self::Router(node) => node.input_keys(),
            Self::StateModifier(node) => node.input_keys(),
            Self::SplitOut(node) => node.input_keys(),
            Self::Aggregate(node) => node.input_keys(),
        }
    }

    fn output_keys(&self) -> &[String] {
        match self {
            Self::Code(node) => node.output_keys(),
            Self::Application(node) => node.output_keys(),
            Self::Parallel(node) => node.output_keys(),
            Self::Map(node) => node.output_keys(),
            Self::DirectTool(node) => node.output_keys(),
            Self::Decision(_) | Self::Hitl(_) | Self::Printer(_) | Self::Router(_) => &[],
            Self::Http(node) => node.output_keys(),
            Self::Db(node) => node.output_keys(),
            Self::Llm(node) => node.output_keys(),
            Self::StateModifier(node) => node.output_keys(),
            Self::SplitOut(node) => node.output_keys(),
            Self::Aggregate(node) => node.output_keys(),
        }
    }

    fn cleaned_keys(&self) -> &[String] {
        match self {
            Self::Code(_)
            | Self::Application(_)
            | Self::Parallel(_)
            | Self::Map(_)
            | Self::Decision(_)
            | Self::DirectTool(_)
            | Self::Hitl(_)
            | Self::Http(_)
            | Self::Db(_)
            | Self::Llm(_)
            | Self::Printer(_)
            | Self::Router(_)
            | Self::SplitOut(_)
            | Self::Aggregate(_) => &[],
            Self::StateModifier(node) => node.variables_to_clean(),
        }
    }

    /// The source a value this node writes carries into a model prompt
    /// (ADR-0058 E1.16). A HITL node writes the person's `edit` value
    /// ([`Self::edit_state_key`]); Decision, Router and Printer nodes write
    /// no declared key.
    const fn prompt_source(&self) -> Option<PipelineSource> {
        match self {
            Self::Code(_) => Some(PipelineSource::Code),
            Self::Application(_) => Some(PipelineSource::Agent),
            Self::Parallel(_) => Some(PipelineSource::Parallel),
            Self::Map(_) => Some(PipelineSource::Map),
            Self::DirectTool(_) => Some(PipelineSource::Toolkit),
            Self::Http(_) => Some(PipelineSource::Http),
            Self::Db(_) => Some(PipelineSource::Db),
            Self::Llm(_) => Some(PipelineSource::Llm),
            Self::StateModifier(_) => Some(PipelineSource::StateModifier),
            Self::SplitOut(_) => Some(PipelineSource::SplitOut),
            Self::Aggregate(_) => Some(PipelineSource::Aggregate),
            Self::Decision(_) | Self::Hitl(_) | Self::Printer(_) | Self::Router(_) => None,
        }
    }

    fn edit_state_key(&self) -> Option<&str> {
        match self {
            Self::Hitl(node) => node.edit_state_key(),
            Self::Code(_)
            | Self::Application(_)
            | Self::Parallel(_)
            | Self::Map(_)
            | Self::Decision(_)
            | Self::DirectTool(_)
            | Self::Http(_)
            | Self::Db(_)
            | Self::Llm(_)
            | Self::Printer(_)
            | Self::Router(_)
            | Self::StateModifier(_)
            | Self::SplitOut(_)
            | Self::Aggregate(_) => None,
        }
    }

    fn route_targets(&self) -> Vec<&str> {
        match self {
            Self::Code(node) => node.transition().into_iter().collect(),
            Self::Application(node) => node.transition().into_iter().collect(),
            Self::Parallel(node) => node.transition().into_iter().collect(),
            Self::Map(node) => node.transition().into_iter().collect(),
            Self::Decision(node) => node.route_targets().collect(),
            Self::DirectTool(node) => node.transition().into_iter().collect(),
            Self::Hitl(node) => node.route_targets().collect(),
            Self::Http(node) => node.transition().into_iter().collect(),
            Self::Db(node) => node.transition().into_iter().collect(),
            Self::Llm(node) => node.transition().into_iter().collect(),
            Self::Printer(node) => [node.transition()].into_iter().collect(),
            Self::Router(node) => node.route_targets().collect(),
            Self::StateModifier(node) => node.transition().into_iter().collect(),
            Self::SplitOut(node) => node.transition().into_iter().collect(),
            Self::Aggregate(node) => node.transition().into_iter().collect(),
        }
    }

    fn config_digest(&self) -> [u8; 32] {
        match self {
            Self::Code(node) => node.validated_digest(),
            Self::Application(node) => node.config_digest(),
            Self::Parallel(node) => node.config_digest(),
            Self::Map(node) => node.config_digest(),
            Self::Decision(node) => node.config_digest(),
            Self::DirectTool(node) => node.config_digest(),
            Self::Hitl(node) => node.config_digest(),
            Self::Http(node) => node.config_digest(),
            Self::Db(node) => node.config_digest(),
            Self::Llm(node) => node.config_digest(),
            Self::Printer(node) => node.config_digest(),
            Self::Router(node) => node.config_digest(),
            Self::StateModifier(node) => node.config_digest(),
            Self::SplitOut(node) => node.config_digest(),
            Self::Aggregate(node) => node.config_digest(),
        }
    }
}

impl PipelineDefinition {
    #[cfg(test)]
    pub(super) fn original_code_definition_fixture(
        &self,
        node_id: &str,
    ) -> Option<CodeNodeDefinition> {
        self.nodes.iter().find_map(|node| match node {
            PipelineNodeDefinition::Code(code) if code.id() == node_id => Some(code.clone()),
            _ => None,
        })
    }

    #[cfg(test)]
    pub(super) fn llm_definition_fixture(&self, node_id: &str) -> Option<LlmNodeDefinition> {
        self.nodes.iter().find_map(|node| match node {
            PipelineNodeDefinition::Llm(llm) if llm.id() == node_id => Some(llm.clone()),
            _ => None,
        })
    }
    pub(crate) fn declared_variable_types(&self) -> BTreeMap<String, String> {
        self.state
            .iter()
            .filter(|(key, _)| {
                !reserved_user_state_key(key) && !matches!(key.as_str(), "input" | "messages")
            })
            // C4: a child that owns `node_errors` keeps its entries; a parent
            // can neither map into it nor read it back.
            .filter(|(key, _)| !self.settings.owns_key(key))
            .map(|(key, kind)| (key.clone(), kind.clone()))
            .collect()
    }

    /// Parse and validate a complete frozen pipeline YAML document.
    pub(crate) fn from_yaml(yaml: &str) -> Result<Self, PipelineConfigurationError> {
        if yaml.is_empty() {
            return Err(PipelineConfigurationError::Invalid(
                "the pipeline YAML is empty",
            ));
        }
        if yaml.len() > MAX_PIPELINE_YAML_BYTES {
            return Err(PipelineConfigurationError::LimitExceeded(
                PipelineLimit::YamlBytes,
            ));
        }
        let mut document =
            bounded_yaml::from_str::<serde_yaml_ng::Value>(yaml, PIPELINE_YAML_BUDGET).map_err(
                |error| match error {
                    BoundedYamlError::BudgetExceeded(limit) => {
                        tracing::warn!(
                            event = "pipeline_yaml_budget_exceeded",
                            limit = limit.as_str(),
                            "refused a stored pipeline whose YAML exceeds its expansion budget"
                        );
                        PipelineConfigurationError::LimitExceeded(PipelineLimit::YamlExpansion)
                    }
                    BoundedYamlError::Malformed(source) => {
                        PipelineConfigurationError::MalformedYaml { source }
                    }
                },
            )?;
        // The typed parse below also bounds the node list, but it can only report
        // a generic parse failure. Count on the document so the limit is named.
        if document
            .get("nodes")
            .and_then(serde_yaml_ng::Value::as_sequence)
            .is_some_and(|nodes| nodes.len() > MAX_PIPELINE_NODES)
        {
            return Err(PipelineConfigurationError::LimitExceeded(
                PipelineLimit::NodeCount,
            ));
        }
        let normalized = normalize_graph_identifiers(&mut document)?;
        let names_chat_history = yaml_names(&document, "chat_history");
        let raw = serde_yaml_ng::from_value::<RawPipelineDefinition>(document)
            .map_err(|source| PipelineConfigurationError::MalformedYaml { source })?;
        if normalized.legacy > 0 || normalized.numeric > 0 {
            tracing::warn!(
                event = "pipeline_legacy_identifier_normalized",
                normalized_identifier_count = normalized.legacy,
                numeric_identifier_count = normalized.numeric,
                "normalized legacy pipeline graph identifiers for runtime compatibility"
            );
        }
        let mut definition = Self::from_raw(raw)?;
        definition.names_chat_history = names_chat_history;
        let mut yaml_pin = [0_u8; 32];
        yaml_pin.copy_from_slice(digest::digest(&digest::SHA256, yaml.as_bytes()).as_ref());
        for node in &mut definition.nodes {
            if let PipelineNodeDefinition::Code(code) = node {
                code.bind_debug_definition(definition.definition_digest, yaml_pin);
            }
        }
        definition.bind_prompt_origins();
        Ok(definition)
    }

    /// How the LLM node `node` embeds the value of `key` (tests).
    #[cfg(test)]
    pub(super) fn llm_prompt_origin(
        &self,
        node: &str,
        key: &str,
        state: &adk_rust::graph::State,
    ) -> Option<super::model_prompt::PromptOrigin> {
        self.nodes.iter().find_map(|candidate| match candidate {
            PipelineNodeDefinition::Llm(llm) if llm.id() == node => {
                Some(llm.prompt_origins().origin(key, state))
            }
            _ => None,
        })
    }

    /// ADR-0058 E1.16 (option B): which node kinds write which state key,
    /// handed to every node that builds a model prompt, so a value reaches
    /// the model as the person's text only when only the person writes it
    /// (`input`, `messages`, a HITL `edit` key) and in an envelope naming
    /// its writer otherwise.
    fn bind_prompt_origins(&mut self) {
        let mut origins = PromptOrigins::default();
        for node in &self.nodes {
            if let Some(key) = node.edit_state_key() {
                origins.add_edit_key(key);
            }
            let Some(source) = node.prompt_source() else {
                continue;
            };
            // A cleaned key is reset to its default, never given content.
            for key in node.output_keys() {
                origins.add_writer(key, source);
            }
            // A code or tool node without declared outputs writes its result
            // into `messages` (`code_result.rs`, `direct_tool.rs`).
            if node.output_keys().is_empty()
                && matches!(
                    node,
                    PipelineNodeDefinition::Code(_) | PipelineNodeDefinition::DirectTool(_)
                )
            {
                origins.add_writer("messages", source);
            }
        }
        let origins = Arc::new(origins);
        for node in &mut self.nodes {
            match node {
                PipelineNodeDefinition::Llm(llm) => llm.set_prompt_origins(Arc::clone(&origins)),
                PipelineNodeDefinition::Decision(decision) => {
                    decision.set_prompt_origins(Arc::clone(&origins));
                }
                PipelineNodeDefinition::Application(application) => {
                    application.set_prompt_origins(Arc::clone(&origins));
                }
                PipelineNodeDefinition::Code(_)
                | PipelineNodeDefinition::Parallel(_)
                | PipelineNodeDefinition::Map(_)
                | PipelineNodeDefinition::DirectTool(_)
                | PipelineNodeDefinition::Hitl(_)
                | PipelineNodeDefinition::Http(_)
                | PipelineNodeDefinition::Db(_)
                | PipelineNodeDefinition::Printer(_)
                | PipelineNodeDefinition::Router(_)
                | PipelineNodeDefinition::StateModifier(_)
                | PipelineNodeDefinition::SplitOut(_)
                | PipelineNodeDefinition::Aggregate(_) => {}
            }
        }
    }

    #[allow(
        clippy::too_many_lines,
        reason = "Sequential pipeline document validation and digest binding."
    )]
    fn from_raw(mut raw: RawPipelineDefinition) -> Result<Self, PipelineConfigurationError> {
        if raw.nodes.len() > MAX_PIPELINE_NODES {
            return Err(PipelineConfigurationError::LimitExceeded(
                PipelineLimit::NodeCount,
            ));
        }
        if raw.nodes.is_empty() {
            return Err(PipelineConfigurationError::Invalid(
                "the pipeline must contain between 1 and 128 nodes",
            ));
        }
        if !valid_graph_id(&raw.entry_point) {
            return Err(PipelineConfigurationError::Invalid(
                "the pipeline entry point is malformed",
            ));
        }
        // Settings first: they see `recovery:`, which the next extract strips.
        let raw_settings = settings_definition::RawSettingsCatalog::extract(&mut raw.nodes)?;
        let raw_recovery = recovery_definition::RawRecoveryCatalog::extract(&mut raw.nodes)?;
        let (state, state_defaults, state_declaration_order, state_reducers) =
            raw_settings.declare_node_errors(validate_state(raw.state)?)?;
        let (nodes, node_ids) = parse_pipeline_nodes(raw.nodes, &state)?;
        if !node_ids.contains(&raw.entry_point) {
            return Err(PipelineConfigurationError::InvalidAt {
                place: "entry point".to_owned(),
                reason: format!("the node {} does not exist", quoted_name(&raw.entry_point)),
            });
        }
        for node in &nodes {
            for target in node.route_targets() {
                if target != "END" && !node_ids.contains(target) {
                    return Err(PipelineConfigurationError::InvalidAt {
                        place: node_place(node.id()),
                        reason: format!("the next node {} does not exist", quoted_name(target)),
                    });
                }
            }
        }
        for node in &nodes {
            if let PipelineNodeDefinition::Printer(printer) = node
                && node_ids.contains(&printer.reset_node_id())
            {
                return Err(PipelineConfigurationError::Invalid(
                    "a Printer reset node conflicts with a stored node identifier",
                ));
            }
        }
        let parallel_owned_nodes = validate_parallel_ownership(
            &nodes,
            &raw.entry_point,
            &raw.interrupt_before,
            &raw.interrupt_after,
        )?;
        let map_owned_nodes = validate_map_ownership(
            &nodes,
            &state,
            &raw.entry_point,
            &raw.interrupt_before,
            &raw.interrupt_after,
            &parallel_owned_nodes,
        )?;
        let recovery_owned = parallel_owned_nodes
            .union(&map_owned_nodes)
            .cloned()
            .collect();
        validate_overwrite_channels(&nodes, &state_reducers, &recovery_owned)?;
        validate_fanout_joins(&nodes, &state_reducers)?;
        let settings_targets = raw_settings.error_transition_targets();
        let settings = raw_settings.admit(&nodes, &state, &state_reducers, &recovery_owned)?;
        let recovery = raw_recovery.admit(
            &nodes,
            &state,
            &raw.entry_point,
            &recovery_owned,
            &settings_targets,
        )?;
        let interrupt_before = validate_static_interrupts(raw.interrupt_before, &node_ids)?;
        let interrupt_after = validate_static_interrupts(raw.interrupt_after, &node_ids)?;
        let definition_digest = fold_policy_digests(
            definition_digest(
                &raw.entry_point,
                &state,
                &state_defaults,
                &state_declaration_order,
                &nodes,
            ),
            &state_reducers,
            (&interrupt_before, &interrupt_after),
            (&recovery, &settings),
        );
        Ok(Self {
            recovery,
            settings,
            entry_point: raw.entry_point,
            state,
            state_defaults,
            state_declaration_order,
            state_reducers: Arc::new(state_reducers),
            nodes,
            parallel_owned_nodes,
            map_owned_nodes,
            definition_digest,
            interrupt_before,
            interrupt_after,
            // Unknown here: seed both copies, as before #1913.
            names_chat_history: true,
        })
    }

    #[must_use]
    /// Recover deterministic nodes, model checkpoints, or durable sandbox receipts.
    /// `pipeline_aliases`: the attachments Main froze as saved pipelines. An
    /// Agent node running one is a recovery frontier too (FU-249): its child
    /// resumes from its own checkpoint. An Agent node running a saved Agent is
    /// not here; [`Self::recovery_frontier_supported_with_agents`] admits one
    /// only where the inspect step proves where it stopped (FU-323a).
    pub(crate) fn recovery_frontier_supported(
        &self,
        pending: &[String],
        pipeline_aliases: &BTreeSet<String>,
    ) -> bool {
        self.recovery_frontier_supported_with_agents(pending, pipeline_aliases, &BTreeSet::new())
    }

    /// [`Self::recovery_frontier_supported`], also admitting an Agent node no
    /// fan-out owns whose attachment Main froze as a saved Agent
    /// (`agent_aliases`, FU-323a): it resumes from that Agent's own model
    /// checkpoint once the inspect step proves where it stopped
    /// (`session.rs` `prove_agent_frontier`). Only a root reclaim of this
    /// execution's own row passes any; every other caller passes none.
    #[must_use]
    pub(crate) fn recovery_frontier_supported_with_agents(
        &self,
        pending: &[String],
        pipeline_aliases: &BTreeSet<String>,
        agent_aliases: &BTreeSet<String>,
    ) -> bool {
        pending.iter().all(|id| {
            self.nodes.iter().any(|node| {
                node.id() == id
                    && !self.parallel_owned_nodes.contains(id)
                    && !self.map_owned_nodes.contains(id)
                    && (matches!(node, PipelineNodeDefinition::Application(agent)
                        if pipeline_aliases.contains(agent.selection().alias())
                            || agent_aliases.contains(agent.selection().alias()))
                        || matches!(
                            node,
                            PipelineNodeDefinition::Llm(_)
                                | PipelineNodeDefinition::Code(_)
                                | PipelineNodeDefinition::Http(_)
                                | PipelineNodeDefinition::Db(_)
                                | PipelineNodeDefinition::StateModifier(_)
                                | PipelineNodeDefinition::SplitOut(_)
                                | PipelineNodeDefinition::Aggregate(_)
                                | PipelineNodeDefinition::Decision(_)
                                | PipelineNodeDefinition::Router(_)
                                | PipelineNodeDefinition::Parallel(_)
                                | PipelineNodeDefinition::Map(_)
                        ))
            })
        })
    }

    /// The first pending Agent node no fan-out owns whose attachment Main did
    /// not freeze as a saved pipeline: it runs a saved Agent, which
    /// [`Self::recovery_frontier_supported`] never admits (FU-323 is the
    /// resume). Names the refusal; admits nothing.
    pub(crate) fn saved_agent_frontier_node<'a>(
        &self,
        pending: &'a [String],
        pipeline_aliases: &BTreeSet<String>,
    ) -> Option<&'a str> {
        self.saved_agent_frontier_node_with_agents(pending, pipeline_aliases, &BTreeSet::new())
    }

    /// [`Self::saved_agent_frontier_node`], skipping the nodes
    /// [`Self::recovery_frontier_supported_with_agents`] admits for
    /// `agent_aliases`: the refusal never names an admitted node.
    pub(crate) fn saved_agent_frontier_node_with_agents<'a>(
        &self,
        pending: &'a [String],
        pipeline_aliases: &BTreeSet<String>,
        agent_aliases: &BTreeSet<String>,
    ) -> Option<&'a str> {
        pending
            .iter()
            .find(|id| {
                !self.parallel_owned_nodes.contains(*id)
                    && !self.map_owned_nodes.contains(*id)
                    && self.nodes.iter().any(|node| {
                        node.id() == id.as_str()
                            && matches!(node, PipelineNodeDefinition::Application(agent)
                                if !pipeline_aliases.contains(agent.selection().alias())
                                    && !agent_aliases.contains(agent.selection().alias()))
                    })
            })
            .map(String::as_str)
    }

    /// Whether the definition holds a node `id` (PM-2 recovery walk).
    pub(crate) fn has_node(&self, id: &str) -> bool {
        self.nodes.iter().any(|node| node.id() == id)
    }

    /// Whether `id` is a fan-out node (a Parallel or a Map) no other fan-out
    /// owns: the only node a recovery walk's leaf may be parked on (PM-2).
    pub(crate) fn is_unowned_fanout(&self, id: &str) -> bool {
        !self.parallel_owned_nodes.contains(id)
            && !self.map_owned_nodes.contains(id)
            && self.nodes.iter().any(|node| {
                node.id() == id
                    && matches!(
                        node,
                        PipelineNodeDefinition::Parallel(_) | PipelineNodeDefinition::Map(_)
                    )
            })
    }

    /// Whether `id` is a direct toolkit/MCP node no fan-out owns: the leaf a
    /// recovery walk may stop at when a saved child was lost inside that
    /// node's journaled call (FU-248).
    pub(crate) fn is_unowned_direct_tool(&self, id: &str) -> bool {
        !self.parallel_owned_nodes.contains(id)
            && !self.map_owned_nodes.contains(id)
            && self.nodes.iter().any(|node| {
                node.id() == id && matches!(node, PipelineNodeDefinition::DirectTool(_))
            })
    }

    /// Whether the graph starts at an unowned direct toolkit/MCP node: a child
    /// lost inside that first call has saved no row yet, and its visit-scoped
    /// journal still decides the call (FU-248).
    pub(crate) fn starts_at_direct_tool(&self) -> bool {
        self.is_unowned_direct_tool(&self.entry_point)
    }

    /// Whether `id` is a Code node no fan-out owns: the leaf a recovery walk
    /// may stop at when a saved child the root's Agent node runs was lost
    /// inside that node's journaled attempt (W3-2b).
    pub(crate) fn is_unowned_code(&self, id: &str) -> bool {
        !self.parallel_owned_nodes.contains(id)
            && !self.map_owned_nodes.contains(id)
            && self
                .nodes
                .iter()
                .any(|node| node.id() == id && matches!(node, PipelineNodeDefinition::Code(_)))
    }

    /// The aliases the Agent nodes a Map or Parallel owns select (W3-2b C2).
    pub(crate) fn fanout_owned_application_aliases(&self) -> BTreeSet<&str> {
        self.nodes
            .iter()
            .filter_map(|node| match node {
                PipelineNodeDefinition::Application(agent)
                    if self.parallel_owned_nodes.contains(agent.id())
                        || self.map_owned_nodes.contains(agent.id()) =>
                {
                    Some(agent.selection().alias())
                }
                _ => None,
            })
            .collect()
    }

    /// Whether the graph starts at an unowned Code node: a saved child lost
    /// inside that first attempt has saved no row yet (W3-2b).
    pub(crate) fn starts_at_code(&self) -> bool {
        self.is_unowned_code(&self.entry_point)
    }

    /// The configuration digest Agent node `id` stamps on its child rows
    /// (PM-2 recovery walk).
    pub(crate) fn application_config_digest(&self, id: &str) -> Option<[u8; 32]> {
        self.nodes.iter().find_map(|node| match node {
            PipelineNodeDefinition::Application(agent) if agent.id() == id => {
                Some(agent.config_digest())
            }
            _ => None,
        })
    }

    /// The pending Agent nodes of a recovery frontier (FU-249): each one's
    /// child frontier is proven separately.
    pub(crate) fn application_frontier_nodes<'a>(&self, pending: &'a [String]) -> Vec<&'a str> {
        pending
            .iter()
            .filter(|id| {
                self.nodes.iter().any(|node| {
                    node.id() == id.as_str()
                        && matches!(node, PipelineNodeDefinition::Application(_))
                })
            })
            .map(String::as_str)
            .collect()
    }

    pub(crate) fn node_recovery_spec(
        &self,
        id: &str,
    ) -> Option<([u8; 32], super::node_recovery::NodeRecoveryPolicy)> {
        if self.parallel_owned_nodes.contains(id) || self.map_owned_nodes.contains(id) {
            return None;
        }
        let settings_policy = || {
            self.settings
                .get(id)
                .and_then(|admitted| admitted.settings.to_recovery_policy().ok())
                .unwrap_or_default()
        };
        match self.nodes.iter().find(|node| node.id() == id)? {
            PipelineNodeDefinition::Code(node) => Some((
                node.validated_digest(),
                self.recovery
                    .get(id)
                    .map_or_else(settings_policy, |binding| binding.policy.clone()),
            )),
            // FU-067: effectful direct tool nodes journal behind RecoverableNode.
            PipelineNodeDefinition::DirectTool(node) => {
                Some((node.config_digest(), settings_policy()))
            }
            // 5b-2: tool-free LLM nodes with settings journal behind RecoverableNode.
            PipelineNodeDefinition::Llm(node)
                if node.tool_selections().is_empty() && self.settings.get(id).is_some() =>
            {
                Some((node.config_digest(), settings_policy()))
            }
            // 5d-2: HTTP Request nodes always journal behind RecoverableNode.
            PipelineNodeDefinition::Http(node) => Some((node.config_digest(), settings_policy())),
            // 5e-3: DB Action nodes always journal behind RecoverableNode.
            PipelineNodeDefinition::Db(node) => Some((node.config_digest(), settings_policy())),
            _ => None,
        }
    }

    pub(crate) fn node_result_projector(
        &self,
        id: &str,
        execution_id: &str,
        generation: u64,
    ) -> Result<
        Option<Arc<dyn super::node_recovery_runtime::NodeResultRecovery>>,
        PipelineConfigurationError,
    > {
        if self.parallel_owned_nodes.contains(id) || self.map_owned_nodes.contains(id) {
            return Ok(None);
        }
        match self.nodes.iter().find(|node| node.id() == id) {
            Some(PipelineNodeDefinition::Code(node)) => {
                let legacy_first_attempt = self.recovery.get(id).is_none()
                    && !self
                        .settings
                        .get(id)
                        .is_some_and(|admitted| admitted.settings.retry_on_fail);
                let projector = super::code_runtime::CodeCommittedProjector::new(
                    node.clone(),
                    self.declared_variable_types(),
                    execution_id.to_owned(),
                    generation,
                    legacy_first_attempt,
                )
                .map_err(|_| {
                    PipelineConfigurationError::Invalid(
                        "The original Code result contract is invalid.",
                    )
                })?;
                Ok(Some(Arc::new(projector)))
            }
            // FU-067: read-only owning result projector for direct tool recovery cards.
            Some(PipelineNodeDefinition::DirectTool(node)) => {
                let projector = super::direct_tool::DirectToolCommittedProjector::new(
                    node.clone(),
                    self.declared_variable_types(),
                    execution_id.to_owned(),
                    generation,
                )
                .map_err(|_| {
                    PipelineConfigurationError::Invalid(
                        "The original direct-tool result contract is invalid.",
                    )
                })?;
                Ok(Some(Arc::new(projector)))
            }
            // 5d-2: read-only owning result projector for HTTP Request recovery cards.
            Some(PipelineNodeDefinition::Http(node)) => {
                let projector = HttpActionCommittedProjector::new(
                    node.clone(),
                    self.declared_variable_types(),
                    execution_id.to_owned(),
                    generation,
                )
                .map_err(|_| {
                    PipelineConfigurationError::Invalid(
                        "The original HTTP action result contract is invalid.",
                    )
                })?;
                Ok(Some(Arc::new(projector)))
            }
            // 5e-3: read-only owning result projector for DB Action recovery cards.
            Some(PipelineNodeDefinition::Db(node)) => {
                let projector = DbActionCommittedProjector::new(
                    node.clone(),
                    self.declared_variable_types(),
                    execution_id.to_owned(),
                    generation,
                )
                .map_err(|_| {
                    PipelineConfigurationError::Invalid(
                        "The original DB action result contract is invalid.",
                    )
                })?;
                Ok(Some(Arc::new(projector)))
            }
            _ => Ok(None),
        }
    }

    pub(crate) fn entry_point(&self) -> &str {
        &self.entry_point
    }

    #[must_use]
    pub(crate) fn node_count(&self) -> usize {
        self.nodes.len()
    }

    #[must_use]
    pub(crate) const fn definition_digest(&self) -> [u8; 32] {
        self.definition_digest
    }

    pub(crate) fn has_static_interrupts(&self) -> bool {
        !self.interrupt_before.is_empty() || !self.interrupt_after.is_empty()
    }

    /// Whether the pipeline authors any `interrupt_after` node. Any such node
    /// may terminate the graph dynamically (e.g. direct `END`, `settings.error_transition: END`,
    /// or `with_goto([END])`), leaving a paused checkpoint with `pending_nodes: []`.
    pub(crate) const fn has_static_after(&self) -> bool {
        !self.interrupt_after.is_empty()
    }

    pub(crate) fn static_pause_catalog(&self) -> StaticPauseCatalog {
        self.static_pause_catalog_with(false)
    }

    /// The authored pauses of a saved pipeline run as an ordinary Agent's
    /// tool (#3424): the stored `interrupt_before`/`interrupt_after` entries
    /// and, as `after` pauses, every Printer node.
    ///
    /// Such a tool has no Printer continuation of its own: its pauses reach
    /// the person through the static tool inventory, as a card in the
    /// Agent's chat, and resume on the reply through the static tool resume.
    /// A Printer's pause is exactly that shape: the checkpoint written after
    /// the Printer ran, whose only pending node is the Printer's reset node.
    pub(crate) fn saved_tool_static_pause_catalog(&self) -> StaticPauseCatalog {
        self.static_pause_catalog_with(true)
    }

    fn static_pause_catalog_with(&self, printers_as_after: bool) -> StaticPauseCatalog {
        let mut after = self.interrupt_after.clone();
        if printers_as_after {
            after.extend(
                self.nodes
                    .iter()
                    .filter(|node| matches!(node, PipelineNodeDefinition::Printer(_)))
                    .map(|node| node.id().to_owned()),
            );
        }
        StaticPauseCatalog::from_definition(
            self.definition_digest,
            &self.interrupt_before,
            &after,
            self.nodes.iter().map(|node| {
                let mut targets: Vec<String> = match node {
                    PipelineNodeDefinition::Printer(printer) => vec![printer.reset_node_id()],
                    _ => node
                        .route_targets()
                        .into_iter()
                        .map(str::to_owned)
                        .collect(),
                };
                // 5b-1: a routed failure resumes into its error route (or END).
                if let Some(target) = self.settings.error_transition(node.id())
                    && !targets.iter().any(|known| known == target)
                {
                    targets.push(target.to_owned());
                }
                (
                    node.id().to_owned(),
                    node.config_digest(),
                    targets,
                    !printers_as_after && matches!(node, PipelineNodeDefinition::Printer(_)),
                )
            }),
        )
    }

    pub(crate) fn printer_pause_catalog(&self) -> PrinterPauseCatalog {
        PrinterPauseCatalog::from_definition(
            self.definition_digest,
            self.nodes.iter().filter_map(|node| match node {
                PipelineNodeDefinition::Printer(node) => Some(node.clone()),
                _ => None,
            }),
        )
    }

    pub(crate) fn resolve_legacy_toolkit_aliases(&mut self, aliases: &BTreeMap<String, String>) {
        for node in &mut self.nodes {
            match node {
                PipelineNodeDefinition::DirectTool(node) => {
                    node.resolve_legacy_toolkit_aliases(aliases);
                }
                PipelineNodeDefinition::Llm(node) => node.resolve_legacy_toolkit_aliases(aliases),
                PipelineNodeDefinition::Application(_)
                | PipelineNodeDefinition::Parallel(_)
                | PipelineNodeDefinition::Map(_)
                | PipelineNodeDefinition::Decision(_)
                | PipelineNodeDefinition::Hitl(_)
                | PipelineNodeDefinition::Http(_)
                | PipelineNodeDefinition::Db(_)
                | PipelineNodeDefinition::Printer(_)
                | PipelineNodeDefinition::Router(_)
                | PipelineNodeDefinition::Code(_)
                | PipelineNodeDefinition::StateModifier(_)
                | PipelineNodeDefinition::SplitOut(_)
                | PipelineNodeDefinition::Aggregate(_) => {}
            }
        }
    }

    /// Exact node-scoped toolkit selections, retained without credentials.
    pub(crate) fn llm_tool_selections(&self) -> impl Iterator<Item = &LlmToolkitSelection> {
        self.nodes.iter().flat_map(|node| match node {
            PipelineNodeDefinition::Llm(node) => node.tool_selections(),
            PipelineNodeDefinition::Application(_)
            | PipelineNodeDefinition::Parallel(_)
            | PipelineNodeDefinition::Map(_)
            | PipelineNodeDefinition::Decision(_)
            | PipelineNodeDefinition::DirectTool(_)
            | PipelineNodeDefinition::Hitl(_)
            | PipelineNodeDefinition::Http(_)
            | PipelineNodeDefinition::Db(_)
            | PipelineNodeDefinition::Printer(_)
            | PipelineNodeDefinition::Router(_)
            | PipelineNodeDefinition::Code(_)
            | PipelineNodeDefinition::StateModifier(_)
            | PipelineNodeDefinition::SplitOut(_)
            | PipelineNodeDefinition::Aggregate(_) => &[],
        })
    }

    /// Exact selected actions resolved by direct Toolkit or MCP nodes.
    pub(crate) fn direct_tool_selections(&self) -> impl Iterator<Item = &DirectToolSelection> {
        self.nodes.iter().filter_map(|node| match node {
            PipelineNodeDefinition::DirectTool(node) => Some(node.selection()),
            PipelineNodeDefinition::Application(_)
            | PipelineNodeDefinition::Parallel(_)
            | PipelineNodeDefinition::Map(_)
            | PipelineNodeDefinition::Decision(_)
            | PipelineNodeDefinition::Hitl(_)
            | PipelineNodeDefinition::Http(_)
            | PipelineNodeDefinition::Db(_)
            | PipelineNodeDefinition::Llm(_)
            | PipelineNodeDefinition::Printer(_)
            | PipelineNodeDefinition::Router(_)
            | PipelineNodeDefinition::Code(_)
            | PipelineNodeDefinition::StateModifier(_)
            | PipelineNodeDefinition::SplitOut(_)
            | PipelineNodeDefinition::Aggregate(_) => None,
        })
    }

    /// Pair an admitted node path with its exact saved participant selection.
    pub(crate) fn application_node_digest(&self, node_id: &str) -> Option<[u8; 32]> {
        self.nodes.iter().find_map(|node| match node {
            PipelineNodeDefinition::Application(node) if node.id() == node_id => {
                Some(node.config_digest())
            }
            _ => None,
        })
    }

    pub(crate) fn application_nodes(
        &self,
    ) -> impl Iterator<Item = (&str, &PipelineApplicationSelection)> {
        self.nodes.iter().filter_map(|node| match node {
            PipelineNodeDefinition::Application(node) => Some((node.id(), node.selection())),
            _ => None,
        })
    }

    /// Admitted node identifiers that can own an ADK subgraph thread.
    pub(crate) fn application_node_ids(&self) -> impl Iterator<Item = &str> {
        self.nodes.iter().filter_map(|node| match node {
            PipelineNodeDefinition::Application(node) => Some(node.id()),
            _ => None,
        })
    }

    /// The inline LLM nodes a fan-out owns as children (a fixed Parallel's
    /// branches, a Map's worker): each runs in its own child checkpoint
    /// family, like an Agent child.
    pub(crate) fn parallel_llm_branch_ids(&self) -> impl Iterator<Item = &str> {
        self.nodes.iter().filter_map(|node| match node {
            PipelineNodeDefinition::Llm(node)
                if self.parallel_owned_nodes.contains(node.id())
                    || self.map_owned_nodes.contains(node.id()) =>
            {
                Some(node.id())
            }
            _ => None,
        })
    }

    /// Exact saved-application participants selected by Agent nodes.
    pub(crate) fn application_selections(
        &self,
    ) -> impl Iterator<Item = &PipelineApplicationSelection> {
        self.nodes.iter().filter_map(|node| match node {
            PipelineNodeDefinition::Application(node) => Some(node.selection()),
            PipelineNodeDefinition::Decision(_)
            | PipelineNodeDefinition::Parallel(_)
            | PipelineNodeDefinition::Map(_)
            | PipelineNodeDefinition::DirectTool(_)
            | PipelineNodeDefinition::Hitl(_)
            | PipelineNodeDefinition::Http(_)
            | PipelineNodeDefinition::Db(_)
            | PipelineNodeDefinition::Llm(_)
            | PipelineNodeDefinition::Printer(_)
            | PipelineNodeDefinition::Router(_)
            | PipelineNodeDefinition::Code(_)
            | PipelineNodeDefinition::StateModifier(_)
            | PipelineNodeDefinition::SplitOut(_)
            | PipelineNodeDefinition::Aggregate(_) => None,
        })
    }

    #[must_use]
    pub(crate) fn has_llm_nodes(&self) -> bool {
        self.nodes.iter().any(|node| {
            matches!(
                node,
                PipelineNodeDefinition::Decision(_) | PipelineNodeDefinition::Llm(_)
            )
        })
    }

    #[must_use]
    pub(crate) fn has_direct_tool_nodes(&self) -> bool {
        self.nodes
            .iter()
            .any(|node| matches!(node, PipelineNodeDefinition::DirectTool(_)))
    }

    #[must_use]
    pub(crate) fn has_hitl_nodes(&self) -> bool {
        self.nodes
            .iter()
            .any(|node| matches!(node, PipelineNodeDefinition::Hitl(_)))
    }

    /// Whether this pipeline holds a Printer node. The compiler pauses after
    /// every Printer (`collect_interrupt_targets`), so a Printer is a pause
    /// even though it is not a stored `interrupt_before`/`interrupt_after`
    /// entry and [`Self::has_static_interrupts`] does not count it (#3424).
    #[must_use]
    pub(crate) fn has_printer_nodes(&self) -> bool {
        self.first_printer_node().is_some()
    }

    /// The first Printer node in document order, when this pipeline holds one.
    #[must_use]
    pub(crate) fn first_printer_node(&self) -> Option<&str> {
        self.nodes
            .iter()
            .find(|node| matches!(node, PipelineNodeDefinition::Printer(_)))
            .map(PipelineNodeDefinition::id)
    }

    /// Whether `node` names one of this pipeline's Printer nodes.
    #[must_use]
    pub(crate) fn is_printer_node(&self, node: &str) -> bool {
        self.nodes.iter().any(|candidate| {
            matches!(candidate, PipelineNodeDefinition::Printer(_)) && candidate.id() == node
        })
    }

    #[must_use]
    pub(crate) fn has_code_nodes(&self) -> bool {
        self.nodes
            .iter()
            .any(|node| matches!(node, PipelineNodeDefinition::Code(_)))
    }

    #[must_use]
    pub(crate) fn has_code_debug(&self) -> bool {
        self.nodes.iter().any(|node| match node {
            PipelineNodeDefinition::Code(code) => code.debug(),
            _ => false,
        })
    }

    #[must_use]
    pub(crate) fn has_code_workspace(&self) -> bool {
        self.nodes.iter().any(|node| match node {
            PipelineNodeDefinition::Code(code) => code.has_workspace(),
            _ => false,
        })
    }

    #[must_use]
    pub(crate) fn has_platform_broker(&self) -> bool {
        self.nodes.iter().any(|node| match node {
            PipelineNodeDefinition::Code(code) => code.platform_client(),
            _ => false,
        })
    }

    #[must_use]
    pub(crate) fn has_http_nodes(&self) -> bool {
        self.nodes
            .iter()
            .any(|node| matches!(node, PipelineNodeDefinition::Http(_)))
    }

    #[must_use]
    pub(crate) fn has_db_nodes(&self) -> bool {
        self.nodes
            .iter()
            .any(|node| matches!(node, PipelineNodeDefinition::Db(_)))
    }

    #[must_use]
    pub(crate) fn is_fanout_owned_node(&self, id: &str) -> bool {
        self.parallel_owned_nodes.contains(id) || self.map_owned_nodes.contains(id)
    }

    /// Whether any non-fan-out-owned LLM node selects the `ask_user` internal tool.
    #[must_use]
    pub(crate) fn has_unowned_ask_user_selection(&self) -> bool {
        self.nodes.iter().any(|node| match node {
            PipelineNodeDefinition::Llm(llm) if !self.is_fanout_owned_node(llm.id()) => {
                llm.tool_selections().iter().any(|selection| {
                    selection.alias() == crate::agents::internal_tools::ASK_USER_TOOLSET_NAME
                })
            }
            _ => false,
        })
    }

    /// Whether any non-fan-out-owned LLM or direct tool node can hit a
    /// sensitive-tool approval pause.
    #[must_use]
    pub(crate) fn has_unowned_sensitive_tool(
        &self,
        is_sensitive_llm: impl Fn(&str, &str) -> bool,
        is_sensitive_llm_alias: impl Fn(&str) -> bool,
        is_sensitive_direct: impl Fn(&DirectToolSelection) -> bool,
    ) -> bool {
        self.nodes.iter().any(|node| match node {
            PipelineNodeDefinition::Llm(llm) if !self.is_fanout_owned_node(llm.id()) => {
                llm.tool_selections().iter().any(|selection| {
                    if selection.tools().is_empty() {
                        is_sensitive_llm_alias(selection.alias())
                    } else {
                        selection
                            .tools()
                            .iter()
                            .any(|tool| is_sensitive_llm(selection.alias(), tool))
                    }
                })
            }
            PipelineNodeDefinition::DirectTool(direct)
                if !self.is_fanout_owned_node(direct.id()) =>
            {
                is_sensitive_direct(direct.selection())
            }
            _ => false,
        })
    }

    /// Whether a node asks before it runs under the discovery floor
    /// (ADR-0080): a node that is not a tool call and changes something.
    /// `unowned_only` leaves out the members of a `Parallel` or a `Map`.
    #[must_use]
    pub(crate) fn has_floor_gated_node(&self, unowned_only: bool) -> bool {
        self.nodes.iter().any(|node| {
            elitea_agent_runtime::discovery_floor::pipeline_node_asks_as(node.wire_type()).is_some()
                && !(unowned_only && self.is_fanout_owned_node(node.id()))
        })
    }

    /// Whether any non-fan-out-owned LLM or direct tool node can hit a
    /// delegated MCP authorization pause.
    #[must_use]
    pub(crate) fn has_unowned_delegated_auth(
        &self,
        is_auth_required: impl Fn(&str, &str) -> bool,
        is_auth_required_alias: impl Fn(&str) -> bool,
    ) -> bool {
        self.nodes.iter().any(|node| match node {
            PipelineNodeDefinition::Llm(llm) if !self.is_fanout_owned_node(llm.id()) => {
                llm.tool_selections().iter().any(|selection| {
                    if selection.tools().is_empty() {
                        is_auth_required_alias(selection.alias())
                    } else {
                        selection
                            .tools()
                            .iter()
                            .any(|tool| is_auth_required(selection.alias(), tool))
                    }
                })
            }
            PipelineNodeDefinition::DirectTool(direct)
                if !self.is_fanout_owned_node(direct.id()) =>
            {
                is_auth_required(direct.selection().alias(), direct.selection().tool())
            }
            _ => false,
        })
    }

    /// Whether every delegated-auth tool name is covered by at least one
    /// fan-out-owned node, keeping ownership classification fail-closed when
    /// an entry cannot be attributed to a single node.
    #[must_use]
    pub(crate) fn fanout_owned_tool_names(&self) -> BTreeSet<(&str, &str)> {
        let mut owned = BTreeSet::new();
        for node in &self.nodes {
            match node {
                PipelineNodeDefinition::Llm(llm) if self.is_fanout_owned_node(llm.id()) => {
                    for selection in llm.tool_selections() {
                        for tool in selection.tools() {
                            owned.insert((selection.alias(), tool.as_str()));
                        }
                    }
                }
                PipelineNodeDefinition::DirectTool(direct)
                    if self.is_fanout_owned_node(direct.id()) =>
                {
                    owned.insert((direct.selection().alias(), direct.selection().tool()));
                }
                _ => {}
            }
        }
        owned
    }

    fn unowned_code_definitions(&self) -> impl Iterator<Item = &CodeNodeDefinition> {
        self.nodes.iter().filter_map(|node| match node {
            PipelineNodeDefinition::Code(code) if !self.is_fanout_owned_node(code.id()) => {
                Some(code)
            }
            _ => None,
        })
    }

    /// The ids of the unowned Code nodes this definition declares (excluding Map/Parallel children).
    #[must_use]
    pub(crate) fn unowned_code_node_ids(&self) -> BTreeSet<String> {
        self.unowned_code_definitions()
            .map(|code| code.id().to_owned())
            .collect()
    }

    #[must_use]
    pub(crate) fn has_unowned_code_nodes(&self) -> bool {
        self.unowned_code_definitions().next().is_some()
    }

    #[must_use]
    pub(crate) fn has_unowned_code_debug(&self) -> bool {
        self.unowned_code_definitions()
            .any(CodeNodeDefinition::debug)
    }

    #[must_use]
    pub(crate) fn has_unowned_code_workspace(&self) -> bool {
        self.unowned_code_definitions()
            .any(CodeNodeDefinition::has_workspace)
    }

    #[must_use]
    pub(crate) fn has_unowned_platform_broker(&self) -> bool {
        self.unowned_code_definitions()
            .any(CodeNodeDefinition::platform_client)
    }

    /// The ids of the Code nodes this definition declares (W3-2b).
    #[must_use]
    pub(crate) fn code_node_ids(&self) -> BTreeSet<String> {
        self.nodes
            .iter()
            .filter(|node| matches!(node, PipelineNodeDefinition::Code(_)))
            .map(|node| node.id().to_owned())
            .collect()
    }

    /// The ids of the top-level HTTP Request nodes this definition declares (5d-3).
    #[must_use]
    pub(crate) fn http_node_ids(&self) -> BTreeSet<String> {
        self.nodes
            .iter()
            .filter(|node| {
                matches!(node, PipelineNodeDefinition::Http(_))
                    && !self.parallel_owned_nodes.contains(node.id())
                    && !self.map_owned_nodes.contains(node.id())
            })
            .map(|node| node.id().to_owned())
            .collect()
    }

    /// The ids of the top-level DB Action nodes this definition declares (5e-4).
    #[must_use]
    pub(crate) fn db_node_ids(&self) -> BTreeSet<String> {
        self.nodes
            .iter()
            .filter(|node| {
                matches!(node, PipelineNodeDefinition::Db(_))
                    && !self.parallel_owned_nodes.contains(node.id())
                    && !self.map_owned_nodes.contains(node.id())
            })
            .map(|node| node.id().to_owned())
            .collect()
    }

    /// Q2 (W3-2b): the language and platform-client flag of each Code node
    /// this definition declares, each node once.
    pub(super) fn code_languages(&self) -> Vec<(super::code::CodeLanguage, bool)> {
        self.nodes
            .iter()
            .filter_map(|node| match node {
                PipelineNodeDefinition::Code(code) => {
                    Some((code.language(), code.platform_client()))
                }
                _ => None,
            })
            .collect()
    }

    #[must_use]
    pub(crate) fn has_application_nodes(&self) -> bool {
        self.nodes
            .iter()
            .any(|node| matches!(node, PipelineNodeDefinition::Application(_)))
    }

    pub(crate) fn llm_toolkit_aliases(&self) -> BTreeSet<String> {
        self.llm_tool_selections()
            .map(|selection| selection.alias().to_owned())
            .collect()
    }

    pub(crate) fn runtime_toolkit_aliases(&self) -> BTreeSet<String> {
        self.llm_toolkit_aliases()
            .into_iter()
            .chain(
                self.direct_tool_selections()
                    .map(|selection| selection.alias().to_owned()),
            )
            .chain(
                self.application_selections()
                    .map(|selection| selection.alias().to_owned()),
            )
            .collect()
    }

    /// Compile this immutable definition into one invocation-owned graph agent.
    pub(crate) fn compile(
        &self,
        agent_name: &str,
        checkpointer: Arc<dyn Checkpointer>,
        resume: Option<PipelineResume>,
    ) -> Result<GraphAgent, PipelineConfigurationError> {
        self.compile_with_runtime(
            agent_name,
            checkpointer,
            resume,
            &PipelineNodeRuntimes::default(),
        )
    }

    /// Compile with the invocation-owned model/tool factory required by LLM
    /// nodes. Pure/control graphs keep using [`Self::compile`].
    pub(crate) fn compile_with_llm_runtime(
        &self,
        agent_name: &str,
        checkpointer: Arc<dyn Checkpointer>,
        resume: Option<PipelineResume>,
        llm_factory: Option<&Arc<dyn PipelineLlmAgentFactory>>,
    ) -> Result<GraphAgent, PipelineConfigurationError> {
        self.compile_with_runtime(
            agent_name,
            checkpointer,
            resume,
            &PipelineNodeRuntimes::new(llm_factory.cloned(), None, None),
        )
    }

    /// The static pauses: `interrupt_before`, and after every Printer node and `interrupt_after`.
    fn collect_interrupt_targets(&self) -> (Vec<&str>, Vec<&str>) {
        let before: Vec<&str> = self.interrupt_before.iter().map(String::as_str).collect();
        let mut after = self
            .nodes
            .iter()
            .filter_map(|node| match node {
                PipelineNodeDefinition::Printer(node) => Some(node.id()),
                _ => None,
            })
            .collect::<Vec<_>>();
        after.extend(self.interrupt_after.iter().map(String::as_str));
        after.sort_unstable();
        after.dedup();
        (before, after)
    }

    /// The static pauses: `interrupt_before`, and after every Printer node and `interrupt_after`.
    fn with_interrupts(&self, mut builder: GraphAgentBuilder) -> GraphAgentBuilder {
        let (before_interrupts, after_interrupts) = self.collect_interrupt_targets();
        if !before_interrupts.is_empty() {
            builder = builder.interrupt_before(&before_interrupts);
        }
        if !after_interrupts.is_empty() {
            builder = builder.interrupt_after(&after_interrupts);
        }
        builder
    }

    fn prepare_root_runtime(
        &self,
        agent_name: &str,
        checkpointer: Arc<dyn Checkpointer>,
        resume: Option<&PipelineResume>,
        runtimes: &PipelineNodeRuntimes,
    ) -> Result<
        (
            Arc<dyn Checkpointer>,
            PipelineNodeRuntimes,
            StateSchema,
            bool,
        ),
        PipelineConfigurationError,
    > {
        if !valid_graph_id(agent_name) {
            return Err(PipelineConfigurationError::Invalid(
                "the pipeline agent name is malformed",
            ));
        }
        // FU-249: a saved child pipeline's Parallel binds through the run's
        // binding; without one (a pipeline run as an Agent's tool) it is refused.
        if runtimes.parallel.is_none() {
            refuse_child_parallel(runtimes)?;
        }
        let (checkpointer, bound_runtimes) =
            self.bind_parallel_authority(checkpointer, runtimes)?;
        let checkpointer: Arc<dyn Checkpointer> = Arc::new(StaticResumeCheckpointer::new(
            bound_runtimes.scoped_checkpointer(checkpointer)?,
            resume
                .map(PipelineResume::static_after_checkpoints)
                .unwrap_or_default(),
        ));
        let state_schema = self.state_schema(self.runtime_channels());
        // A root HITL decision directly to END runs no data-producing node.
        // Preserve its terminal value without presenting it as a new generation.
        let reuses_result = resume
            .and_then(PipelineResume::terminal_decision)
            .is_some_and(|(id, action)| {
                self.nodes.iter().any(|node| {
                    matches!(node, PipelineNodeDefinition::Hitl(hitl)
                    if hitl.id() == id && hitl.route(action) == Some("END"))
                })
            });
        Ok((checkpointer, bound_runtimes, state_schema, reuses_result))
    }

    fn bind_root_nodes(
        &self,
        mut builder: PipelineGraphBuilder,
        runtimes: &PipelineNodeRuntimes,
        node_checkpointer: &Arc<dyn Checkpointer>,
    ) -> Result<PipelineGraphBuilder, PipelineConfigurationError> {
        for node in self.nodes.iter().filter(|node| {
            !self.parallel_owned_nodes.contains(node.id())
                && !self.map_owned_nodes.contains(node.id())
        }) {
            builder = self.bind_node(builder, node, runtimes, node_checkpointer)?;
        }
        Ok(builder
            .node(PipelineFinishedTurnNode)
            .edge(FINISHED_TURN_NODE, END))
    }

    fn initial_state(&self, runtimes: &PipelineNodeRuntimes) -> InitialState {
        InitialState {
            defaults: {
                let mut defaults = self.state_defaults.clone();
                if let Some(visit) = &runtimes.tool_visit {
                    defaults.insert(
                        APPLICATION_VISIT_STATE_KEY.to_owned(),
                        serde_json::Value::String(visit.as_ref().clone()),
                    );
                }
                defaults
            },
            reducers: Arc::clone(&self.state_reducers),
            context_view: runtimes.context_view.clone(),
            declares_messages: self.state.contains_key("messages"),
            names_chat_history: self.names_chat_history,
        }
    }

    fn root_output_mapper(
        &self,
        agent_name: &str,
        reuses_result: bool,
        emit_state_trace: bool,
    ) -> super::agent::RootOutputMapper {
        let result_policy = self.result_policy();
        let pipeline_name = agent_name.to_owned();
        Arc::new(move |state| {
            let mut events = Vec::with_capacity(2);
            if emit_state_trace
                && let Some(state_event) =
                    super::pipeline_node_trace::PipelineStateEvent::build_event(
                        &pipeline_name,
                        state,
                    )
            {
                events.push(state_event);
            }
            let mut event = pipeline_completion_event_from_state(state, &result_policy);
            if reuses_result {
                event.provider_metadata.insert(
                    super::agent::PIPELINE_REUSED_RESULT_METADATA_KEY.to_owned(),
                    "v1".to_owned(),
                );
            }
            events.push(event);
            events
        })
    }

    /// Compile with invocation-owned model and direct-tool runtimes into a root [`super::agent::EliteaGraphAgent`]
    /// whose execution enforces [`PIPELINE_RECURSION_LIMIT`].
    pub(crate) fn compile_agent_with_runtime(
        &self,
        agent_name: &str,
        checkpointer: Arc<dyn Checkpointer>,
        resume: Option<PipelineResume>,
        runtimes: &PipelineNodeRuntimes,
    ) -> Result<super::agent::EliteaGraphAgent, PipelineConfigurationError> {
        let (checkpointer, bound_runtimes, state_schema, reuses_result) =
            self.prepare_root_runtime(agent_name, checkpointer, resume.as_ref(), runtimes)?;
        let runtimes = &bound_runtimes;
        let node_checkpointer = Arc::clone(&checkpointer);
        let builder = self.bind_root_nodes(
            PipelineGraphBuilder {
                result_trace: self.result_trace_outputs(),
                reducers: self.typed_reducers(),
                target: PipelineGraphTarget::Direct(
                    StateGraph::new(state_schema.clone()).add_edge(START, &self.entry_point),
                ),
            },
            runtimes,
            &node_checkpointer,
        )?;
        let mut compiled = builder
            .into_direct()?
            .compile()
            .map_err(PipelineConfigurationError::Graph)?
            .with_checkpointer_arc(Arc::new(FinishedTurnCheckpointer {
                inner: checkpointer,
            }))
            .with_recursion_limit(PIPELINE_RECURSION_LIMIT)
            .with_max_concurrency(1);
        let (before_interrupts, after_interrupts) = self.collect_interrupt_targets();
        if !before_interrupts.is_empty() {
            compiled = compiled.with_interrupt_before(&before_interrupts);
        }
        if !after_interrupts.is_empty() {
            compiled = compiled.with_interrupt_after(&after_interrupts);
        }
        let (before_callback, input_mapper): (
            Option<super::agent::RootBeforeCallback>,
            super::agent::RootInputMapper,
        ) = if let Some(resume) = resume {
            let resume_state = resume_state_with_visit(resume, runtimes.tool_visit.as_deref());
            (
                None,
                Arc::new(move |context| invocation_state(context, None, Some(&resume_state))),
            )
        } else {
            let initial = Arc::new(self.initial_state(runtimes));
            let entry_point = self.entry_point.clone();
            let before_callback: super::agent::RootBeforeCallback = Arc::new(move |context| {
                let checkpointer = Arc::clone(&node_checkpointer);
                let schema = state_schema.clone();
                let initial = Arc::clone(&initial);
                let entry_point = entry_point.clone();
                Box::pin(async move {
                    ensure_initial_checkpoint(
                        checkpointer.as_ref(),
                        &schema,
                        &initial,
                        &entry_point,
                        context.as_ref(),
                    )
                    .await
                })
            });
            (Some(before_callback), Arc::new(|_| State::new()))
        };
        Ok(super::agent::EliteaGraphAgent::from_direct(
            agent_name,
            "Elitea stored pipeline",
            super::agent::DirectRootGraph {
                graph: Arc::new(compiled),
                before_callback,
                input_mapper,
                output_mapper: self.root_output_mapper(
                    agent_name,
                    reuses_result,
                    runtimes.events.is_some(),
                ),
            },
        )
        .with_state_trace(runtimes.events.is_some()))
    }

    /// Compile with invocation-owned model and direct-tool runtimes.
    pub(crate) fn compile_with_runtime(
        &self,
        agent_name: &str,
        checkpointer: Arc<dyn Checkpointer>,
        resume: Option<PipelineResume>,
        runtimes: &PipelineNodeRuntimes,
    ) -> Result<GraphAgent, PipelineConfigurationError> {
        let (checkpointer, bound_runtimes, state_schema, reuses_result) =
            self.prepare_root_runtime(agent_name, checkpointer, resume.as_ref(), runtimes)?;
        let runtimes = &bound_runtimes;
        let output_mapper =
            self.root_output_mapper(agent_name, reuses_result, runtimes.events.is_some());
        let node_checkpointer = Arc::clone(&checkpointer);
        let builder = self.bind_root_nodes(
            PipelineGraphBuilder {
                result_trace: self.result_trace_outputs(),
                reducers: self.typed_reducers(),
                target: PipelineGraphTarget::Agent(Box::new(
                    GraphAgent::builder(agent_name)
                        .description("Elitea stored pipeline")
                        .state_schema(state_schema.clone())
                        .edge(START, &self.entry_point)
                        .checkpointer_arc(Arc::new(FinishedTurnCheckpointer {
                            inner: checkpointer,
                        }))
                        .recursion_limit(PIPELINE_RECURSION_LIMIT)
                        .max_concurrency(1)
                        .output_mapper(move |state| output_mapper(state)),
                )),
            },
            runtimes,
            &node_checkpointer,
        )?;
        let mut builder = self.with_interrupts(builder.into_agent()?);
        if let Some(resume) = resume {
            let resume_state = resume_state_with_visit(resume, runtimes.tool_visit.as_deref());
            builder = builder
                .input_mapper(move |context| invocation_state(context, None, Some(&resume_state)));
        } else {
            builder = with_initial_checkpoint(
                builder,
                node_checkpointer,
                state_schema,
                self.initial_state(runtimes),
                self.entry_point.clone(),
            );
        }
        builder.build().map_err(PipelineConfigurationError::Graph)
    }

    /// Compile this definition for one exact saved-pipeline participant.
    ///
    /// The child keeps the same claim-fenced checkpointer but receives a
    /// namespaced thread from ADK [`SubgraphNode`](adk_rust::graph::subgraph::SubgraphNode).
    /// A compiler-owned terminal node projects the same public result policy
    /// into `elitea_response`, which is the only business result shared back to
    /// the parent Agent node.
    pub(crate) fn compile_subgraph_with_runtime(
        &self,
        checkpointer: Arc<dyn Checkpointer>,
        runtimes: &PipelineNodeRuntimes,
    ) -> Result<CompiledGraph, PipelineConfigurationError> {
        // A child restore re-merges its parent-mapped input through each
        // channel reducer, so typed channels would reduce twice (v1).
        // D3: the settings-owned `node_errors` channel is exempt. It is never
        // mapped in from (or out to) the parent (C4), so it never reduces twice.
        if self
            .state_reducers
            .keys()
            .any(|key| !self.settings.owns_key(key))
        {
            return Err(PipelineConfigurationError::Unsupported(
                "typed state reducers are not supported in a nested pipeline",
            ));
        }
        let (checkpointer, bound_runtimes) =
            self.bind_parallel_authority(checkpointer, runtimes)?;
        let runtimes = &bound_runtimes;
        let checkpointer = runtimes.scoped_checkpointer(checkpointer)?;
        let state_schema = self.state_schema(self.runtime_channels());
        let result_policy = self.result_policy();
        // A completed no-op step persists initialized child input before any
        // business node starts. Existing checkpoints retain their own frontier.
        let graph = StateGraph::new(state_schema)
            .add_node(PipelineSubgraphEntryNode)
            .add_edge(START, SUBGRAPH_ENTRY_NODE)
            .add_edge(SUBGRAPH_ENTRY_NODE, &self.entry_point);
        let mut builder = PipelineGraphBuilder {
            target: PipelineGraphTarget::Subgraph {
                graph,
                terminal: SUBGRAPH_RESULT_NODE,
            },
            result_trace: self.result_trace_outputs(),
            reducers: None,
        };
        for node in self.nodes.iter().filter(|node| {
            !self.parallel_owned_nodes.contains(node.id())
                && !self.map_owned_nodes.contains(node.id())
        }) {
            builder = self.bind_node(builder, node, runtimes, &checkpointer)?;
            if node.route_targets().is_empty() {
                builder = builder.edge(node.id(), END);
            }
        }
        builder = builder.node(PipelineSubgraphResultNode { result_policy });
        let printer_interrupts = self
            .nodes
            .iter()
            .filter_map(|node| match node {
                PipelineNodeDefinition::Printer(node) => Some(node.id()),
                _ => None,
            })
            .collect::<Vec<_>>();
        let mut graph =
            exclusive_transitions(builder.into_subgraph()?.add_edge(SUBGRAPH_RESULT_NODE, END))
                .compile()
                .map_err(PipelineConfigurationError::Graph)?
                .with_checkpointer_arc(checkpointer)
                .with_recursion_limit(PIPELINE_RECURSION_LIMIT)
                .with_max_concurrency(1);
        let before_interrupts: Vec<&str> =
            self.interrupt_before.iter().map(String::as_str).collect();
        if !before_interrupts.is_empty() {
            graph = graph.with_interrupt_before(&before_interrupts);
        }
        let mut after_interrupts = printer_interrupts;
        after_interrupts.extend(self.interrupt_after.iter().map(String::as_str));
        after_interrupts.sort_unstable();
        after_interrupts.dedup();
        if !after_interrupts.is_empty() {
            graph = graph.with_interrupt_after(&after_interrupts);
        }
        Ok(graph)
    }

    fn runtime_channels(&self) -> BTreeSet<String> {
        let mut channels = BTreeSet::from([
            "input".to_owned(),
            "messages".to_owned(),
            "chat_history".to_owned(),
            "output".to_owned(),
            "result".to_owned(),
            "router_output".to_owned(),
            "elitea_response".to_owned(),
            "printer_output".to_owned(),
            "state_types".to_owned(),
            "context_info".to_owned(),
            "hitl_decisions".to_owned(),
            "hitl_interrupt".to_owned(),
            "parallel_tasks".to_owned(),
            "_pipeline_blocked".to_owned(),
            "session_id".to_owned(),
            APPLICATION_TASK_STATE_KEY.to_owned(),
            APPLICATION_MESSAGES_STATE_KEY.to_owned(),
            APPLICATION_RESULT_STATE_KEY.to_owned(),
            APPLICATION_VISIT_STATE_KEY.to_owned(),
            super::application::APPLICATION_INPUT_ORIGIN_STATE_KEY.to_owned(),
            HITL_RESUME_STATE_KEY.to_owned(),
            DIRECT_TOOL_RESUME_STATE_KEY.to_owned(),
            LLM_TOOL_RESUME_STATE_KEY.to_owned(),
            super::static_pause::STATIC_AFTER_CHECKPOINTS_STATE_KEY.to_owned(),
            super::static_pause::STATIC_TEXT_RESUME_STATE_KEY.to_owned(),
            PIPELINE_NODE_EVENT_SCOPE_STATE_KEY.to_owned(),
            PIPELINE_STATE_WRITERS_STATE_KEY.to_owned(),
            PIPELINE_RESULT_TRACE_STATE_KEY.to_owned(),
            TURN_ATTACHMENTS_STATE_KEY.to_owned(),
            INPUT_ORIGIN_STATE_KEY.to_owned(),
        ]);
        channels.extend(self.state.keys().cloned());
        if self.settings.uses_execute_once() {
            channels
                .insert(elitea_agent_runtime::graph::node_settings::EXECUTED_ONCE_KEY.to_owned());
        }
        for node in self
            .nodes
            .iter()
            .filter(|node| !self.map_owned_nodes.contains(node.id()))
        {
            if let PipelineNodeDefinition::Application(application) = node {
                channels.extend(application.variable_channels());
            }
            channels.extend(node.input_keys().iter().cloned());
            channels.extend(node.output_keys().iter().cloned());
            channels.extend(node.cleaned_keys().iter().cloned());
            if let Some(key) = node.edit_state_key() {
                channels.insert(key.to_owned());
            }
        }
        channels
    }

    #[allow(
        clippy::too_many_lines,
        reason = "Keep node-family compilation dispatch in one exhaustive match."
    )]
    fn bind_node(
        &self,
        builder: PipelineGraphBuilder,
        node: &PipelineNodeDefinition,
        runtimes: &PipelineNodeRuntimes,
        checkpointer: &Arc<dyn Checkpointer>,
    ) -> Result<PipelineGraphBuilder, PipelineConfigurationError> {
        Ok(match node {
            PipelineNodeDefinition::Code(node) => self.bind_code_node(builder, node, runtimes)?,
            PipelineNodeDefinition::Application(node) => {
                self.bind_application_node(builder, node, runtimes, checkpointer)?
            }
            PipelineNodeDefinition::Parallel(node) => {
                self.bind_parallel_node(builder, node, runtimes, checkpointer)?
            }
            PipelineNodeDefinition::Map(node) => self.bind_map_node(builder, node, runtimes)?,
            PipelineNodeDefinition::Decision(node) => {
                let Some(factory) = runtimes.llm.clone() else {
                    return Err(PipelineConfigurationError::Unsupported(
                        "the pipeline Decision runtime is not bound to this compiler",
                    ));
                };
                self.bind_settled_traced(
                    builder,
                    DecisionNode::new(node.clone(), factory)
                        .with_execution_id(runtimes.execution_id()),
                    super::pipeline_node_trace::PipelineTraceNodeType::Decision,
                    None,
                    runtimes,
                )
            }
            PipelineNodeDefinition::DirectTool(node) => {
                let Some(resolver) = runtimes.direct_tool.clone() else {
                    return Err(PipelineConfigurationError::Unsupported(
                        "the pipeline Toolkit runtime is not bound to this compiler",
                    ));
                };
                let transition = node.transition().map(ToOwned::to_owned);
                let node_id = node.id().to_owned();
                let mut direct = DirectToolNode::new(node.clone(), self.state.clone(), resolver)
                    .with_events(runtimes.events.clone())
                    .with_execution_deadline(runtimes.execution_deadline());
                if let Some(authority) = runtimes
                    .node_recovery
                    .clone()
                    .or_else(|| runtimes.direct_tool_recovery.clone())
                {
                    direct = direct.with_node_recovery(authority);
                }
                if let Some(admitted) = self.settings.get(node.id()) {
                    direct = direct.with_settings(admitted.clone(), runtimes.execution_id());
                }
                let mut next = builder.node(direct);
                if let Some(transition) = transition {
                    let target = if transition == "END" {
                        END
                    } else {
                        transition.as_str()
                    };
                    next = next.edge(&node_id, target);
                }
                next
            }
            PipelineNodeDefinition::Hitl(node) => builder.node(HitlNode::new(node.clone())),
            PipelineNodeDefinition::Http(node) => self.bind_http_node(builder, node, runtimes)?,
            PipelineNodeDefinition::Db(node) => self.bind_db_node(builder, node, runtimes)?,
            PipelineNodeDefinition::Llm(node) => {
                let Some(factory) = runtimes.llm.clone() else {
                    return Err(PipelineConfigurationError::Unsupported(
                        "the pipeline LLM runtime is not bound to this compiler",
                    ));
                };
                let transition = node.transition().map(ToOwned::to_owned);
                let node_id = node.id().to_owned();
                let mut llm = LlmNode::new(node.clone(), self.state.clone(), factory)
                    .with_execution_deadline(runtimes.execution_deadline())
                    .with_execution_id(runtimes.execution_id());
                if let Some(authority) = runtimes
                    .node_recovery
                    .clone()
                    .or_else(|| runtimes.direct_tool_recovery.clone())
                {
                    llm = llm.with_node_recovery(authority);
                }
                if let Some(admitted) = self.settings.get(node.id()) {
                    llm = llm.with_settings(admitted.clone(), runtimes.execution_id());
                }
                let mut next = builder.node(llm);
                if let Some(transition) = transition {
                    let target = if transition == "END" {
                        END
                    } else {
                        transition.as_str()
                    };
                    next = next.edge(&node_id, target);
                }
                next
            }
            PipelineNodeDefinition::Printer(node) => {
                let node_id = node.id().to_owned();
                let reset_node_id = node.reset_node_id();
                let transition = node.transition().to_owned();
                let builder = self.bind_settled_traced(
                    builder,
                    PrinterNode::new(node.clone()),
                    super::pipeline_node_trace::PipelineTraceNodeType::Printer,
                    Some(transition.clone()),
                    runtimes,
                );
                builder
                    .node(PrinterResetNode::new(reset_node_id.clone()))
                    .edge(&node_id, &reset_node_id)
                    .edge(
                        &reset_node_id,
                        if transition == "END" {
                            END
                        } else {
                            transition.as_str()
                        },
                    )
            }
            // 5b-1: a node with non-default settings is wrapped; every other
            // node binds exactly as before, at zero cost.
            PipelineNodeDefinition::Router(node) => self.bind_settled_traced(
                builder,
                RouterNode::new(node.clone()),
                super::pipeline_node_trace::PipelineTraceNodeType::Router,
                None,
                runtimes,
            ),
            PipelineNodeDefinition::StateModifier(node) => {
                let next = self.bind_state_modifier(builder, node, runtimes);
                bind_transition(next, node.id(), node.transition())
            }
            PipelineNodeDefinition::SplitOut(node) => {
                let next = self.bind_settled_traced(
                    builder,
                    SplitOutNode::new(node.clone()),
                    super::pipeline_node_trace::PipelineTraceNodeType::SplitOut,
                    node.transition().map(ToOwned::to_owned),
                    runtimes,
                );
                bind_transition(next, node.id(), node.transition())
            }
            PipelineNodeDefinition::Aggregate(node) => {
                let next = self.bind_settled_traced(
                    builder,
                    AggregateNode::new(node.clone()),
                    super::pipeline_node_trace::PipelineTraceNodeType::Aggregate,
                    node.transition().map(ToOwned::to_owned),
                    runtimes,
                );
                bind_transition(next, node.id(), node.transition())
            }
        })
    }

    /// Bind a State Modifier with optional settings, FU-351 transitional edge
    /// trace (when a `transition` is declared), and `pipeline_node_v1` trace
    /// whenever an invocation event sink is attached.
    fn bind_state_modifier(
        &self,
        builder: PipelineGraphBuilder,
        node: &StateModifierNodeDefinition,
        runtimes: &PipelineNodeRuntimes,
    ) -> PipelineGraphBuilder {
        let inner = StateModifierNode::new(node.clone());
        let transition = node.transition().map(ToOwned::to_owned);
        match (self.settings.get(node.id()), runtimes.events.as_ref()) {
            (Some(admitted), Some(sender)) => {
                builder.node(super::state_modifier_trace::StateModifierTraceNode::new(
                    super::node_settings_runtime::SettingsNode::new(
                        inner,
                        admitted.clone(),
                        runtimes.execution_id(),
                    ),
                    transition,
                    sender.clone(),
                ))
            }
            (None, Some(sender)) => {
                builder.node(super::state_modifier_trace::StateModifierTraceNode::new(
                    inner,
                    transition,
                    sender.clone(),
                ))
            }
            (Some(admitted), None) => {
                builder.node(super::node_settings_runtime::SettingsNode::new(
                    inner,
                    admitted.clone(),
                    runtimes.execution_id(),
                ))
            }
            (None, None) => builder.node(inner),
        }
    }

    /// Bind a deterministic node, wrapped in its settings layer and
    /// `pipeline_node_v1` trace layer when attached.
    fn bind_settled_traced<N>(
        &self,
        builder: PipelineGraphBuilder,
        node: N,
        node_type: super::pipeline_node_trace::PipelineTraceNodeType,
        transition: Option<String>,
        runtimes: &PipelineNodeRuntimes,
    ) -> PipelineGraphBuilder
    where
        N: Node + 'static,
    {
        match (self.settings.get(node.name()), runtimes.events.as_ref()) {
            (Some(admitted), Some(sender)) => {
                builder.node(super::pipeline_node_trace::PipelineNodeTraceNode::new(
                    super::node_settings_runtime::SettingsNode::new(
                        node,
                        admitted.clone(),
                        runtimes.execution_id(),
                    ),
                    node_type,
                    transition,
                    sender.clone(),
                ))
            }
            (None, Some(sender)) => {
                builder.node(super::pipeline_node_trace::PipelineNodeTraceNode::new(
                    node,
                    node_type,
                    transition,
                    sender.clone(),
                ))
            }
            (Some(admitted), None) => {
                builder.node(super::node_settings_runtime::SettingsNode::new(
                    node,
                    admitted.clone(),
                    runtimes.execution_id(),
                ))
            }
            (None, None) => builder.node(node),
        }
    }

    fn bind_code_node(
        &self,
        builder: PipelineGraphBuilder,
        node: &CodeNodeDefinition,
        runtimes: &PipelineNodeRuntimes,
    ) -> Result<PipelineGraphBuilder, PipelineConfigurationError> {
        let runtime = runtimes
            .code
            .clone()
            .ok_or(PipelineConfigurationError::Unsupported(
                CODE_SANDBOX_UNAVAILABLE_MESSAGE,
            ))?;
        let recovery_journals = runtimes
            .node_recovery
            .clone()
            .or_else(|| runtimes.direct_tool_recovery.clone());
        let is_scoped =
            !runtimes.application_scope_path.is_empty() || runtimes.saved_http_owner().is_some();
        // W9: fail closed at compile time when a scoped pipeline's Code node has
        // recovery journals but no saved-child scope authority.
        if recovery_journals.is_some()
            && is_scoped
            && runtimes.saved_child_scope_provider().is_none()
        {
            return Err(PipelineConfigurationError::Unsupported(
                "Scoped Code runtime authority is unavailable",
            ));
        }
        // W3-2b: a saved child's Code journals through the run's (or its
        // fan-out member's) family, scoped to the child's visit, as its
        // direct tool nodes do (FU-248). C1: with node recovery off there are
        // no journals; the Code then compiles as before W3-2b, with no owner
        // scope, and fails readably only if it is reached.
        let scoped = runtimes.saved_child_scope_provider().zip(recovery_journals);
        let (runtime, journals) = match scoped {
            Some((provider, journals)) => {
                let runtime = runtime
                    .bind_saved_child_scope(provider.clone())
                    .map_err(|_| {
                        PipelineConfigurationError::Unsupported(
                            "Scoped Code runtime authority is unavailable",
                        )
                    })?;
                (runtime, Some(journals))
            }
            None => (runtime, runtimes.node_recovery.clone()),
        };
        let mut bound = node.clone();
        bound.refresh_debug_compiler_digest(self.definition_digest);
        let executable = CodeNode::new(bound, self.state.clone(), runtime).map_err(|_| {
            PipelineConfigurationError::Invalid("Code state declarations are invalid")
        })?;
        let admitted_settings = self.settings.get(node.id());
        let executable = executable
            .with_events(runtimes.events.clone())
            .with_timeout_ms(admitted_settings.and_then(|s| s.settings.timeout_ms));
        let question = FloorQuestion::of(
            runtimes.tool_policy(),
            FloorSubject::Code(node.clone()),
            &self.state,
            admitted_settings,
        );
        let binding = self.recovery.get(node.id());
        let mut next = if let Some(authority) = journals {
            let policy = match (binding, admitted_settings) {
                (Some(binding), _) => binding.policy.clone(),
                (None, Some(admitted)) => admitted.settings.to_recovery_policy().map_err(|_| {
                    PipelineConfigurationError::Invalid(
                        "Code node settings could not compile to a recovery policy",
                    )
                })?,
                (None, None) => super::node_recovery::NodeRecoveryPolicy::default(),
            };
            let settings_retry = admitted_settings.is_some_and(|s| s.settings.retry_on_fail);
            let mut wrapper = super::node_recovery_runtime::RecoverableNode::new(
                Arc::new(executable),
                node.validated_digest(),
                policy,
                authority,
                binding.and_then(|binding| binding.error_route.clone()),
            );
            // A default-policy visit preserves the pre-existing effect identity.
            // Opting into bounded retries (`recovery:` or `settings.retry_on_fail`)
            // creates ordinal identities explicitly from try 1.
            if binding.is_none() && !settings_retry {
                wrapper = wrapper.with_legacy_first_attempt();
            }
            if let Some(admitted) = admitted_settings {
                wrapper = wrapper.with_settings(admitted.clone(), runtimes.execution_id());
            }
            builder.node(FloorGateNode::new(wrapper, question))
        } else if binding.is_some() || admitted_settings.is_some() {
            return Err(PipelineConfigurationError::Unsupported(
                "node recovery requires a current fenced durable writer",
            ));
        } else {
            builder.node(FloorGateNode::new(executable, question))
        };
        if let Some(transition) = node.transition() {
            next = next.edge(
                node.id(),
                if transition == "END" { END } else { transition },
            );
        }
        Ok(next)
    }

    fn bind_http_node(
        &self,
        builder: PipelineGraphBuilder,
        node: &HttpActionNodeDefinition,
        runtimes: &PipelineNodeRuntimes,
    ) -> Result<PipelineGraphBuilder, PipelineConfigurationError> {
        let binding =
            runtimes
                .http_action_binding()
                .ok_or(PipelineConfigurationError::Unsupported(
                    "HTTP Request execution requires a claim-scoped HTTP action runtime",
                ))?;
        let authority = runtimes
            .node_recovery
            .clone()
            .or_else(|| runtimes.direct_tool_recovery.clone())
            .ok_or(PipelineConfigurationError::Unsupported(
                "HTTP Request execution requires a current fenced durable writer",
            ))?;
        let execution_id =
            runtimes
                .execution_id()
                .ok_or(PipelineConfigurationError::Unsupported(
                    "HTTP Request execution requires an execution identifier",
                ))?;
        let generation =
            runtimes
                .execution_generation()
                .ok_or(PipelineConfigurationError::Unsupported(
                    "HTTP Request execution requires an execution generation",
                ))?;
        let (binding_digest_bytes, binding_digest_hex) = binding
            .snapshot
            .binding_digest_for_node(node)
            .map_err(|_| {
                PipelineConfigurationError::Invalid(
                    "the HTTP Request node does not match the frozen snapshot",
                )
            })?;
        let admitted_settings = self.settings.get(node.id());
        let policy = match admitted_settings {
            Some(admitted) => admitted.settings.to_recovery_policy().map_err(|_| {
                PipelineConfigurationError::Invalid(
                    "HTTP Request node settings could not compile to a recovery policy",
                )
            })?,
            None => super::node_recovery::NodeRecoveryPolicy::default(),
        };
        let settings_timeout_ms = admitted_settings.and_then(|s| s.settings.timeout_ms);
        let retries_enabled = admitted_settings.is_some_and(|s| s.settings.retry_on_fail);
        let require_scope_ref = !runtimes.application_scope_path.is_empty()
            || runtimes.tool_visit.is_some()
            || runtimes.saved_http_owner().is_some();
        let attempt = HttpActionAttempt::new(
            node.clone(),
            binding_digest_bytes,
            binding_digest_hex,
            self.state.clone(),
            Arc::clone(&binding.executor),
            (*execution_id).clone(),
            generation,
            settings_timeout_ms,
            retries_enabled,
            runtimes.execution_deadline(),
        )
        .with_saved_child_scope(
            runtimes.saved_child_scope_provider().cloned(),
            require_scope_ref,
        )
        .with_events(runtimes.events.clone());
        let mut wrapper = super::node_recovery_runtime::RecoverableNode::new(
            Arc::new(attempt),
            node.config_digest(),
            policy,
            authority,
            None,
        );
        if let Some(admitted) = admitted_settings {
            wrapper = wrapper.with_settings(admitted.clone(), Some(execution_id));
        }
        let question = FloorQuestion::of(
            runtimes.tool_policy(),
            FloorSubject::Http(node.clone()),
            &self.state,
            admitted_settings,
        );
        let next = if require_scope_ref {
            builder.node(FloorGateNode::new(
                parallel_compiler::HttpBranchNode {
                    inner: Box::new(wrapper),
                },
                question,
            ))
        } else {
            builder.node(FloorGateNode::new(wrapper, question))
        };
        Ok(bind_transition(next, node.id(), node.transition()))
    }

    fn bind_db_node(
        &self,
        builder: PipelineGraphBuilder,
        node: &DbActionNodeDefinition,
        runtimes: &PipelineNodeRuntimes,
    ) -> Result<PipelineGraphBuilder, PipelineConfigurationError> {
        let binding =
            runtimes
                .db_action_binding()
                .ok_or(PipelineConfigurationError::Unsupported(
                    "DB Action execution requires a claim-scoped DB action runtime",
                ))?;
        let authority = runtimes
            .node_recovery
            .clone()
            .or_else(|| runtimes.direct_tool_recovery.clone())
            .ok_or(PipelineConfigurationError::Unsupported(
                "DB Action execution requires a current fenced durable writer",
            ))?;
        let execution_id =
            runtimes
                .execution_id()
                .ok_or(PipelineConfigurationError::Unsupported(
                    "DB Action execution requires an execution identifier",
                ))?;
        let generation =
            runtimes
                .execution_generation()
                .ok_or(PipelineConfigurationError::Unsupported(
                    "DB Action execution requires an execution generation",
                ))?;
        let rule = binding
            .snapshot
            .resolve_for_node(node)
            .map_err(|_| {
                PipelineConfigurationError::Invalid(
                    "the DB node does not match its frozen rule, mode, or dialect",
                )
            })?
            .clone();
        let binding_digest_bytes =
            rule.binding_digest_bytes()
                .ok_or(PipelineConfigurationError::Invalid(
                    "the frozen DB action rule carries an invalid binding digest",
                ))?;
        let target = crate::agents::sensitive_tools::database_target_text(&rule);
        let admitted_settings = self.settings.get(node.id());
        let policy = match admitted_settings {
            Some(admitted) => admitted.settings.to_recovery_policy().map_err(|_| {
                PipelineConfigurationError::Invalid(
                    "DB node settings could not compile to a recovery policy",
                )
            })?,
            None => super::node_recovery::NodeRecoveryPolicy::default(),
        };
        let settings_timeout_ms = admitted_settings.and_then(|s| s.settings.timeout_ms);
        let require_scope_ref = !runtimes.application_scope_path.is_empty()
            || runtimes.tool_visit.is_some()
            || runtimes.saved_http_owner().is_some();
        let attempt = DbActionAttempt::new(
            node.clone(),
            rule,
            binding_digest_bytes,
            self.state.clone(),
            Arc::clone(&binding.executor),
            Arc::clone(&binding.session_journal),
            (*execution_id).clone(),
            generation,
            settings_timeout_ms,
            runtimes.execution_deadline(),
        )
        .with_saved_child_scope(
            runtimes.saved_child_scope_provider().cloned(),
            require_scope_ref,
        )
        .with_events(runtimes.events.clone());
        let mut wrapper = super::node_recovery_runtime::RecoverableNode::new(
            Arc::new(attempt),
            node.config_digest(),
            policy,
            authority,
            None,
        );
        if let Some(admitted) = admitted_settings {
            wrapper = wrapper.with_settings(admitted.clone(), Some(execution_id));
        }
        let question = FloorQuestion::of(
            runtimes.tool_policy(),
            FloorSubject::Db(node.clone(), target),
            &self.state,
            admitted_settings,
        );
        let next = if require_scope_ref {
            builder.node(FloorGateNode::new(
                parallel_compiler::DbBranchNode {
                    inner: Box::new(wrapper),
                },
                question,
            ))
        } else {
            builder.node(FloorGateNode::new(wrapper, question))
        };
        Ok(bind_transition(next, node.id(), node.transition()))
    }

    fn bind_application_node(
        &self,
        builder: PipelineGraphBuilder,
        node: &ApplicationNodeDefinition,
        runtimes: &PipelineNodeRuntimes,
        checkpointer: &Arc<dyn Checkpointer>,
    ) -> Result<PipelineGraphBuilder, PipelineConfigurationError> {
        let Some(resolver) = runtimes.application.as_ref() else {
            return Err(PipelineConfigurationError::Unsupported(
                "the pipeline Agent runtime is not bound to this compiler",
            ));
        };
        let transition = node.transition().map(ToOwned::to_owned);
        let node_id = node.id().to_owned();
        let application = match runtimes.child_fanout(node.id())? {
            None => ApplicationNode::new(
                node.clone(),
                self.state.clone(),
                resolver.as_ref(),
                Arc::clone(checkpointer),
            ),
            Some(fanout) => ApplicationNode::new_in_fanout(
                node.clone(),
                self.state.clone(),
                resolver.as_ref(),
                Arc::clone(checkpointer),
                fanout,
            ),
        }
        .map_err(|_| {
            PipelineConfigurationError::Unsupported(
                "the selected pipeline Agent participant is unavailable",
            )
        })?
        .with_failure_events(runtimes.events.clone());
        let mut next = builder.node(application);
        if let Some(transition) = transition {
            let target = if transition == "END" {
                END
            } else {
                transition.as_str()
            };
            next = next.edge(&node_id, target);
        }
        Ok(next)
    }

    /// Build the native ADK state schema for runtime-owned and user channels.
    fn state_schema(&self, channels: BTreeSet<String>) -> StateSchema {
        let mut schema = StateSchema::new();
        for channel in channels {
            let default = if channel == "state_types" {
                self.state_types_default()
            } else {
                self.state_defaults
                    .get(&channel)
                    .cloned()
                    .unwrap_or_else(|| runtime_channel_default(&channel))
            };
            let mut typed = Channel::new(&channel).with_default(default);
            if let Some(reducer) = self.state_reducers.get(&channel) {
                typed = typed.with_reducer(reducer.channel_reducer(&channel));
            }
            schema.channels.insert(channel.clone(), typed);
        }
        schema
            .channels
            .insert("messages".to_owned(), Channel::list("messages"));
        schema.channels.insert(
            "hitl_decisions".to_owned(),
            Channel::new("hitl_decisions")
                .with_default(json!([]))
                .with_reducer(Reducer::Custom(Arc::new(append_or_clear_list))),
        );
        schema.channels.insert(
            "parallel_tasks".to_owned(),
            Channel::new("parallel_tasks")
                .with_default(json!({}))
                .with_reducer(Reducer::Custom(Arc::new(merge_or_clear_object))),
        );
        schema.channels.insert(
            PIPELINE_STATE_WRITERS_STATE_KEY.to_owned(),
            Channel::new(PIPELINE_STATE_WRITERS_STATE_KEY)
                .with_default(json!({}))
                .with_reducer(Reducer::Custom(Arc::new(merge_or_clear_object))),
        );
        schema
    }

    fn typed_reducers(&self) -> Option<Arc<BTreeMap<String, StateReducer>>> {
        (!self.state_reducers.is_empty()).then(|| Arc::clone(&self.state_reducers))
    }

    fn state_types_default(&self) -> serde_json::Value {
        let mut types = serde_json::Map::new();
        for key in &self.state_declaration_order {
            if key == "input" {
                continue;
            }
            if let Some(kind) = self.state.get(key) {
                types.insert(key.clone(), json!(kind));
            }
        }
        types.insert("state_types".to_owned(), json!("dict"));
        serde_json::Value::Object(types)
    }

    /// Declared result outputs of every top-level node, by node ID.
    ///
    /// Parallel- and Map-owned children run inside their parent node, so
    /// only the parent's own output is traced.
    fn result_trace_outputs(&self) -> BTreeMap<String, ResultTraceOutputs> {
        self.nodes
            .iter()
            .filter(|node| {
                !self.parallel_owned_nodes.contains(node.id())
                    && !self.map_owned_nodes.contains(node.id())
            })
            .filter_map(|node| {
                ResultTraceOutputs::from_declared(node.output_keys())
                    .map(|outputs| (node.id().to_owned(), outputs))
            })
            .collect()
    }

    /// FU-291 D-7 / D2a: multi-thread `/pt1:` durable pipelines now support
    /// Agent nodes and nested sub-pipelines. `CodeBelowRoot` and
    /// `ContainsParallel` remain enforced separately by the parallel compiler.
    pub(crate) const fn durable_tool_refusal() -> Option<ToolPipelineCause> {
        None
    }

    /// FU-291 C3: the text a finished run of this pipeline answers, from its
    /// final state: exactly what the completion event of the uninterrupted
    /// run carried.
    pub(crate) fn completed_text(&self, state: &State) -> String {
        select_pipeline_result(state, &self.result_policy())
            .unwrap_or_else(|| super::agent::PIPELINE_COMPLETED_CONTENT.to_owned())
    }

    /// Collect result candidates separately from graph control flow.
    ///
    /// `END` is only the ADK graph sink. The candidate belongs to the
    /// value-producing node whose explicit route targets that sink.
    pub(super) fn result_policy(&self) -> PipelineResultPolicy {
        let mut keys = Vec::new();
        for node in &self.nodes {
            if self.parallel_owned_nodes.contains(node.id())
                || self.map_owned_nodes.contains(node.id())
            {
                continue;
            }
            let (transition, output_keys) = match node {
                PipelineNodeDefinition::Application(node) => {
                    (node.transition(), node.output_keys())
                }
                PipelineNodeDefinition::Parallel(node) => (node.transition(), node.output_keys()),
                PipelineNodeDefinition::Map(node) => (node.transition(), node.output_keys()),
                PipelineNodeDefinition::Code(node) => (node.transition(), node.output_keys()),
                PipelineNodeDefinition::DirectTool(node) => (node.transition(), node.output_keys()),
                PipelineNodeDefinition::Http(node) => (node.transition(), node.output_keys()),
                PipelineNodeDefinition::Db(node) => (node.transition(), node.output_keys()),
                PipelineNodeDefinition::Llm(node) => (node.transition(), node.output_keys()),
                PipelineNodeDefinition::StateModifier(node) => {
                    (node.transition(), node.output_keys())
                }
                PipelineNodeDefinition::SplitOut(node) => (node.transition(), node.output_keys()),
                PipelineNodeDefinition::Aggregate(node) => (node.transition(), node.output_keys()),
                PipelineNodeDefinition::Decision(_)
                | PipelineNodeDefinition::Hitl(_)
                | PipelineNodeDefinition::Printer(_)
                | PipelineNodeDefinition::Router(_) => continue,
            };
            // 5b-1: a routed failure that ends the run ends it at this node.
            if transition != Some("END") && self.settings.error_transition(node.id()) != Some("END")
            {
                continue;
            }
            if let Some(key) = output_keys
                .iter()
                .find(|key| key.as_str() != "messages" && !self.settings.owns_key(key))
                && !internal_result_key(key)
                && !keys.contains(key)
            {
                keys.push(key.clone());
            }
        }
        let fallback_keys = self
            .state_declaration_order
            .iter()
            .filter(|key| !internal_result_key(key))
            // 5b-1: the settings-owned failure list is never the final answer.
            .filter(|key| !self.settings.owns_key(key))
            .cloned()
            .collect();
        PipelineResultPolicy {
            terminal_data_keys: keys,
            fallback_data_keys: fallback_keys,
        }
    }
}

/// Largest integer magnitude a `JavaScript` number holds exactly (`2^53 - 1`).
///
/// The Web pipeline editor reads the same YAML with a `JavaScript` library, so an
/// integer identifier is canonical only inside this range. Beyond it the two
/// runtimes would print different decimal strings for one document.
const MAX_SAFE_INTEGER_IDENTIFIER: i64 = (1 << 53) - 1;

/// How many identifiers each compatibility rewrite changed in one document.
#[derive(Default)]
struct IdentifierNormalization {
    legacy: usize,
    numeric: usize,
}

/// Normalize graph identifiers before the strict typed parse.
///
/// Two compatibility rewrites run here, and both only produce strings:
///
/// * Older `EliteaUI` versions persisted labels such as `Agent 1` directly as
///   node identifiers. The Python runtime passes every identifier and target
///   through `clean_string`, so those documents execute as `Agent1`. New UI
///   versions author strict identifiers, but they intentionally do not rewrite
///   stored documents on load. The pass preserves already-valid identifiers,
///   applies the Python transformation only to legacy values, and leaves
///   malformed or oversized values for the normal validators to reject.
/// * The editor and hand-written YAML may leave a numeric id unquoted
///   (`id: 1`). An integer inside the `JavaScript` safe range becomes its
///   canonical decimal string, so `id: 1` and `id: "1"` are one pipeline with one
///   digest. Python crashes on such a document (`clean_string` is `re.sub` on an
///   int), so no behaviour is inherited here.
///
/// `null` is left alone in every position: the typed parse decides, exactly as
/// it did before, so an optional `transition: ~` stays absent and a required
/// null stays refused. Any other non-string value (a float, boolean, sequence,
/// mapping or tag) was already refused by the typed parse as a generic malformed
/// document; it now gets a typed refusal naming only the field. Duplicate
/// normalized node IDs are rejected by `parse_pipeline_nodes`.
fn normalize_graph_identifiers(
    document: &mut serde_yaml_ng::Value,
) -> Result<IdentifierNormalization, PipelineConfigurationError> {
    let mut counts = IdentifierNormalization::default();
    let Some(root) = document.as_mapping_mut() else {
        return Ok(counts);
    };
    normalize_mapping_graph_identifier(
        root,
        "entry_point",
        PipelineIdentifierField::EntryPoint,
        &mut counts,
    )?;
    normalize_mapping_graph_identifier_sequence(
        root,
        "interrupt_before",
        PipelineIdentifierField::InterruptBefore,
        &mut counts,
    )?;
    normalize_mapping_graph_identifier_sequence(
        root,
        "interrupt_after",
        PipelineIdentifierField::InterruptAfter,
        &mut counts,
    )?;

    let Some(serde_yaml_ng::Value::Sequence(nodes)) = root.get_mut("nodes") else {
        return Ok(counts);
    };
    for node in nodes {
        let Some(node) = node.as_mapping_mut() else {
            continue;
        };
        normalize_mapping_graph_identifier(
            node,
            "id",
            PipelineIdentifierField::NodeId,
            &mut counts,
        )?;
        normalize_mapping_graph_identifier(
            node,
            "transition",
            PipelineIdentifierField::Transition,
            &mut counts,
        )?;
        normalize_mapping_graph_identifier(
            node,
            "default_output",
            PipelineIdentifierField::DefaultOutput,
            &mut counts,
        )?;
        normalize_recovery_route(node, &mut counts)?;
        normalize_settings_route(node, &mut counts)?;
        normalize_family_identifiers(node, &mut counts)?;
    }
    Ok(counts)
}

/// Identifier positions owned by one node family.
fn normalize_family_identifiers(
    node: &mut serde_yaml_ng::Mapping,
    counts: &mut IdentifierNormalization,
) -> Result<(), PipelineConfigurationError> {
    let node_type = node
        .get("type")
        .and_then(serde_yaml_ng::Value::as_str)
        .map(str::to_owned);
    match node_type.as_deref() {
        Some("decision") => {
            normalize_mapping_graph_identifier_sequence(
                node,
                "nodes",
                PipelineIdentifierField::DecisionNodes,
                counts,
            )?;
        }
        Some("router") => {
            normalize_mapping_graph_identifier_sequence(
                node,
                "routes",
                PipelineIdentifierField::RouterRoutes,
                counts,
            )?;
        }
        Some("hitl") => {
            if let Some(serde_yaml_ng::Value::Mapping(routes)) = node.get_mut("routes") {
                for target in routes.values_mut() {
                    normalize_graph_identifier(
                        target,
                        PipelineIdentifierField::HitlRoutes,
                        true,
                        counts,
                    )?;
                }
            }
        }
        // Retain the identifier boundary for the separately gated parallel
        // node so its later compiler integration cannot regress legacy
        // branch labels.
        Some("map") => {
            normalize_mapping_graph_identifier(
                node,
                "worker",
                PipelineIdentifierField::MapWorker,
                counts,
            )?;
        }
        Some("parallel") => {
            if let Some(serde_yaml_ng::Value::Sequence(branches)) = node.get_mut("branches") {
                for branch in branches {
                    let Some(branch) = branch.as_mapping_mut() else {
                        continue;
                    };
                    normalize_mapping_graph_identifier(
                        branch,
                        "id",
                        PipelineIdentifierField::ParallelBranchId,
                        counts,
                    )?;
                    normalize_mapping_graph_identifier(
                        branch,
                        "node",
                        PipelineIdentifierField::ParallelBranchNode,
                        counts,
                    )?;
                }
            }
        }
        _ => {}
    }
    Ok(())
}

/// The failure route of a node recovery policy names another node.
///
/// Recovery has no Python ancestor, so no stored document carries a legacy
/// label there: only the integer rewrite applies.
fn normalize_recovery_route(
    node: &mut serde_yaml_ng::Mapping,
    counts: &mut IdentifierNormalization,
) -> Result<(), PipelineConfigurationError> {
    let Some(serde_yaml_ng::Value::Mapping(recovery)) = node.get_mut("recovery") else {
        return Ok(());
    };
    let Some(serde_yaml_ng::Value::Mapping(on_failure)) = recovery.get_mut("on_failure") else {
        return Ok(());
    };
    if let Some(route) = on_failure.get_mut("route") {
        normalize_graph_identifier(route, PipelineIdentifierField::RecoveryRoute, false, counts)?;
    }
    Ok(())
}

/// 5b-1: `settings.error_transition` is a route target like `transition`,
/// normalized the same way (Main and the Web normalize numeric ids too).
fn normalize_settings_route(
    node: &mut serde_yaml_ng::Mapping,
    counts: &mut IdentifierNormalization,
) -> Result<(), PipelineConfigurationError> {
    let Some(serde_yaml_ng::Value::Mapping(settings)) = node.get_mut("settings") else {
        return Ok(());
    };
    // Any other shape is left to the strict settings parser (malformed).
    let normalizable = match settings.get("error_transition") {
        Some(serde_yaml_ng::Value::String(_)) => true,
        Some(serde_yaml_ng::Value::Number(number)) => safe_integer_identifier(number).is_some(),
        _ => false,
    };
    match settings.get_mut("error_transition") {
        Some(value) if normalizable => {
            normalize_graph_identifier(value, PipelineIdentifierField::Transition, true, counts)
        }
        _ => Ok(()),
    }
}

fn normalize_mapping_graph_identifier(
    mapping: &mut serde_yaml_ng::Mapping,
    key: &str,
    field: PipelineIdentifierField,
    counts: &mut IdentifierNormalization,
) -> Result<(), PipelineConfigurationError> {
    if let Some(value) = mapping.get_mut(key) {
        normalize_graph_identifier(value, field, true, counts)?;
    }
    Ok(())
}

fn normalize_mapping_graph_identifier_sequence(
    mapping: &mut serde_yaml_ng::Mapping,
    key: &str,
    field: PipelineIdentifierField,
    counts: &mut IdentifierNormalization,
) -> Result<(), PipelineConfigurationError> {
    let Some(serde_yaml_ng::Value::Sequence(values)) = mapping.get_mut(key) else {
        return Ok(());
    };
    for value in values {
        normalize_graph_identifier(value, field, true, counts)?;
    }
    Ok(())
}

fn normalize_graph_identifier(
    value: &mut serde_yaml_ng::Value,
    field: PipelineIdentifierField,
    rewrite_legacy_labels: bool,
    counts: &mut IdentifierNormalization,
) -> Result<(), PipelineConfigurationError> {
    match value {
        serde_yaml_ng::Value::String(identifier) => {
            if rewrite_legacy_labels && normalize_legacy_label(identifier) {
                counts.legacy += 1;
            }
            Ok(())
        }
        serde_yaml_ng::Value::Null => Ok(()),
        serde_yaml_ng::Value::Number(number) => {
            let canonical = safe_integer_identifier(number)
                .ok_or(PipelineConfigurationError::InvalidIdentifier(field))?;
            *value = serde_yaml_ng::Value::String(canonical);
            counts.numeric += 1;
            Ok(())
        }
        serde_yaml_ng::Value::Bool(_)
        | serde_yaml_ng::Value::Sequence(_)
        | serde_yaml_ng::Value::Mapping(_)
        | serde_yaml_ng::Value::Tagged(_) => {
            Err(PipelineConfigurationError::InvalidIdentifier(field))
        }
    }
}

/// Canonical decimal string of an integer inside the `JavaScript` safe range.
///
/// Floats (including `1.0`, `.inf` and `.nan`) and integers beyond `2^53 - 1`
/// return `None`.
fn safe_integer_identifier(number: &serde_yaml_ng::Number) -> Option<String> {
    let value = match number.as_i64() {
        Some(value) => value,
        None => i64::try_from(number.as_u64()?).ok()?,
    };
    (-MAX_SAFE_INTEGER_IDENTIFIER..=MAX_SAFE_INTEGER_IDENTIFIER)
        .contains(&value)
        .then(|| value.to_string())
}

/// Rewrite one legacy UI label in place; `true` when it changed.
fn normalize_legacy_label(identifier: &mut String) -> bool {
    if valid_graph_id(identifier) || identifier.is_empty() || identifier.len() > MAX_NODE_ID_BYTES {
        return false;
    }
    let normalized = identifier
        .bytes()
        .filter(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'-' | b'.'))
        .map(|byte| if byte == b'.' { '_' } else { byte as char })
        .collect::<String>();
    if normalized.is_empty() || normalized.len() > MAX_NODE_ID_BYTES {
        return false;
    }
    *identifier = normalized;
    true
}

#[derive(Clone)]
pub(super) struct PipelineResultPolicy {
    pub(super) terminal_data_keys: Vec<String>,
    pub(super) fallback_data_keys: Vec<String>,
}

struct PipelineSubgraphEntryNode;

#[async_trait]
impl Node for PipelineSubgraphEntryNode {
    fn name(&self) -> &str {
        SUBGRAPH_ENTRY_NODE
    }

    async fn execute(&self, _: &NodeContext) -> Result<NodeOutput, GraphError> {
        Ok(NodeOutput::new())
    }
}

/// Keeps a finished root thread finished across `GraphAgent::run` calls.
///
/// ADK-Rust 2.3 `GraphAgent::run` treats a thread whose latest checkpoint has
/// an empty frontier as a NEW turn and restarts it from the entry nodes with
/// the finished state carried over (2.2 returned the finished state). Elitea
/// never re-enters a finished root thread for new input: fresh turns are
/// isolated by `TurnCheckpointer`, so the empty frontiers this graph loads are
/// an authored `interrupt_after` on a terminal node being continued, or a
/// reclaimed turn whose graph already finished. Re-running the entry point
/// there repeats completed node effects. The frontier is presented as this
/// compiler-owned no-op node instead, so the run applies no node updates,
/// records one terminal checkpoint, and completes from the finished state.
struct FinishedTurnCheckpointer {
    inner: Arc<dyn Checkpointer>,
}

#[async_trait]
impl Checkpointer for FinishedTurnCheckpointer {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        self.inner.save(checkpoint).await
    }
    async fn load(&self, thread_id: &str) -> Result<Option<Checkpoint>, GraphError> {
        Ok(self.inner.load(thread_id).await?.map(|mut checkpoint| {
            if checkpoint.pending_nodes.is_empty() {
                checkpoint.pending_nodes = vec![FINISHED_TURN_NODE.to_owned()];
            }
            checkpoint
        }))
    }
    async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.inner.load_by_id(id).await
    }
    async fn list(&self, thread_id: &str) -> Result<Vec<Checkpoint>, GraphError> {
        self.inner.list(thread_id).await
    }
    async fn delete(&self, thread_id: &str) -> Result<(), GraphError> {
        self.inner.delete(thread_id).await
    }
    async fn prune(
        &self,
        thread_id: &str,
        policy: &adk_rust::graph::checkpoint::RetentionPolicy,
    ) -> Result<usize, GraphError> {
        self.inner.prune(thread_id, policy).await
    }
}

struct PipelineFinishedTurnNode;

#[async_trait]
impl Node for PipelineFinishedTurnNode {
    fn name(&self) -> &str {
        FINISHED_TURN_NODE
    }

    async fn execute(&self, _: &NodeContext) -> Result<NodeOutput, GraphError> {
        Ok(NodeOutput::new())
    }
}

struct PipelineSubgraphResultNode {
    result_policy: PipelineResultPolicy,
}

#[async_trait]
impl Node for PipelineSubgraphResultNode {
    fn name(&self) -> &str {
        SUBGRAPH_RESULT_NODE
    }

    async fn execute(&self, context: &NodeContext) -> Result<NodeOutput, GraphError> {
        let result_text = select_pipeline_result(&context.state, &self.result_policy)
            .unwrap_or_else(|| super::agent::PIPELINE_COMPLETED_CONTENT.to_owned());
        Ok(NodeOutput::new().with_update("elitea_response", json!(result_text)))
    }
}

fn pipeline_completion_event_from_state(state: &State, policy: &PipelineResultPolicy) -> Event {
    if let Some(content) = select_pipeline_result(state, policy) {
        return pipeline_result_event(&content);
    }
    pipeline_completed_event()
}

/// Select the chat text of a finished pipeline turn.
///
/// The runtime trace names the node that wrote last. Its declared outputs
/// win, then its assistant message; a blank traced answer selects nothing.
/// Only without a trace does the static chain apply: terminal outputs, the
/// last assistant message, declared state.
/// The text is bounded; an oversized value is truncated, never dropped.
pub(super) fn select_pipeline_result(
    state: &State,
    policy: &PipelineResultPolicy,
) -> Option<String> {
    // A blocked or skipped tool stops the pipeline: its message is the answer, not
    // whatever a trace or the defaults of outputs that no node wrote would render.
    if let Some(blocked) = select_last_state_value(state, &["_pipeline_blocked".to_owned()]) {
        return Some(blocked.into_bounded_text());
    }
    // A trace proves which node wrote last; when it renders blank, no static
    // value may stand in for that node's answer.
    if let Some(trace) = ResultTrace::from_state(state) {
        return render_traced_keys(state, trace.keys())
            .or_else(|| {
                (trace.messages() && trace.keys().is_empty())
                    .then(|| select_last_assistant_message(state.get("messages")))
                    .flatten()
            })
            .map(RenderedResult::into_bounded_text);
    }
    select_last_state_value(state, &policy.terminal_data_keys)
        .or_else(|| select_last_assistant_message(state.get("messages")))
        .or_else(|| select_last_state_value(state, &policy.fallback_data_keys))
        .map(RenderedResult::into_bounded_text)
}

/// The static fallback has no proof that a node ran, so an empty collection
/// is an untouched default rather than an answer.
fn select_last_state_value(state: &State, keys: &[String]) -> Option<RenderedResult> {
    keys.iter()
        .rev()
        .filter_map(|key| state.get(key))
        .filter(|value| {
            !value.as_array().is_some_and(Vec::is_empty)
                && !value.as_object().is_some_and(serde_json::Map::is_empty)
        })
        .filter_map(render_state_value)
        .find(|content| !content.is_blank())
}

fn select_last_assistant_message(messages: Option<&serde_json::Value>) -> Option<RenderedResult> {
    messages?
        .as_array()?
        .iter()
        .rev()
        .filter(|message| {
            matches!(
                message.get("role").and_then(serde_json::Value::as_str),
                Some("assistant" | "ai")
            ) && !seeded_context_message(message)
        })
        .filter_map(|message| message.get("content"))
        .filter_map(assistant_message_text)
        .find(|content| !content.trim().is_empty())
        .map(RenderedResult::Text)
}

/// Text of one assistant message content value: text blocks are joined.
fn assistant_message_text(value: &serde_json::Value) -> Option<String> {
    match value {
        serde_json::Value::Null => None,
        serde_json::Value::String(value) => Some(value.clone()),
        serde_json::Value::Array(blocks) => {
            let mut output = String::new();
            for block in blocks {
                match block {
                    serde_json::Value::String(text) => output.push_str(text),
                    serde_json::Value::Object(object)
                        if object.get("type").is_none()
                            || object.get("type").and_then(serde_json::Value::as_str)
                                == Some("text") =>
                    {
                        if let Some(text) = object.get("text").and_then(serde_json::Value::as_str) {
                            output.push_str(text);
                        }
                    }
                    _ => {}
                }
            }
            Some(output)
        }
        value => serde_json::to_string(value).ok(),
    }
}

pub(super) fn append_or_clear_list(
    current: serde_json::Value,
    update: serde_json::Value,
) -> serde_json::Value {
    if update.is_null() {
        return json!([]);
    }
    let mut values = match current {
        serde_json::Value::Array(values) => values,
        _ => Vec::new(),
    };
    if let serde_json::Value::Array(update) = update {
        values.extend(update);
    }
    serde_json::Value::Array(values)
}

pub(super) fn merge_or_clear_object(
    current: serde_json::Value,
    update: serde_json::Value,
) -> serde_json::Value {
    if update.is_null() {
        return json!({});
    }
    let mut values = match current {
        serde_json::Value::Object(values) => values,
        _ => serde_json::Map::new(),
    };
    if let serde_json::Value::Object(update) = update {
        values.extend(update);
    }
    serde_json::Value::Object(values)
}

fn runtime_channel_default(channel: &str) -> serde_json::Value {
    match channel {
        "messages" | "chat_history" | "hitl_decisions" => json!([]),
        "parallel_tasks"
        | "state_types"
        | PIPELINE_STATE_WRITERS_STATE_KEY
        | HITL_RESUME_STATE_KEY
        | DIRECT_TOOL_RESUME_STATE_KEY
        | LLM_TOOL_RESUME_STATE_KEY => {
            json!({})
        }
        APPLICATION_MESSAGES_STATE_KEY => json!([]),
        elitea_agent_runtime::graph::node_settings::EXECUTED_ONCE_KEY => json!({}),
        PIPELINE_NODE_EVENT_SCOPE_STATE_KEY
        | "context_info"
        | "hitl_interrupt"
        | "_pipeline_blocked" => serde_json::Value::Null,
        channel if RUNTIME_STRING_CHANNELS.contains(&channel) => json!(""),
        _ => serde_json::Value::Null,
    }
}

pub(super) fn internal_result_key(key: &str) -> bool {
    INTERNAL_RESULT_KEYS.contains(&key)
}

async fn ensure_initial_checkpoint(
    checkpointer: &dyn Checkpointer,
    schema: &StateSchema,
    initial: &InitialState,
    entry_point: &str,
    context: &dyn InvocationContext,
) -> adk_rust::Result<()> {
    if checkpointer.load(context.session_id()).await?.is_none() {
        let mut state = schema.initialize_state();
        let mut first = invocation_state(context, Some(&initial.defaults), None);
        initial.seed_context_view(&mut first);
        for (key, value) in first {
            if initial.reducers.contains_key(&key) {
                state.insert(key, value);
            } else {
                schema.apply_update(&mut state, &key, value);
            }
        }
        let checkpoint =
            Checkpoint::new(context.session_id(), state, 0, vec![entry_point.to_owned()]);
        checkpointer.save(&checkpoint).await?;
    }
    Ok(())
}

/// Persist the first frontier before any node can call a model or tool.
/// ADK restores it and receives no extra input, so append reducers run once.
/// A typed channel's default is its initial value, never an update applied to
/// that same default.
fn with_initial_checkpoint(
    builder: GraphAgentBuilder,
    checkpointer: Arc<dyn Checkpointer>,
    schema: StateSchema,
    initial: InitialState,
    entry_point: String,
) -> GraphAgentBuilder {
    let initial = Arc::new(initial);
    builder
        .before_agent_callback(move |context| {
            let checkpointer = checkpointer.clone();
            let schema = schema.clone();
            let initial = Arc::clone(&initial);
            let entry_point = entry_point.clone();
            async move {
                ensure_initial_checkpoint(
                    checkpointer.as_ref(),
                    &schema,
                    &initial,
                    &entry_point,
                    context.as_ref(),
                )
                .await
            }
        })
        .input_mapper(|_| State::new())
}

/// What a root pipeline's first frontier is built from.
struct InitialState {
    defaults: BTreeMap<String, serde_json::Value>,
    reducers: Arc<BTreeMap<String, StateReducer>>,
    /// The reader's context view as graph-state messages (#1668).
    context_view: Option<Arc<Vec<serde_json::Value>>>,
    /// The pipeline declares `messages` in its own state.
    declares_messages: bool,
    /// Some node can read `chat_history` (#1913).
    names_chat_history: bool,
}

impl InitialState {
    /// ADR-0050 decision 9 (#1668): the pipeline's view becomes `chat_history`
    /// and, as the SDK did when a pipeline declares no `messages` of its own,
    /// the head of `messages` before this turn's question. It runs only where
    /// the first frontier is built, so a resumed or recovered run, whose
    /// checkpoint already holds its state, is never seeded again.
    ///
    /// #1913: every checkpoint re-serializes what is seeded here, so the view
    /// is stored twice only when both copies can be read: `chat_history` only
    /// when the definition names it, `messages` only when the pipeline does
    /// not declare its own.
    fn seed_context_view(&self, state: &mut State) {
        let Some(view) = self.context_view.as_deref() else {
            return;
        };
        // Without a question (a wake) `messages` stays unset: an LLM node
        // reading it takes its last entry as the task.
        let head = (!self.declares_messages)
            .then(|| state.get_mut("messages"))
            .flatten()
            .and_then(serde_json::Value::as_array_mut);
        let seeded_head = head.is_some();
        if let Some(question) = head {
            let mut messages = view.clone();
            messages.append(question);
            *question = messages;
        }
        if self.names_chat_history || !seeded_head {
            state.insert("chat_history".to_owned(), json!(view));
        }
    }
}

/// A graph-state message seeded from the reader's context view (#1668): an
/// earlier turn's text, never an answer of this run.
fn seeded_context_message(message: &serde_json::Value) -> bool {
    message
        .get("additional_kwargs")
        .and_then(|additional| additional.get(crate::agents::assembly::CONTEXT_VIEW_MARKER_KEY))
        .and_then(serde_json::Value::as_bool)
        == Some(true)
}

/// Whether any key or string of a pipeline document contains `needle`, after
/// YAML unescaping, so a node that names a channel is never missed.
fn yaml_names(value: &serde_yaml_ng::Value, needle: &str) -> bool {
    match value {
        serde_yaml_ng::Value::String(text) => text.contains(needle),
        serde_yaml_ng::Value::Sequence(items) => items.iter().any(|item| yaml_names(item, needle)),
        serde_yaml_ng::Value::Mapping(map) => map
            .iter()
            .any(|(key, value)| yaml_names(key, needle) || yaml_names(value, needle)),
        serde_yaml_ng::Value::Tagged(tagged) => yaml_names(&tagged.value, needle),
        serde_yaml_ng::Value::Null
        | serde_yaml_ng::Value::Bool(_)
        | serde_yaml_ng::Value::Number(_) => false,
    }
}

fn resume_state_with_visit(resume: PipelineResume, tool_visit: Option<&String>) -> State {
    let mut resume_state = resume.into_state();
    if let Some(visit) = tool_visit {
        resume_state
            .entry(APPLICATION_VISIT_STATE_KEY.to_owned())
            .or_insert_with(|| serde_json::Value::String(visit.clone()));
    }
    resume_state
}

fn invocation_state(
    context: &dyn InvocationContext,
    defaults: Option<&BTreeMap<String, serde_json::Value>>,
    resume: Option<&State>,
) -> State {
    let mut state: State = defaults
        .map(|defaults| defaults.clone().into_iter().collect())
        .unwrap_or_default();
    if resume.is_none() {
        // ADR-0058 E1.16 (option B): `input` is what the person typed, byte
        // for byte: the first text part (`session.rs`
        // `ordinary_user_content`). The attachment blocks the worker wrote
        // after it are carried apart, and a model prompt that embeds the
        // typed text gets them after it (`model_prompt.rs`).
        let mut texts = context
            .user_content()
            .parts
            .iter()
            .filter_map(|part| match part {
                Part::Text { text } => Some(text.as_str()),
                _ => None,
            });
        let typed = texts.next().unwrap_or_default();
        let attachments = texts.collect::<Vec<_>>();
        if !typed.is_empty() || !attachments.is_empty() {
            state.insert("input".to_owned(), json!(typed));
            state.insert(
                "messages".to_owned(),
                json!([{"role": "user", "content": typed}]),
            );
            // A new turn replaces the last turn's blocks, or clears them.
            state.insert(
                TURN_ATTACHMENTS_STATE_KEY.to_owned(),
                turn_attachments_value(typed, &attachments).unwrap_or(serde_json::Value::Null),
            );
        }
    }
    state.insert("session_id".to_owned(), json!(context.session_id()));
    if let Some(resume) = resume {
        state.extend(resume.clone());
    }
    state
}

fn parse_pipeline_nodes(
    raw_nodes: Vec<serde_yaml_ng::Value>,
    state: &BTreeMap<String, String>,
) -> Result<(Vec<PipelineNodeDefinition>, BTreeSet<String>), PipelineConfigurationError> {
    let mut nodes = Vec::with_capacity(raw_nodes.len());
    let mut node_ids = BTreeSet::new();
    for raw_node in raw_nodes {
        let node = parse_pipeline_node(&raw_node)
            .map_err(|refusal| refusal.at(raw_node_place(&raw_node, nodes.len())))?;
        let place = || node_place(node.id());
        if matches!(
            node.id(),
            SUBGRAPH_RESULT_NODE | SUBGRAPH_ENTRY_NODE | FINISHED_TURN_NODE
        ) {
            return Err(PipelineConfigurationError::Invalid(
                "a pipeline node identifier is reserved",
            )
            .at(place()));
        }
        if !node_ids.insert(node.id().to_owned()) {
            return Err(PipelineConfigurationError::Invalid(
                "pipeline node identifiers must be unique",
            )
            .at(place()));
        }
        nodes.push(node);
    }
    let map_owned = nodes
        .iter()
        .filter_map(|node| match node {
            PipelineNodeDefinition::Map(map) => Some(map.runtime().worker.as_str()),
            _ => None,
        })
        .collect::<BTreeSet<_>>();
    for node in &nodes {
        if !map_owned.contains(node.id()) {
            validate_node_state(node, state)
                .and_then(|()| validate_shaping_channels(node, state))
                .map_err(|refusal| refusal.at(node_place(node.id())))?;
        }
    }
    Ok((nodes, node_ids))
}

/// How a refusal names a node, a state variable or a mapped key: quoted and
/// short, so that a long name cannot fill the line.
fn quoted_name(name: &str) -> String {
    const MAX_CHARS: usize = 80;
    let kept: String = name.chars().take(MAX_CHARS).collect();
    let cut = if kept.len() < name.len() { "..." } else { "" };
    format!("\"{kept}{cut}\"")
}

fn node_place(id: &str) -> String {
    format!("node {}", quoted_name(id))
}

/// The place of a node that did not parse: its id, or its position.
fn raw_node_place(raw_node: &serde_yaml_ng::Value, index: usize) -> String {
    raw_node
        .get("id")
        .and_then(serde_yaml_ng::Value::as_str)
        .map_or_else(|| format!("node number {}", index + 1), node_place)
}

/// A refusal of `node` about one variable it names.
fn undeclared(node: &PipelineNodeDefinition, role: &str, key: &str) -> PipelineConfigurationError {
    PipelineConfigurationError::InvalidAt {
        place: node_place(node.id()),
        reason: format!(
            "the {role} {} is not declared in the pipeline state",
            quoted_name(key)
        ),
    }
}

/// Whether the compiler has a parse arm for `node_type`: any refusal other than
/// the unknown-type one counts as admitted. The shared admission-parity test
/// probes every node type of the fixture through the real parser.
#[cfg(test)]
pub(super) fn node_type_has_parse_arm(node_type: &str) -> bool {
    let mut node = serde_yaml_ng::Mapping::new();
    node.insert("id".into(), "probe".into());
    node.insert("type".into(), node_type.into());
    !matches!(
        parse_pipeline_node(&serde_yaml_ng::Value::Mapping(node)),
        Err(PipelineConfigurationError::Unsupported(_))
    )
}

#[allow(
    clippy::too_many_lines,
    reason = "Single exhaustive node-type dispatch table asserted by node_admission_parity_tests."
)]
fn parse_pipeline_node(
    raw_node: &serde_yaml_ng::Value,
) -> Result<PipelineNodeDefinition, PipelineConfigurationError> {
    let node_type = yaml_string_field(raw_node, "type")?;
    let encoded = serde_yaml_ng::to_string(raw_node)
        .map_err(|source| PipelineConfigurationError::MalformedYaml { source })?;
    match node_type {
        "code" => CodeNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::Code)
            .map_err(PipelineConfigurationError::Invalid),
        "decision" => DecisionNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::Decision)
            .map_err(|error| match error {
                DecisionConfigurationError::ResourceExhausted => {
                    node_limit(PipelineNodeLimit::Decision)
                }
                DecisionConfigurationError::Invalid(reason) => {
                    PipelineConfigurationError::Invalid(reason)
                }
                DecisionConfigurationError::MalformedYaml { source } => {
                    PipelineConfigurationError::MalformedYaml { source }
                }
            }),
        "map" => MapNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::Map)
            .map_err(|error| match error {
                MapYamlError::ReductionAndJoin => {
                    PipelineConfigurationError::Invalid(MAP_REDUCTION_AND_JOIN)
                }
                MapYamlError::ReductionAndOnError => {
                    PipelineConfigurationError::Invalid(MAP_REDUCTION_AND_ON_ERROR)
                }
                MapYamlError::JoinMerge => PipelineConfigurationError::Invalid(MAP_JOIN_MERGE),
                MapYamlError::Invalid => {
                    PipelineConfigurationError::Invalid("a Map node is invalid")
                }
            }),
        "parallel" => ParallelNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::Parallel)
            .map_err(|error| match error {
                ParallelConfigurationError::ResourceExhausted => {
                    node_limit(PipelineNodeLimit::Parallel)
                }
                _ => PipelineConfigurationError::Invalid("a fixed Parallel node is invalid"),
            }),
        "agent" => ApplicationNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::Application)
            .map_err(|error| match error {
                ApplicationConfigurationError::ResourceExhausted => {
                    node_limit(PipelineNodeLimit::Agent)
                }
                ApplicationConfigurationError::Invalid(reason)
                | ApplicationConfigurationError::Unsupported(reason) => {
                    PipelineConfigurationError::Invalid(reason)
                }
                ApplicationConfigurationError::MalformedYaml { source } => {
                    PipelineConfigurationError::MalformedYaml { source }
                }
            }),
        "toolkit" | "mcp" => DirectToolNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::DirectTool)
            .map_err(|error| match error {
                DirectToolConfigurationError::ResourceExhausted => {
                    node_limit(PipelineNodeLimit::DirectTool)
                }
                DirectToolConfigurationError::Invalid(reason)
                | DirectToolConfigurationError::Unsupported(reason) => {
                    PipelineConfigurationError::Invalid(reason)
                }
                DirectToolConfigurationError::MalformedYaml { source } => {
                    PipelineConfigurationError::MalformedYaml { source }
                }
            }),
        "hitl" => HitlNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::Hitl)
            .map_err(|error| match error {
                HitlConfigurationError::ResourceExhausted => node_limit(PipelineNodeLimit::Hitl),
                _ => PipelineConfigurationError::Invalid("a HITL node is invalid"),
            }),
        "http" => parse_http_pipeline_node(&encoded),
        "db" => parse_db_pipeline_node(&encoded),
        "llm" => LlmNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::Llm)
            .map_err(|error| match error {
                LlmConfigurationError::ResourceExhausted => node_limit(PipelineNodeLimit::Llm),
                LlmConfigurationError::Invalid(reason)
                | LlmConfigurationError::Unsupported(reason) => {
                    PipelineConfigurationError::Invalid(reason)
                }
                LlmConfigurationError::MalformedYaml { source } => {
                    PipelineConfigurationError::MalformedYaml { source }
                }
            }),
        "printer" => PrinterNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::Printer)
            .map_err(|error| match error {
                PrinterConfigurationError::ResourceExhausted => {
                    node_limit(PipelineNodeLimit::Printer)
                }
                _ => PipelineConfigurationError::Invalid("a Printer node is invalid"),
            }),
        "router" => RouterNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::Router)
            .map_err(|error| match error {
                RouterConfigurationError::ResourceExhausted => {
                    node_limit(PipelineNodeLimit::Router)
                }
                _ => PipelineConfigurationError::Invalid("a Router node is invalid"),
            }),
        "state_modifier" => StateModifierNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::StateModifier)
            .map_err(|error| match error {
                StateModifierConfigurationError::ResourceExhausted => {
                    node_limit(PipelineNodeLimit::StateModifier)
                }
                _ => PipelineConfigurationError::Invalid("a state modifier node is invalid"),
            }),
        "split_out" => SplitOutNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::SplitOut)
            .map_err(shaping_refusal),
        "aggregate" => AggregateNodeDefinition::from_yaml(&encoded)
            .map(PipelineNodeDefinition::Aggregate)
            .map_err(shaping_refusal),
        _ => Err(PipelineConfigurationError::Unsupported(
            "the pipeline contains a node type that is not enabled",
        )),
    }
}

fn shaping_refusal(error: ShapingConfigurationError) -> PipelineConfigurationError {
    match error {
        ShapingConfigurationError::Invalid(reason) => PipelineConfigurationError::Invalid(reason),
        ShapingConfigurationError::MalformedYaml { source } => {
            PipelineConfigurationError::MalformedYaml { source }
        }
        ShapingConfigurationError::ResourceExhausted => {
            PipelineConfigurationError::Invalid("a data shaping node exceeds its limits")
        }
    }
}

const fn node_limit(family: PipelineNodeLimit) -> PipelineConfigurationError {
    PipelineConfigurationError::LimitExceeded(PipelineLimit::Node(family))
}

fn parse_http_pipeline_node(
    encoded: &str,
) -> Result<PipelineNodeDefinition, PipelineConfigurationError> {
    HttpActionNodeDefinition::from_yaml(encoded)
        .map(PipelineNodeDefinition::Http)
        .map_err(|error| match error {
            HttpActionConfigurationError::ResourceExhausted => node_limit(PipelineNodeLimit::Http),
            _ => PipelineConfigurationError::Invalid("an HTTP Request node is invalid"),
        })
}

fn parse_db_pipeline_node(
    encoded: &str,
) -> Result<PipelineNodeDefinition, PipelineConfigurationError> {
    DbActionNodeDefinition::from_yaml(encoded)
        .map(PipelineNodeDefinition::Db)
        .map_err(|error| match error {
            DbActionConfigurationError::ResourceExhausted => node_limit(PipelineNodeLimit::Db),
            _ => PipelineConfigurationError::Invalid("a DB node is invalid"),
        })
}

#[allow(clippy::too_many_lines)] // One exhaustive arm per node family keeps each rule visible.
fn validate_node_state(
    node: &PipelineNodeDefinition,
    state: &BTreeMap<String, String>,
) -> Result<(), PipelineConfigurationError> {
    for key in node.input_keys() {
        if !builtin_state_key(key) && !state.contains_key(key) {
            return Err(undeclared(node, "input", key));
        }
    }
    for key in node.output_keys().iter().chain(node.cleaned_keys()) {
        // The reader's context view (#1668) is read, never written.
        if key == "chat_history" {
            return Err(PipelineConfigurationError::Invalid(
                "a node cannot write the chat_history context view",
            ));
        }
        if !builtin_state_key(key) && !state.contains_key(key) {
            return Err(undeclared(node, "output", key));
        }
    }
    match node {
        PipelineNodeDefinition::Map(node) => {
            let map = node.runtime();
            // Append (v1 included) lands the ordered collection, keyed one
            // object (a Map never merges: its items share their keys).
            let destination = match map.join() {
                JoinMode::Append => "list",
                JoinMode::Keyed | JoinMode::Merge => "dict",
            };
            if state.get(&map.source).map(String::as_str) != Some("list")
                || state.get(&map.destination).map(String::as_str) != Some(destination)
                || builtin_state_key(&map.source)
                || builtin_state_key(&map.destination)
            {
                return Err(PipelineConfigurationError::Invalid(
                    "a Map source must be a declared business list and its destination a list (append) or dict (keyed)",
                ));
            }
        }
        PipelineNodeDefinition::Parallel(node) => {
            // Append lands the ordered collection; keyed and merge land one object.
            let kind = match node.join() {
                JoinMode::Append => "list",
                JoinMode::Keyed | JoinMode::Merge => "dict",
            };
            if builtin_state_key(node.output_key())
                || reserved_user_state_key(node.output_key())
                || state.get(node.output_key()).map(String::as_str) != Some(kind)
            {
                return Err(PipelineConfigurationError::Invalid(
                    "a fixed Parallel output must be a declared list (append) or dict (keyed, merge) channel",
                ));
            }
        }
        PipelineNodeDefinition::Application(application) => {
            if let Some(key) = application
                .mapped_variables()
                .find(|key| !builtin_state_key(key) && !state.contains_key(*key))
            {
                return Err(undeclared(node, "mapped variable", key));
            }
        }
        PipelineNodeDefinition::DirectTool(tool) => {
            for mapping in tool.input_mapping().values() {
                if let DirectToolInputMapping::Variable(key) = mapping
                    && !builtin_state_key(key)
                    && !state.contains_key(key)
                {
                    return Err(undeclared(node, "mapped variable", key));
                }
            }
        }
        PipelineNodeDefinition::Llm(llm) => {
            llm.output_schema(state).map_err(|_| {
                PipelineConfigurationError::Invalid("an LLM node output schema is invalid")
            })?;
            for mapping in llm.input_mapping().values() {
                if let super::llm::LlmInputMapping::Variable(key) = mapping
                    && !builtin_state_key(key)
                    && !state.contains_key(key)
                {
                    return Err(undeclared(node, "mapped variable", key));
                }
            }
        }
        PipelineNodeDefinition::Printer(printer) => {
            if let PrinterInputMapping::Variable(key) = printer.mapping()
                && !builtin_state_key(key)
                && !state.contains_key(key)
            {
                return Err(undeclared(node, "mapped variable", key));
            }
        }
        PipelineNodeDefinition::Http(node) => {
            if let Some(output_key) = node.output_keys().first()
                && let Some(kind) = state.get(output_key)
                && !matches!(kind.as_str(), "dict" | "str")
            {
                return Err(PipelineConfigurationError::Invalid(
                    "an HTTP Request node output must target a dict or str state variable",
                ));
            }
        }
        PipelineNodeDefinition::Decision(_)
        | PipelineNodeDefinition::Db(_)
        | PipelineNodeDefinition::Hitl(_)
        | PipelineNodeDefinition::Router(_)
        | PipelineNodeDefinition::Code(_)
        | PipelineNodeDefinition::StateModifier(_)
        | PipelineNodeDefinition::SplitOut(_)
        | PipelineNodeDefinition::Aggregate(_) => {}
    }
    if let Some(key) = node
        .edit_state_key()
        .filter(|key| !state.contains_key(*key))
    {
        return Err(undeclared(node, "edited variable", key));
    }
    Ok(())
}

/// Shaping nodes read one user source and overwrite one distinct user list.
fn validate_shaping_channels(
    node: &PipelineNodeDefinition,
    state: &BTreeMap<String, String>,
) -> Result<(), PipelineConfigurationError> {
    let source_kind = match node {
        PipelineNodeDefinition::SplitOut(node) => node.source_state_type(),
        PipelineNodeDefinition::Aggregate(_) => "list",
        PipelineNodeDefinition::Code(_)
        | PipelineNodeDefinition::Application(_)
        | PipelineNodeDefinition::Parallel(_)
        | PipelineNodeDefinition::Map(_)
        | PipelineNodeDefinition::Decision(_)
        | PipelineNodeDefinition::DirectTool(_)
        | PipelineNodeDefinition::Hitl(_)
        | PipelineNodeDefinition::Http(_)
        | PipelineNodeDefinition::Db(_)
        | PipelineNodeDefinition::Llm(_)
        | PipelineNodeDefinition::Printer(_)
        | PipelineNodeDefinition::Router(_)
        | PipelineNodeDefinition::StateModifier(_) => return Ok(()),
    };
    let user_key = |key: &str| !builtin_state_key(key) && !reserved_user_state_key(key);
    let ([source], [output]) = (node.input_keys(), node.output_keys()) else {
        return Err(PipelineConfigurationError::Invalid(
            "a data shaping node needs one source and one output",
        ));
    };
    if source == output
        || !user_key(source)
        || !user_key(output)
        || state.get(source).map(String::as_str) != Some(source_kind)
        || state.get(output).map(String::as_str) != Some("list")
    {
        return Err(PipelineConfigurationError::Invalid(
            "a data shaping node needs a typed user source and a distinct user list output",
        ));
    }
    Ok(())
}

fn validate_state(
    raw: serde_yaml_ng::Mapping,
) -> Result<ValidatedState, PipelineConfigurationError> {
    if raw.len() > MAX_PIPELINE_STATE_KEYS {
        return Err(PipelineConfigurationError::ResourceExhausted);
    }
    let mut state = BTreeMap::new();
    let mut defaults = BTreeMap::new();
    let mut declaration_order = Vec::with_capacity(raw.len());
    let mut reducers = BTreeMap::new();
    for (raw_key, raw_kind) in raw {
        let Some(key) = raw_key.as_str().map(ToOwned::to_owned) else {
            return Err(PipelineConfigurationError::Invalid(
                "a pipeline state key must be a string",
            ));
        };
        let place = || format!("state variable {}", quoted_name(&key));
        let kind = serde_yaml_ng::from_value::<RawStateType>(raw_kind).map_err(|_| {
            PipelineConfigurationError::Invalid("a pipeline state type is malformed").at(place())
        })?;
        if !valid_output_key(&key) || reserved_user_state_key(&key) {
            return Err(PipelineConfigurationError::Invalid(
                "a pipeline state key is malformed or reserved",
            )
            .at(place()));
        }
        let normalized = match kind.name() {
            "str" | "string" => "str",
            "int" | "number" => "int",
            "float" => "float",
            "bool" => "bool",
            "list" => "list",
            // Issue 3549: the editor labels `dict` "Json", and legacy YAML says `json`.
            "dict" | "json" => "dict",
            _ => {
                return Err(PipelineConfigurationError::Unsupported(
                    "the pipeline declares an unsupported state type",
                ));
            }
        };
        if (key == "input" && normalized != "str") || (key == "messages" && normalized != "list") {
            return Err(PipelineConfigurationError::Invalid(
                "a built-in pipeline state key has the wrong type",
            )
            .at(place()));
        }
        let value = kind
            .configured_value()
            .cloned()
            .unwrap_or_else(|| default_state_value(normalized));
        if !state_value_matches(normalized, &value) {
            return Err(PipelineConfigurationError::InvalidAt {
                place: place(),
                reason: format!("the default value is not of the type {normalized}"),
            });
        }
        if let Some(reducer) =
            typed_reducer(&key, &kind, normalized, &value).map_err(|refusal| refusal.at(place()))?
        {
            reducers.insert(key.clone(), reducer);
        }
        defaults.insert(key.clone(), value);
        declaration_order.push(key.clone());
        state.insert(key, normalized.to_owned());
    }
    Ok((state, defaults, declaration_order, reducers))
}

/// The typed reducer one state declaration selects; `None` overwrites.
fn typed_reducer(
    key: &str,
    kind: &RawStateType,
    normalized: &str,
    default: &serde_json::Value,
) -> Result<Option<StateReducer>, PipelineConfigurationError> {
    let Some(name) = kind.reducer() else {
        return Ok(None);
    };
    if matches!(key, "input" | "messages") {
        return Err(PipelineConfigurationError::Invalid(
            "a built-in pipeline state key cannot declare a reducer",
        ));
    }
    let Some(reducer) = StateReducer::parse(name).map_err(|_| {
        PipelineConfigurationError::Invalid("a pipeline state reducer is not supported")
    })?
    else {
        return Ok(None);
    };
    if reducer.state_type() != normalized {
        return Err(PipelineConfigurationError::Invalid(
            "a pipeline state reducer does not match its state type",
        ));
    }
    reducer.check_held(default).map_err(|_| {
        PipelineConfigurationError::Invalid("a pipeline state default exceeds its reducer bounds")
    })?;
    Ok(Some(reducer))
}

/// Channels whose writes must replace the value: a v1 Map destination (it
/// writes main's whole `{index, outputs}` collection), a Parallel output, a shaping output, a HITL edit, a `StateModifier` clean, and
/// every output of a node that runs inside a Parallel or Map parent (its
/// updates never pass the top-level [`ReducerGuard`]).
fn validate_overwrite_channels(
    nodes: &[PipelineNodeDefinition],
    reducers: &BTreeMap<String, StateReducer>,
    fanout_owned: &BTreeSet<String>,
) -> Result<(), PipelineConfigurationError> {
    if reducers.is_empty() {
        return Ok(());
    }
    for node in nodes {
        let replaced: Vec<&str> = if fanout_owned.contains(node.id()) {
            node.output_keys()
                .iter()
                .chain(node.cleaned_keys())
                .map(String::as_str)
                .chain(node.edit_state_key())
                .collect()
        } else {
            match node {
                // A v2 Map lands through its declared reducer, checked in
                // `validate_fanout_joins`; a v1 Map keeps main's overwrite.
                PipelineNodeDefinition::Map(map) if map.runtime().policy.is_none() => {
                    vec![map.runtime().destination.as_str()]
                }
                PipelineNodeDefinition::SplitOut(_) | PipelineNodeDefinition::Aggregate(_) => {
                    node.output_keys().iter().map(String::as_str).collect()
                }
                PipelineNodeDefinition::Hitl(_) => node.edit_state_key().into_iter().collect(),
                PipelineNodeDefinition::StateModifier(_) => {
                    node.cleaned_keys().iter().map(String::as_str).collect()
                }
                // A Parallel output lands through its declared reducer; the
                // join mode is checked against it in `validate_fanout_joins`.
                PipelineNodeDefinition::Parallel(_)
                | PipelineNodeDefinition::Map(_)
                | PipelineNodeDefinition::Code(_)
                | PipelineNodeDefinition::Application(_)
                | PipelineNodeDefinition::Decision(_)
                | PipelineNodeDefinition::DirectTool(_)
                | PipelineNodeDefinition::Http(_)
                | PipelineNodeDefinition::Db(_)
                | PipelineNodeDefinition::Llm(_)
                | PipelineNodeDefinition::Printer(_)
                | PipelineNodeDefinition::Router(_) => Vec::new(),
            }
        };
        if replaced.iter().any(|key| reducers.contains_key(*key)) {
            return Err(PipelineConfigurationError::Invalid(
                "this state channel must use the overwrite reducer",
            ));
        }
    }
    Ok(())
}

/// Save-time check that every Parallel and v2 Map join can land on its
/// output key's declared reducer (`JoinMode::check`), so no combination is
/// discovered at run time.
fn validate_fanout_joins(
    nodes: &[PipelineNodeDefinition],
    reducers: &BTreeMap<String, StateReducer>,
) -> Result<(), PipelineConfigurationError> {
    for node in nodes {
        if let PipelineNodeDefinition::Parallel(parallel) = node {
            parallel
                .join()
                .check(
                    parallel.on_error(),
                    reducers.get(parallel.output_key()).copied(),
                )
                .map_err(|_| {
                    PipelineConfigurationError::Invalid(
                        "a fixed Parallel join does not match its output reducer or On Error",
                    )
                })?;
        }
        if let PipelineNodeDefinition::Map(map) = node
            && map.runtime().policy.is_some()
        {
            let map = map.runtime();
            map.join()
                .check(map.on_error(), reducers.get(&map.destination).copied())
                .map_err(|_| {
                    PipelineConfigurationError::Invalid(
                        "a Map join does not match its destination reducer or On Error",
                    )
                })?;
        }
    }
    Ok(())
}

fn default_state_value(kind: &str) -> serde_json::Value {
    match kind {
        "str" => json!(""),
        "int" => json!(0),
        "float" => json!(0.0),
        "bool" => json!(false),
        "list" => json!([]),
        "dict" => json!({}),
        _ => serde_json::Value::Null,
    }
}

pub(super) fn state_value_matches(kind: &str, value: &serde_json::Value) -> bool {
    match kind {
        "str" => value.is_string(),
        "int" => value.as_i64().is_some() || value.as_u64().is_some(),
        "float" => value.as_f64().is_some(),
        "bool" => value.is_boolean(),
        "list" => value.is_array(),
        "dict" => value.is_object(),
        _ => false,
    }
}

fn builtin_state_key(key: &str) -> bool {
    matches!(
        key,
        "input"
            | "messages"
            // The reader's context view (#1668): read by name, never declared.
            | "chat_history"
            | "output"
            | "result"
            | "router_output"
            | "elitea_response"
            | "printer_output"
            | "state_types"
            | "context_info"
            | "hitl_decisions"
            | "hitl_interrupt"
            | "parallel_tasks"
            | "_pipeline_blocked"
            | "session_id"
    )
}

pub(super) fn reserved_user_state_key(key: &str) -> bool {
    key.starts_with("__elitea_application_variable_")
        || key == HITL_RESUME_STATE_KEY
        || key == DIRECT_TOOL_RESUME_STATE_KEY
        || key == LLM_TOOL_RESUME_STATE_KEY
        || key == super::application::PARALLEL_AGENT_INPUTS_STATE_KEY
        || key == PARALLEL_LLM_INPUTS_STATE_KEY
        || key == PIPELINE_NODE_EVENT_SCOPE_STATE_KEY
        || key == PIPELINE_RESULT_TRACE_STATE_KEY
        || key == TURN_ATTACHMENTS_STATE_KEY
        || key == INPUT_ORIGIN_STATE_KEY
        || key == elitea_agent_runtime::graph::node_settings::EXECUTED_ONCE_KEY
        || matches!(
            key,
            APPLICATION_TASK_STATE_KEY
                | APPLICATION_MESSAGES_STATE_KEY
                | APPLICATION_RESULT_STATE_KEY
                | APPLICATION_VISIT_STATE_KEY
                | super::application::APPLICATION_INPUT_ORIGIN_STATE_KEY
                | SUBGRAPH_RESULT_NODE
                | SUBGRAPH_ENTRY_NODE
                | FINISHED_TURN_NODE
        )
        || matches!(
            key,
            "output"
                | "result"
                | "router_output"
                | "elitea_response"
                | "printer_output"
                | "state_types"
                | "context_info"
                | "hitl_decisions"
                | "hitl_interrupt"
                | "parallel_tasks"
                | "_pipeline_blocked"
                | "session_id"
                | "thread_id"
                | "execution_finished"
                | "chat_history"
        )
}

fn yaml_string_field<'a>(
    value: &'a serde_yaml_ng::Value,
    field: &str,
) -> Result<&'a str, PipelineConfigurationError> {
    value
        .as_mapping()
        .and_then(|mapping| mapping.get(serde_yaml_ng::Value::String(field.to_owned())))
        .and_then(serde_yaml_ng::Value::as_str)
        .ok_or(PipelineConfigurationError::Invalid(
            "a pipeline node is missing a string type",
        ))
}

fn validate_static_interrupts(
    nodes: Vec<String>,
    known: &BTreeSet<String>,
) -> Result<Vec<String>, PipelineConfigurationError> {
    let mut unique = BTreeSet::new();
    for node in nodes {
        if !valid_graph_id(&node) || !known.contains(&node) || !unique.insert(node) {
            return Err(PipelineConfigurationError::Invalid(
                "a static interrupt must name one unique stored node",
            ));
        }
    }
    Ok(unique.into_iter().collect())
}

/// Folds the optional policies into a definition digest. Each one is folded
/// only when present, so a document without it keeps its existing definition
/// bytes and checkpoint lineage.
fn fold_policy_digests(
    mut definition: [u8; 32],
    reducers: &BTreeMap<String, StateReducer>,
    (before, after): (&[String], &[String]),
    (recovery, settings): (
        &recovery_definition::RecoveryCatalog,
        &settings_definition::SettingsCatalog,
    ),
) -> [u8; 32] {
    if !reducers.is_empty() {
        definition = reducers_digest(definition, reducers);
    }
    if !before.is_empty() || !after.is_empty() {
        definition = super::static_pause::policy_digest(definition, before, after);
    }
    settings.bind_digest(recovery.bind_digest(definition))
}

fn definition_digest(
    entry_point: &str,
    state: &BTreeMap<String, String>,
    state_defaults: &BTreeMap<String, serde_json::Value>,
    state_declaration_order: &[String],
    nodes: &[PipelineNodeDefinition],
) -> [u8; 32] {
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(PIPELINE_DIGEST_DOMAIN);
    digest_field(&mut context, entry_point.as_bytes());
    for (key, kind) in state {
        digest_field(&mut context, key.as_bytes());
        digest_field(&mut context, kind.as_bytes());
        if let Some(value) = state_defaults.get(key) {
            let encoded = serde_json::to_vec(value).unwrap_or_default();
            digest_field(&mut context, &encoded);
        }
    }
    for key in state_declaration_order {
        digest_field(&mut context, key.as_bytes());
    }
    for node in nodes {
        digest_field(&mut context, node.id().as_bytes());
        let kind = match node {
            PipelineNodeDefinition::Code(_) => b"code".as_slice(),
            PipelineNodeDefinition::Application(_) => b"agent".as_slice(),
            PipelineNodeDefinition::Parallel(_) => b"parallel".as_slice(),
            PipelineNodeDefinition::Map(_) => b"map".as_slice(),
            PipelineNodeDefinition::Decision(_) => b"decision".as_slice(),
            PipelineNodeDefinition::DirectTool(node) => {
                node.selection().kind().wire_name().as_bytes()
            }
            PipelineNodeDefinition::Hitl(_) => b"hitl".as_slice(),
            PipelineNodeDefinition::Http(_) => b"http".as_slice(),
            PipelineNodeDefinition::Db(_) => b"db".as_slice(),
            PipelineNodeDefinition::Llm(_) => b"llm".as_slice(),
            PipelineNodeDefinition::Printer(_) => b"printer".as_slice(),
            PipelineNodeDefinition::Router(_) => b"router".as_slice(),
            PipelineNodeDefinition::StateModifier(_) => b"state_modifier".as_slice(),
            PipelineNodeDefinition::SplitOut(_) => b"split_out".as_slice(),
            PipelineNodeDefinition::Aggregate(_) => b"aggregate".as_slice(),
        };
        digest_field(&mut context, kind);
        digest_field(&mut context, &node.config_digest());
    }
    let digest = context.finish();
    let mut output = [0_u8; 32];
    output.copy_from_slice(digest.as_ref());
    output
}

fn digest_field(context: &mut digest::Context, value: &[u8]) {
    context.update(&(value.len() as u64).to_be_bytes());
    context.update(value);
}

const REDUCER_DIGEST_DOMAIN: &[u8] = b"elitea.graph.pipeline.state-reducers.v1\0";

/// Folds the typed reducers into a definition digest. Callers fold only when
/// at least one exists, so overwrite-only definitions keep their digest.
pub(super) fn reducers_digest(
    base: [u8; 32],
    reducers: &BTreeMap<String, StateReducer>,
) -> [u8; 32] {
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(REDUCER_DIGEST_DOMAIN);
    context.update(&base);
    context.update(&(reducers.len() as u64).to_be_bytes());
    for (key, reducer) in reducers {
        digest_field(&mut context, key.as_bytes());
        digest_field(&mut context, reducer.tag().as_bytes());
    }
    let mut output = [0_u8; 32];
    output.copy_from_slice(context.finish().as_ref());
    output
}

/// The bound a stored pipeline exceeded. Names the limit, never a value.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum PipelineLimit {
    /// The whole YAML document is larger than [`MAX_PIPELINE_YAML_BYTES`].
    YamlBytes,
    /// More than the maximum number of nodes.
    NodeCount,
    /// The document expands past [`PIPELINE_YAML_BUDGET`] once anchors and aliases are applied.
    YamlExpansion,
    /// One node of the named family exceeds its own size or entry-count bound.
    Node(PipelineNodeLimit),
}

/// Node family whose per-node bound was exceeded.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum PipelineNodeLimit {
    Agent,
    Db,
    Decision,
    DirectTool,
    Hitl,
    Http,
    Llm,
    Parallel,
    Printer,
    Router,
    StateModifier,
}

impl PipelineLimit {
    #[must_use]
    pub(crate) const fn as_str(self) -> &'static str {
        match self {
            Self::YamlBytes => "yaml_bytes",
            Self::NodeCount => "node_count",
            Self::YamlExpansion => "yaml_expansion",
            Self::Node(PipelineNodeLimit::Agent) => "nodes[].agent",
            Self::Node(PipelineNodeLimit::Db) => "nodes[].db",
            Self::Node(PipelineNodeLimit::Decision) => "nodes[].decision",
            Self::Node(PipelineNodeLimit::DirectTool) => "nodes[].direct_tool",
            Self::Node(PipelineNodeLimit::Hitl) => "nodes[].hitl",
            Self::Node(PipelineNodeLimit::Http) => "nodes[].http",
            Self::Node(PipelineNodeLimit::Llm) => "nodes[].llm",
            Self::Node(PipelineNodeLimit::Parallel) => "nodes[].parallel",
            Self::Node(PipelineNodeLimit::Printer) => "nodes[].printer",
            Self::Node(PipelineNodeLimit::Router) => "nodes[].router",
            Self::Node(PipelineNodeLimit::StateModifier) => "nodes[].state_modifier",
        }
    }
}

/// Graph-identifier position that held a value that cannot be an identifier.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum PipelineIdentifierField {
    EntryPoint,
    InterruptBefore,
    InterruptAfter,
    NodeId,
    Transition,
    DefaultOutput,
    DecisionNodes,
    RouterRoutes,
    HitlRoutes,
    MapWorker,
    ParallelBranchId,
    ParallelBranchNode,
    RecoveryRoute,
}

impl PipelineIdentifierField {
    #[must_use]
    pub(crate) const fn as_str(self) -> &'static str {
        match self {
            Self::EntryPoint => "entry_point",
            Self::InterruptBefore => "interrupt_before[]",
            Self::InterruptAfter => "interrupt_after[]",
            Self::NodeId => "nodes[].id",
            Self::Transition => "nodes[].transition",
            Self::DefaultOutput => "nodes[].default_output",
            Self::DecisionNodes => "nodes[].nodes[]",
            Self::RouterRoutes => "nodes[].routes[]",
            Self::HitlRoutes => "nodes[].routes.*",
            Self::MapWorker => "nodes[].worker",
            Self::ParallelBranchId => "nodes[].branches[].id",
            Self::ParallelBranchNode => "nodes[].branches[].node",
            Self::RecoveryRoute => "nodes[].recovery.on_failure.route",
        }
    }
}

impl fmt::Display for PipelineLimit {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str((*self).as_str())
    }
}

impl fmt::Display for PipelineIdentifierField {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str((*self).as_str())
    }
}

/// The data-free refusal of a Code node on a deployment with no admitted
/// sandbox backend (#3780). Its cause code routes it to the registered
/// "node type not available on this deployment" message instead of the generic
/// "Configuration type is not supported.".
pub(crate) const CODE_SANDBOX_UNAVAILABLE_MESSAGE: &str =
    "Code execution requires an admitted sandbox backend";

fn is_code_sandbox_unavailable(message: &str) -> bool {
    message == CODE_SANDBOX_UNAVAILABLE_MESSAGE
}

/// Cause code of [`CODE_SANDBOX_UNAVAILABLE_MESSAGE`].
pub(crate) const CODE_SANDBOX_UNAVAILABLE_CODE: &str = "graph.pipeline.code_sandbox_unavailable";

/// Stable, data-free stored-pipeline admission failure.
#[derive(Debug, Error)]
pub(crate) enum PipelineConfigurationError {
    #[error("the stored pipeline exceeds its resource bound")]
    ResourceExhausted,
    #[error("the stored pipeline exceeds a platform limit: {0}")]
    LimitExceeded(PipelineLimit),
    #[error("the stored pipeline has an invalid graph identifier in {0}")]
    InvalidIdentifier(PipelineIdentifierField),
    #[error("the stored pipeline YAML is malformed")]
    MalformedYaml {
        #[source]
        source: serde_yaml_ng::Error,
    },
    #[error("the stored pipeline is invalid: {0}")]
    Invalid(&'static str),
    /// [`Self::Invalid`] of one node or state variable (#4245). `place` names
    /// it and `reason` may name a variable; neither holds a state value.
    #[error("the stored pipeline is invalid: {place}: {reason}")]
    InvalidAt { place: String, reason: String },
    #[error("the stored pipeline requests an unavailable capability: {0}")]
    Unsupported(&'static str),
    #[error("the stored pipeline graph could not be compiled")]
    Graph(#[source] GraphError),
    /// A fan-out child (Parallel branch or Map worker) of a kind that is not
    /// admitted yet. Names the node (a validated identifier, never data) so
    /// each kind can be lifted on its own (Wave 3).
    #[error("the fan-out child node {node} is not supported yet: {refusal}")]
    FanoutChildUnsupported {
        node: String,
        refusal: FanoutChildRefusal,
    },
    /// A node's `settings:` block is refused (5b-1). Names the node (a
    /// validated identifier) and the contract refusal, never data.
    #[error("{}", refusal.message(node))]
    NodeSettings {
        node: String,
        refusal: elitea_agent_runtime::graph::node_settings::NodeSettingsRefusal,
    },
}

/// Why a fan-out child is refused before Wave 3.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum FanoutChildRefusal {
    /// The child node kind is not admitted as a fan-out child.
    Kind,
    /// A Router as the direct child: it routes inside a child pipeline
    /// (W3-2, brief D1). The same code as [`Self::Kind`], its own text.
    Router,
    /// An HTTP Request node inside a Parallel branch or Map worker (5d-2):
    /// fan-out child execution arrives with 5d-3; never silently falls back to root.
    Http,
    /// A DB node inside a Parallel branch or Map worker (5e-3):
    /// fan-out child execution arrives with 5e-4; never silently falls back to root.
    Db,
    /// A saved child pipeline contains a Parallel node, which binds its
    /// checkpoint authority to the started root only (FU-249).
    ContainsParallel,
    /// A Code worker or branch of a Map or Parallel inside a saved child
    /// pipeline: its visit scope is the run root's only (R4, W3-2b; FU-317).
    CodeBelowRoot,
    /// FU-291 D5/D-7: the member's saved Agent reaches a saved pipeline tool
    /// a member cannot run durably yet.
    AgentToolPipeline(ToolPipelineCause),
}

/// FU-291: why a member's saved Agent's pipeline tool cannot run durably yet.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum ToolPipelineCause {
    /// A Code node in the pipeline (FU-319: Main needs its tool-lineage edge).
    Code,
    /// An HTTP Request node in the pipeline (5d-3 adds fan-out child support).
    Http,
    /// A DB node in the pipeline (5e-4 adds fan-out child support).
    Db,
    /// An Agent node in the pipeline (a scoped ordinary descendant).
    Agent,
    /// The pipeline is reached through another Agent (tier 2 or deeper).
    NestedAgents,
    /// The member runs a saved pipeline whose Agent node calls a saved
    /// pipeline: that inner Agent is lent no nested thread admission.
    InSavedPipeline,
}

impl FanoutChildRefusal {
    #[must_use]
    pub(crate) const fn code(self) -> &'static str {
        match self {
            Self::Kind | Self::Router | Self::Http | Self::Db => {
                "graph.fanout.child_kind_unsupported"
            }
            Self::ContainsParallel => "graph.fanout.parallel_in_child_pipeline",
            Self::CodeBelowRoot => elitea_faults::codes::GRAPH_FANOUT_CODE_BELOW_ROOT.as_str(),
            Self::AgentToolPipeline(_) => {
                elitea_faults::codes::GRAPH_FANOUT_AGENT_TOOL_PIPELINE_UNSUPPORTED.as_str()
            }
        }
    }

    /// Whether `code` is a fan-out child refusal: fixed by editing the pipeline.
    #[must_use]
    pub(crate) fn is_code(code: &str) -> bool {
        [
            Self::Kind,
            Self::Router,
            Self::Http,
            Self::Db,
            Self::ContainsParallel,
            Self::CodeBelowRoot,
            Self::AgentToolPipeline(ToolPipelineCause::Code),
        ]
        .iter()
        .any(|refusal| refusal.code() == code)
    }
}

impl std::fmt::Display for FanoutChildRefusal {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter.write_str(match self {
            Self::Kind => "this node kind cannot run as a Parallel branch or Map worker",
            Self::Router => {
                "a Router runs inside a child pipeline, not as a Parallel branch or Map worker"
            }
            Self::Http => {
                "HTTP Request nodes inside Parallel or Map fan-out children are not supported yet (arrives with 5d-3)"
            }
            Self::Db => {
                "DB nodes inside Parallel or Map fan-out children are not supported yet (arrives with 5e-4)"
            }
            Self::ContainsParallel => {
                "a saved pipeline with a Parallel node runs only as the started pipeline"
            }
            Self::CodeBelowRoot => {
                "a Code worker or branch runs only in a Map or Parallel of the started pipeline, not inside a saved child pipeline yet"
            }
            Self::AgentToolPipeline(ToolPipelineCause::Code) => {
                "the Agent's saved pipeline tool holds a Code node, which a Map item or Parallel branch cannot run yet"
            }
            Self::AgentToolPipeline(ToolPipelineCause::Http) => {
                "the Agent's saved pipeline tool holds an HTTP Request node, which a Map item or Parallel branch cannot run yet (arrives with 5d-3)"
            }
            Self::AgentToolPipeline(ToolPipelineCause::Db) => {
                "the Agent's saved pipeline tool holds a DB node, which a Map item or Parallel branch cannot run yet (arrives with 5e-4)"
            }
            Self::AgentToolPipeline(ToolPipelineCause::Agent) => {
                "the Agent's saved pipeline tool holds an Agent node, which a Map item or Parallel branch cannot run yet"
            }
            Self::AgentToolPipeline(ToolPipelineCause::NestedAgents) => {
                "the Agent reaches a saved pipeline through another Agent, which a Map item or Parallel branch cannot run yet"
            }
            Self::AgentToolPipeline(ToolPipelineCause::InSavedPipeline) => {
                "an Agent node of the saved pipeline calls a saved pipeline, which a Map item or Parallel branch cannot run yet"
            }
        })
    }
}

impl PipelineConfigurationError {
    /// This refusal, with the node or state variable it is about. A refusal
    /// that already names its place, or that has a text of its own, is kept.
    fn at(self, place: String) -> Self {
        match self {
            Self::Invalid(reason) => Self::InvalidAt {
                place,
                reason: reason.to_owned(),
            },
            Self::MalformedYaml { .. } => Self::InvalidAt {
                place,
                reason: "a field is missing, unknown or has the wrong type".to_owned(),
            },
            other => other,
        }
    }

    /// The line that tells the pipeline's author what to correct (#4245):
    /// `None` for a refusal the author cannot correct in the definition or
    /// that has a registered sentence of its own. A YAML error gives its
    /// line only, because its text can quote a value.
    #[must_use]
    pub(crate) fn author_detail(&self) -> Option<String> {
        match self {
            Self::Invalid(reason) => Some(format!("{reason}.")),
            Self::InvalidAt { place, reason } => Some(format!("{place}: {reason}.")),
            Self::InvalidIdentifier(_) | Self::NodeSettings { .. } => Some(self.to_string()),
            Self::MalformedYaml { source } => Some(source.location().map_or_else(
                || "the pipeline YAML is malformed.".to_owned(),
                |at| format!("the pipeline YAML is malformed at line {}.", at.line()),
            )),
            Self::ResourceExhausted
            | Self::LimitExceeded(_)
            | Self::Unsupported(_)
            | Self::Graph(_)
            | Self::FanoutChildUnsupported { .. } => None,
        }
    }

    #[must_use]
    pub(crate) fn code(&self) -> &'static str {
        match self {
            Self::ResourceExhausted => "graph.pipeline.configuration_resource_exhausted",
            Self::LimitExceeded(PipelineLimit::YamlBytes) => "graph.pipeline.yaml_bytes_exceeded",
            Self::LimitExceeded(PipelineLimit::NodeCount) => "graph.pipeline.node_count_exceeded",
            Self::LimitExceeded(PipelineLimit::YamlExpansion) => {
                "graph.pipeline.yaml_expansion_exceeded"
            }
            Self::LimitExceeded(PipelineLimit::Node(_)) => "graph.pipeline.node_limit_exceeded",
            Self::InvalidIdentifier(_) => "graph.pipeline.invalid_identifier",
            Self::MalformedYaml { .. } => "graph.pipeline.malformed_yaml",
            Self::Invalid(_) | Self::InvalidAt { .. } => "graph.pipeline.invalid_configuration",
            Self::Unsupported(message) if is_code_sandbox_unavailable(message) => {
                CODE_SANDBOX_UNAVAILABLE_CODE
            }
            Self::Unsupported(_) => "graph.pipeline.unsupported_capability",
            Self::Graph(_) => "graph.pipeline.compile_failed",
            Self::FanoutChildUnsupported { refusal, .. } => refusal.code(),
            Self::NodeSettings { .. } => {
                elitea_faults::codes::PIPELINE_NODE_SETTINGS_INVALID.as_str()
            }
        }
    }

    /// The limit or field this refusal names, for data-free diagnostics.
    #[must_use]
    pub(crate) fn cause_detail(&self) -> Option<&'static str> {
        match self {
            Self::LimitExceeded(limit) => Some(limit.as_str()),
            Self::InvalidIdentifier(field) => Some(field.as_str()),
            // The cause code alone routes it (#3780); the detail names the node kind.
            Self::Unsupported(message) if is_code_sandbox_unavailable(message) => Some("code"),
            Self::ResourceExhausted
            | Self::MalformedYaml { .. }
            | Self::Invalid(_)
            | Self::InvalidAt { .. }
            | Self::Unsupported(_)
            | Self::Graph(_) => None,
            Self::FanoutChildUnsupported { refusal, .. } => Some(match refusal {
                FanoutChildRefusal::Kind => "fanout_child_kind",
                FanoutChildRefusal::Router => "fanout_child_router",
                FanoutChildRefusal::Http => "fanout_child_http",
                FanoutChildRefusal::Db => "fanout_child_db",
                FanoutChildRefusal::ContainsParallel => "parallel_in_child_pipeline",
                FanoutChildRefusal::CodeBelowRoot => "fanout_code_below_root",
                FanoutChildRefusal::AgentToolPipeline(ToolPipelineCause::Code) => {
                    "fanout_agent_tool_pipeline_code"
                }
                FanoutChildRefusal::AgentToolPipeline(ToolPipelineCause::Http) => {
                    "fanout_agent_tool_pipeline_http"
                }
                FanoutChildRefusal::AgentToolPipeline(ToolPipelineCause::Db) => {
                    "fanout_agent_tool_pipeline_db"
                }
                FanoutChildRefusal::AgentToolPipeline(ToolPipelineCause::Agent) => {
                    "fanout_agent_tool_pipeline_agent"
                }
                FanoutChildRefusal::AgentToolPipeline(ToolPipelineCause::NestedAgents) => {
                    "fanout_agent_tool_pipeline_nested_agents"
                }
                FanoutChildRefusal::AgentToolPipeline(ToolPipelineCause::InSavedPipeline) => {
                    "fanout_agent_tool_pipeline_in_saved_pipeline"
                }
            }),
            Self::NodeSettings { refusal, .. } => Some(refusal.key()),
        }
    }
}

#[cfg(test)]
mod result_trace_binding_tests {
    use super::{PipelineGraphBuilder, PipelineGraphTarget, ResultTraceOutputs, StateGraph};
    use adk_rust::graph::StateSchema;
    use std::collections::BTreeMap;

    #[test]
    fn an_unclaimed_result_trace_entry_refuses_the_graph() {
        let builder = PipelineGraphBuilder {
            target: PipelineGraphTarget::Subgraph {
                graph: StateGraph::new(StateSchema::new()),
                terminal: super::SUBGRAPH_RESULT_NODE,
            },
            result_trace: BTreeMap::from([(
                "renamed".to_owned(),
                ResultTraceOutputs::new(vec!["answer".to_owned()], false),
            )]),
            reducers: None,
        };
        let Err(error) = builder.into_subgraph() else {
            panic!("an unclaimed trace entry must refuse the graph");
        };
        assert_eq!(error.code(), "graph.pipeline.invalid_configuration");
    }
}

#[cfg(test)]
mod branch_journal_tests {
    use std::sync::{Arc, Mutex};

    use adk_rust::graph::{Checkpointer, GraphError};
    use async_trait::async_trait;

    use super::PipelineNodeRuntimes;
    use crate::agents::graph::application::{
        ApplicationExecutionError, PipelineApplicationResolver, PipelineApplicationSelection,
        ResolvedApplicationParticipant,
    };
    use crate::agents::graph::node_recovery::NodeRecoveryPolicy;
    use crate::agents::graph::node_recovery_runtime::{
        NodeAttemptActivation, NodeAttemptJournal, NodeRecoveryFactory,
    };

    struct Journals;
    #[async_trait]
    impl NodeRecoveryFactory for Journals {
        async fn open(
            &self,
            _: &NodeAttemptActivation,
            _: &NodeRecoveryPolicy,
        ) -> Result<NodeAttemptJournal, GraphError> {
            Err(GraphError::Other("not opened in this test".to_owned()))
        }
    }

    /// A nested level's resolver: it records the journals it was rebound to
    /// and hands out a rebound copy.
    struct Nested {
        rebound_to: Arc<Mutex<Option<Arc<dyn NodeRecoveryFactory>>>>,
    }
    impl PipelineApplicationResolver for Nested {
        fn resolve(
            &self,
            _: &PipelineApplicationSelection,
            _: Arc<dyn Checkpointer>,
        ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
            Err(ApplicationExecutionError::Unavailable)
        }
        fn for_branch_journals(
            &self,
            journals: Arc<dyn NodeRecoveryFactory>,
        ) -> Option<Arc<dyn PipelineApplicationResolver>> {
            *self.rebound_to.lock().expect("record") = Some(journals);
            Some(Arc::new(Self {
                rebound_to: Arc::clone(&self.rebound_to),
            }))
        }
    }

    /// FU-264: a member's branch journals reach this level's direct nodes AND
    /// every saved pipeline beneath it (the level's own Agent nodes).
    #[test]
    fn branch_journals_reach_the_nested_saved_pipelines() {
        let recorded = Arc::new(Mutex::new(None));
        let root: Arc<dyn NodeRecoveryFactory> = Arc::new(Journals);
        let branch: Arc<dyn NodeRecoveryFactory> = Arc::new(Journals);
        let nested: Arc<dyn PipelineApplicationResolver> = Arc::new(Nested {
            rebound_to: Arc::clone(&recorded),
        });
        let runtimes = PipelineNodeRuntimes::new(None, None, Some(Arc::clone(&nested)))
            .with_direct_tool_recovery(Arc::clone(&root));
        // A3: the run's own binding (outside any member) never rebinds the
        // nested levels; they keep the root's journals they were bound with.
        assert!(Arc::ptr_eq(
            runtimes.application.as_ref().expect("resolver"),
            &nested
        ));
        assert!(recorded.lock().expect("read").is_none());

        let member = runtimes.with_branch_journals(&branch);
        assert!(Arc::ptr_eq(
            member.direct_tool_recovery.as_ref().expect("journals"),
            &branch
        ));
        assert!(
            !Arc::ptr_eq(member.application.as_ref().expect("resolver"), &nested),
            "the nested resolver is the rebound one"
        );
        assert!(Arc::ptr_eq(
            recorded.lock().expect("read").as_ref().expect("rebound to"),
            &branch
        ));
    }
}

#[cfg(test)]
mod nested_saved_code_scope_tests {
    use elitea_object_ids::{ApplicationId, ApplicationVersionId};
    use std::collections::BTreeSet;
    use std::sync::{Arc, Mutex};

    use adk_rust::graph::{Checkpointer, GraphError, MemoryCheckpointer};
    use async_trait::async_trait;

    use super::{PipelineConfigurationError, PipelineDefinition, PipelineNodeRuntimes};
    use crate::agents::graph::application::{
        ApplicationExecutionError, PipelineApplicationResolver, PipelineApplicationSelection,
        ResolvedApplicationParticipant,
    };
    use crate::agents::graph::code_runtime::{CodeInvocation, CodeSandboxRuntime};
    use crate::agents::graph::http_action::HttpActionError;
    use crate::agents::graph::node_recovery::NodeRecoveryPolicy;
    use crate::agents::graph::node_recovery_runtime::{
        NodeAttemptActivation, NodeAttemptJournal, NodeRecoveryFactory,
    };
    use crate::agents::pipeline::saved_child_http::{CodeVisitScope, SavedChildScopeRef};
    use crate::agents::pipeline::saved_child_scope_provider::{
        SavedChildHttpOwner, SavedChildPurpose, SavedChildScopeProvider, SavedChildScopeRegistrar,
    };
    use crate::agents::pipeline::saved_code_child::SavedCodeOwner;

    struct Journals;
    #[async_trait]
    impl NodeRecoveryFactory for Journals {
        async fn open(
            &self,
            _: &NodeAttemptActivation,
            _: &NodeRecoveryPolicy,
        ) -> Result<NodeAttemptJournal, GraphError> {
            Err(GraphError::Other("not opened in this test".to_owned()))
        }
    }

    struct Sandbox;
    #[async_trait]
    impl CodeSandboxRuntime for Sandbox {
        async fn execute(&self, _: CodeInvocation<'_>) -> Result<Vec<u8>, GraphError> {
            panic!("compile guard must not dispatch")
        }
    }

    struct StaticRegistrar(SavedChildScopeRef);
    #[async_trait]
    impl SavedChildScopeRegistrar for StaticRegistrar {
        async fn register_scope(&self, _: Vec<u8>) -> Result<SavedChildScopeRef, HttpActionError> {
            Ok(self.0.clone())
        }
    }

    struct RecordingChildResolver {
        rebound: Mutex<Option<Arc<dyn SavedChildScopeProvider>>>,
    }
    impl PipelineApplicationResolver for RecordingChildResolver {
        fn resolve(
            &self,
            _: &PipelineApplicationSelection,
            _: Arc<dyn Checkpointer>,
        ) -> Result<ResolvedApplicationParticipant, ApplicationExecutionError> {
            Err(ApplicationExecutionError::Unavailable)
        }
        fn for_saved_child_scope_provider(
            &self,
            provider: Arc<dyn SavedChildScopeProvider>,
        ) -> Option<Arc<dyn PipelineApplicationResolver>> {
            *self.rebound.lock().unwrap() = Some(provider);
            Some(Arc::new(Self {
                rebound: Mutex::new(None),
            }))
        }
    }

    #[test]
    fn w9_bind_code_node_fails_closed_when_scoped_recovery_has_no_scope_provider() {
        let yaml = "entry_point: run\nstate:\n  x: {type: str, value: ''}\nnodes:\n  - id: run\n    type: code\n    language: python\n    code: 'return 1'\n    input: [x]\n    output: [x]\n    transition: END\n";
        let def = PipelineDefinition::from_yaml(yaml).unwrap();
        let journals: Arc<dyn NodeRecoveryFactory> = Arc::new(Journals);
        let owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(11),
            ApplicationVersionId::from_test_number(12),
            &[0x11; 32],
            BTreeSet::from(["run".into()]),
        )
        .with_action_kinds(false, false)
        .with_code_capabilities(true, false, false, false);

        for scoped_runtimes in [
            PipelineNodeRuntimes::default()
                .with_code(Arc::new(Sandbox))
                .with_node_recovery_authority(journals.clone())
                .with_application_scope_path("p1".to_owned()),
            PipelineNodeRuntimes::default()
                .with_code(Arc::new(Sandbox))
                .with_direct_tool_recovery(journals)
                .with_saved_http_owner(owner.clone()),
        ] {
            let err = def
                .compile_subgraph_with_runtime(
                    Arc::new(MemoryCheckpointer::default()),
                    &scoped_runtimes,
                )
                .err()
                .expect("missing scope provider must fail closed at compile time");
            assert!(
                matches!(
                    err,
                    PipelineConfigurationError::Unsupported(
                        "Scoped Code runtime authority is unavailable"
                    )
                ),
                "{err}"
            );
        }

        // C1: when both recovery fields are None, compilation still succeeds.
        let c1_runtimes = PipelineNodeRuntimes::default()
            .with_code(Arc::new(Sandbox))
            .with_application_scope_path("p1".to_owned())
            .with_saved_http_owner(owner);
        assert!(
            def.compile_subgraph_with_runtime(
                Arc::new(MemoryCheckpointer::default()),
                &c1_runtimes,
            )
            .is_ok()
        );
    }

    #[tokio::test]
    async fn w4_for_saved_code_use_propagates_registered_provider_only_to_nested_children() {
        let child_resolver = Arc::new(RecordingChildResolver {
            rebound: Mutex::new(None),
        });
        let scope_ref = SavedChildScopeRef {
            scope_id: "aa".repeat(32),
            revision: 1,
            digest_sha256: "bb".repeat(32),
        };
        let mut owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(23),
            ApplicationVersionId::from_test_number(29),
            &[0x11; 32],
            BTreeSet::from(["p1_code".to_owned()]),
        )
        .with_action_kinds(false, false)
        .with_code_capabilities(true, false, false, false);
        owner.push_member_spec(
            crate::agents::pipeline::saved_child_scope_provider::SavedChildMemberSpec {
                member_path: "p2_agent".to_owned(),
                frozen_definition_sha256: "22".repeat(32),
                allowed_node_ids: BTreeSet::from(["p2_code".to_owned()]),
            },
        );

        let runtimes = PipelineNodeRuntimes::new(
            None,
            None,
            Some(Arc::clone(&child_resolver) as Arc<dyn PipelineApplicationResolver>),
        )
        .with_saved_child_registrar(Arc::new(StaticRegistrar(scope_ref.clone())))
        .with_saved_http_owner(owner)
        .with_saved_code_owner(SavedCodeOwner::new(
            ApplicationId::from_test_number(23),
            ApplicationVersionId::from_test_number(29),
            &[0x11; 32],
            BTreeSet::from(["p1_code".to_owned()]),
        ))
        .for_saved_code_use("p1_agent");

        // p1 itself holds CompositeSavedChildScopeProvider: p1_code routes to SavedChild!
        let p1_provider = runtimes.saved_child_scope_provider().expect("p1 provider");
        let p1_visit = p1_provider
            .for_visit(
                "e1:root/p1_agent",
                "p1_code",
                SavedChildPurpose::CodeRecovery,
            )
            .await
            .expect("p1 own CodeRecovery visit");
        assert!(matches!(p1_visit, CodeVisitScope::SavedChild(_)));

        // Nested child application receives ONLY RegisteredSavedChildScopeProvider (NOT Composite)!
        let propagated = child_resolver
            .rebound
            .lock()
            .unwrap()
            .clone()
            .expect("registered_provider propagated to nested child");
        let p2_visit = propagated
            .for_visit(
                "e1:root/p1_agent/p2_agent",
                "p2_code",
                SavedChildPurpose::CodeRecovery,
            )
            .await
            .expect("p2 CodeRecovery must resolve via RegisteredSavedChildScopeProvider");
        assert_eq!(p2_visit.registered_scope_ref(), Some(&scope_ref));
    }
}
