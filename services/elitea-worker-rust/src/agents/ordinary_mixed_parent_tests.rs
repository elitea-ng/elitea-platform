//! ADR-0045 A1.6, C0 (#4112): a nested agent can pause under a parent that
//! also has its own toolkits and internal tools.
//!
//! The fixture is the factory team's shape: a Lead with a GitHub toolkit (an
//! MCP toolkit named `github` here, with a mocked client that counts its
//! calls), `planner` and `ask_user`, and three nested agents: a Coder and a
//! Docs Writer that hold `planner`, and a Reviewer that holds `ask_user`.

use std::collections::BTreeMap;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};

use adk_rust::session::{InMemorySessionService, SessionService};
use adk_rust::tool::BasicToolset;
use adk_rust::{Tool, ToolContext, Toolset};
use async_trait::async_trait;
use bytes::Bytes;
use elitea_object_ids::{ApplicationId, ApplicationVersionId};
use http::Response;
use http_body_util::Full;
use tonic::body::Body;

use super::{
    AgentExecutionKind, AuthorizedNativeAssembly, AuthorizedNativeCommandBinding, ContextAnswer,
    ContextCall, ContextRoutes, ModelFacade, NativeAgentAssembler, NativeAgentCompletionSelector,
    OrdinaryNativeAgentAssembler, Routes, RuntimeContextClient, RuntimeContextConfig, TOKEN,
    TestModelGatewayOutcome, ask_user_tool_call_response, drain_nested_pause, empty_tool_policy,
    model_response_for, nested_agent_version, ordinary_request, platform_client,
    stored_application_reference, test_model_gateway_client, test_model_gateway_config,
    test_model_gateway_response, test_runtime_context_authority, text_response,
};
use crate::protocol::node_event::encode_current_node_event_json;
use crate::toolkits::{McpConnector, McpMaterializationError, RemoteMcpConfig};

const CODER: &str = "elitea_agent_b8da75fd4ad41254fab02070";
const REVIEWER: &str = "elitea_agent_2fff8df93d84de7cd81251b2";
const DOCS_WRITER: &str = "elitea_agent_9ab319ba14f3ad33742e9bd7";

/// Answers runtime-context reads by route, any number of times: the token and
/// the three nested agents' versions.
struct FactoryRoutes {
    versions: BTreeMap<String, serde_json::Value>,
}

#[tonic::async_trait]
impl ContextRoutes for FactoryRoutes {
    async fn answer(&self, call: ContextCall) -> Result<ContextAnswer, tonic::Status> {
        if call.route == "elitea-client-token" {
            return Ok(ContextAnswer::from(&serde_json::json!({
                "schema_version": "elitea.runtime.elitea-client-token.v1",
                "project_id": "00000000-0000-0000-0000-000000000017",
                "token": TOKEN,
            })));
        }
        self.versions
            .get(&call.route)
            .map(ContextAnswer::from)
            .ok_or_else(|| tonic::Status::not_found(call.route))
    }
}

fn version_route(application_number: u128, version_number: u128) -> String {
    format!(
        "applications/{}/versions/{}",
        ApplicationId::from_test_number(application_number),
        ApplicationVersionId::from_test_number(version_number)
    )
}

fn version_reply(
    application_number: u128,
    version_number: u128,
    details: serde_json::Value,
) -> serde_json::Value {
    let mut reply = serde_json::json!({
        "schema_version": "elitea.runtime.application-version.v1",
        "project_id": "00000000-0000-0000-0000-000000000017",
        "application_id": ApplicationId::from_test_number(application_number),
        "version_id": ApplicationVersionId::from_test_number(version_number),
    });
    reply["version_details"] = details;
    reply
}

fn member(instructions: &str, model: &str, internal_tools: &[&str]) -> serde_json::Value {
    let mut version = nested_agent_version(instructions, model, 23, vec![]);
    version["meta"] = serde_json::json!({ "internal_tools": internal_tools });
    version
}

fn factory_runtime_context() -> RuntimeContextClient {
    let versions = BTreeMap::from([
        (
            version_route(31, 41),
            version_reply(
                31,
                41,
                member("Write the code.", "coder-model", &["planner"]),
            ),
        ),
        (
            version_route(32, 42),
            version_reply(
                32,
                42,
                member("Review the change.", "reviewer-model", &["ask_user"]),
            ),
        ),
        (
            version_route(33, 43),
            version_reply(33, 43, {
                // The Docs Writer delegates once more, to a Style Checker.
                let mut docs = member("Write the docs.", "docs-model", &["planner"]);
                docs["tools"] =
                    serde_json::json!([stored_application_reference(47, 34, 44, "Style Checker")]);
                docs
            }),
        ),
        (
            version_route(34, 44),
            version_reply(
                34,
                44,
                member("Check the style.", "style-model", &["planner"]),
            ),
        ),
    ]);
    RuntimeContextClient::with_rpc(
        Routes(FactoryRoutes { versions }),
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

fn github_toolkit() -> serde_json::Value {
    serde_json::json!({
        "id": "00000000-0000-0000-0000-000000000092",
        "type": "mcp",
        "toolkit_name": "github",
        "settings": {
            "url": "https://mcp.example.invalid/v1/mcp",
            "headers": null,
            "client_id": null,
            "client_secret": null,
            "scopes": null,
            "timeout": 30,
            "selected_tools": ["get_pull_request", "create_pull_request"],
            "enable_caching": true,
            "cache_ttl": 300,
            "ssl_verify": true
        }
    })
}

/// The Lead: its own GitHub toolkit, `planner` and `ask_user`, and the
/// three nested agents.
fn lead_request(digest: u8) -> super::super::request::AgentExecutionRequest {
    let mut request = ordinary_request(AgentExecutionKind::Application);
    request.binding.request_content_digest = [digest; 32];
    request.payload.internal_tools = vec!["planner".to_owned(), "ask_user".to_owned()];
    request
        .payload
        .application
        .get_mut("version_details")
        .and_then(serde_json::Value::as_object_mut)
        .expect("application version")
        .insert(
            "tools".to_owned(),
            serde_json::json!([
                github_toolkit(),
                stored_application_reference(44, 31, 41, "Coder"),
                stored_application_reference(45, 32, 42, "Reviewer"),
                stored_application_reference(46, 33, 43, "Docs Writer"),
            ]),
        );
    request
}

fn answer_request(
    card: &serde_json::Value,
    digest: u8,
) -> super::super::request::AgentExecutionRequest {
    let answer = serde_json::json!({"q1": "Olivia Lovelace"}).to_string();
    decision_request(card, "answer", &answer, digest)
}

fn decision_request(
    card: &serde_json::Value,
    action: &str,
    value: &str,
    digest: u8,
) -> super::super::request::AgentExecutionRequest {
    let pending = &card["response_metadata"]["hitl_interrupts"][0];
    let mut request = lead_request(digest);
    request.payload.should_continue = true;
    request.payload.hitl_resume = true;
    request.payload.hitl_action = Some(action.to_owned());
    request.payload.hitl_value = Some(value.to_owned());
    request.payload.hitl_decisions = vec![serde_json::json!({
        "interrupt_id": pending["interrupt_id"], "tool_call_id": pending["tool_call_id"],
        "guardrail_type": pending["guardrail_type"], "action": action, "value": value,
    })];
    request
}

/// The GitHub write tool on the sensitive action tools list.
fn sensitive_write_policy() -> Arc<crate::toolkits::ToolAdmissionPolicy> {
    let runtime = serde_json::json!({
        "toolkit_security": {
            "sensitive_tools": {"mcp": ["create_pull_request"]},
            "sensitive_action_company_name": "Example Org"
        }
    });
    Arc::new(
        crate::toolkits::ToolAdmissionPolicy::from_runtime_config(
            runtime.as_object().expect("runtime policy object"),
        )
        .expect("sensitive write policy"),
    )
}

/// One Lead model turn that calls several tools, in this order.
fn calls_response(calls: &[(&str, &str, serde_json::Value)]) -> Response<Body> {
    let calls: Vec<_> = calls
        .iter()
        .enumerate()
        .map(|(index, (id, name, arguments))| {
            serde_json::json!({
                "index": index,
                "id": id,
                "type": "function",
                "function": {"name": name, "arguments": arguments.to_string()}
            })
        })
        .collect();
    let frame =
        serde_json::json!({"choices":[{"delta":{"tool_calls":calls},"finish_reason":null}]});
    let raw = format!(
        "data: {frame}\n\ndata: {{\"choices\":[{{\"delta\":{{}},\"finish_reason\":\"tool_calls\"}}]}}\n\ndata: [DONE]\n\n"
    );
    test_model_gateway_response(Body::new(Full::<Bytes>::from(raw)))
}

/// The paused turn: a read before the Reviewer, the Reviewer (who asks the
/// person), and a write after it.
fn lead_turn() -> Response<Body> {
    calls_response(&[
        (
            "call_read",
            "get_pull_request",
            serde_json::json!({"number": 7}),
        ),
        (
            "call_review",
            REVIEWER,
            serde_json::json!({"task": "Review pull request 7"}),
        ),
        (
            "call_write",
            "create_pull_request",
            serde_json::json!({"title": "Docs"}),
        ),
    ])
}

/// How the mocked GitHub client's write behaves.
#[derive(Clone, Copy)]
enum Write {
    Completes,
    /// The worker stops inside it: it never returns.
    Stalls,
}

struct GithubFixture {
    reads: Arc<AtomicUsize>,
    writes: Arc<AtomicUsize>,
    write: Write,
    write_started: Arc<tokio::sync::Notify>,
}

#[async_trait]
impl McpConnector for GithubFixture {
    async fn connect(
        &self,
        _config: &RemoteMcpConfig,
    ) -> Result<Arc<dyn Toolset>, McpMaterializationError> {
        Ok(Arc::new(BasicToolset::new(
            "github_fixture",
            vec![
                Arc::new(GithubTool {
                    name: "get_pull_request",
                    calls: Arc::clone(&self.reads),
                    write: None,
                    started: Arc::clone(&self.write_started),
                }) as Arc<dyn Tool>,
                Arc::new(GithubTool {
                    name: "create_pull_request",
                    calls: Arc::clone(&self.writes),
                    write: Some(self.write),
                    started: Arc::clone(&self.write_started),
                }),
            ],
        )))
    }
}

struct GithubTool {
    name: &'static str,
    calls: Arc<AtomicUsize>,
    write: Option<Write>,
    started: Arc<tokio::sync::Notify>,
}

#[async_trait]
impl Tool for GithubTool {
    fn name(&self) -> &'static str {
        self.name
    }

    fn description(&self) -> &'static str {
        "A GitHub pull request operation."
    }

    fn parameters_schema(&self) -> Option<serde_json::Value> {
        Some(serde_json::json!({"type": "object", "properties": {}, "additionalProperties": true}))
    }

    async fn execute(
        &self,
        _context: Arc<dyn ToolContext>,
        _arguments: serde_json::Value,
    ) -> adk_rust::Result<serde_json::Value> {
        self.calls.fetch_add(1, Ordering::AcqRel);
        match self.write {
            None => Ok(serde_json::json!({"number": 7, "state": "open"})),
            Some(Write::Completes) => Ok(serde_json::json!({"number": 8, "created": true})),
            Some(Write::Stalls) => {
                self.started.notify_one();
                std::future::pending().await
            }
        }
    }
}

/// The session store, with one test switch: while `hold_review_result` is set,
/// the Lead's own (root) result of the Reviewer call is not written, as when
/// the worker stops before that append lands. `review_result_stored` tells
/// when it was written.
struct GatedSessions {
    inner: Arc<dyn SessionService>,
    hold_review_result: AtomicBool,
    review_result_stored: AtomicBool,
}

impl GatedSessions {
    /// Whether `event` is the Lead's root result of the Reviewer call; `true`
    /// when it must not be written now.
    fn holds(&self, event: &adk_rust::Event) -> bool {
        let review_result = event.branch == super::super::events::APPLICATION_BRANCH_ROOT
            && event
                .tool_results()
                .iter()
                .any(|result| result.call_id == Some("call_review"));
        if !review_result {
            return false;
        }
        if self.hold_review_result.load(Ordering::Acquire) {
            return true;
        }
        self.review_result_stored.store(true, Ordering::Release);
        false
    }
}

#[async_trait]
impl SessionService for GatedSessions {
    async fn create(
        &self,
        req: adk_rust::session::CreateRequest,
    ) -> adk_rust::Result<Box<dyn adk_rust::session::Session>> {
        self.inner.create(req).await
    }

    async fn get(
        &self,
        req: adk_rust::session::GetRequest,
    ) -> adk_rust::Result<Box<dyn adk_rust::session::Session>> {
        self.inner.get(req).await
    }

    async fn list(
        &self,
        req: adk_rust::session::ListRequest,
    ) -> adk_rust::Result<Vec<Box<dyn adk_rust::session::Session>>> {
        self.inner.list(req).await
    }

    async fn delete(&self, req: adk_rust::session::DeleteRequest) -> adk_rust::Result<()> {
        self.inner.delete(req).await
    }

    async fn append_event(&self, session_id: &str, event: adk_rust::Event) -> adk_rust::Result<()> {
        if self.holds(&event) {
            // The stop lands before this append: it never completes.
            return std::future::pending().await;
        }
        self.inner.append_event(session_id, event).await
    }

    async fn append_event_for_identity(
        &self,
        req: adk_rust::session::AppendEventRequest,
    ) -> adk_rust::Result<()> {
        if self.holds(&req.event) {
            return std::future::pending().await;
        }
        self.inner.append_event_for_identity(req).await
    }
}

struct Harness {
    platform: Arc<crate::transport::platform_client::PlatformClient>,
    facade: Arc<ModelFacade>,
    sessions: Arc<GatedSessions>,
    reads: Arc<AtomicUsize>,
    writes: Arc<AtomicUsize>,
    write_started: Arc<tokio::sync::Notify>,
    captured: Arc<Mutex<Vec<crate::transport::openai_compatible_facade::CapturedModelRequest>>>,
}

impl Harness {
    fn new(outcomes: Vec<TestModelGatewayOutcome>) -> Self {
        let (gateway, captured) = test_model_gateway_client(outcomes, test_model_gateway_config())
            .expect("model gateway");
        Self {
            platform: platform_client(factory_runtime_context()),
            facade: Arc::new(ModelFacade::from_gateway(gateway)),
            sessions: Arc::new(GatedSessions {
                inner: Arc::new(InMemorySessionService::new()),
                hold_review_result: AtomicBool::new(false),
                review_result_stored: AtomicBool::new(false),
            }),
            reads: Arc::new(AtomicUsize::new(0)),
            writes: Arc::new(AtomicUsize::new(0)),
            write_started: Arc::new(tokio::sync::Notify::new()),
            captured,
        }
    }

    /// A fresh assembler over the same session store, as a new worker builds.
    fn assembler(&self, write: Write) -> OrdinaryNativeAgentAssembler {
        self.assembler_with(write, empty_tool_policy())
    }

    /// [`Self::assembler`] under a toolkit policy.
    fn assembler_with(
        &self,
        write: Write,
        policy: Arc<crate::toolkits::ToolAdmissionPolicy>,
    ) -> OrdinaryNativeAgentAssembler {
        OrdinaryNativeAgentAssembler::new(
            Arc::clone(&self.platform),
            Arc::clone(&self.facade),
            policy,
        )
        .with_mcp_connector(Arc::new(GithubFixture {
            reads: Arc::clone(&self.reads),
            writes: Arc::clone(&self.writes),
            write,
            write_started: Arc::clone(&self.write_started),
        }))
        .with_sessions(Arc::clone(&self.sessions) as Arc<dyn SessionService>)
    }

    fn reads(&self) -> usize {
        self.reads.load(Ordering::Acquire)
    }

    fn writes(&self) -> usize {
        self.writes.load(Ordering::Acquire)
    }

    /// The last request the Lead's model received.
    fn last_lead_request(&self) -> serde_json::Value {
        self.last_request_of("fixture-model")
    }

    /// The last request `model` received.
    fn last_request_of(&self, model: &str) -> serde_json::Value {
        let captured = self.captured.lock().expect("captured");
        captured
            .iter()
            .rev()
            .map(|request| {
                serde_json::from_slice::<serde_json::Value>(&request.body).expect("request")
            })
            .find(|body| body["model"] == model)
            .expect("a model request")
    }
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

async fn run_to_end(
    assembler: &OrdinaryNativeAgentAssembler,
    request: &super::super::request::AgentExecutionRequest,
) -> String {
    let invocation = assembler
        .assemble(AuthorizedNativeAssembly::new(
            request,
            test_runtime_context_authority(),
            AuthorizedNativeCommandBinding::fixture(),
        ))
        .await
        .unwrap_or_else(|error| {
            panic!(
                "the Lead assembles: {error} {:?}",
                error
                    .cause()
                    .map(elitea_agent_runtime::assembly_error::NativeAgentAssemblyCause::code)
            )
        });
    drive_to_end(invocation).await
}

type LeadInvocation = super::super::runtime::AssembledNativeAgentInvocation<
    super::super::session::OrdinaryAgentCompletion<
        crate::transport::model_facade::BoundModelFacade,
    >,
>;

async fn drive_to_end(mut invocation: LeadInvocation) -> String {
    invocation.project_start(chrono::Utc::now()).expect("start");
    let (mut native, mut projector, completion) = invocation.start().expect("native start");
    loop {
        let event = match native.next_event().await {
            Ok(Some(event)) => event,
            Ok(None) => break,
            Err(error) => panic!(
                "the run failed: {:?} {:?} {}",
                error.upstream_code(),
                error.failure_message(),
                error.diagnostic_detail()
            ),
        };
        projector.project(&event).expect("projected event");
    }
    assert!(!projector.is_paused());
    let completed = completion.select().await.expect("completion");
    projector
        .finish_after_eos(completed, chrono::Utc::now())
        .expect("output")
        .into_iter()
        .find(|event| event.r#type == "full_message")
        .and_then(|event| serde_json::from_slice::<serde_json::Value>(&event.content).ok())
        .and_then(|content| content.as_str().map(str::to_owned))
        .expect("full message")
}

/// Regression (#4112): a nested agent that holds only `planner` never made the
/// Lead "guarded", and a Lead with its own GitHub toolkit, `planner` and
/// `ask_user` beside three nested agents assembles and answers. The old code
/// refused every Lead turn before the model ran.
#[tokio::test(flavor = "current_thread")]
async fn the_factory_lead_with_its_own_toolkit_and_planner_members_assembles() {
    let harness = Harness::new(vec![
        model_response_for(
            "fixture-model",
            calls_response(&[("call_code", CODER, serde_json::json!({"task": "Write it"}))]),
        ),
        model_response_for("coder-model", text_response("code written")),
        model_response_for("fixture-model", text_response("lead done")),
    ]);
    let output = run_to_end(&harness.assembler(Write::Completes), &lead_request(1)).await;
    assert_eq!(output, "lead done");
    let lead = harness.last_lead_request();
    let tools = lead["tools"].as_array().expect("Lead tools");
    for name in [
        "get_pull_request",
        "create_pull_request",
        CODER,
        REVIEWER,
        DOCS_WRITER,
    ] {
        assert!(
            tools.iter().any(|tool| tool["function"]["name"] == name),
            "the Lead is offered {name}: {lead}"
        );
    }
}

/// The Reviewer's question parks the whole run under the mixed Lead; the
/// answer resumes the Reviewer, then the Lead, which reads the Reviewer's
/// answer. The Lead's read made before the pause is not repeated, and its
/// write held by the pause runs exactly once, after the Reviewer.
#[tokio::test(flavor = "current_thread")]
async fn a_nested_question_under_the_mixed_lead_parks_resumes_and_runs_each_call_once() {
    let harness = Harness::new(vec![
        model_response_for("fixture-model", lead_turn()),
        model_response_for("reviewer-model", ask_user_tool_call_response()),
        model_response_for(
            "reviewer-model",
            text_response("approved for Olivia Lovelace"),
        ),
        model_response_for("fixture-model", text_response("lead done")),
    ]);
    let cards = drain_nested_pause(&harness.assembler(Write::Completes), lead_request(1)).await;
    assert_eq!(cards.len(), 1, "one card parks the run: {cards:#?}");
    assert_eq!(cards[0]["type"], "agent_hitl_interrupt");
    assert_eq!(harness.reads(), 1, "the read before the pause ran");
    assert_eq!(harness.writes(), 0, "the write after the pause is held");

    // A new worker continues the answer.
    let output = run_to_end(
        &harness.assembler(Write::Completes),
        &answer_request(&cards[0], 2),
    )
    .await;
    assert_eq!(output, "lead done");
    assert_eq!(
        harness.reads(),
        1,
        "the read is served from the session, never repeated"
    );
    assert_eq!(harness.writes(), 1, "the held write ran exactly once");

    let lead = harness.last_lead_request();
    let review = tool_results(&lead, "call_review");
    assert_eq!(review.len(), 1, "{lead}");
    assert!(
        review[0]["content"]
            .as_str()
            .is_some_and(|text| text.contains("approved for Olivia Lovelace")),
        "the Lead reads the Reviewer's answer: {lead}"
    );
    assert_eq!(tool_results(&lead, "call_read").len(), 1, "{lead}");
    let write = tool_results(&lead, "call_write");
    assert_eq!(write.len(), 1, "{lead}");
    assert!(
        write[0]["content"]
            .as_str()
            .is_some_and(|text| text.contains("\"created\":true")),
        "the Lead reads the held write's own result: {lead}"
    );
}

/// When the Reviewer's result reaches the session in the stopped attempt.
#[derive(Clone, Copy)]
enum ReviewResult {
    /// The stop lands before the Lead's result of the Reviewer call is written.
    NotStored,
    /// It is written before the stop.
    Stored,
}

/// The worker stops inside the held write, after its `dispatched` record. The
/// replacement continues the same answer: the Reviewer is not run again (its
/// result is served from the journal, or read from the session when it got
/// there), the write is answered "may have started" and never called a second
/// time, and the Lead finishes its turn.
async fn a_held_write_that_may_have_started_is_never_repeated(review: ReviewResult) {
    let harness = Harness::new(vec![
        model_response_for("fixture-model", lead_turn()),
        model_response_for("reviewer-model", ask_user_tool_call_response()),
        model_response_for(
            "reviewer-model",
            text_response("approved for Olivia Lovelace"),
        ),
        model_response_for("fixture-model", text_response("lead after recovery")),
    ]);
    let cards = drain_nested_pause(&harness.assembler(Write::Stalls), lead_request(1)).await;
    assert_eq!(harness.writes(), 0);

    // The first continuation stops inside the held write.
    harness
        .sessions
        .hold_review_result
        .store(matches!(review, ReviewResult::NotStored), Ordering::Release);
    {
        let request = answer_request(&cards[0], 2);
        let assembler = harness.assembler(Write::Stalls);
        let mut invocation = assembler
            .assemble(AuthorizedNativeAssembly::new(
                &request,
                test_runtime_context_authority(),
                AuthorizedNativeCommandBinding::fixture(),
            ))
            .await
            .expect("the first continuation assembles");
        invocation.project_start(chrono::Utc::now()).expect("start");
        let (mut native, _projector, _completion) = invocation.start().expect("native start");
        let deadline = tokio::time::Instant::now() + std::time::Duration::from_secs(10);
        // Drive the run until the write started and, for `Stored`, the
        // Reviewer's result is in the session; then the worker stops.
        while harness.writes() == 0
            || (matches!(review, ReviewResult::Stored)
                && !harness
                    .sessions
                    .review_result_stored
                    .load(Ordering::Acquire))
        {
            assert!(
                tokio::time::Instant::now() < deadline,
                "the held write never started"
            );
            match tokio::time::timeout(std::time::Duration::from_millis(20), native.next_event())
                .await
            {
                Ok(Ok(Some(_)) | Err(_)) | Err(_) => {}
                Ok(Ok(None)) => panic!("the first continuation ended before its write"),
            }
        }
    }
    harness
        .sessions
        .hold_review_result
        .store(false, Ordering::Release);
    assert_eq!(harness.writes(), 1, "the held write was dispatched once");

    // The replacement continues the same answer, and the run goes on.
    let output = run_to_end(
        &harness.assembler(Write::Completes),
        &answer_request(&cards[0], 3),
    )
    .await;
    assert_eq!(output, "lead after recovery");
    assert_eq!(
        harness.writes(),
        1,
        "a write that may have started is never repeated"
    );
    assert_eq!(harness.reads(), 1, "the read is never repeated");
    let lead = harness.last_lead_request();
    let review_results = tool_results(&lead, "call_review");
    assert_eq!(review_results.len(), 1, "{lead}");
    assert!(
        review_results[0]["content"]
            .as_str()
            .is_some_and(|text| text.contains("approved for Olivia Lovelace")),
        "the Lead reads the Reviewer's answer once: {lead}"
    );
    let write = tool_results(&lead, "call_write");
    assert_eq!(write.len(), 1, "{lead}");
    assert!(
        write[0]["content"]
            .as_str()
            .is_some_and(|text| text.contains("may have started")),
        "the Lead reads that the write may have started: {lead}"
    );
}

#[tokio::test(flavor = "current_thread")]
async fn a_stop_inside_a_held_write_before_the_child_result_is_stored_continues() {
    a_held_write_that_may_have_started_is_never_repeated(ReviewResult::NotStored).await;
}

#[tokio::test(flavor = "current_thread")]
async fn a_stop_inside_a_held_write_after_the_child_result_is_stored_continues() {
    a_held_write_that_may_have_started_is_never_repeated(ReviewResult::Stored).await;
}

/// The Lead's own write is a sensitive action tool. Its turn asks for the
/// write's approval first (no call runs before every guarded call of the turn
/// is decided). After the approval the Reviewer pauses and holds the approved
/// write; after the answer the write runs once and is not asked for again.
#[tokio::test(flavor = "current_thread")]
async fn an_approved_write_held_by_a_nested_question_is_not_asked_again() {
    let harness = Harness::new(vec![
        model_response_for("fixture-model", lead_turn()),
        model_response_for("reviewer-model", ask_user_tool_call_response()),
        model_response_for(
            "reviewer-model",
            text_response("approved for Olivia Lovelace"),
        ),
        model_response_for("fixture-model", text_response("lead done")),
    ]);
    let policy = sensitive_write_policy;
    let approval = drain_nested_pause(
        &harness.assembler_with(Write::Completes, policy()),
        lead_request(1),
    )
    .await;
    assert_eq!(approval.len(), 1, "the write asks first: {approval:#?}");
    assert_eq!(harness.writes(), 0);

    let question = drain_nested_pause(
        &harness.assembler_with(Write::Completes, policy()),
        decision_request(&approval[0], "approve", "", 2),
    )
    .await;
    assert_eq!(question.len(), 1, "the Reviewer asks: {question:#?}");
    assert_eq!(
        harness.writes(),
        0,
        "the approved write is held by the question"
    );

    let output = run_to_end(
        &harness.assembler_with(Write::Completes, policy()),
        &answer_request(&question[0], 3),
    )
    .await;
    assert_eq!(output, "lead done", "no second approval card");
    assert_eq!(harness.writes(), 1, "the held write runs exactly once");
    assert_eq!(harness.reads(), 1);
}

/// A delegation past the depth limit is still refused (the same rule refuses
/// a fourth tier), and the refusal names the nested agent and the tool, never
/// the generic "Configuration type is not supported."
#[tokio::test(flavor = "current_thread")]
async fn a_delegation_past_the_depth_names_the_agent_and_the_tool() {
    const STYLE_CHECKER: &str = "elitea_agent_10222bf6911ca1199b27cf35";
    let harness = Harness::new(vec![
        model_response_for(
            "fixture-model",
            calls_response(&[(
                "call_docs",
                DOCS_WRITER,
                serde_json::json!({"task": "Document it"}),
            )]),
        ),
        model_response_for(
            "docs-model",
            calls_response(&[(
                "call_style",
                STYLE_CHECKER,
                serde_json::json!({"task": "Check the style"}),
            )]),
        ),
        model_response_for("docs-model", text_response("docs without the style check")),
        model_response_for("fixture-model", text_response("lead after refusal")),
    ]);
    // The Lead's members run at depth one; the Style Checker would run at two.
    let policy = elitea_agent_runtime::delegation::DelegationPolicy::new(
        1,
        elitea_agent_runtime::delegation::NarrowingMode::Enforce,
        [],
    )
    .expect("depth-one policy");
    let request = lead_request(1);
    let assembler = harness.assembler(Write::Completes);
    let mut invocation = assembler
        .assemble(AuthorizedNativeAssembly::new(
            &request,
            test_runtime_context_authority().with_delegation_policy_for_test(policy),
            AuthorizedNativeCommandBinding::fixture(),
        ))
        .await
        .expect("a refused delegation is a tool result, not a failed assembly");
    invocation.project_start(chrono::Utc::now()).expect("start");
    let (mut native, mut projector, _completion) = invocation.start().expect("native start");
    while let Some(event) = native.next_event().await.expect("event") {
        for projected in projector.project(&event).expect("projected") {
            let _ = encode_current_node_event_json(&projected).expect("browser event");
        }
    }
    let docs = harness.last_request_of("docs-model");
    let refusal = tool_results(&docs, "call_style");
    assert_eq!(refusal.len(), 1, "{docs}");
    let text = refusal[0]["content"].as_str().expect("refusal text");
    assert!(
        text.contains("Style Checker"),
        "the refusal names the agent: {text}"
    );
    assert!(
        text.contains(STYLE_CHECKER),
        "the refusal names the tool: {text}"
    );
    assert!(text.contains("DELEGATION_DEPTH_EXCEEDED"), "{text}");
    assert!(
        !text.contains("Configuration type is not supported"),
        "{text}"
    );
    assert_eq!(
        harness.last_lead_request()["messages"]
            .as_array()
            .and_then(|messages| messages.last())
            .and_then(|message| message["content"].as_str())
            .map(|content| content.contains("docs without the style check")),
        Some(true),
        "the Lead reads the Docs Writer's answer"
    );
}
