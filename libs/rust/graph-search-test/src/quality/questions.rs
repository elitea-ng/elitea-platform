//! The question set (`tools/graph-search-test/questions.jsonl`), read as it is.
//!
//! The runner never edits it. A question is identified by its id; the cache
//! keys of its answers and verdicts hold its text and its reference answer,
//! so a corrected question is asked again and the rest is read from the cache.

use std::collections::BTreeSet;
use std::path::Path;

use serde::Deserialize;

use super::Res;

/// A document that supports a question.
#[derive(Clone, Debug, Deserialize)]
pub struct Support {
    /// A path, or `musique:<passage id>`.
    pub doc: String,
    /// The quote that proves the fact.
    pub quote: String,
}

/// A question.
#[derive(Clone, Debug, Deserialize)]
pub struct Question {
    /// `pd-multi-0001`.
    pub id: String,
    /// `multi` or `simple`.
    pub kind: String,
    /// `tune` or `final`.
    pub split: String,
    /// `platform-docs` or `benchmark`.
    pub source: String,
    /// The question.
    pub question: String,
    /// The reference answer.
    pub answer: String,
    /// The documents that support it.
    pub supporting: Vec<Support>,
    /// What each document contributes, when the set says.
    #[serde(default)]
    pub needs: Vec<String>,
}

impl Question {
    /// The namespace of the index the question is asked in.
    #[must_use]
    pub fn space(&self) -> &'static str {
        if self.source == "benchmark" {
            "musique"
        } else {
            "docs"
        }
    }

    /// The supporting documents, each once.
    #[must_use]
    pub fn documents(&self) -> BTreeSet<String> {
        self.supporting.iter().map(|s| s.doc.clone()).collect()
    }

    /// The facts the judge is told an answer needs: what each document
    /// contributes, else the supporting quotes.
    #[must_use]
    pub fn facts(&self) -> Vec<String> {
        if self.needs.is_empty() {
            self.supporting.iter().map(|s| s.quote.clone()).collect()
        } else {
            self.needs.clone()
        }
    }
}

/// Reads the question file.
///
/// # Errors
/// A message when the file cannot be read or a line does not parse.
pub fn read(path: &Path) -> Res<Vec<Question>> {
    let text = std::fs::read_to_string(path).map_err(|e| format!("{}: {e}", path.display()))?;
    text.lines()
        .filter(|line| !line.trim().is_empty())
        .enumerate()
        .map(|(i, line)| {
            serde_json::from_str::<Question>(line)
                .map_err(|e| format!("{} line {}: {e}", path.display(), i + 1))
        })
        .collect()
}

/// The questions to run: of the split (`tune`, `final` or `all`), of the
/// listed ids when there are any, and whose supporting documents are all in
/// the corpus. The second list holds the ids left out for a missing document.
///
/// # Errors
/// A message when the split is none of the three, an id is unknown, or an
/// id belongs to another split than the one asked for.
pub fn select(
    all: &[Question],
    split: &str,
    ids: &[String],
    present: &BTreeSet<String>,
) -> Res<(Vec<Question>, Vec<String>)> {
    if !["tune", "final", "all"].contains(&split) {
        return Err(format!("the split is tune, final or all, not {split}"));
    }
    for id in ids {
        let Some(q) = all.iter().find(|q| &q.id == id) else {
            return Err(format!("there is no question {id}"));
        };
        if split != "all" && q.split != split {
            return Err(format!(
                "the question {id} is in the {} split, not in {split}",
                q.split
            ));
        }
    }
    let mut chosen = Vec::new();
    let mut left_out = Vec::new();
    for q in all {
        let in_split = split == "all" || q.split == split;
        let wanted = ids.is_empty() || ids.contains(&q.id);
        if !(in_split && wanted) {
            continue;
        }
        if q.documents().iter().all(|d| present.contains(d)) {
            chosen.push(q.clone());
        } else {
            left_out.push(q.id.clone());
        }
    }
    Ok((chosen, left_out))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn question(id: &str, split: &str, docs: &[&str]) -> Question {
        Question {
            id: id.to_owned(),
            kind: "multi".to_owned(),
            split: split.to_owned(),
            source: "platform-docs".to_owned(),
            question: "q".to_owned(),
            answer: "a".to_owned(),
            supporting: docs
                .iter()
                .map(|d| Support {
                    doc: (*d).to_owned(),
                    quote: format!("quote of {d}"),
                })
                .collect(),
            needs: Vec::new(),
        }
    }

    #[test]
    fn a_question_line_parses_and_ignores_the_fields_it_does_not_use() {
        let line = r#"{"id":"pd-simple-1","kind":"simple","split":"tune","source":"platform-docs","form":"lookup","question":"q?","answer":"a","supporting":[{"doc":"x.md","section":"S","quote":"qq"}],"answer_aliases":["b"],"pool":["p"]}"#;
        let q: Question = serde_json::from_str(line).expect("parse");
        assert_eq!(q.id, "pd-simple-1");
        assert_eq!(q.facts(), vec!["qq"]);
        assert_eq!(q.space(), "docs");
    }

    #[test]
    fn the_facts_are_the_needs_when_there_are_any() {
        let mut q = question("a", "tune", &["x.md"]);
        q.needs = vec!["first".to_owned()];
        assert_eq!(q.facts(), vec!["first"]);
    }

    #[test]
    fn a_question_with_a_document_outside_the_corpus_is_left_out_not_dropped_silently() {
        let all = vec![
            question("a", "tune", &["x.md"]),
            question("b", "tune", &["x.md", "y.md"]),
            question("c", "final", &["x.md"]),
        ];
        let present: BTreeSet<String> = ["x.md".to_owned()].into_iter().collect();
        let (chosen, left_out) = select(&all, "tune", &[], &present).expect("select");
        assert_eq!(
            chosen.iter().map(|q| q.id.as_str()).collect::<Vec<_>>(),
            vec!["a"]
        );
        assert_eq!(left_out, vec!["b"]);
    }

    #[test]
    fn ids_narrow_the_choice_and_an_unknown_id_is_refused() {
        let all = vec![
            question("a", "tune", &["x.md"]),
            question("b", "tune", &["x.md"]),
        ];
        let present: BTreeSet<String> = ["x.md".to_owned()].into_iter().collect();
        let (chosen, _) = select(&all, "all", &["b".to_owned()], &present).expect("select");
        assert_eq!(chosen.len(), 1);
        assert!(select(&all, "all", &["zz".to_owned()], &present).is_err());
        assert!(select(&all, "dev", &[], &present).is_err());
        // an id of the other split is refused, not dropped: it cannot be used to get round the split
        let mixed = vec![
            question("a", "tune", &["x.md"]),
            question("c", "final", &["x.md"]),
        ];
        assert!(select(&mixed, "tune", &["c".to_owned()], &present).is_err());
        assert!(select(&mixed, "final", &["c".to_owned()], &present).is_ok());
    }
}
