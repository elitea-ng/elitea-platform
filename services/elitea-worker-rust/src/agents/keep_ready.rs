//! "Keep ready" of an agent version (ADR-0073, story 4812): which tool groups
//! the author wants sent with every request, in the order of the agent page.
//!
//! A group is a toolset of the run. A toolkit's group is its frozen name; a
//! built-in module's group is the toolset the module binds, so the module
//! names of `internal_tools` map to toolset names here, in one table. A module
//! that is not in the table (its toolset is bound under a name this worker
//! does not fix yet) is left out: the author's choice is kept in the version
//! and the module is deferred like any other until it is in the table.

/// The toolset each module binds, for the modules Keep ready can name.
/// `MODULE_TOOLSETS` is the one list; the server's table of module sizes
/// (`module_definitions.json`) names the same modules.
pub(crate) const MODULE_TOOLSETS: [(&str, &str); 6] = [
    ("planner", elitea_agent_runtime::planner::TOOLSET_NAME),
    ("attachments", super::attachment_tools::TOOLSET_NAME),
    ("subagents", elitea_agent_runtime::subagents::TOOLSET_NAME),
    ("skills_builder", "skills_builder"),
    ("project_context_builder", "project_context_builder"),
    ("ask_user", super::internal_tools::ASK_USER_TOOLSET_NAME),
];

/// The groups to keep ready: the toolkits first, then the modules, each in the
/// order stored. A repeated name counts once; a module without a toolset in
/// the table is skipped.
pub(crate) fn kept_groups(toolkits: &[String], modules: &[String]) -> Vec<String> {
    let mut groups: Vec<String> = Vec::with_capacity(toolkits.len() + modules.len());
    let mut push = |name: &str| {
        if !groups.iter().any(|group| group == name) {
            groups.push(name.to_owned());
        }
    };
    for toolkit in toolkits {
        push(toolkit);
    }
    for module in modules {
        if let Some((_, toolset)) = MODULE_TOOLSETS.iter().find(|(name, _)| name == module) {
            push(toolset);
        }
    }
    groups
}

#[cfg(test)]
mod tests {
    use super::*;

    fn owned(names: &[&str]) -> Vec<String> {
        names.iter().map(|name| (*name).to_owned()).collect()
    }

    #[test]
    fn toolkits_come_first_then_modules_in_the_stored_order() {
        let groups = kept_groups(
            &owned(&["second", "first"]),
            &owned(&["attachments", "planner"]),
        );
        assert_eq!(
            groups,
            owned(&["second", "first", "elitea_attachments", "planner"])
        );
    }

    #[test]
    fn a_repeat_counts_once_and_an_unknown_module_is_skipped() {
        let groups = kept_groups(
            &owned(&["jira", "jira"]),
            &owned(&["planner", "planner", "lazy_tools_mode", "unheard_of"]),
        );
        assert_eq!(groups, owned(&["jira", "planner"]));
    }

    #[test]
    fn nothing_kept_is_no_groups() {
        assert_eq!(kept_groups(&[], &[]).len(), 0);
    }
}
