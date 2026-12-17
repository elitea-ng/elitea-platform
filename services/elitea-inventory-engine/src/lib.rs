//! The Rust-native Inventory engine (ADR-0027) behind the sub-application
//! host's engine sidecar socket.
//!
//! The socket protocol, the probe and process tracing are the shared
//! `elitea-engine-sidecar` crate's; what is Inventory's is here:
//!
//! * [`tools`] — the families and tools the socket admits;
//! * [`fixture`] — the canned graph every Inventory fixture runner replays;
//! * [`runner`] — what answers a tool;
//! * [`native`] — the native runner, over the graph store;
//! * [`retrieval`] — the read tools over a loaded graph;
//! * [`investigate`] — the model agent over the graph and its sources;
//! * [`graph`] — the knowledge graph, with the Python graph's semantics;
//! * [`store`] — the graph's PostgreSQL storage;
//! * [`transfer`] — `graph.json` imported into and exported from the store;
//! * [`ingest`] — a source's files into the graph;
//! * [`extract`] — what a model reads out of a file;
//! * [`communities`] — the graph's communities, labelled by a model;
//! * [`config`] — the `ELITEA_INVENTORY_*` settings.

pub mod clock;
pub mod communities;
pub mod config;
pub mod embed;
pub mod extract;
pub mod files;
pub mod fixture;
// The graph lives in the shared core (ADR-0029 decision 7); re-exported so
// every path in this crate stays the same.
pub use elitea_inventory_core::graph;
pub mod ingest;
pub mod investigate;
pub mod native;
pub mod retrieval;
pub mod runner;
pub mod store;
pub mod tools;
pub mod transfer;

use config::{ConfigError, RunnerKind, Settings};
use fixture::FixtureGraph;
use runner::{FixtureRunner, Runner};

/// The runner the settings name.
///
/// # Errors
///
/// The fixture graph cannot be read (the start fails rather than every tool).
pub fn build_runner(settings: &Settings) -> Result<Runner, ConfigError> {
    match settings.runner {
        RunnerKind::Unavailable => Ok(Runner::Unavailable),
        RunnerKind::Fixture => {
            let graph = FixtureGraph::load(settings.fixtures.as_deref())
                .map_err(|error| ConfigError(error.message))?;
            Ok(Runner::Fixture(FixtureRunner::new(
                graph,
                settings.fixture_step,
            )))
        }
        RunnerKind::Native => crate::native::NativeRunner::new(settings.clone())
            .map(Runner::Native)
            .map_err(|error| ConfigError(error.message)),
    }
}

/// The largest Invoke message this engine's sidecar reads. The default (2 MiB)
/// is below the host's SPI cap (4 MiB), and `import_graph` carries a graph
/// document the host read from a bucket (up to 64 MiB, the host's
/// `MaxGraphImportBytes`; JSON-escaped once in the arguments, which the host
/// bounds at 88 MiB). The socket is the host's alone.
pub const MAX_INVOKE_BYTES: usize = 96 << 20;

/// The largest `export_graph` document the tool returns, measured as it
/// travels: JSON-escaped (`ensure_ascii`) in the result line of the
/// sidecar stream. The host reads that stream one line at a time and caps a
/// line at 64 MiB (`engine.MaxStreamLineBytes` in
/// `services/elitea-subapp-host/internal/engine/engine.go`, which mirrors
/// this value as `engine.MaxExportDocumentBytes` and pins the headroom in a
/// drift test). The 4 MiB left over carries the line's envelope and the
/// export summary. A larger graph is refused before it is sent, with a
/// pointer to the engine's `export-graph` command, rather than failing in
/// the host as an unreadable line.
pub const MAX_EXPORT_DOCUMENT_BYTES: usize = 60 << 20;
