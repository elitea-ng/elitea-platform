//! The request of the last permitted step of a run (#4929): the model route
//! keeps the tool definitions and asks that no tool is called.

use std::collections::HashMap;

use adk_rust::{Content, LlmRequest, Part};
use serde_json::{Value, json};

use super::anthropic_facade::test_encoded_anthropic_body;
use super::openai_compatible_facade::{
    admitted_generation_config, test_encoded_body, test_model_facade_invocation, tools_forbidden,
    validate_llm_request,
};

const NUDGE: &str = "Answer now with what you have.";

/// A request whose history holds a tool call and its result.
fn request(forbidding: bool) -> LlmRequest {
    let invocation = test_model_facade_invocation();
    let mut config = admitted_generation_config(&invocation);
    if forbidding {
        config.extensions.insert(
            adk_rust::agent::TOOL_CHOICE_EXTENSION.to_owned(),
            json!("none"),
        );
    }
    let call = Content {
        role: "model".to_owned(),
        parts: vec![Part::FunctionCall {
            name: "double".to_owned(),
            args: json!({"value": 21}),
            id: Some("call_1".to_owned()),
            thought_signature: None,
        }],
    };
    let result = Content {
        role: "function".to_owned(),
        parts: vec![Part::FunctionResponse {
            function_response: adk_rust::FunctionResponseData::new("double", json!({"value": 42})),
            id: Some("call_1".to_owned()),
            annotations: None,
        }],
    };
    let mut contents = vec![Content::new("user").with_text("double 21"), call, result];
    if forbidding {
        contents.push(Content::new("user").with_text(NUDGE));
    }
    let mut tools = HashMap::new();
    tools.insert(
        "double".to_owned(),
        json!({
            "description": "Double one integer.",
            "parameters": {
                "type": "object",
                "properties": {"value": {"type": "integer"}},
                "required": ["value"]
            }
        }),
    );
    LlmRequest {
        model: invocation.model_name,
        contents,
        config: Some(config),
        tools,
        previous_response_id: None,
    }
}

#[test]
fn chat_completions_keeps_the_tools_and_sends_tool_choice_none() {
    let invocation = test_model_facade_invocation();
    let body = test_encoded_body(&request(true), &invocation, false);
    assert_eq!(body["tool_choice"], "none");
    assert_eq!(body["tools"][0]["function"]["name"], "double");
    let messages = body["messages"].as_array().expect("messages");
    let last = messages.last().expect("a last message");
    assert_eq!(last["role"], "user");
    assert_eq!(last["content"], NUDGE);
    assert!(messages.iter().any(|message| message["role"] == "tool"));

    let ordinary = test_encoded_body(&request(false), &invocation, false);
    assert_eq!(ordinary["tool_choice"], "auto");
}

#[test]
fn the_responses_route_keeps_the_tools_and_sends_tool_choice_none() {
    let invocation = test_model_facade_invocation();
    let body = test_encoded_body(&request(true), &invocation, true);
    assert_eq!(body["tool_choice"], "none");
    assert_eq!(body["tools"][0]["name"], "double");
    let ordinary = test_encoded_body(&request(false), &invocation, true);
    assert!(ordinary.get("tool_choice").is_none());
}

#[test]
fn the_anthropic_route_keeps_the_tools_and_sends_tool_choice_none() {
    let invocation = test_model_facade_invocation();
    let body = test_encoded_anthropic_body(&request(true), &invocation);
    assert_eq!(body["tool_choice"], json!({"type": "none"}));
    assert_eq!(body["tools"][0]["name"], "double");
    let messages = body["messages"].as_array().expect("messages");
    assert_eq!(messages.last().expect("last")["role"], "user");
    assert!(
        body.to_string().contains("tool_use") && body.to_string().contains("tool_result"),
        "the history keeps its calls and results"
    );
    let ordinary = test_encoded_anthropic_body(&request(false), &invocation);
    assert!(ordinary.get("tool_choice").is_none());
}

#[test]
fn only_that_extension_is_admitted_and_only_with_the_value_none() {
    let invocation = test_model_facade_invocation();
    assert!(tools_forbidden(&request(true)));
    assert!(!tools_forbidden(&request(false)));
    assert!(validate_llm_request(&request(true), true, &invocation).is_ok());
    let mut other = request(true);
    other
        .config
        .as_mut()
        .expect("config")
        .extensions
        .insert("other".to_owned(), Value::Bool(true));
    assert!(validate_llm_request(&other, true, &invocation).is_err());
    let mut wrong = request(true);
    wrong.config.as_mut().expect("config").extensions.insert(
        adk_rust::agent::TOOL_CHOICE_EXTENSION.to_owned(),
        json!("required"),
    );
    assert!(validate_llm_request(&wrong, true, &invocation).is_err());
}
