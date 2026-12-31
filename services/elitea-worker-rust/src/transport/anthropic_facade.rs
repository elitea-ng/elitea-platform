//! Native Anthropic `/messages` facade over the Elitea gateway transport pool.
//!
//! ADK-Rust 2.2.0 supplies the native Anthropic wire types and schema adapter,
//! while Elitea retains credential scope, project routing, transport policy,
//! bounded streaming, error redaction and single-use completion ownership. The
//! stock ADK client is deliberately not used because it constructs a separate
//! unrestricted HTTP client and cannot carry the accepted Elitea identity.

#![allow(dead_code)] // Capability registration remains intentionally disabled.

use std::fmt;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, Mutex};

use adk_anthropic::{
    Base64ImageSource, CacheControlEphemeral, ContentBlock, ContentBlockDelta,
    ContentBlockDeltaEvent, ContentBlockStartEvent, ContentBlockStopEvent, EffortLevel, ImageBlock,
    ImageMediaType, MessageCreateParams, MessageDeltaEvent, MessageParam, MessageRole,
    MessageStartEvent, MessageStreamEvent, Model, OutputConfig, OutputFormat, StopReason,
    SystemPrompt, TextBlock, ThinkingBlock, ThinkingConfig, ThinkingDisplay, ToolChoice, ToolParam,
    ToolResultBlock, ToolResultBlockContent, ToolUnionParam, ToolUseBlock,
};
use adk_rust::model::anthropic::AnthropicSchemaAdapter;
use adk_rust::{
    AdkError, Content, ErrorCategory, ErrorComponent, FinishReason, Llm, LlmRequest, LlmResponse,
    LlmResponseStream, Part, SchemaAdapter, UsageMetadata,
};
use async_stream::try_stream;
use async_trait::async_trait;
use base64::Engine as _;
use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use bytes::Bytes;
use http::header::{ACCEPT, AUTHORIZATION, CONTENT_LENGTH, CONTENT_TYPE};
use http::{HeaderName, HeaderValue, Method, Request, Response, StatusCode, Version};
use http_body_util::Full;
use tokio::time::timeout;
use tonic::body::Body;
use tracing::Instrument as _;
use zeroize::Zeroizing;

use super::openai_compatible_facade::{
    ModelFacadeError, ModelFacadeInvocation, ModelGatewayClient, budget_refusal,
    context_note_texts, current_loop_start, gateway_sse_splitter, is_context_note_only,
    is_generic_rejection, model_error, next_response_chunk, read_rejection, rejection_error,
    sse_error, valid_execution_id, valid_tool_call_id, valid_tool_name, validate_invocation,
    validate_llm_request, validate_response_head, without_thinking,
};
use super::runtime_context::ClaimScopedEliteaContext;
use crate::agents::context_budget::RequestContextBudget;
use crate::agents::runtime::{NativeAgentAssemblyError, NativeAgentAssemblyErrorCode};
use crate::agents::session::{BoundOrdinaryAgentModel, DurableModelCompletion};
use elitea_agent_runtime::tool_schema::{SchemaProfile, normalize_tool_schema};
use elitea_llm_wire::headers::{BEARER_PREFIX, EXECUTION_HEADER, PROJECT_HEADER};
use elitea_llm_wire::sse::SseEvent;
use elitea_llm_wire::thinking::{
    AnthropicThinking, Level, StepThinking, anthropic_adaptive, anthropic_form,
};
use elitea_object_ids::ProjectId;

const ANTHROPIC_ROUTE: &str = elitea_llm_wire::route::MESSAGES_ROUTE;
const MAX_COMPLETION_BYTES: usize = 4 * 1024 * 1024;
const MAX_ANTHROPIC_TOOLS: usize = 100;
const MAX_TOOL_CALLS_PER_TURN: usize = 16;
const MAX_TOOL_ARGUMENT_BYTES: usize = 256 * 1_024;
const ANTHROPIC_VERSION: HeaderName = HeaderName::from_static("anthropic-version");
const ANTHROPIC_BETA: HeaderName = HeaderName::from_static("anthropic-beta");
const X_API_KEY: HeaderName = HeaderName::from_static("x-api-key");
// Billing/execution scope comes from the redeemed claim. The frozen model
// owner may be the public project and must not be sent as this selector.
const PROJECT_SELECTOR: HeaderName = HeaderName::from_static(PROJECT_HEADER);
// Tags this call with the execution it was made from so the gateway's
// request log can attribute cost per execution (issue 875). Must match the
// Python worker's `_EXECUTION_ID_HEADER` in
// `elitea_worker/agents/sdk_adapter.py`, the gateway's own
// `headerExecutionID` in `internal/llmproxy/identity.go` /
// `internal/requestlog/middleware.go`, and this crate's own
// `openai_compatible_facade::EXECUTION_ID_HEADER` (canonical form
// `X-Elitea-Execution-Id` — HTTP header lookup is case-insensitive, so the
// lowercase static name here is equivalent).
const EXECUTION_ID_HEADER: HeaderName = HeaderName::from_static(EXECUTION_HEADER);

impl ModelGatewayClient {
    /// Consume one claim credential into the native Anthropic dialect while
    /// retaining the same shared Elitea channel and connection limits.
    pub(crate) fn bind_anthropic_ordinary(
        &self,
        context: &ClaimScopedEliteaContext,
        model_owner_project_id: ProjectId,
        invocation: ModelFacadeInvocation,
    ) -> Result<BoundAnthropicFacade, ModelFacadeError> {
        validate_invocation(&invocation)?;
        if invocation.max_tokens.is_none() && invocation.context_budget.is_none() {
            // Auto requires authoritative catalogue limits before a numeric
            // native wire cap can be computed for each request.
            return Err(ModelFacadeError::InvalidInvocation);
        }
        let token = context.model_facade_token();
        let billing_project_id = context.resource_project_id();
        let execution_id = context.execution_id().to_owned();
        if !model_owner_project_id.is_valid()
            || !billing_project_id.is_valid()
            || token.is_empty()
            || !valid_execution_id(&execution_id)
        {
            return Err(ModelFacadeError::InvalidClaimContext);
        }
        let completion = Arc::new(Mutex::new(AnthropicCompletionState::default()));
        let model = Arc::new(EliteaAnthropicModel {
            transport: self.transport.clone(),
            config: self.config.clone(),
            invocation,
            billing_project_id,
            token,
            execution_id,
            completion: completion.clone(),
            calls: AtomicU32::new(0),
        });
        Ok(BoundAnthropicFacade {
            model,
            completion: AnthropicCompletion { state: completion },
        })
    }
}

/// Inseparable native model and its exact completed text.
pub(crate) struct BoundAnthropicFacade {
    model: Arc<EliteaAnthropicModel>,
    completion: AnthropicCompletion,
}

impl BoundAnthropicFacade {
    /// The generation config this model's requests must carry.
    pub(super) fn admitted_config(&self) -> adk_rust::GenerateContentConfig {
        super::openai_compatible_facade::admitted_generation_config(&self.model.invocation)
    }

    pub(super) fn summary_model_with_output(&self, output_cap: Option<u32>) -> Arc<dyn Llm> {
        let source = self.model.clone();
        Arc::new(super::summary_model::SummaryModel::new(
            &self.model.invocation,
            output_cap,
            move |invocation| {
                Arc::new(EliteaAnthropicModel {
                    transport: source.transport.clone(),
                    config: source.config.clone(),
                    invocation,
                    billing_project_id: source.billing_project_id,
                    token: source.token.clone(),
                    execution_id: source.execution_id.clone(),
                    completion: Arc::new(Mutex::new(AnthropicCompletionState::default())),
                    calls: AtomicU32::new(0),
                })
            },
        ))
    }
}

impl BoundOrdinaryAgentModel for BoundAnthropicFacade {
    fn summarization_model(&self) -> Option<Arc<dyn Llm>> {
        Some(self.summary_model_with_output(None))
    }

    fn request_budget(&self) -> Option<Arc<dyn crate::agents::context_budget::ModelRequestBudget>> {
        self.model.invocation.context_budget.map(|_| {
            self.model.clone() as Arc<dyn crate::agents::context_budget::ModelRequestBudget>
        })
    }

    fn adk_model(&self) -> Arc<dyn Llm> {
        self.model.clone()
    }

    fn take_completed_text(self) -> Result<String, NativeAgentAssemblyError> {
        self.completion.take().map_err(anthropic_completion_error)
    }

    fn durable_completion(&self) -> Option<Arc<dyn DurableModelCompletion>> {
        Some(self.completion.state.clone())
    }
}

#[cfg(test)]
impl BoundAnthropicFacade {
    pub(super) async fn generate_for_test(
        &self,
        request: LlmRequest,
    ) -> Result<LlmResponseStream, AdkError> {
        self.model.generate_content(request, true).await
    }

    pub(super) fn take_completion_for_test(self) -> Result<String, ModelFacadeError> {
        self.completion.take()
    }
}

#[derive(Default)]
struct AnthropicCompletionState {
    value: Option<String>,
    output_limited: bool,
    consumed: bool,
}

struct AnthropicCompletion {
    state: Arc<Mutex<AnthropicCompletionState>>,
}

impl DurableModelCompletion for Mutex<AnthropicCompletionState> {
    fn discard_unaccepted(&self) -> adk_rust::Result<()> {
        let mut state = self.lock().map_err(|_| {
            anthropic_error(
                ErrorCategory::Internal,
                "completion_state",
                "the native Anthropic completion state is unavailable",
            )
        })?;
        if state.consumed {
            return Err(anthropic_error(
                ErrorCategory::Internal,
                "completion_state",
                "the native Anthropic completion state is unavailable",
            ));
        }
        state.value = None;
        state.output_limited = false;
        Ok(())
    }

    fn snapshot(&self) -> adk_rust::Result<Option<String>> {
        self.lock().map(|state| state.value.clone()).map_err(|_| {
            anthropic_error(
                ErrorCategory::Internal,
                "completion_state",
                "the native Anthropic completion state is unavailable",
            )
        })
    }
}

impl AnthropicCompletion {
    fn take(self) -> Result<String, ModelFacadeError> {
        let mut state = self
            .state
            .lock()
            .map_err(|_| ModelFacadeError::DependencyUnavailable)?;
        if state.consumed {
            return Err(ModelFacadeError::InvalidInvocation);
        }
        let value = state
            .value
            .take()
            .ok_or(ModelFacadeError::InvalidInvocation)?;
        state.consumed = true;
        Ok(value)
    }
}

fn anthropic_completion_error(error: ModelFacadeError) -> NativeAgentAssemblyError {
    let code = match error {
        ModelFacadeError::InvalidConfiguration => {
            NativeAgentAssemblyErrorCode::InvalidConfiguration
        }
        ModelFacadeError::InvalidInvocation | ModelFacadeError::InvalidClaimContext => {
            NativeAgentAssemblyErrorCode::InvalidResult
        }
        ModelFacadeError::ResourceExhausted => NativeAgentAssemblyErrorCode::ResourceExhausted,
        ModelFacadeError::DependencyUnavailable => {
            NativeAgentAssemblyErrorCode::DependencyUnavailable
        }
    };
    NativeAgentAssemblyError::new(code, "the native Anthropic completion is unavailable")
}

struct EliteaAnthropicModel {
    transport: Arc<dyn super::openai_compatible_facade::ModelGatewayTransport>,
    config: super::openai_compatible_facade::ModelGatewayConfig,
    invocation: ModelFacadeInvocation,
    billing_project_id: ProjectId,
    token: Zeroizing<String>,
    /// The execution this claim was redeemed for (issue 875), sent to the
    /// gateway as `X-Elitea-Execution-Id` for per-execution cost attribution.
    execution_id: String,
    completion: Arc<Mutex<AnthropicCompletionState>>,
    calls: AtomicU32,
}

impl crate::agents::context_budget::ModelRequestBudget for EliteaAnthropicModel {
    fn measure(
        &self,
        request: &LlmRequest,
    ) -> adk_rust::Result<crate::agents::context_budget::RequestContextUsage> {
        let budget =
            native_context_budget(&self.invocation)?.ok_or_else(invalid_anthropic_request)?;
        // ADR-0073: the size that is measured is the size that is sent.
        let prepared = super::tool_surface::prepare_fixed(request, &self.invocation);
        let encoded = encode_anthropic_body(&prepared.request, true, &prepared.invocation)?;
        budget.measure_provider_request(&encoded, self.config.max_request_bytes)
    }
}

#[async_trait]
impl Llm for EliteaAnthropicModel {
    fn name(&self) -> &str {
        &self.invocation.model_name
    }

    fn schema_adapter(&self) -> &dyn SchemaAdapter {
        static ADAPTER: AnthropicSchemaAdapter = AnthropicSchemaAdapter;
        &ADAPTER
    }

    async fn generate_content(
        &self,
        request: LlmRequest,
        stream: bool,
    ) -> Result<LlmResponseStream, AdkError> {
        // ADR-0058 E7.5 (#2685): each tool result's recorded step, for its
        // envelope header.
        let request = super::tool_envelope::with_step_refs(request, &self.execution_id);
        // #4229, #4087: the pictures as the provider is to read them.
        let request = super::tool_images::for_provider(request).await;
        let turn = self
            .calls
            .try_update(Ordering::AcqRel, Ordering::Acquire, |current| {
                (current < self.invocation.turn_limit()).then_some(current + 1)
            })
            .map(|current| current + 1)
            .map_err(|_| {
                super::model_text::not_sent(anthropic_error(
                    ErrorCategory::InvalidInput,
                    "turn_limit",
                    "the claim-scoped native Anthropic invocation exceeded its approved turn limit",
                ))
            })?;
        self.invocation.charge_run_cap_turn()?;
        let mut prepared = super::tool_surface::prepare_fixed(&request, &self.invocation);
        prepared.admitted = prepared
            .admitted
            .clone()
            .with_id_seed(&self.execution_id, prepared.request.contents.len());
        prepared.record(&self.invocation);
        let surface = prepared.surface();
        surface.record();
        let span = tracing::info_span!(
            "agent.model.request",
            model_adapter = "anthropic",
            model_name = %self.invocation.model_name,
            response_model = tracing::field::Empty,
            billing_project_id = %self.billing_project_id,
            turn,
            tool_count = surface.sent,
            tools_bound = surface.bound,
            tools_sent = surface.sent,
            tool_definition_bytes = surface.bytes,
            streaming = stream,
            step_limit_answer = super::openai_compatible_facade::tools_forbidden(&request),
            outcome = tracing::field::Empty,
            error_code = tracing::field::Empty,
            retryable = tracing::field::Empty,
        );
        let result: Result<LlmResponseStream, AdkError> = async {
            log_anthropic_request_started(&self.invocation.model_name, stream, turn, surface);
            let allowed_tools = prepared.admitted.clone();
            let response = self.send_once(&prepared, stream).await?;
            Ok(anthropic_response_stream(
                response,
                &self.invocation.model_name,
                AnthropicStreamLimits::of(&self.config),
                allowed_tools,
                self.completion.clone(),
                span.clone(),
            ))
        }
        .instrument(span.clone())
        .await;
        record_anthropic_request_outcome(&span, &result);
        // Issue #4114: an answer that does not parse names its model.
        crate::protocol::model_detail::named(
            result,
            &self.execution_id,
            &self.invocation.model_name,
        )
    }
}

impl EliteaAnthropicModel {
    /// Send the prepared request. When the provider answers that a thinking
    /// block is bound to a different conversation (the prefix of the history
    /// changed since the model wrote it, as when a run waited for an approval
    /// across an upgrade), send the same request once more without any
    /// thinking block: the provider documents that dropping all of them is
    /// accepted and costs only that reasoning. Nothing was streamed yet, and
    /// the turn and the run's caps were charged once, before the first send.
    async fn send_once(
        &self,
        prepared: &super::tool_surface::Prepared<'_>,
        stream: bool,
    ) -> Result<Response<Body>, AdkError> {
        let mut without_thinking_request: Option<LlmRequest> = None;
        loop {
            let request = without_thinking_request
                .as_ref()
                .unwrap_or(prepared.request.as_ref());
            let response = self.post_prepared(request, prepared, stream).await?;
            // #6732: name the refusing budget, as the OpenAI-compatible facade
            // does. validate_response_head alone reports every 402 unscoped.
            if response.status() == StatusCode::PAYMENT_REQUIRED
                && response.version() == Version::HTTP_2
            {
                return Err(budget_refusal(response, self.config.response_header_timeout).await);
            }
            if is_generic_rejection(response.status()) && response.version() == Version::HTTP_2 {
                let (status, bytes) =
                    read_rejection(response, self.config.response_header_timeout).await;
                if without_thinking_request.is_none()
                    && status == StatusCode::BAD_REQUEST.as_u16()
                    && is_thinking_prefix_mismatch(&bytes)
                {
                    tracing::warn!(
                        event = "model_thinking_dropped_and_retried",
                        "the provider refused the thinking of an earlier answer as bound to a different conversation; the request is sent once more without thinking blocks"
                    );
                    crate::metrics::global().model_thinking_retry();
                    let mut stripped = prepared.request.as_ref().clone();
                    stripped.contents = stripped
                        .contents
                        .iter()
                        .filter_map(|content| {
                            without_thinking(content).map(std::borrow::Cow::into_owned)
                        })
                        .collect();
                    without_thinking_request = Some(stripped);
                    continue;
                }
                return Err(rejection_error(status, &bytes));
            }
            validate_response_head(&response)?;
            return Ok(response);
        }
    }

    async fn post_prepared(
        &self,
        request: &LlmRequest,
        prepared: &super::tool_surface::Prepared<'_>,
        stream: bool,
    ) -> Result<Response<Body>, AdkError> {
        let body = build_anthropic_body(request, stream, &prepared.invocation, &self.config)?;
        let request = build_anthropic_request(
            body,
            self.billing_project_id,
            self.token.as_str(),
            self.execution_id.as_str(),
        )?;
        timeout(
            self.config.response_header_timeout,
            self.transport.post(request),
        )
        .await
        .map_err(|_| {
            anthropic_error(
                ErrorCategory::Timeout,
                "response_header_timeout",
                "the native Anthropic response header timed out",
            )
        })?
        .map_err(|_| {
            anthropic_error(
                ErrorCategory::Unavailable,
                "transport",
                "the native Anthropic transport is unavailable",
            )
        })
    }
}

/// The provider's refusal of a thinking block whose prefix changed. Only the
/// sentence the provider documents for matching is read, from the message of
/// the error body the gateway passes on (status and message are the
/// provider's, also for Bedrock and Vertex).
fn is_thinking_prefix_mismatch(body: &[u8]) -> bool {
    let Some(message) = super::openai_compatible_facade::rejection_detail(body) else {
        return false;
    };
    message.contains("The block is bound to a different conversation")
}

fn record_anthropic_request_outcome(
    span: &tracing::Span,
    result: &Result<LlmResponseStream, AdkError>,
) {
    match result {
        Ok(_) => {
            span.record("outcome", "stream_opened");
            span.in_scope(|| tracing::info!(event = "agent_model_stream_opened"));
        }
        Err(error) => {
            span.record("outcome", "failed");
            span.record("error_code", error.code);
            span.record("retryable", error.is_retryable());
            span.in_scope(|| {
                tracing::warn!(
                    event = "agent_model_request_failed",
                    error = %error,
                    error_code = error.code,
                    retryable = error.is_retryable(),
                );
            });
        }
    }
}

fn log_anthropic_request_started(
    model: &str,
    stream: bool,
    turn: u32,
    surface: super::tool_surface::ToolSurface,
) {
    tracing::info!(
        event = "agent_model_request_started",
        model,
        provider = "gateway",
        stream,
        turn,
        tool_count = surface.sent,
        tools_bound = surface.bound,
        tools_sent = surface.sent,
        tool_definition_bytes = surface.bytes,
        "Forwarding Anthropic messages completion request to gateway"
    );
}

/// The request body, or the refusal marked as raised before sending.
fn build_anthropic_body(
    request: &LlmRequest,
    stream: bool,
    invocation: &ModelFacadeInvocation,
    config: &super::openai_compatible_facade::ModelGatewayConfig,
) -> Result<Bytes, AdkError> {
    encode_checked_anthropic_body(request, stream, invocation, config)
        .map_err(super::model_text::not_sent)
}

fn encode_checked_anthropic_body(
    request: &LlmRequest,
    stream: bool,
    invocation: &ModelFacadeInvocation,
    config: &super::openai_compatible_facade::ModelGatewayConfig,
) -> Result<Bytes, AdkError> {
    let encoded = encode_anthropic_body(request, stream, invocation)?;
    if encoded.len() > config.max_request_bytes {
        return Err(anthropic_error(
            ErrorCategory::InvalidInput,
            "request_too_large",
            "the native Anthropic request exceeds its approved limit",
        ));
    }
    if let Some(budget) = native_context_budget(invocation)? {
        budget.check_provider_request(&encoded)?;
    }
    Ok(Bytes::from(encoded))
}

fn encode_anthropic_body(
    request: &LlmRequest,
    stream: bool,
    invocation: &ModelFacadeInvocation,
) -> Result<Vec<u8>, AdkError> {
    // #4229: a tool's image is sent as a picture after the tool results.
    let rendered = super::tool_images::rendered(request);
    let request: &LlmRequest = &rendered;
    let contents = validate_llm_request(request, stream, invocation)?;
    let generation = native_generation(invocation, invocation.step_thinking(request))?;
    // Thinking from an earlier turn is never replayed; within this turn's
    // tool loop a signed block goes back as a native thinking block, which
    // Anthropic requires before a tool result (issue 1603).
    let loop_start = current_loop_start(contents);
    let messages = contents
        .iter()
        .enumerate()
        // #3393: a context note goes in `system` below, not a message.
        .filter(|(_, content)| content.role != "system" && !is_context_note_only(content))
        .filter_map(|(index, content)| {
            if index < loop_start {
                without_thinking(content).map(|content| (index, content))
            } else if only_unsigned_thinking(content) {
                // Nothing in it can be sent: unsigned thinking is never
                // replayed (a step cut inside its thinking block).
                None
            } else {
                Some((index, std::borrow::Cow::Borrowed(content)))
            }
        })
        .map(|(index, content)| anthropic_message(&content, index + 1 == contents.len()))
        .collect::<Result<Vec<_>, _>>()?;
    // ADR-0050 decision 9b2 (#1610): the conversation is cached too, not
    // only the system prompt, so the next turn and an idle compaction read
    // it at the cached price.
    let mut messages = messages;
    mark_conversation_breakpoint(&mut messages);
    let mut params = MessageCreateParams::new_streaming(
        generation.max_tokens,
        messages,
        Model::Custom(invocation.model_name.clone()),
    );
    let mut system_blocks = Vec::new();
    // ADR-0043: the platform preamble comes before the agent's instructions.
    if let Some(preamble) = invocation
        .preamble
        .as_deref()
        .filter(|preamble| !preamble.is_empty())
    {
        system_blocks.push(TextBlock::new(preamble));
    }
    if !invocation.system_instruction.is_empty() {
        system_blocks.push(TextBlock::new(&invocation.system_instruction));
    }
    for content in contents {
        // #3393: the worker's own context notes (a left-out or renamed tool),
        // seeded as tool-role text that answers no tool call: the same
        // leading-instruction form as the OpenAI-compatible facade, whether
        // the note stands alone or shares a content with tool results.
        system_blocks.extend(context_note_texts(content).map(TextBlock::new));
        if content.role != "system" {
            continue;
        }
        for part in &content.parts {
            let Part::Text { text } = part else {
                return Err(invalid_anthropic_request());
            };
            system_blocks.push(TextBlock::new(text));
        }
    }
    if let Some(last) = system_blocks.last_mut() {
        *last = last
            .clone()
            .with_cache_control(CacheControlEphemeral::new());
        params.system = Some(SystemPrompt::from_blocks(system_blocks));
    }
    params.temperature = generation.temperature;
    params.thinking = generation.thinking;
    params.output_config = generation.output_config;
    // An output contract schema that does not meet the strict rules
    // (ADR-0043 decision 2) is not sent: the worker validates the answer.
    if let Some(schema) = request
        .config
        .as_ref()
        .and_then(|config| config.response_schema.as_ref())
        .filter(|schema| elitea_agent_runtime::output_contract::is_strict_compatible(schema))
    {
        let config = params.output_config.get_or_insert(OutputConfig {
            effort: None,
            format: None,
        });
        config.format = Some(OutputFormat::json_schema(schema.clone()));
    }
    params.tools = anthropic_tools(&request.tools)?;
    // #4929: the last permitted step of a run is an answer. The definitions
    // stay, because the history holds tool calls (and may hold thinking).
    if !request.tools.is_empty() && super::openai_compatible_facade::tools_forbidden(request) {
        params.tool_choice = Some(ToolChoice::none());
    }
    params.validate().map_err(|_| invalid_anthropic_request())?;
    let mut encoded = serde_json::to_vec(&params).map_err(|_| invalid_anthropic_request())?;
    if invocation.max_tokens.is_none()
        && let Some(budget) = native_context_budget(invocation)?
    {
        // Keep the thinking floor during measurement, even before compaction
        // has replaced an overfull input. Dispatch still checks that input.
        let cap = budget
            .auto_output_limit(&encoded)?
            .max(budget.output_reservation);
        if cap < params.max_tokens {
            // Only this scalar changes. Its lower bound already includes the
            // validated thinking budget; do not revalidate all message text.
            params.max_tokens = cap;
            encoded.clear();
            serde_json::to_writer(&mut encoded, &params)
                .map_err(|_| invalid_anthropic_request())?;
        }
    }
    Ok(encoded)
}

/// The Anthropic media type for one of the four image types this runtime
/// renders, or `None` for anything else. Kept next to the block construction
/// because the mapping IS the contract: a media type with no arm here is a
/// part this gateway refuses rather than one it guesses at.
fn anthropic_image_media_type(mime_type: &str) -> Option<ImageMediaType> {
    match mime_type {
        "image/png" => Some(ImageMediaType::Png),
        "image/jpeg" => Some(ImageMediaType::Jpeg),
        "image/gif" => Some(ImageMediaType::Gif),
        "image/webp" => Some(ImageMediaType::Webp),
        _ => None,
    }
}

/// The request body this facade sends for `request` (#4229 wire tests).
#[cfg(test)]
pub(super) fn test_encoded_anthropic_body(
    request: &LlmRequest,
    invocation: &ModelFacadeInvocation,
) -> serde_json::Value {
    let encoded = encode_anthropic_body(request, true, invocation).expect("encode the body");
    serde_json::from_slice(&encoded).expect("the body is JSON")
}

#[cfg(test)]
pub(super) fn anthropic_message_for_test(
    content: &Content,
    is_last: bool,
) -> Result<MessageParam, AdkError> {
    anthropic_message(content, is_last)
}

/// Put an ephemeral prompt-cache breakpoint on the last block of the last
/// message that can carry one (text, image, tool use, tool result), so the
/// whole conversation up to it is cached with the system prompt (Anthropic
/// allows four breakpoints; this is the second). A message whose last block
/// is thinking is skipped for the one before it. A string message becomes
/// one text block.
fn mark_conversation_breakpoint(messages: &mut [MessageParam]) {
    for message in messages.iter_mut().rev() {
        if let adk_anthropic::MessageParamContent::String(text) = &message.content {
            let block = TextBlock::new(text).with_cache_control(CacheControlEphemeral::new());
            message.content =
                adk_anthropic::MessageParamContent::Array(vec![ContentBlock::Text(block)]);
            return;
        }
        let adk_anthropic::MessageParamContent::Array(blocks) = &mut message.content else {
            continue;
        };
        if let Some(block) = blocks.last_mut() {
            let marked = match block {
                ContentBlock::Text(text) => {
                    text.cache_control = Some(CacheControlEphemeral::new());
                    true
                }
                ContentBlock::Image(image) => {
                    image.cache_control = Some(CacheControlEphemeral::new());
                    true
                }
                ContentBlock::ToolUse(tool) => {
                    tool.cache_control = Some(CacheControlEphemeral::new());
                    true
                }
                ContentBlock::ToolResult(result) => {
                    result.cache_control = Some(CacheControlEphemeral::new());
                    true
                }
                _ => false,
            };
            if marked {
                return;
            }
        }
    }
}

fn anthropic_message(content: &Content, is_last: bool) -> Result<MessageParam, AdkError> {
    let role = match content.role.as_str() {
        "user" | "function" | "tool" => MessageRole::User,
        "model" | "assistant" => MessageRole::Assistant,
        _ => return Err(invalid_anthropic_request()),
    };
    // #3393: a tool-role text part is a context note, sent in `system`.
    let tool_role = matches!(content.role.as_str(), "function" | "tool");
    if is_last
        && !tool_role
        && let [Part::Text { text }] = content.parts.as_slice()
    {
        return Ok(MessageParam::new_with_string(text.clone(), role));
    }
    let parts = signed_thinking_blocks(&content.parts);
    let blocks = parts
        .into_iter()
        .filter_map(|part| match part {
            AnthropicPart::Thinking {
                thinking,
                signature,
            } => Some(Ok(ContentBlock::Thinking(ThinkingBlock::new(
                thinking, signature,
            )))),
            // Unsigned thinking cannot be replayed as thinking, and replaying
            // it as text would put the model's private reasoning into its
            // visible answer (issue 1603).
            AnthropicPart::UnsignedThinking => None,
            AnthropicPart::Other(Part::Text { .. }) if tool_role => None,
            AnthropicPart::Other(part) => Some(anthropic_block(part)),
        })
        .collect::<Result<Vec<_>, _>>()?;
    if blocks.is_empty() {
        return Err(invalid_anthropic_request());
    }
    Ok(MessageParam::new_with_blocks(blocks, role))
}

fn only_unsigned_thinking(content: &Content) -> bool {
    content.parts.iter().all(|part| {
        matches!(
            part,
            Part::Thinking {
                signature: None,
                ..
            }
        )
    })
}

/// One content part as the Anthropic encoder sees it: a run of thinking
/// fragments that ends in its signature is one signed block.
enum AnthropicPart<'a> {
    Thinking {
        thinking: String,
        signature: &'a str,
    },
    UnsignedThinking,
    Other(&'a Part),
}

/// Fold each run of adjacent thinking parts into one block. The facade
/// streams a block's text as unsigned deltas and then its signature as one
/// more thinking part (`thinking_signature`), so a run that ends in a signed
/// part is exactly one provider block. A run with no signature (another
/// provider's reasoning, or a stream cut before the signature) is unsigned.
fn signed_thinking_blocks(parts: &[Part]) -> Vec<AnthropicPart<'_>> {
    let mut folded = Vec::with_capacity(parts.len());
    let mut run = String::new();
    let mut in_run = false;
    for part in parts {
        if let Part::Thinking {
            thinking,
            signature,
        } = part
        {
            in_run = true;
            run.push_str(thinking);
            if let Some(signature) = signature.as_deref() {
                folded.push(AnthropicPart::Thinking {
                    thinking: std::mem::take(&mut run),
                    signature,
                });
                in_run = false;
            }
            continue;
        }
        if std::mem::take(&mut in_run) {
            run.clear();
            folded.push(AnthropicPart::UnsignedThinking);
        }
        folded.push(AnthropicPart::Other(part));
    }
    if in_run {
        folded.push(AnthropicPart::UnsignedThinking);
    }
    folded
}

fn anthropic_block(part: &Part) -> Result<ContentBlock, AdkError> {
    match part {
        Part::Text { text } => Ok(ContentBlock::Text(TextBlock::new(text))),
        // #981: an attached image, decoded from its `image_url` chunk by
        // `agents/attachments.rs`. Anthropic takes RAW base64 plus a media
        // type — not a data URL — so the bytes are re-encoded here rather
        // than a URL being carried through; `ImageMediaType` is the same
        // four types that module renders, which is why the mapping is
        // total and an unknown one still falls through to the refusal
        // below.
        Part::InlineData {
            mime_type, data, ..
        } if anthropic_image_media_type(mime_type).is_some() && !data.is_empty() => {
            let media_type =
                anthropic_image_media_type(mime_type).ok_or_else(invalid_anthropic_request)?;
            Ok(ContentBlock::Image(ImageBlock::new_with_base64(
                Base64ImageSource::new(BASE64_STANDARD.encode(data), media_type),
            )))
        }
        Part::FunctionCall {
            name,
            args,
            id: Some(id),
            ..
        } => Ok(ContentBlock::ToolUse(ToolUseBlock::new(
            id,
            name,
            args.clone(),
        ))),
        Part::FunctionResponse {
            function_response,
            id: Some(id),
            annotations,
        } => {
            let result = serde_json::to_string(&function_response.response)
                .map_err(|_| invalid_anthropic_request())?;
            // ADR-0043 decision 4: tool content is data; ADR-0058 E7.5: the
            // header names the result's recorded step.
            let result = super::tool_envelope::tool_result_envelope(
                &function_response.name,
                &result,
                annotations.as_ref(),
            );
            Ok(ContentBlock::ToolResult(ToolResultBlock {
                tool_use_id: id.clone(),
                cache_control: None,
                content: Some(ToolResultBlockContent::String(result)),
                is_error: None,
            }))
        }
        _ => Err(invalid_anthropic_request()),
    }
}

pub(super) fn anthropic_tools(
    declarations: &std::collections::HashMap<String, serde_json::Value>,
) -> Result<Option<Vec<ToolUnionParam>>, AdkError> {
    if declarations.is_empty() {
        return Ok(None);
    }
    if declarations.len() > MAX_ANTHROPIC_TOOLS {
        return Err(invalid_anthropic_request());
    }
    let mut names = declarations.keys().collect::<Vec<_>>();
    names.sort_unstable();
    names
        .into_iter()
        .map(|name| {
            let declaration = declarations
                .get(name)
                .and_then(serde_json::Value::as_object)
                .ok_or_else(invalid_anthropic_request)?;
            let schema = normalize_tool_schema(
                declaration
                    .get("parameters")
                    .unwrap_or(&serde_json::Value::Null),
                SchemaProfile::Anthropic,
            );
            let mut tool = ToolParam::new(name.clone(), schema);
            if let Some(description) = declaration
                .get("description")
                .and_then(serde_json::Value::as_str)
            {
                tool = tool.with_description(description.to_owned());
            }
            Ok(ToolUnionParam::CustomTool(tool))
        })
        .collect::<Result<Vec<_>, _>>()
        .map(Some)
}

struct NativeGeneration {
    max_tokens: u32,
    temperature: Option<f32>,
    thinking: Option<ThinkingConfig>,
    output_config: Option<OutputConfig>,
}

/// Reserve the complete native output, including legacy reasoning padding.
/// Measurement and dispatch use this same calculation before any network call.
fn native_context_budget(
    invocation: &ModelFacadeInvocation,
) -> Result<Option<RequestContextBudget>, AdkError> {
    invocation
        .context_budget
        .map(|budget| {
            // The reservation is for the most a request of this
            // invocation can think: an `auto` step that thinks.
            let generation = native_generation(invocation, reserved_step(invocation))?;
            let output = if invocation.max_tokens.is_none() {
                match generation.thinking {
                    Some(ThinkingConfig::Enabled { budget_tokens, .. }) => budget
                        .output_reservation
                        .max(budget_tokens.saturating_add(1)),
                    _ => budget.output_reservation,
                }
            } else {
                generation.max_tokens
            };
            let mut resolved = budget
                .for_model(budget.limits, Some(output))
                .map_err(|_| invalid_output_budget())?;
            resolved.auto_output = invocation.max_tokens.is_none();
            Ok(resolved)
        })
        .transpose()
}

fn invalid_output_budget() -> AdkError {
    AdkError::new(
        ErrorComponent::Model,
        ErrorCategory::InvalidInput,
        "context_budget_exceeded",
        "The configured output and reasoning allowance cannot fit the model context limits.",
    )
}

/// The thinking the context reservation is made for: the explicit
/// setting, or `auto` on a step that thinks.
fn reserved_step(invocation: &ModelFacadeInvocation) -> Option<StepThinking> {
    invocation
        .reasoning_effort
        .map(|effort| effort.thinking().single_call())
}

/// The generation controls of one request whose thinking is `step` (the
/// native form of the ADR-0038 table in `elitea_llm_wire::thinking`).
fn native_generation(
    invocation: &ModelFacadeInvocation,
    step: Option<StepThinking>,
) -> Result<NativeGeneration, AdkError> {
    let max_tokens = invocation
        .max_tokens
        .or_else(|| {
            invocation
                .context_budget
                .map(|budget| budget.limits.max_output_tokens)
        })
        .ok_or_else(invalid_anthropic_request)?;
    if rejects_explicit_sampling(&invocation.model_name) && invocation.temperature.is_some() {
        return Err(anthropic_error(
            ErrorCategory::InvalidInput,
            "sampling_unsupported",
            "the native Anthropic model does not accept explicit sampling controls",
        ));
    }
    let form = step.map_or(AnthropicThinking::Omitted, |step| {
        anthropic_form(
            invocation.reasoning_control(true),
            step,
            anthropic_adaptive(&invocation.model_name),
        )
    });
    let budget = match form {
        AnthropicThinking::Omitted => {
            return Ok(NativeGeneration {
                max_tokens,
                temperature: invocation.temperature,
                thinking: None,
                output_config: None,
            });
        }
        AnthropicThinking::Adaptive(level) => {
            return Ok(NativeGeneration {
                max_tokens,
                temperature: None,
                thinking: Some(ThinkingConfig::Adaptive {
                    display: Some(ThinkingDisplay::Summarized),
                }),
                output_config: Some(OutputConfig::with_effort(anthropic_effort(level))),
            });
        }
        AnthropicThinking::Budget(budget) => budget,
    };
    // The authoritative model maximum already includes all output. Main also
    // resolves Auto to that value, so adding reasoning would exceed the maximum.
    let uses_model_maximum = invocation.context_budget.is_some_and(|context| {
        !context.limits.max_output_fallback && max_tokens == context.limits.max_output_tokens
    });
    let (max_tokens, budget) = if uses_model_maximum {
        let clamped_budget = if invocation.max_tokens.is_none() && max_tokens > 1_024 {
            budget.min(max_tokens - 1)
        } else {
            budget
        };
        (max_tokens, clamped_budget)
    } else {
        let total = max_tokens
            .checked_add(budget)
            .filter(|value| i32::try_from(*value).is_ok())
            .ok_or_else(invalid_anthropic_request)?;
        (total, budget)
    };
    if budget >= max_tokens {
        return Err(invalid_output_budget());
    }
    Ok(NativeGeneration {
        max_tokens,
        temperature: Some(1.0),
        thinking: Some(ThinkingConfig::Enabled {
            budget_tokens: budget,
            display: None,
        }),
        output_config: None,
    })
}

const fn anthropic_effort(level: Level) -> EffortLevel {
    match level {
        Level::Low => EffortLevel::Low,
        Level::Medium => EffortLevel::Medium,
        Level::High => EffortLevel::High,
        Level::XHigh => EffortLevel::XHigh,
        Level::Max => EffortLevel::Max,
    }
}

fn rejects_explicit_sampling(model_name: &str) -> bool {
    let name = model_name.to_ascii_lowercase();
    [
        "fable-5",
        "fable_5",
        "mythos-5",
        "mythos_5",
        "mythos-preview",
        "mythos_preview",
        "opus-4-7",
        "opus_4_7",
        "opus-4.7",
        "opus-4-8",
        "opus_4_8",
        "opus-4.8",
        "opus-5",
        "opus_5",
        "sonnet-5",
        "sonnet_5",
    ]
    .iter()
    .any(|pattern| name.contains(pattern))
}

/// The HTTP request, or the refusal marked as raised before sending.
fn build_anthropic_request(
    body: Bytes,
    billing_project_id: ProjectId,
    token: &str,
    execution_id: &str,
) -> Result<Request<Body>, AdkError> {
    build_unmarked_anthropic_request(body, billing_project_id, token, execution_id)
        .map_err(super::model_text::not_sent)
}

fn build_unmarked_anthropic_request(
    body: Bytes,
    billing_project_id: ProjectId,
    token: &str,
    execution_id: &str,
) -> Result<Request<Body>, AdkError> {
    let body_length = body.len();
    let mut request = Request::builder()
        .method(Method::POST)
        .uri(ANTHROPIC_ROUTE)
        .version(Version::HTTP_2)
        .body(Body::new(Full::new(body)))
        .map_err(|_| invalid_anthropic_request())?;
    let headers = request.headers_mut();
    headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
    headers.insert(ACCEPT, HeaderValue::from_static("text/event-stream"));
    headers.insert(ANTHROPIC_VERSION, HeaderValue::from_static("2023-06-01"));
    headers.insert(
        ANTHROPIC_BETA,
        HeaderValue::from_static("prompt-caching-2024-07-31"),
    );
    headers.insert(
        CONTENT_LENGTH,
        HeaderValue::from_str(&body_length.to_string()).map_err(|_| invalid_anthropic_request())?,
    );
    headers.insert(
        PROJECT_SELECTOR,
        HeaderValue::from_str(&billing_project_id.to_string())
            .map_err(|_| invalid_anthropic_request())?,
    );
    headers.insert(
        EXECUTION_ID_HEADER,
        HeaderValue::from_str(execution_id).map_err(|_| invalid_anthropic_request())?,
    );
    let mut bearer = Zeroizing::new(String::with_capacity(BEARER_PREFIX.len() + token.len()));
    bearer.push_str(BEARER_PREFIX);
    bearer.push_str(token);
    let mut authorization =
        HeaderValue::from_str(bearer.as_str()).map_err(|_| invalid_anthropic_request())?;
    authorization.set_sensitive(true);
    headers.insert(AUTHORIZATION, authorization);
    let mut api_key = HeaderValue::from_str(token).map_err(|_| invalid_anthropic_request())?;
    api_key.set_sensitive(true);
    headers.insert(X_API_KEY, api_key);
    Ok(request)
}

#[derive(Debug, Eq, PartialEq)]
enum ActiveBlock {
    Text,
    Thinking {
        signature: String,
    },
    ToolUse {
        id: String,
        name: String,
        arguments: String,
    },
    /// A tool use outside the admitted toolset after output streamed (issue
    /// 3050): its input is read and discarded, and it is never emitted.
    Dropped {
        arguments: usize,
    },
}

#[allow(
    clippy::struct_excessive_bools,
    reason = "independent flags of one stream: started, stopped, tool turn, output emitted, text emitted"
)]
struct AnthropicStreamState {
    expected_model: String,
    /// The model request's span: the provider's own model id is recorded
    /// on it when it differs from the requested name (#4114).
    span: tracing::Span,
    started: bool,
    next_block: usize,
    active: Option<(usize, ActiveBlock)>,
    input_tokens: i32,
    cache_read_tokens: Option<i32>,
    cache_creation_tokens: Option<i32>,
    allowed_tools: super::tool_surface::AdmittedTools,
    tool_calls: Vec<Part>,
    tool_turn: bool,
    terminal: Option<Box<LlmResponse>>,
    stopped: bool,
    /// Text or reasoning of this model call already left the facade.
    emitted: bool,
    /// Answer text (not only reasoning) of this model call already left it.
    text_emitted: bool,
    /// The first tool use dropped as outside the admitted toolset.
    dropped: Option<String>,
}

impl AnthropicStreamState {
    fn new(expected_model: &str, allowed_tools: super::tool_surface::AdmittedTools) -> Self {
        Self {
            expected_model: expected_model.to_owned(),
            span: tracing::Span::none(),
            started: false,
            next_block: 0,
            active: None,
            input_tokens: 0,
            cache_read_tokens: None,
            cache_creation_tokens: None,
            allowed_tools,
            tool_calls: Vec::new(),
            tool_turn: false,
            terminal: None,
            stopped: false,
            emitted: false,
            text_emitted: false,
            dropped: None,
        }
    }

    fn on_span(mut self, span: tracing::Span) -> Self {
        self.span = span;
        self
    }

    /// #4114: behind the gateway the model id a provider returns is often an
    /// alias of the requested name (the provider's real id, a date-suffixed
    /// id). It is not a malformed stream: the id is recorded on the request's
    /// span and logged at debug, and the stream is read as usual.
    fn note_returned_model(&self, returned: &str) {
        if returned == self.expected_model {
            return;
        }
        let Some(returned) = crate::protocol::model_detail::bounded(returned) else {
            return;
        };
        self.span.record("response_model", returned.as_str());
        tracing::debug!(
            event = "model_response_alias",
            requested_model = %self.expected_model,
            response_model = %returned,
            "the provider answered under another model id"
        );
    }

    fn apply(&mut self, event: MessageStreamEvent) -> Result<Option<LlmResponse>, AdkError> {
        if self.stopped {
            return Err(invalid_anthropic_stream());
        }
        match event {
            MessageStreamEvent::MessageStart(event) => self.start_message(event),
            MessageStreamEvent::ContentBlockStart(event) => self.start_block(event),
            MessageStreamEvent::ContentBlockDelta(event) => self.apply_delta(event),
            MessageStreamEvent::ContentBlockStop(event) => self.stop_block(event),
            MessageStreamEvent::MessageDelta(event) => self.apply_message_delta(&event),
            MessageStreamEvent::MessageStop(_) => self.stop_message(),
            MessageStreamEvent::Ping if self.started => Ok(None),
            MessageStreamEvent::Ping => Err(invalid_anthropic_stream()),
            MessageStreamEvent::ToolInputStart { .. }
            | MessageStreamEvent::ToolInputDelta { .. }
            | MessageStreamEvent::CompactionEvent(_) => Err(unsupported_anthropic_output()),
            MessageStreamEvent::StreamError { .. } => Err(anthropic_error(
                ErrorCategory::Unavailable,
                "provider_error",
                "the native Anthropic provider reported an error",
            )),
        }
    }

    fn start_message(&mut self, event: MessageStartEvent) -> Result<Option<LlmResponse>, AdkError> {
        let message = event.message;
        if self.started
            || message.role != MessageRole::Assistant
            || message.r#type != "message"
            || !message.content.is_empty()
            || message.stop_reason.is_some()
            || message.stop_sequence.is_some()
            || message.usage.input_tokens < 0
            || message.usage.output_tokens < 0
            || message
                .usage
                .cache_creation_input_tokens
                .is_some_and(|value| value < 0)
            || message
                .usage
                .cache_read_input_tokens
                .is_some_and(|value| value < 0)
        {
            return Err(invalid_anthropic_stream());
        }
        self.note_returned_model(&message.model.to_string());
        self.started = true;
        self.input_tokens = message.usage.input_tokens;
        self.cache_read_tokens = message.usage.cache_read_input_tokens;
        self.cache_creation_tokens = message.usage.cache_creation_input_tokens;
        Ok(None)
    }

    fn start_block(
        &mut self,
        event: ContentBlockStartEvent,
    ) -> Result<Option<LlmResponse>, AdkError> {
        self.require_content_phase(event.index)?;
        let mut content_block = event.content_block;
        if let ContentBlock::ToolUse(tool) = &mut content_block {
            tool.name = self
                .allowed_tools
                .salvage_name(std::mem::take(&mut tool.name));
        }
        let block = match content_block {
            ContentBlock::Text(text)
                if text.text.is_empty() && text.citations.as_ref().is_none_or(Vec::is_empty) =>
            {
                ActiveBlock::Text
            }
            ContentBlock::Thinking(thinking)
                if thinking.thinking.is_empty() && thinking.signature.is_empty() =>
            {
                ActiveBlock::Thinking {
                    signature: String::new(),
                }
            }
            ContentBlock::Text(_) | ContentBlock::Thinking(_) => {
                return Err(invalid_anthropic_stream());
            }
            ContentBlock::ToolUse(tool)
                if valid_tool_call_id(&tool.id)
                    && valid_tool_name(&tool.name)
                    && !self.allowed_tools.contains(&tool.name) =>
            {
                tracing::warn!(
                    event = if self.emitted { "model_tool_not_admitted_dropped" } else { "model_tool_not_admitted" },
                    tool_name = %super::model_facade::noted_tool_name(&tool.name),
                    "a model tool use outside the admitted toolset"
                );
                super::model_facade::signal_undeclared_call(&tool.name);
                // Issue 3050: after output streamed the replay layer cannot
                // repair the call by asking again, so it is dropped (see the
                // OpenAI-compatible facade's `finish_tool_calls`).
                if self.emitted {
                    self.dropped.get_or_insert(tool.name);
                    self.active = Some((event.index, ActiveBlock::Dropped { arguments: 0 }));
                    return Ok(None);
                }
                return Err(model_error(
                    ErrorCategory::Unsupported,
                    super::model_facade::TOOL_NOT_ADMITTED_CODE,
                    "the model requested a tool outside the admitted toolset",
                ));
            }
            ContentBlock::ToolUse(tool)
                if valid_tool_call_id(&tool.id)
                    && valid_tool_name(&tool.name)
                    && self.allowed_tools.contains(&tool.name)
                    && tool
                        .input
                        .as_object()
                        .is_some_and(serde_json::Map::is_empty)
                    && tool.cache_control.is_none()
                    && self.tool_calls.len() < MAX_TOOL_CALLS_PER_TURN =>
            {
                ActiveBlock::ToolUse {
                    id: tool.id,
                    name: tool.name,
                    arguments: String::new(),
                }
            }
            _ => return Err(unsupported_anthropic_output()),
        };
        self.active = Some((event.index, block));
        Ok(None)
    }

    fn apply_delta(
        &mut self,
        event: ContentBlockDeltaEvent,
    ) -> Result<Option<LlmResponse>, AdkError> {
        let Some((index, block)) = self.active.as_mut() else {
            return Err(invalid_anthropic_stream());
        };
        if event.index != *index {
            return Err(invalid_anthropic_stream());
        }
        match (block, event.delta) {
            (ActiveBlock::Text, ContentBlockDelta::TextDelta(delta)) => {
                let partial = partial_text(delta.text);
                self.emitted |= partial.is_some();
                self.text_emitted |= partial.is_some();
                Ok(partial)
            }
            (ActiveBlock::Thinking { .. }, ContentBlockDelta::ThinkingDelta(delta)) => {
                let partial = partial_thinking(delta.thinking);
                self.emitted |= partial.is_some();
                Ok(partial)
            }
            (ActiveBlock::Dropped { arguments }, ContentBlockDelta::InputJsonDelta(delta)) => {
                *arguments = arguments.saturating_add(delta.partial_json.len());
                if *arguments > MAX_TOOL_ARGUMENT_BYTES {
                    return Err(anthropic_output_too_large());
                }
                Ok(None)
            }
            // Issue 1603: the signature is what lets this block go back to
            // Anthropic as thinking within the tool loop. It is sent as the
            // block's last part when the block stops.
            (ActiveBlock::Thinking { signature }, ContentBlockDelta::SignatureDelta(delta)) => {
                if signature.len().saturating_add(delta.signature.len())
                    > super::openai_compatible_facade::MAX_THINKING_SIGNATURE_BYTES
                {
                    return Err(anthropic_output_too_large());
                }
                signature.push_str(&delta.signature);
                Ok(None)
            }
            (ActiveBlock::ToolUse { arguments, .. }, ContentBlockDelta::InputJsonDelta(delta)) => {
                if arguments.len().saturating_add(delta.partial_json.len())
                    > MAX_TOOL_ARGUMENT_BYTES
                {
                    return Err(anthropic_output_too_large());
                }
                arguments.push_str(&delta.partial_json);
                Ok(None)
            }
            (_, ContentBlockDelta::CitationsDelta(_)) => Err(unsupported_anthropic_citations()),
            _ => Err(unsupported_anthropic_output()),
        }
    }

    fn stop_block(
        &mut self,
        event: ContentBlockStopEvent,
    ) -> Result<Option<LlmResponse>, AdkError> {
        if self.active.as_ref().map(|(index, _)| *index) != Some(event.index) {
            return Err(invalid_anthropic_stream());
        }
        let active = self.active.take().ok_or_else(invalid_anthropic_stream)?;
        let signed = match &active {
            (_, ActiveBlock::Thinking { signature }) if !signature.is_empty() => {
                Some(thinking_signature(signature.clone()))
            }
            _ => None,
        };
        if let (
            _,
            ActiveBlock::ToolUse {
                id,
                name,
                arguments,
            },
        ) = active
        {
            if self.tool_calls.iter().any(
                |part| matches!(part, Part::FunctionCall { id: Some(existing), .. } if existing == &id),
            ) {
                return Err(invalid_anthropic_tool_call());
            }
            let args = if arguments.trim().is_empty() {
                serde_json::Value::Object(serde_json::Map::new())
            } else {
                serde_json::from_str(&arguments).map_err(|_| invalid_anthropic_tool_call())?
            };
            if !args.is_object() {
                return Err(invalid_anthropic_tool_call());
            }
            // ADR-0073: a valid `call_tool` is the call of the tool it names.
            // The id is checked above and kept.
            let (name, args) = self.allowed_tools.read_call(&id, name, args);
            self.tool_calls.push(Part::FunctionCall {
                name,
                args,
                id: Some(id),
                thought_signature: None,
            });
        }
        self.next_block = self
            .next_block
            .checked_add(1)
            .ok_or_else(invalid_anthropic_stream)?;
        Ok(signed)
    }

    fn apply_message_delta(
        &mut self,
        event: &MessageDeltaEvent,
    ) -> Result<Option<LlmResponse>, AdkError> {
        if !self.started || self.active.is_some() || self.terminal.is_some() {
            return Err(invalid_anthropic_stream());
        }
        let stop = event
            .delta
            .stop_reason
            .ok_or_else(invalid_anthropic_stream)?;
        if event.usage.output_tokens < 0
            || event.usage.input_tokens.is_some_and(|value| value < 0)
            || event
                .usage
                .cache_creation_input_tokens
                .is_some_and(|value| value < 0)
            || event
                .usage
                .cache_read_input_tokens
                .is_some_and(|value| value < 0)
            || event.usage.server_tool_use.is_some()
        {
            return Err(invalid_anthropic_stream());
        }
        let (finish_reason, mut tool_turn) = finish_reason(stop)?;
        // Issue 3050: every tool use was dropped as outside the admitted
        // toolset after the answer streamed. The turn ends on that answer and
        // a note naming the tool.
        let note = if tool_turn && self.tool_calls.is_empty() {
            self.dropped
                .as_deref()
                .map(|name| super::model_facade::unadmitted_tool_note(name, self.text_emitted))
        } else {
            None
        };
        if note.is_some() {
            tool_turn = false;
        }
        if tool_turn == self.tool_calls.is_empty() {
            return Err(invalid_anthropic_stream());
        }
        let cache_read = event
            .usage
            .cache_read_input_tokens
            .or(self.cache_read_tokens);
        let cache_creation = event
            .usage
            .cache_creation_input_tokens
            .or(self.cache_creation_tokens);
        // Anthropic reports uncached input separately. Normalize to the whole
        // prompt, matching the compatible transport and ADK's prompt contract.
        let input_tokens = event
            .usage
            .input_tokens
            .unwrap_or(self.input_tokens)
            .checked_add(cache_read.unwrap_or(0))
            .and_then(|value| value.checked_add(cache_creation.unwrap_or(0)))
            .ok_or_else(invalid_anthropic_stream)?;
        let usage = UsageMetadata {
            prompt_token_count: input_tokens,
            candidates_token_count: event.usage.output_tokens,
            total_token_count: input_tokens
                .checked_add(event.usage.output_tokens)
                .ok_or_else(invalid_anthropic_stream)?,
            cache_read_input_token_count: event
                .usage
                .cache_read_input_tokens
                .or(self.cache_read_tokens),
            cache_creation_input_token_count: event
                .usage
                .cache_creation_input_tokens
                .or(self.cache_creation_tokens),
            ..UsageMetadata::default()
        };
        self.tool_turn = tool_turn;
        let content = if tool_turn {
            Some(Content {
                role: "model".to_owned(),
                parts: std::mem::take(&mut self.tool_calls),
            })
        } else {
            note.map(|text| Content {
                role: "model".to_owned(),
                parts: vec![Part::Text { text }],
            })
        };
        self.terminal = Some(Box::new(LlmResponse {
            content,
            usage_metadata: Some(usage),
            finish_reason: Some(finish_reason),
            partial: false,
            // Tool use keeps the ADK turn open until the tool result and the
            // subsequent model response complete it.
            turn_complete: !tool_turn,
            ..LlmResponse::default()
        }));
        Ok(None)
    }

    fn stop_message(&mut self) -> Result<Option<LlmResponse>, AdkError> {
        if !self.started || self.active.is_some() || self.terminal.is_none() {
            return Err(invalid_anthropic_stream());
        }
        self.stopped = true;
        Ok(None)
    }

    fn require_content_phase(&self, index: usize) -> Result<(), AdkError> {
        if !self.started
            || self.active.is_some()
            || self.terminal.is_some()
            || index != self.next_block
        {
            return Err(invalid_anthropic_stream());
        }
        Ok(())
    }

    fn finish(mut self) -> Result<(LlmResponse, bool), AdkError> {
        if !self.stopped || self.active.is_some() {
            return Err(incomplete_anthropic_stream());
        }
        self.terminal
            .take()
            .map(|terminal| *terminal)
            .map(|terminal| (terminal, !self.tool_turn))
            .ok_or_else(incomplete_anthropic_stream)
    }
}

#[derive(Clone, Copy)]
struct AnthropicStreamLimits {
    idle_timeout: std::time::Duration,
    max_event_bytes: usize,
    max_stream_bytes: usize,
    max_events: usize,
}

impl AnthropicStreamLimits {
    fn of(config: &super::openai_compatible_facade::ModelGatewayConfig) -> Self {
        Self {
            idle_timeout: config.stream_idle_timeout,
            max_event_bytes: config.max_sse_event_bytes,
            max_stream_bytes: config.max_stream_bytes,
            max_events: config.max_sse_events,
        }
    }
}

fn anthropic_response_stream(
    mut response: http::Response<Body>,
    expected_model: &str,
    limits: AnthropicStreamLimits,
    allowed_tools: super::tool_surface::AdmittedTools,
    completion: Arc<Mutex<AnthropicCompletionState>>,
    span: tracing::Span,
) -> LlmResponseStream {
    let expected_model = expected_model.to_owned();
    Box::pin(try_stream! {
        let mut parser = gateway_sse_splitter(
            limits.max_event_bytes,
            limits.max_stream_bytes,
            limits.max_events,
            false,
        );
        let mut hold = super::text_call::TextHold::new(allowed_tools.offers_call_tool());
        let correcting = allowed_tools.clone();
        let mut state = AnthropicStreamState::new(&expected_model, allowed_tools).on_span(span);
        let mut accumulated = String::new();
        let mut semantic_bytes = 0_usize;
        loop {
            let chunk = next_response_chunk(&mut response, limits.idle_timeout).await?;
            let input_finished = chunk.is_none();
            if let Some(chunk) = chunk {
                parser.push(&chunk).map_err(sse_error)?;
            } else {
                parser.finish();
            }
            while let Some(event) = parser.next_event().map_err(sse_error)? {
                let event = parse_anthropic_event(event)?;
                if let Some(response) = state.apply(event)? {
                    record_anthropic_response(&response, &mut accumulated, &mut semantic_bytes)?;
                    if let Some(response) = held_back(&mut hold, response) {
                        yield response;
                    }
                }
            }
            if input_finished {
                break;
            }
        }
        let (mut terminal, mut completed_turn) = state.finish()?;
        if hold.holding() {
            let whole = completed_turn
                && terminal.content.is_none()
                && terminal.finish_reason == Some(FinishReason::Stop);
            match whole.then(|| correcting.correction_for(hold.text())).flatten() {
                Some(call) => {
                    // A call written as text: no answer, a refused call.
                    hold.take();
                    accumulated.clear();
                    terminal.content = Some(Content { role: "model".to_owned(), parts: vec![call] });
                    terminal.turn_complete = false;
                    completed_turn = false;
                }
                None => {
                    if let Some(response) = partial_text(hold.take()) {
                        yield response;
                    }
                }
            }
        }
        if completed_turn {
            // A completed turn's terminal carries text only when it is the
            // note of dropped tool uses (issue 3050); it is part of the answer.
            record_anthropic_response(&terminal, &mut accumulated, &mut semantic_bytes)?;
            record_anthropic_completion(&mut accumulated, &completion, terminal.finish_reason == Some(FinishReason::MaxTokens))?;
        }
        yield terminal;
    })
}

fn parse_anthropic_event(event: SseEvent) -> Result<MessageStreamEvent, AdkError> {
    let event_name = event.event_type.ok_or_else(invalid_anthropic_stream)?;
    let event_name = std::str::from_utf8(&event_name).map_err(|_| invalid_anthropic_stream())?;
    let mut value: serde_json::Value =
        serde_json::from_slice(&event.data).map_err(|_| invalid_anthropic_stream())?;
    if value.get("type").and_then(serde_json::Value::as_str) != Some(event_name) {
        return Err(invalid_anthropic_stream());
    }
    // ADK names the native wire error event differently in its typed enum.
    if event_name == "error" {
        value["type"] = serde_json::Value::String("stream_error".to_owned());
    }
    serde_json::from_value(value).map_err(|_| invalid_anthropic_stream())
}

/// A streamed text part goes through the hold for calls written as text: it
/// is held, or comes out with everything held before it. Other responses
/// pass.
fn held_back(
    hold: &mut super::text_call::TextHold,
    mut response: LlmResponse,
) -> Option<LlmResponse> {
    if !response.partial {
        return Some(response);
    }
    let text = match response
        .content
        .as_ref()
        .map(|content| content.parts.as_slice())
    {
        Some([Part::Text { text }]) => text.clone(),
        _ => return Some(response),
    };
    let shown = hold.push(&text)?;
    if let Some(Part::Text { text }) = response
        .content
        .as_mut()
        .and_then(|content| content.parts.first_mut())
    {
        *text = shown;
    }
    Some(response)
}

fn partial_text(text: String) -> Option<LlmResponse> {
    (!text.is_empty()).then(|| LlmResponse {
        content: Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::Text { text }],
        }),
        partial: true,
        ..LlmResponse::default()
    })
}

fn partial_thinking(thinking: String) -> Option<LlmResponse> {
    (!thinking.is_empty()).then(|| LlmResponse {
        content: Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::Thinking {
                thinking,
                signature: None,
            }],
        }),
        partial: true,
        ..LlmResponse::default()
    })
}

/// A thinking block's signature, as one more streamed thinking part with no
/// text: it follows the block's deltas, so the encoder folds the run into one
/// signed block (`signed_thinking_blocks`), and it adds nothing to what the
/// person sees.
fn thinking_signature(signature: String) -> LlmResponse {
    LlmResponse {
        content: Some(Content {
            role: "model".to_owned(),
            parts: vec![Part::Thinking {
                thinking: String::new(),
                signature: Some(signature),
            }],
        }),
        partial: true,
        ..LlmResponse::default()
    }
}

fn finish_reason(reason: StopReason) -> Result<(FinishReason, bool), AdkError> {
    match reason {
        StopReason::EndTurn | StopReason::StopSequence => Ok((FinishReason::Stop, false)),
        StopReason::MaxTokens | StopReason::ModelContextWindowExceeded => {
            Ok((FinishReason::MaxTokens, false))
        }
        StopReason::Refusal => Ok((FinishReason::Safety, false)),
        StopReason::ToolUse => Ok((FinishReason::Stop, true)),
        StopReason::PauseTurn | StopReason::PauseRun => Err(unsupported_anthropic_output()),
    }
}

fn record_anthropic_response(
    response: &LlmResponse,
    accumulated: &mut String,
    semantic_bytes: &mut usize,
) -> Result<(), AdkError> {
    let Some(content) = &response.content else {
        return Ok(());
    };
    for part in &content.parts {
        let part_bytes = match part {
            Part::Text { text } => text.len(),
            Part::Thinking { thinking, .. } => thinking.len(),
            _ => return Err(unsupported_anthropic_output()),
        };
        *semantic_bytes = semantic_bytes
            .checked_add(part_bytes)
            .ok_or_else(anthropic_output_too_large)?;
        if *semantic_bytes > MAX_COMPLETION_BYTES {
            return Err(anthropic_output_too_large());
        }
        if let Part::Text { text } = part {
            accumulated.push_str(text);
        }
    }
    Ok(())
}

fn record_anthropic_completion(
    accumulated: &mut String,
    completion: &Arc<Mutex<AnthropicCompletionState>>,
    output_limited: bool,
) -> Result<(), AdkError> {
    let mut state = completion.lock().map_err(|_| {
        anthropic_error(
            ErrorCategory::Internal,
            "completion_state",
            "the native Anthropic completion state is unavailable",
        )
    })?;
    if (state.value.is_some() && !state.output_limited) || state.consumed {
        return Err(anthropic_error(
            ErrorCategory::Internal,
            "completion_reused",
            "the native Anthropic completion was produced more than once",
        ));
    }
    state.value = Some(std::mem::take(accumulated));
    state.output_limited = output_limited;
    Ok(())
}

fn invalid_anthropic_request() -> AdkError {
    anthropic_error(
        ErrorCategory::InvalidInput,
        "invalid_request",
        "the native Anthropic request is outside the admitted ordinary profile",
    )
}

fn invalid_anthropic_stream() -> AdkError {
    anthropic_error(
        ErrorCategory::Unavailable,
        "invalid_stream",
        "the native Anthropic stream is malformed",
    )
}

/// The model's own tool use is malformed (input that is not a JSON object, a
/// repeated id): the model's content failed, not the provider's format
/// (#4114).
fn invalid_anthropic_tool_call() -> AdkError {
    anthropic_error(
        ErrorCategory::Unavailable,
        "invalid_tool_call",
        "the native Anthropic tool use is malformed",
    )
}

fn incomplete_anthropic_stream() -> AdkError {
    anthropic_error(
        ErrorCategory::Unavailable,
        "incomplete_stream",
        "the native Anthropic stream ended before completion",
    )
}

fn unsupported_anthropic_output() -> AdkError {
    anthropic_error(
        ErrorCategory::Unsupported,
        "unsupported_output",
        "the native Anthropic output is outside the admitted ordinary profile",
    )
}

fn unsupported_anthropic_citations() -> AdkError {
    anthropic_error(
        ErrorCategory::Unsupported,
        "citations_unmapped",
        "native Anthropic citations are not mapped by the Elitea ADK adapter",
    )
}

fn anthropic_output_too_large() -> AdkError {
    anthropic_error(
        ErrorCategory::InvalidInput,
        "output_too_large",
        "the native Anthropic output exceeds its approved limit",
    )
}

fn anthropic_error(
    category: ErrorCategory,
    suffix: &'static str,
    message: &'static str,
) -> AdkError {
    let code = match suffix {
        "turn_limit" => "anthropic_gateway.turn_limit",
        "response_header_timeout" => "anthropic_gateway.response_header_timeout",
        "transport" => "anthropic_gateway.transport",
        "request_too_large" => "anthropic_gateway.request_too_large",
        "provider_error" => "anthropic_gateway.provider_error",
        "completion_state" => "anthropic_gateway.completion_state",
        "completion_reused" => "anthropic_gateway.completion_reused",
        "invalid_request" => "anthropic_gateway.invalid_request",
        "sampling_unsupported" => "anthropic_gateway.sampling_unsupported",
        "invalid_stream" => "anthropic_gateway.invalid_stream",
        "invalid_tool_call" => "anthropic_gateway.invalid_tool_call",
        "incomplete_stream" => "anthropic_gateway.incomplete_stream",
        "unsupported_output" => "anthropic_gateway.unsupported_output",
        "citations_unmapped" => "anthropic_gateway.citations_unmapped",
        "output_too_large" => "anthropic_gateway.output_too_large",
        _ => "anthropic_gateway.internal",
    };
    model_error(category, code, message)
}

impl fmt::Debug for BoundAnthropicFacade {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("BoundAnthropicFacade(..)")
    }
}
