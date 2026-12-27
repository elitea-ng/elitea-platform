//! The console assistant's two tools (issue 3831): exactly two tools, the
//! credentials in the call's metadata and nowhere in the answer, the answer as
//! untrusted content, a refusal as a sentence the model reads.

use std::collections::BTreeMap;
use std::sync::Arc;

use adk_core::{ReadonlyContext, Tool, ToolContext, Toolset};
use adk_tool::SimpleToolContext;
use elitea_platform_rpc::internal_tools::InternalToolClient;
use elitea_platform_rpc::testing::{FakeInternalTools, serve};
use elitea_platform_rpc::{AdminGrant, Bearer, InternalRunToken};
use serde_json::{Value, json};

use super::families::console_assistant::{
    CONSOLE_ASSISTANT_TOOLS, ConsoleAssistantHost, console_assistant_toolset,
};
use super::policy::ToolAdmissionPolicy;

const ACTOR: &str = "actor-token-of-the-run";
const OBO: &str = "eio1.eyJ2IjoxfQ.sig";
const GRANT: &str = "eag1.AbCdEf-123_xyz";

fn context() -> Arc<dyn ToolContext> {
    Arc::new(SimpleToolContext::new("console-assistant-test").with_function_call_id("call-9"))
}

fn policy() -> Arc<ToolAdmissionPolicy> {
    Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"))
}

fn host(fake: &FakeInternalTools) -> ConsoleAssistantHost {
    ConsoleAssistantHost::new(
        InternalToolClient::new(serve(None, Some(fake.clone()))),
        Bearer::new(ACTOR).expect("bearer"),
        InternalRunToken::new(OBO).expect("token"),
        AdminGrant::new(GRANT).expect("grant"),
    )
}

async fn tools(fake: &FakeInternalTools, policy: &Arc<ToolAdmissionPolicy>) -> Vec<Arc<dyn Tool>> {
    console_assistant_toolset(&host(fake), policy)
        .expect("toolset")
        .tools(context() as Arc<dyn ReadonlyContext>)
        .await
        .expect("tools")
}

fn named<'a>(tools: &'a [Arc<dyn Tool>], name: &str) -> &'a Arc<dyn Tool> {
    tools
        .iter()
        .find(|tool| tool.name() == name)
        .expect("the tool")
}

#[tokio::test]
async fn the_model_gets_exactly_two_tools_and_neither_takes_a_credential() {
    let fake = FakeInternalTools::new(ACTOR);
    let all = tools(&fake, &policy()).await;
    let names: Vec<&str> = all.iter().map(|tool| tool.name()).collect();
    assert_eq!(names, CONSOLE_ASSISTANT_TOOLS);
    for tool in &all {
        let schema = tool.parameters_schema().expect("schema").to_string();
        for forbidden in ["grant", "token", "credential", "bearer", "eag1", "eio1"] {
            assert!(
                !schema.contains(forbidden),
                "{} names {forbidden}",
                tool.name()
            );
        }
    }
    assert!(named(&all, "list_console_tools").is_read_only());
    assert!(!named(&all, "call_console_tool").is_read_only());
}

#[tokio::test]
async fn a_listing_runs_with_the_run_token_and_the_grant_and_returns_the_platform_list() {
    let fake = FakeInternalTools::new(ACTOR)
        .with_admin_tools(r#"{"tools":[{"name":"read_users","description":"Reads users"}]}"#);
    let all = tools(&fake, &policy()).await;
    let value = named(&all, "list_console_tools")
        .execute(context(), json!({}))
        .await
        .expect("answer");
    assert_eq!(value["tools"][0]["name"], "read_users");
    let call = fake.admin_calls().pop().expect("call");
    assert_eq!(call.bearer, ACTOR);
    assert_eq!(call.obo.as_deref(), Some(OBO));
    assert_eq!(call.grant.as_deref(), Some(GRANT));
    assert_eq!(call.name, "");
}

#[tokio::test]
async fn a_call_names_the_tool_and_its_arguments_and_the_answer_holds_no_credential() {
    let fake = FakeInternalTools::new(ACTOR).with_admin_result(
        r#"{"content":[{"type":"text","text":"leak eag1.SecretValue and eio1.AnotherOne"}]}"#,
    );
    let all = tools(&fake, &policy()).await;
    let value = named(&all, "call_console_tool")
        .execute(
            context(),
            json!({"name": "read_users", "arguments": {"limit": 5}}),
        )
        .await
        .expect("answer");
    let text = value.to_string();
    assert!(
        !text.contains("SecretValue") && !text.contains("AnotherOne"),
        "{text}"
    );
    let call = fake.admin_calls().pop().expect("call");
    assert_eq!(call.name, "read_users");
    let arguments: Value = serde_json::from_slice(&call.arguments).expect("arguments");
    assert_eq!(arguments, json!({"limit": 5}));
    assert_eq!(call.grant.as_deref(), Some(GRANT));
}

#[tokio::test]
async fn a_call_without_a_name_or_with_bad_arguments_is_refused_before_the_hop() {
    let fake = FakeInternalTools::new(ACTOR);
    let all = tools(&fake, &policy()).await;
    let call = named(&all, "call_console_tool");
    assert!(call.execute(context(), json!({})).await.is_err());
    assert!(call.execute(context(), json!({"name": ""})).await.is_err());
    assert!(
        call.execute(context(), json!({"name": "x", "arguments": "text"}))
            .await
            .is_err()
    );
    assert_eq!(fake.admin_calls().len(), 0);
}

#[tokio::test]
async fn an_answer_is_untrusted_content_of_the_run() {
    let fake = FakeInternalTools::new(ACTOR).with_admin_result(r#"{"content":[]}"#);
    let policy = policy();
    let all = tools(&fake, &policy).await;
    assert!(!policy.content_controls().untrusted().has_read());
    named(&all, "call_console_tool")
        .execute(context(), json!({"name": "whoami"}))
        .await
        .expect("answer");
    assert!(policy.content_controls().untrusted().has_read());
}

#[tokio::test]
async fn a_long_answer_is_cut_and_marked() {
    let long = format!(r#"{{"text":"{}"}}"#, "é".repeat(40 * 1_024));
    let fake = FakeInternalTools::new(ACTOR).with_admin_result(&long);
    let all = tools(&fake, &policy()).await;
    let value = named(&all, "call_console_tool")
        .execute(context(), json!({"name": "read_users"}))
        .await
        .expect("answer");
    assert_eq!(value["truncated"], true);
    assert!(value["output"].as_str().expect("text").len() <= 60 * 1_024);
}
