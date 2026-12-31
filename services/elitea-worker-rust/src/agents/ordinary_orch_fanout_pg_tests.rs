//! Track D2b end-to-end PostgreSQL 18 proofs for Ordinary/Orchestrator roots
//! invoking fan-out (`Parallel`/`Map`) saved pipelines across Topologies A, B, C,
//! and chained two-level `[pt1:1, pt1:2]` dynamic fan-out receipts.

use std::collections::{BTreeSet, HashMap};
use std::sync::{Arc, Mutex};

use adk_rust::graph::{Checkpoint, Checkpointer};
use adk_rust::{Content, Event, Part};
use elitea_agent_runtime::graph::fanout::decision_hub::DecisionHub;
use elitea_agent_runtime::graph::fanout::runner::{
    AckResult, DecisionBatch, DecisionError, DecisionSource, FetchedDecision,
};
use elitea_object_ids::{ApplicationId, ApplicationVersionId, ProjectId};
use serde_json::{Value, json};

use crate::agents::application_pipeline::PipelineToolCallLineage;
use crate::agents::application_tools::{
    ROOT_FANOUT_PARK_METADATA_KEY, RootFanoutParkReceipt, RootFanoutToolRoute,
    find_root_fanout_park_receipt,
};
use crate::agents::graph::fanout_wake::FanoutWake;
use crate::agents::graph::tool_pipeline_threads::{
    DURABLE_TOOL_THREAD_CHAIN_METADATA_KEY, DURABLE_TOOL_THREAD_METADATA_KEY, TOOL_LEDGER_KEY,
    TOOL_LEDGER_SEGMENT, ToolPipelineAdmission as _, durable_tool_receipt_with_descendants,
    proved_durable_tool_thread_chain_with_registry,
    stamp_or_chain_durable_tool_receipt_with_registry, tool_pipeline_thread,
};
use crate::agents::graph::{OCCURRENCE_KEY, ParallelChildOrigin};
use crate::agents::pipeline::saved_child_scope_provider::orchestrator_launch_durable_thread;
use crate::agents::request::{AgentExecutionKind, UserInput};
use crate::state::postgres_session_tests::{IsolatedPostgres, install_schema};
use crate::state::{
    ApplicationCheckpointers, CheckpointLimits, CheckpointWriterAuthority, PostgresCheckpointer,
    TestStateWriterLease,
};

struct RecordingDecisionSource {
    card: FetchedDecision,
    acks: Mutex<Vec<AckResult>>,
}

#[async_trait::async_trait]
impl DecisionSource for RecordingDecisionSource {
    async fn fetch(&self) -> Result<DecisionBatch, DecisionError> {
        Ok(DecisionBatch {
            decisions: vec![self.card.clone()],
            decision_revision: self.card.revision,
        })
    }

    async fn ack(
        &self,
        _decision: &FetchedDecision,
        result: &AckResult,
    ) -> Result<(), DecisionError> {
        self.acks.lock().expect("acks lock").push(result.clone());
        Ok(())
    }
}

async fn activate_root_writer(
    pool: &sqlx::PgPool,
    root_thread: &str,
    execution_id: &str,
    generation: u64,
) -> PostgresCheckpointer {
    let authority = CheckpointWriterAuthority::new(
        "tenant-d2b".to_owned(),
        ProjectId::from_test_number(1),
        ProjectId::from_test_number(1),
        "agent.execute.application.v1",
        [0x2b; 32],
        root_thread.to_owned(),
        execution_id.to_owned(),
        generation,
        format!("claim-{generation}"),
        1,
        generation,
        chrono::Utc::now().timestamp_micros(),
        "ws-d2b".to_owned(),
        "worker-d2b".to_owned(),
        [0x5c; 32],
    )
    .expect("root authority");
    PostgresCheckpointer::activate(
        pool.clone(),
        authority,
        CheckpointLimits::default(),
        Arc::new(TestStateWriterLease::current()),
    )
    .await
    .expect("activate root checkpointer")
}

async fn activate_root_admission(
    pool: &sqlx::PgPool,
    root_thread: &str,
    execution_id: &str,
    generation: u64,
) -> Arc<ApplicationCheckpointers> {
    let root = activate_root_writer(pool, root_thread, execution_id, generation).await;
    Arc::new(
        root.with_application_paths(&[])
            .await
            .expect("empty root family")
            .with_root_admission(),
    )
}

fn call_lineage(
    batch_id: &str,
    call_id: &str,
    tool_name: &str,
    args: Value,
) -> PipelineToolCallLineage {
    let mut event = Event::with_id(batch_id, "inv-d2b-1");
    event.llm_response.content = Some(Content {
        role: "model".to_owned(),
        parts: vec![Part::FunctionCall {
            name: tool_name.to_owned(),
            args,
            id: Some(call_id.to_owned()),
            thought_signature: None,
        }],
    });
    PipelineToolCallLineage::from_call(&event, 0).expect("lineage")
}

fn wake_for(execution_id: &str, generation: u64) -> FanoutWake {
    let mut request = crate::agents::assembly_tests::ordinary_request(AgentExecutionKind::Adhoc);
    request.payload.user_input = UserInput::Text(String::new());
    request.payload.meta.insert(
        crate::agents::graph::fanout_wake::FANOUT_WAKE_META_KEY.to_owned(),
        json!({
            "schema": "elitea.pipeline.fanout-wake.v1",
            "response_message_id": "11111111-1111-4111-8111-111111111111",
            "decision_revision": 1,
            "parked_execution_id": execution_id,
            "parked_generation": generation,
        }),
    );
    FanoutWake::from_payload(&request.payload)
        .expect("valid wake")
        .expect("present wake")
}

async fn save_parked_occurrence(
    writer: &dyn crate::agents::graph::tool_pipeline_threads::ToolPipelineWriter,
    thread_id: &str,
    execution_id: &str,
    generation: u64,
    children: &[&str],
) {
    let mut cp = Checkpoint::new(thread_id, HashMap::new(), 1, vec!["gather".to_owned()]);
    cp.checkpoint_id = format!("occ-{generation}-1");
    cp.metadata.insert(
        OCCURRENCE_KEY.to_owned(),
        json!({
            "origin": ParallelChildOrigin {
                execution_id: execution_id.to_owned(),
                generation,
            },
            "children": children,
        }),
    );
    writer.save(&cp).await.expect("save parked occurrence");
}

fn assert_invalid_scope(err: &adk_rust::graph::GraphError, expected_substr: &str) {
    assert_eq!(
        crate::state::checkpoint_error_code(err),
        Some(("checkpoint.invalid_scope", false))
    );
    assert!(
        err.to_string().contains(expected_substr),
        "unexpected error: {err}"
    );
}

fn assert_root_park_receipt_and_wake(parked_exec: &str, thread_id: &str) {
    let receipt = RootFanoutParkReceipt {
        schema: ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
        parked_execution_id: parked_exec.to_owned(),
        parked_generation: 1,
        routes: vec![RootFanoutToolRoute {
            application_call_id: "call-a-1".to_owned(),
            container_invocation_id: "inv-d2b-1".to_owned(),
            parent_call_id: "call-a-1".to_owned(),
            branch: format!(
                "{}.application_1",
                crate::agents::events::APPLICATION_BRANCH_ROOT
            ),
            thread_id: thread_id.to_owned(),
            interrupt_id: "int-a-1".to_owned(),
        }],
        fanout_parked_v1: json!({
            "schema": crate::agents::graph::FANOUT_PARKED_SCHEMA,
            "decision_revision_seen": 1,
            "pending": [{"interrupt_key": "k".repeat(64), "interrupt_id": "int-a-1"}],
        }),
    };
    let mut park_event = Event::new("inv-d2b-1");
    park_event.branch = crate::agents::events::APPLICATION_BRANCH_ROOT.to_owned();
    park_event.provider_metadata.insert(
        ROOT_FANOUT_PARK_METADATA_KEY.to_owned(),
        serde_json::to_string(&receipt).expect("encode receipt"),
    );
    let parsed = find_root_fanout_park_receipt(&[park_event])
        .expect("parse receipt")
        .expect("receipt present");
    let matching_wake = wake_for(parked_exec, 1);
    let foreign_wake = wake_for("cccccccccccccccccccccccccccccccc", 1);
    assert!(matching_wake.is_parked_writer(Some(&json!([
        parsed.parked_execution_id,
        parsed.parked_generation
    ]))));
    assert!(!foreign_wake.is_parked_writer(Some(&json!([
        parsed.parked_execution_id,
        parsed.parked_generation
    ]))));
}

async fn assert_non_root_refuses_orch_and_root_pt1(
    pool: &sqlx::PgPool,
    parked_exec: &str,
    lineage: &PipelineToolCallLineage,
) {
    let non_root = activate_root_writer(pool, "conv-d2b-member", parked_exec, 1)
        .await
        .with_application_paths(&["member".to_owned()])
        .await
        .expect("member family");
    let fake_orch = "conv-d2b-member/orch-v1:".to_owned() + &"b".repeat(64);
    let err = non_root
        .admit_orchestrator_pipeline(&fake_orch, Some([0x11; 32]), &[])
        .await
        .err()
        .expect("non-root family must refuse orchestrator pipeline admission");
    assert_invalid_scope(
        &err,
        "the orchestrator pipeline thread is not admitted in this root family",
    );
    let err = non_root
        .admit_tool_pipeline("conv-d2b-member", lineage, Some([0x11; 32]), &[])
        .await
        .err()
        .expect("non-root family must refuse admitting directly under its root_thread");
    assert_invalid_scope(
        &err,
        "the nested pipeline's Agent thread is not admitted in this family",
    );
}

async fn save_corrupt_orch_ledger(non_root: &PostgresCheckpointer, member: &str, exec_id: &str) {
    let ledger_thread = format!("{member}{TOOL_LEDGER_SEGMENT}");
    let member_orch = format!("{member}/orch-v1:{}", "c".repeat(64));
    let writers = non_root
        .activate_children_with_origin_for_test(
            vec![
                non_root
                    .child_authority_for_test(ledger_thread.clone())
                    .expect("ledger auth"),
            ],
            Some(exec_id),
        )
        .await
        .expect("activate ledger");
    let mut corrupt = Checkpoint::new(
        &ledger_thread,
        HashMap::from([(
            TOOL_LEDGER_KEY.to_owned(),
            json!([{"thread": member_orch, "definition_sha256": null}]),
        )]),
        0,
        Vec::new(),
    );
    corrupt.checkpoint_id = "corrupt-1".to_owned();
    writers[0]
        .save(&corrupt)
        .await
        .expect("save corrupt ledger");
}

async fn assert_sec09_guard_prevents_stale_ack(root_thread: &str, grandchild_thread: &str) {
    let card = FetchedDecision {
        interrupt_key: "ik-topo-c".to_owned(),
        request_id: "int-topo-c".to_owned(),
        revision: 1,
        decision_sha256: "0".repeat(64),
        action: "approve".to_owned(),
        value: None,
        credential_ref: None,
    };
    let source = Arc::new(RecordingDecisionSource {
        card: card.clone(),
        acks: Mutex::new(Vec::new()),
    });
    let hub = Arc::new(DecisionHub::new(source.clone() as Arc<dyn DecisionSource>));
    let outer = hub
        .register_runner_for_thread(Some(root_thread))
        .expect("outer runner");
    let _guard = hub
        .reserve_nested_restore(grandchild_thread.to_owned())
        .expect("reserve Topology C guard");
    outer.mark_ready();
    let _ = outer.fetch().await.expect("outer fetch");
    outer
        .ack(&card, &AckResult::Stale)
        .await
        .expect("outer stale vote buffered");
    assert!(source.acks.lock().expect("acks").is_empty());

    let inner = hub
        .register_runner_for_thread(Some(grandchild_thread))
        .expect("inner runner registers");
    inner.set_live_keys(["ik-topo-c".to_owned()]);
    inner.mark_ready();
    assert_eq!(inner.fetch().await.expect("inner fetch").decisions.len(), 1);
    inner
        .ack(
            &card,
            &AckResult::Applied {
                child_checkpoint_id: "cp-topo-c".to_owned(),
            },
        )
        .await
        .expect("inner apply ack");
    assert_eq!(
        *source.acks.lock().expect("acks"),
        vec![AckResult::Applied {
            child_checkpoint_id: "cp-topo-c".to_owned(),
        }]
    );
}

fn register_two_level_parallel_edges(
    registry: &crate::agents::graph::tool_pipeline_threads::ToolPipelineThreads,
    outer_thread: &str,
    branch_a: &str,
    branch_b: &str,
    inner_pt1: &str,
    leaf_p1: &str,
) {
    let p1_a = format!("p1:{}", "A".repeat(43));
    let p1_b = format!("p1:{}", "B".repeat(43));
    registry
        .register_dynamic_fanout_children(outer_thread, &[p1_a.clone(), p1_b.clone()])
        .expect("register branch roots");
    registry
        .register_dynamic_fanout_children(&p1_a, std::slice::from_ref(&branch_a.to_owned()))
        .expect("register agent_a");
    registry
        .register_dynamic_fanout_children(&p1_b, std::slice::from_ref(&branch_b.to_owned()))
        .expect("register agent_b");
    registry
        .register_nested_tool_pipeline_children(
            branch_a,
            std::slice::from_ref(&inner_pt1.to_owned()),
        )
        .expect("register pt1:2 under branch_a");
    registry
        .register_dynamic_fanout_children(inner_pt1, std::slice::from_ref(&leaf_p1.to_owned()))
        .expect("register leaf p1 under pt1:2");
}

struct TwoLevelChainFixture<'a> {
    root_thread: &'a str,
    outer_lineage: &'a PipelineToolCallLineage,
    inner_lineage: &'a PipelineToolCallLineage,
    outer_thread: &'a str,
    branch_a: &'a str,
    branch_b: &'a str,
    inner_pt1: &'a str,
    leaf_p1: &'a str,
}

fn assert_two_level_receipt_chain_and_spoof_rejection(
    registry: &crate::agents::graph::tool_pipeline_threads::ToolPipelineThreads,
    fixture: &TwoLevelChainFixture<'_>,
) {
    let TwoLevelChainFixture {
        root_thread,
        outer_lineage,
        inner_lineage,
        outer_thread,
        branch_a,
        branch_b,
        inner_pt1,
        leaf_p1,
    } = *fixture;
    let outer_receipt = durable_tool_receipt_with_descendants(root_thread, outer_lineage, &[])
        .expect("outer receipt");
    let inner_receipt =
        durable_tool_receipt_with_descendants(branch_a, inner_lineage, &[]).expect("inner receipt");
    let mut valid_event = Event::new("inv-chain");
    valid_event.provider_metadata.insert(
        crate::agents::events::DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
        leaf_p1.to_owned(),
    );
    stamp_or_chain_durable_tool_receipt_with_registry(
        &mut valid_event,
        &inner_receipt,
        Some(registry),
    )
    .expect("stamp inner");
    stamp_or_chain_durable_tool_receipt_with_registry(
        &mut valid_event,
        &outer_receipt,
        Some(registry),
    )
    .expect("chain outer over dynamic p1 edge");
    let hops = proved_durable_tool_thread_chain_with_registry(&valid_event, registry)
        .expect("verify valid chain")
        .expect("chain present");
    assert_eq!(hops.len(), 2);
    assert_eq!(hops[0].thread_id, outer_thread);
    assert_eq!(hops[1].thread_id, inner_pt1);

    let spoof_receipt =
        durable_tool_receipt_with_descendants(branch_b, inner_lineage, &[]).expect("spoof receipt");
    let mut spoof_event = Event::new("inv-spoof");
    spoof_event.provider_metadata.insert(
        crate::agents::events::DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
        leaf_p1.to_owned(),
    );
    spoof_event
        .provider_metadata
        .insert(DURABLE_TOOL_THREAD_METADATA_KEY.to_owned(), outer_receipt);
    let inner_val: Value = serde_json::from_str(&spoof_receipt).expect("inner value");
    spoof_event.provider_metadata.insert(
        DURABLE_TOOL_THREAD_CHAIN_METADATA_KEY.to_owned(),
        serde_json::to_string(&vec![inner_val]).expect("chain json"),
    );
    let err = proved_durable_tool_thread_chain_with_registry(&spoof_event, registry)
        .expect_err("spoofed cross-sibling chain must fail closed");
    assert!(
        err.to_string()
            .contains("the nested thread does not match its receipt"),
        "unexpected error: {err}"
    );
}

/// Proof 1 (Topology A): Ordinary root with root-only admission admits
/// `<root>/pt1:` into `<root>/pt1=ledger`, rejects non-root member `/orch-v1:`
/// admission, persists and discovers a parked fan-out occurrence across
/// execution takeover, enforces `wake.is_parked_writer`, and verifies
/// `TurnHold::mark_fanout_parked` blocks subsequent sibling app calls.
#[tokio::test(flavor = "current_thread")]
async fn proof1_topology_a_ordinary_root_pt1_fanout_pg() {
    let Ok(url) = crate::test_pg::database_url_var("ELITEA_TEST_DATABASE_URL") else {
        eprintln!(
            "SKIP: set ELITEA_TEST_DATABASE_URL for proof1_topology_a_ordinary_root_pt1_fanout_pg"
        );
        return;
    };
    let db = IsolatedPostgres::create(&url).await;
    install_schema(&db.pool).await;

    let root_thread = "conv-d2b-a";
    let parked_exec = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
    let root_admission = activate_root_admission(&db.pool, root_thread, parked_exec, 1).await;
    let lineage = call_lineage(
        "batch-a-1",
        "call-a-1",
        "elitea_agent_000000000000000000000031",
        json!({"task": "run fanout"}),
    );
    let admitted = root_admission
        .admit_tool_pipeline(
            root_thread,
            &lineage,
            Some([0x11; 32]),
            &["branch_agent".to_owned()],
        )
        .await
        .expect("root Topology A admits /pt1:");
    assert!(
        admitted
            .thread_id
            .starts_with(&format!("{root_thread}/pt1:"))
    );
    save_parked_occurrence(
        admitted.writer.as_ref(),
        &admitted.thread_id,
        parked_exec,
        1,
        &["p1:b0"],
    )
    .await;
    assert_non_root_refuses_orch_and_root_pt1(&db.pool, parked_exec, &lineage).await;

    let wake_admission =
        activate_root_admission(&db.pool, root_thread, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", 2).await;
    let discovered = wake_admission
        .persisted_tool_pipeline_fanout_threads(&BTreeSet::from([root_thread.to_owned()]))
        .await
        .expect("discover Topology A /pt1:");
    assert_eq!(discovered, vec![admitted.thread_id.clone()]);
    assert_root_park_receipt_and_wake(parked_exec, &admitted.thread_id);

    let hold = crate::agents::turn_hold::TurnHold::default();
    assert!(!hold.is_fanout_parked("inv-d2b-1"));
    hold.mark_fanout_parked("inv-d2b-1");
    assert!(hold.is_fanout_parked("inv-d2b-1"));

    db.pool.close().await;
}

/// Proof 2 (Topology B): Orchestrator `launch_capability` pipeline runs on a
/// durable `/orch-v1:<64hex>` thread matching Go Main byte-for-byte, survives
/// execution takeover into `<root>/pt1=ledger` on the exact same thread, and
/// rejects `/orch-v1:` entries on non-root ledgers.
#[tokio::test(flavor = "current_thread")]
async fn proof2_topology_b_orchestrator_orch_v1_fanout_pg() {
    let Ok(url) = crate::test_pg::database_url_var("ELITEA_TEST_DATABASE_URL") else {
        eprintln!(
            "SKIP: set ELITEA_TEST_DATABASE_URL for proof2_topology_b_orchestrator_orch_v1_fanout_pg"
        );
        return;
    };
    let db = IsolatedPostgres::create(&url).await;
    install_schema(&db.pool).await;

    let root_thread = "original/root";
    let orch_thread = orchestrator_launch_durable_thread(
        root_thread,
        "batch-1",
        1,
        "call-1",
        "bfd7600c8e4fe3890e48e12816f065bfb57ce8aaac9228021d651842b6cad182",
        "00000000-0000-0000-0000-000000000031",
        "00000000-0000-0000-0000-000000000041",
    )
    .expect("durable orch thread");
    assert_eq!(
        orch_thread,
        "original/root/orch-v1:e43d141368d6e4b79c272077ac857afca32d67dc5b9a869627156fb5d4c8659b"
    );

    let parked_exec = "11111111111111111111111111111111";
    let root_admission = activate_root_admission(&db.pool, root_thread, parked_exec, 1).await;
    let admitted = root_admission
        .admit_orchestrator_pipeline(&orch_thread, Some([0x22; 32]), &["inner_agent".to_owned()])
        .await
        .expect("admit Topology B /orch-v1:");
    assert_eq!(admitted.thread_id, orch_thread);
    save_parked_occurrence(
        admitted.writer.as_ref(),
        &orch_thread,
        parked_exec,
        1,
        &["p1:b1"],
    )
    .await;

    let wake_admission =
        activate_root_admission(&db.pool, root_thread, "22222222222222222222222222222222", 2).await;
    let discovered = wake_admission
        .persisted_tool_pipeline_fanout_threads(&BTreeSet::from([
            root_thread.to_owned(),
            orch_thread.clone(),
        ]))
        .await
        .expect("discover Topology B /orch-v1:");
    assert_eq!(discovered, vec![orch_thread.clone()]);
    let resumed = wake_admission
        .admit_orchestrator_pipeline(&orch_thread, Some([0x22; 32]), &["inner_agent".to_owned()])
        .await
        .expect("re-admit identical /orch-v1:");
    assert_eq!(resumed.thread_id, orch_thread);
    let loaded = resumed
        .writer
        .load(&orch_thread)
        .await
        .expect("load resumed checkpoint")
        .expect("checkpoint exists");
    assert_eq!(loaded.pending_nodes, vec!["gather".to_owned()]);

    let non_root = activate_root_writer(&db.pool, "member-b", parked_exec, 1).await;
    save_corrupt_orch_ledger(&non_root, "member-b", parked_exec).await;
    let member_family = non_root
        .with_application_paths(&[])
        .await
        .expect("non-root family");
    let err = member_family
        .persisted_tool_pipeline_fanout_threads(&BTreeSet::from(["member-b".to_owned()]))
        .await
        .expect_err("non-root ledger must reject /orch-v1: entries");
    assert_eq!(
        crate::state::checkpoint_error_code(&err),
        Some(("checkpoint.corrupt_state", false))
    );

    db.pool.close().await;
}

/// Proof 3 (Topology C): Orchestrator `launch_capability` Saved Agent ->
/// `/orch-v1:<64hex>/pt1:<b64>` Saved Pipeline refuses unadmitted agent threads,
/// admits registered agent threads, discovers parked occurrences, and holds
/// `SEC-09` `NestedRestoreGuard` so a decided grandchild card is never
/// acknowledged `Stale`.
#[tokio::test(flavor = "current_thread")]
async fn proof3_topology_c_orchestrator_agent_pt1_fanout_and_sec09_pg() {
    let Ok(url) = crate::test_pg::database_url_var("ELITEA_TEST_DATABASE_URL") else {
        eprintln!(
            "SKIP: set ELITEA_TEST_DATABASE_URL for proof3_topology_c_orchestrator_agent_pt1_fanout_and_sec09_pg"
        );
        return;
    };
    let db = IsolatedPostgres::create(&url).await;
    install_schema(&db.pool).await;

    let root_thread = "conv-d2b-c";
    let parked_exec = "33333333333333333333333333333333";
    let root_admission = activate_root_admission(&db.pool, root_thread, parked_exec, 1).await;
    let orch_agent_thread = orchestrator_launch_durable_thread(
        root_thread,
        "batch-c-1",
        1,
        "call-c-1",
        &"a".repeat(64),
        &ApplicationId::from_test_number(51).to_string(),
        &ApplicationVersionId::from_test_number(61).to_string(),
    )
    .expect("orch agent thread");
    let pt1_lineage = call_lineage(
        "batch-c-2",
        "call-c-2",
        "elitea_agent_000000000000000000000071",
        json!({"task": "nested fanout"}),
    );

    let err = root_admission
        .admit_tool_pipeline(&orch_agent_thread, &pt1_lineage, Some([0x33; 32]), &[])
        .await
        .err()
        .expect("unadmitted orch-v1 agent thread must be refused");
    assert_invalid_scope(
        &err,
        "the nested pipeline's Agent thread is not admitted in this family",
    );

    root_admission
        .admit_orchestrator_agent(&orch_agent_thread)
        .expect("register orch agent");
    let admitted = root_admission
        .admit_tool_pipeline(&orch_agent_thread, &pt1_lineage, Some([0x33; 32]), &[])
        .await
        .expect("admit Topology C /orch-v1:.../pt1:");
    let expected = tool_pipeline_thread(&orch_agent_thread, &pt1_lineage).expect("pt1 thread");
    assert_eq!(admitted.thread_id, expected);
    save_parked_occurrence(
        admitted.writer.as_ref(),
        &admitted.thread_id,
        parked_exec,
        1,
        &["p1:gc"],
    )
    .await;

    let wake_admission =
        activate_root_admission(&db.pool, root_thread, "44444444444444444444444444444444", 2).await;
    let discovered = wake_admission
        .persisted_tool_pipeline_fanout_threads(&BTreeSet::from([
            root_thread.to_owned(),
            orch_agent_thread,
        ]))
        .await
        .expect("discover Topology C /orch-v1:.../pt1:");
    assert_eq!(discovered, vec![admitted.thread_id.clone()]);
    assert_sec09_guard_prevents_stale_ack(root_thread, &admitted.thread_id).await;

    db.pool.close().await;
}

/// Proof 4 (Chained 2-level `[pt1:1, pt1:2]` with intermediate `Parallel`):
/// verifies real PostgreSQL activation + receipt chain projection across a
/// dynamic `p1:` branch edge and fail-closed rejection of a cross-sibling spoof.
#[tokio::test(flavor = "current_thread")]
async fn proof4_chained_two_level_pt1_intermediate_parallel_pg() {
    let Ok(url) = crate::test_pg::database_url_var("ELITEA_TEST_DATABASE_URL") else {
        eprintln!(
            "SKIP: set ELITEA_TEST_DATABASE_URL for proof4_chained_two_level_pt1_intermediate_parallel_pg"
        );
        return;
    };
    let db = IsolatedPostgres::create(&url).await;
    install_schema(&db.pool).await;

    let root_thread = "conv-d2b-chain";
    let root_admission =
        activate_root_admission(&db.pool, root_thread, "55555555555555555555555555555555", 1).await;
    let outer_lineage = call_lineage(
        "batch-chain-1",
        "call-chain-1",
        "elitea_agent_000000000000000000000081",
        json!({"task": "outer"}),
    );
    let outer = root_admission
        .admit_tool_pipeline(root_thread, &outer_lineage, Some([0x44; 32]), &[])
        .await
        .expect("admit pt1:1");
    let branch_a = format!("p1:{}/agent_a", "A".repeat(43));
    let branch_b = format!("p1:{}/agent_b", "B".repeat(43));
    let leaf_p1 = format!("p1:{}", "C".repeat(43));
    let inner_lineage = call_lineage(
        "batch-chain-2",
        "call-chain-2",
        "elitea_agent_000000000000000000000082",
        json!({"task": "inner"}),
    );
    let inner_pt1 = tool_pipeline_thread(&branch_a, &inner_lineage).expect("inner pt1");
    let registry = root_admission.tool_threads();
    register_two_level_parallel_edges(
        &registry,
        &outer.thread_id,
        &branch_a,
        &branch_b,
        &inner_pt1,
        &leaf_p1,
    );
    assert_two_level_receipt_chain_and_spoof_rejection(
        &registry,
        &TwoLevelChainFixture {
            root_thread,
            outer_lineage: &outer_lineage,
            inner_lineage: &inner_lineage,
            outer_thread: &outer.thread_id,
            branch_a: &branch_a,
            branch_b: &branch_b,
            inner_pt1: &inner_pt1,
            leaf_p1: &leaf_p1,
        },
    );

    db.pool.close().await;
}

async fn assert_derived_rejects_orch(
    child: &crate::agents::graph::ParallelChildCheckpoint,
    suffix_hex: char,
    label: &str,
) {
    let tp = child.tool_pipelines.as_ref().expect(label);
    let fake_orch = format!(
        "{}/orch-v1:{}",
        child.thread_id,
        suffix_hex.to_string().repeat(64)
    );
    let err = tp
        .admit_orchestrator_pipeline(&fake_orch, Some([0x55; 32]), &[])
        .await
        .err()
        .expect(label);
    assert_invalid_scope(&err, "not admitted in this root family");
    assert!(tp.admit_orchestrator_agent(&fake_orch).is_err(), "{label}");
}

/// Proof 5: `root_admission_enabled` is never inherited by any derived child
/// checkpointer (`for_branch`, `prepare_children`, or `admit_tool_pipeline`).
#[tokio::test(flavor = "current_thread")]
async fn proof5_root_admission_is_not_inherited_by_derived_children_pg() {
    use crate::agents::graph::{
        ParallelActivation, ParallelChildCheckpointerFactory, ParallelChildRequest,
    };
    use elitea_agent_runtime::graph::yaml::ParallelBranchDefinition;

    let Ok(url) = crate::test_pg::database_url_var("ELITEA_TEST_DATABASE_URL") else {
        eprintln!(
            "SKIP: set ELITEA_TEST_DATABASE_URL for proof5_root_admission_is_not_inherited_by_derived_children_pg"
        );
        return;
    };
    let db = IsolatedPostgres::create(&url).await;
    install_schema(&db.pool).await;
    let root_thread = "conv-d2b-noninherit";
    let root_writer =
        activate_root_writer(&db.pool, root_thread, "66666666666666666666666666666666", 1).await;
    let root_admission = Arc::new(
        root_writer
            .with_application_paths(&["branch_node".to_owned()])
            .await
            .expect("root family with branch_node")
            .with_root_admission(),
    );
    let fake_orch = format!("{root_thread}/orch-v1:{}", "d".repeat(64));
    root_admission
        .admit_orchestrator_pipeline(&fake_orch, Some([0x55; 32]), &[])
        .await
        .expect("root admission must accept /orch-v1: pipeline");
    let activation = ParallelActivation {
        root_thread_id: root_thread.to_owned(),
        node_id: "gather".to_owned(),
        step: 1,
        config_digest: [1; 32],
        map: None,
    };
    let branch = ParallelBranchDefinition::map_item(0, "branch_node");
    let origin = root_admission
        .child_origin(&activation)
        .expect("root child origin");
    let branch_child = root_admission
        .for_branch(&activation, &branch, 0, &[0x11; 32], &origin)
        .await
        .expect("for_branch child");
    assert_derived_rejects_orch(&branch_child, 'e', "for_branch").await;
    let prepared = root_admission
        .prepare_children(
            &activation,
            &[ParallelChildRequest {
                branch: &branch,
                ordinal: 1,
                input_digest: &[0x22; 32],
                path_free: false,
            }],
            &origin,
        )
        .await
        .expect("prepare_children");
    assert_derived_rejects_orch(&prepared[0].child, 'f', "prepare_children").await;
    let lineage = call_lineage(
        "batch-ni-1",
        "call-ni-1",
        "elitea_agent_000000000000000000000091",
        json!({"task": "child"}),
    );
    let pt1_child = root_admission
        .admit_tool_pipeline(
            root_thread,
            &lineage,
            Some([0x66; 32]),
            &["branch_node".to_owned()],
        )
        .await
        .expect("admit_tool_pipeline");
    let pt1_auth = pt1_child.parallel_authority.as_ref().expect("pt1 auth");
    let pt1_activation = ParallelActivation {
        root_thread_id: pt1_child.thread_id.clone(),
        node_id: "inner_gather".to_owned(),
        step: 1,
        config_digest: [2; 32],
        map: None,
    };
    let pt1_origin = pt1_auth.child_origin(&pt1_activation).expect("pt1 origin");
    let pt1_branch = pt1_auth
        .for_branch(&pt1_activation, &branch, 0, &[0x33; 32], &pt1_origin)
        .await
        .expect("pt1 for_branch child");
    assert_derived_rejects_orch(&pt1_branch, 'a', "pt1 for_branch").await;
    db.pool.close().await;
}
