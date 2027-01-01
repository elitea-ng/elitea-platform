//! The discovery floor (ADR-0080): in a run Auto-discovery started, and in
//! everything that run starts, a call asks the person first unless the tool
//! is known to only read.
//!
//! The rule is an allow list. A call runs without a question only when
//!
//! * the tool is declared `read`: by the category contract
//!   ([`crate::tool_category`]), by the pin an administrator approved for a
//!   tool of an MCP server, or by [`PLATFORM_TOOLS`]; or
//! * the tool is one of the closed list of coordination tools
//!   ([`COORDINATION_TOOLS`]), which plan, look up or start work whose own
//!   calls are judged one by one.
//!
//! Everything else asks: a declared tool of another category, a tool with no
//! declaration, and a tool added later. The approval policy and the
//! administrator's sensitive tools still apply on top. Neither the author of
//! an agent nor a toolkit setting can switch the floor off.
//!
//! Main sets the floor in the run's Orchestrator configuration. The run's
//! tool policy carries it
//! ([`crate::toolkits::ToolAdmissionPolicy::with_discovery_floor`]), and
//! every descendant is built from that policy or a copy of it, so a child
//! cannot drop it.

use serde_json::{Map, Value};

use crate::tool_category::{
    ToolCategory, contract_toolkit_key, declared_category, pinned_category,
};

/// The toolset names of the platform tools a floored run can bind.
mod toolset {
    pub const ASK_USER: &str = "ask_user";
    pub const ATTACHMENTS: &str = "elitea_attachments";
    pub const CODE_SANDBOX: &str = "pyodide";
    pub const DATA_ANALYSIS: &str = "data_analysis";
    pub const INSTRUCTIONS: &str = crate::instruction_authority::TOOLSET_NAME;
    pub const MARKETPLACE: &str = "marketplace_workforce";
    pub const MEMORY: &str = "agent_memory";
    pub const ORCHESTRATOR: &str = "elitea_orchestrator";
    pub const PLANNER: &str = crate::planner::TOOLSET_NAME;
    pub const SKILLS: &str = "elitea_skills_runtime";
    pub const SUBAGENTS: &str = crate::subagents::TOOLSET_NAME;
    pub const TOOL_DEFERRAL: &str = crate::tool_deferral::TOOLSET_NAME;
    pub const WORKSPACE: &str = crate::workspace_tools::TOOLSET_NAME;
}

/// The tools that never ask, each with the toolset that binds it. The list is
/// closed: a tool joins it by a decision, never by default. `call_tool` is
/// the dispatcher of ADR-0073: the runtime puts the real call in its place
/// before the call is judged, so the tool behind it asks by its own category.
/// `spawn_agent` and `launch_capability` start a run that is under the floor
/// itself.
pub const COORDINATION_TOOLS: &[(&str, &str)] = &[
    (toolset::ASK_USER, "ask_user"),
    (toolset::SKILLS, "list_skills"),
    (toolset::INSTRUCTIONS, "load_skill"),
    (toolset::TOOL_DEFERRAL, crate::tool_deferral::READ_TOOLS),
    (toolset::TOOL_DEFERRAL, crate::tool_deferral::CALL_TOOL),
    (toolset::SUBAGENTS, crate::subagents::SPAWN_AGENT),
    (toolset::ORCHESTRATOR, "search_capabilities"),
    (toolset::ORCHESTRATOR, "describe_capability"),
    (toolset::ORCHESTRATOR, "launch_capability"),
];

/// The category of every other platform tool, by its effect. The tools of a
/// toolkit or an MCP server are not here: the category contract declares
/// them. A test of the worker fails on a platform tool that is neither here
/// nor a coordination tool.
pub const PLATFORM_TOOLS: &[(&str, &str, ToolCategory)] = &[
    // The attachments and the saved instructions of the run.
    (toolset::ATTACHMENTS, "read_attachment", ToolCategory::Read),
    (
        toolset::ATTACHMENTS,
        "search_attachment",
        ToolCategory::Read,
    ),
    (toolset::ATTACHMENTS, "list_attachments", ToolCategory::Read),
    (
        toolset::INSTRUCTIONS,
        "read_project_context",
        ToolCategory::Read,
    ),
    (toolset::SKILLS, "read_skill_file", ToolCategory::Read),
    // Code the model or a skill wrote.
    (
        toolset::SKILLS,
        "run_skill_script",
        ToolCategory::CodeExecution,
    ),
    (
        toolset::CODE_SANDBOX,
        "run_code",
        ToolCategory::CodeExecution,
    ),
    (
        toolset::DATA_ANALYSIS,
        "pandas_analyze_data",
        ToolCategory::CodeExecution,
    ),
    (
        toolset::DATA_ANALYSIS,
        "run_analysis_code",
        ToolCategory::CodeExecution,
    ),
    // The agent's memory.
    (toolset::MEMORY, "recall", ToolCategory::Read),
    (toolset::MEMORY, "remember", ToolCategory::Write),
    (toolset::MEMORY, "forget", ToolCategory::Delete),
    // The builders write to the project.
    (
        "skills_builder",
        "create_or_update_skill",
        ToolCategory::Write,
    ),
    (
        "project_context_builder",
        "write_project_context",
        ToolCategory::Write,
    ),
    // The plan of the turn.
    (
        toolset::PLANNER,
        crate::planner::UPDATE_PLAN,
        ToolCategory::Write,
    ),
    (
        toolset::PLANNER,
        crate::planner::START_STEP,
        ToolCategory::Write,
    ),
    (
        toolset::PLANNER,
        crate::planner::COMPLETE_STEP,
        ToolCategory::Write,
    ),
    (
        toolset::PLANNER,
        crate::planner::GET_PLAN_STATUS,
        ToolCategory::Read,
    ),
    (
        toolset::PLANNER,
        crate::planner::DELETE_PLAN,
        ToolCategory::Delete,
    ),
    // The other sub-agent tools: reading a child's report changes nothing,
    // sending it work or ending it does.
    (
        toolset::SUBAGENTS,
        crate::subagents::WAIT_AGENT,
        ToolCategory::Read,
    ),
    (
        toolset::SUBAGENTS,
        crate::subagents::SEND_INPUT,
        ToolCategory::Write,
    ),
    (
        toolset::SUBAGENTS,
        crate::subagents::CLOSE_AGENT,
        ToolCategory::Write,
    ),
    // Proposals a person decides, and the hand-off of a turn.
    ("turn_taking", "hand_floor", ToolCategory::Write),
    ("agent_proposals", "propose_agent", ToolCategory::Write),
    ("agent_workforce", "propose_dismissal", ToolCategory::Write),
    (
        toolset::MARKETPLACE,
        "marketplace_search",
        ToolCategory::Read,
    ),
    (
        toolset::MARKETPLACE,
        "marketplace_listing",
        ToolCategory::Read,
    ),
    (toolset::MARKETPLACE, "propose_hire", ToolCategory::Write),
    (
        toolset::MARKETPLACE,
        "suggest_feedback",
        ToolCategory::Write,
    ),
    // The cloud workspace.
    (toolset::WORKSPACE, "read_file", ToolCategory::Read),
    (toolset::WORKSPACE, "list_tree", ToolCategory::Read),
    (toolset::WORKSPACE, "search_files", ToolCategory::Read),
    (toolset::WORKSPACE, "find_files", ToolCategory::Read),
    (toolset::WORKSPACE, "read_document", ToolCategory::Read),
    (toolset::WORKSPACE, "read_output", ToolCategory::Read),
    (toolset::WORKSPACE, "git_status", ToolCategory::Read),
    (toolset::WORKSPACE, "git_diff", ToolCategory::Read),
    (toolset::WORKSPACE, "git_log", ToolCategory::Read),
    (toolset::WORKSPACE, "git_branches", ToolCategory::Read),
    (toolset::WORKSPACE, "write_file", ToolCategory::Write),
    (toolset::WORKSPACE, "edit_file", ToolCategory::Write),
    (toolset::WORKSPACE, "multi_edit", ToolCategory::Write),
    (toolset::WORKSPACE, "apply_patch", ToolCategory::Write),
    (
        toolset::WORKSPACE,
        "run_command",
        ToolCategory::CodeExecution,
    ),
    (toolset::WORKSPACE, "run_tests", ToolCategory::CodeExecution),
    (
        "workspace_pull_request",
        "git_push",
        ToolCategory::ExternalSend,
    ),
    (
        "workspace_pull_request",
        "open_pull_request",
        ToolCategory::ExternalSend,
    ),
];

/// Toolkit types whose tools the contract declares `read` but that send the
/// text of the call to a service outside the platform. They ask under the
/// floor as this category. The contract, and with it the approval policy of
/// an agent a person attached, stays as it is.
pub const FLOOR_ONLY_TOOLKITS: &[(&str, ToolCategory)] = &[
    ("google_places", ToolCategory::ExternalSend),
    ("vectorstore", ToolCategory::ExternalSend),
];

/// The toolkit type of a remote MCP server: the only type whose pins give a
/// category under the floor.
const MCP_TOOLKIT_TYPE: &str = "mcp";

/// The category a call of a toolkit or MCP tool asks as under the floor, or
/// `None` for a tool that runs without a question: only a declared `read`
/// tool outside [`FLOOR_ONLY_TOOLKITS`].
///
/// A tool with no declaration asks as [`ToolCategory::DEFAULT`]. The settings
/// give a category only for a tool of an MCP server, from the pins its
/// administrator approved.
#[must_use]
pub fn toolkit_tool_asks_as(
    toolkit_type: &str,
    settings: Option<&Map<String, Value>>,
    tool_name: &str,
) -> Option<ToolCategory> {
    let key = contract_toolkit_key(toolkit_type);
    let category = FLOOR_ONLY_TOOLKITS
        .iter()
        .find(|(listed, _)| key.is_some() && contract_toolkit_key(listed) == key)
        .map(|(_, category)| *category)
        .or_else(|| declared_category(toolkit_type, tool_name))
        .or_else(|| {
            (key.as_deref() == Some(MCP_TOOLKIT_TYPE))
                .then(|| pinned_category(settings, tool_name))
                .flatten()
        })
        .unwrap_or(ToolCategory::DEFAULT);
    asks(category)
}

/// The category a call of a platform tool asks as under the floor, or `None`
/// for a tool that runs without a question: a coordination tool or a declared
/// `read` tool. A tool neither list names asks as
/// [`ToolCategory::DEFAULT`]. `toolset` is the name of the toolset that binds
/// the tool, so a toolkit tool that has the name of a coordination tool is
/// not taken for one.
#[must_use]
pub fn platform_tool_asks_as(toolset: &str, tool_name: &str) -> Option<ToolCategory> {
    if COORDINATION_TOOLS.contains(&(toolset, tool_name)) {
        return None;
    }
    asks(
        PLATFORM_TOOLS
            .iter()
            .find(|(owner, name, _)| *owner == toolset && *name == tool_name)
            .map_or(ToolCategory::DEFAULT, |(_, _, category)| *category),
    )
}

fn asks(category: ToolCategory) -> Option<ToolCategory> {
    (category != ToolCategory::Read).then_some(category)
}

/// What the floor does with one pipeline node type.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum NodeFloor {
    /// Each tool call of the node asks by its own category.
    ToolCalls,
    /// The node asks before it runs, always, as this category.
    Always(ToolCategory),
    /// The node only runs members or branches; each has its own row.
    Members,
    /// The node changes nothing outside the state of the run.
    Never,
}

/// The floor of every pipeline node type. A test of the worker fails when an
/// admitted node type has no row.
pub const PIPELINE_NODES: &[(&str, NodeFloor)] = &[
    ("toolkit", NodeFloor::ToolCalls),
    ("mcp", NodeFloor::ToolCalls),
    ("agent", NodeFloor::ToolCalls),
    ("llm", NodeFloor::ToolCalls),
    ("code", NodeFloor::Always(ToolCategory::CodeExecution)),
    ("http", NodeFloor::Always(ToolCategory::ExternalSend)),
    ("db", NodeFloor::Always(ToolCategory::Write)),
    ("map", NodeFloor::Members),
    ("parallel", NodeFloor::Members),
    ("hitl", NodeFloor::Never),
    ("aggregate", NodeFloor::Never),
    ("decision", NodeFloor::Never),
    ("printer", NodeFloor::Never),
    ("router", NodeFloor::Never),
    ("split_out", NodeFloor::Never),
    ("state_modifier", NodeFloor::Never),
];

/// The category a pipeline node of this type asks as before it runs, or
/// `None` for a type that does not ask by itself. A type with no row asks as
/// [`ToolCategory::DEFAULT`].
#[must_use]
pub fn pipeline_node_asks_as(node_type: &str) -> Option<ToolCategory> {
    match PIPELINE_NODES
        .iter()
        .find(|(listed, _)| *listed == node_type)
        .map(|(_, floor)| *floor)
    {
        Some(NodeFloor::Always(category)) => asks(category),
        Some(NodeFloor::ToolCalls | NodeFloor::Members | NodeFloor::Never) => None,
        None => Some(ToolCategory::DEFAULT),
    }
}

#[cfg(test)]
#[path = "discovery_floor_tests.rs"]
mod tests;
