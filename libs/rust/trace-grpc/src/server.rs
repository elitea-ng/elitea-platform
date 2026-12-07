//! The server layer: a span per served call, parented by a trusted peer's
//! trace context.

use crate::body::{TracedBody, record_status};
use opentelemetry::trace::TraceContextExt as _;
use std::future::Future;
use std::pin::Pin;
use std::task::{Context, Poll};
use tower::{Layer, Service};
use tracing::Instrument as _;
use tracing_opentelemetry::OpenTelemetrySpanExt as _;

/// Whether a call's peer may parent the server span: given the request's
/// extensions (where tonic puts the connection's information), `true` for a
/// platform service.
///
/// A TCP listener with mutual TLS passes a function that reads tonic's
/// `TlsConnectInfo` and answers whether the handshake verified a client
/// certificate (`elitea-vector`'s `tls::verified_client_certificate`). A Unix
/// socket listener whose directory is the only way in passes
/// [`trust_socket_peer`].
pub type PeerTrust = fn(&http::Extensions) -> bool;

/// The trust of a Unix socket listener whose directory only the pod's own
/// containers can reach (the engine sidecar's socket): every peer is one of
/// the platform's processes, as a verified client certificate is on TCP.
#[must_use]
pub fn trust_socket_peer(_: &http::Extensions) -> bool {
    true
}

/// The trust of a listener no peer of which may parent a span.
#[must_use]
pub fn trust_nobody(_: &http::Extensions) -> bool {
    false
}

/// The layer of a gRPC server: [`TraceServer`] around its routes.
///
/// `tonic::transport::Server::builder().layer(TraceServerLayer::new(METHODS, trust))`.
#[derive(Clone, Copy, Debug)]
pub struct TraceServerLayer {
    methods: &'static [&'static str],
    trust: PeerTrust,
}

impl TraceServerLayer {
    /// A layer that opens a span for each call to one of `methods` (full
    /// paths, `/pkg.Service/Method`: the methods the server serves) and reads
    /// trace context from a peer `trust` accepts. A call to any other path,
    /// and every `grpc.health.v1` call, gets no span.
    #[must_use]
    pub const fn new(methods: &'static [&'static str], trust: PeerTrust) -> Self {
        Self { methods, trust }
    }
}

impl<S> Layer<S> for TraceServerLayer {
    type Service = TraceServer<S>;

    fn layer(&self, inner: S) -> Self::Service {
        TraceServer {
            inner,
            methods: self.methods,
            trust: self.trust,
        }
    }
}

/// A gRPC server whose every served call is a server span (see
/// [`TraceServerLayer`]).
#[derive(Clone, Debug)]
pub struct TraceServer<S> {
    inner: S,
    methods: &'static [&'static str],
    trust: PeerTrust,
}

type BoxFuture<T, E> = Pin<Box<dyn Future<Output = Result<T, E>> + Send>>;

impl<S, B, RB> Service<http::Request<B>> for TraceServer<S>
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
        let trusted = (self.trust)(request.extensions());
        if !trusted {
            // The handler must not be able to copy them on either.
            let headers = request.headers_mut();
            headers.remove(crate::TRACEPARENT);
            headers.remove(crate::TRACESTATE);
        }
        let path = request.uri().path();
        let served = if path.starts_with(crate::HEALTH_PREFIX) {
            None
        } else {
            self.methods.iter().copied().find(|method| *method == path)
        };
        let Some(name) = served.and_then(crate::method_name) else {
            let future = self.inner.call(request);
            return Box::pin(async move { future.await.map(|r| r.map(TracedBody::untraced)) });
        };
        let span = tracing::info_span!(
            target: crate::TARGET,
            "grpc.server",
            otel.name = name,
            otel.kind = "server",
            rpc.method = name,
            rpc.response.status_code = tracing::field::Empty,
            otel.status_code = tracing::field::Empty,
        );
        if trusted && let Some(parent) = crate::extract(request.headers()) {
            // A malformed traceparent never reaches here (extract answers
            // None); a refused parent leaves the span a root.
            let _ = span.set_parent(opentelemetry::Context::new().with_remote_span_context(parent));
        }
        let future = self.inner.call(request).instrument(span.clone());
        Box::pin(async move {
            match future.await {
                Ok(response) => {
                    let ended = record_status(&span, response.headers(), true);
                    let keep = (!ended).then_some(span);
                    Ok(response.map(|body| TracedBody::new(body, keep, true)))
                }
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

    const PARENT: &str = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01";
    const METHODS: &[&str] = &["/pkg.Svc/Call"];

    type Headers = Arc<Mutex<Vec<http::HeaderMap>>>;
    /// The response, and the headers the handler saw.
    type Served = (http::Response<TracedBody<()>>, http::HeaderMap);

    /// A handler that records the headers it saw and answers `status`.
    #[derive(Clone)]
    struct Handler {
        seen: Headers,
        status: &'static str,
    }

    impl Service<http::Request<()>> for Handler {
        type Response = http::Response<()>;
        type Error = Infallible;
        type Future = std::future::Ready<Result<Self::Response, Infallible>>;

        fn poll_ready(&mut self, _: &mut Context<'_>) -> Poll<Result<(), Infallible>> {
            Poll::Ready(Ok(()))
        }

        fn call(&mut self, request: http::Request<()>) -> Self::Future {
            self.seen.lock().unwrap().push(request.headers().clone());
            let response = http::Response::builder()
                .header("grpc-status", self.status)
                .body(())
                .unwrap();
            std::future::ready(Ok(response))
        }
    }

    fn serve(
        trust: PeerTrust,
        path: &str,
        headers: &[(&'static str, &str)],
        status: &'static str,
    ) -> Served {
        let seen = Arc::new(Mutex::new(Vec::new()));
        let mut server = TraceServerLayer::new(METHODS, trust).layer(Handler {
            seen: Arc::clone(&seen),
            status,
        });
        let mut request = http::Request::builder().uri(path);
        for (name, value) in headers {
            request = request.header(*name, *value);
        }
        let future = server.call(request.body(()).unwrap());
        let runtime = tokio::runtime::Builder::new_current_thread()
            .build()
            .unwrap();
        let response = runtime.block_on(future).unwrap();
        let seen = seen.lock().unwrap().pop().unwrap();
        (response, seen)
    }

    #[test]
    fn a_malformed_traceparent_never_fails_the_call() {
        for bad in [
            "garbage",
            "00-zz-zz-01",
            "",
            "00-4bf92f3577b34da6a3ce929d0e0e4736",
        ] {
            let (response, seen) = serve(
                trust_socket_peer,
                "/pkg.Svc/Call",
                &[("traceparent", bad), ("tracestate", "vendor=a")],
                "0",
            );
            assert_eq!(response.headers().get("grpc-status").unwrap(), "0");
            assert_eq!(seen.get("traceparent").unwrap(), bad);
        }
    }

    #[test]
    fn an_untrusted_peer_s_trace_headers_never_reach_the_handler() {
        let (_, seen) = serve(
            trust_nobody,
            "/pkg.Svc/Call",
            &[("traceparent", PARENT), ("tracestate", "vendor=forged")],
            "0",
        );
        assert!(seen.get("traceparent").is_none());
        assert!(seen.get("tracestate").is_none());
        // Also on a path the server does not trace.
        let (_, seen) = serve(
            trust_nobody,
            "/other.Svc/Call",
            &[("traceparent", PARENT)],
            "12",
        );
        assert!(seen.get("traceparent").is_none());
    }

    #[test]
    fn a_trusted_peer_s_trace_headers_reach_the_handler() {
        let (_, seen) = serve(
            trust_socket_peer,
            "/pkg.Svc/Call",
            &[("traceparent", PARENT)],
            "0",
        );
        assert_eq!(seen.get("traceparent").unwrap(), PARENT);
    }
}
