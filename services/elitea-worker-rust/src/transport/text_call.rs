//! A call written as text (ADR-0073).
//!
//! Some models, after reading a definition, write the call of `call_tool` as
//! plain text instead of making it. The captured answers of one such run are
//! `{"name":"call_tool","args":{...}}` with the last brace missing. Nothing in
//! the text is ever run. When an answer is nothing but such an object, and the
//! request offered `call_tool`, the answer is not shown: it is replaced by a
//! refused `call_tool` that answers "make the call, do not write it as text",
//! at most twice a run.
//!
//! To keep the person from reading the JSON, the text of an answer is held
//! back only while what has arrived can still be the start of such a call
//! (white space, a code fence line, `{`, then the key `"name"`), for at most
//! [`MAX_HELD_BYTES`]. As soon as it cannot be one, everything held goes out at
//! once, in order. Any other answer, a JSON one a person asked for included,
//! comes out with the same text.

use adk_rust::Part;
use elitea_agent_runtime::tool_deferral_tools::WRITTEN_AS_TEXT;
use serde_json::{Value, json};

/// The most text held back.
pub(crate) const MAX_HELD_BYTES: usize = 4096;
/// The first keys of the captured calls.
const FIRST_KEYS: [&str; 1] = ["name"];
/// How many closing brackets a cut-off call is given when it is read.
const MAX_CLOSERS: usize = 8;

/// Whether `prefix` can still grow into a written call.
fn could_be_call(prefix: &str) -> bool {
    let mut rest = prefix.trim_start();
    if rest.starts_with('`') {
        let fence = rest
            .chars()
            .take_while(|character| *character == '`')
            .count();
        if fence > 3 {
            return false;
        }
        if fence < 3 {
            return rest.len() == fence;
        }
        rest = &rest[3..];
        match rest.split_once('\n') {
            // Still on the fence line: a language word at most.
            None => {
                return rest
                    .chars()
                    .all(|character| character.is_ascii_alphanumeric());
            }
            Some((line, after)) => {
                if !line
                    .chars()
                    .all(|character| character.is_ascii_alphanumeric())
                {
                    return false;
                }
                rest = after.trim_start();
            }
        }
    }
    if rest.is_empty() {
        return true;
    }
    let Some(after_brace) = rest.strip_prefix('{') else {
        return false;
    };
    let after_brace = after_brace.trim_start();
    if after_brace.is_empty() {
        return true;
    }
    let Some(key_area) = after_brace.strip_prefix('"') else {
        return false;
    };
    match key_area.split_once('"') {
        None => FIRST_KEYS.iter().any(|key| key.starts_with(key_area)),
        Some((key, _)) => FIRST_KEYS.contains(&key),
    }
}

/// The text of answers held back while it can still be a written call.
#[derive(Debug, Default)]
pub(crate) struct TextHold {
    enabled: bool,
    released: bool,
    held: String,
}

impl TextHold {
    /// Holds nothing unless `enabled` (the request offered `call_tool`).
    pub(crate) fn new(enabled: bool) -> Self {
        Self {
            enabled,
            released: false,
            held: String::new(),
        }
    }

    /// New text of the answer. The text to show now: this one, or, when what
    /// was held cannot be a call any more, all of it. `None` while held.
    pub(crate) fn push(&mut self, delta: &str) -> Option<String> {
        if !self.enabled || self.released {
            return Some(delta.to_owned());
        }
        self.held.push_str(delta);
        if self.held.len() > MAX_HELD_BYTES || !could_be_call(&self.held) {
            self.released = true;
            return Some(std::mem::take(&mut self.held));
        }
        None
    }

    /// Whether text is held now.
    pub(crate) fn holding(&self) -> bool {
        !self.held.is_empty()
    }

    /// What is held, given up.
    pub(crate) fn take(&mut self) -> String {
        std::mem::take(&mut self.held)
    }

    /// The held text, read.
    pub(crate) fn text(&self) -> &str {
        &self.held
    }
}

/// `text` without a code fence around it.
fn unfenced(text: &str) -> &str {
    let text = text.trim();
    let Some(body) = text.strip_prefix("```") else {
        return text;
    };
    let body = body.split_once('\n').map_or("", |(_, after)| after);
    body.trim_end().strip_suffix("```").unwrap_or(body).trim()
}

/// The object of `text`, a cut-off one given the brackets it lacks.
fn parsed(text: &str) -> Option<Value> {
    if let Ok(value) = serde_json::from_str::<Value>(text) {
        return Some(value);
    }
    let mut stack = Vec::new();
    let (mut in_string, mut escaped) = (false, false);
    for character in text.chars() {
        if in_string {
            match (escaped, character) {
                (true, _) => escaped = false,
                (false, '\\') => escaped = true,
                (false, '"') => in_string = false,
                _ => {}
            }
            continue;
        }
        match character {
            '"' => in_string = true,
            '{' => stack.push('}'),
            '[' => stack.push(']'),
            '}' | ']' if stack.pop() != Some(character) => return None,
            _ => {}
        }
    }
    if in_string || stack.is_empty() || stack.len() > MAX_CLOSERS {
        return None;
    }
    let closed: String = text.chars().chain(stack.iter().rev().copied()).collect();
    serde_json::from_str(&closed).ok()
}

/// The keys under which a written call holds its arguments.
const ARGUMENT_KEYS: [&str; 5] = ["arguments", "args", "input", "parameters", "params"];

/// The first `"name"` of an answer that starts with an object: its value.
fn leading_name(text: &str) -> Option<&str> {
    let rest = text.strip_prefix('{')?.trim_start();
    let rest = rest.strip_prefix("\"name\"")?.trim_start();
    let rest = rest.strip_prefix(':')?.trim_start();
    let rest = rest.strip_prefix('"')?;
    rest.split_once('"').map(|(name, _)| name)
}

/// Where the first object of `text` closes (after its closing brace), or
/// `None` when it never does.
fn object_end(text: &str) -> Option<usize> {
    let (mut depth, mut in_string, mut escaped) = (0_usize, false, false);
    for (offset, character) in text.char_indices() {
        if in_string {
            match (escaped, character) {
                (true, _) => escaped = false,
                (false, '\\') => escaped = true,
                (false, '"') => in_string = false,
                _ => {}
            }
            continue;
        }
        match character {
            '"' => in_string = true,
            '{' => depth += 1,
            '}' => {
                depth = depth.saturating_sub(1);
                if depth == 0 {
                    return Some(offset + 1);
                }
            }
            _ => {}
        }
    }
    None
}

/// Whether one of the argument keys holds an object somewhere in `text`.
fn has_argument_object(text: &str) -> bool {
    ARGUMENT_KEYS.iter().any(|key| {
        let quoted = format!("\"{key}\"");
        text.match_indices(&quoted).any(|(at, _)| {
            text[at + quoted.len()..]
                .trim_start()
                .strip_prefix(':')
                .is_some_and(|after| after.trim_start().starts_with('{'))
        })
    })
}

/// Whether the whole answer is one object that starts with the name of
/// `call_tool`, `read_tools` or a tool of the request and holds an object under
/// `arguments` (or `args`, `input`, `parameters`, `params`). The text may be
/// broken JSON (a brace too many or too few, a key twice): it counts when
/// nothing but closing brackets follows the object. Prose around it makes it
/// an answer. Nothing is run from it.
pub(crate) fn is_written_call(text: &str, names_a_tool: &dyn Fn(&str) -> bool) -> bool {
    let text = unfenced(text);
    if !text.starts_with('{') || !leading_name(text).is_some_and(names_a_tool) {
        return false;
    }
    if let Some(parsed) = parsed(text) {
        return parsed.as_object().is_some_and(|object| {
            ARGUMENT_KEYS
                .iter()
                .any(|key| object.get(*key).is_some_and(Value::is_object))
        });
    }
    let rest = object_end(text).map_or("", |end| &text[end..]);
    rest.chars()
        .all(|character| character.is_whitespace() || character == '}' || character == ']')
        && has_argument_object(text)
}

/// The refused call that takes the place of a written one: the bound
/// `call_tool` answers it with the fixed correction.
pub(crate) fn correction_call(id: &str) -> Part {
    Part::FunctionCall {
        name: elitea_agent_runtime::tool_deferral::CALL_TOOL.to_owned(),
        args: json!({ WRITTEN_AS_TEXT: true }),
        id: Some(if id.is_empty() {
            "call-written-as-text".to_owned()
        } else {
            id.to_owned()
        }),
        thought_signature: None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const CALL: &str = r#"{"name":"call_tool","args":{"name":"update_plan","args":{"arguments":{"steps":["a","b"],"title":"Plan"}}}"#;

    fn known(name: &str) -> bool {
        matches!(name, "call_tool" | "read_tools" | "update_plan")
    }

    #[test]
    fn the_captured_call_with_its_last_brace_missing_is_a_written_call() {
        assert!(is_written_call(CALL, &known));
        assert!(is_written_call(&format!("{CALL}}}"), &known));
        assert!(is_written_call(&format!("```json\n{CALL}}}\n```"), &known));
        assert!(is_written_call(
            r#"{"name":"update_plan","arguments":{"steps":[]}}"#,
            &known
        ));
    }

    #[test]
    fn a_json_answer_that_is_not_a_call_is_none() {
        for text in [
            r#"{"name":"Alice","arguments":{"a":1}}"#,
            r#"{"name":"call_tool"}"#,
            r#"{"name":"call_tool","arguments":"text"}"#,
            r#"{"name":"call_tool","arguments":{}} and then some words"#,
            r#"["call_tool"]"#,
            "Done.",
            "",
        ] {
            assert!(!is_written_call(text, &known), "{text}");
        }
    }

    /// Fed in pieces of every size, the text comes out unchanged, and the
    /// hold gives up as soon as the text cannot be a call.
    #[test]
    fn text_split_at_every_position_comes_out_the_same() {
        let answers = [
            "Done. The plan has seven steps.",
            "  {\"name\": \"Alice\", \"age\": 3}",
            "```python\nprint(1)\n```",
            "{",
            "{\"nam",
            "{\"names\": [1]}",
            CALL,
            "   ",
        ];
        for answer in answers {
            for cut in 0..=answer.len() {
                if !answer.is_char_boundary(cut) {
                    continue;
                }
                let mut hold = TextHold::new(true);
                let mut shown = String::new();
                for piece in [&answer[..cut], &answer[cut..]] {
                    if let Some(text) = hold.push(piece) {
                        shown.push_str(&text);
                    }
                }
                shown.push_str(&hold.take());
                assert_eq!(shown, answer, "cut at {cut}");
            }
        }
    }

    #[test]
    fn prose_is_released_with_its_first_letter_and_a_call_is_held() {
        let mut hold = TextHold::new(true);
        assert_eq!(hold.push("Done").as_deref(), Some("Done"));
        let mut hold = TextHold::new(true);
        assert!(hold.push("{\"na").is_none() && hold.holding());
        assert!(hold.push("me\":\"call_tool\"").is_none());
        let mut hold = TextHold::new(true);
        assert!(hold.push("  \n```json\n").is_none());
        assert_eq!(hold.push("{\"x").as_deref(), Some("  \n```json\n{\"x"));
        // A request that did not offer call_tool holds nothing.
        let mut open = TextHold::new(false);
        assert_eq!(open.push("{\"name\":").as_deref(), Some("{\"name\":"));
    }

    #[test]
    fn what_is_held_stops_at_four_kilobytes() {
        let mut hold = TextHold::new(true);
        assert!(hold.push("{\"name\":\"a\",\"x\":\"").is_none());
        let big = "y".repeat(MAX_HELD_BYTES);
        let out = hold.push(&big).expect("released");
        assert!(out.starts_with("{\"name\"") && out.len() > MAX_HELD_BYTES);
        assert!(!hold.holding());
    }
}
