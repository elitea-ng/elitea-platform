//! Exact direct-tool HITL decision binding over durable ADK session events.
//!
//! Main already consumes one browser decision set atomically from the paused
//! response and materializes it into the claimed continuation input. This
//! module performs the worker-side half of that boundary: it admits the
//! bounded current decision shape and proves that it names the latest
//! unresolved [`ToolConfirmationRequest`](adk_rust::ToolConfirmationRequest)
//! persisted by ADK's [`SessionService`](adk_rust::session::SessionService).
//!
//! ADK-Rust 2.0.0's direct `LlmAgent` confirmation event does not preserve a
//! restart-safe suspended execution frame. This module therefore reconstructs
//! the exact call from durable session events: an approved call executes once,
//! whatever its effect class, while a denied call is replaced by a local
//! adapter that emits the structured blocked result under the original call ID.
//! The dispatch marker of an approved call is durable before its effect: the
//! root Runner's persisted replayed call, or a nested agent's dispatch-journal
//! record (`dispatch_journal`). A recorded outcome is served, never re-run; a
//! dispatch without one is refused as "may have started".

#![allow(dead_code)] // Resume execution remains capability-gated.

use std::collections::{BTreeMap, BTreeSet, HashSet};
use std::fmt;
use std::sync::Arc;
use std::sync::atomic::{AtomicU8, Ordering};

use adk_rust::futures::stream;
use adk_rust::{
    AdkError, Content, Event, FinishReason, Llm, LlmRequest, LlmResponse, LlmResponseStream, Part,
    ReadonlyContext, RunConfig, SchemaAdapter, Tool, ToolConfirmationDecision, ToolContext,
    Toolset, tool_call_fingerprint,
};
use async_trait::async_trait;
use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use ring::digest;
use serde::Deserialize;
use serde_json::Value;

use super::application_pipeline::{
    PipelinePauseError, PipelinePauseIdentity, PipelineToolResume, pipeline_pause_identity,
};
use super::events::{DESCENDANT_CONTAINER_INVOCATION_KEY, DESCENDANT_PARENT_CALL_KEY};
use super::external_wait::{EXTERNAL_WAIT_METADATA_KEY, ExternalWaitPause};
use super::graph::resume::pipeline_hitl_graph_action;
use super::internal_tools::{ASK_USER_METADATA_KEY, AskUserRequest, decode_ask_user_request};
use super::request::AgentExecutionPayload;
use super::runtime::{NativeAgentAssemblyError, NativeAgentAssemblyErrorCode};
use super::sensitive_tools::SensitiveToolCatalog;
use crate::toolkits::{
    DELEGATED_AUTHORIZATION_METADATA_KEY, DelegatedAuthorizationCatalog,
    DelegatedAuthorizationRequirement, decode_delegated_authorization_requirement,
    delegated_authorization_declined_result,
};

const MAX_IDENTITY_BYTES: usize = 512;
const MAX_COMMENT_BYTES: usize = 2_000;
const MAX_ANSWER_BYTES: usize = 16 * 1_024;
/// The edit a child pipeline's `hitl` node writes onto its own state key,
/// bounded exactly as `graph::resume` bounds the same value (#973).
const MAX_EDIT_BYTES: usize = 64 * 1_024;
const MAX_CALL_VALUE_BYTES: usize = 40 * 1_024;
const MAX_JSON_DEPTH: usize = 64;
const MAX_DIRECT_HITL_DECISIONS: usize = 16;
const HITL_DIGEST_DOMAIN: &[u8] = b"elitea.sensitive-tool-interrupt.v1\0";
const BLOCKED_TOOL_RESULT_TYPE: &str = "sensitive_tool_blocked";
const BLOCKED_TOOL_DEFAULT_REASON: &str = "denied by user";
/// Upper bound on the calls of one replayed assistant message, aligned with
/// `events::MAX_TOOL_CALLS_PER_MODEL_TURN` so a message the projector admits is
/// a message the replay can re-emit.
const MAX_REPLAY_CALLS: usize = 16;
pub(crate) const REPLAY_MARKER_PREFIX: &str = "[Elitea direct HITL ";
const REPLAY_APPROVED_TEXT: &str =
    "The pending tool call was approved. Continue the original request.";
const REPLAY_REJECTED_TEXT: &str =
    "The pending tool call was rejected. Continue without executing it.";
const REPLAY_COMMENT_INFIX: &str = " Reviewer comment: ";

/// Test-only: exit the process with this code inside the blocked-result adapter.
#[cfg(test)]
pub(crate) static EXIT_IN_BLOCKED_REPLAY: std::sync::atomic::AtomicI32 =
    std::sync::atomic::AtomicI32::new(0);

/// Stable direct-HITL admission and resolution failures.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum DirectHitlErrorCode {
    InvalidInput,
    UnsupportedCapability,
    StaleDecision,
    CorruptSession,
    ResourceExhausted,
    /// An approved call that changes data was already dispatched by an earlier
    /// continuation and left no result: it may have run. It is never repeated.
    MayHaveStarted,
}

impl DirectHitlErrorCode {
    #[must_use]
    pub(crate) const fn as_str(self) -> &'static str {
        match self {
            Self::InvalidInput => "direct_hitl.invalid_input",
            Self::UnsupportedCapability => "direct_hitl.unsupported_capability",
            Self::StaleDecision => "direct_hitl.stale_decision",
            Self::CorruptSession => "direct_hitl.corrupt_session",
            Self::ResourceExhausted => "direct_hitl.resource_exhausted",
            Self::MayHaveStarted => "direct_hitl.may_have_started",
        }
    }
}

/// The one assembly error of every "may have started" refusal: the registered
/// recovery-refused cause and its fixed detail, so the run ends with that
/// reason instead of a configuration failure.
pub(crate) fn recovery_refused_error() -> NativeAgentAssemblyError {
    NativeAgentAssemblyError::new(
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        crate::protocol::output::RECOVERY_REFUSED_DETAIL,
    )
    .with_cause(
        crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE,
        None,
    )
}

/// The assembly error of a direct-HITL refusal, keeping its typed cause.
/// `message` is used for every code but `MayHaveStarted`, which is always
/// [`recovery_refused_error`].
pub(crate) fn assembly_error(
    error: &DirectHitlError,
    message: &'static str,
) -> NativeAgentAssemblyError {
    let code = match error.code() {
        DirectHitlErrorCode::InvalidInput
        | DirectHitlErrorCode::StaleDecision
        | DirectHitlErrorCode::CorruptSession => NativeAgentAssemblyErrorCode::InvalidInput,
        DirectHitlErrorCode::UnsupportedCapability => {
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        }
        DirectHitlErrorCode::MayHaveStarted => return recovery_refused_error(),
        DirectHitlErrorCode::ResourceExhausted => NativeAgentAssemblyErrorCode::ResourceExhausted,
    };
    NativeAgentAssemblyError::new(code, message).with_cause(error.code().as_str(), None)
}

/// Data-free direct-HITL error.
pub(crate) struct DirectHitlError {
    code: DirectHitlErrorCode,
}

impl DirectHitlError {
    pub(crate) const fn new(code: DirectHitlErrorCode) -> Self {
        Self { code }
    }

    #[must_use]
    pub(crate) const fn code(&self) -> DirectHitlErrorCode {
        self.code
    }
}

impl fmt::Debug for DirectHitlError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter
            .debug_struct("DirectHitlError")
            .field("code", &self.code)
            .finish_non_exhaustive()
    }
}

impl fmt::Display for DirectHitlError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str("the direct sensitive-tool decision could not be resolved")
    }
}

impl std::error::Error for DirectHitlError {}

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "snake_case")]
enum DirectHitlAction {
    Approve,
    Reject,
    /// #973: only a child PIPELINE's own `hitl` node offers this. It is
    /// refused for every confirmation guardrail by `resolved_guardrail_decision`.
    Edit,
    BlockWithComment,
    Authorize,
    Skip,
    Answer,
    /// ADR-0045 Amendment 1: the one action of an `external_condition` card,
    /// whose value is the wait's result. Every other guardrail refuses it
    /// (`resolved_guardrail_decision`).
    Continue,
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum DirectGuardrailType {
    SensitiveTool,
    McpAuth,
    ClarifyingQuestion,
    /// A run waiting for an external condition (ADR-0045 Amendment 1).
    ExternalCondition,
    /// A child pipeline's own graph `hitl` node (#973). It is never a
    /// `ToolConfirmationRequest`, so it is resolved before the confirmation
    /// scan rather than through `resolved_guardrail_decision`.
    PipelineHitl,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct RawDirectHitlDecision {
    interrupt_id: String,
    #[serde(default)]
    tool_call_id: String,
    #[serde(default)]
    guardrail_type: Option<DirectGuardrailType>,
    action: DirectHitlAction,
    #[serde(default)]
    value: String,
}

/// One decision admitted from Main's already-authorized continuation input.
///
/// This value is intentionally non-`Clone` and non-`Debug`: the optional
/// denial comment is user content and should not become diagnostic payload.
pub(crate) struct DirectHitlDecision {
    interrupt_id: String,
    tool_call_id: Option<String>,
    guardrail_type: Option<DirectGuardrailType>,
    action: DirectHitlAction,
    value: Option<String>,
}

/// One atomic Main-authorized decision set.
///
/// Main persists and consumes every visible card in one transaction. Keeping
/// the same bound here prevents the worker from silently resuming only a
/// subset of a parallel pause.
pub(crate) struct DirectHitlDecisionSet {
    decisions: Vec<DirectHitlDecision>,
    authorization: DelegatedAuthorizationAuthority,
    static_tools: Vec<super::graph::static_tool_pause::StaticToolDecision>,
}

#[derive(Default)]
struct DelegatedAuthorizationAuthority {
    authorized_servers: BTreeSet<String>,
    declined_servers: BTreeSet<String>,
}

#[derive(Clone, Copy)]
enum DirectDelegatedAuthorizationAction {
    Authorize,
    Skip,
}

/// Claim-fetched root-agent authorization continuation. Main's current wire
/// does not carry the browser card identity, so this binds only one exact
/// server to the latest unadvanced authorization confirmation in the durable
/// ADK session and fails closed for an ambiguous set.
pub(crate) struct DirectDelegatedAuthorizationContinuation {
    action: DirectDelegatedAuthorizationAction,
    server_url: String,
}

impl DirectDelegatedAuthorizationContinuation {
    pub(crate) fn from_payload(payload: &AgentExecutionPayload) -> Result<Self, DirectHitlError> {
        if !payload.should_continue
            || payload.hitl_resume
            || payload.hitl_action.is_some()
            || payload.hitl_value.is_some()
            || !payload.hitl_decisions.is_empty()
            || payload.checkpoint_id.is_some()
            || payload.auto_approve_sensitive_actions
            || !payload.ignored_mcp_servers.is_empty()
        {
            return Err(DirectHitlError::new(
                DirectHitlErrorCode::UnsupportedCapability,
            ));
        }
        let (action, server_urls) = if !payload.mcp_tokens.is_empty()
            && payload.user_declined_mcp_servers.is_empty()
        {
            (
                DirectDelegatedAuthorizationAction::Authorize,
                payload.mcp_tokens.keys().cloned().collect::<BTreeSet<_>>(),
            )
        } else if payload.mcp_tokens.is_empty() && !payload.user_declined_mcp_servers.is_empty() {
            let urls = payload
                .user_declined_mcp_servers
                .iter()
                .map(declined_server_url)
                .collect::<Option<BTreeSet<_>>>()
                .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))?;
            (
                DirectDelegatedAuthorizationAction::Skip,
                urls.into_iter().map(ToOwned::to_owned).collect(),
            )
        } else {
            return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
        };
        if server_urls.len() != 1
            || server_urls
                .iter()
                .any(|url| !DelegatedAuthorizationRequirement::valid_token_key(url))
        {
            return Err(DirectHitlError::new(
                DirectHitlErrorCode::UnsupportedCapability,
            ));
        }
        Ok(Self {
            action,
            server_url: server_urls
                .into_iter()
                .next()
                .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))?,
        })
    }

    #[allow(clippy::too_many_lines)] // One ordered proof binds the decision to its durable call and dispatch record.
    pub(crate) fn resolve(
        self,
        session: &dyn adk_rust::session::Session,
    ) -> Result<ResolvedDirectHitlDecision, DirectHitlError> {
        let events = session.events().all();
        let confirmation_index = events
            .iter()
            .rposition(|event| {
                event.actions.tool_confirmation.is_some()
                    && event
                        .provider_metadata
                        .contains_key(DELEGATED_AUTHORIZATION_METADATA_KEY)
            })
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::StaleDecision))?;
        let confirmation_event = &events[confirmation_index];
        if application_route(confirmation_event)?.is_some() {
            return Err(DirectHitlError::new(
                DirectHitlErrorCode::UnsupportedCapability,
            ));
        }
        let requirement = confirmation_event
            .provider_metadata
            .get(DELEGATED_AUTHORIZATION_METADATA_KEY)
            .and_then(|value| decode_delegated_authorization_requirement(value))
            .filter(|requirement| requirement.matches_token_key(&self.server_url))
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::StaleDecision))?;
        let request = confirmation_event
            .actions
            .tool_confirmation
            .as_ref()
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
        let call_id = request
            .function_call_id
            .as_deref()
            .filter(|value| valid_identity(value))
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
        if !valid_identity(&request.tool_name)
            || encoded_value_len(&request.args)? > MAX_CALL_VALUE_BYTES
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        let matching_calls = events[..confirmation_index]
            .iter()
            .filter(|event| event.invocation_id == confirmation_event.invocation_id)
            .flat_map(Event::tool_calls)
            .filter(|call| {
                call.call_id == Some(call_id)
                    && call.name == request.tool_name
                    && call.args == &request.args
            })
            .count();
        if matching_calls != 1 {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        let (interrupt_id, call_digest) = sensitive_call_identity(
            &confirmation_event.invocation_id,
            call_id,
            &request.tool_name,
            &request.args,
        )?;
        let decision = match self.action {
            DirectDelegatedAuthorizationAction::Authorize => ToolConfirmationDecision::Approve,
            DirectDelegatedAuthorizationAction::Skip => ToolConfirmationDecision::Deny,
        };
        let user_content = replay_user_content(&interrupt_id, decision, None);
        // The delegated-authorization pause is raised by an MCP server's own
        // requirement rather than by the guardrails policy, and is deliberately
        // kept to the one call it names.
        let replay_calls = vec![ReplayCall {
            call_id: call_id.to_owned(),
            tool_name: request.tool_name.clone(),
            arguments: request.args.clone(),
            settled: None,
        }];
        let persisted = persisted_replay_state_with_confirmation(
            &events[confirmation_index + 1..],
            &user_content,
            call_id,
            &request.tool_name,
            &request.args,
            match self.action {
                DirectDelegatedAuthorizationAction::Authorize => None,
                DirectDelegatedAuthorizationAction::Skip => Some(ToolConfirmationDecision::Deny),
            },
            &replay_calls,
            // An authorization continuation runs no approved effect of its own.
            &super::dispatch_journal::RecordedDispatches::default(),
        )?;
        Ok(ResolvedDirectHitlDecision {
            invocation_id: confirmation_event.invocation_id.clone(),
            interrupt_id,
            call_digest,
            call_id: call_id.to_owned(),
            tool_name: request.tool_name.clone(),
            arguments: request.args.clone(),
            fingerprint: tool_call_fingerprint(&request.tool_name, &request.args),
            decision,
            decision_value: None,
            user_content,
            resume_mode: persisted.mode,
            persisted_result: persisted.result,
            dispatched: persisted.dispatched,
            sibling_results: persisted.sibling_results,
            decided_result: persisted.decided_result,
            dispatched_siblings: persisted.dispatched_siblings,
            replay_calls,
            application_route: None,
            delegated_authorization: Some(requirement),
            clarifying_question: None,
            external_condition: None,
            prior_authorization_declines: authorization_scope(confirmation_event)?,
            pipeline: None,
        })
    }
}

fn declined_server_url(value: &Value) -> Option<&str> {
    match value {
        Value::String(value) => Some(value),
        Value::Object(value) => value.get("server_url").and_then(Value::as_str),
        _ => None,
    }
}

fn valid_server_url(value: &str) -> bool {
    reqwest::Url::parse(value).is_ok_and(|url| {
        url.scheme() == "https"
            && url.host_str().is_some()
            && url.username().is_empty()
            && url.password().is_none()
            && url.query().is_none()
            && url.fragment().is_none()
    })
}

impl DirectHitlDecisionSet {
    /// FU-246: one decision a fixed Parallel ledger card carries for a member
    /// Agent's own pause, admitted through the same strict raw shape as a
    /// browser continuation; `resolve` then binds it to the confirmation the
    /// member forwarded into the root session.
    pub(crate) fn fanout_member(
        interrupt_id: &str,
        tool_call_id: &str,
        ask_user: bool,
        action: &str,
        value: Option<&str>,
    ) -> Result<Self, DirectHitlError> {
        let guardrail_type = if ask_user {
            "clarifying_question"
        } else {
            "sensitive_tool"
        };
        Self::fanout_member_for_guardrail(interrupt_id, tool_call_id, guardrail_type, action, value)
    }

    /// Track D2a: build a strict single decision for a fan-out member's
    /// `sensitive_tool`, `clarifying_question`, or `pipeline_hitl` card.
    pub(crate) fn fanout_member_for_guardrail(
        interrupt_id: &str,
        tool_call_id: &str,
        guardrail_type: &str,
        action: &str,
        value: Option<&str>,
    ) -> Result<Self, DirectHitlError> {
        if !matches!(
            guardrail_type,
            "sensitive_tool" | "clarifying_question" | "pipeline_hitl"
        ) {
            return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
        }
        let raw = serde_json::from_value::<RawDirectHitlDecision>(serde_json::json!({
            "interrupt_id": interrupt_id,
            "tool_call_id": tool_call_id,
            "guardrail_type": guardrail_type,
            "action": action,
            "value": value.unwrap_or_default(),
        }))
        .map_err(|_| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))?;
        Ok(Self::single(DirectHitlDecision::from_raw(raw)?))
    }

    pub(crate) fn single(decision: DirectHitlDecision) -> Self {
        Self {
            decisions: vec![decision],
            static_tools: Vec::new(),
            authorization: DelegatedAuthorizationAuthority::default(),
        }
    }

    /// Select the pipeline shell that may carry claim-fetched MCP authority.
    ///
    /// This is not authorization: `resolve` still binds every action and exact
    /// server set to the persisted confirmation before any tool dispatch.
    pub(crate) fn has_delegated_authorization_actions(&self) -> bool {
        self.decisions.iter().any(|decision| {
            matches!(
                decision.action,
                DirectHitlAction::Authorize | DirectHitlAction::Skip
            )
        })
    }

    pub(crate) fn from_payload(payload: &AgentExecutionPayload) -> Result<Self, DirectHitlError> {
        if let Some(static_tools) =
            super::graph::static_tool_pause::parse_static_tool_decisions(&payload.meta)
                .map_err(|_| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))?
        {
            if !payload.should_continue
                || payload.hitl_resume
                || payload.auto_approve_sensitive_actions
                || payload.hitl_action.is_some()
                || payload.hitl_value.is_some()
                || !payload.hitl_decisions.is_empty()
                || payload.meta.len() != 1
                || payload.checkpoint_id.is_some()
                || !payload.ignored_mcp_servers.is_empty()
                || !payload.user_declined_mcp_servers.is_empty()
            {
                return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
            }
            return Ok(Self {
                decisions: Vec::new(),
                authorization: DelegatedAuthorizationAuthority::default(),
                static_tools,
            });
        }
        if !payload.should_continue
            || !payload.hitl_resume
            || payload.auto_approve_sensitive_actions
            || payload.hitl_decisions.is_empty()
            || payload.hitl_decisions.len() > MAX_DIRECT_HITL_DECISIONS
            || !payload.ignored_mcp_servers.is_empty()
        {
            return Err(DirectHitlError::new(
                DirectHitlErrorCode::UnsupportedCapability,
            ));
        }
        let multiple = payload.hitl_decisions.len() > 1;
        if multiple && (payload.hitl_action.is_some() || payload.hitl_value.is_some()) {
            return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
        }
        let mut interrupt_ids = HashSet::with_capacity(payload.hitl_decisions.len());
        let mut decisions = Vec::with_capacity(payload.hitl_decisions.len());
        for value in &payload.hitl_decisions {
            let raw = serde_json::from_value::<RawDirectHitlDecision>(value.clone())
                .map_err(|_| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))?;
            let decision = DirectHitlDecision::from_raw(raw)?;
            if !interrupt_ids.insert(decision.interrupt_id.clone()) {
                return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
            }
            decisions.push(decision);
        }
        if !multiple {
            let decision = decisions
                .first()
                .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))?;
            if payload.hitl_action.as_deref() != Some(decision.action.as_str())
                || payload.hitl_value.as_deref() != Some(decision.raw_value())
            {
                return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
            }
        }
        let authorization = DelegatedAuthorizationAuthority::from_payload(payload)?;
        Ok(Self {
            decisions,
            authorization,
            static_tools: Vec::new(),
        })
    }

    pub(crate) fn into_single(mut self) -> Result<DirectHitlDecision, DirectHitlError> {
        if !self.static_tools.is_empty()
            || self.decisions.len() != 1
            || !self.authorization.is_empty()
            || self.decisions.first().is_some_and(|decision| {
                matches!(
                    decision.action,
                    DirectHitlAction::Authorize | DirectHitlAction::Skip
                )
            })
        {
            return Err(DirectHitlError::new(
                DirectHitlErrorCode::UnsupportedCapability,
            ));
        }
        self.decisions
            .pop()
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))
    }

    pub(crate) fn resolve(
        self,
        session: &dyn adk_rust::session::Session,
    ) -> Result<ResolvedDirectHitlStart, DirectHitlError> {
        if !self.static_tools.is_empty() {
            if !self.decisions.is_empty() || !self.authorization.is_empty() {
                return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
            }
            return Ok(ResolvedDirectHitlStart::StaticTools(self.static_tools));
        }
        let events = session.events().all();
        if self.decisions.len() == 1 {
            let interrupt_id = &self.decisions[0].interrupt_id;
            if let Ok(index) = matching_confirmation_index(&events, interrupt_id)
                && let Some(raw_retained) = events[index]
                    .provider_metadata
                    .get(super::subagents::SUBAGENT_RETAINED_PAUSE_KEY)
            {
                let retained: super::subagents::RetainedSubagentPause =
                    serde_json::from_str(raw_retained)
                        .map_err(|_| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
                let expected_parent_call = events[index]
                    .provider_metadata
                    .get(DESCENDANT_PARENT_CALL_KEY)
                    .map(String::as_str);
                if expected_parent_call != Some(retained.parent_wait_call_id.as_str()) {
                    return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
                }
                validate_unadvanced_nested_confirmation(&events[index + 1..], &events[index])?;
                let decision = self
                    .decisions
                    .into_iter()
                    .next()
                    .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))?;
                let already_resumed = events[index + 1..].iter().any(|later| {
                    replay_marker(later).is_some_and(|(id, _, _)| id == decision.interrupt_id)
                        || later.content().is_some_and(|c| {
                            c.parts.iter().any(|p| {
                                matches!(
                                    p,
                                    Part::FunctionResponse { id: Some(id), .. }
                                        if id == &retained.parent_wait_call_id
                                )
                            })
                        })
                });
                if already_resumed {
                    return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
                }
                let child_index =
                    matching_confirmation_index(&retained.session_events, &decision.interrupt_id)?;
                let resolved_child =
                    decision.resolve_at(&retained.session_events, child_index, false)?;
                self.authorization
                    .validate_resolved(std::slice::from_ref(&resolved_child))?;
                return Ok(ResolvedDirectHitlStart::SubAgent(Box::new(
                    ResolvedSubagentHitlResume {
                        parent_invocation_id: events[index].invocation_id.clone(),
                        decision: resolved_child,
                        retained,
                    },
                )));
            }
        }
        let mut resolved = Vec::with_capacity(self.decisions.len());
        for decision in self.decisions {
            // #973: a child PIPELINE's pause is a graph interrupt, not a
            // `ToolConfirmationRequest`, so it is looked for first. Only an
            // event this worker itself wrote carries the pending marker, so
            // this cannot shadow a sensitive-tool card.
            if let Some((index, pause)) = matching_pipeline_pause(&events, &decision.interrupt_id)?
            {
                resolved.push(decision.resolve_pipeline_at(&events, index, pause)?);
                continue;
            }
            let index = matching_confirmation_index(&events, &decision.interrupt_id)?;
            let nested = application_route(&events[index])?.is_some();
            resolved.push(decision.resolve_at(&events, index, nested)?);
        }
        self.authorization.validate_resolved(&resolved)?;
        let nested_count = resolved
            .iter()
            .filter(|decision| decision.application_route.is_some())
            .count();
        if nested_count == 0 {
            if resolved.len() != 1 {
                return Err(DirectHitlError::new(
                    DirectHitlErrorCode::UnsupportedCapability,
                ));
            }
            return resolved
                .pop()
                .map(Box::new)
                .map(ResolvedDirectHitlStart::Direct)
                .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
        }
        if nested_count != resolved.len() {
            return Err(DirectHitlError::new(
                DirectHitlErrorCode::UnsupportedCapability,
            ));
        }
        Ok(ResolvedDirectHitlStart::Nested(resolved))
    }
}

impl DelegatedAuthorizationAuthority {
    fn is_empty(&self) -> bool {
        self.authorized_servers.is_empty() && self.declined_servers.is_empty()
    }

    fn from_payload(payload: &AgentExecutionPayload) -> Result<Self, DirectHitlError> {
        let authorized_servers = payload
            .mcp_tokens
            .keys()
            .map(|server| {
                DelegatedAuthorizationRequirement::valid_token_key(server)
                    .then(|| server.to_owned())
                    .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))
            })
            .collect::<Result<BTreeSet<_>, _>>()?;
        let declined_servers = payload
            .user_declined_mcp_servers
            .iter()
            .map(|value| {
                declined_server_url(value)
                    .filter(|server| valid_server_url(server))
                    .map(ToOwned::to_owned)
                    .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))
            })
            .collect::<Result<BTreeSet<_>, _>>()?;
        if !authorized_servers.is_disjoint(&declined_servers) {
            return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
        }
        Ok(Self {
            authorized_servers,
            declined_servers,
        })
    }

    fn validate_resolved(
        self,
        decisions: &[ResolvedDirectHitlDecision],
    ) -> Result<(), DirectHitlError> {
        let mut authorized = BTreeSet::new();
        let mut declined = BTreeSet::new();
        for decision in decisions {
            let Some(requirement) = decision.delegated_authorization.as_ref() else {
                continue;
            };
            if decision.decision == ToolConfirmationDecision::Approve {
                let keys: Vec<_> = self
                    .authorized_servers
                    .iter()
                    .filter(|key| requirement.matches_token_key(key))
                    .cloned()
                    .collect();
                if keys.is_empty() {
                    return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
                }
                authorized.extend(keys);
            } else {
                declined.insert(requirement.server_url().to_owned());
            }
        }
        if authorized != self.authorized_servers || declined != self.declined_servers {
            return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
        }
        Ok(())
    }
}

impl DirectHitlDecision {
    /// Admit the current direct-sensitive-tool continuation shape.
    pub(crate) fn from_payload(payload: &AgentExecutionPayload) -> Result<Self, DirectHitlError> {
        DirectHitlDecisionSet::from_payload(payload)?.into_single()
    }

    fn from_raw(raw: RawDirectHitlDecision) -> Result<Self, DirectHitlError> {
        if !valid_identity(&raw.interrupt_id)
            || (!raw.tool_call_id.is_empty() && !valid_identity(&raw.tool_call_id))
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
        }
        let value = if matches!(
            raw.action,
            DirectHitlAction::BlockWithComment
                | DirectHitlAction::Answer
                | DirectHitlAction::Edit
                | DirectHitlAction::Continue
        ) {
            let maximum = match raw.action {
                DirectHitlAction::Answer | DirectHitlAction::Continue => MAX_ANSWER_BYTES,
                DirectHitlAction::Edit => MAX_EDIT_BYTES,
                _ => MAX_COMMENT_BYTES,
            };
            if raw.value.is_empty() || raw.value.len() > maximum || raw.value.contains('\0') {
                return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
            }
            Some(raw.value)
        } else {
            if !raw.value.is_empty() {
                return Err(DirectHitlError::new(DirectHitlErrorCode::InvalidInput));
            }
            None
        };
        Ok(Self {
            interrupt_id: raw.interrupt_id,
            tool_call_id: (!raw.tool_call_id.is_empty()).then_some(raw.tool_call_id),
            guardrail_type: raw.guardrail_type,
            action: raw.action,
            value,
        })
    }

    fn raw_value(&self) -> &str {
        self.value.as_deref().unwrap_or("")
    }

    /// Resolve this decision against the latest persisted ADK confirmation.
    pub(crate) fn resolve(
        self,
        session: &dyn adk_rust::session::Session,
    ) -> Result<ResolvedDirectHitlDecision, DirectHitlError> {
        let events = session.events().all();
        let confirmation_index = events
            .iter()
            .rposition(|event| event.actions.tool_confirmation.is_some())
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::StaleDecision))?;
        self.resolve_at(&events, confirmation_index, false)
    }

    #[allow(clippy::too_many_lines)] // One ordered proof binds the decision to its durable call and dispatch record.
    fn resolve_at(
        self,
        events: &[Event],
        confirmation_index: usize,
        nested: bool,
    ) -> Result<ResolvedDirectHitlDecision, DirectHitlError> {
        let confirmation_event = &events[confirmation_index];
        let request = confirmation_event
            .actions
            .tool_confirmation
            .as_ref()
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
        let call_id = request
            .function_call_id
            .as_deref()
            .filter(|value| valid_identity(value))
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
        if !valid_identity(&request.tool_name)
            || encoded_value_len(&request.args)? > MAX_CALL_VALUE_BYTES
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        if self
            .tool_call_id
            .as_deref()
            .is_some_and(|submitted| submitted != call_id)
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
        }
        let (interrupt_id, call_digest) = sensitive_call_identity(
            &confirmation_event.invocation_id,
            call_id,
            &request.tool_name,
            &request.args,
        )?;
        if self.interrupt_id != interrupt_id {
            return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
        }
        let matching_calls = events[..confirmation_index]
            .iter()
            .filter(|event| event.invocation_id == confirmation_event.invocation_id)
            .flat_map(Event::tool_calls)
            .filter(|call| {
                call.call_id == Some(call_id)
                    && call.name == request.tool_name
                    && call.args == &request.args
            })
            .count();
        if matching_calls != 1 {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        let (decision, delegated_authorization, clarifying_question, external_condition) =
            resolved_guardrail_decision(confirmation_event, self.guardrail_type, self.action)?;
        let is_delegated_authorization = delegated_authorization.is_some();
        let denial_comment = (decision == ToolConfirmationDecision::Deny)
            .then_some(self.value.as_deref())
            .flatten();
        let user_content = replay_user_content(&interrupt_id, decision, denial_comment);
        // The sensitive-tool pause replays its whole assistant message; the
        // other two guardrails stay on the single call they name.
        let replay_calls = if delegated_authorization.is_some()
            || clarifying_question.is_some()
            || external_condition.is_some()
        {
            vec![ReplayCall {
                call_id: call_id.to_owned(),
                tool_name: request.tool_name.clone(),
                arguments: request.args.clone(),
                settled: None,
            }]
        } else {
            replay_calls_for(events, confirmation_index, call_id, &request.tool_name)?
        };
        let persisted = resume_state(
            events,
            confirmation_index,
            &user_content,
            &replay_calls,
            ResumeStateShape {
                nested,
                delegated_authorization: is_delegated_authorization,
                decision,
            },
        )?;
        let application_route = application_route(confirmation_event)?;
        if nested != application_route.is_some() {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        Ok(ResolvedDirectHitlDecision {
            invocation_id: confirmation_event.invocation_id.clone(),
            interrupt_id,
            call_digest,
            call_id: call_id.to_owned(),
            tool_name: request.tool_name.clone(),
            arguments: request.args.clone(),
            fingerprint: tool_call_fingerprint(&request.tool_name, &request.args),
            decision,
            decision_value: self.value,
            user_content,
            resume_mode: persisted.mode,
            persisted_result: persisted.result,
            dispatched: persisted.dispatched,
            sibling_results: persisted.sibling_results,
            decided_result: persisted.decided_result,
            dispatched_siblings: persisted.dispatched_siblings,
            replay_calls,
            application_route,
            delegated_authorization,
            clarifying_question,
            external_condition,
            prior_authorization_declines: authorization_scope(confirmation_event)?,
            pipeline: None,
        })
    }

    /// Bind one decision to a child PIPELINE's persisted graph pause (#973).
    ///
    /// Nothing here replays: the decision is proven against the card the
    /// browser saw (recomputed by the projection's own binding) and against the
    /// pending checkpoint that pause persisted, and what comes out is the state
    /// the child graph re-enters with. The route is built from the event's
    /// descendant metadata directly rather than through `application_route`
    /// because the pause identity is already proven by
    /// `pipeline_pause_identity`; the branch is the child's own tier, which is
    /// what hides its events from the parent's next turn and what bounds the
    /// resume to one nesting level.
    fn resolve_pipeline_at(
        self,
        events: &[Event],
        index: usize,
        pause: PipelinePauseIdentity,
    ) -> Result<ResolvedDirectHitlDecision, DirectHitlError> {
        let tool_call = pause.tool_call_id();
        let expected_guardrail = if tool_call.is_some() {
            DirectGuardrailType::SensitiveTool
        } else {
            DirectGuardrailType::PipelineHitl
        };
        if self
            .tool_call_id
            .as_deref()
            .is_some_and(|submitted| Some(submitted) != tool_call)
            || self
                .guardrail_type
                .is_some_and(|guardrail| guardrail != expected_guardrail)
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
        }
        let event = events
            .get(index)
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
        // A pause the CHILD already advanced past is not resumable — bound by
        // the child's own invocation id, exactly as the agent-child path binds
        // its confirmation (#990 review 2). It cannot be "the pause must be
        // the last event": one assistant message may call another tool beside
        // the pipeline, and ADK persists that tool's response AFTER the
        // forwarded pause, so a last-event rule makes such a card permanently
        // unanswerable. The child's invocation id is derived from the parent's
        // call id, so a second gate of the SAME call still supersedes the
        // first, which is the staleness this rule exists to catch.
        validate_unadvanced_nested_confirmation(&events[index + 1..], event)?;
        // A tool approval keeps the action as it was sent: its comment goes to
        // the blocked call.
        let graph_action = if tool_call.is_some() {
            self.action.as_str()
        } else {
            pipeline_hitl_graph_action(self.action.as_str())
                .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::StaleDecision))?
        };
        let decision = if matches!(graph_action, "reject" | "block_with_comment") {
            ToolConfirmationDecision::Deny
        } else {
            ToolConfirmationDecision::Approve
        };
        let interrupt_id = pause.interrupt_id.clone();
        let call_id = pause.parent_call_id.clone();
        let tool_name = pause.tool_name.clone();
        let route = DirectHitlApplicationRoute {
            container_invocation_id: pause.container_invocation_id.clone(),
            parent_call_id: pause.parent_call_id.clone(),
            branch: event.branch.clone(),
        };
        let resume =
            pause
                .into_resume(graph_action, self.raw_value())
                .map_err(|error| match error {
                    PipelinePauseError::Stale => {
                        DirectHitlError::new(DirectHitlErrorCode::StaleDecision)
                    }
                    PipelinePauseError::Corrupt => {
                        DirectHitlError::new(DirectHitlErrorCode::CorruptSession)
                    }
                })?;
        Ok(ResolvedDirectHitlDecision {
            invocation_id: event.invocation_id.clone(),
            interrupt_id,
            call_digest: String::new(),
            call_id,
            tool_name,
            arguments: Value::Null,
            fingerprint: String::new(),
            decision,
            decision_value: self.value,
            user_content: Content::new("user"),
            resume_mode: ReplayResumeMode::ExecuteCall,
            persisted_result: None,
            dispatched: false,
            sibling_results: BTreeMap::new(),
            decided_result: None,
            dispatched_siblings: BTreeSet::new(),
            replay_calls: Vec::new(),
            application_route: Some(route),
            delegated_authorization: None,
            clarifying_question: None,
            external_condition: None,
            pipeline: Some(Box::new(resume)),
            prior_authorization_declines: authorization_scope(event)?,
        })
    }
}

/// Which of the three suffix contracts one resume is proven against.
#[derive(Clone, Copy)]
struct ResumeStateShape {
    nested: bool,
    delegated_authorization: bool,
    decision: ToolConfirmationDecision,
}

/// What the session already holds for this decision: nothing yet, or an exact
/// replay suffix a crash interrupted.
fn resume_state(
    events: &[Event],
    confirmation_index: usize,
    user_content: &Content,
    replay_calls: &[ReplayCall],
    shape: ResumeStateShape,
) -> Result<PersistedReplayState, DirectHitlError> {
    let confirmation_event = &events[confirmation_index];
    let request = confirmation_event
        .actions
        .tool_confirmation
        .as_ref()
        .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
    let call_id = request
        .function_call_id
        .as_deref()
        .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
    let later = &events[confirmation_index + 1..];
    if shape.nested {
        validate_unadvanced_nested_confirmation(later, confirmation_event)?;
        // A nested continuation's forwarded events prove no dispatch; its own
        // root-session dispatch journal does (see `dispatch_journal`).
        let mut recorded =
            super::dispatch_journal::recorded_dispatches(later, &confirmation_event.invocation_id)
                .map_err(|_| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
        let decided_result = recorded.completed.remove(call_id);
        let dispatched = recorded.dispatched.remove(call_id);
        return Ok(PersistedReplayState {
            mode: ReplayResumeMode::ExecuteCall,
            result: None,
            dispatched,
            sibling_results: recorded.completed,
            decided_result,
            dispatched_siblings: recorded.dispatched,
        });
    }
    // The root journals each approved call's dispatch before its effect; the
    // replayed message alone proves none (see `dispatch_journal`).
    let journal =
        super::dispatch_journal::recorded_dispatches(later, &confirmation_event.invocation_id)
            .map_err(|_| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
    persisted_replay_state_with_confirmation(
        later,
        user_content,
        call_id,
        &request.tool_name,
        &request.args,
        if shape.delegated_authorization {
            (shape.decision == ToolConfirmationDecision::Deny).then_some(shape.decision)
        } else {
            Some(shape.decision)
        },
        replay_calls,
        &journal,
    )
}

/// What one confirmation event's guardrail makes of the submitted action.
type GuardrailDecision = (
    ToolConfirmationDecision,
    Option<DelegatedAuthorizationRequirement>,
    Option<AskUserRequest>,
    Option<ExternalWaitPause>,
);

fn resolved_guardrail_decision(
    confirmation: &Event,
    submitted_guardrail: Option<DirectGuardrailType>,
    action: DirectHitlAction,
) -> Result<GuardrailDecision, DirectHitlError> {
    let authorization = confirmation
        .provider_metadata
        .get(DELEGATED_AUTHORIZATION_METADATA_KEY)
        .and_then(|value| decode_delegated_authorization_requirement(value));
    let is_authorization = authorization.is_some();
    let clarifying_question = confirmation
        .provider_metadata
        .get(ASK_USER_METADATA_KEY)
        .and_then(|value| decode_ask_user_request(value));
    let external_condition = confirmation
        .provider_metadata
        .get(EXTERNAL_WAIT_METADATA_KEY)
        .and_then(|value| ExternalWaitPause::decode(value));
    // One confirmation is one guardrail: a marker of two kinds is not a card
    // this worker wrote.
    if [
        is_authorization,
        clarifying_question.is_some(),
        external_condition.is_some(),
    ]
    .into_iter()
    .filter(|marked| *marked)
    .count()
        > 1
    {
        return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
    }
    let expected_guardrail = if is_authorization {
        DirectGuardrailType::McpAuth
    } else if clarifying_question.is_some() {
        DirectGuardrailType::ClarifyingQuestion
    } else if external_condition.is_some() {
        DirectGuardrailType::ExternalCondition
    } else {
        DirectGuardrailType::SensitiveTool
    };
    if submitted_guardrail.is_some_and(|guardrail| guardrail != expected_guardrail) {
        return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
    }
    let decision = match (expected_guardrail, action) {
        (DirectGuardrailType::SensitiveTool, DirectHitlAction::Approve)
        | (DirectGuardrailType::McpAuth, DirectHitlAction::Authorize)
        | (DirectGuardrailType::ClarifyingQuestion, DirectHitlAction::Answer)
        // `continue` is the one action of an external condition, and only
        // there: every other kind refuses it here.
        | (DirectGuardrailType::ExternalCondition, DirectHitlAction::Continue) => {
            ToolConfirmationDecision::Approve
        }
        (
            DirectGuardrailType::SensitiveTool,
            DirectHitlAction::Reject | DirectHitlAction::BlockWithComment,
        )
        | (DirectGuardrailType::McpAuth, DirectHitlAction::Skip) => ToolConfirmationDecision::Deny,
        _ => return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision)),
    };
    Ok((
        decision,
        authorization,
        clarifying_question,
        external_condition,
    ))
}

impl DirectHitlAction {
    const fn as_str(self) -> &'static str {
        match self {
            Self::Approve => "approve",
            Self::Reject => "reject",
            Self::Edit => "edit",
            Self::BlockWithComment => "block_with_comment",
            Self::Authorize => "authorize",
            Self::Skip => "skip",
            Self::Answer => "answer",
            Self::Continue => "continue",
        }
    }
}

/// The persisted child-pipeline pause one submitted interrupt id names.
///
/// Scans from the end because only the LATEST pause is resumable, and stops at
/// the first match: a pause identity is a digest of the event's own invocation
/// id and card data, so two events cannot legitimately carry the same one.
fn matching_pipeline_pause(
    events: &[Event],
    submitted_interrupt_id: &str,
) -> Result<Option<(usize, PipelinePauseIdentity)>, DirectHitlError> {
    for (index, event) in events.iter().enumerate().rev() {
        let pause = match pipeline_pause_identity(event) {
            Ok(Some(pause)) => pause,
            Ok(None) => continue,
            Err(_) => return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession)),
        };
        if pause.interrupt_id == submitted_interrupt_id {
            return Ok(Some((index, pause)));
        }
    }
    Ok(None)
}

fn matching_confirmation_index(
    events: &[Event],
    submitted_interrupt_id: &str,
) -> Result<usize, DirectHitlError> {
    let mut matched = None;
    for (index, event) in events.iter().enumerate() {
        let Some(request) = event.actions.tool_confirmation.as_ref() else {
            continue;
        };
        let call_id = request
            .function_call_id
            .as_deref()
            .filter(|value| valid_identity(value))
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
        if !valid_identity(&event.invocation_id)
            || !valid_identity(&request.tool_name)
            || encoded_value_len(&request.args)? > MAX_CALL_VALUE_BYTES
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        let (interrupt_id, _) = sensitive_call_identity(
            &event.invocation_id,
            call_id,
            &request.tool_name,
            &request.args,
        )?;
        if interrupt_id == submitted_interrupt_id && matched.replace(index).is_some() {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
    }
    matched.ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::StaleDecision))
}

fn application_route(event: &Event) -> Result<Option<DirectHitlApplicationRoute>, DirectHitlError> {
    let container = event
        .provider_metadata
        .get(DESCENDANT_CONTAINER_INVOCATION_KEY);
    let parent_call = event.provider_metadata.get(DESCENDANT_PARENT_CALL_KEY);
    match (container, parent_call) {
        (None, None) => Ok(None),
        (Some(container_invocation_id), Some(parent_call_id))
            if valid_identity(container_invocation_id)
                && valid_identity(parent_call_id)
                && valid_identity(&event.branch) =>
        {
            Ok(Some(DirectHitlApplicationRoute {
                container_invocation_id: container_invocation_id.clone(),
                parent_call_id: parent_call_id.clone(),
                branch: event.branch.clone(),
            }))
        }
        _ => Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession)),
    }
}

fn validate_unadvanced_nested_confirmation(
    later_events: &[Event],
    confirmation: &Event,
) -> Result<(), DirectHitlError> {
    if later_events
        .iter()
        .filter(|event| semantic_event(event))
        .any(|event| event.invocation_id == confirmation.invocation_id)
    {
        return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
    }
    Ok(())
}

/// One function call of the assistant message a pause belongs to.
///
/// A sensitive pause abandons the WHOLE message: ADK's confirmation pre-check
/// (`llm_agent.rs`) breaks out of its scan and returns before ANY tool of that
/// message is dispatched, so the non-sensitive calls beside the paused one are
/// still unexecuted when the decision comes back. The replay therefore
/// re-emits the whole message rather than the single decided call, and carries
/// each call's already-taken decision with it so a message with two sensitive
/// calls can be decided one card at a time without losing the first decision.
#[derive(Clone)]
struct ReplayCall {
    call_id: String,
    tool_name: String,
    arguments: Value,
    /// The decision an EARLIER resume of this same message already took for
    /// this call. `None` for the call being decided now and for any call no
    /// pause was ever raised for.
    settled: Option<SettledDecision>,
}

/// A decision recovered from the durable replay marker of an earlier resume.
#[derive(Clone)]
struct SettledDecision {
    decision: ToolConfirmationDecision,
    comment: Option<String>,
}

/// Exact, session-proven call plus its one browser decision.
///
/// This value does not grant execution and deliberately implements neither
/// `Clone` nor `Debug` because arguments and the readable ADK fingerprint can
/// contain credentials.
pub(crate) struct ResolvedDirectHitlDecision {
    invocation_id: String,
    interrupt_id: String,
    call_digest: String,
    call_id: String,
    tool_name: String,
    arguments: Value,
    fingerprint: String,
    decision: ToolConfirmationDecision,
    decision_value: Option<String>,
    user_content: Content,
    resume_mode: ReplayResumeMode,
    persisted_result: Option<Value>,
    /// See [`PersistedReplayState::dispatched`].
    dispatched: bool,
    /// See [`PersistedReplayState::sibling_results`].
    sibling_results: BTreeMap<String, Value>,
    /// See [`PersistedReplayState::decided_result`].
    decided_result: Option<Value>,
    /// See [`PersistedReplayState::dispatched_siblings`].
    dispatched_siblings: BTreeSet<String>,
    /// Every call of the paused assistant message, in the order the model
    /// emitted them — see [`ReplayCall`].
    replay_calls: Vec<ReplayCall>,
    application_route: Option<DirectHitlApplicationRoute>,
    delegated_authorization: Option<DelegatedAuthorizationRequirement>,
    clarifying_question: Option<AskUserRequest>,
    /// ADR-0045 Amendment 1: set only when this decision answers a run's wait
    /// for an external condition; its replay answers the paused call with the
    /// decision's result.
    external_condition: Option<ExternalWaitPause>,
    prior_authorization_declines: Vec<DelegatedAuthorizationRequirement>,
    /// #973: set only when this decision answers a child PIPELINE's graph
    /// pause. Every replay path below refuses it, because a graph is re-entered
    /// from its checkpoint and never replayed.
    pipeline: Option<Box<PipelineToolResume>>,
}

pub(crate) struct ResolvedSubagentHitlResume {
    pub(crate) parent_invocation_id: String,
    pub(crate) decision: ResolvedDirectHitlDecision,
    pub(crate) retained: super::subagents::RetainedSubagentPause,
}

pub(crate) enum ResolvedDirectHitlStart {
    Direct(Box<ResolvedDirectHitlDecision>),
    Nested(Vec<ResolvedDirectHitlDecision>),
    StaticTools(Vec<super::graph::static_tool_pause::StaticToolDecision>),
    SubAgent(Box<ResolvedSubagentHitlResume>),
}

#[derive(Clone)]
pub(crate) struct DirectHitlApplicationRoute {
    container_invocation_id: String,
    parent_call_id: String,
    branch: String,
}

/// One exact call prepared for native ADK replay.
///
/// Construction permits an approved read or a denied call. A denied effect is
/// safe here because the real tool is replaced before Runner construction.
pub(crate) struct DirectHitlReplay {
    /// The whole assistant message, in emission order.
    calls: Vec<ReplayCall>,
    /// The call this resume decided — the one the replay is proven against.
    call_id: String,
    tool_name: String,
    arguments: Value,
    user_content: Content,
    resume_mode: ReplayResumeMode,
    /// `call_id` -> ADK confirmation fingerprint, for every call that already
    /// has a decision (this one and the ones earlier cards settled).
    approvals: Vec<(String, String)>,
    /// The locally served results that replace a declined call's dispatch.
    blocked: Vec<BlockedToolReplay>,
    /// The invocation of the paused message this replay answers.
    decision_invocation_id: String,
    /// The card this replay answers.
    interrupt_id: String,
    /// Whether its executed calls are journaled: an approved sensitive-tool
    /// replay (`into_direct_replay`) only.
    journals: bool,
}

#[derive(Clone, Copy, Eq, PartialEq)]
enum ReplayResumeMode {
    ExecuteCall,
    ContinueAfterResult,
}

struct PersistedReplayState {
    mode: ReplayResumeMode,
    result: Option<Value>,
    /// An earlier continuation already persisted the replayed call and no
    /// result followed. ADK persists a model's call before it runs the tool,
    /// so this is the durable dispatch marker of that call.
    dispatched: bool,
    /// Results the dispatched replay already recorded for the decided call's
    /// siblings, by call id. A recorded outcome is replayed, never re-run.
    sibling_results: BTreeMap<String, Value>,
    /// The decided call's own recorded outcome (nested dispatch journal).
    decided_result: Option<Value>,
    /// Siblings dispatched without a recorded outcome (nested dispatch journal).
    dispatched_siblings: BTreeSet<String>,
}

impl ResolvedDirectHitlDecision {
    /// Test-only: construct a depth-bounded pipeline decision with an explicit route.
    #[cfg(test)]
    pub(crate) fn pipeline_decision_for_test(
        interrupt_id: &str,
        container_invocation_id: &str,
        parent_call_id: &str,
        branch: &str,
        thread_id: &str,
    ) -> Self {
        Self {
            invocation_id: format!("pipeline-child:{parent_call_id}"),
            interrupt_id: interrupt_id.to_owned(),
            call_digest: String::new(),
            call_id: parent_call_id.to_owned(),
            tool_name: "saved_pipeline".to_owned(),
            arguments: Value::Null,
            fingerprint: String::new(),
            decision: ToolConfirmationDecision::Approve,
            decision_value: None,
            user_content: Content::new("user"),
            resume_mode: ReplayResumeMode::ExecuteCall,
            persisted_result: None,
            dispatched: false,
            sibling_results: BTreeMap::new(),
            decided_result: None,
            dispatched_siblings: BTreeSet::new(),
            replay_calls: Vec::new(),
            application_route: Some(DirectHitlApplicationRoute {
                container_invocation_id: container_invocation_id.to_owned(),
                parent_call_id: parent_call_id.to_owned(),
                branch: branch.to_owned(),
            }),
            delegated_authorization: None,
            clarifying_question: None,
            external_condition: None,
            pipeline: Some(Box::new(PipelineToolResume::for_route_test(
                interrupt_id,
                thread_id,
            ))),
            prior_authorization_declines: Vec::new(),
        }
    }

    /// Test-only: the dispatch facts a nested decision reads from its journal.
    #[cfg(test)]
    pub(crate) fn with_journaled_dispatch(
        mut self,
        dispatched: bool,
        dispatched_siblings: BTreeSet<String>,
    ) -> Self {
        self.dispatched = dispatched;
        self.dispatched_siblings = dispatched_siblings;
        self
    }

    /// Whether an earlier continuation dispatched this decision's call, or one
    /// of its siblings, without a recorded outcome. Only calls that may not run
    /// again are journaled, so such a call may have run and is never repeated.
    pub(crate) fn has_unrecorded_dispatch(&self) -> bool {
        self.dispatched || !self.dispatched_siblings.is_empty()
    }

    /// Whether this decision approves a sensitive-tool call, the one decision
    /// whose continuation may dispatch an effect. Authorization, clarifying and
    /// child-pipeline decisions each have their own continuation.
    pub(crate) fn approves_sensitive_call(&self) -> bool {
        self.decision == ToolConfirmationDecision::Approve
            && self.delegated_authorization.is_none()
            && self.clarifying_question.is_none()
            && self.external_condition.is_none()
            && self.pipeline.is_none()
    }

    pub(crate) fn restore_authorization_scope(&self, catalog: &mut DelegatedAuthorizationCatalog) {
        for requirement in &self.prior_authorization_declines {
            catalog.decline(requirement);
        }
    }
    pub(crate) fn tool_name(&self) -> &str {
        &self.tool_name
    }

    pub(crate) const fn is_delegated_authorization(&self) -> bool {
        self.delegated_authorization.is_some()
    }

    pub(crate) const fn is_clarifying_question(&self) -> bool {
        self.clarifying_question.is_some()
    }

    /// Whether this decision answers a run's wait for an external condition
    /// (ADR-0045 Amendment 1).
    pub(crate) const fn is_external_condition(&self) -> bool {
        self.external_condition.is_some()
    }

    /// The wait this decision answers, when it is one.
    pub(crate) const fn external_condition(&self) -> Option<&ExternalWaitPause> {
        self.external_condition.as_ref()
    }

    /// Whether this decision answers a child pipeline's own graph pause (#973).
    pub(crate) const fn is_pipeline_node(&self) -> bool {
        self.pipeline.is_some()
    }

    /// Whether this decision belongs to a guardrail the sensitive-tool replay
    /// does not serve — authorization, a clarifying question, or a child
    /// pipeline's graph pause, each of which has its own continuation.
    const fn is_other_guardrail(&self) -> bool {
        self.delegated_authorization.is_some()
            || self.clarifying_question.is_some()
            || self.external_condition.is_some()
            || self.pipeline.is_some()
    }

    /// Take the child-graph continuation this decision carries.
    pub(crate) fn into_pipeline_resume(self) -> Option<Box<PipelineToolResume>> {
        self.pipeline
    }

    /// Narrow one resolved decision to the safe direct replay boundary.
    ///
    /// An approved call runs once whatever its effect class; see the module
    /// documentation for the dispatch rules. A denied call is replaced by a
    /// local structured-result adapter and is never dispatched.
    #[allow(clippy::too_many_lines)] // One ordered proof binds the decision to its durable call and dispatch record.
    pub(crate) fn into_direct_replay(
        self,
        sensitive_tools: &SensitiveToolCatalog,
    ) -> Result<DirectHitlReplay, DirectHitlError> {
        if self.is_other_guardrail() {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        let policy = sensitive_tools
            .policy_for(&self.tool_name)
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::UnsupportedCapability))?;
        let blocked_result = if self.decision == ToolConfirmationDecision::Deny {
            Some(blocked_tool_result(
                &self.tool_name,
                policy.toolkit_name(),
                policy.toolkit_type(),
                policy.action_name(),
                self.decision_value.as_deref(),
            ))
        } else {
            None
        };
        // An approved call runs whatever its effect class, exactly once. Its
        // replayed call event is persisted before ADK runs the tool, so a later
        // continuation that finds that dispatch without a result cannot know the
        // outcome: a call that changes data is refused rather than repeated. A
        // read-only call has no effect to repeat and runs again.
        let served_result = if blocked_result.is_none() {
            self.decided_result.clone()
        } else {
            None
        };
        if blocked_result.is_none()
            && served_result.is_none()
            && self.dispatched
            && sensitive_tools.reruns_after_dispatch(&self.tool_name) != Some(true)
        {
            tracing::debug!(
                tool.name = %self.tool_name,
                "approved effectful call was already dispatched; it is not repeated"
            );
            return Err(DirectHitlError::new(DirectHitlErrorCode::MayHaveStarted));
        }
        if matches!(self.resume_mode, ReplayResumeMode::ContinueAfterResult)
            && blocked_result
                .as_ref()
                .is_some_and(|expected| self.persisted_result.as_ref() != Some(expected))
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
        }
        // A block cannot answer a call an earlier approval already dispatched.
        if blocked_result.is_some() && (self.dispatched || self.decided_result.is_some()) {
            return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
        }
        let mut approvals = vec![(self.call_id.clone(), self.fingerprint.clone())];
        let mut blocked = Vec::with_capacity(1 + self.replay_calls.len());
        // The decided call already ran and its outcome was recorded: serve it.
        if let Some(response) = served_result {
            blocked.push(BlockedToolReplay {
                call_id: self.call_id.clone(),
                tool_name: self.tool_name.clone(),
                arguments: self.arguments.clone(),
                response,
                confirmation_decision: ToolConfirmationDecision::Approve,
                rejected: false,
            });
        }
        if let Some(response) = blocked_result {
            blocked.push(BlockedToolReplay {
                call_id: self.call_id.clone(),
                tool_name: self.tool_name.clone(),
                arguments: self.arguments.clone(),
                response,
                confirmation_decision: ToolConfirmationDecision::Deny,
                rejected: true,
            });
        }
        // Keep exact decisions from earlier cards of this message. A sibling
        // call needs its own decision, even with the same tool and arguments.
        for call in &self.replay_calls {
            if call.call_id == self.call_id {
                continue;
            }
            // Every call of the message, sensitive or not, ran at most once: a
            // recorded outcome is served, and one dispatched without an outcome
            // may only run again when re-running is harmless.
            let denied = call
                .settled
                .as_ref()
                .is_some_and(|settled| settled.decision == ToolConfirmationDecision::Deny);
            if !denied {
                if let Some(response) = self.sibling_results.get(&call.call_id) {
                    blocked.push(BlockedToolReplay {
                        call_id: call.call_id.clone(),
                        tool_name: call.tool_name.clone(),
                        arguments: call.arguments.clone(),
                        response: response.clone(),
                        confirmation_decision: ToolConfirmationDecision::Approve,
                        rejected: false,
                    });
                } else if self.dispatched_siblings.contains(&call.call_id)
                    && sensitive_tools.reruns_after_dispatch(&call.tool_name) != Some(true)
                {
                    return Err(DirectHitlError::new(DirectHitlErrorCode::MayHaveStarted));
                }
            }
            let Some(settled) = call.settled.as_ref() else {
                continue;
            };
            let policy = sensitive_tools
                .policy_for(&call.tool_name)
                .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::UnsupportedCapability))?;
            approvals.push((
                call.call_id.clone(),
                tool_call_fingerprint(&call.tool_name, &call.arguments),
            ));
            match settled.decision {
                // An earlier card's approved sibling runs with this replay unless the
                // dispatched replay already recorded its outcome (served as stored), or
                // dispatched it without one (it may have run; never repeated).
                ToolConfirmationDecision::Approve => {}
                ToolConfirmationDecision::Deny => blocked.push(BlockedToolReplay {
                    call_id: call.call_id.clone(),
                    tool_name: call.tool_name.clone(),
                    arguments: call.arguments.clone(),
                    response: blocked_tool_result(
                        &call.tool_name,
                        policy.toolkit_name(),
                        policy.toolkit_type(),
                        policy.action_name(),
                        settled.comment.as_deref(),
                    ),
                    confirmation_decision: ToolConfirmationDecision::Deny,
                    rejected: true,
                }),
            }
        }
        let replay = DirectHitlReplay {
            decision_invocation_id: self.invocation_id.clone(),
            interrupt_id: self.interrupt_id.clone(),
            journals: true,
            calls: self.replay_calls,
            call_id: self.call_id,
            tool_name: self.tool_name,
            arguments: self.arguments,
            user_content: self.user_content,
            resume_mode: self.resume_mode,
            approvals,
            blocked,
        };
        Ok(replay)
    }

    pub(crate) fn into_clarifying_question_replay(
        self,
    ) -> Result<DirectHitlReplay, DirectHitlError> {
        if self.delegated_authorization.is_some()
            || self.decision != ToolConfirmationDecision::Approve
            || self.tool_name != super::internal_tools::ASK_USER_TOOL_NAME
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        let request = self
            .clarifying_question
            .as_ref()
            .filter(|request| request.matches_arguments(&self.arguments))
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
        let answer = self
            .decision_value
            .as_deref()
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))?;
        let result = request
            .format_answer(answer)
            .map_err(|_| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))?;
        if matches!(self.resume_mode, ReplayResumeMode::ContinueAfterResult)
            && self.persisted_result.as_ref() != Some(&result)
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
        }
        Ok(DirectHitlReplay {
            decision_invocation_id: self.invocation_id.clone(),
            interrupt_id: self.interrupt_id.clone(),
            journals: false,
            approvals: vec![(self.call_id.clone(), self.fingerprint.clone())],
            blocked: vec![BlockedToolReplay {
                call_id: self.call_id.clone(),
                tool_name: self.tool_name.clone(),
                arguments: self.arguments.clone(),
                response: result,
                confirmation_decision: ToolConfirmationDecision::Approve,
                rejected: false,
            }],
            calls: self.replay_calls,
            call_id: self.call_id,
            tool_name: self.tool_name,
            arguments: self.arguments,
            user_content: self.user_content,
            resume_mode: self.resume_mode,
        })
    }

    /// The replay of a run's wait for an external condition (ADR-0045
    /// Amendment 1): the paused `wait_for_ci` call is answered with the
    /// decision's value, parsed as the tool result the model reads. Nothing
    /// dispatches and nothing is journaled: the call ran before the pause, and
    /// the answer is data Main decided.
    pub(crate) fn into_external_condition_replay(
        self,
    ) -> Result<DirectHitlReplay, DirectHitlError> {
        if self.delegated_authorization.is_some()
            || self.decision != ToolConfirmationDecision::Approve
            || self.tool_name != elitea_agent_runtime::toolkits::WAIT_FOR_CI
            || self.external_condition.is_none()
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        let result = self
            .decision_value
            .as_deref()
            .and_then(|value| serde_json::from_str::<Value>(value).ok())
            .filter(Value::is_object)
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::InvalidInput))?;
        if matches!(self.resume_mode, ReplayResumeMode::ContinueAfterResult)
            && self.persisted_result.as_ref() != Some(&result)
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
        }
        Ok(DirectHitlReplay {
            decision_invocation_id: self.invocation_id.clone(),
            interrupt_id: self.interrupt_id.clone(),
            journals: false,
            approvals: vec![(self.call_id.clone(), self.fingerprint.clone())],
            blocked: vec![BlockedToolReplay {
                call_id: self.call_id.clone(),
                tool_name: self.tool_name.clone(),
                arguments: self.arguments.clone(),
                response: result,
                confirmation_decision: ToolConfirmationDecision::Approve,
                rejected: false,
            }],
            calls: self.replay_calls,
            call_id: self.call_id,
            tool_name: self.tool_name,
            arguments: self.arguments,
            user_content: self.user_content,
            resume_mode: self.resume_mode,
        })
    }

    pub(crate) fn into_delegated_authorization_replay(
        self,
        authorization: &mut DelegatedAuthorizationCatalog,
    ) -> Result<DirectHitlReplay, DirectHitlError> {
        let requirement = self
            .delegated_authorization
            .as_ref()
            .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
        let blocked_result = if self.decision == ToolConfirmationDecision::Deny {
            let materialized = authorization
                .requirement_for(&self.tool_name)
                .filter(|materialized| materialized.same_authority(requirement))
                .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::StaleDecision))?;
            let result = delegated_authorization_declined_result(materialized, &self.tool_name);
            authorization.decline(requirement);
            Some(result)
        } else {
            if authorization.requirement_for(&self.tool_name).is_some() {
                return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
            }
            (self.tool_name == requirement.authorization_tool_name()).then(|| {
                crate::toolkits::delegated_authorization_granted_result(
                    requirement,
                    &self.tool_name,
                )
            })
        };
        if matches!(self.resume_mode, ReplayResumeMode::ContinueAfterResult)
            && blocked_result
                .as_ref()
                .is_some_and(|expected| self.persisted_result.as_ref() != Some(expected))
        {
            return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
        }
        Ok(DirectHitlReplay {
            decision_invocation_id: self.invocation_id.clone(),
            interrupt_id: self.interrupt_id.clone(),
            journals: false,
            approvals: blocked_result
                .as_ref()
                .map(|_| (self.call_id.clone(), self.fingerprint.clone()))
                .into_iter()
                .collect(),
            blocked: blocked_result
                .map(|response| BlockedToolReplay {
                    call_id: self.call_id.clone(),
                    tool_name: self.tool_name.clone(),
                    arguments: self.arguments.clone(),
                    response,
                    confirmation_decision: self.decision,
                    rejected: false,
                })
                .into_iter()
                .collect(),
            calls: self.replay_calls,
            call_id: self.call_id,
            tool_name: self.tool_name,
            arguments: self.arguments,
            user_content: self.user_content,
            resume_mode: self.resume_mode,
        })
    }
}

fn authorization_scope(
    event: &Event,
) -> Result<Vec<DelegatedAuthorizationRequirement>, DirectHitlError> {
    event
        .provider_metadata
        .get(crate::toolkits::DELEGATED_AUTHORIZATION_SCOPE_KEY)
        .map_or_else(
            || Ok(Vec::new()),
            |encoded| {
                crate::toolkits::decode_declined_authorization_scope(encoded)
                    .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))
            },
        )
}

impl DirectHitlReplay {
    /// `(call id, tool name)` of the calls the dispatch journal may own: for an
    /// approved sensitive-tool replay, every call of the message not served a
    /// local or recorded result. Empty for clarifying-question and authorization
    /// continuations, which run only the one non-sensitive call they name (it
    /// still never starts after the invocation's stop).
    fn journal_candidates(&self) -> Vec<(String, String)> {
        if !self.journals {
            return Vec::new();
        }
        self.calls
            .iter()
            .filter(|call| {
                !self
                    .blocked
                    .iter()
                    .any(|blocked| blocked.call_id == call.call_id)
            })
            .map(|call| (call.call_id.clone(), call.tool_name.clone()))
            .collect()
    }

    /// The executed calls the dispatch journal must own (see [`journal_set`]).
    #[cfg(test)]
    pub(crate) fn journaled_call_ids(&self, catalog: &SensitiveToolCatalog) -> BTreeSet<String> {
        journal_set(&self.journal_candidates(), catalog)
    }

    pub(super) fn emits_pending_call(&self) -> bool {
        matches!(self.resume_mode, ReplayResumeMode::ExecuteCall)
    }

    /// The call ids the replay re-emits, in the model's original order.
    #[cfg(test)]
    pub(crate) fn replay_call_ids(&self) -> Vec<&str> {
        self.calls
            .iter()
            .map(|call| call.call_id.as_str())
            .collect()
    }

    /// The call ids that resume with a decision already taken.
    #[cfg(test)]
    pub(crate) fn approved_call_ids(&self) -> Vec<&str> {
        self.approvals
            .iter()
            .map(|(call_id, _)| call_id.as_str())
            .collect()
    }

    /// The call ids served a local blocked result instead of a dispatch, with
    /// the reason each one carries.
    #[cfg(test)]
    pub(crate) fn blocked_calls(&self) -> Vec<(&str, &str)> {
        self.blocked
            .iter()
            .map(|blocked| {
                (
                    blocked.call_id.as_str(),
                    blocked
                        .response
                        .get("denial_reason")
                        .and_then(Value::as_str)
                        .unwrap_or_default(),
                )
            })
            .collect()
    }

    /// Bind the one-shot replay model and exact ADK confirmation decision.
    pub(crate) fn bind(self, delegate: Arc<dyn Llm>) -> PreparedDirectHitlReplay {
        let journal_candidates = self.journal_candidates();
        let hidden = self
            .blocked
            .iter()
            .filter(|blocked| {
                blocked.response["type"] == "mcp_auth_decision"
                    && blocked.response["status"] == "authorized"
            })
            .map(|blocked| blocked.tool_name.clone())
            .collect();
        let delegate = crate::toolkits::hide_model_tools(delegate, hidden);
        let mut run_config = RunConfig::default();
        let state = match self.resume_mode {
            ReplayResumeMode::ExecuteCall => {
                // Every already-decided call of the message, not only this
                // card's: ADK keys its pre-check by function call id, so a
                // decision left out here raises the same card a second time.
                for (call_id, fingerprint) in self.approvals {
                    run_config
                        .tool_confirmation_decisions
                        .insert(call_id.clone(), ToolConfirmationDecision::Approve);
                    run_config
                        .tool_confirmation_fingerprints
                        .insert(call_id, fingerprint);
                }
                REPLAY_PENDING
            }
            ReplayResumeMode::ContinueAfterResult => REPLAY_EMITTED,
        };
        let model: Arc<dyn Llm> = Arc::new(DirectHitlReplayModel {
            delegate,
            state: AtomicU8::new(state),
            calls: self.calls,
            call_id: self.call_id,
            tool_name: self.tool_name,
            arguments: self.arguments,
        });
        PreparedDirectHitlReplay {
            model,
            run: DirectHitlRunInput {
                user_content: self.user_content,
                run_config,
            },
            blocked: self.blocked,
            journal_candidates,
            decision_invocation_id: self.decision_invocation_id,
            interrupt_id: self.interrupt_id,
        }
    }
}

/// The executed calls the dispatch journal must own: those that may not simply
/// run again after a crash. A read-only call (and the workspace command, which
/// its own ledger serves) re-runs instead (class I), so it costs no journal
/// writes.
fn journal_set(executed: &[(String, String)], catalog: &SensitiveToolCatalog) -> BTreeSet<String> {
    executed
        .iter()
        .filter(|(_, tool_name)| catalog.reruns_after_dispatch(tool_name) != Some(true))
        .map(|(call_id, _)| call_id.clone())
        .collect()
}

/// The replay model, its run input and the journaled, blocked toolsets.
pub(crate) type DirectHitlReplayParts = (Arc<dyn Llm>, DirectHitlRunInput, Vec<Arc<dyn Toolset>>);

/// Bound replay values consumed by the invocation/session assembler.
///
/// This type is intentionally neither `Clone` nor `Debug`; the model retains
/// the raw call arguments and the user content may contain a denial comment.
pub(crate) struct PreparedDirectHitlReplay {
    model: Arc<dyn Llm>,
    run: DirectHitlRunInput,
    blocked: Vec<BlockedToolReplay>,
    /// `(call id, tool name)` of the calls the dispatch journal may own.
    journal_candidates: Vec<(String, String)>,
    decision_invocation_id: String,
    interrupt_id: String,
}

/// Opaque invocation input minted with the exact replay model.
pub(crate) struct DirectHitlRunInput {
    user_content: Content,
    run_config: RunConfig,
}

impl PreparedDirectHitlReplay {
    #[cfg(test)]
    pub(crate) fn model(&self) -> Arc<dyn Llm> {
        Arc::clone(&self.model)
    }

    #[cfg(test)]
    pub(crate) fn confirmed_call_ids(&self) -> Vec<&str> {
        let mut ids = self
            .run
            .run_config
            .tool_confirmation_decisions
            .keys()
            .map(String::as_str)
            .collect::<Vec<_>>();
        ids.sort_unstable();
        ids
    }

    /// The replay model, run input and toolsets. Every call an approved
    /// sensitive-tool replay executes that may not simply run again (`catalog`)
    /// is journaled before its effect; this cannot be skipped by a caller. The model is returned unguarded: the invocation guards every
    /// model it runs with its `DispatchAbort` (the root Runner and each child's
    /// `build_agent`).
    ///
    /// # Errors
    ///
    /// The replay journals calls and no journal is bound.
    pub(crate) fn into_parts(
        self,
        toolsets: Vec<Arc<dyn Toolset>>,
        journal: Option<&super::dispatch_journal::DispatchJournal>,
        outcomes: super::dispatch_journal::JournalOutcomes,
        catalog: &SensitiveToolCatalog,
    ) -> Result<DirectHitlReplayParts, DirectHitlError> {
        let journaled = journal_set(&self.journal_candidates, catalog);
        let mut toolsets = match journal {
            Some(journal) => journal.wrap(
                toolsets,
                &super::dispatch_journal::JournalDecision {
                    invocation_id: &self.decision_invocation_id,
                    interrupt_id: &self.interrupt_id,
                },
                journaled,
                outcomes,
            ),
            None if journaled.is_empty() => toolsets,
            None => {
                return Err(DirectHitlError::new(
                    DirectHitlErrorCode::UnsupportedCapability,
                ));
            }
        };
        let model = Arc::clone(&self.model);
        for blocked in self.blocked.iter().filter(|blocked| {
            blocked.response["type"] == "mcp_auth_decision"
                && blocked.response["status"] == "authorized"
        }) {
            // A validated auth proxy resumes with a local decision result.
            // Protected operations are selected by the next model request.
            toolsets.push(Arc::new(adk_rust::tool::BasicToolset::new(
                "elitea_authorization_result",
                vec![Arc::new(AuthorizationReplayResult {
                    blocked: blocked.clone(),
                })],
            )));
        }
        let toolsets = if self.blocked.is_empty() {
            toolsets
        } else {
            let blocked = Arc::new(self.blocked);
            toolsets
                .into_iter()
                .map(|inner| {
                    Arc::new(BlockedToolset {
                        name: format!("{}-blocked", inner.name()),
                        inner,
                        blocked: Arc::clone(&blocked),
                    }) as Arc<dyn Toolset>
                })
                .collect()
        };
        Ok((model, self.run, toolsets))
    }
}

impl DirectHitlRunInput {
    pub(crate) fn from_parts(user_content: Content, run_config: RunConfig) -> Self {
        Self {
            user_content,
            run_config,
        }
    }

    pub(super) fn into_parts(self) -> (Content, RunConfig) {
        (self.user_content, self.run_config)
    }
}

#[derive(Clone)]
struct BlockedToolReplay {
    call_id: String,
    tool_name: String,
    arguments: Value,
    response: Value,
    confirmation_decision: ToolConfirmationDecision,
    /// A person rejected this call in the approval card: its result carries
    /// the `approval_rejected` blocked notice (ADR-0058 E6.9).
    rejected: bool,
}

struct AuthorizationReplayResult {
    blocked: BlockedToolReplay,
}

#[async_trait]
impl Tool for AuthorizationReplayResult {
    fn name(&self) -> &str {
        &self.blocked.tool_name
    }
    fn description(&self) -> &'static str {
        "Return the validated toolkit authorization result."
    }
    fn parameters_schema(&self) -> Option<Value> {
        Some(serde_json::json!({"type": "object", "properties": {}, "additionalProperties": false}))
    }
    fn is_read_only(&self) -> bool {
        true
    }
    async fn execute(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        if context.function_call_id() != self.blocked.call_id || arguments != self.blocked.arguments
        {
            return Err(AdkError::agent(
                "authorization replay does not match the selected call",
            ));
        }
        Ok(self.blocked.response.clone())
    }
}

struct BlockedToolset {
    name: String,
    inner: Arc<dyn Toolset>,
    blocked: Arc<Vec<BlockedToolReplay>>,
}

#[async_trait]
impl Toolset for BlockedToolset {
    fn name(&self) -> &str {
        &self.name
    }

    async fn tools(
        &self,
        context: Arc<dyn ReadonlyContext>,
    ) -> adk_rust::Result<Vec<Arc<dyn Tool>>> {
        self.inner.tools(context).await.map(|tools| {
            tools
                .into_iter()
                .map(|inner| {
                    if self
                        .blocked
                        .iter()
                        .any(|blocked| blocked.tool_name == inner.name())
                    {
                        Arc::new(BlockedTool {
                            inner,
                            blocked: Arc::clone(&self.blocked),
                        }) as Arc<dyn Tool>
                    } else {
                        inner
                    }
                })
                .collect()
        })
    }
}

struct BlockedTool {
    inner: Arc<dyn Tool>,
    blocked: Arc<Vec<BlockedToolReplay>>,
}

#[async_trait]
impl Tool for BlockedTool {
    fn name(&self) -> &str {
        self.inner.name()
    }

    fn description(&self) -> &str {
        self.inner.description()
    }

    fn declaration(&self) -> Value {
        self.inner.declaration()
    }

    fn enhanced_description(&self) -> String {
        self.inner.enhanced_description()
    }

    fn is_long_running(&self) -> bool {
        self.inner.is_long_running()
    }

    fn is_builtin(&self) -> bool {
        self.inner.is_builtin()
    }

    fn parameters_schema(&self) -> Option<Value> {
        self.inner.parameters_schema()
    }

    fn response_schema(&self) -> Option<Value> {
        self.inner.response_schema()
    }

    fn required_scopes(&self) -> &[&str] {
        self.inner.required_scopes()
    }

    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        false
    }

    async fn execute(
        &self,
        context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        // One tool can carry several calls of the same message. Only the exact
        // call ids a decision blocked are served locally; any other call of
        // this tool in the same message is a call no one declined and runs for
        // real — ADK's own pre-check still holds it if it needs its own card.
        let Some(blocked) = self
            .blocked
            .iter()
            .find(|blocked| blocked.call_id == context.function_call_id())
        else {
            return self.inner.execute(context, arguments).await;
        };
        if arguments != blocked.arguments {
            return Err(AdkError::agent(
                "the blocked result does not match this exact tool call",
            ));
        }
        #[cfg(test)]
        if let code @ 1.. = EXIT_IN_BLOCKED_REPLAY.load(std::sync::atomic::Ordering::Acquire) {
            // Process-replacement proofs: the Worker dies after the replayed call
            // event and before the local blocked result is persisted.
            std::process::exit(code);
        }
        let mut actions = context.actions();
        actions.tool_confirmation_decision = Some(blocked.confirmation_decision);
        context.set_actions(actions);
        if blocked.rejected {
            // The person's rejection, typed, for the call's blocked notice
            // (ADR-0058 E6.9). Never read back from the result text.
            elitea_agent_runtime::tool_notice::note(
                elitea_agent_runtime::tool_notice::ToolNoticeKind::ApprovalRejected,
            );
        }
        Ok(blocked.response.clone())
    }
}

const REPLAY_PENDING: u8 = 0;
const REPLAY_EMITTED: u8 = 1;
const REPLAY_DELEGATING: u8 = 2;

/// Model adapter that deterministically re-emits one persisted function call.
///
/// The first generation never contacts the provider. ADK receives the original
/// function-call ID/arguments and applies the exact `RunConfig` decision before
/// its native `ToolExecutor`. Only after one matching function response exists
/// does the adapter delegate later turns to the bound provider model.
struct DirectHitlReplayModel {
    delegate: Arc<dyn Llm>,
    state: AtomicU8,
    calls: Vec<ReplayCall>,
    call_id: String,
    tool_name: String,
    arguments: Value,
}

#[async_trait]
impl Llm for DirectHitlReplayModel {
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
            REPLAY_PENDING,
            REPLAY_EMITTED,
            Ordering::AcqRel,
            Ordering::Acquire,
        ) {
            Ok(_) => {
                let parts = self.replay_parts(&request)?;
                tracing::debug!(
                    tool.name = %self.tool_name,
                    tool.call_id = %self.call_id,
                    replay.calls = parts.len(),
                    "re-emitting the persisted direct tool calls through ADK"
                );
                let response = LlmResponse {
                    content: Some(Content {
                        role: "model".to_owned(),
                        parts,
                    }),
                    finish_reason: Some(FinishReason::Stop),
                    turn_complete: true,
                    ..LlmResponse::default()
                };
                Ok(Box::pin(stream::once(async move { Ok(response) })))
            }
            Err(REPLAY_EMITTED) => {
                self.validate_completed_replay(&request)?;
                let pending = self.pending_batch(&request)?;
                if !pending.is_empty() {
                    // ADK checks the whole batch before executing any call.
                    // Persist the decided result first, then admit pending calls
                    // through their normal confirmation policies.
                    let response = LlmResponse {
                        content: Some(Content {
                            role: "model".to_owned(),
                            parts: pending,
                        }),
                        finish_reason: Some(FinishReason::Stop),
                        turn_complete: true,
                        ..LlmResponse::default()
                    };
                    return Ok(Box::pin(stream::once(async move { Ok(response) })));
                }
                if self
                    .state
                    .compare_exchange(
                        REPLAY_EMITTED,
                        REPLAY_DELEGATING,
                        Ordering::AcqRel,
                        Ordering::Acquire,
                    )
                    .is_ok()
                {
                    self.validate_completed_replay(&request)?;
                    tracing::debug!(
                        tool.name = %self.tool_name,
                        tool.call_id = %self.call_id,
                        "validated the replayed tool result before provider continuation"
                    );
                }
                let request =
                    super::replay_history::model_history(without_replay_markers(request))?;
                self.delegate
                    .generate_content(request, stream_response)
                    .await
            }
            Err(_) => {
                let request =
                    super::replay_history::model_history(without_replay_markers(request))?;
                self.delegate
                    .generate_content(request, stream_response)
                    .await
            }
        }
    }
}

/// Drop every direct-HITL replay marker from a request.
///
/// Matched by PREFIX rather than by the one marker this resume wrote: a
/// message decided one card at a time leaves one marker per decision behind,
/// and none of them is model-facing content.
pub(crate) fn without_replay_markers(mut request: LlmRequest) -> LlmRequest {
    request.contents.retain(|content| {
        content.role != "user"
            || !matches!(
                content.parts.first(),
                Some(Part::Text { text }) if text.starts_with(REPLAY_MARKER_PREFIX)
            )
    });
    request
}

impl DirectHitlReplayModel {
    fn pending_batch(&self, request: &LlmRequest) -> adk_rust::Result<Vec<Part>> {
        let batch = request
            .contents
            .iter()
            .find(|content| {
                content.parts.iter().any(|part| {
            matches!(part, Part::FunctionCall { id: Some(id), .. } if id == &self.call_id)
        })
            })
            .ok_or_else(|| AdkError::agent("the interrupted tool batch is unavailable"))?;
        Ok(batch
            .parts
            .iter()
            .filter(|part| match part {
                Part::FunctionCall {
                    id: Some(id),
                    name,
                    args,
                    ..
                } => latest_call_state(request, id, name, args) == LatestCallState::Pending,
                _ => false,
            })
            .cloned()
            .collect())
    }

    /// The whole paused assistant message, re-emitted in its original order.
    ///
    /// The decided call is proven; a companion that is no longer replayable —
    /// its tool withdrawn, or a result already persisted for it — is dropped
    /// with a warning rather than failing the resume the user is waiting on.
    fn replay_parts(&self, request: &LlmRequest) -> adk_rust::Result<Vec<Part>> {
        self.validate_pending_request(request)?;
        let mut parts = Vec::with_capacity(self.calls.len().max(1));
        for call in &self.calls {
            if call.call_id != self.call_id
                && (!request.tools.contains_key(&call.tool_name)
                    || latest_call_state(request, &call.call_id, &call.tool_name, &call.arguments)
                        != LatestCallState::Pending)
            {
                tracing::warn!(
                    tool.name = %call.tool_name,
                    tool.call_id = %call.call_id,
                    "dropping one call of the paused assistant message: it is no longer replayable"
                );
                continue;
            }
            parts.push(Part::FunctionCall {
                name: call.tool_name.clone(),
                args: call.arguments.clone(),
                id: Some(call.call_id.clone()),
                thought_signature: None,
            });
        }
        if parts.is_empty() {
            return Err(AdkError::agent(
                "the persisted direct tool call is unavailable for exact replay",
            ));
        }
        Ok(parts)
    }

    fn validate_pending_request(&self, request: &LlmRequest) -> adk_rust::Result<()> {
        let state = latest_call_state(request, &self.call_id, &self.tool_name, &self.arguments);
        if !request.tools.contains_key(&self.tool_name) || state != LatestCallState::Pending {
            return Err(AdkError::agent(
                "the persisted direct tool call is unavailable for exact replay",
            ));
        }
        Ok(())
    }

    fn validate_completed_replay(&self, request: &LlmRequest) -> adk_rust::Result<()> {
        if !request.tools.contains_key(&self.tool_name)
            || latest_call_state(request, &self.call_id, &self.tool_name, &self.arguments)
                != LatestCallState::Completed
        {
            return Err(AdkError::agent(
                "the replayed direct tool result is unavailable for model continuation",
            ));
        }
        Ok(())
    }
}

#[derive(Clone, Copy, Eq, PartialEq)]
enum LatestCallState {
    Missing,
    Pending,
    Completed,
}

fn latest_call_state(
    request: &LlmRequest,
    call_id: &str,
    tool_name: &str,
    arguments: &Value,
) -> LatestCallState {
    let mut last_call = None;
    let mut last_response = None;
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
                id: Some(id),
                ..
            } if id == call_id => {
                last_call = Some((position, name == tool_name && args == arguments));
            }
            Part::FunctionResponse {
                function_response,
                id: Some(id),
                ..
            } if id == call_id => {
                last_response = Some((position, function_response.name == tool_name));
            }
            _ => {}
        }
    }
    let Some((call_position, true)) = last_call else {
        return LatestCallState::Missing;
    };
    match last_response {
        Some((response_position, true)) if response_position > call_position => {
            LatestCallState::Completed
        }
        Some((response_position, _)) if response_position > call_position => {
            LatestCallState::Missing
        }
        _ => LatestCallState::Pending,
    }
}

impl ResolvedDirectHitlDecision {
    pub(crate) fn interrupt_id(&self) -> &str {
        &self.interrupt_id
    }

    pub(crate) fn invocation_id(&self) -> &str {
        &self.invocation_id
    }

    pub(crate) const fn application_route(&self) -> Option<&DirectHitlApplicationRoute> {
        self.application_route.as_ref()
    }

    /// Only a checkpoint-proven pipeline scope may normalize this private branch.
    /// Original leaf IDs, arguments, batch lineage and persisted events stay unchanged.
    pub(crate) fn into_pipeline_scope(mut self, root_branch: &str) -> Result<Self, ()> {
        let route = self.application_route.as_mut().ok_or(())?;
        let branch = super::pipeline::scoped_applications::local_application_branch(
            &route.branch,
            root_branch,
        )
        .ok_or(())?;
        if branch == super::events::APPLICATION_BRANCH_ROOT {
            return Err(());
        }
        route.branch = branch;
        Ok(self)
    }

    #[cfg(test)]
    pub(crate) fn call_digest(&self) -> &str {
        &self.call_digest
    }

    pub(crate) fn call_id(&self) -> &str {
        &self.call_id
    }

    pub(crate) const fn arguments(&self) -> &Value {
        &self.arguments
    }

    #[cfg(test)]
    pub(crate) fn fingerprint(&self) -> &str {
        &self.fingerprint
    }

    #[cfg(test)]
    pub(crate) const fn decision(&self) -> ToolConfirmationDecision {
        self.decision
    }

    #[cfg(test)]
    pub(crate) fn denial_comment(&self) -> Option<&str> {
        (self.decision == ToolConfirmationDecision::Deny)
            .then_some(self.decision_value.as_deref())
            .flatten()
    }

    #[cfg(test)]
    pub(crate) const fn has_persisted_result(&self) -> bool {
        matches!(self.resume_mode, ReplayResumeMode::ContinueAfterResult)
    }
}

impl DirectHitlApplicationRoute {
    pub(crate) fn container_invocation_id(&self) -> &str {
        &self.container_invocation_id
    }

    pub(crate) fn parent_call_id(&self) -> &str {
        &self.parent_call_id
    }

    pub(crate) fn branch(&self) -> &str {
        &self.branch
    }
}

/// The durable marker one resume writes into the session.
///
/// It carries the denial comment as well as the action because a message with
/// two sensitive calls is decided one card at a time: the SECOND resume has to
/// reconstruct the first call's blocked result — the reviewer's own words
/// included — and the marker is the only place that decision survives. The
/// marker never reaches the model: [`without_replay_markers`] strips every one
/// of them from each request.
fn replay_user_content(
    interrupt_id: &str,
    decision: ToolConfirmationDecision,
    denial_comment: Option<&str>,
) -> Content {
    let prefix = format!("{REPLAY_MARKER_PREFIX}{interrupt_id}] ");
    match decision {
        ToolConfirmationDecision::Approve => {
            Content::new("user").with_text(format!("{prefix}{REPLAY_APPROVED_TEXT}"))
        }
        ToolConfirmationDecision::Deny => Content::new("user").with_text(match denial_comment {
            Some(comment) => {
                format!("{prefix}{REPLAY_REJECTED_TEXT}{REPLAY_COMMENT_INFIX}{comment}")
            }
            None => format!("{prefix}{REPLAY_REJECTED_TEXT}"),
        }),
    }
}

/// Read one durable replay marker back: its interrupt id, its decision and the
/// reviewer comment a denial carried.
fn replay_marker(event: &Event) -> Option<(&str, ToolConfirmationDecision, Option<&str>)> {
    if event.author != "user" {
        return None;
    }
    replay_marker_content(event.llm_response.content.as_ref()?)
}

/// True for the runtime's own replay marker: bookkeeping for the replayed
/// call, never conversation content a provider needs on a later turn.
pub(super) fn is_replay_marker(content: &Content) -> bool {
    replay_marker_content(content).is_some()
}

fn replay_marker_content(
    content: &Content,
) -> Option<(&str, ToolConfirmationDecision, Option<&str>)> {
    if content.role != "user" || content.parts.len() != 1 {
        return None;
    }
    let Part::Text { text } = content.parts.first()? else {
        return None;
    };
    let (interrupt_id, rest) = text.strip_prefix(REPLAY_MARKER_PREFIX)?.split_once("] ")?;
    if !valid_identity(interrupt_id) {
        return None;
    }
    if let Some(rest) = rest.strip_prefix(REPLAY_REJECTED_TEXT) {
        let comment = rest.strip_prefix(REPLAY_COMMENT_INFIX);
        if !rest.is_empty() && comment.is_none() {
            return None;
        }
        return Some((interrupt_id, ToolConfirmationDecision::Deny, comment));
    }
    (rest == REPLAY_APPROVED_TEXT).then_some((
        interrupt_id,
        ToolConfirmationDecision::Approve,
        None,
    ))
}

/// Every call of the assistant message that carried `call_id`, in emission
/// order, each with the decision an earlier resume already took for it.
fn replay_calls_for(
    events: &[Event],
    confirmation_index: usize,
    call_id: &str,
    tool_name: &str,
) -> Result<Vec<ReplayCall>, DirectHitlError> {
    let confirmation = &events[confirmation_index];
    let arguments = &confirmation
        .actions
        .tool_confirmation
        .as_ref()
        .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?
        .args;
    let origin = events[..confirmation_index]
        .iter()
        .find(|event| {
            event.invocation_id == confirmation.invocation_id
                && event.tool_calls().iter().any(|call| {
                    call.call_id == Some(call_id)
                        && call.name == tool_name
                        && call.args == arguments
                })
        })
        .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
    let calls = origin.tool_calls();
    if calls.is_empty() {
        return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
    }
    if calls.len() > MAX_REPLAY_CALLS {
        return Err(DirectHitlError::new(DirectHitlErrorCode::ResourceExhausted));
    }
    let mut seen = HashSet::with_capacity(calls.len());
    let mut replay = Vec::with_capacity(calls.len());
    for call in calls {
        let Some(id) = call.call_id.filter(|id| valid_identity(id)) else {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        };
        if !valid_identity(call.name) || encoded_value_len(call.args)? > MAX_CALL_VALUE_BYTES {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        if !seen.insert(id.to_owned()) {
            return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
        }
        let settled = if id == call_id {
            None
        } else {
            settled_decision(events, confirmation_index, id, call.name, call.args)?
        };
        replay.push(ReplayCall {
            call_id: id.to_owned(),
            tool_name: call.name.to_owned(),
            arguments: call.args.clone(),
            settled,
        });
    }
    Ok(replay)
}

/// The decision an earlier resume of this same message already took for one
/// call, proven by its own persisted confirmation event and replay marker.
fn settled_decision(
    events: &[Event],
    confirmation_index: usize,
    call_id: &str,
    tool_name: &str,
    arguments: &Value,
) -> Result<Option<SettledDecision>, DirectHitlError> {
    let mut settled = None;
    for (index, event) in events[..confirmation_index].iter().enumerate() {
        let Some(request) = event.actions.tool_confirmation.as_ref() else {
            continue;
        };
        if request.function_call_id.as_deref() != Some(call_id)
            || request.tool_name != tool_name
            || &request.args != arguments
        {
            continue;
        }
        let (interrupt_id, _) =
            sensitive_call_identity(&event.invocation_id, call_id, tool_name, arguments)?;
        if let Some((_, decision, comment)) = events[index + 1..]
            .iter()
            .filter_map(replay_marker)
            .find(|marker| marker.0 == interrupt_id)
        {
            settled = Some(SettledDecision {
                decision,
                comment: comment.map(ToOwned::to_owned),
            });
        }
    }
    Ok(settled)
}

#[allow(clippy::too_many_arguments)] // One ordered proof of the exact replay suffix and its journal.
fn persisted_replay_state_with_confirmation(
    events: &[Event],
    user_content: &Content,
    call_id: &str,
    tool_name: &str,
    arguments: &Value,
    confirmation_decision: Option<ToolConfirmationDecision>,
    replay_calls: &[ReplayCall],
    journal: &super::dispatch_journal::RecordedDispatches,
) -> Result<PersistedReplayState, DirectHitlError> {
    let journaled =
        |id: &str| journal.dispatched.contains(id) || journal.completed.contains_key(id);
    let mut replay_invocation = None;
    let mut call_pending = false;
    let mut result_persisted = None;
    let mut sibling_results = BTreeMap::new();
    for event in events.iter().filter(|event| semantic_event(event)) {
        if exact_replay_user_event(event, user_content) {
            // Every continuation of this decision appends the same marker. What
            // an earlier one dispatched or recorded stays true: a later marker
            // only names the invocation that continues it.
            replay_invocation = Some(event.invocation_id.as_str());
            continue;
        }
        if result_persisted.is_none()
            && exact_replay_call(
                event,
                replay_invocation,
                call_id,
                tool_name,
                arguments,
                replay_calls,
            )
        {
            call_pending = true;
            continue;
        }
        if call_pending {
            if result_persisted.is_none()
                && let Some(result) = exact_replay_result(
                    event,
                    replay_invocation,
                    call_id,
                    tool_name,
                    confirmation_decision,
                )
            {
                result_persisted = Some(result.clone());
                continue;
            }
            // A replayed message dispatches every call it carries and ADK
            // yields one event per result, so the siblings of the decided call
            // are an expected part of the suffix rather than a foreign
            // advance.
            if sibling_replay_result(event, replay_invocation, call_id, replay_calls) {
                let result = &event.tool_results()[0];
                sibling_results.insert(
                    result.call_id.unwrap_or_default().to_owned(),
                    result.response.clone(),
                );
                continue;
            }
        }
        return Err(DirectHitlError::new(DirectHitlErrorCode::StaleDecision));
    }
    Ok(PersistedReplayState {
        mode: if result_persisted.is_some() {
            ReplayResumeMode::ContinueAfterResult
        } else {
            ReplayResumeMode::ExecuteCall
        },
        // A replayed call is a dispatch only when the journal recorded one before
        // its effect. ADK persists the replayed message and may then pause on an
        // undecided sensitive sibling without running any tool; and a Deny's local
        // adapter has no effect and is never journaled, so its blocked result is
        // served again. A journaled call with no result has an unknown outcome.
        dispatched: call_pending && result_persisted.is_none() && journaled(call_id),
        dispatched_siblings: if call_pending {
            replay_calls
                .iter()
                .filter(|call| {
                    call.call_id != call_id
                        && !sibling_results.contains_key(&call.call_id)
                        && journaled(&call.call_id)
                })
                .map(|call| call.call_id.clone())
                .collect()
        } else {
            BTreeSet::new()
        },
        result: result_persisted,
        sibling_results,
        decided_result: None,
    })
}

fn exact_replay_user_event(event: &Event, expected: &Content) -> bool {
    let Some(content) = event.llm_response.content.as_ref() else {
        return false;
    };
    event.author == "user"
        && content.role == expected.role
        && content.parts == expected.parts
        && event.actions.tool_confirmation.is_none()
        && event.actions.tool_confirmation_decision.is_none()
        && event.actions.state_delta.is_empty()
        && event.actions.artifact_delta.is_empty()
        && event.actions.transfer_to_agent.is_none()
        && !event.actions.escalate
}

fn exact_replay_call(
    event: &Event,
    replay_invocation: Option<&str>,
    call_id: &str,
    tool_name: &str,
    arguments: &Value,
    replay_calls: &[ReplayCall],
) -> bool {
    let calls = event.tool_calls();
    replay_invocation == Some(event.invocation_id.as_str())
        && calls.iter().any(|call| {
            call.call_id == Some(call_id) && call.name == tool_name && call.args == arguments
        })
        // Nothing beyond the message the decision was taken on may appear.
        && calls.iter().all(|call| {
            replay_calls.iter().any(|replay| {
                call.call_id == Some(replay.call_id.as_str())
                    && call.name == replay.tool_name
                    && call.args == &replay.arguments
            })
        })
        && event.tool_results().is_empty()
        && event.actions.tool_confirmation.is_none()
        && event.actions.tool_confirmation_decision.is_none()
}

/// One persisted result of a call the replay carries BESIDE the decided one.
fn sibling_replay_result(
    event: &Event,
    replay_invocation: Option<&str>,
    call_id: &str,
    replay_calls: &[ReplayCall],
) -> bool {
    let results = event.tool_results();
    replay_invocation == Some(event.invocation_id.as_str())
        && results.len() == 1
        && results[0].call_id != Some(call_id)
        && replay_calls.iter().any(|replay| {
            results[0].call_id == Some(replay.call_id.as_str())
                && results[0].name == replay.tool_name
        })
        && event.tool_calls().is_empty()
        && event.actions.tool_confirmation.is_none()
}

fn exact_replay_result<'a>(
    event: &'a Event,
    replay_invocation: Option<&str>,
    call_id: &str,
    tool_name: &str,
    confirmation_decision: Option<ToolConfirmationDecision>,
) -> Option<&'a Value> {
    let results = event.tool_results();
    (replay_invocation == Some(event.invocation_id.as_str())
        && results.len() == 1
        && results[0].call_id == Some(call_id)
        && results[0].name == tool_name
        && event.tool_calls().is_empty()
        && event.actions.tool_confirmation.is_none()
        && event.actions.tool_confirmation_decision == confirmation_decision)
        .then_some(results[0].response)
}

pub(crate) fn blocked_tool_result(
    tool_name: &str,
    toolkit_name: &str,
    toolkit_type: &str,
    action_label: &str,
    denial_comment: Option<&str>,
) -> Value {
    let mut result = serde_json::Map::from_iter([
        (
            "type".to_owned(),
            Value::String(BLOCKED_TOOL_RESULT_TYPE.to_owned()),
        ),
        (
            "blocked_tool_name".to_owned(),
            Value::String(tool_name.to_owned()),
        ),
        (
            "denial_reason".to_owned(),
            Value::String(
                denial_comment
                    .unwrap_or(BLOCKED_TOOL_DEFAULT_REASON)
                    .to_owned(),
            ),
        ),
        (
            "message".to_owned(),
            Value::String(format!(
                "You declined THIS specific call to {action_label}. It was not executed. The block is for THIS invocation only, not the tool itself. This is NOT a stop signal — do not end your turn or summarize yet. Do not retry this same call with the same arguments, but DO continue: if more items remain, call the tool again for the NEXT item now; otherwise use another available tool to keep making progress. Only stop and ask the user when nothing remains that can be done without this exact declined call."
            )),
        ),
    ]);
    if !toolkit_name.is_empty() {
        result.insert(
            "blocked_toolkit_name".to_owned(),
            Value::String(toolkit_name.to_owned()),
        );
    }
    if !toolkit_type.is_empty() {
        result.insert(
            "blocked_toolkit_type".to_owned(),
            Value::String(toolkit_type.to_owned()),
        );
    }
    Value::Object(result)
}

pub(super) fn sensitive_call_identity(
    invocation_id: &str,
    call_id: &str,
    tool_name: &str,
    arguments: &Value,
) -> Result<(String, String), DirectHitlError> {
    if !valid_identity(invocation_id)
        || !valid_identity(call_id)
        || !valid_identity(tool_name)
        || encoded_value_len(arguments)? > MAX_CALL_VALUE_BYTES
    {
        return Err(DirectHitlError::new(DirectHitlErrorCode::CorruptSession));
    }
    let canonical = serde_json::to_vec(&canonical_value(arguments, 0)?)
        .map_err(|_| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
    let mut context = digest::Context::new(&digest::SHA256);
    context.update(HITL_DIGEST_DOMAIN);
    for field in [
        invocation_id.as_bytes(),
        call_id.as_bytes(),
        tool_name.as_bytes(),
    ] {
        context.update(&(field.len() as u64).to_be_bytes());
        context.update(field);
    }
    context.update(&(canonical.len() as u64).to_be_bytes());
    context.update(&canonical);
    let digest = context.finish();
    Ok((
        format!("hitl_e1:{}", URL_SAFE_NO_PAD.encode(digest.as_ref())),
        format!("sha256:{}", hex(digest.as_ref())),
    ))
}

fn semantic_event(event: &Event) -> bool {
    event.llm_response.content.is_some()
        || event.actions.tool_confirmation.is_some()
        || event.actions.tool_confirmation_decision.is_some()
        || (!event.actions.state_delta.is_empty()
            && !super::instruction_authority::valid_state_delta(&event.actions.state_delta))
        || !event.actions.artifact_delta.is_empty()
        || event.actions.transfer_to_agent.is_some()
        || event.actions.escalate
}

fn encoded_value_len(value: &Value) -> Result<usize, DirectHitlError> {
    serde_json::to_vec(value)
        .map(|encoded| encoded.len())
        .map_err(|_| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))
}

fn canonical_value(value: &Value, depth: usize) -> Result<Value, DirectHitlError> {
    if depth > MAX_JSON_DEPTH {
        return Err(DirectHitlError::new(DirectHitlErrorCode::ResourceExhausted));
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
                let item = values
                    .get(key)
                    .ok_or_else(|| DirectHitlError::new(DirectHitlErrorCode::CorruptSession))?;
                object.insert(key.clone(), canonical_value(item, depth + 1)?);
            }
            Ok(Value::Object(object))
        }
        value => Ok(value.clone()),
    }
}

fn valid_identity(value: &str) -> bool {
    !value.is_empty() && value.len() <= MAX_IDENTITY_BYTES && !value.chars().any(char::is_control)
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

#[cfg(test)]
mod skip_bodies_tests;

#[cfg(test)]
mod static_transport_tests {
    use super::super::assembly_tests::ordinary_request;
    use super::super::request::AgentExecutionKind;
    use super::*;
    use serde_json::json;

    fn payload() -> AgentExecutionPayload {
        let mut payload = ordinary_request(AgentExecutionKind::Adhoc).payload;
        payload.should_continue = true;
        payload.meta = serde_json::Map::from_iter([(
            "pipeline_static_tool_resume_v1".to_owned(),
            json!({"revision":1,"decisions":[{
            "pause_id":format!("pipeline-static:sha256:{}","a".repeat(64)),"child_thread_id":"child-root","tool_call_id":"call-one","action":"continue","value":"continue"}]}),
        )]);
        payload
    }

    #[test]
    fn static_transport_is_typed_and_cannot_enter_ordinary_sensitive_replay() {
        let admitted = DirectHitlDecisionSet::from_payload(&payload()).unwrap();
        assert!(admitted.decisions.is_empty());
        assert_eq!(admitted.static_tools.len(), 1);
        assert!(!admitted.has_delegated_authorization_actions());
        assert!(admitted.into_single().is_err());
        for field in [
            "hitl_resume",
            "auto_approve",
            "checkpoint",
            "ordinary_action",
            "ordinary_decisions",
            "unrelated_meta",
        ] {
            let mut changed = payload();
            match field {
                "hitl_resume" => changed.hitl_resume = true,
                "auto_approve" => changed.auto_approve_sensitive_actions = true,
                "checkpoint" => changed.checkpoint_id = Some("client-checkpoint".to_owned()),
                "ordinary_action" => changed.hitl_action = Some("approve".to_owned()),
                "ordinary_decisions" => {
                    changed.hitl_decisions =
                        vec![json!({"interrupt_id":"sensitive","action":"approve"})];
                }
                "unrelated_meta" => {
                    changed.meta.insert("unrelated".to_owned(), json!(true));
                }
                _ => unreachable!(),
            }
            assert!(DirectHitlDecisionSet::from_payload(&changed).is_err());
        }
        let mut duplicate = payload();
        let first = duplicate.meta["pipeline_static_tool_resume_v1"]["decisions"][0].clone();
        duplicate
            .meta
            .get_mut("pipeline_static_tool_resume_v1")
            .unwrap()["decisions"] = json!([first.clone(), first]);
        assert!(DirectHitlDecisionSet::from_payload(&duplicate).is_err());
    }
}
