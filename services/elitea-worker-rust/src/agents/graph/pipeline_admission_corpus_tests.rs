//! One corpus of pipeline definitions, `libs/proto/contracts/pipeline-admission-corpus-v1`,
//! with the verdict of admission for each. The Go validator of main reads the
//! same files, so a shape that only one side refuses fails one of the two tests.

use std::collections::{BTreeMap, BTreeSet};
use std::path::PathBuf;

use serde_json::Value;

use super::compiler::PipelineDefinition;

fn corpus_dir() -> PathBuf {
    std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../libs/proto/contracts/pipeline-admission-corpus-v1")
}

fn verdicts() -> BTreeMap<String, String> {
    let text = std::fs::read_to_string(corpus_dir().join("verdicts.json"))
        .expect("the corpus verdicts are readable");
    let document: Value = serde_json::from_str(&text).expect("the corpus verdicts are JSON");
    document["cases"]
        .as_object()
        .expect("a map of cases")
        .iter()
        .map(|(name, case)| {
            let verdict = case["verdict"].as_str().expect("a verdict");
            (name.clone(), verdict.to_owned())
        })
        .collect()
}

fn corpus_files() -> BTreeSet<String> {
    std::fs::read_dir(corpus_dir())
        .expect("the corpus folder is readable")
        .filter_map(|entry| {
            let name = entry
                .expect("a directory entry")
                .file_name()
                .into_string()
                .expect("a UTF-8 file name");
            name.strip_suffix(".yaml").map(ToOwned::to_owned)
        })
        .collect()
}

#[test]
fn every_corpus_file_has_a_verdict_and_every_verdict_a_file() {
    let verdicts = verdicts();
    let listed: BTreeSet<String> = verdicts.keys().cloned().collect();
    assert_eq!(corpus_files(), listed, "the files and the verdicts differ");
    for (name, verdict) in &verdicts {
        assert!(
            matches!(verdict.as_str(), "admit" | "refuse"),
            "{name} has the verdict {verdict}"
        );
    }
}

#[test]
fn worker_admission_gives_every_corpus_shape_its_verdict() {
    for (name, verdict) in verdicts() {
        let yaml = std::fs::read_to_string(corpus_dir().join(format!("{name}.yaml")))
            .expect("a corpus file is readable");
        match (verdict.as_str(), PipelineDefinition::from_yaml(&yaml)) {
            ("admit", Err(error)) => {
                panic!("{name}: admission refuses a shape the corpus admits: {error}");
            }
            ("refuse", Ok(_)) => {
                panic!("{name}: admission admits a shape the corpus refuses");
            }
            _ => {}
        }
    }
}
