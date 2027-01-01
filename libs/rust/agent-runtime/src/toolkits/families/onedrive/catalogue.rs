//! The `onedrive` toolkit type's entry of elitea-main's
//! `rust_only_toolkit_tools.json` (`new_types`), and the argument schemas,
//! which the tools read their arguments with. The `access` setting comes from
//! the shared contract (`toolkits::toolkit_access`).

use serde_json::{Value, json};

use crate::toolkits::families::microsoft_drive::tools::{FileTool, PathWords};

const PATHS: PathWords = PathWords {
    item: "Path of the file or folder from the top of the OneDrive, as list_files and search_files return it, e.g. 'Reports/plan.docx'. The tools that read also take the path of a shared file (shared:/...).",
    search_folder: "Folder to search in, e.g. 'Reports'. Leave it out to search the whole OneDrive.",
    new_folder: "Path of the new folder, e.g. 'Reports/2026'.",
    move_folder: "Path of the existing folder to move it to, or / for the top of the OneDrive. Leave it out to rename only.",
    copy_folder: "Path of the existing folder to copy it to, or / for the top of the OneDrive.",
};

/// The most text `upload_file` takes: the runtime refuses a longer argument.
const MAX_TEXT: usize = 64 * 1_024;

fn object(properties: &Value, required: &Value) -> Value {
    json!({
        "type": "object",
        "properties": properties,
        "required": required,
        "additionalProperties": false
    })
}

fn optional(description: &str, most: usize) -> Value {
    json!({"anyOf": [{"type": "string", "minLength": 1, "maxLength": most}, {"type": "null"}], "default": null, "description": description})
}

fn line(description: &str) -> Value {
    json!({"anyOf": [{"type": "integer", "minimum": 1}, {"type": "null"}], "default": null, "description": description})
}

/// One tool's argument schema.
pub(super) fn tool_args_schema(tool: &str) -> Option<Value> {
    if let Some(tool) = FileTool::ALL.into_iter().find(|file| file.name() == tool) {
        return Some(tool.schema(&PATHS));
    }
    let path = |description: &str| json!({"type": "string", "minLength": 1, "maxLength": 8192, "description": description});
    Some(match tool {
        "list_files" => object(
            &json!({
                "folder": optional("Folder to list, e.g. 'Reports', or the path of a shared folder. Leave it out for the top of the OneDrive.", 8_192),
                "limit": {"type": "integer", "minimum": 1, "maximum": 200, "default": 100, "description": "The most entries to return."}
            }),
            &json!([]),
        ),
        "search_shared_files" => object(
            &json!({
                "query": path("Words to look for in names and content."),
                "limit": {"type": "integer", "minimum": 1, "maximum": 50, "default": 20, "description": "The most results to return."}
            }),
            &json!(["query"]),
        ),
        "read_file" => object(
            &json!({
                "path": path(PATHS.item),
                "start_line": line("First line to return, from 1."),
                "end_line": line("Last line to return.")
            }),
            &json!(["path"]),
        ),
        "upload_file" => object(
            &json!({
                "folder": {"type": "string", "minLength": 1, "maxLength": 8192, "default": "/", "description": "Path of the existing folder to put the file in, or / for the top of the OneDrive."},
                "filepath": optional("File of the project to upload, as /{bucket}/{filename}. Give this or content.", 2_048),
                "content": optional("Text of the new file. Give this or filepath.", MAX_TEXT),
                "filename": optional("Name of the file in OneDrive, with its extension. Needed with content; with filepath, leave it out to keep the name.", 1_024),
                "replace": {"type": "boolean", "default": false, "description": "True takes the place of a file of that name. False refuses when one exists."}
            }),
            &json!([]),
        ),
        _ => return None,
    })
}

#[cfg(test)]
pub(crate) fn onedrive_type_entry() -> Value {
    let names = super::tools::served_tool_names();
    let schemas: serde_json::Map<String, Value> = names
        .iter()
        .map(|name| {
            (
                name.clone(),
                tool_args_schema(name).expect("every tool has a schema"),
            )
        })
        .collect();
    json!({
        "args_schemas": schemas,
        "metadata": {
            "categories": ["office"],
            "check_connection_supported": false,
            "extra_categories": ["microsoft", "cloud storage", "files", "documents"],
            "has_function_validators": false,
            "icon_url": "onedrive.svg",
            "label": "OneDrive"
        },
        "properties": {"outlook_configuration": {"configuration_types": ["outlook"]}},
        "settings": {
            "properties": {
                "access": crate::toolkits::toolkit_access::settings_property("onedrive")
                    .expect("onedrive has access rules"),
                "outlook_configuration": {
                    "$ref": "#/$defs/OutlookConfiguration",
                    "configuration_types": ["outlook"],
                    "description": "Select the credentials used to connect this toolkit to your OneDrive. It is the Outlook credential, with a file permission.\n\n**Project credentials** are shared with the project team.\n**Private credentials** are visible only to you."
                },
                "selected_tools": {
                    "default": [],
                    "items": {"enum": names, "type": "string"},
                    "title": "Selected Tools",
                    "type": "array"
                }
            },
            "required": ["outlook_configuration"],
            "title": "onedrive",
            "type": "object"
        }
    })
}
