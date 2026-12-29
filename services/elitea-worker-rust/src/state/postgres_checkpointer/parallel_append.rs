//! Atomic expected-parent append in the existing checkpoint transaction.
//!
//! Rows are immutable per `checkpoint_id` (the exact-existing check refuses any
//! different payload under the same id), so the latest row's identity proves its
//! content. The append compares identity under the writer lock and never
//! re-reads or re-serializes the parent.

use std::collections::HashMap;

use adk_rust::graph::{Checkpoint, GraphError};
use async_trait::async_trait;
use serde_json::Value;
use sqlx::{Postgres, Row, Transaction};

use super::{
    CHECKPOINT_FAMILY, CheckpointAppendCondition, JournalRootFence, LatestIdentity,
    MAX_IDENTITY_BYTES, MAX_NODE_OR_KEY_BYTES, MAX_THREAD_BYTES, PostgresCheckpointError,
    PostgresCheckpointer, SettledOccurrenceThreads, WriterLock, begin_transaction,
    bounded_identity, note_payload_bytes, note_round_trip, storage_error,
    validate_budget_origin_execution_id, validate_json_values,
};
use crate::agents::graph::OCCURRENCE_KEY;
use crate::agents::graph::fanout_budget::{MAX_CHILD_THREADS, MAX_FANOUT_CHILDREN};
use crate::agents::graph::{ParallelCheckpointAppender, ParentHead, ParentSaveProbe};
use serde::Deserialize;

#[derive(Deserialize)]
struct OccurrenceSettleOrigin {
    execution_id: String,
    generation: u64,
}

#[derive(Deserialize)]
struct OccurrenceSettleMeta {
    origin: OccurrenceSettleOrigin,
    child_threads: Vec<String>,
}

#[async_trait]
impl ParallelCheckpointAppender for PostgresCheckpointer {
    async fn append_after(
        &self,
        expected_latest: Option<&Checkpoint>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        if let Some(expected) = expected_latest {
            self.scope.require_thread(&expected.thread_id)?;
        }
        let expected = expected_latest.map(|expected| expected.checkpoint_id.clone());
        let candidate = candidate.clone();
        self.persist("parallel_append", |writer| async move {
            let condition =
                CheckpointAppendCondition::Latest(expected.as_ref().map(|checkpoint_id| {
                    LatestIdentity {
                        checkpoint_id,
                        save_ordinal: None,
                    }
                }));
            writer.save_checkpoint_inner(&candidate, condition).await
        })
        .await
    }

    async fn probe_parent(
        &self,
        thread_id: &str,
        candidate_id: &str,
    ) -> Result<ParentSaveProbe, GraphError> {
        self.scope.require_thread(thread_id)?;
        let candidate_id = candidate_id.to_owned();
        self.persist("parent_probe", |writer| async move {
            writer.probe_parent_inner(&candidate_id).await
        })
        .await
    }

    async fn append_after_head(
        &self,
        expected: Option<&ParentHead>,
        candidate: &Checkpoint,
    ) -> Result<String, GraphError> {
        if let Some(expected) = expected {
            self.scope.require_thread(&expected.thread_id)?;
        }
        let expected =
            expected.map(|expected| (expected.checkpoint_id.clone(), expected.save_ordinal));
        let candidate = candidate.clone();
        self.persist("parallel_append", |writer| async move {
            let condition = CheckpointAppendCondition::Latest(expected.as_ref().map(
                |(checkpoint_id, save_ordinal)| LatestIdentity {
                    checkpoint_id,
                    save_ordinal: *save_ordinal,
                },
            ));
            writer.save_checkpoint_inner(&candidate, condition).await
        })
        .await
    }

    async fn settle_stopped_occurrence(
        &self,
        parent_thread_id: &str,
        origin: &crate::agents::graph::ParallelChildOrigin,
        child_threads: &[String],
    ) -> Result<(), GraphError> {
        self.scope.require_thread(parent_thread_id)?;
        let origin_execution_id = self.effective_budget_origin(origin)?.to_owned();
        if child_threads.is_empty() {
            return Ok(());
        }
        if child_threads.len() > MAX_CHILD_THREADS {
            return Err(PostgresCheckpointError::ResourceExhausted(
                "the stopped fan-out settlement exceeds the child thread limit",
            )
            .into());
        }
        for thread in child_threads {
            if thread.is_empty()
                || thread.len() > MAX_THREAD_BYTES
                || thread.chars().any(char::is_control)
                || thread == &self.run_root_thread_id
                || thread == &self.scope.authority.thread_id
            {
                return Err(PostgresCheckpointError::InvalidScope(
                    "a stopped fan-out settlement thread is invalid",
                )
                .into());
            }
        }
        let settled = SettledOccurrenceThreads {
            origin_execution_id,
            child_threads: child_threads.to_vec(),
        };
        self.persist("parallel_settle_stopped", |writer| async move {
            writer
                .state_writer_lease
                .ensure_current()
                .map_err(|_| PostgresCheckpointError::WriterNotCurrent)?;
            let mut transaction = begin_transaction(&writer.pool).await?;
            // Strict lock order: Level 0 (run root FOR SHARE) -> Level 1 (parent
            // FOR UPDATE) -> Level 2 (child rows ORDER BY thread_id FOR UPDATE).
            if writer.scope.authority.thread_id != writer.run_root_thread_id {
                PostgresCheckpointer::verify_root_fence(
                    &mut transaction,
                    &writer.scope.authority,
                    &JournalRootFence::CheckpointRoot(writer.run_root_thread_id.clone()),
                )
                .await?;
            }
            writer
                .lock_current_writer(&mut transaction, WriterLock::Exclusive)
                .await?;
            writer
                .settle_occurrence_writers(&mut transaction, &settled)
                .await?;
            writer.commit_current(transaction).await
        })
        .await
    }
}

impl PostgresCheckpointer {
    /// Parse the locked DB row's serialized metadata JSON and extract the
    /// occurrence's validated child threads to settle on join.
    pub(super) fn settled_occurrence_threads_from_metadata(
        &self,
        metadata_json: &str,
    ) -> Option<SettledOccurrenceThreads> {
        let Ok(map) = serde_json::from_str::<HashMap<String, Value>>(metadata_json) else {
            tracing::warn!(
                target: "elitea.checkpoint",
                "skipping fan-out budget settlement due to malformed occurrence metadata"
            );
            return None;
        };
        let raw = map.get(OCCURRENCE_KEY)?;
        self.settled_occurrence_threads_from_value(raw)
    }

    /// Extract validated child threads to mark settled from an occurrence
    /// metadata value loaded from the authoritative locked parent row.
    pub(super) fn settled_occurrence_threads_from_value(
        &self,
        raw: &Value,
    ) -> Option<SettledOccurrenceThreads> {
        settled_occurrence_threads_inner(
            raw,
            &self.run_root_thread_id,
            &self.scope.authority.thread_id,
            self.budget_origin_execution_id.as_deref(),
        )
    }

    /// Call only after locking the current writer in the insertion transaction.
    /// When `fetch_occurrence_metadata` is true and the locked row carries
    /// `OCCURRENCE_KEY`, returns the authoritative persisted metadata JSON in
    /// the same query so settlement never trusts caller-supplied metadata.
    pub(super) async fn validate_expected_latest(
        &self,
        transaction: &mut Transaction<'_, Postgres>,
        expected: Option<LatestIdentity<'_>>,
        fetch_occurrence_metadata: bool,
    ) -> Result<Option<String>, PostgresCheckpointError> {
        let latest = sqlx::query_as::<_, (String, i64, Option<String>)>(
            r"
SELECT checkpoint_id,
       save_ordinal,
       CASE WHEN $8 AND strpos(metadata, $9) > 0 THEN metadata ELSE NULL END
FROM elitea_runtime.agent_graph_checkpoints
WHERE tenant_id=$1 AND resource_project_id=$2 AND projection_project_id=$3
  AND capability_id=$4 AND checkpoint_family=$5 AND definition_digest=$6 AND thread_id=$7
ORDER BY save_ordinal DESC LIMIT 1
",
        )
        .bind(&self.scope.authority.tenant_id)
        .bind(self.scope.authority.resource_project_id.as_uuid())
        .bind(self.scope.authority.projection_project_id.as_uuid())
        .bind(self.scope.authority.capability_id)
        .bind(CHECKPOINT_FAMILY)
        .bind(self.scope.authority.definition_digest.as_slice())
        .bind(&self.scope.authority.thread_id)
        .bind(fetch_occurrence_metadata)
        .bind(OCCURRENCE_KEY)
        .fetch_optional(&mut **transaction)
        .await
        .map_err(storage_error)?;
        note_round_trip();
        validate_expected_identity(
            expected,
            latest
                .as_ref()
                .map(|(checkpoint_id, save_ordinal, _)| (checkpoint_id, *save_ordinal)),
        )?;
        Ok(latest.and_then(|(_, _, metadata)| metadata))
    }

    /// One read transaction: whether `candidate_id` already exists, and the
    /// latest row's identity, frontier and metadata. Business state stays in
    /// the database.
    async fn probe_parent_inner(
        &self,
        candidate_id: &str,
    ) -> Result<ParentSaveProbe, PostgresCheckpointError> {
        if !bounded_identity(candidate_id, MAX_IDENTITY_BYTES) {
            return Err(PostgresCheckpointError::InvalidScope(
                "the requested checkpoint ID is malformed",
            ));
        }
        let mut transaction = begin_transaction(&self.pool).await?;
        self.lock_current_writer(&mut transaction, WriterLock::Shared)
            .await?;
        let row = sqlx::query(
            r"
SELECT EXISTS (
           SELECT 1
           FROM elitea_runtime.agent_graph_checkpoints
           WHERE tenant_id=$1 AND resource_project_id=$2 AND projection_project_id=$3
             AND capability_id=$4 AND checkpoint_family=$5 AND definition_digest=$6
             AND thread_id=$7 AND checkpoint_id=$8
       ) AS candidate_exists,
       latest.checkpoint_id, latest.save_ordinal, latest.step,
       latest.pending_nodes, latest.metadata
FROM (SELECT 1) AS probe
LEFT JOIN LATERAL (
    SELECT checkpoint_id, save_ordinal, step, pending_nodes, metadata
    FROM elitea_runtime.agent_graph_checkpoints
    WHERE tenant_id=$1 AND resource_project_id=$2 AND projection_project_id=$3
      AND capability_id=$4 AND checkpoint_family=$5 AND definition_digest=$6
      AND thread_id=$7
    ORDER BY save_ordinal DESC
    LIMIT 1
) AS latest ON true
",
        )
        .bind(&self.scope.authority.tenant_id)
        .bind(self.scope.authority.resource_project_id.as_uuid())
        .bind(self.scope.authority.projection_project_id.as_uuid())
        .bind(self.scope.authority.capability_id)
        .bind(CHECKPOINT_FAMILY)
        .bind(self.scope.authority.definition_digest.as_slice())
        .bind(&self.scope.authority.thread_id)
        .bind(candidate_id)
        .fetch_one(&mut *transaction)
        .await
        .map_err(storage_error)?;
        note_round_trip();
        let candidate_exists = row
            .try_get::<bool, _>("candidate_exists")
            .map_err(storage_error)?;
        let latest = match row
            .try_get::<Option<String>, _>("checkpoint_id")
            .map_err(storage_error)?
        {
            Some(checkpoint_id) => Some(self.decode_head(&row, checkpoint_id)?),
            None => None,
        };
        self.commit_current(transaction).await?;
        Ok(ParentSaveProbe {
            candidate_exists,
            latest,
        })
    }

    fn decode_head(
        &self,
        row: &sqlx::postgres::PgRow,
        checkpoint_id: String,
    ) -> Result<ParentHead, PostgresCheckpointError> {
        let text = |name: &'static str| -> Result<String, PostgresCheckpointError> {
            row.try_get::<Option<String>, _>(name)
                .map_err(storage_error)?
                .ok_or(PostgresCheckpointError::CorruptStoredState)
        };
        let number = |name: &'static str| -> Result<i64, PostgresCheckpointError> {
            row.try_get::<Option<i64>, _>(name)
                .map_err(storage_error)?
                .ok_or(PostgresCheckpointError::CorruptStoredState)
        };
        let save_ordinal = number("save_ordinal")?;
        let step = number("step")?;
        let pending_raw = text("pending_nodes")?;
        let metadata_raw = text("metadata")?;
        note_payload_bytes(pending_raw.len().saturating_add(metadata_raw.len()));
        let pending_nodes: Vec<String> = serde_json::from_str(&pending_raw)
            .map_err(|_| PostgresCheckpointError::CorruptStoredState)?;
        let metadata: HashMap<String, Value> = serde_json::from_str(&metadata_raw)
            .map_err(|_| PostgresCheckpointError::CorruptStoredState)?;
        if save_ordinal <= 0
            || !bounded_identity(&checkpoint_id, MAX_IDENTITY_BYTES)
            || pending_nodes.len() > self.limits.max_pending_nodes
            || metadata.len() > self.limits.max_map_entries
            || pending_nodes
                .iter()
                .chain(metadata.keys())
                .any(|value| !bounded_identity(value, MAX_NODE_OR_KEY_BYTES))
        {
            return Err(PostgresCheckpointError::CorruptStoredState);
        }
        validate_json_values(metadata.values(), self.limits)
            .map_err(|_| PostgresCheckpointError::CorruptStoredState)?;
        Ok(ParentHead {
            thread_id: self.scope.authority.thread_id.clone(),
            checkpoint_id,
            save_ordinal: Some(save_ordinal),
            step: usize::try_from(step).map_err(|_| PostgresCheckpointError::CorruptStoredState)?,
            pending_nodes,
            metadata,
            snapshot: None,
        })
    }
}

fn settled_occurrence_threads_inner(
    raw: &Value,
    run_root_thread_id: &str,
    owner_thread_id: &str,
    budget_origin_execution_id: Option<&str>,
) -> Option<SettledOccurrenceThreads> {
    let Ok(parsed) = serde_json::from_value::<OccurrenceSettleMeta>(raw.clone()) else {
        tracing::warn!(
            target: "elitea.checkpoint",
            "skipping fan-out budget settlement due to malformed occurrence metadata"
        );
        return None;
    };
    if parsed.origin.generation == 0
        || parsed.child_threads.is_empty()
        || parsed.child_threads.len() > MAX_FANOUT_CHILDREN
    {
        tracing::warn!(
            target: "elitea.checkpoint",
            "skipping fan-out budget settlement due to out-of-bounds occurrence metadata"
        );
        return None;
    }
    let child_threads = parsed
        .child_threads
        .into_iter()
        .filter(|thread| {
            !thread.is_empty()
                && thread.len() <= MAX_THREAD_BYTES
                && !thread.chars().any(char::is_control)
                && thread != run_root_thread_id
                && thread != owner_thread_id
        })
        .collect::<Vec<_>>();
    if child_threads.is_empty() {
        return None;
    }
    let origin_execution_id =
        budget_origin_execution_id.unwrap_or(parsed.origin.execution_id.as_str());
    if validate_budget_origin_execution_id(Some(origin_execution_id)).is_err() {
        tracing::warn!(
            target: "elitea.checkpoint",
            "skipping fan-out budget settlement due to invalid origin execution id"
        );
        return None;
    }
    Some(SettledOccurrenceThreads {
        origin_execution_id: origin_execution_id.to_owned(),
        child_threads,
    })
}

fn validate_expected_identity(
    expected: Option<LatestIdentity<'_>>,
    latest: Option<(&String, i64)>,
) -> Result<(), PostgresCheckpointError> {
    let equal = match (expected, latest) {
        (None, None) => true,
        (Some(expected), Some((checkpoint_id, save_ordinal))) => {
            expected.checkpoint_id == checkpoint_id
                && expected
                    .save_ordinal
                    .is_none_or(|expected| expected == save_ordinal)
        }
        _ => false,
    };
    if !equal {
        return Err(PostgresCheckpointError::CheckpointConflict);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn identity(checkpoint_id: &str, save_ordinal: Option<i64>) -> LatestIdentity<'_> {
        LatestIdentity {
            checkpoint_id,
            save_ordinal,
        }
    }

    #[test]
    fn identity_comparison_refuses_another_latest_row() {
        let latest_id = "parent-1".to_owned();
        let latest = (&latest_id, 7);
        validate_expected_identity(Some(identity("parent-1", None)), Some(latest)).unwrap();
        validate_expected_identity(Some(identity("parent-1", Some(7))), Some(latest)).unwrap();
        for expected in [
            identity("parent-0", None),
            identity("parent-0", Some(7)),
            // Same id at another ordinal: the row was deleted and re-inserted.
            identity("parent-1", Some(6)),
        ] {
            assert!(matches!(
                validate_expected_identity(Some(expected), Some(latest)),
                Err(PostgresCheckpointError::CheckpointConflict)
            ));
        }
    }

    #[test]
    fn expected_empty_thread_refuses_a_competing_first_checkpoint() {
        let latest_id = "parent-1".to_owned();
        let latest = (&latest_id, 1);
        validate_expected_identity(None, None).unwrap();
        assert!(validate_expected_identity(None, Some(latest)).is_err());
        assert!(validate_expected_identity(Some(identity("parent-1", None)), None).is_err());
    }

    fn settle_from_value(raw: &Value) -> Option<SettledOccurrenceThreads> {
        settled_occurrence_threads_inner(raw, "thread-1", "thread-1", None)
    }

    #[test]
    fn settled_occurrence_threads_validates_origin_generation_bounds_and_controls() {
        let thread_1024 = "c".repeat(MAX_THREAD_BYTES);
        let thread_1025 = "c".repeat(MAX_THREAD_BYTES + 1);
        let valid = serde_json::json!({
            "origin": { "execution_id": "exec-1", "generation": 1 },
            "child_threads": ["m1:ok", thread_1024, thread_1025, "m1:\nbad", "thread-1"]
        });
        let settled = settle_from_value(&valid).expect("valid occurrence");
        assert_eq!(settled.origin_execution_id, "exec-1");
        assert_eq!(
            settled.child_threads,
            vec!["m1:ok".to_owned(), "c".repeat(MAX_THREAD_BYTES)]
        );

        let zero_gen = serde_json::json!({
            "origin": { "execution_id": "exec-1", "generation": 0 },
            "child_threads": ["m1:ok"]
        });
        assert!(settle_from_value(&zero_gen).is_none());

        let ctrl_origin = serde_json::json!({
            "origin": { "execution_id": "exec\0bad", "generation": 1 },
            "child_threads": ["m1:ok"]
        });
        assert!(settle_from_value(&ctrl_origin).is_none());

        let too_many: Vec<String> = (0..=MAX_FANOUT_CHILDREN)
            .map(|i| format!("m1:{i}"))
            .collect();
        let over_cap = serde_json::json!({
            "origin": { "execution_id": "exec-1", "generation": 1 },
            "child_threads": too_many
        });
        assert!(settle_from_value(&over_cap).is_none());
    }
}
