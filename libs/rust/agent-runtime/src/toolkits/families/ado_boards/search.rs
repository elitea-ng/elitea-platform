//! `search_work_items_by_text`: free-text work item search through the Azure
//! DevOps Search service (#2282; upstream `tools/ado/work_item/ado_wrapper.py`).
//!
//! WIQL (`search_work_items`) answers a structured query; this answers
//! keywords, a phrase or a person's name, ranked by relevance, over the title,
//! description, acceptance criteria, tags, history and comments. One summary
//! per work item, never its body: the model follows up with `get_work_item`.

use serde_json::{Map, Value, json};

use crate::toolkits::families::ado::client::{AdoClientError, bounded_output};
use crate::toolkits::families::ado::search::{
    Paging, SearchAnswer, Window, describe_info_code, fetch,
};

use super::client::AdoBoardsClient;

pub(super) const PAGING: Paging = Paging {
    default_top: 5,
    max_top: 50,
    max_skip: 1_000,
    empty_window_stride: Some(50),
};
const FILTER_NOT_INDEXED: &str = "Check that the work item type, state, assignee or area path filtered on exists in this project.";
/// Highlights are attached to this many results of a window.
const MAX_HIGHLIGHTED_RESULTS: usize = 5;
const MAX_HIGHLIGHTS_PER_RESULT: usize = 3;
const MAX_HIGHLIGHT_CHARS: usize = 200;
const MAX_HITS_SCANNED: usize = 20;

/// The arguments of one `search_work_items_by_text` call.
pub(crate) struct SearchByText<'a> {
    pub(crate) query: &'a str,
    pub(crate) work_item_type: Option<Vec<String>>,
    pub(crate) state: Option<Vec<String>>,
    pub(crate) assigned_to: Option<Vec<String>>,
    pub(crate) area_path: Option<Vec<String>>,
    pub(crate) top: Option<i64>,
    pub(crate) skip: Option<i64>,
    pub(crate) include_highlights: bool,
}

/// The text of a highlighted fragment: the markup (`<highlighthit>`) removed,
/// each piece of text trimmed and the pieces joined by one space, as the
/// upstream toolkit reads it.
fn plain_text(markup: &str) -> String {
    let mut pieces: Vec<String> = Vec::new();
    let mut current = String::new();
    let mut in_tag = false;
    for character in markup.chars() {
        match (character, in_tag) {
            ('<', false) => {
                pieces.push(std::mem::take(&mut current));
                in_tag = true;
            }
            ('>', true) => in_tag = false,
            (other, false) => current.push(other),
            _ => {}
        }
    }
    pieces.push(current);
    pieces
        .iter()
        .map(|piece| piece.trim())
        .filter(|piece| !piece.is_empty())
        .map(|piece| {
            piece
                .replace("&lt;", "<")
                .replace("&gt;", ">")
                .replace("&quot;", "\"")
                .replace("&#39;", "'")
                .replace("&amp;", "&")
        })
        .collect::<Vec<_>>()
        .join(" ")
}

/// The first few distinct highlights of a result's hits. Azure DevOps answers
/// one hit per matched fragment, so a term that matches a field repeatedly
/// yields hits that read the same; the rendered text is what is compared.
fn distinct_highlights(hits: &[&Value]) -> Vec<Value> {
    let mut distinct: Vec<(String, String)> = Vec::new();
    for hit in hits.iter().take(MAX_HITS_SCANNED) {
        if distinct.len() >= MAX_HIGHLIGHTS_PER_RESULT {
            break;
        }
        let field = hit
            .get("fieldReferenceName")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned();
        let fragment = hit
            .get("highlights")
            .and_then(Value::as_array)
            .and_then(|highlights| highlights.first())
            .and_then(Value::as_str)
            .unwrap_or_default();
        let text: String = plain_text(fragment)
            .chars()
            .take(MAX_HIGHLIGHT_CHARS)
            .collect();
        if !distinct.contains(&(field.clone(), text.clone())) {
            distinct.push((field, text));
        }
    }
    distinct
        .into_iter()
        .map(|(field, text)| json!({"field": field, "text": text}))
        .collect()
}

/// A work item id as the model reads it: a number when the service sent
/// digits.
fn work_item_id(value: Option<&Value>) -> Value {
    match value {
        Some(Value::String(text))
            if !text.is_empty() && text.chars().all(|c| c.is_ascii_digit()) =>
        {
            text.parse::<u64>()
                .map_or_else(|_| json!(text), |id| json!(id))
        }
        Some(other) => other.clone(),
        None => Value::Null,
    }
}

fn filters(project: &str, request: &SearchByText<'_>) -> Value {
    let mut filters = Map::new();
    filters.insert("System.TeamProject".to_owned(), json!([project]));
    for (field, values) in [
        ("System.WorkItemType", &request.work_item_type),
        ("System.State", &request.state),
        ("System.AssignedTo", &request.assigned_to),
        ("System.AreaPath", &request.area_path),
    ] {
        if let Some(values) = values.as_ref().filter(|values| !values.is_empty()) {
            filters.insert(field.to_owned(), json!(values));
        }
    }
    Value::Object(filters)
}

impl AdoBoardsClient {
    /// The project a result says it lies in, else the toolkit's own.
    fn result_project<'a>(&'a self, result: &'a Value) -> &'a str {
        result
            .get("project")
            .and_then(|project| project.get("name"))
            .and_then(Value::as_str)
            .unwrap_or_else(|| self.ado.project())
    }

    /// One summary of a result, and whether its highlights were left out
    /// because the window's budget for them was spent.
    fn text_entry(
        &self,
        result: &Value,
        include_highlights: bool,
        highlighted: &mut usize,
    ) -> (Value, bool) {
        let fields: Map<String, Value> = result
            .get("fields")
            .and_then(Value::as_object)
            .into_iter()
            .flatten()
            .map(|(key, value)| (key.to_lowercase(), value.clone()))
            .collect();
        let id = work_item_id(fields.get("system.id"));
        let id_text = match &id {
            Value::Null => String::new(),
            Value::String(text) => text.clone(),
            other => other.to_string(),
        };
        let url = if id_text.is_empty() {
            result.get("url").cloned().unwrap_or(Value::Null)
        } else {
            json!(format!(
                "{}/_workitems/edit/{id_text}",
                self.ado.organization_text()
            ))
        };
        let project = self.result_project(result);
        let mut entry = json!({
            "id": id,
            "title": fields.get("system.title").cloned().unwrap_or(Value::Null),
            "type": fields.get("system.workitemtype").cloned().unwrap_or(Value::Null),
            "state": fields.get("system.state").cloned().unwrap_or(Value::Null),
            "project": project,
            "url": url,
        });
        if let Some(assignee) = fields
            .get("system.assignedto")
            .filter(|assignee| !assignee.is_null() && assignee.as_str() != Some(""))
        {
            entry["assigned_to"] = assignee.clone();
        }
        let mut denied = false;
        if include_highlights {
            let hits: Vec<&Value> = result
                .get("hits")
                .and_then(Value::as_array)
                .into_iter()
                .flatten()
                .filter(|hit| {
                    hit.get("highlights")
                        .and_then(Value::as_array)
                        .is_some_and(|highlights| !highlights.is_empty())
                })
                .collect();
            if !hits.is_empty() && *highlighted < MAX_HIGHLIGHTED_RESULTS {
                entry["highlights"] = Value::Array(distinct_highlights(&hits));
                *highlighted += 1;
            } else if !hits.is_empty() {
                denied = true;
            }
        }
        (entry, denied)
    }

    /// `search_work_items_by_text`: the work items of this project that match
    /// `query`, ranked by relevance.
    pub(crate) async fn search_work_items_by_text(
        &self,
        request: &SearchByText<'_>,
    ) -> Result<Value, AdoClientError> {
        if request.query.trim().is_empty() {
            return Err(AdoClientError::refused(
                "Search query cannot be empty. Provide text to search for.",
            ));
        }
        let (top, skip) = PAGING.clamp(request.top, request.skip);
        let response = fetch(
            &self.ado,
            "workitemsearchresults",
            json!({
                "searchText": request.query,
                "filters": filters(self.ado.project(), request),
                "$top": top,
                "$skip": skip,
            }),
        )
        .await?;
        let answer = SearchAnswer::parse(&response);
        let mut entries = Vec::with_capacity(answer.results.len());
        let mut highlighted = 0_usize;
        let mut denied = 0_usize;
        for result in &answer.results {
            // The search is bounded to the project of the call; a toolkit
            // with a list still returns only results of allowed projects.
            if !self.project_in_scope(self.result_project(result)) {
                continue;
            }
            let (entry, was_denied) =
                self.text_entry(result, request.include_highlights, &mut highlighted);
            denied += usize::from(was_denied);
            entries.push(entry);
        }
        let window = PAGING.describe_window(
            skip,
            top,
            answer.total_count,
            entries.len(),
            answer.info_code,
        );
        let warnings = warnings(&answer, &window, entries.len(), denied);
        let mut payload = Map::new();
        payload.insert("total_count".to_owned(), json!(answer.total_count));
        payload.insert("returned".to_owned(), json!(entries.len()));
        payload.insert("skip".to_owned(), json!(skip));
        payload.insert("truncated".to_owned(), json!(window.truncated));
        payload.insert("results".to_owned(), Value::Array(entries));
        if let Some(next) = window.next_skip {
            payload.insert("next_skip".to_owned(), json!(next));
        }
        if !warnings.is_empty() {
            payload.insert("warnings".to_owned(), json!(warnings));
        }
        bounded_output(Value::Object(payload))
    }
}

fn warnings(answer: &SearchAnswer, window: &Window, returned: usize, denied: usize) -> Vec<String> {
    let mut warnings = Vec::new();
    if let Some(code) = answer.info_code {
        warnings.push(describe_info_code(code, FILTER_NOT_INDEXED));
    }
    if window.truncated && window.paging_ceiling_reached {
        warnings.push(format!(
            "The paging limit of {} results has been reached; refine the query to reach the remaining matches.",
            PAGING.max_skip
        ));
    }
    if returned == 0 {
        warnings.push("No matches in this window. Work item search covers the configured project and indexes title, description, acceptance criteria, tags, history and comments - it does not read attachment contents. Filter values must match Azure DevOps exactly, for example a work item type of 'User Story' rather than 'story'. If a total_count above zero is reported with no results, the matches in this window are either not readable with the current token or already past the result set - continue with next_skip once, and refine the query when it does not come back or when a second window in a row comes back empty, which means the token cannot read these matches. Newly created or edited items can take a few minutes to appear in the index.".to_owned());
    }
    if denied > 0 {
        warnings.push(format!(
            "Highlights were attached to the first {MAX_HIGHLIGHTED_RESULTS} result(s); {denied} further result(s) list metadata alone. Lower top or refine the query to see why they matched."
        ));
    }
    warnings
}
