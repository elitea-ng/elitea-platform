//! A response body that keeps its call's span open until the body ends and
//! records the gRPC status the trailers carry.

use http_body::{Body, Frame, SizeHint};
use std::pin::Pin;
use std::task::{Context, Poll};
use tracing::Span;

pin_project_lite::pin_project! {
    /// A response body that holds its call's span until the body ends, and
    /// records the `grpc-status` of the trailers on it. A call whose
    /// response is not traced carries no span.
    pub struct TracedBody<B> {
        #[pin]
        inner: B,
        span: Option<Span>,
        server: bool,
    }
}

impl<B> TracedBody<B> {
    pub(crate) fn new(inner: B, span: Option<Span>, server: bool) -> Self {
        Self {
            inner,
            span,
            server,
        }
    }

    /// A body with no span.
    pub(crate) fn untraced(inner: B) -> Self {
        Self::new(inner, None, false)
    }
}

/// Record the status `headers` carry on `span`, when they carry one.
pub(crate) fn record_status(span: &Span, headers: &http::HeaderMap, server: bool) -> bool {
    let Some((code, name)) = crate::status_name(headers) else {
        return false;
    };
    span.record("rpc.response.status_code", name);
    if (server && crate::server_error(code)) || (!server && code != 0) {
        span.record("otel.status_code", "error");
    }
    true
}

impl<B: Body> Body for TracedBody<B> {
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
                if let (Some(trailers), Some(span)) = (frame.trailers_ref(), this.span.as_ref()) {
                    record_status(span, trailers, *this.server);
                }
            }
            Poll::Ready(Some(Err(_))) => {
                if let Some(span) = this.span.take() {
                    span.record("otel.status_code", "error");
                }
            }
            Poll::Ready(None) => {
                *this.span = None;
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
