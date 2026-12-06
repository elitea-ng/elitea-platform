//! The client layer: a span per call, its context written on the request.

use crate::body::{TracedBody, record_status};
use opentelemetry::trace::TraceContextExt as _;
use std::future::Future;
use std::pin::Pin;
use std::task::{Context, Poll};
use tower::{Layer, Service};
use tracing::Span;
use tracing_opentelemetry::OpenTelemetrySpanExt as _;

/// The layer that wraps a gRPC channel in [`TraceClient`].
#[derive(Clone, Copy, Debug, Default)]
pub struct TraceClientLayer;

impl<S> Layer<S> for TraceClientLayer {
    type Service = TraceClient<S>;

    fn layer(&self, inner: S) -> Self::Service {
        TraceClient { inner }
    }
}

/// A gRPC channel whose every call is a client span, a child of the
/// caller's current span, with that span's W3C context on the request.
///
/// Build a generated client over it: `FooClient::new(TraceClient::new(channel))`.
#[derive(Clone, Debug)]
pub struct TraceClient<S> {
    inner: S,
}

impl<S> TraceClient<S> {
    /// Wrap `inner` (a `tonic::transport::Channel`, or any HTTP/2 service).
    #[must_use]
    pub fn new(inner: S) -> Self {
        Self { inner }
    }

    /// The wrapped service.
    #[must_use]
    pub fn get_ref(&self) -> &S {
        &self.inner
    }
}

type BoxFuture<T, E> = Pin<Box<dyn Future<Output = Result<T, E>> + Send>>;

impl<S, B, RB> Service<http::Request<B>> for TraceClient<S>
where
    S: Service<http::Request<B>, Response = http::Response<RB>>,
    S::Future: Send + 'static,
    S::Error: 'static,
    RB: Send + 'static,
{
    type Response = http::Response<TracedBody<RB>>;
    type Error = S::Error;
    type Future = BoxFuture<Self::Response, Self::Error>;

    fn poll_ready(&mut self, cx: &mut Context<'_>) -> Poll<Result<(), Self::Error>> {
        self.inner.poll_ready(cx)
    }

    fn call(&mut self, mut request: http::Request<B>) -> Self::Future {
        let headers = request.headers_mut();
        // Context a caller placed on the request is never forwarded: the
        // only trace context a hop carries is this layer's.
        headers.remove(crate::TRACEPARENT);
        headers.remove(crate::TRACESTATE);
        let path = request.uri().path();
        let Some(name) = crate::method_name(path)
            .filter(|_| !path.starts_with(crate::HEALTH_PREFIX))
            .map(str::to_owned)
        else {
            let future = self.inner.call(request);
            return Box::pin(async move { future.await.map(|r| r.map(TracedBody::untraced)) });
        };
        let span = tracing::info_span!(
            target: crate::TARGET,
            "grpc.client",
            otel.name = %name,
            otel.kind = "client",
            rpc.method = %name,
            rpc.response.status_code = tracing::field::Empty,
            otel.status_code = tracing::field::Empty,
        );
        // The client span's context; when the span is not exported (no
        // OpenTelemetry layer, or filtered out), the caller's own, so a hop
        // that does not export still passes a trace on.
        let mut context = span.context();
        if !context.span().span_context().is_valid() {
            context = Span::current().context();
        }
        crate::inject(context.span().span_context(), request.headers_mut());
        let future = {
            let _entered = span.enter();
            self.inner.call(request)
        };
        Box::pin(async move {
            match future.await {
                Ok(response) => {
                    let ended = record_status(&span, response.headers(), false);
                    let keep = (!ended).then_some(span);
                    Ok(response.map(|body| TracedBody::new(body, keep, false)))
                }
                // A transport error (refused connection, TLS failure, reset,
                // timeout) carries no gRPC status: the span is an error and
                // names no code rather than guess one.
                Err(error) => {
                    span.record("otel.status_code", "error");
                    Err(error)
                }
            }
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::convert::Infallible;
    use std::sync::{Arc, Mutex};

    type Headers = Arc<Mutex<Vec<http::HeaderMap>>>;

    /// A service that records the headers of each request.
    #[derive(Clone, Default)]
    struct Recorder(Headers);

    impl Service<http::Request<()>> for Recorder {
        type Response = http::Response<()>;
        type Error = Infallible;
        type Future = std::future::Ready<Result<Self::Response, Infallible>>;

        fn poll_ready(&mut self, _: &mut Context<'_>) -> Poll<Result<(), Infallible>> {
            Poll::Ready(Ok(()))
        }

        fn call(&mut self, request: http::Request<()>) -> Self::Future {
            self.0.lock().unwrap().push(request.headers().clone());
            std::future::ready(Ok(http::Response::new(())))
        }
    }

    fn call(path: &str, headers: &[(&'static str, &'static str)]) -> http::HeaderMap {
        let recorder = Recorder::default();
        let mut client = TraceClientLayer.layer(recorder.clone());
        let mut request = http::Request::builder().uri(path);
        for (name, value) in headers {
            request = request.header(*name, *value);
        }
        let future = client.call(request.body(()).unwrap());
        let runtime = tokio::runtime::Builder::new_current_thread()
            .build()
            .unwrap();
        runtime.block_on(future).unwrap();
        recorder.0.lock().unwrap().pop().unwrap()
    }

    #[test]
    fn with_no_valid_span_context_the_layer_adds_no_metadata() {
        // No OpenTelemetry layer is installed in this test process, so no
        // span has a valid context.
        let headers = call("/pkg.Svc/Call", &[]);
        assert!(headers.get(crate::TRACEPARENT).is_none());
        assert!(headers.get(crate::TRACESTATE).is_none());
        assert!(headers.get("baggage").is_none());
    }

    #[test]
    fn trace_headers_the_caller_set_are_never_forwarded() {
        let headers = call(
            "/pkg.Svc/Call",
            &[
                (
                    "traceparent",
                    "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
                ),
                ("tracestate", "vendor=forged"),
            ],
        );
        assert!(headers.get(crate::TRACEPARENT).is_none());
        assert!(headers.get(crate::TRACESTATE).is_none());
    }
}
