use std::sync::Arc;

use adk_rust::Event;
use adk_rust::graph::{Checkpointer, GraphError, MemoryCheckpointer};
use async_trait::async_trait;
use serde_json::json;

use super::*;
use crate::agents::graph::node_recovery::NodeRecoveryPolicy;
use crate::agents::graph::node_recovery_runtime::{NodeAttemptActivation, NodeAttemptJournal};

pub(crate) fn lineage(call: &str, task: &str) -> PipelineToolCallLineage {
    PipelineToolCallLineage::for_test("batch-1", 1, call, "summarize", &json!({"task": task}))
}

/// A writer stand-in: the registry stores, never dereferences, it here.
pub(crate) struct StubWriter(MemoryCheckpointer);

#[async_trait]
impl Checkpointer for StubWriter {
    async fn save(&self, checkpoint: &adk_rust::graph::Checkpoint) -> Result<String, GraphError> {
        self.0.save(checkpoint).await
    }
    async fn load(&self, thread: &str) -> Result<Option<adk_rust::graph::Checkpoint>, GraphError> {
        self.0.load(thread).await
    }
    async fn load_by_id(
        &self,
        id: &str,
    ) -> Result<Option<adk_rust::graph::Checkpoint>, GraphError> {
        self.0.load_by_id(id).await
    }
    async fn list(&self, thread: &str) -> Result<Vec<adk_rust::graph::Checkpoint>, GraphError> {
        self.0.list(thread).await
    }
    async fn delete(&self, thread: &str) -> Result<(), GraphError> {
        self.0.delete(thread).await
    }
}

#[async_trait]
impl NodeRecoveryFactory for StubWriter {
    async fn open(
        &self,
        _: &NodeAttemptActivation,
        _: &NodeRecoveryPolicy,
    ) -> Result<NodeAttemptJournal, GraphError> {
        Err(GraphError::CheckpointError("stub".to_owned()))
    }
}

/// The registry half of an admission: the bound first, then the entry.
fn admit(threads: &ToolPipelineThreads, entry: AdmittedToolPipeline) -> Result<(), GraphError> {
    threads.check_room()?;
    threads.register(entry);
    Ok(())
}

pub(crate) fn admitted(
    agent_thread: &str,
    lineage: &PipelineToolCallLineage,
) -> AdmittedToolPipeline {
    admitted_with_descendants(agent_thread, lineage, &[])
}

pub(crate) fn admitted_with_descendants(
    agent_thread: &str,
    lineage: &PipelineToolCallLineage,
    descendant_paths: &[&str],
) -> AdmittedToolPipeline {
    AdmittedToolPipeline {
        thread_id: tool_pipeline_thread(agent_thread, lineage).unwrap(),
        agent_thread: agent_thread.to_owned(),
        writer: Arc::new(StubWriter(MemoryCheckpointer::new())),
        parallel_authority: None,
        definition_sha256: None,
        descendant_paths: descendant_paths.iter().map(|s| (*s).to_owned()).collect(),
    }
}

#[test]
fn the_nested_thread_is_pure_and_distinct_per_member_call_and_arguments() {
    let call = lineage("call-1", "summarize topic A");
    let first = tool_pipeline_thread("m1:member-a/agent", &call).unwrap();
    assert_eq!(
        first,
        tool_pipeline_thread("m1:member-a/agent", &call).unwrap()
    );
    assert!(first.starts_with("m1:member-a/agent/pt1:"));
    for other in [
        tool_pipeline_thread("m1:member-b/agent", &call).unwrap(),
        tool_pipeline_thread("m1:member-a/agent", &lineage("call-2", "summarize topic A")).unwrap(),
        tool_pipeline_thread("m1:member-a/agent", &lineage("call-1", "summarize topic B")).unwrap(),
        tool_pipeline_thread(
            "m1:member-a/agent",
            &PipelineToolCallLineage::for_test(
                "batch-2",
                1,
                "call-1",
                "summarize",
                &json!({"task": "summarize topic A"}),
            ),
        )
        .unwrap(),
    ] {
        assert_ne!(first, other);
    }
}

/// C7: the nested thread is at most 1024 bytes: 1024 passes, 1025 is refused.
#[test]
fn the_nested_thread_bound_admits_1024_bytes_and_refuses_1025() {
    let call = lineage("call-1", "task");
    // `A + "/pt1:" + 43` bytes.
    let at_limit = format!("m1:{}", "a".repeat(MAX_TOOL_PIPELINE_THREAD_BYTES - 48 - 3));
    assert_eq!(
        tool_pipeline_thread(&at_limit, &call).unwrap().len(),
        MAX_TOOL_PIPELINE_THREAD_BYTES
    );
    let over = format!("{at_limit}a");
    assert!(tool_pipeline_thread(&over, &call).is_err());
}

/// An Agent thread can never be a nested thread, so nothing nests below one.
#[test]
fn a_nested_thread_is_never_an_agent_thread() {
    let call = lineage("call-1", "task");
    let nested = tool_pipeline_thread("m1:member/agent", &call).unwrap();
    assert!(tool_pipeline_thread(&nested, &call).is_err());
    assert!(tool_pipeline_thread("", &call).is_err());
    assert!(tool_pipeline_thread("m1:member/\nagent", &call).is_err());
}

/// D3 (a): 8 nested calls per member are admitted; the 9th is refused typed.
#[test]
fn a_member_admits_8_nested_threads_and_refuses_the_9th() {
    let threads = ToolPipelineThreads::new(2);
    for call in 0..MAX_TOOL_PIPELINE_THREADS_PER_MEMBER {
        admit(
            &threads,
            admitted("m1:member/agent", &lineage(&format!("call-{call}"), "t")),
        )
        .unwrap();
    }
    assert_eq!(threads.len(), 8);
    let refused = admit(
        &threads,
        admitted("m1:member/agent", &lineage("call-9", "t")),
    )
    .unwrap_err();
    assert!(is_tool_pipeline_limit(&refused));
    assert!(threads.check_room().is_err());
    assert_eq!(threads.len(), 8, "a refused thread is never registered");
}

/// The 129 child threads of a member hold its nested threads too: 129 total
/// are admitted, the 130th is refused typed.
#[test]
fn the_member_total_admits_129_threads_and_refuses_the_130th() {
    let threads = ToolPipelineThreads::new(125);
    for call in 0..4 {
        admit(
            &threads,
            admitted("m1:member/agent", &lineage(&format!("call-{call}"), "t")),
        )
        .unwrap();
    }
    assert_eq!(
        125 + threads.len(),
        super::super::fanout_budget::MAX_CHILD_THREADS
    );
    assert!(is_tool_pipeline_limit(
        &admit(
            &threads,
            admitted("m1:member/agent", &lineage("call-4", "t"))
        )
        .unwrap_err()
    ));
}

/// Review 5: each bound refuses with its own code: the 9th call of a member
/// with room in its total is the per-member bound; the 130th thread of a
/// member with calls left is the shared total.
#[test]
fn each_bound_refuses_with_its_own_code() {
    let per_member = ToolPipelineThreads::new(2);
    for call in 0..MAX_TOOL_PIPELINE_THREADS_PER_MEMBER {
        admit(
            &per_member,
            admitted("m1:member/agent", &lineage(&format!("call-{call}"), "t")),
        )
        .unwrap();
    }
    let GraphError::CheckpointError(message) = admit(
        &per_member,
        admitted("m1:member/agent", &lineage("call-9", "t")),
    )
    .unwrap_err() else {
        panic!("a checkpoint error");
    };
    assert!(message.starts_with(TOOL_PIPELINE_LIMIT_CODE), "{message}");
    let total = ToolPipelineThreads::new(125);
    for call in 0..4 {
        admit(
            &total,
            admitted("m1:member/agent", &lineage(&format!("call-{call}"), "t")),
        )
        .unwrap();
    }
    let GraphError::CheckpointError(message) =
        admit(&total, admitted("m1:member/agent", &lineage("call-4", "t"))).unwrap_err()
    else {
        panic!("a checkpoint error");
    };
    assert!(
        message.starts_with(TOOL_PIPELINE_TOTAL_LIMIT_CODE),
        "{message}"
    );
}

/// The set is append-only: a registered thread is never replaced, and it is
/// found only for the Agent it was admitted for.
#[test]
fn a_registered_thread_is_never_replaced_and_names_only_its_agent() {
    let threads = ToolPipelineThreads::new(2);
    let call = lineage("call-1", "t");
    let entry = admitted("m1:member/agent", &call);
    admit(&threads, entry.clone()).unwrap();
    let mut replacement = admitted("m1:member/agent", &call);
    replacement.agent_thread = "m1:other/agent".to_owned();
    threads.register(replacement);
    assert_eq!(threads.len(), 1, "the first entry is kept");
    assert!(
        threads
            .admitted(&entry.thread_id, "m1:member/agent")
            .is_some()
    );
    assert!(
        threads
            .admitted(&entry.thread_id, "m1:other/agent")
            .is_none()
    );
}

fn stamped(agent_thread: &str, call: &PipelineToolCallLineage, named: Option<&str>) -> Event {
    let mut event = Event::new("pipeline-child:call-1");
    stamp_durable_tool_thread(&mut event, agent_thread, call).unwrap();
    let thread = named.map_or_else(
        || tool_pipeline_thread(agent_thread, call).unwrap(),
        str::to_owned,
    );
    event
        .provider_metadata
        .insert(DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(), thread);
    event
}

#[test]
fn a_receipt_re_derives_its_thread_and_refuses_another_name() {
    let call = lineage("call-1", "t");
    let event = stamped("m1:member/agent", &call, None);
    let (thread, agent) = proved_durable_tool_thread(&event).unwrap().unwrap();
    assert_eq!(
        thread,
        tool_pipeline_thread("m1:member/agent", &call).unwrap()
    );
    assert_eq!(agent, "m1:member/agent");
    let forged = stamped("m1:member/agent", &call, Some("m1:member/agent/pt1:forged"));
    assert!(proved_durable_tool_thread(&forged).is_err());
    assert!(
        proved_durable_tool_thread(&Event::new("x"))
            .unwrap()
            .is_none()
    );
    let mut malformed = Event::new("x");
    malformed
        .provider_metadata
        .insert(DURABLE_TOOL_THREAD_METADATA_KEY.to_owned(), "{}".to_owned());
    assert!(proved_durable_tool_thread(&malformed).is_err());
}

/// FU-291 review B1: the nested thread, its visit and the member ledger are
/// durable identities. A Worker that derives a different value for an
/// in-flight call admits a fresh thread, misses the journal (the visit) and
/// repeats the nested effects. CHANGING ANY OF THESE LITERALS IS A BREAKING
/// IDENTITY CHANGE: it needs a new domain version and a version-skew story.
/// The encoding is explicit and length-prefixed (u64 big-endian lengths):
/// domain, then `A`, batch event id, ordinal (u64 BE), call id, tool name,
/// arguments digest. It never hashes a serializer's output.
#[test]
fn the_nested_thread_its_visit_and_the_ledger_name_are_pinned() {
    let lineage = PipelineToolCallLineage::for_test(
        "batch-1",
        1,
        "call-1",
        "summarize",
        &json!({"task": "summarize the topic"}),
    );
    let thread = tool_pipeline_thread("m1:member-a/agent", &lineage).unwrap();
    assert_eq!(
        thread,
        "m1:member-a/agent/pt1:kKuUgqTrPr65kP02mK9-e6HLJsUm9ELh5tOlT3dWwp8"
    );
    assert_eq!(
        tool_pipeline_visit(&thread),
        "32c62c8b173ff60d90e6c1b660284858cf1cc4e9c3cf8c8395a49b6b71aa4bcd"
    );
    assert_eq!(
        format!("m1:member-a{TOOL_LEDGER_SEGMENT}"),
        "m1:member-a/pt1=ledger"
    );
    assert_eq!(TOOL_LEDGER_KEY, "elitea.pipeline.tool-threads.v2");
    assert_eq!(TOOL_LEDGER_KEY_UNSTAMPED, "elitea.pipeline.tool-threads.v1");
}

#[test]
fn inductive_pt1_agent_descendant_respects_depth_6_and_1024_bytes() {
    let c1 = lineage("c1", "t1");
    let c2 = lineage("c2", "t2");
    let c3 = lineage("c3", "t3");
    let c4 = lineage("c4", "t4");
    // m1/a1 (1) -> /pt1:h1 (2) -> /a2 (3) -> /pt1:h2 (4) -> /a3 (5) -> /pt1:h3 (6)
    let pt1_1 = tool_pipeline_thread("m1:member/a1", &c1).unwrap();
    let a2 = format!("{pt1_1}/a2");
    let pt1_2 = tool_pipeline_thread(&a2, &c2).unwrap();
    let a3 = format!("{pt1_2}/a3");
    let pt1_3 = tool_pipeline_thread(&a3, &c3).unwrap();
    assert!(pt1_3.starts_with(&format!("{a3}/pt1:")));
    assert_eq!(pt1_3.split('/').skip(1).count(), MAX_TOOL_PIPELINE_DEPTH);
    // Depth 7 (`pt1_3/a4` -> `/pt1:h4`) must fail with the exact scope error.
    let a4 = format!("{pt1_3}/a4");
    let GraphError::CheckpointError(msg) = tool_pipeline_thread(&a4, &c4).unwrap_err() else {
        panic!("expected checkpoint error");
    };
    assert_eq!(
        msg,
        format!("{TOOL_PIPELINE_SCOPE_CODE}: the Agent thread is invalid")
    );
    // Direct `<pt1>` without an inner Agent node segment is never an Agent thread.
    let GraphError::CheckpointError(msg) = tool_pipeline_thread(&pt1_1, &c2).unwrap_err() else {
        panic!("expected checkpoint error");
    };
    assert_eq!(
        msg,
        format!("{TOOL_PIPELINE_SCOPE_CODE}: the Agent thread is invalid")
    );
    // Byte bound check across inductive `/pt1:` nesting: 1024 passes, 1025 fails.
    let pad_len = MAX_TOOL_PIPELINE_THREAD_BYTES - pt1_1.len() - 1 - 48;
    let exact_inner = format!("{pt1_1}/{}", "x".repeat(pad_len));
    assert_eq!(
        tool_pipeline_thread(&exact_inner, &c2).unwrap().len(),
        MAX_TOOL_PIPELINE_THREAD_BYTES
    );
    let over_inner = format!("{exact_inner}x");
    let GraphError::CheckpointError(msg) = tool_pipeline_thread(&over_inner, &c2).unwrap_err()
    else {
        panic!("expected checkpoint error");
    };
    assert_eq!(
        msg,
        format!("{TOOL_PIPELINE_SCOPE_CODE}: the nested thread exceeds its bound")
    );
    // Cumulative descendant depth past 6 in receipt validation is refused.
    let err = validate_receipt_descendants(
        &pt1_2,
        &["d1".to_owned(), "d1/d2".to_owned(), "d1/d2/d3".to_owned()],
    )
    .unwrap_err();
    assert_eq!(
        err.to_string(),
        format!(
            "Checkpoint error: {TOOL_PIPELINE_SCOPE_CODE}: the nested thread receipt is invalid"
        )
    );
    assert_eq!(
        validate_receipt_descendants(&pt1_2, &["d1".to_owned(), "d1/d2".to_owned()])
            .unwrap()
            .len(),
        2
    );
}

#[test]
fn receipt_chaining_preserves_outer_to_inner_and_rejects_prefix_spoofing() {
    let c1 = lineage("call-1", "outer");
    let c2 = lineage("call-2", "inner");
    let outer_agent = "m1:member/a1";
    let pt1_1 = tool_pipeline_thread(outer_agent, &c1).unwrap();
    let inner_agent = format!("{pt1_1}/sub_agent");
    let pt1_2 = tool_pipeline_thread(&inner_agent, &c2).unwrap();
    let leaf_thread = format!("{pt1_2}/leaf");

    let mut event = Event::new("pipeline-child:call-2");
    stamp_durable_tool_thread_with_descendants(&mut event, &inner_agent, &c2, &["leaf".to_owned()])
        .unwrap();
    event.provider_metadata.insert(
        DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
        leaf_thread.clone(),
    );
    stamp_durable_tool_thread_with_descendants(
        &mut event,
        outer_agent,
        &c1,
        &["sub_agent".to_owned()],
    )
    .unwrap();

    let hops = proved_durable_tool_thread_chain(&event).unwrap().unwrap();
    assert_eq!(hops.len(), 2);
    assert_eq!(hops[0].thread_id, pt1_1);
    assert_eq!(hops[0].agent_thread, outer_agent);
    assert_eq!(hops[1].thread_id, pt1_2);
    assert_eq!(hops[1].agent_thread, inner_agent);

    // Projected call returns the outermost call's thread when descendant matches exactly.
    let projected = durable_thread_for_projected_call(
        &event,
        "batch-1",
        1,
        "call-1",
        "summarize",
        &json!({"task": "outer"}),
    )
    .unwrap();
    assert_eq!(projected.as_deref(), Some(pt1_1.as_str()));

    // Prefix-spoofed descendant threads are refused with the exact error message.
    for spoof in [
        format!("{pt1_2}/leaf_evil"),
        format!("{pt1_2}/leaf/extra"),
        format!("{pt1_2}/other"),
    ] {
        let mut forged = event.clone();
        forged
            .provider_metadata
            .insert(DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(), spoof);
        let GraphError::CheckpointError(msg) = durable_thread_for_projected_call(
            &forged,
            "batch-1",
            1,
            "call-1",
            "summarize",
            &json!({"task": "outer"}),
        )
        .unwrap_err() else {
            panic!("expected checkpoint error");
        };
        assert_eq!(
            msg,
            format!("{TOOL_PIPELINE_SCOPE_CODE}: the nested thread does not match its receipt")
        );
    }

    // Orphaned chain key without the outermost receipt is rejected.
    let mut orphaned = event.clone();
    orphaned
        .provider_metadata
        .remove(DURABLE_TOOL_THREAD_METADATA_KEY);
    let GraphError::CheckpointError(msg) = proved_durable_tool_thread_chain(&orphaned).unwrap_err()
    else {
        panic!("expected checkpoint error");
    };
    assert_eq!(
        msg,
        format!("{TOOL_PIPELINE_SCOPE_CODE}: the nested thread receipt chain is orphaned")
    );
}

#[test]
fn atomic_family_budget_reservation_refunds_on_overflow() {
    let budget = Arc::new(RunFanoutBudget::new());
    let pre: Vec<String> = (0..127).map(|n| format!("pre-{n}")).collect();
    let _pre_lease = budget
        .reserve_threads_guarded(pre.iter().map(String::as_str))
        .unwrap();
    let threads = ToolPipelineThreads::with_run_budget(2, Arc::clone(&budget));
    let family = vec![
        "m1/a1/pt1:x".to_owned(),
        "m1/a1/pt1:x/s1".to_owned(),
        "m1/a1/pt1:x/s2".to_owned(),
    ];
    let GraphError::CheckpointError(msg) =
        threads.reserve_family_in_run_budget(&family).unwrap_err()
    else {
        panic!("expected checkpoint error");
    };
    assert!(msg.starts_with(TOOL_PIPELINE_TOTAL_LIMIT_CODE), "{msg}");
    assert_eq!(
        budget.thread_count(),
        127,
        "overflow must reserve zero threads"
    );
    let two = vec!["m1/a1/pt1:y".to_owned(), "m1/a1/pt1:y/s1".to_owned()];
    let lease = threads.reserve_family_in_run_budget(&two).unwrap().unwrap();
    assert_eq!(budget.thread_count(), 129);
    drop(lease);
    assert_eq!(budget.thread_count(), 127);
}

#[test]
fn attached_run_budget_shares_the_129_cap_across_families_and_keeps_per_member_code() {
    let budget = Arc::new(RunFanoutBudget::new());
    // Reserve 125 static threads from other families in the same run.
    let existing: Vec<String> = (0..125).map(|n| format!("fam-{n}")).collect();
    let _existing_lease = budget
        .reserve_threads_guarded(existing.iter().map(String::as_str))
        .expect("125 static threads");
    let threads = ToolPipelineThreads::with_run_budget(2, Arc::clone(&budget));
    for call in 0..4 {
        let entry = admitted("m1:member/agent", &lineage(&format!("call-{call}"), "t"));
        threads.check_room_for(threads.len()).expect("within 8");
        let lease = threads
            .reserve_in_run_budget(&entry.thread_id)
            .expect("within 129 run total");
        // Idempotent on re-admission/replay.
        let _replay_lease = threads
            .reserve_in_run_budget(&entry.thread_id)
            .expect("idempotent replay");
        threads.register_with_lease(entry, lease);
    }
    assert_eq!(budget.thread_count(), 129);
    let fifth = admitted("m1:member/agent", &lineage("call-4", "t"));
    let GraphError::CheckpointError(message) =
        threads.reserve_in_run_budget(&fifth.thread_id).unwrap_err()
    else {
        panic!("expected checkpoint error");
    };
    assert!(
        message.starts_with(TOOL_PIPELINE_TOTAL_LIMIT_CODE),
        "{message}"
    );
    assert_eq!(budget.thread_count(), 129);

    // A separate member with room in its own budget still hits per-member limit 8 first.
    let other_budget = Arc::new(RunFanoutBudget::new());
    let per_member = ToolPipelineThreads::with_run_budget(2, other_budget);
    for call in 0..MAX_TOOL_PIPELINE_THREADS_PER_MEMBER {
        let entry = admitted("m2:member/agent", &lineage(&format!("c-{call}"), "t"));
        per_member.check_room_for(per_member.len()).unwrap();
        let lease = per_member.reserve_in_run_budget(&entry.thread_id).unwrap();
        per_member.register_with_lease(entry, lease);
    }
    let GraphError::CheckpointError(message) =
        per_member.check_room_for(per_member.len()).unwrap_err()
    else {
        panic!("expected checkpoint error");
    };
    assert!(message.starts_with(TOOL_PIPELINE_LIMIT_CODE), "{message}");
}

fn map_children(round: usize, items: usize) -> Vec<String> {
    (0..items)
        .map(|item| format!("m1:{:043}", round * 1000 + item))
        .collect()
}

fn registered_total(threads: &ToolPipelineThreads) -> usize {
    threads
        .dynamic_fanout_children
        .read()
        .unwrap()
        .values()
        .map(BTreeSet::len)
        .sum()
}

#[test]
fn a_loop_around_a_map_of_64_items_runs_20_rounds_under_the_fanout_cap() {
    let budget = Arc::new(RunFanoutBudget::new());
    let threads = ToolPipelineThreads::with_run_budget(1, Arc::clone(&budget));
    for round in 0..20 {
        let children = map_children(round, 64);
        let lease = budget
            .reserve_threads_guarded(children.iter().map(String::as_str))
            .expect("one visit fits the run's thread budget");
        threads
            .register_dynamic_fanout_children("root", &children)
            .unwrap_or_else(|error| panic!("round {round}: {error}"));
        assert_eq!(registered_total(&threads), 64, "round {round}");
        assert!(threads.has_exact_dynamic_child("root", &children[63]));
        // The visit ends: its children lose their lease.
        drop(lease);
    }
}

#[test]
fn a_child_that_is_still_live_keeps_counting_across_visits() {
    let budget = Arc::new(RunFanoutBudget::new());
    let threads = ToolPipelineThreads::with_run_budget(1, Arc::clone(&budget));
    let parked = map_children(0, 64);
    let _parked_lease = budget
        .reserve_threads_guarded(parked.iter().map(String::as_str))
        .unwrap();
    threads
        .register_dynamic_fanout_children("root", &parked)
        .unwrap();
    let next = map_children(1, 64);
    let _next_lease = budget
        .reserve_threads_guarded(next.iter().map(String::as_str))
        .unwrap();
    threads
        .register_dynamic_fanout_children("root", &next)
        .unwrap();
    assert_eq!(registered_total(&threads), 128);
    assert!(threads.has_exact_dynamic_child("root", &parked[0]));
}

#[test]
fn one_visit_that_asks_for_more_than_the_cap_is_still_refused() {
    let threads = ToolPipelineThreads::new(1);
    let too_many = map_children(0, MAX_DYNAMIC_FANOUT_CHILDREN + 1);
    let GraphError::CheckpointError(msg) = threads
        .register_dynamic_fanout_children("root", &too_many)
        .unwrap_err()
    else {
        panic!("expected checkpoint error");
    };
    assert!(msg.starts_with(TOOL_PIPELINE_TOTAL_LIMIT_CODE), "{msg}");
    assert_eq!(registered_total(&threads), 0);
}

#[test]
fn a_resumed_visit_counts_the_children_it_counted_before_the_crash() {
    let budget = Arc::new(RunFanoutBudget::new());
    let before = ToolPipelineThreads::with_run_budget(1, Arc::clone(&budget));
    let mut leases = Vec::new();
    for round in 0..3 {
        let children = map_children(round, 64);
        leases.push(
            budget
                .reserve_threads_guarded(children.iter().map(String::as_str))
                .unwrap(),
        );
        before
            .register_dynamic_fanout_children("root", &children)
            .unwrap();
        if round < 2 {
            drop(leases.remove(0));
        }
    }
    // The worker dies in round 2; a new worker restores only that visit.
    let resumed_budget = Arc::new(RunFanoutBudget::new());
    let after = ToolPipelineThreads::with_run_budget(1, Arc::clone(&resumed_budget));
    let current = map_children(2, 64);
    let _lease = resumed_budget
        .reserve_threads_guarded(current.iter().map(String::as_str))
        .unwrap();
    after
        .register_dynamic_fanout_children("root", &current)
        .unwrap();
    assert_eq!(registered_total(&before), registered_total(&after));
    assert_eq!(registered_total(&after), 64);
}
