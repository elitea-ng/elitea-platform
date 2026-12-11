//! The sandbox supervisor's metrics endpoint (ADR-0058 E8.19): a scrape lists
//! the golden families after one profile request and one start failure, the
//! listener binds nothing without an address, and no series carries an
//! identity label.

use std::collections::BTreeMap;
use std::convert::Infallible;
use std::time::Duration;

use elitea_worker_rust::supervisor_metrics::{
    ProfileKind, RequestMetricsLayer, StartFailure, SupervisorMetrics, start,
};
use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use tokio::net::TcpStream;
use tower::{Layer as _, ServiceExt as _};

const GOLDEN: &str = include_str!("testdata/supervisor-metrics-families.txt");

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
        .write_all(b"GET /metrics HTTP/1.1\r\nHost: supervisor\r\n\r\n")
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

/// One call through the layer every profile server carries, answered by a
/// handler that returns `grpc_status` as tonic does for an error (a
/// trailers-only response), or a plain answer when `None`.
async fn drive_request(
    metrics: &'static SupervisorMetrics,
    profile: ProfileKind,
    grpc_status: Option<&'static str>,
) {
    let handler = tower::service_fn(move |_: http::Request<()>| async move {
        let mut response = http::Response::new(());
        if let Some(status) = grpc_status {
            response
                .headers_mut()
                .insert("grpc-status", http::HeaderValue::from_static(status));
        }
        Ok::<_, Infallible>(response)
    });
    let service = RequestMetricsLayer::with_metrics(profile, metrics).layer(handler);
    let request = http::Request::builder()
        .uri("/elitea.runtime.v1.SandboxSupervisorService/SubmitSandboxJob")
        .body(())
        .expect("request");
    service.oneshot(request).await.expect("answered");
}

#[tokio::test]
async fn a_scrape_lists_the_golden_families_and_counts_what_was_driven() {
    let metrics: &'static SupervisorMetrics = Box::leak(Box::new(SupervisorMetrics::new()));
    let (address, server) = start(Some("127.0.0.1:0"), metrics)
        .await
        .expect("bind")
        .expect("listener");

    // Every series exists before anything happened.
    let empty = scrape(address).await;
    assert_eq!(scraped(&empty), golden());
    assert!(empty.contains(
        "elitea_sandbox_supervisor_requests_total{profile=\"browser\",code=\"resource_exhausted\"} 0\n"
    ));
    assert!(empty.contains(
        "elitea_sandbox_supervisor_start_failures_total{profile=\"workspace\",reason=\"capacity\"} 0\n"
    ));
    assert!(
        empty.contains("elitea_sandbox_supervisor_active_sandboxes{profile=\"execution\"} 0\n")
    );
    assert!(empty.contains("elitea_sandbox_supervisor_queued_sandboxes{profile=\"browser\"} 0\n"));
    assert_ne!(metrics.start_time(), 0, "the start time is set at start");

    // One answered profile request, one refused, and one start failure.
    drive_request(metrics, ProfileKind::Execution, None).await;
    drive_request(metrics, ProfileKind::Execution, Some("8")).await;
    metrics.start_failed(ProfileKind::Execution, StartFailure::Capacity);
    let held = metrics.hold_active(ProfileKind::Execution);
    metrics.sandbox_started(ProfileKind::Execution, Duration::from_millis(300));

    let body = scrape(address).await;
    assert_eq!(scraped(&body), golden());
    assert!(
        body.contains(
            "elitea_sandbox_supervisor_requests_total{profile=\"execution\",code=\"ok\"} 1\n"
        ),
        "{body}"
    );
    assert!(body.contains(
        "elitea_sandbox_supervisor_requests_total{profile=\"execution\",code=\"resource_exhausted\"} 1\n"
    ));
    assert!(body.contains(
        "elitea_sandbox_supervisor_start_failures_total{profile=\"execution\",reason=\"capacity\"} 1\n"
    ));
    assert!(body.contains("elitea_sandbox_supervisor_active_sandboxes{profile=\"execution\"} 1\n"));
    assert!(body.contains(
        "elitea_sandbox_supervisor_start_duration_seconds_count{profile=\"execution\"} 1\n"
    ));

    // ADR-0058 E8.16f: two starts wait for a browser slot.
    let first = metrics.hold_queued(ProfileKind::Browser);
    let second = metrics.hold_queued(ProfileKind::Browser);
    let queued = scrape(address).await;
    assert!(queued.contains("elitea_sandbox_supervisor_queued_sandboxes{profile=\"browser\"} 2\n"));
    assert!(
        queued.contains("elitea_sandbox_supervisor_queued_sandboxes{profile=\"execution\"} 0\n")
    );
    drop(first);
    assert_eq!(metrics.queued(ProfileKind::Browser), 1);

    // The active count follows the sandbox; the queued count its wait.
    drop(held);
    drop(second);
    let body = scrape(address).await;
    assert!(body.contains("elitea_sandbox_supervisor_active_sandboxes{profile=\"execution\"} 0\n"));
    assert!(body.contains("elitea_sandbox_supervisor_queued_sandboxes{profile=\"browser\"} 0\n"));
    server.abort();
}

#[tokio::test]
async fn the_listener_is_off_without_an_address() {
    let metrics = SupervisorMetrics::new();
    assert!(start(None, &metrics).await.expect("no error").is_none());
    assert!(start(Some(""), &metrics).await.expect("no error").is_none());
    assert!(
        start(Some("   "), &metrics)
            .await
            .expect("no error")
            .is_none()
    );
    // A name is refused, never resolved and bound.
    assert!(start(Some("supervisor:9465"), &metrics).await.is_err());
}

#[test]
fn every_grpc_code_and_reason_maps_into_the_closed_sets() {
    for code in elitea_worker_rust::supervisor_metrics::GRPC_CODES {
        let label = elitea_worker_rust::supervisor_metrics::code_label(code);
        assert_ne!(label.len(), 0);
        assert!(
            label.bytes().all(|b| b.is_ascii_lowercase() || b == b'_'),
            "{label}"
        );
        assert!(StartFailure::ALL.contains(&StartFailure::from_code(code)));
    }
    assert_eq!(
        elitea_worker_rust::supervisor_metrics::code_label(tonic::Code::DeadlineExceeded),
        "deadline_exceeded"
    );
}

#[test]
fn no_series_carries_an_identity_label() {
    const FORBIDDEN: &[&str] = &[
        "user",
        "project",
        "execution",
        "run",
        "tenant",
        "agent",
        "session",
        "job",
    ];
    let metrics = SupervisorMetrics::new();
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
