//! The one trace-context layer every internal Rust gRPC client and server of
//! the platform uses (ADR-0058 section 11, E8.6a2). It is the Rust half of
//! `libs/go/observability/grpctrace` and follows the same rules:
//!
//! * Only W3C `traceparent` and `tracestate` cross a hop, written and read
//!   by this crate's own codec whatever the process's global propagator is.
//!   Baggage is never read or written.
//! * [`TraceClientLayer`] opens a client span per call, a child of the
//!   caller's current `tracing` span, and writes its context on the request.
//!   Trace headers already on the request are replaced, so a caller cannot
//!   forward context it was handed. With no valid span context (no
//!   OpenTelemetry layer installed, export off) the layer adds no metadata.
//! * [`TraceServerLayer`] opens a server span per call. It reads trace
//!   context only from a peer its [`PeerTrust`] accepts: a client
//!   certificate the TLS handshake verified against the listener's client CA
//!   (an internal service of the platform), or the peer of a Unix socket
//!   whose directory is the only way in. From any other peer the two headers
//!   are removed before the handler sees them, and the call starts its own
//!   trace. A malformed `traceparent` is ignored and never fails the call.
//! * Span names come from a fixed set: the client's compiled method paths,
//!   and on a server only the methods it was told it serves
//!   ([`TraceServerLayer::new`]). A call to any other path gets no span, so a
//!   peer cannot add a span name. `grpc.health.v1` calls get no span.
//! * A span carries the method and the gRPC status code (none for a
//!   transport failure, which has no status) and no other request-derived
//!   attribute: no peer address, no metadata, no message. tracing-opentelemetry
//!   adds its call-site metadata (`code.*`, `thread.*`, `target`, `level`,
//!   `busy_ns`, `idle_ns`), which names this crate's code, not the request.
//!
//! The signed-in caller rule of the public edge (a signed-in caller's trace
//! continues, an anonymous one is only linked, `tracestate` from a public
//! caller is always dropped) lives at elitea-main's HTTP edge; this crate is
//! for the hops between the platform's own services behind it.

mod body;
mod client;
mod server;
mod w3c;

pub use body::TracedBody;
pub use client::{TraceClient, TraceClientLayer};
pub use server::{PeerTrust, TraceServer, TraceServerLayer, trust_nobody, trust_socket_peer};
pub use w3c::{TRACEPARENT, TRACESTATE, extract, inject};

/// The `tracing` target of every span this crate opens.
pub const TARGET: &str = "elitea_trace_grpc";

/// The path prefix of the gRPC health service, whose calls get no span:
/// probes would otherwise start a trace every few seconds.
const HEALTH_PREFIX: &str = "/grpc.health.v1.Health/";

/// The gRPC status code names (`google.rpc.Code`), the bounded values of the
/// `rpc.response.status_code` span attribute, as the Go handlers write it.
const STATUS_NAMES: [&str; 17] = [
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

/// The name of gRPC status code `code` (`INVALID_ARGUMENT` for 3), the value
/// of the `rpc.response.status_code` span attribute, or `None` for anything
/// that is not one of the 17 codes. For spans opened outside this crate (the
/// document extractor's), so every service spells the attribute one way.
#[must_use]
pub fn code_name(code: i32) -> Option<&'static str> {
    usize::try_from(code)
        .ok()
        .and_then(|index| STATUS_NAMES.get(index))
        .copied()
}

/// The name of a `grpc-status` header value, or `None` for anything that is
/// not one of the 17 codes.
fn status_name(headers: &http::HeaderMap) -> Option<(u8, &'static str)> {
    let code: u8 = headers.get("grpc-status")?.to_str().ok()?.parse().ok()?;
    STATUS_NAMES
        .get(usize::from(code))
        .map(|&name| (code, name))
}

/// Whether a call ending with `code` is an error on a server span (the codes
/// otelgrpc marks as server errors: the server failed, not the caller).
fn server_error(code: u8) -> bool {
    matches!(code, 2 | 4 | 12 | 13 | 14 | 15)
}

/// The span name of a method path, `/pkg.Service/Method` without the
/// leading slash, or `None` for a path that is not one method of one
/// service.
fn method_name(path: &str) -> Option<&str> {
    let name = path.strip_prefix('/')?;
    let (service, method) = name.split_once('/')?;
    let identifier = |text: &str, dots: bool| {
        !text.is_empty()
            && text.len() <= 128
            && text
                .bytes()
                .all(|byte| byte.is_ascii_alphanumeric() || byte == b'_' || (dots && byte == b'.'))
    };
    (identifier(service, true) && identifier(method, false)).then_some(name)
}

#[cfg(test)]
mod tests {
    #[test]
    fn code_names_are_the_go_handlers_names() {
        assert_eq!(super::code_name(0), Some("OK"));
        assert_eq!(super::code_name(3), Some("INVALID_ARGUMENT"));
        assert_eq!(super::code_name(8), Some("RESOURCE_EXHAUSTED"));
        assert_eq!(super::code_name(16), Some("UNAUTHENTICATED"));
        assert_eq!(super::code_name(17), None);
        assert_eq!(super::code_name(-1), None);
    }

    use super::*;

    #[test]
    fn a_method_path_is_one_method_of_one_service() {
        assert_eq!(method_name("/pkg.Svc/Call"), Some("pkg.Svc/Call"));
        assert_eq!(method_name("pkg.Svc/Call"), None);
        assert_eq!(method_name("/pkg.Svc/Call/extra"), None);
        assert_eq!(method_name("/pkg.Svc/"), None);
        assert_eq!(method_name("/pkg Svc/Call"), None);
    }

    #[test]
    fn a_status_name_is_one_of_the_seventeen_codes() {
        let mut headers = http::HeaderMap::new();
        assert_eq!(status_name(&headers), None);
        headers.insert("grpc-status", http::HeaderValue::from_static("13"));
        assert_eq!(status_name(&headers), Some((13, "INTERNAL")));
        headers.insert("grpc-status", http::HeaderValue::from_static("99"));
        assert_eq!(status_name(&headers), None);
        headers.insert("grpc-status", http::HeaderValue::from_static("x"));
        assert_eq!(status_name(&headers), None);
    }
}
