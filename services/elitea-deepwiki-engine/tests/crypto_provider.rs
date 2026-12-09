//! The process rustls provider (#3365). This engine links both rustls
//! providers (ring through the sidecar's OTLP/gRPC exporter, aws-lc-rs
//! through its other TLS clients), and with two rustls picks none: a TLS
//! client built before a provider is installed panics. `main` installs one
//! first, and this test binary, built with the engine's own dependency graph
//! (both providers), starts the OTLP/HTTP span exporter after the same call.

use elitea_engine_sidecar::{otlp, telemetry};

#[tokio::test]
async fn the_http_span_exporter_starts_after_the_mains_provider_install() {
    telemetry::install_crypto_provider();
    let settings = otlp::OtlpSettings::from_lookup(|name| {
        (name == "OTEL_EXPORTER_OTLP_ENDPOINT").then(|| "http://127.0.0.1:9".to_owned())
    });
    let _exporter = otlp::span_exporter(&settings, telemetry::http_client)
        .unwrap_or_else(|error| panic!("the OTLP/HTTP span exporter did not start: {error}"));
}

#[test]
fn main_installs_the_provider_before_anything_else() {
    let source = include_str!("../src/main.rs").replace("\r\n", "\n");
    let body = source
        .split_once("fn main() -> ExitCode {\n")
        .map(|(_, body)| body)
        .expect("fn main() -> ExitCode");
    let first = body
        .lines()
        .map(str::trim)
        .find(|line| !line.is_empty() && !line.starts_with("//"))
        .expect("a statement in main");
    assert_eq!(first, "telemetry::install_crypto_provider();");
}
