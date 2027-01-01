//! The discovery floor (ADR-0080), driven through the whole ordinary
//! assembler: in a run whose Orchestrator configuration has the floor, the
//! tool of everything the run starts asks the person first, at every tier,
//! and keeps asking after an answer. The tool of these tests has no declared
//! category, and the policy names no sensitive tool.

use elitea_agent_runtime::approval_policy::{ApprovalPolicy, RiskTier};

use super::*;
use crate::toolkits::ToolAdmissionPolicy;

const FLOOR: Option<bool> = Some(true);
const SUB_APPLICATION: u128 = 62;
const SUB_VERSION: u128 = 72;

/// A tool policy that names no sensitive tool.
fn quiet_policy() -> Arc<ToolAdmissionPolicy> {
    Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("an empty policy"))
}

impl Harness {
    /// A run at this tier: its approval policy does not name the category of
    /// the fixture's tool.
    fn at(mut self, tier: RiskTier) -> Self {
        self.policy = quiet_policy();
        self.approval = Arc::new(ApprovalPolicy::adr_default(tier));
        self
    }

    /// The command of a run of this harness.
    fn command(&self, floor: Option<bool>) -> AuthorizedNativeCommandBinding {
        orchestrator_binding_under(floor).with_approval_policy(Arc::clone(&self.approval))
    }

    /// The fixture's tool says it only reads, which is no declared category.
    /// A sub-agent is offered no other tool, and a pipeline node that may
    /// write needs the effect journal of a stored run.
    fn read_only(mut self) -> Self {
        self.read_only = true;
        self
    }

    async fn run(&self, request: &super::super::super::request::AgentExecutionRequest) -> Run {
        drive_bound(&self.assembler(), request, self.command(FLOOR)).await
    }
}

/// The one card of a paused run, checked to be the floor's question for the
/// tool.
fn floor_card(run: &Run) -> serde_json::Value {
    let results: Vec<_> = run
        .frames
        .iter()
        .map(|frame| &frame["response_metadata"]["tool_output"])
        .filter(|output| !output.is_null())
        .collect();
    assert!(run.paused, "the call must ask: {results:?}");
    let cards = cards(&run.frames);
    assert_eq!(cards.len(), 1, "{:#?}", run.frames);
    let pending = &cards[0]["response_metadata"]["hitl_interrupts"][0];
    assert_eq!(pending["guardrail_type"], "sensitive_tool", "{pending}");
    assert_eq!(
        pending["approval_rule"]["source"], "discovery_floor",
        "{pending}"
    );
    cards[0].clone()
}

fn tool_call() -> TestModelGatewayOutcome {
    model_response_for("child-model", mcp_tool_call_response())
}

/// Ask, then approve: the tool runs once, and only after the approval.
async fn asks_then_runs_once(harness: &Harness) -> Run {
    let card = floor_card(&harness.run(&root_request(1)).await);
    assert_eq!(harness.lookups(), 0, "the tool ran before an approval");
    let resumed = harness.run(&decision_request(&card, "approve", 2)).await;
    assert_eq!(harness.lookups(), 1, "the approved call runs once");
    resumed
}

fn finished(run: &Run) {
    assert!(!run.paused, "{:#?}", run.frames);
    assert_eq!(run.answer.as_deref(), Some("orchestrated"));
}

#[tokio::test(flavor = "current_thread")]
async fn a_launched_agent_asks_at_every_tier() {
    for tier in RiskTier::ALL {
        let harness = Harness::new(outcomes("release 1.2 is shipped")).at(tier);
        finished(&asks_then_runs_once(&harness).await);
        // The worker tells Main that it keeps the floor, on every admission.
        for admitted in harness.fake.admit_requests() {
            assert_eq!(admitted.discovery_floor_supported, Some(true), "{tier}");
        }
    }
}

#[tokio::test(flavor = "current_thread")]
async fn without_the_floor_the_same_launch_is_judged_by_the_policy_alone() {
    for floor in [None, Some(false)] {
        let harness = Harness::new(outcomes("release 1.2 is shipped")).at(RiskTier::Low);
        let run = drive_bound(
            &harness.assembler(),
            &root_request(1),
            harness.command(floor),
        )
        .await;
        finished(&run);
        assert_eq!(harness.lookups(), 1);
        assert_eq!(
            harness.fake.admit_requests()[0].discovery_floor_supported,
            None
        );
    }
}

#[tokio::test(flavor = "current_thread")]
async fn an_approval_is_for_one_call_and_the_next_call_asks_again() {
    let harness = Harness::new(vec![
        launch_call("agent"),
        tool_call(),
        model_response_for(
            "child-model",
            saved_agent_call_response_with_arguments(
                "call_again",
                "lookup_release",
                &serde_json::json!({"release": "1.3"}),
            ),
        ),
        model_response_for("child-model", text_response("both looked up")),
        model_response_for("fixture-model", text_response("orchestrated")),
    ])
    .at(RiskTier::Low);
    let second = floor_card(&asks_then_runs_once(&harness).await);
    let last = harness.run(&decision_request(&second, "reject", 3)).await;
    finished(&last);
    assert_eq!(harness.lookups(), 1, "a declined call ran");
}

#[tokio::test(flavor = "current_thread")]
async fn an_agent_below_a_launched_agent_asks() {
    let sub_tool = super::super::super::application_tools::application_tool_name((
        ApplicationId::from_test_number(SUB_APPLICATION),
        ApplicationVersionId::from_test_number(SUB_VERSION),
    ));
    let version = nested_agent_version(
        "Delegate the lookup.",
        "middle-model",
        23,
        vec![stored_application_reference(
            47,
            SUB_APPLICATION,
            SUB_VERSION,
            "Release Reader",
        )],
    );
    let harness = Harness::with_published(
        "agent",
        &version,
        vec![PublishedVersion {
            application: SUB_APPLICATION,
            version: SUB_VERSION,
            details: launched_version(),
        }],
        vec![
            launch_call("agent"),
            model_response_for(
                "middle-model",
                saved_agent_call_response_with_arguments(
                    "call_sub",
                    &sub_tool,
                    &serde_json::json!({"task": "Look up release 1.2"}),
                ),
            ),
            tool_call(),
            model_response_for("child-model", text_response("shipped")),
            model_response_for("middle-model", text_response("it is shipped")),
            model_response_for("fixture-model", text_response("orchestrated")),
        ],
    )
    .at(RiskTier::Low);
    finished(&asks_then_runs_once(&harness).await);
}

/// A pipeline whose only node calls the tool of an MCP server.
const TOOL_PIPELINE_YAML: &str = "state:\n  input: {type: str}\n  messages: {type: list}\n  answer: {type: str}\nentry_point: lookup\nnodes:\n  - id: lookup\n    type: mcp\n    toolkit_name: release intelligence\n    tool: lookup_release\n    input_mapping:\n      release: {type: fixed, value: '1.2'}\n    input: [input]\n    output: [answer]\n    transition: END\n";

fn tool_pipeline() -> serde_json::Value {
    let mut version = nested_agent_version("", "child-model", 23, vec![remote_mcp_tool()]);
    version["agent_type"] = serde_json::json!("pipeline");
    version["instructions"] = serde_json::json!(TOOL_PIPELINE_YAML);
    version
}

fn pipeline_outcomes() -> Vec<TestModelGatewayOutcome> {
    vec![
        launch_call("pipeline"),
        model_response_for("fixture-model", text_response("orchestrated")),
    ]
}

#[tokio::test(flavor = "current_thread")]
async fn a_node_of_a_launched_pipeline_asks_and_continues_from_its_checkpoint() {
    for tier in RiskTier::ALL {
        let harness = Harness::with_published(
            "pipeline",
            &tool_pipeline(),
            Vec::new(),
            pipeline_outcomes(),
        )
        .at(tier)
        .read_only();
        finished(&asks_then_runs_once(&harness).await);
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_declined_node_of_a_launched_pipeline_never_runs() {
    let harness = Harness::with_published(
        "pipeline",
        &tool_pipeline(),
        Vec::new(),
        pipeline_outcomes(),
    )
    .at(RiskTier::Low)
    .read_only();
    let card = floor_card(&harness.run(&root_request(1)).await);
    finished(&harness.run(&decision_request(&card, "reject", 2)).await);
    assert_eq!(harness.lookups(), 0);
}

#[tokio::test(flavor = "current_thread")]
async fn a_pipeline_nested_in_a_launched_pipeline_asks() {
    let mut outer = nested_agent_version(
        "",
        "child-model",
        23,
        vec![{
            let mut reference =
                stored_application_reference(47, SUB_APPLICATION, SUB_VERSION, "Release Pipeline");
            reference["agent_type"] = serde_json::json!("pipeline");
            reference
        }],
    );
    outer["agent_type"] = serde_json::json!("pipeline");
    outer["instructions"] = serde_json::json!(
        "state:\n  input: {type: str}\n  messages: {type: list}\nentry_point: inner\nnodes:\n  - id: inner\n    type: agent\n    tool: Release Pipeline\n    input_mapping:\n      task: {type: variable, value: input}\n    input: [input]\n    output: [messages]\n    transition: END\n"
    );
    let harness = Harness::with_published(
        "pipeline",
        &outer,
        vec![PublishedVersion {
            application: SUB_APPLICATION,
            version: SUB_VERSION,
            details: tool_pipeline(),
        }],
        pipeline_outcomes(),
    )
    .at(RiskTier::Low)
    .read_only();
    finished(&asks_then_runs_once(&harness).await);
}

/// A grant for exactly the tool of these tests, and a policy that names the
/// tool itself: the approval policy or the administrator's list.
async fn run_with_grant(harness: &Harness, floor: Option<bool>) -> Run {
    let binding = harness.command(floor).with_unattended_grant(Some(
        super::super::super::unattended::UnattendedGrant::fixture(
            &[("release intelligence", "lookup_release")],
            false,
        ),
    ));
    drive_bound(&harness.assembler(), &root_request(1), binding).await
}

/// The two rules that name the tool before the floor does, by the source on
/// the card.
fn naming_policies() -> [(&'static str, Arc<ToolAdmissionPolicy>, Arc<ApprovalPolicy>); 2] {
    let listed = serde_json::json!({"toolkit_security": {
        "sensitive_tools": {"mcp": ["lookup_release"]}}});
    [
        (
            "policy",
            quiet_policy(),
            Arc::new(ApprovalPolicy::new(
                RiskTier::High,
                [elitea_agent_runtime::tool_category::ToolCategory::DEFAULT],
            )),
        ),
        (
            "platform",
            Arc::new(
                ToolAdmissionPolicy::from_runtime_config(listed.as_object().expect("an object"))
                    .expect("a policy with a sensitive tool"),
            ),
            ApprovalPolicy::none(),
        ),
    ]
}

/// Another rule may name the tool first; under the floor a saved grant still
/// does not answer for the person.
#[tokio::test(flavor = "current_thread")]
async fn a_grant_answers_for_no_tool_of_a_launched_agent_or_pipeline() {
    for (source, policy, approval) in naming_policies() {
        for kind in ["agent", "pipeline"] {
            let mut harness = if kind == "agent" {
                Harness::new(outcomes("release 1.2 is shipped"))
            } else {
                Harness::with_published(
                    "pipeline",
                    &tool_pipeline(),
                    Vec::new(),
                    pipeline_outcomes(),
                )
                .read_only()
            };
            harness.policy = Arc::clone(&policy);
            harness.approval = Arc::clone(&approval);
            let run = run_with_grant(&harness, FLOOR).await;
            assert!(run.paused, "{source} {kind}: {:#?}", run.frames);
            assert_eq!(harness.lookups(), 0, "{source} {kind}");
            let cards = cards(&run.frames);
            let card = &cards[0]["response_metadata"]["hitl_interrupts"][0];
            assert_eq!(card["approval_rule"]["source"], source, "{kind}: {card}");
        }
        // The same grant does answer without the floor.
        let mut harness = Harness::new(outcomes("release 1.2 is shipped"));
        harness.policy = policy;
        harness.approval = approval;
        finished(&run_with_grant(&harness, None).await);
        assert_eq!(harness.lookups(), 1, "{source}");
    }
}

/// The root's `spawn_agent` and `wait_agent` calls, in one turn.
fn spawn_and_wait() -> TestModelGatewayOutcome {
    let calls = serde_json::json!({"choices":[{"delta":{"tool_calls":[
        {"index":0,"id":"call_spawn","type":"function","function":{
            "name":"spawn_agent",
            "arguments":serde_json::json!({"task":"Look up release 1.2"}).to_string()}},
        {"index":1,"id":"call_wait","type":"function","function":{
            "name":"wait_agent","arguments":"{}"}}]},"finish_reason":null}]});
    let raw = format!(
        "data: {calls}\n\ndata: {{\"choices\":[{{\"delta\":{{}},\"finish_reason\":\"tool_calls\"}}]}}\n\ndata: {{\"choices\":[],\"usage\":{{\"prompt_tokens\":3,\"completion_tokens\":2}}}}\n\ndata: [DONE]\n\n"
    );
    TestModelGatewayOutcome::Response(super::super::test_model_gateway_response(
        super::super::Body::new(super::super::Full::<Bytes>::from(raw)),
    ))
}

/// The tool a person attached to the root is judged as before; the sub-agent
/// the root spawns asks for the same tool. A sub-agent is only offered tools
/// that say they only read; the floor does not take that for a declaration.
#[tokio::test(flavor = "current_thread")]
async fn a_spawned_sub_agent_asks_for_a_tool_the_root_may_call() {
    let with_tool = |mut request: super::super::super::request::AgentExecutionRequest| {
        request.payload.tools.push(remote_mcp_tool());
        request
    };
    let harness = Harness::new(vec![
        TestModelGatewayOutcome::Response(mcp_tool_call_response()),
        spawn_and_wait(),
        TestModelGatewayOutcome::Response(mcp_tool_call_response()),
        TestModelGatewayOutcome::Response(text_response("shipped")),
        TestModelGatewayOutcome::Response(text_response("orchestrated")),
    ])
    .at(RiskTier::Low)
    .read_only();
    let card = floor_card(&harness.run(&with_tool(root_request(1))).await);
    assert_eq!(harness.lookups(), 1, "only the root's own call ran");
    let run = harness
        .run(&with_tool(decision_request(&card, "approve", 2)))
        .await;
    finished(&run);
    assert_eq!(harness.lookups(), 2, "the approved call of the sub-agent");
}

/// Nobody can answer a question of an unattended run, so its sub-agent is not
/// offered a tool the floor asks for.
#[tokio::test(flavor = "current_thread")]
async fn an_unattended_sub_agent_is_not_offered_a_tool_the_floor_asks_for() {
    for floor in [FLOOR, None] {
        let harness = Harness::new(vec![
            spawn_and_wait(),
            TestModelGatewayOutcome::Response(text_response("nothing to add")),
            TestModelGatewayOutcome::Response(text_response("orchestrated")),
        ])
        .at(RiskTier::Low)
        .read_only();
        let mut request = root_request(1);
        request.payload.tools.push(remote_mcp_tool());
        let binding = harness.command(floor).with_unattended_grant(Some(
            super::super::super::unattended::UnattendedGrant::fixture(&[], false),
        ));
        finished(&drive_bound(&harness.assembler(), &request, binding).await);
        let child = &harness.requests_of("fixture-model")[1];
        let offered = child["tools"].to_string().contains("lookup_release");
        assert_eq!(offered, floor.is_none(), "{child}");
    }
}

/// The `phase` and the version of every call that Main was asked about.
fn checks(harness: &Harness) -> Vec<(String, String)> {
    let text = |value: &serde_json::Value| value.as_str().expect("a text").to_owned();
    harness
        .call_answers
        .seen()
        .iter()
        .map(|call| (text(&call["phase"]), text(&call["agent_version_id"])))
        .collect()
}

fn launched(kind: &str) -> Harness {
    if kind == "agent" {
        return Harness::new(outcomes("release 1.2 is shipped")).at(RiskTier::Low);
    }
    Harness::with_published(
        "pipeline",
        &if kind == "llm node" {
            llm_pipeline()
        } else {
            tool_pipeline()
        },
        Vec::new(),
        if kind == "llm node" {
            outcomes("release 1.2 is shipped")
                .into_iter()
                .enumerate()
                .map(|(index, outcome)| {
                    if index == 0 {
                        launch_call("pipeline")
                    } else {
                        outcome
                    }
                })
                .collect()
        } else {
            pipeline_outcomes()
        },
    )
    .at(RiskTier::Low)
    .read_only()
}

/// A pipeline whose only node is a model with the tool.
fn llm_pipeline() -> serde_json::Value {
    let mut version = tool_pipeline();
    version["instructions"] = serde_json::json!(
        "state:\n  input: str\n  messages: list\n  answer: str\nentry_point: lookup\nnodes:\n  - id: lookup\n    type: llm\n    tool_names:\n      release intelligence: [lookup_release]\n    input_mapping:\n      task: {type: variable, value: input}\n    input: [input]\n    output: [answer]\n    transition: END\n"
    );
    version
}

const STARTED: [&str; 3] = ["agent", "pipeline", "llm node"];

/// Main said "run": no card, and the call is checked once, as a call of the
/// version that makes it.
#[tokio::test(flavor = "current_thread")]
async fn a_call_that_main_lets_run_asks_nobody() {
    for kind in STARTED {
        let harness = launched(kind);
        *harness.call_answers.judge.lock().expect("the verdict") = ("run", "");
        finished(&harness.run(&root_request(1)).await);
        assert_eq!(harness.lookups(), 1, "{kind}");
        let version = ApplicationVersionId::from_test_number(LAUNCHED_VERSION).to_string();
        assert_eq!(
            checks(&harness),
            [("judge".to_owned(), version)].as_slice(),
            "{kind}"
        );
        let call = &harness.call_answers.seen()[0];
        assert_eq!(call["toolkit_name"], "release intelligence", "{kind}");
        assert_eq!(call["toolkit_type"], "mcp", "{kind}");
        assert_eq!(call["tool_name"], "lookup_release", "{kind}");
        assert_eq!(call["always_ask"], false, "{kind}");
        assert_eq!(call["platform_tool"], false, "{kind}");
    }
}

/// The card and the check name one call with the same id, tool and digest:
/// Main finds the question of a card by them.
#[tokio::test(flavor = "current_thread")]
async fn the_card_of_a_call_carries_what_main_was_asked_with() {
    for kind in STARTED {
        let harness = launched(kind);
        let card = floor_card(&harness.run(&root_request(1)).await);
        let pending = &card["response_metadata"]["hitl_interrupts"][0];
        let call = &harness.call_answers.seen()[0];
        for (of_card, of_call) in [
            ("tool_call_id", "call_id"),
            ("tool_name", "call_name"),
            ("toolkit_name", "toolkit_name"),
            ("argument_digest", "argument_digest"),
        ] {
            assert!(pending[of_card].is_string(), "{kind} {of_card}: {pending}");
            assert_eq!(pending[of_card], call[of_call], "{kind} {of_card}");
        }
    }
}

/// Main said no: nobody is asked and the tool does not run.
#[tokio::test(flavor = "current_thread")]
async fn a_call_that_main_refuses_neither_asks_nor_runs() {
    for kind in STARTED {
        let harness = launched(kind);
        *harness.call_answers.judge.lock().expect("the verdict") =
            ("refuse", "An administrator has paused this tool.");
        finished(&harness.run(&root_request(1)).await);
        assert_eq!(harness.lookups(), 0, "{kind}");
        if kind != "pipeline" {
            let requests = harness.requests_of("child-model");
            assert!(
                requests[1].to_string().contains("has paused this tool"),
                "{kind}: {}",
                requests[1]
            );
        }
    }
}

/// What the person approved can be forbidden before the answer comes.
#[tokio::test(flavor = "current_thread")]
async fn an_approved_call_that_is_no_longer_allowed_does_not_run() {
    for kind in STARTED {
        for (verdict, message) in [
            ("refuse", "The person does not have the permission."),
            ("no verdict", ""),
        ] {
            let harness = launched(kind);
            let card = floor_card(&harness.run(&root_request(1)).await);
            *harness.call_answers.dispatch.lock().expect("the verdict") = (verdict, message);
            finished(&harness.run(&decision_request(&card, "approve", 2)).await);
            assert_eq!(harness.lookups(), 0, "{kind} {verdict}");
        }
    }
}

/// An answer that does not read is never a yes.
#[tokio::test(flavor = "current_thread")]
async fn without_an_answer_of_main_the_person_is_asked() {
    for kind in STARTED {
        let harness = launched(kind);
        *harness.call_answers.judge.lock().expect("the verdict") = ("yes", "");
        finished(&asks_then_runs_once(&harness).await);
    }
}

/// A toolkit that Auto-discovery attached to the chat keeps its questions, in
/// a turn with Auto-discovery off too. The same toolkit that a person attached
/// runs as before, and Main is not asked about it.
#[tokio::test(flavor = "current_thread")]
async fn a_toolkit_kept_in_the_chat_still_asks() {
    let kept = remote_mcp_tool()["id"].as_str().expect("an id").to_owned();
    for enabled in [true, false] {
        for ids in [vec![kept.clone()], Vec::new()] {
            let asks = !ids.is_empty();
            let harness = Harness::new(vec![
                TestModelGatewayOutcome::Response(mcp_tool_call_response()),
                TestModelGatewayOutcome::Response(text_response("orchestrated")),
            ])
            .at(RiskTier::Low);
            let mut request = root_request(1);
            request.payload.tools.push(remote_mcp_tool());
            let binding = orchestrator_binding_with(enabled, None, ids)
                .with_approval_policy(Arc::clone(&harness.approval));
            let run = drive_bound(&harness.assembler(), &request, binding).await;
            if asks {
                floor_card(&run);
                assert_eq!(
                    checks(&harness),
                    [("judge".to_owned(), String::new())].as_slice(),
                    "enabled: {enabled}"
                );
            } else {
                finished(&run);
                assert!(checks(&harness).is_empty(), "enabled: {enabled}");
            }
            assert_eq!(harness.lookups(), usize::from(!asks), "enabled: {enabled}");
        }
    }
}
