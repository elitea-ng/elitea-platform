//! The optional `project_id` of a qTest tool call: the call runs in that
//! project, and the toolkit's configured project is the default.

use std::sync::Arc;

use async_trait::async_trait;
use serde_json::{Map, Value, json};
use tokio::sync::Mutex;

use super::client::{QtestApi, QtestCall, QtestClientError, QtestHttpResponse};
use super::tools::{Failure, Qtest, invalid_arguments};

/// `_EMPTY_PROJECT_PLACEHOLDERS`: spellings of "not set" a model fills in.
const EMPTY_PROJECT_PLACEHOLDERS: [&str; 5] = ["null", "none", "nil", "undefined", "n/a"];

/// The toolkit's client with every request sent to one other project.
struct InProject {
    inner: Arc<dyn QtestApi>,
    project: u64,
}

#[async_trait]
impl QtestApi for InProject {
    async fn exchange(&self, call: QtestCall<'_>) -> Result<QtestHttpResponse, QtestClientError> {
        self.inner.exchange(call.in_project(self.project)).await
    }

    async fn upload(
        &self,
        project: Option<u64>,
        path: &str,
        file_name: &str,
        content_type: &str,
        bytes: Vec<u8>,
    ) -> Result<Value, QtestClientError> {
        self.inner
            .upload(
                Some(project.unwrap_or(self.project)),
                path,
                file_name,
                content_type,
                bytes,
            )
            .await
    }
}

impl Qtest {
    /// The state of a call that runs in `project`. Its field and module
    /// caches are its own: the toolkit's belong to the configured project.
    pub(super) fn in_project(&self, project: u64) -> Self {
        Self {
            client: Arc::new(InProject {
                inner: Arc::clone(&self.client),
                project,
            }),
            project_id: project,
            shown_results: self.shown_results,
            attachments: self.attachments.clone(),
            fields: Mutex::new(None),
            modules: Mutex::new(None),
        }
    }
}

/// A `project_id` argument that is not a project number.
pub(in crate::toolkits) struct Unreadable;

/// The project a call names, read as [`call_project`] reads it, for the
/// toolkit's target list (`toolkits::target_scope`): `None` is a call that
/// names none, so the toolkit's project is the default.
pub(in crate::toolkits) fn requested_project(
    arguments: &Map<String, Value>,
) -> Result<Option<u64>, Unreadable> {
    call_project(arguments).map_err(|_| Unreadable)
}

/// `ProjectIdArg` and `_resolve_project_id`: the call's project, or none for
/// the toolkit's. A quoted number and a placeholder are read as the SDK reads
/// them; anything else that is not a positive whole number is refused in the
/// tool's own words.
pub(super) fn call_project(arguments: &Map<String, Value>) -> Result<Option<u64>, Failure> {
    let candidate = match arguments.get("project_id") {
        None | Some(Value::Null) => return Ok(None),
        Some(Value::String(text)) => {
            let text = text
                .trim()
                .trim_matches(|character| matches!(character, '\'' | '"'))
                .trim();
            if text.is_empty() || EMPTY_PROJECT_PLACEHOLDERS.contains(&text.to_lowercase().as_str())
            {
                return Ok(None);
            }
            text.to_owned()
        }
        Some(Value::Number(number)) => number.to_string(),
        Some(_) => return Err(Failure::Adk(invalid_arguments())),
    };
    match candidate.parse::<u64>() {
        Ok(project) if project > 0 => Ok(Some(project)),
        _ => Err(Failure::Message(format!(
            "QTest project id must be a positive number, got '{candidate}'."
        ))),
    }
}

/// The page size of the project list, and how many projects it keeps.
const PROJECT_PAGE_SIZE: usize = 100;
const MAX_LISTED_PROJECTS: usize = 1_000;

impl Qtest {
    /// `list_projects`: `GET /api/v3/projects`, page by page. Each project is
    /// listed once, with its `target`: its number as text, which is what a
    /// call passes as `project_id` and an allowed list is written in.
    pub(super) async fn list_projects(
        &self,
        arguments: &Map<String, Value>,
    ) -> Result<Value, Failure> {
        if !arguments.is_empty() {
            return Err(Failure::Adk(invalid_arguments()));
        }
        let mut listed: Vec<Value> = Vec::new();
        let mut seen: Vec<u64> = Vec::new();
        for page in 1..=MAX_LISTED_PROJECTS / PROJECT_PAGE_SIZE {
            let response = self
                .call(
                    QtestCall::account("projects")
                        .query("pageSize", PROJECT_PAGE_SIZE.to_string())
                        .query("page", page.to_string()),
                )
                .await?;
            let projects = response
                .as_array()
                .ok_or_else(|| Failure::Adk(super::client::invalid_response().into_adk()))?;
            let before = listed.len();
            for project in projects {
                let Some(id) = project.get("id").and_then(Value::as_u64) else {
                    continue;
                };
                if seen.contains(&id) {
                    continue;
                }
                seen.push(id);
                listed.push(json!({
                    "target": id.to_string(),
                    "id": id,
                    "name": project.get("name").and_then(Value::as_str),
                    "description": project.get("description").and_then(Value::as_str),
                }));
            }
            // A short page is the last; a page with nothing new means the
            // server ignored the page number.
            if projects.len() < PROJECT_PAGE_SIZE || listed.len() == before {
                break;
            }
        }
        listed.truncate(MAX_LISTED_PROJECTS);
        Ok(Value::Array(listed))
    }
}
