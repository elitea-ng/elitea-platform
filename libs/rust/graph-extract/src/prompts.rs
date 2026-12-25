//! The prompt of the per-chunk extraction, as versioned text assets.
//!
//! The assets are `assets/prompts-v1/extract.txt` and
//! `assets/prompts-v1/answer.schema.json`. They are plain text, read at
//! compile time.
//!
//! The version rule: [`PROMPT_VERSION`] is part of every cache key of the
//! caller (a chunk's extraction is cached by the chunk's content hash and
//! this version), so changing the version re-extracts every index. It
//! changes only on purpose, and every change of an asset, of the way the
//! prompt is put together ([`build`]) or of the way an answer is read
//! ([`crate::chunk`]) comes with a new version. `tests/prompts.rs` fails
//! while the assets differ from [`ASSETS_SHA256`]; change the version and
//! the digest together. The test cannot see a change to [`build`] or to
//! [`crate::chunk::read_answer`]; the reviewer of such a change checks the
//! version.

use crate::normalise::{DEFAULT_TYPES, type_key};

/// The version of the prompts and of how an answer is read. Bump it with
/// [`ASSETS_SHA256`].
pub const PROMPT_VERSION: &str = "1";

/// The SHA-256 of [`EXTRACT`], a zero byte, and [`ANSWER_SCHEMA`], that
/// [`PROMPT_VERSION`] was set for.
pub const ASSETS_SHA256: &str = "6067e893d135f5ae5452687765069dae3bdba27f8977d325fe6ea35ec010526d";

/// The prompt template: `[[TITLE]]`, `[[CONTENT]]`, `[[TYPES]]` and
/// `[[SCHEMA]]` are filled in by [`build`].
pub const EXTRACT: &str = include_str!("../assets/prompts-v1/extract.txt");

/// The JSON schema of the answer, put in the prompt and used by the
/// tests.
pub const ANSWER_SCHEMA: &str = include_str!("../assets/prompts-v1/answer.schema.json");

/// The entity types of a prompt: the default types, then the index's own,
/// each once.
#[must_use]
pub fn entity_types(extra: &[String]) -> Vec<String> {
    let mut types: Vec<String> = DEFAULT_TYPES.iter().map(|t| (*t).to_owned()).collect();
    for kind in extra {
        let key = type_key(kind);
        if !key.is_empty() && !types.contains(&key) {
            types.push(key);
        }
    }
    types
}

/// Fill a template in one pass: each `[[NAME]]` of `values` is replaced by
/// its value, and a value is never searched again, so a passage that holds
/// `[[SCHEMA]]` stays as it is.
fn render(template: &str, values: &[(&str, &str)]) -> String {
    let mut out = String::with_capacity(template.len());
    let mut rest = template;
    while let Some(start) = rest.find("[[") {
        out.push_str(&rest[..start]);
        let tail = &rest[start + 2..];
        let hit = tail.find("]]").and_then(|end| {
            values
                .iter()
                .find(|(name, _)| *name == &tail[..end])
                .map(|(_, value)| (end, *value))
        });
        if let Some((end, value)) = hit {
            out.push_str(value);
            rest = &tail[end + 2..];
        } else {
            out.push_str("[[");
            rest = tail;
        }
    }
    out.push_str(rest);
    out
}

/// The prompt for one chunk: its document's `title`, its `content` and the
/// entity types of the index (`extra_types`, after the default ones).
#[must_use]
pub fn build(title: &str, content: &str, extra_types: &[String]) -> String {
    render(
        EXTRACT,
        &[
            ("TITLE", title),
            ("CONTENT", content),
            ("TYPES", &entity_types(extra_types).join(", ")),
            ("SCHEMA", ANSWER_SCHEMA.trim_end()),
        ],
    )
}
