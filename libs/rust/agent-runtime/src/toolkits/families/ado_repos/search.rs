//! `search_code`: code search in one repository through the Azure DevOps
//! Search service (#2282; upstream `tools/ado/repos/repos_wrapper.py`).
//!
//! The answer is one summary per file (project, repository, path, branch, how
//! many matches) with at most three short snippets, never a whole file: the
//! model follows up with `read_file`. The service names where a match is by
//! character offset; when it supplies no snippet, the file is read at the
//! matched commit and cut around the matched lines, for the first five files
//! of the window.

use serde_json::{Map, Value, json};

use crate::toolkits::families::ado::client::{AdoClientError, bounded_output, invalid_response};
use crate::toolkits::families::ado::search::{
    Paging, SearchAnswer, Window, describe_info_code, fetch,
};

use super::client::AdoReposClient;

pub(super) const PAGING: Paging = Paging {
    default_top: 5,
    max_top: 1_000,
    max_skip: 1_000,
    empty_window_stride: None,
};
const FILTER_NOT_INDEXED: &str =
    "Only branches listed under Searchable branches are indexed; check the branch filter.";
const SNIPPET_CONTEXT_LINES: usize = 2;
const MAX_SNIPPETS_PER_FILE: usize = 3;
const MAX_SNIPPET_CHARS: usize = 400;
const MAX_FILES_FETCHED_FOR_SNIPPETS: usize = PAGING.default_top;

/// The arguments of one `search_code` call.
pub(crate) struct SearchCode<'a> {
    pub(crate) query: &'a str,
    pub(crate) branch: Option<&'a str>,
    pub(crate) path: Option<&'a str>,
    pub(crate) top: Option<i64>,
    pub(crate) skip: Option<i64>,
    pub(crate) include_snippets: bool,
}

/// Where the snippets of a result are read from: the matched commit and the
/// character offsets of the matches.
struct SnippetSource {
    change_id: Option<String>,
    offsets: Vec<usize>,
}

/// A result whose snippets are read from the file.
struct AwaitingRead {
    entry: usize,
    change_id: Option<String>,
    path: String,
    offsets: Vec<usize>,
}

/// An inline `path:` token for a glob path, or nothing for a literal one: the
/// `Path` filter matches values literally, so `*` and `?` only act as
/// wildcards when the query parser reads them.
fn inline_path_filter(path: Option<&str>) -> Option<String> {
    let path = path.filter(|path| path.contains(['*', '?']))?;
    let pattern = path.trim_start_matches('/');
    Some(if pattern.chars().any(char::is_whitespace) {
        format!("path:\"{pattern}\"")
    } else {
        format!("path:{pattern}")
    })
}

fn truncated_chars(text: &str, limit: usize) -> String {
    text.chars().take(limit).collect()
}

/// Up to three snippets around the matched offsets of `content`.
pub(in crate::toolkits) fn build_snippets(content: &str, offsets: &[usize]) -> Vec<Value> {
    let mut lines: Vec<&str> = Vec::new();
    let mut starts: Vec<usize> = Vec::new();
    let mut length = 0_usize;
    for line in content.split_inclusive('\n') {
        starts.push(length);
        length += line.chars().count();
        lines.push(line.trim_end_matches(['\r', '\n']));
    }
    let mut snippets = Vec::new();
    let mut seen: Vec<usize> = Vec::new();
    for offset in offsets {
        if *offset >= length {
            continue;
        }
        let index = starts
            .partition_point(|start| start <= offset)
            .saturating_sub(1);
        if seen.contains(&index) {
            continue;
        }
        seen.push(index);
        let first = index.saturating_sub(SNIPPET_CONTEXT_LINES);
        let last = (index + SNIPPET_CONTEXT_LINES + 1).min(lines.len());
        snippets.push(json!({
            "line": index + 1,
            "snippet": truncated_chars(&lines[first..last].join("\n"), MAX_SNIPPET_CHARS),
        }));
        if snippets.len() >= MAX_SNIPPETS_PER_FILE {
            break;
        }
    }
    snippets
}

fn name_of(result: &Value, key: &str) -> Option<String> {
    result
        .get(key)
        .and_then(|value| value.get("name"))
        .and_then(Value::as_str)
        .map(ToOwned::to_owned)
}

/// The snippets the service itself supplied for the content matches.
fn supplied_snippets(content_hits: &[Value]) -> Vec<Value> {
    content_hits
        .iter()
        .filter_map(|hit| {
            let snippet = hit.get("codeSnippet").and_then(Value::as_str)?;
            Some(json!({
                "line": hit.get("line").cloned().unwrap_or(Value::Null),
                "snippet": truncated_chars(snippet, MAX_SNIPPET_CHARS),
            }))
        })
        .take(MAX_SNIPPETS_PER_FILE)
        .collect()
}

impl AdoReposClient {
    /// The name of the repository of this call: the Search service filters
    /// by name, and the call may name it by id.
    async fn repository_name(&self) -> Result<String, AdoClientError> {
        let segments = ["git", "repositories", self.repository_id.as_ref()];
        let details = self
            .ado
            .json(Self::repository_request(&segments), false)
            .await?;
        details
            .get("name")
            .and_then(Value::as_str)
            .map(ToOwned::to_owned)
            .ok_or_else(invalid_response)
    }

    /// The summary of one result, and whether its snippets wait for a read.
    fn code_entry(
        &self,
        result: &Value,
        repository: &str,
        include_snippets: bool,
    ) -> (Map<String, Value>, Option<SnippetSource>) {
        let matches = result.get("matches").and_then(Value::as_object);
        let content_hits: Vec<Value> = matches
            .and_then(|matches| matches.get("content"))
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default();
        let version = result
            .get("versions")
            .and_then(Value::as_array)
            .and_then(|versions| versions.first());
        let mut entry = Map::new();
        entry.insert(
            "project".to_owned(),
            json!(name_of(result, "project").unwrap_or_else(|| self.ado.project().to_owned())),
        );
        entry.insert(
            "repository".to_owned(),
            json!(name_of(result, "repository").unwrap_or_else(|| repository.to_owned())),
        );
        entry.insert(
            "path".to_owned(),
            result.get("path").cloned().unwrap_or_default(),
        );
        entry.insert(
            "file_name".to_owned(),
            result.get("fileName").cloned().unwrap_or_default(),
        );
        entry.insert(
            "branch".to_owned(),
            version
                .and_then(|version| version.get("branchName"))
                .cloned()
                .unwrap_or_default(),
        );
        entry.insert("match_count".to_owned(), json!(content_hits.len()));
        if content_hits.is_empty() {
            let mut fields: Vec<&str> = matches
                .into_iter()
                .flatten()
                .filter(|(_, hits)| hits.as_array().is_some_and(|hits| !hits.is_empty()))
                .map(|(field, _)| field.as_str())
                .collect();
            fields.sort_unstable();
            if fields.is_empty() {
                fields.push("unknown");
            }
            entry.insert("matched_on".to_owned(), json!(fields));
            return (entry, None);
        }
        if !include_snippets {
            return (entry, None);
        }
        let supplied = supplied_snippets(&content_hits);
        if !supplied.is_empty() {
            entry.insert("snippets".to_owned(), Value::Array(supplied));
            return (entry, None);
        }
        let change_id = version
            .and_then(|version| version.get("changeId"))
            .and_then(Value::as_str)
            .map(ToOwned::to_owned);
        let offsets = content_hits
            .iter()
            .filter_map(|hit| hit.get("charOffset").and_then(Value::as_u64))
            .filter_map(|offset| usize::try_from(offset).ok())
            .collect();
        (entry, Some(SnippetSource { change_id, offsets }))
    }

    /// Read the first files that wait for snippets and cut the snippets out.
    /// A file that cannot be read is listed without snippets, as upstream.
    async fn resolve_snippets(&self, entries: &mut [Value], waiting: &[AwaitingRead]) -> usize {
        let readable = waiting.iter().take(MAX_FILES_FETCHED_FOR_SNIPPETS);
        for file in readable {
            let Some(change_id) = file.change_id.as_deref() else {
                continue;
            };
            if file.offsets.is_empty() {
                continue;
            }
            let Ok(content) = self.item_text(&file.path, change_id, "commit").await else {
                continue;
            };
            let snippets = build_snippets(&content, &file.offsets);
            if !snippets.is_empty() {
                entries[file.entry]["snippets"] = Value::Array(snippets);
            }
        }
        waiting.len().saturating_sub(MAX_FILES_FETCHED_FOR_SNIPPETS)
    }

    /// `search_code`: the files of this repository that match `query`.
    pub(crate) async fn search_code(
        &self,
        request: &SearchCode<'_>,
    ) -> Result<Value, AdoClientError> {
        if request.query.trim().is_empty() {
            return Err(AdoClientError::refused(
                "Search query cannot be empty. Provide text to search for.",
            ));
        }
        let (top, skip) = PAGING.clamp(request.top, request.skip);
        let repository = self.repository_name().await?;
        let mut filters = Map::new();
        filters.insert("Project".to_owned(), json!([self.ado.project()]));
        filters.insert("Repository".to_owned(), json!([repository]));
        if let Some(branch) = request.branch.filter(|branch| !branch.is_empty()) {
            filters.insert("Branch".to_owned(), json!([branch]));
        }
        let mut search_text = request.query.to_owned();
        if let Some(inline) = inline_path_filter(request.path) {
            search_text = format!("({}) {inline}", request.query);
        } else if let Some(path) = request.path.filter(|path| !path.is_empty()) {
            filters.insert("Path".to_owned(), json!([path]));
        }
        let response = fetch(
            &self.ado,
            "codesearchresults",
            json!({
                "searchText": search_text,
                "filters": filters,
                "$top": top,
                "$skip": skip,
                "includeSnippet": request.include_snippets,
            }),
        )
        .await?;
        let answer = SearchAnswer::parse(&response);
        let mut entries = Vec::with_capacity(answer.results.len());
        let mut waiting = Vec::new();
        for result in &answer.results {
            let (entry, pending) = self.code_entry(result, &repository, request.include_snippets);
            if let Some(source) = pending {
                waiting.push(AwaitingRead {
                    entry: entries.len(),
                    change_id: source.change_id,
                    path: result
                        .get("path")
                        .and_then(Value::as_str)
                        .unwrap_or_default()
                        .to_owned(),
                    offsets: source.offsets,
                });
            }
            entries.push(Value::Object(entry));
        }
        let denied = self.resolve_snippets(&mut entries, &waiting).await;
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
    if returned == 0 && window.matches_withheld_by_permissions {
        warnings.push("No readable matches. Azure DevOps grants code read permission per repository rather than per file or branch, and this search is scoped to a single repository, so the current token can reach none of the counted matches. Paging further will not surface them; use a token that can read this repository.".to_owned());
    } else if returned == 0 {
        warnings.push("No matches. Azure DevOps only indexes the repository default branch unless extra branches are added under Project Settings > Repositories > Options > Searchable branches, and it never indexes forked repositories. Code type filters such as 'class:' or 'def:' only apply to C#, C, C++, Java and VB.NET files.".to_owned());
    }
    if denied > 0 {
        warnings.push(format!(
            "Snippets were resolved for the first {MAX_FILES_FETCHED_FOR_SNIPPETS} files; {denied} further result(s) list metadata alone."
        ));
    }
    warnings
}
