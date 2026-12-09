//! Pattern redaction of the operator stream (feature `redact`; ADR-0058
//! section 11, E8.11a for the worker, E8.11b and E8.11c for the engines, the
//! vector service and the document extractor).
//!
//! A process's first defence is field review: its events are written to
//! carry no data values, causes render by type, and log-safety tests plant
//! data and check none of it is printed. This pass is the second: every
//! message and string field of every line goes through the shared secret
//! patterns (`libs/rust/local-tools/src/handoff/secret_rules.json`, compiled
//! in from where it is, so there is one copy for every Rust process), and
//! every match is replaced with `[REDACTED]` before the line is written.
//! Register it with [`crate::OperatorJsonLayer::with_redactor`]`(redact)`.
//!
//! The cost stays off the hot path: the patterns are compiled once, a
//! `RegexSet` decides in one pass whether any pattern matches, and only then
//! is each matching pattern applied. A string is scanned up to
//! `MAX_SCANNED_BYTES`; a longer one is cut back to the last delimiter
//! before that bound and marked `[truncated]`, because a tail that was not
//! scanned, or a token cut in part, is never written.
//! Numbers, booleans and empty strings never reach this pass
//! ([`crate::OperatorJsonLayer`]).

use std::borrow::Cow;
use std::sync::OnceLock;

use regex::{Regex, RegexSet};
use serde_json::Value;

/// The shared rules (see the module docs). Every Rust image copies the whole
/// `libs/rust` tree, so the file is read where the handoff scan reads it.
pub const RULES_JSON: &str = include_str!("../../local-tools/src/handoff/secret_rules.json");

/// What replaces a match.
pub const REDACTED: &str = "[REDACTED]";

/// What marks a string cut at [`MAX_SCANNED_BYTES`].
pub const TRUNCATED: &str = "[truncated]";

/// The longest string scanned (and written), in bytes.
pub const MAX_SCANNED_BYTES: usize = 16 * 1024;

/// One rule of the file, as the handoff scan reads it.
struct RuleData {
    regex: String,
    /// The capture group that holds the secret (0: the whole match): only
    /// it is replaced, so `password=` keeps its key and separator.
    secret_group: usize,
    /// A match whose secret matches one of these is a placeholder or an
    /// example (`${PASSWORD}`, `...EXAMPLE`), not a finding: left as it is,
    /// as the handoff scan does.
    allow: Vec<String>,
}

/// The rules of `RULES_JSON`, or `None` when the file is not what the
/// handoff scan reads (a test keeps that from shipping).
fn rule_data() -> Option<Vec<RuleData>> {
    let file: Value = serde_json::from_str(RULES_JSON).ok()?;
    file.get("rules")?
        .as_array()?
        .iter()
        .map(|rule| {
            Some(RuleData {
                regex: rule.get("regex")?.as_str()?.to_owned(),
                secret_group: usize::try_from(rule.get("secret_group")?.as_u64()?).ok()?,
                allow: match rule.get("allow") {
                    None => Vec::new(),
                    Some(allow) => allow
                        .as_array()?
                        .iter()
                        .map(|pattern| pattern.as_str().map(str::to_owned))
                        .collect::<Option<_>>()?,
                },
            })
        })
        .collect()
}

struct Pattern {
    regex: Regex,
    group: usize,
    allow: Vec<Regex>,
}

struct Rules {
    set: RegexSet,
    patterns: Vec<Pattern>,
}

fn compile() -> Option<Rules> {
    let rules = rule_data()?;
    let set = RegexSet::new(rules.iter().map(|rule| rule.regex.as_str())).ok()?;
    let patterns = rules
        .iter()
        .map(|rule| {
            Ok::<_, regex::Error>(Pattern {
                regex: Regex::new(&rule.regex)?,
                group: rule.secret_group,
                allow: rule
                    .allow
                    .iter()
                    .map(String::as_str)
                    .map(Regex::new)
                    .collect::<Result<_, _>>()?,
            })
        })
        .collect::<Result<Vec<_>, _>>()
        .ok()?;
    Some(Rules { set, patterns })
}

fn rules() -> Option<&'static Rules> {
    static RULES: OnceLock<Option<Rules>> = OnceLock::new();
    RULES.get_or_init(compile).as_ref()
}

/// The redaction pass the operator stream applies to each string (a
/// [`crate::Redactor`]). It returns `text` borrowed when nothing matched and
/// it is within [`MAX_SCANNED_BYTES`].
#[must_use]
pub fn redact(text: &str) -> Cow<'_, str> {
    let Some(rules) = rules() else {
        return Cow::Borrowed(text);
    };
    let (scanned, truncated) = if text.len() > MAX_SCANNED_BYTES {
        let mut end = MAX_SCANNED_BYTES;
        while !text.is_char_boundary(end) {
            end -= 1;
        }
        (cut_at_delimiter(&text[..end]), true)
    } else {
        (text, false)
    };
    let matched = rules.set.matches(scanned);
    if !matched.matched_any() {
        return if truncated {
            Cow::Owned(format!("{scanned}{TRUNCATED}"))
        } else {
            Cow::Borrowed(text)
        };
    }
    let mut out = scanned.to_owned();
    for index in &matched {
        if let Some(pattern) = rules.patterns.get(index)
            && let Cow::Owned(replaced) = pattern
                .regex
                .replace_all(&out, |captures: &regex::Captures<'_>| {
                    mask(captures, pattern)
                })
        {
            out = replaced;
        }
    }
    if truncated {
        out.push_str(TRUNCATED);
    }
    Cow::Owned(out)
}

/// `text` cut back to its last delimiter, so a token that straddles the scan
/// bound is never written in part: a partial secret could slip past a rule
/// that only matches it whole. With no delimiter nothing is kept.
fn cut_at_delimiter(text: &str) -> &str {
    text.rfind(|character: char| {
        character.is_whitespace()
            || matches!(
                character,
                ',' | ';' | '"' | '\'' | '&' | '(' | ')' | '[' | ']' | '{' | '}'
            )
    })
    .map_or("", |index| &text[..index])
}

/// One match with its secret group replaced (the whole match when the group
/// is 0 or did not take part), or left as it is when the secret matches an
/// `allow` pattern of the rule.
fn mask(captures: &regex::Captures<'_>, pattern: &Pattern) -> String {
    let group = pattern.group;
    let Some(whole) = captures.get(0) else {
        return REDACTED.to_owned();
    };
    let secret = captures.get(group).unwrap_or(whole).as_str();
    if pattern.allow.iter().any(|allow| allow.is_match(secret)) {
        return whole.as_str().to_owned();
    }
    match captures.get(group).filter(|_| group != 0) {
        Some(secret) => {
            let text = whole.as_str();
            let start = secret.start() - whole.start();
            let end = secret.end() - whole.start();
            format!("{}{REDACTED}{}", &text[..start], &text[end..])
        }
        None => REDACTED.to_owned(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn every_shared_rule_is_read_and_compiles() {
        // A process logs unredacted strings only if the rules did not read
        // or compile, which this test prevents.
        let rules = rules().expect("the shared rules compile");
        let file: Value = serde_json::from_str(RULES_JSON).expect("rules file");
        let declared = file["rules"].as_array().expect("a rules array").len();
        assert_eq!(rules.patterns.len(), declared);
        assert_ne!(rules.patterns.len(), 0);
    }

    #[test]
    fn a_rule_with_no_allow_list_reads_as_an_empty_one() {
        let data = rule_data().expect("the shared rules read");
        let file: Value = serde_json::from_str(RULES_JSON).expect("rules file");
        for (rule, raw) in data.iter().zip(file["rules"].as_array().expect("rules")) {
            let declared = raw
                .get("allow")
                .and_then(Value::as_array)
                .map_or(0, Vec::len);
            assert_eq!(rule.allow.len(), declared);
        }
    }

    #[test]
    fn a_credential_shaped_string_is_redacted_and_plain_text_is_borrowed() {
        let token = format!("ghp_{}", "a1B2c3D4e5".repeat(4).get(..36).expect("36"));
        let line = format!("calling the forge with {token} now");
        let redacted = redact(&line);
        assert!(!redacted.contains(&token), "{redacted}");
        assert!(redacted.contains(REDACTED), "{redacted}");
        assert!(matches!(redact("a plain message"), Cow::Borrowed(_)));
    }

    #[test]
    fn only_the_secret_group_is_replaced() {
        assert_eq!(
            redact("connecting with password=hunter2-long now"),
            format!("connecting with password={REDACTED} now")
        );
    }

    #[test]
    fn a_secret_on_the_rules_allow_list_is_left_as_it_is() {
        assert_eq!(
            redact("connecting with password=${DB_PASSWORD} now"),
            "connecting with password=${DB_PASSWORD} now"
        );
    }

    #[test]
    fn a_long_string_is_cut_at_the_scan_bound() {
        let long = "é".repeat(MAX_SCANNED_BYTES);
        let redacted = redact(&long);
        assert!(redacted.ends_with(TRUNCATED));
        assert!(redacted.len() <= MAX_SCANNED_BYTES + TRUNCATED.len());
    }

    #[test]
    fn a_token_across_the_scan_bound_is_not_written_in_part() {
        // Words up to 8 bytes before the bound, then a token across it.
        let head = "a ".repeat((MAX_SCANNED_BYTES - 8) / 2);
        let text = format!("{head}key=sk-straddlingtheboundary tail");
        let redacted = redact(&text);
        assert_eq!(redacted, format!("{}{TRUNCATED}", head.trim_end()));
    }
}
