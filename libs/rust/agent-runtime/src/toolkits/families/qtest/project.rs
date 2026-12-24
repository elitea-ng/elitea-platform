//! The optional `project_id` of a qTest tool call: the call runs in that
//! project, and the toolkit's configured project is the default.

use std::sync::Arc;

use async_trait::async_trait;
use serde_json::{Map, Value};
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
