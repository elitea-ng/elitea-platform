//! The engines' log lines (ADR-0058 section 11, E8.11b): `telemetry::init`
//! writes the operator stream, one JSON object per event on stderr, with
//! `trace_id` and `span_id` inside a span with a valid trace context, neither
//! outside one, the process's `service` and `version` on every line, and the
//! shared secret patterns applied before a line is written.
//!
//! The capture runs in a child process (`elitea_faults::logtest`): `init`
//! installs a GLOBAL subscriber, and the environment turns span export on
//! (an endpoint nothing listens on), which is what gives a span a valid
//! context.

use elitea_engine_sidecar::telemetry;
use elitea_faults::logtest;

const CHILD: &str = "ELITEA_ENGINE_SIDECAR_LOG_FORMAT_CHILD";
const SERVICE: &str = "elitea-test-engine";
const VERSION: &str = "9.9.9-test";

/// A credential-shaped string one of the shared rules matches (a forge
/// token), built at run time.
fn planted_token() -> String {
    format!("ghp_{}", &"a1B2c3D4e5".repeat(4)[..36])
}

/// `line[key]`, failing with the key and the line when it is absent
/// (`serde_json::Map` indexing panics with no context).
fn field<'a>(
    line: &'a serde_json::Map<String, serde_json::Value>,
    key: &str,
) -> &'a serde_json::Value {
    line.get(key)
        .unwrap_or_else(|| panic!("no {key:?} field on the line {line:?}"))
}

/// Whether `line` has `key` equal to `value` (a line without it does not).
fn has(line: &serde_json::Map<String, serde_json::Value>, key: &str, value: &str) -> bool {
    line.get(key).is_some_and(|found| found == value)
}

fn is_lower_hex(value: &serde_json::Value, digits: usize) -> bool {
    value.as_str().is_some_and(|text| {
        text.len() == digits
            && text
                .bytes()
                .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
    })
}

#[test]
fn an_engine_line_is_json_with_trace_ids_inside_a_traced_span_and_none_outside() {
    let output = logtest::run_child_with(
        "log_lines_child",
        CHILD,
        &[
            ("RUST_LOG", "info"),
            ("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:9"),
            ("OTEL_SDK_DISABLED", "false"),
        ],
    );
    let lines = output.stderr_operator_lines();
    let message = |text: &str| {
        lines
            .iter()
            .find(|line| has(line, "msg", text))
            .unwrap_or_else(|| panic!("no line {text:?} in\n{}", output.stderr))
    };
    for line in &lines {
        assert_eq!(*field(line, "service"), SERVICE, "{line:?}");
        assert_eq!(*field(line, "version"), VERSION, "{line:?}");
    }

    let outside = message("outside any span");
    assert!(outside.get("trace_id").is_none(), "{outside:?}");
    assert!(outside.get("span_id").is_none(), "{outside:?}");
    assert!(outside.get("span").is_none(), "{outside:?}");
    assert_eq!(*field(outside, "count"), 1);

    let inside = message("inside a span");
    assert!(is_lower_hex(field(inside, "trace_id"), 32), "{inside:?}");
    assert!(is_lower_hex(field(inside, "span_id"), 16), "{inside:?}");
    assert_eq!(*field(inside, "span"), "work");
    assert_eq!(
        *field(inside, "repository_count"),
        2,
        "the span's fields follow"
    );
}

#[test]
fn a_planted_secret_never_reaches_an_engine_line() {
    let output = logtest::run_child_with(
        "log_lines_child",
        CHILD,
        &[("RUST_LOG", "info"), ("OTEL_SDK_DISABLED", "true")],
    );
    let token = planted_token();
    assert!(!output.stderr.contains(&token), "{}", output.stderr);
    let lines = output.stderr_operator_lines();
    let planted = lines
        .iter()
        .find(|line| has(line, "event", "planted"))
        .unwrap_or_else(|| panic!("no planted line in\n{}", output.stderr));
    assert_eq!(*field(planted, "msg"), "calling the forge with [REDACTED]");
    assert_eq!(*field(planted, "detail"), "token=[REDACTED]");
    // Export off: no valid context, so no ids even inside the span.
    assert!(planted.get("trace_id").is_none(), "{planted:?}");
}

#[test]
fn a_warn_line_keeps_its_info_span_and_trace_under_rust_log_warn() {
    let output = logtest::run_child_with(
        "log_lines_child",
        CHILD,
        &[
            ("RUST_LOG", "warn"),
            ("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:9"),
            ("OTEL_SDK_DISABLED", "false"),
        ],
    );
    let lines = output.stderr_operator_lines();
    assert!(
        lines.iter().all(|line| !has(line, "level", "INFO")),
        "RUST_LOG=warn still selects the events\n{}",
        output.stderr
    );
    let planted = lines
        .iter()
        .find(|line| has(line, "event", "planted"))
        .unwrap_or_else(|| panic!("no planted line in\n{}", output.stderr));
    assert_eq!(*field(planted, "span"), "work", "{planted:?}");
    assert_eq!(*field(planted, "repository_count"), 2, "{planted:?}");
    assert!(is_lower_hex(field(planted, "trace_id"), 32), "{planted:?}");
    assert!(is_lower_hex(field(planted, "span_id"), 16), "{planted:?}");
}

#[tokio::test(flavor = "multi_thread")]
async fn log_lines_child() {
    if !logtest::is_child(CHILD) {
        return;
    }
    // As every engine's main does first: the default features link both
    // rustls providers, and the OTLP/HTTP client needs one.
    telemetry::install_crypto_provider();
    let installed = telemetry::init(SERVICE, VERSION);
    tracing::info!(count = 1_u64, "outside any span");
    let span = tracing::info_span!("work", repository_count = 2_u64);
    {
        let _entered = span.enter();
        tracing::info!("inside a span");
        let token = planted_token();
        tracing::warn!(
            event = "planted",
            detail = %format!("token={token}"),
            "calling the forge with {token}"
        );
    }
    drop(span);
    installed.shutdown().await;
    logtest::child_ran();
}
