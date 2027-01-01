#![allow(
    clippy::disallowed_methods,
    clippy::items_after_statements,
    clippy::too_many_lines,
    clippy::unnecessary_literal_bound,
    reason = "unit tests for 5d-2 HTTP Request pipeline node"
)]

//! End-to-end unit tests for 5d-2 (`type: http`, `revision: 2`):
//! - GET (Class I) success & projection into `dict` and `str` outputs
//! - GET (Class I) `uncertain` retry (`attempt + 1`)
//! - POST (Class C) `uncertain` -> Reconcile card with exact `effect_id` (0 retries)
//! - POST with `replay: idempotency_key` (`retryable: true`) -> Class I retry
//! - Transport / 503 (`Unavailable`) same-invocation retry (`Lookup` before `Begin`)
//! - Crash recovery replay via durable journal (0 duplicate RPCs)
//! - 5b `settings:` (`on_error: continue`, `always_output_data`, `execute_once`,
//!   `policy_denied` never continued, `timeout_ms > 30_000` refused)
//! - Owner-proof recovery (`HTTP_RECEIPT_AUDIENCE`) projection & tamper refusal
//! - Parallel and Map fan-out child refusal naming the node (until 5d-3)

use elitea_object_ids::{ApplicationId, ApplicationVersionId};
use std::collections::{BTreeMap, BTreeSet, HashMap, VecDeque};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use adk_rust::graph::checkpoint::Checkpointer;
use adk_rust::graph::interrupt::Interrupt;
use adk_rust::graph::{
    Checkpoint, ExecutionConfig, GraphError, MemoryCheckpointer, Node, NodeContext, State,
};
use async_trait::async_trait;
use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use elitea_agent_runtime::graph::http_action::{
    HTTP_ACTION_INVOCATION_SCHEMA, HTTP_ACTION_RECEIPT_SCHEMA, HTTP_ACTION_SNAPSHOT_SCHEMA,
    HttpActionData, HttpActionError, HttpActionFrozenNodeV2, HttpActionFrozenSnapshotV2,
    HttpActionInvocationV3, HttpActionNodeDefinition, HttpActionProjection, HttpActionReceiptState,
    HttpActionReceiptV2, effect_id_v3_hex, frozen_binding_digest,
};
use elitea_agent_runtime::graph::node_recovery::{NodeFailureClass, NodeRecoveryPolicy};
use elitea_agent_runtime::graph::node_settings::NodeSettingsRefusal;
use ring::digest;
use serde_json::{Value, json};

use super::ParallelBranchDefinition;
use super::compiler::{
    ParallelCompilerBinding, PipelineConfigurationError, PipelineDefinition, PipelineNodeRuntimes,
};
use super::http_action_runtime::{
    HttpActionAttempt, HttpActionCommittedProjector, PipelineHttpActionExecutor,
};
use super::node_recovery_owner::{
    HTTP_RECEIPT_AUDIENCE, NodeRecoveryOwnerProof, NodeRecoveryOwnerProofKind,
    NodeRecoveryResultReference,
};
use super::node_recovery_runtime::tests::direct_tool_tests::scoped;
use super::node_recovery_runtime::{
    NodeAttemptActivation, NodeAttemptAuthority, NodeAttemptJournal, NodeRecoveryFactory,
    NodeResultRecovery, RecoverableNode,
};
use super::parallel::{
    ParallelActivation, ParallelCheckpointAppender, ParallelCheckpointAuthority,
    ParallelChildCheckpoint, ParallelChildCheckpointerFactory, ParallelChildOrigin,
};
use crate::agents::pipeline::saved_child_http::SavedChildScopeRef;
use crate::agents::pipeline::saved_child_scope_provider::{
    SavedChildRootIdentity, SavedChildScopeRegistrar,
};
use crate::state::TestStateWriterLease;
use crate::transport::runtime_context::{HttpActionRpcError, HttpActionRpcResponse};

const EXEC_ID: &str = "exec-http-5d2";
const GENERATION: u64 = 7;

type ScriptedResponse = Box<
    dyn Fn(&HttpActionInvocationV3) -> Result<HttpActionRpcResponse, HttpActionRpcError>
        + Send
        + Sync,
>;

struct ScriptedHttpExecutor {
    calls: Mutex<Vec<HttpActionInvocationV3>>,
    responses: Mutex<VecDeque<ScriptedResponse>>,
}

impl ScriptedHttpExecutor {
    fn new(responses: Vec<ScriptedResponse>) -> Arc<Self> {
        Arc::new(Self {
            calls: Mutex::new(Vec::new()),
            responses: Mutex::new(responses.into()),
        })
    }

    fn calls(&self) -> Vec<HttpActionInvocationV3> {
        self.calls.lock().expect("calls").clone()
    }
}

#[async_trait]
impl PipelineHttpActionExecutor for ScriptedHttpExecutor {
    async fn execute(
        &self,
        invocation: &HttpActionInvocationV3,
        _call_timeout: Duration,
    ) -> Result<HttpActionRpcResponse, HttpActionRpcError> {
        self.calls.lock().expect("calls").push(invocation.clone());
        let handler = self
            .responses
            .lock()
            .expect("responses")
            .pop_front()
            .expect("scripted response missing");
        handler(invocation)
    }
}

fn snapshot_for_yaml(
    yaml: &str,
    node_id: &str,
    node_yaml: &str,
) -> Arc<HttpActionFrozenSnapshotV2> {
    let def = HttpActionNodeDefinition::from_yaml(node_yaml).expect("parse http node");
    let wire = def.template_wire();
    let template_digest = sha256_hex(&wire);
    let instructions_digest = sha256_hex(yaml.as_bytes());
    let mut snapshot = HttpActionFrozenSnapshotV2 {
        schema_version: HTTP_ACTION_SNAPSHOT_SCHEMA.to_owned(),
        application_id: ApplicationId::from_test_number(31),
        version_id: ApplicationVersionId::from_test_number(41),
        instructions_digest,
        nodes: vec![HttpActionFrozenNodeV2 {
            node_id: node_id.to_owned(),
            operation: def.operation().to_owned(),
            template_wire_b64: base64::engine::general_purpose::STANDARD.encode(&wire),
            template_digest,
            binding_digest: String::new(),
            output: def.output_keys().to_vec(),
            transition: def.transition().map(str::to_owned),
        }],
    };
    let binding_digest = frozen_binding_digest(&snapshot, &snapshot.nodes[0]);
    snapshot.nodes[0].binding_digest = binding_digest;
    Arc::new(snapshot)
}

fn completed_receipt(
    inv: &HttpActionInvocationV3,
    status: u16,
    data: Value,
    retryable: bool,
) -> HttpActionRpcResponse {
    let effect_id = effect_id_v3_hex(
        EXEC_ID,
        GENERATION,
        &inv.activation_id,
        inv.attempt,
        &inv.binding_digest,
        &inv.inputs_digest,
    );
    HttpActionRpcResponse {
        receipt: HttpActionReceiptV2 {
            schema_version: HTTP_ACTION_RECEIPT_SCHEMA.to_owned(),
            effect_id,
            activation_id: inv.activation_id.clone(),
            request_digest: "aa".repeat(32),
            binding_digest: inv.binding_digest.clone(),
            state: HttpActionReceiptState::Completed,
            result: Some(HttpActionProjection {
                status,
                content_type: Some("application/json".to_owned()),
                byte_length: 24,
                data: HttpActionData::Json { value: data },
            }),
            failure_code: None,
        },
        retryable,
    }
}

fn uncertain_receipt(inv: &HttpActionInvocationV3, retryable: bool) -> HttpActionRpcResponse {
    let effect_id = effect_id_v3_hex(
        EXEC_ID,
        GENERATION,
        &inv.activation_id,
        inv.attempt,
        &inv.binding_digest,
        &inv.inputs_digest,
    );
    HttpActionRpcResponse {
        receipt: HttpActionReceiptV2 {
            schema_version: HTTP_ACTION_RECEIPT_SCHEMA.to_owned(),
            effect_id,
            activation_id: inv.activation_id.clone(),
            request_digest: "aa".repeat(32),
            binding_digest: inv.binding_digest.clone(),
            state: HttpActionReceiptState::Uncertain,
            result: None,
            failure_code: Some("timeout".to_owned()),
        },
        retryable,
    }
}

fn failed_receipt(
    inv: &HttpActionInvocationV3,
    code: &str,
    retryable: bool,
) -> HttpActionRpcResponse {
    let effect_id = effect_id_v3_hex(
        EXEC_ID,
        GENERATION,
        &inv.activation_id,
        inv.attempt,
        &inv.binding_digest,
        &inv.inputs_digest,
    );
    HttpActionRpcResponse {
        receipt: HttpActionReceiptV2 {
            schema_version: HTTP_ACTION_RECEIPT_SCHEMA.to_owned(),
            effect_id,
            activation_id: inv.activation_id.clone(),
            request_digest: "aa".repeat(32),
            binding_digest: inv.binding_digest.clone(),
            state: HttpActionReceiptState::Failed,
            result: None,
            failure_code: Some(code.to_owned()),
        },
        retryable,
    }
}

fn sha256_hex(bytes: &[u8]) -> String {
    use std::fmt::Write;
    let hash = digest::digest(&digest::SHA256, bytes);
    let mut out = String::with_capacity(64);
    for b in hash.as_ref() {
        let _ = write!(out, "{b:02x}");
    }
    out
}

const SIMPLE_GET_NODE: &str = r"id: fetch_fx
type: http
revision: 2
operation: fx_reference.rates
request:
  path:
    run_id: {from: run_id}
response:
  mode: json
  accepted_statuses:
    - {first: 200, last: 200}
  max_bytes: 16384
output: [fx]
transition: END
";

const SIMPLE_GET_PIPELINE: &str = r#"state:
  run_id: {type: str, value: "run-42"}
  fx: {type: dict}
entry_point: fetch_fx
nodes:
  - id: fetch_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request:
      path:
        run_id: {from: run_id}
    response:
      mode: json
      accepted_statuses:
        - {first: 200, last: 200}
      max_bytes: 16384
    output: [fx]
    transition: END
"#;

#[tokio::test]
async fn get_http_node_executes_and_projects_result() {
    let definition = PipelineDefinition::from_yaml(SIMPLE_GET_PIPELINE).expect("parse pipeline");
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let executor = ScriptedHttpExecutor::new(vec![Box::new(|inv| {
        assert_eq!(inv.schema_version, HTTP_ACTION_INVOCATION_SCHEMA);
        assert_eq!(inv.node_id, "fetch_fx");
        assert_eq!(inv.attempt, 0);
        assert!(inv.scope_ref.is_none());
        Ok(completed_receipt(
            inv,
            200,
            json!({"rates": {"EUR": "1.10"}}),
            true,
        ))
    })]);
    let runtimes = PipelineNodeRuntimes::default()
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_node_recovery_authority(scoped())
        .with_http_action(executor.clone(), snapshot);
    let checkpointer = Arc::new(MemoryCheckpointer::new());
    let graph = definition
        .compile_subgraph_with_runtime(checkpointer, &runtimes)
        .expect("compile http pipeline");

    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let result = graph
        .invoke(state, ExecutionConfig::new("thread-http-1"))
        .await
        .expect("invoke http pipeline");

    assert_eq!(executor.calls().len(), 1);
    assert_eq!(
        result.get("fx"),
        Some(&json!({
            "status": 200,
            "content_type": "application/json",
            "byte_length": 24,
            "data": {"rates": {"EUR": "1.10"}}
        }))
    );
}

/// The discovery floor (ADR-0080): the request is not sent before a person
/// approved it, whatever its method.
#[tokio::test]
async fn under_the_floor_an_http_node_sends_nothing_before_an_approval() {
    let definition = PipelineDefinition::from_yaml(SIMPLE_GET_PIPELINE).expect("parse pipeline");
    let executor = ScriptedHttpExecutor::new(Vec::new());
    let runtimes = PipelineNodeRuntimes::default()
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_node_recovery_authority(scoped())
        .with_http_action(
            executor.clone(),
            snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE),
        )
        .with_tool_policy(super::floor_gate::tests::floored_policy(
            elitea_agent_runtime::approval_policy::RiskTier::Low,
        ));
    let result = definition
        .compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
        .expect("compile http pipeline")
        .invoke(
            State::from([("run_id".to_owned(), json!("run-42"))]),
            ExecutionConfig::new("thread-http-floor"),
        )
        .await;
    assert!(matches!(result, Err(GraphError::Interrupted(_))));
    assert_eq!(executor.calls().len(), 0);
}

#[tokio::test]
async fn class_i_uncertain_retries_with_next_attempt_and_succeeds() {
    const RETRY_PIPELINE: &str = r#"state:
  run_id: {type: str, value: "run-42"}
  fx: {type: dict}
entry_point: fetch_fx
nodes:
  - id: fetch_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request:
      path:
        run_id: {from: run_id}
    response:
      mode: json
      accepted_statuses:
        - {first: 200, last: 200}
      max_bytes: 16384
    settings:
      retry_on_fail: true
      max_tries: 3
      wait_between_tries_ms: 100
      timeout_ms: 5000
    output: [fx]
    transition: END
"#;
    let definition = PipelineDefinition::from_yaml(RETRY_PIPELINE).expect("parse pipeline");
    let snapshot = snapshot_for_yaml(RETRY_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let executor = ScriptedHttpExecutor::new(vec![
        Box::new(|inv| Ok(uncertain_receipt(inv, true))),
        Box::new(|inv| Ok(completed_receipt(inv, 200, json!({"ok": true}), true))),
    ]);
    let runtimes = PipelineNodeRuntimes::default()
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_node_recovery_authority(scoped())
        .with_http_action(executor.clone(), snapshot);
    let graph = definition
        .compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
        .expect("compile");

    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let result = graph
        .invoke(state, ExecutionConfig::new("thread-http-retry"))
        .await
        .expect("invoke");

    let calls = executor.calls();
    assert_eq!(calls.len(), 2);
    assert_eq!(calls[0].attempt, 0);
    assert_eq!(calls[1].attempt, 1);
    assert_eq!(calls[0].activation_id, calls[1].activation_id);
    assert_eq!(result["fx"]["data"], json!({"ok": true}));
}

#[tokio::test]
async fn class_c_uncertain_never_retries_and_emits_reconcile_card_with_effect_id() {
    const POST_PIPELINE: &str = r#"state:
  payload: {type: dict, value: {"amount": 100}}
  resp: {type: dict}
entry_point: charge
nodes:
  - id: charge
    type: http
    revision: 2
    operation: billing.charge
    request:
      body: {kind: json, from: payload}
    response: {mode: json}
    settings:
      retry_on_fail: true
      max_tries: 3
      wait_between_tries_ms: 100
      on_error: continue
    output: [resp]
    transition: END
"#;
    const POST_NODE: &str = r"id: charge
type: http
revision: 2
operation: billing.charge
request:
  body: {kind: json, from: payload}
response: {mode: json}
output: [resp]
transition: END
";
    let def = HttpActionNodeDefinition::from_yaml(POST_NODE).expect("parse");
    let snapshot = snapshot_for_yaml(POST_PIPELINE, "charge", POST_NODE);
    let (binding_bytes, binding_hex) = snapshot
        .binding_digest_for_node(&def)
        .expect("binding digest");
    let executor =
        ScriptedHttpExecutor::new(vec![Box::new(|inv| Ok(uncertain_receipt(inv, false)))]);
    let attempt = HttpActionAttempt::new(
        def.clone(),
        binding_bytes,
        binding_hex,
        BTreeMap::from([("resp".to_owned(), "dict".to_owned())]),
        executor.clone(),
        EXEC_ID.to_owned(),
        GENERATION,
        Some(5_000),
        true,
        None,
    );

    let settings = elitea_agent_runtime::graph::node_settings::NodeSettings::parse(
        serde_yaml_ng::from_str(
            "retry_on_fail: true\nmax_tries: 3\nwait_between_tries_ms: 100\non_error: continue\n",
        )
        .expect("yaml"),
    )
    .expect("settings");
    let policy = settings.to_recovery_policy().expect("policy");
    let node = RecoverableNode::new(
        Arc::new(attempt),
        def.config_digest(),
        policy,
        scoped(),
        None,
    );

    let mut state = State::new();
    state.insert("payload".to_owned(), json!({"amount": 100}));
    let ctx = NodeContext::new(state, ExecutionConfig::new("thread-post-uncertain"), 1);
    let output = node.execute(&ctx).await.expect("reconcile interrupt");

    // Class C uncertain MUST NOT retry (0 retries, exactly 1 RPC call).
    let calls = executor.calls();
    assert_eq!(calls.len(), 1);
    let expected_effect = effect_id_v3_hex(
        EXEC_ID,
        GENERATION,
        &calls[0].activation_id,
        0,
        &calls[0].binding_digest,
        &calls[0].inputs_digest,
    );
    let Some(Interrupt::Dynamic {
        data: Some(data), ..
    }) = output.interrupt
    else {
        panic!(
            "expected dynamic reconcile interrupt, got {:?}",
            output.interrupt
        );
    };
    assert_eq!(data["guardrail_type"], json!("pipeline_node_recovery"));
    let receipt: super::node_recovery_receipt::NodeRecoveryRequiredReceipt =
        serde_json::from_value(data["receipt"].clone()).expect("decode recovery receipt");
    let expected_effect_bytes = elitea_agent_runtime::graph::http_action::effect_id_v3(
        EXEC_ID,
        GENERATION,
        &calls[0].activation_id,
        0,
        &calls[0].binding_digest,
        &calls[0].inputs_digest,
    );
    assert_eq!(
        receipt.replay_safety,
        elitea_agent_runtime::graph::node_recovery::ReplaySafety::UnknownExternalEffect {
            effect_id: expected_effect_bytes
        }
    );
    assert_eq!(expected_effect.len(), 64);
}

#[tokio::test]
async fn unavailable_retries_same_invocation_before_effect_row() {
    let def = HttpActionNodeDefinition::from_yaml(SIMPLE_GET_NODE).expect("parse");
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let (binding_bytes, binding_hex) = snapshot
        .binding_digest_for_node(&def)
        .expect("binding digest");
    let executor = ScriptedHttpExecutor::new(vec![
        Box::new(|_| {
            Err(HttpActionRpcError::Unavailable {
                retry_after_secs: None,
            })
        }),
        Box::new(|_| {
            Err(HttpActionRpcError::Unavailable {
                retry_after_secs: None,
            })
        }),
        Box::new(|inv| {
            Ok(completed_receipt(
                inv,
                200,
                json!({"recovered": true}),
                true,
            ))
        }),
    ]);
    let attempt = HttpActionAttempt::new(
        def.clone(),
        binding_bytes,
        binding_hex,
        BTreeMap::from([("fx".to_owned(), "dict".to_owned())]),
        executor.clone(),
        EXEC_ID.to_owned(),
        GENERATION,
        None,
        false,
        None,
    )
    .with_transport_retry_config(3, 1);

    let node = RecoverableNode::new(
        Arc::new(attempt),
        def.config_digest(),
        NodeRecoveryPolicy::default(),
        scoped(),
        None,
    );
    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let ctx = NodeContext::new(state, ExecutionConfig::new("thread-503"), 0);
    let output = node.execute(&ctx).await.expect("recovered after 503");

    let calls = executor.calls();
    assert_eq!(calls.len(), 3);
    // Every 503 retry sent the EXACT same Invocation (attempt 0, same activation/inputs).
    assert_eq!(calls[0], calls[1]);
    assert_eq!(calls[1], calls[2]);
    assert_eq!(calls[0].attempt, 0);
    assert_eq!(output.updates["fx"]["data"], json!({"recovered": true}));
}

#[tokio::test]
async fn durable_journal_replays_completed_result_without_duplicate_rpc() {
    let def = HttpActionNodeDefinition::from_yaml(SIMPLE_GET_NODE).expect("parse");
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let (binding_bytes, binding_hex) = snapshot
        .binding_digest_for_node(&def)
        .expect("binding digest");
    let journals = scoped();

    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let ctx = NodeContext::new(state, ExecutionConfig::new("thread-crash"), 2);

    let executor = ScriptedHttpExecutor::new(vec![Box::new(|inv| {
        Ok(completed_receipt(inv, 200, json!({"once": 1}), true))
    })]);
    let make_node = || {
        let attempt = HttpActionAttempt::new(
            def.clone(),
            binding_bytes,
            binding_hex.clone(),
            BTreeMap::from([("fx".to_owned(), "dict".to_owned())]),
            executor.clone(),
            EXEC_ID.to_owned(),
            GENERATION,
            None,
            false,
            None,
        );
        RecoverableNode::new(
            Arc::new(attempt),
            def.config_digest(),
            NodeRecoveryPolicy::default(),
            journals.clone(),
            None,
        )
    };
    let out1 = make_node().execute(&ctx).await.expect("first run");
    let out2 = make_node().execute(&ctx).await.expect("replayed run");

    assert_eq!(executor.calls().len(), 1);
    assert_eq!(out1.updates["fx"], out2.updates["fx"]);
}

#[tokio::test]
async fn settings_continue_always_output_data_and_execute_once_on_class_c_failure() {
    const WEBHOOK_PIPELINE: &str = r#"state:
  webhook_payload: {type: dict, value: {"run_id": "r1"}}
  run_id: {type: str, value: "r1"}
  webhook_result: {type: dict}
entry_point: send_webhook
nodes:
  - id: send_webhook
    type: http
    revision: 2
    operation: etl_webhook.complete
    request:
      body: {kind: json, from: webhook_payload}
      idempotency_key: {from: run_id}
    response: {mode: json, accepted_statuses: [{first: 200, last: 201}], max_bytes: 65536}
    settings:
      execute_once: true
      timeout_ms: 10000
      on_error: continue
      always_output_data: true
    input: [webhook_payload, run_id]
    output: [webhook_result]
    transition: END
"#;
    const WEBHOOK_NODE: &str = r"id: send_webhook
type: http
revision: 2
operation: etl_webhook.complete
request:
  body: {kind: json, from: webhook_payload}
  idempotency_key: {from: run_id}
response: {mode: json, accepted_statuses: [{first: 200, last: 201}], max_bytes: 65536}
input: [webhook_payload, run_id]
output: [webhook_result]
transition: END
";
    let definition = PipelineDefinition::from_yaml(WEBHOOK_PIPELINE).expect("parse etl webhook");
    let snapshot = snapshot_for_yaml(WEBHOOK_PIPELINE, "send_webhook", WEBHOOK_NODE);
    let executor = ScriptedHttpExecutor::new(vec![Box::new(|inv| {
        Ok(failed_receipt(inv, "unexpected_status", false))
    })]);
    let runtimes = PipelineNodeRuntimes::default()
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_node_recovery_authority(scoped())
        .with_http_action(executor.clone(), snapshot);
    let graph = definition
        .compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
        .expect("compile");

    let mut state = State::new();
    state.insert("webhook_payload".to_owned(), json!({"run_id": "r1"}));
    state.insert("run_id".to_owned(), json!("r1"));
    let result = graph
        .invoke(state, ExecutionConfig::new("thread-webhook-continue"))
        .await
        .expect("continued");

    assert_eq!(executor.calls().len(), 1);
    assert_eq!(result.get("webhook_result"), Some(&json!({})));
    let errors = result["node_errors"].as_array().expect("node_errors array");
    assert_eq!(errors.len(), 1);
    assert_eq!(errors[0]["node"], json!("send_webhook"));
    assert_eq!(errors[0]["node_type"], json!("http"));
    assert_eq!(errors[0]["error"]["code"], json!("pipeline.http.failed"));
    assert_eq!(errors[0]["retryable"], json!(false));
}

#[tokio::test]
async fn policy_denied_is_never_continued_even_with_on_error_continue() {
    const PIPELINE: &str = r#"state:
  run_id: {type: str, value: "run-42"}
  fx: {type: dict}
entry_point: fetch_fx
nodes:
  - id: fetch_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request:
      path:
        run_id: {from: run_id}
    response: {mode: json}
    settings:
      on_error: continue
    output: [fx]
    transition: END
"#;
    let definition = PipelineDefinition::from_yaml(PIPELINE).expect("parse");
    let snapshot = snapshot_for_yaml(PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let executor = ScriptedHttpExecutor::new(vec![Box::new(|inv| {
        Ok(failed_receipt(inv, "policy_denied", false))
    })]);
    let runtimes = PipelineNodeRuntimes::default()
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_node_recovery_authority(scoped())
        .with_http_action(executor, snapshot);
    let graph = definition
        .compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
        .expect("compile");

    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let err = graph
        .invoke(state, ExecutionConfig::new("thread-policy-denied"))
        .await
        .expect_err("policy_denied must not continue");
    assert!(err.to_string().contains("pipeline.node_recovery.failed"));
}

#[test]
fn http_settings_timeout_above_30s_is_refused() {
    const OVER_TIMEOUT: &str = r"state:
  fx: {type: dict}
entry_point: fetch_fx
nodes:
  - id: fetch_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request: {}
    response: {mode: json}
    settings:
      timeout_ms: 30001
    output: [fx]
    transition: END
";
    let err = PipelineDefinition::from_yaml(OVER_TIMEOUT)
        .err()
        .expect("must refuse 30001ms");
    assert!(matches!(
        err,
        PipelineConfigurationError::NodeSettings {
            ref node,
            refusal: NodeSettingsRefusal::HttpTimeoutRange,
        } if node == "fetch_fx"
    ));
}

#[test]
fn parallel_and_map_fanout_admit_http_children_and_etl_fixtures_compile_cleanly() {
    const PARALLEL_HTTP: &str = r#"state:
  results: {type: list}
  fx: {type: dict}
  other: {type: str}
entry_point: fan
nodes:
  - id: fan
    type: parallel
    branches:
      - id: b1
        node: fetch_fx
      - id: b2
        node: keep_other
    max_concurrency: 2
    wait: all
    error_policy: fail_after_drain
    output: [results]
    transition: END
  - id: fetch_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request: {}
    response: {mode: json}
    output: [fx]
  - id: keep_other
    type: llm
    input_mapping:
      task: {type: fixed, value: "hi"}
    output: [other]
"#;
    PipelineDefinition::from_yaml(PARALLEL_HTTP)
        .expect("5d-3: parallel HTTP branch must be admitted");

    const MAP_HTTP: &str = r"state:
  items: {type: list}
  results: {type: list}
  fx: {type: dict}
entry_point: fan
nodes:
  - id: fan
    type: map
    source: items
    worker: fetch_fx
    item: item
    index: idx
    outputs: [fx]
    destination: results
    max_items: 10
    max_concurrency: 2
    transition: END
  - id: fetch_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request:
      query:
        item: {from: item}
    response: {mode: json}
    output: [fx]
";
    PipelineDefinition::from_yaml(MAP_HTTP).expect("5d-3: map HTTP worker must be admitted");

    // Verify ETL fixtures: silver_batch.yaml (`enrich_fx`) parses cleanly and
    // etl_job.yaml's `publish.send_webhook` node parses cleanly as a Parallel branch.
    let silver_batch_path = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../scripts/acceptance/etl/pipelines/silver_batch.yaml");
    let silver_batch_yaml =
        std::fs::read_to_string(&silver_batch_path).expect("read silver_batch.yaml fixture");
    let silver_batch_def = PipelineDefinition::from_yaml(&silver_batch_yaml)
        .expect("silver_batch.yaml with enrich_fx must parse cleanly");
    assert!(
        silver_batch_def.http_node_ids().contains("enrich_fx"),
        "silver_batch.yaml must declare top-level enrich_fx HTTP node"
    );

    let etl_job_path = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../scripts/acceptance/etl/pipelines/etl_job.yaml");
    let etl_job_yaml = std::fs::read_to_string(&etl_job_path).expect("read etl_job.yaml fixture");
    // Extract the exact `send_webhook` definition from `etl_job.yaml` and verify
    // it parses cleanly as a direct Parallel branch (the sibling `write_report`
    // is a `toolkit` node, still outside 5d-3 fan-out admission).
    let webhook_start = etl_job_yaml
        .find("  - id: send_webhook\n")
        .expect("send_webhook node in etl_job.yaml");
    let webhook_end = etl_job_yaml[webhook_start..]
        .find("\n  - id: compose_answer\n")
        .map(|offset| webhook_start + offset)
        .expect("compose_answer after send_webhook");
    let send_webhook_yaml = &etl_job_yaml[webhook_start..webhook_end];
    let parallel_etl_webhook = format!(
        "state:\n  webhook_payload: {{type: dict}}\n  run_id: {{type: str}}\n  publish_results: {{type: list}}\n  other: {{type: str}}\nentry_point: publish\nnodes:\n  - id: publish\n    type: parallel\n    branches:\n      - id: notify\n        node: send_webhook\n      - id: summary\n        node: keep_other\n    max_concurrency: 2\n    wait: all\n    error_policy: fail_after_drain\n    output: [publish_results]\n    transition: END\n{send_webhook_yaml}\n  - id: keep_other\n    type: llm\n    input_mapping:\n      task: {{type: fixed, value: \"hi\"}}\n    output: [other]\n"
    );
    PipelineDefinition::from_yaml(&parallel_etl_webhook)
        .expect("etl_job.yaml publish.send_webhook Parallel branch must parse cleanly");
}

#[test]
fn committed_projector_validates_http_receipt_audience_and_projects_result() {
    let def = HttpActionNodeDefinition::from_yaml(SIMPLE_GET_NODE).expect("parse");
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let (binding_bytes, binding_hex) = snapshot
        .binding_digest_for_node(&def)
        .expect("binding digest");
    let projector = HttpActionCommittedProjector::new(
        def.clone(),
        BTreeMap::from([("fx".to_owned(), "dict".to_owned())]),
        EXEC_ID.to_owned(),
        GENERATION,
    )
    .expect("projector");

    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let ctx = NodeContext::new(state, ExecutionConfig::new("thread-owner"), 3);
    let activation = NodeAttemptActivation::from_context(def.id(), def.config_digest(), &ctx)
        .expect("activation");
    let btree_state: BTreeMap<String, Value> = ctx
        .state
        .iter()
        .map(|(k, v)| (k.clone(), v.clone()))
        .collect();
    let resolved = def
        .resolve_canonical_inputs(&btree_state)
        .expect("resolve inputs");
    let visit = elitea_agent_runtime::graph::http_action::visit_id(
        "thread-owner",
        def.id(),
        3,
        binding_bytes,
    );
    let effect_id = effect_id_v3_hex(
        EXEC_ID,
        GENERATION,
        &visit,
        0,
        &binding_hex,
        &resolved.inputs_digest_hex,
    );
    let receipt = HttpActionReceiptV2 {
        schema_version: HTTP_ACTION_RECEIPT_SCHEMA.to_owned(),
        effect_id: effect_id.clone(),
        activation_id: visit,
        request_digest: "bb".repeat(32),
        binding_digest: binding_hex,
        state: HttpActionReceiptState::Completed,
        result: Some(HttpActionProjection {
            status: 200,
            content_type: Some("application/json".to_owned()),
            byte_length: 12,
            data: HttpActionData::Json {
                value: json!({"projected": true}),
            },
        }),
        failure_code: None,
    };
    let receipt_wire = serde_json::to_vec(&receipt).expect("serialize receipt");
    let receipt_sha = sha256_hex(&receipt_wire);

    let proof = NodeRecoveryOwnerProof {
        schema: "elitea.pipeline.node-recovery-owner-proof.v1".to_owned(),
        kind: NodeRecoveryOwnerProofKind::CommittedResult,
        execution_id: EXEC_ID.to_owned(),
        generation: GENERATION,
        activation_id: "11".repeat(32),
        attempt: 1,
        expected_revision: 2,
        effect_id: effect_id.clone(),
        owner_receipt_sha256: receipt_sha.clone(),
        result_ref: Some(NodeRecoveryResultReference {
            content_id: effect_id,
            immutable_version: receipt_sha.clone(),
            digest_sha256: receipt_sha,
            byte_length: receipt_wire.len() as u64,
            media_type: "application/json".to_owned(),
            required_grant_audience: HTTP_RECEIPT_AUDIENCE.to_owned(),
        }),
        owner_receipt_ref: None,
    };
    let authority = NodeAttemptAuthority::for_test_owner_projection(
        &activation,
        [0x22; 32],
        1,
        [0x33; 32],
        [0x44; 32],
    );

    let projected = projector
        .project_committed_result(&ctx, &authority, &proof, &receipt_wire)
        .expect("project committed result");
    assert_eq!(projected.updates["fx"]["data"], json!({"projected": true}));

    // Wrong audience must fail closed with AuthorizationDenied.
    let mut bad_proof = proof;
    bad_proof
        .result_ref
        .as_mut()
        .expect("ref")
        .required_grant_audience = "wrong.audience.v1".to_owned();
    let Err(err) = projector.project_committed_result(&ctx, &authority, &bad_proof, &receipt_wire)
    else {
        panic!("wrong audience must fail");
    };
    assert_eq!(err.class, NodeFailureClass::AuthorizationDenied);
}

#[tokio::test]
async fn class_i_never_retries_non_transient_or_unknown_failed_receipt_codes() {
    const RETRY_PIPELINE: &str = r#"state:
  run_id: {type: str, value: "run-42"}
  fx: {type: dict}
entry_point: fetch_fx
nodes:
  - id: fetch_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request:
      path:
        run_id: {from: run_id}
    response:
      mode: json
      accepted_statuses:
        - {first: 200, last: 200}
      max_bytes: 16384
    settings:
      retry_on_fail: true
      max_tries: 3
      wait_between_tries_ms: 100
      timeout_ms: 5000
    output: [fx]
    transition: END
"#;
    let definition = PipelineDefinition::from_yaml(RETRY_PIPELINE).expect("parse pipeline");
    let snapshot = snapshot_for_yaml(RETRY_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);

    for non_retryable_code in [
        "redirect_refused",
        "response_too_large",
        "invalid_response",
        "inputs_too_large",
        "future_unknown_code",
    ] {
        let code_owned = non_retryable_code.to_owned();
        let executor = ScriptedHttpExecutor::new(vec![Box::new(move |inv| {
            Ok(failed_receipt(inv, &code_owned, true))
        })]);
        let runtimes = PipelineNodeRuntimes::default()
            .with_execution_id(EXEC_ID)
            .with_execution_generation(GENERATION)
            .with_node_recovery_authority(scoped())
            .with_http_action(executor.clone(), snapshot.clone());
        let graph = definition
            .compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
            .expect("compile");
        let mut state = State::new();
        state.insert("run_id".to_owned(), json!("run-42"));
        let thread_id = format!("thread-no-retry-{non_retryable_code}");
        let _ = graph
            .invoke(state, ExecutionConfig::new(&thread_id))
            .await
            .expect_err("non-transient failure must fail");
        assert_eq!(
            executor.calls().len(),
            1,
            "code {non_retryable_code} must not retry on Class I"
        );
    }

    for transient_code in ["dependency_unavailable", "rate_limited", "timeout"] {
        let code_owned = transient_code.to_owned();
        let executor = ScriptedHttpExecutor::new(vec![
            Box::new(move |inv| Ok(failed_receipt(inv, &code_owned, true))),
            Box::new(|inv| Ok(completed_receipt(inv, 200, json!({"ok": true}), true))),
        ]);
        let runtimes = PipelineNodeRuntimes::default()
            .with_execution_id(EXEC_ID)
            .with_execution_generation(GENERATION)
            .with_node_recovery_authority(scoped())
            .with_http_action(executor.clone(), snapshot.clone());
        let graph = definition
            .compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
            .expect("compile");
        let mut state = State::new();
        state.insert("run_id".to_owned(), json!("run-42"));
        let thread_id = format!("thread-retry-{transient_code}");
        let out = graph
            .invoke(state, ExecutionConfig::new(&thread_id))
            .await
            .expect("transient Class I failure must retry and succeed");
        let calls = executor.calls();
        assert_eq!(calls.len(), 2, "code {transient_code} should retry once");
        assert_eq!(calls[0].attempt, 0);
        assert_eq!(calls[1].attempt, 1);
        assert_eq!(out["fx"]["data"], json!({"ok": true}));
    }
}

#[tokio::test]
async fn rpc_timeout_after_execution_deadline_emits_valid_attempt_timeout_reconcile_receipt() {
    let def = HttpActionNodeDefinition::from_yaml(SIMPLE_GET_NODE).expect("parse");
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let (binding_bytes, binding_hex) = snapshot
        .binding_digest_for_node(&def)
        .expect("binding digest");

    // Execution deadline expires while the in-flight RPC returns Timeout.
    let deadline = tokio::time::Instant::now() + Duration::from_millis(25);
    let executor = ScriptedHttpExecutor::new(vec![Box::new(move |_| {
        std::thread::sleep(Duration::from_millis(40));
        Err(HttpActionRpcError::Timeout)
    })]);
    let attempt = HttpActionAttempt::new(
        def.clone(),
        binding_bytes,
        binding_hex,
        BTreeMap::from([("fx".to_owned(), "dict".to_owned())]),
        executor,
        EXEC_ID.to_owned(),
        GENERATION,
        Some(5_000),
        false,
        Some(deadline),
    );
    let node = RecoverableNode::new(
        Arc::new(attempt),
        def.config_digest(),
        NodeRecoveryPolicy::default(),
        scoped(),
        None,
    );
    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let ctx = NodeContext::new(state, ExecutionConfig::new("thread-deadline-timeout"), 0);
    let output = node.execute(&ctx).await.expect("reconcile interrupt");
    let Some(Interrupt::Dynamic {
        data: Some(data), ..
    }) = output.interrupt
    else {
        panic!(
            "expected dynamic reconcile interrupt, got {:?}",
            output.interrupt
        );
    };
    let receipt: super::node_recovery_receipt::NodeRecoveryRequiredReceipt =
        serde_json::from_value(data["receipt"].clone()).expect("decode recovery receipt");
    assert!(receipt.validate(), "receipt must pass validate()");
    assert_eq!(receipt.failure_class, NodeFailureClass::AttemptTimeout);
    assert!(matches!(
        receipt.replay_safety,
        elitea_agent_runtime::graph::node_recovery::ReplaySafety::UnknownExternalEffect { .. }
    ));
}

#[tokio::test]
async fn class_i_three_try_retry_succeeds_on_attempt_three() {
    const RETRY3_PIPELINE: &str = r#"state:
  run_id: {type: str, value: "run-42"}
  fx: {type: dict}
entry_point: fetch_fx
nodes:
  - id: fetch_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request:
      path:
        run_id: {from: run_id}
    response:
      mode: json
      accepted_statuses:
        - {first: 200, last: 200}
      max_bytes: 16384
    settings:
      retry_on_fail: true
      max_tries: 3
      wait_between_tries_ms: 100
      timeout_ms: 5000
    output: [fx]
    transition: END
"#;
    let definition = PipelineDefinition::from_yaml(RETRY3_PIPELINE).expect("parse");
    let snapshot = snapshot_for_yaml(RETRY3_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let executor = ScriptedHttpExecutor::new(vec![
        Box::new(|inv| Ok(uncertain_receipt(inv, true))),
        Box::new(|inv| Ok(failed_receipt(inv, "timeout", true))),
        Box::new(|inv| Ok(completed_receipt(inv, 200, json!({"try": 3}), true))),
    ]);
    let runtimes = PipelineNodeRuntimes::default()
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_node_recovery_authority(scoped())
        .with_http_action(executor.clone(), snapshot);
    let graph = definition
        .compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
        .expect("compile");

    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let out = graph
        .invoke(state, ExecutionConfig::new("thread-http-retry-3"))
        .await
        .expect("3-try Class I must succeed on attempt 3");

    let calls = executor.calls();
    assert_eq!(calls.len(), 3);
    assert_eq!(calls[0].attempt, 0);
    assert_eq!(calls[1].attempt, 1);
    assert_eq!(calls[2].attempt, 2);
    assert_eq!(out["fx"]["data"], json!({"try": 3}));
}

#[tokio::test]
async fn class_i_two_try_exhaustion_continues_without_ledger_error() {
    const EXHAUST_PIPELINE: &str = r#"state:
  run_id: {type: str, value: "run-42"}
  fx: {type: dict}
entry_point: fetch_fx
nodes:
  - id: fetch_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request:
      path:
        run_id: {from: run_id}
    response:
      mode: json
      accepted_statuses:
        - {first: 200, last: 200}
      max_bytes: 16384
    settings:
      retry_on_fail: true
      max_tries: 2
      wait_between_tries_ms: 100
      on_error: continue
      always_output_data: true
    output: [fx]
    transition: END
"#;
    let definition = PipelineDefinition::from_yaml(EXHAUST_PIPELINE).expect("parse");
    let snapshot = snapshot_for_yaml(EXHAUST_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let executor = ScriptedHttpExecutor::new(vec![
        Box::new(|inv| Ok(uncertain_receipt(inv, true))),
        Box::new(|inv| Ok(uncertain_receipt(inv, true))),
    ]);
    let runtimes = PipelineNodeRuntimes::default()
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_node_recovery_authority(scoped())
        .with_http_action(executor.clone(), snapshot);
    let graph = definition
        .compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
        .expect("compile");

    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let out = graph
        .invoke(state, ExecutionConfig::new("thread-http-exhaust-continue"))
        .await
        .expect("2-try exhaustion with on_error: continue must settle cleanly");

    let calls = executor.calls();
    assert_eq!(calls.len(), 2);
    assert_eq!(calls[0].attempt, 0);
    assert_eq!(calls[1].attempt, 1);
    assert_eq!(out.get("fx"), Some(&json!({})));
    let errors = out["node_errors"].as_array().expect("node_errors array");
    assert_eq!(errors.len(), 1);
    assert_eq!(errors[0]["node"], json!("fetch_fx"));
}

#[tokio::test]
async fn class_i_attempt_two_rpc_timeout_reconciles_with_attempt_two_effect_id() {
    let def = HttpActionNodeDefinition::from_yaml(SIMPLE_GET_NODE).expect("parse");
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let (binding_bytes, binding_hex) = snapshot
        .binding_digest_for_node(&def)
        .expect("binding digest");
    let executor = ScriptedHttpExecutor::new(vec![
        Box::new(|inv| Ok(uncertain_receipt(inv, true))),
        Box::new(|_| Err(HttpActionRpcError::Timeout)),
    ]);
    let attempt = HttpActionAttempt::new(
        def.clone(),
        binding_bytes,
        binding_hex,
        BTreeMap::from([("fx".to_owned(), "dict".to_owned())]),
        executor.clone(),
        EXEC_ID.to_owned(),
        GENERATION,
        Some(5_000),
        true,
        None,
    );
    let settings = elitea_agent_runtime::graph::node_settings::NodeSettings::parse(
        serde_yaml_ng::from_str("retry_on_fail: true\nmax_tries: 3\nwait_between_tries_ms: 100\n")
            .expect("yaml"),
    )
    .expect("settings");
    let policy = settings.to_recovery_policy().expect("policy");
    let node = RecoverableNode::new(
        Arc::new(attempt),
        def.config_digest(),
        policy,
        scoped(),
        None,
    );

    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let ctx = NodeContext::new(
        state,
        ExecutionConfig::new("thread-http-attempt2-timeout"),
        0,
    );
    let output = node.execute(&ctx).await.expect("reconcile interrupt");

    let calls = executor.calls();
    assert_eq!(calls.len(), 2);
    assert_eq!(calls[0].attempt, 0);
    assert_eq!(calls[1].attempt, 1);

    let Some(Interrupt::Dynamic {
        data: Some(data), ..
    }) = output.interrupt
    else {
        panic!("expected dynamic reconcile interrupt");
    };
    let receipt: super::node_recovery_receipt::NodeRecoveryRequiredReceipt =
        serde_json::from_value(data["receipt"].clone()).expect("decode recovery receipt");
    assert!(receipt.validate(), "receipt must pass validate()");
    assert_eq!(receipt.failure_class, NodeFailureClass::AttemptTimeout);
    let expected_effect_attempt2 = elitea_agent_runtime::graph::http_action::effect_id_v3(
        EXEC_ID,
        GENERATION,
        &calls[1].activation_id,
        1,
        &calls[1].binding_digest,
        &calls[1].inputs_digest,
    );
    assert_eq!(
        receipt.replay_safety,
        elitea_agent_runtime::graph::node_recovery::ReplaySafety::UnknownExternalEffect {
            effect_id: expected_effect_attempt2
        }
    );
}

struct HangingHttpExecutor {
    entered: Arc<tokio::sync::Notify>,
}

#[async_trait]
impl PipelineHttpActionExecutor for HangingHttpExecutor {
    async fn execute(
        &self,
        _invocation: &HttpActionInvocationV3,
        _call_timeout: Duration,
    ) -> Result<HttpActionRpcResponse, HttpActionRpcError> {
        self.entered.notify_one();
        std::future::pending().await
    }
}

#[tokio::test]
async fn recovering_started_after_deadline_emits_valid_reconcile_receipt_and_never_continues() {
    let def = HttpActionNodeDefinition::from_yaml(SIMPLE_GET_NODE).expect("parse");
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let (binding_bytes, binding_hex) = snapshot
        .binding_digest_for_node(&def)
        .expect("binding digest");
    let journals = scoped();

    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let ctx = NodeContext::new(
        state.clone(),
        ExecutionConfig::new("thread-crash-deadline"),
        0,
    );

    // Worker 1 starts attempt 1 (durably writing AttemptStarted / Running) and crashes mid-RPC.
    let entered = Arc::new(tokio::sync::Notify::new());
    let attempt1 = HttpActionAttempt::new(
        def.clone(),
        binding_bytes,
        binding_hex.clone(),
        BTreeMap::from([("fx".to_owned(), "dict".to_owned())]),
        Arc::new(HangingHttpExecutor {
            entered: Arc::clone(&entered),
        }),
        EXEC_ID.to_owned(),
        GENERATION,
        Some(5_000),
        false,
        None,
    );
    let node1 = RecoverableNode::new(
        Arc::new(attempt1),
        def.config_digest(),
        NodeRecoveryPolicy::default(),
        journals.clone(),
        None,
    );
    let worker1 = tokio::spawn(async move {
        let _ = node1.execute(&ctx).await;
    });
    entered.notified().await;
    worker1.abort();
    let _ = worker1.await;

    // Worker 2 recovers the Running attempt after execution_deadline has already elapsed.
    let executor2 = ScriptedHttpExecutor::new(vec![]);
    let expired = tokio::time::Instant::now()
        .checked_sub(Duration::from_millis(10))
        .unwrap_or_else(tokio::time::Instant::now);
    let attempt2 = HttpActionAttempt::new(
        def.clone(),
        binding_bytes,
        binding_hex.clone(),
        BTreeMap::from([("fx".to_owned(), "dict".to_owned())]),
        executor2.clone(),
        EXEC_ID.to_owned(),
        GENERATION,
        Some(5_000),
        false,
        Some(expired),
    );
    let settings_continue = elitea_agent_runtime::graph::node_settings::NodeSettings::parse(
        serde_yaml_ng::from_str("on_error: continue\nalways_output_data: true\n").expect("yaml"),
    )
    .expect("settings");
    let policy_continue = settings_continue.to_recovery_policy().expect("policy");
    let node2 = RecoverableNode::new(
        Arc::new(attempt2),
        def.config_digest(),
        policy_continue,
        journals,
        None,
    );
    let ctx2 = NodeContext::new(state, ExecutionConfig::new("thread-crash-deadline"), 0);
    let output = node2.execute(&ctx2).await.expect("reconcile interrupt");
    assert!(
        executor2.calls().is_empty(),
        "must not dispatch after deadline"
    );

    let Some(Interrupt::Dynamic {
        data: Some(data), ..
    }) = output.interrupt
    else {
        panic!("expected dynamic reconcile interrupt");
    };
    let receipt: super::node_recovery_receipt::NodeRecoveryRequiredReceipt =
        serde_json::from_value(data["receipt"].clone()).expect("decode recovery receipt");
    assert!(receipt.validate(), "receipt must pass validate()");
    assert_eq!(receipt.failure_class, NodeFailureClass::AttemptTimeout);
    assert!(matches!(
        receipt.replay_safety,
        elitea_agent_runtime::graph::node_recovery::ReplaySafety::UnknownExternalEffect { .. }
    ));
}

#[tokio::test]
async fn post_dispatch_auth_denied_after_unavailable_reconciles_with_unknown_external_effect() {
    let def = HttpActionNodeDefinition::from_yaml(SIMPLE_GET_NODE).expect("parse");
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let (binding_bytes, binding_hex) = snapshot
        .binding_digest_for_node(&def)
        .expect("binding digest");
    let executor = ScriptedHttpExecutor::new(vec![
        Box::new(|_| {
            Err(HttpActionRpcError::Unavailable {
                retry_after_secs: None,
            })
        }),
        Box::new(|_| Err(HttpActionRpcError::AuthenticationDenied)),
    ]);
    let attempt = HttpActionAttempt::new(
        def.clone(),
        binding_bytes,
        binding_hex,
        BTreeMap::from([("fx".to_owned(), "dict".to_owned())]),
        executor.clone(),
        EXEC_ID.to_owned(),
        GENERATION,
        Some(5_000),
        false,
        None,
    )
    .with_transport_retry_config(2, 1);
    let node = RecoverableNode::new(
        Arc::new(attempt),
        def.config_digest(),
        NodeRecoveryPolicy::default(),
        scoped(),
        None,
    );
    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let ctx = NodeContext::new(state, ExecutionConfig::new("thread-post-dispatch-auth"), 0);
    let output = node.execute(&ctx).await.expect("reconcile interrupt");

    let calls = executor.calls();
    assert_eq!(calls.len(), 2);
    let Some(Interrupt::Dynamic {
        data: Some(data), ..
    }) = output.interrupt
    else {
        panic!("expected dynamic reconcile interrupt");
    };
    let receipt: super::node_recovery_receipt::NodeRecoveryRequiredReceipt =
        serde_json::from_value(data["receipt"].clone()).expect("decode recovery receipt");
    assert!(receipt.validate(), "receipt must pass validate()");
    assert_eq!(receipt.failure_class, NodeFailureClass::Unknown);
    let expected_effect = elitea_agent_runtime::graph::http_action::effect_id_v3(
        EXEC_ID,
        GENERATION,
        &calls[0].activation_id,
        0,
        &calls[0].binding_digest,
        &calls[0].inputs_digest,
    );
    assert_eq!(
        receipt.replay_safety,
        elitea_agent_runtime::graph::node_recovery::ReplaySafety::UnknownExternalEffect {
            effect_id: expected_effect
        }
    );
}

#[derive(Default)]
struct HttpFanoutMemoryAppender(tokio::sync::Mutex<Vec<Checkpoint>>);

fn same_http_checkpoint(left: &Checkpoint, right: &Checkpoint) -> bool {
    serde_json::to_value(left).ok() == serde_json::to_value(right).ok()
}

#[async_trait]
impl Checkpointer for HttpFanoutMemoryAppender {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        let mut rows = self.0.lock().await;
        if let Some(existing) = rows
            .iter()
            .find(|row| row.checkpoint_id == checkpoint.checkpoint_id)
        {
            return if same_http_checkpoint(existing, checkpoint) {
                Ok(existing.checkpoint_id.clone())
            } else {
                Err(GraphError::CheckpointError("immutable conflict".to_owned()))
            };
        }
        rows.push(checkpoint.clone());
        Ok(checkpoint.checkpoint_id.clone())
    }
    async fn load(&self, thread: &str) -> Result<Option<Checkpoint>, GraphError> {
        Ok(self
            .0
            .lock()
            .await
            .iter()
            .rev()
            .find(|row| row.thread_id == thread)
            .cloned())
    }
    async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
        Ok(self
            .0
            .lock()
            .await
            .iter()
            .find(|row| row.checkpoint_id == id)
            .cloned())
    }
    async fn list(&self, thread: &str) -> Result<Vec<Checkpoint>, GraphError> {
        Ok(self
            .0
            .lock()
            .await
            .iter()
            .filter(|row| row.thread_id == thread)
            .cloned()
            .collect())
    }
    async fn delete(&self, thread: &str) -> Result<(), GraphError> {
        self.0.lock().await.retain(|row| row.thread_id != thread);
        Ok(())
    }
}

#[async_trait]
impl ParallelCheckpointAppender for HttpFanoutMemoryAppender {
    async fn append_after(
        &self,
        expected: Option<&Checkpoint>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        let latest = self.load(&candidate.thread_id).await?;
        let matches = match (expected, latest.as_ref()) {
            (Some(expected), Some(latest)) => same_http_checkpoint(expected, latest),
            (None, None) => true,
            _ => false,
        };
        if !matches
            && latest.as_ref().map(|row| &row.checkpoint_id) != Some(&candidate.checkpoint_id)
        {
            return Err(GraphError::CheckpointError("parent conflict".to_owned()));
        }
        self.save(candidate).await
    }
}

#[derive(Default)]
struct HttpChildJournalFactory {
    stores: tokio::sync::Mutex<HashMap<String, Arc<HttpFanoutMemoryAppender>>>,
}

#[async_trait]
impl NodeRecoveryFactory for HttpChildJournalFactory {
    async fn open(
        &self,
        activation: &NodeAttemptActivation,
        policy: &NodeRecoveryPolicy,
    ) -> Result<NodeAttemptJournal, GraphError> {
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(b"test.http-fanout.node-journal.v1\0");
        hash.update(activation.root_thread_id.as_bytes());
        hash.update(b"\0");
        hash.update(activation.node_id.as_bytes());
        hash.update(&activation.step.to_be_bytes());
        hash.update(&activation.node_digest);
        hash.update(&activation.input_digest);
        if let Some(visit) = &activation.visit {
            hash.update(visit);
        }
        let mut activation_id = [0_u8; 32];
        activation_id.copy_from_slice(hash.finish().as_ref());
        let journal_thread = format!("n1:{}", URL_SAFE_NO_PAD.encode(activation_id));
        let store = Arc::clone(
            self.stores
                .lock()
                .await
                .entry(journal_thread.clone())
                .or_insert_with(|| Arc::new(HttpFanoutMemoryAppender::default())),
        );
        Ok(NodeAttemptJournal::bound(
            store,
            Arc::new(TestStateWriterLease::current()),
            journal_thread,
            activation_id,
            policy.clone(),
        ))
    }
}

#[derive(Default)]
struct HttpFanoutAuthority {
    parent: HttpFanoutMemoryAppender,
    child_stores: tokio::sync::Mutex<HashMap<String, Arc<MemoryCheckpointer>>>,
    child_journals: Mutex<HashMap<String, Arc<HttpChildJournalFactory>>>,
}

#[async_trait]
impl Checkpointer for HttpFanoutAuthority {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        self.parent.save(checkpoint).await
    }
    async fn load(&self, thread: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.parent.load(thread).await
    }
    async fn load_by_id(&self, id: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.parent.load_by_id(id).await
    }
    async fn list(&self, thread: &str) -> Result<Vec<Checkpoint>, GraphError> {
        self.parent.list(thread).await
    }
    async fn delete(&self, thread: &str) -> Result<(), GraphError> {
        self.parent.delete(thread).await
    }
}

#[async_trait]
impl ParallelCheckpointAppender for HttpFanoutAuthority {
    async fn append_after(
        &self,
        expected: Option<&Checkpoint>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        self.parent.append_after(expected, candidate).await
    }
}

#[async_trait]
impl ParallelChildCheckpointerFactory for HttpFanoutAuthority {
    fn child_origin(&self, _: &ParallelActivation) -> Result<ParallelChildOrigin, GraphError> {
        Ok(ParallelChildOrigin {
            execution_id: EXEC_ID.to_owned(),
            generation: GENERATION,
        })
    }

    fn branch_thread_id(
        &self,
        activation: &ParallelActivation,
        branch: &ParallelBranchDefinition,
        ordinal: usize,
        input_digest: &[u8; 32],
        origin: &ParallelChildOrigin,
    ) -> Result<String, GraphError> {
        let prefix = if activation.map.is_some() {
            "m1:"
        } else {
            "p1:"
        };
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(prefix.as_bytes());
        hash.update(activation.root_thread_id.as_bytes());
        hash.update(activation.node_id.as_bytes());
        hash.update(&activation.step.to_be_bytes());
        hash.update(branch.id().as_bytes());
        hash.update(branch.node().as_bytes());
        hash.update(&ordinal.to_be_bytes());
        hash.update(input_digest);
        hash.update(origin.execution_id.as_bytes());
        Ok(format!("{prefix}{}", URL_SAFE_NO_PAD.encode(hash.finish())))
    }

    async fn for_branch(
        &self,
        activation: &ParallelActivation,
        branch: &ParallelBranchDefinition,
        ordinal: usize,
        input_digest: &[u8; 32],
        origin: &ParallelChildOrigin,
    ) -> Result<ParallelChildCheckpoint, GraphError> {
        let thread_id = self.branch_thread_id(activation, branch, ordinal, input_digest, origin)?;
        let store = Arc::clone(
            self.child_stores
                .lock()
                .await
                .entry(thread_id.clone())
                .or_insert_with(|| Arc::new(MemoryCheckpointer::new())),
        );
        let journals = Arc::clone(
            self.child_journals
                .lock()
                .expect("journals")
                .entry(thread_id.clone())
                .or_insert_with(|| Arc::new(HttpChildJournalFactory::default())),
        );
        Ok(ParallelChildCheckpoint {
            admitted_threads: BTreeSet::from([thread_id.clone()]),
            thread_id,
            checkpointer: store,
            parallel_authority: None,
            node_recovery: Some(journals),
            tool_pipelines: None,
        })
    }
}

impl ParallelCheckpointAuthority for HttpFanoutAuthority {}

#[derive(Default)]
struct RecordingScopeRegistrar {
    registrations: Mutex<Vec<Value>>,
    next_id: AtomicUsize,
}

impl RecordingScopeRegistrar {
    fn registrations(&self) -> Vec<Value> {
        self.registrations.lock().expect("registrations").clone()
    }
}

#[async_trait]
impl SavedChildScopeRegistrar for RecordingScopeRegistrar {
    async fn register_scope(
        &self,
        registration_json: Vec<u8>,
    ) -> Result<SavedChildScopeRef, HttpActionError> {
        let parsed: Value = serde_json::from_slice(&registration_json)
            .map_err(|_| HttpActionError::InvalidInput)?;
        self.registrations
            .lock()
            .expect("registrations")
            .push(parsed);
        let seq = self.next_id.fetch_add(1, Ordering::SeqCst) + 1;
        let scope_id = sha256_hex(format!("scope-{seq}").as_bytes());
        let digest_sha256 = sha256_hex(&registration_json);
        Ok(SavedChildScopeRef {
            scope_id,
            revision: 1,
            digest_sha256,
        })
    }
}

struct DynamicHttpExecutor {
    calls: Mutex<Vec<HttpActionInvocationV3>>,
    handler: ScriptedResponse,
}

impl DynamicHttpExecutor {
    fn new(
        handler: impl Fn(&HttpActionInvocationV3) -> Result<HttpActionRpcResponse, HttpActionRpcError>
        + Send
        + Sync
        + 'static,
    ) -> Arc<Self> {
        Arc::new(Self {
            calls: Mutex::new(Vec::new()),
            handler: Box::new(handler),
        })
    }

    fn calls(&self) -> Vec<HttpActionInvocationV3> {
        self.calls.lock().expect("calls").clone()
    }
}

#[async_trait]
impl PipelineHttpActionExecutor for DynamicHttpExecutor {
    async fn execute(
        &self,
        invocation: &HttpActionInvocationV3,
        _call_timeout: Duration,
    ) -> Result<HttpActionRpcResponse, HttpActionRpcError> {
        self.calls.lock().expect("calls").push(invocation.clone());
        (self.handler)(invocation)
    }
}

fn snapshot_for_nodes(yaml: &str, nodes: &[(&str, &str)]) -> Arc<HttpActionFrozenSnapshotV2> {
    let instructions_digest = sha256_hex(yaml.as_bytes());
    let mut frozen_nodes = Vec::with_capacity(nodes.len());
    for (node_id, node_yaml) in nodes {
        let def = HttpActionNodeDefinition::from_yaml(node_yaml).expect("parse http node");
        let wire = def.template_wire();
        let template_digest = sha256_hex(&wire);
        frozen_nodes.push(HttpActionFrozenNodeV2 {
            node_id: (*node_id).to_owned(),
            operation: def.operation().to_owned(),
            template_wire_b64: base64::engine::general_purpose::STANDARD.encode(&wire),
            template_digest,
            binding_digest: String::new(),
            output: def.output_keys().to_vec(),
            transition: def.transition().map(str::to_owned),
        });
    }
    let mut snapshot = HttpActionFrozenSnapshotV2 {
        schema_version: HTTP_ACTION_SNAPSHOT_SCHEMA.to_owned(),
        application_id: ApplicationId::from_test_number(31),
        version_id: ApplicationVersionId::from_test_number(41),
        instructions_digest,
        nodes: frozen_nodes,
    };
    for i in 0..snapshot.nodes.len() {
        let digest = frozen_binding_digest(&snapshot, &snapshot.nodes[i]);
        snapshot.nodes[i].binding_digest = digest;
    }
    Arc::new(snapshot)
}

/// T-5D Case 17: 2 Map children calling the same HTTP node produce distinct
/// `thread_id` (`m1:`), distinct `activation_id`, distinct `scope_ref`, and
/// distinct `effect_id` with zero collision.
#[tokio::test]
async fn t5d_case_17_map_two_items_same_http_node_distinct_activation_and_scope_ref_no_collision() {
    const MAP_HTTP_NODE: &str = r"id: call_api
type: http
revision: 2
operation: fx_reference.rates
request:
  query:
    item: {from: item}
response: {mode: json}
output: [fx]
";
    const MAP_PIPELINE: &str = r"state:
  items: {type: list}
  results: {type: list}
  fx: {type: dict}
entry_point: fan
nodes:
  - id: fan
    type: map
    source: items
    worker: call_api
    item: item
    index: idx
    outputs: [fx]
    destination: results
    max_items: 4
    max_concurrency: 2
    transition: END
  - id: call_api
    type: http
    revision: 2
    operation: fx_reference.rates
    request:
      query:
        item: {from: item}
    response: {mode: json}
    output: [fx]
";
    let snapshot = snapshot_for_nodes(MAP_PIPELINE, &[("call_api", MAP_HTTP_NODE)]);
    let registrar = Arc::new(RecordingScopeRegistrar::default());
    let executor = DynamicHttpExecutor::new(|inv| {
        let raw_inputs = base64::engine::general_purpose::STANDARD
            .decode(&inv.inputs_b64)
            .expect("decode inputs");
        let parsed: Value = serde_json::from_slice(&raw_inputs).expect("json inputs");
        let item = parsed["query"]["item"].as_str().unwrap_or("").to_owned();
        Ok(completed_receipt(inv, 200, json!({"echo": item}), true))
    });
    let authority = Arc::new(HttpFanoutAuthority::default());
    let binding = ParallelCompilerBinding::for_tests(
        authority.clone(),
        tokio::time::Instant::now() + Duration::from_secs(30),
        None,
    );
    let root_identity = SavedChildRootIdentity {
        application_id: ApplicationId::from_test_number(31),
        version_id: ApplicationVersionId::from_test_number(41),
        frozen_definition_sha256: "11".repeat(32),
    };
    let runtimes = PipelineNodeRuntimes::default()
        .with_parallel(binding)
        .with_node_recovery_authority(Arc::new(HttpChildJournalFactory::default()))
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_http_action(executor.clone(), snapshot)
        .with_saved_child_registrar(registrar.clone())
        .with_root_source_identity(root_identity);

    let def = PipelineDefinition::from_yaml(MAP_PIPELINE).expect("parse map pipeline");
    let graph = def
        .compile_with_runtime("map_http_test", authority, None, &runtimes)
        .expect("compile map HTTP pipeline");

    let mut initial = State::new();
    initial.insert("items".to_owned(), json!(["alpha", "beta"]));
    let final_state = graph
        .invoke(initial, ExecutionConfig::new("root-map-http"))
        .await
        .expect("execute map HTTP pipeline");

    let calls = executor.calls();
    assert_eq!(
        calls.len(),
        2,
        "expected 2 HTTP invocations for 2 Map items"
    );
    assert_ne!(calls[0].thread_id, calls[1].thread_id);
    assert!(calls[0].thread_id.starts_with("m1:") && !calls[0].thread_id.contains('/'));
    assert!(calls[1].thread_id.starts_with("m1:") && !calls[1].thread_id.contains('/'));
    assert_ne!(calls[0].activation_id, calls[1].activation_id);
    assert_ne!(calls[0].scope_ref, calls[1].scope_ref);
    assert!(calls[0].scope_ref.is_some());
    assert!(calls[1].scope_ref.is_some());
    let effect0 = effect_id_v3_hex(
        EXEC_ID,
        GENERATION,
        &calls[0].activation_id,
        calls[0].attempt,
        &calls[0].binding_digest,
        &calls[0].inputs_digest,
    );
    let effect1 = effect_id_v3_hex(
        EXEC_ID,
        GENERATION,
        &calls[1].activation_id,
        calls[1].attempt,
        &calls[1].binding_digest,
        &calls[1].inputs_digest,
    );
    assert_ne!(
        effect0, effect1,
        "Map children must produce distinct effect_ids"
    );

    let regs = registrar.registrations();
    assert_eq!(regs.len(), 2);
    for reg in &regs {
        assert_eq!(reg["family"]["kind"], "map_item");
        assert_eq!(reg["family"]["owned_node_id"], "call_api");
        assert_eq!(reg["purposes"], json!(["nested_http"]));
    }

    let results = final_state["results"].as_array().expect("results list");
    assert_eq!(results.len(), 2);
    assert_eq!(results[0]["status"], "succeeded");
    assert_eq!(results[0]["outputs"]["fx"]["data"]["echo"], "alpha");
    assert_eq!(results[1]["status"], "succeeded");
    assert_eq!(results[1]["outputs"]["fx"]["data"]["echo"], "beta");
}

/// T-5D Case 18: an uncertain Class C HTTP effect inside a Parallel branch stops
/// ONLY that child (`graph.node_recovery.child_effect_unknown`, 0 retries) while
/// its sibling branch completes normally.
#[tokio::test]
async fn t5d_case_18_parallel_child_uncertain_class_c_stops_only_that_child_while_sibling_continues()
 {
    const WEBHOOK_NODE: &str = r"id: send_webhook
type: http
revision: 2
operation: etl_webhook.complete
request: {}
response: {mode: json}
output: [hook_out]
";
    const FX_NODE: &str = r"id: fetch_fx
type: http
revision: 2
operation: fx_reference.rates
request: {}
response: {mode: json}
output: [fx_out]
";
    const PARALLEL_PIPELINE: &str = r"state:
  publish_results: {type: list}
  hook_out: {type: dict}
  fx_out: {type: dict}
entry_point: publish
nodes:
  - id: publish
    type: parallel
    branches:
      - id: notify
        node: send_webhook
      - id: rates
        node: fetch_fx
    max_concurrency: 2
    wait: all
    on_error: continue
    join: append
    output: [publish_results]
    transition: END
  - id: send_webhook
    type: http
    revision: 2
    operation: etl_webhook.complete
    request: {}
    response: {mode: json}
    output: [hook_out]
  - id: fetch_fx
    type: http
    revision: 2
    operation: fx_reference.rates
    request: {}
    response: {mode: json}
    output: [fx_out]
";
    let snapshot = snapshot_for_nodes(
        PARALLEL_PIPELINE,
        &[("send_webhook", WEBHOOK_NODE), ("fetch_fx", FX_NODE)],
    );
    let registrar = Arc::new(RecordingScopeRegistrar::default());
    let executor = DynamicHttpExecutor::new(|inv| {
        if inv.node_id == "send_webhook" {
            // Class C POST uncertain -> retryable: false, must stop only this child!
            Ok(uncertain_receipt(inv, false))
        } else {
            Ok(completed_receipt(inv, 200, json!({"USD": 1.0}), true))
        }
    });
    let authority = Arc::new(HttpFanoutAuthority::default());
    let binding = ParallelCompilerBinding::for_tests(
        authority.clone(),
        tokio::time::Instant::now() + Duration::from_secs(30),
        None,
    );
    let root_identity = SavedChildRootIdentity {
        application_id: ApplicationId::from_test_number(31),
        version_id: ApplicationVersionId::from_test_number(41),
        frozen_definition_sha256: "22".repeat(32),
    };
    let runtimes = PipelineNodeRuntimes::default()
        .with_parallel(binding)
        .with_node_recovery_authority(Arc::new(HttpChildJournalFactory::default()))
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_http_action(executor.clone(), snapshot)
        .with_saved_child_registrar(registrar.clone())
        .with_root_source_identity(root_identity);

    let def = PipelineDefinition::from_yaml(PARALLEL_PIPELINE).expect("parse parallel pipeline");
    let graph = def
        .compile_with_runtime("parallel_http_uncertain", authority, None, &runtimes)
        .expect("compile parallel HTTP pipeline");

    let final_state = graph
        .invoke(State::new(), ExecutionConfig::new("root-parallel-http"))
        .await
        .expect("root completes with on_error: continue; uncertain child must not pause root");

    let calls = executor.calls();
    assert_eq!(
        calls.iter().filter(|c| c.node_id == "send_webhook").count(),
        1,
        "Class C uncertain HTTP child must never retry"
    );
    assert_eq!(
        calls.iter().filter(|c| c.node_id == "fetch_fx").count(),
        1,
        "sibling HTTP branch must run and complete"
    );
    let results = final_state["publish_results"]
        .as_array()
        .expect("publish_results list");
    assert_eq!(results.len(), 2);
    let failed_entry = results
        .iter()
        .find(|entry| entry["branch_id"] == "notify" || entry["status"] == "failed")
        .expect("uncertain webhook branch must record failed join entry");
    assert_eq!(failed_entry["status"], "failed");
    let ok_entry = results
        .iter()
        .find(|entry| entry["status"] == "succeeded")
        .expect("sibling branch must record succeeded join entry");
    assert_eq!(ok_entry["outputs"]["fx_out"]["data"]["USD"], 1.0);
}

/// Fail-closed check: a fan-out HTTP child without a `SavedChildScopeRegistrar`
/// refuses locally (`AuthorizationDenied`) and NEVER dispatches `scope_ref: None`.
#[tokio::test]
async fn fanout_http_child_without_scope_registrar_fails_closed_never_falls_back_to_root() {
    const MAP_HTTP_NODE: &str = r"id: call_api
type: http
revision: 2
operation: fx_reference.rates
request: {}
response: {mode: json}
output: [fx]
";
    const MAP_PIPELINE: &str = r"state:
  items: {type: list}
  results: {type: list}
  fx: {type: dict}
entry_point: fan
nodes:
  - id: fan
    type: map
    source: items
    worker: call_api
    item: item
    index: idx
    outputs: [fx]
    destination: results
    max_items: 2
    max_concurrency: 1
    on_error: continue
    join: append
    transition: END
  - id: call_api
    type: http
    revision: 2
    operation: fx_reference.rates
    request: {}
    response: {mode: json}
    output: [fx]
";
    let snapshot = snapshot_for_nodes(MAP_PIPELINE, &[("call_api", MAP_HTTP_NODE)]);
    let executor = DynamicHttpExecutor::new(|_| {
        panic!("executor must never be called without a registered scope_ref")
    });
    let authority = Arc::new(HttpFanoutAuthority::default());
    let binding = ParallelCompilerBinding::for_tests(
        authority.clone(),
        tokio::time::Instant::now() + Duration::from_secs(30),
        None,
    );
    // Deliberately omit `with_saved_child_registrar` and `with_root_source_identity`!
    let runtimes = PipelineNodeRuntimes::default()
        .with_parallel(binding)
        .with_node_recovery_authority(Arc::new(HttpChildJournalFactory::default()))
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_http_action(executor.clone(), snapshot);

    let def = PipelineDefinition::from_yaml(MAP_PIPELINE).expect("parse map pipeline");
    let graph = def
        .compile_with_runtime("map_http_fail_closed", authority, None, &runtimes)
        .expect("compile map HTTP pipeline");

    let mut initial = State::new();
    initial.insert("items".to_owned(), json!(["one"]));
    let err = graph
        .invoke(initial, ExecutionConfig::new("root-fail-closed"))
        .await
        .expect_err("all-failed Map child without scope registrar must fail closed");
    assert!(
        err.to_string().contains("graph.map.item_failed"),
        "expected typed map item failure, got: {err}"
    );
    assert_eq!(
        executor.calls().len(),
        0,
        "HTTP child must never dispatch without scope_ref"
    );
}

#[test]
fn durable_tool_pipeline_with_http_nodes_is_admitted_for_fanout_members() {
    let _def = PipelineDefinition::from_yaml(SIMPLE_GET_PIPELINE).expect("parse http pipeline");
    assert!(
        PipelineDefinition::durable_tool_refusal().is_none(),
        "5d-3: durable Agent tool pipeline with HTTP nodes must be admitted"
    );

    const CODE_PIPELINE: &str = r"state:
  out: {type: str}
entry_point: c
nodes:
  - id: c
    type: code
    language: python
    code: {type: fixed, value: '1'}
    output: [out]
    transition: END
";
    let _code_def = PipelineDefinition::from_yaml(CODE_PIPELINE).expect("parse code pipeline");
    assert_eq!(
        PipelineDefinition::durable_tool_refusal(),
        None,
        "W7: durable Agent tool pipeline with Code nodes must be admitted"
    );

    const AGENT_PIPELINE: &str = r"state:
  input: {type: str}
  out: {type: str}
entry_point: a
nodes:
  - id: a
    type: agent
    tool: helper
    input_mapping:
      task: {type: variable, value: input}
    output: [out]
    transition: END
";
    let _agent_def = PipelineDefinition::from_yaml(AGENT_PIPELINE).expect("parse agent pipeline");
    assert_eq!(
        PipelineDefinition::durable_tool_refusal(),
        None,
        "Track D2a: multi-thread /pt1: durable Agent tool pipeline must be admitted"
    );
}

#[tokio::test]
async fn saved_http_owner_forces_require_scope_ref_fail_closed_even_without_tool_visit() {
    // SEC-5D3-05d: a saved pipeline tool (carrying `saved_http_owner`) must
    // require a registered `scope_ref` even when `application_scope_path` is
    // empty and `tool_visit` is None, never dispatching `scope_ref: None`.
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let executor = DynamicHttpExecutor::new(|_| {
        panic!("saved pipeline tool must never dispatch HTTP with scope_ref: None")
    });
    let owner = crate::agents::pipeline::saved_child_scope_provider::SavedChildHttpOwner::new(
        ApplicationId::from_test_number(31),
        ApplicationVersionId::from_test_number(41),
        &[0x44; 32],
        BTreeSet::from(["fetch_fx".to_owned()]),
    );
    let runtimes = PipelineNodeRuntimes::default()
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_http_action(executor.clone(), snapshot)
        .with_direct_tool_recovery(Arc::new(HttpChildJournalFactory::default()))
        .with_saved_http_owner(owner);
    let def = PipelineDefinition::from_yaml(SIMPLE_GET_PIPELINE).expect("parse pipeline");
    let graph = def
        .compile_with_runtime(
            "saved_tool_fail_closed",
            Arc::new(adk_rust::graph::MemoryCheckpointer::new()),
            None,
            &runtimes,
        )
        .expect("compile saved tool pipeline");
    let err = graph
        .invoke(State::new(), ExecutionConfig::new("root/static-v1:test"))
        .await
        .expect_err("unbound saved tool pipeline must fail closed");
    assert!(
        err.to_string().contains("authorization_denied")
            || err.to_string().contains("AuthorizationDenied")
            || err.to_string().contains("failed"),
        "unexpected error: {err}"
    );
    assert_eq!(executor.calls().len(), 0);
}

#[tokio::test]
async fn depth_two_nested_saved_pipeline_propagates_scope_provider_and_dispatches_with_scope_ref() {
    // SEC-5D3-05b: `with_saved_child_scope_provider` must propagate recursively
    // through `NativePipelineApplicationResolver` into depth-2 saved pipelines.
    let p2_snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let executor =
        DynamicHttpExecutor::new(|inv| Ok(completed_receipt(inv, 200, json!({"depth": 2}), true)));
    let p2_def = PipelineDefinition::from_yaml(SIMPLE_GET_PIPELINE).expect("parse P2");
    let p2_runtimes = PipelineNodeRuntimes::default()
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_http_action(executor.clone(), p2_snapshot)
        .with_direct_tool_recovery(Arc::new(HttpChildJournalFactory::default()))
        .with_application_scope_path("outer/inner".to_owned());

    let (events_tx, _events_rx) = crate::agents::graph::node_events::pipeline_node_event_channel();
    let p1_resolver = crate::agents::pipeline::saved_pipeline_resolver_for_tests(
        vec![(
            "inner".to_owned(),
            "inner_alias".to_owned(),
            p2_def,
            p2_runtimes,
        )],
        &events_tx,
    );

    const P1_YAML: &str = r"state:
  run_id: {type: str}
  fx: {type: dict}
entry_point: inner
nodes:
  - id: inner
    type: agent
    tool: inner_alias
    input: [run_id]
    input_mapping:
      task: {type: fixed, value: 'run inner'}
      run_id: {type: variable, value: run_id}
    output: [fx]
    transition: END
";
    let p1_def = PipelineDefinition::from_yaml(P1_YAML).expect("parse P1");
    let registrar = Arc::new(RecordingScopeRegistrar::default());
    let root_id = SavedChildRootIdentity {
        application_id: ApplicationId::from_test_number(10),
        version_id: ApplicationVersionId::from_test_number(20),
        frozen_definition_sha256: "11".repeat(32),
    };
    let child_owner =
        crate::agents::pipeline::saved_child_scope_provider::SavedChildHttpOwner::new(
            ApplicationId::from_test_number(30),
            ApplicationVersionId::from_test_number(40),
            &[0x33; 32],
            BTreeSet::new(),
        )
        .with_descendant(
            "inner".to_owned(),
            &[0x44; 32],
            BTreeSet::from(["fetch_fx".to_owned()]),
        );
    let provider: Arc<
        dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider,
    > = Arc::new(
        crate::agents::pipeline::saved_child_scope_provider::RegisteredSavedChildScopeProvider::for_fanout_saved_child_pipeline(
            registrar,
            None,
            &root_id,
            true,
            "map_node",
            "outer",
            1,
            0,
            "e1:root",
            "m1:item0",
            &child_owner,
            vec![crate::agents::pipeline::saved_child_scope_provider::SavedChildPurpose::NestedHttp],
        ),
    );
    let p1_runtimes = PipelineNodeRuntimes::new(None, None, Some(p1_resolver))
        .with_saved_child_scope_provider(provider)
        .with_application_scope_path("outer".to_owned());

    let graph = p1_def
        .compile_with_runtime(
            "p1_outer",
            Arc::new(adk_rust::graph::MemoryCheckpointer::new()),
            None,
            &p1_runtimes,
        )
        .expect("compile P1");
    let mut initial = State::new();
    initial.insert("run_id".to_owned(), json!("run-42"));
    let _final_state = graph
        .invoke(initial, ExecutionConfig::new("m1:item0/outer"))
        .await
        .expect("depth-2 saved pipeline HTTP node must succeed");
    let calls = executor.calls();
    assert_eq!(calls.len(), 1);
    assert_eq!(calls[0].thread_id, "m1:item0/outer/inner");
    assert!(
        calls[0].scope_ref.is_some(),
        "depth-2 HTTP node must carry propagated scope_ref"
    );
}

#[tokio::test]
async fn unavailable_retry_after_honors_server_backoff_floor() {
    // SEC-5D3-07: when Main returns Unavailable with retry-after=1 on pool
    // saturation, dispatch_with_transport_retry waits at least 1s before retry.
    let def = HttpActionNodeDefinition::from_yaml(SIMPLE_GET_NODE).expect("parse");
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let (binding_bytes, binding_hex) = snapshot
        .binding_digest_for_node(&def)
        .expect("binding digest");
    let executor = ScriptedHttpExecutor::new(vec![
        Box::new(|_| {
            Err(HttpActionRpcError::Unavailable {
                retry_after_secs: Some(1),
            })
        }),
        Box::new(|inv| Ok(completed_receipt(inv, 200, json!({"ok": true}), true))),
    ]);
    let attempt = HttpActionAttempt::new(
        def.clone(),
        binding_bytes,
        binding_hex,
        BTreeMap::from([("fx".to_owned(), "dict".to_owned())]),
        executor.clone(),
        EXEC_ID.to_owned(),
        GENERATION,
        Some(10_000),
        false,
        None,
    )
    .with_transport_retry_config(2, 5);
    let node = RecoverableNode::new(
        Arc::new(attempt),
        def.config_digest(),
        NodeRecoveryPolicy::default(),
        scoped(),
        None,
    );
    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let started = tokio::time::Instant::now();
    let result = node
        .execute(&NodeContext::new(
            state,
            ExecutionConfig::new("root-retry-after"),
            0,
        ))
        .await
        .expect("retry after 1s should succeed");
    assert!(
        started.elapsed() >= Duration::from_millis(950),
        "expected >= 1s backoff for retry-after=1, elapsed={:?}",
        started.elapsed()
    );
    assert_eq!(executor.calls().len(), 2);
    assert_eq!(result.updates["fx"]["data"], json!({"ok": true}));
}

#[tokio::test]
async fn scope_registration_retries_transient_unavailable_within_attempt_zero() {
    // Proves transient DependencyUnavailable from RegisterSavedChildScope retries
    // pre-dispatch inside attempt 0 without advancing RecoverableNode's attempt
    // before any Main effect row exists.
    struct FlakyScopeRegistrar {
        fail_first: usize,
        calls: std::sync::atomic::AtomicUsize,
    }
    #[async_trait]
    impl crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeRegistrar
        for FlakyScopeRegistrar
    {
        async fn register_scope(
            &self,
            _registration_json: Vec<u8>,
        ) -> Result<
            crate::agents::pipeline::saved_child_http::SavedChildScopeRef,
            crate::agents::graph::http_action::HttpActionError,
        > {
            let prior = self.calls.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
            if prior < self.fail_first {
                return Err(
                    crate::agents::graph::http_action::HttpActionError::DependencyUnavailable,
                );
            }
            Ok(
                crate::agents::pipeline::saved_child_http::SavedChildScopeRef {
                    scope_id: "aa".repeat(32),
                    revision: 1,
                    digest_sha256: "bb".repeat(32),
                },
            )
        }
    }

    let def = HttpActionNodeDefinition::from_yaml(SIMPLE_GET_NODE).expect("parse");
    let snapshot = snapshot_for_yaml(SIMPLE_GET_PIPELINE, "fetch_fx", SIMPLE_GET_NODE);
    let (binding_bytes, binding_hex) = snapshot
        .binding_digest_for_node(&def)
        .expect("binding digest");
    let executor = ScriptedHttpExecutor::new(vec![Box::new(|inv| {
        assert_eq!(
            inv.attempt, 0,
            "ExecuteHTTPAction must dispatch on attempt 0 after pre-dispatch scope retry"
        );
        assert!(inv.scope_ref.is_some());
        Ok(completed_receipt(inv, 200, json!({"scoped": true}), true))
    })]);
    let registrar = Arc::new(FlakyScopeRegistrar {
        fail_first: 2,
        calls: std::sync::atomic::AtomicUsize::new(0),
    });
    let root = SavedChildRootIdentity {
        application_id: ApplicationId::from_test_number(10),
        version_id: ApplicationVersionId::from_test_number(20),
        frozen_definition_sha256: "11".repeat(32),
    };
    let provider: Arc<
        dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider,
    > = Arc::new(
        crate::agents::pipeline::saved_child_scope_provider::RegisteredSavedChildScopeProvider::for_direct_fanout_child(
            registrar.clone(),
            None,
            &root,
            true,
            "each",
            "fetch_fx",
            1,
            0,
            "e1:root",
            "m1:item0",
            &def.config_digest(),
            vec![crate::agents::pipeline::saved_child_scope_provider::SavedChildPurpose::NestedHttp],
        ),
    );
    let attempt = HttpActionAttempt::new(
        def.clone(),
        binding_bytes,
        binding_hex,
        BTreeMap::from([("fx".to_owned(), "dict".to_owned())]),
        executor.clone(),
        EXEC_ID.to_owned(),
        GENERATION,
        Some(10_000),
        true,
        None,
    )
    .with_saved_child_scope(Some(provider), true)
    .with_transport_retry_config(3, 1);

    let node = RecoverableNode::new(
        Arc::new(attempt),
        def.config_digest(),
        NodeRecoveryPolicy::default(),
        scoped(),
        None,
    );
    let mut state = State::new();
    state.insert("run_id".to_owned(), json!("run-42"));
    let output = node
        .execute(&NodeContext::new(
            state,
            ExecutionConfig::new("m1:item0"),
            0,
        ))
        .await
        .expect("scope registration should succeed after 2 transient Unavailable errors");
    assert_eq!(
        registrar.calls.load(std::sync::atomic::Ordering::SeqCst),
        3,
        "expected 2 transient failures + 1 success"
    );
    let calls = executor.calls();
    assert_eq!(calls.len(), 1);
    assert_eq!(calls[0].attempt, 0);
    assert_eq!(output.updates["fx"]["data"], json!({"scoped": true}));
}
