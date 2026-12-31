//! Hardened OpenAI-compatible model facade over the Elitea gateway for ADK-Rust 2.2.0.
//!
//! The stock ADK OpenAI-compatible provider owns an unrestricted HTTP client
//! and includes upstream response bodies in errors. The worker instead keeps a
//! shared origin-bound mTLS HTTP/2 channel, consumes one claim-scoped PAT into
//! one single-use model, bounds every request/SSE allocation, and exposes only
//! stable data-free failures. This module intentionally supports the first
//! ordinary text/no-tool profile only; production assembly remains disabled.

#![allow(dead_code)] // The production assembler lands after this transport proof.

use std::fmt;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use adk_rust::{
    AdkError, Content, ErrorCategory, ErrorComponent, FinishReason, GenerateContentConfig, Llm,
    LlmRequest, LlmResponse, LlmResponseStream, Part,
};
use async_stream::try_stream;
use async_trait::async_trait;
use base64::Engine as _;
use base64::engine::general_purpose::STANDARD as BASE64_STANDARD;
use bytes::Bytes;
use elitea_agent_runtime::tool_schema::{SchemaProfile, normalize_tool_schema};
use elitea_llm_wire::headers::{BEARER_PREFIX, EXECUTION_HEADER, PROJECT_HEADER};
use elitea_llm_wire::openai::{
    ChunkError, Delta as OpenAiDelta, FinishReason as OpenAiFinish, StrictChunk, Usage,
    parse_strict_chunk,
};
use elitea_llm_wire::refusal::{BudgetScope, Detail, MessageShapes, Refusal};
use elitea_llm_wire::responses::{ResponsesChunk, ResponsesChunkError, parse_responses_event};
use elitea_llm_wire::sse::{SseDialect, SseError, SseLimits, SseOptions, SseSplitter};
use elitea_llm_wire::thinking::{
    OpenAiThinking, ReasoningControl, StepThinking, Thinking, openai_form,
};
use elitea_llm_wire::tool_calls::{
    ToolCallAssembler, ToolCallError, ToolCallLimits, ToolCallProfile,
};
use elitea_trace_grpc::TraceClient;
use http::header::{ACCEPT, AUTHORIZATION, CONTENT_LENGTH, CONTENT_TYPE};
use http::{HeaderMap, HeaderName, HeaderValue, Method, Request, Response, StatusCode, Version};
use http_body_util::{BodyExt as _, Full};
use tokio::time::timeout;
use tonic::body::Body;
use tonic::transport::{Certificate, Channel, ClientTlsConfig, Endpoint, Identity};
use tracing::Instrument as _;
use zeroize::Zeroizing;

use super::runtime_context::ClaimScopedEliteaContext;
use crate::agents::runtime::{NativeAgentAssemblyError, NativeAgentAssemblyErrorCode};
use crate::agents::session::{BoundOrdinaryAgentModel, DurableModelCompletion};
use elitea_object_ids::ProjectId;

const MODEL_ROUTE: &str = elitea_llm_wire::route::CHAT_COMPLETIONS_ROUTE;
const MAX_ORIGIN_BYTES: usize = 2_048;
/// One gRPC message the platform listener receives (its own cap).
const MAX_MODEL_MESSAGE_BYTES: usize = 16 * 1_024 * 1_024;
/// One gRPC message the platform listener sends: up to the gateway's 64 MiB
/// unary cap plus its head (elitea-main runtimegrpc.PlatformMaxSendMessageBytes).
const MAX_MODEL_ANSWER_BYTES: usize = 65 * 1_024 * 1_024;
const MAX_MODEL_NAME_BYTES: usize = 256;
const MAX_INSTRUCTION_BYTES: usize = crate::agents::request::MAX_AGENT_INSTRUCTION_BYTES;
const MAX_REQUEST_BYTES: usize = 8 * 1_024 * 1_024;
const MAX_SSE_EVENT_BYTES: usize = 256 * 1_024;
const MAX_STREAM_BYTES: usize = 8 * 1_024 * 1_024;
const MAX_COMPLETION_BYTES: usize = 4 * 1024 * 1024;
const MAX_SSE_EVENTS: usize = 4_096;
// Provider calls include the bounded final-answer continuation calls; logical
// agent steps remain independently bounded by MAX_AGENT_STEP_LIMIT.
const MAX_MODEL_TURNS: u32 = crate::agents::assembly::MAX_AGENT_STEP_LIMIT
    + crate::agents::request::MAX_OUTPUT_CONTINUATION_CALLS;
const MAX_TOOL_CALLS_PER_TURN: usize = 16;
const MAX_TOOL_NAME_BYTES: usize = 256;
const MAX_TOOL_CALL_ID_BYTES: usize = 512;
const MAX_TOOL_ARGUMENT_BYTES: usize = 256 * 1_024;
const MAX_TOOL_DECLARATIONS: usize = 1_024;
/// The strict tool-call assembly's bounds (`elitea_llm_wire::tool_calls`).
const TOOL_CALL_LIMITS: ToolCallLimits = ToolCallLimits {
    max_calls: MAX_TOOL_CALLS_PER_TURN,
    max_argument_bytes: MAX_TOOL_ARGUMENT_BYTES,
    max_name_bytes: MAX_TOOL_NAME_BYTES,
    max_id_bytes: MAX_TOOL_CALL_ID_BYTES,
};
/// Usage counts are ADK `i32`s; a larger count is invalid telemetry.
const MAX_USAGE_COUNT: u64 = i32::MAX.unsigned_abs() as u64;
const MAX_TIMEOUT: Duration = Duration::from_mins(5);
// Main treats this as the project that owns the invocation and pays for it.
// It is deliberately NOT the frozen model owner: Bifrost resolves a shared
// public model inside the caller project's signed scope.
const PROJECT_SELECTOR: HeaderName = HeaderName::from_static(PROJECT_HEADER);
// Tags this call with the execution it was made from so the gateway's
// request log can attribute cost per execution (issue 875). Must match the
// Python worker's `_EXECUTION_ID_HEADER` in
// `elitea_worker/agents/sdk_adapter.py` and the gateway's own
// `headerExecutionID` in `internal/llmproxy/identity.go` /
// `internal/requestlog/middleware.go` (canonical form `X-Elitea-Execution-Id`
// — HTTP header lookup is case-insensitive, so the lowercase static name
// here is equivalent).
const EXECUTION_ID_HEADER: HeaderName = HeaderName::from_static(EXECUTION_HEADER);

/// Immutable deployment policy for the shared platform model channel.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct ModelGatewayConfig {
    pub(crate) origin: String,
    pub(crate) connect_timeout: Duration,
    pub(crate) response_header_timeout: Duration,
    pub(crate) stream_idle_timeout: Duration,
    pub(crate) max_request_bytes: usize,
    pub(crate) max_sse_event_bytes: usize,
    pub(crate) max_stream_bytes: usize,
    pub(crate) max_sse_events: usize,
}

impl ModelGatewayConfig {
    fn validate(&self) -> Result<String, ModelFacadeError> {
        let origin = canonical_https_origin(&self.origin)?;
        if !valid_timeout(self.connect_timeout)
            || !valid_timeout(self.response_header_timeout)
            || !valid_timeout(self.stream_idle_timeout)
            || self.max_request_bytes == 0
            || self.max_request_bytes > MAX_REQUEST_BYTES
            || self.max_sse_event_bytes == 0
            || self.max_sse_event_bytes > MAX_SSE_EVENT_BYTES
            || self.max_stream_bytes < self.max_sse_event_bytes
            || self.max_stream_bytes > MAX_STREAM_BYTES
            || self.max_sse_events == 0
            || self.max_sse_events > MAX_SSE_EVENTS
        {
            return Err(ModelFacadeError::InvalidConfiguration);
        }
        Ok(origin)
    }
}

/// Frozen generation controls admitted before the PAT reaches this module.
#[derive(Clone)]
pub(crate) struct ModelFacadeInvocation {
    pub(crate) response_schema: Option<serde_json::Value>,
    /// Pipeline output is validated after joining bounded continuation fragments.
    /// Ordinary calls and compaction summaries keep exact schema admission.
    pub(crate) allow_text_continuation: bool,
    pub(crate) context_budget: Option<crate::agents::context_budget::RequestContextBudget>,
    pub(crate) model_name: String,
    pub(crate) system_instruction: String,
    pub(crate) max_tokens: Option<u32>,
    pub(crate) reasoning_effort: Option<ModelReasoningEffort>,
    /// The model's thinking control from the catalogue (ADR-0038 decision
    /// 3). `None`: the form this facade sent before the catalogue declared
    /// one (`reasoning_effort` as is; a budget on the native facade).
    pub(crate) reasoning: Option<crate::agents::request::ModelReasoning>,
    pub(crate) temperature: Option<f32>,
    pub(crate) max_model_turns: u32,
    /// The run's caps meter (ADR-0041 decision 3): an agent loop's model
    /// calls count toward the run's model turns. `None` for a call outside
    /// the agent loop (summaries, single-use steps).
    pub(crate) run_caps: Option<Arc<elitea_agent_runtime::run_caps::RunCapsMeter>>,
    /// The platform preamble (ADR-0043 decisions 3 and 4): the built-in
    /// text and the administrator's, put before the agent's instructions in
    /// the one system message. `None` for a call outside the agent loop
    /// (summaries, single-use steps).
    pub(crate) preamble: Option<Arc<str>>,
    /// The agent's two tools of tools on demand and what they share with this
    /// model (ADR-0073): with it, a request may defer tool definitions.
    /// `None` for a call outside the agent loop (summaries, single-use
    /// steps): nothing is deferred.
    pub(crate) tool_surface:
        Option<Arc<elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl>>,
}

impl ModelFacadeInvocation {
    /// The turns the binding may send: the approved ones, and the free reads
    /// of definitions the loop gave back (ADR-0073 decision 5).
    pub(crate) fn turn_limit(&self) -> u32 {
        let granted = self
            .tool_surface
            .as_ref()
            .map_or(0, |control| control.granted_reads());
        self.max_model_turns.saturating_add(granted)
    }

    /// Charges one model turn to the run's caps (ADR-0041 decision 3). A turn
    /// past the run's cap, or any turn after the run reached a cap, is never
    /// sent.
    pub(crate) fn charge_run_cap_turn(&self) -> adk_rust::Result<()> {
        if let Some(run_caps) = &self.run_caps {
            run_caps.charge_model_turn().map_err(|cap| {
                super::model_text::not_sent(elitea_agent_runtime::run_caps::cap_error(cap))
            })?;
        }
        Ok(())
    }
}

/// The frozen thinking setting (ADR-0038 decision 1). `None` is `off`.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum ModelReasoningEffort {
    Low,
    Medium,
    High,
    XHigh,
    Max,
    None,
    /// The runtime decides per step (ADR-0038 decision 4).
    Auto,
}

impl ModelReasoningEffort {
    /// The canonical setting.
    pub(crate) const fn thinking(self) -> Thinking {
        match self {
            Self::Low => Thinking::Low,
            Self::Medium => Thinking::Medium,
            Self::High => Thinking::High,
            Self::XHigh => Thinking::XHigh,
            Self::Max => Thinking::Max,
            Self::None => Thinking::Off,
            Self::Auto => Thinking::Auto,
        }
    }
}

impl ModelFacadeInvocation {
    /// The control kind requests of this invocation are built for.
    pub(crate) fn reasoning_control(&self, native_anthropic: bool) -> ReasoningControl {
        crate::agents::thinking::effective_control(
            self.reasoning.map(|reasoning| reasoning.control),
            native_anthropic,
        )
    }

    /// The thinking of one request: the setting, resolved for the step the
    /// request is (`auto`), or `None` when nothing is configured. The one
    /// policy, `elitea_llm_wire::thinking::step` (through the agent
    /// runtime's adk reader), as the desktop host applies it.
    ///
    /// `auto` switches thinking off on a step only for a model whose catalogue
    /// row declares its control form. An undeclared model may not take the
    /// off form at all: an `OpenAI` o-series model refuses `reasoning_effort:
    /// none`, so a routine tool step would fail. There `auto` thinks at the
    /// default level on every step, the single-call rule. A model whose row
    /// says `reasoning_off_with_tools` (GPT-5.6 on chat completions) does not
    /// think under `auto` on a request with tools.
    pub(crate) fn step_thinking(&self, request: &LlmRequest) -> Option<StepThinking> {
        crate::agents::thinking::step_for_request(
            self.reasoning_effort.map(ModelReasoningEffort::thinking),
            self.reasoning,
            request,
        )
    }

    /// Whether the frozen setting conflicts with a sampling temperature on
    /// a model of `control`: a setting that can think, on a model that
    /// thinks by effort or by budget.
    pub(crate) fn temperature_conflicts(&self, control: ReasoningControl) -> bool {
        self.temperature.is_some()
            && self
                .reasoning_effort
                .is_some_and(|effort| effort != ModelReasoningEffort::None)
            && matches!(control, ReasoningControl::Effort | ReasoningControl::Budget)
    }
}

/// Stable, data-free model-facade setup failure.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum ModelFacadeError {
    InvalidConfiguration,
    InvalidInvocation,
    /// The CLAIM's context cannot carry a model call (an empty credential,
    /// an execution id the edge would drop, a project of 0): the run's
    /// context, not the model, is at fault.
    InvalidClaimContext,
    ResourceExhausted,
    DependencyUnavailable,
}

impl ModelFacadeError {
    #[must_use]
    pub(crate) const fn code(self) -> &'static str {
        match self {
            Self::InvalidConfiguration => "model_gateway.invalid_configuration",
            Self::InvalidInvocation => "model_gateway.invalid_invocation",
            Self::InvalidClaimContext => "model_gateway.invalid_claim_context",
            Self::ResourceExhausted => "model_gateway.resource_exhausted",
            Self::DependencyUnavailable => "model_gateway.dependency_unavailable",
        }
    }

    #[must_use]
    pub(crate) const fn retryable(self) -> bool {
        matches!(self, Self::DependencyUnavailable)
    }
}

impl fmt::Display for ModelFacadeError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self {
            Self::InvalidConfiguration => "the model facade configuration is malformed",
            Self::InvalidInvocation => "the model facade invocation is malformed",
            Self::InvalidClaimContext => "the claim's context cannot carry a model call",
            Self::ResourceExhausted => "the model gateway request exceeds its approved limit",
            Self::DependencyUnavailable => "the model gateway is unavailable",
        })
    }
}

impl std::error::Error for ModelFacadeError {}

#[async_trait]
pub(crate) trait ModelGatewayTransport: Send + Sync {
    async fn post(
        &self,
        request: Request<Body>,
    ) -> Result<Response<Body>, ModelGatewayTransportError>;
}

/// The production transport: each `/llm/v1` request is one
/// `elitea.llm.v1.ModelService` call on the platform listener (#1359 U2).
/// The facades still build and read HTTP-shaped messages, because the
/// service carries the provider-native bytes and answers what the HTTP edge
/// answered (a refusal included), so their bounded parsing is unchanged. No
/// HTTP request leaves the worker.
///
/// Each call is a `grpc.client` span under the caller's `agent.model.request`
/// span, and carries that client span's W3C `traceparent` (and
/// `tracestate`) as metadata (`elitea_trace_grpc::TraceClient`, ADR-0058
/// section 11, E8.3): elitea-main's model hop continues the run's trace. With
/// trace export off nothing is added.
#[derive(Clone)]
struct GrpcModelGatewayTransport {
    client: elitea_model_rpc::ModelServiceClient<TraceClient<Channel>>,
    /// The largest request body the facades build (their own cap).
    max_request_bytes: usize,
}

#[async_trait]
impl ModelGatewayTransport for GrpcModelGatewayTransport {
    async fn post(
        &self,
        request: Request<Body>,
    ) -> Result<Response<Body>, ModelGatewayTransportError> {
        let route = elitea_model_rpc::Route::from_path(request.uri().path())
            .ok_or(ModelGatewayTransportError::Unavailable)?;
        // The trace context is the channel layer's (TraceClient): a header
        // here would be replaced there.
        let (parts, body) = request.into_parts();
        let body = http_body_util::Limited::new(body, self.max_request_bytes)
            .collect()
            .await
            .map_err(|_| ModelGatewayTransportError::Unavailable)?
            .to_bytes();
        let call = elitea_model_rpc::ModelRequest::from_http_parts(&parts.headers, body)
            .map_err(|_| ModelGatewayTransportError::Unavailable)?;
        let answer = elitea_model_rpc::call(&mut self.client.clone(), route, call)
            .await
            .map_err(|_| ModelGatewayTransportError::Unavailable)?;
        let frames =
            tokio_stream::StreamExt::map(answer.body, |chunk| chunk.map(hyper::body::Frame::data));
        let mut response = Response::new(Body::new(http_body_util::StreamBody::new(frames)));
        *response.status_mut() = answer.status;
        *response.version_mut() = Version::HTTP_2;
        *response.headers_mut() = answer.headers;
        Ok(response)
    }
}

pub(crate) enum ModelGatewayTransportError {
    Unavailable,
}

impl fmt::Debug for ModelGatewayTransportError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("ModelGatewayTransportError(..)")
    }
}

impl fmt::Display for ModelGatewayTransportError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("the model gateway transport is unavailable")
    }
}

impl std::error::Error for ModelGatewayTransportError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Unavailable => None,
        }
    }
}

/// The `ModelService` client over `channel`, with the platform listener's
/// message limits: it sends at most what the listener receives, and decodes
/// a unary answer as large as the listener sends.
fn model_service_client(
    channel: Channel,
) -> elitea_model_rpc::ModelServiceClient<TraceClient<Channel>> {
    elitea_model_rpc::ModelServiceClient::new(TraceClient::new(channel))
        .max_decoding_message_size(MAX_MODEL_ANSWER_BYTES)
        .max_encoding_message_size(MAX_MODEL_MESSAGE_BYTES)
}

/// Shared connection pool for claim-scoped model invocations.
pub(crate) struct ModelGatewayClient {
    pub(super) transport: Arc<dyn ModelGatewayTransport>,
    pub(super) config: ModelGatewayConfig,
    /// The channel to the platform listener the model calls ride, shared by
    /// the worker's other elitea-main services there (the artifact store and
    /// the internal tools, #1359 U5). `None` for a test transport.
    platform: Option<Channel>,
}

impl ModelGatewayClient {
    /// Build one reusable mTLS HTTP/2 channel from the trusted platform origin.
    pub(crate) async fn connect(
        mut config: ModelGatewayConfig,
        private_ca: Certificate,
        client_identity: Identity,
    ) -> Result<Self, ModelFacadeError> {
        let origin = config.validate()?;
        let tls = ClientTlsConfig::new()
            .ca_certificate(private_ca)
            .identity(client_identity);
        let endpoint = Endpoint::from_shared(origin.clone())
            .map(crate::transport::keepalive::with_keepalive)
            .and_then(|endpoint| endpoint.tls_config(tls))
            .map_err(|_| ModelFacadeError::InvalidConfiguration)?;
        let channel = timeout(config.connect_timeout, endpoint.connect())
            .await
            .map_err(|_| ModelFacadeError::DependencyUnavailable)?
            .map_err(|_| ModelFacadeError::DependencyUnavailable)?;
        config.origin = origin;
        Ok(Self {
            platform: Some(channel.clone()),
            transport: Arc::new(GrpcModelGatewayTransport {
                client: model_service_client(channel),
                max_request_bytes: config.max_request_bytes,
            }),
            config,
        })
    }

    #[cfg(test)]
    fn with_rpc(
        transport: impl ModelGatewayTransport + 'static,
        mut config: ModelGatewayConfig,
    ) -> Result<Self, ModelFacadeError> {
        config.origin = config.validate()?;
        Ok(Self {
            transport: Arc::new(transport),
            config,
            platform: None,
        })
    }

    /// The channel to the platform listener, when this client opened one.
    pub(crate) fn platform_channel(&self) -> Option<Channel> {
        self.platform.clone()
    }

    /// A test client that reaches a fake platform listener.
    #[cfg(test)]
    pub(crate) fn with_platform_channel_for_test(mut self, channel: Channel) -> Self {
        self.platform = Some(channel);
        self
    }

    /// Consume one ephemeral claim credential into one single-use ADK model.
    ///
    /// `model_owner_project_id` proves the frozen selection names an admitted
    /// project, but it never becomes the `/llm` billing selector. Main binds
    /// that selector to the claim's resource project; the Bifrost gateway then
    /// resolves either that project's model or a shared public fallback.
    pub(crate) fn bind_ordinary(
        &self,
        context: &ClaimScopedEliteaContext,
        model_owner_project_id: ProjectId,
        invocation: ModelFacadeInvocation,
    ) -> Result<BoundOpenAiCompatibleFacade, ModelFacadeError> {
        validate_invocation(&invocation)?;
        let token = context.model_facade_token();
        let billing_project_id = context.resource_project_id();
        // The caller contract's execution-id rule, which the /llm edge applies
        // by DROPPING any other id (the call would lose its attribution):
        // refused here so a runtime that mints one is visible (#1156).
        let execution_id = context.execution_id().to_owned();
        if !model_owner_project_id.is_valid()
            || !billing_project_id.is_valid()
            || token.is_empty()
            || !valid_execution_id(&execution_id)
        {
            return Err(ModelFacadeError::InvalidClaimContext);
        }
        let completion = Arc::new(Mutex::new(CompletionState::default()));
        let model = Arc::new(EliteaOpenAiCompatibleModel {
            transport: self.transport.clone(),
            config: self.config.clone(),
            invocation,
            billing_project_id,
            token,
            execution_id,
            completion: completion.clone(),
            calls: AtomicU32::new(0),
        });
        Ok(BoundOpenAiCompatibleFacade {
            model,
            completion: OpenAiCompatibleCompletion { state: completion },
        })
    }
}

/// Inseparable single-use model and its exact completion capture.
pub(crate) struct BoundOpenAiCompatibleFacade {
    model: Arc<EliteaOpenAiCompatibleModel>,
    completion: OpenAiCompatibleCompletion,
}

impl BoundOpenAiCompatibleFacade {
    /// The generation config this model's requests must carry.
    pub(super) fn admitted_config(&self) -> GenerateContentConfig {
        admitted_generation_config(&self.model.invocation)
    }

    pub(super) fn summary_model_with_output(&self, output_cap: Option<u32>) -> Arc<dyn Llm> {
        let source = self.model.clone();
        Arc::new(super::summary_model::SummaryModel::new(
            &self.model.invocation,
            output_cap,
            move |invocation| {
                Arc::new(EliteaOpenAiCompatibleModel {
                    transport: source.transport.clone(),
                    config: source.config.clone(),
                    invocation,
                    billing_project_id: source.billing_project_id,
                    token: source.token.clone(),
                    execution_id: source.execution_id.clone(),
                    completion: Arc::new(Mutex::new(CompletionState::default())),
                    calls: AtomicU32::new(0),
                })
            },
        ))
    }
}

impl BoundOrdinaryAgentModel for BoundOpenAiCompatibleFacade {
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
        self.completion.take().map_err(model_completion_error)
    }

    fn durable_completion(&self) -> Option<Arc<dyn DurableModelCompletion>> {
        Some(self.completion.state.clone())
    }
}

fn model_completion_error(error: ModelFacadeError) -> NativeAgentAssemblyError {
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
    NativeAgentAssemblyError::new(code, "the bound model completion is unavailable")
}

#[cfg(test)]
impl BoundOpenAiCompatibleFacade {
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
struct CompletionState {
    value: Option<String>,
    output_limited: bool,
    consumed: bool,
}

struct OpenAiCompatibleCompletion {
    state: Arc<Mutex<CompletionState>>,
}

impl DurableModelCompletion for Mutex<CompletionState> {
    fn discard_unaccepted(&self) -> adk_rust::Result<()> {
        let mut state = self.lock().map_err(|_| {
            model_error(
                ErrorCategory::Internal,
                "model_gateway.completion_state",
                "the model completion state is unavailable",
            )
        })?;
        if state.consumed {
            return Err(model_error(
                ErrorCategory::Internal,
                "model_gateway.completion_state",
                "the model completion state is unavailable",
            ));
        }
        state.value = None;
        state.output_limited = false;
        Ok(())
    }

    fn snapshot(&self) -> adk_rust::Result<Option<String>> {
        self.lock().map(|state| state.value.clone()).map_err(|_| {
            model_error(
                ErrorCategory::Internal,
                "model_gateway.completion_state",
                "the model completion state is unavailable",
            )
        })
    }
}

impl OpenAiCompatibleCompletion {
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

struct EliteaOpenAiCompatibleModel {
    transport: Arc<dyn ModelGatewayTransport>,
    config: ModelGatewayConfig,
    invocation: ModelFacadeInvocation,
    billing_project_id: ProjectId,
    token: Zeroizing<String>,
    /// The execution this claim was redeemed for (issue 875), sent to the
    /// gateway as `X-Elitea-Execution-Id` for per-execution cost attribution.
    execution_id: String,
    completion: Arc<Mutex<CompletionState>>,
    calls: AtomicU32,
}

impl crate::agents::context_budget::ModelRequestBudget for EliteaOpenAiCompatibleModel {
    fn measure(
        &self,
        request: &LlmRequest,
    ) -> adk_rust::Result<crate::agents::context_budget::RequestContextUsage> {
        let budget = self
            .invocation
            .context_budget
            .ok_or_else(invalid_llm_request)?;
        // ADR-0073: the size that is measured is the size that is sent.
        let prepared = super::tool_surface::prepare(request, &self.invocation);
        let encoded = encode_request_body(&prepared.request, true, &prepared.invocation)?;
        budget.measure_provider_request(&encoded, self.config.max_request_bytes)
    }
}

#[async_trait]
impl Llm for EliteaOpenAiCompatibleModel {
    fn name(&self) -> &str {
        &self.invocation.model_name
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
                super::model_text::not_sent(model_error(
                    ErrorCategory::InvalidInput,
                    "model_gateway.turn_limit",
                    "the claim-scoped model invocation exceeded its approved turn limit",
                ))
            })?;
        self.invocation.charge_run_cap_turn()?;
        let mut prepared = super::tool_surface::prepare(&request, &self.invocation);
        prepared.admitted = prepared
            .admitted
            .clone()
            .with_id_seed(&self.execution_id, prepared.request.contents.len());
        prepared.record(&self.invocation);
        let surface = prepared.surface();
        surface.record();
        let span = tracing::info_span!(
            "agent.model.request",
            model_adapter = "openai_compatible",
            model_name = %self.invocation.model_name,
            billing_project_id = %self.billing_project_id,
            turn,
            tool_count = surface.sent,
            tools_bound = surface.bound,
            tools_sent = surface.sent,
            tool_definition_bytes = surface.bytes,
            streaming = stream,
            step_limit_answer = tools_forbidden(&request),
            outcome = tracing::field::Empty,
            error_code = tracing::field::Empty,
            retryable = tracing::field::Empty,
        );
        let result: Result<LlmResponseStream, AdkError> = self
            .dispatch_request(&request, &prepared, stream, turn, surface)
            .instrument(span.clone())
            .await;
        record_model_request_outcome(&span, &result);
        // Issue #4114: an answer that does not parse names its model.
        crate::protocol::model_detail::named(
            result,
            &self.execution_id,
            &self.invocation.model_name,
        )
    }
}

impl EliteaOpenAiCompatibleModel {
    async fn dispatch_request(
        &self,
        request: &LlmRequest,
        prepared: &super::tool_surface::Prepared<'_>,
        stream: bool,
        turn: u32,
        surface: super::tool_surface::ToolSurface,
    ) -> Result<LlmResponseStream, AdkError> {
        log_model_request_started(&self.invocation.model_name, stream, turn, surface);
        let allowed_tools = prepared.admitted.clone();
        let use_responses = should_use_responses_api(&prepared.invocation, &prepared.request);
        let route = if use_responses {
            elitea_llm_wire::route::RESPONSES_ROUTE
        } else {
            MODEL_ROUTE
        };
        let body = build_request_body(
            &prepared.request,
            stream,
            &prepared.invocation,
            &self.config,
            use_responses,
        )
        .map_err(super::model_text::not_sent)?;
        let http_request = build_http_request(
            route,
            body,
            self.billing_project_id,
            self.token.as_str(),
            self.execution_id.as_str(),
        )
        .map_err(super::model_text::not_sent)?;
        let response = timeout(
            self.config.response_header_timeout,
            self.transport.post(http_request),
        )
        .await
        .map_err(|_| {
            model_error(
                ErrorCategory::Timeout,
                "model_gateway.response_header_timeout",
                "the model gateway response header timed out",
            )
        })?
        .map_err(|_| {
            model_error(
                ErrorCategory::Unavailable,
                "model_gateway.transport",
                "the model gateway transport is unavailable",
            )
        })?;
        if response.status() == StatusCode::PAYMENT_REQUIRED
            && response.version() == Version::HTTP_2
        {
            return Err(budget_refusal(response, self.config.response_header_timeout).await);
        }
        if is_generic_rejection(response.status()) && response.version() == Version::HTTP_2 {
            return Err(rejection_with_detail(response, self.config.response_header_timeout).await);
        }
        validate_response_head(&response)?;
        if use_responses {
            Ok(responses_response_stream(
                response,
                self.config.stream_idle_timeout,
                self.config.max_sse_event_bytes,
                self.config.max_stream_bytes,
                self.config.max_sse_events,
                ResponsesStreamState::new(
                    allowed_tools,
                    super::tool_argument_types::DeclaredArgumentTypes::from_declarations(
                        &request.tools,
                    ),
                ),
                self.completion.clone(),
            ))
        } else {
            Ok(model_response_stream(
                response,
                self.config.stream_idle_timeout,
                self.config.max_sse_event_bytes,
                self.config.max_stream_bytes,
                self.config.max_sse_events,
                allowed_tools,
                self.completion.clone(),
            ))
        }
    }
}

fn record_model_request_outcome(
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

fn log_model_request_started(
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
        "Forwarding chat model completion request to gateway"
    );
}

pub(super) fn validate_invocation(
    invocation: &ModelFacadeInvocation,
) -> Result<(), ModelFacadeError> {
    if !bounded_header_text(&invocation.model_name, MAX_MODEL_NAME_BYTES)
        || invocation.system_instruction.len() > MAX_INSTRUCTION_BYTES
        || invocation.system_instruction.contains('\0')
        || invocation.max_tokens == Some(0)
        || invocation.max_model_turns == 0
        || invocation.max_model_turns > MAX_MODEL_TURNS
        || invocation
            .max_tokens
            .is_some_and(|value| i32::try_from(value).is_err())
        || invocation.temperature_conflicts(invocation.reasoning_control(false))
        || invocation
            .temperature
            .is_some_and(|value| !value.is_finite() || !(0.0..=1.0).contains(&value))
    {
        return Err(ModelFacadeError::InvalidInvocation);
    }
    Ok(())
}

fn strip_provider_namespace(lower: &str) -> &str {
    let after_slash = lower.rsplit('/').next().unwrap_or(lower);
    // Strip dot-delimited provider/region routing prefixes such as
    // `global.openai.gpt-6-luna` or `azure.gpt-5.4` while preserving version
    // dots in the model name (`gpt-5.4`).
    for prefix in ["gpt-5", "gpt-6", "o1", "o3", "o4"] {
        let dotted = format!(".{prefix}");
        if let Some(pos) = after_slash.find(&dotted) {
            return &after_slash[pos + 1..];
        }
    }
    after_slash
}

fn is_openai_responses_reasoning_model(model_name: &str) -> bool {
    let lower = model_name.trim().to_ascii_lowercase();
    let base = strip_provider_namespace(&lower);
    if base.contains("gpt-5-chat") || base.contains("gpt-6-chat") {
        return false;
    }
    base.starts_with("gpt-5")
        || base.starts_with("gpt-6")
        || base.starts_with("o1")
        || base.starts_with("o3")
        || base.starts_with("o4")
}

fn should_use_responses_api(invocation: &ModelFacadeInvocation, _request: &LlmRequest) -> bool {
    is_openai_responses_reasoning_model(&invocation.model_name)
        && !matches!(
            invocation.reasoning_effort,
            Some(ModelReasoningEffort::None)
        )
        && !matches!(
            invocation.reasoning_control(false),
            ReasoningControl::FixedOff | ReasoningControl::Toggle
        )
}

fn build_request_body(
    request: &LlmRequest,
    stream: bool,
    invocation: &ModelFacadeInvocation,
    config: &ModelGatewayConfig,
    use_responses: bool,
) -> Result<Bytes, AdkError> {
    let encoded = if use_responses {
        encode_responses_request_body(request, stream, invocation)?
    } else {
        encode_request_body(request, stream, invocation)?
    };
    if encoded.len() > config.max_request_bytes {
        return Err(model_error(
            ErrorCategory::InvalidInput,
            "model_gateway.request_too_large",
            "the model gateway request exceeds its approved limit",
        ));
    }
    if let Some(budget) = invocation.context_budget {
        budget.check_provider_request(&encoded)?;
    }
    Ok(Bytes::from(encoded))
}

fn encode_request_body(
    request: &LlmRequest,
    stream: bool,
    invocation: &ModelFacadeInvocation,
) -> Result<Vec<u8>, AdkError> {
    // #4229: a tool's image is sent as a picture after the tool messages.
    let rendered = super::tool_images::rendered(request);
    let request: &LlmRequest = &rendered;
    let contents = validate_llm_request(request, stream, invocation)?;
    let mut body = serde_json::Map::new();
    body.insert(
        "model".to_owned(),
        serde_json::Value::String(invocation.model_name.clone()),
    );
    let mut messages = Vec::with_capacity(contents.len() + 1);
    // Send exactly one instruction message, and send it first. Chat templates
    // such as Qwen's (vLLM) refuse a system message that is not the first
    // message ("System message must be at the beginning."). The frozen agent
    // instructions and each system `Content` that a callback added (the skill
    // catalogue from `agents/instruction_authority.rs`, checkpoint authority,
    // context notes) therefore merge into the leading message, in order. The
    // Anthropic facade applies the same rule through its `system` blocks.
    let system = leading_system_text(
        invocation.preamble.as_deref(),
        &invocation.system_instruction,
        contents,
    )?;
    if !system.is_empty() {
        messages.push(serde_json::json!({
            "role": instruction_role(&invocation.model_name),
            "content": system,
        }));
    }
    append_history_messages(contents, &mut messages)?;
    body.insert("messages".to_owned(), serde_json::Value::Array(messages));
    if !request.tools.is_empty() {
        body.insert(
            "tools".to_owned(),
            openai_tools(
                &request.tools,
                SchemaProfile::for_model(&invocation.model_name),
            )?,
        );
        body.insert(
            "tool_choice".to_owned(),
            serde_json::Value::String(tool_choice_for(request).to_owned()),
        );
    }
    if let Some(schema) = request
        .config
        .as_ref()
        .and_then(|config| config.response_schema.as_ref())
    {
        body.insert(
            "response_format".to_owned(),
            serde_json::json!({
                "type": "json_schema",
                "json_schema": response_format_schema(schema)
            }),
        );
    }
    body.insert("stream".to_owned(), serde_json::Value::Bool(true));
    body.insert(
        "stream_options".to_owned(),
        serde_json::json!({"include_usage": true}),
    );
    let auto_budget = invocation
        .context_budget
        .filter(|_| invocation.max_tokens.is_none());
    if let Some(max_tokens) = invocation
        .max_tokens
        .or_else(|| auto_budget.map(|budget| budget.limits.max_output_tokens))
    {
        body.insert(
            "max_completion_tokens".to_owned(),
            serde_json::Value::from(max_tokens),
        );
    }
    // The thinking of this step, in the model's form (ADR-0038: the
    // translation table in `elitea_llm_wire::thinking`). No setting sends
    // nothing; the model's own default applies.
    let control = invocation.reasoning_control(false);
    let step = invocation.step_thinking(request);
    if let Some(temperature) = invocation.temperature
        && !step.is_some_and(|step| control.refuses_temperature(step))
    {
        body.insert(
            "temperature".to_owned(),
            serde_json::Value::from(temperature),
        );
    }
    if let Some(step) = step {
        elitea_llm_wire::thinking::apply_openai(
            &mut body,
            elitea_llm_wire::thinking::openai_form(control, step),
        );
    }
    let encoding_error = |_| {
        model_error(
            ErrorCategory::InvalidInput,
            "model_gateway.request_encoding",
            "the model gateway request is malformed",
        )
    };
    let mut encoded = serde_json::to_vec(&body).map_err(encoding_error)?;
    if let Some(budget) = auto_budget {
        let cap = budget.auto_output_limit(&encoded)?;
        if cap < budget.limits.max_output_tokens {
            body.insert("max_completion_tokens".to_owned(), cap.into());
            // Reuse the buffer. The smaller number cannot increase its size or
            // the input estimate used to derive this output cap.
            encoded.clear();
            serde_json::to_writer(&mut encoded, &body).map_err(encoding_error)?;
        }
    }
    Ok(encoded)
}

/// The `json_schema` of a `response_format`. A schema that meets the strict
/// rules (the compaction summary, a structured pipeline node, a strict output
/// contract) keeps `strict: true`. An author's output contract that does not
/// (ADR-0043 decision 2) is sent without `strict`; the worker validates the
/// answer against it either way.
fn response_format_schema(schema: &serde_json::Value) -> serde_json::Value {
    if elitea_agent_runtime::output_contract::is_strict_compatible(schema) {
        serde_json::json!({"name": "continuation_summary", "strict": true, "schema": schema})
    } else {
        serde_json::json!({"name": "output_contract", "strict": false, "schema": schema})
    }
}

pub(super) fn validate_llm_request<'a>(
    request: &'a LlmRequest,
    stream: bool,
    invocation: &ModelFacadeInvocation,
) -> Result<&'a [Content], AdkError> {
    let config = request
        .config
        .as_ref()
        .ok_or_else(|| refused_locally("no_generation_config", None))?;
    for (outside, reason) in [
        (!stream, "not_streaming"),
        (request.model != invocation.model_name, "model_mismatch"),
        (
            request.tools.len() > MAX_TOOL_DECLARATIONS,
            "too_many_tool_declarations",
        ),
        (
            request.previous_response_id.is_some(),
            "previous_response_id",
        ),
        (request.contents.is_empty(), "no_contents"),
        (
            !generation_config_matches(config, invocation),
            "generation_config_mismatch",
        ),
    ] {
        if outside {
            return Err(refused_locally(reason, None));
        }
    }
    let Some(current) = request.contents.last() else {
        return Err(refused_locally("no_contents", None));
    };
    if !matches!(current.role.as_str(), "user" | "function" | "tool") {
        return Err(refused_locally("last_content_role", None));
    }
    for content in &request.contents {
        validate_openai_content(content)
            .map_err(|_| refused_locally("content", Some(content.role.as_str())))?;
    }
    for (name, declaration) in &request.tools {
        validate_tool_declaration(name, declaration)
            .map_err(|_| refused_locally("tool_declaration", Some(name.as_str())))?;
    }
    Ok(&request.contents)
}

/// #3694: the worker's own refusal of a model request it built reached the
/// chat as the same "Request refused by policy" as a provider's 400, with no
/// line naming what was refused. Log which check refused it (and the content
/// role or tool name it refused: neither is a secret nor user text, and a
/// refused name is cut to one bounded line), then return the unchanged
/// caller-facing error.
fn refused_locally(reason: &'static str, subject: Option<&str>) -> AdkError {
    let subject = subject
        .unwrap_or_default()
        .chars()
        .filter(|character| !character.is_control())
        .take(128)
        .collect::<String>();
    tracing::warn!(
        event = "model_request_refused_locally",
        reason,
        subject = %subject,
        "the worker refused its own model request before sending it"
    );
    invalid_llm_request()
}

fn validate_openai_content(content: &Content) -> Result<(), AdkError> {
    if content.parts.is_empty() {
        return Err(invalid_llm_request());
    }
    match content.role.as_str() {
        "system" | "user" => content.parts.iter().try_for_each(|part| match part {
            Part::Text { text } if valid_part_text(text) => Ok(()),
            // #981: an attached image, decoded from its `image_url` chunk by
            // `agents/attachments.rs`. Admitted only in the shape that module
            // produces — one of the four media types every provider documents,
            // non-empty, and inside the per-image cap — so a part built
            // anywhere else cannot widen what reaches the provider.
            Part::InlineData {
                mime_type, data, ..
            } if valid_inline_image(mime_type, data) => Ok(()),
            _ => Err(invalid_llm_request()),
        }),
        "model" | "assistant" => content.parts.iter().try_for_each(|part| match part {
            Part::Text { text } | Part::Thinking { thinking: text, signature: None }
                if valid_part_text(text) =>
            {
                Ok(())
            }
            // A signed thinking block's signature (the Anthropic facade emits
            // it as its own part at the end of the block, issue 1603): the
            // text may be empty, the signature may not.
            Part::Thinking {
                thinking,
                signature: Some(signature),
            } if (thinking.is_empty() || valid_part_text(thinking))
                && valid_thinking_signature(signature) =>
            {
                Ok(())
            }
            Part::FunctionCall { name, args, id, .. }
                // Historical calls do not grant current execution authority.
                // Authorization can replace a proxy with protected operations.
                // New response calls still require a current tool declaration.
                if valid_tool_name(name)
                    && id.as_deref().is_some_and(valid_tool_call_id)
                    && args.is_object()
                    && serde_json::to_vec(args)
                        .is_ok_and(|encoded| encoded.len() <= MAX_TOOL_ARGUMENT_BYTES) =>
            {
                Ok(())
            }
            _ => Err(invalid_llm_request()),
        }),
        "function" | "tool" => content.parts.iter().try_for_each(|part| match part {
            Part::FunctionResponse {
                function_response,
                id: Some(id),
                ..
            } if valid_tool_name(&function_response.name)
                && valid_tool_call_id(id)
                && serde_json::to_vec(&function_response.response)
                    .is_ok_and(|encoded| encoded.len() <= MAX_TOOL_ARGUMENT_BYTES) =>
            {
                Ok(())
            }
            // #866: `seed_skipped_internal_tools_notice` (agents/session.rs)
            // seeds exactly this shape — role "tool", a single bounded
            // `Part::Text`, no `FunctionResponse` to pair — for a tool the
            // catalogue skipped, before the model's first turn. Without this
            // arm every session carrying that notice failed HERE, on every
            // turn, with an empty answer: `validate_llm_request` (this
            // request's own caller) rejected the whole turn before a single
            // byte reached the gateway.
            Part::Text { text } if valid_part_text(text) => Ok(()),
            _ => Err(invalid_llm_request()),
        }),
        _ => Err(invalid_llm_request()),
    }
}

/// The four media types every multimodal provider documents, and the ones
/// elitea-main embeds (`inlineAttachmentImageMediaTypes`) — stated once so the
/// validator and the serializer cannot come to disagree about what may be sent.
const RENDERABLE_IMAGE_MEDIA_TYPES: [&str; 4] =
    ["image/png", "image/jpeg", "image/gif", "image/webp"];

/// One attachment image's decoded ceiling, mirroring elitea-main's
/// `maxInlineAttachmentImageBytes` and this runtime's own
/// `MAX_RENDERED_ATTACHMENT_IMAGE_BYTES` (agents/attachments.rs).
pub(crate) const MAX_INLINE_IMAGE_BYTES: usize = 256 * 1024;

fn valid_inline_image(mime_type: &str, data: &[u8]) -> bool {
    RENDERABLE_IMAGE_MEDIA_TYPES.contains(&mime_type)
        && !data.is_empty()
        && data.len() <= MAX_INLINE_IMAGE_BYTES
}

fn valid_part_text(value: &str) -> bool {
    !value.is_empty() && value.len() <= MAX_COMPLETION_BYTES && !value.contains('\0')
}

/// The longest thinking signature a request may replay, in bytes.
pub(super) const MAX_THINKING_SIGNATURE_BYTES: usize = 64 * 1_024;

fn valid_thinking_signature(value: &str) -> bool {
    !value.is_empty() && value.len() <= MAX_THINKING_SIGNATURE_BYTES && !value.contains('\0')
}

/// Where the current tool loop starts in a request's contents (ADR-0050
/// decision 9a, issue 1603): just after the last finished answer, a model
/// message with no tool call. Thinking before it is an earlier turn's and is
/// never replayed, on any provider; thinking after it belongs to this turn's
/// tool loop and is replayed where the provider needs it.
///
/// It is not "the last user message": a steering message the loop appends
/// after a tool result (client contract 1.27) is a user message inside the
/// loop, and the signed thinking before the open tool call must still go
/// back with it.
pub(super) fn current_loop_start(contents: &[Content]) -> usize {
    contents
        .iter()
        .rposition(|content| {
            matches!(content.role.as_str(), "model" | "assistant")
                && !content
                    .parts
                    .iter()
                    .any(|part| matches!(part, Part::FunctionCall { .. }))
        })
        .map_or(0, |index| index + 1)
}

/// `content` without its thinking parts, or `None` when nothing else is
/// left.
pub(super) fn without_thinking(content: &Content) -> Option<std::borrow::Cow<'_, Content>> {
    if !content
        .parts
        .iter()
        .any(|part| matches!(part, Part::Thinking { .. }))
    {
        return Some(std::borrow::Cow::Borrowed(content));
    }
    let parts = content
        .parts
        .iter()
        .filter(|part| !matches!(part, Part::Thinking { .. }))
        .cloned()
        .collect::<Vec<_>>();
    (!parts.is_empty()).then(|| {
        std::borrow::Cow::Owned(Content {
            role: content.role.clone(),
            parts,
        })
    })
}

fn validate_tool_declaration(name: &str, declaration: &serde_json::Value) -> Result<(), AdkError> {
    if !valid_tool_name(name) {
        return Err(invalid_llm_request());
    }
    // #3694: the toolkit binding bounds every name it gives a configured
    // tool, so a longer one comes from a path that does not bind (a direct
    // pipeline node). OpenAI, Anthropic, Bedrock and Gemini refuse it with a
    // bare 400; a self-hosted server may accept it, so it is not refused
    // here, but the line names it before the provider answers.
    if name.len() > elitea_agent_runtime::toolkits::MAX_PROVIDER_TOOL_NAME_LENGTH {
        tracing::warn!(
            event = "model_request_tool_name_over_provider_limit",
            length = name.len(),
            limit = elitea_agent_runtime::toolkits::MAX_PROVIDER_TOOL_NAME_LENGTH,
            tool = %name.chars().take(128).collect::<String>(),
            "a declared tool name is longer than most model providers accept"
        );
    }
    let object = declaration.as_object().ok_or_else(invalid_llm_request)?;
    if object.len() > 4
        || object.keys().any(|key| {
            !matches!(
                key.as_str(),
                "name" | "description" | "parameters" | "response"
            )
        })
        || object
            .get("name")
            .is_some_and(|value| value.as_str() != Some(name))
        || object
            .get("description")
            .is_some_and(|value| value.as_str().is_none_or(|text| !valid_part_text(text)))
        || object
            .get("parameters")
            .is_some_and(|value| !value.is_object())
        || object
            .get("response")
            .is_some_and(|value| !value.is_object())
    {
        return Err(invalid_llm_request());
    }
    Ok(())
}

/// The single leading instruction text: the frozen agent instructions, then
/// the text of each system `Content` and each context note
/// ([`context_note_texts`]) in request order, with a blank line between
/// sections. A system `Content` with a non-text part refuses the request.
fn leading_system_text(
    preamble: Option<&str>,
    instruction: &str,
    contents: &[Content],
) -> Result<String, AdkError> {
    let mut sections = Vec::new();
    if let Some(preamble) = preamble.filter(|preamble| !preamble.is_empty()) {
        sections.push(preamble.to_owned());
    }
    if !instruction.is_empty() {
        sections.push(instruction.to_owned());
    }
    for content in contents {
        let text = if content.role == "system" {
            content
                .parts
                .iter()
                .map(|part| match part {
                    Part::Text { text } => Ok(text.as_str()),
                    _ => Err(invalid_llm_request()),
                })
                .collect::<Result<Vec<_>, _>>()?
                .join("\n")
        } else {
            context_note_texts(content).collect::<Vec<_>>().join("\n")
        };
        let text = text.trim_matches('\n');
        if !text.is_empty() {
            sections.push(text.to_owned());
        }
    }
    Ok(sections.join("\n\n"))
}

/// The text parts of a tool-role `Content`, trimmed of blank lines and
/// without the empty ones: the worker's own context notes
/// ("some tools were left out", "these tools were renamed", seeded by
/// `seed_fresh_session_notices` in agents/session.rs before the model's
/// first turn), never a tool's result, which is always a
/// `Part::FunctionResponse`. #3393: a note answers no tool call, so it is
/// never sent as a `tool` message or a `function_call_output` — OpenAI-family
/// providers refuse a tool message whose id no assistant `tool_calls` entry
/// names, with HTTP 400, on every turn of the session. It is part of the
/// leading instruction instead, a form every provider accepts. The stored
/// event keeps its shape, so a session seeded before this fix is mapped here,
/// at request-build time, on replay.
pub(super) fn context_note_texts(content: &Content) -> impl Iterator<Item = &str> {
    let tool_role = matches!(content.role.as_str(), "function" | "tool");
    content
        .parts
        .iter()
        .filter(move |_| tool_role)
        .filter_map(|part| match part {
            Part::Text { text } => Some(text.trim_matches('\n')),
            _ => None,
        })
        .filter(|text| !text.is_empty())
}

/// True for a tool-role `Content` that carries only context notes and no tool
/// result: it contributes no provider message of its own.
#[must_use]
pub(super) fn is_context_note_only(content: &Content) -> bool {
    matches!(content.role.as_str(), "function" | "tool")
        && content
            .parts
            .iter()
            .all(|part| matches!(part, Part::Text { .. }))
}

/// Append every non-system content as provider messages. Reasoning is
/// replayed within this turn's tool loop only; an earlier turn's never
/// reaches the provider again (issue 1603).
fn append_history_messages(
    contents: &[Content],
    messages: &mut Vec<serde_json::Value>,
) -> Result<(), AdkError> {
    let loop_start = current_loop_start(contents);
    for (index, content) in contents.iter().enumerate() {
        if content.role == "system" || is_context_note_only(content) {
            continue;
        }
        let content = if index < loop_start {
            match without_thinking(content) {
                Some(content) => content,
                None => continue,
            }
        } else {
            std::borrow::Cow::Borrowed(content)
        };
        append_openai_messages(&content, index + 1 == contents.len(), messages)?;
    }
    Ok(())
}

fn append_openai_messages(
    content: &Content,
    is_last: bool,
    messages: &mut Vec<serde_json::Value>,
) -> Result<(), AdkError> {
    match content.role.as_str() {
        "user" => {
            // The bare-string form is for the ONE case it is right for: a last
            // message that is a single text part. A turn carrying an attached
            // image has an image part too, so it takes the array form — which
            // is also the only form that can express one.
            let value = if is_last && let [Part::Text { text }] = content.parts.as_slice() {
                serde_json::Value::String(text.clone())
            } else {
                serde_json::Value::Array(
                    content
                        .parts
                        .iter()
                        .map(|part| match part {
                            Part::Text { text } => {
                                Ok(serde_json::json!({"type": "text", "text": text}))
                            }
                            // #981: the OpenAI-compatible image part, rebuilt
                            // as the data URL the provider expects. The bytes
                            // are re-encoded rather than the original URL
                            // carried through, because what reaches here is a
                            // decoded `Part` — the same part an artifact image
                            // read would produce — and the wire shape must not
                            // depend on which producer built it.
                            Part::InlineData {
                                mime_type, data, ..
                            } if valid_inline_image(mime_type, data) => {
                                let encoded = BASE64_STANDARD.encode(data);
                                Ok(serde_json::json!({
                                    "type": "image_url",
                                    "image_url": {"url": format!("data:{mime_type};base64,{encoded}")},
                                }))
                            }
                            _ => Err(invalid_llm_request()),
                        })
                        .collect::<Result<Vec<_>, _>>()?,
                )
            };
            messages.push(serde_json::json!({"role": "user", "content": value}));
        }
        "model" | "assistant" => messages.push(openai_assistant_message(content)?),
        "function" | "tool" => {
            for part in &content.parts {
                match part {
                    Part::FunctionResponse {
                        function_response,
                        id: Some(id),
                        annotations,
                    } => {
                        let result = serde_json::to_string(&function_response.response)
                            .map_err(|_| invalid_llm_request())?;
                        // ADR-0043 decision 4: tool content is data; ADR-0058
                        // E7.5: the header names the result's recorded step.
                        let result = super::tool_envelope::tool_result_envelope(
                            &function_response.name,
                            &result,
                            annotations.as_ref(),
                        );
                        messages.push(serde_json::json!({
                            "role": "tool",
                            "tool_call_id": id,
                            "content": result,
                        }));
                    }
                    // #3393: a context note is part of the leading
                    // instruction (`context_note_texts`), never an orphan
                    // `tool` message.
                    Part::Text { .. } => {}
                    _ => return Err(invalid_llm_request()),
                }
            }
        }
        _ => return Err(invalid_llm_request()),
    }
    Ok(())
}

fn openai_assistant_message(content: &Content) -> Result<serde_json::Value, AdkError> {
    let mut text = String::new();
    let mut has_text = false;
    let mut reasoning = String::new();
    let mut calls = Vec::new();
    for part in &content.parts {
        match part {
            Part::Text { text: value } => {
                text.push_str(value);
                has_text = true;
            }
            Part::Thinking {
                thinking: value, ..
            } => reasoning.push_str(value),
            Part::FunctionCall {
                name,
                args,
                id: Some(id),
                ..
            } => calls.push(serde_json::json!({
                "id": id,
                "type": "function",
                "function": {"name": name, "arguments": serde_json::to_string(args).map_err(|_| invalid_llm_request())?},
            })),
            _ => return Err(invalid_llm_request()),
        }
    }
    let mut message = serde_json::Map::new();
    message.insert(
        "role".to_owned(),
        serde_json::Value::String("assistant".to_owned()),
    );
    // A streamed answer is stored as one text part per chunk. The provider
    // gets it as one string, the shape of the answer it produced: one block
    // per chunk costs ~30 bytes each on every later turn, and some upstream
    // edges refuse the fragment pattern.
    message.insert(
        "content".to_owned(),
        // Null only when no text part carries the message: an empty text-only
        // answer stays an empty string.
        if text.is_empty() && (!calls.is_empty() || !reasoning.is_empty() || !has_text) {
            serde_json::Value::Null
        } else {
            serde_json::Value::String(text)
        },
    );
    if !reasoning.is_empty() {
        message.insert(
            "reasoning_content".to_owned(),
            serde_json::Value::String(reasoning),
        );
    }
    if !calls.is_empty() {
        message.insert("tool_calls".to_owned(), serde_json::Value::Array(calls));
    }
    Ok(serde_json::Value::Object(message))
}

/// The request's `tools`, each parameter schema in the wire form `profile`
/// accepts (`elitea_agent_runtime::tool_schema`, #2145): the declarations in
/// the request itself stay as the tools built them.
pub(super) fn openai_tools(
    tools: &std::collections::HashMap<String, serde_json::Value>,
    profile: SchemaProfile,
) -> Result<serde_json::Value, AdkError> {
    let mut names = tools.keys().collect::<Vec<_>>();
    names.sort_unstable();
    let values = names
        .into_iter()
        .map(|name| {
            let declaration = tools
                .get(name)
                .and_then(serde_json::Value::as_object)
                .ok_or_else(invalid_llm_request)?;
            let mut function = serde_json::Map::new();
            function.insert("name".to_owned(), serde_json::Value::String(name.clone()));
            if let Some(description) = declaration.get("description") {
                function.insert("description".to_owned(), description.clone());
            }
            function.insert(
                "parameters".to_owned(),
                normalize_tool_schema(
                    declaration
                        .get("parameters")
                        .unwrap_or(&serde_json::Value::Null),
                    profile,
                ),
            );
            Ok(serde_json::json!({"type": "function", "function": function}))
        })
        .collect::<Result<Vec<_>, AdkError>>()?;
    Ok(serde_json::Value::Array(values))
}

pub(super) fn valid_tool_name(value: &str) -> bool {
    bounded_header_text(value, MAX_TOOL_NAME_BYTES)
}

pub(super) fn valid_tool_call_id(value: &str) -> bool {
    bounded_header_text(value, MAX_TOOL_CALL_ID_BYTES)
}

fn instruction_role(model_name: &str) -> &'static str {
    let bytes = model_name.as_bytes();
    if bytes.len() >= 2 && bytes[0] == b'o' && bytes[1].is_ascii_digit() {
        "developer"
    } else {
        "system"
    }
}

/// The generation config the facade admits for `invocation`: the one
/// [`generation_config_matches`] checks every request against. A caller that
/// builds its own request takes it from the bound model, never by hand.
pub(super) fn admitted_generation_config(
    invocation: &ModelFacadeInvocation,
) -> GenerateContentConfig {
    GenerateContentConfig {
        temperature: invocation.temperature,
        max_output_tokens: invocation
            .max_tokens
            .and_then(|value| i32::try_from(value).ok()),
        response_schema: invocation.response_schema.clone(),
        ..GenerateContentConfig::default()
    }
}

fn generation_config_matches(
    config: &GenerateContentConfig,
    invocation: &ModelFacadeInvocation,
) -> bool {
    let admitted = admitted_generation_config(invocation);
    config.temperature == admitted.temperature
        && config.max_output_tokens == admitted.max_output_tokens
        && config.top_p.is_none()
        && config.top_k.is_none()
        && config.frequency_penalty.is_none()
        && config.presence_penalty.is_none()
        && config.seed.is_none()
        && config.top_logprobs.is_none()
        && config.stop_sequences.is_empty()
        && (config.response_schema == invocation.response_schema
            || (invocation.allow_text_continuation && config.response_schema.is_none()))
        && config.cached_content.is_none()
        && extensions_admitted(&config.extensions)
}

/// The extension that asks for an answer without a tool call (#4929): the
/// last permitted step of a run. It is the only extension a request may carry.
fn extensions_admitted(extensions: &serde_json::Map<String, serde_json::Value>) -> bool {
    extensions.is_empty()
        || (extensions.len() == 1
            && extensions
                .get(adk_rust::agent::TOOL_CHOICE_EXTENSION)
                .is_some_and(|value| value.as_str() == Some("none")))
}

/// Whether the request asks that the model calls no tool (#4929). The tool
/// definitions stay in the request: the history holds calls and results that
/// need them on some routes.
pub(super) fn tools_forbidden(request: &LlmRequest) -> bool {
    request.config.as_ref().is_some_and(|config| {
        config
            .extensions
            .get(adk_rust::agent::TOOL_CHOICE_EXTENSION)
            .is_some_and(|value| value.as_str() == Some("none"))
    })
}

/// The wire value of `tool_choice` for a request that carries tools.
fn tool_choice_for(request: &LlmRequest) -> &'static str {
    if tools_forbidden(request) {
        "none"
    } else {
        "auto"
    }
}

fn invalid_llm_request() -> AdkError {
    model_error(
        ErrorCategory::InvalidInput,
        "model_gateway.invalid_request",
        "the ADK model request is outside the admitted ordinary profile",
    )
}

fn build_http_request(
    route: &str,
    body: Bytes,
    billing_project_id: ProjectId,
    token: &str,
    execution_id: &str,
) -> Result<Request<Body>, AdkError> {
    let body_length = body.len();
    let mut request = Request::builder()
        .method(Method::POST)
        .uri(route)
        .version(Version::HTTP_2)
        .body(Body::new(Full::new(body)))
        .map_err(|_| invalid_llm_request())?;
    let headers = request.headers_mut();
    headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
    headers.insert(ACCEPT, HeaderValue::from_static("text/event-stream"));
    headers.insert(
        CONTENT_LENGTH,
        HeaderValue::from_str(&body_length.to_string()).map_err(|_| invalid_llm_request())?,
    );
    headers.insert(
        PROJECT_SELECTOR,
        HeaderValue::from_str(&billing_project_id.to_string())
            .map_err(|_| invalid_llm_request())?,
    );
    headers.insert(
        EXECUTION_ID_HEADER,
        HeaderValue::from_str(execution_id).map_err(|_| invalid_llm_request())?,
    );
    let mut bearer = Zeroizing::new(String::with_capacity(BEARER_PREFIX.len() + token.len()));
    bearer.push_str(BEARER_PREFIX);
    bearer.push_str(token);
    let mut authorization =
        HeaderValue::from_str(bearer.as_str()).map_err(|_| invalid_llm_request())?;
    authorization.set_sensitive(true);
    headers.insert(AUTHORIZATION, authorization);
    Ok(request)
}

/// The most of a 402 body the worker reads to learn the refusing budget.
const MAX_BUDGET_REFUSAL_BYTES: usize = 4096;

/// The most characters of a provider rejection message the worker logs.
const MAX_REJECTION_DETAIL_CHARS: usize = 240;

/// True for the client-error statuses that `validate_response_head` reports as
/// the generic `model_gateway.rejected` (400, 404, 413, 422 ...).
pub(super) fn is_generic_rejection(status: StatusCode) -> bool {
    elitea_llm_wire::refusal::is_generic_rejection(status.as_u16())
}

/// Demo issue 1: a provider rejection (for example vLLM's
/// "System message must be at the beginning.") reached operators only as
/// `model_gateway.rejected`. Read at most `MAX_BUDGET_REFUSAL_BYTES` of the
/// body, take `error.message`, and log a bounded, single-line copy for
/// operators. The detail never enters the returned error, the SSE stream or a
/// durable message: provider text is not a safe caller-facing value.
pub(super) async fn rejection_with_detail(
    response: Response<Body>,
    read_timeout: Duration,
) -> AdkError {
    let (status, bytes) = read_rejection(response, read_timeout).await;
    rejection_error(status, &bytes)
}

/// The status and the bounded body of a provider rejection.
pub(super) async fn read_rejection(
    response: Response<Body>,
    read_timeout: Duration,
) -> (u16, Bytes) {
    let status = response.status().as_u16();
    let body = http_body_util::Limited::new(response.into_body(), MAX_BUDGET_REFUSAL_BYTES);
    let bytes = match timeout(read_timeout, body.collect()).await {
        Ok(Ok(collected)) => collected.to_bytes(),
        _ => Bytes::new(),
    };
    (status, bytes)
}

/// The error of a provider rejection already read ([`read_rejection`]).
pub(super) fn rejection_error(status: u16, bytes: &Bytes) -> AdkError {
    let bytes = bytes.clone();
    // A content guardrail's block (ADR-0043) is its own code: the chat tells
    // the person which control refused the message instead of a generic
    // rejection. Only the fact is kept; the body, which names the guardrail
    // and its labels, is not forwarded.
    if status == 400 && elitea_llm_wire::refusal::is_guardrail_block(&bytes) {
        return model_error(
            ErrorCategory::InvalidInput,
            elitea_llm_wire::refusal::GUARDRAIL_BLOCKED_CODE,
            "the model gateway blocked the content",
        );
    }
    if let Some(detail) = rejection_detail(&bytes) {
        tracing::warn!(
            event = "model_gateway_rejected_detail",
            status,
            detail = %detail,
        );
    }
    model_error(
        ErrorCategory::InvalidInput,
        "model_gateway.rejected",
        "the model gateway rejected the admitted request",
    )
}

/// The bounded operator copy of `error.message` (or a bare string `error`):
/// one line, control characters as spaces, trimmed.
pub(super) fn rejection_detail(body: &[u8]) -> Option<String> {
    elitea_llm_wire::refusal::rejection_detail(
        body,
        MessageShapes::ErrorOnly,
        Detail::SingleLine {
            max_chars: MAX_REJECTION_DETAIL_CHARS,
        },
    )
}

/// Classify a 402 budget refusal by the scope the gateway names (#6732).
///
/// The gateway's own gate writes
/// `{"error":{"type":"budget_exceeded","code":...,"scope":"project"|"member"}}`
/// (`budget_gate.go`). A provider's quota or billing refusal reaches the worker
/// as the same type and `insufficient_quota` code, but with no `scope`, so only
/// `scope` (or the gate-only member code) names a ceiling. Every other budget
/// body keeps the unscoped refusal, which points at provider billing too.
/// Only the scope leaves this function; the body itself is never logged or
/// forwarded. A body that cannot be read in time, is larger than
/// `MAX_BUDGET_REFUSAL_BYTES`, or does not have that shape keeps the unscoped
/// refusal. Both facades (OpenAI-compatible and native Anthropic) call it.
pub(super) async fn budget_refusal(response: Response<Body>, read_timeout: Duration) -> AdkError {
    let body = http_body_util::Limited::new(response.into_body(), MAX_BUDGET_REFUSAL_BYTES);
    let bytes = match timeout(read_timeout, body.collect()).await {
        Ok(Ok(collected)) => collected.to_bytes(),
        _ => Bytes::new(),
    };
    budget_refusal_error(&bytes)
}

pub(super) fn budget_refusal_error(body: &[u8]) -> AdkError {
    budget_error(elitea_llm_wire::refusal::budget_scope(body))
}

/// The refusal of the budget `scope` names. A provider's own quota refusal
/// carries the scope `provider`; one without a scope (an older gateway) is
/// unscoped. No ceiling of this platform refused either.
fn budget_error(scope: BudgetScope) -> AdkError {
    model_error(
        ErrorCategory::InvalidInput,
        Refusal::BudgetExhausted(scope).code(),
        match scope {
            BudgetScope::Member => "the member model budget is exhausted",
            BudgetScope::Project => "the project model budget is exhausted",
            BudgetScope::Provider => {
                "the model provider refused the request because of its own quota or billing"
            }
            BudgetScope::Unscoped => "the model budget is exhausted",
        },
    )
}

const MAX_RETRY_AFTER_HEADER_BYTES: usize = 64;
const RETRY_AFTER_CAP_MS: u64 =
    elitea_agent_runtime::graph::node_settings::MAX_WAIT_BETWEEN_TRIES_MS;

/// Parse a bounded `retry-after-ms` or standard HTTP `Retry-After` header
/// (delta-seconds or RFC 2822 / IMF-fixdate) into milliseconds (5b-2).
///
/// Values above `MAX_WAIT_BETWEEN_TRIES_MS` saturate to
/// `MAX_WAIT_BETWEEN_TRIES_MS + 1` so callers distinguish "exceeds cap" (fail
/// typed without waiting past cap) from "absent/malformed" (`None`).
pub(super) fn parse_retry_after_ms(
    headers: &HeaderMap,
    now: chrono::DateTime<chrono::Utc>,
) -> Option<u64> {
    let cap_sentinel = |ms: u64| ms.min(RETRY_AFTER_CAP_MS.saturating_add(1));
    if let Some(raw) = single_optional_bounded_header(headers, "retry-after-ms") {
        let trimmed = raw.trim();
        if !trimmed.is_empty() && trimmed.bytes().all(|byte| byte.is_ascii_digit()) {
            let ms = trimmed.parse::<u64>().unwrap_or(u64::MAX);
            return Some(cap_sentinel(ms));
        }
    }
    let raw = single_optional_bounded_header(headers, http::header::RETRY_AFTER.as_str())?;
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return None;
    }
    if trimmed.bytes().all(|byte| byte.is_ascii_digit()) {
        let secs = trimmed.parse::<u64>().unwrap_or(u64::MAX);
        return Some(cap_sentinel(secs.saturating_mul(1_000)));
    }
    let target = chrono::DateTime::parse_from_rfc2822(trimmed).ok()?;
    let delta_ms = target
        .with_timezone(&chrono::Utc)
        .signed_duration_since(now)
        .num_milliseconds();
    Some(cap_sentinel(u64::try_from(delta_ms).unwrap_or(0)))
}

fn single_optional_bounded_header<'a>(headers: &'a HeaderMap, name: &str) -> Option<&'a str> {
    let mut values = headers.get_all(name).iter();
    let value = values.next()?;
    if values.next().is_some() || value.len() > MAX_RETRY_AFTER_HEADER_BYTES {
        return None;
    }
    value.to_str().ok()
}

pub(super) fn validate_response_head(response: &Response<Body>) -> Result<(), AdkError> {
    if response.version() != Version::HTTP_2 {
        return Err(model_error(
            ErrorCategory::Unavailable,
            "model_gateway.http_version",
            "the model gateway did not negotiate HTTP/2",
        ));
    }
    if let Some(refusal) = Refusal::from_status(response.status().as_u16()) {
        let (category, message) = match refusal {
            Refusal::Unauthorized => (
                ErrorCategory::Unauthorized,
                "the model gateway rejected the execution credential",
            ),
            Refusal::Forbidden => (
                ErrorCategory::Forbidden,
                "the model gateway rejected the execution project",
            ),
            Refusal::UpstreamTimeout => (ErrorCategory::Timeout, "the model gateway timed out"),
            Refusal::RateLimited => (
                ErrorCategory::RateLimited,
                "the model gateway rate limit was reached",
            ),
            // The head alone names no scope; `budget_refusal` reads the body.
            Refusal::BudgetExhausted(_) => return Err(budget_error(BudgetScope::Unscoped)),
            Refusal::Conflict => (
                ErrorCategory::Unavailable,
                "the model gateway reported a retryable conflict",
            ),
            Refusal::Unavailable => (
                ErrorCategory::Unavailable,
                "the model gateway is unavailable",
            ),
            Refusal::Rejected => (
                ErrorCategory::InvalidInput,
                "the model gateway rejected the admitted request",
            ),
        };
        let mut error = model_error(category, refusal.code(), message);
        if matches!(refusal, Refusal::RateLimited | Refusal::Unavailable)
            && let Some(retry_after_ms) =
                parse_retry_after_ms(response.headers(), chrono::Utc::now())
        {
            error.retry.retry_after_ms = Some(retry_after_ms);
        }
        return Err(error);
    }
    let media_type = single_header(response.headers(), &CONTENT_TYPE)?;
    if !media_type
        .split(';')
        .next()
        .is_some_and(|value| value.trim().eq_ignore_ascii_case("text/event-stream"))
    {
        return Err(model_error(
            ErrorCategory::Unavailable,
            "model_gateway.response_type",
            "the model gateway response type is malformed",
        ));
    }
    Ok(())
}

fn single_header<'a>(headers: &'a HeaderMap, name: &HeaderName) -> Result<&'a str, AdkError> {
    let mut values = headers.get_all(name).iter();
    let value = values.next().ok_or_else(|| {
        model_error(
            ErrorCategory::Unavailable,
            "model_gateway.response_header_missing",
            "the model gateway response metadata is missing",
        )
    })?;
    if values.next().is_some() {
        return Err(model_error(
            ErrorCategory::Unavailable,
            "model_gateway.response_header_ambiguous",
            "the model gateway response metadata is ambiguous",
        ));
    }
    value.to_str().map_err(|_| {
        model_error(
            ErrorCategory::Unavailable,
            "model_gateway.response_header_invalid",
            "the model gateway response metadata is malformed",
        )
    })
}

fn model_response_stream(
    mut response: Response<Body>,
    idle_timeout: Duration,
    max_event_bytes: usize,
    max_stream_bytes: usize,
    max_events: usize,
    allowed_tools: super::tool_surface::AdmittedTools,
    completion: Arc<Mutex<CompletionState>>,
) -> LlmResponseStream {
    Box::pin(try_stream! {
        let mut parser = gateway_sse_splitter(max_event_bytes, max_stream_bytes, max_events, true);
        let mut state = OpenAiStreamState::new(allowed_tools);
        let mut saw_done = false;
        loop {
            let chunk = next_response_chunk(&mut response, idle_timeout).await?;
            let input_finished = chunk.is_none();
            if let Some(chunk) = chunk {
                parser.push(&chunk).map_err(sse_error)?;
            } else {
                parser.finish();
            }
            // An OpenAI-compatible stream never names its events: the
            // splitter refuses one (`reject_event_types`) as `invalid_sse`.
            while let Some(event) = parser.next_event().map_err(sse_error)? {
                match parse_sse_event(&event.data)? {
                    StrictChunk::Delta(delta) => {
                        if saw_done || state.is_terminal() {
                            Err(model_error(
                                ErrorCategory::Unavailable,
                                "model_gateway.event_after_completion",
                                "the model gateway emitted an event after completion",
                            ))?;
                        }
                        if let Some(model_response) = state.apply(delta)? {
                            yield model_response;
                        }
                    }
                    StrictChunk::Done => {
                        if saw_done || !state.is_terminal() {
                            Err(model_error(
                                ErrorCategory::Unavailable,
                                "model_gateway.done_before_completion",
                                "the model gateway ended before a completed response",
                            ))?;
                        }
                        saw_done = true;
                    }
                    StrictChunk::Usage(usage) if !saw_done => state.record_usage(usage),
                    StrictChunk::Usage(_) => Err(model_error(
                        ErrorCategory::Unavailable,
                        "model_gateway.event_after_completion",
                        "the model gateway emitted an event after completion",
                    ))?,
                }
            }
            if input_finished {
                break;
            }
        }
        if !saw_done {
            Err(model_error(
                ErrorCategory::Unavailable,
                "model_gateway.incomplete_stream",
                "the model gateway stream ended before completion",
            ))?;
        }
        let (terminal, completed_text) = state.finish()?;
        if let Some(mut completed_text) = completed_text {
            record_completion(&mut completed_text, &completion, terminal.finish_reason == Some(FinishReason::MaxTokens))?;
        }
        yield terminal;
    })
}

pub(super) async fn next_response_chunk(
    response: &mut Response<Body>,
    idle_timeout: Duration,
) -> Result<Option<Bytes>, AdkError> {
    let Some(frame) = timeout(idle_timeout, response.body_mut().frame())
        .await
        .map_err(|_| {
            model_error(
                ErrorCategory::Timeout,
                "model_gateway.stream_idle_timeout",
                "the model gateway stream became idle",
            )
        })?
    else {
        return Ok(None);
    };
    let frame = frame.map_err(|_| {
        model_error(
            ErrorCategory::Unavailable,
            "model_gateway.stream_transport",
            "the model gateway stream was interrupted",
        )
    })?;
    frame.into_data().map(Some).map_err(|_| {
        model_error(
            ErrorCategory::Unavailable,
            "model_gateway.stream_trailers",
            "the model gateway stream contains unexpected trailers",
        )
    })
}

fn record_response(
    response: &LlmResponse,
    accumulated: &mut String,
    semantic_bytes: &mut usize,
) -> Result<(), AdkError> {
    if let Some(content) = &response.content {
        for part in &content.parts {
            let part_bytes = match part {
                Part::Text { text } => text.len(),
                Part::Thinking { thinking, .. } => thinking.len(),
                _ => 0,
            };
            *semantic_bytes = semantic_bytes
                .checked_add(part_bytes)
                .ok_or_else(model_output_too_large)?;
            if *semantic_bytes > MAX_COMPLETION_BYTES {
                return Err(model_output_too_large());
            }
            if let Part::Text { text } = part {
                accumulated.push_str(text);
            }
        }
    }
    Ok(())
}

fn record_completion(
    accumulated: &mut String,
    completion: &Arc<Mutex<CompletionState>>,
    output_limited: bool,
) -> Result<(), AdkError> {
    let mut state = completion.lock().map_err(|_| {
        model_error(
            ErrorCategory::Internal,
            "model_gateway.completion_state",
            "the model completion state is unavailable",
        )
    })?;
    if (state.value.is_some() && !state.output_limited) || state.consumed {
        return Err(model_error(
            ErrorCategory::Internal,
            "model_gateway.completion_reused",
            "the model completion was produced more than once",
        ));
    }
    state.value = Some(std::mem::take(accumulated));
    state.output_limited = output_limited;
    Ok(())
}

fn model_output_too_large() -> AdkError {
    model_error(
        ErrorCategory::InvalidInput,
        "model_gateway.output_too_large",
        "the model output exceeds its approved limit",
    )
}

/// The worker's strict SSE splitter over the gateway's caps: a line, like an
/// event, is bounded by `max_event_bytes`.
pub(super) fn gateway_sse_splitter(
    max_event_bytes: usize,
    max_stream_bytes: usize,
    max_events: usize,
    reject_event_types: bool,
) -> SseSplitter {
    SseSplitter::new(SseOptions {
        limits: SseLimits {
            max_line_bytes: max_event_bytes,
            max_event_bytes,
            max_stream_bytes,
            max_events,
        },
        dialect: SseDialect::Strict,
        reject_event_types,
    })
}

/// The data-free error of a refused stream.
pub(super) fn sse_error(error: SseError) -> AdkError {
    match error {
        SseError::LineTooLong | SseError::EventTooLarge => event_too_large(),
        SseError::StreamTooLarge => stream_too_large(),
        SseError::TooManyEvents => too_many_events(),
        SseError::Malformed | SseError::UnexpectedEventType | SseError::NotUtf8 => invalid_sse(),
    }
}

fn parse_sse_event(bytes: &[u8]) -> Result<StrictChunk, AdkError> {
    parse_strict_chunk(bytes, &TOOL_CALL_LIMITS, MAX_USAGE_COUNT).map_err(|error| match error {
        ChunkError::ProviderError => model_error(
            ErrorCategory::Unavailable,
            "model_gateway.provider_error",
            "the model provider reported an error",
        ),
        ChunkError::Malformed => invalid_sse(),
        ChunkError::LegacyFunctionCall => legacy_function_call(),
        ChunkError::TooManyToolCalls => model_output_too_large(),
    })
}

// Compatible usage counters are cumulative per request. Cached and reasoning
// tokens are breakdowns, not additional prompt or completion tokens. The
// strict reader bounds every count by `MAX_USAGE_COUNT`, and an invalid
// `usage` reads as none: it is optional telemetry, and cannot invalidate an
// answer or become an authoritative context measurement.
fn adk_usage(usage: Usage) -> Option<adk_rust::UsageMetadata> {
    let count = |value: u64| i32::try_from(value).ok();
    let breakdown = |value: Option<u64>| value.map_or(Some(None), |value| count(value).map(Some));
    Some(adk_rust::UsageMetadata {
        prompt_token_count: count(usage.prompt_tokens)?,
        candidates_token_count: count(usage.completion_tokens)?,
        total_token_count: count(usage.total_tokens)?,
        cache_read_input_token_count: breakdown(usage.cached_tokens)?,
        thinking_token_count: breakdown(usage.reasoning_tokens)?,
        ..adk_rust::UsageMetadata::default()
    })
}

fn legacy_function_call() -> AdkError {
    model_error(
        ErrorCategory::Unsupported,
        "model_gateway.legacy_function_call",
        "the model returned an unsupported legacy function call",
    )
}

fn tool_call_error(error: &ToolCallError) -> AdkError {
    match error {
        ToolCallError::TooManyCalls { .. } | ToolCallError::ArgumentsTooLarge => {
            model_output_too_large()
        }
        ToolCallError::LegacyFunctionCall => legacy_function_call(),
        _ => invalid_tool_call(),
    }
}

struct OpenAiStreamState {
    usage: Option<adk_rust::UsageMetadata>,
    allowed_tools: super::tool_surface::AdmittedTools,
    tool_calls: ToolCallAssembler,
    accumulated_text: String,
    /// Text held back while it can still be a call written as text.
    hold: super::text_call::TextHold,
    semantic_bytes: usize,
    terminal: Option<LlmResponse>,
    completed_text: Option<String>,
    /// A partial response with semantic parts (text or reasoning) already
    /// left the facade: the person has seen output of this model call, so the
    /// replay layer's repair (`replay_history::recovery`) no longer applies.
    emitted: bool,
}

impl OpenAiStreamState {
    fn new(allowed_tools: super::tool_surface::AdmittedTools) -> Self {
        Self {
            usage: None,
            hold: super::text_call::TextHold::new(allowed_tools.offers_call_tool()),
            allowed_tools,
            tool_calls: ToolCallAssembler::new(ToolCallProfile::Strict, TOOL_CALL_LIMITS),
            accumulated_text: String::new(),
            semantic_bytes: 0,
            terminal: None,
            completed_text: None,
            emitted: false,
        }
    }

    const fn is_terminal(&self) -> bool {
        self.terminal.is_some()
    }

    fn apply(&mut self, delta: OpenAiDelta) -> Result<Option<LlmResponse>, AdkError> {
        if self.terminal.is_some() {
            return Err(invalid_sse());
        }
        self.record_usage(delta.usage);
        let mut parts = Vec::with_capacity(delta.tool_calls.len().saturating_add(2));
        if let Some(reasoning) = delta.reasoning.filter(|value| !value.is_empty()) {
            self.add_semantic_bytes(reasoning.len())?;
            parts.push(Part::Thinking {
                thinking: reasoning,
                signature: None,
            });
        }
        if let Some(content) = delta.content.filter(|value| !value.is_empty()) {
            self.add_semantic_bytes(content.len())?;
            self.accumulated_text.push_str(&content);
            if let Some(text) = self.hold.push(&content) {
                parts.push(Part::Text { text });
            }
        }
        for call in delta.tool_calls {
            self.tool_calls
                .apply(call)
                .map_err(|error| tool_call_error(&error))?;
        }
        let Some(finish) = delta.finish else {
            self.emitted |= !parts.is_empty();
            return Ok((!parts.is_empty()).then(|| LlmResponse {
                content: Some(Content {
                    role: "model".to_owned(),
                    parts,
                }),
                partial: true,
                ..LlmResponse::default()
            }));
        };

        let written = self.end_hold(finish, &mut parts);
        let mut has_tool_calls = matches!(finish, OpenAiFinish::ToolCalls);
        if has_tool_calls {
            let (calls, rejected) = self.finish_tool_calls()?;
            if let Some(name) = rejected.filter(|_| calls.is_empty()) {
                // Issue 3050: every call was outside the admitted toolset and
                // the answer already streamed. The turn ends on that answer
                // and a note, not as a failure.
                has_tool_calls = false;
                let note = super::model_facade::unadmitted_tool_note(
                    &name,
                    !self.accumulated_text.is_empty(),
                );
                self.add_semantic_bytes(note.len())?;
                self.accumulated_text.push_str(&note);
                parts.push(Part::Text { text: note });
            }
            parts.extend(calls);
        } else if !self.tool_calls.is_empty() {
            return Err(invalid_sse());
        }
        if let Some(call) = written {
            parts.push(call);
            has_tool_calls = true;
        }
        let finish_reason = match finish {
            OpenAiFinish::Stop | OpenAiFinish::ToolCalls => FinishReason::Stop,
            OpenAiFinish::Length => FinishReason::MaxTokens,
            OpenAiFinish::ContentFilter => FinishReason::Safety,
            OpenAiFinish::Other => FinishReason::Other,
            // The strict reader refuses the chunk before it gets here.
            OpenAiFinish::FunctionCall => return Err(legacy_function_call()),
        };
        let completed_text = std::mem::take(&mut self.accumulated_text);
        self.completed_text = (!has_tool_calls).then_some(completed_text);
        self.terminal = Some(LlmResponse {
            content: (!parts.is_empty()).then_some(Content {
                role: "model".to_owned(),
                parts,
            }),
            finish_reason: Some(finish_reason),
            partial: false,
            // A function call closes this provider response, not the agent
            // turn: ADK must execute the tool and ask the model again.
            turn_complete: !has_tool_calls,
            ..LlmResponse::default()
        });
        Ok(None)
    }

    /// The answer ends: text still held is shown, unless all of it is a call
    /// written as text, which becomes a refused call (nothing in it runs).
    fn end_hold(&mut self, finish: OpenAiFinish, parts: &mut Vec<Part>) -> Option<Part> {
        if !self.hold.holding() {
            return None;
        }
        let whole = matches!(finish, OpenAiFinish::Stop) && self.tool_calls.is_empty();
        let call = whole
            .then(|| self.allowed_tools.correction_for(self.hold.text()))
            .flatten();
        let held = self.hold.take();
        if call.is_some() {
            self.accumulated_text.clear();
        } else {
            parts.push(Part::Text { text: held });
        }
        call
    }

    fn record_usage(&mut self, usage: Option<Usage>) {
        if let Some(usage) = usage.and_then(adk_usage) {
            self.usage = Some(usage);
        }
    }

    fn add_semantic_bytes(&mut self, bytes: usize) -> Result<(), AdkError> {
        self.semantic_bytes = self
            .semantic_bytes
            .checked_add(bytes)
            .ok_or_else(model_output_too_large)?;
        if self.semantic_bytes > MAX_COMPLETION_BYTES {
            return Err(model_output_too_large());
        }
        Ok(())
    }

    /// The assembled calls, in index order, and the name of the first call
    /// outside the admitted toolset that was dropped. Each is checked as it
    /// comes — its id (present, unique), then an admitted tool, then
    /// JSON-object arguments — so the first failing call decides the error.
    ///
    /// A call outside the admitted toolset is never emitted. Before any
    /// output left the facade it is refused (`TOOL_NOT_ADMITTED_CODE`), which
    /// the replay layer repairs once by asking again. After output streamed
    /// that repair cannot run (it would repeat what the person read), so the
    /// call is dropped instead (issue 3050): the admitted calls next to it
    /// run, and with none the turn ends on the streamed answer.
    fn finish_tool_calls(&mut self) -> Result<(Vec<Part>, Option<String>), AdkError> {
        let assembler = std::mem::replace(
            &mut self.tool_calls,
            ToolCallAssembler::new(ToolCallProfile::Strict, TOOL_CALL_LIMITS),
        );
        let mut calls = Vec::new();
        let mut rejected = None;
        for call in assembler.finish().map_err(|_| invalid_tool_call())? {
            let mut call = call.map_err(|_| invalid_tool_call())?;
            call.name = self.allowed_tools.salvage_name(call.name);
            if !self.allowed_tools.contains(&call.name) {
                super::model_facade::signal_undeclared_call(&call.name);
                if !self.emitted {
                    tracing::warn!(
                        event = "model_tool_not_admitted",
                        tool_name = %super::model_facade::noted_tool_name(&call.name),
                        "refused a model tool call outside the admitted toolset"
                    );
                    return Err(model_error(
                        ErrorCategory::Unsupported,
                        super::model_facade::TOOL_NOT_ADMITTED_CODE,
                        "the model requested a tool outside the admitted toolset",
                    ));
                }
                tracing::warn!(
                    event = "model_tool_not_admitted_dropped",
                    tool_name = %super::model_facade::noted_tool_name(&call.name),
                    "dropped a model tool call outside the admitted toolset after streamed output"
                );
                rejected.get_or_insert(call.name);
                continue;
            }
            let args: serde_json::Value =
                serde_json::from_str(&call.arguments).map_err(|_| invalid_tool_call())?;
            if !args.is_object() {
                return Err(invalid_tool_call());
            }
            // ADR-0073: a valid `call_tool` is the call of the tool it names.
            let (name, args) = self.allowed_tools.read_call(&call.id, call.name, args);
            calls.push(Part::FunctionCall {
                name,
                args,
                id: Some(call.id),
                thought_signature: None,
            });
        }
        Ok((calls, rejected))
    }

    fn finish(mut self) -> Result<(LlmResponse, Option<String>), AdkError> {
        let mut terminal = self.terminal.take().ok_or_else(|| {
            model_error(
                ErrorCategory::Unavailable,
                "model_gateway.incomplete_stream",
                "the model gateway stream ended before completion",
            )
        })?;
        terminal.usage_metadata = self.usage.take();
        Ok((terminal, self.completed_text.take()))
    }
}

fn encode_responses_request_body(
    request: &LlmRequest,
    stream: bool,
    invocation: &ModelFacadeInvocation,
) -> Result<Vec<u8>, AdkError> {
    // #4229: a tool's image is sent as a picture after the tool messages.
    let rendered = super::tool_images::rendered(request);
    let request: &LlmRequest = &rendered;
    let contents = validate_llm_request(request, stream, invocation)?;
    let instructions = leading_system_text(
        invocation.preamble.as_deref(),
        &invocation.system_instruction,
        contents,
    )?;
    let mut input = Vec::new();
    for content in contents {
        if content.role == "system" || is_context_note_only(content) {
            continue;
        }
        // Strip historical thinking blocks before encoding Responses input so
        // earlier reasoning summaries never bloat subsequent turns.
        let Some(clean) = without_thinking(content) else {
            continue;
        };
        append_responses_input(&clean, &mut input)?;
    }

    let mut body = serde_json::Map::new();
    body.insert(
        "model".to_owned(),
        serde_json::Value::String(invocation.model_name.clone()),
    );
    if !instructions.is_empty() {
        body.insert(
            "instructions".to_owned(),
            serde_json::Value::String(instructions),
        );
    }
    body.insert("input".to_owned(), serde_json::Value::Array(input));
    body.insert("stream".to_owned(), serde_json::Value::Bool(stream));

    if !request.tools.is_empty() {
        body.insert(
            "tools".to_owned(),
            responses_tools(
                &request.tools,
                SchemaProfile::for_model(&invocation.model_name),
            )?,
        );
        if tools_forbidden(request) {
            body.insert(
                "tool_choice".to_owned(),
                serde_json::Value::String("none".to_owned()),
            );
        }
    }

    insert_responses_generation_options(&mut body, request, invocation);
    serde_json::to_vec(&serde_json::Value::Object(body)).map_err(|_| invalid_llm_request())
}

fn insert_responses_generation_options(
    body: &mut serde_json::Map<String, serde_json::Value>,
    request: &LlmRequest,
    invocation: &ModelFacadeInvocation,
) {
    let auto_budget = invocation
        .context_budget
        .filter(|_| invocation.max_tokens.is_none());
    if let Some(max_tokens) = invocation
        .max_tokens
        .or_else(|| auto_budget.map(|budget| budget.limits.max_output_tokens))
    {
        body.insert(
            "max_output_tokens".to_owned(),
            serde_json::Value::Number(serde_json::Number::from(max_tokens)),
        );
    }

    let control = invocation.reasoning_control(false);
    // On /llm/v1/responses GPT-5.x / o-series support thinking beside tools
    // with `summary: "auto"`, so Chat-Completions-only `off_with_tools` is lifted.
    let responses_reasoning = invocation.reasoning.map(|r| r.with_off_with_tools(false));
    let step = crate::agents::thinking::step_for_request(
        invocation
            .reasoning_effort
            .map(ModelReasoningEffort::thinking),
        responses_reasoning,
        request,
    );
    let mut reasoning_active = false;
    match step {
        Some(step) => match openai_form(control, step) {
            OpenAiThinking::ReasoningEffort("none") => {
                body.insert(
                    "reasoning".to_owned(),
                    serde_json::json!({
                        "effort": "none",
                    }),
                );
            }
            OpenAiThinking::ReasoningEffort(effort) => {
                reasoning_active = true;
                body.insert(
                    "reasoning".to_owned(),
                    serde_json::json!({
                        "effort": effort,
                        "summary": "auto",
                    }),
                );
            }
            OpenAiThinking::Nothing if control == ReasoningControl::FixedOn => {
                reasoning_active = true;
                body.insert(
                    "reasoning".to_owned(),
                    serde_json::json!({
                        "summary": "auto",
                    }),
                );
            }
            OpenAiThinking::Nothing | OpenAiThinking::EnableThinking(_) => {}
        },
        None if !matches!(
            control,
            ReasoningControl::FixedOff | ReasoningControl::Toggle
        ) =>
        {
            reasoning_active = true;
            body.insert(
                "reasoning".to_owned(),
                serde_json::json!({
                    "summary": "auto",
                }),
            );
        }
        None => {}
    }
    if let Some(temperature) = invocation.temperature
        && !invocation.temperature_conflicts(control)
        && !reasoning_active
    {
        body.insert("temperature".to_owned(), serde_json::json!(temperature));
    }

    if let Some(schema) = invocation.response_schema.as_ref() {
        body.insert(
            "text".to_owned(),
            serde_json::json!({
                "format": {
                    "type": "json_schema",
                    "name": "response",
                    "strict": true,
                    "schema": response_format_schema(schema),
                }
            }),
        );
    }
}

fn append_responses_input(
    content: &Content,
    input: &mut Vec<serde_json::Value>,
) -> Result<(), AdkError> {
    match content.role.as_str() {
        "user" => {
            let parts = content
                .parts
                .iter()
                .map(|part| match part {
                    Part::Text { text } => Ok(serde_json::json!({
                        "type": "input_text",
                        "text": text,
                    })),
                    Part::InlineData {
                        mime_type, data, ..
                    } if valid_inline_image(mime_type, data) => {
                        let encoded = BASE64_STANDARD.encode(data);
                        Ok(serde_json::json!({
                            "type": "input_image",
                            "image_url": format!("data:{mime_type};base64,{encoded}"),
                        }))
                    }
                    _ => Err(invalid_llm_request()),
                })
                .collect::<Result<Vec<_>, _>>()?;
            input.push(serde_json::json!({
                "type": "message",
                "role": "user",
                "content": parts,
            }));
        }
        "model" | "assistant" => {
            let mut text = String::new();
            let mut calls = Vec::new();
            for part in &content.parts {
                match part {
                    Part::Text { text: value } => text.push_str(value),
                    Part::Thinking { .. } => {}
                    Part::FunctionCall {
                        name,
                        args,
                        id: Some(id),
                        ..
                    } => {
                        calls.push(serde_json::json!({
                            "type": "function_call",
                            "call_id": id,
                            "name": name,
                            "arguments": serde_json::to_string(args).map_err(|_| invalid_llm_request())?,
                        }));
                    }
                    _ => return Err(invalid_llm_request()),
                }
            }
            if !text.is_empty() {
                input.push(serde_json::json!({
                    "type": "message",
                    "role": "assistant",
                    "content": [{
                        "type": "output_text",
                        "text": text,
                    }],
                }));
            }
            input.extend(calls);
        }
        "function" | "tool" => {
            for part in &content.parts {
                match part {
                    Part::FunctionResponse {
                        function_response,
                        id: Some(id),
                        annotations,
                    } => {
                        let result = serde_json::to_string(&function_response.response)
                            .map_err(|_| invalid_llm_request())?;
                        let wrapped = super::tool_envelope::tool_result_envelope(
                            &function_response.name,
                            &result,
                            annotations.as_ref(),
                        );
                        input.push(serde_json::json!({
                            "type": "function_call_output",
                            "call_id": id,
                            "output": wrapped,
                        }));
                    }
                    // #3393: a context note is part of `instructions`
                    // (`context_note_texts`), never an orphan
                    // `function_call_output`.
                    Part::Text { .. } => {}
                    _ => return Err(invalid_llm_request()),
                }
            }
        }
        _ => return Err(invalid_llm_request()),
    }
    Ok(())
}

fn responses_tools(
    tools: &std::collections::HashMap<String, serde_json::Value>,
    profile: SchemaProfile,
) -> Result<serde_json::Value, AdkError> {
    let mut names = tools.keys().collect::<Vec<_>>();
    names.sort_unstable();
    let values = names
        .into_iter()
        .map(|name| {
            let declaration = tools
                .get(name)
                .and_then(serde_json::Value::as_object)
                .ok_or_else(invalid_llm_request)?;
            let mut tool = serde_json::Map::new();
            tool.insert(
                "type".to_owned(),
                serde_json::Value::String("function".to_owned()),
            );
            tool.insert("name".to_owned(), serde_json::Value::String(name.clone()));
            if let Some(description) = declaration.get("description") {
                tool.insert("description".to_owned(), description.clone());
            }
            tool.insert(
                "parameters".to_owned(),
                normalize_tool_schema(
                    declaration
                        .get("parameters")
                        .unwrap_or(&serde_json::Value::Null),
                    profile,
                ),
            );
            Ok(serde_json::Value::Object(tool))
        })
        .collect::<Result<Vec<_>, AdkError>>()?;
    Ok(serde_json::Value::Array(values))
}

struct ResponsesToolCallBuf {
    call_id: String,
    name: String,
    arguments: String,
    saw_delta: bool,
}

struct ResponsesStreamState {
    allowed_tools: super::tool_surface::AdmittedTools,
    /// The declared parameter types, to decode JSON-text arguments (#3927).
    argument_types: super::tool_argument_types::DeclaredArgumentTypes,
    tool_calls: std::collections::BTreeMap<usize, ResponsesToolCallBuf>,
    accumulated_text: String,
    /// Text held back while it can still be a call written as text.
    hold: super::text_call::TextHold,
    saw_reasoning_delta: bool,
    emitted_reasoning: String,
    emitted_reasoning_parts: Vec<String>,
    semantic_bytes: usize,
    emitted: bool,
    usage: Option<adk_rust::UsageMetadata>,
    terminal: Option<LlmResponse>,
    completed_text: Option<String>,
}

impl ResponsesStreamState {
    fn new(
        allowed_tools: super::tool_surface::AdmittedTools,
        argument_types: super::tool_argument_types::DeclaredArgumentTypes,
    ) -> Self {
        Self {
            hold: super::text_call::TextHold::new(allowed_tools.offers_call_tool()),
            allowed_tools,
            argument_types,
            tool_calls: std::collections::BTreeMap::new(),
            accumulated_text: String::new(),
            saw_reasoning_delta: false,
            emitted_reasoning: String::new(),
            emitted_reasoning_parts: Vec::new(),
            semantic_bytes: 0,
            emitted: false,
            usage: None,
            terminal: None,
            completed_text: None,
        }
    }

    fn is_terminal(&self) -> bool {
        self.terminal.is_some()
    }

    fn add_semantic_bytes(&mut self, bytes: usize) -> Result<(), AdkError> {
        self.semantic_bytes = self
            .semantic_bytes
            .checked_add(bytes)
            .ok_or_else(model_output_too_large)?;
        if self.semantic_bytes > MAX_COMPLETION_BYTES {
            return Err(model_output_too_large());
        }
        Ok(())
    }

    fn apply(&mut self, chunk: ResponsesChunk) -> Result<Option<LlmResponse>, AdkError> {
        match chunk {
            ResponsesChunk::Done | ResponsesChunk::Ignore => Ok(None),
            ResponsesChunk::ReasoningDelta(delta) => self.apply_reasoning_delta(delta),
            ResponsesChunk::ReasoningDone(text) => self.apply_reasoning_done(text),
            ResponsesChunk::TextDelta(delta) => self.apply_text_delta(&delta),
            ResponsesChunk::FunctionCallAdded {
                output_index,
                call_id,
                name,
                arguments,
            } => self.apply_function_call_added(output_index, call_id, name, arguments),
            ResponsesChunk::FunctionCallArgumentsDelta {
                output_index,
                delta,
            } => self.apply_function_call_delta(output_index, &delta),
            ResponsesChunk::FunctionCallArgumentsDone {
                output_index,
                arguments,
            } => self.apply_function_call_args_done(output_index, arguments),
            ResponsesChunk::FunctionCallDone {
                output_index,
                call_id,
                name,
                arguments,
            } => self.apply_function_call_done(output_index, call_id, name, arguments),
            ResponsesChunk::Terminal {
                incomplete_reason,
                usage,
            } => self.apply_terminal(incomplete_reason.is_some(), usage),
        }
    }

    fn apply_reasoning_delta(&mut self, delta: String) -> Result<Option<LlmResponse>, AdkError> {
        if delta.is_empty() {
            return Ok(None);
        }
        self.add_semantic_bytes(delta.len())?;
        self.saw_reasoning_delta = true;
        self.emitted_reasoning.push_str(&delta);
        self.emitted = true;
        Ok(Some(LlmResponse {
            content: Some(Content {
                role: "model".to_owned(),
                parts: vec![Part::Thinking {
                    thinking: delta,
                    signature: None,
                }],
            }),
            partial: true,
            turn_complete: false,
            ..LlmResponse::default()
        }))
    }

    fn apply_reasoning_done(&mut self, text: String) -> Result<Option<LlmResponse>, AdkError> {
        if text.is_empty()
            || self.saw_reasoning_delta
            || self.emitted_reasoning == text
            || self.emitted_reasoning.ends_with(&text)
        {
            return Ok(None);
        }
        let compact_text: String = text.chars().filter(|c| !c.is_whitespace()).collect();
        if compact_text.is_empty() || self.is_duplicate_reasoning_part(&compact_text) {
            return Ok(None);
        }
        self.add_semantic_bytes(text.len())?;
        self.emitted_reasoning.push_str(&text);
        if self.emitted_reasoning_parts.len() < 256 {
            self.emitted_reasoning_parts.push(compact_text);
        }
        self.emitted = true;
        Ok(Some(LlmResponse {
            content: Some(Content {
                role: "model".to_owned(),
                parts: vec![Part::Thinking {
                    thinking: text,
                    signature: None,
                }],
            }),
            partial: true,
            turn_complete: false,
            ..LlmResponse::default()
        }))
    }

    fn is_duplicate_reasoning_part(&self, compact_text: &str) -> bool {
        let parts = &self.emitted_reasoning_parts;
        for start in 0..parts.len() {
            let mut combined = String::new();
            for part in &parts[start..] {
                combined.push_str(part);
                if combined == compact_text {
                    return true;
                }
                if combined.len() >= compact_text.len() {
                    break;
                }
            }
        }
        false
    }

    fn apply_text_delta(&mut self, delta: &str) -> Result<Option<LlmResponse>, AdkError> {
        if delta.is_empty() {
            return Ok(None);
        }
        self.add_semantic_bytes(delta.len())?;
        self.accumulated_text.push_str(delta);
        let Some(text) = self.hold.push(delta) else {
            return Ok(None);
        };
        self.emitted = true;
        Ok(Some(LlmResponse {
            content: Some(Content {
                role: "model".to_owned(),
                parts: vec![Part::Text { text }],
            }),
            partial: true,
            turn_complete: false,
            ..LlmResponse::default()
        }))
    }

    fn apply_function_call_added(
        &mut self,
        output_index: usize,
        call_id: String,
        name: String,
        arguments: String,
    ) -> Result<Option<LlmResponse>, AdkError> {
        if !self.tool_calls.contains_key(&output_index)
            && self.tool_calls.len() >= TOOL_CALL_LIMITS.max_calls
        {
            return Err(model_output_too_large());
        }
        if call_id.len() > TOOL_CALL_LIMITS.max_id_bytes
            || name.len() > TOOL_CALL_LIMITS.max_name_bytes
            || arguments.len() > TOOL_CALL_LIMITS.max_argument_bytes
        {
            return Err(model_output_too_large());
        }
        self.add_semantic_bytes(arguments.len())?;
        self.tool_calls.insert(
            output_index,
            ResponsesToolCallBuf {
                call_id,
                name,
                arguments,
                saw_delta: false,
            },
        );
        Ok(None)
    }

    fn apply_function_call_delta(
        &mut self,
        output_index: usize,
        delta: &str,
    ) -> Result<Option<LlmResponse>, AdkError> {
        let Some(entry) = self.tool_calls.get(&output_index) else {
            return Err(invalid_sse());
        };
        if entry.arguments.len().saturating_add(delta.len()) > TOOL_CALL_LIMITS.max_argument_bytes {
            return Err(model_output_too_large());
        }
        self.add_semantic_bytes(delta.len())?;
        let entry = self
            .tool_calls
            .get_mut(&output_index)
            .ok_or_else(invalid_sse)?;
        entry.arguments.push_str(delta);
        entry.saw_delta = true;
        Ok(None)
    }

    fn apply_function_call_args_done(
        &mut self,
        output_index: usize,
        arguments: String,
    ) -> Result<Option<LlmResponse>, AdkError> {
        let Some(entry) = self.tool_calls.get(&output_index) else {
            return Err(invalid_sse());
        };
        if arguments.len() > TOOL_CALL_LIMITS.max_argument_bytes {
            return Err(model_output_too_large());
        }
        if !entry.saw_delta && entry.arguments.is_empty() {
            self.add_semantic_bytes(arguments.len())?;
            if let Some(entry) = self.tool_calls.get_mut(&output_index) {
                entry.arguments = arguments;
            }
        }
        Ok(None)
    }

    fn apply_function_call_done(
        &mut self,
        output_index: usize,
        call_id: String,
        name: String,
        arguments: String,
    ) -> Result<Option<LlmResponse>, AdkError> {
        if call_id.len() > TOOL_CALL_LIMITS.max_id_bytes
            || name.len() > TOOL_CALL_LIMITS.max_name_bytes
            || arguments.len() > TOOL_CALL_LIMITS.max_argument_bytes
        {
            return Err(model_output_too_large());
        }
        if let Some(entry) = self.tool_calls.get(&output_index) {
            if !entry.saw_delta && entry.arguments.is_empty() && !arguments.is_empty() {
                self.add_semantic_bytes(arguments.len())?;
                if let Some(entry) = self.tool_calls.get_mut(&output_index) {
                    entry.arguments = arguments;
                }
            }
        } else {
            if self.tool_calls.len() >= TOOL_CALL_LIMITS.max_calls {
                return Err(model_output_too_large());
            }
            self.add_semantic_bytes(arguments.len())?;
            self.tool_calls.insert(
                output_index,
                ResponsesToolCallBuf {
                    call_id,
                    name,
                    arguments,
                    saw_delta: false,
                },
            );
        }
        Ok(None)
    }

    fn apply_terminal(
        &mut self,
        incomplete: bool,
        usage: Option<elitea_llm_wire::openai::Usage>,
    ) -> Result<Option<LlmResponse>, AdkError> {
        if let Some(usage) = usage.and_then(adk_usage) {
            self.usage = Some(usage);
        }
        let (mut parts, rejected) = self.finish_tool_calls()?;
        let mut has_tool_calls = !parts.is_empty();
        // Text still held is shown, unless all of it is a call written as
        // text, which becomes a refused call (nothing in it runs).
        if self.hold.holding() {
            let whole = !incomplete && !has_tool_calls && rejected.is_none();
            let call = whole
                .then(|| self.allowed_tools.correction_for(self.hold.text()))
                .flatten();
            let held = self.hold.take();
            if let Some(call) = call {
                self.accumulated_text.clear();
                parts.push(call);
                has_tool_calls = true;
            } else {
                parts.insert(0, Part::Text { text: held });
            }
        }
        if let Some(rejected_name) = rejected
            && !has_tool_calls
        {
            let note = super::model_facade::unadmitted_tool_note(
                &rejected_name,
                !self.accumulated_text.is_empty(),
            );
            self.add_semantic_bytes(note.len())?;
            self.accumulated_text.push_str(&note);
            parts.push(Part::Text { text: note });
        }
        let finish_reason = if incomplete {
            FinishReason::MaxTokens
        } else {
            FinishReason::Stop
        };
        let completed_text = std::mem::take(&mut self.accumulated_text);
        self.completed_text = (!has_tool_calls).then_some(completed_text);
        self.terminal = Some(LlmResponse {
            content: (!parts.is_empty()).then_some(Content {
                role: "model".to_owned(),
                parts,
            }),
            finish_reason: Some(finish_reason),
            partial: false,
            turn_complete: !has_tool_calls,
            ..LlmResponse::default()
        });
        Ok(None)
    }

    fn finish_tool_calls(&mut self) -> Result<(Vec<Part>, Option<String>), AdkError> {
        let map = std::mem::take(&mut self.tool_calls);
        let mut seen_ids = std::collections::HashSet::with_capacity(map.len());
        let mut calls = Vec::new();
        let mut rejected = None;
        for (_, mut buf) in map {
            if !seen_ids.insert(buf.call_id.clone()) {
                return Err(invalid_tool_call());
            }
            buf.name = self.allowed_tools.salvage_name(buf.name);
            if !self.allowed_tools.contains(&buf.name) {
                super::model_facade::signal_undeclared_call(&buf.name);
                if !self.emitted {
                    tracing::warn!(
                        event = "model_tool_not_admitted",
                        tool_name = %super::model_facade::noted_tool_name(&buf.name),
                        "refused a model tool call outside the admitted toolset"
                    );
                    return Err(model_error(
                        ErrorCategory::Unsupported,
                        super::model_facade::TOOL_NOT_ADMITTED_CODE,
                        "the model requested a tool outside the admitted toolset",
                    ));
                }
                tracing::warn!(
                    event = "model_tool_not_admitted_dropped",
                    tool_name = %super::model_facade::noted_tool_name(&buf.name),
                    "dropped a model tool call outside the admitted toolset after streamed output"
                );
                rejected.get_or_insert(buf.name);
                continue;
            }
            let raw_args = if buf.arguments.trim().is_empty() {
                "{}"
            } else {
                buf.arguments.as_str()
            };
            let args: serde_json::Value =
                serde_json::from_str(raw_args).map_err(|_| invalid_tool_call())?;
            if !args.is_object() {
                return Err(invalid_tool_call());
            }
            // ADR-0073: a valid `call_tool` is the call of the tool it names,
            // and its arguments are decoded against that tool's definition.
            let (name, mut args) = self.allowed_tools.read_call(&buf.call_id, buf.name, args);
            // #3927: a server that returns every parameter as text (vLLM's
            // XML tool parsers on the Responses API) sent `ask_user`'s
            // questions as a string, and the turn failed as INTERNAL.
            let outcome = self.argument_types.decode(&name, &mut args);
            if outcome.decoded > 0 {
                tracing::info!(
                    event = "model_tool_arguments_decoded",
                    tool_name = %super::model_facade::noted_tool_name(&name),
                    decoded = outcome.decoded,
                    "decoded tool arguments the model service returned as text"
                );
            }
            if outcome.undecodable > 0 {
                tracing::warn!(
                    event = "model_tool_arguments_undecodable",
                    tool_name = %super::model_facade::noted_tool_name(&name),
                    undecodable = outcome.undecodable,
                    "tool arguments arrived as text that is no value of the declared type"
                );
            }
            calls.push(Part::FunctionCall {
                name,
                args,
                id: Some(buf.call_id),
                thought_signature: None,
            });
        }
        Ok((calls, rejected))
    }

    fn finish(mut self) -> Result<(LlmResponse, Option<String>), AdkError> {
        let mut terminal = self.terminal.take().ok_or_else(|| {
            model_error(
                ErrorCategory::Unavailable,
                "model_gateway.incomplete_stream",
                "the model gateway stream ended before completion",
            )
        })?;
        terminal.usage_metadata = self.usage.take();
        Ok((terminal, self.completed_text.take()))
    }
}

fn responses_response_stream(
    mut response: Response<Body>,
    idle_timeout: Duration,
    max_event_bytes: usize,
    max_stream_bytes: usize,
    max_events: usize,
    mut state: ResponsesStreamState,
    completion: Arc<Mutex<CompletionState>>,
) -> LlmResponseStream {
    Box::pin(try_stream! {
        // /llm/v1/responses streams named `event: <type>` lines and ends on
        // `response.completed` / `response.incomplete` (without `[DONE]`).
        let mut parser = gateway_sse_splitter(max_event_bytes, max_stream_bytes, max_events, false);
        let mut saw_done = false;
        loop {
            let chunk = next_response_chunk(&mut response, idle_timeout).await?;
            let input_finished = chunk.is_none();
            if let Some(chunk) = chunk {
                parser.push(&chunk).map_err(sse_error)?;
            } else {
                parser.finish();
            }
            while let Some(event) = parser.next_event().map_err(sse_error)? {
                let parsed = parse_responses_event(&event.data, TOOL_CALL_LIMITS.max_calls, MAX_USAGE_COUNT)
                    .map_err(|error| match error {
                        ResponsesChunkError::ProviderError => model_error(
                            ErrorCategory::Unavailable,
                            "model_gateway.provider_error",
                            "the model provider reported an error",
                        ),
                        ResponsesChunkError::Malformed => invalid_sse(),
                        ResponsesChunkError::TooManyToolCalls => model_output_too_large(),
                    })?;
                if matches!(parsed, ResponsesChunk::Done) {
                    if saw_done || !state.is_terminal() {
                        Err(model_error(
                            ErrorCategory::Unavailable,
                            "model_gateway.done_before_completion",
                            "the model gateway ended before a completed response",
                        ))?;
                    }
                    saw_done = true;
                    continue;
                }
                if saw_done || state.is_terminal() {
                    Err(model_error(
                        ErrorCategory::Unavailable,
                        "model_gateway.event_after_completion",
                        "the model gateway emitted an event after completion",
                    ))?;
                }
                if let Some(model_response) = state.apply(parsed)? {
                    yield model_response;
                }
            }
            if input_finished {
                break;
            }
        }
        let (terminal, completed_text) = state.finish()?;
        if let Some(mut completed_text) = completed_text {
            record_completion(
                &mut completed_text,
                &completion,
                terminal.finish_reason == Some(FinishReason::MaxTokens),
            )?;
        }
        yield terminal;
    })
}

/// The model's own tool call is malformed (arguments that are not a JSON
/// object, a repeated call id): the stream was read, the model's content is
/// what failed. Not the provider's format (#4114), so it stays the generic
/// invalid response.
fn invalid_tool_call() -> AdkError {
    model_error(
        ErrorCategory::Unavailable,
        "model_gateway.invalid_tool_call",
        "the model returned a malformed tool call",
    )
}

fn invalid_sse() -> AdkError {
    model_error(
        ErrorCategory::Unavailable,
        "model_gateway.invalid_sse",
        "the model gateway stream is malformed",
    )
}

fn event_too_large() -> AdkError {
    model_error(
        ErrorCategory::InvalidInput,
        "model_gateway.event_too_large",
        "the model gateway event exceeds its approved limit",
    )
}

fn stream_too_large() -> AdkError {
    model_error(
        ErrorCategory::InvalidInput,
        "model_gateway.stream_too_large",
        "the model gateway stream exceeds its approved limit",
    )
}

fn too_many_events() -> AdkError {
    model_error(
        ErrorCategory::Unavailable,
        "model_gateway.too_many_events",
        "the model gateway emitted too many events",
    )
}

pub(super) fn model_error(
    category: ErrorCategory,
    code: &'static str,
    message: &'static str,
) -> AdkError {
    AdkError::new(ErrorComponent::Model, category, code, message).with_provider("elitea")
}

fn canonical_https_origin(value: &str) -> Result<String, ModelFacadeError> {
    if value.is_empty() || value.len() > MAX_ORIGIN_BYTES {
        return Err(ModelFacadeError::InvalidConfiguration);
    }
    let uri = value
        .parse::<http::Uri>()
        .map_err(|_| ModelFacadeError::InvalidConfiguration)?;
    if uri.scheme_str() != Some("https")
        || uri.authority().is_none()
        || uri.path() != "/"
        || uri.query().is_some()
        || uri.authority().is_some_and(|authority| {
            authority.as_str().contains('@') || !authority.as_str().is_ascii()
        })
    {
        return Err(ModelFacadeError::InvalidConfiguration);
    }
    let authority = uri
        .authority()
        .ok_or(ModelFacadeError::InvalidConfiguration)?;
    let host = authority.host();
    if host.is_empty() {
        return Err(ModelFacadeError::InvalidConfiguration);
    }
    let host = host.to_ascii_lowercase();
    let host = if host.contains(':') {
        format!("[{host}]")
    } else {
        host
    };
    match authority.port_u16() {
        Some(443) | None => Ok(format!("https://{host}")),
        Some(port) => Ok(format!("https://{host}:{port}")),
    }
}

fn valid_timeout(value: Duration) -> bool {
    !value.is_zero() && value <= MAX_TIMEOUT && value.subsec_nanos().is_multiple_of(1_000_000)
}

pub(super) use elitea_llm_wire::headers::{bounded_header_text, valid_execution_id};

#[cfg(test)]
pub(crate) struct CapturedModelRequest {
    pub(crate) method: Method,
    pub(crate) uri: http::Uri,
    pub(crate) version: Version,
    pub(crate) headers: HeaderMap,
    pub(crate) body: Bytes,
}

#[cfg(test)]
pub(crate) type CapturedModelRequests = Arc<Mutex<Vec<CapturedModelRequest>>>;

/// The stdout prefix of [`TestModelGatewayOutcome::ExitProcessPrintingRequest`].
#[cfg(test)]
pub(crate) const EXIT_REQUEST_LINE: &str = "LOST_MODEL_REQUEST ";

#[cfg(test)]
pub(crate) enum TestModelGatewayOutcome {
    Response(Response<Body>),
    ResponseForModel {
        model: &'static str,
        response: Response<Body>,
    },
    /// Served to the next request whose body contains `marker`, in order per
    /// marker: concurrent branches get their own replies whatever the arrival
    /// order.
    ResponseForRequest {
        marker: &'static str,
        response: Response<Body>,
    },
    /// [`Self::ResponseForRequest`], answered only once `gate` is notified
    /// (the routed form of [`Self::Gated`]).
    ResponseForRequestAfter {
        marker: &'static str,
        gate: Arc<tokio::sync::Notify>,
        response: Response<Body>,
    },
    Unavailable,
    Pending,
    /// Answer once `gate` is notified: holds one member of a parallel run
    /// until the test has done what must come first (a live decision).
    Gated {
        gate: Arc<tokio::sync::Notify>,
        response: Response<Body>,
    },
    /// End the test process at this model request: a Worker that dies after
    /// everything before the request is durable (process-replacement proofs).
    ExitProcess(i32),
    /// [`Self::ExitProcess`], first printing the request body on one stdout
    /// line after [`EXIT_REQUEST_LINE`]: a parent process compares the lost
    /// request with the one a replacement Worker sends (FU-323 C4).
    ExitProcessPrintingRequest(i32),
    /// Answer after a fixed model latency (concurrency measurements).
    Delayed {
        delay: std::time::Duration,
        response: Response<Body>,
    },
}

#[cfg(test)]
struct TestModelGatewayTransport {
    outcomes: Mutex<std::collections::VecDeque<TestModelGatewayOutcome>>,
    captured: Arc<Mutex<Vec<CapturedModelRequest>>>,
}

#[cfg(test)]
#[async_trait]
impl ModelGatewayTransport for TestModelGatewayTransport {
    async fn post(
        &self,
        request: Request<Body>,
    ) -> Result<Response<Body>, ModelGatewayTransportError> {
        let (parts, body) = request.into_parts();
        let body = body
            .collect()
            .await
            .map_err(|_| ModelGatewayTransportError::Unavailable)?
            .to_bytes();
        self.captured
            .lock()
            .map_err(|_| ModelGatewayTransportError::Unavailable)?
            .push(CapturedModelRequest {
                method: parts.method,
                uri: parts.uri,
                version: parts.version,
                headers: parts.headers,
                body: body.clone(),
            });
        let outcome = {
            let mut outcomes = self
                .outcomes
                .lock()
                .map_err(|_| ModelGatewayTransportError::Unavailable)?;
            let has_model_routing = outcomes
                .iter()
                .any(|outcome| matches!(outcome, TestModelGatewayOutcome::ResponseForModel { .. }));
            let has_request_routing = outcomes.iter().any(|outcome| {
                matches!(
                    outcome,
                    TestModelGatewayOutcome::ResponseForRequest { .. }
                        | TestModelGatewayOutcome::ResponseForRequestAfter { .. }
                )
            });
            if has_request_routing {
                let text = String::from_utf8_lossy(&body);
                let position = outcomes
                    .iter()
                    .position(|outcome| {
                        matches!(
                            outcome,
                            TestModelGatewayOutcome::ResponseForRequest { marker, .. }
                                | TestModelGatewayOutcome::ResponseForRequestAfter { marker, .. }
                                if text.contains(marker)
                        )
                    })
                    .ok_or(ModelGatewayTransportError::Unavailable)?;
                outcomes
                    .remove(position)
                    .ok_or(ModelGatewayTransportError::Unavailable)?
            } else if has_model_routing {
                let model = serde_json::from_slice::<serde_json::Value>(&body)
                    .ok()
                    .and_then(|body| body.get("model")?.as_str().map(str::to_owned))
                    .ok_or(ModelGatewayTransportError::Unavailable)?;
                let position = outcomes
                    .iter()
                    .position(|outcome| {
                        matches!(
                            outcome,
                            TestModelGatewayOutcome::ResponseForModel {
                                model: expected,
                                ..
                            } if *expected == model
                        )
                    })
                    .ok_or(ModelGatewayTransportError::Unavailable)?;
                outcomes
                    .remove(position)
                    .ok_or(ModelGatewayTransportError::Unavailable)?
            } else {
                outcomes
                    .pop_front()
                    .ok_or(ModelGatewayTransportError::Unavailable)?
            }
        };
        match outcome {
            TestModelGatewayOutcome::Response(response)
            | TestModelGatewayOutcome::ResponseForModel { response, .. }
            | TestModelGatewayOutcome::ResponseForRequest { response, .. } => Ok(response),
            TestModelGatewayOutcome::Unavailable => Err(ModelGatewayTransportError::Unavailable),
            TestModelGatewayOutcome::Pending => std::future::pending().await,
            TestModelGatewayOutcome::Gated { gate, response }
            | TestModelGatewayOutcome::ResponseForRequestAfter { gate, response, .. } => {
                gate.notified().await;
                Ok(response)
            }
            TestModelGatewayOutcome::ExitProcess(code) => std::process::exit(code),
            TestModelGatewayOutcome::ExitProcessPrintingRequest(code) => {
                println!("{EXIT_REQUEST_LINE}{}", String::from_utf8_lossy(&body));
                std::process::exit(code)
            }
            TestModelGatewayOutcome::Delayed { delay, response } => {
                tokio::time::sleep(delay).await;
                Ok(response)
            }
        }
    }
}

#[cfg(test)]
pub(crate) fn test_model_gateway_config() -> ModelGatewayConfig {
    ModelGatewayConfig {
        origin: "https://platform.internal".to_owned(),
        connect_timeout: Duration::from_secs(1),
        response_header_timeout: Duration::from_secs(1),
        stream_idle_timeout: Duration::from_secs(1),
        max_request_bytes: MAX_REQUEST_BYTES,
        max_sse_event_bytes: MAX_SSE_EVENT_BYTES,
        max_stream_bytes: MAX_STREAM_BYTES,
        max_sse_events: MAX_SSE_EVENTS,
    }
}

#[cfg(test)]
pub(crate) fn test_model_gateway_client(
    outcomes: Vec<TestModelGatewayOutcome>,
    config: ModelGatewayConfig,
) -> Result<(ModelGatewayClient, CapturedModelRequests), ModelFacadeError> {
    let captured = Arc::new(Mutex::new(Vec::new()));
    let client = ModelGatewayClient::with_rpc(
        TestModelGatewayTransport {
            outcomes: Mutex::new(outcomes.into()),
            captured: Arc::clone(&captured),
        },
        config,
    )?;
    Ok((client, captured))
}

/// [`test_model_gateway_client`] with a platform channel, as the production
/// client has one: the internal tools (Orchestrator admission) are served on it.
#[cfg(test)]
pub(crate) fn test_model_gateway_client_with_platform(
    outcomes: Vec<TestModelGatewayOutcome>,
    config: ModelGatewayConfig,
    platform: Channel,
) -> Result<(ModelGatewayClient, CapturedModelRequests), ModelFacadeError> {
    let (mut client, captured) = test_model_gateway_client(outcomes, config)?;
    client.platform = Some(platform);
    Ok((client, captured))
}

/// The production gRPC transport over an already open channel (the tests'
/// plaintext loopback channel to a test `ModelService`).
#[cfg(test)]
pub(crate) fn test_grpc_model_gateway_client(
    channel: Channel,
    config: ModelGatewayConfig,
) -> Result<ModelGatewayClient, ModelFacadeError> {
    let max_request_bytes = config.max_request_bytes;
    ModelGatewayClient::with_rpc(
        GrpcModelGatewayTransport {
            client: model_service_client(channel),
            max_request_bytes,
        },
        config,
    )
}

#[cfg(test)]
pub(super) fn test_model_facade_invocation() -> ModelFacadeInvocation {
    ModelFacadeInvocation {
        response_schema: None,
        allow_text_continuation: false,
        context_budget: None,
        model_name: "fixture-model".to_owned(),
        system_instruction: "review carefully\nbe concise".to_owned(),
        max_tokens: Some(4_000),
        reasoning_effort: Some(ModelReasoningEffort::Medium),
        reasoning: None,
        temperature: None,
        max_model_turns: 25,
        run_caps: None,
        preamble: None,
        tool_surface: None,
    }
}

/// The streamed request body this facade sends for one single-turn call with
/// `system` and one user text (no preamble, no tools, no config): the body
/// of the index model steps' calls, for the shared conformance goldens
/// (ADR-0058 E1.7a #2348).
#[cfg(test)]
pub(crate) fn test_single_turn_body(model: &str, system: &str, user: &str) -> serde_json::Value {
    let invocation = ModelFacadeInvocation {
        model_name: model.to_owned(),
        system_instruction: system.to_owned(),
        max_tokens: None,
        reasoning_effort: None,
        ..test_model_facade_invocation()
    };
    let request = LlmRequest {
        model: model.to_owned(),
        contents: vec![Content::new("user").with_text(user)],
        config: Some(GenerateContentConfig::default()),
        tools: std::collections::HashMap::new(),
        previous_response_id: None,
    };
    let encoded = encode_request_body(&request, true, &invocation).expect("encode the body");
    serde_json::from_slice(&encoded).expect("the body is JSON")
}

/// The request body this facade sends for `request`, on Chat Completions or
/// on the Responses API (#3393 wire-shape tests).
#[cfg(test)]
pub(super) fn test_encoded_body(
    request: &LlmRequest,
    invocation: &ModelFacadeInvocation,
    use_responses: bool,
) -> serde_json::Value {
    let encoded = if use_responses {
        encode_responses_request_body(request, true, invocation)
    } else {
        encode_request_body(request, true, invocation)
    }
    .expect("encode the body");
    serde_json::from_slice(&encoded).expect("the body is JSON")
}

#[cfg(test)]
pub(super) fn test_model_request(user: &str) -> LlmRequest {
    LlmRequest {
        model: "fixture-model".to_owned(),
        contents: vec![Content::new("user").with_text(user)],
        config: Some(GenerateContentConfig {
            max_output_tokens: Some(4_000),
            ..GenerateContentConfig::default()
        }),
        tools: std::collections::HashMap::new(),
        previous_response_id: None,
    }
}

#[cfg(test)]
pub(crate) fn test_model_gateway_response(body: Body) -> Response<Body> {
    Response::builder()
        .status(StatusCode::OK)
        .version(Version::HTTP_2)
        .header(CONTENT_TYPE, "text/event-stream; charset=utf-8")
        .body(body)
        .expect("model gateway test response")
}
