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

/// The control that refused a tool call: the `control` label of a
/// `tool.denied` signal (ADR-0058 E3.2, #2370).
#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub enum DeniedControl {
    /// The agent's tool envelope (ADR-0050 decision 3): a call past its
    /// tool's limit.
    Envelope,
    /// The `approved_only` connector catalogue: a governed toolkit's tool
    /// that is not mapped to an approved operation, or not served.
    Catalogue,
    /// A grant: the deployment's toolkit policy (a blocked toolkit or tool)
    /// or the parent's sub-agent grant.
    Grant,
    /// The run's unattended policy: a tool a turn nobody waits on may not
    /// run.
    Unattended,
}

impl DeniedControl {
    /// Every control, in a fixed order.
    pub const ALL: [Self; 4] = [
        Self::Envelope,
        Self::Catalogue,
        Self::Grant,
        Self::Unattended,
    ];

    /// The signal label, `control:<control>`.
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Envelope => "control:envelope",
            Self::Catalogue => "control:catalogue",
            Self::Grant => "control:grant",
            Self::Unattended => "control:unattended",
        }
    }
}

/// Why a tool's definition is not the one the run may call: the `reason`
/// label of a `tool.definition_changed` signal (ADR-0058 E3.2).
#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub enum DefinitionChange {
    /// An approved MCP tool no longer matches its pin.
    PinMismatch,
    /// The model called a tool the request did not declare.
    UndeclaredCall,
}

impl DefinitionChange {
    /// The signal label, `reason:<reason>`.
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::PinMismatch => "reason:pin_mismatch",
            Self::UndeclaredCall => "reason:undeclared_call",
        }
    }
}

/// Where an output contract ended a run: the `scope` label of a
/// `content.output_contract_violation` signal (ADR-0058 E3.3, #2371).
#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub enum ContractScope {
    /// An agent's final answer.
    Agent,
    /// A pipeline LLM node's answer.
    PipelineNode,
}

impl ContractScope {
    /// The signal label, `scope:<scope>`.
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Agent => "scope:agent",
            Self::PipelineNode => "scope:pipeline_node",
        }
    }
}

/// A `tool.denied` draft: `control` refused `tool_name` of `toolkit_type`
/// (`blocked`). The names pass the name grammar or are left out; nothing of
/// the call's arguments or result is in it.
///
/// It also notes `tool_denied` on the tool call in progress, for the
/// person's blocked notice ([`crate::tool_notice`], ADR-0058 E6.9): every
/// refusal that raises the signal gives the notice.
#[must_use]
pub fn tool_denied(control: DeniedControl, toolkit_type: &str, tool_name: &str) -> SignalDraft {
    crate::tool_notice::note(crate::tool_notice::ToolNoticeKind::ToolDenied);
    SignalDraft::new(
        SignalType::ToolDenied,
        Disposition::Blocked,
        Confidence::High,
    )
    .with_label(control.label())
    .with_tool(toolkit_type, tool_name)
}

/// A `tool.definition_changed` draft (`blocked`): the tool the run would
/// call is not the one approved or declared.
#[must_use]
pub fn definition_changed(
    change: DefinitionChange,
    toolkit_type: &str,
    tool_name: &str,
) -> SignalDraft {
    SignalDraft::new(
        SignalType::ToolDefinitionChanged,
        Disposition::Blocked,
        Confidence::High,
    )
    .with_label(change.label())
    .with_tool(toolkit_type, tool_name)
}

/// A `tool.untrusted_read_then_act` draft (`approval_required`): the gate
/// asked before a call of `category` after an untrusted read.
#[must_use]
pub fn untrusted_read_then_act(
    category: crate::tool_category::ToolCategory,
    toolkit_type: &str,
    tool_name: &str,
) -> SignalDraft {
    SignalDraft::new(
        SignalType::ToolUntrustedReadThenAct,
        Disposition::ApprovalRequired,
        Confidence::Medium,
    )
    .with_label(category_label(category))
    .with_tool(toolkit_type, tool_name)
}

/// The `category` label of a tool category.
#[must_use]
pub const fn category_label(category: crate::tool_category::ToolCategory) -> &'static str {
    use crate::tool_category::ToolCategory;
    match category {
        ToolCategory::Read => "category:read",
        ToolCategory::Write => "category:write",
        ToolCategory::Delete => "category:delete",
        ToolCategory::ExternalSend => "category:external_send",
        ToolCategory::Payment => "category:payment",
        ToolCategory::CodeExecution => "category:code_execution",
    }
}

/// A `content.output_contract_violation` draft (`rejected`, the registry's
/// disposition of the type): a run or node ended on its second contract
/// failure. Only the contract type and the scope: never the answer, the
/// schema, the pattern or what failed.
#[must_use]
pub fn output_contract_violation(
    contract: crate::output_contract::ContractType,
    scope: ContractScope,
) -> SignalDraft {
    SignalDraft::new(
        SignalType::ContentOutputContractViolation,
        Disposition::Rejected,
        Confidence::Medium,
    )
    .with_label(contract.signal_label())
    .with_label(scope.label())
}

/// An `egress.host_refused` draft (`blocked`): the in-process guard refused
/// `host` on `port` with `verdict`, whose reason is the egress proxy's. The
/// host the tool asked for, never the URL, its path or its query.
///
/// It also notes `egress_refused` on the tool call in progress, for the
/// person's blocked notice ([`crate::tool_notice`], ADR-0058 E6.9).
#[must_use]
pub fn egress_host_refused(
    verdict: elitea_egress_guard::RefusalVerdict,
    host: &str,
    port: u16,
) -> SignalDraft {
    crate::tool_notice::note(crate::tool_notice::ToolNoticeKind::EgressRefused);
    SignalDraft::new(
        SignalType::EgressHostRefused,
        Disposition::Blocked,
        Confidence::High,
    )
    .with_label(verdict.signal_label())
    .with_destination(host, port)
}

/// What the sandbox stopped a job for: the `kind` label of a
/// `sandbox.resource_kill` signal (ADR-0058 E3.8, #2380).
#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub enum ResourceKill {
    /// The job reached its memory limit.
    Memory,
    /// The job ran out of time (its deadline or its hydration deadline).
    Time,
    /// The job reached its step limit (a count of steps, not time).
    Steps,
}

impl ResourceKill {
    /// The signal label, `kind:<kind>`.
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Memory => "kind:memory",
            Self::Time => "kind:time",
            Self::Steps => "kind:steps",
        }
    }
}

/// The job a sandbox signal is about: the `purpose` label of a `sandbox.*`
/// signal the worker raises (ADR-0058 E3.8, E3.9).
#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub enum SandboxPurpose {
    /// A tool's program (`run_analysis_code`).
    CodeTool,
    /// A pipeline Code node.
    CodeNode,
    /// A skill's script (`run_skill_script`).
    SkillScript,
}

impl SandboxPurpose {
    /// The signal label, `purpose:<purpose>`.
    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::CodeTool => "purpose:code_tool",
            Self::CodeNode => "purpose:code_node",
            Self::SkillScript => "purpose:skill_script",
        }
    }
}

/// The sandbox failure code of a policy kill: the supervisor saw the job end
/// by SIGSYS, the signal a kill-action seccomp profile or a runtime that
/// enforces its own policy delivers (ADR-0058 E3.9, #2381).
pub const SANDBOX_POLICY_KILL_CODE: &str = "sandbox.policy_kill";

/// The `sandbox.*` draft, if any, of a sandbox failure code, classified from
/// the code alone (never from message text): a memory or time kill is one
/// `sandbox.resource_kill` (`info`, `kind:memory`, `kind:time` or
/// `kind:steps`), a policy kill one `sandbox.violation` (`high`,
/// `reason:policy_kill`, worker confidence `low`: a program can end itself
/// with SIGSYS). Every other code, among them an ordinary
/// failed program, gives none.
#[must_use]
pub fn sandbox_failure(code: &str, purpose: SandboxPurpose) -> Option<SignalDraft> {
    let draft = match code {
        "sandbox.memory_limit" => SignalDraft::new(
            SignalType::SandboxResourceKill,
            Disposition::Blocked,
            Confidence::High,
        )
        .with_label(ResourceKill::Memory.label()),
        "sandbox.deadline_exceeded" | "sandbox.hydration_deadline_exceeded" => SignalDraft::new(
            SignalType::SandboxResourceKill,
            Disposition::Blocked,
            Confidence::High,
        )
        .with_label(ResourceKill::Time.label()),
        "sandbox.step_limit" => SignalDraft::new(
            SignalType::SandboxResourceKill,
            Disposition::Blocked,
            Confidence::High,
        )
        .with_label(ResourceKill::Steps.label()),
        // The supervisor sees that SIGSYS ended the job; it cannot tell a
        // kill-action seccomp profile from a program that sent SIGSYS to
        // itself, so the worker's confidence is low: a lead, not proof.
        SANDBOX_POLICY_KILL_CODE => SignalDraft::new(
            SignalType::SandboxViolation,
            Disposition::Blocked,
            Confidence::Low,
        )
        .with_label("reason:policy_kill"),
        _ => return None,
    };
    Some(draft.with_label(purpose.label()))
}

/// Emit the draft of a sandbox failure code (see [`sandbox_failure`]) to the
/// sink in scope; nothing for a code that is not a kill.
pub fn emit_sandbox_failure(code: &str, purpose: SandboxPurpose) {
    if let Some(draft) = sandbox_failure(code, purpose) {
        emit(draft);
    }
}

/// A sink that keeps every draft, for tests of the controls (this crate's
/// and the hosts'). It is never a production sink.
#[derive(Debug, Default)]
pub struct RecordingSink(std::sync::Mutex<Vec<SignalDraft>>);

impl RecordingSink {
    /// An empty recording.
    #[must_use]
    pub fn new() -> Arc<Self> {
        Arc::new(Self::default())
    }

    /// Every draft so far, in order.
    #[must_use]
    pub fn drafts(&self) -> Vec<SignalDraft> {
        self.0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone()
    }

    /// The drafts of `signal_type`, in order.
    #[must_use]
    pub fn of(&self, signal_type: SignalType) -> Vec<SignalDraft> {
        self.drafts()
            .into_iter()
            .filter(|draft| draft.signal_type() == signal_type)
            .collect()
    }

    /// The recording as the run's sink.
    #[must_use]
    pub fn sink(self: &Arc<Self>) -> Arc<dyn SecuritySignalSink> {
        Arc::clone(self) as Arc<dyn SecuritySignalSink>
    }
}

impl SecuritySignalSink for RecordingSink {
    fn emit(&self, draft: SignalDraft) {
        self.0
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .push(draft);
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

/// `future` under the sink in scope now, for a task about to be spawned: a
/// task-local does not cross `tokio::spawn`, so work the run hands to a task
/// of its own (a sub-agent, an owned tool call) carries the run's sink this
/// way. Outside any run it carries [`noop`].
pub fn carry<F: Future>(future: F) -> impl Future<Output = F::Output> {
    CURRENT.scope(current(), future)
}

/// [`scope`] for synchronous code.
pub fn scope_sync<R>(sink: Arc<dyn SecuritySignalSink>, run: impl FnOnce() -> R) -> R {
    CURRENT.sync_scope(sink, run)
}

#[cfg(test)]
#[path = "security_signals_tests.rs"]
mod tests;
