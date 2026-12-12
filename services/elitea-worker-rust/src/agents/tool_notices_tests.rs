//! ADR-0058 E6.9: the projected tool-call error of a refused call carries
//! the typed blocked notice of its kind, and nothing of the tool, the host
//! or the reason.

use std::sync::Arc;

use adk_rust::tool::{BasicToolset, SimpleToolContext};
use adk_rust::{
    Content, Event, FinishReason, Part, ReadonlyContext, Tool, ToolConfirmationDecision,
    ToolContext, Toolset,
};
use async_trait::async_trait;
use chrono::{TimeZone, Utc};
use elitea_agent_runtime::tool_notice::{ToolNoticeKind, ToolNotices};
use serde_json::{Value, json};

use super::super::events::{AgentEventProjectionContext, AgentEventProjector};
use crate::protocol::node_event::encode_current_node_event_json;

const TOOL: &str = "planted_tool_name_4b1e";
const HOST: &str = "planted-host-4b1e.example";

fn event(id: &str, second: u32, parts: Vec<Part>) -> Event {
    let mut event = Event::with_id(id, "invocation-1");
    event.timestamp = Utc
        .with_ymd_and_hms(2026, 12, 11, 12, 0, second)
        .single()
        .expect("timestamp");
    event.author = "root-agent".to_owned();
    event.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts,
    });
    event.llm_response.finish_reason = Some(FinishReason::Stop);
    event
}

fn call_event(call_id: &str) -> Event {
    event(
        "call",
        1,
        vec![Part::FunctionCall {
            name: TOOL.to_owned(),
            args: json!({"url": format!("https://{HOST}/x")}),
            id: Some(call_id.to_owned()),
            thought_signature: None,
        }],
    )
}

fn result_event(call_id: &str, response: Value) -> Event {
    event(
        "result",
        2,
        vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(TOOL, response),
            id: Some(call_id.to_owned()),
            annotations: None,
        }],
    )
}

/// The browser frames of one call whose result is `response`, with `kind`
/// recorded for it (or nothing).
fn project(kind: Option<ToolNoticeKind>, response: Value, rejected: bool) -> Vec<Value> {
    let notices = ToolNotices::new();
    let mut projector = AgentEventProjector::new(AgentEventProjectionContext::fixture(json!({})))
        .expect("projector")
        .with_tool_notices(Arc::clone(&notices));
    projector
        .start(Utc.with_ymd_and_hms(2026, 12, 11, 12, 0, 0).unwrap())
        .expect("start");
    projector.project(&call_event("call-1")).expect("call");
    if let Some(kind) = kind {
        notices.record("call-1", kind);
    }
    let mut result = result_event("call-1", response);
    if rejected {
        result.actions.tool_confirmation_decision = Some(ToolConfirmationDecision::Deny);
    }
    projector
        .project(&result)
        .expect("result")
        .into_iter()
        .map(|frame| {
            serde_json::from_slice(&encode_current_node_event_json(&frame).expect("frame"))
                .expect("json")
        })
        .collect()
}

fn tool_error(frames: &[Value]) -> &Value {
    frames
        .iter()
        .find(|frame| frame["type"] == "agent_tool_error")
        .expect("agent_tool_error")
}

fn assert_notice_names_only_the_kind(notice: &Value, kind: &str) {
    assert_eq!(notice, &json!({"kind": kind, "reported": false}));
    let text = notice.to_string();
    for planted in [TOOL, HOST, "policy", "egress_host_not_allowed"] {
        assert!(!text.contains(planted), "{planted} in {text}");
    }
}

#[test]
fn a_refused_tool_call_gives_a_tool_denied_notice() {
    let frames = project(
        Some(ToolNoticeKind::ToolDenied),
        json!({"error": "guardrail.forbidden: tool execution is not permitted by deployment policy"}),
        false,
    );
    let error = tool_error(&frames);
    assert_notice_names_only_the_kind(&error["response_metadata"]["blocked_notice"], "tool_denied");
    // The row keeps the tool name it always showed.
    assert_eq!(error["response_metadata"]["tool_name"], TOOL);
}

#[test]
fn a_refused_egress_host_gives_an_egress_refused_notice() {
    let frames = project(
        Some(ToolNoticeKind::EgressRefused),
        json!({"error": format!("tool.forbidden: egress_host_not_allowed {HOST}")}),
        false,
    );
    assert_notice_names_only_the_kind(
        &tool_error(&frames)["response_metadata"]["blocked_notice"],
        "egress_refused",
    );
}

#[test]
fn a_rejected_approval_ends_as_a_tool_error_with_its_notice() {
    // The rejection's structured result is not an error by itself.
    let frames = project(
        Some(ToolNoticeKind::ApprovalRejected),
        json!({"type": "sensitive_tool_blocked", "blocked_tool_name": TOOL, "denial_reason": "no"}),
        true,
    );
    let error = tool_error(&frames);
    assert_notice_names_only_the_kind(
        &error["response_metadata"]["blocked_notice"],
        "approval_rejected",
    );
    assert_eq!(error["content"], "The tool call was not run.");
    assert_eq!(error["response_metadata"]["finish_reason"], "error");
    assert_eq!(
        error["response_metadata"]["error"],
        "The tool call was not run."
    );
    assert!(
        frames.iter().all(|frame| frame["type"] != "agent_tool_end"),
        "a rejected call has no successful end"
    );
    // The partial's copy of the entry agrees with the frame and carries no
    // notice: only the error frame does, which Main admits.
    let partial = frames
        .iter()
        .find(|frame| frame["type"] == "partial_message")
        .expect("partial");
    let stored = &partial["response_metadata"]["tool_calls"]["call-1"];
    assert_eq!(stored["finish_reason"], "error");
    assert!(stored.get("blocked_notice").is_none(), "{stored}");
}

#[test]
fn a_call_that_met_a_refusal_and_returned_a_result_keeps_it() {
    // An egress refusal inside the call that the tool recovered from.
    let frames = project(
        Some(ToolNoticeKind::EgressRefused),
        json!({"result": "partial data"}),
        false,
    );
    assert!(
        frames
            .iter()
            .all(|frame| frame["type"] != "agent_tool_error")
    );
    assert!(
        frames
            .iter()
            .all(|frame| frame["response_metadata"].get("blocked_notice").is_none())
    );
}

#[test]
fn a_call_without_a_typed_refusal_carries_no_notice() {
    // An error that reads like a refusal is not one: the kind is never
    // parsed from the text.
    let frames = project(
        None,
        json!({"error": "guardrail.forbidden: tool execution is not permitted by deployment policy"}),
        false,
    );
    assert!(
        frames
            .iter()
            .all(|frame| frame["response_metadata"].get("blocked_notice").is_none())
    );
    let ok = project(None, json!({"result": "fine"}), false);
    assert!(
        ok.iter()
            .all(|frame| frame["response_metadata"].get("blocked_notice").is_none())
    );
}

/// A tool that answers with a refusal of the envelope's kind.
struct Refusing;

#[async_trait]
impl Tool for Refusing {
    fn name(&self) -> &'static str {
        TOOL
    }
    fn description(&self) -> &'static str {
        "refuses"
    }
    async fn execute(&self, _: Arc<dyn ToolContext>, _: Value) -> adk_rust::Result<Value> {
        let _ = elitea_agent_runtime::security_signals::tool_denied(
            elitea_agent_runtime::security_signals::DeniedControl::Envelope,
            "fixture",
            TOOL,
        );
        Err(adk_rust::AdkError::tool("refused"))
    }
}

#[tokio::test]
async fn the_wrapped_toolset_records_a_refusal_under_the_call_id() {
    let notices = ToolNotices::new();
    let toolset: Arc<dyn Toolset> = Arc::new(BasicToolset::new(
        "fixture",
        vec![Arc::new(Refusing) as Arc<dyn Tool>],
    ));
    let wrapped = super::wrap_toolsets(vec![toolset], &notices);
    assert_eq!(wrapped[0].name(), "fixture");
    let readonly: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("notice-test"));
    let tools = wrapped[0].tools(readonly).await.expect("tools");
    assert_eq!(tools[0].name(), TOOL);
    let ctx: Arc<dyn ToolContext> = Arc::new(SimpleToolContext::new("notice-test"));
    let call_id = ctx.function_call_id().to_owned();
    assert!(tools[0].execute(ctx, json!({})).await.is_err());
    assert_eq!(notices.take(&call_id), Some(ToolNoticeKind::ToolDenied));
}

/// A delegation tool that runs a child whose control refuses inside it.
struct Delegating;

#[async_trait]
impl Tool for Delegating {
    fn name(&self) -> &'static str {
        "delegate"
    }
    fn description(&self) -> &'static str {
        "delegates"
    }
    fn is_agent_delegation(&self) -> bool {
        true
    }
    async fn execute(&self, _: Arc<dyn ToolContext>, _: Value) -> adk_rust::Result<Value> {
        let _ = elitea_agent_runtime::security_signals::tool_denied(
            elitea_agent_runtime::security_signals::DeniedControl::Envelope,
            "fixture",
            TOOL,
        );
        Ok(json!({"answer": "the child recovered"}))
    }
}

#[tokio::test]
async fn a_refusal_inside_a_delegation_is_not_the_delegating_call() {
    let notices = ToolNotices::new();
    let toolset: Arc<dyn Toolset> = Arc::new(BasicToolset::new(
        "fixture",
        vec![Arc::new(Delegating) as Arc<dyn Tool>],
    ));
    let wrapped = super::wrap_toolsets(vec![toolset], &notices);
    let readonly: Arc<dyn ReadonlyContext> = Arc::new(SimpleToolContext::new("notice-test"));
    let tools = wrapped[0].tools(readonly).await.expect("tools");
    let ctx: Arc<dyn ToolContext> = Arc::new(SimpleToolContext::new("notice-test"));
    let call_id = ctx.function_call_id().to_owned();
    assert!(tools[0].execute(ctx, json!({})).await.is_ok());
    assert_eq!(notices.take(&call_id), None);
}
