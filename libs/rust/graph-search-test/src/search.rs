//! The four variants of the test, over one collection and one reader.
//!
//! * **A**: hybrid search over chunks, as the product searches today;
//! * **B**: the question split into parts by the caller, hybrid search per
//!   part, the lists fused by reciprocal rank;
//! * **C**: graph search with one hop;
//! * **D**: graph search with two hops;
//! * **E**: the chunks of A and the chunks of graph search (the hops of
//!   [`Config::merge_hops`]) merged by reciprocal rank: the graph as a helper
//!   to today's search.
//!
//! Graph search: hybrid search over entities and relations gives the seeds;
//! then ONE filtered read per hop finds the relations that touch the entities
//! found so far (capped, ranked by similarity to the question); then ONE read
//! fetches the chunks the facts and seeds point to; then facts and chunks are
//! ranked together ([`crate::rank`]). Every read carries the scope and the
//! visibility rule ([`crate::filter`]), so a hidden fact is not a seed, not
//! the middle of a path and not a chunk.
//!
//! No model is called here: the caller gives every embedding in the
//! [`Question`]s.

use std::collections::{BTreeMap, BTreeSet};
use std::time::{Duration, Instant};

use futures_util::future::try_join_all;
use qdrant_client::qdrant::{Condition, Filter};

use crate::error::Error;
use crate::filter::{Reader, build, ids, touches};
use crate::layout::{TestCollection, key};
use crate::model::{Kind, Scope};
use crate::rank::{FactRef, Item, fuse, rank_together};
use crate::store::{Hit, Store};

/// A question as the caller embedded it.
#[derive(Clone, Debug, PartialEq)]
pub struct Question {
    /// The text, for the lexical half of hybrid search.
    pub text: String,
    /// Its embedding, in the collection's space.
    pub vector: Vec<f32>,
}

/// The bounds of a search.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Config {
    /// Chunks returned.
    pub top_chunks: usize,
    /// Facts returned.
    pub top_facts: usize,
    /// Seeds: the hits of the first hybrid search.
    pub seed_limit: u64,
    /// The most facts one hop reads.
    pub facts_per_hop: u64,
    /// The most chunks fetched for ranking.
    pub chunk_candidates: usize,
    /// The hops (1 or 2) of the graph search that variant E merges with A.
    pub merge_hops: u8,
}

impl Default for Config {
    fn default() -> Self {
        Self {
            top_chunks: 10,
            top_facts: 20,
            seed_limit: 10,
            facts_per_hop: 50,
            chunk_candidates: 100,
            merge_hops: 1,
        }
    }
}

/// The variants.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub enum Variant {
    /// Hybrid search over chunks.
    A,
    /// The question split, hybrid per part, fused.
    B,
    /// Graph search, one hop.
    C,
    /// Graph search, two hops.
    D,
    /// A and graph search merged by rank.
    E,
}

impl Variant {
    /// All four.
    pub const ALL: [Self; 4] = [Self::A, Self::B, Self::C, Self::D];

    /// The five whose chunks the quality run compares (F, the agent, is not
    /// a search variant).
    pub const QUALITY: [Self; 5] = [Self::A, Self::B, Self::C, Self::D, Self::E];

    /// The letter.
    #[must_use]
    pub const fn name(self) -> &'static str {
        match self {
            Self::A => "A",
            Self::B => "B",
            Self::C => "C",
            Self::D => "D",
            Self::E => "E",
        }
    }
}

/// The time of each phase of one search.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Timings(pub Vec<(&'static str, Duration)>);

impl Timings {
    fn record(&mut self, phase: &'static str, since: Instant) {
        self.0.push((phase, since.elapsed()));
    }
}

/// A chunk of the result.
#[derive(Clone, Debug, PartialEq)]
pub struct ChunkHit {
    /// The point id.
    pub id: String,
    /// The document.
    pub document: String,
    /// The text.
    pub text: String,
    /// The score of the variant (higher is better).
    pub score: f64,
}

/// A fact of the result.
#[derive(Clone, Debug, PartialEq)]
pub struct FactHit {
    /// The point id.
    pub id: String,
    /// The name of its source entity.
    pub source_name: String,
    /// The name of its target entity.
    pub target_name: String,
    /// The sentence.
    pub text: String,
    /// 0 for a seed, 1 or 2 for a hop.
    pub hop: u8,
    /// The score (higher is better).
    pub score: f64,
}

/// What a search returns.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Outcome {
    /// The best chunks, best first.
    pub chunks: Vec<ChunkHit>,
    /// The best facts, best first (empty for A and B).
    pub facts: Vec<FactHit>,
    /// The names of the seed entities.
    pub seed_names: Vec<String>,
    /// The time of each phase, `total` last.
    pub timings: Timings,
}

impl Outcome {
    /// Every text the outcome holds, for a test that scans for a leak.
    #[must_use]
    pub fn all_text(&self) -> String {
        let mut text = String::new();
        for chunk in &self.chunks {
            text.push_str(&chunk.text);
            text.push('\n');
        }
        for fact in &self.facts {
            for part in [&fact.source_name, &fact.target_name, &fact.text] {
                text.push_str(part);
                text.push('\n');
            }
        }
        for name in &self.seed_names {
            text.push_str(name);
            text.push('\n');
        }
        text
    }
}

/// A search over one collection, for one reader.
pub struct Searcher<'a> {
    /// The client.
    pub store: &'a Store,
    /// The collection.
    pub collection: &'a TestCollection,
    /// The scope every read is bound to.
    pub scope: &'a Scope,
    /// Who reads.
    pub reader: &'a Reader,
    /// The bounds.
    pub config: &'a Config,
}

#[derive(Default)]
struct Walk {
    facts: Vec<FactRef>,
    hits: BTreeMap<String, FactHit>,
    seen: BTreeSet<String>,
    frontier: Vec<String>,
    seed_names: Vec<String>,
    seed_chunks: Vec<String>,
}

impl Walk {
    fn reach(&mut self, entity: String) {
        if self.seen.insert(entity.clone()) {
            self.frontier.push(entity);
        }
    }

    fn add_fact(&mut self, hit: &Hit, hop: u8, rank: usize) {
        if self.hits.contains_key(&hit.id) {
            return;
        }
        self.facts.push(FactRef {
            id: hit.id.clone(),
            hop,
            rank,
            chunk_ids: hit.list(key::CHUNK_IDS),
        });
        self.hits.insert(
            hit.id.clone(),
            FactHit {
                id: hit.id.clone(),
                source_name: hit.text(key::SOURCE_NAME),
                target_name: hit.text(key::TARGET_NAME),
                text: hit.text(key::TEXT),
                hop,
                score: 0.0,
            },
        );
        for entity in hit.list(key::ENTITY_IDS) {
            self.reach(entity);
        }
    }
}

fn count(n: usize) -> u64 {
    u64::try_from(n).unwrap_or(u64::MAX)
}

fn chunk_hit(hit: &Hit, score: f64) -> ChunkHit {
    ChunkHit {
        id: hit.id.clone(),
        document: hit.text(key::DOCUMENT),
        text: hit.text(key::TEXT),
        score,
    }
}

impl Searcher<'_> {
    /// Runs one variant. `parts` is the question split by the caller; only B
    /// reads it.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when a read fails.
    pub async fn run(
        &self,
        variant: Variant,
        question: &Question,
        parts: &[Question],
    ) -> Result<Outcome, Error> {
        match variant {
            Variant::A => self.variant_a(question).await,
            Variant::B => self.variant_b(parts).await,
            Variant::C => self.graph(question, 1).await,
            Variant::D => self.graph(question, 2).await,
            Variant::E => self.variant_e(question).await,
        }
    }

    fn chunk_filter(&self, extra: Vec<Condition>) -> Filter {
        build(self.scope, self.reader, &[Kind::Chunk], extra)
    }

    /// Variant A.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when the read fails.
    pub async fn variant_a(&self, question: &Question) -> Result<Outcome, Error> {
        let total = Instant::now();
        let mut timings = Timings::default();
        let started = Instant::now();
        let hits = self
            .store
            .hybrid(
                self.collection,
                &question.vector,
                &question.text,
                &self.chunk_filter(Vec::new()),
                count(self.config.top_chunks),
            )
            .await?;
        timings.record("search", started);
        let chunks = hits
            .iter()
            .map(|hit| chunk_hit(hit, f64::from(hit.score)))
            .collect();
        timings.record("total", total);
        Ok(Outcome {
            chunks,
            timings,
            ..Outcome::default()
        })
    }

    /// Variant B.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when a read fails.
    pub async fn variant_b(&self, parts: &[Question]) -> Result<Outcome, Error> {
        let total = Instant::now();
        let mut timings = Timings::default();
        let started = Instant::now();
        let filter = self.chunk_filter(Vec::new());
        let limit = count(self.config.top_chunks);
        let lists = try_join_all(parts.iter().map(|part| {
            self.store
                .hybrid(self.collection, &part.vector, &part.text, &filter, limit)
        }))
        .await?;
        timings.record("parts", started);
        let started = Instant::now();
        let mut by_id: BTreeMap<&str, &Hit> = BTreeMap::new();
        for hit in lists.iter().flatten() {
            by_id.entry(hit.id.as_str()).or_insert(hit);
        }
        let order: Vec<Vec<String>> = lists
            .iter()
            .map(|list| list.iter().map(|hit| hit.id.clone()).collect())
            .collect();
        let chunks = fuse(&order)
            .into_iter()
            .filter_map(|(id, score)| by_id.get(id.as_str()).map(|hit| chunk_hit(hit, score)))
            .take(self.config.top_chunks)
            .collect();
        timings.record("fuse", started);
        timings.record("total", total);
        Ok(Outcome {
            chunks,
            timings,
            ..Outcome::default()
        })
    }

    /// Variant E: the chunks of A and of graph search merged by reciprocal
    /// rank, the first `top_chunks`; the facts are the graph's.
    ///
    /// # Errors
    /// [`Error::Qdrant`] when a read fails.
    pub async fn variant_e(&self, question: &Question) -> Result<Outcome, Error> {
        let total = Instant::now();
        let plain = self.variant_a(question).await?;
        let graph = self
            .graph(question, self.config.merge_hops.clamp(1, 2))
            .await?;
        let started = Instant::now();
        let mut by_id: BTreeMap<&str, &ChunkHit> = BTreeMap::new();
        for chunk in plain.chunks.iter().chain(graph.chunks.iter()) {
            by_id.entry(chunk.id.as_str()).or_insert(chunk);
        }
        let order: Vec<Vec<String>> = [&plain, &graph]
            .iter()
            .map(|o| o.chunks.iter().map(|c| c.id.clone()).collect())
            .collect();
        let chunks: Vec<ChunkHit> = fuse(&order)
            .into_iter()
            .filter_map(|(id, score)| {
                by_id.get(id.as_str()).map(|c| ChunkHit {
                    score,
                    ..(*c).clone()
                })
            })
            .take(self.config.top_chunks)
            .collect();
        let mut timings = Timings::default();
        timings.record("fuse", started);
        timings.record("total", total);
        Ok(Outcome {
            chunks,
            facts: graph.facts,
            seed_names: graph.seed_names,
            timings,
        })
    }

    /// Variants C and D: graph search with `hops` hops (1 or 2).
    ///
    /// # Errors
    /// [`Error::Qdrant`] when a read fails.
    pub async fn graph(&self, question: &Question, hops: u8) -> Result<Outcome, Error> {
        let total = Instant::now();
        let mut timings = Timings::default();
        let mut walk = Walk::default();
        self.seeds(question, &mut walk, &mut timings).await?;
        for hop in 1..=hops.min(2) {
            self.hop(question, hop, &mut walk, &mut timings).await?;
        }
        let chunk_hits = self.chunks(question, &walk, &mut timings).await?;
        let started = Instant::now();
        let outcome = self.finish(&walk, &chunk_hits);
        timings.record("rank", started);
        timings.record("total", total);
        Ok(Outcome { timings, ..outcome })
    }

    async fn seeds(
        &self,
        question: &Question,
        walk: &mut Walk,
        timings: &mut Timings,
    ) -> Result<(), Error> {
        let started = Instant::now();
        let filter = build(
            self.scope,
            self.reader,
            &[Kind::Entity, Kind::Relation],
            Vec::new(),
        );
        let hits = self
            .store
            .hybrid(
                self.collection,
                &question.vector,
                &question.text,
                &filter,
                self.config.seed_limit,
            )
            .await?;
        timings.record("seed", started);
        for (rank, hit) in hits.iter().enumerate() {
            if hit.text(key::KIND) == Kind::Relation.as_str() {
                walk.add_fact(hit, 0, rank);
            } else {
                walk.seed_names.push(hit.text(key::NAME));
                walk.seed_chunks.extend(hit.list(key::CHUNK_IDS));
                walk.reach(hit.id.clone());
            }
        }
        Ok(())
    }

    async fn hop(
        &self,
        question: &Question,
        hop: u8,
        walk: &mut Walk,
        timings: &mut Timings,
    ) -> Result<(), Error> {
        let phase = if hop == 1 { "hop1" } else { "hop2" };
        let started = Instant::now();
        let frontier = std::mem::take(&mut walk.frontier);
        if frontier.is_empty() {
            timings.record(phase, started);
            return Ok(());
        }
        let filter = build(
            self.scope,
            self.reader,
            &[Kind::Relation],
            vec![touches(&frontier)],
        );
        let hits = self
            .store
            .nearest(
                self.collection,
                &question.vector,
                &filter,
                self.config.facts_per_hop,
            )
            .await?;
        timings.record(phase, started);
        for (rank, hit) in hits.iter().enumerate() {
            walk.add_fact(hit, hop, rank);
        }
        Ok(())
    }

    async fn chunks(
        &self,
        question: &Question,
        walk: &Walk,
        timings: &mut Timings,
    ) -> Result<Vec<Hit>, Error> {
        let started = Instant::now();
        let mut wanted: Vec<String> = Vec::new();
        let mut seen = BTreeSet::new();
        let from_facts = walk.facts.iter().flat_map(|fact| fact.chunk_ids.iter());
        for id in from_facts.chain(walk.seed_chunks.iter()) {
            if wanted.len() < self.config.chunk_candidates && seen.insert(id.as_str()) {
                wanted.push(id.clone());
            }
        }
        let hits = if wanted.is_empty() {
            Vec::new()
        } else {
            let filter = self.chunk_filter(vec![ids(&wanted)]);
            self.store
                .nearest(
                    self.collection,
                    &question.vector,
                    &filter,
                    count(wanted.len()),
                )
                .await?
        };
        timings.record("chunks", started);
        Ok(hits)
    }

    fn finish(&self, walk: &Walk, chunk_hits: &[Hit]) -> Outcome {
        let order: Vec<String> = chunk_hits.iter().map(|hit| hit.id.clone()).collect();
        let by_id: BTreeMap<&str, &Hit> = chunk_hits
            .iter()
            .map(|hit| (hit.id.as_str(), hit))
            .collect();
        let mut chunks = Vec::new();
        let mut facts = Vec::new();
        for ranked in rank_together(&walk.facts, &order) {
            match ranked.item {
                Item::Chunk if chunks.len() < self.config.top_chunks => {
                    if let Some(hit) = by_id.get(ranked.id.as_str()) {
                        chunks.push(chunk_hit(hit, ranked.score));
                    }
                }
                Item::Fact if facts.len() < self.config.top_facts => {
                    if let Some(fact) = walk.hits.get(&ranked.id) {
                        facts.push(FactHit {
                            score: ranked.score,
                            ..fact.clone()
                        });
                    }
                }
                _ => {}
            }
        }
        Outcome {
            chunks,
            facts,
            seed_names: walk.seed_names.clone(),
            timings: Timings::default(),
        }
    }
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;

    fn relation_hit(id: &str, entities: [&str; 2], chunks: &[&str]) -> Hit {
        Hit {
            id: id.to_owned(),
            score: 0.5,
            payload: json!({
                "kind": "relation",
                "entity_ids": entities,
                "chunk_ids": chunks,
                "text": format!("fact {id}"),
                "source_name": "S",
                "target_name": "T",
            }),
        }
    }

    #[test]
    fn a_fact_puts_its_entities_on_the_frontier_once() {
        let mut walk = Walk::default();
        walk.add_fact(&relation_hit("f1", ["a", "b"], &["c1"]), 1, 0);
        walk.add_fact(&relation_hit("f2", ["b", "c"], &["c2"]), 1, 1);
        assert_eq!(walk.frontier, vec!["a", "b", "c"]);
        assert_eq!(walk.facts.len(), 2);
    }

    #[test]
    fn a_fact_seen_before_is_not_added_again() {
        let mut walk = Walk::default();
        walk.add_fact(&relation_hit("f1", ["a", "b"], &[]), 0, 0);
        walk.add_fact(&relation_hit("f1", ["a", "b"], &[]), 1, 4);
        assert_eq!(walk.facts.len(), 1);
        assert_eq!(walk.facts[0].hop, 0);
    }

    #[test]
    fn an_entity_that_was_reached_is_not_expanded_again() {
        let mut walk = Walk::default();
        walk.reach("a".to_owned());
        walk.frontier.clear();
        walk.add_fact(&relation_hit("f1", ["a", "b"], &[]), 1, 0);
        assert_eq!(walk.frontier, vec!["b"]);
    }

    #[test]
    fn the_variants_have_their_letters() {
        let names: Vec<&str> = Variant::ALL.into_iter().map(Variant::name).collect();
        assert_eq!(names, vec!["A", "B", "C", "D"]);
        let all: Vec<&str> = Variant::QUALITY.into_iter().map(Variant::name).collect();
        assert_eq!(all, vec!["A", "B", "C", "D", "E"]);
    }

    #[test]
    fn the_scan_text_holds_names_facts_and_chunks() {
        let outcome = Outcome {
            chunks: vec![ChunkHit {
                id: "c".to_owned(),
                document: "d".to_owned(),
                text: "chunk text".to_owned(),
                score: 1.0,
            }],
            facts: vec![FactHit {
                id: "f".to_owned(),
                source_name: "Src".to_owned(),
                target_name: "Tgt".to_owned(),
                text: "fact text".to_owned(),
                hop: 1,
                score: 1.0,
            }],
            seed_names: vec!["Seed".to_owned()],
            timings: Timings::default(),
        };
        let text = outcome.all_text();
        for needle in ["chunk text", "Src", "Tgt", "fact text", "Seed"] {
            assert!(text.contains(needle), "{needle}");
        }
    }
}
