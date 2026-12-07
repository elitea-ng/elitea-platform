//! The server series of a tonic gRPC server (ADR-0058 §11, E8.10): the same
//! family names as the Go servers' (`libs/go/observability/servermetrics`),
//! so one dashboard reads every gRPC server of the platform.
//!
//! - `rpc_server_requests_total{rpc_method,rpc_grpc_status_code}`: calls
//!   that finished, by method and status code name (`INVALID_ARGUMENT`);
//! - `rpc_server_errors_total{rpc_method,rpc_grpc_status_code}`: calls that
//!   finished with a server-side code ([`SERVER_ERROR_CODES`]);
//! - `rpc_server_duration_seconds{rpc_method}`: call duration, from the
//!   request to the end of the response body (a stream's last message);
//! - `rpc_server_in_flight_requests`: calls being served now.
//!
//! The methods are the server's own fixed list ([`ServerMetrics::new`]); a
//! call to any other path (a probe of the health service, a name a peer
//! made up) is served and not recorded, so no peer can add a label value.
//! Every series exists at zero from the first scrape.
//!
//! [`ServerMetricsLayer`] goes on `tonic::transport::Server::builder()`
//! with `.layer(..)`, beside the trace layer: it works on `http` requests,
//! so any transport (TCP with mutual TLS, a Unix socket) takes it.

use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll};
use std::time::Instant;

use http_body::{Body, Frame, SizeHint};
use tower::{Layer, Service};

use crate::{Counter, DURATION_SECONDS_BUCKETS, Gauge, Histogram, Registry};

/// The gRPC status code names (`google.rpc.Code`), by code.
pub const STATUS_NAMES: [&str; 17] = [
    "OK",
    "CANCELLED",
    "UNKNOWN",
    "INVALID_ARGUMENT",
    "DEADLINE_EXCEEDED",
    "NOT_FOUND",
    "ALREADY_EXISTS",
    "PERMISSION_DENIED",
    "RESOURCE_EXHAUSTED",
    "FAILED_PRECONDITION",
    "ABORTED",
    "OUT_OF_RANGE",
    "UNIMPLEMENTED",
    "INTERNAL",
    "UNAVAILABLE",
    "DATA_LOSS",
    "UNAUTHENTICATED",
];

/// The codes that count as a server error: the server failed, not the
/// caller (`UNKNOWN`, `DEADLINE_EXCEEDED`, `UNIMPLEMENTED`, `INTERNAL`,
/// `UNAVAILABLE`, `DATA_LOSS`), as in the Go servers.
pub const SERVER_ERROR_CODES: [u8; 6] = [2, 4, 12, 13, 14, 15];

/// The code a call is recorded with when its response ended without a
/// status: the client went away (or the transport failed) mid-call.
const CANCELLED: u8 = 1;
/// The code of a call whose service failed before any response.
const UNKNOWN: u8 = 2;

const METHOD_LABEL: &[&str] = &["rpc_method"];
const CALL_LABELS: &[&str] = &["rpc_method", "rpc_grpc_status_code"];

struct Method {
    requests: Vec<Counter>,
    // Indexed like SERVER_ERROR_CODES.
    errors: Vec<Counter>,
    duration: Histogram,
}

/// The server series of one gRPC server, registered for a fixed list of
/// methods.
pub struct ServerMetrics {
    paths: &'static [&'static str],
    methods: Vec<Method>,
    in_flight: Gauge,
}

impl std::fmt::Debug for ServerMetrics {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter
            .debug_struct("ServerMetrics")
            .field("paths", &self.paths)
            .finish_non_exhaustive()
    }
}

impl ServerMetrics {
    /// Register the series of `paths` (full method paths,
    /// `/pkg.Service/Method`: every method the server serves) in `registry`.
    #[must_use]
    pub fn new(registry: &mut Registry, paths: &'static [&'static str]) -> Self {
        let methods = paths
            .iter()
            .map(|path| {
                let method = path.trim_start_matches('/');
                let requests = STATUS_NAMES
                    .iter()
                    .map(|code| {
                        registry.counter(
                            "rpc_server_requests_total",
                            "gRPC calls this server finished, by method and status code.",
                            CALL_LABELS,
                            &[method, *code],
                        )
                    })
                    .collect();
                let errors = SERVER_ERROR_CODES
                    .iter()
                    .map(|code| {
                        registry.counter(
                            "rpc_server_errors_total",
                            "gRPC calls this server finished with a server-side error code, by method and code.",
                            CALL_LABELS,
                            &[method, STATUS_NAMES[usize::from(*code)]],
                        )
                    })
                    .collect();
                let duration = registry.histogram(
                    "rpc_server_duration_seconds",
                    "gRPC call duration in seconds, to the end of the response, by method.",
                    DURATION_SECONDS_BUCKETS,
                    METHOD_LABEL,
                    &[method],
                );
                Method {
                    requests,
                    errors,
                    duration,
                }
            })
            .collect();
        let in_flight = registry.gauge(
            "rpc_server_in_flight_requests",
            "gRPC calls this server is serving now.",
            &[],
            &[],
        );
        Self {
            paths,
            methods,
            in_flight,
        }
    }

    fn index(&self, path: &str) -> Option<usize> {
        self.paths.iter().position(|known| *known == path)
    }

    /// Record one finished call to the method at `index`.
    fn finished(&self, index: usize, code: u8, elapsed: std::time::Duration) {
        let Some(method) = self.methods.get(index) else {
            return;
        };
        let code = if usize::from(code) < STATUS_NAMES.len() {
            code
        } else {
            UNKNOWN
        };
        if let Some(counter) = method.requests.get(usize::from(code)) {
            counter.inc();
        }
        if let Some(position) = SERVER_ERROR_CODES.iter().position(|c| *c == code)
            && let Some(counter) = method.errors.get(position)
        {
            counter.inc();
        }
        method.duration.observe_duration(elapsed);
    }
}

/// The status code a `grpc-status` header carries, when it carries one.
fn status_code(headers: &http::HeaderMap) -> Option<u8> {
    headers.get("grpc-status")?.to_str().ok()?.parse().ok()
}

/// One call in progress: counted in flight until it is dropped, and recorded
/// once, with the status the response carried or [`CANCELLED`] if it ended
/// without one.
struct Call {
    metrics: Arc<ServerMetrics>,
    index: usize,
    start: Instant,
    code: Option<u8>,
}

impl Call {
    fn new(metrics: Arc<ServerMetrics>, index: usize) -> Self {
        metrics.in_flight.inc();
        Self {
            metrics,
            index,
            start: Instant::now(),
            code: None,
        }
    }
}

impl Drop for Call {
    fn drop(&mut self) {
        self.metrics.in_flight.dec();
        self.metrics.finished(
            self.index,
            self.code.unwrap_or(CANCELLED),
            self.start.elapsed(),
        );
    }
}

/// The layer: [`ServerMetricsService`] around the routes.
#[derive(Clone, Debug)]
pub struct ServerMetricsLayer {
    metrics: Arc<ServerMetrics>,
}

impl ServerMetricsLayer {
    #[must_use]
    pub const fn new(metrics: Arc<ServerMetrics>) -> Self {
        Self { metrics }
    }
}

impl<S> Layer<S> for ServerMetricsLayer {
    type Service = ServerMetricsService<S>;

    fn layer(&self, inner: S) -> Self::Service {
        ServerMetricsService {
            inner,
            metrics: Arc::clone(&self.metrics),
        }
    }
}

/// A gRPC server whose calls are recorded (see [`ServerMetricsLayer`]).
#[derive(Clone, Debug)]
pub struct ServerMetricsService<S> {
    inner: S,
    metrics: Arc<ServerMetrics>,
}

type BoxFuture<T, E> = Pin<Box<dyn Future<Output = Result<T, E>> + Send>>;

impl<S, B, RB> Service<http::Request<B>> for ServerMetricsService<S>
where
    S: Service<http::Request<B>, Response = http::Response<RB>>,
    S::Future: Send + 'static,
    S::Error: 'static,
    RB: Send + 'static,
{
    type Response = http::Response<MeteredBody<RB>>;
    type Error = S::Error;
    type Future = BoxFuture<Self::Response, Self::Error>;

    fn poll_ready(&mut self, cx: &mut Context<'_>) -> Poll<Result<(), Self::Error>> {
        self.inner.poll_ready(cx)
    }

    fn call(&mut self, request: http::Request<B>) -> Self::Future {
        let call = self
            .metrics
            .index(request.uri().path())
            .map(|index| Call::new(Arc::clone(&self.metrics), index));
        let future = self.inner.call(request);
        Box::pin(async move {
            let Some(mut call) = call else {
                return future.await.map(|r| r.map(MeteredBody::unmetered));
            };
            match future.await {
                Ok(response) => {
                    // A trailers-only response (an error before any message)
                    // carries its status in the headers.
                    if let Some(code) = status_code(response.headers()) {
                        call.code = Some(code);
                        drop(call);
                        return Ok(response.map(MeteredBody::unmetered));
                    }
                    Ok(response.map(|body| MeteredBody::new(body, call)))
                }
                Err(error) => {
                    call.code = Some(UNKNOWN);
                    Err(error)
                }
            }
        })
    }
}

pin_project_lite::pin_project! {
    /// A response body that keeps its call open until the body ends, and
    /// records the status its trailers carry.
    pub struct MeteredBody<B> {
        #[pin]
        inner: B,
        call: Option<Call>,
    }
}

impl<B> MeteredBody<B> {
    fn new(inner: B, call: Call) -> Self {
        Self {
            inner,
            call: Some(call),
        }
    }

    fn unmetered(inner: B) -> Self {
        Self { inner, call: None }
    }
}

impl<B: Body> Body for MeteredBody<B> {
    type Data = B::Data;
    type Error = B::Error;

    fn poll_frame(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
    ) -> Poll<Option<Result<Frame<Self::Data>, Self::Error>>> {
        let this = self.project();
        let polled = this.inner.poll_frame(cx);
        match &polled {
            Poll::Ready(Some(Ok(frame))) => {
                if let (Some(trailers), Some(call)) = (frame.trailers_ref(), this.call.as_mut()) {
                    call.code = status_code(trailers).or(Some(UNKNOWN));
                }
            }
            // The body ended (after its trailers), or failed without a
            // status (recorded as cancelled): the call ends here.
            Poll::Ready(Some(Err(_)) | None) => {
                *this.call = None;
            }
            Poll::Pending => {}
        }
        polled
    }

    fn is_end_stream(&self) -> bool {
        self.inner.is_end_stream()
    }

    fn size_hint(&self) -> SizeHint {
        self.inner.size_hint()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::convert::Infallible;

    const PATHS: &[&str] = &["/pkg.Svc/Call"];

    #[derive(Clone)]
    struct Handler(&'static str);

    impl Service<http::Request<()>> for Handler {
        type Response = http::Response<()>;
        type Error = Infallible;
        type Future = std::future::Ready<Result<Self::Response, Infallible>>;

        fn poll_ready(&mut self, _: &mut Context<'_>) -> Poll<Result<(), Infallible>> {
            Poll::Ready(Ok(()))
        }

        fn call(&mut self, _: http::Request<()>) -> Self::Future {
            let response = http::Response::builder()
                .header("grpc-status", self.0)
                .body(())
                .unwrap_or_default();
            std::future::ready(Ok(response))
        }
    }

    fn serve(registry_metrics: &Arc<ServerMetrics>, path: &str, status: &'static str) {
        let mut service =
            ServerMetricsLayer::new(Arc::clone(registry_metrics)).layer(Handler(status));
        let request = http::Request::builder()
            .uri(path)
            .body(())
            .unwrap_or_default();
        let runtime = tokio::runtime::Builder::new_current_thread()
            .build()
            .unwrap_or_else(|error| panic!("{error}"));
        let response = runtime.block_on(service.call(request));
        assert!(response.is_ok());
    }

    #[test]
    fn a_call_is_recorded_by_method_and_code_and_nothing_else_is() {
        let mut registry = Registry::new();
        let metrics = Arc::new(ServerMetrics::new(&mut registry, PATHS));
        registry
            .validate()
            .unwrap_or_else(|error| panic!("{error}"));
        let before = registry.encode();
        assert!(before.contains(
            "rpc_server_errors_total{rpc_method=\"pkg.Svc/Call\",rpc_grpc_status_code=\"INTERNAL\"} 0\n"
        ));
        serve(&metrics, "/pkg.Svc/Call", "0");
        serve(&metrics, "/pkg.Svc/Call", "13");
        serve(&metrics, "/pkg.Svc/Call", "3");
        serve(&metrics, "/grpc.health.v1.Health/Check", "0");
        serve(&metrics, "/made.Up/Name", "12");
        let after = registry.encode();
        for line in [
            "rpc_server_requests_total{rpc_method=\"pkg.Svc/Call\",rpc_grpc_status_code=\"OK\"} 1\n",
            "rpc_server_requests_total{rpc_method=\"pkg.Svc/Call\",rpc_grpc_status_code=\"INTERNAL\"} 1\n",
            "rpc_server_requests_total{rpc_method=\"pkg.Svc/Call\",rpc_grpc_status_code=\"INVALID_ARGUMENT\"} 1\n",
            "rpc_server_errors_total{rpc_method=\"pkg.Svc/Call\",rpc_grpc_status_code=\"INTERNAL\"} 1\n",
            "rpc_server_duration_seconds_count{rpc_method=\"pkg.Svc/Call\"} 3\n",
            "rpc_server_in_flight_requests 0\n",
        ] {
            assert!(after.contains(line), "{line} in\n{after}");
        }
        assert!(!after.contains("health"), "{after}");
        assert!(!after.contains("made.Up"), "{after}");
    }
}
