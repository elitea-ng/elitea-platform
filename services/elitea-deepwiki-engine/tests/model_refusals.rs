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

#[tokio::test]
async fn a_refused_query_embedding_ends_the_question_and_is_not_repeated() {
    for (scope, kind, _) in KINDS {
        let (calls, base) = refusing_gateway(scope).await;
        let embedder = Embedder::Client(EmbeddingClient::new(
            transport(),
            settings(&base),
            "text-embedding",
            EmbeddingOptions::default(),
        ));
        let stop = StopSignal::default();
        let texts = ["a", "b"].map(str::to_owned);
        let error = filter(&embedder, "q", &texts, 2, &stop)
            .await
            .expect_err("a refusal is not a lexical search");
        let expected = sentence(FinalRefusal::Budget(kind));
        // The client's own text is kept here; the question's top says it.
        let said = elitea_deepwiki_engine::llm::refusal_text::in_plain_words(error);
        assert_eq!(said.message, expected, "{scope}");
        assert_eq!(calls.load(Ordering::SeqCst), 1, "{scope}: asked once");
    }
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
