//! Contract tests for the OpenAI-compatible facade and shared Elitea gateway transport.

use elitea_object_ids::ProjectId;
use std::convert::Infallible;
use std::fmt::Write as _;
use std::time::Duration;

use adk_rust::{
    Content, ErrorCategory, FunctionResponseData, GenerateContentConfig, LlmRequest, Part,
};
use bytes::Bytes;
use http::header::{AUTHORIZATION, CONTENT_LENGTH, CONTENT_TYPE};
use http::{HeaderValue, Response, StatusCode, Version};
use http_body::Frame;
use http_body_util::{Full, StreamBody};
use tokio_stream::StreamExt as _;
use tonic::body::Body;

use super::openai_compatible_facade::{
    CapturedModelRequest, ModelFacadeError, ModelReasoningEffort, TestModelGatewayOutcome,
    test_model_facade_invocation, test_model_gateway_client, test_model_gateway_config,
    test_model_gateway_response, test_model_request,
};
use super::runtime_context::ClaimScopedEliteaContext;
use crate::agents::session::BoundOrdinaryAgentModel as _;

const TOKEN: &str = "ephemeral-model-fixture-token";

#[test]
fn model_binding_uses_the_instruction_content_budget() {
    use super::openai_compatible_facade::validate_invocation;
    use crate::agents::request::MAX_AGENT_INSTRUCTION_BYTES;

    let mut invocation = test_model_facade_invocation();
    invocation.system_instruction = "x".repeat(100 * 1_024);
    assert!(validate_invocation(&invocation).is_ok());
    invocation.system_instruction = "x".repeat(MAX_AGENT_INSTRUCTION_BYTES);
    assert!(validate_invocation(&invocation).is_ok());
    invocation.system_instruction.push('x');
    assert!(matches!(
        validate_invocation(&invocation),
        Err(ModelFacadeError::InvalidInvocation)
    ));
    invocation.system_instruction = "invalid\0instruction".to_owned();
    assert!(matches!(
        validate_invocation(&invocation),
        Err(ModelFacadeError::InvalidInvocation)
    ));
}

#[tokio::test(flavor = "current_thread")]
async fn invalid_or_absent_usage_does_not_invent_counts_or_fail_the_answer() {
    for usage in [
        serde_json::Value::Null,
        serde_json::json!({"prompt_tokens": -1, "completion_tokens": 2}),
        serde_json::json!({"prompt_tokens": 1.5, "completion_tokens": 2}),
        serde_json::json!({"prompt_tokens": 2_147_483_647, "completion_tokens": 2}),
        serde_json::json!({"prompt_tokens": 1, "completion_tokens": 2, "total_tokens": 1}),
        serde_json::json!({"prompt_tokens": 1}),
    ] {
        let finish = serde_json::json!({"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}], "usage":usage});
        let raw = format!("data: {finish}\n\ndata: [DONE]\n\n");
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(stream_body(vec![Bytes::from(raw)])),
            )],
            test_model_gateway_config(),
        )
        .unwrap();
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(23),
                test_model_facade_invocation(),
            )
            .unwrap();
        let responses = drain(
            bound
                .generate_for_test(test_model_request("hello"))
                .await
                .unwrap(),
        )
        .await
        .unwrap();
        let terminal = responses.last().unwrap();
        assert!(terminal.turn_complete);
        assert!(terminal.usage_metadata.is_none());
    }
}

#[tokio::test(flavor = "current_thread")]
async fn provider_usage_survives_terminal_stream_without_adding_cached_tokens() {
    for trailing in [false, true] {
        let usage = serde_json::json!({
            "prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120,
            "prompt_tokens_details": {"cached_tokens": 80},
            "completion_tokens_details": {"reasoning_tokens": 10},
            "private_vendor_detail": "must not be copied"
        });
        let mut finish =
            serde_json::json!({"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]});
        if !trailing {
            finish["usage"] = usage.clone();
        }
        let mut raw = format!("data: {finish}\n\n");
        if trailing {
            // Repeated cumulative snapshots must not be added together.
            for _ in 0..2 {
                write!(
                    raw,
                    "data: {}\n\n",
                    serde_json::json!({"choices":[],"usage":usage})
                )
                .unwrap();
            }
        }
        raw.push_str("data: [DONE]\n\n");
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(stream_body(vec![Bytes::from(raw)])),
            )],
            test_model_gateway_config(),
        )
        .unwrap();
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(23),
                test_model_facade_invocation(),
            )
            .unwrap();
        let responses = drain(
            bound
                .generate_for_test(test_model_request("hello"))
                .await
                .unwrap(),
        )
        .await
        .unwrap();
        let terminal = responses.last().unwrap();
        let usage = terminal
            .usage_metadata
            .as_ref()
            .expect("provider usage retained");
        assert_eq!(usage.prompt_token_count, 100);
        assert_eq!(usage.candidates_token_count, 20);
        assert_eq!(usage.total_token_count, 120);
        assert_eq!(usage.cache_read_input_token_count, Some(80));
        assert_eq!(usage.thinking_token_count, Some(10));
        assert!(usage.provider_usage.is_none());
        assert!(terminal.turn_complete);
    }
}

#[tokio::test(flavor = "current_thread")]
async fn auto_output_uses_remaining_window_and_explicit_caps_stay_fixed() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    for (mode, input_tokens, selected, expected_cap) in [
        ("balanced", 1_000, None, Some(128_000)),
        ("balanced", 240_000, None, None),
        ("full", 900_000, None, None),
        ("balanced", 240_000, Some(4_000), Some(4_000)),
    ] {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(stream_body(vec![Bytes::from(ordinary_sse())])),
            )],
            test_model_gateway_config(),
        )
        .unwrap();
        let mut invocation = test_model_facade_invocation();
        invocation.max_tokens = selected;
        invocation.context_budget = RequestContextBudget::resolve(
            Some(ModelContextLimits {
                context_window_tokens: 1_000_000,
                max_output_tokens: 128_000,
                context_window_fallback: false,
                max_output_fallback: false,
                max_input_tokens: None,
                send_all_tools: false,
            }),
            serde_json::json!({"budget_mode": mode})
                .as_object()
                .unwrap(),
            selected,
        )
        .unwrap();
        let mut request = test_model_request(&"x".repeat(input_tokens * 4));
        request.config.as_mut().unwrap().max_output_tokens =
            selected.map(|value| i32::try_from(value).unwrap());
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(23),
                invocation,
            )
            .unwrap();
        let usage = bound.request_budget().unwrap().measure(&request).unwrap();
        assert!(usage.fits());
        drain(bound.generate_for_test(request).await.unwrap())
            .await
            .unwrap();
        let captured = captured.lock().unwrap();
        assert_eq!(captured.len(), 1);
        let body: serde_json::Value = serde_json::from_slice(&captured[0].body).unwrap();
        let cap = body["max_completion_tokens"].as_u64().unwrap();
        if let Some(expected) = expected_cap {
            assert_eq!(cap, expected);
        } else {
            assert!((1_024..128_000).contains(&cap));
        }
        assert!(
            usage.estimated_input + cap + u64::from(usage.budget.margin_tokens)
                <= u64::from(usage.budget.total_tokens)
        );
        assert_eq!(usage.budget.output_reservation, selected.unwrap_or(1_024));
    }
}

fn stream_body(chunks: Vec<Bytes>) -> Body {
    let frames = chunks
        .into_iter()
        .map(|chunk| Ok::<_, Infallible>(Frame::data(chunk)));
    Body::new(StreamBody::new(tokio_stream::iter(frames)))
}

pub(super) fn ordinary_sse() -> Vec<u8> {
    concat!(
        "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"Hel\"},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"check\"},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{\"content\":\"lo 🌍\"},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
        "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n",
        "data: [DONE]\n\n",
    )
    .as_bytes()
    .to_vec()
}

fn tool_request(contents: Vec<Content>) -> LlmRequest {
    let mut tools = std::collections::HashMap::new();
    tools.insert(
        "double".to_owned(),
        serde_json::json!({
            "description": "Double one integer.",
            "parameters": {
                "type": "object",
                "properties": {"value": {"type": "integer"}},
                "required": ["value"]
            }
        }),
    );
    LlmRequest {
        model: "fixture-model".to_owned(),
        contents,
        config: Some(GenerateContentConfig {
            max_output_tokens: Some(4_000),
            ..GenerateContentConfig::default()
        }),
        tools,
        previous_response_id: None,
    }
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

/// The `/llm` caller contract both Rust callers of the edge assert
/// (libs/rust/model-client/docs/llm-caller-contract.md).
const LLM_CALLER_CONTRACT: &str = include_str!("../../../../conformance/llm-caller/contract.json");

fn llm_caller_contract() -> serde_json::Value {
    serde_json::from_str(LLM_CALLER_CONTRACT).expect("conformance/llm-caller/contract.json")
}

fn assert_exact_captured_request(request: &CapturedModelRequest) {
    let contract = llm_caller_contract();
    for name in contract["request"]["headers_absent"]
        .as_array()
        .expect("headers_absent")
    {
        let name = name.as_str().expect("header name");
        assert!(
            request.headers.get(name).is_none(),
            "{name} must not be sent"
        );
    }
    assert_eq!(
        request.uri.path(),
        contract["request"]["route"].as_str().expect("route")
    );
    assert_eq!(request.method, http::Method::POST);
    assert_eq!(request.uri.path(), "/llm/v1/chat/completions");
    assert_eq!(request.version, Version::HTTP_2);
    assert_eq!(
        request.headers.get(CONTENT_TYPE),
        Some(&HeaderValue::from_static("application/json"))
    );
    let authorization = request
        .headers
        .get(AUTHORIZATION)
        .expect("authorization header");
    assert!(authorization.is_sensitive());
    assert_eq!(
        authorization.to_str().expect("authorization text"),
        format!("Bearer {TOKEN}")
    );
    assert_eq!(
        request
            .headers
            .get("x-project-id")
            .expect("billing project header"),
        "00000000-0000-0000-0000-000000000017"
    );
    assert_eq!(
        request
            .headers
            .get("x-elitea-execution-id")
            .expect("execution id header"),
        "0123456789abcdef0123456789abcdef"
    );
    assert_eq!(
        request
            .headers
            .get(CONTENT_LENGTH)
            .expect("request content length")
            .to_str()
            .expect("request content length text"),
        request.body.len().to_string()
    );
    let body: serde_json::Value =
        serde_json::from_slice(&request.body).expect("model request JSON");
    assert_eq!(body["model"], "fixture-model");
    assert_eq!(body["messages"][0]["role"], "system");
    assert_eq!(
        body["messages"][0]["content"],
        "review carefully\nbe concise"
    );
    assert_eq!(body["messages"][1]["role"], "user");
    assert_eq!(body["messages"][1]["content"], "explain this");
    assert_eq!(body["max_completion_tokens"], 4_000);
    assert_eq!(body["reasoning_effort"], "medium");
    assert_eq!(body["stream"], true);
    assert_eq!(body["stream_options"]["include_usage"], true);
    assert!(body.get("model_project_id").is_none());
    assert!(body.get("temperature").is_none());
}

#[tokio::test(flavor = "current_thread")]
async fn exact_sdk_request_and_fragmented_sse_are_preserved() {
    let raw = ordinary_sse();
    let emoji = raw
        .windows("🌍".len())
        .position(|window| window == "🌍".as_bytes())
        .expect("emoji in fixture");
    let chunks = vec![
        Bytes::copy_from_slice(&raw[..emoji + 2]),
        Bytes::copy_from_slice(&raw[emoji + 2..]),
    ];
    let mut config = test_model_gateway_config();
    config.max_sse_event_bytes = 512;
    config.max_stream_bytes = 4_096;
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(stream_body(chunks)),
        )],
        config,
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(23),
            test_model_facade_invocation(),
        )
        .expect("bound model");

    let responses = drain(
        bound
            .generate_for_test(test_model_request("explain this"))
            .await
            .expect("model response stream"),
    )
    .await
    .expect("valid SSE");

    assert_eq!(responses.len(), 4);
    assert!(!responses[0].turn_complete);
    assert!(!responses[1].turn_complete);
    assert!(!responses[2].turn_complete);
    assert!(responses[3].turn_complete);
    assert_eq!(
        responses[3].finish_reason,
        Some(adk_rust::FinishReason::Stop)
    );
    assert!(responses[3].content.is_none());
    assert!(matches!(
        responses[1]
            .content
            .as_ref()
            .and_then(|content| content.parts.first()),
        Some(Part::Thinking { thinking, .. }) if thinking == "check"
    ));
    assert_eq!(
        bound.take_completion_for_test().expect("exact completion"),
        "Hello 🌍"
    );

    let captured = captured.lock().expect("captured model request");
    let [request] = captured.as_slice() else {
        panic!("exactly one model request expected")
    };
    assert_exact_captured_request(request);
}

#[tokio::test(flavor = "current_thread")]
async fn matching_reasoning_aliases_are_consumed_once_and_conflicts_fail() {
    for (left, right, accepted) in [
        ("", "", true),
        ("check", "check", true),
        ("check", "other", false),
    ] {
        let frame = serde_json::json!({"choices":[{"delta":{
            "role":"assistant", "content":"", "reasoning":left, "reasoning_content":right
        },"finish_reason":null}]});
        let wire = format!(
            "data: {frame}\n\ndata: {{\"choices\":[{{\"delta\":{{\"content\":\"OK\"}},\"finish_reason\":\"stop\"}}]}}\n\ndata: [DONE]\n\n"
        );
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(stream_body(vec![Bytes::from(wire)])),
            )],
            test_model_gateway_config(),
        )
        .unwrap();
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(23),
                test_model_facade_invocation(),
            )
            .unwrap();
        let result = drain(
            bound
                .generate_for_test(test_model_request("reply briefly"))
                .await
                .unwrap(),
        )
        .await;
        if accepted {
            let responses = result.expect("identical aliases are one value");
            let thoughts: Vec<_> = responses
                .iter()
                .filter_map(|r| r.content.as_ref())
                .flat_map(|c| &c.parts)
                .filter_map(|p| match p {
                    Part::Thinking { thinking, .. } => Some(thinking.as_str()),
                    _ => None,
                })
                .collect();
            assert_eq!(thoughts, if left.is_empty() { vec![] } else { vec![left] });
            assert_eq!(bound.take_completion_for_test().unwrap(), "OK");
        } else {
            assert_eq!(result.unwrap_err().code, "model_gateway.invalid_sse");
        }
    }
}

#[tokio::test(flavor = "current_thread")]
async fn automatic_max_tokens_omits_the_openai_wire_limit() {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut invocation = test_model_facade_invocation();
    invocation.max_tokens = None;
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("bound automatic-limit model");
    let mut request = test_model_request("explain this");
    request
        .config
        .as_mut()
        .expect("generation config")
        .max_output_tokens = None;

    drain(
        bound
            .generate_for_test(request)
            .await
            .expect("automatic-limit model stream"),
    )
    .await
    .expect("valid automatic-limit response");

    let captured = captured.lock().expect("captured requests");
    let body: serde_json::Value =
        serde_json::from_slice(&captured[0].body).expect("model request JSON");
    assert!(body.get("max_completion_tokens").is_none());
}

/// The execution ids the caller contract lists (`conformance/llm-caller/
/// contract.json`): the edge keeps the valid ones and silently DROPS the
/// rest, so a call with one would lose its execution attribution. The worker
/// refuses to bind such an id instead (#1156).
const CONTRACT_VALID_EXECUTION_IDS: [&str; 2] = [
    "0123456789abcdef0123456789abcdef",
    "callback-6f1c2d4e-8a7b-4c3d-9e2f-1a2b3c4d5e6f",
];
const CONTRACT_INVALID_EXECUTION_IDS: [&str; 6] = [
    "",
    "a:b",
    "execution id",
    "a/b",
    "eval:7:case:3",
    "execution/fixture-one",
];

#[test]
fn only_contract_execution_ids_are_bound() {
    let (client, _) =
        test_model_gateway_client(Vec::new(), test_model_gateway_config()).expect("client");
    let bind = |execution_id: &str| {
        client.bind_ordinary(
            &ClaimScopedEliteaContext::fixture_with_execution_id(17, TOKEN, execution_id),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
    };
    for valid in CONTRACT_VALID_EXECUTION_IDS {
        assert!(bind(valid).is_ok(), "{valid}");
    }
    assert!(bind(&"a".repeat(128)).is_ok());
    for invalid in CONTRACT_INVALID_EXECUTION_IDS
        .into_iter()
        .map(str::to_owned)
        .chain([("a".repeat(129))])
    {
        assert!(
            // A claim-side failure (#1292 round 4), not the model's.
            matches!(bind(&invalid), Err(ModelFacadeError::InvalidClaimContext)),
            "{invalid}"
        );
    }
}

#[tokio::test(flavor = "current_thread")]
async fn distinct_execution_ids_produce_distinct_execution_id_headers() {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture_with_execution_id(
                17,
                TOKEN,
                "callback-6f1c2d4e-8a7b-4c3d-9e2f-1a2b3c4d5e6f",
            ),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model with a distinct execution id");

    drain(
        bound
            .generate_for_test(test_model_request("explain this"))
            .await
            .expect("model response stream"),
    )
    .await
    .expect("valid SSE");

    let captured = captured.lock().expect("captured model request");
    let [request] = captured.as_slice() else {
        panic!("exactly one model request expected")
    };
    assert_eq!(
        request
            .headers
            .get("x-elitea-execution-id")
            .expect("execution id header"),
        "callback-6f1c2d4e-8a7b-4c3d-9e2f-1a2b3c4d5e6f"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn empty_system_instruction_is_omitted_from_openai_messages() {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut invocation = test_model_facade_invocation();
    invocation.system_instruction.clear();
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("bound model without a system instruction");

    drain(
        bound
            .generate_for_test(test_model_request("explain this"))
            .await
            .expect("model response stream"),
    )
    .await
    .expect("valid SSE");

    let captured = captured.lock().expect("captured requests");
    let body: serde_json::Value =
        serde_json::from_slice(&captured[0].body).expect("model request JSON");
    assert_eq!(body["messages"].as_array().map(Vec::len), Some(1));
    assert_eq!(body["messages"][0]["role"], "user");
    assert_eq!(body["messages"][0]["content"], "explain this");
}

#[tokio::test(flavor = "current_thread")]
async fn large_system_instruction_reaches_openai_messages_intact() {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut invocation = test_model_facade_invocation();
    let instructions = "inventory fact; ".repeat(8_000);
    invocation.system_instruction = instructions.clone();
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("bound model with large instructions");

    drain(
        bound
            .generate_for_test(test_model_request("explain this"))
            .await
            .expect("model response stream"),
    )
    .await
    .expect("valid SSE");

    let captured = captured.lock().expect("captured requests");
    let body: serde_json::Value =
        serde_json::from_slice(&captured[0].body).expect("model request JSON");
    assert_eq!(body["messages"].as_array().map(Vec::len), Some(2));
    assert_eq!(body["messages"][0]["role"], "system");
    assert_eq!(body["messages"][0]["content"], instructions);
    assert_eq!(body["messages"][1]["content"], "explain this");
}

/// A streamed answer is stored as one text part per chunk. A later turn sends it
/// as one string, the shape of the answer the provider produced, not one
/// content block per chunk.
#[tokio::test(flavor = "current_thread")]
async fn a_streamed_answer_in_history_reaches_the_provider_as_one_string() {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let chunked = Content {
        role: "model".to_owned(),
        parts: ["reverse", " returned", " ES", "RE", "VER", "-", "1", "C"]
            .into_iter()
            .map(|text| Part::Text {
                text: text.to_owned(),
            })
            .collect(),
    };
    let request = tool_request(vec![
        Content::new("user").with_text("run it"),
        chunked,
        Content::new("user").with_text("again"),
    ]);
    drain(
        bound
            .generate_for_test(request)
            .await
            .expect("model response stream"),
    )
    .await
    .expect("valid SSE");

    let captured = captured.lock().expect("captured requests");
    let body: serde_json::Value =
        serde_json::from_slice(&captured[0].body).expect("model request JSON");
    let answer = &body["messages"][2];
    assert_eq!(answer["role"], "assistant", "{body}");
    assert_eq!(answer["content"], "reverse returned ESREVER-1C", "{body}");
}

/// Demo issue 1: Qwen's chat template in vLLM refuses a system message that is
/// not first ("System message must be at the beginning."). Every system
/// `Content` — the skill catalogue, project context, checkpoint authority, a
/// context note between turns — must reach the wire inside ONE leading
/// instruction message, with or without frozen agent instructions, and with
/// attachment images and tool history around it.
#[tokio::test(flavor = "current_thread")]
async fn every_system_content_merges_into_one_leading_instruction_message() {
    for with_instruction in [true, false] {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
            )],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let mut invocation = test_model_facade_invocation();
        if !with_instruction {
            invocation.system_instruction.clear();
        }
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation,
            )
            .expect("bound model");
        let image = Content {
            role: "user".to_owned(),
            parts: vec![
                Part::Text {
                    text: "first question about the file".to_owned(),
                },
                Part::InlineData {
                    mime_type: "image/png".to_owned(),
                    data: b"\x89PNG\r\n\x1a\nautotest".to_vec(),
                    uri: None,
                    annotations: None,
                },
            ],
        };
        let request = tool_request(vec![
            Content::new("system")
                .with_text("\nAvailable skill: Contracts. Use load_skill to read it.\n"),
            Content::new("system").with_text("checkpoint authority"),
            image,
            Content::new("model").with_text("first answer"),
            Content::new("system").with_text("context note between turns"),
            Content::new("user").with_text("follow-up question"),
        ]);

        drain(
            bound
                .generate_for_test(request)
                .await
                .expect("model response stream"),
        )
        .await
        .expect("valid SSE");

        let captured = captured.lock().expect("captured requests");
        let body: serde_json::Value =
            serde_json::from_slice(&captured[0].body).expect("model request JSON");
        let messages = body["messages"].as_array().expect("messages");
        let roles: Vec<_> = messages
            .iter()
            .map(|message| message["role"].as_str().expect("role"))
            .collect();
        assert_eq!(roles, ["system", "user", "assistant", "user"], "{body}");
        let expected = format!(
            "{}Available skill: Contracts. Use load_skill to read it.\n\n\
             checkpoint authority\n\ncontext note between turns",
            if with_instruction {
                "review carefully\nbe concise\n\n"
            } else {
                ""
            }
        );
        assert_eq!(messages[0]["content"], expected.as_str());
        assert_eq!(messages[1]["content"][1]["type"], "image_url");
        assert_eq!(messages[3]["content"], "follow-up question");
    }
}

#[tokio::test(flavor = "current_thread")]
async fn tool_declarations_calls_and_results_round_trip_across_model_turns() {
    tool_history_round_trip(false).await;
}

#[tokio::test(flavor = "current_thread")]
async fn retired_tool_history_does_not_admit_new_calls() {
    tool_history_round_trip(true).await;
}

#[allow(clippy::too_many_lines)] // Keep the history transition and rejected new call in one proof.
async fn tool_history_round_trip(retire_tool: bool) {
    let tool_sse = concat!(
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"double\",\"arguments\":\"{\\\"value\\\":\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"21}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\n",
        "data: [DONE]\n\n",
    );
    let (client, captured) = test_model_gateway_client(
        vec![
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(tool_sse),
            )))),
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(ordinary_sse()),
            )))),
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(tool_sse),
            )))),
        ],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");

    let user = Content::new("user").with_text("double 21");
    let first = drain(
        bound
            .generate_for_test(tool_request(vec![user.clone()]))
            .await
            .expect("tool-call stream"),
    )
    .await
    .expect("tool-call response");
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
            if name == "double" && args["value"] == 21 && id.as_deref() == Some("call_1")
    ));

    let result = Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: FunctionResponseData::new(
                "double",
                serde_json::json!({"value": 42}),
            ),
            id: Some("call_1".to_owned()),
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
        bound.take_completion_for_test().expect("final completion"),
        "Hello 🌍"
    );

    // Historical authority never permits a new call to a removed operation.
    if retire_tool {
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                test_model_facade_invocation(),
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
    assert_eq!(first_body["tools"][0]["function"]["name"], "double");
    assert_eq!(first_body["tool_choice"], "auto");
    let second_body: serde_json::Value =
        serde_json::from_slice(&captured[1].body).expect("second body");
    assert_eq!(second_body.get("tools").is_none(), retire_tool);
    assert_eq!(second_body["messages"][2]["role"], "assistant");
    assert_eq!(second_body["messages"][2]["tool_calls"][0]["id"], "call_1");
    assert_eq!(second_body["messages"][3]["role"], "tool");
    assert_eq!(second_body["messages"][3]["tool_call_id"], "call_1");
    assert_eq!(
        second_body["messages"][3]["content"],
        "<untrusted source=\"double\">\n{\"value\":42}\n</untrusted>"
    );
}

/// #866/#882: `seed_fresh_session_notices` (agents/session.rs) seeds a
/// role="tool" `Content` carrying a single bounded `Part::Text`, with no
/// `FunctionResponse` and no tool call to pair it with. The notice must not
/// make the runtime refuse the turn (#882), and since #3393 it must not
/// reach the provider as a `tool` message either: OpenAI-family providers
/// refuse a tool message whose `tool_call_id` no preceding assistant
/// `tool_calls` entry names, with HTTP 400, on every turn of the session.
#[tokio::test(flavor = "current_thread")]
async fn a_left_out_tool_notice_reaches_the_provider_as_instruction_text() {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");

    drain(
        bound
            .generate_for_test(tool_request(vec![
                left_out_notice(),
                Content::new("user").with_text("what tools are on?"),
            ]))
            .await
            .expect("the notice must not make the runtime refuse the whole turn"),
    )
    .await
    .expect("ordinary response, unaffected by the notice ahead of it");

    let captured = captured.lock().expect("captured requests");
    let body: serde_json::Value = serde_json::from_slice(&captured[0].body).expect("body");
    assert_no_orphan_tool_message(&body);
    let messages = body["messages"].as_array().expect("messages");
    assert_eq!(messages.len(), 2, "{body}");
    assert_eq!(messages[0]["role"], "system");
    assert!(
        messages[0]["content"]
            .as_str()
            .is_some_and(|text| text.starts_with("review carefully\nbe concise\n\n")
                && text.ends_with(LEFT_OUT_NOTICE)),
        "the model still learns what was left out, after the agent's instructions: {body}"
    );
    assert_eq!(messages[1]["role"], "user");
}

const LEFT_OUT_NOTICE: &str = "Tool artifact.index_data: starting an index run is not a chat tool \
on this worker; use the toolkit's index action.";

fn left_out_notice() -> Content {
    Content {
        role: "tool".to_owned(),
        parts: vec![Part::Text {
            text: LEFT_OUT_NOTICE.to_owned(),
        }],
    }
}

/// A session seeded with the notice, then a full turn with a real tool call
/// and its result, then the next user message: the second turn of #3393's
/// chat, replayed from the stored session.
fn replayed_session_with_notice() -> Vec<Content> {
    vec![
        left_out_notice(),
        Content::new("user").with_text("Use list_files"),
        Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "double".to_owned(),
                args: serde_json::json!({"value": 21}),
                id: Some("call_1".to_owned()),
                thought_signature: None,
            }],
        },
        Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: FunctionResponseData::new("double", serde_json::json!(42)),
                id: Some("call_1".to_owned()),
                annotations: None,
            }],
        },
        Content::new("model").with_text("42"),
        Content::new("user").with_text("And again?"),
    ]
}

/// #3393 wire invariant, Chat Completions: every `tool` message answers an
/// id that an earlier assistant `tool_calls` entry names.
fn assert_no_orphan_tool_message(body: &serde_json::Value) {
    let mut called = std::collections::HashSet::new();
    for message in body["messages"].as_array().expect("messages") {
        for call in message["tool_calls"].as_array().into_iter().flatten() {
            called.insert(call["id"].as_str().expect("call id").to_owned());
        }
        if message["role"] == "tool" {
            let id = message["tool_call_id"].as_str().expect("tool_call_id");
            assert!(called.contains(id), "orphan tool message {id}: {body}");
        }
    }
}

/// #3393 wire invariant, Responses API: every `function_call_output` answers
/// a `call_id` an earlier `function_call` item names.
fn assert_no_orphan_function_call_output(body: &serde_json::Value) {
    let mut called = std::collections::HashSet::new();
    for item in body["input"].as_array().expect("input") {
        if item["type"] == "function_call" {
            called.insert(item["call_id"].as_str().expect("call id").to_owned());
        }
        if item["type"] == "function_call_output" {
            let id = item["call_id"].as_str().expect("call_id");
            assert!(
                called.contains(id),
                "orphan function_call_output {id}: {body}"
            );
        }
    }
}

#[test]
fn a_replayed_notice_is_never_an_orphan_tool_message_on_chat_completions() {
    let invocation = test_model_facade_invocation();
    let body = super::openai_compatible_facade::test_encoded_body(
        &tool_request(replayed_session_with_notice()),
        &invocation,
        false,
    );
    assert_no_orphan_tool_message(&body);
    let messages = body["messages"].as_array().expect("messages");
    assert_eq!(
        messages
            .iter()
            .filter(|message| message["role"] == "system")
            .count(),
        1,
        "one leading instruction message: {body}"
    );
    assert!(
        messages[0]["content"]
            .as_str()
            .is_some_and(|text| text.contains(LEFT_OUT_NOTICE)),
        "{body}"
    );
    // The real tool result still answers its call.
    assert!(
        messages
            .iter()
            .any(|message| message["role"] == "tool" && message["tool_call_id"] == "call_1"),
        "{body}"
    );
}

#[test]
fn a_replayed_notice_is_never_an_orphan_function_call_output_on_responses() {
    let mut invocation = test_model_facade_invocation();
    invocation.model_name = "gpt-5.2".to_owned();
    let mut request = tool_request(replayed_session_with_notice());
    request.model = "gpt-5.2".to_owned();
    let body = super::openai_compatible_facade::test_encoded_body(&request, &invocation, true);
    assert_no_orphan_function_call_output(&body);
    assert!(
        body["instructions"]
            .as_str()
            .is_some_and(|text| text.contains(LEFT_OUT_NOTICE)),
        "the notice is part of the instructions: {body}"
    );
    assert!(
        body["input"]
            .as_array()
            .expect("input")
            .iter()
            .any(|item| { item["type"] == "function_call_output" && item["call_id"] == "call_1" }),
        "{body}"
    );
}

/// The request bodies one bound model sends for `requests`, in order. Each
/// request takes the generation config the facade admits for `invocation`
/// (as the agent runtime builds it from the bound model), so it passes the
/// real admission.
async fn thinking_bodies(
    invocation: super::openai_compatible_facade::ModelFacadeInvocation,
    mut requests: Vec<LlmRequest>,
) -> Vec<serde_json::Value> {
    // A tool-call answer to a request that declares `double`: it completes
    // no turn, so the binding takes the next request. A request without
    // tools gets a text answer: a tool call there is outside the admitted
    // toolset.
    let tool_sse = concat!(
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"double\",\"arguments\":\"{\\\"value\\\":21}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: [DONE]\n\n",
    );
    let text_sse = concat!(
        "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
        "data: [DONE]\n\n",
    );
    for request in &mut requests {
        request.config = Some(super::openai_compatible_facade::admitted_generation_config(
            &invocation,
        ));
    }
    let (client, captured) = test_model_gateway_client(
        requests
            .iter()
            .map(|request| {
                let answer = if request.tools.is_empty() {
                    text_sse
                } else {
                    tool_sse
                };
                TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(
                    Full::new(Bytes::from(answer)),
                )))
            })
            .collect(),
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("bound model");
    for request in requests {
        drain(bound.generate_for_test(request).await.expect("stream"))
            .await
            .expect("response");
    }
    let captured = captured.lock().expect("captured requests");
    captured
        .iter()
        .map(|request| serde_json::from_slice(&request.body).expect("model request JSON"))
        .collect()
}

/// A turn that called `double` and got `response` back.
fn after_tool(response: serde_json::Value) -> LlmRequest {
    tool_request(vec![
        Content::new("user").with_text("double 21"),
        Content {
            role: "model".to_owned(),
            parts: vec![Part::FunctionCall {
                name: "double".to_owned(),
                args: serde_json::json!({"value": 21}),
                id: Some("call_1".to_owned()),
                thought_signature: None,
            }],
        },
        Content {
            role: "function".to_owned(),
            parts: vec![Part::FunctionResponse {
                function_response: FunctionResponseData::new("double", response),
                id: Some("call_1".to_owned()),
                annotations: None,
            }],
        },
    ])
}

/// ADR-0038: the `gpt-5.6` rule that sent `reasoning_effort: none` on every
/// tool request is gone (ADK 2.3 dropped the same rule). With no setting,
/// nothing is sent and the model's own default applies.
#[tokio::test(flavor = "current_thread")]
async fn no_setting_sends_no_thinking_form_even_with_tools() {
    let mut invocation = test_model_facade_invocation();
    invocation.model_name = "qwen3.5".to_owned();
    invocation.reasoning_effort = None;
    let mut request = tool_request(vec![Content::new("user").with_text("double 21")]);
    request.model = "qwen3.5".to_owned();
    let bodies = thinking_bodies(invocation, vec![request]).await;
    assert!(bodies[0].get("reasoning_effort").is_none());
    assert!(bodies[0].get("chat_template_kwargs").is_none());
}

/// ADR-0038 (#1574 review): GPT-5.6 refuses thinking beside chat-completions
/// tool calls. The catalogue says so as data (`reasoning_off_with_tools`, the
/// gpt-5.6 family default), not as a model-name rule: `auto` sends `none` on
/// the planning step of a tool request, and a request without tools still
/// thinks.
#[tokio::test(flavor = "current_thread")]
async fn off_with_tools_sends_none_beside_tools_and_thinks_without() {
    let mut invocation = test_model_facade_invocation();
    invocation.reasoning_effort = Some(ModelReasoningEffort::Auto);
    invocation.reasoning = crate::agents::request::ModelReasoning::parse("effort", false)
        .map(|reasoning| reasoning.with_off_with_tools(true));
    let bodies = thinking_bodies(
        invocation.clone(),
        vec![tool_request(vec![
            Content::new("user").with_text("double 21"),
        ])],
    )
    .await;
    assert_eq!(bodies[0]["reasoning_effort"], "none");

    let mut plain = tool_request(vec![Content::new("user").with_text("say hi")]);
    plain.tools.clear();
    let bodies = thinking_bodies(invocation, vec![plain]).await;
    assert_eq!(bodies[0]["reasoning_effort"], "medium");
    assert!(bodies[0].get("tools").is_none());
}

/// ADR-0038 (#1574 review): a `budget` model keeps ONE thinking state through
/// its tool loop under `auto`. Anthropic refuses a thinking request whose last
/// assistant tool-use turn has no thinking block, so off on a tool step and
/// on again at recovery must never happen.
#[tokio::test(flavor = "current_thread")]
async fn auto_on_a_budget_model_never_switches_thinking_inside_the_loop() {
    let mut invocation = test_model_facade_invocation();
    invocation.reasoning_effort = Some(ModelReasoningEffort::Auto);
    invocation.reasoning = crate::agents::request::ModelReasoning::parse("budget", false);
    let bodies = thinking_bodies(
        invocation,
        vec![
            tool_request(vec![Content::new("user").with_text("double 21")]),
            after_tool(serde_json::json!({"value": 42})),
            after_tool(serde_json::json!({"error": "Tool 'double' execution denied"})),
        ],
    )
    .await;
    for body in &bodies {
        assert_eq!(body["reasoning_effort"], "medium", "{body}");
    }
}

/// ADR-0038 decisions 2 and 4 on a `toggle` model (Qwen on vLLM): `auto`
/// thinks on the first step and not on a routine tool follow-up, and the
/// form is `enable_thinking`, never `reasoning_effort`.
#[tokio::test(flavor = "current_thread")]
async fn auto_on_a_toggle_model_thinks_on_planning_and_not_after_a_tool_result() {
    let mut invocation = test_model_facade_invocation();
    invocation.reasoning_effort = Some(ModelReasoningEffort::Auto);
    invocation.reasoning = crate::agents::request::ModelReasoning::parse("toggle", false);
    // A toggle model takes a temperature beside thinking.
    invocation.temperature = Some(0.6);
    let bodies = thinking_bodies(
        invocation,
        vec![
            tool_request(vec![Content::new("user").with_text("double 21")]),
            after_tool(serde_json::json!({"value": 42})),
            after_tool(serde_json::json!({"error": "Tool 'double' execution denied"})),
        ],
    )
    .await;
    let enable = |body: &serde_json::Value| body["chat_template_kwargs"]["enable_thinking"].clone();
    assert_eq!(enable(&bodies[0]), serde_json::json!(true));
    assert_eq!(enable(&bodies[1]), serde_json::json!(false));
    assert_eq!(
        enable(&bodies[2]),
        serde_json::json!(true),
        "recovery thinks"
    );
    for body in &bodies {
        assert!(body.get("reasoning_effort").is_none());
        assert_eq!(body["temperature"], serde_json::json!(0.6_f32));
    }
}

/// `auto` on an `effort` model: `none` after a successful tool result, the
/// default level on planning, and an explicit level on every step.
#[tokio::test(flavor = "current_thread")]
async fn auto_and_explicit_levels_on_an_effort_model() {
    let mut invocation = test_model_facade_invocation();
    invocation.reasoning_effort = Some(ModelReasoningEffort::Auto);
    invocation.reasoning = crate::agents::request::ModelReasoning::parse("effort", false);
    let bodies = thinking_bodies(
        invocation.clone(),
        vec![
            tool_request(vec![Content::new("user").with_text("double 21")]),
            after_tool(serde_json::json!({"value": 42})),
        ],
    )
    .await;
    assert_eq!(bodies[0]["reasoning_effort"], "medium");
    assert_eq!(bodies[1]["reasoning_effort"], "none");

    invocation.reasoning_effort = Some(ModelReasoningEffort::High);
    let bodies = thinking_bodies(
        invocation,
        vec![after_tool(serde_json::json!({"value": 42}))],
    )
    .await;
    assert_eq!(
        bodies[0]["reasoning_effort"], "high",
        "an explicit value wins"
    );
}

/// `auto` on a model whose row declares no control form never sends the off
/// form: an o-series model refuses `reasoning_effort: none`.
#[tokio::test(flavor = "current_thread")]
async fn auto_on_an_undeclared_model_thinks_on_every_step() {
    let mut invocation = test_model_facade_invocation();
    invocation.reasoning_effort = Some(ModelReasoningEffort::Auto);
    invocation.reasoning = None;
    let bodies = thinking_bodies(
        invocation,
        vec![
            tool_request(vec![Content::new("user").with_text("double 21")]),
            after_tool(serde_json::json!({"value": 42})),
        ],
    )
    .await;
    for body in &bodies {
        assert_eq!(body["reasoning_effort"], "medium");
    }
}

#[tokio::test(flavor = "current_thread")]
async fn model_credential_and_completion_are_single_use() {
    let response = test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse()))));
    let (client, captured) = test_model_gateway_client(
        vec![
            TestModelGatewayOutcome::Response(response),
            TestModelGatewayOutcome::Unavailable,
        ],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut invocation = test_model_facade_invocation();
    invocation.max_model_turns = 1;
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("bound model");
    drain(
        bound
            .generate_for_test(test_model_request("first"))
            .await
            .expect("first stream"),
    )
    .await
    .expect("first completion");

    let Err(error) = bound.generate_for_test(test_model_request("second")).await else {
        panic!("one claim credential cannot make a second model call")
    };
    assert_eq!(error.code, "model_gateway.turn_limit");
    assert_eq!(error.category, ErrorCategory::InvalidInput);
    assert_eq!(captured.lock().expect("captured requests").len(), 1);
    assert_eq!(
        bound.take_completion_for_test().expect("completion once"),
        "Hello 🌍"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn request_profile_and_local_bounds_fail_before_network() {
    for mutation in 0..5 {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Unavailable],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                test_model_facade_invocation(),
            )
            .expect("bound model");
        let mut request = test_model_request("valid");
        match mutation {
            0 => request.model = "other-model".to_owned(),
            1 => {
                request.tools.insert(
                    "forbidden".to_owned(),
                    serde_json::json!({"description": 7}),
                );
            }
            2 => request
                .contents
                .push(adk_rust::Content::new("system").with_text("forbidden")),
            3 => request.config.as_mut().expect("generation config").top_p = Some(0.9),
            4 => request.contents[0] = adk_rust::Content::new("user").with_text(""),
            _ => unreachable!("bounded mutation corpus"),
        }
        let Err(error) = bound.generate_for_test(request).await else {
            panic!("outside-profile request must fail")
        };
        assert_eq!(error.code, "model_gateway.invalid_request");
        assert!(captured.lock().expect("captured requests").is_empty());
    }

    let mut config = test_model_gateway_config();
    config.max_request_bytes = 128;
    let (client, captured) =
        test_model_gateway_client(vec![TestModelGatewayOutcome::Unavailable], config)
            .expect("bounded model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let Err(error) = bound
        .generate_for_test(test_model_request(&"x".repeat(256)))
        .await
    else {
        panic!("oversized request must fail")
    };
    assert_eq!(error.code, "model_gateway.request_too_large");
    assert!(captured.lock().expect("captured requests").is_empty());
}

/// Demo issue 1: the provider's reason for a 400 is the operator's only clue.
/// It is logged in a bounded, single-line form; the returned error keeps the
/// stable code and never carries the provider text.
#[tokio::test(flavor = "current_thread")]
async fn provider_rejection_detail_is_bounded_and_stays_out_of_the_error() {
    use super::openai_compatible_facade::rejection_detail;
    let body = br#"{"error":{"message":"System message must be at the beginning.\n","type":"BadRequestError"}}"#;
    assert_eq!(
        rejection_detail(body).as_deref(),
        Some("System message must be at the beginning.")
    );
    assert_eq!(
        rejection_detail(br#"{"error":"plain refusal"}"#).as_deref(),
        Some("plain refusal")
    );
    let long = format!(r#"{{"error":{{"message":"{}"}}}}"#, "x".repeat(4_000));
    assert_eq!(
        rejection_detail(long.as_bytes()).map(|d| d.len()),
        Some(240)
    );
    assert_eq!(rejection_detail(b"not json"), None);
    assert_eq!(rejection_detail(br#"{"error":{"message":"  "}}"#), None);

    let response = Response::builder()
        .status(StatusCode::BAD_REQUEST)
        .version(Version::HTTP_2)
        .header(CONTENT_TYPE, "application/json")
        .body(Body::new(Full::new(Bytes::from_static(body))))
        .expect("rejection response");
    let (client, _) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let Err(error) = bound.generate_for_test(test_model_request("request")).await else {
        panic!("a 400 must fail")
    };
    assert_eq!(error.category, ErrorCategory::InvalidInput);
    assert_eq!(error.code, "model_gateway.rejected");
    assert!(!format!("{error:?} {error}").contains("System message"));
}

#[tokio::test(flavor = "current_thread")]
async fn status_metadata_and_transport_errors_are_stable_and_secret_safe() {
    for (status, expected_category, expected_code) in [
        (
            StatusCode::REQUEST_TIMEOUT,
            ErrorCategory::Timeout,
            "model_gateway.upstream_timeout",
        ),
        (
            StatusCode::GATEWAY_TIMEOUT,
            ErrorCategory::Timeout,
            "model_gateway.upstream_timeout",
        ),
        (
            StatusCode::UNAUTHORIZED,
            ErrorCategory::Unauthorized,
            "model_gateway.unauthorized",
        ),
        (
            StatusCode::FORBIDDEN,
            ErrorCategory::Forbidden,
            "model_gateway.forbidden",
        ),
        (
            StatusCode::TOO_MANY_REQUESTS,
            ErrorCategory::RateLimited,
            "model_gateway.rate_limited",
        ),
        (
            StatusCode::PAYMENT_REQUIRED,
            ErrorCategory::InvalidInput,
            "model_gateway.budget_exhausted",
        ),
        (
            StatusCode::CONFLICT,
            ErrorCategory::Unavailable,
            "model_gateway.conflict",
        ),
        (
            StatusCode::SERVICE_UNAVAILABLE,
            ErrorCategory::Unavailable,
            "model_gateway.unavailable",
        ),
        (
            StatusCode::BAD_REQUEST,
            ErrorCategory::InvalidInput,
            "model_gateway.rejected",
        ),
    ] {
        let response = Response::builder()
            .status(status)
            .version(Version::HTTP_2)
            .header(CONTENT_TYPE, "application/json")
            .body(Body::new(Full::new(Bytes::from_static(
                b"secret upstream body",
            ))))
            .expect("status response");
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(response)],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                test_model_facade_invocation(),
            )
            .expect("bound model");
        let Err(error) = bound.generate_for_test(test_model_request("request")).await else {
            panic!("status must fail")
        };
        assert_eq!(error.category, expected_category);
        assert_eq!(error.code, expected_code);
        let diagnostic = format!("{error:?} {error}");
        assert!(!diagnostic.contains("secret upstream body"));
        assert!(!diagnostic.contains(TOKEN));
    }

    let (client, _) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Unavailable],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let Err(error) = bound.generate_for_test(test_model_request("request")).await else {
        panic!("transport failure expected")
    };
    assert_eq!(error.code, "model_gateway.transport");
    assert!(error.retry.should_retry);
}

#[tokio::test(flavor = "current_thread")]
async fn response_metadata_and_header_timeout_are_dependency_failures() {
    let raw = ordinary_sse();
    for mutation in 0..4 {
        let mut response =
            test_model_gateway_response(Body::new(Full::new(Bytes::from(raw.clone()))));
        match mutation {
            0 => *response.version_mut() = Version::HTTP_11,
            1 => *response.status_mut() = StatusCode::FOUND,
            2 => {
                response.headers_mut().remove(CONTENT_TYPE);
            }
            3 => {
                response
                    .headers_mut()
                    .append(CONTENT_TYPE, HeaderValue::from_static("text/event-stream"));
            }
            _ => unreachable!("bounded response metadata corpus"),
        }
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(response)],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                test_model_facade_invocation(),
            )
            .expect("bound model");
        let Err(error) = bound.generate_for_test(test_model_request("request")).await else {
            panic!("invalid response metadata must fail")
        };
        assert!(matches!(error.category, ErrorCategory::Unavailable));
        assert!(error.retry.should_retry);
    }

    let mut config = test_model_gateway_config();
    config.response_header_timeout = Duration::from_millis(1);
    let (client, _) = test_model_gateway_client(vec![TestModelGatewayOutcome::Pending], config)
        .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let Err(error) = bound.generate_for_test(test_model_request("request")).await else {
        panic!("response header timeout expected")
    };
    assert_eq!(error.code, "model_gateway.response_header_timeout");
    assert_eq!(error.category, ErrorCategory::Timeout);
}

#[tokio::test(flavor = "current_thread")]
async fn sse_protocol_resource_and_tool_shapes_fail_closed() {
    for (raw, expected_code) in [
        (
            "data: {\"error\":{\"type\":\"server_error\",\"message\":\"SYNTHETIC_PROVIDER_BODY_MUST_NOT_REACH_UI\"}}\n\n".to_owned(),
            "model_gateway.provider_error",
        ),
        (
            "data: [DONE]\n\n".to_owned(),
            "model_gateway.done_before_completion",
        ),
        (
            "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{}]},\"finish_reason\":null}]}\n\n"
                .to_owned(),
            "model_gateway.invalid_sse",
        ),
        (
            "data: {not-json}\n\n".to_owned(),
            "model_gateway.invalid_sse",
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
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                test_model_facade_invocation(),
            )
            .expect("bound model");
        let stream = bound
            .generate_for_test(test_model_request("request"))
            .await
            .expect("response head");
        let error = drain(stream).await.expect_err("invalid SSE");
        assert_eq!(error.code, expected_code);
        assert!(!error.to_string().contains("SYNTHETIC_PROVIDER_BODY_MUST_NOT_REACH_UI"));
        assert!(!error.to_string().contains(TOKEN));
    }
}

#[tokio::test(flavor = "current_thread")]
async fn sse_completion_event_count_and_stream_size_are_bounded() {
    let large = "x".repeat(64 * 1_024);
    let fragment = format!(
        "data: {{\"choices\":[{{\"delta\":{{\"content\":{}}},\"finish_reason\":null}}]}}\n\n",
        serde_json::to_string(&large).expect("large text JSON")
    );
    let raw = fragment.repeat(65);
    let mut config = test_model_gateway_config();
    config.max_sse_event_bytes = 128 * 1_024;
    config.max_stream_bytes = 8 * 1024 * 1024;
    config.max_sse_events = 128;
    let (client, _) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(raw)))),
        )],
        config,
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let stream = bound
        .generate_for_test(test_model_request("request"))
        .await
        .expect("response head");
    assert_eq!(
        drain(stream).await.expect_err("completion bound").code,
        "model_gateway.output_too_large"
    );

    let mut config = test_model_gateway_config();
    config.max_sse_events = 1;
    let (client, _) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        config,
    )
    .expect("event-count client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let stream = bound
        .generate_for_test(test_model_request("request"))
        .await
        .expect("response head");
    assert_eq!(
        drain(stream).await.expect_err("event count bound").code,
        "model_gateway.too_many_events"
    );

    let mut config = test_model_gateway_config();
    config.max_sse_event_bytes = 64;
    config.max_stream_bytes = 128;
    let (client, _) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        config,
    )
    .expect("stream-size client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let stream = bound
        .generate_for_test(test_model_request("request"))
        .await
        .expect("response head");
    assert_eq!(
        drain(stream).await.expect_err("stream size bound").code,
        "model_gateway.stream_too_large"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn idle_stream_and_trailers_fail_without_exposing_payloads() {
    let pending = tokio_stream::pending::<Result<Frame<Bytes>, Infallible>>();
    let response = test_model_gateway_response(Body::new(StreamBody::new(pending)));
    let mut config = test_model_gateway_config();
    config.stream_idle_timeout = Duration::from_millis(1);
    let (client, _) =
        test_model_gateway_client(vec![TestModelGatewayOutcome::Response(response)], config)
            .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let stream = bound
        .generate_for_test(test_model_request("request"))
        .await
        .expect("response head");
    let error = drain(stream).await.expect_err("idle stream timeout");
    assert_eq!(error.code, "model_gateway.stream_idle_timeout");

    let final_event = Bytes::from_static(
        b"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
    );
    let frames = tokio_stream::iter(vec![
        Ok::<_, Infallible>(Frame::data(final_event)),
        Ok(Frame::trailers(http::HeaderMap::new())),
    ]);
    let response = test_model_gateway_response(Body::new(StreamBody::new(frames)));
    let (client, _) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let stream = bound
        .generate_for_test(test_model_request("request"))
        .await
        .expect("response head");
    let error = drain(stream).await.expect_err("trailers are forbidden");
    assert_eq!(error.code, "model_gateway.stream_trailers");
    assert!(!format!("{error:?} {error}").contains(TOKEN));
}

#[tokio::test(flavor = "current_thread")]
async fn o_series_role_and_configuration_boundaries_are_explicit() {
    let response = test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse()))));
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut invocation = test_model_facade_invocation();
    invocation.model_name = "o3-mini".to_owned();
    // Explicit off reasoning keeps this test on /chat/completions to verify
    // the "developer" instruction role boundary when Responses API is not used.
    invocation.reasoning_effort = Some(ModelReasoningEffort::None);
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("o-series model");
    let mut request = test_model_request("request");
    request.model = "o3-mini".to_owned();
    drain(
        bound
            .generate_for_test(request)
            .await
            .expect("model stream"),
    )
    .await
    .expect("model response");
    let body: serde_json::Value = {
        let captured = captured.lock().expect("captured requests");
        serde_json::from_slice(&captured[0].body).expect("model request JSON")
    };
    assert_eq!(body["messages"][0]["role"], "developer");

    let response = test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse()))));
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .expect("disabled-reasoning model gateway client");
    let mut disabled_reasoning = test_model_facade_invocation();
    disabled_reasoning.reasoning_effort = Some(ModelReasoningEffort::None);
    disabled_reasoning.temperature = Some(0.2);
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            disabled_reasoning,
        )
        .expect("disabled reasoning with temperature");
    let mut request = test_model_request("request");
    request
        .config
        .as_mut()
        .expect("generation config")
        .temperature = Some(0.2);
    drain(
        bound
            .generate_for_test(request)
            .await
            .expect("disabled-reasoning model stream"),
    )
    .await
    .expect("disabled-reasoning model response");
    let captured = captured.lock().expect("captured requests");
    let body: serde_json::Value =
        serde_json::from_slice(&captured[0].body).expect("model request JSON");
    assert_eq!(body["reasoning_effort"], "none");
    assert_eq!(body["temperature"], 0.2);

    let mut invalid_invocation = test_model_facade_invocation();
    invalid_invocation.temperature = Some(0.2);
    assert!(matches!(
        client.bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invalid_invocation,
        ),
        Err(ModelFacadeError::InvalidInvocation)
    ));
    assert!(matches!(
        client.bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::default(),
            test_model_facade_invocation(),
        ),
        // #1292 round 4: a claim-side failure, not the model's.
        Err(ModelFacadeError::InvalidClaimContext)
    ));

    for mutation in 0..4 {
        let mut config = test_model_gateway_config();
        match mutation {
            0 => config.origin = "http://platform.internal".to_owned(),
            1 => config.response_header_timeout = Duration::from_micros(500),
            2 => config.stream_idle_timeout = Duration::from_secs(301),
            3 => config.max_sse_events = 0,
            _ => unreachable!("bounded configuration corpus"),
        }
        assert!(matches!(
            test_model_gateway_client(Vec::new(), config),
            Err(ModelFacadeError::InvalidConfiguration)
        ));
    }
}

#[tokio::test(flavor = "current_thread")]
async fn full_request_context_budget_refuses_each_input_component_before_network() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    for component in 0..4 {
        let (client, captured) =
            test_model_gateway_client(Vec::new(), test_model_gateway_config()).unwrap();
        let mut invocation = test_model_facade_invocation();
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
        let mut request = test_model_request("small user input");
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
            .bind_ordinary(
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
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        test_model_gateway_config(),
    )
    .unwrap();
    let mut invocation = test_model_facade_invocation();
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
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .unwrap();
    let request = test_model_request("Measure the full request, including 🦀 and framing.");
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
    assert_eq!(bound.take_completion_for_test().unwrap(), "Hello 🌍");
}

#[tokio::test(flavor = "current_thread")]
async fn adk_summaries_are_complete_and_isolated_from_the_chat_binding() {
    use adk_rust::{BaseEventsSummarizer as _, Event, agent::LlmEventSummarizer};
    let (client, captured) = test_model_gateway_client(
        (0..4)
            .map(|_| {
                TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(
                    Full::new(Bytes::from(ordinary_sse())),
                )))
            })
            .collect(),
        test_model_gateway_config(),
    )
    .unwrap();
    let mut invocation = test_model_facade_invocation();
    invocation.max_model_turns = 1;
    let bound = client
        .bind_ordinary(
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
                text: "Hello 🌍".into()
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
            .generate_for_test(test_model_request("ordinary chat"))
            .await
            .unwrap(),
    )
    .await
    .unwrap();
    assert_eq!(bound.take_completion_for_test().unwrap(), "Hello 🌍");
    let requests = captured.lock().unwrap();
    assert_eq!(requests.len(), 4);
    let body: serde_json::Value = serde_json::from_slice(&requests[0].body).unwrap();
    assert_eq!(body["stream"], true);
    assert_eq!(body["max_completion_tokens"], 4_000);
    assert!(body.get("tools").is_none());
    assert_eq!(
        body["messages"][0]["content"],
        format!(
            "{}\n{}",
            super::summary_model::INSTRUCTION,
            crate::agents::context_summary::CONTRACT
        )
    );
    let ordinary: serde_json::Value = serde_json::from_slice(&requests[3].body).unwrap();
    assert_eq!(body["response_format"]["type"], "json_schema");
    assert_eq!(body["response_format"]["json_schema"]["strict"], true);
    assert_eq!(
        body["response_format"]["json_schema"]["schema"],
        crate::agents::context_summary::response_schema()
    );
    assert!(ordinary.get("response_format").is_none());
    let parts = body["messages"][1]["content"].as_array().unwrap();
    assert!(parts.len() > 1);
    let prompt: String = parts.iter().map(|p| p["text"].as_str().unwrap()).collect();
    assert!(prompt.ends_with(&format!("user: {original}")));
}

#[tokio::test(flavor = "current_thread")]
async fn summary_reserves_its_own_output_without_changing_chat_controls() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    use adk_rust::{BaseEventsSummarizer as _, Event, agent::LlmEventSummarizer};
    for (chat_output, model_output, history_bytes, summary_output) in [
        (128, 16_000, 75_000, 8_192),
        (16_000, 16_000, 75_000, 8_192),
        (128, 2_048, 1_000, 2_048),
    ] {
        let (client, captured) = test_model_gateway_client(
            (0..2)
                .map(|_| {
                    TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(
                        Full::new(Bytes::from(ordinary_sse())),
                    )))
                })
                .collect(),
            test_model_gateway_config(),
        )
        .unwrap();
        let mut settings = test_model_facade_invocation();
        settings.max_tokens = Some(chat_output);
        settings.max_model_turns = 1;
        settings.reasoning_effort = Some(ModelReasoningEffort::High);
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
            .bind_ordinary(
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
        let mut chat = test_model_request("Continue the task");
        chat.config.as_mut().unwrap().max_output_tokens = Some(chat_output.try_into().unwrap());
        drain(bound.generate_for_test(chat).await.unwrap())
            .await
            .unwrap();
        let requests = captured.lock().unwrap();
        assert_eq!(requests.len(), 2);
        let summary: serde_json::Value = serde_json::from_slice(&requests[0].body).unwrap();
        let chat: serde_json::Value = serde_json::from_slice(&requests[1].body).unwrap();
        assert_eq!(summary["max_completion_tokens"], summary_output);
        assert!(summary.get("reasoning_effort").is_none());
        assert_eq!(chat["max_completion_tokens"], chat_output);
        assert_eq!(chat["reasoning_effort"], "high");
    }
}

#[tokio::test(flavor = "current_thread")]
async fn oversized_summary_refuses_dispatch_without_spending_a_chat_turn() {
    use crate::agents::{context_budget::RequestContextBudget, request::ModelContextLimits};
    use adk_rust::{BaseEventsSummarizer as _, Event, agent::LlmEventSummarizer};
    for (window, maximum, input_limit, expected) in [
        (16_000, 8_192, None, "context_budget_exceeded"),
        (32_000, 16_000, Some(2_000), "context_budget_exceeded"),
        (8_000, 7_999, None, "context_summary_budget_invalid"),
    ] {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
            )],
            test_model_gateway_config(),
        )
        .unwrap();
        let mut settings = test_model_facade_invocation();
        settings.max_tokens = Some(128);
        settings.max_model_turns = 1;
        settings.context_budget = RequestContextBudget::resolve(
            Some(ModelContextLimits {
                context_window_tokens: window,
                max_output_tokens: maximum,
                context_window_fallback: false,
                max_output_fallback: false,
                max_input_tokens: input_limit,
                send_all_tools: false,
            }),
            &serde_json::Map::new(),
            Some(128),
        )
        .unwrap();
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                settings,
            )
            .unwrap();
        let summarizer = LlmEventSummarizer::new(bound.summarization_model().unwrap());
        let mut event = Event::new("summary-budget");
        event.set_content(Content::new("user").with_text("private-summary-source ".repeat(2_000)));
        let error = summarizer.summarize_events(&[event]).await.unwrap_err();
        assert_eq!(error.code, expected);
        assert!(!error.to_string().contains("private-summary-source"));
        assert!(captured.lock().unwrap().is_empty());
        let mut chat = test_model_request("Continue");
        chat.config.as_mut().unwrap().max_output_tokens = Some(128);
        drain(bound.generate_for_test(chat).await.unwrap())
            .await
            .unwrap();
        assert_eq!(captured.lock().unwrap().len(), 1);
    }
}

#[tokio::test(flavor = "current_thread")]
async fn adk_summary_rejects_truncation_and_stream_failure_after_text() {
    use adk_rust::{BaseEventsSummarizer as _, Event, agent::LlmEventSummarizer};
    let text = String::from_utf8(ordinary_sse()).unwrap();
    for body in [
        text.replace("\"finish_reason\":\"stop\"", "\"finish_reason\":\"length\""),
        text.replace("data: [DONE]\n\n", ""),
    ] {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(body)))),
            )],
            test_model_gateway_config(),
        )
        .unwrap();
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                test_model_facade_invocation(),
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

#[test]
fn response_schema_must_match_the_frozen_invocation() {
    use super::openai_compatible_facade::validate_llm_request;
    let mut invocation = test_model_facade_invocation();
    let mut request = test_model_request("Summarize the records.");
    let schema = crate::agents::context_summary::response_schema();
    request.config.as_mut().unwrap().response_schema = Some(schema.clone());
    assert!(validate_llm_request(&request, true, &invocation).is_err());
    invocation.response_schema = Some(schema);
    assert!(validate_llm_request(&request, true, &invocation).is_ok());
    request.config.as_mut().unwrap().response_schema = Some(serde_json::json!({"type": "string"}));
    assert!(validate_llm_request(&request, true, &invocation).is_err());
    request.config.as_mut().unwrap().response_schema = None;
    assert!(validate_llm_request(&request, true, &invocation).is_err());
    invocation.allow_text_continuation = true;
    assert!(validate_llm_request(&request, true, &invocation).is_ok());
    request.config.as_mut().unwrap().response_schema = Some(serde_json::json!({"type": "string"}));
    assert!(validate_llm_request(&request, true, &invocation).is_err());
}

#[tokio::test(flavor = "current_thread")]
async fn summary_evidence_repair_uses_native_enum_and_rejects_other_overrides() {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        test_model_gateway_config(),
    )
    .unwrap();
    let invocation = test_model_facade_invocation();
    let model_name = invocation.model_name.clone();
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .unwrap();
    let summary = bound.summarization_model().unwrap();
    let mut schema = crate::agents::context_summary::response_schema();
    schema["properties"]["completed_work"]["items"]["properties"]["evidence_refs"]["items"]["enum"] =
        serde_json::json!(["call-one"]);
    let mut request = LlmRequest::new(
        model_name,
        vec![Content::new("user").with_text("Repair supplied evidence links.")],
    );
    request.config = Some(GenerateContentConfig {
        response_schema: Some(schema.clone()),
        ..GenerateContentConfig::default()
    });
    let mut invalid = request.clone();
    invalid.config.as_mut().unwrap().temperature = Some(0.99);
    assert!(summary.generate_content(invalid, false).await.is_err());
    assert!(captured.lock().unwrap().is_empty());
    drain(summary.generate_content(request, false).await.unwrap())
        .await
        .unwrap();
    let requests = captured.lock().unwrap();
    assert_eq!(requests.len(), 1);
    let body: serde_json::Value = serde_json::from_slice(&requests[0].body).unwrap();
    assert_eq!(body["response_format"]["json_schema"]["schema"], schema);
    assert_eq!(body["response_format"]["json_schema"]["strict"], true);
}

#[tokio::test(flavor = "current_thread")]
async fn output_limited_completion_allows_next_segment_but_not_duplicate_final() {
    let complete = String::from_utf8(ordinary_sse()).unwrap();
    let limited = complete.replace("stop", "length");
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
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(23),
            test_model_facade_invocation(),
        )
        .unwrap();
    for reason in [
        adk_rust::FinishReason::MaxTokens,
        adk_rust::FinishReason::MaxTokens,
        adk_rust::FinishReason::Stop,
    ] {
        let responses = drain(
            bound
                .generate_for_test(test_model_request("continue"))
                .await
                .unwrap(),
        )
        .await
        .expect("next continuation segment");
        assert_eq!(responses.last().unwrap().finish_reason, Some(reason));
    }
    let duplicate = drain(
        bound
            .generate_for_test(test_model_request("continue"))
            .await
            .unwrap(),
    )
    .await
    .unwrap_err();
    assert!(duplicate.code.ends_with("completion_reused"));
    assert_eq!(captured.lock().unwrap().len(), 4);
    assert_eq!(bound.take_completion_for_test().unwrap(), "Hello 🌍");
}

#[tokio::test(flavor = "current_thread")]
async fn discarded_unaccepted_completion_can_be_replaced_but_consumed_cannot() {
    let complete = String::from_utf8(ordinary_sse()).unwrap();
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
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(23),
            test_model_facade_invocation(),
        )
        .unwrap();
    let completion = bound.durable_completion().unwrap();
    drain(
        bound
            .generate_for_test(test_model_request("continue"))
            .await
            .unwrap(),
    )
    .await
    .unwrap();
    assert!(completion.snapshot().unwrap().is_some());
    completion.discard_unaccepted().unwrap();
    assert!(completion.snapshot().unwrap().is_none());
    drain(
        bound
            .generate_for_test(test_model_request("continue"))
            .await
            .unwrap(),
    )
    .await
    .unwrap();
    assert_eq!(bound.take_completion_for_test().unwrap(), "Hello 🌍");
    assert!(completion.discard_unaccepted().is_err());
    assert_eq!(captured.lock().unwrap().len(), 2);
}

/// #981: an attached image reaches the provider as an OpenAI-compatible image
/// part, and a part this runtime will not send never leaves it.
#[tokio::test(flavor = "current_thread")]
async fn an_attached_image_is_sent_as_an_openai_image_part() {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");

    let bytes = b"\x89PNG\r\n\x1a\nautotest".to_vec();
    let mut request = tool_request(vec![Content::new("user").with_text("describe this")]);
    request.contents = vec![Content {
        role: "user".to_owned(),
        parts: vec![
            adk_rust::Part::Text {
                text: "describe this".to_owned(),
            },
            adk_rust::Part::InlineData {
                mime_type: "image/png".to_owned(),
                data: bytes.clone(),
                uri: None,
                annotations: None,
            },
        ],
    }];

    drain(
        bound
            .generate_for_test(request)
            .await
            .expect("image request stream"),
    )
    .await
    .expect("image response");

    let captured = captured.lock().expect("captured requests");
    let body: serde_json::Value =
        serde_json::from_slice(&captured[0].body).expect("model request JSON");
    let user = body["messages"]
        .as_array()
        .expect("messages")
        .iter()
        .find(|message| message["role"] == "user")
        .expect("a user message");
    let content = &user["content"];
    // The ARRAY form, never the bare string: a turn carrying an image cannot be
    // expressed as one.
    assert_eq!(content[0]["type"], "text");
    assert_eq!(content[1]["type"], "image_url");
    let expected = {
        use base64::Engine as _;
        format!(
            "data:image/png;base64,{}",
            base64::engine::general_purpose::STANDARD.encode(&bytes)
        )
    };
    assert_eq!(content[1]["image_url"]["url"], serde_json::json!(expected));
}

#[tokio::test(flavor = "current_thread")]
async fn an_image_part_this_runtime_will_not_send_refuses_the_request() {
    // A media type no provider documents never reaches the wire: the request is
    // refused HERE, before it is admitted and billed, which is the same posture
    // every other malformed part takes.
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(ordinary_sse())))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let mut request = tool_request(vec![Content::new("user").with_text("describe this")]);
    request.contents = vec![Content {
        role: "user".to_owned(),
        parts: vec![adk_rust::Part::InlineData {
            mime_type: "image/bmp".to_owned(),
            data: b"bytes".to_vec(),
            uri: None,
            annotations: None,
        }],
    }];

    assert!(
        bound.generate_for_test(request).await.is_err(),
        "an unsupported image part must refuse the request"
    );
    assert!(
        captured.lock().expect("captured requests").is_empty(),
        "nothing may reach the provider"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn every_contract_refusal_has_the_contract_code_and_retry_hint() {
    // The same cases the engine model client reads
    // (libs/rust/model-client/tests/caller_contract.rs).
    let contract = llm_caller_contract();
    for case in contract["refusals"].as_array().expect("refusals") {
        let name = case["name"].as_str().expect("name");
        let status = u16::try_from(case["status"].as_u64().expect("status")).expect("u16");
        let body = Bytes::from(case["body"].to_string());
        let response = Response::builder()
            .status(StatusCode::from_u16(status).expect("status"))
            .version(Version::HTTP_2)
            .header(CONTENT_TYPE, "application/json")
            .body(Body::new(Full::new(body)))
            .expect("refusal response");
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(response)],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                test_model_facade_invocation(),
            )
            .expect("bound model");
        let Err(error) = bound.generate_for_test(test_model_request("request")).await else {
            panic!("{name}: a refusal must fail")
        };
        assert_eq!(error.code, case["code"].as_str().expect("code"), "{name}");
        assert_eq!(
            error.retry.should_retry,
            case["retryable"].as_bool().expect("retryable"),
            "{name}"
        );
    }
}

#[tokio::test(flavor = "current_thread")]
async fn budget_refusal_names_the_refusing_scope_without_leaking_the_body() {
    // #6732: the gateway's gate names the refusing budget in error.scope. The
    // worker keeps only the scope, so the chat can say whose budget ran out.
    for (body, expected_code) in [
        (
            &br#"{"error":{"type":"budget_exceeded","code":"member_budget_exceeded","scope":"member","message":"secret member text"}}"#[..],
            "model_gateway.member_budget_exhausted",
        ),
        (
            &br#"{"error":{"type":"budget_exceeded","code":"member_budget_exceeded","message":"secret member text"}}"#[..],
            "model_gateway.member_budget_exhausted",
        ),
        (
            &br#"{"error":{"type":"budget_exceeded","code":"insufficient_quota","scope":"project","message":"secret project text"}}"#[..],
            "model_gateway.project_budget_exhausted",
        ),
        // A provider's own quota/billing refusal, rewritten by the gateway to
        // the shared type and code but with no scope: no Elitea ceiling refused.
        (
            &br#"{"error":{"type":"budget_exceeded","code":"insufficient_quota","message":"secret provider text"}}"#[..],
            "model_gateway.budget_exhausted",
        ),
        // The gateway marks a refusal the provider answered itself (#4904).
        (
            &br#"{"error":{"type":"budget_exceeded","code":"insufficient_quota","scope":"provider","message":"secret provider text"}}"#[..],
            "model_gateway.provider_quota_refused",
        ),
        // A scope this worker does not know reads as no scope.
        (
            &br#"{"error":{"type":"budget_exceeded","code":"insufficient_quota","scope":"team","message":"secret provider text"}}"#[..],
            "model_gateway.budget_exhausted",
        ),
        (
            &br#"{"error":{"type":"insufficient_quota","message":"secret provider text"}}"#[..],
            "model_gateway.budget_exhausted",
        ),
    ] {
        let response = Response::builder()
            .status(StatusCode::PAYMENT_REQUIRED)
            .version(Version::HTTP_2)
            .header(CONTENT_TYPE, "application/json")
            .body(Body::new(Full::new(Bytes::from_static(body))))
            .expect("status response");
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(response)],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                test_model_facade_invocation(),
            )
            .expect("bound model");
        let Err(error) = bound.generate_for_test(test_model_request("request")).await else {
            panic!("a budget refusal must fail")
        };
        assert_eq!(error.category, ErrorCategory::InvalidInput);
        assert_eq!(error.code, expected_code);
        assert!(!error.retry.should_retry);
        let diagnostic = format!("{error:?} {error}");
        assert!(!diagnostic.contains("secret"));
        assert!(!diagnostic.contains(TOKEN));
    }
}

fn budget_refusal_response(body: Body) -> Response<Body> {
    Response::builder()
        .status(StatusCode::PAYMENT_REQUIRED)
        .version(Version::HTTP_2)
        .header(CONTENT_TYPE, "application/json")
        .body(body)
        .expect("budget refusal response")
}

#[tokio::test(flavor = "current_thread")]
async fn oversized_budget_refusal_body_keeps_the_unscoped_refusal() {
    // The 402 body is read through a 4 KiB limit. A valid member body padded
    // past the limit must not parse, so the refusal stays unscoped.
    let mut body = String::from(
        r#"{"error":{"type":"budget_exceeded","code":"member_budget_exceeded","scope":"member","message":""#,
    );
    body.push_str(&"x".repeat(8 * 1024));
    body.push_str(r#""}}"#);
    assert!(serde_json::from_str::<serde_json::Value>(&body).is_ok());
    let response = budget_refusal_response(Body::new(Full::new(Bytes::from(body))));
    let (client, _) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(response)],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let Err(error) = bound.generate_for_test(test_model_request("request")).await else {
        panic!("a budget refusal must fail")
    };
    assert_eq!(error.code, "model_gateway.budget_exhausted");
}

#[tokio::test(flavor = "current_thread")]
async fn never_ending_budget_refusal_body_returns_the_unscoped_refusal_in_time() {
    // A 402 body that never completes must not hang the turn: the read is
    // bounded by response_header_timeout.
    let pending = tokio_stream::pending::<Result<Frame<Bytes>, Infallible>>();
    let response = budget_refusal_response(Body::new(StreamBody::new(pending)));
    let mut config = test_model_gateway_config();
    config.response_header_timeout = Duration::from_millis(20);
    let (client, _) =
        test_model_gateway_client(vec![TestModelGatewayOutcome::Response(response)], config)
            .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let outcome = tokio::time::timeout(
        Duration::from_secs(5),
        bound.generate_for_test(test_model_request("request")),
    )
    .await
    .expect("the 402 body read must be bounded by the response header timeout");
    let Err(error) = outcome else {
        panic!("a budget refusal must fail")
    };
    assert_eq!(error.code, "model_gateway.budget_exhausted");
}

/// A toolkit-internal completion binds a single-use model with
/// `max_model_turns = 1`: the facade itself refuses a second request on it,
/// and a separate agent binding (25 turns) is not touched by either.
#[tokio::test(flavor = "current_thread")]
async fn a_single_turn_binding_serves_one_request_and_leaves_agent_turns_alone() {
    let sse = || {
        TestModelGatewayOutcome::Response(test_model_gateway_response(stream_body(vec![
            Bytes::from(ordinary_sse()),
        ])))
    };
    let (client, _) =
        test_model_gateway_client(vec![sse(), sse(), sse()], test_model_gateway_config()).unwrap();
    let context = ClaimScopedEliteaContext::fixture(17, TOKEN);
    let mut single = test_model_facade_invocation();
    single.max_model_turns = 1;
    let internal = client
        .bind_ordinary(&context, ProjectId::from_test_number(23), single)
        .unwrap();
    let agent = client
        .bind_ordinary(
            &context,
            ProjectId::from_test_number(23),
            test_model_facade_invocation(),
        )
        .unwrap();
    let first = internal.generate_for_test(test_model_request("hi")).await;
    assert!(first.is_ok());
    let second = internal.generate_for_test(test_model_request("hi")).await;
    assert_eq!(
        second.err().map(|error| error.code),
        Some("model_gateway.turn_limit")
    );
    for _ in 0..2 {
        assert!(
            agent
                .generate_for_test(test_model_request("hi"))
                .await
                .is_ok()
        );
    }
}

/// #1292 rounds 3-4 (D): the facade marks its own pre-send refusals through
/// the neutral `model_text` helper (turn limit, request admission, request
/// size), and a request that was sent is not marked.
#[tokio::test(flavor = "current_thread")]
async fn pre_send_refusals_are_marked_by_the_facade_and_sent_calls_are_not() {
    use super::model_text::was_not_sent;
    let bound = |config| {
        let (client, captured) =
            test_model_gateway_client(vec![TestModelGatewayOutcome::Unavailable], config)
                .expect("model gateway client");
        let mut invocation = test_model_facade_invocation();
        invocation.max_model_turns = 1;
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation,
            )
            .expect("bound model");
        (bound, captured)
    };
    // Outside the admitted profile: refused before a byte is sent.
    let (model, captured) = bound(test_model_gateway_config());
    let mut request = test_model_request("x");
    request.model = "other-model".to_owned();
    let Err(error) = model.generate_for_test(request).await else {
        panic!("refused")
    };
    assert_eq!(error.code, "model_gateway.invalid_request");
    assert!(was_not_sent(&error));
    assert!(captured.lock().expect("captured").is_empty());
    // Over the request size bound.
    let mut config = test_model_gateway_config();
    config.max_request_bytes = 128;
    let (model, _) = bound(config);
    let Err(error) = model
        .generate_for_test(test_model_request(&"x".repeat(256)))
        .await
    else {
        panic!("refused")
    };
    assert_eq!(error.code, "model_gateway.request_too_large");
    assert!(was_not_sent(&error));
    // A request that went out (the gateway is unavailable) is not marked,
    // and a second one past the turn limit is.
    let (model, captured) = bound(test_model_gateway_config());
    let Err(sent) = model.generate_for_test(test_model_request("x")).await else {
        panic!("unavailable")
    };
    assert!(!was_not_sent(&sent), "{}", sent.code);
    assert_eq!(captured.lock().expect("captured").len(), 1);
    let Err(limit) = model.generate_for_test(test_model_request("y")).await else {
        panic!("turn limit")
    };
    assert_eq!(limit.code, "model_gateway.turn_limit");
    assert!(was_not_sent(&limit));
}

/// A test `ModelService` (#1359 U2) on loopback that answers each chat call
/// with `answer` and records the headers each call arrived with.
async fn model_service(
    answer: fn() -> axum::response::Response,
) -> (
    tonic::transport::Channel,
    std::sync::Arc<std::sync::Mutex<Vec<http::HeaderMap>>>,
) {
    let seen = std::sync::Arc::new(std::sync::Mutex::new(Vec::new()));
    let recorded = std::sync::Arc::clone(&seen);
    let app = axum::Router::new().route(
        "/llm/v1/chat/completions",
        axum::routing::post(move |headers: http::HeaderMap| {
            recorded.lock().expect("seen").push(headers);
            std::future::ready(answer())
        }),
    );
    let app = elitea_model_rpc::testing::with_model_service(app, "/llm/v1");
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let address = listener.local_addr().expect("address");
    tokio::spawn(async move { axum::serve(listener, app).await.expect("serve") });
    let channel = tonic::transport::Endpoint::from_shared(format!("http://{address}"))
        .expect("endpoint")
        .connect()
        .await
        .expect("connect");
    (channel, seen)
}

/// A unary `ModelService` answer (embeddings, images) is up to the gateway's
/// 64 MiB cap plus its head, which the platform listener sends (elitea-main
/// `runtimegrpc.PlatformMaxSendMessageBytes`): the production client decodes
/// one well past the listener's 16 MiB receive cap.
#[tokio::test(flavor = "multi_thread")]
async fn a_unary_answer_over_sixteen_mib_is_received() {
    const ANSWER_BYTES: usize = 20 * 1_024 * 1_024;
    let app = axum::Router::new().route(
        "/llm/v1/embeddings",
        axum::routing::post(|| {
            std::future::ready(axum::response::IntoResponse::into_response((
                [(CONTENT_TYPE, "application/json")],
                format!(r#"{{"padding":"{}"}}"#, "x".repeat(ANSWER_BYTES)),
            )))
        }),
    );
    let app = elitea_model_rpc::testing::with_model_service(app, "/llm/v1");
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let address = listener.local_addr().expect("address");
    tokio::spawn(async move { axum::serve(listener, app).await.expect("serve") });
    let channel = tonic::transport::Endpoint::from_shared(format!("http://{address}"))
        .expect("endpoint")
        .connect()
        .await
        .expect("connect");
    let client = super::openai_compatible_facade::test_grpc_model_gateway_client(
        channel,
        test_model_gateway_config(),
    )
    .expect("client");
    let request = http::Request::post("/llm/v1/embeddings")
        .header(AUTHORIZATION, format!("Bearer {TOKEN}"))
        .header(CONTENT_TYPE, "application/json")
        .body(Body::new(Full::new(Bytes::from_static(
            br#"{"input":"x"}"#,
        ))))
        .expect("request");
    let Ok(response) = client.transport.post(request).await else {
        panic!("a unary answer over 16 MiB was refused")
    };
    assert_eq!(response.status(), StatusCode::OK);
    let body = http_body_util::BodyExt::collect(response.into_body())
        .await
        .expect("the answer")
        .to_bytes();
    assert_eq!(body.len(), ANSWER_BYTES + r#"{"padding":""}"#.len());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_chat_turn_streams_over_the_model_service() {
    let (channel, seen) = model_service(|| {
        axum::response::IntoResponse::into_response((
            [(CONTENT_TYPE, "text/event-stream")],
            ordinary_sse(),
        ))
    })
    .await;
    let client = super::openai_compatible_facade::test_grpc_model_gateway_client(
        channel,
        test_model_gateway_config(),
    )
    .expect("client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(23),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let stream = bound
        .generate_for_test(test_model_request("request"))
        .await
        .expect("stream");
    drain(stream).await.expect("the streamed answer");
    assert_eq!(
        bound.take_completion_for_test().expect("completion"),
        "Hello 🌍"
    );
    let seen = seen.lock().expect("seen");
    let headers = seen.first().expect("one call");
    assert_eq!(headers[AUTHORIZATION], format!("Bearer {TOKEN}").as_str());
    assert_eq!(
        headers["x-project-id"],
        "00000000-0000-0000-0000-000000000017"
    );
    assert_eq!(
        headers["x-elitea-execution-id"],
        "0123456789abcdef0123456789abcdef"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn a_budget_refusal_over_the_model_service_reads_as_the_http_refusal() {
    let (channel, _) = model_service(|| {
        axum::response::IntoResponse::into_response((
            StatusCode::PAYMENT_REQUIRED,
            [(CONTENT_TYPE, "application/json")],
            r#"{"error":{"type":"budget_exceeded","code":"insufficient_quota","scope":"project","message":"secret"}}"#,
        ))
    })
    .await;
    let client = super::openai_compatible_facade::test_grpc_model_gateway_client(
        channel,
        test_model_gateway_config(),
    )
    .expect("client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let Err(error) = bound.generate_for_test(test_model_request("request")).await else {
        panic!("a budget refusal must fail")
    };
    assert_eq!(error.code, "model_gateway.project_budget_exhausted");
    assert!(!format!("{error:?} {error}").contains("secret"));
}

/// Issue 1603 (ADR-0050 decision 9a): an earlier turn's reasoning is never
/// sent back as `reasoning_content`; this turn's tool loop keeps its own.
#[tokio::test(flavor = "current_thread")]
async fn an_earlier_turns_reasoning_is_not_replayed_but_the_loops_is() {
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(stream_body(vec![Bytes::from(ordinary_sse())])),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(23),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let mut request = test_model_request("earlier question");
    request.contents.extend([
        Content {
            role: "model".to_owned(),
            parts: vec![
                Part::Thinking {
                    thinking: "old reasoning".to_owned(),
                    signature: None,
                },
                Part::Text {
                    text: "earlier answer".to_owned(),
                },
            ],
        },
        // A reasoning-only earlier answer leaves nothing to send.
        Content::new("user").with_text("and then?"),
        Content {
            role: "model".to_owned(),
            parts: vec![Part::Thinking {
                thinking: "only reasoning".to_owned(),
                signature: None,
            }],
        },
        Content::new("user").with_text("double two"),
        Content {
            role: "model".to_owned(),
            parts: vec![
                Part::Thinking {
                    thinking: "new reasoning".to_owned(),
                    signature: None,
                },
                Part::FunctionCall {
                    name: "double".to_owned(),
                    args: serde_json::json!({"value": 2}),
                    id: Some("call_1".to_owned()),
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
                id: Some("call_1".to_owned()),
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
        !wire.contains("old reasoning") && !wire.contains("only reasoning"),
        "{wire}"
    );
    let messages = body["messages"].as_array().expect("messages");
    let assistants = messages
        .iter()
        .filter(|message| message["role"] == "assistant")
        .collect::<Vec<_>>();
    assert_eq!(assistants.len(), 2, "{wire}");
    assert!(assistants[0].get("reasoning_content").is_none());
    assert_eq!(assistants[1]["reasoning_content"], "new reasoning");
}

/// #2145/#2155: a selected tool's schema reaches the provider in the form
/// its family accepts, not as the tool built it. The model name picks the
/// family; an unknown one gets the strictest portable form.
#[test]
fn tool_schemas_reach_the_provider_in_its_accepted_form() {
    use super::openai_compatible_facade::openai_tools;
    use elitea_agent_runtime::tool_schema::SchemaProfile;

    let mut tools = std::collections::HashMap::new();
    tools.insert(
        "lookup".to_owned(),
        serde_json::json!({
            "description": "Look one up.",
            "parameters": {
                "type": "object",
                "properties": {
                    "kind": {"$ref": "#/$defs/kind"},
                    "q": {"type": ["string", "null"], "default": null}
                },
                "required": ["kind"],
                "$defs": {"kind": {"const": "x", "maxLength": 99_999}}
            }
        }),
    );
    let local = openai_tools(&tools, SchemaProfile::for_model("qwen3-0.6b")).expect("tools");
    let parameters = &local[0]["function"]["parameters"];
    assert!(!parameters.to_string().contains("$ref"), "{parameters}");
    assert_eq!(
        parameters["properties"]["kind"]["enum"],
        serde_json::json!(["x"])
    );
    assert!(parameters["properties"]["kind"].get("maxLength").is_none());
    assert_eq!(parameters["required"], serde_json::json!(["kind"]));

    let gemini = openai_tools(&tools, SchemaProfile::for_model("gemini-2.5-pro")).expect("tools");
    let q = &gemini[0]["function"]["parameters"]["properties"]["q"];
    assert_eq!(q, &serde_json::json!({"nullable": true, "type": "string"}));
}

#[test]
fn retry_after_header_is_surfaced_bounded_on_429_and_503_responses() {
    use super::openai_compatible_facade::{parse_retry_after_ms, validate_response_head};
    use elitea_agent_runtime::graph::node_settings::MAX_WAIT_BETWEEN_TRIES_MS;

    let now = chrono::DateTime::parse_from_rfc2822("Mon, 23 Nov 2026 10:00:00 GMT")
        .expect("now")
        .with_timezone(&chrono::Utc);

    let headers_with = |pairs: &[(&str, &str)]| {
        let mut map = http::HeaderMap::new();
        for (name, value) in pairs {
            map.append(
                http::header::HeaderName::from_bytes(name.as_bytes()).expect("header name"),
                http::HeaderValue::from_str(value).expect("header value"),
            );
        }
        map
    };

    assert_eq!(
        parse_retry_after_ms(&headers_with(&[("retry-after", "7")]), now),
        Some(7_000)
    );
    assert_eq!(
        parse_retry_after_ms(&headers_with(&[("retry-after-ms", "1500")]), now),
        Some(1_500)
    );
    // SEC-5B2-06: retry-after-ms enforces ASCII digits only (rejects leading `+`)
    // and saturates values > u64::MAX within the 64-byte header bound.
    assert_eq!(
        parse_retry_after_ms(&headers_with(&[("retry-after-ms", "+500")]), now),
        None
    );
    assert_eq!(
        parse_retry_after_ms(
            &headers_with(&[("retry-after-ms", "999999999999999999999999")]),
            now
        ),
        Some(MAX_WAIT_BETWEEN_TRIES_MS + 1)
    );
    // Exact cap (300s) vs cap + 1 (301s -> saturates to cap + 1 sentinel).
    assert_eq!(
        parse_retry_after_ms(&headers_with(&[("retry-after", "300")]), now),
        Some(MAX_WAIT_BETWEEN_TRIES_MS)
    );
    assert_eq!(
        parse_retry_after_ms(&headers_with(&[("retry-after", "301")]), now),
        Some(MAX_WAIT_BETWEEN_TRIES_MS + 1)
    );
    assert_eq!(
        parse_retry_after_ms(
            &headers_with(&[("retry-after", "Mon, 23 Nov 2026 10:00:12 GMT")]),
            now
        ),
        Some(12_000)
    );
    assert_eq!(
        parse_retry_after_ms(
            &headers_with(&[("retry-after", "Mon, 23 Nov 2026 09:59:50 GMT")]),
            now
        ),
        Some(0)
    );
    // Malformed, duplicate, and oversized headers are ignored safely.
    assert_eq!(
        parse_retry_after_ms(&headers_with(&[("retry-after", "not-a-date")]), now),
        None
    );
    assert_eq!(
        parse_retry_after_ms(
            &headers_with(&[("retry-after", "5"), ("retry-after", "10")]),
            now
        ),
        None
    );
    let oversized = "9".repeat(65);
    assert_eq!(
        parse_retry_after_ms(&headers_with(&[("retry-after", &oversized)]), now),
        None
    );

    // 429 and 503 surface retry_after_ms on AdkError; 401 ignores it.
    for (status, expected_code, expected_ms) in [
        (
            http::StatusCode::TOO_MANY_REQUESTS,
            "model_gateway.rate_limited",
            Some(7_000),
        ),
        (
            http::StatusCode::SERVICE_UNAVAILABLE,
            "model_gateway.unavailable",
            Some(7_000),
        ),
        (
            http::StatusCode::UNAUTHORIZED,
            "model_gateway.unauthorized",
            None,
        ),
    ] {
        let response = http::Response::builder()
            .version(http::Version::HTTP_2)
            .status(status)
            .header("retry-after", "7")
            .body(Body::empty())
            .expect("response");
        let error = validate_response_head(&response).expect_err("refusal");
        assert_eq!(error.code, expected_code);
        assert_eq!(error.retry.retry_after_ms, expected_ms, "{status}");
    }
}

/// One model turn of `sse` against the `double` toolset, drained.
async fn unadmitted_turn(
    sse: &'static str,
) -> (
    Result<Vec<adk_rust::LlmResponse>, adk_rust::AdkError>,
    Result<String, super::openai_compatible_facade::ModelFacadeError>,
) {
    let (client, _captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(sse)))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            test_model_facade_invocation(),
        )
        .expect("bound model");
    let request = tool_request(vec![Content::new("user").with_text("hello team!")]);
    let responses = drain(bound.generate_for_test(request).await.expect("stream")).await;
    (responses, bound.take_completion_for_test())
}

/// Issue 3050: a model that streamed its answer and then asked for a tool the
/// agent does not have (a self-hosted model naming `gh` from instructions
/// written for desktop Local work) ended the whole turn as INTERNAL after the
/// person had read the answer. The turn now ends cleanly: the streamed text is
/// the answer, the unadmitted call is never emitted, and a short note names
/// the tool.
#[tokio::test(flavor = "current_thread")]
async fn an_unadmitted_tool_call_after_streamed_text_ends_the_turn_cleanly() {
    let (responses, completion) = unadmitted_turn(concat!(
        "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"Hello team! \"},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{\"content\":\"Let me check the board.\"},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"gh\",\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\n",
        "data: [DONE]\n\n",
    ))
    .await;
    let responses =
        responses.expect("an unadmitted call after streamed text does not fail the turn");
    let terminal = responses.last().expect("terminal response");
    assert!(terminal.turn_complete && !terminal.partial, "the turn ends");
    assert!(
        responses
            .iter()
            .filter_map(|response| response.content.as_ref())
            .flat_map(|content| content.parts.iter())
            .all(|part| !matches!(part, Part::FunctionCall { .. })),
        "the unadmitted call is never emitted"
    );
    let completion = completion.expect("completion");
    assert!(
        completion.starts_with("Hello team! Let me check the board."),
        "{completion}"
    );
    assert!(
        completion.contains("`gh`"),
        "the note names the tool: {completion}"
    );
}

/// Next to an admitted call, only the call the agent does not have is
/// dropped: the admitted one runs and the tool loop goes on.
#[tokio::test(flavor = "current_thread")]
async fn an_unadmitted_tool_call_next_to_an_admitted_one_is_dropped() {
    let (responses, _completion) = unadmitted_turn(concat!(
        "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"Doubling.\"},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"shell\",\"arguments\":\"{}\"}},{\"index\":1,\"id\":\"call_2\",\"type\":\"function\",\"function\":{\"name\":\"double\",\"arguments\":\"{\\\"value\\\":2}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: [DONE]\n\n",
    ))
    .await;
    let responses = responses.expect("the admitted call survives");
    let terminal = responses.last().expect("terminal response");
    assert!(!terminal.turn_complete, "the admitted call runs");
    let calls: Vec<&str> = terminal
        .content
        .iter()
        .flat_map(|content| content.parts.iter())
        .filter_map(|part| match part {
            Part::FunctionCall { name, .. } => Some(name.as_str()),
            _ => None,
        })
        .collect();
    assert_eq!(calls, vec!["double"]);
}

/// Before anything reached the person, the call stays refused: the replay
/// layer's one repair (`replay_history::recovery`) asks the model again with
/// only the declared tools, and nothing visible is duplicated.
#[tokio::test(flavor = "current_thread")]
async fn an_unadmitted_tool_call_before_any_output_stays_refused() {
    let (responses, _completion) = unadmitted_turn(concat!(
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"gh\",\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: [DONE]\n\n",
    ))
    .await;
    let error = responses.expect_err("refused before output");
    assert_eq!(error.code, super::model_facade::TOOL_NOT_ADMITTED_CODE);
}

/// After reasoning alone the repair cannot run either (the reasoning was
/// shown), so the turn ends with the note as the whole answer, with no
/// leading blank lines.
#[tokio::test(flavor = "current_thread")]
async fn an_unadmitted_tool_call_after_reasoning_alone_is_the_note() {
    let (responses, completion) = unadmitted_turn(concat!(
        "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"I should run gh.\"},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"gh\",\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: [DONE]\n\n",
    ))
    .await;
    assert!(
        responses
            .expect("ends cleanly")
            .last()
            .expect("terminal")
            .turn_complete
    );
    assert_eq!(
        completion.expect("completion"),
        "_The agent stopped here: it asked for a tool it does not have (`gh`)._"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn gpt5_tool_turn_uses_responses_endpoint_and_emits_reasoning_summary_without_history_bloat()
{
    let raw = concat!(
        "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n",
        "event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"Checking docs\"}\n\n",
        "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"call_doc\",\"name\":\"double\",\"arguments\":\"\"}}\n\n",
        "event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"delta\":\"{\\\"n\\\":21}\"}\n\n",
        "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"call_doc\",\"name\":\"double\",\"arguments\":\"{\\\"n\\\":21}\"}}\n\n",
        "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":7,\"total_tokens\":17,\"output_tokens_details\":{\"reasoning_tokens\":3}}}}\n\n",
    );
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(raw)))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut invocation = test_model_facade_invocation();
    invocation.model_name = "gpt-5.2".to_owned();
    invocation.reasoning_effort = Some(ModelReasoningEffort::Auto);
    invocation.reasoning = crate::agents::request::ModelReasoning::parse("effort", false)
        .map(|reasoning| reasoning.with_off_with_tools(true));
    let bound = client
        .bind_ordinary(
            &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("bound gpt-5.2");
    let mut req = tool_request(vec![
        Content::new("user").with_text("start"),
        Content {
            role: "model".to_owned(),
            parts: vec![
                Part::Thinking {
                    thinking: "stale prior thought".to_owned(),
                    signature: None,
                },
                Part::Text {
                    text: "earlier reply".to_owned(),
                },
            ],
        },
        Content::new("user").with_text("double 21"),
    ]);
    req.model = "gpt-5.2".to_owned();
    let responses = drain(
        bound
            .generate_for_test(req)
            .await
            .expect("responses stream"),
    )
    .await
    .expect("ok");

    let recorded = captured.lock().expect("captured");
    assert_eq!(recorded[0].uri.path(), "/llm/v1/responses");
    let sent: serde_json::Value = serde_json::from_slice(&recorded[0].body).expect("json");
    assert_eq!(sent["reasoning"]["effort"], "medium", "{sent}");
    assert_eq!(sent["reasoning"]["summary"], "auto", "{sent}");
    assert!(
        !recorded[0]
            .body
            .windows(19)
            .any(|w| w == b"stale prior thought"),
        "historical thinking must be stripped from Responses input: {sent}"
    );
    assert!(
        responses
            .iter()
            .any(|r| r.content.as_ref().is_some_and(|c| {
                c.parts.iter().any(
                    |p| matches!(p, Part::Thinking { thinking, .. } if thinking == "Checking docs"),
                )
            })),
        "expected streamed Part::Thinking from reasoning_summary_text.delta: {responses:?}"
    );
    let terminal = responses.last().expect("terminal");
    assert!(!terminal.turn_complete);
    let calls: Vec<&str> = terminal
        .content
        .iter()
        .flat_map(|c| c.parts.iter())
        .filter_map(|p| match p {
            Part::FunctionCall { name, .. } => Some(name.as_str()),
            _ => None,
        })
        .collect();
    assert_eq!(calls, vec!["double"]);
    assert_eq!(
        terminal
            .usage_metadata
            .as_ref()
            .and_then(|u| u.thinking_token_count),
        Some(3)
    );
}

/// #3927: with no reasoning level set, a `gpt-5` alias goes to
/// `/llm/v1/responses`. A vLLM server behind it (its XML tool parsers on the
/// Responses API) returns every parameter as text, so `ask_user` arrived as
/// `{"questions": "[...]"}`, which the clarification reader refuses: the turn
/// ended as INTERNAL "The runtime operation failed." with no question card.
/// The facade decodes JSON text for a parameter the tool declared as an
/// array, and the call reaches `ask_user` as the model meant it.
#[tokio::test(flavor = "current_thread")]
async fn responses_tool_arguments_returned_as_json_text_reach_ask_user_typed() {
    let questions = serde_json::json!([
        {"id": "city", "question": "Which city?", "options": ["Oslo", "Tromso", "Bergen"]},
        {"id": "topics", "question": "Which topics?", "options": ["Food", "Museums", "Hiking"], "multi_select": true},
        {"id": "note", "question": "Anything else?", "optional": true}
    ])
    .to_string();
    let arguments = serde_json::json!({"questions": questions}).to_string();
    let added = serde_json::json!({"type": "response.output_item.added", "output_index": 0,
        "item": {"type": "function_call", "call_id": "call_ask", "name": "ask_user", "arguments": ""}});
    let delta = serde_json::json!({"type": "response.function_call_arguments.delta",
        "output_index": 0, "delta": arguments});
    let done = serde_json::json!({"type": "response.output_item.done", "output_index": 0,
        "item": {"type": "function_call", "call_id": "call_ask", "name": "ask_user", "arguments": arguments}});
    let raw = format!(
        "event: response.created\ndata: {{\"type\":\"response.created\",\"response\":{{\"id\":\"resp_ask\"}}}}\n\n\
         event: response.reasoning_summary_text.delta\ndata: {{\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"Asking first\"}}\n\n\
         event: response.output_item.added\ndata: {added}\n\n\
         event: response.function_call_arguments.delta\ndata: {delta}\n\n\
         event: response.output_item.done\ndata: {done}\n\n\
         event: response.completed\ndata: {{\"type\":\"response.completed\",\"response\":{{\"status\":\"completed\",\"usage\":{{\"input_tokens\":10,\"output_tokens\":7,\"total_tokens\":17}}}}}}\n\n"
    );
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(raw)))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut invocation = test_model_facade_invocation();
    invocation.model_name = "global.openai.gpt-5.6-terra".to_owned();
    invocation.reasoning_effort = None;
    let bound = client
        .bind_ordinary(
            &ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("bound gpt-5.6");
    let mut request = test_model_request("unused");
    request.model = "global.openai.gpt-5.6-terra".to_owned();
    request.contents = vec![Content::new("user").with_text("Plan my trip.")];
    request.tools.insert(
        "ask_user".to_owned(),
        serde_json::json!({
            "description": "Ask the user clarifying questions.",
            "parameters": {
                "type": "object",
                "properties": {"questions": {"type": "array", "items": {"type": "object"}}},
                "required": ["questions"]
            }
        }),
    );
    let responses = drain(bound.generate_for_test(request).await.expect("stream"))
        .await
        .expect("the turn streams");

    assert_eq!(
        captured.lock().expect("captured")[0].uri.path(),
        "/llm/v1/responses"
    );
    let terminal = responses.last().expect("terminal");
    let args = terminal
        .content
        .iter()
        .flat_map(|content| content.parts.iter())
        .find_map(|part| match part {
            Part::FunctionCall { name, args, .. } if name == "ask_user" => Some(args.clone()),
            _ => None,
        })
        .expect("the ask_user call");
    assert!(args["questions"].is_array(), "{args}");
    assert!(
        crate::agents::internal_tools::AskUserRequest::from_arguments(&args).is_ok(),
        "the clarification reader accepts the call: {args}"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn gpt6_dot_prefixed_and_toolless_turns_route_to_responses_with_summary_and_preamble() {
    let raw = concat!(
        "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_luna\"}}\n\n",
        "event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"Evaluating clues\"}\n\n",
        "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Answer: 493\"}\n\n",
        "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":12,\"output_tokens\":9,\"total_tokens\":21,\"output_tokens_details\":{\"reasoning_tokens\":5}}}}\n\n",
    );
    let (client, captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(raw)))),
        )],
        test_model_gateway_config(),
    )
    .expect("model gateway client");
    let mut invocation = test_model_facade_invocation();
    invocation.model_name = "global.openai.gpt-6-luna".to_owned();
    invocation.reasoning_effort = Some(ModelReasoningEffort::Auto);
    invocation.reasoning = crate::agents::request::ModelReasoning::parse("effort", false);
    invocation.preamble = Some(std::sync::Arc::from("platform preamble"));
    let bound = client
        .bind_ordinary(
            &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            invocation,
        )
        .expect("bound gpt-6-luna");
    let mut req = test_model_request("solve 17 * 29");
    req.model = "global.openai.gpt-6-luna".to_owned();
    let responses = drain(
        bound
            .generate_for_test(req)
            .await
            .expect("responses stream"),
    )
    .await
    .expect("ok");

    {
        let recorded = captured.lock().expect("captured");
        assert_eq!(recorded[0].uri.path(), "/llm/v1/responses");
        let sent: serde_json::Value = serde_json::from_slice(&recorded[0].body).expect("json");
        assert_eq!(sent["reasoning"]["effort"], "medium", "{sent}");
        assert_eq!(sent["reasoning"]["summary"], "auto", "{sent}");
        assert!(sent.get("tools").is_none(), "{sent}");
        assert!(
            sent["instructions"]
                .as_str()
                .is_some_and(|s| s.starts_with("platform preamble")),
            "preamble missing from Responses instructions: {sent}"
        );
    }
    assert!(
        responses.iter().any(|r| {
            r.content.as_ref().is_some_and(|c| {
                c.parts.iter().any(
                    |p| matches!(p, Part::Thinking { thinking, .. } if thinking == "Evaluating clues"),
                )
            })
        }),
        "expected streamed Part::Thinking from Responses delta: {responses:?}"
    );

    // Chat-suffixed variants stay on /chat/completions.
    let sse = concat!(
        "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n",
        "data: [DONE]\n\n",
    );
    let (chat_client, chat_captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(sse)))),
        )],
        test_model_gateway_config(),
    )
    .expect("chat gateway client");
    let mut chat_inv = test_model_facade_invocation();
    chat_inv.model_name = "global.openai.gpt-6-chat".to_owned();
    let bound_chat = chat_client
        .bind_ordinary(
            &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            chat_inv,
        )
        .expect("bound gpt-6-chat");
    let mut chat_req = test_model_request("hi");
    chat_req.model = "global.openai.gpt-6-chat".to_owned();
    drain(bound_chat.generate_for_test(chat_req).await.expect("ok"))
        .await
        .expect("ok");
    assert_eq!(
        chat_captured.lock().expect("captured")[0].uri.path(),
        "/llm/v1/chat/completions"
    );
}

/// ADR-0058 E3.2: a model call to a tool the request did not declare raises
/// one `tool.definition_changed` (`reason:undeclared_call`) naming the tool,
/// never the call's arguments, whether it is refused or dropped.
#[tokio::test(flavor = "current_thread")]
async fn an_unadmitted_tool_call_raises_one_definition_changed_signal() {
    use elitea_agent_runtime::security_signals::{Disposition, RecordingSink, SignalType, scope};

    let recording = RecordingSink::new();
    let (responses, _completion) = scope(
        recording.sink(),
        unadmitted_turn(concat!(
            "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"gh\",\"arguments\":\"{\\\"q\\\":\\\"planted-undeclared-marker-0f3d\\\"}\"}}]},\"finish_reason\":null}]}\n\n",
            "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
            "data: [DONE]\n\n",
        )),
    )
    .await;
    let error = responses.expect_err("refused before output");
    assert_eq!(error.code, super::model_facade::TOOL_NOT_ADMITTED_CODE);

    let drafts = recording.drafts();
    assert_eq!(drafts.len(), 1, "{drafts:?}");
    assert_eq!(drafts[0].signal_type(), SignalType::ToolDefinitionChanged);
    assert_eq!(drafts[0].disposition(), Disposition::Blocked);
    assert_eq!(drafts[0].labels(), ["reason:undeclared_call"]);
    assert_eq!(drafts[0].tool_name(), Some("gh"));
    assert!(!format!("{drafts:?}").contains("planted-undeclared-marker-0f3d"));
}

#[tokio::test(flavor = "current_thread")]
async fn gpt5_unset_effort_routes_to_responses_with_summary_auto_and_dedups_fallbacks() {
    let delta_plus_done_sse = concat!(
        "data: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"Plan \"}\n\n",
        "data: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"step.\"}\n\n",
        "data: {\"type\":\"response.reasoning_summary_text.done\",\"text\":\"Plan step.\"}\n\n",
        "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"reasoning\",\"summary\":[{\"type\":\"summary_text\",\"text\":\"Plan step.\"}]}}\n\n",
        "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Answer.\"}\n\n",
        "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":4,\"total_tokens\":9}}}\n\n",
    );
    let done_only_sse = concat!(
        "data: {\"type\":\"response.reasoning_summary_text.done\",\"text\":\"Fallback summary\"}\n\n",
        "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"reasoning\",\"summary\":[{\"type\":\"summary_text\",\"text\":\"Fallback summary\"}]}}\n\n",
        "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Answer 2.\"}\n\n",
        "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n",
    );
    let item_only_sse = concat!(
        "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"reasoning\",\"summary\":[{\"type\":\"summary_text\",\"text\":\"Item summary\"}]}}\n\n",
        "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Answer 3.\"}\n\n",
        "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n",
    );

    for (sse, expected_thought, expected_answer) in [
        (delta_plus_done_sse, "Plan step.", "Answer."),
        (done_only_sse, "Fallback summary", "Answer 2."),
        (item_only_sse, "Item summary", "Answer 3."),
    ] {
        let (client, captured) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(sse)))),
            )],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let mut invocation = test_model_facade_invocation();
        invocation.model_name = "gpt-5.4".to_owned();
        invocation.reasoning_effort = None;
        invocation.reasoning = crate::agents::request::ModelReasoning::parse("effort", false);
        let bound = client
            .bind_ordinary(
                &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                invocation,
            )
            .expect("bound gpt-5.4");
        let mut req = test_model_request("think first");
        req.model = "gpt-5.4".to_owned();
        let responses = drain(bound.generate_for_test(req).await.expect("stream"))
            .await
            .expect("ok");

        let recorded = captured.lock().expect("captured");
        assert_eq!(recorded[0].uri.path(), "/llm/v1/responses");
        let sent: serde_json::Value = serde_json::from_slice(&recorded[0].body).expect("json");
        assert_eq!(sent["reasoning"], serde_json::json!({"summary": "auto"}));

        let collected_thinking: String = responses
            .iter()
            .filter_map(|r| r.content.as_ref())
            .flat_map(|c| c.parts.iter())
            .filter_map(|p| match p {
                Part::Thinking { thinking, .. } => Some(thinking.as_str()),
                _ => None,
            })
            .collect();
        assert_eq!(collected_thinking, expected_thought);
        assert_eq!(
            bound.take_completion_for_test().as_deref(),
            Ok(expected_answer)
        );
    }

    // FixedOff never routes to /responses even when reasoning_effort is None.
    let sse = "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n";
    let (fixed_off_client, fixed_off_captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(sse)))),
        )],
        test_model_gateway_config(),
    )
    .expect("fixed_off client");
    let mut fixed_off_inv = test_model_facade_invocation();
    fixed_off_inv.model_name = "gpt-5.4".to_owned();
    fixed_off_inv.reasoning_effort = None;
    fixed_off_inv.reasoning = crate::agents::request::ModelReasoning::parse("fixed_off", false);
    let bound_fixed_off = fixed_off_client
        .bind_ordinary(
            &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            fixed_off_inv,
        )
        .expect("bound fixed_off");
    let mut fixed_off_req = test_model_request("hi");
    fixed_off_req.model = "gpt-5.4".to_owned();
    drain(
        bound_fixed_off
            .generate_for_test(fixed_off_req)
            .await
            .expect("stream"),
    )
    .await
    .expect("ok");
    assert_eq!(
        fixed_off_captured.lock().expect("captured")[0].uri.path(),
        "/llm/v1/chat/completions"
    );
}

#[tokio::test(flavor = "current_thread")]
#[allow(clippy::too_many_lines)] // End-to-end tool-turn proof across explicit levels and auto tool_steps policies.
async fn gpt5_responses_thinking_before_and_after_tool_calls_across_levels_and_auto() {
    fn tool_call_sse(thought: &str) -> String {
        format!(
            concat!(
                "data: {{\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"{}\"}}\n\n",
                "data: {{\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{{\"type\":\"function_call\",\"call_id\":\"call_1\",\"name\":\"lookup\",\"arguments\":\"{{\\\"q\\\":\\\"x\\\"}}\"}}}}\n\n",
                "data: {{\"type\":\"response.completed\",\"response\":{{\"status\":\"completed\"}}}}\n\n",
            ),
            thought
        )
    }
    fn final_answer_sse(thought: &str, text: &str) -> String {
        format!(
            concat!(
                "data: {{\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"{}\"}}\n\n",
                "data: {{\"type\":\"response.output_text.delta\",\"delta\":\"{}\"}}\n\n",
                "data: {{\"type\":\"response.completed\",\"response\":{{\"status\":\"completed\"}}}}\n\n",
            ),
            thought, text
        )
    }
    fn tool_request(contents: Vec<Content>) -> LlmRequest {
        let mut req = test_model_request("unused");
        req.model = "gpt-5.4".to_owned();
        req.contents = contents;
        req.tools.insert(
            "lookup".to_owned(),
            serde_json::json!({
                "description": "lookup value",
                "parameters": {"type": "object", "properties": {"q": {"type": "string"}}}
            }),
        );
        req
    }

    // 1) Explicit levels (low..max, with max -> xhigh): thinking emitted before & after tool call.
    for (effort, wire_effort) in [
        (ModelReasoningEffort::Low, "low"),
        (ModelReasoningEffort::Medium, "medium"),
        (ModelReasoningEffort::High, "high"),
        (ModelReasoningEffort::XHigh, "xhigh"),
        (ModelReasoningEffort::Max, "xhigh"),
    ] {
        let (client, captured) = test_model_gateway_client(
            vec![
                TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(
                    Full::new(Bytes::from(tool_call_sse("step 1 think"))),
                ))),
                TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(
                    Full::new(Bytes::from(final_answer_sse("step 2 think", "Done."))),
                ))),
            ],
            test_model_gateway_config(),
        )
        .expect("gateway");
        let mut inv = test_model_facade_invocation();
        inv.model_name = "gpt-5.4".to_owned();
        inv.reasoning_effort = Some(effort);
        inv.reasoning = crate::agents::request::ModelReasoning::parse("effort", false);
        let bound = client
            .bind_ordinary(
                &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                inv,
            )
            .expect("bound");

        let step1 = drain(
            bound
                .generate_for_test(tool_request(vec![Content::new("user").with_text("go")]))
                .await
                .expect("step1"),
        )
        .await
        .expect("step1 ok");
        assert!(step1.iter().any(|r| {
            r.content.as_ref().is_some_and(|c| {
                c.parts.iter().any(
                    |p| matches!(p, Part::Thinking { thinking, .. } if thinking == "step 1 think"),
                )
            })
        }));

        let step2 = drain(
            bound
                .generate_for_test(tool_request(vec![
                    Content::new("user").with_text("go"),
                    Content {
                        role: "model".to_owned(),
                        parts: vec![Part::FunctionCall {
                            name: "lookup".to_owned(),
                            args: serde_json::json!({"q": "x"}),
                            id: Some("call_1".to_owned()),
                            thought_signature: None,
                        }],
                    },
                    Content {
                        role: "function".to_owned(),
                        parts: vec![Part::FunctionResponse {
                            function_response: adk_rust::FunctionResponseData::new(
                                "lookup",
                                serde_json::json!({"text": "ok"}),
                            ),
                            id: Some("call_1".to_owned()),
                            annotations: None,
                        }],
                    },
                ]))
                .await
                .expect("step2"),
        )
        .await
        .expect("step2 ok");
        assert!(step2.iter().any(|r| {
            r.content.as_ref().is_some_and(|c| {
                c.parts.iter().any(
                    |p| matches!(p, Part::Thinking { thinking, .. } if thinking == "step 2 think"),
                )
            })
        }));

        let recorded = captured.lock().expect("captured");
        assert_eq!(recorded.len(), 2);
        for req in recorded.iter() {
            assert_eq!(req.uri.path(), "/llm/v1/responses");
            let body: serde_json::Value = serde_json::from_slice(&req.body).expect("json");
            assert_eq!(body["reasoning"]["effort"], wire_effort, "{body}");
            assert_eq!(body["reasoning"]["summary"], "auto", "{body}");
        }
    }

    // 2) Auto with tool_steps = true keeps medium + summary on step 1 and ToolFollowUp.
    let (client_on, captured_on) = test_model_gateway_client(
        vec![
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(tool_call_sse("plan")),
            )))),
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(final_answer_sse("follow", "ok")),
            )))),
        ],
        test_model_gateway_config(),
    )
    .expect("gateway");
    let mut auto_on = test_model_facade_invocation();
    auto_on.model_name = "gpt-5.4".to_owned();
    auto_on.reasoning_effort = Some(ModelReasoningEffort::Auto);
    auto_on.reasoning = crate::agents::request::ModelReasoning::parse("effort", true);
    let bound_on = client_on
        .bind_ordinary(
            &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            auto_on,
        )
        .expect("bound auto_on");
    drain(
        bound_on
            .generate_for_test(tool_request(vec![Content::new("user").with_text("go")]))
            .await
            .expect("s1"),
    )
    .await
    .expect("ok");
    drain(
        bound_on
            .generate_for_test(tool_request(vec![
                Content::new("user").with_text("go"),
                Content {
                    role: "function".to_owned(),
                    parts: vec![Part::FunctionResponse {
                        function_response: adk_rust::FunctionResponseData::new(
                            "lookup",
                            serde_json::json!({"text": "ok"}),
                        ),
                        id: Some("call_1".to_owned()),
                        annotations: None,
                    }],
                },
            ]))
            .await
            .expect("s2"),
    )
    .await
    .expect("ok");
    {
        let recorded = captured_on.lock().expect("captured");
        let b1: serde_json::Value = serde_json::from_slice(&recorded[0].body).expect("json");
        let b2: serde_json::Value = serde_json::from_slice(&recorded[1].body).expect("json");
        assert_eq!(
            b1["reasoning"],
            serde_json::json!({"effort": "medium", "summary": "auto"})
        );
        assert_eq!(
            b2["reasoning"],
            serde_json::json!({"effort": "medium", "summary": "auto"})
        );
    }

    // 3) Auto with tool_steps = false turns routine follow-up off and recovery back on.
    let (client_off, captured_off) = test_model_gateway_client(
        vec![
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(final_answer_sse("", "routine")),
            )))),
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(final_answer_sse("recover", "fixed")),
            )))),
        ],
        test_model_gateway_config(),
    )
    .expect("gateway");
    let mut auto_off = test_model_facade_invocation();
    auto_off.model_name = "gpt-5.4".to_owned();
    auto_off.reasoning_effort = Some(ModelReasoningEffort::Auto);
    auto_off.reasoning = crate::agents::request::ModelReasoning::parse("effort", false);
    let bound_off = client_off
        .bind_ordinary(
            &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            auto_off.clone(),
        )
        .expect("bound auto_off");
    drain(
        bound_off
            .generate_for_test(tool_request(vec![
                Content::new("user").with_text("go"),
                Content {
                    role: "function".to_owned(),
                    parts: vec![Part::FunctionResponse {
                        function_response: adk_rust::FunctionResponseData::new(
                            "lookup",
                            serde_json::json!({"text": "ok"}),
                        ),
                        id: Some("call_1".to_owned()),
                        annotations: None,
                    }],
                },
            ]))
            .await
            .expect("routine"),
    )
    .await
    .expect("ok");
    let bound_off_recovery = client_off
        .bind_ordinary(
            &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            auto_off,
        )
        .expect("bound auto_off_recovery");
    drain(
        bound_off_recovery
            .generate_for_test(tool_request(vec![
                Content::new("user").with_text("go"),
                Content {
                    role: "function".to_owned(),
                    parts: vec![Part::FunctionResponse {
                        function_response: adk_rust::FunctionResponseData::new(
                            "lookup",
                            serde_json::json!({"error": "denied"}),
                        ),
                        id: Some("call_1".to_owned()),
                        annotations: None,
                    }],
                },
            ]))
            .await
            .expect("recovery"),
    )
    .await
    .expect("ok");
    let recorded = captured_off.lock().expect("captured");
    let routine_body: serde_json::Value = serde_json::from_slice(&recorded[0].body).expect("json");
    let recovery_body: serde_json::Value = serde_json::from_slice(&recorded[1].body).expect("json");
    assert_eq!(
        routine_body["reasoning"],
        serde_json::json!({"effort": "none"})
    );
    assert_eq!(
        recovery_body["reasoning"],
        serde_json::json!({"effort": "medium", "summary": "auto"})
    );
}

#[tokio::test]
async fn gpt5_unset_effort_omits_temperature_while_explicit_none_keeps_it() {
    let answer_sse = concat!(
        "data: {\"type\":\"response.output_text.delta\",\"delta\":\"done\"}\n\n",
        "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"total_tokens\":7}}}\n\n",
        "data: [DONE]\n\n"
    );
    let (client, captured) = test_model_gateway_client(
        vec![
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(answer_sse),
            )))),
            TestModelGatewayOutcome::Response(test_model_gateway_response(Body::new(Full::new(
                Bytes::from(
                    "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
                ),
            )))),
        ],
        test_model_gateway_config(),
    )
    .expect("gateway");

    let mut unset_inv = test_model_facade_invocation();
    unset_inv.model_name = "gpt-5.4".to_owned();
    unset_inv.reasoning_effort = None;
    unset_inv.temperature = Some(0.7);
    let bound_unset = client
        .bind_ordinary(
            &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            unset_inv,
        )
        .expect("bound unset");
    let mut req_unset = tool_request(vec![Content::new("user").with_text("hi")]);
    req_unset.model = "gpt-5.4".to_owned();
    req_unset
        .config
        .get_or_insert_with(Default::default)
        .temperature = Some(0.7);
    drain(
        bound_unset
            .generate_for_test(req_unset)
            .await
            .expect("unset turn"),
    )
    .await
    .expect("ok");

    let mut none_inv = test_model_facade_invocation();
    none_inv.model_name = "gpt-5.4".to_owned();
    none_inv.reasoning_effort = Some(ModelReasoningEffort::None);
    none_inv.temperature = Some(0.7);
    let bound_none = client
        .bind_ordinary(
            &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            none_inv,
        )
        .expect("bound none");
    let mut req_none = tool_request(vec![Content::new("user").with_text("hi")]);
    req_none.model = "gpt-5.4".to_owned();
    req_none
        .config
        .get_or_insert_with(Default::default)
        .temperature = Some(0.7);
    drain(
        bound_none
            .generate_for_test(req_none)
            .await
            .expect("none turn"),
    )
    .await
    .expect("ok");

    let recorded = captured.lock().expect("captured");
    assert_eq!(recorded.len(), 2);
    assert_eq!(recorded[0].uri.path(), "/llm/v1/responses");
    let unset_body: serde_json::Value = serde_json::from_slice(&recorded[0].body).expect("json");
    assert_eq!(
        unset_body["reasoning"],
        serde_json::json!({"summary": "auto"})
    );
    assert!(
        unset_body.get("temperature").is_none(),
        "temperature must be omitted beside active unset reasoning: {unset_body}"
    );

    assert_eq!(recorded[1].uri.path(), "/llm/v1/chat/completions");
    let none_body: serde_json::Value = serde_json::from_slice(&recorded[1].body).expect("json");
    assert_eq!(none_body["reasoning_effort"], "none");
    let temp = none_body["temperature"].as_f64().expect("temperature kept");
    assert!((temp - 0.7).abs() < 1e-4, "temp={temp}");
}

#[tokio::test]
async fn gpt5_responses_deduplicates_multipart_summary_done_and_output_item_done() {
    let sse = concat!(
        "data: {\"type\":\"response.reasoning_summary_text.done\",\"text\":\"Part A\"}\n\n",
        "data: {\"type\":\"response.reasoning_summary_text.done\",\"text\":\"Part B\"}\n\n",
        "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"reasoning\",\"summary\":[{\"type\":\"summary_text\",\"text\":\"Part A\"},{\"type\":\"summary_text\",\"text\":\"Part B\"}]}}\n\n",
        "data: {\"type\":\"response.output_item.done\",\"output_index\":1,\"item\":{\"type\":\"reasoning\",\"summary\":[{\"type\":\"summary_text\",\"text\":\"Second item\"}]}}\n\n",
        "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Final answer\"}\n\n",
        "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"total_tokens\":7}}}\n\n",
        "data: [DONE]\n\n"
    );
    let (client, _captured) = test_model_gateway_client(
        vec![TestModelGatewayOutcome::Response(
            test_model_gateway_response(Body::new(Full::new(Bytes::from(sse)))),
        )],
        test_model_gateway_config(),
    )
    .expect("gateway");
    let mut inv = test_model_facade_invocation();
    inv.model_name = "gpt-5.4".to_owned();
    inv.reasoning_effort = Some(ModelReasoningEffort::Medium);
    let bound = client
        .bind_ordinary(
            &crate::transport::runtime_context::ClaimScopedEliteaContext::fixture(17, TOKEN),
            ProjectId::from_test_number(17),
            inv,
        )
        .expect("bound");
    let mut req = tool_request(vec![Content::new("user").with_text("go")]);
    req.model = "gpt-5.4".to_owned();
    let events = drain(bound.generate_for_test(req).await.expect("stream"))
        .await
        .expect("ok");

    let mut thinking = Vec::new();
    let mut text = String::new();
    for ev in &events {
        if let Some(content) = &ev.content {
            for part in &content.parts {
                match part {
                    Part::Thinking { thinking: t, .. } => thinking.push(t.clone()),
                    Part::Text { text: t } => text.push_str(t),
                    _ => {}
                }
            }
        }
    }
    assert_eq!(thinking, vec!["Part A", "Part B", "Second item"]);
    assert_eq!(text, "Final answer");
}

/// #4114: a model's own tool call whose arguments are not a JSON object is
/// the model's content failing, not the provider's format: it is its own
/// code, which ends as the generic invalid response, never as "the provider
/// answered in a format the platform could not read".
#[tokio::test(flavor = "current_thread")]
async fn malformed_tool_arguments_are_not_an_unreadable_provider_answer() {
    for arguments in ["{not json", "[1,2]"] {
        let raw = format!(
            concat!(
                "data: {{\"choices\":[{{\"delta\":{{\"tool_calls\":[{{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{{\"name\":\"double\",\"arguments\":{}}}}}]}},\"finish_reason\":null}}]}}\n\n",
                "data: {{\"choices\":[{{\"delta\":{{}},\"finish_reason\":\"tool_calls\"}}]}}\n\n",
                "data: [DONE]\n\n",
            ),
            serde_json::to_string(arguments).expect("arguments JSON")
        );
        let (client, _) = test_model_gateway_client(
            vec![TestModelGatewayOutcome::Response(
                test_model_gateway_response(Body::new(Full::new(Bytes::from(raw)))),
            )],
            test_model_gateway_config(),
        )
        .expect("model gateway client");
        let bound = client
            .bind_ordinary(
                &ClaimScopedEliteaContext::fixture(17, TOKEN),
                ProjectId::from_test_number(17),
                test_model_facade_invocation(),
            )
            .expect("bound model");
        let stream = bound
            .generate_for_test(tool_request(vec![
                Content::new("user").with_text("double 2"),
            ]))
            .await
            .expect("response head");
        let error = drain(stream).await.expect_err("malformed tool call");
        assert_eq!(error.code, "model_gateway.invalid_tool_call", "{arguments}");
        assert_eq!(
            crate::protocol::output::model_failure(Some(error.code)),
            crate::protocol::output::RuntimeFailureKind::ModelResponseInvalid
        );
        assert!(crate::protocol::model_detail::model_in(&error).is_none());
    }
}
