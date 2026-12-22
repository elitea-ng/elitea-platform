//! What the requests of ONE tool call are known to have done (#4242).
//!
//! A tool with external effects that fails may still have changed something,
//! so a pipeline node never continues over its failure on the error alone.
//! The two places every toolkit family sends from
//! ([`crate::egress::HttpClient`] and [`crate::egress::EgressTransport`])
//! record each request here, and the tool wrapper marks an error the provider
//! answered with a definite refusal ([`mark_unchanged`]).
//!
//! The proof is one-sided. A write counts as refused only when the provider
//! answered it with a 4xx other than 408 and 429 (the rule the provider
//! clients apply before they report an unknown outcome), or when it never left
//! the worker. Everything else keeps the outcome unknown: an accepted write,
//! a lost answer, a 5xx, a write dropped in flight, a platform file written on
//! the way, and a tool that sent no write through these clients.

use std::future::Future;
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};

use adk_core::AdkError;
use elitea_connectors::transport::{Method, StatusCode};
use serde_json::Value;

/// The error metadata key of a failed call that changed nothing.
const UNCHANGED_METADATA_KEY: &str = "elitea.call_changed_nothing";

#[derive(Default)]
pub(crate) struct CallEffects {
    /// Writes known to have been refused, or never sent.
    refused_writes: AtomicUsize,
    /// Writes not known to have been refused.
    possible_changes: AtomicUsize,
}

impl CallEffects {
    /// A write was observed and refused, and no other can have taken effect.
    /// Reads alone prove nothing: a tool can read over HTTP and write another
    /// way (mail, a database, the vector index).
    pub(crate) fn changed_nothing(&self) -> bool {
        self.refused_writes.load(Ordering::SeqCst) > 0
            && self.possible_changes.load(Ordering::SeqCst) == 0
    }
}

tokio::task_local! {
    static EFFECTS: Arc<CallEffects>;
}

/// Run one tool call and observe what it sends.
pub(crate) async fn observed<F: Future>(call: F) -> (F::Output, Arc<CallEffects>) {
    let effects = Arc::new(CallEffects::default());
    let output = EFFECTS.scope(Arc::clone(&effects), call).await;
    (output, effects)
}

/// A change made outside HTTP, such as a stored platform file.
pub(crate) fn note_possible_change() {
    let _ = EFFECTS.try_with(|effects| effects.possible_changes.fetch_add(1, Ordering::SeqCst));
}

/// One request about to be sent. A write counts as a possible change from
/// here, so one that is dropped before its answer stays unknown.
pub(crate) struct Sending {
    effects: Option<Arc<CallEffects>>,
    write: bool,
}

pub(crate) fn sending(method: &Method) -> Sending {
    let effects = EFFECTS.try_with(Arc::clone).ok();
    let write = !method.is_safe();
    if write && let Some(effects) = &effects {
        effects.possible_changes.fetch_add(1, Ordering::SeqCst);
    }
    Sending { effects, write }
}

impl Sending {
    /// The provider answered with `status`.
    pub(crate) fn answered(self, status: StatusCode) {
        let refused = status.is_client_error()
            && !matches!(
                status,
                StatusCode::REQUEST_TIMEOUT | StatusCode::TOO_MANY_REQUESTS
            );
        self.settle(refused);
    }

    /// The request never left the worker.
    pub(crate) fn not_sent(self) {
        self.settle(true);
    }

    fn settle(self, refused: bool) {
        let Some(effects) = self.effects else {
            return;
        };
        if self.write && refused {
            effects.possible_changes.fetch_sub(1, Ordering::SeqCst);
            effects.refused_writes.fetch_add(1, Ordering::SeqCst);
        }
    }
}

/// Record on `error` that the failed call changed nothing.
pub(crate) fn mark_unchanged(mut error: AdkError) -> AdkError {
    error
        .details
        .metadata
        .insert(UNCHANGED_METADATA_KEY.to_owned(), Value::Bool(true));
    error
}

/// Whether the failed call is known to have changed nothing.
#[must_use]
pub fn changed_nothing(error: &AdkError) -> bool {
    error.details.metadata.get(UNCHANGED_METADATA_KEY) == Some(&Value::Bool(true))
}

/// `error` as the tool wrapper marks it, for a suite of another crate.
#[cfg(any(test, feature = "test-support"))]
#[must_use]
pub fn unchanged_for_test(error: AdkError) -> AdkError {
    mark_unchanged(error)
}

#[cfg(test)]
mod tests {
    use super::*;

    async fn changed_nothing_after(requests: &[(Method, Option<u16>)]) -> bool {
        let ((), effects) = observed(async {
            for (method, status) in requests {
                let sending = sending(method);
                if let Some(status) = status {
                    sending.answered(StatusCode::from_u16(*status).expect("status"));
                }
            }
        })
        .await;
        effects.changed_nothing()
    }

    #[tokio::test]
    async fn only_a_definite_refusal_proves_that_nothing_changed() {
        for (requests, unchanged) in [
            // ADO `delete_file`: the branch is read, the push is refused.
            (
                vec![(Method::GET, Some(200)), (Method::POST, Some(400))],
                true,
            ),
            // Reads alone prove nothing: an index run reads over HTTP and writes
            // its vectors another way.
            (
                vec![(Method::GET, Some(200)), (Method::GET, Some(404))],
                false,
            ),
            (vec![(Method::DELETE, Some(404))], true),
            // Nothing observed proves nothing: the tool uses another channel.
            (vec![], false),
            (vec![(Method::POST, Some(200))], false),
            // An earlier write of the same call was accepted.
            (
                vec![(Method::POST, Some(201)), (Method::PUT, Some(400))],
                false,
            ),
            (vec![(Method::POST, Some(500))], false),
            (vec![(Method::POST, Some(408))], false),
            (vec![(Method::POST, Some(429))], false),
            // No answer: lost, or dropped in flight.
            (vec![(Method::GET, Some(200)), (Method::POST, None)], false),
        ] {
            assert_eq!(
                changed_nothing_after(&requests).await,
                unchanged,
                "{requests:?}"
            );
        }
    }

    #[tokio::test]
    async fn a_platform_file_written_on_the_way_keeps_the_outcome_unknown() {
        let ((), effects) = observed(async {
            note_possible_change();
            sending(&Method::POST).answered(StatusCode::BAD_REQUEST);
        })
        .await;
        assert!(!effects.changed_nothing());
        let ((), effects) = observed(async { sending(&Method::POST).not_sent() }).await;
        assert!(effects.changed_nothing());
    }
}
