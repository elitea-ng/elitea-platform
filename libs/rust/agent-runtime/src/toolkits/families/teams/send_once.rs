//! A change is sent once.
//!
//! The shared Graph client tries a request again after a 503, whatever its
//! method. That is right for a read, and wrong for a message: a server error
//! does not say whether the message was posted. This transport stops that
//! before the client sees it: a change that gets a server error, a redirect, a
//! timeout or a lost connection ends as [`GraphErrorKind::ConnectionLost`],
//! which the client does not repeat. A 429 is a clear refusal, so the client
//! still waits for `Retry-After` and sends again.

use std::sync::Arc;

use async_trait::async_trait;
use reqwest::{Method, Request, StatusCode};
use serde_json::{Map, Value};

use crate::toolkits::families::microsoft_graph_common::{
    GraphError, GraphErrorKind, GraphTransport, RawResponse,
};

/// The one POST of this family that only reads.
const SEARCH_PATH: &str = "/search/query";

pub(crate) struct SendOnceTransport {
    inner: Arc<dyn GraphTransport>,
}

impl SendOnceTransport {
    pub(crate) fn new(inner: Arc<dyn GraphTransport>) -> Self {
        Self { inner }
    }
}

#[async_trait]
impl GraphTransport for SendOnceTransport {
    async fn execute(&self, request: Request, max_body: usize) -> Result<RawResponse, GraphError> {
        let reads = request.method() == Method::GET || request.url().path().ends_with(SEARCH_PATH);
        let answer = self.inner.execute(request, max_body).await;
        if reads {
            return answer;
        }
        match answer {
            Ok(raw)
                if raw.status.is_server_error()
                    || raw.status.is_redirection()
                    || raw.status == StatusCode::REQUEST_TIMEOUT =>
            {
                Err(unclear())
            }
            // The change is done. Only its description cannot be read.
            Ok(raw) if raw.status.is_success() && !describes(&raw) => Ok(RawResponse {
                body: Vec::new(),
                oversize: false,
                ..raw
            }),
            Ok(raw) => Ok(raw),
            // No connection was made: nothing was sent.
            Err(error) if error.kind() == GraphErrorKind::Unavailable => Err(error),
            Err(_) => Err(unclear()),
        }
    }
}

fn describes(raw: &RawResponse) -> bool {
    !raw.oversize && serde_json::from_slice::<Map<String, Value>>(&raw.body).is_ok()
}

fn unclear() -> GraphError {
    GraphError::new(
        GraphErrorKind::ConnectionLost,
        "Microsoft Graph gave no clear answer",
    )
}
