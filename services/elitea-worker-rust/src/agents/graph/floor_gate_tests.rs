//! The discovery floor's question before a `code`, `http` or `db` node
//! (ADR-0080): what the person sees, what the answer is bound to, and that
//! nothing of the node runs before an approval.

use std::sync::Mutex;

use adk_rust::graph::interrupt::Interrupt;
use adk_rust::graph::{END, ExecutionConfig, MemoryCheckpointer};

use super::*;
use crate::agents::graph::code_runtime::{CodeInvocation, CodeSandboxRuntime};
use crate::agents::graph::compiler::{PipelineDefinition, PipelineNodeRuntimes};
use elitea_agent_runtime::approval_policy::{ApprovalPolicy, RiskTier};

const CODE: &str = "id: work\ntype: code\ncode: 'print(1)'\ninput: [topic, password]\noutput: [detail]\ntransition: END\n";
const HTTP: &str = "id: work\ntype: http\nrevision: 2\noperation: crm.create\nrequest:\n  path:\n    topic: {from: topic}\nresponse:\n  mode: json\n  accepted_statuses:\n    - {first: 200, last: 200}\n  max_bytes: 16384\noutput: [detail]\ntransition: END\n";
const DB: &str = "id: work\ntype: db\noperation: wh.write\nmode: write\nstatements:\n  - sql: \"INSERT INTO fact(val) VALUES ($1)\"\n    params:\n      - {from: topic, type: text}\nresult: {mode: affected_counts}\ninput: [topic]\noutput: [detail]\ntransition: END\n";

/// A pipeline whose only node is a Code node.
pub(in crate::agents) const CODE_PIPELINE: &str = "state:\n  topic: {type: str, value: rollout}\n  detail: str\n  messages: list\nentry_point: work\nnodes:\n  - {id: work, type: code, code: 'print(1)', input: [topic], output: [detail], transition: END}\n";

/// A policy under the floor at this tier.
pub(in crate::agents) fn floored_policy(tier: RiskTier) -> Arc<ToolAdmissionPolicy> {
    Arc::new(
        ToolAdmissionPolicy::new(&[], &BTreeMap::new())
            .expect("an empty policy")
            .with_approval_policy(Arc::new(ApprovalPolicy::adr_default(tier)))
            .with_discovery_floor(),
    )
}

/// A Code runtime that only counts its attempts.
#[derive(Default)]
pub(in crate::agents) struct CountingCode(Mutex<usize>);

impl CountingCode {
    pub(in crate::agents) fn runs(&self) -> usize {
        *self.0.lock().expect("runs")
    }
}

#[async_trait]
impl CodeSandboxRuntime for CountingCode {
    async fn execute(&self, _: CodeInvocation<'_>) -> Result<Vec<u8>, GraphError> {
        *self.0.lock().expect("runs") += 1;
        Ok(serde_json::to_vec(&json!({
            "revision": 1, "status": "completed", "exit_code": 0,
            "stdout": json!({"revision": 1, "result": "done"}).to_string(), "stderr": ""
        }))
        .expect("receipt"))
    }
}

struct CountingNode(Arc<Mutex<usize>>);

#[async_trait]
impl Node for CountingNode {
    fn name(&self) -> &'static str {
        "work"
    }

    async fn execute(&self, _: &NodeContext) -> Result<NodeOutput, GraphError> {
        *self.0.lock().expect("runs") += 1;
        Ok(NodeOutput::new().with_update("detail", json!("done")))
    }
}

fn db_subject(target: &str) -> FloorSubject {
    FloorSubject::Db(
        DbActionNodeDefinition::from_yaml(DB).expect("db node"),
        target.to_owned(),
    )
}

fn subjects() -> [(FloorSubject, &'static str); 3] {
    [
        (
            FloorSubject::Code(CodeNodeDefinition::from_yaml(CODE).expect("code node")),
            "code_execution",
        ),
        (
            FloorSubject::Http(HttpActionNodeDefinition::from_yaml(HTTP).expect("http node")),
            "external_send",
        ),
        (db_subject("postgres: warehouse"), "write"),
    ]
}

fn types() -> BTreeMap<String, String> {
    ["topic", "password", "detail"]
        .map(|key| (key.to_owned(), "str".to_owned()))
        .into()
}

fn gate(
    policy: Option<&Arc<ToolAdmissionPolicy>>,
    subject: FloorSubject,
) -> (FloorGateNode, Arc<Mutex<usize>>) {
    let runs = Arc::new(Mutex::new(0));
    let question = FloorQuestion::of(policy, subject, &types(), None);
    (
        FloorGateNode::new(CountingNode(Arc::clone(&runs)), question),
        runs,
    )
}

fn context(topic: &str, resume: Option<Value>) -> NodeContext {
    let mut state = State::from([
        ("topic".to_owned(), json!(topic)),
        ("password".to_owned(), json!("must-not-leak")),
    ]);
    if let Some(resume) = resume {
        state.insert(
            DIRECT_TOOL_RESUME_STATE_KEY.to_owned(),
            json!({ "work": resume }),
        );
    }
    NodeContext::new(state, ExecutionConfig::new("thread-floor"), 3)
}

fn question(output: NodeOutput) -> Value {
    let Some(Interrupt::Dynamic {
        data: Some(data), ..
    }) = output.interrupt
    else {
        panic!("the node must ask first");
    };
    data
}

fn answer(data: &Value, action: &str, value: &str) -> Value {
    json!({
        "definition_digest": data["definition_digest"],
        "tool_call_id": data["tool_call_id"],
        "argument_digest": data["argument_digest"],
        "action": action,
        "value": value,
    })
}

#[tokio::test]
async fn each_node_asks_at_every_tier_and_runs_once_after_an_approval() {
    for tier in RiskTier::ALL {
        let policy = floored_policy(tier);
        for (subject, category) in subjects() {
            let (node, runs) = gate(Some(&policy), subject);
            let data = question(node.execute(&context("a", None)).await.expect("asks"));
            assert_eq!(*runs.lock().expect("runs"), 0, "{tier} {category}");
            assert_eq!(data["guardrail_type"], "sensitive_tool");
            assert_eq!(data["approval_rule"]["source"], "discovery_floor");
            assert_eq!(data["approval_rule"]["category"], category);
            assert_eq!(data["tool_call_id"], "pipeline:work:3");
            assert!(!data.to_string().contains("must-not-leak"), "{data}");

            let approved = node
                .execute(&context("a", Some(answer(&data, "approve", ""))))
                .await
                .expect("the approved node");
            assert_eq!(*runs.lock().expect("runs"), 1, "{tier} {category}");
            assert_eq!(approved.updates["detail"], json!("done"));
            assert_eq!(approved.updates[DIRECT_TOOL_RESUME_STATE_KEY], json!({}));
        }
    }
}

#[tokio::test]
async fn a_declined_node_does_not_run_and_ends_the_pipeline() {
    let policy = floored_policy(RiskTier::Low);
    for (subject, category) in subjects() {
        let (node, runs) = gate(Some(&policy), subject);
        let data = question(node.execute(&context("a", None)).await.expect("asks"));
        for (action, value) in [("reject", ""), ("block_with_comment", "not today")] {
            let output = node
                .execute(&context("a", Some(answer(&data, action, value))))
                .await
                .expect("the declined node");
            assert!(output.interrupt.is_none());
            assert_eq!(*runs.lock().expect("runs"), 0, "{category} {action}");
            assert_eq!(output.goto.as_deref(), Some([END.to_owned()].as_slice()));
        }
    }
}

#[tokio::test]
async fn an_approval_is_for_the_inputs_it_showed() {
    let policy = floored_policy(RiskTier::Low);
    let (code, _) = subjects().into_iter().next().expect("the code node");
    let (node, runs) = gate(Some(&policy), code);
    let data = question(node.execute(&context("a", None)).await.expect("asks"));
    assert!(
        node.execute(&context("b", Some(answer(&data, "approve", ""))))
            .await
            .is_err()
    );
    assert_eq!(*runs.lock().expect("runs"), 0);
}

/// The card of a `db` node names the database, and the answer is for that
/// database. The other nodes name no destination.
#[tokio::test]
async fn a_database_card_names_where_the_statements_go() {
    let policy = floored_policy(RiskTier::Low);
    for (subject, category) in subjects() {
        let (node, _) = gate(Some(&policy), subject);
        let data = question(node.execute(&context("a", None)).await.expect("asks"));
        let target = (category == "write").then_some("postgres: warehouse");
        assert_eq!(data["resolved_target"].as_str(), target, "{category}");
        if target.is_some() {
            let (other, runs) = gate(Some(&policy), db_subject("postgres: billing"));
            let approved = context("a", Some(answer(&data, "approve", "")));
            assert!(other.execute(&approved).await.is_err());
            assert_eq!(*runs.lock().expect("runs"), 0);
        }
    }
}

#[tokio::test]
async fn without_the_floor_the_node_runs_without_a_question() {
    let plain = Arc::new(ToolAdmissionPolicy::new(&[], &BTreeMap::new()).expect("policy"));
    for policy in [None, Some(&plain)] {
        for (subject, _) in subjects() {
            let (node, runs) = gate(policy, subject);
            let output = node.execute(&context("a", None)).await.expect("runs");
            assert!(output.interrupt.is_none());
            assert_eq!(*runs.lock().expect("runs"), 1);
        }
    }
}

#[test]
fn a_long_value_is_cut_with_a_mark_and_stays_within_its_json_size() {
    assert_eq!(shortened("short", 10), "short");
    let cut = shortened(&"\"é\n".repeat(400), 100);
    assert!(cut.ends_with('…'));
    assert!(serde_json::to_string(&cut).expect("json").len() <= 100 + 2 + '…'.len_utf8());
}

/// A pipeline compiled as a nested one, under the floor: its node asks, and a
/// policy without the floor lets it run.
#[tokio::test]
async fn a_nested_pipeline_node_asks_under_the_policy_it_was_bound_with() {
    let definition = PipelineDefinition::from_yaml(CODE_PIPELINE).expect("pipeline");
    for (policy, asks) in [(Some(floored_policy(RiskTier::Low)), true), (None, false)] {
        let code = Arc::new(CountingCode::default());
        let mut runtimes = PipelineNodeRuntimes::default().with_code(code.clone());
        if let Some(policy) = policy {
            runtimes = runtimes.with_tool_policy(policy);
        }
        let result = definition
            .compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
            .expect("compiled pipeline")
            .invoke(State::new(), ExecutionConfig::new("thread-nested"))
            .await;
        assert_eq!(
            matches!(result, Err(GraphError::Interrupted(_))),
            asks,
            "asks: {asks}"
        );
        assert_eq!(code.runs(), usize::from(!asks));
    }
}
