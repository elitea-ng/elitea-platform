//! Why a remote MCP server could not be listed (#4053).
//!
//! The cause is read from the transport's typed error chain (an `io` error
//! kind, a TLS error, the HTTP status the transport kept, the egress guard's
//! own refusal) and never from text a person could read. It carries no host
//! name, address, certificate content or error text: it is one of a few
//! values, and one HTTP status code.
//!
//! A host the egress guard refuses and a host that does not resolve are ONE
//! cause, [`McpFailureCause::HostUnreachable`]. There is no value for "the
//! guard refused it", so nothing downstream can tell a person which internal
//! names exist.

use std::error::Error;
use std::io;

use adk_tool::mcp::rmcp::service::ClientInitializeError;
use adk_tool::mcp::rmcp::transport::streamable_http_client::HttpStatusError;
use elitea_egress_guard::ResolveError;

/// The prefix of the transport's own text for a server answer it did not
/// keep as a typed status (`unexpected server response: HTTP 404 Not Found:
/// ...`). Only the three status digits after it are read.
const UNEXPECTED_RESPONSE_PREFIX: &str = "unexpected server response: HTTP ";

/// The deepest chain read: a transport error chain is a few links long.
const MAX_CHAIN_DEPTH: usize = 16;

/// What went wrong reaching or asking a remote MCP server, as far as the
/// worker could tell.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum McpFailureCause {
    /// The host name does not resolve, or resolves only to a destination the
    /// platform never connects to.
    HostUnreachable,
    /// An https URL whose port did not answer the TLS handshake with TLS.
    NotTls,
    /// The server's certificate is not trusted or does not match the host.
    TlsUntrusted,
    /// The server did not answer within the toolkit's timeout.
    Timeout,
    ConnectionRefused,
    /// The connection was closed or reset before an answer.
    ConnectionClosed,
    /// The server answered with this HTTP status.
    HttpStatus(u16),
}

/// The cause of a failed initialize, when its transport error says.
pub(super) fn classify_initialize(error: &ClientInitializeError) -> Option<McpFailureCause> {
    match error {
        ClientInitializeError::TransportError {
            error: transport, ..
        } => classify_chain(transport.error.as_ref()),
        // The server closed the connection before it answered `initialize`.
        ClientInitializeError::ConnectionClosed(_) => Some(McpFailureCause::ConnectionClosed),
        _ => None,
    }
}

/// The cause named by the first link of `error`'s chain that says one.
pub(super) fn classify_chain(error: &(dyn Error + 'static)) -> Option<McpFailureCause> {
    let mut current = Some(error);
    let mut depth = 0;
    while let Some(link) = current {
        if depth >= MAX_CHAIN_DEPTH {
            return None;
        }
        if let Some(cause) = classify_link(link) {
            return Some(cause);
        }
        current = link.source();
        depth += 1;
    }
    None
}

fn classify_link(link: &(dyn Error + 'static)) -> Option<McpFailureCause> {
    // Every refusal of the egress guard's resolver, and a lookup that failed,
    // are the same cause (see the module comment).
    if link.downcast_ref::<ResolveError>().is_some() {
        return Some(McpFailureCause::HostUnreachable);
    }
    if let Some(status) = link.downcast_ref::<HttpStatusError>() {
        return Some(McpFailureCause::HttpStatus(status.status));
    }
    if let Some(error) = link.downcast_ref::<rustls::Error>() {
        return classify_tls(error);
    }
    if let Some(error) = link.downcast_ref::<io::Error>() {
        // `io::Error::source` skips the error it wraps, so the wrapped one
        // (a TLS failure travels this way) is read here.
        if let Some(inner) = error.get_ref()
            && let Some(cause) = classify_chain(inner)
        {
            return Some(cause);
        }
        return classify_io(error.kind());
    }
    if let Some(error) = link.downcast_ref::<reqwest_mcp::Error>()
        && error.is_timeout()
    {
        return Some(McpFailureCause::Timeout);
    }
    status_from_transport_text(&link.to_string())
}

fn classify_tls(error: &rustls::Error) -> Option<McpFailureCause> {
    match error {
        rustls::Error::InvalidCertificate(_) | rustls::Error::NoCertificatesPresented => {
            Some(McpFailureCause::TlsUntrusted)
        }
        // What a plain-HTTP answer to a TLS hello reads as: the first bytes are
        // not a TLS record type. Other malformed or out-of-order records are
        // not named.
        rustls::Error::InvalidMessage(rustls::InvalidMessage::InvalidContentType) => {
            Some(McpFailureCause::NotTls)
        }
        _ => None,
    }
}

const fn classify_io(kind: io::ErrorKind) -> Option<McpFailureCause> {
    match kind {
        io::ErrorKind::ConnectionRefused => Some(McpFailureCause::ConnectionRefused),
        io::ErrorKind::ConnectionReset
        | io::ErrorKind::ConnectionAborted
        | io::ErrorKind::BrokenPipe
        | io::ErrorKind::UnexpectedEof => Some(McpFailureCause::ConnectionClosed),
        io::ErrorKind::TimedOut => Some(McpFailureCause::Timeout),
        _ => None,
    }
}

/// The status of a server answer the transport kept only as its own fixed
/// sentence. Nothing after the three digits is read or kept.
fn status_from_transport_text(text: &str) -> Option<McpFailureCause> {
    let digits = text.strip_prefix(UNEXPECTED_RESPONSE_PREFIX)?.get(..3)?;
    let status = digits.parse::<u16>().ok()?;
    (100..=599)
        .contains(&status)
        .then_some(McpFailureCause::HttpStatus(status))
}

#[cfg(test)]
mod tests {
    use std::borrow::Cow;

    use adk_tool::mcp::rmcp::transport::DynamicTransportError;
    use adk_tool::mcp::rmcp::transport::streamable_http_client::StreamableHttpError;

    use super::*;

    fn initialize_failure(error: impl Error + Send + Sync + 'static) -> ClientInitializeError {
        ClientInitializeError::TransportError {
            error: DynamicTransportError::from_parts(
                "test",
                std::any::TypeId::of::<()>(),
                Box::new(error),
            ),
            context: Cow::Borrowed("send initialize request"),
        }
    }

    /// The security rule: every refusal of the egress guard and a failed
    /// lookup are one cause, so the answer cannot say which internal names
    /// exist.
    #[test]
    fn a_refused_host_and_an_unresolved_host_are_one_cause() {
        let causes = [
            ResolveError::Lookup,
            ResolveError::NotPublic,
            ResolveError::NotAllowed,
            ResolveError::TooManyAddresses,
        ]
        .map(|error| classify_initialize(&initialize_failure(error)));
        assert_eq!(causes, [Some(McpFailureCause::HostUnreachable); 4]);
    }

    #[test]
    fn a_resolver_error_inside_another_error_is_still_read() {
        let wrapped = io::Error::other(ResolveError::NotPublic);
        assert_eq!(
            classify_initialize(&initialize_failure(wrapped)),
            Some(McpFailureCause::HostUnreachable)
        );
    }

    #[test]
    fn io_kinds_name_a_refused_or_closed_connection() {
        for (kind, cause) in [
            (
                io::ErrorKind::ConnectionRefused,
                McpFailureCause::ConnectionRefused,
            ),
            (
                io::ErrorKind::ConnectionReset,
                McpFailureCause::ConnectionClosed,
            ),
            (
                io::ErrorKind::UnexpectedEof,
                McpFailureCause::ConnectionClosed,
            ),
            (io::ErrorKind::TimedOut, McpFailureCause::Timeout),
        ] {
            assert_eq!(
                classify_initialize(&initialize_failure(io::Error::from(kind))),
                Some(cause),
                "{kind:?}"
            );
        }
        assert_eq!(
            classify_initialize(&initialize_failure(io::Error::from(
                io::ErrorKind::PermissionDenied
            ))),
            None
        );
    }

    #[test]
    fn a_tls_error_wrapped_in_an_io_error_is_read() {
        let untrusted = io::Error::new(
            io::ErrorKind::InvalidData,
            rustls::Error::InvalidCertificate(rustls::CertificateError::UnknownIssuer),
        );
        assert_eq!(
            classify_initialize(&initialize_failure(untrusted)),
            Some(McpFailureCause::TlsUntrusted)
        );
        let plain_http = io::Error::new(
            io::ErrorKind::InvalidData,
            rustls::Error::InvalidMessage(rustls::InvalidMessage::InvalidContentType),
        );
        assert_eq!(
            classify_initialize(&initialize_failure(plain_http)),
            Some(McpFailureCause::NotTls)
        );
    }

    #[test]
    fn a_typed_http_status_is_kept() {
        assert_eq!(
            classify_initialize(&initialize_failure(HttpStatusError::new(503, None))),
            Some(McpFailureCause::HttpStatus(503))
        );
    }

    #[test]
    fn a_status_the_transport_kept_as_text_is_read_without_the_text() {
        let error = StreamableHttpError::<io::Error>::UnexpectedServerResponse(Cow::Borrowed(
            "HTTP 404 Not Found: <internal detail 10.0.0.7>",
        ));
        assert_eq!(
            classify_initialize(&initialize_failure(error)),
            Some(McpFailureCause::HttpStatus(404))
        );
        for text in ["HTTP 99 x", "HTTP abc", "HTTP 999", "no status"] {
            let error = StreamableHttpError::<io::Error>::UnexpectedServerResponse(Cow::Owned(
                text.to_owned(),
            ));
            assert_eq!(
                classify_initialize(&initialize_failure(error)),
                None,
                "{text}"
            );
        }
    }

    #[test]
    fn an_unrelated_failure_has_no_cause() {
        assert_eq!(
            classify_initialize(&ClientInitializeError::NoPreferredProtocolVersion),
            None
        );
        assert_eq!(
            classify_initialize(&ClientInitializeError::ConnectionClosed("x".to_owned())),
            Some(McpFailureCause::ConnectionClosed)
        );
    }
}
