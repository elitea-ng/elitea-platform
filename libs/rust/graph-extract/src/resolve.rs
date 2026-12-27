//! Basic entity resolution: the entities that several chunks name, merged
//! into one graph.
//!
//! Two steps, both deterministic:
//!
//! 1. **Name and type.** Entities of one type whose names have the same key
//!    ([`name_key`]) are one entity: `ACME Corp.` and `acme corp`.
//! 2. **Embedding.** Entities of one type whose name-and-type text embeds
//!    close together (cosine at or above [`Options::threshold`]) are merged
//!    too: `PostgreSQL` and `Postgres`. Two guards keep different things
//!    apart however alike they read. Different types never merge. Names that
//!    differ in a word with a digit (`Release 3.1`, `Release 3.2`;
//!    `PROJ-123`, `PROJ-124`) never merge. And a group merges only when
//!    every pair in it is close (complete linkage), so a chain of near
//!    names does not pull far ones together.
//!
//! A merged entity keeps the union of what its parts had: every spelling
//! (the most used is the name, the rest are aliases), every description and
//! every [`Origin`], the chunk and the document it was read from. Relations
//! and claims are carried to the merged entities and keep their origins
//! too.
//!
//! The same set of extractions gives the same [`Graph`], whatever order they
//! come in: every map is ordered and every list is sorted.
//!
//! The crate calls no embedder. [`resolve`] takes a closure; a caller that
//! embeds asynchronously uses [`Draft`]: [`Draft::texts`], embed them, then
//! [`Draft::finish`].
//!
//! The comparison of every pair of one type is quadratic in the number of
//! entities of that type. That is enough for a test of graph search; an
//! index over millions of entities needs candidates from a nearest-neighbour
//! search instead.

use crate::normalise::{name_key, numbered_words};
use crate::record::{Claim, Endpoint, Extraction, Origin, Relation};
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet, HashSet};

/// The cosine at or above which two entities of one type are merged, unless
/// a caller sets it. A starting point: the test of graph search tunes it.
pub const DEFAULT_THRESHOLD: f64 = 0.9;

/// How resolution is tuned.
#[derive(Debug, Clone, Copy, PartialEq)]
pub struct Options {
    /// The cosine at or above which two entities are merged. Above 1.0 (or
    /// `NaN`) no embedding merge is made.
    pub threshold: f64,
}

impl Default for Options {
    fn default() -> Self {
        Self {
            threshold: DEFAULT_THRESHOLD,
        }
    }
}

/// An entity after resolution.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ResolvedEntity {
    /// `type:name key` of the entity's own spelling; the same on every run.
    pub id: String,
    pub name: String,
    #[serde(rename = "type")]
    pub kind: String,
    /// The other spellings, sorted.
    pub aliases: Vec<String>,
    /// Every distinct description, sorted.
    pub descriptions: Vec<String>,
    /// The chunks and documents it was read from, sorted.
    pub origins: Vec<Origin>,
}

/// A relation after resolution, between entity ids.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct ResolvedRelation {
    pub source: String,
    pub target: String,
    #[serde(rename = "type")]
    pub kind: String,
    pub descriptions: Vec<String>,
    /// The sum over the chunks that state it, each counted once at its
    /// strongest, of the model's strength (0.1 to 1.0).
    pub weight: f64,
    pub origins: Vec<Origin>,
}

/// A claim after resolution.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ResolvedClaim {
    pub text: String,
    /// The id of the entity it is about.
    pub subject: Option<String>,
    pub origins: Vec<Origin>,
}

/// The resolved graph: entities by id, relations by (source, target, type),
/// claims by text.
#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct Graph {
    pub entities: Vec<ResolvedEntity>,
    pub relations: Vec<ResolvedRelation>,
    pub claims: Vec<ResolvedClaim>,
}

/// What is wrong with the vectors an embedder gave.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum VectorError {
    /// There is not one vector per text.
    Count { expected: usize, got: usize },
    /// A vector is not as long as the first.
    Size {
        index: usize,
        expected: usize,
        got: usize,
    },
}

/// Why [`resolve`] gave no graph.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Error<E> {
    /// The caller's embedder failed.
    Embedder(E),
    /// The embedder gave vectors that do not fit the texts.
    Vectors(VectorError),
}

/// Resolve, embedding with the caller's closure: it is given the texts of
/// [`Draft::texts`] and returns one vector per text, in order. It is not
/// called when there is nothing to resolve.
///
/// # Errors
///
/// [`Error::Embedder`] with the embedder's error, or [`Error::Vectors`] when
/// its vectors do not fit.
pub fn resolve<E>(
    extractions: &[Extraction],
    embed: impl FnOnce(&[String]) -> Result<Vec<Vec<f32>>, E>,
    options: Options,
) -> Result<Graph, Error<E>> {
    let draft = Draft::new(extractions);
    let texts = draft.texts();
    let vectors = if texts.is_empty() {
        Vec::new()
    } else {
        embed(texts.as_slice()).map_err(Error::Embedder)?
    };
    draft.finish(&vectors, options).map_err(Error::Vectors)
}

/// (type, name key): what step 1 merges on.
type Key = (String, String);

/// Everything the chunks said about one (type, name key).
#[derive(Debug, Clone, Default)]
struct Group {
    /// Each spelling and how often it was written.
    names: BTreeMap<String, usize>,
    descriptions: BTreeSet<String>,
    origins: BTreeSet<Origin>,
}

impl Group {
    /// The most used spelling; of equal ones the smallest.
    fn canonical_name(&self) -> &str {
        self.names
            .iter()
            .max_by(|a, b| a.1.cmp(b.1).then_with(|| b.0.cmp(a.0)))
            .map_or("", |(name, _)| name.as_str())
    }
}

fn touch(
    groups: &mut BTreeMap<Key, Group>,
    name: &str,
    kind: &str,
    description: &str,
    origin: &Origin,
) {
    let key = name_key(name);
    if key.is_empty() {
        return;
    }
    let group = groups.entry((kind.to_owned(), key)).or_default();
    *group.names.entry(name.trim().to_owned()).or_insert(0) += 1;
    if !description.is_empty() {
        group.descriptions.insert(description.to_owned());
    }
    group.origins.insert(origin.clone());
}

/// Step 1 done: the entities merged by name and type, ready for the
/// embedding step.
#[derive(Debug, Clone)]
pub struct Draft {
    groups: BTreeMap<Key, Group>,
    relations: Vec<Relation>,
    claims: Vec<Claim>,
}

impl Draft {
    /// Merge by name and type. The extractions can be in any order. A
    /// relation's end or a claim's subject that no entity record lists
    /// becomes an entity too.
    #[must_use]
    pub fn new(extractions: &[Extraction]) -> Self {
        let mut groups = BTreeMap::new();
        for extraction in extractions {
            for entity in &extraction.entities {
                touch(
                    &mut groups,
                    &entity.name,
                    &entity.kind,
                    &entity.description,
                    &entity.origin,
                );
            }
            for relation in &extraction.relations {
                for end in [&relation.source, &relation.target] {
                    touch(&mut groups, &end.name, &end.kind, "", &relation.origin);
                }
            }
            for claim in &extraction.claims {
                if let Some(subject) = &claim.subject {
                    touch(&mut groups, &subject.name, &subject.kind, "", &claim.origin);
                }
            }
        }
        Self {
            groups,
            relations: extractions
                .iter()
                .flat_map(|extraction| extraction.relations.iter().cloned())
                .collect(),
            claims: extractions
                .iter()
                .flat_map(|extraction| extraction.claims.iter().cloned())
                .collect(),
        }
    }

    /// The text to embed for each entity, sorted by type and name key:
    /// `name (type)`.
    #[must_use]
    pub fn texts(&self) -> Vec<String> {
        self.groups
            .iter()
            .map(|((kind, _), group)| format!("{} ({kind})", group.canonical_name()))
            .collect()
    }

    /// Merge by embedding and build the graph. `vectors` has one vector per
    /// text of [`Draft::texts`], in that order, all of one length. A zero
    /// vector merges with nothing.
    ///
    /// # Errors
    ///
    /// [`VectorError`] when the vectors do not fit the texts.
    pub fn finish(&self, vectors: &[Vec<f32>], options: Options) -> Result<Graph, VectorError> {
        let keys: Vec<&Key> = self.groups.keys().collect();
        let groups: Vec<&Group> = self.groups.values().collect();
        let units = unit_vectors(vectors, groups.len())?;
        let clusters = cluster(&keys, &units, options.threshold);
        let (entities, ids) = build_entities(&keys, &groups, &clusters);
        Ok(Graph {
            entities,
            relations: build_relations(&self.relations, &ids),
            claims: build_claims(&self.claims, &ids),
        })
    }
}

/// Each vector scaled to length 1 (`None` for one that cannot be), after
/// checking that they fit `expected` texts.
fn unit_vectors(
    vectors: &[Vec<f32>],
    expected: usize,
) -> Result<Vec<Option<Vec<f64>>>, VectorError> {
    if vectors.len() != expected {
        return Err(VectorError::Count {
            expected,
            got: vectors.len(),
        });
    }
    let width = vectors.first().map_or(0, Vec::len);
    let mut units = Vec::with_capacity(expected);
    for (index, vector) in vectors.iter().enumerate() {
        if vector.len() != width {
            return Err(VectorError::Size {
                index,
                expected: width,
                got: vector.len(),
            });
        }
        let norm = vector
            .iter()
            .map(|x| f64::from(*x).powi(2))
            .sum::<f64>()
            .sqrt();
        units.push(if norm.is_finite() && norm > 0.0 {
            Some(vector.iter().map(|x| f64::from(*x) / norm).collect())
        } else {
            None
        });
    }
    Ok(units)
}

/// The pairs (cosine, i, j) of entities that may merge: the same type, the
/// same digit words, the cosine at or above `threshold`. Entities are
/// sorted by type, so a type's entities are next to each other.
fn candidate_pairs(
    keys: &[&Key],
    units: &[Option<Vec<f64>>],
    threshold: f64,
) -> Vec<(f64, usize, usize)> {
    let words: Vec<Vec<&str>> = keys.iter().map(|key| numbered_words(&key.1)).collect();
    let mut pairs = Vec::new();
    for (i, first) in units.iter().enumerate() {
        let Some(first) = first else {
            continue;
        };
        for j in i + 1..units.len() {
            if keys[j].0 != keys[i].0 {
                break;
            }
            let Some(second) = &units[j] else {
                continue;
            };
            if words[i] != words[j] {
                continue;
            }
            let similarity: f64 = first.iter().zip(second).map(|(x, y)| x * y).sum();
            if similarity >= threshold {
                pairs.push((similarity, i, j));
            }
        }
    }
    pairs
}

/// The entities grouped into the sets that merge: strongest pair first, and
/// two sets join only when every entity of one is a candidate with every
/// entity of the other. Each set is sorted, and the sets are in the order of
/// their first entity.
fn cluster(keys: &[&Key], units: &[Option<Vec<f64>>], threshold: f64) -> Vec<Vec<usize>> {
    let mut pairs = candidate_pairs(keys, units, threshold);
    pairs.sort_by(|a, b| b.0.total_cmp(&a.0).then(a.1.cmp(&b.1)).then(a.2.cmp(&b.2)));
    let linked: HashSet<(usize, usize)> = pairs.iter().map(|&(_, i, j)| (i, j)).collect();
    let mut set_of: Vec<usize> = (0..keys.len()).collect();
    let mut sets: Vec<Vec<usize>> = (0..keys.len()).map(|i| vec![i]).collect();
    for (_, i, j) in pairs {
        let (a, b) = (set_of[i], set_of[j]);
        if a == b {
            continue;
        }
        let all_linked = sets[a].iter().all(|&x| {
            sets[b]
                .iter()
                .all(|&y| linked.contains(&(x.min(y), x.max(y))))
        });
        if !all_linked {
            continue;
        }
        let (keep, gone) = (a.min(b), a.max(b));
        let moved = std::mem::take(&mut sets[gone]);
        for &member in &moved {
            set_of[member] = keep;
        }
        sets[keep].extend(moved);
        sets[keep].sort_unstable();
    }
    sets.retain(|set| !set.is_empty());
    sets
}

/// The entities of the sets, sorted by id, and the id each (type, name key)
/// went to. A set is named after its member that was read from the most
/// chunks (of equal ones, the first).
fn build_entities(
    keys: &[&Key],
    groups: &[&Group],
    clusters: &[Vec<usize>],
) -> (Vec<ResolvedEntity>, BTreeMap<Key, String>) {
    let mut ids = BTreeMap::new();
    let mut entities = Vec::new();
    for members in clusters {
        let Some(lead) = members
            .iter()
            .copied()
            .max_by_key(|&member| (groups[member].origins.len(), std::cmp::Reverse(member)))
        else {
            continue;
        };
        let id = format!("{}:{}", keys[lead].0, keys[lead].1);
        let name = groups[lead].canonical_name().to_owned();
        let mut aliases = BTreeSet::new();
        let mut descriptions = BTreeSet::new();
        let mut origins = BTreeSet::new();
        for &member in members {
            let group = groups[member];
            aliases.extend(group.names.keys().cloned());
            descriptions.extend(group.descriptions.iter().cloned());
            origins.extend(group.origins.iter().cloned());
            ids.insert(keys[member].clone(), id.clone());
        }
        aliases.remove(&name);
        entities.push(ResolvedEntity {
            id,
            name,
            kind: keys[lead].0.clone(),
            aliases: aliases.into_iter().collect(),
            descriptions: descriptions.into_iter().collect(),
            origins: origins.into_iter().collect(),
        });
    }
    entities.sort_by(|a, b| a.id.cmp(&b.id));
    (entities, ids)
}

/// The id an end of a relation, or a claim's subject, went to.
fn id_of<'a>(ids: &'a BTreeMap<Key, String>, end: &Endpoint) -> Option<&'a String> {
    ids.get(&(end.kind.clone(), name_key(&end.name)))
}

/// (source id, target id, relation type)
type RelationKey = (String, String, String);

/// (claim text key, subject id)
type ClaimKey = (String, Option<String>);

/// What the relations between two entities add up to.
#[derive(Default)]
struct RelationSum {
    descriptions: BTreeSet<String>,
    /// The strongest weight each chunk gave it.
    strongest: BTreeMap<Origin, f64>,
}

fn build_relations(relations: &[Relation], ids: &BTreeMap<Key, String>) -> Vec<ResolvedRelation> {
    let mut sums: BTreeMap<RelationKey, RelationSum> = BTreeMap::new();
    for relation in relations {
        let (Some(source), Some(target)) =
            (id_of(ids, &relation.source), id_of(ids, &relation.target))
        else {
            continue;
        };
        if source == target {
            continue;
        }
        let sum = sums
            .entry((source.clone(), target.clone(), relation.kind.clone()))
            .or_default();
        if !relation.description.is_empty() {
            sum.descriptions.insert(relation.description.clone());
        }
        let strongest = sum.strongest.entry(relation.origin.clone()).or_insert(0.0);
        *strongest = strongest.max(relation.weight);
    }
    sums.into_iter()
        .map(|((source, target, kind), sum)| ResolvedRelation {
            source,
            target,
            kind,
            descriptions: sum.descriptions.into_iter().collect(),
            weight: sum.strongest.values().sum(),
            origins: sum.strongest.into_keys().collect(),
        })
        .collect()
}

/// The spellings and origins of one claim.
#[derive(Default)]
struct ClaimSum {
    texts: BTreeSet<String>,
    origins: BTreeSet<Origin>,
}

fn build_claims(claims: &[Claim], ids: &BTreeMap<Key, String>) -> Vec<ResolvedClaim> {
    let mut sums: BTreeMap<ClaimKey, ClaimSum> = BTreeMap::new();
    for claim in claims {
        let key = name_key(&claim.text);
        if key.is_empty() {
            continue;
        }
        let subject = claim
            .subject
            .as_ref()
            .and_then(|end| id_of(ids, end))
            .cloned();
        let sum = sums.entry((key, subject)).or_default();
        sum.texts.insert(claim.text.clone());
        sum.origins.insert(claim.origin.clone());
    }
    sums.into_iter()
        .map(|((_, subject), sum)| ResolvedClaim {
            text: sum.texts.into_iter().next().unwrap_or_default(),
            subject,
            origins: sum.origins.into_iter().collect(),
        })
        .collect()
}
