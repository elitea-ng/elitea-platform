//! The engine's heading labels and slugs agree with the web reader's
//! (issue #3991): both suites read
//! `conformance/provider/fixtures/deepwiki/sections/heading_slugs.json`, which
//! was produced by the web implementation, so a `<wiki_page: page_key#slug>`
//! citation opens the heading it names.

use elitea_deepwiki_engine::wiki::sections::{Slugger, clean_heading, slugify};
use serde_json::Value;
use std::path::PathBuf;

fn fixture() -> Value {
    let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../conformance/provider/fixtures/deepwiki/sections/heading_slugs.json");
    serde_json::from_str(&std::fs::read_to_string(&path).expect("the shared slug fixture"))
        .expect("JSON")
}

#[test]
fn headings_clean_and_slug_as_the_reader_does() {
    let fixture = fixture();
    let cases = fixture["cases"].as_array().expect("cases");
    assert_ne!(cases.len(), 0);
    for case in cases {
        let heading = case["heading"].as_str().expect("heading");
        let label = clean_heading(heading);
        assert_eq!(label, case["label"].as_str().expect("label"), "{heading:?}");
        assert_eq!(
            slugify(&label),
            case["slug"].as_str().expect("slug"),
            "{heading:?}"
        );
    }
}

#[test]
fn a_page_numbers_repeated_slugs_as_the_reader_does() {
    let fixture = fixture();
    for page in fixture["pages"].as_array().expect("pages") {
        let mut slugger = Slugger::default();
        let got: Vec<String> = page["labels"]
            .as_array()
            .expect("labels")
            .iter()
            .map(|label| slugger.slug(label.as_str().expect("a label")))
            .collect();
        let want: Vec<&str> = page["slugs"]
            .as_array()
            .expect("slugs")
            .iter()
            .map(|slug| slug.as_str().expect("a slug"))
            .collect();
        assert_eq!(got, want);
    }
}
