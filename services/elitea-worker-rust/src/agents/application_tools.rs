//! Claim-bound nested Elitea applications exposed through ADK `AgentTool`.
//!
//! Main admits exact application/version identities. During the one authorized
//! assembly phase this module resolves each identity once, revalidates the
//! bounded nesting graph, compiles a fresh direct `LlmAgent`, and presents it to
//! the parent model as a source-compatible `task` tool. Stored pipelines remain
//! owned by the graph compiler and fail closed here.

#![allow(dead_code)] // Production registration remains capability-gated.

use elitea_object_ids::{ApplicationId, ApplicationVersionId, ProjectId};
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicU8, Ordering};

use adk_rust::agent::LlmAgentBuilder;
use adk_rust::futures::{StreamExt as _, stream};
use adk_rust::tool::BasicToolset;
use adk_rust::{
    AdkError, Agent, Artifacts, CallbackContext, Content, ErrorCategory, ErrorComponent, Event,
    EventStream, FinishReason, GenerateContentConfig, InvocationContext, Llm, LlmRequest,
    LlmResponse, LlmResponseStream, Memory, Part, ReadonlyContext, RunConfig, SchemaAdapter,
    SecretRequest, Session, State, StreamingMode, Tool, ToolConcurrencyConfig, ToolContext,
    ToolExecutionStrategy, Toolset,
};
use async_trait::async_trait;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};
use tokio::sync::{Mutex, mpsc};
use tracing::Instrument as _;

use super::application_pipeline::{
    ApplicationPipelineTool, MAX_PIPELINE_TOOL_PENDING_BYTES, PipelineApplicationBoundary,
    PipelineToolParentBinding, PipelineToolResume, pipeline_application_boundary,
    pipeline_application_pending_event, pipeline_boundary_original_call, pipeline_child_references,
    pipeline_pause_identity, pipeline_tool_description, rebind_pipeline_tool_boundary,
    retained_pipeline_application_events, validate_retained_pipeline_application_pause,
};
use super::assembly::{OrdinaryModelProvider, OrdinaryNoToolProfile, ReasoningEffort};
use super::context_management::ContextManagementPlan;
use super::direct_hitl::{ResolvedDirectHitlDecision, sensitive_call_identity};
use super::events::{
    APPLICATION_BRANCH_ROOT, ApplicationToolGuardCatalogs, ApplicationToolPresentationCatalog,
    DESCENDANT_CHECKPOINT_THREAD_KEY, DESCENDANT_CONTAINER_INVOCATION_KEY,
    DESCENDANT_PARENT_CALL_KEY,
};
use super::graph::pipeline_node_event_channel;
use super::internal_tools::{ASK_USER_TOOL_NAME, ASK_USER_TOOLSET_NAME, InternalToolCatalog};
use super::model_scope::{ModelScopeSessions, ScopedModelCheckpoint};
use super::pipeline::{NestedPipelineCapabilities, materialize_saved_pipeline_tool};
#[cfg(test)]
mod boundary_tests;
mod materialization;
#[cfg(test)]
mod materialization_tests;
#[cfg(test)]
mod root_park_crash_tests;
#[cfg(test)]
mod session_lock_tests;
mod static_resume;
use super::application_pipeline::{PipelineStaticToolResume, static_pipeline_tool_pause};
use super::graph::static_tool_pause::StaticToolDecision;
use super::pipeline::scoped_applications::PipelineApplicationScopeRoute;
use super::runtime::{NativeAgentAssemblyError, NativeAgentAssemblyErrorCode};
use super::sensitive_tools::{SensitiveToolCatalog, sensitive_tools_for_kind};
use super::session::{
    BoundOrdinaryAgentModel, clarifying_question_agent, delegated_authorization_agent,
};
use crate::protocol::control::ClaimBoundRuntimeContextAuthority;
use crate::toolkits::{
    AdmittedToolSnapshot, ArtifactToolAuthority, DelegatedAuthorizationCatalog, FrozenToolKind,
    FrozenToolSnapshot, FrozenToolSnapshotErrorCode, IndexToolAuthority, IndexToolSupport,
    IndexToolsWithheld, LeftOutToolkit, McpConnector, McpMaterializationErrorCode,
    ToolAdmissionPolicy, ToolBindingError, ToolsetMaterializationErrorCode, bind_toolsets,
};
use crate::transport::model_facade::{
    BoundModelFacade, ModelAdapterKind, ModelFacade, ModelFacadeError, ModelInvocation,
    ModelReasoningEffort,
};
use crate::transport::platform_client::PlatformClient;
use crate::transport::runtime_context::ClaimScopedEliteaContext;
use crate::transport::runtime_context::RuntimeContextError;
use crate::transport::runtime_context::SavedAgentFingerprint;
use elitea_agent_runtime::delegation::{
    Delegation, DelegationEvidence, DelegationNotice, DelegationRefusal, DelegationScope, GrantSet,
    NoticeContext, RefusedDelegation,
};
use elitea_agent_runtime::tool_deferral::DeferralSettings;
use elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl;
#[cfg(test)]
pub(in crate::agents) use materialization::MAX_MATERIALIZATION_VERSION_BYTES;
pub(super) use materialization::{ApplicationContinuation, ApplicationMaterializationPath};
pub(crate) use materialization::{
    bound, composition_bound, composition_size, is_composition_bound, is_composition_size,
};
pub(crate) use static_resume::{
    install_static_application_member_resume, install_static_application_resume,
    prepare_static_application_resume,
};

pub(in crate::agents) const MAX_APPLICATION_HOPS: usize = 32;
pub(in crate::agents) const MAX_EDGE_TRAVERSALS: usize = 64;
/// The one child `agent_type` this worker compiles as a nested `LlmAgent`.
const SUPPORTED_APPLICATION_AGENT_TYPE: &str = "agent";
/// The child `agent_type` compiled as a checkpointed graph tool (#973).
pub(crate) const PIPELINE_APPLICATION_AGENT_TYPE: &str = "pipeline";
/// Upper bound on the children one notice names, so a version with a hundred
/// unsupported references cannot write a hundred lines into the transcript.
const MAX_SKIPPED_APPLICATION_CHILDREN: usize = 8;
const MAX_AGENT_TIERS: usize = 6;
pub(super) const MAX_APPLICATION_TASK_BYTES: usize = 240 * 1_024;
const MAX_AGENT_DESCRIPTION_BYTES: usize = 4 * 1_024;
const MAX_DESCRIPTION_CAPABILITIES: usize = 16;
const APPLICATION_EVENT_CHANNEL_CAPACITY: usize = 64;
const MAX_PARALLEL_APPLICATION_CALLS: usize = 8;
const MAX_PIPELINE_APPLICATION_SCOPE_DECISIONS: usize = 16;
const ADK_LLM_REQUEST_METADATA_KEY: &str = "gcp.vertex.agent.llm_request";
const ADK_LLM_RESPONSE_METADATA_KEY: &str = "gcp.vertex.agent.llm_response";
const NESTED_INTERRUPT_RESULT_KEY: &str = "__elitea_nested_interrupt_v1";
/// FU-246: the ledger cards of a fixed Parallel member's own pause, beside its
/// interrupt ids (one card per id, `events::fanout_member_card`).
pub(crate) const FANOUT_MEMBER_CARDS_KEY: &str = "__elitea_fanout_member_cards_v1";
/// Track D2b: root-level persisted park receipt for an Ordinary/Orchestrator
/// turn whose nested pipeline paused on `FANOUT_PARKED_SCHEMA` cards.
pub(crate) const ROOT_FANOUT_PARK_METADATA_KEY: &str = "elitea.agent.fanout_parked.v1";

/// Root-only durable `/pt1:` / `/orch-v1:` admission and shared fan-out
/// compiler binding for Ordinary/Orchestrator runs.
#[derive(Clone)]
pub(crate) struct RootToolPipelineBinding {
    pub(crate) admission: Arc<dyn super::graph::tool_pipeline_threads::ToolPipelineAdmission>,
    pub(crate) parallel_binding: Option<Arc<super::graph::compiler::ParallelCompilerBinding>>,
}
const APPLICATION_REPLAY_BATCH_KEY: &str = "elitea.application.replay_batch.v1";
/// FU-291 C2: the original model event of a durable pipeline batch replayed
/// after a crash, so its calls keep their lineage and nested threads.
pub(super) const DURABLE_REPLAY_BATCH_KEY: &str = "elitea.application.durable_replay_batch.v1";

/// A durable pipeline batch's original model event id (C2): the one check the
/// record, the replay key and the lineage share (review 9).
pub(super) fn valid_batch_event_id(batch: &str) -> bool {
    !batch.is_empty() && batch.len() <= 512 && !batch.chars().any(char::is_control)
}
/// The execution whose ROOT continuation emitted a replay batch. A key of its
/// own beside the batch (whose schema is strict), so a Worker without it still
/// reads the batch; only that execution's replacement may continue behind it
/// (`live_nested_events`).
const APPLICATION_REPLAY_OWNER_KEY: &str = "elitea.application.replay_owner.v1";
const APPLICATION_RETAINED_PAUSE_KEY: &str = "elitea.application.retained_pause.v1";
const MAX_RETAINED_PAUSE_BYTES: usize = 512 * 1_024;
const APPLICATION_RETAINED_PIPELINE_KEY: &str = "elitea.application.retained_pipeline.v1";
const MAX_RETAINED_PIPELINE_EVENTS: usize = 512;

#[derive(Clone, Deserialize, Serialize, Eq, PartialEq)]
#[serde(deny_unknown_fields)]
struct ApplicationReplayBatch {
    event_id: String,
    interrupt_ids: BTreeSet<String>,
    call_ordinals: BTreeMap<String, usize>,
    /// C0 (#4112): a mixed parent's held calls the replay re-emits after its
    /// children, by their ordinal in the original turn. Absent when none, so an
    /// agents-only batch is unchanged.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    held_ordinals: BTreeMap<String, usize>,
}

impl ApplicationReplayBatch {
    /// The same batch, re-emitting `held` after the children.
    fn with_held(mut self, held: &[super::turn_hold::HeldCall]) -> Self {
        self.held_ordinals = held
            .iter()
            .map(|call| (call.call_id.clone(), call.ordinal))
            .collect();
        self
    }
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub(super) struct RetainedApplicationPause {
    interrupt_id: String,
    parent_call_id: String,
    events: Vec<Event>,
}
/// Minimal original projection data for an untouched saved graph family.
/// The original parent model event is proof data only; it is never reprojected.
#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub(super) struct RetainedPipelinePause {
    schema: String,
    batch_event_id: String,
    ordinal: usize,
    parent_call_id: String,
    tool_name: String,
    arguments_digest: String,
    checkpoint_thread_id: String,
    #[serde(deserialize_with = "deserialize_unique_interrupt_ids")]
    interrupt_ids: BTreeSet<String>,
    original_call: Event,
    events: Vec<Event>,
}

fn deserialize_unique_interrupt_ids<'de, D>(deserializer: D) -> Result<BTreeSet<String>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    let values = Vec::<String>::deserialize(deserializer)?;
    if values.is_empty() || values.len() > MAX_PIPELINE_APPLICATION_SCOPE_DECISIONS {
        return Err(serde::de::Error::custom(
            "invalid retained pipeline interrupt count",
        ));
    }
    let count = values.len();
    let unique: BTreeSet<_> = values.into_iter().collect();
    if unique.len() != count {
        return Err(serde::de::Error::custom(
            "duplicate retained pipeline interrupts",
        ));
    }
    Ok(unique)
}

fn application_arguments_digest(arguments: &Value) -> Result<String, NativeAgentAssemblyError> {
    let encoded = serde_json::to_string(arguments).map_err(|_| invalid_configuration())?;
    Ok(super::instruction_authority::content_digest(&encoded))
}

impl RetainedPipelinePause {
    fn validate_basic(&self) -> Result<(), NativeAgentAssemblyError> {
        if self.schema != APPLICATION_RETAINED_PIPELINE_KEY
            || self.ordinal == 0
            || self.ordinal > MAX_PARALLEL_APPLICATION_CALLS
            || self.interrupt_ids.is_empty()
            || self.interrupt_ids.len() > MAX_PIPELINE_APPLICATION_SCOPE_DECISIONS
            || self.events.is_empty()
            // The original call is one additional proof event within the total bound.
            || self.events.len() >= MAX_RETAINED_PIPELINE_EVENTS
            || [
                &self.batch_event_id,
                &self.parent_call_id,
                &self.tool_name,
                &self.checkpoint_thread_id,
            ]
            .into_iter()
            .any(|value| !valid_retained_pipeline_identity(value))
            || self
                .interrupt_ids
                .iter()
                .any(|value| !valid_retained_pipeline_identity(value))
            || self.original_call.id != self.batch_event_id
            || original_application_batch_id(&self.original_call)? != self.batch_event_id
            || serde_json::to_vec(self)
                .map_err(|_| invalid_configuration())?
                .len()
                > MAX_PIPELINE_TOOL_PENDING_BYTES
        {
            return Err(invalid_configuration());
        }
        let calls = self.original_call.tool_calls();
        let mut matching = calls
            .iter()
            .enumerate()
            .filter(|(_, call)| call.call_id == Some(self.parent_call_id.as_str()));
        let (index, call) = matching.next().ok_or_else(invalid_configuration)?;
        if matching.next().is_some()
            || index + 1 != self.ordinal
            || call.name != self.tool_name
            || application_arguments_digest(call.args)? != self.arguments_digest
        {
            return Err(invalid_configuration());
        }
        let mut ids = HashSet::new();
        for event in &self.events {
            if event.id == self.original_call.id
                || !ids.insert(&event.id)
                || !event.tool_results().is_empty()
                || event.actions.tool_confirmation_decision.is_some()
                || event
                    .provider_metadata
                    .contains_key(APPLICATION_RETAINED_PAUSE_KEY)
                || event
                    .provider_metadata
                    .contains_key(APPLICATION_RETAINED_PIPELINE_KEY)
            {
                return Err(invalid_configuration());
            }
        }
        Ok(())
    }

    fn pending_event(&self) -> Result<&Event, NativeAgentAssemblyError> {
        let mut pending = None;
        for event in &self.events {
            if pipeline_application_pending_event(event)? && pending.replace(event).is_some() {
                return Err(invalid_configuration());
            }
        }
        pending.ok_or_else(invalid_configuration)
    }

    fn validate(&self) -> Result<(), NativeAgentAssemblyError> {
        self.validate_basic()?;
        let pending = self.pending_event()?;
        if pending
            .provider_metadata
            .get(DESCENDANT_CHECKPOINT_THREAD_KEY)
            != Some(&self.checkpoint_thread_id)
        {
            return Err(invalid_configuration());
        }
        validate_retained_pipeline_application_pause(
            &self.original_call,
            pending,
            &self.events,
            &self.interrupt_ids,
        )
    }
}

fn valid_retained_pipeline_identity(value: &str) -> bool {
    !value.is_empty() && value.len() <= 1024 && !value.chars().any(char::is_control)
}

/// In-process only (a pipeline Agent node's tool context, never stored): the
/// arguments a worker before the model-prompt boundary would have built for
/// this call, matched against a call that paused before the upgrade.
pub(crate) const PIPELINE_APPLICATION_LEGACY_ARGUMENTS_KEY: &str =
    "__elitea_pipeline_application_legacy_arguments_v1";
pub(crate) const PIPELINE_APPLICATION_NODE_METADATA_KEY: &str =
    "elitea.pipeline.application_node.v1";

type ApplicationIdentity = (ApplicationId, ApplicationVersionId);
type ApplicationFuture<'a> = Pin<
    Box<dyn Future<Output = Result<AssembledApplication, NativeAgentAssemblyError>> + Send + 'a>,
>;

pub(super) type ApplicationEventSender = mpsc::Sender<ApplicationEventSignal>;

tokio::task_local! {
    /// One fan-out member's own application event channel (T-2A3), set around
    /// that member's child run. A saved Agent's nested saved applications were
    /// built once with the node's channel; inside a member they send to the
    /// member's channel instead, so each item's events stay with that item.
    static MEMBER_EVENT_SENDER: ApplicationEventSender;
}

/// The channel an application send goes to: the running member's own, else
/// the sender the tool was built with.
pub(super) fn routed_sender(
    own: Option<&ApplicationEventSender>,
) -> Option<ApplicationEventSender> {
    MEMBER_EVENT_SENDER
        .try_with(Clone::clone)
        .ok()
        .or_else(|| own.cloned())
}

/// Run `work` as one fan-out member, its application sends routed to `sender`.
pub(super) async fn with_member_events<F: Future>(
    sender: ApplicationEventSender,
    work: F,
) -> F::Output {
    MEMBER_EVENT_SENDER.scope(sender, work).await
}

/// The running member's channel, carried onto a task that continues its work.
pub(super) fn current_member_events() -> Option<ApplicationEventSender> {
    MEMBER_EVENT_SENDER.try_with(Clone::clone).ok()
}

/// FU-291: one fan-out member's authority over the nested threads of the
/// saved pipelines its Agent calls as tools. The pipeline tool is one object
/// shared by every member and its tool context names none, so the member's
/// fenced family and its Agent's own thread (the activation receipt's) travel
/// beside its child run, like its event channel.
#[derive(Clone)]
pub(crate) struct MemberToolPipelines {
    /// The member family's admission; `None` in a member whose family lends
    /// none, whose pipeline calls are refused (never run in memory).
    pub(crate) admission:
        Option<Arc<dyn crate::agents::graph::tool_pipeline_threads::ToolPipelineAdmission>>,
    /// The member Agent node's thread: `A` of every nested thread it admits.
    pub(crate) agent_thread: String,
    /// 5d-3: enclosing member's saved-child scope provider (parent for durable
    /// `agent_native` pipeline tools containing HTTP/DB nodes).
    pub(crate) parent_scope: Option<
        Arc<dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider>,
    >,
    /// Wave C: enclosing run's fan-out compiler binding so durable `/pt1:`
    /// tool pipelines share the run's `DecisionHub`, `RunFanoutBudget`,
    /// cancellation latch, deadline, and depth accounting.
    pub(crate) parallel_binding:
        Option<Arc<crate::agents::graph::compiler::ParallelCompilerBinding>>,
}

tokio::task_local! {
    static MEMBER_TOOL_PIPELINES: MemberToolPipelines;
}

/// Run `work` as one fan-out member whose Agent's pipeline tools are durable.
pub(crate) async fn with_member_tool_pipelines<F: Future>(
    member: MemberToolPipelines,
    work: F,
) -> F::Output {
    MEMBER_TOOL_PIPELINES.scope(member, work).await
}

/// The running member's nested pipeline authority, if any.
pub(crate) fn current_member_tool_pipelines() -> Option<MemberToolPipelines> {
    MEMBER_TOOL_PIPELINES.try_with(Clone::clone).ok()
}

/// Active `orchestrator_launch` parent scope carried around a launched Saved
/// Agent execution so nested Saved Pipeline tool calls chain `parent_scope`
/// instead of dropping it to `None`.
#[derive(Clone)]
pub(crate) struct OrchestratorLaunchScope {
    pub(crate) parent_scope: Option<
        Arc<dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider>,
    >,
    pub(crate) agent_thread: String,
    pub(crate) enclosing_depth: usize,
    pub(crate) launch_branch_depth: usize,
}

tokio::task_local! {
    static ORCHESTRATOR_LAUNCH_SCOPE: Option<OrchestratorLaunchScope>;
}

/// Run `work` inside a launched Saved Agent whose nested pipeline tools chain
/// onto `scope`.
pub(crate) async fn with_orchestrator_launch_scope<F: Future>(
    scope: OrchestratorLaunchScope,
    work: F,
) -> F::Output {
    ORCHESTRATOR_LAUNCH_SCOPE.scope(Some(scope), work).await
}

/// Clear any inherited `orchestrator_launch` scope while descending into a
/// nested Saved Agent beneath a launched Saved Agent.
pub(super) async fn without_orchestrator_launch_scope<F: Future>(work: F) -> F::Output {
    ORCHESTRATOR_LAUNCH_SCOPE.scope(None, work).await
}

/// The active `orchestrator_launch` parent scope, if running inside a launched
/// Saved Agent.
pub(crate) fn current_orchestrator_launch_scope() -> Option<OrchestratorLaunchScope> {
    ORCHESTRATOR_LAUNCH_SCOPE
        .try_with(Clone::clone)
        .ok()
        .flatten()
}

tokio::task_local! {
    static IN_PIPELINE_SUBTREE: bool;
    static CHILD_TURN_STEERING: Option<Arc<dyn crate::state::TurnSteering>>;
}

pub(super) fn in_pipeline_subtree() -> bool {
    IN_PIPELINE_SUBTREE
        .try_with(|inside| *inside)
        .unwrap_or(false)
        || current_member_tool_pipelines().is_some()
}

pub(super) async fn with_pipeline_subtree<F: Future>(work: F) -> F::Output {
    IN_PIPELINE_SUBTREE.scope(true, work).await
}

fn current_child_turn_steering() -> Option<Arc<dyn crate::state::TurnSteering>> {
    if in_pipeline_subtree() {
        return None;
    }
    CHILD_TURN_STEERING.try_with(Clone::clone).ok().flatten()
}

pub(super) enum ApplicationEventSignal {
    ContainerEvent(Box<Event>),
    GraphDescendant {
        root_container_invocation_id: String,
        root_parent_call_id: String,
        root_checkpoint_thread_id: String,
        catalog: Arc<super::pipeline::composition::PipelineCheckpointCatalog>,
        lineage: Option<super::application_pipeline::PipelineToolCallLineage>,
        tool_threads: Option<Arc<super::graph::tool_pipeline_threads::ToolPipelineThreads>>,
        event: Box<Event>,
    },
    Event {
        container_invocation_id: String,
        parent_call_id: String,
        /// Set only for a saved PIPELINE child (#973): the thread its own graph
        /// pauses on, which the projector re-derives rather than trusts.
        checkpoint_thread_id: Option<String>,
        event: Box<Event>,
    },
    Fatal(ApplicationEventFailure),
}

#[derive(Clone, Copy)]
pub(super) enum ApplicationEventFailure {
    ChildExecution,
    Model(&'static str),
    OutputContinuation(super::model_checkpoint::output::ContinuationFailure),
}

#[derive(Clone)]
pub(crate) struct ApplicationEventReceiver {
    inner: Arc<Mutex<Option<mpsc::Receiver<ApplicationEventSignal>>>>,
}

impl ApplicationEventReceiver {
    pub(super) fn from_receiver(receiver: mpsc::Receiver<ApplicationEventSignal>) -> Self {
        Self {
            inner: Arc::new(Mutex::new(Some(receiver))),
        }
    }

    pub(super) async fn take(&self) -> adk_rust::Result<mpsc::Receiver<ApplicationEventSignal>> {
        self.inner
            .lock()
            .await
            .take()
            .ok_or_else(application_event_channel_error)
    }

    pub(super) async fn restore(
        &self,
        receiver: mpsc::Receiver<ApplicationEventSignal>,
    ) -> adk_rust::Result<()> {
        let mut slot = self.inner.lock().await;
        if slot.is_some() {
            return Err(application_event_channel_error());
        }
        *slot = Some(receiver);
        Ok(())
    }
}

#[derive(Clone, Default)]
pub(crate) struct ApplicationResumeCoordinator {
    inner: Arc<Mutex<ApplicationResumeState>>,
    /// The run-wide hold of a mixed parent's paused turn (C0 #4112).
    hold: super::turn_hold::TurnHold,
}

#[derive(Default)]
struct ApplicationResumeState {
    root: Option<HashMap<String, ChildApplicationResume>>,
    /// Root calls that may not go on after their pause, with what the model
    /// reads instead of their result (ADR-0080).
    stopped: HashMap<String, Value>,
    call_lineage: HashMap<(String, String), super::application_pipeline::PipelineToolCallLineage>,
    by_parent_invocation: HashMap<String, HashMap<String, ChildApplicationResume>>,
}

pub(super) struct ChildApplicationResume {
    batch_event_id: String,
    tool_name: String,
    arguments: Value,
    ordinal: usize,
    history: Vec<Content>,
    action: ChildApplicationResumeAction,
    /// C0 (#4112): for a nested parent (`Nested`), the calls of its own that
    /// its paused turn held; re-emitted after its children.
    held: Vec<super::turn_hold::HeldCall>,
}

impl ChildApplicationResume {
    pub(super) async fn retained_result(
        &self,
        ctx: &dyn ToolContext,
        tool_name: &str,
        arguments: &Value,
        sender: Option<&ApplicationEventSender>,
    ) -> adk_rust::Result<Option<Value>> {
        if self.tool_name != tool_name || &self.arguments != arguments {
            return Err(tool_input_error());
        }
        let (metadata_key, encoded, interrupt_ids) = match &self.action {
            ChildApplicationResumeAction::Retained(pause) => {
                if pause.parent_call_id != ctx.function_call_id() {
                    return Err(application_event_channel_error());
                }
                let encoded =
                    serde_json::to_string(pause).map_err(|_| application_event_channel_error())?;
                if encoded.len() > MAX_RETAINED_PAUSE_BYTES {
                    return Err(application_event_channel_error());
                }
                (
                    APPLICATION_RETAINED_PAUSE_KEY,
                    encoded,
                    BTreeSet::from([pause.interrupt_id.clone()]),
                )
            }
            ChildApplicationResumeAction::RetainedPipeline(pause) => {
                pause
                    .validate()
                    .map_err(|_| application_event_channel_error())?;
                if pause.batch_event_id != self.batch_event_id
                    || pause.ordinal != self.ordinal
                    || pause.parent_call_id != ctx.function_call_id()
                    || pause.tool_name != tool_name
                    || pause.arguments_digest
                        != application_arguments_digest(arguments)
                            .map_err(|_| tool_input_error())?
                {
                    return Err(tool_input_error());
                }
                let encoded =
                    serde_json::to_string(pause).map_err(|_| application_event_channel_error())?;
                (
                    APPLICATION_RETAINED_PIPELINE_KEY,
                    encoded,
                    pause.interrupt_ids.clone(),
                )
            }
            _ => return Ok(None),
        };
        let mut event = Event::new(ctx.invocation_id());
        ctx.agent_name().clone_into(&mut event.author);
        ctx.branch().clone_into(&mut event.branch);
        event
            .provider_metadata
            .insert(metadata_key.to_owned(), encoded);
        sender
            .ok_or_else(application_event_channel_error)?
            .send(ApplicationEventSignal::ContainerEvent(Box::new(event)))
            .await
            .map_err(|_| application_event_channel_error())?;
        Ok(Some(nested_interrupt_result(&interrupt_ids)))
    }

    pub(super) fn is_fanout_wake(&self) -> bool {
        matches!(
            self.action,
            ChildApplicationResumeAction::PipelineFanoutWake { .. }
        )
    }

    /// Take the durable thread id carried by a [`ChildApplicationResumeAction::PipelineFanoutWake`],
    /// proving first that it names the same tool and arguments the replay re-emitted.
    pub(super) fn into_fanout_wake_thread(
        self,
        tool_name: &str,
        arguments: &Value,
    ) -> adk_rust::Result<String> {
        if self.tool_name != tool_name || &self.arguments != arguments {
            return Err(tool_input_error());
        }
        match self.action {
            ChildApplicationResumeAction::PipelineFanoutWake {
                thread_id,
                interrupt_ids,
            } if valid_fanout_wake_route_field(&thread_id)
                && !interrupt_ids.is_empty()
                && interrupt_ids.len() <= super::graph::fanout_budget::MAX_OPEN_INTERRUPTS
                && interrupt_ids
                    .iter()
                    .all(|id| valid_fanout_wake_route_field(id)) =>
            {
                Ok(thread_id)
            }
            _ => Err(tool_input_error()),
        }
    }

    pub(super) fn into_pipeline_with_static(
        self,
        tool_name: &str,
        arguments: &Value,
        definition: &super::graph::compiler::PipelineDefinition,
        runtimes: &super::graph::compiler::PipelineNodeRuntimes,
        thread: &str,
    ) -> adk_rust::Result<PreparedPipelineToolResume> {
        if self.tool_name != tool_name || &self.arguments != arguments {
            return Err(tool_input_error());
        }
        match self.action {
            ChildApplicationResumeAction::PipelineStatic(request) => {
                let checkpoint = request
                    .resolve(definition, runtimes, thread)
                    .map_err(|_| tool_input_error())?;
                Ok(PreparedPipelineToolResume {
                    checkpoint: Box::new(checkpoint),
                    scopes: Vec::new(),
                    static_scopes: Vec::new(),
                })
            }
            action => ChildApplicationResume { action, ..self }.into_pipeline(tool_name, arguments),
        }
    }

    /// Take the pipeline continuation this resume carries, proving first that
    /// it names the same tool and the same arguments the replay re-emitted.
    pub(super) fn into_pipeline(
        self,
        tool_name: &str,
        arguments: &Value,
    ) -> adk_rust::Result<PreparedPipelineToolResume> {
        if self.tool_name != tool_name || &self.arguments != arguments {
            return Err(tool_input_error());
        }
        match self.action {
            ChildApplicationResumeAction::Pipeline(checkpoint) => Ok(PreparedPipelineToolResume {
                checkpoint,
                scopes: Vec::new(),
                static_scopes: Vec::new(),
            }),
            ChildApplicationResumeAction::PipelineDescendants(resume) => {
                pipeline_resume_scope_ids(&resume).map_err(|_| tool_input_error())?;
                Ok(*resume)
            }
            _ => Err(tool_input_error()),
        }
    }
}

/// Resume the saved graph family before installing its exact ordinary child scopes.
/// The graph itself has no ordinary model history or model replay action.
pub(super) struct PreparedPipelineToolResume {
    pub(super) checkpoint: Box<PipelineToolResume>,
    pub(super) scopes: Vec<PipelineApplicationScopeDecisions>,
    pub(super) static_scopes: Vec<PipelineApplicationScopeStaticDecisions>,
}

pub(super) struct PipelineApplicationScopeStaticDecisions {
    pub(super) route: PipelineApplicationScopeRoute,
    pub(super) events: Vec<Event>,
    pub(super) decisions: Vec<StaticToolDecision>,
}

/// Selection is still subject to the rebuilt registry and exact ancestor checkpoints.
/// This bundle carries identities; it does not grant execution before that proof.
pub(super) struct PipelineApplicationScopeDecisions {
    pub(super) route: PipelineApplicationScopeRoute,
    pub(super) events: Vec<Event>,
    pub(super) decisions: Vec<ResolvedDirectHitlDecision>,
}

pub(super) enum ChildApplicationResumeAction {
    Retained(Box<RetainedApplicationPause>),
    RetainedPipeline(Box<RetainedPipelinePause>),
    Direct(Box<ResolvedDirectHitlDecision>),
    Nested(HashMap<String, ChildApplicationResume>),
    /// #973: a saved PIPELINE child re-enters its own graph at the node that
    /// paused, from the checkpoint its pause persisted on the parent's event.
    Pipeline(Box<PipelineToolResume>),
    PipelineStatic(Box<PipelineStaticToolResume>),
    /// An ordinary child pause inside a saved graph crosses a checkpoint boundary.
    PipelineDescendants(Box<PreparedPipelineToolResume>),
    /// Option C: wake a durable `/pt1:` tool pipeline parked on an inner
    /// `FANOUT_PARKED_SCHEMA` occurrence without persisting pending blobs.
    PipelineFanoutWake {
        thread_id: String,
        interrupt_ids: BTreeSet<String>,
    },
}

impl ChildApplicationResumeAction {
    fn approves_sensitive_call(&self) -> bool {
        match self {
            Self::Direct(decision) => decision.approves_sensitive_call(),
            Self::Nested(children) => children
                .values()
                .any(|child| child.action.approves_sensitive_call()),
            // Graph re-entry and retained results continue no tool replay here;
            // their own nodes own their effects.
            Self::Retained(_)
            | Self::RetainedPipeline(_)
            | Self::Pipeline(_)
            | Self::PipelineStatic(_)
            | Self::PipelineDescendants(_)
            | Self::PipelineFanoutWake { .. } => false,
        }
    }
}

impl ApplicationResumeCoordinator {
    /// The hold every mixed parent of this runtime shares (C0 #4112).
    pub(crate) fn turn_hold(&self) -> &super::turn_hold::TurnHold {
        &self.hold
    }

    pub(super) async fn observe_call_lineage(
        &self,
        event: &Event,
    ) -> Result<(), NativeAgentAssemblyError> {
        let mut state = self.inner.lock().await;
        for (index, call) in event.tool_calls().iter().enumerate() {
            let id = call.call_id.ok_or_else(invalid_configuration)?;
            let value =
                super::application_pipeline::PipelineToolCallLineage::from_call(event, index)?;
            let key = (event.invocation_id.clone(), id.to_owned());
            if let Some(recorded) = state.call_lineage.get(&key) {
                if recorded != &value {
                    return Err(invalid_configuration());
                }
            } else {
                if state.call_lineage.len() >= MAX_CALL_LINEAGE {
                    return Err(resource_exhausted());
                }
                state.call_lineage.insert(key, value);
            }
        }
        Ok(())
    }
    pub(super) async fn pipeline_call_lineage(
        &self,
        invocation: &str,
        call: &str,
        name: &str,
        args: &Value,
    ) -> Result<super::application_pipeline::PipelineToolCallLineage, NativeAgentAssemblyError>
    {
        let value = self
            .inner
            .lock()
            .await
            .call_lineage
            .get(&(invocation.to_owned(), call.to_owned()))
            .cloned()
            .ok_or_else(invalid_configuration)?;
        if !value.matches(name, args)? {
            return Err(invalid_configuration());
        }
        Ok(value)
    }

    async fn install_root(
        &self,
        calls: HashMap<String, ChildApplicationResume>,
    ) -> Result<(), NativeAgentAssemblyError> {
        let mut stored = self.inner.lock().await;
        if stored.root.is_some() || calls.is_empty() {
            return Err(invalid_configuration());
        }
        stored.root = Some(calls);
        Ok(())
    }

    /// A fan-out member's resume (T-2A3). The items of one saved Agent node
    /// (Map items, or Parallel branches of the same Agent) share the node's
    /// coordinator, and each wakes with its own call's decision, so member
    /// resumes accumulate. A call never gets a second resume, and a root or
    /// continuation batch ([`Self::install_root`]) stays one batch.
    async fn install_member(
        &self,
        calls: HashMap<String, ChildApplicationResume>,
    ) -> Result<(), NativeAgentAssemblyError> {
        let mut stored = self.inner.lock().await;
        if calls.is_empty() {
            return Err(invalid_configuration());
        }
        let root = stored.root.get_or_insert_with(HashMap::new);
        if calls.keys().any(|call| root.contains_key(call)) {
            return Err(invalid_configuration());
        }
        root.extend(calls);
        Ok(())
    }

    async fn install_children(
        &self,
        parent_invocation_id: String,
        calls: HashMap<String, ChildApplicationResume>,
    ) -> adk_rust::Result<()> {
        let mut stored = self.inner.lock().await;
        if calls.is_empty()
            || stored
                .by_parent_invocation
                .insert(parent_invocation_id, calls)
                .is_some()
        {
            return Err(application_event_channel_error());
        }
        Ok(())
    }

    /// Probe the same exact route as `take` without consuming its installed resume.
    pub(super) async fn has_resume(&self, parent_invocation_id: &str, call_id: &str) -> bool {
        let stored = self.inner.lock().await;
        if let Some(calls) = stored.by_parent_invocation.get(parent_invocation_id) {
            return calls.contains_key(call_id);
        }
        stored
            .root
            .as_ref()
            .is_some_and(|calls| calls.contains_key(call_id))
    }

    /// Whether the pending resume of this call approves a sensitive-tool call at
    /// any depth: the one continuation that may dispatch an effect, and so the one
    /// a graph node marks durably before it runs the child.
    pub(crate) async fn approves_sensitive_call(
        &self,
        parent_invocation_id: &str,
        call_id: &str,
    ) -> bool {
        let stored = self.inner.lock().await;
        let calls = stored
            .by_parent_invocation
            .get(parent_invocation_id)
            .or(stored.root.as_ref());
        calls
            .and_then(|calls| calls.get(call_id))
            .is_some_and(|resume| resume.action.approves_sensitive_call())
    }

    /// Answers the root call `call_id` with `result` instead of resuming it.
    pub(super) async fn stop_call(&self, call_id: &str, result: Value) {
        let mut stored = self.inner.lock().await;
        stored.stopped.insert(call_id.to_owned(), result);
    }

    /// The answer of a stopped call. Its installed resume goes with it: a
    /// later call of the turn must not find a resume that nobody takes.
    pub(super) async fn take_stopped(
        &self,
        parent_invocation_id: &str,
        call_id: &str,
    ) -> Option<Value> {
        let mut stored = self.inner.lock().await;
        let result = stored.stopped.remove(call_id)?;
        if let Some(calls) = stored.by_parent_invocation.get_mut(parent_invocation_id) {
            calls.remove(call_id);
            if calls.is_empty() {
                stored.by_parent_invocation.remove(parent_invocation_id);
            }
        }
        if let Some(calls) = stored.root.as_mut() {
            calls.remove(call_id);
            if calls.is_empty() {
                stored.root = None;
            }
        }
        Some(result)
    }

    /// The arguments a pending resume of `call_id` was started with, without
    /// taking it.
    async fn resume_arguments(&self, parent_invocation_id: &str, call_id: &str) -> Option<Value> {
        let stored = self.inner.lock().await;
        stored
            .by_parent_invocation
            .get(parent_invocation_id)
            .or(stored.root.as_ref())
            .and_then(|calls| calls.get(call_id))
            .map(|resume| resume.arguments.clone())
    }

    pub(super) async fn take(
        &self,
        parent_invocation_id: &str,
        call_id: &str,
    ) -> adk_rust::Result<Option<ChildApplicationResume>> {
        let mut stored = self.inner.lock().await;
        if let Some(calls) = stored.by_parent_invocation.get_mut(parent_invocation_id) {
            let resume = calls
                .remove(call_id)
                .ok_or_else(application_event_channel_error)?;
            if calls.is_empty() {
                stored.by_parent_invocation.remove(parent_invocation_id);
            }
            return Ok(Some(resume));
        }
        let Some(calls) = stored.root.as_mut() else {
            return Ok(None);
        };
        let resume = calls
            .remove(call_id)
            .ok_or_else(application_event_channel_error)?;
        if calls.is_empty() {
            stored.root = None;
        }
        Ok(Some(resume))
    }
}

pub(crate) struct PreparedNestedApplicationResume {
    model: Arc<dyn Llm>,
    user_content: Content,
    run_config: RunConfig,
    /// Whether the replayed calls may run in parallel: never for a mixed
    /// parent (C0 #4112), whose held calls run after the child.
    parallel: bool,
    #[cfg(test)]
    replay_batch: ApplicationReplayBatch,
}

impl PreparedNestedApplicationResume {
    pub(crate) fn into_parts(self) -> (Arc<dyn Llm>, Content, RunConfig, bool) {
        (
            self.model,
            self.user_content,
            self.run_config,
            self.parallel,
        )
    }
}

#[derive(Clone)]
struct ApplicationReplayCall {
    call_id: String,
    tool_name: String,
    arguments: Value,
}

struct ApplicationCallHop {
    event_id: String,
    call_id: String,
    tool_name: String,
    arguments: Value,
    ordinal: usize,
    owned_invocation_id: String,
}

struct ChildApplicationResumeBuilder {
    batch_event_id: String,
    tool_name: String,
    arguments: Value,
    ordinal: usize,
    owned_invocation_id: String,
    history: Vec<Content>,
    decision: Option<ResolvedDirectHitlDecision>,
    children: HashMap<String, ChildApplicationResumeBuilder>,
    /// #973: set for a child PIPELINE, which has no history to replay and one
    /// checkpoint to re-enter instead.
    pipeline: Option<Box<PipelineToolResume>>,
    pipeline_descendants: Option<Box<PreparedPipelineToolResume>>,
    pipeline_static: Option<Box<PipelineStaticToolResume>>,
    pipeline_fanout_wake: Option<(String, BTreeSet<String>)>,
    pipeline_boundary_event_id: Option<String>,
    retained: Option<Box<RetainedApplicationPause>>,
    retained_pipeline: Option<Box<RetainedPipelinePause>>,
}

/// Routing identity of one inner `FANOUT_PARKED_SCHEMA` card raised by a
/// durable `/pt1:` tool pipeline beneath a scoped Agent fan-out member.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct NestedFanoutToolRoute {
    pub(crate) container_invocation_id: String,
    pub(crate) parent_call_id: String,
    pub(crate) branch: String,
    pub(crate) thread_id: String,
    pub(crate) interrupt_id: String,
}

/// Persisted root park receipt route tying one parked fan-out card to its root
/// application or `launch_capability` call (Track D2b).
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct RootFanoutToolRoute {
    pub(crate) application_call_id: String,
    pub(crate) container_invocation_id: String,
    pub(crate) parent_call_id: String,
    pub(crate) branch: String,
    pub(crate) thread_id: String,
    pub(crate) interrupt_id: String,
}

/// Persisted root park receipt emitted once when an Ordinary/Orchestrator
/// batch settles solely on `FANOUT_PARKED_SCHEMA` cards (Track D2b).
#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct RootFanoutParkReceipt {
    pub(crate) schema: String,
    pub(crate) parked_execution_id: String,
    pub(crate) parked_generation: u64,
    pub(crate) routes: Vec<RootFanoutToolRoute>,
    pub(crate) fanout_parked_v1: Value,
}

fn validate_root_fanout_park_receipt(
    receipt: &RootFanoutParkReceipt,
) -> Result<HashSet<String>, NativeAgentAssemblyError> {
    if receipt.schema != ROOT_FANOUT_PARK_METADATA_KEY
        || receipt.parked_generation == 0
        || receipt.parked_execution_id.len() != 32
        || !receipt
            .parked_execution_id
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
    {
        return Err(invalid_configuration());
    }
    let submitted = validate_root_fanout_park_routes(&receipt.routes)?;
    if !super::events::valid_fanout_parked_v1(&receipt.fanout_parked_v1) {
        return Err(invalid_configuration());
    }
    let pending = receipt
        .fanout_parked_v1
        .get("pending")
        .and_then(Value::as_array)
        .ok_or_else(invalid_configuration)?;
    let pending_ids: HashSet<&str> = pending
        .iter()
        .filter_map(|entry| entry.get("interrupt_id").and_then(Value::as_str))
        .collect();
    let submitted_refs: HashSet<&str> = submitted.iter().map(String::as_str).collect();
    if pending.len() != submitted.len() || pending_ids != submitted_refs {
        return Err(invalid_configuration());
    }
    Ok(submitted)
}

/// Return the latest valid root fan-out park receipt persisted in `events`,
/// or `Ok(None)` when none exists. Malformed receipts fail closed.
pub(crate) fn find_root_fanout_park_receipt(
    events: &[Event],
) -> Result<Option<RootFanoutParkReceipt>, NativeAgentAssemblyError> {
    for event in events.iter().rev() {
        if event.branch != APPLICATION_BRANCH_ROOT && !event.branch.is_empty() {
            continue;
        }
        let Some(raw) = event.provider_metadata.get(ROOT_FANOUT_PARK_METADATA_KEY) else {
            continue;
        };
        let receipt: RootFanoutParkReceipt =
            serde_json::from_str(raw).map_err(|_| invalid_configuration())?;
        validate_root_fanout_park_receipt(&receipt)?;
        return Ok(Some(receipt));
    }
    Ok(None)
}

fn valid_fanout_wake_route_field(value: &str) -> bool {
    !value.is_empty() && value.len() <= 512 && !value.chars().any(char::is_control)
}

fn confirm_held_for_sensitive_tools(
    run_config: adk_rust::RunConfig,
    held: &[super::turn_hold::HeldCall],
    sensitive_tools: &SensitiveToolCatalog,
) -> adk_rust::RunConfig {
    let gated: HashSet<&str> = sensitive_tools.gated_tool_names().collect();
    super::turn_hold::confirm_held_excluding(run_config, held, |tool_name| {
        gated.contains(tool_name)
    })
}

pub(crate) struct RootApplicationResumeTarget<'a> {
    pub(crate) coordinator: &'a ApplicationResumeCoordinator,
    pub(crate) delegate: Arc<dyn Llm>,
    pub(crate) journal: &'a super::dispatch_journal::DispatchJournal,
    pub(crate) parent_agent: &'a str,
    pub(crate) sensitive_tools: &'a SensitiveToolCatalog,
}

pub(crate) async fn prepare_nested_application_resume(
    events: &[Event],
    decisions: Vec<ResolvedDirectHitlDecision>,
    applications: &ApplicationToolPresentationCatalog,
    target: RootApplicationResumeTarget<'_>,
) -> Result<PreparedNestedApplicationResume, NativeAgentAssemblyError> {
    let RootApplicationResumeTarget {
        coordinator,
        delegate,
        journal,
        parent_agent,
        sensitive_tools,
    } = target;
    let owner = journal.owner();
    let submitted = decisions
        .iter()
        .map(|decision| decision.interrupt_id().to_owned())
        .collect::<HashSet<_>>();
    // The journal records of a dead continuation live in its set-aside suffix.
    let journal_events = events;
    // A dead continuation of this same answer by this execution is set aside;
    // its journal records stay in the resolved decisions.
    let events = live_nested_events(events, &submitted, owner)?;
    if decisions
        .iter()
        .any(ResolvedDirectHitlDecision::has_unrecorded_dispatch)
    {
        // An approved nested call was dispatched without a recorded outcome. It
        // is never repeated: the run ends with the registered reason before any
        // parent or child call, not as a tool error the parent model could read past.
        return Err(super::direct_hitl::recovery_refused_error());
    }
    let (mut child_resumes, submitted_interrupt_ids) =
        build_nested_application_resume(events, journal_events, decisions, applications)?;
    let batch = application_replay_batch(&child_resumes, &submitted_interrupt_ids)?;
    // C0 (#4112): the root's own calls its paused turn held run once, after
    // the child, in the model's order.
    let mut held = held_parent_calls(
        events,
        journal_events,
        &batch.event_id,
        &child_resumes,
        applications,
        &submitted_interrupt_ids,
    )?;
    let (served, record_scope) = settle_stopped_attempt(
        events,
        journal_events,
        &batch.event_id,
        &submitted_interrupt_ids,
        &mut child_resumes,
        &mut held,
    )?;
    let batch = ApplicationReplayBatch {
        call_ordinals: child_resumes
            .iter()
            .map(|(id, resume)| (id.clone(), resume.ordinal))
            .collect(),
        ..batch
    }
    .with_held(&held);
    let calls = merged_replay_calls(&child_resumes, &held)?;
    let parallel = held.is_empty() && !coordinator.turn_hold().is_mixed_root();
    if let Some(decision_invocation_id) = record_scope {
        // The children this continuation runs record their result before the
        // held calls, so a stop inside a held call never runs them again.
        child_resumes.retain(|call_id, _| !served.contains_key(call_id));
        let interrupt_id = submitted_interrupt_ids
            .iter()
            .min()
            .cloned()
            .ok_or_else(invalid_configuration)?;
        coordinator.turn_hold().install_children(
            parent_agent,
            served,
            Some((
                journal,
                decision_invocation_id.as_str(),
                interrupt_id.as_str(),
                child_resumes.keys().cloned().collect(),
            )),
        );
    }
    let run_config =
        confirm_held_for_sensitive_tools(application_run_config(), &held, sensitive_tools);
    coordinator
        .turn_hold()
        .install(parent_agent, held, Some(journal))
        .map_err(|_| invalid_configuration())?;
    if !child_resumes.is_empty() {
        coordinator.install_root(child_resumes).await?;
    }
    let user_content = nested_resume_user_content(&submitted_interrupt_ids);
    // Every call of the turn already answered in the session: nothing is
    // re-emitted, and the parent's model continues at once.
    let state = if calls.is_empty() {
        REPLAY_APPLICATIONS_DELEGATING
    } else {
        REPLAY_APPLICATIONS_PENDING
    };
    Ok(PreparedNestedApplicationResume {
        #[cfg(test)]
        replay_batch: batch.clone(),
        model: Arc::new(ApplicationReplayModel {
            delegate,
            state: AtomicU8::new(state),
            calls,
            batch,
            previous_markers: nested_resume_markers(events)?,
            replay_marker: user_content.clone(),
            owner: Some(owner.clone()),
        }),
        user_content,
        run_config,
        parallel,
    })
}

/// C0 (#4112): what an earlier, stopped attempt of this answer already did,
/// for a mixed root that re-emits held calls (`held` not empty).
///
/// A call whose result already reached the session (in the attempt's
/// set-aside suffix) is answered there and is not re-emitted: it leaves
/// `child_resumes` or `held`. A child the attempt finished whose result did not
/// reach the session is served from its record (the returned map). The
/// returned invocation is the decision the children of this continuation
/// record their results under; `None` when nothing is held.
fn settle_stopped_attempt(
    events: &[Event],
    journal_events: &[Event],
    batch_event_id: &str,
    submitted: &HashSet<String>,
    child_resumes: &mut HashMap<String, ChildApplicationResume>,
    held: &mut Vec<super::turn_hold::HeldCall>,
) -> Result<(HashMap<String, Value>, Option<String>), NativeAgentAssemblyError> {
    let mut served = HashMap::new();
    if held.is_empty() {
        return Ok((served, None));
    }
    let original = events
        .iter()
        .find(|event| event.id == batch_event_id)
        .ok_or_else(invalid_configuration)?;
    let persisted = dead_attempt_results(&journal_events[events.len()..]);
    child_resumes.retain(|call_id, _| !persisted.contains(call_id));
    held.retain(|call| !persisted.contains(&call.call_id));
    let recorded = super::dispatch_journal::recorded_dispatches_answering(
        journal_events,
        &original.invocation_id,
        |id| submitted.contains(id),
    )
    .map_err(|_| invalid_configuration())?;
    for (call_id, result) in recorded.completed {
        if child_resumes.contains_key(&call_id) {
            served.insert(call_id, result);
        }
    }
    Ok((served, Some(original.invocation_id.clone())))
}

/// C0 (#4112): the root calls whose result a stopped attempt already wrote to
/// the session (`suffix` is its set-aside suffix, `live_nested_events`).
fn dead_attempt_results(suffix: &[Event]) -> HashSet<String> {
    suffix
        .iter()
        .filter(|event| event.branch == super::events::APPLICATION_BRANCH_ROOT)
        .flat_map(Event::tool_results)
        .filter_map(|result| result.call_id.map(str::to_owned))
        .collect()
}

/// C0 (#4112): the calls a parent's paused model turn did not make.
///
/// `batch_event_id` is the parent's original turn (the event that holds its
/// calls). A call there that has a result in the session ran before the child
/// paused and is served from the session. An agent call with no result belongs
/// to the children's own resume. Every other call was held:
/// it is re-emitted after the child, and what it does then comes from this
/// answer's journal records (`journal_events` keeps a dead attempt's suffix).
fn held_parent_calls(
    events: &[Event],
    journal_events: &[Event],
    batch_event_id: &str,
    resumed: &HashMap<String, ChildApplicationResume>,
    applications: &ApplicationToolPresentationCatalog,
    submitted: &HashSet<String>,
) -> Result<Vec<super::turn_hold::HeldCall>, NativeAgentAssemblyError> {
    use super::turn_hold::{HeldCall, HeldCallOutcome, MAX_HELD_CALLS};
    let original = events
        .iter()
        .find(|event| event.id == batch_event_id)
        .ok_or_else(invalid_configuration)?;
    let completed = completed_application_calls(events, batch_event_id)?;
    let started_root_calls = started_root_application_call_ids(events);
    let mut held = Vec::new();
    let mut recorded = None;
    // The journal records name one answered card: the first, in order.
    let interrupt_id = submitted
        .iter()
        .min()
        .cloned()
        .ok_or_else(invalid_configuration)?;
    for (index, call) in original.tool_calls().into_iter().enumerate() {
        // Static attached apps and started/paused calls belong to the
        // children's own resume. Never-started (held) sibling application
        // and `launch_capability` calls are re-emitted once after the pause.
        if applications.contains_runtime_tool(call.name) {
            let is_unstarted = call
                .call_id
                .is_some_and(|id| !id.is_empty() && !started_root_calls.contains(id));
            if !is_unstarted {
                continue;
            }
        }
        let Some(call_id) = call.call_id.filter(|id| !id.is_empty()) else {
            // No identity to answer or re-emit it by: it is not held.
            tracing::warn!(
                event = "mixed_parent_call_without_id",
                "a parent call without a call id is not re-emitted after the child"
            );
            continue;
        };
        if resumed.contains_key(call_id) || completed.contains_key(call_id) {
            continue;
        }
        // A held call keeps its original ordinal, which the replay batch and
        // the call lineage bound (1..=16).
        if index >= 16 {
            return Err(resource_exhausted());
        }
        if held.len() == MAX_HELD_CALLS {
            return Err(resource_exhausted());
        }
        let recorded = match &mut recorded {
            Some(recorded) => recorded,
            None => recorded.insert(
                super::dispatch_journal::recorded_dispatches_answering(
                    journal_events,
                    &original.invocation_id,
                    |id| submitted.contains(id),
                )
                .map_err(|_| invalid_configuration())?,
            ),
        };
        let outcome = if let Some(result) = recorded.completed.get(call_id) {
            HeldCallOutcome::Recorded(result.clone())
        } else if recorded.dispatched.contains(call_id) {
            HeldCallOutcome::MayHaveStarted
        } else {
            HeldCallOutcome::Run
        };
        held.push(HeldCall {
            call_id: call_id.to_owned(),
            tool_name: call.name.to_owned(),
            arguments: call.args.clone(),
            ordinal: index + 1,
            outcome,
            decision_invocation_id: original.invocation_id.clone(),
            interrupt_id: interrupt_id.clone(),
        });
    }
    Ok(held)
}

/// The resumed agent calls and the held calls, in the original turn's order.
fn merged_replay_calls(
    resumes: &HashMap<String, ChildApplicationResume>,
    held: &[super::turn_hold::HeldCall],
) -> Result<Vec<ApplicationReplayCall>, NativeAgentAssemblyError> {
    let mut calls = resumes
        .iter()
        .map(|(call_id, resume)| {
            (
                resume.ordinal,
                ApplicationReplayCall {
                    call_id: call_id.clone(),
                    tool_name: resume.tool_name.clone(),
                    arguments: resume.arguments.clone(),
                },
            )
        })
        .chain(held.iter().map(|call| {
            (
                call.ordinal,
                ApplicationReplayCall {
                    call_id: call.call_id.clone(),
                    tool_name: call.tool_name.clone(),
                    arguments: call.arguments.clone(),
                },
            )
        }))
        .collect::<Vec<_>>();
    calls.sort_unstable_by_key(|(ordinal, _)| *ordinal);
    if calls.windows(2).any(|window| window[0].0 == window[1].0) {
        return Err(invalid_configuration());
    }
    Ok(calls.into_iter().map(|(_, call)| call).collect())
}

/// The root events a nested continuation resolves against.
///
/// A root continuation that answered these cards and then died left its suffix
/// behind: its marker, its replay batch, the child's events, the child's call
/// results and the journal records of the approved calls. When that suffix
/// belongs to THIS execution (Main re-claims a lost execution under the same
/// identity) and answered exactly these cards, it is set aside and the answer
/// is rebuilt from the session before it: a recorded outcome is then served
/// from the journal (class R) and an unrecorded dispatch is refused. Any other
/// consumer of these cards, a different execution (a duplicate or late
/// submission), a different card set, or an advance of the parent (its own
/// model output or a new pause) makes the decision stale.
fn live_nested_events<'a>(
    events: &'a [Event],
    submitted: &HashSet<String>,
    owner: &super::dispatch_journal::DispatchOwner,
) -> Result<&'a [Event], NativeAgentAssemblyError> {
    let stale = || {
        super::direct_hitl::assembly_error(
            &super::direct_hitl::DirectHitlError::new(
                super::direct_hitl::DirectHitlErrorCode::StaleDecision,
            ),
            "the nested decision was already answered",
        )
    };
    let expected = submitted.iter().cloned().collect::<BTreeSet<_>>();
    let marker = nested_resume_user_content(submitted);
    let is_marker_content =
        |content: &Content| content.role == marker.role && content.parts == marker.parts;
    let is_marker = |event: &Event| event.content().is_some_and(is_marker_content);
    let mut dead = None;
    for (index, event) in events.iter().enumerate() {
        // A descendant's own replay batch (a child agent, or an agent inside a
        // pipeline tool) carries a grandchild's cards too; only the root
        // Agent's batch, on the root application branch, consumes them.
        if event.branch != super::events::APPLICATION_BRANCH_ROOT {
            continue;
        }
        let Some(batch) = replay_batch(event)? else {
            continue;
        };
        if batch.interrupt_ids.is_disjoint(&expected) {
            continue;
        }
        if batch.interrupt_ids != expected || replay_owner(event)?.as_ref() != Some(owner) {
            return Err(stale());
        }
        if dead.is_none() {
            let start = events[..index]
                .iter()
                .rposition(|candidate| {
                    candidate.invocation_id == event.invocation_id
                        && candidate.author == "user"
                        && is_marker(candidate)
                })
                .ok_or_else(stale)?;
            dead = Some((start, event.branch.clone()));
        }
    }
    let Some((start, branch)) = dead else {
        return Ok(events);
    };
    let tail = &events[start..];
    super::dispatch_journal::records_bound_to(tail, owner, |id| submitted.contains(id))
        .map_err(|_| stale())?;
    // C0 (#4112): a child this attempt finished and recorded before a mixed
    // parent's held call is served on the next attempt; its events are part
    // of the dead suffix.
    let (finished, journaled) =
        super::dispatch_journal::journaled_call_ids(tail, |id| submitted.contains(id))
            .map_err(|_| stale())?;
    let mut suffix = ContinuationSuffix::with_finished_calls(finished, journaled);
    for event in tail {
        let set_aside = super::dispatch_journal::is_dispatch_record(event)
            || (replay_batch(event)?.is_some() && event.branch == branch)
            || suffix.owns(event, is_marker_content);
        if !set_aside {
            return Err(stale());
        }
    }
    Ok(&events[..start])
}

pub(crate) async fn install_nested_application_resume(
    events: &[Event],
    decisions: Vec<ResolvedDirectHitlDecision>,
    applications: &ApplicationToolPresentationCatalog,
    coordinator: &ApplicationResumeCoordinator,
) -> Result<(), NativeAgentAssemblyError> {
    let (child_resumes, _) =
        build_nested_application_resume(events, events, decisions, applications)?;
    coordinator.install_root(child_resumes).await
}

/// [`install_nested_application_resume`] for one fan-out member's decision:
/// the member's call joins the node's other members (`install_member`).
pub(crate) async fn install_nested_application_member_resume(
    events: &[Event],
    decisions: Vec<ResolvedDirectHitlDecision>,
    applications: &ApplicationToolPresentationCatalog,
    coordinator: &ApplicationResumeCoordinator,
) -> Result<(), NativeAgentAssemblyError> {
    let (child_resumes, _) =
        build_nested_application_resume(events, events, decisions, applications)?;
    coordinator.install_member(child_resumes).await
}

/// Install a `PipelineFanoutWake` resume for one fan-out member's durable
/// `/pt1:` tool pipeline paused on inner `FANOUT_PARKED_SCHEMA` cards.
pub(crate) async fn install_nested_fanout_member_wake(
    events: &[Event],
    application_call_id: &str,
    routes: &[NestedFanoutToolRoute],
    applications: &ApplicationToolPresentationCatalog,
    coordinator: &ApplicationResumeCoordinator,
) -> Result<(), NativeAgentAssemblyError> {
    let (child_resumes, _) =
        build_nested_fanout_member_wake(events, application_call_id, routes, applications)?;
    coordinator.install_member(child_resumes).await
}

/// Anchor root fan-out wake dead-suffix stripping and supersession checks
/// strictly after the latest `ROOT_FANOUT_PARK_METADATA_KEY` event so earlier
/// partial-wake replay batches that legitimately re-parked into `receipt` do
/// not conflict with the current wake owner.
pub(super) fn live_fanout_wake_events<'a>(
    events: &'a [Event],
    receipt: &RootFanoutParkReceipt,
    owner: &super::dispatch_journal::DispatchOwner,
) -> Result<(&'a [Event], usize), NativeAgentAssemblyError> {
    let submitted = validate_root_fanout_park_receipt(receipt)?;
    let stale = || {
        super::direct_hitl::assembly_error(
            &super::direct_hitl::DirectHitlError::new(
                super::direct_hitl::DirectHitlErrorCode::StaleDecision,
            ),
            "the parked fan-out receipt is no longer the latest root turn",
        )
    };
    let Some(park_index) = events.iter().rposition(|event| {
        (event.branch.is_empty() || event.branch == APPLICATION_BRANCH_ROOT)
            && event
                .provider_metadata
                .contains_key(ROOT_FANOUT_PARK_METADATA_KEY)
    }) else {
        return Err(stale());
    };
    let raw = events[park_index]
        .provider_metadata
        .get(ROOT_FANOUT_PARK_METADATA_KEY)
        .ok_or_else(stale)?;
    let latest: RootFanoutParkReceipt = serde_json::from_str(raw).map_err(|_| stale())?;
    if latest != *receipt {
        return Err(stale());
    }
    let live_after = live_nested_events(&events[park_index + 1..], &submitted, owner)?;
    for event in live_after {
        if !(event.branch.is_empty() || event.branch == APPLICATION_BRANCH_ROOT) {
            continue;
        }
        if event.content().is_some()
            || !event.tool_calls().is_empty()
            || !event.tool_results().is_empty()
            || event.actions.tool_confirmation.is_some()
            || event.actions.tool_confirmation_decision.is_some()
            || event
                .provider_metadata
                .contains_key(ROOT_FANOUT_PARK_METADATA_KEY)
            || event
                .provider_metadata
                .contains_key(APPLICATION_RETAINED_PAUSE_KEY)
            || event
                .provider_metadata
                .contains_key(APPLICATION_RETAINED_PIPELINE_KEY)
            || event
                .provider_metadata
                .contains_key(adk_rust::graph::interrupt::INTERRUPT_METADATA_KEY)
            || replay_batch(event)?.is_some()
        {
            return Err(stale());
        }
    }
    Ok((&events[..park_index + 1 + live_after.len()], park_index))
}

#[cfg(test)]
pub(super) fn test_replay_batch_event(
    event_id: &str,
    invocation_id: &str,
    batch_event_id: &str,
    interrupt_ids: BTreeSet<String>,
    call_ordinals: BTreeMap<String, usize>,
    held_ordinals: BTreeMap<String, usize>,
    owner: &super::dispatch_journal::DispatchOwner,
) -> Event {
    let mut event = Event::with_id(event_id, invocation_id);
    event.branch = APPLICATION_BRANCH_ROOT.to_owned();
    event.llm_response.provider_metadata = Some(json!({
        APPLICATION_REPLAY_BATCH_KEY: ApplicationReplayBatch {
            event_id: batch_event_id.to_owned(),
            interrupt_ids,
            call_ordinals,
            held_ordinals,
        },
        APPLICATION_REPLAY_OWNER_KEY: owner,
    }));
    event
}

fn validate_root_fanout_park_routes(
    routes: &[RootFanoutToolRoute],
) -> Result<HashSet<String>, NativeAgentAssemblyError> {
    if routes.is_empty() || routes.len() > super::graph::fanout_budget::MAX_OPEN_INTERRUPTS {
        return Err(invalid_configuration());
    }
    let mut submitted = HashSet::with_capacity(routes.len());
    for route in routes {
        if !valid_fanout_wake_route_field(&route.application_call_id)
            || !valid_fanout_wake_route_field(&route.container_invocation_id)
            || !valid_fanout_wake_route_field(&route.parent_call_id)
            || !valid_fanout_wake_route_field(&route.branch)
            || !valid_fanout_wake_route_field(&route.thread_id)
            || !valid_fanout_wake_route_field(&route.interrupt_id)
            || !submitted.insert(route.interrupt_id.clone())
        {
            return Err(invalid_configuration());
        }
    }
    Ok(submitted)
}

/// Prepare a root `fanout_wake` resume for Topologies A (`/pt1:`), B
/// (`/orch-v1:`), and C (`/orch-v1:.../pt1:`), preserving held sibling calls,
/// attempt-settlement records, and sensitive-tool confirmations (Track D2b).
pub(crate) async fn prepare_nested_fanout_wake_resume(
    events: &[Event],
    receipt: &RootFanoutParkReceipt,
    applications: &ApplicationToolPresentationCatalog,
    target: RootApplicationResumeTarget<'_>,
) -> Result<PreparedNestedApplicationResume, NativeAgentAssemblyError> {
    let RootApplicationResumeTarget {
        coordinator,
        delegate,
        journal,
        parent_agent,
        sensitive_tools,
    } = target;
    let journal_events = events;
    let (events, park_index) = live_fanout_wake_events(events, receipt, journal.owner())?;
    let (mut child_resumes, submitted) = build_nested_fanout_root_wake(
        events,
        journal_events,
        park_index,
        &receipt.routes,
        applications,
    )?;
    let batch = application_replay_batch(&child_resumes, &submitted)?;
    let mut held = held_parent_calls(
        events,
        journal_events,
        &batch.event_id,
        &child_resumes,
        applications,
        &submitted,
    )?;
    let (served, record_scope) = settle_stopped_attempt(
        events,
        journal_events,
        &batch.event_id,
        &submitted,
        &mut child_resumes,
        &mut held,
    )?;
    let batch = ApplicationReplayBatch {
        call_ordinals: child_resumes
            .iter()
            .map(|(id, resume)| (id.clone(), resume.ordinal))
            .collect(),
        ..batch
    }
    .with_held(&held);
    let calls = merged_replay_calls(&child_resumes, &held)?;
    if let Some(decision_invocation_id) = record_scope {
        child_resumes.retain(|call_id, _| !served.contains_key(call_id));
        let interrupt_id = submitted
            .iter()
            .min()
            .cloned()
            .ok_or_else(invalid_configuration)?;
        coordinator.turn_hold().install_children(
            parent_agent,
            served,
            Some((
                journal,
                decision_invocation_id.as_str(),
                interrupt_id.as_str(),
                child_resumes.keys().cloned().collect(),
            )),
        );
    }
    let run_config =
        confirm_held_for_sensitive_tools(application_run_config(), &held, sensitive_tools);
    coordinator
        .turn_hold()
        .install(parent_agent, held, Some(journal))
        .map_err(|_| invalid_configuration())?;
    if !child_resumes.is_empty() {
        coordinator.install_root(child_resumes).await?;
    }
    let user_content = nested_resume_user_content(&submitted);
    let state = if calls.is_empty() {
        REPLAY_APPLICATIONS_DELEGATING
    } else {
        REPLAY_APPLICATIONS_PENDING
    };
    Ok(PreparedNestedApplicationResume {
        #[cfg(test)]
        replay_batch: batch.clone(),
        model: Arc::new(ApplicationReplayModel {
            delegate,
            state: AtomicU8::new(state),
            calls,
            batch,
            previous_markers: nested_resume_markers(events)?,
            replay_marker: user_content.clone(),
            owner: Some(journal.owner().clone()),
        }),
        user_content,
        run_config,
        parallel: false,
    })
}

fn build_nested_fanout_root_wake(
    events: &[Event],
    journal_events: &[Event],
    park_index: usize,
    routes: &[RootFanoutToolRoute],
    applications: &ApplicationToolPresentationCatalog,
) -> Result<(HashMap<String, ChildApplicationResume>, HashSet<String>), NativeAgentAssemblyError> {
    if routes.is_empty() || routes.len() > super::graph::fanout_budget::MAX_OPEN_INTERRUPTS {
        return Err(invalid_configuration());
    }
    let mut builders = HashMap::new();
    let mut root_event_id = None;
    let mut submitted = HashSet::with_capacity(routes.len());
    for route in routes {
        if !valid_fanout_wake_route_field(&route.application_call_id)
            || !valid_fanout_wake_route_field(&route.container_invocation_id)
            || !valid_fanout_wake_route_field(&route.parent_call_id)
            || !valid_fanout_wake_route_field(&route.branch)
            || !valid_fanout_wake_route_field(&route.thread_id)
            || !valid_fanout_wake_route_field(&route.interrupt_id)
            || !submitted.insert(route.interrupt_id.clone())
        {
            return Err(invalid_configuration());
        }
        let chain = application_call_chain_from(
            events,
            &format!("pipeline-child:{}", route.parent_call_id),
            &route.container_invocation_id,
            &route.parent_call_id,
            &route.branch,
        )?;
        let root_call = chain.last().ok_or_else(invalid_configuration)?;
        if root_call.call_id != route.application_call_id {
            return Err(invalid_configuration());
        }
        bind_application_resume_batch(&mut root_event_id, &root_call.event_id)?;
        let tool_route = NestedFanoutToolRoute {
            container_invocation_id: route.container_invocation_id.clone(),
            parent_call_id: route.parent_call_id.clone(),
            branch: route.branch.clone(),
            thread_id: route.thread_id.clone(),
            interrupt_id: route.interrupt_id.clone(),
        };
        insert_fanout_wake_route(&mut builders, &chain, events, applications, &tool_route)?;
    }
    let root_event_id = root_event_id.ok_or_else(invalid_configuration)?;
    ensure_submitted_unconsumed(&events[park_index + 1..], &root_event_id, &submitted)?;
    // Inner `FANOUT_PARKED_SCHEMA` cards emit no confirmation, static pause, or
    // `PIPELINE_TOOL_PENDING_METADATA_KEY` event in the session, so retain any
    // untouched sibling pauses without requiring wake ids in `pending`.
    retain_pending_nested_decisions(
        events,
        &root_event_id,
        &HashSet::new(),
        &mut builders,
        applications,
    )?;
    let mut child_resumes = finish_resume_builders(builders)?;
    attach_held_parent_calls(
        events,
        journal_events,
        &mut child_resumes,
        applications,
        &submitted,
        0,
    )?;
    Ok((child_resumes, submitted))
}

fn build_nested_fanout_member_wake(
    events: &[Event],
    application_call_id: &str,
    routes: &[NestedFanoutToolRoute],
    applications: &ApplicationToolPresentationCatalog,
) -> Result<(HashMap<String, ChildApplicationResume>, HashSet<String>), NativeAgentAssemblyError> {
    if !valid_fanout_wake_route_field(application_call_id)
        || routes.is_empty()
        || routes.len() > super::graph::fanout_budget::MAX_OPEN_INTERRUPTS
    {
        return Err(invalid_configuration());
    }
    let mut builders = HashMap::new();
    let mut root_event_id = None;
    let mut submitted = HashSet::with_capacity(routes.len());
    for route in routes {
        if !valid_fanout_wake_route_field(&route.container_invocation_id)
            || !valid_fanout_wake_route_field(&route.parent_call_id)
            || !valid_fanout_wake_route_field(&route.branch)
            || !valid_fanout_wake_route_field(&route.thread_id)
            || !valid_fanout_wake_route_field(&route.interrupt_id)
            || !submitted.insert(route.interrupt_id.clone())
        {
            return Err(invalid_configuration());
        }
        let chain = application_call_chain_from(
            events,
            &format!("pipeline-child:{}", route.parent_call_id),
            &route.container_invocation_id,
            &route.parent_call_id,
            &route.branch,
        )?;
        let root_call = chain.last().ok_or_else(invalid_configuration)?;
        if root_call.call_id != application_call_id {
            return Err(invalid_configuration());
        }
        bind_application_resume_batch(&mut root_event_id, &root_call.event_id)?;
        insert_fanout_wake_route(&mut builders, &chain, events, applications, route)?;
    }
    let root_event_id = root_event_id.ok_or_else(invalid_configuration)?;
    // Inner `FANOUT_PARKED_SCHEMA` cards emit no confirmation, static pause, or
    // `PIPELINE_TOOL_PENDING_METADATA_KEY` event in the session, so retain any
    // untouched sibling pauses without requiring wake ids in `pending`.
    retain_pending_nested_decisions(
        events,
        &root_event_id,
        &HashSet::new(),
        &mut builders,
        applications,
    )?;
    let mut child_resumes = finish_resume_builders(builders)?;
    attach_held_parent_calls(
        events,
        events,
        &mut child_resumes,
        applications,
        &submitted,
        0,
    )?;
    Ok((child_resumes, submitted))
}

fn insert_fanout_wake_route(
    builders: &mut HashMap<String, ChildApplicationResumeBuilder>,
    chain: &[ApplicationCallHop],
    events: &[Event],
    applications: &ApplicationToolPresentationCatalog,
    route: &NestedFanoutToolRoute,
) -> Result<(), NativeAgentAssemblyError> {
    let mut current = builders;
    let mut catalog = applications.clone();
    for (index, hop) in chain.iter().rev().enumerate() {
        let child_catalog = catalog
            .child_tools_for_call(&hop.tool_name, &hop.call_id)
            .ok_or_else(invalid_configuration)?;
        if completed_application_calls(events, &hop.event_id)?.contains_key(&hop.call_id) {
            return Err(invalid_configuration());
        }
        let is_leaf = index + 1 == chain.len();
        let history = if is_leaf {
            Vec::new()
        } else {
            let task = application_hop_task(&hop.tool_name, &hop.arguments)?;
            let mut value = vec![Content::new("user").with_text(task)];
            value.extend(application_resume_history(
                events,
                &hop.owned_invocation_id,
            )?);
            value
        };
        let builder = pipeline_boundary_builder(current, hop, history)?;
        if builder.decision.is_some()
            || builder.pipeline.is_some()
            || builder.pipeline_descendants.is_some()
            || builder.pipeline_static.is_some()
            || builder.retained.is_some()
            || builder.retained_pipeline.is_some()
        {
            return Err(unsupported_capability());
        }
        if is_leaf {
            if !builder.children.is_empty() {
                return Err(unsupported_capability());
            }
            match &mut builder.pipeline_fanout_wake {
                Some((existing_thread, existing_ids)) => {
                    if existing_thread != &route.thread_id
                        || !existing_ids.insert(route.interrupt_id.clone())
                        || existing_ids.len() > super::graph::fanout_budget::MAX_OPEN_INTERRUPTS
                    {
                        return Err(invalid_configuration());
                    }
                }
                None => {
                    builder.pipeline_fanout_wake = Some((
                        route.thread_id.clone(),
                        BTreeSet::from([route.interrupt_id.clone()]),
                    ));
                }
            }
            return Ok(());
        }
        if builder.pipeline_fanout_wake.is_some() {
            return Err(unsupported_capability());
        }
        current = &mut builder.children;
        catalog = child_catalog;
    }
    Err(invalid_configuration())
}

fn build_nested_application_resume(
    events: &[Event],
    journal_events: &[Event],
    decisions: Vec<ResolvedDirectHitlDecision>,
    applications: &ApplicationToolPresentationCatalog,
) -> Result<(HashMap<String, ChildApplicationResume>, HashSet<String>), NativeAgentAssemblyError> {
    let mut builders = HashMap::with_capacity(decisions.len());
    let mut root_event_id = None;
    let mut submitted_interrupt_ids = HashSet::with_capacity(decisions.len());
    for decision in decisions {
        if decision.is_pipeline_node() {
            let root_event_id_of_call = insert_pipeline_resume(
                &mut builders,
                events,
                applications,
                &mut submitted_interrupt_ids,
                decision,
            )?;
            bind_application_resume_batch(&mut root_event_id, &root_event_id_of_call)?;
            continue;
        }
        if let Some(boundary) = scoped_pipeline_boundary_for_decision(events, &decision)? {
            let chain = pipeline_boundary_call_chain(events, &boundary)?;
            let root_call = chain.last().ok_or_else(invalid_configuration)?;
            bind_application_resume_batch(&mut root_event_id, &root_call.event_id)?;
            if !submitted_interrupt_ids.insert(decision.interrupt_id().to_owned()) {
                return Err(unsupported_capability());
            }
            insert_pipeline_descendant_decision(
                &mut builders,
                &chain,
                events,
                applications,
                boundary,
                decision,
            )?;
            continue;
        }
        let chain = application_call_chain(events, &decision)?;
        let root_call = chain.last().ok_or_else(invalid_configuration)?;
        bind_application_resume_batch(&mut root_event_id, &root_call.event_id)?;
        if !submitted_interrupt_ids.insert(decision.interrupt_id().to_owned()) {
            return Err(unsupported_capability());
        }
        insert_resume_decision(&mut builders, &chain, events, applications, decision)?;
    }
    let root_event_id = root_event_id.ok_or_else(invalid_configuration)?;
    retain_pending_nested_decisions(
        events,
        &root_event_id,
        &submitted_interrupt_ids,
        &mut builders,
        applications,
    )?;
    let mut child_resumes = finish_resume_builders(builders)?;
    attach_held_parent_calls(
        events,
        journal_events,
        &mut child_resumes,
        applications,
        &submitted_interrupt_ids,
        0,
    )?;
    Ok((child_resumes, submitted_interrupt_ids))
}

/// C0 (#4112): each resumed NESTED parent's held calls, at every tier.
fn attach_held_parent_calls(
    events: &[Event],
    journal_events: &[Event],
    resumes: &mut HashMap<String, ChildApplicationResume>,
    applications: &ApplicationToolPresentationCatalog,
    submitted: &HashSet<String>,
    depth: usize,
) -> Result<(), NativeAgentAssemblyError> {
    if depth >= MAX_AGENT_TIERS {
        return Err(resource_exhausted());
    }
    for (call_id, resume) in resumes.iter_mut() {
        let ChildApplicationResumeAction::Nested(children) = &mut resume.action else {
            continue;
        };
        let child_catalog = applications
            .child_tools_for_call(&resume.tool_name, call_id)
            .ok_or_else(invalid_configuration)?;
        let batch_event_id = children
            .values()
            .next()
            .ok_or_else(invalid_configuration)?
            .batch_event_id
            .clone();
        resume.held = held_parent_calls(
            events,
            journal_events,
            &batch_event_id,
            children,
            &child_catalog,
            submitted,
        )?;
        attach_held_parent_calls(
            events,
            journal_events,
            children,
            &child_catalog,
            submitted,
            depth + 1,
        )?;
    }
    Ok(())
}

fn bind_application_resume_batch(
    root_event_id: &mut Option<String>,
    candidate: &str,
) -> Result<(), NativeAgentAssemblyError> {
    if root_event_id
        .get_or_insert_with(|| candidate.to_owned())
        .as_str()
        != candidate
    {
        return Err(unsupported_capability());
    }
    Ok(())
}

/// Scope and checkpoint authority comes from the graph boundary helper.
fn scoped_pipeline_boundary_for_decision(
    events: &[Event],
    decision: &ResolvedDirectHitlDecision,
) -> Result<Option<PipelineApplicationBoundary>, NativeAgentAssemblyError> {
    let mut candidates = events.iter().filter(|event| {
        event.invocation_id == decision.invocation_id()
            && event
                .actions
                .tool_confirmation
                .as_ref()
                .is_some_and(|request| {
                    request.function_call_id.as_deref() == Some(decision.call_id())
                        && request.tool_name == decision.tool_name()
                        && &request.args == decision.arguments()
                })
    });
    let event = candidates.next().ok_or_else(invalid_configuration)?;
    if candidates.next().is_some() {
        return Err(invalid_configuration());
    }
    let boundary = pipeline_application_boundary(events, event)?;
    if let Some(boundary) = &boundary
        && (!boundary
            .scope_events
            .iter()
            .any(|original| original.id == event.id)
            || !boundary.scope_events.iter().any(|original| {
                original.tool_calls().iter().any(|call| {
                    call.call_id == Some(boundary.scope_route.application_call_id.as_str())
                })
            }))
    {
        return Err(invalid_configuration());
    }
    Ok(boundary)
}

/// Walk only the ordinary model calls above the saved graph, never its node calls.
fn pipeline_boundary_call_chain(
    events: &[Event],
    boundary: &PipelineApplicationBoundary,
) -> Result<Vec<ApplicationCallHop>, NativeAgentAssemblyError> {
    if boundary.checkpoint.thread_id() != boundary.checkpoint_thread_id {
        return Err(invalid_configuration());
    }
    let chain = application_call_chain_from(
        events,
        &boundary.pending_event.invocation_id,
        &boundary.container_invocation_id,
        &boundary.parent_call_id,
        &boundary.pending_event.branch,
    )?;
    let pipeline = chain.first().ok_or_else(invalid_configuration)?;
    if pipeline.tool_name != boundary.pending_event.author {
        return Err(invalid_configuration());
    }
    if pipeline.tool_name == super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME {
        orchestrator_launch_task(&pipeline.arguments)?;
    } else {
        application_task(&pipeline.arguments)?;
    }
    Ok(chain)
}

fn pipeline_boundary_builder<'a>(
    builders: &'a mut HashMap<String, ChildApplicationResumeBuilder>,
    hop: &ApplicationCallHop,
    history: Vec<Content>,
) -> Result<&'a mut ChildApplicationResumeBuilder, NativeAgentAssemblyError> {
    let builder =
        builders
            .entry(hop.call_id.clone())
            .or_insert_with(|| ChildApplicationResumeBuilder {
                batch_event_id: hop.event_id.clone(),
                tool_name: hop.tool_name.clone(),
                arguments: hop.arguments.clone(),
                ordinal: hop.ordinal,
                owned_invocation_id: hop.owned_invocation_id.clone(),
                history,
                decision: None,
                children: HashMap::new(),
                pipeline: None,
                pipeline_descendants: None,
                pipeline_static: None,
                pipeline_fanout_wake: None,
                pipeline_boundary_event_id: None,
                retained: None,
                retained_pipeline: None,
            });
    if builder.batch_event_id != hop.event_id
        || builder.tool_name != hop.tool_name
        || builder.arguments != hop.arguments
        || builder.ordinal != hop.ordinal
        || builder.owned_invocation_id != hop.owned_invocation_id
    {
        return Err(invalid_configuration());
    }
    Ok(builder)
}

fn insert_pipeline_descendant_decision(
    builders: &mut HashMap<String, ChildApplicationResumeBuilder>,
    chain: &[ApplicationCallHop],
    events: &[Event],
    applications: &ApplicationToolPresentationCatalog,
    boundary: PipelineApplicationBoundary,
    decision: ResolvedDirectHitlDecision,
) -> Result<(), NativeAgentAssemblyError> {
    let mut current = builders;
    let mut catalog = applications.clone();
    for (index, hop) in chain.iter().rev().enumerate() {
        let child_catalog = catalog
            .child_tools_for_call(&hop.tool_name, &hop.call_id)
            .ok_or_else(invalid_configuration)?;
        if completed_application_calls(events, &hop.event_id)?.contains_key(&hop.call_id) {
            return Err(invalid_configuration());
        }
        let is_pipeline = index + 1 == chain.len();
        let history = if is_pipeline {
            Vec::new()
        } else {
            let task = application_hop_task(&hop.tool_name, &hop.arguments)?;
            let mut history = vec![Content::new("user").with_text(task)];
            history.extend(application_resume_history(
                events,
                &hop.owned_invocation_id,
            )?);
            history
        };
        let builder = pipeline_boundary_builder(current, hop, history)?;
        if builder.decision.is_some()
            || builder.pipeline.is_some()
            || builder.pipeline_fanout_wake.is_some()
            || builder.retained.is_some()
            || builder.retained_pipeline.is_some()
        {
            return Err(unsupported_capability());
        }
        if is_pipeline {
            if !builder.children.is_empty() {
                return Err(unsupported_capability());
            }
            return append_pipeline_scope_decision(builder, boundary, decision);
        }
        if builder.pipeline_descendants.is_some() {
            return Err(unsupported_capability());
        }
        current = &mut builder.children;
        catalog = child_catalog;
    }
    Err(invalid_configuration())
}

fn append_pipeline_scope_decision(
    builder: &mut ChildApplicationResumeBuilder,
    boundary: PipelineApplicationBoundary,
    decision: ResolvedDirectHitlDecision,
) -> Result<(), NativeAgentAssemblyError> {
    if boundary.scope_events.is_empty()
        || boundary.scope_events.len() > 512
        || serde_json::to_vec(&boundary.scope_events)
            .map_err(|_| invalid_configuration())?
            .len()
            > MAX_RETAINED_PAUSE_BYTES
        || builder
            .pipeline_boundary_event_id
            .as_ref()
            .is_some_and(|id| id != &boundary.pending_event.id)
    {
        return Err(invalid_configuration());
    }
    builder.pipeline_boundary_event_id = Some(boundary.pending_event.id);
    let resume = builder.pipeline_descendants.get_or_insert_with(|| {
        Box::new(PreparedPipelineToolResume {
            checkpoint: boundary.checkpoint,
            scopes: Vec::new(),
            static_scopes: Vec::new(),
        })
    });
    if resume.checkpoint.thread_id() != boundary.checkpoint_thread_id {
        return Err(invalid_configuration());
    }
    if let Some(scope) = resume
        .scopes
        .iter_mut()
        .find(|scope| scope.route == boundary.scope_route)
    {
        if scope
            .events
            .iter()
            .map(|event| &event.id)
            .ne(boundary.scope_events.iter().map(|event| &event.id))
        {
            return Err(invalid_configuration());
        }
        scope.decisions.push(decision);
    } else {
        resume.scopes.push(PipelineApplicationScopeDecisions {
            route: boundary.scope_route,
            events: boundary.scope_events,
            decisions: vec![decision],
        });
    }
    pipeline_descendant_interrupt_ids(&resume.scopes)?;
    Ok(())
}

fn application_call_chain(
    events: &[Event],
    decision: &ResolvedDirectHitlDecision,
) -> Result<Vec<ApplicationCallHop>, NativeAgentAssemblyError> {
    let route = decision
        .application_route()
        .ok_or_else(invalid_configuration)?;
    application_call_chain_from(
        events,
        decision.invocation_id(),
        route.container_invocation_id(),
        route.parent_call_id(),
        route.branch(),
    )
}

fn application_call_chain_from(
    events: &[Event],
    leaf_invocation_id: &str,
    first_container_invocation_id: &str,
    first_parent_call_id: &str,
    branch: &str,
) -> Result<Vec<ApplicationCallHop>, NativeAgentAssemblyError> {
    let expected_depth = application_branch_depth(branch).ok_or_else(invalid_configuration)?;
    let mut owned_invocation_id = leaf_invocation_id.to_owned();
    let mut container_invocation_id = first_container_invocation_id.to_owned();
    let mut parent_call_id = first_parent_call_id.to_owned();
    let mut child_branch = branch.to_owned();
    let mut chain = Vec::with_capacity(expected_depth);
    loop {
        if chain.len() == MAX_AGENT_TIERS {
            return Err(resource_exhausted());
        }
        let (event, call, ordinal) =
            exact_application_call(events, &container_invocation_id, &parent_call_id)?;
        let parent_branch =
            application_parent_branch(&child_branch).ok_or_else(invalid_configuration)?;
        if event.branch != parent_branch {
            return Err(invalid_configuration());
        }
        let ordinal = application_replay_ordinal(event, &parent_call_id)?.unwrap_or(ordinal);
        chain.push(ApplicationCallHop {
            event_id: original_application_batch_id(event)?,
            call_id: parent_call_id,
            tool_name: call.name.to_owned(),
            arguments: call.args.clone(),
            ordinal,
            owned_invocation_id,
        });
        child_branch = parent_branch.to_owned();
        let Some((next_container, next_parent)) = persisted_parent_route(event)? else {
            break;
        };
        owned_invocation_id = event.invocation_id.clone();
        container_invocation_id = next_container;
        parent_call_id = next_parent;
    }
    if chain.len() != expected_depth || child_branch != APPLICATION_BRANCH_ROOT {
        return Err(invalid_configuration());
    }
    Ok(chain)
}

fn exact_application_call<'a>(
    events: &'a [Event],
    container_invocation_id: &str,
    parent_call_id: &str,
) -> Result<(&'a Event, adk_rust::ToolCallView<'a>, usize), NativeAgentAssemblyError> {
    let mut matched: Option<(&Event, adk_rust::ToolCallView<'_>, usize)> = None;
    for event in events
        .iter()
        .filter(|event| event.invocation_id == container_invocation_id)
    {
        for (ordinal, call) in event.tool_calls().into_iter().enumerate() {
            if call.call_id == Some(parent_call_id) {
                // FU-246: a fixed Parallel member's own call is re-announced
                // unchanged when its paused Agent resumes; that is the same
                // call, not a second one.
                if let Some((previous, first, _)) = &matched
                    && previous
                        .provider_metadata
                        .contains_key(super::events::FANOUT_MEMBER_CALL_KEY)
                    && event
                        .provider_metadata
                        .contains_key(super::events::FANOUT_MEMBER_CALL_KEY)
                    && first.name == call.name
                    && first.args == call.args
                {
                    continue;
                }
                if matched.replace((event, call, ordinal + 1)).is_some() {
                    return Err(invalid_configuration());
                }
            }
        }
    }
    matched.ok_or_else(invalid_configuration)
}

fn persisted_parent_route(
    event: &Event,
) -> Result<Option<(String, String)>, NativeAgentAssemblyError> {
    let container = event
        .provider_metadata
        .get(DESCENDANT_CONTAINER_INVOCATION_KEY);
    let parent = event.provider_metadata.get(DESCENDANT_PARENT_CALL_KEY);
    match (container, parent) {
        (None, None) if event.branch == APPLICATION_BRANCH_ROOT => Ok(None),
        (Some(container), Some(parent))
            if !container.is_empty()
                && !parent.is_empty()
                && event.branch != APPLICATION_BRANCH_ROOT =>
        {
            Ok(Some((container.clone(), parent.clone())))
        }
        _ => Err(invalid_configuration()),
    }
}

/// One fresh nested-application branch beneath `parent_branch`.
///
/// The ordinal is per process and display-free — its only job is to make the
/// child's branch a STRICT descendant of the parent's, which is what hides the
/// child's events from the parent's own next turn (ADK
/// `event_belongs_to_branch`). Shared by the agent-child and pipeline-child
/// contexts so the two cannot drift about what a child branch looks like, and
/// so `valid_application_branch` keeps admitting both.
pub(super) fn nested_application_branch(parent_branch: &str) -> String {
    static NEXT_BRANCH: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(1);
    let ordinal = NEXT_BRANCH.fetch_add(1, Ordering::Relaxed);
    let parent_branch = if parent_branch.is_empty() {
        APPLICATION_BRANCH_ROOT
    } else {
        parent_branch
    };
    format!("{parent_branch}.application_{ordinal}")
}

/// The number of application hops below the root in one descendant branch.
///
/// A nested agent sits at most `MAX_AGENT_TIERS - 1` hops down. A saved
/// pipeline that the deepest agent tier calls sits one hop further, so the
/// deepest admitted branch is `MAX_AGENT_TIERS` (ADR-0041 decision 5). The
/// agent tiers themselves are enforced when the composition is built.
pub(super) fn application_branch_depth(branch: &str) -> Option<usize> {
    let suffix = branch
        .strip_prefix(APPLICATION_BRANCH_ROOT)?
        .strip_prefix('.')?;
    let mut depth = 0;
    for segment in suffix.split('.') {
        let ordinal = segment.strip_prefix("application_")?;
        if ordinal.is_empty() || !ordinal.bytes().all(|byte| byte.is_ascii_digit()) {
            return None;
        }
        depth += 1;
    }
    (depth > 0 && depth <= MAX_AGENT_TIERS).then_some(depth)
}

/// Root application calls that actually started and persisted at least one
/// depth-1 descendant event (`APPLICATION_BRANCH_ROOT.application_<n>`).
/// Held (never-started) sibling `launch_capability` calls have no depth-1
/// descendant events, so resume preparation skips them and `held_parent_calls`
/// re-emits them once after the paused call completes.
pub(super) fn started_root_application_call_ids(events: &[Event]) -> HashSet<&str> {
    events
        .iter()
        .filter(|event| application_branch_depth(&event.branch) == Some(1))
        .filter_map(|event| {
            event
                .provider_metadata
                .get(DESCENDANT_PARENT_CALL_KEY)
                .map(String::as_str)
                .filter(|id| !id.is_empty())
        })
        .collect()
}

fn application_parent_branch(branch: &str) -> Option<&str> {
    let (parent, segment) = branch.rsplit_once('.')?;
    let ordinal = segment.strip_prefix("application_")?;
    (!parent.is_empty() && !ordinal.is_empty() && ordinal.bytes().all(|byte| byte.is_ascii_digit()))
        .then_some(parent)
}

fn insert_resume_decision(
    builders: &mut HashMap<String, ChildApplicationResumeBuilder>,
    leaf_to_root_chain: &[ApplicationCallHop],
    events: &[Event],
    applications: &ApplicationToolPresentationCatalog,
    decision: ResolvedDirectHitlDecision,
) -> Result<(), NativeAgentAssemblyError> {
    let mut current_builders = builders;
    let mut current_catalog = applications.clone();
    let chain_length = leaf_to_root_chain.len();
    for (index, hop) in leaf_to_root_chain.iter().rev().enumerate() {
        let child_catalog = current_catalog
            .child_tools_for_call(&hop.tool_name, &hop.call_id)
            .ok_or_else(invalid_configuration)?;
        let task = application_hop_task(&hop.tool_name, &hop.arguments)?;
        if completed_application_calls(events, &hop.event_id)?.contains_key(&hop.call_id) {
            return Err(invalid_configuration());
        }
        let mut history = vec![Content::new("user").with_text(task)];
        history.extend(application_resume_history(
            events,
            &hop.owned_invocation_id,
        )?);
        let builder = current_builders
            .entry(hop.call_id.clone())
            .or_insert_with(|| ChildApplicationResumeBuilder {
                batch_event_id: hop.event_id.clone(),
                tool_name: hop.tool_name.clone(),
                arguments: hop.arguments.clone(),
                ordinal: hop.ordinal,
                owned_invocation_id: hop.owned_invocation_id.clone(),
                history: history.clone(),
                decision: None,
                children: HashMap::new(),
                pipeline: None,
                pipeline_descendants: None,
                pipeline_static: None,
                pipeline_fanout_wake: None,
                pipeline_boundary_event_id: None,
                retained: None,
                retained_pipeline: None,
            });
        if builder.batch_event_id != hop.event_id
            || builder.tool_name != hop.tool_name
            || builder.arguments != hop.arguments
            || builder.ordinal != hop.ordinal
            || builder.owned_invocation_id != hop.owned_invocation_id
        {
            return Err(invalid_configuration());
        }
        if index + 1 == chain_length {
            // ADR-0045 A1.6 (C0): the one pause-kind match of the resume
            // (`NestedPauseKind`); C1 adds the external condition there.
            let leaf_is_admitted = current_catalog
                .nested_guards_for_call(&hop.tool_name, &hop.call_id)
                .is_some_and(|guards| {
                    super::events::NestedPauseKind::of_decision(&decision)
                        .admitted_by(&guards, decision.tool_name())
                });
            if !leaf_is_admitted
                || builder.pipeline.is_some()
                || builder.pipeline_descendants.is_some()
                || builder.pipeline_static.is_some()
                || builder.pipeline_fanout_wake.is_some()
                || builder.retained.is_some()
                || builder.retained_pipeline.is_some()
                || builder.decision.replace(decision).is_some()
                || !builder.children.is_empty()
            {
                return Err(unsupported_capability());
            }
            return Ok(());
        }
        if builder.decision.is_some()
            || builder.pipeline.is_some()
            || builder.pipeline_descendants.is_some()
            || builder.pipeline_static.is_some()
            || builder.pipeline_fanout_wake.is_some()
            || builder.retained.is_some()
            || builder.retained_pipeline.is_some()
        {
            return Err(unsupported_capability());
        }
        current_builders = &mut builder.children;
        current_catalog = child_catalog;
    }
    Err(invalid_configuration())
}

/// Build the resume of one paused child PIPELINE (#973).
///
/// A pipeline the ROOT agent calls is one hop. A pipeline a nested saved agent
/// calls (ADR-0041 decision 5) sits one more agent hop down for each agent
/// tier: the branch-walked chain proves each hop, every agent above the
/// pipeline replays its own call, and the pipeline re-enters its checkpoint
/// once, at its own level. The agent tiers and the run's delegation depth
/// bound the chain.
/// Returns the id of the event carrying the root's tool call, which is what
/// scopes the completeness check.
fn insert_pipeline_resume(
    builders: &mut HashMap<String, ChildApplicationResumeBuilder>,
    events: &[Event],
    applications: &ApplicationToolPresentationCatalog,
    submitted_interrupt_ids: &mut HashSet<String>,
    decision: ResolvedDirectHitlDecision,
) -> Result<String, NativeAgentAssemblyError> {
    let route = decision
        .application_route()
        .ok_or_else(invalid_configuration)?
        .clone();
    // The depth is read from the branch the child's own events carry.
    let depth = application_branch_depth(route.branch()).ok_or_else(unsupported_capability)?;
    if !submitted_interrupt_ids.insert(decision.interrupt_id().to_owned()) {
        return Err(unsupported_capability());
    }
    if depth > 1 {
        return insert_nested_pipeline_resume(builders, events, applications, decision);
    }
    let (event, call, ordinal) = exact_application_call(
        events,
        route.container_invocation_id(),
        route.parent_call_id(),
    )?;
    if event
        .provider_metadata
        .contains_key(DESCENDANT_CONTAINER_INVOCATION_KEY)
        || event
            .provider_metadata
            .contains_key(DESCENDANT_PARENT_CALL_KEY)
        || event
            .provider_metadata
            .contains_key(DESCENDANT_CHECKPOINT_THREAD_KEY)
    {
        let Some(descendant_thread) = event
            .provider_metadata
            .get(DESCENDANT_CHECKPOINT_THREAD_KEY)
        else {
            return Err(unsupported_capability());
        };
        let Some(hops) =
            crate::agents::graph::tool_pipeline_threads::proved_durable_tool_thread_chain(event)
                .ok()
                .flatten()
        else {
            return Err(unsupported_capability());
        };
        let Some(innermost) = hops.last() else {
            return Err(unsupported_capability());
        };
        if descendant_thread != &innermost.thread_id
            && !descendant_thread.starts_with(&format!("{}/", innermost.thread_id))
        {
            return Err(unsupported_capability());
        }
    }
    let root_event_id = original_application_batch_id(event)?;
    let ordinal = application_replay_ordinal(event, route.parent_call_id())?.unwrap_or(ordinal);
    if completed_application_calls(events, &root_event_id)?.contains_key(route.parent_call_id()) {
        return Err(invalid_configuration());
    }
    let tool_name = call.name.to_owned();
    let arguments = call.args.clone();
    let pipeline = decision
        .into_pipeline_resume()
        .ok_or_else(invalid_configuration)?;
    let builder = builders
        .entry(route.parent_call_id().to_owned())
        .or_insert_with(|| ChildApplicationResumeBuilder {
            batch_event_id: root_event_id.clone(),
            tool_name,
            arguments,
            ordinal,
            owned_invocation_id: String::new(),
            history: Vec::new(),
            decision: None,
            children: HashMap::new(),
            pipeline: None,
            pipeline_descendants: None,
            pipeline_static: None,
            pipeline_fanout_wake: None,
            pipeline_boundary_event_id: None,
            retained: None,
            retained_pipeline: None,
        });
    if builder.decision.is_some()
        || !builder.children.is_empty()
        || builder.pipeline_descendants.is_some()
        || builder.pipeline_static.is_some()
        || builder.pipeline_fanout_wake.is_some()
        || builder.retained.is_some()
        || builder.retained_pipeline.is_some()
        || builder.pipeline.replace(pipeline).is_some()
    {
        return Err(unsupported_capability());
    }
    Ok(root_event_id)
}

/// The resume of a pipeline a NESTED saved agent called (ADR-0041 decision 5).
///
/// The chain runs from the pipeline's own call up to the root's call. Each
/// agent hop above the pipeline gets the builder that replays its call with
/// its own history; the pipeline hop gets the checkpoint. A hop that already
/// holds another kind of continuation refuses the decision.
fn insert_nested_pipeline_resume(
    builders: &mut HashMap<String, ChildApplicationResumeBuilder>,
    events: &[Event],
    applications: &ApplicationToolPresentationCatalog,
    decision: ResolvedDirectHitlDecision,
) -> Result<String, NativeAgentAssemblyError> {
    let chain = application_call_chain(events, &decision)?;
    let root_event_id = chain
        .last()
        .map(|hop| hop.event_id.clone())
        .ok_or_else(invalid_configuration)?;
    let pipeline = decision
        .into_pipeline_resume()
        .ok_or_else(invalid_configuration)?;
    let mut current = builders;
    let mut catalog = applications.clone();
    for (index, hop) in chain.iter().rev().enumerate() {
        let child_catalog = catalog
            .child_tools_for_call(&hop.tool_name, &hop.call_id)
            .ok_or_else(invalid_configuration)?;
        if completed_application_calls(events, &hop.event_id)?.contains_key(&hop.call_id) {
            return Err(invalid_configuration());
        }
        let is_pipeline = index + 1 == chain.len();
        let history = if is_pipeline {
            Vec::new()
        } else {
            let task = application_hop_task(&hop.tool_name, &hop.arguments)?;
            let mut history = vec![Content::new("user").with_text(task)];
            history.extend(application_resume_history(
                events,
                &hop.owned_invocation_id,
            )?);
            history
        };
        let builder = pipeline_boundary_builder(current, hop, history)?;
        if builder.decision.is_some()
            || builder.pipeline.is_some()
            || builder.pipeline_descendants.is_some()
            || builder.pipeline_static.is_some()
            || builder.pipeline_fanout_wake.is_some()
            || builder.retained.is_some()
            || builder.retained_pipeline.is_some()
        {
            return Err(unsupported_capability());
        }
        if is_pipeline {
            if !builder.children.is_empty() {
                return Err(unsupported_capability());
            }
            builder.pipeline = Some(pipeline);
            return Ok(root_event_id);
        }
        current = &mut builder.children;
        catalog = child_catalog;
    }
    Err(invalid_configuration())
}

pub(super) fn application_task(arguments: &Value) -> Result<&str, NativeAgentAssemblyError> {
    arguments
        .as_object()
        .filter(|object| object.len() == 1)
        .and_then(|object| object.get("task"))
        .and_then(Value::as_str)
        .filter(|task| {
            !task.is_empty() && task.len() <= MAX_APPLICATION_TASK_BYTES && !task.contains('\0')
        })
        .ok_or_else(invalid_configuration)
}

fn json_contains_nul(value: &Value) -> bool {
    match value {
        Value::String(text) => text.contains('\0'),
        Value::Array(items) => items.iter().any(json_contains_nul),
        Value::Object(map) => map
            .iter()
            .any(|(key, item)| key.contains('\0') || json_contains_nul(item)),
        _ => false,
    }
}

/// Validate and format a `launch_capability` child task together with any
/// non-empty `inputs` object, enforcing [`MAX_APPLICATION_TASK_BYTES`] and
/// rejecting NUL bytes before spawn reservation or child execution.
pub(super) fn format_orchestrator_launch_task(
    task: &str,
    inputs: &Map<String, Value>,
) -> Option<String> {
    let task = task.trim();
    if task.is_empty() || task.len() > MAX_APPLICATION_TASK_BYTES || task.contains('\0') {
        return None;
    }
    if inputs.is_empty() {
        return Some(task.to_owned());
    }
    if inputs
        .iter()
        .any(|(key, value)| key.contains('\0') || json_contains_nul(value))
    {
        return None;
    }
    let encoded = serde_json::to_string(inputs).ok()?;
    let combined = format!("{task}\n\nInputs: {encoded}");
    if combined.len() > MAX_APPLICATION_TASK_BYTES || combined.contains('\0') {
        return None;
    }
    Some(combined)
}

/// Extract the child task string from raw `launch_capability` arguments,
/// validating allowed keys and appending any extra `inputs` object as JSON, and
/// for a toolkit the facts it got, marked as data.
pub(super) fn orchestrator_launch_task(
    arguments: &Value,
) -> Result<String, NativeAgentAssemblyError> {
    let object = arguments.as_object().ok_or_else(invalid_configuration)?;
    if object.keys().any(|key| {
        !matches!(
            key.as_str(),
            "kind"
                | "id"
                | "version_id"
                | "task"
                | "inputs"
                | super::orchestrator_toolkit::CONTEXT_KEY
        )
    }) {
        return Err(invalid_configuration());
    }
    let task = object
        .get("task")
        .and_then(Value::as_str)
        .ok_or_else(invalid_configuration)?;
    let empty = Map::new();
    let inputs = match object.get("inputs") {
        Some(Value::Object(map)) => map,
        None | Some(Value::Null) => &empty,
        Some(_) => return Err(invalid_configuration()),
    };
    let task = format_orchestrator_launch_task(task, inputs).ok_or_else(invalid_configuration)?;
    let context = match object.get(super::orchestrator_toolkit::CONTEXT_KEY) {
        None | Some(Value::Null) => return Ok(task),
        Some(Value::String(context)) => context.trim(),
        Some(_) => return Err(invalid_configuration()),
    };
    if object.get("kind").and_then(Value::as_str) != Some(super::orchestrator_toolkit::TOOLKIT_KIND)
        || context.len() > super::orchestrator_toolkit::MAX_CONTEXT_BYTES
        || context.contains('\0')
    {
        return Err(invalid_configuration());
    }
    if context.is_empty() {
        return Ok(task);
    }
    let task = super::orchestrator_toolkit::with_context(&task, context);
    (task.len() <= MAX_APPLICATION_TASK_BYTES)
        .then_some(task)
        .ok_or_else(invalid_configuration)
}

/// The saved transcript of a resumed call (ADR-0058 E1.16): neutralised when
/// a pipeline Agent node started the call before the model-prompt boundary.
fn resumed_history(history: Vec<Content>, pre_boundary: bool) -> Vec<Content> {
    if pre_boundary {
        neutralized_user_turns(history)
    } else {
        history
    }
}

/// The text of every user turn of `history` neutralised: the person's text
/// and node output reach the child model as plain text.
fn neutralized_user_turns(history: Vec<Content>) -> Vec<Content> {
    history
        .into_iter()
        .map(|mut content| {
            if content.role == "user" {
                for part in &mut content.parts {
                    if let Part::Text { text } = part
                        && let std::borrow::Cow::Owned(neutral) =
                            elitea_agent_runtime::untrusted::neutralize(text)
                    {
                        *text = neutral;
                    }
                }
            }
            content
        })
        .collect()
}

pub(super) fn application_hop_task(
    tool_name: &str,
    arguments: &Value,
) -> Result<String, NativeAgentAssemblyError> {
    if tool_name == super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME {
        orchestrator_launch_task(arguments)
    } else {
        application_task_with_variables(arguments).map(ToOwned::to_owned)
    }
}

fn application_task_with_variables(arguments: &Value) -> Result<&str, NativeAgentAssemblyError> {
    let object = arguments.as_object().ok_or_else(invalid_configuration)?;
    if object.len() > 257
        || serde_json::to_vec(arguments)
            .map_err(|_| invalid_configuration())?
            .len()
            > MAX_APPLICATION_TASK_BYTES
    {
        return Err(invalid_configuration());
    }
    object
        .get("task")
        .and_then(Value::as_str)
        .filter(|task| !task.is_empty() && !task.contains('\0'))
        .ok_or_else(invalid_configuration)
}

fn finish_resume_builders(
    builders: HashMap<String, ChildApplicationResumeBuilder>,
) -> Result<HashMap<String, ChildApplicationResume>, NativeAgentAssemblyError> {
    builders
        .into_iter()
        .map(|(call_id, builder)| {
            let action = match (
                builder.decision,
                builder.pipeline,
                builder.children.is_empty(),
                builder.retained,
                builder.pipeline_descendants,
                builder.retained_pipeline,
                builder.pipeline_static,
                builder.pipeline_fanout_wake,
            ) {
                (Some(decision), None, true, None, None, None, None, None) => {
                    ChildApplicationResumeAction::Direct(Box::new(decision))
                }
                (None, Some(pipeline), true, None, None, None, None, None) => {
                    ChildApplicationResumeAction::Pipeline(pipeline)
                }
                (None, None, false, None, None, None, None, None) => {
                    ChildApplicationResumeAction::Nested(finish_resume_builders(builder.children)?)
                }
                (None, None, true, Some(pause), None, None, None, None) => {
                    ChildApplicationResumeAction::Retained(pause)
                }
                (None, None, true, None, Some(resume), None, None, None) => {
                    pipeline_resume_scope_ids(&resume)?;
                    ChildApplicationResumeAction::PipelineDescendants(resume)
                }
                (None, None, true, None, None, Some(pause), None, None) => {
                    pause.validate()?;
                    ChildApplicationResumeAction::RetainedPipeline(pause)
                }
                (None, None, true, None, None, None, Some(request), None) => {
                    ChildApplicationResumeAction::PipelineStatic(request)
                }
                (None, None, true, None, None, None, None, Some((thread_id, interrupt_ids))) => {
                    if !valid_fanout_wake_route_field(&thread_id)
                        || interrupt_ids.is_empty()
                        || interrupt_ids.len() > super::graph::fanout_budget::MAX_OPEN_INTERRUPTS
                        || !interrupt_ids
                            .iter()
                            .all(|id| valid_fanout_wake_route_field(id))
                    {
                        return Err(invalid_configuration());
                    }
                    ChildApplicationResumeAction::PipelineFanoutWake {
                        thread_id,
                        interrupt_ids,
                    }
                }
                _ => return Err(unsupported_capability()),
            };
            Ok((
                call_id,
                ChildApplicationResume {
                    batch_event_id: builder.batch_event_id,
                    tool_name: builder.tool_name,
                    arguments: builder.arguments,
                    ordinal: builder.ordinal,
                    history: builder.history,
                    action,
                    held: Vec::new(),
                },
            ))
        })
        .collect()
}

fn pipeline_descendant_interrupt_ids(
    scopes: &[PipelineApplicationScopeDecisions],
) -> Result<BTreeSet<String>, NativeAgentAssemblyError> {
    if scopes.is_empty() || scopes.len() > MAX_PIPELINE_APPLICATION_SCOPE_DECISIONS {
        return Err(invalid_configuration());
    }
    let mut ids = BTreeSet::new();
    for scope in scopes {
        if scope.decisions.is_empty()
            || scope.decisions.len() > MAX_PIPELINE_APPLICATION_SCOPE_DECISIONS
        {
            return Err(invalid_configuration());
        }
        for decision in &scope.decisions {
            if !ids.insert(decision.interrupt_id().to_owned()) {
                return Err(invalid_configuration());
            }
            if ids.len() > MAX_PIPELINE_APPLICATION_SCOPE_DECISIONS {
                return Err(resource_exhausted());
            }
        }
    }
    Ok(ids)
}

fn pipeline_resume_scope_ids(
    resume: &PreparedPipelineToolResume,
) -> Result<BTreeSet<String>, NativeAgentAssemblyError> {
    if resume.static_scopes.is_empty() {
        return pipeline_descendant_interrupt_ids(&resume.scopes);
    }
    if !resume.scopes.is_empty()
        || resume.static_scopes.len() > MAX_PIPELINE_APPLICATION_SCOPE_DECISIONS
    {
        return Err(invalid_configuration());
    }
    let mut ids = BTreeSet::new();
    for scope in &resume.static_scopes {
        if scope.decisions.is_empty() {
            return Err(invalid_configuration());
        }
        for decision in &scope.decisions {
            if !ids.insert(decision.pause_id().to_owned())
                || ids.len() > MAX_PIPELINE_APPLICATION_SCOPE_DECISIONS
            {
                return Err(invalid_configuration());
            }
        }
    }
    Ok(ids)
}

fn resume_interrupt_ids(
    resumes: &HashMap<String, ChildApplicationResume>,
) -> Result<HashSet<String>, NativeAgentAssemblyError> {
    fn collect(
        resumes: &HashMap<String, ChildApplicationResume>,
        interrupt_ids: &mut HashSet<String>,
    ) -> Result<(), NativeAgentAssemblyError> {
        for resume in resumes.values() {
            match &resume.action {
                ChildApplicationResumeAction::Retained(_)
                | ChildApplicationResumeAction::RetainedPipeline(_) => {}
                ChildApplicationResumeAction::Direct(decision) => {
                    if !interrupt_ids.insert(decision.interrupt_id().to_owned()) {
                        return Err(invalid_configuration());
                    }
                }
                ChildApplicationResumeAction::Nested(children) => {
                    collect(children, interrupt_ids)?;
                }
                ChildApplicationResumeAction::PipelineStatic(resume) => {
                    if !interrupt_ids.insert(resume.pause_id().to_owned()) {
                        return Err(invalid_configuration());
                    }
                }
                ChildApplicationResumeAction::Pipeline(resume) => {
                    if !interrupt_ids.insert(resume.interrupt_id().to_owned()) {
                        return Err(invalid_configuration());
                    }
                }
                ChildApplicationResumeAction::PipelineDescendants(resume) => {
                    for interrupt_id in pipeline_resume_scope_ids(resume)? {
                        if !interrupt_ids.insert(interrupt_id) {
                            return Err(invalid_configuration());
                        }
                    }
                }
                ChildApplicationResumeAction::PipelineFanoutWake {
                    interrupt_ids: wake_ids,
                    ..
                } => {
                    if wake_ids.is_empty()
                        || wake_ids.len() > super::graph::fanout_budget::MAX_OPEN_INTERRUPTS
                    {
                        return Err(invalid_configuration());
                    }
                    for interrupt_id in wake_ids {
                        if !interrupt_ids.insert(interrupt_id.clone()) {
                            return Err(invalid_configuration());
                        }
                    }
                }
            }
        }
        Ok(())
    }

    let mut interrupt_ids = HashSet::new();
    collect(resumes, &mut interrupt_ids)?;
    if interrupt_ids.is_empty() {
        return Err(invalid_configuration());
    }
    Ok(interrupt_ids)
}

/// One typed value of a replayed model response's provider metadata: the live
/// response's and ADK's serialized copy must agree.
fn replay_metadata<T: serde::de::DeserializeOwned + PartialEq>(
    event: &Event,
    key: &str,
) -> Result<Option<T>, NativeAgentAssemblyError> {
    let live = event
        .llm_response
        .provider_metadata
        .as_ref()
        .and_then(|metadata| metadata.get(key));
    let encoded = event
        .provider_metadata
        .get(ADK_LLM_RESPONSE_METADATA_KEY)
        .map(|encoded| {
            serde_json::from_str::<LlmResponse>(encoded).map_err(|_| invalid_configuration())
        })
        .transpose()?;
    let serialized = encoded
        .as_ref()
        .and_then(|response| response.provider_metadata.as_ref())
        .and_then(|metadata| metadata.get(key));
    let decode = |raw: Option<&Value>| {
        raw.map(|raw| serde_json::from_value::<T>(raw.clone()).map_err(|_| invalid_configuration()))
            .transpose()
    };
    match (decode(live)?, decode(serialized)?) {
        (Some(live), Some(serialized)) if live != serialized => Err(invalid_configuration()),
        (Some(value), _) | (_, Some(value)) => Ok(Some(value)),
        (None, None) => Ok(None),
    }
}

/// The execution whose root continuation emitted this replay batch, if stamped.
fn replay_owner(
    event: &Event,
) -> Result<Option<super::dispatch_journal::DispatchOwner>, NativeAgentAssemblyError> {
    replay_metadata(event, APPLICATION_REPLAY_OWNER_KEY)
}

fn replay_batch(event: &Event) -> Result<Option<ApplicationReplayBatch>, NativeAgentAssemblyError> {
    let Some(batch) =
        replay_metadata::<ApplicationReplayBatch>(event, APPLICATION_REPLAY_BATCH_KEY)?
    else {
        return Ok(None);
    };
    if batch.event_id.is_empty()
        || batch.event_id.len() > 512
        || batch.interrupt_ids.is_empty()
        || batch.interrupt_ids.len() > 16
    {
        return Err(invalid_configuration());
    }
    if (batch.call_ordinals.is_empty() && batch.held_ordinals.is_empty())
        || batch.call_ordinals.len() > MAX_PARALLEL_APPLICATION_CALLS
        || batch
            .call_ordinals
            .values()
            .any(|ordinal| *ordinal == 0 || *ordinal > 16)
        || batch
            .call_ordinals
            .values()
            .copied()
            .collect::<HashSet<_>>()
            .len()
            != batch.call_ordinals.len()
    {
        return Err(invalid_configuration());
    }
    if batch.held_ordinals.len() > super::turn_hold::MAX_HELD_CALLS
        || batch.held_ordinals.iter().any(|(call, ordinal)| {
            *ordinal == 0 || *ordinal > 16 || batch.call_ordinals.contains_key(call)
        })
        || batch
            .call_ordinals
            .values()
            .chain(batch.held_ordinals.values())
            .copied()
            .collect::<HashSet<_>>()
            .len()
            != batch.call_ordinals.len() + batch.held_ordinals.len()
    {
        return Err(invalid_configuration());
    }
    Ok(Some(batch))
}

pub(super) fn original_application_batch_id(
    event: &Event,
) -> Result<String, NativeAgentAssemblyError> {
    if let Some(batch) = replay_batch(event)? {
        return Ok(batch.event_id);
    }
    match replay_metadata::<String>(event, DURABLE_REPLAY_BATCH_KEY)? {
        Some(batch) if !valid_batch_event_id(&batch) => Err(invalid_configuration()),
        Some(batch) => Ok(batch),
        None => Ok(event.id.clone()),
    }
}

pub(super) fn application_replay_ordinal(
    event: &Event,
    call_id: &str,
) -> Result<Option<usize>, NativeAgentAssemblyError> {
    let Some(batch) = replay_batch(event)? else {
        return Ok(None);
    };
    batch
        .call_ordinals
        .get(call_id)
        .or_else(|| batch.held_ordinals.get(call_id))
        .copied()
        .map(Some)
        .ok_or_else(invalid_configuration)
}

fn application_replay_batch(
    resumes: &HashMap<String, ChildApplicationResume>,
    interrupt_ids: &HashSet<String>,
) -> Result<ApplicationReplayBatch, NativeAgentAssemblyError> {
    let event_id = resumes
        .values()
        .next()
        .ok_or_else(invalid_configuration)?
        .batch_event_id
        .clone();
    if resumes
        .values()
        .any(|resume| resume.batch_event_id != event_id)
    {
        return Err(unsupported_capability());
    }
    Ok(ApplicationReplayBatch {
        event_id,
        interrupt_ids: interrupt_ids.iter().cloned().collect(),
        call_ordinals: resumes
            .iter()
            .map(|(id, resume)| (id.clone(), resume.ordinal))
            .collect(),
        held_ordinals: BTreeMap::new(),
    })
}

/// Recover results only from the original invocation or an exact, typed replay of its batch.
fn completed_application_calls(
    events: &[Event],
    batch_event_id: &str,
) -> Result<HashMap<String, Value>, NativeAgentAssemblyError> {
    let original = events
        .iter()
        .find(|event| event.id == batch_event_id)
        .ok_or_else(invalid_configuration)?;
    let calls = original.tool_calls();
    let mut invocations = HashSet::from([original.invocation_id.clone()]);
    for event in events {
        if replay_batch(event)?.is_some_and(|batch| batch.event_id == batch_event_id) {
            if event.tool_calls().iter().any(|replayed| {
                !calls.iter().any(|call| {
                    replayed.call_id == call.call_id
                        && replayed.name == call.name
                        && replayed.args == call.args
                })
            }) {
                return Err(invalid_configuration());
            }
            invocations.insert(event.invocation_id.clone());
        }
    }
    let mut results = HashMap::new();
    for event in events
        .iter()
        .filter(|event| invocations.contains(&event.invocation_id))
    {
        for result in event.tool_results() {
            let Some(call_id) = result.call_id else {
                continue;
            };
            if calls
                .iter()
                .any(|call| call.call_id == Some(call_id) && call.name == result.name)
                && (is_nested_interrupt_result(result.response)
                    || results
                        .insert(call_id.to_owned(), result.response.clone())
                        .is_some())
            {
                return Err(invalid_configuration());
            }
        }
    }
    Ok(results)
}

fn application_resume_history(
    events: &[Event],
    owned_invocation_id: &str,
) -> Result<Vec<Content>, NativeAgentAssemblyError> {
    // Direct child resumes get a new invocation ID. Join their histories only
    // through the same original parent call, never through a shared tool name.
    let mut child_routes = HashMap::new();
    for event in events {
        if !event
            .provider_metadata
            .contains_key(DESCENDANT_CONTAINER_INVOCATION_KEY)
        {
            continue;
        }
        let (container, parent) =
            persisted_parent_route(event)?.ok_or_else(invalid_configuration)?;
        let (call_event, _, _) = exact_application_call(events, &container, &parent)?;
        let route = (original_application_batch_id(call_event)?, parent);
        if let Some(previous) = child_routes.insert(event.invocation_id.clone(), route.clone())
            && previous != route
        {
            return Err(ambiguous_child_invocation());
        }
    }
    let mut invocations = HashSet::from([owned_invocation_id.to_owned()]);
    for _ in 0..MAX_APPLICATION_HOPS {
        let mut changed = false;
        let routes: HashSet<_> = invocations
            .iter()
            .filter_map(|invocation| child_routes.get(invocation))
            .cloned()
            .collect();
        for (invocation, route) in &child_routes {
            if routes.contains(route) {
                changed |= invocations.insert(invocation.clone());
            }
        }
        for event in events {
            let Some(batch) = replay_batch(event)? else {
                continue;
            };
            let original = events
                .iter()
                .find(|candidate| candidate.id == batch.event_id)
                .ok_or_else(invalid_configuration)?;
            if invocations.contains(&original.invocation_id)
                || invocations.contains(&event.invocation_id)
            {
                changed |= invocations.insert(original.invocation_id.clone());
                changed |= invocations.insert(event.invocation_id.clone());
            }
        }
        if !changed {
            return Ok(events
                .iter()
                .filter(|event| invocations.contains(&event.invocation_id))
                .filter_map(|event| event.content().cloned())
                .collect());
        }
    }
    Err(resource_exhausted())
}

fn ensure_submitted_unconsumed(
    events: &[Event],
    root_event_id: &str,
    submitted: &HashSet<String>,
) -> Result<(), NativeAgentAssemblyError> {
    let mut consumed = HashSet::new();
    for event in events {
        if let Some(batch) = replay_batch(event)?
            && batch.event_id == root_event_id
        {
            consumed.extend(batch.interrupt_ids);
        }
    }
    if !submitted.is_disjoint(&consumed) {
        return Err(invalid_configuration());
    }
    Ok(())
}

#[allow(clippy::too_many_lines)] // Keep original batch lineage, retained siblings, and transient projection in one ordered path.
fn retain_pending_nested_decisions(
    events: &[Event],
    root_event_id: &str,
    submitted: &HashSet<String>,
    builders: &mut HashMap<String, ChildApplicationResumeBuilder>,
    applications: &ApplicationToolPresentationCatalog,
) -> Result<(), NativeAgentAssemblyError> {
    let mut consumed = HashSet::new();
    for event in events {
        if let Some(batch) = replay_batch(event)?
            && batch.event_id == root_event_id
        {
            consumed.extend(batch.interrupt_ids);
        }
    }
    if !submitted.is_disjoint(&consumed) {
        return Err(invalid_configuration());
    }
    let mut pending = HashSet::new();
    let mut retained_pipelines = HashMap::new();
    for event in events {
        if event.actions.tool_confirmation.is_none() && pipeline_application_pending_event(event)? {
            continue;
        }
        if (event.actions.tool_confirmation.is_some()
            || (event
                .provider_metadata
                .contains_key(super::application_pipeline::BOUNDARY_LEDGER_KEY)
                && static_pipeline_tool_pause(event)?.is_some()))
            && scoped_pipeline_pending_candidate(
                events,
                event,
                root_event_id,
                &consumed,
                &mut pending,
                builders,
                &mut retained_pipelines,
            )?
        {
            continue;
        }
        let (interrupt_id, chain, pause_events) = if event.actions.tool_confirmation.is_some() {
            let Some((container, parent)) = persisted_parent_route(event)? else {
                continue;
            };
            let chain = application_call_chain_from(
                events,
                &event.invocation_id,
                &container,
                &parent,
                &event.branch,
            )?;
            let (interrupt_id, pause_events) = ordinary_pause_events(events, event)?;
            (interrupt_id, chain, pause_events)
        } else if let Some(pause) = static_pipeline_tool_pause(event)? {
            let (original, _, _) = exact_application_call(
                events,
                &pause.container_invocation_id,
                &pause.parent_call_id,
            )?;
            pause.matches_original_call(original)?;
            let chain = application_call_chain_from(
                events,
                &event.invocation_id,
                &pause.container_invocation_id,
                &pause.parent_call_id,
                &event.branch,
            )?;
            (pause.pause_id, chain, vec![event.clone()])
        } else if let Some(pause) =
            pipeline_pause_identity(event).map_err(|_| invalid_configuration())?
        {
            // A pipeline a nested saved agent called (ADR-0041 decision 5):
            // the chain names every agent hop above it.
            if application_branch_depth(&event.branch).is_some_and(|depth| depth > 1) {
                let chain = application_call_chain_from(
                    events,
                    &event.invocation_id,
                    &pause.container_invocation_id,
                    &pause.parent_call_id,
                    &event.branch,
                )?;
                (pause.interrupt_id, chain, vec![event.clone()])
            } else {
                let (call_event, call, ordinal) = exact_application_call(
                    events,
                    &pause.container_invocation_id,
                    &pause.parent_call_id,
                )?;
                let chain = vec![ApplicationCallHop {
                    event_id: original_application_batch_id(call_event)?,
                    ordinal: application_replay_ordinal(call_event, &pause.parent_call_id)?
                        .unwrap_or(ordinal),
                    call_id: pause.parent_call_id,
                    tool_name: call.name.to_owned(),
                    arguments: call.args.clone(),
                    owned_invocation_id: event.invocation_id.clone(),
                }];
                (pause.interrupt_id, chain, vec![event.clone()])
            }
        } else {
            continue;
        };
        if consumed.contains(&interrupt_id)
            || chain.last().is_none_or(|hop| hop.event_id != root_event_id)
        {
            continue;
        }
        let mut completed = false;
        for hop in &chain {
            completed |=
                completed_application_calls(events, &hop.event_id)?.contains_key(&hop.call_id);
        }
        if completed {
            continue;
        }
        if !pending.insert(interrupt_id.clone()) {
            return Err(invalid_configuration());
        }
        if !submitted.contains(&interrupt_id) {
            insert_retained_pause(
                builders,
                &chain,
                events,
                applications,
                interrupt_id,
                pause_events,
            )?;
        }
    }
    if !submitted.is_subset(&pending) {
        return Err(invalid_configuration());
    }
    for candidate in retained_pipelines.into_values() {
        insert_retained_pipeline_candidate(builders, events, applications, &candidate)?;
    }
    Ok(())
}

struct RetainedPipelineCandidate {
    chain: Vec<ApplicationCallHop>,
    boundary: PipelineApplicationBoundary,
    interrupt_ids: BTreeSet<String>,
}

/// Recognize exact scoped pending IDs without replaying the saved graph as a model.
fn scoped_pipeline_pending_candidate(
    events: &[Event],
    event: &Event,
    root_event_id: &str,
    consumed: &HashSet<String>,
    pending: &mut HashSet<String>,
    builders: &HashMap<String, ChildApplicationResumeBuilder>,
    retained: &mut HashMap<(String, String), RetainedPipelineCandidate>,
) -> Result<bool, NativeAgentAssemblyError> {
    let interrupt_id = if let Some(pause) = static_pipeline_tool_pause(event)? {
        pause.pause_id
    } else {
        let request = event
            .actions
            .tool_confirmation
            .as_ref()
            .ok_or_else(invalid_configuration)?;
        let call = request
            .function_call_id
            .as_deref()
            .ok_or_else(invalid_configuration)?;
        sensitive_call_identity(
            &event.invocation_id,
            call,
            &request.tool_name,
            &request.args,
        )
        .map_err(|_| invalid_configuration())?
        .0
    };
    if consumed.contains(&interrupt_id) {
        return Ok(true);
    }
    let Some(boundary) = pipeline_application_boundary(events, event)? else {
        return Ok(false);
    };
    let chain = pipeline_boundary_call_chain(events, &boundary)?;
    if chain.last().is_none_or(|hop| hop.event_id != root_event_id) {
        return Ok(true);
    }
    for hop in &chain {
        if completed_application_calls(events, &hop.event_id)?.contains_key(&hop.call_id) {
            return Ok(true);
        }
    }
    if !pending.insert(interrupt_id.clone()) {
        return Err(invalid_configuration());
    }
    let mut current = builders;
    let mut selected = None;
    for hop in chain.iter().rev() {
        let Some(builder) = current.get(&hop.call_id) else {
            selected = None;
            break;
        };
        if builder.batch_event_id != hop.event_id
            || builder.tool_name != hop.tool_name
            || builder.arguments != hop.arguments
            || builder.ordinal != hop.ordinal
        {
            return Err(invalid_configuration());
        }
        selected = Some(builder);
        current = &builder.children;
    }
    if let Some(builder) = selected {
        if builder.pipeline_descendants.is_none()
            || builder.pipeline_boundary_event_id.as_deref()
                != Some(boundary.pending_event.id.as_str())
        {
            return Err(unsupported_capability());
        }
        // The selected pipeline's scope coordinator retains untouched local ordinary children.
        return Ok(true);
    }
    retain_pipeline_candidate(retained, chain, boundary, interrupt_id)?;
    Ok(true)
}

fn retain_pipeline_candidate(
    retained: &mut HashMap<(String, String), RetainedPipelineCandidate>,
    chain: Vec<ApplicationCallHop>,
    boundary: PipelineApplicationBoundary,
    interrupt_id: String,
) -> Result<(), NativeAgentAssemblyError> {
    let pipeline = chain.first().ok_or_else(invalid_configuration)?;
    let key = (pipeline.event_id.clone(), pipeline.call_id.clone());
    if let Some(candidate) = retained.get_mut(&key) {
        if candidate.boundary.pending_event.id != boundary.pending_event.id
            || candidate.boundary.checkpoint_thread_id != boundary.checkpoint_thread_id
            || candidate.chain.len() != chain.len()
            || candidate.chain.iter().zip(&chain).any(|(left, right)| {
                left.event_id != right.event_id
                    || left.call_id != right.call_id
                    || left.ordinal != right.ordinal
                    || left.arguments != right.arguments
                    || left.tool_name != right.tool_name
            })
            || !candidate.interrupt_ids.insert(interrupt_id)
        {
            return Err(invalid_configuration());
        }
        if candidate.interrupt_ids.len() > MAX_PIPELINE_APPLICATION_SCOPE_DECISIONS {
            return Err(resource_exhausted());
        }
    } else {
        retained.insert(
            key,
            RetainedPipelineCandidate {
                chain,
                boundary,
                interrupt_ids: BTreeSet::from([interrupt_id]),
            },
        );
    }
    Ok(())
}

fn retained_pipeline_pause(
    events: &[Event],
    candidate: &RetainedPipelineCandidate,
) -> Result<RetainedPipelinePause, NativeAgentAssemblyError> {
    let pipeline = candidate.chain.first().ok_or_else(invalid_configuration)?;
    let (original_call, batch_event_id, ordinal) =
        pipeline_boundary_original_call(events, &candidate.boundary)?;
    if batch_event_id != pipeline.event_id || ordinal != pipeline.ordinal {
        return Err(invalid_configuration());
    }
    let projection = retained_pipeline_application_events(
        events,
        &candidate.boundary,
        &candidate.interrupt_ids,
    )?;
    let pause = RetainedPipelinePause {
        schema: APPLICATION_RETAINED_PIPELINE_KEY.to_owned(),
        batch_event_id,
        ordinal,
        parent_call_id: pipeline.call_id.clone(),
        tool_name: pipeline.tool_name.clone(),
        arguments_digest: application_arguments_digest(&pipeline.arguments)?,
        checkpoint_thread_id: candidate.boundary.checkpoint_thread_id.clone(),
        interrupt_ids: candidate.interrupt_ids.clone(),
        original_call,
        events: projection,
    };
    pause.validate()?;
    Ok(pause)
}

fn insert_retained_pipeline_candidate(
    builders: &mut HashMap<String, ChildApplicationResumeBuilder>,
    events: &[Event],
    applications: &ApplicationToolPresentationCatalog,
    candidate: &RetainedPipelineCandidate,
) -> Result<(), NativeAgentAssemblyError> {
    let pause = retained_pipeline_pause(events, candidate)?;
    let mut current = builders;
    let mut catalog = applications.clone();
    for (index, hop) in candidate.chain.iter().rev().enumerate() {
        let child_catalog = catalog
            .child_tools_for_call(&hop.tool_name, &hop.call_id)
            .ok_or_else(invalid_configuration)?;
        let is_pipeline = index + 1 == candidate.chain.len();
        let history = if is_pipeline {
            Vec::new()
        } else {
            let task = application_hop_task(&hop.tool_name, &hop.arguments)?;
            let mut history = vec![Content::new("user").with_text(task)];
            history.extend(application_resume_history(
                events,
                &hop.owned_invocation_id,
            )?);
            history
        };
        let builder = pipeline_boundary_builder(current, hop, history)?;
        if builder.decision.is_some()
            || builder.pipeline.is_some()
            || builder.pipeline_descendants.is_some()
            || builder.pipeline_static.is_some()
            || builder.pipeline_fanout_wake.is_some()
            || builder.retained.is_some()
            || builder.retained_pipeline.is_some()
        {
            return Err(unsupported_capability());
        }
        if is_pipeline {
            if !builder.children.is_empty() {
                return Err(unsupported_capability());
            }
            builder.retained_pipeline = Some(Box::new(pause));
            return Ok(());
        }
        current = &mut builder.children;
        catalog = child_catalog;
    }
    Err(invalid_configuration())
}

/// Retain the original confirmation with its one exact model call.
fn ordinary_pause_events(
    events: &[Event],
    event: &Event,
) -> Result<(String, Vec<Event>), NativeAgentAssemblyError> {
    let request = event
        .actions
        .tool_confirmation
        .as_ref()
        .ok_or_else(invalid_configuration)?;
    let call_id = request
        .function_call_id
        .as_deref()
        .ok_or_else(invalid_configuration)?;
    let (interrupt_id, _) = sensitive_call_identity(
        &event.invocation_id,
        call_id,
        &request.tool_name,
        &request.args,
    )
    .map_err(|_| invalid_configuration())?;
    let mut call_events = events
        .iter()
        .filter(|candidate| candidate.invocation_id == event.invocation_id)
        .filter(|candidate| {
            candidate.tool_calls().iter().any(|call| {
                call.call_id == Some(call_id)
                    && call.name == request.tool_name
                    && call.args == &request.args
            })
        });
    let call_event = call_events.next().ok_or_else(invalid_configuration)?;
    if call_events.next().is_some() {
        return Err(invalid_configuration());
    }
    Ok((interrupt_id, vec![call_event.clone(), event.clone()]))
}

fn insert_retained_pause(
    builders: &mut HashMap<String, ChildApplicationResumeBuilder>,
    chain: &[ApplicationCallHop],
    events: &[Event],
    applications: &ApplicationToolPresentationCatalog,
    interrupt_id: String,
    pause_events: Vec<Event>,
) -> Result<(), NativeAgentAssemblyError> {
    let mut current = builders;
    let mut catalog = applications.clone();
    for (index, hop) in chain.iter().rev().enumerate() {
        let child_catalog = catalog
            .child_tools_for_call(&hop.tool_name, &hop.call_id)
            .ok_or_else(invalid_configuration)?;
        let task = application_hop_task(&hop.tool_name, &hop.arguments)?;
        let is_static_leaf = index + 1 == chain.len()
            && pause_events
                .last()
                .map(static_pipeline_tool_pause)
                .transpose()?
                .flatten()
                .is_some();
        let mut history = if is_static_leaf {
            Vec::new()
        } else {
            vec![Content::new("user").with_text(task)]
        };
        if !is_static_leaf {
            history.extend(application_resume_history(
                events,
                &hop.owned_invocation_id,
            )?);
        }
        let builder =
            current
                .entry(hop.call_id.clone())
                .or_insert_with(|| ChildApplicationResumeBuilder {
                    batch_event_id: hop.event_id.clone(),
                    tool_name: hop.tool_name.clone(),
                    arguments: hop.arguments.clone(),
                    ordinal: hop.ordinal,
                    owned_invocation_id: hop.owned_invocation_id.clone(),
                    history,
                    decision: None,
                    children: HashMap::new(),
                    pipeline: None,
                    pipeline_descendants: None,
                    pipeline_static: None,
                    pipeline_fanout_wake: None,
                    pipeline_boundary_event_id: None,
                    retained: None,
                    retained_pipeline: None,
                });
        if builder.batch_event_id != hop.event_id
            || builder.tool_name != hop.tool_name
            || builder.arguments != hop.arguments
            || builder.ordinal != hop.ordinal
            || builder.owned_invocation_id != hop.owned_invocation_id
        {
            return Err(invalid_configuration());
        }
        if index + 1 == chain.len() {
            if builder.decision.is_some()
                || builder.pipeline.is_some()
                || builder.pipeline_descendants.is_some()
                || builder.pipeline_static.is_some()
                || builder.pipeline_fanout_wake.is_some()
                || builder.retained_pipeline.is_some()
                || !builder.children.is_empty()
                || builder
                    .retained
                    .replace(Box::new(RetainedApplicationPause {
                        interrupt_id,
                        parent_call_id: hop.call_id.clone(),
                        events: pause_events,
                    }))
                    .is_some()
            {
                return Err(unsupported_capability());
            }
            return Ok(());
        }
        if builder.decision.is_some()
            || builder.pipeline.is_some()
            || builder.pipeline_descendants.is_some()
            || builder.pipeline_static.is_some()
            || builder.pipeline_fanout_wake.is_some()
            || builder.retained.is_some()
            || builder.retained_pipeline.is_some()
        {
            return Err(unsupported_capability());
        }
        current = &mut builder.children;
        catalog = child_catalog;
    }
    Err(invalid_configuration())
}

/// Reproject an untouched pause without adding another original confirmation to durable history.
pub(super) fn retained_application_events(
    event: &Event,
) -> Result<Option<Vec<Event>>, NativeAgentAssemblyError> {
    let (encoded, is_pipeline, max_bytes) = if let Some(encoded) = event
        .provider_metadata
        .get(APPLICATION_RETAINED_PIPELINE_KEY)
    {
        (encoded, true, MAX_PIPELINE_TOOL_PENDING_BYTES)
    } else if let Some(encoded) = event.provider_metadata.get(APPLICATION_RETAINED_PAUSE_KEY) {
        (encoded, false, MAX_RETAINED_PAUSE_BYTES)
    } else {
        return Ok(None);
    };
    if encoded.len() > max_bytes
        || event.provider_metadata.len() != 1
        || event.content().is_some()
        || event.actions.tool_confirmation.is_some()
        || event.actions.tool_confirmation_decision.is_some()
        || !event.actions.state_delta.is_empty()
        || !event.actions.artifact_delta.is_empty()
        || event.actions.transfer_to_agent.is_some()
        || event.actions.escalate
    {
        return Err(invalid_configuration());
    }
    if is_pipeline {
        let mut pause: RetainedPipelinePause =
            serde_json::from_str(encoded).map_err(|_| invalid_configuration())?;
        pause.validate()?;
        for retained in &mut pause.events {
            rebind_pipeline_tool_boundary(retained, &event.invocation_id)?;
        }
        return Ok(Some(pause.events));
    }
    let mut pause: RetainedApplicationPause =
        serde_json::from_str(encoded).map_err(|_| invalid_configuration())?;
    if pause.events.is_empty()
        || pause.events.len() > 2
        || pause.parent_call_id.is_empty()
        || pause.parent_call_id.len() > 512
    {
        return Err(invalid_configuration());
    }
    let confirmation = pause.events.last().ok_or_else(invalid_configuration)?;
    let expected = if let Some(request) = &confirmation.actions.tool_confirmation {
        if pause.events.len() != 2 {
            return Err(invalid_configuration());
        }
        let call_id = request
            .function_call_id
            .as_deref()
            .ok_or_else(invalid_configuration)?;
        let call_event = &pause.events[0];
        if call_event.invocation_id != confirmation.invocation_id
            || !call_event.tool_calls().iter().any(|call| {
                call.call_id == Some(call_id)
                    && call.name == request.tool_name
                    && call.args == &request.args
            })
        {
            return Err(invalid_configuration());
        }
        sensitive_call_identity(
            &confirmation.invocation_id,
            call_id,
            &request.tool_name,
            &request.args,
        )
        .map_err(|_| invalid_configuration())?
        .0
    } else {
        if pause.events.len() != 1 {
            return Err(invalid_configuration());
        }
        if let Some(pause) = static_pipeline_tool_pause(confirmation)? {
            pause.pause_id
        } else {
            pipeline_pause_identity(confirmation)
                .map_err(|_| invalid_configuration())?
                .ok_or_else(invalid_configuration)?
                .interrupt_id
        }
    };
    if expected != pause.interrupt_id {
        return Err(invalid_configuration());
    }
    for retained in &mut pause.events {
        let (_, parent) = persisted_parent_route(retained)?.ok_or_else(invalid_configuration)?;
        if parent != pause.parent_call_id {
            return Err(invalid_configuration());
        }
        if static_pipeline_tool_pause(retained)?.is_some() {
            rebind_pipeline_tool_boundary(retained, &event.invocation_id)?;
        } else {
            retained.provider_metadata.insert(
                DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
                event.invocation_id.clone(),
            );
        }
    }
    Ok(Some(pause.events))
}

fn nested_resume_markers(events: &[Event]) -> Result<Vec<Content>, NativeAgentAssemblyError> {
    let mut invocations = HashSet::new();
    for event in events {
        if replay_batch(event)?.is_some() {
            invocations.insert(event.invocation_id.as_str());
        }
    }
    Ok(events
        .iter()
        .filter(|event| {
            event.author == "user" && invocations.contains(event.invocation_id.as_str())
        })
        .filter_map(|event| event.content().cloned())
        .collect())
}

const NESTED_RESUME_PREFIX: &str = "[Elitea nested HITL ";
const NESTED_RESUME_SUFFIX: &str = "] Resume the exact paused saved-agent calls.";

/// Whether `content` is exactly a nested resume marker (`nested_resume_user_content`).
fn is_nested_resume_marker(content: &Content) -> bool {
    let [Part::Text { text }] = content.parts.as_slice() else {
        return false;
    };
    text.strip_prefix(NESTED_RESUME_PREFIX)
        .and_then(|rest| rest.strip_suffix(NESTED_RESUME_SUFFIX))
        .is_some_and(|ids| !ids.is_empty() && !ids.contains(char::is_whitespace))
}

/// The events a dead continuation of decided cards left after it began, read
/// in order. It owns only what it wrote while its children had not moved past
/// the decided message: its resume marker, the root's replayed application call,
/// each child's replayed call (the first call event of that child invocation)
/// and the results of those calls, and content-free recovery bookkeeping.
/// Anything else is an advance, and re-running the continuation would repeat
/// it: a new pause, a nested interrupt result, a child's result reaching the
/// parent (it finished), a child's later model turn (text, or calls after its
/// replayed one), a node's output or state changes.
#[derive(Default)]
pub(crate) struct ContinuationSuffix {
    replayed_children: HashSet<String>,
    /// Parent call ids that started a child (from its forwarded events): their
    /// results mean that child finished.
    child_calls: HashSet<String>,
    /// C0 (#4112): parent calls whose child finished with a recorded result,
    /// and the invocations below them. Their events belong to the suffix: the
    /// next attempt serves the record and never runs the child again.
    finished_calls: BTreeSet<String>,
    finished_invocations: HashSet<String>,
    /// Parent calls the stopped attempt journaled (finished children and held
    /// calls): a root result of only these is that attempt's own; the next
    /// attempt reads it from the session and does not re-emit the call.
    journaled_calls: BTreeSet<String>,
}

impl ContinuationSuffix {
    /// A suffix in which the children of `finished_calls` finished with a
    /// recorded result.
    pub(crate) fn with_finished_calls(
        finished_calls: BTreeSet<String>,
        journaled_calls: BTreeSet<String>,
    ) -> Self {
        Self {
            finished_calls,
            journaled_calls,
            ..Self::default()
        }
    }

    /// Whether `event` is the dead continuation's own (dispatch records are
    /// checked by the caller). `is_marker` names the continuation's marker.
    pub(crate) fn owns(&mut self, event: &Event, is_marker: impl Fn(&Content) -> bool) -> bool {
        if event.actions.tool_confirmation.is_some() {
            return false;
        }
        let below_finished = event
            .provider_metadata
            .get(DESCENDANT_PARENT_CALL_KEY)
            .is_some_and(|call| self.finished_calls.contains(call))
            || event
                .provider_metadata
                .get(DESCENDANT_CONTAINER_INVOCATION_KEY)
                .is_some_and(|container| self.finished_invocations.contains(container));
        if below_finished {
            self.finished_invocations
                .insert(event.invocation_id.clone());
            return true;
        }
        if event.branch == super::events::APPLICATION_BRANCH_ROOT
            && event.actions.state_delta.is_empty()
            && event.llm_response.content.as_ref().is_some_and(|content| {
                !content.parts.is_empty()
                    && content.parts.iter().all(|part| {
                        matches!(
                            part,
                            Part::FunctionResponse { id: Some(call_id), .. }
                                if self.journaled_calls.contains(call_id)
                        )
                    })
            })
        {
            return true;
        }
        // A model-checkpoint record (`elitea-recovery`, always with its state
        // delta) of the dead invocation would stay live for model recovery while
        // the continuation is rebuilt; two recoveries must never act on one
        // continuation, so such a suffix is not a dead one (stale, F).
        if event.author == "elitea-recovery" {
            return false;
        }
        if let Some(parent_call) = event.provider_metadata.get(DESCENDANT_PARENT_CALL_KEY) {
            self.child_calls.insert(parent_call.clone());
        }
        // A child's result at any depth: it finished, so re-running it would
        // repeat its later calls.
        if event.tool_results().iter().any(|result| {
            result
                .call_id
                .is_some_and(|call_id| self.child_calls.contains(call_id))
                || is_nested_interrupt_result(result.response)
        }) {
            return false;
        }
        let Some(content) = event.llm_response.content.as_ref() else {
            // An agent's state-only start (its instruction or planner state).
            return super::instruction_authority::valid_state_delta(&event.actions.state_delta);
        };
        if !event.actions.state_delta.is_empty() || content.parts.is_empty() {
            return false;
        }
        if event.author == "user" {
            return is_marker(content);
        }
        let calls = content
            .parts
            .iter()
            .all(|part| matches!(part, Part::FunctionCall { .. }));
        let results = content
            .parts
            .iter()
            .all(|part| matches!(part, Part::FunctionResponse { .. }));
        if event.branch == super::events::APPLICATION_BRANCH_ROOT {
            // The replayed application call; a result here means a child finished.
            return calls;
        }
        if !is_child_branch(event)
            && !event
                .provider_metadata
                .contains_key(DESCENDANT_CONTAINER_INVOCATION_KEY)
        {
            return false;
        }
        if calls {
            // Only the child's replayed message; a later call is a new model turn.
            return self.replayed_children.insert(event.invocation_id.clone());
        }
        results
    }
}

/// The event rule of a pipeline continuation's suffix (`continuation_pause`).
pub(crate) fn pipeline_continuation_suffix() -> impl FnMut(&Event) -> bool {
    let mut suffix = ContinuationSuffix::default();
    move |event| suffix.owns(event, is_pipeline_resume_marker)
}

/// Whether `content` is a pipeline application continuation's marker.
pub(crate) fn is_pipeline_resume_marker(content: &Content) -> bool {
    is_nested_resume_marker(content)
        || matches!(
            content.parts.as_slice(),
            [Part::Text { text }] if text == super::session::PIPELINE_RESUME_MARKER
        )
}

/// A child's own event (its branch lies below the root application branch).
fn is_child_branch(event: &Event) -> bool {
    event
        .branch
        .strip_prefix(super::events::APPLICATION_BRANCH_ROOT)
        .is_some_and(|rest| rest.starts_with('.'))
}

fn nested_resume_user_content(interrupt_ids: &HashSet<String>) -> Content {
    let mut interrupt_ids = interrupt_ids.iter().map(String::as_str).collect::<Vec<_>>();
    interrupt_ids.sort_unstable();
    Content::new("user").with_text(format!(
        "{NESTED_RESUME_PREFIX}{}{NESTED_RESUME_SUFFIX}",
        interrupt_ids.join(",")
    ))
}

const REPLAY_APPLICATIONS_PENDING: u8 = 0;
const REPLAY_APPLICATIONS_EMITTED: u8 = 1;
const REPLAY_APPLICATIONS_DELEGATING: u8 = 2;

struct ApplicationReplayModel {
    delegate: Arc<dyn Llm>,
    state: AtomicU8,
    calls: Vec<ApplicationReplayCall>,
    batch: ApplicationReplayBatch,
    previous_markers: Vec<Content>,
    replay_marker: Content,
    /// Set for the ROOT batch only (`APPLICATION_REPLAY_OWNER_KEY`).
    owner: Option<super::dispatch_journal::DispatchOwner>,
}

#[async_trait]
impl Llm for ApplicationReplayModel {
    fn name(&self) -> &str {
        self.delegate.name()
    }

    fn schema_adapter(&self) -> &dyn SchemaAdapter {
        self.delegate.schema_adapter()
    }

    fn uses_interactions_api(&self) -> bool {
        self.delegate.uses_interactions_api()
    }

    async fn generate_content(
        &self,
        request: LlmRequest,
        stream_response: bool,
    ) -> adk_rust::Result<LlmResponseStream> {
        match self.state.compare_exchange(
            REPLAY_APPLICATIONS_PENDING,
            REPLAY_APPLICATIONS_EMITTED,
            Ordering::AcqRel,
            Ordering::Acquire,
        ) {
            Ok(_) => {
                self.validate_calls(&request, ApplicationReplayState::Pending)?;
                let parts = self
                    .calls
                    .iter()
                    .map(|call| Part::FunctionCall {
                        name: call.tool_name.clone(),
                        args: call.arguments.clone(),
                        id: Some(call.call_id.clone()),
                        thought_signature: None,
                    })
                    .collect();
                let response = LlmResponse {
                    content: Some(Content {
                        role: "model".to_owned(),
                        parts,
                    }),
                    finish_reason: Some(FinishReason::Stop),
                    turn_complete: true,
                    provider_metadata: Some(match &self.owner {
                        Some(owner) => json!({
                            APPLICATION_REPLAY_BATCH_KEY: self.batch,
                            APPLICATION_REPLAY_OWNER_KEY: owner,
                        }),
                        None => json!({APPLICATION_REPLAY_BATCH_KEY: self.batch}),
                    }),
                    ..LlmResponse::default()
                };
                Ok(Box::pin(stream::once(async move { Ok(response) })))
            }
            Err(REPLAY_APPLICATIONS_EMITTED) => {
                if self
                    .state
                    .compare_exchange(
                        REPLAY_APPLICATIONS_EMITTED,
                        REPLAY_APPLICATIONS_DELEGATING,
                        Ordering::AcqRel,
                        Ordering::Acquire,
                    )
                    .is_ok()
                {
                    self.validate_calls(&request, ApplicationReplayState::Completed)?;
                }
                self.delegate
                    .generate_content(self.model_continuation(request)?, stream_response)
                    .await
            }
            Err(_) => {
                self.delegate
                    .generate_content(self.model_continuation(request)?, stream_response)
                    .await
            }
        }
    }
}

impl ApplicationReplayModel {
    fn model_continuation(&self, mut request: LlmRequest) -> adk_rust::Result<LlmRequest> {
        request.contents.retain(|content| {
            !self
                .previous_markers
                .iter()
                .any(|marker| content.role == marker.role && content.parts == marker.parts)
        });
        super::replay_history::model_continuation(request, &self.replay_marker)
    }

    fn validate_calls(
        &self,
        request: &LlmRequest,
        expected: ApplicationReplayState,
    ) -> adk_rust::Result<()> {
        if self.calls.iter().all(|call| {
            request.tools.contains_key(&call.tool_name)
                && application_replay_state(request, call) == expected
        }) {
            return Ok(());
        }
        Err(application_event_channel_error())
    }
}

#[derive(Clone, Copy, Eq, PartialEq)]
enum ApplicationReplayState {
    Missing,
    Pending,
    Completed,
}

fn application_replay_state(
    request: &LlmRequest,
    expected: &ApplicationReplayCall,
) -> ApplicationReplayState {
    let mut call = None;
    let mut result = None;
    for (position, part) in request
        .contents
        .iter()
        .flat_map(|content| &content.parts)
        .enumerate()
    {
        match part {
            Part::FunctionCall {
                name,
                args,
                id: Some(call_id),
                ..
            } if call_id == &expected.call_id => {
                call = Some((
                    position,
                    name == &expected.tool_name && args == &expected.arguments,
                ));
            }
            Part::FunctionResponse {
                function_response,
                id: Some(call_id),
                ..
            } if call_id == &expected.call_id => {
                result = Some((position, function_response.name == expected.tool_name));
            }
            _ => {}
        }
    }
    let Some((call_position, true)) = call else {
        return ApplicationReplayState::Missing;
    };
    match result {
        Some((result_position, true)) if result_position > call_position => {
            ApplicationReplayState::Completed
        }
        Some((result_position, _)) if result_position > call_position => {
            ApplicationReplayState::Missing
        }
        _ => ApplicationReplayState::Pending,
    }
}

/// Configuration passed only by `RuntimeLaunchCapabilityRunner` when
/// materializing a dynamically launched Orchestrator capability.
#[derive(Clone)]
pub(super) struct OrchestratorLaunchChildConfig {
    pub(super) tool_name: String,
    pub(super) pipeline_binding:
        Option<super::application_pipeline::OrchestratorPipelineLaunchBinding>,
}

pub(crate) struct ApplicationToolDependencies<'a> {
    code: Option<Arc<dyn super::graph::CodeSandboxRuntime>>,
    pub(crate) model_facade: Arc<ModelFacade>,
    pub(crate) policy: Arc<ToolAdmissionPolicy>,
    pub(crate) mcp_connector: Arc<dyn McpConnector>,
    mcp_tokens: &'a Map<String, Value>,
    event_sender: Option<ApplicationEventSender>,
    resume: Option<ApplicationResumeCoordinator>,
    model_scopes: Option<ModelScopeSessions>,
    /// #973: the CONVERSATION thread a saved pipeline child namespaces its own
    /// checkpoint thread under. A caller that does not supply one gets no
    /// pipeline children — the pipeline PARENT is exactly that caller, because
    /// it owns its pipeline participants itself through its graph.
    conversation_thread_id: Option<String>,
    /// FU-358: lends a claim-fenced node-recovery journal scoped to one
    /// non-member call of any saved pipeline offered as an agent's tool.
    pipeline_tool_journals:
        Option<Arc<dyn super::graph::node_recovery_runtime::PipelineToolJournalAuthority>>,
    /// FU-353 D4(a)/D6(a): plain pinned claim-bound artifact authority (no
    /// Office/Web/Browser hosts) for delegated `artifact` toolkits.
    artifacts: Option<ArtifactToolAuthority>,
    /// FU-353 D6(a): claim-bound index/memory toolkit authority lent to nested
    /// agents and nested saved pipelines.
    index_tools: Result<IndexToolAuthority, IndexToolsWithheld>,
    /// FU-353 D1(a): conversation attachment library + monotonic caller ceiling.
    attachment_library: Option<Arc<super::attachment_tools::AttachmentLibrary>>,
    caller_attachments_enabled: bool,
    /// FU-353 D2(a1): claim-bound agent memory authority (re-targeted per child).
    agent_memory: Option<super::agent_memory_tools::AgentMemoryAuthority>,
    /// SEC-5B2-03: parent run execution deadline lent to saved child pipelines.
    execution_deadline: Option<tokio::time::Instant>,
    /// 5d-3: claim-scoped HTTP action executor lent to saved child pipelines and tools.
    http_executor: Option<Arc<dyn super::graph::http_action_runtime::PipelineHttpActionExecutor>>,
    /// 5e-4: shared per-execution DB action executor lent to saved child pipelines and tools.
    db_executor: Option<Arc<dyn super::graph::db_action_runtime::PipelineDbActionExecutor>>,
    /// 5e-4: claim-fenced DB session journal lent to saved child pipelines and tools.
    db_session_journal: Option<Arc<dyn super::graph::db_action_runtime::DbSessionJournal>>,
    /// 5d-3: claim-scoped saved-child scope registrar lent to saved child pipelines and tools.
    saved_child_registrar:
        Option<Arc<dyn super::pipeline::saved_child_scope_provider::SavedChildScopeRegistrar>>,
    steering_lease: Option<Arc<dyn crate::state::StateWriterLease>>,
    root_tool_pipelines: Option<RootToolPipelineBinding>,
    orchestrator_launch: Option<OrchestratorLaunchChildConfig>,
    materialization: ApplicationMaterializationPath,
}

impl<'a> ApplicationToolDependencies<'a> {
    /// The shared record of this build: what was left out of it is read there
    /// after the build.
    pub(super) fn materialization(&self) -> ApplicationMaterializationPath {
        self.materialization.clone()
    }

    #[must_use]
    pub(crate) fn new(
        model_facade: Arc<ModelFacade>,
        policy: Arc<ToolAdmissionPolicy>,
        mcp_connector: Arc<dyn McpConnector>,
        mcp_tokens: &'a Map<String, Value>,
    ) -> Self {
        Self {
            code: None,
            model_facade,
            policy,
            mcp_connector,
            mcp_tokens,
            event_sender: None,
            resume: None,
            model_scopes: None,
            conversation_thread_id: None,
            pipeline_tool_journals: None,
            artifacts: None,
            index_tools: Err(IndexToolsWithheld::NotServedOnThisPath),
            attachment_library: None,
            caller_attachments_enabled: false,
            agent_memory: None,
            execution_deadline: None,
            http_executor: None,
            db_executor: None,
            db_session_journal: None,
            saved_child_registrar: None,
            steering_lease: None,
            root_tool_pipelines: None,
            orchestrator_launch: None,
            materialization: ApplicationMaterializationPath::default(),
        }
    }

    pub(super) fn with_pipeline_tool_journals(
        mut self,
        journals: Option<
            Arc<dyn super::graph::node_recovery_runtime::PipelineToolJournalAuthority>,
        >,
    ) -> Self {
        self.pipeline_tool_journals = journals;
        self
    }

    pub(super) fn with_code(
        mut self,
        code: Option<Arc<dyn super::graph::CodeSandboxRuntime>>,
    ) -> Self {
        self.code = code;
        self
    }

    /// FU-353 D4(a): enforce bucket pinning on every nested artifact authority.
    #[must_use]
    pub(super) fn with_artifacts(mut self, artifacts: Option<ArtifactToolAuthority>) -> Self {
        self.artifacts = artifacts.map(ArtifactToolAuthority::with_pinned_bucket);
        self
    }

    /// FU-353 D6(a): lend the run's claim-bound index/memory toolkit support.
    #[must_use]
    pub(super) fn with_index_tools(
        mut self,
        index_tools: Result<IndexToolAuthority, IndexToolsWithheld>,
    ) -> Self {
        self.index_tools = index_tools;
        self
    }

    /// FU-353 D1(a): lend the conversation attachment library under the
    /// caller's monotonic `attachments` ceiling.
    #[must_use]
    pub(super) fn with_attachments(
        mut self,
        library: Option<Arc<super::attachment_tools::AttachmentLibrary>>,
        caller_enabled: bool,
    ) -> Self {
        self.attachment_library = if caller_enabled { library } else { None };
        self.caller_attachments_enabled = caller_enabled;
        self
    }

    /// FU-353 D2(a1): lend the claim-bound agent memory authority (re-targeted
    /// per nested saved agent version).
    #[must_use]
    pub(super) fn with_agent_memory(
        mut self,
        agent_memory: Option<super::agent_memory_tools::AgentMemoryAuthority>,
    ) -> Self {
        self.agent_memory = agent_memory;
        self
    }

    /// SEC-5B2-03: lend the parent run's execution deadline into saved pipeline
    /// children and pipeline tools so per-node timeouts and retry waits clamp.
    #[must_use]
    pub(super) fn with_execution_deadline(
        mut self,
        execution_deadline: Option<tokio::time::Instant>,
    ) -> Self {
        self.execution_deadline = execution_deadline;
        self
    }

    /// 5d-3: lend the claim-scoped HTTP action executor and saved-child scope registrar
    /// into saved pipeline children and durable pipeline tools.
    #[must_use]
    pub(super) fn with_http_action_capabilities(
        mut self,
        http_executor: Option<
            Arc<dyn super::graph::http_action_runtime::PipelineHttpActionExecutor>,
        >,
        saved_child_registrar: Option<
            Arc<dyn super::pipeline::saved_child_scope_provider::SavedChildScopeRegistrar>,
        >,
    ) -> Self {
        self.http_executor = http_executor;
        self.saved_child_registrar = saved_child_registrar;
        self
    }

    /// 5e-4: lend the shared per-execution DB action executor and claim-fenced
    /// session journal into saved pipeline children and durable pipeline tools.
    #[must_use]
    pub(super) fn with_db_action_capabilities(
        mut self,
        db_executor: Option<Arc<dyn super::graph::db_action_runtime::PipelineDbActionExecutor>>,
        db_session_journal: Option<Arc<dyn super::graph::db_action_runtime::DbSessionJournal>>,
    ) -> Self {
        self.db_executor = db_executor;
        self.db_session_journal = db_session_journal;
        self
    }

    fn pipeline_capabilities(&self) -> NestedPipelineCapabilities {
        NestedPipelineCapabilities {
            artifacts: self.artifacts.clone(),
            index_tools: self.index_tools.clone(),
            attachment_library: self.attachment_library.clone(),
            caller_attachments_enabled: self.caller_attachments_enabled,
            agent_memory: self.agent_memory.clone(),
            execution_deadline: self.execution_deadline,
            http_executor: self.http_executor.clone(),
            db_executor: self.db_executor.clone(),
            db_session_journal: self.db_session_journal.clone(),
            saved_child_registrar: self.saved_child_registrar.clone(),
        }
    }

    pub(super) fn with_model_scopes(mut self, scopes: ModelScopeSessions) -> Self {
        self.model_scopes = Some(scopes);
        self
    }

    pub(super) fn with_materialization(mut self, path: ApplicationMaterializationPath) -> Self {
        self.materialization = path;
        self
    }

    pub(super) fn with_steering_lease(
        mut self,
        lease: Option<Arc<dyn crate::state::StateWriterLease>>,
    ) -> Self {
        self.steering_lease = lease;
        self
    }

    pub(super) fn with_root_tool_pipelines(
        mut self,
        binding: Option<RootToolPipelineBinding>,
    ) -> Self {
        self.root_tool_pipelines = binding;
        self
    }

    pub(super) fn with_event_sender(mut self, sender: Option<ApplicationEventSender>) -> Self {
        self.event_sender = sender;
        self
    }

    pub(super) fn with_resume(mut self, resume: Option<ApplicationResumeCoordinator>) -> Self {
        self.resume = resume;
        self
    }

    pub(super) fn with_orchestrator_launch(
        mut self,
        config: Option<OrchestratorLaunchChildConfig>,
    ) -> Self {
        self.orchestrator_launch = config;
        self
    }

    /// The run's root delegation scope (ADR-0044 decision 3): every saved
    /// agent or pipeline this run calls is narrowed against it.
    #[must_use]
    pub(super) fn with_delegation(mut self, scope: DelegationScope) -> Self {
        self.materialization = self.materialization.with_delegation(scope);
        self
    }

    /// The run's governed seam (#1474): every nested agent and saved
    /// pipeline built under these dependencies redeems through it. `None`
    /// keeps a legacy run unchanged.
    #[must_use]
    pub(super) fn with_governed(
        mut self,
        governed: Option<Arc<elitea_agent_runtime::toolkits::governed::GovernedOperationClient>>,
    ) -> Self {
        self.materialization = self.materialization.with_governed(governed);
        self
    }

    /// Admit saved PIPELINE children, namespaced under this conversation's
    /// durable thread (#973).
    #[must_use]
    pub(crate) fn with_conversation_thread(mut self, thread_id: String) -> Self {
        self.conversation_thread_id = Some(thread_id);
        self
    }
}

/// One exact frozen Application alias bound to its invocation-owned ADK tool.
pub(crate) struct MaterializedApplicationTool {
    pub(crate) alias: String,
    pub(crate) agent_type: String,
    pub(crate) saved_agent_fingerprint: Option<SavedAgentFingerprint>,
    model_name: String,
    child_tools: ApplicationToolPresentationCatalog,
    sensitive_tools: SensitiveToolCatalog,
    delegated_authorization: DelegatedAuthorizationCatalog,
    internal_tools: InternalToolCatalog,
    /// ADR-0045 Amendment 1: the child's toolkits offer `wait_for_ci`.
    waits_for_ci: bool,
    /// The delegation's evidence (ADR-0044 decision 3): its depth, the
    /// effective grant digest and any refusal, for its step record.
    delegation: Option<DelegationEvidence>,
    pub(crate) tool: Arc<dyn Tool>,
    /// A saved Agent's per-invocation factory (T-2A3); `None` for a pipeline child.
    pub(crate) member: Option<ScopedAgentMember>,
    /// FU-291: why a fan-out member cannot run this pipeline child durably.
    tool_pipeline_refusal: Option<crate::agents::graph::compiler::ToolPipelineCause>,
    /// SEC-5E4-01 + W7: action/Code capabilities across this child and its descendants.
    action_caps: ChildActionCapabilities,
    /// Track D2b: whether this child (or a descendant) holds a `Parallel`/`Map` node.
    has_fanout: bool,
}

/// Action and Code capabilities across a saved child and its descendants,
/// propagated into `SavedChildHttpOwner` for minimal-privilege scope requests.
/// A bit set, one bit per capability.
#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
struct ChildActionCapabilities(u8);

impl ChildActionCapabilities {
    const HTTP: Self = Self(1);
    const DB: Self = Self(1 << 1);
    const CODE: Self = Self(1 << 2);
    const CODE_DEBUG: Self = Self(1 << 3);
    const CODE_WORKSPACE: Self = Self(1 << 4);
    const PLATFORM_BROKER: Self = Self(1 << 5);

    /// The union of the capabilities whose flag is set.
    fn from_flags(flags: [(bool, Self); 6]) -> Self {
        flags
            .into_iter()
            .filter(|(present, _)| *present)
            .fold(Self::default(), |all, (_, flag)| all.union(flag))
    }

    fn from_pipeline(
        definition: &crate::agents::graph::compiler::PipelineDefinition,
        runtimes: &crate::agents::graph::compiler::PipelineNodeRuntimes,
    ) -> Self {
        runtimes.saved_http_owner().map_or_else(
            || {
                Self::from_flags([
                    (definition.has_http_nodes(), Self::HTTP),
                    (definition.has_db_nodes(), Self::DB),
                    (definition.has_code_nodes(), Self::CODE),
                    (definition.has_code_debug(), Self::CODE_DEBUG),
                    (definition.has_code_workspace(), Self::CODE_WORKSPACE),
                    (definition.has_platform_broker(), Self::PLATFORM_BROKER),
                ])
            },
            |owner| {
                Self::from_flags([
                    (owner.has_http_nodes, Self::HTTP),
                    (owner.has_db_nodes, Self::DB),
                    (owner.has_code_nodes, Self::CODE),
                    (owner.has_code_debug, Self::CODE_DEBUG),
                    (owner.has_code_workspace, Self::CODE_WORKSPACE),
                    (owner.has_platform_broker, Self::PLATFORM_BROKER),
                ])
            },
        )
    }

    const fn union(self, other: Self) -> Self {
        Self(self.0 | other.0)
    }

    fn merge(&mut self, other: Self) {
        *self = self.union(other);
    }

    const fn has(self, flag: Self) -> bool {
        self.0 & flag.0 != 0
    }

    fn requested_purposes(
        self,
    ) -> Vec<super::pipeline::saved_child_scope_provider::SavedChildPurpose> {
        use super::pipeline::saved_child_scope_provider::SavedChildPurpose;
        let mut purposes = Vec::new();
        for (flag, purpose) in [
            (Self::HTTP, SavedChildPurpose::NestedHttp),
            (Self::DB, SavedChildPurpose::NestedDb),
            (Self::CODE, SavedChildPurpose::CodeRecovery),
            (Self::CODE_DEBUG, SavedChildPurpose::CodeDebug),
            (Self::CODE_WORKSPACE, SavedChildPurpose::CodeWorkspace),
            (Self::PLATFORM_BROKER, SavedChildPurpose::PlatformBroker),
        ] {
            if self.has(flag) {
                purposes.push(purpose);
            }
        }
        purposes
    }
}

impl MaterializedApplicationTool {
    pub(crate) fn has_fanout(&self) -> bool {
        self.has_fanout
    }

    pub(crate) fn action_caps_purposes(
        &self,
    ) -> Vec<super::pipeline::saved_child_scope_provider::SavedChildPurpose> {
        self.action_caps.requested_purposes()
    }

    pub(crate) fn register_dynamic_presentation(
        &self,
        catalog: &ApplicationToolPresentationCatalog,
        call_id: &str,
    ) -> Result<(), super::events::AgentEventProjectionError> {
        catalog.register_dynamic_call(
            call_id.to_owned(),
            self.alias.clone(),
            self.agent_type.clone(),
            self.model_name.clone(),
            self.child_tools.clone(),
            self.guards(),
        )?;
        // The launched child agent stamps its events with its own name.
        if let Some(ScopedAgentMember(_, identity)) = self.member.as_ref() {
            catalog.name_dynamic_call_agent(call_id, application_tool_name(*identity))?;
        }
        Ok(())
    }

    /// The enforced refusal this tool answers, when its delegation was
    /// refused (FU-335): a graph node cannot answer it as a tool result.
    pub(crate) fn enforced_refusal(&self) -> Option<RefusedDelegation> {
        let evidence = self
            .delegation
            .as_ref()
            .filter(|evidence| evidence.enforced)?;
        Some(RefusedDelegation {
            refusal: evidence.refusal.clone()?,
            evidence: evidence.clone(),
        })
    }

    /// The guard catalogs the presentation catalog joins to this tool.
    fn guards(&self) -> ApplicationToolGuardCatalogs {
        ApplicationToolGuardCatalogs::new(
            self.sensitive_tools.clone(),
            self.delegated_authorization.clone(),
            self.internal_tools,
        )
        .with_delegation(self.delegation.clone())
        .with_tool_pipeline_refusal(self.tool_pipeline_refusal)
        .with_external_wait(self.waits_for_ci)
        .with_fanout(self.has_fanout)
    }
}

/// A saved agent this assembly built, or the delegation refusal its call
/// answers (ADR-0044 decision 3).
#[derive(Clone)]
enum AssembledApplication {
    Built(Arc<BuiltApplication>),
    Refused(Arc<RefusedApplication>),
}

/// A saved agent its caller may not delegate to: the model still sees the
/// tool, and calling it answers the typed refusal naming the missing grant
/// (or the depth), never a run failure.
struct RefusedApplication {
    name: String,
    description: String,
    variables: super::variables::AgentCallVariables,
    refusal: DelegationRefusal,
    evidence: DelegationEvidence,
}

struct BuiltApplication {
    saved_agent_fingerprint: Option<SavedAgentFingerprint>,
    instruction_template: String,
    /// The version's `soul` alone (ADR-0050 decision 1a), so a re-render
    /// with per-call variables puts it back before the instructions.
    soul_version: Map<String, Value>,
    variables: super::variables::AgentCallVariables,
    agent: Arc<LazyNestedAgent>,
    model_name: String,
    child_tools: ApplicationToolPresentationCatalog,
    sensitive_tools: SensitiveToolCatalog,
    delegated_authorization: DelegatedAuthorizationCatalog,
    internal_tools: InternalToolCatalog,
    /// ADR-0045 Amendment 1: the agent's toolkits offer `wait_for_ci`.
    waits_for_ci: bool,
    /// The delegation's evidence (ADR-0044 decision 3).
    delegation: DelegationEvidence,
    /// SEC-5E4-01 + W7: action/Code capabilities of this agent's nested pipeline tools.
    action_caps: ChildActionCapabilities,
    /// The run's date (issue 4932): the task this agent is called with carries
    /// it, the same as every other agent of the run.
    run_clock: Option<elitea_agent_runtime::run_clock::RunClock>,
}

/// One root toolset plus its frozen browser-presentation join.
pub(crate) struct MaterializedApplicationToolset {
    pub(crate) toolset: Arc<dyn Toolset>,
    pub(crate) presentations: ApplicationToolPresentationCatalog,
    pub(crate) events: ApplicationEventReceiver,
    pub(crate) resume: ApplicationResumeCoordinator,
}

/// Selected saved-agent tools plus their invocation-owned event projection.
pub(crate) struct MaterializedApplicationRuntime {
    pub(crate) tools: Vec<MaterializedApplicationTool>,
    pub(crate) presentations: ApplicationToolPresentationCatalog,
    pub(crate) events: ApplicationEventReceiver,
    pub(crate) resume: ApplicationResumeCoordinator,
}

/// What the root direct agent's nested applications bound and left out.
pub(crate) struct RootApplicationToolset {
    pub(crate) materialized: Option<MaterializedApplicationToolset>,
    /// Attached Agents and pipelines that could not be built (#990).
    pub(crate) skipped: Vec<SkippedApplicationChild>,
    /// Toolkits a nested Agent or saved pipeline ran without because their
    /// settings or credential cannot be used (#3598).
    pub(crate) left_out_toolkits: Vec<LeftOutToolkit>,
}

/// The name of the root direct agent's one agents toolset.
pub(crate) const ROOT_APPLICATIONS_TOOLSET: &str = "elitea_nested_applications";

/// Build the one nested-application toolset for the root direct agent.
pub(crate) async fn materialize_application_toolset(
    snapshot: &AdmittedToolSnapshot<'_>,
    platform: &PlatformClient,
    runtime_context: &ClaimBoundRuntimeContextAuthority,
    elitea_context: Arc<ClaimScopedEliteaContext>,
    fallback_profile: &OrdinaryNoToolProfile,
    dependencies: ApplicationToolDependencies<'_>,
) -> Result<RootApplicationToolset, NativeAgentAssemblyError> {
    // #3598: the shared path every nested build records its left-out toolkits on.
    let materialization = dependencies.materialization.clone();
    let (runtime, skipped) = materialize_application_runtime(
        snapshot,
        platform,
        runtime_context,
        elitea_context,
        fallback_profile,
        dependencies,
        None,
    )
    .await?;
    let left_out_toolkits = materialization.left_out_toolkits();
    let materialized = runtime.map(
        |MaterializedApplicationRuntime {
             tools,
             presentations,
             events,
             resume,
         }| MaterializedApplicationToolset {
            toolset: Arc::new(BasicToolset::new(
                ROOT_APPLICATIONS_TOOLSET,
                tools.into_iter().map(|entry| entry.tool).collect(),
            )),
            presentations,
            events,
            resume,
        },
    );
    Ok(RootApplicationToolset {
        materialized,
        skipped,
        left_out_toolkits,
    })
}

/// Resolve selected saved agents with one typed descendant-event runtime.
pub(crate) async fn materialize_application_runtime(
    snapshot: &AdmittedToolSnapshot<'_>,
    platform: &PlatformClient,
    runtime_context: &ClaimBoundRuntimeContextAuthority,
    elitea_context: Arc<ClaimScopedEliteaContext>,
    fallback_profile: &OrdinaryNoToolProfile,
    mut dependencies: ApplicationToolDependencies<'_>,
    selected_aliases: Option<&BTreeSet<String>>,
) -> Result<
    (
        Option<MaterializedApplicationRuntime>,
        Vec<SkippedApplicationChild>,
    ),
    NativeAgentAssemblyError,
> {
    let (event_sender, event_receiver) = if let Some(shared) = dependencies.event_sender.clone() {
        (shared, None)
    } else {
        let (tx, rx) = mpsc::channel(APPLICATION_EVENT_CHANNEL_CAPACITY);
        (tx, Some(rx))
    };
    let resume = dependencies.resume.clone().unwrap_or_default();
    let materialization = dependencies.materialization.clone();
    dependencies.event_sender = Some(event_sender);
    dependencies.resume = Some(resume.clone());
    // #973: read before the dependencies are consumed below. A caller that
    // declared no conversation thread gets no pipeline children.
    let MaterializedPipelineChildren {
        tools: pipeline_children,
        skipped: skipped_pipeline_children,
    } = materialize_pipeline_children(
        snapshot,
        platform,
        runtime_context,
        Arc::clone(&elitea_context),
        fallback_profile,
        &dependencies,
        selected_aliases,
    )
    .await?;
    let (mut materialized, skipped_nested) = materialize_application_tools(
        snapshot,
        platform,
        runtime_context,
        elitea_context,
        fallback_profile,
        dependencies,
        selected_aliases,
    )
    .await?;
    materialized.extend(pipeline_children);
    // A nested Agent's unbuildable pipeline attachment degrades the same way a
    // root one does (#990): skipped and named on the root's notice, never a
    // failed turn for the Agents that do not call it.
    let mut skipped_pipeline_children = skipped_pipeline_children;
    // FU-243: plus what a pipeline `agent` node's Agent left out below (recorded on the shared
    // assembly path by `pipeline::bind_scoped_agent`), so this root names it too.
    for child in skipped_nested.into_iter().chain(materialization.skipped()) {
        if skipped_pipeline_children.len() >= MAX_SKIPPED_APPLICATION_CHILDREN {
            break;
        }
        if !skipped_pipeline_children.contains(&child) {
            skipped_pipeline_children.push(child);
        }
    }
    // No TOOL means no descendant channel: `ApplicationEventStreamingAgent`
    // selects on a receiver whose only senders live in the tools, so installing
    // it with none would leave it selecting on a closed channel forever. The
    // skipped list still travels — it is the whole point of the degrade — but
    // it travels beside the runtime rather than inside it.
    if materialized.is_empty() {
        return Ok((None, skipped_pipeline_children));
    }
    let mut presentations = ApplicationToolPresentationCatalog::default();
    for entry in &materialized {
        presentations
            .insert_runtime(
                entry.tool.name().to_owned(),
                entry.alias.clone(),
                entry.agent_type.clone(),
                entry.model_name.clone(),
                entry.child_tools.clone(),
                entry.guards(),
            )
            .map_err(|_| invalid_configuration())?;
    }
    let (_, dummy_rx) = if event_receiver.is_some() {
        (None, None)
    } else {
        let (tx, rx) = mpsc::channel(1);
        (Some(tx), Some(rx))
    };
    let receiver = event_receiver
        .or(dummy_rx)
        .ok_or_else(invalid_configuration)?;
    Ok((
        Some(MaterializedApplicationRuntime {
            tools: materialized,
            presentations,
            events: ApplicationEventReceiver {
                inner: Arc::new(Mutex::new(Some(receiver))),
            },
            resume,
        }),
        skipped_pipeline_children,
    ))
}

/// Compile every attached saved PIPELINE child into one callable tool (#973).
///
/// The per-child node-event channel is created here and owned by the tool: the
/// tool forwards what it drains onto the parent's descendant channel, so a
/// pipeline child's `llm` and `tool` node progress shows up in the parent's
/// transcript the same way a nested agent's does.
/// Names one left-out pipeline child, up to the bound on named children.
fn push_skipped_pipeline(skipped: &mut Vec<SkippedApplicationChild>, alias: &str, too_large: bool) {
    if skipped.len() < MAX_SKIPPED_APPLICATION_CHILDREN {
        skipped.push(SkippedApplicationChild {
            agent_type: PIPELINE_APPLICATION_AGENT_TYPE.to_owned(),
            name: crate::toolkits::bounded_label(alias),
            too_large,
            suspended: false,
        });
    }
}

#[allow(
    clippy::too_many_lines,
    reason = "Keep saved pipeline child admission, refusal handling, and action-kind propagation together."
)]
async fn materialize_pipeline_children(
    snapshot: &AdmittedToolSnapshot<'_>,
    platform: &PlatformClient,
    runtime_context: &ClaimBoundRuntimeContextAuthority,
    elitea_context: Arc<ClaimScopedEliteaContext>,
    fallback_profile: &OrdinaryNoToolProfile,
    dependencies: &ApplicationToolDependencies<'_>,
    selected_aliases: Option<&BTreeSet<String>>,
) -> Result<MaterializedPipelineChildren, NativeAgentAssemblyError> {
    let Some(conversation_thread_id) = dependencies.conversation_thread_id.clone() else {
        return Ok(MaterializedPipelineChildren::default());
    };
    let references = pipeline_child_references(snapshot, selected_aliases);
    let mut tools = Vec::with_capacity(references.len());
    let mut skipped = Vec::new();
    for reference in references {
        let (node_events_sender, node_events_receiver) = pipeline_node_event_channel();
        // #990 review 4: one child this worker cannot build must not fail the
        // WHOLE turn. That was the original shape of #973 — an attached
        // pipeline bricked every turn of the agent, including the turns that
        // never mentioned it — and admitting the buildable ones must not
        // reintroduce it for the unbuildable rest (an `agent` node inside the
        // child, a stale tool snapshot, a deleted frozen version, a pause kind
        // this parent cannot resume). The child is skipped and NAMED instead,
        // the same honest degrade a skipped internal tool takes.
        // #3598: what the child's own build left out is named only if it is built.
        let left_out_mark = dependencies.materialization.left_out_mark();
        let built = materialize_saved_pipeline_tool(
            platform,
            runtime_context,
            Arc::clone(&elitea_context),
            Arc::clone(&dependencies.model_facade),
            &dependencies.mcp_connector,
            dependencies.mcp_tokens,
            Arc::clone(&dependencies.policy),
            fallback_profile,
            node_events_sender,
            reference.identity,
            reference.project_id,
            dependencies
                .model_scopes
                .clone()
                .ok_or_else(invalid_configuration)?,
            dependencies.code.clone(),
            conversation_thread_id.clone(),
            dependencies.materialization.clone(),
            dependencies.pipeline_tool_journals.clone(),
            dependencies.pipeline_capabilities(),
        )
        .await;
        if !matches!(built, Ok(Ok(_))) {
            dependencies
                .materialization
                .forget_left_out_since(left_out_mark);
        }
        let (definition, runtimes, child_tools, delegation, definition_sha256) = match built {
            Ok(Ok(built)) => built,
            // ADR-0044 decision 3: offered, and its call answers the refusal.
            Ok(Err(refused)) => {
                tools.push(refused_pipeline_tool(&reference, refused));
                continue;
            }
            // FU-244: a bound violation (cycle, depth, tiers, scopes, budgets, a pause the
            // root cannot continue) is an authoring error of the saved composition. It is
            // refused with its typed readable terminal, never dropped as an edge.
            Err(error) if is_composition_bound(&error) => return Err(error),
            // FU-247/FU-249: a node a fan-out position cannot run is fixed by editing the
            // pipeline; refused with its typed readable terminal too.
            Err(error)
                if error.cause().is_some_and(|cause| {
                    crate::agents::graph::compiler::FanoutChildRefusal::is_code(cause.code())
                }) =>
            {
                return Err(error);
            }
            // Too large to load together with what is already loaded: left out and named
            // where the root offers its attachments to its own model; a pipeline Agent node
            // that selects it cannot run without it.
            Err(error) if is_composition_size(&error) && selected_aliases.is_none() => {
                push_skipped_pipeline(&mut skipped, &reference.alias, true);
                continue;
            }
            // A suspended pipeline (or one of its own sub-agents): left out and named
            // where the root offers its attachments to its own model.
            Err(error) if is_suspended_child(&error) && selected_aliases.is_none() => {
                if skipped.len() < MAX_SKIPPED_APPLICATION_CHILDREN {
                    skipped.push(SkippedApplicationChild {
                        agent_type: PIPELINE_APPLICATION_AGENT_TYPE.to_owned(),
                        name: crate::toolkits::bounded_label(&reference.alias),
                        too_large: false,
                        suspended: true,
                    });
                }
                continue;
            }
            Err(error) => {
                tracing::warn!(
                    application_id = %reference.identity.0,
                    version_id = %reference.identity.1,
                    error_code = error.code().as_str(),
                    cause = error
                        .cause()
                        .map(super::runtime::NativeAgentAssemblyCause::code),
                    cause_detail = error
                        .cause()
                        .and_then(super::runtime::NativeAgentAssemblyCause::detail),
                    "an attached pipeline child could not be built and was skipped"
                );
                push_skipped_pipeline(&mut skipped, &reference.alias, false);
                continue;
            }
        };
        // FU-291 D-7: what a fan-out member's durable nested thread cannot carry.
        let tool_pipeline_refusal =
            super::graph::compiler::PipelineDefinition::durable_tool_refusal();
        let has_fanout = definition.has_fanout_nodes()
            || runtimes.composition_definitions().is_some_and(|defs| {
                defs.values()
                    .any(super::graph::compiler::PipelineDefinition::has_fanout_nodes)
            });
        let action_caps = ChildActionCapabilities::from_pipeline(&definition, &runtimes);
        let (name, orchestrator_launch, effective_definition_sha256) =
            match dependencies.orchestrator_launch.as_ref() {
                Some(cfg) => {
                    let binding = cfg.pipeline_binding.clone();
                    if let (Some(expected), Some(actual)) = (
                        binding.as_ref().map(|b| b.definition_sha256),
                        definition_sha256,
                    ) && expected != actual
                    {
                        return Err(invalid_configuration());
                    }
                    let pinned = binding
                        .as_ref()
                        .map(|b| b.definition_sha256)
                        .or(definition_sha256);
                    (cfg.tool_name.clone(), binding, pinned)
                }
                None => (
                    application_tool_name(reference.identity),
                    None,
                    definition_sha256,
                ),
            };
        let tool = Arc::new(ApplicationPipelineTool::new(
            name,
            pipeline_tool_description(&reference.alias, reference.description.as_deref()),
            definition,
            runtimes,
            node_events_receiver,
            PipelineToolParentBinding {
                conversation_thread_id: conversation_thread_id.clone(),
                event_sender: dependencies.event_sender.clone(),
                resume: dependencies.resume.clone(),
                tool_journals: dependencies.pipeline_tool_journals.clone(),
                under_graph_root: dependencies.materialization.has_native_graph_root(),
                orchestrator_launch,
                root_tool_pipelines: dependencies.root_tool_pipelines.clone(),
                dispatch_abort: dependencies
                    .model_scopes
                    .as_ref()
                    .map(|scopes| scopes.dispatch_abort().clone()),
            },
            effective_definition_sha256,
        ));
        tools.push(MaterializedApplicationTool {
            alias: reference.alias,
            agent_type: "pipeline".to_owned(),
            saved_agent_fingerprint: None,
            // The child graph owns its own per-node models; the presentation
            // label names what the parent delegated to, not one model.
            model_name: "pipeline".to_owned(),
            child_tools,
            sensitive_tools: SensitiveToolCatalog::default(),
            delegated_authorization: DelegatedAuthorizationCatalog::default(),
            internal_tools: InternalToolCatalog::default(),
            waits_for_ci: false,
            delegation,
            tool,
            member: None,
            tool_pipeline_refusal,
            action_caps,
            has_fanout,
        });
    }
    Ok(MaterializedPipelineChildren { tools, skipped })
}

/// What one snapshot's pipeline children became: the ones this parent can run,
/// and the ones it must SAY it could not.
#[derive(Default)]
pub(crate) struct MaterializedPipelineChildren {
    tools: Vec<MaterializedApplicationTool>,
    skipped: Vec<SkippedApplicationChild>,
}

/// Resolve exact frozen saved applications without changing their graph alias.
pub(crate) async fn materialize_application_tools(
    snapshot: &AdmittedToolSnapshot<'_>,
    platform: &PlatformClient,
    runtime_context: &ClaimBoundRuntimeContextAuthority,
    elitea_context: Arc<ClaimScopedEliteaContext>,
    fallback_profile: &OrdinaryNoToolProfile,
    dependencies: ApplicationToolDependencies<'_>,
    selected_aliases: Option<&BTreeSet<String>>,
) -> Result<
    (
        Vec<MaterializedApplicationTool>,
        Vec<SkippedApplicationChild>,
    ),
    NativeAgentAssemblyError,
> {
    let references = application_references(snapshot, selected_aliases)?;
    if references.is_empty() {
        return Ok((Vec::new(), Vec::new()));
    }
    let orchestrator_tool_override = dependencies
        .orchestrator_launch
        .as_ref()
        .map(|cfg| cfg.tool_name.clone());
    let mut state = ApplicationAssemblyState {
        platform,
        runtime_context,
        model_facade: dependencies.model_facade,
        elitea_context,
        fallback_profile,
        policy: dependencies.policy,
        mcp_connector: dependencies.mcp_connector,
        mcp_tokens: dependencies.mcp_tokens,
        applications: HashMap::new(),
        resolved_versions: HashMap::new(),
        resolving: HashSet::new(),
        counted_hops: HashSet::new(),
        hops: 0,
        edges: 0,
        event_sender: dependencies.event_sender,
        resume: dependencies.resume,
        model_scopes: dependencies.model_scopes,
        code: dependencies.code,
        conversation_thread_id: dependencies.conversation_thread_id,
        pipeline_tool_journals: dependencies.pipeline_tool_journals,
        artifacts: dependencies.artifacts,
        index_tools: dependencies.index_tools,
        attachment_library: dependencies.attachment_library,
        caller_attachments_enabled: dependencies.caller_attachments_enabled,
        agent_memory: dependencies.agent_memory,
        execution_deadline: dependencies.execution_deadline,
        http_executor: dependencies.http_executor,
        db_executor: dependencies.db_executor,
        db_session_journal: dependencies.db_session_journal,
        saved_child_registrar: dependencies.saved_child_registrar,
        steering_lease: dependencies.steering_lease,
        root_tool_pipelines: dependencies.root_tool_pipelines,
        materialization: dependencies.materialization,
        skipped: Vec::new(),
    };
    let mut tools = Vec::with_capacity(references.len());
    for reference in references {
        let identity = reference.identity;
        let alias = reference.name.clone();
        let agent_type = reference.agent_type.clone();
        // The root's attachments share one byte budget (an ad-hoc chat model's participants
        // included): one that no longer fits is left out and named, never failing the turn.
        // A pipeline Agent node that selects it cannot run without it, so there it fails.
        let application = match state.build(reference.clone(), 2).await {
            Ok(AssembledApplication::Refused(refused)) => {
                tools.push(refused_application_tool(&refused, alias, agent_type));
                continue;
            }
            Ok(AssembledApplication::Built(application)) => application,
            Err(error) if selected_aliases.is_none() && can_be_left_out(&error) => {
                state.leave_out(&alias, &agent_type, &error);
                continue;
            }
            Err(error) => return Err(error),
        };
        let mut agent_tool = ApplicationAgentTool::new(
            Arc::clone(&application),
            identity,
            state.event_sender.clone(),
            state.resume.clone(),
        );
        if let Some(tool_name) = orchestrator_tool_override.as_ref() {
            agent_tool = agent_tool.with_tool_name_override(tool_name.clone());
        }
        tools.push(MaterializedApplicationTool {
            alias,
            agent_type,
            saved_agent_fingerprint: application.saved_agent_fingerprint,
            model_name: application.model_name.clone(),
            child_tools: application.child_tools.clone(),
            sensitive_tools: application.sensitive_tools.clone(),
            delegated_authorization: application.delegated_authorization.clone(),
            internal_tools: application.internal_tools,
            waits_for_ci: application.waits_for_ci,
            delegation: Some(application.delegation.clone()),
            member: Some(ScopedAgentMember(Arc::clone(&application), identity)),
            tool_pipeline_refusal: None,
            action_caps: application.action_caps,
            has_fanout: application.child_tools.has_fanout_descendant(),
            tool: Arc::new(agent_tool),
        });
    }
    Ok((tools, state.skipped))
}

type ResolvedVersionParts = (
    Map<String, Value>,
    BTreeSet<String>,
    Option<SavedAgentFingerprint>,
);

struct ApplicationAssemblyState<'a> {
    platform: &'a PlatformClient,
    runtime_context: &'a ClaimBoundRuntimeContextAuthority,
    model_facade: Arc<ModelFacade>,
    elitea_context: Arc<ClaimScopedEliteaContext>,
    fallback_profile: &'a OrdinaryNoToolProfile,
    policy: Arc<ToolAdmissionPolicy>,
    mcp_connector: Arc<dyn McpConnector>,
    mcp_tokens: &'a Map<String, Value>,
    /// Built children by identity, caller delegation scope, caller
    /// attachments ceiling (FU-353 D1(a)), and caller agent context: one child
    /// called from distinct scopes or contexts is narrowed for each.
    applications: HashMap<(ApplicationIdentity, String, bool, u8), AssembledApplication>,
    resolved_versions: HashMap<ApplicationIdentity, ResolvedVersionParts>,
    resolving: HashSet<ApplicationIdentity>,
    counted_hops: HashSet<ApplicationIdentity>,
    hops: usize,
    edges: usize,
    event_sender: Option<ApplicationEventSender>,
    resume: Option<ApplicationResumeCoordinator>,
    model_scopes: Option<ModelScopeSessions>,
    code: Option<Arc<dyn super::graph::CodeSandboxRuntime>>,
    conversation_thread_id: Option<String>,
    pipeline_tool_journals:
        Option<Arc<dyn super::graph::node_recovery_runtime::PipelineToolJournalAuthority>>,
    artifacts: Option<ArtifactToolAuthority>,
    index_tools: Result<IndexToolAuthority, IndexToolsWithheld>,
    attachment_library: Option<Arc<super::attachment_tools::AttachmentLibrary>>,
    caller_attachments_enabled: bool,
    agent_memory: Option<super::agent_memory_tools::AgentMemoryAuthority>,
    execution_deadline: Option<tokio::time::Instant>,
    http_executor: Option<Arc<dyn super::graph::http_action_runtime::PipelineHttpActionExecutor>>,
    db_executor: Option<Arc<dyn super::graph::db_action_runtime::PipelineDbActionExecutor>>,
    db_session_journal: Option<Arc<dyn super::graph::db_action_runtime::DbSessionJournal>>,
    saved_child_registrar:
        Option<Arc<dyn super::pipeline::saved_child_scope_provider::SavedChildScopeRegistrar>>,
    steering_lease: Option<Arc<dyn crate::state::StateWriterLease>>,
    root_tool_pipelines: Option<RootToolPipelineBinding>,
    materialization: ApplicationMaterializationPath,
    /// Nested pipeline attachments this Worker could not build, named on the
    /// root's skipped notice (#990).
    skipped: Vec<SkippedApplicationChild>,
}

impl ApplicationAssemblyState<'_> {
    /// Names an attached agent that the run goes on without, and why.
    fn leave_out(&mut self, alias: &str, agent_type: &str, error: &NativeAgentAssemblyError) {
        if self.skipped.len() < MAX_SKIPPED_APPLICATION_CHILDREN {
            self.skipped.push(SkippedApplicationChild {
                agent_type: crate::toolkits::bounded_label(agent_type),
                name: crate::toolkits::bounded_label(alias),
                too_large: is_composition_size(error),
                suspended: is_suspended_child(error),
            });
        }
    }

    fn build(&mut self, reference: ApplicationReference, tier: usize) -> ApplicationFuture<'_> {
        Box::pin(async move {
            let identity = reference.identity;
            let span = tracing::info_span!(
                "agent.nested_application.assemble",
                application_id = %identity.0,
                version_id = %identity.1,
                tier,
                cache_hit = tracing::field::Empty,
                stage = tracing::field::Empty,
                outcome = tracing::field::Empty,
                error_code = tracing::field::Empty,
            );
            let result = async {
                if !self.materialization.is_subtree_edge_charges_suspended() {
                    self.edges = self.edges.saturating_add(1);
                    if self.edges > MAX_EDGE_TRAVERSALS {
                        return Err(composition_bound(
                            resource_exhausted(),
                            bound::APPLICATION_HOPS,
                        ));
                    }
                }
                if tier > MAX_AGENT_TIERS {
                    return Err(composition_bound(resource_exhausted(), bound::AGENT_TIERS));
                }
                // Unreachable from `application_references`, which filters
                // these out and reports them as skipped (#973). Kept as the
                // invariant for any other caller: this module compiles a
                // nested `LlmAgent`, and a stored pipeline is a graph the
                // pipeline assembler owns.
                if reference.agent_type != SUPPORTED_APPLICATION_AGENT_TYPE {
                    return Err(unsupported_capability());
                }
                if reference.project_id.is_some_and(|project_id| {
                    project_id != self.elitea_context.resource_project_id()
                }) {
                    return Err(invalid_configuration());
                }
                let cache_key = (
                    identity,
                    self.materialization.delegation().cache_key(),
                    self.caller_attachments_enabled,
                    self.materialization.agent_context_cache_key(),
                );
                let cached = self.applications.get(&cache_key).cloned();
                let next_path = self
                    .materialization
                    .enter_agent_with_hop(identity, cached.is_none())?;
                if let Some(application) = cached {
                    tracing::Span::current().record("cache_hit", true);
                    return Ok(application);
                }
                if self.counted_hops.insert(identity) {
                    self.hops = self.hops.saturating_add(1);
                    if self.hops > MAX_APPLICATION_HOPS {
                        return Err(composition_bound(
                            resource_exhausted(),
                            bound::APPLICATION_HOPS,
                        ));
                    }
                }
                tracing::Span::current().record("cache_hit", false);
                if !self.resolving.insert(identity) {
                    return Err(composition_bound(invalid_configuration(), bound::CYCLE));
                }
                tracing::Span::current().record("stage", "resolve_version");
                let parent_path = std::mem::replace(&mut self.materialization, next_path);
                // ADR-0080: the calls of this child are checked as calls of its
                // version.
                let own_policy = ToolAdmissionPolicy::for_agent_version(&self.policy, identity.1);
                let parent_policy = std::mem::replace(&mut self.policy, own_policy);
                // #3598: what this child left out is named only if it is built.
                let left_out_mark = parent_path.left_out_mark();
                let result = self.build_uncached(reference, tier).await;
                self.materialization = parent_path;
                self.policy = parent_policy;
                self.resolving.remove(&identity);
                match &result {
                    Ok(application) => {
                        self.applications.insert(cache_key, application.clone());
                    }
                    Err(_) => self.materialization.forget_left_out_since(left_out_mark),
                }
                result
            }
            .instrument(span.clone())
            .await;
            match &result {
                Ok(_) => {
                    span.record("outcome", "assembled");
                }
                Err(error) => {
                    span.record("outcome", "failed");
                    span.record("error_code", error.code().as_str());
                }
            }
            result
        })
    }

    #[allow(clippy::too_many_lines)] // Keep loading, delegation narrowing and the child's own assembly in order.
    async fn build_uncached(
        &mut self,
        reference: ApplicationReference,
        tier: usize,
    ) -> Result<AssembledApplication, NativeAgentAssemblyError> {
        let (mut version, data_classes, saved_agent_fingerprint) =
            if let Some(cached) = self.resolved_versions.get(&reference.identity) {
                cached.clone()
            } else {
                let loaded = self
                    .platform
                    .resolve_application_version(
                        self.runtime_context,
                        reference.identity.0,
                        reference.identity.1,
                    )
                    .await
                    .map_err(definition_read_error)?;
                let saved_agent_fingerprint = loaded.saved_agent_fingerprint();
                let (version, data_classes) = loaded.into_parts();
                self.resolved_versions.insert(
                    reference.identity,
                    (
                        version.clone(),
                        data_classes.clone(),
                        saved_agent_fingerprint,
                    ),
                );
                (version, data_classes, saved_agent_fingerprint)
            };
        self.materialization
            .admit_agent_version_once(reference.identity, &version)?;
        let delegation = match self.delegate(&reference, &mut version, &data_classes)? {
            Ok(evidence) => evidence,
            Err(refused) => return Ok(refused),
        };
        let profile = OrdinaryNoToolProfile::from_nested_version(&version, self.fallback_profile)?;
        let frozen = FrozenToolSnapshot::from_version_details(&version)
            .map_err(snapshot_error)?
            .apply_policy(self.policy.as_ref());
        let capabilities = configured_capabilities(&frozen);
        let (mut toolsets, sensitive_tools, delegated_authorization) =
            self.materialize_non_application_toolsets(&frozen).await?;
        let internal_tools = profile.internal_tools();
        // `None`: a NESTED child does not get the builder tools (#940 A8).
        // The toggles are conversation-scoped capabilities the user turned on
        // for the chat they are in; a child agent called as a tool is running
        // on the parent's behalf, and handing it a project WRITE the user
        // enabled for the parent's own turn would widen the toggle past what
        // was switched on. The parent keeps its own builder tools either way,
        // so nothing the user asked for is lost — the write happens one level
        // up, where it was authorized.
        toolsets.extend(internal_tools.toolsets(None));
        // FU-353 D1(a): nested attachments require BOTH caller ceiling AND the
        // child's own `"attachments"` toggle.
        let child_attachments_enabled =
            self.caller_attachments_enabled && internal_tools.attachments_enabled();
        if child_attachments_enabled && let Some(library) = self.attachment_library.as_ref() {
            toolsets.push(library.toolset());
        }
        // FU-353 D2(a1) / D5(a): nested saved agents bind recall/remember/forget
        // tools targeting their own `(application_id, version_id)` with an
        // isolated `RecalledEntries` recorder.
        if let (Some(binding), Some(base_memory)) =
            (profile.agent_memory(), self.agent_memory.as_ref())
        {
            toolsets.push(super::agent_memory_tools::toolset(
                binding,
                &base_memory.for_nested_target(reference.identity.0, reference.identity.1),
            ));
        }
        let has_non_application_tools = !toolsets.is_empty();
        let nested_references = application_references(&frozen, None)?;
        let parallel_applications = !nested_references.is_empty()
            && frozen
                .iter()
                .all(|reference| reference.kind() == FrozenToolKind::Application)
            && sensitive_tools.is_empty()
            && delegated_authorization.is_empty()
            && internal_tools.is_empty()
            && profile.agent_memory().is_none();
        let parent_attachments_enabled = std::mem::replace(
            &mut self.caller_attachments_enabled,
            child_attachments_enabled,
        );
        let subgraph_key = (
            reference.identity,
            delegation.effective_grant_digest.clone(),
            child_attachments_enabled,
        );
        let parent_materialization = self.materialization.clone();
        if parent_materialization.is_agent_subgraph_bound(&subgraph_key) {
            self.materialization = parent_materialization.without_subtree_edge_charges();
        }
        let children_result = async {
            let pipeline_children = self
                .materialize_nested_pipeline_children(&frozen, &profile)
                .await?;
            self.build_nested_toolset(
                nested_references,
                pipeline_children,
                reference.identity,
                tier,
            )
            .await
        }
        .await;
        self.materialization = parent_materialization;
        self.caller_attachments_enabled = parent_attachments_enabled;
        let (nested_toolset, child_tools, action_caps) = children_result?;
        let parallel_applications = parallel_applications && !child_tools.has_fanout_descendant();
        self.materialization.mark_agent_subgraph_bound(subgraph_key);
        let mut reserved_toolsets = BTreeSet::from([
            ASK_USER_TOOLSET_NAME.to_owned(),
            super::attachment_tools::TOOLSET_NAME.to_owned(),
            super::agent_memory_tools::TOOLSET_NAME.to_owned(),
            elitea_agent_runtime::tool_deferral::TOOLSET_NAME.to_owned(),
        ]);
        // ADR-0073: the nested agent's own `read_tools` and `call_tool`, with
        // their names reserved against the tools of its toolkits.
        // The nested agent's own model decides: Send all of that model holds,
        // and what its own version keeps ready (never the parent's) is kept
        // against the input of that model.
        let tool_surface = ToolSurfaceControl::pending(DeferralSettings {
            send_all: profile.send_all_tools(),
            kept: profile.keep_ready().to_vec(),
            ..DeferralSettings::default()
        });
        toolsets.push(tool_surface.toolset());
        let nested_toolset_name = nested_toolset
            .as_ref()
            .map(|toolset| toolset.name().to_owned());
        if let Some(nested_toolset) = nested_toolset {
            reserved_toolsets.insert(nested_toolset.name().to_owned());
            toolsets.push(nested_toolset);
        }
        let binding = bind_toolsets(toolsets, &reserved_toolsets, "elitea_nested_tool_binding")
            .await
            .map_err(tool_binding_error)?;
        tool_surface.bind_groups(
            binding
                .bindings()
                .map(|(toolset, _, exposed)| (exposed.to_owned(), toolset.to_owned()))
                .collect(),
        );
        // ADR-0045 Amendment 1: the child's GitHub toolkits offer
        // `wait_for_ci` when the run lends the wait host (C0 lets the wait of
        // a nested agent park the whole run).
        let waits_for_ci = binding
            .bindings()
            .any(|(_, tool, _)| tool == elitea_agent_runtime::toolkits::WAIT_FOR_CI);
        // ADR-0045 decision 2 (#1560): the run's unattended grant reaches a
        // nested agent too. `sensitive_tools` was built from `frozen`, the
        // child's grants after ADR-0044 narrowing, so the grant approves only
        // the pairs that the grant names AND the child still holds, and never
        // one in a category Main's admission withholds or gates by tier
        // (`with_nested_unattended_grant`).
        let sensitive_tools = sensitive_tools
            .with_discovery_floor(
                self.policy.as_ref(),
                binding.bindings(),
                nested_toolset_name.as_deref(),
            )
            .with_nested_unattended_grant(self.fallback_profile.unattended_grant())
            .bind_provider_names(&binding)?;
        let delegated_authorization = delegated_authorization
            .bind_provider_names(&binding)
            .map_err(|()| invalid_configuration())?;
        let toolsets = binding.into_toolsets();
        // ADR-0045 A1.6 (C0 #4112): a nested parent with its own tools or any
        // fan-out descendant stops its turn at a child's pause so later
        // sibling calls wait for the resume/wake.
        let needs_hold = nested_agent_needs_hold(has_non_application_tools, &child_tools);
        let toolsets = match (&self.resume, nested_toolset_name) {
            (Some(coordinator), Some(applications)) if needs_hold => {
                coordinator.turn_hold().wrap_parent_with_fanout_hold(
                    toolsets,
                    &applications,
                    child_tools.has_fanout_descendant(),
                )
            }
            // No runtime to hold the turn in: fail closed.
            (None, Some(_)) if needs_hold => {
                return Err(unsupported_capability());
            }
            _ => toolsets,
        };
        let description = application_description(&reference, &capabilities);
        let model_name = profile.model_name().to_owned();
        let sensitive_tool_names = sensitive_tools
            .tool_names()
            .map(str::to_owned)
            .collect::<Vec<_>>();
        // ADR-0043 decision 4: the nested agent's "read untrusted, then
        // act" candidates ask after the run's untrusted reads. ADR-0080: Main
        // answers the calls of its tools under the discovery floor.
        let gated_tool_names = sensitive_tools
            .gated_tool_names()
            .map(str::to_owned)
            .collect::<Vec<_>>();
        let tool_call_gate = saved_agent_call_gate(internal_tools, &sensitive_tools);
        let agent = Arc::new(LazyNestedAgent {
            name: application_tool_name(reference.identity),
            description,
            profile,
            toolsets,
            tool_surface,
            model_facade: self.model_facade.clone(),
            elitea_context: self.elitea_context.clone(),
            sub_agents: Vec::new(),
            sensitive_tool_names,
            gated_tool_names,
            tool_call_gate,
            delegated_authorization: delegated_authorization.clone(),
            internal_tools,
            parallel_applications,
            model_scopes: self.model_scopes.as_ref().map(|scopes| {
                scopes
                    .with_application_tools(child_tools.agent_tool_names())
                    .with_pipeline_tools(child_tools.pipeline_tool_names())
            }),
            egress: Arc::clone(self.policy.egress()),
            run_caps: Arc::clone(self.policy.run_caps()),
            preamble: Arc::clone(self.policy.content_controls().preamble()),
            steering_lease: self.steering_lease.clone(),
            external_waits: waits_for_ci
                .then(|| {
                    self.artifacts
                        .as_ref()
                        .and_then(ArtifactToolAuthority::external_waits)
                })
                .flatten()
                .map(elitea_agent_runtime::toolkits::ExternalWaitAuthority::state),
        });
        Ok(AssembledApplication::Built(Arc::new(BuiltApplication {
            saved_agent_fingerprint,
            instruction_template: version
                .get("instructions")
                .and_then(Value::as_str)
                .ok_or_else(invalid_configuration)?
                .to_owned(),
            soul_version: version
                .get("soul")
                .map(|soul| Map::from_iter([("soul".to_owned(), soul.clone())]))
                .unwrap_or_default(),
            variables: super::variables::AgentCallVariables::admit(&version)?
                .with_run_clock(self.policy.content_controls().run_clock().cloned()),
            run_clock: self.policy.content_controls().run_clock().cloned(),
            agent,
            model_name,
            child_tools,
            sensitive_tools,
            delegated_authorization,
            internal_tools,
            waits_for_ci,
            delegation,
            action_caps,
        })))
    }

    /// ADR-0044 decision 3: the child runs with the intersection of its
    /// grants and its caller's, within the run's delegation depth, so this
    /// path continues under the child's own scope. A refused child is still
    /// offered: its call answers the refusal.
    fn delegate(
        &mut self,
        reference: &ApplicationReference,
        version: &mut Map<String, Value>,
        data_classes: &BTreeSet<String>,
    ) -> Result<Result<DelegationEvidence, AssembledApplication>, NativeAgentAssemblyError> {
        match narrow_version(
            self.materialization.delegation(),
            version,
            data_classes,
            self.policy.egress(),
            Some(reference.identity.0),
        )? {
            Ok(delegation) => {
                self.materialization = self
                    .materialization
                    .clone()
                    .with_delegation(delegation.scope);
                Ok(Ok(delegation.evidence))
            }
            Err(refused) => refused_application(reference, version, refused).map(Err),
        }
    }

    async fn materialize_nested_pipeline_children(
        &mut self,
        frozen: &AdmittedToolSnapshot<'_>,
        profile: &OrdinaryNoToolProfile,
    ) -> Result<Vec<MaterializedApplicationTool>, NativeAgentAssemblyError> {
        // A conversation an older worker left paused never offered nested pipeline attachments;
        // its Agent keeps the tool set it paused with.
        if !self.materialization.is_scoped() {
            return Ok(Vec::new());
        }
        if self.conversation_thread_id.is_none()
            && !pipeline_child_references(frozen, None).is_empty()
        {
            return Err(invalid_configuration());
        }
        let dependencies = ApplicationToolDependencies {
            code: self.code.clone(),
            model_facade: self.model_facade.clone(),
            policy: self.policy.clone(),
            mcp_connector: self.mcp_connector.clone(),
            mcp_tokens: self.mcp_tokens,
            event_sender: self.event_sender.clone(),
            resume: self.resume.clone(),
            model_scopes: self.model_scopes.clone(),
            conversation_thread_id: self.conversation_thread_id.clone(),
            pipeline_tool_journals: self.pipeline_tool_journals.clone(),
            artifacts: self.artifacts.clone(),
            index_tools: self.index_tools.clone(),
            attachment_library: if self.caller_attachments_enabled {
                self.attachment_library.clone()
            } else {
                None
            },
            caller_attachments_enabled: self.caller_attachments_enabled,
            agent_memory: self.agent_memory.clone(),
            execution_deadline: self.execution_deadline,
            http_executor: self.http_executor.clone(),
            db_executor: self.db_executor.clone(),
            db_session_journal: self.db_session_journal.clone(),
            saved_child_registrar: self.saved_child_registrar.clone(),
            steering_lease: None,
            root_tool_pipelines: self.root_tool_pipelines.clone(),
            orchestrator_launch: None,
            materialization: self.materialization.clone(),
        };
        let built = materialize_pipeline_children(
            frozen,
            self.platform,
            self.runtime_context,
            self.elitea_context.clone(),
            profile,
            &dependencies,
            None,
        )
        .await?;
        // One attachment this Worker cannot build is skipped and named (#990),
        // as at the root: the nested Agent keeps every attachment it can run,
        // and a turn that never calls it is unaffected. A conversation paused
        // inside a child that can no longer be built is refused when it is
        // continued (`validate_continuation`), not here.
        for child in built.skipped {
            if self.skipped.len() >= MAX_SKIPPED_APPLICATION_CHILDREN {
                break;
            }
            if !self.skipped.contains(&child) {
                self.skipped.push(child);
            }
        }
        Ok(built.tools)
    }

    async fn build_nested_toolset(
        &mut self,
        references: Vec<ApplicationReference>,
        pipeline_children: Vec<MaterializedApplicationTool>,
        parent_identity: ApplicationIdentity,
        tier: usize,
    ) -> Result<
        (
            Option<Arc<dyn Toolset>>,
            ApplicationToolPresentationCatalog,
            ChildActionCapabilities,
        ),
        NativeAgentAssemblyError,
    > {
        if references.is_empty() && pipeline_children.is_empty() {
            return Ok((
                None,
                ApplicationToolPresentationCatalog::default(),
                ChildActionCapabilities::default(),
            ));
        }
        let mut tools: Vec<Arc<dyn Tool>> =
            Vec::with_capacity(references.len() + pipeline_children.len());
        let mut presentations = ApplicationToolPresentationCatalog::default();
        let mut action_caps = ChildActionCapabilities::default();
        for reference in references {
            let identity = reference.identity;
            let alias = reference.name.clone();
            let agent_type = reference.agent_type.clone();
            let assembled = match self.build(reference, tier + 1).await {
                Err(error) if is_suspended_child(&error) => {
                    if self.skipped.len() < MAX_SKIPPED_APPLICATION_CHILDREN {
                        self.skipped.push(SkippedApplicationChild {
                            agent_type: crate::toolkits::bounded_label(&agent_type),
                            name: crate::toolkits::bounded_label(&alias),
                            too_large: false,
                            suspended: true,
                        });
                    }
                    continue;
                }
                other => other?,
            };
            let application = match assembled {
                AssembledApplication::Built(application) => application,
                AssembledApplication::Refused(refused) => {
                    let entry = refused_application_tool(&refused, alias, agent_type);
                    presentations
                        .insert_runtime(
                            entry.tool.name().to_owned(),
                            entry.alias.clone(),
                            entry.agent_type.clone(),
                            entry.model_name.clone(),
                            entry.child_tools.clone(),
                            entry.guards(),
                        )
                        .map_err(|_| invalid_configuration())?;
                    tools.push(entry.tool);
                    continue;
                }
            };
            action_caps.merge(application.action_caps);
            let tool = Arc::new(ApplicationAgentTool::new(
                application.clone(),
                identity,
                self.event_sender.clone(),
                self.resume.clone(),
            ));
            presentations
                .insert_runtime(
                    tool.name().to_owned(),
                    alias,
                    agent_type,
                    application.model_name.clone(),
                    application.child_tools.clone(),
                    ApplicationToolGuardCatalogs::new(
                        application.sensitive_tools.clone(),
                        application.delegated_authorization.clone(),
                        application.internal_tools,
                    )
                    .with_delegation(Some(application.delegation.clone()))
                    .with_external_wait(application.waits_for_ci),
                )
                .map_err(|_| invalid_configuration())?;
            tools.push(tool);
        }
        for entry in pipeline_children {
            action_caps.merge(entry.action_caps);
            let guards = entry.guards();
            presentations
                .insert_runtime(
                    entry.tool.name().to_owned(),
                    entry.alias,
                    entry.agent_type,
                    entry.model_name,
                    entry.child_tools,
                    guards,
                )
                .map_err(|_| invalid_configuration())?;
            tools.push(entry.tool);
        }
        let name = format!("elitea_nested_{}", application_key(parent_identity));
        Ok((
            Some(Arc::new(BasicToolset::new(name, tools))),
            presentations,
            action_caps,
        ))
    }

    async fn materialize_non_application_toolsets(
        &self,
        frozen: &AdmittedToolSnapshot<'_>,
    ) -> Result<
        (
            Vec<Arc<dyn Toolset>>,
            SensitiveToolCatalog,
            DelegatedAuthorizationCatalog,
        ),
        NativeAgentAssemblyError,
    > {
        // A governed run (#1474): the nested agent's own frozen toolkits
        // redeem through the run's governed seam, as on an ordinary agent.
        let index_support = match self.index_tools.as_ref() {
            Ok(authority) => IndexToolSupport::Lent(authority),
            Err(reason) => IndexToolSupport::Withheld(*reason),
        };
        let super::governed_nested::NestedToolsets {
            configured: mut toolsets,
            mcp: mut mcp_toolsets,
            delegated_authorization,
            left_out,
        } = super::governed_nested::materialize_nested_toolsets(
            frozen,
            super::governed_nested::NestedToolsetInputs {
                authority: self.runtime_context,
                governed: self.materialization.governed(),
                policy: &self.policy,
                connector: &self.mcp_connector,
                mcp_tokens: self.mcp_tokens,
                artifacts: self.artifacts.as_ref(),
                index_tools: index_support,
            },
            &super::governed_nested::NestedErrorMapping {
                configured: toolset_error,
                mcp: mcp_toolset_error,
            },
        )
        .await?;
        // #3598: a toolkit the nested agent cannot use is left out of it and
        // named on the root's notice, as on an ordinary turn.
        self.materialization.record_left_out_toolkits(&left_out);
        let mut sensitive_tools = sensitive_tools_for_kind(
            frozen,
            FrozenToolKind::Configured,
            &toolsets,
            self.policy.as_ref(),
        )
        .await?;
        sensitive_tools.merge(
            sensitive_tools_for_kind(
                frozen,
                FrozenToolKind::Mcp,
                &mcp_toolsets,
                self.policy.as_ref(),
            )
            .await?,
        )?;
        toolsets.append(&mut mcp_toolsets);
        // ADR-0044 amendment 2: a card of this nested agent or parallel
        // branch shows the target of a call, as an ordinary pause does.
        let sensitive_tools =
            sensitive_tools.with_call_targets(super::sensitive_tools::call_targets(frozen));
        Ok((toolsets, sensitive_tools, delegated_authorization))
    }
}

/// The root's own toolkits limited to what the run principal may use
/// (ADR-0044 Amendment 1, `own ∩ P`): a toolkit the acting user, or the
/// mandate and project, may not use is dropped before any credential or
/// client exists. An ad hoc conversation's toolkits are bounded the same way.
/// A run whose command carries no principal bound is unchanged.
pub(in crate::agents) fn principal_bounded_snapshot<'a>(
    runtime_context: &ClaimBoundRuntimeContextAuthority,
    snapshot: AdmittedToolSnapshot<'a>,
) -> AdmittedToolSnapshot<'a> {
    let Some(principal) = runtime_context.delegation_policy().principal() else {
        return snapshot;
    };
    let before = snapshot.len();
    let bounded = snapshot.retain_principal(principal);
    if bounded.len() < before {
        tracing::warn!(
            event = "root_toolkits_bounded_by_principal",
            removed = before - bounded.len(),
            "the run's own toolkits exceed the run principal's authority and were removed"
        );
    }
    bounded
}

/// The run's root delegation scope: the root agent's own frozen grants under
/// the command's delegation policy. An ad hoc conversation's root holds no
/// toolkit constraint: the person chose its participants.
pub(in crate::agents) fn root_delegation_scope(
    runtime_context: &ClaimBoundRuntimeContextAuthority,
    kind: super::request::AgentExecutionKind,
    snapshot: &AdmittedToolSnapshot<'_>,
) -> DelegationScope {
    let grants = if kind == super::request::AgentExecutionKind::Adhoc {
        GrantSet::unconstrained()
    } else {
        GrantSet::from_snapshot(snapshot)
    };
    DelegationScope::root(Arc::clone(runtime_context.delegation_policy()), grants)
}

/// Narrow one delegated version's frozen tools against its caller (ADR-0044
/// decision 3). The outer error is an unreadable version; the inner one the
/// delegation's refusal.
pub(in crate::agents) fn narrow_version(
    caller: &DelegationScope,
    version: &mut Map<String, Value>,
    data_classes: &BTreeSet<String>,
    egress: &elitea_agent_runtime::egress::RunEgress,
    target_id: Option<ApplicationId>,
) -> Result<Result<Delegation, RefusedDelegation>, NativeAgentAssemblyError> {
    let tools = version
        .get_mut("tools")
        .and_then(Value::as_array_mut)
        .ok_or_else(invalid_configuration)?;
    // `target_id` is the saved agent or pipeline's id when the edge is known: an
    // approved delegation grant of that edge bounds it by `E(Y) ∪ G` (ADR-0044
    // amendment 1). Without one the delegation is what it was before grants.
    Ok(caller
        .delegate_edge(target_id, tools, data_classes, egress.policy())
        .map_err(|refused| *refused))
}

/// A refused delegation where no tool result can carry it: a graph node (a
/// pipeline node running a saved pipeline, or, FU-335, an Agent node or Map
/// member running a saved agent). The run ends with the authorization
/// terminal; the cause names the refusal code and the grant kind, and the log
/// names the grant. The error also carries the person's notice (edge kind
/// `pipeline_node`), which the lifecycle publishes before that terminal so the
/// chat shows the delegation notice and not only the generic failure (#2218),
/// and the refusal itself, which a saved pipeline offered as a tool answers
/// as its result instead. `graph_path` is the node's place in the graph.
pub(in crate::agents) fn delegation_refused_error(
    refused: &RefusedDelegation,
    graph_path: &str,
) -> NativeAgentAssemblyError {
    let refusal = &refused.refusal;
    tracing::warn!(
        event = "delegation_refused",
        refusal = %refusal.to_value(),
        "a graph node delegates to a saved agent or pipeline its caller may not run"
    );
    let detail = match refusal {
        DelegationRefusal::GrantMissing { kind, .. }
        | DelegationRefusal::PrincipalBound { kind, .. } => kind.as_str(),
        DelegationRefusal::DepthExceeded { .. } => "depth",
    };
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::AuthorizationFailed,
        "a graph node delegates to a saved agent or pipeline that needs a grant its caller does not hold, or is past the delegation depth",
    )
    .with_cause(refusal.code(), Some(detail))
    .with_delegation_notice(pipeline_node_notice(&refused.evidence, graph_path))
    .with_delegation_refusal(refused.clone())
}

/// The most bytes of a graph path a notice id carries before it is hashed
/// (Main and the clients bound the whole id to 128 bytes).
const NODE_NOTICE_PATH_BYTES: usize = 80;

/// The notice of a refused pipeline node: one per node, keyed by its graph
/// path, naming the node as the callee. A refusal `report` mode recorded and
/// did not enforce shows nothing: the node ran, and the run step's summary
/// is its only record. A binding with no graph path is not a node (a saved
/// pipeline bound as a participant), so it shows no node notice either.
pub(in crate::agents) fn pipeline_node_notice(
    evidence: &DelegationEvidence,
    graph_path: &str,
) -> Option<DelegationNotice> {
    if graph_path.is_empty() {
        return None;
    }
    let node = graph_path.rsplit('/').next().unwrap_or_default();
    let call_id = pipeline_node_notice_id(graph_path);
    evidence.notice(&NoticeContext {
        call_id: &call_id,
        callee_name: node,
        caller_name: None,
        edge_kind: "pipeline_node",
    })
}

/// `pipeline_node:<path>`, or, for a path past the bound (multi-byte names
/// count in bytes), its first bytes on a character boundary plus a digest of
/// the whole path, so two long paths never share an id.
fn pipeline_node_notice_id(graph_path: &str) -> String {
    use std::fmt::Write as _;
    if graph_path.len() <= NODE_NOTICE_PATH_BYTES {
        return format!("pipeline_node:{graph_path}");
    }
    let mut end = NODE_NOTICE_PATH_BYTES;
    while !graph_path.is_char_boundary(end) {
        end -= 1;
    }
    let digest = ring::digest::digest(&ring::digest::SHA256, graph_path.as_bytes());
    let suffix = digest.as_ref()[..6]
        .iter()
        .fold(String::new(), |mut hex, byte| {
            let _ = write!(hex, "{byte:02x}");
            hex
        });
    format!("pipeline_node:{}~{suffix}", &graph_path[..end])
}

/// A saved agent its caller may not delegate to, offered with its refusal.
fn refused_application(
    reference: &ApplicationReference,
    version: &Map<String, Value>,
    refused: RefusedDelegation,
) -> Result<AssembledApplication, NativeAgentAssemblyError> {
    tracing::warn!(
        event = "delegation_refused",
        application_id = %reference.identity.0,
        version_id = %reference.identity.1,
        code = refused.refusal.code(),
        "a delegated saved agent needs a grant its caller does not hold, or is past the depth"
    );
    Ok(AssembledApplication::Refused(Arc::new(
        RefusedApplication {
            name: application_tool_name(reference.identity),
            description: application_description(reference, &[]),
            variables: super::variables::AgentCallVariables::admit(version)?,
            refusal: refused.refusal,
            evidence: refused.evidence,
        },
    )))
}

/// The tool a refused saved agent is offered as.
fn refused_application_tool(
    refused: &RefusedApplication,
    alias: String,
    agent_type: String,
) -> MaterializedApplicationTool {
    MaterializedApplicationTool {
        agent_type,
        saved_agent_fingerprint: None,
        model_name: REFUSED_DELEGATION_MODEL.to_owned(),
        child_tools: ApplicationToolPresentationCatalog::default(),
        sensitive_tools: SensitiveToolCatalog::default(),
        delegated_authorization: DelegatedAuthorizationCatalog::default(),
        internal_tools: InternalToolCatalog::default(),
        waits_for_ci: false,
        delegation: Some(refused.evidence.clone()),
        member: None,
        tool_pipeline_refusal: None,
        action_caps: ChildActionCapabilities::default(),
        has_fanout: false,
        tool: Arc::new(
            DelegationRefusedTool::new(
                refused.name.clone(),
                refused.description.clone(),
                refused.variables.schema_properties(),
                refused.refusal.clone(),
            )
            .naming_agent(&alias),
        ),
        alias,
    }
}

/// The tool a refused saved pipeline is offered as.
fn refused_pipeline_tool(
    reference: &super::application_pipeline::PipelineChildReference,
    refused: RefusedDelegation,
) -> MaterializedApplicationTool {
    tracing::warn!(
        event = "delegation_refused",
        application_id = %reference.identity.0,
        version_id = %reference.identity.1,
        code = refused.refusal.code(),
        "a delegated saved pipeline needs a grant its caller does not hold, or is past the depth"
    );
    MaterializedApplicationTool {
        alias: reference.alias.clone(),
        agent_type: "pipeline".to_owned(),
        saved_agent_fingerprint: None,
        model_name: REFUSED_DELEGATION_MODEL.to_owned(),
        child_tools: ApplicationToolPresentationCatalog::default(),
        sensitive_tools: SensitiveToolCatalog::default(),
        delegated_authorization: DelegatedAuthorizationCatalog::default(),
        internal_tools: InternalToolCatalog::default(),
        waits_for_ci: false,
        delegation: Some(refused.evidence),
        member: None,
        tool_pipeline_refusal: None,
        action_caps: ChildActionCapabilities::default(),
        has_fanout: false,
        tool: Arc::new(
            DelegationRefusedTool::new(
                application_tool_name(reference.identity),
                pipeline_tool_description(&reference.alias, reference.description.as_deref()),
                Map::new(),
                refused.refusal,
            )
            .naming_agent(&reference.alias),
        ),
    }
}

/// The presentation's model label of a refused delegation: no model runs.
pub(crate) const REFUSED_DELEGATION_MODEL: &str = "delegation-refused";

/// The tool result of a refused delegation: the same `error` and `failure`
/// shape a failed child answers, with the typed refusal beside it.
pub(crate) fn delegation_refusal_result(refusal: &DelegationRefusal) -> Value {
    let message = refusal.message();
    json!({
        "error": message,
        "failure": {
            "code": refusal.code(),
            "message": message,
            "recoverable": false,
            "retryable": false,
            "recovery_action": "ask_administrator",
            "guidance": "The platform refused this delegation before the child ran. Do not call it again in this run. Tell the person which grant is missing; an administrator grants it to the calling agent, or removes it from the delegated one.",
            "partial_output_available": false,
            "partial_output": null,
        },
        "delegation_refusal": refusal.to_value(),
    })
}

/// [`delegation_refusal_result`] naming the delegated agent and the tool the
/// parent called (C0 #4112), so a refused delegation, a fourth tier past the
/// depth included, never reads as a bare code.
pub(crate) fn named_delegation_refusal_result(
    refusal: &DelegationRefusal,
    agent: &str,
    tool: &str,
) -> Value {
    let mut result = delegation_refusal_result(refusal);
    let message = format!(
        "{} The nested agent \"{agent}\" (tool {tool}) was not run.",
        refusal.message()
    );
    result["error"] = json!(message);
    result["failure"]["message"] = json!(message);
    result["agent"] = json!(agent);
    result["tool"] = json!(tool);
    result
}

/// A delegated saved agent or pipeline the run may not call (ADR-0044
/// decision 3). Calling it answers [`delegation_refusal_result`]: a tool
/// result the model reads, recorded as the delegation step, never a run
/// failure.
pub(crate) struct DelegationRefusedTool {
    name: String,
    description: String,
    properties: Map<String, Value>,
    refusal: DelegationRefusal,
    /// The name the person gave the delegated agent or pipeline, when known.
    agent: Option<String>,
}

impl DelegationRefusedTool {
    pub(crate) const fn new(
        name: String,
        description: String,
        properties: Map<String, Value>,
        refusal: DelegationRefusal,
    ) -> Self {
        Self {
            name,
            description,
            properties,
            refusal,
            agent: None,
        }
    }

    /// The refusal names the delegated agent (C0 #4112): the model and the
    /// person read which agent, and which tool, was not run.
    #[must_use]
    pub(crate) fn naming_agent(mut self, agent: &str) -> Self {
        self.agent = Some(crate::toolkits::bounded_label(agent));
        self
    }
}

#[async_trait]
impl Tool for DelegationRefusedTool {
    fn name(&self) -> &str {
        &self.name
    }

    fn description(&self) -> &str {
        &self.description
    }

    fn parameters_schema(&self) -> Option<Value> {
        let mut properties = Map::from_iter([(
            "task".to_owned(),
            json!({"type": "string", "description": "The task for the delegated agent."}),
        )]);
        properties.extend(self.properties.clone());
        Some(json!({
            "type": "object",
            "properties": properties,
            "required": ["task"],
        }))
    }

    async fn execute(
        &self,
        _ctx: Arc<dyn ToolContext>,
        _arguments: Value,
    ) -> adk_rust::Result<Value> {
        tracing::info!(
            event = "delegation_refused_call",
            code = self.refusal.code(),
            "a refused delegation was called; the refusal is its result"
        );
        Ok(match &self.agent {
            Some(agent) => named_delegation_refusal_result(&self.refusal, agent, &self.name),
            None => delegation_refusal_result(&self.refusal),
        })
    }
}

#[derive(Clone)]
struct ApplicationReference {
    identity: ApplicationIdentity,
    name: String,
    description: Option<String>,
    agent_type: String,
    project_id: Option<ProjectId>,
}

/// The typed cause of a saved agent a suspension covers: Main answered
/// `FailedPrecondition` to the read of its definition.
pub(crate) const SUSPENDED_CHILD_CODE: &str = "application.suspended";

/// The assembly error of a sub-agent that is suspended. A caller that can
/// leave the sub-agent out does (`is_suspended_child`); a pipeline node that
/// runs it fails with this error.
pub(crate) fn suspended_child() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::AuthorizationFailed,
        "this agent is suspended",
    )
    .with_cause(SUSPENDED_CHILD_CODE, None)
}

/// Whether `error` is a suspended sub-agent (see [`suspended_child`]).
pub(crate) fn is_suspended_child(error: &NativeAgentAssemblyError) -> bool {
    error
        .cause()
        .is_some_and(|cause| cause.code() == SUSPENDED_CHILD_CODE)
}

/// Whether a run goes on without the attached agent that failed with `error`.
fn can_be_left_out(error: &NativeAgentAssemblyError) -> bool {
    is_composition_size(error) || is_suspended_child(error)
}

/// The assembly error of a failed read of a sub-agent's definition: a
/// suspended agent is its own cause, every other failure keeps its mapping.
pub(crate) fn definition_read_error(error: RuntimeContextError) -> NativeAgentAssemblyError {
    match error {
        RuntimeContextError::Rejected(_) => suspended_child(),
        other => NativeAgentAssemblyError::from(other),
    }
}

/// One attached application child this worker cannot build, kept so the run
/// can SAY so (#973).
#[derive(Clone, Debug, Eq, Ord, PartialEq, PartialOrd)]
pub(crate) struct SkippedApplicationChild {
    /// The child's own `agent_type` — `pipeline` in every case measured, and
    /// `predict` for the other shape the picker can reach.
    pub(crate) agent_type: String,
    /// The alias the parent stores, which is the name the user picked.
    pub(crate) name: String,
    /// Left out because it does not fit the composition's byte budget, not because this
    /// worker cannot build its type.
    pub(crate) too_large: bool,
    /// Left out because an administrator stopped this agent: Main refused to
    /// serve its definition (the kill switch covers an agent's runs as a
    /// sub-agent too). The parent goes on without it.
    pub(crate) suspended: bool,
}

/// The attached application children whose `agent_type` this worker does not
/// execute, in a stable (type, name) order.
///
/// #973: the agent editor's tool picker OFFERS pipelines — it runs a second
/// listing with `agents_type: 'pipeline'` — and the relation route stores the
/// reference on the parent version. This worker builds only `agent` children
/// (a stored pipeline is a graph the pipeline assembler owns, not an
/// `LlmAgent` this module can compile), and it used to REFUSE the whole
/// assembly over one: the refusal landed during assembly, before any model
/// call, so a single attached pipeline killed EVERY turn of that agent,
/// including the turns that never mentioned it. Nothing told the user what
/// they had broken.
///
/// The child is now skipped and reported, which is the same honest degrade
/// `swarm` and the other recognized-and-unimplemented internal tools already
/// take (#866, `InternalToolCatalog::skipped_platform_tools`): the agent keeps
/// working, the tool it cannot build is simply not offered to the model, and
/// the run carries one notice naming it. The capability itself — compiling a
/// pipeline child as a sub-graph tool whose HITL node surfaces through the
/// parent — remains #973's open half.
///
/// The python (SDK) worker builds these children, so the attachment is NOT
/// refused upstream: `elitea_sdk`'s application toolkit takes an `agent_type`
/// of `agent`, `pipeline` or `predict` (runtime/toolkits/application.py), and
/// the assistant's own "non-pipeline agents cannot have pipelines as toolkits"
/// check is commented out (runtime/langchain/assistant.py). Refusing the
/// relation write or hiding pipelines in the picker would therefore take a
/// working capability away from every SDK-worker deployment.
pub(crate) fn skipped_application_children(
    snapshot: &AdmittedToolSnapshot<'_>,
    selected_aliases: Option<&BTreeSet<String>>,
    pipelines_admitted: bool,
) -> Vec<SkippedApplicationChild> {
    let mut skipped = BTreeSet::new();
    for reference in snapshot
        .iter()
        .filter(|reference| reference.kind() == FrozenToolKind::Application)
        .filter(|reference| {
            selected_aliases.is_none_or(|aliases| aliases.contains(reference.toolkit_name()))
        })
    {
        let Some(agent_type) = reference.application_agent_type() else {
            continue;
        };
        if agent_type == SUPPORTED_APPLICATION_AGENT_TYPE
            || (pipelines_admitted && agent_type == PIPELINE_APPLICATION_AGENT_TYPE)
        {
            continue;
        }
        if skipped.len() >= MAX_SKIPPED_APPLICATION_CHILDREN {
            break;
        }
        skipped.insert(SkippedApplicationChild {
            agent_type: crate::toolkits::bounded_label(agent_type),
            name: crate::toolkits::bounded_label(reference.toolkit_name()),
            too_large: false,
            suspended: false,
        });
    }
    skipped.into_iter().collect()
}

/// One deterministic line per skipped child, in the same shape
/// `InternalToolCatalog::skipped_tools_notice_text` writes: the set decides the
/// text, never the order the version listed them in, so two otherwise
/// identical turns cannot produce two different notices.
pub(crate) fn skipped_application_children_notice_text(
    skipped: &[SkippedApplicationChild],
) -> Option<String> {
    if skipped.is_empty() {
        return None;
    }
    let mut lines = skipped
        .iter()
        .map(|child| {
            if child.suspended {
                format!(
                    "attached {} '{}' is suspended",
                    child.agent_type, child.name
                )
            } else if child.too_large {
                format!(
                    "attached {} '{}' is too large to load with the other attachments",
                    child.agent_type, child.name
                )
            } else {
                format!(
                    "attached {} '{}' is not available on this worker",
                    child.agent_type, child.name
                )
            }
        })
        .collect::<Vec<_>>();
    lines.sort_unstable();
    lines.dedup();
    Some(crate::toolkits::capped_notice_lines(lines, 32))
}

fn application_references(
    snapshot: &AdmittedToolSnapshot<'_>,
    selected_aliases: Option<&BTreeSet<String>>,
) -> Result<Vec<ApplicationReference>, NativeAgentAssemblyError> {
    let mut seen = HashSet::new();
    let mut references = Vec::new();
    for reference in snapshot
        .iter()
        .filter(|reference| reference.kind() == FrozenToolKind::Application)
        .filter(|reference| {
            selected_aliases.is_none_or(|aliases| aliases.contains(reference.toolkit_name()))
        })
        // #973: a child this worker cannot build is SKIPPED here rather than
        // failing the assembly below. `skipped_application_children` reports
        // the same set to the run's notice; the `agent_type` guard in
        // `ApplicationAssemblyState::build` stays as the invariant for any
        // other caller.
        .filter(|reference| {
            reference.application_agent_type() == Some(SUPPORTED_APPLICATION_AGENT_TYPE)
        })
    {
        let identity = reference
            .application_identity()
            .ok_or_else(invalid_configuration)?;
        if seen.insert(identity) {
            references.push(ApplicationReference {
                identity,
                name: reference.toolkit_name().to_owned(),
                description: reference.application_description().map(str::to_owned),
                agent_type: reference
                    .application_agent_type()
                    .ok_or_else(invalid_configuration)?
                    .to_owned(),
                project_id: reference.application_project_id(),
            });
        }
    }
    Ok(references)
}

fn configured_capabilities(snapshot: &AdmittedToolSnapshot<'_>) -> Vec<String> {
    let mut seen = HashSet::new();
    snapshot
        .iter()
        .filter(|reference| reference.kind() != FrozenToolKind::Application)
        .filter_map(|reference| {
            let label = reference.toolkit_name();
            if seen.len() >= MAX_DESCRIPTION_CAPABILITIES || !seen.insert(label.to_owned()) {
                None
            } else {
                Some(label.to_owned())
            }
        })
        .collect()
}

/// A short, stable key of one saved application version. The two GUIDs are
/// 72 characters of text, which does not fit the 64 characters that model
/// providers allow in a tool name, so the key is the head of a SHA-256 over
/// their canonical text (96 bits).
fn application_key(identity: ApplicationIdentity) -> String {
    let mut context = ring::digest::Context::new(&ring::digest::SHA256);
    context.update(b"elitea.application-tool-key.v1\0");
    context.update(identity.0.to_string().as_bytes());
    context.update(identity.1.to_string().as_bytes());
    context
        .finish()
        .as_ref()
        .iter()
        .take(12)
        .fold(String::with_capacity(24), |mut key, byte| {
            use std::fmt::Write as _;
            let _ = write!(key, "{byte:02x}");
            key
        })
}

pub(crate) fn application_tool_name(identity: ApplicationIdentity) -> String {
    format!("elitea_agent_{}", application_key(identity))
}

fn application_description(reference: &ApplicationReference, capabilities: &[String]) -> String {
    let mut description = format!(
        "Delegate a self-contained task to the saved Elitea agent '{}'. Use this tool when that agent's purpose and configured capabilities match the work; include all context needed in task.",
        reference.name
    );
    if let Some(base) = reference
        .description
        .as_deref()
        .filter(|value| !value.is_empty())
    {
        push_bounded(&mut description, " Purpose: ", base);
    }
    if !capabilities.is_empty() {
        push_bounded(
            &mut description,
            " Configured capabilities: ",
            &capabilities.join(", "),
        );
    }
    push_bounded(
        &mut description,
        " ",
        "The child runs its own frozen instructions, model ownership, and toolsets and returns its final response.",
    );
    description
}

fn push_bounded(target: &mut String, separator: &str, value: &str) {
    let available = MAX_AGENT_DESCRIPTION_BYTES.saturating_sub(target.len());
    if available <= separator.len() {
        return;
    }
    target.push_str(separator);
    let remaining = MAX_AGENT_DESCRIPTION_BYTES.saturating_sub(target.len());
    if value.len() <= remaining {
        target.push_str(value);
        return;
    }
    let boundary = value
        .char_indices()
        .map(|(index, _)| index)
        .take_while(|index| *index <= remaining)
        .last()
        .unwrap_or(0);
    target.push_str(&value[..boundary]);
}

#[derive(Clone)]
struct LazyNestedAgent {
    name: String,
    description: String,
    profile: OrdinaryNoToolProfile,
    toolsets: Vec<Arc<dyn Toolset>>,
    /// What this agent's `read_tools` and `call_tool` share with its model
    /// (ADR-0073).
    tool_surface: Arc<ToolSurfaceControl>,
    model_facade: Arc<ModelFacade>,
    elitea_context: Arc<ClaimScopedEliteaContext>,
    sub_agents: Vec<Arc<dyn Agent>>,
    sensitive_tool_names: Vec<String>,
    /// The "read untrusted, then act" candidates (ADR-0043 decision 4):
    /// confirmed by `untrusted_act_gate` only after an untrusted read.
    gated_tool_names: Vec<String>,
    tool_call_gate: Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>>,
    delegated_authorization: DelegatedAuthorizationCatalog,
    internal_tools: InternalToolCatalog,
    parallel_applications: bool,
    model_scopes: Option<ModelScopeSessions>,
    /// The run's egress policy, for delegated-auth discovery (#1490).
    egress: Arc<elitea_agent_runtime::egress::RunEgress>,
    /// The run's caps meter (ADR-0041 decision 3): a nested agent's model
    /// turns count toward the run's.
    run_caps: Arc<elitea_agent_runtime::run_caps::RunCapsMeter>,
    /// The platform preamble (ADR-0043): a nested agent's model calls get it
    /// like the root agent's.
    preamble: Arc<str>,
    steering_lease: Option<Arc<dyn crate::state::StateWriterLease>>,
    /// ADR-0045 Amendment 1: the run's wait state when this agent's GitHub
    /// toolkits offer `wait_for_ci`. An admitted wait ends this agent's turn
    /// paused, and its pause parks the whole run through its parent.
    external_waits: Option<Arc<elitea_agent_runtime::toolkits::ExternalWaitState>>,
}

#[async_trait]
impl Agent for LazyNestedAgent {
    fn name(&self) -> &str {
        &self.name
    }

    fn description(&self) -> &str {
        &self.description
    }

    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        &self.sub_agents
    }

    async fn run(&self, ctx: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        let model = self.bind_model()?;
        let checkpoint = self.context_checkpoint(&model, None)?;
        let agent = self.build_agent(
            model.provider_model(),
            self.toolsets.clone(),
            self.delegated_authorization.clone(),
            checkpoint,
        )?;
        agent.run(ctx).await
    }
}

struct PreparedChildApplicationResume {
    agent: Arc<dyn Agent>,
    user_content: Content,
    run_config: RunConfig,
    children: Option<HashMap<String, ChildApplicationResume>>,
}

impl LazyNestedAgent {
    fn bind_model(&self) -> adk_rust::Result<BoundModelFacade> {
        let invocation = ModelInvocation {
            response_schema: self
                .profile
                .output_contract()
                .and_then(|contract| contract.response_schema().cloned()),
            allow_text_continuation: false,
            context_budget: self.profile.context_budget(),
            model_name: self.profile.model_name().to_owned(),
            system_instruction: self.profile.instructions().to_owned(),
            max_tokens: self.profile.max_tokens(),
            reasoning_effort: self.profile.reasoning_effort().map(model_reasoning_effort),
            reasoning: self.profile.model_reasoning(),
            temperature: self.profile.temperature(),
            // A truncated final answer has its own bounded continuation allowance.
            // ADK still admits only step_limit logical model/tool iterations.
            max_model_turns: self.profile.step_limit()
                + crate::agents::request::MAX_OUTPUT_CONTINUATION_CALLS,
            run_caps: Some(Arc::clone(&self.run_caps)),
            preamble: Some(Arc::clone(&self.preamble)),
            tool_surface: Some(Arc::clone(&self.tool_surface)),
        };
        let adapter = match self.profile.model_provider() {
            OrdinaryModelProvider::OpenAiChat => ModelAdapterKind::OpenAiCompatible,
            OrdinaryModelProvider::NativeAnthropic => ModelAdapterKind::Anthropic,
        };
        self.model_facade
            .bind_with_summary(
                adapter,
                self.elitea_context.as_ref(),
                self.profile.model_project_id(),
                invocation,
                self.profile.summary_model(),
            )
            .map(|bound| {
                // The child's own contract (ADR-0043 decision 2): a violation
                // ends the child's call as a typed failure.
                bound.with_output_contract(
                    self.profile.output_contract().cloned(),
                    crate::agents::output_contract_model::ContractStepScope {
                        execution_id: self.elitea_context.execution_id().to_owned(),
                        node_id: String::new(),
                    },
                )
            })
            .map_err(model_error)
    }

    fn context_checkpoint(
        &self,
        model: &BoundModelFacade,
        replay_marker: Option<Content>,
    ) -> adk_rust::Result<Option<Arc<ScopedModelCheckpoint>>> {
        let plan = match self.profile.context_management() {
            ContextManagementPlan::Disabled => None,
            ContextManagementPlan::Summarize(plan) => Some(plan),
        };
        let storage = self
            .model_scopes
            .as_ref()
            .ok_or_else(agent_configuration_error)?;
        Ok(Some(
            storage.checkpoint_with_steering(
                plan,
                model.request_budget(),
                model
                    .summarization_model()
                    .ok_or_else(agent_configuration_error)?,
                replay_marker,
                model.durable_completion(),
                current_child_turn_steering(),
            ),
        ))
    }

    fn build_agent(
        &self,
        model: Arc<dyn adk_rust::Llm>,
        toolsets: Vec<Arc<dyn Toolset>>,
        mut authorization: DelegatedAuthorizationCatalog,
        checkpoint: Option<Arc<ScopedModelCheckpoint>>,
    ) -> adk_rust::Result<Arc<dyn Agent>> {
        let (model, toolsets) =
            crate::toolkits::bind_authorization_model_tools(model, toolsets, &mut authorization)?;
        let toolsets = match &checkpoint {
            Some(checkpoint) => {
                let guarded = self
                    .sensitive_tool_names
                    .iter()
                    .chain(&self.gated_tool_names)
                    .map(String::as_str)
                    .chain(authorization.tool_names())
                    .chain([ASK_USER_TOOL_NAME])
                    .map(str::to_owned)
                    .collect();
                checkpoint.record_read_only(toolsets, &guarded)
            }
            None => toolsets,
        };
        let model = checkpoint.as_ref().map_or_else(
            || model.clone(),
            |checkpoint| checkpoint.clone().delegation_model(model.clone()),
        );
        // Every child model step of the invocation stops after a failed dispatch
        // record. Outermost, so no replay layer (a pending delegation, a saved
        // output prefix) emits past it.
        let model = match self.model_scopes.as_ref() {
            Some(scopes) => scopes.dispatch_abort().guard(model),
            None => model,
        };
        let mut builder = LlmAgentBuilder::new(self.name.clone())
            .description(self.description.clone())
            .model(model)
            .generate_content_config(GenerateContentConfig {
                temperature: self.profile.temperature(),
                max_output_tokens: self
                    .profile
                    .max_tokens()
                    .and_then(|value| i32::try_from(value).ok()),
                ..GenerateContentConfig::default()
            })
            .max_iterations(self.profile.step_limit())
            .answer_at_step_limit(elitea_agent_runtime::step_limit::ANSWER_INSTRUCTION)
            .free_iteration(self.tool_surface.free_iteration())
            .disallow_transfer_to_parent(true)
            .disallow_transfer_to_peers(true);
        builder = self.profile.instruction_plan().bind_builder(builder);
        if let Some(checkpoint) = &checkpoint {
            builder = checkpoint.clone().bind(builder);
        }
        for toolset in toolsets
            .into_iter()
            .chain(self.profile.instruction_plan().toolsets())
        {
            builder = builder.toolset(toolset);
        }
        for tool_name in self
            .sensitive_tool_names
            .iter()
            .filter(|name| !authorization.is_declined(name))
        {
            builder = builder.require_tool_confirmation(tool_name);
        }
        for tool_name in authorization.tool_names() {
            builder = builder.require_tool_confirmation(tool_name);
        }
        if let Some(gate) = &self.tool_call_gate {
            builder = builder.tool_call_confirmation(Arc::clone(gate));
        }
        if let Some(steering) = current_child_turn_steering() {
            let source: Arc<dyn adk_rust::agent::SteeringSource> = steering;
            builder = builder.steering_source(source);
        }
        if self.parallel_applications && self.profile.instruction_plan().is_empty() {
            builder = builder.tool_execution_strategy(ToolExecutionStrategy::Parallel);
        }
        let agent = builder
            .build()
            .map(|agent| Arc::new(agent) as Arc<dyn Agent>)
            .map_err(|_| agent_configuration_error())?;
        let agent = checkpoint.map_or_else(
            || agent.clone(),
            |checkpoint| checkpoint.wrap(agent.clone()),
        );
        let agent = self.profile.instruction_plan().wrap(agent);
        let agent = delegated_authorization_agent(agent, authorization, Arc::clone(&self.egress));
        // ADR-0045 Amendment 1: an admitted `wait_for_ci` of this nested agent
        // ends its turn paused once its other calls finish; the pause is
        // forwarded through its parent and parks the whole run.
        Ok(super::external_wait::external_wait_pause_agent(
            clarifying_question_agent(agent, self.internal_tools),
            self.external_waits.clone(),
        ))
    }

    fn prepare_resume(
        &self,
        action: ChildApplicationResumeAction,
        held: &[super::turn_hold::HeldCall],
        sensitive_tools: &SensitiveToolCatalog,
    ) -> adk_rust::Result<PreparedChildApplicationResume> {
        match action {
            // A pipeline continuation cannot reach an AGENT child: the two are
            // built by different materializers and keyed by different tools, so
            // arriving here means the resume was routed to the wrong child.
            ChildApplicationResumeAction::Pipeline(_)
            | ChildApplicationResumeAction::PipelineStatic(_)
            | ChildApplicationResumeAction::PipelineDescendants(_)
            | ChildApplicationResumeAction::PipelineFanoutWake { .. }
            | ChildApplicationResumeAction::Retained(_)
            | ChildApplicationResumeAction::RetainedPipeline(_) => {
                Err(application_event_channel_error())
            }
            ChildApplicationResumeAction::Direct(decision) => {
                let mut authorization = self.delegated_authorization.clone();
                decision.restore_authorization_scope(&mut authorization);
                let replay = if decision.is_delegated_authorization() {
                    (*decision).into_delegated_authorization_replay(&mut authorization)
                } else if decision.is_clarifying_question() {
                    (*decision).into_clarifying_question_replay()
                } else if decision.is_external_condition() {
                    (*decision).into_external_condition_replay()
                } else {
                    (*decision).into_direct_replay(sensitive_tools)
                }
                .map_err(|error| direct_hitl_execution_error(&error))?;
                let bound = self.bind_model()?;
                let replay_pending = replay.emits_pending_call();
                // An approved sensitive-tool replay journals each call that may not
                // simply run again in the root session first, so a later
                // continuation never runs it twice and serves its recorded outcome
                // instead. A call that can re-run costs no journal writes; a
                // clarifying or authorization continuation journals nothing, and no
                // tool of either starts after the invocation's stop.
                let journal = self
                    .model_scopes
                    .as_ref()
                    .and_then(ModelScopeSessions::dispatch_journal);
                let (model, run_input, toolsets) = replay
                    .bind(bound.provider_model())
                    .into_parts(
                        self.toolsets.clone(),
                        journal.as_ref(),
                        super::dispatch_journal::JournalOutcomes::Recorded,
                        sensitive_tools,
                    )
                    .map_err(|_| agent_configuration_error())?;
                let (user_content, run_config) = run_input.into_parts();
                let checkpoint = self
                    .context_checkpoint(&bound, Some(user_content.clone()))?
                    .map(|checkpoint| checkpoint.with_replay_pending(replay_pending));
                Ok(PreparedChildApplicationResume {
                    agent: self.build_agent(model, toolsets, authorization, checkpoint)?,
                    user_content,
                    run_config,
                    children: None,
                })
            }
            ChildApplicationResumeAction::Nested(children) => {
                let calls =
                    merged_replay_calls(&children, held).map_err(nested_resume_execution_error)?;
                let interrupt_ids =
                    resume_interrupt_ids(&children).map_err(nested_resume_execution_error)?;
                let user_content = nested_resume_user_content(&interrupt_ids);
                let batch = application_replay_batch(&children, &interrupt_ids)
                    .map_err(nested_resume_execution_error)?
                    .with_held(held);
                let bound = self.bind_model()?;
                let checkpoint = self.context_checkpoint(&bound, Some(user_content.clone()))?;
                let model: Arc<dyn Llm> = Arc::new(ApplicationReplayModel {
                    delegate: bound.provider_model(),
                    state: AtomicU8::new(REPLAY_APPLICATIONS_PENDING),
                    calls,
                    batch,
                    previous_markers: Vec::new(),
                    replay_marker: user_content.clone(),
                    owner: None,
                });
                Ok(PreparedChildApplicationResume {
                    agent: self.build_agent(
                        model,
                        self.toolsets.clone(),
                        self.delegated_authorization.clone(),
                        checkpoint,
                    )?,
                    user_content,
                    run_config: confirm_held_for_sensitive_tools(
                        application_run_config(),
                        held,
                        sensitive_tools,
                    ),
                    children: Some(children),
                })
            }
        }
    }
}

struct TurnHoldInvocationGuard {
    hold: super::turn_hold::TurnHold,
    invocation_id: String,
}

impl Drop for TurnHoldInvocationGuard {
    fn drop(&mut self) {
        self.hold.clear_invocation(&self.invocation_id);
    }
}

struct ApplicationAgentTool {
    application: Arc<BuiltApplication>,
    identity: ApplicationIdentity,
    event_sender: Option<ApplicationEventSender>,
    resume: Option<ApplicationResumeCoordinator>,
    tool_name_override: Option<String>,
}

/// One saved Agent invoked once per fan-out member (T-2A3). A Map applies one
/// worker to N items concurrently, like `LangGraph`'s `Send`: each item is its own
/// invocation with its own event channel and receiver, over the one built
/// application (its agent, toolsets, model handle and catalogs stay shared
/// behind `Arc`, never rebuilt per item). The node's resume coordinator stays
/// shared: it is keyed by invocation and call, and each item's call is its own.
#[derive(Clone)]
pub(crate) struct ScopedAgentMember(Arc<BuiltApplication>, ApplicationIdentity);

impl ScopedAgentMember {
    pub(crate) fn has_http_nodes(&self) -> bool {
        self.0.action_caps.has(ChildActionCapabilities::HTTP)
    }

    pub(crate) fn has_db_nodes(&self) -> bool {
        self.0.action_caps.has(ChildActionCapabilities::DB)
    }

    pub(crate) fn has_code_nodes(&self) -> bool {
        self.0.action_caps.has(ChildActionCapabilities::CODE)
    }

    pub(crate) fn has_code_debug(&self) -> bool {
        self.0.action_caps.has(ChildActionCapabilities::CODE_DEBUG)
    }

    pub(crate) fn has_code_workspace(&self) -> bool {
        self.0
            .action_caps
            .has(ChildActionCapabilities::CODE_WORKSPACE)
    }

    pub(crate) fn has_platform_broker(&self) -> bool {
        self.0
            .action_caps
            .has(ChildActionCapabilities::PLATFORM_BROKER)
    }

    /// A fresh tool and runtime projection for one member's invocation. The
    /// channel keeps the bound every Agent channel has.
    pub(super) fn bind(
        &self,
        presentations: ApplicationToolPresentationCatalog,
        resume: ApplicationResumeCoordinator,
    ) -> (
        Arc<dyn Tool>,
        super::session::ApplicationRuntimeProjection,
        ApplicationEventSender,
    ) {
        let (sender, receiver) = mpsc::channel(APPLICATION_EVENT_CHANNEL_CAPACITY);
        let tool: Arc<dyn Tool> = Arc::new(ApplicationAgentTool::new(
            Arc::clone(&self.0),
            self.1,
            Some(sender.clone()),
            Some(resume.clone()),
        ));
        let events = ApplicationEventReceiver {
            inner: Arc::new(Mutex::new(Some(receiver))),
        };
        (
            tool,
            super::session::ApplicationRuntimeProjection::streaming(presentations, events, resume),
            sender,
        )
    }
}

impl ApplicationAgentTool {
    fn new(
        application: Arc<BuiltApplication>,
        identity: ApplicationIdentity,
        event_sender: Option<ApplicationEventSender>,
        resume: Option<ApplicationResumeCoordinator>,
    ) -> Self {
        Self {
            application,
            identity,
            event_sender,
            resume,
            tool_name_override: None,
        }
    }

    fn with_tool_name_override(mut self, name: String) -> Self {
        self.tool_name_override = Some(name);
        self
    }
}

#[async_trait]
impl Tool for ApplicationAgentTool {
    fn name(&self) -> &str {
        self.tool_name_override
            .as_deref()
            .unwrap_or_else(|| self.application.agent.name())
    }

    fn description(&self) -> &str {
        self.application.agent.description()
    }

    fn parameters_schema(&self) -> Option<Value> {
        let mut schema = json!({
            "type": "object",
            "properties": {
                "task": {
                    "type": "string",
                    "minLength": 1,
                    "maxLength": MAX_APPLICATION_TASK_BYTES,
                    "description": "Required self-contained task for this saved agent. Include all context the child needs; maximum 240 KiB UTF-8."
                }
            },
            "required": ["task"],
            "additionalProperties": false
        });
        if let Some(properties) = schema.get_mut("properties").and_then(Value::as_object_mut) {
            properties.extend(self.application.variables.schema_properties());
        }
        Some(schema)
    }

    fn response_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "properties": {
                "response": {"type": "string"},
                "error": {"type": "string"},
                "failure": {
                    "type": "object",
                    "description": "A failed child result. Read recovery guidance before continuing.",
                    "properties": {
                        "code": {"type": "string"},
                        "message": {"type": "string"},
                        "recoverable": {"type": "boolean"},
                        "retryable": {"type": "boolean"},
                        "recovery_action": {"type": "string"},
                        "guidance": {"type": "string"},
                        "partial_output_available": {"type": "boolean"},
                        "partial_output": {"type": ["string", "null"]}
                    },
                    "required": ["code", "message", "recoverable", "retryable", "recovery_action", "guidance", "partial_output_available", "partial_output"],
                    "additionalProperties": false
                }
            },
            "oneOf": [{"required": ["response"]}, {"required": ["error", "failure"]}],
            "additionalProperties": false
        }))
    }

    async fn execute(
        &self,
        ctx: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let span = tracing::info_span!(
            "agent.nested_application.invoke",
            application_id = %self.identity.0,
            version_id = %self.identity.1,
            invocation_id = %ctx.invocation_id(),
            function_call_id = %ctx.function_call_id(),
            outcome = tracing::field::Empty,
            error_code = tracing::field::Empty,
        );
        // Boxed like the nested pipeline tool: a nesting level keeps no child state machine on
        // the polling thread's stack.
        let result = Box::pin(self.invoke_child(ctx, arguments))
            .instrument(span.clone())
            .await;
        match &result {
            Ok(result) if result.get("error").is_some() => {
                span.record("outcome", "failed");
                span.record("error_code", "model.output_continuation_failed");
            }
            Ok(_) => {
                span.record("outcome", "succeeded");
            }
            Err(error) => {
                span.record("outcome", "failed");
                span.record("error_code", error.code);
            }
        }
        result
    }
}

impl ApplicationAgentTool {
    /// ADR-0058 E1.16 (option B): a pipeline Agent node builds its child's
    /// arguments at the model-prompt boundary. A call that paused before
    /// the upgrade was started with the arguments the earlier worker built
    /// (the node hands them over in
    /// [`PIPELINE_APPLICATION_LEGACY_ARGUMENTS_KEY`]); only when its pending
    /// resume holds exactly those does it continue with them. A new call
    /// always gets `arguments`.
    ///
    /// Answers the arguments, and whether they are the earlier worker's.
    async fn pre_boundary_arguments(
        &self,
        ctx: &dyn ToolContext,
        arguments: Value,
    ) -> (Value, bool) {
        let Some(coordinator) = &self.resume else {
            return (arguments, false);
        };
        let legacy = ctx
            .actions()
            .state_delta
            .get(PIPELINE_APPLICATION_LEGACY_ARGUMENTS_KEY)
            .cloned();
        let Some(legacy) = legacy.filter(|legacy| legacy != &arguments) else {
            return (arguments, false);
        };
        match coordinator
            .resume_arguments(ctx.invocation_id(), ctx.function_call_id())
            .await
        {
            Some(resumed) if resumed == legacy => (legacy, true),
            _ => (arguments, false),
        }
    }

    fn child_steering_source(
        &self,
        ctx: &dyn ToolContext,
        pipeline_container: bool,
    ) -> Option<Arc<dyn crate::state::TurnSteering>> {
        if pipeline_container || in_pipeline_subtree() {
            return None;
        }
        self.application
            .agent
            .steering_lease
            .as_ref()
            .and_then(|lease| lease.subagent_steering_source(ctx.function_call_id()))
    }

    fn child_agent_for_call(
        &self,
        arguments: &Value,
        ctx: &dyn ToolContext,
    ) -> adk_rust::Result<Arc<LazyNestedAgent>> {
        let local_agent = if self.tool_name_override.is_some() {
            let vars = arguments
                .get("inputs")
                .and_then(Value::as_object)
                .map(|inputs| {
                    let allowed: BTreeSet<String> = self
                        .application
                        .variables
                        .schema_properties()
                        .into_iter()
                        .map(|(k, _)| k)
                        .collect();
                    inputs
                        .iter()
                        .filter(|(k, _)| allowed.contains(*k))
                        .map(|(k, v)| (k.clone(), v.clone()))
                        .collect::<Map<String, Value>>()
                })
                .unwrap_or_default();
            if vars.is_empty() {
                self.application.agent.clone()
            } else {
                let values = self
                    .application
                    .variables
                    .bind(&vars)
                    .map_err(|_| tool_input_error())?;
                let mut agent = self.application.agent.as_ref().clone();
                agent.profile = agent.profile.with_instructions(
                    super::assembly::with_version_soul(
                        &self.application.soul_version,
                        &values.render(&self.application.instruction_template),
                    )
                    .map_err(|_| tool_input_error())?,
                );
                Arc::new(agent)
            }
        } else if arguments.as_object().is_some_and(|args| args.len() == 1) {
            self.application.agent.clone()
        } else {
            let values = self
                .application
                .variables
                .bind(arguments.as_object().ok_or_else(tool_input_error)?)
                .map_err(|_| tool_input_error())?;
            let mut agent = self.application.agent.as_ref().clone();
            agent.profile = agent.profile.with_instructions(
                super::assembly::with_version_soul(
                    &self.application.soul_version,
                    &values.render(&self.application.instruction_template),
                )
                .map_err(|_| tool_input_error())?,
            );
            Arc::new(agent)
        };
        recovering_child_agent(local_agent, ctx)
    }

    /// C0 (#4112): this child is itself a mixed parent whose paused turn held
    /// calls; they run once after its own children, journaled and isolated to
    /// this invocation.
    fn install_held_calls(
        &self,
        invocation_id: &str,
        held: &[super::turn_hold::HeldCall],
    ) -> adk_rust::Result<()> {
        if held.is_empty() {
            return Ok(());
        }
        let journal = self
            .application
            .agent
            .model_scopes
            .as_ref()
            .and_then(ModelScopeSessions::dispatch_journal);
        self.resume
            .as_ref()
            .ok_or_else(application_event_channel_error)?
            .turn_hold()
            .install_for_invocation(
                invocation_id,
                &self.application.agent.name,
                held.to_vec(),
                journal.as_ref(),
            )
            .map_err(|_| application_event_channel_error())
    }

    fn begin_child_turn_hold(&self) -> (String, Option<TurnHoldInvocationGuard>) {
        let invocation_id = format!("elitea-child-{}", uuid::Uuid::new_v4());
        let guard = self.resume.as_ref().map(|coordinator| {
            let hold = coordinator.turn_hold().clone();
            hold.register_scoped_invocation(&invocation_id);
            TurnHoldInvocationGuard {
                hold,
                invocation_id: invocation_id.clone(),
            }
        });
        (invocation_id, guard)
    }

    /// The held call of this invocation, if the run is resuming one.
    async fn take_resume(
        &self,
        ctx: &dyn ToolContext,
    ) -> adk_rust::Result<Option<ChildApplicationResume>> {
        match &self.resume {
            Some(coordinator) => {
                coordinator
                    .take(ctx.invocation_id(), ctx.function_call_id())
                    .await
            }
            None => Ok(None),
        }
    }

    /// The user message a fresh child starts with: the task, and the run's
    /// date (issue 4932) as the same last part every agent of the run gets.
    fn fresh_task_content(&self, task: String) -> Content {
        let content = Content::new("user").with_text(task);
        match &self.application.run_clock {
            Some(clock) => clock.append_note(content),
            None => content,
        }
    }

    /// A child can end normally after its approved call's dispatch record
    /// failed (its step limit spent on that call): the run still stops here.
    async fn fail_on_dispatch_abort(&self) -> adk_rust::Result<()> {
        let Some(error) = self
            .application
            .agent
            .model_scopes
            .as_ref()
            .and_then(|scopes| scopes.dispatch_abort().error())
        else {
            return Ok(());
        };
        self.send_fatal(ApplicationEventFailure::Model(error.code))
            .await?;
        Err(error)
    }

    async fn invoke_child(
        &self,
        ctx: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let (arguments, pre_boundary) = self.pre_boundary_arguments(ctx.as_ref(), arguments).await;
        let task = application_hop_task(self.name(), &arguments).map_err(|_| tool_input_error())?;
        let pipeline_container = pipeline_application_container(ctx.as_ref(), self.name())?;
        let child_steering = self.child_steering_source(ctx.as_ref(), pipeline_container);
        let local_agent = self.child_agent_for_call(&arguments, ctx.as_ref())?;
        if pipeline_container {
            self.send_container_call(ctx.as_ref(), &arguments).await?;
        }
        let resume = self.take_resume(ctx.as_ref()).await?;
        if let Some(resume) = &resume
            && let Some(result) = resume
                .retained_result(
                    ctx.as_ref(),
                    self.name(),
                    &arguments,
                    routed_sender(self.event_sender.as_ref()).as_ref(),
                )
                .await?
        {
            return Ok(result);
        }
        let (child_invocation_id, _turn_hold_guard) = self.begin_child_turn_hold();
        let (agent, content, run_config, history, children) = match resume {
            Some(resume) if resume.tool_name == self.name() && resume.arguments == arguments => {
                self.install_held_calls(&child_invocation_id, &resume.held)?;
                let prepared = CHILD_TURN_STEERING.sync_scope(child_steering.clone(), || {
                    local_agent.prepare_resume(
                        resume.action,
                        &resume.held,
                        &self.application.sensitive_tools,
                    )
                })?;
                // A call started before the model-prompt boundary saved its
                // task as the earlier worker built it.
                let history = resumed_history(resume.history, pre_boundary);
                (
                    prepared.agent,
                    prepared.user_content,
                    prepared.run_config,
                    history,
                    prepared.children,
                )
            }
            Some(_) => return Err(tool_input_error()),
            None => (
                local_agent as Arc<dyn Agent>,
                self.fresh_task_content(task),
                application_run_config(),
                Vec::new(),
                None,
            ),
        };
        let child_context = Arc::new(ApplicationToolInvocationContext::with_resume_id(
            ctx.clone(),
            Arc::clone(&agent),
            content,
            run_config,
            history,
            child_invocation_id,
        ));
        if let Some(children) = children {
            self.resume
                .as_ref()
                .ok_or_else(application_event_channel_error)?
                .install_children(child_context.invocation_id().to_owned(), children)
                .await?;
        }
        let drain = self.drain_child(ctx.as_ref(), agent, child_context);
        let result = CHILD_TURN_STEERING
            .scope(child_steering, async {
                if self.tool_name_override.is_none() {
                    without_orchestrator_launch_scope(drain).await
                } else {
                    drain.await
                }
            })
            .await?;
        // A child can end normally after its approved call's dispatch record
        // failed (its step limit spent on that call): the run still stops here.
        self.fail_on_dispatch_abort().await?;
        if pipeline_container && !is_nested_interrupt_result(&result) {
            self.send_container_result(ctx.as_ref(), result.clone())
                .await?;
        }
        Ok(result)
    }

    #[allow(clippy::too_many_lines)] // One ordered drain: failures, branch, lineage, pause, answer.
    async fn drain_child(
        &self,
        ctx: &dyn ToolContext,
        agent: Arc<dyn Agent>,
        child_context: Arc<ApplicationToolInvocationContext>,
    ) -> adk_rust::Result<Value> {
        let child_branch = child_context.branch().to_owned();
        let pipeline_node = pipeline_application_container(ctx, self.name())?;
        let mut stream = agent.run(child_context.clone()).await?;
        let mut final_response = None;
        let mut last_text = None;
        let mut application_batch = ApplicationCallBatch::default();
        while let Some(result) = stream.next().await {
            let mut event = match result {
                Ok(event) => event,
                Err(error) => {
                    if let Some(report) = child_failure_report(
                        &error,
                        last_text.take(),
                        pipeline_node,
                        // The model the failing facade noted for this run:
                        // the call that failed, even a grandchild's (#4114).
                        noted_unreadable_model(&error, &self.application.agent.elitea_context)
                            .as_deref(),
                    ) {
                        tracing::error!(
                            event = "nested_application_failed",
                            application_id = %self.identity.0,
                            version_id = %self.identity.1,
                            invocation_id = %ctx.invocation_id(),
                            function_call_id = %ctx.function_call_id(),
                            error_code = error.code,
                            cause_message = report["failure"]["message"].as_str(),
                            recovery = report["failure"]["recovery_action"].as_str(),
                            failure_diagnostic = %crate::diagnostics::failure::capture()
                                .as_deref().unwrap_or(crate::diagnostics::failure::NOT_CAPTURED),
                            "child model failed; returning failure to the orchestrator"
                        );
                        return Ok(report);
                    }
                    let failure = if error.code == "model.output_continuation_failed" {
                        ApplicationEventFailure::OutputContinuation(
                            super::model_checkpoint::output::failure_reason(&error).unwrap_or(
                                super::model_checkpoint::output::ContinuationFailure::ChildFailure,
                            ),
                        )
                    } else if error.code == super::dispatch_journal::DISPATCH_UNRECORDED_CODE
                        || error.code == super::graph::fanout_control::WRITER_NOT_CURRENT_CODE
                        || crate::protocol::output::model_failure(Some(error.code))
                            != crate::protocol::output::RuntimeFailureKind::Internal
                    {
                        // A failed dispatch record or lost writer fence keeps its own code:
                        // it is never returned to the parent model as data (`child_failure_report`).
                        ApplicationEventFailure::Model(error.code)
                    } else {
                        ApplicationEventFailure::ChildExecution
                    };
                    self.send_fatal(failure).await?;
                    return Err(error);
                }
            };
            if event.branch.is_empty() {
                event.branch.clone_from(&child_branch);
            } else if event.branch != child_branch {
                self.send_fatal(ApplicationEventFailure::ChildExecution)
                    .await?;
                return Err(application_event_channel_error());
            }
            if super::instruction_authority::valid_state_delta(&event.actions.state_delta) {
                child_context
                    .session
                    .state
                    .write()
                    .map_err(|_| application_event_channel_error())?
                    .extend(event.actions.state_delta.clone());
            }
            if let Some(coordinator) = &self.resume {
                coordinator
                    .observe_call_lineage(&event)
                    .await
                    .map_err(|error| lineage_observation_error(&error))?;
            }
            application_batch.observe_calls(&event, &self.application.child_tools)?;
            if event.llm_response.interrupted || event.actions.tool_confirmation.is_some() {
                let interrupt_ids = confirmation_interrupt_ids(&event)?;
                let card = fanout_member_pause(ctx, &mut event, &self.application.sensitive_tools)?;
                self.send_event(ctx, event).await?;
                return Ok(match card {
                    Some(card) => {
                        json!({NESTED_INTERRUPT_RESULT_KEY: interrupt_ids, FANOUT_MEMBER_CARDS_KEY: [card]})
                    }
                    None => nested_interrupt_result(&interrupt_ids),
                });
            }
            if let Some(text) = event_text(&event) {
                last_text = Some(text.clone());
                if event.is_final_response() {
                    final_response = Some(text);
                }
            }
            // An answer served from the Agent's completion receipt was
            // forwarded when it was first persisted: never a second copy.
            let replayed = event
                .provider_metadata
                .contains_key(super::model_scope::COMPLETION_REPLAY_METADATA_KEY);
            match application_batch.observe_results(&mut event)? {
                ApplicationResultDisposition::Forward if replayed => {}
                ApplicationResultDisposition::Forward => {
                    self.send_event(ctx, event).await?;
                }
                ApplicationResultDisposition::Suppress => {}
                ApplicationResultDisposition::ForwardAndPause => {
                    self.send_event(ctx, event).await?;
                    let cards = application_batch.take_cards();
                    return nested_interrupt_result_with_cards(
                        application_batch.interrupt_ids(),
                        &cards,
                    );
                }
                ApplicationResultDisposition::SuppressAndPause => {
                    let cards = application_batch.take_cards();
                    return nested_interrupt_result_with_cards(
                        application_batch.interrupt_ids(),
                        &cards,
                    );
                }
            }
        }
        Ok(json!({
            "response": final_response
                .or(last_text)
                .unwrap_or_else(|| "No response from agent".to_owned())
        }))
    }

    async fn send_container_call(
        &self,
        ctx: &dyn ToolContext,
        arguments: &Value,
    ) -> adk_rust::Result<()> {
        let mut event = pipeline_application_event(ctx);
        event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: self.name().to_owned(),
                args: arguments.clone(),
                id: Some(ctx.function_call_id().to_owned()),
                thought_signature: None,
            }],
        });
        self.send_container_event(event).await
    }

    async fn send_container_result(
        &self,
        ctx: &dyn ToolContext,
        result: Value,
    ) -> adk_rust::Result<()> {
        let mut event = pipeline_application_event(ctx);
        event.llm_response.content = Some(Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: adk_rust::FunctionResponseData::new(self.name(), result),
                id: Some(ctx.function_call_id().to_owned()),
                annotations: None,
            }],
        });
        self.send_container_event(event).await
    }

    async fn send_container_event(&self, event: Event) -> adk_rust::Result<()> {
        let Some(sender) = routed_sender(self.event_sender.as_ref()) else {
            return Err(application_event_channel_error());
        };
        sender
            .send(ApplicationEventSignal::ContainerEvent(Box::new(event)))
            .await
            .map_err(|_| application_event_channel_error())
    }

    async fn send_event(&self, ctx: &dyn ToolContext, event: Event) -> adk_rust::Result<()> {
        let Some(sender) = routed_sender(self.event_sender.as_ref()) else {
            return Ok(());
        };
        let mut event = event;
        event.llm_request = None;
        event.provider_metadata.remove(ADK_LLM_REQUEST_METADATA_KEY);
        event
            .provider_metadata
            .remove(ADK_LLM_RESPONSE_METADATA_KEY);
        sender
            .send(ApplicationEventSignal::Event {
                container_invocation_id: ctx.invocation_id().to_owned(),
                parent_call_id: ctx.function_call_id().to_owned(),
                checkpoint_thread_id: None,
                event: Box::new(event),
            })
            .await
            .map_err(|_| application_event_channel_error())
    }

    async fn send_fatal(&self, failure: ApplicationEventFailure) -> adk_rust::Result<()> {
        let Some(sender) = routed_sender(self.event_sender.as_ref()) else {
            return Ok(());
        };
        sender
            .send(ApplicationEventSignal::Fatal(failure))
            .await
            .map_err(|_| application_event_channel_error())
    }
}

/// A known child model failure is data for the parent, not a root failure.
/// Other errors keep their existing terminal/control handling.
/// The model a nested unreadable-answer failure came from, taken from the
/// run's slot (`model_detail`), which the failing facade filled. `None` for
/// any other failure, which leaves the slot alone.
fn noted_unreadable_model(error: &AdkError, context: &ClaimScopedEliteaContext) -> Option<String> {
    (crate::protocol::output::model_failure(Some(error.code))
        == crate::protocol::output::RuntimeFailureKind::ModelResponseUnreadable)
        .then(|| crate::protocol::model_detail::take(context.execution_id()))
        .flatten()
}

pub(super) fn child_failure_report(
    error: &AdkError,
    partial: Option<String>,
    pipeline_node: bool,
    noted_model: Option<&str>,
) -> Option<Value> {
    use crate::protocol::output::{RuntimeFailureKind, model_failure, runtime_error_policy};
    if pipeline_node {
        return None;
    }
    let kind = model_failure(Some(error.code));
    if kind == RuntimeFailureKind::Internal {
        return None;
    }
    let (code, safe_message, retryable) = runtime_error_policy(kind);
    let continuation = kind == RuntimeFailureKind::OutputContinuationExhausted;
    // #4114: an answer its provider sent in a format the platform could not
    // read names the model, so the parent can tell the person which one.
    // The failing facade's own name first; else the model the run noted.
    let model = (kind == RuntimeFailureKind::ModelResponseUnreadable)
        .then(|| {
            crate::protocol::model_detail::model_in(error)
                .or_else(|| noted_model.and_then(crate::protocol::model_detail::bounded))
        })
        .flatten();
    let message = if continuation {
        super::model_checkpoint::output::failure_reason(error)
            .unwrap_or(super::model_checkpoint::output::ContinuationFailure::ChildFailure)
            .to_string()
    } else if let Some(model) = &model {
        format!(
            "The provider of the model {model} answered in a format the platform could not read. Select another model for this agent, or ask an administrator to check which provider serves this model."
        )
    } else {
        safe_message.to_owned()
    };
    let recovery = match kind {
        RuntimeFailureKind::ModelAccessDenied
        | RuntimeFailureKind::ModelBudgetExhausted(_)
        | RuntimeFailureKind::CodePreparationUnconfirmed => "ask_administrator",
        _ if retryable => "verify_before_retry",
        _ => "revise_task",
    };
    let partial = partial.filter(|text| !text.is_empty());
    Some(json!({
        "error": message,
        "failure": {
            "code": code.as_str_name().trim_start_matches("RUNTIME_ERROR_CODE_V1_"),
            "message": message,
            "recoverable": true,
            "retryable": retryable,
            "recovery_action": recovery,
            "guidance": "The child task failed. Use only verified partial output. Follow the failure message and recovery action. Do not repeat the identical call automatically. Prior tool side effects may exist; verify them before repeating any action.",
            "partial_output_available": partial.is_some(),
            "partial_output": partial,
            "model": model,
        }
    }))
}

fn event_text(event: &Event) -> Option<String> {
    let content = event.content()?;
    let mut text = String::new();
    for part in &content.parts {
        if let adk_rust::Part::Text { text: value } = part {
            text.push_str(value);
        }
    }
    (!text.is_empty()).then_some(text)
}

#[derive(Default)]
struct ApplicationCallBatch {
    pending: HashSet<String>,
    interrupted: bool,
    has_fanout_cards: bool,
    has_legacy_pause: bool,
    interrupt_ids: BTreeSet<String>,
    fanout_cards: Vec<Value>,
    card_root_calls: BTreeMap<String, String>,
}

enum ApplicationResultDisposition {
    Forward,
    Suppress,
    ForwardAndPause,
    SuppressAndPause,
}

impl ApplicationCallBatch {
    fn observe_calls(
        &mut self,
        event: &Event,
        applications: &ApplicationToolPresentationCatalog,
    ) -> adk_rust::Result<()> {
        let calls = event.tool_calls();
        let application_calls = calls
            .iter()
            .filter(|call| applications.contains_runtime_tool(call.name))
            .collect::<Vec<_>>();
        if application_calls.is_empty() {
            return Ok(());
        }
        if !self.pending.is_empty() || self.interrupted {
            return Err(application_event_channel_error());
        }
        for call in application_calls {
            let call_id = call
                .call_id
                .filter(|value| !value.is_empty())
                .ok_or_else(application_event_channel_error)?;
            if !self.pending.insert(call_id.to_owned()) {
                return Err(application_event_channel_error());
            }
        }
        Ok(())
    }

    fn record_interrupt_result(
        &mut self,
        call_id: &str,
        interrupt_ids: &BTreeSet<String>,
        cards: Option<Vec<Value>>,
    ) -> adk_rust::Result<()> {
        for interrupt_id in interrupt_ids {
            if !self.interrupt_ids.insert(interrupt_id.clone()) {
                return Err(application_event_channel_error());
            }
        }
        let is_fanout_park = cards.as_ref().is_some_and(|cards| {
            !cards.is_empty()
                && cards.iter().all(|card| {
                    card.get("schema").and_then(Value::as_str)
                        == Some(super::graph::FANOUT_PARKED_SCHEMA)
                })
        });
        if is_fanout_park {
            self.has_fanout_cards = true;
        } else {
            self.has_legacy_pause = true;
        }
        // Mixed pause authority in one batch fails closed.
        if self.has_fanout_cards && self.has_legacy_pause {
            return Err(application_event_channel_error());
        }
        if let Some(cards) = cards {
            if self.fanout_cards.len().saturating_add(cards.len())
                > super::graph::fanout_budget::MAX_OPEN_INTERRUPTS
            {
                return Err(application_event_channel_error());
            }
            for card in &cards {
                if let Some(id) = card.get("interrupt_id").and_then(Value::as_str) {
                    self.card_root_calls
                        .insert(id.to_owned(), call_id.to_owned());
                }
            }
            self.fanout_cards.extend(cards);
        }
        self.interrupted = true;
        Ok(())
    }

    fn observe_results(
        &mut self,
        event: &mut Event,
    ) -> adk_rust::Result<ApplicationResultDisposition> {
        let results = event
            .tool_results()
            .into_iter()
            .filter_map(|result| {
                result.call_id.map(|call_id| {
                    let cards = result
                        .response
                        .as_object()
                        .and_then(|object| object.get(FANOUT_MEMBER_CARDS_KEY))
                        .and_then(Value::as_array)
                        .cloned();
                    (
                        call_id.to_owned(),
                        nested_application_interrupt_ids(result.response),
                        cards,
                    )
                })
            })
            .collect::<Vec<_>>();
        let mut suppressed_ids = HashSet::new();
        for (call_id, interrupt_ids, cards) in results {
            if !self.pending.remove(&call_id) {
                continue;
            }
            if let Some(interrupt_ids) = interrupt_ids {
                if !suppressed_ids.insert(call_id.clone()) {
                    return Err(application_event_channel_error());
                }
                self.record_interrupt_result(&call_id, &interrupt_ids, cards)?;
            }
        }
        if !suppressed_ids.is_empty() {
            let content = event
                .llm_response
                .content
                .as_mut()
                .ok_or_else(application_event_channel_error)?;
            content.parts.retain(|part| {
                !matches!(
                    part,
                    adk_rust::Part::FunctionResponse {
                        function_response,
                        id: Some(call_id),
                        ..
                    } if suppressed_ids.contains(call_id)
                        && is_nested_interrupt_result(&function_response.response)
                )
            });
        }
        // C0 (#4112): a mixed parent's calls held by this pause never answer
        // the model or reach the session; the resume re-emits them.
        let held = self.interrupted
            && event.llm_response.content.as_ref().is_some_and(|content| {
                content.parts.iter().any(|part| {
                    matches!(
                        part,
                        adk_rust::Part::FunctionResponse { function_response, .. }
                            if super::turn_hold::is_held_call_result(&function_response.response)
                    )
                })
            });
        if held && let Some(content) = event.llm_response.content.as_mut() {
            content.parts.retain(|part| {
                !matches!(
                    part,
                    adk_rust::Part::FunctionResponse { function_response, .. }
                        if super::turn_hold::is_held_call_result(&function_response.response)
                )
            });
        }
        let suppress = (!suppressed_ids.is_empty() || held)
            && event
                .llm_response
                .content
                .as_ref()
                .is_none_or(|content| content.parts.is_empty());
        let pause = self.interrupted && self.pending.is_empty();
        Ok(match (suppress, pause) {
            (false, false) => ApplicationResultDisposition::Forward,
            (true, false) => ApplicationResultDisposition::Suppress,
            (false, true) => ApplicationResultDisposition::ForwardAndPause,
            (true, true) => ApplicationResultDisposition::SuppressAndPause,
        })
    }

    fn interrupt_ids(&self) -> &BTreeSet<String> {
        &self.interrupt_ids
    }

    fn take_cards(&mut self) -> Vec<Value> {
        std::mem::take(&mut self.fanout_cards)
    }

    fn has_fanout_cards(&self) -> bool {
        self.has_fanout_cards
    }

    fn take_root_park_event(
        &mut self,
        root_invocation_id: &str,
        parked_identity: &(String, u64),
        timestamp: chrono::DateTime<chrono::Utc>,
    ) -> adk_rust::Result<Event> {
        let cards = self.take_cards();
        if cards.is_empty()
            || cards.len() > super::graph::fanout_budget::MAX_OPEN_INTERRUPTS
            || self.has_legacy_pause
        {
            return Err(application_event_channel_error());
        }
        let mut seen = BTreeSet::new();
        let mut routes = Vec::with_capacity(cards.len());
        let mut pending = Vec::with_capacity(cards.len());
        let mut min_revision: Option<u64> = None;
        for card in &cards {
            let interrupt_id = card
                .get("interrupt_id")
                .and_then(Value::as_str)
                .filter(|v| valid_fanout_wake_route_field(v))
                .ok_or_else(application_event_channel_error)?;
            if !seen.insert(interrupt_id.to_owned()) {
                return Err(application_event_channel_error());
            }
            let interrupt_key = card
                .get("interrupt_key")
                .and_then(Value::as_str)
                .filter(|v| v.len() == 64)
                .ok_or_else(application_event_channel_error)?;
            let container_invocation_id = card
                .get("container_invocation_id")
                .and_then(Value::as_str)
                .filter(|v| valid_fanout_wake_route_field(v))
                .ok_or_else(application_event_channel_error)?;
            let parent_call_id = card
                .get("parent_call_id")
                .and_then(Value::as_str)
                .filter(|v| valid_fanout_wake_route_field(v))
                .ok_or_else(application_event_channel_error)?;
            let branch = card
                .get("branch")
                .and_then(Value::as_str)
                .filter(|v| valid_fanout_wake_route_field(v))
                .ok_or_else(application_event_channel_error)?;
            let thread_id = card
                .get("thread_id")
                .and_then(Value::as_str)
                .filter(|v| valid_fanout_wake_route_field(v))
                .ok_or_else(application_event_channel_error)?;
            let rev = card
                .get("decision_revision_seen")
                .and_then(Value::as_u64)
                .ok_or_else(application_event_channel_error)?;
            let application_call_id = self
                .card_root_calls
                .get(interrupt_id)
                .cloned()
                .ok_or_else(application_event_channel_error)?;
            min_revision = Some(min_revision.map_or(rev, |cur| cur.min(rev)));
            routes.push(RootFanoutToolRoute {
                application_call_id,
                container_invocation_id: container_invocation_id.to_owned(),
                parent_call_id: parent_call_id.to_owned(),
                branch: branch.to_owned(),
                thread_id: thread_id.to_owned(),
                interrupt_id: interrupt_id.to_owned(),
            });
            pending.push(json!({
                "interrupt_key": interrupt_key,
                "interrupt_id": interrupt_id,
            }));
        }
        let receipt = RootFanoutParkReceipt {
            schema: ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
            parked_execution_id: parked_identity.0.clone(),
            parked_generation: parked_identity.1,
            routes,
            fanout_parked_v1: json!({
                "schema": super::graph::FANOUT_PARKED_SCHEMA,
                "decision_revision_seen": min_revision.unwrap_or(0),
                "pending": pending,
            }),
        };
        let encoded =
            serde_json::to_string(&receipt).map_err(|_| application_event_channel_error())?;
        let mut event = Event::new(root_invocation_id);
        APPLICATION_BRANCH_ROOT.clone_into(&mut event.branch);
        event.timestamp = timestamp;
        event
            .provider_metadata
            .insert(ROOT_FANOUT_PARK_METADATA_KEY.to_owned(), encoded);
        Ok(event)
    }
}

fn confirmation_interrupt_ids(event: &Event) -> adk_rust::Result<BTreeSet<String>> {
    let request = event
        .actions
        .tool_confirmation
        .as_ref()
        .ok_or_else(application_event_channel_error)?;
    let call_id = request
        .function_call_id
        .as_deref()
        .ok_or_else(application_event_channel_error)?;
    let (interrupt_id, _) = sensitive_call_identity(
        &event.invocation_id,
        call_id,
        &request.tool_name,
        &request.args,
    )
    .map_err(|_| application_event_channel_error())?;
    Ok(BTreeSet::from([interrupt_id]))
}

pub(super) fn nested_interrupt_result(interrupt_ids: &BTreeSet<String>) -> Value {
    json!({NESTED_INTERRUPT_RESULT_KEY: interrupt_ids})
}

pub(super) fn nested_interrupt_result_with_cards(
    interrupt_ids: &BTreeSet<String>,
    cards: &[Value],
) -> adk_rust::Result<Value> {
    if cards.is_empty() {
        return Ok(nested_interrupt_result(interrupt_ids));
    }
    if cards.len() > super::graph::fanout_budget::MAX_OPEN_INTERRUPTS {
        return Err(application_event_channel_error());
    }
    Ok(json!({NESTED_INTERRUPT_RESULT_KEY: interrupt_ids, FANOUT_MEMBER_CARDS_KEY: cards}))
}

pub(crate) fn nested_application_interrupt_ids(value: &Value) -> Option<BTreeSet<String>> {
    let object = value.as_object().filter(|object| {
        object.len() == 1 || (object.len() == 2 && object.contains_key(FANOUT_MEMBER_CARDS_KEY))
    })?;
    let values = object.get(NESTED_INTERRUPT_RESULT_KEY)?.as_array()?;
    if values.is_empty() || values.len() > 16 {
        return None;
    }
    let mut ids = BTreeSet::new();
    for value in values {
        let identity = value.as_str().filter(|identity| {
            !identity.is_empty() && identity.len() <= 512 && !identity.chars().any(char::is_control)
        })?;
        if !ids.insert(identity.to_owned()) {
            return None;
        }
    }
    Some(ids)
}

fn is_nested_interrupt_result(value: &Value) -> bool {
    nested_application_interrupt_ids(value).is_some()
}

/// Whether `value` is a nested pause payload carrying `FANOUT_PARKED_SCHEMA` cards.
pub(crate) fn is_fanout_parked_result(value: &Value) -> bool {
    value
        .as_object()
        .and_then(|object| object.get(FANOUT_MEMBER_CARDS_KEY))
        .and_then(Value::as_array)
        .is_some_and(|cards| {
            !cards.is_empty()
                && cards.iter().all(|card| {
                    card.get("schema").and_then(Value::as_str)
                        == Some(super::graph::FANOUT_PARKED_SCHEMA)
                })
        })
}

pub(crate) struct ApplicationEventStreamingAgent {
    lineage: Option<ApplicationResumeCoordinator>,
    parked_identity: Option<(String, u64)>,
    restore_guards: Arc<
        std::sync::Mutex<
            Vec<elitea_agent_runtime::graph::fanout::decision_hub::NestedRestoreGuard>,
        >,
    >,
    inner: Arc<dyn Agent>,
    events: ApplicationEventReceiver,
    applications: ApplicationToolPresentationCatalog,
}

impl ApplicationEventStreamingAgent {
    #[must_use]
    pub(crate) fn new(
        inner: Arc<dyn Agent>,
        events: ApplicationEventReceiver,
        applications: ApplicationToolPresentationCatalog,
    ) -> Self {
        Self {
            inner,
            events,
            applications,
            lineage: None,
            parked_identity: None,
            restore_guards: Arc::default(),
        }
    }
    pub(crate) fn with_call_lineage(
        mut self,
        lineage: Option<ApplicationResumeCoordinator>,
    ) -> Self {
        self.lineage = lineage;
        self
    }

    pub(crate) fn with_execution_identity(mut self, execution_id: String, generation: u64) -> Self {
        self.parked_identity = Some((execution_id, generation));
        self
    }

    pub(crate) fn with_restore_guards(
        self,
        guards: Vec<elitea_agent_runtime::graph::fanout::decision_hub::NestedRestoreGuard>,
    ) -> Self {
        if !guards.is_empty() {
            *self
                .restore_guards
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner) = guards;
        }
        self
    }
}

fn take_optional_root_park_event(
    batch: &mut ApplicationCallBatch,
    root_invocation_id: &str,
    parked_identity: Option<&(String, u64)>,
    timestamp: chrono::DateTime<chrono::Utc>,
) -> adk_rust::Result<Option<Event>> {
    if !batch.has_fanout_cards() {
        return Ok(None);
    }
    let identity = parked_identity.ok_or_else(application_event_channel_error)?;
    batch
        .take_root_park_event(root_invocation_id, identity, timestamp)
        .map(Some)
}

#[async_trait]
impl Agent for ApplicationEventStreamingAgent {
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn description(&self) -> &str {
        self.inner.description()
    }

    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        self.inner.sub_agents()
    }

    async fn run(&self, ctx: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        let mut child_events = self
            .events
            .inner
            .lock()
            .await
            .take()
            .ok_or_else(application_event_channel_error)?;
        let root_ctx = Arc::new(ApplicationRootInvocationContext {
            inner: ctx,
            branch: APPLICATION_BRANCH_ROOT.to_owned(),
        });
        // Driven on its own task: yielding a child event must never leave the
        // root agent parked mid-append holding the root session writer.
        let inner_stream =
            clear_guards_on_err(self.inner.run(root_ctx).await, &self.restore_guards)?;
        let mut root_events = crate::agents::driven::DrivenEventStream::new(inner_stream);
        let applications = self.applications.clone();
        let lineage = self.lineage.clone();
        let parked_identity = self.parked_identity.clone();
        let restore_guards = Arc::clone(&self.restore_guards);
        let stream = async_stream::stream! {
            let _restore_guards_drop = RestoreGuardsDrop(Arc::clone(&restore_guards));
            let mut application_batch = ApplicationCallBatch::default();
            let mut saw_application_batch = false;
            let mut child_events_open = true;
            loop {
                tokio::select! {
                    biased;
                    signal = child_events.recv(), if child_events_open => {
                        match signal {
                            Some(signal) => match clear_guards_on_err(application_signal_event(signal), &restore_guards) {
                                Ok(event) => yield Ok(event),
                                Err(error) => { yield Err(error); return; }
                            },
                            None => child_events_open = false,
                        }
                    }
                    event = root_events.next() => {
                        let Some(event) = event else {
                            clear_restore_guards(&restore_guards);
                            while let Ok(signal) = child_events.try_recv() {
                                yield application_signal_event(signal);
                            }
                            return;
                        };
                        while let Ok(signal) = child_events.try_recv() {
                            match clear_guards_on_err(application_signal_event(signal), &restore_guards) {
                                Ok(event) => yield Ok(event),
                                Err(error) => { yield Err(error); return; }
                            }
                        }
                        let mut event = match clear_guards_on_err(event, &restore_guards) {
                            Ok(event) => event,
                            Err(error) => { yield Err(error); return; }
                        };
                        let disposition = match clear_guards_on_err(
                            process_root_stream_event(
                                &mut event,
                                lineage.as_ref(),
                                &mut application_batch,
                                &applications,
                                &mut saw_application_batch,
                                &restore_guards,
                            )
                            .await,
                            &restore_guards,
                        ) {
                            Ok(disposition) => disposition,
                            Err(error) => { yield Err(error); return; }
                        };
                        match disposition {
                            ApplicationResultDisposition::Forward => yield Ok(event),
                            ApplicationResultDisposition::Suppress => {}
                            ApplicationResultDisposition::ForwardAndPause
                            | ApplicationResultDisposition::SuppressAndPause => {
                                let inv = event.invocation_id.clone();
                                let ts = event.timestamp;
                                if matches!(disposition, ApplicationResultDisposition::ForwardAndPause) {
                                    yield Ok(event);
                                }
                                if let Some(park) = match clear_guards_on_err(
                                    take_optional_root_park_event(
                                        &mut application_batch,
                                        &inv,
                                        parked_identity.as_ref(),
                                        ts,
                                    ),
                                    &restore_guards,
                                ) {
                                    Ok(park) => park,
                                    Err(error) => { yield Err(error); return; }
                                } {
                                    yield Ok(park);
                                }
                                return;
                            }
                        }
                    }
                }
            }
        };
        Ok(Box::pin(stream))
    }
}

struct RestoreGuardsDrop(
    Arc<
        std::sync::Mutex<
            Vec<elitea_agent_runtime::graph::fanout::decision_hub::NestedRestoreGuard>,
        >,
    >,
);

impl Drop for RestoreGuardsDrop {
    fn drop(&mut self) {
        clear_restore_guards(&self.0);
    }
}

fn nested_agent_needs_hold(
    has_non_application_tools: bool,
    child_tools: &ApplicationToolPresentationCatalog,
) -> bool {
    (has_non_application_tools && child_tools.has_pausing_descendant())
        || child_tools.has_fanout_descendant()
}

async fn process_root_stream_event(
    event: &mut Event,
    lineage: Option<&ApplicationResumeCoordinator>,
    application_batch: &mut ApplicationCallBatch,
    applications: &ApplicationToolPresentationCatalog,
    saw_application_batch: &mut bool,
    restore_guards: &std::sync::Mutex<
        Vec<elitea_agent_runtime::graph::fanout::decision_hub::NestedRestoreGuard>,
    >,
) -> adk_rust::Result<ApplicationResultDisposition> {
    normalize_root_branch(event)?;
    if let Some(coordinator) = lineage {
        coordinator
            .observe_call_lineage(event)
            .await
            .map_err(|error| lineage_observation_error(&error))?;
    }
    application_batch.observe_calls(event, applications)?;
    if !application_batch.pending.is_empty() {
        *saw_application_batch = true;
    }
    let disposition = application_batch.observe_results(event)?;
    if *saw_application_batch && application_batch.pending.is_empty() {
        clear_restore_guards(restore_guards);
    }
    Ok(disposition)
}

fn clear_guards_on_err<T>(
    result: adk_rust::Result<T>,
    guards: &std::sync::Mutex<
        Vec<elitea_agent_runtime::graph::fanout::decision_hub::NestedRestoreGuard>,
    >,
) -> adk_rust::Result<T> {
    if result.is_err() {
        clear_restore_guards(guards);
    }
    result
}

fn clear_restore_guards(
    guards: &std::sync::Mutex<
        Vec<elitea_agent_runtime::graph::fanout::decision_hub::NestedRestoreGuard>,
    >,
) {
    guards
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .clear();
}

fn normalize_root_branch(event: &mut Event) -> adk_rust::Result<()> {
    if event.branch.is_empty() {
        APPLICATION_BRANCH_ROOT.clone_into(&mut event.branch);
        Ok(())
    } else if event.branch == APPLICATION_BRANCH_ROOT {
        Ok(())
    } else {
        Err(application_event_channel_error())
    }
}

struct ApplicationRootInvocationContext {
    inner: Arc<dyn InvocationContext>,
    branch: String,
}

#[async_trait]
impl ReadonlyContext for ApplicationRootInvocationContext {
    fn invocation_id(&self) -> &str {
        self.inner.invocation_id()
    }

    fn agent_name(&self) -> &str {
        self.inner.agent_name()
    }

    fn user_id(&self) -> &str {
        self.inner.user_id()
    }

    fn app_name(&self) -> &str {
        self.inner.app_name()
    }

    fn session_id(&self) -> &str {
        self.inner.session_id()
    }

    fn branch(&self) -> &str {
        &self.branch
    }

    fn state(&self) -> Option<&dyn State> {
        Some(self.inner.session().state())
    }

    fn user_content(&self) -> &Content {
        self.inner.user_content()
    }
}

#[async_trait]
impl CallbackContext for ApplicationRootInvocationContext {
    fn artifacts(&self) -> Option<Arc<dyn Artifacts>> {
        self.inner.artifacts()
    }

    fn tool_outcome(&self) -> Option<adk_rust::ToolOutcome> {
        self.inner.tool_outcome()
    }

    fn tool_name(&self) -> Option<&str> {
        self.inner.tool_name()
    }

    fn tool_input(&self) -> Option<&Value> {
        self.inner.tool_input()
    }

    fn shared_state(&self) -> Option<Arc<adk_rust::SharedState>> {
        self.inner.shared_state()
    }
}

#[async_trait]
impl InvocationContext for ApplicationRootInvocationContext {
    fn agent(&self) -> Arc<dyn Agent> {
        self.inner.agent()
    }

    fn memory(&self) -> Option<Arc<dyn Memory>> {
        self.inner.memory()
    }

    fn session(&self) -> &dyn Session {
        self.inner.session()
    }

    fn run_config(&self) -> &RunConfig {
        self.inner.run_config()
    }

    fn end_invocation(&self) {
        self.inner.end_invocation();
    }

    fn ended(&self) -> bool {
        self.inner.ended()
    }

    fn is_cancelled(&self) -> bool {
        self.inner.is_cancelled()
    }

    fn user_scopes(&self) -> Vec<String> {
        self.inner.user_scopes()
    }

    fn request_metadata(&self) -> HashMap<String, Value> {
        self.inner.request_metadata()
    }

    async fn get_secret(&self, name: &str) -> adk_rust::Result<Option<String>> {
        self.inner.get_secret(name).await
    }

    async fn get_secret_for(&self, request: &SecretRequest) -> adk_rust::Result<Option<String>> {
        self.inner.get_secret_for(request).await
    }
}

#[allow(clippy::too_many_lines)] // Keep original batch lineage, retained siblings, and transient projection in one ordered path.
pub(super) fn application_signal_event(signal: ApplicationEventSignal) -> adk_rust::Result<Event> {
    match signal {
        ApplicationEventSignal::ContainerEvent(event) => {
            let event = *event;
            if event
                .provider_metadata
                .contains_key(DESCENDANT_CONTAINER_INVOCATION_KEY)
                || event
                    .provider_metadata
                    .contains_key(DESCENDANT_PARENT_CALL_KEY)
            {
                return Err(application_event_channel_error());
            }
            Ok(event)
        }
        ApplicationEventSignal::GraphDescendant {
            root_container_invocation_id,
            root_parent_call_id,
            root_checkpoint_thread_id,
            catalog,
            lineage,
            tool_threads,
            event,
        } => {
            let mut event = *event;
            let checkpoint_thread = match event
                .provider_metadata
                .get(DESCENDANT_CHECKPOINT_THREAD_KEY)
            {
                Some(thread) => thread.clone(),
                None => {
                    super::pipeline::scoped_applications::checkpoint_thread_for_event_with_registry(
                        &root_checkpoint_thread_id,
                        &catalog,
                        &event,
                        tool_threads.as_deref(),
                    )
                    .map_err(|_| application_event_channel_error())?
                    .ok_or_else(application_event_channel_error)?
                }
            };
            let mut catalog_roots = Vec::new();
            if catalog.root.is_some() {
                catalog_roots.push(root_checkpoint_thread_id.clone());
            }
            for path in catalog.descendants.keys() {
                catalog_roots.push(format!("{root_checkpoint_thread_id}/{path}"));
            }
            let admitted = if checkpoint_thread == root_checkpoint_thread_id {
                catalog.root.is_some()
            } else {
                checkpoint_thread
                    .strip_prefix(&format!("{root_checkpoint_thread_id}/"))
                    .is_some_and(|path| catalog.descendants.contains_key(path))
                    || tool_threads.as_ref().is_some_and(|reg| {
                        reg.allows_dynamic_fanout_descendant_from(
                            catalog_roots.iter().cloned(),
                            &checkpoint_thread,
                        )
                    })
            };
            let has_inner_boundary = event
                .provider_metadata
                .contains_key(super::events::PIPELINE_TOOL_BOUNDARY_METADATA_KEY);
            if has_inner_boundary {
                super::application_pipeline::append_outer_boundary(
                    &mut event,
                    &root_container_invocation_id,
                    &root_parent_call_id,
                    &root_checkpoint_thread_id,
                    lineage.ok_or_else(application_event_channel_error)?,
                    &catalog,
                )
                .map_err(|_| application_event_channel_error())?;
                return Ok(event);
            }
            if !admitted
                || !event
                    .provider_metadata
                    .contains_key(DESCENDANT_CONTAINER_INVOCATION_KEY)
                || !event
                    .provider_metadata
                    .contains_key(DESCENDANT_PARENT_CALL_KEY)
            {
                return Err(application_event_channel_error());
            }
            stamp_pipeline_tool_boundary(
                &mut event,
                &root_container_invocation_id,
                &root_parent_call_id,
                &root_checkpoint_thread_id,
            )?;
            Ok(event)
        }
        ApplicationEventSignal::Event {
            container_invocation_id,
            parent_call_id,
            checkpoint_thread_id,
            event,
        } => {
            let mut event = *event;
            if event
                .provider_metadata
                .contains_key(DESCENDANT_CONTAINER_INVOCATION_KEY)
                || event
                    .provider_metadata
                    .contains_key(DESCENDANT_PARENT_CALL_KEY)
                || event
                    .provider_metadata
                    .contains_key(DESCENDANT_CHECKPOINT_THREAD_KEY)
            {
                return Err(application_event_channel_error());
            }
            event.provider_metadata.insert(
                DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
                container_invocation_id,
            );
            event
                .provider_metadata
                .insert(DESCENDANT_PARENT_CALL_KEY.to_owned(), parent_call_id);
            if let Some(checkpoint_thread_id) = checkpoint_thread_id {
                let container = event
                    .provider_metadata
                    .get(DESCENDANT_CONTAINER_INVOCATION_KEY)
                    .cloned()
                    .ok_or_else(application_event_channel_error)?;
                let parent = event
                    .provider_metadata
                    .get(DESCENDANT_PARENT_CALL_KEY)
                    .cloned()
                    .ok_or_else(application_event_channel_error)?;
                stamp_pipeline_tool_boundary(
                    &mut event,
                    &container,
                    &parent,
                    &checkpoint_thread_id,
                )?;
                event.provider_metadata.insert(
                    DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
                    checkpoint_thread_id,
                );
            }
            Ok(event)
        }
        ApplicationEventSignal::Fatal(ApplicationEventFailure::OutputContinuation(reason)) => {
            Err(super::model_checkpoint::output::failed(reason))
        }
        ApplicationEventSignal::Fatal(ApplicationEventFailure::ChildExecution) => {
            Err(child_execution_error())
        }
        ApplicationEventSignal::Fatal(ApplicationEventFailure::Model(code)) => Err(AdkError::new(
            ErrorComponent::Model,
            ErrorCategory::Internal,
            code,
            "child model execution failed",
        )),
    }
}

fn stamp_pipeline_tool_boundary(
    event: &mut Event,
    container: &str,
    call: &str,
    thread: &str,
) -> adk_rust::Result<()> {
    use super::events::PIPELINE_TOOL_BOUNDARY_METADATA_KEY;
    if [container, call, thread]
        .iter()
        .any(|value| value.is_empty() || value.len() > 1024 || value.chars().any(char::is_control))
        || event
            .provider_metadata
            .contains_key(PIPELINE_TOOL_BOUNDARY_METADATA_KEY)
    {
        return Err(application_event_channel_error());
    }
    let raw =
        json!({"schema":"elitea.pipeline.tool-boundary.v1", "container_invocation_id":container,
        "parent_call_id":call,"checkpoint_thread_id":thread})
        .to_string();
    if raw.len() > 4096 {
        return Err(application_event_channel_error());
    }
    event
        .provider_metadata
        .insert(PIPELINE_TOOL_BOUNDARY_METADATA_KEY.to_owned(), raw);
    Ok(())
}

fn pipeline_application_container(
    ctx: &dyn ToolContext,
    tool_name: &str,
) -> adk_rust::Result<bool> {
    let actions = ctx.actions();
    let Some(marker) = actions
        .state_delta
        .get(PIPELINE_APPLICATION_NODE_METADATA_KEY)
    else {
        return Ok(false);
    };
    if !pipeline_call_marker_valid(marker, ctx.function_call_id(), tool_name) {
        return Err(application_event_channel_error());
    }
    Ok(true)
}

/// The pipeline's call marker names exactly this call; a fixed Parallel child
/// adds `fanout`, and a re-run of a started one also `recover_started`; a root
/// Agent node's proven re-entry (FU-323a) adds `root_recovery`, never with
/// `fanout`. The marker lives only in the in-process tool context
/// (`graph/direct_tool.rs` `PipelineToolContext`): nothing persists it.
fn pipeline_call_marker_valid(marker: &Value, call_id: &str, tool_name: &str) -> bool {
    let Some(object) = marker.as_object() else {
        return false;
    };
    (2..=4).contains(&object.len())
        && object.get("call_id").and_then(Value::as_str) == Some(call_id)
        && object.get("tool_name").and_then(Value::as_str) == Some(tool_name)
        && object.iter().all(|(key, value)| {
            matches!(key.as_str(), "call_id" | "tool_name")
                || (matches!(key.as_str(), "fanout" | "recover_started" | "root_recovery")
                    && value == &Value::Bool(true))
        })
        && (!object.contains_key("recover_started") || object.contains_key("fanout"))
        && !(object.contains_key("root_recovery") && object.contains_key("fanout"))
}

/// D2 (T-2A §8): an Agent node's child (a fixed Parallel member, or since
/// FU-323a any pipeline Agent node) records its read-only tools, so an
/// interrupted batch of only those is replayed, not refused. A call an earlier
/// claim started (`recover_started` in a fan-out, `root_recovery` at the root)
/// resumes from the child's own checkpoint; without one it could only start
/// over, so it is refused.
fn recovering_child_agent(
    agent: Arc<LazyNestedAgent>,
    ctx: &dyn ToolContext,
) -> adk_rust::Result<Arc<LazyNestedAgent>> {
    let recovering = match pipeline_child_call(ctx) {
        PipelineChildCall::Unscoped => return Ok(agent),
        PipelineChildCall::Node | PipelineChildCall::Fanout => false,
        PipelineChildCall::FanoutRecovery | PipelineChildCall::RootRecovery => true,
    };
    let mut agent = agent.as_ref().clone();
    let scopes = agent.model_scopes.take();
    if recovering && scopes.is_none() {
        return Err(super::model_checkpoint::tool_may_have_started());
    }
    agent.model_scopes = scopes.map(|scopes| {
        let scopes = scopes.with_read_only_replay();
        if recovering {
            scopes.with_pending_model_recovery()
        } else {
            scopes
        }
    });
    Ok(Arc::new(agent))
}

/// What the validated marker says about this Agent-node call.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum PipelineChildCall {
    /// No pipeline Agent node runs this call (no marker).
    Unscoped,
    /// A pipeline Agent node's call.
    Node,
    /// A fixed Parallel member's call.
    Fanout,
    /// A fixed Parallel member re-running a call an earlier claim started.
    FanoutRecovery,
    /// A root Agent node re-entering its proven started call (FU-323a).
    RootRecovery,
}

fn pipeline_child_call(ctx: &dyn ToolContext) -> PipelineChildCall {
    let actions = ctx.actions();
    let Some(marker) = actions
        .state_delta
        .get(PIPELINE_APPLICATION_NODE_METADATA_KEY)
    else {
        return PipelineChildCall::Unscoped;
    };
    let flag = |key: &str| marker.get(key) == Some(&Value::Bool(true));
    match (
        flag("fanout"),
        flag("recover_started"),
        flag("root_recovery"),
    ) {
        (true, true, _) => PipelineChildCall::FanoutRecovery,
        (true, false, _) => PipelineChildCall::Fanout,
        (false, _, true) => PipelineChildCall::RootRecovery,
        (false, _, false) => PipelineChildCall::Node,
    }
}

/// The child session of agent `agent_name` called as `call_id` from session
/// `parent_session`: stable across processes, so a replacement Worker opens the
/// same child model scope (FU-323a reads it before assembly).
pub(crate) fn child_instruction_session_id(
    parent_session: &str,
    call_id: &str,
    agent_name: &str,
) -> String {
    format!(
        "elitea-child-{}",
        super::instruction_authority::content_digest(&format!(
            "{parent_session}:{call_id}:{agent_name}"
        ))
    )
}

fn pipeline_application_event(ctx: &dyn ToolContext) -> Event {
    let mut event = Event::new(ctx.invocation_id());
    ctx.agent_name().clone_into(&mut event.author);
    APPLICATION_BRANCH_ROOT.clone_into(&mut event.branch);
    event.llm_response.finish_reason = Some(FinishReason::Stop);
    event.llm_response.turn_complete = true;
    event
}

pub(super) struct ApplicationToolInvocationContext {
    parent_ctx: Arc<dyn ToolContext>,
    agent: Arc<dyn Agent>,
    user_content: Content,
    invocation_id: String,
    branch: String,
    run_config: RunConfig,
    ended: AtomicBool,
    session: ApplicationToolSession,
}

pub(super) fn application_run_config() -> RunConfig {
    RunConfig::builder()
        .streaming_mode(StreamingMode::None)
        .tool_concurrency(ToolConcurrencyConfig {
            max_concurrency: Some(MAX_PARALLEL_APPLICATION_CALLS),
            ..ToolConcurrencyConfig::default()
        })
        .build()
}

impl ApplicationToolInvocationContext {
    fn new(parent_ctx: Arc<dyn ToolContext>, agent: Arc<dyn Agent>, user_content: Content) -> Self {
        Self::with_resume(
            parent_ctx,
            agent,
            user_content,
            application_run_config(),
            Vec::new(),
        )
    }

    /// One child context for a saved PIPELINE participant (#973).
    ///
    /// Two fields differ from an agent child and both are load-bearing. The
    /// invocation id is DERIVED from the parent's function-call id rather than
    /// drawn from a process counter, because the pause's public interrupt
    /// identity is digested from it and the resume must recompute the same id
    /// in a later process. The session id IS the child graph's checkpoint
    /// thread, because ADK's `GraphAgent::run` builds its `ExecutionConfig`
    /// from `ctx.session_id()` and that thread is what the pause is bound to.
    /// The branch is the SAME nested-application tier an agent child gets, and
    /// it is load-bearing rather than cosmetic (#990 review 1): ADK's
    /// `event_belongs_to_branch` treats an EMPTY branch as visible to every
    /// branch, so a child event persisted without one is re-read into the
    /// ORDINARY parent's own conversation on its next turn — the child's
    /// monologue becomes the parent's, and an unmatched `tool_use` makes an
    /// Anthropic-shaped provider refuse the turn outright. The root agent runs
    /// on `APPLICATION_BRANCH_ROOT`, which does not see a deeper tier, so the
    /// child is filtered out exactly as an agent child is. The PROJECTOR
    /// clears it again before the descendant projector sees the event, because
    /// a graph interrupt is projected as the root of its own projector.
    pub(super) fn for_pipeline(
        parent_ctx: Arc<dyn ToolContext>,
        agent: Arc<dyn Agent>,
        user_content: Content,
        invocation_id: String,
        checkpoint_thread_id: String,
    ) -> Self {
        let branch = nested_application_branch(parent_ctx.branch());
        Self {
            session: ApplicationToolSession::new(
                checkpoint_thread_id,
                parent_ctx.app_name().to_owned(),
                parent_ctx.user_id().to_owned(),
                Vec::new(),
                HashMap::new(),
            ),
            parent_ctx,
            agent,
            user_content,
            invocation_id,
            branch,
            run_config: application_run_config(),
            ended: AtomicBool::new(false),
        }
    }

    fn with_resume(
        parent_ctx: Arc<dyn ToolContext>,
        agent: Arc<dyn Agent>,
        user_content: Content,
        run_config: RunConfig,
        history: Vec<Content>,
    ) -> Self {
        Self::with_resume_id(
            parent_ctx,
            agent,
            user_content,
            run_config,
            history,
            format!("elitea-child-{}", uuid::Uuid::new_v4()),
        )
    }

    fn with_resume_id(
        parent_ctx: Arc<dyn ToolContext>,
        agent: Arc<dyn Agent>,
        user_content: Content,
        mut run_config: RunConfig,
        mut history: Vec<Content>,
        invocation_id: String,
    ) -> Self {
        // Match Runner's current-input history boundary. LlmAgent replaces the last
        // user entry with user_content; on resume that entry must be the private
        // replay marker, not the original child task which the model still needs.
        history.push(user_content.clone());
        // The tool returns one complete child result. A direct replay supplies an
        // SSE config for root callers; retain its decisions but use the same
        // accumulated-event contract as a fresh child, not its final token delta.
        run_config.streaming_mode = StreamingMode::None;
        // Every child activation, including each resume of the same parent call, needs an id no
        // other activation in the session ever had. The persisted history joins a child's events
        // by this id across turns, and later turns may run in a replacement Worker process or on
        // another Worker, so a per-process counter would hand out ids already persisted.
        let branch = nested_application_branch(parent_ctx.branch());
        let instruction_session_id = child_instruction_session_id(
            parent_ctx.session_id(),
            parent_ctx.function_call_id(),
            agent.name(),
        );
        let instruction_state = parent_ctx.session().map_or_else(HashMap::new, |session| {
            super::instruction_authority::state_for_child(
                session.state(),
                &instruction_session_id,
                agent.name(),
            )
        });
        Self {
            session: ApplicationToolSession::new(
                instruction_session_id,
                parent_ctx.app_name().to_owned(),
                parent_ctx.user_id().to_owned(),
                history,
                instruction_state,
            ),
            parent_ctx,
            agent,
            user_content,
            invocation_id,
            branch,
            run_config,
            ended: AtomicBool::new(false),
        }
    }
}

#[async_trait]
impl ReadonlyContext for ApplicationToolInvocationContext {
    fn invocation_id(&self) -> &str {
        &self.invocation_id
    }

    fn agent_name(&self) -> &str {
        self.agent.name()
    }

    fn user_id(&self) -> &str {
        self.parent_ctx.user_id()
    }

    fn app_name(&self) -> &str {
        self.parent_ctx.app_name()
    }

    fn session_id(&self) -> &str {
        self.session.id()
    }

    fn branch(&self) -> &str {
        &self.branch
    }

    fn state(&self) -> Option<&dyn State> {
        Some(&self.session)
    }

    fn user_content(&self) -> &Content {
        &self.user_content
    }
}

#[async_trait]
impl CallbackContext for ApplicationToolInvocationContext {
    fn artifacts(&self) -> Option<Arc<dyn Artifacts>> {
        None
    }

    fn shared_state(&self) -> Option<Arc<adk_rust::SharedState>> {
        self.parent_ctx.shared_state()
    }
}

#[async_trait]
impl InvocationContext for ApplicationToolInvocationContext {
    fn agent(&self) -> Arc<dyn Agent> {
        self.agent.clone()
    }

    fn memory(&self) -> Option<Arc<dyn Memory>> {
        None
    }

    fn session(&self) -> &dyn Session {
        &self.session
    }

    fn run_config(&self) -> &RunConfig {
        &self.run_config
    }

    fn end_invocation(&self) {
        self.ended.store(true, Ordering::SeqCst);
    }

    fn ended(&self) -> bool {
        self.ended.load(Ordering::SeqCst)
    }

    fn user_scopes(&self) -> Vec<String> {
        self.parent_ctx.user_scopes()
    }

    async fn get_secret(&self, name: &str) -> adk_rust::Result<Option<String>> {
        self.parent_ctx.get_secret(name).await
    }

    async fn get_secret_for(&self, request: &SecretRequest) -> adk_rust::Result<Option<String>> {
        match request.purpose.as_deref() {
            Some(purpose) => {
                self.parent_ctx
                    .get_secret_for_purpose(&request.name, purpose)
                    .await
            }
            None => self.parent_ctx.get_secret(&request.name).await,
        }
    }
}

struct ApplicationToolSession {
    id: String,
    app_name: String,
    user_id: String,
    state: std::sync::RwLock<HashMap<String, Value>>,
    history: Vec<Content>,
}

impl ApplicationToolSession {
    fn new(
        id: String,
        app_name: String,
        user_id: String,
        history: Vec<Content>,
        instruction_state: HashMap<String, Value>,
    ) -> Self {
        Self {
            id,
            app_name,
            user_id,
            state: std::sync::RwLock::new(instruction_state),
            history,
        }
    }
}

impl Session for ApplicationToolSession {
    fn id(&self) -> &str {
        &self.id
    }

    fn app_name(&self) -> &str {
        &self.app_name
    }

    fn user_id(&self) -> &str {
        &self.user_id
    }

    fn state(&self) -> &dyn State {
        self
    }

    fn conversation_history(&self) -> Vec<Content> {
        self.history.clone()
    }
}

impl State for ApplicationToolSession {
    fn get(&self, key: &str) -> Option<Value> {
        self.state.read().ok()?.get(key).cloned()
    }

    fn set(&mut self, key: String, value: Value) {
        if adk_rust::validate_state_key(&key).is_err() {
            return;
        }
        if let Ok(mut state) = self.state.write() {
            state.insert(key, value);
        }
    }

    fn all(&self) -> HashMap<String, Value> {
        self.state
            .read()
            .map(|state| state.clone())
            .unwrap_or_default()
    }
}

const fn model_reasoning_effort(effort: ReasoningEffort) -> ModelReasoningEffort {
    match effort {
        ReasoningEffort::Low => ModelReasoningEffort::Low,
        ReasoningEffort::Medium => ModelReasoningEffort::Medium,
        ReasoningEffort::High => ModelReasoningEffort::High,
        ReasoningEffort::XHigh => ModelReasoningEffort::XHigh,
        ReasoningEffort::Max => ModelReasoningEffort::Max,
        ReasoningEffort::None => ModelReasoningEffort::None,
        ReasoningEffort::Auto => ModelReasoningEffort::Auto,
    }
}

fn model_error(error: ModelFacadeError) -> AdkError {
    let category = match error {
        ModelFacadeError::InvalidConfiguration
        | ModelFacadeError::InvalidInvocation
        | ModelFacadeError::InvalidClaimContext
        | ModelFacadeError::ResourceExhausted => ErrorCategory::InvalidInput,
        ModelFacadeError::DependencyUnavailable => ErrorCategory::Unavailable,
    };
    AdkError::new(
        ErrorComponent::Model,
        category,
        "elitea_nested_agent.model_unavailable",
        "the nested agent model could not be bound",
    )
}

fn agent_configuration_error() -> AdkError {
    AdkError::new(
        ErrorComponent::Agent,
        ErrorCategory::InvalidInput,
        "elitea_nested_agent.invalid_configuration",
        "the nested agent configuration is invalid",
    )
}

pub(super) fn tool_input_error() -> AdkError {
    AdkError::new(
        ErrorComponent::Tool,
        ErrorCategory::InvalidInput,
        "elitea_nested_agent.invalid_task",
        "the nested agent task is invalid",
    )
}

/// The calls one Agent node's coordinator records the lineage of, across its
/// members' turns (FU-330 reshapes it; FU-291 keeps it).
pub(crate) const MAX_CALL_LINEAGE: usize = 1024;

/// FU-291: the upstream code of a call batch refused because its Agent
/// node's call-lineage store is full: a typed resource limit, never a broken
/// event channel.
pub(crate) const CALL_LINEAGE_LIMIT_CODE: &str = "elitea_nested_agent.call_lineage_limit";

/// The error an Agent's event stream ends with when it cannot record a call
/// batch's lineage: past the bound, the typed limit; otherwise (a changed or
/// malformed lineage) the event channel is broken.
pub(super) fn lineage_observation_error(error: &NativeAgentAssemblyError) -> AdkError {
    if error.code() == NativeAgentAssemblyErrorCode::ResourceExhausted {
        AdkError::new(
            ErrorComponent::Agent,
            ErrorCategory::InvalidInput,
            CALL_LINEAGE_LIMIT_CODE,
            "the Agent node's call-lineage store reached its bound",
        )
    } else {
        application_event_channel_error()
    }
}

pub(super) fn application_event_channel_error() -> AdkError {
    AdkError::new(
        ErrorComponent::Agent,
        ErrorCategory::Internal,
        "elitea_nested_agent.event_channel_unavailable",
        "the nested agent event channel is unavailable",
    )
}

/// The code a fixed Parallel member ends with when its Agent asks for a
/// decision no ledger card can take: a delegated sign-in (FU-250), or a pause
/// deeper inside the member's Agent (FU-246 covers the member's own Agent).
pub(crate) const FANOUT_AGENT_PAUSE_CODE: &str = "graph.fanout.agent_pause_unsupported";

/// FU-246: a fixed Parallel member's Agent that asks for a decision pauses
/// with its own ledger card. The card is built here, from the child's own
/// sensitive catalog, and the forwarded confirmation is marked so the root
/// projector persists it (the resume proof) without raising a second, legacy
/// pause. `None` outside a member. A pause no card can express (a delegated
/// sign-in, FU-250) ends the member typed instead.
fn fanout_member_pause(
    ctx: &dyn ToolContext,
    event: &mut Event,
    sensitive: &SensitiveToolCatalog,
) -> adk_rust::Result<Option<Value>> {
    if !matches!(
        pipeline_child_call(ctx),
        PipelineChildCall::Fanout | PipelineChildCall::FanoutRecovery
    ) {
        return Ok(None);
    }
    let card = super::events::fanout_member_card(event, sensitive).map_err(|_| {
        AdkError::new(
            ErrorComponent::Agent,
            ErrorCategory::Unsupported,
            FANOUT_AGENT_PAUSE_CODE,
            "a parallel branch's agent asked for a decision no card can take",
        )
    })?;
    event.provider_metadata.insert(
        super::events::FANOUT_MEMBER_PAUSE_KEY.to_owned(),
        "1".to_owned(),
    );
    Ok(Some(card))
}

pub(super) fn child_execution_error() -> AdkError {
    AdkError::new(
        ErrorComponent::Agent,
        ErrorCategory::Unavailable,
        "elitea_nested_agent.execution_failed",
        "the nested agent execution failed",
    )
}

/// A nested Agent's decided card cannot continue. The typed direct-HITL code is
/// kept as the error code, so the parent reports a readable reason: a "may
/// have started" refusal carries the registered recovery-refused code.
fn direct_hitl_execution_error(error: &super::direct_hitl::DirectHitlError) -> AdkError {
    match error.code() {
        super::direct_hitl::DirectHitlErrorCode::MayHaveStarted => AdkError::new(
            ErrorComponent::Agent,
            ErrorCategory::Unsupported,
            crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE,
            crate::protocol::output::RECOVERY_REFUSED_DETAIL,
        ),
        code => AdkError::new(
            ErrorComponent::Agent,
            ErrorCategory::InvalidInput,
            code.as_str(),
            "the nested agent continuation is invalid",
        ),
    }
}

fn nested_resume_execution_error(_error: NativeAgentAssemblyError) -> AdkError {
    AdkError::new(
        ErrorComponent::Agent,
        ErrorCategory::InvalidInput,
        "elitea_nested_agent.invalid_recursive_resume",
        "the recursive nested agent continuation is invalid",
    )
}

fn snapshot_error(error: crate::toolkits::FrozenToolSnapshotError) -> NativeAgentAssemblyError {
    let code = match error.code() {
        FrozenToolSnapshotErrorCode::InvalidInput => NativeAgentAssemblyErrorCode::InvalidInput,
        FrozenToolSnapshotErrorCode::ResourceExhausted => {
            NativeAgentAssemblyErrorCode::ResourceExhausted
        }
    };
    NativeAgentAssemblyError::new(code, "the nested application tool snapshot is malformed")
}

fn toolset_error(error: crate::toolkits::ToolsetMaterializationError) -> NativeAgentAssemblyError {
    let code = match error.code() {
        ToolsetMaterializationErrorCode::InvalidConfiguration => {
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        }
        ToolsetMaterializationErrorCode::UnsupportedToolkit => {
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        }
        ToolsetMaterializationErrorCode::DependencyUnavailable => {
            NativeAgentAssemblyErrorCode::DependencyUnavailable
        }
        ToolsetMaterializationErrorCode::ResourceExhausted => {
            NativeAgentAssemblyErrorCode::ResourceExhausted
        }
    };
    NativeAgentAssemblyError::new(code, "the nested application toolsets are unavailable")
}

fn mcp_toolset_error(error: &crate::toolkits::McpMaterializationError) -> NativeAgentAssemblyError {
    let code = match error.code() {
        McpMaterializationErrorCode::InvalidConfiguration => {
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        }
        McpMaterializationErrorCode::UnsupportedAuthority
        | McpMaterializationErrorCode::RetiredSseEndpoint
        | McpMaterializationErrorCode::SavedToolkitRequired
        | McpMaterializationErrorCode::OAuthAppUnattachable => {
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        }
        McpMaterializationErrorCode::AuthorizationRequired => {
            NativeAgentAssemblyErrorCode::AuthorizationFailed
        }
        McpMaterializationErrorCode::ResourceExhausted => {
            NativeAgentAssemblyErrorCode::ResourceExhausted
        }
        McpMaterializationErrorCode::DependencyUnavailable => {
            NativeAgentAssemblyErrorCode::DependencyUnavailable
        }
    };
    let message = error
        .visible_message()
        .unwrap_or("the nested application MCP toolsets are unavailable");
    // #982: the requirement travels with the error so the lifecycle can name
    // the toolkit that challenged instead of failing the turn anonymously.
    NativeAgentAssemblyError::new(code, message).with_authorization(error.authorization().cloned())
}

fn tool_binding_error(error: ToolBindingError) -> NativeAgentAssemblyError {
    let code = match error {
        ToolBindingError::InvalidConfiguration => {
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        }
        ToolBindingError::ResourceExhausted => NativeAgentAssemblyErrorCode::ResourceExhausted,
        ToolBindingError::DependencyUnavailable => {
            NativeAgentAssemblyErrorCode::DependencyUnavailable
        }
    };
    NativeAgentAssemblyError::new(
        code,
        "the nested model-callable toolkit namespace is invalid",
    )
}

fn invalid_configuration() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidConfiguration,
        "the nested application graph is invalid",
    )
}

const AMBIGUOUS_CHILD_INVOCATION_CODE: &str = "nested_application.ambiguous_child_invocation";

/// One child invocation id persisted under two different parent calls. Its history cannot be
/// joined to either call, so the continuation fails closed with its own typed reason. Histories
/// written before child ids were unique across processes can still carry such a collision.
fn ambiguous_child_invocation() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::InvalidConfiguration,
        "a nested application invocation is bound to two parent calls",
    )
    .with_cause(AMBIGUOUS_CHILD_INVOCATION_CODE, None)
}

fn unsupported_capability() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "the nested application kind is not yet available",
    )
}

fn resource_exhausted() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::ResourceExhausted,
        "the nested application graph exceeds its approved limit",
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_pipeline_call_marker_admits_only_the_fanout_flags() {
        let valid = |marker: Value| pipeline_call_marker_valid(&marker, "call-1", "agent");
        assert!(valid(json!({"call_id": "call-1", "tool_name": "agent"})));
        assert!(valid(
            json!({"call_id": "call-1", "tool_name": "agent", "fanout": true})
        ));
        assert!(valid(json!({"call_id": "call-1", "tool_name": "agent",
            "fanout": true, "recover_started": true})));
        // Recovery without a fan-out child, a false flag, an unknown key, or
        // another call is refused.
        assert!(!valid(
            json!({"call_id": "call-1", "tool_name": "agent", "recover_started": true})
        ));
        assert!(!valid(
            json!({"call_id": "call-1", "tool_name": "agent", "fanout": false})
        ));
        assert!(!valid(
            json!({"call_id": "call-1", "tool_name": "agent", "replay": true})
        ));
        assert!(!valid(json!({"call_id": "call-2", "tool_name": "agent"})));
        assert!(!valid(json!({"call_id": "call-1"})));
        // FU-323a U4: a root re-entry is valid only without `fanout`, and
        // `recover_started` still needs `fanout`; five keys are refused.
        assert!(valid(
            json!({"call_id": "call-1", "tool_name": "agent", "root_recovery": true})
        ));
        assert!(!valid(json!({"call_id": "call-1", "tool_name": "agent",
            "fanout": true, "root_recovery": true})));
        assert!(!valid(json!({"call_id": "call-1", "tool_name": "agent",
            "root_recovery": true, "recover_started": true})));
        assert!(!valid(
            json!({"call_id": "call-1", "tool_name": "agent", "root_recovery": false})
        ));
        assert!(!valid(json!({"call_id": "call-1", "tool_name": "agent",
            "fanout": true, "recover_started": true, "root_recovery": true})));
    }

    /// FU-323a: the child session is the one derivation the running child and
    /// the inspect step share, distinct per parent session, call and agent.
    #[test]
    fn the_child_session_is_derived_from_parent_call_and_agent() {
        let id =
            child_instruction_session_id("root", "call-1", "elitea_agent_51a94c5a8a50dbba37972889");
        assert!(id.starts_with("elitea-child-"));
        assert_eq!(
            id,
            child_instruction_session_id("root", "call-1", "elitea_agent_51a94c5a8a50dbba37972889")
        );
        for other in [
            child_instruction_session_id(
                "other",
                "call-1",
                "elitea_agent_51a94c5a8a50dbba37972889",
            ),
            child_instruction_session_id("root", "call-2", "elitea_agent_51a94c5a8a50dbba37972889"),
            child_instruction_session_id("root", "call-1", "elitea_agent_b562d9a80db4aba3e90bd74d"),
        ] {
            assert_ne!(id, other);
        }
        assert_eq!(
            application_tool_name((
                ApplicationId::from_test_number(3),
                ApplicationVersionId::from_test_number(4)
            )),
            "elitea_agent_51a94c5a8a50dbba37972889"
        );
    }

    // These fixtures exercise only the retained envelope's local integrity checks.
    // Typed checkpoint-family/scope validation is separately required before projection.
    fn retained_pipeline_shape_fixture() -> RetainedPipelinePause {
        let original_call = application_call_event(
            "pipeline-batch",
            "parent-invocation",
            APPLICATION_BRANCH_ROOT,
            "pipeline-call",
            "elitea_agent_2a12439b2d7df1208ad67ed1",
        );
        RetainedPipelinePause {
            schema: APPLICATION_RETAINED_PIPELINE_KEY.to_owned(),
            batch_event_id: original_call.id.clone(),
            ordinal: 1,
            parent_call_id: "pipeline-call".to_owned(),
            tool_name: "elitea_agent_2a12439b2d7df1208ad67ed1".to_owned(),
            arguments_digest: application_arguments_digest(original_call.tool_calls()[0].args)
                .unwrap(),
            checkpoint_thread_id: "pipeline-thread".to_owned(),
            interrupt_ids: BTreeSet::from(["interrupt-one".to_owned(), "interrupt-two".to_owned()]),
            original_call,
            events: vec![Event::with_id("scope-event", "scope-invocation")],
        }
    }

    fn retained_pipeline_probe_resume() -> ChildApplicationResume {
        let pause = retained_pipeline_shape_fixture();
        ChildApplicationResume {
            batch_event_id: pause.batch_event_id.clone(),
            tool_name: pause.tool_name.clone(),
            arguments: pause.original_call.tool_calls()[0].args.clone(),
            ordinal: pause.ordinal,
            history: Vec::new(),
            action: ChildApplicationResumeAction::RetainedPipeline(Box::new(pause)),
            held: Vec::new(),
        }
    }

    /// R1 (T-2A3): a root or continuation install stays one batch; only a
    /// fan-out member's install accumulates, and never twice for one call.
    #[tokio::test]
    async fn a_second_root_batch_is_refused_and_only_member_resumes_accumulate() {
        let one = |call: &str| HashMap::from([(call.to_owned(), retained_pipeline_probe_resume())]);
        let root = ApplicationResumeCoordinator::default();
        root.install_root(one("first")).await.unwrap();
        assert!(root.install_root(one("second")).await.is_err());
        assert!(root.install_root(one("first")).await.is_err());

        let members = ApplicationResumeCoordinator::default();
        members.install_member(one("item-0")).await.unwrap();
        members.install_member(one("item-2")).await.unwrap();
        assert!(members.install_member(one("item-0")).await.is_err());
        assert!(members.install_member(HashMap::new()).await.is_err());
        // A root batch never joins members' resumes.
        assert!(members.install_root(one("item-1")).await.is_err());
        assert!(members.has_resume("root-owner", "item-0").await);
        assert!(members.has_resume("root-owner", "item-2").await);
    }

    #[tokio::test]
    async fn retained_pipeline_resume_probe_keeps_exact_parent_route_without_consuming() {
        let coordinator = ApplicationResumeCoordinator::default();
        coordinator
            .install_root(HashMap::from([(
                "pipeline-call".to_owned(),
                retained_pipeline_probe_resume(),
            )]))
            .await
            .unwrap();
        coordinator
            .install_children(
                "nested-owner".to_owned(),
                HashMap::from([("nested-call".to_owned(), retained_pipeline_probe_resume())]),
            )
            .await
            .unwrap();
        assert!(
            !coordinator
                .has_resume("nested-owner", "pipeline-call")
                .await
        );
        assert!(coordinator.has_resume("nested-owner", "nested-call").await);
        assert!(coordinator.has_resume("nested-owner", "nested-call").await);
        assert!(coordinator.has_resume("root-owner", "pipeline-call").await);
        assert!(coordinator.has_resume("root-owner", "pipeline-call").await);
        assert!(
            coordinator
                .take("root-owner", "pipeline-call")
                .await
                .unwrap()
                .is_some()
        );
        assert!(!coordinator.has_resume("root-owner", "pipeline-call").await);
        assert!(coordinator.has_resume("nested-owner", "nested-call").await);
    }

    #[test]
    fn retained_pipeline_shape_keeps_original_batch_arguments_and_ordinal() {
        let pause = retained_pipeline_shape_fixture();
        pause.validate_basic().unwrap();
        // A structurally valid local fixture has no checkpoint family authority.
        assert!(pause.validate().is_err());

        let mut edited_args = retained_pipeline_shape_fixture();
        edited_args.arguments_digest =
            application_arguments_digest(&json!({"task":"changed"})).unwrap();
        assert!(edited_args.validate_basic().is_err());
        let mut edited_ordinal = retained_pipeline_shape_fixture();
        edited_ordinal.ordinal = 2;
        assert!(edited_ordinal.validate_basic().is_err());
        let mut edited_batch = retained_pipeline_shape_fixture();
        edited_batch.batch_event_id = "other-batch".to_owned();
        assert!(edited_batch.validate_basic().is_err());
        let mut projected_proof = retained_pipeline_shape_fixture();
        projected_proof
            .events
            .push(projected_proof.original_call.clone());
        assert!(projected_proof.validate_basic().is_err());
    }

    #[test]
    fn retained_pipeline_codec_denies_duplicate_leaf_ids_and_v1_payload_confusion() {
        let mut encoded = serde_json::to_value(retained_pipeline_shape_fixture()).unwrap();
        encoded["interrupt_ids"] = json!(["interrupt-one", "interrupt-one"]);
        assert!(serde_json::from_value::<RetainedPipelinePause>(encoded).is_err());
        let pipeline_encoded = serde_json::to_string(&retained_pipeline_shape_fixture()).unwrap();
        assert!(serde_json::from_str::<RetainedApplicationPause>(&pipeline_encoded).is_err());
        let ordinary = RetainedApplicationPause {
            interrupt_id: "interrupt-one".to_owned(),
            parent_call_id: "pipeline-call".to_owned(),
            events: vec![Event::with_id(
                "ordinary-confirmation",
                "ordinary-invocation",
            )],
        };
        assert!(
            serde_json::from_value::<RetainedPipelinePause>(
                serde_json::to_value(ordinary).unwrap(),
            )
            .is_err()
        );
        let mut mixed = Event::new("replay-container");
        mixed.provider_metadata.insert(
            APPLICATION_RETAINED_PIPELINE_KEY.to_owned(),
            pipeline_encoded,
        );
        mixed
            .provider_metadata
            .insert(APPLICATION_RETAINED_PAUSE_KEY.to_owned(), "{}".to_owned());
        assert!(retained_application_events(&mixed).is_err());
    }

    #[test]
    fn retained_pipeline_shape_excludes_completed_results_and_duplicate_events() {
        let mut completed = retained_pipeline_shape_fixture();
        completed.events[0].llm_response.content = Some(Content {
            role: "tool".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: adk_rust::FunctionResponseData::new(
                    "completed-tool",
                    json!({"response":"already done"}),
                ),
                id: Some("completed-call".to_owned()),
                annotations: None,
            }],
        });
        assert!(completed.validate_basic().is_err());
        let mut duplicate = retained_pipeline_shape_fixture();
        duplicate.events.push(duplicate.events[0].clone());
        assert!(duplicate.validate_basic().is_err());
    }

    #[test]
    fn retained_pipeline_shape_enforces_combined_proof_and_family_bounds() {
        let mut oversized = retained_pipeline_shape_fixture();
        oversized.events[0].provider_metadata.insert(
            "bounded-family-fixture".to_owned(),
            "x".repeat(MAX_PIPELINE_TOOL_PENDING_BYTES),
        );
        assert!(oversized.validate_basic().is_err());
        let mut too_many = retained_pipeline_shape_fixture();
        too_many.events = (0..=MAX_RETAINED_PIPELINE_EVENTS)
            .map(|index| Event::with_id(format!("event-{index}"), "scope-invocation"))
            .collect();
        assert!(too_many.validate_basic().is_err());
        let mut too_many_ids = serde_json::to_value(retained_pipeline_shape_fixture()).unwrap();
        too_many_ids["interrupt_ids"] = json!(
            (0..=MAX_PIPELINE_APPLICATION_SCOPE_DECISIONS)
                .map(|index| format!("interrupt-{index}"))
                .collect::<Vec<_>>()
        );
        assert!(serde_json::from_value::<RetainedPipelinePause>(too_many_ids).is_err());
    }

    #[test]
    fn child_resume_task_accepts_bounded_variable_arguments_but_pipeline_api_stays_task_only() {
        let args = json!({"task":"continue", "audience":"operators"});
        assert_eq!(application_task_with_variables(&args).unwrap(), "continue");
        assert!(application_task(&args).is_err());
        assert!(application_task_with_variables(&json!({"task":""})).is_err());
        assert!(
            application_task_with_variables(
                &json!({"task":"work", "audience":"x".repeat(MAX_APPLICATION_TASK_BYTES)})
            )
            .is_err()
        );
    }

    #[test]
    fn application_hop_task_preserves_launch_inputs_and_rejects_unknown_keys() {
        let launch_args = json!({
            "kind": "agent",
            "id": ApplicationId::from_test_number(10),
            "task": "analyze",
            "inputs": {"env": "prod"},
        });
        assert_eq!(
            application_hop_task("launch_capability", &launch_args).unwrap(),
            "analyze\n\nInputs: {\"env\":\"prod\"}"
        );
        let unknown = json!({
            "kind": "agent",
            "id": ApplicationId::from_test_number(10),
            "task": "analyze",
            "unexpected": true,
        });
        assert_eq!(
            application_hop_task("launch_capability", &unknown)
                .unwrap_err()
                .code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );
        let ordinary = json!({"task": "continue", "audience": "operators"});
        assert_eq!(
            application_hop_task("saved_agent", &ordinary).unwrap(),
            "continue"
        );
    }

    #[tokio::test]
    async fn without_orchestrator_launch_scope_clears_inherited_scope() {
        use crate::agents::graph::http_action::HttpActionError;
        use crate::agents::pipeline::saved_child_http::CodeVisitScope;
        use crate::agents::pipeline::saved_child_scope_provider::{
            SavedChildPurpose, SavedChildScopeProvider,
        };

        struct DummyScope;
        #[async_trait]
        impl SavedChildScopeProvider for DummyScope {
            async fn for_visit(
                &self,
                _thread: &str,
                _node: &str,
                _purpose: SavedChildPurpose,
            ) -> Result<CodeVisitScope, HttpActionError> {
                Err(HttpActionError::PolicyDenied)
            }
        }

        with_orchestrator_launch_scope(
            OrchestratorLaunchScope {
                parent_scope: Some(Arc::new(DummyScope)),
                agent_thread: "e1:root/orch-v1:test".to_owned(),
                enclosing_depth: 1,
                launch_branch_depth: 1,
            },
            async {
                assert!(current_orchestrator_launch_scope().is_some());
                without_orchestrator_launch_scope(async {
                    assert!(current_orchestrator_launch_scope().is_none());
                })
                .await;
                assert!(current_orchestrator_launch_scope().is_some());
            },
        )
        .await;
    }

    #[test]
    fn child_fatal_channel_preserves_incomplete_continuation() {
        let error = application_signal_event(ApplicationEventSignal::Fatal(
            ApplicationEventFailure::OutputContinuation(
                crate::agents::model_checkpoint::output::ContinuationFailure::CallLimit,
            ),
        ))
        .unwrap_err();
        assert_eq!(error.code, "model.output_continuation_failed");
        assert!(matches!(
            crate::agents::model_checkpoint::output::failure_reason(&error),
            Some(crate::agents::model_checkpoint::output::ContinuationFailure::CallLimit)
        ));
    }

    #[test]
    fn child_continuation_is_an_error_report_not_a_successful_answer() {
        let error = crate::agents::model_checkpoint::output::failed(
            crate::agents::model_checkpoint::output::ContinuationFailure::CallLimit,
        );
        let report =
            child_failure_report(&error, Some("accepted prefix".into()), false, None).unwrap();
        assert!(report.get("response").is_none());
        assert!(report["error"].is_string());
        assert_eq!(report["failure"]["retryable"], false);
        assert_eq!(report["failure"]["recoverable"], true);
        assert_eq!(report["failure"]["partial_output"], "accepted prefix");
        assert_eq!(report["failure"]["partial_output_available"], true);
        assert_eq!(report["failure"]["code"], "OUTPUT_CONTINUATION_EXHAUSTED");
    }

    #[test]
    fn pipeline_agent_node_continuation_failure_cannot_become_tool_data() {
        let error = crate::agents::model_checkpoint::output::failed(
            crate::agents::model_checkpoint::output::ContinuationFailure::CallLimit,
        );
        assert!(child_failure_report(&error, Some("incomplete".into()), true, None).is_none());
    }

    #[test]
    fn child_control_failures_do_not_become_recoverable_reports() {
        for code in [
            "cancelled",
            "tool.authorization_required",
            "runtime.invalid_state",
        ] {
            let error = AdkError::new(
                ErrorComponent::Agent,
                ErrorCategory::Internal,
                code,
                "PRIVATE_PROVIDER_BODY",
            );
            assert!(child_failure_report(&error, None, false, None).is_none());
        }
        let error = AdkError::new(
            ErrorComponent::Model,
            ErrorCategory::Internal,
            "model.output_continuation_failed",
            "PRIVATE_PROVIDER_BODY",
        );
        let report = child_failure_report(&error, None, false, None).unwrap();
        assert!(!report.to_string().contains("PRIVATE_PROVIDER_BODY"));
        assert_eq!(report["failure"]["partial_output_available"], false);
    }

    #[test]
    fn known_child_model_failures_preserve_policy_without_provider_text() {
        for (code, public_code, retryable, recovery) in [
            (
                "model_gateway.rate_limited",
                "MODEL_RATE_LIMITED",
                true,
                "verify_before_retry",
            ),
            (
                "model_gateway.forbidden",
                "MODEL_ACCESS_DENIED",
                false,
                "ask_administrator",
            ),
            (
                "model_gateway.budget_exhausted",
                "MODEL_BUDGET_EXHAUSTED",
                false,
                "ask_administrator",
            ),
            (
                "context_budget_exceeded",
                "CONTEXT_BUDGET_EXCEEDED",
                false,
                "revise_task",
            ),
            (
                "pipeline.input_limit",
                "PIPELINE_INPUT_LIMIT",
                false,
                "revise_task",
            ),
            (
                "pipeline.result_invalid",
                "PIPELINE_RESULT_INVALID",
                false,
                "revise_task",
            ),
            (
                "anthropic_gateway.provider_error",
                "MODEL_PROVIDER_FAILURE",
                true,
                "verify_before_retry",
            ),
        ] {
            let error = AdkError::new(
                ErrorComponent::Model,
                ErrorCategory::Internal,
                code,
                "SECRET_PROVIDER_BODY",
            );
            let report = child_failure_report(&error, Some("partial".into()), false, None).unwrap();
            assert_eq!(report["failure"]["code"], public_code);
            assert_eq!(report["failure"]["retryable"], retryable);
            assert_eq!(report["failure"]["recovery_action"], recovery);
            assert!(report.get("response").is_none());
            assert!(!report.to_string().contains("SECRET_PROVIDER_BODY"));
            assert!(child_failure_report(&error, None, true, None).is_none());
            let terminal = application_signal_event(ApplicationEventSignal::Fatal(
                ApplicationEventFailure::Model(code),
            ))
            .unwrap_err();
            assert_eq!(terminal.code, code);
            assert!(!terminal.to_string().contains("SECRET_PROVIDER_BODY"));
        }
    }

    /// #4114: a child whose model's provider answered in a format the
    /// platform could not read tells the parent which model, never provider
    /// text.
    #[test]
    fn an_unreadable_child_answer_names_the_model() {
        let error = crate::protocol::model_detail::name_unreadable(
            AdkError::new(
                ErrorComponent::Model,
                ErrorCategory::Unavailable,
                "anthropic_gateway.invalid_stream",
                "SECRET_PROVIDER_BODY",
            ),
            "run-4114-child",
            "global.anthropic.claude-haiku-5-5",
        );
        let report = child_failure_report(&error, None, false, Some("configured-model")).unwrap();
        assert_eq!(report["failure"]["code"], "MODEL_RESPONSE_INVALID");
        assert_eq!(report["failure"]["retryable"], true);
        assert_eq!(report["failure"]["recovery_action"], "verify_before_retry");
        assert_eq!(
            report["failure"]["model"],
            "global.anthropic.claude-haiku-5-5"
        );
        let message = report["failure"]["message"].as_str().unwrap();
        assert!(
            message.contains("global.anthropic.claude-haiku-5-5"),
            "{message}"
        );
        assert!(
            message.contains("format the platform could not read"),
            "{message}"
        );
        assert!(!report.to_string().contains("SECRET_PROVIDER_BODY"));

        // An error rebuilt on the way up (a graph node) lost the facade's name:
        // the model the run's slot noted stands in.
        let rebuilt = AdkError::new(
            ErrorComponent::Model,
            ErrorCategory::Internal,
            "model_gateway.invalid_sse",
            "SECRET_PROVIDER_BODY",
        );
        let report = child_failure_report(&rebuilt, None, false, Some("gpt-6-luna")).unwrap();
        assert_eq!(report["failure"]["model"], "gpt-6-luna");

        // Any other failure names no model.
        let other = AdkError::new(
            ErrorComponent::Model,
            ErrorCategory::Internal,
            "model_gateway.incomplete_stream",
            "SECRET_PROVIDER_BODY",
        );
        let report = child_failure_report(&other, None, false, Some("gpt-6-luna")).unwrap();
        assert!(report["failure"]["model"].is_null());
    }

    fn application_call_event(
        id: &str,
        invocation_id: &str,
        branch: &str,
        call_id: &str,
        tool_name: &str,
    ) -> Event {
        let mut event = Event::with_id(id, invocation_id);
        event.branch = branch.to_owned();
        event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: tool_name.to_owned(),
                args: json!({"task": "Resolve the delegated name"}),
                id: Some(call_id.to_owned()),
                thought_signature: None,
            }],
        });
        event
    }

    fn two_tier_application_events(parent_call_id: &str) -> Vec<Event> {
        let root = application_call_event(
            "root-call-event",
            "root-invocation",
            APPLICATION_BRANCH_ROOT,
            "call-orchestrator",
            "elitea_agent_b8da75fd4ad41254fab02070",
        );
        let mut child = application_call_event(
            "child-call-event",
            "orchestrator-invocation",
            &format!("{APPLICATION_BRANCH_ROOT}.application_1"),
            "call-resolver",
            "elitea_agent_2fff8df93d84de7cd81251b2",
        );
        child.provider_metadata.insert(
            DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
            "root-invocation".to_owned(),
        );
        child.provider_metadata.insert(
            DESCENDANT_PARENT_CALL_KEY.to_owned(),
            parent_call_id.to_owned(),
        );
        vec![root, child]
    }

    #[test]
    fn recursive_application_route_requires_an_exact_parent_chain() {
        let valid = application_call_chain_from(
            &two_tier_application_events("call-orchestrator"),
            "resolver-invocation",
            "orchestrator-invocation",
            "call-resolver",
            &format!("{APPLICATION_BRANCH_ROOT}.application_1.application_2"),
        )
        .expect("exact two-tier application chain");
        assert_eq!(valid.len(), 2);
        assert_eq!(valid[0].call_id, "call-resolver");
        assert_eq!(valid[1].call_id, "call-orchestrator");

        let Err(error) = application_call_chain_from(
            &two_tier_application_events("missing-root-call"),
            "resolver-invocation",
            "orchestrator-invocation",
            "call-resolver",
            &format!("{APPLICATION_BRANCH_ROOT}.application_1.application_2"),
        ) else {
            panic!("broken parent identity must fail closed");
        };
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );

        let mut broken_branch = two_tier_application_events("call-orchestrator");
        broken_branch[1].branch = format!("{APPLICATION_BRANCH_ROOT}.application_9");
        let Err(error) = application_call_chain_from(
            &broken_branch,
            "resolver-invocation",
            "orchestrator-invocation",
            "call-resolver",
            &format!("{APPLICATION_BRANCH_ROOT}.application_1.application_2"),
        ) else {
            panic!("a mismatched branch ancestry must fail closed");
        };
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );
    }

    /// One agent child persisted under a parent call, then a later turn's child under its own
    /// re-persisted parent call (pipeline nodes re-persist their call each turn).
    fn child_under_turn(turn: &str, call_event_id: &str, child_invocation: &str) -> [Event; 2] {
        let call = application_call_event(
            call_event_id,
            turn,
            APPLICATION_BRANCH_ROOT,
            "pipeline:override_call:0",
            "elitea_agent_b8da75fd4ad41254fab02070",
        );
        let mut child = Event::with_id(format!("{call_event_id}-child"), child_invocation);
        child.branch = format!("{APPLICATION_BRANCH_ROOT}.application_1");
        child.llm_response.content = Some(Content::new("model").with_text("child turn"));
        child.provider_metadata.insert(
            DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
            turn.to_owned(),
        );
        child.provider_metadata.insert(
            DESCENDANT_PARENT_CALL_KEY.to_owned(),
            "pipeline:override_call:0".to_owned(),
        );
        [call, child]
    }

    #[test]
    fn a_child_invocation_id_under_two_parent_calls_fails_closed_with_its_reason() {
        let mut distinct = child_under_turn("turn-1", "call-turn-1", "elitea-child-a").to_vec();
        distinct.extend(child_under_turn("turn-2", "call-turn-2", "elitea-child-b"));
        assert_eq!(
            application_resume_history(&distinct, "elitea-child-b")
                .expect("distinct child ids each keep their own parent-call route")
                .len(),
            1
        );

        // A Worker that named children from a per-process counter reused `elitea-child-1` for
        // the resumed child after a restart: one id under two persisted parent-call events.
        let mut reused = child_under_turn("turn-1", "call-turn-1", "elitea-child-1").to_vec();
        reused.extend(child_under_turn("turn-2", "call-turn-2", "elitea-child-1"));
        let Err(error) = application_resume_history(&reused, "elitea-child-2") else {
            panic!("a reused child invocation id must fail closed");
        };
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );
        assert_eq!(
            error
                .cause()
                .map(super::super::runtime::NativeAgentAssemblyCause::code),
            Some(AMBIGUOUS_CHILD_INVOCATION_CODE)
        );
    }

    #[test]
    fn recursive_application_route_rejects_a_fourth_agent_tier() {
        let Err(error) = application_call_chain_from(
            &two_tier_application_events("call-orchestrator"),
            "resolver-invocation",
            "orchestrator-invocation",
            "call-resolver",
            &format!("{APPLICATION_BRANCH_ROOT}.application_1.application_2.application_3"),
        ) else {
            panic!("a fourth agent tier must fail closed");
        };
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );
    }
}

#[cfg(test)]
mod live_nested_events_tests {
    use super::*;
    use crate::agents::dispatch_journal::{DispatchOwner, test_dispatched_record};

    fn owner() -> DispatchOwner {
        DispatchOwner::new("execution-1", 1)
    }

    fn batch_event(branch: &str, owner: Option<&DispatchOwner>, child: bool) -> Event {
        let batch = ApplicationReplayBatch {
            event_id: "original-batch".to_owned(),
            interrupt_ids: BTreeSet::from(["hitl-1".to_owned()]),
            call_ordinals: BTreeMap::from([("call_child".to_owned(), 1)]),
            held_ordinals: BTreeMap::new(),
        };
        let mut event = Event::new("inv-2");
        "elitea-agent".clone_into(&mut event.author);
        branch.clone_into(&mut event.branch);
        event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "elitea_agent_b8da75fd4ad41254fab02070".to_owned(),
                args: json!({}),
                id: Some("call_child".to_owned()),
                thought_signature: None,
            }],
        });
        event.llm_response.provider_metadata = Some(match owner {
            Some(owner) => json!({
                APPLICATION_REPLAY_BATCH_KEY: batch,
                APPLICATION_REPLAY_OWNER_KEY: owner,
            }),
            None => json!({ APPLICATION_REPLAY_BATCH_KEY: batch }),
        });
        if child {
            event.provider_metadata.insert(
                DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
                "elitea-child-1".to_owned(),
            );
        }
        event
    }

    fn dead_continuation(root_owner: Option<&DispatchOwner>) -> Vec<Event> {
        let submitted = HashSet::from(["hitl-1".to_owned()]);
        let mut earlier = Event::new("inv-1");
        earlier.llm_response.content = Some(Content::new("user").with_text("current"));
        let mut marker = Event::new("inv-2");
        "user".clone_into(&mut marker.author);
        marker.llm_response.content = Some(nested_resume_user_content(&submitted));
        vec![
            earlier,
            marker,
            batch_event("elitea.saved_applications", root_owner, false),
            // A depth-2 child forwards its own batch for the same grandchild card.
            batch_event("elitea.saved_applications.application_1", None, true),
            test_dispatched_record("elitea-child-2", "hitl-1", "call_mcp", owner()),
        ]
    }

    /// #1321 review rounds 5–6: a dead continuation owns its marker, the root's
    /// replayed call, each child's replayed call and those calls' results. A new
    /// pause, a child's later turn (another call, or text), a child result at the
    /// parent (it finished), model text or another user turn is an advance.
    #[test]
    #[allow(clippy::too_many_lines)] // One ordered table of owned and advancing events.
    fn a_dead_continuation_owns_only_its_marker_replayed_calls_and_their_results() {
        let owns = |events: &[&Event]| {
            let mut suffix = ContinuationSuffix::default();
            events
                .iter()
                .all(|event| suffix.owns(event, is_pipeline_resume_marker))
        };
        let mut marker = Event::new("inv-2");
        "user".clone_into(&mut marker.author);
        marker.llm_response.content =
            Some(Content::new("user").with_text(crate::agents::session::PIPELINE_RESUME_MARKER));
        let replayed = batch_event("elitea.saved_applications", None, false);
        let child_call = batch_event("elitea.saved_applications.application_1", None, true);
        let mut child_result = Event::new(&child_call.invocation_id);
        "elitea.saved_applications.application_1".clone_into(&mut child_result.branch);
        child_result.llm_response.content = Some(Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: adk_rust::FunctionResponseData::new(
                    "lookup",
                    json!({"written": true}),
                ),
                id: Some("call_mcp".to_owned()),
                annotations: None,
            }],
        });
        assert!(owns(&[&marker, &replayed, &child_call, &child_result]));
        // The child's next turn called another tool: an advance.
        assert!(!owns(&[
            &marker,
            &replayed,
            &child_call,
            &child_result,
            &child_call
        ]));
        let mut child_text = child_result.clone();
        child_text.llm_response.content = Some(Content::new("model").with_text("child answer"));
        assert!(!owns(&[&marker, &replayed, &child_call, &child_text]));
        let mut paused = child_call.clone();
        paused.actions.tool_confirmation = Some(adk_rust::ToolConfirmationRequest {
            tool_name: "lookup".to_owned(),
            function_call_id: Some("call_mcp".to_owned()),
            args: json!({}),
        });
        assert!(!owns(&[&paused]), "a new pause is an advance");
        let mut finished = child_result.clone();
        "elitea.saved_applications".clone_into(&mut finished.branch);
        finished.provider_metadata.clear();
        assert!(
            !owns(&[&finished]),
            "a child result at the parent is an advance"
        );
        let mut text = Event::new("inv-2");
        "elitea-agent".clone_into(&mut text.author);
        "elitea.saved_applications".clone_into(&mut text.branch);
        text.llm_response.content = Some(Content::new("model").with_text("node output"));
        assert!(!owns(&[&text]), "model text is an advance");
        let mut other_user = Event::new("inv-3");
        "user".clone_into(&mut other_user.author);
        other_user.llm_response.content = Some(Content::new("user").with_text("a new turn"));
        assert!(!owns(&[&other_user]));

        // A model-checkpoint record is never set aside (no double recovery).
        let mut recovery = Event::new("inv-2");
        "elitea-recovery".clone_into(&mut recovery.author);
        recovery
            .actions
            .state_delta
            .insert("elitea.agent.recovery.v1".to_owned(), json!({"version": 1}));
        assert!(
            !owns(&[&marker, &recovery, &replayed]),
            "a model-checkpoint record is not a dead continuation's"
        );
        // A child agent's state-only start (its instruction or planner state).
        let mut start = Event::new(&child_call.invocation_id);
        "elitea.saved_applications.application_1".clone_into(&mut start.branch);
        let scope = "s:a";
        start.actions.state_delta.insert(
            format!(
                "{}{}",
                elitea_agent_runtime::planner::STATE_PREFIX,
                elitea_agent_runtime::instruction_authority::content_digest(scope)
            ),
            json!({"schema": 1, "scope": scope, "plan": null}),
        );
        assert!(
            owns(&[&replayed, &start, &child_call]),
            "a state-only start is owned"
        );
        let mut node_state = start.clone();
        node_state.actions.state_delta = HashMap::from([("result".to_owned(), json!(1))]);
        assert!(!owns(&[&node_state]), "other state changes are an advance");
        // A grandchild's result reaching its parent child: that child finished.
        let mut grandchild = batch_event(
            "elitea.saved_applications.application_1.application_1",
            None,
            true,
        );
        "elitea-grandchild-1".clone_into(&mut grandchild.invocation_id);
        grandchild.provider_metadata.insert(
            DESCENDANT_PARENT_CALL_KEY.to_owned(),
            "call_grandchild".to_owned(),
        );
        let mut grandchild_result = child_result.clone();
        if let Some(Part::FunctionResponse { id, .. }) = grandchild_result
            .llm_response
            .content
            .as_mut()
            .and_then(|content| content.parts.first_mut())
        {
            *id = Some("call_grandchild".to_owned());
        }
        assert!(owns(&[&replayed, &child_call, &grandchild]));
        assert!(
            !owns(&[&replayed, &child_call, &grandchild, &grandchild_result]),
            "a grandchild's result at its parent is an advance"
        );
    }

    /// #1321 code review round 3: the replacement of the same execution sets the
    /// dead continuation aside, also when a depth-2 child forwarded its own batch;
    /// another execution, or a batch without an owner, is stale.
    #[test]
    fn only_this_executions_dead_root_continuation_is_set_aside() {
        let submitted = HashSet::from(["hitl-1".to_owned()]);
        let events = dead_continuation(Some(&owner()));
        let live = live_nested_events(&events, &submitted, &owner()).expect("same execution");
        assert_eq!(
            live.len(),
            1,
            "everything from the dead marker on is set aside"
        );
        assert!(
            live_nested_events(&events, &submitted, &DispatchOwner::new("execution-2", 1)).is_err()
        );
        let unstamped = dead_continuation(None);
        assert!(live_nested_events(&unstamped, &submitted, &owner()).is_err());
        // No consumer of the card: the session is used as it is.
        assert_eq!(
            live_nested_events(&events[..1], &submitted, &owner())
                .expect("untouched")
                .len(),
            1
        );
    }
}

/// The argument-aware confirmation gate of a saved agent run as a tool: its
/// untrusted-act gate, with `ask_user` pausing only when its arguments decode
/// (#3944), and around them the check of its tools under the discovery floor
/// (ADR-0080).
fn saved_agent_call_gate(
    internal_tools: InternalToolCatalog,
    sensitive_tools: &SensitiveToolCatalog,
) -> Option<Arc<dyn adk_rust::agent::ToolCallConfirmation>> {
    sensitive_tools.discovery_gate(super::internal_tools::ask_user_gate(
        internal_tools.ask_user_enabled(),
        sensitive_tools.untrusted_act_gate(None),
    ))
}

/// #3944: a saved agent pauses an `ask_user` call only when its arguments decode.
#[cfg(test)]
mod saved_agent_gate_tests {
    use super::{InternalToolCatalog, SensitiveToolCatalog, saved_agent_call_gate};
    use serde_json::json;

    #[tokio::test]
    async fn a_saved_agent_pauses_only_a_decodable_ask_user_call() {
        let gate = saved_agent_call_gate(
            InternalToolCatalog::empty().with_ask_user(),
            &SensitiveToolCatalog::default(),
        )
        .expect("a saved agent that serves ask_user is gated");
        assert!(
            gate.requires_confirmation("ask_user", &json!({"questions": [{"question": "Which?"}]}))
                .await
        );
        assert!(
            !gate
                .requires_confirmation("ask_user", &json!({"question": "Which?"}))
                .await
        );
        assert!(
            saved_agent_call_gate(
                InternalToolCatalog::empty(),
                &SensitiveToolCatalog::default()
            )
            .is_none(),
            "no ask_user, no gate"
        );
    }
}

#[cfg(test)]
mod pipeline_call_lineage_transport_tests {
    use super::*;

    /// One model batch of a member's Agent with one call.
    fn batch(index: usize) -> Event {
        let mut event = Event::with_id(format!("batch-{index}"), format!("member-{index}"));
        event.author = "member-agent".to_owned();
        event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "elitea_agent_ea20acc06a6ce2bf73c1a6c4".to_owned(),
                args: json!({"task": format!("topic {index}")}),
                id: Some(format!("call-{index}")),
                thought_signature: None,
            }],
        });
        event
    }

    /// FU-291 (orchestrator item 2): the node's call-lineage store holds
    /// `MAX_CALL_LINEAGE` calls; the next one is refused, and the refusal
    /// reaches the run as a typed, registered resource limit (and a member
    /// as a typed refused node), never as a broken event channel (Internal).
    #[tokio::test]
    async fn the_call_lineage_store_admits_1024_calls_and_refuses_the_1025th_typed() {
        let coordinator = ApplicationResumeCoordinator::default();
        for index in 0..MAX_CALL_LINEAGE {
            coordinator
                .observe_call_lineage(&batch(index))
                .await
                .unwrap_or_else(|_| panic!("call {index} is within the bound"));
        }
        // The same call observed again (a replay) is not a new entry.
        coordinator.observe_call_lineage(&batch(0)).await.unwrap();
        let Err(refused) = coordinator
            .observe_call_lineage(&batch(MAX_CALL_LINEAGE))
            .await
        else {
            panic!("the 1025th call was admitted");
        };
        let error = lineage_observation_error(&refused);
        assert_eq!(error.code, CALL_LINEAGE_LIMIT_CODE);
        let kind = crate::protocol::output::model_failure(Some(error.code));
        assert_eq!(
            kind,
            crate::protocol::output::RuntimeFailureKind::ResourceExhausted
        );
        let (_, message, retryable) = crate::protocol::output::runtime_error_policy(kind);
        assert_eq!(
            message,
            "The execution exceeded an approved resource limit."
        );
        assert!(!retryable);
        // A nested Agent reports it to its parent model as a tool error.
        let report = child_failure_report(&error, None, false, None).expect("a typed report");
        assert_eq!(report["failure"]["retryable"], false);
        // A changed lineage stays a broken channel, never the limit.
        let mut changed = batch(1);
        if let Some(Part::FunctionCall { args, .. }) = changed
            .llm_response
            .content
            .as_mut()
            .and_then(|content| content.parts.first_mut())
        {
            *args = json!({"task": "another topic"});
        }
        let Err(broken) = coordinator.observe_call_lineage(&changed).await else {
            panic!("a changed lineage was admitted");
        };
        assert_eq!(
            lineage_observation_error(&broken).code,
            "elitea_nested_agent.event_channel_unavailable"
        );
    }
    #[test]
    fn same_bounded_replay_receipt_survives_descendant_transport_and_mismatches_fail_closed() {
        let batch = ApplicationReplayBatch {
            event_id: "original-batch".to_owned(),
            interrupt_ids: BTreeSet::from(["leaf-1".to_owned()]),
            call_ordinals: BTreeMap::from([("call-1".to_owned(), 2)]),
            held_ordinals: BTreeMap::new(),
        };
        let mut event = Event::new("replay-runtime");
        event.llm_response.provider_metadata = Some(
            json!({"elitea.application.replay_batch.v1":serde_json::to_value(&batch).unwrap()}),
        );
        assert_eq!(
            original_application_batch_id(&event).unwrap(),
            "original-batch"
        );
        assert_eq!(
            application_replay_ordinal(&event, "call-1").unwrap(),
            Some(2)
        );
        event.provider_metadata.insert(
            ADK_LLM_RESPONSE_METADATA_KEY.to_owned(),
            serde_json::to_string(&event.llm_response).unwrap(),
        );
        assert_eq!(
            original_application_batch_id(&event).unwrap(),
            "original-batch"
        );
        let mut changed = event.llm_response.clone();
        changed.provider_metadata.as_mut().unwrap()[APPLICATION_REPLAY_BATCH_KEY]["event_id"] =
            json!("changed");
        event.provider_metadata.insert(
            ADK_LLM_RESPONSE_METADATA_KEY.to_owned(),
            serde_json::to_string(&changed).unwrap(),
        );
        assert!(original_application_batch_id(&event).is_err());
        event.provider_metadata.insert(
            ADK_LLM_RESPONSE_METADATA_KEY.to_owned(),
            "malformed".to_owned(),
        );
        assert!(original_application_batch_id(&event).is_err());
        event
            .provider_metadata
            .remove(ADK_LLM_RESPONSE_METADATA_KEY);
        event.llm_response.provider_metadata.as_mut().unwrap()[APPLICATION_REPLAY_BATCH_KEY]["call_ordinals"]
            ["call-1"] = json!(0);
        assert!(original_application_batch_id(&event).is_err());
    }

    #[tokio::test(flavor = "current_thread")]
    async fn pipeline_subtree_and_pipeline_deps_forbid_child_steering_while_ordinary_agent_allows()
    {
        struct StubSteering;
        #[async_trait]
        impl crate::state::TurnSteering for StubSteering {
            fn bind_checkpoint(&self) {}
            fn checkpoint_ids(&self) -> Vec<String> {
                Vec::new()
            }
            fn restored(&self, _ids: &[String]) {}
            async fn persisted(&self, _ids: &[String]) {}
        }
        #[async_trait]
        impl adk_rust::agent::SteeringSource for StubSteering {
            async fn take(&self, _ctx: Arc<dyn InvocationContext>) -> Vec<Content> {
                vec![Content::new("user").with_text("steer")]
            }
        }
        struct StubLease;
        impl crate::state::StateWriterLease for StubLease {
            fn ensure_current(&self) -> Result<(), crate::state::StateWriterLeaseLost> {
                Ok(())
            }
            fn subagent_steering_source(
                &self,
                call_id: &str,
            ) -> Option<Arc<dyn crate::state::TurnSteering>> {
                (!call_id.is_empty())
                    .then(|| Arc::new(StubSteering) as Arc<dyn crate::state::TurnSteering>)
            }
        }

        let lease: Arc<dyn crate::state::StateWriterLease> = Arc::new(StubLease);
        let child_steering = lease.subagent_steering_source("call-saved-1");
        assert!(child_steering.is_some());

        // Ordinary saved agent (outside pipeline subtree) receives CHILD_TURN_STEERING.
        CHILD_TURN_STEERING
            .scope(child_steering.clone(), async {
                assert!(!in_pipeline_subtree());
                assert!(current_child_turn_steering().is_some());

                // Inside a pipeline subtree, child steering MUST fail closed to None.
                with_pipeline_subtree(async {
                    assert!(in_pipeline_subtree());
                    assert!(current_child_turn_steering().is_none());
                })
                .await;
            })
            .await;

        // Inside fan-out / member tool pipelines (pipeline-owned child agent), fails closed.
        CHILD_TURN_STEERING
            .scope(child_steering, async {
                with_member_tool_pipelines(
                    MemberToolPipelines {
                        admission: None,
                        agent_thread: "t".to_owned(),
                        parent_scope: None,
                        parallel_binding: None,
                    },
                    async {
                        assert!(in_pipeline_subtree());
                        assert!(current_child_turn_steering().is_none());
                    },
                )
                .await;
            })
            .await;
    }

    #[test]
    fn child_action_capabilities_propagates_minimal_code_flags_from_owner_and_definition() {
        use crate::agents::pipeline::saved_child_scope_provider::{
            SavedChildHttpOwner, SavedChildPurpose,
        };

        const PLAIN_CODE_YAML: &str = r"state:
  input: {type: str}
  out: {type: str}
entry_point: tidy
nodes:
  - id: tidy
    type: code
    language: python
    code: {type: fixed, value: '1'}
    output: [out]
    transition: END
";
        let def = crate::agents::graph::compiler::PipelineDefinition::from_yaml(PLAIN_CODE_YAML)
            .expect("parse plain code");

        // Fallback to definition when no saved_http_owner is present.
        let fallback = ChildActionCapabilities::from_pipeline(
            &def,
            &crate::agents::graph::compiler::PipelineNodeRuntimes::default(),
        );
        assert_eq!(fallback, ChildActionCapabilities::CODE);

        // SavedChildHttpOwner takes precedence and preserves exact declared Code flags.
        let owner = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(10),
            ApplicationVersionId::from_test_number(20),
            &[0x11; 32],
            BTreeSet::from(["tidy".to_owned()]),
        )
        .with_action_kinds(false, false)
        .with_code_capabilities(true, false, false, true);
        let from_owner = ChildActionCapabilities::from_pipeline(
            &def,
            &crate::agents::graph::compiler::PipelineNodeRuntimes::default()
                .with_saved_http_owner(owner),
        );
        assert_eq!(
            from_owner,
            ChildActionCapabilities::CODE.union(ChildActionCapabilities::PLATFORM_BROKER)
        );

        let mut merged = fallback;
        merged.merge(from_owner);
        let rebuilt = SavedChildHttpOwner::new(
            ApplicationId::from_test_number(10),
            ApplicationVersionId::from_test_number(20),
            &[0x11; 32],
            BTreeSet::new(),
        )
        .with_action_kinds(
            merged.has(ChildActionCapabilities::HTTP),
            merged.has(ChildActionCapabilities::DB),
        )
        .with_code_capabilities(
            merged.has(ChildActionCapabilities::CODE),
            merged.has(ChildActionCapabilities::CODE_DEBUG),
            merged.has(ChildActionCapabilities::CODE_WORKSPACE),
            merged.has(ChildActionCapabilities::PLATFORM_BROKER),
        );
        assert_eq!(
            rebuilt.requested_purposes(),
            vec![
                SavedChildPurpose::CodeRecovery,
                SavedChildPurpose::PlatformBroker,
            ]
        );
    }

    fn test_descendant_call_event() -> Event {
        let mut event = Event::with_id("batch-1", "inv-container");
        event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "saved_pipeline".to_owned(),
                args: json!({"task": "go"}),
                id: Some("call-inner".to_owned()),
                thought_signature: None,
            }],
        });
        event.provider_metadata.insert(
            DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
            "inv-root".to_owned(),
        );
        event.provider_metadata.insert(
            DESCENDANT_PARENT_CALL_KEY.to_owned(),
            "call-outer".to_owned(),
        );
        event
    }

    #[test]
    fn insert_pipeline_resume_requires_descendant_thread_and_proved_chain() {
        use crate::agents::application_pipeline::PipelineToolCallLineage;
        use crate::agents::graph::tool_pipeline_threads::{
            stamp_durable_tool_thread_with_descendants, tool_pipeline_thread,
        };

        let lineage = PipelineToolCallLineage::for_test(
            "batch-outer",
            1,
            "call-outer",
            "outer_pipeline",
            &json!({"task": "outer"}),
        );
        let branch = format!("{APPLICATION_BRANCH_ROOT}.application_1");
        let apps = ApplicationToolPresentationCatalog::default();
        let outer_agent = "m1:member/a1";
        let outer_pt1 = tool_pipeline_thread(outer_agent, &lineage).unwrap();
        let expected_descendant = format!("{outer_pt1}/inner_agent");

        let assert_unsupported = |event: Event| {
            let mut builders = HashMap::new();
            let mut submitted = HashSet::new();
            let decision = ResolvedDirectHitlDecision::pipeline_decision_for_test(
                "int-1",
                "inv-container",
                "call-inner",
                &branch,
                "m1:member/a1/pt1:target",
            );
            let err =
                insert_pipeline_resume(&mut builders, &[event], &apps, &mut submitted, decision)
                    .unwrap_err();
            assert_eq!(
                err.code(),
                NativeAgentAssemblyErrorCode::UnsupportedCapability
            );
        };

        let mut missing_thread = test_descendant_call_event();
        stamp_durable_tool_thread_with_descendants(
            &mut missing_thread,
            outer_agent,
            &lineage,
            &["inner_agent".to_owned()],
        )
        .unwrap();
        assert_unsupported(missing_thread);

        let mut unproved = test_descendant_call_event();
        unproved.provider_metadata.insert(
            DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
            expected_descendant.clone(),
        );
        assert_unsupported(unproved);

        let mut mismatched = test_descendant_call_event();
        stamp_durable_tool_thread_with_descendants(
            &mut mismatched,
            outer_agent,
            &lineage,
            &["inner_agent".to_owned()],
        )
        .unwrap();
        mismatched.provider_metadata.insert(
            DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
            format!("{outer_pt1}/other_agent"),
        );
        assert_unsupported(mismatched);

        let mut proved = test_descendant_call_event();
        stamp_durable_tool_thread_with_descendants(
            &mut proved,
            outer_agent,
            &lineage,
            &["inner_agent".to_owned()],
        )
        .unwrap();
        proved.provider_metadata.insert(
            DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
            expected_descendant,
        );
        let mut builders = HashMap::new();
        let mut submitted = HashSet::new();
        let decision = ResolvedDirectHitlDecision::pipeline_decision_for_test(
            "int-1",
            "inv-container",
            "call-inner",
            &branch,
            "m1:member/a1/pt1:target",
        );
        assert_eq!(
            insert_pipeline_resume(&mut builders, &[proved], &apps, &mut submitted, decision)
                .unwrap(),
            "batch-1"
        );
    }

    pub(super) fn fanout_wake_fixture() -> (Vec<Event>, ApplicationToolPresentationCatalog, String)
    {
        let mut root_call = Event::with_id("root-batch-1", "inv-root");
        root_call.branch = APPLICATION_BRANCH_ROOT.to_owned();
        root_call.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "scoped_agent".to_owned(),
                args: json!({"task": "delegate"}),
                id: Some("call-agent".to_owned()),
                thought_signature: None,
            }],
        });

        let agent_branch = format!("{APPLICATION_BRANCH_ROOT}.application_1");
        let mut tool_call = Event::with_id("agent-batch-1", "inv-agent");
        tool_call.branch = agent_branch.clone();
        tool_call.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "helper_pipeline".to_owned(),
                args: json!({"task": "work"}),
                id: Some("call-pt1".to_owned()),
                thought_signature: None,
            }],
        });
        tool_call.provider_metadata.insert(
            DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
            "inv-root".to_owned(),
        );
        tool_call.provider_metadata.insert(
            DESCENDANT_PARENT_CALL_KEY.to_owned(),
            "call-agent".to_owned(),
        );

        let mut child_tools = ApplicationToolPresentationCatalog::default();
        child_tools
            .insert(
                "helper_pipeline".to_owned(),
                "Helper".to_owned(),
                "pipeline".to_owned(),
            )
            .unwrap();
        let mut apps = ApplicationToolPresentationCatalog::default();
        apps.insert_runtime(
            "scoped_agent".to_owned(),
            "Agent".to_owned(),
            "agent".to_owned(),
            "nested-model".to_owned(),
            child_tools,
            super::super::events::ApplicationToolGuardCatalogs::default(),
        )
        .unwrap();
        let pt1_branch = format!("{agent_branch}.application_2");
        (vec![root_call, tool_call], apps, pt1_branch)
    }

    fn fanout_wake_resume_sample(template: &ChildApplicationResume) -> ChildApplicationResume {
        ChildApplicationResume {
            batch_event_id: template.batch_event_id.clone(),
            tool_name: template.tool_name.clone(),
            arguments: template.arguments.clone(),
            ordinal: template.ordinal,
            history: Vec::new(),
            action: ChildApplicationResumeAction::PipelineFanoutWake {
                thread_id: "p1:branch/pt1:abc".to_owned(),
                interrupt_ids: BTreeSet::from(["int-1".to_owned()]),
            },
            held: Vec::new(),
        }
    }

    #[test]
    fn fanout_wake_tool_binding_rejects_mismatched_tool_args_or_non_durable() {
        let (events, apps, pt1_branch) = fanout_wake_fixture();
        let route_one = NestedFanoutToolRoute {
            container_invocation_id: "inv-agent".to_owned(),
            parent_call_id: "call-pt1".to_owned(),
            branch: pt1_branch,
            thread_id: "p1:branch/pt1:abc".to_owned(),
            interrupt_id: "int-1".to_owned(),
        };
        let (mut resumes, _) =
            build_nested_fanout_member_wake(&events, "call-agent", &[route_one], &apps).unwrap();
        let agent_resume = resumes.remove("call-agent").unwrap();
        assert!(!agent_resume.action.approves_sensitive_call());
        let ChildApplicationResumeAction::Nested(mut children) = agent_resume.action else {
            panic!("expected nested agent resume");
        };
        let pt1_resume = children.remove("call-pt1").unwrap();
        assert!(!pt1_resume.action.approves_sensitive_call());
        assert_eq!(
            fanout_wake_resume_sample(&pt1_resume)
                .into_fanout_wake_thread("other_pipeline", &json!({"task": "work"}))
                .unwrap_err()
                .code,
            tool_input_error().code
        );
        assert_eq!(
            fanout_wake_resume_sample(&pt1_resume)
                .into_fanout_wake_thread("helper_pipeline", &json!({"task": "tampered"}))
                .unwrap_err()
                .code,
            tool_input_error().code
        );
        assert_eq!(
            fanout_wake_resume_sample(&pt1_resume)
                .into_pipeline("helper_pipeline", &json!({"task": "work"}))
                .err()
                .unwrap()
                .code,
            tool_input_error().code
        );
        assert_eq!(
            pt1_resume
                .into_fanout_wake_thread("helper_pipeline", &json!({"task": "work"}))
                .unwrap(),
            "p1:branch/pt1:abc"
        );
    }

    #[test]
    fn fanout_wake_validates_lineage_completion_and_duplicates() {
        let (events, apps, pt1_branch) = fanout_wake_fixture();
        let route_one = NestedFanoutToolRoute {
            container_invocation_id: "inv-agent".to_owned(),
            parent_call_id: "call-pt1".to_owned(),
            branch: pt1_branch,
            thread_id: "p1:branch/pt1:abc".to_owned(),
            interrupt_id: "int-1".to_owned(),
        };
        let route_two = NestedFanoutToolRoute {
            interrupt_id: "int-2".to_owned(),
            ..route_one.clone()
        };

        let (mut resumes, submitted) = build_nested_fanout_member_wake(
            &events,
            "call-agent",
            &[route_one.clone(), route_two.clone()],
            &apps,
        )
        .unwrap();
        assert_eq!(
            submitted,
            HashSet::from(["int-1".to_owned(), "int-2".to_owned()])
        );
        let ChildApplicationResumeAction::Nested(mut children) =
            resumes.remove("call-agent").unwrap().action
        else {
            panic!("expected nested agent resume");
        };
        assert!(matches!(
            &children.remove("call-pt1").unwrap().action,
            ChildApplicationResumeAction::PipelineFanoutWake { thread_id, interrupt_ids }
                if thread_id == "p1:branch/pt1:abc"
                    && interrupt_ids == &BTreeSet::from(["int-1".to_owned(), "int-2".to_owned()])
        ));

        // Cross-branch application_call_id mismatch is refused.
        let cross_branch = build_nested_fanout_member_wake(
            &events,
            "other-agent-call",
            std::slice::from_ref(&route_one),
            &apps,
        );
        assert_eq!(
            cross_branch.err().unwrap().code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );

        // Duplicate interrupt_id is refused.
        let dup = build_nested_fanout_member_wake(
            &events,
            "call-agent",
            &[route_one.clone(), route_one.clone()],
            &apps,
        );
        assert_eq!(
            dup.err().unwrap().code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );

        // Conflicting thread_id on the same /pt1: call is refused.
        let mut wrong_thread = route_two;
        wrong_thread.thread_id = "p1:branch/pt1:other".to_owned();
        let conflict = build_nested_fanout_member_wake(
            &events,
            "call-agent",
            &[route_one.clone(), wrong_thread],
            &apps,
        );
        assert_eq!(
            conflict.err().unwrap().code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );

        // Already-completed /pt1: call is refused.
        let mut with_completed = events;
        let mut done = Event::with_id("agent-done-1", "inv-agent");
        done.branch = format!("{APPLICATION_BRANCH_ROOT}.application_1");
        done.llm_response.content = Some(Content {
            role: "tool".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: adk_rust::FunctionResponseData::new(
                    "helper_pipeline",
                    json!({"response": "done"}),
                ),
                id: Some("call-pt1".to_owned()),
                annotations: None,
            }],
        });
        with_completed.push(done);
        let completed_err =
            build_nested_fanout_member_wake(&with_completed, "call-agent", &[route_one], &apps);
        assert_eq!(
            completed_err.err().unwrap().code(),
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        );
    }

    #[test]
    fn application_call_batch_refuses_mixed_fanout_and_legacy_pause() {
        let mut batch = ApplicationCallBatch::default();
        let fanout_card = json!({
            "schema": super::super::graph::FANOUT_PARKED_SCHEMA,
            "interrupt_id": "int-fo-1",
            "interrupt_key": "k".repeat(64),
            "decision_revision_seen": 1
        });
        batch
            .record_interrupt_result(
                "call-1",
                &BTreeSet::from(["int-fo-1".to_owned()]),
                Some(vec![fanout_card]),
            )
            .expect("first fanout park succeeds");
        let err = batch
            .record_interrupt_result("call-2", &BTreeSet::from(["int-leg-1".to_owned()]), None)
            .expect_err("mixed fanout + legacy pause must fail closed");
        assert_eq!(err.code, application_event_channel_error().code);
    }

    pub(super) struct EmptyDecisionSource;
    #[async_trait]
    impl elitea_agent_runtime::graph::fanout::runner::DecisionSource for EmptyDecisionSource {
        async fn fetch(
            &self,
        ) -> Result<
            elitea_agent_runtime::graph::fanout::runner::DecisionBatch,
            elitea_agent_runtime::graph::fanout::runner::DecisionError,
        > {
            Ok(elitea_agent_runtime::graph::fanout::runner::DecisionBatch {
                decisions: Vec::new(),
                decision_revision: 0,
            })
        }
        async fn ack(
            &self,
            _decision: &elitea_agent_runtime::graph::fanout::runner::FetchedDecision,
            _result: &elitea_agent_runtime::graph::fanout::runner::AckResult,
        ) -> Result<(), elitea_agent_runtime::graph::fanout::runner::DecisionError> {
            Ok(())
        }
    }
    pub(super) struct ScriptedAgent {
        pub(super) events: std::sync::Mutex<Option<Vec<adk_rust::Result<Event>>>>,
    }
    #[async_trait]
    impl Agent for ScriptedAgent {
        fn name(&self) -> &'static str {
            "scripted"
        }
        fn description(&self) -> &'static str {
            "scripted"
        }
        fn sub_agents(&self) -> &[Arc<dyn Agent>] {
            &[]
        }
        async fn run(&self, _ctx: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
            let items = self
                .events
                .lock()
                .expect("scripted events")
                .take()
                .unwrap_or_default();
            Ok(Box::pin(adk_rust::futures::stream::iter(items)))
        }
    }
    pub(super) struct DummyInvCtx {
        pub(super) agent: Arc<dyn Agent>,
        pub(super) session: Box<dyn Session>,
        pub(super) user_content: Content,
        pub(super) run_config: RunConfig,
    }
    impl ReadonlyContext for DummyInvCtx {
        fn invocation_id(&self) -> &'static str {
            "inv-root"
        }
        fn agent_name(&self) -> &'static str {
            "root"
        }
        fn user_id(&self) -> &'static str {
            "u"
        }
        fn app_name(&self) -> &'static str {
            "app"
        }
        fn session_id(&self) -> &'static str {
            "s"
        }
        fn branch(&self) -> &'static str {
            ""
        }
        fn state(&self) -> Option<&dyn State> {
            Some(self.session.state())
        }
        fn user_content(&self) -> &Content {
            &self.user_content
        }
    }
    #[async_trait]
    impl CallbackContext for DummyInvCtx {
        fn artifacts(&self) -> Option<Arc<dyn Artifacts>> {
            None
        }
        fn tool_name(&self) -> Option<&str> {
            None
        }
        fn tool_input(&self) -> Option<&Value> {
            None
        }
        fn shared_state(&self) -> Option<Arc<adk_rust::SharedState>> {
            None
        }
    }
    #[async_trait]
    impl InvocationContext for DummyInvCtx {
        fn agent(&self) -> Arc<dyn Agent> {
            Arc::clone(&self.agent)
        }
        fn memory(&self) -> Option<Arc<dyn Memory>> {
            None
        }
        fn session(&self) -> &dyn Session {
            self.session.as_ref()
        }
        fn run_config(&self) -> &RunConfig {
            &self.run_config
        }
        fn end_invocation(&self) {}
        fn ended(&self) -> bool {
            false
        }
        fn is_cancelled(&self) -> bool {
            false
        }
        fn user_scopes(&self) -> Vec<String> {
            Vec::new()
        }
        fn request_metadata(&self) -> HashMap<String, Value> {
            HashMap::new()
        }
        async fn get_secret(&self, _name: &str) -> adk_rust::Result<Option<String>> {
            Ok(None)
        }
        async fn get_secret_for(
            &self,
            _request: &SecretRequest,
        ) -> adk_rust::Result<Option<String>> {
            Ok(None)
        }
    }
    pub(super) struct NoopWakeLlm;
    #[async_trait]
    impl Llm for NoopWakeLlm {
        fn name(&self) -> &'static str {
            "noop"
        }
        async fn generate_content(
            &self,
            _req: LlmRequest,
            _stream: bool,
        ) -> adk_rust::Result<LlmResponseStream> {
            Err(AdkError::tool("noop"))
        }
    }

    pub(super) fn wake_test_receipt(pt1_branch: String) -> RootFanoutParkReceipt {
        RootFanoutParkReceipt {
            schema: ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
            parked_execution_id: "a".repeat(32),
            parked_generation: 1,
            routes: vec![RootFanoutToolRoute {
                application_call_id: "call-agent".to_owned(),
                container_invocation_id: "inv-agent".to_owned(),
                parent_call_id: "call-pt1".to_owned(),
                branch: pt1_branch,
                thread_id: "conv/pt1:abc".to_owned(),
                interrupt_id: "int-1".to_owned(),
            }],
            fanout_parked_v1: json!({
                "schema": super::super::graph::FANOUT_PARKED_SCHEMA,
                "decision_revision_seen": 1,
                "pending": [{"interrupt_key": "k".repeat(64), "interrupt_id": "int-1"}],
            }),
        }
    }

    pub(super) fn append_dead_wake_suffix(
        events: &[Event],
        owner_e2: &super::super::dispatch_journal::DispatchOwner,
    ) -> Vec<Event> {
        let mut with_dead = events.to_vec();
        let mut marker = Event::with_id("m-e2", "inv-e2");
        marker.author = "user".to_owned();
        marker.llm_response.content = Some(nested_resume_user_content(&HashSet::from([
            "int-1".to_owned()
        ])));
        with_dead.push(marker);
        let mut batch_ev = Event::with_id("b-e2", "inv-e2");
        batch_ev.branch = APPLICATION_BRANCH_ROOT.to_owned();
        batch_ev.llm_response.provider_metadata = Some(json!({
            APPLICATION_REPLAY_BATCH_KEY: ApplicationReplayBatch {
                event_id: "root-batch-1".to_owned(),
                interrupt_ids: BTreeSet::from(["int-1".to_owned()]),
                call_ordinals: BTreeMap::from([("call-agent".to_owned(), 1)]),
                held_ordinals: BTreeMap::from([("call-sibling".to_owned(), 2)]),
            },
            APPLICATION_REPLAY_OWNER_KEY: owner_e2,
        }));
        with_dead.push(batch_ev);
        with_dead.push(super::super::dispatch_journal::test_completed_record(
            "inv-root",
            "int-1",
            "call-agent",
            owner_e2.clone(),
            json!({"response": "done"}),
        ));
        let mut finished = Event::with_id("r-e2", "inv-e2");
        finished.branch = APPLICATION_BRANCH_ROOT.to_owned();
        finished.llm_response.content = Some(Content {
            role: "tool".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: adk_rust::FunctionResponseData::new(
                    "scoped_agent",
                    json!({"response": "done"}),
                ),
                id: Some("call-agent".to_owned()),
                annotations: None,
            }],
        });
        with_dead.push(finished);
        with_dead
    }

    #[tokio::test]
    async fn restore_guards_stay_active_across_initial_non_tool_event_and_release() {
        use elitea_agent_runtime::graph::fanout::decision_hub::DecisionHub;
        let session: Box<dyn Session> = Box::new(ApplicationToolSession::new(
            "s".to_owned(),
            "app".to_owned(),
            "u".to_owned(),
            Vec::new(),
            HashMap::new(),
        ));
        let inv_ctx: Arc<dyn InvocationContext> = Arc::new(DummyInvCtx {
            agent: Arc::new(ScriptedAgent {
                events: std::sync::Mutex::new(Some(Vec::new())),
            }),
            session,
            user_content: Content::new("user"),
            run_config: RunConfig::default(),
        });
        let mut apps = ApplicationToolPresentationCatalog::default();
        apps.insert(
            "helper_app".to_owned(),
            "Helper".to_owned(),
            "agent".to_owned(),
        )
        .unwrap();
        let initial_delta = Event::with_id("delta-1", "inv-root");
        let mut call_ev = Event::with_id("call-ev-1", "inv-root");
        call_ev.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "helper_app".to_owned(),
                args: json!({"task": "x"}),
                id: Some("call-1".to_owned()),
                thought_signature: None,
            }],
        });
        let mut resp_ev = Event::with_id("resp-ev-1", "inv-root");
        resp_ev.llm_response.content = Some(Content {
            role: "tool".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: adk_rust::FunctionResponseData::new(
                    "helper_app",
                    json!({"response": "ok"}),
                ),
                id: Some("call-1".to_owned()),
                annotations: None,
            }],
        });
        let hub = Arc::new(DecisionHub::new(Arc::new(EmptyDecisionSource)));
        let guard = hub.reserve_nested_restore("conv/pt1:abc").expect("guard");
        let (_tx, raw_rx) = tokio::sync::mpsc::channel(4);
        let streaming = ApplicationEventStreamingAgent::new(
            Arc::new(ScriptedAgent {
                events: std::sync::Mutex::new(Some(vec![
                    Ok(initial_delta.clone()),
                    Ok(call_ev),
                    Ok(resp_ev),
                ])),
            }),
            ApplicationEventReceiver::from_receiver(raw_rx),
            apps.clone(),
        )
        .with_restore_guards(vec![guard]);
        let mut out = streaming.run(Arc::clone(&inv_ctx)).await.expect("run");
        assert!(hub.has_pending_nested_restores());
        let _ = out.next().await.expect("delta event").expect("ok");
        assert!(hub.has_pending_nested_restores());
        let _ = out.next().await.expect("call event").expect("ok");
        assert!(hub.has_pending_nested_restores());
        let _ = out.next().await.expect("resp event").expect("ok");
        assert!(!hub.has_pending_nested_restores());
        drop(out);

        let err_guard = hub.reserve_nested_restore("conv/pt1:err").expect("guard");
        let (_tx2, raw_rx2) = tokio::sync::mpsc::channel(4);
        let err_streaming = ApplicationEventStreamingAgent::new(
            Arc::new(ScriptedAgent {
                events: std::sync::Mutex::new(Some(vec![
                    Ok(initial_delta),
                    Err(AdkError::tool("boom")),
                ])),
            }),
            ApplicationEventReceiver::from_receiver(raw_rx2),
            apps,
        )
        .with_restore_guards(vec![err_guard]);
        let mut err_out = err_streaming.run(inv_ctx).await.expect("run");
        let _ = err_out.next().await.expect("delta").expect("ok");
        assert!(hub.has_pending_nested_restores());
        assert!(err_out.next().await.expect("err").is_err());
        assert!(!hub.has_pending_nested_restores());
    }

    fn wake_resume_fixture() -> (
        Vec<Event>,
        ApplicationToolPresentationCatalog,
        RootFanoutParkReceipt,
    ) {
        let (mut events, apps, pt1_branch) = fanout_wake_fixture();
        if let Some(content) = events[0].llm_response.content.as_mut() {
            content.parts.push(Part::FunctionCall {
                name: "scoped_agent".to_owned(),
                args: json!({"task": "sibling"}),
                id: Some("call-sibling".to_owned()),
                thought_signature: None,
            });
        }
        let receipt = wake_test_receipt(pt1_branch);
        let mut park_ev = Event::with_id("park-1", "inv-root");
        park_ev.branch = APPLICATION_BRANCH_ROOT.to_owned();
        park_ev.provider_metadata.insert(
            ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
            serde_json::to_string(&receipt).expect("receipt json"),
        );
        events.push(park_ev);
        (events, apps, receipt)
    }

    pub(super) fn wake_journal(
        sessions: &Arc<adk_rust::session::InMemorySessionService>,
        owner: super::super::dispatch_journal::DispatchOwner,
    ) -> super::super::dispatch_journal::DispatchJournal {
        super::super::dispatch_journal::DispatchJournal::new(
            Arc::clone(sessions) as Arc<dyn adk_rust::session::SessionService>,
            adk_rust::AdkIdentity::new(
                adk_rust::AppName::new("app").expect("app"),
                adk_rust::UserId::new("u").expect("user"),
                adk_rust::SessionId::new("s").expect("session"),
            ),
            owner,
            super::super::dispatch_journal::DispatchAbort::default(),
        )
    }

    #[tokio::test]
    async fn prepare_nested_fanout_wake_resume_recovers_dead_suffix_and_refuses_stale_or_superseded()
     {
        let (events, apps, receipt) = wake_resume_fixture();
        let sessions = Arc::new(adk_rust::session::InMemorySessionService::new());
        let owner_e2 = super::super::dispatch_journal::DispatchOwner::new("b".repeat(32), 2);
        let owner_e3 = super::super::dispatch_journal::DispatchOwner::new("c".repeat(32), 3);
        let sensitive = SensitiveToolCatalog::default();
        let make_target = |coordinator, journal| RootApplicationResumeTarget {
            coordinator,
            delegate: Arc::new(NoopWakeLlm),
            journal,
            parent_agent: "root",
            sensitive_tools: &sensitive,
        };
        let j2 = wake_journal(&sessions, owner_e2.clone());
        let coord1 = ApplicationResumeCoordinator::default();
        let clean =
            prepare_nested_fanout_wake_resume(&events, &receipt, &apps, make_target(&coord1, &j2))
                .await
                .expect("clean wake resume");
        assert!(
            clean
                .replay_batch
                .held_ordinals
                .contains_key("call-sibling")
        );

        let with_dead = append_dead_wake_suffix(&events, &owner_e2);
        let coord2 = ApplicationResumeCoordinator::default();
        let recovered = prepare_nested_fanout_wake_resume(
            &with_dead,
            &receipt,
            &apps,
            make_target(&coord2, &j2),
        )
        .await
        .expect("E2 reclaim recovers cleanly");
        assert!(
            !recovered
                .replay_batch
                .call_ordinals
                .contains_key("call-agent")
        );
        assert!(
            recovered
                .replay_batch
                .held_ordinals
                .contains_key("call-sibling")
        );

        let j3 = wake_journal(&sessions, owner_e3);
        let coord3 = ApplicationResumeCoordinator::default();
        let stale_err = prepare_nested_fanout_wake_resume(
            &with_dead,
            &receipt,
            &apps,
            make_target(&coord3, &j3),
        )
        .await
        .err()
        .expect("foreign owner must fail closed");
        assert_stale_decision_error(&stale_err);

        let mut superseded = events;
        let mut later = Event::with_id("later-turn", "inv-later");
        later.branch = APPLICATION_BRANCH_ROOT.to_owned();
        later.llm_response.content = Some(Content::new("model").with_text("new response"));
        superseded.push(later);
        let coord4 = ApplicationResumeCoordinator::default();
        let sup_err = prepare_nested_fanout_wake_resume(
            &superseded,
            &receipt,
            &apps,
            make_target(&coord4, &j2),
        )
        .await
        .err()
        .expect("superseded receipt must fail closed");
        assert_stale_decision_error(&sup_err);
    }

    pub(super) fn assert_stale_decision_error(err: &NativeAgentAssemblyError) {
        assert_eq!(err.code(), NativeAgentAssemblyErrorCode::InvalidInput);
        assert_eq!(
            err.cause()
                .map(elitea_agent_runtime::assembly_error::NativeAgentAssemblyCause::code),
            Some(super::super::direct_hitl::DirectHitlErrorCode::StaleDecision.as_str())
        );
    }

    #[test]
    fn nested_agent_needs_hold_covers_fanout_without_non_app_tools() {
        let mut fanout_only_children = ApplicationToolPresentationCatalog::default();
        fanout_only_children
            .insert_runtime(
                "fanout_pipe".to_owned(),
                "Fanout".to_owned(),
                "pipeline".to_owned(),
                "pipeline".to_owned(),
                ApplicationToolPresentationCatalog::default(),
                super::super::events::ApplicationToolGuardCatalogs::default().with_fanout(true),
            )
            .expect("insert");
        assert!(nested_agent_needs_hold(false, &fanout_only_children));
        let empty = ApplicationToolPresentationCatalog::default();
        assert!(!nested_agent_needs_hold(false, &empty));
        assert!(!nested_agent_needs_hold(true, &empty));
    }

    fn multistep_park_receipt(
        pt1_branch: &str,
        exec_hex: char,
        generation: u64,
        ids: &[&str],
    ) -> RootFanoutParkReceipt {
        let routes = ids
            .iter()
            .map(|id| RootFanoutToolRoute {
                application_call_id: "call-agent".to_owned(),
                container_invocation_id: "inv-agent".to_owned(),
                parent_call_id: "call-pt1".to_owned(),
                branch: pt1_branch.to_owned(),
                thread_id: "conv/pt1:abc".to_owned(),
                interrupt_id: (*id).to_owned(),
            })
            .collect();
        let pending: Vec<Value> = ids
            .iter()
            .enumerate()
            .map(|(i, id)| {
                let key = format!("{}{:063x}", i + 1, 0);
                json!({"interrupt_key": key, "interrupt_id": id})
            })
            .collect();
        RootFanoutParkReceipt {
            schema: ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
            parked_execution_id: std::iter::repeat_n(exec_hex, 32).collect(),
            parked_generation: generation,
            routes,
            fanout_parked_v1: json!({
                "schema": super::super::graph::FANOUT_PARKED_SCHEMA,
                "decision_revision_seen": generation,
                "pending": pending,
            }),
        }
    }

    fn park_event(id: &str, inv: &str, receipt: &RootFanoutParkReceipt) -> Event {
        let mut ev = Event::with_id(id, inv);
        ev.branch = APPLICATION_BRANCH_ROOT.to_owned();
        ev.provider_metadata.insert(
            ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
            serde_json::to_string(receipt).expect("receipt json"),
        );
        ev
    }

    pub(super) fn append_wake_batch(
        events: &mut Vec<Event>,
        id_prefix: &str,
        inv: &str,
        owner: &super::super::dispatch_journal::DispatchOwner,
        interrupt_ids: &[&str],
    ) {
        let id_set: HashSet<String> = interrupt_ids.iter().map(|s| (*s).to_owned()).collect();
        let id_btree: BTreeSet<String> = id_set.iter().cloned().collect();
        let mut marker = Event::with_id(format!("{id_prefix}-m"), inv);
        marker.author = "user".to_owned();
        marker.llm_response.content = Some(nested_resume_user_content(&id_set));
        events.push(marker);
        let mut batch_ev = Event::with_id(format!("{id_prefix}-b"), inv);
        batch_ev.branch = APPLICATION_BRANCH_ROOT.to_owned();
        batch_ev.llm_response.provider_metadata = Some(json!({
            APPLICATION_REPLAY_BATCH_KEY: ApplicationReplayBatch {
                event_id: "root-batch-1".to_owned(),
                interrupt_ids: id_btree,
                call_ordinals: BTreeMap::from([("call-agent".to_owned(), 1)]),
                held_ordinals: BTreeMap::new(),
            },
            APPLICATION_REPLAY_OWNER_KEY: owner,
        }));
        events.push(batch_ev);
    }

    fn superseded_pause_events() -> [Event; 3] {
        let mut confirm_ev = Event::with_id("sup-confirm", "inv-later");
        confirm_ev.branch = APPLICATION_BRANCH_ROOT.to_owned();
        confirm_ev.actions.tool_confirmation = Some(adk_rust::ToolConfirmationRequest {
            tool_name: "sensitive".to_owned(),
            function_call_id: Some("c-1".to_owned()),
            args: json!({}),
        });
        let mut retained_ev = Event::with_id("sup-retained", "inv-later");
        retained_ev.branch = APPLICATION_BRANCH_ROOT.to_owned();
        retained_ev
            .provider_metadata
            .insert(APPLICATION_RETAINED_PAUSE_KEY.to_owned(), "{}".to_owned());
        let mut interrupt_ev = Event::with_id("sup-interrupt", "inv-later");
        interrupt_ev.branch = APPLICATION_BRANCH_ROOT.to_owned();
        interrupt_ev.provider_metadata.insert(
            adk_rust::graph::interrupt::INTERRUPT_METADATA_KEY.to_owned(),
            "{}".to_owned(),
        );
        [confirm_ev, retained_ev, interrupt_ev]
    }

    #[tokio::test]
    async fn prepare_nested_fanout_wake_resume_supports_multistep_partial_wake_and_rejects_superseded_pauses()
     {
        let (mut events, apps, pt1_branch) = fanout_wake_fixture();
        let receipt_1 = multistep_park_receipt(&pt1_branch, 'a', 1, &["int-1", "int-2"]);
        events.push(park_event("park-1", "inv-root", &receipt_1));

        let owner_e2 = super::super::dispatch_journal::DispatchOwner::new("b".repeat(32), 2);
        let owner_e3 = super::super::dispatch_journal::DispatchOwner::new("c".repeat(32), 3);
        let owner_e4 = super::super::dispatch_journal::DispatchOwner::new("d".repeat(32), 4);
        append_wake_batch(&mut events, "e2", "inv-e2", &owner_e2, &["int-1", "int-2"]);
        let receipt_2 = multistep_park_receipt(&pt1_branch, 'b', 2, &["int-2"]);
        events.push(park_event("park-2", "inv-e2", &receipt_2));

        let sessions = Arc::new(adk_rust::session::InMemorySessionService::new());
        let sensitive = SensitiveToolCatalog::default();
        let j3 = wake_journal(&sessions, owner_e3.clone());
        let j4 = wake_journal(&sessions, owner_e4);
        let make_target = |coordinator, journal| RootApplicationResumeTarget {
            coordinator,
            delegate: Arc::new(NoopWakeLlm),
            journal,
            parent_agent: "root",
            sensitive_tools: &sensitive,
        };

        // Clean E3 wake succeeds after E2 partial wake re-parked int-2.
        let c1 = ApplicationResumeCoordinator::default();
        let clean =
            prepare_nested_fanout_wake_resume(&events, &receipt_2, &apps, make_target(&c1, &j3))
                .await
                .expect("E3 clean wake after partial re-park");
        assert_eq!(
            clean.replay_batch.interrupt_ids,
            BTreeSet::from(["int-2".to_owned()])
        );

        // Stale wake targeting receipt_1 must fail closed.
        let c2 = ApplicationResumeCoordinator::default();
        let stale_r1 =
            prepare_nested_fanout_wake_resume(&events, &receipt_1, &apps, make_target(&c2, &j3))
                .await
                .err()
                .expect("receipt_1 is superseded");
        assert_stale_decision_error(&stale_r1);

        // E3 dead-suffix reclaim succeeds for E3 and fails closed for foreign E4.
        let mut with_e3_dead = events.clone();
        append_wake_batch(&mut with_e3_dead, "e3", "inv-e3", &owner_e3, &["int-2"]);
        let c3 = ApplicationResumeCoordinator::default();
        prepare_nested_fanout_wake_resume(&with_e3_dead, &receipt_2, &apps, make_target(&c3, &j3))
            .await
            .expect("E3 reclaim after partial re-park");
        let c4 = ApplicationResumeCoordinator::default();
        let foreign = prepare_nested_fanout_wake_resume(
            &with_e3_dead,
            &receipt_2,
            &apps,
            make_target(&c4, &j4),
        )
        .await
        .err()
        .expect("foreign E4 after E3 suffix must fail closed");
        assert_stale_decision_error(&foreign);

        for sup_ev in superseded_pause_events() {
            let mut sup = events.clone();
            sup.push(sup_ev);
            let c = ApplicationResumeCoordinator::default();
            let err = prepare_nested_fanout_wake_resume(
                &sup,
                &receipt_2,
                &apps,
                RootApplicationResumeTarget {
                    coordinator: &c,
                    delegate: Arc::new(NoopWakeLlm),
                    journal: &j3,
                    parent_agent: "root",
                    sensitive_tools: &sensitive,
                },
            )
            .await
            .err()
            .expect("content-less pause after park-2 must fail closed");
            assert_stale_decision_error(&err);
        }

        // find_root_fanout_park_receipt rejects malformed fanout_parked_v1 and duplicate pending.
        let mut bad_schema = receipt_2.clone();
        bad_schema.fanout_parked_v1["schema"] = json!("wrong.schema");
        assert!(find_root_fanout_park_receipt(&[park_event("p-bad", "i", &bad_schema)]).is_err());

        let mut dup_pending = receipt_2;
        dup_pending.fanout_parked_v1["pending"] = json!([
            {"interrupt_key": "1".repeat(64), "interrupt_id": "int-2"},
            {"interrupt_key": "2".repeat(64), "interrupt_id": "int-2"}
        ]);
        assert!(find_root_fanout_park_receipt(&[park_event("p-dup", "i", &dup_pending)]).is_err());
    }

    struct ErrOnRunAgent;
    #[async_trait]
    impl Agent for ErrOnRunAgent {
        fn name(&self) -> &'static str {
            "err-on-run"
        }
        fn description(&self) -> &'static str {
            "err-on-run"
        }
        fn sub_agents(&self) -> &[Arc<dyn Agent>] {
            &[]
        }
        async fn run(&self, _ctx: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
            Err(AdkError::tool("inner run failed"))
        }
    }

    #[tokio::test]
    async fn restore_guards_release_on_mid_stream_drop_and_inner_run_err() {
        use elitea_agent_runtime::graph::fanout::decision_hub::DecisionHub;
        let session: Box<dyn Session> = Box::new(ApplicationToolSession::new(
            "s".to_owned(),
            "app".to_owned(),
            "u".to_owned(),
            Vec::new(),
            HashMap::new(),
        ));
        let inv_ctx: Arc<dyn InvocationContext> = Arc::new(DummyInvCtx {
            agent: Arc::new(ErrOnRunAgent),
            session,
            user_content: Content::new("user"),
            run_config: RunConfig::default(),
        });
        let apps = ApplicationToolPresentationCatalog::default();
        let hub = Arc::new(DecisionHub::new(Arc::new(EmptyDecisionSource)));

        let drop_guard = hub.reserve_nested_restore("conv/pt1:drop").expect("guard");
        let (_tx1, rx1) = tokio::sync::mpsc::channel(4);
        let drop_streaming = ApplicationEventStreamingAgent::new(
            Arc::new(ScriptedAgent {
                events: std::sync::Mutex::new(Some(vec![Ok(Event::with_id("d-1", "inv-root"))])),
            }),
            ApplicationEventReceiver::from_receiver(rx1),
            apps.clone(),
        )
        .with_restore_guards(vec![drop_guard]);
        let mut out = drop_streaming.run(Arc::clone(&inv_ctx)).await.expect("run");
        let _ = out.next().await.expect("delta").expect("ok");
        assert!(hub.has_pending_nested_restores());
        drop(out);
        assert!(!hub.has_pending_nested_restores());

        let err_guard = hub
            .reserve_nested_restore("conv/pt1:initerr")
            .expect("guard");
        let (_tx2, rx2) = tokio::sync::mpsc::channel(4);
        let err_streaming = ApplicationEventStreamingAgent::new(
            Arc::new(ErrOnRunAgent),
            ApplicationEventReceiver::from_receiver(rx2),
            apps,
        )
        .with_restore_guards(vec![err_guard]);
        assert!(err_streaming.run(inv_ctx).await.is_err());
        assert!(!hub.has_pending_nested_restores());
        drop(err_streaming);
    }
}
