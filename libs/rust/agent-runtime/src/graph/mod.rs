//! Pipeline graph nodes and value types that carry no cloud coupling.
//!
//! ADK-Rust owns graph execution. These modules own the stricter YAML
//! contract and the durable node extensions that are not part of the
//! upstream `Checkpoint` model. The compiler and the nodes that still reach
//! the worker's transport, sandbox or state modules stay in the worker until
//! their stage of `EXTRACTION.md`; the worker re-exports these modules at
//! their old paths (`crate::agents::graph::<module>`).
#![expect(
    clippy::missing_errors_doc,
    reason = "moved verbatim from the worker, where these items were crate-private; \
              each error type documents its codes, and per-function `# Errors` \
              sections follow when the module's public API is reviewed"
)]

use crate::bounded_yaml::YamlBudget;

/// Bounds a stored pipeline document, and every node fragment taken from it, after
/// anchor/alias expansion.
pub const PIPELINE_YAML_BUDGET: YamlBudget = YamlBudget {
    nodes: 131_072,
    scalar_bytes: 1024 * 1024,
    depth: 64,
};

pub mod application_activation;
pub mod code_platform_drive;
pub mod db_action;
pub mod fanout;
pub mod fanout_budget;
pub mod fanout_progress;
pub mod fanout_trace;
pub mod hitl;
pub mod http_action;
pub mod llm_failure;
pub mod node_recovery;
pub mod node_settings;
pub mod parallel_control;
pub mod printer;
pub mod router;
pub mod state_modifier;
mod state_modifier_compat;
#[cfg(test)]
mod state_modifier_compat_tests;
#[cfg(test)]
mod state_modifier_tests;
pub mod state_reducers;
pub mod template_bounds;
#[cfg(test)]
mod template_bounds_tests;
pub mod turn_checkpointer;
pub mod yaml;
