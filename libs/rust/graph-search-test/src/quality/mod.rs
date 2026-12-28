//! The runner of the quality test (ADR-0055 Amendment 2, Q0.5): which of the
//! four searches gives the better answers, on the owner's own models.
//!
//! The runner is orchestration. The extraction, the entity resolution, the
//! layout in Qdrant and the four searches are the code of
//! `elitea-graph-extract` and of this crate's own library; the chunks are
//! those of `elitea-doc-chunk` with the product's default settings. What is
//! new here is only the plumbing: the HTTP calls to a chat model and an
//! embedding model, a cache on disk of every answer of a model, the prompts
//! of the answer and of the judge, and the rows the report is computed from.
//!
//! * [`settings`]: every setting of a run, in one file;
//! * [`cache`]: the answers of the models, by a hash of what was asked;
//! * [`chat`], [`embed`]: the two models;
//! * [`corpus`], [`questions`]: what is read;
//! * [`extract_run`]: extraction of every chunk, with its cost;
//! * [`graph_build`]: resolution and the load into Qdrant;
//! * [`answer`]: the prompts and the answer context;
//! * [`run`]: the questions through the four variants, the answers and the verdicts;
//! * [`flow`]: the commands of the `graph-quality` binary;
//! * [`progress`]: the progress file.

pub mod answer;
pub mod args;
pub mod cache;
pub mod chat;
pub mod corpus;
pub mod embed;
pub mod extract_run;
pub mod flow;
pub mod graph_build;
pub mod progress;
pub mod questions;
pub mod rng;
pub mod run;
pub mod settings;
pub mod tokens;

/// The result type of the runner: a message for the person who runs it.
pub type Res<T> = Result<T, String>;
