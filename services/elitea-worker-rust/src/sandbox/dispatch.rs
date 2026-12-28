//! Worker-owned identities for durable stop delivery. Never stores code or grants.
use elitea_object_ids::ProjectId;
use sqlx::{PgPool, Row};

#[derive(Clone)]
pub(crate) struct DispatchScope {
    tenant: String,
    project: ProjectId,
    execution: String,
    generation: i64,
}

impl DispatchScope {
    pub(crate) fn from_identity(
        identity: &crate::protocol::elitea::runtime::v1::ExecutionIdentityV1,
    ) -> Result<Self, DispatchError> {
        let project = identity
            .resource_project_id
            .parse::<ProjectId>()
            .map_err(|_| DispatchError::Invalid)?;
        let generation = i64::try_from(identity.generation).map_err(|_| DispatchError::Invalid)?;
        if !project.is_valid()
            || generation <= 0
            || identity.tenant_id.is_empty()
            || identity.tenant_id.len() > 256
            || identity.tenant_id.contains('\0')
            || identity.execution_id.is_empty()
            || identity.execution_id.len() > 256
            || identity.execution_id.contains('\0')
        {
            return Err(DispatchError::Invalid);
        }
        Ok(Self {
            tenant: identity.tenant_id.clone(),
            project,
            execution: identity.execution_id.clone(),
            generation,
        })
    }
}

#[derive(Debug, thiserror::Error)]
pub(crate) enum DispatchError {
    #[error("sandbox dispatch identity is invalid")]
    Invalid,
    #[error("sandbox activation conflicts with its persisted request or supervisor")]
    Conflict,
    #[error("sandbox stop could not be delivered: {0}")]
    Stop(#[from] super::client::SandboxCallError),
    #[error("the original sandbox supervisor is not configured; stop remains pending")]
    TargetUnavailable,
    #[error("sandbox dispatch identity could not be persisted")]
    Database(#[from] sqlx::Error),
}

#[async_trait::async_trait]
pub(crate) trait SandboxStopDelivery: Send + Sync {
    /// True only when every registered runtime has a confirmed terminal receipt.
    async fn stop(
        &self,
        authority: &crate::protocol::control::SandboxStopAuthority,
    ) -> Result<bool, DispatchError>;
}

pub(crate) struct PendingDispatch {
    pub(crate) activation: [u8; 32],
    pub(crate) digest: [u8; 32],
    pub(crate) audience: String,
    pub(crate) descriptor: Option<Vec<u8>>,
}

pub(crate) struct DispatchJournal {
    pool: PgPool,
}

impl DispatchJournal {
    /// Preserve prior preparation admission across claim generations and terminal delivery.
    pub(crate) async fn contains_activation(
        &self,
        scope: &DispatchScope,
        activation: &[u8; 32],
    ) -> Result<bool, DispatchError> {
        Ok(sqlx::query_scalar::<_, bool>(
            "SELECT EXISTS (SELECT 1 FROM elitea_runtime.sandbox_dispatches WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND activation_id=$4)",
        )
        .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution)
        .bind(activation.as_slice()).fetch_one(&self.pool).await?)
    }

    /// Whether an execute submission may have left the Worker for this
    /// activation: a row exists and its submission is no longer pending. A row
    /// written before hydration (`register_unsubmitted`) says only that the
    /// activation was reserved. Rows from earlier Workers read as submitted.
    pub(crate) async fn submission_started(
        &self,
        scope: &DispatchScope,
        activation: &[u8; 32],
    ) -> Result<bool, DispatchError> {
        Ok(sqlx::query_scalar::<_, bool>(
            "SELECT EXISTS (SELECT 1 FROM elitea_runtime.sandbox_dispatches WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND activation_id=$4 AND NOT submission_pending)",
        )
        .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution)
        .bind(activation.as_slice()).fetch_one(&self.pool).await?)
    }

    /// Same answer as `contains_activation` for each id, in one `= ANY($4)` round trip.
    pub(crate) async fn contains_activations(
        &self,
        scope: &DispatchScope,
        activations: &[[u8; 32]],
    ) -> Result<Vec<bool>, DispatchError> {
        if activations.is_empty() || activations.len() > 8 {
            return Err(DispatchError::Invalid);
        }
        let ids: Vec<&[u8]> = activations.iter().map(<[u8; 32]>::as_slice).collect();
        let found: Vec<Vec<u8>> = sqlx::query_scalar(
            "SELECT DISTINCT activation_id FROM elitea_runtime.sandbox_dispatches WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND activation_id = ANY($4::bytea[])",
        )
        .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution)
        .bind(&ids).fetch_all(&self.pool).await?;
        Ok(activations
            .iter()
            .map(|id| found.iter().any(|row| row.as_slice() == id.as_slice()))
            .collect())
    }

    /// Preserve the original request and audience across claim generations.
    pub(crate) async fn recorded(
        &self,
        scope: &DispatchScope,
        activation: &[u8; 32],
        snapshot_metadata: bool,
    ) -> Result<Option<PendingDispatch>, DispatchError> {
        let query = if snapshot_metadata {
            "SELECT request_digest,audience,compiled_descriptor_json FROM elitea_runtime.sandbox_dispatches WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND activation_id=$4 ORDER BY generation LIMIT 1025"
        } else {
            "SELECT request_digest,audience,NULL::bytea AS compiled_descriptor_json FROM elitea_runtime.sandbox_dispatches WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND activation_id=$4 ORDER BY generation LIMIT 1025"
        };
        let rows = sqlx::query(query)
            .bind(&scope.tenant)
            .bind(scope.project.as_uuid())
            .bind(&scope.execution)
            .bind(activation.as_slice())
            .fetch_all(&self.pool)
            .await?;
        if rows.len() > 1024 {
            return Err(DispatchError::Invalid);
        }
        let mut original: Option<PendingDispatch> = None;
        for row in rows {
            let digest: Vec<u8> = row.try_get("request_digest")?;
            let digest = digest.try_into().map_err(|_| DispatchError::Invalid)?;
            let audience: String = row.try_get("audience")?;
            let descriptor: Option<Vec<u8>> = row.try_get("compiled_descriptor_json")?;
            if let Some(original) = &mut original {
                if original.digest != digest
                    || original.audience != audience
                    || original
                        .descriptor
                        .as_ref()
                        .zip(descriptor.as_ref())
                        .is_some_and(|(left, right)| left != right)
                {
                    return Err(DispatchError::Conflict);
                }
                if original.descriptor.is_none() {
                    original.descriptor = descriptor;
                }
            } else {
                original = Some(PendingDispatch {
                    activation: *activation,
                    digest,
                    audience,
                    descriptor,
                });
            }
        }
        Ok(original)
    }
    /// Persist a selected canonical descriptor before admission, across claim generations.
    pub(crate) async fn record_descriptor(
        &self,
        scope: &DispatchScope,
        activation: &[u8; 32],
        digest: &[u8; 32],
        audience: &str,
        descriptor: &[u8],
    ) -> Result<(), DispatchError> {
        if descriptor.is_empty() || descriptor.len() > 16 * 1024 {
            return Err(DispatchError::Invalid);
        }
        let (pool, scope) = (self.pool.clone(), scope.clone());
        let (activation, digest) = (*activation, *digest);
        let (audience, descriptor) = (audience.to_owned(), descriptor.to_vec());
        crate::agents::driven::to_completion::<(), DispatchError, _>(async move {
            let (scope, activation, digest) = (&scope, &activation, &digest);
            let (audience, descriptor) = (audience.as_str(), descriptor.as_slice());
            let mut tx = pool.begin().await?;
            let rows=sqlx::query("SELECT request_digest,audience,compiled_descriptor_json FROM elitea_runtime.sandbox_dispatches WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND activation_id=$4 FOR UPDATE")
                .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution).bind(activation.as_slice()).fetch_all(&mut *tx).await?;
            if rows.is_empty() {
                return Err(DispatchError::Conflict);
            }
            for row in rows {
                let existing: Option<Vec<u8>> = row.try_get("compiled_descriptor_json")?;
                let request: Vec<u8> = row.try_get("request_digest")?;
                let target: String = row.try_get("audience")?;
                if request.as_slice() != digest
                    || target != audience
                    || existing.as_deref().is_some_and(|value| value != descriptor)
                {
                    return Err(DispatchError::Conflict);
                }
            }
            sqlx::query("UPDATE elitea_runtime.sandbox_dispatches SET compiled_descriptor_json=$5 WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND activation_id=$4 AND compiled_descriptor_json IS NULL")
                .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution).bind(activation.as_slice()).bind(descriptor).execute(&mut *tx).await?;
            tx.commit().await?;
            Ok(())
        })
        .await
    }

    pub(crate) async fn pending(
        &self,
        scope: &DispatchScope,
    ) -> Result<Vec<PendingDispatch>, DispatchError> {
        let rows = sqlx::query("SELECT activation_id,request_digest,audience FROM elitea_runtime.sandbox_dispatches WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND generation=$4 AND NOT resolved ORDER BY activation_id LIMIT 32")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution).bind(scope.generation).fetch_all(&self.pool).await?;
        rows.into_iter()
            .map(|row| {
                let activation: Vec<u8> = row.try_get("activation_id")?;
                let digest: Vec<u8> = row.try_get("request_digest")?;
                Ok(PendingDispatch {
                    activation: activation.try_into().map_err(|_| DispatchError::Invalid)?,
                    digest: digest.try_into().map_err(|_| DispatchError::Invalid)?,
                    audience: row.try_get("audience")?,
                    descriptor: None,
                })
            })
            .collect()
    }

    pub(crate) fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    /// Commit before requesting a grant. Unknown submission outcomes keep this
    /// identity pending so cancellation can reach the original supervisor.
    pub(crate) async fn register(
        &self,
        scope: &DispatchScope,
        activation: &[u8; 32],
        digest: &[u8; 32],
        audience: &str,
    ) -> Result<(), DispatchError> {
        self.register_with(scope, activation, digest, audience, false)
            .await
    }

    /// Register before hydration: the identity is durable for a stop, but no
    /// submission has been sent. [`Self::mark_submission_started`] records the
    /// moment before the first submission, durably, ahead of the effect.
    pub(crate) async fn register_unsubmitted(
        &self,
        scope: &DispatchScope,
        activation: &[u8; 32],
        digest: &[u8; 32],
        audience: &str,
    ) -> Result<(), DispatchError> {
        self.register_with(scope, activation, digest, audience, true)
            .await
    }

    /// Record, before the first execute submission is sent, that one may now
    /// reach the supervisor. Idempotent; the flag never returns to pending.
    pub(crate) async fn mark_submission_started(
        &self,
        scope: &DispatchScope,
        activation: &[u8; 32],
        digest: &[u8; 32],
        audience: &str,
    ) -> Result<(), DispatchError> {
        let count = sqlx::query("UPDATE elitea_runtime.sandbox_dispatches SET submission_pending=FALSE WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND generation=$4 AND activation_id=$5 AND request_digest=$6 AND audience=$7")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution).bind(scope.generation)
            .bind(activation.as_slice()).bind(digest.as_slice()).bind(audience)
            .execute(&self.pool).await?.rows_affected();
        if count != 1 {
            return Err(DispatchError::Conflict);
        }
        Ok(())
    }

    async fn register_with(
        &self,
        scope: &DispatchScope,
        activation: &[u8; 32],
        digest: &[u8; 32],
        audience: &str,
        submission_pending: bool,
    ) -> Result<(), DispatchError> {
        if audience.is_empty()
            || audience.len() > 256
            || audience
                .chars()
                .any(|c| c.is_control() || c.is_whitespace())
        {
            return Err(DispatchError::Invalid);
        }
        if submission_pending {
            sqlx::query("INSERT INTO elitea_runtime.sandbox_dispatches (tenant_id,project_id,execution_id,generation,activation_id,request_digest,audience,submission_pending) VALUES ($1,$2,$3,$4,$5,$6,$7,TRUE) ON CONFLICT DO NOTHING")
                .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution).bind(scope.generation)
                .bind(activation.as_slice()).bind(digest.as_slice()).bind(audience)
                .execute(&self.pool).await?;
        } else {
            sqlx::query("INSERT INTO elitea_runtime.sandbox_dispatches (tenant_id,project_id,execution_id,generation,activation_id,request_digest,audience) VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING")
                .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution).bind(scope.generation)
                .bind(activation.as_slice()).bind(digest.as_slice()).bind(audience)
                .execute(&self.pool).await?;
        }
        let row = sqlx::query("SELECT request_digest,audience FROM elitea_runtime.sandbox_dispatches WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND generation=$4 AND activation_id=$5")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution).bind(scope.generation)
            .bind(activation.as_slice()).fetch_one(&self.pool).await?;
        let stored: Vec<u8> = row.try_get("request_digest")?;
        let target: String = row.try_get("audience")?;
        if stored != digest.as_slice() || target != audience {
            return Err(DispatchError::Conflict);
        }
        Ok(())
    }

    /// Only a confirmed terminal receipt resolves delivery; timeout does not.
    pub(crate) async fn resolve(
        &self,
        scope: &DispatchScope,
        activation: &[u8; 32],
        digest: &[u8; 32],
        audience: &str,
    ) -> Result<(), DispatchError> {
        let count = sqlx::query("UPDATE elitea_runtime.sandbox_dispatches SET resolved=TRUE WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND generation=$4 AND activation_id=$5 AND request_digest=$6 AND audience=$7")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution).bind(scope.generation)
            .bind(activation.as_slice()).bind(digest.as_slice()).bind(audience)
            .execute(&self.pool).await?.rows_affected();
        if count != 1 {
            return Err(DispatchError::Conflict);
        }
        Ok(())
    }
}

impl DispatchJournal {
    /// Keep the output a failed Code node ends its run with, so a restart
    /// before the run's terminal still has it (#2234). One row per run: a later
    /// failure of the same run replaces it, as the in-memory slot does. The
    /// text is already bounded (`protocol::terminal_detail::bounded`).
    pub(crate) async fn record_failure_detail(
        &self,
        scope: &DispatchScope,
        detail: &str,
    ) -> Result<(), DispatchError> {
        sqlx::query("INSERT INTO elitea_runtime.sandbox_run_failure_details (tenant_id,project_id,execution_id,generation,failure_detail) VALUES ($1,$2,$3,$4,$5) ON CONFLICT (tenant_id,project_id,execution_id,generation) DO UPDATE SET failure_detail=EXCLUDED.failure_detail, recorded_at=clock_timestamp()")
            .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution).bind(scope.generation)
            .bind(detail)
            .execute(&self.pool).await?;
        Ok(())
    }

    /// What [`Self::record_failure_detail`] kept for this run, if anything.
    pub(crate) async fn failure_detail(
        &self,
        scope: &DispatchScope,
    ) -> Result<Option<String>, DispatchError> {
        Ok(sqlx::query_scalar::<_, String>(
            "SELECT failure_detail FROM elitea_runtime.sandbox_run_failure_details WHERE tenant_id=$1 AND project_id=$2 AND execution_id=$3 AND generation=$4",
        )
        .bind(&scope.tenant).bind(scope.project.as_uuid()).bind(&scope.execution).bind(scope.generation)
        .fetch_optional(&self.pool).await?)
    }
}

#[async_trait::async_trait]
impl crate::protocol::terminal_detail::DurableDetail for DispatchJournal {
    async fn recall(
        &self,
        identity: &crate::protocol::elitea::runtime::v1::ExecutionIdentityV1,
    ) -> Option<String> {
        // The detail is a courtesy: a database that is unreachable, or one
        // Main has not migrated yet (it upgrades first, but be safe), leaves
        // the registered sentence alone.
        let scope = DispatchScope::from_identity(identity).ok()?;
        self.failure_detail(&scope).await.ok().flatten()
    }
}

pub(crate) struct BoundSandboxStop {
    delivery: std::sync::Arc<dyn SandboxStopDelivery>,
    authority: crate::protocol::control::SandboxStopAuthority,
}
impl BoundSandboxStop {
    pub(crate) fn new(
        delivery: std::sync::Arc<dyn SandboxStopDelivery>,
        authority: crate::protocol::control::SandboxStopAuthority,
    ) -> Self {
        Self {
            delivery,
            authority,
        }
    }
    pub(crate) async fn confirmed(&self) -> bool {
        match tokio::time::timeout(
            std::time::Duration::from_secs(10),
            self.delivery.stop(&self.authority),
        )
        .await
        {
            Ok(Ok(complete)) => complete,
            Ok(Err(error)) => {
                tracing::error!(error = %error, "sandbox stop delivery failed; execution cancellation remains pending");
                false
            }
            Err(_) => {
                tracing::warn!(
                    "sandbox stop delivery timed out; execution cancellation remains pending"
                );
                false
            }
        }
    }
}
