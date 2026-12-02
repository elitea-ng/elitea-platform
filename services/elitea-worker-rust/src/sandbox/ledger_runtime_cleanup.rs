//! Durable confirmation and recovery discovery for stopped sandbox runtime cleanup.
use super::{JobLedger, JobScope, LedgerError, SchemaMigrationRequired};
use sqlx::Row as _;

const MAX_RUNTIME_CLEANUP_BATCH: i64 = 32;
const MAX_EXCLUDED_JOB_KEYS: usize = 256;

impl JobLedger {
    /// Record that the terminal runtime (`Pod` or container) for `scope` has been cleaned up.
    /// Older schemas without `runtime_cleanup_confirmed_at` treat this as a no-op.
    /// # Errors
    /// Returns `Invalid` for an invalid runtime identifier or propagates database errors.
    pub(crate) async fn confirm_runtime_cleanup(
        &self,
        scope: &JobScope,
        runtime_id: &str,
    ) -> Result<(), LedgerError> {
        if runtime_id.is_empty()
            || runtime_id.len() > 512
            || runtime_id
                .chars()
                .any(|c| c.is_whitespace() || c.is_control())
        {
            return Err(LedgerError::Invalid);
        }
        match sqlx::query(
            "UPDATE elitea_runtime.sandbox_jobs \
             SET runtime_cleanup_confirmed_at = COALESCE(runtime_cleanup_confirmed_at, clock_timestamp()), \
                 updated_at = clock_timestamp() \
             WHERE tenant_id = $1 AND project_id = $2 AND job_key = $3 AND request_digest = $4 \
               AND runtime_id = $5 \
               AND phase IN ('completed', 'failed', 'cancelled', 'uncertain') \
               AND runtime_cleanup_confirmed_at IS NULL",
        )
        .bind(&scope.tenant)
        .bind(scope.project)
        .bind(scope.key.as_slice())
        .bind(scope.digest.as_slice())
        .bind(runtime_id)
        .execute(&self.pool)
        .await
        .map_err(LedgerError::from)
        {
            Ok(_) => Ok(()),
            Err(LedgerError::SchemaMigrationRequired(SchemaMigrationRequired::MissingColumn)) => {
                Ok(())
            }
            Err(error) => Err(error),
        }
    }

    /// Discover bounded terminal jobs owned by `owner` whose stopped runtime cleanup has not yet
    /// been confirmed. Excludes recently backed-off keys so persistently failing items do not
    /// starve newer ones. Older schemas without `runtime_cleanup_confirmed_at` return empty.
    /// # Errors
    /// Returns `Invalid` for out-of-bounds owner or limit, or propagates database errors.
    pub(crate) async fn pending_runtime_cleanup(
        &self,
        owner: &str,
        excluded_job_keys: &[Vec<u8>],
        limit: i64,
    ) -> Result<Vec<JobScope>, LedgerError> {
        if owner.is_empty()
            || owner.len() > 128
            || owner.contains('\0')
            || !(1..=MAX_RUNTIME_CLEANUP_BATCH).contains(&limit)
        {
            return Err(LedgerError::Invalid);
        }
        let excluded = &excluded_job_keys[..excluded_job_keys.len().min(MAX_EXCLUDED_JOB_KEYS)];
        let rows = match sqlx::query(
            "SELECT tenant_id, project_id, job_key, request_digest \
             FROM elitea_runtime.sandbox_jobs \
             WHERE owner_id = $1 \
               AND phase IN ('completed', 'failed', 'cancelled', 'uncertain') \
               AND runtime_id IS NOT NULL \
               AND runtime_cleanup_confirmed_at IS NULL \
               AND updated_at <= clock_timestamp() - interval '5 seconds' \
               AND NOT (job_key = ANY($2)) \
             ORDER BY updated_at, tenant_id, project_id, job_key \
             LIMIT $3",
        )
        .bind(owner)
        .bind(excluded)
        .bind(limit)
        .fetch_all(&self.pool)
        .await
        .map_err(LedgerError::from)
        {
            Ok(rows) => rows,
            Err(LedgerError::SchemaMigrationRequired(SchemaMigrationRequired::MissingColumn)) => {
                return Ok(Vec::new());
            }
            Err(error) => return Err(error),
        };
        rows.into_iter()
            .map(|row| {
                let key: Vec<u8> = row.try_get("job_key")?;
                let digest: Vec<u8> = row.try_get("request_digest")?;
                JobScope::new(
                    row.try_get("tenant_id")?,
                    row.try_get("project_id")?,
                    key.try_into().map_err(|_| LedgerError::Invalid)?,
                    digest.try_into().map_err(|_| LedgerError::Invalid)?,
                )
            })
            .collect()
    }
}
