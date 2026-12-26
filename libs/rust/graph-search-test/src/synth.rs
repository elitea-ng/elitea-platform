//! A synthetic graph, seeded and stateless: any block of it can be made on
//! its own, so a graph of a million relations is streamed in batches and
//! never held, and never written to a file.
//!
//! The shape follows what a knowledge graph looks like. Entity degrees are
//! skewed: 30 % of the ends are uniform, the rest are drawn from dyadic
//! blocks of equal weight (the block `[2^k, 2^(k+1))` for each `k` from 5),
//! which gives a density of about 1/rank, so a few hubs have thousands of
//! facts and most entities have a few. Entities fall into 1000 topics and
//! their vectors cluster by topic; a relation's vector is that of its two
//! ends; a chunk's is that of its relations. Documents hold eight chunks,
//! every chunk holds four relations, and a share of the documents is
//! restricted.
//!
//! What it does not model: real language (text is made of a small word list
//! and the names of the entities) and real embeddings (the clusters are
//! round). An entity's chunk list is its home chunk only, not every chunk
//! that names it; the relations carry the chunks that state them.

use std::collections::BTreeSet;

use crate::model::{ChunkIn, EntityIn, Graph, RelationIn, Scope};
use crate::search::Question;

const RELATIONS_PER_CHUNK: u64 = 4;
const CHUNKS_PER_DOC: u64 = 8;
const TOPICS: u64 = 1000;
const ENTITIES_PER_THREE_RELATIONS: u64 = 3;
const FIRST_LEVEL: u32 = 5;
const UNIFORM_PERCENT: u64 = 30;

const ADJECTIVES: [&str; 16] = [
    "amber", "brisk", "calm", "dense", "eager", "fuzzy", "grand", "hollow", "ivory", "jolly",
    "keen", "lucid", "mellow", "noble", "opal", "plain",
];
const NOUNS: [&str; 16] = [
    "service", "queue", "table", "cache", "gateway", "worker", "index", "policy", "ticket",
    "report", "cluster", "bucket", "schema", "token", "route", "agent",
];
const VERBS: [&str; 8] = [
    "depends on",
    "feeds",
    "owns",
    "calls",
    "replaces",
    "documents",
    "monitors",
    "blocks",
];

/// The seeded generator of numbers: `SplitMix64`.
#[derive(Clone, Debug)]
pub struct Rng(u64);

impl Rng {
    /// A generator from a seed.
    #[must_use]
    pub const fn new(seed: u64) -> Self {
        Self(seed)
    }

    /// The next 64 bits.
    pub fn next_u64(&mut self) -> u64 {
        self.0 = self.0.wrapping_add(0x9e37_79b9_7f4a_7c15);
        let mut z = self.0;
        z = (z ^ (z >> 30)).wrapping_mul(0xbf58_476d_1ce4_e5b9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94d0_49bb_1331_11eb);
        z ^ (z >> 31)
    }

    /// A number below `n` (`n` of 0 counts as 1).
    pub fn below(&mut self, n: u64) -> u64 {
        self.next_u64() % n.max(1)
    }
}

fn mix(seed: u64, value: u64) -> u64 {
    Rng::new(seed ^ value.wrapping_mul(0xd6e8_feb8_6659_fd93)).next_u64()
}

/// A number in `[-1, 1)` from one hash.
fn signed(hash: u64) -> f32 {
    let low = u16::try_from(hash & 0xffff).unwrap_or(0);
    f32::from(low) / 32768.0 - 1.0
}

fn normalise(vector: &mut [f32]) {
    let norm = vector.iter().map(|x| x * x).sum::<f32>().sqrt();
    if norm > 0.0 {
        for x in vector {
            *x /= norm;
        }
    }
}

fn document_of(chunk: u64) -> u64 {
    chunk / CHUNKS_PER_DOC
}

fn lane(j: usize) -> u64 {
    u64::try_from(j).unwrap_or(0)
}

/// What to make.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SynthConfig {
    /// The number of relations.
    pub relations: u64,
    /// The seed: the same seed gives the same graph.
    pub seed: u64,
    /// The size of the vectors.
    pub dimension: usize,
    /// The share of documents that are restricted, in percent.
    pub restricted_percent: u64,
}

/// The generator.
#[derive(Clone, Debug)]
pub struct Synth {
    config: SynthConfig,
    entities: u64,
    chunks: u64,
}

impl Synth {
    /// A generator for `config`.
    #[must_use]
    pub fn new(config: SynthConfig) -> Self {
        let entities = (config.relations / ENTITIES_PER_THREE_RELATIONS).max(16);
        let chunks = config.relations.div_ceil(RELATIONS_PER_CHUNK).max(1);
        Self {
            config,
            entities,
            chunks,
        }
    }

    /// The numbers of entities, chunks and relations.
    #[must_use]
    pub fn counts(&self) -> (u64, u64, u64) {
        (self.entities, self.chunks, self.config.relations)
    }

    /// The scope the graph is written under.
    #[must_use]
    pub fn scope(&self) -> Scope {
        Scope {
            project: "synthetic".to_owned(),
            namespace: "n1".to_owned(),
            generation: "g1".to_owned(),
        }
    }

    fn topic_vector(&self, topic: u64) -> Vec<f32> {
        (0..self.config.dimension)
            .map(|j| signed(mix(self.config.seed ^ 0x11, topic * 65_536 + lane(j))))
            .collect()
    }

    fn entity_vector(&self, id: u64) -> Vec<f32> {
        let mut vector = self.topic_vector(id % TOPICS);
        for (j, x) in vector.iter_mut().enumerate() {
            *x += 0.6 * signed(mix(self.config.seed ^ 0x22, id * 65_536 + lane(j)));
        }
        normalise(&mut vector);
        vector
    }

    fn entity_name(&self, id: u64) -> String {
        let h = mix(self.config.seed ^ 0x33, id);
        format!(
            "{}-{}-{id}",
            ADJECTIVES[usize::try_from(h % 16).unwrap_or(0)],
            NOUNS[usize::try_from((h / 16) % 16).unwrap_or(0)],
        )
    }

    fn restricted(&self, document: u64) -> bool {
        mix(self.config.seed ^ 0x44, document) % 100 < self.config.restricted_percent
    }

    fn home_document(&self, entity: u64) -> u64 {
        let chunk = mix(self.config.seed ^ 0x55, entity) % self.chunks;
        document_of(chunk)
    }

    /// An entity with its home chunk and its sources.
    #[must_use]
    pub fn entity(&self, id: u64) -> EntityIn {
        let h = mix(self.config.seed ^ 0x33, id);
        let noun = NOUNS[usize::try_from((h / 16) % 16).unwrap_or(0)];
        let home = mix(self.config.seed ^ 0x55, id) % self.chunks;
        let document = document_of(home);
        EntityIn {
            id: format!("e{id}"),
            name: self.entity_name(id),
            kind: noun.to_owned(),
            description: format!("a {noun} in topic{}", id % TOPICS),
            vector: self.entity_vector(id),
            chunk_ids: vec![format!("c{home}")],
            restricted_sources: if self.restricted(document) {
                vec![format!("doc-{document}")]
            } else {
                Vec::new()
            },
        }
    }

    /// The entities `first` to `first + count` (to the end at most).
    #[must_use]
    pub fn entity_block(&self, first: u64, count: u64) -> Graph {
        let end = first.saturating_add(count).min(self.entities);
        Graph {
            entities: (first..end).map(|id| self.entity(id)).collect(),
            ..Graph::default()
        }
    }

    fn draw_entity(&self, rng: &mut Rng) -> u64 {
        let top = self.entities.ilog2();
        if rng.below(100) < UNIFORM_PERCENT || top <= FIRST_LEVEL {
            return rng.below(self.entities);
        }
        let level =
            FIRST_LEVEL + u32::try_from(rng.below(u64::from(top - FIRST_LEVEL + 1))).unwrap_or(0);
        let low = 1_u64 << level;
        (low + rng.below(low)) % self.entities
    }

    fn relation(&self, chunk: u64, slot: u64) -> (RelationIn, Vec<f32>) {
        let mut rng = Rng::new(mix(
            self.config.seed ^ 0x66,
            chunk * RELATIONS_PER_CHUNK + slot,
        ));
        let source = self.draw_entity(&mut rng);
        let mut target = self.draw_entity(&mut rng);
        if target == source {
            target = (source + 1) % self.entities;
        }
        let verb = VERBS[usize::try_from(rng.below(8)).unwrap_or(0)];
        let (source_name, target_name) = (self.entity_name(source), self.entity_name(target));
        let mut vector: Vec<f32> = self
            .entity_vector(source)
            .iter()
            .zip(self.entity_vector(target))
            .map(|(a, b)| a + b)
            .collect();
        normalise(&mut vector);
        let documents: BTreeSet<u64> = [
            document_of(chunk),
            self.home_document(source),
            self.home_document(target),
        ]
        .into_iter()
        .filter(|document| self.restricted(*document))
        .collect();
        let relation = RelationIn {
            source: format!("e{source}"),
            target: format!("e{target}"),
            sentence: format!("{source_name} {verb} {target_name}"),
            source_name,
            target_name,
            kind: verb.replace(' ', "_"),
            vector: vector.clone(),
            chunk_ids: vec![format!("c{chunk}")],
            restricted_sources: documents.iter().map(|d| format!("doc-{d}")).collect(),
        };
        (relation, vector)
    }

    /// The chunks `first` to `first + count` (to the end at most), with
    /// their relations.
    #[must_use]
    pub fn chunk_block(&self, first: u64, count: u64) -> Graph {
        let end = first.saturating_add(count).min(self.chunks);
        let mut graph = Graph::default();
        for chunk in first..end {
            let mut sum = vec![0.0_f32; self.config.dimension];
            let mut texts = Vec::new();
            for slot in 0..RELATIONS_PER_CHUNK {
                if chunk * RELATIONS_PER_CHUNK + slot >= self.config.relations {
                    break;
                }
                let (relation, vector) = self.relation(chunk, slot);
                for (total, x) in sum.iter_mut().zip(&vector) {
                    *total += x;
                }
                texts.push(relation.sentence.clone());
                graph.relations.push(relation);
            }
            normalise(&mut sum);
            let document = document_of(chunk);
            graph.chunks.push(ChunkIn {
                id: format!("c{chunk}"),
                document: format!("doc-{document}"),
                text: texts.join(". "),
                vector: sum,
                restricted: self.restricted(document),
            });
        }
        graph
    }

    /// The restricted documents a reader may read, `percent` of them, chosen
    /// by hash.
    #[must_use]
    pub fn readable_documents(&self, percent: u64) -> Vec<String> {
        let documents = self.chunks.div_ceil(CHUNKS_PER_DOC);
        (0..documents)
            .filter(|document| {
                self.restricted(*document)
                    && mix(self.config.seed ^ 0x77, *document) % 100 < percent
            })
            .map(|document| format!("doc-{document}"))
            .collect()
    }

    /// Question number `i`: an entity's name and topic, and its vector with a
    /// little noise. The same `i` gives the same question.
    #[must_use]
    pub fn question(&self, i: u64) -> Question {
        let mut rng = Rng::new(mix(self.config.seed ^ 0x88, i));
        let id = rng.below(self.entities);
        let mut vector = self.entity_vector(id);
        for (j, x) in vector.iter_mut().enumerate() {
            *x += 0.3 * signed(mix(self.config.seed ^ 0x99, i * 65_536 + lane(j)));
        }
        normalise(&mut vector);
        Question {
            text: format!("{} topic{}", self.entity_name(id), id % TOPICS),
            vector,
        }
    }

    /// The question split into two parts by the generator, standing for the
    /// parts a model would give: question `i` and a second one.
    #[must_use]
    pub fn parts(&self, i: u64) -> Vec<Question> {
        vec![self.question(i), self.question(i.wrapping_add(1_000_003))]
    }
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeMap;

    use super::*;

    fn synth(relations: u64) -> Synth {
        Synth::new(SynthConfig {
            relations,
            seed: 7,
            dimension: 16,
            restricted_percent: 10,
        })
    }

    #[test]
    fn the_same_seed_gives_the_same_graph_in_any_blocks() {
        let whole = synth(400).chunk_block(0, 100);
        let first = synth(400).chunk_block(0, 40);
        let second = synth(400).chunk_block(40, 60);
        assert_eq!(whole.chunks[..40], first.chunks[..]);
        assert_eq!(whole.chunks[40..], second.chunks[..]);
        assert_eq!(whole.relations[..160], first.relations[..]);
        assert_eq!(whole.relations[160..], second.relations[..]);
    }

    #[test]
    fn another_seed_gives_another_graph() {
        let other = Synth::new(SynthConfig {
            relations: 400,
            seed: 8,
            dimension: 16,
            restricted_percent: 10,
        });
        assert_ne!(synth(400).chunk_block(0, 10), other.chunk_block(0, 10));
    }

    #[test]
    fn the_counts_add_up() {
        let synth = synth(1001);
        let (entities, chunks, relations) = synth.counts();
        let graph = synth.chunk_block(0, chunks);
        assert_eq!(
            u64::try_from(graph.relations.len()).expect("fits"),
            relations
        );
        assert_eq!(u64::try_from(graph.chunks.len()).expect("fits"), chunks);
        assert_eq!(
            u64::try_from(synth.entity_block(0, entities + 50).entities.len()).expect("fits"),
            entities
        );
    }

    #[test]
    fn every_relation_names_entities_that_exist() {
        let synth = synth(2000);
        let (entities, chunks, _) = synth.counts();
        for relation in synth.chunk_block(0, chunks).relations {
            for end in [&relation.source, &relation.target] {
                let id: u64 = end[1..].parse().expect("id");
                assert!(id < entities);
            }
            assert_ne!(relation.source, relation.target);
        }
    }

    #[test]
    fn degrees_are_skewed() {
        let synth = synth(20_000);
        let (entities, chunks, relations) = synth.counts();
        let mut degree: BTreeMap<String, u64> = BTreeMap::new();
        for relation in synth.chunk_block(0, chunks).relations {
            *degree.entry(relation.source).or_insert(0) += 1;
            *degree.entry(relation.target).or_insert(0) += 1;
        }
        let max = degree.values().copied().max().expect("degrees");
        let mean = 2 * relations / entities;
        assert!(max > 5 * mean, "max {max}, mean {mean}");
    }

    #[test]
    fn about_a_tenth_of_the_documents_are_restricted() {
        let synth = synth(16_000);
        let (_, chunks, _) = synth.counts();
        let graph = synth.chunk_block(0, chunks);
        let documents: BTreeSet<&str> = graph.chunks.iter().map(|c| c.document.as_str()).collect();
        let restricted: BTreeSet<&str> = graph
            .chunks
            .iter()
            .filter(|c| c.restricted)
            .map(|c| c.document.as_str())
            .collect();
        let share = restricted.len() * 100 / documents.len();
        assert!((5..=15).contains(&share), "{share} %");
    }

    #[test]
    fn a_relation_in_a_restricted_chunk_lists_its_document() {
        let synth = synth(4000);
        let (_, chunks, _) = synth.counts();
        let graph = synth.chunk_block(0, chunks);
        let restricted: BTreeSet<&str> = graph
            .chunks
            .iter()
            .filter(|c| c.restricted)
            .map(|c| c.id.as_str())
            .collect();
        let mut checked = 0;
        for relation in &graph.relations {
            if restricted.contains(relation.chunk_ids[0].as_str()) {
                let chunk = graph
                    .chunks
                    .iter()
                    .find(|c| c.id == relation.chunk_ids[0])
                    .expect("chunk");
                assert!(relation.restricted_sources.contains(&chunk.document));
                checked += 1;
            }
        }
        assert!(checked > 0);
    }

    #[test]
    fn vectors_are_unit_length() {
        let synth = synth(100);
        let graph = synth.chunk_block(0, 5);
        for vector in graph
            .relations
            .iter()
            .map(|r| &r.vector)
            .chain(graph.chunks.iter().map(|c| &c.vector))
        {
            let norm: f32 = vector.iter().map(|x| x * x).sum::<f32>().sqrt();
            assert!((norm - 1.0).abs() < 1e-4);
        }
    }

    #[test]
    fn questions_repeat_and_differ() {
        let synth = synth(100);
        assert_eq!(synth.question(3), synth.question(3));
        assert_ne!(synth.question(3), synth.question(4));
        assert_eq!(synth.parts(3).len(), 2);
    }

    #[test]
    fn a_reader_reads_a_share_of_the_restricted_documents() {
        let synth = synth(16_000);
        let all = synth.readable_documents(100);
        let half = synth.readable_documents(50);
        assert_ne!(all.len(), 0);
        assert!(half.len() < all.len());
        assert_eq!(synth.readable_documents(0), Vec::<String>::new());
    }
}
