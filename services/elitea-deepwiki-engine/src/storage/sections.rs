//! The wiki page section index (migration 0011, issue #3991): what a build
//! stages, what its publish moves into the live table, and the two reads
//! of the grounded ask (`search_wiki`, `read_wiki_page`).
//!
//! A build stages the sections of the pages it generated
//! ([`crate::storage::build::Build::stage_sections`]) and writes their
//! vectors under its own generation
//! ([`crate::storage::build::Build::stage_section_vectors`]); the publish
//! replaces the wiki's live sections in the transaction that replaces its
//! nodes (`publish`), so a reader sees the sections of the index it
//! reads. The wiki deletion removes them with the other live rows.
//!
//! # The search
//!
//! Hybrid, in one `REPEATABLE READ READ ONLY` snapshot as every index read:
//!
//! * lexical: the folded `fts` column (the `wiki_nodes.fts` rule) against
//!   the question's lexemes OR-ed, so a question matches a section that
//!   names any of its terms, ranked by `ts_rank_cd`;
//! * dense: the question's vector against the section points of the wiki's
//!   active generation, the embedding model checked in the snapshot (as
//!   [`crate::storage::search`] checks it), a hit kept only when the
//!   snapshot holds its section; a generation replaced during the search
//!   starts the read again (at most [`READ_ATTEMPTS`] snapshots);
//! * the two lists fused by the frozen weighted RRF of the node search
//!   ([`DEFAULT_FTS_WEIGHT`], [`DEFAULT_VEC_WEIGHT`], [`RRF_CONSTANT`]).
//!
//! Without a dense store, a question vector or section vectors, the search
//! is lexical; an unreachable elitea-vector degrades it the same way.

use crate::storage::dense::DenseIndex;
use crate::storage::search::{
    DEFAULT_FTS_WEIGHT, DEFAULT_VEC_WEIGHT, READ_ATTEMPTS, READ_SNAPSHOT, RRF_CONSTANT,
    active_vectors, republished_meanwhile, still_active, stored_precision,
};
use crate::storage::{Result, StorageError, WikiKey};
use crate::wiki::sections::WikiSection;
use serde_json::Value;
use sqlx::Row;
use sqlx::postgres::{PgConnection, PgPool, PgRow};
use std::collections::{HashMap, HashSet};

/// The candidates each branch contributes to the fusion.
pub const CANDIDATE_POOL: usize = 30;

/// One stored section.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SectionRecord {
    pub section_id: String,
    pub wiki_version_id: String,
    pub page_key: String,
    pub page_title: String,
    pub ordinal: i32,
    pub slug: String,
    pub heading: String,
    pub heading_path: Vec<String>,
    pub level: i16,
    pub markdown: String,
}

impl SectionRecord {
    /// The section without its heading line(s).
    #[must_use]
    pub fn body(&self) -> &str {
        crate::wiki::sections::body_of(&self.markdown, self.level)
    }

    pub(crate) fn from_row(row: &PgRow) -> Result<Self> {
        Ok(Self {
            section_id: row.try_get("section_id")?,
            wiki_version_id: row.try_get("wiki_version_id")?,
            page_key: row.try_get("page_key")?,
            page_title: row.try_get("page_title")?,
            ordinal: row.try_get("ordinal")?,
            slug: row.try_get("slug")?,
            heading: row.try_get("heading")?,
            heading_path: row.try_get("heading_path")?,
            level: row.try_get("level")?,
            markdown: row.try_get("markdown")?,
        })
    }
}

/// One search result, best first; `score` is the fused RRF score.
#[derive(Debug, Clone, PartialEq)]
pub struct SectionHit {
    pub section: SectionRecord,
    pub score: f64,
}

/// The sections one staging statement inserts.
pub const STAGE_BATCH: usize = 500;

/// Text PostgreSQL can store: a NUL character (which a model can emit) is
/// dropped.
pub(crate) fn storable(text: &str) -> String {
    text.replace('\0', "")
}

/// Stage one batch of `sections` (at most [`STAGE_BATCH`]) of `version`
/// into `build`, in one statement. A repeated section id is refused.
///
/// # Errors
///
/// [`StorageError::Database`].
pub(crate) async fn stage(
    pool: &PgPool,
    build: &str,
    version: &str,
    sections: &[WikiSection],
) -> Result<u64> {
    let text = |pick: fn(&WikiSection) -> &str| -> Vec<String> {
        sections.iter().map(|s| storable(pick(s))).collect()
    };
    let ids: Vec<String> = sections.iter().map(|s| storable(&s.id())).collect();
    let page_keys = text(|s| &s.page_key);
    let titles = text(|s| &s.page_title);
    let slugs = text(|s| &s.slug);
    let headings = text(|s| &s.heading);
    let markdown = text(|s| &s.markdown);
    // A TEXT[] per row: sent as a JSON array, since an array of arrays of
    // different lengths cannot be bound.
    let paths: Vec<String> = sections
        .iter()
        .map(|s| {
            let path: Vec<String> = s.heading_path.iter().map(|h| h.replace('\0', "")).collect();
            Value::from(path).to_string()
        })
        .collect();
    let ordinals: Vec<i32> = sections.iter().map(|s| s.ordinal).collect();
    let levels: Vec<i16> = sections.iter().map(|s| s.level).collect();
    Ok(sqlx::query(
        "INSERT INTO deepwiki_build.wiki_sections (build_id, section_id, wiki_version_id, \
             page_key, page_title, ordinal, slug, heading, heading_path, level, markdown) \
         SELECT $1, u.section_id, $2, u.page_key, u.page_title, u.ordinal, u.slug, u.heading, \
             ARRAY(SELECT jsonb_array_elements_text(u.path::jsonb)), u.level, u.markdown \
         FROM UNNEST($3::text[], $4::text[], $5::text[], $6::int[], $7::text[], $8::text[], \
             $9::text[], $10::smallint[], $11::text[]) \
             AS u(section_id, page_key, page_title, ordinal, slug, heading, path, level, markdown)",
    )
    .bind(build)
    .bind(storable(version))
    .bind(&ids)
    .bind(&page_keys)
    .bind(&titles)
    .bind(&ordinals)
    .bind(&slugs)
    .bind(&headings)
    .bind(&paths)
    .bind(&levels)
    .bind(&markdown)
    .execute(pool)
    .await?
    .rows_affected())
}

/// Remove every section `build` staged (a staging that failed part-way).
///
/// # Errors
///
/// [`StorageError::Database`].
pub(crate) async fn unstage(pool: &PgPool, build: &str) -> Result<u64> {
    Ok(
        sqlx::query("DELETE FROM deepwiki_build.wiki_sections WHERE build_id = $1")
            .bind(build)
            .execute(pool)
            .await?
            .rows_affected(),
    )
}

/// The staged section ids of `build` among `ids`.
///
/// # Errors
///
/// [`StorageError::Database`].
pub(crate) async fn staged_ids(
    pool: &PgPool,
    build: &str,
    ids: &[&str],
) -> Result<HashSet<String>> {
    Ok(sqlx::query_scalar(
        "SELECT section_id FROM deepwiki_build.wiki_sections \
         WHERE build_id = $1 AND section_id = ANY($2)",
    )
    .bind(build)
    .bind(ids)
    .fetch_all(pool)
    .await?
    .into_iter()
    .collect())
}

/// Inside the publish transaction, after the live rows were deleted: the
/// staged sections become the wiki's.
///
/// # Errors
///
/// [`StorageError::Database`].
pub(crate) async fn publish(tx: &mut PgConnection, build: &str, key: &WikiKey) -> Result<u64> {
    Ok(sqlx::query(
        "INSERT INTO wiki_sections (project_id, wiki_id, section_id, wiki_version_id, page_key, \
             page_title, ordinal, slug, heading, heading_path, level, markdown) \
         SELECT $3, $1, section_id, wiki_version_id, page_key, page_title, ordinal, slug, \
             heading, heading_path, level, markdown \
         FROM deepwiki_build.wiki_sections WHERE build_id = $2",
    )
    .bind(key.wiki_id())
    .bind(build)
    .bind(key.project_id())
    .execute(&mut *tx)
    .await?
    .rows_affected())
}

/// Delete one project's wiki's live sections, and what the page sync
/// recorded of its pages (migration 0012): a publish starts a version whose
/// pages the sync has not read, and a deletion leaves nothing. Returns the
/// sections removed.
///
/// # Errors
///
/// [`StorageError::Database`].
pub(crate) async fn delete_live(tx: &mut PgConnection, key: &WikiKey) -> Result<u64> {
    sqlx::query("DELETE FROM wiki_section_pages WHERE project_id = $1 AND wiki_id = $2")
        .bind(key.project_id())
        .bind(key.wiki_id())
        .execute(&mut *tx)
        .await?;
    Ok(
        sqlx::query("DELETE FROM wiki_sections WHERE project_id = $1 AND wiki_id = $2")
            .bind(key.project_id())
            .bind(key.wiki_id())
            .execute(&mut *tx)
            .await?
            .rows_affected(),
    )
}

/// Words a question is full of and a section never needs to match on:
/// the text search configuration (`deepwiki_porter`, migration 0001) has no
/// stopword list, so the question drops them itself before its terms are
/// OR-ed (otherwise "how does the registry work" matches every section on
/// "how", "does" and "the").
pub const STOPWORDS: &[&str] = &[
    "a", "about", "above", "after", "again", "all", "also", "am", "an", "and", "any", "are", "as",
    "at", "be", "because", "been", "before", "being", "between", "both", "but", "by", "can",
    "could", "did", "do", "does", "doing", "done", "each", "explain", "for", "from", "get", "gets",
    "give", "had", "has", "have", "having", "he", "her", "here", "him", "his", "how", "i", "if",
    "in", "into", "is", "it", "its", "just", "me", "more", "most", "my", "no", "not", "of", "off",
    "on", "once", "only", "or", "other", "our", "out", "over", "please", "same", "she", "should",
    "show", "so", "some", "such", "tell", "than", "that", "the", "their", "them", "then", "there",
    "these", "they", "this", "those", "through", "to", "too", "under", "until", "up", "use",
    "used", "uses", "using", "very", "was", "we", "were", "what", "when", "where", "which",
    "while", "who", "whom", "why", "will", "with", "work", "works", "would", "you", "your",
];

/// The words of `query` the lexical branch matches on: folded as the `fts`
/// column folds them, without [`STOPWORDS`]. A question made of stopwords
/// only keeps them all, so it still matches something.
#[must_use]
pub fn lexical_terms(query: &str) -> String {
    let words: Vec<String> = query
        .split(|c: char| !c.is_alphanumeric())
        .filter(|w| !w.is_empty())
        .map(str::to_lowercase)
        .collect();
    let kept: Vec<&str> = words
        .iter()
        .map(String::as_str)
        .filter(|w| !STOPWORDS.contains(w))
        .collect();
    if kept.is_empty() {
        words.join(" ")
    } else {
        kept.join(" ")
    }
}

/// The lexical branch: section ids, best first.
async fn lexical(tx: &mut PgConnection, key: &WikiKey, query: &str) -> Result<Vec<String>> {
    // `plainto_tsquery` joins the lexemes with `&`; the folded text holds
    // no `&`, so turning every `&` into `|` asks for any of them. The rank
    // is divided by 1 + log(length) (normalization 1), so a long section
    // does not win by repeating a common term.
    Ok(sqlx::query_scalar(
        "WITH q AS (SELECT replace(plainto_tsquery('deepwiki_porter', \
             regexp_replace($3, '[^[:alnum:]]+', ' ', 'g'))::text, '&', '|')::tsquery AS q) \
         SELECT section_id FROM wiki_sections, q \
         WHERE project_id = $1 AND wiki_id = $2 AND fts @@ q.q \
         ORDER BY ts_rank_cd(fts, q.q, 1) DESC, section_id \
         LIMIT $4",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(lexical_terms(query))
    .bind(i64::try_from(CANDIDATE_POOL).unwrap_or(i64::MAX))
    .fetch_all(&mut *tx)
    .await?)
}

/// The dense branch: section ids, best first. `None`: the generation
/// searched was replaced meanwhile; the caller starts again.
async fn dense_branch(
    tx: &mut PgConnection,
    pool: &PgPool,
    key: &WikiKey,
    dense: Option<&DenseIndex>,
    embedding: &[f64],
    expected_model: Option<&str>,
) -> Result<Option<Vec<String>>> {
    let Some(active) = active_vectors(tx, key).await? else {
        return Ok(Some(Vec::new()));
    };
    if let Some(expected) = expected_model {
        let stored = active.model.trim();
        if !stored.is_empty() && stored != expected {
            return Err(StorageError::EmbeddingModelChanged {
                wiki_id: key.wiki_id().to_owned(),
                stored: stored.to_owned(),
                expected: expected.to_owned(),
            });
        }
    }
    let Some(store) = dense else {
        return Ok(Some(Vec::new()));
    };
    let vector = stored_precision(embedding);
    let found = match store
        .search_sections(
            key,
            &active.generation,
            &active.space,
            &vector,
            CANDIDATE_POOL,
        )
        .await
    {
        Ok(found) => found,
        Err(error) if error.unavailable => {
            tracing::warn!(wiki = key.wiki_id(), %error, "elitea-vector is unavailable; searching the wiki sections lexically");
            return Ok(Some(Vec::new()));
        }
        Err(error) => return Err(StorageError::Vector(error.to_string())),
    };
    if !still_active(pool, key, &active.generation).await? {
        return Ok(None);
    }
    Ok(Some(found.into_iter().map(|hit| hit.node_id).collect()))
}

/// The frozen weighted RRF over the two ranked lists: ids best first with
/// their fused score; ties keep the first-seen order.
#[must_use]
pub fn fuse(lexical: &[String], dense: &[String], limit: usize) -> Vec<(String, f64)> {
    let mut order: Vec<String> = Vec::new();
    let mut scores: HashMap<String, f64> = HashMap::new();
    for (weight, list) in [(DEFAULT_FTS_WEIGHT, lexical), (DEFAULT_VEC_WEIGHT, dense)] {
        for (position, id) in list.iter().enumerate() {
            let rank = f64::from(u32::try_from(position).unwrap_or(u32::MAX)) + 1.0;
            let entry = scores.entry(id.clone()).or_insert_with(|| {
                order.push(id.clone());
                0.0
            });
            *entry += weight / (RRF_CONSTANT + rank);
        }
    }
    let mut fused: Vec<(String, f64)> = order
        .into_iter()
        .map(|id| {
            let score = scores.get(&id).copied().unwrap_or(0.0);
            (id, score)
        })
        .collect();
    fused.sort_by(|a, b| b.1.total_cmp(&a.1));
    fused.truncate(limit);
    fused
}

async fn records(
    tx: &mut PgConnection,
    key: &WikiKey,
    ids: &[&str],
) -> Result<HashMap<String, SectionRecord>> {
    let rows = sqlx::query(
        "SELECT section_id, wiki_version_id, page_key, page_title, ordinal, slug, heading, \
             heading_path, level, markdown FROM wiki_sections \
         WHERE project_id = $1 AND wiki_id = $2 AND section_id = ANY($3)",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(ids)
    .fetch_all(&mut *tx)
    .await?;
    rows.iter()
        .map(|row| SectionRecord::from_row(row).map(|r| (r.section_id.clone(), r)))
        .collect()
}

/// The `k` sections of the wiki that best answer `query`, best first.
///
/// # Errors
///
/// [`StorageError::Database`]; [`StorageError::EmbeddingModelChanged`] when
/// `expected_model` is not the wiki's; [`StorageError::Vector`] for a query
/// vector the store refuses; [`StorageError::Busy`] when the wiki was
/// republished during every attempt.
pub async fn search(
    pool: &PgPool,
    key: &WikiKey,
    dense: Option<&DenseIndex>,
    query: &str,
    embedding: Option<&[f64]>,
    k: usize,
    expected_model: Option<&str>,
) -> Result<Vec<SectionHit>> {
    if query.trim().is_empty() {
        return Ok(Vec::new());
    }
    for _ in 0..READ_ATTEMPTS {
        let mut tx = pool.begin_with(READ_SNAPSHOT).await?;
        let lexical = lexical(&mut tx, key, query).await?;
        let dense = match embedding {
            Some(vector) if !vector.is_empty() => {
                match dense_branch(&mut tx, pool, key, dense, vector, expected_model).await? {
                    Some(ids) => ids,
                    None => continue,
                }
            }
            _ => Vec::new(),
        };
        // A dense hit whose section this snapshot does not hold is dropped
        // (the records read below are the snapshot's).
        let candidates: Vec<&str> = lexical.iter().chain(&dense).map(String::as_str).collect();
        let mut held = records(&mut tx, key, &candidates).await?;
        let dense: Vec<String> = dense
            .into_iter()
            .filter(|id| held.contains_key(id))
            .collect();
        let hits = fuse(&lexical, &dense, k)
            .into_iter()
            .filter_map(|(id, score)| {
                held.remove(&id)
                    .map(|section| SectionHit { section, score })
            })
            .collect();
        tx.rollback().await?;
        return Ok(hits);
    }
    Err(republished_meanwhile(key))
}

/// Every section of one page, in page order (empty: no such page).
///
/// # Errors
///
/// [`StorageError::Database`].
pub async fn page(pool: &PgPool, key: &WikiKey, page_key: &str) -> Result<Vec<SectionRecord>> {
    let rows = sqlx::query(
        "SELECT section_id, wiki_version_id, page_key, page_title, ordinal, slug, heading, \
             heading_path, level, markdown FROM wiki_sections \
         WHERE project_id = $1 AND wiki_id = $2 AND page_key = $3 ORDER BY ordinal",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(page_key)
    .fetch_all(pool)
    .await?;
    rows.iter().map(SectionRecord::from_row).collect()
}

/// The pages the wiki's index holds: `(page_key, page_title)`, in key
/// order, at most `limit`.
///
/// # Errors
///
/// [`StorageError::Database`].
pub async fn pages(pool: &PgPool, key: &WikiKey, limit: usize) -> Result<Vec<(String, String)>> {
    Ok(sqlx::query_as(
        "SELECT page_key, min(page_title) FROM wiki_sections \
         WHERE project_id = $1 AND wiki_id = $2 GROUP BY page_key ORDER BY page_key LIMIT $3",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(i64::try_from(limit).unwrap_or(i64::MAX))
    .fetch_all(pool)
    .await?)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_question_drops_its_stopwords_unless_it_is_only_stopwords() {
        assert_eq!(
            lexical_terms("How does the Registry handle the session?"),
            "registry handle session"
        );
        assert_eq!(lexical_terms("what is it"), "what is it");
        assert_eq!(lexical_terms("C++ & the_parser"), "c parser");
    }

    #[test]
    fn the_fusion_is_the_weighted_rrf() {
        let ids = |v: &[&str]| v.iter().map(|s| (*s).to_owned()).collect::<Vec<_>>();
        let fused = fuse(&ids(&["a", "b"]), &ids(&["b", "c"]), 10);
        let order: Vec<&str> = fused.iter().map(|(id, _)| id.as_str()).collect();
        // b is in both lists; c, first of the heavier dense list, beats a.
        assert_eq!(order, ["b", "c", "a"]);
        let b = DEFAULT_FTS_WEIGHT / 62.0 + DEFAULT_VEC_WEIGHT / 61.0;
        assert!((fused[0].1 - b).abs() < 1e-12);
        assert_eq!(fuse(&ids(&["a", "b"]), &[], 1).len(), 1);
    }
}
