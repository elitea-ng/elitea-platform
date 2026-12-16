//! Per-source ingestion state (`migrations/0002_sources.sql`): the status
//! `sources_status.json` held, the file hashes the checkpoint held, and the
//! lease that keeps two ingestions of one graph apart.

use super::vectors::EntityVectors;
use super::{GraphKey, Prepared, Result, StoreError, prepare, write_graph};
use crate::graph::Graph;
use elitea_content_source::Acl;
use serde_json::{Map, Value, json};
use sqlx::Row;
use sqlx::pool::PoolConnection;
use sqlx::postgres::{PgPool, Postgres};
use sqlx::types::Json;
use std::collections::BTreeMap;

/// The status, counts and commit of a run (the shared core's types,
/// ADR-0029 decision 7).
pub use elitea_inventory_core::store::{Completion, RunCounts, SourceStatus};

/// `start_ingestion`: the source is `in_progress` from now; its previous
/// counts stay until the run finishes.
///
/// # Errors
///
/// [`StoreError::Database`].
pub async fn start(pool: &PgPool, key: GraphKey, source: &SourceStatus) -> Result<()> {
    sqlx::query(
        "INSERT INTO inventory_graph.sources
             (project_id, application_id, toolkit_id, toolkit_name, toolkit_type, status,
              started_at, last_updated, documents_processed, error_message, progress_message, branch,
              progress, heartbeat_at)
         VALUES ($1, $2, $3, $4, $5, 'in_progress', clock_timestamp(), clock_timestamp(), 0, NULL,
                 'Starting ingestion...', $6, NULL, clock_timestamp())
         ON CONFLICT (project_id, application_id, toolkit_id) DO UPDATE SET
             toolkit_name = EXCLUDED.toolkit_name,
             toolkit_type = EXCLUDED.toolkit_type,
             status = 'in_progress',
             started_at = EXCLUDED.started_at,
             last_updated = EXCLUDED.last_updated,
             documents_processed = 0,
             error_message = NULL,
             progress_message = EXCLUDED.progress_message,
             branch = EXCLUDED.branch,
             progress = NULL,
             heartbeat_at = EXCLUDED.heartbeat_at",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .bind(&source.toolkit_id)
    .bind(&source.toolkit_name)
    .bind(&source.toolkit_type)
    .bind(&source.branch)
    .execute(pool)
    .await?;
    Ok(())
}

/// The live progress of a running source (#3924, migration 0011): its
/// progress line, its progress object and its heartbeat. Only a row that is
/// still `in_progress` is written, so a write that races the run's own
/// `complete` or `fail` cannot bring back the progress of a finished run.
/// `last_updated` is not touched: it says when the status last changed.
/// Returns whether a row was written.
///
/// # Errors
///
/// [`StoreError::Database`].
pub async fn progress(
    pool: &PgPool,
    key: GraphKey,
    toolkit_id: &str,
    message: &str,
    progress: &Value,
) -> Result<bool> {
    let written = sqlx::query(
        "UPDATE inventory_graph.sources
            SET progress_message = $4, progress = $5, heartbeat_at = clock_timestamp()
          WHERE project_id = $1 AND application_id = $2 AND toolkit_id = $3
            AND status = 'in_progress'",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .bind(toolkit_id)
    .bind(message)
    .bind(Json(progress))
    .execute(pool)
    .await?;
    Ok(written.rows_affected() > 0)
}

/// The invocation id of the `run_ingestion` that is running into the graph
/// `key`, from the host's invocation store (migration 0009, which the host
/// writes in this schema): the one a viewer that did not start the run
/// needs to stop it. `None` when none is in flight, or when the host keeps
/// its invocations in memory. One run holds a graph at a time (the lease),
/// so the newest unfinished one is it.
///
/// # Errors
///
/// [`StoreError::Database`].
pub async fn running_invocation(pool: &PgPool, key: GraphKey) -> Result<Option<String>> {
    Ok(sqlx::query_scalar(
        "SELECT invocation_id FROM inventory_graph.invocations
          WHERE tool_name = 'run_ingestion' AND finished_at IS NULL AND NOT stop_requested
            AND labels ->> 'project' = $1 AND labels ->> 'toolkit' = $2
          ORDER BY created_at DESC
          LIMIT 1",
    )
    .bind(key.project_id.to_string())
    .bind(key.application_id.to_string())
    .fetch_optional(pool)
    .await?)
}

/// `fail_ingestion`: the run ended in `error`, saying why.
///
/// # Errors
///
/// [`StoreError::Database`].
pub async fn fail(pool: &PgPool, key: GraphKey, toolkit_id: &str, error: &str) -> Result<()> {
    sqlx::query(
        "UPDATE inventory_graph.sources
            SET status = 'error', error_message = $4, progress_message = NULL, progress = NULL,
                last_updated = clock_timestamp()
          WHERE project_id = $1 AND application_id = $2 AND toolkit_id = $3",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .bind(toolkit_id)
    .bind(error)
    .execute(pool)
    .await?;
    Ok(())
}

/// What the store keeps of one document of a source (the shared core's
/// type, ADR-0029 decision 7).
pub use elitea_inventory_core::store::DocumentState;

/// The version of every document the source's last completed run read,
/// by key.
///
/// # Errors
///
/// [`StoreError::Database`].
pub async fn document_versions(
    pool: &PgPool,
    key: GraphKey,
    source_name: &str,
) -> Result<BTreeMap<String, String>> {
    let rows = sqlx::query(
        "SELECT document_key, version FROM inventory_graph.documents
          WHERE project_id = $1 AND application_id = $2 AND source_name = $3",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .bind(source_name)
    .fetch_all(pool)
    .await?;
    rows.into_iter()
        .map(|row| Ok((row.try_get("document_key")?, row.try_get("version")?)))
        .collect()
}

/// Every restricted document of a graph: `(source name, key, acl)`. A read
/// filters what a caller sees by these; a graph with none needs no filter.
///
/// # Errors
///
/// [`StoreError::Database`].
pub async fn restricted_documents(
    pool: &PgPool,
    key: GraphKey,
) -> Result<Vec<(String, String, Acl)>> {
    let rows = sqlx::query(
        "SELECT source_name, document_key, acl FROM inventory_graph.documents
          WHERE project_id = $1 AND application_id = $2 AND acl ->> 'scope' = 'restricted'",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .fetch_all(pool)
    .await?;
    rows.into_iter()
        .map(|row| {
            let acl: Json<Acl> = row.try_get("acl")?;
            Ok((
                row.try_get("source_name")?,
                row.try_get("document_key")?,
                acl.0,
            ))
        })
        .collect()
}

/// Commit a completed run in ONE transaction: the graph, the source's file
/// hashes, and its `completed` status. A run that fails before this leaves
/// the previous graph and hashes in place, so the next run re-reads exactly
/// what this one did not commit. Returns the graph's revision.
///
/// # Errors
///
/// See [`super::save`].
pub async fn complete(
    pool: &PgPool,
    key: GraphKey,
    graph: &Graph,
    completion: &Completion<'_>,
) -> Result<i64> {
    commit_run(pool, key, graph, completion, None).await
}

/// [`complete`], publishing the graph's entity vectors through `vectors`
/// (`super::vectors::stage`, before the transaction).
///
/// # Errors
///
/// See [`super::save_with`].
pub async fn complete_with(
    pool: &PgPool,
    key: GraphKey,
    graph: &Graph,
    completion: &Completion<'_>,
    vectors: Option<&EntityVectors>,
) -> Result<i64> {
    commit_run(pool, key, graph, completion, vectors).await
}

async fn commit_run(
    pool: &PgPool,
    key: GraphKey,
    graph: &Graph,
    completion: &Completion<'_>,
    vectors: Option<&EntityVectors>,
) -> Result<i64> {
    let prepared = prepare(pool, key, graph, vectors).await?;
    let written = commit_prepared(pool, key, graph, completion, &prepared).await;
    prepared.settle(pool, key, vectors, written.is_ok()).await;
    written
}

async fn commit_prepared(
    pool: &PgPool,
    key: GraphKey,
    graph: &Graph,
    completion: &Completion<'_>,
    prepared: &Prepared,
) -> Result<i64> {
    let mut transaction = pool.begin().await?;
    let revision = write_graph(&mut transaction, key, graph, prepared).await?;
    sqlx::query(
        "DELETE FROM inventory_graph.documents
          WHERE project_id = $1 AND application_id = $2 AND source_name = $3",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .bind(completion.source_name)
    .execute(&mut *transaction)
    .await?;
    let mut keys = Vec::with_capacity(completion.documents.len());
    let mut versions = Vec::with_capacity(completion.documents.len());
    let mut mimes = Vec::with_capacity(completion.documents.len());
    let mut acls = Vec::with_capacity(completion.documents.len());
    for (document, state) in completion.documents {
        keys.push(document.as_str());
        versions.push(state.version.as_str());
        mimes.push(state.mime.as_str());
        acls.push(Json(&state.acl));
    }
    sqlx::query(
        "INSERT INTO inventory_graph.documents
             (project_id, application_id, source_name, document_key, version, mime, acl)
         SELECT $1, $2, $3, k, v, m, a
           FROM unnest($4::text[], $5::text[], $6::text[], $7::jsonb[]) AS d(k, v, m, a)",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .bind(completion.source_name)
    .bind(&keys)
    .bind(&versions)
    .bind(&mimes)
    .bind(&acls)
    .execute(&mut *transaction)
    .await?;
    sqlx::query(
        "UPDATE inventory_graph.sources
            SET status = 'completed', entities_count = $4, relations_count = $5,
                documents_processed = $6, error_message = NULL, progress_message = NULL,
                progress = NULL, commit_sha = $7, last_updated = clock_timestamp()
          WHERE project_id = $1 AND application_id = $2 AND toolkit_id = $3",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .bind(completion.toolkit_id)
    .bind(completion.counts.entities)
    .bind(completion.counts.relations)
    .bind(completion.counts.documents)
    .bind(completion.commit_sha)
    .execute(&mut *transaction)
    .await?;
    transaction.commit().await?;
    Ok(revision)
}

/// Commit a source's removal in ONE transaction: the graph without it, and
/// its status row and file hashes gone. Returns the graph's revision.
///
/// # Errors
///
/// See [`super::save`].
pub async fn remove(
    pool: &PgPool,
    key: GraphKey,
    graph: &Graph,
    toolkit_id: &str,
    source_name: &str,
) -> Result<i64> {
    remove_with(pool, key, graph, toolkit_id, source_name, None).await
}

/// [`remove`], publishing the graph's entity vectors through `vectors`.
///
/// # Errors
///
/// See [`super::save_with`].
pub async fn remove_with(
    pool: &PgPool,
    key: GraphKey,
    graph: &Graph,
    toolkit_id: &str,
    source_name: &str,
    vectors: Option<&EntityVectors>,
) -> Result<i64> {
    let prepared = prepare(pool, key, graph, vectors).await?;
    let written = remove_prepared(pool, key, graph, toolkit_id, source_name, &prepared).await;
    prepared.settle(pool, key, vectors, written.is_ok()).await;
    written
}

async fn remove_prepared(
    pool: &PgPool,
    key: GraphKey,
    graph: &Graph,
    toolkit_id: &str,
    source_name: &str,
    prepared: &Prepared,
) -> Result<i64> {
    let mut transaction = pool.begin().await?;
    let revision = write_graph(&mut transaction, key, graph, prepared).await?;
    sqlx::query(
        "DELETE FROM inventory_graph.documents
          WHERE project_id = $1 AND application_id = $2 AND source_name = $3",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .bind(source_name)
    .execute(&mut *transaction)
    .await?;
    sqlx::query(
        "DELETE FROM inventory_graph.sources
          WHERE project_id = $1 AND application_id = $2 AND toolkit_id = $3",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .bind(toolkit_id)
    .execute(&mut *transaction)
    .await?;
    transaction.commit().await?;
    Ok(revision)
}

/// The `sources_status.json` document of a graph:
/// `{sources: {toolkit_id: {...}}, last_modified}`, timestamps ISO 8601.
///
/// # Errors
///
/// [`StoreError::Database`].
pub async fn status_document(pool: &PgPool, key: GraphKey) -> Result<Value> {
    let rows = sqlx::query(
        "SELECT toolkit_id, toolkit_name, toolkit_type, status,
                to_char(started_at AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US') AS started_at,
                to_char(last_updated AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US') AS last_updated,
                entities_count, relations_count, documents_processed,
                error_message, progress_message, branch, progress,
                to_char(heartbeat_at AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US') AS heartbeat_at
           FROM inventory_graph.sources
          WHERE project_id = $1 AND application_id = $2
          ORDER BY toolkit_id",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .fetch_all(pool)
    .await?;
    let mut sources = Map::new();
    let mut last_modified: Option<String> = None;
    for row in rows {
        let toolkit_id: String = row.try_get("toolkit_id")?;
        let updated: String = row.try_get("last_updated")?;
        if last_modified.as_ref().is_none_or(|known| *known < updated) {
            last_modified = Some(updated.clone());
        }
        sources.insert(
            toolkit_id.clone(),
            json!({
                "toolkit_id": toolkit_id,
                "toolkit_name": row.try_get::<String, _>("toolkit_name")?,
                "toolkit_type": row.try_get::<String, _>("toolkit_type")?,
                "status": row.try_get::<String, _>("status")?,
                "started_at": row.try_get::<Option<String>, _>("started_at")?,
                "last_updated": updated,
                "entities_count": row.try_get::<i64, _>("entities_count")?,
                "relations_count": row.try_get::<i64, _>("relations_count")?,
                "documents_processed": row.try_get::<i64, _>("documents_processed")?,
                "error_message": row.try_get::<Option<String>, _>("error_message")?,
                "progress_message": row.try_get::<Option<String>, _>("progress_message")?,
                "branch": row.try_get::<Option<String>, _>("branch")?,
                "progress": row.try_get::<Option<Json<Value>>, _>("progress")?.map(|p| p.0),
                "heartbeat_at": row.try_get::<Option<String>, _>("heartbeat_at")?,
            }),
        );
    }
    Ok(json!({"sources": sources, "last_modified": last_modified}))
}

/// The right to ingest into one graph: a session advisory lock held on its
/// own connection for the whole run. Two runs on one toolkit would each
/// replace the graph with their own copy, the later erasing the earlier.
///
/// Dropping the lease closes its connection, which releases the lock even
/// when the run ends by a panic or a cancelled task.
#[derive(Debug)]
pub struct Lease {
    connection: Option<PoolConnection<Postgres>>,
}

impl Drop for Lease {
    fn drop(&mut self) {
        if let Some(connection) = self.connection.take() {
            // Detached, the connection is closed rather than returned to
            // the pool, where it would keep the lock.
            drop(connection.detach());
        }
    }
}

impl Lease {
    /// Releases the lease now: unlocks on its own connection, then closes
    /// it. Dropping also releases, but only once the server notices the
    /// closed connection, so a caller that acts on the release right away
    /// (a test, or a delete that follows a run) uses this.
    ///
    /// # Errors
    ///
    /// [`StoreError::Database`] when the
    /// unlock fails; the connection is closed either way.
    pub async fn release(mut self) -> Result<()> {
        let Some(mut connection) = self.connection.take() else {
            return Ok(());
        };
        let unlocked = sqlx::query("SELECT pg_advisory_unlock_all()")
            .execute(&mut *connection)
            .await;
        drop(connection.detach());
        unlocked?;
        Ok(())
    }
}

/// Take the ingestion lease of `key`, or `None` when another run holds it.
///
/// The lease is also the **deletion fence** (migration 0007): once held,
/// the toolkit's tombstone is looked for on the same connection, and a
/// deleted toolkit is refused with [`StoreError::Deleted`] before the
/// caller writes anything. The order is safe because a deletion writes the
/// tombstone while IT holds this lease ([`super::delete::delete_graph`]): a
/// writer that took the lease first keeps the deletion out (busy) until it
/// is done, and one that takes it afterwards sees the committed tombstone.
/// So a run registered as the deletion began, or on another replica, can
/// never create the deleted graph again.
///
/// # Errors
///
/// [`StoreError::Deleted`] for a deleted toolkit;
/// [`StoreError::Database`].
pub async fn lease(pool: &PgPool, key: GraphKey) -> Result<Option<Lease>> {
    let Some(mut connection) = take_lock(pool, key).await? else {
        return Ok(None);
    };
    let deleted_at: Option<String> = sqlx::query_scalar(
        "SELECT deleted_at::text FROM inventory_graph.deleted_toolkits
          WHERE project_id = $1 AND application_id = $2",
    )
    .bind(key.project_id)
    .bind(key.application_id)
    .fetch_optional(&mut *connection)
    .await?;
    if let Some(deleted_at) = deleted_at {
        // Closed, not returned to the pool: the lock goes with the connection.
        drop(connection.detach());
        return Err(StoreError::Deleted(format!(
            "Inventory toolkit {} of project {} was deleted (at {deleted_at}); its graph cannot be written again",
            key.application_id, key.project_id
        )));
    }
    Ok(Some(Lease {
        connection: Some(connection),
    }))
}

/// [`lease`] without the deletion fence: what a deletion itself takes, so
/// that deleting a deleted toolkit again stays an idempotent success.
///
/// # Errors
///
/// [`StoreError::Database`].
pub(super) async fn lease_unfenced(pool: &PgPool, key: GraphKey) -> Result<Option<Lease>> {
    Ok(take_lock(pool, key).await?.map(|connection| Lease {
        connection: Some(connection),
    }))
}

/// The connection that holds the ingestion lock of `key`, or `None` when
/// another holder has it.
async fn take_lock(pool: &PgPool, key: GraphKey) -> Result<Option<PoolConnection<Postgres>>> {
    let mut connection = pool.acquire().await?;
    let taken: bool = sqlx::query_scalar(
        "SELECT pg_try_advisory_lock(hashtext('elitea_inventory.ingest'), hashtext($1 || '/' || $2))",
    )
    .bind(key.project_id.to_string())
    .bind(key.application_id.to_string())
    .fetch_one(&mut *connection)
    .await?;
    if taken {
        Ok(Some(connection))
    } else {
        Ok(None)
    }
}
