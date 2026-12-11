//! The worker's metrics endpoint (ADR-0058 E8.9): a scrape lists the golden
//! families, the listener binds nothing without an address, and no series
//! carries an identity label.

use std::collections::BTreeMap;
use std::time::Duration;

use elitea_worker_rust::metrics::{
    CommandRoute, OutcomeClass, SandboxFailure, ToolClass, WorkerMetrics, start,
};
use sqlx::postgres::{PgConnectOptions, PgPoolOptions};
use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use tokio::net::TcpStream;

const GOLDEN: &str = include_str!("testdata/metrics-families.txt");

/// name -> (type, label names), from the golden file.
fn golden() -> BTreeMap<String, (String, Vec<String>)> {
    GOLDEN
        .lines()
        .filter(|line| !line.trim().is_empty() && !line.starts_with('#'))
        .map(|line| {
            let fields = line.split_whitespace().collect::<Vec<_>>();
            assert_eq!(fields.len(), 3, "golden line {line:?}");
            let labels = if fields[2] == "-" {
                Vec::new()
            } else {
                fields[2].split(',').map(str::to_owned).collect()
            };
            (fields[0].to_owned(), (fields[1].to_owned(), labels))
        })
        .collect()
}

/// name -> (type, label names), from a text exposition body.
fn scraped(body: &str) -> BTreeMap<String, (String, Vec<String>)> {
    let mut families = BTreeMap::new();
    for line in body.lines() {
        if let Some(rest) = line.strip_prefix("# TYPE ") {
            let (name, kind) = rest.split_once(' ').expect("TYPE line");
            families.insert(name.to_owned(), (kind.to_owned(), Vec::new()));
        }
    }
    for line in body
        .lines()
        .filter(|line| !line.starts_with('#') && !line.is_empty())
    {
        let series = line.split_whitespace().next().expect("sample");
        let (metric, labels) = series.split_once('{').unwrap_or((series, ""));
        let family = families
            .keys()
            .find(|name| {
                metric == name.as_str()
                    || ["_bucket", "_sum", "_count"]
                        .iter()
                        .any(|suffix| metric.strip_suffix(suffix) == Some(name.as_str()))
            })
            .cloned()
            .unwrap_or_else(|| panic!("sample {metric} has no TYPE line"));
        let names = labels
            .trim_end_matches('}')
            .split(',')
            .filter(|pair| !pair.is_empty())
            .map(|pair| pair.split_once('=').expect("label pair").0.to_owned())
            .filter(|name| name != "le")
            .collect::<Vec<_>>();
        let entry = families.get_mut(&family).expect("family");
        if entry.1.is_empty() {
            entry.1 = names;
        } else {
            assert_eq!(
                entry.1, names,
                "{family}: every series has the same label names"
            );
        }
    }
    families
}

async fn scrape(address: std::net::SocketAddr) -> String {
    let mut stream = TcpStream::connect(address).await.expect("connect");
    stream
        .write_all(b"GET /metrics HTTP/1.1\r\nHost: worker\r\n\r\n")
        .await
        .expect("request");
    let mut response = String::new();
    tokio::time::timeout(
        Duration::from_secs(10),
        stream.read_to_string(&mut response),
    )
    .await
    .expect("answered")
    .expect("read");
    assert!(response.starts_with("HTTP/1.1 200 OK\r\n"), "{response}");
    response.split_once("\r\n\r\n").expect("head").1.to_owned()
}

#[tokio::test]
async fn a_scrape_lists_the_golden_families_and_counts_what_was_driven() {
    let metrics = WorkerMetrics::new();
    // The agentstate pool (ADR-0058 E8.23). A lazy pool opens no connection
    // until a query asks for one, so its gauges read zero.
    let pool = PgPoolOptions::new()
        .max_connections(3)
        .connect_lazy_with(PgConnectOptions::new().host("127.0.0.1").port(1));
    metrics.attach_agentstate_pool(&pool);
    let (address, server) = start(Some("127.0.0.1:0"), &metrics)
        .await
        .expect("bind")
        .expect("listener");

    // Every series exists before anything happened.
    let empty = scrape(address).await;
    assert_eq!(scraped(&empty), golden());
    assert!(empty.contains("elitea_worker_commands_claimed_total 0\n"));
    assert!(
        empty
            .contains("elitea_worker_tool_calls_total{tool_class=\"mcp\",outcome=\"timeout\"} 0\n")
    );
    assert!(empty.contains("db_pool_total_connections{pool=\"agentstate\"} 0\n"));
    // ADR-0058 E8.16e: every route's queue wait exists at zero.
    for route in CommandRoute::ALL {
        let series = format!(
            "elitea_worker_command_queue_wait_seconds_count{{route=\"{}\"}} 0\n",
            route.as_str()
        );
        assert!(empty.contains(&series), "{series}");
    }
    assert!(empty.contains("db_pool_idle_connections{pool=\"agentstate\"} 0\n"));

    // A fake claim, a run and a tool call, at the worker's choke-point API.
    metrics.command_claimed(CommandRoute::Index, Some(Duration::from_millis(40)));
    metrics.claim_failed();
    metrics.run_finished(OutcomeClass::Ok, Duration::from_secs(3));
    metrics.tool_call(ToolClass::Code, OutcomeClass::Failed);
    metrics.sandbox_started();
    metrics.sandbox_failed(SandboxFailure::Unavailable);

    let body = scrape(address).await;
    assert_eq!(scraped(&body), golden());
    assert!(body.contains("elitea_worker_commands_claimed_total 1\n"));
    assert!(body.contains("elitea_worker_command_claim_failures_total 1\n"));
    assert!(body.contains("elitea_worker_command_queue_wait_seconds_count{route=\"index\"} 1\n"));
    assert!(body.contains("elitea_worker_command_queue_wait_seconds_count{route=\"agent\"} 0\n"));
    assert!(body.contains("elitea_worker_run_duration_seconds_count{outcome=\"ok\"} 1\n"));
    assert!(
        body.contains("elitea_worker_tool_calls_total{tool_class=\"code\",outcome=\"failed\"} 1\n")
    );
    assert!(body.contains("elitea_worker_sandbox_starts_total 1\n"));
    assert!(body.contains("elitea_worker_sandbox_failures_total{reason=\"unavailable\"} 1\n"));
    server.abort();
}

#[tokio::test]
async fn the_listener_is_off_without_an_address() {
    let metrics = WorkerMetrics::new();
    assert!(start(None, &metrics).await.expect("no error").is_none());
    assert!(start(Some(""), &metrics).await.expect("no error").is_none());
    assert!(
        start(Some("   "), &metrics)
            .await
            .expect("no error")
            .is_none()
    );
    // A name is refused, never resolved and bound.
    assert!(start(Some("worker:9464"), &metrics).await.is_err());
}

#[test]
fn no_series_carries_an_identity_label() {
    const FORBIDDEN: &[&str] = &["user", "project", "execution", "run", "tenant", "agent"];
    let metrics = WorkerMetrics::new();
    let registry = metrics.registry();
    registry.validate().expect("the registry is well formed");
    for family in registry.families() {
        for label in family.label_names {
            assert!(
                !FORBIDDEN
                    .iter()
                    .any(|forbidden| label == forbidden
                        || label.starts_with(&format!("{forbidden}_"))),
                "{} carries the identity label {label}",
                family.name
            );
        }
    }
}

#[test]
fn no_pool_series_is_written_before_the_pool_is_attached() {
    let metrics = WorkerMetrics::new();
    let body = metrics.registry().encode();
    assert!(body.contains("# TYPE db_pool_total_connections gauge\n"));
    assert!(!body.contains("db_pool_total_connections{"));
    assert!(!body.contains("db_pool_idle_connections{"));
}
