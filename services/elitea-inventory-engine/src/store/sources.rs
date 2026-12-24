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
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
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
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
    .bind(toolkit_id)
    .bind(message)
    .bind(Json(progress))
    .execute(pool)
    .await?;
    Ok(written.rows_affected() > 0)
}

/// The `run_ingestion` invocation running into one graph (#3924).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RunningInvocation {
    pub invocation_id: String,
    /// A stop was asked for and the run has not ended yet: a viewer shows
    /// it as stopping rather than offering Stop again.
    pub stop_requested: bool,
}

/// The `run_ingestion` that is running into the graph `key`, from the
/// host's invocation store (migration 0009, which the host writes in this
/// schema): the one a viewer that did not start the run needs to stop it.
/// `None` when none is in flight, or when the host keeps its invocations in
/// memory. One run holds a graph at a time (the lease), so the newest
/// unfinished one is it, preferring one that was not asked to stop.
///
/// # Errors
///
/// [`StoreError::Database`].
pub async fn running_invocation(pool: &PgPool, key: GraphKey) -> Result<Option<RunningInvocation>> {
    let row: Option<(String, bool)> = sqlx::query_as(
        "SELECT invocation_id, stop_requested FROM inventory_graph.invocations
          WHERE tool_name = 'run_ingestion' AND finished_at IS NULL
            AND labels ->> 'project' = $1 AND labels ->> 'toolkit' = $2
          ORDER BY stop_requested, created_at DESC
          LIMIT 1",
    )
    .bind(key.project_id.as_i64().to_string())
    .bind(key.application_id.as_i64().to_string())
    .fetch_optional(pool)
    .await?;
    Ok(
        row.map(|(invocation_id, stop_requested)| RunningInvocation {
            invocation_id,
            stop_requested,
        }),
    )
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
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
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
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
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
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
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
    commit_run(pool, key, graph, completion, None, None).await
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
    commit_run(pool, key, graph, completion, vectors, None).await
}

/// [`complete_with`], with `warning` as the `completed` row's
/// `error_message`, in the same transaction: the run completed, but not
/// everything was read (#3925, files the model read only in part).
///
/// # Errors
///
/// See [`super::save_with`].
pub async fn complete_warned(
    pool: &PgPool,
    key: GraphKey,
    graph: &Graph,
    completion: &Completion<'_>,
    vectors: Option<&EntityVectors>,
    warning: &str,
) -> Result<i64> {
    commit_run(pool, key, graph, completion, vectors, Some(warning)).await
}

async fn commit_run(
    pool: &PgPool,
    key: GraphKey,
    graph: &Graph,
    completion: &Completion<'_>,
    vectors: Option<&EntityVectors>,
    warning: Option<&str>,
) -> Result<i64> {
    let prepared = prepare(pool, key, graph, vectors).await?;
    let written = commit_prepared(pool, key, graph, completion, warning, &prepared).await;
    prepared.settle(pool, key, vectors, written.is_ok()).await;
    written
}

async fn commit_prepared(
    pool: &PgPool,
    key: GraphKey,
    graph: &Graph,
    completion: &Completion<'_>,
    warning: Option<&str>,
    prepared: &Prepared,
) -> Result<i64> {
    let mut transaction = pool.begin().await?;
    let revision = write_graph(&mut transaction, key, graph, prepared).await?;
    sqlx::query(
        "DELETE FROM inventory_graph.documents
          WHERE project_id = $1 AND application_id = $2 AND source_name = $3",
    )
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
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
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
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
                documents_processed = $6, error_message = $8, progress_message = NULL,
                progress = NULL, commit_sha = $7, indexed_at = clock_timestamp(),
                indexed_branch = branch, last_updated = clock_timestamp()
          WHERE project_id = $1 AND application_id = $2 AND toolkit_id = $3",
    )
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
    .bind(completion.toolkit_id)
    .bind(completion.counts.entities)
    .bind(completion.counts.relations)
    .bind(completion.counts.documents)
    .bind(completion.commit_sha)
    .bind(warning)
    .execute(&mut *transaction)
    .await?;
    // The run is in the graph now: its extraction checkpoints are spent,
    // but those of the files it records as incomplete (#3925): the next
    // run reads them again, and reuses what was finished of them.
    let incomplete: Vec<&str> = completion
        .documents
        .iter()
        .filter(|(_, state)| state.version == elitea_inventory_core::ingest::INCOMPLETE_VERSION)
        .map(|(document, _)| document.as_str())
        .collect();
    super::checkpoints::clear_source(&mut transaction, key, completion.source_name, &incomplete)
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
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
    .bind(source_name)
    .execute(&mut *transaction)
    .await?;
    sqlx::query(
        "DELETE FROM inventory_graph.sources
          WHERE project_id = $1 AND application_id = $2 AND toolkit_id = $3",
    )
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
    .bind(toolkit_id)
    .execute(&mut *transaction)
    .await?;
    super::checkpoints::clear_source(&mut transaction, key, source_name, &[]).await?;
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
                error_message, progress_message, branch, progress, commit_sha, indexed_branch,
                to_char(indexed_at AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US') AS indexed_at,
                to_char(heartbeat_at AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US') AS heartbeat_at
           FROM inventory_graph.sources
          WHERE project_id = $1 AND application_id = $2
          ORDER BY toolkit_id",
    )
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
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
                "commit_sha": row.try_get::<Option<String>, _>("commit_sha")?,
                "indexed_at": row.try_get::<Option<String>, _>("indexed_at")?,
                "indexed_branch": row.try_get::<Option<String>, _>("indexed_branch")?,
                "progress": row.try_get::<Option<Json<Value>>, _>("progress")?.map(|p| p.0),
                "heartbeat_at": row.try_get::<Option<String>, _>("heartbeat_at")?,
            }),
        );
    }
    Ok(json!({"sources": sources, "last_modified": last_modified}))
}

/// [`status_document`] as the status tools answer it (#3921): a source left
/// `in_progress` counts as running only while some session holds the
/// graph's ingestion lease. A run takes the lease BEFORE it marks its source
/// (`ingest::run_in`), and a process that dies mid-run loses its lease with
/// its connection but never writes its `error`, so an `in_progress` row with
/// the lease free is a run that was interrupted: it is answered as `error`,
/// saying so. Nothing is written; the next run overwrites the row.
///
/// The lease is per graph, so at most one run is live: while it is held,
/// only the newest `in_progress` row (by `started_at`) is running, and an
/// older one is a run interrupted earlier.
///
/// The lease is looked at, never taken, so a run starting now is not
/// refused. After a free lease was seen the rows are read again and the
/// lease looked at once more. A row is called interrupted only when the
/// lease is still free and it is the same run in both reads (same
/// `started_at`): a run that ended in between answers its own end, and a run
/// that took the lease in between answers as running (its row may still be
/// the old one until `start` writes it: running is the safe answer).
///
/// # Errors
///
/// [`StoreError::Database`].
pub async fn live_status_document(pool: &PgPool, key: GraphKey) -> Result<Value> {
    let mut first = status_document(pool, key).await?;
    let seen = running(&first);
    if seen.is_empty() {
        return Ok(first);
    }
    if lease_held(pool, key).await? {
        mark_older_runs(&mut first);
        return Ok(first);
    }
    let mut second = status_document(pool, key).await?;
    if lease_held(pool, key).await? {
        mark_older_runs(&mut second);
        return Ok(second);
    }
    for (toolkit_id, started_at) in running(&second) {
        if seen.contains(&(toolkit_id.clone(), started_at.clone())) {
            mark_interrupted(&mut second, &toolkit_id, &started_at);
        }
    }
    Ok(second)
}

/// The `in_progress` rows of a status document: `(toolkit_id, started_at)`.
fn running(document: &Value) -> Vec<(String, Value)> {
    document["sources"]
        .as_object()
        .into_iter()
        .flatten()
        .filter(|(_, row)| row["status"] == json!("in_progress"))
        .map(|(id, row)| (id.clone(), row["started_at"].clone()))
        .collect()
}

/// With the lease held, every `in_progress` row but the newest is interrupted.
fn mark_older_runs(document: &mut Value) {
    let rows = running(document);
    // ISO 8601 text of one format: its order is the time order.
    let newest = rows
        .iter()
        .max_by(|a, b| a.1.as_str().unwrap_or("").cmp(b.1.as_str().unwrap_or("")))
        .map(|(id, _)| id.clone());
    for (toolkit_id, started_at) in rows {
        if Some(&toolkit_id) != newest.as_ref() {
            mark_interrupted(document, &toolkit_id, &started_at);
        }
    }
}

/// Answer `toolkit_id`'s row as the interrupted run it is. Its live
/// progress (#3924) is a dead run's, so it is not answered as progress; the
/// message says where the run was when it was last heard from.
fn mark_interrupted(document: &mut Value, toolkit_id: &str, started_at: &Value) {
    if let Some(row) = document["sources"][toolkit_id].as_object_mut() {
        let message = interrupted(
            started_at,
            row.get("progress_message").unwrap_or(&Value::Null),
            row.get("heartbeat_at").unwrap_or(&Value::Null),
        );
        row.insert("status".to_owned(), json!("error"));
        row.insert("error_message".to_owned(), json!(message));
        row.insert("progress_message".to_owned(), Value::Null);
        row.insert("progress".to_owned(), Value::Null);
    }
}

/// What an interrupted run's source says: when it started and, from its
/// last progress write, the step it was in and when.
fn interrupted(started_at: &Value, last_step: &Value, heartbeat_at: &Value) -> String {
    let since = started_at
        .as_str()
        .map(|at| format!(" (started {at} UTC)"))
        .unwrap_or_default();
    let step = last_step
        .as_str()
        .map(|step| step.trim_end_matches('.').trim())
        .filter(|step| !step.is_empty());
    let last_seen = match (step, heartbeat_at.as_str()) {
        (Some(step), Some(at)) => format!(" It was last heard from at {at} UTC ({step})."),
        (Some(step), None) => format!(" Its last step: {step}."),
        (None, Some(at)) => format!(" It was last heard from at {at} UTC."),
        (None, None) => String::new(),
    };
    format!(
        "Interrupted: the ingestion run{since} stopped before it finished, \
         most likely because the Inventory engine was restarted.{last_seen} Nothing it read was \
         committed; run ingestion again."
    )
}

/// Whether some session holds the ingestion lease of `key` now. Read from
/// `pg_locks` (the lock `take_lock` takes: two int4 keys, shown as
/// `classid`/`objid` with `objsubid` 2), so the lease is never taken and a
/// run starting at the same moment is never refused.
///
/// # Errors
///
/// [`StoreError::Database`].
pub async fn lease_held(pool: &PgPool, key: GraphKey) -> Result<bool> {
    Ok(sqlx::query_scalar(
        "SELECT EXISTS (
             SELECT 1 FROM pg_locks
              WHERE locktype = 'advisory' AND granted AND objsubid = 2
                AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
                AND classid::int8 = (hashtext('elitea_inventory.ingest')::int8 & 4294967295)
                AND objid::int8 = (hashtext($1 || '/' || $2)::int8 & 4294967295))",
    )
    .bind(key.project_id.as_i64().to_string())
    .bind(key.application_id.as_i64().to_string())
    .fetch_one(pool)
    .await?)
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
    .bind(key.project_id.as_i64())
    .bind(key.application_id.as_i64())
    .fetch_optional(&mut *connection)
    .await?;
    if let Some(deleted_at) = deleted_at {
        // Closed, not returned to the pool: the lock goes with the connection.
        drop(connection.detach());
        return Err(StoreError::Deleted(format!(
            "Inventory toolkit {} of project {} was deleted (at {deleted_at}); its graph cannot be written again",
            key.application_id.as_i64(),
            key.project_id.as_i64()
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
    .bind(key.project_id.as_i64().to_string())
    .bind(key.application_id.as_i64().to_string())
    .fetch_one(&mut *connection)
    .await?;
    if taken {
        Ok(Some(connection))
    } else {
        Ok(None)
    }
}
