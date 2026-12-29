//! The model facades under tools on demand (ADR-0073): what the first request
//! sends, how the answer's calls are read, and how history is written back.

use std::collections::{BTreeMap, HashMap};
use std::fmt::Write as _;
use std::sync::Arc;

use adk_rust::{Content, GenerateContentConfig, LlmRequest, LlmResponse, Part};
use bytes::Bytes;
use elitea_agent_runtime::security_signals::{RecordingSink, SignalType, scope};
use elitea_agent_runtime::tool_deferral::{
    CALL_TOOL, CALL_TOOL_DESCRIPTION, DeferralSettings, READ_TOOLS, READ_TOOLS_DESCRIPTION,
    call_tool_parameters, read_tools_parameters,
};
use elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl;
use elitea_object_ids::ProjectId;
use http_body_util::Full;
use serde_json::{Value, json};
use tokio_stream::StreamExt as _;
use tonic::body::Body;

use super::openai_compatible_facade::{
    CapturedModelRequests, ModelFacadeInvocation, TestModelGatewayOutcome,
    test_model_facade_invocation, test_model_gateway_client, test_model_gateway_config,
    test_model_gateway_response,
};
use super::runtime_context::ClaimScopedEliteaContext;
use crate::agents::context_budget::RequestContextBudget;
use crate::agents::request::ModelContextLimits;
use crate::agents::session::BoundOrdinaryAgentModel as _;

const TOKEN: &str = "ephemeral-deferral-fixture-token";
const MODEL: &str = "claude-sonnet-4-5";

fn declaration(name: &str) -> Value {
    json!({
        "name": name,
        "description": format!("{name} does one thing. {}", "word ".repeat(230)),
        "parameters": {
            "type": "object",
            "properties": {
                "path": {"type": "string"},
                "count": {"type": "integer"}
            },
            "required": ["path"]
        }
    })
}

/// Twenty tools of about 350 tokens, and the two tools of the decision.
fn tools() -> HashMap<String, Value> {
    let mut tools: HashMap<String, Value> = (0..20)
        .map(|n| {
            let name = format!("tool_{n:02}");
            let declaration = declaration(&name);
            (name, declaration)
        })
        .collect();
    tools.insert(
        READ_TOOLS.to_owned(),
        json!({
            "name": READ_TOOLS,
            "description": READ_TOOLS_DESCRIPTION,
            "parameters": read_tools_parameters(),
        }),
    );
    tools.insert(
        CALL_TOOL.to_owned(),
        json!({
            "name": CALL_TOOL,
            "description": CALL_TOOL_DESCRIPTION,
            "parameters": call_tool_parameters(),
        }),
    );
    tools
}

fn request(model: &str, contents: Vec<Content>) -> LlmRequest {
    LlmRequest {
        model: model.to_owned(),
        contents,
        config: Some(GenerateContentConfig {
            max_output_tokens: Some(4_000),
            ..GenerateContentConfig::default()
        }),
        tools: tools(),
        previous_response_id: None,
    }
}

fn control() -> Arc<ToolSurfaceControl> {
    control_with(DeferralSettings::default())
}

fn control_with(settings: DeferralSettings) -> Arc<ToolSurfaceControl> {
    let groups: BTreeMap<String, String> = (0..20)
        .map(|n| (format!("tool_{n:02}"), "files".to_owned()))
        .collect();
    ToolSurfaceControl::new(groups, settings)
}

fn invocation(model: &str, control: &Arc<ToolSurfaceControl>) -> ModelFacadeInvocation {
    invocation_with(model, control, 200_000, false)
}

/// The invocation of a model whose "Tools in requests" is `send_all_tools`.
fn invocation_of_model(
    model: &str,
    control: &Arc<ToolSurfaceControl>,
    send_all_tools: bool,
) -> ModelFacadeInvocation {
    invocation_with(model, control, 200_000, send_all_tools)
}

fn invocation_in(
    model: &str,
    control: &Arc<ToolSurfaceControl>,
    window: u32,
) -> ModelFacadeInvocation {
    invocation_with(model, control, window, false)
}

fn invocation_with(
    model: &str,
    control: &Arc<ToolSurfaceControl>,
    window: u32,
    send_all_tools: bool,
) -> ModelFacadeInvocation {
    let mut invocation = ModelFacadeInvocation {
        model_name: model.to_owned(),
        reasoning_effort: None,
        ..test_model_facade_invocation()
    };
    invocation.context_budget = RequestContextBudget::resolve(
        Some(ModelContextLimits {
            context_window_tokens: window,
            max_output_tokens: 4_000,
            context_window_fallback: false,
            max_output_fallback: false,
            max_input_tokens: None,
            send_all_tools,
        }),
        &serde_json::Map::new(),
        Some(4_000),
    )
    .expect("a budget");
    invocation.tool_surface = Some(Arc::clone(control));
    invocation
}

fn calls_of(responses: &[LlmResponse]) -> Vec<(String, Value, String)> {
    responses
        .iter()
        .filter_map(|response| response.content.as_ref())
        .flat_map(|content| content.parts.iter())
        .filter_map(|part| match part {
            Part::FunctionCall { name, args, id, .. } => {
                Some((name.clone(), args.clone(), id.clone().unwrap_or_default()))
            }
            _ => None,
        })
        .collect()
}

async fn drain(
    mut stream: adk_rust::LlmResponseStream,
) -> Result<Vec<LlmResponse>, adk_rust::AdkError> {
    let mut responses = Vec::new();
    while let Some(response) = stream.next().await {
        responses.push(response?);
    }
    Ok(responses)
}

fn body_of(captured: &CapturedModelRequests, index: usize) -> Value {
    let captured = captured.lock().expect("captured requests");
    serde_json::from_slice(&captured[index].body).expect("a JSON body")
}

/// One chat completions answer that makes `calls` (id, name, arguments text).
fn chat_sse(calls: &[(&str, &str, &str)]) -> String {
    let mut out = String::new();
    for (index, (id, name, arguments)) in calls.iter().enumerate() {
        let chunk = json!({"choices": [{"delta": {"tool_calls": [{
            "index": index,
            "id": id,
            "type": "function",
            "function": {"name": name, "arguments": arguments}
        }]}, "finish_reason": null}]});
        let _ = write!(out, "data: {chunk}\n\n");
    }
    let finish = if calls.is_empty() {
        "{\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}"
    } else {
        "{\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}"
    };
    let _ = write!(out, "data: {finish}\n\n");
    out.push_str("data: [DONE]\n\n");
    out
}

struct Run {
    responses: Result<Vec<LlmResponse>, adk_rust::AdkError>,
    captured: CapturedModelRequests,
}

async fn run_chat(sse: String, request: LlmRequest, control: &Arc<ToolSurfaceControl>) -> Run {
    run_chat_for_model(sse, request, invocation("fixture-model", control)).await
}

async fn run_chat_for_model(
    sse: String,
    request: LlmRequest,
    invocation: ModelFacadeInvocation,
) -> Run {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(sse)))),
        )],
        test_model_gateway_config(),
    )
    .expect("a client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("a bound model");
    let responses = match bound.generate_for_test(request).await {
        Ok(stream) => drain(stream).await,
        Err(error) => Err(error),
    };
    Run {
        responses,
        captured,
    }
}

fn user(text: &str) -> Content {
    Content::new("user").with_text(text)
}

fn names_of_sent_tools(body: &Value) -> Vec<String> {
    let mut names: Vec<String> = body["tools"]
        .as_array()
        .map(|tools| {
            tools
                .iter()
                .filter_map(|tool| tool["function"]["name"].as_str().map(str::to_owned))
                .collect()
        })
        .unwrap_or_default();
    names.sort();
    names
}

#[tokio::test(flavor = "current_thread")]
async fn the_first_request_sends_the_index_and_the_two_tools_only() {
    let control = control();
    let run = run_chat(
        chat_sse(&[]),
        request("fixture-model", vec![user("hi")]),
        &control,
    )
    .await;
    run.responses.expect("an answer");
    let body = body_of(&run.captured, 0);
    assert_eq!(names_of_sent_tools(&body), [CALL_TOOL, READ_TOOLS]);
    let system = body["messages"][0]["content"].as_str().unwrap_or_default();
    assert!(system.contains("<tool_index>"), "{system}");
    assert!(system.contains("tool_03"));
    assert!(system.contains("review carefully"), "the instructions stay");
    let sent = serde_json::to_string(&body["tools"]).expect("tools");
    assert!(
        sent.len() < 3_000,
        "{} bytes of definitions are sent, not the 20 tools",
        sent.len()
    );
    assert!(control.current().is_some(), "the plan is recorded");
}

#[tokio::test(flavor = "current_thread")]
async fn a_small_request_sends_every_definition_and_not_the_two_tools() {
    let control = control();
    let mut small = request("fixture-model", vec![user("hi")]);
    small
        .tools
        .retain(|name, _| name == "tool_00" || name == "tool_01");
    small
        .tools
        .insert(READ_TOOLS.to_owned(), tools()[READ_TOOLS].clone());
    small
        .tools
        .insert(CALL_TOOL.to_owned(), tools()[CALL_TOOL].clone());
    let run = run_chat(chat_sse(&[]), small, &control).await;
    run.responses.expect("an answer");
    let body = body_of(&run.captured, 0);
    assert_eq!(names_of_sent_tools(&body), ["tool_00", "tool_01"]);
    assert!(control.current().is_none());
}

#[tokio::test(flavor = "current_thread")]
async fn a_call_tool_answer_leaves_as_the_call_of_the_real_tool() {
    let control = control();
    let sse = chat_sse(&[(
        "call_1",
        CALL_TOOL,
        "{\"name\":\"tool_03\",\"arguments\":{\"path\":\"a\"}}",
    )]);
    let run = run_chat(sse, request("fixture-model", vec![user("hi")]), &control).await;
    let calls = calls_of(&run.responses.expect("an answer"));
    assert_eq!(
        calls,
        [(
            "tool_03".to_owned(),
            json!({"path": "a"}),
            "call_1".to_owned()
        )]
    );
}

#[tokio::test(flavor = "current_thread")]
async fn several_calls_in_one_answer_are_each_read_and_keep_their_ids() {
    let control = control();
    let sse = chat_sse(&[
        (
            "call_1",
            CALL_TOOL,
            "{\"name\":\"tool_03\",\"arguments\":{\"path\":\"a\"}}",
        ),
        ("call_2", "tool_04", "{\"path\":\"b\"}"),
        ("call_3", READ_TOOLS, "{\"names\":[\"tool_05\"]}"),
        (
            "call_4",
            CALL_TOOL,
            "{\"name\":\"tool_06\",\"arguments\":\"{\\\"path\\\":\\\"c\\\"}\"}",
        ),
    ]);
    let run = run_chat(sse, request("fixture-model", vec![user("hi")]), &control).await;
    let calls = calls_of(&run.responses.expect("an answer"));
    let summary: Vec<(&str, &str)> = calls
        .iter()
        .map(|(name, _, id)| (name.as_str(), id.as_str()))
        .collect();
    assert_eq!(
        summary,
        [
            ("tool_03", "call_1"),
            ("tool_04", "call_2"),
            (READ_TOOLS, "call_3"),
            ("tool_06", "call_4"),
        ]
    );
    assert_eq!(calls[3].1, json!({"path": "c"}), "arguments as text");
}

#[tokio::test(flavor = "current_thread")]
async fn a_deferred_tool_called_by_its_own_name_is_valid_and_raises_no_signal() {
    let recording = RecordingSink::new();
    let control = control();
    let run = scope(
        recording.sink(),
        run_chat(
            chat_sse(&[("call_1", "tool_07", "{\"path\":\"a\"}")]),
            request("fixture-model", vec![user("hi")]),
            &control,
        ),
    )
    .await;
    let calls = calls_of(&run.responses.expect("an answer"));
    assert_eq!(calls[0].0, "tool_07");
    assert!(recording.drafts().is_empty(), "{:?}", recording.drafts());
}

/// Tools 00 to 09 are held by `files`, 10 to 14 by `docs`, and 15 to 19 by a
/// group whose own name holds a colon.
fn grouped_control() -> Arc<ToolSurfaceControl> {
    let groups: BTreeMap<String, String> = (0..20)
        .map(|n| {
            let group = match n {
                0..=9 => "files",
                10..=14 => "docs",
                _ => "a:b",
            };
            (format!("tool_{n:02}"), group.to_owned())
        })
        .collect();
    ToolSurfaceControl::new(groups, DeferralSettings::default())
}

async fn call_named(written: &str) -> (Result<Vec<(String, Value, String)>, String>, usize) {
    let recording = RecordingSink::new();
    let control = grouped_control();
    let run = scope(
        recording.sink(),
        run_chat(
            chat_sse(&[("call_1", written, "{\"path\":\"a\"}")]),
            request("fixture-model", vec![user("hi")]),
            &control,
        ),
    )
    .await;
    let drafts = recording.drafts().len();
    (
        run.responses
            .map(|responses| calls_of(&responses))
            .map_err(|error| error.code.to_string()),
        drafts,
    )
}

/// Captured from a small model: the index lists the tools under a group, and
/// the model wrote the group in front of the name. The call was refused, asked
/// again, written the same way, and the run failed with 0 tool calls. The
/// group has to be the one that holds the tool, as `call_tool` reads it.
#[tokio::test(flavor = "current_thread")]
async fn a_name_with_the_group_that_holds_the_tool_is_the_call_of_the_tool() {
    for (written, tool) in [
        ("files:tool_07", "tool_07"),
        (" files : tool_07 ", "tool_07"),
        ("docs:tool_12", "tool_12"),
        ("a:b:tool_17", "tool_17"),
    ] {
        let (calls, drafts) = call_named(written).await;
        let calls = calls.expect("an answer, not a failed run");
        assert_eq!(calls[0].0, tool, "{written}");
        assert_eq!(calls[0].1, json!({"path": "a"}), "{written}");
        assert_eq!(drafts, 0, "{written}");
    }
}

/// Another system's group in front of a tool name that this request holds in
/// another group is a call to another tool: refused, with the signal.
#[tokio::test(flavor = "current_thread")]
async fn a_group_that_does_not_hold_the_tool_is_still_refused() {
    for written in [
        "docs:tool_07",
        "github:tool_07",
        "a:tool_17",
        "b:tool_17",
        "data_analysis:tool_99",
        "files:files:tool_07",
    ] {
        let (calls, drafts) = call_named(written).await;
        assert_eq!(
            calls.expect_err("refused before output"),
            super::model_facade::TOOL_NOT_ADMITTED_CODE,
            "{written}"
        );
        assert_eq!(drafts, 1, "{written}");
    }
}

/// A deferred tool called by its own name, with a definition the run has not
/// read and arguments that do not fit it, runs nothing: the call leaves as
/// the `call_tool` call that answers with the reason and the definition. The
/// two argument shapes are those a small model wrote: a key that is none of
/// the tool's, and a list where the definition says text.
#[tokio::test(flavor = "current_thread")]
async fn a_direct_call_of_an_unread_tool_that_does_not_fit_leaves_as_a_refused_call_tool() {
    for arguments in [json!({"file_path": "a"}), json!({"path": ["a"]})] {
        let recording = RecordingSink::new();
        let control = control();
        let run = scope(
            recording.sink(),
            run_chat(
                chat_sse(&[("call_1", "tool_07", &arguments.to_string())]),
                request("fixture-model", vec![user("hi")]),
                &control,
            ),
        )
        .await;
        let calls = calls_of(&run.responses.expect("an answer, not a failed run"));
        assert_eq!(calls[0].0, CALL_TOOL, "{arguments}");
        assert_eq!(
            calls[0].1,
            json!({"name": "tool_07", "arguments": arguments}),
            "{arguments}"
        );
        assert_eq!(calls[0].2, "call_1", "the call id is kept");
        assert!(
            recording.drafts().is_empty(),
            "no signal: the tool is the request's own"
        );
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_direct_call_that_fits_or_that_names_a_read_tool_is_made_as_it_was() {
    let control = control();
    let run = run_chat(
        chat_sse(&[("call_1", "tool_07", "{\"path\":\"a\"}")]),
        request("fixture-model", vec![user("hi")]),
        &control,
    )
    .await;
    assert_eq!(calls_of(&run.responses.expect("an answer"))[0].0, "tool_07");
    // Once its definition is in the history, the same call is the tool's.
    let mut read = request("fixture-model", vec![user("hi")]);
    read.contents.push(Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new(
                READ_TOOLS,
                json!({"tools": [{"name": "tool_07", "parameters": {"type": "object"}}]}),
            ),
            id: Some("r1".to_owned()),
            annotations: None,
        }],
    });
    let run = run_chat(
        chat_sse(&[("call_2", "tool_07", "{\"file_path\":\"a\"}")]),
        read,
        &control,
    )
    .await;
    assert_eq!(calls_of(&run.responses.expect("an answer"))[0].0, "tool_07");
}

/// The event of one answer's call, as the runtime stores it.
fn stored_content(call: &(String, Value, String)) -> Content {
    Content {
        role: "model".to_owned(),
        parts: vec![Part::FunctionCall {
            name: call.0.clone(),
            args: call.1.clone(),
            id: Some(call.2.clone()),
            thought_signature: None,
        }],
    }
}

fn stored_event(call: &(String, Value, String)) -> adk_rust::Event {
    let mut event = adk_rust::Event::with_id("batch-1", "invocation-1");
    event.llm_response.content = Some(stored_content(call));
    event
}

/// An agent launched by the orchestrator (`/orch-v1:`) that calls a saved
/// pipeline as a durable thread (`/pt1:`) pauses and is resumed. The thread
/// and the receipts of the call are derived from the call's tool name and its
/// arguments, so with its tools deferred the call must reach the runtime as the
/// real tool's call, the same one a request that sends every definition gives.
#[tokio::test(flavor = "current_thread")]
async fn a_deferred_pipeline_call_has_the_lineage_of_the_real_tool_and_survives_the_resume() {
    use crate::agents::application_pipeline::PipelineToolCallLineage;
    let arguments = json!({"path": "a", "count": 2});
    let written = json!({"name": "tool_07", "arguments": arguments});
    // Through `call_tool`, tools deferred.
    let control = control();
    let deferred = {
        let run = run_chat(
            chat_sse(&[("call_9", CALL_TOOL, &written.to_string())]),
            request("fixture-model", vec![user("hi")]),
            &control,
        )
        .await;
        calls_of(&run.responses.expect("an answer"))
    };
    // By the tool's own name, every definition sent (the operator's switch).
    let direct = {
        let everything = control_with(DeferralSettings {
            send_all: true,
            ..DeferralSettings::default()
        });
        let run = run_chat(
            chat_sse(&[("call_9", "tool_07", &arguments.to_string())]),
            request("fixture-model", vec![user("hi")]),
            &everything,
        )
        .await;
        calls_of(&run.responses.expect("an answer"))
    };
    assert_eq!(deferred, direct, "the same call reaches the runtime");
    assert_eq!(deferred[0].0, "tool_07", "the real tool, not call_tool");
    let lineage =
        PipelineToolCallLineage::from_call(&stored_event(&deferred[0]), 0).expect("a lineage");
    let by_name =
        PipelineToolCallLineage::from_call(&stored_event(&direct[0]), 0).expect("a lineage");
    assert_eq!(lineage.identity_fields(), by_name.identity_fields());
    assert_eq!(lineage.identity_fields().3, "tool_07");
    // The resume checks the stored call against the real name and arguments.
    assert!(lineage.matches("tool_07", &arguments).expect("a check"));
    assert!(!lineage.matches(CALL_TOOL, &arguments).expect("a check"));
    // After the pause the stored call and its answer go back to the model: the
    // call is written as the model produced it, under its own id.
    let history = vec![
        user("hi"),
        stored_content(&deferred[0]),
        Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: adk_rust::FunctionResponseData::new(
                    "tool_07",
                    json!({"ok": true}),
                ),
                id: Some("call_9".to_owned()),
                annotations: None,
            }],
        },
    ];
    let run = run_chat(chat_sse(&[]), request("fixture-model", history), &control).await;
    run.responses.expect("an answer");
    let body = body_of(&run.captured, 0);
    let assistant = body["messages"]
        .as_array()
        .and_then(|messages| {
            messages
                .iter()
                .find(|message| message["role"] == "assistant")
        })
        .expect("the assistant message");
    assert_eq!(assistant["tool_calls"][0]["id"], "call_9");
    assert_eq!(assistant["tool_calls"][0]["function"]["name"], CALL_TOOL);
    let arguments_on_the_wire: Value = serde_json::from_str(
        assistant["tool_calls"][0]["function"]["arguments"]
            .as_str()
            .expect("arguments"),
    )
    .expect("JSON");
    assert_eq!(arguments_on_the_wire, written);
}

#[tokio::test(flavor = "current_thread")]
async fn a_tool_left_out_of_the_request_is_refused_by_every_route_with_the_signal() {
    let control = control();
    // By its own name: refused as it is today.
    let recording = RecordingSink::new();
    let mut left_out = request("fixture-model", vec![user("hi")]);
    left_out.tools.remove("tool_07");
    let run = scope(
        recording.sink(),
        run_chat(
            chat_sse(&[("call_1", "tool_07", "{\"path\":\"a\"}")]),
            left_out,
            &control,
        ),
    )
    .await;
    let error = run.responses.expect_err("refused before output");
    assert_eq!(error.code, super::model_facade::TOOL_NOT_ADMITTED_CODE);
    let drafts = recording.drafts();
    assert_eq!(drafts.len(), 1, "{drafts:?}");
    assert_eq!(drafts[0].signal_type(), SignalType::ToolDefinitionChanged);
    assert_eq!(drafts[0].labels(), ["reason:undeclared_call"]);
    // Through `call_tool`: the call is not replaced, the bound `call_tool`
    // answers, and the same signal is raised.
    let recording = RecordingSink::new();
    let mut left_out = request("fixture-model", vec![user("hi")]);
    left_out.tools.remove("tool_07");
    let run = scope(
        recording.sink(),
        run_chat(
            chat_sse(&[(
                "call_1",
                CALL_TOOL,
                "{\"name\":\"tool_07\",\"arguments\":{\"path\":\"a\"}}",
            )]),
            left_out,
            &control,
        ),
    )
    .await;
    let calls = calls_of(&run.responses.expect("an answer"));
    assert_eq!(calls[0].0, CALL_TOOL, "nothing is replaced");
    let drafts = recording.drafts();
    assert_eq!(drafts.len(), 1, "{drafts:?}");
    assert_eq!(drafts[0].labels(), ["reason:undeclared_call"]);
    // Through `read_tools` it is not readable either.
    let plan = control.current().expect("a plan");
    assert_eq!(
        plan.read(&json!({"names": ["tool_07"]}))["tools"],
        json!([])
    );
}

#[tokio::test(flavor = "current_thread")]
async fn arguments_that_do_not_fit_leave_as_the_call_tool_they_were() {
    let control = control();
    let arguments = "{\"name\":\"tool_03\",\"arguments\":{\"count\":1}}";
    let run = run_chat(
        chat_sse(&[("call_1", CALL_TOOL, arguments)]),
        request("fixture-model", vec![user("hi")]),
        &control,
    )
    .await;
    let calls = calls_of(&run.responses.expect("an answer"));
    assert_eq!(calls[0].0, CALL_TOOL);
    assert_eq!(calls[0].1["name"], "tool_03");
    let plan = control.current().expect("a plan");
    let answer = plan.refusal_for(&calls[0].1);
    assert_eq!(answer["definition"]["name"], "tool_03");
}

#[tokio::test(flavor = "current_thread")]
async fn history_writes_a_call_of_a_deferred_tool_as_call_tool_with_its_id() {
    let control = control();
    let history = vec![
        user("hi"),
        Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "tool_08".to_owned(),
                args: json!({"path": "a"}),
                id: Some("call_9".to_owned()),
                thought_signature: None,
            }],
        },
        Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: adk_rust::FunctionResponseData::new(
                    "tool_08",
                    json!({"ok": true}),
                ),
                id: Some("call_9".to_owned()),
                annotations: None,
            }],
        },
    ];
    let run = run_chat(chat_sse(&[]), request("fixture-model", history), &control).await;
    run.responses.expect("an answer");
    let body = body_of(&run.captured, 0);
    let wire = body["messages"].to_string();
    assert!(wire.contains("\"call_9\""));
    let assistant = body["messages"]
        .as_array()
        .and_then(|messages| {
            messages
                .iter()
                .find(|message| message["role"] == "assistant")
        })
        .expect("the assistant message");
    assert_eq!(assistant["tool_calls"][0]["function"]["name"], CALL_TOOL);
    let arguments: Value = serde_json::from_str(
        assistant["tool_calls"][0]["function"]["arguments"]
            .as_str()
            .expect("arguments"),
    )
    .expect("JSON");
    assert_eq!(
        arguments,
        json!({"name": "tool_08", "arguments": {"path": "a"}})
    );
}

#[tokio::test(flavor = "current_thread")]
async fn measuring_and_sending_use_the_same_surface() {
    let control = control();
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(chat_sse(&[]))))),
        )],
        test_model_gateway_config(),
    )
    .expect("a client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation("fixture-model", &control),
        )
        .expect("a bound model");
    let asked = request("fixture-model", vec![user("hi")]);
    let usage = bound
        .request_budget()
        .expect("a budget")
        .measure(&asked)
        .expect("a measure");
    drain(bound.generate_for_test(asked).await.expect("a stream"))
        .await
        .expect("an answer");
    let sent = captured.lock().expect("captured")[0].body.len();
    assert_eq!(
        usage.request_bytes, sent,
        "the measured body is the sent body"
    );
    assert!(usage.request_bytes < 20_000, "{}", usage.request_bytes);
}

/// One Anthropic answer: signed thinking, then one `tool_use`.
fn anthropic_sse(name: &str, input: &str) -> String {
    let delta = json!({
        "type": "content_block_delta",
        "index": 1,
        "delta": {"type": "input_json_delta", "partial_json": input}
    });
    format!(
        concat!(
            "event: message_start\n",
            "data: {{\"type\":\"message_start\",\"message\":{{\"id\":\"msg_1\",\"content\":[],\"model\":\"{model}\",\"role\":\"assistant\",\"type\":\"message\",\"usage\":{{\"input_tokens\":5,\"output_tokens\":0}}}}}}\n\n",
            "event: content_block_start\n",
            "data: {{\"type\":\"content_block_start\",\"index\":0,\"content_block\":{{\"type\":\"thinking\",\"thinking\":\"\",\"signature\":\"\"}}}}\n\n",
            "event: content_block_delta\n",
            "data: {{\"type\":\"content_block_delta\",\"index\":0,\"delta\":{{\"type\":\"thinking_delta\",\"thinking\":\"check\"}}}}\n\n",
            "event: content_block_delta\n",
            "data: {{\"type\":\"content_block_delta\",\"index\":0,\"delta\":{{\"type\":\"signature_delta\",\"signature\":\"opaque\"}}}}\n\n",
            "event: content_block_stop\n",
            "data: {{\"type\":\"content_block_stop\",\"index\":0}}\n\n",
            "event: content_block_start\n",
            "data: {{\"type\":\"content_block_start\",\"index\":1,\"content_block\":{{\"type\":\"tool_use\",\"id\":\"tool_1\",\"name\":\"{name}\",\"input\":{{}}}}}}\n\n",
            "event: content_block_delta\n",
            "data: {delta}\n\n",
            "event: content_block_stop\n",
            "data: {{\"type\":\"content_block_stop\",\"index\":1}}\n\n",
            "event: message_delta\n",
            "data: {{\"type\":\"message_delta\",\"delta\":{{\"stop_reason\":\"tool_use\",\"stop_sequence\":null}},\"usage\":{{\"output_tokens\":2}}}}\n\n",
            "event: message_stop\n",
            "data: {{\"type\":\"message_stop\"}}\n\n",
        ),
        model = MODEL,
        name = name,
        delta = delta,
    )
}

async fn run_anthropic(sse: String, control: &Arc<ToolSurfaceControl>) -> Run {
    run_anthropic_with(sse, request(MODEL, vec![user("hi")]), control).await
}

async fn run_anthropic_with(
    sse: String,
    sent: LlmRequest,
    control: &Arc<ToolSurfaceControl>,
) -> Run {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(sse)))),
        )],
        test_model_gateway_config(),
    )
    .expect("a client");
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation(MODEL, control),
        )
        .expect("a bound model");
    let responses = match bound.generate_for_test(sent).await {
        Ok(stream) => drain(stream).await,
        Err(error) => Err(error),
    };
    Run {
        responses,
        captured,
    }
}

#[tokio::test(flavor = "current_thread")]
async fn anthropic_sends_the_index_and_reads_a_call_tool_after_signed_thinking() {
    let control = control();
    let input = "{\"name\":\"tool_03\",\"arguments\":{\"path\":\"a\"}}";
    let run = run_anthropic(anthropic_sse(CALL_TOOL, input), &control).await;
    let responses = run.responses.expect("an answer");
    let body = body_of(&run.captured, 0);
    let names: Vec<&str> = body["tools"]
        .as_array()
        .expect("tools")
        .iter()
        .filter_map(|tool| tool["name"].as_str())
        .collect();
    assert_eq!(names, [CALL_TOOL, READ_TOOLS]);
    let system = body["system"].to_string();
    assert!(system.contains("<tool_index>"), "{system}");
    assert_eq!(
        calls_of(&responses),
        [(
            "tool_03".to_owned(),
            json!({"path": "a"}),
            "tool_1".to_owned()
        )]
    );
    assert!(
        responses
            .iter()
            .filter_map(|response| response.content.as_ref())
            .flat_map(|content| content.parts.iter())
            .any(|part| matches!(part, Part::Thinking { signature: Some(signature), .. } if signature == "opaque")),
        "the signed thinking before the call stays"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn anthropic_refuses_an_undeclared_name_and_reads_a_direct_name_as_valid() {
    let control = control();
    let recording = RecordingSink::new();
    let run = scope(
        recording.sink(),
        run_anthropic(anthropic_sse("tool_09", "{\"path\":\"a\"}"), &control),
    )
    .await;
    let calls = calls_of(&run.responses.expect("a deferred tool by its own name"));
    assert_eq!(calls[0].0, "tool_09");
    assert_eq!(recording.drafts().len(), 0);

    let recording = RecordingSink::new();
    let run = scope(
        recording.sink(),
        run_anthropic(anthropic_sse("gh", "{}"), &control),
    )
    .await;
    // Thinking was already streamed, so the undeclared call is dropped, as
    // it is without the deferral.
    let responses = run.responses.expect("the call is dropped");
    assert_eq!(calls_of(&responses).len(), 0);
    assert_eq!(recording.drafts().len(), 1);
}

/// The arguments of the first `call_tool` on the wire of a request.
fn written_call_tool_arguments(body: &Value) -> String {
    body["messages"]
        .as_array()
        .and_then(|messages| {
            messages
                .iter()
                .find(|message| message["role"] == "assistant")
        })
        .and_then(|message| message["tool_calls"][0]["function"]["arguments"].as_str())
        .expect("call_tool arguments")
        .to_owned()
}

/// Story 4 (#4810): a call paused for approval is the real tool's call, and
/// after a restart (a new control, a new plan) the same call is written to
/// the model as the `call_tool` it came as, with the same id and the same
/// arguments, byte for byte.
#[tokio::test(flavor = "current_thread")]
async fn a_call_paused_for_approval_survives_a_restart_byte_for_byte() {
    let text = "{\"name\":\"tool_09\",\"arguments\":{\"path\":\"a b\",\"count\":3}}";
    let first = control();
    let run = run_chat(
        chat_sse(&[("call_7", CALL_TOOL, text)]),
        request("fixture-model", vec![user("hi")]),
        &first,
    )
    .await;
    let calls = calls_of(&run.responses.expect("an answer"));
    // What approval, journal and the pause record see: the real tool.
    assert_eq!(calls[0].0, "tool_09");
    assert_eq!(calls[0].1, json!({"path": "a b", "count": 3}));
    assert_eq!(calls[0].2, "call_7");
    let (name, args, id) = calls[0].clone();
    // The restart: a second control, as a new assembly makes one.
    let second = control();
    let history = vec![
        user("hi"),
        Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: name.clone(),
                args: args.clone(),
                id: Some(id.clone()),
                thought_signature: None,
            }],
        },
        Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: adk_rust::FunctionResponseData::new(&name, json!({"ok": true})),
                id: Some(id.clone()),
                annotations: None,
            }],
        },
    ];
    let rerun = run_chat(chat_sse(&[]), request("fixture-model", history), &second).await;
    rerun.responses.expect("an answer");
    let body = body_of(&rerun.captured, 0);
    assert!(body["messages"].to_string().contains("\"call_7\""));
    let written = written_call_tool_arguments(&body);
    // The same call, the same arguments: what was approved is what is sent.
    let first_made: Value = serde_json::from_str(text).expect("JSON");
    let written_value: Value = serde_json::from_str(&written).expect("JSON");
    assert_eq!(
        written_value, first_made,
        "the call as the model first made it"
    );
    assert_eq!(
        serde_json::to_string(&written_value["arguments"]).expect("text"),
        serde_json::to_string(&args).expect("text"),
        "the approved arguments, byte for byte"
    );
}

/// What a recorded answer holds, as the agent loop stores it: the real call and
/// its result, under the id of the model's call.
fn stored_exchange(name: &str, args: &Value, id: &str) -> Vec<Content> {
    vec![
        user("hi"),
        Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: name.to_owned(),
                args: args.clone(),
                id: Some(id.to_owned()),
                thought_signature: None,
            }],
        },
        Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: adk_rust::FunctionResponseData::new(name, json!({"ok": true})),
                id: Some(id.to_owned()),
                annotations: None,
            }],
        },
    ]
}

/// The provider binds a signed thinking block to everything before it, so the
/// history must go back as the model produced it. In the run that read the
/// answer: `call_tool` with the arguments as the model wrote them (here a JSON
/// text), and a direct call untouched.
#[tokio::test(flavor = "current_thread")]
async fn the_run_writes_its_own_calls_back_exactly_as_the_model_produced_them() {
    let control = control();
    let produced = "{\"name\":\"tool_09\",\"arguments\":\"{\\\"path\\\":\\\"a\\\"}\"}";
    let run = run_chat(
        chat_sse(&[("call_t", CALL_TOOL, produced)]),
        request("fixture-model", vec![user("hi")]),
        &control,
    )
    .await;
    let calls = calls_of(&run.responses.expect("an answer"));
    assert_eq!(calls[0].0, "tool_09", "the loop runs the real tool");
    let (name, args, id) = calls[0].clone();
    let again = run_chat(
        chat_sse(&[]),
        request("fixture-model", stored_exchange(&name, &args, &id)),
        &control,
    )
    .await;
    again.responses.expect("an answer");
    let written: Value =
        serde_json::from_str(&written_call_tool_arguments(&body_of(&again.captured, 0)))
            .expect("JSON");
    let first: Value = serde_json::from_str(produced).expect("JSON");
    assert_eq!(written, first, "the arguments stay a text, as produced");
}

/// Replay after a restart when the plan has changed meanwhile: the operator
/// switched to `full`, or the tool is gone. The history is accepted and goes
/// out under the real names; nothing is rewritten into a `call_tool` the
/// request does not hold.
#[tokio::test(flavor = "current_thread")]
async fn a_replay_after_the_plan_changed_still_goes_out_whole() {
    let call = json!({"path": "a b", "count": 3});
    // The setting was switched to `full`.
    let groups: BTreeMap<String, String> = (0..20)
        .map(|n| (format!("tool_{n:02}"), "files".to_owned()))
        .collect();
    let full = ToolSurfaceControl::new(
        groups,
        DeferralSettings {
            send_all: true,
            ..DeferralSettings::default()
        },
    );
    let run = run_chat(
        chat_sse(&[]),
        request("fixture-model", stored_exchange("tool_09", &call, "call_7")),
        &full,
    )
    .await;
    run.responses.expect("an answer");
    let body = body_of(&run.captured, 0);
    assert!(!names_of_sent_tools(&body).contains(&CALL_TOOL.to_owned()));
    assert!(body["messages"].to_string().contains("\"tool_09\""));
    assert!(body["messages"].to_string().contains("\"call_7\""));

    // The tool is gone from the request.
    let mut gone = request("fixture-model", stored_exchange("tool_09", &call, "call_7"));
    gone.tools.remove("tool_09");
    let run = run_chat(chat_sse(&[]), gone, &control()).await;
    run.responses.expect("an answer");
    let body = body_of(&run.captured, 0);
    assert!(body["messages"].to_string().contains("\"call_7\""));
}

#[tokio::test(flavor = "current_thread")]
async fn call_tool_naming_a_direct_tool_runs_it_and_loose_values_agree_with_a_direct_call() {
    let settings = DeferralSettings {
        kept: vec!["files".to_owned()],
        ..DeferralSettings::default()
    };
    let groups: BTreeMap<String, String> = (0..20)
        .map(|n| {
            let group = if n % 2 == 0 { "files" } else { "other" };
            (format!("tool_{n:02}"), group.to_owned())
        })
        .collect();
    let control = ToolSurfaceControl::new(groups, settings);
    // The even tools are kept direct, the odd ones deferred. A direct tool
    // named in call_tool runs as the real call, like a call of its own.
    let by_call_tool =
        "{\"name\":\"tool_00\",\"arguments\":\"{\\\"path\\\":\\\"a\\\",\\\"count\\\":\\\"5\\\"}\"}";
    let run = run_chat(
        chat_sse(&[
            ("call_a", CALL_TOOL, by_call_tool),
            ("call_b", "tool_00", "{\"path\":\"a\",\"count\":\"5\"}"),
        ]),
        request("fixture-model", vec![user("hi")]),
        &control,
    )
    .await;
    let calls = calls_of(&run.responses.expect("an answer"));
    assert_eq!(calls.len(), 2);
    assert_eq!(calls[0].0, "tool_00");
    assert_eq!(calls[0].0, calls[1].0);
    // Through call_tool a text that is exactly a number is read as the number
    // the definition declares; a direct call is left to the tool.
    assert_eq!(calls[0].1, json!({"path": "a", "count": 5}));
    assert_eq!(calls[1].1, json!({"path": "a", "count": "5"}));
}

fn rejection(status: u16, message: &str) -> http::Response<Body> {
    http::Response::builder()
        .status(status)
        .version(http::Version::HTTP_2)
        .header("content-type", "application/json")
        .body(Body::new(Full::new(Bytes::from(
            json!({"error": {"type": "invalid_request_error", "message": message}}).to_string(),
        ))))
        .expect("a rejection")
}

const MISMATCH: &str = "messages.1.content.0: Invalid `signature` in `thinking` block. The block is bound to a different conversation. Remove the block, or set `thinking.block_binding.prefix_mismatch_behavior` to \"drop_block\".";

/// A tool loop with a signed thinking block of the model, as the facade
/// stores it.
fn loop_with_signed_thinking() -> LlmRequest {
    request(
        MODEL,
        vec![
            user("hi"),
            Content {
                role: "model".to_owned(),
                parts: vec![
                    Part::Thinking {
                        thinking: "check".to_owned(),
                        signature: Some("opaque".to_owned()),
                    },
                    Part::FunctionCall {
                        name: "tool_09".to_owned(),
                        args: json!({"path": "a"}),
                        id: Some("toolu_1".to_owned()),
                        thought_signature: None,
                    },
                ],
            },
            Content {
                role: "function".to_owned(),
                parts: vec![Part::FunctionResponse {
                    function_response: adk_rust::FunctionResponseData::new(
                        "tool_09",
                        json!({"ok": true}),
                    ),
                    id: Some("toolu_1".to_owned()),
                    annotations: None,
                }],
            },
        ],
    )
}

async fn run_anthropic_outcomes(outcomes: Vec<http::Response<Body>>) -> Run {
    run_anthropic_outcomes_with(outcomes, &control()).await
}

async fn run_anthropic_outcomes_with(
    outcomes: Vec<http::Response<Body>>,
    control: &Arc<ToolSurfaceControl>,
) -> Run {
    let (client, captured) = test_model_gateway_client(
        outcomes
            .into_iter()
            .map(TestModelGatewayOutcome::Response)
            .collect(),
        test_model_gateway_config(),
    )
    .expect("a client");
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation(MODEL, control),
        )
        .expect("a bound model");
    let responses = match bound.generate_for_test(loop_with_signed_thinking()).await {
        Ok(stream) => drain(stream).await,
        Err(error) => Err(error),
    };
    Run {
        responses,
        captured,
    }
}

fn ok_answer() -> http::Response<Body> {
    test_model_gateway_response(Body::new(Full::new(Bytes::from(anthropic_sse(
        "tool_09",
        "{\"path\":\"b\"}",
    )))))
}

fn sent_count(run: &Run) -> usize {
    run.captured.lock().expect("captured").len()
}

#[tokio::test(flavor = "current_thread")]
async fn a_thinking_block_bound_to_another_conversation_is_sent_again_without_thinking() {
    let run = run_anthropic_outcomes(vec![rejection(400, MISMATCH), ok_answer()]).await;
    run.responses.as_ref().expect("the second send answers");
    assert_eq!(sent_count(&run), 2);
    let first = body_of(&run.captured, 0).to_string();
    let second = body_of(&run.captured, 1).to_string();
    assert!(
        first.contains("\"type\":\"thinking\""),
        "the first send had it"
    );
    assert!(
        !second.contains("\"thinking\""),
        "the second has none: {second}"
    );
    assert!(second.contains("toolu_1"), "the loop itself is kept");
}

#[tokio::test(flavor = "current_thread")]
async fn the_same_refusal_twice_is_the_error_and_nothing_is_sent_a_third_time() {
    let run = run_anthropic_outcomes(vec![
        rejection(400, MISMATCH),
        rejection(400, MISMATCH),
        ok_answer(),
    ])
    .await;
    let error = run.responses.as_ref().expect_err("the error");
    assert_eq!(error.code, "model_gateway.rejected");
    assert_eq!(sent_count(&run), 2);
}

#[tokio::test(flavor = "current_thread")]
async fn any_other_rejection_is_not_sent_again() {
    for (status, message) in [
        (
            400,
            "messages.1: tool_use ids were found without tool_result blocks",
        ),
        (422, MISMATCH),
        (404, MISMATCH),
    ] {
        let run = run_anthropic_outcomes(vec![rejection(status, message), ok_answer()]).await;
        assert!(run.responses.is_err(), "{status} {message}");
        assert_eq!(sent_count(&run), 1, "{status} {message}");
    }
}

/// ADR-0073, story 4812: "Send all" of the model holds wherever a control is
/// bound, because the decision reads it from the budget of the model the
/// request goes to. Each run below binds its control the way its path does:
/// an agent and a pipeline node with the settings of the run, a nested agent,
/// a sub-agent and a child resumed after a restart with the settings of a
/// child (`DeferralSettings::default()`), and the model's own budget.
async fn sent_names_for(send_all_tools: bool, control: Arc<ToolSurfaceControl>) -> Vec<String> {
    let run = run_chat_for_model(
        chat_sse(&[]),
        request("fixture-model", vec![user("hi")]),
        invocation_of_model("fixture-model", &control, send_all_tools),
    )
    .await;
    run.responses.expect("an answer");
    names_of_sent_tools(&body_of(&run.captured, 0))
}

#[tokio::test(flavor = "current_thread")]
async fn send_all_of_the_model_sends_every_definition_for_the_agent_of_the_run() {
    let names = sent_names_for(true, control()).await;
    assert_eq!(names.len(), 20, "{names:?}");
    assert!(!names.iter().any(|name| name == READ_TOOLS));
}

#[tokio::test(flavor = "current_thread")]
async fn send_all_of_the_model_sends_every_definition_for_a_pipeline_node() {
    // The node binds a fresh control with the default settings, and the
    // budget of the pipeline's model.
    let groups: BTreeMap<String, String> = (0..20)
        .map(|n| (format!("tool_{n:02}"), "files".to_owned()))
        .collect();
    let control = ToolSurfaceControl::new(groups, DeferralSettings::default());
    assert_eq!(sent_names_for(true, control).await.len(), 20);
}

#[tokio::test(flavor = "current_thread")]
async fn send_all_of_the_model_sends_every_definition_for_a_nested_agent() {
    let groups: BTreeMap<String, String> = (0..20)
        .map(|n| (format!("tool_{n:02}"), "files".to_owned()))
        .collect();
    let control = ToolSurfaceControl::new(
        groups,
        DeferralSettings {
            send_all: false,
            ..DeferralSettings::default()
        },
    );
    assert_eq!(sent_names_for(true, control).await.len(), 20);
}

#[tokio::test(flavor = "current_thread")]
async fn send_all_of_the_model_sends_every_definition_for_a_sub_agent_and_a_resumed_child() {
    // Both bind a `pending` control with the default settings and learn the
    // groups once their tools are bound.
    let control = ToolSurfaceControl::pending(DeferralSettings::default());
    control.bind_groups(
        (0..20)
            .map(|n| (format!("tool_{n:02}"), "files".to_owned()))
            .collect(),
    );
    assert_eq!(sent_names_for(true, control).await.len(), 20);
}

#[tokio::test(flavor = "current_thread")]
async fn automatic_still_sends_the_index_when_the_model_does_not_say_send_all() {
    let names = sent_names_for(false, control()).await;
    assert_eq!(names, [CALL_TOOL, READ_TOOLS]);
}

#[test]
fn the_operators_switch_applies_to_every_control_whatever_its_path_settings() {
    // The switch is global, so it is tested through the one function that
    // reads it, with the switch passed in.
    for kept in [Vec::new(), vec!["files".to_owned()]] {
        let control = ToolSurfaceControl::pending(DeferralSettings {
            send_all: false,
            kept,
            ..DeferralSettings::default()
        });
        assert!(!control.settings_with_operator(false).send_all);
        assert!(control.settings_with_operator(true).send_all);
    }
}

/// One refused call of `call_tool`.
fn refuse_once(control: &Arc<ToolSurfaceControl>) {
    control.note_refusal(&json!({"name": "ghost_0"}));
}

#[tokio::test(flavor = "current_thread")]
async fn after_the_first_refused_call_every_definition_is_sent_and_call_tool_still_runs_a_tool() {
    let control = control();
    refuse_once(&control);
    let sse = chat_sse(&[(
        "call_9",
        CALL_TOOL,
        "{\"name\":\"tool_03\",\"arguments\":{\"path\":\"a\"}}",
    )]);
    let run = run_chat(sse, request("fixture-model", vec![user("hi")]), &control).await;
    let calls = calls_of(&run.responses.expect("an answer"));
    assert_eq!(
        calls[0].0, "tool_03",
        "a call through call_tool still runs the tool it names"
    );
    let body = body_of(&run.captured, 0);
    let names = names_of_sent_tools(&body);
    assert_eq!(names.len(), 20, "{names:?}");
    assert!(
        !names.contains(&CALL_TOOL.to_owned()) && !names.contains(&READ_TOOLS.to_owned()),
        "the two tools leave in the same switch: {names:?}"
    );
    let system = body["messages"][0]["content"].as_str().unwrap_or_default();
    assert!(
        !system.contains("<tool_index>"),
        "no index once every definition is sent"
    );
    assert!(control.fell_back());
}

/// ADR-0073: after the fallback every definition goes out, whatever the author
/// keeps ready: the kept group is not the only one sent, and no index is left.
#[tokio::test(flavor = "current_thread")]
async fn after_the_fallback_every_definition_is_sent_whatever_is_kept_ready() {
    let groups: BTreeMap<String, String> = (0..20)
        .map(|n| {
            let group = if n < 4 { "files" } else { "web" };
            (format!("tool_{n:02}"), group.to_owned())
        })
        .collect();
    let control = ToolSurfaceControl::new(
        groups,
        DeferralSettings {
            kept: vec!["files".to_owned()],
            ..DeferralSettings::default()
        },
    );
    refuse_once(&control);
    let run = run_chat(
        chat_sse(&[]),
        request("fixture-model", vec![user("hi")]),
        &control,
    )
    .await;
    run.responses.expect("an answer");
    let body = body_of(&run.captured, 0);
    let names = names_of_sent_tools(&body);
    assert_eq!(names.len(), 20, "{names:?}");
    assert!(
        !names.contains(&CALL_TOOL.to_owned()) && !names.contains(&READ_TOOLS.to_owned()),
        "the two tools leave in the same switch: {names:?}"
    );
    let system = body["messages"][0]["content"].as_str().unwrap_or_default();
    assert!(!system.contains("<tool_index>"));
    assert!(control.fell_back());
}

#[tokio::test(flavor = "current_thread")]
async fn one_correction_of_a_written_call_changes_nothing() {
    let control = control();
    assert_eq!(control.take_text_correction(), Some(1));
    let run = run_chat(
        chat_sse(&[]),
        request("fixture-model", vec![user("hi")]),
        &control,
    )
    .await;
    run.responses.expect("an answer");
    assert_eq!(
        names_of_sent_tools(&body_of(&run.captured, 0)),
        [CALL_TOOL, READ_TOOLS]
    );
    assert!(!control.fell_back());
}

/// A refused call on the Anthropic route keeps the surface as it is: the
/// provider binds a thinking block to the system text, the tool list and every
/// earlier message. A mismatch that still comes is met by the one retry
/// without thinking, with the same list.
#[tokio::test(flavor = "current_thread")]
async fn a_refused_call_keeps_the_surface_on_the_anthropic_route() {
    let control = control();
    refuse_once(&control);
    let run =
        run_anthropic_outcomes_with(vec![rejection(400, MISMATCH), ok_answer()], &control).await;
    run.responses.as_ref().expect("the second send answers");
    assert_eq!(sent_count(&run), 2);
    for index in 0..2 {
        let body = body_of(&run.captured, index);
        let names: Vec<&str> = body["tools"]
            .as_array()
            .map(|tools| {
                tools
                    .iter()
                    .filter_map(|tool| tool["name"].as_str())
                    .collect()
            })
            .unwrap_or_default();
        assert_eq!(names, [CALL_TOOL, READ_TOOLS], "the same two tools");
        assert!(body["system"].to_string().contains("<tool_index>"));
    }
    assert!(
        !body_of(&run.captured, 1)
            .to_string()
            .contains("\"type\":\"thinking\"")
    );
    assert!(!control.fell_back());
}

// ── a call written as text ───────────────────────────────────────────────────

/// The answer of a captured run: a call as text, the last brace missing.
const WRITTEN: &str =
    r#"{"name":"call_tool","args":{"name":"tool_03","args":{"arguments":{"path":"a"}}}"#;

fn text_sse(pieces: &[&str]) -> String {
    let mut out = String::new();
    for piece in pieces {
        let chunk = json!({"choices": [{"delta": {"content": piece}, "finish_reason": null}]});
        let _ = write!(out, "data: {chunk}\n\n");
    }
    out.push_str("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n");
    out.push_str("data: [DONE]\n\n");
    out
}

fn anthropic_text_sse(pieces: &[&str]) -> String {
    let mut out = format!(
        "event: message_start\ndata: {{\"type\":\"message_start\",\"message\":{{\"id\":\"msg_1\",\"content\":[],\"model\":\"{MODEL}\",\"role\":\"assistant\",\"type\":\"message\",\"usage\":{{\"input_tokens\":5,\"output_tokens\":0}}}}}}\n\n\
         event: content_block_start\ndata: {{\"type\":\"content_block_start\",\"index\":0,\"content_block\":{{\"type\":\"text\",\"text\":\"\"}}}}\n\n"
    );
    for piece in pieces {
        let delta = json!({"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": piece}});
        let _ = write!(out, "event: content_block_delta\ndata: {delta}\n\n");
    }
    out.push_str(
        "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n\
         event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":2}}\n\n\
         event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
    );
    out
}

fn shown_text(responses: &[LlmResponse]) -> String {
    responses
        .iter()
        .filter_map(|response| response.content.as_ref())
        .flat_map(|content| content.parts.iter())
        .filter_map(|part| match part {
            Part::Text { text } => Some(text.as_str()),
            _ => None,
        })
        .collect()
}

fn ends_the_turn(responses: &[LlmResponse]) -> bool {
    responses.last().is_some_and(|last| last.turn_complete)
}

/// Both facades, the same claims: a call written as text is no answer.
async fn answer_of(
    provider: &str,
    pieces: &[&str],
    control: &Arc<ToolSurfaceControl>,
) -> Vec<LlmResponse> {
    let run = if provider == "openai" {
        run_chat(
            text_sse(pieces),
            request("fixture-model", vec![user("hi")]),
            control,
        )
        .await
    } else {
        run_anthropic(anthropic_text_sse(pieces), control).await
    };
    run.responses.expect("an answer")
}

#[tokio::test(flavor = "current_thread")]
async fn an_answer_that_is_only_a_written_call_is_not_shown_and_becomes_a_refused_call() {
    for provider in ["openai", "anthropic"] {
        let control = control();
        let responses = answer_of(
            provider,
            &[&WRITTEN[..9], &WRITTEN[9..40], &WRITTEN[40..]],
            &control,
        )
        .await;
        assert_eq!(
            shown_text(&responses),
            "",
            "{provider}: nothing of it is shown"
        );
        let calls = calls_of(&responses);
        assert_eq!(calls.len(), 1, "{provider}");
        assert_eq!(calls[0].0, CALL_TOOL);
        assert_eq!(
            calls[0].1,
            json!({"written_as_text": true}),
            "nothing in the text is read"
        );
        assert!(
            !ends_the_turn(&responses),
            "{provider}: the turn goes on to the correction"
        );
    }
}

#[tokio::test(flavor = "current_thread")]
async fn ordinary_text_comes_out_the_same_split_at_every_position() {
    let answers = [
        "Done. The plan has seven steps.",
        "{\"name\": \"Alice\", \"age\": 3}",
        "```text\nok\n```",
    ];
    for provider in ["openai", "anthropic"] {
        for answer in answers {
            for cut in 0..=answer.len() {
                if !answer.is_char_boundary(cut) {
                    continue;
                }
                let pieces: Vec<&str> = [&answer[..cut], &answer[cut..]]
                    .into_iter()
                    .filter(|piece| !piece.is_empty())
                    .collect();
                let responses = answer_of(provider, &pieces, &control()).await;
                assert_eq!(shown_text(&responses), answer, "{provider} cut {cut}");
                assert_eq!(calls_of(&responses).len(), 0);
                assert!(
                    ends_the_turn(&responses),
                    "{provider}: an answer ends the turn"
                );
            }
        }
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_json_answer_that_is_not_a_call_is_shown_whole() {
    for provider in ["openai", "anthropic"] {
        let text = r#"{"name":"Alice","arguments":{"a":1}}"#;
        let responses = answer_of(provider, &[&text[..7], &text[7..]], &control()).await;
        assert_eq!(shown_text(&responses), text, "{provider}");
        assert_eq!(calls_of(&responses).len(), 0);
    }
}

#[tokio::test(flavor = "current_thread")]
async fn after_two_corrections_the_text_is_shown_as_it_is() {
    for provider in ["openai", "anthropic"] {
        let control = control();
        assert_eq!(control.take_text_correction(), Some(1));
        assert_eq!(control.take_text_correction(), Some(2));
        let responses = answer_of(provider, &[WRITTEN], &control).await;
        assert_eq!(
            shown_text(&responses),
            WRITTEN,
            "{provider}: a person who asks for it gets it"
        );
        assert_eq!(calls_of(&responses).len(), 0);
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_request_that_did_not_offer_call_tool_holds_nothing() {
    let control = control();
    let mut small = request("fixture-model", vec![user("hi")]);
    small.tools.retain(|name, _| name == "tool_00");
    let run = run_chat(text_sse(&[WRITTEN]), small, &control).await;
    let responses = run.responses.expect("an answer");
    assert_eq!(shown_text(&responses), WRITTEN);
    assert_eq!(calls_of(&responses).len(), 0);
}

/// A stream that ends before the answer is complete (the caller went away, or
/// the provider did): text still held was never shown.
#[tokio::test(flavor = "current_thread")]
async fn text_held_when_the_stream_ends_early_has_shown_nothing() {
    let control = control();
    let unfinished = {
        let chunk =
            json!({"choices": [{"delta": {"content": &WRITTEN[..12]}, "finish_reason": null}]});
        format!("data: {chunk}\n\n")
    };
    let (client, _) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(unfinished)))),
        )],
        test_model_gateway_config(),
    )
    .expect("a client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation("fixture-model", &control),
        )
        .expect("a bound model");
    let mut stream = bound
        .generate_for_test(request("fixture-model", vec![user("hi")]))
        .await
        .expect("a stream");
    let mut shown = Vec::new();
    while let Some(Ok(response)) = stream.next().await {
        shown.push(response);
    }
    assert_eq!(shown_text(&shown), "");
}

fn ids_of(responses: &[LlmResponse]) -> Vec<String> {
    calls_of(responses)
        .into_iter()
        .map(|(_, _, id)| id)
        .collect()
}

/// One correction in each of two turns of the same conversation: the call ids
/// differ (a history with two equal ids is a 400), and the same turn written
/// again after a resume has the same id.
#[tokio::test(flavor = "current_thread")]
async fn the_correction_of_each_turn_has_its_own_id_and_the_same_one_on_a_resume() {
    for provider in ["openai", "anthropic"] {
        let mut ids = Vec::new();
        for history in [1_usize, 3, 1] {
            let control = control();
            let messages: Vec<Content> = (0..history).map(|_| user("hi")).collect();
            let run = if provider == "openai" {
                run_chat(
                    text_sse(&[WRITTEN]),
                    request("fixture-model", messages),
                    &control,
                )
                .await
            } else {
                let sent = request(MODEL, messages);
                run_anthropic_with(anthropic_text_sse(&[WRITTEN]), sent, &control).await
            };
            ids.extend(ids_of(&run.responses.expect("an answer")));
        }
        assert_eq!(ids.len(), 3, "{provider}");
        assert_ne!(ids[0], ids[1], "{provider}: two turns, two ids");
        assert_eq!(ids[0], ids[2], "{provider}: stable on a resume");
    }
}

/// The text names a tool of the request, with arguments: it is a call only
/// once the run has used `read_tools` or `call_tool`; before, it is an answer.
#[tokio::test(flavor = "current_thread")]
async fn a_text_naming_a_request_tool_is_a_call_only_after_the_surface_was_used() {
    let text = r#"{"name":"tool_03","arguments":{"path":"a"}}"#;
    for provider in ["openai", "anthropic"] {
        let control = control();
        let responses = answer_of(provider, &[text], &control).await;
        assert_eq!(shown_text(&responses), text, "{provider}");
        assert_eq!(calls_of(&responses).len(), 0);
        control.note_surface_used();
        let responses = answer_of(provider, &[text], &control).await;
        assert_eq!(shown_text(&responses), "", "{provider}");
        assert_eq!(calls_of(&responses).len(), 1, "{provider}");
    }
}

/// The Responses route holds and corrects the same way.
#[tokio::test(flavor = "current_thread")]
async fn the_responses_route_holds_a_written_call_and_shows_other_text_whole() {
    let model = "global.openai.gpt-6-luna";
    for (answer, written) in [(WRITTEN, true), ("Done. Seven steps.", false)] {
        let mut sse = String::new();
        for piece in [&answer[..answer.len() / 2], &answer[answer.len() / 2..]] {
            let event = json!({"type": "response.output_text.delta", "delta": piece});
            let _ = write!(sse, "event: response.output_text.delta\ndata: {event}\n\n");
        }
        sse.push_str("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":12,\"output_tokens\":9,\"total_tokens\":21}}}\n\n");
        let control = control();
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(sse)))),
            )],
            test_model_gateway_config(),
        )
        .expect("a client");
        let mut invocation = invocation(model, &control);
        invocation.reasoning_effort =
            Some(super::openai_compatible_facade::ModelReasoningEffort::Auto);
        invocation.reasoning = crate::agents::request::ModelReasoning::parse("effort", false);
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation,
            )
            .expect("a bound model");
        let responses = drain(
            bound
                .generate_for_test(request(model, vec![user("hi")]))
                .await
                .expect("a stream"),
        )
        .await
        .expect("an answer");
        if written {
            assert_eq!(shown_text(&responses), "");
            assert_eq!(calls_of(&responses).len(), 1);
            assert!(!ends_the_turn(&responses));
        } else {
            assert_eq!(shown_text(&responses), answer);
            assert_eq!(calls_of(&responses).len(), 0);
            assert!(ends_the_turn(&responses));
        }
    }
}

/// With the surface `full`, the tool definitions on the wire are the bound
/// ones, unchanged and in the same order as a run with no control at all (the
/// request an earlier release sent): the only difference is the two tools.
#[tokio::test(flavor = "current_thread")]
async fn the_full_surface_sends_the_bound_definitions_byte_for_byte() {
    async fn sent_tools(shared: Option<&Arc<ToolSurfaceControl>>) -> Value {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(chat_sse(&[]))))),
            )],
            test_model_gateway_config(),
        )
        .expect("a client");
        let plain = control();
        let mut invocation = invocation("fixture-model", shared.unwrap_or(&plain));
        if shared.is_none() {
            invocation.tool_surface = None;
        }
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation,
            )
            .expect("a bound model");
        let mut sent = request("fixture-model", vec![user("hi")]);
        sent.tools
            .retain(|name, _| name != READ_TOOLS && name != CALL_TOOL);
        drain(bound.generate_for_test(sent).await.expect("a stream"))
            .await
            .expect("an answer");
        let body = body_of(&captured, 0);
        body["tools"].clone()
    }
    let full = ToolSurfaceControl::new(
        (0..20)
            .map(|n| (format!("tool_{n:02}"), "files".to_owned()))
            .collect(),
        DeferralSettings {
            send_all: true,
            ..DeferralSettings::default()
        },
    );
    let with = sent_tools(Some(&full)).await;
    let without = sent_tools(None).await;
    assert_eq!(with.as_array().map(Vec::len), Some(20));
    assert_eq!(with, without, "the same definitions, bytes and order");
}

/// A guessed argument name of a tool whose definition the run has not read
/// is not forwarded: the call stays a `call_tool` call, which the bound tool
/// refuses with the definition (and the first refusal brings the fallback).
#[tokio::test(flavor = "current_thread")]
async fn a_guessed_argument_name_of_an_unread_tool_is_not_forwarded() {
    let control = control();
    let mut sent = request("fixture-model", vec![user("hi")]);
    sent.tools.insert(
        "tool_03".to_owned(),
        json!({
            "name": "tool_03",
            "description": format!("tool_03 does one thing. {}", "word ".repeat(230)),
            "parameters": {
                "type": "object",
                "properties": {"path": {"type": "string"}},
                "additionalProperties": false
            }
        }),
    );
    let guessed = chat_sse(&[(
        "call_7",
        CALL_TOOL,
        "{\"name\":\"tool_03\",\"arguments\":{\"file_path\":\"a\"}}",
    )]);
    let run = run_chat(guessed, sent, &control).await;
    let calls = calls_of(&run.responses.expect("an answer"));
    assert_eq!(calls[0].0, CALL_TOOL, "not replaced: {calls:?}");
    assert_eq!(calls[0].2, "call_7");
}

/// One Anthropic answer: signed thinking, then one `tool_use` for each call
/// (id, name, input text).
fn anthropic_calls_sse(calls: &[(&str, &str, &str)]) -> String {
    anthropic_answer_sse("", calls)
}

/// As [`anthropic_calls_sse`], with a text block before the calls when `prose`
/// is not empty.
fn anthropic_answer_sse(prose: &str, calls: &[(&str, &str, &str)]) -> String {
    let mut out = String::new();
    let mut send = |name: &str, data: Value| {
        let _ = write!(out, "event: {name}\ndata: {data}\n\n");
    };
    send(
        "message_start",
        json!({"type":"message_start","message":{"id":"msg_1","content":[],"model":MODEL,
            "role":"assistant","type":"message","usage":{"input_tokens":5,"output_tokens":0}}}),
    );
    let thinking_start = json!({"type":"thinking","thinking":"","signature":""});
    send(
        "content_block_start",
        json!({"type":"content_block_start","index":0,"content_block":thinking_start}),
    );
    for delta in [
        json!({"type":"thinking_delta","thinking":"check"}),
        json!({"type":"signature_delta","signature":"opaque"}),
    ] {
        send(
            "content_block_delta",
            json!({"type":"content_block_delta","index":0,"delta":delta}),
        );
    }
    send(
        "content_block_stop",
        json!({"type":"content_block_stop","index":0}),
    );
    let first_call = if prose.is_empty() {
        1
    } else {
        send(
            "content_block_start",
            json!({"type":"content_block_start","index":1,
                "content_block":{"type":"text","text":""}}),
        );
        send(
            "content_block_delta",
            json!({"type":"content_block_delta","index":1,
                "delta":{"type":"text_delta","text":prose}}),
        );
        send(
            "content_block_stop",
            json!({"type":"content_block_stop","index":1}),
        );
        2
    };
    for (offset, (id, name, input)) in calls.iter().enumerate() {
        let index = offset + first_call;
        send(
            "content_block_start",
            json!({"type":"content_block_start","index":index,
                "content_block":{"type":"tool_use","id":id,"name":name,"input":{}}}),
        );
        send(
            "content_block_delta",
            json!({"type":"content_block_delta","index":index,
                "delta":{"type":"input_json_delta","partial_json":input}}),
        );
        send(
            "content_block_stop",
            json!({"type":"content_block_stop","index":index}),
        );
    }
    send(
        "message_delta",
        json!({"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},
            "usage":{"output_tokens":2}}),
    );
    send("message_stop", json!({"type":"message_stop"}));
    out
}

/// The model's content of one answer, as the runtime stores it.
fn model_content(responses: &[LlmResponse]) -> Content {
    Content {
        role: "model".to_owned(),
        parts: responses
            .iter()
            .filter_map(|response| response.content.as_ref())
            .flat_map(|content| content.parts.clone())
            .collect(),
    }
}

fn response_part(name: &str, id: &str, answer: Value) -> Part {
    Part::FunctionResponse {
        function_response: adk_rust::FunctionResponseData::new(name, answer),
        id: Some(id.to_owned()),
        annotations: None,
    }
}

/// The messages without the cache breakpoint, which the facade moves to the
/// last message of every request and which the provider does not bind a
/// thinking block to.
fn without_cache_marks(value: &Value) -> Value {
    match value {
        Value::Object(map) => Value::Object(
            map.iter()
                .filter(|(key, _)| key.as_str() != "cache_control")
                .map(|(key, value)| (key.clone(), without_cache_marks(value)))
                .collect(),
        ),
        Value::Array(items) => Value::Array(items.iter().map(without_cache_marks).collect()),
        other => other.clone(),
    }
}

/// The request begins as the one before it: system text, tools, and every
/// earlier message.
fn assert_begins_as(step: usize, body: &Value, earlier: &Value) {
    assert_eq!(body["system"], earlier["system"], "system, request {step}");
    assert_eq!(body["tools"], earlier["tools"], "tools, request {step}");
    let (now, before) = (
        without_cache_marks(&body["messages"]),
        without_cache_marks(&earlier["messages"]),
    );
    let (now, before) = (
        now.as_array().expect("messages").clone(),
        before.as_array().expect("messages").clone(),
    );
    assert!(now.len() > before.len(), "request {step} adds messages");
    assert_eq!(
        now[..before.len()],
        before[..],
        "the messages of request {step} begin as those of the one before"
    );
}

/// One run of six requests on the Anthropic route with thinking in every
/// answer: a deferred call, a read, a refused call, an unread tool that
/// errors, two calls in one answer. Each request begins with the system text,
/// the tool list and all messages of the one before, byte for byte: that is
/// what the provider checks a thinking block against.
#[tokio::test(flavor = "current_thread")]
async fn every_request_of_an_anthropic_run_begins_as_the_one_before_it() {
    let control = control();
    let plan_of = |control: &Arc<ToolSurfaceControl>| control.current().expect("a plan");
    let steps: [Vec<(&str, &str, &str)>; 6] = [
        vec![(
            "t1",
            CALL_TOOL,
            "{\"name\":\"tool_03\",\"arguments\":{\"path\":\"a\"}}",
        )],
        vec![("t2", READ_TOOLS, "{\"names\":[\"tool_05\"]}")],
        vec![("t3", CALL_TOOL, "{\"name\":\"ghost_0\",\"arguments\":{}}")],
        vec![("t4", "tool_08", "{\"path\":\"x\"}")],
        vec![
            (
                "t5a",
                CALL_TOOL,
                "{\"name\":\"tool_03\",\"arguments\":{\"path\":\"b\"}}",
            ),
            (
                "t5b",
                CALL_TOOL,
                "{\"name\":\"tool_04\",\"arguments\":{\"path\":\"c\"}}",
            ),
        ],
        vec![],
    ];
    let mut history = vec![user("hi")];
    let mut earlier: Option<Value> = None;
    for (step, calls) in steps.iter().enumerate() {
        let sse = if calls.is_empty() {
            anthropic_text_sse(&["done"])
        } else {
            anthropic_calls_sse(calls)
        };
        let run = run_anthropic_with(sse, request(MODEL, history.clone()), &control).await;
        let responses = run.responses.expect("an answer");
        let body = body_of(&run.captured, 0);
        if let Some(earlier) = &earlier {
            assert_begins_as(step, &body, earlier);
        }
        earlier = Some(body);
        if calls.is_empty() {
            break;
        }
        let model = model_content(&responses);
        let mut answers = Vec::new();
        for part in &model.parts {
            let Part::FunctionCall { name, args, id, .. } = part else {
                continue;
            };
            let id = id.clone().unwrap_or_default();
            let answer = match name.as_str() {
                READ_TOOLS => plan_of(&control).read(args),
                "tool_08" => json!({"status": "error", "message": "no such file"}),
                _ => json!({"ok": true}),
            };
            answers.push(response_part(name, &id, answer));
        }
        if step == 2 {
            // The run refused the call of an unknown tool: the toolset counts the
            // refusal and the answer says so.
            refuse_once(&control);
            let first = model
                .parts
                .iter()
                .find_map(|part| match part {
                    Part::FunctionCall { id, .. } => id.clone(),
                    _ => None,
                })
                .expect("the refused call");
            answers = vec![response_part(
                CALL_TOOL,
                &first,
                json!({"error": "no tool named ghost_0", "hint": "read_tools lists the tools"}),
            )];
        }
        history.push(model);
        history.push(Content {
            role: "function".to_owned(),
            parts: answers,
        });
    }
    assert!(!control.fell_back(), "the surface stayed as it was");
    let last = earlier.expect("requests were made");
    assert!(
        last["messages"]
            .to_string()
            .contains("\"type\":\"thinking\""),
        "the thinking blocks of the run are in the last request"
    );
}

/// What the operator's `full` sends is what a run without the deferral sends:
/// the same system text, the same definitions in the same order, and the
/// history untouched. The second request is made with no control on the
/// invocation and the two tools of the deferral not bound, which is the
/// request of a worker before the deferral existed. The bodies are compared
/// byte for byte on both routes. What is not compared: a request recorded by
/// the 9.0.1 tag itself, which cannot be built in this tree; the encoders have
/// changed since that tag in the counting of tools, not in the body.
#[tokio::test(flavor = "current_thread")]
async fn full_sends_the_request_of_a_worker_without_the_deferral() {
    let everything = control_with(DeferralSettings {
        send_all: true,
        ..DeferralSettings::default()
    });
    let history = vec![
        user("hi"),
        Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "tool_08".to_owned(),
                args: json!({"path": "a"}),
                id: Some("t1".to_owned()),
                thought_signature: None,
            }],
        },
        Content {
            role: "function".to_owned(),
            parts: vec![response_part("tool_08", "t1", json!({"ok": true}))],
        },
    ];
    let plain = |route: &str| {
        let model = if route == "openai" {
            "fixture-model"
        } else {
            MODEL
        };
        let mut sent = request(model, history.clone());
        sent.tools.remove(CALL_TOOL);
        sent.tools.remove(READ_TOOLS);
        let mut invocation = invocation(model, &everything);
        invocation.tool_surface = None;
        (route.to_owned(), sent, invocation)
    };
    for route in ["openai", "anthropic"] {
        let model = if route == "openai" {
            "fixture-model"
        } else {
            MODEL
        };
        let (_, sent, invocation) = plain(route);
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(
                    if route == "openai" {
                        chat_sse(&[])
                    } else {
                        anthropic_text_sse(&["ok"])
                    },
                )))),
            )],
            test_model_gateway_config(),
        )
        .expect("a client");
        let scope = ClaimScopedEliteaContext::fixture(17, TOKEN);
        let project = ProjectId::from_test_number(17);
        let stream = if route == "openai" {
            let bound = client
                .bind_ordinary(&scope, project, invocation)
                .expect("a bound model");
            bound.generate_for_test(sent).await
        } else {
            let bound = client
                .bind_anthropic_ordinary(&scope, project, invocation)
                .expect("a bound model");
            bound.generate_for_test(sent).await
        };
        drain(stream.expect("a stream")).await.expect("an answer");
        let expected = captured.lock().expect("captured")[0].body.clone();
        let run = if route == "openai" {
            run_chat(chat_sse(&[]), request(model, history.clone()), &everything).await
        } else {
            run_anthropic_with(
                anthropic_text_sse(&["ok"]),
                request(model, history.clone()),
                &everything,
            )
            .await
        };
        run.responses.expect("an answer");
        let sent_body = run.captured.lock().expect("captured")[0].body.clone();
        assert_eq!(sent_body, expected, "the request of `full`, route {route}");
    }
}

/// A history of `reads` calls of `read_tools`, each answered.
fn history_of_reads(reads: usize) -> Vec<Content> {
    let mut history = vec![user("hi")];
    for n in 0..reads {
        let id = format!("r{n}");
        history.push(Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: READ_TOOLS.to_owned(),
                args: json!({"names": ["tool_05"]}),
                id: Some(id.clone()),
                thought_signature: None,
            }],
        });
        history.push(Content {
            role: "function".to_owned(),
            parts: vec![response_part(READ_TOOLS, &id, json!({"tools": []}))],
        });
    }
    history
}

/// A run that keeps reading definitions saves nothing with the list: after the
/// third answer of `read_tools` the next request sends every definition and
/// not the two tools of the deferral.
#[tokio::test(flavor = "current_thread")]
async fn the_third_read_brings_every_definition_with_the_next_request() {
    let control = control();
    let run = run_chat(
        chat_sse(&[]),
        request("fixture-model", history_of_reads(3)),
        &control,
    )
    .await;
    run.responses.expect("an answer");
    let names = names_of_sent_tools(&body_of(&run.captured, 0));
    assert_eq!(names.len(), 20, "{names:?}");
    assert!(!names.contains(&CALL_TOOL.to_owned()) && !names.contains(&READ_TOOLS.to_owned()));
    assert!(control.fell_back());
}

#[tokio::test(flavor = "current_thread")]
async fn two_reads_change_nothing_and_a_repeated_read_counts() {
    let control = control();
    let run = run_chat(
        chat_sse(&[]),
        request("fixture-model", history_of_reads(2)),
        &control,
    )
    .await;
    run.responses.expect("an answer");
    assert_eq!(
        names_of_sent_tools(&body_of(&run.captured, 0)),
        [CALL_TOOL, READ_TOOLS]
    );
    assert!(!control.fell_back());
}

#[tokio::test(flavor = "current_thread")]
async fn reads_do_not_bring_every_definition_when_they_do_not_fit_the_input() {
    let control = control();
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(chat_sse(&[]))))),
        )],
        test_model_gateway_config(),
    )
    .expect("a client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation_in("fixture-model", &control, 14_000),
        )
        .expect("a bound model");
    drain(
        bound
            .generate_for_test(request("fixture-model", history_of_reads(3)))
            .await
            .expect("a stream"),
    )
    .await
    .expect("an answer");
    let body: Value =
        serde_json::from_slice(&captured.lock().expect("captured")[0].body).expect("a JSON body");
    assert_eq!(names_of_sent_tools(&body), [CALL_TOOL, READ_TOOLS]);
    assert!(!control.fell_back());
}

#[tokio::test(flavor = "current_thread")]
async fn reads_do_not_change_the_surface_on_the_anthropic_route() {
    let control = control();
    let run = run_anthropic_with(
        anthropic_text_sse(&["ok"]),
        request(MODEL, history_of_reads(4)),
        &control,
    )
    .await;
    run.responses.expect("an answer");
    let body = body_of(&run.captured, 0);
    let names: Vec<&str> = body["tools"]
        .as_array()
        .expect("tools")
        .iter()
        .filter_map(|tool| tool["name"].as_str())
        .collect();
    assert_eq!(names, [CALL_TOOL, READ_TOOLS]);
    assert!(!control.fell_back());
}

/// A chat of 9.0 that used Smart tools selection holds calls of `invoke_tool`.
/// Under the new version the history is sent with each of them written as the
/// `call_tool` of its target, with its id, and the answer stays under that id:
/// the conversation goes on without the old tool in the list.
#[tokio::test(flavor = "current_thread")]
async fn a_chat_of_9_0_with_invoke_tool_calls_goes_on_through_call_tool() {
    let history = vec![
        user("hi"),
        Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "invoke_tool".to_owned(),
                args: json!({"tool": "tool_08", "arguments": {"path": "a"}}),
                id: Some("old_1".to_owned()),
                thought_signature: None,
            }],
        },
        Content {
            role: "function".to_owned(),
            parts: vec![response_part("invoke_tool", "old_1", json!({"ok": true}))],
        },
    ];
    let run = run_chat(
        chat_sse(&[(
            "new_1",
            CALL_TOOL,
            "{\"name\":\"tool_09\",\"arguments\":{\"path\":\"b\"}}",
        )]),
        request("fixture-model", history),
        &control(),
    )
    .await;
    let calls = calls_of(&run.responses.expect("an answer"));
    assert_eq!(
        calls[0].0, "tool_09",
        "the new call is read as the tool it names"
    );
    let body = body_of(&run.captured, 0);
    let assistant = body["messages"]
        .as_array()
        .and_then(|messages| {
            messages
                .iter()
                .find(|message| message["role"] == "assistant")
        })
        .expect("the assistant message");
    assert_eq!(assistant["tool_calls"][0]["id"], "old_1");
    assert_eq!(assistant["tool_calls"][0]["function"]["name"], CALL_TOOL);
    let arguments: Value = serde_json::from_str(
        assistant["tool_calls"][0]["function"]["arguments"]
            .as_str()
            .expect("arguments"),
    )
    .expect("JSON");
    assert_eq!(
        arguments,
        json!({"name": "tool_08", "arguments": {"path": "a"}})
    );
    assert!(!body["messages"].to_string().contains("\"invoke_tool\""));
}

/// The final answer of a captured run: a key twice and one brace too many. It
/// is a call written as text, held back and corrected, on every route.
const WRITTEN_TWICE: &str = r#"{"name":"call_tool","args":{"order_id":8123},"name":"tool_03"}}"#;

#[tokio::test(flavor = "current_thread")]
async fn a_broken_written_call_with_a_key_twice_is_corrected_and_prose_around_it_is_shown() {
    for provider in ["openai", "responses", "anthropic"] {
        let responses = text_answer(provider, &[&WRITTEN_TWICE[..20], &WRITTEN_TWICE[20..]]).await;
        assert_eq!(shown_text(&responses), "", "{provider}");
        assert_eq!(
            calls_of(&responses)[0].1,
            json!({"written_as_text": true}),
            "{provider}"
        );
        let with_prose = format!("The call is {WRITTEN_TWICE} and that is all.");
        let responses = text_answer(provider, &[&with_prose]).await;
        assert_eq!(shown_text(&responses), with_prose, "{provider}");
        assert!(calls_of(&responses).is_empty(), "{provider}");
    }
}

/// The arguments under `args` (also as JSON text) are read as the arguments
/// on every route.
#[tokio::test(flavor = "current_thread")]
async fn arguments_under_args_are_read_on_every_route() {
    let text = "{\"name\":\"tool_03\",\"args\":\"{\\\"path\\\":\\\"a\\\"}\"}";
    for provider in ["openai", "responses", "anthropic"] {
        let call = [("call_9", CALL_TOOL.to_owned(), text.to_owned())];
        let responses = responses_of(provider, answer_body(provider, "", &call), &control()).await;
        let calls = calls_of(&responses);
        assert_eq!(calls[0].0, "tool_03", "{provider}");
        assert_eq!(calls[0].1, json!({"path": "a"}), "{provider}");
    }
}

// ── the seam: what the runtime is given ──────────────────────────────────────

/// One written call: the id, the name and the arguments text of the answer.
type Written = (&'static str, String, String);

/// How `call_tool` is written for a tool name and a path.
type WrittenForm = fn(&str, &str) -> Value;

/// The model of the Responses route in these tests.
const RESPONSES_MODEL: &str = "global.openai.gpt-6-luna";

fn responses_event(out: &mut String, name: &str, data: &Value) {
    let _ = write!(out, "event: {name}\ndata: {data}\n\n");
}

fn responses_completed(out: &mut String) {
    responses_event(
        out,
        "response.completed",
        &json!({"type":"response.completed","response":{"status":"completed",
            "usage":{"input_tokens":12,"output_tokens":9,"total_tokens":21}}}),
    );
}

/// One answer of the Responses route: text, then a `function_call` item for
/// each call.
fn responses_answer_sse(prose: &str, calls: &[(&str, &str, &str)]) -> String {
    let mut out = String::new();
    if !prose.is_empty() {
        let delta = json!({"type": "response.output_text.delta", "delta": prose});
        responses_event(&mut out, "response.output_text.delta", &delta);
    }
    for (offset, (id, name, arguments)) in calls.iter().enumerate() {
        let index = offset + usize::from(!prose.is_empty());
        let item = json!({"type": "function_call", "call_id": id, "name": name});
        let mut added = item.clone();
        added["arguments"] = json!("");
        let mut done = item;
        done["arguments"] = json!(arguments);
        responses_event(
            &mut out,
            "response.output_item.added",
            &json!({"type": "response.output_item.added", "output_index": index, "item": added}),
        );
        responses_event(
            &mut out,
            "response.function_call_arguments.delta",
            &json!({"type": "response.function_call_arguments.delta",
                "output_index": index, "delta": arguments}),
        );
        responses_event(
            &mut out,
            "response.output_item.done",
            &json!({"type": "response.output_item.done", "output_index": index, "item": done}),
        );
    }
    responses_completed(&mut out);
    out
}

/// An answer of the Responses route that is only text, in pieces.
fn responses_text_sse(pieces: &[&str]) -> String {
    let mut out = String::new();
    for piece in pieces {
        let delta = json!({"type": "response.output_text.delta", "delta": piece});
        responses_event(&mut out, "response.output_text.delta", &delta);
    }
    responses_completed(&mut out);
    out
}

/// A text answer in pieces, on any of the three routes.
async fn text_answer(provider: &str, pieces: &[&str]) -> Vec<LlmResponse> {
    if provider == "responses" {
        responses_of(provider, responses_text_sse(pieces), &control()).await
    } else {
        answer_of(provider, pieces, &control()).await
    }
}

/// The answer of `provider` for the calls, as the stream the provider sends.
fn answer_body(provider: &str, prose: &str, calls: &[Written]) -> String {
    let borrowed: Vec<(&str, &str, &str)> = calls
        .iter()
        .map(|(id, name, args)| (*id, name.as_str(), args.as_str()))
        .collect();
    if provider == "responses" {
        return responses_answer_sse(prose, &borrowed);
    }
    if provider == "openai" {
        let mut out = String::new();
        if !prose.is_empty() {
            let chunk = json!({"choices": [{"delta": {"content": prose}, "finish_reason": null}]});
            let _ = write!(out, "data: {chunk}\n\n");
        }
        out.push_str(&chat_sse(&borrowed));
        out
    } else {
        anthropic_answer_sse(prose, &borrowed)
    }
}

async fn responses_of(
    provider: &str,
    body: String,
    control: &Arc<ToolSurfaceControl>,
) -> Vec<LlmResponse> {
    let (client, _) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(body)))),
        )],
        test_model_gateway_config(),
    )
    .expect("a client");
    let scope = ClaimScopedEliteaContext::fixture(17, TOKEN);
    let project = ProjectId::from_test_number(17);
    let model = match provider {
        "openai" => "fixture-model",
        "responses" => RESPONSES_MODEL,
        _ => MODEL,
    };
    let asked = request(model, vec![user("hi")]);
    let mut bound_invocation = invocation(model, control);
    if provider == "responses" {
        bound_invocation.reasoning_effort =
            Some(super::openai_compatible_facade::ModelReasoningEffort::Auto);
        bound_invocation.reasoning = crate::agents::request::ModelReasoning::parse("effort", false);
    }
    let stream_of = if provider == "anthropic" {
        client
            .bind_anthropic_ordinary(&scope, project, bound_invocation)
            .expect("a bound model")
            .generate_for_test(asked)
            .await
    } else {
        client
            .bind_ordinary(&scope, project, bound_invocation)
            .expect("a bound model")
            .generate_for_test(asked)
            .await
    };
    drain(stream_of.expect("a stream"))
        .await
        .expect("an answer")
}

/// What follows from this seam: the runtime is handed the same response for
/// a call through `call_tool` as for the same call by the tool's own name
/// (the parts, the name, the arguments, the call id, the finish reason, the
/// flags and the usage), on every route (the product always streams), in every written
/// form. So everything behind the facade gets the same input: the approval of
/// each category of tool, sign-in, target lists, guardrails, the kill switch,
/// the run limits, the audit row, the trace and the card of the chat. Any
/// difference in what those do for a deferred call would have to come from a
/// difference in this response.
#[tokio::test(flavor = "current_thread")]
async fn the_runtime_is_given_the_same_response_through_call_tool_as_by_name() {
    let arguments = |path: &str| json!({"path": path});
    // (label, how `call_tool` is written for `tool` and `path`)
    let forms: [(&str, WrittenForm); 4] = [
        (
            "plain",
            |tool, path| json!({"name": tool, "arguments": {"path": path}}),
        ),
        (
            "group:tool",
            |tool, path| json!({"name": format!("files:{tool}"), "arguments": {"path": path}}),
        ),
        (
            "args key",
            |tool, path| json!({"name": tool, "args": {"path": path}}),
        ),
        (
            "text arguments",
            |tool, path| json!({"name": tool, "arguments": json!({"path": path}).to_string()}),
        ),
    ];
    for provider in ["openai", "responses", "anthropic"] {
        {
            for (label, form) in forms {
                for (calls, prose) in [
                    (1_usize, ""),
                    (2, ""),
                    (1, "Let me look. "),
                    (2, "Two calls. "),
                ] {
                    let tools = [("c1", "tool_03", "a"), ("c2", "tool_04", "b")];
                    let by_name: Vec<Written> = tools[..calls]
                        .iter()
                        .map(|(id, tool, path)| {
                            (*id, (*tool).to_owned(), arguments(path).to_string())
                        })
                        .collect();
                    let through: Vec<Written> = tools[..calls]
                        .iter()
                        .map(|(id, tool, path)| {
                            (*id, CALL_TOOL.to_owned(), form(tool, path).to_string())
                        })
                        .collect();
                    let direct =
                        responses_of(provider, answer_body(provider, prose, &by_name), &control())
                            .await;
                    let deferred =
                        responses_of(provider, answer_body(provider, prose, &through), &control())
                            .await;
                    assert_eq!(
                        format!("{deferred:?}"),
                        format!("{direct:?}"),
                        "{provider}, {label}, {calls} call(s), prose {prose:?}"
                    );
                    assert_eq!(calls_of(&deferred).len(), calls);
                }
            }
        }
    }
}
