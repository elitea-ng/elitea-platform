//! The engine metrics endpoint (ADR-0058 E8.10): the listener serves
//! `GET /metrics` with the expected families, the engine RPC series move
//! with an OK and a failing call over the REAL Unix socket, and with the
//! address unset nothing is bound.
#![cfg(feature = "metrics")]

use std::collections::BTreeMap;
use std::net::SocketAddr;
use std::path::PathBuf;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::Duration;

use elitea_engine_core::errors::EngineError;
use elitea_engine_core::stream::Context;
use elitea_engine_sidecar::client::EngineClient;
use elitea_engine_sidecar::metrics::{self, EngineMetrics};
use elitea_engine_sidecar::{Engine, server};
use serde_json::{Map, Value, json};
use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use tokio::sync::oneshot;
use tonic::Code;

const GOLDEN: &str = include_str!("testdata/metrics-families.txt");

static NEXT: AtomicUsize = AtomicUsize::new(0);

#[derive(Clone)]
struct Echo;

impl Engine for Echo {
    fn runner_name(&self) -> &'static str {
        "echo"
    }

    fn serves(&self, tool: &str) -> bool {
        tool == "echo"
    }

    async fn run(
        &self,
        _tool: &str,
        arguments: Map<String, Value>,
        _context: &Context,
    ) -> Result<Value, EngineError> {
        tokio::task::yield_now().await;
        Ok(json!({"success": true, "arguments": arguments}))
    }
}

struct Sidecar {
    socket: PathBuf,
    stop: Option<oneshot::Sender<()>>,
}

impl Sidecar {
    fn start() -> Self {
        let socket = PathBuf::from(format!(
            "/tmp/esm-{}-{}/e.sock",
            std::process::id(),
            NEXT.fetch_add(1, Ordering::SeqCst)
        ));
        let listener = server::bind(&socket).expect("bind");
        let (stop, stopped) = oneshot::channel::<()>();
        tokio::spawn(server::serve(listener, Echo, async {
            let _ = stopped.await;
        }));
        Self {
            socket,
            stop: Some(stop),
        }
    }

    async fn client(&self) -> EngineClient {
        for _ in 0..200 {
            if let Ok(client) = EngineClient::connect(&self.socket).await {
                return client;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        panic!("cannot connect to {}", self.socket.display());
    }
}

impl Drop for Sidecar {
    fn drop(&mut self) {
        if let Some(stop) = self.stop.take() {
            let _ = stop.send(());
        }
        if let Some(dir) = self.socket.parent() {
            let _ = std::fs::remove_dir_all(dir);
        }
    }
}

async fn get(address: SocketAddr, path: &str) -> String {
    let mut stream = tokio::net::TcpStream::connect(address)
        .await
        .expect("connect");
    stream
        .write_all(format!("GET {path} HTTP/1.1\r\nhost: x\r\n\r\n").as_bytes())
        .await
        .expect("write");
    let mut response = String::new();
    tokio::time::timeout(
        Duration::from_secs(10),
        stream.read_to_string(&mut response),
    )
    .await
    .expect("answered")
    .expect("read");
    response
}

async fn scrape(address: SocketAddr) -> String {
    let response = get(address, "/metrics").await;
    assert!(response.starts_with("HTTP/1.1 200 OK\r\n"), "{response}");
    response.split_once("\r\n\r\n").expect("head").1.to_owned()
}

/// name -> type, from the golden file.
fn golden() -> BTreeMap<String, String> {
    GOLDEN
        .lines()
        .filter(|line| !line.trim().is_empty() && !line.starts_with('#'))
        .map(|line| {
            let (name, kind) = line.split_once(' ').expect("golden line");
            (name.to_owned(), kind.trim().to_owned())
        })
        .collect()
}

/// name -> type, from the TYPE lines of a text exposition body.
fn families(body: &str) -> BTreeMap<String, String> {
    body.lines()
        .filter_map(|line| line.strip_prefix("# TYPE "))
        .map(|rest| {
            let (name, kind) = rest.split_once(' ').expect("TYPE line");
            (name.to_owned(), kind.to_owned())
        })
        .collect()
}

#[tokio::test]
async fn a_scrape_lists_the_golden_families_and_moves_with_the_calls() {
    let (address, _task) = metrics::start(Some("127.0.0.1:0"), metrics::global())
        .await
        .expect("bind")
        .expect("a listener");
    let empty = scrape(address).await;
    assert_eq!(families(&empty), golden());
    assert!(
        empty.contains(
            "rpc_server_errors_total{rpc_method=\"elitea.engine.v1.EngineService/Invoke\",rpc_grpc_status_code=\"INTERNAL\"} 0\n"
        ),
        "{empty}"
    );

    let sidecar = Sidecar::start();
    let mut client = sidecar.client().await;
    // One OK call, one refused (no invocation id).
    let lines = client
        .invoke("m-1", "echo", &json!({"q": 1}))
        .await
        .expect("a run");
    assert!(
        lines
            .last()
            .is_some_and(|line| line.get("result").is_some())
    );
    let refused = client
        .invoke("", "echo", &json!({}))
        .await
        .expect_err("no invocation id");
    assert_eq!(refused.code(), Code::InvalidArgument);

    let want = [
        "rpc_server_requests_total{rpc_method=\"elitea.engine.v1.EngineService/Invoke\",rpc_grpc_status_code=\"OK\"} 1\n",
        "rpc_server_requests_total{rpc_method=\"elitea.engine.v1.EngineService/Invoke\",rpc_grpc_status_code=\"INVALID_ARGUMENT\"} 1\n",
        "rpc_server_duration_seconds_count{rpc_method=\"elitea.engine.v1.EngineService/Invoke\"} 2\n",
        "rpc_server_in_flight_requests 0\n",
    ];
    // A call's record ends when its response stream does.
    let mut body = String::new();
    for _ in 0..200 {
        body = scrape(address).await;
        if want.iter().all(|line| body.contains(line)) {
            break;
        }
        tokio::time::sleep(Duration::from_millis(25)).await;
    }
    for line in want {
        assert!(body.contains(line), "{line} missing from\n{body}");
    }
    assert_eq!(families(&body), golden());

    // The listener answers /metrics only.
    assert!(get(address, "/").await.starts_with("HTTP/1.1 404"));
}

#[tokio::test]
async fn with_the_address_unset_nothing_is_bound() {
    let metrics = EngineMetrics::with_cgroup(None);
    assert!(
        metrics::start(None, &metrics)
            .await
            .expect("no error")
            .is_none()
    );
    assert!(
        metrics::start(Some("  "), &metrics)
            .await
            .expect("no error")
            .is_none()
    );
    assert!(
        metrics::start(Some("not an address"), &metrics)
            .await
            .is_err()
    );
}

#[test]
fn no_series_names_a_project_repository_document_or_user() {
    const FORBIDDEN: &[&str] = &[
        "user",
        "project",
        "execution",
        "run",
        "tenant",
        "agent",
        "repository",
        "document",
        "model",
        "token",
        "host",
        "target",
    ];
    let metrics = EngineMetrics::with_cgroup(None);
    let registry = metrics.registry();
    registry.validate().expect("the registry is well formed");
    for family in registry.families() {
        for label in family.label_names {
            assert!(
                !FORBIDDEN
                    .iter()
                    .any(|forbidden| label == forbidden
                        || label.starts_with(&format!("{forbidden}_"))),
                "{} carries the label {label}",
                family.name
            );
        }
    }
}
