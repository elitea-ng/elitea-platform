use elitea_object_ids::ProjectId;
use sqlx::{PgPool, Row};

use super::dependency_content::DependencyBundle;

#[path = "ledger_code_platform.rs"]
mod code_platform;
#[path = "ledger_code_recovery.rs"]
mod code_recovery;
#[path = "ledger_code_recovery_cleanup.rs"]
mod code_recovery_cleanup;
#[allow(
    unused_imports,
    reason = "Retain the existing ledger state interface for owner tests."
)]
pub(crate) use code_recovery::{CodeOwnerObservation, CodeOwnerState};
pub(crate) use code_recovery_cleanup::CodeCleanupFailure;

/// Construct only from an authenticated invocation, never caller-selected tenant headers.
#[derive(Clone, PartialEq, Eq, Hash)]
pub struct JobScope {
    pub(super) tenant: String,
    pub(super) project: ProjectId,
    pub(super) key: [u8; 32],
    pub(super) digest: [u8; 32],
}

impl JobScope {
    /// # Errors
    /// Returns `Invalid` for an invalid tenant or project identity.
    pub fn new(
        tenant: String,
        project: ProjectId,
        key: [u8; 32],
        digest: [u8; 32],
    ) -> Result<Self, LedgerError> {
        if tenant.is_empty() || tenant.len() > 256 || tenant.contains('\0') || !project.is_valid() {
            return Err(LedgerError::Invalid);
        }
        Ok(Self {
            tenant,
            project,
            key,
            digest,
        })
    }

    /// Names are globally unique within a runtime even when callers reuse an
    /// execution-local key across projects. No tenant text enters runtime metadata.
    /// # Errors
    /// Returns `Invalid` if runtime identity construction fails.
    pub fn runtime_identity(
        &self,
    ) -> Result<adk_sandbox::workspace::docker::CodeJobIdentity, LedgerError> {
        let mut hash = ring::digest::Context::new(&ring::digest::SHA256);
        hash.update(b"elitea.sandbox.runtime-job.v1\0");
        hash.update(&(self.tenant.len() as u64).to_be_bytes());
        hash.update(self.tenant.as_bytes());
        hash.update(self.project.to_string().as_bytes());
        hash.update(&self.key);
        adk_sandbox::workspace::docker::CodeJobIdentity::new(
            hex(hash.finish().as_ref()),
            hex(&self.digest),
        )
        .map_err(|_| LedgerError::Invalid)
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Phase {
    Reserved,
    Dispatched,
    Completed,
    Failed,
    Cancelled,
    Uncertain,
}

impl Phase {
    fn parse(value: &str) -> Result<Self, LedgerError> {
        match value {
            "reserved" => Ok(Self::Reserved),
            "dispatched" => Ok(Self::Dispatched),
            "completed" => Ok(Self::Completed),
            "failed" => Ok(Self::Failed),
            "cancelled" => Ok(Self::Cancelled),
            "uncertain" => Ok(Self::Uncertain),
            _ => Err(LedgerError::Invalid),
        }
    }
}

/// No Debug implementation: the result may contain user data.
pub struct JobRecord {
    pub phase: Phase,
    pub result_json: Option<String>,
    pub failure_code: Option<String>,
    /// The bounded tail of a failed program's stderr (#2223). Diagnostic text
    /// only, never a result. `None` for every row that is not a failed run
    /// whose program printed something, and for a row written before the
    /// column existed.
    pub failure_detail: Option<String>,
    pub runtime_id: Option<String>,
}

/// Cloned only to hand a driven ledger transaction its own copy (#1534).
#[derive(Clone)]
pub struct JobLease {
    scope: JobScope,
    owner: String,
    epoch: i64,
    pub observed_phase: Phase,
}

impl JobLease {
    /// Read the actual ownership fence without exposing mutable lease fields.
    #[must_use]
    pub(crate) const fn epoch(&self) -> i64 {
        self.epoch
    }
}

/// `PostgreSQL` schema failures expose only fixed operator diagnostics.
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
pub enum SchemaMigrationRequired {
    #[error(
        "Sandbox schema is missing a required column (SQLSTATE 42703). Verify the configured database and apply Main AgentState release migrations. Retry the same activation afterward."
    )]
    MissingColumn,
    #[error(
        "Sandbox schema is missing a required table (SQLSTATE 42P01). Verify the configured database and apply Main AgentState release migrations. Retry the same activation afterward."
    )]
    MissingTable,
}
impl SchemaMigrationRequired {
    fn from_sqlstate(value: &str) -> Option<Self> {
        match value {
            "42703" => Some(Self::MissingColumn),
            "42P01" => Some(Self::MissingTable),
            _ => None,
        }
    }
    pub(crate) const fn sqlstate(self) -> &'static str {
        match self {
            Self::MissingColumn => "42703",
            Self::MissingTable => "42P01",
        }
    }
}

#[derive(Debug, thiserror::Error)]
pub enum LedgerError {
    #[error("sandbox job identity or receipt is invalid")]
    Invalid,
    #[error("sandbox job conflicts with a different request")]
    Conflict,
    #[error("sandbox job is missing")]
    Missing,
    #[error("sandbox job ownership expired or the state already advanced")]
    Fenced,
    #[error(transparent)]
    SchemaMigrationRequired(SchemaMigrationRequired),
    #[error("sandbox job persistence failed")]
    Database(#[source] sqlx::Error),
}
impl From<sqlx::Error> for LedgerError {
    fn from(error: sqlx::Error) -> Self {
        let schema = error
            .as_database_error()
            .and_then(sqlx::error::DatabaseError::code)
            .and_then(|code| SchemaMigrationRequired::from_sqlstate(code.as_ref()));
        match schema {
            Some(schema) => Self::SchemaMigrationRequired(schema),
            None => Self::Database(error),
        }
    }
}

/// The fence every terminal write shares: the exact job, the live owner and
/// epoch, a lease still held, and the cancellation rule. One copy, so the
/// write that keeps a failure detail and the one that does not cannot drift.
/// A macro, not a const: `sqlx` takes only SQL it can see as a literal, and
/// `concat!` joins literals.
macro_rules! finish_fence {
    () => {
        " WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND owner_id=$5 AND lease_epoch=$6 AND lease_until > clock_timestamp() AND (phase='dispatched' OR (phase='reserved' AND $7 <> 'completed')) AND (NOT cancellation_requested OR $7='cancelled')"
    };
}

pub struct JobLedger {
    pub(super) pool: PgPool,
}

impl JobLedger {
    #[must_use]
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    /// Insert once. Repeated submissions read the existing terminal or in-flight receipt.
    /// # Errors
    /// Returns a database error or a conflict with an existing request digest.
    pub async fn reserve(&self, scope: &JobScope) -> Result<JobRecord, LedgerError> {
        sqlx::query("INSERT INTO elitea_runtime.sandbox_jobs (tenant_id,project_id,job_key,request_digest) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(scope.key.as_slice()).bind(scope.digest.as_slice())
            .execute(&self.pool).await?;
        self.read(scope).await
    }

    /// # Errors
    /// Returns `Missing`, `Conflict`, or a database/record decoding error.
    pub async fn read(&self, scope: &JobScope) -> Result<JobRecord, LedgerError> {
        let row = sqlx::query("SELECT request_digest,phase,result_json,failure_code,runtime_id FROM elitea_runtime.sandbox_jobs WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(scope.key.as_slice())
            .fetch_optional(&self.pool).await?.ok_or(LedgerError::Missing)?;
        let digest: Vec<u8> = row.try_get("request_digest")?;
        if digest.as_slice() != scope.digest {
            return Err(LedgerError::Conflict);
        }
        let phase = Phase::parse(row.try_get("phase")?)?;
        // A separate read, and only for a failed run: a supervisor that runs
        // before the column's migration still reads every other row.
        let failure_detail = if phase == Phase::Failed {
            self.read_failure_detail(scope).await?
        } else {
            None
        };
        Ok(JobRecord {
            phase,
            result_json: row.try_get("result_json")?,
            failure_code: row.try_get("failure_code")?,
            failure_detail,
            runtime_id: row.try_get("runtime_id")?,
        })
    }

    /// The stored stderr tail of a failed run. A schema without the column
    /// (the migration has not run yet) has none, which is not an error.
    async fn read_failure_detail(&self, scope: &JobScope) -> Result<Option<String>, LedgerError> {
        match sqlx::query_scalar::<_, Option<String>>("SELECT failure_detail FROM elitea_runtime.sandbox_jobs WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(scope.key.as_slice())
            .fetch_optional(&self.pool).await.map_err(LedgerError::from)
        {
            Ok(row) => Ok(row.flatten()),
            Err(LedgerError::SchemaMigrationRequired(SchemaMigrationRequired::MissingColumn)) => {
                Ok(None)
            }
            Err(error) => Err(error),
        }
    }

    /// Read immutable preparation metadata after owner replacement or terminal completion.
    /// The recorded database digest supplies the bundle validation root.
    /// # Errors
    /// Returns `Missing`, `Conflict`, `Invalid`, or a database error.
    pub async fn read_preparation_bundle(
        &self,
        scope: &JobScope,
    ) -> Result<Option<DependencyBundle>, LedgerError> {
        let row = sqlx::query("SELECT request_digest,preparation_bundle_json FROM elitea_runtime.sandbox_jobs WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(scope.key.as_slice())
            .fetch_optional(&self.pool).await?.ok_or(LedgerError::Missing)?;
        let digest: Vec<u8> = row.try_get("request_digest")?;
        if digest.as_slice() != scope.digest {
            return Err(LedgerError::Conflict);
        }
        let record: Option<String> = row.try_get("preparation_bundle_json")?;
        record
            .map(|record| {
                #[derive(serde::Deserialize)]
                struct RecordedRoot {
                    digest: String,
                }
                let root: RecordedRoot =
                    serde_json::from_str(&record).map_err(|_| LedgerError::Invalid)?;
                DependencyBundle::parse(record.as_bytes(), &root.digest)
                    .map_err(|_| LedgerError::Invalid)
            })
            .transpose()
    }

    /// Record validated metadata before shared publication. Identical writes are idempotent.
    /// A live dispatched lease admits one immutable bundle while cancellation remains absent.
    /// # Errors
    /// Returns `Conflict` for changed metadata, `Fenced` for lost authority, or a database error.
    pub async fn record_preparation_bundle(
        &self,
        lease: &JobLease,
        bundle: &DependencyBundle,
    ) -> Result<(), LedgerError> {
        let record = std::str::from_utf8(bundle.record_json()).map_err(|_| LedgerError::Invalid)?;
        let record = record.to_owned();
        let (pool, lease) = (self.pool.clone(), lease.clone());
        crate::agents::driven::to_completion::<(), LedgerError, _>(async move {
            let (record, lease) = (record.as_str(), &lease);
            let mut transaction = pool.begin().await?;
            // Check database time after locking. A lock wait can outlive the lease.
            let row = sqlx::query("WITH owned AS MATERIALIZED (SELECT preparation_bundle_json,lease_until FROM elitea_runtime.sandbox_jobs WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND owner_id=$5 AND lease_epoch=$6 AND phase='dispatched' AND NOT cancellation_requested FOR UPDATE) SELECT preparation_bundle_json FROM owned WHERE lease_until > clock_timestamp()")
                .bind(&lease.scope.tenant).bind(lease.scope.project.as_uuid()).bind(lease.scope.key.as_slice()).bind(lease.scope.digest.as_slice())
                .bind(&lease.owner).bind(lease.epoch).fetch_optional(&mut *transaction).await?
                .ok_or(LedgerError::Fenced)?;
            let recorded: Option<String> = row.try_get("preparation_bundle_json")?;
            if let Some(recorded) = recorded {
                if recorded != record {
                    return Err(LedgerError::Conflict);
                }
            } else {
                let count = sqlx::query("UPDATE elitea_runtime.sandbox_jobs SET preparation_bundle_json=$7,updated_at=clock_timestamp() WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND owner_id=$5 AND lease_epoch=$6 AND lease_until > clock_timestamp() AND phase='dispatched' AND NOT cancellation_requested AND preparation_bundle_json IS NULL")
                    .bind(&lease.scope.tenant).bind(lease.scope.project.as_uuid()).bind(lease.scope.key.as_slice()).bind(lease.scope.digest.as_slice())
                    .bind(&lease.owner).bind(lease.epoch).bind(record).execute(&mut *transaction).await?.rows_affected();
                changed(count)?;
            }
            transaction.commit().await?;
            Ok(())
        })
        .await
    }

    /// Start readiness at the first runtime binding. Lease renewal does not reset it.
    /// # Errors
    /// Returns `Missing` for an unknown request identity or a database error.
    pub async fn readiness_age_seconds(&self, scope: &JobScope) -> Result<i64, LedgerError> {
        sqlx::query_scalar("SELECT GREATEST(0, EXTRACT(EPOCH FROM (clock_timestamp()-COALESCE(runtime_bound_at,created_at)))::bigint) FROM elitea_runtime.sandbox_jobs WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(scope.key.as_slice()).bind(scope.digest.as_slice())
            .fetch_optional(&self.pool).await?.ok_or(LedgerError::Missing)
    }

    /// Retain an inert allocation from its first binding, including legacy bindings.
    /// This age does not start or shorten the execution deadline.
    /// # Errors
    /// Returns `Missing` for an unknown request identity or a database error.
    pub async fn hydration_age_seconds(&self, scope: &JobScope) -> Result<i64, LedgerError> {
        self.readiness_age_seconds(scope).await
    }

    /// Start execution observation at dispatch. Reconnects and lease renewal do not reset it.
    /// # Errors
    /// Returns `Missing` for an unknown request identity or a database error.
    pub async fn execution_age_seconds(&self, scope: &JobScope) -> Result<i64, LedgerError> {
        sqlx::query_scalar("SELECT GREATEST(0, EXTRACT(EPOCH FROM (clock_timestamp()-COALESCE(dispatched_at,created_at)))::bigint) FROM elitea_runtime.sandbox_jobs WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(scope.key.as_slice()).bind(scope.digest.as_slice())
            .fetch_optional(&self.pool).await?.ok_or(LedgerError::Missing)
    }

    /// Persist an authenticated stop request without claiming that the runtime stopped.
    /// The caller must authorize this exact scope before calling this method.
    /// A missing job is reserved to prevent a later submission from starting it.
    /// # Errors
    /// Returns an identity conflict or database error.
    pub async fn request_cancellation(
        &self,
        scope: &JobScope,
        cancellation_owner: &str,
    ) -> Result<JobRecord, LedgerError> {
        if cancellation_owner.is_empty()
            || cancellation_owner.len() > 128
            || cancellation_owner.contains('\0')
        {
            return Err(LedgerError::Invalid);
        }
        self.reserve(scope).await?;
        sqlx::query("UPDATE elitea_runtime.sandbox_jobs SET cancellation_requested=TRUE,cancellation_owner=COALESCE(cancellation_owner,$5),updated_at=clock_timestamp() WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND phase IN ('reserved','dispatched') AND (NOT cancellation_requested OR cancellation_owner IS NULL)")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(scope.key.as_slice()).bind(scope.digest.as_slice()).bind(cancellation_owner)
            .execute(&self.pool).await?;
        self.read(scope).await
    }

    /// # Errors
    /// Returns `Missing` for an unknown scope or a database error.
    pub async fn cancellation_requested(&self, scope: &JobScope) -> Result<bool, LedgerError> {
        sqlx::query_scalar("SELECT cancellation_requested FROM elitea_runtime.sandbox_jobs WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(scope.key.as_slice()).bind(scope.digest.as_slice())
            .fetch_optional(&self.pool).await?.ok_or(LedgerError::Missing)
    }

    /// Bounded recovery of stop intents admitted by this stable supervisor owner.
    /// This discovers no executable work and never authorizes a new dispatch.
    /// # Errors
    /// Returns invalid bounds, corrupt identities, or a database error.
    pub async fn pending_cancellations(
        &self,
        owner: &str,
        limit: i64,
    ) -> Result<Vec<JobScope>, LedgerError> {
        if owner.is_empty()
            || owner.len() > 128
            || owner.contains('\0')
            || !(1..=32).contains(&limit)
        {
            return Err(LedgerError::Invalid);
        }
        let rows = sqlx::query("SELECT tenant_id,project_id,job_key,request_digest FROM elitea_runtime.sandbox_jobs WHERE cancellation_owner=$1 AND cancellation_requested AND phase IN ('reserved','dispatched') AND (lease_until IS NULL OR lease_until <= clock_timestamp()) ORDER BY updated_at,tenant_id,project_id,job_key LIMIT $2")
            .bind(owner).bind(limit).fetch_all(&self.pool).await?;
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

    /// Discover bound inert allocations after their owner lease and retention expire.
    /// The caller must claim and recheck each candidate before runtime side effects.
    /// # Errors
    /// Returns invalid bounds, corrupt identities, or a database error.
    pub(crate) async fn expired_hydrations(
        &self,
        owner: &str,
        minimum_age_seconds: i64,
        limit: i64,
    ) -> Result<Vec<JobScope>, LedgerError> {
        if owner.is_empty()
            || owner.len() > 128
            || owner.contains('\0')
            || minimum_age_seconds <= 0
            || !(1..=32).contains(&limit)
        {
            return Err(LedgerError::Invalid);
        }
        let rows = sqlx::query("SELECT tenant_id,project_id,job_key,request_digest FROM elitea_runtime.sandbox_jobs WHERE owner_id=$1 AND phase='reserved' AND runtime_id IS NOT NULL AND (lease_until IS NULL OR lease_until <= clock_timestamp()) AND GREATEST(0,EXTRACT(EPOCH FROM (clock_timestamp()-COALESCE(runtime_bound_at,created_at)))::bigint) >= $2 ORDER BY COALESCE(runtime_bound_at,created_at),tenant_id,project_id,job_key LIMIT $3")
            .bind(owner).bind(minimum_age_seconds).bind(limit).fetch_all(&self.pool).await?;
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

    /// Reclaiming a dispatched job grants reconciliation, never permission to replay.
    /// Database time and a monotonically increasing epoch fence previous owners.
    /// # Errors
    /// Returns an invalid input, identity conflict, or database error.
    pub async fn claim(
        &self,
        scope: &JobScope,
        owner: String,
        ttl_seconds: i32,
    ) -> Result<Option<JobLease>, LedgerError> {
        validate_ttl(ttl_seconds)?;
        if owner.is_empty() || owner.len() > 128 || owner.contains('\0') {
            return Err(LedgerError::Invalid);
        }
        self.read(scope).await?;
        let row = sqlx::query("UPDATE elitea_runtime.sandbox_jobs SET owner_id=$5,lease_epoch=lease_epoch+1,lease_until=clock_timestamp()+make_interval(secs => $6),updated_at=clock_timestamp() WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND phase IN ('reserved','dispatched') AND (lease_until IS NULL OR lease_until <= clock_timestamp()) RETURNING lease_epoch,phase")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(scope.key.as_slice()).bind(scope.digest.as_slice())
            .bind(&owner).bind(f64::from(ttl_seconds)).fetch_optional(&self.pool).await?;
        row.map(|row| {
            Ok(JobLease {
                scope: scope.clone(),
                owner,
                epoch: row.try_get("lease_epoch")?,
                observed_phase: Phase::parse(row.try_get("phase")?)?,
            })
        })
        .transpose()
    }

    /// A durable, authenticated stop supersedes dispatch authority immediately.
    /// This lease cannot admit execution: the stop flag is irreversible and both
    /// dispatch and successful completion reject it. Old lease epochs are fenced.
    /// A live preparation lease must first drain: a provision RPC may still create
    /// its container after an early absence observation.
    pub(crate) async fn claim_cancellation(
        &self,
        scope: &JobScope,
        owner: &str,
        ttl_seconds: i32,
    ) -> Result<Option<JobLease>, LedgerError> {
        validate_ttl(ttl_seconds)?;
        if owner.is_empty() || owner.len() > 128 || owner.contains('\0') {
            return Err(LedgerError::Invalid);
        }
        self.read(scope).await?;
        let row = sqlx::query("UPDATE elitea_runtime.sandbox_jobs SET owner_id=$5,lease_epoch=lease_epoch+1,lease_until=clock_timestamp()+make_interval(secs => $6),updated_at=clock_timestamp() WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND cancellation_requested AND phase IN ('reserved','dispatched') AND (phase='dispatched' OR lease_until IS NULL OR lease_until <= clock_timestamp()) RETURNING lease_epoch,phase")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(scope.key.as_slice()).bind(scope.digest.as_slice())
            .bind(owner).bind(f64::from(ttl_seconds)).fetch_optional(&self.pool).await?;
        row.map(|row| {
            Ok(JobLease {
                scope: scope.clone(),
                owner: owner.to_owned(),
                epoch: row.try_get("lease_epoch")?,
                observed_phase: Phase::parse(row.try_get("phase")?)?,
            })
        })
        .transpose()
    }

    /// # Errors
    /// Returns `Invalid`, `Fenced`, or a database error.
    pub async fn renew(&self, lease: &JobLease, ttl_seconds: i32) -> Result<(), LedgerError> {
        validate_ttl(ttl_seconds)?;
        let count = sqlx::query("UPDATE elitea_runtime.sandbox_jobs SET lease_until=clock_timestamp()+make_interval(secs => $7),updated_at=clock_timestamp() WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND owner_id=$5 AND lease_epoch=$6 AND lease_until > clock_timestamp() AND phase IN ('reserved','dispatched')")
            .bind(&lease.scope.tenant).bind(lease.scope.project.as_uuid()).bind(lease.scope.key.as_slice()).bind(lease.scope.digest.as_slice())
            .bind(&lease.owner).bind(lease.epoch).bind(f64::from(ttl_seconds)).execute(&self.pool).await?.rows_affected();
        changed(count)
    }

    /// End this ownership interval after a bounded preparation or publication operation.
    /// The next claim increments the epoch. This lease cannot admit another operation.
    /// # Errors
    /// Returns `Fenced` for expired ownership or an advanced state, or a database error.
    pub(crate) async fn release(&self, lease: &JobLease) -> Result<(), LedgerError> {
        let count = sqlx::query("UPDATE elitea_runtime.sandbox_jobs SET lease_until=clock_timestamp(),updated_at=clock_timestamp() WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND owner_id=$5 AND lease_epoch=$6 AND lease_until > clock_timestamp() AND phase IN ('reserved','dispatched')")
            .bind(&lease.scope.tenant).bind(lease.scope.project.as_uuid()).bind(lease.scope.key.as_slice()).bind(lease.scope.digest.as_slice())
            .bind(&lease.owner).bind(lease.epoch).execute(&self.pool).await?.rows_affected();
        changed(count)
    }

    /// Bind once before dispatch. Repeating the same binding is idempotent;
    /// changing it or using an expired lease is rejected.
    /// Preserve reservation time when an older supervisor already bound the runtime.
    /// # Errors
    /// Returns `Invalid`, `Fenced`, or a database error.
    pub async fn bind_runtime(
        &self,
        lease: &JobLease,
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
        let count = sqlx::query("UPDATE elitea_runtime.sandbox_jobs SET runtime_id=$7,runtime_bound_at=COALESCE(runtime_bound_at,CASE WHEN runtime_id IS NULL THEN clock_timestamp() ELSE created_at END),updated_at=clock_timestamp() WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND owner_id=$5 AND lease_epoch=$6 AND lease_until > clock_timestamp() AND phase='reserved' AND (runtime_id IS NULL OR runtime_id=$7)")
            .bind(&lease.scope.tenant).bind(lease.scope.project.as_uuid()).bind(lease.scope.key.as_slice()).bind(lease.scope.digest.as_slice())
            .bind(&lease.owner).bind(lease.epoch).bind(runtime_id).execute(&self.pool).await?.rows_affected();
        changed(count)
    }

    /// Persist before launching code. Exactly one caller can cross this boundary.
    /// If dispatch acknowledgement is lost, read/reconcile instead of retrying code.
    /// # Errors
    /// Returns `Fenced` if ownership or phase changed, or a database error.
    pub async fn mark_dispatched(&self, lease: &JobLease) -> Result<(), LedgerError> {
        let count = sqlx::query("UPDATE elitea_runtime.sandbox_jobs SET phase='dispatched',dispatched_at=COALESCE(dispatched_at,clock_timestamp()),updated_at=clock_timestamp() WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND owner_id=$5 AND lease_epoch=$6 AND lease_until > clock_timestamp() AND phase='reserved' AND NOT cancellation_requested")
            .bind(&lease.scope.tenant).bind(lease.scope.project.as_uuid()).bind(lease.scope.key.as_slice()).bind(lease.scope.digest.as_slice())
            .bind(&lease.owner).bind(lease.epoch).execute(&self.pool).await?.rows_affected();
        changed(count)
    }

    /// Terminal rows are immutable. A lost finish acknowledgement is recovered by `read()`.
    /// # Errors
    /// Returns an invalid receipt, `Fenced`, or a database error.
    pub async fn finish(
        &self,
        lease: &JobLease,
        phase: Phase,
        result: Option<&str>,
        failure: Option<&str>,
    ) -> Result<(), LedgerError> {
        self.finish_with_detail(lease, phase, result, failure, None)
            .await
    }

    /// [`Self::finish`] that also keeps `detail`, the bounded stderr of a
    /// failed run (#2223). The detail is kept only on a failed row and only
    /// when it fits the column; otherwise the row is finished without it,
    /// because the failure code is what the receipt rests on. A schema that
    /// lacks the column finishes the row without the detail too.
    /// # Errors
    /// Same as [`Self::finish`].
    pub async fn finish_with_detail(
        &self,
        lease: &JobLease,
        phase: Phase,
        result: Option<&str>,
        failure: Option<&str>,
        detail: Option<&str>,
    ) -> Result<(), LedgerError> {
        let offered = detail.is_some();
        let detail = detail.filter(|detail| {
            phase == Phase::Failed
                && !detail.is_empty()
                && detail.len() <= 8192
                && !detail.contains('\0')
        });
        if offered && detail.is_none() && phase == Phase::Failed {
            tracing::warn!(
                operation = "sandbox.failure_detail_dropped",
                "A failed run's stderr detail did not fit the ledger column and was not stored"
            );
        }
        let phase = match phase {
            Phase::Completed => {
                let result = result.ok_or(LedgerError::Invalid)?;
                if result.len() > 524_288
                    || failure.is_some()
                    || serde_json::from_str::<serde_json::Value>(result).is_err()
                {
                    return Err(LedgerError::Invalid);
                }
                "completed"
            }
            Phase::Failed | Phase::Cancelled | Phase::Uncertain => {
                let code = failure.ok_or(LedgerError::Invalid)?;
                if result.is_some()
                    || code.is_empty()
                    || code.len() > 64
                    || !code.as_bytes()[0].is_ascii_lowercase()
                    || !code.bytes().all(|b| {
                        b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_' || b == b'.'
                    })
                {
                    return Err(LedgerError::Invalid);
                }
                match phase {
                    Phase::Failed => "failed",
                    Phase::Cancelled => "cancelled",
                    _ => "uncertain",
                }
            }
            Phase::Reserved | Phase::Dispatched => return Err(LedgerError::Invalid),
        };
        if let Some(detail) = detail {
            let kept = sqlx::query(concat!(
                "UPDATE elitea_runtime.sandbox_jobs SET phase=$7,result_json=$8,failure_code=$9,failure_detail=$10,updated_at=clock_timestamp()",
                finish_fence!()
            ))
            .bind(&lease.scope.tenant).bind(lease.scope.project.as_uuid()).bind(lease.scope.key.as_slice()).bind(lease.scope.digest.as_slice())
            .bind(&lease.owner).bind(lease.epoch).bind(phase).bind(result).bind(failure).bind(detail)
            .execute(&self.pool).await.map_err(LedgerError::from);
            match kept {
                Ok(done) => return changed(done.rows_affected()),
                Err(LedgerError::SchemaMigrationRequired(
                    SchemaMigrationRequired::MissingColumn,
                )) => {}
                Err(error) => return Err(error),
            }
        }
        let count = sqlx::query(concat!(
            "UPDATE elitea_runtime.sandbox_jobs SET phase=$7,result_json=$8,failure_code=$9,updated_at=clock_timestamp()",
            finish_fence!()
        ))
        .bind(&lease.scope.tenant).bind(lease.scope.project.as_uuid()).bind(lease.scope.key.as_slice()).bind(lease.scope.digest.as_slice())
        .bind(&lease.owner).bind(lease.epoch).bind(phase).bind(result).bind(failure).execute(&self.pool).await?.rows_affected();
        changed(count)
    }

    /// Durably stage verified `/workspace/out` artifacts across replicas BEFORE
    /// committing `Phase::Completed` and reaping the sandbox container/Pod.
    pub(crate) async fn stage_skill_outputs(
        &self,
        lease: &JobLease,
        manifest_sha256: &str,
        entries: &[super::skill_script::InspectedOutputEntry],
    ) -> Result<(), LedgerError> {
        use super::skill_script::{
            SKILL_SCRIPT_MAX_OUTPUT_DEPTH, SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES,
            SKILL_SCRIPT_MAX_OUTPUT_FILES, SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
            SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES, compute_output_manifest_sha256,
            is_lower_hex_sha256, valid_clean_rel_path,
        };
        if !is_lower_hex_sha256(manifest_sha256) || entries.len() > SKILL_SCRIPT_MAX_OUTPUT_FILES {
            return Err(LedgerError::Invalid);
        }
        let mut files_meta = Vec::with_capacity(entries.len());
        let mut total_bytes = 0_u64;
        for entry in entries {
            if !valid_clean_rel_path(
                &entry.file.path,
                SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
                SKILL_SCRIPT_MAX_OUTPUT_DEPTH,
            ) || !is_lower_hex_sha256(&entry.file.sha256)
                || entry.file.size_bytes != entry.bytes.len() as u64
                || entry.file.size_bytes > SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES
            {
                return Err(LedgerError::Invalid);
            }
            total_bytes = total_bytes
                .checked_add(entry.file.size_bytes)
                .ok_or(LedgerError::Invalid)?;
            if total_bytes > SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES {
                return Err(LedgerError::Invalid);
            }
            files_meta.push(entry.file.clone());
        }
        let computed =
            compute_output_manifest_sha256(&files_meta).map_err(|_| LedgerError::Invalid)?;
        if computed != manifest_sha256 {
            return Err(LedgerError::Invalid);
        }

        let mut tx = self.pool.begin().await?;
        let active = sqlx::query(
            "SELECT 1 FROM elitea_runtime.sandbox_jobs WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 AND owner_id=$5 AND lease_epoch=$6 AND lease_until > clock_timestamp() AND phase IN ('reserved','dispatched') AND NOT cancellation_requested FOR UPDATE",
        )
        .bind(&lease.scope.tenant)
        .bind(lease.scope.project.as_uuid())
        .bind(lease.scope.key.as_slice())
        .bind(lease.scope.digest.as_slice())
        .bind(&lease.owner)
        .bind(lease.epoch)
        .fetch_optional(&mut *tx)
        .await?;
        if active.is_none() {
            return Err(LedgerError::Fenced);
        }
        sqlx::query(
            "DELETE FROM elitea_runtime.sandbox_skill_outputs WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3",
        )
        .bind(&lease.scope.tenant)
        .bind(lease.scope.project.as_uuid())
        .bind(lease.scope.key.as_slice())
        .execute(&mut *tx)
        .await?;
        for (idx, entry) in entries.iter().enumerate() {
            let file_index = i32::try_from(idx).map_err(|_| LedgerError::Invalid)?;
            let size_i64 =
                i64::try_from(entry.file.size_bytes).map_err(|_| LedgerError::Invalid)?;
            sqlx::query(
                "INSERT INTO elitea_runtime.sandbox_skill_outputs (tenant_id,project_id,job_key,request_digest,output_manifest_sha256,file_index,path,sha256,size_bytes,content) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)",
            )
            .bind(&lease.scope.tenant)
            .bind(lease.scope.project.as_uuid())
            .bind(lease.scope.key.as_slice())
            .bind(lease.scope.digest.as_slice())
            .bind(manifest_sha256)
            .bind(file_index)
            .bind(&entry.file.path)
            .bind(&entry.file.sha256)
            .bind(size_i64)
            .bind(entry.bytes.as_slice())
            .execute(&mut *tx)
            .await?;
        }
        tx.commit().await?;
        Ok(())
    }

    /// Read durably staged `/workspace/out` artifacts from any replica and re-verify
    /// every file's SHA-256 and the enclosing `output_manifest_sha256`.
    pub(crate) async fn read_skill_outputs(
        &self,
        scope: &JobScope,
    ) -> Result<
        Option<(
            String,
            Vec<(super::skill_script::InspectedOutputFile, Vec<u8>)>,
        )>,
        LedgerError,
    > {
        use super::skill_script::{
            InspectedOutputFile, SKILL_SCRIPT_MAX_OUTPUT_DEPTH, SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES,
            SKILL_SCRIPT_MAX_OUTPUT_FILES, SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
            SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES, allowed_output_mime_and_kind,
            compute_output_manifest_sha256, is_lower_hex_sha256, valid_clean_rel_path,
        };
        let rows = sqlx::query(
            "SELECT output_manifest_sha256,path,sha256,size_bytes,content FROM elitea_runtime.sandbox_skill_outputs WHERE tenant_id=$1 AND project_id=$2 AND job_key=$3 AND request_digest=$4 ORDER BY file_index ASC",
        )
        .bind(&scope.tenant)
        .bind(scope.project.as_uuid())
        .bind(scope.key.as_slice())
        .bind(scope.digest.as_slice())
        .fetch_all(&self.pool)
        .await?;
        if rows.is_empty() {
            return Ok(None);
        }
        if rows.len() > SKILL_SCRIPT_MAX_OUTPUT_FILES {
            return Err(LedgerError::Invalid);
        }
        let mut expected_manifest: Option<String> = None;
        let mut total_bytes = 0_u64;
        let mut metas = Vec::with_capacity(rows.len());
        let mut out = Vec::with_capacity(rows.len());
        for row in rows {
            let row_manifest: String = row.try_get("output_manifest_sha256")?;
            let path: String = row.try_get("path")?;
            let sha256: String = row.try_get("sha256")?;
            let size_i64: i64 = row.try_get("size_bytes")?;
            let content: Vec<u8> = row.try_get("content")?;
            if !is_lower_hex_sha256(&row_manifest)
                || !valid_clean_rel_path(
                    &path,
                    SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
                    SKILL_SCRIPT_MAX_OUTPUT_DEPTH,
                )
                || !is_lower_hex_sha256(&sha256)
                || size_i64 < 0
            {
                return Err(LedgerError::Invalid);
            }
            let size_bytes = u64::try_from(size_i64).map_err(|_| LedgerError::Invalid)?;
            if size_bytes > SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES
                || content.len() as u64 != size_bytes
                || hex(ring::digest::digest(&ring::digest::SHA256, &content).as_ref()) != sha256
            {
                return Err(LedgerError::Invalid);
            }
            total_bytes = total_bytes
                .checked_add(size_bytes)
                .ok_or(LedgerError::Invalid)?;
            if total_bytes > SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES {
                return Err(LedgerError::Invalid);
            }
            match &expected_manifest {
                Some(prev) if prev != &row_manifest => return Err(LedgerError::Invalid),
                None => expected_manifest = Some(row_manifest),
                _ => {}
            }
            let (mime_type, kind) =
                allowed_output_mime_and_kind(&path).ok_or(LedgerError::Invalid)?;
            let meta = InspectedOutputFile {
                path,
                mime_type: mime_type.to_owned(),
                size_bytes,
                sha256,
                kind: kind.to_owned(),
            };
            metas.push(meta.clone());
            out.push((meta, content));
        }
        let manifest_sha = expected_manifest.ok_or(LedgerError::Invalid)?;
        let computed = compute_output_manifest_sha256(&metas).map_err(|_| LedgerError::Invalid)?;
        if computed != manifest_sha {
            return Err(LedgerError::Invalid);
        }
        Ok(Some((manifest_sha, out)))
    }
}

fn validate_ttl(seconds: i32) -> Result<(), LedgerError> {
    if (5..=300).contains(&seconds) {
        Ok(())
    } else {
        Err(LedgerError::Invalid)
    }
}
fn changed(count: u64) -> Result<(), LedgerError> {
    if count == 1 {
        Ok(())
    } else {
        Err(LedgerError::Fenced)
    }
}

fn hex(bytes: &[u8]) -> String {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";
    let mut output = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        output.push(char::from(DIGITS[usize::from(byte >> 4)]));
        output.push(char::from(DIGITS[usize::from(byte & 15)]));
    }
    output
}

#[path = "ledger_compiled.rs"]
mod compiled;

#[path = "ledger_runtime_cleanup.rs"]
mod runtime_cleanup;
pub(crate) use runtime_cleanup::{ExcludedRuntimeCleanupScope, MAX_EXCLUDED_SCOPES};

#[path = "ledger_workspace.rs"]
mod workspace;
pub use workspace::{WorkspaceBackend, WorkspaceRuntimeReceipt};

#[cfg(test)]
#[path = "ledger_schema_tests.rs"]
mod schema_tests;

#[cfg(test)]
#[path = "ledger_failure_detail_postgres_tests.rs"]
mod failure_detail_tests;
