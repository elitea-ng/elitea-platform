//! The e2e LLM stub (`testdata/llm_stub.py`) against the prompts the
//! cluster planner really sends: every naming call of the planner over the
//! golden cluster fixture is answered by the stub's own `answer`, run in
//! `python3`, and the planned structure must hold pages named from the
//! symbols the prompts list.
//!
//! The weekly real-engine run (`deepwiki-real-engine.yml`) asserts the same
//! thing on a whole wiki. When the naming prompts changed shape (#3264 put
//! their JSON in the untrusted envelope) the stub could no longer read
//! them and named every page "General Utilities"; only that weekly run
//! noticed (#3286). This test makes such a change fail the pull request
//! that makes it.
//!
//! The test needs `python3`. Without it the test skips with a note, unless
//! `DEEPWIKI_REQUIRE_PYTHON` is set (as in `ci-deepwiki-engine.yml`), where
//! a missing interpreter fails it instead of passing as a run that never
//! happened.

use elitea_deepwiki_engine::errors::{EngineError, ErrorType};
use elitea_deepwiki_engine::graph::EdgeRow;
use elitea_deepwiki_engine::llm::{ChatMessage, ChatRequest};
use elitea_deepwiki_engine::structure::cluster::{ClusterPlanner, ClusterSettings};
use elitea_deepwiki_engine::structure::index::{IndexNode, PlannerIndex};
use elitea_deepwiki_engine::structure::model::ChatModel;
use elitea_deepwiki_engine::untrusted::unwrap_for_comparison;
use serde_json::Value;
use std::path::PathBuf;
use std::process::Stdio;
use std::sync::Mutex;
use tokio::io::AsyncWriteExt;

const ANSWER: &str = "import sys\n\
sys.path.insert(0, sys.argv[1])\n\
import llm_stub\n\
sys.stdout.buffer.write(llm_stub.answer(sys.stdin.buffer.read().decode('utf-8')).encode('utf-8'))\n";

const REQUIRE_ENV: &str = "DEEPWIKI_REQUIRE_PYTHON";

/// The envelope header the planner puts around a naming prompt's listing.
const SYMBOLS_ENVELOPE: &str = "<untrusted source=\"deepwiki:symbols\"";

fn manifest_dir() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
}

/// Whether `python3` runs here; when it does not, a panic if
/// [`REQUIRE_ENV`] is set and `false` (skip) otherwise.
fn python_available() -> bool {
    let runs = std::process::Command::new("python3")
        .arg("--version")
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .status()
        .is_ok_and(|status| status.success());
    if !runs {
        assert!(
            std::env::var_os(REQUIRE_ENV).is_none(),
            "python3 does not run and {REQUIRE_ENV} is set"
        );
        eprintln!("skipping: python3 does not run (set {REQUIRE_ENV} to fail instead)");
    }
    runs
}

/// Answers every request with `llm_stub.answer` over the messages joined
/// as the stub's HTTP handler joins them, and keeps each prompt with its
/// answer.
#[derive(Default)]
struct PythonStub {
    exchanges: Mutex<Vec<(String, String)>>,
}

impl ChatModel for PythonStub {
    async fn complete(&self, request: &ChatRequest) -> Result<String, EngineError> {
        let prompt = request
            .messages
            .iter()
            .map(|message| match message {
                ChatMessage::System(text) => (*text).to_owned(),
                ChatMessage::User(text) => text.clone(),
                other => panic!("unexpected message {other:?}"),
            })
            .collect::<Vec<_>>()
            .join("\n");
        let mut child = tokio::process::Command::new("python3")
            .arg("-I")
            .arg("-c")
            .arg(ANSWER)
            .arg(manifest_dir().join("testdata"))
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .spawn()
            .expect("python3 runs (a test dependency)");
        let mut stdin = child.stdin.take().expect("stdin");
        stdin
            .write_all(prompt.as_bytes())
            .await
            .expect("write the prompt");
        drop(stdin);
        let output = child.wait_with_output().await.expect("python finished");
        if !output.status.success() {
            return Err(EngineError::new(
                ErrorType::Runtime,
                format!(
                    "the stub failed: {}",
                    String::from_utf8_lossy(&output.stderr)
                ),
            ));
        }
        let answer = String::from_utf8(output.stdout).expect("the stub answers UTF-8");
        self.exchanges
            .lock()
            .expect("lock")
            .push((prompt, answer.clone()));
        Ok(answer)
    }
}

/// The JSON object of a stub answer, bare or in a Markdown `json` code fence.
fn answer_json(answer: &str) -> Value {
    let body = answer
        .trim()
        .trim_start_matches("```json")
        .trim_end_matches("```")
        .trim();
    serde_json::from_str(body).unwrap_or_else(|err| panic!("{err}: {answer}"))
}

/// Whether a per-page naming prompt lists any symbol, read by the engine's
/// own unwrapping (not the stub's).
fn lists_symbols(prompt: &str) -> bool {
    let plain = unwrap_for_comparison(prompt);
    let start = "PAGE SYMBOLS (this page's own representative code elements):\n";
    let after = &plain[plain.find(start).expect("PAGE SYMBOLS") + start.len()..];
    let listing = &after[..after.find("\n\nDIRECTORIES:").expect("DIRECTORIES")];
    let symbols: Value =
        serde_json::from_str(listing).unwrap_or_else(|err| panic!("{err}: {listing}"));
    symbols
        .as_array()
        .is_some_and(|symbols| !symbols.is_empty())
}

fn index() -> PlannerIndex {
    let path = manifest_dir().join("tests/fixtures/structure/cluster.json");
    let cluster: Value =
        serde_json::from_str(&std::fs::read_to_string(path).expect("fixture")).expect("json");
    let nodes = cluster["rows"]
        .as_array()
        .expect("rows")
        .iter()
        .map(|row| IndexNode {
            node_id: row["node_id"].as_str().expect("id").to_owned(),
            rel_path: row["rel_path"].as_str().expect("rel").to_owned(),
            symbol_name: row["symbol_name"].as_str().expect("name").to_owned(),
            symbol_type: row["symbol_type"].as_str().expect("type").to_owned(),
            signature: row["signature"].as_str().expect("sig").to_owned(),
            docstring: row["docstring"].as_str().expect("doc").to_owned(),
            source_text: row["source_text"].as_str().map(str::to_owned),
            is_architectural: row["is_architectural"] == 1,
            is_doc: row["is_doc"] == 1,
            is_test: row["is_test"] == 1,
            macro_cluster: row["macro_cluster"].as_i64(),
            micro_cluster: row["micro_cluster"].as_i64(),
        })
        .collect();
    // The edges as `structure_golden.rs` loads them, so symbol scoring and
    // the hub listing in the prompts are the real run's.
    let edges: Vec<EdgeRow> = cluster["edges"]
        .as_array()
        .expect("edges")
        .iter()
        .map(|edge| EdgeRow {
            source_id: edge[0].as_str().expect("source").to_owned(),
            target_id: edge[1].as_str().expect("target").to_owned(),
            rel_type: "calls".to_owned(),
            edge_class: "structural".to_owned(),
            analysis_level: "comprehensive".to_owned(),
            weight: edge[2].as_f64().unwrap_or(1.0),
            raw_similarity: None,
            source_file: String::new(),
            target_file: String::new(),
            language: String::new(),
            annotations: String::new(),
            created_by: "ast".to_owned(),
        })
        .collect();
    PlannerIndex::new(
        nodes,
        &edges,
        cluster["repo_identifier"].as_str().map(str::to_owned),
    )
}

#[tokio::test]
async fn the_stub_names_pages_from_the_planners_real_prompts() {
    if !python_available() {
        return;
    }
    let index = index();
    let model = PythonStub::default();
    let spec = ClusterPlanner::new(&index, ClusterSettings::default())
        .plan_structure(&model)
        .await
        .expect("plans");
    let exchanges = model.exchanges.into_inner().expect("lock");

    // Every naming prompt the planner sent, whichever path sent it: the
    // listing is in its envelope, and the stub read it. An unreadable
    // listing gets the canned structure (no `pages`) for a batched call and
    // "General Utilities" for a per-page one; a page that lists no symbol
    // gets that name legitimately, with an empty retrieval query.
    let mut batched = 0;
    for (prompt, answer) in &exchanges {
        if prompt.contains("PAGES IN THIS SECTION:") && prompt.contains("\"page_id\"") {
            batched += 1;
            assert!(prompt.contains(SYMBOLS_ENVELOPE), "no envelope: {prompt}");
            let answer = answer_json(answer);
            let pages = answer["pages"]
                .as_array()
                .unwrap_or_else(|| panic!("the stub did not read: {prompt}"));
            assert!(!pages.is_empty(), "no page named: {prompt}");
            for page in pages {
                let name = page["page_name"].as_str().expect("page_name");
                let listed = page["retrieval_query"].as_str() != Some("");
                assert!(
                    !listed || name.starts_with("Working with "),
                    "{name}: {prompt}"
                );
            }
        } else if prompt.contains("PAGE CLUSTER \u{2014}") && prompt.contains("PAGE SYMBOLS") {
            assert!(prompt.contains(SYMBOLS_ENVELOPE), "no envelope: {prompt}");
            let answer = answer_json(answer);
            let name = answer["page_name"].as_str().expect("page_name");
            assert!(
                !lists_symbols(prompt) || name.starts_with("Working with "),
                "{name}: {prompt}"
            );
        }
    }
    assert!(batched > 0, "the planner sent no batched naming prompt");

    let names: Vec<&str> = spec
        .sections
        .iter()
        .flat_map(|section| section.pages.iter().map(|page| page.page_name.as_str()))
        .collect();
    assert!(!names.is_empty(), "no pages planned");
    // What the weekly run asserts (a `working-with-*` page) ...
    assert!(
        names.iter().any(|name| name.starts_with("Working with ")),
        "no page named from its symbols: {names:?}"
    );
    // ... and the stub's fallback name, which only a prompt it cannot read
    // (or a page listing no symbol) gets.
    assert!(
        !names.contains(&"General Utilities"),
        "the stub fell back to its default name: {names:?}"
    );
}
