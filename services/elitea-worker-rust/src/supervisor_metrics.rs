//! The sandbox supervisor's Prometheus series (ADR-0058 §11, E8.19).
//!
//! Served by `elitea-metrics` on `ELITEA_SUPERVISOR_METRICS_ADDR` (off, and
//! nothing bound, when it is unset): a plain-HTTP, read-only `GET /metrics`
//! listener of its own, apart from the mutual-TLS profile ports, which are
//! unchanged. The listener shares nothing with the profile servers but the
//! atomic handles below. Every label is a closed enumeration and every
//! series is registered at start, so each one exists at zero from the first
//! scrape:
//!
//! - profile requests by profile kind and gRPC code
//!   (`elitea_sandbox_supervisor_requests_total`; an error is any code other
//!   than `ok`), counted by [`RequestMetricsLayer`] on each profile's server.
//!   The code is the one a call answers with at once (a handler's error is a
//!   trailers-only response); a stream that fails after its first message
//!   counts as `ok`.
//! - active sandboxes by profile kind (Code jobs this process owns, live
//!   workspace runs, live browser sessions);
//! - queued sandboxes by profile kind
//!   (`elitea_sandbox_supervisor_queued_sandboxes`): starts that wait for a
//!   free slot of a full profile. Only the browser profile waits (up to its
//!   capacity wait, then `capacity`); the Code and workspace profiles refuse
//!   a start at capacity at once, so their series stay at zero;
//! - sandbox start duration by profile kind (admission to dispatch for a Code
//!   execution job, the container start of a workspace run or browser
//!   session; a preparation profile resolves in one step and records none);
//! - start failures by profile kind and reason ([`StartFailure`]);
//! - the process start time (`elitea_sandbox_supervisor_start_time_seconds`):
//!   the process restarts are its changes (`changes(...[1h])`), as for the
//!   standard `process_start_time_seconds`. A profile that fails stops the
//!   whole process, so a restart of the process is the only restart there is.
//!
//! No series carries a user, project, run, execution, tenant, agent, session
//! or job: the registry refuses the identity label names
//! (`elitea_metrics::FORBIDDEN_LABELS`) and every label value here is fixed
//! at compile time.

use std::future::Future;
use std::net::SocketAddr;
use std::pin::Pin;
use std::sync::{Arc, OnceLock};
use std::task::{Context, Poll};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use elitea_metrics::{Counter, DURATION_SECONDS_BUCKETS, Gauge, Histogram, Registry};

/// The listener address, `ip:port`. Unset or empty: no listener.
pub const METRICS_ADDR_ENV: &str = "ELITEA_SUPERVISOR_METRICS_ADDR";

/// The kind of runtime profile a series is about.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum ProfileKind {
    /// A Code profile that executes jobs.
    Execution,
    /// A Code profile that prepares dependency bundles.
    Preparation,
    /// A workspace-run profile (ADR-0034).
    Workspace,
    /// A browser-session profile (ADR-0049).
    Browser,
}

impl ProfileKind {
    pub const ALL: [Self; 4] = [
        Self::Execution,
        Self::Preparation,
        Self::Workspace,
        Self::Browser,
    ];

    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Execution => "execution",
            Self::Preparation => "preparation",
            Self::Workspace => "workspace",
            Self::Browser => "browser",
        }
    }

    const fn index(self) -> usize {
        self as usize
    }
}

/// Why a sandbox did not start.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum StartFailure {
    /// The profile was at its concurrency.
    Capacity,
    /// The request or its authority did not hold up after admission.
    Invalid,
    /// The durable job state could not be read or written.
    Ledger,
    /// The container runtime failed to create or start the sandbox.
    Runtime,
    /// Dependency content could not be delivered.
    Content,
    /// The runtime's isolation did not meet the profile's requirement: a
    /// workspace run on a `RuntimeClass` that does not isolate, or a browser
    /// session refused for its runtime or engine sandbox. Code runs report a
    /// refused runtime as `Runtime`.
    Isolation,
    Other,
}

impl StartFailure {
    pub const ALL: [Self; 7] = [
        Self::Capacity,
        Self::Invalid,
        Self::Ledger,
        Self::Runtime,
        Self::Content,
        Self::Isolation,
        Self::Other,
    ];

    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Capacity => "capacity",
            Self::Invalid => "invalid",
            Self::Ledger => "ledger",
            Self::Runtime => "runtime",
            Self::Content => "content",
            Self::Isolation => "isolation",
            Self::Other => "other",
        }
    }

    /// The reason of a start that a profile answered with `status`.
    #[must_use]
    pub const fn from_code(code: tonic::Code) -> Self {
        match code {
            tonic::Code::ResourceExhausted => Self::Capacity,
            tonic::Code::InvalidArgument
            | tonic::Code::PermissionDenied
            | tonic::Code::Unauthenticated
            | tonic::Code::FailedPrecondition
            | tonic::Code::AlreadyExists
            | tonic::Code::NotFound => Self::Invalid,
            tonic::Code::Unavailable | tonic::Code::Internal | tonic::Code::Unknown => {
                Self::Runtime
            }
            _ => Self::Other,
        }
    }

    const fn index(self) -> usize {
        self as usize
    }
}

/// The gRPC codes, in their numeric order (the `code` label).
pub const GRPC_CODES: [tonic::Code; 17] = [
    tonic::Code::Ok,
    tonic::Code::Cancelled,
    tonic::Code::Unknown,
    tonic::Code::InvalidArgument,
    tonic::Code::DeadlineExceeded,
    tonic::Code::NotFound,
    tonic::Code::AlreadyExists,
    tonic::Code::PermissionDenied,
    tonic::Code::ResourceExhausted,
    tonic::Code::FailedPrecondition,
    tonic::Code::Aborted,
    tonic::Code::OutOfRange,
    tonic::Code::Unimplemented,
    tonic::Code::Internal,
    tonic::Code::Unavailable,
    tonic::Code::DataLoss,
    tonic::Code::Unauthenticated,
];

/// The `code` label of a gRPC code: tonic's own name in snake case
/// (`resource_exhausted`), so the label cannot drift from the status.
#[must_use]
pub fn code_label(code: tonic::Code) -> String {
    let name = format!("{code:?}");
    let mut out = String::with_capacity(name.len() + 4);
    for (index, character) in name.chars().enumerate() {
        if character.is_ascii_uppercase() {
            if index > 0 {
                out.push('_');
            }
            out.push(character.to_ascii_lowercase());
        } else {
            out.push(character);
        }
    }
    out
}

fn code_index(code: tonic::Code) -> usize {
    GRPC_CODES
        .iter()
        .position(|known| *known == code)
        .unwrap_or(2) // Unknown
}

const PROFILE_LABEL: &[&str] = &["profile"];
const REQUEST_LABELS: &[&str] = &["profile", "code"];
const FAILURE_LABELS: &[&str] = &["profile", "reason"];

/// Every supervisor series, with its pre-built handles.
pub struct SupervisorMetrics {
    registry: Arc<Registry>,
    requests: Vec<Counter>,
    active: Vec<Gauge>,
    queued: Vec<Gauge>,
    start_duration: Vec<Histogram>,
    start_failures: Vec<Counter>,
    start_time: Gauge,
}

impl Default for SupervisorMetrics {
    fn default() -> Self {
        Self::new()
    }
}

impl SupervisorMetrics {
    #[must_use]
    pub fn new() -> Self {
        let mut registry = Registry::new();
        let mut requests = Vec::with_capacity(ProfileKind::ALL.len() * GRPC_CODES.len());
        for profile in ProfileKind::ALL {
            for code in GRPC_CODES {
                requests.push(registry.counter(
                    "elitea_sandbox_supervisor_requests_total",
                    "Profile gRPC requests by profile kind and the gRPC code answered; every code other than ok is an error.",
                    REQUEST_LABELS,
                    &[profile.as_str(), code_label(code).as_str()],
                ));
            }
        }
        let active = ProfileKind::ALL
            .iter()
            .map(|profile| {
                registry.gauge(
                    "elitea_sandbox_supervisor_active_sandboxes",
                    "Sandboxes this process holds now, by profile kind: owned Code jobs, live workspace runs, live browser sessions.",
                    PROFILE_LABEL,
                    &[profile.as_str()],
                )
            })
            .collect();
        let queued = ProfileKind::ALL
            .iter()
            .map(|profile| {
                registry.gauge(
                    "elitea_sandbox_supervisor_queued_sandboxes",
                    "Sandbox starts waiting now for a free slot of a full profile, by profile kind; a profile that refuses at capacity at once (execution, preparation, workspace) stays at zero.",
                    PROFILE_LABEL,
                    &[profile.as_str()],
                )
            })
            .collect();
        let start_duration = ProfileKind::ALL
            .iter()
            .map(|profile| {
                registry.histogram(
                    "elitea_sandbox_supervisor_start_duration_seconds",
                    "Time to start a sandbox, by profile kind: admission to dispatch for a Code job, the container start of a workspace run or browser session.",
                    DURATION_SECONDS_BUCKETS,
                    PROFILE_LABEL,
                    &[profile.as_str()],
                )
            })
            .collect();
        let mut start_failures =
            Vec::with_capacity(ProfileKind::ALL.len() * StartFailure::ALL.len());
        for profile in ProfileKind::ALL {
            for reason in StartFailure::ALL {
                start_failures.push(registry.counter(
                    "elitea_sandbox_supervisor_start_failures_total",
                    "Sandbox starts that failed, by profile kind and reason.",
                    FAILURE_LABELS,
                    &[profile.as_str(), reason.as_str()],
                ));
            }
        }
        let start_time = registry.gauge(
            "elitea_sandbox_supervisor_start_time_seconds",
            "Start time of this supervisor process in seconds since the Unix epoch; its changes are the process restarts.",
            &[],
            &[],
        );
        start_time.set(
            SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .ok()
                .and_then(|elapsed| i64::try_from(elapsed.as_secs()).ok())
                .unwrap_or(0),
        );
        Self {
            registry: Arc::new(registry),
            requests,
            active,
            queued,
            start_duration,
            start_failures,
            start_time,
        }
    }

    /// The registry the listener serves.
    #[must_use]
    pub fn registry(&self) -> &Arc<Registry> {
        &self.registry
    }

    /// A profile answered a request with `code`.
    pub fn request(&self, profile: ProfileKind, code: tonic::Code) {
        let index = profile.index() * GRPC_CODES.len() + code_index(code);
        if let Some(counter) = self.requests.get(index) {
            counter.inc();
        }
    }

    /// A sandbox started, `duration` after its start began.
    pub fn sandbox_started(&self, profile: ProfileKind, duration: Duration) {
        if let Some(histogram) = self.start_duration.get(profile.index()) {
            histogram.observe_duration(duration);
        }
    }

    /// A sandbox start failed.
    pub fn start_failed(&self, profile: ProfileKind, reason: StartFailure) {
        let index = profile.index() * StartFailure::ALL.len() + reason.index();
        if let Some(counter) = self.start_failures.get(index) {
            counter.inc();
        }
    }

    /// Set the active sandboxes of a profile (a profile that keeps a table of
    /// its live sandboxes reports its size).
    pub fn set_active(&self, profile: ProfileKind, count: usize) {
        if let Some(gauge) = self.active.get(profile.index()) {
            gauge.set(i64::try_from(count).unwrap_or(i64::MAX));
        }
    }

    /// Hold one active sandbox of `profile` until the guard drops.
    #[must_use]
    pub fn hold_active(&'static self, profile: ProfileKind) -> ActiveGuard {
        if let Some(gauge) = self.active.get(profile.index()) {
            gauge.inc();
        }
        ActiveGuard {
            metrics: self,
            profile,
        }
    }

    /// Hold one queued start of `profile` (waiting for a free slot) until
    /// the guard drops.
    #[must_use]
    pub fn hold_queued(&'static self, profile: ProfileKind) -> QueuedGuard {
        if let Some(gauge) = self.queued.get(profile.index()) {
            gauge.inc();
        }
        QueuedGuard {
            metrics: self,
            profile,
        }
    }

    /// The queued starts of `profile` now.
    #[must_use]
    pub fn queued(&self, profile: ProfileKind) -> i64 {
        self.queued.get(profile.index()).map_or(0, Gauge::get)
    }

    /// The process start time, in seconds since the Unix epoch.
    #[must_use]
    pub fn start_time(&self) -> i64 {
        self.start_time.get()
    }
}

/// One active sandbox; dropping it releases the count.
pub struct ActiveGuard {
    metrics: &'static SupervisorMetrics,
    profile: ProfileKind,
}

impl Drop for ActiveGuard {
    fn drop(&mut self) {
        if let Some(gauge) = self.metrics.active.get(self.profile.index()) {
            gauge.dec();
        }
    }
}

/// One queued start; dropping it (admitted, refused or abandoned) releases
/// the count.
pub struct QueuedGuard {
    metrics: &'static SupervisorMetrics,
    profile: ProfileKind,
}

impl Drop for QueuedGuard {
    fn drop(&mut self) {
        if let Some(gauge) = self.metrics.queued.get(self.profile.index()) {
            gauge.dec();
        }
    }
}

static GLOBAL: OnceLock<SupervisorMetrics> = OnceLock::new();

/// The process's series. Recording is cheap whether or not a listener runs.
#[must_use]
pub fn global() -> &'static SupervisorMetrics {
    GLOBAL.get_or_init(SupervisorMetrics::new)
}

/// Start the listener on `address` for `metrics`. `None` or an empty address:
/// no listener, nothing bound.
///
/// # Errors
///
/// Returns the parse or bind error of the address.
pub async fn start(
    address: Option<&str>,
    metrics: &SupervisorMetrics,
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

/// Start the process's listener from `ELITEA_SUPERVISOR_METRICS_ADDR`. A bad
/// or busy address is logged and the supervisor serves on without metrics:
/// the series are an operator's view, never a reason to stop sandboxes.
pub async fn start_from_env() {
    let address = std::env::var(METRICS_ADDR_ENV).ok();
    match start(address.as_deref(), global()).await {
        Ok(Some((local, _task))) => {
            tracing::info!(event = "sandbox_supervisor_metrics_listener_started", address = %local);
        }
        Ok(None) => {}
        Err(error) => {
            tracing::error!(
                event = "sandbox_supervisor_metrics_listener_failed",
                reason = ?error.kind(),
                "the metrics listener did not start; the supervisor serves without it"
            );
        }
    }
}

/// The layer of a profile's gRPC server: counts every call by the code it
/// answers with (`Server::builder().layer(RequestMetricsLayer::new(kind))`).
#[derive(Clone, Copy, Debug)]
pub struct RequestMetricsLayer {
    profile: ProfileKind,
    metrics: &'static SupervisorMetrics,
}

impl RequestMetricsLayer {
    /// A layer that records into the process's series.
    #[must_use]
    pub fn new(profile: ProfileKind) -> Self {
        Self::with_metrics(profile, global())
    }

    /// A layer that records into `metrics` (tests).
    #[must_use]
    pub const fn with_metrics(profile: ProfileKind, metrics: &'static SupervisorMetrics) -> Self {
        Self { profile, metrics }
    }
}

impl<S> tower::Layer<S> for RequestMetricsLayer {
    type Service = RequestMetrics<S>;

    fn layer(&self, inner: S) -> Self::Service {
        RequestMetrics {
            inner,
            profile: self.profile,
            metrics: self.metrics,
        }
    }
}

/// A gRPC server whose every call is counted (see [`RequestMetricsLayer`]).
#[derive(Clone, Debug)]
pub struct RequestMetrics<S> {
    inner: S,
    profile: ProfileKind,
    metrics: &'static SupervisorMetrics,
}

impl std::fmt::Debug for SupervisorMetrics {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter.write_str("SupervisorMetrics")
    }
}

type BoxFuture<T, E> = Pin<Box<dyn Future<Output = Result<T, E>> + Send>>;

impl<S, B, RB> tower::Service<http::Request<B>> for RequestMetrics<S>
where
    S: tower::Service<http::Request<B>, Response = http::Response<RB>>,
    S::Future: Send + 'static,
    S::Error: Send + 'static,
    RB: Send + 'static,
{
    type Response = S::Response;
    type Error = S::Error;
    type Future = BoxFuture<Self::Response, Self::Error>;

    fn poll_ready(&mut self, cx: &mut Context<'_>) -> Poll<Result<(), Self::Error>> {
        self.inner.poll_ready(cx)
    }

    fn call(&mut self, request: http::Request<B>) -> Self::Future {
        let future = self.inner.call(request);
        let profile = self.profile;
        let metrics = self.metrics;
        Box::pin(async move {
            let result = future.await;
            let code = match &result {
                Ok(response) => response_code(response.headers()),
                Err(_) => tonic::Code::Unavailable,
            };
            metrics.request(profile, code);
            result
        })
    }
}

/// The code of a response: the `grpc-status` header of a trailers-only
/// response (every error a handler returns), else `ok` (the status follows
/// in the trailers of a call that answered).
#[must_use]
pub fn response_code(headers: &http::HeaderMap) -> tonic::Code {
    headers
        .get("grpc-status")
        .and_then(|value| value.to_str().ok())
        .and_then(|value| value.parse::<i32>().ok())
        .map_or(tonic::Code::Ok, tonic::Code::from_i32)
}
