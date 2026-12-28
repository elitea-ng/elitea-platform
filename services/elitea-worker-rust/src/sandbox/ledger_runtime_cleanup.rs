//! Durable confirmation and recovery discovery for stopped sandbox runtime cleanup.
use super::{JobLedger, JobScope, LedgerError, SchemaMigrationRequired};
use elitea_object_ids::ProjectId;
use sqlx::Row as _;

const MAX_RUNTIME_CLEANUP_BATCH: i64 = 32;
pub(crate) const MAX_EXCLUDED_SCOPES: usize = 1024;

#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct ExcludedRuntimeCleanupScope {
    pub(crate) tenant_id: String,
    pub(crate) project_id: ProjectId,
    pub(crate) job_key: Vec<u8>,
}

const CONFIRM_RUNTIME_CLEANUP_SQL: &str = "\
UPDATE elitea_runtime.sandbox_jobs \
SET runtime_cleanup_confirmed_at = COALESCE(runtime_cleanup_confirmed_at, clock_timestamp()), \
    updated_at = clock_timestamp() \
WHERE tenant_id = $1 AND project_id = $2 AND job_key = $3 AND request_digest = $4 \
  AND runtime_id = $5 \
  AND phase IN ('completed', 'failed', 'cancelled', 'uncertain') \
  AND runtime_cleanup_confirmed_at IS NULL";

const PENDING_RUNTIME_CLEANUP_SQL: &str = "\
SELECT tenant_id, project_id, job_key, request_digest \
FROM elitea_runtime.sandbox_jobs \
WHERE owner_id = $1 \
  AND phase IN ('completed', 'failed', 'cancelled', 'uncertain') \
  AND runtime_id IS NOT NULL \
  AND runtime_cleanup_confirmed_at IS NULL \
  AND updated_at <= clock_timestamp() - interval '5 seconds' \
  AND NOT EXISTS ( \
      SELECT 1 \
      FROM UNNEST($2::text[], $3::uuid[], $4::bytea[]) AS ex(tenant_id, project_id, job_key) \
      WHERE ex.tenant_id = sandbox_jobs.tenant_id \
        AND ex.project_id = sandbox_jobs.project_id \
        AND ex.job_key = sandbox_jobs.job_key \
  ) \
ORDER BY updated_at, tenant_id, project_id, job_key \
LIMIT $5";

fn is_missing_column(error: &LedgerError) -> bool {
    matches!(
        error,
        LedgerError::SchemaMigrationRequired(SchemaMigrationRequired::MissingColumn)
    )
}

fn validate_runtime_id(runtime_id: &str) -> Result<(), LedgerError> {
    if runtime_id.is_empty()
        || runtime_id.len() > 512
        || runtime_id
            .chars()
            .any(|c| c.is_whitespace() || c.is_control())
    {
        return Err(LedgerError::Invalid);
    }
    Ok(())
}

fn validate_pending_query_bounds(owner: &str, limit: i64) -> Result<(), LedgerError> {
    if owner.is_empty()
        || owner.len() > 128
        || owner.contains('\0')
        || !(1..=MAX_RUNTIME_CLEANUP_BATCH).contains(&limit)
    {
        return Err(LedgerError::Invalid);
    }
    Ok(())
}

fn split_excluded_scopes(
    excluded_scopes: &[ExcludedRuntimeCleanupScope],
) -> (Vec<&str>, Vec<uuid::Uuid>, Vec<&[u8]>) {
    let capped = &excluded_scopes[..excluded_scopes.len().min(MAX_EXCLUDED_SCOPES)];
    let mut tenants = Vec::with_capacity(capped.len());
    let mut projects = Vec::with_capacity(capped.len());
    let mut keys = Vec::with_capacity(capped.len());
    for scope in capped {
        tenants.push(scope.tenant_id.as_str());
        projects.push(scope.project_id.as_uuid());
        keys.push(scope.job_key.as_slice());
    }
    (tenants, projects, keys)
}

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
        validate_runtime_id(runtime_id)?;
        match sqlx::query(CONFIRM_RUNTIME_CLEANUP_SQL)
            .bind(&scope.tenant)
            .bind(scope.project.as_uuid())
            .bind(scope.key.as_slice())
            .bind(scope.digest.as_slice())
            .bind(runtime_id)
            .execute(&self.pool)
            .await
            .map_err(LedgerError::from)
        {
            Ok(_) => Ok(()),
            Err(error) if is_missing_column(&error) => Ok(()),
            Err(error) => Err(error),
        }
    }

    /// Discover bounded terminal jobs owned by `owner` whose stopped runtime cleanup has not yet
    /// been confirmed. Excludes recently backed-off `(tenant_id, project_id, job_key)` tuples so
    /// persistently failing items in one tenant/project do not starve newer ones or suppress another.
    /// Older schemas without `runtime_cleanup_confirmed_at` return empty.
    /// # Errors
    /// Returns `Invalid` for out-of-bounds owner or limit, or propagates database errors.
    pub(crate) async fn pending_runtime_cleanup(
        &self,
        owner: &str,
        excluded_scopes: &[ExcludedRuntimeCleanupScope],
        limit: i64,
    ) -> Result<Vec<JobScope>, LedgerError> {
        validate_pending_query_bounds(owner, limit)?;
        let (excluded_tenants, excluded_projects, excluded_keys) =
            split_excluded_scopes(excluded_scopes);
        let rows = match sqlx::query(PENDING_RUNTIME_CLEANUP_SQL)
            .bind(owner)
            .bind(&excluded_tenants)
            .bind(&excluded_projects)
            .bind(&excluded_keys)
            .bind(limit)
            .fetch_all(&self.pool)
            .await
            .map_err(LedgerError::from)
        {
            Ok(rows) => rows,
            Err(error) if is_missing_column(&error) => return Ok(Vec::new()),
            Err(error) => return Err(error),
        };
        rows.into_iter()
            .map(|row| {
                let key: Vec<u8> = row.try_get("job_key")?;
                let digest: Vec<u8> = row.try_get("request_digest")?;
                JobScope::new(
                    row.try_get("tenant_id")?,
                    ProjectId::from_uuid(row.try_get::<uuid::Uuid, _>("project_id")?),
                    key.try_into().map_err(|_| LedgerError::Invalid)?,
                    digest.try_into().map_err(|_| LedgerError::Invalid)?,
                )
            })
            .collect()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn missing_column_classification_only_matches_missing_column_variant() {
        assert!(is_missing_column(&LedgerError::SchemaMigrationRequired(
            SchemaMigrationRequired::MissingColumn,
        )));
        assert!(!is_missing_column(&LedgerError::SchemaMigrationRequired(
            SchemaMigrationRequired::MissingTable,
        )));
        assert!(!is_missing_column(&LedgerError::Invalid));
        assert!(!is_missing_column(&LedgerError::Missing));
    }

    #[test]
    fn pending_query_sql_uses_five_parameters_and_scoped_unnest_exclusion() {
        assert!(
            PENDING_RUNTIME_CLEANUP_SQL.contains("UNNEST($2::text[], $3::uuid[], $4::bytea[])")
        );
        assert!(PENDING_RUNTIME_CLEANUP_SQL.contains("ex.tenant_id = sandbox_jobs.tenant_id"));
        assert!(PENDING_RUNTIME_CLEANUP_SQL.contains("ex.project_id = sandbox_jobs.project_id"));
        assert!(PENDING_RUNTIME_CLEANUP_SQL.contains("ex.job_key = sandbox_jobs.job_key"));
        assert!(PENDING_RUNTIME_CLEANUP_SQL.contains("LIMIT $5"));
        assert!(!PENDING_RUNTIME_CLEANUP_SQL.contains("$6"));
        assert!(CONFIRM_RUNTIME_CLEANUP_SQL.contains("AND runtime_id = $5"));
        assert!(!CONFIRM_RUNTIME_CLEANUP_SQL.contains("$6"));
    }

    #[test]
    fn split_excluded_scopes_bounds_capacity_and_preserves_tenant_project_key_tuples() {
        assert_eq!(MAX_EXCLUDED_SCOPES, 1024);

        let same_key = vec![7_u8; 32];
        let scopes = vec![
            ExcludedRuntimeCleanupScope {
                tenant_id: "tenant-a".into(),
                project_id: ProjectId::from_test_number(1),
                job_key: same_key.clone(),
            },
            ExcludedRuntimeCleanupScope {
                tenant_id: "tenant-b".into(),
                project_id: ProjectId::from_test_number(2),
                job_key: same_key.clone(),
            },
        ];
        let (tenants, projects, keys) = split_excluded_scopes(&scopes);
        assert_eq!(tenants, vec!["tenant-a", "tenant-b"]);
        assert_eq!(
            projects,
            vec![
                ProjectId::from_test_number(1).as_uuid(),
                ProjectId::from_test_number(2).as_uuid()
            ]
        );
        assert_eq!(keys, vec![same_key.as_slice(), same_key.as_slice()]);

        let excess: Vec<_> = (0..(MAX_EXCLUDED_SCOPES + 64))
            .map(|i| ExcludedRuntimeCleanupScope {
                tenant_id: format!("tenant-{i}"),
                project_id: ProjectId::from_test_number(u128::try_from(i).unwrap_or(0) + 1),
                job_key: vec![u8::try_from(i % 256).unwrap_or(0); 32],
            })
            .collect();
        let (t, p, k) = split_excluded_scopes(&excess);
        assert_eq!(t.len(), MAX_EXCLUDED_SCOPES);
        assert_eq!(p.len(), MAX_EXCLUDED_SCOPES);
        assert_eq!(k.len(), MAX_EXCLUDED_SCOPES);
        assert_eq!(t[0], "tenant-0");
        assert_eq!(
            t[MAX_EXCLUDED_SCOPES - 1],
            format!("tenant-{}", MAX_EXCLUDED_SCOPES - 1)
        );
    }

    #[test]
    fn argument_validators_reject_out_of_bounds_inputs() {
        assert!(matches!(validate_runtime_id(""), Err(LedgerError::Invalid)));
        assert!(matches!(
            validate_runtime_id("a b"),
            Err(LedgerError::Invalid)
        ));
        assert!(validate_runtime_id("kube:ns:pod:uid").is_ok());

        assert!(matches!(
            validate_pending_query_bounds("", 1),
            Err(LedgerError::Invalid)
        ));
        assert!(matches!(
            validate_pending_query_bounds("owner\0", 1),
            Err(LedgerError::Invalid)
        ));
        assert!(matches!(
            validate_pending_query_bounds("owner", 0),
            Err(LedgerError::Invalid)
        ));
        assert!(matches!(
            validate_pending_query_bounds("owner", MAX_RUNTIME_CLEANUP_BATCH + 1),
            Err(LedgerError::Invalid)
        ));
        assert!(validate_pending_query_bounds("owner", MAX_RUNTIME_CLEANUP_BATCH).is_ok());
    }
}
