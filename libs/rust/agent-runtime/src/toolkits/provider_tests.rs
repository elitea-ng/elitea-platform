//! The provider bridge family (#3992): tool schema exposure, the call as the
//! run's caller, result mapping, refusal and failure as tool errors the model
//! reads, truncation and cancellation, against a fake `InternalToolService`.

use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::Duration;

use adk_core::{ReadonlyContext, Tool, ToolContext, Toolset};
use adk_tool::SimpleToolContext;
use bytes::Bytes;
use elitea_platform_rpc::internal_tools::InternalToolClient;
use elitea_platform_rpc::pb;
use elitea_platform_rpc::testing::{FakeInternalTools, serve};
use elitea_platform_rpc::{Bearer, InternalRunToken};
use serde_json::{Map, Value, json};

use super::families::provider::{
    PROVIDER_TOOLKIT_TYPES, ProviderListingFailure, ProviderToolHost, build_provider_toolset,
};
use super::policy::ToolAdmissionPolicy;

const ACTOR: &str = "actor-token-of-the-run";

fn context() -> Arc<dyn ToolContext> {
    Arc::new(SimpleToolContext::new("provider-test").with_function_call_id("call-7"))
}

fn policy() -> Arc<ToolAdmissionPolicy> {
    Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"))
}

fn listing() -> pb::ProviderToolListResponseV1 {
    let tool = |name: &str, description: &str| {
        pb::ProviderToolV1 {
        name: name.to_owned(),
        description: description.to_owned(),
        input_schema_json: Bytes::from(
            json!({"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"]})
                .to_string(),
        ),
        // Only the tools the platform marks; search_code is left unmarked.
        read_only: name != "search_code",
    }
    };
    pb::ProviderToolListResponseV1 {
        toolkit_type: "wikis_query".to_owned(),
        tools: vec![
            tool("ask", "Ask the wiki"),
            tool("search_wiki", "Search the wiki's sections"),
            tool("search_code", "Search the repository's symbols"),
        ],
    }
}

fn answer(ok: bool, text: &str) -> pb::ProviderToolResultV1 {
    pb::ProviderToolResultV1 {
        ok,
        result: text.to_owned(),
        toolkit_id: "00000000-0000-0000-0000-000000000041".to_owned(),
        toolkit_type: "wikis_query".to_owned(),
        invocation_id: "inv-1".to_owned(),
        ..pb::ProviderToolResultV1::default()
    }
}

fn host(fake: &FakeInternalTools) -> ProviderToolHost {
    ProviderToolHost::new(
        InternalToolClient::new(serve(None, Some(fake.clone()))),
        Bearer::new(ACTOR).expect("bearer"),
        elitea_object_ids::ProjectId::from_test_number(7),
    )
    .with_internal_run_token(InternalRunToken::new("eio1.eyJ2IjoxfQ.sig").expect("token"))
}

fn selection(names: &[&str]) -> Map<String, Value> {
    let mut settings = Map::new();
    settings.insert("selected_tools".to_owned(), json!(names));
    settings
}

async fn tools(fake: &FakeInternalTools, selected: &[&str]) -> Vec<Arc<dyn Tool>> {
    let toolset = build_provider_toolset(
        &host(fake),
        "Team wiki",
        "wikis_query",
        elitea_object_ids::ToolkitId::from_test_number(41),
        &selection(selected),
        &policy(),
        None,
    )
    .await
    .expect("toolset");
    toolset
        .tools(context() as Arc<dyn ReadonlyContext>)
        .await
        .expect("tools")
}

#[tokio::test]
async fn the_listed_tools_are_exposed_with_their_schemas_and_the_selection() {
    let fake = FakeInternalTools::new(ACTOR).with_provider_tools(listing());
    let all = tools(&fake, &[]).await;
    let names: Vec<&str> = all.iter().map(|tool| tool.name()).collect();
    assert_eq!(names, ["ask", "search_wiki", "search_code"]);
    let ask = &all[0];
    assert!(ask.description().contains("Ask the wiki"));
    assert!(ask.is_read_only() && ask.is_concurrency_safe());
    // A tool the platform does not mark read-only is one that may act.
    assert!(!all[2].is_read_only() && !all[2].is_concurrency_safe());
    assert_eq!(
        ask.parameters_schema().expect("schema")["required"],
        json!(["query"])
    );

    let narrowed = tools(&fake, &["search_code"]).await;
    let names: Vec<&str> = narrowed.iter().map(|tool| tool.name()).collect();
    assert_eq!(names, ["search_code"]);

    // The listing ran as the run's caller in the run's project.
    let call = &fake.calls()[0];
    assert_eq!(
        (call.bearer.as_str(), call.project_id, call.scope.as_str()),
        (
            ACTOR,
            elitea_object_ids::ProjectId::from_test_number(7),
            "00000000-0000-0000-0000-000000000041"
        )
    );
}

#[tokio::test]
async fn a_call_runs_as_the_caller_and_returns_the_answer_with_its_toolkit() {
    let fake = FakeInternalTools::new(ACTOR)
        .with_provider_tools(listing())
        .with_provider_result(answer(true, "Set it up with <wiki_page: overview#setup>."));
    let all = tools(&fake, &["ask"]).await;
    let value = all[0]
        .execute(context(), json!({"query": "how do I set it up?"}))
        .await
        .expect("answer");
    assert_eq!(
        value["output"],
        "Set it up with <wiki_page: overview#setup>."
    );
    assert_eq!(value["toolkit_id"], "00000000-0000-0000-0000-000000000041");
    assert_eq!(value["toolkit_type"], "wikis_query");
    assert_eq!(value["truncated"], false);
    let invoke = fake.calls().pop().expect("invoke");
    assert_eq!(invoke.bearer, ACTOR);
    assert_eq!(
        invoke.project_id,
        elitea_object_ids::ProjectId::from_test_number(7)
    );
    assert_eq!(invoke.name, "ask");
    let params: Value = serde_json::from_slice(&invoke.arguments).expect("params");
    assert_eq!(params, json!({"query": "how do I set it up?"}));
}

#[tokio::test]
async fn a_long_answer_is_cut_and_marked() {
    let long = "é".repeat(40 * 1_024);
    let fake = FakeInternalTools::new(ACTOR)
        .with_provider_tools(listing())
        .with_provider_result(answer(true, &long));
    let all = tools(&fake, &["ask"]).await;
    let value = all[0]
        .execute(context(), json!({"query": "q"}))
        .await
        .expect("answer");
    let output = value["output"].as_str().expect("text");
    assert!(output.len() <= 60 * 1_024 && output.len() > 59 * 1_024);
    assert_eq!(value["truncated"], true);
}

#[tokio::test]
async fn a_failed_invocation_is_a_tool_error_the_model_reads() {
    let fake = FakeInternalTools::new(ACTOR)
        .with_provider_tools(listing())
        .with_provider_result(answer(false, "the wiki has not been generated yet"));
    let all = tools(&fake, &["ask"]).await;
    let error = all[0]
        .execute(context(), json!({"query": "q"}))
        .await
        .expect_err("a failure");
    assert!(
        error
            .message
            .contains("the wiki has not been generated yet"),
        "{}",
        error.message
    );
    assert!(!error.message.contains(ACTOR));
}

#[tokio::test]
async fn a_refused_listing_leaves_the_toolkit_out_as_refused() {
    let fake = FakeInternalTools::new(ACTOR).refusing(
        403,
        r#"{"error":"missing models.applications.deepwiki.read"}"#,
    );
    let refused = build_provider_toolset(
        &host(&fake),
        "Team wiki",
        "wikis_query",
        elitea_object_ids::ToolkitId::from_test_number(41),
        &Map::new(),
        &policy(),
        None,
    )
    .await;
    assert!(matches!(refused, Err(ProviderListingFailure::Refused)));

    // A toolkit the bridge does not route answers FailedPrecondition.
    let unrouted = FakeInternalTools::new(ACTOR);
    let refused = build_provider_toolset(
        &host(&unrouted),
        "Team wiki",
        "wikis_query",
        elitea_object_ids::ToolkitId::from_test_number(41),
        &Map::new(),
        &policy(),
        None,
    )
    .await;
    assert!(matches!(refused, Err(ProviderListingFailure::Refused)));
}

#[tokio::test]
async fn a_call_with_no_result_is_a_tool_error_not_a_silent_drop() {
    let fake = FakeInternalTools::new(ACTOR).with_provider_tools(listing());
    let all = tools(&fake, &["ask"]).await;
    let error = all[0]
        .execute(context(), json!({"query": "q"}))
        .await
        .expect_err("no result");
    assert_ne!(error.message, "");
}

#[tokio::test]
async fn dropping_a_call_cancels_it_on_the_platform() {
    let fake = FakeInternalTools::new(ACTOR)
        .with_provider_tools(listing())
        .hanging();
    let all = tools(&fake, &["ask"]).await;
    let call = all[0].execute(context(), json!({"query": "q"}));
    assert!(
        tokio::time::timeout(Duration::from_millis(200), call)
            .await
            .is_err(),
        "the hanging call returned"
    );
    for _ in 0..100 {
        if fake.released() == 1 {
            return;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    panic!("the platform kept the dropped call");
}

/// The types the bridge serves are the ones `materialize` dispatches to it
/// (the literals the Go drift check reads) and the capability snapshot lists.
#[test]
fn the_bridged_types_are_dispatched_and_declared() {
    let source = include_str!("materialize.rs");
    let capability: Value = serde_json::from_str(include_str!(
        "../../../../../services/elitea-main/internal/runtimecomposition/current_rust_worker_toolkit_capability_snapshot.json"
    ))
    .expect("capability");
    let declared = capability["supported_tool_types"]
        .as_array()
        .expect("types");
    for tool_type in PROVIDER_TOOLKIT_TYPES {
        assert!(
            source.contains(&format!("reference.tool_type() == \"{tool_type}\"")),
            "{tool_type} is not dispatched"
        );
        assert!(
            declared.iter().any(|name| name == tool_type),
            "{tool_type} is not in the capability snapshot"
        );
    }
    // Not bridged: ingestion. `wiki_query` is (#4015), its read tools only.
    assert!(
        !declared.iter().any(|name| name == "inventory"),
        "inventory"
    );
}
