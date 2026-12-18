//! One page of a published wiki, regenerated (#3994 L7): what the live
//! index says about the wiki, the cluster columns the page generator reads,
//! and the replacement of the page's heading sections.
//!
//! The replacement runs as a publish does: in one transaction holding the
//! wiki's publish lock ([`PUBLISH_WIKI_LOCK`], the lock a generation's
//! publish and a deletion take), so it never interleaves with either. It
//! writes only the page's own sections, and only while the index still holds
//! the version the page belongs to: a generation that published a newer
//! version in the meantime wins, and the regenerated page is not indexed.
//!
//! No migration: the rows are migration 0011's `wiki_sections`.

use crate::storage::build::{
    PUBLISH_WIKI_LOCK, PublishSettings, apply_settings, publish_wiki_lock_object,
};
use crate::storage::{Result, StorageError, WikiKey};
use crate::wiki::sections::WikiSection;
use sqlx::Row;
use sqlx::postgres::PgPool;
use std::collections::HashMap;

/// What the live index records about a wiki.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct LiveWiki {
    pub wiki_version_id: Option<String>,
    pub commit_hash: Option<String>,
    pub embedding_model: Option<String>,
    pub embedding_dim: Option<i32>,
    /// The elitea-vector generation readers search (migration 0008).
    pub active_generation: Option<String>,
}

/// The wiki's live row, or `None` when the index does not hold it.
///
/// # Errors
///
/// [`StorageError::Database`].
pub async fn live_wiki(pool: &PgPool, key: &WikiKey) -> Result<Option<LiveWiki>> {
    let row = sqlx::query(
        "SELECT wiki_version_id, commit_hash, embedding_model, embedding_dim, active_generation \
         FROM wikis WHERE project_id = $1 AND wiki_id = $2",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_optional(pool)
    .await?;
    row.map(|row| {
        Ok(LiveWiki {
            wiki_version_id: row.try_get("wiki_version_id")?,
            commit_hash: row.try_get("commit_hash")?,
            embedding_model: row.try_get("embedding_model")?,
            embedding_dim: row.try_get("embedding_dim")?,
            active_generation: row.try_get("active_generation")?,
        })
    })
    .transpose()
}

/// The cluster columns of the wiki's live nodes, by node id: what the
/// generation's Phase 3 wrote, which a page's context expansion reads.
///
/// # Errors
///
/// [`StorageError::Database`].
pub async fn live_clusters(
    pool: &PgPool,
    key: &WikiKey,
) -> Result<HashMap<String, (Option<i64>, Option<i64>)>> {
    let rows = sqlx::query(
        "SELECT node_id, macro_cluster, micro_cluster FROM wiki_nodes \
         WHERE project_id = $1 AND wiki_id = $2 \
           AND (macro_cluster IS NOT NULL OR micro_cluster IS NOT NULL)",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_all(pool)
    .await?;
    let mut clusters = HashMap::with_capacity(rows.len());
    for row in rows {
        let section: Option<i32> = row.try_get("macro_cluster")?;
        let page: Option<i32> = row.try_get("micro_cluster")?;
        clusters.insert(
            row.try_get("node_id")?,
            (section.map(i64::from), page.map(i64::from)),
        );
    }
    Ok(clusters)
}

/// Where a regenerated page's section vectors go: the wiki's active
/// generation and the space its vectors were made in.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Replaced {
    /// The sections written.
    pub sections: u64,
    pub active_generation: Option<String>,
    pub embedding_model: Option<String>,
    pub embedding_dim: Option<i32>,
}

/// Text PostgreSQL can store: a NUL character (which a model can emit) is
/// dropped.
fn storable(text: &str) -> String {
    text.replace('\0', "")
}

/// Replace the live sections of `page_key` with `sections`, under the
/// wiki's publish lock, while the index holds `version`.
///
/// # Errors
///
/// [`StorageError::Publish`] when the index does not hold the wiki or holds
/// another version; [`StorageError::Database`].
pub async fn replace_page_sections(
    pool: &PgPool,
    key: &WikiKey,
    version: &str,
    page_key: &str,
    sections: &[WikiSection],
    settings: &PublishSettings,
) -> Result<Replaced> {
    let mut tx = pool.begin().await?;
    // The queue: wait for a publish or deletion of this wiki without a
    // timeout, then work under the publish's own limits.
    apply_settings(
        &mut tx,
        &[
            ("lock_timeout", "0".to_owned()),
            ("statement_timeout", "0".to_owned()),
        ],
    )
    .await?;
    sqlx::query("SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))")
        .bind(PUBLISH_WIKI_LOCK)
        .bind(publish_wiki_lock_object(key))
        .execute(&mut *tx)
        .await?;
    apply_settings(&mut tx, &settings.session_settings()).await?;
    let row = sqlx::query(
        "SELECT wiki_version_id, embedding_model, embedding_dim, active_generation \
         FROM wikis WHERE project_id = $1 AND wiki_id = $2",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .fetch_optional(&mut *tx)
    .await?
    .ok_or_else(|| {
        StorageError::Publish(format!(
            "wiki '{}' is not in the index; generate it first",
            key.wiki_id()
        ))
    })?;
    let indexed: Option<String> = row.try_get("wiki_version_id")?;
    if indexed.as_deref() != Some(version) {
        return Err(StorageError::Publish(format!(
            "the index holds version {} of wiki '{}', not {version}; the page was not indexed",
            indexed.as_deref().unwrap_or("(none)"),
            key.wiki_id()
        )));
    }
    sqlx::query(
        "DELETE FROM wiki_sections WHERE project_id = $1 AND wiki_id = $2 AND page_key = $3",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(page_key)
    .execute(&mut *tx)
    .await?;
    let text = |pick: fn(&WikiSection) -> &str| -> Vec<String> {
        sections.iter().map(|s| storable(pick(s))).collect()
    };
    let ids: Vec<String> = sections.iter().map(|s| storable(&s.id())).collect();
    let paths: Vec<String> = sections
        .iter()
        .map(|s| {
            let path: Vec<String> = s.heading_path.iter().map(|h| storable(h)).collect();
            serde_json::Value::from(path).to_string()
        })
        .collect();
    let ordinals: Vec<i32> = sections.iter().map(|s| s.ordinal).collect();
    let levels: Vec<i16> = sections.iter().map(|s| s.level).collect();
    let written = sqlx::query(
        "INSERT INTO wiki_sections (project_id, wiki_id, section_id, wiki_version_id, page_key, \
             page_title, ordinal, slug, heading, heading_path, level, markdown) \
         SELECT $1, $2, u.section_id, $3, u.page_key, u.page_title, u.ordinal, u.slug, u.heading, \
             ARRAY(SELECT jsonb_array_elements_text(u.path::jsonb)), u.level, u.markdown \
         FROM UNNEST($4::text[], $5::text[], $6::text[], $7::int[], $8::text[], $9::text[], \
             $10::text[], $11::smallint[], $12::text[]) \
             AS u(section_id, page_key, page_title, ordinal, slug, heading, path, level, markdown)",
    )
    .bind(key.project_id())
    .bind(key.wiki_id())
    .bind(storable(version))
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
    .rows_affected();
    let replaced = Replaced {
        sections: written,
        active_generation: row.try_get("active_generation")?,
        embedding_model: row.try_get("embedding_model")?,
        embedding_dim: row.try_get("embedding_dim")?,
    };
    tx.commit().await?;
    Ok(replaced)
}
