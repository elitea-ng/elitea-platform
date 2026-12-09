//! The process rustls provider (#3365). The extractor links aws-lc-rs alone
//! (reqwest's, for the OTLP/HTTP exporter), and `main` installs it
//! explicitly first, so production keeps the provider it had and a future
//! build that links ring too cannot panic at its first TLS client. The
//! feature set with both providers linked is the sidecar's own test
//! (`libs/rust/engine-sidecar/tests/crypto_provider.rs`); this one starts
//! the exporter with the extractor's dependency graph.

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
