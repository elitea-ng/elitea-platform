//! Tool categories (ADR-0041 decision 5, #1498).
//!
//! Every tool is in one category: `read`, `write`, `delete`,
//! `external_send` (an email, a chat post, a ticket comment that people
//! outside see), `payment` or `code_execution`. The approval policy
//! ([`crate::approval_policy`]) names, per risk tier, the categories whose
//! tools need a human approval.
//!
//! The categories of the built-in tools come from one contract,
//! `libs/proto/contracts/tool-categories-v1.json`, compiled in here and read
//! by elitea-main for the pipeline hitl rule. An MCP server's tools take the
//! category the administrator gave each pinned tool when they approved the
//! server (`pinned_tools[].category`, ADR-0044 decision 1). A tool that is
//! not declared is `write`: safe, but it asks more often than a declared
//! `read` tool would under a policy that names `write`.
//!
//! The contract also names, per toolkit type, the tools that stay undeclared
//! on purpose (`asks_by_design`, ADR-0080): a tool that notifies people,
//! publishes, removes something, takes a raw request or calls a model. The
//! list is data and no approval decision reads it. A test holds every served
//! tool of a family either declared or on it, so a new tool is not silently
//! `write`.

use std::collections::{HashMap, HashSet};
use std::fmt;
use std::sync::LazyLock;

use serde_json::{Map, Value};

/// The category contract every built-in tool is declared in.
const CONTRACT: &str = include_str!("../../../proto/contracts/tool-categories-v1.json");

/// The contract's identity; a different one is not read.
const CONTRACT_NAME: &str = "elitea.tool-categories.v1";

/// The setting an approved MCP server's pins are in (see
/// `toolkits::mcp_pin`).
const PINNED_TOOLS_SETTING: &str = "pinned_tools";

/// The category of one tool.
#[derive(Clone, Copy, Debug, Eq, Hash, Ord, PartialEq, PartialOrd)]
pub enum ToolCategory {
    /// Reads data and changes nothing.
    Read,
    /// Creates or changes data. A tool that is not declared is `write`.
    Write,
    /// Deletes data.
    Delete,
    /// Sends something people outside the run see: an email, a chat post, a
    /// visible ticket or pull request comment.
    ExternalSend,
    /// Moves money.
    Payment,
    /// Runs code or a query the model wrote.
    CodeExecution,
}

impl ToolCategory {
    /// Every category, in the contract's order.
    pub const ALL: [Self; 6] = [
        Self::Read,
        Self::Write,
        Self::Delete,
        Self::ExternalSend,
        Self::Payment,
        Self::CodeExecution,
    ];

    /// The category of a tool that is not declared.
    pub const DEFAULT: Self = Self::Write;

    /// The wire name.
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Read => "read",
            Self::Write => "write",
            Self::Delete => "delete",
            Self::ExternalSend => "external_send",
            Self::Payment => "payment",
            Self::CodeExecution => "code_execution",
        }
    }

    /// The category a wire name names, exactly.
    #[must_use]
    pub fn parse(value: &str) -> Option<Self> {
        Self::ALL
            .into_iter()
            .find(|category| category.as_str() == value)
    }
}

impl fmt::Display for ToolCategory {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(self.as_str())
    }
}

/// Toolkit type key → tool key → category.
type Declarations = HashMap<String, HashMap<String, ToolCategory>>;

/// Toolkit type key → the keys of its tools that stay undeclared on purpose.
type AsksByDesign = HashMap<String, HashSet<String>>;

static DECLARED: LazyLock<Declarations> =
    LazyLock::new(|| parse_contract(CONTRACT).unwrap_or_default());

static ASKS_BY_DESIGN: LazyLock<AsksByDesign> =
    LazyLock::new(|| parse_asks_by_design(CONTRACT).unwrap_or_default());

/// A stored toolkit type the contract lists under another name.
const STORED_TYPES: [(&str, &str); 1] = [("k8s", "kubernetes")];

/// Read one contract. `None` for a malformed one (a test holds the
/// compiled-in contract well formed; were it not, every tool would be
/// `write`).
fn parse_contract(raw: &str) -> Option<Declarations> {
    let contract: Value = serde_json::from_str(raw).ok()?;
    if contract.get("contract").and_then(Value::as_str) != Some(CONTRACT_NAME)
        || contract.get("default_category").and_then(Value::as_str)
            != Some(ToolCategory::DEFAULT.as_str())
    {
        return None;
    }
    let mut declared = Declarations::new();
    for (toolkit, tools) in contract.get("toolkits")?.as_object()? {
        let toolkit_key = canonical_key(toolkit)?;
        let mut entries = HashMap::new();
        for (tool, category) in tools.as_object()? {
            let category = ToolCategory::parse(category.as_str()?)?;
            if entries.insert(canonical_key(tool)?, category).is_some() {
                return None;
            }
        }
        if declared.insert(toolkit_key, entries).is_some() {
            return None;
        }
    }
    // The list of tools that ask by design is part of the contract: a
    // contract whose list is malformed is not read at all.
    asks_by_design_of(&contract, &declared)?;
    Some(declared)
}

/// The `asks_by_design` list of one contract, or `None` for a malformed
/// contract or list. The key is optional: a contract without it names none.
fn parse_asks_by_design(raw: &str) -> Option<AsksByDesign> {
    let contract: Value = serde_json::from_str(raw).ok()?;
    let declared = parse_contract(raw)?;
    asks_by_design_of(&contract, &declared)
}

/// Read and check the list: an object of toolkit type to a list of tool
/// names; a name is a string, listed once, and not also declared.
fn asks_by_design_of(contract: &Value, declared: &Declarations) -> Option<AsksByDesign> {
    let mut asks = AsksByDesign::new();
    let Some(listed) = contract.get("asks_by_design") else {
        return Some(asks);
    };
    for (toolkit, tools) in listed.as_object()? {
        let toolkit_key = canonical_key(toolkit)?;
        let mut entries = HashSet::new();
        for tool in tools.as_array()? {
            let tool_key = canonical_key(tool.as_str()?)?;
            let declared_here = declared
                .get(&toolkit_key)
                .is_some_and(|tools| tools.contains_key(&tool_key));
            if declared_here || !entries.insert(tool_key) {
                return None;
            }
        }
        if asks.insert(toolkit_key, entries).is_some() {
            return None;
        }
    }
    Some(asks)
}

/// The guardrails match key: lower case, ASCII letters and digits only. The
/// sensitive tool rules compare toolkit types and tool names on it.
pub(crate) fn canonical_key(value: &str) -> Option<String> {
    let key = value
        .trim()
        .chars()
        .flat_map(char::to_lowercase)
        .filter(char::is_ascii_alphanumeric)
        .collect::<String>();
    (!key.is_empty()).then_some(key)
}

/// The contract key of a stored toolkit type: its canonical key, with a type
/// the contract lists under another name mapped to that name.
pub(crate) fn contract_toolkit_key(toolkit_type: &str) -> Option<String> {
    let mut key = canonical_key(toolkit_type)?;
    if let Some((_, listed)) = STORED_TYPES.iter().find(|(stored, _)| *stored == key) {
        (*listed).clone_into(&mut key);
    }
    Some(key)
}

/// The canonical keys a tool name is matched on, as the sensitive tool rules
/// match it: the whole name first, then the name with each routing prefix
/// (`toolkit___tool`, `server:tool`) removed.
pub(crate) fn tool_keys(tool_name: &str) -> Vec<String> {
    let mut keys = Vec::new();
    let mut current = tool_name.trim().to_lowercase();
    while !current.is_empty() {
        if let Some(key) = canonical_key(&current) {
            keys.push(key);
        }
        let mut reduced = current.as_str();
        if let Some((_, suffix)) = reduced.split_once("___") {
            reduced = suffix.trim();
        }
        if let Some((_, suffix)) = reduced.split_once(':') {
            reduced = suffix.trim();
        }
        if reduced.is_empty() || reduced == current {
            break;
        }
        current = reduced.to_owned();
    }
    keys
}

/// The declared category of a built-in tool, if the contract lists it. A
/// tool name with a routing prefix (`toolkit___tool`, `server:tool`) is
/// matched as the sensitive tool rules match it: the whole name first, then
/// the name with each prefix removed.
#[must_use]
pub fn declared_category(toolkit_type: &str, tool_name: &str) -> Option<ToolCategory> {
    let tools = DECLARED.get(&contract_toolkit_key(toolkit_type)?)?;
    tool_keys(tool_name)
        .iter()
        .find_map(|key| tools.get(key))
        .copied()
}

/// Whether the contract lists the tool as one that stays undeclared on
/// purpose (it notifies people, publishes, removes something, takes a raw
/// request or calls a model). Data only: no approval decision reads it.
#[must_use]
pub fn asks_by_design(toolkit_type: &str, tool_name: &str) -> bool {
    contract_toolkit_key(toolkit_type)
        .and_then(|key| ASKS_BY_DESIGN.get(&key))
        .is_some_and(|tools| tool_keys(tool_name).iter().any(|key| tools.contains(key)))
}

/// The category an approved MCP server's pin gives the tool, if the
/// toolkit's settings pin it with one.
#[must_use]
pub fn pinned_category(
    settings: Option<&Map<String, Value>>,
    tool_name: &str,
) -> Option<ToolCategory> {
    settings?
        .get(PINNED_TOOLS_SETTING)?
        .as_array()?
        .iter()
        .filter_map(Value::as_object)
        .find(|pin| pin.get("name").and_then(Value::as_str) == Some(tool_name))?
        .get("category")
        .and_then(Value::as_str)
        .and_then(ToolCategory::parse)
}

/// The category of one tool: the contract's declaration first, then an
/// approved MCP server's pin, else [`ToolCategory::DEFAULT`].
///
/// The contract wins over the toolkit's settings: a setting cannot move a
/// declared tool to a category the policy does not name.
#[must_use]
pub fn tool_category(
    toolkit_type: &str,
    settings: Option<&Map<String, Value>>,
    tool_name: &str,
) -> ToolCategory {
    declared_category(toolkit_type, tool_name)
        .or_else(|| pinned_category(settings, tool_name))
        .unwrap_or(ToolCategory::DEFAULT)
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;

    #[test]
    fn the_compiled_in_contract_is_well_formed() {
        let declared = parse_contract(CONTRACT).expect("the contract parses");
        assert!(declared.len() > 40, "toolkits = {}", declared.len());
        let all = declared
            .values()
            .flat_map(HashMap::values)
            .collect::<Vec<_>>();
        for category in [
            ToolCategory::Read,
            ToolCategory::Delete,
            ToolCategory::ExternalSend,
            ToolCategory::CodeExecution,
        ] {
            assert!(all.contains(&&category), "no tool is {category}");
        }
    }

    #[test]
    fn a_malformed_contract_is_not_read() {
        for raw in [
            "{",
            r#"{"contract":"other","default_category":"write","toolkits":{}}"#,
            r#"{"contract":"elitea.tool-categories.v1","default_category":"read","toolkits":{}}"#,
            r#"{"contract":"elitea.tool-categories.v1","default_category":"write","toolkits":{"x":{"a":"admin"}}}"#,
            r#"{"contract":"elitea.tool-categories.v1","default_category":"write","toolkits":{"x":{"a":"read","A":"write"}}}"#,
            // The asks_by_design list: not an object, a name that is not a
            // string, a name twice, a name that is also declared.
            r#"{"contract":"elitea.tool-categories.v1","default_category":"write","toolkits":{},"asks_by_design":[]}"#,
            r#"{"contract":"elitea.tool-categories.v1","default_category":"write","toolkits":{},"asks_by_design":{"x":"a"}}"#,
            r#"{"contract":"elitea.tool-categories.v1","default_category":"write","toolkits":{},"asks_by_design":{"x":[1]}}"#,
            r#"{"contract":"elitea.tool-categories.v1","default_category":"write","toolkits":{},"asks_by_design":{"x":["a","A"]}}"#,
            r#"{"contract":"elitea.tool-categories.v1","default_category":"write","toolkits":{"x":{"a":"read"}},"asks_by_design":{"x":["a"]}}"#,
        ] {
            assert!(parse_contract(raw).is_none(), "{raw}");
        }
    }

    #[test]
    fn declared_tools_have_their_category_and_others_are_write() {
        for (toolkit, tool, want) in [
            ("github", "get_issue", ToolCategory::Read),
            ("github", "comment_on_issue", ToolCategory::ExternalSend),
            ("slack", "send_message", ToolCategory::ExternalSend),
            ("Slack", "slack___send_message", ToolCategory::ExternalSend),
            ("jira", "add_comments", ToolCategory::ExternalSend),
            ("sql", "execute_sql", ToolCategory::CodeExecution),
            // The Code sandbox internal tool (stored as pyodide).
            ("pyodide", "run_code", ToolCategory::CodeExecution),
            // Free-form code in the same sandbox: the same category (#2204).
            (
                "data_analysis",
                "run_analysis_code",
                ToolCategory::CodeExecution,
            ),
            (
                "k8s",
                "kubernetes_integration_healthcheck",
                ToolCategory::Read,
            ),
            ("github", "trigger_workflow", ToolCategory::Write),
            ("unknown_kit", "anything", ToolCategory::Write),
        ] {
            assert_eq!(tool_category(toolkit, None, tool), want, "{toolkit}.{tool}");
        }
        assert!(declared_category("github", "trigger_workflow").is_none());
        assert_eq!(ToolCategory::DEFAULT, ToolCategory::Write);
    }

    #[test]
    fn an_mcp_pin_gives_the_category_and_a_setting_cannot_move_a_declared_tool() {
        let settings = json!({"pinned_tools": [
            {"name": "charge", "digest": "0".repeat(64), "category": "payment"},
            {"name": "lookup", "digest": "1".repeat(64)},
            {"name": "send_message", "digest": "2".repeat(64), "category": "read"},
        ]});
        let settings = settings.as_object();
        assert_eq!(
            tool_category("mcp", settings, "charge"),
            ToolCategory::Payment
        );
        assert_eq!(
            tool_category("mcp", settings, "lookup"),
            ToolCategory::Write
        );
        assert_eq!(
            tool_category("mcp", settings, "missing"),
            ToolCategory::Write
        );
        // A declared tool keeps the contract's category whatever a pin says.
        assert_eq!(
            tool_category("slack", settings, "send_message"),
            ToolCategory::ExternalSend
        );
    }

    /// ADR-0080: the tools that a chat can start through auto-discovery and
    /// the category each story gave them, per toolkit type: the tools that
    /// only read, then the tools that create or edit a record inside the
    /// connected system. Each story adds its toolkit types.
    const DISCOVERY: &[(&str, &[&str], &[&str])] = &[
        // S5a: Atlassian, wikis, office.
        (
            "jira",
            &[],
            &[
                "create_issue",
                "update_issue",
                "modify_labels",
                "set_issue_status",
                "link_issues",
                "add_file_to_issue_description",
            ],
        ),
        (
            "confluence",
            &[],
            &[
                "create_page",
                "create_pages",
                "update_page_by_id",
                "update_page_by_title",
                "update_pages",
                "update_labels",
                "add_file_to_page",
            ],
        ),
        ("wikis_query", &["read_wiki_page", "search_symbols"], &[]),
        ("wiki_query", &["list_wikis"], &[]),
        (
            "xlsx",
            &["list_sheets", "read_range", "sheet_to_markdown"],
            &[
                "create_workbook",
                "add_sheet",
                "rename_sheet",
                "write_cells",
                "add_chart",
            ],
        ),
        (
            "docx",
            &["read_document", "list_placeholders"],
            &[
                "create_document",
                "add_heading",
                "add_paragraph",
                "set_paragraph_text",
                "add_table",
                "set_table_cell",
                "add_image",
                "add_chart",
                "replace_placeholders",
                "export_pdf",
                "render_page",
            ],
        ),
        (
            "pptx",
            &["list_placeholders", "design_check", "to_markdown"],
            &[
                "replace_placeholders",
                "create_presentation",
                "add_slide",
                "move_slide",
                "set_title",
                "set_text",
                "add_bullets",
                "add_table",
                "set_table_cell",
                "add_chart",
                "add_image",
                "set_notes",
                "apply_theme",
                "render_preview",
                "export_pdf",
            ],
        ),
        // S5b: GitHub, GitLab, Bitbucket.
        (
            "github",
            &[],
            &[
                "apply_git_patch",
                "apply_git_patch_from_file",
                "create_branch",
                "create_file",
                "create_issue",
                "create_issue_on_project",
                "create_milestone",
                "create_pull_request",
                "set_active_branch",
                "update_file",
                "update_issue",
                "update_issue_on_project",
                "update_milestone",
            ],
        ),
        (
            "gitlab",
            &[],
            &[
                "create_branch",
                "create_pull_request",
                "create_file",
                "update_file",
                "append_file",
                "set_active_branch",
            ],
        ),
        (
            "gitlab_org",
            &[],
            &[
                "create_branch",
                "set_active_branch",
                "create_pull_request",
                "create_file",
                "update_file",
                "append_file",
            ],
        ),
        (
            "bitbucket",
            &[],
            &[
                "create_branch",
                "create_pull_request",
                "create_file",
                "update_file",
                "set_active_branch",
            ],
        ),
        // S5c: Azure DevOps, SharePoint, Slack.
        (
            "ado_boards",
            &[],
            &[
                "create_work_item",
                "update_work_item",
                "link_work_items",
                "link_work_items_to_wiki_page",
            ],
        ),
        (
            "ado_repos",
            &[],
            &[
                "create_branch",
                "create_file",
                "create_pull_request",
                "update_file",
                "set_active_branch",
            ],
        ),
        (
            "sharepoint",
            &[],
            &[
                "create_list_item",
                "upload_file",
                "onenote_create_notebook",
                "onenote_create_section",
                "onenote_create_page",
                "onenote_update_page",
                "onenote_replace_page_content",
            ],
        ),
    ];

    /// Tools that notify people, publish, remove, take a raw request or call
    /// a model stay undeclared: they are on the "asks by design" list.
    const ASKS_BY_DESIGN: &[(&str, &[&str])] = &[
        ("jira", &["execute_generic_rq"]),
        ("confluence", &["execute_generic_confluence"]),
        (
            "wikis_query",
            &[
                "ask",
                "deep_research",
                "search_wiki",
                "search_code",
                "read_source",
            ],
        ),
        (
            "wiki_query",
            &[
                "resolve_and_ask",
                "resolve_and_deep_research",
                "delete_wiki",
            ],
        ),
        (
            "inventory_search",
            &[
                "investigate",
                "read_file",
                "search_code",
                "get_entity_content",
            ],
        ),
        (
            "ado_boards",
            &[
                "attach_file_to_work_item",
                "unlink_work_items_from_wiki_page",
            ],
        ),
        ("slack", &["create_slack_channel", "invite_to_conversation"]),
        ("github", &["trigger_workflow"]),
        ("bitbucket", &["close_pull_request"]),
        ("xlsx", &["delete_sheet", "clear_range"]),
        (
            "pptx",
            &["delete_slide", "fill_template", "translate_presentation"],
        ),
    ];

    #[test]
    fn the_discovery_tools_resolve_to_their_declared_category() {
        for (toolkit, reads, writes) in DISCOVERY {
            for (tools, want) in [(reads, ToolCategory::Read), (writes, ToolCategory::Write)] {
                for tool in *tools {
                    assert_eq!(
                        declared_category(toolkit, tool),
                        Some(want),
                        "{toolkit}.{tool}"
                    );
                    assert_eq!(tool_category(toolkit, None, tool), want, "{toolkit}.{tool}");
                }
            }
        }
    }

    #[test]
    fn the_tools_that_ask_by_design_stay_undeclared() {
        for (toolkit, tools) in ASKS_BY_DESIGN {
            for tool in *tools {
                assert!(asks_by_design(toolkit, tool), "{toolkit}.{tool}");
                assert!(
                    declared_category(toolkit, tool).is_none(),
                    "{toolkit}.{tool}"
                );
                assert_eq!(
                    tool_category(toolkit, None, tool),
                    ToolCategory::DEFAULT,
                    "{toolkit}.{tool}"
                );
            }
        }
    }

    /// Ordinary agents: a tool declared `write` asks exactly when it asked
    /// as an undeclared tool, under every tier and every set of categories an
    /// administrator can name. A tool declared `read` asks differently only
    /// where the set names exactly one of `write` and `read`: it stops asking
    /// under `write`, and starts under `read`.
    #[test]
    fn declaring_the_discovery_tools_changes_no_prompt_for_a_write_and_only_removes_one_for_a_read()
    {
        use crate::approval_policy::{ApprovalPolicy, RiskTier};

        let mut policies = Vec::new();
        for tier in RiskTier::ALL {
            policies.push(ApprovalPolicy::adr_default(tier));
            for mask in 0u32..(1 << ToolCategory::ALL.len()) {
                let named = ToolCategory::ALL
                    .into_iter()
                    .enumerate()
                    .filter(|(index, _)| mask & (1 << index) != 0)
                    .map(|(_, category)| category);
                policies.push(ApprovalPolicy::new(tier, named));
            }
        }
        for (toolkit, reads, writes) in DISCOVERY {
            for policy in &policies {
                let before = policy.rule_for(ToolCategory::DEFAULT);
                for tool in *writes {
                    let after = policy.rule_for(tool_category(toolkit, None, tool));
                    assert_eq!(before, after, "{toolkit}.{tool}");
                }
                for tool in *reads {
                    let after = policy.rule_for(tool_category(toolkit, None, tool));
                    let names = |category: ToolCategory| policy.categories().contains(&category);
                    let (write, read) = (names(ToolCategory::Write), names(ToolCategory::Read));
                    // A policy that names `write` and not `read` stops asking;
                    // one that names `read` and not `write` starts asking;
                    // every other policy asks as before.
                    match (write, read) {
                        (true, false) => {
                            assert!(before.is_some() && after.is_none(), "{toolkit}.{tool}");
                        }
                        (false, true) => {
                            assert!(before.is_none() && after.is_some(), "{toolkit}.{tool}");
                        }
                        _ => assert_eq!(before.is_some(), after.is_some(), "{toolkit}.{tool}"),
                    }
                }
            }
        }
        // The ADR defaults name neither `write` nor `read` at any tier, so no
        // tool of the table changes a prompt under them.
        for tier in RiskTier::ALL {
            let policy = ApprovalPolicy::adr_default(tier);
            assert!(policy.rule_for(ToolCategory::Write).is_none(), "{tier}");
            assert!(policy.rule_for(ToolCategory::Read).is_none(), "{tier}");
        }
    }

    #[test]
    fn the_asks_by_design_list_is_data_and_changes_no_category() {
        // Listed tools, a routing prefix on the name, a stored alias of the
        // toolkit type: all found; a declared tool and an unknown one are not.
        assert!(asks_by_design("jira", "execute_generic_rq"));
        assert!(asks_by_design("Jira", "jira___execute_generic_rq"));
        assert!(!asks_by_design("jira", "create_issue"));
        assert!(!asks_by_design("jira", "get_issue_that_does_not_exist"));
        assert!(!asks_by_design("unknown_kit", "execute_generic_rq"));
        // The list moves no tool to another category: it asks as `write`.
        assert_eq!(
            tool_category("jira", None, "execute_generic_rq"),
            ToolCategory::Write
        );
        // No tool is both declared and on the list, in the compiled-in contract.
        let contract: Value = serde_json::from_str(CONTRACT).expect("json");
        for (toolkit, tools) in contract["asks_by_design"].as_object().expect("list") {
            for tool in tools.as_array().expect("tools") {
                let tool = tool.as_str().expect("name");
                assert!(
                    declared_category(toolkit, tool).is_none(),
                    "{toolkit}.{tool}"
                );
            }
        }
    }

    #[test]
    fn category_names_round_trip() {
        for category in ToolCategory::ALL {
            assert_eq!(ToolCategory::parse(category.as_str()), Some(category));
        }
        assert_eq!(ToolCategory::parse("Delete"), None);
        assert_eq!(ToolCategory::parse(""), None);
    }
}
