//! The comment window of `get_issue` (#2284).
//!
//! The upstream tool returns the issue with a window of its comment thread:
//! at most [`COMMENT_WINDOW`] comments from `comments_offset`, each with its
//! body, author, creation time and address, and a note that names the offset
//! of the next window whenever more comments remain. A window is also cut
//! when its comments would not fit the result limit, so one long thread never
//! turns into an error.
//!
//! GitHub lists comments page by page (`per_page` 30, the window's size), so
//! an offset that is not a multiple of 30 spans two pages: the tail of one and
//! the head of the next.

use chrono::{DateTime, SecondsFormat};
use serde_json::{Map, Value};

use super::client::{GitHubClientError, invalid_response, resource_exhausted};
use super::pull_requests::author_association;

/// Comments in one window, and the `per_page` the thread is read with.
pub(super) const COMMENT_WINDOW: usize = 30;
/// Room kept free for the note and the fields added after the window.
const NOTE_RESERVE: usize = 512;
const MAX_COMMENT_BODY_BYTES: usize = 128 * 1_024;
const MAX_COMMENT_METADATA_BYTES: usize = 1_024;
const MAX_COMMENT_URL_BYTES: usize = 4 * 1_024;

/// The one-based page and the position inside it where the window starts.
pub(super) const fn window_page(offset: usize) -> (usize, usize) {
    (offset / COMMENT_WINDOW + 1, offset % COMMENT_WINDOW)
}

/// Whether the window reaches into the page after `first`.
pub(super) fn needs_next_page(first: &Value, in_page: usize) -> bool {
    in_page > 0
        && first
            .as_array()
            .is_some_and(|page| page.len() >= COMMENT_WINDOW)
}

/// The comments the window holds, and whether the thread ended inside them.
fn read_window(
    first: &Value,
    next: Option<&Value>,
    in_page: usize,
) -> Result<(Vec<Value>, bool), GitHubClientError> {
    let first = page_items(first)?;
    let mut ended = first.len() < COMMENT_WINDOW;
    let mut raw: Vec<&Value> = first.iter().skip(in_page).collect();
    if in_page > 0 && !ended {
        let next = page_items(next.ok_or_else(invalid_response)?)?;
        raw.extend(next.iter().take(in_page));
        ended = next.len() <= in_page;
    }
    let comments = raw
        .into_iter()
        .map(project_comment)
        .collect::<Result<Vec<_>, _>>()?;
    Ok((comments, ended))
}

fn page_items(page: &Value) -> Result<&[Value], GitHubClientError> {
    let items = page.as_array().ok_or_else(invalid_response)?;
    if items.len() > COMMENT_WINDOW {
        return Err(resource_exhausted());
    }
    Ok(items)
}

fn project_comment(value: &Value) -> Result<Value, GitHubClientError> {
    let comment = value.as_object().ok_or_else(invalid_response)?;
    let body = match comment.get("body") {
        None | Some(Value::Null) => Value::Null,
        Some(Value::String(body)) if body.len() <= MAX_COMMENT_BODY_BYTES => {
            Value::String(body.clone())
        }
        Some(Value::String(_)) => return Err(resource_exhausted()),
        Some(_) => return Err(invalid_response()),
    };
    let user = match comment.get("user") {
        Some(Value::Object(user)) => bounded_text(user, "login", MAX_COMMENT_METADATA_BYTES)?,
        _ => Value::Null,
    };
    let created_at = match comment.get("created_at").and_then(Value::as_str) {
        Some(value) if value.len() <= MAX_COMMENT_METADATA_BYTES => Value::String(
            DateTime::parse_from_rfc3339(value)
                .map_err(|_| invalid_response())?
                .to_rfc3339_opts(SecondsFormat::AutoSi, false),
        ),
        Some(_) => return Err(resource_exhausted()),
        None => Value::Null,
    };
    let url = bounded_text(comment, "html_url", MAX_COMMENT_URL_BYTES)?;
    let mut projected = Map::new();
    projected.insert("body".to_owned(), body);
    projected.insert("user".to_owned(), user);
    projected.insert("created_at".to_owned(), created_at);
    projected.insert("url".to_owned(), url);
    projected.insert("author_association".to_owned(), author_association(comment));
    Ok(Value::Object(projected))
}

fn bounded_text(
    object: &Map<String, Value>,
    key: &str,
    max_bytes: usize,
) -> Result<Value, GitHubClientError> {
    match object.get(key) {
        None | Some(Value::Null) => Ok(Value::Null),
        Some(Value::String(text)) if text.len() <= max_bytes => Ok(Value::String(text.clone())),
        Some(Value::String(_)) => Err(resource_exhausted()),
        Some(_) => Err(invalid_response()),
    }
}

/// The length of `value` as the result limit counts it.
fn cost(value: &Value) -> usize {
    serde_json::to_string(value).map_or(0, |text| text.chars().count())
}

/// The comments that fit the budget.
struct Fitted {
    comments: Vec<Value>,
    /// The address of a first comment too large to carry at all.
    oversized_url: Option<String>,
    /// The window stopped before its last comment because the budget ran out.
    cut: bool,
}

fn fit_to_budget(candidates: Vec<Value>, budget: usize) -> Fitted {
    let mut fitted = Fitted {
        comments: Vec::new(),
        oversized_url: None,
        cut: false,
    };
    let mut spent = 0_usize;
    for comment in candidates {
        let weight = cost(&comment);
        if !fitted.comments.is_empty() && spent.saturating_add(weight) > budget {
            fitted.cut = true;
            break;
        }
        if fitted.comments.is_empty() && weight > budget {
            fitted.cut = true;
            match shortened(&comment, budget) {
                Some(short) => fitted.comments.push(short),
                None => {
                    fitted.oversized_url = comment
                        .get("url")
                        .and_then(Value::as_str)
                        .map(ToOwned::to_owned);
                }
            }
            break;
        }
        spent = spent.saturating_add(weight);
        fitted.comments.push(comment);
    }
    fitted
}

/// A lone over-budget comment cut to fit, or nothing when a cut cannot help.
fn shortened(comment: &Value, budget: usize) -> Option<Value> {
    let body = comment.get("body").and_then(Value::as_str).unwrap_or("");
    let url = comment.get("url").and_then(Value::as_str).unwrap_or("");
    let marker = format!(
        "\n\n[truncated: {} chars, full text at {url}]",
        body.chars().count()
    );
    let mut short = comment.clone();
    short["body"] = Value::String(marker.clone());
    let mut room = budget.checked_sub(cost(&short)).filter(|room| *room > 0)?;
    let mut kept = String::new();
    for character in body.chars() {
        let weight = serde_json::to_string(&character.to_string())
            .map_or(1, |text| text.chars().count().saturating_sub(2));
        let Some(left) = room.checked_sub(weight) else {
            break;
        };
        room = left;
        kept.push(character);
    }
    kept.push_str(&marker);
    short["body"] = Value::String(kept);
    Some(short)
}

/// Where the model reads on, or why it cannot.
fn window_note(
    fitted: &Fitted,
    offset: usize,
    total: usize,
    thread_ended: bool,
    has_budget: bool,
) -> Option<String> {
    let window_end = offset + fitted.comments.len();
    let more_by_count = window_end < total;
    if !has_budget {
        return (total > 0).then(|| {
            format!(
                "None of this issue's {total} comments were read: its own description fills \
                 the result size limit, so no offset will return any. Read them on the issue \
                 page instead."
            )
        });
    }
    if !fitted.comments.is_empty() && (more_by_count || !thread_ended) {
        let counted = if more_by_count {
            total.to_string()
        } else {
            format!("at least {window_end}")
        };
        let mut note = format!(
            "Showing comments {}-{window_end} of {counted}. For the next ones call get_issue \
             with comments_offset={window_end}.",
            offset + 1
        );
        let tail_start = total.saturating_sub(fitted.comments.len());
        if tail_start > window_end {
            note =
                format!("{note} Nearer the end of the thread, use comments_offset={tail_start}.");
        }
        return Some(note);
    }
    if let Some(url) = &fitted.oversized_url {
        return Some(format!(
            "Comment {} is too large to return with this issue; read it at {url}. Call get_issue \
             with comments_offset={} for the comments after it.",
            offset + 1,
            offset + 1
        ));
    }
    (fitted.comments.is_empty() && total > 0).then(|| {
        format!(
            "No comments returned at the offset requested ({offset}); the issue reports {total}. \
             Retry below {total}."
        )
    })
}

/// `detail` (an issue as `project_issue_detail` projects it, its `comments`
/// a count) with the window of the thread: `comments_total`, `comments` and,
/// when the model must read on, `comments_note`.
pub(super) fn attach_comments(
    detail: Value,
    first: &Value,
    next: Option<&Value>,
    offset: usize,
    limit: usize,
) -> Result<Value, GitHubClientError> {
    let Value::Object(mut issue) = detail else {
        return Err(invalid_response());
    };
    let total = issue
        .remove("comments")
        .as_ref()
        .and_then(Value::as_u64)
        .and_then(|count| usize::try_from(count).ok())
        .ok_or_else(invalid_response)?;
    issue.insert("comments_total".to_owned(), Value::from(total));
    let used = cost(&Value::Object(issue.clone())).saturating_add(NOTE_RESERVE);
    let budget = limit.saturating_sub(used);
    let (_, in_page) = window_page(offset);
    let (candidates, ended) = read_window(first, next, in_page)?;
    let fitted = if budget == 0 {
        Fitted {
            comments: Vec::new(),
            oversized_url: None,
            cut: false,
        }
    } else {
        fit_to_budget(candidates, budget)
    };
    let thread_ended = ended && !fitted.cut;
    let note = window_note(&fitted, offset, total, thread_ended, budget > 0);
    issue.insert("comments".to_owned(), Value::Array(fitted.comments));
    if let Some(note) = note {
        issue.insert("comments_note".to_owned(), Value::String(note));
    }
    Ok(Value::Object(issue))
}
