#![allow(
    clippy::disallowed_methods,
    clippy::items_after_statements,
    clippy::too_many_lines,
    clippy::unnecessary_literal_bound,
    reason = "unit tests for 5e-3 DB Action pipeline node"
)]

//! End-to-end unit tests for 5e-3 (`type: db`):
//! - Read execution (`rows`, `first_row`, `scalar`, `artifact`), Class I retries,
//!   `db.result_too_large`, `policy_denied`/`egress_refused` never continued
//! - Write execution (`1..=16` statements, `affected_counts`), `db.marker_table_missing`,
//!   rule mode & dialect enforcement at compile/bind time
//! - Crash-window matrix (all 6 T-5E §5 cases):
//!   1. Crash after `Started` before `BEGIN` (no session id, marker absent) -> runs once
//!   2. Crash mid-transaction (session id recorded, marker absent) -> runs once
//!   3. Crash after `COMMIT` before `Completed` (marker present) -> 0 re-runs + `{committed: true, affected_counts: null}`
//!   4. Disconnect during `COMMIT` -> session-gone wait + marker decides
//!   5. Session alive past 60 s (`Undecidable`) -> Class C Reconcile card with exact `effect_id`
//!   6. Read crash after `Started` -> Class I re-run
//! - 5b `settings:` (`retry_on_fail`, `on_error: continue`, `on_error: error_output`,
//!   `always_output_data`, `execute_once`, `timeout_ms` 120s / 120s+1)
//! - Owner-proof recovery (`DB_RECEIPT_AUDIENCE`) projection & tamper refusal
//! - Parallel and Map fan-out child refusal naming the node & `5e-4`
//! - Sentinel log/event redaction (password, param value, row value, SQL text never emitted)

use elitea_object_ids::{ApplicationId, ApplicationVersionId};
use std::collections::{BTreeMap, BTreeSet, VecDeque};
use std::io::Write;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use adk_rust::graph::interrupt::Interrupt;
use adk_rust::graph::{
    Checkpoint, Checkpointer, ExecutionConfig, GraphError, MemoryCheckpointer, Node, NodeContext,
    State,
};
use async_trait::async_trait;
use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use elitea_agent_runtime::graph::db_action::{
    BoundDbParam, DbActionDialect, DbActionError, DbActionFrozenRuleV1, DbActionFrozenSnapshotV1,
    DbActionMode, DbActionNodeDefinition, DbResultContract, db_activation_id, db_effect_id,
    db_effect_id_hex, params_digest,
};
use elitea_agent_runtime::graph::http_action::HttpActionError;
use elitea_agent_runtime::graph::node_recovery::{NodeFailureClass, NodeRecoveryPolicy};
use elitea_agent_runtime::graph::node_settings::NodeSettingsRefusal;
use elitea_agent_runtime::toolkits::{
    DbConnectionLimits, DbReadOutcome, DbReconcileOutcome, DbWriteOutcome,
};
use ring::digest;
use serde_json::{Map, Value, json};

use super::ParallelBranchDefinition;
use super::compiler::{
    ParallelCompilerBinding, PipelineConfigurationError, PipelineDefinition, PipelineNodeRuntimes,
};
use super::db_action_runtime::{
    DbActionAttempt, DbActionCommittedProjector, DbSessionJournal, DbSessionKey,
    PipelineDbActionExecutor, db_node_activation_id,
};
use super::node_recovery_owner::{
    DB_RECEIPT_AUDIENCE, NodeRecoveryOwnerProof, NodeRecoveryOwnerProofKind,
    NodeRecoveryResultReference,
};
use super::node_recovery_receipt::NodeRecoveryRequiredReceipt;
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
    RegisteredSavedChildScopeProvider, SavedChildPurpose, SavedChildRootIdentity,
    SavedChildScopeRegistrar,
};
use crate::state::{StateWriterLease, StateWriterLeaseLost};

const EXEC_ID: &str = "exec-db-5e3";
const GENERATION: u64 = 9;

#[derive(Default)]
struct MemorySessionJournal {
    sessions: Mutex<BTreeMap<String, u64>>,
    load_error: Mutex<Option<DbActionError>>,
}

impl MemorySessionJournal {
    fn new() -> Arc<Self> {
        Arc::new(Self::default())
    }

    fn with_load_error(error: DbActionError) -> Arc<Self> {
        Arc::new(Self {
            sessions: Mutex::new(BTreeMap::new()),
            load_error: Mutex::new(Some(error)),
        })
    }

    fn key_id(key: &DbSessionKey) -> String {
        format!(
            "{}:{}:{}:{}",
            key.thread_id, key.activation_id, key.attempt, key.effect_id_hex
        )
    }

    fn recorded(&self) -> BTreeMap<String, u64> {
        self.sessions.lock().expect("sessions").clone()
    }
}

#[async_trait]
impl DbSessionJournal for MemorySessionJournal {
    async fn record_session(
        &self,
        key: &DbSessionKey,
        session_id: u64,
    ) -> Result<(), DbActionError> {
        self.sessions
            .lock()
            .expect("sessions")
            .insert(Self::key_id(key), session_id);
        Ok(())
    }

    async fn load_session(&self, key: &DbSessionKey) -> Result<Option<u64>, DbActionError> {
        if let Some(error) = *self.load_error.lock().expect("load_error") {
            return Err(error);
        }
        Ok(self
            .sessions
            .lock()
            .expect("sessions")
            .get(&Self::key_id(key))
            .copied())
    }
}

type ReadHandler = Box<
    dyn Fn(&str, &[BoundDbParam], &DbResultContract) -> Result<DbReadOutcome, DbActionError>
        + Send
        + Sync,
>;
type WriteHandler = Box<
    dyn Fn(
            &[(&str, &[BoundDbParam])],
            &str,
            &str,
        ) -> (Option<u64>, Result<DbWriteOutcome, DbActionError>)
        + Send
        + Sync,
>;
type ReconcileHandler =
    Box<dyn Fn(&str, &str, Option<u64>) -> Result<DbReconcileOutcome, DbActionError> + Send + Sync>;

struct ScriptedDbExecutor {
    read_calls: Mutex<Vec<String>>,
    write_calls: Mutex<Vec<(String, usize)>>,
    reconcile_calls: Mutex<Vec<(String, Option<u64>)>>,
    reads: Mutex<VecDeque<ReadHandler>>,
    writes: Mutex<VecDeque<WriteHandler>>,
    reconciles: Mutex<VecDeque<ReconcileHandler>>,
}

impl ScriptedDbExecutor {
    fn new() -> Arc<Self> {
        Arc::new(Self {
            read_calls: Mutex::new(Vec::new()),
            write_calls: Mutex::new(Vec::new()),
            reconcile_calls: Mutex::new(Vec::new()),
            reads: Mutex::new(VecDeque::new()),
            writes: Mutex::new(VecDeque::new()),
            reconciles: Mutex::new(VecDeque::new()),
        })
    }

    fn push_read(&self, handler: ReadHandler) {
        self.reads.lock().expect("reads").push_back(handler);
    }

    fn push_write(&self, handler: WriteHandler) {
        self.writes.lock().expect("writes").push_back(handler);
    }

    fn push_reconcile(&self, handler: ReconcileHandler) {
        self.reconciles
            .lock()
            .expect("reconciles")
            .push_back(handler);
    }

    fn read_count(&self) -> usize {
        self.read_calls.lock().expect("reads").len()
    }

    fn write_count(&self) -> usize {
        self.write_calls.lock().expect("writes").len()
    }

    fn reconcile_calls(&self) -> Vec<(String, Option<u64>)> {
        self.reconcile_calls.lock().expect("reconciles").clone()
    }
}

#[async_trait]
impl PipelineDbActionExecutor for ScriptedDbExecutor {
    async fn execute_read(
        &self,
        _rule: &DbActionFrozenRuleV1,
        sql: &str,
        params: &[BoundDbParam],
        result: &DbResultContract,
        _timeout: Duration,
    ) -> Result<DbReadOutcome, DbActionError> {
        self.read_calls.lock().expect("reads").push(sql.to_owned());
        let handler = self
            .reads
            .lock()
            .expect("reads")
            .pop_front()
            .expect("scripted read handler missing");
        handler(sql, params, result)
    }

    async fn execute_write(
        &self,
        _rule: &DbActionFrozenRuleV1,
        statements: &[(&str, &[BoundDbParam])],
        marker_table: &str,
        effect_id_hex: &str,
        _tx_timeout: Duration,
        session_journal: &dyn DbSessionJournal,
        session_key: &DbSessionKey,
    ) -> Result<DbWriteOutcome, DbActionError> {
        self.write_calls
            .lock()
            .expect("writes")
            .push((effect_id_hex.to_owned(), statements.len()));
        let handler = self
            .writes
            .lock()
            .expect("writes")
            .pop_front()
            .expect("scripted write handler missing");
        let (session_id, outcome) = handler(statements, marker_table, effect_id_hex);
        if let Some(sid) = session_id {
            session_journal.record_session(session_key, sid).await?;
        }
        outcome
    }

    async fn reconcile_write(
        &self,
        _rule: &DbActionFrozenRuleV1,
        marker_table: &str,
        effect_id_hex: &str,
        session_id: Option<u64>,
        _max_wait: Duration,
    ) -> Result<DbReconcileOutcome, DbActionError> {
        self.reconcile_calls
            .lock()
            .expect("reconciles")
            .push((effect_id_hex.to_owned(), session_id));
        let handler = self
            .reconciles
            .lock()
            .expect("reconciles")
            .pop_front()
            .expect("scripted reconcile handler missing");
        handler(marker_table, effect_id_hex, session_id)
    }
}

fn test_snapshot(
    name: &str,
    dialect: DbActionDialect,
    mode: DbActionMode,
    marker_table: Option<&str>,
    password: &str,
) -> Arc<DbActionFrozenSnapshotV1> {
    let port = match dialect {
        DbActionDialect::Postgres => 5432,
        DbActionDialect::MySql => 3306,
    };
    Arc::new(DbActionFrozenSnapshotV1::from_test_rule(
        elitea_object_ids::ProjectId::from_test_number(7),
        ApplicationId::from_test_number(31),
        ApplicationVersionId::from_test_number(41),
        name,
        dialect,
        "warehouse",
        mode,
        marker_table,
        "db.example.com",
        port,
        "etl_writer",
        password,
    ))
}

fn sha256_hex(bytes: &[u8]) -> String {
    let d = digest::digest(&digest::SHA256, bytes);
    let mut out = String::with_capacity(64);
    for b in d.as_ref() {
        use std::fmt::Write as _;
        let _ = write!(&mut out, "{b:02x}");
    }
    out
}

fn json_obj(val: Value) -> Map<String, Value> {
    match val {
        Value::Object(m) => m,
        _ => panic!("expected object"),
    }
}

fn compile_subgraph(
    yaml: &str,
    executor: Arc<ScriptedDbExecutor>,
    journal: Arc<MemorySessionJournal>,
    snapshot: Arc<DbActionFrozenSnapshotV1>,
    authority: Arc<dyn NodeRecoveryFactory>,
) -> adk_rust::graph::CompiledGraph {
    let def = PipelineDefinition::from_yaml(yaml).expect("parse pipeline");
    let runtimes = PipelineNodeRuntimes::default()
        .with_db_action(executor, journal, snapshot)
        .with_node_recovery_authority(authority)
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION);
    def.compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
        .expect("compile pipeline")
}

#[tokio::test]
async fn db_read_modes_rows_first_row_and_scalar_project_correctly_and_artifact_is_refused() {
    let yaml = r#"
state:
  batch_id:
    type: str
  rows_out:
    type: dict
  first_out:
    type: dict
  scalar_out:
    type: int
entry_point: read_rows
nodes:
  - id: read_rows
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT id, amount FROM orders WHERE batch_id = $1"
        params:
          - from: batch_id
            type: text
    result:
      mode: rows
      max_rows: 100
    input: [batch_id]
    output: [rows_out]
    transition: read_first
  - id: read_first
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT total_cents FROM summary WHERE batch_id = $1"
        params:
          - from: batch_id
            type: text
    result:
      mode: first_row
    input: [batch_id]
    output: [first_out]
    transition: read_scalar
  - id: read_scalar
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT count(*) FROM orders WHERE batch_id = $1"
        params:
          - from: batch_id
            type: text
    result:
      mode: scalar
    input: [batch_id]
    output: [scalar_out]
    transition: END
"#;
    let executor = ScriptedDbExecutor::new();
    executor.push_read(Box::new(|_, params, _| {
        assert_eq!(params.len(), 1);
        Ok(DbReadOutcome::Rows {
            rows: vec![
                json!({"id": "ord-1", "amount": "12.50"}),
                json!({"id": "ord-2", "amount": "7.25"}),
            ],
            byte_length: 80,
        })
    }));
    executor.push_read(Box::new(|_, _, _| {
        Ok(DbReadOutcome::FirstRow {
            row: Some(json_obj(json!({"total_cents": 1975}))),
            byte_length: 20,
        })
    }));
    executor.push_read(Box::new(|_, _, _| {
        Ok(DbReadOutcome::Scalar {
            value: json!(2),
            byte_length: 1,
        })
    }));

    let journal = MemorySessionJournal::new();
    let snapshot = test_snapshot(
        "wh.read",
        DbActionDialect::Postgres,
        DbActionMode::Read,
        None,
        "secret-pass",
    );
    let graph = compile_subgraph(yaml, executor.clone(), journal, snapshot, scoped());

    let mut state = State::new();
    state.insert("batch_id".to_owned(), json!("b-2026"));
    let out = graph
        .invoke(state, ExecutionConfig::new("thread-read-modes"))
        .await
        .expect("pipeline succeeds");

    assert_eq!(
        out.get("rows_out"),
        Some(&json!({
            "rows": [
                {"id": "ord-1", "amount": "12.50"},
                {"id": "ord-2", "amount": "7.25"},
            ],
            "row_count": 2,
        }))
    );
    assert_eq!(out.get("first_out"), Some(&json!({"total_cents": 1975})));
    assert_eq!(out.get("scalar_out"), Some(&json!(2)));
    assert_eq!(executor.read_count(), 3);

    let artifact_yaml = r#"
state:
  artifact_out:
    type: dict
entry_point: read_artifact
nodes:
  - id: read_artifact
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT 1"
    result:
      mode: artifact
    output: [artifact_out]
    transition: END
"#;
    assert!(PipelineDefinition::from_yaml(artifact_yaml).is_err());
}

#[tokio::test]
async fn db_read_class_i_retries_on_transient_timeout_then_succeeds() {
    let yaml = r#"
state:
  rows_out:
    type: dict
entry_point: q
nodes:
  - id: q
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT 1 AS ok"
    result:
      mode: first_row
    output: [rows_out]
    settings:
      retry_on_fail: true
      max_tries: 3
      wait_between_tries_ms: 100
    transition: END
"#;
    let executor = ScriptedDbExecutor::new();
    executor.push_read(Box::new(|_, _, _| Err(DbActionError::StatementTimeout)));
    executor.push_read(Box::new(|_, _, _| {
        Ok(DbReadOutcome::FirstRow {
            row: Some(json_obj(json!({"ok": 1}))),
            byte_length: 8,
        })
    }));

    let snapshot = test_snapshot(
        "wh.read",
        DbActionDialect::Postgres,
        DbActionMode::Read,
        None,
        "secret-pass",
    );
    let graph = compile_subgraph(
        yaml,
        executor.clone(),
        MemorySessionJournal::new(),
        snapshot,
        scoped(),
    );

    let out = graph
        .invoke(State::new(), ExecutionConfig::new("thread-read-retry"))
        .await
        .expect("read retries on timeout and succeeds");
    assert_eq!(out.get("rows_out"), Some(&json!({"ok": 1})));
    assert_eq!(executor.read_count(), 2);
}

#[tokio::test]
async fn db_read_policy_denied_and_egress_refused_never_continue_even_with_on_error_continue() {
    for err in [DbActionError::PolicyDenied, DbActionError::EgressRefused] {
        let yaml = r#"
state:
  rows_out:
    type: dict
entry_point: q
nodes:
  - id: q
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT 1"
    output: [rows_out]
    settings:
      on_error: continue
    transition: END
"#;
        let executor = ScriptedDbExecutor::new();
        executor.push_read(Box::new(move |_, _, _| Err(err)));
        let snapshot = test_snapshot(
            "wh.read",
            DbActionDialect::Postgres,
            DbActionMode::Read,
            None,
            "secret-pass",
        );
        let graph = compile_subgraph(
            yaml,
            executor.clone(),
            MemorySessionJournal::new(),
            snapshot,
            scoped(),
        );

        let result = graph
            .invoke(State::new(), ExecutionConfig::new("thread-policy-deny"))
            .await;
        assert!(
            result.is_err(),
            "{err:?} must never be swallowed by on_error: continue"
        );
        assert_eq!(executor.read_count(), 1);
    }
}

#[tokio::test]
async fn db_read_result_too_large_and_on_error_continue() {
    let yaml = r#"
state:
  rows_out:
    type: dict
  node_errors:
    type: list
    reducer: append
entry_point: q
nodes:
  - id: q
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT id FROM big_table"
    result:
      mode: rows
      max_rows: 1000
    output: [rows_out]
    settings:
      on_error: continue
      always_output_data: true
    transition: END
"#;
    let executor = ScriptedDbExecutor::new();
    executor.push_read(Box::new(|_, _, _| Err(DbActionError::ResultTooLarge)));
    let snapshot = test_snapshot(
        "wh.read",
        DbActionDialect::Postgres,
        DbActionMode::Read,
        None,
        "secret-pass",
    );
    let graph = compile_subgraph(
        yaml,
        executor,
        MemorySessionJournal::new(),
        snapshot.clone(),
        scoped(),
    );

    let out = graph
        .invoke(State::new(), ExecutionConfig::new("thread-too-large"))
        .await
        .expect("on_error: continue captures ResultTooLarge");
    assert_eq!(out.get("rows_out"), Some(&json!({})));
    let errors = out["node_errors"].as_array().expect("node_errors array");
    assert_eq!(errors.len(), 1);
    assert_eq!(errors[0]["node"], json!("q"));
    assert_eq!(errors[0]["node_type"], json!("db"));
    assert_eq!(errors[0]["error"]["code"], json!("pipeline.db.failed"));

    // Without on_error: continue, ResultTooLarge fails the node cleanly.
    let fail_yaml = r#"
state:
  rows_out:
    type: dict
entry_point: q
nodes:
  - id: q
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT id FROM big_table"
    output: [rows_out]
    transition: END
"#;
    let executor2 = ScriptedDbExecutor::new();
    executor2.push_read(Box::new(|_, _, _| Err(DbActionError::ResultTooLarge)));
    let graph2 = compile_subgraph(
        fail_yaml,
        executor2,
        MemorySessionJournal::new(),
        snapshot,
        scoped(),
    );
    let err = graph2
        .invoke(State::new(), ExecutionConfig::new("thread-too-large-fail"))
        .await
        .expect_err("ResultTooLarge fails cleanly");
    assert!(
        err.to_string().contains("pipeline.node_recovery.failed"),
        "expected node_recovery failure, got {err}"
    );
}

#[tokio::test]
async fn db_write_success_and_marker_table_missing_failure() {
    let yaml = r#"
state:
  rows_json:
    type: str
  load_res:
    type: dict
entry_point: load_pg
nodes:
  - id: load_pg
    type: db
    operation: wh.write
    mode: write
    statements:
      - sql: "DELETE FROM stage_orders WHERE batch_id = $1"
        params:
          - from: rows_json
            type: text
      - sql: "INSERT INTO fact_orders SELECT * FROM jsonb_to_recordset($1::jsonb) AS r(id text)"
        params:
          - from: rows_json
            type: json
    result:
      mode: affected_counts
    input: [rows_json]
    output: [load_res]
    transition: END
"#;
    let executor = ScriptedDbExecutor::new();
    executor.push_write(Box::new(|stmts, marker, effect_id| {
        assert_eq!(stmts.len(), 2);
        assert_eq!(marker, "etl.elitea_effects");
        assert_eq!(effect_id.len(), 64);
        (
            Some(4242),
            Ok(DbWriteOutcome {
                affected_counts: vec![3, 10],
                session_id: 4242,
            }),
        )
    }));
    let journal = MemorySessionJournal::new();
    let snapshot = test_snapshot(
        "wh.write",
        DbActionDialect::Postgres,
        DbActionMode::Write,
        Some("etl.elitea_effects"),
        "secret-pass",
    );
    let graph = compile_subgraph(
        yaml,
        executor.clone(),
        journal.clone(),
        snapshot.clone(),
        scoped(),
    );

    let mut state = State::new();
    state.insert("rows_json".to_owned(), json!("[{\"id\":\"1\"}]"));
    let out = graph
        .invoke(state.clone(), ExecutionConfig::new("thread-write-ok"))
        .await
        .expect("write succeeds");
    assert_eq!(
        out.get("load_res"),
        Some(&json!({"committed": true, "affected_counts": [3, 10]}))
    );
    assert_eq!(
        journal.recorded().values().copied().collect::<Vec<_>>(),
        vec![4242]
    );

    // Marker table missing -> typed failure, never retried.
    let executor_missing = ScriptedDbExecutor::new();
    executor_missing.push_write(Box::new(|_, _, _| {
        (None, Err(DbActionError::MarkerTableMissing))
    }));
    let graph2 = compile_subgraph(
        yaml,
        executor_missing.clone(),
        MemorySessionJournal::new(),
        snapshot,
        scoped(),
    );
    let err = graph2
        .invoke(state, ExecutionConfig::new("thread-marker-missing"))
        .await
        .expect_err("missing marker table must fail");
    assert!(
        err.to_string().contains("pipeline.node_recovery.failed"),
        "unexpected error: {err}"
    );
    assert_eq!(executor_missing.write_count(), 1);
}

#[tokio::test]
async fn db_write_crash_window_all_cases() {
    let node_yaml = r#"
id: load_pg
type: db
operation: wh.write
mode: write
statements:
  - sql: "INSERT INTO fact_orders(id) VALUES ($1)"
    params:
      - from: order_id
        type: text
result:
  mode: affected_counts
input: [order_id]
output: [load_res]
"#;
    let def = DbActionNodeDefinition::from_yaml(node_yaml).expect("parse write node");
    let snapshot = test_snapshot(
        "wh.write",
        DbActionDialect::Postgres,
        DbActionMode::Write,
        Some("etl.elitea_effects"),
        "secret-pass",
    );
    let rule = snapshot.rule("wh.write").expect("rule").clone();
    let mut binding_bytes = [0u8; 32];
    for (idx, chunk) in rule
        .binding_digest()
        .as_bytes()
        .as_chunks::<2>()
        .0
        .iter()
        .enumerate()
    {
        binding_bytes[idx] = u8::from_str_radix(std::str::from_utf8(chunk).unwrap(), 16).unwrap();
    }
    let state_types = BTreeMap::from([
        ("order_id".to_owned(), "str".to_owned()),
        ("load_res".to_owned(), "dict".to_owned()),
    ]);

    let make_context = |thread_id: &str| {
        let mut state = State::new();
        state.insert("order_id".to_owned(), json!("ord-99"));
        NodeContext::new(state, ExecutionConfig::new(thread_id), 1)
    };

    // Case 1: Crash after Started before BEGIN (no session id recorded, marker absent)
    // -> reconciles VerifiedNoEffect -> executes write exactly once.
    {
        let authority = scoped();
        let ctx = make_context("thread-crash-1");
        let activation =
            NodeAttemptActivation::from_context(def.id(), def.config_digest(), &ctx).unwrap();
        let policy = NodeRecoveryPolicy::default();
        let journal = authority.open(&activation, &policy).await.unwrap();
        let snap = journal.load_for_tests().await.unwrap();
        let started = snap.ledger_for_tests().start_attempt(1_000).unwrap();
        journal
            .append_for_tests(&snap, started, None)
            .await
            .unwrap();

        let executor = ScriptedDbExecutor::new();
        executor.push_reconcile(Box::new(|_, _, sid| {
            assert_eq!(sid, None, "no session id before BEGIN");
            Ok(DbReconcileOutcome::VerifiedNoEffect)
        }));
        executor.push_write(Box::new(|_, _, _| {
            (
                Some(1001),
                Ok(DbWriteOutcome {
                    affected_counts: vec![1],
                    session_id: 1001,
                }),
            )
        }));

        let body = Arc::new(DbActionAttempt::new(
            def.clone(),
            rule.clone(),
            binding_bytes,
            state_types.clone(),
            executor.clone(),
            MemorySessionJournal::new(),
            EXEC_ID.to_owned(),
            GENERATION,
            None,
            None,
        ));
        let recoverable = RecoverableNode::new(body, def.config_digest(), policy, authority, None);
        let out = recoverable.execute(&ctx).await.expect("case 1 succeeds");
        assert_eq!(
            out.updates.get("load_res"),
            Some(&json!({"committed": true, "affected_counts": [1]}))
        );
        assert_eq!(executor.reconcile_calls().len(), 1);
        assert_eq!(executor.write_count(), 1);
    }

    // Case 2: Crash mid-tx (session id recorded, tx rolled back, marker absent)
    // -> reconciles VerifiedNoEffect with stored session_id -> executes write once.
    {
        let authority = scoped();
        let ctx = make_context("thread-crash-2");
        let activation =
            NodeAttemptActivation::from_context(def.id(), def.config_digest(), &ctx).unwrap();
        let policy = NodeRecoveryPolicy::default();
        let journal = authority.open(&activation, &policy).await.unwrap();
        let snap = journal.load_for_tests().await.unwrap();
        let started = snap.ledger_for_tests().start_attempt(1_000).unwrap();
        journal
            .append_for_tests(&snap, started, None)
            .await
            .unwrap();

        let session_journal = MemorySessionJournal::new();
        let bound = def
            .resolve_bound_params(&BTreeMap::from([("order_id".to_owned(), json!("ord-99"))]))
            .unwrap();
        let act_id = db_activation_id("thread-crash-2", def.id(), 1, &binding_bytes);
        let eff_hex = db_effect_id_hex(&db_effect_id(
            EXEC_ID,
            GENERATION,
            &act_id,
            &def.statements_digest(),
            &params_digest(&bound),
        ));
        session_journal
            .record_session(
                &DbSessionKey {
                    thread_id: "thread-crash-2".to_owned(),
                    activation_id: act_id,
                    attempt: 1,
                    effect_id_hex: eff_hex,
                },
                5555,
            )
            .await
            .unwrap();

        let executor = ScriptedDbExecutor::new();
        executor.push_reconcile(Box::new(|_, _, sid| {
            assert_eq!(sid, Some(5555), "stored session id passed to reconcile");
            Ok(DbReconcileOutcome::VerifiedNoEffect)
        }));
        executor.push_write(Box::new(|_, _, _| {
            (
                Some(5556),
                Ok(DbWriteOutcome {
                    affected_counts: vec![1],
                    session_id: 5556,
                }),
            )
        }));

        let body = Arc::new(DbActionAttempt::new(
            def.clone(),
            rule.clone(),
            binding_bytes,
            state_types.clone(),
            executor.clone(),
            session_journal,
            EXEC_ID.to_owned(),
            GENERATION,
            None,
            None,
        ));
        let recoverable = RecoverableNode::new(body, def.config_digest(), policy, authority, None);
        let out = recoverable.execute(&ctx).await.expect("case 2 succeeds");
        assert_eq!(
            out.updates.get("load_res"),
            Some(&json!({"committed": true, "affected_counts": [1]}))
        );
        assert_eq!(executor.write_count(), 1);
    }

    // Case 3: Crash after COMMIT before Completed (marker present)
    // -> reconciles Committed -> 0 re-runs + `{committed: true, affected_counts: null}`.
    {
        let authority = scoped();
        let ctx = make_context("thread-crash-3");
        let activation =
            NodeAttemptActivation::from_context(def.id(), def.config_digest(), &ctx).unwrap();
        let policy = NodeRecoveryPolicy::default();
        let journal = authority.open(&activation, &policy).await.unwrap();
        let snap = journal.load_for_tests().await.unwrap();
        let started = snap.ledger_for_tests().start_attempt(1_000).unwrap();
        journal
            .append_for_tests(&snap, started, None)
            .await
            .unwrap();

        let executor = ScriptedDbExecutor::new();
        executor.push_reconcile(Box::new(|_, _, _| Ok(DbReconcileOutcome::Committed)));

        let body = Arc::new(DbActionAttempt::new(
            def.clone(),
            rule.clone(),
            binding_bytes,
            state_types.clone(),
            executor.clone(),
            MemorySessionJournal::new(),
            EXEC_ID.to_owned(),
            GENERATION,
            None,
            None,
        ));
        let recoverable = RecoverableNode::new(body, def.config_digest(), policy, authority, None);
        let out = recoverable
            .execute(&ctx)
            .await
            .expect("case 3 projects committed marker without re-running");
        assert_eq!(
            out.updates.get("load_res"),
            Some(&json!({"committed": true, "affected_counts": Value::Null}))
        );
        assert_eq!(executor.write_count(), 0, "must never re-run after COMMIT");
    }

    // Case 4: Disconnect during COMMIT -> immediate reconcile decides Committed (0 re-runs).
    {
        let authority = scoped();
        let ctx = make_context("thread-crash-4");
        let policy = NodeRecoveryPolicy::default();
        let executor = ScriptedDbExecutor::new();
        executor.push_write(Box::new(|_, _, _| {
            (Some(7777), Err(DbActionError::UnknownOutcome))
        }));
        executor.push_reconcile(Box::new(|_, _, sid| {
            assert_eq!(sid, Some(7777));
            Ok(DbReconcileOutcome::Committed)
        }));

        let body = Arc::new(DbActionAttempt::new(
            def.clone(),
            rule.clone(),
            binding_bytes,
            state_types.clone(),
            executor.clone(),
            MemorySessionJournal::new(),
            EXEC_ID.to_owned(),
            GENERATION,
            None,
            None,
        ));
        let recoverable = RecoverableNode::new(body, def.config_digest(), policy, authority, None);
        let out = recoverable
            .execute(&ctx)
            .await
            .expect("case 4 reconciles disconnect during COMMIT");
        assert_eq!(
            out.updates.get("load_res"),
            Some(&json!({"committed": true, "affected_counts": Value::Null}))
        );
        assert_eq!(executor.write_count(), 1);
        assert_eq!(executor.reconcile_calls().len(), 1);
    }

    // Case 5: Session still alive past 60s -> Class C Reconcile card (Interrupt::Dynamic)
    // carrying exact effect_id, 0 retries.
    {
        let authority = scoped();
        let ctx = make_context("thread-crash-5");
        let policy = NodeRecoveryPolicy::default();
        let executor = ScriptedDbExecutor::new();
        executor.push_write(Box::new(|_, _, _| {
            (Some(8888), Err(DbActionError::UnknownOutcome))
        }));
        executor.push_reconcile(Box::new(|_, _, sid| {
            assert_eq!(sid, Some(8888));
            Ok(DbReconcileOutcome::Undecidable)
        }));

        let body = Arc::new(DbActionAttempt::new(
            def.clone(),
            rule.clone(),
            binding_bytes,
            state_types.clone(),
            executor.clone(),
            MemorySessionJournal::new(),
            EXEC_ID.to_owned(),
            GENERATION,
            None,
            None,
        ));
        let recoverable = RecoverableNode::new(body, def.config_digest(), policy, authority, None);
        let out = recoverable
            .execute(&ctx)
            .await
            .expect("case 5 interrupts with Reconcile card");
        let Some(Interrupt::Dynamic {
            data: Some(data), ..
        }) = out.interrupt
        else {
            panic!(
                "expected Interrupt::Dynamic reconcile card, got {:?}",
                out.interrupt
            );
        };
        assert_eq!(data["guardrail_type"], json!("pipeline_node_recovery"));
        let receipt: NodeRecoveryRequiredReceipt =
            serde_json::from_value(data["receipt"].clone()).expect("decode recovery receipt");
        let bound = def
            .resolve_bound_params(&BTreeMap::from([("order_id".to_owned(), json!("ord-99"))]))
            .unwrap();
        let act_id = db_activation_id("thread-crash-5", def.id(), 1, &binding_bytes);
        let expected_effect = db_effect_id(
            EXEC_ID,
            GENERATION,
            &act_id,
            &def.statements_digest(),
            &params_digest(&bound),
        );
        assert_eq!(
            receipt.replay_safety,
            elitea_agent_runtime::graph::node_recovery::ReplaySafety::UnknownExternalEffect {
                effect_id: expected_effect,
            },
            "reconcile card must carry exact effect_id"
        );
        assert_eq!(
            executor.write_count(),
            1,
            "must never retry Class C uncertain write"
        );
    }

    // Case 6: Read crash after Started -> Class I re-runs cleanly.
    {
        let read_yaml = r#"
id: read_pg
type: db
operation: wh.read
mode: read
statements:
  - sql: "SELECT 1 AS n"
result:
  mode: first_row
output: [load_res]
"#;
        let read_def = DbActionNodeDefinition::from_yaml(read_yaml).unwrap();
        let read_snap = test_snapshot(
            "wh.read",
            DbActionDialect::Postgres,
            DbActionMode::Read,
            None,
            "secret-pass",
        );
        let read_rule = read_snap.rule("wh.read").unwrap().clone();
        let authority = scoped();
        let ctx = make_context("thread-crash-6");
        let activation =
            NodeAttemptActivation::from_context(read_def.id(), read_def.config_digest(), &ctx)
                .unwrap();
        let policy = NodeRecoveryPolicy::default();
        let journal = authority.open(&activation, &policy).await.unwrap();
        let snap = journal.load_for_tests().await.unwrap();
        let started = snap.ledger_for_tests().start_attempt(1_000).unwrap();
        journal
            .append_for_tests(&snap, started, None)
            .await
            .unwrap();

        let executor = ScriptedDbExecutor::new();
        executor.push_read(Box::new(|_, _, _| {
            Ok(DbReadOutcome::FirstRow {
                row: Some(json_obj(json!({"n": 1}))),
                byte_length: 8,
            })
        }));
        let body = Arc::new(DbActionAttempt::new(
            read_def.clone(),
            read_rule,
            binding_bytes,
            state_types,
            executor.clone(),
            MemorySessionJournal::new(),
            EXEC_ID.to_owned(),
            GENERATION,
            None,
            None,
        ));
        let recoverable =
            RecoverableNode::new(body, read_def.config_digest(), policy, authority, None);
        let out = recoverable
            .execute(&ctx)
            .await
            .expect("read recovers via Class I re-run");
        assert_eq!(out.updates.get("load_res"), Some(&json!({"n": 1})));
        assert_eq!(executor.read_count(), 1);
    }
}

#[test]
fn db_committed_projector_verifies_receipt_and_rejects_tamper() {
    let node_yaml = r#"
id: load_pg
type: db
operation: wh.write
mode: write
statements:
  - sql: "INSERT INTO fact_orders(id) VALUES ($1)"
    params:
      - from: order_id
        type: text
output: [load_res]
"#;
    let def = DbActionNodeDefinition::from_yaml(node_yaml).unwrap();
    let binding_bytes = [0xab_u8; 32];
    let binding_hex = "ab".repeat(32);
    let state_types = BTreeMap::from([
        ("order_id".to_owned(), "str".to_owned()),
        ("load_res".to_owned(), "dict".to_owned()),
    ]);
    let mut state = State::new();
    state.insert("order_id".to_owned(), json!("ord-77"));
    let ctx = NodeContext::new(state, ExecutionConfig::new("thread-proj"), 2);

    let bound = def
        .resolve_bound_params(&BTreeMap::from([("order_id".to_owned(), json!("ord-77"))]))
        .unwrap();
    let act_id = db_activation_id("thread-proj", def.id(), 2, &binding_bytes);
    let effect_hex = db_effect_id_hex(&db_effect_id(
        EXEC_ID,
        GENERATION,
        &act_id,
        &def.statements_digest(),
        &params_digest(&bound),
    ));

    let committed_wire = serde_json::to_vec(&json!({
        "schema_version": "elitea.runtime.db-action-receipt.v1",
        "effect_id": effect_hex,
        "activation_id": act_id,
        "binding_digest": binding_hex,
        "state": "committed",
        "output": {"committed": true, "affected_counts": [4]},
    }))
    .unwrap();
    let wire_sha = sha256_hex(&committed_wire);

    let activation =
        NodeAttemptActivation::from_context(def.id(), def.config_digest(), &ctx).unwrap();
    let authority = NodeAttemptAuthority::for_test_owner_projection(
        &activation,
        [1u8; 32],
        1,
        [2u8; 32],
        [3u8; 32],
    );
    let projector =
        DbActionCommittedProjector::new(def.clone(), state_types, EXEC_ID.to_owned(), GENERATION)
            .unwrap();

    let proof = NodeRecoveryOwnerProof {
        schema: "elitea.pipeline.node-recovery-owner-proof.v1".to_owned(),
        kind: NodeRecoveryOwnerProofKind::CommittedResult,
        execution_id: EXEC_ID.to_owned(),
        generation: GENERATION,
        activation_id: "11".repeat(32),
        attempt: 1,
        expected_revision: 2,
        effect_id: effect_hex.clone(),
        owner_receipt_sha256: wire_sha.clone(),
        owner_receipt_ref: None,
        result_ref: Some(NodeRecoveryResultReference {
            content_id: effect_hex.clone(),
            immutable_version: wire_sha.clone(),
            digest_sha256: wire_sha,
            byte_length: committed_wire.len() as u64,
            media_type: "application/json".to_owned(),
            required_grant_audience: DB_RECEIPT_AUDIENCE.to_owned(),
        }),
    };
    let projected = projector
        .project_committed_result(&ctx, &authority, &proof, &committed_wire)
        .expect("valid DB committed receipt projects");
    assert_eq!(
        projected.updates.get("load_res"),
        Some(&json!({"committed": true, "affected_counts": [4]}))
    );

    // Wrong audience refused.
    let mut bad_aud = proof.clone();
    bad_aud.result_ref.as_mut().unwrap().required_grant_audience =
        "elitea.runtime.http-action-receipt.v1".to_owned();
    let err = projector
        .project_committed_result(&ctx, &authority, &bad_aud, &committed_wire)
        .err()
        .expect("wrong audience refused");
    assert_eq!(err.class, NodeFailureClass::AuthorizationDenied);

    // Tampered effect_id refused.
    let mut bad_eff = proof.clone();
    bad_eff.effect_id = "00".repeat(32);
    let err = projector
        .project_committed_result(&ctx, &authority, &bad_eff, &committed_wire)
        .err()
        .expect("tampered effect_id refused");
    assert_eq!(err.class, NodeFailureClass::AuthorizationDenied);

    // VerifiedNoEffect receipt verified cleanly.
    let no_effect_wire = serde_json::to_vec(&json!({
        "schema_version": "elitea.runtime.db-action-receipt.v1",
        "effect_id": effect_hex,
        "activation_id": act_id,
        "binding_digest": binding_hex,
        "state": "verified_no_effect",
    }))
    .unwrap();
    let no_eff_sha = sha256_hex(&no_effect_wire);
    let no_eff_proof = NodeRecoveryOwnerProof {
        schema: "elitea.pipeline.node-recovery-owner-proof.v1".to_owned(),
        kind: NodeRecoveryOwnerProofKind::VerifiedNoEffect,
        execution_id: EXEC_ID.to_owned(),
        generation: GENERATION,
        activation_id: "11".repeat(32),
        attempt: 1,
        expected_revision: 2,
        effect_id: effect_hex.clone(),
        owner_receipt_sha256: no_eff_sha.clone(),
        owner_receipt_ref: Some(NodeRecoveryResultReference {
            content_id: effect_hex,
            immutable_version: no_eff_sha.clone(),
            digest_sha256: no_eff_sha,
            byte_length: no_effect_wire.len() as u64,
            media_type: "application/json".to_owned(),
            required_grant_audience: DB_RECEIPT_AUDIENCE.to_owned(),
        }),
        result_ref: None,
    };
    projector
        .verify_no_effect_receipt(&ctx, &authority, &no_eff_proof, &no_effect_wire)
        .expect("verified_no_effect receipt passes");
}

#[test]
fn db_settings_timeout_120s_admitted_and_120s_plus_1_refused() {
    let ok_yaml = r#"
state:
  out:
    type: dict
entry_point: q
nodes:
  - id: q
    type: db
    operation: wh.read
    statements:
      - sql: "SELECT 1"
    output: [out]
    settings:
      timeout_ms: 120000
    transition: END
"#;
    assert!(PipelineDefinition::from_yaml(ok_yaml).is_ok());

    let over_yaml = ok_yaml.replace("120000", "120001");
    let err = PipelineDefinition::from_yaml(&over_yaml)
        .err()
        .expect("120001ms must be refused");
    match err {
        PipelineConfigurationError::NodeSettings { refusal, .. } => {
            assert_eq!(refusal, NodeSettingsRefusal::DbTimeoutRange);
        }
        other => panic!("expected NodeSettings DbTimeoutRange, got {other:?}"),
    }
}

#[test]
fn db_node_in_parallel_and_map_fanout_admitted_with_map_param_and_c4_checks() {
    let parallel_yaml = r#"
state:
  results: {type: list}
  out_a: {type: dict}
  out_b: {type: str}
entry_point: fan
nodes:
  - id: fan
    type: parallel
    branches:
      - id: b1
        node: db_branch
      - id: b2
        node: other_branch
    max_concurrency: 2
    wait: all
    error_policy: fail_after_drain
    output: [results]
    transition: END
  - id: db_branch
    type: db
    operation: wh.read
    statements:
      - sql: "SELECT 1"
    output: [out_a]
  - id: other_branch
    type: llm
    input_mapping:
      task: {type: fixed, value: "hi"}
    output: [out_b]
"#;
    let par_def =
        PipelineDefinition::from_yaml(parallel_yaml).expect("Parallel DB branch admitted in 5e-4");
    assert!(par_def.has_db_nodes());
    assert!(
        par_def.db_node_ids().is_empty(),
        "fan-out owned DB node must not appear in top-level db_node_ids"
    );

    let map_yaml = r#"
state:
  items: {type: list}
  run_id: {type: str}
  secret_parent: {type: str}
  results: {type: list}
  out_item: {type: dict}
entry_point: fan_map
nodes:
  - id: fan_map
    type: map
    source: items
    worker: db_worker
    item: item
    index: idx
    broadcast: [run_id]
    outputs: [out_item]
    destination: results
    max_items: 10
    max_concurrency: 8
    transition: END
  - id: db_worker
    type: db
    operation: wh.write
    mode: write
    statements:
      - sql: "INSERT INTO t(run_id, idx, val) VALUES ($1, $2, $3)"
        params:
          - {from: run_id, type: text}
          - {from: idx, type: int8}
          - {from: item, type: text}
    result: {mode: affected_counts}
    output: [out_item]
"#;
    let map_def = PipelineDefinition::from_yaml(map_yaml).expect("Map DB worker admitted in 5e-4");
    assert!(map_def.has_db_nodes());
    assert!(map_def.db_node_ids().is_empty());

    // Map DB worker reading non-broadcast parent key must be refused!
    let bad_map_yaml = map_yaml.replace("from: run_id", "from: secret_parent");
    assert!(
        PipelineDefinition::from_yaml(&bad_map_yaml).is_err(),
        "Map DB worker must not read unbroadcast parent state"
    );

    // Durable tool refusal lifted for DB-only saved pipeline!
    let saved_db_yaml = r#"
state:
  run_id: {type: str}
  out: {type: dict}
entry_point: q1
nodes:
  - id: q1
    type: db
    operation: wh.read
    statements:
      - sql: "SELECT $1"
        params: [{from: run_id, type: text}]
    output: [out]
    transition: END
"#;
    let saved_def = PipelineDefinition::from_yaml(saved_db_yaml).expect("saved DB pipeline");
    assert_eq!(PipelineDefinition::durable_tool_refusal(), None);
    assert!(saved_def.db_node_ids().contains("q1"));
}

#[test]
fn db_compile_refuses_write_node_against_read_rule_and_dialect_mismatch() {
    let write_yaml = r#"
state:
  out:
    type: dict
entry_point: w
nodes:
  - id: w
    type: db
    operation: wh.read_only
    mode: write
    statements:
      - sql: "INSERT INTO t(x) VALUES ($1)"
        params:
          - from: out
            type: json
    output: [out]
    transition: END
"#;
    let def = PipelineDefinition::from_yaml(write_yaml).unwrap();
    let runtimes = PipelineNodeRuntimes::default()
        .with_db_action(
            ScriptedDbExecutor::new(),
            MemorySessionJournal::new(),
            test_snapshot(
                "wh.read_only",
                DbActionDialect::Postgres,
                DbActionMode::Read,
                None,
                "secret-pass",
            ),
        )
        .with_node_recovery_authority(scoped())
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION);
    assert!(
        def.compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes)
            .is_err(),
        "write node against read rule must be refused at bind time"
    );

    // PG $1 SQL bound to MySQL rule must be refused at bind time.
    let pg_sql_yaml = r#"
state:
  p:
    type: str
  out:
    type: dict
entry_point: q
nodes:
  - id: q
    type: db
    operation: wh.mysql
    mode: read
    statements:
      - sql: "SELECT * FROM orders WHERE id = $1"
        params:
          - from: p
            type: text
    input: [p]
    output: [out]
    transition: END
"#;
    let def_mysql = PipelineDefinition::from_yaml(pg_sql_yaml).unwrap();
    let runtimes_mysql = PipelineNodeRuntimes::default()
        .with_db_action(
            ScriptedDbExecutor::new(),
            MemorySessionJournal::new(),
            test_snapshot(
                "wh.mysql",
                DbActionDialect::MySql,
                DbActionMode::Read,
                None,
                "secret-pass",
            ),
        )
        .with_node_recovery_authority(scoped())
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION);
    assert!(
        def_mysql
            .compile_subgraph_with_runtime(Arc::new(MemoryCheckpointer::new()), &runtimes_mysql)
            .is_err(),
        "PG placeholder syntax against MySQL rule must be refused"
    );
}

#[tokio::test]
async fn db_execution_never_logs_sentinel_password_sql_params_or_rows() {
    #[derive(Clone, Default)]
    struct BufWriter(Arc<Mutex<Vec<u8>>>);
    impl Write for BufWriter {
        fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
            self.0.lock().unwrap().extend_from_slice(buf);
            Ok(buf.len())
        }
        fn flush(&mut self) -> std::io::Result<()> {
            Ok(())
        }
    }

    let sentinel_password = "SENTINEL_DB_PASSWORD_9f8e7d";
    let sentinel_param = "SENTINEL_PARAM_VALUE_4c3b2a";
    let sentinel_row = "SENTINEL_ROW_DATA_1a2b3c";
    let sentinel_sql = "SENTINEL_SQL_TABLE_secret_customers";

    let buf = BufWriter::default();
    let make_writer = {
        let buf = buf.clone();
        move || buf.clone()
    };
    let subscriber = tracing_subscriber::fmt()
        .with_max_level(tracing::Level::TRACE)
        .with_writer(make_writer)
        .with_ansi(false)
        .finish();

    let yaml = format!(
        r#"
state:
  customer_key:
    type: str
  res:
    type: dict
entry_point: q
nodes:
  - id: q
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT name FROM {sentinel_sql} WHERE key = $1"
        params:
          - from: customer_key
            type: text
    result:
      mode: first_row
    input: [customer_key]
    output: [res]
    transition: END
"#
    );

    let executor = ScriptedDbExecutor::new();
    executor.push_read(Box::new(move |_, _, _| {
        Ok(DbReadOutcome::FirstRow {
            row: Some(json_obj(json!({"name": sentinel_row}))),
            byte_length: 40,
        })
    }));
    let snapshot = test_snapshot(
        "wh.read",
        DbActionDialect::Postgres,
        DbActionMode::Read,
        None,
        sentinel_password,
    );
    let graph = compile_subgraph(
        &yaml,
        executor,
        MemorySessionJournal::new(),
        snapshot,
        scoped(),
    );

    let mut state = State::new();
    state.insert("customer_key".to_owned(), json!(sentinel_param));

    let guard = tracing::subscriber::set_default(subscriber);
    let out = graph
        .invoke(state, ExecutionConfig::new("thread-sentinel-redaction"))
        .await
        .expect("query succeeds");
    assert_eq!(out.get("res"), Some(&json!({"name": sentinel_row})));
    drop(guard);

    let logs = String::from_utf8(buf.0.lock().unwrap().clone()).unwrap();
    assert!(
        !logs.contains(sentinel_password),
        "password leaked into logs: {logs}"
    );
    assert!(
        !logs.contains(sentinel_param),
        "param value leaked into logs: {logs}"
    );
    assert!(
        !logs.contains(sentinel_row),
        "row value leaked into logs: {logs}"
    );
    assert!(
        !logs.contains(sentinel_sql),
        "SQL text leaked into logs: {logs}"
    );
}

#[tokio::test]
async fn db_write_unknown_outcome_fails_closed_to_class_c_when_session_journal_read_errors() {
    let yaml = r#"
state:
  batch_id:
    type: str
  res:
    type: dict
entry_point: load
nodes:
  - id: load
    type: db
    operation: wh.write
    mode: write
    statements:
      - sql: "INSERT INTO fact(batch_id) VALUES ($1)"
        params:
          - from: batch_id
            type: text
    result:
      mode: affected_counts
    input: [batch_id]
    output: [res]
    transition: END
"#;
    for journal_error in [
        DbActionError::Cancelled,
        DbActionError::DependencyUnavailable,
    ] {
        let executor = ScriptedDbExecutor::new();
        executor.push_write(Box::new(|_, _, _| {
            (Some(4242), Err(DbActionError::UnknownOutcome))
        }));
        let journal = MemorySessionJournal::with_load_error(journal_error);
        let snapshot = test_snapshot(
            "wh.write",
            DbActionDialect::Postgres,
            DbActionMode::Write,
            Some("etl.elitea_effects"),
            "pw",
        );
        let graph = compile_subgraph(yaml, executor.clone(), journal, snapshot, scoped());
        let mut state = State::new();
        state.insert("batch_id".to_owned(), json!("b-journal-err"));
        let err = graph
            .invoke(state, ExecutionConfig::new("thread-journal-err"))
            .await
            .expect_err("must fail closed to Class C reconcile interrupt");
        let adk_rust::graph::GraphError::Interrupted(interrupted) = err else {
            panic!("expected Class C interrupt, got: {err:?}");
        };
        assert!(
            matches!(interrupted.interrupt, Interrupt::Dynamic { .. }),
            "expected dynamic Class C reconcile interrupt"
        );
        assert_eq!(
            executor.reconcile_calls().len(),
            0,
            "reconcile_write must NOT be called with session_id=None when journal read fails"
        );
        assert_eq!(
            executor.write_count(),
            1,
            "write must NOT be blindly re-executed after journal read error"
        );
    }
}

#[test]
fn etl_acceptance_fixtures_parse_with_db_nodes() {
    let base = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../scripts/acceptance/etl/pipelines");
    for fixture in [
        "bronze_ingest.yaml",
        "load_postgres.yaml",
        "load_mysql.yaml",
        "gold_build.yaml",
    ] {
        let path = base.join(fixture);
        let yaml = std::fs::read_to_string(&path)
            .unwrap_or_else(|err| panic!("failed to read {}: {err}", path.display()));
        let def = PipelineDefinition::from_yaml(&yaml)
            .unwrap_or_else(|err| panic!("failed to parse {fixture}: {err}"));
        assert!(def.has_db_nodes(), "{fixture} should contain db nodes");
        assert!(
            !def.db_node_ids().is_empty(),
            "{fixture} should declare top-level db_node_ids"
        );
    }
}

// ---------- 5e-4 Fan-out child harness & proving tests ----------

struct DbTestLease;
impl StateWriterLease for DbTestLease {
    fn ensure_current(&self) -> Result<(), StateWriterLeaseLost> {
        Ok(())
    }
}

#[derive(Default)]
struct DbMemAppender {
    store: Mutex<BTreeMap<String, Checkpoint>>,
}

#[async_trait]
impl Checkpointer for DbMemAppender {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        self.store
            .lock()
            .expect("store")
            .insert(checkpoint.thread_id.clone(), checkpoint.clone());
        Ok(checkpoint.checkpoint_id.clone())
    }

    async fn load(&self, thread_id: &str) -> Result<Option<Checkpoint>, GraphError> {
        Ok(self.store.lock().expect("store").get(thread_id).cloned())
    }

    async fn load_by_id(&self, _checkpoint_id: &str) -> Result<Option<Checkpoint>, GraphError> {
        Ok(None)
    }

    async fn list(&self, _thread_id: &str) -> Result<Vec<Checkpoint>, GraphError> {
        Ok(Vec::new())
    }

    async fn delete(&self, thread_id: &str) -> Result<(), GraphError> {
        self.store.lock().expect("store").remove(thread_id);
        Ok(())
    }
}

#[async_trait]
impl ParallelCheckpointAppender for DbMemAppender {
    async fn append_after(
        &self,
        expected: Option<&Checkpoint>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        let mut guard = self.store.lock().expect("store");
        let existing = guard.get(&candidate.thread_id);
        match (expected, existing) {
            (Some(exp), Some(cur)) if exp.checkpoint_id != cur.checkpoint_id => {
                return Err(GraphError::Other("conflict".to_owned()));
            }
            (None, Some(_)) | (Some(_), None) => {
                return Err(GraphError::Other("conflict".to_owned()));
            }
            _ => {}
        }
        guard.insert(candidate.thread_id.clone(), candidate.clone());
        Ok(candidate.checkpoint_id.clone())
    }
}

#[derive(Default)]
struct DbChildJournalFactory {
    appender: Arc<DbMemAppender>,
}

#[async_trait]
impl NodeRecoveryFactory for DbChildJournalFactory {
    async fn open(
        &self,
        activation: &NodeAttemptActivation,
        policy: &NodeRecoveryPolicy,
    ) -> Result<NodeAttemptJournal, GraphError> {
        let mut ctx = digest::Context::new(&digest::SHA256);
        ctx.update(activation.root_thread_id.as_bytes());
        ctx.update(b"\0");
        ctx.update(activation.node_id.as_bytes());
        ctx.update(&activation.step.to_be_bytes());
        if let Some(visit) = &activation.visit {
            ctx.update(visit);
        }
        let mut id = [0_u8; 32];
        id.copy_from_slice(ctx.finish().as_ref());
        let thread = format!("n1:{}", URL_SAFE_NO_PAD.encode(id));
        Ok(NodeAttemptJournal::bound(
            self.appender.clone(),
            Arc::new(DbTestLease),
            thread,
            id,
            policy.clone(),
        ))
    }
}

#[derive(Default)]
struct DbFanoutAuthority {
    parent: DbMemAppender,
    child_stores: tokio::sync::Mutex<BTreeMap<String, Arc<MemoryCheckpointer>>>,
    child_journals: Mutex<BTreeMap<String, Arc<DbChildJournalFactory>>>,
}

#[async_trait]
impl Checkpointer for DbFanoutAuthority {
    async fn save(&self, checkpoint: &Checkpoint) -> Result<String, GraphError> {
        let existing = self.parent.load(&checkpoint.thread_id).await?;
        self.parent
            .append_after(existing.as_ref(), checkpoint)
            .await
    }

    async fn load(&self, thread_id: &str) -> Result<Option<Checkpoint>, GraphError> {
        self.parent.load(thread_id).await
    }

    async fn load_by_id(&self, _checkpoint_id: &str) -> Result<Option<Checkpoint>, GraphError> {
        Ok(None)
    }

    async fn list(&self, _thread_id: &str) -> Result<Vec<Checkpoint>, GraphError> {
        Ok(Vec::new())
    }

    async fn delete(&self, _thread_id: &str) -> Result<(), GraphError> {
        Ok(())
    }
}

#[async_trait]
impl ParallelCheckpointAppender for DbFanoutAuthority {
    async fn append_after(
        &self,
        expected: Option<&Checkpoint>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        self.parent.append_after(expected, candidate).await
    }
}

#[async_trait]
impl ParallelChildCheckpointerFactory for DbFanoutAuthority {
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
                .or_insert_with(|| Arc::new(DbChildJournalFactory::default())),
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

impl ParallelCheckpointAuthority for DbFanoutAuthority {}

#[derive(Default)]
struct RecordingDbScopeRegistrar {
    registrations: Mutex<Vec<Value>>,
    next_id: AtomicUsize,
    fail_first_n_unavailable: AtomicUsize,
    deny_all: bool,
}

impl RecordingDbScopeRegistrar {
    fn registrations(&self) -> Vec<Value> {
        self.registrations.lock().expect("registrations").clone()
    }
}

#[async_trait]
impl SavedChildScopeRegistrar for RecordingDbScopeRegistrar {
    async fn register_scope(
        &self,
        registration_json: Vec<u8>,
    ) -> Result<SavedChildScopeRef, HttpActionError> {
        if self.deny_all {
            return Err(HttpActionError::PolicyDenied);
        }
        let remaining = self.fail_first_n_unavailable.load(Ordering::SeqCst);
        if remaining > 0
            && self
                .fail_first_n_unavailable
                .compare_exchange(remaining, remaining - 1, Ordering::SeqCst, Ordering::SeqCst)
                .is_ok()
        {
            return Err(HttpActionError::DependencyUnavailable);
        }
        let parsed: Value = serde_json::from_slice(&registration_json)
            .map_err(|_| HttpActionError::InvalidInput)?;
        self.registrations
            .lock()
            .expect("registrations")
            .push(parsed);
        let seq = self.next_id.fetch_add(1, Ordering::SeqCst) + 1;
        let scope_id = crate::sandbox::code_recovery::hex(
            digest::digest(&digest::SHA256, format!("db-scope-{seq}").as_bytes()).as_ref(),
        );
        let digest_sha256 = crate::sandbox::code_recovery::hex(
            digest::digest(&digest::SHA256, &registration_json).as_ref(),
        );
        Ok(SavedChildScopeRef {
            scope_id,
            revision: 1,
            digest_sha256,
        })
    }
}

struct SemaphoreBoundedDbExecutor {
    limits: DbConnectionLimits,
    in_flight: AtomicUsize,
    max_in_flight: AtomicUsize,
    recorded_writes: Mutex<Vec<(String, String)>>,
    hold_duration: Duration,
}

impl SemaphoreBoundedDbExecutor {
    fn new(limits: DbConnectionLimits, hold_duration: Duration) -> Arc<Self> {
        Arc::new(Self {
            limits,
            in_flight: AtomicUsize::new(0),
            max_in_flight: AtomicUsize::new(0),
            recorded_writes: Mutex::new(Vec::new()),
            hold_duration,
        })
    }

    fn max_in_flight(&self) -> usize {
        self.max_in_flight.load(Ordering::SeqCst)
    }

    fn recorded_writes(&self) -> Vec<(String, String)> {
        self.recorded_writes.lock().expect("writes").clone()
    }
}

#[async_trait]
impl PipelineDbActionExecutor for SemaphoreBoundedDbExecutor {
    async fn execute_read(
        &self,
        _rule: &DbActionFrozenRuleV1,
        _sql: &str,
        _params: &[BoundDbParam],
        _result: &DbResultContract,
        timeout: Duration,
    ) -> Result<DbReadOutcome, DbActionError> {
        let _permit = self.limits.acquire(timeout).await?;
        Ok(DbReadOutcome::Rows {
            rows: vec![Value::Object(Map::from_iter([(
                "ok".to_owned(),
                json!(true),
            )]))],
            byte_length: 12,
        })
    }

    async fn execute_write(
        &self,
        _rule: &DbActionFrozenRuleV1,
        _statements: &[(&str, &[BoundDbParam])],
        _marker_table: &str,
        effect_id_hex: &str,
        tx_timeout: Duration,
        session_journal: &dyn DbSessionJournal,
        session_key: &DbSessionKey,
    ) -> Result<DbWriteOutcome, DbActionError> {
        let _permit = self.limits.acquire(tx_timeout).await?;
        let current = self.in_flight.fetch_add(1, Ordering::SeqCst) + 1;
        self.max_in_flight.fetch_max(current, Ordering::SeqCst);
        let session_id = 9000 + current as u64;
        session_journal
            .record_session(session_key, session_id)
            .await?;
        self.recorded_writes
            .lock()
            .expect("writes")
            .push((session_key.thread_id.clone(), effect_id_hex.to_owned()));
        tokio::time::sleep(self.hold_duration).await;
        self.in_flight.fetch_sub(1, Ordering::SeqCst);
        Ok(DbWriteOutcome {
            affected_counts: vec![1],
            session_id,
        })
    }

    async fn reconcile_write(
        &self,
        _rule: &DbActionFrozenRuleV1,
        _marker_table: &str,
        _effect_id_hex: &str,
        _session_id: Option<u64>,
        _max_wait: Duration,
    ) -> Result<DbReconcileOutcome, DbActionError> {
        Ok(DbReconcileOutcome::VerifiedNoEffect)
    }
}

/// 5e-4: `Map max_concurrency: 8` against the shared per-execution 4-permit
/// `DbConnectionLimits` semaphore caps active DB calls at <= 4 (items 5..8
/// queue & succeed) and produces 8 distinct child-scoped `m1:` threads and
/// distinct `effect_id`s with `SavedChildPurpose::NestedDb`.
#[tokio::test]
async fn map_max_concurrency_8_caps_at_4_permits_and_distinct_child_effect_ids() {
    const MAP_DB_YAML: &str = r#"
state:
  items: {type: list}
  results: {type: list}
  receipt: {type: dict}
entry_point: fan_db
nodes:
  - id: fan_db
    type: map
    source: items
    worker: load_item
    item: item
    index: idx
    outputs: [receipt]
    destination: results
    max_items: 8
    max_concurrency: 8
    on_error: stop
    join: append
    transition: END
  - id: load_item
    type: db
    operation: wh.write
    mode: write
    statements:
      - sql: "INSERT INTO fact(val) VALUES ($1)"
        params:
          - {from: item, type: text}
    result: {mode: affected_counts}
    output: [receipt]
"#;
    let worker_sem = DbConnectionLimits::default_worker_semaphore();
    let limits = DbConnectionLimits::for_execution(worker_sem);
    let executor = SemaphoreBoundedDbExecutor::new(limits, Duration::from_millis(60));
    let journal = MemorySessionJournal::new();
    let snapshot = test_snapshot(
        "wh.write",
        DbActionDialect::Postgres,
        DbActionMode::Write,
        Some("etl.elitea_effects"),
        "pw",
    );
    let registrar = Arc::new(RecordingDbScopeRegistrar::default());
    let authority = Arc::new(DbFanoutAuthority::default());
    let binding = ParallelCompilerBinding::for_tests(
        authority.clone(),
        tokio::time::Instant::now() + Duration::from_secs(30),
        None,
    );
    let root_identity = SavedChildRootIdentity {
        application_id: ApplicationId::from_test_number(31),
        version_id: ApplicationVersionId::from_test_number(41),
        frozen_definition_sha256: "33".repeat(32),
    };
    let runtimes = PipelineNodeRuntimes::default()
        .with_parallel(binding)
        .with_node_recovery_authority(Arc::new(DbChildJournalFactory::default()))
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_db_action(executor.clone(), journal, snapshot)
        .with_saved_child_registrar(registrar.clone())
        .with_root_source_identity(root_identity);

    let def = PipelineDefinition::from_yaml(MAP_DB_YAML).expect("parse map DB pipeline");
    // Under the discovery floor (ADR-0080) no item writes before an approval.
    let floored = def
        .compile_with_runtime(
            "map_db_floor",
            authority.clone(),
            None,
            &runtimes
                .clone()
                .with_tool_policy(super::floor_gate::tests::floored_policy(
                    elitea_agent_runtime::approval_policy::RiskTier::Low,
                )),
        )
        .expect("compile floored map DB pipeline")
        .invoke(
            State::from([("items".to_owned(), json!(["i0", "i1"]))]),
            ExecutionConfig::new("root-map-db-floor"),
        )
        .await;
    assert!(matches!(floored, Err(GraphError::Interrupted(_))));
    assert_eq!(executor.recorded_writes().len(), 0);
    assert_eq!(registrar.registrations().len(), 0);
    let graph = def
        .compile_with_runtime("map_db_conc8", authority, None, &runtimes)
        .expect("compile map DB pipeline");

    let mut initial = State::new();
    initial.insert(
        "items".to_owned(),
        json!(["i0", "i1", "i2", "i3", "i4", "i5", "i6", "i7"]),
    );
    let final_state = graph
        .invoke(initial, ExecutionConfig::new("root-map-db-8"))
        .await
        .expect("all 8 map DB writes must succeed through 4-permit semaphore");

    let results = final_state["results"].as_array().expect("results list");
    assert_eq!(results.len(), 8);
    for entry in results {
        assert_eq!(entry["status"], "succeeded");
        assert_eq!(entry["outputs"]["receipt"]["committed"], true);
    }

    assert!(
        executor.max_in_flight() <= 4,
        "shared per-execution semaphore must cap concurrent DB calls at 4, saw {}",
        executor.max_in_flight()
    );
    assert_eq!(
        executor.max_in_flight(),
        4,
        "expected 4 concurrent DB calls saturating per-execution semaphore under max_concurrency: 8"
    );

    let writes = executor.recorded_writes();
    assert_eq!(writes.len(), 8);
    let threads: BTreeSet<&str> = writes.iter().map(|(t, _)| t.as_str()).collect();
    let effects: BTreeSet<&str> = writes.iter().map(|(_, e)| e.as_str()).collect();
    assert_eq!(
        threads.len(),
        8,
        "each Map item must use a distinct m1: thread"
    );
    assert_eq!(
        effects.len(),
        8,
        "each Map item must produce a distinct effect_id"
    );
    for thread in &threads {
        assert!(thread.starts_with("m1:") && !thread.contains('/'));
    }

    let regs = registrar.registrations();
    assert_eq!(regs.len(), 8);
    for reg in &regs {
        assert_eq!(reg["family"]["kind"], "map_item");
        assert_eq!(reg["family"]["owned_node_id"], "load_item");
        assert_eq!(reg["purposes"], json!(["nested_db"]));
    }
}

/// 5e-4: Class C uncertain DB write in a Parallel branch stops ONLY that child
/// (0 blind retries, typed failed join entry) while sibling DB branch completes.
#[tokio::test]
async fn parallel_db_class_c_uncertain_write_stops_only_that_child_while_sibling_completes() {
    const PARALLEL_DB_YAML: &str = r#"
state:
  results: {type: list}
  pg_out: {type: dict}
  my_out: {type: dict}
entry_point: load_both
nodes:
  - id: load_both
    type: parallel
    branches:
      - id: write_pg
        node: db_write
      - id: read_pg
        node: db_read
    max_concurrency: 2
    wait: all
    on_error: continue
    join: append
    output: [results]
    transition: END
  - id: db_write
    type: db
    operation: wh.write
    mode: write
    statements:
      - sql: "INSERT INTO fact(x) VALUES ('a')"
    result: {mode: affected_counts}
    output: [pg_out]
  - id: db_read
    type: db
    operation: wh.write
    mode: read
    statements:
      - sql: "SELECT 1 AS ok"
    result: {mode: first_row}
    output: [my_out]
"#;
    let executor = ScriptedDbExecutor::new();
    executor.push_write(Box::new(|_, _, _| {
        (Some(777), Err(DbActionError::UnknownOutcome))
    }));
    executor.push_reconcile(Box::new(|_, _, _| Ok(DbReconcileOutcome::Undecidable)));
    executor.push_read(Box::new(|_, _, _| {
        Ok(DbReadOutcome::FirstRow {
            row: Some(Map::from_iter([("ok".to_owned(), json!(1))])),
            byte_length: 8,
        })
    }));

    let journal = MemorySessionJournal::new();
    let snapshot = test_snapshot(
        "wh.write",
        DbActionDialect::Postgres,
        DbActionMode::Write,
        Some("etl.elitea_effects"),
        "pw",
    );
    let registrar = Arc::new(RecordingDbScopeRegistrar::default());
    let authority = Arc::new(DbFanoutAuthority::default());
    let binding = ParallelCompilerBinding::for_tests(
        authority.clone(),
        tokio::time::Instant::now() + Duration::from_secs(30),
        None,
    );
    let root_identity = SavedChildRootIdentity {
        application_id: ApplicationId::from_test_number(31),
        version_id: ApplicationVersionId::from_test_number(41),
        frozen_definition_sha256: "44".repeat(32),
    };
    let runtimes = PipelineNodeRuntimes::default()
        .with_parallel(binding)
        .with_node_recovery_authority(Arc::new(DbChildJournalFactory::default()))
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_db_action(executor.clone(), journal, snapshot)
        .with_saved_child_registrar(registrar.clone())
        .with_root_source_identity(root_identity);

    let def = PipelineDefinition::from_yaml(PARALLEL_DB_YAML).expect("parse parallel DB pipeline");
    let graph = def
        .compile_with_runtime("parallel_db_class_c", authority, None, &runtimes)
        .expect("compile parallel DB pipeline");

    let final_state = graph
        .invoke(State::new(), ExecutionConfig::new("root-parallel-db-c"))
        .await
        .expect("root completes under on_error: continue when one DB child is Class C");

    assert_eq!(
        executor.write_count(),
        1,
        "Class C DB child must never blindly retry"
    );
    assert_eq!(executor.read_count(), 1, "sibling DB branch must complete");
    let results = final_state["results"].as_array().expect("results list");
    assert_eq!(results.len(), 2);
    let failed = results
        .iter()
        .find(|entry| entry["status"] == "failed")
        .expect("uncertain write branch must record failed");
    assert_eq!(failed["status"], "failed");
    let ok = results
        .iter()
        .find(|entry| entry["status"] == "succeeded")
        .expect("sibling read branch must record succeeded");
    assert_eq!(ok["outputs"]["my_out"]["ok"], 1);
}

/// 5e-4: Fail-closed missing/denied scope registrar produces 0 DB dials, and
/// transient `DependencyUnavailable` during scope registration retries cleanly
/// within `attempt = 0`.
#[tokio::test]
async fn fanout_db_child_fails_closed_without_or_denied_scope_and_retries_transient_unavailable() {
    const MAP_DB_YAML: &str = r#"
state:
  items: {type: list}
  results: {type: list}
  out: {type: dict}
entry_point: fan_db
nodes:
  - id: fan_db
    type: map
    source: items
    worker: q1
    item: item
    index: idx
    outputs: [out]
    destination: results
    max_items: 2
    max_concurrency: 1
    on_error: stop
    join: append
    transition: END
  - id: q1
    type: db
    operation: wh.read
    mode: read
    statements:
      - sql: "SELECT $1"
        params: [{from: item, type: text}]
    result: {mode: first_row}
    output: [out]
"#;
    let snapshot = test_snapshot(
        "wh.read",
        DbActionDialect::Postgres,
        DbActionMode::Read,
        None,
        "pw",
    );
    let root_identity = SavedChildRootIdentity {
        application_id: ApplicationId::from_test_number(31),
        version_id: ApplicationVersionId::from_test_number(41),
        frozen_definition_sha256: "55".repeat(32),
    };

    // 1. Missing registrar -> fails closed, 0 DB dials.
    let exec_missing = ScriptedDbExecutor::new();
    let auth1 = Arc::new(DbFanoutAuthority::default());
    let binding1 = ParallelCompilerBinding::for_tests(
        auth1.clone(),
        tokio::time::Instant::now() + Duration::from_secs(30),
        None,
    );
    let runtimes1 = PipelineNodeRuntimes::default()
        .with_parallel(binding1)
        .with_node_recovery_authority(Arc::new(DbChildJournalFactory::default()))
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_db_action(
            exec_missing.clone(),
            MemorySessionJournal::new(),
            snapshot.clone(),
        );
    let graph1 = PipelineDefinition::from_yaml(MAP_DB_YAML)
        .unwrap()
        .compile_with_runtime("map_db_no_reg", auth1, None, &runtimes1)
        .unwrap();
    let mut initial = State::new();
    initial.insert("items".to_owned(), json!(["x"]));
    assert!(
        graph1
            .invoke(initial.clone(), ExecutionConfig::new("root-no-reg"))
            .await
            .is_err(),
        "missing scope registrar must fail closed"
    );
    assert_eq!(
        exec_missing.read_count(),
        0,
        "0 DB dials when registrar is absent"
    );

    // 2. Denied/foreign scope registrar -> fails closed, 0 DB dials.
    let exec_denied = ScriptedDbExecutor::new();
    let denied_reg = Arc::new(RecordingDbScopeRegistrar {
        deny_all: true,
        ..RecordingDbScopeRegistrar::default()
    });
    let auth2 = Arc::new(DbFanoutAuthority::default());
    let binding2 = ParallelCompilerBinding::for_tests(
        auth2.clone(),
        tokio::time::Instant::now() + Duration::from_secs(30),
        None,
    );
    let runtimes2 = PipelineNodeRuntimes::default()
        .with_parallel(binding2)
        .with_node_recovery_authority(Arc::new(DbChildJournalFactory::default()))
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_db_action(
            exec_denied.clone(),
            MemorySessionJournal::new(),
            snapshot.clone(),
        )
        .with_saved_child_registrar(denied_reg)
        .with_root_source_identity(root_identity.clone());
    let graph2 = PipelineDefinition::from_yaml(MAP_DB_YAML)
        .unwrap()
        .compile_with_runtime("map_db_denied_reg", auth2, None, &runtimes2)
        .unwrap();
    assert!(
        graph2
            .invoke(initial.clone(), ExecutionConfig::new("root-denied-reg"))
            .await
            .is_err(),
        "denied scope registrar must fail closed"
    );
    assert_eq!(
        exec_denied.read_count(),
        0,
        "0 DB dials when scope registration is denied"
    );

    // 3. Transient DependencyUnavailable on first registration -> retries cleanly within attempt 0.
    let exec_retry = ScriptedDbExecutor::new();
    exec_retry.push_read(Box::new(|_, _, _| {
        Ok(DbReadOutcome::FirstRow {
            row: Some(Map::from_iter([("v".to_owned(), json!("ok"))])),
            byte_length: 8,
        })
    }));
    let flaky_reg = Arc::new(RecordingDbScopeRegistrar {
        fail_first_n_unavailable: AtomicUsize::new(1),
        ..RecordingDbScopeRegistrar::default()
    });
    let auth3 = Arc::new(DbFanoutAuthority::default());
    let binding3 = ParallelCompilerBinding::for_tests(
        auth3.clone(),
        tokio::time::Instant::now() + Duration::from_secs(30),
        None,
    );
    let runtimes3 = PipelineNodeRuntimes::default()
        .with_parallel(binding3)
        .with_node_recovery_authority(Arc::new(DbChildJournalFactory::default()))
        .with_execution_id(EXEC_ID)
        .with_execution_generation(GENERATION)
        .with_db_action(exec_retry.clone(), MemorySessionJournal::new(), snapshot)
        .with_saved_child_registrar(flaky_reg.clone())
        .with_root_source_identity(root_identity);
    let graph3 = PipelineDefinition::from_yaml(MAP_DB_YAML)
        .unwrap()
        .compile_with_runtime("map_db_retry_reg", auth3, None, &runtimes3)
        .unwrap();
    let final_state = graph3
        .invoke(initial, ExecutionConfig::new("root-retry-reg"))
        .await
        .expect("transient DependencyUnavailable during scope registration must retry and succeed");
    assert_eq!(exec_retry.read_count(), 1);
    assert_eq!(flaky_reg.registrations().len(), 1);
    assert_eq!(final_state["results"][0]["outputs"]["out"]["v"], "ok");
}

/// SEC-5E4-01: `SavedChildPurpose::NestedDb` re-verifies with Main before EVERY
/// direct DB dial; when Main revokes/denies the scope between two DB visits in
/// the same child, the second visit fails closed (`AuthorizationDenied`) with 0
/// DB dials.
#[tokio::test]
async fn nested_db_re_verifies_scope_each_visit_and_fails_closed_on_revocation_with_zero_dials() {
    struct RevocableRegistrar {
        calls: AtomicUsize,
        revoked: std::sync::atomic::AtomicBool,
    }
    #[async_trait]
    impl SavedChildScopeRegistrar for RevocableRegistrar {
        async fn register_scope(
            &self,
            _registration_json: Vec<u8>,
        ) -> Result<SavedChildScopeRef, HttpActionError> {
            self.calls.fetch_add(1, Ordering::SeqCst);
            if self.revoked.load(Ordering::SeqCst) {
                return Err(HttpActionError::PolicyDenied);
            }
            Ok(SavedChildScopeRef {
                scope_id: "aa".repeat(32),
                revision: 1,
                digest_sha256: "bb".repeat(32),
            })
        }
    }

    let node_yaml = r#"
id: q_rev
type: db
operation: wh.read
mode: read
statements:
  - sql: "SELECT 1 AS v"
result: {mode: first_row}
output: [out]
"#;
    let def = DbActionNodeDefinition::from_yaml(node_yaml).expect("parse read node");
    let snapshot = test_snapshot(
        "wh.read",
        DbActionDialect::Postgres,
        DbActionMode::Read,
        None,
        "pw",
    );
    let rule = snapshot.rule("wh.read").expect("rule").clone();
    let binding_bytes = rule.binding_digest_bytes().expect("binding digest");
    let state_types = BTreeMap::from([("out".to_owned(), "dict".to_owned())]);

    let registrar = Arc::new(RevocableRegistrar {
        calls: AtomicUsize::new(0),
        revoked: std::sync::atomic::AtomicBool::new(false),
    });
    let root = SavedChildRootIdentity {
        application_id: ApplicationId::from_test_number(31),
        version_id: ApplicationVersionId::from_test_number(41),
        frozen_definition_sha256: "66".repeat(32),
    };
    let provider: Arc<
        dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider,
    > = Arc::new(RegisteredSavedChildScopeProvider::for_direct_fanout_child(
        registrar.clone(),
        None,
        &root,
        true,
        "fan_db",
        "q_rev",
        1,
        0,
        "e1:root",
        "m1:item-0",
        &def.config_digest(),
        vec![SavedChildPurpose::NestedDb],
    ));

    let executor = ScriptedDbExecutor::new();
    executor.push_read(Box::new(|_, _, _| {
        Ok(DbReadOutcome::FirstRow {
            row: Some(Map::from_iter([("v".to_owned(), json!(1))])),
            byte_length: 8,
        })
    }));
    let body = Arc::new(
        DbActionAttempt::new(
            def.clone(),
            rule,
            binding_bytes,
            state_types,
            executor.clone(),
            MemorySessionJournal::new(),
            EXEC_ID.to_owned(),
            GENERATION,
            None,
            None,
        )
        .with_saved_child_scope(Some(provider), true),
    );
    let authority = scoped();
    let policy = NodeRecoveryPolicy::default();
    let recoverable = RecoverableNode::new(body, def.config_digest(), policy, authority, None);

    // Visit 1 (step 1): granted -> 1 DB dial, 1 scope verification call.
    let ctx1 = NodeContext::new(State::new(), ExecutionConfig::new("m1:item-0"), 1);
    let out1 = recoverable.execute(&ctx1).await.expect("visit 1 succeeds");
    assert_eq!(out1.updates.get("out"), Some(&json!({"v": 1})));
    assert_eq!(executor.read_count(), 1);
    assert_eq!(registrar.calls.load(Ordering::SeqCst), 1);

    // Revoke scope on Main before visit 2 (step 2).
    registrar.revoked.store(true, Ordering::SeqCst);
    let ctx2 = NodeContext::new(State::new(), ExecutionConfig::new("m1:item-0"), 2);
    let err2 = recoverable
        .execute(&ctx2)
        .await
        .err()
        .expect("revoked scope must fail closed on visit 2");
    assert!(
        err2.to_string().contains("pipeline.node_recovery.failed"),
        "unexpected error: {err2}"
    );
    assert_eq!(
        registrar.calls.load(Ordering::SeqCst),
        2,
        "visit 2 must re-verify scope with Main"
    );
    assert_eq!(
        executor.read_count(),
        1,
        "0 additional DB dials after scope revocation"
    );
}

/// SEC-5E4-02: Crash-reclaimed (`recovering_started = true`) DB write child MUST
/// preserve `ReplaySafety::UnknownExternalEffect { effect_id }` on expired
/// execution deadline or scope failure: 0 blind re-executions, NEVER
/// `on_error: continue`d, stops child with `CHILD_EFFECT_UNKNOWN_CODE`.
#[tokio::test]
async fn crash_reclaimed_write_preserves_unknown_external_effect_on_expired_deadline_or_scope_failure()
 {
    let node_yaml = r#"
id: load_pg
type: db
operation: wh.write
mode: write
statements:
  - sql: "INSERT INTO fact_orders(id) VALUES ($1)"
    params:
      - from: order_id
        type: text
result: {mode: affected_counts}
input: [order_id]
output: [load_res]
"#;
    let def = DbActionNodeDefinition::from_yaml(node_yaml).expect("parse write node");
    let admitted_settings = super::compiler::AdmittedNodeSettings {
        settings: elitea_agent_runtime::graph::node_settings::NodeSettings {
            on_error: elitea_agent_runtime::graph::node_settings::OnNodeError::Continue,
            error_transition: None,
            always_output_data: false,
            execute_once: false,
            retry_on_fail: true,
            max_tries: Some(3),
            wait_between_tries_ms: Some(1),
            timeout_ms: None,
        },
        family: super::compiler::AdmittedNodeFamily::Db,
        outputs: vec![("load_res".to_owned(), "dict".to_owned())],
        router_default: None,
    };
    let policy = admitted_settings
        .settings
        .to_recovery_policy()
        .expect("recovery policy");
    let snapshot = test_snapshot(
        "wh.write",
        DbActionDialect::Postgres,
        DbActionMode::Write,
        Some("etl.elitea_effects"),
        "pw",
    );
    let rule = snapshot.rule("wh.write").expect("rule").clone();
    let binding_bytes = rule.binding_digest_bytes().expect("binding digest");
    let state_types = BTreeMap::from([
        ("order_id".to_owned(), "str".to_owned()),
        ("load_res".to_owned(), "dict".to_owned()),
    ]);
    let root = SavedChildRootIdentity {
        application_id: ApplicationId::from_test_number(31),
        version_id: ApplicationVersionId::from_test_number(41),
        frozen_definition_sha256: "77".repeat(32),
    };

    for (case_name, expired_deadline, deny_scope) in [
        ("expired_deadline", true, false),
        ("scope_denied", false, true),
    ] {
        let authority = scoped();
        let mut state = State::new();
        state.insert("order_id".to_owned(), json!("ord-sec-02"));
        state.insert(
            super::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
            json!("99".repeat(32)),
        );
        let ctx = NodeContext::new(state, ExecutionConfig::new("m1:item-crash"), 1);
        let activation =
            NodeAttemptActivation::from_context(def.id(), def.config_digest(), &ctx).unwrap();
        let journal = authority.open(&activation, &policy).await.unwrap();
        let snap = journal.load_for_tests().await.unwrap();
        let started = snap.ledger_for_tests().start_attempt(1_000).unwrap();
        journal
            .append_for_tests(&snap, started, None)
            .await
            .unwrap();

        let executor = ScriptedDbExecutor::new();
        let reg = Arc::new(RecordingDbScopeRegistrar {
            deny_all: deny_scope,
            ..RecordingDbScopeRegistrar::default()
        });
        let provider: Arc<
            dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider,
        > = Arc::new(RegisteredSavedChildScopeProvider::for_direct_fanout_child(
            reg,
            None,
            &root,
            true,
            "fan_db",
            "load_pg",
            1,
            0,
            "e1:root",
            "m1:item-crash",
            &def.config_digest(),
            vec![SavedChildPurpose::NestedDb],
        ));
        let deadline = if expired_deadline {
            Some(tokio::time::Instant::now() - Duration::from_secs(1))
        } else {
            Some(tokio::time::Instant::now() + Duration::from_secs(30))
        };
        let body = Arc::new(
            DbActionAttempt::new(
                def.clone(),
                rule.clone(),
                binding_bytes,
                state_types.clone(),
                executor.clone(),
                MemorySessionJournal::new(),
                EXEC_ID.to_owned(),
                GENERATION,
                None,
                deadline,
            )
            .with_saved_child_scope(Some(provider), true),
        );
        let recoverable =
            RecoverableNode::new(body, def.config_digest(), policy.clone(), authority, None)
                .with_settings(
                    admitted_settings.clone(),
                    Some(Arc::new(EXEC_ID.to_owned())),
                );
        let err = recoverable
            .execute(&ctx)
            .await
            .err()
            .expect("crash-reclaimed write must NEVER continue or silently succeed");
        assert!(
            err.to_string().contains("child_effect_unknown"),
            "{case_name}: expected CHILD_EFFECT_UNKNOWN_CODE, got: {err}"
        );
        assert_eq!(
            executor.write_count(),
            0,
            "{case_name}: must perform 0 blind write re-executions"
        );
    }
}

/// SEC-5E4-03: Parent-loop revisits of a saved child pipeline reuse
/// `(thread_id, step)` with distinct `APPLICATION_VISIT_STATE_KEY` digests;
/// `db_node_activation_id` folds that visit digest so each visit gets a distinct
/// `activation_id`, distinct `<marker_table>` `effect_id`, distinct `d1:`
/// session journal key, and exact `DbActionCommittedProjector` verification.
#[tokio::test]
async fn looped_saved_child_visits_produce_distinct_effect_ids_and_projector_verifies_exact_visit()
{
    let node_yaml = r#"
id: load_pg
type: db
operation: wh.write
mode: write
statements:
  - sql: "INSERT INTO fact_orders(id) VALUES ($1)"
    params:
      - from: order_id
        type: text
result: {mode: affected_counts}
input: [order_id]
output: [load_res]
"#;
    let def = DbActionNodeDefinition::from_yaml(node_yaml).expect("parse write node");
    let snapshot = test_snapshot(
        "wh.write",
        DbActionDialect::Postgres,
        DbActionMode::Write,
        Some("etl.elitea_effects"),
        "pw",
    );
    let rule = snapshot.rule("wh.write").expect("rule").clone();
    let binding_bytes = rule.binding_digest_bytes().expect("binding digest");
    let state_types = BTreeMap::from([
        ("order_id".to_owned(), "str".to_owned()),
        ("load_res".to_owned(), "dict".to_owned()),
    ]);

    let make_visit_ctx = |visit_hex: &str| {
        let mut state = State::new();
        state.insert("order_id".to_owned(), json!("ord-loop"));
        state.insert(
            super::application::APPLICATION_VISIT_STATE_KEY.to_owned(),
            json!(visit_hex),
        );
        NodeContext::new(state, ExecutionConfig::new("root/child_agent"), 1)
    };
    let ctx_v1 = make_visit_ctx(&"11".repeat(32));
    let ctx_v2 = make_visit_ctx(&"22".repeat(32));

    let act1 = db_node_activation_id(&ctx_v1, def.id(), 1, &binding_bytes);
    let act2 = db_node_activation_id(&ctx_v2, def.id(), 1, &binding_bytes);
    assert_ne!(
        act1, act2,
        "looped saved-child visits must derive distinct activation_ids"
    );

    // Root context without APPLICATION_VISIT_STATE_KEY preserves exact db_activation_id.
    let ctx_root = NodeContext::new(State::new(), ExecutionConfig::new("root-only"), 1);
    assert_eq!(
        db_node_activation_id(&ctx_root, def.id(), 1, &binding_bytes),
        db_activation_id("root-only", def.id(), 1, &binding_bytes)
    );

    let executor = ScriptedDbExecutor::new();
    let seen_effects = Arc::new(Mutex::new(Vec::<String>::new()));
    for sid in [4001_u64, 4002_u64] {
        let seen = Arc::clone(&seen_effects);
        executor.push_write(Box::new(move |_, _, effect_hex| {
            seen.lock().unwrap().push(effect_hex.to_owned());
            (
                Some(sid),
                Ok(DbWriteOutcome {
                    affected_counts: vec![1],
                    session_id: sid,
                }),
            )
        }));
    }
    let session_journal = MemorySessionJournal::new();
    let body = Arc::new(DbActionAttempt::new(
        def.clone(),
        rule.clone(),
        binding_bytes,
        state_types.clone(),
        executor.clone(),
        session_journal.clone(),
        EXEC_ID.to_owned(),
        GENERATION,
        None,
        None,
    ));
    let authority = scoped();
    let policy = NodeRecoveryPolicy::default();
    let recoverable = RecoverableNode::new(body, def.config_digest(), policy, authority, None);

    recoverable
        .execute(&ctx_v1)
        .await
        .expect("visit 1 succeeds");
    recoverable
        .execute(&ctx_v2)
        .await
        .expect("visit 2 succeeds");

    let effects = seen_effects.lock().unwrap().clone();
    assert_eq!(effects.len(), 2);
    assert_ne!(
        effects[0], effects[1],
        "looped saved-child visits must produce distinct marker effect_ids"
    );
    assert_eq!(
        session_journal.recorded().len(),
        2,
        "looped saved-child visits must record distinct DbSessionJournal keys"
    );

    // DbActionCommittedProjector verifies exact visit receipt and rejects cross-visit replay.
    let projector =
        DbActionCommittedProjector::new(def.clone(), state_types, EXEC_ID.to_owned(), GENERATION)
            .expect("projector");
    let receipt_v1 = serde_json::to_vec(&json!({
        "schema_version": "elitea.runtime.db-action-receipt.v1",
        "effect_id": effects[0],
        "activation_id": act1,
        "binding_digest": rule.binding_digest(),
        "state": "committed",
        "output": {"committed": true, "affected_counts": [1]},
    }))
    .unwrap();
    let wire_sha = sha256_hex(&receipt_v1);
    let proof_v1 = NodeRecoveryOwnerProof {
        schema: "elitea.pipeline.node-recovery-owner-proof.v1".to_owned(),
        kind: NodeRecoveryOwnerProofKind::CommittedResult,
        execution_id: EXEC_ID.to_owned(),
        generation: GENERATION,
        activation_id: "11".repeat(32),
        attempt: 1,
        expected_revision: 2,
        effect_id: effects[0].clone(),
        owner_receipt_sha256: wire_sha.clone(),
        owner_receipt_ref: None,
        result_ref: Some(NodeRecoveryResultReference {
            content_id: effects[0].clone(),
            immutable_version: wire_sha.clone(),
            digest_sha256: wire_sha,
            byte_length: receipt_v1.len() as u64,
            media_type: "application/json".to_owned(),
            required_grant_audience: DB_RECEIPT_AUDIENCE.to_owned(),
        }),
    };
    let activation_v1 =
        NodeAttemptActivation::from_context(def.id(), def.config_digest(), &ctx_v1).unwrap();
    let auth_v1 = NodeAttemptAuthority::for_test_owner_projection(
        &activation_v1,
        [1u8; 32],
        1,
        [2u8; 32],
        [3u8; 32],
    );
    let projected = projector
        .project_committed_result(&ctx_v1, &auth_v1, &proof_v1, &receipt_v1)
        .expect("matching visit 1 receipt accepted");
    assert_eq!(
        projected.updates.get("load_res"),
        Some(&json!({"committed": true, "affected_counts": [1]}))
    );
    assert!(
        projector
            .project_committed_result(&ctx_v2, &auth_v1, &proof_v1, &receipt_v1)
            .is_err(),
        "visit 1 receipt must be refused on visit 2"
    );
}
