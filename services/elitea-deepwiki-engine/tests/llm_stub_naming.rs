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

use elitea_deepwiki_engine::errors::{EngineError, ErrorType};
use elitea_deepwiki_engine::llm::{ChatMessage, ChatRequest};
use elitea_deepwiki_engine::structure::cluster::{ClusterPlanner, ClusterSettings};
use elitea_deepwiki_engine::structure::index::{IndexNode, PlannerIndex};
use elitea_deepwiki_engine::structure::model::ChatModel;
use serde_json::Value;
use std::path::PathBuf;
use std::process::Stdio;
use std::sync::atomic::{AtomicUsize, Ordering};
use tokio::io::AsyncWriteExt;

const ANSWER: &str = "import sys\n\
sys.path.insert(0, sys.argv[1])\n\
import llm_stub\n\
sys.stdout.buffer.write(llm_stub.answer(sys.stdin.buffer.read().decode('utf-8')).encode('utf-8'))\n";

fn manifest_dir() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
}

/// Answers every request with `llm_stub.answer` over the messages joined
/// as the stub's HTTP handler joins them.
struct PythonStub {
    calls: AtomicUsize,
}

impl ChatModel for PythonStub {
    async fn complete(&self, request: &ChatRequest) -> Result<String, EngineError> {
        self.calls.fetch_add(1, Ordering::SeqCst);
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
        Ok(String::from_utf8(output.stdout).expect("the stub answers UTF-8"))
    }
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
    PlannerIndex::new(
        nodes,
        &[],
        cluster["repo_identifier"].as_str().map(str::to_owned),
    )
}

#[tokio::test]
async fn the_stub_names_pages_from_the_planners_real_prompts() {
    let index = index();
    let model = PythonStub {
        calls: AtomicUsize::new(0),
    };
    let spec = ClusterPlanner::new(&index, ClusterSettings::default())
        .plan_structure(&model)
        .await
        .expect("plans");
    assert!(
        model.calls.load(Ordering::SeqCst) > 0,
        "the planner asked the stub nothing"
    );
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
