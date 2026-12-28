//! Submit and reconcile durable jobs without restarting their containers.
#[path = "docker_preparation.rs"]
mod preparation;
pub use preparation::PreparationReconciliation;
#[path = "docker_code_platform_owner.rs"]
mod code_platform_owner;
#[path = "docker_code_recovery_cleanup.rs"]
mod code_recovery_cleanup;
#[path = "docker_compiled.rs"]
mod compiled;
#[path = "docker_dependency_delivery.rs"]
mod dependency_delivery;
#[path = "docker_hydration.rs"]
mod hydration;
#[path = "docker_runtime_cleanup.rs"]
mod runtime_cleanup;
pub(crate) use compiled::SnapshotReconciliation;

use super::{
    dependency_content::{DependencyBundle, DependencyContentClient, DependencyContentError},
    request::{Language, PreparedJob},
};
use crate::protocol::{
    elitea::runtime::v1::SignedSandboxJobGrantV1,
    sandbox_grant::{AuthorizedCancellation, AuthorizedContent, AuthorizedJob},
};
use crate::supervisor_metrics::{self, ProfileKind, StartFailure};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use super::runtime::CodeJobRuntime;
use tokio::sync::Semaphore;

use super::ledger::{
    JobLease, JobLedger, JobRecord, JobScope, LedgerError, Phase, WorkspaceRuntimeReceipt,
};
use runtime_cleanup::PendingRuntimeCleanups;

pub(crate) const LEASE_SECONDS: i32 = 60;
pub(crate) const HEARTBEAT_INTERVAL: Duration = Duration::from_secs(20);
const MAX_JOB_AGE_SECONDS: i64 = 3660;
const READINESS_SECONDS: i64 = 60;
// Largest admitted preparation timeout (3600) plus worker recovery allowance (90).
const MAX_HYDRATION_AGE_SECONDS: i64 = 3690;

/// Bound on concurrent frozen Cargo metadata lookups. A lookup is one read-only
/// GET of an immutable root, so it never competes with execution capacity.
pub(crate) const FROZEN_LOOKUP_CONCURRENCY: usize = 16;

pub struct DockerSupervisor {
    ledger: JobLedger,
    runtime: Box<dyn CodeJobRuntime>,
    owner: String,
    capacity: Semaphore,
    concurrency: usize,
    stop_capacity: Semaphore,
    lookup_capacity: Semaphore,
    admission_policy: Option<(String, Vec<Language>)>,
    preparation_policy: Option<String>,
    preparation_languages: Vec<Language>,
    native_platform: Option<super::native_bundle::NativePlatform>,
    compiled_profile: Option<std::sync::Arc<super::compiled_snapshot::SnapshotProfile>>,
    pending_cleanups: PendingRuntimeCleanups,
    skill_inputs: super::skill_script_runtime::SkillInputStaging,
    skill_outputs: super::skill_script_runtime::SkillOutputStaging,
}

/// Receipts contain untrusted code output. Graph state projection remains a
/// separate worker operation after reading the durable terminal receipt.
pub enum Reconciliation {
    NeedsDispatch,
    OwnedElsewhere,
    Terminal {
        record: JobRecord,
        cleanup_pending: bool,
    },
}

enum InertJob {
    Ready(adk_sandbox::workspace::docker::CodeJobIdentity),
    Stopped(Reconciliation),
}

/// Verified content authority belongs to the exact execution request and supervisor.
#[derive(Clone, Copy)]
pub struct DependencyDelivery<'a> {
    pub client: &'a DependencyContentClient,
    pub grant: &'a SignedSandboxJobGrantV1,
    pub authorization: &'a AuthorizedContent,
    pub bundle: &'a DependencyBundle,
}

#[derive(Debug, thiserror::Error)]
pub enum SupervisorError {
    #[error("sandbox supervisor capacity or identity is invalid")]
    Invalid,
    #[error("sandbox supervisor is at capacity; retry admission later")]
    Busy,
    #[error(transparent)]
    Ledger(#[from] LedgerError),
    #[error("sandbox runtime observation failed; the existing job must be reconciled")]
    Runtime(#[source] adk_sandbox::SandboxError),
    #[error("sandbox terminal receipt is invalid; completion remains unconfirmed")]
    Receipt,
    #[error(transparent)]
    Content(#[from] DependencyContentError),
}

impl DockerSupervisor {
    pub(crate) async fn register_code_intent(
        &self,
        scope: &JobScope,
        intent: &crate::protocol::sandbox_grant::AuthorizedCodeIntent,
        job: &PreparedJob,
    ) -> Result<(), LedgerError> {
        if self.admission_policy.is_none() {
            return Err(LedgerError::Invalid);
        }
        // Only actual Execute admission calls this. Historical unbound rows
        // cannot acquire whole-Code evidence after they have started.
        self.ledger.reserve(scope).await?;
        self.ledger.register_code_intent(scope, intent).await?;
        self.ledger
            .register_code_platform_binding(scope, intent, job)
            .await
    }
    pub(crate) async fn observe_code_owner(
        &self,
        authority: &crate::protocol::sandbox_grant::AuthorizedCodeRecovery,
    ) -> Result<super::ledger::CodeOwnerObservation, LedgerError> {
        self.ledger.observe_code_owner(authority).await
    }
    /// # Errors
    /// Returns `Invalid` for an invalid owner or concurrency bound.
    pub fn new(
        ledger: JobLedger,
        runtime: impl CodeJobRuntime + 'static,
        owner: String,
        concurrency: usize,
    ) -> Result<Self, SupervisorError> {
        Self::with_runtime(ledger, Box::new(runtime), owner, concurrency)
    }

    /// Select a deployment backend while retaining the same durable lifecycle.
    /// # Errors
    /// Returns `Invalid` for an invalid owner or concurrency bound.
    pub fn with_runtime(
        ledger: JobLedger,
        runtime: Box<dyn CodeJobRuntime>,
        owner: String,
        concurrency: usize,
    ) -> Result<Self, SupervisorError> {
        if concurrency == 0
            || concurrency > 1024
            || owner.is_empty()
            || owner.len() > 128
            || owner.contains('\0')
        {
            return Err(SupervisorError::Invalid);
        }
        let staging_root = super::skill_script_runtime::default_skill_staging_root(&owner);
        let skill_inputs =
            super::skill_script_runtime::SkillInputStaging::new(staging_root.join("in"))
                .map_err(|_| SupervisorError::Invalid)?;
        let skill_outputs =
            super::skill_script_runtime::SkillOutputStaging::new(staging_root.join("out"))
                .map_err(|_| SupervisorError::Invalid)?;
        Ok(Self {
            ledger,
            runtime,
            owner,
            capacity: Semaphore::new(concurrency),
            concurrency,
            stop_capacity: Semaphore::new(concurrency.min(16)),
            lookup_capacity: Semaphore::new(FROZEN_LOOKUP_CONCURRENCY),
            admission_policy: None,
            preparation_policy: None,
            preparation_languages: vec![Language::Python],
            native_platform: None,
            compiled_profile: None,
            pending_cleanups: PendingRuntimeCleanups::default(),
            skill_inputs,
            skill_outputs,
        })
    }

    pub(crate) fn stage_skill_chunk(
        &self,
        scope: &JobScope,
        chunk: &super::skill_script::SkillHydrationChunk,
        expected_sha256: &str,
        expected_size: u64,
    ) -> Result<bool, SupervisorError> {
        let identity = scope.runtime_identity()?;
        self.skill_inputs
            .stage_chunk(
                identity.job_key(),
                identity.request_digest(),
                chunk,
                expected_sha256,
                expected_size,
            )
            .map_err(|_| SupervisorError::Invalid)
    }

    pub(crate) async fn read_staged_skill_outputs(
        &self,
        scope: &JobScope,
    ) -> Result<
        Option<(
            String,
            Vec<(super::skill_script::InspectedOutputFile, Vec<u8>)>,
        )>,
        SupervisorError,
    > {
        use super::skill_script::{compute_output_manifest_sha256, parse_skill_receipt_value};
        let record = self.ledger.read(scope).await?;
        if record.phase != Phase::Completed {
            return Ok(None);
        }
        let receipt_bytes = record
            .result_json
            .as_deref()
            .ok_or(SupervisorError::Receipt)?
            .as_bytes();
        let Some(receipt) =
            parse_skill_receipt_value(receipt_bytes).map_err(|_| SupervisorError::Receipt)?
        else {
            return Ok(None);
        };
        if receipt.status != "completed" {
            return Ok(None);
        }
        let identity = scope.runtime_identity()?;
        if let Some(manifest) = self
            .skill_outputs
            .read_manifest(identity.job_key(), identity.request_digest())
            .map_err(|_| SupervisorError::Receipt)?
            && manifest.output_manifest_sha256 == receipt.output_manifest_sha256
        {
            let mut out = Vec::with_capacity(manifest.files.len());
            let mut cache_ok = true;
            for (idx, meta) in manifest.files.iter().enumerate() {
                if let Ok(bytes) = self.skill_outputs.read_file_verified(
                    identity.job_key(),
                    identity.request_digest(),
                    idx,
                    meta,
                ) {
                    out.push((meta.clone(), bytes));
                } else {
                    cache_ok = false;
                    break;
                }
            }
            if cache_ok {
                return Ok(Some((manifest.output_manifest_sha256, out)));
            }
        }
        if receipt.artifacts.is_empty() {
            let empty_sha =
                compute_output_manifest_sha256(&[]).map_err(|_| SupervisorError::Receipt)?;
            if empty_sha != receipt.output_manifest_sha256 {
                return Err(SupervisorError::Receipt);
            }
            return Ok(Some((receipt.output_manifest_sha256, Vec::new())));
        }
        let Some((manifest_sha, out)) = self.ledger.read_skill_outputs(scope).await? else {
            return Ok(None);
        };
        if manifest_sha != receipt.output_manifest_sha256 || out.len() != receipt.artifacts.len() {
            return Err(SupervisorError::Receipt);
        }
        Ok(Some((manifest_sha, out)))
    }

    pub(crate) fn configured_concurrency(&self) -> usize {
        self.concurrency
    }

    pub(crate) fn has_admission_policy(&self) -> bool {
        self.admission_policy.is_some()
    }

    /// Enable submission for one deployment-selected immutable policy revision.
    /// # Errors
    /// Returns `Invalid` for malformed or duplicate languages, a malformed revision,
    /// or a compilation policy inconsistent with the admitted languages.
    pub fn with_admission_policy(
        mut self,
        revision: String,
        languages: Vec<Language>,
    ) -> Result<Self, SupervisorError> {
        if self.preparation_policy.is_some()
            || languages.is_empty()
            || languages.len() > 4
            || languages
                .iter()
                .enumerate()
                .any(|(i, language)| languages[..i].contains(language))
            || (languages.contains(&Language::Rust) && languages != [Language::Rust])
            || self.runtime.code_compilation_enabled() != (languages == [Language::Rust])
        {
            return Err(SupervisorError::Invalid);
        }
        if revision.is_empty()
            || revision.len() > 128
            || !revision
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
        {
            return Err(SupervisorError::Invalid);
        }
        self.admission_policy = Some((revision, languages));
        Ok(self)
    }

    /// Bind supplied native dependencies (or optional Python wheel platform) to
    /// one deployment-selected platform.
    /// # Errors
    /// Returns `Invalid` for an unsupported platform, empty languages, or Python
    /// mixed with other languages.
    pub fn with_native_profile(
        mut self,
        platform: super::native_bundle::NativePlatform,
        languages: Vec<Language>,
    ) -> Result<Self, SupervisorError> {
        platform.validate().map_err(|_| SupervisorError::Invalid)?;
        if languages.is_empty()
            || (languages.contains(&Language::Python) && languages != [Language::Python])
        {
            return Err(SupervisorError::Invalid);
        }
        self.native_platform = Some(platform);
        if self.preparation_policy.is_some() {
            self.preparation_languages = languages;
        }
        Ok(self)
    }
    /// Submit only the exact request covered by a freshly verified grant.
    /// The grant's expiry gates admission, not the lifetime of an admitted job.
    /// # Errors
    /// Returns `Invalid` for an expired/mismatched grant or runtime policy,
    /// `Busy` for admission overload, or a persistence/runtime reconciliation error.
    pub async fn submit_authorized(
        &self,
        authorization: &AuthorizedJob,
        request: &PreparedJob,
    ) -> Result<Reconciliation, SupervisorError> {
        self.submit_authorized_with_dependencies(authorization, request, None)
            .await
    }

    /// Submit execution after verifying any content delivery authority for the same job.
    /// Dispatched jobs only reconcile their original runtime and never download again.
    /// # Errors
    /// Returns invalid authority, capacity, persistence, content, or runtime reconciliation errors.
    pub async fn submit_authorized_with_dependencies(
        &self,
        authorization: &AuthorizedJob,
        request: &PreparedJob,
        delivery: Option<DependencyDelivery<'_>>,
    ) -> Result<Reconciliation, SupervisorError> {
        let admitted = self
            .admit_execution(authorization, request, delivery)
            .await
            .inspect_err(|error| self.start_failed(error))?;
        let scope = authorization.scope();
        let (_permit, lease) = match admitted {
            // The permit is held while the terminal receipt is read, as
            // before admission moved out (the capacity bounds that work too).
            Admitted::Terminal(_permit, record) => return self.terminal(scope, record).await,
            Admitted::OwnedElsewhere => return Ok(Reconciliation::OwnedElsewhere),
            Admitted::Owned(permit, lease) => (permit, lease),
        };
        self.run_owned(scope, &lease, Some(request), delivery).await
    }

    /// Validate, take a capacity permit, reserve and claim the job.
    async fn admit_execution(
        &self,
        authorization: &AuthorizedJob,
        request: &PreparedJob,
        delivery: Option<DependencyDelivery<'_>>,
    ) -> Result<Admitted<'_>, SupervisorError> {
        self.validate_execution(authorization, request, delivery)?;
        let permit = self
            .capacity
            .try_acquire()
            .map_err(|_| SupervisorError::Busy)?;
        let scope = authorization.scope();
        let record = self.ledger.reserve(scope).await?;
        if !matches!(record.phase, Phase::Reserved | Phase::Dispatched) {
            return Ok(Admitted::Terminal(permit, record));
        }
        Ok(
            match self
                .ledger
                .claim(scope, self.owner.clone(), LEASE_SECONDS)
                .await?
            {
                Some(lease) => Admitted::Owned(permit, lease),
                None => Admitted::OwnedElsewhere,
            },
        )
    }

    /// The profile kind of this supervisor's series (ADR-0058 E8.19).
    pub(crate) fn profile_kind(&self) -> ProfileKind {
        if self.preparation_policy.is_some() {
            ProfileKind::Preparation
        } else {
            ProfileKind::Execution
        }
    }

    /// Count a sandbox start that failed with `error`.
    pub(crate) fn start_failed(&self, error: &SupervisorError) {
        supervisor_metrics::global().start_failed(self.profile_kind(), start_failure(error));
    }

    fn validate_execution(
        &self,
        authorization: &AuthorizedJob,
        request: &PreparedJob,
        delivery: Option<DependencyDelivery<'_>>,
    ) -> Result<(), SupervisorError> {
        let now = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .ok()
            .and_then(|time| i64::try_from(time.as_millis()).ok())
            .ok_or(SupervisorError::Invalid)?;
        if !authorization.permits(request, now)
            || !request.within_timeout(self.runtime.code_job_timeout())
        {
            return Err(SupervisorError::Invalid);
        }
        if !native_platform_permits(request, self.native_platform.as_ref()) {
            return Err(SupervisorError::Invalid);
        }
        if let Some(spec) = request.skill_script() {
            spec.validate().map_err(|_| SupervisorError::Invalid)?;
            let _ = super::skill_script::SkillScriptDockerPlan::for_spec(spec)
                .map_err(|_| SupervisorError::Invalid)?;
        }
        match (request.dependency_bundle_root(), delivery) {
            (Some(root), Some(content))
                if content.authorization.scope() == authorization.scope()
                    && content.authorization.valid_at(now)
                    && content.bundle.root() == root
                    && request.matches_bundle(content.bundle)
                    && preparation::content_root(content.authorization.root()) == root => {}
            (None, None) => {}
            _ => return Err(SupervisorError::Invalid),
        }
        if !self
            .admission_policy
            .as_ref()
            .is_some_and(|(policy, languages)| {
                request.matches_runtime(self.runtime.image_digest(), policy, languages)
            })
        {
            return Err(SupervisorError::Invalid);
        }
        Ok(())
    }

    /// Persist stop intent independently of dispatch capacity, then reconcile.
    /// # Errors
    /// Returns an expired grant, persistence, or runtime error.
    pub async fn cancel_authorized(
        &self,
        authorization: &AuthorizedCancellation,
    ) -> Result<Reconciliation, SupervisorError> {
        if !authorization.valid_at(chrono::Utc::now().timestamp_millis()) {
            return Err(SupervisorError::Invalid);
        }
        let scope = authorization.scope();
        let record = self.ledger.request_cancellation(scope, &self.owner).await?;
        if !matches!(record.phase, Phase::Reserved | Phase::Dispatched) {
            return self.terminal(scope, record).await;
        }
        // Stop admission has bounded capacity separate from occupied execution
        // slots. An authenticated stop fences dispatch without waiting its lease.
        let Ok(_permit) = self.stop_capacity.try_acquire() else {
            return Ok(Reconciliation::OwnedElsewhere);
        };
        let Some(lease) = self
            .ledger
            .claim_cancellation(scope, &self.owner, LEASE_SECONDS)
            .await?
        else {
            let record = self.ledger.read(scope).await?;
            if matches!(record.phase, Phase::Reserved | Phase::Dispatched) {
                return Ok(Reconciliation::OwnedElsewhere);
            }
            return self.terminal(scope, record).await;
        };
        self.run_owned(scope, &lease, None, None).await
    }

    /// Resume previously authorized stops after process loss, without a client retry.
    /// The stable deployment owner partitions discovery; leases still fence cleanup.
    /// # Errors
    /// Returns a persistence error while discovering the bounded batch.
    pub async fn reconcile_cancellations(&self) -> Result<(), SupervisorError> {
        for scope in self.ledger.pending_cancellations(&self.owner, 32).await? {
            match self.reconcile_dispatched(&scope).await {
                Ok(_) => {}
                Err(SupervisorError::Busy) => break,
                Err(error) => {
                    tracing::error!(error = %error, "sandbox stop remains pending; reconciliation will retry");
                }
            }
        }
        Ok(())
    }

    /// Reclaim expired inert execution allocations without a client retry.
    /// Stable owners partition discovery; preparation profiles keep their own deadline.
    /// # Errors
    /// Returns a persistence error while discovering the bounded batch.
    pub async fn reconcile_expired_hydrations(&self) -> Result<(), SupervisorError> {
        if self.preparation_policy.is_some() {
            return Ok(());
        }
        for scope in self
            .ledger
            .expired_hydrations(&self.owner, MAX_HYDRATION_AGE_SECONDS, 32)
            .await?
        {
            match self.reconcile_expired_hydration(&scope).await {
                Ok(()) => {}
                Err(SupervisorError::Busy) => break,
                Err(error) => {
                    tracing::error!(error = %error, "sandbox inert allocation expiry remains pending; reconciliation will retry");
                }
            }
        }
        Ok(())
    }

    async fn reconcile_expired_hydration(&self, scope: &JobScope) -> Result<(), SupervisorError> {
        let _permit = self
            .stop_capacity
            .try_acquire()
            .map_err(|_| SupervisorError::Busy)?;
        let Some(lease) = self
            .ledger
            .claim(scope, self.owner.clone(), LEASE_SECONDS)
            .await?
        else {
            return Ok(());
        };
        // Discovery can race with dispatch. A reclaimed dispatched lease grants no expiry.
        let outcome = if lease.observed_phase == Phase::Reserved {
            self.expire_hydration_if_needed(scope, &lease)
                .await
                .map(|_| ())
        } else {
            Ok(())
        };
        self.release_failed_preparation(&lease).await?;
        outcome
    }

    pub(super) async fn recover_cancellations(&self) {
        let mut interval = tokio::time::interval(Duration::from_secs(2));
        interval.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
        let mut tick: u64 = 0;
        loop {
            interval.tick().await;
            if let Err(error) = self.reconcile_cancellations().await {
                tracing::error!(error = %error, "sandbox pending stops could not be read; reconciliation will retry");
            }
            if let Err(error) = self.reconcile_expired_hydrations().await {
                tracing::error!(error = %error, "sandbox expired inert allocations could not be read; reconciliation will retry");
            }
            if let Err(error) = self.reconcile_code_no_effect_cleanup().await {
                tracing::error!(error = %error, "sandbox sealed no-effect allocations could not be read; cleanup will retry");
            }
            self.reconcile_stopped_runtime_cleanup_tick(tick).await;
            tick = tick.wrapping_add(1);
        }
    }

    /// Bounded admission prevents unbounded tasks waiting on the Docker daemon.
    /// Dropping this future leaves the runtime intact and ownership recoverable
    /// after lease expiry. No detached heartbeat survives the operation.
    /// # Errors
    /// Returns `Busy` on overload, or a ledger/runtime error requiring reconciliation.
    pub async fn reconcile_dispatched(
        &self,
        scope: &JobScope,
    ) -> Result<Reconciliation, SupervisorError> {
        let _permit = self
            .capacity
            .try_acquire()
            .map_err(|_| SupervisorError::Busy)?;
        let record = self.ledger.read(scope).await?;
        if self.preparation_policy.is_some() && !self.ledger.cancellation_requested(scope).await? {
            return Err(SupervisorError::Invalid);
        }
        match record.phase {
            Phase::Reserved if !self.ledger.cancellation_requested(scope).await? => {
                return Ok(Reconciliation::NeedsDispatch);
            }
            Phase::Reserved | Phase::Dispatched => {}
            _ => return self.terminal(scope, record).await,
        }
        let Some(lease) = self
            .ledger
            .claim(scope, self.owner.clone(), LEASE_SECONDS)
            .await?
        else {
            return Ok(Reconciliation::OwnedElsewhere);
        };
        // The claim is the authoritative phase observation, not the earlier read.
        if lease.observed_phase != Phase::Dispatched
            && !self.ledger.cancellation_requested(scope).await?
        {
            return Err(SupervisorError::Receipt);
        }
        self.run_owned(scope, &lease, None, None).await
    }

    async fn run_owned(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        request: Option<&PreparedJob>,
        delivery: Option<DependencyDelivery<'_>>,
    ) -> Result<Reconciliation, SupervisorError> {
        // ADR-0058 E8.19: a job this process owns is an active sandbox.
        let _active = supervisor_metrics::global().hold_active(self.profile_kind());
        let observe = async {
            if let Some(stopped) = self.stop_if_requested(scope, lease).await? {
                return Ok(stopped);
            }
            if lease.observed_phase == Phase::Reserved {
                let started = Instant::now();
                let start = self
                    .start_reserved(scope, lease, request, delivery)
                    .await
                    .inspect_err(|error| self.start_failed(error))?;
                if let Some(stopped) = start {
                    return Ok(stopped);
                }
                supervisor_metrics::global()
                    .sandbox_started(self.profile_kind(), started.elapsed());
            }
            let identity = self.bound_identity(scope).await?;
            let mut recover_signal = lease.observed_phase == Phase::Dispatched;
            loop {
                if let Some(stopped) = self.stop_if_requested(scope, lease).await? {
                    return Ok(stopped);
                }
                if let Some(bytes) = self
                    .runtime
                    .receipt(&identity)
                    .await
                    .map_err(SupervisorError::Runtime)?
                {
                    return self.persist_receipt(scope, lease, &bytes).await;
                }
                // Database time keeps the deadline stable across supervisor restarts.
                if self.ledger.execution_age_seconds(scope).await? >= MAX_JOB_AGE_SECONDS {
                    return self
                        .fail_expired_job(scope, lease, "sandbox.deadline_exceeded")
                        .await;
                }
                if recover_signal {
                    // The lease and durable dispatch authorize the existing
                    // runtime. PID 1 consumes its signal once; this never starts
                    // or recreates a container. Check receipt/deadline first.
                    self.ledger.renew(lease, LEASE_SECONDS).await?;
                    self.runtime
                        .dispatch(&identity)
                        .await
                        .inspect_err(|_| {
                            elitea_faults::fault!(
                                tracing::Level::ERROR,
                                code = elitea_faults::codes::SANDBOX_JOB_DISPATCH_FAILED,
                                event = "sandbox_job_dispatch_failed",
                                stage = "recover_signal",
                                runtime_id = identity.runtime_id().unwrap_or("")
                            );
                        })
                        .map_err(SupervisorError::Runtime)?;
                    recover_signal = false;
                }
                tokio::time::sleep(Duration::from_millis(500)).await;
            }
        };
        tokio::pin!(observe);
        let mut heartbeat = tokio::time::interval(HEARTBEAT_INTERVAL);
        heartbeat.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
        heartbeat.tick().await;
        loop {
            tokio::select! {
                result = &mut observe => return result,
                _ = heartbeat.tick() => {
                    if let Some(expired) = self.expire_hydration_if_needed(scope, lease).await? {
                        return Ok(expired);
                    }
                    self.ledger.renew(lease, LEASE_SECONDS).await?;
                }
            }
        }
    }

    /// Start a reserved job: provision, hydrate, mark it dispatched and
    /// dispatch it. `Some` is a job that stopped or expired before dispatch.
    async fn start_reserved(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        request: Option<&PreparedJob>,
        delivery: Option<DependencyDelivery<'_>>,
    ) -> Result<Option<Reconciliation>, SupervisorError> {
        let request = request.ok_or(SupervisorError::Invalid)?;
        if request.workspace().is_some() {
            self.require_workspace_ready(scope, request).await?;
        }
        if let Some(expired) = self.expire_hydration_if_needed(scope, lease).await? {
            return Ok(Some(expired));
        }
        let manifest = request.manifest().map_err(|_| SupervisorError::Invalid)?;
        let identity = match self
            .provision_inert(scope, lease, &manifest, Some(request), delivery)
            .await?
        {
            InertJob::Ready(identity) => identity,
            InertJob::Stopped(stopped) => return Ok(Some(stopped)),
        };
        self.hydrate_dependencies(scope, &identity, request, delivery)
            .await?;
        if let Some(stopped) = self.stop_if_requested(scope, lease).await? {
            return Ok(Some(stopped));
        }
        if let Some(expired) = self.expire_hydration_if_needed(scope, lease).await? {
            return Ok(Some(expired));
        }
        self.ledger.mark_dispatched(lease).await?;
        log_sandbox_container_dispatch(identity.runtime_id().unwrap_or(""));
        // Uncertain acknowledgement leaves the durable dispatched row;
        // recovery reads the existing runtime, never creates another one.
        self.runtime
            .dispatch(&identity)
            .await
            .inspect_err(|_| {
                elitea_faults::fault!(
                    tracing::Level::ERROR,
                    code = elitea_faults::codes::SANDBOX_JOB_DISPATCH_FAILED,
                    event = "sandbox_job_dispatch_failed",
                    stage = "initial_dispatch",
                    runtime_id = identity.runtime_id().unwrap_or("")
                );
            })
            .map_err(SupervisorError::Runtime)?;
        Ok(None)
    }

    async fn fail_expired_job(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        code: &'static str,
    ) -> Result<Reconciliation, SupervisorError> {
        self.ledger.renew(lease, LEASE_SECONDS).await?;
        self.runtime
            .terminate(&self.bound_identity(scope).await?)
            .await
            .map_err(SupervisorError::Runtime)?;
        let (phase, code) = if self.ledger.cancellation_requested(scope).await? {
            (Phase::Cancelled, "sandbox.cancelled")
        } else {
            elitea_faults::fault!(
                tracing::Level::ERROR,
                code = elitea_faults::codes::SANDBOX_JOB_FAILED,
                event = "sandbox_job_expired_failed",
                failure_code = code
            );
            (Phase::Failed, code)
        };
        self.ledger.finish(lease, phase, None, Some(code)).await?;
        self.terminal(scope, self.ledger.read(scope).await?).await
    }

    async fn expire_hydration_if_needed(
        &self,
        scope: &JobScope,
        lease: &JobLease,
    ) -> Result<Option<Reconciliation>, SupervisorError> {
        if self.preparation_policy.is_some() {
            return Ok(None);
        }
        let record = self.ledger.read(scope).await?;
        if record.phase != Phase::Reserved {
            return Ok(None);
        }
        if let Some(stopped) = self.stop_if_requested(scope, lease).await? {
            return Ok(Some(stopped));
        }
        if record.runtime_id.is_none()
            || self.ledger.hydration_age_seconds(scope).await? < MAX_HYDRATION_AGE_SECONDS
        {
            return Ok(None);
        }
        self.fail_expired_job(scope, lease, "sandbox.hydration_deadline_exceeded")
            .await
            .map(Some)
    }

    async fn await_prepared(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        identity: &adk_sandbox::workspace::docker::CodeJobIdentity,
    ) -> Result<Option<Reconciliation>, SupervisorError> {
        // An earlier provision request can still finish after its owner disconnects.
        // Retain that workspace while observing its original runtime.
        loop {
            if let Some(stopped) = self.stop_if_requested(scope, lease).await? {
                return Ok(Some(stopped));
            }
            if let Some(expired) = self.expire_hydration_if_needed(scope, lease).await? {
                return Ok(Some(expired));
            }
            if self
                .runtime
                .prepared(identity)
                .await
                .map_err(SupervisorError::Runtime)?
            {
                return Ok(None);
            }
            if self.ledger.readiness_age_seconds(scope).await? >= READINESS_SECONDS {
                return self
                    .fail_expired_job(scope, lease, "sandbox.preparation_incomplete")
                    .await
                    .map(Some);
            }
            tokio::time::sleep(Duration::from_millis(500)).await;
        }
    }

    async fn download_verified_skill_wheels(
        &self,
        scope: &JobScope,
        request: &PreparedJob,
        expected_root: Option<&str>,
        delivery: Option<DependencyDelivery<'_>>,
    ) -> Result<Option<Vec<u8>>, SupervisorError> {
        use tokio::io::AsyncReadExt as _;
        let Some(root) = expected_root else {
            return if delivery.is_none() && request.dependency_bundle_root().is_none() {
                Ok(None)
            } else {
                Err(SupervisorError::Invalid)
            };
        };
        let delivery = delivery.ok_or(SupervisorError::Invalid)?;
        if delivery.authorization.scope() != scope
            || !delivery
                .authorization
                .valid_at(chrono::Utc::now().timestamp_millis())
            || super::dependency_bundle::hex(delivery.authorization.root()) != root
            || delivery.bundle.root() != root
            || !request.matches_bundle(delivery.bundle)
            || !delivery.bundle.is_skill_wheels()
        {
            return Err(SupervisorError::Invalid);
        }
        let lock_idx = delivery
            .bundle
            .files()
            .iter()
            .position(|f| f.name() == "elitea-python-lock.json")
            .ok_or(SupervisorError::Invalid)?;
        let tar_idx = delivery
            .bundle
            .files()
            .iter()
            .position(|f| f.name() == "skill-wheels.tar")
            .ok_or(SupervisorError::Invalid)?;

        let (lock_stage, mut lock_file) = delivery
            .client
            .download_index(delivery.bundle, lock_idx, delivery.grant)
            .await?;
        let mut lock_bytes = Vec::new();
        (&mut lock_file)
            .take(4 * 1024 * 1024 + 1)
            .read_to_end(&mut lock_bytes)
            .await
            .map_err(|_| SupervisorError::Receipt)?;
        drop(lock_file);
        let _ = lock_stage.close();

        if let Some(expected) = self.native_platform.as_ref()
            && !super::dependency_cache::matches_lock_platform(&lock_bytes, expected)
        {
            return Err(SupervisorError::Invalid);
        }

        let (tar_stage, mut tar_file) = delivery
            .client
            .download_index(delivery.bundle, tar_idx, delivery.grant)
            .await?;
        let mut tar_bytes = Vec::new();
        (&mut tar_file)
            .take(128 * 1024 * 1024 + 1)
            .read_to_end(&mut tar_bytes)
            .await
            .map_err(|_| SupervisorError::Receipt)?;
        drop(tar_file);
        let _ = tar_stage.close();

        super::skill_script_runtime::verify_skill_wheels_tar_against_lock(&lock_bytes, &tar_bytes)
            .map_err(|_| SupervisorError::Invalid)?;
        Ok(Some(tar_bytes))
    }

    async fn provision_new_runtime(
        &self,
        scope: &JobScope,
        identity: &adk_sandbox::workspace::docker::CodeJobIdentity,
        manifest: &adk_sandbox::workspace::Manifest,
        request: Option<&PreparedJob>,
        delivery: Option<DependencyDelivery<'_>>,
    ) -> Result<(), SupervisorError> {
        if let Some(job) = request
            && let Some(spec) = job.skill_script()
        {
            let wheels_tar = self
                .download_verified_skill_wheels(
                    scope,
                    job,
                    spec.dependency_bundle_sha256.as_deref(),
                    delivery,
                )
                .await?;
            let (skill_tar, input_tar) = self
                .skill_inputs
                .build_skill_script_tars(identity.job_key(), identity.request_digest(), job, spec)
                .map_err(|_| SupervisorError::Invalid)?;
            self.runtime
                .prepare_skill_script(
                    identity,
                    manifest,
                    spec,
                    &skill_tar,
                    &input_tar,
                    wheels_tar.as_deref(),
                )
                .await
                .map_err(SupervisorError::Runtime)?;
            self.skill_inputs
                .cleanup_job(identity.job_key(), identity.request_digest());
        } else if let Some(job) = request
            && job.language() == Language::Python
            && super::preparation::is_native_python_policy(job.policy_revision())
            && job.dependency_bundle_root().is_some()
        {
            let wheels_tar = self
                .download_verified_skill_wheels(scope, job, job.dependency_bundle_root(), delivery)
                .await?
                .ok_or(SupervisorError::Invalid)?;
            self.runtime
                .prepare_with_wheels(identity, manifest, &wheels_tar)
                .await
                .map_err(SupervisorError::Runtime)?;
        } else {
            self.runtime
                .prepare(identity, manifest)
                .await
                .map_err(SupervisorError::Runtime)?;
        }
        Ok(())
    }

    async fn provision_inert(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        manifest: &adk_sandbox::workspace::Manifest,
        request: Option<&PreparedJob>,
        delivery: Option<DependencyDelivery<'_>>,
    ) -> Result<InertJob, SupervisorError> {
        let identity = self.bound_identity(scope).await?;
        if !self
            .runtime
            .exists(&identity)
            .await
            .map_err(SupervisorError::Runtime)?
        {
            if identity.runtime_id().is_some() {
                return Err(SupervisorError::Receipt);
            }
            self.provision_new_runtime(scope, &identity, manifest, request, delivery)
                .await?;
        }
        let runtime_id = self
            .runtime
            .instance(&identity)
            .await
            .map_err(SupervisorError::Runtime)?
            .ok_or(SupervisorError::Receipt)?;
        self.ledger.bind_runtime(lease, &runtime_id).await?;
        let identity = identity
            .with_runtime_id(runtime_id)
            .map_err(SupervisorError::Runtime)?;
        if let Some(launch) = self
            .ledger
            .code_platform_launch_for_admission(lease)
            .await?
        {
            if self.runtime.retained_code_platform_kind().is_none() || launch.len() > 4096 {
                return Err(SupervisorError::Invalid);
            }
            self.runtime
                .bind_code_platform_launch(&identity, &launch)
                .await
                .map_err(SupervisorError::Runtime)?;
            // Recheck the same live lease/cancel/phase after immutable inert binding.
            if self
                .ledger
                .code_platform_launch_for_admission(lease)
                .await?
                .as_deref()
                != Some(launch.as_slice())
            {
                return Err(SupervisorError::Receipt);
            }
        }
        match self.await_prepared(scope, lease, &identity).await? {
            Some(stopped) => Ok(InertJob::Stopped(stopped)),
            None => Ok(InertJob::Ready(identity)),
        }
    }

    async fn stop_if_requested(
        &self,
        scope: &JobScope,
        lease: &JobLease,
    ) -> Result<Option<Reconciliation>, SupervisorError> {
        if !self.ledger.cancellation_requested(scope).await? {
            return Ok(None);
        }
        // Keep the stop intent nonterminal until runtime termination is confirmed.
        // A crash at either boundary leaves the same job eligible for recovery.
        self.ledger.renew(lease, LEASE_SECONDS).await?;
        self.runtime
            .terminate(&self.bound_identity(scope).await?)
            .await
            .map_err(SupervisorError::Runtime)?;
        self.ledger
            .finish(lease, Phase::Cancelled, None, Some("sandbox.cancelled"))
            .await?;
        Ok(Some(
            self.terminal(scope, self.ledger.read(scope).await?).await?,
        ))
    }

    async fn persist_receipt(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        bytes: &[u8],
    ) -> Result<Reconciliation, SupervisorError> {
        let (phase, failure) = classify_receipt(bytes)?;
        let result = if phase == Phase::Completed {
            Some(std::str::from_utf8(bytes).map_err(|_| SupervisorError::Receipt)?)
        } else {
            None
        };
        if phase == Phase::Completed
            && let Some(terminal) = self
                .reconcile_skill_script_receipt(scope, lease, bytes)
                .await?
        {
            return Ok(terminal);
        }
        // A failed program's own stderr rides on the failed row so the tool
        // that asked for the run can show the model a compiler diagnostic or
        // an exception (#2223). Never part of `result`.
        let detail = if phase == Phase::Failed {
            elitea_faults::fault!(
                tracing::Level::ERROR,
                code = elitea_faults::codes::SANDBOX_JOB_FAILED,
                event = "sandbox_job_receipt_failed",
                failure_code = failure.unwrap_or("sandbox.code_failed")
            );
            failure_detail(bytes)
        } else {
            None
        };
        self.ledger
            .finish_with_detail(lease, phase, result, failure, detail.as_deref())
            .await?;
        self.terminal(scope, self.ledger.read(scope).await?).await
    }

    async fn reconcile_skill_script_receipt(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        bytes: &[u8],
    ) -> Result<Option<Reconciliation>, SupervisorError> {
        use super::skill_script::{ParsedSkillReceipt, parse_any_skill_receipt};
        let Some(parsed) = parse_any_skill_receipt(bytes).map_err(|_| SupervisorError::Receipt)?
        else {
            return Ok(None);
        };
        let identity = self.bound_identity(scope).await?;
        match parsed {
            ParsedSkillReceipt::Execution(exec) => {
                self.reconcile_execution_skill_receipt(scope, lease, &identity, &exec)
                    .await
            }
            ParsedSkillReceipt::Runner(runner) => self
                .reconcile_runner_skill_receipt(scope, lease, &identity, runner)
                .await
                .map(Some),
        }
    }

    async fn reconcile_execution_skill_receipt(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        identity: &adk_sandbox::workspace::docker::CodeJobIdentity,
        exec: &super::skill_script::SkillScriptExecutionReceipt,
    ) -> Result<Option<Reconciliation>, SupervisorError> {
        use super::skill_script::inspect_skill_output_tar;
        if exec.status != "completed" {
            return Ok(None);
        }
        let tar_bytes = self
            .runtime
            .export_skill_outputs(identity)
            .await
            .map_err(SupervisorError::Runtime)?;
        match inspect_skill_output_tar(&tar_bytes) {
            Ok((entries, inspected_manifest))
                if inspected_manifest == exec.output_manifest_sha256 =>
            {
                self.ledger
                    .stage_skill_outputs(lease, &inspected_manifest, &entries)
                    .await?;
                self.skill_outputs
                    .stage(
                        identity.job_key(),
                        identity.request_digest(),
                        &entries,
                        &inspected_manifest,
                    )
                    .map_err(|_| SupervisorError::Receipt)?;
                Ok(None)
            }
            Ok(_) => self
                .fail_skill_receipt(
                    scope,
                    lease,
                    "sandbox.output_manifest_mismatch",
                    "Skill output manifest digest did not match exported /workspace/out contents.",
                )
                .await
                .map(Some),
            Err(err) => self
                .fail_skill_receipt(
                    scope,
                    lease,
                    "sandbox.output_inspection_failed",
                    &format!("Skill output content inspection failed: {err}"),
                )
                .await
                .map(Some),
        }
    }

    async fn reconcile_runner_skill_receipt(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        identity: &adk_sandbox::workspace::docker::CodeJobIdentity,
        runner: super::skill_script::RunnerSkillScriptReceipt,
    ) -> Result<Reconciliation, SupervisorError> {
        let exported_tar = if runner.status == "completed" {
            Some(
                self.runtime
                    .export_skill_outputs(identity)
                    .await
                    .map_err(SupervisorError::Runtime)?,
            )
        } else {
            None
        };
        let normalized = match normalize_runner_skill_receipt(runner, exported_tar.as_deref())? {
            Ok(tuple) => tuple,
            Err((code, detail)) => {
                return self.fail_skill_receipt(scope, lease, code, &detail).await;
            }
        };
        if let Some((manifest_sha, entries)) = normalized.staged_outputs {
            self.ledger
                .stage_skill_outputs(lease, &manifest_sha, &entries)
                .await?;
            self.skill_outputs
                .stage(
                    identity.job_key(),
                    identity.request_digest(),
                    &entries,
                    &manifest_sha,
                )
                .map_err(|_| SupervisorError::Receipt)?;
        }
        self.ledger
            .finish_with_detail(
                lease,
                Phase::Completed,
                Some(&normalized.envelope),
                None,
                None,
            )
            .await?;
        self.terminal(scope, self.ledger.read(scope).await?).await
    }

    async fn fail_skill_receipt(
        &self,
        scope: &JobScope,
        lease: &JobLease,
        code: &'static str,
        detail: &str,
    ) -> Result<Reconciliation, SupervisorError> {
        self.ledger
            .finish_with_detail(lease, Phase::Failed, None, Some(code), Some(detail))
            .await?;
        self.terminal(scope, self.ledger.read(scope).await?).await
    }

    async fn bound_identity(
        &self,
        scope: &JobScope,
    ) -> Result<adk_sandbox::workspace::docker::CodeJobIdentity, SupervisorError> {
        let identity = scope.runtime_identity()?;
        match self.ledger.read(scope).await?.runtime_id {
            Some(runtime_id) => identity
                .with_runtime_id(runtime_id)
                .map_err(SupervisorError::Runtime),
            None => Ok(identity), // Compatibility for already dispatched Docker receipts.
        }
    }

    async fn terminal(
        &self,
        scope: &JobScope,
        record: JobRecord,
    ) -> Result<Reconciliation, SupervisorError> {
        // A durable receipt is sufficient for recovery even when cleanup fails.
        // Never force-remove a live workload or discard the persisted result.
        let identity = self.bound_identity(scope).await?;
        let workspace_receipt = self.ledger.terminal_workspace_runtime(scope).await?;
        let cleanup_pending = self
            .cleanup_runtime_target(&identity, workspace_receipt.as_ref())
            .await
            .is_err();
        if cleanup_pending {
            self.pending_cleanups.record_pending(
                scope.clone(),
                identity.clone(),
                workspace_receipt,
                tokio::time::Instant::now(),
            );
            tracing::warn!(
                operation = "sandbox.runtime_cleanup",
                job = ?identity,
                "Sandbox receipt is durable; stopped runtime cleanup needs retry"
            );
        } else {
            self.pending_cleanups.clear(scope);
            self.confirm_cleanup_best_effort(scope, &identity).await;
        }
        Ok(Reconciliation::Terminal {
            record,
            cleanup_pending,
        })
    }
}

struct NormalizedRunnerReceipt {
    envelope: String,
    staged_outputs: Option<(String, Vec<super::skill_script::InspectedOutputEntry>)>,
}

#[cfg(test)]
fn build_canonical_runner_envelope(
    runner: super::skill_script::RunnerSkillScriptReceipt,
    exported_tar: Option<&[u8]>,
    job_key: &str,
    request_digest: &str,
    skill_outputs: &super::skill_script_runtime::SkillOutputStaging,
) -> Result<Result<String, (&'static str, String)>, SupervisorError> {
    match normalize_runner_skill_receipt(runner, exported_tar)? {
        Ok(norm) => {
            if let Some((manifest_sha, entries)) = norm.staged_outputs {
                skill_outputs
                    .stage(job_key, request_digest, &entries, &manifest_sha)
                    .map_err(|_| SupervisorError::Receipt)?;
            }
            Ok(Ok(norm.envelope))
        }
        Err(err) => Ok(Err(err)),
    }
}

fn normalize_runner_skill_receipt(
    runner: super::skill_script::RunnerSkillScriptReceipt,
    exported_tar: Option<&[u8]>,
) -> Result<Result<NormalizedRunnerReceipt, (&'static str, String)>, SupervisorError> {
    use super::skill_script::{
        SKILL_SCRIPT_MAX_STDERR_SUMMARY_BYTES, SKILL_SCRIPT_MAX_STDOUT_SUMMARY_BYTES,
        SkillScriptExecutionReceipt, compute_output_manifest_sha256, inspect_skill_output_tar,
        redact_and_bound_output,
    };
    let (canonical, staged_outputs) = if runner.status == "completed" {
        let tar_bytes = exported_tar.ok_or(SupervisorError::Receipt)?;
        let (entries, inspected_manifest) = match inspect_skill_output_tar(tar_bytes) {
            Ok(tuple) => tuple,
            Err(err) => {
                return Ok(Err((
                    "sandbox.output_inspection_failed",
                    format!("Skill output content inspection failed: {err}"),
                )));
            }
        };
        if !runner_manifest_matches_entries(&runner.output_manifest, &entries) {
            return Ok(Err((
                "sandbox.output_manifest_mismatch",
                "Skill output manifest did not match exported /workspace/out contents.".to_owned(),
            )));
        }
        let artifacts = entries.iter().map(|e| e.file.clone()).collect();
        (
            SkillScriptExecutionReceipt {
                status: "completed".to_owned(),
                exit_code: runner.exit_code,
                duration_ms: runner.duration_ms,
                stdout_summary: redact_and_bound_output(
                    &runner.stdout,
                    SKILL_SCRIPT_MAX_STDOUT_SUMMARY_BYTES,
                ),
                stderr_summary: redact_and_bound_output(
                    &runner.stderr,
                    SKILL_SCRIPT_MAX_STDERR_SUMMARY_BYTES,
                ),
                output_manifest_sha256: inspected_manifest.clone(),
                artifacts,
            },
            Some((inspected_manifest, entries)),
        )
    } else {
        let empty_sha =
            compute_output_manifest_sha256(&[]).map_err(|_| SupervisorError::Receipt)?;
        (
            SkillScriptExecutionReceipt {
                status: runner.status,
                exit_code: runner.exit_code,
                duration_ms: runner.duration_ms,
                stdout_summary: redact_and_bound_output(
                    &runner.stdout,
                    SKILL_SCRIPT_MAX_STDOUT_SUMMARY_BYTES,
                ),
                stderr_summary: redact_and_bound_output(
                    &runner.stderr,
                    SKILL_SCRIPT_MAX_STDERR_SUMMARY_BYTES,
                ),
                output_manifest_sha256: empty_sha,
                artifacts: Vec::new(),
            },
            None,
        )
    };
    let inner_json = serde_json::to_string(&canonical).map_err(|_| SupervisorError::Receipt)?;
    let envelope = serde_json::to_string(&serde_json::json!({
        "revision": 1,
        "status": "completed",
        "exit_code": 0,
        "stdout": inner_json,
        "stderr": ""
    }))
    .map_err(|_| SupervisorError::Receipt)?;
    Ok(Ok(NormalizedRunnerReceipt {
        envelope,
        staged_outputs,
    }))
}

fn runner_manifest_matches_entries(
    runner_manifest: &[super::skill_script::RunnerOutputManifestItem],
    inspected: &[super::skill_script::InspectedOutputEntry],
) -> bool {
    if runner_manifest.len() != inspected.len() {
        return false;
    }
    let mut left: Vec<(&str, u64, &str)> = runner_manifest
        .iter()
        .map(|i| (i.path.as_str(), i.size_bytes, i.sha256.as_str()))
        .collect();
    left.sort_unstable();
    let mut right: Vec<(&str, u64, &str)> = inspected
        .iter()
        .map(|e| {
            (
                e.file.path.as_str(),
                e.file.size_bytes,
                e.file.sha256.as_str(),
            )
        })
        .collect();
    right.sort_unstable();
    left == right
}

fn native_platform_permits(
    request: &PreparedJob,
    platform: Option<&super::native_bundle::NativePlatform>,
) -> bool {
    request
        .native_dependencies()
        .is_none_or(|native| Some(&native.platform) == platform)
}

/// The most characters of a failed program's stderr kept on its receipt row.
/// The worker bounds what the model reads to the same count.
const FAILURE_DETAIL_CHARS: usize = 1_500;
const FAILURE_DETAIL_MARK: &str = "[earlier output truncated]\n";

/// The tail of the stderr of a run the PROGRAM failed (status `failed`: a
/// compile error, an uncaught exception, a panic, a non-zero exit). Any other
/// status already says why in its failure code, and its stderr is not the
/// program's diagnostic. The tail, not the head: a program prints its work
/// before it dies, and the error is the last thing it says. Control
/// characters are removed (ANSI escapes, NUL, which the column cannot hold),
/// the same text bound the model-facing tool applies to anything a program
/// prints. `None` when the program printed nothing.
fn failure_detail(bytes: &[u8]) -> Option<String> {
    let value: serde_json::Value = serde_json::from_slice(bytes).ok()?;
    if value.get("status")?.as_str()? != "failed" {
        return None;
    }
    let clean: String = value
        .get("stderr")?
        .as_str()?
        .chars()
        .filter(|c| !c.is_control() || matches!(c, '\n' | '\t'))
        .collect();
    let clean = clean.trim();
    let count = clean.chars().count();
    if count == 0 {
        return None;
    }
    if count <= FAILURE_DETAIL_CHARS {
        return Some(clean.to_owned());
    }
    let keep = FAILURE_DETAIL_CHARS - FAILURE_DETAIL_MARK.chars().count();
    let tail: String = clean.chars().skip(count - keep).collect();
    Some(format!("{FAILURE_DETAIL_MARK}{tail}"))
}

pub(crate) fn classify_receipt(
    bytes: &[u8],
) -> Result<(Phase, Option<&'static str>), SupervisorError> {
    if bytes.len() > 524_288 {
        return Ok((Phase::Failed, Some("sandbox.receipt_limit")));
    }
    let value: serde_json::Value =
        serde_json::from_slice(bytes).map_err(|_| SupervisorError::Receipt)?;
    let status = value
        .get("status")
        .and_then(serde_json::Value::as_str)
        .ok_or(SupervisorError::Receipt)?;
    if status == "completed" && value.get("output_manifest_sha256").is_some() {
        let receipt: super::skill_script::SkillScriptExecutionReceipt =
            serde_json::from_value(value.clone()).map_err(|_| SupervisorError::Receipt)?;
        receipt
            .validate_terminal()
            .map_err(|_| SupervisorError::Receipt)?;
    }
    Ok(match status {
        "completed" => (Phase::Completed, None),
        // A program the system call policy killed (#2381): the runner names
        // the signal on an otherwise ordinary failed receipt. Any other
        // signal, or none (a runner that predates the field), is the
        // program's own failure.
        "failed"
            if value.get("signal").and_then(serde_json::Value::as_i64)
                == Some(i64::from(super::runtime_loss::SIGSYS)) =>
        {
            (
                Phase::Failed,
                Some(super::runtime_loss::POLICY_KILL_FAILURE_CODE),
            )
        }
        "failed" => (Phase::Failed, Some("sandbox.code_failed")),
        // Synthesized by the runtime adapter from platform evidence only.
        super::runtime_loss::RECEIPT_STATUS => {
            (Phase::Failed, Some(super::runtime_loss::FAILURE_CODE))
        }
        "memory_limit" => (Phase::Failed, Some("sandbox.memory_limit")),
        "timeout" => (Phase::Failed, Some("sandbox.deadline_exceeded")),
        "output_limit" => (Phase::Failed, Some("sandbox.output_limit")),
        "capture_failed" => (Phase::Failed, Some("sandbox.capture_failed")),
        "launch_failed" => (Phase::Failed, Some("sandbox.launch_failed")),
        "invalid_request" => (Phase::Failed, Some("sandbox.invalid_request")),
        _ => return Err(SupervisorError::Receipt),
    })
}

/// The start failure reason of a supervisor error (ADR-0058 E8.19).
pub(crate) const fn start_failure(error: &SupervisorError) -> StartFailure {
    match error {
        SupervisorError::Invalid => StartFailure::Invalid,
        SupervisorError::Busy => StartFailure::Capacity,
        SupervisorError::Ledger(_) => StartFailure::Ledger,
        SupervisorError::Runtime(_) => StartFailure::Runtime,
        SupervisorError::Receipt => StartFailure::Other,
        SupervisorError::Content(_) => StartFailure::Content,
    }
}

/// An execution request's admission.
enum Admitted<'a> {
    /// The job already has a terminal receipt; the permit is held while it
    /// is answered.
    Terminal(tokio::sync::SemaphorePermit<'a>, JobRecord),
    /// Another supervisor holds the job's lease.
    OwnedElsewhere,
    /// This process owns the job, holding a capacity permit.
    Owned(tokio::sync::SemaphorePermit<'a>, JobLease),
}

#[cfg(test)]
#[path = "docker_deadline_tests.rs"]
mod deadline_tests;

#[cfg(test)]
mod tests {
    use super::*;

    fn failed_receipt(stderr: &str) -> Vec<u8> {
        serde_json::to_vec(&serde_json::json!({
            "revision": 1, "status": "failed", "exit_code": 1, "stdout": "", "stderr": stderr
        }))
        .unwrap()
    }

    #[test]
    fn a_failed_programs_stderr_is_kept_for_the_model() {
        let diagnostic = "error[E0308]: mismatched types\n --> src/lib.rs:3:18";
        assert_eq!(
            failure_detail(&failed_receipt(diagnostic)).as_deref(),
            Some(diagnostic)
        );
        assert_eq!(failure_detail(&failed_receipt("  \n ")), None);
    }

    #[test]
    fn only_the_programs_own_failure_carries_detail() {
        for status in ["timeout", "memory_limit", "output_limit", "launch_failed"] {
            let receipt = serde_json::to_vec(&serde_json::json!({
                "revision": 1, "status": status, "exit_code": 1, "stdout": "", "stderr": "noise"
            }))
            .unwrap();
            assert_eq!(failure_detail(&receipt), None, "{status}");
        }
        let completed = serde_json::to_vec(&serde_json::json!({
            "revision": 1, "status": "completed", "exit_code": 0, "stdout": "{}", "stderr": "printed"
        }))
        .unwrap();
        assert_eq!(failure_detail(&completed), None);
        assert_eq!(failure_detail(b"not json"), None);
    }

    #[test]
    fn the_detail_is_the_bounded_tail_without_control_characters() {
        let long = format!("{}THE-ERROR", "x".repeat(10_000));
        let kept = failure_detail(&failed_receipt(&long)).unwrap();
        assert_eq!(kept.chars().count(), FAILURE_DETAIL_CHARS);
        assert!(kept.starts_with(FAILURE_DETAIL_MARK));
        assert!(kept.ends_with("THE-ERROR"));
        let noisy = failed_receipt("\u{1b}[31merror\u{1b}[0m\0 bad\r\nnext\tline");
        assert_eq!(
            failure_detail(&noisy).as_deref(),
            Some("[31merror[0m bad\nnext\tline")
        );
    }

    #[test]
    fn native_platform_admission_keeps_plain_rust_and_rejects_unbound_native_jobs() {
        use crate::sandbox::{
            dependency_bundle::hex,
            native_bundle::{NativeKind, NativePlatform},
            request::NativeDependencies,
        };
        let platform = NativePlatform {
            os: "linux".into(),
            arch: "arm64".into(),
            abi: "gnu".into(),
        };
        let other = NativePlatform {
            arch: "amd64".into(),
            ..platform.clone()
        };
        let plain = PreparedJob::new(
            Language::Rust,
            "pub fn main() {}".into(),
            std::collections::BTreeMap::new(),
            format!("sha256:{}", "a".repeat(64)),
            "rust-offline-v2".into(),
            30,
        )
        .unwrap();
        assert!(native_platform_permits(&plain, None));
        assert!(native_platform_permits(&plain, Some(&platform)));
        let declaration = "[dependencies]\n";
        let native = plain
            .with_native_dependency_bundle(
                "b".repeat(64),
                NativeDependencies {
                    kind: NativeKind::Cargo,
                    platform: platform.clone(),
                    preparation_sha256: "c".repeat(64),
                    source_sha256: hex(ring::digest::digest(
                        &ring::digest::SHA256,
                        declaration.as_bytes(),
                    )
                    .as_ref()),
                    dependencies_toml: Some(declaration.into()),
                    dependencies_manifest: None,
                },
            )
            .unwrap();
        assert!(native_platform_permits(&native, Some(&platform)));
        assert!(!native_platform_permits(&native, Some(&other)));
        assert!(!native_platform_permits(&native, None));
    }

    #[test]
    fn terminal_failures_do_not_become_successful_graph_results() {
        assert_eq!(
            classify_receipt(br#"{"status":"completed"}"#).unwrap(),
            (Phase::Completed, None)
        );
        assert_eq!(
            classify_receipt(br#"{"status":"failed"}"#).unwrap(),
            (Phase::Failed, Some("sandbox.code_failed"))
        );
        assert_eq!(
            classify_receipt(br#"{"status":"runtime_lost"}"#).unwrap(),
            (Phase::Failed, Some("sandbox.runtime_lost"))
        );
        assert_eq!(
            classify_receipt(br#"{"status":"output_limit"}"#).unwrap(),
            (Phase::Failed, Some("sandbox.output_limit"))
        );
        assert_eq!(
            classify_receipt(br#"{"status":"memory_limit"}"#).unwrap(),
            (Phase::Failed, Some("sandbox.memory_limit"))
        );
        assert!(classify_receipt(br#"{"status":"unknown"}"#).is_err());
    }

    /// ADR-0058 E3.9 (#2381): SIGSYS on a failed receipt is a policy kill;
    /// another signal, no signal, and the receipt shape before the field
    /// existed stay the program's own failure.
    #[test]
    fn a_sigsys_receipt_is_a_policy_kill_and_nothing_else_is() {
        let classify = |receipt: &str| classify_receipt(receipt.as_bytes()).unwrap();
        assert_eq!(
            classify(
                r#"{"revision":1,"status":"failed","exit_code":null,"signal":31,"stdout":"","stderr":""}"#
            ),
            (Phase::Failed, Some("sandbox.policy_kill"))
        );
        for receipt in [
            r#"{"revision":1,"status":"failed","exit_code":null,"signal":9,"stdout":"","stderr":""}"#,
            r#"{"revision":1,"status":"failed","exit_code":1,"stdout":"","stderr":"Error"}"#,
            r#"{"revision":1,"status":"failed","exit_code":159,"stdout":"","stderr":""}"#,
            r#"{"revision":1,"status":"failed","exit_code":null,"signal":"31","stdout":"","stderr":""}"#,
        ] {
            assert_eq!(
                classify(receipt),
                (Phase::Failed, Some("sandbox.code_failed")),
                "{receipt}"
            );
        }
        // Only a failed receipt is read for the signal.
        assert_eq!(
            classify(
                r#"{"revision":1,"status":"timeout","exit_code":null,"signal":31,"stdout":"","stderr":""}"#
            ),
            (Phase::Failed, Some("sandbox.deadline_exceeded"))
        );
        assert_eq!(
            classify(
                r#"{"revision":1,"status":"memory_limit","exit_code":null,"signal":31,"stdout":"","stderr":""}"#
            ),
            (Phase::Failed, Some("sandbox.memory_limit"))
        );
        let envelope = crate::sandbox::runtime_loss::policy_kill_envelope(Some(159)).unwrap();
        assert_eq!(
            classify_receipt(&envelope).unwrap(),
            (Phase::Failed, Some("sandbox.policy_kill"))
        );
        assert!(classify_receipt(b"not-json").is_err());
    }

    #[test]
    fn oversized_receipt_is_rejected_without_truncating_json() {
        assert_eq!(
            classify_receipt(&vec![b' '; 524_289]).unwrap(),
            (Phase::Failed, Some("sandbox.receipt_limit"))
        );
    }

    #[test]
    fn skill_script_receipt_validation_checks_output_manifest_digest() {
        let artifacts = vec![crate::sandbox::skill_script::InspectedOutputFile {
            path: "out.csv".into(),
            mime_type: "text/csv".into(),
            size_bytes: 7,
            sha256: "b".repeat(64),
            kind: "document".into(),
        }];
        let manifest_sha256 =
            crate::sandbox::skill_script::compute_output_manifest_sha256(&artifacts).unwrap();
        let receipt = crate::sandbox::skill_script::SkillScriptExecutionReceipt {
            status: "completed".into(),
            exit_code: 0,
            duration_ms: 42,
            output_manifest_sha256: manifest_sha256,
            stdout_summary: "ok".into(),
            stderr_summary: String::new(),
            artifacts,
        };
        let bytes = serde_json::to_vec(&receipt).unwrap();
        assert_eq!(classify_receipt(&bytes).unwrap(), (Phase::Completed, None));

        let bad = serde_json::json!({
            "status": "completed",
            "exit_code": 0,
            "duration_ms": 42,
            "output_manifest_sha256": "b".repeat(64),
            "stdout_summary": "",
            "stderr_summary": "",
            "artifacts": [{
                "path": "out.csv",
                "mime_type": "text/csv",
                "size_bytes": 7,
                "sha256": "c".repeat(64),
                "kind": "document"
            }]
        });
        assert!(classify_receipt(&serde_json::to_vec(&bad).unwrap()).is_err());
    }

    #[test]
    fn runner_skill_script_receipt_reconciles_completed_and_rejects_mismatch() {
        use crate::sandbox::skill_script::{
            ParsedSkillReceipt, RunnerOutputManifestItem, RunnerSkillScriptReceipt,
            inspect_single_output_bytes, parse_any_skill_receipt, parse_skill_receipt_value,
        };
        use crate::sandbox::skill_script_runtime::SkillOutputStaging;

        let temp = tempfile::tempdir().unwrap();
        let staging = SkillOutputStaging::new(temp.path().join("out")).unwrap();
        let job_key = "a".repeat(64);
        let req_digest = "b".repeat(64);
        let csv_bytes = b"col1,col2\n1,2\n";
        let csv_sha = inspect_single_output_bytes("reports/summary.csv", csv_bytes.to_vec())
            .unwrap()
            .file
            .sha256;

        let mut tar_builder = tar::Builder::new(Vec::new());
        let mut hdr = tar::Header::new_gnu();
        hdr.set_entry_type(tar::EntryType::Regular);
        hdr.set_size(csv_bytes.len() as u64);
        hdr.set_mode(0o644);
        hdr.set_cksum();
        tar_builder
            .append_data(&mut hdr, "out/reports/summary.csv", &csv_bytes[..])
            .unwrap();
        let out_tar = tar_builder.into_inner().unwrap();

        let inner_completed = RunnerSkillScriptReceipt {
            revision: 1,
            status: "completed".into(),
            exit_code: 0,
            duration_ms: 42,
            stdout: "generated 1 row\n".into(),
            stderr: String::new(),
            output_manifest: vec![RunnerOutputManifestItem {
                path: "reports/summary.csv".into(),
                size_bytes: csv_bytes.len() as u64,
                sha256: csv_sha,
            }],
        };
        let pid1_completed = serde_json::to_vec(&serde_json::json!({
            "revision": 1,
            "status": "completed",
            "exit_code": 0,
            "stdout": serde_json::to_string(&inner_completed).unwrap(),
            "stderr": ""
        }))
        .unwrap();

        let ParsedSkillReceipt::Runner(parsed_runner) =
            parse_any_skill_receipt(&pid1_completed).unwrap().unwrap()
        else {
            panic!("expected runner skill receipt");
        };
        let envelope = build_canonical_runner_envelope(
            parsed_runner,
            Some(&out_tar),
            &job_key,
            &req_digest,
            &staging,
        )
        .unwrap()
        .expect("completed runner receipt should reconcile");
        assert_eq!(
            classify_receipt(envelope.as_bytes()).unwrap(),
            (Phase::Completed, None)
        );
        let decoded = parse_skill_receipt_value(envelope.as_bytes())
            .unwrap()
            .expect("canonical SkillScriptExecutionReceipt should decode");
        assert_eq!(decoded.status, "completed");
        assert_eq!(decoded.artifacts.len(), 1);
        assert_eq!(decoded.artifacts[0].path, "reports/summary.csv");
        let loaded = staging
            .read_manifest(&job_key, &req_digest)
            .unwrap()
            .unwrap();
        assert_eq!(
            loaded.output_manifest_sha256,
            decoded.output_manifest_sha256
        );
        assert_eq!(
            staging
                .read_file_verified(&job_key, &req_digest, 0, &loaded.files[0])
                .unwrap(),
            csv_bytes
        );

        let ParsedSkillReceipt::Runner(parsed_mismatch) =
            parse_any_skill_receipt(&pid1_completed).unwrap().unwrap()
        else {
            panic!("expected runner skill receipt");
        };
        let empty_tar = tar::Builder::new(Vec::new()).into_inner().unwrap();
        let mismatch = build_canonical_runner_envelope(
            parsed_mismatch,
            Some(&empty_tar),
            &job_key,
            &req_digest,
            &staging,
        )
        .unwrap()
        .unwrap_err();
        assert_eq!(mismatch.0, "sandbox.output_manifest_mismatch");
    }

    #[test]
    fn runner_skill_script_receipt_preserves_failure_and_timeout_statuses() {
        use crate::sandbox::skill_script::{
            ParsedSkillReceipt, RunnerSkillScriptReceipt, parse_any_skill_receipt,
            parse_skill_receipt_value,
        };
        use crate::sandbox::skill_script_runtime::SkillOutputStaging;

        let temp = tempfile::tempdir().unwrap();
        let staging = SkillOutputStaging::new(temp.path().join("out")).unwrap();
        let job_key = "a".repeat(64);
        let req_digest = "b".repeat(64);

        for (status, exit_code, stderr_text) in [
            ("failed", 2, "Traceback: sk-secret-token-value-1234567890"),
            ("timeout", 124, "timed out after 15s"),
        ] {
            let inner = RunnerSkillScriptReceipt {
                revision: 1,
                status: status.into(),
                exit_code,
                duration_ms: 150,
                stdout: String::new(),
                stderr: stderr_text.into(),
                output_manifest: Vec::new(),
            };
            let pid1 = serde_json::to_vec(&serde_json::json!({
                "revision": 1,
                "status": "completed",
                "exit_code": 0,
                "stdout": serde_json::to_string(&inner).unwrap(),
                "stderr": ""
            }))
            .unwrap();
            let ParsedSkillReceipt::Runner(parsed) =
                parse_any_skill_receipt(&pid1).unwrap().unwrap()
            else {
                panic!("expected runner receipt for {status}");
            };
            let env =
                build_canonical_runner_envelope(parsed, None, &job_key, &req_digest, &staging)
                    .unwrap()
                    .expect("failed/timeout runner receipt should normalize without tar harvest");
            let canonical = parse_skill_receipt_value(env.as_bytes()).unwrap().unwrap();
            assert_eq!(canonical.status, status);
            assert_eq!(canonical.exit_code, exit_code);
            assert_eq!(canonical.artifacts.len(), 0);
            assert!(!canonical.stderr_summary.contains("sk-secret-token-value"));
        }
    }

    struct NoopRuntime;
    #[async_trait::async_trait]
    impl CodeJobRuntime for NoopRuntime {
        fn image_digest(&self) -> &'static str {
            "unused"
        }
        fn code_compilation_enabled(&self) -> bool {
            false
        }
        fn code_job_timeout(&self) -> Duration {
            Duration::from_secs(30)
        }
        async fn instance(
            &self,
            _: &adk_sandbox::workspace::docker::CodeJobIdentity,
        ) -> Result<Option<String>, adk_sandbox::SandboxError> {
            Err(adk_sandbox::SandboxError::ExecutionFailed("unused".into()))
        }
        async fn exists(
            &self,
            _: &adk_sandbox::workspace::docker::CodeJobIdentity,
        ) -> Result<bool, adk_sandbox::SandboxError> {
            Err(adk_sandbox::SandboxError::ExecutionFailed("unused".into()))
        }
        async fn prepare(
            &self,
            _: &adk_sandbox::workspace::docker::CodeJobIdentity,
            _: &adk_sandbox::workspace::Manifest,
        ) -> Result<(), adk_sandbox::SandboxError> {
            Err(adk_sandbox::SandboxError::ExecutionFailed("unused".into()))
        }
        async fn prepared(
            &self,
            _: &adk_sandbox::workspace::docker::CodeJobIdentity,
        ) -> Result<bool, adk_sandbox::SandboxError> {
            Err(adk_sandbox::SandboxError::ExecutionFailed("unused".into()))
        }
        async fn dispatch(
            &self,
            _: &adk_sandbox::workspace::docker::CodeJobIdentity,
        ) -> Result<(), adk_sandbox::SandboxError> {
            Err(adk_sandbox::SandboxError::ExecutionFailed("unused".into()))
        }
        async fn receipt(
            &self,
            _: &adk_sandbox::workspace::docker::CodeJobIdentity,
        ) -> Result<Option<Vec<u8>>, adk_sandbox::SandboxError> {
            Err(adk_sandbox::SandboxError::ExecutionFailed("unused".into()))
        }
        async fn terminate(
            &self,
            _: &adk_sandbox::workspace::docker::CodeJobIdentity,
        ) -> Result<(), adk_sandbox::SandboxError> {
            Err(adk_sandbox::SandboxError::ExecutionFailed("unused".into()))
        }
        async fn cleanup(
            &self,
            _: &adk_sandbox::workspace::docker::CodeJobIdentity,
        ) -> Result<(), adk_sandbox::SandboxError> {
            Err(adk_sandbox::SandboxError::ExecutionFailed("unused".into()))
        }
    }

    struct FixtureKeys([u8; 32]);
    impl crate::protocol::command::Ed25519PublicKeyResolver for FixtureKeys {
        fn resolve_ed25519_public_key(&self, key_id: &str) -> Option<[u8; 32]> {
            (key_id == "key-1").then_some(self.0)
        }
    }

    #[derive(Clone)]
    struct WheelsFetchService {
        files: std::sync::Arc<std::collections::HashMap<String, Vec<u8>>>,
        fetched: std::sync::Arc<std::sync::Mutex<Vec<String>>>,
    }
    impl tonic::server::NamedService for WheelsFetchService {
        const NAME: &'static str = "elitea.runtime.v1.RuntimeContentService";
    }
    impl
        tonic::server::ServerStreamingService<
            crate::protocol::elitea::runtime::v1::FetchSandboxBundleFileRequestV1,
        > for WheelsFetchService
    {
        type Response = crate::protocol::elitea::runtime::v1::FetchSandboxBundleFileResponseV1;
        type ResponseStream =
            tokio_stream::Iter<std::vec::IntoIter<Result<Self::Response, tonic::Status>>>;
        type Future =
            std::future::Ready<Result<tonic::Response<Self::ResponseStream>, tonic::Status>>;

        fn call(
            &mut self,
            request: tonic::Request<
                crate::protocol::elitea::runtime::v1::FetchSandboxBundleFileRequestV1,
            >,
        ) -> Self::Future {
            use crate::protocol::elitea::runtime::v1::{
                FetchSandboxBundleFileResponseV1, SandboxContentFileHeaderV1,
                fetch_sandbox_bundle_file_response_v1::Part,
            };
            let name = request.into_inner().name;
            self.fetched.lock().unwrap().push(name.clone());
            let Some(bytes) = self.files.get(&name).cloned() else {
                return std::future::ready(Err(tonic::Status::not_found("missing fixture file")));
            };
            let sha = ring::digest::digest(&ring::digest::SHA256, &bytes)
                .as_ref()
                .to_vec();
            let header = FetchSandboxBundleFileResponseV1 {
                part: Some(Part::Header(SandboxContentFileHeaderV1 {
                    length: bytes.len() as u64,
                    sha256: sha,
                })),
            };
            let chunk = FetchSandboxBundleFileResponseV1 {
                part: Some(Part::Chunk(bytes)),
            };
            std::future::ready(Ok(tonic::Response::new(tokio_stream::iter(vec![
                Ok(header),
                Ok(chunk),
            ]))))
        }
    }
    impl tower::Service<http::Request<tonic::body::Body>> for WheelsFetchService {
        type Response = http::Response<tonic::body::Body>;
        type Error = std::convert::Infallible;
        type Future = std::pin::Pin<
            Box<dyn std::future::Future<Output = Result<Self::Response, Self::Error>> + Send>,
        >;

        fn poll_ready(
            &mut self,
            _cx: &mut std::task::Context<'_>,
        ) -> std::task::Poll<Result<(), Self::Error>> {
            std::task::Poll::Ready(Ok(()))
        }

        fn call(&mut self, req: http::Request<tonic::body::Body>) -> Self::Future {
            let svc = self.clone();
            Box::pin(async move {
                let mut grpc = tonic::server::Grpc::new(tonic_prost::ProstCodec::default());
                Ok(grpc.server_streaming(svc, req).await)
            })
        }
    }

    fn build_wheels_case(
        platform_field: Option<serde_json::Value>,
    ) -> (Vec<u8>, Vec<u8>, DependencyBundle, String) {
        use crate::sandbox::dependency_bundle::{
            BundleContent, DependencyBundleFile, SKILL_WHEELS_RUNTIME, hex,
        };
        use ring::digest;
        let pkg = b"VALUE = 1\n";
        let wheel_entries = vec![serde_json::json!({
            "bytes": pkg.len(),
            "path": "pkg/__init__.py",
            "sha256": hex(digest::digest(&digest::SHA256, pkg).as_ref()),
        })];
        let reqs = vec!["pkg".to_owned()];
        let inner_canonical = serde_json::to_vec(&serde_json::json!({
            "files": wheel_entries,
            "requirements": reqs,
            "revision": 1,
            "runtime": SKILL_WHEELS_RUNTIME,
        }))
        .unwrap();
        let inner_digest = hex(digest::digest(&digest::SHA256, &inner_canonical).as_ref());
        let mut lock_obj = serde_json::json!({
            "dependency_bundle_sha256": inner_digest,
            "files": wheel_entries,
            "requirements": reqs,
            "revision": 1,
            "runtime": SKILL_WHEELS_RUNTIME,
        });
        if let Some(val) = platform_field {
            lock_obj["platform"] = val;
        }
        let lock_bytes = serde_json::to_vec(&lock_obj).unwrap();
        let mut tar_bytes = Vec::new();
        {
            let mut builder = tar::Builder::new(&mut tar_bytes);
            for (name, data) in [
                ("bundle.json", lock_bytes.as_slice()),
                ("pkg/__init__.py", &pkg[..]),
            ] {
                let mut hdr = tar::Header::new_gnu();
                hdr.set_entry_type(tar::EntryType::Regular);
                hdr.set_size(data.len() as u64);
                hdr.set_mode(0o644);
                builder.append_data(&mut hdr, name, data).unwrap();
            }
            builder.finish().unwrap();
        }
        let bundle_files = vec![
            DependencyBundleFile {
                name: "elitea-python-lock.json".into(),
                bytes: lock_bytes.len() as u64,
                sha256: hex(digest::digest(&digest::SHA256, &lock_bytes).as_ref()),
            },
            DependencyBundleFile {
                name: "skill-wheels.tar".into(),
                bytes: tar_bytes.len() as u64,
                sha256: hex(digest::digest(&digest::SHA256, &tar_bytes).as_ref()),
            },
        ];
        let native = serde_json::to_vec(&BundleContent {
            revision: 1,
            runtime: SKILL_WHEELS_RUNTIME,
            requirements: &reqs,
            files: &bundle_files,
        })
        .unwrap();
        let root = hex(digest::digest(&digest::SHA256, &native).as_ref());
        let mut record = String::from_utf8(native).unwrap();
        record.pop();
        record.push_str(",\"digest\":\"");
        record.push_str(&root);
        record.push_str("\"}");
        let bundle = DependencyBundle::parse(record.as_bytes(), &root).unwrap();
        (lock_bytes, tar_bytes, bundle, root)
    }

    async fn connect_wheels_fetch(
        service: WheelsFetchService,
        staging: &std::path::Path,
    ) -> (DependencyContentClient, tokio::task::JoinHandle<()>) {
        let (tx, rx) = tokio::sync::mpsc::channel(2);
        let server_task = tokio::spawn(async move {
            let _ = tonic::transport::Server::builder()
                .add_service(service)
                .serve_with_incoming(tokio_stream::wrappers::ReceiverStream::new(rx))
                .await;
        });
        let channel = tonic::transport::Endpoint::from_static("http://content-fixture.invalid")
            .connect_with_connector(tower::service_fn(move |_| {
                let tx = tx.clone();
                async move {
                    let (client, server) = tokio::io::duplex(64 * 1024);
                    tx.send(Ok::<_, std::io::Error>(server))
                        .await
                        .map_err(std::io::Error::other)?;
                    Ok::<_, std::io::Error>(hyper_util::rt::TokioIo::new(client))
                }
            }))
            .await
            .unwrap();
        let client = DependencyContentClient::from_channel_for_test(
            channel,
            staging,
            2,
            Duration::from_secs(5),
        );
        (client, server_task)
    }

    fn sign_content_grant(
        key: &ring::signature::Ed25519KeyPair,
        job: &PreparedJob,
        root: &str,
        now: i64,
    ) -> SignedSandboxJobGrantV1 {
        use crate::protocol::elitea::runtime::v1::SandboxJobGrantClaimsV1;
        use prost::Message as _;
        let root_raw: Vec<u8> = (0..32)
            .map(|i| u8::from_str_radix(&root[i * 2..i * 2 + 2], 16).unwrap())
            .collect();
        let claims_bytes = SandboxJobGrantClaimsV1 {
            revision: 3,
            cancel_only: false,
            tenant_id: "tenant".into(),
            project_id: elitea_object_ids::ProjectId::from_test_number(2).to_string(),
            execution_id: "exec-1".into(),
            activation_id: "node/act-1".into(),
            request_digest: job.fingerprint().unwrap().to_vec(),
            submitter_workload_identity: "worker-1".into(),
            audience: "sandbox-test".into(),
            issued_at_unix_millis: now - 1000,
            expires_at_unix_millis: now + 20_000,
            generation: 1,
            dependency_bundle_sha256: root_raw,
            skill_script_sha256: Vec::new(),
        }
        .encode_to_vec();
        let mut sign_input = b"elitea.sandbox.job-grant.ed25519.v1\0".to_vec();
        sign_input.extend_from_slice(&(claims_bytes.len() as u64).to_be_bytes());
        sign_input.extend_from_slice(&claims_bytes);
        SignedSandboxJobGrantV1 {
            key_id: "key-1".into(),
            signature: key.sign(&sign_input).as_ref().to_vec(),
            claims_bytes,
        }
    }

    fn wheels_supervisor_fixture() -> (
        DockerSupervisor,
        ring::signature::Ed25519KeyPair,
        crate::protocol::sandbox_grant::GrantVerifier<FixtureKeys>,
        tempfile::TempDir,
    ) {
        use ring::signature::{self, KeyPair as _};
        use std::os::unix::fs::PermissionsExt as _;
        let arm64 = crate::sandbox::native_bundle::NativePlatform {
            os: "linux".into(),
            arch: "arm64".into(),
            abi: "gnu".into(),
        };
        let pool = crate::test_pg::pool_options()
            .max_connections(1)
            .acquire_timeout(Duration::from_millis(20))
            .connect_lazy("postgres://fixture:fixture@127.0.0.1:1/never_connect")
            .unwrap();
        let supervisor = DockerSupervisor::new(
            JobLedger::new(pool),
            NoopRuntime,
            "platform-check-owner".into(),
            1,
        )
        .unwrap()
        .with_native_profile(arm64, vec![Language::Python])
        .unwrap();
        let key = signature::Ed25519KeyPair::from_seed_unchecked(&[7; 32]).unwrap();
        let public: [u8; 32] = key.public_key().as_ref().try_into().unwrap();
        let verifier = crate::protocol::sandbox_grant::GrantVerifier::new(
            FixtureKeys(public),
            "sandbox-test".into(),
        )
        .unwrap();
        let staging = tempfile::Builder::new()
            .permissions(std::fs::Permissions::from_mode(0o700))
            .tempdir()
            .unwrap();
        (supervisor, key, verifier, staging)
    }

    #[tokio::test]
    async fn download_verified_skill_wheels_enforces_native_platform_before_tar_fetch() {
        use std::{
            collections::{BTreeMap, HashMap},
            sync::{Arc, Mutex},
        };
        let (supervisor, key, verifier, staging) = wheels_supervisor_fixture();
        let cases = [
            (
                "matching_arm64",
                Some(serde_json::json!({"os":"linux","arch":"arm64","abi":"gnu"})),
                true,
            ),
            (
                "mismatched_amd64",
                Some(serde_json::json!({"os":"linux","arch":"amd64","abi":"gnu"})),
                false,
            ),
            ("missing_platform", None, false),
            ("null_platform", Some(serde_json::Value::Null), false),
        ];
        for (label, platform_field, expect_ok) in cases {
            let (lock_bytes, tar_bytes, bundle, root) = build_wheels_case(platform_field);
            let job = PreparedJob::new(
                Language::Python,
                "print(1)".into(),
                BTreeMap::new(),
                format!("sha256:{}", "a".repeat(64)),
                "python-native-v1".into(),
                30,
            )
            .unwrap()
            .with_python_dependency_bundle(root.clone())
            .unwrap();
            let now = chrono::Utc::now().timestamp_millis();
            let grant = sign_content_grant(&key, &job, &root, now);
            let auth = verifier.verify_content(&grant, "worker-1", now).unwrap();
            let fetched = Arc::new(Mutex::new(Vec::new()));
            let service = WheelsFetchService {
                files: Arc::new(HashMap::from([
                    ("elitea-python-lock.json".to_owned(), lock_bytes),
                    ("skill-wheels.tar".to_owned(), tar_bytes),
                ])),
                fetched: Arc::clone(&fetched),
            };
            let (client, server_task) = connect_wheels_fetch(service, staging.path()).await;
            let delivery = DependencyDelivery {
                client: &client,
                grant: &grant,
                authorization: &auth,
                bundle: &bundle,
            };
            let outcome = supervisor
                .download_verified_skill_wheels(auth.scope(), &job, Some(&root), Some(delivery))
                .await;
            server_task.abort();
            let seen = fetched.lock().unwrap().clone();
            if expect_ok {
                assert!(outcome.unwrap().is_some(), "{label}");
                assert_eq!(
                    seen,
                    ["elitea-python-lock.json", "skill-wheels.tar"],
                    "{label}"
                );
            } else {
                assert!(matches!(outcome, Err(SupervisorError::Invalid)), "{label}");
                assert_eq!(seen, ["elitea-python-lock.json"], "{label}");
            }
        }
    }
}

#[path = "docker_workspace.rs"]
mod workspace_hydration;
#[allow(
    unused_imports,
    reason = "Retain the deferred workspace cursor interface."
)]
pub(crate) use workspace_hydration::{
    WorkspaceAdmission, WorkspaceCursor, WorkspaceReconciliation,
};

fn log_sandbox_container_dispatch(runtime_id: &str) {
    tracing::info!(
        event = "sandbox_job_dispatch_started",
        runtime_id,
        "Dispatching isolated sandbox execution container"
    );
}
