//! A test tool for graph search on Qdrant (ADR-0055 Amendment 2, Q0.4).
//!
//! It is not a product feature: no service links it and no image holds it.
//! It writes only to a collection whose name starts with
//! [`layout::TEST_PREFIX`], at an address the caller names
//! ([`layout::Address`]), and it makes no model call: every embedding comes
//! from the caller.
//!
//! * [`model`]: the input records and the scope of a graph;
//! * [`ids`]: deterministic point ids (UUID v5);
//! * [`layout`]: payload keys, indexes, the guarded names;
//! * [`filter`]: the scope and visibility filters;
//! * [`points`]: records to Qdrant points;
//! * [`store`]: create, load, drop, and the three reads;
//! * [`quality`]: the runner of the quality test (Q0.5);
//! * [`rank`]: the pure ranking and fusion;
//! * [`search`]: the variants A, B, C and D;
//! * [`synth`]: the seeded generator of a synthetic graph;
//! * [`measure`]: the latency measurement with several clients.

pub mod error;
pub mod filter;
pub mod ids;
pub mod layout;
pub mod measure;
pub mod model;
pub mod points;
pub mod quality;
pub mod rank;
pub mod search;
pub mod store;
pub mod synth;

pub use error::Error;
