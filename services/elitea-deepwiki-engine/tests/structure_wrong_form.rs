//! A structure answer the planner cannot use is said, not hidden: the wiki
//! falls back to one page, and the run's user is told so (#4755).

use elitea_deepwiki_engine::errors::EngineError;
use elitea_deepwiki_engine::llm::ChatRequest;
use elitea_deepwiki_engine::structure::analysis::{self, AnalysisSummary, RepositoryAnalysis};
use elitea_deepwiki_engine::structure::classic_structure_noted;
use elitea_deepwiki_engine::structure::model::ChatModel;
use serde_json::{Value, json};
use std::future::{Future, ready};
use std::sync::Mutex;

/// A model that always gives the same answer.
struct Fixed(String);

impl ChatModel for Fixed {
    fn complete(
        &self,
        _request: &ChatRequest,
    ) -> impl Future<Output = Result<String, EngineError>> + Send {
        ready(Ok(self.0.clone()))
    }
}

fn repository() -> RepositoryAnalysis {
    RepositoryAnalysis {
        repository_context: String::new(),
        repository_tree: "Total files: 1".to_owned(),
        readme_content: analysis::NO_README.to_owned(),
        summary: AnalysisSummary::new(&["a/b.py".to_owned()], analysis::NO_README),
        files: vec!["a/b.py".to_owned()],
        record: Some("acme-notes-main".to_owned()),
    }
}

fn structure() -> Value {
    json!({
        "wiki_title": "Notes", "overview": "o", "total_pages": 2,
        "sections": [{
            "section_name": "Core", "section_order": 1, "description": "d", "rationale": "r",
            "pages": [
                {"page_name": "Intro", "page_order": 1, "description": "d", "content_focus": "c", "rationale": "r"},
                {"page_name": "Design", "page_order": 2, "description": "d", "content_focus": "c", "rationale": "r"},
            ],
        }],
    })
}

async fn planned(answer: &str) -> (Vec<String>, Vec<String>) {
    let model = Fixed(answer.to_owned());
    let planned = classic_structure_noted(&model, &repository(), 2)
        .await
        .expect("plans");
    let pages = planned
        .spec
        .sections
        .iter()
        .flat_map(|section| section.pages.iter().map(|page| page.page_name.clone()))
        .collect();
    (pages, planned.notices)
}

#[tokio::test]
async fn json_of_the_wrong_form_is_told_to_the_user() {
    for answer in [
        r#"{"unrelated": 1}"#,
        "[1, 2, 3]",
        r#"{"sections": "none"}"#,
    ] {
        let (pages, notices) = planned(answer).await;
        assert_eq!(pages, ["Overview"], "{answer}");
        assert_eq!(notices.len(), 1, "{answer}: {notices:?}");
        assert!(
            notices[0].contains("one page, Overview") && notices[0].contains("could not be used"),
            "{answer}: {notices:?}"
        );
    }
}

#[tokio::test]
async fn an_answer_without_json_is_told_to_the_user() {
    let (pages, notices) = planned("I am sorry, I cannot plan a wiki.").await;
    assert_eq!(pages, ["Overview"]);
    assert_eq!(notices.len(), 1, "{notices:?}");
    assert!(notices[0].contains("holds no JSON"), "{notices:?}");
}

#[tokio::test]
async fn a_structure_in_the_right_form_has_no_notice() {
    let (pages, notices) = planned(&structure().to_string()).await;
    assert_eq!(pages, ["Intro", "Design"]);
    assert!(notices.is_empty(), "{notices:?}");
}

#[tokio::test]
async fn a_structure_wrapped_in_a_copy_of_the_schema_is_unwrapped() {
    let wrapped = json!({"type": "object", "properties": structure()});
    let (pages, notices) = planned(&wrapped.to_string()).await;
    assert_eq!(pages, ["Intro", "Design"]);
    assert!(notices.is_empty(), "{notices:?}");
    // A copy of the schema that holds no structure is not unwrapped.
    let schema = json!({"type": "object", "properties": {"sections": {"type": "array"}}});
    let (pages, notices) = planned(&schema.to_string()).await;
    assert_eq!(pages, ["Overview"]);
    assert_eq!(notices.len(), 1);
}

/// A model that gives its answers in turn and counts the asks.
struct InTurn(Mutex<Vec<String>>, Mutex<usize>);

impl ChatModel for InTurn {
    fn complete(
        &self,
        _request: &ChatRequest,
    ) -> impl Future<Output = Result<String, EngineError>> + Send {
        *self.1.lock().expect("lock") += 1;
        let answer = self.0.lock().expect("lock").remove(0);
        ready(Ok(answer))
    }
}

#[tokio::test]
async fn a_wrong_answer_is_asked_again_once_and_the_next_is_used() {
    for first in ["not json at all", r#"{"unrelated": 1}"#] {
        let model = InTurn(
            Mutex::new(vec![first.to_owned(), structure().to_string()]),
            Mutex::new(0),
        );
        let planned = classic_structure_noted(&model, &repository(), 2)
            .await
            .expect("plans");
        assert_eq!(planned.spec.sections[0].pages.len(), 2, "{first}");
        assert!(planned.notices.is_empty(), "{first}");
        assert_eq!(*model.1.lock().expect("lock"), 2, "{first}");
    }
}

#[tokio::test]
async fn a_second_wrong_answer_is_the_visible_fallback_after_two_asks_only() {
    let model = InTurn(
        Mutex::new(vec![r#"{"unrelated": 1}"#.to_owned(), "[1]".to_owned()]),
        Mutex::new(0),
    );
    let planned = classic_structure_noted(&model, &repository(), 2)
        .await
        .expect("plans");
    assert_eq!(planned.notices.len(), 1);
    assert_eq!(
        *model.1.lock().expect("lock"),
        2,
        "no more than the attempts"
    );
    // One attempt is Python's single ask.
    let model = InTurn(Mutex::new(vec!["[1]".to_owned()]), Mutex::new(0));
    classic_structure_noted(&model, &repository(), 1)
        .await
        .expect("plans");
    assert_eq!(*model.1.lock().expect("lock"), 1);
}
