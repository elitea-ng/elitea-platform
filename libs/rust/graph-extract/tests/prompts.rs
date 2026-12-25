//! The prompt assets and the version rule.

use elitea_graph_extract::prompts::{
    ANSWER_SCHEMA, ASSETS_SHA256, EXTRACT, PROMPT_VERSION, build, entity_types,
};
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::fmt::Write;

#[test]
fn the_prompt_version_is_bumped_with_the_assets() {
    let mut assets = EXTRACT.to_owned();
    assets.push('\0');
    assets.push_str(ANSWER_SCHEMA);
    let mut digest = String::with_capacity(64);
    for byte in Sha256::digest(assets.as_bytes()) {
        let _ = write!(digest, "{byte:02x}");
    }
    assert_eq!(
        digest, ASSETS_SHA256,
        "an asset changed: bump PROMPT_VERSION (a new version re-extracts every index) and set ASSETS_SHA256 to {digest}"
    );
    assert_eq!(PROMPT_VERSION, "1");
}

#[test]
fn the_template_has_each_placeholder_once() {
    for placeholder in ["[[TITLE]]", "[[CONTENT]]", "[[TYPES]]", "[[SCHEMA]]"] {
        assert_eq!(EXTRACT.matches(placeholder).count(), 1, "{placeholder}");
    }
}

#[test]
fn the_schema_is_json_and_names_the_three_lists() {
    let schema: Value = serde_json::from_str(ANSWER_SCHEMA).expect("the schema is JSON");
    for list in ["entities", "relations", "claims"] {
        assert_eq!(schema["properties"][list]["type"], "array", "{list}");
    }
}

#[test]
fn a_prompt_has_the_chunk_the_title_the_types_and_the_schema() {
    let prompt = build(
        "Quarterly plan",
        "The plan is due in May.",
        &["data product".to_owned()],
    );
    assert!(prompt.contains("Document title: Quarterly plan"));
    assert!(prompt.contains("The plan is due in May."));
    assert!(prompt.contains("one of: person, organization, team,"));
    assert!(prompt.contains(", other, data_product."));
    assert!(prompt.contains("\"required\": [\"entities\", \"relations\", \"claims\"]"));
    assert_eq!(prompt.matches("[[").count(), 0, "no placeholder is left");
}

#[test]
fn a_chunk_that_looks_like_a_placeholder_is_not_filled_in() {
    let prompt = build("[[CONTENT]]", "see [[SCHEMA]] and [[TYPES]]", &[]);
    assert_eq!(prompt.matches("see [[SCHEMA]] and [[TYPES]]").count(), 1);
    assert_eq!(prompt.matches("Document title: [[CONTENT]]").count(), 1);
}

#[test]
fn the_index_adds_types_once_in_the_form_the_prompt_uses() {
    let extra = [
        "Data Product".to_owned(),
        "data-product".to_owned(),
        "PERSON".to_owned(),
        "  ".to_owned(),
    ];
    let types = entity_types(&extra);
    assert_eq!(types.len(), 14);
    assert_eq!(types[13], "data_product");
    assert_eq!(types.iter().filter(|t| t.as_str() == "person").count(), 1);
}
