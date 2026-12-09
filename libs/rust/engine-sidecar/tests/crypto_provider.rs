//! The process rustls provider (#3365): with the default features the
//! sidecar links both ring (the OTLP/gRPC exporter's TLS) and aws-lc-rs
//! (reqwest's `rustls` feature), the feature set of every engine binary, and
//! with two providers rustls has no process default. After
//! `telemetry::install_crypto_provider`, as the top of every engine's `main`
//! calls it, a default is installed and the OTLP/HTTP exporter starts.

use elitea_engine_sidecar::{otlp, telemetry};

#[tokio::test]
async fn the_http_span_exporter_starts_with_both_rustls_providers_linked() {
    telemetry::install_crypto_provider();
    assert!(
        rustls::crypto::CryptoProvider::get_default().is_some(),
        "a process provider is installed"
    );
    // A second call keeps the first provider and does not panic.
    telemetry::install_crypto_provider();

    let settings = otlp::OtlpSettings::from_lookup(|name| {
        (name == "OTEL_EXPORTER_OTLP_ENDPOINT").then(|| "http://127.0.0.1:9".to_owned())
    });
    let _exporter = otlp::span_exporter(&settings, telemetry::http_client)
        .unwrap_or_else(|error| panic!("the OTLP/HTTP span exporter did not start: {error}"));
}
