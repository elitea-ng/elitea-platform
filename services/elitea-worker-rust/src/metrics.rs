//! The worker's Prometheus series (ADR-0058 §11, E8.9).
//!
//! Served by `elitea-metrics` on `ELITEA_WORKER_METRICS_ADDR` (off, and
//! nothing bound, when it is unset). Every label is a closed enumeration and
//! every series is registered at start, so each one exists at zero from the
//! first scrape and recording is one atomic add on a pre-built handle:
//!
//! - commands claimed and claim failures, and the queue wait (stream publish
//!   time to claim) by command route (`validate`, `agent`, `index`, `other`:
//!   the delivering stream, never the command) — recorded where a verified
//!   delivery is claimed (`execution::agent_delivery` for agent commands,
//!   `execution::toolkit_delivery` for toolkit reads, configuration
//!   validations and index ingests);
//! - run duration by outcome class — the native run lifecycle
//!   (`execution::native_agent_lifecycle`), which decides the terminal;
//! - tool calls by tool class and outcome class — every tool result the
//!   native agent stream yields (`agents::runtime`);
//! - sandbox starts and failures by reason — metered once at each public
//!   submission entry point of `sandbox::client` (plain, with dependencies,
//!   whole code, compiled snapshot), so an authorization refusal or an
//!   invalid job counts as a failure too;
//! - the bytes of tool definitions each model request carries
//!   (ADR-0073, story 2), recorded where both model facades start a request
//!   (`transport::tool_surface`), so the growth of the tool surface shows in
//!   production;
//! - the `agentstate` `PostgreSQL` pool's open and idle connections
//!   (ADR-0058 E8.23), read at scrape time under the family names the Go
//!   services use (`db_pool_total_connections`, `db_pool_idle_connections`)
//!   with the one label `pool="agentstate"`. No sample is written before
//!   bootstrap attaches the pool. The connections in use are read as the
//!   difference (`db_pool_acquired_connections`), and the time a session or
//!   checkpoint transaction waited for a free connection is a histogram
//!   (`db_pool_acquire_wait_seconds`, ADR-0074 S2a).
//!
//! No series carries a user, project, run, execution, tenant or agent: the
//! registry refuses those label names (`elitea_metrics::FORBIDDEN_LABELS`).

use std::cell::Cell;
use std::future::Future;
use std::net::SocketAddr;
use std::pin::Pin;
use std::sync::{Arc, OnceLock};
use std::time::{Duration, Instant};

use elitea_metrics::{Counter, DURATION_SECONDS_BUCKETS, Histogram, Registry};

use crate::protocol::output::RuntimeFailureKind;
use crate::sandbox::client::SandboxCallError;

/// The listener address, `ip:port`. Unset or empty: no listener.
pub const METRICS_ADDR_ENV: &str = "ELITEA_WORKER_METRICS_ADDR";

/// How a run, or a tool call, ended. Anything not named maps to `other`.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum OutcomeClass {
    Ok,
    Failed,
    Cancelled,
    Timeout,
    Refused,
    Other,
}

impl OutcomeClass {
    pub const ALL: [Self; 6] = [
        Self::Ok,
        Self::Failed,
        Self::Cancelled,
        Self::Timeout,
        Self::Refused,
        Self::Other,
    ];

    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Ok => "ok",
            Self::Failed => "failed",
            Self::Cancelled => "cancelled",
            Self::Timeout => "timeout",
            Self::Refused => "refused",
            Self::Other => "other",
        }
    }

    const fn index(self) -> usize {
        self as usize
    }
}

/// The kind of tool a call went to; never the tool's own name.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ToolClass {
    Builtin,
    Toolkit,
    Code,
    Mcp,
    Other,
}

impl ToolClass {
    pub const ALL: [Self; 5] = [
        Self::Builtin,
        Self::Toolkit,
        Self::Code,
        Self::Mcp,
        Self::Other,
    ];

    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Builtin => "builtin",
            Self::Toolkit => "toolkit",
            Self::Code => "code",
            Self::Mcp => "mcp",
            Self::Other => "other",
        }
    }

    const fn index(self) -> usize {
        self as usize
    }
}

/// The command route a claim came through: the delivering stream's route
/// token (`transport::command_bus::route_token`), a closed set. A stream
/// outside the contract maps to `other`.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum CommandRoute {
    Validate,
    Agent,
    Index,
    Other,
}

impl CommandRoute {
    pub const ALL: [Self; 4] = [Self::Validate, Self::Agent, Self::Index, Self::Other];

    /// The route of a route token (`DeliveryCoordinates::route`); `None` or
    /// an unknown token is `other`.
    #[must_use]
    pub fn from_token(token: Option<&str>) -> Self {
        match token {
            Some("validate") => Self::Validate,
            Some("agent") => Self::Agent,
            Some("index") => Self::Index,
            _ => Self::Other,
        }
    }

    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Validate => "validate",
            Self::Agent => "agent",
            Self::Index => "index",
            Self::Other => "other",
        }
    }

    const fn index(self) -> usize {
        self as usize
    }
}

/// Why a sandbox submission failed, from the submission's own error.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum SandboxFailure {
    Invalid,
    Authorization,
    Rejected,
    DeadlineExceeded,
    Unavailable,
    ResourceExhausted,
    PermissionDenied,
    FailedPrecondition,
    InvalidReceipt,
    Other,
}

impl SandboxFailure {
    pub const ALL: [Self; 10] = [
        Self::Invalid,
        Self::Authorization,
        Self::Rejected,
        Self::DeadlineExceeded,
        Self::Unavailable,
        Self::ResourceExhausted,
        Self::PermissionDenied,
        Self::FailedPrecondition,
        Self::InvalidReceipt,
        Self::Other,
    ];

    /// The gRPC status this reason mirrors (a failed submission's status),
    /// if it is one.
    const fn status(self) -> Option<tonic::Code> {
        match self {
            Self::DeadlineExceeded => Some(tonic::Code::DeadlineExceeded),
            Self::Unavailable => Some(tonic::Code::Unavailable),
            Self::ResourceExhausted => Some(tonic::Code::ResourceExhausted),
            Self::PermissionDenied => Some(tonic::Code::PermissionDenied),
            Self::FailedPrecondition => Some(tonic::Code::FailedPrecondition),
            _ => None,
        }
    }

    /// The `reason` label value. A reason that mirrors a gRPC status is
    /// labelled with that status's own name (tonic's `Code`, in snake case:
    /// `deadline_exceeded`), so the label cannot drift from the status, and
    /// it is a metric label value, not a fault code. Named `label`, not
    /// `as_str`, because it builds an owned `String` (Rust's `as_` prefix is
    /// for free borrowed views, like the other enums' `as_str`).
    #[must_use]
    pub fn label(self) -> String {
        if let Some(code) = self.status() {
            return snake_case(&format!("{code:?}"));
        }
        match self {
            Self::Invalid => "invalid",
            Self::Authorization => "authorization",
            Self::Rejected => "rejected",
            Self::InvalidReceipt => "invalid_receipt",
            _ => "other",
        }
        .to_owned()
    }

    const fn index(self) -> usize {
        self as usize
    }
}

const OUTCOME_LABEL: &[&str] = &["outcome"];
const TOOL_LABELS: &[&str] = &["tool_class", "outcome"];
const REASON_LABEL: &[&str] = &["reason"];

/// Why a run sends every tool definition from then on: the closed list of the
/// `reason` label of `elitea_worker_tool_surface_fallbacks_total`.
pub const TOOL_SURFACE_FALLBACK_REASONS: [&str; 3] =
    ["call_tool_refused", "written_as_text", "definitions_read"];
const POOL_LABEL: &[&str] = &["pool"];
const ROUTE_LABEL: &[&str] = &["route"];

/// Histogram bounds for the bytes of tool definitions in one model request:
/// from nothing to 256 KiB. The all-modules agent sends about 43 KB.
const TOOL_DEFINITION_BYTES_BUCKETS: &[f64] = &[
    1_000.0, 2_000.0, 4_000.0, 8_000.0, 16_000.0, 32_000.0, 48_000.0, 64_000.0, 128_000.0,
    262_144.0,
];

/// Histogram bounds for the text bytes of one gathered output frame, up to the
/// largest `output_delta_flush_bytes`.
const OUTPUT_BATCH_BYTES_BUCKETS: &[f64] = &[
    16.0, 64.0, 256.0, 512.0, 1_024.0, 2_048.0, 4_096.0, 8_192.0, 16_384.0,
];

/// The pool label value of the worker's `agentstate` pool.
pub const AGENTSTATE_POOL: &str = "agentstate";

/// Every worker series, with its pre-built handles.
pub struct WorkerMetrics {
    registry: Arc<Registry>,
    commands_claimed: Counter,
    claim_failures: Counter,
    terminal_recoveries_abandoned: Counter,
    queue_wait: Vec<Histogram>,
    run_duration: Vec<Histogram>,
    tool_calls: Vec<Counter>,
    sandbox_starts: Counter,
    sandbox_failures: Vec<Counter>,
    tool_definition_bytes: Histogram,
    thinking_retries: Counter,
    tool_surface_fallbacks: Vec<Counter>,
    agentstate_pool: Arc<OnceLock<sqlx::PgPool>>,
    pool_acquire_wait: Histogram,
    output_batches: Counter,
    output_batch_bytes: Histogram,
    spool_fsyncs: Counter,
}

/// Histogram bounds for the time a transaction waits for a pooled connection:
/// a free connection answers in well under a millisecond, a saturated pool
/// shows in the tail up to the acquire timeout.
const POOL_ACQUIRE_WAIT_BUCKETS: &[f64] = &[
    0.000_5, 0.001, 0.005, 0.025, 0.1, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0,
];

/// The two counters of deliveries that went wrong: a failed claim and an
/// abandoned terminal recovery (#3945).
fn delivery_failure_counters(registry: &mut Registry) -> (Counter, Counter) {
    let claim_failures = registry.counter(
        "elitea_worker_command_claim_failures_total",
        "Claims of a verified agent command that failed (the delivery is retried).",
        &[],
        &[],
    );
    let terminal_recoveries_abandoned = registry.counter(
            "elitea_worker_terminal_recoveries_abandoned_total",
            "Agent commands the worker abandoned because elitea-main refused their terminal output on every delivery up to the bound, in an answer that is not retryable.",
            &[],
            &[],
        );
    (claim_failures, terminal_recoveries_abandoned)
}

fn tool_definition_bytes_histogram(registry: &mut Registry) -> Histogram {
    registry.histogram(
        "elitea_worker_model_request_tool_definition_bytes",
        "Bytes of the tool definitions each model request carries (name, description and argument schema of every tool sent), plus the bytes of the tool index in its instructions.",
        TOOL_DEFINITION_BYTES_BUCKETS,
        &[],
        &[],
    )
}

fn pool_acquire_wait_histogram(registry: &mut Registry) -> Histogram {
    registry.histogram(
        "db_pool_acquire_wait_seconds",
        "Time a transaction waited for a free connection of the pool.",
        POOL_ACQUIRE_WAIT_BUCKETS,
        POOL_LABEL,
        &[AGENTSTATE_POOL],
    )
}

/// The `agentstate` pool's connection gauges, empty until a pool is attached.
fn agentstate_pool_gauges(registry: &mut Registry) -> Arc<OnceLock<sqlx::PgPool>> {
    let agentstate_pool: Arc<OnceLock<sqlx::PgPool>> = Arc::new(OnceLock::new());
    let pool = Arc::clone(&agentstate_pool);
    registry.gauge_fn(
        "db_pool_total_connections",
        "Open connections of the pool: acquired, idle and being opened.",
        POOL_LABEL,
        &[AGENTSTATE_POOL],
        Arc::new(move || pool.get().map(|pool| f64::from(pool.size()))),
    );
    let pool = Arc::clone(&agentstate_pool);
    registry.gauge_fn(
        "db_pool_idle_connections",
        "Idle connections of the pool.",
        POOL_LABEL,
        &[AGENTSTATE_POOL],
        Arc::new(move || {
            pool.get()
                .and_then(|pool| u32::try_from(pool.num_idle()).ok())
                .map(f64::from)
        }),
    );
    let pool = Arc::clone(&agentstate_pool);
    registry.gauge_fn(
        "db_pool_acquired_connections",
        "Connections of the pool in use: open minus idle.",
        POOL_LABEL,
        &[AGENTSTATE_POOL],
        Arc::new(move || {
            pool.get().map(|pool| {
                let idle = u32::try_from(pool.num_idle()).unwrap_or(u32::MAX);
                f64::from(pool.size().saturating_sub(idle))
            })
        }),
    );
    agentstate_pool
}

fn thinking_retries_counter(registry: &mut Registry) -> Counter {
    registry.counter(
        "elitea_worker_model_thinking_retries_total",
        "Model requests sent a second time without thinking blocks, because the provider refused the thinking of an earlier answer as bound to a different conversation.",
        &[],
        &[],
    )
}

/// The series of the streamed text: gathered frames, their text bytes, and the
/// syncs of the output spool (#4841).
fn output_series(registry: &mut Registry) -> (Counter, Histogram, Counter) {
    let batches = registry.counter(
        "elitea_worker_output_batches_total",
        "Output frames that carry the streamed text of a model turn, one per gathered batch of deltas (one frame per delta when batching is off).",
        &[],
        &[],
    );
    let bytes = registry.histogram(
        "elitea_worker_output_batch_bytes",
        "Text bytes of each output frame that carries streamed model text.",
        OUTPUT_BATCH_BYTES_BUCKETS,
        &[],
        &[],
    );
    let fsyncs = registry.counter(
        "elitea_worker_spool_fsync_total",
        "Syncs of the encrypted output spool to disk: a frame file or a directory.",
        &[],
        &[],
    );
    (batches, bytes, fsyncs)
}

impl Default for WorkerMetrics {
    fn default() -> Self {
        Self::new()
    }
}

impl WorkerMetrics {
    #[must_use]
    pub fn new() -> Self {
        let mut registry = Registry::new();
        let commands_claimed = registry.counter(
            "elitea_worker_commands_claimed_total",
            "Verified commands this worker claimed: agent runs, toolkit reads, configuration validations and index ingests (accepted claims; a redelivery routed to retry or recovery is not a claim).",
            &[],
            &[],
        );
        let (claim_failures, terminal_recoveries_abandoned) =
            delivery_failure_counters(&mut registry);
        let queue_wait = CommandRoute::ALL
            .iter()
            .map(|route| {
                registry.histogram(
                    "elitea_worker_command_queue_wait_seconds",
                    "Time from the command's publication on the stream to its claim, by command route (validate, agent, index; other for a stream outside the contract).",
                    DURATION_SECONDS_BUCKETS,
                    ROUTE_LABEL,
                    &[route.as_str()],
                )
            })
            .collect();
        let run_duration = OutcomeClass::ALL
            .iter()
            .map(|outcome| {
                registry.histogram(
                    "elitea_worker_run_duration_seconds",
                    "Duration of a native run, from its start to its terminal, by outcome class.",
                    DURATION_SECONDS_BUCKETS,
                    OUTCOME_LABEL,
                    &[outcome.as_str()],
                )
            })
            .collect();
        let mut tool_calls = Vec::with_capacity(ToolClass::ALL.len() * OutcomeClass::ALL.len());
        for tool in ToolClass::ALL {
            for outcome in OutcomeClass::ALL {
                tool_calls.push(registry.counter(
                    "elitea_worker_tool_calls_total",
                    "Tool calls of native runs, by tool class and outcome class. Toolkit and MCP tools have their own classes; a tool whose origin is unknown counts as tool_class=\"other\"; a tool result is ok or failed.",
                    TOOL_LABELS,
                    &[tool.as_str(), outcome.as_str()],
                ));
            }
        }
        let sandbox_starts = registry.counter(
            "elitea_worker_sandbox_starts_total",
            "Code sandbox jobs this worker submitted to a supervisor.",
            &[],
            &[],
        );
        let sandbox_failures = SandboxFailure::ALL
            .iter()
            .map(|reason| {
                registry.counter(
                    "elitea_worker_sandbox_failures_total",
                    "Code sandbox submissions that failed, by reason.",
                    REASON_LABEL,
                    &[reason.label().as_str()],
                )
            })
            .collect();
        let tool_definition_bytes = tool_definition_bytes_histogram(&mut registry);
        let tool_surface_fallbacks = TOOL_SURFACE_FALLBACK_REASONS
            .iter()
            .map(|reason| {
                registry.counter(
                    "elitea_worker_tool_surface_fallbacks_total",
                    "Runs that sent every tool definition from then on, by the reason.",
                    REASON_LABEL,
                    &[*reason],
                )
            })
            .collect();
        let thinking_retries = thinking_retries_counter(&mut registry);
        let agentstate_pool = agentstate_pool_gauges(&mut registry);
        let pool_acquire_wait = pool_acquire_wait_histogram(&mut registry);
        let (output_batches, output_batch_bytes, spool_fsyncs) = output_series(&mut registry);
        Self {
            registry: Arc::new(registry),
            commands_claimed,
            claim_failures,
            terminal_recoveries_abandoned,
            queue_wait,
            run_duration,
            tool_calls,
            sandbox_starts,
            sandbox_failures,
            tool_definition_bytes,
            thinking_retries,
            tool_surface_fallbacks,
            agentstate_pool,
            pool_acquire_wait,
            output_batches,
            output_batch_bytes,
            spool_fsyncs,
        }
    }

    /// One output frame carrying `text_bytes` of streamed model text went out.
    pub fn output_batch(&self, text_bytes: usize) {
        self.output_batches.inc();
        self.output_batch_bytes
            .observe(f64::from(u32::try_from(text_bytes).unwrap_or(u32::MAX)));
    }

    /// The output spool synced a frame file or a directory to disk.
    pub fn spool_fsync(&self) {
        self.spool_fsyncs.inc();
    }

    /// A transaction of the `agentstate` pool waited `waited` for a free
    /// connection.
    pub fn agentstate_acquire_waited(&self, waited: Duration) {
        self.pool_acquire_wait.observe_duration(waited);
    }

    /// Export the `agentstate` pool's connection gauges. The first pool
    /// attached is kept; a later call changes nothing.
    pub fn attach_agentstate_pool(&self, pool: &sqlx::PgPool) {
        let _ = self.agentstate_pool.set(pool.clone());
    }

    /// The registry the listener serves.
    #[must_use]
    pub fn registry(&self) -> &Arc<Registry> {
        &self.registry
    }

    /// A claim of a command of `route` succeeded, `queue_wait` after the
    /// command was published.
    pub fn command_claimed(&self, route: CommandRoute, queue_wait: Option<Duration>) {
        self.commands_claimed.inc();
        if let (Some(wait), Some(histogram)) = (queue_wait, self.queue_wait.get(route.index())) {
            histogram.observe_duration(wait);
        }
    }

    /// A claim failed.
    pub fn claim_failed(&self) {
        self.claim_failures.inc();
    }

    /// A command's terminal recovery was abandoned (#3945).
    pub fn terminal_recovery_abandoned(&self) {
        self.terminal_recoveries_abandoned.inc();
    }

    /// A run reached its terminal.
    pub fn run_finished(&self, outcome: OutcomeClass, duration: Duration) {
        if let Some(histogram) = self.run_duration.get(outcome.index()) {
            histogram.observe_duration(duration);
        }
    }

    /// A tool call returned.
    pub fn tool_call(&self, tool: ToolClass, outcome: OutcomeClass) {
        let index = tool.index() * OutcomeClass::ALL.len() + outcome.index();
        if let Some(counter) = self.tool_calls.get(index) {
            counter.inc();
        }
    }

    /// A run fell back to sending every tool definition, for one of the
    /// reasons of [`TOOL_SURFACE_FALLBACK_REASONS`] (any other is not counted).
    pub fn tool_surface_fallback(&self, reason: &str) {
        if let Some(index) = TOOL_SURFACE_FALLBACK_REASONS
            .iter()
            .position(|known| *known == reason)
        {
            self.tool_surface_fallbacks[index].inc();
        }
    }

    /// A model request was sent again without thinking blocks.
    pub fn model_thinking_retry(&self) {
        self.thinking_retries.inc();
    }

    /// A model request went out carrying `bytes` of tool definitions.
    pub fn model_request_tools(&self, bytes: usize) {
        self.tool_definition_bytes
            .observe(f64::from(u32::try_from(bytes).unwrap_or(u32::MAX)));
    }

    /// A sandbox job was submitted.
    pub fn sandbox_started(&self) {
        self.sandbox_starts.inc();
    }

    /// A sandbox submission failed.
    pub fn sandbox_failed(&self, reason: SandboxFailure) {
        if let Some(counter) = self.sandbox_failures.get(reason.index()) {
            counter.inc();
        }
    }
}

static GLOBAL: OnceLock<WorkerMetrics> = OnceLock::new();

/// The process's series. Recording is cheap whether or not a listener runs.
#[must_use]
pub fn global() -> &'static WorkerMetrics {
    GLOBAL.get_or_init(WorkerMetrics::new)
}

/// Start the listener on `address` for `metrics`. `None` or an empty address:
/// no listener, nothing bound.
///
/// # Errors
///
/// Returns the parse or bind error of the address.
pub async fn start(
    address: Option<&str>,
    metrics: &WorkerMetrics,
) -> std::io::Result<Option<(SocketAddr, tokio::task::JoinHandle<()>)>> {
    let Some(address) = address.map(str::trim).filter(|address| !address.is_empty()) else {
        return Ok(None);
    };
    let listener = elitea_metrics::bind(address).await?;
    let local = listener.local_addr()?;
    let task = tokio::spawn(elitea_metrics::serve(
        listener,
        Arc::clone(metrics.registry()),
    ));
    Ok(Some((local, task)))
}

/// Start the process's listener from `ELITEA_WORKER_METRICS_ADDR`. A bad or
/// busy address is logged and the worker serves on without metrics: the
/// series are an operator's view, never a reason to stop taking work.
pub(crate) async fn start_from_env() {
    let address = std::env::var(METRICS_ADDR_ENV).ok();
    match start(address.as_deref(), global()).await {
        Ok(Some((local, _task))) => {
            tracing::info!(event = "worker_metrics_listener_started", address = %local);
        }
        Ok(None) => {}
        Err(error) => {
            tracing::error!(
                event = "worker_metrics_listener_failed",
                reason = ?error.kind(),
                "the metrics listener did not start; the worker serves without it"
            );
        }
    }
}

/// The queue wait of a delivery: now minus the stream's publish timestamp in
/// its `JetStream` ack subject (`$JS.ACK.<stream>.<consumer>.<delivered>.
/// <stream seq>.<consumer seq>.<timestamp ns>.<pending>`, with an optional
/// domain and account hash in front). `None` when the subject has no
/// readable timestamp; zero when the clocks disagree.
#[must_use]
pub fn queue_wait_from_reply(reply: &str, now_unix_millis: i64) -> Option<Duration> {
    let tokens = reply
        .strip_prefix("$JS.ACK.")?
        .split('.')
        .collect::<Vec<_>>();
    let offset = match tokens.len() {
        7 => 0,
        9 | 10 => 2,
        _ => return None,
    };
    let published_nanos: u64 = tokens.get(offset + 5)?.parse().ok()?;
    let now_nanos = u64::try_from(now_unix_millis)
        .ok()?
        .checked_mul(1_000_000)?;
    Some(Duration::from_nanos(
        now_nanos.saturating_sub(published_nanos),
    ))
}

/// What one claim RPC means for the claim series.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(crate) enum ClaimRecord {
    /// Main accepted the claim: this worker now runs the command.
    Accepted,
    /// Main answered with another decision (retry later, an active lease,
    /// recovery, a terminal ack): a redelivery, not a claim. Not counted.
    NotAClaim,
    /// The claim RPC failed; the delivery is retried.
    Failed,
}

/// Classify a claim RPC's result: `accepted` says whether its decision is the
/// accepting one.
pub(crate) fn claim_record<T, E>(result: &Result<T, E>, accepted: fn(&T) -> bool) -> ClaimRecord {
    match result {
        Ok(decision) if accepted(decision) => ClaimRecord::Accepted,
        Ok(_) => ClaimRecord::NotAClaim,
        Err(_) => ClaimRecord::Failed,
    }
}

impl WorkerMetrics {
    /// Record one claim RPC of the delivery of `route` whose ack subject is
    /// `reply`. Only an accepted claim counts and observes the queue wait, so
    /// a redelivered command is neither a second claim nor a second wait.
    pub(crate) fn record_claim(
        &self,
        record: ClaimRecord,
        route: CommandRoute,
        reply: &str,
        now_unix_millis: i64,
    ) {
        match record {
            ClaimRecord::Accepted => {
                self.command_claimed(route, queue_wait_from_reply(reply, now_unix_millis));
            }
            ClaimRecord::NotAClaim => {}
            ClaimRecord::Failed => self.claim_failed(),
        }
    }
}

/// Record one claim RPC on the process-wide metrics; `route` is the
/// delivering stream's route token (`DeliveryCoordinates::route`).
pub(crate) fn record_claim(
    record: ClaimRecord,
    route: Option<&str>,
    reply: &str,
    now_unix_millis: i64,
) {
    global().record_claim(
        record,
        CommandRoute::from_token(route),
        reply,
        now_unix_millis,
    );
}

/// Meter one sandbox submission: a start, and a failure by reason when it
/// fails (ADR-0058 E8.9). Each public submission entry point wraps itself in
/// this exactly once.
///
/// The submission comes boxed, so this wrapper (and the one below) holds a
/// pointer, never a copy of the submission future: a debug build would
/// otherwise keep several copies of it on the stack while it is built, inside
/// recursive sub-agent and pipeline execution with a bounded stack.
pub(crate) async fn meter_sandbox<T, F>(submission: Pin<Box<F>>) -> Result<T, SandboxCallError>
where
    F: Future<Output = Result<T, SandboxCallError>> + ?Sized,
{
    meter_sandbox_on(global(), submission).await
}

async fn meter_sandbox_on<T, F>(
    metrics: &WorkerMetrics,
    submission: Pin<Box<F>>,
) -> Result<T, SandboxCallError>
where
    F: Future<Output = Result<T, SandboxCallError>> + ?Sized,
{
    metrics.sandbox_started();
    let result = submission.await;
    if let Err(error) = &result {
        metrics.sandbox_failed(sandbox_failure(error));
    }
    result
}

/// The most tool names the served-tool table keeps. A name past the limit
/// reads as `other`; the label set stays closed either way.
const MAX_SERVED_TOOL_NAMES: usize = 4096;

fn served_tools() -> &'static std::sync::Mutex<std::collections::BTreeMap<Box<str>, ToolClass>> {
    static SERVED: OnceLock<std::sync::Mutex<std::collections::BTreeMap<Box<str>, ToolClass>>> =
        OnceLock::new();
    SERVED.get_or_init(Default::default)
}

/// Remember that a toolkit or MCP toolset serves `name`. Toolkit and MCP
/// tools carry operator-chosen names, so this is the only way to tell them
/// from each other; the metric label is the class, never the name. A name
/// both kinds serve reads as the kind that listed it last.
pub(crate) fn note_served_tool(class: ToolClass, name: &str) {
    if !matches!(class, ToolClass::Toolkit | ToolClass::Mcp) {
        return;
    }
    let Ok(mut served) = served_tools().lock() else {
        return;
    };
    if served.len() < MAX_SERVED_TOOL_NAMES || served.contains_key(name) {
        served.insert(name.into(), class);
    }
}

/// The class of a tool: the names the worker itself serves, then the names a
/// toolkit or MCP toolset listed (`note_served_tool`), else `other`.
#[must_use]
pub fn tool_class(name: &str) -> ToolClass {
    const BUILTIN: &[&str] = &[
        crate::agents::internal_tools::ASK_USER_TOOL_NAME,
        crate::agents::internal_tools::SKILLS_BUILDER_TOOL_NAME,
        crate::agents::internal_tools::PROJECT_CONTEXT_BUILDER_TOOL_NAME,
        crate::agents::internal_tools::DATA_ANALYSIS_TOOL_NAME,
        crate::agents::internal_tools::IMAGE_GENERATION_TOOL_NAME,
        crate::agents::internal_tools::PLANNER_TOOL_NAME,
        crate::agents::internal_tools::LAZY_TOOLS_TOOL_NAME,
        crate::agents::internal_tools::ATTACHMENTS_TOOL_NAME,
        crate::agents::internal_tools::SUBAGENTS_TOOL_NAME,
    ];
    if name == "run_code" || name == crate::agents::internal_tools::CODE_SANDBOX_TOOL_NAME {
        ToolClass::Code
    } else if BUILTIN.contains(&name) {
        ToolClass::Builtin
    } else {
        served_tools()
            .lock()
            .ok()
            .and_then(|served| served.get(name).copied())
            .unwrap_or(ToolClass::Other)
    }
}

/// The outcome of one tool result: an object with an `error` member failed.
#[must_use]
pub fn tool_outcome(response: &serde_json::Value) -> OutcomeClass {
    if response
        .as_object()
        .is_some_and(|object| object.contains_key("error"))
    {
        OutcomeClass::Failed
    } else {
        OutcomeClass::Ok
    }
}

/// Count the tool results of one agent event.
pub(crate) fn observe_tool_results(event: &adk_rust::Event) {
    for result in event.tool_results() {
        global().tool_call(tool_class(result.name), tool_outcome(result.response));
    }
}

/// The outcome class of a run's terminal: no failure is `ok`; a stop is
/// `cancelled`; the deadline `timeout`; a request the worker refuses before
/// any model call (an unsupported capability, invalid input, a limit, a
/// broken composition) `refused`; every other failure `failed`.
pub(crate) fn run_outcome(failure: Option<RuntimeFailureKind>) -> OutcomeClass {
    match failure {
        None => OutcomeClass::Ok,
        Some(RuntimeFailureKind::Cancelled) => OutcomeClass::Cancelled,
        Some(RuntimeFailureKind::DeadlineExceeded) => OutcomeClass::Timeout,
        Some(kind) if refused(kind) => OutcomeClass::Refused,
        Some(_) => OutcomeClass::Failed,
    }
}

fn refused(kind: RuntimeFailureKind) -> bool {
    matches!(
        kind,
        RuntimeFailureKind::UnsupportedCapability
            | RuntimeFailureKind::IncompatibleVersion
            | RuntimeFailureKind::InvalidInput
            | RuntimeFailureKind::ExecutionInputLimit
            | RuntimeFailureKind::ExecutionInputFieldLimit(_)
            | RuntimeFailureKind::PipelineInputInvalid
            | RuntimeFailureKind::PipelineChildInputTypeInvalid
            | RuntimeFailureKind::PipelineNodeTypeNotAvailable
            | RuntimeFailureKind::ApplicationCompositionInvalid
            | RuntimeFailureKind::ApplicationCompositionTooLarge
            | RuntimeFailureKind::PipelineInputLimit
            | RuntimeFailureKind::PipelinePromptLimit
            | RuntimeFailureKind::PipelineDefinitionInvalid
    )
}

/// `DeadlineExceeded` -> `deadline_exceeded`.
fn snake_case(name: &str) -> String {
    let mut out = String::with_capacity(name.len() + 4);
    for (i, ch) in name.chars().enumerate() {
        if ch.is_ascii_uppercase() {
            if i > 0 {
                out.push('_');
            }
            out.push(ch.to_ascii_lowercase());
        } else {
            out.push(ch);
        }
    }
    out
}

/// The reason label of a failed sandbox submission.
#[must_use]
pub fn sandbox_failure(error: &SandboxCallError) -> SandboxFailure {
    use tonic::Code;
    match error {
        SandboxCallError::Invalid => SandboxFailure::Invalid,
        SandboxCallError::Authorization(_) => SandboxFailure::Authorization,
        SandboxCallError::Rejected => SandboxFailure::Rejected,
        SandboxCallError::InvalidReceipt => SandboxFailure::InvalidReceipt,
        SandboxCallError::Submission { code, .. } => match code {
            Code::DeadlineExceeded => SandboxFailure::DeadlineExceeded,
            Code::Unavailable => SandboxFailure::Unavailable,
            Code::ResourceExhausted => SandboxFailure::ResourceExhausted,
            Code::PermissionDenied | Code::Unauthenticated => SandboxFailure::PermissionDenied,
            Code::FailedPrecondition => SandboxFailure::FailedPrecondition,
            _ => SandboxFailure::Other,
        },
    }
}

tokio::task_local! {
    static RUN_OUTCOME: Cell<OutcomeClass>;
}

/// Note the outcome class of the run being timed by [`time_run`]. Outside a
/// timed run it does nothing.
pub(crate) fn note_run_outcome(outcome: OutcomeClass) {
    let _ = RUN_OUTCOME.try_with(|cell| cell.set(outcome));
}

/// Await one native run and record its duration under the outcome class the
/// lifecycle noted (`other` when it noted none: a run closed for recovery).
/// A run whose future is dropped before it ends (worker shutdown, an aborted
/// task) is recorded too, as `other`, so every timed run is counted once.
///
/// The run comes boxed, so the timer holds a pointer, never a copy of the run
/// future: runs nest (a sub-agent, a pipeline) on a bounded stack.
pub(crate) async fn time_run<F: Future + ?Sized>(run: Pin<Box<F>>) -> F::Output {
    time_run_on(global(), run).await
}

async fn time_run_on<F: Future + ?Sized>(metrics: &WorkerMetrics, run: Pin<Box<F>>) -> F::Output {
    let mut guard = RunTimer {
        metrics,
        started: Instant::now(),
        outcome: None,
    };
    let (output, outcome) = RUN_OUTCOME
        .scope(Cell::new(OutcomeClass::Other), async move {
            let output = run.await;
            let outcome = RUN_OUTCOME
                .try_with(Cell::get)
                .unwrap_or(OutcomeClass::Other);
            (output, outcome)
        })
        .await;
    guard.outcome = Some(outcome);
    output
}

/// Records the timed run when it is dropped: under the noted outcome when the
/// run ended, as `other` when its future was dropped first.
struct RunTimer<'a> {
    metrics: &'a WorkerMetrics,
    started: Instant,
    outcome: Option<OutcomeClass>,
}

impl Drop for RunTimer<'_> {
    fn drop(&mut self) {
        self.metrics.run_finished(
            self.outcome.unwrap_or(OutcomeClass::Other),
            self.started.elapsed(),
        );
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn queue_wait_reads_the_ack_timestamp() {
        let reply = "$JS.ACK.ELITEA_RT.worker-d.1.42.7.1700000000000000000.0";
        assert_eq!(
            queue_wait_from_reply(reply, 1_700_000_002_500),
            Some(Duration::from_millis(2_500))
        );
        let domain = "$JS.ACK.hub.ACCHASH.ELITEA_RT.worker-d.1.42.7.1700000000000000000.0.rand";
        assert_eq!(
            queue_wait_from_reply(domain, 1_700_000_001_000),
            Some(Duration::from_secs(1))
        );
        // A publish time ahead of this clock is zero, not a negative wait.
        assert_eq!(
            queue_wait_from_reply(reply, 1_699_999_999_000),
            Some(Duration::ZERO)
        );
        assert_eq!(queue_wait_from_reply("$JS.ACK.a.b.1.2", 1), None);
        assert_eq!(queue_wait_from_reply("_INBOX.x", 1), None);
        assert_eq!(queue_wait_from_reply(reply, -1), None);
    }

    #[test]
    fn run_outcomes_are_closed() {
        assert_eq!(run_outcome(None), OutcomeClass::Ok);
        assert_eq!(
            run_outcome(Some(RuntimeFailureKind::Cancelled)),
            OutcomeClass::Cancelled
        );
        assert_eq!(
            run_outcome(Some(RuntimeFailureKind::DeadlineExceeded)),
            OutcomeClass::Timeout
        );
        assert_eq!(
            run_outcome(Some(RuntimeFailureKind::InvalidInput)),
            OutcomeClass::Refused
        );
        assert_eq!(
            run_outcome(Some(RuntimeFailureKind::PipelineToolFailed)),
            OutcomeClass::Failed
        );
    }

    #[test]
    fn tools_classify_by_served_names_only() {
        assert_eq!(tool_class("run_code"), ToolClass::Code);
        assert_eq!(tool_class("ask_user"), ToolClass::Builtin);
        assert_eq!(tool_class("github_create_issue"), ToolClass::Other);
        assert_eq!(tool_class("never_listed_tool"), ToolClass::Other);
        assert_eq!(
            tool_outcome(&serde_json::json!({"error": "x"})),
            OutcomeClass::Failed
        );
        assert_eq!(
            tool_outcome(&serde_json::json!({"result": 1})),
            OutcomeClass::Ok
        );
        assert_eq!(tool_outcome(&serde_json::json!("text")), OutcomeClass::Ok);
    }

    #[test]
    fn toolkit_and_mcp_tools_get_their_own_classes() {
        note_served_tool(ToolClass::Toolkit, "class_test_toolkit_tool");
        note_served_tool(ToolClass::Mcp, "class_test_mcp_tool");
        assert_eq!(tool_class("class_test_toolkit_tool"), ToolClass::Toolkit);
        assert_eq!(tool_class("class_test_mcp_tool"), ToolClass::Mcp);
        // The worker's own names stay with the worker, and the label is the
        // class, never the name.
        note_served_tool(ToolClass::Mcp, "run_code");
        note_served_tool(ToolClass::Toolkit, "ask_user");
        assert_eq!(tool_class("run_code"), ToolClass::Code);
        assert_eq!(tool_class("ask_user"), ToolClass::Builtin);
        // Only toolkit and MCP classes are recorded.
        note_served_tool(ToolClass::Other, "class_test_other_tool");
        assert_eq!(tool_class("class_test_other_tool"), ToolClass::Other);
    }

    #[test]
    fn toolkit_and_mcp_calls_count_under_their_class_and_outcome() {
        note_served_tool(ToolClass::Toolkit, "count_test_toolkit_tool");
        note_served_tool(ToolClass::Mcp, "count_test_mcp_tool");
        for (name, class) in [
            ("count_test_toolkit_tool", ToolClass::Toolkit),
            ("count_test_mcp_tool", ToolClass::Mcp),
        ] {
            assert_eq!(tool_class(name), class);
            let metrics = WorkerMetrics::new();
            metrics.tool_call(
                tool_class(name),
                tool_outcome(&serde_json::json!({"error": "x"})),
            );
            let index = class.index() * OutcomeClass::ALL.len() + OutcomeClass::Failed.index();
            assert_eq!(metrics.tool_calls[index].get(), 1);
            let other =
                ToolClass::Other.index() * OutcomeClass::ALL.len() + OutcomeClass::Failed.index();
            assert_eq!(metrics.tool_calls[other].get(), 0);
        }
    }

    #[test]
    fn sandbox_status_reasons_are_labelled_with_the_status_name() {
        let labels = SandboxFailure::ALL.map(SandboxFailure::label);
        assert_eq!(
            labels,
            [
                "invalid",
                "authorization",
                "rejected",
                "deadline_exceeded",
                "unavailable",
                "resource_exhausted",
                "permission_denied",
                "failed_precondition",
                "invalid_receipt",
                "other",
            ]
        );
    }

    #[test]
    fn sandbox_reasons_are_closed() {
        assert_eq!(
            sandbox_failure(&SandboxCallError::Rejected),
            SandboxFailure::Rejected
        );
        assert_eq!(
            sandbox_failure(&SandboxCallError::coded(tonic::Code::DeadlineExceeded)),
            SandboxFailure::DeadlineExceeded
        );
        assert_eq!(
            sandbox_failure(&SandboxCallError::coded(tonic::Code::Internal)),
            SandboxFailure::Other
        );
    }

    #[test]
    fn a_route_token_maps_into_the_closed_set() {
        // The tokens are the contract's own (command_bus::route_token).
        for (stream, route) in [
            ("ELITEA_RT_V1_VALIDATE", CommandRoute::Validate),
            ("ELITEA_RT_V1_AGENT", CommandRoute::Agent),
            ("ELITEA_RT_V1_INDEX", CommandRoute::Index),
            ("ELITEA_RT_V1_OTHER", CommandRoute::Other),
        ] {
            assert_eq!(
                CommandRoute::from_token(crate::transport::command_bus::route_token(stream)),
                route,
                "{stream}"
            );
        }
        assert_eq!(CommandRoute::from_token(None), CommandRoute::Other);
    }

    #[test]
    fn only_an_accepted_claim_counts() {
        let accepted = |decision: &bool| *decision;
        assert_eq!(
            claim_record::<bool, ()>(&Ok(true), accepted),
            ClaimRecord::Accepted
        );
        assert_eq!(
            claim_record::<bool, ()>(&Ok(false), accepted),
            ClaimRecord::NotAClaim
        );
        assert_eq!(
            claim_record::<bool, ()>(&Err(()), accepted),
            ClaimRecord::Failed
        );

        let metrics = WorkerMetrics::new();
        let reply = "$JS.ACK.ELITEA_RT.worker-d.1.42.7.1700000000000000000.0";
        // Five redeliveries while another worker holds the lease, then the claim.
        let agent = CommandRoute::Agent;
        for _ in 0..5 {
            metrics.record_claim(ClaimRecord::NotAClaim, agent, reply, 1_700_000_009_000);
        }
        metrics.record_claim(ClaimRecord::Accepted, agent, reply, 1_700_000_009_000);
        metrics.record_claim(ClaimRecord::Failed, agent, reply, 1_700_000_009_000);
        assert_eq!(metrics.commands_claimed.get(), 1);
        assert_eq!(metrics.queue_wait[agent.index()].count(), 1);
        assert_eq!(metrics.queue_wait[CommandRoute::Index.index()].count(), 0);
        assert_eq!(metrics.claim_failures.get(), 1);
    }

    #[test]
    fn an_abandoned_terminal_recovery_is_counted_once_each() {
        let metrics = WorkerMetrics::new();
        metrics.terminal_recovery_abandoned();
        metrics.terminal_recovery_abandoned();
        assert_eq!(metrics.terminal_recoveries_abandoned.get(), 2);
    }

    #[test]
    fn a_model_request_records_the_bytes_of_its_tool_definitions() {
        let metrics = WorkerMetrics::new();
        metrics.model_request_tools(0);
        metrics.model_request_tools(43_000);
        assert_eq!(metrics.tool_definition_bytes.count(), 2);
        let text = metrics.registry().encode();
        assert!(
            text.contains("elitea_worker_model_request_tool_definition_bytes_sum 43000"),
            "{text}"
        );
    }

    #[tokio::test]
    async fn a_sandbox_submission_is_metered_once_whatever_fails() {
        let metrics = WorkerMetrics::new();
        let ok: Result<u8, SandboxCallError> =
            meter_sandbox_on(&metrics, Box::pin(async { Ok(1) })).await;
        assert!(ok.is_ok());
        // An authorization refusal before any supervisor call is still a failure.
        let refused: Result<u8, SandboxCallError> = meter_sandbox_on(
            &metrics,
            Box::pin(async { Err(SandboxCallError::Rejected) }),
        )
        .await;
        assert!(refused.is_err());
        let invalid: Result<u8, SandboxCallError> =
            meter_sandbox_on(&metrics, Box::pin(async { Err(SandboxCallError::Invalid) })).await;
        assert!(invalid.is_err());
        assert_eq!(metrics.sandbox_starts.get(), 3);
        assert_eq!(
            metrics.sandbox_failures[SandboxFailure::Rejected.index()].get(),
            1
        );
        assert_eq!(
            metrics.sandbox_failures[SandboxFailure::Invalid.index()].get(),
            1
        );
    }

    #[tokio::test]
    async fn a_dropped_run_is_recorded_as_other() {
        let metrics = WorkerMetrics::new();
        let other = OutcomeClass::Other.index();
        {
            let run = time_run_on(&metrics, Box::pin(std::future::pending::<()>()));
            let mut run = std::pin::pin!(run);
            // Poll once so the run has started, then drop it unfinished.
            let pending = std::future::poll_fn(|cx| {
                std::task::Poll::Ready(run.as_mut().poll(cx).is_pending())
            })
            .await;
            assert!(pending);
        }
        assert_eq!(metrics.run_duration[other].count(), 1);
        time_run_on(
            &metrics,
            Box::pin(async {
                note_run_outcome(OutcomeClass::Ok);
            }),
        )
        .await;
        assert_eq!(metrics.run_duration[OutcomeClass::Ok.index()].count(), 1);
        assert_eq!(
            metrics.run_duration[other].count(),
            1,
            "an ended run is recorded once"
        );
    }

    #[tokio::test]
    async fn a_timed_run_records_the_noted_outcome() {
        let metrics = global();
        let before = metrics.run_duration[OutcomeClass::Cancelled.index()].count();
        time_run(Box::pin(async {
            note_run_outcome(OutcomeClass::Cancelled);
        }))
        .await;
        assert_eq!(
            metrics.run_duration[OutcomeClass::Cancelled.index()].count(),
            before + 1
        );
        // Outside a timed run, noting does nothing (and does not panic).
        note_run_outcome(OutcomeClass::Failed);
    }
}
