use std::sync::Arc;

use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use tokio::net::TcpStream;

use super::{
    DURATION_SECONDS_BUCKETS, FamilyInfo, Kind, Limits, Registry, RegistryError, bind,
    parse_address, respond, serve_with,
};

const OUTCOME: &[&str] = &["outcome"];

fn sample() -> (Registry, super::Counter, super::Histogram) {
    let mut registry = Registry::new();
    let ok = registry.counter("x_calls_total", "Calls.", OUTCOME, &["ok"]);
    let _failed = registry.counter("x_calls_total", "Calls.", OUTCOME, &["failed"]);
    let wait = registry.histogram("x_wait_seconds", "Wait.", &[0.1, 1.0], &[], &[]);
    (registry, ok, wait)
}

#[test]
fn series_exist_at_zero_and_count() {
    let (registry, ok, wait) = sample();
    let text = registry.encode();
    assert!(text.contains("x_calls_total{outcome=\"ok\"} 0\n"));
    assert!(text.contains("x_calls_total{outcome=\"failed\"} 0\n"));
    assert!(text.contains("x_wait_seconds_bucket{le=\"+Inf\"} 0\n"));
    ok.inc();
    ok.inc_by(2);
    wait.observe(0.5);
    wait.observe(-3.0);
    let text = registry.encode();
    assert!(text.contains("x_calls_total{outcome=\"ok\"} 3\n"));
    assert!(
        text.contains("x_wait_seconds_bucket{le=\"0.1\"} 1\n"),
        "{text}"
    );
    assert!(
        text.contains("x_wait_seconds_bucket{le=\"1\"} 2\n"),
        "{text}"
    );
    assert!(text.contains("x_wait_seconds_bucket{le=\"+Inf\"} 2\n"));
    assert!(text.contains("x_wait_seconds_sum 0.5\n"));
    assert!(text.contains("x_wait_seconds_count 2\n"));
    assert!(text.contains("# TYPE x_calls_total counter\n"));
    assert!(text.contains("# TYPE x_wait_seconds histogram\n"));
    assert_eq!(
        text.matches("# TYPE x_calls_total").count(),
        1,
        "one family per name"
    );
}

#[test]
fn families_list_names_types_and_labels() {
    let (registry, _, _) = sample();
    assert_eq!(
        registry.families(),
        vec![
            FamilyInfo {
                name: "x_calls_total",
                kind: Kind::Counter,
                label_names: OUTCOME
            },
            FamilyInfo {
                name: "x_wait_seconds",
                kind: Kind::Histogram,
                label_names: &[]
            },
        ]
    );
    assert_eq!(registry.validate(), Ok(()));
}

#[test]
fn validate_refuses_identity_labels_and_bad_shapes() {
    let mut registry = Registry::new();
    let _c = registry.counter("y_total", "Y.", &["project"], &["p"]);
    assert_eq!(
        registry.validate(),
        Err(RegistryError::ForbiddenLabel("project"))
    );

    let mut registry = Registry::new();
    let _c = registry.counter("y", "Y.", &[], &[]);
    assert_eq!(registry.validate(), Err(RegistryError::CounterSuffix("y")));

    let mut registry = Registry::new();
    let _c = registry.counter("y_total", "Y.", &["a"], &[]);
    assert_eq!(
        registry.validate(),
        Err(RegistryError::LabelCount("y_total"))
    );

    let mut registry = Registry::new();
    let _c = registry.counter("y_total", "Y.", &["a"], &["1"]);
    let _d = registry.counter("y_total", "Y.", &["a"], &["1"]);
    assert_eq!(
        registry.validate(),
        Err(RegistryError::DuplicateSeries("y_total"))
    );

    let mut registry = Registry::new();
    let _c = registry.counter("y_total", "Y.", &["a"], &["1"]);
    let _d = registry.counter("y_total", "Y.", &["b"], &["1"]);
    assert_eq!(registry.validate(), Err(RegistryError::Conflict("y_total")));

    let mut registry = Registry::new();
    let _h = registry.histogram("z_seconds", "Z.", DURATION_SECONDS_BUCKETS, &["le"], &["1"]);
    assert_eq!(
        registry.validate(),
        Err(RegistryError::ForbiddenLabel("le"))
    );

    let mut registry = Registry::new();
    let _c = registry.counter("bad-name_total", "Y.", &[], &[]);
    assert_eq!(
        registry.validate(),
        Err(RegistryError::InvalidName("bad-name_total"))
    );
}

#[test]
fn label_values_and_help_are_escaped() {
    let mut registry = Registry::new();
    let _c = registry.counter("e_total", "Line one\nline \\ two.", &["v"], &["a\"b\\c\nd"]);
    let text = registry.encode();
    assert!(text.contains("# HELP e_total Line one\\nline \\\\ two.\n"));
    assert!(text.contains("e_total{v=\"a\\\"b\\\\c\\nd\"} 0\n"));
}

#[test]
fn respond_serves_get_metrics_only() {
    let (registry, _, _) = sample();
    let ok = respond(b"GET /metrics HTTP/1.1\r\nHost: x\r\n\r\n", &registry);
    assert!(ok.starts_with("HTTP/1.1 200 OK\r\n"));
    assert!(ok.contains("Content-Type: text/plain; version=0.0.4"));
    assert!(ok.ends_with(&registry.encode()));
    assert!(respond(b"GET /metrics?x=1 HTTP/1.1\r\n\r\n", &registry).starts_with("HTTP/1.1 200"));
    assert!(respond(b"POST /metrics HTTP/1.1\r\n\r\n", &registry).starts_with("HTTP/1.1 405"));
    assert!(respond(b"GET / HTTP/1.1\r\n\r\n", &registry).starts_with("HTTP/1.1 404"));
    assert!(respond(b"GET /metrics HTTP/1.1\r\nHost: x", &registry).starts_with("HTTP/1.1 400"));
    assert!(respond(b"GARBAGE\r\n\r\n", &registry).starts_with("HTTP/1.1 400"));
}

#[tokio::test]
async fn listener_answers_a_scrape_and_refuses_an_oversized_head() {
    let (registry, ok, _) = sample();
    ok.inc();
    let listener = bind("127.0.0.1:0").await.expect("bind");
    let address = listener.local_addr().expect("address");
    let limits = Limits {
        max_request_bytes: 256,
        ..Limits::default()
    };
    let server = tokio::spawn(serve_with(listener, Arc::new(registry), limits));

    let mut stream = TcpStream::connect(address).await.expect("connect");
    stream
        .write_all(b"GET /metrics HTTP/1.1\r\nHost: t\r\n\r\n")
        .await
        .expect("write");
    let mut body = String::new();
    stream.read_to_string(&mut body).await.expect("read");
    assert!(body.starts_with("HTTP/1.1 200 OK"), "{body}");
    assert!(body.contains("x_calls_total{outcome=\"ok\"} 1\n"));

    let mut stream = TcpStream::connect(address).await.expect("connect");
    let mut oversized = b"GET /metrics HTTP/1.1\r\nX-Pad: ".to_vec();
    oversized.extend(std::iter::repeat_n(b'a', 512));
    let _ = stream.write_all(&oversized).await;
    let mut answer = String::new();
    let _ = stream.read_to_string(&mut answer).await;
    assert!(
        answer.is_empty() || answer.starts_with("HTTP/1.1 400"),
        "{answer}"
    );
    server.abort();
}

#[tokio::test]
async fn bind_refuses_a_name_that_is_not_an_address() {
    let error = bind("localhost:9100").await.expect_err("not an ip literal");
    assert_eq!(error.kind(), std::io::ErrorKind::InvalidInput);
}

#[test]
fn parse_address_takes_ip_literals_only() {
    assert_eq!(parse_address("10.1.2.3:9464").map(|a| a.port()), Some(9464));
    assert_eq!(
        parse_address("[fd00::1]:9464").map(|a| a.is_ipv6()),
        Some(true)
    );
    assert_eq!(
        parse_address("fd00::1:9464").map(|a| (a.is_ipv6(), a.port())),
        Some((true, 9464))
    );
    assert_eq!(
        parse_address(" 0.0.0.0:9464 ").map(|a| a.port()),
        Some(9464)
    );
    assert_eq!(parse_address("worker:9464"), None);
    assert_eq!(parse_address("10.1.2.3"), None);
    assert_eq!(parse_address(""), None);
}

#[test]
fn gauges_go_up_and_down_and_read_at_scrape() {
    let mut registry = Registry::new();
    let in_flight = registry.gauge("x_in_flight", "In flight.", &[], &[]);
    let figure = Arc::new(std::sync::atomic::AtomicU64::new(7));
    let read = Arc::clone(&figure);
    registry.gauge_fn(
        "x_limit_bytes",
        "A figure read at scrape.",
        &[],
        &[],
        Arc::new(move || {
            let value = read.load(std::sync::atomic::Ordering::Relaxed);
            (value != 0).then(|| f64::from(u32::try_from(value).unwrap_or(u32::MAX)))
        }),
    );
    registry.counter_fn(
        "x_kills_total",
        "A count kept elsewhere.",
        &[],
        &[],
        Arc::new(|| None),
    );
    registry
        .validate()
        .unwrap_or_else(|error| panic!("{error}"));
    assert!(registry.encode().contains("x_in_flight 0\n"));
    in_flight.inc();
    in_flight.inc();
    in_flight.dec();
    let text = registry.encode();
    assert!(
        text.contains("# TYPE x_in_flight gauge\nx_in_flight 1\n"),
        "{text}"
    );
    assert!(text.contains("x_limit_bytes 7\n"), "{text}");
    // An unknown figure keeps its family and writes no sample.
    assert!(text.contains("# TYPE x_kills_total counter\n"), "{text}");
    assert!(!text.contains("\nx_kills_total "), "{text}");
    figure.store(0, std::sync::atomic::Ordering::Relaxed);
    assert!(!registry.encode().contains("\nx_limit_bytes "));
    assert_eq!(
        registry
            .families()
            .iter()
            .map(|family| family.kind)
            .collect::<Vec<_>>(),
        [Kind::Gauge, Kind::Gauge, Kind::Counter]
    );
}
