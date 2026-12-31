//! The page gate without Python: `tests/fixtures/wiki/golden` is a small
//! repository (Python, C++, a plugin class API, Markdown, YAML, a file only on
//! disk) and the Python engine's run of the page phase over it
//! (`parity/python_pages_dump.py --mermaid-pages`, the structure planner's
//! output plus three hand-written pages: one over the split cap, one
//! documentation page whose targets are only on disk or outside the
//! checkout, one with no targets at all).
//!
//! The Rust page phase runs over the same index rows, against the
//! in-process stub model, and must send byte-identical prompts and
//! produce byte-identical pages and artifacts (time- and uuid-derived
//! names normalised).

use elitea_deepwiki_engine::errors::EngineError;
use elitea_deepwiki_engine::runner::StopSignal;
use elitea_deepwiki_engine::untrusted;
use elitea_deepwiki_engine::wiki::compose::MANIFEST_V3_KEYS;
use elitea_deepwiki_engine::wiki::context::PluginMount;
use elitea_deepwiki_engine::wiki::expansion::ExpansionFlags;
use elitea_deepwiki_engine::wiki::pages::{PageGenerator, Thinking, generate_pages};
use elitea_deepwiki_engine::wiki::parity::{self, StubModel};
use elitea_deepwiki_engine::wiki::retrieve::{CONTEXT_TOKEN_BUDGET, RetrievalContext};
use elitea_deepwiki_engine::wiki::search::{PageSearch, ReplaySearch};
use serde_json::{Map, Value};
use std::path::PathBuf;
use std::sync::{Arc, Mutex};
use std::thread::ThreadId;

fn golden() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures/wiki/golden/ref")
}

fn jsonl(name: &str) -> Vec<Value> {
    std::fs::read_to_string(golden().join(name))
        .unwrap()
        .lines()
        .filter(|l| !l.trim().is_empty())
        .map(|l| serde_json::from_str(l).unwrap())
        .collect()
}

fn json(name: &str) -> Value {
    serde_json::from_str(&std::fs::read_to_string(golden().join(name)).unwrap()).unwrap()
}

fn page_of(request: &Value) -> String {
    let prompt = request["messages"].as_array().unwrap().last().unwrap()["content"]
        .as_str()
        .unwrap();
    prompt
        .lines()
        .find_map(|l| l.strip_prefix("- Page: "))
        .unwrap()
        .to_owned()
}

/// The messages with the untrusted envelopes of ADR-0058 E1.7b (#2648)
/// unwrapped: the page prompt holds repository text only inside them (at
/// least the overview's), the system prompt none; unwrapped, the prompt is
/// Python's byte for byte.
fn unwrapped_messages(messages: &Value) -> Value {
    let mut messages = messages.clone();
    for message in messages.as_array_mut().unwrap() {
        let text = message["content"].as_str().unwrap().to_owned();
        if message["role"] == "system" {
            assert!(
                !text.contains("<untrusted"),
                "a system prompt holds an envelope"
            );
            continue;
        }
        assert!(
            text.contains("<untrusted source=\"deepwiki:repository_context\""),
            "the overview is not in an envelope"
        );
        message["content"] = Value::String(untrusted::unwrap_for_comparison(&text));
    }
    messages
}

/// Replace the time- and uuid-derived parts of a name or text.
fn normalise(text: &str, version: &str, stamp: &str) -> String {
    text.replace(version, "VERSION").replace(stamp, "STAMP")
}

fn stamp_of(name: &str) -> String {
    name.split("wiki_structure_")
        .nth(1)
        .unwrap()
        .trim_end_matches(".json")
        .to_owned()
}

/// The artifacts by normalised name: the manifest's time- and uuid-derived
/// fields nulled, its page list sorted (Python listed files in directory
/// order, a recorded deliberate difference).
///
/// DELIBERATE DIFFERENCE (#3985): Python wrote every run's pages to the
/// same `{wiki_id}/wiki_pages/…` keys and a version-2 manifest listing
/// them; the engine writes them under `{wiki_id}/versions/{version}/` and
/// a version-3 manifest. The comparison takes the version folder out of
/// the names, each v3 page entry's `key` as the v2 page string, and drops
/// `schema_version` and the keys version 3 adds (checked on their own in
/// [`the_rust_manifest_is_version_3`]).
fn normalised_artifacts(result: &Value) -> Map<String, Value> {
    let version = result["wiki_version_id"].as_str().unwrap().to_owned();
    let structure = result["artifacts"]
        .as_array()
        .unwrap()
        .iter()
        .find(|a| a["name"].as_str().unwrap().contains("wiki_structure_"))
        .unwrap()["name"]
        .as_str()
        .unwrap()
        .to_owned();
    let stamp = stamp_of(&structure);
    result["artifacts"]
        .as_array()
        .unwrap()
        .iter()
        // DELIBERATE DIFFERENCE (#3994 L7): the planner structure kept for
        // one page's regeneration; Python kept none.
        .filter(|a| !a["name"].as_str().unwrap().ends_with("/wiki_plan.json"))
        .map(|a| {
            let name = normalise(a["name"].as_str().unwrap(), &version, &stamp)
                .replace("/versions/VERSION/", "/");
            let mut data = a["data"].as_str().unwrap().to_owned();
            if name.contains("wiki_manifest_") {
                let mut manifest: Map<String, Value> = serde_json::from_str(&data).unwrap();
                for key in [
                    "created_at",
                    "analysis_cache_key",
                    "wiki_version_id",
                    "analysis_key",
                    "schema_version",
                ] {
                    manifest.insert(key.into(), Value::Null);
                }
                for key in MANIFEST_V3_KEYS {
                    manifest.remove(key);
                }
                let versioned = format!("/versions/{version}/");
                let mut pages: Vec<String> = manifest["pages"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .map(|p| {
                        p.get("key")
                            .unwrap_or(p)
                            .as_str()
                            .unwrap()
                            .replace(&versioned, "/")
                    })
                    .collect();
                pages.sort();
                manifest.insert("pages".into(), serde_json::json!(pages));
                data = Value::Object(manifest).to_string();
            }
            (name, Value::String(data))
        })
        .collect()
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn the_rust_page_phase_equals_the_python_reference() {
    let dump = parity::load_dump(&golden()).unwrap();
    let model = StubModel::start(dump.page_answer).await.unwrap();
    let (outcome, _) = parity::run_dump(dump, &model).await.unwrap();

    // Prompts, paired by page (four drafts run at a time).
    let mut python = jsonl("requests.jsonl");
    let mut rust = model.requests();
    python.sort_by_key(page_of);
    rust.sort_by_key(page_of);
    assert_eq!(python.len(), rust.len());
    for (want, got) in python.iter().zip(&rust) {
        assert_eq!(
            want["messages"],
            unwrapped_messages(&got["messages"]),
            "prompt of {}",
            page_of(want)
        );
        assert_eq!(want["model"], got["model"]);
        assert_eq!(want["temperature"], got["temperature"]);
        assert_eq!(want["stream"], got["stream"]);
        assert_eq!(want["max_completion_tokens"], got["max_completion_tokens"]);
    }

    // Pages and the structure after the split.
    let pages = json("pages.json");
    assert_eq!(
        pages["structure_after_split"],
        outcome.structure.to_value().unwrap()
    );
    let got_pages: Vec<Value> = outcome
        .pages
        .pages
        .iter()
        .map(|p| serde_json::json!({"page_id": p.page_id, "title": p.title, "content": p.content, "status": p.status.as_str()}))
        .collect();
    assert_eq!(pages["pages"], Value::Array(got_pages));
    assert_eq!(outcome.pages.errors, [] as [String; 0]);

    // Artifacts.
    let python_result = json("result.json");
    let rust_result = Value::Object(outcome.composed.result.clone());
    let want = normalised_artifacts(&python_result);
    let got = normalised_artifacts(&rust_result);
    assert_eq!(want.keys().collect::<Vec<_>>().len(), got.len());
    for (name, data) in &want {
        assert_eq!(Some(data), got.get(name), "artifact {name}");
    }

    // Top-level fields (the timing in the message normalised).
    for key in [
        "success",
        "errors",
        "failed_pages",
        "repository_context",
        "commit_hash",
        "branch",
        "provider_type",
        "wiki_id",
        "wiki_title",
        "wiki_description",
    ] {
        assert_eq!(python_result[key], rust_result[key], "{key}");
    }
    let keys = |v: &Value| v.as_object().unwrap().keys().cloned().collect::<Vec<_>>();
    assert_eq!(keys(&python_result), keys(&rust_result));
    let message = |v: &Value| {
        let text = v["result"].as_str().unwrap();
        let at = text.find("Execution Time: ").unwrap();
        let end = text[at..].find('s').unwrap() + at;
        format!("{}{}", &text[..at], &text[end..])
    };
    assert_eq!(message(&python_result), message(&rust_result));
}

/// A `PageSearch` that records the thread of every call.
struct ThreadProbe {
    inner: ReplaySearch,
    threads: Mutex<Vec<ThreadId>>,
}

impl PageSearch for ThreadProbe {
    fn search(
        &self,
        term: &str,
        cluster_id: Option<i64>,
        limit: usize,
    ) -> Result<Vec<String>, EngineError> {
        self.threads
            .lock()
            .unwrap()
            .push(std::thread::current().id());
        self.inner.search(term, cluster_id, limit)
    }

    fn symbol(&self, name: &str, macro_id: Option<i64>) -> Result<Vec<String>, EngineError> {
        self.threads
            .lock()
            .unwrap()
            .push(std::thread::current().id());
        self.inner.symbol(name, macro_id)
    }
}

async fn probe_generator(
    stop: StopSignal,
    thinking: Option<Thinking>,
) -> (Arc<PageGenerator<ThreadProbe>>, parity::Dump, StubModel) {
    let dump = parity::load_dump(&golden()).unwrap();
    let model = StubModel::start(dump.page_answer).await.unwrap();
    let generator = Arc::new(PageGenerator {
        retrieval: RetrievalContext {
            index: Arc::new(dump.index.clone()),
            search: Arc::new(ThreadProbe {
                inner: dump.search.clone(),
                threads: Mutex::new(Vec::new()),
            }),
            repo_root: dump.repo_root.clone(),
            flags: ExpansionFlags::from_env().unwrap(),
            budget: CONTEXT_TOKEN_BUDGET,
            plugin_mount: PluginMount::new(dump.repo_root.clone()),
        },
        chat: parity::stub_chat(&model.base_url).unwrap(),
        settings: parity::page_settings(&dump.identity),
        stop,
        thinking,
        admission: elitea_deepwiki_engine::llm::refusal_text::AdmissionStreak::default(),
    });
    (generator, dump, model)
}

/// Retrieval is CPU work: on a single-threaded runtime it must run off the
/// runtime's thread (the blocking pool), or four pages in flight would
/// stall the socket and every model stream.
#[tokio::test(flavor = "current_thread")]
async fn page_retrieval_runs_off_the_runtime_thread() {
    let (generator, dump, _model) = probe_generator(StopSignal::default(), None).await;
    let runtime_thread = std::thread::current().id();
    let pages = generate_pages(Arc::clone(&generator), &dump.structure, &dump.repo_context)
        .await
        .unwrap();
    assert_ne!(pages.pages, []);
    let threads = generator.retrieval.search.threads.lock().unwrap().clone();
    assert!(!threads.is_empty(), "the golden pages search");
    assert!(threads.iter().all(|t| *t != runtime_thread));
}

/// A stop before the fan-out starts no page and sends no model request.
#[tokio::test(flavor = "current_thread")]
async fn a_stop_starts_no_page() {
    let stop = StopSignal::default();
    stop.request();
    let (generator, dump, model) = probe_generator(stop, None).await;
    let result = generate_pages(generator, &dump.structure, &dump.repo_context).await;
    assert_eq!(
        result.map_err(|e| e.message),
        Err("Invocation cancelled".to_owned())
    );
    assert_eq!(model.requests(), [] as [serde_json::Value; 0]);
}

/// The Rust manifest is version 3: one entry per page artifact, the README
/// first, every page described from the structure (#3985).
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn the_rust_manifest_is_version_3() {
    let dump = parity::load_dump(&golden()).unwrap();
    let model = StubModel::start(dump.page_answer).await.unwrap();
    let (outcome, _) = parity::run_dump(dump, &model).await.unwrap();
    let result = &outcome.composed.result;
    let manifest: Value = serde_json::from_str(
        result["artifacts"]
            .as_array()
            .unwrap()
            .iter()
            .find(|a| a["object_type"] == "wiki_manifest")
            .unwrap()["data"]
            .as_str()
            .unwrap(),
    )
    .unwrap();
    assert_eq!(manifest["schema_version"], 3);
    let entries = manifest["pages"].as_array().unwrap();
    assert_eq!(entries.len(), outcome.pages.pages.len() + 1);
    assert_eq!(entries[0]["kind"], "index");
    let titles: Vec<&str> = entries[1..]
        .iter()
        .map(|p| p["title"].as_str().unwrap())
        .collect();
    let generated: Vec<&str> = outcome
        .pages
        .pages
        .iter()
        .map(|p| p.title.as_str())
        .collect();
    assert_eq!(titles, generated);
    let version = result["wiki_version_id"].as_str().unwrap();
    for (order, entry) in entries.iter().enumerate() {
        assert_eq!(entry["order"], order);
        assert_eq!(entry["status"], "ok");
        assert!(
            entry["key"]
                .as_str()
                .unwrap()
                .starts_with(&format!("acme--notes--main/versions/{version}/wiki_pages/"))
        );
    }
    let sections = manifest["sections"].as_array().unwrap();
    assert_eq!(sections.len(), outcome.structure.sections.len());
    assert_eq!(manifest["failed_pages"], serde_json::json!([]));

    // #3994 L7: every page names its planner page, and the version keeps
    // the plan those ids index, beside its pages.
    let plan_key = manifest["plan_key"].as_str().unwrap();
    assert_eq!(
        plan_key,
        format!("acme--notes--main/versions/{version}/wiki_plan.json")
    );
    let plan = result["artifacts"]
        .as_array()
        .unwrap()
        .iter()
        .find(|a| a["name"] == plan_key)
        .unwrap();
    let plan: Value = serde_json::from_str(plan["data"].as_str().unwrap()).unwrap();
    assert_eq!(plan, outcome.structure.to_value().unwrap());
    for entry in &entries[1..] {
        let page_id = entry["page_id"].as_str().unwrap();
        let (section, page) = page_id.split_once('#').unwrap();
        let spec = &plan["sections"][section.parse::<usize>().unwrap()]["pages"]
            [page.parse::<usize>().unwrap()];
        assert_eq!(spec["page_name"], entry["title"]);
        // #3994 L5: the engine's questions, from what the planner asked for
        // (none when the planner said nothing a reader would ask about).
        let asked = entry
            .get("suggested_questions")
            .and_then(Value::as_array)
            .map_or(0, Vec::len);
        assert!(asked <= 3, "{entry}");
    }
    assert!(
        entries[1..]
            .iter()
            .any(|e| e.get("suggested_questions").is_some()),
        "no page carries suggested questions"
    );
    assert!(entries[0].get("page_id").is_none());
}

/// The page phase reports page counts as `page_progress` events: 0 of N
/// first, then one per finished page, the last N of N (#3985).
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn page_progress_counts_every_page() {
    let lines = Arc::new(Mutex::new(Vec::<String>::new()));
    let sink = Arc::clone(&lines);
    let thinking: Thinking = Arc::new(move |line: String| sink.lock().unwrap().push(line));
    let (generator, dump, _model) = probe_generator(StopSignal::default(), Some(thinking)).await;
    let pages = generate_pages(Arc::clone(&generator), &dump.structure, &dump.repo_context)
        .await
        .unwrap();
    let total = pages.pages.len();
    let events: Vec<Value> = lines
        .lock()
        .unwrap()
        .iter()
        .filter_map(|l| serde_json::from_str::<Value>(l).ok())
        .filter(|e| e["event"] == "page_progress")
        .map(|e| e["data"].clone())
        .collect();
    assert_eq!(events.len(), total + 1);
    assert_eq!(
        events[0],
        serde_json::json!({"pages_total": total, "pages_done": 0, "pages_failed": 0})
    );
    for (done, event) in events.iter().enumerate() {
        assert_eq!(event["pages_total"], total);
        assert_eq!(event["pages_done"], done);
        assert_eq!(event["pages_failed"], 0);
        assert_eq!(event.get("page_title").is_some(), done > 0);
    }
}
