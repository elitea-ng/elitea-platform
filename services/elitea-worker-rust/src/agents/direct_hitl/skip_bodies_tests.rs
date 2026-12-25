//! The skip bodies that the clients send, as Main forwards them, against
//! `validate_resolved`. Main copies the three MCP fields unchanged and turns
//! the choice into `hitl_decisions` (`continuationInput` in continue.go).

use serde_json::{Value, json};

use super::super::assembly_tests::ordinary_request;
use super::super::direct_hitl_tests::{pending_call_events, session};
use super::super::request::AgentExecutionKind;
use super::*;
use crate::toolkits::encode_delegated_authorization_requirement;

/// The mobile app's own bodies. Its tests fail when a builder differs.
const MOBILE_BODIES: &str = include_str!(
    "../../../../../apps/elitea-mobile/src/features/chat/__fixtures__/client-bodies/continue.json"
);

fn mobile_body(name: &str) -> Value {
    let bodies: Value = serde_json::from_str(MOBILE_BODIES).expect("mobile bodies");
    let body = bodies[name]["body"].clone();
    assert!(body.is_object(), "no mobile body {name}");
    body
}

/// Pi's `signIns()` (extensions/pi-elitea/src/decide.ts).
fn pi_body() -> Value {
    json!({
        "project_id": "254d24d7-d582-43db-8eba-218657890e39",
        "conversation_uuid": "8bc66e50-46c4-4e2c-94ec-daec6c596ac0",
        "message_id": "30e0913e-10d4-43db-b8d0-c7b79480935a",
        "thread_id": "thread-1",
        "mcp_tokens": {},
        "ignored_mcp_servers": [],
        "user_declined_mcp_servers": ["https://mcp.example.test/mcp"],
        "hitl_resume": false,
        "authorization_request_id": "auth-1",
        "authorization_action": "skip",
    })
}

/// Skip one paused call for each server, with the MCP fields of `body`.
fn skip(body: &Value, servers: &[&str]) -> Result<(), DirectHitlError> {
    let arguments = json!({});
    let mut decisions = Vec::new();
    let mut sessions = Vec::new();
    for (index, server) in servers.iter().enumerate() {
        let call_id = format!("call-{}", index + 1);
        let mut events = pending_call_events(&call_id, arguments.clone());
        let requirement = DelegatedAuthorizationRequirement::new(
            "Remote MCP".to_owned(),
            "mcp".to_owned(),
            (*server).to_owned(),
            None,
            None,
        )
        .expect("authorization requirement");
        events[1].provider_metadata.insert(
            DELEGATED_AUTHORIZATION_METADATA_KEY.to_owned(),
            encode_delegated_authorization_requirement(&requirement).expect("metadata"),
        );
        let (interrupt_id, _) =
            sensitive_call_identity("invocation-1", &call_id, "double", &arguments)?;
        decisions.push(json!({
            "interrupt_id": interrupt_id,
            "tool_call_id": call_id,
            "guardrail_type": "mcp_auth",
            "action": "skip",
        }));
        sessions.push(session(events));
    }

    let list = |field: &str| body[field].as_array().expect("array field").clone();
    let mut payload = ordinary_request(AgentExecutionKind::Adhoc).payload;
    payload.should_continue = true;
    payload.hitl_resume = true;
    if decisions.len() == 1 {
        payload.hitl_action = Some("skip".to_owned());
        payload.hitl_value = Some(String::new());
    }
    payload.hitl_decisions = decisions;
    payload.mcp_tokens = body["mcp_tokens"].as_object().expect("tokens").clone();
    payload.ignored_mcp_servers = list("ignored_mcp_servers");
    payload.user_declined_mcp_servers = list("user_declined_mcp_servers");

    let set = DirectHitlDecisionSet::from_payload(&payload)?;
    let resolved = set
        .decisions
        .into_iter()
        .zip(&sessions)
        .map(|(decision, session)| decision.resolve(session))
        .collect::<Result<Vec<_>, _>>()?;
    set.authorization.validate_resolved(&resolved)
}

fn servers(body: &Value) -> Vec<&str> {
    body["user_declined_mcp_servers"]
        .as_array()
        .expect("declined servers")
        .iter()
        .map(|server| server.as_str().expect("v2.yaml says a string"))
        .collect()
}

#[test]
fn the_skip_bodies_of_mobile_and_pi_are_admitted() {
    let several = mobile_body("sign_in_skip_several");
    assert_eq!(servers(&several).len(), 2, "two servers are skipped");
    for body in [mobile_body("sign_in_skip"), pi_body(), several] {
        assert!(skip(&body, &servers(&body)).is_ok(), "refused: {body}");
    }
    // Two paused toolkits of one server: the clients name the server once.
    let body = mobile_body("sign_in_skip");
    let server = servers(&body)[0];
    assert!(skip(&body, &[server, server]).is_ok());
}

#[test]
fn a_skip_that_does_not_name_every_server_is_refused() {
    // What Pi sent before, and mobile with only the required fields added.
    let several = mobile_body("sign_in_skip_several");
    let all = servers(&several);
    for named in [
        json!([]),
        json!([all[0]]),
        json!([all[0], "https://unknown.example.test/mcp"]),
    ] {
        let mut body = several.clone();
        body["user_declined_mcp_servers"] = named;
        let error = skip(&body, &all).expect_err("an incomplete skip was admitted");
        assert_eq!(error.code(), DirectHitlErrorCode::StaleDecision);
    }
    for mut body in [mobile_body("sign_in_skip"), pi_body()] {
        let server = servers(&body)[0].to_owned();
        body["user_declined_mcp_servers"] = json!([]);
        let error = skip(&body, &[&server]).expect_err("a skip without a server was admitted");
        assert_eq!(error.code(), DirectHitlErrorCode::StaleDecision);
    }
}
