//! Code execution transport; runtime access is exclusive to the supervisor feature.
pub mod browser_session;
#[cfg(feature = "sandbox-supervisor")]
pub mod browser_session_agent;
#[cfg(feature = "sandbox-supervisor")]
pub mod browser_session_docker;
#[cfg(feature = "sandbox-supervisor")]
pub mod browser_session_lifetime;
#[cfg(feature = "sandbox-supervisor")]
pub mod browser_session_profile;
#[cfg(feature = "sandbox-supervisor")]
pub mod browser_session_service;
#[cfg(all(test, feature = "sandbox-supervisor"))]
mod browser_session_service_tests;
pub(crate) mod cargo_dependency_bundle;
pub mod client;
pub mod code_packages;
pub(crate) mod code_platform_owner;
pub use code_platform_owner::RetainedRuntimeKind;
pub(crate) mod code_recovery;
pub mod compiled_profile_config;
pub(crate) mod compiled_snapshot;
pub mod dependency_bundle;
pub mod dependency_cache;
#[cfg(feature = "sandbox-supervisor")]
pub mod dependency_content;
#[cfg(all(test, feature = "sandbox-supervisor"))]
mod dependency_runtime_docker_tests;
pub(crate) mod dispatch;
#[cfg(feature = "sandbox-supervisor")]
pub mod docker_supervisor;
#[cfg(feature = "sandbox-supervisor")]
pub mod kubernetes;
#[cfg(feature = "sandbox-supervisor")]
pub mod ledger;
#[cfg(feature = "sandbox-supervisor")]
pub mod material;
pub mod native_bundle;
pub(crate) mod node_dependency_bundle;
#[cfg(feature = "sandbox-supervisor")]
pub mod peer_identity;
pub(crate) mod platform_client_binding;
pub mod preparation;
#[cfg(feature = "sandbox-supervisor")]
pub mod process;
pub mod request;
#[cfg(feature = "sandbox-supervisor")]
pub mod runtime;
pub mod runtime_loss;
#[cfg(feature = "sandbox-supervisor")]
pub mod runtime_workspace;
#[cfg(feature = "sandbox-supervisor")]
pub mod service;
#[cfg(feature = "sandbox-supervisor")]
pub mod signal_report;
pub mod skill_script;
#[cfg(feature = "sandbox-supervisor")]
pub mod skill_script_runtime;
// ADR-0059 R1.9: the reviewed allowlist of the worker's served methods and
// listener sites (internal_listener_allowlist.txt).
#[cfg(test)]
mod surface_allowlist_tests;
pub mod workspace;
pub mod workspace_run;
#[cfg(feature = "sandbox-supervisor")]
pub mod workspace_run_docker;
#[cfg(all(test, feature = "sandbox-supervisor"))]
mod workspace_run_docker_tests;
#[cfg(feature = "sandbox-supervisor")]
pub mod workspace_run_profile;
#[cfg(feature = "sandbox-supervisor")]
pub mod workspace_run_service;
