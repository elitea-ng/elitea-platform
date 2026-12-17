//! The wiki page section index (migration 0011, issue #3991): what a build
//! stages, what its publish moves into the live table, and the two reads
//! of the grounded ask (`search_wiki`, `read_wiki_page`).
//!
//! A build stages the sections of the pages it generated
//! ([`crate::storage::build::Build::stage_sections`]) and writes their
//! vectors under its own generation
//! ([`crate::storage::build::Build::stage_section_vectors`]); the publish
//! replaces the wiki's live sections in the transaction that replaces its
//! nodes ([`publish`]), so a reader sees the sections of the index it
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

    fn from_row(row: &PgRow) -> Result<Self> {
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

/// Stage `sections` of `version` into `build`, in one transaction. A
/// repeated section id is refused (a page key is listed once per run).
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
    let mut tx = pool.begin().await?;
    let mut staged = 0;
    for section in sections {
        staged += sqlx::query(
            "INSERT INTO deepwiki_build.wiki_sections (build_id, section_id, wiki_version_id, \
                 page_key, page_title, ordinal, slug, heading, heading_path, level, markdown) \
             VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)",
        )
        .bind(build)
        .bind(section.id())
        .bind(version)
        .bind(&section.page_key)
        .bind(&section.page_title)
        .bind(section.ordinal)
        .bind(&section.slug)
        .bind(&section.heading)
        .bind(&section.heading_path)
        .bind(section.level)
        .bind(&section.markdown)
        .execute(&mut *tx)
        .await?
        .rows_affected();
    }
    tx.commit().await?;
    Ok(staged)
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

/// Delete one project's wiki's live sections.
///
/// # Errors
///
/// [`StorageError::Database`].
pub(crate) async fn delete_live(tx: &mut PgConnection, key: &WikiKey) -> Result<u64> {
    Ok(
        sqlx::query("DELETE FROM wiki_sections WHERE project_id = $1 AND wiki_id = $2")
            .bind(key.project_id())
            .bind(key.wiki_id())
            .execute(&mut *tx)
            .await?
            .rows_affected(),
    )
}

/// The lexical branch: section ids, best first.
async fn lexical(tx: &mut PgConnection, key: &WikiKey, query: &str) -> Result<Vec<String>> {
    // `plainto_tsquery` joins the lexemes with `&`; the folded text holds
    // no `&`, so turning every `&` into `|` asks for any of them.
    Ok(sqlx::query_scalar(
        "WITH q AS (SELECT replace(plainto_tsquery('deepwiki_porter', \
             regexp_replace($3, '[^[:alnum:]]+', ' ', 'g'))::text, '&', '|')::tsquery AS q) \
         SELECT section_id FROM wiki_sections, q \
         WHERE project_id = $1 AND wiki_id = $2 AND fts @@ q.q \
         ORDER BY ts_rank_cd(fts, q.q) DESC, section_id \
         LIMIT $4",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(query)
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
        let lexical = lexical(&mut *tx, key, query).await?;
        let dense = match embedding {
            Some(vector) if !vector.is_empty() => {
                match dense_branch(&mut *tx, pool, key, dense, vector, expected_model).await? {
                    Some(ids) => ids,
                    None => continue,
                }
            }
            _ => Vec::new(),
        };
        // A dense hit whose section this snapshot does not hold is dropped
        // (the records read below are the snapshot's).
        let candidates: Vec<&str> = lexical.iter().chain(&dense).map(String::as_str).collect();
        let mut held = records(&mut *tx, key, &candidates).await?;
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
    fn the_fusion_is_the_weighted_rrf() {
        let ids = |v: &[&str]| v.iter().map(|s| (*s).to_owned()).collect::<Vec<_>>();
        let fused = fuse(&ids(&["a", "b"]), &ids(&["b", "c"]), 10);
        let order: Vec<&str> = fused.iter().map(|(id, _)| id.as_str()).collect();
        assert_eq!(order, ["b", "a", "c"]);
        let b = DEFAULT_FTS_WEIGHT / 62.0 + DEFAULT_VEC_WEIGHT / 61.0;
        assert!((fused[0].1 - b).abs() < 1e-12);
        assert_eq!(fuse(&ids(&["a", "b"]), &[], 1).len(), 1);
    }
}
