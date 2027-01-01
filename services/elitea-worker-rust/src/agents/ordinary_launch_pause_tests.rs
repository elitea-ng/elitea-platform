//! A saved agent that the Orchestrator starts with `launch_capability` and
//! that holds a tool needing approval (ADR-0062).
//!
//! Each run drives the whole ordinary assembler twice, as two workers would:
//! the first run must end paused with exactly one card for the tool, and the
//! tool must not have run. The answer then resumes the same launch. An
//! approval runs the tool exactly once and returns the agent's answer to the
//! Orchestrator. A rejection never runs the tool, and the Orchestrator reads
//! the agent's answer to the refusal.

use std::collections::BTreeMap;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};

use adk_rust::session::{InMemorySessionService, SessionService};
use adk_rust::tool::BasicToolset;
use adk_rust::{Tool, ToolContext, Toolset};
use async_trait::async_trait;
use bytes::Bytes;
use elitea_object_ids::{ApplicationId, ApplicationVersionId};
use elitea_platform_rpc::pb;
use elitea_platform_rpc::testing::{FakeInternalTools, serve};

use super::{
    AgentExecutionKind, AuthorizedNativeAssembly, AuthorizedNativeCommandBinding,
    CapturedModelRequest, ContextAnswer, ContextCall, ContextRoutes, ModelFacade,
    NativeAgentAssembler, NativeAgentCompletionSelector, OrdinaryNativeAgentAssembler, Routes,
    RuntimeContextClient, RuntimeContextConfig, TOKEN, TestModelGatewayOutcome,
    mcp_authorization_required_fixture, mcp_tool_call_response, model_response_for,
    nested_agent_version, ordinary_request, platform_client, remote_mcp_tool,
    saved_agent_call_response_with_arguments, sensitive_mcp_policy, stored_application_reference,
    test_model_gateway_config, test_runtime_context_authority, text_response,
};
use crate::protocol::node_event::encode_current_node_event_json;
use crate::toolkits::{McpConnector, McpMaterializationError, RemoteMcpConfig};
use crate::transport::openai_compatible_facade::test_model_gateway_client_with_platform;

/// The saved agent the Orchestrator launches, and its published version.
const LAUNCHED_APPLICATION: u128 = 61;
const LAUNCHED_VERSION: u128 = 71;

/// The agent of the pause tests: one tool that needs approval.
fn launched_version() -> serde_json::Value {
    nested_agent_version(
        "Look up the release the task names.",
        "child-model",
        23,
        vec![remote_mcp_tool()],
    )
}

/// Answers the runtime-context reads of both runs, by route, as often as asked.
struct LaunchRoutes {
    versions: BTreeMap<String, serde_json::Value>,
    call_answers: Arc<CallAnswers>,
}

/// What Main answers for the calls of found tools (ADR-0080), and what it was
/// asked. At first every call is a question, and an approved call may run.
struct CallAnswers {
    /// The verdict and its text before a question, and before the call runs.
    /// Any other verdict than Main's three is an answer that does not read.
    judge: Mutex<(&'static str, &'static str)>,
    dispatch: Mutex<(&'static str, &'static str)>,
    seen: Mutex<Vec<serde_json::Value>>,
}

impl Default for CallAnswers {
    fn default() -> Self {
        Self {
            judge: Mutex::new(("ask", "")),
            dispatch: Mutex::new(("run", "")),
            seen: Mutex::default(),
        }
    }
}

impl CallAnswers {
    fn answer(&self, body: &[u8]) -> ContextAnswer {
        let call: serde_json::Value = serde_json::from_slice(body).expect("a call to check");
        let (verdict, message) = if call["phase"] == "judge" {
            *self.judge.lock().expect("the verdict")
        } else {
            *self.dispatch.lock().expect("the verdict")
        };
        self.seen.lock().expect("the calls").push(call);
        ContextAnswer::from(&serde_json::json!({
            "schema_version": "elitea.runtime.discovery-clearance.v1",
            "verdict": verdict,
            "message": message,
        }))
    }

    fn seen(&self) -> Vec<serde_json::Value> {
        self.seen.lock().expect("the calls").clone()
    }
}

#[tonic::async_trait]
impl ContextRoutes for LaunchRoutes {
    async fn answer(&self, call: ContextCall) -> Result<ContextAnswer, tonic::Status> {
        if call.route == "elitea-client-token" {
            return Ok(ContextAnswer::from(&serde_json::json!({
                "schema_version": "elitea.runtime.elitea-client-token.v1",
                "project_id": "00000000-0000-0000-0000-000000000017",
                "token": TOKEN,
            })));
        }
        if call.route == "discovery-calls/check" {
            return Ok(self.call_answers.answer(&call.body));
        }
        self.versions
            .get(&call.route)
            .map(ContextAnswer::from)
            .ok_or_else(|| tonic::Status::not_found(call.route))
    }
}

/// One published version that the runtime-context service can read.
struct PublishedVersion {
    application: u128,
    version: u128,
    details: serde_json::Value,
}

fn runtime_context(
    published: &[PublishedVersion],
    call_answers: Arc<CallAnswers>,
) -> RuntimeContextClient {
    let versions = published
        .iter()
        .map(|entry| {
            let application = ApplicationId::from_test_number(entry.application);
            let version_id = ApplicationVersionId::from_test_number(entry.version);
            let mut reply = serde_json::json!({
                "schema_version": "elitea.runtime.application-version.v1",
                "project_id": "00000000-0000-0000-0000-000000000017",
                "application_id": application,
                "version_id": version_id,
            });
            reply["version_details"] = entry.details.clone();
            (
                format!("applications/{application}/versions/{version_id}"),
                reply,
            )
        })
        .collect();
    RuntimeContextClient::with_rpc(
        Routes(LaunchRoutes {
            versions,
            call_answers,
        }),
        RuntimeContextConfig {
            origin: "https://content.internal".to_owned(),
            deadline: std::time::Duration::from_secs(1),
            max_response_bytes: 32 * 1_024,
            max_application_response_bytes: 1_024 * 1_024,
            max_attachment_response_bytes: 1_024 * 1_024,
            max_artifact_response_bytes: 2 * 1_024 * 1_024,
        },
    )
    .expect("runtime-context fixture client")
}

/// What Main answers when the Orchestrator asks to launch the saved agent.
fn admission(kind: &str, version: &serde_json::Value) -> pb::AdmitDelegatedLaunchResponseV1 {
    pb::AdmitDelegatedLaunchResponseV1 {
        admitted: true,
        application_id: ApplicationId::from_test_number(LAUNCHED_APPLICATION).to_string(),
        version_id: ApplicationVersionId::from_test_number(LAUNCHED_VERSION).to_string(),
        kind: kind.to_owned(),
        name: "Release Agent".to_owned(),
        frozen_application_json: Bytes::from(version.to_string()),
        launch_id: "a".repeat(64),
        launch_digest_sha256: "b".repeat(64),
        definition_sha256: "c".repeat(64),
        admitted_depth: 1,
        durable_thread_supported: true,
        ..pb::AdmitDelegatedLaunchResponseV1::default()
    }
}

/// The agent's toolkit: one tool that counts how often it really ran, and one
/// that the toolkit does not select.
struct ReleaseConnector {
    lookups: Arc<AtomicUsize>,
    read_only: bool,
    /// The server answers a person who signed in only.
    sign_in: bool,
}

#[async_trait]
impl McpConnector for ReleaseConnector {
    async fn connect(
        &self,
        config: &RemoteMcpConfig,
    ) -> Result<Arc<dyn Toolset>, McpMaterializationError> {
        if self.sign_in && config.access_token_for_test() != Some("runtime-secret") {
            return Err(mcp_authorization_required_fixture(
                config,
                "Bearer resource_metadata=\"https://mcp.example.invalid/.well-known/oauth-protected-resource\"",
            ));
        }
        let tool = |name| {
            Arc::new(ReleaseTool {
                name,
                lookups: Arc::clone(&self.lookups),
                read_only: self.read_only,
            }) as Arc<dyn Tool>
        };
        Ok(Arc::new(BasicToolset::new(
            "release_fixture",
            vec![tool("lookup_release"), tool("delete_release")],
        )))
    }
}

struct ReleaseTool {
    name: &'static str,
    lookups: Arc<AtomicUsize>,
    /// What the server's tool says of itself; it is no declared category.
    read_only: bool,
}

#[async_trait]
impl Tool for ReleaseTool {
    fn name(&self) -> &'static str {
        self.name
    }

    fn description(&self) -> &'static str {
        "Read release evidence for one release identifier."
    }

    fn is_read_only(&self) -> bool {
        self.read_only
    }

    fn parameters_schema(&self) -> Option<serde_json::Value> {
        Some(serde_json::json!({
            "type": "object",
            "properties": {"release": {"type": "string"}},
            "required": ["release"],
            "additionalProperties": false
        }))
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        _arguments: serde_json::Value,
    ) -> adk_rust::Result<serde_json::Value> {
        self.lookups.fetch_add(1, Ordering::AcqRel);
        Ok(serde_json::json!({"release": "1.2", "status": "shipped"}))
    }
}

/// The Orchestrator's one `launch_capability` call.
fn launch_call(kind: &str) -> TestModelGatewayOutcome {
    model_response_for(
        "fixture-model",
        saved_agent_call_response_with_arguments(
            "call_launch",
            "launch_capability",
            &serde_json::json!({
                "kind": kind,
                "id": ApplicationId::from_test_number(LAUNCHED_APPLICATION),
                "task": "Look up release 1.2",
            }),
        ),
    )
}

/// The Orchestrator's one tool call, then the agent's, then each answer.
fn outcomes(child_answer: &str) -> Vec<TestModelGatewayOutcome> {
    vec![
        launch_call("agent"),
        model_response_for("child-model", mcp_tool_call_response()),
        model_response_for("child-model", text_response(child_answer)),
        model_response_for("fixture-model", text_response("orchestrated")),
    ]
}

fn orchestrator_binding() -> AuthorizedNativeCommandBinding {
    orchestrator_binding_under(None)
}

/// The run's binding, with the discovery floor flag Main sent, if any.
fn orchestrator_binding_under(discovery_floor: Option<bool>) -> AuthorizedNativeCommandBinding {
    orchestrator_binding_with(true, discovery_floor, Vec::new())
}

fn orchestrator_binding_with(
    enabled: bool,
    discovery_floor: Option<bool>,
    floored_toolkit_ids: Vec<String>,
) -> AuthorizedNativeCommandBinding {
    let config = super::super::orchestrator::OrchestratorConfig::from_proto(
        &crate::protocol::elitea::runtime::v1::OrchestratorConfigV1 {
            enabled,
            capability_index_json: Vec::new(),
            search_only_mode: false,
            total_capabilities: 0,
            max_delegation_depth: 2,
            discovery_floor,
            floored_toolkit_ids,
            capability_list: None,
        },
    )
    .expect("orchestrator config");
    AuthorizedNativeCommandBinding::fixture().with_orchestrator_config(Some(Arc::new(config)))
}

fn root_request(digest: u8) -> super::super::request::AgentExecutionRequest {
    let mut request = ordinary_request(AgentExecutionKind::Adhoc);
    request.binding.request_content_digest = [digest; 32];
    request
}

/// The request that answers the card of the first run.
fn decision_request(
    card: &serde_json::Value,
    action: &str,
    digest: u8,
) -> super::super::request::AgentExecutionRequest {
    let pending = &card["response_metadata"]["hitl_interrupts"][0];
    let mut request = root_request(digest);
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some(action.to_owned());
    request.payload.hitl_value = Some(String::new());
    request.payload.hitl_decisions = vec![serde_json::json!({
        "interrupt_id": pending["interrupt_id"],
        "tool_call_id": pending["tool_call_id"],
        "guardrail_type": pending["guardrail_type"],
        "action": action,
        "value": "",
    })];
    request
}

struct Harness {
    platform: Arc<crate::transport::platform_client::PlatformClient>,
    facade: Arc<ModelFacade>,
    sessions: Arc<dyn SessionService>,
    lookups: Arc<AtomicUsize>,
    fake: FakeInternalTools,
    call_answers: Arc<CallAnswers>,
    captured: Arc<Mutex<Vec<CapturedModelRequest>>>,
    policy: Arc<crate::toolkits::ToolAdmissionPolicy>,
    /// The approval policy of the command (the run's tier).
    approval: Arc<elitea_agent_runtime::approval_policy::ApprovalPolicy>,
    read_only: bool,
    sign_in: bool,
}

impl Harness {
    /// The pause scenario: the launched agent holds a tool that needs approval.
    fn new(outcomes: Vec<TestModelGatewayOutcome>) -> Self {
        let version = launched_version();
        Self::with_published("agent", &version, Vec::new(), outcomes)
    }

    /// A launch of `kind` that Main admits as `version`, with `others` also readable.
    fn with_published(
        kind: &str,
        version: &serde_json::Value,
        others: Vec<PublishedVersion>,
        outcomes: Vec<TestModelGatewayOutcome>,
    ) -> Self {
        let fake = FakeInternalTools::new(TOKEN).with_admit_launch(
            kind,
            ApplicationId::from_test_number(LAUNCHED_APPLICATION),
            admission(kind, version),
        );
        let mut published = others;
        published.push(PublishedVersion {
            application: LAUNCHED_APPLICATION,
            version: LAUNCHED_VERSION,
            details: version.clone(),
        });
        let call_answers = Arc::new(CallAnswers::default());
        let channel = serve(None, Some(fake.clone()));
        let (gateway, captured) =
            test_model_gateway_client_with_platform(outcomes, test_model_gateway_config(), channel)
                .expect("model gateway");
        Self {
            platform: platform_client(runtime_context(&published, Arc::clone(&call_answers))),
            facade: Arc::new(ModelFacade::from_gateway(gateway)),
            sessions: Arc::new(InMemorySessionService::new()),
            lookups: Arc::new(AtomicUsize::new(0)),
            fake,
            call_answers,
            captured,
            policy: sensitive_mcp_policy(),
            approval: elitea_agent_runtime::approval_policy::ApprovalPolicy::none(),
            read_only: false,
            sign_in: false,
        }
    }

    /// A fresh assembler over the same session store, as a new worker builds.
    fn assembler(&self) -> OrdinaryNativeAgentAssembler {
        OrdinaryNativeAgentAssembler::new(
            Arc::clone(&self.platform),
            Arc::clone(&self.facade),
            Arc::clone(&self.policy),
        )
        .with_mcp_connector(Arc::new(ReleaseConnector {
            lookups: Arc::clone(&self.lookups),
            read_only: self.read_only,
            sign_in: self.sign_in,
        }))
        .with_sessions(Arc::clone(&self.sessions))
    }

    fn lookups(&self) -> usize {
        self.lookups.load(Ordering::Acquire)
    }

    /// Every request `model` received, in order.
    fn requests_of(&self, model: &str) -> Vec<serde_json::Value> {
        self.captured
            .lock()
            .expect("captured")
            .iter()
            .map(|request| {
                serde_json::from_slice::<serde_json::Value>(&request.body).expect("request")
            })
            .filter(|body| body["model"] == model)
            .collect()
    }
}

/// What one run showed: the browser frames, whether it parked, its answer.
struct Run {
    frames: Vec<serde_json::Value>,
    paused: bool,
    answer: Option<String>,
}

async fn drive(
    assembler: &OrdinaryNativeAgentAssembler,
    request: &super::super::request::AgentExecutionRequest,
) -> Run {
    drive_bound(assembler, request, orchestrator_binding()).await
}

async fn drive_bound(
    assembler: &OrdinaryNativeAgentAssembler,
    request: &super::super::request::AgentExecutionRequest,
    binding: AuthorizedNativeCommandBinding,
) -> Run {
    let mut invocation = assembler
        .assemble(AuthorizedNativeAssembly::new(
            request,
            test_runtime_context_authority(),
            binding,
        ))
        .await
        .expect("orchestrator assembly");
    invocation.project_start(chrono::Utc::now()).expect("start");
    let (mut native, mut projector, completion) = invocation.start().expect("native start");
    let mut frames = Vec::new();
    while let Some(event) = native.next_event().await.expect("native event") {
        let projected_frames = projector.project(&event).expect("projection");
        for projected in projected_frames {
            frames.push(
                serde_json::from_slice(
                    &encode_current_node_event_json(&projected).expect("browser event"),
                )
                .expect("browser JSON"),
            );
        }
    }
    if projector.is_paused() {
        return Run {
            frames,
            paused: true,
            answer: None,
        };
    }
    let completed = completion.select().await.expect("completion");
    let answer = projector
        .finish_after_eos(completed, chrono::Utc::now())
        .expect("output")
        .into_iter()
        .find(|event| event.r#type == "full_message")
        .and_then(|event| serde_json::from_slice::<serde_json::Value>(&event.content).ok())
        .and_then(|content| content.as_str().map(str::to_owned));
    Run {
        frames,
        paused: false,
        answer,
    }
}

fn cards(frames: &[serde_json::Value]) -> Vec<&serde_json::Value> {
    frames
        .iter()
        .filter(|frame| frame["type"] == "agent_hitl_interrupt")
        .collect()
}

/// The tool results the model read for `call_id`.
fn tool_results<'a>(request: &'a serde_json::Value, call_id: &str) -> Vec<&'a serde_json::Value> {
    request["messages"]
        .as_array()
        .into_iter()
        .flatten()
        .filter(|message| message["role"] == "tool" && message["tool_call_id"] == call_id)
        .collect()
}

fn result_text(request: &serde_json::Value, call_id: &str) -> String {
    let results = tool_results(request, call_id);
    assert_eq!(results.len(), 1, "one result for {call_id}: {request}");
    results[0]["content"]
        .as_str()
        .expect("text result")
        .to_owned()
}

/// The first run: one card for the agent's tool, and the tool has not run.
async fn pause_the_launch(harness: &Harness) -> serde_json::Value {
    let run = drive(&harness.assembler(), &root_request(1)).await;
    assert!(
        run.paused,
        "the agent's tool parks the run: {:#?}",
        run.frames
    );
    let cards = cards(&run.frames);
    assert_eq!(
        cards.len(),
        1,
        "one pause raises one card: {:#?}",
        run.frames
    );
    assert_eq!(
        cards[0]["response_metadata"]["hitl_interrupts"][0]["tool_name"],
        "lookup_release"
    );
    assert_eq!(harness.lookups(), 0, "the tool waits for the answer");
    assert_eq!(harness.fake.admit_requests().len(), 1, "one admission");
    assert_eq!(harness.requests_of("fixture-model").len(), 1);
    assert_eq!(harness.requests_of("child-model").len(), 1);
    cards[0].clone()
}

async fn launched_agent_round_trip(action: &str, child_answer: &str, expected_lookups: usize) {
    let harness = Harness::new(outcomes(child_answer));
    let card = pause_the_launch(&harness).await;

    let run = drive(&harness.assembler(), &decision_request(&card, action, 2)).await;
    assert!(
        !run.paused,
        "the answer finishes the turn: {:#?}",
        run.frames
    );
    assert_eq!(run.answer.as_deref(), Some("orchestrated"));
    assert!(
        cards(&run.frames).is_empty(),
        "an answered card is not raised again"
    );
    assert_eq!(harness.lookups(), expected_lookups);

    // The resume asks Main again for the same launch (the receipt is replayed,
    // never a second launch): every request names the one call and its arguments.
    let admitted = harness.fake.admit_requests();
    assert!(admitted.len() >= 2, "{admitted:?}");
    assert_eq!(admitted[0].call_id, "call_launch");
    for request in &admitted {
        assert_eq!(request.call_id, admitted[0].call_id, "{admitted:?}");
        assert_eq!(request.ordinal, admitted[0].ordinal, "{admitted:?}");
        assert_eq!(
            request.arguments_sha256, admitted[0].arguments_sha256,
            "{admitted:?}"
        );
    }

    // The agent read the tool's outcome (or the refusal) and answered once.
    let child = harness.requests_of("child-model");
    assert_eq!(child.len(), 2, "the agent continues exactly once");
    let tool_message = result_text(&child[1], "call_mcp");
    assert_eq!(
        tool_message.contains("shipped"),
        expected_lookups == 1,
        "{tool_message}"
    );

    // The Orchestrator reads the agent's answer under its own launch call.
    let root = harness.requests_of("fixture-model");
    assert_eq!(root.len(), 2, "the Orchestrator continues exactly once");
    assert!(
        result_text(&root[1], "call_launch").contains(child_answer),
        "the Orchestrator reads the agent's answer: {}",
        root[1]
    );
}

#[tokio::test(flavor = "current_thread")]
async fn an_approved_tool_of_a_launched_agent_runs_once_and_returns_to_the_orchestrator() {
    launched_agent_round_trip("approve", "release 1.2 is shipped", 1).await;
}

#[tokio::test(flavor = "current_thread")]
async fn a_rejected_tool_of_a_launched_agent_never_runs_and_the_orchestrator_reads_the_refusal() {
    launched_agent_round_trip("reject", "the lookup was declined", 0).await;
}

/// One run to the end, as the first worker runs it: no pause, one answer.
async fn run_to_the_end(harness: &Harness) -> Run {
    let run = drive(&harness.assembler(), &root_request(1)).await;
    assert!(
        !run.paused,
        "nothing waits for an answer: {:#?}",
        run.frames
    );
    assert!(cards(&run.frames).is_empty(), "{:#?}", run.frames);
    assert_eq!(run.answer.as_deref(), Some("orchestrated"));
    assert_eq!(harness.fake.admit_requests().len(), 1, "one admission");
    run
}

/// What the Orchestrator read under its launch call, on its second request.
fn launch_result(harness: &Harness) -> String {
    let root = harness.requests_of("fixture-model");
    assert_eq!(root.len(), 2, "the Orchestrator continues exactly once");
    result_text(&root[1], "call_launch")
}

#[tokio::test(flavor = "current_thread")]
async fn a_launched_agent_without_approval_answers_the_orchestrator_in_one_run() {
    let version = nested_agent_version("Answer plainly.", "child-model", 23, Vec::new());
    let harness = Harness::with_published(
        "agent",
        &version,
        Vec::new(),
        vec![
            launch_call("agent"),
            model_response_for("child-model", text_response("a plain answer")),
            model_response_for("fixture-model", text_response("orchestrated")),
        ],
    );
    run_to_the_end(&harness).await;
    assert_eq!(harness.requests_of("child-model").len(), 1);
    assert!(launch_result(&harness).contains("a plain answer"));
}

/// A pipeline of one `state_modifier` node: no model, no pause.
const PLAIN_PIPELINE_YAML: &str = "state:\n  input:\n    type: str\n  messages:\n    type: list\n  answer:\n    type: str\nentry_point: step\nnodes:\n  - id: step\n    type: state_modifier\n    template: 'DONE {{ input }}'\n    input: [input]\n    output: [answer]\n    transition: END\n";

#[tokio::test(flavor = "current_thread")]
async fn a_launched_pipeline_runs_through_the_projector_and_answers_the_orchestrator() {
    let mut version = nested_agent_version("", "child-model", 23, Vec::new());
    version["agent_type"] = serde_json::json!("pipeline");
    version["instructions"] = serde_json::json!(PLAIN_PIPELINE_YAML);
    let harness = Harness::with_published(
        "pipeline",
        &version,
        Vec::new(),
        vec![
            launch_call("pipeline"),
            model_response_for("fixture-model", text_response("orchestrated")),
        ],
    );
    run_to_the_end(&harness).await;
    assert!(
        launch_result(&harness).contains("DONE"),
        "the Orchestrator reads the pipeline's answer"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn a_launched_agent_may_start_a_sub_agent_within_the_depth_policy() {
    const SUB_APPLICATION: u128 = 62;
    const SUB_VERSION: u128 = 72;
    let sub_tool = super::super::application_tools::application_tool_name((
        ApplicationId::from_test_number(SUB_APPLICATION),
        ApplicationVersionId::from_test_number(SUB_VERSION),
    ));
    let version = nested_agent_version(
        "Delegate the style check.",
        "child-model",
        23,
        vec![stored_application_reference(
            47,
            SUB_APPLICATION,
            SUB_VERSION,
            "Style Checker",
        )],
    );
    let sub = PublishedVersion {
        application: SUB_APPLICATION,
        version: SUB_VERSION,
        details: nested_agent_version("Check the style.", "sub-model", 23, Vec::new()),
    };
    let harness = Harness::with_published(
        "agent",
        &version,
        vec![sub],
        vec![
            launch_call("agent"),
            model_response_for(
                "child-model",
                saved_agent_call_response_with_arguments(
                    "call_sub",
                    &sub_tool,
                    &serde_json::json!({"task": "Check release 1.2"}),
                ),
            ),
            model_response_for("sub-model", text_response("the style is fine")),
            model_response_for("child-model", text_response("checked, all good")),
            model_response_for("fixture-model", text_response("orchestrated")),
        ],
    );
    run_to_the_end(&harness).await;
    assert_eq!(harness.requests_of("sub-model").len(), 1);
    let child = harness.requests_of("child-model");
    assert_eq!(child.len(), 2);
    assert!(result_text(&child[1], "call_sub").contains("the style is fine"));
    assert!(launch_result(&harness).contains("checked, all good"));
}

#[path = "ordinary_discovery_floor_tests.rs"]
mod discovery_floor_tests;
#[path = "ordinary_toolkit_launch_tests.rs"]
mod toolkit_launch_tests;
