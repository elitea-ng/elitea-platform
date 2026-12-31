//! The `teams` toolkit type's entry of elitea-main's
//! `rust_only_toolkit_tools.json` (`new_types`, `docs/contributing/adding-types.md`).
//!
//! `catalogue.json` is the SDK's settings schema and the argument schemas of
//! its seven tools, as pydantic emits them. Main compares them with the
//! captured upstream fixture
//! (`runtimecomposition/testdata/sdk-fixtures/teams.json`). The Access setting
//! is this platform's own and comes from the shared access contract. So are
//! `team_name` and `channel_name`, and the descriptions of `chat`, `topic`,
//! `recipients` and `mentions`: they name the target of a send to the person who approves it.

use std::sync::LazyLock;

use serde_json::Value;

static ENTRY: LazyLock<Value> =
    LazyLock::new(|| serde_json::from_str(include_str!("catalogue.json")).unwrap_or_default());

/// One tool's argument schema. `None` only if the entry were not JSON, which
/// the family's tests pin.
pub(crate) fn tool_args_schema(tool: &str) -> Option<Value> {
    ENTRY.get("args_schemas")?.get(tool).cloned()
}

#[cfg(test)]
pub(crate) fn teams_type_entry() -> Value {
    let mut entry = ENTRY.clone();
    entry["settings"]["properties"]["access"] =
        crate::toolkits::toolkit_access::settings_property("teams")
            .expect("teams is in the access contract");
    entry
}
