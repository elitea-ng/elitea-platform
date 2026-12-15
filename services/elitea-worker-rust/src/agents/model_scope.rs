//! Reuse the claim-fenced session service for independent child model histories.

use std::collections::HashSet;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

use adk_rust::agent::LlmAgentBuilder;
use adk_rust::futures::StreamExt as _;
use adk_rust::session::{AppendEventRequest, CreateRequest, GetRequest, SessionService};
use adk_rust::{
    AdkError, AdkIdentity, Agent, BeforeModelResult, Content, Event, EventStream,
    InvocationContext, Llm, LlmRequest, ReadonlyContext, Tool, Toolset,
};
use async_trait::async_trait;
use serde::{Deserialize, Serialize};
use tokio::sync::OnceCell;

use super::context_budget::ModelRequestBudget;
use super::context_compaction::DurableContextCompaction;
use super::context_management::ContextCompactionPlan;
use super::model_checkpoint::ModelCheckpointWriter;

#[path = "model_scope_output.rs"]
mod output;

/// Passes `inner`'s tools through unchanged and records which are read-only.
struct ReadOnlyRecordingToolset {
    inner: Arc<dyn Toolset>,
    sink: super::model_checkpoint::ReadOnlyTools,
    guarded: Arc<HashSet<String>>,
}

#[async_trait]
impl Toolset for ReadOnlyRecordingToolset {
    fn name(&self) -> &str {
        self.inner.name()
    }

    async fn tools(
        &self,
        context: Arc<dyn ReadonlyContext>,
    ) -> adk_rust::Result<Vec<Arc<dyn Tool>>> {
        let tools = self.inner.tools(context).await?;
        let mut sink = self.sink.lock().map_err(|_| invalid_scope())?;
        for tool in &tools {
            if tool.is_read_only() && !self.guarded.contains(tool.name()) {
                sink.insert(tool.name().to_owned());
            }
        }
        Ok(tools)
    }
}

const COMPLETION_KEY: &str = "elitea.model.completion.v1";

/// Marks an answer served from the Agent's completion receipt (round 1 #3):
/// its original was already forwarded when it was persisted, so the parent
/// never forwards this copy again (`application_tools.rs` `drain_child`).
/// In-process only: the copy is never appended to a session.
pub(super) const COMPLETION_REPLAY_METADATA_KEY: &str = "elitea.model.completion_replayed.v1";

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct ModelCompletion {
    version: u8,
    execution_id: String,
    generation: u64,
    definition_digest: [u8; 32],
    agent_name: String,
    event_id: String,
    invocation_id: String,
}

fn successful_terminal(event: &Event, agent_name: &str) -> bool {
    event.author == agent_name
        && event.llm_response.turn_complete
        && matches!(
            event.llm_response.finish_reason,
            None | Some(adk_rust::FinishReason::Stop)
        )
        && event.is_final_response()
        && !event.llm_response.partial
        && !event.llm_response.interrupted
        && event.llm_response.error_code.is_none()
        && event.llm_response.error_message.is_none()
        && event.actions.tool_confirmation.is_none()
        && event.long_running_tool_ids.is_empty()
        && event.llm_response.content.as_ref().is_none_or(|content| {
            !content.parts.iter().any(|part| {
                matches!(
                    part,
                    adk_rust::Part::FunctionCall { .. } | adk_rust::Part::FunctionResponse { .. }
                )
            })
        })
}

#[derive(Clone)]
pub(super) enum ModelScopeBackend {
    Local(Arc<dyn SessionService>),
    Postgres(Arc<crate::state::PostgresSessionService>),
}

impl ModelScopeBackend {
    /// The root session service every scope derives from.
    fn root(&self) -> Arc<dyn SessionService> {
        match self {
            Self::Local(service) => service.clone(),
            Self::Postgres(root) => root.clone(),
        }
    }

    async fn open(&self, identity: &AdkIdentity) -> adk_rust::Result<Arc<dyn SessionService>> {
        match self {
            Self::Local(service) => Ok(service.clone()),
            Self::Postgres(root) => root
                .model_scope(identity)
                .await
                .map(|service| Arc::new(service) as Arc<dyn SessionService>)
                .map_err(crate::state::PostgresSessionError::into_adk),
        }
    }
}

/// Shared storage and claim identity, never a shared child history or summary.
#[derive(Clone)]
pub(super) struct ModelScopeSessions {
    sessions: ModelScopeBackend,
    execution_id: String,
    generation: u64,
    definition_digest: [u8; 32],
    node_scope: Option<String>,
    recover_pending_models: bool,
    /// A fan-out child: an interrupted read-only batch is replayed (D2).
    read_only_replay: bool,
    application_tools: Arc<HashSet<String>>,
    /// FU-291: the saved pipelines this Agent calls as tools. Replayable
    /// (`durable_delegation_pending`) only inside a fan-out member that lends
    /// its nested thread admission; elsewhere they run as before.
    pipeline_tools: Arc<HashSet<String>>,
    /// The root session's identity, where nested approved calls journal their dispatch.
    root_identity: Option<AdkIdentity>,
    /// The invocation's stop after a failed dispatch record.
    dispatch_abort: super::dispatch_journal::DispatchAbort,
}

impl ModelScopeSessions {
    pub(super) fn new(
        sessions: ModelScopeBackend,
        execution_id: String,
        generation: u64,
        definition_digest: [u8; 32],
    ) -> Self {
        Self {
            sessions,
            execution_id,
            generation,
            definition_digest,
            node_scope: None,
            recover_pending_models: false,
            read_only_replay: false,
            application_tools: Arc::default(),
            pipeline_tools: Arc::default(),
            root_identity: None,
            dispatch_abort: super::dispatch_journal::DispatchAbort::default(),
        }
    }

    /// Share the invocation's stop after a failed dispatch record.
    pub(super) fn with_dispatch_abort(
        mut self,
        abort: super::dispatch_journal::DispatchAbort,
    ) -> Self {
        self.dispatch_abort = abort;
        self
    }

    /// The invocation's stop after a failed dispatch record.
    pub(super) fn dispatch_abort(&self) -> &super::dispatch_journal::DispatchAbort {
        &self.dispatch_abort
    }

    /// Bind the root session a nested approved call journals its dispatch to.
    pub(super) fn with_root_identity(mut self, identity: Option<AdkIdentity>) -> Self {
        self.root_identity = identity;
        self
    }

    /// The fenced root-session writer for nested dispatch records, when bound.
    pub(super) fn dispatch_journal(&self) -> Option<super::dispatch_journal::DispatchJournal> {
        self.root_identity.clone().map(|identity| {
            super::dispatch_journal::DispatchJournal::new(
                self.sessions.root(),
                identity,
                super::dispatch_journal::DispatchOwner::new(
                    self.execution_id.clone(),
                    self.generation,
                ),
                self.dispatch_abort.clone(),
            )
        })
    }

    /// Enable restoration only after root checkpoint recovery is authorized.
    pub(super) fn with_pending_model_recovery(mut self) -> Self {
        self.recover_pending_models = true;
        self
    }

    /// A fixed Parallel child: its read-only tools in flight are replayed
    /// on recovery instead of ending the child "may have started" (D2).
    pub(super) fn with_read_only_replay(mut self) -> Self {
        self.read_only_replay = true;
        self
    }

    pub(super) fn for_node(&self, identity: &str) -> Self {
        let mut scopes = self.clone();
        scopes.node_scope = Some(identity.to_owned());
        scopes
    }

    pub(super) fn with_application_tools<'a>(&self, names: impl Iterator<Item = &'a str>) -> Self {
        let mut scopes = self.clone();
        scopes.application_tools = Arc::new(names.map(str::to_owned).collect());
        scopes
    }

    pub(super) fn with_pipeline_tools<'a>(&self, names: impl Iterator<Item = &'a str>) -> Self {
        let mut scopes = self.clone();
        scopes.pipeline_tools = Arc::new(names.map(str::to_owned).collect());
        scopes
    }

    fn identity(&self, context: &dyn ReadonlyContext) -> adk_rust::Result<AdkIdentity> {
        self.scoped_identity(
            context.try_identity()?,
            context.session_id(),
            context.agent_name(),
        )
    }

    /// The model-scope session of agent `agent_name` running in child session
    /// `session_id`, under `identity`'s app and user: the one derivation both
    /// a running child and the FU-323a inspect step use.
    fn scoped_identity(
        &self,
        mut identity: AdkIdentity,
        session_id: &str,
        agent_name: &str,
    ) -> adk_rust::Result<AdkIdentity> {
        // Existing child session identity already contains parent, call, and
        // saved version identity. Separate executions even if a provider reuses a call ID.
        let source = serde_json::to_string(&(
            "elitea.model.scope.v1",
            &self.execution_id,
            self.generation,
            session_id,
            agent_name,
        ))
        .map_err(|_| invalid_scope())?;
        let source = if let Some(node_scope) = &self.node_scope {
            serde_json::to_string(&(source, node_scope)).map_err(|_| invalid_scope())?
        } else {
            source
        };
        identity.session_id = format!(
            "elitea-model-{}",
            super::instruction_authority::content_digest(&source)
        )
        .try_into()
        .map_err(|_| invalid_scope())?;
        Ok(identity)
    }

    pub(super) fn checkpoint(
        &self,
        plan: Option<ContextCompactionPlan>,
        budget: Option<Arc<dyn ModelRequestBudget>>,
        model: Arc<dyn Llm>,
        replay_marker: Option<Content>,
        completion: Option<Arc<dyn super::session::DurableModelCompletion>>,
    ) -> Arc<ScopedModelCheckpoint> {
        self.checkpoint_with_steering(plan, budget, model, replay_marker, completion, None)
    }

    pub(super) fn checkpoint_with_steering(
        &self,
        plan: Option<ContextCompactionPlan>,
        budget: Option<Arc<dyn ModelRequestBudget>>,
        model: Arc<dyn Llm>,
        replay_marker: Option<Content>,
        completion: Option<Arc<dyn super::session::DurableModelCompletion>>,
        steering: Option<Arc<dyn crate::state::TurnSteering>>,
    ) -> Arc<ScopedModelCheckpoint> {
        let (context_events, context_receiver) = super::graph::pipeline_node_event_channel();
        Arc::new(ScopedModelCheckpoint {
            read_only_tools: self.read_only_replay.then(Arc::default),
            storage: self.clone(),
            plan,
            budget,
            model,
            writer: OnceCell::new(),
            skip_replay_model: AtomicBool::new(replay_marker.is_some()),
            replay_marker,
            completion,
            steering,
            output_completion: Arc::default(),
            output_partial: Arc::default(),
            context_events,
            context_receiver,
        })
    }
}

/// FU-323a: what a root saved-Agent node's own model scope proves about where
/// that Agent stopped. Read by the inspect step before assembly, without a
/// model, a tool or a Runner (`session_agent_frontier.rs`).
#[derive(Clone, Debug, Eq, PartialEq)]
pub(super) enum AgentScopeState {
    /// No model step was persisted: no session, or a session created right
    /// before its first checkpoint write, with no event. Nothing was sent.
    Absent,
    /// An unfinished model step of this execution, which restore re-issues
    /// once: the digest of its validated checkpoint.
    Restorable([u8; 32]),
    /// The Agent's final answer is persisted with its completion receipt: the
    /// receipt's event id. It is served without a model call.
    Answered(String),
    /// A tool crossed its boundary without a receipt: never repeated.
    MayHaveStarted,
    /// Anything that cannot prove an unfinished step.
    Refused(AgentScopeRefusal),
}

/// Why an Agent's model scope cannot prove where it stopped.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(super) enum AgentScopeRefusal {
    /// The checkpoint or completion receipt does not validate for this
    /// execution, generation and definition.
    Invalid,
    /// The checkpoint names another execution.
    ForeignExecution,
    /// The session holds events but no checkpoint.
    SessionWithoutCheckpoint,
}

impl ModelScopeSessions {
    /// Classify the model scope of agent `agent_name` in child session
    /// `child_session`, under `base`'s app and user (FU-323a, read only).
    ///
    /// The reads go through the claim-fenced session service: the scope's
    /// writer row is activated for this claim (as the run itself does first),
    /// so a stale claim's write after this point fails `writer_not_current`.
    /// `Err` is a storage failure only; its code keeps whether it is transient
    /// (`session.storage_unavailable`).
    pub(super) async fn inspect_agent_scope(
        &self,
        base: AdkIdentity,
        child_session: &str,
        agent_name: &str,
        allow_context_preparation: bool,
    ) -> Result<AgentScopeState, AdkError> {
        let identity = self.scoped_identity(base, child_session, agent_name)?;
        let sessions: Arc<dyn SessionService> = Arc::new(
            super::session::RunnerSessionService::new(self.sessions.open(&identity).await?, None)
                .with_history_scope(self.definition_digest, agent_name),
        );
        let session = match sessions
            .get(GetRequest {
                app_name: identity.app_name.to_string(),
                user_id: identity.user_id.to_string(),
                session_id: identity.session_id.to_string(),
                num_recent_events: None,
                after: None,
            })
            .await
        {
            Ok(session) => session,
            Err(error) if error.code == "session.not_found" => return Ok(AgentScopeState::Absent),
            Err(error) => return Err(error),
        };
        match completed_answer(self, session.as_ref(), agent_name) {
            Ok(Some((event_id, _))) => return Ok(AgentScopeState::Answered(event_id)),
            Ok(None) => {}
            Err(_) => return Ok(AgentScopeState::Refused(AgentScopeRefusal::Invalid)),
        }
        let Some(value) = session.state().get(super::model_checkpoint::CHECKPOINT_KEY) else {
            return Ok(if session.events().is_empty() {
                AgentScopeState::Absent
            } else {
                AgentScopeState::Refused(AgentScopeRefusal::SessionWithoutCheckpoint)
            });
        };
        if value
            .get("execution_id")
            .and_then(serde_json::Value::as_str)
            != Some(self.execution_id.as_str())
        {
            return Ok(AgentScopeState::Refused(
                AgentScopeRefusal::ForeignExecution,
            ));
        }
        // The restore's own predicate (round 1 #2): a context-preparation
        // step is restorable only where the Agent compacts, which the run's
        // admitted context plan decides for the crash and the reclaim alike.
        Ok(
            match ModelCheckpointWriter::new(
                sessions,
                self.execution_id.clone(),
                self.generation,
                self.definition_digest,
            )
            .inspect(session.as_ref(), allow_context_preparation)
            {
                Ok(Some(validated)) => AgentScopeState::Restorable(validated.digest()),
                Err(error)
                    if error.code == crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE =>
                {
                    AgentScopeState::MayHaveStarted
                }
                Ok(None) | Err(_) => AgentScopeState::Refused(AgentScopeRefusal::Invalid),
            },
        )
    }
}

/// One instance per child invocation. Repeated calls do not share mutable state.
pub(super) struct ScopedModelCheckpoint {
    storage: ModelScopeSessions,
    plan: Option<ContextCompactionPlan>,
    budget: Option<Arc<dyn ModelRequestBudget>>,
    model: Arc<dyn Llm>,
    writer: OnceCell<ScopedWriter>,
    skip_replay_model: AtomicBool,
    replay_marker: Option<Content>,
    /// The read-only tools this child was offered (a fan-out child only).
    read_only_tools: Option<super::model_checkpoint::ReadOnlyTools>,
    completion: Option<Arc<dyn super::session::DurableModelCompletion>>,
    steering: Option<Arc<dyn crate::state::TurnSteering>>,
    output_completion: Arc<Mutex<Option<String>>>,
    output_partial: Arc<Mutex<Option<String>>>,
    context_events: super::graph::PipelineNodeEventSender,
    context_receiver: super::graph::PipelineNodeEventReceiver,
}

struct ScopedWriter {
    identity: AdkIdentity,
    sessions: Arc<dyn SessionService>,
    checkpoint: ModelCheckpointWriter,
    completed: Option<Content>,
    invocation_id: String,
    agent_name: String,
}

impl ScopedModelCheckpoint {
    fn completed_content(
        &self,
        session: &dyn adk_rust::session::Session,
        agent_name: &str,
    ) -> adk_rust::Result<Option<Content>> {
        completed_answer(&self.storage, session, agent_name)
            .map(|answer| answer.map(|(_, content)| content))
    }
}

/// The completion receipt's event id and answer, when `session` holds a valid
/// one no later request supersedes; a receipt of another execution, version or
/// agent is refused.
fn completed_answer(
    storage: &ModelScopeSessions,
    session: &dyn adk_rust::session::Session,
    agent_name: &str,
) -> adk_rust::Result<Option<(String, Content)>> {
    let Some(value) = session.state().get(COMPLETION_KEY) else {
        return Ok(None);
    };
    let receipt: ModelCompletion =
        serde_json::from_value(value.clone()).map_err(|_| invalid_scope())?;
    if receipt.version != 1
        || receipt.execution_id != storage.execution_id
        || receipt.generation != storage.generation
        || receipt.definition_digest != storage.definition_digest
        || receipt.agent_name != agent_name
    {
        return Err(invalid_scope());
    }
    let events = session.events().all();
    let index = events
        .iter()
        .rposition(|event| {
            event.id == receipt.event_id
                && event.invocation_id == receipt.invocation_id
                && event.actions.state_delta.get(COMPLETION_KEY) == Some(&value)
        })
        .ok_or_else(invalid_scope)?;
    // A later request supersedes this receipt. It must recover its own boundary.
    if events[index + 1..].iter().any(|event| {
        event
            .actions
            .state_delta
            .contains_key(super::model_checkpoint::CHECKPOINT_KEY)
            || event.llm_response.content.is_some()
    }) {
        return Ok(None);
    }
    let event = &events[index];
    if !successful_terminal(event, agent_name) {
        return Err(invalid_scope());
    }
    let content = event
        .llm_response
        .content
        .as_ref()
        .ok_or_else(invalid_scope)?;
    if content.role != "model" || content.parts.is_empty() {
        return Err(invalid_scope());
    }
    Ok(Some((event.id.clone(), content.clone())))
}

impl ScopedModelCheckpoint {
    async fn completed_event(
        &self,
        context: &dyn ReadonlyContext,
    ) -> adk_rust::Result<Option<Event>> {
        let writer = self.writer(context).await?;
        Ok(writer.completed.as_ref().map(|content| {
            // A receipt is delivery evidence, not a second provider call or state update.
            let mut event = Event::new(context.invocation_id());
            context.agent_name().clone_into(&mut event.author);
            context.branch().clone_into(&mut event.branch);
            event.set_content(content.clone());
            event.llm_response.turn_complete = true;
            event
                .provider_metadata
                .insert(COMPLETION_REPLAY_METADATA_KEY.to_owned(), "1".to_owned());
            event
        }))
    }

    /// Record the read-only tools of `toolsets` as they resolve, except the
    /// `guarded` ones (a confirmation or delegated authorization): an
    /// interrupted batch of only these is replayed. Unchanged without D2 replay.
    pub(super) fn record_read_only(
        &self,
        toolsets: Vec<Arc<dyn Toolset>>,
        guarded: &HashSet<String>,
    ) -> Vec<Arc<dyn Toolset>> {
        let Some(sink) = &self.read_only_tools else {
            return toolsets;
        };
        let guarded = Arc::new(guarded.clone());
        toolsets
            .into_iter()
            .map(|inner| {
                Arc::new(ReadOnlyRecordingToolset {
                    inner,
                    sink: Arc::clone(sink),
                    guarded: Arc::clone(&guarded),
                }) as Arc<dyn Toolset>
            })
            .collect()
    }

    pub(super) fn with_replay_pending(self: Arc<Self>, pending: bool) -> Arc<Self> {
        self.skip_replay_model.store(pending, Ordering::Release);
        self
    }
    async fn writer(&self, context: &dyn ReadonlyContext) -> adk_rust::Result<&ScopedWriter> {
        let identity = self.storage.identity(context)?;
        let writer = self
            .writer
            .get_or_try_init(|| async {
                let sessions: Arc<dyn SessionService> = Arc::new(
                    super::session::RunnerSessionService::new(
                        self.storage.sessions.open(&identity).await?,
                        Some(Arc::new(output::Completion {
                            provider: self.completion.clone(),
                            output: self.output_completion.clone(),
                        })),
                    )
                    .with_history_scope(self.storage.definition_digest, context.agent_name()),
                );
                let (session, existing) = match sessions
                    .get(GetRequest {
                        app_name: identity.app_name.to_string(),
                        user_id: identity.user_id.to_string(),
                        session_id: identity.session_id.to_string(),
                        num_recent_events: None,
                        after: None,
                    })
                    .await
                {
                    Ok(session) => (session, true),
                    Err(error) if error.code == "session.not_found" => {
                        let state = context.state().map_or_else(Default::default, |state| {
                            super::instruction_authority::state_for_child(
                                state,
                                context.session_id(),
                                context.agent_name(),
                            )
                        });
                        if !state.is_empty()
                            && !super::instruction_authority::valid_state_delta(&state)
                        {
                            return Err(invalid_scope());
                        }
                        let session = sessions
                            .create(CreateRequest {
                                app_name: identity.app_name.to_string(),
                                user_id: identity.user_id.to_string(),
                                session_id: Some(identity.session_id.to_string()),
                                state,
                            })
                            .await?;
                        (session, false)
                    }
                    Err(error) => return Err(error),
                };
                let compaction = self.compaction(session.as_ref())?;
                // Loading a summary does not grant permission to replay a child tool.
                // Parent recovery must authorize its own pending call separately.
                let checkpoint = ModelCheckpointWriter::new(
                    sessions.clone(),
                    self.storage.execution_id.clone(),
                    self.storage.generation,
                    self.storage.definition_digest,
                )
                .with_application_tools(self.storage.application_tools.iter().map(String::as_str))
                .with_durable_pipeline_tools({
                    let durable = crate::agents::application_tools::current_member_tool_pipelines()
                        .is_some_and(|member| member.admission.is_some());
                    self.storage
                        .pipeline_tools
                        .iter()
                        .map(String::as_str)
                        .filter(move |_| durable)
                })
                .with_read_only_tools(self.read_only_tools.clone())
                .with_request_budget(self.budget.clone())
                .with_context_events(self.context_events.clone())
                .with_context_compaction(compaction)
                .with_steering(self.steering.clone());
                let recovering =
                    existing && self.storage.recover_pending_models && self.replay_marker.is_none();
                let completed = if recovering {
                    self.completed_content(session.as_ref(), context.agent_name())?
                } else {
                    None
                };
                let checkpoint = if recovering && completed.is_none() {
                    checkpoint.restore(session.as_ref())?
                } else {
                    checkpoint
                };
                Ok(ScopedWriter {
                    identity: identity.clone(),
                    sessions,
                    checkpoint,
                    completed,
                    invocation_id: context.invocation_id().to_owned(),
                    agent_name: context.agent_name().to_owned(),
                })
            })
            .await?;
        if writer.identity != identity {
            return Err(invalid_scope());
        }
        Ok(writer)
    }

    fn compaction(
        &self,
        session: &dyn adk_rust::session::Session,
    ) -> adk_rust::Result<Option<Arc<DurableContextCompaction>>> {
        self.plan
            .as_ref()
            .map(|plan| {
                DurableContextCompaction::new(
                    plan.clone(),
                    self.budget.clone().ok_or_else(invalid_scope)?,
                    self.model.clone(),
                    self.storage.definition_digest,
                    session,
                )
                .map(Arc::new)
            })
            .transpose()
    }

    async fn append(
        &self,
        context: &dyn ReadonlyContext,
        mut event: Event,
    ) -> adk_rust::Result<()> {
        // Match ADK Runner persistence: streamed deltas share the terminal ID.
        // The existing completion adapter enriches only the stored terminal copy.
        if event.llm_response.partial {
            return Ok(());
        }
        let writer = self.writer(context).await?;
        if successful_terminal(&event, context.agent_name()) {
            let receipt = ModelCompletion {
                version: 1,
                execution_id: self.storage.execution_id.clone(),
                generation: self.storage.generation,
                definition_digest: self.storage.definition_digest,
                agent_name: context.agent_name().to_owned(),
                event_id: event.id.clone(),
                invocation_id: event.invocation_id.clone(),
            };
            event.actions.state_delta.insert(
                COMPLETION_KEY.to_owned(),
                serde_json::to_value(receipt).map_err(|_| invalid_scope())?,
            );
        }
        event.llm_request = None;
        event
            .provider_metadata
            .remove("gcp.vertex.agent.llm_request");
        event
            .provider_metadata
            .remove("gcp.vertex.agent.llm_response");
        writer
            .sessions
            .append_event_for_identity(AppendEventRequest {
                identity: writer.identity.clone(),
                event,
            })
            .await
    }

    pub(super) fn wrap(self: Arc<Self>, inner: Arc<dyn Agent>) -> Arc<dyn Agent> {
        Arc::new(ModelScopeAgent {
            inner: Arc::new(super::graph::PipelineNodeEventStreamingAgent::new(
                inner,
                self.context_receiver.clone(),
            )),
            checkpoint: self,
        })
    }

    pub(super) fn delegation_model(self: Arc<Self>, inner: Arc<dyn Llm>) -> Arc<dyn Llm> {
        Arc::new(ScopedDelegationModel {
            checkpoint: self,
            inner,
        })
    }

    async fn before_model(
        &self,
        context: &dyn ReadonlyContext,
        request: LlmRequest,
    ) -> adk_rust::Result<BeforeModelResult> {
        let writer = self.writer(context).await?;
        // A resumed guard emits a deterministic pending call first.
        // Only subsequent requests reach the provider and need compaction.
        if self.skip_replay_model.swap(false, Ordering::AcqRel) {
            // This is an authorized synthetic call, not a provider request.
            // Fence its tools in the current invocation without granting model replay.
            writer
                .checkpoint
                .before_tool(writer.identity.clone(), context.invocation_id())
                .await?;
            return Ok(BeforeModelResult::Continue(request));
        }
        let request = if let Some(marker) = &self.replay_marker {
            super::replay_history::model_continuation(request, marker)?
        } else {
            request
        };
        writer
            .checkpoint
            .before_model(
                writer.identity.clone(),
                context.invocation_id(),
                context.agent_name(),
                request,
            )
            .await
    }

    pub(super) fn bind(self: Arc<Self>, builder: LlmAgentBuilder) -> LlmAgentBuilder {
        let model = self.clone();
        builder
            .retain_prepared_history(true)
            .before_model_callback(Box::new(move |context, request| {
                let scope = model.clone();
                Box::pin(async move { scope.before_model(context.as_ref(), request).await })
            }))
            .before_tool_callback(Box::new(move |context| {
                let scope = self.clone();
                Box::pin(async move {
                    let writer = scope.writer(context.as_ref()).await?;
                    writer
                        .checkpoint
                        .before_application_or_tool_at(context.as_ref(), writer.identity.clone())
                        .await?;
                    Ok(None)
                })
            }))
    }
}

struct ScopedDelegationModel {
    checkpoint: Arc<ScopedModelCheckpoint>,
    inner: Arc<dyn Llm>,
}

#[async_trait]
impl Llm for ScopedDelegationModel {
    fn name(&self) -> &str {
        self.inner.name()
    }
    fn schema_adapter(&self) -> &dyn adk_rust::schema_adapter::SchemaAdapter {
        self.inner.schema_adapter()
    }
    fn uses_interactions_api(&self) -> bool {
        self.inner.uses_interactions_api()
    }
    async fn generate_content(
        &self,
        request: LlmRequest,
        stream: bool,
    ) -> adk_rust::Result<adk_rust::LlmResponseStream> {
        output::generate(self.checkpoint.clone(), self.inner.clone(), request, stream)
    }
}

struct ModelScopeAgent {
    inner: Arc<dyn Agent>,
    checkpoint: Arc<ScopedModelCheckpoint>,
}

#[async_trait]
impl Agent for ModelScopeAgent {
    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        self.inner.sub_agents()
    }
    fn name(&self) -> &str {
        self.inner.name()
    }
    fn description(&self) -> &str {
        self.inner.description()
    }
    async fn run(&self, ctx: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        if let Some(event) = self.checkpoint.completed_event(ctx.as_ref()).await? {
            return Ok(Box::pin(adk_rust::futures::stream::once(async {
                Ok(event)
            })));
        }
        let mut stream = self.inner.run(ctx.clone()).await?;
        let checkpoint = self.checkpoint.clone();
        Ok(Box::pin(async_stream::try_stream! {
            let mut partial_event_id = None;
            while let Some(event) = stream.next().await {
                let event = match event {
                    Ok(event) => event,
                    Err(error) => {
                        if error.code == "model.output_continuation_failed" {
                            let partial = take_partial_output(&checkpoint.output_partial)?;
                            if let Some(text) = partial.filter(|text| !text.is_empty()) {
                                // ADK's non-streaming child mode withholds deltas.
                                // Forward accepted text to presentation only before
                                // propagating the original error. Never append a
                                // successful event/receipt to the child session.
                                let mut event = Event::new(ctx.invocation_id());
                                if let Some(id) = partial_event_id.take() { event.id = id; }
                                event.author = ctx.agent_name().to_owned();
                                event.branch = ctx.branch().to_owned();
                                event.set_content(Content::new("model").with_text(text));
                                event.llm_response.partial = true;
                                yield event;
                            }
                        }
                        Err(error)?;
                        unreachable!();
                    }
                };
                if event.llm_response.partial { partial_event_id = Some(event.id.clone()); }
                else if event.llm_response.turn_complete { partial_event_id = None; }
                checkpoint.append(ctx.as_ref(), event.clone()).await?;
                yield event;
            }
        }))
    }
}

fn take_partial_output(output: &Mutex<Option<String>>) -> adk_rust::Result<Option<String>> {
    Ok(output.lock().map_err(|_| invalid_scope())?.take())
}

fn invalid_scope() -> AdkError {
    AdkError::session("The child model checkpoint identity is invalid.")
}

#[cfg(test)]
#[path = "model_scope_tests.rs"]
mod tests;
