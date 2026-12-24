//! Import one verified dependency index while execution remains inert.
use super::{DependencyDelivery, DockerSupervisor, InertJob, LEASE_SECONDS, SupervisorError};
use crate::{
    protocol::sandbox_grant::AuthorizedJob,
    sandbox::{
        dependency_content::DependencyBundle,
        ledger::{JobLease, JobRecord, JobScope, LedgerError, Phase},
        request::PreparedJob,
    },
};
use std::time::Duration;

impl DockerSupervisor {
    /// Acknowledge one imported index with fresh content and execution authority.
    /// Ready permits submission to reconcile or dispatch the same immutable request.
    /// # Errors
    /// Returns invalid authority, capacity, lease fencing, persistence, content, or runtime errors.
    pub async fn hydrate_authorized(
        &self,
        authorization: &AuthorizedJob,
        request: &PreparedJob,
        delivery: DependencyDelivery<'_>,
        bundle: &DependencyBundle,
        index: u32,
    ) -> Result<bool, SupervisorError> {
        self.validate_execution(authorization, request, Some(delivery))?;
        let index = usize::try_from(index).map_err(|_| SupervisorError::Invalid)?;
        if !request.matches_bundle(bundle) || index > bundle.file_count() {
            return Err(SupervisorError::Invalid);
        }
        let scope = authorization.scope();
        let Some(_permit) = hydration_capacity(&self.capacity, self.ledger.read(scope)).await?
        else {
            // The exact job is dispatched or terminal. This reply permits
            // reconciliation, never hydration or another dispatch.
            return Ok(true);
        };
        if self.ledger.reserve(scope).await?.phase != Phase::Reserved {
            return Ok(true);
        }
        let lease = self.claim_indexed_transfer(scope).await?;
        // A concurrent owner can dispatch before this claim's authoritative observation.
        let outcome = if lease.observed_phase == Phase::Reserved {
            self.hydrate_owned(scope, &lease, request, delivery, bundle, index)
                .await
        } else {
            Ok(true)
        };
        // Unknown provisioning can still create a runtime after an early absence observation.
        // Preserve its lease until expiry. Confirmed runtime binding permits immediate handoff.
        if outcome.is_ok() || self.ledger.read(scope).await?.runtime_id.is_some() {
            self.release_failed_preparation(&lease).await?;
        }
        outcome
    }

    async fn hydrate_owned(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        request: &PreparedJob,
        delivery: DependencyDelivery<'_>,
        bundle: &DependencyBundle,
        index: usize,
    ) -> Result<bool, SupervisorError> {
        let hydration = async {
            if self.stop_if_requested(scope, lease).await?.is_some() {
                return Ok(true);
            }
            if self
                .expire_hydration_if_needed(scope, lease)
                .await?
                .is_some()
            {
                return Ok(true);
            }
            let manifest = request.manifest().map_err(|_| SupervisorError::Invalid)?;
            let is_skill_wheels = bundle.is_skill_wheels();
            if is_skill_wheels && let Some(expected) = self.native_platform.as_ref() {
                verify_skill_wheels_lock_platform(bundle, delivery, expected).await?;
            }
            let identity = match self
                .provision_inert(
                    scope,
                    lease,
                    &manifest,
                    is_skill_wheels.then_some(request),
                    is_skill_wheels.then_some(delivery),
                )
                .await?
            {
                InertJob::Ready(identity) => identity,
                InertJob::Stopped(_) => return Ok(true),
            };
            self.ledger.renew(lease, LEASE_SECONDS).await?;
            if self.stop_if_requested(scope, lease).await?.is_some() {
                return Ok(true);
            }
            if self
                .expire_hydration_if_needed(scope, lease)
                .await?
                .is_some()
            {
                return Ok(true);
            }
            if is_skill_wheels {
                // Verified `skill-wheels.tar` is unpacked and mounted read-only
                // atomically during `provision_inert`; no index-by-index upload applies.
                return Ok(true);
            }
            self.hydrate_index_owned(&identity, bundle, index, delivery)
                .await?;
            if self.stop_if_requested(scope, lease).await?.is_some() {
                return Ok(true);
            }
            if self
                .expire_hydration_if_needed(scope, lease)
                .await?
                .is_some()
            {
                return Ok(true);
            }
            Ok(index == bundle.file_count())
        };
        tokio::pin!(hydration);
        let mut heartbeat = tokio::time::interval(Duration::from_secs(20));
        heartbeat.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
        heartbeat.tick().await;
        loop {
            tokio::select! {
                result = &mut hydration => return result,
                _ = heartbeat.tick() => {
                    if self.stop_if_requested(scope, lease).await?.is_some() {
                        return Ok(true);
                    }
                    if self.expire_hydration_if_needed(scope, lease).await?.is_some() {
                        return Ok(true);
                    }
                    self.ledger.renew(lease, LEASE_SECONDS).await?;
                }
            }
        }
    }
}

async fn verify_skill_wheels_lock_platform(
    bundle: &DependencyBundle,
    delivery: DependencyDelivery<'_>,
    expected: &crate::sandbox::native_bundle::NativePlatform,
) -> Result<(), SupervisorError> {
    use tokio::io::AsyncReadExt as _;
    let lock_idx = bundle
        .files()
        .iter()
        .position(|f| f.name() == "elitea-python-lock.json")
        .ok_or(SupervisorError::Invalid)?;
    let (lock_stage, mut lock_file) = delivery
        .client
        .download_index(bundle, lock_idx, delivery.grant)
        .await?;
    let mut lock_bytes = Vec::new();
    let read_result = (&mut lock_file)
        .take(4 * 1024 * 1024 + 1)
        .read_to_end(&mut lock_bytes)
        .await;
    drop(lock_file);
    let _ = lock_stage.close();
    read_result.map_err(|_| SupervisorError::Receipt)?;
    if !crate::sandbox::dependency_cache::matches_lock_platform(&lock_bytes, expected) {
        return Err(SupervisorError::Invalid);
    }
    Ok(())
}

/// Read exact retained state before reserving another execution slot.
/// Missing and inert jobs retain the original capacity and claim path.
async fn hydration_capacity(
    capacity: &tokio::sync::Semaphore,
    existing: impl std::future::Future<Output = Result<JobRecord, LedgerError>>,
) -> Result<Option<tokio::sync::SemaphorePermit<'_>>, SupervisorError> {
    match existing.await {
        Ok(record) => match record.phase {
            Phase::Reserved => {}
            Phase::Dispatched
            | Phase::Completed
            | Phase::Failed
            | Phase::Cancelled
            | Phase::Uncertain => return Ok(None),
        },
        Err(LedgerError::Missing) => {}
        Err(error) => return Err(error.into()),
    }
    capacity
        .try_acquire()
        .map(Some)
        .map_err(|_| SupervisorError::Busy)
}

#[cfg(test)]
#[path = "docker_hydration_capacity_tests.rs"]
mod capacity_tests;

#[cfg(test)]
#[path = "docker_hydration_deadline_tests.rs"]
mod deadline_tests;
