//! Entity resolution and the load into Qdrant.
//!
//! The resolution is `elitea_graph_extract::resolve` (normalised name and
//! type, then the cosine of the embeddings of `name (type)`). The records it
//! gives are converted into the layout's input as `model.rs` describes: an
//! entity's description is its descriptions joined, a relation's sentence is
//! `<source> <type with spaces> <target>` followed by its descriptions, and
//! every record refers to the chunks of its origins. The texts are embedded
//! here, as passages (no instruction). Claims have no point in the layout and
//! are counted only.

use std::collections::HashMap;

use elitea_graph_extract::record::Extraction;
use elitea_graph_extract::resolve::{Draft, Graph as Resolved, Options, ResolvedEntity};
use serde::Serialize;

use super::Res;
use super::cache::digest_hex;
use super::corpus::ChunkRec;
use super::embed::{Embedder, Role};
use super::settings::Settings;
use crate::layout::TestCollection;
use crate::model::{ChunkIn, EntityIn, Graph, RelationIn, Scope};
use crate::store::Store;

/// Records per write.
const BATCH: usize = 64;
/// The project of every point of the test.
pub const PROJECT: &str = "graphtest";

/// What a build wrote.
#[derive(Clone, Debug, Serialize)]
pub struct BuildStats {
    /// The namespace.
    pub space: String,
    /// The generation written.
    pub generation: String,
    /// Chunks.
    pub chunks: usize,
    /// Entities after the merge by name and type, before the merge by embedding.
    pub entities_by_name: usize,
    /// Entities after both merges.
    pub entities: usize,
    /// Relations.
    pub relations: usize,
    /// Claims (not written).
    pub claims: usize,
    /// Relations that named an entity the resolution did not give.
    pub relations_dropped: usize,
}

/// The scope of a namespace and generation.
#[must_use]
pub fn scope(space: &str, generation: &str) -> Scope {
    Scope {
        project: PROJECT.to_owned(),
        namespace: space.to_owned(),
        generation: generation.to_owned(),
    }
}

/// A name for what is loaded: the same chunks, extractions and resolution
/// setting give the same generation, and anything else gives another, so
/// points of an older build are never read by a newer search.
#[must_use]
pub fn generation(chunks: &[ChunkRec], extractions: &[Extraction], settings: &Settings) -> String {
    let mut ids: Vec<&str> = chunks.iter().map(|c| c.id.as_str()).collect();
    ids.sort_unstable();
    let joined = ids.join("\n");
    let shape = format!(
        "{}|{}|{}|{}",
        extractions.iter().map(|e| e.entities.len()).sum::<usize>(),
        extractions.iter().map(|e| e.relations.len()).sum::<usize>(),
        settings.resolve_threshold,
        settings.embed_model
    );
    let digest = digest_hex(&["generation", &joined, &shape]);
    format!("g{}", digest.get(..12).unwrap_or("0"))
}

fn entity_text(entity: &ResolvedEntity) -> String {
    let text = format!(
        "{} ({}): {}",
        entity.name,
        entity.kind,
        entity.descriptions.join(" ")
    );
    text.chars().take(1500).collect()
}

fn sentence(source: &str, kind: &str, target: &str, descriptions: &[String]) -> String {
    let mut text = format!("{source} {} {target}", kind.replace('_', " "));
    if !descriptions.is_empty() {
        text.push_str(". ");
        text.push_str(&descriptions.join(" "));
    }
    text.chars().take(1500).collect()
}

/// The records of the layout, with their vectors.
struct Records {
    chunks: Vec<ChunkIn>,
    entities: Vec<EntityIn>,
    relations: Vec<RelationIn>,
    dropped: usize,
}

/// Converts the resolved graph and embeds the texts of its chunks, entities
/// and relations.
async fn records(chunks: &[ChunkRec], resolved: &Resolved, embedder: &Embedder) -> Res<Records> {
    let by_id: HashMap<&str, &ResolvedEntity> = resolved
        .entities
        .iter()
        .map(|e| (e.id.as_str(), e))
        .collect();
    let chunk_texts: Vec<String> = chunks.iter().map(|c| c.text.clone()).collect();
    let entity_texts: Vec<String> = resolved.entities.iter().map(entity_text).collect();
    let mut relation_rows = Vec::new();
    let mut relation_texts = Vec::new();
    let mut dropped = 0;
    for relation in &resolved.relations {
        let (Some(source), Some(target)) = (
            by_id.get(relation.source.as_str()),
            by_id.get(relation.target.as_str()),
        ) else {
            dropped += 1;
            continue;
        };
        relation_texts.push(sentence(
            &source.name,
            &relation.kind,
            &target.name,
            &relation.descriptions,
        ));
        relation_rows.push((relation, source.name.clone(), target.name.clone()));
    }
    let chunk_vectors = embedder.embed(Role::Document, &chunk_texts).await?;
    let entity_vectors = embedder.embed(Role::Document, &entity_texts).await?;
    let relation_vectors = embedder.embed(Role::Document, &relation_texts).await?;

    let chunk_records: Vec<ChunkIn> = chunks
        .iter()
        .zip(chunk_vectors)
        .map(|(chunk, vector)| ChunkIn {
            id: chunk.id.clone(),
            document: chunk.document.clone(),
            text: chunk.text.clone(),
            vector,
            restricted: false,
        })
        .collect();
    let entity_records: Vec<EntityIn> = resolved
        .entities
        .iter()
        .zip(entity_vectors)
        .map(|(entity, vector)| EntityIn {
            id: entity.id.clone(),
            name: entity.name.clone(),
            kind: entity.kind.clone(),
            description: entity.descriptions.join(" "),
            vector,
            chunk_ids: entity.origins.iter().map(|o| o.chunk.clone()).collect(),
            restricted_sources: Vec::new(),
        })
        .collect();
    let relation_records: Vec<RelationIn> = relation_rows
        .iter()
        .zip(relation_texts)
        .zip(relation_vectors)
        .map(
            |(((relation, source_name, target_name), text), vector)| RelationIn {
                source: relation.source.clone(),
                target: relation.target.clone(),
                source_name: source_name.clone(),
                target_name: target_name.clone(),
                kind: relation.kind.clone(),
                sentence: text,
                vector,
                chunk_ids: relation.origins.iter().map(|o| o.chunk.clone()).collect(),
                restricted_sources: Vec::new(),
            },
        )
        .collect();
    Ok(Records {
        chunks: chunk_records,
        entities: entity_records,
        relations: relation_records,
        dropped,
    })
}

/// Resolves the extractions of one namespace and loads its graph.
///
/// # Errors
/// A message when the embedding or the write fails.
pub async fn build(
    chunks: &[ChunkRec],
    extractions: &[Extraction],
    embedder: &Embedder,
    settings: &Settings,
    store: &Store,
    collection: &TestCollection,
) -> Res<BuildStats> {
    let space = chunks
        .first()
        .map_or("docs", |c| c.space.as_str())
        .to_owned();
    let generation = generation(chunks, extractions, settings);
    let scope = scope(&space, &generation);
    let draft = Draft::new(extractions);
    let names = draft.texts();
    let vectors = embedder.embed(Role::Document, &names).await?;
    let resolved = draft
        .finish(
            &vectors,
            Options {
                threshold: settings.resolve_threshold,
            },
        )
        .map_err(|e| format!("resolution: {e:?}"))?;

    let records = records(chunks, &resolved, embedder).await?;
    let mut batches: Vec<Graph> = Vec::new();
    for part in records.chunks.chunks(BATCH) {
        batches.push(Graph {
            chunks: part.to_vec(),
            ..Graph::default()
        });
    }
    for part in records.entities.chunks(BATCH) {
        batches.push(Graph {
            entities: part.to_vec(),
            ..Graph::default()
        });
    }
    for part in records.relations.chunks(BATCH) {
        batches.push(Graph {
            relations: part.to_vec(),
            ..Graph::default()
        });
    }
    store
        .create(collection, settings.dimension)
        .await
        .map_err(|e| e.to_string())?;
    for batch in &batches {
        store
            .load(collection, &scope, batch)
            .await
            .map_err(|e| e.to_string())?;
    }
    Ok(BuildStats {
        space,
        generation,
        chunks: chunks.len(),
        entities_by_name: names.len(),
        entities: resolved.entities.len(),
        relations: records.relations.len(),
        claims: resolved.claims.len(),
        relations_dropped: records.dropped,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn chunk(id: &str) -> ChunkRec {
        ChunkRec {
            id: id.to_owned(),
            document: "d".to_owned(),
            title: "t".to_owned(),
            space: "docs".to_owned(),
            text: "x".to_owned(),
            tokens: 1,
        }
    }

    #[test]
    fn the_generation_follows_the_content_and_not_the_order() {
        let s = Settings::default();
        let a = generation(&[chunk("a"), chunk("b")], &[], &s);
        let b = generation(&[chunk("b"), chunk("a")], &[], &s);
        let c = generation(&[chunk("a"), chunk("c")], &[], &s);
        assert_eq!(a, b);
        assert_ne!(a, c);
        let other = Settings {
            resolve_threshold: 0.8,
            ..Settings::default()
        };
        assert_ne!(a, generation(&[chunk("a"), chunk("b")], &[], &other));
    }

    #[test]
    fn a_sentence_reads_as_a_fact() {
        assert_eq!(
            sentence(
                "Agent",
                "depends_on",
                "Toolkit",
                &["It needs one.".to_owned()]
            ),
            "Agent depends on Toolkit. It needs one."
        );
        assert_eq!(sentence("A", "part_of", "B", &[]), "A part of B");
    }
}
