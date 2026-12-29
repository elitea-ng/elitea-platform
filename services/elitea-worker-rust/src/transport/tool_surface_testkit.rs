//! A tool surface for tests outside the transport: the admitted tools of a
//! request whose twenty large tools and `double` are deferred, so that a model
//! fixture can write its calls as `call_tool` and have them read as the
//! facades read them.

use std::collections::{BTreeMap, HashMap};

use adk_rust::{GenerateContentConfig, LlmRequest};
use elitea_agent_runtime::tool_deferral::{
    CALL_TOOL, CALL_TOOL_DESCRIPTION, DeferralSettings, READ_TOOLS, READ_TOOLS_DESCRIPTION,
    call_tool_parameters, read_tools_parameters,
};
use elitea_agent_runtime::tool_deferral_tools::ToolSurfaceControl;
use serde_json::{Value, json};

use super::openai_compatible_facade::test_model_facade_invocation;
use super::tool_surface::{AdmittedTools, prepare};
use crate::agents::context_budget::RequestContextBudget;
use crate::agents::request::ModelContextLimits;

fn declaration(name: &str, properties: &Value) -> Value {
    json!({
        "name": name,
        "description": format!("{name} does one thing. {}", "word ".repeat(230)),
        "parameters": {"type": "object", "properties": properties, "required": ["value"]},
    })
}

/// The admitted tools of a first request that carries `double` among twenty
/// other large tools, with `double` deferred.
///
/// # Panics
///
/// When the fixture's budget does not resolve or `double` is not deferred.
#[must_use]
pub(crate) fn admitted_with_double() -> AdmittedTools {
    let mut tools: HashMap<String, Value> = (0..20)
        .map(|n| {
            let name = format!("filler_{n:02}");
            (
                name.clone(),
                declaration(&name, &json!({"value": {"type": "integer"}})),
            )
        })
        .collect();
    tools.insert(
        "double".to_owned(),
        declaration(
            "double",
            &json!({"value": {"type": "integer"}, "api_token": {"type": "string"}}),
        ),
    );
    tools.insert(
        READ_TOOLS.to_owned(),
        json!({"name": READ_TOOLS, "description": READ_TOOLS_DESCRIPTION,
            "parameters": read_tools_parameters()}),
    );
    tools.insert(
        CALL_TOOL.to_owned(),
        json!({"name": CALL_TOOL, "description": CALL_TOOL_DESCRIPTION,
            "parameters": call_tool_parameters()}),
    );
    let groups: BTreeMap<String, String> = tools
        .keys()
        .filter(|name| name.as_str() != READ_TOOLS && name.as_str() != CALL_TOOL)
        .map(|name| (name.clone(), "fixture".to_owned()))
        .collect();
    let request = LlmRequest {
        model: "fixture-model".to_owned(),
        contents: Vec::new(),
        config: Some(GenerateContentConfig {
            max_output_tokens: Some(4_000),
            ..GenerateContentConfig::default()
        }),
        tools,
        previous_response_id: None,
    };
    let mut invocation = test_model_facade_invocation();
    invocation.context_budget = RequestContextBudget::resolve(
        Some(ModelContextLimits {
            context_window_tokens: 200_000,
            max_output_tokens: 4_000,
            context_window_fallback: false,
            max_output_fallback: false,
            max_input_tokens: None,
            send_all_tools: false,
        }),
        &serde_json::Map::new(),
        Some(4_000),
    )
    .expect("a budget");
    invocation.tool_surface = Some(ToolSurfaceControl::new(groups, DeferralSettings::default()));
    let prepared = prepare(&request, &invocation);
    assert!(
        !prepared.request.tools.contains_key("double"),
        "`double` is deferred in the fixture"
    );
    prepared.admitted.clone()
}
