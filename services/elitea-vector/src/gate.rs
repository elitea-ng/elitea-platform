//! A bound on how many upsert batches are worked on at once.
//!
//! A batch is converted into Qdrant points (the payload and the BM25 document
//! hold a copy of each text) and sent while its decoded form is still alive, so
//! the memory one batch needs is a small multiple of its size. Without a bound
//! the number of such batches is the number of callers. The gate lets
//! [`DEFAULT_MAX_PARALLEL_UPSERTS`] batches work at once; another batch waits
//! up to [`UPSERT_WAIT`] for its turn and is then refused with
//! `RESOURCE_EXHAUSTED` carrying the `x-elitea-vector-busy` key, which
//! `VectorClient::upsert` repeats a few times. The wait is half the client's
//! 60 s call timeout: a caller without the retry (a worker of 10.1.0) waits
//! for its turn and fails only when the whole call outlasts its own deadline.

use std::sync::Arc;
use std::time::Duration;

use tokio::sync::{OwnedSemaphorePermit, Semaphore};
use tonic::Status;

/// The default of `ELITEA_VECTOR_MAX_PARALLEL_UPSERTS`.
pub const DEFAULT_MAX_PARALLEL_UPSERTS: usize = 8;

/// How long a batch waits for its turn before it is refused.
pub const UPSERT_WAIT: Duration = Duration::from_secs(30);

/// The gate. Cloning shares the same permits.
#[derive(Clone, Debug)]
pub struct UpsertGate {
    permits: Arc<Semaphore>,
    wait: Duration,
}

impl UpsertGate {
    /// A gate that admits `limit` batches at once (at least one).
    #[must_use]
    pub fn new(limit: usize) -> Self {
        Self::with_wait(limit, UPSERT_WAIT)
    }

    /// As [`Self::new`], waiting `wait` for a turn.
    #[must_use]
    pub fn with_wait(limit: usize, wait: Duration) -> Self {
        Self {
            permits: Arc::new(Semaphore::new(limit.max(1))),
            wait,
        }
    }

    /// Waits for a turn; the turn ends when the permit is dropped.
    ///
    /// # Errors
    /// `RESOURCE_EXHAUSTED` when no turn came within the wait.
    pub async fn enter(&self) -> Result<OwnedSemaphorePermit, Status> {
        match tokio::time::timeout(self.wait, Arc::clone(&self.permits).acquire_owned()).await {
            Ok(Ok(permit)) => Ok(permit),
            _ => Err(elitea_vector_index::error::busy_status(
                "too many upserts are running; retry the batch",
            )),
        }
    }
}

impl Default for UpsertGate {
    fn default() -> Self {
        Self::new(DEFAULT_MAX_PARALLEL_UPSERTS)
    }
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::{AtomicUsize, Ordering};

    use super::*;

    #[tokio::test]
    async fn twenty_callers_never_work_on_more_than_the_limit_at_once() {
        let gate = UpsertGate::with_wait(8, Duration::from_secs(30));
        let running = Arc::new(AtomicUsize::new(0));
        let peak = Arc::new(AtomicUsize::new(0));
        let mut tasks = Vec::new();
        for _ in 0..20 {
            let (gate, running, peak) = (gate.clone(), Arc::clone(&running), Arc::clone(&peak));
            tasks.push(tokio::spawn(async move {
                let _turn = gate.enter().await.expect("a turn comes");
                let now = running.fetch_add(1, Ordering::SeqCst) + 1;
                peak.fetch_max(now, Ordering::SeqCst);
                tokio::time::sleep(Duration::from_millis(20)).await;
                running.fetch_sub(1, Ordering::SeqCst);
            }));
        }
        for task in tasks {
            task.await.expect("joined");
        }
        let peak = peak.load(Ordering::SeqCst);
        assert!(peak <= 8, "{peak} batches ran at once");
        assert!(peak > 1, "the batches did not run in parallel at all");
    }

    #[tokio::test(start_paused = true)]
    async fn a_batch_that_waits_too_long_is_refused_and_a_freed_turn_is_used() {
        let gate = UpsertGate::with_wait(1, Duration::from_secs(5));
        let held = gate.enter().await.expect("the first turn");
        let refused = gate.enter().await.expect_err("no turn within the wait");
        assert_eq!(refused.code(), tonic::Code::ResourceExhausted);
        assert!(
            elitea_vector_index::error::is_busy(&refused),
            "the client repeats only the refusal that carries the busy key"
        );
        drop(held);
        drop(gate.enter().await.expect("the turn is free again"));
    }
}
