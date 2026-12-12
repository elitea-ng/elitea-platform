//! The typed refusal of one tool call, for the person's blocked notice
//! (ADR-0058 decision 10, story E6.9, #2681).
//!
//! A tool that a control refuses ends as an `AdkError`, which ADK turns into
//! the function response `{"error": "<component>.<category>: <message>"}`.
//! The event projector sees only that text, and the notice's kind must never
//! be parsed from it. So the refusal is recorded here, typed, keyed by the
//! function call id, and the projector takes it when it builds the call's
//! `agent_tool_error`:
//!
//! - the host runs every tool call of the agent inside [`call`], which
//!   names the call id and the run's [`ToolNotices`] for the controls inside
//!   it;
//! - the drafts of a tool refusal ([`crate::security_signals::tool_denied`])
//!   and of an egress refusal
//!   ([`crate::security_signals::egress_host_refused`]) note their kind on
//!   the call in progress ([`note`]), so no site gives a notice without the
//!   signal. A refusal on a task spawned without [`carry`] raises the signal
//!   but notes nothing: the call then shows its tool error without a notice;
//! - the projector takes the call's kind with [`ToolNotices::take`], and
//!   shows it only when the refusal ended the call (an error result, or a
//!   rejected approval): a call that met a refusal and still returned a
//!   result keeps that result.
//!
//! The record holds the kind and nothing else: not the tool, the host, the
//! control or the reason (they are in the signal, for administrators).
//! Outside a call nothing is recorded (the desktop host, tests).
//! The first refusal of a call wins: a tool refusal is decided before any
//! egress of the call.

use std::collections::HashMap;
use std::future::Future;
use std::sync::{Arc, Mutex, PoisonError};

/// The most calls one run keeps a refusal for before it drops new ones; a
/// refusal is taken when its call is projected, so this bounds a run whose
/// projector never reads (a test host), not a real run.
pub const MAX_PENDING_NOTICES: usize = 256;

/// The longest function call id kept, in bytes (ADK's ids are far shorter).
pub const MAX_CALL_ID_BYTES: usize = 128;

/// The kind of a tool call's refusal: the tool-level kinds of the
/// `BlockedNotice` schema.
#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub enum ToolNoticeKind {
    /// A policy refused the call (`tool.denied`).
    ToolDenied,
    /// A person rejected the call in the approval card.
    ApprovalRejected,
    /// The run's egress policy refused a host the call asked for
    /// (`egress.host_refused`).
    EgressRefused,
}

impl ToolNoticeKind {
    /// The `kind` of the `BlockedNotice` schema.
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::ToolDenied => "tool_denied",
            Self::ApprovalRejected => "approval_rejected",
            Self::EgressRefused => "egress_refused",
        }
    }
}

/// The refusals of one run's tool calls, by function call id.
#[derive(Debug, Default)]
pub struct ToolNotices(Mutex<HashMap<Box<str>, ToolNoticeKind>>);

impl ToolNotices {
    /// An empty record.
    #[must_use]
    pub fn new() -> Arc<Self> {
        Arc::new(Self::default())
    }

    /// Record `kind` for `call_id`, unless the call already has one, the id
    /// is empty or too long, or the record is full.
    pub fn record(&self, call_id: &str, kind: ToolNoticeKind) {
        if call_id.is_empty() || call_id.len() > MAX_CALL_ID_BYTES {
            return;
        }
        let mut notices = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        if notices.len() >= MAX_PENDING_NOTICES && !notices.contains_key(call_id) {
            return;
        }
        notices.entry(call_id.into()).or_insert(kind);
    }

    /// Take the refusal of `call_id`, if the call had one.
    #[must_use]
    pub fn take(&self, call_id: &str) -> Option<ToolNoticeKind> {
        self.0
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .remove(call_id)
    }
}

/// The call in progress: its id and the run's record.
struct Call {
    call_id: Box<str>,
    notices: Arc<ToolNotices>,
}

tokio::task_local! {
    /// The tool call in progress.
    static CALL: Arc<Call>;
}

/// Run one tool call, `call_id`, so that a refusal inside it is recorded in
/// `notices` for that call.
pub async fn call<F: Future>(notices: Arc<ToolNotices>, call_id: &str, future: F) -> F::Output {
    let call = Arc::new(Call {
        call_id: call_id.into(),
        notices,
    });
    CALL.scope(call, future).await
}

/// `future` under the call in progress now, for a task about to be spawned
/// (a task-local does not cross `tokio::spawn`). Outside a call it is
/// `future` as it is.
pub fn carry<F: Future>(future: F) -> impl Future<Output = F::Output> {
    let call = CALL.try_with(Arc::clone).ok();
    async move {
        match call {
            Some(call) => CALL.scope(call, future).await,
            None => future.await,
        }
    }
}

/// Record `kind` for the call in progress (nothing outside a call).
pub fn note(kind: ToolNoticeKind) {
    let _ = CALL.try_with(|call| call.notices.record(&call.call_id, kind));
}

#[cfg(test)]
#[path = "tool_notice_tests.rs"]
mod tests;
