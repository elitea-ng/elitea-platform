//! Graph extraction without I/O (ADR-0055 Amendment 2, test phase Q0).
//!
//! * [`json`]: repairing a model's malformed JSON answer.
//! * [`ask`]: asking a model until the answer parses.
//! * [`chunk`]: entities, relations and claims from one chunk of prose or a
//!   ticket, with the prompts of [`prompts`] and the names and types of
//!   [`normalise`].
//! * [`resolve`]: entity resolution over the extractions of many chunks.
//!
//! The crate does no I/O and starts no runtime. The model, the wait between
//! attempts and the embedder are closures of the caller, so every part is
//! tested with recorded answers.

pub mod ask;
pub mod chunk;
pub mod json;
pub mod normalise;
pub mod prompts;
pub mod record;
pub mod resolve;

pub use record::{Claim, Endpoint, Entity, Extraction, Origin, Relation};
