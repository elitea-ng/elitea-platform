//! The vector service's log lines (ADR-0058 section 11, E8.11b): the
//! engines' operator stream through `elitea_engine_sidecar::telemetry::init`,
//! with no code of this service's own. One JSON object per event on stderr,
//! `trace_id` and `span_id` inside a span with a valid trace context and
//! neither outside one, `service` and `version` on every line.
//!
//! The capture runs in a child process (`elitea_faults::logtest`): `init`
//! installs a GLOBAL subscriber, and the environment turns span export on
//! (an endpoint nothing listens on), which is what gives a span a valid
//! context.

use elitea_faults::logtest;

const CHILD: &str = "ELITEA_VECTOR_LOG_FORMAT_CHILD";

fn is_lower_hex(value: &serde_json::Value, digits: usize) -> bool {
    value.as_str().is_some_and(|text| {
        text.len() == digits
            && text
                .bytes()
                .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
    })
}

#[test]
fn a_vector_line_is_json_with_trace_ids_inside_a_traced_span_and_none_outside() {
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
            .find(|line| line["msg"] == text)
            .unwrap_or_else(|| panic!("no line {text:?} in\n{}", output.stderr))
    };
    for line in &lines {
        assert_eq!(line["service"], "elitea-vector", "{line:?}");
        assert_eq!(line["version"], env!("CARGO_PKG_VERSION"), "{line:?}");
    }

    let outside = message("outside any span");
    assert!(outside.get("trace_id").is_none(), "{outside:?}");
    assert!(outside.get("span_id").is_none(), "{outside:?}");

    let inside = message("inside a span");
    assert!(is_lower_hex(&inside["trace_id"], 32), "{inside:?}");
    assert!(is_lower_hex(&inside["span_id"], 16), "{inside:?}");
    assert_eq!(inside["span"], "search");
}

#[tokio::test(flavor = "multi_thread")]
async fn log_lines_child() {
    if !logtest::is_child(CHILD) {
        return;
    }
    // As main does first (two rustls providers are linked).
    elitea_vector::install_crypto_provider();
    let telemetry =
        elitea_engine_sidecar::telemetry::init("elitea-vector", env!("CARGO_PKG_VERSION"));
    tracing::info!("outside any span");
    let span = tracing::info_span!("search", collections = 1_u64);
    {
        let _entered = span.enter();
        tracing::info!("inside a span");
    }
    drop(span);
    telemetry.shutdown().await;
    logtest::child_ran();
}
