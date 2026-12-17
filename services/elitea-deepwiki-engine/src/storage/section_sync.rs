//! Keeping the wiki section index in step with the pages in the bucket
//! (migration 0012, issue #4013).
//!
//! A generation indexes the sections of the pages it publishes
//! ([`crate::storage::sections`]). After that a page can change without a
//! generation (a reader edits it), and a wiki generated before the section
//! index has pages and no sections. The pages are in the platform's artifact
//! bucket, which only the host can read, so the host drives this: on a
//! question about a wiki it sends the newest version's pages with a
//! fingerprint each, and [`sync_pages`]
//!
//! * names the pages whose fingerprint is not the one recorded (the host
//!   reads those and calls again with their markdown);
//! * re-indexes a page whose markdown it is given: the page's sections are
//!   split again ([`crate::wiki::sections::split_page`]) and, when they
//!   differ from the stored ones, replace them, and the page's old section
//!   vectors are dropped; an unchanged page only has its fingerprint
//!   recorded.
//!
//! All of it runs in ONE transaction under the wiki's publish lock (the lock
//! a publish and a deletion take, [`PUBLISH_WIKI_LOCK`]), so a reader sees a
//! page's old sections or its new ones and never a mix, and a publish that
//! replaces the wiki meanwhile is never undone. The wait for the lock is
//! short ([`SYNC_LOCK_WAIT`]): the caller is a question, which goes on with
//! the index as it is ([`StorageError::Busy`]).
//!
//! The sections a sync writes are embedded with the wiki's embedding model
//! and the question's bearer BEFORE the lock is taken
//! ([`changed_sections`], [`IndexSpace`], [`SectionVectors`]) and their
//! vectors are written under the wiki's active generation inside it. When
//! the model plane refuses (a budget, an outage) or elitea-vector refuses
//! the write, the sections are written without vectors and found by the
//! lexical branch of the search until the next generation; that is logged
//! and never fails the sync. The old vectors are deleted BEFORE the
//! transaction commits; when that fails nothing is committed and the next
//! question tries again.
//!
//! Only the version the index holds is synced: when the index has sections
//! of another version than the one the host read (a generation published
//! one the bucket does not hold yet), nothing is done. A wiki with no
//! sections takes the host's version (the backfill), and a wiki the index
//! does not hold at all (never generated, or deleted) is left alone.

use crate::storage::build::{PUBLISH_WIKI_LOCK, apply_settings, publish_wiki_lock_object};
use crate::storage::delete::is_wait_timeout;
use crate::storage::dense::{DenseIndex, Space};
use crate::storage::search::active_vectors;
use crate::storage::sections::{SectionRecord, storable};
use crate::storage::{Result, StorageError, WikiKey};
use crate::wiki::sections::{WikiSection, split_page};
use serde_json::Value;
use sqlx::Connection;
use sqlx::postgres::{PgConnection, PgPool};
use std::collections::{HashMap, HashSet};
use std::time::Duration;

/// How long a sync waits for a publish or a deletion of the same wiki.
pub const SYNC_LOCK_WAIT: Duration = Duration::from_secs(2);

/// The pages one sync takes, at most.
pub const MAX_PAGES: usize = 2_000;

/// How long one elitea-vector call inside the lock may take: well under
/// the wait of a publish or deletion queued behind the sync.
pub const VECTOR_CALL_TIMEOUT: Duration = Duration::from_secs(10);

/// One page as the host sees it in the bucket.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PageState {
    /// The page's object key, as the manifest lists it.
    pub page_key: String,
    /// What the bucket says of the object (its modification time and size):
    /// changes when the page is rewritten.
    pub fingerprint: String,
    /// The page's markdown, when the host read it.
    pub markdown: Option<String>,
}

/// What the index holds of the wiki, as a sync found it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SyncState {
    /// The pages were compared (and those with markdown synced).
    Synced,
    /// The index does not hold the wiki: nothing to sync into.
    NoIndex,
    /// The index holds sections of another version than the host's.
    OtherVersion,
}

impl SyncState {
    /// The word the tool result carries.
    #[must_use]
    pub fn status(self) -> &'static str {
        match self {
            Self::Synced => "synced",
            Self::NoIndex => "no_index",
            Self::OtherVersion => "other_version",
        }
    }
}

/// What [`sync_pages`] did.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SyncOutcome {
    pub state: SyncState,
    /// The version the index's sections are of ("" when it has none).
    pub indexed_version: String,
    /// Pages whose fingerprint changed and whose markdown was not given:
    /// the caller reads them and calls again.
    pub stale: Vec<String>,
    /// Pages whose sections were replaced.
    pub reindexed: Vec<String>,
    /// Pages given with markdown whose sections were already that text.
    pub unchanged: u64,
    /// Pages the index held that the version's full listing no longer
    /// names (deleted or renamed): their sections were removed.
    pub pages_removed: Vec<String>,
    /// Section rows written and removed.
    pub sections_written: u64,
    pub sections_removed: u64,
    /// Section vectors written for the re-indexed pages (0: keyword only).
    pub vectors_written: u64,
    /// Section ids whose vectors were dropped from elitea-vector (a section
    /// that had none counts too: the delete is by id).
    pub vectors_dropped: u64,
}

impl SyncOutcome {
    fn nothing(state: SyncState, indexed_version: String) -> Self {
        Self {
            state,
            indexed_version,
            stale: Vec::new(),
            reindexed: Vec::new(),
            unchanged: 0,
            pages_removed: Vec::new(),
            sections_written: 0,
            sections_removed: 0,
            vectors_written: 0,
            vectors_dropped: 0,
        }
    }
}

/// Where the old vectors of a re-indexed page go.
#[derive(Debug, Clone, Copy)]
pub enum Vectors<'a> {
    /// elitea-vector, with the invocation's bearer.
    Store(&'a DenseIndex),
    /// No dense store is configured: there are no vectors to drop.
    Off,
    /// A store is configured and cannot be used (no bearer): a page is not
    /// re-indexed, since its old vectors would stay.
    Missing(&'a str),
}

/// What the index holds of a wiki, read without the lock.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Probe {
    /// The index holds the wiki (its `wikis` row).
    pub indexed: bool,
    /// The version of its sections; `None` when it has none.
    pub version: Option<String>,
}

/// What the index holds of `key`: the host's first step, before it lists
/// the wiki's pages.
///
/// # Errors
///
/// [`StorageError::Database`].
pub async fn probe(pool: &PgPool, key: &WikiKey) -> Result<Probe> {
    let indexed: bool = sqlx::query_scalar(
        "SELECT EXISTS (SELECT 1 FROM wikis WHERE project_id = $1 AND wiki_id = $2)",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_one(pool)
    .await?;
    let version = sqlx::query_scalar(
        "SELECT wiki_version_id FROM wiki_sections WHERE project_id = $1 AND wiki_id = $2 LIMIT 1",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_optional(pool)
    .await?;
    Ok(Probe { indexed, version })
}

/// The wiki's vector space: the generation its search reads, the model
/// its vectors were made with, and their space.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct IndexSpace {
    pub generation: String,
    pub model: String,
    pub space: Space,
}

/// The wiki's [`IndexSpace`]; `None` when its index holds no vector.
///
/// # Errors
///
/// [`StorageError::Database`]; [`StorageError::Vector`] for a recorded
/// dimension elitea-vector cannot hold.
pub async fn index_space(pool: &PgPool, key: &WikiKey) -> Result<Option<IndexSpace>> {
    let mut connection = pool.acquire().await?;
    Ok(active_vectors(&mut connection, key)
        .await?
        .map(|active| IndexSpace {
            generation: active.generation,
            model: active.model,
            space: active.space,
        }))
}

/// The vectors of the sections a sync will write, made before the lock:
/// by section id, in `space` under `generation`. A section without one is
/// written without a vector.
#[derive(Debug, Clone, PartialEq)]
pub struct SectionVectors {
    pub generation: String,
    pub space: Space,
    pub vectors: HashMap<String, Vec<f32>>,
}

/// The sections of the pages given with markdown whose stored sections are
/// not that text: what a sync will write, for the caller to embed before
/// it syncs. Read without the lock; the sync decides again under it.
///
/// # Errors
///
/// [`StorageError::Database`].
pub async fn changed_sections(
    pool: &PgPool,
    key: &WikiKey,
    version: &str,
    pages: &[PageState],
) -> Result<Vec<WikiSection>> {
    let version = storable(version);
    let mut connection = pool.acquire().await?;
    let mut changed = Vec::new();
    let mut seen: HashSet<&str> = HashSet::new();
    for page in pages {
        let Some(markdown) = &page.markdown else {
            continue;
        };
        if !seen.insert(page.page_key.as_str()) {
            continue;
        }
        let fresh = split_page(&page.page_key, markdown);
        let stored = page_sections(&mut connection, key, &page.page_key).await?;
        if !same_sections(&stored, &fresh, &version) {
            changed.extend(fresh);
        }
    }
    Ok(changed)
}

/// Sync the section index of `key` with `pages` of `version`. See the
/// module comment.
///
/// # Errors
///
/// [`StorageError::Busy`] when a publish or deletion of the wiki held it
/// past [`SYNC_LOCK_WAIT`]; [`StorageError::Vector`] when the old vectors
/// could not be dropped (nothing was committed);
/// [`StorageError::Database`].
pub async fn sync_pages(
    pool: &PgPool,
    key: &WikiKey,
    version: &str,
    pages: &[PageState],
    vectors: Vectors<'_>,
    fresh_vectors: Option<&SectionVectors>,
) -> Result<SyncOutcome> {
    sync(pool, key, version, pages, false, vectors, fresh_vectors).await
}

/// [`sync_pages`] with `pages` the version's WHOLE listing: a page the index
/// holds and the listing does not name (deleted or renamed since) loses its
/// sections, its record and its vectors.
///
/// # Errors
///
/// As [`sync_pages`].
pub async fn sync_listing(
    pool: &PgPool,
    key: &WikiKey,
    version: &str,
    pages: &[PageState],
    vectors: Vectors<'_>,
) -> Result<SyncOutcome> {
    sync(pool, key, version, pages, true, vectors, None).await
}

async fn sync(
    pool: &PgPool,
    key: &WikiKey,
    version: &str,
    pages: &[PageState],
    complete: bool,
    vectors: Vectors<'_>,
    fresh_vectors: Option<&SectionVectors>,
) -> Result<SyncOutcome> {
    let mut connection = pool.acquire().await?;
    let mut tx = connection.begin().await?;
    let wait = SYNC_LOCK_WAIT;
    apply_settings(
        &mut tx,
        &[
            ("lock_timeout", format!("{}ms", wait.as_millis())),
            (
                "statement_timeout",
                format!("{}ms", (wait + Duration::from_secs(1)).as_millis()),
            ),
        ],
    )
    .await?;
    if let Err(error) = sqlx::query("SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))")
        .bind(PUBLISH_WIKI_LOCK)
        .bind(publish_wiki_lock_object(key))
        .execute(&mut *tx)
        .await
    {
        if is_wait_timeout(&error) {
            return Err(StorageError::Busy(format!(
                "wiki {} is being published or deleted; its section index is synced on a later question",
                key.wiki_id()
            )));
        }
        return Err(error.into());
    }
    // The statements past the lock: a page's rows, bounded by the page.
    apply_settings(
        &mut tx,
        &[
            ("lock_timeout", "5000ms".to_owned()),
            ("statement_timeout", "60000ms".to_owned()),
        ],
    )
    .await?;
    let outcome = sync_locked(
        &mut tx,
        key,
        version,
        pages,
        complete,
        vectors,
        fresh_vectors,
    )
    .await?;
    tx.commit().await?;
    Ok(outcome)
}

async fn sync_locked(
    tx: &mut PgConnection,
    key: &WikiKey,
    version: &str,
    pages: &[PageState],
    complete: bool,
    vectors: Vectors<'_>,
    fresh_vectors: Option<&SectionVectors>,
) -> Result<SyncOutcome> {
    let indexed: bool = sqlx::query_scalar(
        "SELECT EXISTS (SELECT 1 FROM wikis WHERE project_id = $1 AND wiki_id = $2)",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_one(&mut *tx)
    .await?;
    if !indexed {
        return Ok(SyncOutcome::nothing(SyncState::NoIndex, String::new()));
    }
    let held: Option<String> = sqlx::query_scalar(
        "SELECT wiki_version_id FROM wiki_sections WHERE project_id = $1 AND wiki_id = $2 LIMIT 1",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_optional(&mut *tx)
    .await?;
    let version = storable(version);
    if let Some(held) = &held
        && *held != version
    {
        return Ok(SyncOutcome::nothing(SyncState::OtherVersion, held.clone()));
    }
    let recorded: HashMap<String, String> = sqlx::query_as::<_, (String, String)>(
        "SELECT page_key, fingerprint FROM wiki_section_pages \
         WHERE project_id = $1 AND wiki_id = $2 AND wiki_version_id = $3",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(&version)
    .fetch_all(&mut *tx)
    .await?
    .into_iter()
    .collect();

    let mut outcome = SyncOutcome::nothing(SyncState::Synced, version.clone());
    let mut drop_ids: Vec<String> = Vec::new();
    let mut written: Vec<String> = Vec::new();
    let mut seen: HashSet<&str> = HashSet::new();
    for page in pages {
        if !seen.insert(page.page_key.as_str()) {
            continue;
        }
        let fingerprint = storable(&page.fingerprint);
        let Some(markdown) = &page.markdown else {
            if recorded.get(&page.page_key) != Some(&fingerprint) {
                outcome.stale.push(page.page_key.clone());
            }
            continue;
        };
        let fresh = split_page(&page.page_key, markdown);
        let stored = page_sections(tx, key, &page.page_key).await?;
        if same_sections(&stored, &fresh, &version) {
            outcome.unchanged += 1;
        } else {
            if !stored.is_empty() {
                if let Vectors::Missing(why) = vectors {
                    return Err(StorageError::Vector(format!(
                        "the section vectors of {} cannot be dropped: {why}",
                        page.page_key
                    )));
                }
                drop_ids.extend(stored.iter().map(|s| s.section_id.clone()));
            }
            outcome.sections_removed += delete_page(tx, key, &page.page_key).await?;
            outcome.sections_written += insert_page(tx, key, &version, &fresh).await?;
            written.extend(fresh.iter().map(|s| storable(&s.id())));
            outcome.reindexed.push(page.page_key.clone());
        }
        record(tx, key, &version, &page.page_key, &fingerprint).await?;
    }
    if complete {
        if let Vectors::Missing(why) = vectors {
            tracing::warn!(wiki = key.wiki_id(), %why, "pages gone from the listing keep their sections: their vectors cannot be dropped");
        } else {
            let listed: Vec<&str> = seen.iter().copied().collect();
            let (gone, ids) = prune(tx, key, &listed).await?;
            outcome.sections_removed += u64::try_from(ids.len()).unwrap_or(u64::MAX);
            drop_ids.extend(ids);
            outcome.pages_removed = gone;
        }
    }
    vector_phase(
        tx,
        key,
        vectors,
        &drop_ids,
        &written,
        fresh_vectors,
        &mut outcome,
    )
    .await?;
    Ok(outcome)
}

/// The vector half of a sync, still inside the lock: the old vectors of the
/// replaced and removed sections are dropped, the new sections' written.
async fn vector_phase(
    tx: &mut PgConnection,
    key: &WikiKey,
    vectors: Vectors<'_>,
    drop_ids: &[String],
    written: &[String],
    fresh_vectors: Option<&SectionVectors>,
    outcome: &mut SyncOutcome,
) -> Result<()> {
    // A build of the wiki in progress stages vectors in its own generation;
    // a section id without a version folder is the same there, and a delete
    // by id would take the build's vector too. Its publish replaces every
    // section and vector shortly, so the vectors are left to it.
    let building: bool = sqlx::query_scalar(
        "SELECT EXISTS (SELECT 1 FROM deepwiki_build.builds WHERE project_id = $1 AND wiki_id = $2)",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_one(&mut *tx)
    .await?;
    let Vectors::Store(store) = vectors else {
        return Ok(());
    };
    if building {
        if !drop_ids.is_empty() || !written.is_empty() {
            tracing::warn!(
                wiki = key.wiki_id(),
                "a build of the wiki is in progress; the re-indexed sections' vectors are left to its publish"
            );
        }
        return Ok(());
    }
    if !drop_ids.is_empty() {
        match tokio::time::timeout(VECTOR_CALL_TIMEOUT, store.delete_sections(key, drop_ids)).await
        {
            Ok(Ok(())) => {}
            Ok(Err(error)) => return Err(StorageError::Vector(error.to_string())),
            Err(_) => {
                return Err(StorageError::Vector(format!(
                    "elitea-vector did not delete the old section vectors within {}s",
                    VECTOR_CALL_TIMEOUT.as_secs()
                )));
            }
        }
        outcome.vectors_dropped = u64::try_from(drop_ids.len()).unwrap_or(u64::MAX);
    }
    if let Some(fresh) = fresh_vectors {
        outcome.vectors_written = write_vectors(tx, store, key, fresh, written).await?;
    }
    Ok(())
}

/// Remove the sections and records of the pages `listed` does not name:
/// `(page keys removed, section ids removed)`.
async fn prune(
    tx: &mut PgConnection,
    key: &WikiKey,
    listed: &[&str],
) -> Result<(Vec<String>, Vec<String>)> {
    let removed: Vec<(String, String)> = sqlx::query_as(
        "DELETE FROM wiki_sections WHERE project_id = $1 AND wiki_id = $2 \
             AND NOT (page_key = ANY($3)) RETURNING page_key, section_id",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(listed)
    .fetch_all(&mut *tx)
    .await?;
    sqlx::query(
        "DELETE FROM wiki_section_pages WHERE project_id = $1 AND wiki_id = $2 \
             AND NOT (page_key = ANY($3))",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(listed)
    .execute(&mut *tx)
    .await?;
    let mut pages: Vec<String> = removed.iter().map(|(page, _)| page.clone()).collect();
    pages.sort();
    pages.dedup();
    Ok((pages, removed.into_iter().map(|(_, id)| id).collect()))
}

/// Write the vectors of the `written` sections that have one, under the
/// wiki's active generation when it is still the one they were made for.
/// A refusal of elitea-vector is logged and leaves them keyword-only.
async fn write_vectors(
    tx: &mut PgConnection,
    store: &DenseIndex,
    key: &WikiKey,
    fresh: &SectionVectors,
    written: &[String],
) -> Result<u64> {
    let points: Vec<(&str, &[f32])> = written
        .iter()
        .filter_map(|id| {
            fresh
                .vectors
                .get(id)
                .map(|vector| (id.as_str(), vector.as_slice()))
        })
        .collect();
    if points.is_empty() {
        return Ok(0);
    }
    let active = active_vectors(tx, key).await?;
    if active
        .as_ref()
        .is_none_or(|active| active.generation != fresh.generation || active.space != fresh.space)
    {
        tracing::warn!(
            wiki = key.wiki_id(),
            "the wiki's vectors moved to another generation; the re-indexed sections are searched by keyword"
        );
        return Ok(0);
    }
    match tokio::time::timeout(
        VECTOR_CALL_TIMEOUT,
        store.upsert_sections(key, &fresh.generation, &fresh.space, &points),
    )
    .await
    {
        Ok(Ok(count)) => Ok(count),
        Ok(Err(error)) => {
            tracing::warn!(wiki = key.wiki_id(), %error, "writing the re-indexed sections' vectors failed; they are searched by keyword");
            Ok(0)
        }
        Err(_) => {
            tracing::warn!(
                wiki = key.wiki_id(),
                "elitea-vector did not write the re-indexed sections' vectors in time; they are searched by keyword"
            );
            Ok(0)
        }
    }
}

/// Whether the stored sections of a page are `fresh`, as a sync would write
/// them.
fn same_sections(stored: &[SectionRecord], fresh: &[WikiSection], version: &str) -> bool {
    stored.len() == fresh.len()
        && stored.iter().zip(fresh).all(|(old, new)| {
            old.section_id == storable(&new.id())
                && old.wiki_version_id == version
                && old.page_title == storable(&new.page_title)
                && old.ordinal == new.ordinal
                && old.slug == storable(&new.slug)
                && old.heading == storable(&new.heading)
                && old.heading_path
                    == new
                        .heading_path
                        .iter()
                        .map(|h| storable(h))
                        .collect::<Vec<_>>()
                && old.level == new.level
                && old.markdown == storable(&new.markdown)
        })
}

async fn page_sections(
    tx: &mut PgConnection,
    key: &WikiKey,
    page_key: &str,
) -> Result<Vec<SectionRecord>> {
    let rows = sqlx::query(
        "SELECT section_id, wiki_version_id, page_key, page_title, ordinal, slug, heading, \
             heading_path, level, markdown FROM wiki_sections \
         WHERE project_id = $1 AND wiki_id = $2 AND page_key = $3 ORDER BY ordinal",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(page_key)
    .fetch_all(&mut *tx)
    .await?;
    rows.iter().map(SectionRecord::from_row).collect()
}

async fn delete_page(tx: &mut PgConnection, key: &WikiKey, page_key: &str) -> Result<u64> {
    Ok(sqlx::query(
        "DELETE FROM wiki_sections WHERE project_id = $1 AND wiki_id = $2 AND page_key = $3",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(page_key)
    .execute(&mut *tx)
    .await?
    .rows_affected())
}

/// The live rows of one page's sections, in one statement (as
/// [`crate::storage::sections`] stages a build's).
async fn insert_page(
    tx: &mut PgConnection,
    key: &WikiKey,
    version: &str,
    sections: &[WikiSection],
) -> Result<u64> {
    if sections.is_empty() {
        return Ok(0);
    }
    let text = |pick: fn(&WikiSection) -> &str| -> Vec<String> {
        sections.iter().map(|s| storable(pick(s))).collect()
    };
    let ids: Vec<String> = sections.iter().map(|s| storable(&s.id())).collect();
    let paths: Vec<String> = sections
        .iter()
        .map(|s| {
            let path: Vec<String> = s.heading_path.iter().map(|h| storable(h)).collect();
            Value::from(path).to_string()
        })
        .collect();
    let ordinals: Vec<i32> = sections.iter().map(|s| s.ordinal).collect();
    let levels: Vec<i16> = sections.iter().map(|s| s.level).collect();
    Ok(sqlx::query(
        "INSERT INTO wiki_sections (project_id, wiki_id, section_id, wiki_version_id, page_key, \
             page_title, ordinal, slug, heading, heading_path, level, markdown) \
         SELECT $1, $2, u.section_id, $3, u.page_key, u.page_title, u.ordinal, u.slug, \
             u.heading, ARRAY(SELECT jsonb_array_elements_text(u.path::jsonb)), u.level, \
             u.markdown \
         FROM UNNEST($4::text[], $5::text[], $6::text[], $7::int[], $8::text[], $9::text[], \
             $10::text[], $11::smallint[], $12::text[]) \
             AS u(section_id, page_key, page_title, ordinal, slug, heading, path, level, markdown)",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(version)
    .bind(&ids)
    .bind(text(|s| &s.page_key))
    .bind(text(|s| &s.page_title))
    .bind(&ordinals)
    .bind(text(|s| &s.slug))
    .bind(text(|s| &s.heading))
    .bind(&paths)
    .bind(&levels)
    .bind(text(|s| &s.markdown))
    .execute(&mut *tx)
    .await?
    .rows_affected())
}

async fn record(
    tx: &mut PgConnection,
    key: &WikiKey,
    version: &str,
    page_key: &str,
    fingerprint: &str,
) -> Result<()> {
    sqlx::query(
        "INSERT INTO wiki_section_pages (project_id, wiki_id, page_key, wiki_version_id, fingerprint) \
         VALUES ($1, $2, $3, $4, $5) \
         ON CONFLICT (project_id, wiki_id, page_key) DO UPDATE \
         SET wiki_version_id = EXCLUDED.wiki_version_id, fingerprint = EXCLUDED.fingerprint, \
             synced_at = now()",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(storable(page_key))
    .bind(version)
    .bind(fingerprint)
    .execute(&mut *tx)
    .await?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn record_of(section: &WikiSection, version: &str) -> SectionRecord {
        SectionRecord {
            section_id: section.id(),
            wiki_version_id: version.to_owned(),
            page_key: section.page_key.clone(),
            page_title: section.page_title.clone(),
            ordinal: section.ordinal,
            slug: section.slug.clone(),
            heading: section.heading.clone(),
            heading_path: section.heading_path.clone(),
            level: section.level,
            markdown: section.markdown.clone(),
        }
    }

    #[test]
    fn a_page_is_unchanged_only_when_every_section_is() {
        let page = "# Registry\n\nKeeps entries.\n\n## Usage\n\nCall it.\n";
        let fresh = split_page("w/versions/v1/wiki_pages/registry.md", page);
        let stored: Vec<SectionRecord> = fresh.iter().map(|s| record_of(s, "v1")).collect();
        assert!(same_sections(&stored, &fresh, "v1"));
        // Another version, an edited body, a section fewer: changed.
        assert!(!same_sections(&stored, &fresh, "v2"));
        let edited = split_page(
            "w/versions/v1/wiki_pages/registry.md",
            "# Registry\n\nKeeps entries.\n\n## Usage\n\nCall it twice.\n",
        );
        assert!(!same_sections(&stored, &edited, "v1"));
        assert!(!same_sections(&stored[..1], &fresh, "v1"));
        // A NUL the store drops is not a change.
        let with_nul = split_page(
            "w/versions/v1/wiki_pages/registry.md",
            "# Registry\n\nKeeps entries.\0\n\n## Usage\n\nCall it.\n",
        );
        assert!(same_sections(&stored, &with_nul, "v1"));
    }
}
