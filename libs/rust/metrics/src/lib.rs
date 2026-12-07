//! The Prometheus text endpoint of the platform's Rust processes (ADR-0058
//! §11, E8.9). One implementation for the worker, and later the sandbox
//! supervisor, elitea-vector and the engines.
//!
//! - **[`Registry`]**: counters, gauges and histograms with CLOSED label
//!   sets. A series is registered once, at start, for every label value it
//!   can take, and the caller keeps its [`Counter`], [`Gauge`] or
//!   [`Histogram`] handle: recording is one atomic add, no lookup and no
//!   allocation. Every series exists (at zero) from the first scrape. A
//!   scrape-time gauge ([`Registry::gauge_fn`]) reads a figure the process
//!   already keeps (a cgroup file) when it is scraped. There is no global
//!   registry.
//! - **`grpc`** (feature `grpc`): the server series of a tonic server, a
//!   tower layer over the routes (E8.10).
//! - **[`Registry::encode`]**: the Prometheus text exposition format 0.0.4.
//! - **[`serve`]**: a read-only `GET /metrics` listener with a connection cap,
//!   a request-size cap and timeouts, the shape of elitea-vector's probe
//!   listener. Plain HTTP, like every health and metrics port (ADR-0036's
//!   exemption): it serves counts, never a request's content.
//!
//! Labels must never name a user, project, run, execution, tenant or agent:
//! [`Registry::validate`] refuses those names ([`FORBIDDEN_LABELS`]).

use std::fmt::Write as _;
use std::io;
use std::net::SocketAddr;
use std::sync::Arc;
use std::sync::atomic::{AtomicI64, AtomicU64, Ordering};
use std::time::Duration;

use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::Semaphore;

/// The content type of the text exposition format.
pub const CONTENT_TYPE: &str = "text/plain; version=0.0.4; charset=utf-8";

/// Label names no series may carry: per-identity labels would make the series
/// unbounded and would put identities in the monitoring system.
pub const FORBIDDEN_LABELS: &[&str] = &[
    "user",
    "user_id",
    "project",
    "project_id",
    "execution",
    "execution_id",
    "run",
    "run_id",
    "tenant",
    "tenant_id",
    "agent",
    "agent_id",
];

/// Histogram bounds for durations in seconds, from 5 ms to 1 h.
pub const DURATION_SECONDS_BUCKETS: &[f64] = &[
    0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0, 600.0,
    1800.0, 3600.0,
];

/// The type of a metric family.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum Kind {
    Counter,
    Gauge,
    Histogram,
}

impl Kind {
    /// The `# TYPE` word.
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Counter => "counter",
            Self::Gauge => "gauge",
            Self::Histogram => "histogram",
        }
    }
}

/// A value that goes up and down. Cloning shares the series.
#[derive(Clone, Debug, Default)]
pub struct Gauge(Arc<AtomicI64>);

impl Gauge {
    /// Set the value.
    pub fn set(&self, value: i64) {
        self.0.store(value, Ordering::Relaxed);
    }

    /// Add one.
    pub fn inc(&self) {
        self.0.fetch_add(1, Ordering::Relaxed);
    }

    /// Subtract one.
    pub fn dec(&self) {
        self.0.fetch_sub(1, Ordering::Relaxed);
    }

    /// The current value.
    #[must_use]
    pub fn get(&self) -> i64 {
        self.0.load(Ordering::Relaxed)
    }
}

/// A figure read when the registry is encoded: `None` writes no sample for
/// the series (the figure is not known on this host).
pub type ReadFn = Arc<dyn Fn() -> Option<f64> + Send + Sync>;

/// A monotonically increasing count. Cloning shares the series.
#[derive(Clone, Debug, Default)]
pub struct Counter(Arc<AtomicU64>);

impl Counter {
    /// Add one.
    pub fn inc(&self) {
        self.0.fetch_add(1, Ordering::Relaxed);
    }

    /// Add `n`.
    pub fn inc_by(&self, n: u64) {
        self.0.fetch_add(n, Ordering::Relaxed);
    }

    /// The current value.
    #[must_use]
    pub fn get(&self) -> u64 {
        self.0.load(Ordering::Relaxed)
    }
}

#[derive(Debug)]
struct HistogramCell {
    bounds: &'static [f64],
    // Per bucket, NOT cumulative; the encoder sums them.
    buckets: Box<[AtomicU64]>,
    count: AtomicU64,
    sum_bits: AtomicU64,
}

/// A distribution over fixed bounds. Cloning shares the series.
#[derive(Clone, Debug)]
pub struct Histogram(Arc<HistogramCell>);

impl Histogram {
    fn new(bounds: &'static [f64]) -> Self {
        Self(Arc::new(HistogramCell {
            bounds,
            buckets: bounds.iter().map(|_| AtomicU64::new(0)).collect(),
            count: AtomicU64::new(0),
            sum_bits: AtomicU64::new(0f64.to_bits()),
        }))
    }

    /// Record one value. A negative or non-finite value counts as zero.
    pub fn observe(&self, value: f64) {
        let value = if value.is_finite() && value > 0.0 {
            value
        } else {
            0.0
        };
        let cell = &self.0;
        if let Some(index) = cell.bounds.iter().position(|bound| value <= *bound) {
            cell.buckets[index].fetch_add(1, Ordering::Relaxed);
        }
        cell.count.fetch_add(1, Ordering::Relaxed);
        let mut current = cell.sum_bits.load(Ordering::Relaxed);
        loop {
            let next = (f64::from_bits(current) + value).to_bits();
            match cell.sum_bits.compare_exchange_weak(
                current,
                next,
                Ordering::Relaxed,
                Ordering::Relaxed,
            ) {
                Ok(_) => break,
                Err(actual) => current = actual,
            }
        }
    }

    /// Record a duration in seconds.
    pub fn observe_duration(&self, duration: Duration) {
        self.observe(duration.as_secs_f64());
    }

    /// How many values were recorded.
    #[must_use]
    pub fn count(&self) -> u64 {
        self.0.count.load(Ordering::Relaxed)
    }
}

enum Metric {
    Counter(Counter),
    Gauge(Gauge),
    Read(ReadFn),
    Histogram(Histogram),
}

impl std::fmt::Debug for Metric {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Counter(counter) => formatter.debug_tuple("Counter").field(counter).finish(),
            Self::Gauge(gauge) => formatter.debug_tuple("Gauge").field(gauge).finish(),
            Self::Read(_) => formatter.write_str("Read"),
            Self::Histogram(histogram) => {
                formatter.debug_tuple("Histogram").field(histogram).finish()
            }
        }
    }
}

#[derive(Debug)]
struct Series {
    label_values: Vec<String>,
    metric: Metric,
}

#[derive(Debug)]
struct Family {
    name: &'static str,
    help: &'static str,
    kind: Kind,
    label_names: &'static [&'static str],
    series: Vec<Series>,
}

/// What a family declares: its name, type and label names.
#[derive(Clone, Debug, Eq, PartialEq)]
pub struct FamilyInfo {
    pub name: &'static str,
    pub kind: Kind,
    pub label_names: &'static [&'static str],
}

/// Why a registry is not well formed.
#[derive(Clone, Debug, Eq, PartialEq)]
pub enum RegistryError {
    /// A family or label name is not a valid Prometheus name.
    InvalidName(&'static str),
    /// A label name is reserved or names an identity ([`FORBIDDEN_LABELS`]).
    ForbiddenLabel(&'static str),
    /// One name registered with two types or two label sets.
    Conflict(&'static str),
    /// A series' label values do not match its family's label names.
    LabelCount(&'static str),
    /// A counter's name does not end in `_total`.
    CounterSuffix(&'static str),
    /// The same label values registered twice in one family.
    DuplicateSeries(&'static str),
}

impl std::fmt::Display for RegistryError {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::InvalidName(name) => {
                write!(formatter, "{name} is not a valid metric or label name")
            }
            Self::ForbiddenLabel(name) => write!(
                formatter,
                "the label {name} is reserved or names an identity"
            ),
            Self::Conflict(name) => write!(
                formatter,
                "{name} is registered with two types or label sets"
            ),
            Self::LabelCount(name) => write!(
                formatter,
                "a series of {name} has the wrong number of label values"
            ),
            Self::CounterSuffix(name) => {
                write!(formatter, "the counter {name} does not end in _total")
            }
            Self::DuplicateSeries(name) => {
                write!(formatter, "{name} registers the same label values twice")
            }
        }
    }
}

impl std::error::Error for RegistryError {}

/// The metric families of one process. Build it at start, then share it
/// (`Arc`) with [`serve`]; registration takes `&mut self`, so nothing is
/// registered after the listener starts.
#[derive(Debug, Default)]
pub struct Registry {
    families: Vec<Family>,
}

impl Registry {
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    fn family(
        &mut self,
        name: &'static str,
        help: &'static str,
        kind: Kind,
        label_names: &'static [&'static str],
    ) -> &mut Family {
        let position = self.families.iter().position(|family| {
            family.name == name && family.kind == kind && family.label_names == label_names
        });
        let index = if let Some(index) = position {
            index
        } else {
            // A second family under a conflicting definition is kept apart
            // and reported by `validate`.
            self.families.push(Family {
                name,
                help,
                kind,
                label_names,
                series: Vec::new(),
            });
            self.families.len() - 1
        };
        &mut self.families[index]
    }

    /// Register one counter series and return its handle.
    #[must_use]
    pub fn counter(
        &mut self,
        name: &'static str,
        help: &'static str,
        label_names: &'static [&'static str],
        label_values: &[&str],
    ) -> Counter {
        let counter = Counter::default();
        self.family(name, help, Kind::Counter, label_names)
            .series
            .push(Series {
                label_values: label_values
                    .iter()
                    .map(|value| (*value).to_owned())
                    .collect(),
                metric: Metric::Counter(counter.clone()),
            });
        counter
    }

    /// Register one gauge series and return its handle.
    #[must_use]
    pub fn gauge(
        &mut self,
        name: &'static str,
        help: &'static str,
        label_names: &'static [&'static str],
        label_values: &[&str],
    ) -> Gauge {
        let gauge = Gauge::default();
        self.push(
            name,
            help,
            Kind::Gauge,
            label_names,
            label_values,
            Metric::Gauge(gauge.clone()),
        );
        gauge
    }

    /// Register one gauge series whose value `read` gives at each scrape. A
    /// `None` writes no sample for it.
    pub fn gauge_fn(
        &mut self,
        name: &'static str,
        help: &'static str,
        label_names: &'static [&'static str],
        label_values: &[&str],
        read: ReadFn,
    ) {
        self.push(
            name,
            help,
            Kind::Gauge,
            label_names,
            label_values,
            Metric::Read(read),
        );
    }

    /// Register one counter series whose value `read` gives at each scrape
    /// (a count the process keeps elsewhere). A `None` writes no sample.
    pub fn counter_fn(
        &mut self,
        name: &'static str,
        help: &'static str,
        label_names: &'static [&'static str],
        label_values: &[&str],
        read: ReadFn,
    ) {
        self.push(
            name,
            help,
            Kind::Counter,
            label_names,
            label_values,
            Metric::Read(read),
        );
    }

    fn push(
        &mut self,
        name: &'static str,
        help: &'static str,
        kind: Kind,
        label_names: &'static [&'static str],
        label_values: &[&str],
        metric: Metric,
    ) {
        self.family(name, help, kind, label_names)
            .series
            .push(Series {
                label_values: label_values
                    .iter()
                    .map(|value| (*value).to_owned())
                    .collect(),
                metric,
            });
    }

    /// Register one histogram series over `bounds` (ascending) and return
    /// its handle.
    #[must_use]
    pub fn histogram(
        &mut self,
        name: &'static str,
        help: &'static str,
        bounds: &'static [f64],
        label_names: &'static [&'static str],
        label_values: &[&str],
    ) -> Histogram {
        let histogram = Histogram::new(bounds);
        self.family(name, help, Kind::Histogram, label_names)
            .series
            .push(Series {
                label_values: label_values
                    .iter()
                    .map(|value| (*value).to_owned())
                    .collect(),
                metric: Metric::Histogram(histogram.clone()),
            });
        histogram
    }

    /// The families, in registration order.
    #[must_use]
    pub fn families(&self) -> Vec<FamilyInfo> {
        self.families
            .iter()
            .map(|family| FamilyInfo {
                name: family.name,
                kind: family.kind,
                label_names: family.label_names,
            })
            .collect()
    }

    /// Check every name, label set and series.
    ///
    /// # Errors
    ///
    /// Returns the first [`RegistryError`] found.
    pub fn validate(&self) -> Result<(), RegistryError> {
        for (index, family) in self.families.iter().enumerate() {
            if !valid_name(family.name, true) {
                return Err(RegistryError::InvalidName(family.name));
            }
            if family.kind == Kind::Counter && !family.name.ends_with("_total") {
                return Err(RegistryError::CounterSuffix(family.name));
            }
            if self.families[..index]
                .iter()
                .any(|other| other.name == family.name)
            {
                return Err(RegistryError::Conflict(family.name));
            }
            for label in family.label_names {
                if !valid_name(label, false) {
                    return Err(RegistryError::InvalidName(label));
                }
                if label.starts_with("__")
                    || (family.kind == Kind::Histogram && *label == "le")
                    || FORBIDDEN_LABELS.contains(label)
                {
                    return Err(RegistryError::ForbiddenLabel(label));
                }
            }
            for (position, series) in family.series.iter().enumerate() {
                if series.label_values.len() != family.label_names.len() {
                    return Err(RegistryError::LabelCount(family.name));
                }
                if family.series[..position]
                    .iter()
                    .any(|other| other.label_values == series.label_values)
                {
                    return Err(RegistryError::DuplicateSeries(family.name));
                }
            }
        }
        Ok(())
    }

    /// The text exposition format 0.0.4.
    #[must_use]
    pub fn encode(&self) -> String {
        let mut out = String::with_capacity(4096);
        for family in &self.families {
            let _ = writeln!(out, "# HELP {} {}", family.name, escape_help(family.help));
            let _ = writeln!(out, "# TYPE {} {}", family.name, family.kind.as_str());
            for series in &family.series {
                match &series.metric {
                    Metric::Counter(counter) => {
                        let labels = render_labels(family.label_names, &series.label_values, None);
                        let _ = writeln!(out, "{}{labels} {}", family.name, counter.get());
                    }
                    Metric::Gauge(gauge) => {
                        let labels = render_labels(family.label_names, &series.label_values, None);
                        let _ = writeln!(out, "{}{labels} {}", family.name, gauge.get());
                    }
                    Metric::Read(read) => {
                        if let Some(value) = read().filter(|value| value.is_finite()) {
                            let labels =
                                render_labels(family.label_names, &series.label_values, None);
                            let _ = writeln!(out, "{}{labels} {value}", family.name);
                        }
                    }
                    Metric::Histogram(histogram) => {
                        encode_histogram(&mut out, family, series, histogram);
                    }
                }
            }
        }
        out
    }
}

fn encode_histogram(out: &mut String, family: &Family, series: &Series, histogram: &Histogram) {
    let cell = &histogram.0;
    let mut cumulative = 0_u64;
    for (bound, bucket) in cell.bounds.iter().zip(cell.buckets.iter()) {
        cumulative = cumulative.saturating_add(bucket.load(Ordering::Relaxed));
        let le = format!("{bound}");
        let labels = render_labels(family.label_names, &series.label_values, Some(&le));
        let _ = writeln!(out, "{}_bucket{labels} {cumulative}", family.name);
    }
    // The count is read after the buckets: a value recorded in between shows
    // in the count first, never as a +Inf below a finite bucket.
    let count = cell.count.load(Ordering::Relaxed).max(cumulative);
    let labels = render_labels(family.label_names, &series.label_values, Some("+Inf"));
    let _ = writeln!(out, "{}_bucket{labels} {count}", family.name);
    let plain = render_labels(family.label_names, &series.label_values, None);
    let sum = f64::from_bits(cell.sum_bits.load(Ordering::Relaxed));
    let _ = writeln!(out, "{}_sum{plain} {sum}", family.name);
    let _ = writeln!(out, "{}_count{plain} {count}", family.name);
}

fn render_labels(names: &[&str], values: &[String], le: Option<&str>) -> String {
    if names.is_empty() && le.is_none() {
        return String::new();
    }
    let mut out = String::from("{");
    let mut first = true;
    for (name, value) in names.iter().zip(values) {
        if !first {
            out.push(',');
        }
        first = false;
        let _ = write!(out, "{name}=\"{}\"", escape_label_value(value));
    }
    if let Some(le) = le {
        if !first {
            out.push(',');
        }
        let _ = write!(out, "le=\"{le}\"");
    }
    out.push('}');
    out
}

fn escape_label_value(value: &str) -> String {
    value
        .replace('\\', "\\\\")
        .replace('"', "\\\"")
        .replace('\n', "\\n")
}

fn escape_help(help: &str) -> String {
    help.replace('\\', "\\\\").replace('\n', "\\n")
}

fn valid_name(name: &str, allow_colon: bool) -> bool {
    let mut chars = name.chars();
    let Some(first) = chars.next() else {
        return false;
    };
    let head = first.is_ascii_alphabetic() || first == '_' || (allow_colon && first == ':');
    head && chars.all(|c| c.is_ascii_alphanumeric() || c == '_' || (allow_colon && c == ':'))
}

/// Bounds on the metrics listener.
#[derive(Clone, Copy, Debug)]
pub struct Limits {
    /// Connections served at once; a further one is closed unanswered.
    pub max_connections: usize,
    /// The request head (request line and headers) may not exceed this.
    pub max_request_bytes: usize,
    /// How long a client may take to send its request head.
    pub read_timeout: Duration,
    /// How long one connection may live in all.
    pub connection_timeout: Duration,
}

impl Default for Limits {
    fn default() -> Self {
        Self {
            max_connections: 16,
            max_request_bytes: 8 * 1024,
            read_timeout: Duration::from_secs(5),
            connection_timeout: Duration::from_secs(10),
        }
    }
}

const INITIAL_BACKOFF: Duration = Duration::from_millis(50);
const MAX_BACKOFF: Duration = Duration::from_secs(1);

/// Parse a listener address: `ip:port`, `[ipv6]:port`, or a bare IPv6
/// literal followed by `:port` (what `$(POD_IP):port` expands to on an IPv6
/// cluster). Never a host name: the listener binds what the operator named.
#[must_use]
pub fn parse_address(address: &str) -> Option<SocketAddr> {
    let address = address.trim();
    if let Ok(parsed) = address.parse::<SocketAddr>() {
        return Some(parsed);
    }
    let (host, port) = address.rsplit_once(':')?;
    let ip: std::net::IpAddr = host.parse().ok()?;
    let port: u16 = port.parse().ok()?;
    Some(SocketAddr::new(ip, port))
}

/// Bind the metrics listener on `address` (see [`parse_address`]).
///
/// # Errors
///
/// Returns `InvalidInput` for an address [`parse_address`] refuses, and the
/// bind error otherwise.
pub async fn bind(address: &str) -> io::Result<TcpListener> {
    let address = parse_address(address).ok_or_else(|| {
        io::Error::new(
            io::ErrorKind::InvalidInput,
            "the metrics address is not ip:port",
        )
    })?;
    TcpListener::bind(address).await
}

/// Serve `GET /metrics` on `listener` until the task is dropped.
pub async fn serve(listener: TcpListener, registry: Arc<Registry>) {
    serve_with(listener, registry, Limits::default()).await;
}

/// [`serve`] with explicit limits.
pub async fn serve_with(listener: TcpListener, registry: Arc<Registry>, limits: Limits) {
    let slots = Arc::new(Semaphore::new(limits.max_connections));
    let mut backoff = INITIAL_BACKOFF;
    loop {
        let Ok((stream, _)) = listener.accept().await else {
            tokio::time::sleep(backoff).await;
            backoff = (backoff * 2).min(MAX_BACKOFF);
            continue;
        };
        backoff = INITIAL_BACKOFF;
        let Ok(slot) = Arc::clone(&slots).try_acquire_owned() else {
            // Dropped, not queued: a flood must not build a backlog.
            drop(stream);
            continue;
        };
        let registry = Arc::clone(&registry);
        tokio::spawn(async move {
            let _slot = slot;
            let _ =
                tokio::time::timeout(limits.connection_timeout, answer(stream, &registry, limits))
                    .await;
        });
    }
}

async fn answer(mut stream: TcpStream, registry: &Registry, limits: Limits) -> io::Result<()> {
    let mut buffer = vec![0_u8; limits.max_request_bytes];
    let read = tokio::time::timeout(limits.read_timeout, read_head(&mut stream, &mut buffer))
        .await
        .map_err(|_| io::Error::from(io::ErrorKind::TimedOut))??;
    let response = respond(&buffer[..read], registry);
    stream.write_all(response.as_bytes()).await?;
    stream.shutdown().await
}

async fn read_head(stream: &mut TcpStream, buffer: &mut [u8]) -> io::Result<usize> {
    let mut read = 0;
    while read < buffer.len() {
        let count = stream.read(&mut buffer[read..]).await?;
        if count == 0 {
            break;
        }
        read += count;
        if buffer[..read]
            .windows(4)
            .any(|window| window == b"\r\n\r\n")
        {
            break;
        }
    }
    Ok(read)
}

/// The whole HTTP/1.1 response to one request head: `GET /metrics` is the
/// encoded registry, anything else a bodyless 400, 404 or 405.
#[must_use]
pub fn respond(head: &[u8], registry: &Registry) -> String {
    let complete = head.windows(4).any(|window| window == b"\r\n\r\n");
    let line = head
        .split(|byte| *byte == b'\n')
        .next()
        .and_then(|line| std::str::from_utf8(line).ok())
        .map_or("", |line| line.trim_end_matches('\r'));
    let mut parts = line.split(' ');
    let (method, target, version) = (parts.next(), parts.next(), parts.next());
    let well_formed = complete
        && parts.next().is_none()
        && version.is_some_and(|version| version.starts_with("HTTP/1."));
    if !well_formed {
        return status_only("400 Bad Request");
    }
    let path = target
        .unwrap_or_default()
        .split('?')
        .next()
        .unwrap_or_default();
    if path != "/metrics" {
        return status_only("404 Not Found");
    }
    if method != Some("GET") {
        return status_only("405 Method Not Allowed");
    }
    let body = registry.encode();
    format!(
        "HTTP/1.1 200 OK\r\nContent-Type: {CONTENT_TYPE}\r\nContent-Length: {}\r\nCache-Control: no-store\r\nConnection: close\r\n\r\n{body}",
        body.len()
    )
}

fn status_only(status: &str) -> String {
    format!("HTTP/1.1 {status}\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
}

#[cfg(feature = "grpc")]
pub mod grpc;

#[cfg(test)]
mod tests;
