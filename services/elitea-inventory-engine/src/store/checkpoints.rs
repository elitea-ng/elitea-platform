//! Per-file extraction checkpoints (`migrations/0012_extraction_checkpoints.sql`,
//! #3907): what the model said about each file of a run, written as soon
//! as the file is done, so that the next run of the source after a stop,
//! a kill or a failure calls the model only for the files that were not.
//!
//! The rows are never read as graph: the run still commits its graph in
//! one transaction at the end ([`super::sources::complete`]), and that
//! commit deletes the source's rows ([`clear_source`]) but those of the
//! files it records as incomplete (#3925), which the next run reads again.
//! A run that never completes leaves them for the next run, up to
//! [`RETENTION`]. A deleted toolkit's tombstone (migration 0007) fences
//! every later write, so a run still in flight cannot write rows back.

use super::{GraphKey, Result};
use serde_json::Value;
use sqlx::Row;
use sqlx::postgres::{PgConnection, PgPool};
use sqlx::types::Json;
use std::collections::HashMap;
use std::time::Duration;

/// How long a checkpoint, and a `full_rebuild`'s start, stays usable.
///
/// A checkpoint is only worth keeping until the source is run again: a
/// resume normally follows a stop within hours, and a run that ran out of
/// budget waits for the budget to be raised. Fourteen days covers a weekend
/// and a budget raised the following week, and bounds what an abandoned
/// source keeps (its extracted entities as JSON). Older rows are deleted
/// when any run starts ([`begin`]); the file is then read again.
pub const RETENTION: Duration = Duration::from_hours(14 * 24);

/// Which checkpoints a run may read and write: its graph's, of its source,
/// for its extraction model and prompt version.
#[derive(Debug, Clone)]
pub struct Scope {
    pub key: GraphKey,
    pub source_name: String,
    /// The extraction model (its name): another model's answers are not
    /// this one's.
    pub model_key: String,
    /// `extract::PROMPT_VERSION`: answers to other prompts are not reused.
    pub prompt_version: String,
    /// A `full_rebuild` reads only what was written since its first
    /// attempt began; any other run reads every row of its scope.
    pub rebuild: bool,
}

/// What an earlier attempt kept of one file.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct Staged {
    /// The file's model extraction (entities and facts).
    pub extraction: Option<Value>,
    /// The SHA-256 of the relation prompt, and the model's answer to it.
    pub relations: Option<(String, Value)>,
}

/// Before a run reads its checkpoints: delete every row older than
/// [`RETENTION`] (in all graphs: the engine has no maintenance loop), and
/// for a `full_rebuild`, record when its first attempt began (kept until a
/// run of the source completes). Any other run ends the rebuild's attempts
/// (it deletes that record), so a later `full_rebuild` starts afresh and
/// never reads what this run writes.
///
/// # Errors
///
/// [`super::StoreError::Database`].
pub async fn begin(pool: &PgPool, scope: &Scope) -> Result<()> {
    let retention = RETENTION.as_secs_f64();
    sqlx::query(
        "DELETE FROM inventory_graph.extraction_checkpoints
          WHERE written_at < clock_timestamp() - make_interval(secs => $1)",
    )
    .bind(retention)
    .execute(pool)
    .await?;
    sqlx::query(
        "DELETE FROM inventory_graph.extraction_rebuilds
          WHERE started_at < clock_timestamp() - make_interval(secs => $1)",
    )
    .bind(retention)
    .execute(pool)
    .await?;
    let rebuild = if scope.rebuild {
        "INSERT INTO inventory_graph.extraction_rebuilds
             (project_id, application_id, source_name)
         VALUES ($1, $2, $3)
         ON CONFLICT (project_id, application_id, source_name) DO NOTHING"
    } else {
        "DELETE FROM inventory_graph.extraction_rebuilds
          WHERE project_id = $1 AND application_id = $2 AND source_name = $3"
    };
    sqlx::query(rebuild)
        .bind(scope.key.project_id.as_uuid())
        .bind(scope.key.application_id.as_uuid())
        .bind(&scope.source_name)
        .execute(pool)
        .await?;
    Ok(())
}

/// The checkpoints of `files` (`(document key, version)`) in `scope`, by
/// document key. A file without one is absent.
///
/// # Errors
///
/// [`super::StoreError::Database`].
pub async fn lookup(
    pool: &PgPool,
    scope: &Scope,
    files: &[(&str, &str)],
) -> Result<HashMap<String, Staged>> {
    if files.is_empty() {
        return Ok(HashMap::new());
    }
    let (keys, versions): (Vec<&str>, Vec<&str>) = files.iter().copied().unzip();
    // A rebuild's bound is its first attempt's start; with no recorded
    // start (`begin` writes one) the comparison is NULL and nothing is read.
    let rows = sqlx::query(
        "WITH f(k, v) AS (SELECT * FROM unnest($4::text[], $5::text[])),
              r AS (SELECT started_at FROM inventory_graph.extraction_rebuilds
                     WHERE project_id = $1 AND application_id = $2 AND source_name = $3)
         SELECT c.document_key,
                CASE WHEN NOT $8::boolean OR c.extraction_at >= (SELECT started_at FROM r)
                     THEN c.extraction END AS extraction,
                CASE WHEN NOT $8::boolean OR c.relations_at >= (SELECT started_at FROM r)
                     THEN c.relations_prompt END AS relations_prompt,
                CASE WHEN NOT $8::boolean OR c.relations_at >= (SELECT started_at FROM r)
                     THEN c.relations END AS relations
           FROM inventory_graph.extraction_checkpoints c
           JOIN f ON c.document_key = f.k AND c.version = f.v
          WHERE c.project_id = $1 AND c.application_id = $2 AND c.source_name = $3
            AND c.model_key = $6 AND c.prompt_version = $7",
    )
    .bind(scope.key.project_id.as_uuid())
    .bind(scope.key.application_id.as_uuid())
    .bind(&scope.source_name)
    .bind(&keys)
    .bind(&versions)
    .bind(&scope.model_key)
    .bind(&scope.prompt_version)
    .bind(scope.rebuild)
    .fetch_all(pool)
    .await?;
    let mut staged = HashMap::with_capacity(rows.len());
    for row in rows {
        let extraction: Option<Json<Value>> = row.try_get("extraction")?;
        let prompt: Option<String> = row.try_get("relations_prompt")?;
        let relations: Option<Json<Value>> = row.try_get("relations")?;
        let entry = Staged {
            extraction: extraction.map(|e| e.0),
            relations: prompt.zip(relations.map(|r| r.0)),
        };
        if entry != Staged::default() {
            staged.insert(row.try_get("document_key")?, entry);
        }
    }
    Ok(staged)
}

/// Keep the model extraction of one file (`document_key` at `version`).
/// The caller never keeps one whose extraction had failed chunks: that
/// file must be read again. Nothing is written once the toolkit is deleted
/// (its tombstone).
///
/// # Errors
///
/// [`super::StoreError::Database`].
pub async fn put_extraction(
    pool: &PgPool,
    scope: &Scope,
    document_key: &str,
    version: &str,
    extraction: &Value,
) -> Result<()> {
    sqlx::query(
        "INSERT INTO inventory_graph.extraction_checkpoints
             (project_id, application_id, source_name, document_key, version, model_key,
              prompt_version, extraction, extraction_at, written_at)
         SELECT $1, $2, $3, $4, $5, $6, $7, $8, clock_timestamp(), clock_timestamp()
          WHERE NOT EXISTS (SELECT 1 FROM inventory_graph.deleted_toolkits
                             WHERE project_id = $1 AND application_id = $2)
         ON CONFLICT (project_id, application_id, source_name, document_key, version,
                      model_key, prompt_version) DO UPDATE SET
             extraction = EXCLUDED.extraction,
             extraction_at = EXCLUDED.extraction_at,
             written_at = EXCLUDED.written_at",
    )
    .bind(scope.key.project_id.as_uuid())
    .bind(scope.key.application_id.as_uuid())
    .bind(&scope.source_name)
    .bind(document_key)
    .bind(version)
    .bind(&scope.model_key)
    .bind(&scope.prompt_version)
    .bind(Json(extraction))
    .execute(pool)
    .await?;
    Ok(())
}

/// Keep the model's answer to one file's relation prompt (`prompt` is the
/// prompt's SHA-256); nothing once the toolkit is deleted.
///
/// # Errors
///
/// [`super::StoreError::Database`].
pub async fn put_relations(
    pool: &PgPool,
    scope: &Scope,
    document_key: &str,
    version: &str,
    prompt: &str,
    answer: &Value,
) -> Result<()> {
    sqlx::query(
        "INSERT INTO inventory_graph.extraction_checkpoints
             (project_id, application_id, source_name, document_key, version, model_key,
              prompt_version, relations_prompt, relations, relations_at, written_at)
         SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, clock_timestamp(), clock_timestamp()
          WHERE NOT EXISTS (SELECT 1 FROM inventory_graph.deleted_toolkits
                             WHERE project_id = $1 AND application_id = $2)
         ON CONFLICT (project_id, application_id, source_name, document_key, version,
                      model_key, prompt_version) DO UPDATE SET
             relations_prompt = EXCLUDED.relations_prompt,
             relations = EXCLUDED.relations,
             relations_at = EXCLUDED.relations_at,
             written_at = EXCLUDED.written_at",
    )
    .bind(scope.key.project_id.as_uuid())
    .bind(scope.key.application_id.as_uuid())
    .bind(&scope.source_name)
    .bind(document_key)
    .bind(version)
    .bind(&scope.model_key)
    .bind(&scope.prompt_version)
    .bind(prompt)
    .bind(Json(answer))
    .execute(pool)
    .await?;
    Ok(())
}

/// Delete the checkpoints and the rebuild start of one source, on the
/// caller's connection: the commit of a completed run, and a source's
/// removal, call this inside their transaction. The checkpoints of the
/// document keys in `keep` stay: a completed run passes the files it
/// records as incomplete (#3925), which the next run reads again and whose
/// finished parts (an extraction kept before the relation step failed) it
/// reuses.
///
/// # Errors
///
/// [`super::StoreError::Database`].
pub async fn clear_source(
    connection: &mut PgConnection,
    key: GraphKey,
    source_name: &str,
    keep: &[&str],
) -> Result<()> {
    sqlx::query(
        "DELETE FROM inventory_graph.extraction_checkpoints
          WHERE project_id = $1 AND application_id = $2 AND source_name = $3
            AND document_key <> ALL($4::text[])",
    )
    .bind(key.project_id.as_uuid())
    .bind(key.application_id.as_uuid())
    .bind(source_name)
    .bind(keep)
    .execute(&mut *connection)
    .await?;
    sqlx::query(
        "DELETE FROM inventory_graph.extraction_rebuilds
          WHERE project_id = $1 AND application_id = $2 AND source_name = $3",
    )
    .bind(key.project_id.as_uuid())
    .bind(key.application_id.as_uuid())
    .bind(source_name)
    .execute(&mut *connection)
    .await?;
    Ok(())
}

/// Delete every checkpoint and rebuild start of a graph, on the caller's
/// connection (the graph's deletion).
///
/// # Errors
///
/// [`super::StoreError::Database`].
pub async fn clear_graph(connection: &mut PgConnection, key: GraphKey) -> Result<()> {
    for table in [
        "inventory_graph.extraction_checkpoints",
        "inventory_graph.extraction_rebuilds",
    ] {
        // `table` is one of the constant names above, never input.
        sqlx::query(sqlx::AssertSqlSafe(format!(
            "DELETE FROM {table} WHERE project_id = $1 AND application_id = $2"
        )))
        .bind(key.project_id.as_uuid())
        .bind(key.application_id.as_uuid())
        .execute(&mut *connection)
        .await?;
    }
    Ok(())
}
