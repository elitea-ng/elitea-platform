//! A model call the gateway refuses for good (the member's or the project's
//! budget, the model provider's own quota): the person reads the sentence of
//! the fault registry, in a wiki build and in a question, and the refused
//! call is not asked again (#5006).
//!
//! The gateway here answers every model call with HTTP 402 and the body the
//! real one sends, and counts what it was asked.

mod ask_common;

use ask_common as common;
use axum::Router;
use axum::body::Body;
use axum::extract::State;
use axum::http::{Request, Response};
use elitea_deepwiki_engine::ask::agent::Clock;
use elitea_deepwiki_engine::ask::embed::{Embedder, filter};
use elitea_deepwiki_engine::ask::{self, Limits, resolve};
use elitea_deepwiki_engine::llm::refusal_text::sentence;
use elitea_deepwiki_engine::llm::transport::Backoff;
use elitea_deepwiki_engine::llm::{
    BudgetScope, ChatClient, EmbeddingClient, EmbeddingOptions, FinalRefusal, ModelSettings,
    Timeouts, Transport, TransportSettings,
};
use elitea_deepwiki_engine::runner::StopSignal;
use elitea_deepwiki_engine::wiki::context::PluginMount;
use elitea_deepwiki_engine::wiki::expansion::ExpansionFlags;
use elitea_deepwiki_engine::wiki::pages::{MAX_CONCURRENCY, PageGenerator, generate_pages};
use elitea_deepwiki_engine::wiki::parity;
use elitea_deepwiki_engine::wiki::retrieve::{CONTEXT_TOKEN_BUDGET, RetrievalContext};
use elitea_deepwiki_engine::worker::failure_line;
use elitea_model_rpc::testing::with_model_service;
use serde_json::{Map, Value, json};
use std::path::PathBuf;
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::Duration;
use tokio::net::TcpListener;

/// What the gateway sends, the scope it names, the kind it is, and words
/// that sentence must hold (so the test does not only compare the code with
/// itself).
const KINDS: [(&str, BudgetScope, &str); 3] = [
    ("member", BudgetScope::Member, "Your budget"),
    ("project", BudgetScope::Project, "shared model budget"),
    ("provider", BudgetScope::Provider, "model provider"),
];

/// A gateway that refuses every call with HTTP 402 and counts the calls.
async fn refusing_gateway(scope: &'static str) -> (Arc<AtomicUsize>, String) {
    let calls = Arc::new(AtomicUsize::new(0));
    let app = Router::new()
        .fallback(
            move |State(calls): State<Arc<AtomicUsize>>, _request: Request<Body>| async move {
                calls.fetch_add(1, Ordering::SeqCst);
                let body = json!({"error": {
                    "message": "spent",
                    "type": "budget_exceeded",
                    "code": "budget_exceeded",
                    "scope": scope,
                }});
                Response::builder()
                    .status(402)
                    .header("content-type", "application/json")
                    .body(Body::from(body.to_string()))
                    .unwrap_or_default()
            },
        )
        .with_state(Arc::clone(&calls));
    let app = with_model_service(app, "/gw/v1");
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let address = listener.local_addr().expect("address");
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (calls, format!("http://{address}/gw"))
}

fn transport() -> Transport {
    Transport::new(&TransportSettings {
        ca_file: None,
        timeouts: Timeouts {
            connect: Duration::from_secs(2),
            request: Duration::from_secs(5),
            stream_idle: Duration::from_secs(2),
            stream_total: Duration::from_secs(5),
        },
        backoff: Backoff {
            initial: Duration::from_millis(1),
            max: Duration::from_millis(2),
            max_retry_after: Duration::from_millis(5),
        },
        ..TransportSettings::default()
    })
    .expect("transport")
}

fn settings(base: &str) -> ModelSettings {
    ModelSettings::from_llm_settings(&json!({
        "api_base": format!("{base}/v1"), "api_key": "k", "model_name": "gpt-4o",
        "max_retries": 0,
    }))
    .expect("settings")
}

fn request() -> ask::QueryRequest {
    let payload = json!({
        "question": "How are notes stored?",
        "repo_config": {"repository": "acme/notes", "branch": "main"},
    });
    ask::parse_request(payload.as_object().expect("object")).expect("request")
}

fn clock() -> Clock {
    Clock::Fixed {
        date: "2026-01-02".into(),
        timestamp: "T".into(),
    }
}

fn thinking(lines: &[Value]) -> Vec<String> {
    lines
        .iter()
        .filter_map(|l| l["thinking"].as_str().map(str::to_owned))
        .collect()
}

#[tokio::test]
async fn a_refused_question_says_whose_limit_it_was_and_asks_once() {
    for (scope, kind, words) in KINDS {
        let (calls, base) = refusing_gateway(scope).await;
        let client = ChatClient::new(transport(), settings(&base));
        let spec = ask::ask_spec(
            &request(),
            None,
            "gpt-4o",
            false,
            false,
            Limits::default(),
            clock(),
        )
        .expect("spec");
        let (context, mut receiver, _) = common::context();
        let error = ask::run_agent(
            &spec,
            &request(),
            &client,
            &common::replay_index(),
            &Embedder::None,
            &context,
        )
        .await
        .expect_err("a refusal ends the question");
        let expected = sentence(FinalRefusal::Budget(kind));
        assert_eq!(error.message, expected, "{scope}");
        assert!(error.message.contains(words), "{scope}: {}", error.message);
        assert_eq!(calls.load(Ordering::SeqCst), 1, "{scope}: asked once");
        let shown = thinking(&common::drain(&mut receiver)).join("\n");
        assert!(shown.contains(expected), "{scope}: the failed step says it");
        assert!(!shown.contains("HTTP 402"), "{scope}: {shown}");
    }
}

fn embedder_of(base: &str) -> Embedder {
    Embedder::client(EmbeddingClient::new(
        transport(),
        settings(base),
        "text-embedding",
        EmbeddingOptions::default(),
    ))
}

/// A refused embedding model is not a refused question: no vectors, the
/// word search, and the model is not asked a second time (#5006).
#[tokio::test]
async fn a_refused_query_embedding_gives_no_vectors_and_is_not_repeated() {
    for (scope, _, _) in KINDS {
        let (calls, base) = refusing_gateway(scope).await;
        let embedder = embedder_of(&base);
        let stop = StopSignal::default();
        let texts = ["a", "b"].map(str::to_owned);
        for _ in 0..3 {
            let kept = filter(&embedder, "q", &texts, 2, &stop)
                .await
                .expect("a refusal is no failure of the question");
            assert_eq!(kept, None, "{scope}: no re-ranking");
        }
        assert_eq!(calls.load(Ordering::SeqCst), 1, "{scope}: asked once");
        assert_eq!(
            embedder.query("q", &stop).await,
            Ok(None),
            "{scope}: no vector"
        );
    }
}

/// A gateway that answers the chat model and refuses the embedding model
/// with `status`: the calls it was asked, by kind.
async fn half_refusing_gateway(status: u16) -> (Arc<AtomicUsize>, String) {
    let embeddings = Arc::new(AtomicUsize::new(0));
    let app = Router::new()
        .fallback(
            move |State(calls): State<Arc<AtomicUsize>>, request: Request<Body>| async move {
                assert!(
                    request.uri().path().ends_with("/embeddings"),
                    "only the embedding model is asked here: {}",
                    request.uri()
                );
                calls.fetch_add(1, Ordering::SeqCst);
                Response::builder()
                    .status(status)
                    .header("content-type", "application/json")
                    .body(Body::from(
                        json!({"error": {"message": "refused", "type": "refused"}}).to_string(),
                    ))
                    .unwrap_or_default()
            },
        )
        .with_state(Arc::clone(&embeddings));
    let app = with_model_service(app, "/gw/v1");
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let address = listener.local_addr().expect("address");
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (embeddings, format!("http://{address}/gw"))
}

/// The owner's rule: a guard of ours never turns a question that would end
/// with an answer into a failure. The embedding model is refused (HTTP 401,
/// 403 or the provider's quota) and the chat model still answers: the
/// question is answered by word search, the embedding model is asked once
/// although the model searched twice, and the steps say so once.
#[tokio::test]
async fn a_refused_embedding_model_does_not_end_a_question_the_chat_model_answers() {
    for status in [401, 402, 403] {
        let (embeddings, base) = half_refusing_gateway(status).await;
        let embedder = embedder_of(&base);
        let search = |id: &str| json!({"id": id, "name": "search_docs", "arguments": {"query": "notes", "k": 3}});
        let script = json!([
            {"content": "", "tool_calls": [search("c1")]},
            {"content": "", "tool_calls": [search("c2")]},
            {"content": "Notes are stored in files."},
        ]);
        let spec = ask::ask_spec(
            &request(),
            None,
            "gpt-4o",
            false,
            true,
            Limits::default(),
            clock(),
        )
        .expect("spec");
        let model = common::ScriptedModel::new(&script);
        let (context, mut receiver, _) = common::context();
        let result = ask::run_agent(
            &spec,
            &request(),
            &model,
            &common::replay_index(),
            &embedder,
            &context,
        )
        .await
        .unwrap_or_else(|error| panic!("{status}: the question must be answered: {error}"));
        assert_eq!(result["success"], json!(true), "{status}");
        assert_eq!(
            result["answer"],
            json!("Notes are stored in files."),
            "{status}"
        );
        assert_eq!(
            embeddings.load(Ordering::SeqCst),
            1,
            "{status}: the embedding model is asked once in one question"
        );
        let notes: Vec<&Value> = result["thinking_steps"]
            .as_array()
            .map(|steps| steps.iter().filter(|s| s["type"] == "note").collect())
            .unwrap_or_default();
        assert_eq!(notes.len(), 1, "{status}: the steps say it once");
        let text = notes[0]["content"].as_str().unwrap_or_default();
        let expected = match status {
            401 => sentence(FinalRefusal::Credential),
            403 => sentence(FinalRefusal::Forbidden),
            _ => sentence(FinalRefusal::Budget(BudgetScope::Unscoped)),
        };
        assert!(text.starts_with(expected), "{status}: {text}");
        assert!(text.contains("word search"), "{status}: {text}");
        assert!(!text.contains("HTTP"), "{status}: {text}");
        let shown = thinking(&common::drain(&mut receiver)).join("\n");
        assert_eq!(shown.matches("Word search only").count(), 1, "{status}");
    }
}

/// The same notice on the way out of a question that fails: the embedding
/// model was refused, the chat model then ended the run without an answer,
/// and the person still reads that only the word search was used.
#[tokio::test]
async fn a_failed_question_still_says_that_only_the_word_search_was_used() {
    let (_, base) = half_refusing_gateway(403).await;
    let embedder = embedder_of(&base);
    let script = json!([
        {"content": "", "tool_calls": [{"id": "c1", "name": "search_docs", "arguments": {"query": "notes", "k": 3}}]},
        {"content": ""},
    ]);
    let spec = ask::ask_spec(
        &request(),
        None,
        "gpt-4o",
        false,
        true,
        Limits::default(),
        clock(),
    )
    .expect("spec");
    let model = common::ScriptedModel::new(&script);
    let (context, mut receiver, _) = common::context();
    let result = ask::run_agent(
        &spec,
        &request(),
        &model,
        &common::replay_index(),
        &embedder,
        &context,
    )
    .await;
    assert!(result.is_err(), "the chat model gave no answer");
    let shown = thinking(&common::drain(&mut receiver)).join("\n");
    assert_eq!(shown.matches("Word search only").count(), 1, "{shown}");
}

/// One embedder belongs to one question: what it learned of a refusal is
/// forgotten with it. A second question's embedder asks the model again,
/// and within a question every clone of the embedder shares one memory.
#[tokio::test]
async fn a_refusal_is_remembered_for_one_question_only() {
    let (calls, base) = refusing_gateway("member").await;
    let stop = StopSignal::default();
    let first = embedder_of(&base);
    let same_question = first.clone();
    assert_eq!(first.query("q", &stop).await, Ok(None));
    assert_eq!(same_question.query("q", &stop).await, Ok(None));
    assert_eq!(calls.load(Ordering::SeqCst), 1, "one memory in a question");
    let next_question = embedder_of(&base);
    assert_eq!(next_question.query("q", &stop).await, Ok(None));
    assert_eq!(calls.load(Ordering::SeqCst), 2, "a new question asks again");
}

/// The model service not admitting this workload (a restarting listener, a
/// certificate being rotated) is not a refusal the question remembers for
/// good: the model is asked again by the next search, and ends only at the
/// third refusal in a row.
#[test]
fn a_refused_certificate_is_asked_again_until_the_third_time() {
    // The embedder reads the wording of an admission refusal as the engine's
    // own; this pins the rule without a certificate: three in a row end it.
    use elitea_deepwiki_engine::llm::refusal_text::{AdmissionStep, AdmissionStreak};
    let streak = AdmissionStreak::default();
    let refused = elitea_deepwiki_engine::errors::EngineError::new(
        elitea_deepwiki_engine::errors::ErrorType::Runtime,
        "Embedding inference refused: the model service at gw did not admit this engine's client certificate: x",
    );
    assert_eq!(streak.failed(&refused), AdmissionStep::Again);
    assert_eq!(streak.failed(&refused), AdmissionStep::Again);
    assert!(matches!(streak.failed(&refused), AdmissionStep::Final(_)));
}

#[tokio::test]
async fn a_refused_wiki_resolution_reads_as_the_sentence() {
    for (scope, kind, _) in KINDS {
        let (calls, base) = refusing_gateway(scope).await;
        let wikis = json!([{"wiki_id": "a--b--main", "wiki_title": "B", "description": "d"}]);
        let arguments: Map<String, Value> = json!({
            "question": "Where are notes?",
            "wikis": wikis,
            "llm_settings": {
                "api_base": base, "api_key": "k", "model_name": "gpt-4o", "max_retries": 0,
            },
        })
        .as_object()
        .cloned()
        .unwrap_or_default();
        let (context, _receiver, _) = common::context();
        let result = resolve::resolve_wiki(&arguments, &transport(), &context)
            .await
            .expect("a refusal is a result");
        assert_eq!(result["success"], json!(false), "{scope}");
        assert_eq!(
            result["error"],
            json!(format!(
                "Wiki resolution failed: {}",
                sentence(FinalRefusal::Budget(kind))
            )),
            "{scope}"
        );
        assert_eq!(calls.load(Ordering::SeqCst), 1, "{scope}: asked once");
    }
}

fn golden() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures/wiki/golden/ref")
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_refused_build_stops_at_the_first_page_and_says_why() {
    for (scope, kind, words) in KINDS {
        let (calls, base) = refusing_gateway(scope).await;
        let dump = parity::load_dump(&golden()).expect("dump");
        let pages: usize = dump.structure.sections.iter().map(|s| s.pages.len()).sum();
        assert!(pages > MAX_CONCURRENCY, "the fixture has pages left over");
        let generator = Arc::new(PageGenerator {
            retrieval: RetrievalContext {
                index: Arc::new(dump.index),
                search: Arc::new(dump.search),
                repo_root: dump.repo_root.clone(),
                flags: ExpansionFlags::from_env().expect("flags"),
                budget: CONTEXT_TOKEN_BUDGET,
                plugin_mount: PluginMount::new(dump.repo_root),
            },
            chat: ChatClient::new(transport(), settings(&base)),
            settings: parity::page_settings(&dump.identity),
            stop: StopSignal::default(),
            thinking: None,
            admission: elitea_deepwiki_engine::llm::refusal_text::AdmissionStreak::default(),
        });
        let error = generate_pages(generator, &dump.structure, &dump.repo_context)
            .await
            .expect_err("a refusal ends the build, it is not a failed page");
        // The line the worker writes last is the sentence of the kind.
        let line = failure_line(error);
        let expected = sentence(FinalRefusal::Budget(kind));
        assert_eq!(line["error"]["message"], json!(expected), "{scope}");
        assert!(expected.contains(words), "{scope}: {expected}");
        let asked = calls.load(Ordering::SeqCst);
        assert!(
            (1..=MAX_CONCURRENCY).contains(&asked),
            "{scope}: {asked} calls, no page past the first round asks again ({pages} pages)"
        );
    }
}

/// A gateway that answers the first `answered` model calls with a page and
/// refuses every later one with the member's budget (HTTP 402).
async fn budget_runs_out_after(answered: usize) -> (Arc<AtomicUsize>, String) {
    let calls = Arc::new(AtomicUsize::new(0));
    let app = Router::new()
        .fallback(
            move |State(calls): State<Arc<AtomicUsize>>, _request: Request<Body>| async move {
                let this = calls.fetch_add(1, Ordering::SeqCst);
                let (status, body) = if this < answered {
                    (
                        200,
                        json!({"id": "x", "object": "chat.completion", "created": 0, "model": "m",
                            "choices": [{"index": 0, "finish_reason": "stop",
                                "message": {"role": "assistant", "content": "A drafted page."}}]}),
                    )
                } else {
                    (
                        402,
                        json!({"error": {"message": "spent", "type": "budget_exceeded",
                            "code": "budget_exceeded", "scope": "member"}}),
                    )
                };
                Response::builder()
                    .status(status)
                    .header("content-type", "application/json")
                    .body(Body::from(body.to_string()))
                    .unwrap_or_default()
            },
        )
        .with_state(Arc::clone(&calls));
    let app = with_model_service(app, "/gw/v1");
    let listener = TcpListener::bind("127.0.0.1:0").await.expect("bind");
    let address = listener.local_addr().expect("address");
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (calls, format!("http://{address}/gw"))
}

/// The pages written before the budget ran out are kept, as they were when a
/// refused page was only a failed page; the others are failed with the
/// sentence, and no page asks the model again once it is refused.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_build_whose_budget_runs_out_keeps_the_pages_it_wrote() {
    const WRITTEN: usize = 2;
    let (calls, base) = budget_runs_out_after(WRITTEN).await;
    // The gateway of this test answers in one piece.
    let mut model = settings(&base);
    model.streaming = false;
    let dump = parity::load_dump(&golden()).expect("dump");
    let pages: usize = dump.structure.sections.iter().map(|s| s.pages.len()).sum();
    assert!(
        pages > WRITTEN + MAX_CONCURRENCY,
        "the fixture has pages left over"
    );
    let generator = Arc::new(PageGenerator {
        retrieval: RetrievalContext {
            index: Arc::new(dump.index),
            search: Arc::new(dump.search),
            repo_root: dump.repo_root.clone(),
            flags: ExpansionFlags::from_env().expect("flags"),
            budget: CONTEXT_TOKEN_BUDGET,
            plugin_mount: PluginMount::new(dump.repo_root),
        },
        chat: ChatClient::new(transport(), model),
        settings: parity::page_settings(&dump.identity),
        stop: StopSignal::default(),
        thinking: None,
        admission: elitea_deepwiki_engine::llm::refusal_text::AdmissionStreak::default(),
    });
    let generated = generate_pages(generator, &dump.structure, &dump.repo_context)
        .await
        .expect("pages were written, so the build keeps them");
    let expected = sentence(FinalRefusal::Budget(BudgetScope::Member));
    let completed = generated
        .pages
        .iter()
        .filter(|p| p.status == elitea_deepwiki_engine::wiki::spec::PageStatus::Completed)
        .count();
    assert_eq!(completed, WRITTEN, "the pages written are kept");
    assert_eq!(
        generated.cut_short.as_deref(),
        Some(expected),
        "the build says it was cut short, which keeps the published wiki"
    );
    assert_eq!(generated.pages.len(), pages, "every page has its place");
    assert_eq!(generated.page_errors.len(), pages - completed);
    assert!(
        generated.page_errors.values().all(|m| m == expected),
        "{:?}",
        generated.page_errors
    );
    let asked = calls.load(Ordering::SeqCst);
    assert!(
        asked <= WRITTEN + MAX_CONCURRENCY,
        "{asked} calls: no page asks again after the refusal"
    );
}
