//! The envelope grammar conformance test (ADR-0058 decision 3, E1.15 #2563):
//! every `written` case of `fixtures/untrusted_envelope_vectors.json` goes
//! through the writer of `untrusted.rs` and must give the vector's wire byte
//! for byte. The LLM gateway's parser runs the same file
//! (`services/elitea-llm-gateway/internal/guardrail/envelope_conformance_test.go`):
//! a change on either side that the other cannot follow fails one of them.

use elitea_agent_runtime::untrusted::{
    EnvelopeHeader, GRAMMAR_VERSION, MessageAuthorKind, Provenance, ProvenanceFields,
    attachment_block, attachment_tag, envelope, message_envelope, write_envelope,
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
