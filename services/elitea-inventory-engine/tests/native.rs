//! The native runner over a REAL Unix socket, as the Go host calls it:
//! `run_ingestion` against a local git server, a mock gateway and
//! PostgreSQL, then the status tools. Needs `INVENTORY_TEST_DSN` and the
//! `loopback-git-http` feature.

#![cfg(feature = "loopback-git-http")]

mod common;

use elitea_engine_sidecar::client::EngineClient;
use elitea_engine_sidecar::server;
use elitea_inventory_engine::config::Settings;
use elitea_inventory_engine::native::NativeRunner;
use elitea_inventory_engine::runner::Runner;
use elitea_inventory_engine::store::{self, GraphKey};
use elitea_object_ids::{ProjectId, ToolkitId};
use serde_json::{Value, json};
use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::time::Duration;

async fn invoke(socket: &Path, tool: &str, arguments: &Value) -> Vec<Value> {
    let mut client = EngineClient::connect(socket).await.expect("connect");
    tokio::time::timeout(
        Duration::from_mins(1),
        client.invoke(&format!("i-{tool}"), tool, arguments),
    )
    .await
    .expect("an answer in time")
    .expect("a stream")
}

fn answer(prompt: &str) -> String {
    if prompt.starts_with("Extract semantic entities") && prompt.contains("Refund policy") {
        r#"[{"type": "feature", "name": "Refund requests", "line_start": 1, "line_end": 5,
             "properties": {"description": "Customers request refunds"}}]"#
            .to_owned()
    } else {
        "[]".to_owned()
    }
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn run_ingestion_over_the_socket_builds_the_graph_and_reports_status() {
    let Some(pool) = common::database("socket").await else {
        return;
    };
    let root = common::scratch("socket");
    common::repository(&root);
    let policy = format!(
        "# Refund policy\n\n{}",
        "Customers request a refund through support within thirty days.\n".repeat(25)
    );
    common::publish(&root, &[("docs/refunds.md", Some(policy.as_str()))]);
    let git_port = common::serve(&root).await;
    let gateway = common::gateway(answer).await;
    // elitea-vector, admitting the invocation's bearer ("k") for project 7.
    let (vectors, vector_url) = common::fake_vector(&[("k", 7)]).await;

    let env: HashMap<String, String> = [
        ("ELITEA_INVENTORY_RUNNER", "native".to_owned()),
        (
            "ELITEA_INVENTORY_DATABASE_URL",
            common::database_url("socket"),
        ),
        ("ELITEA_INVENTORY_GIT_ALLOWLIST", "127.0.0.1".to_owned()),
        // The platform listener: the mock gateway (only its origin counts).
        ("ELITEA_INVENTORY_MODEL_SERVICE_URL", gateway.clone()),
        ("ELITEA_INVENTORY_VECTOR_URL", vector_url),
        (
            "ELITEA_INVENTORY_SCRATCH_PATH",
            root.join("jobs").display().to_string(),
        ),
    ]
    .into_iter()
    .map(|(k, v)| (k.to_owned(), v))
    .collect();
    let settings = Settings::from_lookup(|name| env.get(name).cloned()).expect("settings");
    let runner = Runner::Native(NativeRunner::new(settings).expect("runner"));
    let socket = PathBuf::from(format!("/tmp/inat-{}/e.sock", std::process::id()));
    let listener = server::bind(&socket).expect("bind");
    tokio::spawn(server::serve(
        listener,
        runner,
        std::future::pending::<()>(),
    ));

    let arguments = json!({
        "family": "inventory",
        "project_id": guid(7),
        "application_id": guid(70),
        "params": {
            "source": {
                "toolkit_id": guid(5), "type": "github", "name": "repo",
                "github_configuration": {"base_url": format!("http://127.0.0.1:{git_port}")},
                "repository": "o/r"
            },
            "llm_settings": {"api_base": gateway, "api_key": "k", "organization": "7"},
            "llm_model": "chat-model",
            "embedding_model": "embed-model"
        }
    });
    let lines = invoke(&socket, "run_ingestion", &arguments).await;
    let last = lines.last().cloned().unwrap_or_default();
    let result = &last["result"];
    assert_eq!(result["success"], json!(true), "{last}");
    let text = result["result"].as_str().unwrap_or_default();
    assert!(
        text.starts_with("# Ingestion Complete: repo\n\n**Source:** repo\n**Documents:** 3\n"),
        "{text}"
    );
    assert_eq!(
        result["artifacts"],
        json!([]),
        "the graph is in PostgreSQL, not a bucket object"
    );
    let thinking: Vec<&str> = lines
        .iter()
        .filter_map(|l| l["thinking"].as_str())
        .collect();
    assert!(thinking.contains(&"Running run_ingestion"), "{thinking:?}");
    assert!(
        thinking.iter().any(|t| t.starts_with("[embeddings]")),
        "{thinking:?}"
    );

    let key = GraphKey::new(
        ProjectId::from_test_number(7),
        ToolkitId::from_test_number(70),
    )
    .expect("key");
    let (graph, _) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    let feature = graph
        .nodes()
        .find(|(_, n)| n["name"] == json!("Refund requests"))
        .map(|(_, n)| n.clone())
        .expect("the model's feature");
    assert_eq!(feature["type"], json!("feature"));
    assert_eq!(feature["embedding"], json!([0.1, 0.2, 0.3, 0.4]));
    assert_eq!(graph.metadata["embeddings_model"], json!("embed-model"));
    assert_eq!(graph.metadata["embeddings_dimension"], json!(4));
    // The entity vectors went to elitea-vector with the invocation's bearer
    // before the run committed, under the generation the graph row records.
    let embedded = graph
        .nodes()
        .filter(|(_, n)| {
            n.get("embedding")
                .and_then(Value::as_array)
                .is_some_and(|v| !v.is_empty())
        })
        .count();
    assert!(embedded > 0);
    assert_eq!(vectors.point_count(), embedded);
    assert!(vectors.bearers().iter().all(|bearer| bearer == "Bearer k"));
    let generation = || async {
        sqlx::query_scalar::<_, Option<String>>(
            "SELECT vector_generation FROM inventory_graph.graphs
              WHERE project_id = '00000000-0000-0000-0000-000000000007' AND application_id = '00000000-0000-0000-0000-000000000070'",
        )
        .fetch_one(&pool)
        .await
        .expect("the graph row")
    };
    assert!(generation().await.is_some());

    let mut status_arguments = arguments.clone();
    status_arguments["params"] = json!({"output_format": "json"});
    let status = invoke(&socket, "get_sources_status", &status_arguments).await;
    let summary: Value = serde_json::from_str(
        status
            .last()
            .and_then(|l| l["result"]["result"].as_str())
            .unwrap_or_default(),
    )
    .expect("json");
    assert_eq!(summary["total_sources"], json!(1));
    assert_eq!(summary["status_counts"]["completed"], json!(1));
    let running = invoke(&socket, "get_ingestion_status", &arguments).await;
    assert!(
        running
            .last()
            .and_then(|l| l["result"]["result"].as_str())
            .is_some_and(|t| t.starts_with("No active ingestion for this toolkit."))
    );

    // A read tool answers from the stored graph, through the view cache.
    let mut search = arguments.clone();
    search["params"] = json!({"query": "refund"});
    let found = invoke(&socket, "search_graph", &search).await;
    assert!(
        found
            .last()
            .and_then(|l| l["result"]["result"].as_str())
            .is_some_and(|t| t.contains("Refund requests")),
        "{found:?}"
    );

    // No LLM model: refused before anything runs.
    let mut no_model = arguments.clone();
    no_model["params"]
        .as_object_mut()
        .map(|p| p.remove("llm_model"));
    let refused = invoke(&socket, "run_ingestion", &no_model).await;
    assert!(
        refused
            .last()
            .and_then(|l| l["error"]["message"].as_str())
            .is_some_and(|m| m.starts_with("no LLM model is configured"))
    );
    // The source goes: its entities, its status.
    let mut remove = arguments.clone();
    remove["params"] = json!({"source": arguments["params"]["source"].clone()});
    let removed = invoke(&socket, "remove_source_entities", &remove).await;
    let text = removed
        .last()
        .and_then(|l| l["result"]["result"].as_str())
        .unwrap_or_default()
        .to_owned();
    assert!(
        text.starts_with("Removed ")
            && text.ends_with(&format!(" entities from toolkit {}", guid(5))),
        "{removed:?}"
    );
    let (graph, _) = store::load(&pool, key)
        .await
        .expect("load")
        .expect("a graph");
    assert!(
        graph.nodes().all(|(_, n)| n["citations"]
            .as_array()
            .is_none_or(|c| c.iter().all(|c| c["source_toolkit"] != json!("repo")))),
        "nothing the source cited is left"
    );
    let status = invoke(&socket, "get_sources_status", &status_arguments).await;
    let summary: Value = serde_json::from_str(
        status
            .last()
            .and_then(|l| l["result"]["result"].as_str())
            .unwrap_or_default(),
    )
    .expect("json");
    assert_eq!(summary["total_sources"], json!(0));
    // That call carried no bearer (no llm_settings): its write published no
    // generation, and the first ranking with one backfills the graph.
    assert_eq!(generation().await, None);
    let _ = std::fs::remove_dir_all(&root);
}

fn guard_key() -> GraphKey {
    GraphKey::new(
        ProjectId::from_test_number(7),
        ToolkitId::from_test_number(71),
    )
    .expect("key")
}

/// The size guard (#3889) over the socket: with a threshold of one file, an
/// unconfirmed run of a three-file source is refused with its numbers and
/// changes nothing; `estimate_only` answers the numbers; `confirm` runs it.
#[tokio::test]
async fn a_run_above_the_threshold_needs_a_confirmation() {
    let Some(pool) = common::database("guard").await else {
        return;
    };
    let root = common::scratch("guard");
    common::repository(&root);
    let policy = format!(
        "# Refund policy\n\n{}",
        "Customers request a refund through support within thirty days.\n".repeat(25)
    );
    common::publish(&root, &[("docs/refunds.md", Some(policy.as_str()))]);
    let git_port = common::serve(&root).await;
    let gateway = common::gateway(answer).await;
    let (_vectors, vector_url) = common::fake_vector(&[("k", 7)]).await;
    let env: HashMap<String, String> = [
        ("ELITEA_INVENTORY_RUNNER", "native".to_owned()),
        (
            "ELITEA_INVENTORY_DATABASE_URL",
            common::database_url("guard"),
        ),
        ("ELITEA_INVENTORY_GIT_ALLOWLIST", "127.0.0.1".to_owned()),
        ("ELITEA_INVENTORY_MODEL_SERVICE_URL", gateway.clone()),
        ("ELITEA_INVENTORY_VECTOR_URL", vector_url),
        ("ELITEA_INVENTORY_CONFIRM_FILES", "1".to_owned()),
        (
            "ELITEA_INVENTORY_SCRATCH_PATH",
            root.join("jobs").display().to_string(),
        ),
    ]
    .into_iter()
    .map(|(k, v)| (k.to_owned(), v))
    .collect();
    let settings = Settings::from_lookup(|name| env.get(name).cloned()).expect("settings");
    let runner = Runner::Native(NativeRunner::new(settings).expect("runner"));
    let socket = PathBuf::from(format!("/tmp/igrd-{}/e.sock", std::process::id()));
    let listener = server::bind(&socket).expect("bind");
    tokio::spawn(server::serve(
        listener,
        runner,
        std::future::pending::<()>(),
    ));
    let mut arguments = json!({
        "family": "inventory", "project_id": guid(7), "application_id": guid(71),
        "params": {
            "source": {
                "toolkit_id": guid(5), "type": "github", "name": "repo",
                "github_configuration": {"base_url": format!("http://127.0.0.1:{git_port}")},
                "repository": "o/r"
            },
            "llm_settings": {"api_base": gateway, "api_key": "k", "organization": "7"},
            "llm_model": "chat-model"
        }
    });

    let refused = invoke(&socket, "run_ingestion", &arguments).await;
    let message = refused
        .last()
        .and_then(|l| l["error"]["message"].as_str())
        .unwrap_or_default()
        .to_owned();
    assert!(message.contains("was not started"), "{refused:?}");
    assert!(message.contains("3 files to read"), "{message}");
    assert!(message.contains("confirm=true"), "{message}");
    let key = guard_key();
    assert!(
        store::load(&pool, key).await.expect("load").is_none(),
        "a refused run writes no graph"
    );

    // A run the lease refuses anyway is refused as busy, before the clone
    // the estimate would cost.
    let held = store::sources::lease(&pool, key)
        .await
        .expect("lease")
        .expect("free");
    let busy = invoke(&socket, "run_ingestion", &arguments).await;
    let busy_answer = busy.last().map(ToString::to_string).unwrap_or_default();
    assert!(
        busy_answer.contains("another ingestion of this Inventory toolkit is running"),
        "{busy:?}"
    );
    assert!(!busy_answer.contains("was not started"), "{busy:?}");
    held.release().await.expect("release");

    arguments["params"]["estimate_only"] = json!(true);
    arguments["params"]["output_format"] = json!("json");
    let estimated = invoke(&socket, "run_ingestion", &arguments).await;
    let document: Value = serde_json::from_str(
        estimated
            .last()
            .and_then(|l| l["result"]["result"].as_str())
            .unwrap_or_default(),
    )
    .expect("json");
    assert_eq!(document["files"], json!(3), "{document}");
    assert_eq!(document["confirmation_required"], json!(true));
    assert!(
        document["chunks"].as_u64().is_some_and(|c| c >= 1),
        "{document}"
    );

    arguments["params"]["estimate_only"] = json!(false);
    arguments["params"]["confirm"] = json!(true);
    let ran = invoke(&socket, "run_ingestion", &arguments).await;
    let last = ran.last().cloned().unwrap_or_default();
    assert_eq!(last["result"]["success"], json!(true), "{last}");
    assert!(store::load(&pool, key).await.expect("load").is_some());
}

/// The canonical GUID text of test number `n`.
fn guid(n: u128) -> String {
    ProjectId::from_test_number(n).to_string()
}
