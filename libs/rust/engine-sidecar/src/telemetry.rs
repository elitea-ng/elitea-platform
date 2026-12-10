//! Process tracing for an engine: JSON log lines on stderr, and the spans
//! exported over OTLP when the deployment asks for it.
//!
//! The switches are the OpenTelemetry SDK's own, read as the agent worker
//! reads them (`services/elitea-worker-rust/src/diagnostics.rs`), so one
//! collector setting covers both: export is on when
//! `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` or `OTEL_EXPORTER_OTLP_ENDPOINT` is
//! set and `OTEL_SDK_DISABLED` is not `true`; the protocol is HTTP/protobuf
//! unless `OTEL_EXPORTER_OTLP_PROTOCOL=grpc` asks for OTLP/gRPC with mutual
//! TLS ([`crate::otlp`], ADR-0058 E8.6b3).
//! The model client's `engine.model.request` span is the one a collector
//! reads per model call.
//!
//! Log lines (ADR-0058 section 11, E8.11b and E8.11c) are the agent
//! worker's operator stream (`elitea_faults::OperatorJsonLayer`): one JSON
//! object per event with `time`, `level`, `msg`, `target`, `span`, then
//! `trace_id` and `span_id` when the event's span has a valid OpenTelemetry
//! context (export on), then `service` and `version` (what [`init`] is
//! given), then the event's and the spans' fields. Every message and string
//! field passes the shared secret patterns first (`elitea_faults::redaction`).
//! Events follow `RUST_LOG` (default `info`); spans at `INFO` or above are
//! always seen, so a `warn` line inside an `info` span keeps its span and
//! trace ids under `RUST_LOG=warn`. The stream is still
//! stderr: a worker child's stderr is relayed by its parent (the `DeepWiki`
//! engine's generation child), and the container runtime collects it. The
//! exporter takes what `RUST_LOG` lets through plus, always, the spans at
//! `INFO` or above and the gRPC trace layer's spans ([`init`]), or only
//! named span targets ([`init_spans_only`]).
//!
//! [`install_crypto_provider`] is the first call of every engine's `main`:
//! the engines link both rustls providers, and with two linked rustls has
//! no process default.
//!
//! Telemetry never fails a start: an exporter that cannot be built is
//! reported on stderr and the process runs without it.
//!
//! The sampler is the SDK's, which reads `OTEL_TRACES_SAMPLER` and
//! `OTEL_TRACES_SAMPLER_ARG` (default parent-based always-on), the variables
//! the Go services read (ADR-0058 E8.1).

pub use crate::otlp::install_crypto_provider;
use opentelemetry::trace::TraceContextExt as _;
use opentelemetry::trace::TracerProvider as _;
use opentelemetry_sdk::Resource;
use opentelemetry_sdk::runtime;
use opentelemetry_sdk::trace::SdkTracerProvider;
use opentelemetry_sdk::trace::span_processor_with_async_runtime::BatchSpanProcessor;
use tracing_subscriber::EnvFilter;
use tracing_subscriber::Layer;
use tracing_subscriber::filter::{FilterExt as _, filter_fn};
use tracing_subscriber::layer::SubscriberExt as _;
use tracing_subscriber::util::SubscriberInitExt as _;

const OTEL_DISABLED: &str = "OTEL_SDK_DISABLED";
const OTEL_ENDPOINT: &str = "OTEL_EXPORTER_OTLP_ENDPOINT";
const OTEL_TRACES_ENDPOINT: &str = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT";

/// How long a shutdown waits for the last spans (the worker's value).
pub const SHUTDOWN_TIMEOUT: std::time::Duration = std::time::Duration::from_secs(5);

/// The installed tracing. Keep it for the life of the process and call
/// [`Telemetry::shutdown`] before exit, so the last spans are flushed.
#[must_use]
pub struct Telemetry {
    provider: Option<SdkTracerProvider>,
}

impl Telemetry {
    /// Whether spans are exported.
    #[must_use]
    pub fn exporting(&self) -> bool {
        self.provider.is_some()
    }

    /// Flush and stop the exporter, waiting at most [`SHUTDOWN_TIMEOUT`]
    /// (nothing when export is off). The flush blocks, so it runs off the
    /// async workers.
    pub async fn shutdown(self) {
        let Some(provider) = self.provider else {
            return;
        };
        let flushed =
            tokio::task::spawn_blocking(move || provider.shutdown_with_timeout(SHUTDOWN_TIMEOUT))
                .await;
        if !matches!(flushed, Ok(Ok(()))) {
            eprintln!("telemetry: the span exporter did not shut down cleanly");
        }
    }
}

/// Whether the environment turns span export on (see the module docs).
#[must_use]
pub fn export_enabled(
    disabled: Option<&str>,
    traces_endpoint: Option<&str>,
    endpoint: Option<&str>,
) -> bool {
    if disabled.is_some_and(|value| value.trim().eq_ignore_ascii_case("true")) {
        return false;
    }
    [traces_endpoint, endpoint]
        .into_iter()
        .flatten()
        .any(|value| !value.trim().is_empty())
}

/// The `tracing` target of the gRPC trace layer's spans (`elitea-trace-grpc`).
/// [`init`] exports them whatever `RUST_LOG` says: quieting the log lines
/// must not silently stop the hop spans.
pub const TRACE_GRPC_TARGET: &str = "elitea_trace_grpc";

/// Install the process's tracing as `service_name` at `version` (the
/// binary's `env!("CARGO_PKG_VERSION")`): the OTLP `service.name`, and the
/// `service` and `version` of every log line. Must run inside a Tokio
/// runtime (the batch exporter is a task on it). A second call in one
/// process installs nothing and exports nothing.
///
/// The exporter takes what `RUST_LOG` lets through (default `info`), every
/// span at `INFO` or above, and the gRPC trace layer's spans
/// ([`TRACE_GRPC_TARGET`]) always.
pub fn init(service_name: &'static str, version: &'static str) -> Telemetry {
    install(service_name, version, Export::Filtered)
}

/// [`init`] for a process whose spans and log lines may name what it handles
/// (the document extractor's carry file names and skip details): only the
/// spans whose `tracing` target is one of `targets` (or under one, `a::b`
/// under `a`) are exported, whatever `RUST_LOG` says, and never an event, so
/// a log line or a dependency's span never leaves the process through the
/// span exporter. Log lines on stderr are the same as [`init`]'s.
pub fn init_spans_only(
    service_name: &'static str,
    version: &'static str,
    targets: &'static [&'static str],
) -> Telemetry {
    install(service_name, version, Export::SpansOf(targets))
}

/// What the span exporter takes.
#[derive(Clone, Copy)]
enum Export {
    /// `RUST_LOG`'s selection, events included, and the trace layer's spans.
    Filtered,
    /// Only spans of these targets.
    SpansOf(&'static [&'static str]),
}

/// Whether `target` is one of `allowed` or a module under one.
fn target_in(target: &str, allowed: &[&str]) -> bool {
    allowed.iter().any(|allowed| {
        target
            .strip_prefix(allowed)
            .is_some_and(|rest| rest.is_empty() || rest.starts_with("::"))
    })
}

/// Whether `metadata` is a span at `INFO` or above (`INFO`, `WARN`,
/// `ERROR`). The log layer and the filtered exporter take such spans
/// whatever `RUST_LOG` says, so a `warn` line written inside an `info` span
/// keeps its `span`, its span fields and its trace ids under
/// `RUST_LOG=warn`: quieting the lines must not cut them off their trace.
fn span_at_info_or_above(metadata: &tracing::Metadata<'_>) -> bool {
    metadata.is_span() && *metadata.level() <= tracing::Level::INFO
}

/// The log layer: the operator stream on stderr; `filter` selects it.
fn log_layer<S, F>(
    service_name: &'static str,
    version: &'static str,
    filter: F,
) -> impl Layer<S> + Send + Sync
where
    S: tracing::Subscriber + for<'span> tracing_subscriber::registry::LookupSpan<'span>,
    F: tracing_subscriber::layer::Filter<S> + Send + Sync + 'static,
{
    elitea_faults::OperatorJsonLayer::new(std::io::stderr)
        .with_redactor(elitea_faults::redaction::redact)
        .with_trace_ids(current_trace_ids)
        .with_service(service_name, version)
        .with_filter(filter)
}

/// The OpenTelemetry ids of the event's span, for a line's `trace_id` and
/// `span_id`; `None` with no valid context (export off: no OpenTelemetry
/// layer in `dispatch`, or a span that layer does not see).
fn current_trace_ids(
    id: &tracing::span::Id,
    dispatch: &tracing::Dispatch,
) -> Option<elitea_faults::TraceIds> {
    let context = tracing_opentelemetry::get_otel_context(id, dispatch)?;
    let span = context.span();
    let span_context = span.span_context();
    span_context.is_valid().then(|| elitea_faults::TraceIds {
        trace_id: span_context.trace_id().to_bytes(),
        span_id: span_context.span_id().to_bytes(),
    })
}

fn install(service_name: &'static str, version: &'static str, export: Export) -> Telemetry {
    type Boxed = Box<dyn Layer<tracing_subscriber::Registry> + Send + Sync>;
    let filter = || EnvFilter::try_from_default_env().unwrap_or_else(|_| EnvFilter::new("info"));
    // Events as `RUST_LOG` selects them, and the spans they sit in.
    let fmt = log_layer(
        service_name,
        version,
        filter().or(filter_fn(span_at_info_or_above)),
    );
    let provider = provider(service_name);
    let otel = provider.as_ref().map(|provider| -> Boxed {
        let layer = tracing_opentelemetry::layer().with_tracer(provider.tracer(service_name));
        match export {
            Export::Filtered => layer
                .with_filter(filter().or(filter_fn(|metadata: &tracing::Metadata<'_>| {
                    span_at_info_or_above(metadata)
                        || (metadata.is_span()
                            && target_in(metadata.target(), &[TRACE_GRPC_TARGET]))
                })))
                .boxed(),
            Export::SpansOf(targets) => layer
                .with_filter(filter_fn(move |metadata: &tracing::Metadata<'_>| {
                    metadata.is_span() && target_in(metadata.target(), targets)
                }))
                .boxed(),
        }
    });
    let subscriber = tracing_subscriber::registry().with(otel).with(fmt);
    // The model-call counters of the metrics endpoint (ADR-0058 E8.10): a
    // layer with its own filter, which sees the model spans and nothing else.
    #[cfg(feature = "metrics")]
    let subscriber = subscriber.with(crate::metrics::model_layer());
    if subscriber.try_init().is_err() {
        // Already installed (a test, or a second call): keep the first.
        if let Some(provider) = provider {
            let _ = provider.shutdown();
        }
        return Telemetry { provider: None };
    }
    Telemetry { provider }
}

/// The OTLP/HTTP exporter's client, `None` (reported on stderr) when it
/// cannot be built. An explicit client: the exporter's implicit one falls
/// back to `Client::new()`, which panics when the trust store is
/// unreadable. Building it needs a process rustls provider
/// ([`install_crypto_provider`]) in a build that links two.
#[must_use]
pub fn http_client() -> Option<reqwest::Client> {
    match reqwest::Client::builder().build() {
        Ok(client) => Some(client),
        Err(error) => {
            eprintln!("telemetry: no HTTP client for the span exporter: {error}");
            None
        }
    }
}

fn provider(service_name: &'static str) -> Option<SdkTracerProvider> {
    let read = |name: &str| std::env::var(name).ok();
    if !export_enabled(
        read(OTEL_DISABLED).as_deref(),
        read(OTEL_TRACES_ENDPOINT).as_deref(),
        read(OTEL_ENDPOINT).as_deref(),
    ) {
        return None;
    }
    // A refused configuration (half-set client pair, certificates beside a
    // plaintext endpoint, an unknown protocol) is reported and export stays
    // off: telemetry never fails an engine's start, and never falls back to
    // plaintext.
    let exporter =
        match crate::otlp::span_exporter(&crate::otlp::OtlpSettings::from_process(), http_client) {
            Ok(exporter) => exporter,
            Err(error) => {
                eprintln!("telemetry: the span exporter cannot start, export off: {error}");
                return None;
            }
        };
    let resource = Resource::builder().with_service_name(service_name).build();
    Some(
        SdkTracerProvider::builder()
            .with_span_processor(BatchSpanProcessor::builder(exporter, runtime::Tokio).build())
            .with_resource(resource)
            .build(),
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_target_matches_itself_and_its_modules_only() {
        let allowed = ["elitea_doc_extractor::trace"];
        assert!(target_in("elitea_doc_extractor::trace", &allowed));
        assert!(target_in("elitea_doc_extractor::trace::inner", &allowed));
        assert!(!target_in("elitea_doc_extractor::tracer", &allowed));
        assert!(!target_in("elitea_doc_extractor", &allowed));
        assert!(!target_in("elitea_doc_extract", &allowed));
        assert!(!target_in("xberg::pdf", &allowed));
        assert!(!target_in("anything", &[]));
    }

    #[cfg(feature = "server")]
    #[test]
    fn the_always_exported_target_is_the_trace_layers() {
        assert_eq!(TRACE_GRPC_TARGET, elitea_trace_grpc::TARGET);
    }

    #[test]
    fn export_follows_the_sdk_switches() {
        assert!(!export_enabled(None, None, None));
        assert!(!export_enabled(None, Some(" "), None));
        assert!(export_enabled(None, None, Some("http://collector:4318")));
        assert!(export_enabled(
            None,
            Some("http://collector:4318/v1/traces"),
            None
        ));
        assert!(!export_enabled(
            Some("TRUE"),
            None,
            Some("http://collector:4318")
        ));
        assert!(export_enabled(
            Some("false"),
            None,
            Some("http://collector:4318")
        ));
    }
}
