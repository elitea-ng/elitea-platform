use std::collections::{HashSet, VecDeque};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use adk_rust::graph::{Checkpointer, MemoryCheckpointer};
use adk_rust::session::{GetRequest, InMemorySessionService, SessionService};
use adk_rust::tool::{BasicToolset, SimpleToolContext};
use adk_rust::{Tool, ToolContext, Toolset};
use async_trait::async_trait;
use bytes::Bytes;
use chrono::{TimeZone, Utc};
use elitea_object_ids::{ApplicationId, ApplicationVersionId, ToolkitId};
use http::Response;
use http_body_util::Full;
use serde_json::{Value, json};
use tonic::body::Body;

use super::assembly_tests::ordinary_request;
use super::events::{
    pipeline_application_event_binding, pipeline_clarifying_event_binding,
    pipeline_hitl_event_binding, pipeline_mcp_auth_event_binding, pipeline_tool_event_binding,
};
use super::internal_tools::{ASK_USER_GUARDRAIL_TYPE, ASK_USER_TOOL_NAME};
use super::pipeline::{PipelineExecutionProfile, PipelineNativeAgentAssembler, StrictNodeToolset};
use super::request::AgentExecutionKind;
use super::runtime::{
    AssembledNativeAgentInvocation, AuthorizedNativeAssembly, NativeAgentAssembler,
    NativeAgentAssemblyErrorCode, NativeAgentCompletionSelector, PipelineNativeStart,
};
use super::session::{
    AuthorizedNativeCommandBinding, OrdinaryNativeAgentPlan, PipelineAgentCompletion,
};
use crate::protocol::control::test_runtime_context_authority;
use crate::protocol::elitea::runtime::v1::NodeEventV1;
use crate::protocol::node_event::encode_current_node_event_json;
use crate::toolkits::{
    McpConnector, McpMaterializationError, RemoteMcpConfig, ToolAdmissionPolicy,
    mcp_authorization_required_fixture,
};
use crate::transport::input_content::content_fake::{
    ContextAnswer, ContextCall, ContextRoutes, Routes,
};
use crate::transport::model_facade::ModelFacade;
use crate::transport::openai_compatible_facade::{
    CapturedModelRequests, TestModelGatewayOutcome, test_model_gateway_client,
    test_model_gateway_config, test_model_gateway_response,
};
use crate::transport::platform_client::PlatformClient;
use crate::transport::runtime_context::{RuntimeContextClient, RuntimeContextConfig};

#[path = "pipeline_artifact_tests.rs"]
mod artifact_tests;
#[path = "pipeline_effect_pg_tests.rs"]
mod effect_pg_tests;
#[path = "pipeline_fanout_effect_pg_tests.rs"]
mod fanout_effect_pg_tests;
#[path = "pipeline_scope_tests.rs"]
mod model_scope_tests;
#[path = "ordinary_orch_fanout_pg_tests.rs"]
mod ordinary_orch_fanout_pg_tests;
#[path = "pipeline_output_contract_tests.rs"]
mod output_contract_tests;
#[path = "pipeline_restart_pg_tests.rs"]
pub(super) mod restart_pg_tests;
#[path = "pipeline_root_grant_tests.rs"]
mod root_grant_tests;
#[path = "pipeline_scoped_pg_tests.rs"]
mod scoped_pg_tests;
#[path = "pipeline_scoped_tests.rs"]
pub(crate) mod scoped_tests;

const PIPELINE: &str = r"
state:
  answer: string
entry_point: review
nodes:
  - id: review
    type: hitl
    user_message:
      type: fixed
      value: Review the draft.
    routes:
      approve: END
      reject: END
";

const STATE_MODIFIER_PIPELINE: &str = r#"
state:
  input:
    type: str
  prefix:
    type: str
    value: Hello
  final_text:
    type: str
entry_point: transform
nodes:
  - id: transform
    type: state_modifier
    template: "{{ prefix }}, {{ input }}"
    input: [prefix, input]
    output: [final_text]
    transition: END
"#;

const PRINTER_PIPELINE: &str = r#"
state:
  answer:
    type: str
    value: Draft ready
  messages: list
entry_point: show
nodes:
  - id: show
    type: printer
    input_mapping:
      printer: {type: variable, value: answer}
    final_message: Continue when ready.
    transition: capture
  - id: capture
    type: state_modifier
    template: "{{ input }}"
    input: [input]
    output: [answer]
    transition: END
"#;

fn pipeline_request() -> super::request::AgentExecutionRequest {
    let mut request = ordinary_request(AgentExecutionKind::Application);
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert("agent_type".to_owned(), json!("pipeline"));
    version.insert("instructions".to_owned(), json!(PIPELINE));
    request
}

fn printer_pipeline_request(
    input: &str,
    should_continue: bool,
) -> super::request::AgentExecutionRequest {
    let mut request = pipeline_request();
    request.payload.user_input = super::request::UserInput::Text(input.to_owned());
    request.payload.should_continue = should_continue;
    request.payload.hitl_resume = false;
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert("instructions".to_owned(), json!(PRINTER_PIPELINE));
    request
}

fn llm_pipeline_request(
    toolkit_alias: &str,
    configured_tools: &[&str],
    node_tools: &[&str],
) -> super::request::AgentExecutionRequest {
    let mut request = pipeline_request();
    let tool_names = node_tools
        .iter()
        .map(|name| format!("{name:?}"))
        .collect::<Vec<_>>()
        .join(", ");
    let definition = format!(
        "state:\n  answer: str\n  messages: list\nentry_point: answer\nnodes:\n  - id: answer\n    type: llm\n    output: [answer, messages]\n    tool_names:\n      {toolkit_alias}: [{tool_names}]\n    transition: END\n"
    );
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert("instructions".to_owned(), json!(definition));
    version.insert(
        "tools".to_owned(),
        json!([{
            "id": "00000000-0000-0000-0000-000000000091",
            "type": "gitlab_org",
            "toolkit_name": "release_repository",
            "settings": {
                "gitlab_configuration": {
                    "url": "https://gitlab.example.invalid",
                    "private_token": "claim-materialized-token"
                },
                "repositories": "group/project",
                "branch": "main",
                "selected_tools": configured_tools
            }
        }]),
    );
    request
}

fn toolkit_pipeline_request(
    toolkit_alias: &str,
    configured_tools: &[&str],
    node_tool: &str,
) -> super::request::AgentExecutionRequest {
    let mut request = pipeline_request();
    let definition = format!(
        "state:\n  records: dict\n  messages: list\nentry_point: direct\nnodes:\n  - id: direct\n    type: toolkit\n    toolkit_name: {toolkit_alias:?}\n    tool: {node_tool:?}\n    input_mapping:\n      repository: {{type: fixed, value: group/project}}\n    output: [records, messages]\n    transition: END\n"
    );
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert("instructions".to_owned(), json!(definition));
    version.insert(
        "tools".to_owned(),
        json!([{
            "id": "00000000-0000-0000-0000-000000000091",
            "type": "gitlab_org",
            "toolkit_name": "release_repository",
            "settings": {
                "gitlab_configuration": {
                    "url": "https://gitlab.example.invalid",
                    "private_token": "claim-materialized-token"
                },
                "repositories": "group/project",
                "branch": "main",
                "selected_tools": configured_tools
            }
        }]),
    );
    request
}

fn mcp_pipeline_request(
    toolkit_alias: &str,
    selected_tools: &[&str],
    node_tool: &str,
) -> super::request::AgentExecutionRequest {
    let mut request = pipeline_request();
    let definition = format!(
        "state:\n  records: dict\n  messages: list\nentry_point: direct\nnodes:\n  - id: direct\n    type: mcp\n    toolkit_name: {toolkit_alias:?}\n    tool: {node_tool:?}\n    input_mapping:\n      release: {{type: fixed, value: '1.2'}}\n    output: [records, messages]\n    structured_output: true\n    transition: END\n"
    );
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert("instructions".to_owned(), json!(definition));
    version.insert(
        "tools".to_owned(),
        json!([{
            "id": "00000000-0000-0000-0000-000000000092",
            "type": "mcp",
            "toolkit_name": "release intelligence",
            "settings": {
                "url": "https://mcp.example.invalid/v1/mcp",
                "headers": null,
                "client_id": null,
                "client_secret": null,
                "scopes": null,
                "timeout": 30,
                "selected_tools": selected_tools,
                "enable_caching": true,
                "cache_ttl": 300,
                "ssl_verify": true
            }
        }]),
    );
    request
}

fn llm_mcp_pipeline_request(
    toolkit_alias: &str,
    selected_tools: &[&str],
    node_tools: &[&str],
) -> super::request::AgentExecutionRequest {
    let mut request = mcp_pipeline_request(toolkit_alias, selected_tools, "lookup_release");
    let tool_names = node_tools
        .iter()
        .map(|name| format!("{name:?}"))
        .collect::<Vec<_>>()
        .join(", ");
    let definition = format!(
        "state:\n  answer: str\n  messages: list\nentry_point: answer\nnodes:\n  - id: answer\n    type: llm\n    output: [answer, messages]\n    tool_names:\n      {toolkit_alias}: [{tool_names}]\n    transition: END\n"
    );
    request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture")
        .insert("instructions".to_owned(), json!(definition));
    request
}

fn colliding_llm_mcp_pipeline_request() -> super::request::AgentExecutionRequest {
    let mut request = pipeline_request();
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert(
        "instructions".to_owned(),
        json!(
            "state:\n  answer: str\n  messages: list\nentry_point: answer\nnodes:\n  - id: answer\n    type: llm\n    output: [answer, messages]\n    tool_names:\n      release intelligence: [lookup_release]\n      audit intelligence: [lookup_release]\n    transition: END\n"
        ),
    );
    version.insert(
        "tools".to_owned(),
        json!([
            {
                "id": "00000000-0000-0000-0000-000000000092",
                "type": "mcp",
                "toolkit_name": "release intelligence",
                "settings": {
                    "url": "https://release-mcp.example.invalid/v1/mcp",
                    "timeout": 30,
                    "selected_tools": ["lookup_release"],
                    "enable_caching": true,
                    "cache_ttl": 300,
                    "ssl_verify": true
                }
            },
            {
                "id": "00000000-0000-0000-0000-000000000093",
                "type": "mcp",
                "toolkit_name": "audit intelligence",
                "settings": {
                    "url": "https://audit-mcp.example.invalid/v1/mcp",
                    "timeout": 30,
                    "selected_tools": ["lookup_release"],
                    "enable_caching": true,
                    "cache_ttl": 300,
                    "ssl_verify": true
                }
            }
        ]),
    );
    request
}

fn ask_user_llm_pipeline_request() -> super::request::AgentExecutionRequest {
    let mut request = pipeline_request();
    request.payload.internal_tools = vec![ASK_USER_TOOL_NAME.to_owned()];
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert(
        "instructions".to_owned(),
        json!(
            "state:\n  answer: str\n  messages: list\nentry_point: answer\nnodes:\n  - id: answer\n    type: llm\n    output: [answer, messages]\n    tool_names:\n      ask_user: [\"ask_user\"]\n    transition: END\n"
        ),
    );
    request
}

fn agent_pipeline_request(
    alias: &str,
    child_agent_type: &str,
) -> super::request::AgentExecutionRequest {
    let mut request = pipeline_request();
    let definition = format!(
        "state:\n  answer: str\n  messages: list\nentry_point: delegate\nnodes:\n  - id: delegate\n    type: agent\n    tool: {alias:?}\n    input_mapping:\n      task: {{type: fixed, value: 'Summarize the release'}}\n    output: [answer, messages]\n    transition: END\n"
    );
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    version.insert("instructions".to_owned(), json!(definition));
    version.insert(
        "tools".to_owned(),
        json!([{
            "id": "00000000-0000-0000-0000-000000000044",
            "type": "application",
            "name": "release-agent",
            "description": "Summarizes one release.",
            "author_id": "00000000-0000-0000-0000-000000000011",
            "settings": {"application_id": "00000000-0000-0000-0000-000000000003", "application_version_id": "00000000-0000-0000-0000-000000000004"},
            "meta": {},
            "created_at": "2026-08-21T10:00:00Z",
            "toolkit_name": "release-agent",
            "author": null,
            "agent_type": child_agent_type,
            "online": null,
            "icon_meta": null,
            "variables": [],
            "is_pinned": false,
            "indexes_count": null
        }]),
    );
    request
}

type RuntimeReply = Result<ContextAnswer, tonic::Status>;

/// Answers runtime-context calls in order and records each call's route.
struct PipelineRuntimeContextFixture {
    responses: Mutex<VecDeque<RuntimeReply>>,
    calls: Arc<AtomicUsize>,
    paths: Arc<Mutex<Vec<String>>>,
}

#[tonic::async_trait]
impl ContextRoutes for PipelineRuntimeContextFixture {
    async fn answer(&self, call: ContextCall) -> RuntimeReply {
        self.calls.fetch_add(1, Ordering::AcqRel);
        self.paths
            .lock()
            .map_err(|_| tonic::Status::unavailable("paths"))?
            .push(call.route);
        self.responses
            .lock()
            .map_err(|_| tonic::Status::unavailable("responses"))?
            .pop_front()
            .unwrap_or_else(|| Err(tonic::Status::unavailable("no response")))
    }
}

#[allow(
    clippy::unnecessary_wraps,
    reason = "a fixture reply is the Result the fake service answers with"
)]
fn runtime_response(value: &Value) -> RuntimeReply {
    Ok(ContextAnswer::from(value))
}

type PipelineChildRuntime = (
    Arc<PlatformClient>,
    Arc<ModelFacade>,
    Arc<AtomicUsize>,
    Arc<Mutex<Vec<String>>>,
);

fn pipeline_child_runtime() -> PipelineChildRuntime {
    pipeline_runtime(
        &json!({
            "agent_type": "pipeline",
            "instructions": "state:\n  input: str\n  messages: list\n  answer: str\nentry_point: answer\nnodes:\n  - id: answer\n    type: llm\n    input_mapping:\n      task: {type: variable, value: input}\n    input: [messages]\n    output: [answer, messages]\n    transition: END\n",
            "meta": {},
            "variables": [],
            "tools": [],
            "llm_settings": null
        }),
        vec![TestModelGatewayOutcome::Response(pipeline_text_response(
            "Child: Summarize the release",
        ))],
    )
}

fn pipeline_data_child_runtime() -> PipelineChildRuntime {
    pipeline_runtime(
        &json!({
            "agent_type": "pipeline",
            "instructions": "state:\n  input: str\n  messages: list\n  answer: str\nentry_point: answer\nnodes:\n  - id: answer\n    type: state_modifier\n    template: 'Child: {{ input }}'\n    input: [input]\n    output: [answer]\n    transition: END\n",
            "meta": {},
            "variables": [],
            "tools": [],
            "llm_settings": null
        }),
        Vec::new(),
    )
}

fn pipeline_hitl_child_runtime() -> PipelineChildRuntime {
    pipeline_runtime_cycles(
        &json!({
            "agent_type": "pipeline",
            "instructions": "state:\n  input: str\n  messages: list\n  answer: str\nentry_point: approve\nnodes:\n  - id: approve\n    type: hitl\n    input: [input]\n    user_message:\n      type: fstring\n      value: 'Approve {input}.'\n    routes:\n      approve: done\n      reject: END\n  - id: done\n    type: state_modifier\n    template: 'Approved: {{ input }}'\n    input: [input]\n    output: [answer]\n    transition: END\n",
            "meta": {},
            "variables": [],
            "tools": [],
            "llm_settings": null
        }),
        Vec::new(),
        2,
    )
}

fn sensitive_pipeline_child_runtime() -> (PipelineChildRuntime, CapturedModelRequests) {
    pipeline_runtime_cycles_with_capture(
        &json!({
            "agent_type": "pipeline",
            "instructions": "state:\n  input: str\n  messages: list\n  answer: str\nentry_point: answer\nnodes:\n  - id: answer\n    type: llm\n    input_mapping:\n      task: {type: variable, value: input}\n    input: [messages]\n    output: [answer, messages]\n    tool_names:\n      release intelligence: ['lookup_release']\n    transition: END\n",
            "meta": {},
            "variables": [],
            "tools": [{
                "id": "00000000-0000-0000-0000-000000000092",
                "type": "mcp",
                "toolkit_name": "release intelligence",
                "settings": {
                    "url": "https://mcp.example.invalid/v1/mcp",
                    "headers": null,
                    "client_id": null,
                    "client_secret": null,
                    "scopes": null,
                    "timeout": 30,
                    "selected_tools": ["lookup_release"],
                    "enable_caching": true,
                    "cache_ttl": 300,
                    "ssl_verify": true
                }
            }],
            "llm_settings": null
        }),
        vec![
            TestModelGatewayOutcome::Response(pipeline_mcp_tool_call_response()),
            TestModelGatewayOutcome::Response(pipeline_text_response("nested block handled")),
        ],
        2,
    )
}

fn direct_agent_pipeline_runtime() -> PipelineChildRuntime {
    pipeline_runtime(
        &json!({
            "agent_type": "agent",
            "instructions": "Return the delegated release summary.",
            "meta": {},
            "variables": [],
            "tools": [],
            "llm_settings": {
                "model_name": "child-model",
                "model_project_id": "00000000-0000-0000-0000-000000000023",
                "max_tokens": 2048,
                "reasoning_effort": null,
                "temperature": 0.2,
                "openai_compatible": true
            }
        }),
        vec![TestModelGatewayOutcome::Response(pipeline_text_response(
            "direct child summary",
        ))],
    )
}

fn sensitive_direct_agent_pipeline_runtime() -> PipelineChildRuntime {
    sensitive_direct_agent_pipeline_runtime_with(vec![
        TestModelGatewayOutcome::Response(pipeline_mcp_tool_call_response()),
        TestModelGatewayOutcome::Response(pipeline_text_response("child resumed summary")),
    ])
    .0
}

/// The sensitive MCP release agent with this process's model script.
fn sensitive_direct_agent_pipeline_runtime_with(
    outcomes: Vec<TestModelGatewayOutcome>,
) -> (PipelineChildRuntime, CapturedModelRequests) {
    pipeline_runtime_cycles_with_capture(
        &json!({
            "agent_type": "agent",
            "instructions": "Read the release evidence and summarize it.",
            "meta": {},
            "variables": [],
            "tools": [{
                "id": "00000000-0000-0000-0000-000000000092",
                "type": "mcp",
                "toolkit_name": "release intelligence",
                "settings": {
                    "url": "https://mcp.example.invalid/v1/mcp",
                    "headers": null,
                    "client_id": null,
                    "client_secret": null,
                    "scopes": null,
                    "timeout": 30,
                    "selected_tools": ["lookup_release"],
                    "enable_caching": true,
                    "cache_ttl": 300,
                    "ssl_verify": true
                }
            }],
            "llm_settings": {
                "model_name": "child-model",
                "model_project_id": "00000000-0000-0000-0000-000000000023",
                "max_tokens": 2048,
                "reasoning_effort": null,
                "temperature": 0.2,
                "openai_compatible": true
            }
        }),
        outcomes,
        2,
    )
}

fn pipeline_runtime(
    version_details: &Value,
    outcomes: Vec<TestModelGatewayOutcome>,
) -> PipelineChildRuntime {
    pipeline_runtime_cycles(version_details, outcomes, 1)
}

fn pipeline_runtime_cycles(
    version_details: &Value,
    outcomes: Vec<TestModelGatewayOutcome>,
    cycles: usize,
) -> PipelineChildRuntime {
    pipeline_runtime_cycles_with_capture(version_details, outcomes, cycles).0
}

fn pipeline_runtime_cycles_with_capture(
    version_details: &Value,
    outcomes: Vec<TestModelGatewayOutcome>,
    cycles: usize,
) -> (PipelineChildRuntime, CapturedModelRequests) {
    let calls = Arc::new(AtomicUsize::new(0));
    let paths = Arc::new(Mutex::new(Vec::new()));
    let responses = (0..cycles)
        .flat_map(|_| {
            let mut cycle = [
                runtime_response(&json!({
                    "schema_version": "elitea.runtime.elitea-client-token.v1",
                    "project_id": "00000000-0000-0000-0000-000000000017",
                    "token": "ephemeral-pipeline-token"
                })),
                runtime_response(&json!({
                    "schema_version": "elitea.runtime.application-version.v1",
                    "project_id": "00000000-0000-0000-0000-000000000017",
                    "application_id": "00000000-0000-0000-0000-000000000003",
                    "version_id": "00000000-0000-0000-0000-000000000004",
                    "version_details": version_details
                })),
            ];
            // Saved composition admission resolves its exact version before credential redemption.
            if version_details.get("agent_type").and_then(Value::as_str) == Some("pipeline") {
                cycle.swap(0, 1);
            }
            cycle
        })
        .collect::<VecDeque<_>>();
    pipeline_runtime_from_responses_with_capture(responses, outcomes, calls, paths)
}

fn pipeline_runtime_from_responses_with_capture(
    responses: VecDeque<RuntimeReply>,
    outcomes: Vec<TestModelGatewayOutcome>,
    calls: Arc<AtomicUsize>,
    paths: Arc<Mutex<Vec<String>>>,
) -> (PipelineChildRuntime, CapturedModelRequests) {
    let runtime = RuntimeContextClient::with_rpc(
        Routes(PipelineRuntimeContextFixture {
            responses: Mutex::new(responses),
            calls: Arc::clone(&calls),
            paths: Arc::clone(&paths),
        }),
        RuntimeContextConfig {
            origin: "https://content.internal".to_owned(),
            deadline: Duration::from_secs(1),
            max_response_bytes: 32 * 1_024,
            max_application_response_bytes: 1_024 * 1_024,
            max_attachment_response_bytes: 1_024 * 1_024,
            max_artifact_response_bytes: 2 * 1_024 * 1_024,
        },
    )
    .expect("pipeline runtime-context fixture");
    let (gateway, captured) = test_model_gateway_client(outcomes, test_model_gateway_config())
        .expect("unused pipeline model gateway");
    (
        (
            Arc::new(PlatformClient::new(Arc::new(runtime))),
            Arc::new(ModelFacade::from_gateway(gateway)),
            calls,
            paths,
        ),
        captured,
    )
}

fn recursive_sensitive_pipeline_runtime() -> PipelineChildRuntime {
    recursive_sensitive_pipeline_runtime_with_capture().0
}

fn recursive_sensitive_pipeline_runtime_with_capture()
-> (PipelineChildRuntime, CapturedModelRequests) {
    recursive_pipeline_runtime_with_capture(None, None)
}

fn recursive_pipeline_runtime_with_capture(
    completed_child: Option<usize>,
    authorize: Option<bool>,
) -> (PipelineChildRuntime, CapturedModelRequests) {
    let calls = Arc::new(AtomicUsize::new(0));
    let paths = Arc::new(Mutex::new(Vec::new()));
    let responses = (0..3)
        .flat_map(|_| {
            [
                runtime_response(&json!({
                    "schema_version": "elitea.runtime.elitea-client-token.v1",
                    "project_id": "00000000-0000-0000-0000-000000000017",
                    "token": "ephemeral-pipeline-token"
                })),
                application_runtime_response(
                    3,
                    4,
                    &json!({
                        "agent_type": "agent",
                        "instructions": "Delegate the two release checks in parallel.",
                        "meta": {},
                        "variables": [],
                        "tools": [saved_application_tool(32, 42, "name-resolver")],
                        "llm_settings": {
                            "model_name": "orchestrator-model",
                            "model_project_id": "00000000-0000-0000-0000-000000000023",
                            "max_tokens": 2048,
                            "reasoning_effort": null,
                            "temperature": 0.2,
                            "openai_compatible": true
                        }
                    }),
                ),
                application_runtime_response(
                    32,
                    42,
                    &json!({
                        "agent_type": "agent",
                        "instructions": "Read release evidence and return one result.",
                        "meta": {},
                        "variables": [],
                        "tools": [{
                            "id": "00000000-0000-0000-0000-000000000092",
                            "type": "mcp",
                            "toolkit_name": "release intelligence",
                            "settings": {
                                "url": "https://mcp.example.invalid/v1/mcp",
                                "headers": null,
                                "client_id": null,
                                "client_secret": null,
                                "scopes": null,
                                "timeout": 30,
                                "selected_tools": ["lookup_release"],
                                "enable_caching": true,
                                "cache_ttl": 300,
                                "ssl_verify": true
                            }
                        }],
                        "llm_settings": {
                            "model_name": "resolver-model",
                            "model_project_id": "00000000-0000-0000-0000-000000000024",
                            "max_tokens": 2048,
                            "reasoning_effort": null,
                            "temperature": 0.2,
                            "openai_compatible": true
                        }
                    }),
                ),
            ]
        })
        .collect::<VecDeque<_>>();
    let outcomes = recursive_pipeline_outcomes(completed_child, authorize);
    pipeline_runtime_from_responses_with_capture(responses, outcomes, calls, paths)
}

fn recursive_pipeline_outcomes(
    completed_child: Option<usize>,
    authorize: Option<bool>,
) -> Vec<TestModelGatewayOutcome> {
    let mut outcomes = vec![
        model_response_for(
            "orchestrator-model",
            pipeline_parallel_saved_agent_call_response(),
        ),
        model_response_for(
            "resolver-model",
            if completed_child == Some(0) {
                pipeline_text_response("first resolved leaf")
            } else if authorize.is_some() {
                super::ordinary_tests::mcp_authorization_response()
            } else {
                pipeline_mcp_tool_call_response()
            },
        ),
        model_response_for(
            "resolver-model",
            if completed_child == Some(1) {
                pipeline_text_response("first resolved leaf")
            } else if authorize.is_some() {
                super::ordinary_tests::mcp_authorization_response()
            } else {
                pipeline_mcp_tool_call_response()
            },
        ),
    ];
    if completed_child.is_none() {
        if authorize == Some(true) {
            outcomes.push(model_response_for(
                "resolver-model",
                super::ordinary_tests::mcp_tool_batch_response(1),
            ));
        }
        outcomes.push(model_response_for(
            "resolver-model",
            pipeline_text_response("first resolved leaf"),
        ));
    }
    if authorize == Some(true) {
        outcomes.push(model_response_for(
            "resolver-model",
            super::ordinary_tests::mcp_tool_batch_response(1),
        ));
    }
    outcomes.extend([
        model_response_for(
            "resolver-model",
            pipeline_text_response("second resolved leaf"),
        ),
        model_response_for(
            "orchestrator-model",
            pipeline_text_response("parallel orchestrator summary"),
        ),
    ]);
    outcomes
}

fn mixed_guardrail_pipeline_runtime_with_capture() -> (PipelineChildRuntime, CapturedModelRequests)
{
    let calls = Arc::new(AtomicUsize::new(0));
    let paths = Arc::new(Mutex::new(Vec::new()));
    let responses = (0..2)
        .flat_map(|_| {
            [
                runtime_response(&json!({
                    "schema_version": "elitea.runtime.elitea-client-token.v1",
                    "project_id": "00000000-0000-0000-0000-000000000017",
                    "token": "ephemeral-pipeline-token"
                })),
                application_runtime_response(
                    3,
                    4,
                    &json!({
                        "agent_type": "agent",
                        "instructions": "Delegate both release checks in parallel.",
                        "meta": {},
                        "variables": [],
                        "tools": [
                            saved_application_tool_with_id(45, 32, 42, "sensitive-resolver"),
                            saved_application_tool_with_id(46, 33, 43, "auth-resolver"),
                        ],
                        "llm_settings": {
                            "model_name": "mixed-orchestrator-model",
                            "model_project_id": "00000000-0000-0000-0000-000000000023",
                            "max_tokens": 2048,
                            "reasoning_effort": null,
                            "temperature": 0.2,
                            "openai_compatible": true
                        }
                    }),
                ),
                application_runtime_response(
                    32,
                    42,
                    &mixed_guardrail_child_version(
                        "sensitive-model",
                        "sensitive evidence",
                        "https://sensitive.example.invalid/v1/mcp",
                        "lookup_sensitive",
                    ),
                ),
                application_runtime_response(
                    33,
                    43,
                    &mixed_guardrail_child_version(
                        "auth-model",
                        "authorized evidence",
                        "https://auth.example.invalid/v1/mcp",
                        "lookup_auth",
                    ),
                ),
            ]
        })
        .collect::<VecDeque<_>>();
    let outcomes = vec![
        model_response_for(
            "mixed-orchestrator-model",
            pipeline_mixed_saved_agent_call_response(),
        ),
        model_response_for(
            "sensitive-model",
            pipeline_named_mcp_tool_call_response("call_sensitive_mcp", "lookup_sensitive"),
        ),
        model_response_for(
            "auth-model",
            pipeline_named_mcp_tool_call_response(
                "call_auth_mcp",
                &crate::toolkits::DelegatedAuthorizationRequirement::new(
                    "authorized evidence".to_owned(),
                    "mcp".to_owned(),
                    "https://auth.example.invalid/v1/mcp".to_owned(),
                    None,
                    None,
                )
                .unwrap()
                .authorization_tool_name(),
            ),
        ),
        model_response_for(
            "auth-model",
            pipeline_named_mcp_tool_call_response("call_auth_operation", "lookup_auth"),
        ),
        model_response_for(
            "sensitive-model",
            pipeline_text_response("sensitive leaf complete"),
        ),
        model_response_for("auth-model", pipeline_text_response("auth leaf complete")),
        model_response_for(
            "mixed-orchestrator-model",
            pipeline_text_response("mixed guardrails complete"),
        ),
    ];
    pipeline_runtime_from_responses_with_capture(responses, outcomes, calls, paths)
}

fn mixed_guardrail_child_version(
    model_name: &str,
    toolkit_name: &str,
    server_url: &str,
    tool_name: &str,
) -> Value {
    json!({
        "agent_type": "agent",
        "instructions": "Read the selected release evidence.",
        "meta": {},
        "variables": [],
        "tools": [{
            "id": "00000000-0000-0000-0000-000000000092",
            "type": "mcp",
            "toolkit_name": toolkit_name,
            "settings": {
                "url": server_url,
                "headers": null,
                "client_id": null,
                "client_secret": null,
                "scopes": null,
                "timeout": 30,
                "selected_tools": [tool_name],
                "enable_caching": true,
                "cache_ttl": 300,
                "ssl_verify": true
            }
        }],
        "llm_settings": {
            "model_name": model_name,
            "model_project_id": "00000000-0000-0000-0000-000000000024",
            "max_tokens": 2048,
            "reasoning_effort": null,
            "temperature": 0.2,
            "openai_compatible": true
        }
    })
}

fn application_runtime_response(
    application_number: u128,
    version_number: u128,
    version_details: &Value,
) -> RuntimeReply {
    runtime_response(&json!({
        "schema_version": "elitea.runtime.application-version.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "application_id": ApplicationId::from_test_number(application_number),
        "version_id": ApplicationVersionId::from_test_number(version_number),
        "version_details": version_details
    }))
}

async fn collect_pipeline_pause(
    mut invocation: AssembledNativeAgentInvocation<PipelineAgentCompletion>,
) -> (Vec<Value>, Option<adk_rust::Event>) {
    invocation
        .project_start(timestamp(0))
        .expect("pipeline pause browser start");
    let (mut run, mut projector, _completion) = invocation.start().expect("pipeline pause start");
    let mut browser_interrupts = Vec::new();
    let mut graph_interrupt = None;
    while let Some(event) = run.next_event().await.expect("pipeline pause event") {
        if event
            .provider_metadata
            .contains_key(adk_rust::graph::interrupt::INTERRUPT_METADATA_KEY)
        {
            graph_interrupt = Some(event.clone());
        }
        browser_interrupts.extend(
            projector
                .project(&event)
                .expect("pipeline pause projection")
                .into_iter()
                .map(|event| current(&event))
                .filter(|event| event["type"] == "agent_hitl_interrupt"),
        );
    }
    assert!(projector.is_paused());
    (browser_interrupts, graph_interrupt)
}

async fn collect_pipeline_pause_events(
    mut invocation: AssembledNativeAgentInvocation<PipelineAgentCompletion>,
) -> (Vec<Value>, Option<adk_rust::Event>) {
    invocation
        .project_start(timestamp(0))
        .expect("pipeline pause browser start");
    let (mut run, mut projector, _completion) = invocation.start().expect("pipeline pause start");
    let mut browser_events = Vec::new();
    let mut graph_interrupt = None;
    while let Some(event) = run.next_event().await.expect("pipeline pause event") {
        if event
            .provider_metadata
            .contains_key(adk_rust::graph::interrupt::INTERRUPT_METADATA_KEY)
        {
            graph_interrupt = Some(event.clone());
        }
        browser_events.extend(
            projector
                .project(&event)
                .expect("pipeline pause projection")
                .into_iter()
                .map(|event| current(&event)),
        );
    }
    assert!(projector.is_paused());
    (browser_events, graph_interrupt)
}

async fn collect_pipeline_completion(
    mut invocation: AssembledNativeAgentInvocation<PipelineAgentCompletion>,
) -> Vec<Value> {
    invocation
        .project_start(timestamp(1))
        .expect("pipeline resume browser start");
    let (mut run, mut projector, completion) = invocation.start().expect("pipeline resume start");
    let mut browser = Vec::new();
    while let Some(event) = run.next_event().await.expect("pipeline resume event") {
        browser.extend(
            projector
                .project(&event)
                .expect("pipeline resume projection")
                .into_iter()
                .map(|event| current(&event)),
        );
    }
    let completed = completion
        .select()
        .await
        .expect("pipeline resume completion");
    browser.extend(
        projector
            .finish_after_eos(completed, timestamp(2))
            .expect("pipeline resumed browser completion")
            .into_iter()
            .map(|event| current(&event)),
    );
    browser
}

fn pipeline_application_resume_request(
    interrupt_ids: Vec<String>,
    action: &str,
    value: &str,
    digest: [u8; 32],
) -> super::request::AgentExecutionRequest {
    let single = interrupt_ids.len() == 1;
    let mut resume = agent_pipeline_request("release-agent", "agent");
    resume.binding.request_content_digest = digest;
    resume.payload.should_continue = true;
    resume.payload.hitl_resume = true;
    resume.payload.hitl_action = single.then(|| action.to_owned());
    resume.payload.hitl_value = single.then(|| value.to_owned());
    resume.payload.hitl_decisions = interrupt_ids
        .into_iter()
        .map(|interrupt_id| {
            json!({
                "interrupt_id": interrupt_id,
                "tool_call_id": "call_mcp",
                "action": action,
                "value": value,
            })
        })
        .collect();
    resume
}

fn pipeline_application_authorization_resume_request(
    interrupt_ids: Vec<String>,
    action: &str,
    digest: [u8; 32],
) -> super::request::AgentExecutionRequest {
    let single = interrupt_ids.len() == 1;
    let mut resume = agent_pipeline_request("release-agent", "agent");
    resume.binding.request_content_digest = digest;
    resume.payload.should_continue = true;
    resume.payload.hitl_resume = true;
    resume.payload.hitl_action = single.then(|| action.to_owned());
    resume.payload.hitl_value = single.then(String::new);
    resume.payload.hitl_decisions = interrupt_ids
        .into_iter()
        .map(|interrupt_id| {
            json!({
                "interrupt_id": interrupt_id,
                "tool_call_id": "call_mcp",
                "guardrail_type": "mcp_auth",
                "action": action,
                "value": "",
            })
        })
        .collect();
    if action == "authorize" {
        resume.payload.mcp_tokens.insert(
            "https://mcp.example.invalid/v1/mcp".to_owned(),
            json!({"access_token": "runtime-secret"}),
        );
    } else {
        resume
            .payload
            .user_declined_mcp_servers
            .push(json!({"server_url": "https://mcp.example.invalid/v1/mcp"}));
    }
    resume
}

fn saved_application_tool(application_number: u128, version_number: u128, alias: &str) -> Value {
    saved_application_tool_with_id(45, application_number, version_number, alias)
}

fn saved_application_tool_with_id(
    toolkit_number: u128,
    application_number: u128,
    version_number: u128,
    alias: &str,
) -> Value {
    json!({
        "id": ToolkitId::from_test_number(toolkit_number),
        "type": "application",
        "name": alias,
        "description": "Resolve one release name.",
        "author_id": "00000000-0000-0000-0000-000000000011",
        "settings": {
            "application_id": ApplicationId::from_test_number(application_number),
            "application_version_id": ApplicationVersionId::from_test_number(version_number)
        },
        "meta": {},
        "created_at": "2026-08-21T10:00:00Z",
        "toolkit_name": alias,
        "author": null,
        "agent_type": "agent",
        "online": null,
        "icon_meta": null,
        "variables": [],
        "is_pinned": false,
        "indexes_count": null
    })
}

fn model_response_for(model: &'static str, response: Response<Body>) -> TestModelGatewayOutcome {
    TestModelGatewayOutcome::ResponseForModel { model, response }
}

fn pipeline_parallel_saved_agent_call_response() -> Response<Body> {
    let raw = concat!(
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_first\",\"type\":\"function\",\"function\":{\"name\":\"elitea_agent_2fff8df93d84de7cd81251b2\",\"arguments\":\"{\\\"task\\\":\\\"Resolve first release\\\"}\"}},{\"index\":1,\"id\":\"call_last\",\"type\":\"function\",\"function\":{\"name\":\"elitea_agent_2fff8df93d84de7cd81251b2\",\"arguments\":\"{\\\"task\\\":\\\"Resolve second release\\\"}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n",
        "data: [DONE]\n\n",
    );
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}

fn pipeline_mixed_saved_agent_call_response() -> Response<Body> {
    let raw = concat!(
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_sensitive_child\",\"type\":\"function\",\"function\":{\"name\":\"elitea_agent_2fff8df93d84de7cd81251b2\",\"arguments\":\"{\\\"task\\\":\\\"Resolve sensitive evidence\\\"}\"}},{\"index\":1,\"id\":\"call_auth_child\",\"type\":\"function\",\"function\":{\"name\":\"elitea_agent_9ab319ba14f3ad33742e9bd7\",\"arguments\":\"{\\\"task\\\":\\\"Resolve authorized evidence\\\"}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n",
        "data: [DONE]\n\n",
    );
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}

fn pipeline_mcp_tool_call_response() -> Response<Body> {
    let raw = concat!(
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_mcp\",\"type\":\"function\",\"function\":{\"name\":\"lookup_release\",\"arguments\":\"{\\\"release\\\":\\\"1.2\\\"}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n",
        "data: [DONE]\n\n",
    );
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}

fn pipeline_colliding_mcp_tool_call_response() -> Response<Body> {
    let raw = concat!(
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_release\",\"type\":\"function\",\"function\":{\"name\":\"release_intelligence__lookup_release\",\"arguments\":\"{\\\"release\\\":\\\"1.2\\\"}\"}},{\"index\":1,\"id\":\"call_audit\",\"type\":\"function\",\"function\":{\"name\":\"audit_intelligence__lookup_release\",\"arguments\":\"{\\\"release\\\":\\\"1.2\\\"}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n",
        "data: [DONE]\n\n",
    );
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}

fn pipeline_ask_user_call_response() -> Response<Body> {
    let raw = concat!(
        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_ask_user\",\"type\":\"function\",\"function\":{\"name\":\"ask_user\",\"arguments\":\"{\\\"questions\\\":[{\\\"question\\\":\\\"Which environment should I use?\\\",\\\"header\\\":\\\"Environment\\\",\\\"options\\\":[{\\\"label\\\":\\\"Staging\\\"},{\\\"label\\\":\\\"Production\\\"}]}]}\"}}]},\"finish_reason\":null}]}\n\n",
        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n",
        "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n",
        "data: [DONE]\n\n",
    );
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}

fn pipeline_named_mcp_tool_call_response(call_id: &str, tool_name: &str) -> Response<Body> {
    let raw = format!(
        "data: {{\"choices\":[{{\"delta\":{{\"tool_calls\":[{{\"index\":0,\"id\":{call_id:?},\"type\":\"function\",\"function\":{{\"name\":{tool_name:?},\"arguments\":\"{{\\\"release\\\":\\\"1.2\\\"}}\"}}}}]}},\"finish_reason\":null}}]}}\n\ndata: {{\"choices\":[{{\"delta\":{{}},\"finish_reason\":\"tool_calls\"}}]}}\n\ndata: {{\"choices\":[],\"usage\":{{\"prompt_tokens\":3,\"completion_tokens\":2}}}}\n\ndata: [DONE]\n\n"
    );
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}

fn sensitive_pipeline_mcp_policy() -> Arc<ToolAdmissionPolicy> {
    Arc::new(runtime_tool_policy(&json!({
        "toolkit_security": {
            "sensitive_tools": {"mcp": ["lookup_release"]},
            "sensitive_action_company_name": "Example Org"
        }
    })))
}

fn pipeline_text_response(text: &str) -> Response<Body> {
    use std::fmt::Write as _;
    let mut raw = String::new();
    for chunk in text.chars() {
        write!(
            &mut raw,
            "data: {{\"choices\":[{{\"delta\":{{\"content\":{:?}}},\"finish_reason\":null}}]}}\n\n",
            chunk.to_string()
        )
        .expect("SSE fixture");
    }
    raw.push_str("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n");
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}

fn runtime_tool_policy(value: &Value) -> ToolAdmissionPolicy {
    let runtime = value.as_object().expect("runtime policy object");
    ToolAdmissionPolicy::from_runtime_config(runtime).expect("runtime tool policy")
}

fn authorized(request: &super::request::AgentExecutionRequest) -> AuthorizedNativeAssembly<'_> {
    AuthorizedNativeAssembly::new(
        request,
        test_runtime_context_authority(),
        AuthorizedNativeCommandBinding::fixture(),
    )
}

fn authorized_execution<'a>(
    request: &'a super::request::AgentExecutionRequest,
    execution_id: &str,
) -> AuthorizedNativeAssembly<'a> {
    AuthorizedNativeAssembly::from_authorized(
        request,
        test_runtime_context_authority(),
        crate::protocol::control::test_session_authority_for(execution_id, 3),
        Arc::new(crate::state::TestStateWriterLease::current()),
        AuthorizedNativeCommandBinding::fixture_for_execution(execution_id),
    )
}

/// [`authorized_execution`] whose claim carries Main's paused writer (FU-269).
fn authorized_execution_with_paused_writer<'a>(
    request: &'a super::request::AgentExecutionRequest,
    execution_id: &str,
    writer: Option<crate::protocol::elitea::runtime::v1::PausedWriterV1>,
) -> AuthorizedNativeAssembly<'a> {
    AuthorizedNativeAssembly::from_authorized(
        request,
        test_runtime_context_authority(),
        crate::protocol::control::test_session_authority_for(execution_id, 3)
            .with_paused_writer_for_test(writer),
        Arc::new(crate::state::TestStateWriterLease::current()),
        AuthorizedNativeCommandBinding::fixture_for_execution(execution_id),
    )
}

fn admission_error(
    result: Result<
        super::runtime::AdmittedPipelineNativeAssembly<'_>,
        super::runtime::NativeAgentAssemblyError,
    >,
) -> super::runtime::NativeAgentAssemblyError {
    match result {
        Ok(_) => panic!("invalid pipeline admission succeeded"),
        Err(error) => error,
    }
}

fn assert_direct_tool_node_message(error: &super::runtime::NativeAgentAssemblyError) {
    let message = error.to_string();
    assert!(message.contains("direct tool node"), "{message}");
    assert!(!message.contains("LLM node"), "{message}");
}

fn timestamp(second: u32) -> chrono::DateTime<Utc> {
    Utc.with_ymd_and_hms(2026, 8, 20, 12, 0, second)
        .single()
        .expect("fixture timestamp")
}

fn current(event: &NodeEventV1) -> Value {
    serde_json::from_slice(
        &encode_current_node_event_json(event).expect("valid projected browser event"),
    )
    .expect("projected event JSON")
}

fn private_pipeline_session_id(request: &super::request::AgentExecutionRequest) -> String {
    let profile = PipelineExecutionProfile::validate(request, false).expect("pipeline profile");
    OrdinaryNativeAgentPlan::from_authorized_pipeline(
        request,
        profile.shell(),
        &AuthorizedNativeCommandBinding::fixture(),
        &request.payload.input_attachments,
        false,
        false,
    )
    .expect("pipeline plan")
    .session_id()
    .to_owned()
}

/// The deterministic id of the graph call that `node` of `request` makes at `step`.
fn graph_call_id(
    request: &super::request::AgentExecutionRequest,
    node: &str,
    step: usize,
) -> String {
    let profile = PipelineExecutionProfile::validate(request, false).expect("pipeline profile");
    super::pipeline::scoped_applications::scoped_graph_call_id(
        &private_pipeline_session_id(request),
        node,
        step,
        profile.definition().definition_digest(),
    )
}

fn resume_request(interrupt_id: &str) -> super::request::AgentExecutionRequest {
    let mut request = pipeline_request();
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some("approve".to_owned());
    request.payload.hitl_value = Some(String::new());
    request.payload.hitl_decisions = vec![json!({
        "interrupt_id": interrupt_id,
        "tool_call_id": "",
        "action": "approve",
        "value": ""
    })];
    request.payload.user_input = super::request::UserInput::Text(
        "this transport marker must not become resumed graph input".to_owned(),
    );
    request
}

#[test]
fn authorized_pipeline_admission_is_distinct_from_direct_agent_admission() {
    let pipeline = pipeline_request();
    let admitted = authorized(&pipeline)
        .admit_pipeline()
        .expect("stored pipeline admission");
    assert!(!admitted.is_resume());
    assert_eq!(admitted.profile().definition().entry_point(), "review");
    assert_eq!(admitted.profile().definition().node_count(), 1);

    let direct = ordinary_request(AgentExecutionKind::Application);
    let error = admission_error(authorized(&direct).admit_pipeline());
    assert_eq!(
        error.code(),
        NativeAgentAssemblyErrorCode::UnsupportedCapability
    );
}

#[test]
fn pipeline_session_tokens_preserve_fresh_and_regeneration_intent() {
    for regenerate in [false, true] {
        let mut pipeline = pipeline_request();
        pipeline.payload.is_regenerate = regenerate;
        pipeline.payload.mcp_tokens.insert(
            "credential:https://issuer.example".to_owned(),
            json!({"access_token": "test-session-token"}),
        );
        let admitted = authorized(&pipeline)
            .admit_pipeline()
            .expect("session credentials must not imply an interrupt resume");
        let (_, _, _, _, start, _, _, _) = admitted.into_parts();
        if regenerate {
            assert!(matches!(start, PipelineNativeStart::Regenerate));
        } else {
            assert!(matches!(start, PipelineNativeStart::Fresh));
        }
    }
}

#[test]
fn pipeline_resume_admits_distinct_node_and_tool_decision_envelopes_before_checkpoint_join() {
    let mut pipeline = pipeline_request();
    pipeline.payload.should_continue = true;
    pipeline.payload.hitl_resume = true;
    pipeline.payload.hitl_action = Some("approve".to_owned());
    pipeline.payload.hitl_value = Some(String::new());
    pipeline.payload.hitl_decisions = vec![json!({
        "interrupt_id": "hitl_g1:checkpoint-bound",
        "tool_call_id": "",
        "action": "approve",
        "value": ""
    })];
    let admitted = authorized(&pipeline)
        .admit_pipeline()
        .expect("pipeline HITL admission");
    assert!(admitted.is_resume());

    pipeline.payload.hitl_decisions[0]["tool_call_id"] = json!("tool-call-1");
    let admitted = authorized(&pipeline)
        .admit_pipeline()
        .expect("Toolkit-call decision envelope admission");
    assert!(admitted.is_resume());
}

#[test]
fn pipeline_mcp_authorization_envelope_is_not_admitted_as_printer_text() {
    let mut pipeline = pipeline_request();
    pipeline.payload.should_continue = true;
    pipeline.payload.hitl_resume = false;
    pipeline.payload.mcp_tokens.insert(
        "https://mcp.example.invalid/v1/mcp".to_owned(),
        json!({"access_token": "runtime-secret"}),
    );
    let admitted = authorized(&pipeline)
        .admit_pipeline()
        .expect("MCP authorization admission");
    let (_, _, _, _, start, _, _, _) = admitted.into_parts();
    assert!(matches!(start, PipelineNativeStart::McpAuthorization(_)));

    let mut malformed = pipeline_request();
    malformed.payload.should_continue = true;
    malformed.payload.ignored_mcp_servers = vec![json!({
        "server_url": "https://mcp.example.invalid/v1/mcp"
    })];
    let error = admission_error(authorized(&malformed).admit_pipeline());
    assert_eq!(error.code(), NativeAgentAssemblyErrorCode::InvalidInput);
}

#[test]
fn malformed_pipeline_tools_fail_and_llm_yaml_is_admitted_without_authority() {
    let mut with_tools = pipeline_request();
    with_tools
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture")
        .insert("tools".to_owned(), json!([{"type": "github"}]));
    let error = admission_error(authorized(&with_tools).admit_pipeline());
    assert_eq!(error.code(), NativeAgentAssemblyErrorCode::InvalidInput);

    let mut llm_node = pipeline_request();
    llm_node
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture")
        .insert(
            "instructions".to_owned(),
            json!("entry_point: draft\nnodes:\n  - id: draft\n    type: llm\n"),
        );
    let admitted = authorized(&llm_node)
        .admit_pipeline()
        .expect("authority-free LLM definition admission");
    assert_eq!(admitted.profile().definition().node_count(), 1);
}

#[test]
fn llm_tool_scope_is_exact_sensitive_tools_bind_and_blocked_authority_fails_closed() {
    let allowed = llm_pipeline_request(
        "release_repository",
        &["list_branches_in_repo"],
        &["list_branches_in_repo"],
    );
    let empty_policy = runtime_tool_policy(&json!({}));
    authorized(&allowed)
        .admit_pipeline_with_policy(&empty_policy)
        .expect("exact frozen LLM tool scope");

    let unknown_alias = llm_pipeline_request(
        "other_repository",
        &["list_branches_in_repo"],
        &["list_branches_in_repo"],
    );
    let error =
        admission_error(authorized(&unknown_alias).admit_pipeline_with_policy(&empty_policy));
    assert_eq!(error.code(), NativeAgentAssemblyErrorCode::InvalidInput);

    let outside_selection = llm_pipeline_request(
        "release_repository",
        &["get_issues"],
        &["list_branches_in_repo"],
    );
    let error =
        admission_error(authorized(&outside_selection).admit_pipeline_with_policy(&empty_policy));
    assert_eq!(error.code(), NativeAgentAssemblyErrorCode::InvalidInput);

    for policy in [
        runtime_tool_policy(&json!({
            "toolkit_security": {"blocked_toolkits": ["gitlab_org"]}
        })),
        runtime_tool_policy(&json!({
            "toolkit_security": {
                "blocked_tools": {"gitlab_org": ["list_branches_in_repo"]}
            }
        })),
    ] {
        let error = admission_error(authorized(&allowed).admit_pipeline_with_policy(&policy));
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        );
        let message = error.to_string();
        assert!(message.contains("LLM node"), "{message}");
        assert!(!message.contains("direct tool node"), "{message}");
    }

    let sensitive = runtime_tool_policy(&json!({
        "toolkit_security": {
            "sensitive_tools": {"gitlab_org": ["list_branches_in_repo"]}
        }
    }));
    authorized(&allowed)
        .admit_pipeline_with_policy(&sensitive)
        .expect("sensitive LLM tool binds to native confirmation");
}

#[test]
fn toolkit_node_scope_is_exact_and_sensitive_read_is_bound_for_graph_confirmation() {
    let allowed = toolkit_pipeline_request("release_repository", &["get_issues"], "get_issues");
    let empty_policy = runtime_tool_policy(&json!({}));
    authorized(&allowed)
        .admit_pipeline_with_policy(&empty_policy)
        .expect("exact frozen direct Toolkit scope");

    for invalid in [
        toolkit_pipeline_request("other_repository", &["get_issues"], "get_issues"),
        toolkit_pipeline_request(
            "release_repository",
            &["list_branches_in_repo"],
            "get_issues",
        ),
    ] {
        let error = admission_error(authorized(&invalid).admit_pipeline_with_policy(&empty_policy));
        assert_eq!(error.code(), NativeAgentAssemblyErrorCode::InvalidInput);
        assert_direct_tool_node_message(&error);
    }

    for policy in [
        runtime_tool_policy(&json!({
            "toolkit_security": {"blocked_toolkits": ["gitlab_org"]}
        })),
        runtime_tool_policy(&json!({
            "toolkit_security": {"blocked_tools": {"gitlab_org": ["get_issues"]}}
        })),
    ] {
        let error = admission_error(authorized(&allowed).admit_pipeline_with_policy(&policy));
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        );
        assert_direct_tool_node_message(&error);
    }
    let sensitive = runtime_tool_policy(&json!({
        "toolkit_security": {"sensitive_tools": {"gitlab_org": ["get_issues"]}}
    }));
    authorized(&allowed)
        .admit_pipeline_with_policy(&sensitive)
        .expect("sensitive direct read is admitted for checkpointed confirmation");
}

#[test]
fn mcp_node_scope_is_exact_and_sensitive_read_uses_the_graph_confirmation() {
    let allowed = mcp_pipeline_request(
        "release intelligence",
        &["lookup_release"],
        "lookup_release",
    );
    let empty_policy = runtime_tool_policy(&json!({}));
    authorized(&allowed)
        .admit_pipeline_with_policy(&empty_policy)
        .expect("exact frozen direct MCP scope");

    for invalid in [
        mcp_pipeline_request("other MCP", &["lookup_release"], "lookup_release"),
        mcp_pipeline_request(
            "release intelligence",
            &["other_release_tool"],
            "lookup_release",
        ),
    ] {
        let error = admission_error(authorized(&invalid).admit_pipeline_with_policy(&empty_policy));
        assert_eq!(error.code(), NativeAgentAssemblyErrorCode::InvalidInput);
        assert_direct_tool_node_message(&error);
    }

    for policy in [
        runtime_tool_policy(&json!({
            "toolkit_security": {"blocked_toolkits": ["mcp"]}
        })),
        runtime_tool_policy(&json!({
            "toolkit_security": {"blocked_tools": {"mcp": ["lookup_release"]}}
        })),
    ] {
        let error = admission_error(authorized(&allowed).admit_pipeline_with_policy(&policy));
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::UnsupportedCapability
        );
        assert_direct_tool_node_message(&error);
    }
    let sensitive = runtime_tool_policy(&json!({
        "toolkit_security": {"sensitive_tools": {"mcp": ["lookup_release"]}}
    }));
    authorized(&allowed)
        .admit_pipeline_with_policy(&sensitive)
        .expect("sensitive MCP read is admitted for checkpointed confirmation");

    let configured_as_mcp =
        toolkit_pipeline_request("release_repository", &["get_issues"], "get_issues");
    let mut configured_as_mcp = configured_as_mcp;
    let instructions = configured_as_mcp
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("pipeline version")
        .get("instructions")
        .and_then(Value::as_str)
        .expect("pipeline instructions")
        .replace("type: toolkit", "type: mcp");
    configured_as_mcp
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("pipeline version")
        .insert("instructions".to_owned(), json!(instructions));
    let error =
        admission_error(authorized(&configured_as_mcp).admit_pipeline_with_policy(&empty_policy));
    assert_eq!(error.code(), NativeAgentAssemblyErrorCode::InvalidInput);
}

#[test]
fn agent_node_scope_requires_one_exact_allowed_saved_application_or_pipeline() {
    let allowed = agent_pipeline_request("release-agent", "agent");
    let empty_policy = runtime_tool_policy(&json!({}));
    let admitted = authorized(&allowed)
        .admit_pipeline_with_policy(&empty_policy)
        .expect("exact frozen Agent participant");
    assert!(admitted.profile().definition().has_application_nodes());

    let child_pipeline = agent_pipeline_request("release-agent", "pipeline");
    authorized(&child_pipeline)
        .admit_pipeline_with_policy(&empty_policy)
        .expect("saved pipeline is a valid Agent-node participant kind");

    for invalid in [
        agent_pipeline_request("other-agent", "agent"),
        agent_pipeline_request("release-agent", "openai"),
    ] {
        let error = admission_error(authorized(&invalid).admit_pipeline_with_policy(&empty_policy));
        assert_eq!(error.code(), NativeAgentAssemblyErrorCode::InvalidInput);
    }

    let mut duplicate_identity = agent_pipeline_request("release-agent", "agent");
    let version = duplicate_identity
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture");
    let instructions = version
        .get("instructions")
        .and_then(Value::as_str)
        .expect("Agent pipeline YAML")
        .replace("transition: END", "transition: delegate_again");
    version.insert(
        "instructions".to_owned(),
        json!(format!(
            "{instructions}  - id: delegate_again\n    type: agent\n    tool: release-agent-copy\n    input_mapping:\n      task: {{type: fixed, value: 'Summarize again'}}\n    output: [answer, messages]\n    transition: END\n"
        )),
    );
    let tools = version
        .get_mut("tools")
        .and_then(Value::as_array_mut)
        .expect("saved participant list");
    let mut duplicate = tools[0].clone();
    duplicate["id"] = json!("00000000-0000-0000-0000-000000000045");
    duplicate["name"] = json!("release-agent-copy");
    duplicate["toolkit_name"] = json!("release-agent-copy");
    tools.push(duplicate);
    let error =
        admission_error(authorized(&duplicate_identity).admit_pipeline_with_policy(&empty_policy));
    assert_eq!(error.code(), NativeAgentAssemblyErrorCode::InvalidInput);

    let blocked = runtime_tool_policy(&json!({
        "toolkit_security": {"blocked_toolkits": ["application"]}
    }));
    let error = admission_error(authorized(&allowed).admit_pipeline_with_policy(&blocked));
    assert_eq!(
        error.code(),
        NativeAgentAssemblyErrorCode::UnsupportedCapability
    );
}

#[tokio::test]
async fn direct_saved_agent_node_streams_one_exact_pipeline_hierarchy() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let (platform, model_facade, calls, paths) = direct_agent_pipeline_runtime();
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade);
    let mut request = agent_pipeline_request("release-agent", "agent");
    let instructions = request.payload.application["version_details"]["instructions"]
        .as_str()
        .expect("saved pipeline YAML")
        .replace("delegate", "Agent 1");
    request.payload.application["version_details"]["instructions"] = json!(instructions);
    let mut invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("authorized direct-agent participant");
    invocation
        .project_start(timestamp(0))
        .expect("browser start");
    let (mut run, mut projector, completion) = invocation.start().expect("pipeline start");
    let mut browser = Vec::new();
    while let Some(event) = run.next_event().await.expect("pipeline Agent event") {
        let projected = projector
            .project(&event)
            .expect("pipeline Agent projection");
        browser.extend(projected.into_iter().map(|event| current(&event)));
    }
    let selected = completion
        .select()
        .await
        .expect("pipeline Agent result selection");
    browser.extend(
        projector
            .finish_after_eos(selected, timestamp(1))
            .expect("pipeline Agent browser completion")
            .into_iter()
            .map(|event| current(&event)),
    );

    let nested = browser
        .iter()
        .filter(|event| {
            event["response_metadata"]["parent_agent_path"]
                .as_array()
                .is_some_and(|path| !path.is_empty())
        })
        .collect::<Vec<_>>();
    assert!(!nested.is_empty(), "missing nested hierarchy: {browser:?}");
    for event in nested {
        let path = event["response_metadata"]["parent_agent_path"]
            .as_array()
            .expect("nested Agent path");
        assert_eq!(path.len(), 1);
        assert_eq!(path[0]["name"], "release-agent");
        assert_eq!(path[0]["sibling_ordinal"], 1);
        assert!(
            path[0]["call_id"]
                .as_str()
                .is_some_and(|call_id| call_id.starts_with("pipeline-v2:Agent1:"))
        );
    }
    for event in &browser {
        for field in ["name", "tool_name"] {
            assert_ne!(
                event[field], "Agent1",
                "internal node ID became a display label"
            );
            assert_ne!(
                event[field], "Agent 1",
                "legacy node ID became a display label"
            );
        }
    }
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "direct child summary"),
        "missing direct child summary: {browser:?}"
    );
    assert_eq!(calls.load(Ordering::Acquire), 2);
    assert_eq!(
        paths.lock().expect("runtime paths").as_slice(),
        [
            "elitea-client-token",
            "applications/00000000-0000-0000-0000-000000000003/versions/00000000-0000-0000-0000-000000000004"
        ]
    );
}

#[tokio::test(flavor = "current_thread")]
async fn direct_saved_agent_node_resumes_exact_descendant_confirmation_from_graph_checkpoint() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let (platform, model_facade, context_calls, _paths) = sensitive_direct_agent_pipeline_runtime();
    let connections = Arc::new(AtomicUsize::new(0));
    let tool_calls = Arc::new(AtomicUsize::new(0));
    let connector = Arc::new(PipelineMcpConnector {
        connections: Arc::clone(&connections),
        tool_calls: Arc::clone(&tool_calls),
        read_only: true,
    });
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade)
    .with_mcp_connector(connector)
    .with_tool_policy(sensitive_pipeline_mcp_policy());
    let request = agent_pipeline_request("release-agent", "agent");
    let private_thread = private_pipeline_session_id(&request);
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("authorized sensitive direct-agent participant");
    let (browser_interrupts, graph_interrupt) = collect_pipeline_pause(invocation).await;
    assert_eq!(browser_interrupts.len(), 1);
    let public = &browser_interrupts[0];
    assert_eq!(
        public["response_metadata"]["parent_agent_path"],
        json!([{
            "name": "release-agent",
            "call_id": graph_call_id(&request, "delegate", 0),
            "sibling_ordinal": 1,
        }])
    );
    let interrupt_id = public["response_metadata"]["hitl_interrupts"][0]["interrupt_id"]
        .as_str()
        .expect("descendant interrupt identity")
        .to_owned();
    let graph_interrupt = graph_interrupt.expect("internal graph checkpoint event");
    let binding =
        pipeline_application_event_binding(&graph_interrupt, "elitea-agent", &private_thread)
            .expect("pipeline Application checkpoint binding");
    assert_eq!(binding.node_name(), "delegate");
    assert_eq!(
        binding.application_call_id(),
        graph_call_id(&request, "delegate", 0)
    );
    assert_eq!(binding.interrupt_ids(), [interrupt_id.as_str()]);
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);

    let resume = pipeline_application_resume_request(vec![interrupt_id], "approve", "", [8; 32]);
    let invocation = assembler
        .assemble(authorized(&resume))
        .await
        .expect("checkpoint-bound descendant resume");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "child resumed summary")
    );
    assert_eq!(tool_calls.load(Ordering::Acquire), 1);
    assert_eq!(connections.load(Ordering::Acquire), 2);
    assert_eq!(context_calls.load(Ordering::Acquire), 4);
}

#[tokio::test(flavor = "current_thread")]
async fn pipeline_agent_node_resumes_parallel_nested_confirmations_without_identity_collisions() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let (platform, model_facade, context_calls, _paths) = recursive_sensitive_pipeline_runtime();
    let connections = Arc::new(AtomicUsize::new(0));
    let tool_calls = Arc::new(AtomicUsize::new(0));
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade)
    .with_mcp_connector(Arc::new(PipelineMcpConnector {
        connections: Arc::clone(&connections),
        tool_calls: Arc::clone(&tool_calls),
        read_only: true,
    }))
    .with_tool_policy(sensitive_pipeline_mcp_policy());
    let request = agent_pipeline_request("release-agent", "agent");
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("recursive pipeline Agent participant");
    let (interrupts, graph_interrupt) = collect_pipeline_pause(invocation).await;
    assert!(graph_interrupt.is_some());
    assert_eq!(interrupts.len(), 2);
    let paths = interrupts
        .iter()
        .map(|event| event["response_metadata"]["parent_agent_path"].clone())
        .collect::<HashSet<_>>();
    assert_eq!(
        paths,
        HashSet::from([
            json!([
                {"name": "release-agent", "call_id": graph_call_id(&request, "delegate", 0), "sibling_ordinal": 1},
                {"name": "name-resolver", "call_id": "call_first", "sibling_ordinal": 1},
            ]),
            json!([
                {"name": "release-agent", "call_id": graph_call_id(&request, "delegate", 0), "sibling_ordinal": 1},
                {"name": "name-resolver", "call_id": "call_last", "sibling_ordinal": 2},
            ]),
        ])
    );
    let mut interrupt_ids = interrupts
        .iter()
        .map(|event| {
            event["response_metadata"]["hitl_interrupts"][0]["interrupt_id"]
                .as_str()
                .expect("parallel descendant interrupt identity")
                .to_owned()
        })
        .collect::<Vec<_>>();
    interrupt_ids.sort_unstable();
    assert_ne!(interrupt_ids[0], interrupt_ids[1]);
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);

    let partial =
        pipeline_application_resume_request(vec![interrupt_ids[0].clone()], "approve", "", [5; 32]);
    let partial = assembler.assemble(authorized(&partial)).await;
    let Err(partial) = partial else {
        panic!("partial parallel descendant decision set resumed the graph");
    };
    assert_eq!(partial.code(), NativeAgentAssemblyErrorCode::InvalidInput);
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);

    let resume = pipeline_application_resume_request(interrupt_ids, "approve", "", [7; 32]);
    let invocation = assembler
        .assemble(authorized(&resume))
        .await
        .expect("parallel descendant checkpoint resume");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "parallel orchestrator summary"),
        "missing parallel orchestrator summary: {browser:?}"
    );
    assert_eq!(tool_calls.load(Ordering::Acquire), 2);
    assert_eq!(connections.load(Ordering::Acquire), 3);
    assert_eq!(context_calls.load(Ordering::Acquire), 9);
}

#[tokio::test(flavor = "current_thread")]
async fn pipeline_agent_variable_call_resumes_clarification() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let ((platform, model_facade, _, _), captured) = pipeline_runtime_cycles_with_capture(
        &json!({
            "agent_type":"agent", "instructions":"Audience={{audience}}",
            "variables":[{"name":"audience","value":"users"}],
            "meta":{"internal_tools":["ask_user"]}, "tools":[],
            "llm_settings":{"model_name":"child-model","model_project_id": "00000000-0000-0000-0000-000000000023",
                "max_tokens":2048,"openai_compatible":true}
        }),
        vec![
            TestModelGatewayOutcome::Response(pipeline_ask_user_call_response()),
            TestModelGatewayOutcome::Response(pipeline_text_response("clarified child")),
        ],
        2,
    );
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade);
    let mut request = agent_pipeline_request("release-agent", "agent");
    let instructions = request.payload.application["version_details"]["instructions"]
        .as_str()
        .unwrap()
        .replace(
            "    output:",
            "      audience: {type: fixed, value: operators}\n    output:",
        );
    request.payload.application["version_details"]["instructions"] = json!(instructions);
    let invocation = assembler.assemble(authorized(&request)).await.unwrap();
    let (interrupts, _) = collect_pipeline_pause(invocation).await;
    assert_eq!(interrupts.len(), 1);
    let pending = &interrupts[0]["response_metadata"]["hitl_interrupts"][0];
    let answer = r#"{"q1":"Staging"}"#;
    request.binding.request_content_digest = [17; 32];
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some("answer".to_owned());
    request.payload.hitl_value = Some(answer.to_owned());
    request.payload.hitl_decisions = vec![json!({
        "interrupt_id":pending["interrupt_id"], "tool_call_id":pending["tool_call_id"],
        "action":"answer", "value":answer
    })];
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("Agent node clarification resume");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "clarified child")
    );
    let captured = captured.lock().unwrap();
    assert_eq!(captured.len(), 2);
    for request in captured.iter() {
        let body: Value = serde_json::from_slice(&request.body).unwrap();
        assert!(body["messages"].as_array().unwrap().iter().any(|message| {
            message["role"] == "system"
                && message["content"]
                    .as_str()
                    .is_some_and(|s| s.contains("Audience=operators"))
        }));
    }
}

#[tokio::test(flavor = "current_thread")]
async fn pipeline_agent_node_resumes_parallel_nested_authorization_for_authorize_and_skip() {
    run_pipeline_agent_node_nested_authorization(true).await;
    run_pipeline_agent_node_nested_authorization(false).await;
}

#[tokio::test(flavor = "current_thread")]
#[allow(clippy::too_many_lines)] // One pause, exact resume, and sibling preservation form one proof.
async fn pipeline_parent_waits_for_single_child_authorization_before_final_answer() {
    for (completed_child, action) in [(0, "authorize"), (1, "authorize"), (0, "skip"), (1, "skip")]
    {
        let ((platform, model_facade, _, _), captured) = recursive_pipeline_runtime_with_capture(
            Some(completed_child),
            Some(action == "authorize"),
        );
        let tool_calls = Arc::new(AtomicUsize::new(0));
        let assembler = PipelineNativeAgentAssembler::with_state(
            Arc::new(InMemorySessionService::new()),
            Arc::new(MemoryCheckpointer::new()),
        )
        .with_runtime_clients(platform, model_facade)
        .with_mcp_connector(Arc::new(DelegatedAuthorizationPipelineMcpConnector {
            connections: Arc::new(AtomicUsize::new(0)),
            tool_calls: Arc::clone(&tool_calls),
        }));
        let request = agent_pipeline_request("release-agent", "agent");
        let invocation = assembler
            .assemble(authorized(&request))
            .await
            .expect("assemble");
        let (paused, _) = collect_pipeline_pause_events(invocation).await;
        let cards = paused
            .iter()
            .filter(|event| event["type"] == "mcp_authorization_required")
            .collect::<Vec<_>>();
        assert_eq!(
            cards.len(),
            1,
            "only the unfinished child needs authorization"
        );
        assert!(
            !paused
                .iter()
                .any(|event| event["content"] == "parallel orchestrator summary")
        );
        assert_eq!(
            captured.lock().expect("requests").len(),
            3,
            "the parent must wait after dispatching both children"
        );
        assert_eq!(tool_calls.load(Ordering::Acquire), 0);
        let interrupt_id = cards[0]["response_metadata"]["interrupt_id"]
            .as_str()
            .expect("interrupt")
            .to_owned();
        let resume =
            pipeline_application_authorization_resume_request(vec![interrupt_id], action, [19; 32]);
        let invocation = assembler
            .assemble(authorized(&resume))
            .await
            .expect("single nested authorization resume");
        let completed = collect_pipeline_completion(invocation).await;
        assert!(
            completed
                .iter()
                .any(|event| event["content"] == "parallel orchestrator summary")
        );
        assert_eq!(
            tool_calls.load(Ordering::Acquire),
            usize::from(action == "authorize")
        );
        assert_eq!(
            captured.lock().expect("requests").len(),
            if action == "authorize" { 6 } else { 5 },
            "resume must not rerun the already completed child"
        );
        let captured = captured.lock().expect("requests");
        let child_request: Value =
            serde_json::from_slice(&captured[3].body).expect("resumed child request JSON");
        assert_model_user_task(
            &child_request,
            if completed_child == 0 {
                "Resolve second release"
            } else {
                "Resolve first release"
            },
        );
        let final_request: Value =
            serde_json::from_slice(&captured.last().expect("parent request").body)
                .expect("model request JSON");
        assert_model_user_task(&final_request, "Summarize the release");
        let results = final_request["messages"]
            .as_array()
            .expect("model messages")
            .iter()
            .filter(|message| message["role"] == "tool")
            .map(|message| message["content"].as_str().expect("tool result"))
            .collect::<Vec<_>>();
        assert_eq!(results.len(), 2);
        assert!(
            results
                .iter()
                .any(|result| result.contains("first resolved leaf"))
        );
        assert!(
            results
                .iter()
                .any(|result| result.contains("second resolved leaf"))
        );
    }
}

fn assert_model_user_task(request: &Value, task: &str) {
    let user_messages = request["messages"]
        .as_array()
        .expect("model messages")
        .iter()
        .filter(|message| message["role"] == "user")
        .map(|message| message["content"].clone())
        .collect::<Vec<_>>();
    assert_eq!(user_messages, vec![json!([{"type": "text", "text": task}])]);
}

#[allow(clippy::too_many_lines)] // Pause, fail-closed partial set, and exact replay are one proof.
async fn run_pipeline_agent_node_nested_authorization(authorize: bool) {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let ((platform, model_facade, context_calls, _paths), captured) =
        recursive_pipeline_runtime_with_capture(None, Some(authorize));
    let connections = Arc::new(AtomicUsize::new(0));
    let tool_calls = Arc::new(AtomicUsize::new(0));
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade)
    .with_mcp_connector(Arc::new(DelegatedAuthorizationPipelineMcpConnector {
        connections: Arc::clone(&connections),
        tool_calls: Arc::clone(&tool_calls),
    }));
    let request = agent_pipeline_request("release-agent", "agent");
    let private_thread = private_pipeline_session_id(&request);
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("recursive pipeline Agent authorization participant");
    let (paused, graph_interrupt) = collect_pipeline_pause_events(invocation).await;
    let cards = paused
        .iter()
        .filter(|event| event["type"] == "mcp_authorization_required")
        .collect::<Vec<_>>();
    assert_eq!(cards.len(), 2);
    let paths = cards
        .iter()
        .map(|event| event["response_metadata"]["parent_agent_path"].clone())
        .collect::<HashSet<_>>();
    assert_eq!(
        paths,
        HashSet::from([
            json!([
                {"name": "release-agent", "call_id": graph_call_id(&request, "delegate", 0), "sibling_ordinal": 1},
                {"name": "name-resolver", "call_id": "call_first", "sibling_ordinal": 1},
            ]),
            json!([
                {"name": "release-agent", "call_id": graph_call_id(&request, "delegate", 0), "sibling_ordinal": 1},
                {"name": "name-resolver", "call_id": "call_last", "sibling_ordinal": 2},
            ]),
        ])
    );
    let mut interrupt_ids = cards
        .iter()
        .map(|event| {
            assert_eq!(event["response_metadata"]["tool_call_id"], "call_mcp");
            event["response_metadata"]["interrupt_id"]
                .as_str()
                .expect("nested authorization identity")
                .to_owned()
        })
        .collect::<Vec<_>>();
    interrupt_ids.sort_unstable();
    assert_ne!(interrupt_ids[0], interrupt_ids[1]);
    let graph_interrupt = graph_interrupt.expect("private pipeline Application checkpoint");
    let binding =
        pipeline_application_event_binding(&graph_interrupt, "elitea-agent", &private_thread)
            .expect("pipeline Application authorization checkpoint binding");
    assert_eq!(
        binding.application_call_id(),
        graph_call_id(&request, "delegate", 0)
    );
    assert_eq!(
        binding
            .interrupt_ids()
            .iter()
            .cloned()
            .collect::<HashSet<_>>(),
        interrupt_ids.iter().cloned().collect::<HashSet<_>>()
    );
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);

    let action = if authorize { "authorize" } else { "skip" };
    let partial = pipeline_application_authorization_resume_request(
        vec![interrupt_ids[0].clone()],
        action,
        if authorize { [14; 32] } else { [15; 32] },
    );
    let Err(partial) = assembler.assemble(authorized(&partial)).await else {
        panic!("partial parallel authorization set resumed the pipeline Agent node");
    };
    assert_eq!(partial.code(), NativeAgentAssemblyErrorCode::InvalidInput);
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);
    assert_eq!(captured.lock().expect("requests").len(), 3);
    // Catalog reconstruction precedes exact checkpoint validation. It must not dispatch work.
    assert_eq!(connections.load(Ordering::Acquire), 2);
    assert_eq!(context_calls.load(Ordering::Acquire), 6);

    let resume = pipeline_application_authorization_resume_request(
        interrupt_ids,
        action,
        if authorize { [16; 32] } else { [17; 32] },
    );
    let invocation = assembler
        .assemble(authorized(&resume))
        .await
        .expect("parallel nested authorization checkpoint resume");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "parallel orchestrator summary"),
        "missing parallel orchestrator summary: {browser:?}"
    );
    assert_eq!(
        tool_calls.load(Ordering::Acquire),
        usize::from(authorize) * 2
    );
    assert_eq!(connections.load(Ordering::Acquire), 3);
    assert_eq!(context_calls.load(Ordering::Acquire), 9);
    let captured = captured.lock().expect("captured model requests");
    assert_eq!(
        captured.len(),
        if authorize { 8 } else { 6 },
        "resume must not replan saved-agent calls"
    );
    for request in captured.iter() {
        let request = serde_json::from_slice(&request.body).expect("provider request fixture");
        super::ordinary_tests::assert_complete_tool_history(&request);
    }
    if !authorize {
        assert_eq!(
            captured
                .iter()
                .filter(|request| request
                    .body
                    .windows("mcp_auth_decision".len())
                    .any(|window| window == b"mcp_auth_decision"))
                .count(),
            2,
            "each skipped leaf must close the original call with a structured result"
        );
    }
}

#[tokio::test(flavor = "current_thread")]
#[allow(clippy::too_many_lines)] // Mixed public cards and one atomic replay are one proof.
async fn pipeline_agent_node_resumes_parallel_mixed_sensitive_and_authorization_guards() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let ((platform, model_facade, context_calls, _paths), captured) =
        mixed_guardrail_pipeline_runtime_with_capture();
    let connections = Arc::new(AtomicUsize::new(0));
    let sensitive_calls = Arc::new(AtomicUsize::new(0));
    let authorization_calls = Arc::new(AtomicUsize::new(0));
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade)
    .with_mcp_connector(Arc::new(MixedGuardrailPipelineMcpConnector {
        connections: Arc::clone(&connections),
        sensitive_calls: Arc::clone(&sensitive_calls),
        authorization_calls: Arc::clone(&authorization_calls),
    }))
    .with_tool_policy(Arc::new(runtime_tool_policy(&json!({
        "toolkit_security": {
            "sensitive_tools": {"mcp": ["lookup_sensitive"]},
            "sensitive_action_company_name": "Example Org"
        }
    }))));
    let request = agent_pipeline_request("release-agent", "agent");
    let private_thread = private_pipeline_session_id(&request);
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("mixed nested guardrail participant");
    let (paused, graph_interrupt) = collect_pipeline_pause_events(invocation).await;
    let sensitive = paused
        .iter()
        .find(|event| event["type"] == "agent_hitl_interrupt")
        .expect("nested sensitive card");
    let authorization = paused
        .iter()
        .find(|event| event["type"] == "mcp_authorization_required")
        .expect("nested authorization card");
    assert_eq!(
        sensitive["response_metadata"]["parent_agent_path"],
        json!([
            {"name": "release-agent", "call_id": graph_call_id(&request, "delegate", 0), "sibling_ordinal": 1},
            {"name": "sensitive-resolver", "call_id": "call_sensitive_child", "sibling_ordinal": 1},
        ])
    );
    assert_eq!(
        authorization["response_metadata"]["parent_agent_path"],
        json!([
            {"name": "release-agent", "call_id": graph_call_id(&request, "delegate", 0), "sibling_ordinal": 1},
            {"name": "auth-resolver", "call_id": "call_auth_child", "sibling_ordinal": 2},
        ])
    );
    let sensitive_interrupt_id =
        sensitive["response_metadata"]["hitl_interrupts"][0]["interrupt_id"]
            .as_str()
            .expect("nested sensitive identity")
            .to_owned();
    let authorization_interrupt_id = authorization["response_metadata"]["interrupt_id"]
        .as_str()
        .expect("nested authorization identity")
        .to_owned();
    let binding = pipeline_application_event_binding(
        &graph_interrupt.expect("private mixed-guardrail graph checkpoint"),
        "elitea-agent",
        &private_thread,
    )
    .expect("mixed-guardrail pipeline Application binding");
    assert_eq!(
        binding
            .interrupt_ids()
            .iter()
            .cloned()
            .collect::<HashSet<_>>(),
        HashSet::from([
            sensitive_interrupt_id.clone(),
            authorization_interrupt_id.clone(),
        ])
    );
    assert_eq!(sensitive_calls.load(Ordering::Acquire), 0);
    assert_eq!(authorization_calls.load(Ordering::Acquire), 0);

    let mut resume = agent_pipeline_request("release-agent", "agent");
    resume.binding.request_content_digest = [18; 32];
    resume.payload.should_continue = true;
    resume.payload.hitl_resume = true;
    resume.payload.hitl_decisions = vec![
        json!({
            "interrupt_id": sensitive_interrupt_id,
            "tool_call_id": "call_sensitive_mcp",
            "guardrail_type": "sensitive_tool",
            "action": "approve",
            "value": "",
        }),
        json!({
            "interrupt_id": authorization_interrupt_id,
            "tool_call_id": "call_auth_mcp",
            "guardrail_type": "mcp_auth",
            "action": "authorize",
            "value": "",
        }),
    ];
    resume.payload.mcp_tokens.insert(
        "https://auth.example.invalid/v1/mcp".to_owned(),
        json!({"access_token": "runtime-secret"}),
    );
    let invocation = assembler
        .assemble(authorized(&resume))
        .await
        .expect("atomic mixed-guardrail checkpoint resume");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "mixed guardrails complete"),
        "missing mixed guardrails completion: {browser:?}"
    );
    assert_eq!(sensitive_calls.load(Ordering::Acquire), 1);
    assert_eq!(authorization_calls.load(Ordering::Acquire), 1);
    assert_eq!(connections.load(Ordering::Acquire), 4);
    assert_eq!(context_calls.load(Ordering::Acquire), 8);
    assert_eq!(
        captured.lock().expect("captured model requests").len(),
        7,
        "resume must replay both exact child calls without replanning"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn pipeline_agent_node_block_preserves_same_call_structured_result_without_dispatch() {
    let sessions = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let (platform, model_facade, _context_calls, _paths) =
        sensitive_direct_agent_pipeline_runtime();
    let tool_calls = Arc::new(AtomicUsize::new(0));
    let assembler = PipelineNativeAgentAssembler::with_state(
        sessions.clone(),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade)
    .with_mcp_connector(Arc::new(PipelineMcpConnector {
        connections: Arc::new(AtomicUsize::new(0)),
        tool_calls: Arc::clone(&tool_calls),
        read_only: true,
    }))
    .with_tool_policy(sensitive_pipeline_mcp_policy());
    let request = agent_pipeline_request("release-agent", "agent");
    let profile = PipelineExecutionProfile::validate(&request, false).expect("pipeline profile");
    let plan = OrdinaryNativeAgentPlan::from_authorized_pipeline(
        &request,
        profile.shell(),
        &AuthorizedNativeCommandBinding::fixture(),
        &request.payload.input_attachments,
        false,
        false,
    )
    .expect("pipeline identity plan");
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("blocking pipeline Agent participant");
    let (interrupts, _) = collect_pipeline_pause(invocation).await;
    let interrupt_id = interrupts[0]["response_metadata"]["hitl_interrupts"][0]["interrupt_id"]
        .as_str()
        .expect("blocked descendant interrupt identity")
        .to_owned();
    let resume = pipeline_application_resume_request(
        vec![interrupt_id],
        "block_with_comment",
        "keep customer data private",
        [6; 32],
    );
    let invocation = assembler
        .assemble(authorized(&resume))
        .await
        .expect("blocked descendant checkpoint resume");
    let _browser = collect_pipeline_completion(invocation).await;
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);

    let stored = sessions
        .get(GetRequest {
            app_name: "elitea-agent-v1".to_owned(),
            user_id: plan.user_id().to_owned(),
            session_id: plan.session_id().to_owned(),
            num_recent_events: None,
            after: None,
        })
        .await
        .expect("blocked pipeline session");
    let blocked = stored
        .events()
        .all()
        .into_iter()
        .find_map(|event| {
            (event.actions.tool_confirmation_decision
                == Some(adk_rust::ToolConfirmationDecision::Deny))
            .then(|| {
                event
                    .tool_results()
                    .into_iter()
                    .find(|result| {
                        result.call_id == Some("call_mcp") && result.name == "lookup_release"
                    })
                    .map(|result| result.response.clone())
            })
            .flatten()
        })
        .expect("same-call structured blocked result");
    assert_eq!(blocked["type"], "sensitive_tool_blocked");
    assert_eq!(blocked["blocked_tool_name"], "lookup_release");
    assert_eq!(blocked["denial_reason"], "keep customer data private");
}

#[tokio::test]
async fn saved_pipeline_participant_loads_exact_version_and_runs_as_child_subgraph() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let (platform, model_facade, calls, paths) = pipeline_child_runtime();
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade);
    let request = agent_pipeline_request("release-agent", "pipeline");
    let private_thread = private_pipeline_session_id(&request);
    let mut invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("authorized saved-pipeline participant");
    invocation
        .project_start(timestamp(0))
        .expect("browser start");
    let (mut run, mut projector, completion) = invocation.start().expect("pipeline start");
    let mut browser = Vec::new();
    while let Some(event) = run.next_event().await.expect("pipeline event") {
        browser.extend(
            projector
                .project(&event)
                .expect("pipeline event projection")
                .into_iter()
                .map(|event| current(&event)),
        );
    }
    let selected = completion
        .select()
        .await
        .expect("pipeline result selection");
    browser.extend(
        projector
            .finish_after_eos(selected, timestamp(1))
            .expect("pipeline browser completion")
            .into_iter()
            .map(|event| current(&event)),
    );
    let wrapper_start = browser
        .iter()
        .find(|event| {
            event["type"] == "agent_tool_start"
                && event["response_metadata"]["tool_name"] == "release-agent"
        })
        .expect("saved-pipeline wrapper start");
    assert_eq!(
        wrapper_start["response_metadata"]["parent_agent_call_id"],
        graph_call_id(&request, "delegate", 0)
    );
    assert_eq!(
        wrapper_start["response_metadata"]["metadata"]["toolkit_type"],
        "pipeline"
    );
    let child_model = browser
        .iter()
        .find(|event| {
            event["type"] == "agent_llm_start"
                && event["response_metadata"]["metadata"]["langgraph_node"] == "answer"
        })
        .expect("saved-pipeline child LLM progress");
    assert_eq!(
        child_model["response_metadata"]["parent_agent_path"],
        json!([{
            "name": "release-agent",
            "call_id": graph_call_id(&request, "delegate", 0),
            "sibling_ordinal": 1,
        }])
    );
    assert!(browser.iter().any(|event| {
        event["type"] == "agent_tool_end"
            && event["response_metadata"]["tool_run_id"] == graph_call_id(&request, "delegate", 0)
    }));
    assert!(
        browser
            .iter()
            .any(|event| { event["content"] == "Child: Summarize the release" })
    );
    assert_eq!(calls.load(Ordering::Acquire), 2);
    assert_eq!(
        paths.lock().expect("runtime paths").as_slice(),
        [
            "applications/00000000-0000-0000-0000-000000000003/versions/00000000-0000-0000-0000-000000000004",
            "elitea-client-token"
        ]
    );
    assert!(
        checkpointer
            .load(&format!("{private_thread}/delegate"))
            .await
            .expect("child checkpoint lookup")
            .is_some()
    );
}

#[tokio::test]
async fn saved_data_pipeline_emits_wrapper_progress_without_an_llm_node() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let (platform, model_facade, calls, _paths) = pipeline_data_child_runtime();
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade);
    let request = agent_pipeline_request("release-agent", "pipeline");
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("authorized data-pipeline participant");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(browser.iter().any(|event| {
        event["type"] == "agent_tool_start"
            && event["response_metadata"]["tool_run_id"] == graph_call_id(&request, "delegate", 0)
            && event["response_metadata"]["metadata"]["toolkit_type"] == "pipeline"
    }));
    assert!(browser.iter().any(|event| {
        event["type"] == "agent_tool_end"
            && event["response_metadata"]["tool_run_id"] == graph_call_id(&request, "delegate", 0)
    }));
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "Child: Summarize the release")
    );
    assert_eq!(calls.load(Ordering::Acquire), 2);
}

#[tokio::test]
async fn saved_pipeline_hitl_projects_under_the_exact_wrapper_and_resumes() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let (platform, model_facade, calls, _paths) = pipeline_hitl_child_runtime();
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade);
    let mut request = agent_pipeline_request("release-agent", "pipeline");
    let private_thread = private_pipeline_session_id(&request);
    let delegate_call_id = graph_call_id(&request, "delegate", 0);
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("authorized interrupting saved-pipeline participant");
    let (browser, graph_interrupt) = collect_pipeline_pause_events(invocation).await;
    let interrupt = browser
        .iter()
        .find(|event| event["type"] == "agent_hitl_interrupt")
        .expect("nested pipeline HITL card");
    let expected_path = json!([{
        "name": "release-agent",
        "call_id": delegate_call_id,
        "sibling_ordinal": 1,
    }]);
    assert_eq!(
        interrupt["response_metadata"]["parent_agent_path"],
        expected_path
    );
    assert_eq!(
        interrupt["response_metadata"]["parent_agent_call_id"],
        delegate_call_id
    );
    assert_eq!(
        interrupt["response_metadata"]["hitl_interrupts"][0]["parent_agent_path"],
        expected_path
    );
    let public_interrupt_id = interrupt["response_metadata"]["hitl_interrupts"][0]["interrupt_id"]
        .as_str()
        .expect("public nested pipeline interrupt identity")
        .to_owned();
    let graph_interrupt = graph_interrupt.expect("private nested graph interruption");
    let binding = pipeline_hitl_event_binding(&graph_interrupt, "elitea-agent", &private_thread)
        .expect("root and child checkpoint binding");
    assert_eq!(binding.interrupt_id(), public_interrupt_id);
    assert_eq!(binding.nested_checkpoints().len(), 1);
    assert_eq!(
        binding.nested_checkpoints()[0].thread_id(),
        format!("{private_thread}/delegate")
    );
    request.binding.request_content_digest = [6; 32];
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some("approve".to_owned());
    request.payload.hitl_value = Some(String::new());
    request.payload.hitl_decisions = vec![json!({
        "interrupt_id": public_interrupt_id,
        "tool_call_id": "",
        "action": "approve",
        "value": ""
    })];
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("nested pipeline checkpoint continuation");
    let resumed = collect_pipeline_completion(invocation).await;
    assert!(
        resumed
            .iter()
            .any(|event| event["content"] == "Approved: Summarize the release")
    );
    assert!(resumed.iter().any(|event| {
        event["type"] == "agent_tool_end"
            && event["response_metadata"]["tool_run_id"] == delegate_call_id
    }));
    assert_eq!(calls.load(Ordering::Acquire), 4);
}

#[tokio::test]
async fn saved_pipeline_sensitive_llm_keeps_call_identity_and_wrapper_hierarchy() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let ((platform, model_facade, context_calls, _paths), captured) =
        sensitive_pipeline_child_runtime();
    let tool_calls = Arc::new(AtomicUsize::new(0));
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade)
    .with_mcp_connector(Arc::new(PipelineMcpConnector {
        connections: Arc::new(AtomicUsize::new(0)),
        tool_calls: Arc::clone(&tool_calls),
        read_only: true,
    }))
    .with_tool_policy(sensitive_pipeline_mcp_policy());
    let mut request = agent_pipeline_request("release-agent", "pipeline");
    request.payload.invoked_skills = vec![
        json!({"skill_id": "00000000-0000-0000-0000-000000000010","id":"skill:10:version:2","revision":super::instruction_authority::content_digest("Parent pipeline only."),"scope":"project:17","name":"parent-skill","instructions":"Parent pipeline only."}),
    ];
    let private_thread = private_pipeline_session_id(&request);
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("sensitive saved-pipeline participant");
    let (paused, graph_interrupt) = collect_pipeline_pause_events(invocation).await;
    let interrupt = paused
        .iter()
        .find(|event| event["type"] == "agent_hitl_interrupt")
        .expect("nested sensitive-tool card");
    let expected_path = json!([{
        "name": "release-agent",
        "call_id": graph_call_id(&request, "delegate", 0),
        "sibling_ordinal": 1,
    }]);
    assert_eq!(
        interrupt["response_metadata"]["parent_agent_path"],
        expected_path
    );
    let public_interrupt_id = interrupt["response_metadata"]["hitl_interrupts"][0]["interrupt_id"]
        .as_str()
        .expect("nested sensitive-tool identity")
        .to_owned();
    // The nested call's paused frame names the PUBLIC interrupt id the card
    // was rewritten to, not the child's local one.
    assert_llm_node_call_paused(&paused, "call_mcp", "awaiting_approval", "sensitive_tool");
    let graph_interrupt = graph_interrupt.expect("private nested tool interruption");
    let binding = pipeline_tool_event_binding(&graph_interrupt, "elitea-agent", &private_thread)
        .expect("root and nested tool checkpoint binding");
    assert_eq!(binding.interrupt_id(), public_interrupt_id);
    assert_eq!(binding.tool_call_id(), "call_mcp");
    assert_eq!(binding.nested_checkpoints().len(), 1);
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);

    request.binding.request_content_digest = [7; 32];
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some("block_with_comment".to_owned());
    request.payload.hitl_value = Some("release is frozen".to_owned());
    request.payload.hitl_decisions = vec![json!({
        "interrupt_id": public_interrupt_id,
        "tool_call_id": "call_mcp",
        "action": "block_with_comment",
        "value": "release is frozen"
    })];
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("nested sensitive-tool continuation");
    let resumed = collect_pipeline_completion(invocation).await;
    assert_nested_sensitive_browser_completion(&resumed, &expected_path);
    assert_llm_blocked_continuation(&captured, "release is frozen");
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);
    assert_eq!(context_calls.load(Ordering::Acquire), 4);
    for request in captured.lock().unwrap().iter() {
        let body: Value = serde_json::from_slice(&request.body).unwrap();
        assert!(
            body["messages"]
                .as_array()
                .unwrap()
                .iter()
                .filter(|message| message["role"] == "system")
                .all(|message| !message["content"]
                    .as_str()
                    .unwrap()
                    .contains("Parent pipeline only."))
        );
    }
}

fn assert_nested_sensitive_browser_completion(resumed: &[Value], expected_path: &Value) {
    let tool_end = resumed
        .iter()
        .find(|event| {
            event["type"] == "agent_tool_end"
                && event["response_metadata"]["tool_run_id"] == "call_mcp"
        })
        .expect("same nested tool-call completion");
    assert_eq!(
        &tool_end["response_metadata"]["parent_agent_path"],
        expected_path
    );
    let browser_blocked: Value = serde_json::from_str(
        tool_end["response_metadata"]["tool_output"]
            .as_str()
            .expect("nested browser block result"),
    )
    .expect("nested browser block result JSON");
    assert_eq!(browser_blocked["type"], "sensitive_tool_blocked");
    assert_eq!(browser_blocked["denial_reason"], "release is frozen");
    assert!(
        resumed
            .iter()
            .any(|event| event["content"] == "nested block handled")
    );
    let nested_model = resumed
        .iter()
        .find(|event| {
            event["type"] == "agent_llm_start"
                && event["response_metadata"]["metadata"]["langgraph_node"] == "answer"
        })
        .expect("nested continuation model progress");
    assert_eq!(
        &nested_model["response_metadata"]["parent_agent_path"],
        expected_path
    );
}

#[tokio::test]
async fn toolkit_node_materializes_read_only_and_effectful_actions() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::new(MemoryCheckpointer::new()),
    );
    let read = toolkit_pipeline_request("release_repository", &["get_issues"], "get_issues");
    assembler
        .assemble(authorized(&read))
        .await
        .expect("read-only direct Toolkit assembly");

    let legacy = toolkit_pipeline_request("Release Repository", &["get_issues"], "get_issues");
    assembler
        .assemble(authorized(&legacy))
        .await
        .expect("legacy direct Toolkit identity");

    let effect =
        toolkit_pipeline_request("release_repository", &["create_branch"], "create_branch");
    assembler
        .assemble(authorized(&effect))
        .await
        .expect("effectful direct Toolkit assembly");
}

#[tokio::test(flavor = "current_thread")]
async fn pipeline_llm_node_binds_same_named_tools_to_exact_toolkit_implementations() {
    let context_calls = Arc::new(AtomicUsize::new(0));
    let paths = Arc::new(Mutex::new(Vec::new()));
    let token = runtime_response(&json!({
        "schema_version": "elitea.runtime.elitea-client-token.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "token": "ephemeral-pipeline-token"
    }));
    let ((platform, model_facade, _, _), captured) = pipeline_runtime_from_responses_with_capture(
        VecDeque::from([token]),
        vec![
            TestModelGatewayOutcome::Response(pipeline_colliding_mcp_tool_call_response()),
            TestModelGatewayOutcome::Response(pipeline_text_response(
                "both exact sources completed",
            )),
        ],
        Arc::clone(&context_calls),
        paths,
    );
    let connections = Arc::new(AtomicUsize::new(0));
    let tool_calls = Arc::new(Mutex::new(Vec::new()));
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let assembler =
        PipelineNativeAgentAssembler::with_state(sessions, Arc::new(MemoryCheckpointer::new()))
            .with_runtime_clients(platform, model_facade)
            .with_mcp_connector(Arc::new(CollidingPipelineMcpConnector {
                connections: Arc::clone(&connections),
                tool_calls: Arc::clone(&tool_calls),
                missing_source: None,
            }));
    let request = colliding_llm_mcp_pipeline_request();
    authorized(&request)
        .admit_pipeline_with_policy(&runtime_tool_policy(&json!({})))
        .unwrap_or_else(|error| panic!("collision request admission failed: {error}"));
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("colliding-tool pipeline assembly");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "both exact sources completed")
    );
    assert_eq!(context_calls.load(Ordering::Acquire), 1);
    assert_eq!(connections.load(Ordering::Acquire), 2);
    let mut invoked = tool_calls
        .lock()
        .expect("pipeline tool fixture lock")
        .clone();
    invoked.sort();
    assert_eq!(invoked, ["audit intelligence", "release intelligence"]);

    let captured = captured.lock().expect("captured model requests");
    assert_eq!(captured.len(), 2);
    let first: Value = serde_json::from_slice(&captured[0].body).expect("first model request");
    let visible_names = first["tools"]
        .as_array()
        .expect("provider tools")
        .iter()
        .map(|tool| {
            tool["function"]["name"]
                .as_str()
                .expect("provider tool name")
                .to_owned()
        })
        .collect::<HashSet<_>>();
    assert_eq!(
        visible_names,
        HashSet::from([
            "audit_intelligence__lookup_release".to_owned(),
            "release_intelligence__lookup_release".to_owned(),
        ])
    );
    let second: Value = serde_json::from_slice(&captured[1].body).expect("second model request");
    let tool_messages = second["messages"]
        .as_array()
        .expect("continuation messages")
        .iter()
        .filter(|message| message["role"] == "tool")
        .collect::<Vec<_>>();
    assert_eq!(tool_messages.len(), 2);
    assert!(tool_messages.iter().any(|message| {
        message["tool_call_id"] == "call_release"
            && message["content"]
                .as_str()
                .is_some_and(|content| content.contains("release intelligence"))
    }));
    assert!(tool_messages.iter().any(|message| {
        message["tool_call_id"] == "call_audit"
            && message["content"]
                .as_str()
                .is_some_and(|content| content.contains("audit intelligence"))
    }));
}

#[test]
fn pipeline_llm_legacy_alias_resolves_before_tool_policy_admission() {
    let mut request = colliding_llm_mcp_pipeline_request();
    let yaml = request.payload.application["version_details"]["instructions"]
        .as_str()
        .expect("fixture YAML")
        .replace("release intelligence:", "release_intelligence:");
    assert!(yaml.contains("release_intelligence:"));
    request.payload.application["version_details"]["instructions"] = json!(yaml);
    let admitted = authorized(&request)
        .admit_pipeline_with_policy(&runtime_tool_policy(&json!({})))
        .expect("legacy LLM binding");
    let aliases = admitted
        .profile()
        .definition()
        .llm_tool_selections()
        .map(super::graph::LlmToolkitSelection::alias)
        .collect::<Vec<_>>();
    assert!(aliases.contains(&"release intelligence"));
    assert!(!aliases.contains(&"release_intelligence"));
}

fn colliding_direct_mcp_pipeline_request() -> super::request::AgentExecutionRequest {
    let mut request = colliding_llm_mcp_pipeline_request();
    request.payload.application["version_details"]["instructions"] = json!(
        r"
state:
  release_records: dict
  audit_records: dict
  messages: list
entry_point: release
nodes:
  - id: release
    type: mcp
    toolkit_name: release intelligence
    tool: lookup_release
    input_mapping:
      release: {type: fixed, value: '1.2'}
    output: [release_records]
    transition: audit
  - id: audit
    type: mcp
    toolkit_name: audit intelligence
    tool: lookup_release
    input_mapping:
      release: {type: fixed, value: '1.2'}
    output: [audit_records, messages]
    transition: END
"
    );
    request
}

#[tokio::test]
async fn direct_mcp_nodes_keep_same_named_operations_scoped_to_each_toolkit() {
    let connections = Arc::new(AtomicUsize::new(0));
    let tool_calls = Arc::new(Mutex::new(Vec::new()));
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_mcp_connector(Arc::new(CollidingPipelineMcpConnector {
        connections: Arc::clone(&connections),
        tool_calls: Arc::clone(&tool_calls),
        missing_source: None,
    }));
    let request = colliding_direct_mcp_pipeline_request();
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("same-name direct MCP nodes assemble without a model");
    collect_pipeline_completion(invocation).await;
    assert_eq!(connections.load(Ordering::Acquire), 2);
    assert_eq!(
        *tool_calls.lock().expect("scoped calls"),
        ["release intelligence", "audit intelligence"]
    );
    let checkpoint = checkpointer
        .load(&private_pipeline_session_id(&request))
        .await
        .expect("checkpoint read")
        .expect("terminal direct-tool checkpoint");
    for (key, source) in [
        ("release_records", "release intelligence"),
        ("audit_records", "audit intelligence"),
    ] {
        assert_eq!(
            checkpoint.state.get(key),
            Some(&json!({"release": "1.2", "source": source}))
        );
    }
}

#[tokio::test]
async fn direct_mcp_nodes_prefer_exact_alias_over_legacy_collision() {
    let connections = Arc::new(AtomicUsize::new(0));
    let tool_calls = Arc::new(Mutex::new(Vec::new()));
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_mcp_connector(Arc::new(CollidingPipelineMcpConnector {
        connections: Arc::clone(&connections),
        tool_calls: Arc::clone(&tool_calls),
        missing_source: None,
    }));
    let mut request = colliding_direct_mcp_pipeline_request();
    request.payload.application["version_details"]["tools"][1]["toolkit_name"] =
        json!("release_intelligence");
    let yaml = request.payload.application["version_details"]["instructions"]
        .as_str()
        .expect("fixture YAML")
        .replace(
            "toolkit_name: audit intelligence",
            "toolkit_name: release_intelligence",
        );
    request.payload.application["version_details"]["instructions"] = json!(yaml);
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("same-name direct MCP nodes assemble without a model");
    collect_pipeline_completion(invocation).await;
    assert_eq!(connections.load(Ordering::Acquire), 2);
    assert_eq!(
        *tool_calls.lock().expect("scoped calls"),
        ["release intelligence", "audit intelligence"]
    );
    let checkpoint = checkpointer
        .load(&private_pipeline_session_id(&request))
        .await
        .expect("checkpoint read")
        .expect("terminal direct-tool checkpoint");
    for (key, source) in [
        ("release_records", "release intelligence"),
        ("audit_records", "audit intelligence"),
    ] {
        assert_eq!(
            checkpoint.state.get(key),
            Some(&json!({"release": "1.2", "source": source}))
        );
    }
}

#[tokio::test]
async fn direct_mcp_nodes_accept_unambiguous_legacy_toolkit_names() {
    let connections = Arc::new(AtomicUsize::new(0));
    let tool_calls = Arc::new(Mutex::new(Vec::new()));
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_mcp_connector(Arc::new(CollidingPipelineMcpConnector {
        connections: Arc::clone(&connections),
        tool_calls: Arc::clone(&tool_calls),
        missing_source: None,
    }));
    let mut request = colliding_direct_mcp_pipeline_request();
    let instructions = request.payload.application["version_details"]["instructions"]
        .as_str()
        .expect("fixture YAML")
        .replace(
            "toolkit_name: release intelligence",
            "toolkit_name: release_intelligence",
        );
    request.payload.application["version_details"]["instructions"] = json!(instructions);
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("same-name direct MCP nodes assemble without a model");
    collect_pipeline_completion(invocation).await;
    assert_eq!(connections.load(Ordering::Acquire), 2);
    assert_eq!(
        *tool_calls.lock().expect("scoped calls"),
        ["release intelligence", "audit intelligence"]
    );
    let checkpoint = checkpointer
        .load(&private_pipeline_session_id(&request))
        .await
        .expect("checkpoint read")
        .expect("terminal direct-tool checkpoint");
    for (key, source) in [
        ("release_records", "release intelligence"),
        ("audit_records", "audit intelligence"),
    ] {
        assert_eq!(
            checkpoint.state.get(key),
            Some(&json!({"release": "1.2", "source": source}))
        );
    }
}

#[tokio::test]
async fn direct_mcp_nodes_never_fall_back_to_another_toolkits_operation() {
    let connections = Arc::new(AtomicUsize::new(0));
    let tool_calls = Arc::new(Mutex::new(Vec::new()));
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::new(MemoryCheckpointer::new()),
    )
    .with_mcp_connector(Arc::new(CollidingPipelineMcpConnector {
        connections,
        tool_calls: Arc::clone(&tool_calls),
        missing_source: Some("audit intelligence"),
    }));
    let request = colliding_direct_mcp_pipeline_request();
    let result = assembler.assemble(authorized(&request)).await;
    assert!(
        result.is_err(),
        "missing scoped operation must refuse assembly"
    );
    assert!(tool_calls.lock().expect("scoped calls").is_empty());
}

#[tokio::test]
async fn direct_mcp_nodes_reject_ambiguous_legacy_names_before_connecting() {
    let connections = Arc::new(AtomicUsize::new(0));
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::new(MemoryCheckpointer::new()),
    )
    .with_mcp_connector(Arc::new(CollidingPipelineMcpConnector {
        connections: Arc::clone(&connections),
        tool_calls: Arc::new(Mutex::new(Vec::new())),
        missing_source: None,
    }));
    let mut request = colliding_direct_mcp_pipeline_request();
    request.payload.application["version_details"]["tools"][1]["toolkit_name"] =
        json!("release_intelligence");
    let yaml = request.payload.application["version_details"]["instructions"]
        .as_str()
        .expect("fixture YAML")
        .replace(
            "toolkit_name: release intelligence",
            "toolkit_name: RELEASEINTELLIGENCE",
        )
        .replace(
            "toolkit_name: audit intelligence",
            "toolkit_name: release_intelligence",
        );
    request.payload.application["version_details"]["instructions"] = json!(yaml);
    assert!(assembler.assemble(authorized(&request)).await.is_err());
    assert_eq!(connections.load(Ordering::Acquire), 0);
}

struct PipelineMcpConnector {
    connections: Arc<AtomicUsize>,
    tool_calls: Arc<AtomicUsize>,
    read_only: bool,
}

struct CollidingPipelineMcpConnector {
    connections: Arc<AtomicUsize>,
    tool_calls: Arc<Mutex<Vec<String>>>,
    missing_source: Option<&'static str>,
}

#[async_trait]
impl McpConnector for CollidingPipelineMcpConnector {
    async fn connect(
        &self,
        config: &RemoteMcpConfig,
    ) -> Result<Arc<dyn Toolset>, McpMaterializationError> {
        self.connections.fetch_add(1, Ordering::AcqRel);
        let source = match config.endpoint() {
            "https://release-mcp.example.invalid/v1/mcp" => "release intelligence",
            "https://audit-mcp.example.invalid/v1/mcp" => "audit intelligence",
            _ => unreachable!("collision fixture received an unexpected MCP endpoint"),
        };
        if self.missing_source == Some(source) {
            return Ok(Arc::new(BasicToolset::new("missing_operation", vec![])));
        }
        Ok(Arc::new(BasicToolset::new(
            "colliding_pipeline_fixture",
            vec![Arc::new(SourcedPipelineMcpTool {
                source,
                calls: Arc::clone(&self.tool_calls),
            })],
        )))
    }
}

struct SourcedPipelineMcpTool {
    source: &'static str,
    calls: Arc<Mutex<Vec<String>>>,
}

#[async_trait]
impl Tool for SourcedPipelineMcpTool {
    fn name(&self) -> &'static str {
        "lookup_release"
    }

    fn description(&self) -> &'static str {
        "Read release evidence from one exact pipeline toolkit."
    }

    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        true
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        self.calls
            .lock()
            .expect("pipeline tool fixture lock")
            .push(self.source.to_owned());
        Ok(json!({"release": arguments["release"], "source": self.source}))
    }
}

struct DelegatedAuthorizationPipelineMcpConnector {
    connections: Arc<AtomicUsize>,
    tool_calls: Arc<AtomicUsize>,
}

struct MixedGuardrailPipelineMcpConnector {
    connections: Arc<AtomicUsize>,
    sensitive_calls: Arc<AtomicUsize>,
    authorization_calls: Arc<AtomicUsize>,
}

#[async_trait]
impl McpConnector for MixedGuardrailPipelineMcpConnector {
    async fn connect(
        &self,
        config: &RemoteMcpConfig,
    ) -> Result<Arc<dyn Toolset>, McpMaterializationError> {
        self.connections.fetch_add(1, Ordering::AcqRel);
        let (name, calls) = match config.endpoint() {
            "https://sensitive.example.invalid/v1/mcp" => {
                ("lookup_sensitive", Arc::clone(&self.sensitive_calls))
            }
            "https://auth.example.invalid/v1/mcp"
                if config.access_token_for_test() == Some("runtime-secret") =>
            {
                ("lookup_auth", Arc::clone(&self.authorization_calls))
            }
            "https://auth.example.invalid/v1/mcp" => {
                return Err(mcp_authorization_required_fixture(
                    config,
                    "Bearer resource_metadata=\"https://auth.example.invalid/.well-known/oauth-protected-resource\"",
                ));
            }
            _ => unreachable!("mixed-guardrail fixture received an unexpected MCP endpoint"),
        };
        Ok(Arc::new(BasicToolset::new(
            "mixed_guardrail_fixture_mcp",
            vec![Arc::new(NamedPipelineMcpTool { name, calls })],
        )))
    }
}

#[async_trait]
impl McpConnector for DelegatedAuthorizationPipelineMcpConnector {
    async fn connect(
        &self,
        config: &RemoteMcpConfig,
    ) -> Result<Arc<dyn Toolset>, McpMaterializationError> {
        self.connections.fetch_add(1, Ordering::AcqRel);
        if config.access_token_for_test() != Some("runtime-secret") {
            return Err(mcp_authorization_required_fixture(
                config,
                "Bearer resource_metadata=\"https://mcp.example.invalid/.well-known/oauth-protected-resource\"",
            ));
        }
        Ok(Arc::new(BasicToolset::new(
            "authorized_fixture_mcp",
            vec![Arc::new(PipelineMcpTool {
                calls: Arc::clone(&self.tool_calls),
                read_only: true,
            })],
        )))
    }
}

#[async_trait]
impl McpConnector for PipelineMcpConnector {
    async fn connect(
        &self,
        config: &RemoteMcpConfig,
    ) -> Result<Arc<dyn Toolset>, McpMaterializationError> {
        self.connections.fetch_add(1, Ordering::AcqRel);
        assert_eq!(config.endpoint(), "https://mcp.example.invalid/v1/mcp");
        Ok(Arc::new(BasicToolset::new(
            "fixture_mcp",
            vec![Arc::new(PipelineMcpTool {
                calls: Arc::clone(&self.tool_calls),
                read_only: self.read_only,
            })],
        )))
    }
}

struct PipelineMcpTool {
    calls: Arc<AtomicUsize>,
    read_only: bool,
}

struct NamedPipelineMcpTool {
    name: &'static str,
    calls: Arc<AtomicUsize>,
}

#[async_trait]
impl Tool for NamedPipelineMcpTool {
    fn name(&self) -> &str {
        self.name
    }

    fn description(&self) -> &'static str {
        "Read one mixed-guardrail release fixture."
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "properties": {"release": {"type": "string"}},
            "required": ["release"],
            "additionalProperties": false
        }))
    }

    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        true
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        self.calls.fetch_add(1, Ordering::AcqRel);
        Ok(json!({"release": arguments["release"], "source": self.name}))
    }
}

#[async_trait]
impl Tool for PipelineMcpTool {
    fn name(&self) -> &'static str {
        "lookup_release"
    }

    fn description(&self) -> &'static str {
        "Read release evidence for one release identifier."
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "properties": {"release": {"type": "string"}},
            "required": ["release"],
            "additionalProperties": false
        }))
    }

    fn is_read_only(&self) -> bool {
        self.read_only
    }

    fn is_concurrency_safe(&self) -> bool {
        true
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        arguments: Value,
    ) -> adk_rust::Result<Value> {
        self.calls.fetch_add(1, Ordering::AcqRel);
        Ok(json!({
            "records": {"release": arguments["release"], "risk": "low"},
            "messages": [{"role": "assistant", "content": "MCP read complete"}]
        }))
    }
}

#[tokio::test]
async fn llm_node_block_actions_replay_same_call_as_structured_tool_result() {
    run_llm_node_block("reject", None, "denied by user").await;
    run_llm_node_block(
        "block_with_comment",
        Some("release is under legal hold"),
        "release is under legal hold",
    )
    .await;
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // Full pause-to-same-call replay is one behavioral proof.
async fn llm_node_ask_user_resumes_the_checkpointed_call_with_the_answer_result() {
    pipeline_instruction_pause_proof(false).await;
}

#[tokio::test]
async fn pipeline_invoked_instruction_revision_survives_private_pause() {
    pipeline_instruction_pause_proof(true).await;
}

#[allow(clippy::too_many_lines)] // Keep the complete pause/replacement proof in one fixture.
async fn pipeline_instruction_pause_proof(instructions: bool) {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let token_response = || {
        runtime_response(&json!({
            "schema_version": "elitea.runtime.elitea-client-token.v1",
            "project_id": "00000000-0000-0000-0000-000000000017",
            "token": "ephemeral-pipeline-token"
        }))
    };
    let runtime = RuntimeContextClient::with_rpc(
        Routes(PipelineRuntimeContextFixture {
            responses: Mutex::new(VecDeque::from([token_response(), token_response()])),
            calls: Arc::new(AtomicUsize::new(0)),
            paths: Arc::new(Mutex::new(Vec::new())),
        }),
        RuntimeContextConfig {
            origin: "https://content.internal".to_owned(),
            deadline: Duration::from_secs(1),
            max_response_bytes: 32 * 1_024,
            max_application_response_bytes: 1_024 * 1_024,
            max_attachment_response_bytes: 1_024 * 1_024,
            max_artifact_response_bytes: 2 * 1_024 * 1_024,
        },
    )
    .expect("ask_user runtime-context fixture");
    let (gateway, captured) = test_model_gateway_client(
        vec![
            TestModelGatewayOutcome::Response(pipeline_ask_user_call_response()),
            TestModelGatewayOutcome::Response(pipeline_text_response(
                "continued after clarification",
            )),
        ],
        test_model_gateway_config(),
    )
    .expect("ask_user model gateway fixture");
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(
        Arc::new(PlatformClient::new(Arc::new(runtime))),
        Arc::new(ModelFacade::from_gateway(gateway)),
    );
    let mut request = ask_user_llm_pipeline_request();
    let snapshot = |content: &str| json!({"skill_id": "00000000-0000-0000-0000-000000000001","id":"skill:1:version:2","revision":super::instruction_authority::content_digest(content),"scope":"project:17","name":"review","instructions":content});
    if instructions {
        request.payload.invoked_skills = vec![snapshot("Original pipeline instruction.")];
    }
    let private_thread = private_pipeline_session_id(&request);
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("ask_user LLM-node invocation");
    let (paused, graph_interrupt) = collect_pipeline_pause_events(invocation).await;
    let clarification = paused
        .iter()
        .find(|event| event["type"] == "agent_hitl_interrupt")
        .expect("ask_user browser interrupt");
    let pending = &clarification["response_metadata"]["hitl_interrupts"][0];
    assert_eq!(pending["guardrail_type"], ASK_USER_GUARDRAIL_TYPE);
    assert_eq!(pending["available_actions"], json!(["answer"]));
    assert_eq!(pending["tool_call_id"], "call_ask_user");
    assert_eq!(pending["questions"][0]["id"], "q1");
    assert_llm_node_call_paused(
        &paused,
        "call_ask_user",
        "awaiting_input",
        ASK_USER_GUARDRAIL_TYPE,
    );
    let interrupt_id = pending["interrupt_id"]
        .as_str()
        .expect("ask_user interrupt identity")
        .to_owned();
    let binding = pipeline_clarifying_event_binding(
        &graph_interrupt.expect("private ask_user graph interrupt"),
        "elitea-agent",
        &private_thread,
    )
    .expect("checkpoint-bound ask_user interruption");
    assert_eq!(binding.tool_call_id(), "call_ask_user");
    assert_eq!(binding.tool_name(), ASK_USER_TOOL_NAME);

    let encoded_answer = r#"{"q1":"Staging"}"#;
    request.binding.request_content_digest = [14; 32];
    if instructions {
        request.payload.invoked_skills = vec![snapshot("Changed after pause.")];
    }
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some("answer".to_owned());
    request.payload.hitl_value = Some(encoded_answer.to_owned());
    request.payload.hitl_decisions = vec![json!({
        "interrupt_id": interrupt_id,
        "tool_call_id": "call_ask_user",
        "action": "answer",
        "value": encoded_answer,
    })];
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("ask_user LLM-node continuation");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "continued after clarification")
    );
    let captured = captured.lock().expect("ask_user model requests");
    assert_eq!(captured.len(), 2, "resume must not ask the model to replan");
    let continuation: Value =
        serde_json::from_slice(&captured[1].body).expect("ask_user continuation JSON");
    if instructions {
        let system = continuation["messages"]
            .as_array()
            .unwrap()
            .iter()
            .filter(|message| message["role"] == "system")
            .map(|message| message["content"].as_str().unwrap())
            .collect::<Vec<_>>()
            .join("\n");
        assert!(system.contains("Original pipeline instruction."));
        assert!(!system.contains("Changed after pause."));
    }
    let result = continuation["messages"]
        .as_array()
        .expect("ask_user continuation messages")
        .iter()
        .find(|message| message["role"] == "tool" && message["tool_call_id"] == "call_ask_user")
        .expect("same-call ask_user result");
    let decoded_result: String = serde_json::from_str(crate::test_content::untrusted_body(
        result["content"]
            .as_str()
            .expect("serialized ask_user tool content"),
    ))
    .expect("ask_user string result");
    assert_eq!(
        decoded_result,
        "User answered:\n- Which environment should I use?: Staging"
    );
}

#[tokio::test]
async fn llm_node_delegated_authorization_replays_original_call_after_token_rebuild() {
    let (assembler, captured, connections, tool_calls) =
        delegated_authorization_llm_assembler("continued after authorization", false, true);
    let mut request = llm_mcp_pipeline_request(
        "release intelligence",
        &["lookup_release"],
        &["lookup_release"],
    );
    let private_thread = private_pipeline_session_id(&request);
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("guarded LLM-node invocation");
    let (paused, graph_interrupt) = collect_pipeline_pause_events(invocation).await;
    let authorization = paused
        .iter()
        .find(|event| event["type"] == "mcp_authorization_required")
        .expect("model-owned authorization card");
    assert_eq!(
        authorization["response_metadata"]["tool_call_id"],
        "call_mcp"
    );
    assert_eq!(authorization["response_metadata"]["tool_args"], json!({}));
    let binding = pipeline_mcp_auth_event_binding(
        &graph_interrupt.expect("private LLM authorization interrupt"),
        "elitea-agent",
        &private_thread,
    )
    .expect("checkpoint-bound LLM authorization");
    assert_eq!(binding.tool_call_id(), "call_mcp");
    assert!(binding.llm_replay().is_some());
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);

    request.binding.request_content_digest = [11; 32];
    request.payload.should_continue = true;
    request.payload.mcp_tokens.insert(
        "https://mcp.example.invalid/v1/mcp".to_owned(),
        json!({"access_token": "runtime-secret"}),
    );
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("authorized same-call continuation");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "continued after authorization")
    );
    assert_eq!(connections.load(Ordering::Acquire), 2);
    assert_eq!(tool_calls.load(Ordering::Acquire), 1);

    let captured = captured.lock().expect("captured model requests");
    assert_eq!(
        captured.len(),
        3,
        "authorized operations require a new model selection"
    );
    let continuation: Value =
        serde_json::from_slice(&captured[1].body).expect("continuation request JSON");
    let tool_message = continuation["messages"]
        .as_array()
        .expect("continuation messages")
        .iter()
        .find(|message| message["role"] == "tool" && message["tool_call_id"] == "call_mcp")
        .expect("normal result closes original call");
    assert!(
        tool_message["content"]
            .as_str()
            .is_some_and(|content| content.contains("authorized"))
    );
}

#[tokio::test]
async fn llm_node_delegated_authorization_skip_closes_original_call_without_dispatch() {
    let (assembler, captured, connections, tool_calls) =
        delegated_authorization_llm_assembler("continued after authorization skip", false, false);
    let mut request = llm_mcp_pipeline_request(
        "release intelligence",
        &["lookup_release"],
        &["lookup_release"],
    );
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("guarded LLM-node invocation");
    let (paused, _) = collect_pipeline_pause_events(invocation).await;
    assert!(
        paused
            .iter()
            .any(|event| event["type"] == "mcp_authorization_required")
    );

    request.binding.request_content_digest = [12; 32];
    request.payload.should_continue = true;
    request
        .payload
        .user_declined_mcp_servers
        .push(json!({"server_url": "https://mcp.example.invalid/v1/mcp"}));
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("declined same-call continuation");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "continued after authorization skip")
    );
    assert_eq!(connections.load(Ordering::Acquire), 2);
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);

    let captured = captured.lock().expect("captured model requests");
    assert_eq!(captured.len(), 2, "resume must not ask the model to replan");
    let continuation: Value =
        serde_json::from_slice(&captured[1].body).expect("continuation request JSON");
    let tool_message = continuation["messages"]
        .as_array()
        .expect("continuation messages")
        .iter()
        .find(|message| message["role"] == "tool" && message["tool_call_id"] == "call_mcp")
        .expect("decline result closes original call");
    let declined: Value = serde_json::from_str(crate::test_content::untrusted_body(
        tool_message["content"]
            .as_str()
            .expect("structured decline result"),
    ))
    .expect("decline result JSON");
    assert_eq!(declined["type"], "mcp_auth_decision");
    assert_eq!(declined["status"], "declined");
    assert_eq!(
        declined["tool_name"],
        super::ordinary_tests::mcp_authorization_tool_name()
    );
}

#[tokio::test]
async fn llm_node_authorization_does_not_approve_distinct_sensitive_guard() {
    let (assembler, captured, connections, tool_calls) =
        delegated_authorization_llm_assembler("must remain unreachable", true, true);
    let mut request = llm_mcp_pipeline_request(
        "release intelligence",
        &["lookup_release"],
        &["lookup_release"],
    );
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("guarded LLM-node invocation");
    let (paused, _) = collect_pipeline_pause_events(invocation).await;
    assert!(
        paused
            .iter()
            .any(|event| event["type"] == "mcp_authorization_required")
    );

    request.binding.request_content_digest = [13; 32];
    request.payload.should_continue = true;
    request.payload.mcp_tokens.insert(
        "https://mcp.example.invalid/v1/mcp".to_owned(),
        json!({"access_token": "runtime-secret"}),
    );
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("authorized same-call continuation");
    let (paused, _) = collect_pipeline_pause_events(invocation).await;
    assert_eq!(
        paused
            .iter()
            .filter(|event| event["type"] == "agent_hitl_interrupt")
            .count(),
        1,
        "the distinct sensitive policy must still pause the exact call"
    );
    assert!(
        paused
            .iter()
            .all(|event| event["type"] != "mcp_authorization_required")
    );
    assert_eq!(connections.load(Ordering::Acquire), 2);
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);
    assert_eq!(
        captured.lock().expect("captured model requests").len(),
        2,
        "authorization exposes operations without approving sensitive actions"
    );
}

fn delegated_authorization_llm_assembler(
    final_text: &str,
    sensitive: bool,
    authorize: bool,
) -> (
    PipelineNativeAgentAssembler,
    CapturedModelRequests,
    Arc<AtomicUsize>,
    Arc<AtomicUsize>,
) {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let token_response = || {
        runtime_response(&json!({
            "schema_version": "elitea.runtime.elitea-client-token.v1",
            "project_id": "00000000-0000-0000-0000-000000000017",
            "token": "ephemeral-pipeline-token"
        }))
    };
    let runtime = RuntimeContextClient::with_rpc(
        Routes(PipelineRuntimeContextFixture {
            responses: Mutex::new(VecDeque::from([token_response(), token_response()])),
            calls: Arc::new(AtomicUsize::new(0)),
            paths: Arc::new(Mutex::new(Vec::new())),
        }),
        RuntimeContextConfig {
            origin: "https://content.internal".to_owned(),
            deadline: Duration::from_secs(1),
            max_response_bytes: 32 * 1_024,
            max_application_response_bytes: 1_024 * 1_024,
            max_attachment_response_bytes: 1_024 * 1_024,
            max_artifact_response_bytes: 2 * 1_024 * 1_024,
        },
    )
    .expect("pipeline runtime-context fixture");
    let mut outcomes = vec![TestModelGatewayOutcome::Response(
        super::ordinary_tests::mcp_authorization_response(),
    )];
    if authorize {
        outcomes.push(TestModelGatewayOutcome::Response(
            super::ordinary_tests::mcp_tool_batch_response(1),
        ));
    }
    outcomes.push(TestModelGatewayOutcome::Response(pipeline_text_response(
        final_text,
    )));
    let (gateway, captured) = test_model_gateway_client(outcomes, test_model_gateway_config())
        .expect("pipeline model gateway fixture");
    let connections = Arc::new(AtomicUsize::new(0));
    let tool_calls = Arc::new(AtomicUsize::new(0));
    let mut assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(
        Arc::new(PlatformClient::new(Arc::new(runtime))),
        Arc::new(ModelFacade::from_gateway(gateway)),
    )
    .with_mcp_connector(Arc::new(DelegatedAuthorizationPipelineMcpConnector {
        connections: Arc::clone(&connections),
        tool_calls: Arc::clone(&tool_calls),
    }));
    if sensitive {
        assembler = assembler.with_tool_policy(sensitive_pipeline_mcp_policy());
    }
    (assembler, captured, connections, tool_calls)
}

async fn run_llm_node_block(action: &str, comment: Option<&str>, expected_reason: &str) {
    let (assembler, captured, tool_calls) = sensitive_llm_node_assembler();
    let mut request = llm_mcp_pipeline_request(
        "release intelligence",
        &["lookup_release"],
        &["lookup_release"],
    );
    let profile = PipelineExecutionProfile::validate(&request, false).expect("pipeline profile");
    let plan = OrdinaryNativeAgentPlan::from_authorized_pipeline(
        &request,
        profile.shell(),
        &AuthorizedNativeCommandBinding::fixture(),
        &request.payload.input_attachments,
        false,
        false,
    )
    .expect("pipeline identity plan");

    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("sensitive LLM-node invocation");
    let (pause_events, graph_interrupt) = collect_pipeline_pause_events(invocation).await;
    let interrupts = assert_llm_node_pause_progress(&pause_events);
    let interrupt_id = interrupts[0]["response_metadata"]["hitl_interrupts"][0]["interrupt_id"]
        .as_str()
        .expect("LLM-node interrupt identity")
        .to_owned();
    let graph_interrupt = graph_interrupt.expect("private graph interruption");
    let binding = pipeline_tool_event_binding(&graph_interrupt, "elitea-agent", plan.session_id())
        .expect("LLM-node confirmation binding");
    assert_eq!(binding.tool_call_id(), "call_mcp");
    assert!(binding.llm_replay().is_some());
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);

    request.binding.request_content_digest = [9; 32];
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some(action.to_owned());
    request.payload.hitl_value = Some(comment.unwrap_or_default().to_owned());
    request.payload.hitl_decisions = vec![json!({
        "interrupt_id": interrupt_id,
        "tool_call_id": "call_mcp",
        "action": action,
        "value": comment.unwrap_or_default(),
    })];
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("same-call LLM-node continuation");
    let browser = collect_pipeline_completion(invocation).await;
    assert!(
        browser
            .iter()
            .any(|event| event["content"] == "continued after block")
    );
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);
    assert_llm_node_blocked_progress(&browser, expected_reason);
    assert_llm_blocked_continuation(&captured, expected_reason);
}

/// A pipeline LLM node's tool call that pauses ends with `agent_tool_paused`
/// BEFORE its interrupt card (client contract 1.2), exactly like a direct
/// agent's (`pause_frames_tests.rs`): the call already sent
/// `agent_tool_start`, so without the paused frame a client keeps it spinning
/// and elitea-main stores its trace row with no finish reason.
fn assert_llm_node_call_paused(
    events: &[Value],
    call_id: &str,
    finish_reason: &str,
    guardrail_type: &str,
) {
    let order: Vec<&str> = events
        .iter()
        .map(|event| event["type"].as_str().unwrap_or_default())
        .collect();
    let start = order
        .iter()
        .position(|t| *t == "agent_tool_start")
        .expect("LLM-node tool start");
    let paused = order
        .iter()
        .position(|t| *t == "agent_tool_paused")
        .unwrap_or_else(|| {
            panic!("a paused LLM-node call must end with agent_tool_paused, got {order:?}")
        });
    let interrupt = order
        .iter()
        .position(|t| *t == "agent_hitl_interrupt")
        .expect("LLM-node interrupt card");
    assert!(
        start < paused && paused < interrupt,
        "frame order {order:?}"
    );
    assert!(
        !order.contains(&"agent_tool_error"),
        "a pause is not a failure: {order:?}"
    );
    let interrupt_id = events[interrupt]["response_metadata"]["hitl_interrupt"]["interrupt_id"]
        .as_str()
        .expect("singular interrupt identity");
    let metadata = &events[paused]["response_metadata"];
    assert_eq!(metadata["tool_run_id"], call_id);
    assert_eq!(metadata["finish_reason"], finish_reason);
    assert_eq!(metadata["error"], Value::Null);
    assert_eq!(
        metadata["pause"],
        json!({"interrupt_id": interrupt_id, "guardrail_type": guardrail_type})
    );
    let stored = events[paused..]
        .iter()
        .filter(|event| event["type"] == "partial_message")
        .find_map(|event| event["response_metadata"]["tool_calls"].get(call_id))
        .expect("a partial_message storing the paused call");
    assert_eq!(stored["finish_reason"], finish_reason, "{stored}");
    assert_eq!(stored["pause"]["interrupt_id"], interrupt_id);
}

fn assert_llm_node_pause_progress(pause_events: &[Value]) -> Vec<Value> {
    let interrupts = pause_events
        .iter()
        .filter(|event| event["type"] == "agent_hitl_interrupt")
        .cloned()
        .collect::<Vec<_>>();
    assert_eq!(interrupts.len(), 1);
    assert_llm_node_call_paused(
        pause_events,
        "call_mcp",
        "awaiting_approval",
        "sensitive_tool",
    );
    let model_start = pause_events
        .iter()
        .find(|event| event["type"] == "agent_llm_start")
        .expect("pipeline LLM-node model start");
    assert_eq!(model_start["response_metadata"]["tool_name"], "answer");
    assert_eq!(
        model_start["response_metadata"]["metadata"]["langgraph_node"],
        "answer"
    );
    assert!(
        model_start["response_metadata"]
            .get("parent_agent_path")
            .is_none()
    );
    let tool_start = pause_events
        .iter()
        .find(|event| event["type"] == "agent_tool_start")
        .expect("pipeline LLM-node tool start");
    assert_eq!(tool_start["response_metadata"]["tool_run_id"], "call_mcp");
    assert_eq!(
        tool_start["response_metadata"]["metadata"]["langgraph_node"],
        "answer"
    );
    assert!(
        tool_start["response_metadata"]
            .get("parent_agent_path")
            .is_none()
    );
    interrupts
}

fn assert_llm_node_blocked_progress(browser: &[Value], expected_reason: &str) {
    let tool_end = browser
        .iter()
        .find(|event| {
            event["type"] == "agent_tool_end"
                && event["response_metadata"]["tool_run_id"] == "call_mcp"
        })
        .expect("same-call blocked tool completion");
    assert_eq!(
        tool_end["response_metadata"]["metadata"]["langgraph_node"],
        "answer"
    );
    let projected_blocked: Value = serde_json::from_str(
        tool_end["response_metadata"]["tool_output"]
            .as_str()
            .expect("structured blocked browser tool result"),
    )
    .expect("blocked browser tool result JSON");
    assert_eq!(projected_blocked["type"], "sensitive_tool_blocked");
    assert_eq!(projected_blocked["denial_reason"], expected_reason);
    assert_eq!(
        browser
            .iter()
            .filter(|event| {
                event["type"] == "agent_llm_start"
                    && event["response_metadata"]["tool_name"] == "answer"
            })
            .count(),
        2,
        "replayed call and final answer must not gain a duplicate graph-completion turn"
    );
}

fn sensitive_llm_node_assembler() -> (
    PipelineNativeAgentAssembler,
    CapturedModelRequests,
    Arc<AtomicUsize>,
) {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let token_response = || {
        runtime_response(&json!({
            "schema_version": "elitea.runtime.elitea-client-token.v1",
            "project_id": "00000000-0000-0000-0000-000000000017",
            "token": "ephemeral-pipeline-token"
        }))
    };
    let runtime = RuntimeContextClient::with_rpc(
        Routes(PipelineRuntimeContextFixture {
            responses: Mutex::new(VecDeque::from([token_response(), token_response()])),
            calls: Arc::new(AtomicUsize::new(0)),
            paths: Arc::new(Mutex::new(Vec::new())),
        }),
        RuntimeContextConfig {
            origin: "https://content.internal".to_owned(),
            deadline: Duration::from_secs(1),
            max_response_bytes: 32 * 1_024,
            max_application_response_bytes: 1_024 * 1_024,
            max_attachment_response_bytes: 1_024 * 1_024,
            max_artifact_response_bytes: 2 * 1_024 * 1_024,
        },
    )
    .expect("pipeline runtime-context fixture");
    let (gateway, captured) = test_model_gateway_client(
        vec![
            TestModelGatewayOutcome::Response(pipeline_mcp_tool_call_response()),
            TestModelGatewayOutcome::Response(pipeline_text_response("continued after block")),
        ],
        test_model_gateway_config(),
    )
    .expect("pipeline model gateway fixture");
    let platform = Arc::new(PlatformClient::new(Arc::new(runtime)));
    let model_facade = Arc::new(ModelFacade::from_gateway(gateway));
    let tool_calls = Arc::new(AtomicUsize::new(0));
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_runtime_clients(platform, model_facade)
    .with_mcp_connector(Arc::new(PipelineMcpConnector {
        connections: Arc::new(AtomicUsize::new(0)),
        tool_calls: Arc::clone(&tool_calls),
        read_only: true,
    }))
    .with_tool_policy(sensitive_pipeline_mcp_policy());
    (assembler, captured, tool_calls)
}

fn assert_llm_blocked_continuation(captured: &CapturedModelRequests, expected_reason: &str) {
    let captured = captured.lock().expect("captured model requests");
    assert_eq!(
        captured.len(),
        2,
        "resume must not replan before tool replay"
    );
    let continuation: Value =
        serde_json::from_slice(&captured[1].body).expect("continuation request JSON");
    let tool_message = continuation["messages"]
        .as_array()
        .expect("continuation messages")
        .iter()
        .find(|message| message["role"] == "tool" && message["tool_call_id"] == "call_mcp")
        .expect("same-call tool response delivered to model");
    let blocked: Value = serde_json::from_str(crate::test_content::untrusted_body(
        tool_message["content"]
            .as_str()
            .expect("structured tool response JSON"),
    ))
    .expect("structured blocked result");
    assert_eq!(blocked["type"], "sensitive_tool_blocked");
    assert_eq!(blocked["blocked_tool_name"], "lookup_release");
    assert_eq!(blocked["denial_reason"], expected_reason);
}

#[tokio::test]
async fn mcp_node_discovers_and_executes_one_read_without_a_model_turn() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let connections = Arc::new(AtomicUsize::new(0));
    let tool_calls = Arc::new(AtomicUsize::new(0));
    let connector = Arc::new(PipelineMcpConnector {
        connections: Arc::clone(&connections),
        tool_calls: Arc::clone(&tool_calls),
        read_only: true,
    });
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::clone(&checkpointer) as Arc<dyn Checkpointer>,
    )
    .with_mcp_connector(connector);
    let request = mcp_pipeline_request(
        "release intelligence",
        &["lookup_release"],
        "lookup_release",
    );
    let private_thread = private_pipeline_session_id(&request);
    let mut invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("authorized direct MCP pipeline");
    invocation
        .project_start(timestamp(0))
        .expect("browser start");
    let (mut run, mut projector, completion) = invocation.start().expect("MCP pipeline start");
    while let Some(event) = run.next_event().await.expect("MCP pipeline event") {
        let _ = projector.project(&event).expect("MCP event projection");
    }
    let selected = completion.select().await.expect("MCP result selection");
    let browser = projector
        .finish_after_eos(selected, timestamp(1))
        .expect("MCP browser completion");
    assert_eq!(connections.load(Ordering::Acquire), 1);
    assert_eq!(tool_calls.load(Ordering::Acquire), 1);
    let browser_content = browser
        .into_iter()
        .map(|event| current(&event)["content"].clone())
        .collect::<Vec<_>>();
    // A dict result is shown as fenced pretty JSON, not compact text.
    assert!(
        browser_content
            .iter()
            .any(|content| content
                == "```json\n{\n  \"release\": \"1.2\",\n  \"risk\": \"low\"\n}\n```"),
        "unexpected MCP completion: {browser_content:?}"
    );
    let checkpoint = checkpointer
        .load(&private_thread)
        .await
        .expect("checkpoint read")
        .expect("terminal MCP checkpoint");
    assert_eq!(
        checkpoint.state.get("records"),
        Some(&json!({"release": "1.2", "risk": "low"}))
    );
    assert_eq!(
        checkpoint.state.get("messages"),
        Some(&json!([
            {"role": "user", "content": "current"},
            {"role": "assistant", "content": "MCP read complete"}
        ]))
    );
}

#[tokio::test]
async fn mcp_node_assembles_server_declared_effect_without_executing_it() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let tool_calls = Arc::new(AtomicUsize::new(0));
    let connector = Arc::new(PipelineMcpConnector {
        connections: Arc::new(AtomicUsize::new(0)),
        tool_calls: Arc::clone(&tool_calls),
        read_only: false,
    });
    let assembler =
        PipelineNativeAgentAssembler::with_state(sessions, Arc::new(MemoryCheckpointer::new()))
            .with_mcp_connector(connector);
    let request = mcp_pipeline_request(
        "release intelligence",
        &["lookup_release"],
        "lookup_release",
    );
    assembler
        .assemble(authorized(&request))
        .await
        .expect("effectful direct MCP assembly");
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);
}

struct NamedReadTool(&'static str);

#[async_trait]
impl Tool for NamedReadTool {
    fn name(&self) -> &str {
        self.0
    }

    fn description(&self) -> &'static str {
        "pipeline tool selection fixture"
    }

    fn is_read_only(&self) -> bool {
        true
    }

    fn is_concurrency_safe(&self) -> bool {
        true
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        _arguments: Value,
    ) -> adk_rust::Result<Value> {
        Ok(json!({"ok": true}))
    }
}

#[tokio::test]
async fn node_toolset_exposes_only_exact_selected_names_in_declared_order() {
    let available: Arc<dyn Toolset> = Arc::new(BasicToolset::new(
        "release_repository",
        vec![
            Arc::new(NamedReadTool("get_issues")),
            Arc::new(NamedReadTool("list_branches_in_repo")),
            Arc::new(NamedReadTool("get_issue")),
        ],
    ));
    let context = Arc::new(SimpleToolContext::new("pipeline-toolset-test"));
    let selected = StrictNodeToolset::new(
        "release_repository",
        available,
        &["get_issue".to_owned(), "get_issues".to_owned()],
    );
    let tools = selected
        .tools(context.clone())
        .await
        .expect("exact selected toolset");
    assert_eq!(
        tools.iter().map(|tool| tool.name()).collect::<Vec<_>>(),
        ["get_issue", "get_issues"]
    );

    let missing = StrictNodeToolset::new(
        "release_repository",
        Arc::new(BasicToolset::new(
            "release_repository",
            vec![Arc::new(NamedReadTool("get_issues"))],
        )),
        &["not_available".to_owned()],
    );
    assert!(missing.tools(context).await.is_err());
}

#[tokio::test]
async fn pipeline_new_turn_executes_nodes_instead_of_reusing_completed_output() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let assembler = PipelineNativeAgentAssembler::with_state(sessions, checkpointer.clone());
    let mut request = pipeline_request();
    request.payload.application["version_details"]["instructions"] = json!(STATE_MODIFIER_PIPELINE);
    let private_thread = private_pipeline_session_id(&request);
    for (execution, input) in [("execution-first", "FIRST"), ("execution-second", "SECOND")] {
        request.payload.user_input = super::request::UserInput::Text(input.to_owned());
        let invocation = assembler
            .assemble(authorized_execution(&request, execution))
            .await
            .expect("turn assembly");
        let (mut run, _, _) = invocation.start().expect("turn start");
        let edge = run
            .next_event()
            .await
            .expect("transitional edge event")
            .expect("edge");
        assert!(
            edge.provider_metadata
                .contains_key(super::graph::state_modifier_trace::TRANSITIONAL_EDGE_METADATA_KEY),
            "expected state modifier transitional edge before result"
        );
        let node_trace = run.next_event().await.expect("node trace").expect("node");
        assert!(
            node_trace
                .provider_metadata
                .contains_key(super::graph::pipeline_node_trace::PIPELINE_NODE_TRACE_METADATA_KEY),
            "expected state modifier pipeline_node_v1 trace"
        );
        let state_trace = run.next_event().await.expect("state trace").expect("state");
        assert!(
            state_trace
                .provider_metadata
                .contains_key(super::graph::pipeline_node_trace::PIPELINE_STATE_METADATA_KEY),
            "expected terminal pipeline_state_v1 trace"
        );
        let event = run.next_event().await.expect("turn event").expect("result");
        assert_eq!(
            event.content().expect("content").parts,
            adk_rust::Content::new("assistant")
                .with_text(format!("Hello, {input}"))
                .parts,
            "a new turn must execute its nodes with the new input"
        );
        assert!(run.next_event().await.expect("turn EOS").is_none());
    }
    let checkpoints = checkpointer
        .list(&private_thread)
        .await
        .expect("retained checkpoints");
    assert!(
        checkpoints
            .iter()
            .any(|checkpoint| checkpoint.state.get("final_text") == Some(&json!("Hello, FIRST")))
    );
    assert_eq!(
        checkpoints.last().expect("new checkpoint").state["final_text"],
        json!("Hello, SECOND")
    );
}

#[tokio::test]
async fn pipeline_regeneration_restarts_paused_and_completed_graphs() {
    for complete_first in [false, true] {
        let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
        let checkpointer = Arc::new(MemoryCheckpointer::new());
        let assembler =
            PipelineNativeAgentAssembler::with_state(Arc::clone(&sessions), checkpointer.clone());
        let mut request = pipeline_request();
        let private_thread = private_pipeline_session_id(&request);
        let first = assembler
            .assemble(authorized(&request))
            .await
            .expect("first assembly");
        let (mut run, _, _) = first.start().expect("first start");
        let first_event = run
            .next_event()
            .await
            .expect("first event")
            .expect("first pause");
        let old_binding =
            pipeline_hitl_event_binding(&first_event, "elitea-agent", &private_thread)
                .expect("first checkpoint binding");
        let old_resume = resume_request(old_binding.interrupt_id());
        assert!(run.next_event().await.expect("first EOS").is_none());
        if complete_first {
            let resumed = assembler
                .assemble(authorized(&old_resume))
                .await
                .expect("resume assembly");
            let (mut run, _, _) = resumed.start().expect("resume start");
            while run.next_event().await.expect("resume event").is_some() {}
        }
        let old_checkpoint = checkpointer
            .load(&private_thread)
            .await
            .expect("load")
            .expect("checkpoint");
        let mut unrelated = old_checkpoint.clone();
        unrelated.thread_id = "unrelated-thread".to_owned();
        unrelated.checkpoint_id = "unrelated-checkpoint".to_owned();
        checkpointer
            .save(&unrelated)
            .await
            .expect("unrelated checkpoint");

        request.payload.is_regenerate = true;
        let regenerated = assembler
            .assemble(authorized(&request))
            .await
            .expect("regeneration assembly");
        assert!(
            checkpointer
                .load(&private_thread)
                .await
                .expect("reset graph")
                .is_none()
        );
        assert!(
            checkpointer
                .load("unrelated-thread")
                .await
                .expect("unrelated graph")
                .is_some()
        );
        let (mut run, _, _) = regenerated.start().expect("regeneration start");
        let event = run
            .next_event()
            .await
            .expect("regeneration event")
            .expect("new pause");
        let new_binding = pipeline_hitl_event_binding(&event, "elitea-agent", &private_thread)
            .expect("new checkpoint binding");
        assert_ne!(new_binding.interrupt_id(), old_binding.interrupt_id());
        assert!(run.next_event().await.expect("regeneration EOS").is_none());

        let stale = assembler.assemble(authorized(&old_resume)).await;
        assert!(
            stale.is_err(),
            "a regenerated graph must reject its old interrupt"
        );
        let resume = resume_request(new_binding.interrupt_id());
        let resumed = assembler
            .assemble(authorized(&resume))
            .await
            .expect("new resume assembly");
        let (mut run, _, _) = resumed.start().expect("new resume start");
        while run.next_event().await.expect("new resume event").is_some() {}
        assert_eq!(
            checkpointer
                .load(&private_thread)
                .await
                .expect("load final")
                .expect("final checkpoint")
                .pending_nodes,
            [] as [String; 0]
        );
    }
}

#[test]
fn pipeline_regeneration_refuses_interrupt_resume_flags() {
    let mut request = resume_request("stale-interrupt");
    request.payload.is_regenerate = true;
    assert!(authorized(&request).admit_pipeline().is_err());
}

async fn assert_pipeline_state_trace(
    run: &mut super::runtime::NativeAgentRun,
    projector: &mut super::events::AgentEventProjector,
) {
    let state_trace = run
        .next_event()
        .await
        .expect("pipeline state trace")
        .expect("pipeline_state_v1 event");
    assert!(
        state_trace
            .provider_metadata
            .contains_key(super::graph::pipeline_node_trace::PIPELINE_STATE_METADATA_KEY)
    );
    let projected = projector
        .project(&state_trace)
        .expect("pipeline state projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(projected.len(), 2);
    assert_eq!(
        projected[0]["response_metadata"]["metadata"]["node_type"],
        "pipeline_state"
    );
}

async fn assert_pipeline_node_and_state_traces(
    run: &mut super::runtime::NativeAgentRun,
    projector: &mut super::events::AgentEventProjector,
) {
    let node_trace = run
        .next_event()
        .await
        .expect("node trace read")
        .expect("pipeline_node_v1 event");
    assert!(
        node_trace
            .provider_metadata
            .contains_key(super::graph::pipeline_node_trace::PIPELINE_NODE_TRACE_METADATA_KEY)
    );
    let projected = projector
        .project(&node_trace)
        .expect("node trace projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(projected.len(), 2);
    assert_eq!(
        projected[0]["response_metadata"]["metadata"]["pipeline_node_v1"]["node_type"],
        "state_modifier"
    );
    assert_pipeline_state_trace(run, projector).await;
}

#[tokio::test]
async fn admitted_pipeline_uses_common_runner_and_resumes_exact_private_checkpoint() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let pipeline_assembler =
        PipelineNativeAgentAssembler::with_state(Arc::clone(&sessions), checkpointer.clone());
    let request = pipeline_request();
    let private_thread = private_pipeline_session_id(&request);
    assert_ne!(private_thread, "thread-1");

    let mut fresh_invocation = pipeline_assembler
        .assemble(authorized(&request))
        .await
        .expect("fresh pipeline assembly");
    assert_eq!(
        fresh_invocation
            .project_start(timestamp(0))
            .expect("start")
            .len(),
        1
    );
    let (mut run, mut projector, completion) = fresh_invocation.start().expect("pipeline start");
    let interrupt = run
        .next_event()
        .await
        .expect("pipeline event")
        .expect("HITL interrupt");
    let binding = pipeline_hitl_event_binding(&interrupt, "elitea-agent", &private_thread)
        .expect("private checkpoint binding");
    let interrupt_id = binding.interrupt_id().to_owned();
    let projected = projector
        .project(&interrupt)
        .expect("public interrupt projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(projected.len(), 1);
    assert_eq!(projected[0]["response_metadata"]["thread_id"], "thread-1");
    assert_eq!(
        projected[0]["response_metadata"]["hitl_interrupt"]["interrupt_id"],
        interrupt_id
    );
    assert!(!projected[0].to_string().contains(&private_thread));
    assert!(projector.is_paused());
    assert!(run.next_event().await.expect("paused EOS").is_none());
    drop(completion);

    let resume = resume_request(&interrupt_id);
    let mut resumed_invocation = pipeline_assembler
        .assemble(authorized(&resume))
        .await
        .expect("checkpoint-bound resume assembly");
    resumed_invocation
        .project_start(timestamp(1))
        .expect("resume browser start");
    let (mut run, mut projector, completion) = resumed_invocation.start().expect("resume start");
    assert_pipeline_state_trace(&mut run, &mut projector).await;
    let completed = run
        .next_event()
        .await
        .expect("completion event")
        .expect("pipeline completion marker");
    let projected_completion = projector
        .project(&completed)
        .expect("internal completion projection");
    assert!(
        projected_completion.is_empty(),
        "unexpected completion event {} projected {} browser events",
        completed.id,
        projected_completion.len()
    );
    assert!(run.next_event().await.expect("completed EOS").is_none());
    let browser_completion = completion.select().await.expect("completion selection");
    let final_events = projector
        .finish_after_eos(browser_completion, timestamp(2))
        .expect("terminal browser events")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(final_events.len(), 3);
    assert_eq!(final_events[0]["type"], "pipeline_finish");
    assert_eq!(final_events[0]["content"], "Pipeline completed.");
    assert!(
        final_events
            .iter()
            .all(|event| !event.to_string().contains(&private_thread))
    );

    let checkpoint = checkpointer
        .load(&private_thread)
        .await
        .expect("checkpoint read")
        .expect("terminal checkpoint");
    assert!(
        !serde_json::to_string(&checkpoint.state)
            .expect("checkpoint JSON")
            .contains("pipeline-resume")
    );
    let replay = pipeline_assembler.assemble(authorized(&resume)).await;
    let Err(replay) = replay else {
        panic!("completed interrupt replay was admitted");
    };
    assert_eq!(replay.code(), NativeAgentAssemblyErrorCode::InvalidInput);
}

async fn assert_fresh_printer_pause(
    assembler: &PipelineNativeAgentAssembler,
    fresh: &super::request::AgentExecutionRequest,
) {
    let mut invocation = assembler
        .assemble(authorized(fresh))
        .await
        .expect("fresh Printer assembly");
    invocation
        .project_start(timestamp(0))
        .expect("Printer browser start");
    let (mut run, mut projector, completion) = invocation.start().expect("Printer start");
    let printer_trace = run
        .next_event()
        .await
        .expect("Printer node trace")
        .expect("Printer pipeline_node_v1 event");
    assert!(
        printer_trace
            .provider_metadata
            .contains_key(super::graph::pipeline_node_trace::PIPELINE_NODE_TRACE_METADATA_KEY)
    );
    assert_eq!(
        projector
            .project(&printer_trace)
            .expect("Printer trace projection")
            .len(),
        2
    );
    assert_pipeline_state_trace(&mut run, &mut projector).await;
    let interrupt = run
        .next_event()
        .await
        .expect("Printer event")
        .expect("Printer checkpoint event");
    assert!(
        projector
            .project(&interrupt)
            .expect("Printer projection")
            .is_empty()
    );
    assert!(!projector.is_paused());
    assert!(run.next_event().await.expect("Printer EOS").is_none());
    let selected = completion
        .select()
        .await
        .expect("Printer fallback selection");
    let output = projector
        .finish_after_eos(selected, timestamp(1))
        .expect("Printer public result")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(
        output
            .iter()
            .map(|event| event["type"].as_str())
            .collect::<Vec<_>>(),
        [Some("agent_response"), Some("full_message")]
    );
    assert!(
        output
            .iter()
            .all(|event| { event["content"] == "Draft ready\n\n-----\n*Continue when ready.*" })
    );
    assert_eq!(output[1]["response_metadata"]["should_continue"], false);
    assert_eq!(output[1]["response_metadata"]["hitl_resume"], false);
}

#[tokio::test]
async fn printer_uses_the_common_runner_as_a_nonterminal_result_then_resumes_from_user_text() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let assembler =
        PipelineNativeAgentAssembler::with_state(Arc::clone(&sessions), checkpointer.clone());
    let fresh = printer_pipeline_request("start", false);
    let private_thread = private_pipeline_session_id(&fresh);
    assert_fresh_printer_pause(&assembler, &fresh).await;

    let resume = printer_pipeline_request("continue now", true);
    let mut invocation = assembler
        .assemble(authorized(&resume))
        .await
        .expect("checkpoint-bound Printer continuation");
    invocation
        .project_start(timestamp(2))
        .expect("Printer resume browser start");
    let (mut run, mut projector, completion) = invocation.start().expect("Printer resume start");
    let edge = run
        .next_event()
        .await
        .expect("Printer transitional edge")
        .expect("edge");
    let edge_frames = projector
        .project(&edge)
        .expect("Printer edge projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(edge_frames.len(), 1);
    assert_eq!(edge_frames[0]["type"], "agent_on_transitional_edge");
    assert_pipeline_node_and_state_traces(&mut run, &mut projector).await;
    let completed = run
        .next_event()
        .await
        .expect("Printer completion event")
        .expect("Printer completion marker");
    let progress = projector
        .project(&completed)
        .expect("Printer completion projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(progress.len(), 4);
    assert_eq!(progress[1]["content"], "continue now");
    assert!(
        run.next_event()
            .await
            .expect("Printer completed EOS")
            .is_none()
    );
    let selected = completion
        .select()
        .await
        .expect("Printer completion selection");
    let output = projector
        .finish_after_eos(selected, timestamp(3))
        .expect("Printer terminal result")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(output[0]["type"], "pipeline_finish");
    assert_eq!(output[0]["content"], "continue now");
    assert_eq!(output[2]["response_metadata"]["should_continue"], true);
    assert_eq!(output[2]["response_metadata"]["hitl_resume"], false);

    let checkpoint = checkpointer
        .load(&private_thread)
        .await
        .expect("Printer checkpoint read")
        .expect("Printer terminal checkpoint");
    assert_eq!(
        checkpoint.state.get("messages"),
        Some(&json!([
            {"role": "user", "content": "start"},
            {"role": "user", "content": "continue now"}
        ]))
    );
    let replay = assembler.assemble(authorized(&resume)).await;
    let Err(replay) = replay else {
        panic!("completed Printer continuation was replayed");
    };
    assert_eq!(replay.code(), NativeAgentAssemblyErrorCode::InvalidInput);
}

/// Demo issue 5: the Printer says "type anything to resume", and Main sends
/// what the user types as an ORDINARY start (no `should_continue`). That text
/// must resume the paused run at the reset node, as the SDK does, and not start
/// a new run at the entry point. After the run completes, the next ordinary
/// message starts a fresh run again.
#[tokio::test]
async fn ordinary_message_after_a_printer_pause_resumes_the_paused_run() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let assembler =
        PipelineNativeAgentAssembler::with_state(Arc::clone(&sessions), checkpointer.clone());
    let fresh = printer_pipeline_request("start", false);
    let private_thread = private_pipeline_session_id(&fresh);
    assert_fresh_printer_pause(&assembler, &fresh).await;

    let typed = printer_pipeline_request("done", false);
    let mut invocation = assembler
        .assemble(authorized_execution(&typed, "execution-typed"))
        .await
        .expect("ordinary message resumes the Printer pause");
    invocation
        .project_start(timestamp(2))
        .expect("resume browser start");
    let (mut run, mut projector, completion) = invocation.start().expect("resume start");
    let edge = run
        .next_event()
        .await
        .expect("transitional edge")
        .expect("edge");
    let edge_frames = projector
        .project(&edge)
        .expect("edge projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(edge_frames.len(), 1);
    assert_eq!(edge_frames[0]["type"], "agent_on_transitional_edge");
    assert_pipeline_node_and_state_traces(&mut run, &mut projector).await;
    let completed = run
        .next_event()
        .await
        .expect("completion event")
        .expect("completion marker");
    let progress = projector
        .project(&completed)
        .expect("completion projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(progress.len(), 4);
    assert_eq!(progress[1]["content"], "done");
    assert!(run.next_event().await.expect("completed EOS").is_none());
    let selected = completion.select().await.expect("completion selection");
    let output = projector
        .finish_after_eos(selected, timestamp(3))
        .expect("terminal result")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(output[0]["type"], "pipeline_finish");
    assert_eq!(output[0]["content"], "done");

    let checkpoint = checkpointer
        .load(&private_thread)
        .await
        .expect("checkpoint read")
        .expect("terminal checkpoint");
    // One run: the entry point did not run again for "done".
    assert_eq!(
        checkpoint.state.get("messages"),
        Some(&json!([
            {"role": "user", "content": "start"},
            {"role": "user", "content": "done"}
        ]))
    );

    // The run is complete, so the next ordinary message (a new execution, as
    // in production) runs from the entry point and pauses at the Printer again.
    let again = printer_pipeline_request("again", false);
    let mut invocation = assembler
        .assemble(authorized_execution(&again, "execution-again"))
        .await
        .expect("fresh assembly after completion");
    invocation
        .project_start(timestamp(4))
        .expect("fresh start projection");
    let (mut run, mut projector, _) = invocation.start().expect("fresh start");
    let printer_trace = run
        .next_event()
        .await
        .expect("printer trace")
        .expect("pipeline_node_v1");
    assert!(
        printer_trace
            .provider_metadata
            .contains_key(super::graph::pipeline_node_trace::PIPELINE_NODE_TRACE_METADATA_KEY)
    );
    assert_pipeline_state_trace(&mut run, &mut projector).await;
    let event = run
        .next_event()
        .await
        .expect("event")
        .expect("Printer pause");
    assert!(
        event
            .provider_metadata
            .contains_key(super::graph::PRINTER_PAUSE_METADATA_KEY)
    );
    assert!(run.next_event().await.expect("pause EOS").is_none());
}

#[tokio::test]
async fn state_modifier_result_survives_common_runner_projection_and_eos_completion() {
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let pipeline_assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::new(MemoryCheckpointer::new()),
    );
    let mut request = pipeline_request();
    request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("pipeline version")
        .insert("instructions".to_owned(), json!(STATE_MODIFIER_PIPELINE));

    let mut invocation = pipeline_assembler
        .assemble(authorized(&request))
        .await
        .expect("state modifier pipeline assembly");
    invocation
        .project_start(timestamp(0))
        .expect("browser start");
    let (mut run, mut projector, completion) = invocation.start().expect("pipeline start");
    let edge = run
        .next_event()
        .await
        .expect("transitional edge read")
        .expect("transitional edge event");
    let edge_projected = projector
        .project(&edge)
        .expect("transitional edge projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(edge_projected.len(), 1);
    assert_eq!(edge_projected[0]["type"], "agent_on_transitional_edge");
    assert_eq!(
        edge_projected[0]["response_metadata"]["metadata"]["langgraph_node"],
        "transform"
    );
    assert_eq!(edge_projected[0]["response_metadata"]["next_step"], "END");
    assert_eq!(
        edge_projected[0]["response_metadata"]["state"]["final_text"],
        "Hello, current"
    );

    assert_pipeline_node_and_state_traces(&mut run, &mut projector).await;

    let result = run
        .next_event()
        .await
        .expect("pipeline result read")
        .expect("pipeline result event");
    let progress = projector
        .project(&result)
        .expect("pipeline result projection")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(progress.len(), 4);
    assert_eq!(progress[1]["content"], "Hello, current");
    assert!(run.next_event().await.expect("pipeline EOS").is_none());

    let selected = completion.select().await.expect("completion selection");
    let completed = projector
        .finish_after_eos(selected, timestamp(1))
        .expect("browser completion")
        .into_iter()
        .map(|event| current(&event))
        .collect::<Vec<_>>();
    assert_eq!(completed.len(), 3);
    assert!(
        completed
            .iter()
            .all(|event| event["content"] == "Hello, current")
    );
}

#[tokio::test]
async fn state_modifier_transitional_edge_carries_node_errors_redacts_secrets_and_stays_state_modifier_only()
 {
    let yaml = r#"
state:
  input: str
  api_token:
    type: str
    value: "SUPER-SECRET-TOKEN"
  out: str
  final_text: str
entry_point: route
nodes:
  - id: route
    type: router
    condition: "'shape'"
    routes: [shape]
    default_output: shape
  - id: shape
    type: state_modifier
    template: "{{ input | nosuchfilter }}"
    input: [input]
    output: [out]
    settings: {on_error: continue, always_output_data: true}
    transition: finish
  - id: finish
    type: state_modifier
    template: "errors={{ node_errors | length }}"
    input: [node_errors]
    output: [final_text]
    transition: END
"#;
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let pipeline_assembler = PipelineNativeAgentAssembler::with_state(
        Arc::clone(&sessions),
        Arc::new(MemoryCheckpointer::new()),
    );
    let mut request = pipeline_request();
    request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("pipeline version")
        .insert("instructions".to_owned(), json!(yaml));

    let mut invocation = pipeline_assembler
        .assemble(authorized(&request))
        .await
        .expect("assemble");
    invocation.project_start(timestamp(0)).expect("start");
    let (mut run, mut projector, _completion) = invocation.start().expect("run");

    let mut projected = Vec::new();
    while let Some(event) = run.next_event().await.expect("event") {
        for frame in projector.project(&event).expect("project") {
            projected.push(current(&frame));
        }
    }
    let edges: Vec<_> = projected
        .iter()
        .filter(|e| e["type"] == "agent_on_transitional_edge")
        .collect();
    // Only the two State Modifier nodes emit; Router does NOT (FU-351 State Modifier-only).
    assert_eq!(edges.len(), 2, "{edges:?}");
    assert_eq!(
        edges[0]["response_metadata"]["metadata"]["langgraph_node"],
        "shape"
    );
    assert_eq!(edges[0]["response_metadata"]["next_step"], "finish");
    assert_eq!(
        edges[0]["response_metadata"]["state"]["node_errors"][0]["node"],
        "shape"
    );
    assert_eq!(
        edges[0]["response_metadata"]["state"]["api_token"],
        "[REDACTED]"
    );
    assert_eq!(
        edges[1]["response_metadata"]["metadata"]["langgraph_node"],
        "finish"
    );
    assert_eq!(edges[1]["response_metadata"]["next_step"], "END");
    assert_eq!(
        edges[1]["response_metadata"]["state"]["final_text"],
        "errors=1"
    );
    let all_json = serde_json::to_string(&edges).expect("json");
    assert!(!all_json.contains("SUPER-SECRET-TOKEN"));
}

/// #4028: a toolkit Main left out of the run (its credential was deleted)
/// is still a known alias. An LLM node or a Toolkit node that selects it is
/// admitted here; materialization names it and the node runs without it (an
/// LLM node) or is refused as unavailable (a Toolkit node). An alias that
/// names nothing at all is still refused.
#[test]
fn a_node_selecting_a_toolkit_main_left_out_is_admitted() {
    let left_out = |request: &mut super::request::AgentExecutionRequest| {
        let version = request
            .payload
            .application
            .get_mut("version_details")
            .and_then(Value::as_object_mut)
            .expect("version details");
        version.insert(
            "tools".to_owned(),
            json!([{
                "id": "00000000-0000-0000-0000-000000000091", "type": "gitlab_org", "toolkit_name": "release_repository",
                "settings": {}, "unavailable_reason": "toolkit.credential_unavailable"
            }]),
        );
    };
    let policy = runtime_tool_policy(&json!({}));
    for mut request in [
        llm_pipeline_request("release_repository", &["list_branches"], &["list_branches"]),
        toolkit_pipeline_request("release_repository", &["list_branches"], "list_branches"),
    ] {
        left_out(&mut request);
        let mut profile = PipelineExecutionProfile::validate(&request, false).expect("profile");
        let frozen = super::super::toolkits::FrozenToolSnapshot::from_version_details(
            request
                .payload
                .application
                .get("version_details")
                .and_then(Value::as_object)
                .expect("version details"),
        )
        .expect("frozen snapshot");
        assert_eq!(frozen.len(), 0);
        profile
            .validate_tool_snapshot(&frozen, &policy)
            .expect("a left-out toolkit is a known alias");
    }

    let mut unknown =
        llm_pipeline_request("other_repository", &["list_branches"], &["list_branches"]);
    left_out(&mut unknown);
    let mut profile = PipelineExecutionProfile::validate(&unknown, false).expect("profile");
    let frozen = super::super::toolkits::FrozenToolSnapshot::from_version_details(
        unknown
            .payload
            .application
            .get("version_details")
            .and_then(Value::as_object)
            .expect("version details"),
    )
    .expect("frozen snapshot");
    assert!(profile.validate_tool_snapshot(&frozen, &policy).is_err());
}

/// #990 review 3 — WHICH pause kinds a nested pipeline can raise.
///
/// An ordinary agent that calls a saved pipeline as a tool resumes the child's
/// own `hitl` node and nothing else: a sensitive-tool approval, a clarifying
/// question and an MCP authorization challenge are three further pause
/// contracts, each with its own resume shape, and none of them is implemented
/// for that parent. This function is what lets the child be refused at
/// ADMISSION — before it can raise a card nothing could answer — so it has to
/// name every kind from the STORED definition, never from the run.
#[test]
fn a_nested_pipeline_declares_every_pause_kind_it_can_raise() {
    // A pipeline whose `llm` node selects a tool the live policy marks
    // sensitive: the kind that pauses before a dispatch.
    let request =
        llm_pipeline_request("release_repository", &["list_branches"], &["list_branches"]);
    let policy = runtime_tool_policy(&json!({
        "toolkit_security": {
            "sensitive_tools": {"gitlab_org": ["list_branches"]},
            "sensitive_action_company_name": "Example Org"
        }
    }));
    let mut sensitive = PipelineExecutionProfile::validate(&request, false).expect("profile");
    let frozen = super::super::toolkits::FrozenToolSnapshot::from_version_details(
        request
            .payload
            .application
            .get("version_details")
            .and_then(Value::as_object)
            .expect("version details"),
    )
    .expect("frozen snapshot");
    sensitive
        .validate_tool_snapshot(&frozen, &policy)
        .expect("admitted sensitive node");
    assert_eq!(
        super::pipeline::guarded_interrupt_kinds(
            &sensitive,
            &crate::toolkits::DelegatedAuthorizationCatalog::default()
        ),
        vec!["sensitive tool approval"],
    );

    // The same document with NO sensitive tool raises nothing, which is what
    // makes the refusal above a decision rather than a blanket ban.
    let plain_policy = runtime_tool_policy(&json!({}));
    let mut plain = PipelineExecutionProfile::validate(&request, false).expect("profile");
    plain
        .validate_tool_snapshot(&frozen, &plain_policy)
        .expect("admitted plain node");
    assert!(
        super::pipeline::guarded_interrupt_kinds(
            &plain,
            &crate::toolkits::DelegatedAuthorizationCatalog::default()
        )
        .is_empty(),
        "a pipeline with no guarded tool must not be refused"
    );

    // An MCP toolkit that challenges for authorization is known from the
    // catalog the materializer built, not from the definition.
    let mut authorization = crate::toolkits::DelegatedAuthorizationCatalog::default();
    authorization
        .insert(
            "lookup_release",
            crate::toolkits::DelegatedAuthorizationRequirement::new(
                "Remote MCP".to_owned(),
                "mcp".to_owned(),
                "https://mcp.example.invalid/v1/mcp".to_owned(),
                None,
                None,
            )
            .expect("authorization requirement"),
        )
        .expect("catalog entry");
    assert_eq!(
        super::pipeline::guarded_interrupt_kinds(&plain, &authorization),
        vec!["MCP authorization"],
    );
}

/// The clarifying-question kind comes from the child's own stored shell, so it
/// is read the same way every other internal-tool toggle is.
#[test]
fn a_nested_pipeline_with_ask_user_declares_its_clarifying_pause() {
    let mut request =
        llm_pipeline_request("release_repository", &["list_branches"], &["list_branches"]);
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("version details");
    version.insert("internal_tools".to_owned(), json!(["ask_user"]));
    let profile = PipelineExecutionProfile::validate(&request, false).expect("profile");
    assert_eq!(
        super::pipeline::guarded_interrupt_kinds(
            &profile,
            &crate::toolkits::DelegatedAuthorizationCatalog::default()
        ),
        vec!["clarifying questions"],
    );
}

/// ADR-0041 decision 5: each pause kind a pipeline called as an Agent's tool
/// cannot resume is refused with one typed cause whose detail names the kind.
#[test]
fn an_unsupported_child_pause_is_refused_with_a_cause_naming_its_kind() {
    for (kind, detail) in [
        ("sensitive tool approval", "sensitive_tool_approval"),
        ("clarifying questions", "clarifying_questions"),
        ("MCP authorization", "mcp_authorization"),
        ("ordinary child continuation", "unscoped_agent_node"),
        ("static continuation", "static_pause_under_graph_root"),
        ("hitl gate", "hitl_gate_under_graph_root"),
        ("owner path", "pause_past_owner_path_tiers"),
    ] {
        let error = super::pipeline::unsupported_pipeline_child_pauses(kind);
        assert_eq!(
            error.code(),
            super::runtime::NativeAgentAssemblyErrorCode::UnsupportedCapability
        );
        let cause = error.cause().expect("typed cause");
        assert_eq!(cause.code(), super::pipeline::UNSUPPORTED_CHILD_PAUSE_CODE);
        assert_eq!(cause.detail(), Some(detail), "{kind}");
    }
}

#[tokio::test]
async fn direct_mcp_setup_failure_preserves_configuration_category_without_model() {
    let connections = Arc::new(AtomicUsize::new(0));
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::new(MemoryCheckpointer::new()),
    )
    .with_mcp_connector(Arc::new(PipelineMcpConnector {
        connections: Arc::clone(&connections),
        tool_calls: Arc::new(AtomicUsize::new(0)),
        read_only: true,
    }));
    let mut request = mcp_pipeline_request(
        "release intelligence",
        &["lookup_release"],
        "lookup_release",
    );
    request.payload.application["version_details"]["tools"][0]["settings"]["timeout"] = json!(0);
    let error = assembler
        .assemble(authorized(&request))
        .await
        .err()
        .expect("invalid MCP timeout must fail assembly");
    assert_eq!(
        error.code(),
        NativeAgentAssemblyErrorCode::InvalidConfiguration
    );
    assert_eq!(
        error.to_string(),
        "the native MCP toolsets could not be materialized"
    );
    assert!(!error.retryable());
    assert_eq!(connections.load(Ordering::Acquire), 0);
}

const LIMIT_SENTINEL: &str = "SENTINELPRIVATEPAYLOAD";

fn pipeline_profile_refusal(instructions: &str) -> super::runtime::NativeAgentAssemblyError {
    let mut request = pipeline_request();
    request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture")
        .insert("instructions".to_owned(), json!(instructions));
    match PipelineExecutionProfile::validate(&request, false) {
        Ok(_) => panic!("the pipeline was admitted"),
        Err(error) => error,
    }
}

/// A stored pipeline whose YAML aliases expand past the budget (post-merge
/// browser pass, pipeline 164: a six-level `&a [l×8]` … `&f` chain used as a
/// state value) is refused fast at the start path's profile stage with the
/// typed expansion limit, so the person sees the agent-settings limit message
/// instead of "The execution input is invalid.". Driven through the same
/// `admit_pipeline_with_policy` entry the lifecycle calls.
#[test]
fn an_alias_expansion_bomb_is_refused_at_start_admission_with_the_named_limit() {
    let mut chain = String::from("defs:\n");
    let mut item = "l".to_owned();
    for level in 0..6 {
        let name = format!("x{level}");
        std::fmt::Write::write_fmt(
            &mut chain,
            format_args!("  {name}: &{name} [{}]\n", [item.as_str(); 8].join(", ")),
        )
        .expect("write to string");
        item = format!("*{name}");
    }
    let instructions = format!(
        "{chain}state:\n  big:\n    type: list\n    value: {item}\nentry_point: a\nnodes:\n  - id: a\n    type: state_modifier\n    transition: END\n"
    );
    let mut request = pipeline_request();
    request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture")
        .insert("instructions".to_owned(), json!(instructions));
    let started = std::time::Instant::now();
    let error = admission_error(authorized(&request).admit_pipeline());
    assert!(
        started.elapsed() < std::time::Duration::from_secs(2),
        "the refusal must stay fast, took {:?}",
        started.elapsed()
    );
    assert_eq!(
        error.code(),
        NativeAgentAssemblyErrorCode::AgentSettingsLimit
    );
    assert_eq!(
        error.cause().map(|cause| (cause.code(), cause.detail())),
        Some((
            "graph.pipeline.yaml_expansion_exceeded",
            Some("yaml_expansion")
        ))
    );
    assert!(!error.retryable());
    let (_, message, retryable) = crate::protocol::output::runtime_error_policy(
        crate::protocol::output::RuntimeFailureKind::ExecutionInputFieldLimit(
            crate::protocol::InputLimitField::AgentSettings,
        ),
    );
    assert!(message.contains("agent instructions or settings exceed a platform input limit"));
    assert!(!retryable);
}

/// Bound refusals name the limit in the Worker's log and map to the registered
/// agent-settings message instead of the generic resource or input texts.
#[test]
fn pipeline_size_and_count_refusals_map_to_the_agent_settings_limit_without_content() {
    let small =
        "entry_point: a\nnodes:\n  - id: a\n    type: state_modifier\n    transition: END\n";
    let oversized_document = format!("{small}# {LIMIT_SENTINEL}{}\n", "p".repeat(512 * 1024 + 1));
    let mut too_many_nodes = String::from("entry_point: n0\nnodes:\n");
    for n in 0..129 {
        std::fmt::Write::write_fmt(
            &mut too_many_nodes,
            format_args!(
                "  - id: n{n}\n    type: state_modifier\n    template: {LIMIT_SENTINEL}\n    transition: END\n"
            ),
        )
        .expect("write to string");
    }
    let oversized_node = format!(
        "entry_point: a\nnodes:\n  - id: a\n    type: state_modifier\n    template: {}\n    transition: END\n",
        LIMIT_SENTINEL.repeat(70 * 1024 / LIMIT_SENTINEL.len() + 1)
    );
    for (name, instructions, cause) in [
        (
            "profile bound",
            oversized_document,
            Some(("graph.pipeline.yaml_bytes_exceeded", "yaml_bytes")),
        ),
        (
            "node count",
            too_many_nodes,
            Some(("graph.pipeline.node_count_exceeded", "node_count")),
        ),
        (
            "node bound",
            oversized_node,
            Some((
                "graph.pipeline.node_limit_exceeded",
                "nodes[].state_modifier",
            )),
        ),
    ] {
        let error = pipeline_profile_refusal(&instructions);
        assert_eq!(
            error.code(),
            NativeAgentAssemblyErrorCode::AgentSettingsLimit,
            "{name}"
        );
        assert!(!error.retryable(), "{name}");
        assert_eq!(
            error.cause().map(|cause| (cause.code(), cause.detail())),
            cause.map(|(code, detail)| (code, Some(detail))),
            "{name}"
        );
        for rendered in [error.to_string(), format!("{error:?}")] {
            assert!(!rendered.contains(LIMIT_SENTINEL), "{name}: {rendered}");
        }
    }
}

/// A value that cannot be an identifier has no registered readable message, so
/// the wire code stays generic while the Worker's own log carries the field.
#[test]
fn pipeline_identifier_refusals_stay_invalid_input_with_a_field_cause() {
    let error = pipeline_profile_refusal(
        "entry_point: 9007199254740993\nnodes:\n  - id: a\n    type: state_modifier\n    transition: END\n",
    );
    assert_eq!(error.code(), NativeAgentAssemblyErrorCode::InvalidInput);
    assert!(!error.retryable());
    let cause = error.cause().expect("identifier refusal carries a cause");
    assert_eq!(cause.code(), "graph.pipeline.invalid_identifier");
    assert_eq!(cause.detail(), Some("entry_point"));
    assert!(!format!("{error:?} {error} {cause:?}").contains("9007199254740993"));
}

/// Each turn and each regeneration starts typed channels from their declared
/// defaults; a new turn never reduces onto the previous turn's final state.
#[tokio::test]
async fn typed_reducers_restart_from_defaults_on_regeneration_and_on_a_new_turn() {
    const LOOP: &str = r#"
state:
  count: {type: int, value: 0, reducer: sum_int}
  findings: {type: list, value: [seed], reducer: append}
entry_point: tick
nodes:
  - id: tick
    type: state_modifier
    template: "1"
    output: [count]
    transition: collect
  - id: collect
    type: state_modifier
    template: '["visit {{ count }}"]'
    input: [count]
    output: [findings]
    transition: choose
  - id: choose
    type: router
    condition: "{{ 'tick' if count < 3 else 'END' }}"
    input: [count]
    routes: [tick, END]
    default_output: END
"#;
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let assembler = PipelineNativeAgentAssembler::with_state(sessions, checkpointer.clone());
    let mut request = pipeline_request();
    request.payload.application["version_details"]["instructions"] = json!(LOOP);
    let private_thread = private_pipeline_session_id(&request);
    let expected = json!(["seed", "visit 1", "visit 2", "visit 3"]);
    let mut terminal_ids = Vec::new();
    for (execution, regenerate) in [
        ("execution-first", false),
        ("execution-regenerated", true),
        ("execution-second", false),
    ] {
        request.payload.is_regenerate = regenerate;
        let invocation = assembler
            .assemble(authorized_execution(&request, execution))
            .await
            .expect("typed reducer turn assembly");
        let (mut run, _, _) = invocation.start().expect("typed reducer turn start");
        while run
            .next_event()
            .await
            .expect("typed reducer event")
            .is_some()
        {}
        let last = checkpointer
            .load(&private_thread)
            .await
            .expect("load")
            .expect("terminal checkpoint");
        assert!(last.pending_nodes.is_empty(), "{execution}");
        assert_eq!(last.state["count"], json!(3), "{execution}");
        assert_eq!(last.state["findings"], expected, "{execution}");
        terminal_ids.push(last.checkpoint_id);
    }
    // Every turn executed its nodes and wrote its own terminal checkpoint.
    terminal_ids.dedup();
    assert_eq!(terminal_ids.len(), 3);
}

/// Review round 1, finding 6: a pipeline redeems the claim context for its
/// index tools when a toolkit node calls an index tool on a toolkit that
/// carries Main's catalog — not only when it has LLM or application nodes.
/// The predicate `bind_node_runtimes` gates the redemption on is exercised
/// over the admitted snapshot: the catalog toolkit alone, the index tool
/// name alone, or a family outside the I1 set does not ask for it.
#[test]
fn a_toolkit_node_calling_an_index_tool_on_a_catalog_toolkit_asks_for_the_claim_context() {
    let catalog = json!([{
        "name": "docs",
        "index_id": "0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b",
        "embedding_model": "text-embedding-3-small",
        "embedding_dimension": 4
    }]);
    let gitlab_toolkit = |indexes: Option<&Value>| {
        let mut toolkit = json!({
            "id": "00000000-0000-0000-0000-000000000091",
            "type": "gitlab",
            "toolkit_name": "release_repository",
            "settings": {
                "gitlab_configuration": {
                    "url": "https://gitlab.example.invalid",
                    "private_token": "claim-materialized-token"
                },
                "repository": "group/project",
                "branch": "main",
                "selected_tools": ["list_indexes", "read_file"]
            }
        });
        if let Some(indexes) = indexes {
            toolkit["indexes"] = indexes.clone();
        }
        toolkit
    };
    let request_for = |tool: &str, toolkit: Value| {
        let mut request = toolkit_pipeline_request("release_repository", &[], tool);
        let version = request
            .payload
            .application
            .get_mut("version_details")
            .and_then(Value::as_object_mut)
            .expect("version details");
        version.insert("tools".to_owned(), json!([toolkit]));
        request
    };
    let policy = runtime_tool_policy(&json!({"toolkit_security": {}}));
    let asks = |tool: &str, toolkit: Value| {
        let request = request_for(tool, toolkit);
        let profile = PipelineExecutionProfile::validate(&request, false).expect("profile");
        let frozen = crate::toolkits::FrozenToolSnapshot::from_version_details(
            request
                .payload
                .application
                .get("version_details")
                .and_then(Value::as_object)
                .expect("version details"),
        )
        .expect("frozen snapshot");
        let admitted = frozen.apply_policy(&policy);
        super::pipeline::pipeline_calls_index_tool(profile.definition(), &admitted)
    };
    // A toolkit node calling list_indexes on a catalog-bearing gitlab toolkit.
    assert!(asks("list_indexes", gitlab_toolkit(Some(&catalog))));
    // The same node on a toolkit WITHOUT a catalog (Python indexing): the
    // SDK worker would serve the tool; this worker has nothing to redeem for.
    assert!(!asks("list_indexes", gitlab_toolkit(None)));
    // A family tool on a catalog toolkit needs no claim context.
    assert!(!asks("read_file", gitlab_toolkit(Some(&catalog))));
    // index_data is an SDK index tool name this worker never serves inline
    // (review round 2): a node naming it redeems nothing either.
    assert!(!asks("index_data", gitlab_toolkit(Some(&catalog))));
    // A family outside the I1 set never composes index tools, catalog or not.
    let mut other = gitlab_toolkit(Some(&catalog));
    other["type"] = json!("gitlab_org");
    other["settings"]["repositories"] = json!("group/project");
    assert!(!asks("list_indexes", other));
}

/// FU-269 (E2): Main's paused writer rides only on a continuation that
/// re-enters a paused root row; a fresh run whose claim carries one is refused
/// before anything runs.
#[tokio::test]
async fn a_paused_writer_is_refused_on_a_fresh_run() {
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::new(MemoryCheckpointer::new()),
    );
    let request = pipeline_request();
    let writer = crate::protocol::elitea::runtime::v1::PausedWriterV1 {
        execution_id: "0123456789abcdef0123456789abcdef".to_owned(),
        generation: 1,
    };
    assert!(
        assembler
            .assemble(authorized_execution_with_paused_writer(
                &request,
                "execution-fresh",
                Some(writer)
            ))
            .await
            .is_err(),
        "a fresh run carrying a paused writer must be refused"
    );
}

/// FU-269 (decision 2): the FU-265 meta key is gone; a continuation that
/// still carries it is refused by the strict profile, as any unknown key is.
#[tokio::test]
async fn the_retired_paused_writer_meta_key_is_refused() {
    let assembler = PipelineNativeAgentAssembler::with_state(
        Arc::new(InMemorySessionService::new()),
        Arc::new(MemoryCheckpointer::new()),
    );
    let mut request = pipeline_request();
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some("approve".to_owned());
    request.payload.meta.insert(
        "elitea.continuation.paused_writer.v1".to_owned(),
        json!({"execution_id": "0123456789abcdef0123456789abcdef", "generation": 1}),
    );
    let Err(error) = assembler
        .assemble(authorized_execution(&request, "execution-continue"))
        .await
    else {
        panic!("a continuation carrying the retired key must be refused");
    };
    assert_eq!(
        error.code(),
        NativeAgentAssemblyErrorCode::UnsupportedCapability,
        "{error}"
    );
}

#[tokio::test]
async fn pipeline_execution_records_last_writer_node_id_in_pipeline_state_v1() {
    const WRITER_PIPELINE: &str = r#"
state:
  items: list
  shared_value: str
  chunks: list
  aggregated_rows: list
  messages: list
entry_point: first_mod
nodes:
  - id: first_mod
    type: state_modifier
    template: '["a", "b"]'
    input: [input]
    output: [items]
    transition: set_shared
  - id: set_shared
    type: state_modifier
    template: "draft-{{ input }}"
    input: [input]
    output: [shared_value]
    transition: split_step
  - id: split_step
    type: split_out
    source: items
    output: [chunks]
    split: {mode: list}
    destination: chunk
    transition: agg_step
  - id: agg_step
    type: aggregate
    source: chunks
    output: [aggregated_rows]
    layout: split_out
    regroup: none
    operations:
      - {operation: count_rows, output: count}
    transition: second_mod
  - id: second_mod
    type: state_modifier
    template: "final-{{ input }}"
    input: [input]
    output: [shared_value]
    transition: route_step
  - id: route_step
    type: router
    condition: "{{ shared_value }}"
    routes: [END]
    default_output: END
    input: [shared_value]
"#;
    super::graph::compiler::PipelineDefinition::from_yaml(WRITER_PIPELINE)
        .expect("valid writer yaml");
    let sessions: Arc<dyn SessionService> = Arc::new(InMemorySessionService::new());
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let assembler = PipelineNativeAgentAssembler::with_state(sessions, checkpointer);
    let mut request = pipeline_request();
    request.payload.user_input = super::request::UserInput::Text("hello".to_owned());
    request.payload.application["version_details"]["instructions"] = json!(WRITER_PIPELINE);
    let invocation = assembler
        .assemble(authorized_execution(&request, "execution-writers"))
        .await
        .expect("writer pipeline assembly");
    let (mut run, _, _) = invocation.start().expect("writer pipeline start");
    let mut state_event = None;
    while let Some(ev) = run.next_event().await.expect("event") {
        if let Some(parsed) = super::graph::pipeline_node_trace::PipelineStateEvent::from_event(&ev)
            .expect("valid state trace")
        {
            state_event = Some(parsed);
        }
    }
    let parsed = state_event.expect("terminal pipeline_state_v1 event");
    let writers = parsed.state.writers.expect("persisted writers");
    assert_eq!(writers.get("items").map(String::as_str), Some("first_mod"));
    assert_eq!(
        writers.get("shared_value").map(String::as_str),
        Some("second_mod")
    );
    assert_eq!(
        writers.get("chunks").map(String::as_str),
        Some("split_step")
    );
    assert_eq!(
        writers.get("aggregated_rows").map(String::as_str),
        Some("agg_step")
    );
    assert!(!writers.contains_key("messages"));
    assert!(!writers.contains_key("router_output"));
    assert!(
        parsed
            .state
            .internal_keys
            .contains(&"router_output".to_owned())
    );
}

/// #3960 case C: an MCP node on a server that refuses discovery until the
/// user authorizes it (the toolkit selects no tool of its own) pauses on the
/// authorization card. It was refused as a node type this deployment cannot
/// serve, because discovery left the node's toolkit without a toolset.
#[tokio::test]
async fn mcp_node_on_a_server_needing_authorization_at_discovery_pauses_for_the_card() {
    let (assembler, _captured, _connections, tool_calls) =
        delegated_authorization_llm_assembler("unused", false, false);
    let request = mcp_pipeline_request("release intelligence", &[], "lookup_release");
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("an MCP node needing authorization is admitted");
    let (paused, graph_interrupt) = collect_pipeline_pause_events(invocation).await;
    let card = paused
        .iter()
        .find(|event| event["type"] == "mcp_authorization_required")
        .expect("the MCP node's authorization card");
    assert_eq!(
        card["response_metadata"]["toolkit_name"].as_str(),
        Some("release intelligence"),
        "{card}"
    );
    assert!(graph_interrupt.is_some(), "the run pauses at the node");
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);
}

/// #3960 case C with an LLM node on the same toolkit: the guard serves the
/// tools of both nodes, so the MCP node still pauses on the card instead of
/// being refused because an LLM node also names the toolkit.
#[tokio::test]
async fn mcp_node_sharing_its_toolkit_with_an_llm_node_pauses_for_the_card() {
    let (assembler, _captured, _connections, tool_calls) =
        delegated_authorization_llm_assembler("unused", false, false);
    let mut request = mcp_pipeline_request("release intelligence", &[], "lookup_release");
    request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("application version fixture")
        .insert(
            "instructions".to_owned(),
            json!(
                "state:\n  records: dict\n  answer: str\n  messages: list\nentry_point: direct\nnodes:\n  - id: direct\n    type: mcp\n    toolkit_name: \"release intelligence\"\n    tool: \"lookup_release\"\n    input_mapping:\n      release: {type: fixed, value: '1.2'}\n    output: [records, messages]\n    structured_output: true\n    transition: answer\n  - id: answer\n    type: llm\n    output: [answer, messages]\n    tool_names:\n      release intelligence: [lookup_release]\n    transition: END\n"
            ),
        );
    let invocation = assembler
        .assemble(authorized(&request))
        .await
        .expect("an MCP node sharing its toolkit with an LLM node is admitted");
    let (paused, graph_interrupt) = collect_pipeline_pause_events(invocation).await;
    assert!(
        paused
            .iter()
            .any(|event| event["type"] == "mcp_authorization_required"),
        "the MCP node's authorization card"
    );
    assert!(graph_interrupt.is_some(), "the run pauses at the node");
    assert_eq!(tool_calls.load(Ordering::Acquire), 0);
}

/// ADR-0073, story 4812: the LLM nodes of a pipeline bind the model of the
/// pipeline with ITS budget, and the request of every node reads "Send all"
/// from that budget.
#[test]
fn a_pipeline_follows_the_send_all_setting_of_its_model() {
    use super::request::ModelContextLimits;
    for send_all in [true, false] {
        let mut request = pipeline_request();
        request.payload.model_context_limits = Some(ModelContextLimits {
            context_window_tokens: 200_000,
            max_output_tokens: 16_000,
            context_window_fallback: false,
            max_output_fallback: false,
            max_input_tokens: None,
            send_all_tools: send_all,
        });
        let admitted = authorized(&request)
            .admit_pipeline()
            .expect("pipeline admission");
        assert_eq!(
            admitted
                .profile()
                .shell()
                .context_budget()
                .map(|budget| budget.limits.send_all_tools),
            Some(send_all)
        );
    }
}

#[test]
fn unowned_guarded_interrupt_kinds_checks_colliding_and_discovery_mcp_tools() {
    use elitea_agent_runtime::toolkits::{
        DelegatedAuthorizationCatalog, DelegatedAuthorizationRequirement,
    };

    let mut request = mcp_pipeline_request("release intelligence", &["shared_tool"], "shared_tool");
    let version = request
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("version");
    version.insert(
        "instructions".to_owned(),
        json!(
            "state:\n  records: str\n  messages: list\n  gathered: list\n  note: str\nentry_point: fan\nnodes:\n  - id: fan\n    type: parallel\n    branches:\n      - id: b1\n        node: t1\n      - id: b2\n        node: noop\n    max_concurrency: 2\n    wait: all\n    output: [gathered]\n    transition: END\n  - id: t1\n    type: llm\n    output: [records, messages]\n    tool_names:\n      \"release intelligence\": [\"shared_tool\"]\n  - id: noop\n    type: llm\n    output: [note]\n"
        ),
    );
    let admitted = authorized(&request)
        .admit_pipeline()
        .expect("pipeline admission");

    let mut colliding = DelegatedAuthorizationCatalog::default();
    let req_a = DelegatedAuthorizationRequirement::new(
        "release intelligence".to_owned(),
        "mcp".to_owned(),
        "https://mcp.example.invalid/v1/mcp".to_owned(),
        None,
        None,
    )
    .expect("req_a");
    let req_b = DelegatedAuthorizationRequirement::new(
        "mcp_b".to_owned(),
        "mcp".to_owned(),
        "https://b.example.invalid/mcp".to_owned(),
        None,
        None,
    )
    .expect("req_b");
    colliding.insert("shared_tool", req_a).expect("insert a");
    colliding.insert("shared_tool", req_b).expect("insert b");

    let kinds = super::pipeline::unowned_guarded_interrupt_kinds(admitted.profile(), &colliding);
    assert!(
        kinds.contains("MCP authorization"),
        "colliding MCP tool with unowned alias must stay unowned: {kinds:?}"
    );

    // Discovery-only MCP requirement with no matching fan-out node stays unowned.
    let mut discovery_only = DelegatedAuthorizationCatalog::default();
    discovery_only
        .insert_discovery_requirement(
            DelegatedAuthorizationRequirement::new(
                "mcp_unowned_disc".to_owned(),
                "mcp".to_owned(),
                "https://disc.example.invalid/mcp".to_owned(),
                None,
                None,
            )
            .expect("disc req"),
        )
        .expect("insert discovery");
    let disc_kinds =
        super::pipeline::unowned_guarded_interrupt_kinds(admitted.profile(), &discovery_only);
    assert!(
        disc_kinds.contains("MCP authorization"),
        "unowned discovery MCP requirement must stay unowned: {disc_kinds:?}"
    );
}

#[test]
fn unowned_guarded_interrupt_kinds_checks_ask_user_and_sensitive_tools() {
    use elitea_agent_runtime::toolkits::DelegatedAuthorizationCatalog;

    // Unowned ask_user node outside parallel inserts "clarifying questions" when ask_user is enabled.
    let unowned_ask = ask_user_llm_pipeline_request();
    let ask_admitted = authorized(&unowned_ask)
        .admit_pipeline()
        .expect("ask admission");
    let ask_kinds = super::pipeline::unowned_guarded_interrupt_kinds(
        ask_admitted.profile(),
        &DelegatedAuthorizationCatalog::default(),
    );
    assert!(
        ask_kinds.contains("clarifying questions"),
        "unowned ask_user must be flagged: {ask_kinds:?}"
    );

    // Fan-out-only ask_user node inside parallel does NOT flag "clarifying questions".
    let mut owned_ask = ask_user_llm_pipeline_request();
    let version = owned_ask
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("version");
    version.insert(
        "instructions".to_owned(),
        json!(
            "state:\n  answer: str\n  messages: list\n  gathered: list\n  note: str\nentry_point: fan\nnodes:\n  - id: fan\n    type: parallel\n    branches:\n      - id: b1\n        node: ask\n      - id: b2\n        node: noop\n    max_concurrency: 2\n    wait: all\n    output: [gathered]\n    transition: END\n  - id: ask\n    type: llm\n    output: [answer, messages]\n    tool_names:\n      ask_user: [\"ask_user\"]\n  - id: noop\n    type: llm\n    output: [note]\n"
        ),
    );
    let owned_ask_admitted = authorized(&owned_ask)
        .admit_pipeline()
        .expect("owned ask admission");
    let owned_ask_kinds = super::pipeline::unowned_guarded_interrupt_kinds(
        owned_ask_admitted.profile(),
        &DelegatedAuthorizationCatalog::default(),
    );
    assert!(
        !owned_ask_kinds.contains("clarifying questions"),
        "fan-out-only ask_user must not be flagged unowned: {owned_ask_kinds:?}"
    );

    // Unowned sensitive tool outside parallel flags "sensitive tool approval"; fan-out-only does not.
    let sensitive = runtime_tool_policy(&json!({
        "toolkit_security": {
            "sensitive_tools": {"gitlab_org": ["get_issues"]}
        }
    }));
    let sens_unowned =
        toolkit_pipeline_request("release_repository", &["get_issues"], "get_issues");
    let sens_unowned_admitted = authorized(&sens_unowned)
        .admit_pipeline_with_policy(&sensitive)
        .expect("sens unowned admission");
    let sens_unowned_kinds = super::pipeline::unowned_guarded_interrupt_kinds(
        sens_unowned_admitted.profile(),
        &DelegatedAuthorizationCatalog::default(),
    );
    assert!(
        sens_unowned_kinds.contains("sensitive tool approval"),
        "unowned sensitive tool must be flagged: {sens_unowned_kinds:?}"
    );

    let mut sens_owned =
        toolkit_pipeline_request("release_repository", &["get_issues"], "get_issues");
    let version = sens_owned
        .payload
        .application
        .get_mut("version_details")
        .and_then(Value::as_object_mut)
        .expect("version");
    version.insert(
        "instructions".to_owned(),
        json!(
            "state:\n  records: dict\n  messages: list\n  gathered: list\n  note: str\nentry_point: fan\nnodes:\n  - id: fan\n    type: parallel\n    branches:\n      - id: b1\n        node: t1\n      - id: b2\n        node: noop\n    max_concurrency: 2\n    wait: all\n    output: [gathered]\n    transition: END\n  - id: t1\n    type: toolkit\n    toolkit_name: \"release_repository\"\n    tool: \"get_issues\"\n    input_mapping:\n      repository: {type: fixed, value: group/project}\n    output: [records, messages]\n  - id: noop\n    type: llm\n    output: [note]\n"
        ),
    );
    let sens_owned_admitted = authorized(&sens_owned)
        .admit_pipeline_with_policy(&sensitive)
        .expect("sens owned admission");
    let sens_owned_kinds = super::pipeline::unowned_guarded_interrupt_kinds(
        sens_owned_admitted.profile(),
        &DelegatedAuthorizationCatalog::default(),
    );
    assert!(
        !sens_owned_kinds.contains("sensitive tool approval"),
        "fan-out-only sensitive tool must not be flagged unowned: {sens_owned_kinds:?}"
    );
}
