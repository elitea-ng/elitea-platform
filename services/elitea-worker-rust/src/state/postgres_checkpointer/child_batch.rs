//! Batched child writer activation and latest-checkpoint reads.
//!
//! Fan-out preparation costs two transactions regardless of the child count:
//! one activates every admitted child writer under the run's root writer, one
//! reads every child's latest row. Each row keeps the single-thread fencing
//! predicate, and any child not returned is `WriterNotCurrent`.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;

use adk_rust::graph::Checkpoint;

use super::{
    CHECKPOINT_FAMILY, CheckpointWriterAuthority, PostgresCheckpointError, PostgresCheckpointer,
    begin_transaction, note_round_trip, storage_error,
};

use elitea_agent_runtime::graph::fanout_budget::{
    MAX_CHILD_THREADS, MAX_FANOUT_CHILDREN, MAX_PARALLEL_BRANCHES,
};

/// Writers one activation may open: every Parallel branch with all its threads.
pub(crate) const MAX_BATCHED_WRITERS: usize = MAX_PARALLEL_BRANCHES * MAX_CHILD_THREADS;
/// Latest rows one read may return: the largest fan-out.
pub(crate) const MAX_BATCHED_READS: usize = MAX_FANOUT_CHILDREN;

impl PostgresCheckpointer {
    #[cfg(test)]
    pub(crate) fn child_authority_for_test(
        &self,
        thread_id: String,
    ) -> Result<CheckpointWriterAuthority, PostgresCheckpointError> {
        self.scope.authority.for_thread(thread_id)
    }

    #[cfg(test)]
    pub(in crate::state) async fn activate_children_for_test(
        &self,
        authorities: Vec<CheckpointWriterAuthority>,
    ) -> Result<Vec<Self>, PostgresCheckpointError> {
        let origin = self.effective_execution_budget_origin().to_owned();
        self.activate_children_for_origin(authorities, Some(&origin))
            .await
    }

    #[cfg(test)]
    pub(crate) async fn activate_children_with_origin_for_test(
        &self,
        authorities: Vec<CheckpointWriterAuthority>,
        budget_origin_execution_id: Option<&str>,
    ) -> Result<Vec<Self>, PostgresCheckpointError> {
        self.activate_children_for_origin(authorities, budget_origin_execution_id)
            .await
    }

    #[cfg(test)]
    pub(in crate::state) async fn settle_children_for_test(
        &self,
        origin_execution_id: &str,
        child_threads: Vec<String>,
    ) -> Result<(), PostgresCheckpointError> {
        let mut transaction = begin_transaction(&self.pool).await?;
        self.settle_occurrence_writers(
            &mut transaction,
            &super::SettledOccurrenceThreads {
                origin_execution_id: origin_execution_id.to_owned(),
                child_threads,
            },
        )
        .await?;
        self.commit_current(transaction).await
    }

    /// Activate every child writer in one transaction, in request order.
    /// Every authority must be this writer's claim on a distinct child thread.
    /// `budget_origin_execution_id` scopes the durable live thread budget
    /// (`None` for shared root skeleton rows).
    pub(super) async fn activate_children_for_origin(
        &self,
        authorities: Vec<CheckpointWriterAuthority>,
        budget_origin_execution_id: Option<&str>,
    ) -> Result<Vec<Self>, PostgresCheckpointError> {
        super::validate_budget_origin_execution_id(budget_origin_execution_id)?;
        let writer = self.owned()?;
        let origin = budget_origin_execution_id.map(str::to_owned);
        super::persist_driven("activate_children", Arc::clone(&self.io), async move {
            writer
                .activate_children_inner(authorities, origin.as_deref())
                .await
        })
        .await
    }

    #[allow(clippy::too_many_lines)] // Keep claim checks, root fence and the batched upsert in one transaction.
    async fn activate_children_inner(
        &self,
        authorities: Vec<CheckpointWriterAuthority>,
        budget_origin_execution_id: Option<&str>,
    ) -> Result<Vec<Self>, PostgresCheckpointError> {
        let parent = &self.scope.authority;
        let mut threads = BTreeSet::new();
        if authorities.is_empty() || authorities.len() > MAX_BATCHED_WRITERS {
            return Err(PostgresCheckpointError::ResourceExhausted(
                "the batched child activation count is outside its bound",
            ));
        }
        for authority in &authorities {
            authority.validate()?;
            if !same_claim(parent, authority)
                || authority.thread_id == self.run_root_thread_id
                || !threads.insert(authority.thread_id.clone())
            {
                return Err(PostgresCheckpointError::InvalidScope(
                    "a batched child writer is not a distinct thread of this claim",
                ));
            }
        }
        // Sorted, so concurrent activations lock writer rows in one order.
        let threads = threads.into_iter().collect::<Vec<_>>();
        self.state_writer_lease
            .ensure_current()
            .map_err(|_| PostgresCheckpointError::WriterNotCurrent)?;
        let mut transaction = begin_transaction(&self.pool).await?;
        // Lock order: `run_root_thread_id` (FOR UPDATE) -> sorted child rows.
        // Exclusive locking on the root row serializes concurrent sibling
        // activations so two callers at 128 threads cannot both pass the
        // MAX_CHILD_THREADS check and insert a 130th thread.
        let root_writer = sqlx::query_scalar::<_, String>(
            r"
SELECT writer_claim_id
FROM elitea_runtime.agent_graph_checkpoint_writers
WHERE tenant_id = $1
  AND resource_project_id = $2
  AND projection_project_id = $3
  AND capability_id = $4
  AND checkpoint_family = $5
  AND definition_digest = $6
  AND thread_id = $7
FOR UPDATE
            ",
        )
        .bind(&parent.tenant_id)
        .bind(parent.resource_project_id.as_uuid())
        .bind(parent.projection_project_id.as_uuid())
        .bind(parent.capability_id)
        .bind(CHECKPOINT_FAMILY)
        .bind(parent.definition_digest.as_slice())
        .bind(&self.run_root_thread_id)
        .fetch_optional(&mut *transaction)
        .await
        .map_err(storage_error)?;
        note_round_trip();
        if root_writer.as_deref() != Some(parent.claim_id.as_str()) {
            return Err(PostgresCheckpointError::WriterNotCurrent);
        }
        // Executed strictly after the root FOR UPDATE lock acquires, so under
        // READ COMMITTED this statement observes a fresh snapshot including any
        // prior sibling activation's committed rows while keeping the batch at
        // 4 round trips. Scoped strictly to live rows of
        // `(run_root_thread_id, budget_origin_execution_id)` plus shared root
        // skeleton rows (`budget_origin_execution_id IS NULL`), indexed by
        // `agent_graph_checkpoint_writers_run_root_idx` (migration 0021).
        // Auxiliary writers (`n1:`, `d1:`, `/pt1=ledger`) are excluded 1:1
        // with `is_auxiliary_graph_thread` and `RunFanoutBudget`.
        let max_threads = i64::try_from(MAX_CHILD_THREADS).unwrap_or(129);
        let rows = sqlx::query_as::<_, (bool, Option<String>, Option<String>, Option<String>)>(
            r"
WITH counts AS (
    SELECT
        count(*)::bigint AS total_count,
        count(*) FILTER (WHERE thread_id = ANY($7::text[]))::bigint AS already_present
    FROM elitea_runtime.agent_graph_checkpoint_writers
    WHERE tenant_id = $1
      AND resource_project_id = $2
      AND projection_project_id = $3
      AND capability_id = $4
      AND checkpoint_family = $5
      AND definition_digest = $6
      AND run_root_thread_id = $14
      AND (
          budget_origin_execution_id IS NULL
          OR ($15::text IS NOT NULL AND budget_origin_execution_id = $15)
      )
      AND budget_settled_at IS NULL
      AND NOT (starts_with(thread_id, 'n1:') OR starts_with(thread_id, 'd1:') OR right(thread_id, 11) = '/pt1=ledger')
),
requested AS (
    SELECT count(*)::bigint AS req_count
    FROM unnest($7::text[]) AS child(thread_id)
    WHERE NOT (starts_with(child.thread_id, 'n1:') OR starts_with(child.thread_id, 'd1:') OR right(child.thread_id, 11) = '/pt1=ledger')
),
budget AS (
    SELECT
        GREATEST(requested.req_count - counts.already_present, 0) = 0
        OR (counts.total_count + GREATEST(requested.req_count - counts.already_present, 0)) <= $16 AS allowed
    FROM counts CROSS JOIN requested
),
inserted AS (
    INSERT INTO elitea_runtime.agent_graph_checkpoint_writers AS writer (
        tenant_id, resource_project_id, projection_project_id, capability_id,
        checkpoint_family, definition_digest, thread_id, run_root_thread_id,
        budget_origin_execution_id, budget_settled_at,
        writer_claim_id, writer_execution_id, writer_generation,
        writer_claim_attempt, writer_lease_epoch, writer_claimed_at
    )
    SELECT $1, $2, $3, $4, $5, $6, child.thread_id, $14, $15, NULL, $8, $9, $10, $11, $12, $13
    FROM unnest($7::text[]) WITH ORDINALITY AS child(thread_id, position)
    CROSS JOIN budget
    WHERE budget.allowed
    ORDER BY child.position
    ON CONFLICT (
        tenant_id, resource_project_id, projection_project_id, capability_id,
        checkpoint_family, definition_digest, thread_id
    )
    DO UPDATE SET
        run_root_thread_id = COALESCE(writer.run_root_thread_id, EXCLUDED.run_root_thread_id),
        budget_origin_execution_id = CASE
            WHEN writer.budget_settled_at IS NOT NULL
                THEN EXCLUDED.budget_origin_execution_id
            ELSE COALESCE(writer.budget_origin_execution_id, EXCLUDED.budget_origin_execution_id)
        END,
        budget_settled_at = NULL,
        writer_claim_id = EXCLUDED.writer_claim_id,
        writer_execution_id = EXCLUDED.writer_execution_id,
        writer_generation = EXCLUDED.writer_generation,
        writer_claim_attempt = EXCLUDED.writer_claim_attempt,
        writer_lease_epoch = EXCLUDED.writer_lease_epoch,
        writer_claimed_at = EXCLUDED.writer_claimed_at,
        activated_at = clock_timestamp()
    WHERE writer.writer_claim_id = EXCLUDED.writer_claim_id
       OR writer.writer_claimed_at < EXCLUDED.writer_claimed_at
    RETURNING thread_id, writer_claim_id, budget_origin_execution_id
)
SELECT budget.allowed, inserted.thread_id, inserted.writer_claim_id, inserted.budget_origin_execution_id
FROM budget
LEFT JOIN inserted ON TRUE
            ",
        )
        .bind(&parent.tenant_id)
        .bind(parent.resource_project_id.as_uuid())
        .bind(parent.projection_project_id.as_uuid())
        .bind(parent.capability_id)
        .bind(CHECKPOINT_FAMILY)
        .bind(parent.definition_digest.as_slice())
        .bind(&threads)
        .bind(&parent.claim_id)
        .bind(&parent.execution_id)
        .bind(parent.generation)
        .bind(parent.claim_attempt)
        .bind(parent.lease_epoch)
        .bind(parent.claim_started_at)
        .bind(&self.run_root_thread_id)
        .bind(budget_origin_execution_id)
        .bind(max_threads)
        .fetch_all(&mut *transaction)
        .await
        .map_err(storage_error)?;
        note_round_trip();
        if rows.iter().any(|(allowed, _, _, _)| !allowed) {
            return Err(PostgresCheckpointError::ResourceExhausted(
                "the run's child thread limit is exceeded",
            ));
        }
        if rows.len() != authorities.len() {
            return Err(PostgresCheckpointError::WriterNotCurrent);
        }
        let mut persisted_origins = std::collections::HashMap::with_capacity(rows.len());
        for (_, thread_id, claim_id, persisted_origin) in rows {
            if claim_id.as_deref() != Some(parent.claim_id.as_str()) {
                return Err(PostgresCheckpointError::WriterNotCurrent);
            }
            let Some(thread_id) = thread_id else {
                return Err(PostgresCheckpointError::WriterNotCurrent);
            };
            persisted_origins.insert(thread_id, persisted_origin);
        }
        self.commit_current(transaction).await?;
        let mut children = Vec::with_capacity(authorities.len());
        for authority in authorities {
            let persisted_origin = persisted_origins
                .remove(&authority.thread_id)
                .ok_or(PostgresCheckpointError::WriterNotCurrent)?;
            children.push(Self {
                pool: self.pool.clone(),
                scope: super::CheckpointScope { authority },
                limits: self.limits,
                state_writer_lease: Arc::clone(&self.state_writer_lease),
                run_root_thread_id: self.run_root_thread_id.clone(),
                budget_origin_execution_id: persisted_origin,
                root_fence: super::JournalRootFence::None,
                io: Arc::clone(&self.io),
            });
        }
        Ok(children)
    }

    /// Read every child's latest checkpoint in one transaction, in input order.
    /// All children must be writers of this claim activated by `activate_children`.
    pub(super) async fn load_children_latest(
        &self,
        children: &[&Self],
    ) -> Result<Vec<Option<Checkpoint>>, PostgresCheckpointError> {
        let writer = self.owned()?;
        let children = children
            .iter()
            .map(|child| child.owned())
            .collect::<Result<Vec<_>, _>>()?;
        super::persist_driven("load_children", Arc::clone(&self.io), async move {
            let children = children.iter().collect::<Vec<_>>();
            writer.load_children_latest_inner(&children).await
        })
        .await
    }

    #[allow(clippy::too_many_lines)] // Keep the batched writer fence and receipt read in one transaction.
    async fn load_children_latest_inner(
        &self,
        children: &[&Self],
    ) -> Result<Vec<Option<Checkpoint>>, PostgresCheckpointError> {
        let parent = &self.scope.authority;
        let mut threads = BTreeSet::new();
        if children.is_empty() || children.len() > MAX_BATCHED_READS {
            return Err(PostgresCheckpointError::ResourceExhausted(
                "the batched child read count is outside its bound",
            ));
        }
        for child in children {
            if !same_claim(parent, &child.scope.authority)
                || !threads.insert(child.scope.authority.thread_id.clone())
            {
                return Err(PostgresCheckpointError::InvalidScope(
                    "a batched child reader is not a distinct thread of this claim",
                ));
            }
        }
        let threads = threads.into_iter().collect::<Vec<_>>();
        self.state_writer_lease
            .ensure_current()
            .map_err(|_| PostgresCheckpointError::WriterNotCurrent)?;
        let mut transaction = begin_transaction(&self.pool).await?;
        let current = sqlx::query_scalar::<_, String>(
            r"
SELECT writer.thread_id
FROM elitea_runtime.agent_graph_checkpoint_writers AS writer
WHERE writer.tenant_id = $1
  AND writer.resource_project_id = $2
  AND writer.projection_project_id = $3
  AND writer.capability_id = $4
  AND writer.checkpoint_family = $5
  AND writer.definition_digest = $6
  AND writer.thread_id = ANY($7::text[])
  AND writer.writer_claim_id = $8
  AND writer.writer_execution_id = $9
  AND writer.writer_generation = $10
  AND writer.writer_claim_attempt = $11
  AND writer.writer_lease_epoch = $12
FOR SHARE OF writer
            ",
        )
        .bind(&parent.tenant_id)
        .bind(parent.resource_project_id.as_uuid())
        .bind(parent.projection_project_id.as_uuid())
        .bind(parent.capability_id)
        .bind(CHECKPOINT_FAMILY)
        .bind(parent.definition_digest.as_slice())
        .bind(&threads)
        .bind(&parent.claim_id)
        .bind(&parent.execution_id)
        .bind(parent.generation)
        .bind(parent.claim_attempt)
        .bind(parent.lease_epoch)
        .fetch_all(&mut *transaction)
        .await
        .map_err(storage_error)?;
        note_round_trip();
        // Database collation orders differently from bytes: compare as sets.
        if current.into_iter().collect::<BTreeSet<_>>() != threads.iter().cloned().collect() {
            return Err(PostgresCheckpointError::WriterNotCurrent);
        }
        let rows = sqlx::query(
            r"
-- One newest row per thread, read through the unique index backwards: no
-- sort of the wide rows (ADR-0074 #4838 drops the descending duplicate index).
SELECT c.checkpoint_id, c.thread_id, c.state, c.step, c.pending_nodes, c.metadata,
       c.created_at, c.created_at_rfc3339, c.cleared_interrupt, c.attempts,
       c.child_ledger, c.payload_bytes
FROM unnest($7::text[]) AS wanted(thread_id)
CROSS JOIN LATERAL (
    SELECT checkpoint_id, thread_id, state, step, pending_nodes, metadata,
           created_at, created_at_rfc3339, cleared_interrupt, attempts,
           child_ledger, payload_bytes
    FROM elitea_runtime.agent_graph_checkpoints
    WHERE tenant_id = $1
      AND resource_project_id = $2
      AND projection_project_id = $3
      AND capability_id = $4
      AND checkpoint_family = $5
      AND definition_digest = $6
      AND thread_id = wanted.thread_id
    ORDER BY save_ordinal DESC
    LIMIT 1
) AS c
            ",
        )
        .bind(&parent.tenant_id)
        .bind(parent.resource_project_id.as_uuid())
        .bind(parent.projection_project_id.as_uuid())
        .bind(parent.capability_id)
        .bind(CHECKPOINT_FAMILY)
        .bind(parent.definition_digest.as_slice())
        .bind(&threads)
        .fetch_all(&mut *transaction)
        .await
        .map_err(storage_error)?;
        note_round_trip();
        let by_thread = children
            .iter()
            .map(|child| (child.scope.authority.thread_id.as_str(), *child))
            .collect::<BTreeMap<_, _>>();
        let mut latest = BTreeMap::new();
        for row in &rows {
            let thread =
                sqlx::Row::try_get::<String, _>(row, "thread_id").map_err(storage_error)?;
            let child = by_thread
                .get(thread.as_str())
                .ok_or(PostgresCheckpointError::CorruptStoredState)?;
            latest.insert(thread, child.decode_row(row)?);
        }
        self.commit_current(transaction).await?;
        Ok(children
            .iter()
            .map(|child| latest.remove(&child.scope.authority.thread_id))
            .collect())
    }
}

/// Same tenant, project, family, definition and claim; only the thread differs.
fn same_claim(parent: &CheckpointWriterAuthority, child: &CheckpointWriterAuthority) -> bool {
    parent.tenant_id == child.tenant_id
        && parent.resource_project_id == child.resource_project_id
        && parent.projection_project_id == child.projection_project_id
        && parent.capability_id == child.capability_id
        && parent.definition_digest == child.definition_digest
        && parent.execution_id == child.execution_id
        && parent.generation == child.generation
        && parent.claim_id == child.claim_id
        && parent.claim_attempt == child.claim_attempt
        && parent.lease_epoch == child.lease_epoch
        && parent.claim_started_at == child.claim_started_at
}
