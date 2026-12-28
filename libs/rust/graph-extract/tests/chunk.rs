//! Per-chunk extraction with recorded model answers: a page and a ticket, and
//! the loop that retries and repairs.

use elitea_graph_extract::ask::{Model, Unanswered, ask_checked, ask_json, unwrap_list};
use elitea_graph_extract::chunk::{Passage, extract, read_answer};
use elitea_graph_extract::{Extraction, Origin};
use serde_json::{Value, json};
use std::cell::{Cell, RefCell};
use std::collections::VecDeque;
use std::future::{Future, Ready, ready};
use std::task::{Context, Poll, Waker};

const PAGE: &str = include_str!("fixtures/confluence_page.md");
const PAGE_ANSWER: &str = include_str!("fixtures/confluence_answer.txt");
const TICKET: &str = include_str!("fixtures/jira_ticket.txt");
const TICKET_ANSWER: &str = include_str!("fixtures/jira_answer.txt");

type AskFn<'a> = Box<dyn Fn(String) -> Ready<Result<String, String>> + 'a>;
type ClassifyFn = Box<dyn Fn(String) -> Unanswered<String>>;
type PauseFn<'a> = Box<dyn Fn(u32) -> Ready<Result<(), String>> + 'a>;

/// The futures of these tests are ready at once.
fn block_on<F: Future>(future: F) -> F::Output {
    let mut future = std::pin::pin!(future);
    let mut context = Context::from_waker(Waker::noop());
    for _ in 0..1000 {
        if let Poll::Ready(value) = future.as_mut().poll(&mut context) {
            return value;
        }
    }
    panic!("the future did not finish");
}

/// A model that gives the recorded answers in turn and counts its calls.
struct Script {
    answers: RefCell<VecDeque<Result<String, String>>>,
    prompts: RefCell<Vec<String>>,
    pauses: Cell<u32>,
}

impl Script {
    fn new(answers: Vec<Result<String, String>>) -> Self {
        Self {
            answers: RefCell::new(answers.into()),
            prompts: RefCell::new(Vec::new()),
            pauses: Cell::new(0),
        }
    }

    fn asked(&self) -> usize {
        self.prompts.borrow().len()
    }

    fn model(&self) -> Model<AskFn<'_>, ClassifyFn, PauseFn<'_>> {
        Model {
            ask: Box::new(|prompt: String| {
                self.prompts.borrow_mut().push(prompt);
                ready(
                    self.answers
                        .borrow_mut()
                        .pop_front()
                        .unwrap_or_else(|| Err("the script ran out".to_owned())),
                )
            }),
            classify: Box::new(|error: String| {
                if error.starts_with("stop") {
                    Unanswered::Ended(error)
                } else if error.starts_with("busy") {
                    Unanswered::Transient(error)
                } else {
                    Unanswered::Persistent(error)
                }
            }),
            pause: Box::new(|_attempt: u32| {
                self.pauses.set(self.pauses.get() + 1);
                ready(Ok(()))
            }),
        }
    }
}

fn page() -> Passage<'static> {
    Passage {
        document: "wiki/payments-migration",
        chunk: "c1",
        title: "Payments platform migration",
        text: PAGE,
    }
}

fn names(extraction: &Extraction) -> Vec<(&str, &str)> {
    extraction
        .entities
        .iter()
        .map(|entity| (entity.name.as_str(), entity.kind.as_str()))
        .collect()
}

#[test]
fn a_page_gives_its_entities_relations_and_claims() {
    let script = Script::new(vec![Ok(PAGE_ANSWER.to_owned())]);
    let extraction = block_on(extract(&script.model(), &page(), &[], 3)).expect("extracted");
    assert_eq!(script.asked(), 1);
    assert_eq!(
        names(&extraction),
        vec![
            ("Payments team", "team"),
            ("Maria Lopez", "person"),
            ("Checkout Service", "service"),
            ("Billing Monolith", "service"),
            ("Ledger API", "service"),
            ("Refund Handler", "other"),
        ]
    );
    let checkout = &extraction.entities[2];
    assert_eq!(
        checkout.description, "Takes card payments at checkout, for every order.",
        "the longer description of a repeat is kept"
    );
    let relations: Vec<(&str, &str, &str)> = extraction
        .relations
        .iter()
        .map(|r| {
            (
                r.source.name.as_str(),
                r.target.name.as_str(),
                r.kind.as_str(),
            )
        })
        .collect();
    assert_eq!(
        relations,
        vec![
            ("Maria Lopez", "Payments team", "leads"),
            ("Checkout Service", "Ledger API", "depends_on"),
            ("Checkout Service", "Billing Monolith", "migrates_from"),
            ("Ledger API", "Refund Handler", "handles"),
        ]
    );
    let strengths: Vec<u64> = extraction
        .relations
        .iter()
        .map(|r| r.weight.to_bits())
        .collect();
    assert_eq!(
        strengths,
        [0.9_f64, 1.0, 0.8, 0.5].map(f64::to_bits).to_vec(),
        "weights are 1 to 10 over 10, the strongest of a repeat, 5 when missing"
    );
    let claims: Vec<(&str, Option<&str>)> = extraction
        .claims
        .iter()
        .map(|c| (c.text.as_str(), c.subject.as_ref().map(|s| s.name.as_str())))
        .collect();
    assert_eq!(
        claims,
        vec![
            (
                "The Billing Monolith is switched off once the Ledger API handles all refunds.",
                Some("Billing Monolith")
            ),
            ("The migration finishes in the third quarter of 2026.", None),
        ]
    );
}

#[test]
fn every_record_keeps_its_chunk_and_document() {
    let script = Script::new(vec![Ok(PAGE_ANSWER.to_owned())]);
    let extraction = block_on(extract(&script.model(), &page(), &[], 3)).expect("extracted");
    let origin = Origin::new("wiki/payments-migration", "c1");
    assert!(extraction.entities.iter().all(|e| e.origin == origin));
    assert!(extraction.relations.iter().all(|r| r.origin == origin));
    assert!(extraction.claims.iter().all(|c| c.origin == origin));
    let sent = script.prompts.borrow();
    assert!(sent[0].contains("Payments platform migration"));
    assert!(sent[0].contains("Maria Lopez, is moving the Checkout Service"));
}

#[test]
fn a_cut_off_ticket_answer_is_repaired() {
    let ticket = Passage {
        document: "jira/PAY-412",
        chunk: "c0",
        title: "PAY-412",
        text: TICKET,
    };
    let script = Script::new(vec![Ok(TICKET_ANSWER.to_owned())]);
    let extraction = block_on(extract(&script.model(), &ticket, &[], 3)).expect("repaired");
    assert_eq!(script.asked(), 1, "repair needs no second call");
    assert_eq!(
        names(&extraction),
        vec![
            ("PAY-412", "ticket"),
            ("PAY-430", "ticket"),
            ("Tomas Berg", "person"),
            ("Ledger API", "service"),
        ]
    );
    let relations: Vec<(&str, &str, &str)> = extraction
        .relations
        .iter()
        .map(|r| {
            (
                r.source.name.as_str(),
                r.target.name.as_str(),
                r.kind.as_str(),
            )
        })
        .collect();
    assert_eq!(
        relations,
        vec![
            ("PAY-412", "PAY-430", "blocks"),
            ("Tomas Berg", "PAY-412", "assigned_to"),
        ]
    );
    assert_eq!(
        extraction.claims[0].text,
        "The Ledger API rejects a refund that is lower than the captured amount."
    );
}

#[test]
fn an_answer_that_is_not_json_is_asked_again() {
    let script = Script::new(vec![
        Ok("Sorry, I cannot do that.".to_owned()),
        Ok(PAGE_ANSWER.to_owned()),
    ]);
    let extraction = block_on(extract(&script.model(), &page(), &[], 3)).expect("second try");
    assert_eq!(script.asked(), 2);
    assert_eq!(script.pauses.get(), 1, "one wait, between the two tries");
    assert_eq!(extraction.entities.len(), 6);
}

#[test]
fn every_attempt_failing_reports_the_last_failure() {
    let script = Script::new(vec![Ok("no".to_owned()); 3]);
    let result = block_on(extract(&script.model(), &page(), &[], 3));
    assert_eq!(
        result,
        Err(Unanswered::Persistent("the answer is not JSON".to_owned()))
    );
    assert_eq!(script.asked(), 3);
    assert_eq!(script.pauses.get(), 2, "no wait after the last try");

    let busy = Script::new(vec![Err("busy: try later".to_owned()); 2]);
    assert_eq!(
        block_on(extract(&busy.model(), &page(), &[], 2)),
        Err(Unanswered::Transient("busy: try later".to_owned()))
    );
}

#[test]
fn a_stop_ends_the_loop_at_once() {
    let script = Script::new(vec![
        Err("stop: requested".to_owned()),
        Ok(PAGE_ANSWER.to_owned()),
    ]);
    assert_eq!(
        block_on(extract(&script.model(), &page(), &[], 3)),
        Err(Unanswered::Ended("stop: requested".to_owned()))
    );
    assert_eq!(script.asked(), 1);
    assert_eq!(script.pauses.get(), 0);
}

#[test]
fn a_chunk_without_text_is_not_sent_to_the_model() {
    let script = Script::new(Vec::new());
    let blank = Passage {
        text: " \n\t ",
        ..page()
    };
    assert_eq!(
        block_on(extract(&script.model(), &blank, &[], 3)),
        Ok(Extraction::default())
    );
    assert_eq!(script.asked(), 0);
}

#[test]
fn at_least_one_attempt_is_made() {
    let script = Script::new(vec![Ok("[1, 2]".to_owned())]);
    let answer = block_on(ask_json(&script.model(), "prompt", 0)).expect("answered");
    assert_eq!(answer, vec![json!(1), json!(2)]);
}

#[test]
fn an_answer_without_the_three_lists_reads_as_nothing() {
    let origin = Origin::new("d", "c");
    for answer in [
        vec![json!({"unrelated": 1})],
        vec![json!([{"name": "x"}])],
        Vec::new(),
    ] {
        assert_eq!(read_answer(&answer, &origin, &[]), Extraction::default());
    }
}

#[test]
fn the_index_can_add_entity_types() {
    let origin = Origin::new("d", "c");
    let answer = [json!({"entities": [
        {"name": "Falcon", "type": "Data Product", "description": ""},
        {"name": "Mercury", "type": "data-product", "description": ""},
        {"name": "Venus", "type": "planet", "description": ""},
    ]})];
    let extra = ["data product".to_owned()];
    let read = read_answer(&answer, &origin, &extra);
    assert_eq!(
        names(&read),
        vec![
            ("Falcon", "data_product"),
            ("Mercury", "data_product"),
            ("Venus", "other"),
        ]
    );
}

#[test]
fn a_relation_to_an_entity_that_was_not_listed_adds_it() {
    let origin = Origin::new("d", "c");
    let answer = [json!({
        "entities": [{"name": "A", "type": "team", "description": ""}],
        "relations": [
            {"source": "A", "target": "B", "type": "", "description": "", "weight": 99},
            {"source": "", "target": "A", "type": "x", "description": ""},
        ],
        "claims": [{"text": "A owns B.", "subject": "C"}],
    })];
    let read = read_answer(&answer, &origin, &[]);
    assert_eq!(
        names(&read),
        vec![("A", "team"), ("B", "other"), ("C", "other")]
    );
    assert_eq!(read.relations.len(), 1);
    assert_eq!(read.relations[0].kind, "related_to");
    assert_eq!(
        read.relations[0].weight.to_bits(),
        1.0_f64.to_bits(),
        "capped at 10 of 10"
    );
}

/// The answer the schema describes, copied into the answer: its lists are
/// descriptions, not lists.
const SCHEMA_COPY: &str = r#"{"type": "object", "properties": {"entities": {"type": "array", "items": {"type": "object"}}, "relations": {"type": "array"}, "claims": {"type": "array"}}}"#;

#[test]
fn a_copy_of_the_schema_is_asked_again_and_the_next_answer_is_used() {
    let script = Script::new(vec![Ok(SCHEMA_COPY.to_owned()), Ok(PAGE_ANSWER.to_owned())]);
    let extraction = block_on(extract(&script.model(), &page(), &[], 3)).expect("answered");
    assert_eq!(script.asked(), 2);
    assert_ne!(extraction.entities.len(), 0);
}

#[test]
fn an_answer_of_the_wrong_form_every_time_is_unanswered_not_empty() {
    let wrong = [
        SCHEMA_COPY,
        r#"{"unrelated": 1}"#,
        r#"{"entities": {"a": 1}}"#,
        r#"[{"name": "x"}]"#,
    ];
    for answer in wrong {
        let script = Script::new(vec![Ok(answer.to_owned()); 3]);
        let result = block_on(extract(&script.model(), &page(), &[], 3));
        assert!(
            matches!(&result, Err(Unanswered::Persistent(reason)) if reason.contains("wrong form")),
            "{answer}: {result:?}"
        );
        assert_eq!(script.asked(), 3, "{answer}: no more than the attempts");
    }
}

#[test]
fn an_empty_list_and_empty_lists_are_honest_answers() {
    for answer in ["[]", r#"{"entities": [], "relations": [], "claims": []}"#] {
        let script = Script::new(vec![Ok(answer.to_owned())]);
        let extraction = block_on(extract(&script.model(), &page(), &[], 3)).expect("answered");
        assert_eq!(extraction, Extraction::default(), "{answer}");
        assert_eq!(script.asked(), 1, "{answer}");
    }
}

#[test]
fn schema_copy_holding_the_content_is_unwrapped() {
    let wrapped = r#"{"type": "object", "properties": {"entities": [{"name": "Billing", "type": "service", "description": "d"}], "relations": [], "claims": []}}"#;
    let script = Script::new(vec![Ok(wrapped.to_owned())]);
    let extraction = block_on(extract(&script.model(), &page(), &[], 3)).expect("answered");
    assert_eq!(script.asked(), 1);
    assert_eq!(extraction.entities.len(), 1);
    assert_eq!(extraction.entities[0].name, "Billing");
}

fn is_named(value: &Value) -> bool {
    value.get("name").is_some()
}

#[test]
fn a_list_in_an_object_is_unwrapped_only_when_it_is_unambiguous() {
    let one = vec![json!({"entities": [{"name": "a"}, {"name": "b"}]})];
    assert_eq!(
        unwrap_list(one, &["entities"], is_named),
        vec![json!({"name": "a"}), json!({"name": "b"})]
    );
    let nested = vec![json!({"type": "object", "properties": {"entities": [{"name": "a"}]}})];
    assert_eq!(
        unwrap_list(nested, &["entities"], is_named),
        vec![json!({"name": "a"})]
    );
    // An item itself, two keys with lists, a value that is no list, several
    // objects: left as they are.
    let item = vec![json!({"name": "a", "entities": [{"name": "b"}]})];
    assert_eq!(unwrap_list(item.clone(), &["entities"], is_named), item);
    let two = vec![json!({"entities": [{"name": "a"}], "items": [{"name": "b"}]})];
    assert_eq!(
        unwrap_list(two.clone(), &["entities", "items"], is_named),
        two
    );
    let schema = vec![json!({"properties": {"entities": {"type": "array"}}})];
    assert_eq!(unwrap_list(schema.clone(), &["entities"], is_named), schema);
    let many = vec![json!({"entities": [{"name": "a"}]}), json!({"x": 1})];
    assert_eq!(unwrap_list(many.clone(), &["entities"], is_named), many);
}

#[test]
fn the_check_decides_the_retry() {
    let script = Script::new(vec![Ok("[1]".to_owned()), Ok("[2]".to_owned())]);
    let only_two = |answer: Vec<Value>| {
        if answer == vec![json!(2)] {
            Ok(answer)
        } else {
            Err("not two".to_owned())
        }
    };
    let answer = block_on(ask_checked(&script.model(), "p", 3, only_two)).expect("answered");
    assert_eq!(answer, vec![json!(2)]);
    assert_eq!(script.asked(), 2);
    assert_eq!(script.pauses.get(), 1);
}

#[test]
fn null_is_nothing_and_a_string_is_the_wrong_form() {
    let wrapped_null = vec![json!({"entities": null})];
    assert_eq!(
        unwrap_list(wrapped_null, &["entities"], is_named),
        Vec::<Value>::new()
    );
    let wrapped_string = vec![json!({"entities": "none"})];
    assert_eq!(
        unwrap_list(wrapped_string.clone(), &["entities"], is_named),
        wrapped_string
    );
    // In the prose extractor: null lists are an answer, a string is not.
    let null_lists = Script::new(vec![Ok(
        r#"{"entities": null, "relations": [], "claims": null}"#.to_owned(),
    )]);
    let extraction = block_on(extract(&null_lists.model(), &page(), &[], 3)).expect("answered");
    assert_eq!(extraction, Extraction::default());
    let string_list = Script::new(vec![Ok(r#"{"entities": "none"}"#.to_owned()); 3]);
    let result = block_on(extract(&string_list.model(), &page(), &[], 3));
    assert!(
        matches!(result, Err(Unanswered::Persistent(_))),
        "{result:?}"
    );
}
