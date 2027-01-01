//! What a toolkit that acts as the signed-in Microsoft person is built from:
//! its credential ([`config`]), its arguments ([`arguments`]) and its tools
//! ([`toolset`]) over one account ([`graph`]), whose
//! changes are sent once ([`send_once`]) and name what they change
//! ([`named`]). Outlook and Calendar use it,
//! with the same Outlook credential. The HTTP client is
//! `microsoft_graph_common`.

pub(in crate::toolkits) mod arguments;
pub(in crate::toolkits) mod config;
pub(in crate::toolkits) mod graph;
pub(in crate::toolkits) mod named;
pub(in crate::toolkits) mod send_once;
pub(in crate::toolkits) mod toolset;
