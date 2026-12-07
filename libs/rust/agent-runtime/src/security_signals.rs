//! The worker's security signals as content-free drafts, and the run-scoped
//! sink they go to (ADR-0058 section 4, "The worker path"; story E3.14,
//! #2659).
//!
//! A control that decides (the tool gate, the egress guard, the output
//! contract, the sandbox client) builds a [`SignalDraft`] and hands it to the
//! run's [`SecuritySignalSink`]. The host owns the sink: the cloud worker's
//! publisher sends each draft to Main on the output plane as a
//! `SecuritySignalV1` frame; the desktop host and every test use
//! [`NoopSink`].
//!
//! - A draft holds only enumerations ([`SignalType`], [`Disposition`],
//!   [`Confidence`]), `&'static str` labels, a destination host that passed
//!   the host grammar, a port, tool and toolkit names that passed the name
//!   grammar, and a count. No field can hold a prompt, a tool argument or
//!   result, a URL path or query, or a credential: there is no `String`
//!   field, and the bounded types refuse anything outside their grammar (the
//!   field list is pinned by a test).
//! - [`SecuritySignalSink::emit`] never waits and never fails: a signal is
//!   advisory and must never slow or fail a run. A sink that cannot take a
//!   draft counts it as dropped.
//! - The host lends the run's sink to the tool policy
//!   ([`crate::toolkits::ToolAdmissionPolicy::with_signals`]) and to the run's
//!   egress ledger ([`crate::egress::RunEgress::bind_signals`]); every tool
//!   call runs inside [`scope`], so toolkit code reaches it with [`current`]
//!   or [`emit`], the way it reaches the egress ledger. Outside any scope a
//!   draft goes nowhere (a signal is never a reason to fail closed).

use std::future::Future;
use std::sync::{Arc, OnceLock};

/// The most labels one draft carries. Main's frame takes at most 16 labels
/// with the ones it derives from the host, port, tool, toolkit and count, so
/// eight always fit.
pub const MAX_DRAFT_LABELS: usize = 8;

/// The longest label, in bytes (the ledger's label grammar).
pub const MAX_LABEL_BYTES: usize = 128;

/// The longest host, in bytes: the host becomes the label `host:{host}`,
/// which must fit [`MAX_LABEL_BYTES`].
pub const MAX_HOST_BYTES: usize = MAX_LABEL_BYTES - "host:".len();

/// The longest tool name, in bytes (it becomes the label `tool:{name}`).
pub const MAX_TOOL_NAME_BYTES: usize = MAX_LABEL_BYTES - "tool:".len();

/// The longest toolkit type, in bytes (it becomes the label
/// `toolkit:{type}`).
pub const MAX_TOOLKIT_TYPE_BYTES: usize = MAX_LABEL_BYTES - "toolkit:".len();

/// The signal types the worker may report (Main's `WorkerSignalTypes`). Main
/// refuses and counts any other type, so the worker cannot raise an
/// `access.*` or `platform.*` signal.
#[derive(Clone, Copy, Debug, Eq, Hash, Ord, PartialEq, PartialOrd)]
pub enum SignalType {
    ToolDenied,
    ToolUntrustedReadThenAct,
    ToolDefinitionChanged,
    ContentOutputContractViolation,
    EgressHostRefused,
    EgressVolumeLimit,
    SandboxResourceKill,
    SandboxViolation,
}

impl SignalType {
    /// Every type, in a fixed order (the publisher's per-type counters).
    pub const ALL: [Self; 8] = [
        Self::ToolDenied,
        Self::ToolUntrustedReadThenAct,
        Self::ToolDefinitionChanged,
        Self::ContentOutputContractViolation,
        Self::EgressHostRefused,
        Self::EgressVolumeLimit,
        Self::SandboxResourceKill,
        Self::SandboxViolation,
    ];

    /// The registry type name.
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::ToolDenied => "tool.denied",
            Self::ToolUntrustedReadThenAct => "tool.untrusted_read_then_act",
            Self::ToolDefinitionChanged => "tool.definition_changed",
            Self::ContentOutputContractViolation => "content.output_contract_violation",
            Self::EgressHostRefused => "egress.host_refused",
            Self::EgressVolumeLimit => "egress.volume_limit",
            Self::SandboxResourceKill => "sandbox.resource_kill",
            Self::SandboxViolation => "sandbox.violation",
        }
    }

    /// The type's position in [`Self::ALL`].
    #[must_use]
    pub const fn index(self) -> usize {
        match self {
            Self::ToolDenied => 0,
            Self::ToolUntrustedReadThenAct => 1,
            Self::ToolDefinitionChanged => 2,
            Self::ContentOutputContractViolation => 3,
            Self::EgressHostRefused => 4,
            Self::EgressVolumeLimit => 5,
            Self::SandboxResourceKill => 6,
            Self::SandboxViolation => 7,
        }
    }
}

/// A registry disposition: what the control did.
#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub enum Disposition {
    Blocked,
    Rejected,
    Flagged,
    ApprovalRequired,
}

impl Disposition {
    /// The registry word.
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Blocked => "blocked",
            Self::Rejected => "rejected",
            Self::Flagged => "flagged",
            Self::ApprovalRequired => "approval_required",
        }
    }
}

/// The worker's confidence word. The registry declares the confidence Main
/// stores; this one is advisory.
#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub enum Confidence {
    High,
    Medium,
    Low,
}

impl Confidence {
    /// The registry word.
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::High => "high",
            Self::Medium => "medium",
            Self::Low => "low",
        }
    }
}

/// A destination host that passed the host grammar: a DNS name (ASCII
/// letters, digits, `-` and `.`, lowercased) or an IP literal in its
/// canonical form without brackets, at most [`MAX_HOST_BYTES`]. Never a URL,
/// a path or a query.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct BoundedHost(Box<str>);

impl BoundedHost {
    /// The host, or `None` when `host` is outside the grammar.
    #[must_use]
    pub fn parse(host: &str) -> Option<Self> {
        if host.is_empty() || host.len() > MAX_HOST_BYTES {
            return None;
        }
        let literal = host
            .strip_prefix('[')
            .and_then(|rest| rest.strip_suffix(']'))
            .unwrap_or(host);
        if let Ok(address) = literal.parse::<std::net::IpAddr>() {
            return Some(Self(address.to_string().into()));
        }
        host.bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || byte == b'-' || byte == b'.')
            .then(|| Self(host.to_ascii_lowercase().into()))
    }

    /// The host.
    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

/// A tool name or toolkit type that passed the name grammar: ASCII letters,
/// digits and `_ - . :`, at most the bound it was parsed with.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct BoundedName(Box<str>);

impl BoundedName {
    /// The name, or `None` when `name` is outside the grammar or longer than
    /// `limit` bytes.
    #[must_use]
    pub fn parse(name: &str, limit: usize) -> Option<Self> {
        if name.is_empty() || name.len() > limit {
            return None;
        }
        name.bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || b"_-.:".contains(&byte))
            .then(|| Self(name.into()))
    }

    /// The name.
    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

/// Whether `label` fits the ledger's label grammar: ASCII letters, digits
/// and `_ - . : / ( ) # +`, at most [`MAX_LABEL_BYTES`].
#[must_use]
pub fn label_grammar(label: &str) -> bool {
    !label.is_empty()
        && label.len() <= MAX_LABEL_BYTES
        && label
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || b"_-.:/()#+".contains(&byte))
}

/// One security signal a control decided, before the host sends it. It can
/// only hold what the module docs list.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct SignalDraft {
    pub(crate) signal_type: SignalType,
    pub(crate) disposition: Disposition,
    pub(crate) confidence: Confidence,
    pub(crate) labels: Vec<&'static str>,
    pub(crate) host: Option<BoundedHost>,
    pub(crate) port: Option<u16>,
    pub(crate) tool_name: Option<BoundedName>,
    pub(crate) toolkit_type: Option<BoundedName>,
    pub(crate) count: u64,
    pub(crate) occurred_at_unix_millis: i64,
}

impl SignalDraft {
    /// A draft of `signal_type`, dated now (the moment the control decides).
    #[must_use]
    pub fn new(signal_type: SignalType, disposition: Disposition, confidence: Confidence) -> Self {
        Self {
            signal_type,
            disposition,
            confidence,
            labels: Vec::new(),
            host: None,
            port: None,
            tool_name: None,
            toolkit_type: None,
            count: 1,
            occurred_at_unix_millis: now_unix_millis(),
        }
    }

    /// Add a label (`reason:host-not-allowed`). A label outside the grammar,
    /// or past [`MAX_DRAFT_LABELS`], is left out.
    #[must_use]
    pub fn with_label(mut self, label: &'static str) -> Self {
        if self.labels.len() < MAX_DRAFT_LABELS && label_grammar(label) {
            self.labels.push(label);
        }
        self
    }

    /// The outbound destination of an egress signal. A host outside the host
    /// grammar is left out, and so is its port (a port without a host means
    /// nothing).
    #[must_use]
    pub fn with_destination(mut self, host: &str, port: u16) -> Self {
        self.host = BoundedHost::parse(host);
        self.port = (self.host.is_some() && port != 0).then_some(port);
        self
    }

    /// The tool and its toolkit type of a tool signal. A name outside the
    /// name grammar is left out.
    #[must_use]
    pub fn with_tool(mut self, toolkit_type: &str, tool_name: &str) -> Self {
        self.toolkit_type = BoundedName::parse(toolkit_type, MAX_TOOLKIT_TYPE_BYTES);
        self.tool_name = BoundedName::parse(tool_name, MAX_TOOL_NAME_BYTES);
        self
    }

    /// How many equal events this draft stands for (0 is read as 1).
    #[must_use]
    pub const fn with_count(mut self, count: u64) -> Self {
        self.count = if count == 0 { 1 } else { count };
        self
    }

    #[must_use]
    pub const fn signal_type(&self) -> SignalType {
        self.signal_type
    }

    #[must_use]
    pub const fn disposition(&self) -> Disposition {
        self.disposition
    }

    #[must_use]
    pub const fn confidence(&self) -> Confidence {
        self.confidence
    }

    #[must_use]
    pub fn labels(&self) -> &[&'static str] {
        &self.labels
    }

    #[must_use]
    pub fn host(&self) -> Option<&str> {
        self.host.as_ref().map(BoundedHost::as_str)
    }

    #[must_use]
    pub const fn port(&self) -> Option<u16> {
        self.port
    }

    #[must_use]
    pub fn tool_name(&self) -> Option<&str> {
        self.tool_name.as_ref().map(BoundedName::as_str)
    }

    #[must_use]
    pub fn toolkit_type(&self) -> Option<&str> {
        self.toolkit_type.as_ref().map(BoundedName::as_str)
    }

    #[must_use]
    pub const fn count(&self) -> u64 {
        self.count
    }

    #[must_use]
    pub const fn occurred_at_unix_millis(&self) -> i64 {
        self.occurred_at_unix_millis
    }
}

fn now_unix_millis() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |elapsed| {
            i64::try_from(elapsed.as_millis()).unwrap_or(i64::MAX)
        })
}

/// Where a run's drafts go. `emit` never waits and never fails: an
/// implementation that cannot take a draft drops it and counts the drop.
pub trait SecuritySignalSink: Send + Sync {
    /// Take one draft, without waiting.
    fn emit(&self, draft: SignalDraft);
}

/// The sink of a host that sends no signal (the desktop host, tests, a run
/// outside any scope): every draft is discarded.
#[derive(Clone, Copy, Debug, Default)]
pub struct NoopSink;

impl SecuritySignalSink for NoopSink {
    fn emit(&self, _draft: SignalDraft) {}
}

/// The shared [`NoopSink`].
#[must_use]
pub fn noop() -> Arc<dyn SecuritySignalSink> {
    static NOOP: OnceLock<Arc<dyn SecuritySignalSink>> = OnceLock::new();
    Arc::clone(NOOP.get_or_init(|| Arc::new(NoopSink)))
}

tokio::task_local! {
    /// The sink of the run whose tool is running.
    static CURRENT: Arc<dyn SecuritySignalSink>;
}

/// The sink in scope, or [`noop`] outside any run.
#[must_use]
pub fn current() -> Arc<dyn SecuritySignalSink> {
    CURRENT.try_with(Arc::clone).unwrap_or_else(|_| noop())
}

/// Emit `draft` to the sink in scope (nothing outside any run).
pub fn emit(draft: SignalDraft) {
    if let Ok(sink) = CURRENT.try_with(Arc::clone) {
        sink.emit(draft);
    }
}

/// Run `future` with `sink` as the run's sink.
pub async fn scope<F: Future>(sink: Arc<dyn SecuritySignalSink>, future: F) -> F::Output {
    CURRENT.scope(sink, future).await
}

/// [`scope`] for synchronous code.
pub fn scope_sync<R>(sink: Arc<dyn SecuritySignalSink>, run: impl FnOnce() -> R) -> R {
    CURRENT.sync_scope(sink, run)
}

#[cfg(test)]
#[path = "security_signals_tests.rs"]
mod tests;
