use super::*;
use crate::agents::graph::node_events::{pipeline_node_event_channel, pipeline_node_signal_event};
use adk_rust::graph::GraphError;
use adk_rust::{AdkError, ErrorCategory, ErrorComponent};
use serde_json::json;
use std::sync::Arc;

fn parent() -> PipelineNodeEventScope {
    PipelineNodeEventScope::new("outer-call", "saved graph", "root/graph").unwrap()
}
fn threads() -> BTreeSet<String> {
    [
        "hashed-branch",
        "hashed-branch/owned",
        "hashed-branch/owned/inner",
    ]
    .map(str::to_owned)
    .into_iter()
    .collect()
}
fn binding(parent: Option<PipelineNodeEventScope>) -> ParallelEventScope {
    ParallelEventScope::from_catalog("root/graph", "hashed-branch", "owned", threads(), parent)
        .unwrap()
}
fn sender(
    scope: ParallelEventScope,
) -> (
    PipelineNodeEventSender,
    super::super::PipelineNodeEventReceiver,
) {
    let (mut sender, receiver) = pipeline_node_event_channel();
    sender.member_scope = Some(Arc::new(super::super::PipelineMemberScope::Parallel(scope)));
    (sender, receiver)
}

#[test]
fn parallel_scope_admits_only_factory_catalog_and_exact_parent_root() {
    assert!(
        ParallelEventScope::from_catalog(
            "root/other",
            "hashed-branch",
            "owned",
            threads(),
            Some(parent())
        )
        .is_err()
    );
    assert!(
        ParallelEventScope::from_catalog(
            "root/graph",
            "root/graph",
            "owned",
            threads(),
            Some(parent())
        )
        .is_err()
    );
    assert!(
        ParallelEventScope::from_catalog(
            "root/graph",
            "hashed-branch",
            "own",
            threads(),
            Some(parent())
        )
        .is_err()
    );
    let mut missing = threads();
    missing.remove("hashed-branch/owned");
    assert!(
        ParallelEventScope::from_catalog(
            "root/graph",
            "hashed-branch",
            "owned",
            missing,
            Some(parent())
        )
        .is_err()
    );
    let mut cycle = threads();
    cycle.insert("root/graph".to_owned());
    assert!(
        ParallelEventScope::from_catalog(
            "root/graph",
            "hashed-branch",
            "owned",
            cycle.clone(),
            None
        )
        .is_err()
    );
    assert!(
        ParallelEventScope::from_catalog(
            "root/graph",
            "hashed-branch",
            "owned",
            cycle,
            Some(parent())
        )
        .is_err()
    );
    let mut oversized = threads();
    for n in 0..MAX_BRANCH_THREADS {
        oversized.insert(format!("thread-{n}"));
    }
    assert!(
        ParallelEventScope::from_catalog(
            "root/graph",
            "hashed-branch",
            "owned",
            oversized,
            Some(parent())
        )
        .is_err()
    );
}

#[test]
fn hashed_edge_is_sidecar_only_and_local_scopes_keep_static_bounds() {
    let local = PipelineNodeEventScope::new("local-call", "owned", "hashed-branch/owned").unwrap();
    assert!(local.clone().with_parent(Some(parent())).is_err());
    let scope = binding(Some(parent()));
    assert!(scope.validate_local(Some(&local)).is_ok());
    let neighboring =
        PipelineNodeEventScope::new("neighbor", "neighbor", "hashed-branch/owned_suffix").unwrap();
    assert!(scope.validate_local(Some(&neighboring)).is_err());
    let skipped =
        PipelineNodeEventScope::new("inner", "inner", "hashed-branch/owned/inner").unwrap();
    assert!(scope.validate_local(Some(&skipped)).is_err());
    let nested_parent = parent()
        .with_parent(Some(
            PipelineNodeEventScope::new("root-call", "root", "root").unwrap(),
        ))
        .unwrap();
    let local_inner = PipelineNodeEventScope::new("inner", "inner", "hashed-branch/owned/inner")
        .unwrap()
        .with_parent(Some(local))
        .unwrap();
    // Combined depth 4 fits within MAX_PIPELINE_COMPOSITION_DEPTH (6).
    assert!(
        binding(Some(nested_parent.clone()))
            .validate_local(Some(&local_inner))
            .is_ok()
    );
    // Combined depth 7 exceeds MAX_PIPELINE_COMPOSITION_DEPTH (6) and is refused.
    let deep_local = ["l3", "l4", "l5", "l6"]
        .into_iter()
        .fold(
            (local_inner, "hashed-branch/owned/inner".to_owned()),
            |(acc, mut path), seg| {
                path.push('/');
                path.push_str(seg);
                let next = PipelineNodeEventScope::new(seg, seg, &path)
                    .unwrap()
                    .with_parent(Some(acc))
                    .unwrap();
                (next, path)
            },
        )
        .0;
    assert!(
        binding(Some(nested_parent))
            .validate_local(Some(&deep_local))
            .is_err()
    );
}

#[tokio::test]
async fn parallel_events_preserve_ancestor_attribution_and_original_identity() {
    let (sender, receiver) = sender(binding(Some(parent())));
    assert!(
        sender
            .inherited_event_scope("hashed-branch_suffix", None)
            .is_err()
    );
    assert!(
        sender
            .inherited_event_scope("hashed-branch/owned", None)
            .is_err()
    );
    let inherited = sender
        .inherited_event_scope("hashed-branch", None)
        .unwrap()
        .unwrap();
    assert_eq!(inherited.parent_call_id(), "outer-call");
    let local = PipelineNodeEventScope::new("local-call", "owned", "hashed-branch/owned").unwrap();
    assert!(
        sender
            .inherited_event_scope("hashed-branch", Some(&local))
            .is_err()
    );
    assert_eq!(
        sender
            .inherited_event_scope("hashed-branch/owned", Some(&local))
            .unwrap()
            .unwrap()
            .parent_call_id(),
        "outer-call"
    );
    let mut original = Event::new("saved-original");
    original.invocation_id = "pipeline-child:outer-call".to_owned();
    original.author = "saved graph".to_owned();
    original.branch = "application.application_12".to_owned();
    original
        .provider_metadata
        .insert("receipt".to_owned(), "immutable".to_owned());
    let immutable = serde_json::to_value(&original).unwrap();
    sender
        .send_original_application_event(original.clone(), Some(&local), "root-invocation")
        .await
        .unwrap();
    let mut channel = receiver.inner.lock().await.take().unwrap();
    let projected = pipeline_node_signal_event(
        channel.recv().await.unwrap(),
        "root-invocation",
        "root agent",
        "application",
    )
    .unwrap();
    assert_eq!(
        projected.provider_metadata[DESCENDANT_CONTAINER_INVOCATION_KEY],
        "pipeline-child:outer-call"
    );
    assert_eq!(
        projected.provider_metadata[DESCENDANT_PARENT_CALL_KEY],
        "local-call"
    );
    assert_eq!(
        projected.provider_metadata[DESCENDANT_CHECKPOINT_THREAD_KEY],
        "hashed-branch/owned"
    );
    // FU-264: the member's own child is named against the proved branch
    // thread, as its node events are.
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(
            &projected.provider_metadata[crate::agents::events::FANOUT_MEMBER_THREAD_KEY]
        )
        .unwrap(),
        serde_json::json!({"call": "local-call", "thread": "hashed-branch"})
    );
    let mut restored = projected;
    for key in [
        DESCENDANT_CONTAINER_INVOCATION_KEY,
        DESCENDANT_PARENT_CALL_KEY,
        DESCENDANT_CHECKPOINT_THREAD_KEY,
        crate::agents::events::FANOUT_MEMBER_THREAD_KEY,
    ] {
        restored.provider_metadata.remove(key);
    }
    assert_eq!(serde_json::to_value(restored).unwrap(), immutable);
    assert_eq!(serde_json::to_value(&original).unwrap(), immutable);
    sender
        .send("answer", Some(&local), Event::new("node-progress"))
        .await
        .unwrap();
    let node = pipeline_node_signal_event(
        channel.recv().await.unwrap(),
        "root-invocation",
        "root agent",
        "application",
    )
    .unwrap();
    assert_eq!(node.invocation_id, "pipeline-child:local-call");
    assert_eq!(
        node.provider_metadata[DESCENDANT_CONTAINER_INVOCATION_KEY],
        "pipeline-child:outer-call"
    );
    assert_eq!(node.author, "owned");
}

#[test]
fn routed_leaf_retains_its_nearest_edge_and_refuses_partial_or_unknown_threads() {
    let (sender, _) = sender(binding(Some(parent())));
    let mut event = Event::new("ordinary-leaf");
    event.provider_metadata.insert(
        DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
        "ordinary-child".to_owned(),
    );
    event.provider_metadata.insert(
        DESCENDANT_PARENT_CALL_KEY.to_owned(),
        "ordinary-call".to_owned(),
    );
    event.provider_metadata.insert(
        DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
        "hashed-branch/owned/inner".to_owned(),
    );
    let original = json!(event);
    sender
        .project_parallel_application_event(&mut event, None, "root-invocation", None)
        .unwrap();
    assert_eq!(json!(event), original);
    event.provider_metadata.insert(
        DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
        "hashed-branch/owned_suffix".to_owned(),
    );
    assert!(
        sender
            .project_parallel_application_event(&mut event, None, "root-invocation", None)
            .is_err()
    );
    event.provider_metadata.remove(DESCENDANT_PARENT_CALL_KEY);
    assert!(
        sender
            .project_parallel_application_event(&mut event, None, "root-invocation", None)
            .is_err()
    );
}

/// An Agent child's leaf has no checkpoint thread: its activation receipt
/// (stamped by the scoped runtime) proves the branch thread instead.
#[test]
fn agent_child_leaf_is_proved_by_its_activation_receipt() {
    use crate::agents::pipeline::scoped_applications::PipelineApplicationScope;
    let definition = crate::agents::graph::compiler::PipelineDefinition::from_yaml(
        "state: {answer: str}\nentry_point: child\nnodes:\n  - id: child\n    type: agent\n    tool: assistant\n    input_mapping: {task: {type: fixed, value: work}}\n    output: [answer]\n    transition: END\n",
    )
    .unwrap();
    let scope = PipelineApplicationScope::new(String::new(), &definition, None).unwrap();
    let leaf = |thread: &str| {
        let mut event = Event::new("agent-leaf");
        event.provider_metadata.insert(
            DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
            "agent-child".to_owned(),
        );
        event.provider_metadata.insert(
            DESCENDANT_PARENT_CALL_KEY.to_owned(),
            "agent-call".to_owned(),
        );
        scope
            .activate(thread, "child", 0)
            .unwrap()
            .stamp_with_branch(&mut event, "elitea.saved_applications".to_owned())
            .unwrap();
        event
    };
    let (sender, _) = sender(binding(Some(parent())));
    let mut event = leaf("hashed-branch/owned");
    let original = json!(event);
    sender
        .project_parallel_application_event(&mut event, None, "root-invocation", None)
        .unwrap();
    assert_eq!(json!(event), original, "the leaf keeps its own edge");
    // A receipt for a thread this branch does not own.
    let mut foreign = leaf("other-branch");
    assert!(
        sender
            .project_parallel_application_event(&mut foreign, None, "root-invocation", None)
            .is_err()
    );
    // No receipt: nothing proves the leaf.
    let mut bare = leaf("hashed-branch/owned");
    bare.provider_metadata.remove(
        crate::agents::pipeline::scoped_applications::PIPELINE_APPLICATION_SCOPE_METADATA_KEY,
    );
    assert!(
        sender
            .project_parallel_application_event(&mut bare, None, "root-invocation", None)
            .is_err()
    );
}

#[tokio::test]
async fn ordinary_sender_keeps_existing_root_projection() {
    let (sender, receiver) = pipeline_node_event_channel();
    sender
        .send("answer", None, Event::new("ordinary"))
        .await
        .unwrap();
    let mut channel = receiver.inner.lock().await.take().unwrap();
    let event = pipeline_node_signal_event(
        channel.recv().await.unwrap(),
        "root-invocation",
        "root agent",
        "application",
    )
    .unwrap();
    assert_eq!(event.invocation_id, "root-invocation");
    assert_eq!(event.author, "root agent");
    assert_eq!(event.branch, "application");
    assert!(
        !event
            .provider_metadata
            .contains_key(DESCENDANT_CHECKPOINT_THREAD_KEY)
    );
}

/// A fixed Parallel member's failure is its branch outcome: its failure
/// signals never reach the root stream, and an approved call that may have
/// started stays typed on the branch (browser finding, 2026-10-27).
#[tokio::test]
async fn a_member_failure_stays_in_its_branch_and_a_root_failure_ends_the_run() {
    let (mut member, receiver) = sender(binding(Some(parent())));
    member.fanout_member = true;
    member
        .send_execution_failure("pipeline.tool_unavailable")
        .await
        .unwrap();
    member
        .send_model_failure(&AdkError::new(
            ErrorComponent::Model,
            ErrorCategory::Internal,
            "model.failed",
            "failed",
        ))
        .await
        .unwrap();
    assert_eq!(receiver.try_failure_code().await, None);
    let stop = member
        .approved_call_stop(
            crate::protocol::output::RECOVERY_REFUSED_UPSTREAM_CODE,
            "rev",
        )
        .await
        .expect("a typed member stop");
    assert!(
        matches!(&stop, GraphError::NodeExecutionFailed { message, .. }
        if message.starts_with(crate::agents::pipeline::scoped_runtime::CALL_MAY_HAVE_STARTED_CODE))
    );
    assert_eq!(receiver.try_failure_code().await, None);

    let (root, receiver) = pipeline_node_event_channel();
    root.send_execution_failure("pipeline.tool_unavailable")
        .await
        .unwrap();
    assert_eq!(
        receiver.try_failure_code().await,
        Some("pipeline.tool_unavailable")
    );
}

/// A nested pipeline leaf of the member Agent on `agent_thread`, with its
/// receipt and the thread it names.
fn nested_leaf(
    agent_thread: &str,
    call: &crate::agents::application_pipeline::PipelineToolCallLineage,
    named: &str,
) -> Event {
    let mut event = Event::new("nested-leaf");
    event.provider_metadata.insert(
        DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
        "member-agent".to_owned(),
    );
    event
        .provider_metadata
        .insert(DESCENDANT_PARENT_CALL_KEY.to_owned(), "call-1".to_owned());
    crate::agents::graph::tool_pipeline_threads::stamp_durable_tool_thread(
        &mut event,
        agent_thread,
        call,
    )
    .unwrap();
    event.provider_metadata.insert(
        DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
        named.to_owned(),
    );
    event
}

/// FU-291 C1: a member admits a nested pipeline thread only when the event's
/// receipt re-derives it from an Agent thread of this member and its lineage,
/// and that thread is registered in the set the member's checkpointer admits
/// into. The root (no registry) is unchanged.
#[test]
fn a_nested_pipeline_thread_is_proved_by_its_receipt_and_the_member_registry() {
    use crate::agents::graph::tool_pipeline_threads::tests::{admitted, lineage};
    use crate::agents::graph::tool_pipeline_threads::{ToolPipelineThreads, tool_pipeline_thread};
    let agent = "hashed-branch/owned";
    let call = lineage("call-1", "summarize");
    let thread = tool_pipeline_thread(agent, &call).unwrap();
    let registry = Arc::new(ToolPipelineThreads::new(threads().len()));
    let mut scope = binding(Some(parent()));
    scope.tool_threads = Some(Arc::clone(&registry));
    let (member, _) = sender(scope);
    let project = |event: &mut Event| {
        member.project_parallel_application_event(event, None, "root-invocation", None)
    };

    // A correct derivation whose writer is not active (nothing registered).
    assert!(project(&mut nested_leaf(agent, &call, &thread)).is_err());

    registry.register(admitted(agent, &call));
    let mut proved = nested_leaf(agent, &call, &thread);
    let original = json!(proved);
    project(&mut proved).unwrap();
    assert_eq!(json!(proved), original, "the nearest edge is kept as is");

    // The string alone, with no receipt.
    let mut bare = nested_leaf(agent, &call, &thread);
    bare.provider_metadata
        .remove(crate::agents::graph::tool_pipeline_threads::DURABLE_TOOL_THREAD_METADATA_KEY);
    assert!(project(&mut bare).is_err());

    // Another member's receipt: its own derivation names another thread, and
    // naming this member's registered thread under it fails the derivation.
    let other_agent = "other-branch/owned";
    let other = tool_pipeline_thread(other_agent, &call).unwrap();
    assert!(project(&mut nested_leaf(other_agent, &call, &other)).is_err());
    assert!(project(&mut nested_leaf(other_agent, &call, &thread)).is_err());

    // A registered thread under a receipt with a changed lineage.
    let changed = lineage("call-1", "another task");
    assert!(project(&mut nested_leaf(agent, &changed, &thread)).is_err());

    // The member root is never an Agent thread.
    let rooted = tool_pipeline_thread("hashed-branch", &call).unwrap();
    registry.register(admitted("hashed-branch", &call));
    assert!(project(&mut nested_leaf("hashed-branch", &call, &rooted)).is_err());

    // Without a registry (no admission lent) nothing nested is admitted.
    let (unlent, _) = sender(binding(Some(parent())));
    assert!(
        unlent
            .project_parallel_application_event(
                &mut nested_leaf(agent, &call, &thread),
                None,
                "root-invocation",
                None
            )
            .is_err()
    );
}

#[test]
fn nested_pt1_descendant_and_agent_leaf_require_exact_chained_proof() {
    use crate::agents::graph::tool_pipeline_threads::tests::{admitted_with_descendants, lineage};
    use crate::agents::graph::tool_pipeline_threads::{
        ToolPipelineThreads, stamp_durable_tool_thread_with_descendants, tool_pipeline_thread,
    };
    let agent = "hashed-branch/owned";
    let call_1 = lineage("call-1", "outer");
    let call_2 = lineage("call-2", "inner");
    let pt1_1 = tool_pipeline_thread(agent, &call_1).unwrap();
    let inner_agent = format!("{pt1_1}/inner");
    let pt1_2 = tool_pipeline_thread(&inner_agent, &call_2).unwrap();
    let sub_leaf = format!("{pt1_2}/sub");

    let registry = Arc::new(ToolPipelineThreads::new(threads().len()));
    registry.register(admitted_with_descendants(agent, &call_1, &["inner"]));
    registry.register(admitted_with_descendants(&inner_agent, &call_2, &["sub"]));
    let mut scope = binding(Some(parent()));
    scope.tool_threads = Some(Arc::clone(&registry));
    let (member, _) = sender(scope);
    let project = |event: &mut Event| {
        member.project_parallel_application_event(event, None, "root-invocation", None)
    };

    let make_chained = || {
        let mut event = Event::new("nested-chained");
        event.provider_metadata.insert(
            DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
            "member-agent".to_owned(),
        );
        event
            .provider_metadata
            .insert(DESCENDANT_PARENT_CALL_KEY.to_owned(), "call-1".to_owned());
        stamp_durable_tool_thread_with_descendants(
            &mut event,
            &inner_agent,
            &call_2,
            &["sub".to_owned()],
        )
        .unwrap();
        event.provider_metadata.insert(
            DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
            sub_leaf.clone(),
        );
        stamp_durable_tool_thread_with_descendants(
            &mut event,
            agent,
            &call_1,
            &["inner".to_owned()],
        )
        .unwrap();
        event
    };

    // Exact admitted descendant across 2-hop chain passes.
    project(&mut make_chained()).unwrap();
    // Prefix-spoofed descendant mutated after stamping is rejected at projection.
    let mut spoofed = make_chained();
    spoofed.provider_metadata.insert(
        DESCENDANT_CHECKPOINT_THREAD_KEY.to_owned(),
        format!("{pt1_2}/sub_evil"),
    );
    assert_eq!(
        project(&mut spoofed).unwrap_err().code,
        "elitea_pipeline.node_event_channel_unavailable"
    );

    // Agent-leaf projection arm (no DESCENDANT_CHECKPOINT_THREAD_KEY) verifies
    // activation.thread_id() via `proves_tool_thread`.
    let def = crate::agents::graph::compiler::PipelineDefinition::from_yaml(
        "state: {input: str, out: str}\nentry_point: inner\nnodes:\n  - id: inner\n    type: agent\n    tool: helper\n    input_mapping: {task: {type: variable, value: input}}\n    output: [out]\n    transition: END\n",
    )
    .unwrap();
    let scope_obj = crate::agents::pipeline::scoped_applications::PipelineApplicationScope::new(
        String::new(),
        &def,
        None,
    )
    .unwrap();
    let activation = scope_obj.activate(&pt1_1, "inner", 1).unwrap();
    let mut agent_leaf = Event::new("agent-leaf");
    agent_leaf.provider_metadata.insert(
        DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
        "member-agent".to_owned(),
    );
    agent_leaf
        .provider_metadata
        .insert(DESCENDANT_PARENT_CALL_KEY.to_owned(), "call-1".to_owned());
    activation
        .stamp_with_branch(
            &mut agent_leaf,
            crate::agents::events::APPLICATION_BRANCH_ROOT.to_owned(),
        )
        .unwrap();
    // Without the durable receipt, the Agent leaf under `<pt1>` is rejected.
    assert_eq!(
        project(&mut agent_leaf.clone()).unwrap_err().code,
        "elitea_pipeline.node_event_channel_unavailable"
    );
    stamp_durable_tool_thread_with_descendants(
        &mut agent_leaf,
        agent,
        &call_1,
        &["inner".to_owned()],
    )
    .unwrap();
    project(&mut agent_leaf).unwrap();
}

#[test]
fn enclosing_agent_path_tiers_substitutes_outer_fo1_and_allows_valid_dynamic_fanout_threads() {
    let mut outer_scope = binding(None);
    let outer_call = crate::agents::graph::fanout_frames::member_call_id("hashed-branch");
    outer_scope.member_tier = Some(
        serde_json::json!({
            "call": outer_call,
            "ordinal": 2,
        })
        .to_string(),
    );
    let (outer_sender, _) = sender(outer_scope);
    let owned_scope =
        PipelineNodeEventScope::new("owned-call", "outer_agent", "hashed-branch/owned")
            .expect("owned scope");
    let tiers = outer_sender
        .enclosing_agent_path_tiers(Some(&owned_scope))
        .expect("enclosing tiers");
    assert_eq!(tiers.len(), 1);
    assert_eq!(tiers[0].call_id, outer_call);
    assert_eq!(tiers[0].name, "outer_agent");
    assert_eq!(tiers[0].sibling_ordinal, Some(2));

    let valid_p1 = "p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q";
    let valid_m1_child = "m1:KRe5343ZNGVAvfuZ-MJ-RAfTgyFfIxbwR_9OVB4NU24/worker";
    assert!(is_dynamic_fanout_thread(valid_p1));
    assert!(is_dynamic_fanout_thread(valid_m1_child));
    assert!(!is_dynamic_fanout_thread("p1:too-short"));
    assert!(!is_dynamic_fanout_thread(
        "p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q/a/b/c/d/e/f/g"
    ));
    assert!(!is_dynamic_fanout_thread(
        "p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q/bad id"
    ));
    assert!(!is_dynamic_fanout_thread(
        "p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q/../../other"
    ));
    assert!(!is_dynamic_fanout_thread(
        "p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q/./worker"
    ));
    let overlong = format!(
        "p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q/{}",
        "a".repeat(crate::agents::graph::tool_pipeline_threads::MAX_TOOL_PIPELINE_THREAD_BYTES)
    );
    assert!(!is_dynamic_fanout_thread(&overlong));
}

#[test]
fn dynamic_fanout_event_requires_exact_registered_ownership() {
    use crate::agents::graph::tool_pipeline_threads::tests::{admitted, lineage};
    use crate::agents::graph::tool_pipeline_threads::{
        ToolPipelineThreads, stamp_durable_tool_thread_with_descendants, tool_pipeline_thread,
    };
    let agent = "hashed-branch/owned";
    let call_1 = lineage("call-1", "outer");
    let pt1 = tool_pipeline_thread(agent, &call_1).unwrap();
    let owned_p1 = "p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q";
    let owned_p1_agent = format!("{owned_p1}/inner");
    let sibling_p1 = "p1:KRe5343ZNGVAvfuZ-MJ-RAfTgyFfIxbwR_9OVB4NU24";
    let sibling_p1_agent = format!("{sibling_p1}/inner");

    let registry = Arc::new(ToolPipelineThreads::new(2));
    registry.register(admitted(agent, &call_1));
    registry
        .register_dynamic_fanout_children(&pt1, &[owned_p1.to_owned(), owned_p1_agent.clone()])
        .unwrap();
    assert!(
        registry
            .register_dynamic_fanout_children(
                &pt1,
                &["p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q/../../other".to_owned()],
            )
            .is_ok()
    );
    assert!(!registry.allows_dynamic_fanout_descendant(
        &registry.admitted(&pt1, agent).unwrap(),
        "p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q/../../other"
    ));

    let mut scope = binding(Some(parent()));
    scope.tool_threads = Some(Arc::clone(&registry));
    let (member, _) = sender(scope);
    let project = |event: &mut Event| {
        member.project_parallel_application_event(event, None, "root-invocation", None)
    };
    let def = crate::agents::graph::compiler::PipelineDefinition::from_yaml(
        "state: {input: str, out: str}\nentry_point: inner\nnodes:\n  - id: inner\n    type: agent\n    tool: helper\n    input_mapping: {task: {type: variable, value: input}}\n    output: [out]\n    transition: END\n",
    )
    .unwrap();
    let scope_obj = crate::agents::pipeline::scoped_applications::PipelineApplicationScope::new(
        String::new(),
        &def,
        None,
    )
    .unwrap();
    let make_event = |fanout_root: &str| {
        let activation = scope_obj.activate(fanout_root, "inner", 1).unwrap();
        let mut event = Event::new("dynamic-fanout-leaf");
        event.provider_metadata.insert(
            DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
            "member-agent".to_owned(),
        );
        event
            .provider_metadata
            .insert(DESCENDANT_PARENT_CALL_KEY.to_owned(), "call-1".to_owned());
        activation
            .stamp_with_branch(
                &mut event,
                crate::agents::events::APPLICATION_BRANCH_ROOT.to_owned(),
            )
            .unwrap();
        stamp_durable_tool_thread_with_descendants(&mut event, agent, &call_1, &[]).unwrap();
        event
    };

    // Registered dynamic fan-out thread under the proved /pt1: family is admitted.
    project(&mut make_event(owned_p1)).unwrap();
    // Unregistered sibling p1: thread is refused despite valid syntax and receipt.
    assert_eq!(
        project(&mut make_event(sibling_p1)).unwrap_err().code,
        "elitea_pipeline.node_event_channel_unavailable"
    );
    assert!(!registry.allows_dynamic_fanout_descendant(
        &registry.admitted(&pt1, agent).unwrap(),
        &sibling_p1_agent
    ));
}

fn assert_invalid_nested_bridges_rejected(
    t_b1: &crate::agents::graph::tool_pipeline_threads::ToolPipelineThreads,
    p1_b2_a2: &str,
    pt1_2: &str,
    pt1_2_sibling: &str,
) {
    assert!(
        t_b1.register_nested_tool_pipeline_children(p1_b2_a2, &[])
            .is_err()
    );
    assert!(
        t_b1.register_nested_tool_pipeline_children(
            p1_b2_a2,
            std::slice::from_ref(&pt1_2_sibling.to_owned())
        )
        .is_err()
    );
    let overlong = format!(
        "{pt1_2}/{}",
        "x".repeat(crate::agents::graph::tool_pipeline_threads::MAX_TOOL_PIPELINE_THREAD_BYTES)
    );
    for bad in [
        format!("{pt1_2}/../escape"),
        format!("{pt1_2}/./dot"),
        format!("{pt1_2}/bad\nid"),
        pt1_2_sibling.to_owned(),
        overlong,
    ] {
        assert!(
            t_b1.register_nested_tool_pipeline_children(p1_b2_a2, &[pt1_2.to_owned(), bad])
                .is_err()
        );
    }
}

#[test]
fn two_level_pt1_ancestor_bridge_routes_events_and_isolates_siblings() {
    use crate::agents::graph::tool_pipeline_threads::tests::{admitted, lineage};
    use crate::agents::graph::tool_pipeline_threads::{
        ToolPipelineThreads, stamp_durable_tool_thread_with_descendants, tool_pipeline_thread,
    };

    let agent_1 = "hashed-branch/owned";
    let call_1 = lineage("call-1", "outer");
    let pt1_1 = tool_pipeline_thread(agent_1, &call_1).unwrap();
    let p1_b2 = "p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q";
    let p1_b2_a2 = format!("{p1_b2}/a2");
    let p1_b2_sibling_a2 = "p1:KRe5343ZNGVAvfuZ-MJ-RAfTgyFfIxbwR_9OVB4NU24/a2";
    let call_2 = lineage("call-2", "inner");
    let pt1_2 = tool_pipeline_thread(&p1_b2_a2, &call_2).unwrap();
    let pt1_2_sub = format!("{pt1_2}/sub");
    let pt1_2_sibling = tool_pipeline_thread(p1_b2_sibling_a2, &call_2).unwrap();
    let p1_b3 = "p1:AaBbCcDdEeFfGgHhIiJjKkLlMmNnOoPpQqRrSsTtUuV";
    let p1_b3_sibling = "p1:WwXxYyZz0123456789-_AaBbCcDdEeFfGgHhIiJjKkL";

    let t_b1 = Arc::new(ToolPipelineThreads::new(2));
    t_b1.register(admitted(agent_1, &call_1));
    t_b1.register_dynamic_fanout_children(&pt1_1, &[p1_b2.to_owned(), p1_b2_a2.clone()])
        .unwrap();
    assert_invalid_nested_bridges_rejected(&t_b1, &p1_b2_a2, &pt1_2, &pt1_2_sibling);

    // Register the bridge edge p1:b2/a2 -> [pt1:2, pt1:2/sub] in T_b1, then Parallel_3 under pt1:2.
    t_b1.register_nested_tool_pipeline_children(&p1_b2_a2, &[pt1_2.clone(), pt1_2_sub.clone()])
        .unwrap();
    t_b1.register_dynamic_fanout_children(&pt1_2, &[p1_b3.to_owned()])
        .unwrap();

    let admitted_pt1_1 = t_b1.admitted(&pt1_1, agent_1).unwrap();
    assert!(t_b1.allows_dynamic_fanout_descendant(&admitted_pt1_1, &pt1_2));
    assert!(t_b1.allows_dynamic_fanout_descendant(&admitted_pt1_1, &pt1_2_sub));
    assert!(t_b1.allows_dynamic_fanout_descendant(&admitted_pt1_1, p1_b3));
    assert!(!t_b1.allows_dynamic_fanout_descendant(&admitted_pt1_1, &pt1_2_sibling));
    assert!(!t_b1.allows_dynamic_fanout_descendant(&admitted_pt1_1, p1_b3_sibling));

    let mut scope = binding(Some(parent()));
    scope.tool_threads = Some(Arc::clone(&t_b1));
    let (member, _) = sender(scope);
    let def = crate::agents::graph::compiler::PipelineDefinition::from_yaml(
        "state: {input: str, out: str}\nentry_point: inner\nnodes:\n  - id: inner\n    type: agent\n    tool: helper\n    input_mapping: {task: {type: variable, value: input}}\n    output: [out]\n    transition: END\n",
    )
    .unwrap();
    let scope_obj = crate::agents::pipeline::scoped_applications::PipelineApplicationScope::new(
        String::new(),
        &def,
        None,
    )
    .unwrap();
    let make_event = |fanout_root: &str| {
        let activation = scope_obj.activate(fanout_root, "inner", 1).unwrap();
        let mut event = Event::new("two-level-dynamic-fanout-leaf");
        event.provider_metadata.insert(
            DESCENDANT_CONTAINER_INVOCATION_KEY.to_owned(),
            "member-agent".to_owned(),
        );
        event
            .provider_metadata
            .insert(DESCENDANT_PARENT_CALL_KEY.to_owned(), "call-1".to_owned());
        activation
            .stamp_with_branch(
                &mut event,
                crate::agents::events::APPLICATION_BRANCH_ROOT.to_owned(),
            )
            .unwrap();
        stamp_durable_tool_thread_with_descendants(&mut event, agent_1, &call_1, &[]).unwrap();
        event
    };
    member
        .project_parallel_application_event(&mut make_event(p1_b3), None, "root-invocation", None)
        .unwrap();
    assert_eq!(
        member
            .project_parallel_application_event(
                &mut make_event(p1_b3_sibling),
                None,
                "root-invocation",
                None,
            )
            .unwrap_err()
            .code,
        "elitea_pipeline.node_event_channel_unavailable"
    );
}

#[test]
fn parallel_event_scope_proves_tool_thread_and_rejects_sibling_spoof() {
    use crate::agents::graph::tool_pipeline_threads::tests::{admitted, lineage};
    use crate::agents::graph::tool_pipeline_threads::{
        ToolPipelineThreads, stamp_durable_tool_thread_with_descendants, tool_pipeline_thread,
    };

    let agent_1 = "hashed-branch/owned";
    let call_1 = lineage("call-pt1-1", "outer");
    let pt1_1 = tool_pipeline_thread(agent_1, &call_1).unwrap();
    let p1_a = "p1:Z8y5h_dA4WoUJhoL5KeWzytJ6KsEHvKFo9OBSMzxW6Q";
    let p1_b = "p1:KRe5343ZNGVAvfuZ-MJ-RAfTgyFfIxbwR_9OVB4NU24";

    let registry = Arc::new(ToolPipelineThreads::new(2));
    registry.register(admitted(agent_1, &call_1));
    registry
        .register_dynamic_fanout_children(&pt1_1, &[p1_a.to_owned()])
        .unwrap();

    let mut scope = binding(Some(parent()));
    scope.tool_threads = Some(Arc::clone(&registry));

    let mut ev = Event::new("prove-dynamic-p1");
    stamp_durable_tool_thread_with_descendants(&mut ev, agent_1, &call_1, &[]).unwrap();
    assert!(scope.proves_tool_thread(&ev, p1_a));
    assert!(!scope.proves_tool_thread(&ev, p1_b));
    assert!(!scope.proves_tool_thread(&ev, &format!("{p1_a}/unregistered")));
}
