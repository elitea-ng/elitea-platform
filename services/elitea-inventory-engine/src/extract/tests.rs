use super::*;
use std::fmt::Write as _;
use std::sync::Mutex;
use std::sync::atomic::{AtomicUsize, Ordering};

/// A model that answers by prompt kind, recording every prompt.
fn scripted(
    entity: impl Fn(&str) -> String + Send + Sync + 'static,
    fact: impl Fn(&str) -> String + Send + Sync + 'static,
    relation: impl Fn(&str) -> String + Send + Sync + 'static,
) -> (Model, Arc<Mutex<Vec<String>>>) {
    let seen = Arc::new(Mutex::new(Vec::new()));
    let log = Arc::clone(&seen);
    let entity = Arc::new(entity);
    let fact = Arc::new(fact);
    let relation = Arc::new(relation);
    let model = Model::new(move |prompt: String| {
        log.lock().map(|mut l| l.push(prompt.clone())).ok();
        let answer = if prompt.starts_with("Extract semantic entities") {
            entity(&prompt)
        } else if prompt.starts_with("Extract SEMANTIC relationships") {
            relation(&prompt)
        } else {
            fact(&prompt)
        };
        Box::pin(async move { Ok(answer) })
    });
    (model, seen)
}

fn quick() -> Tuning {
    Tuning {
        retry_unit: Duration::ZERO,
        ..Tuning::default()
    }
}

#[tokio::test]
async fn entities_and_facts_are_converted_as_the_python_pipeline_did() {
    let (model, seen) = scripted(
        |_| {
            r#"```json
[
 {"id": "x1", "type": "Business Rules", "name": "Refund window", "line_start": 4, "line_end": 4,
  "properties": {"description": "30 days", "name": "Refund window"}},
 {"id": "x2", "type": "class", "name": "Users", "line_start": 1, "line_end": 9, "properties": {}},
 {"id": "x3", "type": "business_rule", "name": "refund_window", "line_start": 7, "line_end": 12,
  "properties": {"owner": "billing"}}
]
```"#
                .to_owned()
        },
        |prompt| {
            if prompt.starts_with("Analyze the following code") {
                r#"[{"fact_type": "behavior", "subject": "refund", "predicate": "sends", "object": "email", "line_start": 2, "line_end": 3, "confidence": 0.9}]"#.to_owned()
            } else {
                r#"[{"fact_type": "decision", "title": "Use Postgres", "line_start": 1, "line_end": 2},
                    {"fact_type": "opinion", "title": "dropped"},
                    {"fact_type": "decision", "title": "unknown"}]"#
                    .to_owned()
            }
        },
        |_| "[]".to_owned(),
    );
    let parser_names: HashSet<String> = ["users".to_owned()].into_iter().collect();
    let text = "line\n".repeat(30);
    let stop = StopSignal::default();
    let Ok(extraction) = extract_file(
        &model,
        &FileInput {
            path: "docs/refunds.md",
            text: &text,
            content_hash: "h",
            source_toolkit: "repo",
            parser_names: &parser_names,
        },
        quick(),
        &stop,
    )
    .await
    else {
        panic!("extracts");
    };
    let kinds: Vec<(&str, &str)> = extraction
        .entities
        .iter()
        .map(|e| (e.name.as_str(), e.entity_type.as_str()))
        .collect();
    // As the Python pipeline: the extractor deduplicates by the RAW type
    // and the file by the exact lowercased name, so "Business Rules" /
    // "Refund window" and "business_rule" / "refund_window" stay two (and
    // normalise differently: the map sends `business_rule` to `rule`).
    assert_eq!(
        kinds,
        [
            ("Refund window", "business_rule"),
            ("refund_window", "rule"),
            ("Use Postgres", "fact")
        ],
        "the parser's class is dropped; the text fact keeps its title"
    );
    let rule = &extraction.entities[0];
    assert_eq!(
        rule.id,
        entity_id("business_rule", "Refund window", Some("docs/refunds.md"))
    );
    assert_eq!(
        rule.citation.line_start,
        Some(2),
        "a one-line range widens to five"
    );
    assert_eq!(rule.citation.line_end, Some(6));
    assert_eq!(rule.properties["source_toolkit"], json!("repo"));
    assert_eq!(
        rule.properties["properties"]["description"],
        json!("30 days")
    );
    let fact = &extraction.entities[2];
    assert_eq!(fact.properties["fact_type"], json!("decision"));
    assert_eq!(fact.properties["confidence"], json!(0.7));
    assert_eq!(
        fact.id,
        entity_id("fact", "decision_Use Postgres", Some("docs/refunds.md"))
    );
    let prompts = seen.lock().map(|p| p.clone()).unwrap_or_default();
    assert!(
        prompts
            .iter()
            .any(|p| p.contains("   1 | line") && p.contains("Source file: docs/refunds.md"))
    );
}

#[tokio::test]
async fn citations_past_the_first_chunk_are_absolute() {
    let (model, _) = scripted(
        |prompt| {
            if prompt.contains("SECOND") {
                r#"[{"type": "feature", "name": "Second part", "line_start": 2, "line_end": 6}]"#
                    .to_owned()
            } else {
                "[]".to_owned()
            }
        },
        |_| "[]".to_owned(),
        |_| "[]".to_owned(),
    );
    // Past one document chunk (4,000 characters).
    let first = "first paragraph words\n".repeat(200);
    let text = format!("{first}\n\nSECOND\n{}", "more words here\n".repeat(30));
    let start = chunk::chunks("a.md", &text)
        .into_iter()
        .find(|c| c.text.contains("SECOND"))
        .map(|c| c.start_line)
        .unwrap_or_default();
    assert!(start > 1);
    let Ok(extraction) = extract_file(
        &model,
        &FileInput {
            path: "a.md",
            text: &text,
            content_hash: "h",
            source_toolkit: "repo",
            parser_names: &HashSet::new(),
        },
        quick(),
        &StopSignal::default(),
    )
    .await
    else {
        panic!("extracts");
    };
    let entity = extraction
        .entities
        .first()
        .unwrap_or_else(|| panic!("the entity"));
    assert_eq!(entity.citation.line_start, i64::try_from(start + 1).ok());
}

#[tokio::test]
async fn a_failing_call_is_retried_then_counted() {
    let calls = Arc::new(AtomicUsize::new(0));
    let counter = Arc::clone(&calls);
    let model = Model::new(move |prompt: String| {
        let n = counter.fetch_add(1, Ordering::SeqCst);
        Box::pin(async move {
            if !prompt.starts_with("Extract semantic entities") {
                return Ok("[]".to_owned());
            }
            match n {
                0 => Err(failing_model()),
                1 => Ok("I cannot answer that".to_owned()),
                _ => Ok(r#"[{"type": "feature", "name": "Late"}]"#.to_owned()),
            }
        })
    });
    let Ok(extraction) = extract_file(
        &model,
        &FileInput {
            path: "a.md",
            text: "text\n",
            content_hash: "h",
            source_toolkit: "repo",
            parser_names: &HashSet::new(),
        },
        quick(),
        &StopSignal::default(),
    )
    .await
    else {
        panic!("extracts");
    };
    assert_eq!(extraction.entities.len(), 1, "the third attempt answered");

    let failing = Model::new(|_| Box::pin(async { Err(failing_model()) }));
    let Ok(extraction) = extract_file(
        &failing,
        &FileInput {
            path: "a.md",
            text: "text\n",
            content_hash: "h",
            source_toolkit: "repo",
            parser_names: &HashSet::new(),
        },
        quick(),
        &StopSignal::default(),
    )
    .await
    else {
        panic!("a failed chunk is not a failed file");
    };
    assert_eq!(extraction.failed_chunks, 1);
    assert_eq!(extraction.entities, []);
}

#[tokio::test]
async fn a_stop_ends_the_extraction() {
    let stop = StopSignal::default();
    stop.request();
    let model = Model::new(|_| Box::pin(async { Ok("[]".to_owned()) }));
    let outcome = extract_file(
        &model,
        &FileInput {
            path: "a.md",
            text: "x\n",
            content_hash: "h",
            source_toolkit: "repo",
            parser_names: &HashSet::new(),
        },
        quick(),
        &stop,
    )
    .await;
    assert!(outcome.is_err_and(|e| e == EngineError::cancelled()));
}

#[test]
fn references_resolve_strictly_then_by_overlap() {
    let resolver = IdResolver::new([
        ("a1", "Payment Service", "service"),
        ("b2", "refund_policy_document", "document"),
        ("c3", "get", "function"),
    ]);
    assert_eq!(resolver.resolve("a1").as_deref(), Some("a1"));
    assert_eq!(resolver.resolve("payment service").as_deref(), Some("a1"));
    assert_eq!(resolver.resolve("Payment-Service").as_deref(), Some("a1"));
    assert_eq!(
        resolver.resolve("service:payment_service").as_deref(),
        Some("a1")
    );
    assert_eq!(
        resolver.resolve("refund_policy").as_deref(),
        Some("b2"),
        "a long substring"
    );
    assert_eq!(
        resolver.resolve("policy document refund").as_deref(),
        Some("b2"),
        "word overlap"
    );
    assert_eq!(resolver.resolve("payments"), None);
    assert_eq!(resolver.resolve("go"), None);
}

#[tokio::test]
async fn relations_resolve_and_low_confidence_ones_are_dropped() {
    let (model, seen) = scripted(
        |_| "[]".to_owned(),
        |_| "[]".to_owned(),
        |_| {
            r#"[{"source_id": "e1", "relation_type": "documents", "target_id": "Refund Window", "confidence": 0.9},
                {"source_id": "e1", "relation_type": "related_to", "target_id": "e2", "confidence": 0.3},
                {"source_id": "e1", "relation_type": "uses", "target_id": "nowhere", "confidence": 0.9},
                {"source_id": "e2", "relation_type": "owned_by", "target_id": "e1"}]"#
                .to_owned()
        },
    );
    let resolver = IdResolver::new([
        ("e1", "Refunds Guide", "document"),
        ("e2", "Refund Window", "rule"),
    ]);
    let entities = vec![
        (
            "e1".to_owned(),
            "Refunds Guide".to_owned(),
            "document".to_owned(),
        ),
        (
            "e2".to_owned(),
            "Refund Window".to_owned(),
            "rule".to_owned(),
        ),
        ("e3".to_owned(), "get".to_owned(), "function".to_owned()),
    ];
    let Ok(Some(relations)) = extract_relations(
        &model,
        "docs/r.md",
        "the text",
        &entities,
        &resolver,
        quick(),
        &StopSignal::default(),
    )
    .await
    else {
        panic!("extracts");
    };
    let found: Vec<(&str, &str, &str)> = relations
        .iter()
        .map(|r| {
            (
                r.source_id.as_deref().unwrap_or_default(),
                r.relation_type.as_str(),
                r.target_id.as_deref().unwrap_or_default(),
            )
        })
        .collect();
    assert_eq!(
        found,
        [("e1", "documents", "e2")],
        "no confidence counts as 0"
    );
    assert_eq!(relations[0].discovered_in_file, "docs/r.md");
    let prompts = seen.lock().map(|p| p.clone()).unwrap_or_default();
    let prompt = prompts.last().cloned().unwrap_or_default();
    assert!(prompt.contains("- e1 -> Refunds Guide (document)"));
    assert!(
        !prompt.contains("e3 -> get"),
        "single-word code names are not offered"
    );
}

#[tokio::test]
async fn a_limited_model_keeps_at_most_its_permits_in_flight_and_a_stop_drops_the_rest() {
    let (in_flight, peak) = (Arc::new(AtomicUsize::new(0)), Arc::new(AtomicUsize::new(0)));
    let (now, high) = (Arc::clone(&in_flight), Arc::clone(&peak));
    let model = Model::new(move |_prompt| {
        let (now, high) = (Arc::clone(&now), Arc::clone(&high));
        Box::pin(async move {
            let current = now.fetch_add(1, Ordering::SeqCst) + 1;
            high.fetch_max(current, Ordering::SeqCst);
            tokio::time::sleep(Duration::from_millis(20)).await;
            now.fetch_sub(1, Ordering::SeqCst);
            Ok("ok".to_owned())
        })
    });
    let stop = StopSignal::default();
    let limited = model.limited(Arc::new(tokio::sync::Semaphore::new(3)), stop.clone());
    let mut calls = tokio::task::JoinSet::new();
    for index in 0..20 {
        let limited = limited.clone();
        calls.spawn(async move { limited.ask(format!("prompt {index}")).await });
    }
    while let Some(answer) = calls.join_next().await {
        assert_eq!(answer.ok().and_then(Result::ok).as_deref(), Some("ok"));
    }
    assert_eq!(peak.load(Ordering::SeqCst), 3, "the limit is the peak");

    // A call waiting for a permit ends at once when a stop arrives.
    let blocked = Model::new(|_prompt| Box::pin(std::future::pending()));
    let limit = Arc::new(tokio::sync::Semaphore::new(1));
    let limited = blocked.limited(Arc::clone(&limit), stop.clone());
    let holder = tokio::spawn({
        let limited = limited.clone();
        async move { limited.ask("holds the permit".to_owned()).await }
    });
    let waiter = tokio::spawn({
        let limited = limited.clone();
        async move { limited.ask("waits".to_owned()).await }
    });
    tokio::time::sleep(Duration::from_millis(20)).await;
    assert_eq!(limit.available_permits(), 0);
    stop.request();
    let outcome = tokio::time::timeout(Duration::from_secs(1), waiter).await;
    assert!(
        outcome.is_ok_and(|joined| joined.is_ok_and(|answer| answer.is_err_and(|e| is_cancel(&e)))),
        "the waiting call was not cancelled by the stop"
    );
    // Dropping the in-flight call returns its permit.
    holder.abort();
    let _ = holder.await;
    assert_eq!(limit.available_permits(), 1);
}

// #3980: a document's entity prompt carries the prose rules, before the
// answer format; code keeps the frozen prompt.
#[test]
fn documents_get_the_prose_entity_rules_and_code_does_not() {
    let document = entity_prompt(
        "Refunds are accepted within 30 days.",
        "docs/refunds.md",
        "repo",
    );
    let rules = document.find(PROSE_ENTITY_RULES).expect("the rules");
    let format = document
        .find("Respond with ONLY a JSON array:")
        .expect("the answer format");
    assert!(rules < format, "the rules come before the answer format");
    assert!(document.starts_with("Extract semantic entities"));
    assert!(PROSE_ENTITY_RULES.contains("at most 10 entities"));
    assert!(PROSE_ENTITY_RULES.contains("Do NOT extract headings, section titles"));
    assert!(PROSE_ENTITY_RULES.contains("Do NOT extract generic terms"));
    for path in [
        "src/refunds.py",
        "run.sh",
        "Makefile",
        "openapi.yaml",
        "schema.sql",
        "index.html",
    ] {
        let code = entity_prompt("def refund(): pass", path, "repo");
        assert!(!code.contains(PROSE_ENTITY_RULES), "{path}");
    }
    // A plain text or reStructuredText file is a document too.
    assert!(entity_prompt("x", "notes.txt", "repo").contains(PROSE_ENTITY_RULES));
    assert!(entity_prompt("x", "guide.rst", "repo").contains(PROSE_ENTITY_RULES));
}

// #3980: a prose chunk is numbered whole: a 4,000-character list of short
// lines runs past the Python prompts' 200 lines, and its tail was cut.
#[test]
fn a_prose_chunk_of_short_lines_is_numbered_whole() {
    let list = (1..=350).fold(String::new(), |mut list, n| {
        let _ = writeln!(list, "- item {n}");
        list
    });
    let prompt = entity_prompt(&list, "docs/list.md", "repo");
    assert!(
        prompt.contains(" 350 | - item 350"),
        "the last line is in the prompt"
    );
    // Code keeps the Python limit.
    let code = entity_prompt(&list, "src/list.py", "repo");
    assert!(!code.contains(" 201 | "));
}

// An extraction checkpoint (#3907) is reused only under the prompt version
// it was written with: a prompt change that does not bump the version
// would reuse answers to the old prompts.
#[test]
fn the_prompt_version_is_bumped_with_the_prompts() {
    assert_eq!(
        crate::ingest::files::content_hash(assets::ASSET),
        PROMPTS_SHA256,
        "the prompts asset changed: bump extract::PROMPT_VERSION and set PROMPTS_SHA256 to the new digest"
    );
}

// The prompts asset's digest does not see the chunking or the conversion
// of an answer: a fixed sample pins them, so a change to either fails here
// until PROMPT_VERSION is bumped.
#[tokio::test]
async fn the_prompt_version_is_bumped_with_the_chunking_and_conversion() {
    let (model, seen) = scripted(
        |prompt| {
            let at = prompt.len() % 7 + 1;
            format!(
                r#"[{{"id": "e{at}", "type": "Business Rules", "name": "Rule {at}", "line_start": {at},
                     "line_end": {}, "properties": {{"description": "rule {at}"}}}},
                    {{"id": "c{at}", "type": "class", "name": "Service{at}", "line_start": 1,
                     "line_end": 2, "properties": {{}}}}]"#,
                at + 2
            )
        },
        |_| {
            r#"[{"fact_type": "decision", "title": "Use Postgres", "line_start": 1, "line_end": 2},
                {"fact_type": "behavior", "subject": "refund", "predicate": "sends",
                 "object": "email", "line_start": 2, "line_end": 3, "confidence": 0.9}]"#
                .to_owned()
        },
        |_| "[]".to_owned(),
    );
    let names: HashSet<String> = ["service1".to_owned()].into_iter().collect();
    let (mut document, mut code) = (String::new(), String::new());
    for n in 1..=120 {
        let _ = writeln!(
            document,
            "Paragraph {n}: refunds are accepted within {n} days."
        );
        let _ = writeln!(
            code,
            "def handler_{n}(order):\n    return refund(order, {n})"
        );
    }
    let mut digest = String::new();
    for (path, text) in [("docs/refunds.md", &document), ("src/refunds.py", &code)] {
        let input = FileInput {
            path,
            text,
            content_hash: "h",
            source_toolkit: "repo",
            parser_names: &names,
        };
        let extraction = extract_file(&model, &input, quick(), &StopSignal::default())
            .await
            .expect("extracted");
        assert_eq!(extraction.failed_chunks, 0);
        digest.push_str(&extraction_to_value(&extraction).to_string());
        let listed: Vec<(String, String, String)> = extraction
            .entities
            .iter()
            .map(|e| (e.id.clone(), e.name.clone(), e.entity_type.clone()))
            .collect();
        digest.push_str(&relation_prompt(text, &listed).unwrap_or_default());
    }
    let mut prompts = seen.lock().expect("prompts").clone();
    assert!(
        prompts.len() > 4,
        "each file is several chunks: {}",
        prompts.len()
    );
    prompts.sort();
    digest.push_str(&prompts.concat());
    assert_eq!(
        crate::ingest::files::content_hash(&digest),
        EXTRACTION_SHA256,
        "the chunking or the conversion changed: bump extract::PROMPT_VERSION and set EXTRACTION_SHA256 to the new digest"
    );
}

#[tokio::test]
async fn a_stored_extraction_reads_back_as_it_was() {
    let (model, _) = scripted(
        |_| {
            r#"[{"id": "r", "type": "Business Rules", "name": "Refund window", "line_start": 3,
                 "line_end": 9, "properties": {"description": "Refunds within 30 days"}}]"#
                .to_owned()
        },
        |_| r#"[{"fact_type": "decision", "title": "Refunds go through Billing"}]"#.to_owned(),
        |_| "[]".to_owned(),
    );
    let names = HashSet::new();
    let input = FileInput {
        path: "docs/refunds.md",
        text: "# Refunds\n\nRefunds are accepted within 30 days.\n",
        content_hash: "h1",
        source_toolkit: "repo",
        parser_names: &names,
    };
    let extraction = extract_file(&model, &input, quick(), &StopSignal::default())
        .await
        .expect("extracted");
    assert_eq!(extraction.entities.len(), 2, "{extraction:?}");
    let stored = extraction_to_value(&extraction);
    assert_eq!(extraction_from_value(&stored), Some(extraction));
    assert_eq!(extraction_from_value(&json!({"entities": "no"})), None);
}

/// The model client's error for a failing model (HTTP 502 after its own
/// retries): a passing failure.
fn failing_model() -> EngineError {
    EngineError::new(
        ErrorType::Runtime,
        "Chat completion inference failed: HTTP 502 for model 'm' after 3 attempts",
    )
}

// A chunk that fails the same way every time (an answer that is never
// JSON, a refused request) gives nothing, as in Python, and is not counted:
// reading its file again would fail the same way, on every run (#3925
// review). A passing failure is counted.
#[tokio::test]
async fn only_a_passing_failure_counts_a_chunk() {
    for (answer, counted) in [
        (Ok("I cannot answer that".to_owned()), 0),
        (
            Err(EngineError::new(
                ErrorType::Runtime,
                "Chat completion inference failed: HTTP 400 for model 'm': too long",
            )),
            0,
        ),
        (Err(failing_model()), 1),
        (
            Err(EngineError::new(
                ErrorType::Runtime,
                "Chat completion request for model 'm' hit a timeout after 120 s",
            )),
            1,
        ),
    ] {
        let model = Model::new(move |_| {
            let answer = answer.clone();
            Box::pin(async move { answer })
        });
        let Ok(extraction) =
            extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
        else {
            panic!("a failed chunk is not a failed file");
        };
        assert_eq!(extraction.failed_chunks, counted);
    }
    // The relation step: a passing failure asks for the file again.
    let resolver = IdResolver::new([
        ("e1", "Refunds Guide", "document"),
        ("e2", "Refund Window", "rule"),
    ]);
    let entities = vec![
        (
            "e1".to_owned(),
            "Refunds Guide".to_owned(),
            "document".to_owned(),
        ),
        (
            "e2".to_owned(),
            "Refund Window".to_owned(),
            "rule".to_owned(),
        ),
    ];
    let failing = Model::new(|_| Box::pin(async { Err(failing_model()) }));
    let relations = extract_relations(
        &failing,
        "a.md",
        "text",
        &entities,
        &resolver,
        quick(),
        &StopSignal::default(),
    )
    .await;
    assert!(relations.is_ok_and(|r| r.is_none()), "read again");
    let unparsable = Model::new(|_| Box::pin(async { Ok("no".to_owned()) }));
    let relations = extract_relations(
        &unparsable,
        "a.md",
        "text",
        &entities,
        &resolver,
        quick(),
        &StopSignal::default(),
    )
    .await;
    assert!(
        relations.is_ok_and(|r| r.is_some_and(|r| r.is_empty())),
        "nothing, as in Python"
    );
}

/// The model client's error for a spent project budget (HTTP 402).
fn budget_spent() -> EngineError {
    EngineError::new(
        ErrorType::Value,
        "The project model budget is exhausted: HTTP 402 for model 'm': spent",
    )
}

/// The model client's error for a refused credential (HTTP 401).
fn credential_refused() -> EngineError {
    EngineError::new(
        ErrorType::Runtime,
        "Chat completion inference refused: the gateway rejected the credential for model 'm' (HTTP 401)",
    )
}

fn a_file(text: &str) -> FileInput<'_> {
    static NONE: std::sync::LazyLock<HashSet<String>> = std::sync::LazyLock::new(HashSet::new);
    FileInput {
        path: "a.md",
        text,
        content_hash: "h",
        source_toolkit: "repo",
        parser_names: &NONE,
    }
}

// #3925: a fact chunk that failed was skipped without a trace, so its file
// was recorded as read. It now counts as a failed chunk, once per chunk.
#[tokio::test]
async fn a_failed_fact_chunk_is_a_failed_chunk() {
    let model = Model::new(|prompt: String| {
        Box::pin(async move {
            if prompt.starts_with("Extract semantic entities") {
                Ok(r#"[{"type": "feature", "name": "Kept"}]"#.to_owned())
            } else {
                Err(failing_model())
            }
        })
    });
    let Ok(extraction) =
        extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
    else {
        panic!("a failed chunk is not a failed file");
    };
    assert_eq!(extraction.failed_chunks, 1);
    assert_eq!(extraction.entities.len(), 1, "the entities are kept");
}

// #3925: a spent budget or a refused credential ends the file (and the run)
// at the first answer: no retry, and a message that says why.
#[tokio::test]
async fn a_budget_or_credential_refusal_ends_the_extraction_without_retries() {
    for (refusal, says) in [
        (budget_spent(), "the project's LLM budget is exhausted"),
        (credential_refused(), "the model credential was refused"),
    ] {
        let calls = Arc::new(AtomicUsize::new(0));
        let counter = Arc::clone(&calls);
        let model = Model::new(move |_| {
            counter.fetch_add(1, Ordering::SeqCst);
            let refusal = refusal.clone();
            Box::pin(async move { Err(refusal) })
        });
        let tuning = Tuning {
            parallel_chunks: 1,
            ..quick()
        };
        let Err(error) =
            extract_file(&model, &a_file("text\n"), tuning, &StopSignal::default()).await
        else {
            panic!("a refusal that ends the run is not a failed chunk");
        };
        assert!(
            error.message.starts_with("Ingestion stopped: "),
            "{}",
            error.message
        );
        assert!(error.message.contains(says), "{}", error.message);
        // One chunk: one entity call and one fact call, neither retried
        // (the old code made three attempts of each).
        assert_eq!(calls.load(Ordering::SeqCst), 2);

        let resolver = IdResolver::new([
            ("e1", "Refunds Guide", "document"),
            ("e2", "Refund Window", "rule"),
        ]);
        let entities = vec![
            (
                "e1".to_owned(),
                "Refunds Guide".to_owned(),
                "document".to_owned(),
            ),
            (
                "e2".to_owned(),
                "Refund Window".to_owned(),
                "rule".to_owned(),
            ),
        ];
        let relations = extract_relations(
            &model,
            "a.md",
            "text",
            &entities,
            &resolver,
            quick(),
            &StopSignal::default(),
        )
        .await;
        assert!(
            relations.is_err_and(|e| e.message.contains(says)),
            "the relation step stops the run too"
        );
    }
}

/// The model service not admitting this workload (a listener that restarts,
/// a certificate being rotated) is no refusal that ends the run: the call
/// keeps its attempts and, failing, is counted for the next run.
#[test]
fn a_refused_client_certificate_does_not_halt_the_run() {
    let admission = EngineError::new(
        ErrorType::Runtime,
        "Chat completion inference refused: the model service at gw did not admit this engine's client certificate: PermissionDenied",
    );
    assert!(halting(&admission).is_none());
    assert!(matches!(
        classify(admission),
        Unanswered::Transient(_)
    ));
    // Words of an upstream body that only quote it are no admission refusal.
    let quoted = EngineError::new(
        ErrorType::Runtime,
        "Chat completion inference failed: HTTP 502 for model 'm': the model service at gw did not admit this engine's client certificate: x",
    );
    assert!(halting(&quoted).is_none());
}

#[test]
fn only_final_refusals_halt_and_halting_is_idempotent() {
    assert!(halting(&EngineError::new(ErrorType::Runtime, "HTTP 502")).is_none());
    assert!(halting(&EngineError::cancelled()).is_none());
    let member = EngineError::new(
        ErrorType::Value,
        "The member model budget is exhausted: HTTP 402 for model 'm'",
    );
    let halted = halting(&member).unwrap_or_else(|| panic!("halts"));
    assert!(
        halted
            .message
            .contains("your member LLM budget is exhausted"),
        "{}",
        halted.message
    );
    assert_eq!(halted.error_type, ErrorType::Value, "the category is kept");
    assert_eq!(halting(&halted), Some(halted.clone()), "not wrapped twice");
    let forbidden = EngineError::new(
        ErrorType::Runtime,
        "Chat completion inference refused: the gateway rejected the credential for model 'm' (HTTP 403)",
    );
    let halted = halting(&forbidden).unwrap_or_else(|| panic!("halts"));
    assert!(
        halted
            .message
            .contains("the gateway refused access to the model")
            && halted.message.contains("model access policy"),
        "{}",
        halted.message
    );
    let unscoped = EngineError::new(
        ErrorType::Value,
        "The model budget is exhausted: HTTP 402 for model 'm'",
    );
    let halted = halting(&unscoped).unwrap_or_else(|| panic!("halts"));
    assert!(
        halted
            .message
            .contains("the LLM budget or the model provider's quota is exhausted"),
        "{}",
        halted.message
    );
    // After the commit, the message says what was kept.
    let after = halted_after_commit(&halted);
    assert!(
        after.message.contains("The files this run read were saved"),
        "{}",
        after.message
    );
    assert!(!after.message.contains("Nothing from this run was saved"));
}

/// A model that answers each kind of prompt from a list, the last answer
/// repeating, and counts the calls of each kind.
fn answering(entity: &[&str], fact: &[&str]) -> (Model, Arc<AtomicUsize>, Arc<AtomicUsize>) {
    let owned = |answers: &[&str]| answers.iter().map(|a| (*a).to_owned()).collect::<Vec<_>>();
    let (entity, fact) = (owned(entity), owned(fact));
    let entity_calls = Arc::new(AtomicUsize::new(0));
    let fact_calls = Arc::new(AtomicUsize::new(0));
    let (e, f) = (Arc::clone(&entity_calls), Arc::clone(&fact_calls));
    let model = Model::new(move |prompt: String| {
        let (calls, answers) = if prompt.starts_with("Extract semantic entities") {
            (&e, &entity)
        } else {
            (&f, &fact)
        };
        let turn = calls.fetch_add(1, Ordering::SeqCst);
        let answer = answers[turn.min(answers.len() - 1)].clone();
        Box::pin(async move { Ok(answer) })
    });
    (model, entity_calls, fact_calls)
}

/// The schema of an entity, copied into the answer (a small model does this
/// about one answer in five): one object, not an entity.
const SCHEMA_COPY: &str = r#"{"type": "array", "items": {"type": "object", "properties": {"name": {"type": "string"}, "type": {"type": "string"}}}}"#;

#[tokio::test]
async fn a_schema_copy_is_asked_again_and_no_entity_is_made_up() {
    let (model, entity_calls, _) = answering(
        &[
            SCHEMA_COPY,
            r#"[{"type": "feature", "name": "Refund window", "line_start": 1, "line_end": 5}]"#,
        ],
        &["[]"],
    );
    let Ok(extraction) =
        extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
    else {
        panic!("extracts");
    };
    let names: Vec<&str> = extraction
        .entities
        .iter()
        .map(|e| e.name.as_str())
        .collect();
    assert_eq!(names, ["Refund window"]);
    assert_eq!(entity_calls.load(Ordering::SeqCst), 2);
    assert_eq!(
        (extraction.failed_chunks, extraction.unreadable_chunks),
        (0, 0)
    );
}

#[tokio::test]
async fn an_answer_of_the_wrong_form_every_time_is_counted_and_makes_no_entity() {
    for wrong in [
        SCHEMA_COPY,
        r#"{"unrelated": 1}"#,
        r#"[1, "two", null]"#,
        r#"[{"type": "feature"}]"#,
    ] {
        let (model, entity_calls, _) = answering(&[wrong], &["[]"]);
        let Ok(extraction) =
            extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
        else {
            panic!("extracts");
        };
        assert_eq!(extraction.entities, [], "{wrong}: no \"unnamed\" entity");
        assert_eq!(extraction.unreadable_chunks, 1, "{wrong}");
        assert_eq!(extraction.failed_chunks, 0, "{wrong}: it is not read again");
        assert_eq!(
            entity_calls.load(Ordering::SeqCst),
            quick().attempts as usize,
            "{wrong}: no more than the attempts"
        );
    }
}

#[tokio::test]
async fn one_object_instead_of_a_list_is_read_when_it_is_the_entity() {
    let (model, entity_calls, _) = answering(
        &[r#"{"type": "feature", "name": "Solo", "line_start": 1, "line_end": 5}"#],
        &["[]"],
    );
    let Ok(extraction) =
        extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
    else {
        panic!("extracts");
    };
    assert_eq!(extraction.entities.len(), 1);
    assert_eq!(extraction.entities[0].name, "Solo");
    assert_eq!(entity_calls.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn a_list_wrapped_in_an_object_is_unwrapped_when_it_is_the_only_list() {
    let (model, entity_calls, _) = answering(
        &[
            r#"{"entities": [{"id": "a", "type": "feature", "name": "A"}, {"id": "b", "type": "feature", "name": "B"}]}"#,
        ],
        &[
            r#"{"type": "object", "properties": {"facts": [{"fact_type": "decision", "title": "Use Postgres"}]}}"#,
        ],
    );
    let Ok(extraction) =
        extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
    else {
        panic!("extracts");
    };
    let names: Vec<&str> = extraction
        .entities
        .iter()
        .map(|e| e.name.as_str())
        .collect();
    assert_eq!(names, ["A", "B", "Use Postgres"]);
    assert_eq!(entity_calls.load(Ordering::SeqCst), 1);
    assert_eq!(extraction.unreadable_chunks, 0);
}

#[tokio::test]
async fn an_empty_list_is_an_answer() {
    let (model, entity_calls, fact_calls) = answering(&["[]"], &["[]"]);
    let Ok(extraction) =
        extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
    else {
        panic!("extracts");
    };
    assert_eq!(extraction.entities, []);
    assert_eq!(
        (extraction.failed_chunks, extraction.unreadable_chunks),
        (0, 0)
    );
    assert_eq!(entity_calls.load(Ordering::SeqCst), 1);
    assert_eq!(fact_calls.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn facts_and_relations_of_the_wrong_form_are_asked_again_and_counted() {
    // Facts: an object that has no fact_type.
    let (model, _, fact_calls) = answering(&["[]"], &[r#"{"summary": "nothing"}"#]);
    let Ok(extraction) =
        extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
    else {
        panic!("extracts");
    };
    assert_eq!(extraction.unreadable_chunks, 1);
    assert_eq!(fact_calls.load(Ordering::SeqCst), quick().attempts as usize);

    // Relations: a list of things without source_id and target_id.
    let asked = Arc::new(AtomicUsize::new(0));
    let counter = Arc::clone(&asked);
    let model = Model::new(move |_| {
        counter.fetch_add(1, Ordering::SeqCst);
        Box::pin(async { Ok(r#"[{"from": "a", "to": "b"}]"#.to_owned()) })
    });
    let answer = ask_relations(&model, "prompt", quick(), &StopSignal::default()).await;
    assert!(
        matches!(&answer, Ok(RelationAnswer::Nothing(reason)) if reason.contains("wrong form")),
        "{answer:?}"
    );
    assert_eq!(asked.load(Ordering::SeqCst), quick().attempts as usize);

    // An honest empty list is an answer.
    let model = Model::new(|_| Box::pin(async { Ok("[]".to_owned()) }));
    let answer = ask_relations(&model, "prompt", quick(), &StopSignal::default()).await;
    assert!(
        matches!(&answer, Ok(RelationAnswer::Answered(items, 0)) if items.is_empty()),
        "{answer:?}"
    );
}

#[tokio::test]
async fn entities_that_carry_only_a_name_stay_apart_and_their_relations_resolve() {
    let (model, _, _) = answering(
        &[
            r#"[{"type": "feature", "name": "Alpha"}, {"type": "feature", "name": "Beta"}, {"type": "feature", "name": "Gamma"}, {"type": "feature", "name": "alpha"}]"#,
        ],
        &["[]"],
    );
    let Ok(extraction) =
        extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
    else {
        panic!("extracts");
    };
    let names: Vec<&str> = extraction
        .entities
        .iter()
        .map(|e| e.name.as_str())
        .collect();
    assert_eq!(
        names,
        ["Alpha", "Beta", "Gamma"],
        "a repeat of one name still merges"
    );
    // Relations find them by id and by name.
    let resolver = IdResolver::new(
        extraction
            .entities
            .iter()
            .map(|e| (e.id.as_str(), e.name.as_str(), e.entity_type.as_str())),
    );
    let answer = vec![json!({
        "source_id": extraction.entities[0].id,
        "target_id": "Gamma",
        "relation_type": "uses",
        "confidence": 0.9
    })];
    let relations = resolve_relations(&answer, "a.md", &resolver);
    assert_eq!(relations.len(), 1);
    assert_eq!(
        relations[0].source_id.as_deref(),
        Some(extraction.entities[0].id.as_str())
    );
    assert_eq!(
        relations[0].target_id.as_deref(),
        Some(extraction.entities[2].id.as_str())
    );
}

#[tokio::test]
async fn a_copy_of_the_schema_for_one_item_is_the_wrong_form_not_an_item() {
    // `{"type": "string"}` is where a name goes in the schema; it is not one.
    let entity = r#"{"type": "object", "properties": {"name": {"type": "string"}, "type": {"type": "string"}}}"#;
    let fact = r#"{"type": "object", "properties": {"fact_type": {"type": "string"}, "title": {"type": "string"}}}"#;
    let relation = r#"{"type": "object", "properties": {"source_id": {"type": "string"}, "target_id": {"type": "string"}}}"#;
    let (model, entity_calls, fact_calls) = answering(&[entity], &[fact]);
    let Ok(extraction) =
        extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
    else {
        panic!("extracts");
    };
    assert_eq!(
        extraction.entities,
        [],
        "no entity named {{\"type\": \"string\"}}"
    );
    assert_eq!(extraction.unreadable_chunks, 1);
    assert_eq!(
        entity_calls.load(Ordering::SeqCst),
        quick().attempts as usize
    );
    assert_eq!(fact_calls.load(Ordering::SeqCst), quick().attempts as usize);
    let model = Model::new(move |_| Box::pin(async move { Ok(relation.to_owned()) }));
    let answer = ask_relations(&model, "prompt", quick(), &StopSignal::default()).await;
    assert!(
        matches!(&answer, Ok(RelationAnswer::Nothing(reason)) if reason.contains("wrong form")),
        "{answer:?}"
    );
}

#[tokio::test]
async fn items_left_out_of_a_used_answer_are_counted() {
    let (model, _, _) = answering(
        &[r#"[{"id": "a", "type": "feature", "name": "A"}, {"type": "feature"}, 7]"#],
        &["[]"],
    );
    let Ok(extraction) =
        extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
    else {
        panic!("extracts");
    };
    assert_eq!(extraction.entities.len(), 1);
    assert_eq!(extraction.dropped_items, 2);
    assert_eq!(extraction.unreadable_chunks, 0);
    let stored = extraction_from_value(&extraction_to_value(&extraction)).expect("reads back");
    assert_eq!(stored.dropped_items, 2);

    let model = Model::new(|_| {
        Box::pin(async {
            Ok(r#"[{"source_id": "a", "target_id": "b"}, {"source_id": "a"}]"#.to_owned())
        })
    });
    let answer = ask_relations(&model, "prompt", quick(), &StopSignal::default()).await;
    assert!(
        matches!(&answer, Ok(RelationAnswer::Answered(items, 1)) if items.len() == 1),
        "{answer:?}"
    );
}

#[tokio::test]
async fn a_chunk_that_failed_and_was_unusable_is_one_failed_chunk() {
    let model = Model::new(|prompt: String| {
        Box::pin(async move {
            if prompt.starts_with("Extract semantic entities") {
                Err(failing_model())
            } else {
                Ok(r#"{"unrelated": 1}"#.to_owned())
            }
        })
    });
    let Ok(extraction) =
        extract_file(&model, &a_file("text\n"), quick(), &StopSignal::default()).await
    else {
        panic!("a failed chunk is not a failed file");
    };
    assert_eq!(extraction.failed_chunks, 1);
    assert_eq!(extraction.unreadable_chunks, 0, "counted once, as failed");
}
