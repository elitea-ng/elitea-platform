//! Contract tests for the native Anthropic adapter on the Elitea channel.
use super::anthropic_facade::anthropic_message_for_test;
use elitea_object_ids::ProjectId;

use adk_rust::{
    Content, ErrorCategory, FunctionResponseData, GenerateContentConfig, LlmRequest, Part,
};
use bytes::Bytes;
use http::header::{AUTHORIZATION, CONTENT_LENGTH, CONTENT_TYPE};
use http::{HeaderValue, Response, StatusCode, Version};
use http_body_util::Full;
use tokio_stream::StreamExt as _;
use tonic::body::Body;

use super::openai_compatible_facade::{
    ModelFacadeInvocation, ModelReasoningEffort, TestModelGatewayOutcome,
    test_model_gateway_client, test_model_gateway_config, test_model_gateway_response,
};
use super::runtime_context::ClaimScopedEliteaContext;
use crate::agents::session::BoundOrdinaryAgentModel as _;

const TOKEN: &str = "ephemeral-anthropic-fixture-token";
const MODEL: &str = "claude-sonnet-4-5";

#[tokio::test(flavor = "current_thread")]
async fn native_auto_adapts_output_and_preserves_thinking_floor_before_compaction() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    for (model, effort, input_tokens, fits) in [
        (MODEL, None, 1_000, true),
        (MODEL, None, 240_000, true),
        (MODEL, Some(ModelReasoningEffort::High), 240_000, true),
        (
            "claude-sonnet-4-6",
            Some(ModelReasoningEffort::High),
            240_000,
            true,
        ),
        (MODEL, Some(ModelReasoningEffort::High), 270_000, false),
    ] {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(model))))),
            )],
            test_model_gateway_config(),
        )
        .unwrap();
        let mut settings = invocation(model, effort);
        settings.max_tokens = None;
        settings.context_budget = RequestContextBudget::resolve(
            Some(ModelContextLimits {
                context_window_tokens: 400_000,
                max_output_tokens: 128_000,
                context_window_fallback: false,
                max_output_fallback: false,
                max_input_tokens: None,
                send_all_tools: false,
            }),
            &serde_json::Map::new(),
            None,
        )
        .unwrap();
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                settings,
            )
            .unwrap();
        let mut input = request(model, effort.is_none().then_some(0.7));
        input.config.as_mut().unwrap().max_output_tokens = None;
        input.contents = vec![
            Content::new("user").with_text("x".repeat(input_tokens * 2)),
            Content::new("model").with_text("Read the first section."),
            Content::new("user").with_text("x".repeat(input_tokens * 2)),
        ];
        let usage = bound
            .request_budget()
            .unwrap()
            .measure(&input)
            .unwrap_or_else(|error| panic!("{model} {effort:?} {input_tokens}: {error:?}"));
        assert_eq!(usage.fits(), fits);
        if !fits {
            assert!(usage.needs_compaction());
            assert!(bound.generate_for_test(input).await.is_err());
            assert!(captured.lock().unwrap().is_empty());
            continue;
        }
        drain(bound.generate_for_test(input).await.unwrap())
            .await
            .unwrap();
        let requests = captured.lock().unwrap();
        let body: serde_json::Value = serde_json::from_slice(&requests[0].body).unwrap();
        let cap = body["max_tokens"].as_u64().unwrap();
        assert!(
            usage.estimated_input + cap + u64::from(usage.budget.margin_tokens)
                <= u64::from(usage.budget.total_tokens)
        );
        assert!(cap <= 128_000);
        if input_tokens == 1_000 {
            assert_eq!(cap, 128_000);
        } else {
            assert!(cap < 128_000);
        }
        if let Some(thinking) = body["thinking"]["budget_tokens"].as_u64() {
            assert!(thinking < cap);
            assert_eq!(u64::from(usage.budget.output_reservation), thinking + 1);
        }
    }
}

fn invocation(model: &str, effort: Option<ModelReasoningEffort>) -> ModelFacadeInvocation {
    ModelFacadeInvocation {
        response_schema: None,
        allow_text_continuation: false,
        context_budget: None,
        model_name: model.to_owned(),
        system_instruction: "review carefully\nbe concise".to_owned(),
        max_tokens: Some(4_000),
        reasoning_effort: effort,
        reasoning: None,
        temperature: effort.is_none().then_some(0.7),
        max_model_turns: 25,
        run_caps: None,
        preamble: None,
        tool_surface: None,
    }
}

#[test]
fn native_anthropic_rejects_an_unresolved_automatic_limit() {
    let (client, _) = test_model_gateway_client(Vec::new(), test_model_gateway_config())
        .expect("model gateway client");
    let mut settings = invocation(MODEL, None);
    settings.max_tokens = None;
    assert!(matches!(
        client.bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            settings,
        ),
        Err(super::openai_compatible_facade::ModelFacadeError::InvalidInvocation)
    ));
}

fn request(model: &str, temperature: Option<f32>) -> LlmRequest {
    LlmRequest {
        model: model.to_owned(),
        contents: vec![adk_rust::Content::new("user").with_text("explain this")],
        config: Some(GenerateContentConfig {
            max_output_tokens: Some(4_000),
            temperature,
            ..GenerateContentConfig::default()
        }),
        tools: std::collections::HashMap::new(),
        previous_response_id: None,
    }
}

pub(super) fn native_sse(model: &str) -> String {
    format!(
        concat!(
            "event: message_start\n",
            "data: {{\"type\":\"message_start\",\"message\":{{\"id\":\"msg_1\",\"content\":[],\"model\":\"{}\",\"role\":\"assistant\",\"type\":\"message\",\"usage\":{{\"input_tokens\":5,\"output_tokens\":0,\"cache_creation_input_tokens\":3,\"cache_read_input_tokens\":2}}}}}}\n\n",
            "event: content_block_start\n",
            "data: {{\"type\":\"content_block_start\",\"index\":0,\"content_block\":{{\"type\":\"thinking\",\"thinking\":\"\",\"signature\":\"\"}}}}\n\n",
            "event: content_block_delta\n",
            "data: {{\"type\":\"content_block_delta\",\"index\":0,\"delta\":{{\"type\":\"thinking_delta\",\"thinking\":\"check\"}}}}\n\n",
            "event: content_block_delta\n",
            "data: {{\"type\":\"content_block_delta\",\"index\":0,\"delta\":{{\"type\":\"signature_delta\",\"signature\":\"opaque\"}}}}\n\n",
            "event: content_block_stop\n",
            "data: {{\"type\":\"content_block_stop\",\"index\":0}}\n\n",
            "event: content_block_start\n",
            "data: {{\"type\":\"content_block_start\",\"index\":1,\"content_block\":{{\"type\":\"text\",\"text\":\"\"}}}}\n\n",
            "event: content_block_delta\n",
            "data: {{\"type\":\"content_block_delta\",\"index\":1,\"delta\":{{\"type\":\"text_delta\",\"text\":\"native \"}}}}\n\n",
            "event: content_block_delta\n",
            "data: {{\"type\":\"content_block_delta\",\"index\":1,\"delta\":{{\"type\":\"text_delta\",\"text\":\"response\"}}}}\n\n",
            "event: content_block_stop\n",
            "data: {{\"type\":\"content_block_stop\",\"index\":1}}\n\n",
            "event: message_delta\n",
            "data: {{\"type\":\"message_delta\",\"delta\":{{\"stop_reason\":\"end_turn\",\"stop_sequence\":null}},\"usage\":{{\"output_tokens\":4}}}}\n\n",
            "event: message_stop\n",
            "data: {{\"type\":\"message_stop\"}}\n\n",
        ),
        model
    )
}

fn tool_sse(model: &str) -> String {
    format!(
        concat!(
            "event: message_start\n",
            "data: {{\"type\":\"message_start\",\"message\":{{\"id\":\"msg_tool\",\"content\":[],\"model\":\"{}\",\"role\":\"assistant\",\"type\":\"message\",\"usage\":{{\"input_tokens\":5,\"output_tokens\":0}}}}}}\n\n",
            "event: content_block_start\n",
            "data: {{\"type\":\"content_block_start\",\"index\":0,\"content_block\":{{\"type\":\"tool_use\",\"id\":\"tool_1\",\"name\":\"double\",\"input\":{{}}}}}}\n\n",
            "event: content_block_delta\n",
            "data: {{\"type\":\"content_block_delta\",\"index\":0,\"delta\":{{\"type\":\"input_json_delta\",\"partial_json\":\"{{\\\"value\\\":21}}\"}}}}\n\n",
            "event: content_block_stop\n",
            "data: {{\"type\":\"content_block_stop\",\"index\":0}}\n\n",
            "event: message_delta\n",
            "data: {{\"type\":\"message_delta\",\"delta\":{{\"stop_reason\":\"tool_use\",\"stop_sequence\":null}},\"usage\":{{\"output_tokens\":2}}}}\n\n",
            "event: message_stop\n",
            "data: {{\"type\":\"message_stop\"}}\n\n",
        ),
        model
    )
}

fn tool_request(contents: Vec<Content>) -> LlmRequest {
    let mut value = request(MODEL, Some(0.7));
    value.contents = contents;
    value.tools.insert(
        "double".to_owned(),
        serde_json::json!({
            "name": "double",
            "description": "Double one integer.",
            "parameters": {
                "type": "object",
                "properties": {"value": {"type": "integer"}},
                "required": ["value"]
            }
        }),
    );
    value
}

async fn drain(
    mut stream: adk_rust::LlmResponseStream,
) -> Result<Vec<adk_rust::LlmResponse>, adk_rust::AdkError> {
    let mut responses = Vec::new();
    while let Some(response) = stream.next().await {
        responses.push(response?);
    }
    Ok(responses)
}

/// As the OpenAI-compatible facade: an execution id the `/llm` edge would
/// drop is refused at bind (#1156).
#[test]
fn only_contract_execution_ids_are_bound() {
    let (client, _) =
        test_model_gateway_client(Vec::new(), test_model_gateway_config()).expect("client");
    let bind = |execution_id: &str| {
        client.bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture_with_execution_id(17, TOKEN, execution_id),
            ProjectId::from_test_number(23),
            invocation(MODEL, None),
        )
    };
    assert!(bind("0123456789abcdef0123456789abcdef").is_ok());
    for invalid in ["", "a:b", "a/b", "eval:7:judge:3", &"a".repeat(129)] {
        assert!(bind(invalid).is_err(), "{invalid}");
    }
}

#[tokio::test(flavor = "current_thread")]
async fn distinct_execution_ids_produce_distinct_execution_id_headers() {
    let response =
        test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL)))));
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture_with_execution_id(
                17,
                TOKEN,
                "callback-6f1c2d4e-8a7b-4c3d-9e2f-1a2b3c4d5e6f",
            ),
            ProjectId::from_test_number(23),
            invocation(MODEL, Some(ModelReasoningEffort::Medium)),
        )
        .expect("native Anthropic model with a distinct execution id");

    drain(
        bound
            .generate_for_test(request(MODEL, None))
            .await
            .expect("native response stream"),
    )
    .await
    .expect("valid native stream");

    let captured = captured.lock().expect("captured native request");
    let [request] = captured.as_slice() else {
        panic!("exactly one native request expected")
    };
    assert_eq!(
        request.headers["x-elitea-execution-id"],
        "callback-6f1c2d4e-8a7b-4c3d-9e2f-1a2b3c4d5e6f"
    );
}

#[tokio::test(flavor = "current_thread")]
#[allow(clippy::too_many_lines)] // One request, every wire field it must carry.
async fn native_messages_request_preserves_cache_thinking_identity_and_completion() {
    let response =
        test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL)))));
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(23),
            invocation(MODEL, Some(ModelReasoningEffort::Medium)),
        )
        .expect("native Anthropic model");
    let responses = drain(
        bound
            .generate_for_test(request(MODEL, None))
            .await
            .expect("native response stream"),
    )
    .await
    .expect("valid native stream");

    assert_eq!(responses.len(), 5);
    assert!(matches!(
        responses[0]
            .content
            .as_ref()
            .and_then(|content| content.parts.first()),
        Some(Part::Thinking { thinking, signature: None }) if thinking == "check"
    ));
    // Issue 1603: the block's signature follows its deltas as one empty,
    // signed thinking part, so the block can be replayed within the loop.
    assert!(matches!(
        responses[1]
            .content
            .as_ref()
            .map(|content| content.parts.as_slice()),
        Some([Part::Thinking { thinking, signature: Some(signature) }])
            if thinking.is_empty() && signature == "opaque"
    ));
    assert!(responses[4].turn_complete);
    assert_eq!(
        responses[4].finish_reason,
        Some(adk_rust::FinishReason::Stop)
    );
    assert!(responses[4].content.is_none());
    let usage = responses[4]
        .usage_metadata
        .as_ref()
        .expect("native usage metadata");
    assert_eq!(usage.prompt_token_count, 10);
    assert_eq!(usage.total_token_count, 14);
    assert_eq!(usage.candidates_token_count, 4);
    assert_eq!(usage.cache_creation_input_token_count, Some(3));
    assert_eq!(usage.cache_read_input_token_count, Some(2));
    assert_eq!(
        bound.take_completion_for_test().expect("exact completion"),
        "native response"
    );

    let captured = captured.lock().expect("captured native request");
    let [request] = captured.as_slice() else {
        panic!("exactly one native request expected")
    };
    assert_eq!(request.uri.path(), "/llm/v1/messages");
    assert_eq!(request.version, Version::HTTP_2);
    assert_eq!(
        request.headers.get(CONTENT_TYPE),
        Some(&HeaderValue::from_static("application/json"))
    );
    assert_eq!(
        request.headers["x-project-id"],
        "00000000-0000-0000-0000-000000000017"
    );
    assert_eq!(
        request.headers["x-elitea-execution-id"],
        "0123456789abcdef0123456789abcdef"
    );
    assert_eq!(request.headers["anthropic-version"], "2023-06-01");
    assert_eq!(
        request.headers["anthropic-beta"],
        "prompt-caching-2024-07-31"
    );
    assert!(request.headers[AUTHORIZATION].is_sensitive());
    assert!(request.headers["x-api-key"].is_sensitive());
    assert_eq!(
        request.headers[CONTENT_LENGTH],
        request.body.len().to_string()
    );
    let body: serde_json::Value =
        serde_json::from_slice(&request.body).expect("native request JSON");
    assert_eq!(body["model"], MODEL);
    assert_eq!(body["messages"][0]["role"], "user");
    // A plain-text message becomes one text block so it can carry the
    // conversation breakpoint (#1610).
    assert_eq!(body["messages"][0]["content"][0]["type"], "text");
    assert_eq!(body["messages"][0]["content"][0]["text"], "explain this");
    assert_eq!(body["system"][0]["type"], "text");
    assert_eq!(body["system"][0]["text"], "review carefully\nbe concise");
    assert_eq!(body["system"][0]["cache_control"]["type"], "ephemeral");
    // #1610: the conversation carries the second breakpoint, on the last
    // message's last block, and no other block does.
    let messages = body["messages"].as_array().expect("messages");
    let last = messages.last().expect("a message");
    let blocks = last["content"].as_array().expect("blocks");
    assert_eq!(
        blocks.last().expect("a block")["cache_control"]["type"],
        "ephemeral"
    );
    let marked = messages
        .iter()
        .flat_map(|message| message["content"].as_array().cloned().unwrap_or_default())
        .filter(|block| block.get("cache_control").is_some())
        .count();
    assert_eq!(marked, 1);
    assert_eq!(body["thinking"]["type"], "enabled");
    assert_eq!(body["thinking"]["budget_tokens"], 4_096);
    assert_eq!(body["temperature"], 1.0);
    assert_eq!(body["max_tokens"], 8_096);
    assert!(body.get("model_project_id").is_none());
}

#[tokio::test(flavor = "current_thread")]
async fn empty_system_instruction_is_omitted_from_anthropic_request() {
    let response =
        test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL)))));
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut invocation = invocation(MODEL, None);
    invocation.system_instruction.clear();
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("bound model without a system instruction");

    drain(
        bound
            .generate_for_test(request(MODEL, Some(0.7)))
            .await
            .expect("native response stream"),
    )
    .await
    .expect("valid native SSE");

    let captured = captured.lock().expect("captured requests");
    let body: serde_json::Value =
        serde_json::from_slice(&captured[0].body).expect("native request JSON");
    assert!(body.get("system").is_none());
    assert_eq!(body["messages"][0]["role"], "user");
}

#[tokio::test(flavor = "current_thread")]
async fn native_tools_calls_and_results_round_trip_across_model_turns() {
    native_tool_history_round_trip(false).await;
}

#[tokio::test(flavor = "current_thread")]
async fn native_retired_tool_history_does_not_admit_new_calls() {
    native_tool_history_round_trip(true).await;
}

#[allow(clippy::too_many_lines)] // Keep the history transition and rejected new call in one proof.
async fn native_tool_history_round_trip(retire_tool: bool) {
    let (client, captured) = test_model_gateway_client(
        vec![
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(tool_sse(MODEL)),
            )))),
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(native_sse(MODEL)),
            )))),
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(tool_sse(MODEL)),
            )))),
        ],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation(MODEL, None),
        )
        .expect("native model");
    let user = Content::new("user").with_text("double 21");
    let first = drain(
        bound
            .generate_for_test(tool_request(vec![user.clone()]))
            .await
            .expect("tool stream"),
    )
    .await
    .expect("tool response");
    let call = first
        .last()
        .and_then(|response| response.content.as_ref())
        .and_then(|content| content.parts.first())
        .cloned()
        .expect("function call");
    assert!(!first.last().expect("tool terminal response").turn_complete);
    assert!(matches!(
        &call,
        Part::FunctionCall { name, args, id, .. }
            if name == "double" && args["value"] == 21 && id.as_deref() == Some("tool_1")
    ));
    let result = Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: FunctionResponseData::new(
                "double",
                serde_json::json!({"value": 42}),
            ),
            id: Some("tool_1".to_owned()),
            annotations: None,
        }],
    };
    let mut resumed = tool_request(vec![
        user,
        Content {
            role: "model".to_owned(),
            parts: vec![call],
        },
        result,
    ]);
    if retire_tool {
        resumed.tools.clear();
    }
    drain(
        bound
            .generate_for_test(resumed)
            .await
            .expect("final stream"),
    )
    .await
    .expect("final response");
    assert_eq!(
        bound.take_completion_for_test().expect("completion"),
        "native response"
    );

    if retire_tool {
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation(MODEL, None),
            )
            .unwrap();
        let mut unbound = tool_request(vec![Content::new("user").with_text("try again")]);
        unbound.tools.clear();
        let error = drain(bound.generate_for_test(unbound).await.unwrap())
            .await
            .expect_err("a retired tool is never emitted");
        assert_eq!(error.code, super::model_facade::TOOL_NOT_ADMITTED_CODE);
    }

    let captured = captured.lock().expect("captured requests");
    assert_eq!(captured.len(), if retire_tool { 3 } else { 2 });
    let first_body: serde_json::Value =
        serde_json::from_slice(&captured[0].body).expect("first body");
    assert_eq!(first_body["tools"][0]["name"], "double");
    assert_eq!(
        first_body["tools"][0]["input_schema"]["required"][0],
        "value"
    );
    let second_body: serde_json::Value =
        serde_json::from_slice(&captured[1].body).expect("second body");
    assert_eq!(second_body.get("tools").is_none(), retire_tool);
    assert_eq!(second_body["messages"][1]["content"][0]["type"], "tool_use");
    assert_eq!(
        second_body["messages"][2]["content"][0]["type"],
        "tool_result"
    );
    assert_eq!(
        second_body["messages"][2]["content"][0]["tool_use_id"],
        "tool_1"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn current_anthropic_models_reject_explicit_sampling_before_network_io() {
    for model in [
        "claude-fable-5",
        "claude-fable-5-1",
        "eu.anthropic.claude-fable-5.1",
        "claude_fable_5_1",
        "claude-mythos-5",
        "claude-opus-4-8",
        "claude-opus-4-7",
        "claude-opus-5",
        "claude-opus-5-5",
        "eu.anthropic.claude-opus-5.5",
        "claude_opus_5_5",
        "claude-sonnet-5",
    ] {
        let (client, captured) = test_model_gateway_client(Vec::new(), test_model_gateway_config())
            .expect("model gateway client");
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation(model, None),
            )
            .expect("bound native Anthropic model");

        let Err(error) = bound.generate_for_test(request(model, Some(0.7))).await else {
            panic!("sampling must fail before network I/O");
        };

        assert_eq!(error.code, "anthropic_gateway.sampling_unsupported");
        assert!(captured.lock().expect("captured requests").is_empty());
    }
}

#[tokio::test(flavor = "current_thread")]
async fn adaptive_and_disabled_reasoning_follow_provider_contracts() {
    let adaptive = [
        "claude-fable-5",
        "claude-fable-5-1",
        "eu.anthropic.claude-fable-5.1",
        "claude_fable_5_1",
        "claude-opus-5-5",
        "eu.anthropic.claude-opus-5.5",
        "claude_opus_5_5",
        "claude-opus-4-7",
    ]
    .into_iter()
    .map(|model| {
        (
            model,
            Some(ModelReasoningEffort::High),
            None,
            serde_json::json!({
                "max_tokens": 4000,
                "thinking": {"type": "adaptive", "display": "summarized"},
                "output_config": {"effort": "high"},
            }),
        )
    });
    for (model, effort, temperature, expected) in adaptive.chain([
        (
            "claude-sonnet-4-6",
            Some(ModelReasoningEffort::Medium),
            None,
            serde_json::json!({
                "max_tokens": 4000,
                "thinking": {"type": "adaptive", "display": "summarized"},
                "output_config": {"effort": "medium"},
            }),
        ),
        (
            "claude-sonnet-4-6",
            Some(ModelReasoningEffort::None),
            None,
            serde_json::json!({
                "max_tokens": 4000,
            }),
        ),
        (
            MODEL,
            Some(ModelReasoningEffort::None),
            Some(0.7),
            serde_json::json!({
                "max_tokens": 4000,
                "temperature": 0.7,
            }),
        ),
    ]) {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(model))))),
            )],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let mut settings = invocation(model, effort);
        settings.temperature = temperature;
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                settings,
            )
            .expect("native model");
        drain(
            bound
                .generate_for_test(request(model, temperature))
                .await
                .expect("native response stream"),
        )
        .await
        .expect("valid native stream");
        let captured = captured.lock().expect("captured request");
        let body: serde_json::Value =
            serde_json::from_slice(&captured[0].body).expect("native body");
        for (key, value) in expected.as_object().expect("expected fields") {
            assert_eq!(body.get(key), Some(value));
        }
        if expected.get("output_config").is_some() {
            assert!(body.get("temperature").is_none());
        } else {
            assert!(body.get("output_config").is_none());
        }
        if effort == Some(ModelReasoningEffort::None) {
            assert!(body.get("thinking").is_none());
        }
    }
}

#[tokio::test(flavor = "current_thread")]
async fn event_name_order_tool_and_citation_surfaces_fail_closed() {
    for (replacement, expected_code) in [
        (
            "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"SYNTHETIC_PROVIDER_BODY_MUST_NOT_REACH_UI\"}}\n\n".to_owned(),
            "anthropic_gateway.provider_error",
        ),
        (
            "event: wrong\ndata: {\"type\":\"message_start\"}\n\n".to_owned(),
            "anthropic_gateway.invalid_stream",
        ),
        (
            format!(
                concat!(
                    "event: message_start\ndata: {{\"type\":\"message_start\",\"message\":{{\"id\":\"msg\",\"content\":[],\"model\":\"{}\",\"role\":\"assistant\",\"type\":\"message\",\"usage\":{{\"input_tokens\":1,\"output_tokens\":0}}}}}}\n\n",
                    "event: content_block_start\ndata: {{\"type\":\"content_block_start\",\"index\":0,\"content_block\":{{\"type\":\"tool_use\",\"id\":\"tool\",\"name\":\"unsafe\",\"input\":{{}}}}}}\n\n",
                ),
                MODEL
            ),
            super::model_facade::TOOL_NOT_ADMITTED_CODE,
        ),
        (
            format!(
                concat!(
                    "event: message_start\ndata: {{\"type\":\"message_start\",\"message\":{{\"id\":\"msg\",\"content\":[],\"model\":\"{}\",\"role\":\"assistant\",\"type\":\"message\",\"usage\":{{\"input_tokens\":1,\"output_tokens\":0}}}}}}\n\n",
                    "event: content_block_start\ndata: {{\"type\":\"content_block_start\",\"index\":0,\"content_block\":{{\"type\":\"text\",\"text\":\"\"}}}}\n\n",
                    "event: content_block_delta\ndata: {{\"type\":\"content_block_delta\",\"index\":0,\"delta\":{{\"type\":\"citations_delta\",\"citation\":{{\"type\":\"char_location\",\"cited_text\":\"x\",\"document_index\":0,\"start_char_index\":0,\"end_char_index\":1}}}}}}\n\n",
                ),
                MODEL
            ),
            "anthropic_gateway.citations_unmapped",
        ),
    ] {
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(replacement)))),
            )],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation(MODEL, None),
            )
            .expect("bound native model");
        let error = drain(
            bound
                .generate_for_test(request(MODEL, Some(0.7)))
                .await
                .expect("native response stream"),
        )
        .await
        .expect_err("unsupported native stream");
        assert_eq!(error.code, expected_code);
        // #4114: an answer that does not parse names the model, and only it.
        assert_eq!(
            crate::protocol::model_detail::model_in(&error).as_deref(),
            (expected_code == "anthropic_gateway.invalid_stream").then_some(MODEL)
        );
        assert!(!error.to_string().contains("SYNTHETIC_PROVIDER_BODY_MUST_NOT_REACH_UI"));
        assert!(!error.to_string().contains(TOKEN));
    }
}

#[tokio::test(flavor = "current_thread")]
async fn terminal_is_withheld_until_message_stop_and_clean_body_end() {
    for raw in [
        native_sse(MODEL).replace(
            "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
            "",
        ),
        format!(
            "{}event: ping\ndata: {{\"type\":\"ping\"}}\n\n",
            native_sse(MODEL)
        ),
    ] {
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(raw)))),
            )],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation(MODEL, None),
            )
            .expect("bound native model");
        let error = drain(
            bound
                .generate_for_test(request(MODEL, Some(0.7)))
                .await
                .expect("native stream"),
        )
        .await
        .expect_err("incomplete or trailing stream");
        assert!(matches!(error.category, ErrorCategory::Unavailable));
    }
}

#[tokio::test(flavor = "current_thread")]
async fn native_credential_and_completion_are_single_use() {
    let (client, captured) = test_model_gateway_client(
        vec![
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(native_sse(MODEL)),
            )))),
            TestModelGatewayOutcome::Unavailable,
        ],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut one_turn = invocation(MODEL, None);
    one_turn.max_model_turns = 1;
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            one_turn,
        )
        .expect("bound native model");
    drain(
        bound
            .generate_for_test(request(MODEL, Some(0.7)))
            .await
            .expect("first stream"),
    )
    .await
    .expect("first completion");
    let Err(error) = bound.generate_for_test(request(MODEL, Some(0.7))).await else {
        panic!("one credential cannot make two calls")
    };
    assert_eq!(error.code, "anthropic_gateway.turn_limit");
    assert_eq!(captured.lock().expect("captured requests").len(), 1);
    assert_eq!(
        bound.take_completion_for_test().expect("completion once"),
        "native response"
    );
}

#[tokio::test]
async fn authoritative_instruction_content_joins_anthropic_system_blocks() {
    let response =
        test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL)))));
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .unwrap();
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation(MODEL, None),
        )
        .unwrap();
    let mut input = request(MODEL, Some(0.7));
    input.contents.insert(
        0,
        Content::new("system").with_text("Exact restored project instruction."),
    );
    drain(bound.generate_for_test(input).await.unwrap())
        .await
        .unwrap();
    let captured = captured.lock().unwrap();
    let body: serde_json::Value = serde_json::from_slice(&captured[0].body).unwrap();
    assert!(
        body["system"]
            .as_array()
            .unwrap()
            .iter()
            .any(|block| block["text"] == "Exact restored project instruction.")
    );
    assert!(
        body["messages"]
            .as_array()
            .unwrap()
            .iter()
            .all(|message| message["role"] != "system")
    );
}

/// #3393: the worker's left-out-tool notice (tool-role text that answers no
/// tool call) joins the `system` blocks, as on the OpenAI-compatible facade,
/// and is not sent as a message of its own.
#[tokio::test]
async fn a_left_out_tool_notice_joins_anthropic_system_blocks() {
    let response =
        test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL)))));
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .unwrap();
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation(MODEL, None),
        )
        .unwrap();
    let notice = "Tool artifact.index_data is not a chat tool on this worker.";
    let mut input = request(MODEL, Some(0.7));
    input.contents.insert(
        0,
        Content {
            role: "tool".to_owned(),
            parts: vec![Part::Text {
                text: notice.to_owned(),
            }],
        },
    );
    let sent_messages = input.contents.len() - 1;
    drain(bound.generate_for_test(input).await.unwrap())
        .await
        .unwrap();
    let captured = captured.lock().unwrap();
    let body: serde_json::Value = serde_json::from_slice(&captured[0].body).unwrap();
    assert!(
        body["system"]
            .as_array()
            .unwrap()
            .iter()
            .any(|block| block["text"] == notice),
        "{body}"
    );
    let messages = body["messages"].as_array().unwrap();
    assert_eq!(messages.len(), sent_messages, "{body}");
    assert!(!body["messages"].to_string().contains(notice), "{body}");
}

/// #3393 review: a blank context note sends no empty system block, and a
/// note that shares a tool-role content with a tool result is lifted into
/// `system` too, leaving only the result in the message.
#[tokio::test]
async fn a_blank_or_mixed_context_note_is_never_an_anthropic_message_block() {
    let response =
        test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL)))));
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .unwrap();
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation(MODEL, None),
        )
        .unwrap();
    let notice = "Tool artifact.index_data is not a chat tool on this worker.";
    let mut input = request(MODEL, Some(0.7));
    input.contents = vec![
        Content {
            role: "tool".to_owned(),
            parts: vec![Part::Text {
                text: "\n".to_owned(),
            }],
        },
        Content::new("user").with_text("double two"),
        Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "double".to_owned(),
                args: serde_json::json!({"value": 2}),
                id: Some("tool_1".to_owned()),
                thought_signature: None,
            }],
        },
        Content {
            role: "function".to_owned(),
            parts: vec![
                Part::FunctionResponse {
                    function_response: FunctionResponseData::new(
                        "double",
                        serde_json::json!({"result": 4}),
                    ),
                    id: Some("tool_1".to_owned()),
                    annotations: None,
                },
                Part::Text {
                    text: format!("\n{notice}\n"),
                },
            ],
        },
        Content::new("user").with_text("go on"),
    ];
    drain(bound.generate_for_test(input).await.unwrap())
        .await
        .unwrap();
    let captured = captured.lock().unwrap();
    let body: serde_json::Value = serde_json::from_slice(&captured[0].body).unwrap();
    let system = body["system"].as_array().unwrap();
    assert!(
        system.iter().all(|block| block["text"]
            .as_str()
            .is_some_and(|text| !text.trim().is_empty())),
        "no empty system block: {body}"
    );
    assert!(system.iter().any(|block| block["text"] == notice), "{body}");
    let messages = body["messages"].as_array().unwrap();
    assert_eq!(messages.len(), 4, "the blank note adds no message: {body}");
    assert!(!body["messages"].to_string().contains(notice), "{body}");
    let result_blocks = messages[2]["content"].as_array().unwrap();
    assert_eq!(result_blocks.len(), 1, "{body}");
    assert_eq!(result_blocks[0]["type"], "tool_result", "{body}");
}

#[tokio::test(flavor = "current_thread")]
async fn full_request_context_budget_refuses_each_input_component_before_network() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    for component in 0..4 {
        let (client, captured) =
            test_model_gateway_client(Vec::new(), test_model_gateway_config()).unwrap();
        let mut invocation = invocation(MODEL, None);
        invocation.context_budget = RequestContextBudget::resolve(
            Some(ModelContextLimits {
                context_window_tokens: 8_000,
                max_output_tokens: 4_000,
                context_window_fallback: false,
                max_output_fallback: false,
                max_input_tokens: None,
                send_all_tools: false,
            }),
            &serde_json::Map::new(),
            Some(4_000),
        )
        .unwrap();
        let mut request = request(MODEL, Some(0.7));
        let large = "private-context-fixture ".repeat(700);
        match component {
            0 => invocation.system_instruction = large,
            1 => request
                .contents
                .insert(0, Content::new("system").with_text(large)),
            2 => {
                request.tools.insert("inspect".to_owned(), serde_json::json!({
                "description": "Read an item.",
                "parameters": {"type":"object", "properties": {"item": {"type":"string", "description": large}}}
            }));
            }
            3 => request.contents.push(Content::new("user").with_text(large)),
            _ => unreachable!(),
        }
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation,
            )
            .unwrap();
        let usage = bound.request_budget().unwrap().measure(&request).unwrap();
        assert!(usage.needs_compaction(), "component {component}");
        assert!(!usage.fits(), "component {component}");
        assert!(captured.lock().unwrap().is_empty());
        let Err(error) = bound.generate_for_test(request).await else {
            panic!("oversized request was submitted")
        };
        assert_eq!(
            error.code, "context_budget_exceeded",
            "component {component}"
        );
        assert!(!error.to_string().contains("private-context-fixture"));
        assert!(captured.lock().unwrap().is_empty());
    }
}

#[tokio::test(flavor = "current_thread")]
async fn context_measurement_matches_dispatched_body_without_spending_turns() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL))))),
        )],
        test_model_gateway_config(),
    )
    .unwrap();
    let mut invocation = invocation(MODEL, None);
    invocation.max_model_turns = 1;
    invocation.context_budget = RequestContextBudget::resolve(
        Some(ModelContextLimits {
            context_window_tokens: 128_000,
            max_output_tokens: 4_000,
            context_window_fallback: false,
            max_output_fallback: false,
            max_input_tokens: None,
            send_all_tools: false,
        }),
        &serde_json::Map::new(),
        Some(4_000),
    )
    .unwrap();
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .unwrap();
    let mut request = request(MODEL, Some(0.7));
    request
        .contents
        .push(Content::new("user").with_text("Measure 🦀 with native framing."));
    let measurement = bound.request_budget().unwrap();
    let usage = measurement.measure(&request).unwrap();
    assert_eq!(measurement.measure(&request).unwrap(), usage);
    assert!(usage.fits());
    assert!(!usage.needs_compaction());
    assert!(captured.lock().unwrap().is_empty());
    assert!(
        bound
            .durable_completion()
            .unwrap()
            .snapshot()
            .unwrap()
            .is_none()
    );
    drain(bound.generate_for_test(request).await.unwrap())
        .await
        .unwrap();
    let requests = captured.lock().unwrap();
    assert_eq!(requests.len(), 1);
    assert_eq!(usage.request_bytes, requests[0].body.len());
    assert_eq!(
        usage.estimated_input,
        u64::try_from(requests[0].body.len().div_ceil(4)).unwrap()
    );
    assert_eq!(bound.take_completion_for_test().unwrap(), "native response");
}

#[tokio::test(flavor = "current_thread")]
async fn context_reservation_matches_native_reasoning_output_on_the_wire() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    for (model, effort, selected_output, expected_output) in [
        (MODEL, None, 4_000, 4_000),
        (MODEL, Some(ModelReasoningEffort::None), 4_000, 4_000),
        (MODEL, Some(ModelReasoningEffort::Low), 4_000, 6_048),
        (MODEL, Some(ModelReasoningEffort::Medium), 4_000, 8_096),
        (MODEL, Some(ModelReasoningEffort::High), 4_000, 12_192),
        (MODEL, Some(ModelReasoningEffort::High), 16_000, 16_000),
        (
            "claude-sonnet-4-6",
            Some(ModelReasoningEffort::High),
            4_000,
            4_000,
        ),
    ] {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(model))))),
            )],
            test_model_gateway_config(),
        )
        .unwrap();
        let mut settings = invocation(model, effort);
        settings.max_tokens = Some(selected_output);
        settings.context_budget = RequestContextBudget::resolve(
            Some(ModelContextLimits {
                context_window_tokens: 32_000,
                max_output_tokens: 16_000,
                context_window_fallback: false,
                max_output_fallback: false,
                max_input_tokens: None,
                send_all_tools: false,
            }),
            &serde_json::Map::new(),
            Some(selected_output),
        )
        .unwrap();
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                settings,
            )
            .unwrap();
        let mut input = request(model, effort.is_none().then_some(0.7));
        input.config.as_mut().unwrap().max_output_tokens =
            Some(selected_output.try_into().unwrap());
        let usage = bound.request_budget().unwrap().measure(&input).unwrap();
        assert_eq!(usage.budget.output_reservation, expected_output);
        assert_eq!(usage.budget.input_limit, 32_000 - 1_024 - expected_output);
        assert!(captured.lock().unwrap().is_empty());
        drain(bound.generate_for_test(input).await.unwrap())
            .await
            .unwrap();
        let requests = captured.lock().unwrap();
        let body: serde_json::Value = serde_json::from_slice(&requests[0].body).unwrap();
        assert_eq!(body["max_tokens"], expected_output);
    }
}

#[tokio::test(flavor = "current_thread")]
async fn reasoning_output_cannot_exceed_model_or_combined_capacity() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    for (window, maximum_output, text_bytes) in [
        (32_000, 4_000, 0), // The model maximum cannot contain the requested reasoning budget.
        (32_000, 8_000, 0), // Text plus reasoning exceeds the model output maximum.
        // The high budget is 8 192 (ADR-0038 review, not the old 9 092 typo):
        // 4 000 text + 8 192 reasoning = a 12 192 reservation.
        (13_000, 12_500, 0), // No input room remains after reasoning and margin.
        (20_000, 16_000, 30_000), // Input fits only if reasoning is incorrectly omitted.
    ] {
        let (client, captured) =
            test_model_gateway_client(Vec::new(), test_model_gateway_config()).unwrap();
        let mut settings = invocation(MODEL, Some(ModelReasoningEffort::High));
        settings.context_budget = RequestContextBudget::resolve(
            Some(ModelContextLimits {
                context_window_tokens: window,
                max_output_tokens: maximum_output,
                context_window_fallback: false,
                max_output_fallback: false,
                max_input_tokens: None,
                send_all_tools: false,
            }),
            &serde_json::Map::new(),
            Some(4_000),
        )
        .unwrap();
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                settings,
            )
            .unwrap();
        let mut input = request(MODEL, None);
        if text_bytes > 0 {
            input
                .contents
                .push(Content::new("user").with_text("x".repeat(text_bytes)));
        }
        let measurement = bound.request_budget().unwrap().measure(&input);
        let error = measurement
            .and_then(crate::agents::context_budget::RequestContextUsage::check)
            .unwrap_err();
        assert_eq!(error.code, "context_budget_exceeded");
        let Err(error) = bound.generate_for_test(input).await else {
            panic!("invalid output reservation reached the provider")
        };
        assert_eq!(error.code, "context_budget_exceeded");
        assert!(captured.lock().unwrap().is_empty());
    }
}

#[tokio::test(flavor = "current_thread")]
async fn adk_summaries_are_complete_and_isolated_from_the_chat_binding() {
    use adk_rust::{BaseEventsSummarizer as _, Event, agent::LlmEventSummarizer};
    let (client, captured) = test_model_gateway_client(
        (0..4)
            .map(|_| {
                TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(
                    Full::new(Bytes::from(native_sse(MODEL))),
                )))
            })
            .collect(),
        test_model_gateway_config(),
    )
    .unwrap();
    let mut invocation = invocation(MODEL, None);
    invocation.max_model_turns = 1;
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .unwrap();
    let summarizer = LlmEventSummarizer::new(bound.summarization_model().unwrap());
    let original = format!("{}🦀 end of history", "x".repeat(60 * 1024 - 40));
    let mut event = Event::new("summary-fixture");
    event.author = "user".into();
    event.set_content(Content::new("user").with_text(original.clone()));
    for _ in 0..3 {
        let summary = summarizer
            .summarize_events(&[event.clone()])
            .await
            .unwrap()
            .unwrap();
        assert_eq!(
            summary.actions.compaction.unwrap().compacted_content.parts,
            vec![Part::Text {
                text: "native response".into()
            }]
        );
        assert!(
            bound
                .durable_completion()
                .unwrap()
                .snapshot()
                .unwrap()
                .is_none()
        );
    }
    drain(
        bound
            .generate_for_test(request(MODEL, Some(0.7)))
            .await
            .unwrap(),
    )
    .await
    .unwrap();
    assert_eq!(bound.take_completion_for_test().unwrap(), "native response");
    let requests = captured.lock().unwrap();
    assert_eq!(requests.len(), 4);
    let body: serde_json::Value = serde_json::from_slice(&requests[0].body).unwrap();
    assert_eq!(body["stream"], true);
    assert_eq!(body["max_tokens"], 4_000);
    assert!(body.get("tools").is_none());
    assert_eq!(
        body["system"][0]["text"],
        format!(
            "{}\n{}",
            super::summary_model::INSTRUCTION,
            crate::agents::context_summary::CONTRACT
        )
    );
    let ordinary: serde_json::Value = serde_json::from_slice(&requests[3].body).unwrap();
    assert_eq!(body["output_config"]["format"]["type"], "json_schema");
    assert_eq!(
        body["output_config"]["format"]["schema"],
        crate::agents::context_summary::response_schema()
    );
    assert!(ordinary["output_config"].get("format").is_none());
    let parts = body["messages"][0]["content"].as_array().unwrap();
    assert!(parts.len() > 1);
    let prompt: String = parts.iter().map(|p| p["text"].as_str().unwrap()).collect();
    assert!(prompt.ends_with(&format!("user: {original}")));
}

#[tokio::test(flavor = "current_thread")]
async fn summary_reserves_its_own_output_without_changing_chat_controls() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    use adk_rust::{BaseEventsSummarizer as _, Event, agent::LlmEventSummarizer};
    for (chat_output, model_output, effort, history_bytes, summary_output, wire_output) in [
        (128, 16_000, None, 75_000, 8_192, 128),
        (16_000, 16_000, None, 75_000, 8_192, 16_000),
        (
            4_000,
            16_000,
            Some(ModelReasoningEffort::High),
            75_000,
            8_192,
            12_192,
        ),
        (128, 2_048, None, 1_000, 2_048, 128),
    ] {
        let (client, captured) = test_model_gateway_client(
            (0..2)
                .map(|_| {
                    TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(
                        Full::new(Bytes::from(native_sse(MODEL))),
                    )))
                })
                .collect(),
            test_model_gateway_config(),
        )
        .unwrap();
        let mut settings = invocation(MODEL, effort);
        settings.max_tokens = Some(chat_output);
        settings.max_model_turns = 1;
        settings.context_budget = RequestContextBudget::resolve(
            Some(ModelContextLimits {
                context_window_tokens: 32_000,
                max_output_tokens: model_output,
                context_window_fallback: false,
                max_output_fallback: false,
                max_input_tokens: None,
                send_all_tools: false,
            }),
            &serde_json::Map::new(),
            Some(chat_output),
        )
        .unwrap();
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                settings,
            )
            .unwrap();
        let summarizer = LlmEventSummarizer::new(bound.summarization_model().unwrap());
        let mut event = Event::new("summary-budget");
        event.set_content(Content::new("user").with_text("x".repeat(history_bytes)));
        summarizer
            .summarize_events(&[event])
            .await
            .unwrap()
            .unwrap();
        assert!(
            bound
                .durable_completion()
                .unwrap()
                .snapshot()
                .unwrap()
                .is_none()
        );
        let mut chat = request(MODEL, effort.is_none().then_some(0.7));
        chat.config.as_mut().unwrap().max_output_tokens = Some(chat_output.try_into().unwrap());
        drain(bound.generate_for_test(chat).await.unwrap())
            .await
            .unwrap();
        let requests = captured.lock().unwrap();
        assert_eq!(requests.len(), 2);
        let summary: serde_json::Value = serde_json::from_slice(&requests[0].body).unwrap();
        let chat: serde_json::Value = serde_json::from_slice(&requests[1].body).unwrap();
        assert_eq!(summary["max_tokens"], summary_output);
        assert!(summary.get("thinking").is_none());
        assert_eq!(chat["max_tokens"], wire_output);
        assert_eq!(chat.get("thinking").is_some(), effort.is_some());
    }
}

#[tokio::test(flavor = "current_thread")]
async fn oversized_summary_refuses_dispatch_without_spending_a_chat_turn() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    use adk_rust::{BaseEventsSummarizer as _, Event, agent::LlmEventSummarizer};
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL))))),
        )],
        test_model_gateway_config(),
    )
    .unwrap();
    let mut settings = invocation(MODEL, None);
    settings.max_tokens = Some(128);
    settings.max_model_turns = 1;
    settings.context_budget = RequestContextBudget::resolve(
        Some(ModelContextLimits {
            context_window_tokens: 16_000,
            max_output_tokens: 8_192,
            context_window_fallback: false,
            max_output_fallback: false,
            max_input_tokens: None,
            send_all_tools: false,
        }),
        &serde_json::Map::new(),
        Some(128),
    )
    .unwrap();
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            settings,
        )
        .unwrap();
    let summarizer = LlmEventSummarizer::new(bound.summarization_model().unwrap());
    let mut event = Event::new("summary-budget");
    event.set_content(Content::new("user").with_text("private-summary-source ".repeat(2_000)));
    let error = summarizer.summarize_events(&[event]).await.unwrap_err();
    assert_eq!(error.code, "context_budget_exceeded");
    assert!(!error.to_string().contains("private-summary-source"));
    assert!(captured.lock().unwrap().is_empty());
    let mut chat = request(MODEL, Some(0.7));
    chat.config.as_mut().unwrap().max_output_tokens = Some(128);
    drain(bound.generate_for_test(chat).await.unwrap())
        .await
        .unwrap();
    assert_eq!(captured.lock().unwrap().len(), 1);
}

#[tokio::test(flavor = "current_thread")]
async fn adk_summary_rejects_truncation_and_stream_failure_after_text() {
    use adk_rust::{BaseEventsSummarizer as _, Event, agent::LlmEventSummarizer};
    for body in [
        native_sse(MODEL).replace(
            "\"stop_reason\":\"end_turn\"",
            "\"stop_reason\":\"max_tokens\"",
        ),
        native_sse(MODEL).replace(
            "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
            "",
        ),
    ] {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(body)))),
            )],
            test_model_gateway_config(),
        )
        .unwrap();
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation(MODEL, None),
            )
            .unwrap();
        let summarizer = LlmEventSummarizer::new(bound.summarization_model().unwrap());
        let mut event = Event::new("summary-fixture");
        event.set_content(Content::new("user").with_text("private summary fixture"));
        let error = summarizer.summarize_events(&[event]).await.unwrap_err();
        assert!(!error.to_string().contains("private summary fixture"));
        assert!(
            bound
                .durable_completion()
                .unwrap()
                .snapshot()
                .unwrap()
                .is_none()
        );
        assert_eq!(captured.lock().unwrap().len(), 1);
    }
}

#[tokio::test(flavor = "current_thread")]
async fn native_summary_evidence_repair_uses_constrained_schema() {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL))))),
        )],
        test_model_gateway_config(),
    )
    .unwrap();
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation(MODEL, None),
        )
        .unwrap();
    let mut schema = crate::agents::context_summary::response_schema();
    schema["properties"]["completed_work"]["items"]["properties"]["evidence_refs"]["items"]["enum"] =
        serde_json::json!(["call-one"]);
    let mut repair = LlmRequest::new(
        MODEL,
        vec![Content::new("user").with_text("Repair supplied evidence links.")],
    );
    repair.config = Some(GenerateContentConfig {
        response_schema: Some(schema.clone()),
        ..GenerateContentConfig::default()
    });
    drain(
        bound
            .summarization_model()
            .unwrap()
            .generate_content(repair, false)
            .await
            .unwrap(),
    )
    .await
    .unwrap();
    let requests = captured.lock().unwrap();
    assert_eq!(requests.len(), 1);
    let body: serde_json::Value = serde_json::from_slice(&requests[0].body).unwrap();
    assert_eq!(body["output_config"]["format"]["schema"], schema);
    assert_eq!(body["output_config"]["format"]["type"], "json_schema");
}

#[tokio::test(flavor = "current_thread")]
async fn output_limited_completion_allows_next_segment_but_not_duplicate_final() {
    let complete = native_sse(MODEL);
    let limited = complete.replace("end_turn", "max_tokens");
    let outcomes = [limited.clone(), limited, complete.clone(), complete]
        .into_iter()
        .map(|body| {
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(body),
            ))))
        })
        .collect();
    let (client, captured) =
        test_model_gateway_client(outcomes, test_model_gateway_config()).unwrap();
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(23),
            invocation(MODEL, Some(ModelReasoningEffort::Medium)),
        )
        .unwrap();
    for reason in [
        adk_rust::FinishReason::MaxTokens,
        adk_rust::FinishReason::MaxTokens,
        adk_rust::FinishReason::Stop,
    ] {
        let responses = drain(bound.generate_for_test(request(MODEL, None)).await.unwrap())
            .await
            .expect("next continuation segment");
        assert_eq!(responses.last().unwrap().finish_reason, Some(reason));
    }
    let duplicate = drain(bound.generate_for_test(request(MODEL, None)).await.unwrap())
        .await
        .unwrap_err();
    assert!(duplicate.code.ends_with("completion_reused"));
    assert_eq!(captured.lock().unwrap().len(), 4);
    assert_eq!(bound.take_completion_for_test().unwrap(), "native response");
}

#[tokio::test(flavor = "current_thread")]
async fn discarded_unaccepted_completion_can_be_replaced_but_consumed_cannot() {
    let complete = native_sse(MODEL);
    let outcomes = [complete.clone(), complete]
        .into_iter()
        .map(|body| {
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(body),
            ))))
        })
        .collect();
    let (client, captured) =
        test_model_gateway_client(outcomes, test_model_gateway_config()).unwrap();
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(23),
            invocation(MODEL, Some(ModelReasoningEffort::Medium)),
        )
        .unwrap();
    let completion = bound.durable_completion().unwrap();
    drain(bound.generate_for_test(request(MODEL, None)).await.unwrap())
        .await
        .unwrap();
    assert!(completion.snapshot().unwrap().is_some());
    completion.discard_unaccepted().unwrap();
    assert!(completion.snapshot().unwrap().is_none());
    drain(bound.generate_for_test(request(MODEL, None)).await.unwrap())
        .await
        .unwrap();
    assert_eq!(bound.take_completion_for_test().unwrap(), "native response");
    assert!(completion.discard_unaccepted().is_err());
    assert_eq!(captured.lock().unwrap().len(), 2);
}

/// #981: the Anthropic leg of the same contract — an attached image becomes a
/// base64 image block with its media type, not a refused request.
#[test]
fn an_attached_image_becomes_an_anthropic_image_block() {
    let bytes = b"\x89PNG\r\n\x1a\nautotest".to_vec();
    let content = Content {
        role: "user".to_owned(),
        parts: vec![
            Part::Text {
                text: "describe this".to_owned(),
            },
            Part::InlineData {
                mime_type: "image/png".to_owned(),
                data: bytes.clone(),
                uri: None,
                annotations: None,
            },
        ],
    };
    let message = anthropic_message_for_test(&content, true).expect("an image message");
    let rendered = serde_json::to_value(&message).expect("serializable message");
    let blocks = rendered["content"].as_array().expect("block array");
    assert_eq!(blocks[0]["type"], "text");
    assert_eq!(blocks[1]["type"], "image");
    assert_eq!(blocks[1]["source"]["type"], "base64");
    assert_eq!(blocks[1]["source"]["media_type"], "image/png");
    // RAW base64, never a data URL: the media type is its own field here, and a
    // provider handed `data:image/png;base64,…` decodes garbage.
    let encoded = {
        use base64::Engine as _;
        base64::engine::general_purpose::STANDARD.encode(&bytes)
    };
    assert_eq!(blocks[1]["source"]["data"], serde_json::json!(encoded));
}

#[test]
fn an_image_media_type_anthropic_does_not_take_refuses_the_message() {
    let content = Content {
        role: "user".to_owned(),
        parts: vec![Part::InlineData {
            mime_type: "image/bmp".to_owned(),
            data: b"bytes".to_vec(),
            uri: None,
            annotations: None,
        }],
    };
    assert!(
        anthropic_message_for_test(&content, true).is_err(),
        "a media type this block type cannot express must be refused, not guessed at"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn native_budget_refusal_names_the_refusing_scope() {
    // #6732: the native Anthropic path reads the 402 body the same way the
    // OpenAI-compatible path does, in either error envelope.
    for (body, expected_code) in [
        (
            &br#"{"error":{"type":"budget_exceeded","code":"member_budget_exceeded","scope":"member","message":"secret"}}"#[..],
            "model_gateway.member_budget_exhausted",
        ),
        (
            &br#"{"type":"error","error":{"type":"budget_exceeded","code":"member_budget_exceeded","message":"secret"}}"#[..],
            "model_gateway.member_budget_exhausted",
        ),
        (
            &br#"{"error":{"type":"budget_exceeded","code":"insufficient_quota","scope":"project","message":"secret"}}"#[..],
            "model_gateway.project_budget_exhausted",
        ),
        (
            &br#"{"error":{"type":"budget_exceeded","code":"insufficient_quota","message":"secret"}}"#[..],
            "model_gateway.budget_exhausted",
        ),
        (
            &br#"{"error":{"type":"budget_exceeded","code":"insufficient_quota","scope":"provider","message":"secret"}}"#[..],
            "model_gateway.provider_quota_refused",
        ),
    ] {
        let response = Response::builder()
            .status(StatusCode::PAYMENT_REQUIRED)
            .version(Version::HTTP_2)
            .header(CONTENT_TYPE, "application/json")
            .body(Body::new(Full::new(Bytes::from_static(body))))
            .expect("budget refusal response");
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(response)],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation(MODEL, None),
            )
            .expect("native Anthropic model");
        let Err(error) = bound.generate_for_test(request(MODEL, Some(0.7))).await else {
            panic!("a budget refusal must fail")
        };
        assert_eq!(error.category, ErrorCategory::InvalidInput);
        assert_eq!(error.code, expected_code);
        let diagnostic = format!("{error:?} {error}");
        assert!(!diagnostic.contains("secret"));
        assert!(!diagnostic.contains(TOKEN));
    }
}

/// Issue 1603 (ADR-0050 decision 9a): a signed thinking run goes back as one
/// native thinking block; an unsigned one is dropped, never sent as text.
#[test]
fn signed_thinking_is_one_block_and_unsigned_thinking_is_dropped() {
    let content = Content {
        role: "model".to_owned(),
        parts: vec![
            Part::Thinking {
                thinking: "check ".to_owned(),
                signature: None,
            },
            Part::Thinking {
                thinking: "twice".to_owned(),
                signature: None,
            },
            Part::Thinking {
                thinking: String::new(),
                signature: Some("opaque".to_owned()),
            },
            Part::Text {
                text: "calling".to_owned(),
            },
            Part::Thinking {
                thinking: "unsigned musing".to_owned(),
                signature: None,
            },
            Part::FunctionCall {
                name: "double".to_owned(),
                args: serde_json::json!({"value": 2}),
                id: Some("tool_1".to_owned()),
                thought_signature: None,
            },
        ],
    };
    let message = anthropic_message_for_test(&content, false).expect("a model message");
    let rendered = serde_json::to_value(&message).expect("serializable message");
    let blocks = rendered["content"].as_array().expect("block array");
    assert_eq!(blocks.len(), 3, "{rendered}");
    assert_eq!(blocks[0]["type"], "thinking");
    assert_eq!(blocks[0]["thinking"], "check twice");
    assert_eq!(blocks[0]["signature"], "opaque");
    assert_eq!(blocks[1]["type"], "text");
    assert_eq!(blocks[1]["text"], "calling");
    assert_eq!(blocks[2]["type"], "tool_use");
    assert!(!rendered.to_string().contains("unsigned musing"));
}

/// Issue 1603: thinking from an earlier turn never reaches the provider; the
/// signed block of this turn's tool loop does.
#[tokio::test(flavor = "current_thread")]
async fn an_earlier_turns_thinking_is_not_replayed_but_the_loops_is() {
    let response =
        test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL)))));
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation(MODEL, None),
        )
        .expect("native Anthropic model");
    let signed = |thinking: &str, signature: &str| {
        vec![
            Part::Thinking {
                thinking: thinking.to_owned(),
                signature: None,
            },
            Part::Thinking {
                thinking: String::new(),
                signature: Some(signature.to_owned()),
            },
        ]
    };
    let mut earlier = signed("old reasoning", "old-signature");
    earlier.push(Part::Text {
        text: "earlier answer".to_owned(),
    });
    let mut current = signed("new reasoning", "new-signature");
    current.push(Part::FunctionCall {
        name: "double".to_owned(),
        args: serde_json::json!({"value": 2}),
        id: Some("tool_1".to_owned()),
        thought_signature: None,
    });
    let request = tool_request(vec![
        Content::new("user").with_text("earlier question"),
        Content {
            role: "model".to_owned(),
            parts: earlier,
        },
        Content::new("user").with_text("double two"),
        Content {
            role: "model".to_owned(),
            parts: current,
        },
        Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: FunctionResponseData::new(
                    "double",
                    serde_json::json!({"result": 4}),
                ),
                id: Some("tool_1".to_owned()),
                annotations: None,
            }],
        },
    ]);
    drain(bound.generate_for_test(request).await.expect("stream"))
        .await
        .expect("valid stream");
    let captured = captured.lock().expect("captured request");
    let body: serde_json::Value = serde_json::from_slice(&captured[0].body).expect("body");
    let wire = body.to_string();
    assert!(
        !wire.contains("old reasoning") && !wire.contains("old-signature"),
        "{wire}"
    );
    assert_eq!(body["messages"][1]["content"][0]["type"], "text");
    assert_eq!(body["messages"][3]["content"][0]["type"], "thinking");
    assert_eq!(
        body["messages"][3]["content"][0]["thinking"],
        "new reasoning"
    );
    assert_eq!(
        body["messages"][3]["content"][0]["signature"],
        "new-signature"
    );
}

/// Review of PR 1636: a steering message after a tool result is inside the
/// loop, so the signed thinking before the open call still goes back; a
/// thinking-only step with no signature is skipped, not refused.
#[tokio::test(flavor = "current_thread")]
async fn a_steering_message_keeps_the_loops_signed_thinking() {
    let response =
        test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(MODEL)))));
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation(MODEL, None),
        )
        .expect("native Anthropic model");
    let request = tool_request(vec![
        Content::new("user").with_text("double two"),
        Content {
            role: "model".to_owned(),
            parts: vec![Part::Thinking {
                thinking: "cut short".to_owned(),
                signature: None,
            }],
        },
        Content::new("user").with_text("go on"),
        Content {
            role: "model".to_owned(),
            parts: vec![
                Part::Thinking {
                    thinking: "loop reasoning".to_owned(),
                    signature: Some("loop-signature".to_owned()),
                },
                Part::FunctionCall {
                    name: "double".to_owned(),
                    args: serde_json::json!({"value": 2}),
                    id: Some("tool_1".to_owned()),
                    thought_signature: None,
                },
            ],
        },
        Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: FunctionResponseData::new(
                    "double",
                    serde_json::json!({"result": 4}),
                ),
                id: Some("tool_1".to_owned()),
                annotations: None,
            }],
        },
        Content::new("user").with_text("steering: use base ten"),
    ]);
    drain(bound.generate_for_test(request).await.expect("stream"))
        .await
        .expect("valid stream");
    let captured = captured.lock().expect("captured request");
    let body: serde_json::Value = serde_json::from_slice(&captured[0].body).expect("body");
    let wire = body.to_string();
    assert!(!wire.contains("cut short"), "{wire}");
    let thinking = body["messages"]
        .as_array()
        .expect("messages")
        .iter()
        .flat_map(|message| message["content"].as_array().cloned().unwrap_or_default())
        .find(|block| block["type"] == "thinking")
        .expect("the loop's signed thinking block");
    assert_eq!(thinking["signature"], "loop-signature");
}

/// #2145: a selected tool's schema reaches Anthropic with its references
/// inlined and a plain object at the root.
#[test]
fn tool_schemas_reach_anthropic_without_references_or_a_root_union() {
    use super::anthropic_facade::anthropic_tools;

    let mut declarations = std::collections::HashMap::new();
    declarations.insert(
        "pick".to_owned(),
        serde_json::json!({
            "description": "Pick one.",
            "parameters": {
                "anyOf": [
                    {"type": "object", "properties": {"a": {"$ref": "#/$defs/s"}}, "required": ["a"]},
                    {"type": "object", "properties": {"b": {"type": "integer"}}, "required": ["b"]}
                ],
                "$defs": {"s": {"type": "string"}}
            }
        }),
    );
    let tools = anthropic_tools(&declarations)
        .expect("tools")
        .expect("some");
    let encoded = serde_json::to_value(&tools).expect("encoded");
    let schema = &encoded[0]["input_schema"];
    assert_eq!(schema["type"], "object");
    assert!(schema.get("anyOf").is_none(), "{schema}");
    assert_eq!(schema["properties"]["a"]["type"], "string");
    assert_eq!(schema["properties"]["b"]["type"], "integer");
    assert!(!schema.to_string().contains("$ref"));
}

/// Issue 3050, as on the OpenAI-compatible facade: a tool use outside the
/// admitted toolset after the answer streamed is dropped, the turn ends on the
/// answer, and a note names the tool. Before any output it stays refused
/// (`event_name_order_tool_and_citation_surfaces_fail_closed`).
#[tokio::test(flavor = "current_thread")]
async fn an_unadmitted_tool_use_after_streamed_text_ends_the_turn_cleanly() {
    let raw = format!(
        concat!(
            "event: message_start\ndata: {{\"type\":\"message_start\",\"message\":{{\"id\":\"msg\",\"content\":[],\"model\":\"{}\",\"role\":\"assistant\",\"type\":\"message\",\"usage\":{{\"input_tokens\":1,\"output_tokens\":0}}}}}}\n\n",
            "event: content_block_start\ndata: {{\"type\":\"content_block_start\",\"index\":0,\"content_block\":{{\"type\":\"text\",\"text\":\"\"}}}}\n\n",
            "event: content_block_delta\ndata: {{\"type\":\"content_block_delta\",\"index\":0,\"delta\":{{\"type\":\"text_delta\",\"text\":\"Hello team!\"}}}}\n\n",
            "event: content_block_stop\ndata: {{\"type\":\"content_block_stop\",\"index\":0}}\n\n",
            "event: content_block_start\ndata: {{\"type\":\"content_block_start\",\"index\":1,\"content_block\":{{\"type\":\"tool_use\",\"id\":\"tool\",\"name\":\"gh\",\"input\":{{}}}}}}\n\n",
            "event: content_block_delta\ndata: {{\"type\":\"content_block_delta\",\"index\":1,\"delta\":{{\"type\":\"input_json_delta\",\"partial_json\":\"{{}}\"}}}}\n\n",
            "event: content_block_stop\ndata: {{\"type\":\"content_block_stop\",\"index\":1}}\n\n",
            "event: message_delta\ndata: {{\"type\":\"message_delta\",\"delta\":{{\"stop_reason\":\"tool_use\",\"stop_sequence\":null}},\"usage\":{{\"output_tokens\":4}}}}\n\n",
            "event: message_stop\ndata: {{\"type\":\"message_stop\"}}\n\n",
        ),
        MODEL
    );
    let (client, _) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(raw)))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation(MODEL, None),
        )
        .expect("bound native model");
    let responses = drain(
        bound
            .generate_for_test(request(MODEL, Some(0.7)))
            .await
            .expect("native stream"),
    )
    .await
    .expect("an unadmitted tool use after streamed text does not fail the turn");
    let terminal = responses.last().expect("terminal");
    assert!(terminal.turn_complete && !terminal.partial);
    assert!(
        responses
            .iter()
            .filter_map(|response| response.content.as_ref())
            .flat_map(|content| content.parts.iter())
            .all(|part| !matches!(part, Part::FunctionCall { .. }))
    );
    let completion = bound.take_completion_for_test().expect("completion");
    assert!(completion.starts_with("Hello team!"), "{completion}");
    assert!(completion.contains("`gh`"), "{completion}");
}

#[tokio::test(flavor = "current_thread")]
async fn claude_opus_4_6_adaptive_thinking_defaults_display_summarized() {
    let raw = concat!(
        "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg\",\"content\":[],\"model\":\"claude-opus-4-6\",\"role\":\"assistant\",\"type\":\"message\",\"usage\":{\"input_tokens\":2,\"output_tokens\":0}}}\n\n",
        "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\",\"signature\":\"\"}}\n\n",
        "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Planning\"}}\n\n",
        "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig_1\"}}\n\n",
        "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
        "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
        "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"Done.\"}}\n\n",
        "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n",
        "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":5}}\n\n",
        "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
    );
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(raw)))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut inv = invocation("claude-opus-4-6", Some(ModelReasoningEffort::Auto));
    inv.reasoning = crate::agents::request::ModelReasoning::parse("budget", true);
    let bound = client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            inv,
        )
        .expect("bound opus-4-6");
    let _responses = drain(
        bound
            .generate_for_test(request("claude-opus-4-6", None))
            .await
            .expect("stream"),
    )
    .await
    .expect("ok");
    let recorded = captured.lock().expect("captured");
    let body: serde_json::Value = serde_json::from_slice(&recorded[0].body).expect("json");
    assert_eq!(
        body["thinking"],
        serde_json::json!({"type": "adaptive", "display": "summarized"}),
        "{body}"
    );
    assert_eq!(body["output_config"]["effort"], "medium", "{body}");
}

#[tokio::test(flavor = "current_thread")]
#[allow(clippy::too_many_lines)] // Covers adaptive effort matrix, monotonic budgets, and clamp path together.
async fn expanded_efforts_map_cleanly_for_adaptive_and_bounded_budget_models() {
    let adaptive_raw = native_sse("claude-opus-4-6");
    for (effort, expected_wire) in [
        (ModelReasoningEffort::Low, "low"),
        (ModelReasoningEffort::Medium, "medium"),
        (ModelReasoningEffort::High, "high"),
        (ModelReasoningEffort::XHigh, "xhigh"),
        (ModelReasoningEffort::Max, "max"),
    ] {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(
                    adaptive_raw.clone(),
                )))),
            )],
            test_model_gateway_config(),
        )
        .expect("client");
        let mut inv = invocation("claude-opus-4-6", Some(effort));
        inv.reasoning = crate::agents::request::ModelReasoning::parse("budget", true);
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                inv,
            )
            .expect("bound");
        drain(
            bound
                .generate_for_test(request("claude-opus-4-6", None))
                .await
                .expect("stream"),
        )
        .await
        .expect("ok");
        let body: serde_json::Value =
            serde_json::from_slice(&captured.lock().expect("captured")[0].body).expect("json");
        assert_eq!(body["output_config"]["effort"], expected_wire, "{body}");
    }

    // Non-adaptive model uses strictly monotonically increasing bounded budgets < max_tokens,
    // and clamps safely below max_tokens when uses_model_maximum is true.
    let sonnet_raw = native_sse("claude-3-7-sonnet");
    let mut budgets = Vec::new();
    for effort in [
        ModelReasoningEffort::Low,
        ModelReasoningEffort::Medium,
        ModelReasoningEffort::High,
        ModelReasoningEffort::XHigh,
        ModelReasoningEffort::Max,
    ] {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(sonnet_raw.clone())))),
            )],
            test_model_gateway_config(),
        )
        .expect("client");
        let mut inv = invocation("claude-3-7-sonnet", Some(effort));
        inv.max_tokens = Some(1_000);
        inv.reasoning = crate::agents::request::ModelReasoning::parse("budget", false);
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                inv,
            )
            .expect("bound");
        let mut req = request("claude-3-7-sonnet", None);
        req.config.as_mut().unwrap().max_output_tokens = Some(1_000);
        drain(bound.generate_for_test(req).await.expect("stream"))
            .await
            .expect("ok");
        let body: serde_json::Value =
            serde_json::from_slice(&captured.lock().expect("captured")[0].body).expect("json");
        let budget = body["thinking"]["budget_tokens"].as_u64().expect("budget");
        let max_tokens = body["max_tokens"].as_u64().expect("max_tokens");
        assert!(
            budget < max_tokens,
            "budget={budget} max_tokens={max_tokens}"
        );
        budgets.push(budget);
    }
    assert!(budgets.windows(2).all(|w| w[0] < w[1]), "{budgets:?}");

    // Model maximum cap clamp (automatic max_tokens = None): max_output_tokens = 16_000 with Max (32_768) clamps to 15_999.
    let (clamp_client, clamp_captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(sonnet_raw)))),
        )],
        test_model_gateway_config(),
    )
    .expect("client");
    let mut clamp_inv = invocation("claude-3-7-sonnet", Some(ModelReasoningEffort::Max));
    clamp_inv.max_tokens = None;
    clamp_inv.context_budget = crate::agents::context_budget::RequestContextBudget::resolve(
        Some(elitea_agent_runtime::request::ModelContextLimits {
            context_window_tokens: 200_000,
            max_output_tokens: 16_000,
            context_window_fallback: false,
            max_output_fallback: false,
            max_input_tokens: None,
            send_all_tools: false,
        }),
        &serde_json::Map::new(),
        None,
    )
    .expect("context budget");
    clamp_inv.reasoning = crate::agents::request::ModelReasoning::parse("budget", false);
    let clamp_bound = clamp_client
        .bind_anthropic_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            clamp_inv,
        )
        .expect("bound clamped");
    let mut clamp_req = request("claude-3-7-sonnet", None);
    clamp_req.config.as_mut().unwrap().max_output_tokens = None;
    drain(
        clamp_bound
            .generate_for_test(clamp_req)
            .await
            .expect("stream"),
    )
    .await
    .expect("ok");
    let clamp_body: serde_json::Value =
        serde_json::from_slice(&clamp_captured.lock().expect("captured")[0].body).expect("json");
    assert_eq!(clamp_body["max_tokens"], 16_000);
    assert_eq!(clamp_body["thinking"]["budget_tokens"], 15_999);
}

/// #4114: behind the gateway a provider answers under its own id for the
/// requested name (a gateway alias, a date-suffixed id). That is not a
/// malformed stream: it parses and the answer arrives.
#[tokio::test(flavor = "current_thread")]
async fn a_stream_under_another_model_id_is_read() {
    for returned in [
        "claude-haiku-5-5-20261001",
        "us.anthropic.claude-haiku-5-5-v1:0",
    ] {
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(native_sse(
                    returned,
                ))))),
            )],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let bound = client
            .bind_anthropic_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation(MODEL, None),
            )
            .expect("bound native model");
        let responses = drain(
            bound
                .generate_for_test(request(MODEL, Some(0.7)))
                .await
                .expect("native response stream"),
        )
        .await
        .unwrap_or_else(|error| panic!("{returned}: {error}"));
        let terminal = responses.last().expect("a terminal response");
        assert!(!terminal.partial, "{returned}: the answer completed");
        assert_eq!(
            bound
                .take_completion_for_test()
                .expect("the completed answer"),
            "native response",
            "{returned}: the answer arrived"
        );
    }
}
