//! The engine sidecar's OTLP/gRPC exporter against a collector on loopback
//! that requires a client certificate (ADR-0058 E8.6b3): a span arrives over
//! mutual TLS; a client certificate from another authority, or none, is
//! refused by the handshake and nothing arrives (no plaintext retry).

use std::borrow::Cow;
use std::sync::{Arc, Mutex};
use std::time::{Duration, SystemTime};

use elitea_engine_sidecar::otlp::{
    CERTIFICATE, CLIENT_CERTIFICATE, CLIENT_KEY, ENDPOINT, OtlpSettings, PROTOCOL,
    install_crypto_provider,
};
use opentelemetry::InstrumentationScope;
use opentelemetry::trace::{
    SpanContext, SpanId, SpanKind, Status, TraceFlags, TraceId, TraceState,
};
use opentelemetry_proto::tonic::collector::trace::v1::trace_service_server::{
    TraceService, TraceServiceServer,
};
use opentelemetry_proto::tonic::collector::trace::v1::{
    ExportTraceServiceRequest, ExportTraceServiceResponse,
};
use opentelemetry_sdk::trace::{SpanData, SpanEvents, SpanExporter as _, SpanLinks};
use rcgen::{
    BasicConstraints, CertificateParams, CertifiedIssuer, ExtendedKeyUsagePurpose, IsCa, KeyPair,
    KeyUsagePurpose,
};
use tokio::sync::oneshot;
use tonic::transport::{Certificate, Identity, Server, ServerTlsConfig};

fn settings(pairs: &[(&str, &str)]) -> OtlpSettings {
    let owned: Vec<(String, String)> = pairs
        .iter()
        .map(|(name, value)| ((*name).to_owned(), (*value).to_owned()))
        .collect();
    OtlpSettings::from_lookup(|name| {
        owned
            .iter()
            .find(|(key, _)| key == name)
            .map(|(_, value)| value.clone())
    })
}

/// A throwaway CA, a collector certificate for `localhost` and two client
/// pairs: one under the CA, one under another authority.
struct Pki {
    ca: String,
    server: (String, String),
    client: (String, String),
    stranger: (String, String),
}

fn authority() -> CertifiedIssuer<'static, KeyPair> {
    let mut params = CertificateParams::new(Vec::<String>::new()).expect("ca params");
    params.is_ca = IsCa::Ca(BasicConstraints::Unconstrained);
    params.key_usages = vec![KeyUsagePurpose::KeyCertSign, KeyUsagePurpose::CrlSign];
    CertifiedIssuer::self_signed(params, KeyPair::generate().expect("ca key")).expect("ca")
}

fn leaf(
    issuer: &CertifiedIssuer<'_, KeyPair>,
    names: &[&str],
    usage: ExtendedKeyUsagePurpose,
) -> (String, String) {
    let key = KeyPair::generate().expect("leaf key");
    let mut params = CertificateParams::new(
        names
            .iter()
            .map(|name| (*name).to_owned())
            .collect::<Vec<_>>(),
    )
    .expect("leaf params");
    params.extended_key_usages = vec![usage];
    let certificate = params.signed_by(&key, issuer).expect("leaf certificate");
    (certificate.pem(), key.serialize_pem())
}

fn pki() -> Pki {
    let ca = authority();
    let other = authority();
    Pki {
        ca: ca.pem(),
        server: leaf(&ca, &["localhost"], ExtendedKeyUsagePurpose::ServerAuth),
        client: leaf(&ca, &[], ExtendedKeyUsagePurpose::ClientAuth),
        stranger: leaf(&other, &[], ExtendedKeyUsagePurpose::ClientAuth),
    }
}

/// What the collector received: the span names and the client certificates
/// the handshake presented.
#[derive(Default)]
struct Received {
    spans: Vec<String>,
    peer_certificates: usize,
}

struct Collector(Arc<Mutex<Received>>);

#[tonic::async_trait]
impl TraceService for Collector {
    async fn export(
        &self,
        request: tonic::Request<ExportTraceServiceRequest>,
    ) -> Result<tonic::Response<ExportTraceServiceResponse>, tonic::Status> {
        let mut received = self
            .0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        received.peer_certificates = request
            .peer_certs()
            .map_or(0, |certificates| certificates.len());
        for resource in &request.get_ref().resource_spans {
            for scope in &resource.scope_spans {
                received
                    .spans
                    .extend(scope.spans.iter().map(|span| span.name.clone()));
            }
        }
        Ok(tonic::Response::new(ExportTraceServiceResponse {
            partial_success: None,
        }))
    }
}

/// A collector on loopback that requires a client certificate under the CA.
/// It installs the process's rustls provider first, as the exporter does:
/// this test build links both ring and aws-lc-rs, so there is no implicit
/// default for the server's TLS.
async fn collector(pki: &Pki) -> (u16, Arc<Mutex<Received>>, oneshot::Sender<()>) {
    install_crypto_provider();
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("loopback listener");
    let port = listener.local_addr().expect("listener address").port();
    let received = Arc::new(Mutex::new(Received::default()));
    let tls = ServerTlsConfig::new()
        .identity(Identity::from_pem(&pki.server.0, &pki.server.1))
        .client_ca_root(Certificate::from_pem(&pki.ca));
    let router = Server::builder()
        .tls_config(tls)
        .expect("collector TLS")
        .add_service(TraceServiceServer::new(Collector(Arc::clone(&received))));
    let (stop, stopped) = oneshot::channel::<()>();
    tokio::spawn(async move {
        router
            .serve_with_incoming_shutdown(
                tokio_stream::wrappers::TcpListenerStream::new(listener),
                async {
                    let _ = stopped.await;
                },
            )
            .await
            .expect("collector");
    });
    (port, received, stop)
}

fn span(name: &'static str) -> SpanData {
    SpanData {
        span_context: SpanContext::new(
            TraceId::from_bytes([7; 16]),
            SpanId::from_bytes([3; 8]),
            TraceFlags::SAMPLED,
            false,
            TraceState::default(),
        ),
        parent_span_id: SpanId::INVALID,
        parent_span_is_remote: false,
        span_kind: SpanKind::Internal,
        name: Cow::Borrowed(name),
        start_time: SystemTime::now(),
        end_time: SystemTime::now(),
        attributes: Vec::new(),
        dropped_attributes_count: 0,
        events: SpanEvents::default(),
        links: SpanLinks::default(),
        status: Status::Unset,
        instrumentation_scope: InstrumentationScope::builder("elitea-worker-test").build(),
    }
}

/// Writes the PEM files the variables name.
fn files(directory: &tempfile::TempDir, pki: &Pki, client: &(String, String)) -> [String; 3] {
    let write = |name: &str, contents: &str| {
        let path = directory.path().join(name);
        std::fs::write(&path, contents).expect("pem file");
        path.to_string_lossy().into_owned()
    };
    [
        write("ca.crt", &pki.ca),
        write("tls.crt", &client.0),
        write("tls.key", &client.1),
    ]
}

#[tokio::test]
async fn spans_reach_the_collector_over_mutual_tls() {
    let pki = pki();
    let (port, received, _stop) = collector(&pki).await;
    let directory = tempfile::tempdir().expect("temp dir");
    let [ca, certificate, key] = files(&directory, &pki, &pki.client);
    let endpoint = format!("https://localhost:{port}");
    let exporter = elitea_engine_sidecar::otlp::grpc_exporter(&settings(&[
        (PROTOCOL, "grpc"),
        (ENDPOINT, &endpoint),
        (CERTIFICATE, &ca),
        (CLIENT_CERTIFICATE, &certificate),
        (CLIENT_KEY, &key),
    ]))
    .expect("grpc exporter");
    tokio::time::timeout(
        Duration::from_secs(20),
        exporter.export(vec![span("agent.delivery")]),
    )
    .await
    .expect("export within the deadline")
    .expect("the collector accepted the span");
    let received = received
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner);
    assert_eq!(received.spans, ["agent.delivery"]);
    assert!(
        received.peer_certificates > 0,
        "the worker presented its client certificate"
    );
}

#[tokio::test]
async fn a_client_certificate_from_another_authority_is_refused_and_nothing_is_received() {
    let pki = pki();
    let (port, received, _stop) = collector(&pki).await;
    let directory = tempfile::tempdir().expect("temp dir");
    let [ca, certificate, key] = files(&directory, &pki, &pki.stranger);
    let endpoint = format!("https://localhost:{port}");
    let exporter = elitea_engine_sidecar::otlp::grpc_exporter(&settings(&[
        (PROTOCOL, "grpc"),
        (ENDPOINT, &endpoint),
        (CERTIFICATE, &ca),
        (CLIENT_CERTIFICATE, &certificate),
        (CLIENT_KEY, &key),
    ]))
    .expect("grpc exporter");
    let outcome = tokio::time::timeout(
        Duration::from_secs(20),
        exporter.export(vec![span("refused")]),
    )
    .await
    .expect("export within the deadline");
    assert!(outcome.is_err(), "the handshake refuses a stranger");
    assert_eq!(
        received
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .spans,
        [] as [String; 0],
        "nothing reaches the collector"
    );
}

#[tokio::test]
async fn an_exporter_without_a_client_certificate_is_refused_and_nothing_is_received() {
    let pki = pki();
    let (port, received, _stop) = collector(&pki).await;
    let directory = tempfile::tempdir().expect("temp dir");
    let [ca, _, _] = files(&directory, &pki, &pki.client);
    let endpoint = format!("https://localhost:{port}");
    let exporter = elitea_engine_sidecar::otlp::grpc_exporter(&settings(&[
        (PROTOCOL, "grpc"),
        (ENDPOINT, &endpoint),
        (CERTIFICATE, &ca),
    ]))
    .expect("grpc exporter");
    let outcome = tokio::time::timeout(
        Duration::from_secs(20),
        exporter.export(vec![span("refused")]),
    )
    .await
    .expect("export within the deadline");
    assert!(
        outcome.is_err(),
        "the collector requires a client certificate"
    );
    assert_eq!(
        received
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .spans,
        [] as [String; 0],
        "nothing reaches the collector"
    );
}
