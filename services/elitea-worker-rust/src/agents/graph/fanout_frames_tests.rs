use serde_json::Value;

use super::*;

const FIXTURES: &str = concat!(
    env!("CARGO_MANIFEST_DIR"),
    "/../../libs/jsonschema/runtime/v1/fixtures/"
);

fn fixture(name: &str) -> Vec<u8> {
    std::fs::read(format!("{FIXTURES}{name}")).expect("fixture")
}

fn fixture_json(name: &str) -> Value {
    serde_json::from_slice(&fixture(name)).expect("fixture json")
}

fn member() -> FanoutMemberV1 {
    FanoutMemberV1 {
        activation: "9f2c4e1a7b3d5f60".to_owned(),
        destination: None,
        join: None,
        kind: "parallel",
        max_concurrency: None,
        member: "jira_branch".to_owned(),
        node: "research".to_owned(),
        ordinal: 1,
        total: 3,
    }
}

fn hierarchy() -> MemberHierarchy {
    MemberHierarchy {
        path: vec![AgentPathTier {
            call_id: "fo1_fd47d5a520dc10ff429e8c38e13656305daf31781c78c477db942ad604db4031"
                .to_owned(),
            name: "Researcher".to_owned(),
            sibling_ordinal: Some(1),
        }],
    }
}

fn tool_guard_display() -> CardDisplay {
    CardDisplay {
        action_label: Some("Create issue".to_owned()),
        guardrail_type: "sensitive_tool",
        message: "Approve creating a Jira issue?".to_owned(),
        node_name: Some("sensitive_tool_guard".to_owned()),
        tool_args_json: Some(r#"{"project":"OPS","summary":"Disk full"}"#.to_owned()),
        tool_call_id: Some("call_jira_1".to_owned()),
        tool_name: Some("create_issue".to_owned()),
        toolkit_name: Some("jira".to_owned()),
        toolkit_type: Some("jira".to_owned()),
        ..CardDisplay::default()
    }
}

fn card_input<'a>(
    hierarchy: &'a MemberHierarchy,
    member: Option<&'a FanoutMemberV1>,
    actions: &'a [&'static str],
) -> CardInput<'a> {
    CardInput {
        interrupt_key: "93ba421dbbbcc4f07e5b3366f081d1ef3ac983c422a3b9e48ed1fbe05b2d6a87",
        interrupt_id: "hitl:sensitive:0001",
        kind: CardKind::ToolGuard,
        available_actions: actions,
        payload_sha256: "187c94b83c2e41baadf2b343172080a6a152294c3c6eaebb7e639b1b8f5e76c4",
        display: tool_guard_display(),
        hierarchy,
        member,
    }
}

#[test]
fn the_card_serializes_to_the_contract_fixture_bytes() {
    let hierarchy = hierarchy();
    let member = member();
    let card = InterruptCardV1::new(card_input(
        &hierarchy,
        Some(&member),
        &["approve", "reject", "block_with_comment"],
    ))
    .expect("card");
    assert_eq!(
        serde_json::to_vec(&card).expect("json"),
        fixture("fanout-interrupt-card-v1.json")
    );
    let event = interrupt_pending_event(&card).expect("frame");
    assert_eq!(event.r#type, "agent_interrupt_pending");
    let metadata: Value = serde_json::from_slice(&event.response_metadata).expect("metadata");
    assert_eq!(
        metadata["interrupt_card_v1"],
        fixture_json("fanout-interrupt-card-v1.json")
    );
    assert_eq!(metadata["parent_agent_name"], "Researcher");
    assert_eq!(metadata["pause_progress"], true);
    assert_eq!(metadata["fanout_v1"]["ordinal"], 1);
}

#[test]
fn incoherent_cards_are_refused() {
    let hierarchy = hierarchy();
    let member = member();
    // An action the kind does not offer.
    assert!(InterruptCardV1::new(card_input(&hierarchy, Some(&member), &["answer"])).is_err());
    // Duplicate actions, no actions, five actions.
    assert!(
        InterruptCardV1::new(card_input(
            &hierarchy,
            Some(&member),
            &["approve", "approve"]
        ))
        .is_err()
    );
    assert!(InterruptCardV1::new(card_input(&hierarchy, Some(&member), &[])).is_err());
    // A fan-out member without a tier carrying its ordinal.
    let flat = MemberHierarchy {
        path: vec![AgentPathTier {
            sibling_ordinal: None,
            ..hierarchy.path[0].clone()
        }],
    };
    assert!(InterruptCardV1::new(card_input(&flat, Some(&member), &["approve"])).is_err());
    // A static pause offers only `continue`.
    let mut input = card_input(&hierarchy, Some(&member), &["approve"]);
    input.kind = CardKind::HitlNode;
    input.display.guardrail_type = "pipeline_static";
    assert!(InterruptCardV1::new(input).is_err());
    let mut input = card_input(&hierarchy, Some(&member), &["continue"]);
    input.kind = CardKind::HitlNode;
    input.display.guardrail_type = "pipeline_static";
    assert!(InterruptCardV1::new(input).is_ok());
    // Guardrail of another kind.
    let mut input = card_input(&hierarchy, Some(&member), &["answer"]);
    input.kind = CardKind::AskUser;
    assert!(
        InterruptCardV1::new(input).is_err(),
        "ask_user with sensitive_tool"
    );
}

#[test]
fn a_coordinator_card_has_an_empty_hierarchy() {
    let empty = MemberHierarchy { path: Vec::new() };
    let card = InterruptCardV1::new(card_input(&empty, None, &["approve"])).expect("card");
    let value = serde_json::to_value(&card).expect("json");
    assert!(value["parent_agent_name"].is_null());
    assert!(value["parent_agent_call_id"].is_null());
    assert_eq!(value["parent_agent_path"], serde_json::json!([]));
    assert!(InterruptCardV1::new(card_input(&hierarchy(), None, &["approve"])).is_err());
}

#[test]
fn member_ordinal_bounds_parallel_16_map_64() {
    let mut parallel = member();
    for (total, ok) in [(16, true), (17, false)] {
        parallel.total = total;
        parallel.ordinal = total;
        let tiers = MemberHierarchy {
            path: vec![AgentPathTier {
                sibling_ordinal: Some(total),
                ..hierarchy().path[0].clone()
            }],
        };
        assert_eq!(
            member_status_event(&parallel, &tiers, MemberLifecycle::End).is_ok(),
            ok,
            "parallel {total}"
        );
    }
    let mut map = member();
    map.kind = "map";
    for (total, ok) in [(64, true), (65, false)] {
        map.total = total;
        map.ordinal = total;
        let tiers = MemberHierarchy {
            path: vec![AgentPathTier {
                sibling_ordinal: Some(total),
                ..hierarchy().path[0].clone()
            }],
        };
        assert_eq!(
            member_status_event(&map, &tiers, MemberLifecycle::End).is_ok(),
            ok,
            "map {total}"
        );
    }
}

#[test]
fn agent_path_tiers_limit_and_limit_plus_one() {
    let tier = |name: &str, ordinal: Option<usize>| AgentPathTier {
        call_id: format!("call_{name}"),
        name: name.to_owned(),
        sibling_ordinal: ordinal,
    };
    let six = MemberHierarchy {
        path: vec![
            tier("Owner", None),
            tier("Sub1", None),
            tier("Sub2", None),
            tier("Sub3", None),
            tier("Sub4", None),
            AgentPathTier {
                call_id: member_call_id("member-1"),
                name: "Member".to_owned(),
                sibling_ordinal: Some(1),
            },
        ],
    };
    assert!(member_status_event(&member(), &six, MemberLifecycle::End).is_ok());
    let seven = MemberHierarchy {
        path: vec![
            tier("Owner", None),
            tier("Sub1", None),
            tier("Sub2", None),
            tier("Sub3", None),
            tier("Sub4", None),
            tier("Deeper", None),
            AgentPathTier {
                call_id: member_call_id("member-1"),
                name: "Member".to_owned(),
                sibling_ordinal: Some(1),
            },
        ],
    };
    assert!(member_status_event(&member(), &seven, MemberLifecycle::End).is_err());
}

#[test]
fn the_member_status_frame_matches_the_contract_fixture() {
    let event = member_status_event(
        &member(),
        &hierarchy(),
        MemberLifecycle::Paused { open_interrupts: 1 },
    )
    .expect("frame");
    assert_eq!(event.r#type, "agent_fanout_member");
    let metadata: Value = serde_json::from_slice(&event.response_metadata).expect("metadata");
    assert_eq!(
        serde_json::to_vec(&metadata["fanout_member_status_v1"]).expect("json"),
        fixture("fanout-member-status-v1.json")
    );
    assert!(
        member_status_event(
            &member(),
            &hierarchy(),
            MemberLifecycle::Paused { open_interrupts: 0 }
        )
        .is_err()
    );
}

#[test]
fn member_call_ids_match_the_contract_vectors() {
    let vectors = fixture_json("fanout-interrupt-key-vectors-v1.json");
    let calls = vectors["member_call_ids"].as_array().expect("vectors");
    assert_ne!(calls.as_slice(), &[] as &[Value]);
    for vector in calls {
        assert_eq!(
            member_call_id(vector["child_thread"].as_str().expect("thread")),
            vector["call_id"].as_str().expect("call id")
        );
    }
}

#[test]
fn the_activation_label_is_sixteen_hex_and_stable() {
    let label = activation_label(b"private-activation");
    assert_eq!(label.len(), 16);
    assert!(label.bytes().all(|byte| byte.is_ascii_hexdigit()));
    assert_eq!(label, activation_label(b"private-activation"));
    assert_ne!(label, activation_label(b"another-activation"));
}

fn progress_scope(kind: &'static str, total: usize) -> ProgressScope {
    ProgressScope {
        activation: "9f2c4e1a7b3d5f60".to_owned(),
        kind,
        node: "research".to_owned(),
        total,
    }
}

fn call(ordinal: usize) -> String {
    format!("fo1_{}", format!("{ordinal:02x}").repeat(32))
}

fn progress_body(event: &NodeEventV1) -> Value {
    let metadata: Value = serde_json::from_slice(&event.response_metadata).expect("metadata");
    metadata["fanout_progress_v1"].clone()
}

#[test]
fn the_progress_frame_matches_the_contract_fixture() {
    let expected = fixture_json("fanout-progress-v1.json");
    let deltas = expected["members"]
        .as_array()
        .expect("members")
        .iter()
        .map(|member| {
            (
                usize::try_from(member["ordinal"].as_u64().expect("ordinal")).expect("usize"),
                member["call_id"].as_str().expect("call").to_owned(),
                member["text"].as_str().expect("text").to_owned(),
            )
        })
        .collect::<Vec<_>>();
    let events = progress_events(&progress_scope("parallel", 3), &deltas).expect("frames");
    assert_eq!(events.len(), 1);
    assert_eq!(events[0].r#type, "agent_fanout_progress");
    assert_eq!(
        serde_json::to_vec(&progress_body(&events[0])).expect("json"),
        fixture("fanout-progress-v1.json")
    );
}

#[test]
fn a_64_kib_flush_splits_into_at_most_eight_lossless_frames() {
    // 8 members x 8 KiB of mixed-width text.
    let deltas = (1..=8)
        .map(|ordinal| (ordinal, call(ordinal), "aé€".repeat(1363)))
        .collect::<Vec<_>>();
    let events = progress_events(&progress_scope("parallel", 8), &deltas).expect("frames");
    assert!(events.len() <= 8, "{} frames", events.len());
    let mut rebuilt = vec![String::new(); 9];
    for event in &events {
        let body = progress_body(event);
        let members = body["members"].as_array().expect("members");
        let mut bytes = 0;
        let mut previous = 0;
        for member in members {
            let ordinal = usize::try_from(member["ordinal"].as_u64().expect("o")).expect("usize");
            assert!(ordinal > previous, "ascending within a frame");
            previous = ordinal;
            let text = member["text"].as_str().expect("text");
            assert_ne!(text, "");
            bytes += text.len();
            rebuilt[ordinal].push_str(text);
        }
        assert!(bytes <= MAX_PROGRESS_TEXT_BYTES);
    }
    for (ordinal, _, text) in &deltas {
        assert_eq!(&rebuilt[*ordinal], text, "member {ordinal} is lossless");
    }
}

#[test]
fn progress_members_limit_and_limit_plus_one() {
    let deltas = |count: usize| {
        (1..=count)
            .map(|ordinal| (ordinal, call(ordinal), "x".to_owned()))
            .collect::<Vec<_>>()
    };
    assert_eq!(
        progress_events(&progress_scope("map", 64), &deltas(64))
            .expect("64")
            .len(),
        1
    );
    assert!(progress_events(&progress_scope("map", 65), &deltas(65)).is_err());
    assert!(progress_events(&progress_scope("parallel", 17), &deltas(17)).is_err());
    let mut unordered = deltas(3);
    unordered.swap(0, 1);
    assert!(progress_events(&progress_scope("map", 3), &unordered).is_err());
}

#[test]
fn fanout_summary_tracker_counts_transitions_and_preserves_total() {
    let tracker = FanoutSummaryTracker::new(
        FanoutSummarySpec {
            activation: "9f2c4e1a7b3d5f60".to_owned(),
            kind: "map",
            node: "map_items".to_owned(),
            worker: Some("worker_node".to_owned()),
            worker_kind: Some("llm"),
            join: Some("append"),
            destination: Some("results".to_owned()),
            on_error: Some("continue"),
            max_concurrency: Some(4),
        },
        vec![
            FanoutMemberCountState::Completed,
            FanoutMemberCountState::Remaining,
            FanoutMemberCountState::Remaining,
        ],
    );
    let running = tracker
        .transition(1, MemberLifecycle::Start { open_interrupts: 0 })
        .expect("start summary");
    assert_eq!(running.total, 3);
    assert_eq!(running.completed, 1);
    assert_eq!(running.running, 1);
    assert_eq!(running.remaining, 1);
    assert_eq!(running.join, Some("append"));
    assert_eq!(running.destination.as_deref(), Some("results"));
    assert_eq!(running.max_concurrency, Some(4));

    let failed = tracker
        .transition(1, MemberLifecycle::Failed)
        .expect("failed summary");
    assert_eq!(failed.failed, 1);
    assert_eq!(failed.running, 0);
    assert_eq!(failed.remaining, 1);
    assert_eq!(
        failed.completed
            + failed.running
            + failed.remaining
            + failed.paused
            + failed.failed
            + failed.cancelled,
        failed.total
    );

    let mut enriched_member = member();
    enriched_member.destination = Some("results".to_owned());
    enriched_member.join = Some("append");
    enriched_member.max_concurrency = Some(4);
    let node_event = member_status_event_with_summary(
        &enriched_member,
        &hierarchy(),
        MemberLifecycle::Failed,
        Some(&failed),
    )
    .expect("member frame with summary");
    let metadata: serde_json::Value =
        serde_json::from_slice(&node_event.response_metadata).expect("metadata json");
    assert_eq!(metadata["fanout_v1"]["join"], "append");
    assert_eq!(metadata["fanout_v1"]["destination"], "results");
    assert_eq!(metadata["fanout_v1"]["max_concurrency"], 4);
    assert_eq!(metadata["fanout_summary_v1"]["failed"], 1);
}

#[test]
fn check_hierarchy_enforces_ordered_unique_fo1_tiers_and_leaf_ordinal_coherence() {
    let outer = member_call_id("p1:outer-thread");
    let inner = member_call_id("m1:inner-thread");
    let member = FanoutMemberV1 {
        activation: "0123456789abcdef".to_owned(),
        destination: None,
        join: None,
        kind: "map",
        max_concurrency: None,
        member: "b0".to_owned(),
        node: "inner_map".to_owned(),
        ordinal: 2,
        total: 4,
    };

    // Valid nested 2-fo1_ hierarchy: outer ordinal 1, leaf ordinal 2 matching member.ordinal.
    let valid = MemberHierarchy {
        path: vec![
            AgentPathTier {
                call_id: outer.clone(),
                name: "outer_branch".to_owned(),
                sibling_ordinal: Some(1),
            },
            AgentPathTier {
                call_id: inner.clone(),
                name: "inner_worker".to_owned(),
                sibling_ordinal: Some(2),
            },
        ],
    };
    check_hierarchy(&valid, Some(&member)).expect("ordered unique multi-fo1 accepted");

    // Outer matches member.ordinal (2) but leaf does not (3) -> refused.
    let wrong_leaf = MemberHierarchy {
        path: vec![
            AgentPathTier {
                call_id: outer.clone(),
                name: "outer_branch".to_owned(),
                sibling_ordinal: Some(2),
            },
            AgentPathTier {
                call_id: inner.clone(),
                name: "inner_worker".to_owned(),
                sibling_ordinal: Some(3),
            },
        ],
    };
    assert!(check_hierarchy(&wrong_leaf, Some(&member)).is_err());

    // Duplicate fo1_ call_id -> refused.
    let duplicate = MemberHierarchy {
        path: vec![
            AgentPathTier {
                call_id: outer.clone(),
                name: "outer_branch".to_owned(),
                sibling_ordinal: Some(1),
            },
            AgentPathTier {
                call_id: outer.clone(),
                name: "dup".to_owned(),
                sibling_ordinal: Some(2),
            },
        ],
    };
    assert!(check_hierarchy(&duplicate, Some(&member)).is_err());

    // Malformed fo1_ digest -> refused.
    let malformed = MemberHierarchy {
        path: vec![AgentPathTier {
            call_id: "fo1_nothex".to_owned(),
            name: "bad".to_owned(),
            sibling_ordinal: Some(2),
        }],
    };
    assert!(check_hierarchy(&malformed, Some(&member)).is_err());

    // All-zero fo1_ digest -> refused.
    let all_zero = MemberHierarchy {
        path: vec![AgentPathTier {
            call_id: format!("fo1_{}", "0".repeat(64)),
            name: "zero".to_owned(),
            sibling_ordinal: Some(2),
        }],
    };
    assert!(check_hierarchy(&all_zero, Some(&member)).is_err());

    // Coordinator card (member == None) with any fo1_ tier -> refused.
    let coord = MemberHierarchy {
        path: vec![AgentPathTier {
            call_id: inner,
            name: "inner".to_owned(),
            sibling_ordinal: Some(2),
        }],
    };
    assert!(check_hierarchy(&coord, None).is_err());
    assert!(check_hierarchy(&MemberHierarchy { path: Vec::new() }, None).is_ok());

    // Missing fo1_ tier on member card -> refused.
    let non_fo1 = MemberHierarchy {
        path: vec![AgentPathTier {
            call_id: "pipeline-v2:call-1".to_owned(),
            name: "agent".to_owned(),
            sibling_ordinal: Some(2),
        }],
    };
    assert!(check_hierarchy(&non_fo1, Some(&member)).is_err());
}
