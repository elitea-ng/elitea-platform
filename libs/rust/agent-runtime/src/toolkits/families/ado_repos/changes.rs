//! The changed files of one pull request: how many one call reads, filters,
//! the window an agent asks for, and the answer that says what was cut (#4536).
//!
//! `GET .../iterations/{id}/changes` returns 100 changes unless `$top` is set
//! (maximum 2000) and names the next page with `nextSkip`/`nextTop`; both are
//! zero when there are no more (Microsoft Learn, "Pull Request Iteration
//! Changes - Get", api-version 7.0).

use serde_json::Value;

use crate::toolkits::families::ado::client::{
    AdoClientError, bounded_output, invalid_response, resource_exhausted,
};
use crate::toolkits::families::ado::format::python_json_string;

/// The largest `$top` the API accepts.
pub(crate) const PAGE_SIZE: usize = 2_000;
/// Changes read from the server for one call. A pull request with more is
/// reported as "more than this", never listed past it.
pub(crate) const MAX_CHANGES_READ: usize = 5_000;
/// Pages one call may read: a server that keeps answering is not followed.
const MAX_PAGES: usize = 8;
/// Files one call diffs. Reading the base and the target of each is the
/// expensive part, so this is also the largest `max_files` with diffs.
pub(crate) const MAX_DIFF_FILES: usize = 100;
/// Paths one call lists without content.
const DEFAULT_PATH_FILES: usize = 1_000;
/// Serialized bytes the files of one answer may take, below the output cap.
const LISTING_BUDGET_BYTES: usize = 450_000;
const MAX_FILTER_ITEMS: usize = 32;

/// The arguments of `list_pull_request_files` beyond the pull request id.
#[derive(Clone, Debug, Default)]
pub(crate) struct ChangeOptions {
    /// Whether the call named any option; none keeps the answer of old.
    pub(crate) explicit: bool,
    pub(crate) paths_only: bool,
    pub(crate) max_files: Option<usize>,
    pub(crate) offset: usize,
    pub(crate) name_filter: Option<String>,
    pub(crate) change_types: Vec<String>,
}

/// What the server listed: `(path, changeType)` in server order.
pub(crate) struct ChangeList {
    pub(crate) changes: Vec<(String, String)>,
    /// The server had more than `MAX_CHANGES_READ`: `changes.len()` is a floor.
    pub(crate) lower_bound: bool,
}

/// One page of the answer: `next_skip` is zero at the end.
pub(crate) struct ChangePage {
    pub(crate) changes: Vec<(String, String)>,
    pub(crate) next_skip: usize,
    pub(crate) next_top: usize,
}

pub(crate) fn parse_page(body: &Value) -> Result<ChangePage, AdoClientError> {
    let entries = match body.get("changeEntries") {
        None | Some(Value::Null) => &[][..],
        Some(Value::Array(entries)) => entries.as_slice(),
        Some(_) => return Err(invalid_response()),
    };
    let mut changes = Vec::with_capacity(entries.len());
    for change in entries {
        let path = change
            .get("item")
            .and_then(|item| item.get("path"))
            .and_then(Value::as_str)
            .ok_or_else(invalid_response)?;
        let change_type = change
            .get("changeType")
            .and_then(Value::as_str)
            .ok_or_else(invalid_response)?;
        changes.push((path.to_owned(), change_type.to_owned()));
    }
    let number = |name: &str| match body.get(name) {
        None | Some(Value::Null) => Ok(0),
        Some(value) => value
            .as_u64()
            .and_then(|value| usize::try_from(value).ok())
            .ok_or_else(invalid_response),
    };
    Ok(ChangePage {
        changes,
        next_skip: number("nextSkip")?,
        next_top: number("nextTop")?,
    })
}

/// What to ask for after `page`, which was read at `skip`; `None` at the end
/// or at the ceiling. An answer that cannot move forward is an error: a
/// partial list that looks complete is worse than none.
pub(crate) enum Next {
    Done,
    Ceiling,
    Page { skip: usize, top: usize },
}

pub(crate) fn next_request(
    collected: usize,
    pages_read: usize,
    skip: usize,
    page: &ChangePage,
) -> Result<Next, AdoClientError> {
    if page.next_skip == 0 {
        return Ok(Next::Done);
    }
    // A repeated or backwards `nextSkip` would read the same page again; an
    // empty page with more to come would never end.
    if page.next_skip <= skip || page.changes.is_empty() {
        return Err(invalid_response());
    }
    if collected >= MAX_CHANGES_READ {
        return Ok(Next::Ceiling);
    }
    if pages_read >= MAX_PAGES {
        return Err(invalid_response());
    }
    let top = if (1..=PAGE_SIZE).contains(&page.next_top) {
        page.next_top
    } else {
        PAGE_SIZE
    };
    Ok(Next::Page {
        skip: page.next_skip,
        top,
    })
}

/// Cut a list over the ceiling; true when files were dropped.
pub(crate) fn apply_ceiling(changes: &mut Vec<(String, String)>) -> bool {
    if changes.len() > MAX_CHANGES_READ {
        changes.truncate(MAX_CHANGES_READ);
        return true;
    }
    false
}

/// `changeType` is a flag enum the API writes as `edit, rename`.
fn change_type_matches(change_type: &str, wanted: &[String]) -> bool {
    wanted.is_empty()
        || change_type.split(',').map(str::trim).any(|part| {
            wanted
                .iter()
                .any(|wanted| wanted.eq_ignore_ascii_case(part))
        })
}

/// Case-insensitive substring of the path: no pattern language, so no name
/// can make a filter expensive.
fn name_matches(path: &str, needle_lower: Option<&str>) -> bool {
    needle_lower.is_none_or(|needle| path.to_lowercase().contains(needle))
}

pub(crate) fn normalized_change_types(values: Vec<String>) -> Option<Vec<String>> {
    if values.len() > MAX_FILTER_ITEMS {
        return None;
    }
    Some(
        values
            .into_iter()
            .map(|value| value.trim().to_owned())
            .filter(|value| !value.is_empty())
            .collect(),
    )
}

/// The window one call reads content for, after filtering.
pub(crate) struct Selection {
    pub(crate) matching: Vec<(String, String)>,
    pub(crate) start: usize,
    pub(crate) end: usize,
    /// `max_files` was asked above the limit and lowered.
    pub(crate) clamped_to: Option<usize>,
}

pub(crate) fn select(changes: &[(String, String)], options: &ChangeOptions) -> Selection {
    let needle = options
        .name_filter
        .as_deref()
        .map(str::to_lowercase)
        .filter(|needle| !needle.is_empty());
    let matching: Vec<(String, String)> = changes
        .iter()
        .filter(|(path, change_type)| {
            name_matches(path, needle.as_deref())
                && change_type_matches(change_type, &options.change_types)
        })
        .cloned()
        .collect();
    let (default, ceiling) = if options.paths_only {
        (DEFAULT_PATH_FILES, MAX_CHANGES_READ)
    } else {
        (MAX_DIFF_FILES, MAX_DIFF_FILES)
    };
    let wanted = options.max_files.unwrap_or(default);
    let limit = wanted.min(ceiling);
    let clamped_to = (wanted > ceiling).then_some(ceiling);
    let start = options.offset.min(matching.len());
    let end = start.saturating_add(limit).min(matching.len());
    Selection {
        matching,
        start,
        end,
        clamped_to,
    }
}

/// `{"path": .., "diff": ..}` as the SDK's `json.dumps` writes it.
pub(crate) fn diff_entry(path: &str, diff: &str) -> String {
    format!(
        "{{\"path\": {}, \"diff\": {}}}",
        python_json_string(path),
        python_json_string(diff)
    )
}

pub(crate) fn path_entry(path: &str, change_type: &str) -> String {
    format!(
        "{{\"path\": {}, \"change_type\": {}}}",
        python_json_string(path),
        python_json_string(change_type)
    )
}

/// Bytes an entry takes once the answer is encoded as one JSON string.
fn encoded_len(entry: &str) -> usize {
    serde_json::to_string(entry).map_or(usize::MAX, |encoded| encoded.len())
}

pub(crate) struct Listing<'a> {
    pub(crate) options: &'a ChangeOptions,
    pub(crate) list: &'a ChangeList,
    pub(crate) selection: &'a Selection,
    /// The rendered entries of `selection.start..`, in order.
    pub(crate) entries: Vec<String>,
}

/// The answer. The list of old (`[{path, diff}]`) stays byte for byte when no
/// option was named and the whole pull request is in it; every other answer
/// is an object that says how many files there are, how many came back and
/// how to ask for the next part.
pub(crate) fn render(listing: &Listing<'_>) -> Result<Value, AdoClientError> {
    let Listing {
        options,
        list,
        selection,
        entries,
    } = listing;
    let mut body = String::new();
    let mut used = 0usize;
    let mut written = 0usize;
    for entry in entries {
        let size = encoded_len(entry).saturating_add(2);
        if written > 0 && used.saturating_add(size) > LISTING_BUDGET_BYTES {
            break;
        }
        if written > 0 {
            body.push_str(", ");
        }
        body.push_str(entry);
        used = used.saturating_add(size);
        written += 1;
    }
    let matching = selection.matching.len();
    let end = selection.start + written;
    let complete = end == matching && selection.start == 0 && !list.lower_bound;
    if !options.explicit && complete {
        return bounded_output(Value::String(format!("[{body}]")));
    }
    let total = list.changes.len();
    let mut notes: Vec<String> = Vec::new();
    if list.lower_bound {
        notes.push(format!(
            "This pull request has more than {MAX_CHANGES_READ} changed files. The tool lists at most {MAX_CHANGES_READ}, so total_files is a lower bound and the files after them cannot be read here."
        ));
    }
    if let Some(limit) = selection.clamped_to {
        notes.push(format!(
            "max_files was lowered to {limit}, the most one call returns{}.",
            if options.paths_only {
                ""
            } else {
                " with diffs (paths_only has a higher limit)"
            }
        ));
    }
    if selection.start >= matching && matching > 0 {
        notes.push(format!(
            "offset {} is past the end: {matching} files match.",
            options.offset
        ));
    } else if written < entries.len() {
        notes.push("The answer was cut at its size limit before max_files.".to_owned());
    }
    let next_offset = (end < matching).then_some(end);
    if let Some(next) = next_offset {
        notes.push(format!(
            "Showing files {}-{end} of {matching}. Call again with offset={next} for the next part.",
            selection.start + 1
        ));
    }
    let number = |value: usize| Value::from(u64::try_from(value).unwrap_or(u64::MAX));
    let mut head = serde_json::Map::new();
    head.insert("total_files".to_owned(), number(total));
    head.insert(
        "total_is_lower_bound".to_owned(),
        Value::Bool(list.lower_bound),
    );
    head.insert("matching_files".to_owned(), number(matching));
    head.insert("offset".to_owned(), number(selection.start));
    head.insert("returned".to_owned(), number(written));
    head.insert(
        "next_offset".to_owned(),
        next_offset.map_or(Value::Null, number),
    );
    head.insert(
        "notes".to_owned(),
        Value::Array(notes.into_iter().map(Value::String).collect()),
    );
    let head = serde_json::to_string(&Value::Object(head)).map_err(|_| invalid_response())?;
    // Reopen the object to put the files last, in the order they were listed.
    let Some(head) = head.strip_suffix('}') else {
        return Err(resource_exhausted());
    };
    bounded_output(Value::String(format!("{head}, \"files\": [{body}]}}")))
}
