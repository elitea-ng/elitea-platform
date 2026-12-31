//! Keep an inner agent stream or tool future progressing while its caller
//! handles a side channel.
//!
//! A `select!` that races `inner.next()` against a side channel drops the
//! losing `next()` future, but not the inner stream: the stream stays
//! suspended wherever it was, possibly mid-transaction holding a session
//! writer row lock. If the caller then yields or forwards the side event, the
//! Runner persists it under that same lock, and the suspended stream is never
//! polled again to release it (2026-10-09 "answer card 1" self-deadlock).
//!
//! A [`DrivenTask`] polls its future inline first; only work that is still
//! pending moves to an owned task, so a lost select arm never parks it. A
//! [`DrivenEventStream`] pulls each item through one such task, in lockstep:
//! the next item is only requested when the caller asks for it, which keeps
//! the inner stream's ordering and effect timing identical to direct polling.
//! Ready work costs no task and keeps its inline scheduling.

use std::future::Future;
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::pin::Pin;
use std::task::{Context, Poll};

use adk_rust::futures::StreamExt as _;
use adk_rust::{AdkError, ErrorCategory, ErrorComponent, Event, EventStream};
use tokio::task::JoinHandle;
use tracing::Instrument as _;

type BoxedWork<T> = Pin<Box<dyn Future<Output = T> + Send + 'static>>;

tokio::task_local! {
    /// The run's trace anchor (ADR-0058 E8.21): the nearest span the trace
    /// exporter sees, set around a native run by its lifecycle. The exporter
    /// sees only the Elitea-owned targets (`diagnostics::OWNED_TARGETS`), and
    /// it finds a span's parent on the task's stack of entered spans. Work a
    /// [`DrivenTask`] moves to its own task enters only the span current when
    /// it was created, often a dependency's span the exporter does not see,
    /// so a span opened there (the model request's) would start a new trace.
    /// The moved work enters the anchor first, and carries it on.
    static TRACE_ANCHOR: tracing::Span;
}

/// Run `work` with `anchor` as the trace anchor of every [`DrivenTask`] it
/// moves to a task of its own.
pub(crate) async fn with_trace_anchor<F: Future>(anchor: tracing::Span, work: F) -> F::Output {
    TRACE_ANCHOR.scope(anchor, work).await
}

/// The trace anchor of the running work, when it has one.
fn current_trace_anchor() -> Option<tracing::Span> {
    TRACE_ANCHOR.try_with(Clone::clone).ok()
}

/// `work`, entering `anchor` before its own span, and carrying it as the
/// anchor of the tasks it moves on in turn. Without an anchor it is `work`.
fn anchored<T: Send + 'static>(anchor: Option<tracing::Span>, work: BoxedWork<T>) -> BoxedWork<T> {
    match anchor {
        Some(anchor) => Box::pin(TRACE_ANCHOR.scope(anchor.clone(), work.instrument(anchor))),
        None => work,
    }
}

enum Stage<T> {
    /// Not yet pending: polled in the caller's task.
    Inline(BoxedWork<T>),
    /// Pending once: finished on its own task.
    Owned(JoinHandle<T>),
    /// The output (or failure) was taken.
    Done,
}

/// Work the caller awaits that keeps progressing when the await is dropped.
///
/// Awaiting `&mut DrivenTask` is cancellation-safe: once the work has been
/// pending it runs on an owned task, so dropping the await leaves it running
/// and awaiting again resumes it. Dropping the `DrivenTask` aborts the task.
/// A panic, inline or on the task, fails closed with a typed error.
pub(crate) struct DrivenTask<T> {
    stage: Stage<T>,
    /// The trace anchor current at creation, for the owned task.
    anchor: Option<tracing::Span>,
}

impl<T: Send + 'static> DrivenTask<T> {
    pub(crate) fn new(work: impl Future<Output = T> + Send + 'static) -> Self {
        Self {
            stage: Stage::Inline(Box::pin(work.in_current_span())),
            anchor: current_trace_anchor(),
        }
    }

    /// Stop the work and wait until it no longer runs, so nothing it owns
    /// (channel senders, transactions) outlives this call.
    pub(crate) async fn cancel(mut self) {
        if let Stage::Owned(handle) = &mut self.stage {
            handle.abort();
            let _ = handle.await;
        }
        self.stage = Stage::Done;
    }
}

impl<T: Send + 'static> Future for DrivenTask<T> {
    type Output = adk_rust::Result<T>;

    fn poll(mut self: Pin<&mut Self>, context: &mut Context<'_>) -> Poll<Self::Output> {
        if let Stage::Inline(work) = &mut self.stage {
            match catch_unwind(AssertUnwindSafe(|| work.as_mut().poll(context))) {
                Ok(Poll::Ready(output)) => {
                    self.stage = Stage::Done;
                    return Poll::Ready(Ok(output));
                }
                Ok(Poll::Pending) => {
                    if let Stage::Inline(work) = std::mem::replace(&mut self.stage, Stage::Done) {
                        #[cfg(test)]
                        tests::SPAWNED.with(|spawned| spawned.set(spawned.get() + 1));
                        // A fan-out member's routed application channel
                        // (a task local) continues with its work (T-2A3).
                        let work: BoxedWork<T> =
                            match crate::agents::application_tools::current_member_events() {
                                Some(sender) => {
                                    Box::pin(crate::agents::application_tools::with_member_events(
                                        sender, work,
                                    ))
                                }
                                None => work,
                            };
                        // FU-291: and its nested pipeline authority.
                        let work: BoxedWork<T> =
                            match crate::agents::application_tools::current_member_tool_pipelines()
                            {
                                Some(member) => Box::pin(
                                    crate::agents::application_tools::with_member_tool_pipelines(
                                        member, work,
                                    ),
                                ),
                                None => work,
                            };
                        // ADR-0058 E3.2: and the run's security signal sink.
                        let work: BoxedWork<T> =
                            Box::pin(elitea_agent_runtime::security_signals::carry(work));
                        // ADR-0058 E6.9: and the tool call a refusal is noted on.
                        let work: BoxedWork<T> =
                            Box::pin(elitea_agent_runtime::tool_notice::carry(work));
                        // Wave C: carry enclosing fan-out runner identity and
                        // active child permit slot so nested runners behind
                        // `tokio::spawn` hand off parked keys and avoid
                        // 64-permit starvation deadlocks.
                        let work: BoxedWork<T> = Box::pin(
                            elitea_agent_runtime::graph::fanout::runner::carry_parent_hub_runner(
                                work,
                            ),
                        );
                        let work: BoxedWork<T> = Box::pin(
                            elitea_agent_runtime::graph::fanout::admission::carry_active_child_permit(
                                work,
                            ),
                        );
                        // ADR-0058 E8.21: and the run's trace anchor, so a
                        // span opened on the task stays in the run's trace.
                        let work = anchored(self.anchor.take(), work);
                        self.stage = Stage::Owned(tokio::spawn(work));
                    }
                }
                Err(_) => {
                    self.stage = Stage::Done;
                    return Poll::Ready(Err(panicked()));
                }
            }
        }
        let Stage::Owned(handle) = &mut self.stage else {
            return Poll::Ready(Err(driven_task_error()));
        };
        let joined = std::task::ready!(Pin::new(handle).poll(context));
        self.stage = Stage::Done;
        Poll::Ready(joined.map_err(|error| {
            if error.is_panic() {
                panicked()
            } else {
                driven_task_error()
            }
        }))
    }
}

impl<T> Drop for DrivenTask<T> {
    fn drop(&mut self) {
        if let Stage::Owned(handle) = &self.stage {
            handle.abort();
        }
    }
}

/// Run a store operation that opens a database transaction so the
/// transaction reaches its commit or rollback even when the caller stops
/// polling (#1534): a caller parked at a stream yield must not leave a row
/// lock idle in transaction while the same process waits for that row.
/// Dropping the call still aborts the work (and rolls back). Work that
/// panics fails as a crashed database worker (`sqlx::Error::WorkerCrashed`).
///
/// The work is boxed here, before the returned future is first polled, so
/// callers' futures do not grow by its size.
pub(crate) fn to_completion<T, E, W>(work: W) -> impl Future<Output = Result<T, E>> + Send
where
    T: Send + 'static,
    E: From<sqlx::Error> + Send + 'static,
    W: Future<Output = Result<T, E>> + Send + 'static,
{
    let task = DrivenTask::new(work);
    async move {
        task.await
            .unwrap_or_else(|_| Err(E::from(sqlx::Error::WorkerCrashed)))
    }
}

type Pull = (EventStream, Option<adk_rust::Result<Event>>);

/// An agent [`EventStream`] whose pending pulls finish on an owned task.
pub(crate) struct DrivenEventStream {
    idle: Option<EventStream>,
    pull: Option<DrivenTask<Pull>>,
}

impl DrivenEventStream {
    #[must_use]
    pub(crate) fn new(stream: EventStream) -> Self {
        Self {
            idle: Some(stream),
            pull: None,
        }
    }

    /// The next inner item, or `None` once the inner stream has ended.
    ///
    /// Cancellation-safe: a dropped call keeps its pull running, and the next
    /// call returns that pull's item. A panicked pull ends the stream with a
    /// typed error.
    pub(crate) async fn next(&mut self) -> Option<adk_rust::Result<Event>> {
        if self.pull.is_none() {
            let mut stream = self.idle.take()?;
            self.pull = Some(DrivenTask::new(async move {
                let item = stream.next().await;
                (stream, item)
            }));
        }
        let joined = self.pull.as_mut()?.await;
        self.pull = None;
        match joined {
            Ok((stream, item)) => {
                if item.is_some() {
                    self.idle = Some(stream);
                }
                item
            }
            Err(error) => Some(Err(error)),
        }
    }

    /// Stop the inner stream and wait until it is dropped, including a pull
    /// still running on its task, so nothing it owns (channel senders,
    /// transactions) outlives this call. Use it before handing back anything
    /// the inner stream could still write to.
    pub(crate) async fn cancel(mut self) {
        if let Some(pull) = self.pull.take() {
            pull.cancel().await;
        }
        self.idle = None;
    }
}

fn panicked() -> AdkError {
    tracing::error!("an agent task panicked; the execution fails closed");
    driven_task_error()
}

fn driven_task_error() -> AdkError {
    AdkError::new(
        ErrorComponent::Agent,
        ErrorCategory::Internal,
        "elitea_agent.driven_task_failed",
        "an agent task stopped before producing its result",
    )
}

#[cfg(test)]
#[path = "driven_tests.rs"]
mod tests;
