//! The `outlook` toolkit type's entry of elitea-main's
//! `rust_only_toolkit_tools.json` (`new_types`). The type is newer than the
//! SDK snapshot Main pins, so this crate owns its catalogue schema.
//!
//! `catalogue.json` is the SDK's settings schema and the argument schema of
//! its twelve tools, as pydantic emits them; Main compares it with the
//! captured upstream fixture (`testdata/sdk-fixtures/outlook.json`). The
//! platform adds the `access` setting, which comes from the shared contract
//! (`toolkits::toolkit_access`), and the arguments that name a message to the
//! person who approves a change (`microsoft_delegated::named`): `subject` for
//! a reply, a move and a delete, and `to` for a reply. The tools read their arguments with the same
//! schemas, so the catalogue and the worker cannot disagree.

use std::sync::OnceLock;

use serde_json::Value;

const ENTRY: &str = include_str!("catalogue.json");

/// One tool's argument schema, as the entry declares it.
pub(super) fn tool_args_schema(tool: &str) -> Option<Value> {
    static PARSED: OnceLock<Option<Value>> = OnceLock::new();
    PARSED
        .get_or_init(|| serde_json::from_str(ENTRY).ok())
        .as_ref()?
        .get("args_schemas")?
        .get(tool)
        .cloned()
}

#[cfg(test)]
pub(crate) fn outlook_type_entry() -> Value {
    let mut entry: Value = serde_json::from_str(ENTRY).expect("the entry is valid JSON");
    entry["settings"]["properties"]["access"] =
        crate::toolkits::toolkit_access::settings_property("outlook")
            .expect("outlook has access rules");
    entry
}
