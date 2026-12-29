use std::collections::BTreeMap;

use serde_json::{Map, Value, json};

use super::policy::{ToolAdmissionDecision, ToolAdmissionPolicy, ToolAdmissionPolicyErrorCode};
use super::snapshot::FrozenToolSnapshot;
use crate::request::{
    AgentExecutionKind, AgentExecutionPayload, AgentExecutionRequest, AgentInputBinding,
    NextInputSuggestionPolicy, UserInput,
};

fn policy(blocked_toolkits: &[&str], blocked_tools: &[(&str, &[&str])]) -> ToolAdmissionPolicy {
    let blocked_toolkits = blocked_toolkits
        .iter()
        .map(ToString::to_string)
        .collect::<Vec<_>>();
    let blocked_tools = blocked_tools
        .iter()
        .map(|(toolkit, tools)| {
            (
                (*toolkit).to_owned(),
                tools.iter().map(ToString::to_string).collect::<Vec<_>>(),
            )
        })
        .collect::<BTreeMap<_, _>>();
    ToolAdmissionPolicy::new(&blocked_toolkits, &blocked_tools).expect("policy")
}

#[test]
fn toolkit_and_tool_matching_preserve_the_sdk_canonical_contract() {
    let policy = policy(
        &["Data_Analysis"],
        &[("GitHub", &["Create-File", "Delete_Repo"])],
    );

    for toolkit in [
        "data_analysis",
        "data-analysis",
        "DataAnalysis",
        "Data Analysis",
    ] {
        assert_eq!(
            policy.toolkit_decision(toolkit),
            ToolAdmissionDecision::BlockedToolkit
        );
    }
    for tool in [
        "create_file",
        "CreateFile",
        "create-file",
        "Create File",
        "github___CreateFile",
        "github:create-file",
    ] {
        assert_eq!(
            policy.tool_decision("github", tool),
            ToolAdmissionDecision::BlockedTool
        );
    }
    assert_eq!(
        policy.tool_decision("github", "get_issue"),
        ToolAdmissionDecision::Allowed
    );
    assert_eq!(
        policy.tool_decision("artifacts", "CreateFile"),
        ToolAdmissionDecision::Allowed
    );
}

#[test]
fn separator_only_and_duplicate_entries_do_not_create_ambiguous_membership() {
    let policy = policy(
        &["---", "  ", "shell", "S-H-E-L-L"],
        &[
            ("***", &["create_file"]),
            ("*", &["create_file"]),
            ("github", &["---", "delete_repo"]),
        ],
    );

    assert_eq!(policy.toolkit_decision(""), ToolAdmissionDecision::Allowed);
    assert_eq!(
        policy.toolkit_decision("shell"),
        ToolAdmissionDecision::BlockedToolkit
    );
    assert_eq!(
        policy.tool_decision("github", "delete-repo"),
        ToolAdmissionDecision::BlockedTool
    );
    assert_eq!(
        policy.tool_decision("github", "---"),
        ToolAdmissionDecision::Allowed
    );
    assert_eq!(
        policy.tool_decision("filesystem", "create_file"),
        ToolAdmissionDecision::Allowed,
        "the current blocked-tool policy has no global wildcard"
    );
}

#[test]
fn whole_toolkit_policy_filters_the_frozen_snapshot_before_materialization() {
    let request = request(vec![
        configured_tool(19, "sharepoint", "team_docs"),
        configured_tool(20, "github", "source"),
    ]);
    let snapshot = FrozenToolSnapshot::from_request(&request).expect("snapshot");
    let admitted = snapshot.apply_policy(&policy(&["Share Point"], &[]));
    let references = admitted.iter().collect::<Vec<_>>();

    assert_eq!(admitted.len(), 1);
    assert_eq!(references[0].tool_type(), "github");
}

#[test]
fn configuration_growth_is_bounded_and_diagnostics_are_data_free() {
    let oversized_identifier = format!("secret-{}", "x".repeat(1_024));
    let error = ToolAdmissionPolicy::new(
        std::slice::from_ref(&oversized_identifier),
        &BTreeMap::new(),
    )
    .err()
    .expect("oversized policy must fail");

    assert_eq!(
        error.code(),
        ToolAdmissionPolicyErrorCode::ResourceExhausted
    );
    let diagnostics = format!("{error:?} {error}");
    assert!(!diagnostics.contains(&oversized_identifier));

    let too_many = (0..16_385)
        .map(|index| format!("toolkit-{index}"))
        .collect::<Vec<_>>();
    assert_eq!(
        ToolAdmissionPolicy::new(&too_many, &BTreeMap::new())
            .err()
            .expect("policy entry count must be bounded")
            .code(),
        ToolAdmissionPolicyErrorCode::ResourceExhausted
    );
}

#[test]
fn runtime_admin_dictionary_drives_blocked_and_sensitive_membership() {
    let runtime = json!({
        "toolkit_security": {
            "blocked_toolkits": ["Shell"],
            "blocked_tools": {"GitHub": ["delete-file"]},
            "sensitive_tools": {
                "GitHub": ["create_file"],
                "release automation": ["publish-release"],
                "*": ["read_secret"]
            },
            "sensitive_action_company_name": "Example Corp",
            "sensitive_action_message_template":
                "{company_name} must approve {toolkit_name}.{tool_name}."
        }
    });
    let policy = ToolAdmissionPolicy::from_runtime_config(
        runtime.as_object().expect("runtime configuration object"),
    )
    .expect("runtime toolkit security dictionary");

    assert_eq!(
        policy.toolkit_decision("s-h-e-l-l"),
        ToolAdmissionDecision::BlockedToolkit
    );
    assert_eq!(
        policy.tool_decision("github", "github___DeleteFile"),
        ToolAdmissionDecision::BlockedTool
    );
    let by_type = policy
        .sensitive_tool("github", "Source Control", "github:create-file")
        .expect("toolkit type match");
    assert_eq!(by_type.action_name(), "Source Control.github:create-file");
    assert_eq!(
        by_type.policy_message(),
        "Example Corp must approve Source Control.github:create-file."
    );
    assert!(
        policy
            .sensitive_tool("custom", "Release-Automation", "publish_release")
            .is_some(),
        "toolkit display/name aliases are independent policy identifiers"
    );
    assert!(
        policy
            .sensitive_tool("anything", "instance", "vendor___read-secret")
            .is_some(),
        "the sensitive dictionary alone supports the SDK wildcard"
    );
    assert!(
        policy
            .sensitive_tool("github", "Source Control", "get_issue")
            .is_none()
    );
}

#[test]
fn malformed_runtime_security_dictionary_fails_without_echoing_values() {
    let secret = "should-not-appear";
    for runtime in [
        json!({"toolkit_security": []}),
        json!({"toolkit_security": {"blocked_toolkits": [secret, 7]}}),
        json!({"toolkit_security": {"blocked_tools": {"github": secret}}}),
        json!({"toolkit_security": {"sensitive_tools": []}}),
        json!({"toolkit_security": {"sensitive_action_company_name": 7}}),
        json!({"toolkit_security": {"sensitve_tools": {"github": [secret]}}}),
    ] {
        let error = ToolAdmissionPolicy::from_runtime_config(
            runtime.as_object().expect("runtime configuration object"),
        )
        .err()
        .expect("malformed runtime policy must fail");
        assert_eq!(
            error.code(),
            ToolAdmissionPolicyErrorCode::InvalidConfiguration
        );
        assert!(!format!("{error:?} {error}").contains(secret));
    }
}

fn configured_tool(id: u128, tool_type: &str, toolkit_name: &str) -> Value {
    json!({
        "id": elitea_object_ids::ToolkitId::from_test_number(id).to_string(),
        "type": tool_type,
        "toolkit_name": toolkit_name,
        "settings": {"selected_tools": ["read"]}
    })
}

fn request(tools: Vec<Value>) -> AgentExecutionRequest {
    AgentExecutionRequest {
        kind: AgentExecutionKind::Adhoc,
        binding: AgentInputBinding {
            input_bundle_id: "bundle-1".to_owned(),
            input_bundle_digest: [1; 32],
            request_entry_id: "request-1".to_owned(),
            request_immutable_version: "version-1".to_owned(),
            request_content_digest: [2; 32],
        },
        payload: AgentExecutionPayload {
            llm: Map::new(),
            chat_history: Vec::new(),
            user_input: UserInput::Text("question".to_owned()),
            thread_id: Some("thread-1".to_owned()),
            checkpoint_id: None,
            debug: false,
            tools,
            application: json!({"instructions": "answer carefully"})
                .as_object()
                .cloned()
                .expect("fixture object"),
            internal_tools: Vec::new(),
            steps_limit: None,
            mcp_tokens: Map::new(),
            ignored_mcp_servers: Vec::new(),
            user_declined_mcp_servers: Vec::new(),
            should_continue: false,
            hitl_resume: false,
            hitl_action: None,
            hitl_value: None,
            hitl_decisions: Vec::new(),
            execution_generation: Some("generation-1".to_owned()),
            is_regenerate: false,
            meta: Map::new(),
            conversation_id: Some("conversation-1".to_owned()),
            persona: "generic".to_owned(),
            context_settings: Map::new(),
            supports_vision: false,
            return_chat_history: false,
            invoked_skills: Vec::new(),
            applied_skills: Vec::new(),
            auto_approve_sensitive_actions: false,
            attached_skills: Vec::new(),
            input_attachments: Vec::new(),
            parallel_reconcile: None,
            parallel_terminal_errors: Vec::new(),
            exception_handling_enabled: None,
            debug_mode: None,
            next_input_suggestion: NextInputSuggestionPolicy::default(),
            toolkit_guardrails: None,
            truncated_content: None,
            project_context: None,
            model_context_limits: None,
            summary_model: None,
            platform_preamble: None,
            model_reasoning: None,
            chat_history_refs: Vec::new(),
            floor: None,
            tool_envelope: None,
            current_message_id: None,
            subagent_policy: None,
            context_view_history: None,
            context_view_binding: None,
            recalled_memory: Vec::new(),
            recalled_memory_tag: None,
            run_caps_carried: None,
            image_generation_model: None,
            keep_ready_toolkits: Vec::new(),
            keep_ready_modules: Vec::new(),
            run_clock: None,
        },
    }
}

#[test]
fn suspended_toolkit_types_use_the_blocked_toolkit_matching_and_win_over_it() {
    let runtime = json!({
        "toolkit_security": {
            "blocked_toolkits": ["Shell", "GitHub"],
            "suspended_toolkit_types": ["Git Hub", "", "---"]
        }
    });
    let policy =
        ToolAdmissionPolicy::from_runtime_config(runtime.as_object().expect("runtime object"))
            .expect("policy with suspended toolkit types");

    for toolkit in ["github", "GitHub", "git-hub", "Git_Hub"] {
        assert_eq!(
            policy.toolkit_decision(toolkit),
            ToolAdmissionDecision::SuspendedToolkit
        );
        assert_eq!(
            policy.tool_decision(toolkit, "read_issue"),
            ToolAdmissionDecision::SuspendedToolkit
        );
    }
    assert_eq!(
        policy.toolkit_decision("shell"),
        ToolAdmissionDecision::BlockedToolkit
    );
    assert_eq!(
        policy.toolkit_decision("jira"),
        ToolAdmissionDecision::Allowed
    );

    let malformed = json!({"toolkit_security": {"suspended_toolkit_types": "github"}});
    assert!(
        ToolAdmissionPolicy::from_runtime_config(malformed.as_object().expect("object")).is_err()
    );
}

// ADR-0041 decision 5: under the approval policy, a tool whose category the
// policy names for the run's tier is sensitive and the rule names the tier
// and the category; other tools are not; without a policy only the platform
// rule applies.
#[test]
fn the_approval_policy_makes_named_categories_sensitive() {
    use crate::approval_policy::{ApprovalPolicy, ApprovalRule, RiskTier};
    use crate::tool_category::ToolCategory;
    use std::sync::Arc;

    let without = policy(&[], &[]);
    assert!(
        without
            .sensitive_tool("slack", "chat", "send_message")
            .is_none()
    );

    let high = policy(&[], &[])
        .with_approval_policy(Arc::new(ApprovalPolicy::adr_default(RiskTier::High)));
    let sensitive = high
        .sensitive_tool("slack", "chat", "send_message")
        .expect("an external_send tool asks at high");
    assert_eq!(
        sensitive.rule(),
        ApprovalRule::Policy {
            tier: RiskTier::High,
            category: ToolCategory::ExternalSend
        }
    );
    assert_eq!(sensitive.action_name(), "chat.send_message");
    assert!(
        high.sensitive_tool("github", "repo", "delete_branch")
            .is_some()
    );
    assert!(
        high.sensitive_tool("github", "repo", "get_issue").is_none(),
        "read"
    );
    assert!(
        high.sensitive_tool("github", "repo", "create_issue")
            .is_none(),
        "write"
    );
    assert!(
        high.sensitive_tool("sql", "db", "execute_sql").is_none(),
        "code_execution"
    );

    let low =
        policy(&[], &[]).with_approval_policy(Arc::new(ApprovalPolicy::adr_default(RiskTier::Low)));
    assert!(
        low.sensitive_tool("slack", "chat", "send_message")
            .is_none()
    );

    // An administrator matrix that names write makes an undeclared tool ask.
    let strict = policy(&[], &[]).with_approval_policy(Arc::new(ApprovalPolicy::new(
        RiskTier::Medium,
        [ToolCategory::Write],
    )));
    assert!(
        strict
            .sensitive_tool("unknown_kit", "kit", "anything")
            .is_some()
    );
}

// The platform rule and the policy only add approvals; the platform rule is
// the one named when both apply, and an author-controlled setting cannot
// move a declared tool out of a category the policy names.
#[test]
fn an_author_setting_cannot_weaken_the_approval_policy() {
    use crate::approval_policy::{ApprovalPolicy, ApprovalRule, RiskTier};
    use crate::tool_category::ToolCategory;
    use std::sync::Arc;

    let runtime = json!({"toolkit_security": {"sensitive_tools": {"github": ["get_issue", "delete_branch"]}}});
    let policy = ToolAdmissionPolicy::from_runtime_config(runtime.as_object().expect("object"))
        .expect("policy")
        .with_approval_policy(Arc::new(ApprovalPolicy::adr_default(RiskTier::Critical)));
    // The platform rule keeps a read tool sensitive at any tier.
    assert_eq!(
        policy
            .sensitive_tool("github", "repo", "get_issue")
            .map(|tool| tool.rule()),
        Some(ApprovalRule::Platform)
    );
    assert_eq!(
        policy
            .sensitive_tool("github", "repo", "delete_branch")
            .map(|tool| tool.rule()),
        Some(ApprovalRule::Platform)
    );
    // A toolkit setting that claims a declared send tool is read changes nothing.
    let settings = json!({
        "pinned_tools": [{"name": "send_message", "digest": "0".repeat(64), "category": "read"}],
        "approval": "none",
    });
    assert_eq!(
        policy
            .sensitive_tool_in("slack", "chat", settings.as_object(), "send_message")
            .map(|tool| tool.rule()),
        Some(ApprovalRule::Policy {
            tier: RiskTier::Critical,
            category: ToolCategory::ExternalSend
        })
    );
    // An approved MCP server's pin gives an undeclared tool its category.
    let pins = json!({"pinned_tools": [{"name": "charge", "digest": "1".repeat(64), "category": "payment"}]});
    assert!(
        policy
            .sensitive_tool_in("mcp", "vendor", pins.as_object(), "charge")
            .is_some()
    );
    assert!(
        policy
            .sensitive_tool_in("mcp", "vendor", None, "charge")
            .is_none()
    );
}
