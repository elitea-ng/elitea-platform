//! The service's Prometheus series (ADR-0058 §11, E8.10), served as
//! `GET /metrics` on the probe listener ([`crate::health`]): one port, the
//! probe listener's limits.
//!
//! - the gRPC server series of `elitea-metrics`' `grpc` layer, per RPC of
//!   `VectorService` ([`crate::service::TRACED_METHODS`]):
//!   `rpc_server_requests_total`, `rpc_server_errors_total`,
//!   `rpc_server_duration_seconds` and `rpc_server_in_flight_requests`;
//! - every Qdrant call, by operation ([`QDRANT_OPERATIONS`]):
//!   `elitea_vector_qdrant_request_duration_seconds` and
//!   `elitea_vector_qdrant_request_errors_total`;
//! - `elitea_vector_ready`: 1 when the readiness check passes, else 0;
//!   checked at every scrape (and every `/readyz`).
//!
//! Every label is a closed enumeration: an RPC method, a gRPC code name or a
//! Qdrant operation. No series names a space, collection, project,
//! repository or document. Every series exists at zero from the first
//! scrape.

use std::future::Future;
use std::sync::{Arc, OnceLock};
use std::time::{Duration, Instant};

use elitea_metrics::grpc::ServerMetrics;
use elitea_metrics::{Counter, DURATION_SECONDS_BUCKETS, Gauge, Histogram, Registry};

/// The Qdrant operations the service calls: the label values of the Qdrant
/// series. A call under any other name is recorded as `other`.
pub const QDRANT_OPERATIONS: &[&str] = &[
    "collection_exists",
    "collection_info",
    "count",
    "create_collection",
    "create_field_index",
    "delete_points",
    "facet",
    "health_check",
    "list_collections",
    "query",
    "scroll",
    "set_payload",
    "upsert_points",
    "other",
];

const OPERATION_LABEL: &[&str] = &["operation"];

struct QdrantOperation {
    duration: Histogram,
    errors: Counter,
}

/// Every series of the service, with its pre-built handles.
pub struct VectorMetrics {
    registry: Arc<Registry>,
    server: Arc<ServerMetrics>,
    qdrant: Vec<QdrantOperation>,
    ready: Gauge,
}

impl Default for VectorMetrics {
    fn default() -> Self {
        Self::new()
    }
}

impl VectorMetrics {
    #[must_use]
    pub fn new() -> Self {
        let mut registry = Registry::new();
        let server = Arc::new(ServerMetrics::new(
            &mut registry,
            crate::service::TRACED_METHODS,
        ));
        let qdrant = QDRANT_OPERATIONS
            .iter()
            .map(|operation| QdrantOperation {
                duration: registry.histogram(
                    "elitea_vector_qdrant_request_duration_seconds",
                    "Duration of the service's calls to Qdrant, by operation.",
                    DURATION_SECONDS_BUCKETS,
                    OPERATION_LABEL,
                    &[*operation],
                ),
                errors: registry.counter(
                    "elitea_vector_qdrant_request_errors_total",
                    "The service's calls to Qdrant that failed, by operation.",
                    OPERATION_LABEL,
                    &[*operation],
                ),
            })
            .collect();
        let ready = registry.gauge(
            "elitea_vector_ready",
            "1 when the readiness check (made at scrape and at /readyz) passes: Qdrant answers, the serving certificate is valid for more than an hour and elitea-main accepts this service's introspection; else 0.",
            &[],
            &[],
        );
        Self {
            registry: Arc::new(registry),
            server,
            qdrant,
            ready,
        }
    }

    /// The registry `/metrics` encodes.
    #[must_use]
    pub fn registry(&self) -> &Arc<Registry> {
        &self.registry
    }

    /// The gRPC server series, for the listener's layer
    /// (`elitea_metrics::grpc::ServerMetricsLayer`).
    #[must_use]
    pub fn server(&self) -> Arc<ServerMetrics> {
        Arc::clone(&self.server)
    }

    /// One Qdrant call to `operation` took `elapsed`; `ok` says whether it
    /// succeeded.
    pub fn qdrant_call(&self, operation: &str, elapsed: Duration, ok: bool) {
        let index = QDRANT_OPERATIONS
            .iter()
            .position(|known| *known == operation)
            .unwrap_or(QDRANT_OPERATIONS.len() - 1);
        if let Some(series) = self.qdrant.get(index) {
            series.duration.observe_duration(elapsed);
            if !ok {
                series.errors.inc();
            }
        }
    }

    /// The readiness check answered `ready`.
    pub fn set_ready(&self, ready: bool) {
        self.ready.set(i64::from(ready));
    }
}

static GLOBAL: OnceLock<VectorMetrics> = OnceLock::new();

/// The process's series. Recording is cheap whether or not anything scrapes.
#[must_use]
pub fn global() -> &'static VectorMetrics {
    GLOBAL.get_or_init(VectorMetrics::new)
}

/// Await one Qdrant call, recording its duration and outcome under
/// `operation` (one of [`QDRANT_OPERATIONS`]).
///
/// # Errors
///
/// The call's own error, unchanged.
pub async fn qdrant<T, E>(
    operation: &'static str,
    call: impl Future<Output = Result<T, E>>,
) -> Result<T, E> {
    let start = Instant::now();
    // Boxed: the Qdrant client's futures are large, and this wrapper would
    // otherwise copy each one into every caller's state machine.
    let result = Box::pin(call).await;
    global().qdrant_call(operation, start.elapsed(), result.is_ok());
    result
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Every Qdrant call site names an operation of the closed list: a new
    /// one without a line here would be counted as `other`.
    #[test]
    fn every_call_site_names_a_listed_operation() {
        const CALL: &str = "crate::metrics::qdrant(";
        let mut sites = 0;
        for source in [include_str!("store.rs"), include_str!("service.rs")] {
            for (index, _) in source.match_indices(CALL) {
                let name = source[index + CALL.len()..]
                    .trim_start()
                    .strip_prefix('"')
                    .and_then(|rest| rest.split('"').next())
                    .unwrap_or_default();
                assert!(
                    QDRANT_OPERATIONS.contains(&name) && name != "other",
                    "{name:?} is not in QDRANT_OPERATIONS"
                );
                sites += 1;
            }
        }
        // Every Qdrant call of the service goes through the wrapper.
        assert!(sites >= 18, "{sites} call sites");
    }

    #[test]
    fn an_unlisted_operation_is_other() {
        let metrics = VectorMetrics::new();
        metrics.qdrant_call("made_up", Duration::from_millis(5), false);
        let text = metrics.registry().encode();
        assert!(
            text.contains("elitea_vector_qdrant_request_errors_total{operation=\"other\"} 1\n"),
            "{text}"
        );
        assert!(!text.contains("made_up"), "{text}");
    }

    #[test]
    fn the_readiness_gauge_follows_the_last_check() {
        let metrics = VectorMetrics::new();
        assert!(
            metrics
                .registry()
                .encode()
                .contains("elitea_vector_ready 0\n")
        );
        metrics.set_ready(true);
        assert!(
            metrics
                .registry()
                .encode()
                .contains("elitea_vector_ready 1\n")
        );
        metrics.set_ready(false);
        assert!(
            metrics
                .registry()
                .encode()
                .contains("elitea_vector_ready 0\n")
        );
    }
}
