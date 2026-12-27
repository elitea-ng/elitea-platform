//! What extraction writes down: entities, relations and claims, each with
//! the chunk and the document it was read from.
//!
//! The records are plain data and serialise as they are, so a caller can
//! cache a chunk's extraction (keyed by the chunk's content hash and
//! [`PROMPT_VERSION`](crate::prompts::PROMPT_VERSION)) and give it back to
//! [`resolve`](crate::resolve) later without asking the model again.

use serde::{Deserialize, Serialize};

/// Where a record was read: a chunk of a document. Both are the caller's
/// opaque identifiers. Ordered by document, then chunk.
#[derive(Debug, Clone, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
pub struct Origin {
    pub document: String,
    pub chunk: String,
}

impl Origin {
    #[must_use]
    pub fn new(document: impl Into<String>, chunk: impl Into<String>) -> Self {
        Self {
            document: document.into(),
            chunk: chunk.into(),
        }
    }
}

/// An entity as one chunk names it. `kind` is a normalised type
/// ([`normalise::kind`](crate::normalise::kind)).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Entity {
    pub name: String,
    #[serde(rename = "type")]
    pub kind: String,
    pub description: String,
    pub origin: Origin,
}

/// One end of a relation: the entity of the same chunk it names.
#[derive(Debug, Clone, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
pub struct Endpoint {
    pub name: String,
    #[serde(rename = "type")]
    pub kind: String,
}

/// A relation between two entities of one chunk. `kind` is a short
/// normalised verb phrase such as `depends_on`; `weight` is the model's
/// strength between 0 and 1.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Relation {
    pub source: Endpoint,
    pub target: Endpoint,
    #[serde(rename = "type")]
    pub kind: String,
    pub description: String,
    pub weight: f64,
    pub origin: Origin,
}

/// A statement a chunk makes, with the entity it is about when it has one.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Claim {
    pub text: String,
    pub subject: Option<Endpoint>,
    pub origin: Origin,
}

/// Everything extracted from one chunk, or from many (the order is the
/// order of reading).
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct Extraction {
    pub entities: Vec<Entity>,
    pub relations: Vec<Relation>,
    pub claims: Vec<Claim>,
}
