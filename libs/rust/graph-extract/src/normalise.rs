//! Names and types, in one form for comparing.
//!
//! Extraction uses these to drop repeats inside a chunk, and resolution uses
//! the same functions to decide that two spellings are one entity, so the
//! two agree.

/// The entity types the prompts offer when an index adds none of its own.
pub const DEFAULT_TYPES: [&str; 13] = [
    "person",
    "organization",
    "team",
    "project",
    "product",
    "service",
    "technology",
    "concept",
    "event",
    "document",
    "ticket",
    "location",
    "other",
];

/// The type of an entity the model could not place.
pub const OTHER: &str = "other";

/// Spellings models use for a default type.
const ALIASES: [(&str, &str); 14] = [
    ("people", "person"),
    ("user", "person"),
    ("org", "organization"),
    ("organisation", "organization"),
    ("company", "organization"),
    ("tool", "technology"),
    ("library", "technology"),
    ("software", "technology"),
    ("system", "service"),
    ("api", "service"),
    ("feature", "concept"),
    ("requirement", "concept"),
    ("issue", "ticket"),
    ("place", "location"),
];

/// A name as a key: lower case, every run of characters that are not
/// letters or digits is one space, no space at either end. "Project-Falcon",
/// "project falcon." and "PROJECT  FALCON" all give `project falcon`.
#[must_use]
pub fn name_key(name: &str) -> String {
    let mut key = String::with_capacity(name.len());
    for ch in name.chars().flat_map(char::to_lowercase) {
        if ch.is_alphanumeric() {
            key.push(ch);
        } else if !key.is_empty() && !key.ends_with(' ') {
            key.push(' ');
        }
    }
    key.truncate(key.trim_end().len());
    key
}

/// A type as a key: [`name_key`] with underscores in place of spaces, so
/// `Data Store` and `data-store` are `data_store`.
#[must_use]
pub fn type_key(kind: &str) -> String {
    name_key(kind).replace(' ', "_")
}

/// The type an entity is stored under: its key when it is one of the
/// default types or one of the index's `extra` types, else the default type
/// a known alias stands for, else [`OTHER`].
#[must_use]
pub fn kind(raw: &str, extra: &[String]) -> String {
    let key = type_key(raw);
    if DEFAULT_TYPES.contains(&key.as_str()) || extra.iter().any(|t| type_key(t) == key) {
        return key;
    }
    ALIASES
        .iter()
        .find(|(alias, _)| *alias == key)
        .map_or_else(|| OTHER.to_owned(), |(_, kind)| (*kind).to_owned())
}

/// A relation's type as a key: `depends on` and `Depends-On` are both
/// `depends_on`; an empty one is `related_to`.
#[must_use]
pub fn relation_kind(raw: &str) -> String {
    let key = type_key(raw);
    if key.is_empty() {
        "related_to".to_owned()
    } else {
        key
    }
}

/// The words of a name key that hold a digit: `proj 123 beta` gives
/// `["123"]`. Two names that differ in these (`release 3 1` and
/// `release 3 2`, `proj 123` and `proj 124`) are different things however
/// alike they read.
#[must_use]
pub fn numbered_words(key: &str) -> Vec<&str> {
    key.split(' ')
        .filter(|word| word.chars().any(|c| c.is_ascii_digit()))
        .collect()
}
