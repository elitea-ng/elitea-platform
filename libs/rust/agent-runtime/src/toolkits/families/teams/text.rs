//! Text in and out of Teams: message HTML as plain text, a message and its
//! mentions as the body Graph takes, Graph's times, and addresses.

use std::fmt::Write as _;
use std::sync::LazyLock;

use chrono::{DateTime, SecondsFormat};
use html_escape::{decode_html_entities, encode_text};
use regex::Regex;
use serde_json::{Map, Value, json};

use crate::toolkits::families::microsoft_delegated::graph::{parse_local, path_id};
use crate::toolkits::families::microsoft_delegated::toolset::Failure;

/// The most characters of one message a tool returns.
pub(super) const MAX_TEXT_CHARS: usize = 4_000;
/// Teams refuses a message larger than about 28 KB.
pub(super) const MAX_MESSAGE_BYTES: usize = 28 * 1_024;
const MAX_SUGGESTIONS: usize = 5;

/// A fixed pattern. `None` only for one that does not compile, which
/// `teams_tests` rules out for each.
fn pattern(text: &str) -> Option<Regex> {
    Regex::new(text).ok()
}

static EMOJI: LazyLock<Option<Regex>> =
    LazyLock::new(|| pattern(r#"(?is)<emoji\b[^>]*\balt="([^"]*)"[^>]*>"#));
static MENTION_TAG: LazyLock<Option<Regex>> = LazyLock::new(|| pattern(r"(?i)<at\b[^>]*>"));
static BREAK: LazyLock<Option<Regex>> =
    LazyLock::new(|| pattern(r"(?i)<\s*(?:br\s*/?|/p|/div|/li|/tr|/h[1-6])\s*>"));
static TAG: LazyLock<Option<Regex>> = LazyLock::new(|| pattern(r"(?s)<[/!a-zA-Z][^>]*>"));
static SPACES: LazyLock<Option<Regex>> = LazyLock::new(|| pattern(r"[ \t\r\x0c\x0b\u{a0}]+"));
static LINES: LazyLock<Option<Regex>> = LazyLock::new(|| pattern(r"\s*\n\s*"));
static INLINE_MENTION: LazyLock<Option<Regex>> = LazyLock::new(|| pattern(r"@\[([^\[\]]+)\]"));
static GUID: LazyLock<Option<Regex>> =
    LazyLock::new(|| pattern(r"^[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}$"));

#[cfg(test)]
pub(in crate::toolkits) fn every_pattern_compiles() -> bool {
    [
        &EMOJI,
        &MENTION_TAG,
        &BREAK,
        &TAG,
        &SPACES,
        &LINES,
        &INLINE_MENTION,
        &GUID,
    ]
    .into_iter()
    .all(|pattern| pattern.is_some())
}

fn replace(pattern: &LazyLock<Option<Regex>>, text: &str, with: &str) -> String {
    match pattern.as_ref() {
        Some(pattern) => pattern.replace_all(text, with).into_owned(),
        None => text.to_owned(),
    }
}

fn is(pattern: &LazyLock<Option<Regex>>, text: &str) -> bool {
    pattern
        .as_ref()
        .is_some_and(|pattern| pattern.is_match(text))
}

// ---------------------------------------------------------------------------
// Reading
// ---------------------------------------------------------------------------

/// Message HTML as plain text: a line break for each block, the picture's own
/// text for an emoji, `@Name` for a mention, no other markup.
pub(in crate::toolkits) fn html_to_text(html: &str) -> String {
    let text = replace(&EMOJI, html, "$1");
    let text = replace(&MENTION_TAG, &text, "@");
    let text = replace(&BREAK, &text, "\n");
    let text = replace(&TAG, &text, "");
    let text = decode_html_entities(&text).into_owned();
    let text = replace(&SPACES, &text, " ");
    replace(&LINES, &text, "\n").trim().to_owned()
}

/// The text of a `chatMessage` or a `lastMessagePreview`.
pub(super) fn message_text(message: &Value) -> String {
    let content = message["body"]["content"].as_str().unwrap_or_default();
    let html = message["body"]["contentType"]
        .as_str()
        .is_some_and(|kind| kind.eq_ignore_ascii_case("html"));
    let text = if html {
        html_to_text(content)
    } else {
        content.trim().to_owned()
    };
    cut(&text, MAX_TEXT_CHARS).to_owned()
}

/// The first `max` characters.
pub(super) fn cut(text: &str, max: usize) -> &str {
    text.char_indices()
        .nth(max)
        .map_or(text, |(end, _)| &text[..end])
}

/// An object without its empty members.
pub(super) fn compact<const N: usize>(members: [(&str, Value); N]) -> Value {
    members
        .into_iter()
        .filter(|(_, value)| match value {
            Value::Null => false,
            Value::String(text) => !text.is_empty(),
            Value::Array(items) => !items.is_empty(),
            Value::Object(object) => !object.is_empty(),
            Value::Bool(_) | Value::Number(_) => true,
        })
        .map(|(name, value)| (name.to_owned(), value))
        .collect::<Map<_, _>>()
        .into()
}

// ---------------------------------------------------------------------------
// Times, in milliseconds since 1970 (UTC)
// ---------------------------------------------------------------------------

pub(in crate::toolkits) fn parse_time(text: &str) -> Option<i64> {
    let text = text.trim();
    if let Ok(time) = DateTime::parse_from_rfc3339(text) {
        return Some(time.timestamp_millis());
    }
    parse_local(text).map(|time| time.and_utc().timestamp_millis())
}

pub(super) fn time_argument(text: &str) -> Result<i64, Failure> {
    parse_time(text).ok_or_else(|| {
        Failure::Input(format!(
            "'{}' is not a date or a time. Use ISO 8601, for example 2026-09-23T10:15:00Z or 2026-09-23",
            cut(text, 64)
        ))
    })
}

pub(super) fn format_time(millis: i64) -> String {
    DateTime::from_timestamp_millis(millis)
        .map(|time| time.to_rfc3339_opts(SecondsFormat::Millis, true))
        .unwrap_or_default()
}

pub(super) fn format_day(millis: i64) -> String {
    DateTime::from_timestamp_millis(millis)
        .map(|time| time.format("%Y-%m-%d").to_string())
        .unwrap_or_default()
}

pub(super) fn created(message: &Value) -> Option<i64> {
    parse_time(message["createdDateTime"].as_str()?)
}

// ---------------------------------------------------------------------------
// Addresses
// ---------------------------------------------------------------------------

pub(super) fn is_guid(text: &str) -> bool {
    is(&GUID, text)
}

/// Whether `text` is written as a chat or channel ID (`19:...`). An ID that is
/// not one path segment is refused.
pub(super) fn is_thread_id(name: &str, text: &str) -> Result<bool, Failure> {
    let written_as_id =
        matches!(text.as_bytes(), [a, b, b':', _, ..] if a.is_ascii_digit() && b.is_ascii_digit());
    if written_as_id {
        path_id(name, text)?;
    }
    Ok(written_as_id)
}

/// The one item with the name, whatever its case. Otherwise the error says
/// which names are near, or which IDs share the name.
pub(super) fn pick_by_name(
    items: &[Value],
    name_key: &str,
    name: &str,
    kind: &str,
    look_up: &str,
) -> Result<String, Failure> {
    let name_of = |item: &Value| -> String {
        item[name_key]
            .as_str()
            .unwrap_or_default()
            .trim()
            .to_owned()
    };
    let wanted = name.trim().to_lowercase();
    let ids: Vec<&str> = items
        .iter()
        .filter(|item| name_of(item).to_lowercase() == wanted)
        .filter_map(|item| item["id"].as_str())
        .collect();
    let shown = cut(name.trim(), 200);
    match ids.as_slice() {
        [id] => Ok((*id).to_owned()),
        [] => {
            let names: Vec<String> = items.iter().map(name_of).collect();
            let near = nearest(&wanted, &names);
            let near = if near.is_empty() {
                String::new()
            } else {
                format!(" Did you mean: {}?", near.join("; "))
            };
            Err(Failure::NotFound(format!(
                "{kind} '{shown}' not found.{near} {look_up}"
            )))
        }
        several => Err(Failure::Input(format!(
            "More than one {} is named '{shown}'. Use one of these IDs: {}",
            kind.to_lowercase(),
            several[..several.len().min(20)].join(", ")
        ))),
    }
}

/// The names nearest to a mistyped one, nearest first.
fn nearest(wanted: &str, names: &[String]) -> Vec<String> {
    let mut scored: Vec<(usize, &String)> = names
        .iter()
        // A meeting chat can have its raw ID as the topic.
        .filter(|name| !name.is_empty() && !matches!(is_thread_id("", name), Ok(true)))
        .map(|name| (closeness(wanted, &name.to_lowercase()), name))
        .filter(|(score, _)| *score >= 50)
        .collect();
    scored.sort_by(|left, right| right.0.cmp(&left.0).then_with(|| left.1.cmp(right.1)));
    scored.dedup_by(|left, right| left.1 == right.1);
    scored
        .into_iter()
        .take(MAX_SUGGESTIONS)
        .map(|(_, name)| cut(name, 200).to_owned())
        .collect()
}

/// How much two words share, 0 to 100: twice the letter pairs they have in
/// common over all their letter pairs.
fn closeness(left: &str, right: &str) -> usize {
    let pairs =
        |text: &str| -> Vec<(char, char)> { text.chars().zip(text.chars().skip(1)).collect() };
    let (left, mut right) = (pairs(left), pairs(right));
    let total = left.len() + right.len();
    if total == 0 {
        return 0;
    }
    let mut shared = 0;
    for pair in left {
        if let Some(at) = right.iter().position(|other| *other == pair) {
            right.swap_remove(at);
            shared += 1;
        }
    }
    200 * shared / total
}

// ---------------------------------------------------------------------------
// Writing
// ---------------------------------------------------------------------------

/// A person as Graph's directory has them.
#[derive(Clone, Debug, Default)]
pub(super) struct Person {
    pub(super) id: String,
    pub(super) name: String,
    pub(super) email: String,
}

/// One part of a message: text as it is, or the person `@[email]` names.
pub(super) enum Part<'a> {
    Text(&'a str),
    Mention(&'a str),
}

/// The message cut at its `@[email]` mentions.
pub(super) fn message_parts(message: &str) -> Vec<Part<'_>> {
    let mut parts = Vec::new();
    let mut at = 0;
    if let Some(pattern) = INLINE_MENTION.as_ref() {
        for found in pattern.captures_iter(message) {
            if let (Some(whole), Some(person)) = (found.get(0), found.get(1)) {
                parts.push(Part::Text(&message[at..whole.start()]));
                parts.push(Part::Mention(person.as_str().trim()));
                at = whole.end();
            }
        }
    }
    parts.push(Part::Text(&message[at..]));
    parts
}

/// Whether HTML has a mention tag of its own, also one written loosely
/// (`</ AT`). Such a tag could show one name and notify the person of another
/// mention.
pub(super) fn has_mention_tag(html: &str) -> bool {
    let html = html.to_ascii_lowercase();
    html.split('<').skip(1).any(|tag| {
        tag.trim_start_matches(|c: char| c.is_whitespace() || c == '/')
            .strip_prefix("at")
            .is_some_and(|rest| !rest.starts_with(|c: char| c.is_alphanumeric() || c == '-'))
    })
}

/// The body of a message under construction, with the people it mentions.
pub(super) struct MessageBody {
    html: bool,
    content: String,
    mentions: Vec<Value>,
}

impl MessageBody {
    /// `html` says how the text parts are written.
    pub(super) const fn new(html: bool) -> Self {
        Self {
            html,
            content: String::new(),
            mentions: Vec::new(),
        }
    }

    pub(super) fn text(&mut self, text: &str) {
        self.content.push_str(text);
    }

    /// Plain text inside an HTML body.
    pub(super) fn escaped(&mut self, text: &str) {
        self.content
            .push_str(&encode_text(text).replace('\n', "<br>"));
    }

    pub(super) fn mention(&mut self, person: &Person) {
        let name = if person.name.is_empty() {
            &person.email
        } else {
            &person.name
        };
        let index = self.mentions.len();
        let _ = write!(
            self.content,
            "<at id=\"{index}\">{}</at>",
            encode_text(name)
        );
        self.mentions.push(json!({
            "id": index,
            "mentionText": name,
            "mentioned": {"user": {
                "id": person.id,
                "displayName": name,
                "userIdentityType": "aadUser",
            }},
        }));
    }

    /// The `chatMessage` Graph takes.
    pub(super) fn into_payload(
        self,
        subject: Option<&str>,
        importance: Option<&str>,
    ) -> Result<Value, Failure> {
        if self.content.len() > MAX_MESSAGE_BYTES {
            return Err(Failure::Input(format!(
                "The message is too long: {} KB, and Teams takes about {} KB. Nothing was sent. Make it shorter, or send it in parts",
                self.content.len().div_ceil(1_024),
                MAX_MESSAGE_BYTES / 1_024
            )));
        }
        let kind = if self.html { "html" } else { "text" };
        let mut payload = compact([
            ("mentions", Value::Array(self.mentions)),
            ("subject", json!(subject)),
            (
                "importance",
                json!(importance.filter(|importance| *importance != "normal")),
            ),
        ]);
        payload["body"] = json!({"contentType": kind, "content": self.content});
        Ok(payload)
    }
}
