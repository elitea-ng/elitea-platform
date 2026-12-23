//! Invocation-local event bridge for native pipeline LLM nodes.
//!
//! `GraphAgent` owns checkpointed state and emits the selected terminal result,
//! while an `LlmAgent` node owns the model/tool loop. ADK intentionally does not
//! retain those inner events in the graph checkpoint. This bounded side channel
//! forwards them to the outer Runner stream without putting browser progress or
//! provider request payloads in graph state.

use std::sync::Arc;

use adk_rust::{
    AdkError, Agent, Content, ErrorCategory, ErrorComponent, Event, EventStream,
    FunctionResponseData, InvocationContext, Part,
};
use async_trait::async_trait;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use tokio::sync::{Mutex, mpsc};

use super::yaml::valid_graph_id;
use crate::agents::events::{
    DESCENDANT_CHECKPOINT_THREAD_KEY, DESCENDANT_CONTAINER_INVOCATION_KEY,
    DESCENDANT_PARENT_CALL_KEY,
};

const PIPELINE_NODE_EVENT_CHANNEL_CAPACITY: usize = 64;
const ADK_LLM_REQUEST_METADATA_KEY: &str = "gcp.vertex.agent.llm_request";
const ADK_LLM_RESPONSE_METADATA_KEY: &str = "gcp.vertex.agent.llm_response";

/// Stable private marker consumed by the Elitea browser event projector.
pub(crate) const PIPELINE_NODE_METADATA_KEY: &str = "elitea.pipeline.node_name";
/// Private graph channel used only because ADK `SubgraphNode` does not carry
/// the parent's invocation metadata into the child graph.
pub(crate) const PIPELINE_NODE_EVENT_SCOPE_STATE_KEY: &str =
    "__elitea_pipeline_node_event_scope_v1";
pub(crate) const PIPELINE_NODE_EVENT_SCOPE_WRAPPER_KEY: &str = "elitea_event_scope";
const MAX_EVENT_SCOPE_IDENTITY_BYTES: usize = 1024;

#[path = "node_events_parallel.rs"]
mod parallel_scope;
use parallel_scope::ParallelEventScope;

enum PipelineNodeEventSignal {
    RoutedEvent(Box<Event>),
    Event(PipelineNodeEventData),
    ExecutionFailed {
        code: &'static str,
    },
    ModelFailed {
        code: &'static str,
        continuation: Option<super::super::model_checkpoint::output::ContinuationFailure>,
    },
}

struct PipelineNodeEventData {
    node_name: Option<String>,
    scope: Option<PipelineNodeEventScope>,
    member_scope: Option<Arc<PipelineMemberScope>>,
    event: Box<Event>,
}

enum PipelineMemberScope {
    Parallel(ParallelEventScope),
    DirectInline(String),
}

/// The already-public Application invocation identity to apply to child
/// pipeline node events. This is an internal transport value; browser output
/// remains the existing `parent_agent_*` contract produced by the projector.
#[derive(Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct PipelineNodeEventScope {
    parent_call_id: String,
    agent_name: String,
    checkpoint_thread_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    parent: Option<Box<PipelineNodeEventScope>>,
}

impl PipelineNodeEventScope {
    pub(crate) fn new(
        parent_call_id: &str,
        agent_name: &str,
        checkpoint_thread_id: &str,
    ) -> adk_rust::Result<Self> {
        let scope = Self {
            parent_call_id: parent_call_id.to_owned(),
            agent_name: agent_name.to_owned(),
            checkpoint_thread_id: checkpoint_thread_id.to_owned(),
            parent: None,
        };
        scope.validate()?;
        Ok(scope)
    }

    pub(crate) fn from_state(value: Option<&Value>) -> adk_rust::Result<Option<Self>> {
        value
            .filter(|value| !value.is_null())
            .map(|value| {
                serde_json::from_value::<Self>(value.clone())
                    .map_err(|_| pipeline_node_event_channel_error())
                    .and_then(|scope| {
                        scope.validate()?;
                        Ok(scope)
                    })
            })
            .transpose()
    }

    pub(crate) fn to_state_value(&self) -> adk_rust::Result<Value> {
        self.validate()?;
        serde_json::to_value(self).map_err(|_| pipeline_node_event_channel_error())
    }

    pub(crate) fn with_parent(mut self, parent: Option<Self>) -> adk_rust::Result<Self> {
        self.parent = parent.map(Box::new);
        self.validate()?;
        Ok(self)
    }

    pub(crate) fn validate(&self) -> adk_rust::Result<()> {
        let mut cursor = self;
        let mut depth = 0;
        let mut seen = std::collections::BTreeSet::new();
        loop {
            depth += 1;
            if depth > crate::agents::pipeline::composition::MAX_PIPELINE_COMPOSITION_DEPTH
                || !valid_event_identity(&cursor.parent_call_id)
                || !valid_event_identity(&cursor.agent_name)
                || !valid_event_identity(&cursor.checkpoint_thread_id)
                || !seen.insert(cursor.checkpoint_thread_id.as_str())
            {
                return Err(pipeline_node_event_channel_error());
            }
            let Some(parent) = cursor.parent.as_deref() else {
                break;
            };
            let child_node = cursor
                .checkpoint_thread_id
                .strip_prefix(&format!("{}/", parent.checkpoint_thread_id))
                .filter(|node| valid_graph_id(node))
                .ok_or_else(pipeline_node_event_channel_error)?;
            if child_node.is_empty() {
                return Err(pipeline_node_event_channel_error());
            }
            cursor = parent;
        }
        Ok(())
    }

    pub(crate) fn parent(&self) -> Option<&Self> {
        self.parent.as_deref()
    }

    #[must_use]
    pub(crate) fn parent_call_id(&self) -> &str {
        &self.parent_call_id
    }

    #[must_use]
    pub(crate) fn agent_name(&self) -> &str {
        &self.agent_name
    }

    #[must_use]
    pub(crate) fn checkpoint_thread_id(&self) -> &str {
        &self.checkpoint_thread_id
    }
}

#[derive(Clone)]
pub(crate) struct PipelineNodeEventSender {
    inner: mpsc::Sender<PipelineNodeEventSignal>,
    member_scope: Option<Arc<PipelineMemberScope>>,
    /// A fixed Parallel member's sender: its failures are its branch outcome.
    fanout_member: bool,
}

#[derive(Clone)]
pub(crate) struct PipelineNodeEventReceiver {
    inner: Arc<Mutex<Option<mpsc::Receiver<PipelineNodeEventSignal>>>>,
}

#[must_use]
pub(crate) fn pipeline_node_event_channel() -> (PipelineNodeEventSender, PipelineNodeEventReceiver)
{
    let (sender, receiver) = mpsc::channel(PIPELINE_NODE_EVENT_CHANNEL_CAPACITY);
    (
        PipelineNodeEventSender {
            inner: sender,
            member_scope: None,
            fanout_member: false,
        },
        PipelineNodeEventReceiver {
            inner: Arc::new(Mutex::new(Some(receiver))),
        },
    )
}

impl PipelineNodeEventSender {
    /// Free slots left in the bounded channel (tests prove it filled).
    #[cfg(test)]
    pub(crate) fn capacity(&self) -> usize {
        self.inner.capacity()
    }

    pub(crate) async fn send_routed_application_event(&self, event: Event) -> adk_rust::Result<()> {
        self.inner
            .send(PipelineNodeEventSignal::RoutedEvent(Box::new(event)))
            .await
            .map_err(|_| pipeline_node_event_channel_error())
    }

    /// End the run with a registered failure. Inside a fixed Parallel
    /// member nothing is sent: the member's failure is its branch outcome,
    /// which the Parallel node lands per On Error, never a root terminal.
    pub(crate) async fn send_execution_failure(&self, code: &'static str) -> adk_rust::Result<()> {
        if self.fanout_member {
            return Ok(());
        }
        self.inner
            .send(PipelineNodeEventSignal::ExecutionFailed { code })
            .await
            .map_err(|_| pipeline_node_event_channel_error())
    }

    /// [`Self::send_execution_failure`] for a failure the pipeline's author
    /// corrects: `detail` (names and sizes, never a state value) follows the
    /// registered sentence of `code` in the run's terminal.
    pub(crate) async fn send_authoring_failure(
        &self,
        code: &'static str,
        execution_id: Option<&str>,
        detail: &str,
    ) -> adk_rust::Result<()> {
        if let (false, Some(execution_id)) = (self.fanout_member, execution_id) {
            crate::protocol::pipeline_detail::note(execution_id, detail);
        }
        self.send_execution_failure(code).await
    }

    /// End the run with a registered approved-call stop: the call may already
    /// have started (`RECOVERY_REFUSED_UPSTREAM_CODE`, not repeated), or its
    /// dispatch record could not be written (`DISPATCH_UNRECORDED_CODE`, it never
    /// ran). `None` for any other code, or when the failure channel is closed
    /// (the caller keeps its ordinary node failure).
    pub(crate) async fn approved_call_stop(
        &self,
        code: &str,
        node: &str,
    ) -> Option<adk_rust::graph::GraphError> {
        let (code, detail) = if code == crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE {
            (
                crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE,
                crate::protocol::output::RECOVERY_REFUSED_DETAIL,
            )
        } else if code == crate::agents::dispatch_journal::DISPATCH_UNRECORDED_CODE {
            (
                crate::agents::dispatch_journal::DISPATCH_UNRECORDED_CODE,
                crate::agents::dispatch_journal::DISPATCH_UNRECORDED_DETAIL,
            )
        } else {
            return None;
        };
        if self.fanout_member {
            // A member's stop is its branch failure; a call that may have
            // started keeps its code, so the branch fails typed as such.
            let message = if code == crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE {
                format!(
                    "{}: {detail}",
                    crate::agents::pipeline::scoped_runtime::CALL_MAY_HAVE_STARTED_CODE
                )
            } else {
                detail.to_owned()
            };
            return Some(adk_rust::graph::GraphError::NodeExecutionFailed {
                node: node.to_owned(),
                message,
            });
        }
        self.send_execution_failure(code).await.ok()?;
        Some(adk_rust::graph::GraphError::NodeExecutionFailed {
            node: node.to_owned(),
            message: detail.to_owned(),
        })
    }

    /// Preserve safe codes and typed continuation causes, never provider messages.
    pub(crate) async fn send_model_failure(&self, error: &AdkError) -> adk_rust::Result<()> {
        // As `send_execution_failure`: a member's model failure is its branch's.
        if self.fanout_member {
            return Ok(());
        }
        self.inner
            .send(PipelineNodeEventSignal::ModelFailed {
                code: error.code,
                continuation: super::super::model_checkpoint::output::failure_reason(error),
            })
            .await
            .map_err(|_| pipeline_node_event_channel_error())
    }

    fn parallel_scope(&self) -> Option<&ParallelEventScope> {
        match self.member_scope.as_deref() {
            Some(PipelineMemberScope::Parallel(scope)) => Some(scope),
            Some(PipelineMemberScope::DirectInline(_)) | None => None,
        }
    }

    fn parallel_member_scope(&self) -> Option<Arc<PipelineMemberScope>> {
        matches!(
            self.member_scope.as_deref(),
            Some(PipelineMemberScope::Parallel(_))
        )
        .then(|| self.member_scope.clone())
        .flatten()
    }

    /// Reuse the invocation-owned bridge for before-model progress. The outer
    /// wrapper supplies the agent identity; graph forwarding adds node scope.
    pub(crate) async fn send_context_status(&self, event: Event) -> adk_rust::Result<()> {
        if crate::agents::context_status::ModelContextStatus::from_event(&event)?.is_none() {
            return Err(pipeline_node_event_channel_error());
        }
        self.inner
            .send(PipelineNodeEventSignal::Event(PipelineNodeEventData {
                node_name: None,
                scope: None,
                member_scope: self.parallel_member_scope(),
                event: Box::new(event),
            }))
            .await
            .map_err(|_| pipeline_node_event_channel_error())
    }

    /// Forward one ordinary model/tool event. Confirmations stay owned by the
    /// graph interrupt, and incremental tool-progress events remain closed
    /// until the public projection has a bounded schema for them.
    pub(crate) async fn send(
        &self,
        node_name: &str,
        scope: Option<&PipelineNodeEventScope>,
        mut event: Event,
    ) -> adk_rust::Result<()> {
        if !valid_graph_id(node_name)
            || event.actions.tool_confirmation.is_some()
            || event.tool_progress_stream().is_some()
            || event
                .provider_metadata
                .contains_key(PIPELINE_NODE_METADATA_KEY)
        {
            return Err(pipeline_node_event_channel_error());
        }
        event.llm_request = None;
        event.provider_metadata.remove(ADK_LLM_REQUEST_METADATA_KEY);
        event
            .provider_metadata
            .remove(ADK_LLM_RESPONSE_METADATA_KEY);
        self.inner
            .send(PipelineNodeEventSignal::Event(PipelineNodeEventData {
                node_name: Some(node_name.to_owned()),
                scope: scope.cloned(),
                member_scope: self.member_scope.clone(),
                event: Box::new(event),
            }))
            .await
            .map_err(|_| pipeline_node_event_channel_error())
    }

    pub(crate) async fn send_original_application_event(
        &self,
        mut event: Event,
        scope: Option<&PipelineNodeEventScope>,
        root_container: &str,
    ) -> adk_rust::Result<()> {
        if self.parallel_scope().is_some() {
            self.project_parallel_application_event(&mut event, scope, root_container, None)?;
            return self.send_routed_application_event(event).await;
        }
        if let Some(scope) = scope {
            event.provider_metadata.insert(
                DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
                scope.parent().map_or_else(
                    || root_container.to_owned(),
                    |parent| format!("pipeline-child:{}", parent.parent_call_id()),
                ),
            );
            event.provider_metadata.insert(
                DESCENDANT_PARENT_CALL_KEY.to_owned(),
                scope.parent_call_id().to_owned(),
            );
            event.provider_metadata.insert(
                DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
                scope.checkpoint_thread_id().to_owned(),
            );
        }
        if scope.is_none() {
            let original_root = event.invocation_id.clone();
            crate::agents::pipeline::scoped_applications::stamp_root_scope_projection(
                &mut event,
                &original_root,
                root_container,
            )
            .map_err(|_| pipeline_node_event_channel_error())?;
        }
        self.send_routed_application_event(event).await
    }
    pub(crate) async fn send_application_start_scoped(
        &self,
        tool_name: &str,
        call_id: &str,
        arguments: &Value,
        scope: Option<&PipelineNodeEventScope>,
    ) -> adk_rust::Result<()> {
        if !arguments.is_object()
            || serde_json::to_vec(arguments)
                .map_err(|_| pipeline_node_event_channel_error())?
                .len()
                > 240 * 1024
        {
            return Err(pipeline_node_event_channel_error());
        }
        let mut event = Event::new("pipeline_application_started");
        event.llm_response.content = Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: tool_name.to_owned(),
                args: arguments.clone(),
                id: Some(call_id.to_owned()),
                thought_signature: None,
            }],
        });
        self.send_application_event_scoped(tool_name, call_id, event, scope)
            .await
    }

    /// Close a saved child's card with the child's own result: the text it
    /// returned to the parent, already bounded by the child's result node.
    pub(crate) async fn send_application_end_scoped(
        &self,
        tool_name: &str,
        call_id: &str,
        response: &str,
        scope: Option<&PipelineNodeEventScope>,
    ) -> adk_rust::Result<()> {
        let mut event = Event::new("pipeline_application_completed");
        event.llm_response.content = Some(Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: FunctionResponseData::new(
                    tool_name,
                    json!({"response": response}),
                ),
                id: Some(call_id.to_owned()),
                annotations: None,
            }],
        });
        self.send_application_event_scoped(tool_name, call_id, event, scope)
            .await
    }

    /// Close a fixed Parallel member's call with a failure result, in the
    /// shape a saved Agent member reports one, naming no provider message:
    /// the member's failure is data its join records.
    pub(crate) async fn send_application_failed_scoped(
        &self,
        tool_name: &str,
        call_id: &str,
        scope: Option<&PipelineNodeEventScope>,
    ) -> adk_rust::Result<()> {
        const MESSAGE: &str = "The task failed.";
        let mut event = Event::new("pipeline_application_failed");
        event.llm_response.content = Some(Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: FunctionResponseData::new(
                    tool_name,
                    json!({
                        "error": MESSAGE,
                        "failure": {"code": "graph.node_execution_failed", "message": MESSAGE,
                            "recoverable": true, "retryable": false,
                            "recovery_action": "verify_before_retry"},
                    }),
                ),
                id: Some(call_id.to_owned()),
                annotations: None,
            }],
        });
        self.send_application_event_scoped(tool_name, call_id, event, scope)
            .await
    }

    #[must_use]
    pub(crate) const fn is_fanout_member(&self) -> bool {
        self.fanout_member
    }

    /// Clone this sender for a direct fan-out member (such as a Parallel/Map
    /// Code branch): trace events continue flowing onto the shared channel,
    /// while `send_execution_failure` / `send_model_failure` are suppressed
    /// because the member's failure is its branch outcome handled by the
    /// fan-out node (`on_error` / `graph.fanout.member_failed`), never a root
    /// terminal.
    #[cfg(test)]
    #[must_use]
    pub(crate) fn for_direct_fanout_member(&self) -> Self {
        Self {
            inner: self.inner.clone(),
            member_scope: self.member_scope.clone(),
            fanout_member: true,
        }
    }

    /// Scope a direct Parallel / Map Code branch under its `fo1_` member tier
    /// while suppressing root execution failures (member failures belong to the
    /// fan-out node outcome).
    #[must_use]
    pub(crate) fn for_direct_fanout_member_branch(
        &self,
        execution: &crate::agents::graph::ParallelBranchExecution,
    ) -> Self {
        self.for_direct_fanout_member_scope(
            execution.parent_event_scope_value(),
            execution.branch_thread_id(),
            execution.branch_ordinal(),
            execution.owned_node(),
        )
    }

    #[must_use]
    fn for_direct_fanout_member_scope(
        &self,
        parent_event_scope: Option<&Value>,
        branch_thread_id: &str,
        branch_ordinal: usize,
        owned_node: &str,
    ) -> Self {
        let member_scope = self.member_scope.clone().or_else(|| {
            // Graph state initializes `PIPELINE_NODE_EVENT_SCOPE_STATE_KEY` to `Value::Null`
            // at the root; treat `Some(Value::Null)` identically to `None` via `from_state`.
            (matches!(
                PipelineNodeEventScope::from_state(parent_event_scope),
                Ok(None)
            ) && branch_ordinal < crate::agents::graph::fanout_budget::MAX_FANOUT_CHILDREN
                && valid_graph_id(owned_node))
            .then(|| {
                let tier = serde_json::json!({
                    "call": crate::agents::graph::fanout_frames::member_call_id(branch_thread_id),
                    "ordinal": branch_ordinal + 1,
                    "name": owned_node,
                })
                .to_string();
                Arc::new(PipelineMemberScope::DirectInline(tier))
            })
        });
        Self {
            inner: self.inner.clone(),
            member_scope,
            fanout_member: true,
        }
    }

    pub(super) async fn send_application_event_scoped(
        &self,
        tool_name: &str,
        call_id: &str,
        event: Event,
        scope: Option<&PipelineNodeEventScope>,
    ) -> adk_rust::Result<()> {
        if !valid_event_identity(tool_name) || !valid_event_identity(call_id) {
            return Err(pipeline_node_event_channel_error());
        }
        if let Some(scope) = scope {
            scope.validate()?;
        }
        self.inner
            .send(PipelineNodeEventSignal::Event(PipelineNodeEventData {
                node_name: None,
                scope: scope.cloned(),
                member_scope: self.parallel_member_scope(),
                event: Box::new(event),
            }))
            .await
            .map_err(|_| pipeline_node_event_channel_error())
    }
}

pub(crate) struct PipelineNodeEventStreamingAgent {
    inner: Arc<dyn Agent>,
    events: PipelineNodeEventReceiver,
}

impl PipelineNodeEventStreamingAgent {
    #[must_use]
    pub(crate) fn new(inner: Arc<dyn Agent>, events: PipelineNodeEventReceiver) -> Self {
        Self { inner, events }
    }
}

#[async_trait]
impl Agent for PipelineNodeEventStreamingAgent {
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
        let mut node_events = self
            .events
            .inner
            .lock()
            .await
            .take()
            .ok_or_else(pipeline_node_event_channel_error)?;
        let root_invocation_id = ctx.invocation_id().to_owned();
        let root_author = ctx.agent_name().to_owned();
        let root_branch = ctx.branch().to_owned();
        // Driven on its own task: yielding a node event must never leave the
        // graph parked mid-append holding the root session writer.
        let mut root_events =
            crate::agents::driven::DrivenEventStream::new(self.inner.run(ctx).await?);
        let stream = async_stream::stream! {
            let mut node_events_open = true;
            loop {
                tokio::select! {
                    biased;
                    signal = node_events.recv(), if node_events_open => {
                        match signal {
                            Some(signal) => {
                                match pipeline_node_signal_event(
                                    signal,
                                    &root_invocation_id,
                                    &root_author,
                                    &root_branch,
                                ) {
                                    Ok(event) => yield Ok(event),
                                    Err(error) => {
                                        yield Err(error);
                                        return;
                                    }
                                }
                            }
                            None => node_events_open = false,
                        }
                    }
                    event = root_events.next() => {
                        if let Some(event) = event {
                            while let Ok(signal) = node_events.try_recv() {
                                match pipeline_node_signal_event(
                                    signal,
                                    &root_invocation_id,
                                    &root_author,
                                    &root_branch,
                                ) {
                                    Ok(event) => yield Ok(event),
                                    Err(error) => {
                                        yield Err(error);
                                        return;
                                    }
                                }
                            }
                            yield event;
                        } else {
                            while let Ok(signal) = node_events.try_recv() {
                                match pipeline_node_signal_event(
                                    signal,
                                    &root_invocation_id,
                                    &root_author,
                                    &root_branch,
                                ) {
                                    Ok(event) => yield Ok(event),
                                    Err(error) => {
                                        yield Err(error);
                                        return;
                                    }
                                }
                            }
                            return;
                        }
                    }
                }
            }
        };
        Ok(Box::pin(stream))
    }
}

/// One borrowed drain of the node-event channel.
///
/// #973: an ordinary agent that calls a saved pipeline as a TOOL owns the
/// child run's event stream itself — it forwards every child event onto the
/// parent's descendant channel rather than onto a Runner stream — so it cannot
/// use [`PipelineNodeEventStreamingAgent`], which consumes the receiver. The
/// guard is held for the length of one call, which is also what keeps two
/// calls of the same tool from interleaving node events onto one channel.
pub(crate) struct PipelineNodeEventDrain<'receiver> {
    guard: tokio::sync::MutexGuard<'receiver, Option<mpsc::Receiver<PipelineNodeEventSignal>>>,
    invocation_id: String,
    author: String,
    /// The child's own nested-application tier. NOT empty: ADK treats an empty
    /// branch as visible to every branch, so a node event without one is
    /// re-read into the parent's own next turn (#990 review 1).
    branch: String,
}

impl PipelineNodeEventReceiver {
    /// Borrow the channel for one child run without consuming it.
    pub(crate) async fn drain(
        &self,
        invocation_id: &str,
        author: &str,
        branch: &str,
    ) -> adk_rust::Result<PipelineNodeEventDrain<'_>> {
        let guard = self.inner.lock().await;
        if guard.is_none() {
            return Err(pipeline_node_event_channel_error());
        }
        Ok(PipelineNodeEventDrain {
            guard,
            invocation_id: invocation_id.to_owned(),
            author: author.to_owned(),
            branch: branch.to_owned(),
        })
    }
}

#[cfg(test)]
impl PipelineNodeEventReceiver {
    /// The registered code of the next queued execution failure, if one is buffered.
    pub(crate) async fn try_failure_code(&self) -> Option<&'static str> {
        let mut guard = self.inner.lock().await;
        match guard.as_mut()?.try_recv().ok()? {
            PipelineNodeEventSignal::ExecutionFailed { code } => Some(code),
            _ => None,
        }
    }

    /// The registered code of the next queued model failure, if one is buffered.
    pub(crate) async fn try_model_failure_code(&self) -> Option<&'static str> {
        let mut guard = self.inner.lock().await;
        match guard.as_mut()?.try_recv().ok()? {
            PipelineNodeEventSignal::ModelFailed { code, .. } => Some(code),
            _ => None,
        }
    }
}

impl PipelineNodeEventDrain<'_> {
    /// Await the next node event, or `None` once the channel has closed.
    pub(crate) async fn recv(&mut self) -> Option<adk_rust::Result<Event>> {
        let signal = self.guard.as_mut()?.recv().await?;
        Some(self.event(signal))
    }

    /// Take one already buffered node event without awaiting.
    pub(crate) fn try_recv(&mut self) -> Option<adk_rust::Result<Event>> {
        let signal = self.guard.as_mut()?.try_recv().ok()?;
        Some(self.event(signal))
    }

    fn event(&self, signal: PipelineNodeEventSignal) -> adk_rust::Result<Event> {
        pipeline_node_signal_event(signal, &self.invocation_id, &self.author, &self.branch)
    }
}

fn pipeline_node_signal_event(
    signal: PipelineNodeEventSignal,
    root_invocation_id: &str,
    root_author: &str,
    root_branch: &str,
) -> adk_rust::Result<Event> {
    let signal = match signal {
        PipelineNodeEventSignal::RoutedEvent(event) => return Ok(*event),
        PipelineNodeEventSignal::Event(signal) => signal,
        PipelineNodeEventSignal::ExecutionFailed { code } => {
            return Err(AdkError::new(
                ErrorComponent::Tool,
                ErrorCategory::Internal,
                code,
                "The pipeline execution node failed.",
            ));
        }
        PipelineNodeEventSignal::ModelFailed { code, continuation } => {
            if let Some(reason) = continuation {
                return Err(super::super::model_checkpoint::output::failed(reason));
            }
            return Err(AdkError::new(
                ErrorComponent::Model,
                ErrorCategory::Internal,
                code,
                "The pipeline model invocation failed.",
            ));
        }
    };
    let mut event = *signal.event;
    if let Some(node_name) = signal.node_name
        && (!valid_graph_id(&node_name)
            || event
                .provider_metadata
                .insert(PIPELINE_NODE_METADATA_KEY.to_owned(), node_name)
                .is_some())
    {
        return Err(pipeline_node_event_channel_error());
    }
    if let Some(PipelineMemberScope::Parallel(parallel)) = signal.member_scope.as_deref() {
        parallel.project_node_event(
            &mut event,
            signal.scope.as_ref(),
            root_invocation_id,
            root_author,
            root_branch,
        )?;
    } else if let Some(scope) = signal.scope {
        scope.validate()?;
        if event
            .provider_metadata
            .insert(
                DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
                scope.parent.as_deref().map_or_else(
                    || root_invocation_id.to_owned(),
                    |parent| format!("pipeline-child:{}", parent.parent_call_id),
                ),
            )
            .is_some()
            || event
                .provider_metadata
                .insert(
                    DESCENDANT_PARENT_CALL_KEY.to_owned(),
                    scope.parent_call_id.clone(),
                )
                .is_some()
        {
            return Err(pipeline_node_event_channel_error());
        }
        event.invocation_id = format!("pipeline-child:{}", scope.parent_call_id);
        event.author = scope.agent_name;
        event.branch.clear();
        if event
            .provider_metadata
            .insert(
                DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
                scope.checkpoint_thread_id,
            )
            .is_some()
        {
            return Err(pipeline_node_event_channel_error());
        }
    } else {
        root_invocation_id.clone_into(&mut event.invocation_id);
        root_author.clone_into(&mut event.author);
        root_branch.clone_into(&mut event.branch);
        if let Some(PipelineMemberScope::DirectInline(tier)) = signal.member_scope.as_deref()
            && event
                .provider_metadata
                .insert(
                    crate::agents::events::FANOUT_INLINE_MEMBER_KEY.to_owned(),
                    tier.clone(),
                )
                .is_some()
        {
            return Err(pipeline_node_event_channel_error());
        }
    }
    Ok(event)
}

fn valid_event_identity(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_EVENT_SCOPE_IDENTITY_BYTES
        && !value.chars().any(char::is_control)
}

fn pipeline_node_event_channel_error() -> AdkError {
    AdkError::new(
        ErrorComponent::Agent,
        ErrorCategory::Internal,
        "elitea_pipeline.node_event_channel_unavailable",
        "the pipeline node event channel is unavailable",
    )
}

#[cfg(test)]
#[path = "node_events_session_lock_tests.rs"]
pub(crate) mod session_lock_tests;

#[cfg(test)]
mod failure_tests {
    use super::*;

    #[tokio::test]
    async fn model_failure_bridge_preserves_typed_continuation_reason() {
        use crate::agents::model_checkpoint::output::{
            ContinuationFailure, failed, failure_reason,
        };
        let (sender, receiver) = pipeline_node_event_channel();
        sender
            .send_model_failure(&failed(ContinuationFailure::CallLimit))
            .await
            .expect("queue typed failure");
        let mut channel = receiver.inner.lock().await.take().expect("receiver");
        let error =
            pipeline_node_signal_event(channel.recv().await.expect("signal"), "root", "agent", "")
                .expect_err("failure");
        assert_eq!(error.code, "model.output_continuation_failed");
        assert!(matches!(
            failure_reason(&error),
            Some(ContinuationFailure::CallLimit)
        ));
    }

    #[tokio::test]
    async fn model_failure_bridge_preserves_codes_without_provider_messages() {
        for code in [
            "context_budget_exceeded",
            "model_gateway.rate_limited",
            "model_gateway.provider_error",
            "model.output_continuation_failed",
            "unknown_static_code",
        ] {
            let (sender, receiver) = pipeline_node_event_channel();
            sender
                .send_model_failure(&AdkError::new(
                    ErrorComponent::Model,
                    ErrorCategory::Internal,
                    code,
                    "secret provider payload",
                ))
                .await
                .expect("queued failure");
            let mut channel = receiver.inner.lock().await.take().expect("receiver");
            let signal = channel.recv().await.expect("failure signal");
            let error = pipeline_node_signal_event(signal, "root", "agent", "")
                .expect_err("failure must not become a successful graph event");
            assert_eq!(error.code, code);
            assert_eq!(error.message, "The pipeline model invocation failed.");
        }
    }

    #[tokio::test]
    async fn direct_fanout_member_suppresses_root_execution_failure_while_forwarding_traces() {
        let (sender, receiver) = pipeline_node_event_channel();
        let member = sender.for_direct_fanout_member();
        assert!(member.is_fanout_member());

        member
            .send_execution_failure("pipeline.code_authorization_failed")
            .await
            .expect("suppressed member failure returns Ok");
        member
            .send("js_a", None, Event::new("code_trace"))
            .await
            .expect("trace event still flows");

        let mut channel = receiver.inner.lock().await.take().expect("receiver");
        let signal = channel.recv().await.expect("trace signal");
        let event = pipeline_node_signal_event(signal, "root", "agent", "").expect("trace event");
        assert_eq!(
            event
                .provider_metadata
                .get(PIPELINE_NODE_METADATA_KEY)
                .map(String::as_str),
            Some("js_a")
        );
        assert!(channel.try_recv().is_err());
    }

    #[tokio::test]
    async fn direct_fanout_member_inline_tier_stamps_unscoped_events_only() {
        let (mut sender, receiver) = pipeline_node_event_channel();
        let tier = serde_json::json!({
            "call": format!("fo1_{}", "a".repeat(64)),
            "ordinal": 2,
            "name": "gold_js_calc"
        })
        .to_string();
        sender.fanout_member = true;
        sender.member_scope = Some(Arc::new(PipelineMemberScope::DirectInline(tier.clone())));

        sender
            .send("gold_js_calc", None, Event::new("code_trace"))
            .await
            .expect("send trace with inline member tier");
        let scope =
            PipelineNodeEventScope::new("call-nested", "child-agent", "root/child").unwrap();
        sender
            .send("gold_js_calc", Some(&scope), Event::new("code_nested"))
            .await
            .expect("send scoped event");

        let mut channel = receiver.inner.lock().await.take().expect("receiver");
        let unscoped =
            pipeline_node_signal_event(channel.recv().await.unwrap(), "root", "agent", "")
                .expect("unscoped trace");
        assert_eq!(
            unscoped
                .provider_metadata
                .get(crate::agents::events::FANOUT_INLINE_MEMBER_KEY)
                .map(String::as_str),
            Some(tier.as_str())
        );

        let scoped = pipeline_node_signal_event(channel.recv().await.unwrap(), "root", "agent", "")
            .expect("scoped trace");
        assert!(
            !scoped
                .provider_metadata
                .contains_key(crate::agents::events::FANOUT_INLINE_MEMBER_KEY)
        );
    }

    #[tokio::test]
    async fn direct_fanout_member_scope_stamps_on_none_and_null_only() {
        let valid_scope_value =
            PipelineNodeEventScope::new("outer-call", "saved-graph", "root/sub")
                .unwrap()
                .to_state_value()
                .unwrap();
        let malformed_scope = serde_json::json!({"bad": true});
        let cases: [(&str, Option<&Value>, bool); 4] = [
            ("none", None, true),
            ("null_channel_default", Some(&Value::Null), true),
            ("valid_nested_parent", Some(&valid_scope_value), false),
            (
                "malformed_parent_fails_closed",
                Some(&malformed_scope),
                false,
            ),
        ];
        for (label, parent_scope, expect_stamped) in cases {
            let (base, receiver) = pipeline_node_event_channel();
            let member = base.for_direct_fanout_member_scope(
                parent_scope,
                "branch-thread-1",
                0,
                "gold_js_calc",
            );
            assert!(member.is_fanout_member(), "{label}");
            member
                .send("gold_js_calc", None, Event::new("code-phase"))
                .await
                .expect("send trace");
            let mut channel = receiver.inner.lock().await.take().expect("receiver");
            let projected = pipeline_node_signal_event(
                channel.recv().await.expect("signal"),
                "root",
                "agent",
                "",
            )
            .expect("projected");
            let raw_tier = projected
                .provider_metadata
                .get(crate::agents::events::FANOUT_INLINE_MEMBER_KEY);
            if expect_stamped {
                let parsed: Value = serde_json::from_str(
                    raw_tier.unwrap_or_else(|| panic!("{label}: expected inline tier")),
                )
                .expect("valid tier json");
                assert_eq!(
                    parsed,
                    serde_json::json!({
                        "call": crate::agents::graph::fanout_frames::member_call_id("branch-thread-1"),
                        "ordinal": 1,
                        "name": "gold_js_calc",
                    }),
                    "{label}"
                );
            } else {
                assert!(raw_tier.is_none(), "{label}: expected no inline tier");
            }
        }
    }
}
