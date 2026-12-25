use std::sync::{Arc, Mutex};

use adk_rust::agent::LlmAgentBuilder;
use adk_rust::futures::StreamExt as _;
use adk_rust::runner::Runner;
use adk_rust::session::{CreateRequest, GetRequest, InMemorySessionService, SessionService};
use adk_rust::tool::BasicToolset;
use adk_rust::{Content, Event, Part, ToolConfirmationDecision, ToolConfirmationRequest};
use serde_json::{Value, json};

use super::assembly_tests::ordinary_request;
use super::direct_hitl::{
    DirectHitlDecision, DirectHitlDecisionSet, DirectHitlError, DirectHitlErrorCode,
    ResolvedDirectHitlDecision, ResolvedDirectHitlStart, sensitive_call_identity,
};
use super::request::AgentExecutionKind;
use super::sensitive_tools::SensitiveToolCatalog;
use crate::toolkits::{
    DELEGATED_AUTHORIZATION_METADATA_KEY, DelegatedAuthorizationCatalog,
    DelegatedAuthorizationRequirement, ToolAdmissionPolicy,
    encode_delegated_authorization_requirement,
};

const AUTH_SERVER: &str = "https://mcp.example.invalid/v1/mcp";

fn pending_events(arguments: Value) -> Vec<Event> {
    pending_call_events("call-1", arguments)
}

pub(super) fn pending_call_events(call_id: &str, arguments: Value) -> Vec<Event> {
    let mut call = Event::with_id("call-event", "invocation-1");
    call.author = "elitea-agent".to_owned();
    call.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts: vec![Part::FunctionCall {
            name: "double".to_owned(),
            args: arguments.clone(),
            id: Some(call_id.to_owned()),
            thought_signature: None,
        }],
    });
    let mut confirmation = Event::with_id("confirmation-event", "invocation-1");
    confirmation.author = "elitea-agent".to_owned();
    confirmation.llm_response.interrupted = true;
    confirmation.llm_response.turn_complete = true;
    confirmation.actions.tool_confirmation = Some(ToolConfirmationRequest {
        tool_name: "double".to_owned(),
        function_call_id: Some(call_id.to_owned()),
        args: arguments,
    });
    vec![call, confirmation]
}

fn pending_authorization_events(arguments: Value) -> Vec<Event> {
    let mut events = pending_events(arguments);
    let requirement = authorization_requirement();
    events[1].provider_metadata.insert(
        DELEGATED_AUTHORIZATION_METADATA_KEY.to_owned(),
        encode_delegated_authorization_requirement(&requirement)
            .expect("authorization requirement metadata"),
    );
    events
}

fn authorization_requirement() -> DelegatedAuthorizationRequirement {
    DelegatedAuthorizationRequirement::new(
        "Remote MCP".to_owned(),
        "mcp".to_owned(),
        AUTH_SERVER.to_owned(),
        Some("https://mcp.example.invalid/.well-known/oauth-protected-resource".to_owned()),
        Some("Bearer".to_owned()),
    )
    .expect("authorization requirement")
}

#[test]
fn checkpointed_skip_survives_another_guard_without_leaking_into_a_fresh_run() {
    let arguments = json!({"value": 21});
    let mut events = pending_events(arguments.clone());
    let mut skipped = DelegatedAuthorizationCatalog::default();
    skipped
        .insert("read_first", authorization_requirement())
        .unwrap();
    skipped
        .insert("read_second", authorization_requirement())
        .unwrap();
    skipped.decline(&authorization_requirement());
    events[1].provider_metadata.insert(
        crate::toolkits::DELEGATED_AUTHORIZATION_SCOPE_KEY.to_owned(),
        skipped.encode_declined_scope().unwrap().unwrap(),
    );
    let (interrupt_id, _) =
        sensitive_call_identity("invocation-1", "call-1", "double", &arguments).unwrap();
    let decision = DirectHitlDecision::from_payload(&direct_payload("approve", "", &interrupt_id))
        .unwrap()
        .resolve(&session(events))
        .unwrap();
    let mut fresh = DelegatedAuthorizationCatalog::default();
    fresh
        .insert("read_first", authorization_requirement())
        .unwrap();
    fresh
        .insert("read_second", authorization_requirement())
        .unwrap();
    let mut resumed = fresh.clone();
    decision.restore_authorization_scope(&mut resumed);
    assert!(resumed.is_declined("read_first"));
    assert!(resumed.is_declined("read_second"));
    assert!(!fresh.is_declined("read_first"));
    assert!(!fresh.is_declined("read_second"));
}

fn direct_payload(
    action: &str,
    value: &str,
    interrupt_id: &str,
) -> super::request::AgentExecutionPayload {
    let mut request = ordinary_request(AgentExecutionKind::Adhoc);
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some(action.to_owned());
    request.payload.hitl_value = Some(value.to_owned());
    request.payload.hitl_decisions = vec![json!({
        "interrupt_id": interrupt_id,
        "tool_call_id": "call-1",
        "action": action,
        "value": value,
    })];
    request.payload
}

fn authorization_payload(
    action: &str,
    interrupt_id: &str,
) -> super::request::AgentExecutionPayload {
    let mut payload = direct_payload(action, "", interrupt_id);
    payload.hitl_decisions[0]["guardrail_type"] = json!("mcp_auth");
    if action == "authorize" {
        payload.mcp_tokens.insert(
            AUTH_SERVER.to_owned(),
            json!({"access_token": "runtime-secret"}),
        );
    } else {
        payload
            .user_declined_mcp_servers
            .push(json!({"server_url": AUTH_SERVER}));
    }
    payload
}

pub(super) fn session(events: Vec<Event>) -> FixtureSession {
    FixtureSession { events }
}

fn sensitive_catalog(read_only: bool) -> SensitiveToolCatalog {
    let runtime = json!({
        "toolkit_security": {
            "sensitive_tools": {"fixture": ["double"]},
            "sensitive_action_company_name": "Example Org"
        }
    });
    let policy = ToolAdmissionPolicy::from_runtime_config(
        runtime.as_object().expect("runtime configuration object"),
    )
    .expect("runtime policy");
    SensitiveToolCatalog::fixture(
        "double",
        policy
            .sensitive_tool("fixture", "Fixture Tools", "double")
            .expect("sensitive tool policy"),
        read_only,
    )
    .expect("sensitive catalog")
}

fn admission_error(result: Result<DirectHitlDecision, DirectHitlError>) -> DirectHitlError {
    match result {
        Ok(_) => panic!("decision admission unexpectedly succeeded"),
        Err(error) => error,
    }
}

fn decision_set_error(result: Result<DirectHitlDecisionSet, DirectHitlError>) -> DirectHitlError {
    match result {
        Ok(_) => panic!("decision-set admission unexpectedly succeeded"),
        Err(error) => error,
    }
}

fn resolution_error(
    result: Result<ResolvedDirectHitlDecision, DirectHitlError>,
) -> DirectHitlError {
    match result {
        Ok(_) => panic!("decision resolution unexpectedly succeeded"),
        Err(error) => error,
    }
}

pub(super) struct FixtureSession {
    events: Vec<Event>,
}

impl adk_rust::session::Session for FixtureSession {
    fn id(&self) -> &'static str {
        "session-1"
    }

    fn app_name(&self) -> &'static str {
        "elitea-agent-v1"
    }

    fn user_id(&self) -> &'static str {
        "user-1"
    }

    fn state(&self) -> &dyn adk_rust::session::State {
        self
    }

    fn events(&self) -> &dyn adk_rust::session::Events {
        self
    }

    fn last_update_time(&self) -> chrono::DateTime<chrono::Utc> {
        chrono::Utc::now()
    }
}

impl adk_rust::session::State for FixtureSession {
    fn get(&self, _key: &str) -> Option<Value> {
        None
    }

    fn set(&mut self, _key: String, _value: Value) {}

    fn all(&self) -> std::collections::HashMap<String, Value> {
        std::collections::HashMap::new()
    }
}

impl adk_rust::session::Events for FixtureSession {
    fn all(&self) -> Vec<Event> {
        self.events.clone()
    }

    fn len(&self) -> usize {
        self.events.len()
    }

    fn at(&self, index: usize) -> Option<&Event> {
        self.events.get(index)
    }
}

#[test]
fn direct_decision_resolves_only_the_exact_latest_persisted_call() {
    let arguments = json!({"value": 21, "api_token": "runtime-secret"});
    let events = pending_events(arguments.clone());
    let (interrupt_id, call_digest) =
        sensitive_call_identity("invocation-1", "call-1", "double", &arguments)
            .expect("call identity");
    let decision = DirectHitlDecision::from_payload(&direct_payload("approve", "", &interrupt_id))
        .expect("decision admission");
    let resolved = decision
        .resolve(&session(events))
        .expect("exact session call");

    assert_eq!(resolved.interrupt_id(), interrupt_id);
    assert_eq!(resolved.call_digest(), call_digest);
    assert_eq!(resolved.call_id(), "call-1");
    assert_eq!(resolved.tool_name(), "double");
    assert_eq!(resolved.arguments(), &arguments);
    assert_eq!(resolved.decision(), ToolConfirmationDecision::Approve);
    assert_eq!(resolved.denial_comment(), None);
    assert_eq!(
        resolved.fingerprint(),
        adk_rust::tool_call_fingerprint("double", &arguments)
    );
}

#[test]
fn delegated_authorization_accepts_only_the_frozen_configuration_token_key() {
    let arguments = json!({});
    let (interrupt_id, _) =
        sensitive_call_identity("invocation-1", "call-1", "double", &arguments).unwrap();
    let mut events = pending_authorization_events(arguments);
    let requirement = authorization_requirement()
        .with_configured_oauth(
            "https://login.example.test",
            json!({"client_id":"public-id", "configuration_uuid":"config-1"})
                .as_object()
                .unwrap(),
        )
        .unwrap();
    events[1].provider_metadata.insert(
        DELEGATED_AUTHORIZATION_METADATA_KEY.into(),
        encode_delegated_authorization_requirement(&requirement).unwrap(),
    );
    for (key, accepted) in [
        ("config-1:https://login.example.test", true),
        ("config-2:https://login.example.test", false),
    ] {
        let mut payload = authorization_payload("authorize", &interrupt_id);
        payload.mcp_tokens.clear();
        payload
            .mcp_tokens
            .insert(key.into(), json!({"access_token":"runtime-secret"}));
        let result = DirectHitlDecisionSet::from_payload(&payload)
            .unwrap()
            .resolve(&session(events.clone()));
        assert_eq!(result.is_ok(), accepted);
    }
}

#[test]
fn delegated_authorization_decision_is_bound_to_interrupt_action_and_server_authority() {
    let arguments = json!({});
    let events = pending_authorization_events(arguments.clone());
    let (interrupt_id, _) = sensitive_call_identity("invocation-1", "call-1", "double", &arguments)
        .expect("authorization identity");

    for (action, expected) in [
        ("authorize", ToolConfirmationDecision::Approve),
        ("skip", ToolConfirmationDecision::Deny),
    ] {
        let resolved =
            DirectHitlDecisionSet::from_payload(&authorization_payload(action, &interrupt_id))
                .expect("authorization decision admission")
                .resolve(&session(events.clone()))
                .expect("checkpoint-bound authorization decision");
        let ResolvedDirectHitlStart::Direct(decision) = resolved else {
            panic!("root authorization must resolve as one direct decision");
        };
        assert!(decision.is_delegated_authorization());
        assert_eq!(decision.decision(), expected);

        let mut materialized = DelegatedAuthorizationCatalog::default();
        if action == "skip" {
            materialized
                .insert("double", authorization_requirement())
                .expect("materialized authorization catalog");
        }
        decision
            .into_delegated_authorization_replay(&mut materialized)
            .expect("authorization replay");
    }

    let mut missing_token = authorization_payload("authorize", &interrupt_id);
    missing_token.mcp_tokens.clear();
    let Err(error) = DirectHitlDecisionSet::from_payload(&missing_token)
        .expect("bounded authorization decision")
        .resolve(&session(events.clone()))
    else {
        panic!("authorization without exact server authority was admitted");
    };
    assert_eq!(error.code(), DirectHitlErrorCode::StaleDecision);

    let mut sensitive_action = authorization_payload("authorize", &interrupt_id);
    sensitive_action.hitl_action = Some("approve".to_owned());
    sensitive_action.hitl_decisions[0]["action"] = json!("approve");
    let Err(error) = DirectHitlDecisionSet::from_payload(&sensitive_action)
        .expect("bounded mismatched guardrail decision")
        .resolve(&session(events))
    else {
        panic!("sensitive action was admitted for authorization guardrail");
    };
    assert_eq!(error.code(), DirectHitlErrorCode::StaleDecision);
}

#[test]
fn an_approved_effectful_call_runs_once_and_is_refused_after_its_dispatch() {
    let arguments = json!({"value": 21});
    let mut events = pending_events(arguments.clone());
    let (interrupt_id, _) = sensitive_call_identity("invocation-1", "call-1", "double", &arguments)
        .expect("call identity");
    let approve = || {
        DirectHitlDecision::from_payload(&direct_payload("approve", "", &interrupt_id))
            .expect("decision admission")
    };
    // Never dispatched: the approved effect is admitted for its one run.
    let replay = approve()
        .resolve(&session(events.clone()))
        .expect("exact session call")
        .into_direct_replay(&sensitive_catalog(false))
        .expect("an approved, never-dispatched effectful call runs");
    assert_eq!(replay.approved_call_ids(), vec!["call-1"]);

    // A continuation that persisted only its replay marker never dispatched it.
    let marker_text = format!(
        "[Elitea direct HITL {interrupt_id}] The pending tool call was approved. Continue the original request."
    );
    let mut marker = Event::with_id("resume-user", "invocation-2");
    marker.author = "user".to_owned();
    marker.llm_response.content = Some(Content::new("user").with_text(marker_text));
    events.push(marker);
    approve()
        .resolve(&session(events.clone()))
        .expect("marker-only suffix")
        .into_direct_replay(&sensitive_catalog(false))
        .expect("a marker without the replayed call is not a dispatch");

    // The replayed call is persisted before ADK runs the tool: it may have run.
    let mut call = Event::with_id("resume-call", "invocation-2");
    call.author = "elitea-agent".to_owned();
    call.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts: vec![Part::FunctionCall {
            name: "double".to_owned(),
            args: arguments.clone(),
            id: Some("call-1".to_owned()),
            thought_signature: None,
        }],
    });
    events.push(call);
    // The persisted replayed message alone is no dispatch: ADK's confirmation
    // pre-check may persist it and pause without running any tool (#1321 review
    // round 2 item 2).
    approve()
        .resolve(&session(events.clone()))
        .expect("exact call suffix")
        .into_direct_replay(&sensitive_catalog(false))
        .expect("a replayed message without a journaled dispatch runs once");
    // The journal records the dispatch before the effect: it may have run.
    events.push(crate::agents::dispatch_journal::test_dispatched_record(
        "invocation-1",
        &interrupt_id,
        "call-1",
        crate::agents::dispatch_journal::DispatchOwner::new("execution-1", 1),
    ));
    let Err(error) = approve()
        .resolve(&session(events.clone()))
        .expect("exact call suffix")
        .into_direct_replay(&sensitive_catalog(false))
    else {
        panic!("a dispatched effectful call was admitted again");
    };
    assert_eq!(error.code(), DirectHitlErrorCode::MayHaveStarted);
    // A read-only call with the same suffix still re-runs.
    approve()
        .resolve(&session(events))
        .expect("exact call suffix")
        .into_direct_replay(&sensitive_catalog(true))
        .expect("a read-only call is re-run");
}

#[test]
fn exact_partial_replay_suffix_is_restartable_but_completed_output_is_stale() {
    let arguments = json!({"value": 21});
    let mut events = pending_events(arguments.clone());
    let (interrupt_id, _) = sensitive_call_identity("invocation-1", "call-1", "double", &arguments)
        .expect("call identity");
    let marker_text = format!(
        "[Elitea direct HITL {interrupt_id}] The pending tool call was approved. Continue the original request."
    );
    let mut marker = Event::with_id("resume-user", "invocation-2");
    marker.author = "user".to_owned();
    marker.llm_response.content = Some(Content::new("user").with_text(marker_text));
    events.push(marker);
    let pending = DirectHitlDecision::from_payload(&direct_payload("approve", "", &interrupt_id))
        .expect("pending decision")
        .resolve(&session(events.clone()))
        .expect("exact marker-only suffix");
    assert!(!pending.has_persisted_result());

    let mut call = Event::with_id("resume-call", "invocation-2");
    call.author = "elitea-agent".to_owned();
    call.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts: vec![Part::FunctionCall {
            name: "double".to_owned(),
            args: arguments.clone(),
            id: Some("call-1".to_owned()),
            thought_signature: None,
        }],
    });
    events.push(call);
    let pending = DirectHitlDecision::from_payload(&direct_payload("approve", "", &interrupt_id))
        .expect("pending call decision")
        .resolve(&session(events.clone()))
        .expect("exact call suffix");
    assert!(!pending.has_persisted_result());

    let mut result = Event::with_id("resume-result", "invocation-2");
    result.author = "elitea-agent".to_owned();
    result.actions.tool_confirmation_decision = Some(ToolConfirmationDecision::Approve);
    result.llm_response.content = Some(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new("double", json!({"value": 42})),
            id: Some("call-1".to_owned()),
            annotations: None,
        }],
    });
    events.push(result);
    let completed = DirectHitlDecision::from_payload(&direct_payload("approve", "", &interrupt_id))
        .expect("completed decision")
        .resolve(&session(events.clone()))
        .expect("exact persisted result");
    assert!(completed.has_persisted_result());

    // A later continuation of the same decision appends the same marker again
    // and dies before its first model answer: the recorded result stays the
    // decision's result, so the effect is served and never re-run.
    let mut marker_again = Event::with_id("resume-user-2", "invocation-3");
    marker_again.author = "user".to_owned();
    marker_again.llm_response.content = events
        .iter()
        .find(|event| event.id == "resume-user")
        .and_then(|event| event.llm_response.content.clone());
    let mut after_second_marker = events.clone();
    after_second_marker.push(marker_again);
    let again = DirectHitlDecision::from_payload(&direct_payload("approve", "", &interrupt_id))
        .expect("second continuation decision")
        .resolve(&session(after_second_marker))
        .expect("recorded result survives a second marker");
    assert!(again.has_persisted_result());

    let mut final_output = Event::with_id("resume-final", "invocation-2");
    final_output.author = "elitea-agent".to_owned();
    final_output.llm_response.content = Some(Content::new("model").with_text("already complete"));
    events.push(final_output);
    let error = resolution_error(
        DirectHitlDecision::from_payload(&direct_payload("approve", "", &interrupt_id))
            .expect("terminal decision")
            .resolve(&session(events)),
    );
    assert_eq!(error.code(), DirectHitlErrorCode::StaleDecision);
}

#[test]
fn direct_block_comment_maps_to_deny_without_becoming_diagnostic_data() {
    let arguments = json!({"value": 21});
    let events = pending_events(arguments.clone());
    let (interrupt_id, _) = sensitive_call_identity("invocation-1", "call-1", "double", &arguments)
        .expect("call identity");
    let decision = DirectHitlDecision::from_payload(&direct_payload(
        "block_with_comment",
        "retain this record",
        &interrupt_id,
    ))
    .expect("block decision");
    let resolved = decision
        .resolve(&session(events))
        .expect("exact session call");

    assert_eq!(resolved.decision(), ToolConfirmationDecision::Deny);
    assert_eq!(resolved.denial_comment(), Some("retain this record"));
}

#[test]
fn direct_decision_rejects_stale_tampered_or_already_advanced_sessions() {
    let arguments = json!({"value": 21});
    let events = pending_events(arguments.clone());
    let (interrupt_id, _) = sensitive_call_identity("invocation-1", "call-1", "double", &arguments)
        .expect("call identity");

    let stale = resolution_error(
        DirectHitlDecision::from_payload(&direct_payload("approve", "", "hitl_e1:stale"))
            .expect("bounded stale decision")
            .resolve(&session(events.clone())),
    );
    assert_eq!(stale.code(), DirectHitlErrorCode::StaleDecision);

    let mut tampered = direct_payload("approve", "", &interrupt_id);
    tampered.hitl_decisions[0]["tool_call_id"] = json!("call-other");
    let error = resolution_error(
        DirectHitlDecision::from_payload(&tampered)
            .expect("bounded mismatched call")
            .resolve(&session(events.clone())),
    );
    assert_eq!(error.code(), DirectHitlErrorCode::StaleDecision);

    let mut advanced = events;
    let mut completed = Event::with_id("decision-event", "invocation-2");
    completed.actions.tool_confirmation_decision = Some(ToolConfirmationDecision::Deny);
    advanced.push(completed);
    let error = resolution_error(
        DirectHitlDecision::from_payload(&direct_payload("approve", "", &interrupt_id))
            .expect("decision admission")
            .resolve(&session(advanced)),
    );
    assert_eq!(error.code(), DirectHitlErrorCode::StaleDecision);
}

#[test]
fn direct_decision_admission_is_strict_and_bounded() {
    let mut missing_continue = direct_payload("approve", "", "hitl_e1:one");
    missing_continue.should_continue = false;
    assert_eq!(
        admission_error(DirectHitlDecision::from_payload(&missing_continue)).code(),
        DirectHitlErrorCode::UnsupportedCapability
    );

    let mut inconsistent = direct_payload("reject", "", "hitl_e1:one");
    inconsistent.hitl_action = Some("approve".to_owned());
    assert_eq!(
        admission_error(DirectHitlDecision::from_payload(&inconsistent)).code(),
        DirectHitlErrorCode::InvalidInput
    );

    let mut missing_scalar_value = direct_payload("approve", "", "hitl_e1:one");
    missing_scalar_value.hitl_value = None;
    assert_eq!(
        admission_error(DirectHitlDecision::from_payload(&missing_scalar_value)).code(),
        DirectHitlErrorCode::InvalidInput
    );

    let mut unknown = direct_payload("approve", "", "hitl_e1:one");
    unknown.hitl_decisions[0]["extra"] = json!(true);
    assert_eq!(
        admission_error(DirectHitlDecision::from_payload(&unknown)).code(),
        DirectHitlErrorCode::InvalidInput
    );

    let oversized_comment = "x".repeat(2_001);
    assert_eq!(
        admission_error(DirectHitlDecision::from_payload(&direct_payload(
            "block_with_comment",
            &oversized_comment,
            "hitl_e1:one",
        )))
        .code(),
        DirectHitlErrorCode::InvalidInput
    );
}

#[test]
fn parallel_decision_set_is_bounded_unique_and_has_no_scalar_alias() {
    let mut payload = direct_payload("approve", "", "hitl_e1:one");
    payload.hitl_action = None;
    payload.hitl_value = None;
    payload.hitl_decisions.push(json!({
        "interrupt_id": "hitl_e1:two",
        "tool_call_id": "call-1",
        "action": "block_with_comment",
        "value": "retain this record",
    }));
    DirectHitlDecisionSet::from_payload(&payload).expect("parallel decision set");

    payload.hitl_action = Some("approve".to_owned());
    assert_eq!(
        decision_set_error(DirectHitlDecisionSet::from_payload(&payload)).code(),
        DirectHitlErrorCode::InvalidInput
    );
    payload.hitl_action = None;
    payload.hitl_decisions[1]["interrupt_id"] = json!("hitl_e1:one");
    assert_eq!(
        decision_set_error(DirectHitlDecisionSet::from_payload(&payload)).code(),
        DirectHitlErrorCode::InvalidInput
    );

    payload.hitl_decisions = (0..17)
        .map(|ordinal| {
            json!({
                "interrupt_id": format!("hitl_e1:{ordinal}"),
                "tool_call_id": "call-1",
                "action": "approve",
                "value": "",
            })
        })
        .collect();
    assert_eq!(
        decision_set_error(DirectHitlDecisionSet::from_payload(&payload)).code(),
        DirectHitlErrorCode::UnsupportedCapability
    );
}

// ─────────────────────────────────────────────────────────────────────────────
// A MESSAGE THAT MADE SEVERAL CALLS IS RESUMED AS A MESSAGE (#948, #949)
// ─────────────────────────────────────────────────────────────────────────────
//
// ADK's confirmation pre-check (`llm_agent.rs`) breaks out of its scan at the
// FIRST call that needs a decision and returns before any tool of that message
// is dispatched — so a pause abandons the whole assistant message, not just the
// sensitive call in it. The replay therefore has to re-emit the whole message.

/// One model event with `calls`, then a confirmation for `confirm`.
fn multi_call_events(calls: &[(&str, &str, Value)], confirm: usize) -> Vec<Event> {
    let mut call = Event::with_id("call-event", "invocation-1");
    call.author = "elitea-agent".to_owned();
    call.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts: calls
            .iter()
            .map(|(call_id, tool_name, arguments)| Part::FunctionCall {
                name: (*tool_name).to_owned(),
                args: arguments.clone(),
                id: Some((*call_id).to_owned()),
                thought_signature: None,
            })
            .collect(),
    });
    let (call_id, tool_name, arguments) = &calls[confirm];
    let mut confirmation = Event::with_id("confirmation-event", "invocation-1");
    confirmation.author = "elitea-agent".to_owned();
    confirmation.llm_response.interrupted = true;
    confirmation.llm_response.turn_complete = true;
    confirmation.actions.tool_confirmation = Some(ToolConfirmationRequest {
        tool_name: (*tool_name).to_owned(),
        function_call_id: Some((*call_id).to_owned()),
        args: arguments.clone(),
    });
    vec![call, confirmation]
}

fn multi_call_payload(
    action: &str,
    value: &str,
    interrupt_id: &str,
    call_id: &str,
) -> super::request::AgentExecutionPayload {
    let mut payload = direct_payload(action, value, interrupt_id);
    payload.hitl_decisions[0]["tool_call_id"] = json!(call_id);
    payload
}

/// A catalogue naming every tool in `tool_names` sensitive.
fn sensitive_catalog_for(tool_names: &[&str], read_only: bool) -> SensitiveToolCatalog {
    let runtime = json!({
        "toolkit_security": {
            "sensitive_tools": {"fixture": tool_names},
            "sensitive_action_company_name": "Example Org"
        }
    });
    let policy = ToolAdmissionPolicy::from_runtime_config(
        runtime.as_object().expect("runtime configuration object"),
    )
    .expect("runtime policy");
    let mut catalog = SensitiveToolCatalog::default();
    for tool_name in tool_names {
        catalog
            .merge(
                SensitiveToolCatalog::fixture(
                    tool_name,
                    policy
                        .sensitive_tool("fixture", "Fixture Tools", tool_name)
                        .expect("sensitive tool policy"),
                    read_only,
                )
                .expect("sensitive catalog"),
            )
            .expect("merged catalog");
    }
    catalog
}

struct NeverCalledLlm;

#[async_trait::async_trait]
impl adk_rust::Llm for NeverCalledLlm {
    fn name(&self) -> &'static str {
        "fixture-model"
    }

    async fn generate_content(
        &self,
        _request: adk_rust::LlmRequest,
        _stream: bool,
    ) -> adk_rust::Result<adk_rust::LlmResponseStream> {
        Err(adk_rust::AdkError::agent(
            "the replay must not reach the provider on its first generation",
        ))
    }
}

/// The request ADK hands the replay model: the paused message still pending.
fn replay_request(calls: &[(&str, &str, Value)]) -> adk_rust::LlmRequest {
    adk_rust::LlmRequest {
        model: "fixture-model".to_owned(),
        contents: vec![Content {
            role: "model".to_owned(),
            parts: calls
                .iter()
                .map(|(call_id, tool_name, arguments)| Part::FunctionCall {
                    name: (*tool_name).to_owned(),
                    args: arguments.clone(),
                    id: Some((*call_id).to_owned()),
                    thought_signature: None,
                })
                .collect(),
        }],
        config: None,
        tools: calls
            .iter()
            .map(|(_, tool_name, _)| ((*tool_name).to_owned(), json!({"description": "fixture"})))
            .collect(),
        previous_response_id: None,
    }
}

/// The function calls one generation of `model` emits.
async fn emitted_calls(model: &dyn adk_rust::Llm, request: adk_rust::LlmRequest) -> Vec<String> {
    use adk_rust::futures::StreamExt as _;

    let mut stream = model
        .generate_content(request, false)
        .await
        .expect("replay generation");
    let mut emitted = Vec::new();
    while let Some(response) = stream.next().await {
        let response = response.expect("replay response");
        let Some(content) = response.content else {
            continue;
        };
        for part in content.parts {
            if let Part::FunctionCall { id: Some(id), .. } = part {
                emitted.push(id);
            }
        }
    }
    emitted
}

#[tokio::test]
async fn blocking_one_sensitive_call_replays_the_non_sensitive_call_beside_it() {
    // ELITEA-1001 (#949): the non-sensitive call of a two-call message was
    // never dispatched, because the replay re-emitted ONLY the decided call.
    let sensitive = json!({"value": 21});
    let ordinary = json!({"topic": "status"});
    let calls = [
        ("call-1", "status", ordinary.clone()),
        ("call-2", "double", sensitive.clone()),
    ];
    let events = multi_call_events(&calls, 1);
    let (interrupt_id, _) = sensitive_call_identity("invocation-1", "call-2", "double", &sensitive)
        .expect("call identity");
    let resolved = DirectHitlDecision::from_payload(&multi_call_payload(
        "block_with_comment",
        "not this one",
        &interrupt_id,
        "call-2",
    ))
    .expect("decision admission")
    .resolve(&session(events))
    .expect("exact session call");

    let replay = resolved
        .into_direct_replay(&sensitive_catalog_for(&["double"], false))
        .expect("blocked replay");
    assert_eq!(replay.replay_call_ids(), vec!["call-1", "call-2"]);
    // Only the declined call is answered locally; the other one still runs.
    assert_eq!(replay.blocked_calls(), vec![("call-2", "not this one")]);
    assert_eq!(replay.approved_call_ids(), vec!["call-2"]);

    let prepared = replay.bind(std::sync::Arc::new(NeverCalledLlm));
    assert_eq!(
        emitted_calls(prepared.model().as_ref(), replay_request(&calls)).await,
        vec!["call-1".to_owned(), "call-2".to_owned()],
        "the replay dropped the call the user never decided about"
    );
}

#[tokio::test]
async fn a_second_sensitive_call_keeps_the_first_decision_and_is_offered_on_its_own() {
    // ELITEA-1003 (#948): both calls are sensitive, so ADK pauses on the first
    // one, and the SECOND resume must still carry the first decision — an
    // omitted decision would raise the very same card again.
    let first = json!({"value": 21});
    let second = json!({"value": 42});
    let calls = [
        ("call-1", "double", first.clone()),
        ("call-2", "triple", second.clone()),
    ];
    let mut events = multi_call_events(&calls, 0);
    let (first_interrupt, _) = sensitive_call_identity("invocation-1", "call-1", "double", &first)
        .expect("first call identity");

    // ── Resume one: the first card is approved. ─────────────────────────────
    let replay = DirectHitlDecision::from_payload(&multi_call_payload(
        "approve",
        "",
        &first_interrupt,
        "call-1",
    ))
    .expect("first decision admission")
    .resolve(&session(events.clone()))
    .expect("first exact session call")
    .into_direct_replay(&sensitive_catalog_for(&["double", "triple"], true))
    .expect("first replay");
    assert_eq!(replay.replay_call_ids(), vec!["call-1", "call-2"]);
    assert_eq!(replay.blocked_calls(), [] as [(&str, &str); 0]);
    assert_eq!(
        replay.approved_call_ids(),
        vec!["call-1"],
        "the undecided sensitive call must stay undecided so ADK raises its own card"
    );

    // ── What that resume persists: the marker, the replayed message, and the
    //    second call's own confirmation. ─────────────────────────────────────
    let mut marker = Event::with_id("resume-user", "invocation-2");
    marker.author = "user".to_owned();
    marker.llm_response.content = Some(Content::new("user").with_text(format!(
        "[Elitea direct HITL {first_interrupt}] The pending tool call was approved. Continue the original request."
    )));
    events.push(marker);
    let mut replayed = multi_call_events(&calls, 1);
    for event in &mut replayed {
        event.invocation_id = "invocation-2".to_owned();
    }
    events.extend(replayed);

    // ── Resume two: the second card, decided on its own interrupt id. ───────
    let (second_interrupt, _) =
        sensitive_call_identity("invocation-2", "call-2", "triple", &second)
            .expect("second call identity");
    assert_ne!(
        first_interrupt, second_interrupt,
        "two pauses that share an interrupt id cannot be decided independently"
    );
    let replay = DirectHitlDecision::from_payload(&multi_call_payload(
        "reject",
        "",
        &second_interrupt,
        "call-2",
    ))
    .expect("second decision admission")
    .resolve(&session(events))
    .expect("second exact session call")
    .into_direct_replay(&sensitive_catalog_for(&["double", "triple"], true))
    .expect("second replay");
    assert_eq!(replay.replay_call_ids(), vec!["call-1", "call-2"]);
    assert_eq!(replay.blocked_calls(), vec![("call-2", "denied by user")]);
    let mut approved = replay.approved_call_ids();
    approved.sort_unstable();
    assert_eq!(
        approved,
        vec!["call-1", "call-2"],
        "the first card's approval was lost, so ADK would raise it a second time"
    );

    let prepared = replay.bind(std::sync::Arc::new(NeverCalledLlm));
    assert_eq!(prepared.confirmed_call_ids(), vec!["call-1", "call-2"]);
}

#[test]
fn same_tool_siblings_need_separate_decisions_even_with_identical_arguments() {
    let first = json!({"value": 21});
    for second in [first.clone(), json!({"value": 42})] {
        let calls = [
            ("call-1", "double", first.clone()),
            ("call-2", "double", second),
        ];
        let events = multi_call_events(&calls, 0);
        let (interrupt_id, _) = sensitive_call_identity("invocation-1", "call-1", "double", &first)
            .expect("call identity");
        for (action, comment) in [("approve", ""), ("block_with_comment", "stop")] {
            let replay = DirectHitlDecision::from_payload(&multi_call_payload(
                action,
                comment,
                &interrupt_id,
                "call-1",
            ))
            .expect("decision admission")
            .resolve(&session(events.clone()))
            .expect("exact session call")
            .into_direct_replay(&sensitive_catalog(true))
            .expect("exact call replay");
            assert_eq!(replay.replay_call_ids(), vec!["call-1", "call-2"]);
            assert_eq!(replay.approved_call_ids(), vec!["call-1"]);
            assert_eq!(
                replay.blocked_calls(),
                if action == "approve" {
                    Vec::new()
                } else {
                    vec![("call-1", "stop")]
                },
                "a denial must replace only the decided invocation"
            );
        }
    }
}

struct SameToolReplayFixture {
    sessions: Arc<InMemorySessionService>,
    calls: Arc<Mutex<Vec<(String, Value)>>>,
    requests: Arc<Mutex<Vec<adk_rust::LlmRequest>>>,
}

impl SameToolReplayFixture {
    async fn new(second_arguments: Value) -> Self {
        let sessions = Arc::new(InMemorySessionService::new());
        sessions
            .create(CreateRequest {
                app_name: "elitea-agent-v1".to_owned(),
                user_id: "user-1".to_owned(),
                session_id: Some("session-1".to_owned()),
                state: std::collections::HashMap::new(),
            })
            .await
            .expect("fixture session");
        let calls = [
            ("call-1", "double", json!({"value": 21})),
            ("call-2", "double", second_arguments),
        ];
        for event in multi_call_events(&calls, 0) {
            sessions
                .append_event("session-1", event)
                .await
                .expect("persisted initial pause");
        }
        Self {
            sessions,
            calls: Arc::default(),
            requests: Arc::default(),
        }
    }

    async fn stored_session(&self) -> Box<dyn adk_rust::session::Session> {
        self.sessions
            .get(GetRequest {
                app_name: "elitea-agent-v1".to_owned(),
                user_id: "user-1".to_owned(),
                session_id: "session-1".to_owned(),
                num_recent_events: None,
                after: None,
            })
            .await
            .expect("persisted replay session")
    }

    async fn resume(&self, call_id: &str, action: &str) -> (String, Vec<Event>) {
        let stored = self.stored_session().await;
        let events = stored.events().all();
        let confirmation = events.last().expect("pending confirmation");
        let request = confirmation
            .actions
            .tool_confirmation
            .as_ref()
            .expect("pending card");
        assert_eq!(request.function_call_id.as_deref(), Some(call_id));
        let (interrupt_id, _) = sensitive_call_identity(
            &confirmation.invocation_id,
            call_id,
            &request.tool_name,
            &request.args,
        )
        .expect("pending card identity");
        let replay = DirectHitlDecision::from_payload(&multi_call_payload(
            action,
            "",
            &interrupt_id,
            call_id,
        ))
        .expect("exact decision")
        .resolve(stored.as_ref())
        .expect("persisted decision resolution")
        .into_direct_replay(&sensitive_catalog(true))
        .expect("read-only replay");
        let tool: Arc<dyn adk_rust::Tool> = Arc::new(RecordedDoubleTool {
            calls: Arc::clone(&self.calls),
        });
        let prepared = replay.bind(Arc::new(ReplayFinalLlm {
            requests: Arc::clone(&self.requests),
        }));
        let (model, input, toolsets) = prepared
            .into_parts(
                vec![Arc::new(BasicToolset::new("fixture-tools", vec![tool]))],
                None,
                crate::agents::dispatch_journal::JournalOutcomes::ByRunner,
                &sensitive_catalog(true),
            )
            .expect("a read-only replay needs no journal");
        let mut agent = LlmAgentBuilder::new("elitea-agent")
            .model(model)
            .require_tool_confirmation("double");
        for toolset in toolsets {
            agent = agent.toolset(toolset);
        }
        let (user_content, run_config) = input.into_parts();
        let runner = Runner::builder()
            .app_name("elitea-agent-v1")
            .agent(Arc::new(agent.build().expect("replay agent")))
            .session_service(self.sessions.clone())
            .run_config(run_config)
            .build()
            .expect("replay runner")
            // As `NativeAgentInvocation::start` configures every worker run.
            .with_unanswered_tool_calls_kept(true);
        let mut stream = runner
            .run(
                adk_rust::UserId::new("user-1").expect("user identity"),
                adk_rust::SessionId::new("session-1").expect("session identity"),
                user_content,
            )
            .await
            .expect("replay stream");
        let mut emitted = Vec::new();
        while let Some(event) = stream.next().await {
            emitted.push(event.expect("replay event"));
        }
        (interrupt_id, emitted)
    }
}

struct RecordedDoubleTool {
    calls: Arc<Mutex<Vec<(String, Value)>>>,
}

#[async_trait::async_trait]
impl adk_rust::Tool for RecordedDoubleTool {
    fn name(&self) -> &'static str {
        "double"
    }

    fn description(&self) -> &'static str {
        "Double one integer."
    }

    fn is_read_only(&self) -> bool {
        true
    }

    async fn execute(
        &self,
        context: Arc<dyn adk_rust::ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        let value = arguments["value"]
            .as_i64()
            .ok_or_else(|| adk_rust::AdkError::agent("fixture integer missing"))?;
        self.calls
            .lock()
            .map_err(|_| adk_rust::AdkError::agent("fixture call lock failed"))?
            .push((context.function_call_id().to_owned(), arguments));
        Ok(json!({"value": value * 2}))
    }
}

struct ReplayFinalLlm {
    requests: Arc<Mutex<Vec<adk_rust::LlmRequest>>>,
}

#[async_trait::async_trait]
impl adk_rust::Llm for ReplayFinalLlm {
    fn name(&self) -> &'static str {
        "fixture-model"
    }

    async fn generate_content(
        &self,
        request: adk_rust::LlmRequest,
        _stream: bool,
    ) -> adk_rust::Result<adk_rust::LlmResponseStream> {
        self.requests
            .lock()
            .map_err(|_| adk_rust::AdkError::agent("fixture request lock failed"))?
            .push(request);
        Ok(Box::pin(adk_rust::futures::stream::once(async {
            Ok(adk_rust::LlmResponse::new(
                Content::new("model").with_text("Both calls completed."),
            ))
        })))
    }
}

async fn finish_same_tool_replay(
    fixture: &SameToolReplayFixture,
    first_action: &str,
    second_action: &str,
    second_arguments: &Value,
) -> Vec<Event> {
    let (first_interrupt, first_run) = fixture.resume("call-1", first_action).await;
    let cards = first_run
        .iter()
        .filter_map(|event| event.actions.tool_confirmation.as_ref())
        .collect::<Vec<_>>();
    assert_eq!(cards.len(), 1);
    assert_eq!(cards[0].function_call_id.as_deref(), Some("call-2"));
    assert_eq!(cards[0].args, *second_arguments);
    // ADK pre-checks the whole message before dispatching any tool.
    assert!(fixture.calls.lock().expect("recorded calls").is_empty());
    assert!(
        fixture
            .requests
            .lock()
            .expect("provider requests")
            .is_empty()
    );
    let (second_interrupt, second_run) = fixture.resume("call-2", second_action).await;
    assert_ne!(first_interrupt, second_interrupt);
    assert!(
        second_run
            .iter()
            .all(|event| event.actions.tool_confirmation.is_none())
    );
    assert_eq!(fixture.requests.lock().expect("provider requests").len(), 1);
    second_run
}

fn assert_same_tool_results(fixture: &SameToolReplayFixture, expected: &[(&str, Value)]) {
    let requests = fixture.requests.lock().expect("provider requests");
    let responses = requests[0]
        .contents
        .iter()
        .flat_map(|content| &content.parts)
        .filter_map(|part| match part {
            Part::FunctionResponse {
                function_response,
                id: Some(id),
                ..
            } => Some((id.as_str(), &function_response.response)),
            _ => None,
        })
        .collect::<Vec<_>>();
    assert_eq!(responses.len(), 2);
    for (call_id, response) in expected {
        assert_eq!(
            responses.iter().filter(|(id, _)| id == call_id).count(),
            1,
            "each call has exactly one result in provider history"
        );
        assert_eq!(
            responses.iter().find(|(id, _)| id == call_id).unwrap().1,
            response
        );
    }
}

#[tokio::test]
async fn same_tool_siblings_pause_separately_then_execute_once() {
    for second_arguments in [json!({"value": 21}), json!({"value": 42})] {
        let fixture = SameToolReplayFixture::new(second_arguments.clone()).await;
        let final_run =
            finish_same_tool_replay(&fixture, "approve", "approve", &second_arguments).await;
        assert_eq!(
            *fixture.calls.lock().expect("recorded calls"),
            vec![
                ("call-1".to_owned(), json!({"value": 21})),
                ("call-2".to_owned(), second_arguments.clone()),
            ],
            "each distinct approved invocation executes exactly once"
        );
        let second_result = second_arguments["value"].as_i64().unwrap() * 2;
        assert_same_tool_results(
            &fixture,
            &[
                ("call-1", json!({"value": 42})),
                ("call-2", json!({"value": second_result})),
            ],
        );
        assert!(final_run.iter().any(|event| {
            event.content().is_some_and(|content| {
                content.parts
                    == Content::new("model")
                        .with_text("Both calls completed.")
                        .parts
            })
        }));
        let stored = fixture.stored_session().await;
        assert_eq!(
            stored
                .events()
                .all()
                .iter()
                .flat_map(Event::tool_results)
                .count(),
            2,
            "results persist once across both resumes"
        );
    }
}

#[tokio::test]
async fn same_tool_sibling_denials_stay_bound_to_their_call_ids() {
    let second_arguments = json!({"value": 42});
    for (first_action, second_action, approved_id, approved_arguments, blocked_id) in [
        (
            "reject",
            "approve",
            "call-2",
            second_arguments.clone(),
            "call-1",
        ),
        (
            "approve",
            "reject",
            "call-1",
            json!({"value": 21}),
            "call-2",
        ),
    ] {
        let fixture = SameToolReplayFixture::new(second_arguments.clone()).await;
        let final_run =
            finish_same_tool_replay(&fixture, first_action, second_action, &second_arguments).await;
        assert_eq!(
            *fixture.calls.lock().expect("recorded calls"),
            vec![(approved_id.to_owned(), approved_arguments.clone())],
            "denial blocks only its invocation; the approved sibling runs once"
        );
        let blocked = super::direct_hitl::blocked_tool_result(
            "double",
            "Fixture Tools",
            "fixture",
            "Fixture Tools.double",
            None,
        );
        let approved_result = approved_arguments["value"].as_i64().unwrap() * 2;
        assert_same_tool_results(
            &fixture,
            &[
                (blocked_id, blocked),
                (approved_id, json!({"value": approved_result})),
            ],
        );
        let denied = final_run
            .iter()
            .filter(|event| {
                event.actions.tool_confirmation_decision == Some(ToolConfirmationDecision::Deny)
            })
            .flat_map(Event::tool_results)
            .collect::<Vec<_>>();
        assert_eq!(denied.len(), 1);
        assert_eq!(denied[0].call_id, Some(blocked_id));
    }
}

#[test]
fn a_denial_comment_survives_into_the_next_resume_of_the_same_message() {
    // The marker is the only place an earlier card's comment survives, so the
    // SECOND resume's reconstruction of the first blocked result reads it back.
    let first = json!({"value": 21});
    let second = json!({"value": 42});
    let calls = [
        ("call-1", "double", first.clone()),
        ("call-2", "triple", second.clone()),
    ];
    let mut events = multi_call_events(&calls, 0);
    let (first_interrupt, _) = sensitive_call_identity("invocation-1", "call-1", "double", &first)
        .expect("first call identity");
    let mut marker = Event::with_id("resume-user", "invocation-2");
    marker.author = "user".to_owned();
    marker.llm_response.content = Some(Content::new("user").with_text(format!(
        "[Elitea direct HITL {first_interrupt}] The pending tool call was rejected. Continue without executing it. Reviewer comment: not on my watch"
    )));
    events.push(marker);
    let mut replayed = multi_call_events(&calls, 1);
    for event in &mut replayed {
        event.invocation_id = "invocation-2".to_owned();
    }
    events.extend(replayed);

    let (second_interrupt, _) =
        sensitive_call_identity("invocation-2", "call-2", "triple", &second)
            .expect("second call identity");
    let replay = DirectHitlDecision::from_payload(&multi_call_payload(
        "approve",
        "",
        &second_interrupt,
        "call-2",
    ))
    .expect("second decision admission")
    .resolve(&session(events))
    .expect("second exact session call")
    .into_direct_replay(&sensitive_catalog_for(&["double", "triple"], true))
    .expect("second replay");
    assert_eq!(
        replay.blocked_calls(),
        vec![("call-1", "not on my watch")],
        "the first card's own words were lost on the way to the second resume"
    );
}

/// The cloud workspace's sandbox, as the HITL gate sees it: a destructive
/// command is classified as asked; every call is recorded with whether it
/// arrived approved.
#[derive(Default)]
pub(super) struct GateSandbox {
    pub(super) calls: Mutex<Vec<(String, Value, bool)>>,
}

#[async_trait::async_trait]
impl crate::workspace_run::sandbox::WorkspaceSandbox for GateSandbox {
    async fn push_tree(
        &self,
        _worktree: &std::path::Path,
    ) -> Result<(), crate::workspace_run::sandbox::SandboxRunError> {
        Ok(())
    }

    async fn call_tool(
        &self,
        tool: &str,
        call_id: &str,
        args: Value,
    ) -> Result<Value, crate::workspace_run::sandbox::SandboxRunError> {
        self.call_tool_approved(tool, call_id, args, false).await
    }

    async fn call_tool_approved(
        &self,
        _tool: &str,
        call_id: &str,
        args: Value,
        approved: bool,
    ) -> Result<Value, crate::workspace_run::sandbox::SandboxRunError> {
        let mut calls = self.calls.lock().expect("calls");
        calls.push((call_id.to_owned(), args, approved));
        // Each run answers differently, so a test can tell which run a
        // result came from.
        Ok(json!({"status": "ok", "run": calls.len()}))
    }

    async fn classify_command(
        &self,
        command: &str,
        _cwd: Option<&str>,
    ) -> Result<bool, crate::workspace_run::sandbox::SandboxRunError> {
        Ok(command.starts_with("rm -rf") || command.starts_with("git push"))
    }

    async fn pull_tree(
        &self,
        _worktree: &std::path::Path,
    ) -> Result<(), crate::workspace_run::sandbox::SandboxRunError> {
        Ok(())
    }

    async fn destroy(&self) -> Result<(), crate::workspace_run::sandbox::SandboxRunError> {
        Ok(())
    }
}

/// The model's one call, then a final text once results are back.
pub(super) struct CommandLlm {
    pub(super) command: String,
    pub(super) turns: Mutex<u32>,
}

#[async_trait::async_trait]
impl adk_rust::Llm for CommandLlm {
    fn name(&self) -> &'static str {
        "fixture-model"
    }

    async fn generate_content(
        &self,
        _request: adk_rust::LlmRequest,
        _stream: bool,
    ) -> adk_rust::Result<adk_rust::LlmResponseStream> {
        let mut turns = self.turns.lock().expect("turns");
        *turns += 1;
        let content = if *turns == 1 {
            Content {
                role: "model".to_owned(),
                parts: vec![Part::FunctionCall {
                    name: "run_command".to_owned(),
                    args: json!({"command": self.command}),
                    id: Some("call-1".to_owned()),
                    thought_signature: None,
                }],
            }
        } else {
            Content::new("model").with_text("done")
        };
        Ok(Box::pin(adk_rust::futures::stream::once(async move {
            Ok(adk_rust::LlmResponse::new(content))
        })))
    }
}

async fn workspace_turn(
    sessions: Arc<InMemorySessionService>,
    model: Arc<dyn adk_rust::Llm>,
    sandbox: Arc<GateSandbox>,
    run_config: adk_rust::RunConfig,
    user_content: Content,
) -> Vec<Event> {
    let sandbox: Arc<dyn crate::workspace_run::sandbox::WorkspaceSandbox> = sandbox;
    let gate = Arc::new(crate::workspace_run::tools::WorkspaceCommandGate::new(
        Arc::clone(&sandbox),
    ));
    let agent = LlmAgentBuilder::new("elitea-agent")
        .model(model)
        .toolset(crate::workspace_run::tools::provider(sandbox, true).toolset())
        .tool_call_confirmation(gate)
        .build()
        .expect("agent");
    let runner = Runner::builder()
        .app_name("elitea-agent-v1")
        .agent(Arc::new(agent))
        .session_service(sessions)
        .run_config(run_config)
        .build()
        .expect("runner")
        // As `NativeAgentInvocation::start` configures every worker run.
        .with_unanswered_tool_calls_kept(true);
    let mut stream = runner
        .run(
            adk_rust::UserId::new("user-1").expect("user"),
            adk_rust::SessionId::new("session-1").expect("session"),
            user_content,
        )
        .await
        .expect("stream");
    let mut events = Vec::new();
    while let Some(event) = stream.next().await {
        events.push(event.expect("event"));
    }
    events
}

async fn workspace_sessions() -> Arc<InMemorySessionService> {
    let sessions = Arc::new(InMemorySessionService::new());
    sessions
        .create(CreateRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: Some("session-1".to_owned()),
            state: std::collections::HashMap::new(),
        })
        .await
        .expect("session");
    sessions
}

/// Item 2 (ADR-0034 decision 9, ADR-0029 addendum item 3): a destructive
/// `run_command` in the cloud is a HITL interrupt BEFORE anything runs; the
/// approved call replays in the continuation and reaches the runner marked
/// approved; a routine command never asks. The workspace command's catalog
/// entry is conditional (not a name-wide confirmation) and replays approved.
#[tokio::test]
#[allow(
    clippy::too_many_lines,
    reason = "one pause and its resume, end to end"
)]
async fn a_destructive_workspace_command_pauses_for_approval_and_replays_approved() {
    // Routine: runs, unasked, unapproved.
    let routine = Arc::new(GateSandbox::default());
    let events = workspace_turn(
        workspace_sessions().await,
        Arc::new(CommandLlm {
            command: "cargo test".to_owned(),
            turns: Mutex::new(0),
        }),
        Arc::clone(&routine),
        adk_rust::RunConfig::default(),
        Content::new("user").with_text("test it"),
    )
    .await;
    assert!(
        events
            .iter()
            .all(|event| event.actions.tool_confirmation.is_none())
    );
    assert_eq!(routine.calls.lock().expect("calls").len(), 1);
    assert!(!routine.calls.lock().expect("calls")[0].2);

    // Destructive: an interrupt, and the runner never saw the call.
    let sessions = workspace_sessions().await;
    let sandbox = Arc::new(GateSandbox::default());
    let events = workspace_turn(
        Arc::clone(&sessions),
        Arc::new(CommandLlm {
            command: "rm -rf build".to_owned(),
            turns: Mutex::new(0),
        }),
        Arc::clone(&sandbox),
        adk_rust::RunConfig::default(),
        Content::new("user").with_text("clean up"),
    )
    .await;
    let card = events
        .iter()
        .find_map(|event| event.actions.tool_confirmation.as_ref())
        .expect("a HITL interrupt");
    assert_eq!(card.tool_name, "run_command");
    assert_eq!(card.function_call_id.as_deref(), Some("call-1"));
    assert!(
        sandbox.calls.lock().expect("calls").is_empty(),
        "nothing ran"
    );

    // The catalog the worker composes for a workspace turn.
    let catalog = SensitiveToolCatalog::default()
        .with_workspace_command()
        .expect("workspace catalog");
    assert_eq!(
        catalog.tool_names().count(),
        0,
        "not a name-wide confirmation"
    );
    // An effectful command: its approval runs it once (no read-only gate).
    assert_eq!(catalog.is_read_only("run_command"), Some(false));
    assert!(catalog.policy_for("run_command").is_some());

    // The person approves: the continuation replays the call, approved.
    let stored = sessions
        .get(GetRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("stored");
    let all = stored.events().all();
    let confirmation = all
        .iter()
        .rev()
        .find(|event| event.actions.tool_confirmation.is_some())
        .expect("persisted card");
    let request = confirmation
        .actions
        .tool_confirmation
        .as_ref()
        .expect("card");
    let (interrupt_id, _) = sensitive_call_identity(
        &confirmation.invocation_id,
        "call-1",
        &request.tool_name,
        &request.args,
    )
    .expect("identity");
    let replay = DirectHitlDecision::from_payload(&multi_call_payload(
        "approve",
        "",
        &interrupt_id,
        "call-1",
    ))
    .expect("decision")
    .resolve(stored.as_ref())
    .expect("resolved")
    .into_direct_replay(&catalog)
    .expect("an approved workspace command replays");
    let prepared = replay.bind(Arc::new(CommandLlm {
        command: "unused".to_owned(),
        turns: Mutex::new(1),
    }));
    let (model, input, _) = prepared
        .into_parts(
            Vec::new(),
            None,
            crate::agents::dispatch_journal::JournalOutcomes::ByRunner,
            &catalog,
        )
        .expect("the workspace command needs no journal");
    let (user_content, run_config) = input.into_parts();
    let resumed = workspace_turn(
        Arc::clone(&sessions),
        model,
        Arc::clone(&sandbox),
        run_config,
        user_content,
    )
    .await;
    assert!(
        resumed
            .iter()
            .all(|event| event.actions.tool_confirmation.is_none())
    );
    let calls = sandbox.calls.lock().expect("calls").clone();
    assert_eq!(calls.len(), 1, "{calls:?}");
    assert_eq!(calls[0].0, "call-1");
    assert_eq!(calls[0].1["command"], "rm -rf build");
    assert!(calls[0].2, "the runner is told the person approved it");
}

/// A session store that loses the persist of the `call-1` tool result once
/// when armed: the approved command ran, then the turn failed before ADK
/// stored the result (a crash, a lost lease, a database error).
pub(super) struct ResultLossSessions {
    pub(super) inner: Arc<dyn SessionService>,
    pub(super) armed: std::sync::atomic::AtomicBool,
}

impl ResultLossSessions {
    pub(super) fn drops(&self, event: &Event) -> bool {
        event
            .tool_results()
            .iter()
            .any(|result| result.call_id == Some("call-1"))
            && self.armed.swap(false, std::sync::atomic::Ordering::SeqCst)
    }
}

#[async_trait::async_trait]
impl SessionService for ResultLossSessions {
    async fn create(
        &self,
        req: CreateRequest,
    ) -> adk_rust::Result<Box<dyn adk_rust::session::Session>> {
        self.inner.create(req).await
    }

    async fn get(&self, req: GetRequest) -> adk_rust::Result<Box<dyn adk_rust::session::Session>> {
        self.inner.get(req).await
    }

    async fn list(
        &self,
        req: adk_rust::session::ListRequest,
    ) -> adk_rust::Result<Vec<Box<dyn adk_rust::session::Session>>> {
        self.inner.list(req).await
    }

    async fn delete(&self, req: adk_rust::session::DeleteRequest) -> adk_rust::Result<()> {
        self.inner.delete(req).await
    }

    async fn append_event(&self, session_id: &str, event: Event) -> adk_rust::Result<()> {
        if self.drops(&event) {
            return Err(adk_rust::AdkError::session("injected: the result was lost"));
        }
        self.inner.append_event(session_id, event).await
    }

    async fn append_event_for_identity(
        &self,
        req: adk_rust::session::AppendEventRequest,
    ) -> adk_rust::Result<()> {
        if self.drops(&req.event) {
            return Err(adk_rust::AdkError::session("injected: the result was lost"));
        }
        self.inner.append_event_for_identity(req).await
    }
}

pub(super) fn workspace_identity() -> adk_rust::AdkIdentity {
    adk_rust::AdkIdentity::new(
        adk_rust::AppName::new("elitea-agent-v1").expect("app"),
        adk_rust::UserId::new("user-1").expect("user"),
        adk_rust::SessionId::new("session-1").expect("session"),
    )
}

/// As [`workspace_turn`], with the worker's approval ledger bound and a turn
/// failure returned instead of a panic.
pub(super) async fn ledger_workspace_turn(
    sessions: Arc<dyn SessionService>,
    model: Arc<dyn adk_rust::Llm>,
    sandbox: Arc<GateSandbox>,
    run_config: adk_rust::RunConfig,
    user_content: Content,
) -> (Vec<Event>, Option<adk_rust::AdkError>) {
    let sandbox: Arc<dyn crate::workspace_run::sandbox::WorkspaceSandbox> = sandbox;
    let gate = Arc::new(crate::workspace_run::tools::WorkspaceCommandGate::new(
        Arc::clone(&sandbox),
    ));
    let ledger = Arc::new(super::approved_calls::SessionApprovedCallLedger::new(
        Arc::clone(&sessions),
        workspace_identity(),
    ));
    let agent = LlmAgentBuilder::new("elitea-agent")
        .model(model)
        .toolset(
            crate::workspace_run::tools::provider(sandbox, true)
                .with_approved_calls(ledger)
                .toolset(),
        )
        .tool_call_confirmation(gate)
        .build()
        .expect("agent");
    let runner = Runner::builder()
        .app_name("elitea-agent-v1")
        .agent(Arc::new(agent))
        .session_service(sessions)
        .run_config(run_config)
        .build()
        .expect("runner")
        // As `NativeAgentInvocation::start` configures every worker run.
        .with_unanswered_tool_calls_kept(true);
    let mut stream = runner
        .run(
            adk_rust::UserId::new("user-1").expect("user"),
            adk_rust::SessionId::new("session-1").expect("session"),
            user_content,
        )
        .await
        .expect("stream");
    let mut events = Vec::new();
    while let Some(event) = stream.next().await {
        match event {
            Ok(event) => events.push(event),
            Err(error) => return (events, Some(error)),
        }
    }
    (events, None)
}

pub(super) async fn stored_workspace_session(
    sessions: &dyn SessionService,
) -> Box<dyn adk_rust::session::Session> {
    sessions
        .get(GetRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: "user-1".to_owned(),
            session_id: "session-1".to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("stored")
}

/// The approval of the paused `git push`, resolved against the stored session
/// and bound for a resume, exactly as the worker does on every attempt.
pub(super) async fn approved_push_resume(
    sessions: &dyn SessionService,
) -> (Arc<dyn adk_rust::Llm>, adk_rust::RunConfig, Content) {
    let stored = stored_workspace_session(sessions).await;
    let all = stored.events().all();
    let confirmation = all
        .iter()
        .rev()
        .find(|event| event.actions.tool_confirmation.is_some())
        .expect("persisted card");
    let request = confirmation
        .actions
        .tool_confirmation
        .as_ref()
        .expect("card");
    let (interrupt_id, _) = sensitive_call_identity(
        &confirmation.invocation_id,
        "call-1",
        &request.tool_name,
        &request.args,
    )
    .expect("identity");
    let catalog = SensitiveToolCatalog::default()
        .with_workspace_command()
        .expect("workspace catalog");
    let replay = DirectHitlDecision::from_payload(&multi_call_payload(
        "approve",
        "",
        &interrupt_id,
        "call-1",
    ))
    .expect("decision")
    .resolve(stored.as_ref())
    .expect("resolved")
    .into_direct_replay(&catalog)
    .expect("an approved workspace command replays");
    let (model, input, _) = replay
        .bind(Arc::new(CommandLlm {
            command: "unused".to_owned(),
            turns: Mutex::new(1),
        }))
        .into_parts(
            Vec::new(),
            None,
            crate::agents::dispatch_journal::JournalOutcomes::ByRunner,
            &catalog,
        )
        .expect("the workspace command needs no journal");
    let (user_content, run_config) = input.into_parts();
    (model, run_config, user_content)
}

/// Pause on a destructive `git push`; nothing has run yet.
pub(super) async fn paused_push(sessions: &Arc<ResultLossSessions>, sandbox: &Arc<GateSandbox>) {
    let (events, error) = ledger_workspace_turn(
        Arc::clone(sessions) as Arc<dyn SessionService>,
        Arc::new(CommandLlm {
            command: "git push origin main".to_owned(),
            turns: Mutex::new(0),
        }),
        Arc::clone(sandbox),
        adk_rust::RunConfig::default(),
        Content::new("user").with_text("ship it"),
    )
    .await;
    assert!(error.is_none(), "{error:?}");
    assert!(
        events
            .iter()
            .any(|event| event.actions.tool_confirmation.is_some()),
        "a HITL interrupt"
    );
    assert!(sandbox.calls.lock().expect("calls").is_empty());
}

async fn result_loss_sessions() -> Arc<ResultLossSessions> {
    Arc::new(ResultLossSessions {
        inner: workspace_sessions().await,
        armed: std::sync::atomic::AtomicBool::new(false),
    })
}

/// ADR-0034 decision 9: an approved call with a remote effect runs at most
/// once. The resumed turn runs the approved `git push`, then fails before its
/// result is stored; the retry of the same approval does not push again and
/// gives the model the first run's result.
#[tokio::test]
async fn an_approved_push_runs_once_when_the_resumed_turn_fails_and_is_retried() {
    let sessions = result_loss_sessions().await;
    let sandbox = Arc::new(GateSandbox::default());
    paused_push(&sessions, &sandbox).await;

    // Attempt 1: the push runs, then the turn fails before the result is
    // persisted.
    let (model, run_config, user_content) = approved_push_resume(sessions.as_ref()).await;
    sessions
        .armed
        .store(true, std::sync::atomic::Ordering::SeqCst);
    let (_, error) = ledger_workspace_turn(
        Arc::clone(&sessions) as Arc<dyn SessionService>,
        model,
        Arc::clone(&sandbox),
        run_config,
        user_content,
    )
    .await;
    assert!(error.is_some(), "the injected failure fails the turn");
    assert_eq!(sandbox.calls.lock().expect("calls").len(), 1, "pushed once");
    let stored = stored_workspace_session(sessions.as_ref()).await;
    assert!(
        stored
            .events()
            .all()
            .iter()
            .all(|event| event.tool_results().is_empty()),
        "the result never reached the session"
    );

    // Attempt 2: the same approval, resolved again from the session.
    let (model, run_config, user_content) = approved_push_resume(sessions.as_ref()).await;
    let (events, error) = ledger_workspace_turn(
        Arc::clone(&sessions) as Arc<dyn SessionService>,
        model,
        Arc::clone(&sandbox),
        run_config,
        user_content,
    )
    .await;
    assert!(error.is_none(), "{error:?}");
    let calls = sandbox.calls.lock().expect("calls").clone();
    assert_eq!(calls.len(), 1, "the push did not run again: {calls:?}");
    assert!(calls[0].2, "the one run was the approved one");
    let result = events
        .iter()
        .flat_map(Event::tool_results)
        .find(|result| result.call_id == Some("call-1"))
        .map(|result| result.response.clone())
        .expect("the retry answers the call");
    assert_eq!(
        result,
        json!({"status": "ok", "run": 1}),
        "the earlier result"
    );
    assert!(
        events.iter().any(|event| {
            event.llm_response.content.as_ref().is_some_and(|content| {
                content
                    .parts
                    .iter()
                    .any(|part| matches!(part, Part::Text { text } if text == "done"))
            })
        }),
        "the turn continues to the model"
    );
}

/// The ledger consumes an approval: the first claim runs the call, a second
/// claim of the same approval does not (its outcome is unknown until the
/// result is recorded), and after the record it returns that result. A call
/// with no persisted card is never run.
#[tokio::test]
async fn an_approval_is_consumed_by_its_first_claim() {
    use elitea_agent_runtime::workspace_tools::{
        ApprovedCall, ApprovedCallClaim, ApprovedCallLedger as _,
    };
    let sessions = result_loss_sessions().await;
    let sandbox = Arc::new(GateSandbox::default());
    paused_push(&sessions, &sandbox).await;
    let ledger = super::approved_calls::SessionApprovedCallLedger::new(
        Arc::clone(&sessions) as Arc<dyn SessionService>,
        workspace_identity(),
    );
    let args = json!({"command": "git push origin main"});
    let call = |call_id| ApprovedCall {
        tool: "run_command",
        call_id,
        args: &args,
        invocation_id: "resume-invocation",
    };

    let ApprovedCallClaim::Run { key } = ledger.claim(call("call-1")).await.expect("claim") else {
        panic!("the first claim runs the call");
    };
    assert_eq!(
        ledger.claim(call("call-1")).await.expect("second claim"),
        ApprovedCallClaim::Started,
        "a second replay of the same approval does not run the call"
    );
    let result = json!({"status": "ok", "run": 1});
    ledger.complete(&key, &result).await.expect("complete");
    assert_eq!(
        ledger.claim(call("call-1")).await.expect("third claim"),
        ApprovedCallClaim::Completed(result)
    );
    assert!(
        ledger.claim(call("call-2")).await.is_err(),
        "no persisted card, no run"
    );

    // The records are invisible to the model and to the replay proof.
    let stored = stored_workspace_session(sessions.as_ref()).await;
    let records = stored
        .events()
        .all()
        .into_iter()
        .filter(|event| event.author == super::approved_calls::APPROVED_CALL_AUTHOR)
        .collect::<Vec<_>>();
    assert_eq!(records.len(), 2);
    assert!(records.iter().all(|event| {
        event.llm_response.content.is_none() && event.actions.state_delta.is_empty()
    }));
}

/// A dispatched sibling that is not sensitive re-runs only when its own tool is
/// read-only (#1321 review item 6): an unknown or data-changing one may have run.
#[test]
fn a_dispatched_non_sensitive_sibling_reruns_only_when_read_only() {
    let calls = [
        ("call-1", "double", json!({"value": 21})),
        ("call-2", "lookup", json!({"key": "a"})),
    ];
    let mut events = multi_call_events(&calls, 0);
    let (interrupt_id, _) =
        sensitive_call_identity("invocation-1", "call-1", "double", &calls[0].2)
            .expect("call identity");
    let mut marker = Event::with_id("resume-user", "invocation-2");
    marker.author = "user".to_owned();
    marker.llm_response.content = Some(Content::new("user").with_text(format!(
        "[Elitea direct HITL {interrupt_id}] The pending tool call was approved. Continue the original request."
    )));
    events.push(marker);
    // The dead continuation re-emitted the whole message: both calls dispatched.
    let mut replayed = Event::with_id("resume-call", "invocation-2");
    replayed.author = "elitea-agent".to_owned();
    replayed.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts: calls
            .iter()
            .map(|(call_id, tool_name, arguments)| Part::FunctionCall {
                name: (*tool_name).to_owned(),
                args: arguments.clone(),
                id: Some((*call_id).to_owned()),
                thought_signature: None,
            })
            .collect(),
    });
    events.push(replayed);
    for call_id in ["call-1", "call-2"] {
        events.push(crate::agents::dispatch_journal::test_dispatched_record(
            "invocation-1",
            &interrupt_id,
            call_id,
            crate::agents::dispatch_journal::DispatchOwner::new("execution-1", 1),
        ));
    }
    let replay = |catalog: SensitiveToolCatalog| {
        DirectHitlDecision::from_payload(&multi_call_payload(
            "approve",
            "",
            &interrupt_id,
            "call-1",
        ))
        .expect("decision admission")
        .resolve(&session(events.clone()))
        .expect("exact replayed suffix")
        .into_direct_replay(&catalog)
    };
    // The decided call is read-only, so only the sibling's class decides.
    replay(sensitive_catalog_for(&["double"], true).with_other_tool("fixture", "lookup", true))
        .expect("a read-only sibling re-runs");
    for catalog in [
        sensitive_catalog_for(&["double"], true).with_other_tool("fixture", "lookup", false),
        sensitive_catalog_for(&["double"], true),
    ] {
        let Err(error) = replay(catalog) else {
            panic!("a sibling that may change data was admitted again");
        };
        assert_eq!(error.code(), DirectHitlErrorCode::MayHaveStarted);
    }
}

/// A nested decision's journal is per call (#1321 review item 5): the decided
/// call's dispatch says nothing about a sibling the journal never saw start.
#[test]
fn a_journaled_dispatch_of_the_decided_call_does_not_refuse_an_unstarted_sibling() {
    let calls = [
        ("call-1", "double", json!({"value": 21})),
        ("call-2", "lookup", json!({"key": "a"})),
    ];
    let events = multi_call_events(&calls, 0);
    let (interrupt_id, _) =
        sensitive_call_identity("invocation-1", "call-1", "double", &calls[0].2)
            .expect("call identity");
    let resolved = || {
        DirectHitlDecision::from_payload(&multi_call_payload(
            "approve",
            "",
            &interrupt_id,
            "call-1",
        ))
        .expect("decision admission")
        .resolve(&session(events.clone()))
        .expect("pending message")
    };
    // The decided call is read-only and was journaled; the effectful sibling never started.
    let catalog =
        || sensitive_catalog_for(&["double"], true).with_other_tool("fixture", "lookup", false);
    resolved()
        .with_journaled_dispatch(true, std::collections::BTreeSet::new())
        .into_direct_replay(&catalog())
        .expect("an unstarted sibling runs once");
    // Journaled as dispatched itself, the same sibling is refused.
    let Err(error) = resolved()
        .with_journaled_dispatch(
            true,
            std::collections::BTreeSet::from(["call-2".to_owned()]),
        )
        .into_direct_replay(&catalog())
    else {
        panic!("a dispatched effectful sibling was admitted again");
    };
    assert_eq!(error.code(), DirectHitlErrorCode::MayHaveStarted);
}

/// Performance (#1321 review item 9): only calls that may not re-run are
/// journaled; a read-only call re-runs after a crash and costs no root writes.
#[test]
fn only_calls_that_may_not_rerun_are_journaled() {
    let calls = [
        ("call-1", "double", json!({"value": 21})),
        ("call-2", "lookup", json!({"key": "a"})),
    ];
    let events = multi_call_events(&calls, 0);
    let (interrupt_id, _) =
        sensitive_call_identity("invocation-1", "call-1", "double", &calls[0].2)
            .expect("call identity");
    let replay = |catalog: &SensitiveToolCatalog| {
        DirectHitlDecision::from_payload(&multi_call_payload(
            "approve",
            "",
            &interrupt_id,
            "call-1",
        ))
        .expect("decision admission")
        .resolve(&session(events.clone()))
        .expect("pending message")
        .into_direct_replay(catalog)
        .expect("replay")
    };
    let effectful =
        sensitive_catalog_for(&["double"], false).with_other_tool("fixture", "lookup", false);
    assert_eq!(
        replay(&effectful).journaled_call_ids(&effectful),
        std::collections::BTreeSet::from(["call-1".to_owned(), "call-2".to_owned()])
    );
    let read_only =
        sensitive_catalog_for(&["double"], true).with_other_tool("fixture", "lookup", true);
    assert!(replay(&read_only).journaled_call_ids(&read_only).is_empty());
}

// ADR-0045 Amendment 1: `continue` is the one action of an external
// condition, and only there.

fn pending_wait_events(arguments: Value) -> Vec<Event> {
    let mut events = pending_events(arguments);
    events[0].llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts: vec![Part::FunctionCall {
            name: "wait_for_ci".to_owned(),
            args: events[1]
                .actions
                .tool_confirmation
                .as_ref()
                .expect("confirmation")
                .args
                .clone(),
            id: Some("call-1".to_owned()),
            thought_signature: None,
        }],
    });
    if let Some(request) = events[1].actions.tool_confirmation.as_mut() {
        request.tool_name = "wait_for_ci".to_owned();
    }
    events[1].provider_metadata.insert(
        super::external_wait::EXTERNAL_WAIT_METADATA_KEY.to_owned(),
        json!({"wait_id": "0b6f0e0a-1d6e-4a55-9a59-5d5d4d2b6a10", "toolkit_name": "gh", "toolkit_id": "00000000-0000-0000-0000-000000000003"})
            .to_string(),
    );
    events
}

#[test]
fn continue_is_refused_for_every_kind_but_an_external_condition() {
    let arguments = json!({"pr_number": 7});
    let result = json!({"status": "finished"}).to_string();
    // A sensitive tool and a delegated authorization refuse it.
    for events in [
        pending_events(arguments.clone()),
        pending_authorization_events(arguments.clone()),
    ] {
        let (interrupt_id, _) =
            sensitive_call_identity("invocation-1", "call-1", "double", &arguments).unwrap();
        let error =
            DirectHitlDecision::from_payload(&direct_payload("continue", &result, &interrupt_id))
                .unwrap()
                .resolve(&session(events))
                .err()
                .expect("continue is refused");
        assert_eq!(error.code(), DirectHitlErrorCode::StaleDecision);
    }
}

#[test]
fn an_external_condition_takes_continue_with_a_json_result_and_nothing_else() {
    let arguments = json!({"pr_number": 7});
    let (interrupt_id, _) =
        sensitive_call_identity("invocation-1", "call-1", "wait_for_ci", &arguments).unwrap();
    let result = json!({"status": "finished", "conclusion": "success"});
    let resolved = DirectHitlDecision::from_payload(&direct_payload(
        "continue",
        &result.to_string(),
        &interrupt_id,
    ))
    .unwrap()
    .resolve(&session(pending_wait_events(arguments.clone())))
    .expect("an external condition continues");
    assert!(resolved.is_external_condition());
    assert!(!resolved.approves_sensitive_call());
    assert!(resolved.into_external_condition_replay().is_ok());
    // The other actions do not decide it.
    for action in ["approve", "reject"] {
        let error = DirectHitlDecision::from_payload(&direct_payload(action, "", &interrupt_id))
            .unwrap()
            .resolve(&session(pending_wait_events(arguments.clone())))
            .err()
            .expect("refused");
        assert_eq!(error.code(), DirectHitlErrorCode::StaleDecision, "{action}");
    }
    // A result that is not one JSON object is not an answer.
    let resolved =
        DirectHitlDecision::from_payload(&direct_payload("continue", "not json", &interrupt_id))
            .unwrap()
            .resolve(&session(pending_wait_events(arguments)))
            .expect("resolved");
    assert_eq!(
        resolved
            .into_external_condition_replay()
            .err()
            .expect("refused")
            .code(),
        DirectHitlErrorCode::InvalidInput
    );
}
