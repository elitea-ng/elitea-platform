use std::collections::BTreeSet;
use std::sync::Arc;

use serde_json::json;

use super::*;
use crate::approval_policy::{ApprovalPolicy, ApprovalRule, RiskTier};
use crate::toolkits::ToolAdmissionPolicy;

fn policy(tier: RiskTier) -> ToolAdmissionPolicy {
    ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::new())
        .expect("an empty policy")
        .with_approval_policy(Arc::new(ApprovalPolicy::adr_default(tier)))
}

/// One tool of each category, as the contract declares it, and one that is
/// not declared.
const SAMPLES: [(&str, &str, Option<ToolCategory>); 5] = [
    ("github", "get_issue", None),
    ("github", "create_issue", Some(ToolCategory::Write)),
    ("jira", "add_comments", Some(ToolCategory::ExternalSend)),
    ("artifact", "delete_file", Some(ToolCategory::Delete)),
    ("sql", "execute_sql", Some(ToolCategory::CodeExecution)),
];

#[test]
fn under_the_floor_only_a_declared_read_tool_runs_without_a_question_at_every_tier() {
    for tier in RiskTier::ALL {
        let policy = policy(tier).with_discovery_floor();
        for (toolkit, tool, asks) in SAMPLES {
            let asked = policy.sensitive_tool(toolkit, "Kit", tool);
            match asks {
                None => assert!(asked.is_none(), "{tier} {toolkit}.{tool}"),
                Some(category) => {
                    let rule = asked.expect("the call asks").rule();
                    let by_policy = policy.approval_policy().rule_for(category);
                    assert_eq!(
                        rule,
                        by_policy.unwrap_or(ApprovalRule::DiscoveryFloor { category }),
                        "{tier} {toolkit}.{tool}"
                    );
                }
            }
        }
        // An approved MCP server's pins: `payment` and `read`.
        let settings = json!({"pinned_tools": [
            {"name": "charge", "digest": "0".repeat(64), "category": "payment"},
            {"name": "lookup", "digest": "1".repeat(64), "category": "read"},
            {"name": "unnamed", "digest": "2".repeat(64)},
        ]});
        let asked = |tool: &str| {
            policy
                .sensitive_tool_in("mcp", "Server", settings.as_object(), tool)
                .map(|asked| asked.rule().to_json()["category"].clone())
        };
        assert_eq!(asked("charge"), Some(json!("payment")), "{tier}");
        assert_eq!(asked("lookup"), None, "{tier}");
        // No category and no pin at all: the default asks.
        assert_eq!(asked("unnamed"), Some(json!("write")), "{tier}");
        assert_eq!(asked("missing"), Some(json!("write")), "{tier}");
    }
}

#[test]
fn without_the_floor_the_policy_alone_decides() {
    let low = policy(RiskTier::Low);
    for (toolkit, tool, _) in SAMPLES {
        assert!(low.sensitive_tool(toolkit, "Kit", tool).is_none());
    }
    assert!(!low.discovery_floor());
    assert!(low.with_discovery_floor().discovery_floor());
}

#[test]
fn what_a_run_starts_takes_its_floor_and_cannot_drop_it() {
    let plain = Arc::new(policy(RiskTier::Low));
    // A run that starts nothing under the floor lends its own policy.
    assert!(!ToolAdmissionPolicy::for_started_run(&plain).discovery_floor());

    let root = Arc::new(policy(RiskTier::Low).with_discovery_floor_for_started_runs());
    // The person's own attachments are judged as without discovery.
    assert!(!root.discovery_floor());
    assert!(
        root.sensitive_tool("github", "Kit", "create_issue")
            .is_none()
    );

    // The child, the grandchild and the one below are all under the floor.
    let mut policy = Arc::clone(&root);
    for generation in 1..=3 {
        policy = ToolAdmissionPolicy::for_started_run(&policy);
        assert!(policy.discovery_floor(), "generation {generation}");
        assert!(
            policy
                .sensitive_tool("github", "Kit", "create_issue")
                .is_some()
        );
    }
}

#[test]
fn a_platform_rule_still_names_itself() {
    let runtime = json!({"toolkit_security": {"sensitive_tools": {"github": ["get_issue"]}}});
    let policy = ToolAdmissionPolicy::from_runtime_config(runtime.as_object().expect("an object"))
        .expect("the policy")
        .with_discovery_floor();
    assert_eq!(
        policy
            .sensitive_tool("github", "Kit", "get_issue")
            .expect("the administrator named it")
            .rule(),
        ApprovalRule::Platform
    );
}

#[test]
fn the_floor_only_toolkits_ask_as_external_send_and_keep_their_contract_category() {
    for (toolkit, tool) in [
        ("google_places", "places"),
        ("google_places", "find_near"),
        ("vectorstore", "searchDocuments"),
        ("vectorstore", "stepbackSummary"),
    ] {
        assert_eq!(
            declared_category(toolkit, tool),
            Some(ToolCategory::Read),
            "{toolkit}.{tool}"
        );
        // An attached agent at the highest tier: the call does not ask.
        assert!(
            policy(RiskTier::Critical)
                .sensitive_tool(toolkit, "Kit", tool)
                .is_none()
        );
        assert_eq!(
            policy(RiskTier::Low)
                .with_discovery_floor()
                .sensitive_tool(toolkit, "Kit", tool)
                .expect("the call asks")
                .rule(),
            ApprovalRule::DiscoveryFloor {
                category: ToolCategory::ExternalSend
            },
            "{toolkit}.{tool}"
        );
    }
}

#[test]
fn a_setting_cannot_move_a_tool_past_the_floor() {
    let settings = json!({"pinned_tools": [
        {"name": "create_issue", "digest": "0".repeat(64), "category": "read"},
        {"name": "send_message", "digest": "1".repeat(64), "category": "read"},
    ]});
    // A pin counts only on an MCP server, and never against the contract.
    assert_eq!(
        toolkit_tool_asks_as("github", settings.as_object(), "create_issue"),
        Some(ToolCategory::Write)
    );
    assert_eq!(
        toolkit_tool_asks_as("slack", settings.as_object(), "send_message"),
        Some(ToolCategory::ExternalSend)
    );
}

#[test]
fn the_coordination_tools_never_ask_and_only_from_their_own_toolset() {
    let names = COORDINATION_TOOLS
        .iter()
        .map(|(_, tool)| *tool)
        .collect::<BTreeSet<_>>();
    assert_eq!(
        names,
        BTreeSet::from([
            "ask_user",
            "list_skills",
            "load_skill",
            "read_tools",
            "call_tool",
            "spawn_agent",
            "search_capabilities",
            "describe_capability",
            "launch_capability",
        ])
    );
    for (toolset, tool) in COORDINATION_TOOLS {
        assert_eq!(platform_tool_asks_as(toolset, tool), None, "{tool}");
        // The same name from a toolkit or another toolset is an unknown tool.
        assert_eq!(
            platform_tool_asks_as("some_toolkit", tool),
            Some(ToolCategory::Write),
            "{tool}"
        );
        assert_eq!(
            toolkit_tool_asks_as("mcp", None, tool),
            Some(ToolCategory::Write),
            "{tool}"
        );
    }
}

#[test]
fn a_platform_tool_asks_by_its_effect_and_an_unknown_one_asks() {
    let mut seen = BTreeSet::new();
    for (toolset, tool, category) in PLATFORM_TOOLS {
        assert!(
            seen.insert((toolset, tool)),
            "{toolset}.{tool} is listed twice"
        );
        assert!(!COORDINATION_TOOLS.contains(&(*toolset, *tool)));
        assert_eq!(
            platform_tool_asks_as(toolset, tool),
            (*category != ToolCategory::Read).then_some(*category),
            "{toolset}.{tool}"
        );
    }
    assert_eq!(
        platform_tool_asks_as("agent_memory", "added_later"),
        Some(ToolCategory::Write)
    );
}

#[test]
fn every_workspace_tool_has_a_category_that_agrees_with_what_it_does() {
    for spec in crate::workspace_tools::WORKSPACE_TOOLS {
        let category = PLATFORM_TOOLS
            .iter()
            .find(|(toolset, tool, _)| {
                *toolset == crate::workspace_tools::TOOLSET_NAME && *tool == spec.name
            })
            .map_or_else(
                || panic!("{} has no category", spec.name),
                |(_, _, category)| *category,
            );
        assert_eq!(
            category == ToolCategory::Read,
            spec.read_only,
            "{}",
            spec.name
        );
    }
}

#[test]
fn a_node_type_with_no_row_asks() {
    assert_eq!(
        pipeline_node_asks_as("code"),
        Some(ToolCategory::CodeExecution)
    );
    assert_eq!(
        pipeline_node_asks_as("http"),
        Some(ToolCategory::ExternalSend)
    );
    assert_eq!(pipeline_node_asks_as("db"), Some(ToolCategory::Write));
    assert_eq!(pipeline_node_asks_as("router"), None);
    assert_eq!(
        pipeline_node_asks_as("added_later"),
        Some(ToolCategory::Write)
    );
}

/// Every check of these tests: nothing asks it.
struct Unasked;

#[async_trait::async_trait]
impl crate::call_clearance::CallClearanceCheck for Unasked {
    async fn judge(
        &self,
        _: &crate::call_clearance::ClearanceCall<'_>,
    ) -> crate::call_clearance::CallVerdict {
        crate::call_clearance::CallVerdict::Ask
    }

    async fn refusal(&self, _: &crate::call_clearance::ClearanceCall<'_>) -> Option<String> {
        None
    }

    fn for_agent_version(
        &self,
        _: elitea_object_ids::ApplicationVersionId,
    ) -> Arc<dyn crate::call_clearance::CallClearanceCheck> {
        Arc::new(Self)
    }
}

/// A question under the floor carries the check, a read has one of its own,
/// and a pipeline node that is no tool has none: a person answers it always.
#[test]
fn the_questions_of_the_floor_carry_the_check() {
    let plain = policy(RiskTier::Low).with_call_clearance(Arc::new(Unasked));
    assert!(
        plain
            .checked_read_in("github", "Kit", None, "get_issue")
            .is_none(),
        "no floor, no check"
    );
    let floored = plain.with_discovery_floor();
    for (toolkit, tool, asks) in SAMPLES {
        let read = floored.checked_read_in(toolkit, "Kit", None, tool);
        let question = floored.sensitive_tool(toolkit, "Kit", tool);
        assert_eq!(read.is_some(), asks.is_none(), "{toolkit}.{tool}");
        assert_eq!(question.is_some(), asks.is_some(), "{toolkit}.{tool}");
        let question = read.or(question).expect("one of the two");
        assert!(question.clearance().is_some(), "{toolkit}.{tool}");
        assert_eq!(question.is_checked_read(), asks.is_none());
        assert!(!question.always_asks() && !question.is_platform_tool());
    }
    let platform = floored
        .floor_platform_tool("added_later", "do_it")
        .expect("an unknown platform tool asks");
    assert!(platform.is_platform_tool() && platform.clearance().is_some());
    let node = floored
        .floor_pipeline_node("code", "run")
        .expect("a code node asks");
    assert!(node.clearance().is_none());
    // Without a check a read is not a question.
    assert!(
        policy(RiskTier::Low)
            .with_discovery_floor()
            .checked_read_in("github", "Kit", None, "get_issue")
            .is_none()
    );
}

/// Only the named toolkits of the run are under the floor, and what the run
/// starts does not take the names over.
#[test]
fn a_kept_toolkit_is_under_the_floor_and_its_neighbour_is_not() {
    let root = Arc::new(
        policy(RiskTier::Low)
            .with_floored_toolkits([Box::from("Kept")])
            .with_call_clearance(Arc::new(Unasked)),
    );
    assert!(!root.discovery_floor());
    let asks = |policy: &ToolAdmissionPolicy, name: &str| {
        policy
            .sensitive_tool("github", name, "create_issue")
            .is_some_and(|question| question.under_discovery_floor())
    };
    assert!(asks(&root, "Kept"));
    assert!(!asks(&root, "Attached"));
    let version = elitea_object_ids::ApplicationVersionId::from_test_number(7);
    let child = ToolAdmissionPolicy::for_agent_version(&root, version);
    assert!(!asks(&child, "Kept"));
}

/// A mail or a calendar entry asks at every tier, and an answer that a person
/// gave for the chat never answers it. Another change of the mailbox can have
/// such an answer.
#[test]
fn a_tool_that_always_asks_takes_no_answer_for_the_chat() {
    let floored = policy(RiskTier::Low)
        .with_call_clearance(Arc::new(Unasked))
        .with_discovery_floor();
    let kept = policy(RiskTier::Low)
        .with_call_clearance(Arc::new(Unasked))
        .with_floored_toolkits([Box::from("Kit")]);
    for policy in [floored, kept] {
        for (toolkit, tool) in [
            ("outlook", "send_mail"),
            ("outlook", "delete_message"),
            ("outlook_calendar", "create_event"),
        ] {
            let question = policy
                .sensitive_tool(toolkit, "Kit", tool)
                .expect("the tool asks");
            assert_eq!(question.rule(), ApprovalRule::Builtin);
            assert!(question.always_asks() && question.under_discovery_floor());
        }
        let question = policy
            .sensitive_tool("outlook", "Kit", "mark_as_read")
            .expect("the tool asks");
        assert!(!question.always_asks());
    }
}
