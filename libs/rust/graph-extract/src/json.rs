//! Reading a model's JSON answer.
//!
//! The Python extractors parsed every answer with `LangChain`'s
//! `JsonOutputParser` (the whole text, else a fenced block, a truncated
//! answer completed) and on failure with a hand-written repair (single-quoted
//! values, Python literals). Here the answer's fenced block, else the whole
//! answer, is parsed as it is and otherwise repaired by `jsonrepair` (a port
//! of the JavaScript `jsonrepair`): raw control characters in strings, a
//! cut-off answer, single quotes, `True`/`None`, trailing commas, comments,
//! prose around the JSON.
//!
//! One rule of the Python repair is kept in front of it: a single-quoted
//! VALUE holding double quotes (`'[role="dialog"]'`, a CSS selector) is
//! re-quoted first, which `jsonrepair` would otherwise split at the inner
//! quote into a differently shaped document. (`llm_json`, the port of
//! Python's `json_repair`, was tried and rejected: it leaves raw control
//! characters, and unwraps a one-element array into its object.)

use serde_json::Value;

/// The texts the answer may hold its JSON in, best first: the first fenced
/// block (` ``` ` or ` ```json `), else the trimmed text. An unclosed fence
/// (a cut-off answer) runs to the end.
///
/// The fence closes at the first three backticks outside a double-quoted
/// string: three backticks inside a string value (a code sample in a
/// description) are content, not the end of the answer. The block up to the
/// first three backticks is the second candidate, for an answer whose quotes
/// do not balance and so hide the real end.
fn fenced(text: &str) -> Vec<&str> {
    let Some(start) = text.find("```") else {
        return vec![text.trim()];
    };
    let body = &text[start + 3..];
    let body = body.strip_prefix("json").unwrap_or(body);
    let aware = closing_fence(body).map_or(body, |end| &body[..end]).trim();
    let plain = body.find("```").map_or(body, |end| &body[..end]).trim();
    if aware == plain {
        vec![aware]
    } else {
        vec![aware, plain]
    }
}

/// Where the first three backticks outside a double-quoted string start.
fn closing_fence(body: &str) -> Option<usize> {
    let mut in_string = false;
    let mut escaped = false;
    for (index, c) in body.char_indices() {
        if in_string {
            match c {
                _ if escaped => escaped = false,
                '\\' => escaped = true,
                '"' => in_string = false,
                _ => {}
            }
        } else if c == '"' {
            in_string = true;
        } else if c == '`' && body[index..].starts_with("```") {
            return Some(index);
        }
    }
    None
}

/// `_SINGLE_QUOTE_VALUE_RE` substitution: `: 'value'` becomes `: "value"`
/// with the value's double quotes escaped.
fn single_quoted_values(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(index) = rest.find(':') {
        out.push_str(&rest[..=index]);
        rest = &rest[index + 1..];
        let whitespace = rest.len() - rest.trim_start().len();
        let after = &rest[whitespace..];
        if whitespace == 0 || !after.starts_with('\'') {
            continue;
        }
        let body = &after[1..];
        let mut end = None;
        let mut chars = body.char_indices();
        while let Some((i, c)) = chars.next() {
            if c == '\\' {
                chars.next();
            } else if c == '\'' {
                end = Some(i);
                break;
            }
        }
        let Some(end) = end else {
            continue;
        };
        out.push_str(&rest[..whitespace]);
        out.push('"');
        out.push_str(&body[..end].replace('"', "\\\""));
        out.push('"');
        rest = &body[end + 1..];
    }
    out.push_str(rest);
    out
}

/// The JSON a model answered — an array, or an object with something in
/// it — or `None` when nothing repairs it into one.
///
/// Text without an opening bracket is not JSON, cut off or not. The repair
/// would make a list of the parts of a sentence (`Sorry, I cannot do that.`
/// has two), and the caller would take it for an answer with no records and
/// not ask again.
#[must_use]
pub fn parse_model_json(text: &str) -> Option<Value> {
    let candidates: Vec<&str> = fenced(text)
        .into_iter()
        .filter(|raw| raw.contains(['{', '[']))
        .collect();
    // As written first, for each candidate; repaired only when none is.
    let value = candidates
        .iter()
        .find_map(|raw| serde_json::from_str(raw).ok())
        .or_else(|| {
            candidates.iter().find_map(|raw| {
                jsonrepair::repair_to_value(
                    &single_quoted_values(raw),
                    &jsonrepair::Options::default(),
                )
                .ok()
            })
        })?;
    match &value {
        Value::Array(_) => Some(value),
        Value::Object(fields) if !fields.is_empty() => Some(value),
        _ => None,
    }
}
