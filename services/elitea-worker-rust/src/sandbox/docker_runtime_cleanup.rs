//! Bounded background sweeper for stopped sandbox runtimes whose initial cleanup failed.
use super::{DockerSupervisor, JobScope, Phase, SupervisorError, WorkspaceRuntimeReceipt};
use crate::sandbox::ledger::{ExcludedRuntimeCleanupScope, MAX_EXCLUDED_SCOPES};
use adk_sandbox::workspace::docker::CodeJobIdentity;
use std::{collections::HashMap, sync::Mutex, time::Duration};
use tokio::time::Instant;

const MAX_PENDING_RUNTIME_CLEANUPS: usize = 1024;
const RUNTIME_CLEANUP_BATCH: usize = 32;
const RUNTIME_CLEANUP_DB_SWEEP_TICKS: u64 = 15;
const MIN_RETRY_DELAY: Duration = Duration::from_secs(2);
const MAX_RETRY_DELAY: Duration = Duration::from_secs(60);

struct PendingCleanupEntry {
    identity: CodeJobIdentity,
    workspace_receipt: Option<WorkspaceRuntimeReceipt>,
    attempts: u32,
    next_retry_at: Instant,
}

#[derive(Default)]
pub(super) struct PendingRuntimeCleanups {
    entries: Mutex<HashMap<JobScope, PendingCleanupEntry>>,
}

impl PendingRuntimeCleanups {
    pub(super) fn record_pending(
        &self,
        scope: JobScope,
        identity: CodeJobIdentity,
        workspace_receipt: Option<WorkspaceRuntimeReceipt>,
        now: Instant,
    ) {
        let mut entries = self
            .entries
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if entries.contains_key(&scope) {
            return;
        }
        evict_if_full(&mut entries);
        entries.insert(
            scope,
            PendingCleanupEntry {
                identity,
                workspace_receipt,
                attempts: 0,
                next_retry_at: now,
            },
        );
    }

    pub(super) fn record_retry_failure(
        &self,
        scope: JobScope,
        identity: CodeJobIdentity,
        workspace_receipt: Option<WorkspaceRuntimeReceipt>,
        now: Instant,
    ) {
        let mut entries = self
            .entries
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some(entry) = entries.get_mut(&scope) {
            entry.attempts = entry.attempts.saturating_add(1);
            entry.next_retry_at = now + retry_backoff(entry.attempts);
            return;
        }
        evict_if_full(&mut entries);
        entries.insert(
            scope,
            PendingCleanupEntry {
                identity,
                workspace_receipt,
                attempts: 1,
                next_retry_at: now + retry_backoff(1),
            },
        );
    }

    pub(super) fn clear(&self, scope: &JobScope) {
        self.entries
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .remove(scope);
    }

    fn due_entries(
        &self,
        now: Instant,
        limit: usize,
    ) -> Vec<(JobScope, CodeJobIdentity, Option<WorkspaceRuntimeReceipt>)> {
        let entries = self
            .entries
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let mut due: Vec<_> = entries
            .iter()
            .filter(|(_, entry)| entry.next_retry_at <= now)
            .map(|(scope, entry)| {
                (
                    entry.next_retry_at,
                    scope.clone(),
                    entry.identity.clone(),
                    entry.workspace_receipt.clone(),
                )
            })
            .collect();
        due.sort_by_key(|(at, _, _, _)| *at);
        due.into_iter()
            .take(limit)
            .map(|(_, scope, identity, receipt)| (scope, identity, receipt))
            .collect()
    }

    fn tracked_excluded_scopes(&self, limit: usize) -> Vec<ExcludedRuntimeCleanupScope> {
        let entries = self
            .entries
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let mut tracked: Vec<_> = entries
            .iter()
            .map(|(scope, entry)| (entry.next_retry_at, scope))
            .collect();
        tracked.sort_by(|(at_a, scope_a), (at_b, scope_b)| {
            at_a.cmp(at_b)
                .then_with(|| scope_a.tenant.cmp(&scope_b.tenant))
                .then_with(|| scope_a.project.cmp(&scope_b.project))
                .then_with(|| scope_a.key.cmp(&scope_b.key))
        });
        tracked
            .into_iter()
            .take(limit)
            .map(|(_, scope)| ExcludedRuntimeCleanupScope {
                tenant_id: scope.tenant.clone(),
                project_id: scope.project,
                job_key: scope.key.to_vec(),
            })
            .collect()
    }

    #[cfg(test)]
    fn len(&self) -> usize {
        self.entries
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .len()
    }
}

fn evict_if_full(entries: &mut HashMap<JobScope, PendingCleanupEntry>) {
    if entries.len() < MAX_PENDING_RUNTIME_CLEANUPS {
        return;
    }
    if let Some(oldest_key) = entries
        .iter()
        .max_by_key(|(_, entry)| (entry.attempts, entry.next_retry_at))
        .map(|(key, _)| key.clone())
    {
        entries.remove(&oldest_key);
    }
}

fn retry_backoff(attempts: u32) -> Duration {
    let shift = attempts.saturating_sub(1).min(5);
    MIN_RETRY_DELAY
        .saturating_mul(1_u32 << shift)
        .min(MAX_RETRY_DELAY)
}

impl DockerSupervisor {
    pub(super) async fn cleanup_runtime_target(
        &self,
        identity: &CodeJobIdentity,
        workspace_receipt: Option<&WorkspaceRuntimeReceipt>,
    ) -> Result<(), adk_sandbox::SandboxError> {
        match workspace_receipt {
            Some(receipt) => self.runtime.cleanup_workspace(identity, receipt).await,
            None => self.runtime.cleanup(identity).await,
        }
    }

    pub(super) async fn reconcile_stopped_runtime_cleanup_tick(&self, tick: u64) {
        if tick.is_multiple_of(RUNTIME_CLEANUP_DB_SWEEP_TICKS) {
            if let Err(error) = self.reconcile_stopped_runtime_cleanup().await {
                tracing::error!(
                    operation = "sandbox.runtime_cleanup_sweep",
                    error = %error,
                    "sandbox pending stopped runtime cleanups could not be read; reconciliation will retry"
                );
            }
        } else {
            let _ = self
                .reconcile_in_memory_runtime_cleanup(Instant::now())
                .await;
        }
    }

    /// Retry pending stopped runtime cleanups (both in-memory and durable ledger backlog).
    /// # Errors
    /// Returns a persistence error while discovering the bounded ledger batch.
    pub(crate) async fn reconcile_stopped_runtime_cleanup(&self) -> Result<(), SupervisorError> {
        let busy = self
            .reconcile_in_memory_runtime_cleanup(Instant::now())
            .await;
        if !busy {
            self.reconcile_db_runtime_cleanup().await?;
        }
        Ok(())
    }

    pub(super) async fn confirm_cleanup_best_effort(
        &self,
        scope: &JobScope,
        identity: &CodeJobIdentity,
    ) {
        let Some(runtime_id) = identity.runtime_id() else {
            return;
        };
        if let Err(error) = self.ledger.confirm_runtime_cleanup(scope, runtime_id).await {
            tracing::warn!(
                operation = "sandbox.runtime_cleanup",
                job = ?identity,
                error = %error,
                "Stopped runtime cleanup succeeded; confirmation write will retry if needed"
            );
        }
    }

    async fn reconcile_in_memory_runtime_cleanup(&self, now: Instant) -> bool {
        for (scope, identity, workspace_receipt) in self
            .pending_cleanups
            .due_entries(now, RUNTIME_CLEANUP_BATCH)
        {
            let Ok(_permit) = self.stop_capacity.try_acquire() else {
                return true;
            };
            match self
                .cleanup_runtime_target(&identity, workspace_receipt.as_ref())
                .await
            {
                Ok(()) => {
                    self.pending_cleanups.clear(&scope);
                    self.confirm_cleanup_best_effort(&scope, &identity).await;
                    tracing::info!(
                        operation = "sandbox.runtime_cleanup",
                        job = ?identity,
                        "Stopped runtime cleanup retry succeeded"
                    );
                }
                Err(error) => {
                    self.pending_cleanups.record_retry_failure(
                        scope,
                        identity.clone(),
                        workspace_receipt,
                        now,
                    );
                    tracing::warn!(
                        operation = "sandbox.runtime_cleanup",
                        job = ?identity,
                        error = %error,
                        "Stopped runtime cleanup retry failed; scheduled backoff retry"
                    );
                }
            }
        }
        false
    }

    async fn reconcile_db_runtime_cleanup(&self) -> Result<(), SupervisorError> {
        let excluded = self
            .pending_cleanups
            .tracked_excluded_scopes(MAX_EXCLUDED_SCOPES);
        let now = Instant::now();
        for scope in self
            .ledger
            .pending_runtime_cleanup(
                &self.owner,
                &excluded,
                i64::try_from(RUNTIME_CLEANUP_BATCH).unwrap_or(32),
            )
            .await?
        {
            let Ok(_permit) = self.stop_capacity.try_acquire() else {
                break;
            };
            self.reconcile_one_db_scope(scope, now).await;
        }
        Ok(())
    }

    async fn reconcile_one_db_scope(&self, scope: JobScope, now: Instant) {
        let record = match self.ledger.read(&scope).await {
            Ok(record) => record,
            Err(super::LedgerError::Missing) => return,
            Err(error) => {
                tracing::warn!(
                    operation = "sandbox.runtime_cleanup",
                    error = %error,
                    "Skipped DB runtime cleanup item after ledger read error; sweep will retry"
                );
                return;
            }
        };
        if !matches!(
            record.phase,
            Phase::Completed | Phase::Failed | Phase::Cancelled | Phase::Uncertain
        ) {
            return;
        }
        let identity = match self.bound_identity(&scope).await {
            Ok(identity) => identity,
            Err(error) => {
                tracing::warn!(
                    operation = "sandbox.runtime_cleanup",
                    error = %error,
                    "Skipped DB runtime cleanup item after identity lookup error; sweep will retry"
                );
                return;
            }
        };
        if identity.runtime_id().is_none() {
            return;
        }
        let workspace_receipt = match self.ledger.terminal_workspace_runtime(&scope).await {
            Ok(receipt) => receipt,
            Err(error) => {
                tracing::warn!(
                    operation = "sandbox.runtime_cleanup",
                    job = ?identity,
                    error = %error,
                    "Skipped DB runtime cleanup item after workspace receipt lookup error; sweep will retry"
                );
                return;
            }
        };
        match self
            .cleanup_runtime_target(&identity, workspace_receipt.as_ref())
            .await
        {
            Ok(()) => {
                self.pending_cleanups.clear(&scope);
                self.confirm_cleanup_best_effort(&scope, &identity).await;
                tracing::info!(
                    operation = "sandbox.runtime_cleanup",
                    job = ?identity,
                    "Recovered stopped runtime cleanup from durable ledger"
                );
            }
            Err(error) => {
                self.pending_cleanups.record_retry_failure(
                    scope,
                    identity.clone(),
                    workspace_receipt,
                    now,
                );
                tracing::warn!(
                    operation = "sandbox.runtime_cleanup",
                    job = ?identity,
                    error = %error,
                    "Recovered stopped runtime cleanup failed; scheduled backoff retry"
                );
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::sandbox::ledger::JobLedger;
    use crate::sandbox::runtime::CodeJobRuntime;
    use adk_sandbox::{SandboxError, workspace::Manifest};
    use elitea_object_ids::ProjectId;
    use std::sync::Arc;
    use std::sync::atomic::{AtomicUsize, Ordering};

    struct FlakyCleanupRuntime {
        fail_remaining: AtomicUsize,
        cleanups: AtomicUsize,
    }

    #[async_trait::async_trait]
    impl CodeJobRuntime for FlakyCleanupRuntime {
        #[allow(
            clippy::unnecessary_literal_bound,
            reason = "Match the existing runtime trait signature in this fixture."
        )]
        fn image_digest(&self) -> &str {
            "sha256:test"
        }
        fn code_compilation_enabled(&self) -> bool {
            false
        }
        fn code_job_timeout(&self) -> Duration {
            Duration::from_secs(30)
        }
        async fn instance(&self, _: &CodeJobIdentity) -> Result<Option<String>, SandboxError> {
            Ok(None)
        }
        async fn exists(&self, _: &CodeJobIdentity) -> Result<bool, SandboxError> {
            Ok(false)
        }
        async fn prepare(&self, _: &CodeJobIdentity, _: &Manifest) -> Result<(), SandboxError> {
            Ok(())
        }
        async fn prepared(&self, _: &CodeJobIdentity) -> Result<bool, SandboxError> {
            Ok(true)
        }
        async fn dispatch(&self, _: &CodeJobIdentity) -> Result<(), SandboxError> {
            Ok(())
        }
        async fn receipt(&self, _: &CodeJobIdentity) -> Result<Option<Vec<u8>>, SandboxError> {
            Ok(None)
        }
        async fn terminate(&self, _: &CodeJobIdentity) -> Result<(), SandboxError> {
            Ok(())
        }
        async fn cleanup(&self, _: &CodeJobIdentity) -> Result<(), SandboxError> {
            self.cleanups.fetch_add(1, Ordering::SeqCst);
            let remaining = self.fail_remaining.load(Ordering::SeqCst);
            if remaining > 0 {
                self.fail_remaining.fetch_sub(1, Ordering::SeqCst);
                return Err(SandboxError::ExecutionFailed(
                    "transient 409 conflict".into(),
                ));
            }
            Ok(())
        }
    }

    fn test_scope(seed: u8) -> JobScope {
        JobScope::new(
            "tenant-a".into(),
            ProjectId::from_test_number(1),
            [seed; 32],
            [seed.wrapping_add(1); 32],
        )
        .unwrap()
    }

    fn test_supervisor(runtime: Arc<FlakyCleanupRuntime>) -> DockerSupervisor {
        struct SharedRuntime(Arc<FlakyCleanupRuntime>);
        #[async_trait::async_trait]
        impl CodeJobRuntime for SharedRuntime {
            fn image_digest(&self) -> &str {
                self.0.image_digest()
            }
            fn code_compilation_enabled(&self) -> bool {
                self.0.code_compilation_enabled()
            }
            fn code_job_timeout(&self) -> Duration {
                self.0.code_job_timeout()
            }
            async fn instance(
                &self,
                job: &CodeJobIdentity,
            ) -> Result<Option<String>, SandboxError> {
                self.0.instance(job).await
            }
            async fn exists(&self, job: &CodeJobIdentity) -> Result<bool, SandboxError> {
                self.0.exists(job).await
            }
            async fn prepare(
                &self,
                job: &CodeJobIdentity,
                manifest: &Manifest,
            ) -> Result<(), SandboxError> {
                self.0.prepare(job, manifest).await
            }
            async fn prepared(&self, job: &CodeJobIdentity) -> Result<bool, SandboxError> {
                self.0.prepared(job).await
            }
            async fn dispatch(&self, job: &CodeJobIdentity) -> Result<(), SandboxError> {
                self.0.dispatch(job).await
            }
            async fn receipt(
                &self,
                job: &CodeJobIdentity,
            ) -> Result<Option<Vec<u8>>, SandboxError> {
                self.0.receipt(job).await
            }
            async fn terminate(&self, job: &CodeJobIdentity) -> Result<(), SandboxError> {
                self.0.terminate(job).await
            }
            async fn cleanup(&self, job: &CodeJobIdentity) -> Result<(), SandboxError> {
                self.0.cleanup(job).await
            }
        }
        let pool = crate::test_pg::pool_options()
            .max_connections(1)
            .acquire_timeout(Duration::from_millis(20))
            .connect_lazy("postgres://fixture:fixture@127.0.0.1:1/never_connect")
            .unwrap();
        DockerSupervisor::new(
            JobLedger::new(pool),
            SharedRuntime(runtime),
            "sweeper-test-owner".into(),
            2,
        )
        .unwrap()
    }

    #[test]
    fn pending_cleanups_queue_dedups_bounds_capacity_and_applies_backoff() {
        let queue = PendingRuntimeCleanups::default();
        let now = Instant::now();
        let scope = test_scope(1);
        let identity = scope
            .runtime_identity()
            .unwrap()
            .with_runtime_id("kube:p5k8s:elitea-python-preparation:uid-1".into())
            .unwrap();

        queue.record_pending(scope.clone(), identity.clone(), None, now);
        // Duplicate insert does not reset or duplicate entry.
        queue.record_pending(
            scope.clone(),
            identity.clone(),
            None,
            now + Duration::from_secs(10),
        );
        assert_eq!(queue.len(), 1);
        assert_eq!(queue.due_entries(now, 32).len(), 1);

        // First retry failure backs off by MIN_RETRY_DELAY (2s), second by 4s.
        queue.record_retry_failure(scope.clone(), identity.clone(), None, now);
        assert!(
            queue
                .due_entries(now + Duration::from_secs(1), 32)
                .is_empty()
        );
        assert_eq!(queue.due_entries(now + Duration::from_secs(2), 32).len(), 1);
        assert_eq!(queue.tracked_excluded_scopes(MAX_EXCLUDED_SCOPES).len(), 1);

        queue.record_retry_failure(
            scope.clone(),
            identity.clone(),
            None,
            now + Duration::from_secs(2),
        );
        assert!(
            queue
                .due_entries(now + Duration::from_secs(5), 32)
                .is_empty()
        );
        assert_eq!(queue.due_entries(now + Duration::from_secs(6), 32).len(), 1);

        queue.clear(&scope);
        assert_eq!(queue.len(), 0);

        // Capacity bound holds under excess registrations.
        for i in 0..(MAX_PENDING_RUNTIME_CLEANUPS + 50) {
            let mut key = [0_u8; 32];
            key[..8].copy_from_slice(&(i as u64).to_be_bytes());
            let s = JobScope::new(
                "tenant-a".into(),
                ProjectId::from_test_number(1),
                key,
                [9; 32],
            )
            .unwrap();
            let id = s.runtime_identity().unwrap();
            queue.record_pending(s, id, None, now);
        }
        assert_eq!(queue.len(), MAX_PENDING_RUNTIME_CLEANUPS);
    }

    #[tokio::test]
    async fn sweeper_retries_pending_stopped_runtime_cleanup_and_clears_once_deleted() {
        let runtime = Arc::new(FlakyCleanupRuntime {
            fail_remaining: AtomicUsize::new(1),
            cleanups: AtomicUsize::new(0),
        });
        let supervisor = test_supervisor(Arc::clone(&runtime));
        let scope = test_scope(7);
        let identity = scope
            .runtime_identity()
            .unwrap()
            .with_runtime_id("kube:p5k8s:elitea-python-preparation:uid-7".into())
            .unwrap();
        let now = Instant::now();

        supervisor
            .pending_cleanups
            .record_pending(scope.clone(), identity, None, now);

        // First sweep fails and schedules backoff retry.
        assert!(!supervisor.reconcile_in_memory_runtime_cleanup(now).await);
        assert_eq!(runtime.cleanups.load(Ordering::SeqCst), 1);
        assert_eq!(supervisor.pending_cleanups.len(), 1);

        // Before backoff elapses, sweeper does not hammer the runtime.
        assert!(!supervisor.reconcile_in_memory_runtime_cleanup(now).await);
        assert_eq!(runtime.cleanups.load(Ordering::SeqCst), 1);

        // Once backoff elapses, second sweep succeeds and clears the pending entry.
        assert!(
            !supervisor
                .reconcile_in_memory_runtime_cleanup(now + MIN_RETRY_DELAY + Duration::from_secs(1))
                .await
        );
        assert_eq!(runtime.cleanups.load(Ordering::SeqCst), 2);
        assert_eq!(supervisor.pending_cleanups.len(), 0);

        // Subsequent sweep is a no-op.
        assert!(
            !supervisor
                .reconcile_in_memory_runtime_cleanup(now + Duration::from_secs(10))
                .await
        );
        assert_eq!(runtime.cleanups.load(Ordering::SeqCst), 2);
    }

    #[test]
    fn tracked_excluded_scopes_keeps_same_key_across_tenants_and_orders_deterministically() {
        let queue = PendingRuntimeCleanups::default();
        let now = Instant::now();
        let shared_key = [42_u8; 32];
        let scope_b = JobScope::new(
            "tenant-b".into(),
            ProjectId::from_test_number(2),
            shared_key,
            [1; 32],
        )
        .unwrap();
        let scope_a = JobScope::new(
            "tenant-a".into(),
            ProjectId::from_test_number(1),
            shared_key,
            [2; 32],
        )
        .unwrap();
        let scope_c = JobScope::new(
            "tenant-c".into(),
            ProjectId::from_test_number(3),
            [9_u8; 32],
            [3; 32],
        )
        .unwrap();

        queue.record_pending(
            scope_b.clone(),
            scope_b.runtime_identity().unwrap(),
            None,
            now,
        );
        queue.record_pending(
            scope_a.clone(),
            scope_a.runtime_identity().unwrap(),
            None,
            now,
        );
        queue.record_retry_failure(
            scope_c.clone(),
            scope_c.runtime_identity().unwrap(),
            None,
            now,
        );

        let excluded = queue.tracked_excluded_scopes(MAX_EXCLUDED_SCOPES);
        assert_eq!(
            excluded,
            vec![
                ExcludedRuntimeCleanupScope {
                    tenant_id: "tenant-a".into(),
                    project_id: ProjectId::from_test_number(1),
                    job_key: shared_key.to_vec(),
                },
                ExcludedRuntimeCleanupScope {
                    tenant_id: "tenant-b".into(),
                    project_id: ProjectId::from_test_number(2),
                    job_key: shared_key.to_vec(),
                },
                ExcludedRuntimeCleanupScope {
                    tenant_id: "tenant-c".into(),
                    project_id: ProjectId::from_test_number(3),
                    job_key: vec![9_u8; 32],
                },
            ]
        );
    }

    #[tokio::test]
    async fn in_memory_retry_uses_passed_now_and_db_confirm_errors_are_non_fatal() {
        let runtime = Arc::new(FlakyCleanupRuntime {
            fail_remaining: AtomicUsize::new(1),
            cleanups: AtomicUsize::new(0),
        });
        let supervisor = test_supervisor(Arc::clone(&runtime));
        let scope = test_scope(11);
        let identity = scope
            .runtime_identity()
            .unwrap()
            .with_runtime_id("kube:p5k8s:elitea-python-preparation:uid-11".into())
            .unwrap();
        // Use a timestamp 60s in the past relative to wall-clock `Instant::now()`.
        // If `record_retry_failure` used `Instant::now()`, `past + MIN_RETRY_DELAY` would NOT be due.
        let past = Instant::now() - Duration::from_secs(60);
        supervisor
            .pending_cleanups
            .record_pending(scope.clone(), identity.clone(), None, past);

        assert!(!supervisor.reconcile_in_memory_runtime_cleanup(past).await);
        assert_eq!(runtime.cleanups.load(Ordering::SeqCst), 1);

        assert!(
            !supervisor
                .reconcile_in_memory_runtime_cleanup(past + MIN_RETRY_DELAY)
                .await
        );
        assert_eq!(runtime.cleanups.load(Ordering::SeqCst), 2);
        assert_eq!(supervisor.pending_cleanups.len(), 0);

        // Both best-effort DB confirmation and per-item DB reconcile tolerate unreachable DB errors.
        supervisor
            .confirm_cleanup_best_effort(&scope, &identity)
            .await;
        supervisor
            .reconcile_one_db_scope(scope, Instant::now())
            .await;
    }
}
