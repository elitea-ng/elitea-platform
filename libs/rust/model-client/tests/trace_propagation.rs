//! A model call carries the caller's W3C trace context (ADR-0058 section 11,
//! E8.3): the model endpoint (the `elitea-model-rpc` test server, which hands
//! the call's `traceparent` metadata to the HTTP handler as elitea-main's
//! platform listener does) receives a `traceparent` in the run span's trace,
//! whose parent is the call's client span, itself a child of the
//! `engine.model.request` span, itself a child of the run span. With trace
//! export off the call carries no trace metadata.

use axum::Router;
use axum::extract::{Request, State};
use axum::http::HeaderMap;
use axum::response::{IntoResponse, Response};
use elitea_engine_core::stream::StopSignal;
use elitea_model_client::transport::Backoff;
use elitea_model_client::{
    ChatClient, ChatMessage, ChatRequest, EmbeddingClient, EmbeddingOptions, ModelSettings,
    Timeouts, Transport, TransportSettings,
};
use elitea_model_rpc::testing::with_model_service;
use opentelemetry::trace::{SpanId, SpanKind, TraceContextExt as _, TraceId, TracerProvider as _};
use opentelemetry_sdk::trace::{InMemorySpanExporter, SdkTracerProvider, SpanData};
use serde_json::json;
use std::sync::{Arc, Mutex};
use std::time::Duration;
use tokio::net::TcpListener;
use tracing::Instrument as _;
use tracing_opentelemetry::OpenTelemetrySpanExt as _;
use tracing_subscriber::layer::SubscriberExt as _;

/// The request headers the model endpoint saw, in order.
type Seen = Arc<Mutex<Vec<HeaderMap>>>;

async fn handle(State(seen): State<Seen>, request: Request) -> Response {
    let path = request.uri().path().to_owned();
    seen.lock().unwrap().push(request.headers().clone());
    if path.ends_with("/embeddings") {
        axum::Json(json!({
            "object": "list",
            "data": [{"object": "embedding", "index": 0, "embedding": [1.0, 0.0]}],
            "model": "emb-model",
            "usage": {"prompt_tokens": 1, "total_tokens": 1}
        }))
        .into_response()
    } else {
        axum::Json(json!({
            "id": "c1",
            "object": "chat.completion",
            "model": "gpt-4o",
            "choices": [{"index": 0, "message": {"role": "assistant", "content": "hello"}, "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}
        }))
        .into_response()
    }
}

/// A model endpoint on loopback; returns what it saw and its `/llm/v1` base.
async fn endpoint() -> (Seen, String) {
    let seen = Seen::default();
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let app = with_model_service(
        Router::new().fallback(handle).with_state(Arc::clone(&seen)),
        "/llm/v1",
    );
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (seen, format!("http://{address}/llm/v1"))
}

fn settings(base: &str) -> ModelSettings {
    ModelSettings::from_llm_settings(&json!({
        "api_base": base,
        "api_key": "sk-trace-test-key",
        "organization": "42",
        "execution_id": "trace-test-run",
        "model_name": "gpt-4o",
        "streaming": false,
    }))
    .unwrap()
}

fn transport() -> Transport {
    Transport::new(&TransportSettings {
        ca_file: None,
        timeouts: Timeouts {
            connect: Duration::from_secs(2),
            request: Duration::from_secs(10),
            stream_idle: Duration::from_secs(5),
            stream_total: Duration::from_secs(10),
        },
        backoff: Backoff {
            initial: Duration::from_millis(5),
            max: Duration::from_millis(20),
            max_retry_after: Duration::from_secs(1),
        },
        ..TransportSettings::default()
    })
    .unwrap()
}

/// The `traceparent` the endpoint saw: (trace id, parent span id).
fn traceparent(headers: &HeaderMap) -> Option<(TraceId, SpanId)> {
    let value = headers.get("traceparent")?.to_str().ok()?;
    let mut fields = value.split('-');
    assert_eq!(fields.next(), Some("00"), "{value}");
    let trace = TraceId::from_hex(fields.next()?).ok()?;
    let span = SpanId::from_hex(fields.next()?).ok()?;
    Some((trace, span))
}

/// The finished spans, once one of each wanted name has ended (the client
/// span ends when its response body is done). Bounded by count, not time.
async fn finished(exporter: &InMemorySpanExporter, names: &[&str]) -> Vec<SpanData> {
    for _ in 0..500 {
        let spans = exporter.get_finished_spans().unwrap();
        if names
            .iter()
            .all(|name| spans.iter().any(|span| span.name == *name))
            && spans.iter().any(|span| span.span_kind == SpanKind::Client)
        {
            return spans;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    panic!(
        "spans never finished: {:?}",
        exporter
            .get_finished_spans()
            .unwrap()
            .iter()
            .map(|span| span.name.to_string())
            .collect::<Vec<_>>()
    );
}

/// Run `call` under a run span with an in-memory OpenTelemetry layer, and
/// assert the chain run -> engine.model.request -> client span -> the
/// endpoint's traceparent.
async fn assert_chain<F>(seen: &Seen, call: F)
where
    F: std::future::Future<Output = ()>,
{
    let exporter = InMemorySpanExporter::default();
    let provider = SdkTracerProvider::builder()
        .with_simple_exporter(exporter.clone())
        .build();
    let subscriber = tracing_subscriber::registry()
        .with(tracing_opentelemetry::layer().with_tracer(provider.tracer("trace-propagation")));
    let _default = tracing::subscriber::set_default(subscriber);

    let run = tracing::info_span!("agent.run");
    let run_context = run.context().span().span_context().clone();
    assert!(
        run_context.is_valid(),
        "the run span has no OpenTelemetry context"
    );
    call.instrument(run.clone()).await;
    drop(run);

    let spans = finished(&exporter, &["agent.run", "engine.model.request"]).await;
    let headers = seen.lock().unwrap().clone();
    assert_eq!(headers.len(), 1, "one model call");
    let (trace, parent) = traceparent(&headers[0]).expect("the endpoint received a traceparent");
    assert!(
        headers[0].get("baggage").is_none(),
        "no baggage crosses the hop"
    );

    assert_eq!(
        trace,
        run_context.trace_id(),
        "the call is in the run span's trace"
    );
    let client = spans
        .iter()
        .find(|span| span.span_context.span_id() == parent)
        .expect("the traceparent names an exported span");
    assert_eq!(
        client.span_kind,
        SpanKind::Client,
        "the parent is the call's client span"
    );
    let request = spans
        .iter()
        .find(|span| span.name == "engine.model.request")
        .unwrap();
    assert_eq!(
        client.parent_span_id,
        request.span_context.span_id(),
        "the client span is a child of the model-request span"
    );
    assert_eq!(
        request.parent_span_id,
        run_context.span_id(),
        "the model-request span is a child of the run span"
    );
    assert_eq!(request.span_context.trace_id(), run_context.trace_id());
}

#[tokio::test]
async fn a_chat_call_carries_the_run_spans_trace() {
    let (seen, base) = endpoint().await;
    let client = ChatClient::new(transport(), settings(&base));
    assert_chain(&seen, async {
        client
            .complete(
                &ChatRequest::new(vec![ChatMessage::User("hi".to_owned())]),
                &StopSignal::default(),
            )
            .await
            .unwrap();
    })
    .await;
}

/// Embedding batches run as spawned tasks: they stay under the caller's span.
#[tokio::test]
async fn an_embedding_call_carries_the_run_spans_trace() {
    let (seen, base) = endpoint().await;
    let client = EmbeddingClient::new(
        transport(),
        settings(&base),
        "emb-model",
        EmbeddingOptions::default(),
    );
    assert_chain(&seen, async {
        client
            .embed_query("t1", &StopSignal::default())
            .await
            .unwrap();
    })
    .await;
}

/// No OpenTelemetry layer (export off: `OTEL_SDK_DISABLED` or no endpoint):
/// no span has a valid context, and the call carries no trace metadata.
#[tokio::test]
async fn with_export_off_the_call_carries_no_traceparent() {
    let (seen, base) = endpoint().await;
    let _default = tracing::subscriber::set_default(tracing_subscriber::registry());
    let run = tracing::info_span!("agent.run");
    let client = ChatClient::new(transport(), settings(&base));
    client
        .complete(
            &ChatRequest::new(vec![ChatMessage::User("hi".to_owned())]),
            &StopSignal::default(),
        )
        .instrument(run)
        .await
        .unwrap();
    let headers = seen.lock().unwrap().clone();
    assert_eq!(headers.len(), 1);
    assert!(headers[0].get("traceparent").is_none());
    assert!(headers[0].get("tracestate").is_none());
    assert!(headers[0].get("baggage").is_none());
}
