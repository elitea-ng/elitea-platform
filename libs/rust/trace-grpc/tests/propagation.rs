//! An internal gRPC call is one trace (ADR-0058 section 11, E8.6a2): a tonic
//! client with [`TraceClient`] calls a tonic server with
//! [`TraceServerLayer`] in this process, and the server span is the client
//! span's child in the client's trace.

use elitea_trace_grpc::{PeerTrust, TraceClient, TraceServerLayer};
use opentelemetry::trace::{SpanContext, SpanKind, TraceContextExt as _, TracerProvider as _};
use opentelemetry_sdk::trace::{InMemorySpanExporter, SdkTracerProvider, SpanData};
use std::convert::Infallible;
use std::future::Future;
use std::pin::Pin;
use std::sync::{Arc, Mutex};
use std::task::{Context, Poll};
use std::time::Duration;
use tokio::net::TcpListener;
use tokio_stream::wrappers::TcpListenerStream;
use tonic::transport::{Endpoint, Server};
use tracing::Instrument as _;
use tracing_opentelemetry::OpenTelemetrySpanExt as _;
use tracing_subscriber::layer::SubscriberExt as _;

const SERVICE: &str = "elitea.trace.test.Echo";
const METHOD: &str = "/elitea.trace.test.Echo/Call";
const METHODS: &[&str] = &[METHOD];

/// The span context the handler last ran under.
type Seen = Arc<Mutex<Option<SpanContext>>>;

/// The response future of [`Echo`].
type EchoFuture =
    Pin<Box<dyn Future<Output = Result<http::Response<tonic::body::Body>, Infallible>> + Send>>;

/// A unary `Call(Empty) -> Empty` service that records the span context its
/// handler runs under.
#[derive(Clone, Default)]
struct Echo {
    seen: Seen,
}

struct Call(Seen);

impl tonic::server::UnaryService<()> for Call {
    type Response = ();
    type Future = std::future::Ready<Result<tonic::Response<()>, tonic::Status>>;

    fn call(&mut self, _: tonic::Request<()>) -> Self::Future {
        let context = tracing::Span::current().context();
        *self.0.lock().unwrap() = Some(context.span().span_context().clone());
        std::future::ready(Ok(tonic::Response::new(())))
    }
}

impl tower::Service<http::Request<tonic::body::Body>> for Echo {
    type Response = http::Response<tonic::body::Body>;
    type Error = Infallible;
    type Future = EchoFuture;

    fn poll_ready(&mut self, _: &mut Context<'_>) -> Poll<Result<(), Infallible>> {
        Poll::Ready(Ok(()))
    }

    fn call(&mut self, request: http::Request<tonic::body::Body>) -> Self::Future {
        let seen = Arc::clone(&self.seen);
        Box::pin(async move {
            let mut grpc = tonic::server::Grpc::new(tonic_prost::ProstCodec::<(), ()>::default());
            Ok(grpc.unary(Call(seen), request).await)
        })
    }
}

impl tonic::server::NamedService for Echo {
    const NAME: &'static str = SERVICE;
}

struct Harness {
    exporter: InMemorySpanExporter,
    provider: SdkTracerProvider,
    echo: Echo,
    channel: tonic::transport::Channel,
}

/// Serve [`Echo`] with the server layer on loopback and connect to it. The
/// caller installs the tracing subscriber (this is a current-thread runtime,
/// so the server's tasks run under it too).
async fn harness(trust: PeerTrust) -> Harness {
    let exporter = InMemorySpanExporter::default();
    let provider = SdkTracerProvider::builder()
        .with_simple_exporter(exporter.clone())
        .build();
    let echo = Echo::default();
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let router = Server::builder()
        .layer(TraceServerLayer::new(METHODS, trust))
        .add_service(echo.clone());
    tokio::spawn(async move {
        let _ = router
            .serve_with_incoming(TcpListenerStream::new(listener))
            .await;
    });
    let channel = Endpoint::from_shared(format!("http://{address}"))
        .unwrap()
        .connect()
        .await
        .unwrap();
    Harness {
        exporter,
        provider,
        echo,
        channel,
    }
}

async fn call(channel: tonic::transport::Channel) -> Result<(), tonic::Status> {
    let mut grpc = tonic::client::Grpc::new(TraceClient::new(channel));
    grpc.ready()
        .await
        .map_err(|error| tonic::Status::unavailable(error.to_string()))?;
    grpc.unary(
        tonic::Request::new(()),
        http::uri::PathAndQuery::from_static(METHOD),
        tonic_prost::ProstCodec::<(), ()>::default(),
    )
    .await
    .map(|_| ())
}

/// The finished spans, waiting for the server span (it ends
/// when the response body has been sent).
async fn spans(exporter: &InMemorySpanExporter, kinds: &[SpanKind]) -> Vec<SpanData> {
    for _ in 0..200 {
        let finished = exporter.get_finished_spans().unwrap();
        if kinds
            .iter()
            .all(|kind| finished.iter().any(|span| span.span_kind == *kind))
        {
            return finished;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    exporter.get_finished_spans().unwrap()
}

fn one(spans: &[SpanData], kind: &SpanKind) -> SpanData {
    let found: Vec<&SpanData> = spans
        .iter()
        .filter(|span| span.span_kind == *kind)
        .collect();
    assert_eq!(found.len(), 1, "{kind:?} spans: {spans:?}");
    found[0].clone()
}

#[tokio::test]
async fn an_internal_call_is_one_trace_the_server_span_is_the_client_span_s_child() {
    let h = harness(elitea_trace_grpc::trust_socket_peer).await;
    let subscriber = tracing_subscriber::registry()
        .with(tracing_opentelemetry::layer().with_tracer(h.provider.tracer("test")));
    let _guard = tracing::subscriber::set_default(subscriber);

    let caller = tracing::info_span!("caller");
    call(h.channel.clone())
        .instrument(caller.clone())
        .await
        .unwrap();
    let caller_context = caller.context().span().span_context().clone();
    drop(caller);

    let finished = spans(&h.exporter, &[SpanKind::Client, SpanKind::Server]).await;
    let client = one(&finished, &SpanKind::Client);
    let server = one(&finished, &SpanKind::Server);
    assert_eq!(client.name, "elitea.trace.test.Echo/Call");
    assert_eq!(server.name, "elitea.trace.test.Echo/Call");
    assert_eq!(client.span_context.trace_id(), caller_context.trace_id());
    assert_eq!(client.parent_span_id, caller_context.span_id());
    assert_eq!(
        server.span_context.trace_id(),
        client.span_context.trace_id()
    );
    assert_eq!(server.parent_span_id, client.span_context.span_id());
    assert!(server.parent_span_is_remote);
    let seen = h
        .echo
        .seen
        .lock()
        .unwrap()
        .clone()
        .expect("the handler ran");
    assert_eq!(seen.span_id(), server.span_context.span_id());
    // Method and status code, and no other request-derived attribute (the
    // rest is tracing-opentelemetry's own call-site metadata).
    for span in [&client, &server] {
        let keys: Vec<&str> = span
            .attributes
            .iter()
            .map(|attribute| attribute.key.as_str())
            .collect();
        assert!(keys.contains(&"rpc.method"), "{keys:?}");
        assert!(keys.contains(&"rpc.response.status_code"), "{keys:?}");
        for key in keys {
            assert!(
                key == "rpc.method"
                    || key == "rpc.response.status_code"
                    || key.starts_with("code.")
                    || key.starts_with("thread.")
                    || key == "busy_ns"
                    || key == "idle_ns"
                    || key == "target"
                    || key == "level",
                "unexpected span attribute {key}"
            );
        }
    }
}

#[tokio::test]
async fn a_transport_failure_is_an_error_span_that_names_no_status_code() {
    let exporter = InMemorySpanExporter::default();
    let provider = SdkTracerProvider::builder()
        .with_simple_exporter(exporter.clone())
        .build();
    let subscriber = tracing_subscriber::registry()
        .with(tracing_opentelemetry::layer().with_tracer(provider.tracer("test")));
    let _guard = tracing::subscriber::set_default(subscriber);
    // A port nothing listens on: the connection is refused, no gRPC status.
    let address = {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        listener.local_addr().unwrap()
    };
    let channel = Endpoint::from_shared(format!("http://{address}"))
        .unwrap()
        .connect_lazy();
    assert!(call(channel).await.is_err());

    let finished = spans(&exporter, &[SpanKind::Client]).await;
    let client = one(&finished, &SpanKind::Client);
    assert!(
        matches!(client.status, opentelemetry::trace::Status::Error { .. }),
        "{:?}",
        client.status
    );
    assert!(
        !client
            .attributes
            .iter()
            .any(|attribute| attribute.key.as_str() == "rpc.response.status_code"),
        "a transport failure must not guess a status code: {:?}",
        client.attributes
    );
}

#[tokio::test]
async fn an_untrusted_peer_cannot_parent_the_server_span() {
    let h = harness(elitea_trace_grpc::trust_nobody).await;
    let subscriber = tracing_subscriber::registry()
        .with(tracing_opentelemetry::layer().with_tracer(h.provider.tracer("test")));
    let _guard = tracing::subscriber::set_default(subscriber);

    call(h.channel.clone())
        .instrument(tracing::info_span!("caller"))
        .await
        .unwrap();
    let finished = spans(&h.exporter, &[SpanKind::Client, SpanKind::Server]).await;
    let client = one(&finished, &SpanKind::Client);
    let server = one(&finished, &SpanKind::Server);
    assert_ne!(
        server.span_context.trace_id(),
        client.span_context.trace_id()
    );
}
