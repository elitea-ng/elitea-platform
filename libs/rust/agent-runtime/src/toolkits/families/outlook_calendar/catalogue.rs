//! The `outlook_calendar` toolkit type's entry of elitea-main's
//! `rust_only_toolkit_tools.json` (`new_types`), authored here: the SDK has no
//! such type, so there is no upstream schema to compare it with. The `access`
//! setting comes from the shared contract (`toolkits::toolkit_access`). The
//! tools read their arguments with the same schemas, so the catalogue and the
//! worker cannot disagree.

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
pub(crate) fn outlook_calendar_type_entry() -> Value {
    let mut entry: Value = serde_json::from_str(ENTRY).expect("the entry is valid JSON");
    entry["settings"]["properties"]["access"] =
        crate::toolkits::toolkit_access::settings_property("outlook_calendar")
            .expect("outlook_calendar has access rules");
    entry
}
