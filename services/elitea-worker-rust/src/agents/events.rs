//! Closed ADK-Rust 2.0.0 to current `NodeEventV1` projection.
//!
//! The current compatibility profile handles bounded root-agent model/tool
//! events, direct sensitive-tool confirmations, dynamic stored-pipeline HITL
//! interrupts, direct MCP authorization and compiler-owned Printer
//! `interrupt_after` checkpoints. Transfers, citations, delegated MCP
//! authorization, arbitrary static graph breakpoints,
//! pipeline custom events and multi-agent branches remain closed until their
//! typed Elitea identities are available. Production construction remains
//! capability-gated behind the authorized lifecycle and durable resume owner.

#![allow(dead_code)] // Production construction waits for authorized progress delivery.

use elitea_object_ids::ToolkitId;
use std::collections::{BTreeMap, BTreeSet, HashSet};
use std::fmt;

use adk_rust::graph::interrupt::{GraphInterruptPayload, INTERRUPT_METADATA_KEY};
use adk_rust::{Event, FinishReason, Part};
use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use chrono::{DateTime, SecondsFormat, Utc};
use ring::digest;
use serde::Deserialize;
use serde_json::{Value, json};

use super::direct_hitl::sensitive_call_identity;
use super::graph::static_pause::{
    ChildPrinterPauseData, PRINTER_CHILD_GUARDRAIL_TYPE, STATIC_PAUSE_MESSAGE,
    STATIC_PAUSE_METADATA_KEY, StaticPauseMetadata,
};
use super::graph::{
    PIPELINE_APPLICATION_HITL_SCHEMA, PIPELINE_COMPLETED_CONTENT, PIPELINE_COMPLETED_METADATA_KEY,
    PIPELINE_COMPLETED_METADATA_VALUE, PIPELINE_NODE_METADATA_KEY, PRINTER_PAUSE_METADATA_KEY,
    PipelineLlmReplayEnvelope, PipelineNodeEventScope, PrinterPauseMetadata,
};
use super::internal_tools::{
    ASK_USER_ANSWER_ACTION, ASK_USER_GUARDRAIL_TYPE, ASK_USER_METADATA_KEY, ASK_USER_TOOL_NAME,
    InternalToolCatalog, decode_ask_user_request,
};
use super::sensitive_tools::SensitiveToolCatalog;
use crate::protocol::ProtocolError;
use crate::protocol::elitea::runtime::v1::NodeEventV1;
use crate::protocol::node_event::{
    MAX_CURRENT_NODE_EVENT_JSON_BYTES, encode_current_node_event_json,
};
use crate::toolkits::{
    DELEGATED_AUTHORIZATION_METADATA_KEY, DelegatedAuthorizationCatalog,
    DelegatedAuthorizationRequirement, decode_delegated_authorization_requirement,
};
use elitea_agent_runtime::delegation::DelegationEvidence;

const MAX_TOOL_CALLS_PER_MODEL_TURN: usize = 16;
const MAX_TOOL_RESULT_BYTES: usize = 1024 * 1024;
const INLINE_TEXT_CHUNK_BYTES: usize = 8 * 1024;
const MAX_TOOL_RESULT_CHUNKS: usize = MAX_TOOL_RESULT_BYTES / INLINE_TEXT_CHUNK_BYTES + 1;
/// CHUNKED TOOL OUTPUT (#956).
///
/// A tool result larger than one output frame used to be REFUSED here — the
/// projection failed with `ResourceExhausted` and the user saw a failed tool
/// call for a file the toolkit's own 200,000-character cap admits. The frame
/// bound is not this module's to raise (it is `max_output_frame_bytes` in the
/// runtime limits conformance document, itself under the transport payload bound),
/// so an oversized result is instead emitted as an ORDERED SEQUENCE of
/// ordinary node events that main reassembles onto the stored tool call
/// (`services/elitea-main/internal/transport/runtimegrpc/nodeevent/
/// tool_output_chunk.go` states the whole contract, and
/// `internal/infra/db/repos/agent_trace.go` is the reassembly half).
///
/// The budget is on the ENCODED size, not the raw one: the text becomes a JSON
/// string, so a chunk of quotes or control characters doubles or sextuples on
/// the way out, and a fixed raw offset would produce a chunk that fits for
/// ASCII and violates the frame for the same number of emoji.
const TOOL_OUTPUT_CHUNK_EVENT: &str = "agent_tool_output_chunk";
/// A tool call that paused for the user (client contract 1.2), and its two
/// pause finish reasons on this runtime's direct pauses.
const TOOL_PAUSED_EVENT: &str = "agent_tool_paused";
const PAUSE_AWAITING_APPROVAL: &str = "awaiting_approval";
const PAUSE_AWAITING_INPUT: &str = "awaiting_input";
/// A call whose run waits for an external condition (ADR-0045 Amendment 1):
/// not an approval and not a question. The client's pause vocabulary is closed
/// (`libs/ts/client-core`: `awaiting_approval`, `awaiting_input`,
/// `interrupted`), and an unknown value reads as an error.
const PAUSE_AWAITING_CONDITION: &str = "interrupted";
const MAX_TOOL_OUTPUT_CHUNK_BUDGET_BYTES: usize = MAX_CURRENT_NODE_EVENT_JSON_BYTES / 2;
const MAX_TOOL_OUTPUT_CHUNKS: usize = 64;
/// One ADK event may complete several tool calls at once, so the chunk budget
/// is per BATCH rather than per call: 64 chunk events is ~1.9 MiB of tool
/// output in one model turn, far past anything a toolkit returns, and it is
/// the ceiling that keeps one hostile result from becoming an unbounded event
/// stream.
const MAX_TOOL_OUTPUT_CHUNK_EVENTS_PER_ADK_EVENT: usize = MAX_TOOL_OUTPUT_CHUNKS;
const MAX_PROJECTED_EVENTS_PER_ADK_EVENT: usize = 3
    + 2 * MAX_TOOL_CALLS_PER_MODEL_TURN * MAX_TOOL_RESULT_CHUNKS
    + MAX_TOOL_OUTPUT_CHUNK_EVENTS_PER_ADK_EVENT;
const MAX_ADK_EVENT_ID_BYTES: usize = 512;
const MAX_DESCENDANT_THREAD_BYTES: usize = 1024;
const MAX_ADK_PARTS_PER_EVENT: usize = 256;
const MAX_CONTEXT_TEXT_BYTES: usize = 2_048;
pub(crate) const MAX_COMPLETED_CONTENT_BYTES: usize = 4 * 1024 * 1024;
const MAX_TOOL_EVENT_VALUE_BYTES: usize = 40 * 1_024;
const PIPELINE_HITL_DIGEST_DOMAIN: &[u8] = b"elitea.pipeline-hitl-interrupt.v1\0";
const PIPELINE_TOOL_HITL_DIGEST_DOMAIN: &[u8] = b"elitea.pipeline-tool-hitl-interrupt.v1\0";
const PIPELINE_MCP_AUTH_DIGEST_DOMAIN: &[u8] = b"elitea.pipeline-mcp-auth-interrupt.v1\0";
const PIPELINE_CLARIFYING_DIGEST_DOMAIN: &[u8] = b"elitea.pipeline-clarifying-interrupt.v1\0";
const PIPELINE_HITL_SCHEMA: &str = "elitea.graph.hitl-interrupt.v1";
const PIPELINE_HITL_INTERACTION_TYPE: &str = "pipeline_hitl_node";
const PIPELINE_HITL_HISTORY_CONTRACT_VERSION: u8 = 1;
const PIPELINE_TOOL_HITL_SCHEMA: &str = "elitea.graph.tool-confirmation.v1";
const PIPELINE_MCP_AUTH_SCHEMA: &str = "elitea.graph.mcp-authorization.v1";
const PIPELINE_CLARIFYING_SCHEMA: &str = "elitea.graph.clarifying-question.v1";
const MAX_PIPELINE_HITL_MESSAGE_BYTES: usize = 8 * 1024;
/// The target text of a pipeline tool pause: a type and a target of at most
/// 256 bytes.
const MAX_TOOL_TARGET_BYTES: usize = 1_024;
const MAX_NESTED_PIPELINE_CHECKPOINTS: usize = 6;
const MAX_PIPELINE_INTERRUPT_MESSAGE_BYTES: usize = MAX_PIPELINE_HITL_MESSAGE_BYTES
    + MAX_NESTED_PIPELINE_CHECKPOINTS * (MAX_PIPELINE_NODE_IDENTITY_BYTES + 2);
const MAX_PIPELINE_NODE_IDENTITY_BYTES: usize = 128;
/// Agent path tiers, the fan-out member tier included (contract §3.3).
const MAX_AGENT_PATH_TIERS: usize =
    elitea_agent_runtime::graph::fanout_budget::MAX_AGENT_PATH_TIERS;
/// A fan-out member tier's ordinal (Map items reach 64); every other tier
/// keeps the per-model-turn bound.
const MAX_FANOUT_MEMBER_ORDINAL: usize =
    elitea_agent_runtime::graph::fanout_budget::MAX_FANOUT_ORDINAL;
pub(crate) const APPLICATION_BRANCH_ROOT: &str = "elitea.saved_applications";
pub(crate) const DESCENDANT_CONTAINER_INVOCATION_KEY: &str =
    "elitea.descendant.container_invocation_id";
pub(crate) const DESCENDANT_PARENT_CALL_KEY: &str = "elitea.descendant.parent_call_id";
pub(crate) const PIPELINE_TOOL_BOUNDARY_METADATA_KEY: &str = "elitea.pipeline.tool-boundary.v1";

pub(crate) const DESCENDANT_CHECKPOINT_THREAD_KEY: &str = "elitea.descendant.checkpoint_thread_id";
/// A fixed Parallel member's child pipeline runs under its frozen branch
/// thread, not the root graph's naming: `{"call", "thread"}` names the member
/// call and the branch thread its checkpoint thread is relative to. Only the
/// Parallel node stamps it, after proving the thread against its catalog.
pub(crate) const FANOUT_MEMBER_THREAD_KEY: &str = "elitea.fanout.member_thread.v1";
/// A fixed Parallel member's own call (its start and its result). Members run
/// side by side, so their calls stay open together; only the Parallel node
/// stamps it.
pub(crate) const FANOUT_MEMBER_CALL_KEY: &str = "elitea.fanout.member_call.v1";
/// PM-5: an inline LLM Parallel branch's own model and tool events
/// (`{"call": fo1_…, "ordinal": n, "name": node}`). Only the Parallel node's
/// branch sender stamps it; the projector shows them under that member tier,
/// never as the run's own text.
pub(crate) const FANOUT_INLINE_MEMBER_KEY: &str = "elitea.fanout.inline_member.v1";
/// FU-246: a fixed Parallel member's own confirmation. It is persisted with
/// the root session (the resume proof) but projected as nothing: the member's
/// ledger card, raised by the fan-out runner, is its only pause.
pub(crate) const FANOUT_MEMBER_PAUSE_KEY: &str = "elitea.fanout.member_pause.v1";
/// The pipeline child's own pending graph checkpoint (#973).
///
/// Private runtime state, carried on the PERSISTED descendant interrupt event
/// only. It is stripped before projection, so it never reaches a browser card
/// or a stored trace step; `application_pipeline` owns its encoding.
pub(crate) const PIPELINE_TOOL_PENDING_METADATA_KEY: &str = "elitea.pipeline_tool.pending.v1";

/// ADK 2.3.0 marks the terminal event of a streamed model turn with
/// `content_complete`: its content is the WHOLE turn (every partial delta's
/// parts, then the terminal chunk's own), not one more delta to append.
pub(crate) fn restates_streamed_turn(event: &Event) -> bool {
    !event.llm_response.partial
        && event
            .llm_response
            .provider_metadata
            .as_ref()
            .and_then(|metadata| metadata.get("content_complete"))
            .and_then(Value::as_bool)
            == Some(true)
}

/// Remove every PRIVATE routing/state key a descendant event carries.
///
/// One list, used by both readers of a persisted descendant event: the
/// projector before it hands the event to the descendant projector, and the
/// resume before it recomputes the card's identity. They must agree exactly —
/// `validate_graph_interrupt_event` requires `provider_metadata.len() == 1`,
/// so a key added to one list and not the other would make every pipeline
/// pause resolve as corrupt while the browser still saw its card.
pub(crate) fn strip_descendant_private_metadata(event: &mut Event) {
    for key in [
        DESCENDANT_CONTAINER_INVOCATION_KEY,
        DESCENDANT_PARENT_CALL_KEY,
        DESCENDANT_CHECKPOINT_THREAD_KEY,
        PIPELINE_TOOL_PENDING_METADATA_KEY,
        PIPELINE_TOOL_BOUNDARY_METADATA_KEY,
        super::application_pipeline::BOUNDARY_LEDGER_KEY,
        super::application_pipeline::STATIC_TOOL_THREAD_METADATA_KEY,
        super::graph::tool_pipeline_threads::DURABLE_TOOL_THREAD_METADATA_KEY,
        super::graph::tool_pipeline_threads::DURABLE_TOOL_THREAD_CHAIN_METADATA_KEY,
        super::pipeline::scoped_applications::PIPELINE_APPLICATION_SCOPE_METADATA_KEY,
        super::pipeline::scoped_applications::PIPELINE_ROOT_PROJECTION_METADATA_KEY,
        super::pipeline::scoped_applications::ACTIVATION_CHAIN_KEY,
        super::pipeline::scoped_applications::LOCAL_PROJECTION_KEY,
        super::subagents::SUBAGENT_PAUSE_META_KEY,
        super::subagents::SUBAGENT_RETAINED_PAUSE_KEY,
    ] {
        event.provider_metadata.remove(key);
    }
}

/// Stable, low-cardinality event projection failures.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum AgentEventProjectionErrorCode {
    InvalidState,
    UnsupportedCapability,
    ProviderFailure,
    ResourceExhausted,
    InvalidOutput,
    /// A reasoning-only output continuation was cut reasoning-only again.
    OutputContinuationExhausted,
}

impl AgentEventProjectionErrorCode {
    #[must_use]
    pub(crate) const fn as_str(self) -> &'static str {
        match self {
            Self::InvalidState => "agent_event.invalid_state",
            Self::UnsupportedCapability => "agent_event.unsupported_capability",
            Self::ProviderFailure => "agent_event.provider_failure",
            Self::ResourceExhausted => "agent_event.resource_exhausted",
            Self::InvalidOutput => "agent_event.invalid_output",
            Self::OutputContinuationExhausted => "agent_event.output_continuation_exhausted",
        }
    }
}

/// Data-free projector error.
///
/// Provider messages, model metadata, prompts, tool arguments and event
/// payloads are never included in `Display`, `Debug`, or `Error::source`.
pub(crate) struct AgentEventProjectionError {
    code: AgentEventProjectionErrorCode,
    protocol: Option<ProtocolError>,
}

impl AgentEventProjectionError {
    const fn invalid_state() -> Self {
        Self {
            code: AgentEventProjectionErrorCode::InvalidState,
            protocol: None,
        }
    }

    const fn unsupported() -> Self {
        Self {
            code: AgentEventProjectionErrorCode::UnsupportedCapability,
            protocol: None,
        }
    }

    const fn provider_failure() -> Self {
        Self {
            code: AgentEventProjectionErrorCode::ProviderFailure,
            protocol: None,
        }
    }

    const fn output_continuation_exhausted() -> Self {
        Self {
            code: AgentEventProjectionErrorCode::OutputContinuationExhausted,
            protocol: None,
        }
    }

    #[cfg(test)]
    pub(crate) const fn output_continuation_exhausted_for_tests() -> Self {
        Self::output_continuation_exhausted()
    }

    fn output(error: ProtocolError) -> Self {
        let code = if matches!(error, ProtocolError::ResourceExhausted(_)) {
            AgentEventProjectionErrorCode::ResourceExhausted
        } else {
            AgentEventProjectionErrorCode::InvalidOutput
        };
        Self {
            code,
            protocol: Some(error),
        }
    }

    #[must_use]
    pub(crate) const fn code(&self) -> AgentEventProjectionErrorCode {
        self.code
    }
}

impl fmt::Debug for AgentEventProjectionError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("AgentEventProjectionError")
            .field("code", &self.code)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for AgentEventProjectionError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self.code {
            AgentEventProjectionErrorCode::InvalidState => {
                "the agent event projector is not in the required lifecycle state"
            }
            AgentEventProjectionErrorCode::UnsupportedCapability => {
                "the ADK event is not supported by the current agent compatibility profile"
            }
            AgentEventProjectionErrorCode::ProviderFailure => {
                "the model provider reported an agent event failure"
            }
            AgentEventProjectionErrorCode::ResourceExhausted => {
                "the projected agent event exceeds its approved output limit"
            }
            AgentEventProjectionErrorCode::InvalidOutput => {
                "the projected agent event is malformed"
            }
            AgentEventProjectionErrorCode::OutputContinuationExhausted => {
                "the output continuation reached its output limit again before visible output"
            }
        })
    }
}

impl std::error::Error for AgentEventProjectionError {}

/// Bounded projection result.
///
/// A caller sends and durably acknowledges every event in order before polling
/// the ADK stream again. The event slots stay heap-owned so nested projection
/// and async delivery never copy an 11 KiB inline array through the executor
/// stack; capacity grows only up to the admitted per-event maximum.
pub(crate) struct ProjectedAgentEventBatch {
    events: Vec<NodeEventV1>,
}

impl ProjectedAgentEventBatch {
    fn new() -> Self {
        Self {
            events: Vec::with_capacity(3 + 2 * MAX_TOOL_CALLS_PER_MODEL_TURN),
        }
    }

    fn push(&mut self, event: NodeEventV1) -> Result<(), AgentEventProjectionError> {
        if self.events.len() == MAX_PROJECTED_EVENTS_PER_ADK_EVENT {
            return Err(AgentEventProjectionError::invalid_state());
        }
        self.events.push(event);
        Ok(())
    }

    #[must_use]
    pub(crate) const fn len(&self) -> usize {
        self.events.len()
    }

    #[must_use]
    pub(crate) const fn is_empty(&self) -> bool {
        self.events.is_empty()
    }
}

impl IntoIterator for ProjectedAgentEventBatch {
    type Item = NodeEventV1;
    type IntoIter = std::vec::IntoIter<NodeEventV1>;

    fn into_iter(self) -> Self::IntoIter {
        self.events.into_iter()
    }
}

/// Sanitized browser-facing identity and presentation snapshot.
///
/// All fields are private. The future authorized assembler must remove skill
/// instruction bodies, credentials and private application settings before it
/// can construct this value.
#[allow(
    clippy::struct_excessive_bools,
    reason = "Explicit immutable flags carried across the event projection boundary."
)]
pub(crate) struct AgentEventProjectionContext {
    stream_id: String,
    message_id: String,
    execution_generation: String,
    sio_event: String,
    thread_id: String,
    project_id: Value,
    chat_project_id: Value,
    root_agent_name: String,
    model_name: String,
    application_details: Value,
    graph_checkpoint_thread_id: Option<String>,
    /// FU-342: the conversation thread the run gave its saved-pipeline tool
    /// writers (`with_conversation_thread`): the chat thread for an ordinary
    /// root, the pipeline's session for a pipeline root. Every tier keeps it.
    tool_thread_id: String,
    should_continue: bool,
    hitl_resume: bool,
    parallel_reconcile: bool,
    invoked_skills: Vec<Value>,
    applied_skills: Vec<Value>,
    /// What this turn could not serve (`skipped_capabilities`), reported on
    /// `agent_start` and the final `full_message` so the chat can say so.
    skipped_capabilities: Option<Value>,
    output_limit_behavior: OutputLimitBehavior,
    continuation_prefix: Option<String>,
    /// True when Main advertised `runtime.pipeline_trace.v1` (or in unit tests).
    pipeline_trace_v1: bool,
    /// True when Main advertised `runtime.pipeline_state_writers.v1` (or in unit tests).
    pipeline_state_writers_v1: bool,
}

#[derive(Clone, Copy)]
enum OutputLimitBehavior {
    UserControlled,
    Suppressed,
}

/// Validated ordinary-turn values derived from the authenticated command and
/// admitted input before provider execution begins.
pub(crate) struct OrdinaryProjectionInput {
    pub(crate) stream_id: String,
    pub(crate) message_id: String,
    pub(crate) execution_generation: String,
    pub(crate) sio_event: String,
    pub(crate) thread_id: String,
    pub(crate) project_id: Value,
    pub(crate) chat_project_id: Value,
    pub(crate) root_agent_name: String,
    pub(crate) model_name: String,
    pub(crate) application_details: Value,
    pub(crate) should_continue: bool,
    pub(crate) continuation_prefix: Option<String>,
}

/// Frozen public labels for saved participants exposed as model-callable tools.
///
/// The provider-visible tool name remains the execution identity. Presentation
/// data is joined only while projecting browser events so two calls to the same
/// participant retain distinct provider call IDs and UI accordions.
#[derive(Clone, Default)]
pub(crate) struct ApplicationToolPresentationCatalog {
    /// Shared copy-on-write: each Map item's own invocation carries the node's
    /// catalog without copying it (T-2A3).
    by_tool_name: std::sync::Arc<BTreeMap<String, ApplicationToolPresentation>>,
    /// Per-call presentations registered dynamically by `launch_capability`
    /// during an Orchestrator turn (fresh or resumed). `None` disables dynamic
    /// `launch_capability` tracking for every non-orchestrator run.
    dynamic_by_call_id:
        Option<std::sync::Arc<std::sync::Mutex<BTreeMap<String, ApplicationToolPresentation>>>>,
}

/// The toolkit each provider-visible tool name was bound from.
///
/// Main projects a tool-call frame into `elitea_runtime.tool_call_records`, and
/// the Analytics Tools tab groups by toolkit. The frame is the only place that
/// knows which toolkit produced a call. Without this catalog every MCP or
/// configured-toolkit row reached Main with an empty `toolkit_name`, and two
/// toolkits that expose a tool of the same name merged into one row.
///
/// The values come from Main's frozen tool snapshot (the toolkit row id, its
/// name and its type), never from the provider. They carry no settings.
#[derive(Clone, Default)]
pub(crate) struct ToolkitAttributionCatalog {
    by_tool_name: BTreeMap<String, ToolkitAttribution>,
    /// The tools of the agent's latest model request (ADR-0073), to tell a
    /// refused `call_tool` that named one of them from one that did not.
    surface: Option<std::sync::Arc<elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl>>,
}

#[derive(Clone)]
struct ToolkitAttribution {
    id: Option<ToolkitId>,
    name: String,
    kind: String,
}

impl ToolkitAttributionCatalog {
    /// Record the toolkit of one provider-visible tool name. A value that is
    /// not a safe display identity is not recorded: attribution is
    /// observability, and it must not fail a turn.
    pub(crate) fn insert(
        &mut self,
        provider_tool_name: &str,
        toolkit_id: Option<ToolkitId>,
        toolkit_name: &str,
        toolkit_type: &str,
    ) {
        let safe = |value: &str| {
            !value.is_empty()
                && value.len() <= MAX_CONTEXT_TEXT_BYTES
                && !value.chars().any(char::is_control)
        };
        if !valid_tool_identity(provider_tool_name) || !safe(toolkit_name) || !safe(toolkit_type) {
            return;
        }
        self.by_tool_name.insert(
            provider_tool_name.to_owned(),
            ToolkitAttribution {
                id: toolkit_id.filter(|id| id.is_valid()),
                name: toolkit_name.to_owned(),
                kind: toolkit_type.to_owned(),
            },
        );
    }

    /// Join the frozen toolkit references (`toolkit_name`, toolkit row id,
    /// toolkit type) with the binding plan (`toolset_name`, logical tool name,
    /// provider-visible name). A toolset with no frozen reference (an internal
    /// toolset such as `ask_user` or the skill loader) gets no attribution.
    pub(crate) fn from_bindings<'a>(
        references: impl IntoIterator<Item = (&'a str, Option<ToolkitId>, &'a str)>,
        bindings: impl IntoIterator<Item = (&'a str, &'a str, &'a str)>,
    ) -> Self {
        let toolkits: BTreeMap<&str, (Option<ToolkitId>, &str)> = references
            .into_iter()
            .map(|(name, id, kind)| (name, (id, kind)))
            .collect();
        let mut catalog = Self::default();
        for (toolset_name, _logical_name, provider_name) in bindings {
            if let Some((toolkit_id, toolkit_type)) = toolkits.get(toolset_name) {
                catalog.insert(provider_name, *toolkit_id, toolset_name, toolkit_type);
            }
        }
        catalog
    }

    /// Read the tools of each request from `control`.
    #[must_use]
    pub(crate) fn with_surface(
        mut self,
        control: std::sync::Arc<elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl>,
    ) -> Self {
        self.surface = Some(control);
        self
    }

    /// Whether `name` is a tool of the latest request. Without a control
    /// (an assembly that has none) every well-formed name is taken as one.
    fn request_has(&self, name: &str) -> bool {
        self.surface
            .as_ref()
            .is_none_or(|control| control.current().is_some_and(|plan| plan.knows(name)))
    }

    fn get(&self, provider_tool_name: &str) -> Option<&ToolkitAttribution> {
        self.by_tool_name.get(provider_tool_name)
    }
}

impl ToolkitAttribution {
    fn insert_into(&self, metadata: &mut Value) {
        let Value::Object(object) = metadata else {
            return;
        };
        object.insert("toolkit_name".to_owned(), json!(self.name));
        object.insert("toolkit_type".to_owned(), json!(self.kind));
        if let Some(toolkit_id) = self.id {
            object.insert("toolkit_id".to_owned(), json!(toolkit_id));
        }
    }
}

#[derive(Clone)]
struct ApplicationToolPresentation {
    display_name: String,
    /// The name the child ADK agent stamps on its events as `author`, when it
    /// differs from the tool name the parent called (a launched capability).
    agent_name: Option<String>,
    agent_type: String,
    model_name: String,
    child_tools: ApplicationToolPresentationCatalog,
    guards: ApplicationToolGuardCatalogs,
}

#[derive(Clone, Default)]
pub(crate) struct ApplicationToolGuardCatalogs {
    sensitive_tools: SensitiveToolCatalog,
    delegated_authorization: DelegatedAuthorizationCatalog,
    internal_tools: InternalToolCatalog,
    /// The delegation evidence of the child this tool calls (ADR-0044
    /// decision 3): its depth, effective grant digest and any refusal.
    delegation: Option<DelegationEvidence>,
    /// FU-291: why a fan-out member cannot run this saved pipeline tool
    /// durably, read from its definition when it was materialized.
    tool_pipeline_refusal: Option<super::graph::compiler::ToolPipelineCause>,
    /// ADR-0045 Amendment 1: this agent's toolkits offer `wait_for_ci`, so
    /// it can pause the run on an external condition.
    waits_for_ci: bool,
    /// Track D2b: this saved pipeline (or a descendant) contains a
    /// `Parallel`/`Map` fan-out node.
    has_fanout: bool,
    /// ADR-0080: the call is answered with a refusal after its pause, so the
    /// child and its tools were not built and no card of it runs anything.
    stopped: bool,
}

impl ApplicationToolGuardCatalogs {
    #[must_use]
    pub(crate) fn same_guards(&self, other: &Self) -> bool {
        self.sensitive_tools
            .same_policy_entries(&other.sensitive_tools)
            && self.delegated_authorization == other.delegated_authorization
            && self.internal_tools == other.internal_tools
            && self.delegation == other.delegation
            && self.tool_pipeline_refusal == other.tool_pipeline_refusal
            && self.waits_for_ci == other.waits_for_ci
            && self.has_fanout == other.has_fanout
            && self.stopped == other.stopped
    }

    pub(crate) const fn new(
        sensitive_tools: SensitiveToolCatalog,
        delegated_authorization: DelegatedAuthorizationCatalog,
        internal_tools: InternalToolCatalog,
    ) -> Self {
        Self {
            sensitive_tools,
            delegated_authorization,
            internal_tools,
            delegation: None,
            tool_pipeline_refusal: None,
            waits_for_ci: false,
            has_fanout: false,
            stopped: false,
        }
    }

    /// Track D2b: record whether this tool or its closure runs `Parallel`/`Map`.
    #[must_use]
    pub(crate) const fn with_fanout(mut self, has_fanout: bool) -> Self {
        self.has_fanout = has_fanout;
        self
    }

    /// The same guards, with whether the agent's toolkits offer
    /// `wait_for_ci` (ADR-0045 Amendment 1).
    #[must_use]
    pub(crate) const fn with_external_wait(mut self, waits_for_ci: bool) -> Self {
        self.waits_for_ci = waits_for_ci;
        self
    }

    /// FU-291: the cause a member cannot run this pipeline tool durably.
    pub(crate) const fn with_tool_pipeline_refusal(
        mut self,
        refusal: Option<super::graph::compiler::ToolPipelineCause>,
    ) -> Self {
        self.tool_pipeline_refusal = refusal;
        self
    }

    /// The child's delegation evidence, when it was delegated.
    pub(crate) const fn delegation(&self) -> Option<&DelegationEvidence> {
        self.delegation.as_ref()
    }

    /// The same guards with the child's delegation evidence.
    #[must_use]
    pub(crate) fn with_delegation(mut self, delegation: Option<DelegationEvidence>) -> Self {
        self.delegation = delegation;
        self
    }

    /// The first way this agent's own tools can pause the run, if any
    /// (ADR-0045 A1.6, C0 #4112). Only a tool that waits for a person or an
    /// outside condition counts: `planner` and every other internal tool that
    /// never pauses do not make a nested agent guarded.
    #[must_use]
    pub(crate) fn pause_kind(&self) -> Option<NestedPauseKind> {
        if !self.sensitive_tools.is_empty() {
            Some(NestedPauseKind::Approval)
        } else if !self.delegated_authorization.is_empty() {
            Some(NestedPauseKind::DelegatedAuthorization)
        } else if self.internal_tools.ask_user_enabled() {
            Some(NestedPauseKind::Question)
        } else if self.waits_for_ci {
            Some(NestedPauseKind::ExternalCondition)
        } else {
            None
        }
    }
}

/// The kinds of pause a nested agent's own tools can raise (ADR-0045 A1.6).
///
/// This is the one place a pause kind is named for the nested-pause path:
/// [`ApplicationToolGuardCatalogs::pause_kind`] reads it at assembly, and
/// [`Self::admitted_by`] admits a resumed card against the child's tools.
/// `ExternalCondition` (`wait_for_ci`, C1 #4120) parks the whole run; the
/// mixed-parent hold (`turn_hold.rs`) stops the parent's turn on it as on
/// any nested pause.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum NestedPauseKind {
    /// A sensitive tool that needs an approval.
    Approval,
    /// A toolkit that needs the person's delegated authorization.
    DelegatedAuthorization,
    /// `ask_user`: a question for the person.
    Question,
    /// `wait_for_ci`: a wait for an external condition, decided by Main
    /// (ADR-0045 Amendment 1).
    ExternalCondition,
}

impl NestedPauseKind {
    /// The kind of pause a resumed card answers.
    #[must_use]
    pub(crate) fn of_decision(decision: &super::direct_hitl::ResolvedDirectHitlDecision) -> Self {
        if decision.is_delegated_authorization() {
            Self::DelegatedAuthorization
        } else if decision.is_clarifying_question() {
            Self::Question
        } else if decision.is_external_condition() {
            Self::ExternalCondition
        } else {
            Self::Approval
        }
    }

    /// Whether `guards` (the paused child's own tools) can raise this pause
    /// for `tool_name`. A card the child could not have raised fails closed.
    #[must_use]
    pub(crate) fn admitted_by(
        self,
        guards: &ApplicationToolGuardCatalogs,
        tool_name: &str,
    ) -> bool {
        if guards.stopped {
            return true;
        }
        match self {
            // The requirement travels on the decision and is re-proved when
            // the authorization is replayed.
            Self::DelegatedAuthorization => true,
            Self::Question => guards.internal_tools.ask_user_enabled(),
            Self::ExternalCondition => {
                guards.waits_for_ci && tool_name == elitea_agent_runtime::toolkits::WAIT_FOR_CI
            }
            Self::Approval => guards.sensitive_tools.policy_for(tool_name).is_some(),
        }
    }
}

impl ApplicationToolPresentation {
    fn same_presentation(&self, other: &Self) -> bool {
        self.display_name == other.display_name
            && self.agent_type == other.agent_type
            && self.model_name == other.model_name
            && self.child_tools.matches_static_entries(&other.child_tools)
            && self.guards.same_guards(&other.guards)
    }

    fn toolkit_type(&self) -> &'static str {
        if self.agent_type == "pipeline" {
            "pipeline"
        } else {
            "application"
        }
    }
}

impl ApplicationToolPresentationCatalog {
    pub(crate) fn merge_exact(&mut self, other: Self) -> Result<(), AgentEventProjectionError> {
        if other
            .by_tool_name
            .keys()
            .any(|key| self.by_tool_name.contains_key(key))
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        std::sync::Arc::make_mut(&mut self.by_tool_name)
            .extend(std::sync::Arc::unwrap_or_clone(other.by_tool_name));
        Ok(())
    }

    pub(super) fn agent_tool_names(&self) -> impl Iterator<Item = &str> {
        self.by_tool_name
            .iter()
            .filter_map(|(name, entry)| (entry.agent_type == "agent").then_some(name.as_str()))
    }

    /// The saved pipelines this Agent calls as tools (FU-291): durable, and so
    /// replayable, only where a fan-out member lends its admission.
    pub(super) fn pipeline_tool_names(&self) -> impl Iterator<Item = &str> {
        self.by_tool_name
            .iter()
            .filter_map(|(name, entry)| (entry.agent_type == "pipeline").then_some(name.as_str()))
    }
    pub(crate) fn insert(
        &mut self,
        tool_name: String,
        display_name: String,
        agent_type: String,
    ) -> Result<(), AgentEventProjectionError> {
        self.insert_runtime(
            tool_name,
            display_name,
            agent_type,
            "nested-model".to_owned(),
            Self::default(),
            ApplicationToolGuardCatalogs::default(),
        )
    }

    /// Enable per-call presentation registration for Orchestrator `launch_capability`.
    #[must_use]
    pub(crate) fn with_dynamic_calls(mut self) -> Self {
        if self.dynamic_by_call_id.is_none() {
            self.dynamic_by_call_id =
                Some(std::sync::Arc::new(std::sync::Mutex::new(BTreeMap::new())));
        }
        self
    }

    #[must_use]
    pub(crate) fn allows_dynamic_calls(&self) -> bool {
        self.dynamic_by_call_id.is_some()
    }

    fn build_presentation(
        display_name: String,
        agent_type: String,
        model_name: String,
        child_tools: Self,
        guards: ApplicationToolGuardCatalogs,
    ) -> Result<ApplicationToolPresentation, AgentEventProjectionError> {
        if display_name.is_empty()
            || display_name.len() > MAX_CONTEXT_TEXT_BYTES
            || display_name.chars().any(char::is_control)
            || !matches!(agent_type.as_str(), "agent" | "pipeline")
            || model_name.is_empty()
            || model_name.len() > MAX_CONTEXT_TEXT_BYTES
            || model_name.chars().any(char::is_control)
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        Ok(ApplicationToolPresentation {
            display_name,
            agent_name: None,
            agent_type,
            model_name,
            child_tools,
            guards,
        })
    }

    pub(crate) fn register_dynamic_call(
        &self,
        call_id: String,
        display_name: String,
        agent_type: String,
        model_name: String,
        child_tools: Self,
        guards: ApplicationToolGuardCatalogs,
    ) -> Result<(), AgentEventProjectionError> {
        if !valid_tool_identity(&call_id) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let Some(store) = self.dynamic_by_call_id.as_ref() else {
            return Err(AgentEventProjectionError::invalid_state());
        };
        let presentation =
            Self::build_presentation(display_name, agent_type, model_name, child_tools, guards)?;
        let mut guard = store
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some(existing) = guard.get(&call_id) {
            if existing.same_presentation(&presentation) {
                return Ok(());
            }
            return Err(AgentEventProjectionError::invalid_state());
        }
        if guard.len() >= super::orchestrator::MAX_DYNAMIC_LAUNCH_CALLS {
            return Err(AgentEventProjectionError::invalid_state());
        }
        guard.insert(call_id, presentation);
        Ok(())
    }

    /// Registers a call whose child is not built, because the call is answered
    /// with a refusal and not resumed (ADR-0080).
    pub(crate) fn register_stopped_call(
        &self,
        call_id: String,
        model_name: String,
    ) -> Result<(), AgentEventProjectionError> {
        self.register_dynamic_call(
            call_id,
            "toolkit".to_owned(),
            "agent".to_owned(),
            model_name,
            Self::default(),
            ApplicationToolGuardCatalogs {
                stopped: true,
                ..ApplicationToolGuardCatalogs::default()
            },
        )
    }

    fn matches_static_entries(&self, other: &Self) -> bool {
        self.dynamic_by_call_id.is_some() == other.dynamic_by_call_id.is_some()
            && self.by_tool_name.len() == other.by_tool_name.len()
            && self.by_tool_name.iter().all(|(name, entry)| {
                other
                    .by_tool_name
                    .get(name)
                    .is_some_and(|other_entry| entry.same_presentation(other_entry))
            })
    }

    #[cfg(test)]
    pub(crate) fn dynamic_delegation_depth_for_tests(&self, call_id: &str) -> Option<u32> {
        self.get_dynamic_call(call_id)
            .and_then(|entry| entry.guards.delegation().map(|ev| ev.depth))
    }

    /// Name the child agent of a registered launch: the author its events
    /// carry, which differs from the `launch_capability` tool name.
    pub(crate) fn name_dynamic_call_agent(
        &self,
        call_id: &str,
        agent_name: String,
    ) -> Result<(), AgentEventProjectionError> {
        let Some(store) = self.dynamic_by_call_id.as_ref() else {
            return Err(AgentEventProjectionError::invalid_state());
        };
        let mut guard = store
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let entry = guard
            .get_mut(call_id)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        entry.agent_name = Some(agent_name);
        Ok(())
    }

    #[must_use]
    fn get_dynamic_call(&self, call_id: &str) -> Option<ApplicationToolPresentation> {
        let store = self.dynamic_by_call_id.as_ref()?;
        store
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .get(call_id)
            .cloned()
    }

    pub(crate) fn insert_runtime(
        &mut self,
        tool_name: String,
        display_name: String,
        agent_type: String,
        model_name: String,
        child_tools: Self,
        guards: ApplicationToolGuardCatalogs,
    ) -> Result<(), AgentEventProjectionError> {
        let presentation =
            Self::build_presentation(display_name, agent_type, model_name, child_tools, guards)?;
        if !valid_tool_identity(&tool_name)
            || std::sync::Arc::make_mut(&mut self.by_tool_name)
                .insert(tool_name, presentation)
                .is_some()
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        Ok(())
    }

    fn get(&self, tool_name: &str) -> Option<&ApplicationToolPresentation> {
        self.by_tool_name.get(tool_name)
    }

    #[must_use]
    pub(crate) fn contains_runtime_tool(&self, tool_name: &str) -> bool {
        self.by_tool_name.contains_key(tool_name)
            || (self.allows_dynamic_calls()
                && tool_name == super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME)
    }

    #[must_use]
    pub(crate) fn child_tools_for_call(&self, tool_name: &str, call_id: &str) -> Option<Self> {
        if let Some(entry) = self.by_tool_name.get(tool_name) {
            return Some(entry.child_tools.clone());
        }
        if tool_name == super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME {
            return self
                .get_dynamic_call(call_id)
                .map(|entry| entry.child_tools);
        }
        None
    }

    /// FU-291 D-7: why a fan-out member cannot run this Agent's saved pipeline
    /// tools durably: one holds Code or an Agent node, or one sits below
    /// another Agent. `None` when every pipeline tool can.
    /// `self` is a scoped Agent node's catalog: its saved Agent, whose own
    /// tools are read.
    #[must_use]
    pub(crate) fn fanout_tool_pipeline_refusal(
        &self,
    ) -> Option<super::graph::compiler::ToolPipelineCause> {
        self.by_tool_name
            .values()
            .find_map(|agent| agent.child_tools.direct_tool_pipeline_refusal())
    }

    fn direct_tool_pipeline_refusal(&self) -> Option<super::graph::compiler::ToolPipelineCause> {
        self.by_tool_name
            .values()
            .find_map(|entry| match entry.agent_type.as_str() {
                "pipeline" => entry.guards.tool_pipeline_refusal,
                _ => entry.child_tools.direct_tool_pipeline_refusal(),
            })
    }

    /// Whether a saved pipeline is among these tools or any nested tools.
    #[must_use]
    pub(crate) fn has_pipeline_descendant(&self) -> bool {
        self.by_tool_name.values().any(|entry| {
            entry.agent_type == "pipeline" || entry.child_tools.has_pipeline_descendant()
        })
    }

    pub(crate) fn child_tools(&self, tool_name: &str) -> Option<&Self> {
        self.get(tool_name)
            .map(|presentation| &presentation.child_tools)
    }

    /// Test-only: the delegation evidence a nested tool's step records.
    #[cfg(test)]
    pub(crate) fn delegation_of(&self, tool_name: &str) -> Option<&DelegationEvidence> {
        self.get(tool_name)
            .and_then(|presentation| presentation.guards.delegation.as_ref())
    }

    /// The guards of one nested tool call, for the resume's leaf admission.
    ///
    /// A launched capability has no entry by its tool name; its guards are the
    /// ones registered for this call.
    pub(crate) fn nested_guards_for_call(
        &self,
        tool_name: &str,
        call_id: &str,
    ) -> Option<ApplicationToolGuardCatalogs> {
        if let Some(entry) = self.get(tool_name) {
            return Some(entry.guards.clone());
        }
        (tool_name == super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME)
            .then(|| self.get_dynamic_call(call_id).map(|entry| entry.guards))
            .flatten()
    }

    /// Whether any of these tools, or a tool below them, can pause the run
    /// (ADR-0045 A1.6, C0 #4112): a nested agent whose own tools can pause
    /// ([`ApplicationToolGuardCatalogs::pause_kind`]), or a saved pipeline,
    /// whose nodes can. A nested agent that holds only `planner` or another
    /// internal tool that never pauses is not one.
    ///
    /// A parent with its own tools holds the rest of its turn when such a
    /// child pauses (`turn_hold.rs`); it is no longer refused at assembly.
    #[must_use]
    pub(crate) fn has_pausing_descendant(&self) -> bool {
        self.by_tool_name.values().any(|presentation| {
            presentation.agent_type == "pipeline"
                || presentation.guards.pause_kind().is_some()
                || presentation.child_tools.has_pausing_descendant()
        })
    }

    /// Whether any static attached application or descendant holds a
    /// `Parallel`/`Map` fan-out node (Track D2b).
    #[must_use]
    pub(crate) fn has_fanout_descendant(&self) -> bool {
        self.by_tool_name.values().any(|presentation| {
            presentation.guards.has_fanout || presentation.child_tools.has_fanout_descendant()
        })
    }
}

/// Pipeline-only projection identity kept separate from the public chat thread.
pub(crate) struct PipelineProjectionInput {
    pub(crate) ordinary: OrdinaryProjectionInput,
    pub(crate) checkpoint_thread_id: String,
    pub(crate) should_continue: bool,
    pub(crate) hitl_resume: bool,
}

impl AgentEventProjectionContext {
    /// The conversation the turn's events stream to.
    #[must_use]
    pub(crate) fn stream_id(&self) -> &str {
        &self.stream_id
    }

    pub(crate) fn with_instruction_skills(mut self, skills: Vec<Value>) -> Self {
        self.invoked_skills.clone_from(&skills);
        self.applied_skills = skills;
        self
    }
    pub(crate) fn with_skipped_capabilities(mut self, skipped: Option<Value>) -> Self {
        self.skipped_capabilities = skipped;
        self
    }
    pub(crate) fn with_pipeline_trace_v1(mut self, enabled: bool) -> Self {
        self.pipeline_trace_v1 = enabled;
        self
    }
    pub(crate) fn with_pipeline_state_writers_v1(mut self, enabled: bool) -> Self {
        self.pipeline_state_writers_v1 = enabled;
        self
    }
    pub(crate) fn ordinary(
        input: OrdinaryProjectionInput,
    ) -> Result<Self, AgentEventProjectionError> {
        let context = Self {
            stream_id: input.stream_id,
            message_id: input.message_id,
            execution_generation: input.execution_generation,
            sio_event: input.sio_event,
            tool_thread_id: input.thread_id.clone(),
            thread_id: input.thread_id,
            project_id: input.project_id,
            chat_project_id: input.chat_project_id,
            root_agent_name: input.root_agent_name,
            model_name: input.model_name,
            application_details: input.application_details,
            graph_checkpoint_thread_id: None,
            should_continue: input.should_continue,
            hitl_resume: false,
            parallel_reconcile: false,
            invoked_skills: Vec::new(),
            applied_skills: Vec::new(),
            skipped_capabilities: None,
            output_limit_behavior: OutputLimitBehavior::UserControlled,
            continuation_prefix: input.continuation_prefix,
            pipeline_trace_v1: false,
            pipeline_state_writers_v1: false,
        };
        validate_context(&context)?;
        Ok(context)
    }

    pub(crate) fn pipeline(
        input: PipelineProjectionInput,
    ) -> Result<Self, AgentEventProjectionError> {
        let mut context = Self::ordinary(input.ordinary)?;
        // The writer names a saved pipeline tool's thread under the
        // pipeline's session (`pipeline.rs` passes `plan.session_id()` as the
        // conversation thread), which is this checkpoint thread.
        context
            .tool_thread_id
            .clone_from(&input.checkpoint_thread_id);
        context.graph_checkpoint_thread_id = Some(input.checkpoint_thread_id);
        context.should_continue = input.should_continue;
        context.hitl_resume = input.hitl_resume;
        context.output_limit_behavior = OutputLimitBehavior::Suppressed;
        validate_context(&context)?;
        Ok(context)
    }

    fn nested(
        &self,
        root_agent_name: String,
        model_name: String,
        graph_checkpoint_thread_id: Option<String>,
    ) -> Result<Self, AgentEventProjectionError> {
        let context = Self {
            stream_id: self.stream_id.clone(),
            message_id: self.message_id.clone(),
            execution_generation: self.execution_generation.clone(),
            sio_event: self.sio_event.clone(),
            thread_id: self.thread_id.clone(),
            project_id: self.project_id.clone(),
            chat_project_id: self.chat_project_id.clone(),
            root_agent_name,
            model_name,
            application_details: self.application_details.clone(),
            graph_checkpoint_thread_id,
            tool_thread_id: self.tool_thread_id.clone(),
            should_continue: self.should_continue,
            hitl_resume: self.hitl_resume,
            parallel_reconcile: self.parallel_reconcile,
            invoked_skills: Vec::new(),
            applied_skills: Vec::new(),
            skipped_capabilities: None,
            output_limit_behavior: OutputLimitBehavior::Suppressed,
            continuation_prefix: None,
            pipeline_trace_v1: self.pipeline_trace_v1,
            pipeline_state_writers_v1: self.pipeline_state_writers_v1,
        };
        validate_context(&context)?;
        Ok(context)
    }
}

#[cfg(test)]
impl AgentEventProjectionContext {
    pub(crate) fn fixture(application_details: Value) -> Self {
        Self {
            stream_id: "conversation-1".to_owned(),
            message_id: "message-1".to_owned(),
            execution_generation: "generation-1".to_owned(),
            sio_event: "chat_predict".to_owned(),
            thread_id: "thread-1".to_owned(),
            project_id: json!("00000000-0000-0000-0000-000000000007"),
            chat_project_id: json!("00000000-0000-0000-0000-000000000007"),
            root_agent_name: "root-agent".to_owned(),
            model_name: "model-1".to_owned(),
            application_details,
            graph_checkpoint_thread_id: None,
            tool_thread_id: "thread-1".to_owned(),
            should_continue: false,
            hitl_resume: false,
            parallel_reconcile: false,
            invoked_skills: Vec::new(),
            applied_skills: Vec::new(),
            skipped_capabilities: None,
            output_limit_behavior: OutputLimitBehavior::UserControlled,
            continuation_prefix: None,
            pipeline_trace_v1: true,
            pipeline_state_writers_v1: true,
        }
    }

    pub(crate) fn output_continuation_fixture(
        application_details: Value,
        previous_content: &str,
    ) -> Self {
        let mut context = Self::fixture(application_details);
        context.should_continue = true;
        context.continuation_prefix = Some(previous_content.to_owned());
        context
    }

    pub(crate) fn pipeline_fixture(application_details: Value) -> Self {
        let mut context = Self::fixture(application_details);
        context.graph_checkpoint_thread_id = Some("thread-1".to_owned());
        context.output_limit_behavior = OutputLimitBehavior::Suppressed;
        context
    }
}

struct ActiveModelTurn {
    event_id: String,
    timestamp_start: String,
    content: String,
    thinking: String,
    /// Every content part the turn's partial events carried, in order. ADK's
    /// Runner (`preserve_streamed_content`) fills a terminal event that
    /// arrives with NO content with exactly these parts, concatenated; the
    /// count is what tells that restatement apart from a terminal delta.
    streamed_parts: usize,
}

struct CompletedModelTurn {
    output_limited: bool,
}

/// What one COMPLETED tool call projects to: the entry, the chunks its output
/// must ride as when it does not fit a frame, and the two values the caller
/// still needs to name the event and hash the whole output.
struct CompletedToolProjection {
    entry: Value,
    chunks: Option<Vec<String>>,
    output: Option<String>,
    error: Option<String>,
}

#[derive(Clone)]
struct ActiveToolCall {
    name: String,
    /// Exact provider-produced arguments retained only for result correlation
    /// and the private sensitive-call identity. Browser events must use
    /// `public_arguments` instead.
    arguments: Value,
    public_arguments: Value,
    timestamp_start: String,
    original_batch_event_id: String,
    application: Option<ApplicationToolPresentation>,
    sibling_ordinal: Option<usize>,
    pipeline_node_name: Option<String>,
    toolkit: Option<ToolkitAttribution>,
    /// A `call_tool` or `read_tools` call: the carrier of ADR-0073, whose
    /// card shows the tool asked for but which is no run of that tool.
    carrier: bool,
    /// The tool a `call_tool` or `read_tools` call is about (ADR-0073), shown
    /// in the tool-call record in place of the carrier's own name.
    display_name: Option<String>,
    /// A fixed Parallel member's call: it may stay open beside its siblings.
    fanout_member: bool,
    /// The member tier (`fo1_` call id, ordinal) that keys a Parallel
    /// member's call and its descendants, as its fan-out frames and cards do.
    member_tier: Option<(String, usize)>,
}

#[derive(Clone, PartialEq)]
pub(super) struct AgentPathTier {
    pub(super) name: String,
    pub(super) call_id: String,
    pub(super) sibling_ordinal: Option<usize>,
}

struct DescendantAgentProjector {
    tier: AgentPathTier,
    projector: Box<AgentEventProjector>,
}

/// Sanitized completion selected by the application/ad-hoc assembler.
///
/// ADK stream EOS and a model final-response event are not sufficient to pick
/// the application result: stored pipelines can declare a different terminal
/// output key. Production construction stays closed until that result adapter
/// is implemented.
pub(crate) struct CompletedAgentBrowserOutput {
    content: String,
    thread_id: String,
    execution_finished: bool,
    context_info: Value,
}

impl CompletedAgentBrowserOutput {
    pub(crate) fn ordinary(
        content: String,
        thread_id: String,
    ) -> Result<Self, AgentEventProjectionError> {
        validate_public_text(&thread_id)?;
        if content.len() > MAX_COMPLETED_CONTENT_BYTES {
            return Err(AgentEventProjectionError::output(
                ProtocolError::ResourceExhausted(
                    "the completed agent content exceeds its approved limit",
                ),
            ));
        }
        // Empty content is admitted here and decided in `finish_after_eos`:
        // only the projector knows whether the turn stopped on its output
        // limit. A model that spends every output token reasoning (no visible
        // text, no tool call) ends with an empty answer AND the Continue
        // offer; refusing it here turned that offer into a generic runtime
        // failure.
        if content.contains('\0') {
            return Err(AgentEventProjectionError::output(
                ProtocolError::InvalidInput("the completed agent content is malformed"),
            ));
        }
        Ok(Self {
            content,
            thread_id,
            execution_finished: true,
            context_info: Value::Null,
        })
    }
}

#[cfg(test)]
impl CompletedAgentBrowserOutput {
    pub(crate) fn fixture(content: &str) -> Self {
        Self {
            content: content.to_owned(),
            thread_id: "thread-1".to_owned(),
            execution_finished: true,
            context_info: Value::Null,
        }
    }
}

struct OrdinaryModelEvent {
    content: String,
    thinking: String,
    /// `false` for a provider delta (`partial`), which always appends; `true`
    /// for the aggregated final response, which may restate the whole turn.
    aggregate: bool,
    closes_turn: bool,
    output_limited: bool,
    timestamp: String,
}

/// What `finish_model_event` needs from `project_model_event`.
struct ModelTurnTail<'a> {
    event: &'a Event,
    timestamp: String,
    timestamp_start: String,
    output_limited: bool,
    closes_turn: bool,
    starts_turn: bool,
    streamed_parts: usize,
    content_delta: String,
    thinking_delta: String,
}

enum ProjectionState {
    Created,
    Started,
    Active(ActiveModelTurn),
    Complete(CompletedModelTurn),
    PrinterComplete,
    StaticComplete,
    Paused,
    Finished,
}

/// Stateful ordinary-text compatibility projector.
#[allow(clippy::struct_excessive_bools)] // Independent run modes, each set once at assembly.
pub(crate) struct AgentEventProjector {
    context: AgentEventProjectionContext,
    state: ProjectionState,
    invocation_id: Option<String>,
    active_tools: BTreeMap<String, ActiveToolCall>,
    /// FU-246: open calls of a fixed Parallel member's own Agent that paused
    /// on a ledger card; its resumed Agent re-emits each identical call once.
    member_paused_calls: BTreeSet<String>,
    sensitive_tools: SensitiveToolCatalog,
    /// The catalog of the run's sub-agents, which may ask for tools the run
    /// itself does not (the discovery floor, ADR-0080).
    subagent_tools: Option<Box<SensitiveToolCatalog>>,
    delegated_authorization: DelegatedAuthorizationCatalog,
    application_tools: ApplicationToolPresentationCatalog,
    toolkit_attribution: ToolkitAttributionCatalog,
    descendants: BTreeMap<String, DescendantAgentProjector>,
    pipeline_result: Option<String>,
    static_pause_proof: Option<Value>,
    static_tool_pauses: BTreeMap<String, Value>,
    /// #3424: the Printer text of each static tool pause that stopped after a
    /// Printer, with its pause id, in the order the pauses were projected:
    /// the paused turn's answer shows them in that order.
    static_tool_printer_outputs: Vec<(String, String)>,
    fanout_started_at: BTreeMap<String, DateTime<Utc>>,
    fanout_member_started_at: BTreeMap<String, DateTime<Utc>>,
    saw_pipeline_node_events: bool,
    continuation_overlap: Option<ContinuationOverlap>,
    checkpoint_recovery: bool,
    node_recovery_paused: bool,
    /// Where this run's step records go (ADR-0042, #1499); sub-agent
    /// projectors share the root's. `None` records nothing.
    run_steps: Option<RunStepSink>,
    /// The run's source count for the grounding indicator of the final
    /// message (ADR-0043 decision 5). Only the root projector of a run whose
    /// agent must cite has it.
    grounding: Option<crate::agents::grounding_model::GroundingSources>,
    /// ADR-0045 decision 4: how the run's model loop ended. A run that
    /// stopped at its step limit under an unattended grant is
    /// `RunEnd::StepLimit` (`close_for_step_limit`).
    run_end: RunEnd,
    /// #4929: the run's last permitted step was an answer without tools. The
    /// final `full_message` then carries `step_limit_answered: true`.
    step_limit_answered: bool,
    /// ADR-0050 decision 9b2: an idle compaction emits no `agent_start` and
    /// completes with an empty result.
    idle_compaction: bool,
    /// ADR-0058 E6.9: the typed refusals of the run's tool calls, by call
    /// id, for the blocked notice of their `agent_tool_error`. `None`: the
    /// run records none (a pipeline root, an idle compaction, a test).
    tool_notices: Option<std::sync::Arc<elitea_agent_runtime::tool_notice::ToolNotices>>,
}

/// How the run's model loop ended, for the final `full_message`.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum RunEnd {
    /// The model loop ended as usual.
    Ordinary,
    /// The run stopped at its step limit under an unattended grant.
    StepLimit,
}

/// A projector's step recorder. Only the root records the run's output step.
#[derive(Clone)]
struct RunStepSink {
    recorder: std::sync::Arc<crate::protocol::run_steps::RunStepRecorder>,
    root: bool,
    agent: StepAgent,
}

/// Which agent of the run a projector's steps belong to (#4154). The root is
/// depth 0 and has no parent call.
#[derive(Clone, Default)]
struct StepAgent {
    depth: u32,
    name: String,
    parent_call_id: String,
}

const MAX_CONTINUATION_OVERLAP_CHARS: usize = 150;

struct ContinuationOverlap {
    previous_content: String,
    raw_content: String,
    removed_prefix_bytes: Option<usize>,
    injected_separator: bool,
    /// Bytes of the projected text already returned. `project` returns only
    /// what lies beyond them, so the caller can append it as a delta.
    emitted_bytes: usize,
}

impl ContinuationOverlap {
    fn new(previous_content: String) -> Self {
        Self {
            previous_content,
            raw_content: String::new(),
            removed_prefix_bytes: None,
            injected_separator: false,
            emitted_bytes: 0,
        }
    }

    /// Fold one model event into the continuation and return the NEW projected
    /// text: the part of the trimmed continuation that no earlier call
    /// returned. Returning the whole projection made every partial after the
    /// overlap buffer flushed re-append everything streamed so far.
    fn project(
        &mut self,
        current: String,
        aggregate: bool,
        closes_turn: bool,
    ) -> Result<String, AgentEventProjectionError> {
        let projected = self.projection(current, aggregate, closes_turn)?;
        let delta = projected
            .get(self.emitted_bytes..)
            .map(ToOwned::to_owned)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        self.emitted_bytes = projected.len();
        Ok(delta)
    }

    fn projection(
        &mut self,
        current: String,
        aggregate: bool,
        closes_turn: bool,
    ) -> Result<String, AgentEventProjectionError> {
        merge_stream_value(&mut self.raw_content, current, aggregate)?;
        if self.removed_prefix_bytes.is_none() {
            if !closes_turn && self.raw_content.chars().count() <= MAX_CONTINUATION_OVERLAP_CHARS {
                return Ok(String::new());
            }
            let trimmed = trim_continuation_overlap(&self.previous_content, &self.raw_content);
            self.injected_separator = trimmed
                .strip_prefix(' ')
                .is_some_and(|content| content == self.raw_content);
            self.removed_prefix_bytes = Some(self.raw_content.len().saturating_sub(trimmed.len()));
        }
        let removed = self.removed_prefix_bytes.unwrap_or_default();
        let projected = self
            .raw_content
            .get(removed..)
            .map(ToOwned::to_owned)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        if self.injected_separator {
            let mut separated = String::with_capacity(projected.len().saturating_add(1));
            separated.push(' ');
            separated.push_str(&projected);
            Ok(separated)
        } else {
            Ok(projected)
        }
    }

    fn completed(&self, content: &str) -> String {
        trim_continuation_overlap(&self.previous_content, content)
    }
}

impl AgentEventProjector {
    pub(crate) fn new(
        context: AgentEventProjectionContext,
    ) -> Result<Self, AgentEventProjectionError> {
        Self::with_sensitive_tools(context, SensitiveToolCatalog::default())
    }

    pub(crate) fn with_sensitive_tools(
        context: AgentEventProjectionContext,
        sensitive_tools: SensitiveToolCatalog,
    ) -> Result<Self, AgentEventProjectionError> {
        Self::with_tool_catalogs(
            context,
            sensitive_tools,
            ApplicationToolPresentationCatalog::default(),
        )
    }

    pub(crate) fn with_tool_catalogs(
        context: AgentEventProjectionContext,
        sensitive_tools: SensitiveToolCatalog,
        application_tools: ApplicationToolPresentationCatalog,
    ) -> Result<Self, AgentEventProjectionError> {
        Self::with_runtime_catalogs(
            context,
            sensitive_tools,
            DelegatedAuthorizationCatalog::default(),
            application_tools,
        )
    }

    pub(crate) fn with_runtime_catalogs(
        context: AgentEventProjectionContext,
        sensitive_tools: SensitiveToolCatalog,
        delegated_authorization: DelegatedAuthorizationCatalog,
        application_tools: ApplicationToolPresentationCatalog,
    ) -> Result<Self, AgentEventProjectionError> {
        validate_context(&context)?;
        let continuation_overlap = context
            .continuation_prefix
            .clone()
            .filter(|content| !content.is_empty())
            .map(ContinuationOverlap::new);
        Ok(Self {
            context,
            state: ProjectionState::Created,
            invocation_id: None,
            active_tools: BTreeMap::new(),
            member_paused_calls: BTreeSet::new(),
            sensitive_tools,
            subagent_tools: None,
            delegated_authorization,
            application_tools,
            toolkit_attribution: ToolkitAttributionCatalog::default(),
            descendants: BTreeMap::new(),
            pipeline_result: None,
            static_pause_proof: None,
            static_tool_pauses: BTreeMap::new(),
            static_tool_printer_outputs: Vec::new(),
            fanout_started_at: BTreeMap::new(),
            fanout_member_started_at: BTreeMap::new(),
            saw_pipeline_node_events: false,
            continuation_overlap,
            checkpoint_recovery: false,
            node_recovery_paused: false,
            run_steps: None,
            grounding: None,
            run_end: RunEnd::Ordinary,
            step_limit_answered: false,
            idle_compaction: false,
            tool_notices: None,
        })
    }

    /// Judge the pauses of the run's sub-agents by the catalog they run under.
    #[must_use]
    pub(crate) fn with_subagent_tools(mut self, catalog: Option<SensitiveToolCatalog>) -> Self {
        self.subagent_tools = catalog.map(Box::new);
        self
    }

    /// Attach the toolkit of each bound tool, so every tool frame names the
    /// toolkit that produced it (see [`ToolkitAttributionCatalog`]).
    #[must_use]
    pub(crate) fn with_toolkit_attribution(mut self, catalog: ToolkitAttributionCatalog) -> Self {
        self.toolkit_attribution = catalog;
        self
    }

    /// Read the typed refusal of each tool call from `notices` (ADR-0058
    /// E6.9): the call's `agent_tool_error` carries its blocked notice.
    #[must_use]
    pub(crate) fn with_tool_notices(
        mut self,
        notices: std::sync::Arc<elitea_agent_runtime::tool_notice::ToolNotices>,
    ) -> Self {
        self.tool_notices = Some(notices);
        self
    }

    /// Restored generation replaces its interrupted browser attempt. The
    /// frozen continuation prefix is replayed before ADK starts producing.
    /// An idle compaction (ADR-0050 decision 9b2): no transcript frame but
    /// its context status and the empty result that settles the job.
    pub(crate) fn mark_idle_compaction(&mut self) {
        self.idle_compaction = true;
    }

    pub(crate) fn mark_checkpoint_recovery(&mut self) {
        self.checkpoint_recovery = true;
    }

    /// Emit the current `agent_start` event before the ADK stream is started.
    /// The lifecycle must durably acknowledge this batch before calling
    /// `NativeAgentInvocation::start`.
    pub(crate) fn start(
        &mut self,
        occurred_at: DateTime<Utc>,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(self.state, ProjectionState::Created) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        if self.idle_compaction {
            self.state = ProjectionState::Started;
            return Ok(ProjectedAgentEventBatch::new());
        }
        let event = self.event(
            "agent_start",
            &Value::Null,
            None,
            &json!({
                "invoked_skills": self.context.invoked_skills,
                "should_continue": self.context.should_continue && !self.checkpoint_recovery,
            }),
            occurred_at,
        )?;
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(event)?;
        if self.checkpoint_recovery
            && let Some(prefix) = self.context.continuation_prefix.as_deref()
        {
            let mut offset = 0;
            while offset < prefix.len() {
                let mut end = (offset + INLINE_TEXT_CHUNK_BYTES).min(prefix.len());
                while !prefix.is_char_boundary(end) {
                    end -= 1;
                }
                batch.push(self.event(
                    "agent_llm_chunk",
                    &Value::String(prefix[offset..end].to_owned()),
                    None,
                    &json!({}),
                    occurred_at,
                )?)?;
                offset = end;
            }
        }
        self.state = ProjectionState::Started;
        Ok(batch)
    }

    /// Project one ordinary root-agent ADK event.
    ///
    /// The returned batch contains at most four inline events. The caller must
    /// persist/send/ACK them in iteration order before polling ADK again.
    #[allow(clippy::too_many_lines)] // Keep event validation, original lineage, and browser projection in one ordered path.
    pub(crate) fn project(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        validate_event_id(&event.id)?;
        validate_invocation_id(&event.invocation_id)?;
        // #4929: the loop marks a run whose last step was an answer given
        // without tools. The marker has no content of its own.
        if event
            .provider_metadata
            .contains_key(adk_rust::agent::STEP_LIMIT_ANSWER_KEY)
        {
            self.step_limit_answered = true;
            return Ok(ProjectedAgentEventBatch::new());
        }
        let has_descendant_container = event
            .provider_metadata
            .contains_key(DESCENDANT_CONTAINER_INVOCATION_KEY);
        let has_descendant_call = event
            .provider_metadata
            .contains_key(DESCENDANT_PARENT_CALL_KEY);
        let has_descendant_checkpoint = event
            .provider_metadata
            .contains_key(DESCENDANT_CHECKPOINT_THREAD_KEY);
        // Only consume `FANOUT_FRAME_METADATA_KEY` at the projector that owns
        // this fan-out; frames routed from a descendant `/pt1:` tool pipeline
        // must reach that descendant projector first so outer tiers overlay.
        if !(has_descendant_container || has_descendant_call)
            && let Some((frame_type, metadata)) = super::graph::fanout_frames::stamped_frame(event)
                .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            // PM-5: a member that paused or ended closes its inline stream; a
            // resumed inline branch streams through a fresh projector.
            if frame_type == super::graph::fanout_frames::FANOUT_MEMBER_EVENT
                && let Some(status) = metadata.get("fanout_member_status_v1")
                && status["status"] != "start"
                && let Some(call) = status["parent_agent_call_id"].as_str()
                && call.starts_with("fo1_")
            {
                self.descendants.remove(call);
            }
            let mut batch = ProjectedAgentEventBatch::new();
            batch.push(self.event(
                frame_type,
                &Value::Null,
                None,
                &metadata,
                event.timestamp,
            )?)?;
            if frame_type == super::graph::fanout_frames::FANOUT_MEMBER_EVENT {
                if let Some(summary) = metadata.get("fanout_summary_v1") {
                    self.project_fanout_summary(&mut batch, &metadata, summary, event.timestamp)?;
                }
                self.project_fanout_member_trace(&mut batch, &metadata, event.timestamp)?;
            }
            return Ok(batch);
        }
        // Only consume `FANOUT_INLINE_MEMBER_KEY` at the projector that owns
        // this fan-out; events routed from a descendant `/pt1:` tool pipeline
        // must reach that descendant projector first so its outer tiers overlay
        // cleanly.
        if !(has_descendant_container || has_descendant_call)
            && let Some(tier) = inline_member_tier(event)?
        {
            return self.project_inline_member(event, &tier);
        }
        if let Some(projected) = super::pipeline::scoped_applications::project_root_scope_event(
            event,
            self.invocation_id.as_deref(),
        )
        .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            return self.project(&projected);
        }
        if let Some(retained) = super::application_tools::retained_application_events(event)
            .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            // Replayed events of an earlier generation: their steps were
            // reported by that generation.
            let _replay = self.run_steps.as_ref().map(|sink| sink.recorder.suspend());
            let mut batch = ProjectedAgentEventBatch::new();
            for original in retained {
                self.restore_retained_authorization(&original)?;
                for projected in self.project(&original)? {
                    batch.push(projected)?;
                }
            }
            return Ok(batch);
        }
        if !(has_descendant_container || has_descendant_call)
            && let Some(child_interrupt) = nested_pipeline_interrupt_child_event(
                event,
                &self.context.root_agent_name,
                self.context.graph_checkpoint_thread_id.as_deref(),
            )?
        {
            let batch = self.project_descendant_event(&child_interrupt.event)?;
            if child_interrupt.static_pause {
                let thread = self
                    .context
                    .graph_checkpoint_thread_id
                    .as_deref()
                    .ok_or_else(AgentEventProjectionError::invalid_state)?;
                self.static_pause_proof = Some(
                    pipeline_static_event_binding(event, &self.context.root_agent_name, thread)?
                        .public_proof(event)?,
                );
                self.pipeline_result = Some(STATIC_PAUSE_MESSAGE.to_owned());
                self.state = ProjectionState::StaticComplete;
                return Ok(batch);
            }
            if child_interrupt.printer_pause {
                let thread = self
                    .context
                    .graph_checkpoint_thread_id
                    .as_deref()
                    .ok_or_else(AgentEventProjectionError::invalid_state)?;
                let binding =
                    pipeline_printer_event_binding(event, &self.context.root_agent_name, thread)?;
                self.pipeline_result = Some(binding.output().to_owned());
                self.state = ProjectionState::PrinterComplete;
                return Ok(batch);
            }
            return replace_nested_interrupt_identity(
                batch,
                &child_interrupt.interrupt_id,
                &child_interrupt.call_digest,
            );
        }
        if has_descendant_container || has_descendant_call {
            if !(has_descendant_container && has_descendant_call) {
                return Err(AgentEventProjectionError::invalid_state());
            }
            for boundary in super::application_pipeline::projected_outer_boundaries(event)
                .map_err(|_| AgentEventProjectionError::invalid_state())?
            {
                let active = self
                    .projected_application_call(&boundary.container, &boundary.call)
                    .ok_or_else(AgentEventProjectionError::invalid_state)?;
                if self.projected_application_checkpoint_thread(&boundary.container, &boundary.call)
                    != Some(boundary.thread.as_str())
                    || active
                        .application
                        .as_ref()
                        .is_none_or(|app| app.agent_type != "pipeline")
                    || !boundary
                        .lineage
                        .matches_projection(
                            &active.original_batch_event_id,
                            active
                                .sibling_ordinal
                                .ok_or_else(AgentEventProjectionError::invalid_state)?,
                            &active.name,
                            &active.arguments,
                        )
                        .map_err(|_| AgentEventProjectionError::invalid_state())?
                {
                    return Err(AgentEventProjectionError::invalid_state());
                }
            }
            let static_pause = super::application_pipeline::static_pipeline_tool_pause(event)
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            let batch = self.project_descendant_event(event)?;
            if let Some(pause) = static_pause {
                // The turn ends at EOS as a completed result that carries the bounded
                // inventory (`finish_after_eos`), as a root pipeline's static pause does;
                // Main stores it on that message and continues from it.
                self.collect_static_tool_inventory(&pause)?;
                if let Some(output) = pause.printer_output
                    && !self
                        .static_tool_printer_outputs
                        .iter()
                        .any(|(id, _)| *id == pause.pause_id)
                {
                    self.static_tool_printer_outputs
                        .push((pause.pause_id, output));
                }
                self.pipeline_result = Some(self.static_tool_result());
            }
            return Ok(batch);
        }
        if let Some(skills) =
            super::instruction_authority::public_active_delta(&event.actions.state_delta)
        {
            self.context.applied_skills = skills;
        }
        if has_descendant_checkpoint {
            return Err(AgentEventProjectionError::invalid_state());
        }
        if pipeline_node_name(event)?.is_some()
            && !event
                .provider_metadata
                .contains_key(super::graph::state_modifier_trace::TRANSITIONAL_EDGE_METADATA_KEY)
            && !event
                .provider_metadata
                .contains_key(super::graph::pipeline_node_trace::PIPELINE_NODE_TRACE_METADATA_KEY)
            && !event
                .provider_metadata
                .contains_key(super::graph::pipeline_node_trace::PIPELINE_STATE_METADATA_KEY)
        {
            self.saw_pipeline_node_events = true;
        }
        if self
            .invocation_id
            .as_deref()
            .is_some_and(|expected| expected != event.invocation_id)
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        if let Some(request) = event.actions.tool_confirmation.as_ref().filter(|_| {
            event
                .provider_metadata
                .contains_key(FANOUT_MEMBER_PAUSE_KEY)
        }) {
            // One pause authority: a fixed Parallel member's own pause is its
            // ledger card. The confirmation is persisted (the resume proof)
            // and its open call waits for the member's resumed Agent.
            let call_id = request
                .function_call_id
                .as_deref()
                .filter(|id| {
                    self.active_tools.get(*id).is_some_and(|active| {
                        active.name == request.tool_name && active.arguments == request.args
                    })
                })
                .ok_or_else(AgentEventProjectionError::invalid_state)?;
            self.member_paused_calls.insert(call_id.to_owned());
            // The resumed Agent runs under a new invocation; it binds anew.
            self.invocation_id = None;
            return Ok(ProjectedAgentEventBatch::new());
        }
        if event.actions.tool_confirmation.is_some() {
            let batch = if event.provider_metadata.contains_key(ASK_USER_METADATA_KEY) {
                self.project_clarifying_question(event)?
            } else if event
                .provider_metadata
                .contains_key(super::external_wait::EXTERNAL_WAIT_METADATA_KEY)
            {
                self.project_external_condition(event)?
            } else if event
                .provider_metadata
                .contains_key(DELEGATED_AUTHORIZATION_METADATA_KEY)
            {
                self.project_delegated_authorization_confirmation(event)?
            } else {
                self.project_sensitive_confirmation(event)?
            };
            self.bind_invocation_id(event);
            return Ok(batch);
        }
        if event
            .provider_metadata
            .contains_key(super::application_tools::ROOT_FANOUT_PARK_METADATA_KEY)
        {
            let batch = self.project_root_fanout_parked(event)?;
            self.bind_invocation_id(event);
            return Ok(batch);
        }
        if event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY) {
            let batch = self.project_graph_interrupt(event)?;
            self.bind_invocation_id(event);
            return Ok(batch);
        }
        if event
            .provider_metadata
            .contains_key(PIPELINE_COMPLETED_METADATA_KEY)
        {
            let batch = self.project_pipeline_completion(event)?;
            self.bind_invocation_id(event);
            return Ok(batch);
        }
        validate_adk_event(event, &self.context.root_agent_name)?;
        let batch = if let Some(proof) = super::graph::code_debug::CodeDebugProof::from_event(event)
            .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            self.project_code_debug(event, &proof)?
        } else if let Some(trace) = super::graph::code_trace::CodeTraceEvent::from_event(event)
            .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            self.project_code_trace(event, &trace)?
        } else if let Some(result) =
            super::graph::code_result_trace::CodeResultEvent::from_event(event)
                .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            self.project_code_result(event, &result)?
        } else if let Some(node_trace) =
            super::graph::pipeline_node_trace::PipelineNodeTraceEvent::from_event(event)
                .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            self.project_pipeline_node(event, &node_trace)?
        } else if let Some(state_trace) =
            super::graph::pipeline_node_trace::PipelineStateEvent::from_event(event)
                .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            self.project_pipeline_state(event, &state_trace)?
        } else if let Some(edge) =
            super::graph::state_modifier_trace::TransitionalEdgeEvent::from_event(event)
                .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            self.project_transitional_edge(event, &edge)?
        } else if let Some(status) = super::context_status::ModelContextStatus::from_event(event)
            .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            self.project_context_status(event, &status)?
        } else {
            self.project_ordinary_event(event)?
        };
        self.bind_invocation_id(event);
        Ok(batch)
    }

    fn project_transitional_edge(
        &self,
        event: &Event,
        edge: &super::graph::state_modifier_trace::TransitionalEdgeEvent,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Active(_) | ProjectionState::Complete(_)
        ) || pipeline_node_name(event)? != Some(edge.node_id.as_str())
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(self.event(
            "agent_on_transitional_edge",
            &Value::Null,
            None,
            &json!({
                "name": "on_transitional_edge",
                "metadata": {
                    "langgraph_node": edge.node_id,
                    "original_name": edge.node_id,
                },
                "next_step": edge.next_step,
                "state": edge.state,
            }),
            event.timestamp,
        )?)?;
        Ok(batch)
    }

    fn project_context_status(
        &self,
        event: &Event,
        status: &super::context_status::ModelContextStatus,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Active(_) | ProjectionState::Complete(_)
        ) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(self.event(
            "agent_context_status", &Value::Null, None,
            &json!({
                "context_status": status,
                "model_scope": if pipeline_node_name(event)?.is_some() { "pipeline_node" } else { "agent" },
                "node_name": pipeline_node_name(event)?,
            }), event.timestamp,
        )?)?;
        Ok(batch)
    }

    fn project_ordinary_event(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        let tool_calls = event.tool_calls();
        let tool_results = event.tool_results();
        if !tool_calls.is_empty() && !tool_results.is_empty() {
            return Err(AgentEventProjectionError::invalid_state());
        }
        if !tool_results.is_empty() {
            return self.project_tool_results(event, &tool_results);
        }
        // FU-246: a member Agent resumed after its ledger card re-emits the
        // call it paused on, unchanged; that call is still open here, so the
        // replay is that call resuming, not a new model turn.
        if let [call] = tool_calls.as_slice()
            && let Some(id) = call.call_id
            && self.member_paused_calls.contains(id)
            && self
                .active_tools
                .get(id)
                .is_some_and(|active| active.name == call.name && active.arguments == *call.args)
        {
            self.member_paused_calls.remove(id);
            return Ok(ProjectedAgentEventBatch::new());
        }
        let Some(model_event) = ordinary_model_event(event, !tool_calls.is_empty())? else {
            return Ok(ProjectedAgentEventBatch::new());
        };
        let mut batch = self.project_model_event(event, model_event)?;
        if !tool_calls.is_empty() {
            self.project_tool_starts(event, &tool_calls, &mut batch)?;
        }
        Ok(batch)
    }

    /// Restore card metadata only in the projector. This does not grant tool execution.
    fn restore_retained_authorization(
        &mut self,
        event: &Event,
    ) -> Result<(), AgentEventProjectionError> {
        let Some(request) = &event.actions.tool_confirmation else {
            return Ok(());
        };
        let Some(encoded) = event
            .provider_metadata
            .get(DELEGATED_AUTHORIZATION_METADATA_KEY)
        else {
            return Ok(());
        };
        let requirement = decode_delegated_authorization_requirement(encoded)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let container = event
            .provider_metadata
            .get(DESCENDANT_CONTAINER_INVOCATION_KEY)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let parent = event
            .provider_metadata
            .get(DESCENDANT_PARENT_CALL_KEY)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        if self.invocation_id.as_deref() == Some(container) {
            let descendant = self
                .descendants
                .get_mut(parent)
                .ok_or_else(AgentEventProjectionError::invalid_state)?;
            let catalog = &mut descendant.projector.delegated_authorization;
            if let Some(expected) = catalog.requirement_for(&request.tool_name) {
                if !expected.same_authority(&requirement) {
                    return Err(AgentEventProjectionError::invalid_state());
                }
            } else {
                catalog
                    .insert(&request.tool_name, requirement)
                    .map_err(|()| AgentEventProjectionError::invalid_state())?;
            }
            return Ok(());
        }
        for descendant in self.descendants.values_mut() {
            descendant.projector.restore_retained_authorization(event)?;
        }
        Ok(())
    }

    /// PM-5: an inline LLM branch streams through its own projector, keyed by
    /// its member call, and every frame carries its member tier.
    fn project_inline_member(
        &mut self,
        event: &Event,
        tier: &AgentPathTier,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !self.descendants.contains_key(&tier.call_id) {
            // The branch is a node of this pipeline graph: its projector is a
            // pipeline projector on the same graph thread.
            let nested = self.context.nested(
                tier.name.clone(),
                self.context.model_name.clone(),
                self.context.graph_checkpoint_thread_id.clone(),
            )?;
            let mut projector = Self::with_runtime_catalogs(
                nested,
                self.sensitive_tools.clone(),
                self.delegated_authorization.clone(),
                self.application_tools.clone(),
            )?;
            let _start = projector.start(event.timestamp)?;
            self.descendants.insert(
                tier.call_id.clone(),
                DescendantAgentProjector {
                    tier: tier.clone(),
                    projector: Box::new(projector),
                },
            );
        }
        let member = self
            .descendants
            .get_mut(&tier.call_id)
            .filter(|member| member.tier == *tier)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let mut child = event.clone();
        child.provider_metadata.remove(FANOUT_INLINE_MEMBER_KEY);
        // The branch is the member's agent in its own projection; the stored
        // event keeps the run's author.
        child.author.clone_from(&member.tier.name);
        let batch = member.projector.project(&child)?;
        overlay_batch_hierarchy(batch, std::slice::from_ref(&member.tier))
    }

    fn project_descendant_event(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        let container_invocation_id = event
            .provider_metadata
            .get(DESCENDANT_CONTAINER_INVOCATION_KEY)
            .filter(|value| valid_tool_identity(value))
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let parent_call_id = event
            .provider_metadata
            .get(DESCENDANT_PARENT_CALL_KEY)
            .filter(|value| valid_tool_identity(value))
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        self.route_descendant(event, container_invocation_id, parent_call_id)?
            .ok_or_else(AgentEventProjectionError::invalid_state)
    }

    fn route_descendant(
        &mut self,
        event: &Event,
        container_invocation_id: &str,
        parent_call_id: &str,
    ) -> Result<Option<ProjectedAgentEventBatch>, AgentEventProjectionError> {
        if self.invocation_id.as_deref() == Some(container_invocation_id) {
            return self
                .project_immediate_descendant(event, parent_call_id)
                .map(Some);
        }
        for descendant in self.descendants.values_mut() {
            let Some(batch) = descendant.projector.route_descendant(
                event,
                container_invocation_id,
                parent_call_id,
            )?
            else {
                continue;
            };
            return overlay_batch_hierarchy(batch, std::slice::from_ref(&descendant.tier))
                .map(Some);
        }
        Ok(None)
    }

    /// The checkpoint thread of a pipeline child's first event: a durable
    /// nested thread proved by its receipt (FU-291), a static tool thread, or
    /// the derived descendant thread.
    fn descendant_thread(
        &self,
        event: &Event,
        active: &ActiveToolCall,
        application: &ApplicationToolPresentation,
        parent_call_id: &str,
    ) -> Result<Option<String>, AgentEventProjectionError> {
        // FU-291: a fan-out member's durable nested pipeline names its thread
        // with a receipt for exactly this call (the member's projector proved
        // the thread is its own and admitted).
        let durable = super::graph::tool_pipeline_threads::durable_thread_for_projected_call(
            event,
            &active.original_batch_event_id,
            active.sibling_ordinal.unwrap_or_default(),
            parent_call_id,
            &active.name,
            &active.arguments,
        )
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
        Ok(if let Some(thread) = durable {
            if application.agent_type != "pipeline" {
                return Err(AgentEventProjectionError::invalid_state());
            }
            Some(thread)
        } else {
            // FU-342: the writer's conversation thread, not the chat thread.
            match super::application_pipeline::static_thread_for_projected_call(
                event,
                &self.context.tool_thread_id,
                &active.original_batch_event_id,
                active.sibling_ordinal.unwrap_or_default(),
                parent_call_id,
                &active.name,
                &active.arguments,
            )
            .map_err(|_| AgentEventProjectionError::invalid_state())?
            {
                Some(thread)
                    if application.agent_type == "pipeline"
                        && self.context.graph_checkpoint_thread_id.is_none() =>
                {
                    Some(thread)
                }
                Some(_) => return Err(AgentEventProjectionError::invalid_state()),
                None => descendant_checkpoint_thread(
                    event,
                    application,
                    self.context.graph_checkpoint_thread_id.as_deref(),
                    &self.context.tool_thread_id,
                    parent_call_id,
                )?,
            }
        })
    }

    fn project_immediate_descendant(
        &mut self,
        event: &Event,
        parent_call_id: &str,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        let active = self
            .active_tools
            .get(parent_call_id)
            .cloned()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let resolved_application = active.application.clone().or_else(|| {
            (active.name == super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME)
                .then(|| self.application_tools.get_dynamic_call(parent_call_id))
                .flatten()
        });
        let (application, checkpoint_thread_id) = match resolved_application {
            Some(application) => {
                let thread =
                    self.descendant_thread(event, &active, &application, parent_call_id)?;
                (application, thread)
            }
            None if active.name == elitea_agent_runtime::subagents::WAIT_AGENT => (
                self.descendant_subagent_presentation(event, parent_call_id)?,
                None,
            ),
            None => return Err(AgentEventProjectionError::invalid_state()),
        };
        if !self.descendants.contains_key(parent_call_id) {
            // A launched capability runs under the tool name `launch_capability`,
            // but its child agent stamps events with its own name.
            let root_name = application
                .agent_name
                .clone()
                .unwrap_or_else(|| active.name.clone());
            let nested_context = self.context.nested(
                root_name,
                application.model_name.clone(),
                checkpoint_thread_id.clone(),
            )?;
            let mut projector = Self::with_runtime_catalogs(
                nested_context,
                application.guards.sensitive_tools.clone(),
                application.guards.delegated_authorization.clone(),
                application.child_tools.clone(),
            )?;
            projector.run_steps =
                self.descendant_run_steps(&application.display_name, parent_call_id);
            let _start = projector.start(event.timestamp)?;
            self.descendants.insert(
                parent_call_id.to_owned(),
                DescendantAgentProjector {
                    tier: match &active.member_tier {
                        Some((call_id, ordinal)) => AgentPathTier {
                            name: application.display_name,
                            call_id: call_id.clone(),
                            sibling_ordinal: Some(*ordinal),
                        },
                        None => AgentPathTier {
                            name: application.display_name,
                            call_id: parent_call_id.to_owned(),
                            sibling_ordinal: active.sibling_ordinal,
                        },
                    },
                    projector: Box::new(projector),
                },
            );
        }
        let descendant = self
            .descendants
            .get_mut(parent_call_id)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        if descendant.projector.context.graph_checkpoint_thread_id != checkpoint_thread_id {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let mut child_event = event.clone();
        // #973: this also drops the pipeline child's own pending checkpoint,
        // which rides the PERSISTED event so a later turn can re-enter the
        // child graph and is private runtime state — it must not reach the
        // browser card or the stored trace step.
        strip_descendant_private_metadata(&mut child_event);
        if checkpoint_thread_id.is_some()
            || active.name == elitea_agent_runtime::subagents::WAIT_AGENT
        {
            // #973: a pipeline child's events carry a BRANCH so the parent's
            // own next turn cannot re-read the child's monologue as its own
            // (ADK treats an empty branch as visible to every branch). That
            // branch is a parent-side routing fact; the child's graph
            // interrupt is projected as the root of its own descendant
            // projector, whose `validate_graph_interrupt_event` admits only an
            // empty or root branch. The same clear
            // `nested_pipeline_interrupt_child_event` performs for the
            // pipeline-parent case, for the same reason.
            child_event.branch.clear();
        }
        let mut batch = descendant.projector.project(&child_event)?;
        if matches!(
            descendant.projector.state,
            ProjectionState::StaticComplete | ProjectionState::PrinterComplete
        ) {
            let completion = CompletedAgentBrowserOutput {
                content: descendant
                    .projector
                    .pipeline_result
                    .clone()
                    .unwrap_or_else(|| STATIC_PAUSE_MESSAGE.to_owned()),
                thread_id: descendant.projector.context.thread_id.clone(),
                execution_finished: false,
                context_info: Value::Null,
            };
            // Only the root owns the sole result-bearing `full_message`: the
            // publisher refuses a second one after the first durable ACK, and
            // the root emits its own (with the static inventory or at EOS).
            for event in descendant
                .projector
                .finish_after_eos(completion, child_event.timestamp)?
                .into_iter()
                .filter(|event| event.r#type != "full_message")
            {
                batch.push(event)?;
            }
        }
        overlay_batch_hierarchy(batch, std::slice::from_ref(&descendant.tier))
    }

    fn project_graph_interrupt(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        let payload = GraphInterruptPayload::from_event(event)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        if event
            .provider_metadata
            .contains_key(STATIC_PAUSE_METADATA_KEY)
        {
            return self.project_pipeline_static(event);
        }
        if event
            .provider_metadata
            .contains_key(PRINTER_PAUSE_METADATA_KEY)
        {
            return self.project_pipeline_printer(event, &payload);
        }
        let (interrupt_data, nested) = pipeline_interrupt_data(&payload, &payload.thread_id)?;
        if interrupt_data.get("schema").and_then(Value::as_str)
            == Some(super::graph::FANOUT_PARKED_SCHEMA)
        {
            return self.project_fanout_parked(event, &interrupt_data, &nested);
        }
        let guardrail_type = interrupt_data
            .get("guardrail_type")
            .and_then(Value::as_str)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        match guardrail_type {
            "pipeline_node_recovery" => self.project_pipeline_node_recovery(event, &payload),
            "pipeline_static" => self.project_pipeline_static(event),
            PRINTER_CHILD_GUARDRAIL_TYPE => self.project_pipeline_printer(event, &payload),
            "pipeline_hitl" => self.project_pipeline_hitl(event, &payload),
            "sensitive_tool" => self.project_pipeline_tool_confirmation(event, &payload),
            "mcp_auth" => self.project_pipeline_mcp_authorization(event, &payload),
            ASK_USER_GUARDRAIL_TYPE => self.project_pipeline_clarifying_question(event, &payload),
            "application_sensitive_tool" => {
                self.project_pipeline_application_confirmation(event, &payload)
            }
            _ => Err(AgentEventProjectionError::unsupported()),
        }
    }

    /// The parked fan-out's terminal (contract §8, §9): one `agent_hitl_interrupt`
    /// carrying only `fanout_parked_v1` (the open cards were raised by their own
    /// frames), never a root pause member. The paused members' calls stay open.
    fn project_fanout_parked(
        &mut self,
        event: &Event,
        parked: &Value,
        nested: &[NestedPipelineCheckpoint],
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        // A Parallel parked inside a saved child pipeline (FU-249) also keeps
        // open the Agent-node calls that run that child: each is a call of a
        // node on the parked path, and the wake continues inside it.
        let enclosing = |id: &str| {
            pipeline_application_call_node(id)
                .is_some_and(|node| nested.iter().any(|tier| tier.node_name == node))
        };
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Complete(_)
        ) || self
            .active_tools
            .iter()
            .any(|(id, active)| !active.fanout_member && !enclosing(id))
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let valid = valid_fanout_parked_v1(parked);
        if !valid {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let metadata = json!({
            "thread_id": self.context.thread_id,
            "chat_project_id": self.context.chat_project_id,
            "fanout_parked_v1": parked,
        });
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(self.event(
            "agent_hitl_interrupt",
            &Value::String("Parallel branches paused.".to_owned()),
            None,
            &metadata,
            event.timestamp,
        )?)?;
        self.state = ProjectionState::Paused;
        Ok(batch)
    }

    /// Track D2b: project a root-level Ordinary/Orchestrator `fanout_parked_v1`
    /// receipt into ONE root `agent_hitl_interrupt` carrying only
    /// `{thread_id, chat_project_id, fanout_parked_v1}` (no `hitl_interrupts`
    /// and no `parent_agent_path`).
    fn project_root_fanout_parked(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if (!event.branch.is_empty() && event.branch != APPLICATION_BRANCH_ROOT)
            || event.llm_response.content.is_some()
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let raw = event
            .provider_metadata
            .get(super::application_tools::ROOT_FANOUT_PARK_METADATA_KEY)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let receipt: super::application_tools::RootFanoutParkReceipt =
            serde_json::from_str(raw).map_err(|_| AgentEventProjectionError::invalid_state())?;
        if receipt.schema != super::application_tools::ROOT_FANOUT_PARK_METADATA_KEY
            || receipt.parked_generation == 0
            || receipt.parked_execution_id.len() != 32
            || !receipt
                .parked_execution_id
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
            || receipt.routes.is_empty()
            || receipt.routes.len()
                > elitea_agent_runtime::graph::fanout_budget::MAX_OPEN_INTERRUPTS
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let mut parked_call_ids = BTreeSet::new();
        let mut route_interrupt_ids = BTreeSet::new();
        for route in &receipt.routes {
            if !route_interrupt_ids.insert(route.interrupt_id.as_str()) {
                return Err(AgentEventProjectionError::invalid_state());
            }
            parked_call_ids.insert(route.application_call_id.as_str());
        }
        if !matches!(
            self.state,
            ProjectionState::Active(_) | ProjectionState::Complete(_) | ProjectionState::Started
        ) || parked_call_ids.is_empty()
            || !parked_call_ids.iter().all(|id| {
                self.active_tools.get(*id).is_some_and(|active| {
                    self.application_tools.contains_runtime_tool(&active.name)
                })
            })
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        if !valid_fanout_parked_v1(&receipt.fanout_parked_v1) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let pending = receipt
            .fanout_parked_v1
            .get("pending")
            .and_then(Value::as_array)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let pending_interrupt_ids: BTreeSet<&str> = pending
            .iter()
            .filter_map(|entry| entry.get("interrupt_id").and_then(Value::as_str))
            .collect();
        if pending.len() != route_interrupt_ids.len()
            || pending_interrupt_ids != route_interrupt_ids
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let metadata = json!({
            "thread_id": self.context.thread_id,
            "chat_project_id": self.context.chat_project_id,
            "fanout_parked_v1": receipt.fanout_parked_v1,
        });
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(self.event(
            "agent_hitl_interrupt",
            &Value::String("Parallel branches paused.".to_owned()),
            None,
            &metadata,
            event.timestamp,
        )?)?;
        self.state = ProjectionState::Paused;
        Ok(batch)
    }

    fn project_pipeline_node_recovery(
        &mut self,
        event: &Event,
        payload: &GraphInterruptPayload,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Complete(_)
        ) || !self.active_tools.is_empty()
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let (data, _) = pipeline_interrupt_data(payload, &payload.thread_id)?;
        if data.as_object().is_none_or(|data| data.len() != 2) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let receipt: super::graph::node_recovery_receipt::NodeRecoveryRequiredReceipt =
            serde_json::from_value(
                data.get("receipt")
                    .cloned()
                    .ok_or_else(AgentEventProjectionError::invalid_state)?,
            )
            .map_err(|_| AgentEventProjectionError::invalid_state())?;
        if !receipt.validate()
            || receipt.graph_thread != payload.thread_id
            || self.context.graph_checkpoint_thread_id.as_deref() != Some(&receipt.graph_thread)
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(self.event(
            "agent_node_recovery_required",
            &Value::String("Node recovery requires an authorized operator action.".into()),
            None,
            &serde_json::json!({"node_recovery_required_v1":receipt}),
            event.timestamp,
        )?)?;
        self.state = ProjectionState::Paused;
        self.node_recovery_paused = true;
        Ok(batch)
    }

    fn project_pipeline_application_confirmation(
        &mut self,
        event: &Event,
        payload: &GraphInterruptPayload,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        let checkpoint_thread_id = self
            .context
            .graph_checkpoint_thread_id
            .as_deref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let binding = pipeline_application_event_binding_from_payload(
            event,
            payload,
            &self.context.root_agent_name,
            checkpoint_thread_id,
        )?;
        if !matches!(self.state, ProjectionState::Complete(_))
            || !self.has_paused_application(
                binding.application_call_id(),
                binding.application_tool_name(),
            )
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        self.state = ProjectionState::Paused;
        Ok(ProjectedAgentEventBatch::new())
    }

    fn projected_application_call(&self, invocation: &str, call: &str) -> Option<&ActiveToolCall> {
        if self.invocation_id.as_deref() == Some(invocation) {
            return self.active_tools.get(call);
        }
        self.descendants
            .values()
            .find_map(|child| child.projector.projected_application_call(invocation, call))
    }
    fn projected_application_checkpoint_thread(
        &self,
        invocation: &str,
        call: &str,
    ) -> Option<&str> {
        if self.invocation_id.as_deref() == Some(invocation) {
            return self
                .descendants
                .get(call)?
                .projector
                .context
                .graph_checkpoint_thread_id
                .as_deref();
        }
        self.descendants.values().find_map(|child| {
            child
                .projector
                .projected_application_checkpoint_thread(invocation, call)
        })
    }
    fn collect_static_tool_inventory(
        &mut self,
        pause: &super::application_pipeline::PipelineStaticToolPause,
    ) -> Result<(), AgentEventProjectionError> {
        let active = self
            .projected_application_call(&pause.container_invocation_id, &pause.parent_call_id)
            .filter(|active| {
                active
                    .application
                    .as_ref()
                    .is_some_and(|app| app.agent_type == "pipeline")
            })
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        if !pause
            .matches_projected_call(
                &active.original_batch_event_id,
                active
                    .sibling_ordinal
                    .ok_or_else(AgentEventProjectionError::invalid_state)?,
                &active.name,
                &active.arguments,
            )
            .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let entry = pause.inventory();
        for (id, stored) in &self.static_tool_pauses {
            if id == &pause.pause_id {
                if stored != &entry {
                    return Err(AgentEventProjectionError::invalid_state());
                }
                return Ok(());
            }
            if stored["original_batch_event_id"] == entry["original_batch_event_id"]
                && stored["original_ordinal"] == entry["original_ordinal"]
            {
                return Err(AgentEventProjectionError::invalid_state());
            }
        }
        if self.static_tool_pauses.len() >= 16 {
            return Err(resource_exhausted_projection());
        }
        self.static_tool_pauses
            .insert(pause.pause_id.clone(), entry);
        Ok(())
    }

    /// The paused turn's answer: the text of every Printer it stopped after
    /// (#3424), then the static pause notice when an authored pause is open too.
    fn static_tool_result(&self) -> String {
        let mut parts = self
            .static_tool_printer_outputs
            .iter()
            .map(|(_, output)| output.as_str())
            .collect::<Vec<_>>();
        if parts.len() < self.static_tool_pauses.len() {
            parts.push(STATIC_PAUSE_MESSAGE);
        }
        parts.join("\n\n")
    }

    fn has_paused_application(&self, call_id: &str, tool_name: &str) -> bool {
        (self
            .active_tools
            .get(call_id)
            .is_some_and(|active| active.name == tool_name && active.application.is_some())
            && self
                .descendants
                .get(call_id)
                .is_some_and(|child| child.projector.is_suspended()))
            || self
                .descendants
                .values()
                .any(|child| child.projector.has_paused_application(call_id, tool_name))
    }

    fn project_sensitive_confirmation(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        validate_confirmation_event(event, &self.context.root_agent_name)?;
        if !matches!(self.state, ProjectionState::Complete(_)) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let request = event
            .actions
            .tool_confirmation
            .as_ref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let call_id = request
            .function_call_id
            .as_deref()
            .filter(|value| valid_tool_identity(value))
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        if !valid_tool_identity(&request.tool_name) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        validate_tool_event_value(&request.args)?;
        let active = self
            .active_tools
            .get(call_id)
            .filter(|active| active.name == request.tool_name && active.arguments == request.args)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let policy = self
            .sensitive_tools
            .policy_for(&request.tool_name)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let (interrupt_id, call_digest) = sensitive_call_identity(
            &event.invocation_id,
            call_id,
            &request.tool_name,
            &request.args,
        )
        .map_err(|error| confirmation_identity_error(&error))?;
        // The ledger's argument digest covers the arguments BEFORE masking:
        // the masked `tool_args` the person sees are not evidence of the call.
        let argument_digest = unmasked_argument_digest(&active.arguments)?;
        let tool_args = mask_sensitive_arguments(&active.arguments, 0)?;
        let skill_confirmation = self
            .sensitive_tools
            .skill_script_confirmation_detail(&request.tool_name, &active.arguments);
        let active = active.clone();
        let message = policy.policy_message().to_owned();
        // The pending interrupt is ONE object, sent both as the singular
        // `hitl_interrupt` and as the only entry of `hitl_interrupts` — the
        // shape `ClientFrameHitlInterruptDetail` documents and the Python
        // worker sends (agent-zefir#21). It used to be the boolean `true`.
        let mut pending = json!({
            "type": "hitl",
            "interrupt_id": interrupt_id,
            "call_digest": call_digest,
            "guardrail_type": "sensitive_tool",
            "node_name": "sensitive_tool_guard",
            "message": policy.policy_message(),
            "available_actions": ["approve", "reject", "block_with_comment"],
            "routes": {},
            "tool_call_id": call_id,
            "tool_name": request.tool_name,
            "toolkit_name": policy.toolkit_name(),
            "toolkit_type": policy.toolkit_type(),
            "action_label": policy.action_name(),
            "tool_args": tool_args,
            "argument_digest": argument_digest,
            "policy_message": policy.policy_message(),
            // The rule that paused the call (ADR-0041 decision 5): platform,
            // policy (tier and category) or builtin.
            "approval_rule": policy.rule().to_json(),
        });
        if let (Some(details), Some(obj)) = (skill_confirmation, pending.as_object_mut()) {
            obj.insert("skill_script_confirmation".to_owned(), details);
        }
        // ADR-0044 amendment 2: where the call goes, also when the model
        // sent no target. The ledger row records the same text.
        if let (Some(target), Some(obj)) = (
            self.sensitive_tools.resolved_target(policy, &request.args),
            pending.as_object_mut(),
        ) {
            obj.insert("resolved_target".to_owned(), json!(target));
        }
        let metadata = json!({
            "thread_id": self.context.thread_id,
            "chat_project_id": self.context.chat_project_id,
            "message": message.clone(),
            "hitl_interrupt": pending,
            "hitl_interrupts": [pending],
            "node_name": "sensitive_tool_guard",
            "available_actions": ["approve", "reject", "block_with_comment"],
            "routes": {},
            "edit_state_key": Value::Null,
        });
        let mut batch = ProjectedAgentEventBatch::new();
        self.push_tool_paused(
            &mut batch,
            call_id,
            &active,
            PAUSE_AWAITING_APPROVAL,
            &interrupt_id,
            "sensitive_tool",
            event.timestamp,
        )?;
        batch.push(self.tool_interrupt_event(message, metadata, event.timestamp)?)?;
        self.state = ProjectionState::Paused;
        Ok(batch)
    }

    fn project_clarifying_question(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        validate_confirmation_event(event, &self.context.root_agent_name)?;
        if !matches!(self.state, ProjectionState::Complete(_)) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let request = event
            .actions
            .tool_confirmation
            .as_ref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let call_id = request
            .function_call_id
            .as_deref()
            .filter(|value| valid_tool_identity(value))
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        if request.tool_name != ASK_USER_TOOL_NAME {
            return Err(AgentEventProjectionError::invalid_state());
        }
        validate_tool_event_value(&request.args)?;
        let active = self
            .active_tools
            .get(call_id)
            .filter(|active| active.name == request.tool_name && active.arguments == request.args)
            .ok_or_else(AgentEventProjectionError::invalid_state)?
            .clone();
        let questions = event
            .provider_metadata
            .get(ASK_USER_METADATA_KEY)
            .and_then(|value| decode_ask_user_request(value))
            .filter(|value| value.matches_arguments(&request.args))
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let (interrupt_id, call_digest) = sensitive_call_identity(
            &event.invocation_id,
            call_id,
            &request.tool_name,
            &request.args,
        )
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
        let message = questions.message().to_owned();
        let question_values = questions.questions_value();
        let tool_args = questions.arguments_value();
        let argument_digest = unmasked_argument_digest(&request.args)?;
        let pending = json!({
            "type": "hitl",
            "interrupt_id": interrupt_id,
            "call_digest": call_digest,
            "guardrail_type": ASK_USER_GUARDRAIL_TYPE,
            "node_name": ASK_USER_TOOL_NAME,
            "message": message,
            "questions": question_values,
            "available_actions": [ASK_USER_ANSWER_ACTION],
            "routes": {},
            "tool_call_id": call_id,
            "tool_name": ASK_USER_TOOL_NAME,
            "toolkit_name": ASK_USER_TOOL_NAME,
            "toolkit_type": "internal",
            "tool_args": tool_args,
            "argument_digest": argument_digest,
        });
        let metadata = json!({
            "thread_id": self.context.thread_id,
            "chat_project_id": self.context.chat_project_id,
            "message": message,
            "hitl_interrupt": pending,
            "hitl_interrupts": [pending],
            "node_name": ASK_USER_TOOL_NAME,
            "available_actions": [ASK_USER_ANSWER_ACTION],
            "routes": {},
            "edit_state_key": Value::Null,
        });
        let mut batch = ProjectedAgentEventBatch::new();
        self.push_tool_paused(
            &mut batch,
            call_id,
            &active,
            PAUSE_AWAITING_INPUT,
            &interrupt_id,
            ASK_USER_GUARDRAIL_TYPE,
            event.timestamp,
        )?;
        batch.push(self.tool_interrupt_event(message, metadata, event.timestamp)?)?;
        self.state = ProjectionState::Paused;
        Ok(batch)
    }

    /// The pause of a run that waits for an external condition (ADR-0045
    /// Amendment 1, A1.1): ONE card whose only action is `continue`, which
    /// Main decides when the condition is met or the wait times out. The
    /// event is the confirmation `ExternalWaitPauseAgent` wrote after the
    /// turn's other calls finished.
    fn project_external_condition(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        use super::external_wait::{
            EXTERNAL_CONDITION_ACTION, EXTERNAL_CONDITION_EVENT_TEXT,
            EXTERNAL_CONDITION_GUARDRAIL_TYPE, EXTERNAL_CONDITION_MESSAGE,
            EXTERNAL_CONDITION_NODE_NAME, EXTERNAL_WAIT_METADATA_KEY, ExternalWaitPause,
        };
        validate_confirmation_event(event, &self.context.root_agent_name)?;
        if !matches!(self.state, ProjectionState::Complete(_)) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let request = event
            .actions
            .tool_confirmation
            .as_ref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let call_id = request
            .function_call_id
            .as_deref()
            .filter(|value| valid_tool_identity(value))
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        if request.tool_name != elitea_agent_runtime::toolkits::WAIT_FOR_CI {
            return Err(AgentEventProjectionError::invalid_state());
        }
        validate_tool_event_value(&request.args)?;
        let active = self
            .active_tools
            .get(call_id)
            .filter(|active| active.name == request.tool_name && active.arguments == request.args)
            .ok_or_else(AgentEventProjectionError::invalid_state)?
            .clone();
        let wait = event
            .provider_metadata
            .get(EXTERNAL_WAIT_METADATA_KEY)
            .and_then(|raw| ExternalWaitPause::decode(raw))
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let (interrupt_id, _) = sensitive_call_identity(
            &event.invocation_id,
            call_id,
            &request.tool_name,
            &request.args,
        )
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
        let pending = json!({
            "interrupt_id": interrupt_id,
            "tool_call_id": call_id,
            "guardrail_type": EXTERNAL_CONDITION_GUARDRAIL_TYPE,
            "node_name": EXTERNAL_CONDITION_NODE_NAME,
            "tool_name": request.tool_name,
            "toolkit_name": wait.toolkit_name,
            "toolkit_id": wait.toolkit_id,
            "available_actions": [EXTERNAL_CONDITION_ACTION],
            "wait_id": wait.wait_id,
            "resume_strategy": "root",
            "message": EXTERNAL_CONDITION_MESSAGE,
        });
        let metadata = json!({
            "thread_id": self.context.thread_id,
            "chat_project_id": self.context.chat_project_id,
            "message": EXTERNAL_CONDITION_MESSAGE,
            "hitl_interrupt": pending,
            "hitl_interrupts": [pending],
            "node_name": EXTERNAL_CONDITION_NODE_NAME,
            "available_actions": [EXTERNAL_CONDITION_ACTION],
            "routes": {},
            "edit_state_key": Value::Null,
        });
        let mut batch = ProjectedAgentEventBatch::new();
        self.push_tool_paused(
            &mut batch,
            call_id,
            &active,
            PAUSE_AWAITING_CONDITION,
            &interrupt_id,
            EXTERNAL_CONDITION_GUARDRAIL_TYPE,
            event.timestamp,
        )?;
        batch.push(self.event(
            "agent_hitl_interrupt",
            &Value::String(EXTERNAL_CONDITION_EVENT_TEXT.to_owned()),
            None,
            &metadata,
            event.timestamp,
        )?)?;
        self.state = ProjectionState::Paused;
        Ok(batch)
    }

    fn project_delegated_authorization_confirmation(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        validate_confirmation_event(event, &self.context.root_agent_name)?;
        if !matches!(self.state, ProjectionState::Complete(_)) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let request = event
            .actions
            .tool_confirmation
            .as_ref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let call_id = request
            .function_call_id
            .as_deref()
            .filter(|value| valid_tool_identity(value))
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        validate_tool_event_value(&request.args)?;
        let _active = self
            .active_tools
            .get(call_id)
            .filter(|active| active.name == request.tool_name && active.arguments == request.args)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let requirement = event
            .provider_metadata
            .get(DELEGATED_AUTHORIZATION_METADATA_KEY)
            .and_then(|value| decode_delegated_authorization_requirement(value))
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        if self
            .delegated_authorization
            .requirement_for(&request.tool_name)
            .is_none_or(|expected| !expected.same_authority(&requirement))
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let (interrupt_id, call_digest) = sensitive_call_identity(
            &event.invocation_id,
            call_id,
            &request.tool_name,
            &request.args,
        )
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
        let message = requirement.user_message();
        let metadata = json!({
            "thread_id": self.context.thread_id,
            "root_thread_id": self.context.thread_id,
            "chat_project_id": self.context.chat_project_id,
            "guardrail_type": "mcp_auth",
            "interrupt_id": interrupt_id,
            "call_digest": call_digest,
            "node_name": "delegated_authorization_guard",
            "message": message,
            "available_actions": ["authorize", "skip"],
            "tool_call_id": call_id,
            "tool_name": request.tool_name,
            "toolkit_name": requirement.toolkit_name(),
            "toolkit_type": requirement.toolkit_type(),
            "tool_args": {},
            "server_url": requirement.server_url(),
            "resource_metadata_url": requirement.resource_metadata_url(),
            "www_authenticate": requirement.www_authenticate(),
            "resource_metadata": requirement.resource_metadata(),
            "authorization_servers": requirement.authorization_servers(),
            "resume_strategy": "root",
        });
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(self.event(
            "mcp_authorization_required",
            &Value::String(message),
            None,
            &metadata,
            event.timestamp,
        )?)?;
        self.state = ProjectionState::Paused;
        Ok(batch)
    }

    fn project_pipeline_static(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Complete(_)
        ) || !self.active_tools.is_empty()
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let thread_id = self
            .context
            .graph_checkpoint_thread_id
            .as_deref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        self.static_pause_proof = Some(
            pipeline_static_event_binding(event, &self.context.root_agent_name, thread_id)?
                .public_proof(event)?,
        );
        self.pipeline_result = Some(STATIC_PAUSE_MESSAGE.to_owned());
        self.state = ProjectionState::StaticComplete;
        Ok(ProjectedAgentEventBatch::new())
    }

    fn project_pipeline_printer(
        &mut self,
        event: &Event,
        payload: &GraphInterruptPayload,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Complete(_)
        ) || !self.active_tools.is_empty()
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let checkpoint_thread_id = self
            .context
            .graph_checkpoint_thread_id
            .as_deref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let binding = pipeline_printer_event_binding_from_payload(
            event,
            payload,
            &self.context.root_agent_name,
            checkpoint_thread_id,
        )?;
        self.pipeline_result = Some(binding.output);
        self.state = ProjectionState::PrinterComplete;
        Ok(ProjectedAgentEventBatch::new())
    }

    fn project_pipeline_hitl(
        &mut self,
        event: &Event,
        payload: &GraphInterruptPayload,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Complete(_)
        ) || !self.active_tools.is_empty()
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let checkpoint_thread_id = self
            .context
            .graph_checkpoint_thread_id
            .as_deref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let binding = pipeline_hitl_event_binding_from_payload(
            event,
            payload,
            &self.context.root_agent_name,
            checkpoint_thread_id,
        )?;
        let data = binding.data;
        let message = data.message.clone();
        let pending = json!({
            "type": "hitl",
            "interaction_type": data.interaction_type,
            "history_contract_version": data.history_contract_version,
            "interrupt_id": binding.interrupt_id,
            "call_digest": binding.call_digest,
            "guardrail_type": "pipeline_hitl",
            "node_name": data.node_name,
            "message": data.message,
            "available_actions": data.available_actions,
            "routes": data.routes,
            "edit_state_key": data.edit_state_key,
            "definition_digest": data.definition_digest,
        });
        let metadata = json!({
            "thread_id": self.context.thread_id,
            "chat_project_id": self.context.chat_project_id,
            "message": data.message,
            "interaction_type": data.interaction_type,
            "history_contract_version": data.history_contract_version,
            "hitl_interrupt": pending,
            "hitl_interrupts": [pending],
            "node_name": data.node_name,
            "available_actions": data.available_actions,
            "routes": data.routes,
            "edit_state_key": data.edit_state_key,
        });
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(self.event(
            "agent_hitl_interrupt",
            &Value::String(message),
            None,
            &metadata,
            event.timestamp,
        )?)?;
        self.state = ProjectionState::Paused;
        Ok(batch)
    }

    fn project_pipeline_tool_confirmation(
        &mut self,
        event: &Event,
        payload: &GraphInterruptPayload,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        let checkpoint_thread_id = self
            .context
            .graph_checkpoint_thread_id
            .as_deref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let binding = pipeline_tool_event_binding_from_payload(
            event,
            payload,
            &self.context.root_agent_name,
            checkpoint_thread_id,
        )?;
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Complete(_)
        ) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        // An LLM node's call already sent `agent_tool_start`, so it ends with
        // `agent_tool_paused` like a direct agent's; a toolkit node's guard
        // pauses before any call started and has nothing to end.
        let paused_call = if let Some(replay) = binding.llm_replay() {
            let active = self
                .active_tools
                .get(binding.tool_call_id())
                .filter(|active| active.name == binding.tool_name())
                .ok_or_else(AgentEventProjectionError::invalid_state)?;
            if !replay
                .matches_pending_call(
                    binding.tool_call_id(),
                    binding.tool_name(),
                    &active.arguments,
                )
                .map_err(|_| AgentEventProjectionError::invalid_state())?
            {
                return Err(AgentEventProjectionError::invalid_state());
            }
            Some((binding.tool_call_id().to_owned(), active.clone()))
        } else if !self.active_tools.is_empty() {
            return Err(AgentEventProjectionError::invalid_state());
        } else {
            None
        };
        let interrupt_id = binding.interrupt_id.clone();
        let data = binding.data;
        let mut pending = json!({
            "type": "hitl",
            "interrupt_id": binding.interrupt_id,
            "call_digest": binding.call_digest,
            "guardrail_type": "sensitive_tool",
            "node_name": data.node_name,
            "message": data.message,
            "available_actions": data.available_actions,
            "routes": {},
            "tool_call_id": data.tool_call_id,
            "tool_name": data.tool_name,
            "toolkit_name": data.toolkit_name,
            "toolkit_type": data.toolkit_type,
            "action_label": data.action_label,
            "tool_args": data.tool_args,
            "policy_message": data.policy_message,
            "definition_digest": data.definition_digest,
            "argument_digest": data.argument_digest,
            "approval_rule": pipeline_approval_rule(data.approval_rule.as_ref()),
        });
        if let (Some(target), Value::Object(object)) = (&data.resolved_target, &mut pending) {
            object.insert("resolved_target".to_owned(), json!(target));
        }
        let metadata = json!({
            "thread_id": self.context.thread_id,
            "chat_project_id": self.context.chat_project_id,
            "message": data.message,
            "hitl_interrupt": pending,
            "hitl_interrupts": [pending],
            "node_name": data.node_name,
            "available_actions": data.available_actions,
            "routes": {},
            "edit_state_key": Value::Null,
        });
        let mut batch = ProjectedAgentEventBatch::new();
        if let Some((call_id, active)) = paused_call {
            self.push_tool_paused(
                &mut batch,
                &call_id,
                &active,
                PAUSE_AWAITING_APPROVAL,
                &interrupt_id,
                "sensitive_tool",
                event.timestamp,
            )?;
        }
        batch.push(self.tool_interrupt_event(data.message, metadata, event.timestamp)?)?;
        self.state = ProjectionState::Paused;
        Ok(batch)
    }

    fn project_pipeline_mcp_authorization(
        &mut self,
        event: &Event,
        payload: &GraphInterruptPayload,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Complete(_)
        ) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let checkpoint_thread_id = self
            .context
            .graph_checkpoint_thread_id
            .as_deref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let binding = pipeline_mcp_auth_event_binding_from_payload(
            event,
            payload,
            &self.context.root_agent_name,
            checkpoint_thread_id,
        )?;
        if let Some(replay) = binding.llm_replay() {
            let active = self
                .active_tools
                .get(binding.tool_call_id())
                .filter(|active| active.name == binding.tool_name())
                .ok_or_else(AgentEventProjectionError::invalid_state)?;
            if !replay
                .matches_pending_call(
                    binding.tool_call_id(),
                    binding.tool_name(),
                    &active.arguments,
                )
                .map_err(|_| AgentEventProjectionError::invalid_state())?
            {
                return Err(AgentEventProjectionError::invalid_state());
            }
        } else if !self.active_tools.is_empty() {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let data = binding.data;
        let metadata = json!({
            "thread_id": self.context.thread_id,
            "root_thread_id": self.context.thread_id,
            "chat_project_id": self.context.chat_project_id,
            "guardrail_type": "mcp_auth",
            "interrupt_id": binding.interrupt_id,
            "call_digest": binding.call_digest,
            "node_name": data.node_name,
            "message": data.message,
            "available_actions": data.available_actions,
            "tool_call_id": data.tool_call_id,
            "tool_name": data.tool_name,
            "toolkit_name": data.toolkit_name,
            "toolkit_type": data.toolkit_type,
            "tool_args": {},
            "server_url": data.server_url,
            "resource_metadata_url": data.resource_metadata_url,
            "www_authenticate": data.www_authenticate,
            "resource_metadata": data.resource_metadata,
            "authorization_servers": data.authorization_servers(),
            "resume_strategy": "root",
        });
        let mut batch = ProjectedAgentEventBatch::new();
        batch.push(self.event(
            "mcp_authorization_required",
            &Value::String(data.message),
            None,
            &metadata,
            event.timestamp,
        )?)?;
        self.state = ProjectionState::Paused;
        Ok(batch)
    }

    fn project_pipeline_clarifying_question(
        &mut self,
        event: &Event,
        payload: &GraphInterruptPayload,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if !matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Complete(_)
        ) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let checkpoint_thread_id = self
            .context
            .graph_checkpoint_thread_id
            .as_deref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let binding = pipeline_clarifying_event_binding_from_payload(
            event,
            payload,
            &self.context.root_agent_name,
            checkpoint_thread_id,
        )?;
        let active = self
            .active_tools
            .get(binding.tool_call_id())
            .filter(|active| active.name == binding.tool_name())
            .ok_or_else(AgentEventProjectionError::invalid_state)?
            .clone();
        if !binding
            .llm_replay()
            .matches_pending_call(
                binding.tool_call_id(),
                binding.tool_name(),
                &active.arguments,
            )
            .map_err(|_| AgentEventProjectionError::invalid_state())?
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let call_id = binding.tool_call_id().to_owned();
        let interrupt_id = binding.interrupt_id.clone();
        let data = binding.data;
        let message = data.message.clone();
        let pending = json!({
            "type": "hitl",
            "interrupt_id": binding.interrupt_id,
            "call_digest": binding.call_digest,
            "guardrail_type": ASK_USER_GUARDRAIL_TYPE,
            "node_name": data.node_name,
            "message": data.message,
            "questions": data.questions,
            "available_actions": [ASK_USER_ANSWER_ACTION],
            "routes": {},
            "tool_call_id": data.tool_call_id,
            "tool_name": ASK_USER_TOOL_NAME,
            "toolkit_name": ASK_USER_TOOL_NAME,
            "toolkit_type": "internal",
            "tool_args": data.tool_args,
            "definition_digest": data.definition_digest,
            "argument_digest": data.argument_digest,
        });
        let metadata = json!({
            "thread_id": self.context.thread_id,
            "chat_project_id": self.context.chat_project_id,
            "message": message,
            "hitl_interrupt": pending,
            "hitl_interrupts": [pending],
            "node_name": data.node_name,
            "available_actions": [ASK_USER_ANSWER_ACTION],
            "routes": {},
            "edit_state_key": Value::Null,
        });
        let mut batch = ProjectedAgentEventBatch::new();
        self.push_tool_paused(
            &mut batch,
            &call_id,
            &active,
            PAUSE_AWAITING_INPUT,
            &interrupt_id,
            ASK_USER_GUARDRAIL_TYPE,
            event.timestamp,
        )?;
        batch.push(self.tool_interrupt_event(message, metadata, event.timestamp)?)?;
        self.state = ProjectionState::Paused;
        Ok(batch)
    }

    fn project_pipeline_completion(
        &mut self,
        event: &Event,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if self.context.graph_checkpoint_thread_id.is_none()
            || !matches!(
                self.state,
                ProjectionState::Started | ProjectionState::Complete(_)
            )
            || !self.active_tools.is_empty()
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        validate_adk_event(event, &self.context.root_agent_name)?;
        let content = event
            .content()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let [Part::Text { text }] = content.parts.as_slice() else {
            return Err(AgentEventProjectionError::invalid_state());
        };
        let terminal = text == PIPELINE_COMPLETED_CONTENT;
        let reused_result = match event
            .provider_metadata
            .get(super::graph::PIPELINE_REUSED_RESULT_METADATA_KEY)
        {
            None => false,
            Some(value) if value == "v1" => true,
            Some(_) => return Err(AgentEventProjectionError::invalid_state()),
        };
        if content.role != "assistant"
            || text.is_empty()
            || text.len() > MAX_COMPLETED_CONTENT_BYTES
            || text.contains('\0')
            || event.provider_metadata.len() != 1 + usize::from(reused_result)
            || event
                .provider_metadata
                .get(PIPELINE_COMPLETED_METADATA_KEY)
                .map(String::as_str)
                != Some(PIPELINE_COMPLETED_METADATA_VALUE)
            || !event.actions.state_delta.is_empty()
            || event.llm_response.partial
            || event.llm_response.interrupted
            || event.llm_response.finish_reason.is_some()
            || event.llm_response.usage_metadata.is_some()
            || event.llm_response.provider_metadata.is_some()
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let batch = if terminal {
            ProjectedAgentEventBatch::new()
        } else {
            self.pipeline_result = Some(text.clone());
            if self.saw_pipeline_node_events || reused_result {
                ProjectedAgentEventBatch::new()
            } else {
                self.project_model_event(
                    event,
                    OrdinaryModelEvent {
                        content: text.clone(),
                        thinking: String::new(),
                        aggregate: true,
                        closes_turn: true,
                        output_limited: false,
                        timestamp: event
                            .timestamp
                            .to_rfc3339_opts(SecondsFormat::AutoSi, false),
                    },
                )?
            }
        };
        self.state = ProjectionState::Complete(CompletedModelTurn {
            output_limited: false,
        });
        Ok(batch)
    }

    /// The authorization notice for THIS turn (#982).
    ///
    /// Built here rather than from the lifecycle's own copy of the identity so
    /// the projector's context stays private: the notice must be stamped with
    /// exactly the identity every other event in this turn carries, or it will
    /// not join the conversation it belongs to.
    pub(crate) fn delegated_authorization_notice(
        &self,
        requirement: &DelegatedAuthorizationRequirement,
        occurred_at: DateTime<Utc>,
    ) -> Result<NodeEventV1, AgentEventProjectionError> {
        delegated_authorization_assembly_notice(
            &AssemblyNoticeIdentity {
                stream_id: &self.context.stream_id,
                message_id: &self.context.message_id,
                sio_event: &self.context.sio_event,
                execution_generation: &self.context.execution_generation,
                thread_id: &self.context.thread_id,
            },
            requirement,
            occurred_at,
        )
    }

    #[must_use]
    pub(crate) fn is_node_recovery_paused(&self) -> bool {
        self.node_recovery_paused
    }

    /// Whether the turn stops on a pause card. This Agent's own static
    /// tool inventory is not one: it ends the turn as a completed result
    /// (`has_static_tool_pause`). A descendant's still pauses it.
    pub(crate) fn is_paused(&self) -> bool {
        matches!(self.state, ProjectionState::Paused)
            || self
                .descendants
                .values()
                .any(|descendant| descendant.projector.is_suspended())
    }

    fn is_suspended(&self) -> bool {
        self.is_paused() || self.has_static_tool_pause()
    }

    /// Whether a tool-invoked saved pipeline of this Agent stopped at a static
    /// pause. Main refuses a result that mixes it with a pause card.
    pub(crate) fn has_static_tool_pause(&self) -> bool {
        !self.static_tool_pauses.is_empty()
    }

    fn project_model_event(
        &mut self,
        event: &Event,
        model_event: OrdinaryModelEvent,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        let timestamp = model_event.timestamp;
        let output_limited = model_event.output_limited;
        let starts_turn = matches!(
            self.state,
            ProjectionState::Started | ProjectionState::Complete(_)
        );
        // A turn starts with no call open, except a fan-out member's start
        // beside its siblings' open member calls.
        let member_start = event.provider_metadata.contains_key(FANOUT_MEMBER_CALL_KEY)
            && self
                .active_tools
                .values()
                .all(|active| active.fanout_member);
        if starts_turn && !self.active_tools.is_empty() && !member_start {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let timestamp_start = match &self.state {
            ProjectionState::Started | ProjectionState::Complete(_) => {
                run_steps::turn_sent_at(event)
            }
            ProjectionState::Active(turn) => {
                if turn.event_id != event.id {
                    return Err(AgentEventProjectionError::unsupported());
                }
                turn.timestamp_start.clone()
            }
            ProjectionState::Created
            | ProjectionState::PrinterComplete
            | ProjectionState::StaticComplete
            | ProjectionState::Paused
            | ProjectionState::Finished => {
                return Err(AgentEventProjectionError::invalid_state());
            }
        };
        // A non-partial event restates the turn only when nothing streamed
        // before it (ADK's non-streaming final event). After partial deltas,
        // every provider's terminal event (OpenAI-compatible, Gemini,
        // Anthropic, the output-continuation scope) carries only its own
        // delta, so it appends like any other: stripping the text so far as a
        // "restated prefix" lost leading characters (#6675). The one exception
        // is ADK's Runner refilling an EMPTY terminal with the streamed parts,
        // which `without_runner_restatement` removes (#1082).
        let aggregate = model_event.aggregate && !matches!(self.state, ProjectionState::Active(_));
        let (model_content, model_thinking, streamed_parts) = self.without_runner_restatement(
            event,
            model_event.content,
            model_event.thinking,
            model_event.aggregate,
        );
        let model_content = if let Some(overlap) = self.continuation_overlap.as_mut() {
            overlap.project(model_content, aggregate, model_event.closes_turn)?
        } else {
            model_content
        };
        let (mut next_content, mut next_thinking) = self.take_turn_text();
        // The text so far is a prefix of the text after the merge, in every
        // branch of it: cutting back to these lengths undoes the merge.
        let (content_before, thinking_before) = (next_content.len(), next_thinking.len());
        let (content_delta, thinking_delta) = match merge_turn_text(
            &mut next_content,
            &mut next_thinking,
            (model_content, model_thinking),
            aggregate,
        ) {
            Ok(deltas) => deltas,
            Err(error) => {
                self.restore_turn_text(next_content, next_thinking);
                return Err(error);
            }
        };

        let tail = ModelTurnTail {
            event,
            timestamp,
            timestamp_start,
            output_limited,
            closes_turn: model_event.closes_turn,
            starts_turn,
            streamed_parts,
            content_delta,
            thinking_delta,
        };
        self.finish_model_event(tail, &mut next_content, &mut next_thinking)
            .inspect_err(|_| {
                // The event was not projected: the turn keeps the text it had
                // before it, which `preserve_incomplete_output` may still emit.
                next_content.truncate(content_before);
                next_thinking.truncate(thinking_before);
                self.restore_turn_text(
                    std::mem::take(&mut next_content),
                    std::mem::take(&mut next_thinking),
                );
            })
    }

    /// The events of one model event once its text is merged: the turn start,
    /// the text chunks and, when the turn closes, its step. The text is left
    /// in `content` and `thinking` on an error and moved into the state when
    /// the turn stays open.
    fn finish_model_event(
        &mut self,
        tail: ModelTurnTail<'_>,
        content: &mut String,
        thinking: &mut String,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        let ModelTurnTail {
            event,
            timestamp,
            timestamp_start,
            output_limited,
            closes_turn,
            starts_turn,
            streamed_parts,
            content_delta,
            thinking_delta,
        } = tail;
        let mut batch = ProjectedAgentEventBatch::new();
        if starts_turn {
            batch.push(self.model_start_event(event, &timestamp_start)?)?;
        }

        self.push_model_chunks(&mut batch, event, content_delta, thinking_delta)?;

        if closes_turn {
            let (response_tool_name, response_tool_metadata) = model_step_presentation(event)?;
            let step = json!({
                "tool_run_id": event.id,
                "type": "ChatGeneration",
                "text": content,
                "thinking": thinking,
                "timestamp_start": timestamp_start,
                "timestamp_finish": timestamp,
                "message": {"response_metadata": {
                    "model_name": self.context.model_name,
                    "tool_name": response_tool_name,
                    "metadata": response_tool_metadata,
                }},
            });
            self.project_model_steps(&mut batch, event, &step)?;
            self.record_model_step(&run_steps::ClosedModelTurn {
                event,
                timestamp_start: &timestamp_start,
                timestamp_finish: &timestamp,
                content,
                output_limited,
            });
            self.state = ProjectionState::Complete(CompletedModelTurn { output_limited });
            // A reasoning-only continuation cut reasoning-only AGAIN gets no
            // second Continue offer: `finish_after_eos` ends it as
            // OUTPUT_CONTINUATION_EXHAUSTED, which tells the user to raise
            // the output limit (live 4.45.1, the Continue that never ends).
            let exhausted =
                output_limited && content.is_empty() && self.is_reasoning_only_continuation();
            if !exhausted
                && let Some(confirmation) = self.output_limit_confirmation(event, output_limited)?
            {
                batch.push(confirmation)?;
            }
        } else {
            self.state = ProjectionState::Active(ActiveModelTurn {
                event_id: event.id.clone(),
                timestamp_start,
                content: std::mem::take(content),
                thinking: std::mem::take(thinking),
                streamed_parts,
            });
        }
        Ok(batch)
    }

    /// Move the active turn's text out of the state so a delta is appended to
    /// it in place; a turn that starts here has none. The state keeps the turn
    /// (empty text) until [`Self::restore_turn_text`] or the caller's own
    /// state assignment puts the text back.
    fn take_turn_text(&mut self) -> (String, String) {
        match &mut self.state {
            ProjectionState::Active(turn) => (
                std::mem::take(&mut turn.content),
                std::mem::take(&mut turn.thinking),
            ),
            _ => (String::new(), String::new()),
        }
    }

    /// Put text taken by [`Self::take_turn_text`] back after a failed merge.
    fn restore_turn_text(&mut self, content: String, thinking: String) {
        if let ProjectionState::Active(turn) = &mut self.state {
            turn.content = content;
            turn.thinking = thinking;
        }
    }

    /// Drop a terminal event that only restates the streamed turn (#1082).
    ///
    /// ADK's Runner (`preserve_streamed_content`) fills a terminal event that
    /// arrives with NO content — every OpenAI-compatible stream ends with an
    /// empty finish chunk — with all of the turn's streamed parts. That event
    /// is not a delta: appending it streamed, and stored as the provisional
    /// answer, the whole reply a second time. It is recognised structurally:
    /// exactly the parts the partials carried, with exactly their text. The
    /// RAW text is compared: under output continuation the projected turn is
    /// overlap-trimmed and the restatement is not. A terminal that carries a
    /// delta of its own (#6675) differs in parts or text and still appends.
    ///
    /// Returns the content and thinking to project and the turn's running
    /// count of streamed parts.
    fn without_runner_restatement(
        &self,
        event: &Event,
        content: String,
        thinking: String,
        aggregate: bool,
    ) -> (String, String, usize) {
        let event_parts = event.content().map_or(0, |content| {
            content
                .parts
                .iter()
                .filter(|part| matches!(part, Part::Text { .. } | Part::Thinking { .. }))
                .count()
        });
        let ProjectionState::Active(turn) = &self.state else {
            return (content, thinking, if aggregate { 0 } else { event_parts });
        };
        if !aggregate {
            return (
                content,
                thinking,
                turn.streamed_parts.saturating_add(event_parts),
            );
        }
        let streamed_text = self
            .continuation_overlap
            .as_ref()
            .map_or(turn.content.as_str(), |overlap| {
                overlap.raw_content.as_str()
            });
        let is_runner_restatement = turn.streamed_parts == event_parts
            || restates_streamed_turn(event)
            || (event.content().is_some_and(|c| {
                c.parts
                    .iter()
                    .any(|p| matches!(p, Part::FunctionCall { .. }))
            }) && turn.streamed_parts > 0
                && !content.is_empty());
        if is_runner_restatement && streamed_text == content && turn.thinking == thinking {
            return (String::new(), String::new(), turn.streamed_parts);
        }
        (content, thinking, turn.streamed_parts)
    }

    fn project_model_steps(
        &self,
        batch: &mut ProjectedAgentEventBatch,
        event: &Event,
        step: &Value,
    ) -> Result<(), AgentEventProjectionError> {
        let text = step["text"].as_str().unwrap_or_default();
        let thinking = step["thinking"].as_str().unwrap_or_default();
        if text.len() + thinking.len() <= INLINE_TEXT_CHUNK_BYTES {
            return self.project_model_step(batch, event, step);
        }
        let mut base = step.clone();
        let object = base
            .as_object_mut()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        object.remove("text");
        object.remove("thinking");
        object.remove("timestamp_finish");
        for (field, value) in [("text", text), ("thinking", thinking)] {
            let hash = text_digest(value);
            for (offset, fragment) in text_fragments(value) {
                let mut part = base.clone();
                part[field] = json!(fragment);
                let final_field = offset + fragment.len() == value.len();
                part[format!("{field}_chunk_v1")] = json!({"offset_bytes": offset, "total_bytes": value.len(), "sha256": hash, "final": final_field});
                if final_field && (field == "thinking" || thinking.is_empty()) {
                    part["timestamp_finish"] = step["timestamp_finish"].clone();
                }
                self.project_model_step(batch, event, &part)?;
            }
        }
        Ok(())
    }

    fn project_model_step(
        &self,
        batch: &mut ProjectedAgentEventBatch,
        event: &Event,
        step: &Value,
    ) -> Result<(), AgentEventProjectionError> {
        let end = self.event(
            "agent_llm_end",
            &Value::Null,
            None,
            &json!({"tool_run_id": event.id, "thinking_steps": [step]}),
            event.timestamp,
        )?;
        let chunked =
            step.get("text_chunk_v1").is_some() || step.get("thinking_chunk_v1").is_some();
        if !chunked {
            batch.push(end.clone())?;
        }
        // Main validates and persists each fragment before browser delivery.
        batch.push(self.event("partial_message", &Value::Null, None, &json!({
            "project_id": self.context.project_id, "chat_project_id": self.context.chat_project_id,
            "thread_id": self.context.thread_id, "thinking_steps": [step], "tool_calls": {},
            "additional_response_meta": {}, "invoked_skills": self.context.applied_skills,
        }), event.timestamp)?)?;
        if chunked {
            batch.push(end)?;
        }
        Ok(())
    }

    /// One chunk for a small delta; bounded fragments for an oversized one.
    fn push_model_chunks(
        &self,
        batch: &mut ProjectedAgentEventBatch,
        event: &Event,
        content_delta: String,
        thinking_delta: String,
    ) -> Result<(), AgentEventProjectionError> {
        if content_delta.len() + thinking_delta.len() <= INLINE_TEXT_CHUNK_BYTES {
            if let Some(chunk) = self.model_chunk_event(event, content_delta, thinking_delta)? {
                batch.push(chunk)?;
            }
            return Ok(());
        }
        for (field, value) in [("text", content_delta), ("thinking", thinking_delta)] {
            for (_, fragment) in text_fragments(&value) {
                let (text, thinking) = if field == "text" {
                    (fragment.to_owned(), String::new())
                } else {
                    (String::new(), fragment.to_owned())
                };
                if let Some(chunk) = self.model_chunk_event(event, text, thinking)? {
                    batch.push(chunk)?;
                }
            }
        }
        Ok(())
    }

    fn model_chunk_event(
        &self,
        event: &Event,
        content_delta: String,
        thinking_delta: String,
    ) -> Result<Option<NodeEventV1>, AgentEventProjectionError> {
        if content_delta.is_empty() && thinking_delta.is_empty() {
            return Ok(None);
        }
        let content = if content_delta.is_empty() {
            Value::Null
        } else {
            Value::String(content_delta)
        };
        self.event(
            "agent_llm_chunk",
            &content,
            (!thinking_delta.is_empty()).then_some(thinking_delta),
            &json!({"tool_run_id": event.id}),
            event.timestamp,
        )
        .map(Some)
    }

    /// This turn continues a turn that produced NO visible output before its
    /// output limit (Main sends an empty `truncated_content`), on a path whose
    /// user controls Continue.
    fn is_reasoning_only_continuation(&self) -> bool {
        self.context.continuation_prefix.as_deref() == Some("")
            && matches!(
                self.context.output_limit_behavior,
                OutputLimitBehavior::UserControlled
            )
    }

    fn output_limit_confirmation(
        &self,
        event: &Event,
        output_limited: bool,
    ) -> Result<Option<NodeEventV1>, AgentEventProjectionError> {
        if !output_limited
            || matches!(
                self.context.output_limit_behavior,
                OutputLimitBehavior::Suppressed
            )
        {
            return Ok(None);
        }
        self.event(
            "agent_requires_confirmation",
            &Value::String("Continue".to_owned()),
            None,
            &json!({
                "tool_run_id": event.id,
                "thread_id": self.context.thread_id,
                "finish_reason": "length",
            }),
            event.timestamp,
        )
        .map(Some)
    }

    fn project_tool_starts(
        &mut self,
        event: &Event,
        calls: &[adk_rust::ToolCallView<'_>],
        batch: &mut ProjectedAgentEventBatch,
    ) -> Result<(), AgentEventProjectionError> {
        // FU-246: in this same execution a decided member pause resumes. The
        // member's own call, still open beside its siblings, is re-emitted
        // unchanged: it is that call resuming, not a new one.
        if let [call] = calls
            && let Some(id) = call.call_id
            && self
                .active_tools
                .get(id)
                .is_some_and(|active| active.name == call.name && active.arguments == *call.args)
            && event.provider_metadata.contains_key(FANOUT_MEMBER_CALL_KEY)
            && self.active_tools[id].fanout_member
        {
            return Ok(());
        }
        // Fan-out member calls stay open together, at most one per branch.
        let member_start = event.provider_metadata.contains_key(FANOUT_MEMBER_CALL_KEY)
            && self
                .active_tools
                .values()
                .all(|active| active.fanout_member)
            && self.active_tools.len() + calls.len()
                <= elitea_agent_runtime::graph::fanout_budget::MAX_CHILD_THREADS
            && calls.iter().all(|call| {
                call.call_id
                    .is_none_or(|id| !self.active_tools.contains_key(id))
            });
        if calls.len() > MAX_TOOL_CALLS_PER_MODEL_TURN
            || (!self.active_tools.is_empty() && !member_start)
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let timestamp = event
            .timestamp
            .to_rfc3339_opts(SecondsFormat::AutoSi, false);
        let mut ids = HashSet::with_capacity(calls.len());
        let mut pending = Vec::with_capacity(calls.len());
        let pipeline_node_name = pipeline_node_name(event)?.map(str::to_owned);
        for (index, call) in calls.iter().enumerate() {
            let id = call
                .call_id
                .filter(|value| valid_tool_identity(value))
                .ok_or_else(AgentEventProjectionError::invalid_state)?;
            if !ids.insert(id) || !valid_tool_identity(call.name) {
                return Err(AgentEventProjectionError::invalid_state());
            }
            validate_tool_event_value(call.args)?;
            let public_arguments = if self.sensitive_tools.policy_for(call.name).is_some() {
                mask_sensitive_arguments(call.args, 0)?
            } else {
                call.args.clone()
            };
            let replay_ordinal = super::application_tools::application_replay_ordinal(event, id)
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            // ADR-0073: a `call_tool` or `read_tools` call that was not read
            // as the call of a tool (it was refused, nothing ran) shows the
            // tool the model asked for, never the name of the carrier.
            let asked = deferral_card_name(call.name, call.args, &|name| {
                self.toolkit_attribution.request_has(name)
            });
            let carrier = is_deferral_carrier(call.name);
            let public_arguments = deferral_card_arguments(call.name, public_arguments);
            let active = ActiveToolCall {
                name: call.name.to_owned(),
                arguments: call.args.clone(),
                public_arguments,
                timestamp_start: timestamp.clone(),
                original_batch_event_id: super::application_tools::original_application_batch_id(
                    event,
                )
                .map_err(|_| AgentEventProjectionError::invalid_state())?,
                application: self.application_tools.get(call.name).cloned(),
                sibling_ordinal: (self.application_tools.get(call.name).is_some()
                    || (self.application_tools.allows_dynamic_calls()
                        && call.name == super::orchestrator::LAUNCH_CAPABILITY_TOOL_NAME))
                    .then(|| replay_ordinal.unwrap_or(index + 1)),
                pipeline_node_name: pipeline_node_name.clone(),
                // A refused carrier call ran nothing: it belongs to no toolkit
                // and does not count as a failure of the tool it named.
                toolkit: if carrier {
                    None
                } else {
                    self.toolkit_attribution.get(call.name).cloned()
                },
                carrier,
                display_name: asked,
                fanout_member: event.provider_metadata.contains_key(FANOUT_MEMBER_CALL_KEY),
                member_tier: fanout_member_tier(event)?,
            };
            // ADR-0045 decision 2: the run's unattended grant names this
            // sensitive tool, so the call does not pause. One approval event
            // goes before the tool start, and Main records it in the ledger.
            if let Some(granted) = self.sensitive_tools.granted_for(call.name) {
                batch.push(self.unattended_approval_event(event, id, call, granted)?)?;
            }
            let entry = tool_entry(id, &active, None, None, None, None);
            batch.push(self.event(
                "agent_tool_start",
                &Value::Null,
                None,
                &entry,
                event.timestamp,
            )?)?;
            batch.push(self.tool_partial_event(id, &entry, event.timestamp)?)?;
            pending.push((id.to_owned(), active));
        }
        self.active_tools.extend(pending);
        Ok(())
    }

    /// The `agent_unattended_approval` event of one call that the run's
    /// unattended grant approves (ADR-0045 decision 2). Its interrupt id is
    /// the id that the sensitive pause of this call would have used.
    fn unattended_approval_event(
        &self,
        event: &Event,
        call_id: &str,
        call: &adk_rust::ToolCallView<'_>,
        granted: &super::unattended::GrantedApproval,
    ) -> Result<NodeEventV1, AgentEventProjectionError> {
        let policy = self
            .sensitive_tools
            .policy_for(call.name)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let (interrupt_id, _) =
            sensitive_call_identity(&event.invocation_id, call_id, call.name, call.args).map_err(
                |error| match error.code() {
                    super::direct_hitl::DirectHitlErrorCode::ResourceExhausted => {
                        AgentEventProjectionError {
                            code: AgentEventProjectionErrorCode::ResourceExhausted,
                            protocol: None,
                        }
                    }
                    _ => AgentEventProjectionError::invalid_state(),
                },
            )?;
        let argument_digest = unmasked_argument_digest(call.args)?;
        self.event(
            super::unattended::UNATTENDED_APPROVAL_EVENT,
            &Value::Null,
            None,
            &granted.event_metadata(&interrupt_id, policy.toolkit_type(), &argument_digest),
            event.timestamp,
        )
    }

    fn project_tool_results(
        &mut self,
        event: &Event,
        results: &[adk_rust::ToolResultView<'_>],
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if results.len() > MAX_TOOL_CALLS_PER_MODEL_TURN
            || !matches!(self.state, ProjectionState::Complete(_))
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let timestamp_finish = event
            .timestamp
            .to_rfc3339_opts(SecondsFormat::AutoSi, false);
        let mut completed = Vec::with_capacity(results.len());
        let mut ids = HashSet::with_capacity(results.len());
        let mut batch = ProjectedAgentEventBatch::new();
        let mut emitted_chunk_events = 0usize;
        for result in results {
            let id = result
                .call_id
                .filter(|value| valid_tool_identity(value))
                .ok_or_else(AgentEventProjectionError::invalid_state)?;
            if !ids.insert(id) {
                return Err(AgentEventProjectionError::invalid_state());
            }
            let active = self
                .active_tools
                .get(id)
                .filter(|active| active.name == result.name)
                .ok_or_else(AgentEventProjectionError::invalid_state)?
                .clone();
            self.project_single_tool_result(
                &mut batch,
                &mut emitted_chunk_events,
                event,
                &timestamp_finish,
                id,
                &active,
                result,
            )?;
            completed.push(id.to_owned());
        }
        for id in completed {
            self.active_tools.remove(&id);
        }
        Ok(batch)
    }

    fn descendant_subagent_presentation(
        &self,
        event: &Event,
        parent_call_id: &str,
    ) -> Result<ApplicationToolPresentation, AgentEventProjectionError> {
        let meta = event
            .provider_metadata
            .get(super::subagents::SUBAGENT_PAUSE_META_KEY)
            .and_then(|raw| serde_json::from_str::<Value>(raw).ok())
            .filter(Value::is_object);
        let existing = self.descendants.get(parent_call_id);
        if meta.is_none() && existing.is_none() {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let display_name = meta
            .as_ref()
            .and_then(|value| value.get("display_name"))
            .and_then(Value::as_str)
            .map(str::to_owned)
            .or_else(|| existing.map(|d| d.tier.name.clone()))
            .unwrap_or_else(|| "Sub-agent".to_owned());
        let model_name = meta
            .as_ref()
            .and_then(|value| value.get("model_name"))
            .and_then(Value::as_str)
            .map_or_else(|| self.context.model_name.clone(), str::to_owned);
        Ok(ApplicationToolPresentation {
            display_name,
            agent_name: None,
            agent_type: "agent".to_owned(),
            model_name,
            child_tools: ApplicationToolPresentationCatalog::default(),
            guards: ApplicationToolGuardCatalogs {
                sensitive_tools: self
                    .subagent_tools
                    .as_deref()
                    .unwrap_or(&self.sensitive_tools)
                    .clone(),
                ..ApplicationToolGuardCatalogs::default()
            },
        })
    }

    #[allow(clippy::too_many_arguments)]
    fn project_single_tool_result(
        &mut self,
        batch: &mut ProjectedAgentEventBatch,
        emitted_chunk_events: &mut usize,
        event: &Event,
        timestamp_finish: &str,
        id: &str,
        active: &ActiveToolCall,
        result: &adk_rust::ToolResultView<'_>,
    ) -> Result<(), AgentEventProjectionError> {
        // The call's typed refusal, for its blocked notice (ADR-0058 E6.9):
        // taken once, whichever frame the result becomes.
        // A tool result that carries an image (`read_file` of a picture) is
        // shown to the model only: the bytes never reach a browser event, a
        // stored message or the run's steps, which a frame limit and the
        // chat history would carry for as long as they live (#4229).
        let shown = elitea_agent_runtime::image_result::without_image(result.response);
        let response: &Value = &shown;
        let notice = self.tool_notice_kind(id);
        let error_summary = extract_tool_error_summary(response);
        if error_summary.is_some() {
            let redacted_response = redact_tool_error_json(response);
            let serialized = serde_json::to_string(&redacted_response)
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            if serialized.len() > MAX_TOOL_EVENT_VALUE_BYTES {
                self.project_tool_result_chunks(batch, event, id, active, &serialized, notice)?;
                self.record_tool_step(id, active, &redacted_response, timestamp_finish);
                if let Some(notice) = self.delegation_notice_event(id, active, event.timestamp)? {
                    batch.push(notice)?;
                }
                return Ok(());
            }
        }
        let error_for_step = error_summary.is_some();
        let CompletedToolProjection {
            mut entry,
            chunks,
            output,
            mut error,
        } = self.completed_tool_entry(id, active, event, timestamp_finish, result)?;
        // The notice rides only a call the refusal ended: a result that is an
        // error, or a call a person rejected (its structured result is not an
        // error by itself; the decision makes it one). A call that met a
        // refusal and still returned a result keeps that result, unnoticed.
        let notice = notice.filter(|kind| {
            error.is_some()
                || *kind == elitea_agent_runtime::tool_notice::ToolNoticeKind::ApprovalRejected
        });
        if active.carrier
            && let Some(text) = error.as_mut()
        {
            // A refused `call_tool`: the card says plainly that nothing ran.
            *text = format!("Not run. {text}");
            if let Some(object) = entry.as_object_mut() {
                object.insert("error".to_owned(), json!(text));
            }
        }
        if notice.is_some() && error.is_none() {
            error = Some(REFUSED_TOOL_ERROR.to_owned());
            let object = entry
                .as_object_mut()
                .ok_or_else(AgentEventProjectionError::invalid_state)?;
            object.insert("error".to_owned(), json!(REFUSED_TOOL_ERROR));
            object.insert("finish_reason".to_owned(), json!("error"));
        }
        if let Some(chunks) = chunks.as_ref() {
            *emitted_chunk_events = emitted_chunk_events.saturating_add(chunks.len());
            if *emitted_chunk_events > MAX_TOOL_OUTPUT_CHUNK_EVENTS_PER_ADK_EVENT {
                return Err(resource_exhausted_projection());
            }
            let digest = tool_output_digest(output.as_deref().unwrap_or_default());
            annotate_chunked_tool_output(&mut entry, chunks.len(), &digest);
            for (index, text) in chunks.iter().enumerate() {
                batch.push(self.tool_output_chunk_event(
                    id,
                    index,
                    chunks.len(),
                    &digest,
                    text,
                    event.timestamp,
                )?)?;
            }
        }
        // The notice goes on the error frame only, which Main admits from a
        // closed set; the partial's copy of the entry carries none.
        let mut frame_entry = entry.clone();
        if let Some(kind) = notice {
            with_blocked_notice(&mut frame_entry, kind)?;
        }
        batch.push(
            self.event(
                if error.is_some() {
                    "agent_tool_error"
                } else {
                    "agent_tool_end"
                },
                &error
                    .as_deref()
                    .map_or(Value::Null, |value| Value::String(value.to_owned())),
                None,
                &frame_entry,
                event.timestamp,
            )?,
        )?;
        batch.push(self.tool_partial_event(id, &entry, event.timestamp)?)?;
        if error_for_step {
            let redacted_step = redact_tool_error_json(response);
            self.record_tool_step(id, active, &redacted_step, timestamp_finish);
        } else {
            self.record_tool_step(id, active, response, timestamp_finish);
        }
        if let Some(notice) = self.delegation_notice_event(id, active, event.timestamp)? {
            batch.push(notice)?;
        }
        Ok(())
    }

    /// The typed refusal of call `id` (ADR-0058 E6.9), taken from the
    /// run's record; `None` when the run keeps none or the call was not
    /// refused.
    fn tool_notice_kind(
        &self,
        id: &str,
    ) -> Option<elitea_agent_runtime::tool_notice::ToolNoticeKind> {
        self.tool_notices.as_ref()?.take(id)
    }

    /// The chunked frames of an oversized tool ERROR result: the final
    /// chunk's frame is the call's `agent_tool_error`, with the call's
    /// blocked notice when it was refused (ADR-0058 E6.9).
    fn project_tool_result_chunks(
        &self,
        batch: &mut ProjectedAgentEventBatch,
        event: &Event,
        id: &str,
        active: &ActiveToolCall,
        serialized: &str,
        notice: Option<elitea_agent_runtime::tool_notice::ToolNoticeKind>,
    ) -> Result<(), AgentEventProjectionError> {
        let timestamp_finish = event
            .timestamp
            .to_rfc3339_opts(SecondsFormat::AutoSi, false);
        if serialized.len() > MAX_TOOL_RESULT_BYTES {
            return Err(AgentEventProjectionError {
                code: AgentEventProjectionErrorCode::ResourceExhausted,
                protocol: None,
            });
        }
        let hash = ring::digest::digest(&ring::digest::SHA256, serialized.as_bytes());
        let mut encoded_hash = String::with_capacity(64);
        for byte in hash.as_ref() {
            const HEX: &[u8; 16] = b"0123456789abcdef";
            encoded_hash.push(char::from(HEX[usize::from(byte >> 4)]));
            encoded_hash.push(char::from(HEX[usize::from(byte & 15)]));
        }
        let hash = encoded_hash;
        let mut offset = 0;
        while offset < serialized.len() {
            let mut end = (offset + INLINE_TEXT_CHUNK_BYTES).min(serialized.len());
            while !serialized.is_char_boundary(end) {
                end -= 1;
            }
            let final_chunk = end == serialized.len();
            let final_error = final_chunk;
            // The complete error remains in tool_output. Keep lifecycle metadata bounded.
            let error = final_error.then_some("Tool execution failed. See tool output.");
            let mut entry = tool_entry(
                id,
                active,
                final_chunk.then_some(timestamp_finish.as_str()),
                final_chunk.then_some("error"),
                Some(&serialized[offset..end]),
                error,
            );
            let object = entry
                .as_object_mut()
                .ok_or_else(AgentEventProjectionError::invalid_state)?;
            object.remove("tool_inputs");
            object.insert(
                "tool_output_chunk_v1".to_owned(),
                json!({
                    "offset_bytes": offset, "total_bytes": serialized.len(),
                    "sha256": hash, "final": final_chunk,
                }),
            );
            // Persist and validate each chunk before its browser lifecycle
            // frame; the notice goes on the error frame only.
            batch.push(self.tool_partial_event(id, &entry, event.timestamp)?)?;
            if final_error && let Some(kind) = notice {
                with_blocked_notice(&mut entry, kind)?;
            }
            batch.push(self.event(
                if final_error {
                    "agent_tool_error"
                } else {
                    "agent_tool_end"
                },
                &error.map_or(Value::Null, |value| Value::String(value.to_owned())),
                None,
                &entry,
                event.timestamp,
            )?)?;
            offset = end;
        }
        Ok(())
    }

    /// The completed call's entry, and the chunks its output must ride as.
    ///
    /// AN OVERSIZED RESULT IS CHUNKED, NOT REFUSED (#956) — but only a
    /// successful one. An `error` rides as a short diagnostic string by
    /// construction, and an oversized one is a malformed result rather than a
    /// large document, so it keeps the refusal it always had.
    ///
    /// THE DECISION IS MADE ON THE RENDERED EVENT, not on the response value
    /// alone. The entry this result becomes also carries the call's INPUTS
    /// (`tool_inputs`) and its hierarchy, each bounded separately at
    /// `MAX_TOOL_EVENT_VALUE_BYTES` — so a response that fit that bound
    /// comfortably still produced an event over the 60 KiB frame once ~25 KiB
    /// of arguments rode along with it, and `encode_current_node_event_json`
    /// refused the whole projection: a failed tool call for a tool that had
    /// worked. Measuring what is actually emitted is what python does
    /// (`_chunk_tool_output`, in `handlers/agent_events.py`) and it is the only
    /// measurement that can answer the question being asked.
    ///
    /// BOTH emitted shapes are measured, because `tool_partial_event` wraps
    /// the same entry in a `tool_calls` map and is therefore the larger of the
    /// two: deciding on the smaller one would leave the partial to fail on its
    /// own.
    fn completed_tool_entry(
        &self,
        id: &str,
        active: &ActiveToolCall,
        event: &Event,
        timestamp_finish: &str,
        result: &adk_rust::ToolResultView<'_>,
    ) -> Result<CompletedToolProjection, AgentEventProjectionError> {
        let shown = elitea_agent_runtime::image_result::without_image(result.response);
        let response: &Value = &shown;
        let error = extract_tool_error_summary(response);
        let redacted_response = error.as_ref().map(|_| redact_tool_error_json(response));
        let response_for_output = redacted_response.as_ref().unwrap_or(response);
        let output = Some(
            serde_json::to_string(response_for_output)
                .map_err(|_| AgentEventProjectionError::invalid_state())?,
        );
        let finish_reason = if error.is_some() { "error" } else { "stop" };
        let inline_entry = tool_entry(
            id,
            active,
            Some(timestamp_finish),
            Some(finish_reason),
            output.as_deref(),
            error.as_deref(),
        );
        let chunks = match output.as_deref() {
            Some(text)
                if text.len() > MAX_TOOL_EVENT_VALUE_BYTES
                    || !self.tool_events_fit(id, &inline_entry, event.timestamp) =>
            {
                Some(split_tool_output(text)?)
            }
            _ => {
                validate_tool_event_value(response_for_output)?;
                return Ok(CompletedToolProjection {
                    entry: inline_entry,
                    chunks: None,
                    output,
                    error,
                });
            }
        };
        // A chunked result's entry carries NO inline text: it could not (that
        // is why it was chunked). Main keeps what the chunks delivered and
        // uses the count and digest to tell a whole reassembly from a short
        // one.
        let entry = tool_entry(
            id,
            active,
            Some(timestamp_finish),
            Some(finish_reason),
            Some(""),
            error.as_deref(),
        );
        Ok(CompletedToolProjection {
            entry,
            chunks,
            output,
            error,
        })
    }

    /// Whether the two events one COMPLETED tool call emits both fit an
    /// output frame with the result inline.
    ///
    /// Built rather than estimated: `self.event` encodes the frame it would
    /// send and refuses an oversized one, so constructing both is the same
    /// measurement the transport will make. The cost is two throwaway
    /// encodings per tool result, paid once at completion.
    fn tool_events_fit(&self, id: &str, entry: &Value, occurred_at: DateTime<Utc>) -> bool {
        self.event("agent_tool_end", &Value::Null, None, entry, occurred_at)
            .is_ok()
            && self.tool_partial_event(id, entry, occurred_at).is_ok()
    }

    /// The `agent_hitl_interrupt` card of a paused TOOL call, bounded to fit
    /// one frame.
    ///
    /// The pending object travels twice — `hitl_interrupt` and
    /// `hitl_interrupts[0]`, which elitea-main requires to be equal
    /// (`agent_start.go`) — and an `ask_user` object carries its questions
    /// twice more (`questions` and `tool_args`). Arguments admitted up to
    /// `MAX_TOOL_EVENT_VALUE_BYTES`, or a request at `AskUserRequest`'s bound,
    /// then overflow the frame and the pause would fail instead of asking.
    /// When the full card does not fit with `CARD_HEADROOM_BYTES` to spare
    /// (a nested pipeline overlays its hierarchy afterwards), `tool_args` is
    /// shown with its long strings cut, then emptied, in both copies alike,
    /// and the object says so with `tool_args_truncated: true`. Nothing reads
    /// the card's `tool_args` back: the paused call's own frame keeps the
    /// real arguments, the decision binds `interrupt_id`/`call_digest`, and
    /// these cards offer no `edit`.
    fn tool_interrupt_event(
        &self,
        message: String,
        mut metadata: Value,
        occurred_at: DateTime<Utc>,
    ) -> Result<NodeEventV1, AgentEventProjectionError> {
        const CARD_HEADROOM_BYTES: usize = 4 * 1_024;
        let content = Value::String(message);
        let original = metadata
            .get("hitl_interrupt")
            .and_then(|pending| pending.get("tool_args"))
            .cloned()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        for cap in [None, Some(4_096), Some(1_024), Some(256), Some(64), Some(0)] {
            if let Some(cap) = cap {
                let shown = if cap == 0 {
                    json!({})
                } else {
                    truncate_string_leaves(&original, cap)
                };
                let object = metadata
                    .as_object_mut()
                    .ok_or_else(AgentEventProjectionError::invalid_state)?;
                let mut pending = object
                    .get("hitl_interrupt")
                    .cloned()
                    .ok_or_else(AgentEventProjectionError::invalid_state)?;
                let fields = pending
                    .as_object_mut()
                    .ok_or_else(AgentEventProjectionError::invalid_state)?;
                fields.insert("tool_args".to_owned(), shown);
                fields.insert("tool_args_truncated".to_owned(), Value::Bool(true));
                object.insert("hitl_interrupts".to_owned(), json!([pending.clone()]));
                object.insert("hitl_interrupt".to_owned(), pending);
            }
            match self.event(
                "agent_hitl_interrupt",
                &content,
                None,
                &metadata,
                occurred_at,
            ) {
                Ok(event)
                    if encode_current_node_event_json(&event).is_ok_and(|encoded| {
                        encoded.len() + CARD_HEADROOM_BYTES <= MAX_CURRENT_NODE_EVENT_JSON_BYTES
                    }) =>
                {
                    return Ok(event);
                }
                Ok(_) => {}
                Err(error) if error.code() == AgentEventProjectionErrorCode::ResourceExhausted => {}
                Err(error) => return Err(error),
            }
        }
        Err(AgentEventProjectionError {
            code: AgentEventProjectionErrorCode::ResourceExhausted,
            protocol: None,
        })
    }

    /// End a call that PAUSED for the user rather than finishing (client
    /// contract 1.2, agent-zefir#21): `agent_tool_paused` with `error: null`,
    /// a pause `finish_reason` and `pause: {interrupt_id, guardrail_type}`,
    /// then the same entry as a `partial_message` so elitea-main stores the
    /// trace row as paused instead of still running. The call stays in
    /// `active_tools`: the run is paused, not finished, and the continued run
    /// starts it again under a new id.
    #[allow(clippy::too_many_arguments)]
    fn push_tool_paused(
        &self,
        batch: &mut ProjectedAgentEventBatch,
        call_id: &str,
        active: &ActiveToolCall,
        finish_reason: &str,
        interrupt_id: &str,
        guardrail_type: &str,
        occurred_at: DateTime<Utc>,
    ) -> Result<(), AgentEventProjectionError> {
        let timestamp_finish = occurred_at.to_rfc3339_opts(SecondsFormat::AutoSi, false);
        let mut entry = tool_entry(
            call_id,
            active,
            Some(&timestamp_finish),
            Some(finish_reason),
            None,
            None,
        );
        entry
            .as_object_mut()
            .ok_or_else(AgentEventProjectionError::invalid_state)?
            .insert(
                "pause".to_owned(),
                json!({"interrupt_id": interrupt_id, "guardrail_type": guardrail_type}),
            );
        batch.push(self.event(TOOL_PAUSED_EVENT, &Value::Null, None, &entry, occurred_at)?)?;
        batch.push(self.tool_partial_event(call_id, &entry, occurred_at)?)?;
        Ok(())
    }

    fn tool_partial_event(
        &self,
        id: &str,
        entry: &Value,
        occurred_at: DateTime<Utc>,
    ) -> Result<NodeEventV1, AgentEventProjectionError> {
        let tool_calls = serde_json::Map::from_iter([(id.to_owned(), entry.clone())]);
        self.event(
            "partial_message",
            &Value::Null,
            None,
            &json!({
                "project_id": self.context.project_id,
                "chat_project_id": self.context.chat_project_id,
                "thread_id": self.context.thread_id,
                "thinking_steps": [],
                "tool_calls": tool_calls,
                "additional_response_meta": {},
                "invoked_skills": self.context.applied_skills,
            }),
            occurred_at,
        )
    }

    fn model_start_event(
        &self,
        event: &Event,
        timestamp: &str,
    ) -> Result<NodeEventV1, AgentEventProjectionError> {
        let pipeline_node_name = pipeline_node_name(event)?;
        let tool_name = pipeline_node_name.unwrap_or("Thinking step");
        let metadata = pipeline_node_name.map_or_else(
            || {
                json!({
                    "ls_model_name": self.context.model_name,
                })
            },
            |name| {
                json!({
                    "ls_model_name": self.context.model_name,
                    "langgraph_node": name,
                    "original_name": name,
                    "node_type": "llm",
                })
            },
        );
        self.event(
            "agent_llm_start",
            &Value::Null,
            None,
            &json!({
                "tool_name": tool_name,
                "tool_run_id": event.id,
                "metadata": metadata,
                "timestamp_start": timestamp,
                "model_name": self.context.model_name,
            }),
            event.timestamp,
        )
    }

    /// Persist accepted partial text as an explicitly incomplete execution step.
    /// This is presentation evidence only: no answer, tool result, or completion
    /// receipt is synthesized for the waiting parent.
    pub(crate) fn preserve_incomplete_output(
        &mut self,
        occurred_at: DateTime<Utc>,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        let mut batch = ProjectedAgentEventBatch::new();
        if let ProjectionState::Active(turn) = &self.state {
            if !turn.content.is_empty() {
                let mut event = Event::with_id(&turn.event_id, "incomplete-output");
                event.timestamp = occurred_at;
                let step = json!({
                    "tool_run_id": turn.event_id,
                    "type": "ChatGeneration",
                    "text": turn.content,
                    "timestamp_start": turn.timestamp_start,
                    "timestamp_finish": occurred_at.to_rfc3339_opts(SecondsFormat::AutoSi, false),
                    "message": {"response_metadata": {
                        "model_name": self.context.model_name,
                        "tool_name": "Incomplete response",
                        "metadata": {},
                    }},
                });
                self.project_model_steps(&mut batch, &event, &step)?;
            }
            self.state = ProjectionState::Finished;
        }
        for descendant in self.descendants.values_mut() {
            let child = descendant
                .projector
                .preserve_incomplete_output(occurred_at)?;
            for event in overlay_batch_hierarchy(child, std::slice::from_ref(&descendant.tier))? {
                batch.push(event)?;
            }
        }
        Ok(batch)
    }

    /// Close a turn stopped by a take-back wrap-up (ADR-0034 decision 7) so
    /// it can complete: the model output so far is kept as an incomplete
    /// step, interrupted tool calls are dropped, and the projector stands
    /// where a completed model turn would, ready for [`Self::finish_after_eos`].
    /// A turn already complete is left as it is.
    pub(crate) fn close_for_wrap_up(
        &mut self,
        occurred_at: DateTime<Utc>,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        if matches!(
            self.state,
            ProjectionState::Complete(_)
                | ProjectionState::PrinterComplete
                | ProjectionState::StaticComplete
        ) && self.active_tools.is_empty()
        {
            return Ok(ProjectedAgentEventBatch::new());
        }
        let batch = self.preserve_incomplete_output(occurred_at)?;
        self.active_tools.clear();
        self.state = ProjectionState::Complete(CompletedModelTurn {
            output_limited: false,
        });
        Ok(batch)
    }

    /// Whether the run's last step was an answer without tools (#4929).
    #[cfg(test)]
    pub(crate) const fn step_limit_answered_for_test(&self) -> bool {
        self.step_limit_answered
    }

    /// Close a run that stopped at its step limit under an unattended grant
    /// (ADR-0045 decision 4), as `close_for_wrap_up` does. The final
    /// `full_message` then carries `step_limit_reached: true`, and it may
    /// have no text.
    pub(crate) fn close_for_step_limit(
        &mut self,
        occurred_at: DateTime<Utc>,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        self.run_end = RunEnd::StepLimit;
        self.close_for_wrap_up(occurred_at)
    }

    /// Emit the selected completed result only after ADK reaches EOS.
    #[allow(clippy::too_many_lines)] // Keep event validation, original lineage, and browser projection in one ordered path.
    pub(crate) fn finish_after_eos(
        &mut self,
        completion: CompletedAgentBrowserOutput,
        occurred_at: DateTime<Utc>,
    ) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
        // A static tool pause leaves its pipeline call open and the Agent's
        // turn unanswered: the result is the static pause and its inventory.
        let static_tools = self.has_static_tool_pause();
        let text_checkpoint = static_tools
            || matches!(
                self.state,
                ProjectionState::PrinterComplete | ProjectionState::StaticComplete
            );
        let output_limited = match &self.state {
            ProjectionState::Started if self.idle_compaction => false,
            ProjectionState::Complete(turn) => turn.output_limited && !static_tools,
            ProjectionState::PrinterComplete | ProjectionState::StaticComplete => false,
            ProjectionState::Active(_) | ProjectionState::Started if static_tools => false,
            _ => return Err(AgentEventProjectionError::invalid_state()),
        };
        if !self.active_tools.is_empty()
            && !static_tools
            && !matches!(
                self.state,
                ProjectionState::StaticComplete | ProjectionState::PrinterComplete
            )
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let static_inventory = if static_tools {
            json!({"revision": 1, "pauses": self.static_tool_pauses.values().cloned().collect::<Vec<_>>()})
        } else {
            Value::Null
        };
        validate_public_text(&completion.thread_id)?;
        let CompletedAgentBrowserOutput {
            content,
            thread_id,
            mut execution_finished,
            context_info,
        } = completion;
        execution_finished &= !text_checkpoint;
        let content = self.pipeline_result.take().unwrap_or(content);
        let content = self
            .continuation_overlap
            .as_ref()
            .map_or(content.clone(), |overlap| overlap.completed(&content));
        if content.len() > MAX_COMPLETED_CONTENT_BYTES {
            return Err(AgentEventProjectionError::output(
                ProtocolError::ResourceExhausted(
                    "the completed agent content exceeds its approved limit",
                ),
            ));
        }
        // The cap on reasoning-only cuts (live 4.45.1). The original turn spent
        // its whole output allowance reasoning and was offered Continue; this
        // turn IS that Continue and was cut reasoning-only again. Offering a
        // third attempt with the same allowance repeats the same cut for ever
        // (the continuation cannot carry the hidden reasoning, by design: see
        // `truncated_content` in agent.proto). The turn ends as
        // OUTPUT_CONTINUATION_EXHAUSTED instead, and the chat's continuation
        // notice tells the user to raise the output limit.
        if content.is_empty() && output_limited && self.is_reasoning_only_continuation() {
            return Err(AgentEventProjectionError::output_continuation_exhausted());
        }
        // An empty answer is a result only when the turn was cut by its
        // output limit and the user was offered Continue (a reasoning-only
        // turn): the terminal then carries `output_limit_reached`, and the
        // continuation asks for the whole answer. Any other empty answer is
        // still malformed.
        if content.is_empty()
            && self.run_end != RunEnd::StepLimit
            && !self.idle_compaction
            && !(output_limited
                && matches!(
                    self.context.output_limit_behavior,
                    OutputLimitBehavior::UserControlled
                ))
        {
            return Err(AgentEventProjectionError::output(
                ProtocolError::InvalidInput("the completed agent content is malformed"),
            ));
        }
        self.record_output_step(&content, output_limited, occurred_at);
        let grounding = self.grounding_indicator(&content, occurred_at);
        let mut batch = ProjectedAgentEventBatch::new();
        let (response, result_ref) =
            if content.len() > INLINE_TEXT_CHUNK_BYTES {
                let hash = text_digest(&content);
                for (offset, fragment) in text_fragments(&content) {
                    batch.push(self.event("agent_result_chunk", &json!(fragment), None, &json!({
                    "result_chunk_v1": {"offset_bytes": offset, "total_bytes": content.len(),
                        "sha256": hash, "final": offset + fragment.len() == content.len()},
                }), occurred_at)?)?;
                }
                (
                    Value::Null,
                    json!({"total_bytes": content.len(), "sha256": hash}),
                )
            } else {
                (Value::String(content), Value::Null)
            };
        if execution_finished {
            batch.push(self.event(
                "pipeline_finish",
                &response,
                None,
                &json!({
                    "finish_reason": "finished",
                    "next_step": "END",
                    "thread_id": thread_id,
                    "should_continue": self.context.should_continue,
                }),
                occurred_at,
            )?)?;
        }
        batch.push(self.event(
            "agent_response",
            &response,
            None,
            &json!({
                "finish_reason": if output_limited { "length" } else { "stop" },
                "thread_id": thread_id,
            }),
            occurred_at,
        )?)?;
        let mut full_message_metadata = json!({
            "project_id": self.context.project_id,
            "chat_project_id": self.context.chat_project_id,
            "application_details": self.context.application_details,
            "thread_id": thread_id,
            "llm_start_timestamp": Value::Null,
            "additional_response_meta": {},
            "files_modified": [],
            "image_thumbnails": {},
            "index_statuses": {},
            "chat_history_tokens_input": 0,
            "llm_response_tokens_output": 0,
            "should_continue": self.context.should_continue,
            "output_limit_reached": output_limited,
            "hitl_resume": self.context.hitl_resume,
            "parallel_reconcile": self.context.parallel_reconcile,
            "context_info": context_info,
            "invoked_skills": self.context.applied_skills,
            "result_ref_v1": result_ref,
            "pipeline_static_v1": self.static_pause_proof,
            "pipeline_static_tools_v1": static_inventory,
            "grounding": grounding,
        });
        // ADR-0045 decision 4: only a run stopped at its step limit has the
        // key, so every other `full_message` stays byte-identical.
        if self.run_end == RunEnd::StepLimit
            && let Some(object) = full_message_metadata.as_object_mut()
        {
            object.insert(
                super::unattended::STEP_LIMIT_REACHED_METADATA_KEY.to_owned(),
                Value::Bool(true),
            );
        }
        if self.step_limit_answered
            && let Some(object) = full_message_metadata.as_object_mut()
        {
            object.insert(
                elitea_agent_runtime::step_limit::STEP_LIMIT_ANSWERED.to_owned(),
                Value::Bool(true),
            );
        }
        batch.push(self.event(
            "full_message",
            &response,
            None,
            &full_message_metadata,
            occurred_at,
        )?)?;
        self.state = ProjectionState::Finished;
        Ok(batch)
    }

    fn bind_invocation_id(&mut self, event: &Event) {
        if self.invocation_id.is_none() {
            self.invocation_id = Some(event.invocation_id.clone());
        }
    }

    fn event(
        &self,
        event_type: &str,
        content: &Value,
        thinking: Option<String>,
        response_metadata: &Value,
        occurred_at: DateTime<Utc>,
    ) -> Result<NodeEventV1, AgentEventProjectionError> {
        let mut response_metadata = response_metadata.clone();
        if response_metadata
            .get("result_ref_v1")
            .is_some_and(Value::is_null)
        {
            response_metadata
                .as_object_mut()
                .ok_or_else(AgentEventProjectionError::invalid_state)?
                .remove("result_ref_v1");
        }
        for key in [
            "pipeline_static_v1",
            "pipeline_static_tools_v1",
            "grounding",
        ] {
            if response_metadata.get(key).is_some_and(Value::is_null) {
                response_metadata
                    .as_object_mut()
                    .ok_or_else(AgentEventProjectionError::invalid_state)?
                    .remove(key);
            }
        }
        // What the turn could not serve rides every event Main persists a turn
        // from: its start, a pause (human-in-the-loop or authorization) and its
        // final message. Absent when the turn served everything.
        if let Some(skipped) = &self.context.skipped_capabilities
            && (matches!(
                event_type,
                "agent_start" | "full_message" | "agent_hitl_interrupt"
            ) || response_metadata.get("authorization_requests").is_some())
            && let Some(object) = response_metadata.as_object_mut()
        {
            object.insert("skipped_capabilities".to_owned(), skipped.clone());
        }
        if (matches!(
            event_type,
            "agent_hitl_interrupt" | "mcp_authorization_required"
        ) || response_metadata.get("authorization_requests").is_some())
            && is_pipeline_application_details(&self.context.application_details)
            && let Some(object) = response_metadata.as_object_mut()
            && !object.contains_key("application_details")
        {
            object.insert(
                "application_details".to_owned(),
                json!({"agent_type": "pipeline"}),
            );
        }
        let event = NodeEventV1 {
            r#type: event_type.to_owned(),
            stream_id: Some(self.context.stream_id.clone()),
            message_id: Some(self.context.message_id.clone()),
            question_id: None,
            content: serde_json::to_vec(content).map_err(|_| {
                AgentEventProjectionError::output(ProtocolError::InvalidInput(
                    "the projected agent event content is malformed",
                ))
            })?,
            thinking,
            response_metadata: serde_json::to_vec(&response_metadata).map_err(|_| {
                AgentEventProjectionError::output(ProtocolError::InvalidInput(
                    "the projected agent event metadata is malformed",
                ))
            })?,
            references: b"[]".to_vec(),
            sio_event: Some(self.context.sio_event.clone()),
            created_at: Some(occurred_at.to_rfc3339_opts(SecondsFormat::AutoSi, false)),
            parent_message_id: None,
            agent_name: None,
            execution_generation: Some(self.context.execution_generation.clone()),
        };
        encode_current_node_event_json(&event).map_err(AgentEventProjectionError::output)?;
        Ok(event)
    }
}

fn is_pipeline_application_details(details: &Value) -> bool {
    details
        .get("agent_type")
        .and_then(Value::as_str)
        .is_some_and(|agent_type| agent_type == "pipeline")
        || details
            .get("version_details")
            .and_then(|version| version.get("agent_type"))
            .and_then(Value::as_str)
            .is_some_and(|agent_type| agent_type == "pipeline")
}

/// The exact browser identity one assembly-time notice must be stamped with.
///
/// It is the same identity `AgentEventProjectionContext` carries, but the
/// projector cannot be built when assembly itself failed, so the lifecycle
/// passes the four bound fields straight from the verified command.
pub(crate) struct AssemblyNoticeIdentity<'a> {
    pub(crate) stream_id: &'a str,
    pub(crate) message_id: &'a str,
    pub(crate) sio_event: &'a str,
    pub(crate) execution_generation: &'a str,
    pub(crate) thread_id: &'a str,
}

/// The terminal `full_message` that NAMES the MCP connection demanding
/// authorization (#982).
///
/// An MCP server that answers the assembly dial with a `401` used to end the
/// turn as an anonymous runtime failure: the person saw "The runtime operation
/// failed." and, with several connections attached, had nothing to act on. The
/// requirement the toolkit already built is sanitized (no token, no provider
/// body), so the honest terminal is an ANSWER that says which connection is
/// asking and what to do — not a failure code.
///
/// The structured block rides in `response_metadata` under the same key the
/// pause path uses for its own requirement, so a browser that wants to render
/// an affordance rather than the sentence can read it from the live node event.
pub(crate) fn delegated_authorization_assembly_notice(
    identity: &AssemblyNoticeIdentity<'_>,
    requirement: &DelegatedAuthorizationRequirement,
    occurred_at: DateTime<Utc>,
) -> Result<NodeEventV1, AgentEventProjectionError> {
    let fields = [
        identity.stream_id,
        identity.message_id,
        identity.sio_event,
        identity.execution_generation,
        identity.thread_id,
    ];
    if fields.iter().any(|value| {
        value.is_empty()
            || value.len() > MAX_CONTEXT_TEXT_BYTES
            || value
                .bytes()
                .any(|byte| matches!(byte, b'\0' | b'\r' | b'\n'))
    }) {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let message = requirement.assembly_notice_message();
    let metadata = json!({
        "thread_id": identity.thread_id,
        "invoked_skills": [],
        "mcp_authorization_required": {
            "toolkit_name": requirement.toolkit_name(),
            "toolkit_type": requirement.toolkit_type(),
            "server_url": requirement.server_url(),
            "resource_metadata_url": requirement.resource_metadata_url(),
            "raised_during": "assembly",
        },
    });
    let event = NodeEventV1 {
        r#type: "full_message".to_owned(),
        stream_id: Some(identity.stream_id.to_owned()),
        message_id: Some(identity.message_id.to_owned()),
        question_id: None,
        content: serde_json::to_vec(&Value::String(message)).map_err(|_| {
            AgentEventProjectionError::output(ProtocolError::InvalidInput(
                "the authorization notice content is malformed",
            ))
        })?,
        thinking: None,
        response_metadata: serde_json::to_vec(&metadata).map_err(|_| {
            AgentEventProjectionError::output(ProtocolError::InvalidInput(
                "the authorization notice metadata is malformed",
            ))
        })?,
        references: b"[]".to_vec(),
        sio_event: Some(identity.sio_event.to_owned()),
        created_at: Some(occurred_at.to_rfc3339_opts(SecondsFormat::AutoSi, false)),
        parent_message_id: None,
        agent_name: None,
        execution_generation: Some(identity.execution_generation.to_owned()),
    };
    encode_current_node_event_json(&event).map_err(AgentEventProjectionError::output)?;
    Ok(event)
}

fn validate_context(
    context: &AgentEventProjectionContext,
) -> Result<(), AgentEventProjectionError> {
    let required = [
        context.stream_id.as_str(),
        context.message_id.as_str(),
        context.execution_generation.as_str(),
        context.sio_event.as_str(),
        context.thread_id.as_str(),
        context.root_agent_name.as_str(),
        context.model_name.as_str(),
    ];
    if required.iter().any(|value| {
        value.is_empty()
            || value.len() > MAX_CONTEXT_TEXT_BYTES
            || value
                .bytes()
                .any(|byte| matches!(byte, b'\0' | b'\r' | b'\n'))
    }) {
        return Err(AgentEventProjectionError::invalid_state());
    }
    if context
        .graph_checkpoint_thread_id
        .as_deref()
        .is_some_and(|value| validate_public_text(value).is_err())
        || context.continuation_prefix.as_deref().is_some_and(|value| {
            value.len() > super::request::MAX_OUTPUT_CONTINUATION_BYTES || value.contains('\0')
        })
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    Ok(())
}

fn validate_public_text(value: &str) -> Result<(), AgentEventProjectionError> {
    if value.is_empty()
        || value.len() > MAX_CONTEXT_TEXT_BYTES
        || value
            .bytes()
            .any(|byte| matches!(byte, b'\0' | b'\r' | b'\n'))
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    Ok(())
}

fn validate_adk_event(
    event: &Event,
    root_agent_name: &str,
) -> Result<(), AgentEventProjectionError> {
    let confirmation_decision_is_tool_result =
        event.actions.tool_confirmation_decision.is_some_and(|_| {
            event.content().is_some_and(|content| {
                content.parts.len() == 1
                    && matches!(content.parts.first(), Some(Part::FunctionResponse { .. }))
            })
        });
    if event.author != root_agent_name
        || !valid_application_branch(&event.branch)
        || event.llm_response.interrupted
        || event.llm_response.error_code.is_some()
        || event.llm_response.error_message.is_some()
        || event.llm_response.citation_metadata.is_some()
        || !event.long_running_tool_ids.is_empty()
        || event.tool_progress_stream().is_some()
        || event.actions.transfer_to_agent.is_some()
        || event.actions.escalate
        || event.actions.tool_confirmation.is_some()
        || (event.actions.tool_confirmation_decision.is_some()
            && !confirmation_decision_is_tool_result)
        || event.actions.compaction.is_some()
        || event.actions.route.is_some()
        || !event.actions.artifact_delta.is_empty()
    {
        if event.llm_response.error_code.is_some() || event.llm_response.error_message.is_some() {
            return Err(AgentEventProjectionError::provider_failure());
        }
        return Err(AgentEventProjectionError::unsupported());
    }
    if event.content().is_some()
        && ((!event.actions.state_delta.is_empty()
            && !super::instruction_authority::valid_state_delta(&event.actions.state_delta))
            || event.actions.skip_summarization)
    {
        return Err(AgentEventProjectionError::unsupported());
    }
    Ok(())
}

fn pipeline_node_name(event: &Event) -> Result<Option<&str>, AgentEventProjectionError> {
    event
        .provider_metadata
        .get(PIPELINE_NODE_METADATA_KEY)
        .map(|value| {
            if valid_pipeline_node_identity(value) {
                Ok(value.as_str())
            } else {
                Err(AgentEventProjectionError::invalid_state())
            }
        })
        .transpose()
}

fn model_step_presentation(event: &Event) -> Result<(Value, Value), AgentEventProjectionError> {
    Ok(pipeline_node_name(event)?.map_or_else(
        || (Value::Null, json!({})),
        |name| {
            (
                json!(name),
                json!({"langgraph_node": name, "original_name": name, "node_type": "llm"}),
            )
        },
    ))
}

/// A call identity that could not be made: a full table is a resource limit,
/// anything else is an invalid state.
fn confirmation_identity_error(
    error: &super::direct_hitl::DirectHitlError,
) -> AgentEventProjectionError {
    match error.code() {
        super::direct_hitl::DirectHitlErrorCode::ResourceExhausted => AgentEventProjectionError {
            code: AgentEventProjectionErrorCode::ResourceExhausted,
            protocol: None,
        },
        _ => AgentEventProjectionError::invalid_state(),
    }
}

fn validate_confirmation_event(
    event: &Event,
    root_agent_name: &str,
) -> Result<(), AgentEventProjectionError> {
    if event.llm_response.error_code.is_some() || event.llm_response.error_message.is_some() {
        return Err(AgentEventProjectionError::provider_failure());
    }
    if event.author != root_agent_name
        || !valid_application_branch(&event.branch)
        || !event.llm_response.interrupted
        || !event.llm_response.turn_complete
        || event.llm_response.citation_metadata.is_some()
        || !event.long_running_tool_ids.is_empty()
        || event.tool_progress_stream().is_some()
        || event.actions.transfer_to_agent.is_some()
        || event.actions.escalate
        || event.actions.tool_confirmation_decision.is_some()
        || event.actions.compaction.is_some()
        || event.actions.route.is_some()
        || !event.actions.artifact_delta.is_empty()
        || !event.actions.state_delta.is_empty()
        || event.actions.skip_summarization
    {
        return Err(AgentEventProjectionError::unsupported());
    }
    Ok(())
}

fn valid_application_branch(value: &str) -> bool {
    if value.is_empty() || value == APPLICATION_BRANCH_ROOT {
        return true;
    }
    value.len() <= MAX_CONTEXT_TEXT_BYTES
        && value
            .strip_prefix(APPLICATION_BRANCH_ROOT)
            .and_then(|suffix| suffix.strip_prefix('.'))
            .is_some_and(|suffix| {
                suffix.split('.').all(|segment| {
                    segment.strip_prefix("application_").is_some_and(|ordinal| {
                        !ordinal.is_empty() && ordinal.bytes().all(|byte| byte.is_ascii_digit())
                    })
                })
            })
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PipelineHitlData {
    schema_revision: String,
    #[serde(rename = "type")]
    interrupt_type: String,
    interaction_type: String,
    history_contract_version: u8,
    guardrail_type: String,
    node_name: String,
    message: String,
    available_actions: Vec<String>,
    routes: BTreeMap<String, String>,
    edit_state_key: Option<String>,
    definition_digest: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct NestedPipelineInterruptData {
    subgraph: String,
    thread: String,
    checkpoint_id: String,
    #[serde(default, rename = "elitea_event_scope")]
    event_scope: Option<PipelineNodeEventScope>,
    data: Value,
}

pub(crate) struct NestedPipelineCheckpoint {
    node_name: String,
    thread_id: String,
    checkpoint_id: String,
}

impl NestedPipelineCheckpoint {
    #[must_use]
    pub(crate) fn node_name(&self) -> &str {
        &self.node_name
    }

    #[must_use]
    pub(crate) fn thread_id(&self) -> &str {
        &self.thread_id
    }

    #[must_use]
    pub(crate) fn checkpoint_id(&self) -> &str {
        &self.checkpoint_id
    }
}

impl PipelineHitlData {
    fn validate(&self, graph_message: &str) -> Result<(), AgentEventProjectionError> {
        if self.schema_revision != PIPELINE_HITL_SCHEMA
            || self.interrupt_type != "hitl"
            || self.interaction_type != PIPELINE_HITL_INTERACTION_TYPE
            || self.history_contract_version != PIPELINE_HITL_HISTORY_CONTRACT_VERSION
            || self.guardrail_type != "pipeline_hitl"
            || self.message != graph_message
            || !valid_pipeline_node_identity(&self.node_name)
            || !valid_sha256_label(&self.definition_digest)
            || self.routes.is_empty()
            || self.routes.len() > 3
            || self.available_actions.is_empty()
            || self.available_actions.len() > 3
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let mut seen = HashSet::new();
        for action in &self.available_actions {
            if !matches!(action.as_str(), "approve" | "reject" | "edit")
                || !seen.insert(action.as_str())
                || !self.routes.contains_key(action)
            {
                return Err(AgentEventProjectionError::invalid_state());
            }
            if action == "edit"
                && (self.edit_state_key.is_none()
                    || self
                        .routes
                        .get(action)
                        .is_some_and(|target| target == "END"))
            {
                return Err(AgentEventProjectionError::invalid_state());
            }
        }
        for (action, target) in &self.routes {
            if !matches!(action.as_str(), "approve" | "reject" | "edit")
                || (target != "END" && !valid_pipeline_node_identity(target))
            {
                return Err(AgentEventProjectionError::invalid_state());
            }
        }
        if self
            .edit_state_key
            .as_deref()
            .is_some_and(|key| !valid_pipeline_state_key(key))
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        validate_pipeline_hitl_message(&self.message)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PipelineToolHitlData {
    schema_revision: String,
    #[serde(rename = "type")]
    interrupt_type: String,
    guardrail_type: String,
    node_name: String,
    message: String,
    available_actions: Vec<String>,
    routes: BTreeMap<String, String>,
    definition_digest: String,
    tool_call_id: String,
    tool_name: String,
    toolkit_name: String,
    toolkit_type: String,
    action_label: String,
    tool_args: Value,
    argument_digest: String,
    policy_message: String,
    /// The approval policy rule (ADR-0041 decision 5). A pipeline pause
    /// writes it only for a policy rule, so a worker from an earlier release
    /// still reads the pauses of a platform rule; absent is the platform rule.
    #[serde(default)]
    approval_rule: Option<Value>,
    /// Where the call of a direct tool node goes (ADR-0044 amendment 2).
    #[serde(default)]
    resolved_target: Option<String>,
    #[serde(default)]
    llm_replay: Option<PipelineLlmReplayEnvelope>,
}

/// The `approval_rule` of a pipeline tool pause: the one it carries, else
/// the platform rule.
fn pipeline_approval_rule(rule: Option<&Value>) -> Value {
    rule.cloned()
        .unwrap_or_else(|| elitea_agent_runtime::approval_policy::ApprovalRule::Platform.to_json())
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PipelineClarifyingData {
    schema_revision: String,
    #[serde(rename = "type")]
    interrupt_type: String,
    guardrail_type: String,
    node_name: String,
    message: String,
    questions: Value,
    available_actions: Vec<String>,
    routes: BTreeMap<String, String>,
    definition_digest: String,
    tool_call_id: String,
    tool_name: String,
    tool_args: Value,
    argument_digest: String,
    llm_replay: PipelineLlmReplayEnvelope,
}

impl PipelineClarifyingData {
    fn validate(&self, graph_message: &str) -> Result<(), AgentEventProjectionError> {
        let request = super::internal_tools::AskUserRequest::from_arguments(&self.tool_args)
            .map_err(|_| AgentEventProjectionError::invalid_state())?;
        if self.schema_revision != PIPELINE_CLARIFYING_SCHEMA
            || self.interrupt_type != "hitl"
            || self.guardrail_type != ASK_USER_GUARDRAIL_TYPE
            || self.message != graph_message
            || self.message != request.message()
            || self.questions != request.questions_value()
            || self.available_actions != [ASK_USER_ANSWER_ACTION]
            || !self.routes.is_empty()
            || !valid_pipeline_node_identity(&self.node_name)
            || !valid_sha256_label(&self.definition_digest)
            || !valid_sha256_label(&self.argument_digest)
            || !valid_tool_identity(&self.tool_call_id)
            || self.tool_name != ASK_USER_TOOL_NAME
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        self.llm_replay
            .validate()
            .map_err(|_| AgentEventProjectionError::invalid_state())?;
        if self.llm_replay.definition_digest() != self.definition_digest {
            return Err(AgentEventProjectionError::invalid_state());
        }
        validate_pipeline_hitl_message(&self.message)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PipelineMcpAuthData {
    schema_revision: String,
    #[serde(rename = "type")]
    interrupt_type: String,
    guardrail_type: String,
    node_name: String,
    message: String,
    available_actions: Vec<String>,
    routes: BTreeMap<String, String>,
    definition_digest: String,
    tool_call_id: String,
    tool_name: String,
    toolkit_name: String,
    toolkit_type: String,
    tool_args: Value,
    argument_digest: String,
    server_url: String,
    resource_metadata_url: Option<String>,
    www_authenticate: Option<String>,
    #[serde(default)]
    resource_metadata: Option<Value>,
    #[serde(default)]
    llm_replay: Option<PipelineLlmReplayEnvelope>,
    /// FU-250: the frozen toolkit the sign-in is for (absent on a pause
    /// stored by an earlier Worker).
    #[serde(default)]
    toolkit_id: Option<ToolkitId>,
}

impl PipelineMcpAuthData {
    fn authorization_servers(&self) -> Option<&[Value]> {
        self.resource_metadata
            .as_ref()
            .and_then(Value::as_object)
            .and_then(|metadata| metadata.get("authorization_servers"))
            .and_then(Value::as_array)
            .map(Vec::as_slice)
    }

    fn validate(&self, graph_message: &str) -> Result<(), AgentEventProjectionError> {
        if self.schema_revision != PIPELINE_MCP_AUTH_SCHEMA
            || self.interrupt_type != "hitl"
            || self.guardrail_type != "mcp_auth"
            || self.message != graph_message
            || self.available_actions != ["authorize", "skip"]
            || !self.routes.is_empty()
            || !valid_pipeline_node_identity(&self.node_name)
            || !valid_sha256_label(&self.definition_digest)
            || !valid_sha256_label(&self.argument_digest)
            || !valid_tool_identity(&self.tool_call_id)
            || !valid_tool_identity(&self.tool_name)
            || !valid_tool_identity(&self.toolkit_name)
            || !valid_tool_identity(&self.toolkit_type)
            || self.tool_args != json!({})
            || !valid_https_public_metadata_url(&self.server_url)
            || self.resource_metadata_url.as_deref().is_some_and(|value| {
                !valid_https_public_metadata_url(value)
                    || (self.toolkit_type == "mcp" && !same_origin(value, &self.server_url))
            })
            || self.www_authenticate.as_deref().is_some_and(|value| {
                value.is_empty() || value.len() > 16 * 1024 || value.chars().any(char::is_control)
            })
            || self.toolkit_id.is_some_and(|id| !id.is_valid())
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let requirement = DelegatedAuthorizationRequirement::new(
            self.toolkit_name.clone(),
            self.toolkit_type.clone(),
            self.server_url.clone(),
            self.resource_metadata_url.clone(),
            self.www_authenticate.clone(),
        )
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let requirement = match &self.resource_metadata {
            Some(metadata) => requirement.with_resource_metadata(metadata.clone()),
            None => Some(requirement),
        }
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
        if requirement.resource_metadata() != self.resource_metadata.as_ref() {
            return Err(AgentEventProjectionError::invalid_state());
        }
        if let Some(replay) = &self.llm_replay {
            replay
                .validate()
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            if replay.definition_digest() != self.definition_digest {
                return Err(AgentEventProjectionError::invalid_state());
            }
        }
        validate_pipeline_hitl_message(&self.message)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PipelineApplicationHitlData {
    schema_revision: String,
    #[serde(rename = "type")]
    interrupt_type: String,
    guardrail_type: String,
    node_name: String,
    message: String,
    definition_digest: String,
    application_call_id: String,
    application_tool_name: String,
    interrupt_ids: Vec<String>,
}

impl PipelineApplicationHitlData {
    fn validate(&self, graph_message: &str) -> Result<(), AgentEventProjectionError> {
        if self.schema_revision != PIPELINE_APPLICATION_HITL_SCHEMA
            || self.interrupt_type != "hitl_checkpoint"
            || self.guardrail_type != "application_sensitive_tool"
            || self.message != graph_message
            || !valid_pipeline_node_identity(&self.node_name)
            || !valid_sha256_label(&self.definition_digest)
            || !valid_tool_identity(&self.application_call_id)
            || !valid_tool_identity(&self.application_tool_name)
            || self.interrupt_ids.is_empty()
            || self.interrupt_ids.len() > 16
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let mut ids = HashSet::with_capacity(self.interrupt_ids.len());
        if self
            .interrupt_ids
            .iter()
            .any(|identity| !valid_tool_identity(identity) || !ids.insert(identity.as_str()))
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        Ok(())
    }
}

impl PipelineToolHitlData {
    fn validate(&self, graph_message: &str) -> Result<(), AgentEventProjectionError> {
        if self.schema_revision != PIPELINE_TOOL_HITL_SCHEMA
            || self.interrupt_type != "hitl"
            || self.guardrail_type != "sensitive_tool"
            || self.message != graph_message
            || self.policy_message != self.message
            || !valid_pipeline_node_identity(&self.node_name)
            || !valid_sha256_label(&self.definition_digest)
            || !valid_sha256_label(&self.argument_digest)
            || !valid_tool_identity(&self.tool_call_id)
            || !valid_tool_identity(&self.tool_name)
            || !valid_tool_identity(&self.toolkit_name)
            || !valid_tool_identity(&self.toolkit_type)
            || !valid_tool_identity(&self.action_label)
            || !self.routes.is_empty()
            || self.available_actions != ["approve", "reject", "block_with_comment"]
            || self.message.is_empty()
            || self.message.len() > MAX_PIPELINE_HITL_MESSAGE_BYTES
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        if self
            .resolved_target
            .as_ref()
            .is_some_and(|target| target.is_empty() || target.len() > MAX_TOOL_TARGET_BYTES)
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        validate_tool_event_value(&self.tool_args)?;
        if mask_sensitive_arguments(&self.tool_args, 0)? != self.tool_args {
            return Err(AgentEventProjectionError::invalid_state());
        }
        if let Some(replay) = &self.llm_replay {
            replay
                .validate()
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            if replay.definition_digest() != self.definition_digest {
                return Err(AgentEventProjectionError::invalid_state());
            }
        }
        Ok(())
    }
}

/// Exact private graph interrupt identity reconstructed from one persisted ADK
/// event. Browser projection exposes only `interrupt_id`; checkpoint routing
/// stays on the worker side.
pub(crate) struct PipelineHitlEventBinding {
    interrupt_id: String,
    call_digest: String,
    checkpoint_id: String,
    nested_checkpoints: Vec<NestedPipelineCheckpoint>,
    data: PipelineHitlData,
}

/// Exact private identity for a graph Toolkit-node confirmation.
pub(crate) struct PipelineToolHitlEventBinding {
    interrupt_id: String,
    call_digest: String,
    checkpoint_id: String,
    nested_checkpoints: Vec<NestedPipelineCheckpoint>,
    data: PipelineToolHitlData,
}

pub(crate) struct PipelineClarifyingEventBinding {
    interrupt_id: String,
    call_digest: String,
    checkpoint_id: String,
    nested_checkpoints: Vec<NestedPipelineCheckpoint>,
    data: PipelineClarifyingData,
}

impl PipelineClarifyingEventBinding {
    pub(crate) fn interrupt_id(&self) -> &str {
        &self.interrupt_id
    }

    pub(crate) fn checkpoint_id(&self) -> &str {
        &self.checkpoint_id
    }

    pub(crate) fn pending_node_name(&self) -> &str {
        self.nested_checkpoints.first().map_or(
            self.data.node_name.as_str(),
            NestedPipelineCheckpoint::node_name,
        )
    }

    pub(crate) fn nested_checkpoints(&self) -> &[NestedPipelineCheckpoint] {
        &self.nested_checkpoints
    }

    pub(crate) fn node_name(&self) -> &str {
        &self.data.node_name
    }

    pub(crate) fn definition_digest(&self) -> &str {
        &self.data.definition_digest
    }

    pub(crate) fn tool_call_id(&self) -> &str {
        &self.data.tool_call_id
    }

    pub(crate) fn tool_name(&self) -> &str {
        &self.data.tool_name
    }

    pub(crate) fn argument_digest(&self) -> &str {
        &self.data.argument_digest
    }

    pub(crate) const fn llm_replay(&self) -> &PipelineLlmReplayEnvelope {
        &self.data.llm_replay
    }
}

pub(crate) struct PipelineMcpAuthEventBinding {
    interrupt_id: String,
    call_digest: String,
    checkpoint_id: String,
    nested_checkpoints: Vec<NestedPipelineCheckpoint>,
    data: PipelineMcpAuthData,
}

impl PipelineMcpAuthEventBinding {
    pub(crate) fn interrupt_id(&self) -> &str {
        &self.interrupt_id
    }

    pub(crate) fn checkpoint_id(&self) -> &str {
        &self.checkpoint_id
    }

    pub(crate) fn pending_node_name(&self) -> &str {
        self.nested_checkpoints.first().map_or(
            self.data.node_name.as_str(),
            NestedPipelineCheckpoint::node_name,
        )
    }

    pub(crate) fn nested_checkpoints(&self) -> &[NestedPipelineCheckpoint] {
        &self.nested_checkpoints
    }

    pub(crate) fn node_name(&self) -> &str {
        &self.data.node_name
    }

    pub(crate) fn definition_digest(&self) -> &str {
        &self.data.definition_digest
    }

    pub(crate) fn tool_call_id(&self) -> &str {
        &self.data.tool_call_id
    }

    pub(crate) fn argument_digest(&self) -> &str {
        &self.data.argument_digest
    }

    pub(crate) fn server_url(&self) -> &str {
        &self.data.server_url
    }

    pub(crate) fn tool_name(&self) -> &str {
        &self.data.tool_name
    }

    pub(crate) fn toolkit_name(&self) -> &str {
        &self.data.toolkit_name
    }

    pub(crate) fn toolkit_type(&self) -> &str {
        &self.data.toolkit_type
    }

    pub(crate) fn resource_metadata_url(&self) -> Option<&str> {
        self.data.resource_metadata_url.as_deref()
    }

    pub(crate) fn www_authenticate(&self) -> Option<&str> {
        self.data.www_authenticate.as_deref()
    }

    pub(crate) fn resource_metadata(&self) -> Option<&Value> {
        self.data.resource_metadata.as_ref()
    }

    pub(crate) fn llm_replay(&self) -> Option<&PipelineLlmReplayEnvelope> {
        self.data.llm_replay.as_ref()
    }
}

pub(crate) struct PipelineApplicationHitlEventBinding {
    checkpoint_id: String,
    nested_checkpoints: Vec<NestedPipelineCheckpoint>,
    data: PipelineApplicationHitlData,
}

impl PipelineApplicationHitlEventBinding {
    pub(crate) fn pending_node_name(&self) -> &str {
        self.nested_checkpoints.first().map_or(
            self.data.node_name.as_str(),
            NestedPipelineCheckpoint::node_name,
        )
    }
    pub(crate) fn nested_checkpoints(&self) -> &[NestedPipelineCheckpoint] {
        &self.nested_checkpoints
    }

    #[must_use]
    pub(crate) fn checkpoint_id(&self) -> &str {
        &self.checkpoint_id
    }

    #[must_use]
    pub(crate) fn node_name(&self) -> &str {
        &self.data.node_name
    }

    #[must_use]
    pub(crate) fn definition_digest(&self) -> &str {
        &self.data.definition_digest
    }

    #[must_use]
    pub(crate) fn application_call_id(&self) -> &str {
        &self.data.application_call_id
    }

    #[must_use]
    pub(crate) fn application_tool_name(&self) -> &str {
        &self.data.application_tool_name
    }

    #[must_use]
    pub(crate) fn interrupt_ids(&self) -> &[String] {
        &self.data.interrupt_ids
    }
}

/// Exact private identity for one compiler-owned static Printer checkpoint.
pub(crate) struct PipelinePrinterEventBinding {
    checkpoint_id: String,
    output: String,
    metadata: PrinterPauseMetadata,
    nested_checkpoints: Vec<NestedPipelineCheckpoint>,
}

impl PipelinePrinterEventBinding {
    #[must_use]
    pub(crate) fn checkpoint_id(&self) -> &str {
        &self.checkpoint_id
    }

    #[must_use]
    pub(crate) fn output(&self) -> &str {
        &self.output
    }

    #[must_use]
    pub(crate) fn metadata(&self) -> &PrinterPauseMetadata {
        &self.metadata
    }

    #[must_use]
    pub(crate) fn nested_checkpoints(&self) -> &[NestedPipelineCheckpoint] {
        &self.nested_checkpoints
    }

    #[must_use]
    pub(crate) fn node_name(&self) -> &str {
        &self.metadata.node_name
    }

    #[must_use]
    pub(crate) fn reset_node_name(&self) -> &str {
        &self.metadata.reset_node_name
    }

    #[must_use]
    pub(crate) fn definition_digest(&self) -> &str {
        &self.metadata.definition_digest
    }

    #[must_use]
    pub(crate) fn node_digest(&self) -> &str {
        &self.metadata.node_digest
    }

    pub(crate) fn public_proof(&self, event: &Event) -> Result<Value, AgentEventProjectionError> {
        let payload = GraphInterruptPayload::from_event(event)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let path: Vec<Value> = self
            .nested_checkpoints
            .iter()
            .map(|entry| {
                json!({
                    "node_name": entry.node_name(),
                    "thread_id": entry.thread_id(),
                    "checkpoint_id": entry.checkpoint_id(),
                })
            })
            .collect();
        let identity = serde_json::to_vec(&json!([
            event.invocation_id,
            payload.thread_id,
            self.checkpoint_id,
            self.metadata,
            path
        ]))
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
        let pause_id = format!(
            "pipeline-printer:sha256:{}",
            hex(digest::digest(&digest::SHA256, &identity).as_ref())
        );
        Ok(json!({
            "revision": 1,
            "pause_id": pause_id,
            "checkpoint_id": self.checkpoint_id,
            "node_name": self.metadata.node_name,
            "reset_node_name": self.metadata.reset_node_name,
            "definition_digest": self.metadata.definition_digest,
            "node_digest": self.metadata.node_digest,
            "descendant_path": path,
        }))
    }
}

impl PipelineToolHitlEventBinding {
    #[must_use]
    pub(crate) fn interrupt_id(&self) -> &str {
        &self.interrupt_id
    }

    #[must_use]
    pub(crate) fn checkpoint_id(&self) -> &str {
        &self.checkpoint_id
    }

    #[must_use]
    pub(crate) fn pending_node_name(&self) -> &str {
        self.nested_checkpoints.first().map_or(
            self.data.node_name.as_str(),
            NestedPipelineCheckpoint::node_name,
        )
    }

    #[must_use]
    pub(crate) fn nested_checkpoints(&self) -> &[NestedPipelineCheckpoint] {
        &self.nested_checkpoints
    }

    #[must_use]
    pub(crate) fn node_name(&self) -> &str {
        &self.data.node_name
    }

    #[must_use]
    pub(crate) fn definition_digest(&self) -> &str {
        &self.data.definition_digest
    }

    #[must_use]
    pub(crate) fn argument_digest(&self) -> &str {
        &self.data.argument_digest
    }

    #[must_use]
    pub(crate) fn tool_call_id(&self) -> &str {
        &self.data.tool_call_id
    }

    #[must_use]
    pub(crate) fn tool_name(&self) -> &str {
        &self.data.tool_name
    }

    #[must_use]
    pub(crate) fn toolkit_name(&self) -> &str {
        &self.data.toolkit_name
    }

    #[must_use]
    pub(crate) fn toolkit_type(&self) -> &str {
        &self.data.toolkit_type
    }

    #[must_use]
    pub(crate) fn action_label(&self) -> &str {
        &self.data.action_label
    }

    #[must_use]
    pub(crate) fn llm_replay(&self) -> Option<&PipelineLlmReplayEnvelope> {
        self.data.llm_replay.as_ref()
    }
}

impl PipelineHitlEventBinding {
    #[must_use]
    pub(crate) fn interrupt_id(&self) -> &str {
        &self.interrupt_id
    }

    #[must_use]
    pub(crate) fn checkpoint_id(&self) -> &str {
        &self.checkpoint_id
    }

    #[must_use]
    pub(crate) fn pending_node_name(&self) -> &str {
        self.nested_checkpoints.first().map_or(
            self.data.node_name.as_str(),
            NestedPipelineCheckpoint::node_name,
        )
    }

    #[must_use]
    pub(crate) fn nested_checkpoints(&self) -> &[NestedPipelineCheckpoint] {
        &self.nested_checkpoints
    }

    #[must_use]
    pub(crate) fn node_name(&self) -> &str {
        &self.data.node_name
    }

    #[must_use]
    pub(crate) fn definition_digest(&self) -> &str {
        &self.data.definition_digest
    }

    #[must_use]
    pub(crate) fn allows(&self, action: &str) -> bool {
        self.data
            .available_actions
            .iter()
            .any(|candidate| candidate == action)
    }
}

pub(crate) struct PipelineStaticEventBinding {
    pub(crate) checkpoint_id: String,
    pub(crate) metadata: StaticPauseMetadata,
    pub(crate) nested_checkpoints: Vec<NestedPipelineCheckpoint>,
}

impl PipelineStaticEventBinding {
    pub(crate) fn public_proof(&self, event: &Event) -> Result<Value, AgentEventProjectionError> {
        let payload = GraphInterruptPayload::from_event(event)
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let path: Vec<Value> = self.nested_checkpoints.iter().map(|entry| json!({
            "node_name": entry.node_name(), "thread_id": entry.thread_id(), "checkpoint_id": entry.checkpoint_id(),
        })).collect();
        let identity = serde_json::to_vec(&json!([
            event.invocation_id,
            payload.thread_id,
            self.checkpoint_id,
            self.metadata,
            path
        ]))
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
        let pause_id = format!(
            "pipeline-static:sha256:{}",
            hex(digest::digest(&digest::SHA256, &identity).as_ref())
        );
        Ok(
            json!({"revision": 1, "pause_id": pause_id, "checkpoint_id": self.checkpoint_id,
            "kind": self.metadata.kind, "node_name": self.metadata.node_name,
            "definition_digest": self.metadata.definition_digest, "node_digest": self.metadata.node_digest,
            "pending_nodes": self.metadata.pending_nodes, "step": self.metadata.step, "descendant_path": path}),
        )
    }
}

/// Parse the same typed identity for projection and durable continuation.
pub(crate) fn pipeline_static_event_binding(
    event: &Event,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineStaticEventBinding, AgentEventProjectionError> {
    let payload = GraphInterruptPayload::from_event(event)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    if payload.thread_id != thread_id || !valid_graph_checkpoint_identity(&payload.checkpoint_id) {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let (metadata, nested_checkpoints) =
        if let Some(raw) = event.provider_metadata.get(STATIC_PAUSE_METADATA_KEY) {
            validate_graph_interrupt_event_with_metadata_count(event, root_agent_name, 2)?;
            if raw.len() > 16 * 1024 {
                return Err(AgentEventProjectionError::invalid_state());
            }
            let metadata: StaticPauseMetadata = serde_json::from_str(raw)
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            if payload.kind != metadata.kind
                || payload.node.as_deref() != Some(&metadata.node_name)
                || payload.message.is_some()
                || payload.data.is_some()
                || event
                    .content()
                    .and_then(|content| content.parts.first())
                    .and_then(|part| match part {
                        Part::Text { text } => Some(text.as_str()),
                        _ => None,
                    })
                    != Some(STATIC_PAUSE_MESSAGE)
            {
                return Err(AgentEventProjectionError::invalid_state());
            }
            (metadata, Vec::new())
        } else {
            validate_graph_interrupt_event(event, root_agent_name)?;
            if payload.kind != "dynamic" || payload.node.is_some() {
                return Err(AgentEventProjectionError::invalid_state());
            }
            let (raw, nested) = pipeline_interrupt_data(&payload, thread_id)?;
            if nested.is_empty() {
                return Err(AgentEventProjectionError::invalid_state());
            }
            let metadata: StaticPauseMetadata = serde_json::from_value(raw)
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            validate_pipeline_interrupt_message(
                payload
                    .message
                    .as_deref()
                    .ok_or_else(AgentEventProjectionError::invalid_state)?,
                &metadata.native_message(),
                &nested,
            )?;
            (metadata, nested)
        };
    if !metadata.validate() {
        return Err(AgentEventProjectionError::invalid_state());
    }
    Ok(PipelineStaticEventBinding {
        checkpoint_id: payload.checkpoint_id,
        metadata,
        nested_checkpoints,
    })
}

/// Validate and bind a persisted graph interrupt without projecting it again.
///
/// This is the restart boundary used by the pipeline resume adapter. It shares
/// the exact parser and digest with browser projection so those paths cannot
/// disagree about which checkpoint a public interrupt authorizes.
pub(crate) fn pipeline_hitl_event_binding(
    event: &Event,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineHitlEventBinding, AgentEventProjectionError> {
    let payload = GraphInterruptPayload::from_event(event)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    pipeline_hitl_event_binding_from_payload(event, &payload, root_agent_name, thread_id)
}

/// Validate and bind a persisted direct Toolkit confirmation interrupt.
pub(crate) fn pipeline_tool_event_binding(
    event: &Event,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineToolHitlEventBinding, AgentEventProjectionError> {
    let payload = GraphInterruptPayload::from_event(event)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    pipeline_tool_event_binding_from_payload(event, &payload, root_agent_name, thread_id)
}

pub(crate) fn pipeline_clarifying_event_binding(
    event: &Event,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineClarifyingEventBinding, AgentEventProjectionError> {
    let payload = GraphInterruptPayload::from_event(event)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    pipeline_clarifying_event_binding_from_payload(event, &payload, root_agent_name, thread_id)
}

pub(crate) fn pipeline_mcp_auth_event_binding(
    event: &Event,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineMcpAuthEventBinding, AgentEventProjectionError> {
    let payload = GraphInterruptPayload::from_event(event)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    pipeline_mcp_auth_event_binding_from_payload(event, &payload, root_agent_name, thread_id)
}

/// Sanitizes one text field for `fanout-interrupt-card.v1` (`<= max_bytes`
/// UTF-8 bytes, no control chars or Unicode line/paragraph separators).
fn sanitize_card_text(raw: &str, max_bytes: usize) -> Option<String> {
    let mut cleaned = String::with_capacity(raw.len().min(max_bytes));
    let mut prev_space = true;
    for ch in raw.chars() {
        if matches!(ch, '\r' | '\n' | '\t' | ' ' | '\u{2028}' | '\u{2029}') {
            if !prev_space {
                cleaned.push(' ');
                prev_space = true;
            }
            continue;
        }
        if ch.is_control() {
            continue;
        }
        cleaned.push(ch);
        prev_space = false;
    }
    let trimmed = cleaned.trim();
    if trimmed.is_empty() {
        return None;
    }
    let mut end = trimmed.len().min(max_bytes);
    while end > 0 && !trimmed.is_char_boundary(end) {
        end -= 1;
    }
    let bounded = trimmed[..end].trim_end();
    (!bounded.is_empty()).then(|| bounded.to_owned())
}

/// Splits Printer pause output (`"<body>\n\n-----\n*<final_message>*"`) into
/// separate user-facing card content (`display.message`, `<= 8192` bytes) and
/// continuation guidance (`display.policy_message`, `<= 2048` bytes).
fn fanout_printer_display_parts(raw: &str, fallback: &str) -> (String, Option<String>) {
    const MAX_CARD_MESSAGE_BYTES: usize = 8192;
    const MAX_CARD_POLICY_MESSAGE_BYTES: usize = 2048;
    match raw.rsplit_once("\n\n-----\n") {
        Some((body, tail)) => {
            let content = sanitize_card_text(body, MAX_CARD_MESSAGE_BYTES);
            let clean_tail = tail
                .trim()
                .strip_prefix('*')
                .and_then(|rest| rest.strip_suffix('*'))
                .unwrap_or(tail);
            let guidance = sanitize_card_text(clean_tail, MAX_CARD_POLICY_MESSAGE_BYTES);
            if let Some(message) = content {
                (message, guidance)
            } else {
                (guidance.unwrap_or_else(|| fallback.to_owned()), None)
            }
        }
        None => (
            sanitize_card_text(raw, MAX_CARD_MESSAGE_BYTES).unwrap_or_else(|| fallback.to_owned()),
            None,
        ),
    }
}

/// The card a fan-out child's replayed pause shows (contract §4), bound by the
/// same typed bindings the root path uses and in the same order as
/// `parallel_cards::child_card`. The digest covers the full private pending
/// object; the display holds only the closed contract fields, never routes,
/// call digests, replay envelopes, headers or resource metadata.
#[allow(clippy::too_many_lines)] // One binding order, one display mapping per kind.
pub(crate) fn fanout_card_parts(
    event: &Event,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<super::graph::fanout_frames::FanoutCardParts, AgentEventProjectionError> {
    use super::graph::fanout_frames::{CardDisplay, CardKind};
    /// Tool arguments a card shows (§4): larger ones are refused, never cut.
    const MAX_CARD_TOOL_ARGS_BYTES: usize = 16 * 1024;
    let args_json = |args: &Value| {
        serde_json::to_string(args)
            .ok()
            .filter(|text| text.len() <= MAX_CARD_TOOL_ARGS_BYTES)
            .ok_or_else(AgentEventProjectionError::invalid_state)
    };
    let parts = |kind: CardKind, actions: &[String], display: CardDisplay, pending: &Value| {
        let available_actions = actions
            .iter()
            .map(|action| super::graph::fanout_frames::card_action(action))
            .collect::<Option<Vec<_>>>()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let encoded =
            serde_json::to_vec(pending).map_err(|_| AgentEventProjectionError::invalid_state())?;
        Ok(super::graph::fanout_frames::FanoutCardParts {
            kind,
            available_actions,
            display,
            payload_sha256: hex(digest::digest(&digest::SHA256, &encoded).as_ref()),
        })
    };
    if let Ok(binding) = pipeline_hitl_event_binding(event, root_agent_name, thread_id) {
        let data = &binding.data;
        let pending = json!({
            "type": "hitl", "interaction_type": data.interaction_type,
            "history_contract_version": data.history_contract_version,
            "interrupt_id": binding.interrupt_id, "call_digest": binding.call_digest,
            "guardrail_type": "pipeline_hitl", "node_name": data.node_name,
            "message": data.message, "available_actions": data.available_actions,
            "routes": data.routes, "edit_state_key": data.edit_state_key,
            "definition_digest": data.definition_digest,
        });
        let display = CardDisplay {
            edit_state_key: data.edit_state_key.clone(),
            guardrail_type: "pipeline_hitl",
            interaction_type: Some(data.interaction_type.clone()),
            message: data.message.clone(),
            node_name: Some(data.node_name.clone()),
            ..CardDisplay::default()
        };
        return parts(
            CardKind::HitlNode,
            &data.available_actions,
            display,
            &pending,
        );
    }
    if let Ok(binding) = pipeline_tool_event_binding(event, root_agent_name, thread_id) {
        let data = &binding.data;
        let mut pending = json!({
            "type": "hitl", "interrupt_id": binding.interrupt_id,
            "call_digest": binding.call_digest, "guardrail_type": "sensitive_tool",
            "node_name": data.node_name, "message": data.message,
            "available_actions": data.available_actions, "tool_call_id": data.tool_call_id,
            "tool_name": data.tool_name, "toolkit_name": data.toolkit_name,
            "toolkit_type": data.toolkit_type, "action_label": data.action_label,
            "tool_args": data.tool_args, "policy_message": data.policy_message,
            "definition_digest": data.definition_digest, "argument_digest": data.argument_digest,
        });
        // FU-268: the card's bytes (its payload digest) carry the approval
        // rule only when the stored pause recorded one, as the pause itself
        // does (`llm::with_policy_approval_rule`). A card an earlier Worker
        // raised is then raised again byte-identical after an upgrade.
        if let (Some(rule), Value::Object(object)) = (&data.approval_rule, &mut pending) {
            object.insert("approval_rule".to_owned(), rule.clone());
        }
        if let (Some(target), Value::Object(object)) = (&data.resolved_target, &mut pending) {
            object.insert("resolved_target".to_owned(), json!(target));
        }
        let display = CardDisplay {
            resolved_target: data.resolved_target.clone(),
            action_label: Some(data.action_label.clone()).filter(|label| !label.is_empty()),
            guardrail_type: "sensitive_tool",
            message: data.message.clone(),
            node_name: Some(data.node_name.clone()),
            argument_digest: Some(data.argument_digest.clone()),
            policy_message: Some(data.policy_message.clone()).filter(|text| !text.is_empty()),
            tool_args_json: Some(args_json(&data.tool_args)?),
            tool_call_id: Some(data.tool_call_id.clone()),
            tool_name: Some(data.tool_name.clone()),
            toolkit_name: Some(data.toolkit_name.clone()),
            toolkit_type: Some(data.toolkit_type.clone()),
            ..CardDisplay::default()
        };
        return parts(
            CardKind::ToolGuard,
            &data.available_actions,
            display,
            &pending,
        );
    }
    if let Ok(binding) = pipeline_clarifying_event_binding(event, root_agent_name, thread_id) {
        let data = &binding.data;
        let pending = json!({
            "type": "hitl", "interrupt_id": binding.interrupt_id,
            "call_digest": binding.call_digest, "guardrail_type": "clarifying_question",
            "node_name": data.node_name, "message": data.message, "questions": data.questions,
            "available_actions": data.available_actions, "tool_call_id": data.tool_call_id,
            "tool_name": data.tool_name, "tool_args": data.tool_args,
            "definition_digest": data.definition_digest, "argument_digest": data.argument_digest,
        });
        let display = CardDisplay {
            argument_digest: Some(data.argument_digest.clone()),
            guardrail_type: "clarifying_question",
            message: data.message.clone(),
            node_name: Some(data.node_name.clone()),
            tool_args_json: Some(args_json(&data.tool_args)?),
            tool_call_id: Some(data.tool_call_id.clone()),
            tool_name: Some(data.tool_name.clone()),
            ..CardDisplay::default()
        };
        return parts(
            CardKind::AskUser,
            &data.available_actions,
            display,
            &pending,
        );
    }
    if let Ok(binding) = pipeline_mcp_auth_event_binding(event, root_agent_name, thread_id) {
        let data = &binding.data;
        let pending = json!({
            "type": "hitl", "interrupt_id": binding.interrupt_id,
            "call_digest": binding.call_digest, "guardrail_type": "mcp_auth",
            "node_name": data.node_name, "message": data.message,
            "available_actions": data.available_actions, "tool_call_id": data.tool_call_id,
            "tool_name": data.tool_name, "toolkit_name": data.toolkit_name,
            "toolkit_type": data.toolkit_type, "tool_args": data.tool_args,
            "server_url": data.server_url, "definition_digest": data.definition_digest,
            "argument_digest": data.argument_digest,
        });
        let display = CardDisplay {
            guardrail_type: "mcp_auth",
            message: data.message.clone(),
            node_name: Some(data.node_name.clone()),
            server_url: Some(data.server_url.clone()).filter(|url| url.starts_with("https://")),
            tool_call_id: Some(data.tool_call_id.clone()),
            tool_name: Some(data.tool_name.clone()),
            toolkit_name: Some(data.toolkit_name.clone()),
            toolkit_type: Some(data.toolkit_type.clone()),
            // Only a pause that stored it (FU-250, the FU-268 rule): an
            // earlier pause re-raises its card byte-identical.
            toolkit_id: data.toolkit_id,
            ..CardDisplay::default()
        };
        return parts(
            CardKind::DelegatedAuth,
            &data.available_actions,
            display,
            &pending,
        );
    }
    if let Ok(binding) = pipeline_static_event_binding(event, root_agent_name, thread_id) {
        let pending = binding.public_proof(event)?;
        let display = CardDisplay {
            guardrail_type: "pipeline_static",
            message: STATIC_PAUSE_MESSAGE.to_owned(),
            node_name: Some(binding.metadata.node_name.clone()),
            ..CardDisplay::default()
        };
        return parts(
            CardKind::HitlNode,
            &["continue".to_owned()],
            display,
            &pending,
        );
    }
    let binding = pipeline_printer_event_binding(event, root_agent_name, thread_id)?;
    let pending = binding.public_proof(event)?;
    let (message, policy_message) =
        fanout_printer_display_parts(binding.output(), STATIC_PAUSE_MESSAGE);
    let display = CardDisplay {
        guardrail_type: "pipeline_static",
        message,
        node_name: Some(binding.node_name().to_owned()),
        policy_message,
        ..CardDisplay::default()
    };
    parts(
        CardKind::HitlNode,
        &["continue".to_owned()],
        display,
        &pending,
    )
}

/// Validate and bind an internal graph checkpoint for descendant Application
/// confirmations. The child confirmation events remain the only public cards.
pub(crate) fn pipeline_application_event_binding(
    event: &Event,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineApplicationHitlEventBinding, AgentEventProjectionError> {
    let payload = GraphInterruptPayload::from_event(event)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    pipeline_application_event_binding_from_payload(event, &payload, root_agent_name, thread_id)
}

/// Validate and bind one persisted static Printer interruption.
pub(crate) fn pipeline_printer_event_binding(
    event: &Event,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelinePrinterEventBinding, AgentEventProjectionError> {
    let payload = GraphInterruptPayload::from_event(event)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    pipeline_printer_event_binding_from_payload(event, &payload, root_agent_name, thread_id)
}

fn pipeline_printer_event_binding_from_payload(
    event: &Event,
    payload: &GraphInterruptPayload,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelinePrinterEventBinding, AgentEventProjectionError> {
    if payload.thread_id != thread_id || !valid_graph_checkpoint_identity(&payload.checkpoint_id) {
        return Err(AgentEventProjectionError::invalid_state());
    }
    if event
        .provider_metadata
        .contains_key(PRINTER_PAUSE_METADATA_KEY)
    {
        validate_graph_interrupt_event_with_metadata_count(event, root_agent_name, 2)?;
        let metadata = serde_json::from_str::<PrinterPauseMetadata>(
            event
                .provider_metadata
                .get(PRINTER_PAUSE_METADATA_KEY)
                .ok_or_else(AgentEventProjectionError::invalid_state)?,
        )
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
        if !metadata.validate()
            || payload.kind != "after"
            || payload.node.as_deref() != Some(metadata.node_name.as_str())
            || payload.message.is_some()
            || payload.data.is_some()
            || event
                .provider_metadata
                .keys()
                .any(|key| key != INTERRUPT_METADATA_KEY && key != PRINTER_PAUSE_METADATA_KEY)
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let content = event
            .content()
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
        let [Part::Text { text }] = content.parts.as_slice() else {
            return Err(AgentEventProjectionError::invalid_state());
        };
        validate_pipeline_hitl_message(text)?;
        if !elitea_agent_runtime::graph::printer::valid_printer_output(text) {
            return Err(AgentEventProjectionError::invalid_state());
        }
        return Ok(PipelinePrinterEventBinding {
            checkpoint_id: payload.checkpoint_id.clone(),
            output: text.clone(),
            metadata,
            nested_checkpoints: Vec::new(),
        });
    }
    validate_graph_interrupt_event(event, root_agent_name)?;
    if payload.kind != "dynamic" || payload.node.is_some() {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let (raw, nested_checkpoints) = pipeline_interrupt_data(payload, thread_id)?;
    if nested_checkpoints.is_empty() {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let child = serde_json::from_value::<ChildPrinterPauseData>(raw)
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
    if child.guardrail_type != PRINTER_CHILD_GUARDRAIL_TYPE || !child.metadata.validate() {
        return Err(AgentEventProjectionError::invalid_state());
    }
    validate_pipeline_hitl_message(&child.output)?;
    if !elitea_agent_runtime::graph::printer::valid_printer_output(&child.output) {
        return Err(AgentEventProjectionError::invalid_state());
    }
    validate_pipeline_interrupt_message(
        payload
            .message
            .as_deref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?,
        &format!("Interrupt after '{}'", child.metadata.node_name),
        &nested_checkpoints,
    )?;
    Ok(PipelinePrinterEventBinding {
        checkpoint_id: payload.checkpoint_id.clone(),
        output: child.output,
        metadata: child.metadata,
        nested_checkpoints,
    })
}

fn pipeline_hitl_event_binding_from_payload(
    event: &Event,
    payload: &GraphInterruptPayload,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineHitlEventBinding, AgentEventProjectionError> {
    validate_graph_interrupt_event(event, root_agent_name)?;
    if payload.kind != "dynamic"
        || payload.node.is_some()
        || payload.thread_id != thread_id
        || !valid_graph_checkpoint_identity(&payload.checkpoint_id)
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let message = payload
        .message
        .as_deref()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    validate_pipeline_interrupt_envelope_message(message)?;
    let (raw_data, nested_checkpoints) = pipeline_interrupt_data(payload, thread_id)?;
    let data = serde_json::from_value::<PipelineHitlData>(raw_data)
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
    validate_pipeline_interrupt_message(message, &data.message, &nested_checkpoints)?;
    data.validate(&data.message)?;
    let (interrupt_id, call_digest) = pipeline_hitl_identity(&event.invocation_id, payload, &data)?;
    Ok(PipelineHitlEventBinding {
        interrupt_id,
        call_digest,
        checkpoint_id: payload.checkpoint_id.clone(),
        nested_checkpoints,
        data,
    })
}

fn pipeline_tool_event_binding_from_payload(
    event: &Event,
    payload: &GraphInterruptPayload,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineToolHitlEventBinding, AgentEventProjectionError> {
    validate_graph_interrupt_event(event, root_agent_name)?;
    if payload.kind != "dynamic"
        || payload.node.is_some()
        || payload.thread_id != thread_id
        || !valid_graph_checkpoint_identity(&payload.checkpoint_id)
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let message = payload
        .message
        .as_deref()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    validate_pipeline_interrupt_envelope_message(message)?;
    let (raw_data, nested_checkpoints) = pipeline_interrupt_data(payload, thread_id)?;
    let data = serde_json::from_value::<PipelineToolHitlData>(raw_data)
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
    validate_pipeline_interrupt_message(message, &data.message, &nested_checkpoints)?;
    data.validate(&data.message)?;
    let (interrupt_id, call_digest) =
        pipeline_tool_hitl_identity(&event.invocation_id, payload, &data)?;
    Ok(PipelineToolHitlEventBinding {
        interrupt_id,
        call_digest,
        checkpoint_id: payload.checkpoint_id.clone(),
        nested_checkpoints,
        data,
    })
}

fn pipeline_clarifying_event_binding_from_payload(
    event: &Event,
    payload: &GraphInterruptPayload,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineClarifyingEventBinding, AgentEventProjectionError> {
    validate_graph_interrupt_event(event, root_agent_name)?;
    if payload.kind != "dynamic"
        || payload.node.is_some()
        || payload.thread_id != thread_id
        || !valid_graph_checkpoint_identity(&payload.checkpoint_id)
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let message = payload
        .message
        .as_deref()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    validate_pipeline_interrupt_envelope_message(message)?;
    let (raw_data, nested_checkpoints) = pipeline_interrupt_data(payload, thread_id)?;
    let data = serde_json::from_value::<PipelineClarifyingData>(raw_data)
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
    validate_pipeline_interrupt_message(message, &data.message, &nested_checkpoints)?;
    data.validate(&data.message)?;
    let (interrupt_id, call_digest) =
        pipeline_clarifying_identity(&event.invocation_id, payload, &data)?;
    Ok(PipelineClarifyingEventBinding {
        interrupt_id,
        call_digest,
        checkpoint_id: payload.checkpoint_id.clone(),
        nested_checkpoints,
        data,
    })
}

fn pipeline_mcp_auth_event_binding_from_payload(
    event: &Event,
    payload: &GraphInterruptPayload,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineMcpAuthEventBinding, AgentEventProjectionError> {
    validate_graph_interrupt_event(event, root_agent_name)?;
    if payload.kind != "dynamic"
        || payload.node.is_some()
        || payload.thread_id != thread_id
        || !valid_graph_checkpoint_identity(&payload.checkpoint_id)
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let message = payload
        .message
        .as_deref()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    validate_pipeline_interrupt_envelope_message(message)?;
    let (raw_data, nested_checkpoints) = pipeline_interrupt_data(payload, thread_id)?;
    let data = serde_json::from_value::<PipelineMcpAuthData>(raw_data)
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
    validate_pipeline_interrupt_message(message, &data.message, &nested_checkpoints)?;
    data.validate(&data.message)?;
    let (interrupt_id, call_digest) =
        pipeline_mcp_auth_identity(&event.invocation_id, payload, &data)?;
    Ok(PipelineMcpAuthEventBinding {
        interrupt_id,
        call_digest,
        checkpoint_id: payload.checkpoint_id.clone(),
        nested_checkpoints,
        data,
    })
}

fn pipeline_application_event_binding_from_payload(
    event: &Event,
    payload: &GraphInterruptPayload,
    root_agent_name: &str,
    thread_id: &str,
) -> Result<PipelineApplicationHitlEventBinding, AgentEventProjectionError> {
    validate_graph_interrupt_event(event, root_agent_name)?;
    if payload.kind != "dynamic"
        || payload.node.is_some()
        || payload.thread_id != thread_id
        || !valid_graph_checkpoint_identity(&payload.checkpoint_id)
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let message = payload
        .message
        .as_deref()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    validate_pipeline_interrupt_envelope_message(message)?;
    let (raw_data, nested_checkpoints) = pipeline_interrupt_data(payload, thread_id)?;
    let data = serde_json::from_value::<PipelineApplicationHitlData>(raw_data)
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
    validate_pipeline_interrupt_message(message, &data.message, &nested_checkpoints)?;
    data.validate(&data.message)?;
    Ok(PipelineApplicationHitlEventBinding {
        checkpoint_id: payload.checkpoint_id.clone(),
        nested_checkpoints,
        data,
    })
}

struct NestedPipelineInterruptProjection {
    event: Event,
    interrupt_id: String,
    call_digest: String,
    static_pause: bool,
    printer_pause: bool,
}

#[allow(clippy::too_many_lines)] // Keep event validation, original lineage, and browser projection in one ordered path.
fn nested_pipeline_interrupt_child_event(
    event: &Event,
    root_agent_name: &str,
    root_thread_id: Option<&str>,
) -> Result<Option<NestedPipelineInterruptProjection>, AgentEventProjectionError> {
    if !event.provider_metadata.contains_key(INTERRUPT_METADATA_KEY) {
        return Ok(None);
    }
    let Some(root_thread_id) = root_thread_id else {
        return Ok(None);
    };
    let payload = GraphInterruptPayload::from_event(event)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let Some(raw) = payload.data.as_ref() else {
        return Ok(None);
    };
    if raw.get("subgraph").is_none() {
        return Ok(None);
    }
    let nested = serde_json::from_value::<NestedPipelineInterruptData>(raw.clone())
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
    let Some(scope) = nested.event_scope.as_ref() else {
        return Ok(None);
    };
    validate_graph_interrupt_event(event, root_agent_name)?;
    scope
        .validate()
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
    let expected_thread = format!("{root_thread_id}/{}", nested.subgraph);
    let expected_message_prefix = format!("{}: ", nested.subgraph);
    let child_message = payload
        .message
        .as_deref()
        .and_then(|message| message.strip_prefix(&expected_message_prefix))
        .filter(|message| !message.is_empty())
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    if payload.kind != "dynamic"
        || payload.node.is_some()
        || payload.thread_id != root_thread_id
        || !valid_graph_checkpoint_identity(&payload.checkpoint_id)
        || !valid_pipeline_node_identity(&nested.subgraph)
        || nested.thread != expected_thread
        || !valid_graph_checkpoint_identity(&nested.checkpoint_id)
        || scope.checkpoint_thread_id() != nested.thread
        || pipeline_application_call_node(scope.parent_call_id()) != Some(nested.subgraph.as_str())
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let (raw_data, _) = pipeline_interrupt_data(&payload, root_thread_id)?;
    // FU-249: a fixed Parallel parked inside a saved child pipeline is the
    // run's park terminal, not a child pause: the root projects it.
    if raw_data.get("schema").and_then(Value::as_str) == Some(super::graph::FANOUT_PARKED_SCHEMA) {
        return Ok(None);
    }
    let guardrail_type = raw_data
        .get("guardrail_type")
        .and_then(Value::as_str)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let Some((interrupt_id, call_digest)) = nested_pipeline_interrupt_identity(
        event,
        &payload,
        root_agent_name,
        root_thread_id,
        guardrail_type,
    )?
    else {
        return Ok(None);
    };
    let static_pause = guardrail_type == "pipeline_static";
    let printer_pause = guardrail_type == PRINTER_CHILD_GUARDRAIL_TYPE;
    let leaf_static = if static_pause && nested.data.get("subgraph").is_none() {
        Some(
            serde_json::from_value::<StaticPauseMetadata>(nested.data.clone())
                .map_err(|_| AgentEventProjectionError::invalid_state())?,
        )
    } else {
        None
    };
    let leaf_printer = if printer_pause && nested.data.get("subgraph").is_none() {
        Some(
            serde_json::from_value::<ChildPrinterPauseData>(nested.data.clone())
                .map_err(|_| AgentEventProjectionError::invalid_state())?,
        )
    } else {
        None
    };
    let child_payload = if let Some(metadata) = &leaf_static {
        GraphInterruptPayload {
            kind: metadata.kind.clone(),
            node: Some(metadata.node_name.clone()),
            message: None,
            data: None,
            thread_id: nested.thread.clone(),
            checkpoint_id: nested.checkpoint_id.clone(),
        }
    } else if let Some(printer) = &leaf_printer {
        GraphInterruptPayload {
            kind: "after".to_owned(),
            node: Some(printer.metadata.node_name.clone()),
            message: None,
            data: None,
            thread_id: nested.thread.clone(),
            checkpoint_id: nested.checkpoint_id.clone(),
        }
    } else {
        GraphInterruptPayload {
            kind: payload.kind,
            node: None,
            message: Some(child_message.to_owned()),
            data: Some(nested.data),
            thread_id: nested.thread,
            checkpoint_id: nested.checkpoint_id,
        }
    };
    let mut child_event = event.clone();
    child_event.invocation_id = format!("pipeline-child:{}", scope.parent_call_id());
    scope.agent_name().clone_into(&mut child_event.author);
    child_event.branch.clear();
    child_event.provider_metadata.clear();
    child_event.provider_metadata.insert(
        INTERRUPT_METADATA_KEY.to_owned(),
        child_payload.to_metadata_value(),
    );
    if let Some(metadata) = leaf_static {
        child_event
            .set_content(adk_rust::Content::new("assistant").with_text(STATIC_PAUSE_MESSAGE));
        child_event.provider_metadata.insert(
            STATIC_PAUSE_METADATA_KEY.to_owned(),
            serde_json::to_string(&metadata)
                .map_err(|_| AgentEventProjectionError::invalid_state())?,
        );
    } else if let Some(printer) = leaf_printer {
        child_event.set_content(adk_rust::Content::new("assistant").with_text(printer.output));
        child_event.provider_metadata.insert(
            PRINTER_PAUSE_METADATA_KEY.to_owned(),
            serde_json::to_string(&printer.metadata)
                .map_err(|_| AgentEventProjectionError::invalid_state())?,
        );
    }
    child_event.provider_metadata.insert(
        DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
        event.invocation_id.clone(),
    );
    child_event.provider_metadata.insert(
        DESCENDANT_PARENT_CALL_KEY.to_owned(),
        scope.parent_call_id().to_owned(),
    );
    child_event.provider_metadata.insert(
        DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
        scope.checkpoint_thread_id().to_owned(),
    );
    Ok(Some(NestedPipelineInterruptProjection {
        event: child_event,
        interrupt_id,
        call_digest,
        static_pause,
        printer_pause,
    }))
}

fn nested_pipeline_interrupt_identity(
    event: &Event,
    payload: &GraphInterruptPayload,
    root_agent_name: &str,
    root_thread_id: &str,
    guardrail_type: &str,
) -> Result<Option<(String, String)>, AgentEventProjectionError> {
    let identity = match guardrail_type {
        "pipeline_static" => {
            pipeline_static_event_binding(event, root_agent_name, root_thread_id)?;
            let mut context = digest::Context::new(&digest::SHA256);
            context.update(b"elitea.pipeline-static-interrupt.v1\0");
            let encoded = canonical_json(
                payload
                    .data
                    .as_ref()
                    .ok_or_else(AgentEventProjectionError::invalid_state)?,
            )?;
            for field in [
                event.invocation_id.as_bytes(),
                payload.thread_id.as_bytes(),
                payload.checkpoint_id.as_bytes(),
                encoded.as_slice(),
            ] {
                context.update(&(field.len() as u64).to_be_bytes());
                context.update(field);
            }
            let hash = format!("sha256:{}", hex(context.finish().as_ref()));
            (format!("pipeline-static:{hash}"), hash)
        }
        PRINTER_CHILD_GUARDRAIL_TYPE => {
            pipeline_printer_event_binding_from_payload(
                event,
                payload,
                root_agent_name,
                root_thread_id,
            )?;
            let mut context = digest::Context::new(&digest::SHA256);
            context.update(b"elitea.pipeline-printer-interrupt.v1\0");
            let encoded = canonical_json(
                payload
                    .data
                    .as_ref()
                    .ok_or_else(AgentEventProjectionError::invalid_state)?,
            )?;
            for field in [
                event.invocation_id.as_bytes(),
                payload.thread_id.as_bytes(),
                payload.checkpoint_id.as_bytes(),
                encoded.as_slice(),
            ] {
                context.update(&(field.len() as u64).to_be_bytes());
                context.update(field);
            }
            let hash = format!("sha256:{}", hex(context.finish().as_ref()));
            (format!("pipeline-printer:{hash}"), hash)
        }
        "pipeline_hitl" => {
            let binding = pipeline_hitl_event_binding_from_payload(
                event,
                payload,
                root_agent_name,
                root_thread_id,
            )?;
            (binding.interrupt_id, binding.call_digest)
        }
        "sensitive_tool" => {
            let binding = pipeline_tool_event_binding_from_payload(
                event,
                payload,
                root_agent_name,
                root_thread_id,
            )?;
            (binding.interrupt_id, binding.call_digest)
        }
        "mcp_auth" => {
            let binding = pipeline_mcp_auth_event_binding_from_payload(
                event,
                payload,
                root_agent_name,
                root_thread_id,
            )?;
            (binding.interrupt_id, binding.call_digest)
        }
        ASK_USER_GUARDRAIL_TYPE => {
            let binding = pipeline_clarifying_event_binding_from_payload(
                event,
                payload,
                root_agent_name,
                root_thread_id,
            )?;
            (binding.interrupt_id, binding.call_digest)
        }
        _ => return Ok(None),
    };
    Ok(Some(identity))
}

fn pipeline_interrupt_data(
    payload: &GraphInterruptPayload,
    parent_thread_id: &str,
) -> Result<(Value, Vec<NestedPipelineCheckpoint>), AgentEventProjectionError> {
    let mut raw = payload
        .data
        .clone()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let mut expected_parent_thread = parent_thread_id.to_owned();
    let mut checkpoints = Vec::new();
    while raw.get("subgraph").is_some() {
        if checkpoints.len() == MAX_NESTED_PIPELINE_CHECKPOINTS {
            return Err(AgentEventProjectionError::unsupported());
        }
        let nested = serde_json::from_value::<NestedPipelineInterruptData>(raw)
            .map_err(|_| AgentEventProjectionError::invalid_state())?;
        let expected_thread = format!("{expected_parent_thread}/{}", nested.subgraph);
        if !valid_pipeline_node_identity(&nested.subgraph)
            || nested.thread != expected_thread
            || !valid_graph_checkpoint_identity(&nested.checkpoint_id)
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        if let Some(scope) = nested.event_scope.as_ref()
            && (scope.validate().is_err()
                || scope.checkpoint_thread_id() != nested.thread
                || pipeline_application_call_node(scope.parent_call_id())
                    != Some(nested.subgraph.as_str()))
        {
            return Err(AgentEventProjectionError::invalid_state());
        }
        expected_parent_thread.clone_from(&nested.thread);
        raw = nested.data;
        checkpoints.push(NestedPipelineCheckpoint {
            node_name: nested.subgraph,
            thread_id: nested.thread,
            checkpoint_id: nested.checkpoint_id,
        });
    }
    Ok((raw, checkpoints))
}

fn validate_pipeline_interrupt_message(
    outer_message: &str,
    inner_message: &str,
    nested: &[NestedPipelineCheckpoint],
) -> Result<(), AgentEventProjectionError> {
    let mut expected = inner_message.to_owned();
    for checkpoint in nested.iter().rev() {
        expected = format!("{}: {expected}", checkpoint.node_name);
    }
    if outer_message != expected {
        return Err(AgentEventProjectionError::invalid_state());
    }
    Ok(())
}

fn validate_graph_interrupt_event(
    event: &Event,
    root_agent_name: &str,
) -> Result<(), AgentEventProjectionError> {
    validate_graph_interrupt_event_with_metadata_count(event, root_agent_name, 1)
}

fn validate_graph_interrupt_event_with_metadata_count(
    event: &Event,
    root_agent_name: &str,
    metadata_count: usize,
) -> Result<(), AgentEventProjectionError> {
    if event.author != root_agent_name
        || (!event.branch.is_empty() && event.branch != APPLICATION_BRANCH_ROOT)
        || event.provider_metadata.len() != metadata_count
        || event.llm_response.partial
        || event.llm_response.turn_complete
        || event.llm_response.interrupted
        || event.llm_response.finish_reason.is_some()
        || event.llm_response.usage_metadata.is_some()
        || event.llm_response.citation_metadata.is_some()
        || event.llm_response.error_code.is_some()
        || event.llm_response.error_message.is_some()
        || event.llm_response.provider_metadata.is_some()
        || event.llm_response.interaction_id.is_some()
        || event.llm_request.is_some()
        || !event.tool_calls().is_empty()
        || !event.tool_results().is_empty()
        || !event.long_running_tool_ids.is_empty()
        || event.tool_progress_stream().is_some()
        || event.actions.transfer_to_agent.is_some()
        || event.actions.escalate
        || event.actions.tool_confirmation.is_some()
        || event.actions.tool_confirmation_decision.is_some()
        || event.actions.compaction.is_some()
        || event.actions.route.is_some()
        || !event.actions.artifact_delta.is_empty()
        || !event.actions.state_delta.is_empty()
        || event.actions.skip_summarization
    {
        return Err(AgentEventProjectionError::unsupported());
    }
    let content = event
        .content()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    if content.role != "assistant" || content.parts.len() != 1 {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let Part::Text { text } = &content.parts[0] else {
        return Err(AgentEventProjectionError::invalid_state());
    };
    if text.is_empty() || text.len() > MAX_PIPELINE_INTERRUPT_MESSAGE_BYTES + 32 {
        return Err(AgentEventProjectionError::invalid_state());
    }
    Ok(())
}

fn pipeline_hitl_identity(
    invocation_id: &str,
    payload: &GraphInterruptPayload,
    data: &PipelineHitlData,
) -> Result<(String, String), AgentEventProjectionError> {
    let canonical = canonical_json(
        payload
            .data
            .as_ref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?,
    )?;
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(PIPELINE_HITL_DIGEST_DOMAIN);
    for field in [
        invocation_id.as_bytes(),
        payload.thread_id.as_bytes(),
        payload.checkpoint_id.as_bytes(),
        data.node_name.as_bytes(),
        data.definition_digest.as_bytes(),
        canonical.as_slice(),
    ] {
        context.update(&(field.len() as u64).to_be_bytes());
        context.update(field);
    }
    let digest = context.finish();
    Ok((
        format!("hitl_g1:{}", URL_SAFE_NO_PAD.encode(digest.as_ref())),
        format!("sha256:{}", hex(digest.as_ref())),
    ))
}

fn pipeline_tool_hitl_identity(
    invocation_id: &str,
    payload: &GraphInterruptPayload,
    data: &PipelineToolHitlData,
) -> Result<(String, String), AgentEventProjectionError> {
    let canonical = canonical_json(
        payload
            .data
            .as_ref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?,
    )?;
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(PIPELINE_TOOL_HITL_DIGEST_DOMAIN);
    for field in [
        invocation_id.as_bytes(),
        payload.thread_id.as_bytes(),
        payload.checkpoint_id.as_bytes(),
        data.node_name.as_bytes(),
        data.definition_digest.as_bytes(),
        data.tool_call_id.as_bytes(),
        data.argument_digest.as_bytes(),
        canonical.as_slice(),
    ] {
        context.update(&(field.len() as u64).to_be_bytes());
        context.update(field);
    }
    let digest = context.finish();
    Ok((
        format!("hitl_gt1:{}", URL_SAFE_NO_PAD.encode(digest.as_ref())),
        format!("sha256:{}", hex(digest.as_ref())),
    ))
}

fn pipeline_mcp_auth_identity(
    invocation_id: &str,
    payload: &GraphInterruptPayload,
    data: &PipelineMcpAuthData,
) -> Result<(String, String), AgentEventProjectionError> {
    let canonical = canonical_json(
        payload
            .data
            .as_ref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?,
    )?;
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(PIPELINE_MCP_AUTH_DIGEST_DOMAIN);
    for field in [
        invocation_id.as_bytes(),
        payload.thread_id.as_bytes(),
        payload.checkpoint_id.as_bytes(),
        data.node_name.as_bytes(),
        data.definition_digest.as_bytes(),
        data.tool_call_id.as_bytes(),
        data.argument_digest.as_bytes(),
        canonical.as_slice(),
    ] {
        context.update(&(field.len() as u64).to_be_bytes());
        context.update(field);
    }
    let digest = context.finish();
    Ok((
        format!("mcp_auth_g1:{}", URL_SAFE_NO_PAD.encode(digest.as_ref())),
        format!("sha256:{}", hex(digest.as_ref())),
    ))
}

fn pipeline_clarifying_identity(
    invocation_id: &str,
    payload: &GraphInterruptPayload,
    data: &PipelineClarifyingData,
) -> Result<(String, String), AgentEventProjectionError> {
    let canonical = canonical_json(
        payload
            .data
            .as_ref()
            .ok_or_else(AgentEventProjectionError::invalid_state)?,
    )?;
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(PIPELINE_CLARIFYING_DIGEST_DOMAIN);
    for field in [
        invocation_id.as_bytes(),
        payload.thread_id.as_bytes(),
        payload.checkpoint_id.as_bytes(),
        data.node_name.as_bytes(),
        data.definition_digest.as_bytes(),
        data.tool_call_id.as_bytes(),
        data.argument_digest.as_bytes(),
        canonical.as_slice(),
    ] {
        context.update(&(field.len() as u64).to_be_bytes());
        context.update(field);
    }
    let digest = context.finish();
    Ok((
        format!("hitl_gq1:{}", URL_SAFE_NO_PAD.encode(digest.as_ref())),
        format!("sha256:{}", hex(digest.as_ref())),
    ))
}

fn valid_https_public_metadata_url(value: &str) -> bool {
    reqwest::Url::parse(value).is_ok_and(|url| {
        url.scheme() == "https"
            && url.host_str().is_some()
            && url.username().is_empty()
            && url.password().is_none()
            && url.fragment().is_none()
    })
}

fn same_origin(left: &str, right: &str) -> bool {
    let Ok(left) = reqwest::Url::parse(left) else {
        return false;
    };
    let Ok(right) = reqwest::Url::parse(right) else {
        return false;
    };
    left.scheme() == right.scheme()
        && left.host_str() == right.host_str()
        && left.port_or_known_default() == right.port_or_known_default()
}

fn validate_pipeline_hitl_message(value: &str) -> Result<(), AgentEventProjectionError> {
    if value.is_empty()
        || value.len() > MAX_PIPELINE_HITL_MESSAGE_BYTES
        || value.chars().any(|character| {
            character == '\0'
                || (character.is_control() && !matches!(character, '\n' | '\r' | '\t'))
        })
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    Ok(())
}

fn validate_pipeline_interrupt_envelope_message(
    value: &str,
) -> Result<(), AgentEventProjectionError> {
    if value.is_empty()
        || value.len() > MAX_PIPELINE_INTERRUPT_MESSAGE_BYTES
        || value.chars().any(|character| {
            character == '\0'
                || (character.is_control() && !matches!(character, '\n' | '\r' | '\t'))
        })
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    Ok(())
}

fn valid_pipeline_node_identity(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_PIPELINE_NODE_IDENTITY_BYTES
        && value
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'-' | b'.' | b':'))
}

fn valid_pipeline_state_key(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 256
        && !value
            .bytes()
            .any(|byte| matches!(byte, b'\0' | b'\r' | b'\n'))
}

fn valid_graph_checkpoint_identity(value: &str) -> bool {
    !value.is_empty() && value.len() <= 512 && !value.chars().any(char::is_control)
}

/// The card schema's `display.argument_digest`: `sha256:` and 64 lower-case
/// hex digits.
fn card_argument_digest(value: &str) -> bool {
    value.len() == 71
        && value.starts_with("sha256:")
        && value[7..]
            .bytes()
            .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
}

fn valid_sha256_label(value: &str) -> bool {
    value.len() == 71
        && value.starts_with("sha256:")
        && value[7..].bytes().all(|byte| byte.is_ascii_hexdigit())
}

/// The approval ledger's argument digest of a root pause (ADR-0041 decision
/// 5): `sha256:` and the SHA-256 of the canonical JSON (object keys sorted,
/// no insignificant space) of the arguments the tool would run with, before
/// `mask_sensitive_arguments`. Main records it as the pause's
/// `argument_digest`; a pause without it (an earlier worker) records none.
pub(crate) fn unmasked_argument_digest(
    arguments: &Value,
) -> Result<String, AgentEventProjectionError> {
    let canonical = canonical_json(arguments)?;
    Ok(format!(
        "sha256:{}",
        hex(digest::digest(&digest::SHA256, &canonical).as_ref())
    ))
}

fn canonical_json(value: &Value) -> Result<Vec<u8>, AgentEventProjectionError> {
    serde_json::to_vec(&canonical_value(value, 0)?)
        .map_err(|_| AgentEventProjectionError::invalid_state())
}

fn canonical_value(value: &Value, depth: usize) -> Result<Value, AgentEventProjectionError> {
    if depth > 64 {
        return Err(AgentEventProjectionError {
            code: AgentEventProjectionErrorCode::ResourceExhausted,
            protocol: None,
        });
    }
    match value {
        Value::Array(values) => values
            .iter()
            .map(|value| canonical_value(value, depth + 1))
            .collect::<Result<Vec<_>, _>>()
            .map(Value::Array),
        Value::Object(values) => {
            let mut keys = values.keys().collect::<Vec<_>>();
            keys.sort_unstable();
            let mut object = serde_json::Map::with_capacity(values.len());
            for key in keys {
                let value = values
                    .get(key)
                    .ok_or_else(AgentEventProjectionError::invalid_state)?;
                object.insert(key.clone(), canonical_value(value, depth + 1)?);
            }
            Ok(Value::Object(object))
        }
        value => Ok(value.clone()),
    }
}

pub(crate) fn mask_sensitive_arguments(
    value: &Value,
    depth: usize,
) -> Result<Value, AgentEventProjectionError> {
    if depth > 64 {
        return Err(AgentEventProjectionError {
            code: AgentEventProjectionErrorCode::ResourceExhausted,
            protocol: None,
        });
    }
    match value {
        Value::Array(values) => values
            .iter()
            .map(|value| mask_sensitive_arguments(value, depth + 1))
            .collect::<Result<Vec<_>, _>>()
            .map(Value::Array),
        Value::Object(values) => {
            let mut masked = serde_json::Map::with_capacity(values.len());
            for (key, value) in values {
                let value = if sensitive_argument_key(key) {
                    Value::String("***".to_owned())
                } else {
                    mask_sensitive_arguments(value, depth + 1)?
                };
                masked.insert(key.clone(), value);
            }
            Ok(Value::Object(masked))
        }
        value => Ok(value.clone()),
    }
}

fn sensitive_argument_key(key: &str) -> bool {
    let normalized = key
        .chars()
        .filter(char::is_ascii_alphanumeric)
        .flat_map(char::to_lowercase)
        .collect::<String>();
    [
        "password",
        "passwd",
        "token",
        "secret",
        "apikey",
        "authorization",
        "credential",
        "cookie",
        "privatekey",
        "accesskey",
    ]
    .iter()
    .any(|needle| normalized.contains(needle))
}

fn hex(bytes: &[u8]) -> String {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";
    let mut output = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        output.push(char::from(DIGITS[usize::from(byte >> 4)]));
        output.push(char::from(DIGITS[usize::from(byte & 0x0f)]));
    }
    output
}

fn ordinary_model_event(
    event: &Event,
    allow_function_calls: bool,
) -> Result<Option<OrdinaryModelEvent>, AgentEventProjectionError> {
    let Some(content) = event.content() else {
        let closes_turn =
            event.llm_response.turn_complete || event.llm_response.finish_reason.is_some();
        if !closes_turn {
            return Ok(None);
        }
        if !event.actions.state_delta.is_empty() || event.actions.skip_summarization {
            return Err(AgentEventProjectionError::unsupported());
        }
        let output_limited = output_limited(event)?;
        return Ok(Some(OrdinaryModelEvent {
            content: String::new(),
            thinking: String::new(),
            aggregate: false,
            closes_turn: true,
            output_limited,
            timestamp: event
                .timestamp
                .to_rfc3339_opts(SecondsFormat::AutoSi, false),
        }));
    };
    if content.role != "model" && content.role != "assistant" {
        return Err(AgentEventProjectionError::unsupported());
    }
    if !bounded_logical_parts(&content.parts) {
        return Err(AgentEventProjectionError {
            code: AgentEventProjectionErrorCode::ResourceExhausted,
            protocol: None,
        });
    }
    let (content, thinking) = ordinary_text_parts(content.parts.as_slice(), allow_function_calls)?;
    let closes_turn = event.llm_response.turn_complete || !event.llm_response.partial;
    let output_limited = if closes_turn {
        output_limited(event)?
    } else {
        false
    };
    Ok(Some(OrdinaryModelEvent {
        content,
        thinking,
        aggregate: !event.llm_response.partial,
        closes_turn,
        output_limited,
        timestamp: event
            .timestamp
            .to_rfc3339_opts(SecondsFormat::AutoSi, false),
    }))
}

fn bounded_logical_parts(parts: &[Part]) -> bool {
    // ADK's non-streaming result keeps one text/thinking part per provider
    // delta. Count adjacent fragments as one logical block, without modifying
    // durable content or signatures. Also bound empty-fragment scanning.
    if parts.len() > MAX_CURRENT_NODE_EVENT_JSON_BYTES {
        return false;
    }
    let adjacent_fragments = parts
        .windows(2)
        .filter(|pair| {
            matches!(
                pair,
                [Part::Text { .. }, Part::Text { .. }]
                    | [Part::Thinking { .. }, Part::Thinking { .. }]
            )
        })
        .count();
    parts.len() - adjacent_fragments <= MAX_ADK_PARTS_PER_EVENT
}

fn output_limited(event: &Event) -> Result<bool, AgentEventProjectionError> {
    match event.llm_response.finish_reason {
        None | Some(FinishReason::Stop) => Ok(false),
        Some(FinishReason::MaxTokens) => Ok(true),
        _ => Err(AgentEventProjectionError::unsupported()),
    }
}

fn ordinary_text_parts(
    parts: &[Part],
    allow_function_calls: bool,
) -> Result<(String, String), AgentEventProjectionError> {
    let mut content = String::new();
    let mut thinking = String::new();
    for part in parts {
        match part {
            Part::Text { text } => extend_bounded(&mut content, text)?,
            Part::Thinking {
                thinking: value, ..
            } => extend_bounded(&mut thinking, value)?,
            Part::FunctionCall { .. } if allow_function_calls => {}
            Part::InlineData { .. }
            | Part::FileData { .. }
            | Part::FunctionCall { .. }
            | Part::FunctionResponse { .. }
            | Part::ServerToolCall { .. }
            | Part::ServerToolResponse { .. }
            | Part::EmbeddedResource { .. } => {
                return Err(AgentEventProjectionError::unsupported());
            }
        }
    }
    Ok((content, thinking))
}

fn replace_nested_interrupt_identity(
    batch: ProjectedAgentEventBatch,
    interrupt_id: &str,
    call_digest: &str,
) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
    if !valid_tool_identity(interrupt_id) || !valid_sha256_label(call_digest) {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let mut events: Vec<NodeEventV1> = batch.into_iter().collect();
    // The child's batch is its interrupt card, optionally preceded by the
    // `agent_tool_paused` frame (and its `partial_message`) that ends the
    // call the card pauses. Both name the child's local interrupt id, so the
    // paused frames are rewritten to the same public id as the card.
    let mut interrupt = events
        .pop()
        .filter(|event| event.r#type == "agent_hitl_interrupt")
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let paused_frames = match events.as_slice() {
        [] => false,
        [paused, partial]
            if paused.r#type == TOOL_PAUSED_EVENT && partial.r#type == "partial_message" =>
        {
            true
        }
        _ => return Err(AgentEventProjectionError::invalid_state()),
    };
    let mut metadata: Value = serde_json::from_slice(&interrupt.response_metadata)
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
    let object = metadata
        .as_object_mut()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let direct = object
        .get_mut("hitl_interrupt")
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let direct_identity = replace_pending_interrupt_identity(direct, interrupt_id, call_digest)?;
    let pending = object
        .get_mut("hitl_interrupts")
        .and_then(Value::as_array_mut)
        .filter(|pending| pending.len() == 1)
        .and_then(|pending| pending.first_mut())
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let list_identity = replace_pending_interrupt_identity(pending, interrupt_id, call_digest)?;
    if direct_identity != list_identity {
        return Err(AgentEventProjectionError::invalid_state());
    }
    interrupt.response_metadata =
        serde_json::to_vec(&metadata).map_err(|_| AgentEventProjectionError::invalid_state())?;
    encode_current_node_event_json(&interrupt).map_err(AgentEventProjectionError::output)?;

    let mut replaced = ProjectedAgentEventBatch::new();
    if paused_frames {
        let previous = direct_identity.0.as_str();
        let mut call_id = None;
        for mut event in events {
            let mut metadata: Value = serde_json::from_slice(&event.response_metadata)
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            let entry = if event.r#type == TOOL_PAUSED_EVENT {
                call_id = metadata
                    .get("tool_run_id")
                    .and_then(Value::as_str)
                    .map(str::to_owned);
                Some(&mut metadata)
            } else {
                call_id.as_deref().and_then(|id| {
                    metadata
                        .get_mut("tool_calls")
                        .and_then(Value::as_object_mut)
                        .filter(|calls| calls.len() == 1)
                        .and_then(|calls| calls.get_mut(id))
                })
            }
            .and_then(|entry| entry.get_mut("pause"))
            .and_then(|pause| pause.get_mut("interrupt_id"))
            .filter(|id| id.as_str() == Some(previous))
            .ok_or_else(AgentEventProjectionError::invalid_state)?;
            *entry = Value::String(interrupt_id.to_owned());
            event.response_metadata = serde_json::to_vec(&metadata)
                .map_err(|_| AgentEventProjectionError::invalid_state())?;
            encode_current_node_event_json(&event).map_err(AgentEventProjectionError::output)?;
            replaced.push(event)?;
        }
    }
    replaced.push(interrupt)?;
    Ok(replaced)
}

fn replace_pending_interrupt_identity(
    pending: &mut Value,
    interrupt_id: &str,
    call_digest: &str,
) -> Result<(String, String), AgentEventProjectionError> {
    let object = pending
        .as_object_mut()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let previous_interrupt_id = object
        .get("interrupt_id")
        .and_then(Value::as_str)
        .filter(|value| valid_tool_identity(value))
        .ok_or_else(AgentEventProjectionError::invalid_state)?
        .to_owned();
    let previous_call_digest = object
        .get("call_digest")
        .and_then(Value::as_str)
        .filter(|value| valid_sha256_label(value))
        .ok_or_else(AgentEventProjectionError::invalid_state)?
        .to_owned();
    object.insert(
        "interrupt_id".to_owned(),
        Value::String(interrupt_id.to_owned()),
    );
    object.insert(
        "call_digest".to_owned(),
        Value::String(call_digest.to_owned()),
    );
    Ok((previous_interrupt_id, previous_call_digest))
}

pub(super) fn valid_fanout_parked_v1(parked: &Value) -> bool {
    parked.as_object().is_some_and(|object| {
        object.len() == 3
            && object
                .get("schema")
                .and_then(Value::as_str)
                .is_some_and(|schema| schema == super::graph::FANOUT_PARKED_SCHEMA)
            && object
                .get("decision_revision_seen")
                .is_some_and(Value::is_u64)
            && object
                .get("pending")
                .and_then(Value::as_array)
                .is_some_and(|pending| {
                    (1..=elitea_agent_runtime::graph::fanout_budget::MAX_OPEN_INTERRUPTS)
                        .contains(&pending.len())
                        && pending.iter().all(|entry| {
                            entry.as_object().is_some_and(|entry| {
                                entry.len() == 2
                                    && entry
                                        .get("interrupt_key")
                                        .and_then(Value::as_str)
                                        .is_some_and(|key| key.len() == 64)
                                    && entry
                                        .get("interrupt_id")
                                        .and_then(Value::as_str)
                                        .is_some_and(|id| !id.is_empty() && id.len() <= 512)
                            })
                        })
                })
    })
}

pub(super) fn overlay_batch_hierarchy(
    batch: ProjectedAgentEventBatch,
    prefix: &[AgentPathTier],
) -> Result<ProjectedAgentEventBatch, AgentEventProjectionError> {
    let mut overlaid = ProjectedAgentEventBatch::new();
    for mut event in batch {
        overlay_event_hierarchy(&mut event, prefix)?;
        overlaid.push(event)?;
    }
    Ok(overlaid)
}

fn overlay_event_hierarchy(
    event: &mut NodeEventV1,
    prefix: &[AgentPathTier],
) -> Result<(), AgentEventProjectionError> {
    if prefix.is_empty() || prefix.len() > MAX_AGENT_PATH_TIERS {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let mut metadata: Value = serde_json::from_slice(&event.response_metadata)
        .map_err(|_| AgentEventProjectionError::invalid_state())?;
    overlay_hierarchy_value(&mut metadata, prefix, 0)?;
    bound_overlaid_pipeline_state_metadata(&mut metadata)?;
    event.response_metadata =
        serde_json::to_vec(&metadata).map_err(|_| AgentEventProjectionError::invalid_state())?;
    encode_current_node_event_json(event).map_err(AgentEventProjectionError::output)?;
    Ok(())
}

fn bound_overlaid_pipeline_state_metadata(
    root: &mut Value,
) -> Result<(), AgentEventProjectionError> {
    const MAX_OVERLAY_TOOL_METADATA_BYTES: usize = 2048;
    let raw_state = root
        .get("metadata")
        .and_then(|md| md.get("pipeline_state_v1"))
        .or_else(|| {
            root.get("tool_meta")
                .and_then(|tm| tm.get("metadata"))
                .and_then(|md| md.get("pipeline_state_v1"))
        });
    let Some(raw_state) = raw_state else {
        return Ok(());
    };
    let mut state: super::graph::pipeline_node_trace::PipelineStateV1 =
        serde_json::from_value(raw_state.clone())
            .map_err(|_| AgentEventProjectionError::invalid_state())?;
    loop {
        if overlaid_pipeline_state_meta_fits(root, MAX_OVERLAY_TOOL_METADATA_BYTES)? {
            return Ok(());
        }
        if !state.shrink_step() {
            return Err(AgentEventProjectionError::invalid_state());
        }
        let encoded_state =
            serde_json::to_value(&state).map_err(|_| AgentEventProjectionError::invalid_state())?;
        set_overlaid_pipeline_state_value(root, &encoded_state);
    }
}

fn overlaid_pipeline_state_meta_fits(
    root: &Value,
    limit: usize,
) -> Result<bool, AgentEventProjectionError> {
    for md in [
        root.get("metadata"),
        root.get("tool_meta").and_then(|tm| tm.get("metadata")),
    ]
    .into_iter()
    .flatten()
    {
        if md.get("pipeline_state_v1").is_none() {
            continue;
        }
        let encoded =
            serde_json::to_vec(md).map_err(|_| AgentEventProjectionError::invalid_state())?;
        if encoded.len() > limit {
            return Ok(false);
        }
    }
    Ok(true)
}

fn set_overlaid_pipeline_state_value(root: &mut Value, value: &Value) {
    if let Some(md) = root.get_mut("metadata").and_then(Value::as_object_mut)
        && md.contains_key("pipeline_state_v1")
    {
        md.insert("pipeline_state_v1".to_owned(), value.clone());
    }
    if let Some(md) = root
        .get_mut("tool_meta")
        .and_then(|tm| tm.get_mut("metadata"))
        .and_then(Value::as_object_mut)
        && md.contains_key("pipeline_state_v1")
    {
        md.insert("pipeline_state_v1".to_owned(), value.clone());
    }
}

fn overlay_hierarchy_value(
    value: &mut Value,
    prefix: &[AgentPathTier],
    depth: usize,
) -> Result<(), AgentEventProjectionError> {
    if depth > 4 {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let Value::Object(object) = value else {
        return Ok(());
    };
    overlay_hierarchy_object(object, prefix)?;
    for key in [
        "metadata",
        "tool_meta",
        "hitl_interrupt",
        "message",
        "interrupt_card_v1",
        "fanout_member_status_v1",
    ] {
        if let Some(child) = object.get_mut(key) {
            overlay_hierarchy_value(child, prefix, depth + 1)?;
        }
    }
    for key in ["thinking_steps", "hitl_interrupts"] {
        if let Some(Value::Array(children)) = object.get_mut(key) {
            for child in children {
                overlay_hierarchy_value(child, prefix, depth + 1)?;
            }
        }
    }
    if let Some(Value::Object(tool_calls)) = object.get_mut("tool_calls") {
        for child in tool_calls.values_mut() {
            overlay_hierarchy_value(child, prefix, depth + 1)?;
        }
    }
    Ok(())
}

fn overlay_hierarchy_object(
    object: &mut serde_json::Map<String, Value>,
    prefix: &[AgentPathTier],
) -> Result<(), AgentEventProjectionError> {
    let mut path = prefix.to_vec();
    if let Some(existing) = object.get("parent_agent_path") {
        let Value::Array(existing) = existing else {
            return Err(AgentEventProjectionError::invalid_state());
        };
        for tier in existing {
            path.push(parse_agent_path_tier(tier)?);
        }
    }
    if path.len() > MAX_AGENT_PATH_TIERS {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let owner = path
        .last()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    object.insert(
        "parent_agent_path".to_owned(),
        Value::Array(path.iter().map(agent_path_tier_value).collect()),
    );
    insert_or_validate_hierarchy_string(object, "parent_agent_name", &owner.name, false)?;
    insert_or_validate_hierarchy_string(object, "parent_agent_call_id", &owner.call_id, true)?;
    Ok(())
}

fn insert_or_validate_hierarchy_string(
    object: &mut serde_json::Map<String, Value>,
    key: &str,
    fallback: &str,
    tool_identity: bool,
) -> Result<(), AgentEventProjectionError> {
    match object.get(key) {
        None | Some(Value::Null) => {
            object.insert(key.to_owned(), Value::String(fallback.to_owned()));
        }
        Some(Value::String(value))
            if if tool_identity {
                valid_tool_identity(value)
            } else {
                !value.is_empty()
                    && value.len() <= MAX_CONTEXT_TEXT_BYTES
                    && !value.chars().any(char::is_control)
            } => {}
        Some(_) => return Err(AgentEventProjectionError::invalid_state()),
    }
    Ok(())
}

fn parse_agent_path_tier(value: &Value) -> Result<AgentPathTier, AgentEventProjectionError> {
    let object = value
        .as_object()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let name = object
        .get("name")
        .and_then(Value::as_str)
        .filter(|value| {
            !value.is_empty()
                && value.len() <= MAX_CONTEXT_TEXT_BYTES
                && !value.chars().any(char::is_control)
        })
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let call_id = object
        .get("call_id")
        .and_then(Value::as_str)
        .filter(|value| valid_tool_identity(value))
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let sibling_ordinal = object
        .get("sibling_ordinal")
        .filter(|value| !value.is_null())
        .map(|value| {
            value
                .as_u64()
                .and_then(|value| usize::try_from(value).ok())
                .filter(|value| *value > 0 && *value <= sibling_ordinal_bound(call_id))
                .ok_or_else(AgentEventProjectionError::invalid_state)
        })
        .transpose()?;
    Ok(AgentPathTier {
        name: name.to_owned(),
        call_id: call_id.to_owned(),
        sibling_ordinal,
    })
}

/// The member tier a Parallel member's own call carries
/// (`{"call": fo1_…, "ordinal": n}`); `None` for any other call, including a
/// Map item's ("1").
fn fanout_member_tier(event: &Event) -> Result<Option<(String, usize)>, AgentEventProjectionError> {
    let Some(raw) = event.provider_metadata.get(FANOUT_MEMBER_CALL_KEY) else {
        return Ok(None);
    };
    if raw == "1" {
        return Ok(None);
    }
    let value: Value =
        serde_json::from_str(raw).map_err(|_| AgentEventProjectionError::invalid_state())?;
    let call_id = value["call"]
        .as_str()
        .filter(|call| sibling_ordinal_bound(call) == MAX_FANOUT_MEMBER_ORDINAL)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let ordinal = value["ordinal"]
        .as_u64()
        .and_then(|ordinal| usize::try_from(ordinal).ok())
        .filter(|ordinal| (1..=MAX_FANOUT_MEMBER_ORDINAL).contains(ordinal))
        .filter(|_| value.as_object().is_some_and(|object| object.len() == 2))
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    Ok(Some((call_id.to_owned(), ordinal)))
}

/// The member tier an inline LLM branch's event carries (PM-5); `None` for
/// any other event.
fn inline_member_tier(event: &Event) -> Result<Option<AgentPathTier>, AgentEventProjectionError> {
    let Some(raw) = event.provider_metadata.get(FANOUT_INLINE_MEMBER_KEY) else {
        return Ok(None);
    };
    let value: Value =
        serde_json::from_str(raw).map_err(|_| AgentEventProjectionError::invalid_state())?;
    let call_id = value["call"]
        .as_str()
        .filter(|call| sibling_ordinal_bound(call) == MAX_FANOUT_MEMBER_ORDINAL)
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let ordinal = value["ordinal"]
        .as_u64()
        .and_then(|ordinal| usize::try_from(ordinal).ok())
        .filter(|ordinal| (1..=MAX_FANOUT_MEMBER_ORDINAL).contains(ordinal))
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let name = value["name"]
        .as_str()
        .filter(|name| elitea_agent_runtime::graph::yaml::valid_graph_id(name))
        .filter(|_| value.as_object().is_some_and(|object| object.len() == 3))
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    Ok(Some(AgentPathTier {
        name: name.to_owned(),
        call_id: call_id.to_owned(),
        sibling_ordinal: Some(ordinal),
    }))
}

/// A fan-out member tier is named by its `fo1_` member call id (contract
/// §3.3: `"fo1_" + lowercase_hex(SHA-256(…))`); only it reaches ordinal 64.
fn sibling_ordinal_bound(call_id: &str) -> usize {
    let member = call_id.strip_prefix("fo1_").is_some_and(|digest| {
        digest.len() == 64
            && digest
                .bytes()
                .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
    });
    if member {
        MAX_FANOUT_MEMBER_ORDINAL
    } else {
        MAX_TOOL_CALLS_PER_MODEL_TURN
    }
}

fn agent_path_tier_value(tier: &AgentPathTier) -> Value {
    let mut value = json!({
        "name": tier.name,
        "call_id": tier.call_id,
    });
    if let Some(sibling_ordinal) = tier.sibling_ordinal {
        value["sibling_ordinal"] = json!(sibling_ordinal);
    }
    value
}

/// `value` with every string longer than `cap` bytes cut at a character
/// boundary and marked with a trailing ellipsis; structure and keys are kept.
fn truncate_string_leaves(value: &Value, cap: usize) -> Value {
    match value {
        Value::String(text) if text.len() > cap => {
            let mut end = cap;
            while !text.is_char_boundary(end) {
                end -= 1;
            }
            Value::String(format!("{}\u{2026}", &text[..end]))
        }
        Value::Array(values) => Value::Array(
            values
                .iter()
                .map(|value| truncate_string_leaves(value, cap))
                .collect(),
        ),
        Value::Object(values) => Value::Object(
            values
                .iter()
                .map(|(key, value)| (key.clone(), truncate_string_leaves(value, cap)))
                .collect(),
        ),
        value => value.clone(),
    }
}

fn tool_entry(
    id: &str,
    active: &ActiveToolCall,
    timestamp_finish: Option<&str>,
    finish_reason: Option<&str>,
    output: Option<&str>,
    error: Option<&str>,
) -> Value {
    let shown = active.display_name.as_deref().unwrap_or(&active.name);
    let mut entry = json!({
        "tool_name": shown,
        "tool_run_id": id,
        "run_id": id,
        "tool_meta": {"name": shown, "metadata": {}},
        "tool_inputs": active.public_arguments,
        "metadata": {},
        "timestamp_start": active.timestamp_start,
        "timestamp_finish": timestamp_finish,
        "finish_reason": finish_reason,
        "tool_output": output,
        "error": error,
    });
    if let Some(application) = active.application.as_ref() {
        // A Parallel member's call is keyed by its member tier, like its frames.
        let (call_id, sibling_ordinal) = match &active.member_tier {
            Some((call_id, ordinal)) => (call_id.as_str(), Some(*ordinal)),
            None => (id, active.sibling_ordinal),
        };
        let metadata = json!({
            "original_name": application.display_name,
            "display_name": application.display_name,
            "agent_type": application.agent_type,
            "toolkit_type": application.toolkit_type(),
            "parent_agent_call_id": call_id,
            "parent_agent_path": [],
            "sibling_ordinal": sibling_ordinal,
        });
        let Value::Object(object) = &mut entry else {
            return entry;
        };
        object.insert("metadata".to_owned(), metadata.clone());
        object.insert("parent_agent_call_id".to_owned(), json!(call_id));
        object.insert("parent_agent_path".to_owned(), json!([]));
        object.insert("sibling_ordinal".to_owned(), json!(sibling_ordinal));
        object.insert(
            "tool_meta".to_owned(),
            json!({
                "name": active.name,
                "display_name": application.display_name,
                "metadata": metadata,
            }),
        );
    } else if let Some(node_name) = active.pipeline_node_name.as_deref() {
        let mut metadata = json!({
            "langgraph_node": node_name,
            "original_name": node_name,
        });
        if let Some(toolkit) = active.toolkit.as_ref() {
            toolkit.insert_into(&mut metadata);
        }
        let Value::Object(object) = &mut entry else {
            return entry;
        };
        object.insert("metadata".to_owned(), metadata.clone());
        object.insert(
            "tool_meta".to_owned(),
            json!({
                "name": shown,
                "metadata": metadata,
            }),
        );
    } else if let Some(toolkit) = active.toolkit.as_ref() {
        // A plain toolkit tool (configured or MCP). Main reads these keys into
        // the tool-call record that the Analytics Tools tab groups by.
        let mut metadata = json!({});
        toolkit.insert_into(&mut metadata);
        let Value::Object(object) = &mut entry else {
            return entry;
        };
        object.insert("metadata".to_owned(), metadata.clone());
        object.insert(
            "tool_meta".to_owned(),
            json!({
                "name": shown,
                "metadata": metadata,
            }),
        );
    }
    entry
}

/// The name a person reads on the card of a refused `call_tool` or of a
/// `read_tools` call: the tool that was asked for when the call names one, and
/// plain words otherwise.
pub(super) fn deferral_card_name(
    name: &str,
    arguments: &Value,
    in_request: &dyn Fn(&str) -> bool,
) -> Option<String> {
    use elitea_agent_runtime::tool_deferral::{CALL_TOOL, READ_TOOLS};
    if name == READ_TOOLS {
        return Some("Read tool definitions".to_owned());
    }
    if name != CALL_TOOL {
        return None;
    }
    Some(match arguments.get("name").and_then(Value::as_str) {
        Some(asked)
            if valid_tool_identity(asked)
                && asked.len() <= MAX_CONTEXT_TEXT_BYTES
                && in_request(asked) =>
        {
            asked.to_owned()
        }
        _ => "A tool that does not exist".to_owned(),
    })
}

/// Whether the call is one of the two tools of ADR-0073.
fn is_deferral_carrier(name: &str) -> bool {
    use elitea_agent_runtime::tool_deferral::{CALL_TOOL, READ_TOOLS};
    name == CALL_TOOL || name == READ_TOOLS
}

/// The arguments a card shows for a `call_tool` call: the tool's own.
pub(super) fn deferral_card_arguments(name: &str, shown: Value) -> Value {
    if name != elitea_agent_runtime::tool_deferral::CALL_TOOL {
        return shown;
    }
    match shown.get("arguments") {
        Some(inner) if inner.is_object() => inner.clone(),
        _ => shown,
    }
}

fn valid_tool_identity(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_ADK_EVENT_ID_BYTES
        && !value.chars().any(char::is_control)
}

fn valid_descendant_thread(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= MAX_DESCENDANT_THREAD_BYTES
        && !value.chars().any(char::is_control)
}

/// The checkpoint thread a pipeline descendant's own graph pauses on.
///
/// Two parents can own a pipeline child, and the thread is derived — never
/// taken on the child's word — in both:
///
/// * a PIPELINE parent reaches it through an `agent` node, so the call id is
///   `pipeline:<node>:<step>` and the thread is the parent graph's own thread
///   namespaced by that node (ADK `SubgraphNode` semantics);
/// * an ORDINARY parent (#973) has no graph and no graph thread, so the thread
///   is the CONVERSATION thread the run gave the writer (the chat thread at an
///   ordinary root, the pipeline's session at a pipeline root: FU-342)
///   namespaced by the model's function-call id.
///   That id is stable across the pause because the parent's resume replays
///   the identical call, which is what lets the pause be re-entered at all.
fn descendant_checkpoint_thread(
    event: &Event,
    application: &ApplicationToolPresentation,
    parent_thread_id: Option<&str>,
    conversation_thread_id: &str,
    parent_call_id: &str,
) -> Result<Option<String>, AgentEventProjectionError> {
    let marker = event
        .provider_metadata
        .get(DESCENDANT_CHECKPOINT_THREAD_KEY);
    if application.agent_type != "pipeline" {
        return if marker.is_none() {
            Ok(None)
        } else {
            Err(AgentEventProjectionError::invalid_state())
        };
    }
    let checkpoint_thread_id = marker
        .filter(|value| valid_descendant_thread(value))
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let member_thread = event
        .provider_metadata
        .get(FANOUT_MEMBER_THREAD_KEY)
        .map(|raw| {
            serde_json::from_str::<Value>(raw)
                .ok()
                .filter(|value| {
                    value.as_object().is_some_and(|object| object.len() == 2)
                        && value["call"].as_str() == Some(parent_call_id)
                })
                .and_then(|value| value["thread"].as_str().map(str::to_owned))
                .filter(|thread| valid_descendant_thread(thread))
                .ok_or_else(AgentEventProjectionError::invalid_state)
        })
        .transpose()?;
    let expected = match member_thread.as_deref().or(parent_thread_id) {
        Some(parent_thread_id) => {
            let node_name = pipeline_application_call_node(parent_call_id)
                .ok_or_else(AgentEventProjectionError::invalid_state)?;
            format!("{parent_thread_id}/{node_name}")
        }
        None => format!("{conversation_thread_id}/{parent_call_id}"),
    };
    if checkpoint_thread_id != &expected {
        return Err(AgentEventProjectionError::invalid_state());
    }
    Ok(Some(checkpoint_thread_id.clone()))
}

fn pipeline_application_call_node(call_id: &str) -> Option<&str> {
    let (node_name, step) = if let Some(versioned) = call_id.strip_prefix("pipeline-v2:") {
        let (node_and_digest, step) = versioned.rsplit_once(':')?;
        let (node, digest) = node_and_digest.rsplit_once(':')?;
        if digest.len() != 64 || !digest.bytes().all(|byte| byte.is_ascii_hexdigit()) {
            return None;
        }
        (node, step)
    } else {
        call_id.strip_prefix("pipeline:")?.rsplit_once(':')?
    };
    (valid_pipeline_node_identity(node_name)
        && !step.is_empty()
        && step.bytes().all(|byte| byte.is_ascii_digit()))
    .then_some(node_name)
}

/// The chunk event one slice of an oversized tool result rides on.
///
/// It is a distinct event TYPE rather than a flag on `partial_message` so a
/// consumer that does not reassemble (an older browser bundle, a log tailer)
/// ignores it instead of rendering a fragment as though it were the whole
/// result. Its correlation fields are the ones every event here carries, so
/// main binds it to the same turn as the tool call it belongs to.
impl AgentEventProjector {
    fn tool_output_chunk_event(
        &self,
        call_id: &str,
        index: usize,
        total: usize,
        digest: &str,
        text: &str,
        occurred_at: DateTime<Utc>,
    ) -> Result<NodeEventV1, AgentEventProjectionError> {
        let metadata = json!({
            "tool_output_chunk": {
                "tool_call_id": call_id,
                "index": index,
                "total": total,
                "tool_output_sha256": digest,
            }
        });
        self.event(
            TOOL_OUTPUT_CHUNK_EVENT,
            &Value::String(text.to_owned()),
            None,
            &metadata,
            occurred_at,
        )
    }
}

/// Marks a completed tool call whose output was chunked.
///
/// The count and the digest are what let main tell a WHOLE reassembly from a
/// short one: without them a lost chunk would leave a row holding a prefix
/// that reads exactly like a complete small result.
fn annotate_chunked_tool_output(entry: &mut Value, total: usize, digest: &str) {
    let Value::Object(object) = entry else {
        return;
    };
    object.insert(
        "tool_output_chunks".to_owned(),
        json!({"total": total, "tool_output_sha256": digest}),
    );
}

fn tool_output_digest(output: &str) -> String {
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(output.as_bytes());
    hex(context.finish().as_ref())
}

/// Cuts one oversized tool result into frame-sized chunks.
///
/// Two properties matter and both are easy to get wrong. The cut is on the
/// ENCODED size, because the text becomes a JSON string and the encoder is
/// what has to fit the frame. And the cut is on a CHARACTER boundary, so every
/// chunk is independently valid UTF-8 — main validates encoding on the way in,
/// and half a code point would be refused at the edge with no way to tell
/// which of sixty chunks was malformed.
fn split_tool_output(output: &str) -> Result<Vec<String>, AgentEventProjectionError> {
    if output.is_empty() {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let mut chunks = Vec::new();
    let mut used = 0usize;
    let mut start = 0usize;
    for (offset, character) in output.char_indices() {
        let cost = encoded_character_cost(character);
        if used + cost > MAX_TOOL_OUTPUT_CHUNK_BUDGET_BYTES {
            if offset == start {
                // One character alone past the budget cannot happen (a
                // character escapes to at most 12 bytes and the budget is
                // kilobytes), and a zero-length cut would loop forever.
                return Err(AgentEventProjectionError::invalid_state());
            }
            chunks.push(output[start..offset].to_owned());
            if chunks.len() >= MAX_TOOL_OUTPUT_CHUNKS {
                return Err(resource_exhausted_projection());
            }
            start = offset;
            used = 0;
        }
        used += cost;
    }
    if start < output.len() {
        chunks.push(output[start..].to_owned());
    }
    if chunks.is_empty() || chunks.len() > MAX_TOOL_OUTPUT_CHUNKS {
        return Err(resource_exhausted_projection());
    }
    Ok(chunks)
}

/// What one character costs inside a JSON string, matching what
/// `serde_json` actually emits: its two-character escapes, `\u00XX` for the
/// other control characters, and the UTF-8 length otherwise.
const fn encoded_character_cost(character: char) -> usize {
    match character {
        '"' | '\\' | '\n' | '\r' | '\t' | '\u{8}' | '\u{c}' => 2,
        character if (character as u32) < 0x20 => 6,
        character => character.len_utf8(),
    }
}

fn resource_exhausted_projection() -> AgentEventProjectionError {
    AgentEventProjectionError {
        code: AgentEventProjectionErrorCode::ResourceExhausted,
        protocol: None,
    }
}

fn validate_tool_event_value(value: &Value) -> Result<(), AgentEventProjectionError> {
    if serde_json::to_vec(value).is_ok_and(|encoded| encoded.len() <= MAX_TOOL_EVENT_VALUE_BYTES) {
        Ok(())
    } else {
        Err(AgentEventProjectionError {
            code: AgentEventProjectionErrorCode::ResourceExhausted,
            protocol: None,
        })
    }
}

fn validate_event_id(value: &str) -> Result<(), AgentEventProjectionError> {
    if value.is_empty()
        || value.len() > MAX_ADK_EVENT_ID_BYTES
        || value
            .bytes()
            .any(|byte| matches!(byte, b'\0' | b'\r' | b'\n'))
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    Ok(())
}

fn validate_invocation_id(value: &str) -> Result<(), AgentEventProjectionError> {
    validate_event_id(value)
}

/// Fold one model event into the turn text so far, in place, and return the
/// delta to stream.
///
/// A partial event is a provider delta and always appends: a delta that
/// happens to start with the text so far (`"a"`, `"a"`, `"ab"`) is new text,
/// not a restatement, and treating it as one dropped leading characters
/// (#6675). Only an aggregate (non-partial) event may restate the turn, and
/// then only the part beyond the text already streamed is new.
///
/// The text so far is appended to, never copied: a turn of T bytes in small
/// deltas costs O(T) here, not O(T squared). On an error the text is as it
/// was. In every branch the old text is a prefix of the new one, which is what
/// lets [`merge_turn_text`] undo the first of two merges.
pub(crate) fn merge_stream_value(
    accumulated: &mut String,
    current: String,
    aggregate: bool,
) -> Result<String, AgentEventProjectionError> {
    if !aggregate {
        extend_bounded(accumulated, &current)?;
        return Ok(current);
    }
    if accumulated.is_empty() {
        if current.len() > MAX_COMPLETED_CONTENT_BYTES {
            return Err(AgentEventProjectionError {
                code: AgentEventProjectionErrorCode::ResourceExhausted,
                protocol: None,
            });
        }
        accumulated.push_str(&current);
        Ok(current)
    } else if let Some(delta) = current.strip_prefix(accumulated.as_str()) {
        let delta = delta.to_owned();
        *accumulated = current;
        Ok(delta)
    } else {
        extend_bounded(accumulated, &current)?;
        Ok(current)
    }
}

/// Merge a turn's content and thinking. All or nothing: when the thinking
/// does not fit, the content is cut back to its length before the call.
fn merge_turn_text(
    content: &mut String,
    thinking: &mut String,
    (model_content, model_thinking): (String, String),
    aggregate: bool,
) -> Result<(String, String), AgentEventProjectionError> {
    let content_before = content.len();
    let content_delta = merge_stream_value(content, model_content, aggregate)?;
    match merge_stream_value(thinking, model_thinking, aggregate) {
        Ok(thinking_delta) => Ok((content_delta, thinking_delta)),
        Err(error) => {
            content.truncate(content_before);
            Err(error)
        }
    }
}

fn trim_continuation_overlap(existing_tail: &str, incoming_content: &str) -> String {
    let stripped = incoming_content.trim_start_matches(['\n', '\r']);
    let existing = existing_tail.chars().collect::<Vec<_>>();
    let incoming = stripped.chars().collect::<Vec<_>>();
    let max_overlap = existing
        .len()
        .min(incoming.len())
        .min(MAX_CONTINUATION_OVERLAP_CHARS);

    for overlap in (4..=max_overlap).rev() {
        let suffix = &existing[existing.len() - overlap..];
        if suffix != &incoming[..overlap]
            || !suffix.iter().any(|character| character.is_alphanumeric())
        {
            continue;
        }
        let starts_at_boundary = overlap == existing.len()
            || !(existing[existing.len() - overlap - 1].is_alphanumeric()
                && suffix[0].is_alphanumeric());
        let ends_at_boundary = overlap == incoming.len()
            || !(suffix[overlap - 1].is_alphanumeric() && incoming[overlap].is_alphanumeric());
        if starts_at_boundary && ends_at_boundary {
            return incoming[overlap..].iter().collect();
        }
    }
    if existing
        .last()
        .is_some_and(|character| character.is_alphabetic())
        && incoming
            .first()
            .is_some_and(|character| character.is_alphabetic())
    {
        let mut separated = String::with_capacity(incoming_content.len().saturating_add(1));
        separated.push(' ');
        separated.push_str(incoming_content);
        return separated;
    }
    incoming_content.to_owned()
}

fn extend_bounded(target: &mut String, value: &str) -> Result<(), AgentEventProjectionError> {
    if target.len().saturating_add(value.len()) > MAX_COMPLETED_CONTENT_BYTES {
        return Err(AgentEventProjectionError {
            code: AgentEventProjectionErrorCode::ResourceExhausted,
            protocol: None,
        });
    }
    target.push_str(value);
    Ok(())
}

fn text_fragments(text: &str) -> impl Iterator<Item = (usize, &str)> {
    let mut offset = 0;
    std::iter::from_fn(move || {
        if offset == text.len() {
            return None;
        }
        let mut end = (offset + INLINE_TEXT_CHUNK_BYTES).min(text.len());
        while !text.is_char_boundary(end) {
            end -= 1;
        }
        let result = (offset, &text[offset..end]);
        offset = end;
        Some(result)
    })
}

fn text_digest(text: &str) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let hash = digest::digest(&digest::SHA256, text.as_bytes());
    let mut value = String::with_capacity(64);
    for byte in hash.as_ref() {
        value.push(char::from(HEX[usize::from(byte >> 4)]));
        value.push(char::from(HEX[usize::from(byte & 15)]));
    }
    value
}

const MAX_TOOL_ERROR_SUMMARY_BYTES: usize = 512;

fn truncate_utf8_bytes(raw: &str, max_bytes: usize) -> &str {
    if raw.len() <= max_bytes {
        return raw;
    }
    let mut end = max_bytes;
    while end > 0 && !raw.is_char_boundary(end) {
        end -= 1;
    }
    &raw[..end]
}

fn is_url_delim(byte: u8) -> bool {
    byte.is_ascii_whitespace() || matches!(byte, b'"' | b'\'' | b'`' | b'<' | b'>')
}

fn is_token_ident_char(byte: u8) -> bool {
    byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'-' | b'.' | b'~' | b'+' | b'/' | b'=')
}

fn has_ascii_prefix_ci(haystack: &str, pos: usize, needle: &[u8]) -> bool {
    haystack
        .as_bytes()
        .get(pos..pos.saturating_add(needle.len()))
        .is_some_and(|slice| slice.eq_ignore_ascii_case(needle))
}

fn word_boundary_before(bytes: &[u8], pos: usize) -> bool {
    pos == 0 || !(bytes[pos - 1].is_ascii_alphanumeric() || bytes[pos - 1] == b'_')
}

fn redact_pem_blocks(input: &str) -> String {
    let mut out = String::with_capacity(input.len());
    let mut cursor = 0;
    while let Some(rel) = input[cursor..].find("-----BEGIN ") {
        let start = cursor + rel;
        if let Some(end_header) = input[start..].find("PRIVATE KEY-----") {
            let search_from = start + end_header + "PRIVATE KEY-----".len();
            if let Some(end_rel) = input[search_from..].find("-----END ")
                && let Some(end_line) = input[search_from + end_rel..].find("PRIVATE KEY-----")
            {
                let end = search_from + end_rel + end_line + "PRIVATE KEY-----".len();
                out.push_str(&input[cursor..start]);
                out.push_str("[REDACTED_KEY]");
                cursor = end;
                continue;
            }
        }
        let next = start + "-----BEGIN ".len();
        out.push_str(&input[cursor..next]);
        cursor = next;
    }
    out.push_str(&input[cursor..]);
    out
}

fn redact_dsn_uris(input: &str) -> String {
    const SCHEMES: [&[u8]; 9] = [
        b"postgresql://",
        b"postgres://",
        b"mysql://",
        b"rediss://",
        b"redis://",
        b"amqps://",
        b"amqp://",
        b"mongodb+srv://",
        b"mongodb://",
    ];
    let bytes = input.as_bytes();
    let mut out = String::with_capacity(input.len());
    let mut i = 0;
    let mut last = 0;
    while i < bytes.len() {
        if word_boundary_before(bytes, i)
            && let Some(scheme) = SCHEMES.iter().find(|s| has_ascii_prefix_ci(input, i, s))
        {
            let mut end = i + scheme.len();
            while end < bytes.len() && !is_url_delim(bytes[end]) {
                end += 1;
            }
            out.push_str(&input[last..i]);
            out.push_str("[REDACTED_DSN]");
            i = end;
            last = end;
            continue;
        }
        i += input[i..].chars().next().map_or(1, char::len_utf8);
    }
    out.push_str(&input[last..]);
    out
}

fn is_internal_authority(authority: &str) -> bool {
    let host_port = authority.rsplit('@').next().unwrap_or(authority);
    let host = if host_port.starts_with('[') {
        if let Some(end_bracket) = host_port.find(']') {
            &host_port[..=end_bracket]
        } else {
            host_port
        }
    } else {
        host_port.split(':').next().unwrap_or(host_port)
    };
    let lower = host.to_ascii_lowercase();
    if matches!(lower.as_str(), "localhost" | "127.0.0.1" | "[::1]")
        || lower.starts_with("10.")
        || lower.starts_with("192.168.")
        || lower.starts_with("169.254.")
        || lower.ends_with(".internal")
        || std::path::Path::new(&lower)
            .extension()
            .is_some_and(|ext| ext.eq_ignore_ascii_case("local") || ext.eq_ignore_ascii_case("svc"))
        || lower.ends_with(".cluster.local")
    {
        return true;
    }
    if let Some(rest) = lower.strip_prefix("172.")
        && let Some((octet, _)) = rest.split_once('.')
        && let Ok(val) = octet.parse::<u8>()
        && (16..=31).contains(&val)
    {
        return true;
    }
    !lower.is_empty()
        && !lower.contains('.')
        && lower
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-')
}

fn redact_internal_urls(input: &str) -> String {
    let bytes = input.as_bytes();
    let mut out = String::with_capacity(input.len());
    let mut i = 0;
    let mut last = 0;
    while i < bytes.len() {
        let scheme_len = if has_ascii_prefix_ci(input, i, b"https://") {
            Some(8)
        } else if has_ascii_prefix_ci(input, i, b"http://") {
            Some(7)
        } else {
            None
        };
        if let Some(slen) = scheme_len.filter(|_| word_boundary_before(bytes, i)) {
            let mut end = i + slen;
            while end < bytes.len() && !is_url_delim(bytes[end]) {
                end += 1;
            }
            let after_scheme = &input[i + slen..end];
            let authority_end = after_scheme
                .find(['/', '?', '#'])
                .unwrap_or(after_scheme.len());
            let authority = &after_scheme[..authority_end];
            if is_internal_authority(authority) {
                out.push_str(&input[last..i]);
                out.push_str("[REDACTED_INTERNAL_URL]");
                i = end;
                last = end;
                continue;
            }
        }
        i += input[i..].chars().next().map_or(1, char::len_utf8);
    }
    out.push_str(&input[last..]);
    out
}

fn match_kv_redaction(input: &str, i: usize, key: &[u8]) -> Option<(usize, &'static str, usize)> {
    let bytes = input.as_bytes();
    let after_key = i + key.len();
    let mut key_end = after_key;
    let quoted_key = key_end < bytes.len()
        && matches!(bytes[key_end], b'"' | b'\'')
        && i > 0
        && bytes[i - 1] == bytes[key_end];
    if quoted_key {
        key_end += 1;
    }
    if key_end >= bytes.len() || bytes[key_end].is_ascii_alphanumeric() || bytes[key_end] == b'_' {
        return None;
    }
    let mut p = key_end;
    while p < bytes.len() && matches!(bytes[p], b' ' | b'\t') {
        p += 1;
    }
    if p >= bytes.len() || !matches!(bytes[p], b'=' | b':') {
        return None;
    }
    let mut val_start = p + 1;
    while val_start < bytes.len() && matches!(bytes[val_start], b' ' | b'\t') {
        val_start += 1;
    }
    if val_start >= bytes.len()
        || input[val_start..].starts_with("[REDACTED")
        || input[val_start..].starts_with("\"[REDACTED")
        || input[val_start..].starts_with("'[REDACTED")
    {
        return None;
    }
    let val_end = if matches!(bytes[val_start], b'"' | b'\'') {
        let quote = bytes[val_start];
        let mut q = val_start + 1;
        while q < bytes.len() && bytes[q] != quote && bytes[q] != b'\n' {
            q += 1;
        }
        if q < bytes.len() && bytes[q] == quote {
            q + 1
        } else {
            q
        }
    } else {
        let mut u = val_start;
        while u < bytes.len()
            && !bytes[u].is_ascii_whitespace()
            && !matches!(bytes[u], b',' | b';' | b')' | b']' | b'}')
        {
            u += 1;
        }
        u
    };
    if val_end > val_start {
        let replacement = if quoted_key && bytes[p] == b':' {
            ":\"[REDACTED]\""
        } else {
            "=[REDACTED]"
        };
        Some((key_end, replacement, val_end))
    } else {
        None
    }
}

fn redact_bearer_and_kv(input: &str) -> String {
    const AUTH_SCHEMES: [&[u8]; 2] = [b"bearer", b"basic"];
    const KV_KEYS: [&[u8]; 10] = [
        b"password",
        b"passwd",
        b"pwd",
        b"secret",
        b"api_key",
        b"apikey",
        b"access_token",
        b"refresh_token",
        b"token",
        b"authorization",
    ];
    let bytes = input.as_bytes();
    let mut out = String::with_capacity(input.len());
    let mut i = 0;
    let mut last = 0;
    while i < bytes.len() {
        if word_boundary_before(bytes, i) {
            if let Some(scheme) = AUTH_SCHEMES
                .iter()
                .find(|s| has_ascii_prefix_ci(input, i, s))
            {
                let after = i + scheme.len();
                let mut ws = after;
                while ws < bytes.len() && matches!(bytes[ws], b' ' | b'\t') {
                    ws += 1;
                }
                if ws > after {
                    let mut end = ws;
                    while end < bytes.len() && is_token_ident_char(bytes[end]) {
                        end += 1;
                    }
                    if end.saturating_sub(ws) >= 4 && !input[ws..end].starts_with("[REDACTED") {
                        out.push_str(&input[last..ws]);
                        out.push_str("[REDACTED]");
                        i = end;
                        last = end;
                        continue;
                    }
                }
            }
            if let Some(key) = KV_KEYS.iter().find(|k| has_ascii_prefix_ci(input, i, k))
                && let Some((key_end, replacement, val_end)) = match_kv_redaction(input, i, key)
            {
                out.push_str(&input[last..key_end]);
                out.push_str(replacement);
                i = val_end;
                last = val_end;
                continue;
            }
        }
        i += input[i..].chars().next().map_or(1, char::len_utf8);
    }
    out.push_str(&input[last..]);
    out
}

fn contains_ci_word(haystack: &str, word: &[u8]) -> bool {
    let bytes = haystack.as_bytes();
    let mut i = 0;
    while i + word.len() <= bytes.len() {
        if has_ascii_prefix_ci(haystack, i, word)
            && word_boundary_before(bytes, i)
            && (i + word.len() == bytes.len()
                || !(bytes[i + word.len()].is_ascii_alphanumeric()
                    || bytes[i + word.len()] == b'_'))
        {
            return true;
        }
        i += 1;
    }
    false
}

fn redact_sql_statements(input: &str) -> String {
    const TWO_WORD_PREFIXES: [(&[u8], &[u8]); 5] = [
        (b"insert", b"into"),
        (b"delete", b"from"),
        (b"create", b"table"),
        (b"alter", b"table"),
        (b"drop", b"table"),
    ];
    let bytes = input.as_bytes();
    let mut out = String::with_capacity(input.len());
    let mut i = 0;
    let mut last = 0;
    let mut no_from_until = 0usize;
    let mut no_set_until = 0usize;
    while i < bytes.len() {
        let mut matched_line_end = None;
        if bytes[i].is_ascii_alphabetic() && word_boundary_before(bytes, i) {
            if has_ascii_prefix_ci(input, i, b"select")
                && bytes.get(i + 6).is_some_and(u8::is_ascii_whitespace)
                && i >= no_from_until
            {
                let line_end = input[i..]
                    .find(['\n', ';'])
                    .map_or(bytes.len(), |rel| i + rel);
                if contains_ci_word(&input[i..line_end], b"from") {
                    matched_line_end = Some(line_end);
                } else {
                    no_from_until = line_end;
                }
            } else if has_ascii_prefix_ci(input, i, b"update")
                && bytes.get(i + 6).is_some_and(u8::is_ascii_whitespace)
                && i >= no_set_until
            {
                let line_end = input[i..]
                    .find(['\n', ';'])
                    .map_or(bytes.len(), |rel| i + rel);
                if contains_ci_word(&input[i..line_end], b"set") {
                    matched_line_end = Some(line_end);
                } else {
                    no_set_until = line_end;
                }
            } else {
                for (first, second) in TWO_WORD_PREFIXES {
                    if has_ascii_prefix_ci(input, i, first)
                        && bytes
                            .get(i + first.len())
                            .is_some_and(u8::is_ascii_whitespace)
                    {
                        let mut p = i + first.len();
                        while p < bytes.len() && matches!(bytes[p], b' ' | b'\t') {
                            p += 1;
                        }
                        if has_ascii_prefix_ci(input, p, second)
                            && bytes
                                .get(p + second.len())
                                .is_some_and(|b| b.is_ascii_whitespace() || *b == b';')
                        {
                            let line_end = input[i..]
                                .find(['\n', ';'])
                                .map_or(bytes.len(), |rel| i + rel);
                            matched_line_end = Some(line_end);
                            break;
                        }
                    }
                }
            }
            if let Some(line_end) = matched_line_end {
                out.push_str(&input[last..i]);
                out.push_str("[REDACTED_SQL]");
                i = line_end;
                last = line_end;
                continue;
            }
        }
        i += input[i..].chars().next().map_or(1, char::len_utf8);
    }
    out.push_str(&input[last..]);
    out
}

fn is_stack_trace_line(line: &str) -> bool {
    let trimmed = line.trim_start();
    let lower = trimmed.to_ascii_lowercase();
    lower.starts_with("traceback (most recent call last):")
        || (lower.starts_with("file \"") && lower.contains("\", line "))
        || (lower.starts_with("goroutine ") && lower.contains(" ["))
        || lower.starts_with("stack backtrace:")
        || lower.starts_with("runtime/debug.")
        || lower.starts_with("panic:")
        || (lower.starts_with("at ")
            && lower.contains(':')
            && lower.contains('(')
            && lower.contains(')'))
        || looks_like_backtrace_frame(&lower)
}

fn looks_like_backtrace_frame(lower: &str) -> bool {
    let Some((digits, rest)) = lower.split_once(':') else {
        return false;
    };
    !digits.is_empty()
        && digits.bytes().all(|b| b.is_ascii_digit())
        && rest.trim_start().starts_with("0x")
}

fn redact_stack_trace_lines(input: &str) -> String {
    let mut filtered = Vec::new();
    let mut in_stack = false;
    for line in input.lines() {
        if is_stack_trace_line(line) {
            if !in_stack {
                filtered.push("[REDACTED_STACK_TRACE]");
                in_stack = true;
            }
            continue;
        }
        in_stack = false;
        filtered.push(line);
    }
    filtered.join("\n").trim().to_owned()
}

fn is_jwt_segment_byte(b: u8) -> bool {
    b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-')
}

fn match_jwt_end(
    bytes: &[u8],
    start: usize,
    no_dot_before: &mut usize,
    last_failed_dot: &mut usize,
) -> Option<usize> {
    if start < *no_dot_before || !bytes.get(start..)?.starts_with(b"eyJ") {
        return None;
    }
    let mut p = start + 3;
    while p < bytes.len() && is_jwt_segment_byte(bytes[p]) {
        p += 1;
    }
    if bytes.get(p) != Some(&b'.') {
        *no_dot_before = p.saturating_add(1);
        return None;
    }
    if p - (start + 3) < 8 || p == *last_failed_dot {
        return None;
    }
    let dot1 = p;
    p += 1;
    let seg2_start = p;
    while p < bytes.len() && is_jwt_segment_byte(bytes[p]) {
        p += 1;
    }
    if p - seg2_start < 8 || bytes.get(p) != Some(&b'.') {
        *last_failed_dot = dot1;
        return None;
    }
    p += 1;
    while p < bytes.len() && is_jwt_segment_byte(bytes[p]) {
        p += 1;
    }
    Some(p)
}

fn redact_token_prefixes(input: &str) -> String {
    const PREFIXES: [&str; 7] = ["sk-", "ghp_", "gho_", "github_pat_", "xox", "AKIA", "AIza"];
    let bytes = input.as_bytes();
    let mut out = String::with_capacity(input.len());
    let mut i = 0;
    let mut last = 0;
    let mut no_dot_before = 0;
    let mut last_failed_dot = usize::MAX;
    while i < bytes.len() {
        if word_boundary_before(bytes, i) {
            let mut matched_end = match_jwt_end(bytes, i, &mut no_dot_before, &mut last_failed_dot);
            if matched_end.is_none() {
                for prefix in PREFIXES {
                    if input[i..].starts_with(prefix) {
                        let rest = &input[i + prefix.len()..];
                        let valid_prefix = match prefix {
                            "xox" => {
                                rest.as_bytes()
                                    .first()
                                    .is_some_and(|b| matches!(b, b'b' | b'a' | b'p' | b'r' | b's'))
                                    && rest.as_bytes().get(1) == Some(&b'-')
                            }
                            _ => true,
                        };
                        if !valid_prefix {
                            continue;
                        }
                        let mut end = i + prefix.len();
                        while end < bytes.len()
                            && (bytes[end].is_ascii_alphanumeric()
                                || matches!(bytes[end], b'_' | b'-'))
                        {
                            end += 1;
                        }
                        let tail_len = end - (i + prefix.len());
                        let enough = match prefix {
                            "sk-" => tail_len >= 8,
                            "ghp_" | "gho_" | "github_pat_" => tail_len >= 10,
                            "xox" => tail_len >= 6,
                            "AKIA" => tail_len >= 16,
                            "AIza" => tail_len >= 20,
                            _ => false,
                        };
                        if enough {
                            matched_end = Some(end);
                            break;
                        }
                    }
                }
            }
            if let Some(end) = matched_end {
                out.push_str(&input[last..i]);
                out.push_str("[REDACTED]");
                i = end;
                last = end;
                continue;
            }
        }
        i += input[i..].chars().next().map_or(1, char::len_utf8);
    }
    out.push_str(&input[last..]);
    out
}

fn is_sensitive_tool_error_key(key: &str) -> bool {
    matches!(
        key.trim().to_ascii_lowercase().as_str(),
        "password"
            | "passwd"
            | "pwd"
            | "secret"
            | "api_key"
            | "apikey"
            | "token"
            | "authorization"
            | "access_token"
            | "refresh_token"
    )
}

pub(crate) fn redact_tool_error_text(raw: &str, max_bytes: usize) -> String {
    let no_nul = raw.replace('\0', "");
    let step1 = redact_pem_blocks(&no_nul);
    let step2 = redact_dsn_uris(&step1);
    let step3 = redact_token_prefixes(&step2);
    let step4 = redact_bearer_and_kv(&step3);
    let step5 = redact_internal_urls(&step4);
    let step6 = redact_sql_statements(&step5);
    let step7 = redact_stack_trace_lines(&step6);
    truncate_utf8_bytes(&step7, max_bytes).trim().to_owned()
}

fn redact_tool_error_json(value: &Value) -> Value {
    match value {
        Value::Object(map) => Value::Object(
            map.iter()
                .map(|(k, v)| {
                    let clean_key = k.replace('\0', "");
                    let next = if is_sensitive_tool_error_key(&clean_key) {
                        match v {
                            Value::String(s) if !s.trim().is_empty() => {
                                Value::String("[REDACTED]".to_owned())
                            }
                            Value::String(_) => Value::String(String::new()),
                            other => redact_tool_error_json(other),
                        }
                    } else {
                        redact_tool_error_json(v)
                    };
                    (clean_key, next)
                })
                .collect(),
        ),
        Value::Array(items) => Value::Array(items.iter().map(redact_tool_error_json).collect()),
        Value::String(text) => Value::String(redact_tool_error_text(text, MAX_TOOL_RESULT_BYTES)),
        other => other.clone(),
    }
}

fn bound_error_summary(raw: &str) -> String {
    let redacted = redact_tool_error_text(raw, MAX_TOOL_ERROR_SUMMARY_BYTES);
    if redacted.is_empty() {
        "Tool execution failed".to_owned()
    } else {
        redacted
    }
}

/// The error text of a refused tool call's frame: the same for every kind,
/// so the frame names no tool, host or reason (ADR-0058 E6.9). The notice
/// says which kind of control refused it.
const REFUSED_TOOL_ERROR: &str = "The tool call was not run.";

/// Put the call's blocked notice into its entry (the frame's
/// `response_metadata`): the kind and `reported` only. Main admits it from a
/// closed set and sets `reported` from the organisation's settings; the
/// worker has no reference (the signal's reference is minted when Main
/// ingests it) and names nothing of the refusal.
fn with_blocked_notice(
    entry: &mut Value,
    kind: elitea_agent_runtime::tool_notice::ToolNoticeKind,
) -> Result<(), AgentEventProjectionError> {
    entry
        .as_object_mut()
        .ok_or_else(AgentEventProjectionError::invalid_state)?
        .insert(
            "blocked_notice".to_owned(),
            json!({"kind": kind.as_str(), "reported": false}),
        );
    Ok(())
}

fn extract_tool_error_summary(response: &Value) -> Option<String> {
    let obj = response.as_object()?;
    if let Some(err_val) = obj.get("error").filter(|v| !v.is_null()) {
        return match err_val {
            Value::String(text) if !text.trim().is_empty() => Some(bound_error_summary(text)),
            Value::String(_) => Some("Tool execution failed".to_owned()),
            other => {
                let candidate = other
                    .get("message")
                    .or_else(|| other.get("detail"))
                    .or_else(|| other.get("error"))
                    .and_then(Value::as_str)
                    .map(str::to_owned)
                    .or_else(|| serde_json::to_string(other).ok())
                    .unwrap_or_else(|| "Tool execution failed".to_owned());
                Some(bound_error_summary(&candidate))
            }
        };
    }
    let status = obj.get("status").and_then(Value::as_str)?;
    if status.eq_ignore_ascii_case("error") || status.eq_ignore_ascii_case("failed") {
        let candidate = obj
            .get("message")
            .or_else(|| obj.get("detail"))
            .or_else(|| obj.get("reason"))
            .and_then(Value::as_str)
            .map(str::to_owned)
            .or_else(|| serde_json::to_string(response).ok())
            .unwrap_or_else(|| "Tool execution failed".to_owned());
        return Some(bound_error_summary(&candidate));
    }
    None
}

#[path = "events_code_result.rs"]
mod code_result;
#[path = "events_code_trace.rs"]
mod code_trace;
#[path = "events_pipeline_trace.rs"]
mod pipeline_trace;

#[cfg(test)]
mod scoped_static_inventory_tests {
    use super::*;
    use crate::agents::application_pipeline::{static_pause_fixture, static_pipeline_tool_pause};
    use adk_rust::Content;
    #[test]
    fn static_inventory_keeps_equal_ordinals_from_distinct_original_child_batches() {
        let mut root =
            AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
        let mut pauses = Vec::new();
        for (batch, invocation, call, branch) in [
            ("batch-one", "child-one", "call-one", "agent-one"),
            ("batch-two", "child-two", "call-two", "agent-two"),
        ] {
            let mut original = Event::with_id(batch, invocation);
            original.llm_response.content = Some(Content {
                role: "model".to_owned(),
                parts: vec![Part::FunctionCall {
                    name: "saved_pipeline".to_owned(),
                    args: json!({"task":"work"}),
                    id: Some(call.to_owned()),
                    thought_signature: None,
                }],
            });
            let (_, _, event, _) = static_pause_fixture(&original, 0, "before");
            pauses.push(static_pipeline_tool_pause(&event).unwrap().unwrap());
            let mut catalog = ApplicationToolPresentationCatalog::default();
            catalog
                .insert_runtime(
                    "saved_pipeline".to_owned(),
                    "Saved pipeline".to_owned(),
                    "pipeline".to_owned(),
                    "fixture".to_owned(),
                    ApplicationToolPresentationCatalog::default(),
                    ApplicationToolGuardCatalogs::default(),
                )
                .unwrap();
            let mut child =
                AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({}))).unwrap();
            child.invocation_id = Some(invocation.to_owned());
            child.active_tools.insert(
                call.to_owned(),
                ActiveToolCall {
                    name: "saved_pipeline".to_owned(),
                    arguments: json!({"task":"work"}),
                    public_arguments: json!({"task":"work"}),
                    timestamp_start: Utc::now().to_rfc3339(),
                    original_batch_event_id: batch.to_owned(),
                    application: catalog.get("saved_pipeline").cloned(),
                    sibling_ordinal: Some(1),
                    pipeline_node_name: None,
                    toolkit: None,
                    carrier: false,
                    display_name: None,
                    fanout_member: false,
                    member_tier: None,
                },
            );
            root.descendants.insert(
                branch.to_owned(),
                DescendantAgentProjector {
                    tier: AgentPathTier {
                        name: branch.to_owned(),
                        call_id: branch.to_owned(),
                        sibling_ordinal: Some(1),
                    },
                    projector: Box::new(child),
                },
            );
        }
        for pause in &pauses {
            root.collect_static_tool_inventory(pause).unwrap();
        }
        assert_eq!(root.static_tool_pauses.len(), 2);
        assert!(
            root.static_tool_pauses
                .values()
                .all(|entry| entry["original_ordinal"] == json!(1))
        );
        assert_eq!(
            root.static_tool_pauses
                .values()
                .map(|entry| entry["original_batch_event_id"].as_str().unwrap())
                .collect::<std::collections::BTreeSet<_>>(),
            std::collections::BTreeSet::from(["batch-one", "batch-two"])
        );
        root.collect_static_tool_inventory(&pauses[0]).unwrap();
        assert_eq!(root.static_tool_pauses.len(), 2);
    }
}

#[path = "events_code_debug.rs"]
mod code_debug;

#[path = "events_run_steps.rs"]
mod run_steps;

#[cfg(test)]
#[path = "events_scaling_tests.rs"]
mod scaling_tests;

#[path = "events_subagent_lane.rs"]
mod subagent_lane_frames;

#[path = "events_delegation_notice.rs"]
mod delegation_notice_frames;
pub(crate) use delegation_notice_frames::assembly_delegation_notice;

#[path = "grounding_events.rs"]
mod grounding_events;

#[cfg(test)]
mod fanout_member_tier_tests {
    use serde_json::{Map, Value, json};

    use super::{
        AgentPathTier, FANOUT_MEMBER_CALL_KEY, fanout_member_tier, overlay_hierarchy_object,
        parse_agent_path_tier,
    };

    fn member_call_id(child_thread: &str) -> String {
        elitea_agent_runtime::graph::fanout::identity::member_call_id(child_thread)
    }

    fn tier(call_id: &str, ordinal: u64) -> Value {
        json!({"name": "Researcher", "call_id": call_id, "sibling_ordinal": ordinal})
    }

    /// A Parallel member's call carries its tier; a Map item's carries "1";
    /// anything else is refused rather than keyed wrongly.
    #[test]
    fn a_member_call_stamp_names_its_tier_or_is_refused() {
        let member = member_call_id("p1:child");
        let stamped = |raw: &str| {
            let mut event = adk_rust::Event::new("member");
            event
                .provider_metadata
                .insert(FANOUT_MEMBER_CALL_KEY.to_owned(), raw.to_owned());
            fanout_member_tier(&event)
        };
        assert_eq!(
            stamped(&json!({"call": member, "ordinal": 64}).to_string()).unwrap(),
            Some((member.clone(), 64))
        );
        assert_eq!(stamped("1").unwrap(), None);
        assert_eq!(
            fanout_member_tier(&adk_rust::Event::new("plain")).unwrap(),
            None
        );
        for raw in [
            json!({"call": member, "ordinal": 0}).to_string(),
            json!({"call": member, "ordinal": 65}).to_string(),
            json!({"call": "pipeline-v2:first_call:0", "ordinal": 1}).to_string(),
            json!({"call": member, "ordinal": 1, "extra": true}).to_string(),
            "not json".to_owned(),
        ] {
            assert!(stamped(&raw).is_err(), "{raw}");
        }
    }

    #[test]
    fn a_fanout_member_tier_takes_ordinals_up_to_64_and_others_up_to_16() {
        let member = member_call_id("p1:child");
        assert!(parse_agent_path_tier(&tier(&member, 1)).is_ok());
        assert!(parse_agent_path_tier(&tier(&member, 64)).is_ok());
        assert!(parse_agent_path_tier(&tier(&member, 65)).is_err());
        assert!(parse_agent_path_tier(&tier(&member, 0)).is_err());
        for ordinary in ["call_1", "fo1_short", &member.to_uppercase()] {
            assert!(
                parse_agent_path_tier(&tier(ordinary, 16)).is_ok(),
                "{ordinary}"
            );
            assert!(
                parse_agent_path_tier(&tier(ordinary, 17)).is_err(),
                "{ordinary}"
            );
        }
    }

    #[test]
    fn the_member_tier_counts_toward_six_agent_path_tiers() {
        let prefix = vec![AgentPathTier {
            name: "Coordinator".to_owned(),
            call_id: "call_coordinator".to_owned(),
            sibling_ordinal: None,
        }];
        let member = member_call_id("p1:child");
        let with = |tiers: Vec<Value>| {
            let mut object = Map::new();
            object.insert("parent_agent_path".to_owned(), Value::Array(tiers));
            overlay_hierarchy_object(&mut object, &prefix).map(|()| object)
        };
        // Coordinator, member (ordinal 64) and four nested agents: six tiers.
        let six = with(vec![
            tier(&member, 64),
            json!({"name": "Sub1", "call_id": "call_sub_1"}),
            json!({"name": "Sub2", "call_id": "call_sub_2"}),
            json!({"name": "Sub3", "call_id": "call_sub_3"}),
            json!({"name": "Leaf", "call_id": "call_leaf"}),
        ])
        .expect("six tiers fit");
        assert_eq!(six["parent_agent_path"].as_array().map(Vec::len), Some(6));
        assert_eq!(six["parent_agent_path"][1]["sibling_ordinal"], 64);
        assert_eq!(six["parent_agent_call_id"], "call_leaf");
        assert!(
            with(vec![
                tier(&member, 2),
                json!({"name": "Sub1", "call_id": "call_sub_1"}),
                json!({"name": "Sub2", "call_id": "call_sub_2"}),
                json!({"name": "Sub3", "call_id": "call_sub_3"}),
                json!({"name": "Sub4", "call_id": "call_sub_4"}),
                json!({"name": "Leaf", "call_id": "call_leaf"}),
            ])
            .is_err(),
            "a seventh tier is refused"
        );
    }
}

/// The `ask_user` arm of [`fanout_member_card`]: its kind, actions, pending
/// payload and display.
fn ask_user_member_card(
    event: &Event,
    tool_name: &str,
    arguments: &Value,
    interrupt_id: &str,
    call_digest: &str,
    call_id: &str,
) -> Result<(&'static str, Vec<&'static str>, Value, Value), AgentEventProjectionError> {
    if tool_name != ASK_USER_TOOL_NAME {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let questions = event
        .provider_metadata
        .get(ASK_USER_METADATA_KEY)
        .and_then(|value| decode_ask_user_request(value))
        .filter(|value| value.matches_arguments(arguments))
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    let tool_args = questions.arguments_value();
    let argument_digest = unmasked_argument_digest(arguments)?;
    let pending = json!({
        "type": "hitl", "interrupt_id": interrupt_id, "call_digest": call_digest,
        "guardrail_type": ASK_USER_GUARDRAIL_TYPE, "node_name": ASK_USER_TOOL_NAME,
        "message": questions.message(), "questions": questions.questions_value(),
        "available_actions": [ASK_USER_ANSWER_ACTION], "routes": {},
        "tool_call_id": call_id, "tool_name": ASK_USER_TOOL_NAME,
        "toolkit_name": ASK_USER_TOOL_NAME, "toolkit_type": "internal",
        "tool_args": tool_args,
    });
    let display = json!({
        "argument_digest": argument_digest,
        "guardrail_type": ASK_USER_GUARDRAIL_TYPE,
        "message": questions.message(),
        "node_name": ASK_USER_TOOL_NAME,
        "tool_args_json": serde_json::to_string(&tool_args)
            .map_err(|_| AgentEventProjectionError::invalid_state())?,
        "tool_call_id": call_id,
        "tool_name": ASK_USER_TOOL_NAME,
    });
    Ok(("ask_user", vec![ASK_USER_ANSWER_ACTION], pending, display))
}

/// FU-246: the ledger card of a fixed Parallel member's own pause (its saved
/// Agent asks the user or needs a sensitive-tool approval), built where the
/// confirmation is born from the child's own sensitive catalog, with the
/// pending payload the root projector would have shown. It rides in the
/// member's pause (the Agent node's interrupt data), so a re-raise is
/// byte-equal. A delegated sign-in stays refused (FU-250).
pub(crate) fn fanout_member_card(
    event: &Event,
    sensitive: &SensitiveToolCatalog,
) -> Result<Value, AgentEventProjectionError> {
    let request = event
        .actions
        .tool_confirmation
        .as_ref()
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    if event
        .provider_metadata
        .contains_key(DELEGATED_AUTHORIZATION_METADATA_KEY)
    {
        return Err(AgentEventProjectionError::invalid_state());
    }
    let call_id = request
        .function_call_id
        .as_deref()
        .filter(|value| valid_tool_identity(value))
        .ok_or_else(AgentEventProjectionError::invalid_state)?;
    if !valid_tool_identity(&request.tool_name) {
        return Err(AgentEventProjectionError::invalid_state());
    }
    validate_tool_event_value(&request.args)?;
    let (interrupt_id, call_digest) = sensitive_call_identity(
        &event.invocation_id,
        call_id,
        &request.tool_name,
        &request.args,
    )
    .map_err(|_| AgentEventProjectionError::invalid_state())?;
    let (kind, actions, pending, display) =
        if event.provider_metadata.contains_key(ASK_USER_METADATA_KEY) {
            ask_user_member_card(
                event,
                &request.tool_name,
                &request.args,
                &interrupt_id,
                &call_digest,
                call_id,
            )?
        } else {
            let policy = sensitive
                .policy_for(&request.tool_name)
                .ok_or_else(AgentEventProjectionError::invalid_state)?;
            // The card shows the masked arguments; its digest covers the
            // arguments before masking.
            let argument_digest = unmasked_argument_digest(&request.args)?;
            let tool_args = mask_sensitive_arguments(&request.args, 0)?;
            let actions = vec!["approve", "reject", "block_with_comment"];
            // ADR-0044 amendment 2: where the call goes, as on an ordinary
            // pause (the same function builds the text).
            let resolved_target = sensitive.resolved_target(policy, &request.args);
            let mut pending = json!({
                "type": "hitl", "interrupt_id": interrupt_id, "call_digest": call_digest,
                "guardrail_type": "sensitive_tool", "node_name": "sensitive_tool_guard",
                "message": policy.policy_message(), "available_actions": actions,
                "routes": {}, "tool_call_id": call_id, "tool_name": request.tool_name,
                "toolkit_name": policy.toolkit_name(), "toolkit_type": policy.toolkit_type(),
                "action_label": policy.action_name(), "tool_args": tool_args,
                "policy_message": policy.policy_message(),
                "approval_rule": policy.rule().to_json(),
            });
            let mut display = json!({
                "action_label": policy.action_name(),
                "argument_digest": argument_digest,
                "guardrail_type": "sensitive_tool",
                "message": policy.policy_message(),
                "node_name": "sensitive_tool_guard",
                "policy_message": policy.policy_message(),
                "tool_args_json": serde_json::to_string(&tool_args)
                    .map_err(|_| AgentEventProjectionError::invalid_state())?,
                "tool_call_id": call_id,
                "tool_name": request.tool_name,
                "toolkit_name": policy.toolkit_name(),
                "toolkit_type": policy.toolkit_type(),
            });
            if let Some(target) = resolved_target {
                for object in [pending.as_object_mut(), display.as_object_mut()]
                    .into_iter()
                    .flatten()
                {
                    object.insert("resolved_target".to_owned(), json!(target));
                }
            }
            ("tool_guard", actions, pending, display)
        };
    let encoded =
        serde_json::to_vec(&pending).map_err(|_| AgentEventProjectionError::invalid_state())?;
    Ok(json!({
        "kind": kind,
        "interrupt_id": interrupt_id,
        "tool_call_id": call_id,
        "available_actions": actions,
        "display": display,
        "payload_sha256": hex(digest::digest(&digest::SHA256, &encoded).as_ref()),
    }))
}

/// The card a [`fanout_member_card`] descriptor names: its kind, identity and
/// frame parts. `None` for anything that is not exactly such a descriptor.
pub(crate) fn fanout_member_card_parts(
    value: &Value,
) -> Option<(
    super::graph::fanout_frames::CardKind,
    String,
    String,
    super::graph::fanout_frames::FanoutCardParts,
)> {
    use super::graph::fanout_frames::{CardDisplay, CardKind, card_action};
    let object = value.as_object().filter(|object| object.len() == 6)?;
    let text = |object: &serde_json::Map<String, Value>, key: &str| {
        object.get(key).and_then(Value::as_str).map(str::to_owned)
    };
    let kind = match object.get("kind")?.as_str()? {
        "tool_guard" => CardKind::ToolGuard,
        "ask_user" => CardKind::AskUser,
        "hitl_node" => CardKind::HitlNode,
        _ => return None,
    };
    let interrupt_id = text(object, "interrupt_id").filter(|id| valid_tool_identity(id))?;
    let tool_call_id = match kind {
        CardKind::HitlNode => object
            .get("tool_call_id")
            .and_then(Value::as_str)
            .filter(|id| id.is_empty() || valid_tool_identity(id))
            .map(str::to_owned)?,
        _ => text(object, "tool_call_id").filter(|id| valid_tool_identity(id))?,
    };
    let available_actions = object
        .get("available_actions")?
        .as_array()?
        .iter()
        .map(|action| action.as_str().and_then(card_action))
        .collect::<Option<Vec<_>>>()?;
    let payload_sha256 = text(object, "payload_sha256").filter(|digest| {
        digest.len() == 64 && digest.bytes().all(|byte| byte.is_ascii_hexdigit())
    })?;
    let display = object.get("display")?.as_object()?;
    let guardrail_type = match (kind, display.get("guardrail_type")?.as_str()?) {
        (CardKind::AskUser, ASK_USER_GUARDRAIL_TYPE) => ASK_USER_GUARDRAIL_TYPE,
        (CardKind::ToolGuard, "sensitive_tool") => "sensitive_tool",
        (CardKind::HitlNode, "pipeline_hitl") => "pipeline_hitl",
        (CardKind::HitlNode, "pipeline_static") => "pipeline_static",
        _ => return None,
    };
    let display = CardDisplay {
        action_label: text(display, "action_label"),
        argument_digest: text(display, "argument_digest")
            .filter(|value| card_argument_digest(value)),
        edit_state_key: text(display, "edit_state_key"),
        guardrail_type,
        interaction_type: text(display, "interaction_type"),
        message: text(display, "message")?,
        node_name: text(display, "node_name"),
        policy_message: text(display, "policy_message"),
        tool_args_json: text(display, "tool_args_json"),
        tool_call_id: text(display, "tool_call_id"),
        tool_name: text(display, "tool_name"),
        resolved_target: text(display, "resolved_target"),
        toolkit_name: text(display, "toolkit_name"),
        toolkit_type: text(display, "toolkit_type"),
        ..CardDisplay::default()
    };
    Some((
        kind,
        interrupt_id,
        tool_call_id,
        super::graph::fanout_frames::FanoutCardParts {
            kind,
            available_actions,
            display,
            payload_sha256,
        },
    ))
}

/// Build the closed 6-field fan-out member card descriptor consumed by
/// [`fanout_member_card_parts`] from proven [`FanoutCardParts`].
pub(crate) fn fanout_member_card_json(
    interrupt_id: &str,
    tool_call_id: &str,
    parts: &super::graph::fanout_frames::FanoutCardParts,
) -> Value {
    let kind = match parts.kind {
        super::graph::fanout_frames::CardKind::ToolGuard => "tool_guard",
        super::graph::fanout_frames::CardKind::AskUser => "ask_user",
        super::graph::fanout_frames::CardKind::HitlNode => "hitl_node",
        super::graph::fanout_frames::CardKind::DelegatedAuth => "delegated_auth",
    };
    json!({
        "kind": kind,
        "interrupt_id": interrupt_id,
        "tool_call_id": tool_call_id,
        "available_actions": parts.available_actions,
        "display": parts.display,
        "payload_sha256": parts.payload_sha256,
    })
}

/// FU-342 (folded into FU-323a): the saved pipeline tool a nested Agent calls
/// names its checkpoint thread `{conversation thread}/{call id}`, where the
/// conversation thread is the one the run gave the writer: the pipeline's
/// session for a pipeline root (`pipeline.rs` `conversation_thread_id`), the
/// chat thread for an ordinary root. The projector accepts exactly that.
#[cfg(test)]
mod descendant_thread_tests {
    use super::*;

    fn input() -> OrdinaryProjectionInput {
        OrdinaryProjectionInput {
            stream_id: "conversation-1".to_owned(),
            message_id: "message-1".to_owned(),
            execution_generation: "generation-1".to_owned(),
            sio_event: "chat_predict".to_owned(),
            thread_id: "thread-1".to_owned(),
            project_id: json!("00000000-0000-0000-0000-000000000007"),
            chat_project_id: json!("00000000-0000-0000-0000-000000000007"),
            root_agent_name: "root-agent".to_owned(),
            model_name: "model-1".to_owned(),
            application_details: json!({}),
            should_continue: false,
            continuation_prefix: None,
        }
    }

    fn pipeline_tool() -> ApplicationToolPresentation {
        ApplicationToolPresentation {
            display_name: "helper-flow".to_owned(),
            agent_name: None,
            agent_type: "pipeline".to_owned(),
            model_name: "model-1".to_owned(),
            child_tools: ApplicationToolPresentationCatalog::default(),
            guards: ApplicationToolGuardCatalogs::default(),
        }
    }

    /// The thread a saved pipeline tool's events carry, checked at the
    /// nested Agent's tier of `root` (an Agent tier: no graph thread).
    fn accepts(root: &AgentEventProjectionContext, thread: &str) -> bool {
        let tier = root
            .nested(
                "elitea_agent_51a94c5a8a50dbba37972889".to_owned(),
                "model-1".to_owned(),
                None,
            )
            .expect("the nested Agent tier");
        let mut event = Event::new("inv-1");
        event.provider_metadata.insert(
            DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
            thread.to_owned(),
        );
        descendant_checkpoint_thread(
            &event,
            &pipeline_tool(),
            tier.graph_checkpoint_thread_id.as_deref(),
            &tier.tool_thread_id,
            "call_1",
        )
        .is_ok_and(|accepted| accepted.as_deref() == Some(thread))
    }

    #[test]
    fn a_pipeline_root_accepts_only_its_session_thread_for_a_nested_pipeline_tool() {
        let root = AgentEventProjectionContext::pipeline(PipelineProjectionInput {
            ordinary: input(),
            checkpoint_thread_id: "session-1".to_owned(),
            should_continue: false,
            hitl_resume: false,
        })
        .expect("a pipeline context");
        assert!(accepts(&root, "session-1/call_1"));
        // The chat thread, another session, another call, a bare prefix.
        for refused in [
            "thread-1/call_1",
            "session-2/call_1",
            "session-1/call_2",
            "session-1",
            "session-1/call_1/x",
        ] {
            assert!(!accepts(&root, refused), "{refused}");
        }
    }

    #[test]
    fn an_ordinary_root_still_accepts_only_its_chat_thread() {
        let root = AgentEventProjectionContext::ordinary(input()).expect("an ordinary context");
        assert!(accepts(&root, "thread-1/call_1"));
        for refused in ["session-1/call_1", "thread-2/call_1", "thread-1/call_2"] {
            assert!(!accepts(&root, refused), "{refused}");
        }
    }
}
