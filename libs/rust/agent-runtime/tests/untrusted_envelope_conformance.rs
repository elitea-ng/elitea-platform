//! The envelope grammar conformance test (ADR-0058 decision 3, E1.15 #2563):
//! every `written` case of `fixtures/untrusted_envelope_vectors.json` goes
//! through the writer of `untrusted.rs` and must give the vector's wire byte
//! for byte. The LLM gateway's parser runs the same file
//! (`services/elitea-llm-gateway/internal/guardrail/envelope_conformance_test.go`):
//! a change on either side that the other cannot follow fails one of them.

use elitea_agent_runtime::untrusted::{
    EnvelopeHeader, GRAMMAR_VERSION, MessageAuthorKind, Provenance, ProvenanceFields,
    attachment_block, attachment_tag, envelope, message_envelope, neutralize, write_envelope,
};
use serde_json::Value;

fn vectors() -> Value {
    serde_json::from_str(include_str!("fixtures/untrusted_envelope_vectors.json")).unwrap()
}

fn text<'a>(input: &'a Value, key: &str) -> Option<&'a str> {
    input.get(key).map(|value| value.as_str().unwrap())
}

fn fields(input: &Value) -> ProvenanceFields<'_> {
    ProvenanceFields {
        provenance: text(input, "provenance")
            .map(|name| Provenance::from_name(name).unwrap_or_else(|| panic!("provenance {name}"))),
        record: text(input, "record"),
        author_is_actor: input
            .get("author_is_actor")
            .is_some_and(|value| value.as_bool().unwrap()),
        step: text(input, "step"),
    }
}

fn author_kind(name: &str) -> MessageAuthorKind {
    match name {
        "agent" => MessageAuthorKind::Agent,
        "person" => MessageAuthorKind::Person,
        other => panic!("author kind {other}"),
    }
}

fn write(input: &Value) -> String {
    match text(input, "form").unwrap() {
        "untrusted" => {
            let header = EnvelopeHeader {
                source: text(input, "source").unwrap(),
                author: text(input, "from")
                    .map(|from| (author_kind(text(input, "kind").unwrap()), from)),
                fields: fields(input),
            };
            write_envelope(&header, text(input, "content").unwrap())
        }
        "attachment" => attachment_block(
            &attachment_tag(text(input, "digest_of").unwrap()),
            text(input, "attributes").unwrap(),
            &fields(input),
            text(input, "body").unwrap(),
        ),
        other => panic!("form {other}"),
    }
}

#[test]
fn the_writer_gives_every_written_vector_byte_for_byte() {
    let vectors = vectors();
    assert_eq!(vectors["grammar_version"], GRAMMAR_VERSION);
    let cases = vectors["written"].as_array().unwrap();
    assert_ne!(cases.len(), 0, "the conformance vectors must not be empty");
    for case in cases {
        let name = case["name"].as_str().unwrap();
        let wire = case["wire"].as_str().unwrap();
        assert_eq!(write(&case["input"]), wire, "written vector {name:?}");
    }
}

/// The two older writers give the same bytes as the header writer for the
/// vectors they can express: the bytes callers and prompt caches rely on.
#[test]
fn the_older_writers_match_the_vectors() {
    let vectors = vectors();
    let mut checked = 0;
    for case in vectors["written"].as_array().unwrap() {
        let input = &case["input"];
        let wire = case["wire"].as_str().unwrap();
        let has_fields = ["provenance", "record", "author_is_actor", "step"]
            .iter()
            .any(|key| input.get(key).is_some());
        if text(input, "form") != Some("untrusted") || has_fields {
            continue;
        }
        let content = text(input, "content").unwrap();
        let written = match text(input, "from") {
            Some(from) => {
                message_envelope(author_kind(text(input, "kind").unwrap()), from, content)
            }
            None => envelope(text(input, "source").unwrap(), content),
        };
        assert_eq!(written, wire, "{}", case["name"]);
        checked += 1;
    }
    assert!(checked >= 5, "only {checked} vectors use the older writers");
}

/// Every class the grammar names has a vector.
#[test]
fn the_vectors_cover_every_class() {
    let vectors = vectors();
    let classes = vectors["written"]
        .as_array()
        .unwrap()
        .iter()
        .map(|case| case["class"].as_str().unwrap())
        .collect::<Vec<_>>();
    for class in [
        "tool_result",
        "skill",
        "message",
        "brief",
        "grounding",
        "new_fields",
        "hostile",
        "attachment",
    ] {
        assert!(
            classes.contains(&class),
            "no written vector of class {class}"
        );
    }
}

/// The SHA-256 of `bytes`, lowercase hex.
fn sha256_hex(bytes: &[u8]) -> String {
    ring::digest::digest(&ring::digest::SHA256, bytes)
        .as_ref()
        .iter()
        .fold(String::new(), |mut hex, byte| {
            use std::fmt::Write as _;
            let _ = write!(hex, "{byte:02x}");
            hex
        })
}

/// A conformance file next to the vectors, checked against its hash in
/// `untrusted_conformance.lock.json` (`scripts/ci/check-envelope-vectors.mjs`
/// re-locks a deliberate change): a missing or changed file fails here.
fn locked_conformance_file(name: &str) -> Value {
    let dir = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures");
    let raw = std::fs::read(dir.join(name)).unwrap_or_else(|e| panic!("read {name}: {e}"));
    let lock: Value = serde_json::from_str(
        &std::fs::read_to_string(dir.join("untrusted_conformance.lock.json"))
            .expect("read untrusted_conformance.lock.json"),
    )
    .expect("the conformance lock is JSON");
    assert_eq!(
        lock["files"][name].as_str(),
        Some(sha256_hex(&raw).as_str()),
        "{name} differs from untrusted_conformance.lock.json"
    );
    serde_json::from_slice(&raw).unwrap_or_else(|e| panic!("{name} is not JSON: {e}"))
}

/// E1.16 (#2564): every neutraliser vector. The user text goes through
/// `neutralize` once (the vector's output) and again (no change), and the
/// envelope writer neutralises its content by the same rule.
#[test]
fn the_neutraliser_gives_every_vector() {
    let vectors = locked_conformance_file("untrusted_neutralize_vectors.json");
    assert_eq!(vectors["grammar_version"], GRAMMAR_VERSION);
    let cases = vectors["cases"].as_array().unwrap();
    assert_ne!(cases.len(), 0, "the neutraliser vectors must not be empty");
    let mut names = Vec::new();
    for case in cases {
        let name = case["name"].as_str().unwrap();
        let input = case["input"].as_str().unwrap();
        let want = case["neutralized"].as_str().unwrap();
        let once = neutralize(input);
        assert_eq!(once, want, "neutralised vector {name:?}");
        assert_eq!(neutralize(&once), want, "second pass of {name:?}");
        assert_eq!(
            envelope("t", input),
            case["enveloped"].as_str().unwrap(),
            "enveloped vector {name:?}"
        );
        names.push(name);
    }
    assert!(names.contains(&"neutralised_user_text"));
    let splits = vectors["splits"].as_array().unwrap();
    assert_ne!(splits.len(), 0, "the split vectors must not be empty");
    for case in splits {
        let pieces = case["pieces"].as_array().unwrap();
        let wire = pieces
            .iter()
            .map(|piece| envelope("chunk", piece.as_str().unwrap()))
            .collect::<Vec<_>>()
            .join("\n");
        assert_eq!(wire, case["wire"].as_str().unwrap(), "{}", case["name"]);
    }
}
