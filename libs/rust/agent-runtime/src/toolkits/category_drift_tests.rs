//! The tool category drift test (ADR-0080): every tool a built-in family
//! serves is either declared in the category contract
//! (`libs/proto/contracts/tool-categories-v1.json`) or named in its
//! `asks_by_design` list, so a tool added to a family is never silently
//! `write` by omission. The list is data and decides no approval.
//!
//! Each family exposes its served tool names from its own enumeration
//! (`served_tool_names` in its `tools.rs`, the schema's `ALL_TOOLS` for an
//! Office family); a family joins by adding one row to [`families`]. The
//! Inventory and wiki tools come from the provider descriptor, which Main's
//! `toolcategory` tests hold to the same rule.

use serde_json::Value;

use super::families::index_tools::{IndexToolName, is_index_family};
use super::families::{
    ado_boards, ado_repos, bitbucket, confluence, github, gitlab, gitlab_org, jira, onedrive,
    outlook, outlook_calendar, sharepoint, slack, teams,
};
use crate::tool_category::{asks_by_design, declared_category};

const CONTRACT: &str = include_str!("../../../../proto/contracts/tool-categories-v1.json");

/// The toolkit types whose tools the provider descriptor lists, not a Rust
/// enumeration.
const PROVIDER_TOOLKITS: [&str; 3] = ["inventory_search", "wiki_query", "wikis_query"];

/// The served tool names of one family.
type Served = fn() -> Vec<String>;

#[cfg(feature = "toolkit-office")]
fn xlsx_names() -> Vec<String> {
    super::families::xlsx::schema::ALL_TOOLS
        .into_iter()
        .map(|tool| tool.name().to_owned())
        .collect()
}

#[cfg(feature = "toolkit-office")]
fn docx_names() -> Vec<String> {
    super::families::docx::schema::ALL_TOOLS
        .into_iter()
        .map(|tool| tool.name().to_owned())
        .collect()
}

#[cfg(feature = "toolkit-office")]
fn pptx_names() -> Vec<String> {
    super::families::pptx::schema::ALL_TOOLS
        .into_iter()
        .map(|tool| tool.name().to_owned())
        .collect()
}

/// Every family under the rule: its toolkit type and its served tools.
fn families() -> Vec<(&'static str, Served)> {
    let families: Vec<(&'static str, Served)> = vec![
        ("jira", jira::tools::served_tool_names as Served),
        ("confluence", confluence::tools::served_tool_names as Served),
        ("github", github::tools::served_tool_names as Served),
        ("gitlab", gitlab::tools::served_tool_names as Served),
        ("gitlab_org", gitlab_org::tools::served_tool_names as Served),
        ("bitbucket", bitbucket::tools::served_tool_names as Served),
        ("ado_boards", ado_boards::tools::served_tool_names as Served),
        ("ado_repos", ado_repos::tools::served_tool_names as Served),
        ("onedrive", onedrive::tools::served_tool_names as Served),
        ("outlook", outlook::tools::served_tool_names as Served),
        (
            "outlook_calendar",
            outlook_calendar::tools::served_tool_names as Served,
        ),
        ("sharepoint", sharepoint::tools::served_tool_names as Served),
        ("slack", slack::tools::served_tool_names as Served),
        ("teams", teams::tools::served_tool_names as Served),
    ];
    #[cfg(feature = "toolkit-office")]
    let families = [
        families,
        vec![
            ("xlsx", xlsx_names as Served),
            ("docx", docx_names as Served),
            ("pptx", pptx_names as Served),
        ],
    ]
    .concat();
    families
}

/// The tools a family serves, with the index tools of a family the Rust
/// worker indexes.
fn with_index_tools(toolkit_type: &str, served: Vec<String>) -> Vec<String> {
    let index = if is_index_family(toolkit_type) {
        IndexToolName::ALL
            .into_iter()
            .map(|tool| tool.as_str().to_owned())
            .collect()
    } else {
        Vec::new()
    };
    served.into_iter().chain(index).collect()
}

/// The tools of `toolkit_type` that are neither declared nor on the
/// `asks_by_design` list.
fn undeclared_tools(toolkit_type: &str, served: &[String]) -> Vec<String> {
    served
        .iter()
        .filter(|tool| {
            declared_category(toolkit_type, tool).is_none() && !asks_by_design(toolkit_type, tool)
        })
        .cloned()
        .collect()
}

#[test]
fn every_served_tool_is_declared_or_asks_by_design() {
    for (toolkit_type, served) in families() {
        let served = with_index_tools(toolkit_type, served());
        assert!(!served.is_empty(), "{toolkit_type} serves no tool");
        assert_eq!(
            undeclared_tools(toolkit_type, &served),
            Vec::<String>::new(),
            "{toolkit_type}: declare each tool in tool-categories-v1.json (read or write when \
             the rule of ADR-0080 allows it) or list it in asks_by_design"
        );
    }
}

#[test]
fn a_tool_added_to_a_family_without_a_declaration_fails_the_check() {
    // A fixture: the real family plus one tool nobody declared.
    let mut served = with_index_tools("jira", jira::tools::served_tool_names());
    assert_eq!(undeclared_tools("jira", &served), Vec::<String>::new());
    served.push("brand_new_tool".to_owned());
    assert_eq!(undeclared_tools("jira", &served), ["brand_new_tool"]);
    // A family the contract does not know at all fails on every tool.
    let fixture = ["a_tool".to_owned(), "another_tool".to_owned()];
    assert_eq!(undeclared_tools("fixture_family", &fixture), fixture);
    // A tool on the list is not reported; naming it there is the decision.
    assert_eq!(
        undeclared_tools("jira", &["execute_generic_rq".to_owned()]),
        Vec::<String>::new()
    );
}

#[test]
fn the_asks_by_design_list_names_only_tools_a_family_serves() {
    let contract: Value = serde_json::from_str(CONTRACT).expect("the contract parses");
    let listed = contract["asks_by_design"]
        .as_object()
        .expect("the contract has an asks_by_design list");
    let families = families();
    for (toolkit_type, tools) in listed {
        if PROVIDER_TOOLKITS.contains(&toolkit_type.as_str()) {
            continue;
        }
        let (_, served) = families
            .iter()
            .find(|(family, _)| *family == toolkit_type.as_str())
            .unwrap_or_else(|| {
                panic!("asks_by_design names {toolkit_type}, which no family serves")
            });
        let served = with_index_tools(toolkit_type, served());
        for tool in tools.as_array().expect("a list of tool names") {
            let tool = tool.as_str().expect("a tool name");
            assert!(
                served.iter().any(|name| name == tool),
                "asks_by_design names {toolkit_type}.{tool}, which the family does not serve"
            );
        }
    }
}
