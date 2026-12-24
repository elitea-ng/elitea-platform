//! The projects of the organization, for the list tool of the project
//! families (`ado_boards`, `ado_wiki`, `ado_plans`; #4594).

use reqwest::Method;
use serde_json::{Map, Value, json};

use super::client::{AdoClient, AdoClientError, AdoRequest, AdoScope, bounded_output};

const PROJECTS_API: &str = "7.0";
/// One page of the provider's project list.
const PAGE_SIZE: usize = 100;
/// The most projects one answer carries; the provider's list is read page by
/// page up to this many.
const MAX_PROJECTS: usize = 1_000;
/// The most characters of a project's description in the answer.
const MAX_DESCRIPTION_CHARS: usize = 200;

/// The projects the credential reaches, each with its `target` (the name a
/// call passes as `project` and a list of allowed targets is written in).
///
/// # Errors
///
/// The provider's refusal or an answer that is not a project list.
pub(crate) async fn list_projects(client: &AdoClient) -> Result<Value, AdoClientError> {
    let segments = ["projects"];
    let mut targets: Vec<Value> = Vec::new();
    let mut skip = 0_usize;
    loop {
        let page = client
            .collection(
                AdoRequest::new(Method::GET, AdoScope::Organization, &segments, PROJECTS_API)
                    .query("$top", PAGE_SIZE.to_string())
                    .query("$skip", skip.to_string()),
            )
            .await?;
        let received = page.len();
        for project in &page {
            let Some(name) = project.get("name").and_then(Value::as_str) else {
                continue;
            };
            targets.push(project_entry(name, project));
        }
        skip += received;
        if received < PAGE_SIZE || targets.len() >= MAX_PROJECTS {
            break;
        }
    }
    targets.truncate(MAX_PROJECTS);
    bounded_output(Value::Array(targets))
}

fn project_entry(name: &str, project: &Value) -> Value {
    let mut entry = Map::new();
    entry.insert("target".to_owned(), json!(name));
    entry.insert("name".to_owned(), json!(name));
    if let Some(id) = project.get("id").and_then(Value::as_str) {
        entry.insert("id".to_owned(), json!(id));
    }
    if let Some(description) = project.get("description").and_then(Value::as_str) {
        let description: String = description.chars().take(MAX_DESCRIPTION_CHARS).collect();
        entry.insert("description".to_owned(), json!(description));
    }
    Value::Object(entry)
}
