//! The discovery floor (ADR-0080) decides for every tool the platform itself
//! gives an agent. This test reads the sources: a new tool class without a
//! decision here fails it, and so does a decided tool that is neither a
//! coordination tool nor in a category.

use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};

use elitea_agent_runtime::discovery_floor::{COORDINATION_TOOLS, PLATFORM_TOOLS};
use elitea_agent_runtime::tool_category::ToolCategory;

/// What a tool class is for the floor.
enum Class {
    /// Tools of the platform: (toolset, tool).
    Platform(&'static [(&'static str, &'static str)]),
    /// Carries another tool, under that tool's own name.
    Wrapper,
    /// A tool of a toolkit or an MCP server: judged by the category contract.
    Toolkit,
    /// A nested agent or pipeline: its own calls are under the floor.
    Application,
    /// Answers in place of a call and runs nothing.
    Answer,
    /// Not bound by the Worker.
    Desktop,
}

use Class::{Answer, Application, Desktop, Platform, Toolkit, Wrapper};

/// Every tool class of the Worker's agents and of the shared runtime, by file
/// and name. The toolkit families are tools of toolkits.
const CLASSES: &[(&str, &str, Class)] = &[
    (
        "propose_agent_tool.rs",
        "ProposeAgent",
        Platform(&[("agent_proposals", "propose_agent")]),
    ),
    (
        "propose_dismissal_tool.rs",
        "ProposeDismissal",
        Platform(&[("agent_workforce", "propose_dismissal")]),
    ),
    (
        "internal_tools.rs",
        "SkillsBuilderTool",
        Platform(&[("skills_builder", "create_or_update_skill")]),
    ),
    (
        "internal_tools.rs",
        "ProjectContextBuilderTool",
        Platform(&[("project_context_builder", "write_project_context")]),
    ),
    (
        "internal_tools.rs",
        "AskUserTool",
        Platform(&[("ask_user", "ask_user")]),
    ),
    (
        "marketplace_workforce_tool.rs",
        "MarketplaceTool",
        Platform(&[
            ("marketplace_workforce", "marketplace_search"),
            ("marketplace_workforce", "marketplace_listing"),
            ("marketplace_workforce", "propose_hire"),
            ("marketplace_workforce", "suggest_feedback"),
        ]),
    ),
    (
        "hand_floor_tool.rs",
        "HandFloorTool",
        Platform(&[("turn_taking", "hand_floor")]),
    ),
    (
        "agent_memory_tools.rs",
        "RememberTool",
        Platform(&[("agent_memory", "remember")]),
    ),
    (
        "agent_memory_tools.rs",
        "RecallTool",
        Platform(&[("agent_memory", "recall")]),
    ),
    (
        "agent_memory_tools.rs",
        "ForgetTool",
        Platform(&[("agent_memory", "forget")]),
    ),
    (
        "skills_runtime.rs",
        "ReadSkillFileTool",
        Platform(&[("elitea_skills_runtime", "read_skill_file")]),
    ),
    (
        "skills_runtime.rs",
        "RunSkillScriptTool",
        Platform(&[("elitea_skills_runtime", "run_skill_script")]),
    ),
    (
        "skills_runtime.rs",
        "ListSkillsTool",
        Platform(&[("elitea_skills_runtime", "list_skills")]),
    ),
    (
        "attachment_tools.rs",
        "ReadAttachmentTool",
        Platform(&[("elitea_attachments", "read_attachment")]),
    ),
    (
        "attachment_tools.rs",
        "SearchAttachmentTool",
        Platform(&[("elitea_attachments", "search_attachment")]),
    ),
    (
        "attachment_tools.rs",
        "ListAttachmentsTool",
        Platform(&[("elitea_attachments", "list_attachments")]),
    ),
    (
        "orchestrator.rs",
        "SearchCapabilitiesTool",
        Platform(&[("elitea_orchestrator", "search_capabilities")]),
    ),
    (
        "orchestrator.rs",
        "DescribeCapabilityTool",
        Platform(&[("elitea_orchestrator", "describe_capability")]),
    ),
    (
        "orchestrator.rs",
        "LaunchCapabilityTool",
        Platform(&[("elitea_orchestrator", "launch_capability")]),
    ),
    (
        "planner.rs",
        "PlanTool",
        Platform(&[
            ("planner", "update_plan"),
            ("planner", "start_step"),
            ("planner", "complete_step"),
            ("planner", "get_plan_status"),
            ("planner", "delete_plan"),
        ]),
    ),
    (
        "instruction_authority.rs",
        "InstructionTool",
        Platform(&[
            ("elitea_instructions", "load_skill"),
            ("elitea_instructions", "read_project_context"),
        ]),
    ),
    (
        "tool_deferral_tools.rs",
        "ReadTools",
        Platform(&[(
            elitea_agent_runtime::tool_deferral::TOOLSET_NAME,
            "read_tools",
        )]),
    ),
    (
        "tool_deferral_tools.rs",
        "CallTool",
        Platform(&[(
            elitea_agent_runtime::tool_deferral::TOOLSET_NAME,
            "call_tool",
        )]),
    ),
    (
        "subagents/tools.rs",
        "SubAgentTool",
        Platform(&[
            ("elitea_subagents", "spawn_agent"),
            ("elitea_subagents", "send_input"),
            ("elitea_subagents", "wait_agent"),
            ("elitea_subagents", "close_agent"),
        ]),
    ),
    (
        "toolkits/workspace_pull_request.rs",
        "GitPushTool",
        Platform(&[("workspace_pull_request", "git_push")]),
    ),
    (
        "toolkits/workspace_pull_request.rs",
        "OpenPullRequestTool",
        Platform(&[("workspace_pull_request", "open_pull_request")]),
    ),
    // Its tools are the static list `WORKSPACE_TOOLS`, checked on its own.
    ("workspace_tools.rs", "WorkspaceTool", Platform(&[])),
    ("memory_tools.rs", "MemoryTool", Desktop),
    ("tool_notices.rs", "NoticeTool", Wrapper),
    ("turn_hold.rs", "HoldTool", Wrapper),
    ("dispatch_journal.rs", "JournalTool", Wrapper),
    ("tool_envelope.rs", "LimitedTool", Wrapper),
    ("toolkits/invocation.rs", "PolicyBoundTool", Wrapper),
    ("toolkits/tool_binding.rs", "ProviderAliasedTool", Wrapper),
    ("toolkits/target_scope.rs", "GuardedTool", Wrapper),
    ("toolkits/toolkit_access.rs", "GuardedTool", Wrapper),
    ("toolkits/mcp_tool_cache.rs", "CachedMcpTool", Wrapper),
    ("toolkits/mcp_internal.rs", "InternalMcpTool", Toolkit),
    ("toolkits/mcp.rs", "BoundedMcpTool", Toolkit),
    ("toolkits/mcp/governed.rs", "GovernedMcpTool", Toolkit),
    ("toolkits/governed/client.rs", "GovernedTool", Toolkit),
    ("application_tools.rs", "ApplicationAgentTool", Application),
    (
        "application_pipeline.rs",
        "ApplicationPipelineTool",
        Application,
    ),
    ("application_tools.rs", "DelegationRefusedTool", Answer),
    ("session.rs", "SubAgentWaitReplayTool", Answer),
    ("direct_hitl.rs", "AuthorizationReplayResult", Answer),
    ("direct_hitl.rs", "BlockedTool", Answer),
    ("graph/llm.rs", "PipelineAuthorizationResult", Answer),
    ("graph/llm.rs", "PipelineBlockedTool", Answer),
    ("toolkits/mcp_pin.rs", "PinMismatchTool", Answer),
    ("toolkits/mcp.rs", "McpAuthorizationRequiredTool", Answer),
    ("toolkits/mcp.rs", "McpEgressRefusedTool", Answer),
    (
        "toolkits/delegated_auth/model_tools.rs",
        "AuthorizationTool",
        Answer,
    ),
    (
        "toolkits/delegated_auth/model_tools.rs",
        "DeclinedTool",
        Answer,
    ),
];

/// Platform tools that a toolkit family builds, not a class of its own.
const FAMILY_TOOLS: &[(&str, &str)] = &[
    ("pyodide", "run_code"),
    ("data_analysis", "pandas_analyze_data"),
    ("data_analysis", "run_analysis_code"),
];

fn rust_files(directory: &Path, files: &mut Vec<PathBuf>) {
    for entry in std::fs::read_dir(directory).expect("a source directory") {
        let path = entry.expect("a source entry").path();
        if path.is_dir() {
            // `<file>_tests/` holds the submodules of a test module.
            if !path.ends_with("toolkits/families") && !path.to_string_lossy().ends_with("_tests") {
                rust_files(&path, files);
            }
        } else if path.extension().is_some_and(|extension| extension == "rs")
            && path.file_stem().is_some_and(|stem| {
                let stem = stem.to_string_lossy();
                stem != "tests" && !stem.ends_with("_tests") && !stem.contains("test_support")
            })
        {
            files.push(path);
        }
    }
}

/// The classes at the top level of a file: `impl [adk_rust::]Tool for Name`.
/// An indented one is in a test module.
fn tool_classes(source: &str) -> impl Iterator<Item = String> + '_ {
    source.lines().filter_map(|line| {
        let rest = line.strip_prefix("impl")?;
        let (generics, rest) = rest.split_once("Tool for ")?;
        let head = generics
            .trim_end_matches("adk_rust::")
            .trim_end_matches("adk_core::");
        if !head.ends_with([' ', '>']) {
            return None;
        }
        let name: String = rest
            .chars()
            .take_while(|character| character.is_alphanumeric() || *character == '_')
            .collect();
        (!name.is_empty()).then_some(name)
    })
}

#[test]
fn every_platform_tool_class_has_a_decision() {
    let worker = Path::new(env!("CARGO_MANIFEST_DIR"));
    let mut found = BTreeSet::new();
    for root in [
        worker.join("src/agents"),
        worker.join("../../libs/rust/agent-runtime/src"),
    ] {
        let mut files = Vec::new();
        rust_files(&root, &mut files);
        for file in files {
            let relative = file
                .strip_prefix(&root)
                .expect("a file of the root")
                .to_string_lossy()
                .into_owned();
            let source = std::fs::read_to_string(&file).expect("a source file");
            found.extend(tool_classes(&source).map(|class| (relative.clone(), class)));
        }
    }
    let decided: BTreeSet<(String, String)> = CLASSES
        .iter()
        .map(|(file, class, _)| ((*file).to_owned(), (*class).to_owned()))
        .collect();
    let undecided: Vec<_> = found.difference(&decided).collect();
    assert!(
        undecided.is_empty(),
        "decide what these tools do under the discovery floor: {undecided:?}"
    );
    let gone: Vec<_> = decided.difference(&found).collect();
    assert!(gone.is_empty(), "these classes are gone: {gone:?}");
}

#[test]
fn every_platform_tool_is_a_coordination_tool_or_has_one_category() {
    let mut decided: BTreeMap<(&str, &str), Option<ToolCategory>> = COORDINATION_TOOLS
        .iter()
        .map(|tool| (*tool, None))
        .collect();
    for (toolset, tool, category) in PLATFORM_TOOLS {
        assert!(
            decided.insert((*toolset, *tool), Some(*category)).is_none(),
            "{toolset}.{tool} is decided twice"
        );
    }
    let mut bound: BTreeSet<(&str, &str)> = FAMILY_TOOLS.iter().copied().collect();
    for (_, _, class) in CLASSES {
        if let Platform(tools) = class {
            bound.extend(tools.iter().copied());
        }
    }
    for spec in elitea_agent_runtime::workspace_tools::WORKSPACE_TOOLS {
        bound.insert((
            elitea_agent_runtime::workspace_tools::TOOLSET_NAME,
            spec.name,
        ));
        // A tool that says it only reads and one that asks do not differ.
        assert_eq!(
            decided
                .get(&("local", spec.name))
                .copied()
                .flatten()
                .is_some_and(|category| category == ToolCategory::Read),
            spec.read_only,
            "{}",
            spec.name
        );
    }
    assert_eq!(
        decided.keys().copied().collect::<BTreeSet<_>>(),
        bound,
        "the lists of the floor and the platform tools differ"
    );
}
