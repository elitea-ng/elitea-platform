//! Elitea identity adapter for ADK-Rust `GraphAgent` events.
//!
//! ADK-Rust 2.0.0's graph interrupt bridge emits an otherwise correct event
//! with a placeholder invocation ID and no author. The runner does not rewrite
//! those fields. This narrow wrapper binds every graph event back to the exact
//! invocation and root agent that own it before the browser projector sees it.

#![allow(dead_code)] // Construction opens with the stored-pipeline compiler.

use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;

use adk_rust::futures::StreamExt as _;
use adk_rust::graph::interrupt::{
    GraphInterruptPayload, GraphToolConfirmationPause, INTERRUPT_METADATA_KEY,
};
use adk_rust::graph::{
    Checkpointer, CompiledGraph, ExecutionConfig, GraphAgent, GraphError, State,
};
use adk_rust::{
    AdkError, Agent, Content, ErrorCategory, ErrorComponent, Event, EventStream, InvocationContext,
};
use async_trait::async_trait;

pub(crate) const PIPELINE_RECURSION_LIMIT_MARKER: &str = "pipeline_recursion_limit_v1";

pub(crate) const PIPELINE_COMPLETED_METADATA_KEY: &str = "elitea.pipeline.completed";
pub(crate) const PIPELINE_COMPLETED_METADATA_VALUE: &str = "v1";
/// Completion reuses checkpoint output after a control-only terminal decision.
pub(crate) const PIPELINE_REUSED_RESULT_METADATA_KEY: &str = "elitea.pipeline.result_reused";
pub(crate) const PIPELINE_COMPLETED_CONTENT: &str = "Pipeline completed.";

/// Canonical static allowlist of typed model-gateway error codes propagated
/// across `adk-graph` (`FU-343`). Never echoes untrusted message text: returns
/// only the registered static code, ADK `ErrorCategory`, and safe catalog text.
#[allow(
    clippy::too_many_lines,
    reason = "Static allowlist mapping every model_gateway.* and anthropic_gateway.* code."
)]
pub(crate) fn model_gateway_error_spec(
    code: &str,
) -> Option<(ErrorCategory, &'static str, &'static str)> {
    Some(match code {
        "model_gateway.rate_limited" => (
            ErrorCategory::RateLimited,
            "model_gateway.rate_limited",
            "the model gateway rate limit was reached",
        ),
        "model_gateway.response_header_timeout" => (
            ErrorCategory::Timeout,
            "model_gateway.response_header_timeout",
            "the model gateway response timed out",
        ),
        "model_gateway.stream_idle_timeout" => (
            ErrorCategory::Timeout,
            "model_gateway.stream_idle_timeout",
            "the model gateway stream timed out",
        ),
        "model_gateway.upstream_timeout" => (
            ErrorCategory::Timeout,
            "model_gateway.upstream_timeout",
            "the model gateway timed out",
        ),
        "anthropic_gateway.response_header_timeout" => (
            ErrorCategory::Timeout,
            "anthropic_gateway.response_header_timeout",
            "the native Anthropic response timed out",
        ),
        "model_gateway.unavailable" => (
            ErrorCategory::Unavailable,
            "model_gateway.unavailable",
            "the model gateway is unavailable",
        ),
        "model_gateway.transport" => (
            ErrorCategory::Unavailable,
            "model_gateway.transport",
            "the model gateway transport failed",
        ),
        "model_gateway.stream_transport" => (
            ErrorCategory::Unavailable,
            "model_gateway.stream_transport",
            "the model gateway stream transport failed",
        ),
        "model_gateway.conflict" => (
            ErrorCategory::Unavailable,
            "model_gateway.conflict",
            "the model gateway reported a retryable conflict",
        ),
        "model_gateway.http_version" => (
            ErrorCategory::Unavailable,
            "model_gateway.http_version",
            "the model gateway did not negotiate HTTP/2",
        ),
        "anthropic_gateway.transport" => (
            ErrorCategory::Unavailable,
            "anthropic_gateway.transport",
            "the native Anthropic transport is unavailable",
        ),
        "model_gateway.too_many_events" => (
            ErrorCategory::Internal,
            "model_gateway.too_many_events",
            "the model gateway emitted too many stream events",
        ),
        "model_gateway.provider_error" => (
            ErrorCategory::Internal,
            "model_gateway.provider_error",
            "the model provider reported an error",
        ),
        "anthropic_gateway.provider_error" => (
            ErrorCategory::Internal,
            "anthropic_gateway.provider_error",
            "the native Anthropic provider reported an error",
        ),
        "model_gateway.unauthorized" => (
            ErrorCategory::Unauthorized,
            "model_gateway.unauthorized",
            "the model gateway rejected the execution credential",
        ),
        "model_gateway.forbidden" => (
            ErrorCategory::Forbidden,
            "model_gateway.forbidden",
            "the model gateway rejected the execution project",
        ),
        "model_gateway.budget_exhausted" => (
            ErrorCategory::InvalidInput,
            "model_gateway.budget_exhausted",
            "the model budget is exhausted",
        ),
        "model_gateway.project_budget_exhausted" => (
            ErrorCategory::InvalidInput,
            "model_gateway.project_budget_exhausted",
            "the project model budget is exhausted",
        ),
        "model_gateway.member_budget_exhausted" => (
            ErrorCategory::InvalidInput,
            "model_gateway.member_budget_exhausted",
            "the member model budget is exhausted",
        ),
        "model_gateway.provider_quota_refused" => (
            ErrorCategory::InvalidInput,
            "model_gateway.provider_quota_refused",
            "the model provider refused the request because of its own quota or billing",
        ),
        "model_gateway.rejected" => (
            ErrorCategory::InvalidInput,
            "model_gateway.rejected",
            "the model gateway rejected the admitted request",
        ),
        "model_gateway.guardrail_blocked" => (
            ErrorCategory::InvalidInput,
            "model_gateway.guardrail_blocked",
            "the model gateway blocked the request",
        ),
        "model_gateway.invalid_request" => (
            ErrorCategory::InvalidInput,
            "model_gateway.invalid_request",
            "the model gateway request is invalid",
        ),
        "model_gateway.request_too_large" => (
            ErrorCategory::InvalidInput,
            "model_gateway.request_too_large",
            "the model gateway request exceeds its approved limit",
        ),
        "anthropic_gateway.invalid_request" => (
            ErrorCategory::InvalidInput,
            "anthropic_gateway.invalid_request",
            "the native Anthropic request is invalid",
        ),
        "anthropic_gateway.sampling_unsupported" => (
            ErrorCategory::InvalidInput,
            "anthropic_gateway.sampling_unsupported",
            "the native Anthropic sampling parameter is unsupported",
        ),
        "anthropic_gateway.request_too_large" => (
            ErrorCategory::InvalidInput,
            "anthropic_gateway.request_too_large",
            "the native Anthropic request exceeds its approved limit",
        ),
        "model_gateway.incomplete_stream" => (
            ErrorCategory::Internal,
            "model_gateway.incomplete_stream",
            "the model gateway stream ended before completion",
        ),
        "model_gateway.invalid_sse" => (
            ErrorCategory::Internal,
            "model_gateway.invalid_sse",
            "the model gateway stream framing is malformed",
        ),
        "model_gateway.response_type" => (
            ErrorCategory::Internal,
            "model_gateway.response_type",
            "the model gateway response type is malformed",
        ),
        "model_gateway.done_before_completion" => (
            ErrorCategory::Internal,
            "model_gateway.done_before_completion",
            "the model gateway stream finished without a complete response",
        ),
        "model_gateway.event_after_completion" => (
            ErrorCategory::Internal,
            "model_gateway.event_after_completion",
            "the model gateway stream emitted an event after completion",
        ),
        "model_gateway.invalid_tool_call" => (
            ErrorCategory::Internal,
            "model_gateway.invalid_tool_call",
            "the model returned a malformed tool call",
        ),
        "anthropic_gateway.invalid_tool_call" => (
            ErrorCategory::Internal,
            "anthropic_gateway.invalid_tool_call",
            "the native Anthropic tool use is malformed",
        ),
        "anthropic_gateway.invalid_stream" => (
            ErrorCategory::Internal,
            "anthropic_gateway.invalid_stream",
            "the native Anthropic stream is malformed",
        ),
        "anthropic_gateway.incomplete_stream" => (
            ErrorCategory::Internal,
            "anthropic_gateway.incomplete_stream",
            "the native Anthropic stream ended before completion",
        ),
        _ => return None,
    })
}

/// Format a typed model-gateway failure as a `GraphError` so `adk-graph`
/// preserves the registered static code across nested graphs and fan-out
/// boundaries without carrying untrusted provider text (`FU-343`).
pub(crate) fn model_gateway_graph_error(
    node: &str,
    code: &str,
) -> Option<adk_rust::graph::GraphError> {
    let (_, static_code, message) = model_gateway_error_spec(code)?;
    Some(adk_rust::graph::GraphError::NodeExecutionFailed {
        node: node.to_owned(),
        message: format!("{static_code}: {message}"),
    })
}

/// Extract a registered static `model_gateway.*` / `anthropic_gateway.*` code
/// from a wrapped graph-error message (`FU-343`).
pub(crate) fn model_gateway_code_in_message(message: &str) -> Option<&'static str> {
    let inner = super::parallel::unwrap_node_failures(message);
    let candidate = inner.split_once(": ").map_or(inner, |(code, _)| code);
    model_gateway_error_spec(candidate).map(|(_, static_code, _)| static_code)
}

/// Extract a registered static `pipeline.*` / `graph.*` / upstream code
/// from a wrapped graph-error message so `adk-graph` failures keep their
/// typed error code instead of collapsing into `agent.legacy`.
pub(crate) fn typed_graph_code_in_message(message: &str) -> Option<&'static str> {
    let mut inner = super::parallel::unwrap_node_failures(message);
    if let Some(rest) = inner.strip_prefix("pipeline.node_recovery.failed: ") {
        inner = rest;
    }
    let candidate = inner.split_once(": ").map_or(inner, |(code, _)| code);
    match candidate {
        "pipeline.db.egress_refused" => Some("pipeline.db.egress_refused"),
        "pipeline.db.unavailable" => Some("pipeline.db.unavailable"),
        "pipeline.db.result_too_large" => Some("pipeline.db.result_too_large"),
        "pipeline.db.marker_table_missing" => Some("pipeline.db.marker_table_missing"),
        "pipeline.db.failed" => Some("pipeline.db.failed"),
        "pipeline.db.timeout" => Some("pipeline.db.timeout"),
        "pipeline.http.egress_denied" => Some("pipeline.http.egress_denied"),
        "pipeline.http.unavailable" => Some("pipeline.http.unavailable"),
        "pipeline.http.failed" => Some("pipeline.http.failed"),
        "pipeline.http.timeout" => Some("pipeline.http.timeout"),
        "pipeline.toolkit.failed" => Some("pipeline.toolkit.failed"),
        "pipeline.toolkit.timeout" => Some("pipeline.toolkit.timeout"),
        "pipeline.mcp.failed" => Some("pipeline.mcp.failed"),
        "pipeline.mcp.timeout" => Some("pipeline.mcp.timeout"),
        "pipeline.application_node.failed" => Some("pipeline.application_node.failed"),
        "pipeline.child_input_type_invalid" => Some("pipeline.child_input_type_invalid"),
        "pipeline.input_invalid" => Some("pipeline.input_invalid"),
        "pipeline.input_limit" => Some("pipeline.input_limit"),
        "pipeline.tool_unavailable" => Some("pipeline.tool_unavailable"),
        "pipeline.tool_failed" => Some("pipeline.tool_failed"),
        "pipeline.result_invalid" => Some("pipeline.result_invalid"),
        "pipeline.result_limit" => Some("pipeline.result_limit"),
        "pipeline.code_failed" => Some("pipeline.code_failed"),
        "pipeline.code_authorization_failed" => Some("pipeline.code_authorization_failed"),
        "pipeline.code_cancelled" => Some("pipeline.code_cancelled"),
        "pipeline.code_preparation_failed" => Some("pipeline.code_preparation_failed"),
        "pipeline.code_preparation_cancelled" => Some("pipeline.code_preparation_cancelled"),
        "pipeline.code_preparation_unconfirmed" => Some("pipeline.code_preparation_unconfirmed"),
        code if code == elitea_faults::codes::PIPELINE_CODE_PACKAGE_NOT_ALLOWED.as_str() => {
            Some(elitea_faults::codes::PIPELINE_CODE_PACKAGE_NOT_ALLOWED.as_str())
        }
        code if code == elitea_faults::codes::PIPELINE_CODE_PACKAGE_LOCK_MISMATCH.as_str() => {
            Some(elitea_faults::codes::PIPELINE_CODE_PACKAGE_LOCK_MISMATCH.as_str())
        }
        code if code == elitea_faults::codes::PIPELINE_CODE_IMPORT_REFUSED.as_str() => {
            Some(elitea_faults::codes::PIPELINE_CODE_IMPORT_REFUSED.as_str())
        }
        code if code == elitea_faults::codes::PIPELINE_CODE_PACKAGE_REFUSED.as_str() => {
            Some(elitea_faults::codes::PIPELINE_CODE_PACKAGE_REFUSED.as_str())
        }
        "pipeline.node_recovery.cancelled" => Some("pipeline.node_recovery.cancelled"),
        "pipeline.node_errors.exhausted" => Some("pipeline.node_errors.exhausted"),
        "pipeline.node_settings.invalid" => Some("pipeline.node_settings.invalid"),
        "graph.fanout.member_failed" => Some("graph.fanout.member_failed"),
        "graph.fanout.deadline_insufficient" => Some("graph.fanout.deadline_insufficient"),
        "graph.recursion_limit" => Some("graph.recursion_limit"),
        "graph.execution_failed" => Some("graph.execution_failed"),
        "pipeline.code.deadline_insufficient" => Some("pipeline.code.deadline_insufficient"),
        "agent.recovery_refused" => Some("agent.recovery_refused"),
        _ if inner.to_ascii_lowercase().contains("recursion limit") => {
            Some(elitea_faults::codes::GRAPH_RECURSION_LIMIT.as_str())
        }
        _ => None,
    }
}

fn writer_not_current_adk_error() -> AdkError {
    AdkError::new(
        ErrorComponent::Graph,
        ErrorCategory::Internal,
        super::fanout_control::WRITER_NOT_CURRENT_CODE,
        "the fan-out child writer is no longer current",
    )
}

/// Restore a typed `AdkError` when `adk-graph` collapses a typed
/// `model_gateway.*` / `anthropic_gateway.*` or pipeline/graph `GraphError`
/// into `agent.legacy` / `ErrorCategory::Internal` (`FU-343`).
pub(crate) fn restore_typed_graph_error(error: AdkError) -> AdkError {
    if error.code != "agent.legacy" {
        return error;
    }
    if super::fanout_control::is_lease_lost(&GraphError::NodeExecutionFailed {
        node: String::new(),
        message: error.message.clone(),
    }) {
        return writer_not_current_adk_error();
    }
    if let Some(code) = model_gateway_code_in_message(&error.message)
        && let Some((category, static_code, message)) = model_gateway_error_spec(code)
    {
        return AdkError::new(ErrorComponent::Model, category, static_code, message);
    }
    if let Some(code) = typed_graph_code_in_message(&error.message) {
        let message = elitea_faults::Code::lookup(code).map_or(
            "The pipeline execution node failed.",
            elitea_faults::Code::sentence,
        );
        let category = match code {
            "pipeline.db.egress_refused" | "pipeline.http.egress_denied" => {
                ErrorCategory::Forbidden
            }
            "pipeline.db.unavailable" | "pipeline.http.unavailable" => ErrorCategory::Unavailable,
            "pipeline.node_recovery.cancelled" => ErrorCategory::Cancelled,
            _ if code == elitea_faults::codes::GRAPH_RECURSION_LIMIT.as_str() => {
                ErrorCategory::InvalidInput
            }
            _ => ErrorCategory::Internal,
        };
        return AdkError::new(ErrorComponent::Agent, category, code, message);
    }
    error
}

use super::printer::{
    PRINTER_PAUSE_METADATA_KEY, PrinterPauseCatalog, validate_printer_checkpoint,
};

/// Emit one bounded terminal marker without serializing private graph state.
pub(crate) fn pipeline_completed_event() -> Event {
    pipeline_result_event(PIPELINE_COMPLETED_CONTENT)
}

/// Emit one bounded terminal result selected from public pipeline state.
pub(crate) fn pipeline_result_event(content: &str) -> Event {
    let mut event = Event::new("graph_invocation_pending");
    event.set_content(Content::new("assistant").with_text(content));
    event.provider_metadata.insert(
        PIPELINE_COMPLETED_METADATA_KEY.to_owned(),
        PIPELINE_COMPLETED_METADATA_VALUE.to_owned(),
    );
    event
}

pub(crate) type RootBeforeCallback = Arc<
    dyn Fn(Arc<dyn InvocationContext>) -> Pin<Box<dyn Future<Output = adk_rust::Result<()>> + Send>>
        + Send
        + Sync,
>;
pub(crate) type RootInputMapper = Arc<dyn Fn(&dyn InvocationContext) -> State + Send + Sync>;
pub(crate) type RootOutputMapper = Arc<dyn Fn(&State) -> Vec<Event> + Send + Sync>;

pub(crate) struct DirectRootGraph {
    pub(crate) graph: Arc<CompiledGraph>,
    pub(crate) before_callback: Option<RootBeforeCallback>,
    pub(crate) input_mapper: RootInputMapper,
    pub(crate) output_mapper: RootOutputMapper,
}

enum RootGraph {
    Agent(GraphAgent),
    Direct(DirectRootGraph),
}

pub(crate) struct EliteaGraphAgent {
    name: String,
    description: String,
    graph: RootGraph,
    sub_agents: Vec<Arc<dyn Agent>>,
    printer_interrupts: Option<PrinterInterruptAdapter>,
    static_interrupts: Option<StaticInterruptAdapter>,
    emit_state_trace: bool,
}

impl EliteaGraphAgent {
    #[must_use]
    pub(crate) fn new(graph: GraphAgent) -> Self {
        Self {
            name: graph.name().to_owned(),
            description: graph.description().to_owned(),
            graph: RootGraph::Agent(graph),
            sub_agents: Vec::new(),
            printer_interrupts: None,
            static_interrupts: None,
            emit_state_trace: false,
        }
    }

    #[must_use]
    pub(crate) fn from_direct(
        name: impl Into<String>,
        description: impl Into<String>,
        direct: DirectRootGraph,
    ) -> Self {
        Self {
            name: name.into(),
            description: description.into(),
            graph: RootGraph::Direct(direct),
            sub_agents: Vec::new(),
            printer_interrupts: None,
            static_interrupts: None,
            emit_state_trace: false,
        }
    }

    #[must_use]
    pub(crate) const fn with_state_trace(mut self, emit_state_trace: bool) -> Self {
        self.emit_state_trace = emit_state_trace;
        self
    }

    #[must_use]
    pub(crate) fn with_static_interrupts(
        mut self,
        checkpointer: Arc<dyn Checkpointer>,
        catalog: super::static_pause::StaticPauseCatalog,
    ) -> Self {
        if !catalog.is_empty() {
            self.static_interrupts = Some(StaticInterruptAdapter {
                checkpointer,
                catalog,
            });
        }
        self
    }

    #[must_use]
    pub(crate) fn with_printer_interrupts(
        mut self,
        checkpointer: Arc<dyn Checkpointer>,
        catalog: PrinterPauseCatalog,
    ) -> Self {
        if !catalog.is_empty() {
            self.printer_interrupts = Some(PrinterInterruptAdapter {
                checkpointer,
                catalog,
            });
        }
        self
    }
}

#[derive(Clone)]
struct StaticInterruptAdapter {
    checkpointer: Arc<dyn Checkpointer>,
    catalog: super::static_pause::StaticPauseCatalog,
}

impl StaticInterruptAdapter {
    async fn enrich(&self, event: &mut Event) -> adk_rust::Result<Option<adk_rust::graph::State>> {
        if event
            .provider_metadata
            .contains_key(PRINTER_PAUSE_METADATA_KEY)
        {
            return Ok(None);
        }
        let Some(payload) = GraphInterruptPayload::from_event(event) else {
            return Ok(None);
        };
        if !matches!(payload.kind.as_str(), "before" | "after") {
            return Ok(None);
        }
        let node = payload
            .node
            .as_deref()
            .ok_or_else(|| adk_rust::AdkError::agent("Static pause node is missing"))?;
        let checkpoint = self
            .checkpointer
            .load_by_id(&payload.checkpoint_id)
            .await
            .map_err(|_| adk_rust::AdkError::agent("Static pause checkpoint lookup failed"))?
            .ok_or_else(|| adk_rust::AdkError::agent("Static pause checkpoint is unavailable"))?;
        if checkpoint.thread_id != payload.thread_id
            || checkpoint.checkpoint_id != payload.checkpoint_id
        {
            return Err(adk_rust::AdkError::agent(
                "Static pause checkpoint identity is invalid",
            ));
        }
        let metadata = self
            .catalog
            .bind(&payload.kind, node, &checkpoint)
            .ok_or_else(|| adk_rust::AdkError::agent("Static pause frontier is invalid"))?;
        event.set_content(
            Content::new("assistant").with_text(super::static_pause::STATIC_PAUSE_MESSAGE),
        );
        event.provider_metadata.insert(
            super::static_pause::STATIC_PAUSE_METADATA_KEY.to_owned(),
            serde_json::to_string(&metadata)
                .map_err(|_| adk_rust::AdkError::agent("Static pause metadata encoding failed"))?,
        );
        Ok(Some(checkpoint.state))
    }
}

#[derive(Clone)]
struct PrinterInterruptAdapter {
    checkpointer: Arc<dyn Checkpointer>,
    catalog: PrinterPauseCatalog,
}

impl PrinterInterruptAdapter {
    async fn enrich(&self, event: &mut Event) -> adk_rust::Result<Option<adk_rust::graph::State>> {
        let Some(payload) = GraphInterruptPayload::from_event(event) else {
            return Ok(None);
        };
        if payload.kind != "after" {
            return Ok(None);
        }
        let Some(node) = payload.node.as_deref() else {
            return Ok(None);
        };
        let Some(metadata) = self.catalog.get(node) else {
            return Ok(None);
        };
        let checkpoint = self
            .checkpointer
            .load_by_id(&payload.checkpoint_id)
            .await
            .map_err(|_| adk_rust::AdkError::agent("Printer checkpoint lookup failed"))?
            .ok_or_else(|| adk_rust::AdkError::agent("Printer checkpoint is unavailable"))?;
        if checkpoint.thread_id != payload.thread_id
            || checkpoint.checkpoint_id != payload.checkpoint_id
        {
            return Err(adk_rust::AdkError::agent(
                "Printer checkpoint identity is invalid",
            ));
        }
        let output = validate_printer_checkpoint(&checkpoint, metadata)
            .map_err(adk_rust::AdkError::agent)?;
        event.set_content(Content::new("assistant").with_text(output));
        event.provider_metadata.insert(
            PRINTER_PAUSE_METADATA_KEY.to_owned(),
            serde_json::to_string(metadata)
                .map_err(|_| adk_rust::AdkError::agent("Printer metadata encoding failed"))?,
        );
        Ok(Some(checkpoint.state))
    }
}

#[async_trait]
impl Agent for EliteaGraphAgent {
    fn name(&self) -> &str {
        &self.name
    }

    fn description(&self) -> &str {
        &self.description
    }

    fn sub_agents(&self) -> &[Arc<dyn Agent>] {
        &self.sub_agents
    }

    fn supports_agent_transfer(&self) -> bool {
        false
    }

    async fn run(&self, context: Arc<dyn InvocationContext>) -> adk_rust::Result<EventStream> {
        let invocation_id = context.invocation_id().to_owned();
        let author = self.name.clone();
        let printer_interrupts = self.printer_interrupts.clone();
        let static_interrupts = self.static_interrupts.clone();
        let emit_state_trace = self.emit_state_trace;
        let events: EventStream = match &self.graph {
            RootGraph::Agent(graph) => graph.run(context).await?,
            RootGraph::Direct(direct) => run_direct_root_graph(direct, context).await?,
        };
        Ok(Box::pin(async_stream::stream! {
            let mut events = events;
            while let Some(result) = events.next().await {
                let mut event = match result {
                    Ok(event) => event,
                    Err(error) => {
                        yield Err(restore_typed_graph_error(error));
                        return;
                    }
                };
                event.invocation_id.clone_from(&invocation_id);
                event.author.clone_from(&author);
                let paused_state = match enrich_pause_event(
                    &mut event,
                    printer_interrupts.as_ref(),
                    static_interrupts.as_ref(),
                )
                .await
                {
                    Ok(state) => state,
                    Err(error) => {
                        yield Err(error);
                        return;
                    }
                };
                if emit_state_trace
                    && let Some(state) = paused_state.as_ref()
                    && let Some(mut state_event) =
                        super::pipeline_node_trace::PipelineStateEvent::build_event(
                            &author,
                            state,
                        )
                {
                    state_event.invocation_id.clone_from(&invocation_id);
                    state_event.author.clone_from(&author);
                    yield Ok(state_event);
                }
                yield Ok(event);
            }
        }))
    }
}

async fn enrich_pause_event(
    event: &mut Event,
    printer_interrupts: Option<&PrinterInterruptAdapter>,
    static_interrupts: Option<&StaticInterruptAdapter>,
) -> adk_rust::Result<Option<adk_rust::graph::State>> {
    let mut paused_state = None;
    if event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY)
        && let Some(adapter) = printer_interrupts
    {
        paused_state = adapter.enrich(event).await?;
    }
    if let Some(adapter) = static_interrupts {
        let static_state = adapter.enrich(event).await?;
        if paused_state.is_none() {
            paused_state = static_state;
        }
    }
    Ok(paused_state)
}

async fn run_direct_root_graph(
    direct: &DirectRootGraph,
    context: Arc<dyn InvocationContext>,
) -> adk_rust::Result<EventStream> {
    if let Some(callback) = &direct.before_callback {
        callback(Arc::clone(&context)).await?;
    }
    let input = (direct.input_mapper)(context.as_ref());
    let config = ExecutionConfig::new(context.session_id())
        .with_recursion_limit(super::compiler::PIPELINE_RECURSION_LIMIT)
        .with_parent_context(Arc::clone(&context));
    tracing::info!(
        marker = PIPELINE_RECURSION_LIMIT_MARKER,
        recursion_limit = super::compiler::PIPELINE_RECURSION_LIMIT,
        "running compiled root pipeline"
    );
    let graph = Arc::clone(&direct.graph);
    let output_mapper = Arc::clone(&direct.output_mapper);
    Ok(Box::pin(async_stream::stream! {
        match graph.invoke(input, config).await {
            Ok(state) => {
                for event in output_mapper(&state) {
                    yield Ok(event);
                }
            }
            Err(GraphError::Interrupted(interrupt)) => {
                let tool_confirmation =
                    GraphToolConfirmationPause::from_interrupted_execution(&interrupt);
                let payload = tool_confirmation.clone().map_or_else(
                    || {
                        GraphInterruptPayload::new(
                            &interrupt.interrupt,
                            &interrupt.thread_id,
                            &interrupt.checkpoint_id,
                        )
                    },
                    GraphInterruptPayload::from_tool_confirmation_pause,
                );
                let mut event = Event::new("graph_interrupted");
                if let Some(pause) = tool_confirmation {
                    event.llm_response.interrupted = true;
                    event.llm_response.turn_complete = true;
                    event.actions.tool_confirmation = Some(pause.request);
                }
                event.set_content(
                    Content::new("assistant")
                        .with_text(interrupt.interrupt.to_string()),
                );
                event.provider_metadata.insert(
                    INTERRUPT_METADATA_KEY.to_owned(),
                    payload.to_metadata_value(),
                );
                yield Ok(event);
            }
            Err(GraphError::RecursionLimitExceeded(limit)) => {
                yield Err(map_direct_recursion_limit(limit));
            }
            Err(error) => {
                yield Err(map_direct_graph_error(&error));
            }
        }
    }))
}

fn map_direct_recursion_limit(limit: usize) -> AdkError {
    elitea_faults::fault!(
        tracing::Level::WARN,
        code = elitea_faults::codes::GRAPH_RECURSION_LIMIT,
        event = "graph_recursion_limit_exceeded",
        recursion_limit = limit
    );
    AdkError::new(
        ErrorComponent::Agent,
        ErrorCategory::InvalidInput,
        elitea_faults::codes::GRAPH_RECURSION_LIMIT.as_str(),
        elitea_faults::codes::GRAPH_RECURSION_LIMIT.sentence(),
    )
}

fn map_direct_graph_error(error: &GraphError) -> AdkError {
    let kind = super::parallel::graph_error_code(error);
    let restored = if super::fanout_control::is_lease_lost(error) {
        writer_not_current_adk_error()
    } else {
        restore_typed_graph_error(AdkError::agent(error.to_string()))
    };
    elitea_faults::fault!(
        tracing::Level::ERROR,
        code = elitea_faults::codes::GRAPH_EXECUTION_FAILED,
        event = "graph_execution_failed",
        graph_error_kind = kind,
        typed_code = restored.code
    );
    restored
}

#[cfg(test)]
#[allow(
    clippy::unnecessary_literal_bound,
    reason = "ADK trait stub methods return &str literals in tests."
)]
mod fu343_tests {
    use super::*;
    use adk_rust::graph::{GraphAgent, GraphError, Node, NodeContext, NodeOutput, StateSchema};
    use adk_rust::{Agent, Content, ReadonlyContext, Session, State};
    use std::collections::HashMap;
    use std::sync::Arc;

    struct FailingNode {
        id: &'static str,
        message: String,
    }

    #[async_trait]
    impl Node for FailingNode {
        fn name(&self) -> &str {
            self.id
        }

        async fn execute(&self, _: &NodeContext) -> Result<NodeOutput, GraphError> {
            Err(GraphError::NodeExecutionFailed {
                node: self.id.to_owned(),
                message: self.message.clone(),
            })
        }
    }

    struct StubSession;

    impl Session for StubSession {
        fn id(&self) -> &str {
            "fu343-session"
        }
        fn app_name(&self) -> &str {
            "elitea"
        }
        fn user_id(&self) -> &str {
            "user"
        }
        fn state(&self) -> &dyn State {
            &StubState
        }
        fn conversation_history(&self) -> Vec<Content> {
            Vec::new()
        }
    }

    struct StubState;

    impl State for StubState {
        fn get(&self, _: &str) -> Option<serde_json::Value> {
            None
        }
        fn set(&mut self, _: String, _: serde_json::Value) {}
        fn all(&self) -> HashMap<String, serde_json::Value> {
            HashMap::new()
        }
    }

    struct StubCtx {
        agent: Arc<dyn Agent>,
        content: Content,
        run_config: adk_rust::RunConfig,
    }

    impl ReadonlyContext for StubCtx {
        fn invocation_id(&self) -> &str {
            "inv-fu343"
        }
        fn agent_name(&self) -> &str {
            "graph-root"
        }
        fn user_id(&self) -> &str {
            "user"
        }
        fn app_name(&self) -> &str {
            "elitea"
        }
        fn session_id(&self) -> &str {
            "fu343-session"
        }
        fn branch(&self) -> &str {
            ""
        }
        fn user_content(&self) -> &Content {
            &self.content
        }
    }

    impl adk_rust::CallbackContext for StubCtx {
        fn artifacts(&self) -> Option<Arc<dyn adk_rust::Artifacts>> {
            None
        }
    }

    impl InvocationContext for StubCtx {
        fn agent(&self) -> Arc<dyn Agent> {
            Arc::clone(&self.agent)
        }
        fn memory(&self) -> Option<Arc<dyn adk_rust::Memory>> {
            None
        }
        fn session(&self) -> &dyn Session {
            &StubSession
        }
        fn run_config(&self) -> &adk_rust::RunConfig {
            &self.run_config
        }
        fn end_invocation(&self) {}
        fn ended(&self) -> bool {
            false
        }
    }

    #[tokio::test]
    async fn elitea_graph_agent_preserves_every_typed_model_gateway_class_without_echoing_text() {
        use crate::protocol::output::{RuntimeFailureKind, model_failure};
        let cases = [
            (
                "model_gateway.rate_limited",
                ErrorCategory::RateLimited,
                RuntimeFailureKind::ModelRateLimited,
            ),
            (
                "model_gateway.upstream_timeout",
                ErrorCategory::Timeout,
                RuntimeFailureKind::ModelTimeout,
            ),
            (
                "model_gateway.response_header_timeout",
                ErrorCategory::Timeout,
                RuntimeFailureKind::ModelTimeout,
            ),
            (
                "model_gateway.stream_idle_timeout",
                ErrorCategory::Timeout,
                RuntimeFailureKind::ModelTimeout,
            ),
            (
                "model_gateway.unavailable",
                ErrorCategory::Unavailable,
                RuntimeFailureKind::ModelUnavailable,
            ),
            (
                "model_gateway.transport",
                ErrorCategory::Unavailable,
                RuntimeFailureKind::ModelUnavailable,
            ),
            (
                "model_gateway.too_many_events",
                ErrorCategory::Internal,
                RuntimeFailureKind::ModelResponseInvalid,
            ),
        ];

        for (code, expected_category, expected_kind) in cases {
            let graph = GraphAgent::builder("graph-root")
                .state_schema(StateSchema::new())
                .node(FailingNode {
                    id: "nested_llm",
                    message: format!(
                        "Node 'inner' execution failed: {code}: SENTINEL-secret-provider-text"
                    ),
                })
                .edge(adk_rust::graph::START, "nested_llm")
                .edge("nested_llm", adk_rust::graph::END)
                .build()
                .expect("graph builds");
            let wrapped: Arc<dyn Agent> = Arc::new(EliteaGraphAgent::new(graph));
            let ctx: Arc<dyn InvocationContext> = Arc::new(StubCtx {
                agent: Arc::clone(&wrapped),
                content: Content::new("user").with_text("hi"),
                run_config: adk_rust::RunConfig::default(),
            });
            let mut stream = wrapped.run(ctx).await.expect("stream starts");
            let error = stream
                .next()
                .await
                .expect("yields error")
                .expect_err("typed model failure");
            assert_eq!(error.code, code, "{code}");
            assert_eq!(error.category, expected_category, "{code}");
            assert_eq!(error.component, ErrorComponent::Model, "{code}");
            assert!(
                !error.message.contains("SENTINEL"),
                "{code} echoed untrusted text"
            );
            assert_eq!(model_failure(Some(error.code)), expected_kind, "{code}");
        }
    }

    #[test]
    fn non_gateway_graph_errors_stay_untouched() {
        let error = AdkError::agent("Node 'step' execution failed: ordinary failure");
        let restored = restore_typed_graph_error(error);
        assert_eq!(restored.code, "agent.legacy");
        assert_eq!(restored.category, ErrorCategory::Internal);
    }

    #[test]
    fn restore_typed_graph_error_and_parallel_preserve_worker_fault_codes() {
        let cases = [
            ("pipeline.db.egress_refused", ErrorCategory::Forbidden),
            ("pipeline.http.egress_denied", ErrorCategory::Forbidden),
            ("pipeline.db.unavailable", ErrorCategory::Unavailable),
            ("pipeline.http.unavailable", ErrorCategory::Unavailable),
            ("pipeline.toolkit.failed", ErrorCategory::Internal),
            ("pipeline.application_node.failed", ErrorCategory::Internal),
            ("graph.recursion_limit", ErrorCategory::InvalidInput),
        ];
        for (code, expected_category) in cases {
            let error = AdkError::agent(format!(
                "Node 'outer' execution failed: Node 'inner' execution failed: {code}: SENTINEL-secret"
            ));
            let restored = restore_typed_graph_error(error);
            assert_eq!(restored.code, code, "{code}");
            assert_eq!(restored.category, expected_category, "{code}");
            assert!(!restored.message.contains("SENTINEL"), "{code}");

            let branch_err = GraphError::NodeExecutionFailed {
                node: "branch".to_owned(),
                message: format!("Node 'inner' execution failed: {code}: SENTINEL-secret"),
            };
            assert_eq!(super::super::parallel::graph_error_code(&branch_err), code);
        }

        let recovery_wrapped =
            AdkError::agent("pipeline.node_recovery.failed: pipeline.db.unavailable");
        let restored_recovery = restore_typed_graph_error(recovery_wrapped);
        assert_eq!(restored_recovery.code, "pipeline.db.unavailable");
        assert_eq!(restored_recovery.category, ErrorCategory::Unavailable);
        let recovery_branch =
            GraphError::Other("pipeline.node_recovery.failed: pipeline.db.unavailable".to_owned());
        assert_eq!(
            super::super::parallel::graph_error_code(&recovery_branch),
            "pipeline.db.unavailable"
        );
    }

    #[test]
    fn fanout_graph_error_code_preserves_every_model_gateway_class() {
        let codes = [
            "model_gateway.rate_limited",
            "model_gateway.upstream_timeout",
            "model_gateway.unavailable",
            "model_gateway.too_many_events",
            "model_gateway.invalid_request",
            "model_gateway.unauthorized",
            "model_gateway.forbidden",
        ];
        for code in codes {
            let err = GraphError::NodeExecutionFailed {
                node: "branch".to_owned(),
                message: format!(
                    "Node 'nested' execution failed: {code}: SENTINEL-secret-provider-text"
                ),
            };
            assert_eq!(super::super::parallel::graph_error_code(&err), code);
        }
    }

    #[test]
    fn direct_and_restored_graph_errors_preserve_writer_not_current() {
        let direct =
            GraphError::CheckpointError("checkpoint.writer_not_current: superseded".to_owned());
        assert_eq!(
            map_direct_graph_error(&direct).code,
            super::super::fanout_control::WRITER_NOT_CURRENT_CODE
        );
        let nested = GraphError::NodeExecutionFailed {
            node: "inner".to_owned(),
            message: "Checkpoint error: checkpoint.writer_not_current: superseded".to_owned(),
        };
        assert_eq!(
            map_direct_graph_error(&nested).code,
            super::super::fanout_control::WRITER_NOT_CURRENT_CODE
        );
        let legacy = AdkError::agent(
            "Node 'inner' execution failed: Checkpoint error: checkpoint.writer_not_current: superseded",
        );
        assert_eq!(
            restore_typed_graph_error(legacy).code,
            super::super::fanout_control::WRITER_NOT_CURRENT_CODE
        );
    }
}
