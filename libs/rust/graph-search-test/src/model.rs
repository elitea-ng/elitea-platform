//! The input records of the layout.
//!
//! These are this crate's own small types. A resolved graph of
//! `elitea-graph-extract` (PR 4716: `Graph` with `ResolvedEntity`,
//! `ResolvedRelation`) converts into them like this: an entity's `id`, `name`
//! and `kind` are copied, its description is its `descriptions` joined, and
//! its `chunk_ids` are the `chunk` of each of its `origins`; a relation's
//! `source` and `target` are entity ids, its `sentence` is `"<source name>
//! <kind with spaces> <target name>"` followed by its descriptions, and its
//! `chunk_ids` are the `chunk` of each of its `origins`; each chunk is read
//! with the document of its `Origin`. The caller embeds the texts. This crate
//! does not depend on that crate.

use std::collections::{BTreeMap, BTreeSet};

use crate::error::Error;

/// The three kinds of point of one collection.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Kind {
    /// A named thing; refers to the chunks that mention it.
    Entity,
    /// A fact between two entities; refers to them and to its chunks.
    Relation,
    /// A piece of a document, as plain search holds it.
    Chunk,
}

impl Kind {
    /// The value of the `kind` payload key.
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Entity => "entity",
            Self::Relation => "relation",
            Self::Chunk => "chunk",
        }
    }
}

/// What every point carries and every search is bound to.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Scope {
    /// The tenant.
    pub project: String,
    /// The index inside the project.
    pub namespace: String,
    /// The generation that is read; a new generation writes new points.
    pub generation: String,
}

/// A chunk of a document.
#[derive(Clone, Debug, PartialEq)]
pub struct ChunkIn {
    /// The caller's id of the chunk.
    pub id: String,
    /// The caller's id of its document.
    pub document: String,
    /// The text.
    pub text: String,
    /// The embedding of the text.
    pub vector: Vec<f32>,
    /// Whether the document is restricted: only readers named for it read it.
    pub restricted: bool,
}

/// An entity.
#[derive(Clone, Debug, PartialEq)]
pub struct EntityIn {
    /// The caller's id (the resolver's id).
    pub id: String,
    /// The name.
    pub name: String,
    /// The type, such as `service`.
    pub kind: String,
    /// The description.
    pub description: String,
    /// The embedding of name, type and description.
    pub vector: Vec<f32>,
    /// The chunks that mention it.
    pub chunk_ids: Vec<String>,
    /// The restricted documents it comes from; see [`Graph::derive_sources`].
    pub restricted_sources: Vec<String>,
}

/// A relation: a fact between two entities.
#[derive(Clone, Debug, PartialEq)]
pub struct RelationIn {
    /// The id of the source entity.
    pub source: String,
    /// The id of the target entity.
    pub target: String,
    /// The name of the source entity, kept on the point so that a hop needs
    /// no read of the entities.
    pub source_name: String,
    /// The name of the target entity.
    pub target_name: String,
    /// The type of the relation, such as `depends_on`.
    pub kind: String,
    /// The fact as a sentence.
    pub sentence: String,
    /// The embedding of the sentence.
    pub vector: Vec<f32>,
    /// The chunks that state it.
    pub chunk_ids: Vec<String>,
    /// The restricted documents it comes from, those of both ends included;
    /// see [`Graph::derive_sources`].
    pub restricted_sources: Vec<String>,
}

/// A batch of records.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Graph {
    /// The chunks.
    pub chunks: Vec<ChunkIn>,
    /// The entities.
    pub entities: Vec<EntityIn>,
    /// The relations.
    pub relations: Vec<RelationIn>,
}

type ChunkIndex = BTreeMap<String, (String, bool)>;

impl Graph {
    /// Fills `restricted_sources` of every entity and relation.
    ///
    /// An entity's sources are the documents of its restricted chunks. A
    /// relation's are those of its own restricted chunks and of both its
    /// entities: a fact that touches an entity derived from a restricted
    /// document is itself derived from it, so one rule on one array hides
    /// both, and a hidden entity can be the middle of no path.
    ///
    /// # Errors
    /// [`Error::Invalid`] when a record names a chunk or an entity the graph
    /// does not hold.
    pub fn derive_sources(&mut self) -> Result<(), Error> {
        let chunks: ChunkIndex = self
            .chunks
            .iter()
            .map(|chunk| (chunk.id.clone(), (chunk.document.clone(), chunk.restricted)))
            .collect();
        for entity in &mut self.entities {
            entity.restricted_sources = sources_of(&chunks, &entity.chunk_ids)?;
        }
        let by_entity: BTreeMap<&str, &[String]> = self
            .entities
            .iter()
            .map(|entity| (entity.id.as_str(), entity.restricted_sources.as_slice()))
            .collect();
        let mut derived = Vec::with_capacity(self.relations.len());
        for relation in &self.relations {
            let mut set: BTreeSet<String> = sources_of(&chunks, &relation.chunk_ids)?
                .into_iter()
                .collect();
            for end in [&relation.source, &relation.target] {
                let sources = by_entity.get(end.as_str()).ok_or_else(|| {
                    Error::Invalid(format!("a relation names the unknown entity {end}"))
                })?;
                set.extend(sources.iter().cloned());
            }
            derived.push(set.into_iter().collect::<Vec<_>>());
        }
        for (relation, sources) in self.relations.iter_mut().zip(derived) {
            relation.restricted_sources = sources;
        }
        Ok(())
    }
}

fn sources_of(chunks: &ChunkIndex, ids: &[String]) -> Result<Vec<String>, Error> {
    let mut set = BTreeSet::new();
    for id in ids {
        let (document, restricted) = chunks
            .get(id)
            .ok_or_else(|| Error::Invalid(format!("a record names the unknown chunk {id}")))?;
        if *restricted {
            set.insert(document.clone());
        }
    }
    Ok(set.into_iter().collect())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn chunk(id: &str, document: &str, restricted: bool) -> ChunkIn {
        ChunkIn {
            id: id.to_owned(),
            document: document.to_owned(),
            text: String::new(),
            vector: vec![1.0],
            restricted,
        }
    }

    fn entity(id: &str, chunks: &[&str]) -> EntityIn {
        EntityIn {
            id: id.to_owned(),
            name: id.to_owned(),
            kind: "thing".to_owned(),
            description: String::new(),
            vector: vec![1.0],
            chunk_ids: chunks.iter().copied().map(String::from).collect(),
            restricted_sources: Vec::new(),
        }
    }

    fn relation(source: &str, target: &str, chunks: &[&str]) -> RelationIn {
        RelationIn {
            source: source.to_owned(),
            target: target.to_owned(),
            source_name: source.to_owned(),
            target_name: target.to_owned(),
            kind: "links".to_owned(),
            sentence: String::new(),
            vector: vec![1.0],
            chunk_ids: chunks.iter().copied().map(String::from).collect(),
            restricted_sources: Vec::new(),
        }
    }

    #[test]
    fn a_fact_takes_the_sources_of_its_ends() {
        let mut graph = Graph {
            chunks: vec![chunk("c1", "pub", false), chunk("c2", "secret", true)],
            entities: vec![entity("a", &["c1"]), entity("m", &["c1", "c2"])],
            relations: vec![relation("a", "m", &["c1"])],
        };
        graph.derive_sources().expect("derive");
        assert_eq!(graph.entities[0].restricted_sources, Vec::<String>::new());
        assert_eq!(graph.entities[1].restricted_sources, vec!["secret"]);
        assert_eq!(graph.relations[0].restricted_sources, vec!["secret"]);
    }

    #[test]
    fn a_public_fact_between_public_ends_has_no_sources() {
        let mut graph = Graph {
            chunks: vec![chunk("c1", "pub", false)],
            entities: vec![entity("a", &["c1"]), entity("b", &["c1"])],
            relations: vec![relation("a", "b", &["c1"])],
        };
        graph.derive_sources().expect("derive");
        assert_eq!(graph.relations[0].restricted_sources, Vec::<String>::new());
    }

    #[test]
    fn an_unknown_reference_is_refused() {
        let mut graph = Graph {
            chunks: vec![chunk("c1", "pub", false)],
            entities: vec![entity("a", &["c9"])],
            relations: Vec::new(),
        };
        assert!(matches!(graph.derive_sources(), Err(Error::Invalid(_))));
        let mut graph = Graph {
            chunks: vec![chunk("c1", "pub", false)],
            entities: vec![entity("a", &["c1"])],
            relations: vec![relation("a", "zz", &["c1"])],
        };
        assert!(matches!(graph.derive_sources(), Err(Error::Invalid(_))));
    }
}
