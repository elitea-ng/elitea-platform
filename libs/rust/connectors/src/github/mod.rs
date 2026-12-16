//! GitHub: the toolkit configuration and the REST client (moved from
//! agent-runtime, ADR-0030 decision 3).

mod app_token;
pub mod client;
pub mod config;
#[cfg(feature = "content-source")]
pub mod source;

/// The longest remaining lifetime `GitHubRest::app_git_secret_lasting` can
/// be asked for.
pub use app_token::MAX_MIN_TTL;
