//! Ranking and fusion, pure: no I/O, no clock.
//!
//! Scores are reciprocal ranks, because the reads give scores that cannot be
//! compared (a fused hybrid score, a cosine). A fact's score is the reciprocal
//! rank in the list it came from, weighted by its hop: a fact a seed found
//! counts most, a fact two hops away least. A chunk's score is its own
//! reciprocal rank by similarity to the question, plus a share of the best
//! score of a fact that points to it, so facts and chunks sit in one order.

use std::collections::BTreeMap;

/// The k of reciprocal rank fusion.
pub const RRF_K: f64 = 60.0;
/// The weight of a fact by hop (0: found by the seed search).
const HOP_WEIGHT: [f64; 3] = [1.0, 0.7, 0.5];
/// The share of its best fact that a chunk takes.
const CHUNK_SHARE: f64 = 0.5;

/// A fact as the ranking sees it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct FactRef {
    /// The point id of the relation.
    pub id: String,
    /// 0 for a seed, 1 or 2 for a hop.
    pub hop: u8,
    /// The place in the list of its read, from 0.
    pub rank: usize,
    /// The point ids of the chunks it points to.
    pub chunk_ids: Vec<String>,
}

/// What a ranked item is.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Item {
    /// A relation.
    Fact,
    /// A chunk.
    Chunk,
}

/// An item with its score.
#[derive(Clone, Debug, PartialEq)]
pub struct Ranked {
    /// A fact or a chunk.
    pub item: Item,
    /// The point id.
    pub id: String,
    /// The score; higher is better.
    pub score: f64,
}

fn reciprocal(rank: usize) -> f64 {
    let rank = u32::try_from(rank).unwrap_or(u32::MAX);
    1.0 / (RRF_K + f64::from(rank) + 1.0)
}

/// The score of a fact at `rank` of the read of `hop`.
#[must_use]
pub fn fact_score(hop: u8, rank: usize) -> f64 {
    let weight = HOP_WEIGHT
        .get(usize::from(hop))
        .copied()
        .unwrap_or(HOP_WEIGHT[2]);
    weight * reciprocal(rank)
}

fn order(left: &Ranked, right: &Ranked) -> std::cmp::Ordering {
    right
        .score
        .total_cmp(&left.score)
        .then_with(|| left.id.cmp(&right.id))
}

/// Facts and chunks in one order, best first, ties by id.
///
/// `chunk_order` holds the chunks that were read, best similarity first; a
/// chunk that was not read is not ranked, however many facts point to it. A
/// fact that two reads found counts once, with its better score.
#[must_use]
pub fn rank_together(facts: &[FactRef], chunk_order: &[String]) -> Vec<Ranked> {
    let mut best_fact: BTreeMap<&str, f64> = BTreeMap::new();
    let mut best_chunk: BTreeMap<&str, f64> = BTreeMap::new();
    for fact in facts {
        let score = fact_score(fact.hop, fact.rank);
        let slot = best_fact.entry(fact.id.as_str()).or_insert(score);
        if score > *slot {
            *slot = score;
        }
        for chunk in &fact.chunk_ids {
            let slot = best_chunk.entry(chunk.as_str()).or_insert(score);
            if score > *slot {
                *slot = score;
            }
        }
    }
    let mut ranked: Vec<Ranked> = best_fact
        .into_iter()
        .map(|(id, score)| Ranked {
            item: Item::Fact,
            id: id.to_owned(),
            score,
        })
        .collect();
    for (rank, chunk) in chunk_order.iter().enumerate() {
        let support = best_chunk.get(chunk.as_str()).copied().unwrap_or(0.0);
        ranked.push(Ranked {
            item: Item::Chunk,
            id: chunk.clone(),
            score: reciprocal(rank) + CHUNK_SHARE * support,
        });
    }
    ranked.sort_by(order);
    ranked
}

/// Reciprocal rank fusion of several ranked lists of ids: the sum over the
/// lists of `1 / (k + rank + 1)`, best first, ties by id.
#[must_use]
pub fn fuse(lists: &[Vec<String>]) -> Vec<(String, f64)> {
    let mut scores: BTreeMap<&str, f64> = BTreeMap::new();
    for list in lists {
        let mut seen = std::collections::BTreeSet::new();
        for (rank, id) in list.iter().enumerate() {
            if seen.insert(id.as_str()) {
                *scores.entry(id.as_str()).or_insert(0.0) += reciprocal(rank);
            }
        }
    }
    let mut fused: Vec<(String, f64)> = scores
        .into_iter()
        .map(|(id, score)| (id.to_owned(), score))
        .collect();
    fused.sort_by(|left, right| {
        right
            .1
            .total_cmp(&left.1)
            .then_with(|| left.0.cmp(&right.0))
    });
    fused
}

#[cfg(test)]
mod tests {
    use super::*;

    fn fact(id: &str, hop: u8, rank: usize, chunks: &[&str]) -> FactRef {
        FactRef {
            id: id.to_owned(),
            hop,
            rank,
            chunk_ids: chunks.iter().copied().map(String::from).collect(),
        }
    }

    fn ids(ranked: &[Ranked]) -> Vec<String> {
        ranked.iter().map(|r| r.id.clone()).collect()
    }

    #[test]
    fn a_nearer_hop_and_a_better_rank_score_higher() {
        assert!(fact_score(0, 0) > fact_score(1, 0));
        assert!(fact_score(1, 0) > fact_score(2, 0));
        assert!(fact_score(1, 0) > fact_score(1, 1));
        assert!((fact_score(7, 0) - fact_score(2, 0)).abs() < 1e-12);
    }

    #[test]
    fn a_chunk_with_a_strong_fact_beats_an_equal_chunk_without() {
        let facts = [fact("f1", 0, 0, &["c2"])];
        let order = vec!["c1".to_owned(), "c2".to_owned()];
        let ranked = rank_together(&facts, &order);
        let c1 = ranked.iter().position(|r| r.id == "c1").expect("c1");
        let c2 = ranked.iter().position(|r| r.id == "c2").expect("c2");
        assert!(c2 < c1, "{ranked:?}");
    }

    #[test]
    fn a_chunk_that_was_not_read_is_not_ranked() {
        let facts = [fact("f1", 0, 0, &["unread"])];
        let ranked = rank_together(&facts, &[]);
        assert_eq!(ids(&ranked), vec!["f1"]);
        assert_eq!(ranked[0].item, Item::Fact);
    }

    #[test]
    fn a_fact_found_twice_counts_once_with_its_better_score() {
        let facts = [fact("f", 2, 3, &[]), fact("f", 1, 0, &[])];
        let ranked = rank_together(&facts, &[]);
        assert_eq!(ranked.len(), 1);
        assert!((ranked[0].score - fact_score(1, 0)).abs() < 1e-12);
    }

    #[test]
    fn ties_are_broken_by_id_so_the_order_is_deterministic() {
        let facts = [fact("b", 1, 0, &[]), fact("a", 1, 0, &[])];
        assert_eq!(ids(&rank_together(&facts, &[])), vec!["a", "b"]);
    }

    #[test]
    fn fusion_prefers_what_two_lists_share() {
        let lists = vec![
            vec!["x".to_owned(), "y".to_owned()],
            vec!["z".to_owned(), "y".to_owned()],
        ];
        let fused = fuse(&lists);
        assert_eq!(fused[0].0, "y");
        assert_eq!(fused.len(), 3);
    }

    #[test]
    fn fusion_counts_a_repeat_in_one_list_once() {
        let lists = vec![vec!["x".to_owned(), "x".to_owned()]];
        let fused = fuse(&lists);
        assert_eq!(fused.len(), 1);
        assert!((fused[0].1 - reciprocal(0)).abs() < 1e-12);
    }

    #[test]
    fn fusion_of_nothing_is_nothing() {
        assert_eq!(fuse(&[]), Vec::<(String, f64)>::new());
    }
}
