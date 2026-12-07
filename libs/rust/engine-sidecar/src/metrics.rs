//! The engine's Prometheus series (ADR-0058 §11, E8.10), served by an
//! optional TCP listener: `ELITEA_ENGINE_METRICS_ADDR` (`host:port`), off
//! when unset or empty. Feature `metrics`, on by default; a sidecar built
//! without it (the document extractor) links no listener at all.
//!
//! - the gRPC server series of the engine protocol, per RPC of
//!   `elitea.engine.v1.EngineService` ([`crate::server::TRACED_METHODS`]):
//!   `rpc_server_requests_total`, `rpc_server_errors_total`,
//!   `rpc_server_duration_seconds` and `rpc_server_in_flight_requests`;
//! - the engine's model calls, read from the `engine.model.request` spans of
//!   `elitea-model-client` ([`model_layer`]):
//!   `elitea_engine_model_requests_total{operation,outcome}` and
//!   `elitea_engine_model_request_errors_total{operation}`;
//! - the container's cgroup memory figures ([`crate::cgroup`]), read at
//!   scrape: `elitea_engine_memory_limit_bytes`,
//!   `elitea_engine_memory_usage_bytes` and `elitea_engine_oom_kills_total`
//!   (no sample where cgroup v2 is not mounted, or the limit is `max`).
//!
//! Every label is a closed enumeration: an RPC method, a gRPC code name, an
//! operation ([`MODEL_OPERATIONS`]) or an outcome ([`MODEL_OUTCOMES`]). No
//! series names a project, repository, document, model or run. The listener
//! answers `GET /metrics` only, with `elitea-metrics`' request limits.

use std::net::SocketAddr;
use std::sync::{Arc, OnceLock};

use elitea_metrics::grpc::ServerMetrics;
use elitea_metrics::{Counter, Registry};
use tracing::field::{Field, Visit};
use tracing::span::{Attributes, Id, Record};
use tracing::{Metadata, Subscriber};
use tracing_subscriber::Layer;
use tracing_subscriber::filter::filter_fn;
use tracing_subscriber::layer::Context;
use tracing_subscriber::registry::LookupSpan;

use crate::cgroup::Cgroup;

/// The listener's address: `host:port`, off when unset or empty.
pub const METRICS_ADDR_ENV: &str = "ELITEA_ENGINE_METRICS_ADDR";

/// The span a model call is, in `elitea-model-client`.
pub const MODEL_SPAN: &str = "engine.model.request";

/// The `operation` label of the model series: the span's `operation` field
/// (`Embedding`, `Chat completion`) mapped to a fixed name; anything else is
/// `other`.
pub const MODEL_OPERATIONS: &[&str] = &["embedding", "chat", "other"];

/// The `outcome` label of the model series: the span's `outcome` field.
/// `unknown` is a call whose span closed without one (stopped mid-call).
/// `stream_opened` is a streamed call whose response began: a stream that
/// fails after that is not a `failed` call, so the error series counts the
/// calls that failed before any response, not mid-stream breaks.
pub const MODEL_OUTCOMES: &[&str] = &["responded", "stream_opened", "failed", "unknown"];

const FAILED: usize = 2;
const UNKNOWN_OUTCOME: usize = 3;

fn operation_index(value: &str) -> usize {
    match value {
        "Embedding" => 0,
        "Chat completion" => 1,
        _ => 2,
    }
}

fn outcome_index(value: &str) -> usize {
    MODEL_OUTCOMES
        .iter()
        .position(|known| *known == value)
        .unwrap_or(UNKNOWN_OUTCOME)
}

struct ModelOperation {
    // Indexed like MODEL_OUTCOMES.
    requests: Vec<Counter>,
    errors: Counter,
}

/// Every series of the engine, with its pre-built handles.
pub struct EngineMetrics {
    registry: Arc<Registry>,
    server: Arc<ServerMetrics>,
    model: Vec<ModelOperation>,
}

impl std::fmt::Debug for EngineMetrics {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter
            .debug_struct("EngineMetrics")
            .finish_non_exhaustive()
    }
}

impl EngineMetrics {
    /// The series, with the memory figures of this process's cgroup.
    #[must_use]
    pub fn new() -> Self {
        Self::with_cgroup(Cgroup::discover())
    }

    /// The series, with the memory figures of `cgroup` (none: no sample).
    #[must_use]
    pub fn with_cgroup(cgroup: Option<Cgroup>) -> Self {
        let mut registry = Registry::new();
        let server = Arc::new(ServerMetrics::new(
            &mut registry,
            crate::server::TRACED_METHODS,
        ));
        let model = MODEL_OPERATIONS
            .iter()
            .map(|operation| ModelOperation {
                requests: MODEL_OUTCOMES
                    .iter()
                    .map(|outcome| {
                        registry.counter(
                            "elitea_engine_model_requests_total",
                            "The engine's model calls through the LLM gateway, by operation and outcome.",
                            &["operation", "outcome"],
                            &[*operation, *outcome],
                        )
                    })
                    .collect(),
                errors: registry.counter(
                    "elitea_engine_model_request_errors_total",
                    "The engine's model calls that failed before any response (a stream that breaks after it opened is not counted), by operation.",
                    &["operation"],
                    &[*operation],
                ),
            })
            .collect();
        let cgroup = cgroup.map(Arc::new);
        let read = |figure: fn(&Cgroup) -> Option<u64>| -> elitea_metrics::ReadFn {
            let cgroup = cgroup.clone();
            Arc::new(move || {
                let value = figure(cgroup.as_deref()?)?;
                // An f64 holds every byte count below 2^53 exactly.
                #[allow(clippy::cast_precision_loss)]
                let value = value as f64;
                Some(value)
            })
        };
        registry.gauge_fn(
            "elitea_engine_memory_limit_bytes",
            "The container's memory limit (cgroup memory.max); no sample when unlimited or unreadable.",
            &[],
            &[],
            read(Cgroup::memory_max),
        );
        registry.gauge_fn(
            "elitea_engine_memory_usage_bytes",
            "The container's memory use (cgroup memory.current); no sample when unreadable.",
            &[],
            &[],
            read(Cgroup::memory_current),
        );
        registry.counter_fn(
            "elitea_engine_oom_kills_total",
            "Processes of the container the kernel killed for memory (cgroup memory.events oom_kill); no sample when unreadable.",
            &[],
            &[],
            read(Cgroup::oom_kills),
        );
        Self {
            registry: Arc::new(registry),
            server,
            model,
        }
    }

    /// The registry the listener encodes.
    #[must_use]
    pub fn registry(&self) -> &Arc<Registry> {
        &self.registry
    }

    /// The gRPC server series, for the server's layer.
    #[must_use]
    pub fn server(&self) -> Arc<ServerMetrics> {
        Arc::clone(&self.server)
    }

    /// One model call of `operation` ended with `outcome` (indexes into
    /// [`MODEL_OPERATIONS`] and [`MODEL_OUTCOMES`]).
    fn model_call(&self, operation: usize, outcome: usize) {
        let Some(series) = self.model.get(operation) else {
            return;
        };
        if let Some(counter) = series.requests.get(outcome) {
            counter.inc();
        }
        if outcome == FAILED {
            series.errors.inc();
        }
    }
}

impl Default for EngineMetrics {
    fn default() -> Self {
        Self::new()
    }
}

static GLOBAL: OnceLock<EngineMetrics> = OnceLock::new();

/// The process's series. Recording is cheap whether or not a listener runs.
#[must_use]
pub fn global() -> &'static EngineMetrics {
    GLOBAL.get_or_init(EngineMetrics::new)
}

/// Start the listener on `address` for `metrics`. `None` or an empty
/// address: no listener, nothing bound.
///
/// # Errors
///
/// The parse or bind error of the address.
pub async fn start(
    address: Option<&str>,
    metrics: &EngineMetrics,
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

/// Start the process's listener from [`METRICS_ADDR_ENV`]. A bad or busy
/// address is logged and the engine serves on without metrics: the series
/// are an operator's view, never a reason to stop serving the host.
#[must_use]
pub async fn start_from_env() -> Option<tokio::task::JoinHandle<()>> {
    let address = std::env::var(METRICS_ADDR_ENV).ok();
    match start(address.as_deref(), global()).await {
        Ok(Some((local, task))) => {
            tracing::info!(event = "engine_metrics_listener_started", address = %local);
            Some(task)
        }
        Ok(None) => None,
        Err(error) => {
            tracing::error!(
                event = "engine_metrics_listener_failed",
                %error,
                "the metrics listener did not start; serving without it"
            );
            None
        }
    }
}

/// The tracing layer that counts the model calls: it watches the
/// `engine.model.request` spans and nothing else (its own filter), and
/// counts each one when it closes, by its `operation` and `outcome` fields.
/// [`crate::telemetry`] installs it.
#[must_use]
pub fn model_layer<S>() -> impl Layer<S>
where
    S: Subscriber + for<'a> LookupSpan<'a>,
{
    ModelRequestLayer.with_filter(filter_fn(|metadata: &Metadata<'_>| {
        metadata.is_span() && metadata.name() == MODEL_SPAN
    }))
}

struct ModelRequestLayer;

/// What a model span carries so far.
struct ModelCall {
    operation: usize,
    outcome: usize,
}

#[derive(Default)]
struct Fields {
    operation: Option<usize>,
    outcome: Option<usize>,
}

impl Visit for Fields {
    fn record_str(&mut self, field: &Field, value: &str) {
        match field.name() {
            "operation" => self.operation = Some(operation_index(value)),
            "outcome" => self.outcome = Some(outcome_index(value)),
            _ => {}
        }
    }

    fn record_debug(&mut self, _field: &Field, _value: &dyn std::fmt::Debug) {}
}

impl<S> Layer<S> for ModelRequestLayer
where
    S: Subscriber + for<'a> LookupSpan<'a>,
{
    fn on_new_span(&self, attributes: &Attributes<'_>, id: &Id, context: Context<'_, S>) {
        if attributes.metadata().name() != MODEL_SPAN {
            return;
        }
        let mut fields = Fields::default();
        attributes.record(&mut fields);
        if let Some(span) = context.span(id) {
            span.extensions_mut().insert(ModelCall {
                operation: fields.operation.unwrap_or(MODEL_OPERATIONS.len() - 1),
                outcome: fields.outcome.unwrap_or(UNKNOWN_OUTCOME),
            });
        }
    }

    fn on_record(&self, id: &Id, values: &Record<'_>, context: Context<'_, S>) {
        let Some(span) = context.span(id) else {
            return;
        };
        let mut extensions = span.extensions_mut();
        let Some(call) = extensions.get_mut::<ModelCall>() else {
            return;
        };
        let mut fields = Fields::default();
        values.record(&mut fields);
        if let Some(outcome) = fields.outcome {
            call.outcome = outcome;
        }
    }

    fn on_close(&self, id: Id, context: Context<'_, S>) {
        let Some(span) = context.span(&id) else {
            return;
        };
        if let Some(call) = span.extensions_mut().remove::<ModelCall>() {
            global().model_call(call.operation, call.outcome);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tracing_subscriber::layer::SubscriberExt as _;

    #[test]
    fn model_spans_are_counted_by_operation_and_outcome() {
        let subscriber = tracing_subscriber::registry().with(model_layer());
        tracing::subscriber::with_default(subscriber, || {
            let span = tracing::info_span!(
                "engine.model.request",
                operation = "Embedding",
                outcome = tracing::field::Empty,
            );
            span.record("outcome", "failed");
            drop(span);
            let other = tracing::info_span!(
                "engine.model.request",
                operation = "Something new",
                outcome = "responded",
            );
            drop(other);
            // Not a model span: not counted.
            drop(tracing::info_span!("engine.other", operation = "Embedding"));
        });
        let text = global().registry().encode();
        for line in [
            "elitea_engine_model_requests_total{operation=\"embedding\",outcome=\"failed\"} 1\n",
            "elitea_engine_model_request_errors_total{operation=\"embedding\"} 1\n",
            "elitea_engine_model_requests_total{operation=\"other\",outcome=\"responded\"} 1\n",
        ] {
            assert!(text.contains(line), "{line} in\n{text}");
        }
        assert!(!text.contains("Something new"), "{text}");
    }

    #[test]
    fn the_memory_figures_are_read_at_scrape_and_absent_without_a_cgroup() {
        let dir =
            std::env::temp_dir().join(format!("engine-metrics-cgroup-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap_or_else(|error| panic!("{error}"));
        std::fs::write(dir.join("memory.max"), "1073741824\n")
            .unwrap_or_else(|error| panic!("{error}"));
        std::fs::write(dir.join("memory.current"), "52428800\n")
            .unwrap_or_else(|error| panic!("{error}"));
        std::fs::write(dir.join("memory.events"), "low 0\noom 1\noom_kill 2\n")
            .unwrap_or_else(|error| panic!("{error}"));
        let text = EngineMetrics::with_cgroup(Some(Cgroup::at(&dir)))
            .registry()
            .encode();
        assert!(
            text.contains("elitea_engine_memory_limit_bytes 1073741824\n"),
            "{text}"
        );
        assert!(
            text.contains("elitea_engine_memory_usage_bytes 52428800\n"),
            "{text}"
        );
        assert!(text.contains("elitea_engine_oom_kills_total 2\n"), "{text}");
        std::fs::write(dir.join("memory.max"), "max\n").unwrap_or_else(|error| panic!("{error}"));
        let text = EngineMetrics::with_cgroup(Some(Cgroup::at(&dir)))
            .registry()
            .encode();
        assert!(
            !text.contains("\nelitea_engine_memory_limit_bytes "),
            "{text}"
        );
        let text = EngineMetrics::with_cgroup(None).registry().encode();
        assert!(
            text.contains("# TYPE elitea_engine_oom_kills_total counter\n"),
            "{text}"
        );
        assert!(!text.contains("\nelitea_engine_oom_kills_total "), "{text}");
        let _ = std::fs::remove_dir_all(&dir);
    }
}
