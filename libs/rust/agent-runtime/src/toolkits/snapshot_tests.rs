use elitea_object_ids::{ApplicationId, ApplicationVersionId, ProjectId, ToolkitId};
use serde_json::{Map, Value, json};

use super::snapshot::{
    FrozenToolKind, FrozenToolReference, FrozenToolSnapshot, FrozenToolSnapshotErrorCode,
};
use crate::request::{
    AgentExecutionKind, AgentExecutionPayload, AgentExecutionRequest, AgentInputBinding,
    NextInputSuggestionPolicy, UserInput,
};

fn request(kind: AgentExecutionKind, tools: Vec<Value>) -> AgentExecutionRequest {
    let application = match kind {
        AgentExecutionKind::Application => object(&json!({
            "id": 11,
            "version_id": 22,
            "variables": [],
            "version_details": {"tools": tools}
        })),
        AgentExecutionKind::Adhoc => object(&json!({"instructions": "answer carefully"})),
    };
    let top_level_tools = match kind {
        AgentExecutionKind::Application => Vec::new(),
        AgentExecutionKind::Adhoc => tools,
    };
    AgentExecutionRequest {
        kind,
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
            tools: top_level_tools,
            application,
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

fn object(value: &Value) -> Map<String, Value> {
    value.as_object().cloned().expect("fixture object")
}

fn configured_tool(id: u128, tool_type: &str, toolkit_name: &str) -> Value {
    json!({
        "id": ToolkitId::from_test_number(id).to_string(),
        "type": tool_type,
        "name": toolkit_name,
        "description": "Current toolkit",
        "author_id": "00000000-0000-0000-0000-000000000011",
        "settings": {
            "selected_tools": ["search", "read"],
            "credential": {
                "__elitea_configuration_ref__": true,
                "configuration_project_id": "00000000-0000-0000-0000-000000000007",
                "configuration_type": tool_type,
                "configuration_uuid": "configuration-1",
                "token": "{{secret.RUNTIME_TOKEN}}"
            }
        },
        "meta": {"current": true},
        "is_pinned": false,
        "toolkit_name": toolkit_name
    })
}

#[test]
fn main_application_snapshot_classifies_generic_mcp_and_stored_application_references() {
    let tools = vec![
        configured_tool(19, "sharepoint", "team_docs"),
        json!({
            "id": "00000000-0000-0000-0000-000000000052",
            "type": "mcp",
            "name": "documentation-mcp",
            "description": "Saved external MCP server",
            "author_id": "00000000-0000-0000-0000-000000000011",
            "settings": {
                "url": "https://mcp.example.invalid/events",
                "selected_tools": ["search_docs"]
            },
            "meta": {"mcp": true},
            "is_pinned": false,
            "toolkit_name": "documentation-mcp"
        }),
        json!({
            "id": "00000000-0000-0000-0000-000000000044",
            "type": "application",
            "name": "nested-agent",
            "description": null,
            "author_id": "00000000-0000-0000-0000-000000000011",
            "settings": {"application_id": "00000000-0000-0000-0000-000000000003", "application_version_id": "00000000-0000-0000-0000-000000000004"},
            "meta": {},
            "created_at": "2026-08-07T10:00:00Z",
            "toolkit_name": "nested-agent",
            "author": null,
            "agent_type": "agent",
            "online": null,
            "icon_meta": null,
            "variables": [],
            "is_pinned": false,
            "indexes_count": null
        }),
    ];

    let request = request(AgentExecutionKind::Application, tools);
    let snapshot = FrozenToolSnapshot::from_request(&request).expect("frozen tool snapshot");
    let references = snapshot.iter().collect::<Vec<_>>();

    assert_eq!(snapshot.len(), 3);
    assert_eq!(references[0].kind(), FrozenToolKind::Configured);
    assert_eq!(
        references[0].tool_id(),
        Some(ToolkitId::from_test_number(19))
    );
    assert_eq!(references[0].tool_type(), "sharepoint");
    assert_eq!(references[0].toolkit_name(), "team_docs");
    assert_eq!(references[1].kind(), FrozenToolKind::Mcp);
    assert_eq!(
        references[1].tool_id(),
        Some(ToolkitId::from_test_number(52))
    );
    assert_eq!(references[1].toolkit_name(), "documentation-mcp");
    assert_eq!(references[2].kind(), FrozenToolKind::Application);
    assert_eq!(
        references[2].tool_id(),
        Some(ToolkitId::from_test_number(44))
    );
    assert_eq!(
        references[2].application_identity(),
        Some((
            ApplicationId::from_test_number(3),
            ApplicationVersionId::from_test_number(4)
        ))
    );
}

/// A saved child link may carry the project that owns the linked agent as a
/// third settings key (#4690). It is optional, must be a project GUID, and
/// is the only key besides the two ids.
#[test]
fn a_stored_application_reference_takes_an_optional_project_key() {
    let link = |extra: Option<(&str, Value)>| {
        let mut settings = json!({
            "application_id": "00000000-0000-0000-0000-000000000003",
            "application_version_id": "00000000-0000-0000-0000-000000000004"
        });
        if let Some((key, value)) = extra {
            settings[key] = value;
        }
        json!({
            "id": "00000000-0000-0000-0000-000000000044",
            "type": "application",
            "name": "nested-agent",
            "description": null,
            "author_id": "00000000-0000-0000-0000-000000000011",
            "settings": settings,
            "meta": {},
            "created_at": "2026-08-07T10:00:00Z",
            "toolkit_name": "nested-agent",
            "agent_type": "agent",
            "variables": [],
            "is_pinned": false
        })
    };
    let project = ProjectId::from_test_number(7);
    let project_of = |tool: Value| {
        let request = request(AgentExecutionKind::Application, vec![tool]);
        let snapshot = FrozenToolSnapshot::from_request(&request).ok()?;
        let reference = snapshot.iter().next()?;
        Some(reference.application_project_id())
    };

    assert_eq!(project_of(link(None)), Some(None));
    assert_eq!(
        project_of(link(Some((
            "application_project_id",
            json!(project.to_string())
        )))),
        Some(Some(project))
    );
    for bad in [
        Some(("application_project_id", json!("7"))),
        Some(("application_project_id", Value::Null)),
        Some((
            "application_project_id",
            json!("00000000-0000-0000-0000-000000000000"),
        )),
        Some(("credential", json!("x"))),
    ] {
        assert_eq!(project_of(link(bad)), None);
    }
}

#[test]
fn main_adhoc_snapshot_preserves_identity_only_application_reference() {
    let child = json!({
        "type": "application",
        "name": "release-notes",
        "description": "Read-only child agent",
        "author_id": "00000000-0000-0000-0000-000000000011",
        "participant_id": "00000000-0000-0000-0000-000000000029",
        "project_id": ProjectId::from_test_number(7).to_string(),
        "settings": {
            "variables": [],
            "application_id": "00000000-0000-0000-0000-000000000003",
            "selected_tools": [],
            "application_version_id": "00000000-0000-0000-0000-000000000004"
        },
        "id": null,
        "toolkit_name": "release-notes",
        "agent_type": "openai",
        "created_at": "2026-08-04T10:00:00Z"
    });
    let request = request(AgentExecutionKind::Adhoc, vec![child]);

    let snapshot = FrozenToolSnapshot::from_request(&request).expect("ad-hoc tool snapshot");
    let reference = snapshot.iter().next().expect("application reference");

    assert_eq!(reference.kind(), FrozenToolKind::Application);
    assert_eq!(reference.tool_id(), None);
    assert_eq!(reference.toolkit_name(), "release-notes");
    assert_eq!(
        reference.application_identity(),
        Some((
            ApplicationId::from_test_number(3),
            ApplicationVersionId::from_test_number(4)
        ))
    );
}

/// The author of a saved agent row is the GUID of a user (#4677): an old number,
/// text that is not canonical, the nil GUID and a missing author are refused.
#[test]
fn an_application_reference_needs_the_guid_of_its_author() {
    let stored = json!({
        "id": "00000000-0000-0000-0000-000000000044",
        "type": "application",
        "name": "nested-agent",
        "description": null,
        "author_id": "00000000-0000-0000-0000-000000000011",
        "settings": {"application_id": "00000000-0000-0000-0000-000000000003", "application_version_id": "00000000-0000-0000-0000-000000000004"},
        "meta": {},
        "created_at": "2026-08-07T10:00:00Z",
        "toolkit_name": "nested-agent",
        "agent_type": "agent",
        "variables": [],
        "is_pinned": false
    });
    let adhoc = json!({
        "type": "application",
        "name": "release-notes",
        "description": "Read-only child agent",
        "author_id": "00000000-0000-0000-0000-000000000011",
        "participant_id": "00000000-0000-0000-0000-000000000029",
        "project_id": "00000000-0000-0000-0000-000000000007",
        "settings": {
            "variables": [],
            "application_id": "00000000-0000-0000-0000-000000000003",
            "selected_tools": [],
            "application_version_id": "00000000-0000-0000-0000-000000000004"
        },
        "id": null,
        "toolkit_name": "release-notes",
        "agent_type": "openai",
        "created_at": "2026-08-04T10:00:00Z"
    });
    for (kind, tool) in [
        (AgentExecutionKind::Application, stored),
        (AgentExecutionKind::Adhoc, adhoc),
    ] {
        let good = request(kind, vec![tool.clone()]);
        assert!(FrozenToolSnapshot::from_request(&good).is_ok());
        for author in [
            json!(11),
            json!("11"),
            json!(""),
            json!("user:00000000-0000-0000-0000-000000000011"),
            json!("0B6A3C9E-7F1D-4C52-9A8E-2D4F6B1C3E57"),
            json!("00000000-0000-0000-0000-000000000000"),
            Value::Null,
        ] {
            let mut bad = tool.clone();
            bad["author_id"] = author.clone();
            let bad = request(kind, vec![bad]);
            assert_eq!(
                FrozenToolSnapshot::from_request(&bad)
                    .err()
                    .expect("the author must be refused")
                    .code(),
                FrozenToolSnapshotErrorCode::InvalidInput,
                "{author}"
            );
        }
    }
}

#[test]
fn first_non_null_toolkit_id_wins_like_the_current_sdk() {
    let request = request(
        AgentExecutionKind::Adhoc,
        vec![
            configured_tool(19, "sharepoint", "first"),
            configured_tool(19, "github", "duplicate"),
            configured_tool(20, "github", "second"),
        ],
    );

    let snapshot = FrozenToolSnapshot::from_request(&request).expect("deduplicated snapshot");
    let names = snapshot
        .iter()
        .map(FrozenToolReference::toolkit_name)
        .collect::<Vec<_>>();

    assert_eq!(names, ["first", "second"]);
}

#[test]
fn request_kind_selects_one_unambiguous_tool_source() {
    let mut application = request(AgentExecutionKind::Application, Vec::new());
    application
        .payload
        .tools
        .push(configured_tool(19, "sharepoint", "wrong-source"));
    assert_eq!(
        FrozenToolSnapshot::from_request(&application)
            .err()
            .expect("application top-level tools must fail")
            .code(),
        FrozenToolSnapshotErrorCode::InvalidInput
    );

    let mut adhoc = request(AgentExecutionKind::Adhoc, Vec::new());
    adhoc.payload.application.insert(
        "version_details".to_owned(),
        json!({"tools": [configured_tool(19, "sharepoint", "wrong-source")]}),
    );
    assert_eq!(
        FrozenToolSnapshot::from_request(&adhoc)
            .err()
            .expect("ad-hoc nested tools must fail")
            .code(),
        FrozenToolSnapshotErrorCode::InvalidInput
    );
}

#[test]
fn malformed_or_secret_bearing_shapes_fail_without_data_in_diagnostics() {
    let invalid = vec![
        json!("not-an-object"),
        json!({"id": 1, "type": "github", "settings": {}}),
        json!({"id": "00000000-0000-0000-0000-000000000001", "type": "github\n", "toolkit_name": "github", "settings": {}}),
        json!({"id": "00000000-0000-0000-0000-000000000000", "type": "github", "toolkit_name": "github", "settings": {}}),
        // An old number, and a GUID that is not in the canonical form.
        json!({"id": 7, "type": "github", "toolkit_name": "github", "settings": {}}),
        json!({"id": "7", "type": "github", "toolkit_name": "github", "settings": {}}),
        json!({"id": "0B6A3C9E-7F1D-4C52-9A8E-2D4F6B1C3E57", "type": "github", "toolkit_name": "github", "settings": {}}),
        json!({
            "id": "00000000-0000-0000-0000-000000000001",
            "type": "github",
            "toolkit_name": "github",
            "settings": {"selected_tools": ["ok", 7]}
        }),
        json!({
            "id": "00000000-0000-0000-0000-000000000044",
            "type": "application",
            "name": "nested-agent",
            "description": null,
            "author_id": "00000000-0000-0000-0000-000000000011",
            "settings": {
                "application_id": "00000000-0000-0000-0000-000000000003",
                "application_version_id": "00000000-0000-0000-0000-000000000004",
                "credential": "plaintext-must-not-cross"
            },
            "meta": {},
            "created_at": "2026-08-07T10:00:00Z",
            "toolkit_name": "nested-agent",
            "agent_type": "agent",
            "variables": [],
            "is_pinned": false
        }),
    ];

    for value in invalid {
        let request = request(AgentExecutionKind::Adhoc, vec![value]);
        let error = FrozenToolSnapshot::from_request(&request)
            .err()
            .expect("malformed snapshot");
        assert_eq!(error.code(), FrozenToolSnapshotErrorCode::InvalidInput);
        let diagnostics = format!("{error:?} {error}");
        assert!(!diagnostics.contains("plaintext-must-not-cross"));
    }
}

#[test]
fn tool_count_and_selection_lists_are_explicitly_bounded() {
    let oversized_snapshot_request = request(
        AgentExecutionKind::Adhoc,
        (1..=1_025)
            .map(|id| configured_tool(id, "github", "github"))
            .collect(),
    );
    assert_eq!(
        FrozenToolSnapshot::from_request(&oversized_snapshot_request)
            .err()
            .expect("tool count must be bounded")
            .code(),
        FrozenToolSnapshotErrorCode::ResourceExhausted
    );

    let selected = (0..1_025)
        .map(|index| Value::String(format!("tool-{index}")))
        .collect::<Vec<_>>();
    let oversized_selection_request = request(
        AgentExecutionKind::Adhoc,
        vec![json!({
            "id": "00000000-0000-0000-0000-000000000001",
            "type": "github",
            "toolkit_name": "github",
            "settings": {"selected_tools": selected}
        })],
    );
    assert_eq!(
        FrozenToolSnapshot::from_request(&oversized_selection_request)
            .err()
            .expect("selection count must be bounded")
            .code(),
        FrozenToolSnapshotErrorCode::ResourceExhausted
    );
}

fn internal_builder() -> Value {
    json!({
        "id": null,
        "type": "mcp_elitea_internal_skills",
        "name": "Elitea Skills",
        "toolkit_name": "Elitea Skills",
        "settings": {"server_name": "mcp_elitea_internal_skills"},
        "meta": {"mcp": true, "internal_builder": true}
    })
}

#[test]
fn internal_builder_without_saved_toolkit_survives_both_chat_snapshots() {
    for kind in [AgentExecutionKind::Application, AgentExecutionKind::Adhoc] {
        let request = request(kind, vec![internal_builder()]);
        let snapshot = FrozenToolSnapshot::from_request(&request).unwrap();
        let reference = snapshot.iter().next().unwrap();
        assert_eq!(reference.kind(), FrozenToolKind::Mcp);
        assert_eq!(reference.tool_id(), None);
        assert!(reference.is_internal_builder());
    }
}

#[test]
fn missing_saved_id_requires_the_exact_internal_builder_contract() {
    let cases = [
        ("type", json!("mcp_untrusted")),
        ("type", json!("mcp")),
        ("name", json!("Other Skills")),
        ("toolkit_name", json!("Other Skills")),
        ("meta", json!({"mcp": true})),
        (
            "settings",
            json!({"server_name": "mcp_elitea_internal_secrets"}),
        ),
        ("id", json!(0)),
    ];
    for (key, value) in cases {
        let mut descriptor = internal_builder();
        descriptor[key] = value;
        let request = request(AgentExecutionKind::Adhoc, vec![descriptor]);
        assert!(
            FrozenToolSnapshot::from_request(&request).is_err(),
            "accepted {key}"
        );
    }
}

fn left_out_tool(id: u128, tool_type: &str, toolkit_name: &str, reason: &Value) -> Value {
    json!({
        "id": ToolkitId::from_test_number(id).to_string(),
        "type": tool_type,
        "name": toolkit_name,
        "toolkit_name": toolkit_name,
        "settings": {},
        "unavailable_reason": reason
    })
}

/// #4028: a toolkit Main left out for its credential is kept apart from the
/// references to build, on both chat paths, and named by `left_out`.
#[test]
fn a_toolkit_main_left_out_is_kept_apart_from_the_references_to_build() {
    for kind in [AgentExecutionKind::Adhoc, AgentExecutionKind::Application] {
        let request = request(
            kind,
            vec![
                configured_tool(19, "artifact", "files"),
                left_out_tool(
                    20,
                    "github",
                    "broken",
                    &json!("toolkit.credential_unavailable"),
                ),
            ],
        );
        let snapshot = FrozenToolSnapshot::from_request(&request).expect("snapshot");
        let built = snapshot
            .iter()
            .map(FrozenToolReference::toolkit_name)
            .collect::<Vec<_>>();
        assert_eq!(built, ["files"]);
        let admitted = snapshot.apply_policy(
            &super::policy::ToolAdmissionPolicy::new(&[], &std::collections::BTreeMap::new())
                .expect("policy"),
        );
        let left_out = admitted
            .left_out()
            .map(|reference| (reference.toolkit_name(), reference.tool_type()))
            .collect::<Vec<_>>();
        assert_eq!(left_out, [("broken", "github")]);
    }
}

#[test]
fn an_unknown_left_out_reason_or_a_left_out_direct_toolkit_fails_closed() {
    for reason in [json!("something_else"), json!(true)] {
        let request = request(
            AgentExecutionKind::Adhoc,
            vec![left_out_tool(20, "github", "broken", &reason)],
        );
        let Err(error) = FrozenToolSnapshot::from_request(&request) else {
            panic!("an unknown reason must not be read as no reason");
        };
        assert_eq!(error.code(), FrozenToolSnapshotErrorCode::InvalidInput);
    }
    let direct = left_out_tool(
        20,
        "github",
        "broken",
        &json!("toolkit.credential_unavailable"),
    );
    let Err(error) = FrozenToolSnapshot::from_toolkit(&direct) else {
        panic!("a direct run has nothing to run without its toolkit");
    };
    assert_eq!(error.code(), FrozenToolSnapshotErrorCode::InvalidInput);
}
