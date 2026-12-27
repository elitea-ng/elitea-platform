//! The list of allowed projects of an Azure DevOps Boards toolkit, applied to
//! what a call reaches by work item id and by WIQL (ADR-0044 amendment 2,
//! #4650).
//!
//! The resolver of `toolkits::target_scope` judges the project a call names.
//! A work item id names no project: Azure DevOps answers it from any project
//! of the organization the credential reaches, and a WIQL query may name
//! projects of its own. So with a list, the project of every work item a call
//! reads, changes or links is read first and judged by the same list, with the
//! same refusal. A project that cannot be read is a project that is not on the
//! list. Without a list nothing here runs and every call is as it was.

use serde_json::Value;

use crate::toolkits::families::ado::client::AdoRequest;
use crate::toolkits::families::ado::work_items::WORK_ITEMS_API;

use super::client::AdoBoardsClient;

/// The field that holds the project of a work item.
const PROJECT_FIELD: &str = "System.TeamProject";
/// The fields that move a work item into a project: the project itself and
/// the area and iteration paths, which start with the project name. The ids
/// of an area and an iteration name no project, so with a list they are
/// refused: the path says the same thing.
const TREE_FIELDS: [&str; 5] = [
    PROJECT_FIELD,
    "System.AreaPath",
    "System.IterationPath",
    "System.AreaId",
    "System.IterationId",
];

impl AdoBoardsClient {
    /// The project of a work item, read from the organization (not through
    /// the project of the toolkit). `None` when it cannot be read, for any
    /// reason.
    async fn work_item_project(&self, id: u64) -> Option<String> {
        let id = id.to_string();
        let segments = ["wit", "workitems", id.as_str()];
        let request = AdoRequest::get(&segments, WORK_ITEMS_API)
            .query("fields", PROJECT_FIELD)
            .organization();
        let item = self.ado.json(request, false).await.ok()?;
        item.get("fields")?
            .get(PROJECT_FIELD)?
            .as_str()
            .map(str::to_owned)
    }

    /// Refuse the call unless every work item in `ids` lies in an allowed
    /// project. The check runs before the call reads or writes anything, and
    /// the refusal does not name the project of the work item.
    pub(super) async fn require_work_items(&self, ids: &[u64]) -> adk_core::Result<()> {
        let Some(scope) = &self.scope else {
            return Ok(());
        };
        let mut checked: Vec<u64> = Vec::with_capacity(ids.len());
        for id in ids {
            if checked.contains(id) {
                continue;
            }
            checked.push(*id);
            let allowed = self
                .work_item_project(*id)
                .await
                .is_some_and(|project| scope.allows_target(&project));
            if !allowed {
                return Err(scope.work_item_refusal().into_error());
            }
        }
        Ok(())
    }

    /// Refuse a create or an update that would put the work item into a
    /// project the list does not allow, by its project, area path or iteration
    /// path. JSON the tool cannot read is left to the tool, which sends
    /// nothing for it.
    pub(super) fn require_fields(&self, work_item_json: &str) -> adk_core::Result<()> {
        let Some(scope) = &self.scope else {
            return Ok(());
        };
        let Ok(Value::Object(document)) = serde_json::from_str::<Value>(work_item_json) else {
            return Ok(());
        };
        let Some(Value::Object(fields)) = document.get("fields") else {
            return Ok(());
        };
        for (name, value) in fields {
            if !TREE_FIELDS
                .iter()
                .any(|field| field.eq_ignore_ascii_case(name))
            {
                continue;
            }
            let allowed = value.as_str().is_some_and(|path| {
                let project = path.split('\\').next().unwrap_or_default();
                scope.allows_target(project.trim())
            });
            if !allowed {
                return Err(scope.work_item_refusal().into_error());
            }
        }
        Ok(())
    }

    /// The fields a WIQL search reads from each work item: the requested
    /// ones, and the project when a list has to judge each result.
    pub(super) fn fields_to_fetch(&self, fields: &[String]) -> Vec<String> {
        let mut requested = fields.to_vec();
        if self.scope.is_some()
            && !requested.is_empty()
            && !requested.iter().any(|field| field == PROJECT_FIELD)
        {
            requested.push(PROJECT_FIELD.to_owned());
        }
        requested
    }

    /// Whether a work item read for a search lies in an allowed project. A
    /// result that does not say its project is not returned.
    pub(super) fn work_item_in_scope(&self, item: &Value) -> bool {
        let Some(scope) = &self.scope else {
            return true;
        };
        item.get("fields")
            .and_then(|fields| fields.get(PROJECT_FIELD))
            .and_then(Value::as_str)
            .is_some_and(|project| scope.allows_target(project))
    }

    /// Whether a project name of a search result is allowed.
    pub(super) fn project_in_scope(&self, project: &str) -> bool {
        self.scope
            .as_ref()
            .is_none_or(|scope| scope.allows_target(project))
    }
}
