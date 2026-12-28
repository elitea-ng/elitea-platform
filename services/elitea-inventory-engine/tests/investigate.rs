//! `investigate` over a REAL Unix socket: a scripted model that calls a
//! graph tool, then a source toolkit's tool (through a fake of elitea-main's
//! `InternalToolService/InvokeToolkit`, which must receive the invocation's
//! bearer), then answers. Needs `INVENTORY_TEST_DSN`.

mod common;

use elitea_engine_sidecar::client::EngineClient;
use elitea_engine_sidecar::server;
use elitea_inventory_engine::config::Settings;
use elitea_inventory_engine::graph::{Citation, Graph};
use elitea_inventory_engine::native::NativeRunner;
use elitea_inventory_engine::runner::Runner;
use elitea_inventory_engine::store::{GraphKey, sources};
use elitea_object_ids::{ProjectId, ToolkitId};
use elitea_platform_rpc::pb::internal_tool_service_server::InternalToolServiceServer;
use elitea_platform_rpc::testing::FakeInternalTools;
use serde_json::{Value, json};
use std::collections::{BTreeMap, HashMap};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::Duration;

type Seen = Arc<Mutex<Vec<Value>>>;

/// The model: by how many tool results the conversation already holds.
async fn completions(
    axum::extract::State(seen): axum::extract::State<Seen>,
    axum::Json(body): axum::Json<Value>,
) -> axum::Json<Value> {
    seen.lock().map(|mut s| s.push(body.clone())).ok();
    let tool_results = body["messages"].as_array().map_or(0, |m| {
        m.iter().filter(|m| m["role"] == json!("tool")).count()
    });
    let call = |name: &str, arguments: Value| {
        json!({"role": "assistant", "content": null, "tool_calls": [{
            "id": format!("call-{tool_results}"), "type": "function",
            "function": {"name": name, "arguments": arguments.to_string()}
        }]})
    };
    let message = match tool_results {
        0 => call("search_knowledge_graph", json!({"query": "refund"})),
        1 => call("repo_read_file", json!({"file_path": "docs/refunds.md"})),
        _ => json!({"role": "assistant", "content":
            "Refunds go through `RefundService`.\nSource: repo - docs/refunds.md"}),
    };
    axum::Json(json!({
        "id": "x", "object": "chat.completion", "model": "m",
        "choices": [{"index": 0, "finish_reason": "stop", "message": message}],
        "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}
    }))
}

async fn invoke(socket: &Path, arguments: &Value) -> Vec<Value> {
    let mut client = EngineClient::connect(socket).await.expect("connect");
    tokio::time::timeout(
        Duration::from_mins(1),
        client.invoke("i", "investigate", arguments),
    )
    .await
    .expect("an answer in time")
    .expect("a stream")
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn investigate_asks_the_model_with_graph_and_source_tools() {
    let Some(pool) = common::database("investigate").await else {
        return;
    };
    let key = GraphKey::new(
        ProjectId::from_test_number(7),
        ToolkitId::from_test_number(70),
    )
    .expect("key");
    let mut graph = Graph::new();
    let cite = Citation {
        file_path: "src/refund.py".to_owned(),
        source_toolkit: Some("repo".to_owned()),
        ..Citation::default()
    };
    graph.add_entity("r1", "RefundService", "class", Some(&cite), None);
    sources::start(
        &pool,
        key,
        &sources::SourceStatus {
            toolkit_id: guid(5),
            toolkit_name: "repo".to_owned(),
            toolkit_type: "github".to_owned(),
            branch: Some("main".to_owned()),
        },
    )
    .await
    .expect("status");
    sources::complete(
        &pool,
        key,
        &graph,
        &sources::Completion {
            toolkit_id: &guid(5),
            source_name: "repo",
            documents: &BTreeMap::new(),
            counts: sources::RunCounts::default(),
            commit_sha: None,
        },
    )
    .await
    .expect("graph");

    let model_seen: Seen = Arc::default();
    // elitea-main's toolkit invocation: the `test_tool` route's answer.
    let platform = FakeInternalTools::new("callback-bearer").with_invoke_result(
        &["running"],
        r##"{"ok": true, "task_id": "t", "tool_name": "read_file", "result": "# Refund policy\nRefunds within 30 days."}"##,
    );
    let app = axum::Router::new()
        .route("/llm/v1/chat/completions", axum::routing::post(completions))
        .with_state(Arc::clone(&model_seen));
    // The engine's model calls are elitea.llm.v1.ModelService; the fake
    // answers them through these handlers. The source tool is
    // elitea.runtime.v1.InternalToolService on the same listener.
    let app = elitea_model_rpc::testing::with_model_service(app, "/llm/v1").route_service(
        "/elitea.runtime.v1.InternalToolService/{*method}",
        InternalToolServiceServer::new(platform.clone()),
    );
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind");
    let port = listener.local_addr().expect("addr").port();
    tokio::spawn(async move { axum::serve(listener, app).await.expect("serve") });

    let (_vectors, vector_url) = common::fake_vector(&[("callback-bearer", 7)]).await;
    let env: HashMap<String, String> = [
        ("ELITEA_INVENTORY_RUNNER", "native".to_owned()),
        (
            "ELITEA_INVENTORY_DATABASE_URL",
            common::database_url("investigate"),
        ),
        ("ELITEA_INVENTORY_VECTOR_URL", vector_url),
        (
            "ELITEA_INVENTORY_MODEL_SERVICE_URL",
            format!("http://127.0.0.1:{port}"),
        ),
    ]
    .into_iter()
    .map(|(k, v)| (k.to_owned(), v))
    .collect();
    let settings = Settings::from_lookup(|name| env.get(name).cloned()).expect("settings");
    let runner = Runner::Native(NativeRunner::new(settings).expect("runner"));
    let socket = PathBuf::from(format!("/tmp/iinv-{}/e.sock", std::process::id()));
    let listener = server::bind(&socket).expect("bind");
    tokio::spawn(server::serve(
        listener,
        runner,
        std::future::pending::<()>(),
    ));

    let arguments = json!({
        "family": "inventory_search", "project_id": guid(7), "application_id": guid(70),
        "params": {
            "question": "How are refunds handled?",
            "llm_model": "chat-model",
            "entity_types": "class, service",
            "history": [
                {"role": "user", "content": "What handles payments?"},
                {"role": "assistant", "content": "The payment gateway."}
            ],
            "llm_settings": {"api_base": format!("http://127.0.0.1:{port}/llm/v1"), "api_key": "callback-bearer", "organization": "7"},
            "output_format": "json"
        }
    });
    let lines = invoke(&socket, &arguments).await;
    let last = lines.last().cloned().unwrap_or_default();
    let result: Value =
        serde_json::from_str(last["result"]["result"].as_str().unwrap_or("null")).expect("json");
    assert_eq!(
        result["answer"],
        json!("Refunds go through `RefundService`.\nSource: repo - docs/refunds.md"),
        "{last}"
    );
    assert_eq!(result["tokens_in"], json!(30));
    assert_eq!(result["total_tokens"], json!(45));
    let tools: Vec<&str> = result["tool_calls"]
        .as_array()
        .into_iter()
        .flatten()
        .filter_map(|c| c["tool"].as_str())
        .collect();
    assert_eq!(tools, ["search_knowledge_graph", "repo_read_file"]);
    assert_eq!(
        result["citations"],
        json!([{"source_toolkit": "repo", "file_path": "docs/refunds.md"}, {"entity_name": "RefundService"}])
    );
    // #3970: the cited entity by id, and the run's wall time.
    assert_eq!(result["entities"], json!(["r1"]));
    assert!(result["duration_ms"].is_u64(), "{result}");

    let platform = platform.calls();
    assert_eq!(platform.len(), 1);
    assert_eq!(platform[0].project_id, ProjectId::from_test_number(7));
    assert_eq!(platform[0].scope, guid(5), "the toolkit id");
    assert_eq!(platform[0].bearer, "callback-bearer");
    assert_eq!(platform[0].name, "read_file");
    // Only the tool and its arguments travel (material.SourceToolGate):
    // the request has no field for a model or settings.
    assert_eq!(
        serde_json::from_slice::<Value>(&platform[0].arguments).expect("json"),
        json!({"file_path": "docs/refunds.md"})
    );

    let model = model_seen.lock().map(|s| s.clone()).unwrap_or_default();
    let first = &model[0];
    let system = first["messages"][0]["content"].as_str().unwrap_or_default();
    assert!(
        system.contains(
            "## Current Settings\nDepth: 2 (relationship hops to traverse)\nMax nodes: 500"
        ),
        "{system}"
    );
    assert!(system.contains("Entity types: class, service"));
    // #3970: the earlier turns reach the model ahead of the question.
    let conversation: Vec<(&str, &str)> = first["messages"]
        .as_array()
        .into_iter()
        .flatten()
        .skip(1)
        .map(|m| {
            (
                m["role"].as_str().unwrap_or_default(),
                m["content"].as_str().unwrap_or_default(),
            )
        })
        .collect();
    assert_eq!(
        conversation,
        [
            ("user", "What handles payments?"),
            ("assistant", "The payment gateway."),
            ("user", "How are refunds handled?"),
        ]
    );
    let offered: Vec<&str> = first["tools"]
        .as_array()
        .into_iter()
        .flatten()
        .filter_map(|t| t["function"]["name"].as_str())
        .collect();
    assert!(
        offered.contains(&"repo_read_file") && offered.contains(&"repo_search_code"),
        "{offered:?}"
    );
    assert!(
        !offered
            .iter()
            .any(|t| t.contains("create") || t.contains("update")),
        "read-only source tools only"
    );
    assert_eq!(first["temperature"], json!(0.1));
    let source_answer = model[2]["messages"]
        .as_array()
        .and_then(|m| m.last())
        .cloned()
        .unwrap_or_default();
    assert_eq!(
        source_answer["content"],
        json!("# Refund policy\nRefunds within 30 days.")
    );
}

#[tokio::test]
async fn a_call_without_a_question_answers_the_python_refusal() {
    let question =
        elitea_inventory_engine::investigate::Question::from_params(&serde_json::Map::new());
    assert!(question.is_none());
    assert_eq!(
        elitea_inventory_engine::investigate::missing_question(),
        r#"{"error": "Missing required parameter: question", "usage": "Provide a 'question' parameter with your investigation query"}"#
    );
}

/// The canonical GUID text of test number `n`.
fn guid(n: u128) -> String {
    ProjectId::from_test_number(n).to_string()
}
