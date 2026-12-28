//! What ingestion needs of the model stage without a model: the Python
//! engine's prompts and type tables ([`assets`]), its two type normalisers
//! ([`types`]), and what the model stage gives one file
//! ([`ModelExtraction`]). The model calls themselves are the Inventory
//! engine's (`elitea_inventory_engine::extract`).

pub mod assets;
pub mod types;

use crate::ingest::parse::ParsedEntity;

/// What the model stage gave one file.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct ModelExtraction {
    /// File-level deduplicated entities, then facts.
    pub entities: Vec<ParsedEntity>,
    /// Chunks whose entity or fact extraction failed after every retry
    /// for a passing reason: any makes the file incomplete
    /// (`ingest::INCOMPLETE_VERSION`).
    pub failed_chunks: usize,
    /// Chunks whose model answer was unusable after every retry for a
    /// lasting reason (not JSON, JSON of the wrong form, a refused
    /// request): they give nothing, are not read again, and the run counts
    /// and reports them ([`Outcome::unreadable_model_answers`]).
    ///
    /// [`Outcome::unreadable_model_answers`]: crate::ingest::Outcome::unreadable_model_answers
    pub unreadable_chunks: usize,
    /// Items of usable answers that were not of the form asked for and were
    /// left out ([`Outcome::dropped_model_items`]). A chunk that is counted
    /// in `failed_chunks` is not also counted in `unreadable_chunks`.
    ///
    /// [`Outcome::dropped_model_items`]: crate::ingest::Outcome::dropped_model_items
    pub dropped_items: usize,
}
