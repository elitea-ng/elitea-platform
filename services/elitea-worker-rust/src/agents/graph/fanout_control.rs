//! Control-plane primitives shared by the Parallel and Map runners.
//!
//! Lease loss and cancellation are control stops, not business failures: they
//! must never be recorded as a branch or item outcome, because a later claim
//! restores the same occurrence and decides again.

#![allow(dead_code)] // The run's durable Stop fires the Parallel latch; Map binds it in 2a-3.

use std::sync::atomic::{AtomicBool, Ordering};

use adk_rust::graph::GraphError;
use tokio::sync::Notify;

/// Latch fired by the owner of the execution.
///
/// The owner (the claim lease probe, on a durable Stop) calls [`cancel`]. The
/// fan-out never polls: it parks in `select!` on [`cancelled`] and wakes
/// exactly once the latch is set.
///
/// [`cancel`]: Self::cancel
/// [`cancelled`]: Self::cancelled
pub(crate) struct FanoutCancellation {
    cancelled: AtomicBool,
    notify: Notify,
}

impl FanoutCancellation {
    pub(crate) fn new() -> Self {
        Self {
            cancelled: AtomicBool::new(false),
            notify: Notify::new(),
        }
    }

    pub(crate) fn cancel(&self) {
        self.cancelled.store(true, Ordering::Release);
        self.notify.notify_waiters();
    }

    pub(crate) fn is_cancelled(&self) -> bool {
        self.cancelled.load(Ordering::Acquire)
    }

    /// Resolve once the latch is set. Safe against a `cancel` racing the call:
    /// the waiter is registered before the flag is read.
    pub(crate) async fn cancelled(&self) {
        let notified = self.notify.notified();
        tokio::pin!(notified);
        notified.as_mut().enable();
        if self.is_cancelled() {
            return;
        }
        notified.await;
    }
}

impl Default for FanoutCancellation {
    fn default() -> Self {
        Self::new()
    }
}

/// Wait on an optional latch; never resolves when there is none.
pub(crate) async fn latch_cancelled(latch: Option<&FanoutCancellation>) {
    match latch {
        Some(latch) => latch.cancelled().await,
        None => std::future::pending::<()>().await,
    }
}

/// Stable code emitted when the durable writer fence is no longer current.
pub(crate) const WRITER_NOT_CURRENT_CODE: &str = "checkpoint.writer_not_current";

/// Typed lease-loss error preserved across nested fan-out boundaries.
pub(crate) fn lease_lost_error() -> GraphError {
    GraphError::CheckpointError(format!(
        "{WRITER_NOT_CURRENT_CODE}: the fan-out child writer is no longer current"
    ))
}

const MAX_LEASE_LOST_UNWRAP_DEPTH: usize = 16;

/// Peel nested ADK node-execution and checkpoint wrappers to inspect the
/// underlying message without flattening non-fence failures.
fn unwrap_lease_lost_message(mut message: &str) -> &str {
    for _ in 0..MAX_LEASE_LOST_UNWRAP_DEPTH {
        if let Some(rest) = message.strip_prefix("Node '")
            && let Some((node, inner)) = rest.split_once("' execution failed: ")
            && !node.contains('\'')
        {
            message = inner;
            continue;
        }
        if let Some(inner) = message.strip_prefix("Checkpoint error: ") {
            message = inner;
            continue;
        }
        return message;
    }
    message
}

/// True only for the typed `PostgreSQL` writer-fence loss, including when
/// wrapped by ADK's `NodeExecutionFailed` across nested graph boundaries.
pub(crate) fn is_lease_lost(error: &GraphError) -> bool {
    match error {
        GraphError::CheckpointError(message) => message.starts_with(WRITER_NOT_CURRENT_CODE),
        GraphError::NodeExecutionFailed { message, .. } => {
            unwrap_lease_lost_message(message).starts_with(WRITER_NOT_CURRENT_CODE)
        }
        _ => false,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::state::PostgresCheckpointError;

    #[test]
    fn only_writer_not_current_is_classified_as_lease_loss() {
        assert!(is_lease_lost(&GraphError::from(
            PostgresCheckpointError::WriterNotCurrent
        )));
        assert!(is_lease_lost(&GraphError::NodeExecutionFailed {
            node: "inner_parallel".to_owned(),
            message: "Checkpoint error: checkpoint.writer_not_current: superseded".to_owned(),
        }));
        assert!(is_lease_lost(&GraphError::NodeExecutionFailed {
            node: "outer_subgraph".to_owned(),
            message: "Node 'inner' execution failed: Node 'leaf' execution failed: Checkpoint error: checkpoint.writer_not_current: superseded".to_owned(),
        }));
        assert!(is_lease_lost(&GraphError::NodeExecutionFailed {
            node: "application_scope".to_owned(),
            message: "checkpoint.writer_not_current: the fan-out child writer is no longer current"
                .to_owned(),
        }));
        assert!(!is_lease_lost(&GraphError::NodeExecutionFailed {
            node: "inner_parallel".to_owned(),
            message: "Checkpoint error: checkpoint.conflict: stale head".to_owned(),
        }));
        assert!(!is_lease_lost(&GraphError::NodeExecutionFailed {
            node: "inner_parallel".to_owned(),
            message: "unrelated failure mentioning checkpoint.writer_not_current".to_owned(),
        }));
        assert!(!is_lease_lost(&GraphError::from(
            PostgresCheckpointError::CheckpointConflict
        )));
        assert!(!is_lease_lost(&GraphError::from(
            PostgresCheckpointError::CorruptStoredState
        )));
        assert!(!is_lease_lost(&GraphError::Other(
            "checkpoint.writer_not_current".to_owned()
        )));
        let wrap = |depth: usize| {
            let mut message = "checkpoint.writer_not_current: superseded".to_owned();
            for index in 0..depth {
                message = format!("Node 'n{index}' execution failed: {message}");
            }
            GraphError::NodeExecutionFailed {
                node: "outer".to_owned(),
                message,
            }
        };
        assert!(is_lease_lost(&wrap(MAX_LEASE_LOST_UNWRAP_DEPTH)));
        assert!(!is_lease_lost(&wrap(MAX_LEASE_LOST_UNWRAP_DEPTH + 1)));
    }

    #[tokio::test]
    async fn a_latch_set_before_the_wait_resolves_immediately() {
        let latch = FanoutCancellation::new();
        latch.cancel();
        latch.cancelled().await;
        assert!(latch.is_cancelled());
    }
}
