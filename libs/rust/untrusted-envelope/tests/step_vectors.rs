//! The step reference vectors (ADR-0058 E7.5 #2685): every case of
//! `agent-runtime/tests/fixtures/untrusted_step_vectors.json` goes through
//! the writer and must give its wire byte for byte, with the span at the
//! neutralised offset in the inner text. The LLM gateway's parser runs the
//! same file (`services/elitea-llm-gateway/internal/guardrail/envelope_conformance_test.go`);
//! `untrusted_conformance.lock.json` pins its bytes.

use std::fmt::Write as _;

use elitea_untrusted_envelope::{
    EnvelopeHeader, GRAMMAR_VERSION, ProvenanceFields, neutralize, write_envelope,
};
use serde_json::Value;

fn fixtures() -> std::path::PathBuf {
    std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../agent-runtime/tests/fixtures")
}

fn sha256_hex(raw: &[u8]) -> String {
    let digest = ring::digest::digest(&ring::digest::SHA256, raw);
    digest.as_ref().iter().fold(String::new(), |mut out, byte| {
        let _ = write!(out, "{byte:02x}");
        out
    })
}

fn locked_vectors() -> Value {
    let name = "untrusted_step_vectors.json";
    let raw = std::fs::read(fixtures().join(name)).expect("read the step vectors");
    let lock: Value = serde_json::from_str(
        &std::fs::read_to_string(fixtures().join("untrusted_conformance.lock.json"))
            .expect("read the conformance lock"),
    )
    .expect("the conformance lock is JSON");
    assert_eq!(
        lock["files"][name].as_str(),
        Some(sha256_hex(&raw).as_str()),
        "{name} differs from untrusted_conformance.lock.json"
    );
    serde_json::from_slice(&raw).expect("the step vectors are JSON")
}

fn offset(case: &Value, key: &str) -> usize {
    usize::try_from(case[key].as_u64().unwrap_or_else(|| panic!("{key}"))).unwrap()
}

#[test]
fn the_writer_gives_every_step_vector_and_the_neutralised_offset() {
    let vectors = locked_vectors();
    assert_eq!(vectors["grammar_version"], GRAMMAR_VERSION);
    let cases = vectors["cases"].as_array().unwrap();
    assert_ne!(cases.len(), 0, "the step vectors must not be empty");
    let mut shifted = 0;
    for case in cases {
        let name = case["name"].as_str().unwrap();
        let input = &case["input"];
        let content = input["content"].as_str().unwrap();
        let header = EnvelopeHeader {
            fields: ProvenanceFields {
                step: input.get("step").and_then(Value::as_str),
                ..ProvenanceFields::default()
            },
            ..EnvelopeHeader::new(input["source"].as_str().unwrap())
        };
        let wire = write_envelope(&header, content);
        assert_eq!(wire, case["wire"].as_str().unwrap(), "{name}");
        let header_step = case["header_step"].as_str().unwrap();
        assert_eq!(
            wire.contains(" step=\""),
            !header_step.is_empty(),
            "{name}: the step field"
        );
        let span = case["span"].as_str().unwrap();
        let (stored_start, stored_end) = (offset(case, "stored_start"), offset(case, "stored_end"));
        let (start, end) = (
            offset(case, "neutralized_start"),
            offset(case, "neutralized_end"),
        );
        assert_eq!(
            &content[stored_start..stored_end],
            span,
            "{name}: stored span"
        );
        let neutralized = neutralize(content);
        assert_eq!(&neutralized[start..end], span, "{name}: neutralised span");
        let inner = offset(case, "inner_start");
        assert_eq!(
            &wire[inner + start..inner + end],
            span,
            "{name}: span in the wire"
        );
        assert!(
            end <= neutralized.len(),
            "{name}: the range ends inside the inner text"
        );
        if start != stored_start {
            shifted += 1;
        }
    }
    assert_ne!(
        shifted, 0,
        "no vector has a neutralised offset that differs from the stored one"
    );
}
