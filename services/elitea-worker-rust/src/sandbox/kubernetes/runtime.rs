//! Kubernetes implementation of the shared durable supervisor runtime boundary.
use super::{
    PodIdentity, PodPolicy,
    client::{ControlError, KubernetesClient, LifecycleCommand},
    runtime_class::{Gate, PodKind},
};
use crate::sandbox::runtime::CodeJobRuntime;
use adk_sandbox::{
    SandboxError,
    workspace::{Manifest, ManifestEntry, docker::CodeJobIdentity},
};
use std::time::Duration;

pub struct KubernetesRuntime {
    client: KubernetesClient,
    /// The `RuntimeClass` check every code Pod passes before it is created,
    /// with the same caching and refusal semantics as workspace runs.
    isolation: Gate,
    policy: PodPolicy,
    cluster: String,
    digest: String,
    compilation: bool,
    code_platform_profile: bool,
}

fn failure(error: ControlError) -> SandboxError {
    elitea_faults::fault!(
        tracing::Level::ERROR,
        code = elitea_faults::codes::SANDBOX_KUBERNETES_JOB_FAILED,
        event = "sandbox_kubernetes_runtime_failed",
        control_error = ?error,
        reason = %error
    );
    SandboxError::ExecutionFailed(error.to_string())
}

impl KubernetesRuntime {
    /// Use a stable deployment cluster identity across supervisor restarts.
    /// # Errors
    /// Rejects invalid placement, mutable images, and ambiguous runtime namespaces.
    pub fn new(
        client: kube::Client,
        policy: PodPolicy,
        cluster: String,
        compilation: bool,
    ) -> Result<Self, ControlError> {
        policy.workload(&PodIdentity::new(&[0; 32], &[0; 32]))?;
        if !super::dns_label(&cluster) {
            return Err(ControlError::Identity);
        }
        let digest = policy
            .image
            .rsplit_once('@')
            .ok_or(ControlError::Identity)?
            .1
            .to_owned();
        Ok(Self {
            isolation: Gate::new(client.clone(), policy.runtime_class.clone(), PodKind::Code),
            client: KubernetesClient::new(client, policy.namespace.clone()),
            policy,
            cluster,
            digest,
            compilation,
            code_platform_profile: false,
        })
    }

    /// Enable only a measured operator-owned broker image/wrapper/key profile.
    /// Omission preserves the existing runtime configuration and denial.
    /// # Errors
    /// Returns `ControlError::Identity` if the current workload policy is invalid.
    pub fn with_code_platform_profile(mut self) -> Result<Self, ControlError> {
        self.policy
            .workload(&PodIdentity::new(&[0; 32], &[0; 32]))?;
        self.code_platform_profile = true;
        Ok(self)
    }

    fn identity(
        &self,
        job: &CodeJobIdentity,
    ) -> Result<(PodIdentity, Option<String>), ControlError> {
        let identity = PodIdentity {
            name: format!("elitea-code-{}", &job.job_key()[..48]),
            job: job.job_key().into(),
            request: job.request_digest().into(),
        };
        let prefix = format!("kube:{}:{}:", self.cluster, self.policy.namespace);
        let uid = job
            .runtime_id()
            .map(|value| {
                value
                    .strip_prefix(&prefix)
                    .filter(|uid| !uid.is_empty() && !uid.contains(':'))
                    .map(str::to_owned)
                    .ok_or(ControlError::Identity)
            })
            .transpose()?;
        Ok((identity, uid))
    }

    /// Fail-closed, before any code Pod exists: never user code on runc.
    async fn isolating(&self) -> Result<(), ControlError> {
        self.isolation
            .isolating()
            .await
            .map_err(|_| ControlError::Isolation)
    }

    fn bound(&self, job: &CodeJobIdentity) -> Result<(PodIdentity, String), ControlError> {
        let (identity, uid) = self.identity(job)?;
        Ok((identity, uid.ok_or(ControlError::Identity)?))
    }
    async fn prepare_inner(
        &self,
        job: &CodeJobIdentity,
        manifest: &Manifest,
        launch: Option<(&str, &str, &str)>,
    ) -> Result<(), SandboxError> {
        let (identity, bound) = self.identity(job).map_err(failure)?;
        if bound.is_some() {
            return Err(failure(ControlError::Identity));
        }
        let (code, runner) = files(manifest).map_err(failure)?;
        self.isolating().await.map_err(failure)?;
        let operation = async {
            let mut pod = self
                .client
                .create_with_compiled_launch(&self.policy, &identity, launch)
                .await?;
            let uid = pod.metadata.uid.clone().ok_or(ControlError::Identity)?;
            loop {
                if pod
                    .status
                    .as_ref()
                    .and_then(|status| status.container_statuses.as_ref())
                    .is_some_and(|states| {
                        states.iter().any(|state| {
                            state.name == "code"
                                && state
                                    .state
                                    .as_ref()
                                    .is_some_and(|state| state.running.is_some())
                        })
                    })
                {
                    break;
                }
                if self.client.terminated(&identity, &uid).await? {
                    return Err(ControlError::Helper);
                }
                tokio::time::sleep(Duration::from_millis(500)).await;
                pod = self
                    .client
                    .observe(&identity, Some(&uid))
                    .await?
                    .ok_or(ControlError::Identity)?;
            }
            self.client
                .lifecycle(
                    &identity,
                    &uid,
                    LifecycleCommand::Prepare,
                    Some(code),
                    Some(runner),
                )
                .await?;
            Ok(())
        };
        tokio::time::timeout(
            self.policy.startup_timeout(Duration::from_mins(1)),
            operation,
        )
        .await
        .map_err(|_| failure(ControlError::Timeout))?
        .map_err(failure)
    }

    async fn prepare_repository(
        &self,
        job: &CodeJobIdentity,
        manifest: &Manifest,
        root: &str,
        launch: Option<(&str, &str, &str)>,
    ) -> Result<(), SandboxError> {
        crate::sandbox::runtime_workspace::validate_launch_manifest(manifest)?;
        let (identity, bound) = self.identity(job).map_err(failure)?;
        if bound.is_some() {
            return Err(failure(ControlError::Identity));
        }
        self.isolating().await.map_err(failure)?;
        // Persist this Pod's UID before any repository bytes or launch files are sent.
        self.client
            .create_with_repository(&self.policy, &identity, launch, Some(root))
            .await
            .map_err(failure)?;
        Ok(())
    }
}

#[async_trait::async_trait]
impl CodeJobRuntime for KubernetesRuntime {
    fn retained_code_platform_kind(
        &self,
    ) -> Option<crate::sandbox::code_platform_owner::RetainedRuntimeKind> {
        self.code_platform_profile
            .then_some(crate::sandbox::code_platform_owner::RetainedRuntimeKind::Kubernetes)
    }
    async fn bind_code_platform_launch(
        &self,
        job: &CodeJobIdentity,
        launch: &[u8],
    ) -> Result<(), SandboxError> {
        if !self.code_platform_profile {
            return Err(failure(ControlError::Identity));
        }
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .bind_code_platform_launch(&identity, &uid, launch)
            .await
            .map_err(failure)
    }
    async fn validate_code_platform_launch(
        &self,
        job: &CodeJobIdentity,
        launch: &[u8],
    ) -> Result<(), SandboxError> {
        self.read_code_platform_call(job, launch).await.map(|_| ())
    }
    async fn read_code_platform_call(
        &self,
        job: &CodeJobIdentity,
        launch: &[u8],
    ) -> Result<Option<Vec<u8>>, SandboxError> {
        if !self.code_platform_profile {
            return Err(failure(ControlError::Identity));
        }
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .read_code_platform_call(&identity, &uid, launch)
            .await
            .map_err(failure)
    }
    async fn publish_code_platform_reply(
        &self,
        job: &CodeJobIdentity,
        launch: &[u8],
        reply: &[u8],
    ) -> Result<(), SandboxError> {
        if !self.code_platform_profile {
            return Err(failure(ControlError::Identity));
        }
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .publish_code_platform_reply(&identity, &uid, launch, reply)
            .await
            .map_err(failure)
    }

    fn image_digest(&self) -> &str {
        &self.digest
    }
    fn code_compilation_enabled(&self) -> bool {
        self.compilation
    }
    fn code_job_timeout(&self) -> Duration {
        Duration::from_secs(self.policy.timeout_seconds.into())
    }

    async fn instance(&self, job: &CodeJobIdentity) -> Result<Option<String>, SandboxError> {
        let (identity, uid) = self.identity(job).map_err(failure)?;
        let pod = self
            .client
            .observe(&identity, uid.as_deref())
            .await
            .map_err(failure)?;
        Ok(pod
            .and_then(|pod| pod.metadata.uid)
            .map(|uid| format!("kube:{}:{}:{uid}", self.cluster, self.policy.namespace)))
    }
    async fn exists(&self, job: &CodeJobIdentity) -> Result<bool, SandboxError> {
        Ok(self.instance(job).await?.is_some())
    }
    async fn preparation_marker(
        &self,
        job: &CodeJobIdentity,
    ) -> Result<Option<Vec<u8>>, SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .preparation_marker(&identity, &uid)
            .await
            .map_err(failure)
    }
    async fn export_dependency(
        &self,
        job: &CodeJobIdentity,
        name: &str,
        bytes: u64,
        writer: &mut (dyn tokio::io::AsyncWrite + Unpin + Send),
    ) -> Result<(), SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .export_dependency(&identity, &uid, name, bytes, writer)
            .await
            .map_err(failure)
    }
    async fn export_execution_dependency(
        &self,
        job: &CodeJobIdentity,
        name: &str,
        bytes: u64,
        writer: &mut (dyn tokio::io::AsyncWrite + Unpin + Send),
    ) -> Result<(), SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .export_execution_dependency(&identity, &uid, name, bytes, writer)
            .await
            .map_err(failure)
    }
    async fn import_dependency(
        &self,
        job: &CodeJobIdentity,
        name: &str,
        bytes: u64,
        reader: &mut (dyn tokio::io::AsyncRead + Unpin + Send),
    ) -> Result<(), SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .import_dependency(&identity, &uid, name, bytes, reader)
            .await
            .map_err(failure)
    }
    async fn bundle_preparation_marker(
        &self,
        job: &CodeJobIdentity,
        native: bool,
    ) -> Result<Option<Vec<u8>>, SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .preparation_marker_kind(&identity, &uid, native)
            .await
            .map_err(failure)
    }
    async fn native_transfer(
        &self,
        job: &CodeJobIdentity,
        kind: &str,
        root: &str,
        name: &str,
        bytes: u64,
        operation: crate::sandbox::runtime::NativeContentOperation,
        reader: &mut (dyn tokio::io::AsyncRead + Unpin + Send),
        writer: &mut (dyn tokio::io::AsyncWrite + Unpin + Send),
    ) -> Result<(), SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .native_dependency(
                &identity,
                &uid,
                kind,
                root,
                name,
                bytes,
                operation.command(),
                matches!(
                    operation,
                    crate::sandbox::runtime::NativeContentOperation::Import
                ),
                reader,
                writer,
            )
            .await
            .map_err(failure)
    }
    async fn release_preparation(&self, job: &CodeJobIdentity) -> Result<(), SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .release_preparation(&identity, &uid)
            .await
            .map_err(failure)
    }
    async fn prepare(
        &self,
        job: &CodeJobIdentity,
        manifest: &Manifest,
    ) -> Result<(), SandboxError> {
        self.prepare_inner(job, manifest, None).await
    }
    async fn prepare_with_wheels(
        &self,
        job: &CodeJobIdentity,
        manifest: &Manifest,
        wheels_tar: &[u8],
    ) -> Result<(), SandboxError> {
        let (identity, bound) = self.identity(job).map_err(failure)?;
        if bound.is_some() {
            return Err(failure(ControlError::Identity));
        }
        if let Some(expected) =
            expected_platform_from_selector(&self.policy.node_selector).map_err(failure)?
        {
            verify_wheels_tar_platform(wheels_tar, &expected).map_err(failure)?;
        }
        let (code, runner) = files(manifest).map_err(failure)?;
        self.isolating().await.map_err(failure)?;
        let startup_timeout = self.policy.startup_timeout(Duration::from_mins(1));
        let operation = async {
            let mut pod = self
                .client
                .create_with_wheels(&self.policy, &identity)
                .await?;
            let uid = pod.metadata.uid.clone().ok_or(ControlError::Identity)?;
            self.client
                .hydrate_wheels(&identity, &uid, wheels_tar, startup_timeout)
                .await?;
            loop {
                if pod
                    .status
                    .as_ref()
                    .and_then(|status| status.container_statuses.as_ref())
                    .is_some_and(|states| {
                        states.iter().any(|state| {
                            state.name == "code"
                                && state
                                    .state
                                    .as_ref()
                                    .is_some_and(|state| state.running.is_some())
                        })
                    })
                {
                    break;
                }
                if self.client.terminated(&identity, &uid).await? {
                    return Err(ControlError::Helper);
                }
                tokio::time::sleep(Duration::from_millis(250)).await;
                pod = self
                    .client
                    .observe(&identity, Some(&uid))
                    .await?
                    .ok_or(ControlError::Identity)?;
            }
            self.client
                .lifecycle(
                    &identity,
                    &uid,
                    LifecycleCommand::Prepare,
                    Some(code),
                    Some(runner),
                )
                .await?;
            Ok(())
        };
        tokio::time::timeout(startup_timeout, operation)
            .await
            .map_err(|_| failure(ControlError::Timeout))?
            .map_err(failure)
    }
    async fn prepare_skill_script(
        &self,
        job: &CodeJobIdentity,
        manifest: &Manifest,
        spec: &crate::sandbox::skill_script::SkillScriptSpec,
        skill_tar: &[u8],
        input_tar: &[u8],
        wheels_tar: Option<&[u8]>,
    ) -> Result<(), SandboxError> {
        let (identity, bound) = self.identity(job).map_err(failure)?;
        if bound.is_some() {
            return Err(failure(ControlError::Identity));
        }
        if spec.dependency_bundle_sha256.is_some() != wheels_tar.is_some() {
            return Err(failure(ControlError::Identity));
        }
        if let Some(wheels) = wheels_tar
            && let Some(expected) =
                expected_platform_from_selector(&self.policy.node_selector).map_err(failure)?
        {
            verify_wheels_tar_platform(wheels, &expected).map_err(failure)?;
        }
        let (code, runner) = files(manifest).map_err(failure)?;
        self.isolating().await.map_err(failure)?;
        let operation = async {
            self.client
                .ensure_skill_script_network_policy(&self.policy.namespace)
                .await?;
            let mut pod = self
                .client
                .create_skill_script(&self.policy, &identity, spec)
                .await?;
            let uid = pod.metadata.uid.clone().ok_or(ControlError::Identity)?;
            let startup_timeout = self.policy.startup_timeout(Duration::from_mins(1));
            self.client
                .hydrate_skill_script(
                    &identity,
                    &uid,
                    skill_tar,
                    input_tar,
                    wheels_tar,
                    startup_timeout,
                )
                .await?;
            loop {
                if pod
                    .status
                    .as_ref()
                    .and_then(|status| status.container_statuses.as_ref())
                    .is_some_and(|states| {
                        states.iter().any(|state| {
                            state.name == "code"
                                && state
                                    .state
                                    .as_ref()
                                    .is_some_and(|state| state.running.is_some())
                        })
                    })
                {
                    break;
                }
                if self.client.terminated(&identity, &uid).await? {
                    return Err(ControlError::Helper);
                }
                tokio::time::sleep(Duration::from_millis(250)).await;
                pod = self
                    .client
                    .observe(&identity, Some(&uid))
                    .await?
                    .ok_or(ControlError::Identity)?;
            }
            self.client
                .lifecycle(
                    &identity,
                    &uid,
                    LifecycleCommand::Prepare,
                    Some(code),
                    Some(runner),
                )
                .await?;
            Ok(())
        };
        tokio::time::timeout(
            self.policy.startup_timeout(Duration::from_mins(2)),
            operation,
        )
        .await
        .map_err(|_| failure(ControlError::Timeout))?
        .map_err(failure)
    }
    async fn export_skill_outputs(&self, job: &CodeJobIdentity) -> Result<Vec<u8>, SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .export_skill_outputs(
                &identity,
                &uid,
                crate::sandbox::skill_script_runtime::SKILL_OUTPUT_TAR_MAX_BYTES,
            )
            .await
            .map_err(failure)
    }
    async fn prepare_workspace(
        &self,
        job: &CodeJobIdentity,
        manifest: &Manifest,
        root: &str,
    ) -> Result<(), SandboxError> {
        self.prepare_repository(job, manifest, root, None).await
    }
    async fn prepare_compiled_workspace(
        &self,
        job: &CodeJobIdentity,
        manifest: &Manifest,
        purpose: &str,
        control_sha256: &str,
        policy_revision: &str,
        root: &str,
    ) -> Result<(), SandboxError> {
        if !self.compilation {
            return Err(failure(ControlError::Identity));
        }
        self.prepare_repository(
            job,
            manifest,
            root,
            Some((purpose, control_sha256, policy_revision)),
        )
        .await
    }
    async fn workspace_command(
        &self,
        job: &CodeJobIdentity,
        root: &str,
        operation: crate::sandbox::runtime_workspace::WorkspaceOperation,
        index: Option<u32>,
        payload: &[u8],
    ) -> Result<Vec<u8>, SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        let header = crate::sandbox::runtime_workspace::header(
            job,
            root,
            operation,
            index,
            payload.len(),
            Some(&uid),
        )?;
        self.client
            .repository_command(
                &self.policy,
                &identity,
                &uid,
                root,
                operation,
                &header,
                payload,
            )
            .await
            .map_err(failure)
    }
    async fn workspace_hydrated(
        &self,
        job: &CodeJobIdentity,
        root: &str,
    ) -> Result<bool, SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .repository_hydrated(&self.policy, &identity, &uid, root)
            .await
            .map_err(failure)
    }
    async fn workspace_prepared(
        &self,
        job: &CodeJobIdentity,
        root: &str,
    ) -> Result<bool, SandboxError> {
        if !self.workspace_hydrated(job, root).await? {
            return Ok(false);
        }
        self.prepared(job).await
    }
    async fn complete_workspace(
        &self,
        job: &CodeJobIdentity,
        root: &str,
        manifest: &Manifest,
    ) -> Result<(), SandboxError> {
        if !self.workspace_hydrated(job, root).await? {
            return Err(failure(ControlError::Running));
        }
        let (identity, uid) = self.bound(job).map_err(failure)?;
        let (code, runner) = files(manifest).map_err(failure)?;
        let operation = async {
            loop {
                let pod = self
                    .client
                    .observe(&identity, Some(&uid))
                    .await?
                    .ok_or(ControlError::Identity)?;
                let value = serde_json::to_value(&pod).map_err(|_| ControlError::Identity)?;
                super::workspace::validate(&value, &identity, &self.policy, root)?;
                if !super::workspace::helper_completed(&value) {
                    return Err(ControlError::Identity);
                }
                if pod
                    .status
                    .as_ref()
                    .and_then(|v| v.container_statuses.as_ref())
                    .is_some_and(|states| {
                        states.len() == 1
                            && states[0].name == "code"
                            && states[0]
                                .state
                                .as_ref()
                                .is_some_and(|state| state.running.is_some())
                    })
                {
                    break;
                }
                if self.client.terminated(&identity, &uid).await? {
                    return Err(ControlError::Helper);
                }
                tokio::time::sleep(Duration::from_millis(250)).await;
            }
            self.client
                .lifecycle(
                    &identity,
                    &uid,
                    LifecycleCommand::Prepare,
                    Some(code),
                    Some(runner),
                )
                .await?;
            Ok(())
        };
        tokio::time::timeout(
            self.policy.startup_timeout(Duration::from_mins(1)),
            operation,
        )
        .await
        .map_err(|_| failure(ControlError::Timeout))?
        .map_err(failure)
    }
    async fn workspace_volume_identity(
        &self,
        job: &CodeJobIdentity,
        root: &str,
    ) -> Result<crate::sandbox::runtime_workspace::WorkspaceVolumeIdentity, SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        let pod = self
            .client
            .observe(&identity, Some(&uid))
            .await
            .map_err(failure)?
            .ok_or_else(|| failure(ControlError::Identity))?;
        super::workspace::validate(
            &serde_json::to_value(&pod).map_err(|_| failure(ControlError::Identity))?,
            &identity,
            &self.policy,
            root,
        )
        .map_err(|_| failure(ControlError::Identity))?;
        Ok(crate::sandbox::runtime_workspace::WorkspaceVolumeIdentity {
            backend: crate::sandbox::ledger::WorkspaceBackend::Kubernetes,
            volume_name: "repository".into(),
            owner_token: uid.clone(),
            creation_token: uid,
        })
    }
    async fn cleanup_workspace(
        &self,
        job: &CodeJobIdentity,
        receipt: &crate::sandbox::ledger::WorkspaceRuntimeReceipt,
    ) -> Result<(), SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        if receipt.backend != crate::sandbox::ledger::WorkspaceBackend::Kubernetes
            || receipt.original_runtime_id
                != job
                    .runtime_id()
                    .ok_or_else(|| failure(ControlError::Identity))?
            || receipt.volume_name != "repository"
            || receipt.volume_owner_token != uid
            || receipt.volume_creation_token != uid
            || receipt.job_key != identity.job
            || receipt.request_digest != identity.request
        {
            return Err(failure(ControlError::Identity));
        }
        if let Some(pod) = self
            .client
            .observe(&identity, Some(&uid))
            .await
            .map_err(failure)?
        {
            super::workspace::validate(
                &serde_json::to_value(&pod).map_err(|_| failure(ControlError::Identity))?,
                &identity,
                &self.policy,
                &receipt.manifest_sha256,
            )
            .map_err(|_| failure(ControlError::Identity))?;
            self.client
                .cleanup(&identity, &uid)
                .await
                .map_err(failure)?;
        }
        Ok(())
    }
    async fn prepare_compiled(
        &self,
        job: &CodeJobIdentity,
        manifest: &Manifest,
        purpose: &str,
        control_sha256: &str,
        policy_revision: &str,
    ) -> Result<(), SandboxError> {
        if !self.compilation {
            return Err(failure(ControlError::Identity));
        }
        self.prepare_inner(
            job,
            manifest,
            Some((purpose, control_sha256, policy_revision)),
        )
        .await
    }
    async fn validate_compiled_launch(
        &self,
        job: &CodeJobIdentity,
        purpose: &str,
        control_sha256: &str,
        policy_revision: &str,
    ) -> Result<(), SandboxError> {
        if !self.compilation {
            return Err(failure(ControlError::Identity));
        }
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .verify_compiled_launch(
                &self.policy,
                &identity,
                &uid,
                (purpose, control_sha256, policy_revision),
            )
            .await
            .map_err(failure)
    }
    async fn compiled_descriptor_probe(
        &self,
        job: &CodeJobIdentity,
    ) -> Result<Option<Vec<u8>>, SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .compiled_descriptor_probe(&identity, &uid)
            .await
            .map_err(failure)
    }
    async fn compiled_transfer(
        &self,
        job: &CodeJobIdentity,
        operation: crate::sandbox::compiled_snapshot::SnapshotOperation,
        control_json: &[u8],
        bytes: u64,
        sha256: Option<&str>,
        reader: &mut (dyn tokio::io::AsyncRead + Unpin + Send),
        writer: &mut (dyn tokio::io::AsyncWrite + Unpin + Send),
    ) -> Result<(), SandboxError> {
        use crate::sandbox::compiled_snapshot::{
            ContentSha256, Control, Purpose, SnapshotOperation,
        };
        let (identity, uid) = self.bound(job).map_err(failure)?;
        let control: Control =
            serde_json::from_slice(control_json).map_err(|_| failure(ControlError::Identity))?;
        control
            .validate(if control.descriptor_sha256.is_some() {
                Purpose::Execute
            } else {
                Purpose::Compile
            })
            .map_err(|_| failure(ControlError::Identity))?;
        self.validate_compiled_launch(
            job,
            if control.descriptor_sha256.is_some() {
                "execute"
            } else {
                "compile"
            },
            ContentSha256::of(control_json).as_str(),
            &control.binding.policy_revision,
        )
        .await?;
        let hash = sha256
            .map(|value| ContentSha256::parse(value.into()))
            .transpose()
            .map_err(|_| failure(ControlError::Identity))?;
        let header = operation
            .header(
                &control,
                if matches!(operation, SnapshotOperation::Status) {
                    0
                } else {
                    bytes
                },
                hash.as_ref(),
                Some((&uid, &identity.request)),
            )
            .map_err(|_| failure(ControlError::Identity))?;
        self.client
            .compiled_transfer(
                &identity,
                &uid,
                operation.command(),
                &header,
                bytes,
                reader,
                writer,
                operation.importing(),
            )
            .await
            .map_err(failure)
    }
    async fn prepared(&self, job: &CodeJobIdentity) -> Result<bool, SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client
            .lifecycle(&identity, &uid, LifecycleCommand::Prepared, None, None)
            .await
            .map_err(failure)
    }
    async fn dispatch(&self, job: &CodeJobIdentity) -> Result<(), SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        if self
            .client
            .terminated(&identity, &uid)
            .await
            .map_err(failure)?
        {
            return Ok(());
        }
        self.client
            .lifecycle(&identity, &uid, LifecycleCommand::Dispatch, None, None)
            .await
            .map_err(failure)?;
        Ok(())
    }
    async fn receipt(&self, job: &CodeJobIdentity) -> Result<Option<Vec<u8>>, SandboxError> {
        let (identity, uid) = self.bound(job).map_err(failure)?;
        self.client.receipt(&identity, &uid).await.map_err(failure)
    }
    async fn terminate(&self, job: &CodeJobIdentity) -> Result<(), SandboxError> {
        let (identity, bound_uid) = self.identity(job).map_err(failure)?;
        let Some(pod) = self
            .client
            .observe(&identity, bound_uid.as_deref())
            .await
            .map_err(failure)?
        else {
            // No bound runtime means dispatch was never permitted. A known UID
            // disappearing, however, cannot prove that its remote process stopped.
            return if bound_uid.is_none() {
                Ok(())
            } else {
                Err(failure(ControlError::Running))
            };
        };
        let uid = pod
            .metadata
            .uid
            .ok_or_else(|| failure(ControlError::Identity))?;
        self.client
            .request_stop(&identity, &uid)
            .await
            .map_err(failure)?;
        let wait = async {
            while !self.client.terminated(&identity, &uid).await? {
                tokio::time::sleep(Duration::from_millis(250)).await;
            }
            Ok(())
        };
        tokio::time::timeout(Duration::from_secs(15), wait)
            .await
            .map_err(|_| failure(ControlError::Timeout))?
            .map_err(failure)
    }
    async fn cleanup(&self, job: &CodeJobIdentity) -> Result<(), SandboxError> {
        let (identity, bound_uid) = self.identity(job).map_err(failure)?;
        let Some(pod) = self
            .client
            .observe(&identity, bound_uid.as_deref())
            .await
            .map_err(failure)?
        else {
            return Ok(());
        };
        let uid = pod
            .metadata
            .uid
            .ok_or_else(|| failure(ControlError::Identity))?;
        self.client.cleanup(&identity, &uid).await.map_err(failure)
    }
}

fn expected_platform_from_selector(
    node_selector: &std::collections::BTreeMap<String, String>,
) -> Result<Option<crate::sandbox::native_bundle::NativePlatform>, ControlError> {
    if let Some(os) = node_selector.get("kubernetes.io/os")
        && os != "linux"
    {
        return Err(ControlError::Identity);
    }
    let Some(arch) = node_selector.get("kubernetes.io/arch") else {
        return Ok(None);
    };
    let platform = crate::sandbox::native_bundle::NativePlatform {
        os: "linux".to_owned(),
        arch: arch.clone(),
        abi: "gnu".to_owned(),
    };
    platform.validate().map_err(|_| ControlError::Identity)?;
    Ok(Some(platform))
}

fn verify_wheels_tar_platform(
    wheels_tar: &[u8],
    expected: &crate::sandbox::native_bundle::NativePlatform,
) -> Result<(), ControlError> {
    use std::io::Read as _;
    const MAX_LOCK_BYTES: usize = 4 * 1024 * 1024;
    let mut archive = tar::Archive::new(std::io::Cursor::new(wheels_tar));
    let mut lock_bytes: Option<Vec<u8>> = None;
    for entry in archive.entries().map_err(|_| ControlError::Identity)? {
        let mut entry = entry.map_err(|_| ControlError::Identity)?;
        let raw_path = entry
            .path()
            .map_err(|_| ControlError::Identity)?
            .to_str()
            .ok_or(ControlError::Identity)?
            .to_owned();
        let path = raw_path.strip_prefix("./").unwrap_or(&raw_path);
        if path != "bundle.json" {
            continue;
        }
        if lock_bytes.is_some() || !entry.header().entry_type().is_file() {
            return Err(ControlError::Identity);
        }
        let size = entry.header().size().map_err(|_| ControlError::Identity)?;
        if size == 0 || size > MAX_LOCK_BYTES as u64 {
            return Err(ControlError::Identity);
        }
        let mut buf = Vec::new();
        (&mut entry)
            .take(MAX_LOCK_BYTES as u64 + 1)
            .read_to_end(&mut buf)
            .map_err(|_| ControlError::Identity)?;
        lock_bytes = Some(buf);
    }
    let lock_bytes = lock_bytes.ok_or(ControlError::Identity)?;
    if !crate::sandbox::dependency_cache::matches_lock_platform(&lock_bytes, expected) {
        return Err(ControlError::Identity);
    }
    Ok(())
}

fn files(manifest: &Manifest) -> Result<(&str, &str), ControlError> {
    if manifest.entries.len() != 2 {
        return Err(ControlError::Identity);
    }
    let mut code = None;
    let mut job = None;
    for entry in &manifest.entries {
        let ManifestEntry::File { path, content } = entry else {
            return Err(ControlError::Identity);
        };
        let value = std::str::from_utf8(content).map_err(|_| ControlError::Identity)?;
        match path.as_str() {
            ".elitea-code.json" if code.is_none() && value.len() <= 1024 * 1024 => {
                code = Some(value);
            }
            ".elitea-job.json" if job.is_none() && value.len() <= 64 * 1024 => job = Some(value),
            _ => return Err(ControlError::Identity),
        }
    }
    Ok((
        code.ok_or(ControlError::Identity)?,
        job.ok_or(ControlError::Identity)?,
    ))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn runtime() -> KubernetesRuntime {
        let client = kube::Client::new(
            tower::service_fn(|_: http::Request<kube::client::Body>| async {
                Ok::<_, std::convert::Infallible>(http::Response::new(http_body_util::Full::new(
                    bytes::Bytes::from_static(b"{}"),
                )))
            }),
            "execution",
        );
        KubernetesRuntime::new(
            client,
            PodPolicy {
                namespace: "execution".into(),
                image: format!("registry/code@sha256:{}", "a".repeat(64)),
                runtime_class: "sandbox".into(),
                node_selector: std::collections::BTreeMap::from([(
                    "sandbox".into(),
                    "true".into(),
                )]),
                tolerations: Vec::new(),
                image_pull_policy: crate::sandbox::kubernetes::ImagePullPolicy::default(),
                image_pull_secrets: Vec::new(),
                startup_timeout_seconds: None,
                allow_empty_node_selector: false,
                expanded_harvester_resources: false,
                memory_bytes: 512 * 1024 * 1024,
                workspace_bytes: 256 * 1024 * 1024,
                cpu_millis: 1000,
                timeout_seconds: 60,
            },
            "cluster-a".into(),
            false,
        )
        .unwrap()
    }

    #[tokio::test]
    async fn durable_identity_cannot_move_to_another_cluster_or_namespace() {
        let runtime = runtime();
        let job = CodeJobIdentity::new("a".repeat(64), "b".repeat(64)).unwrap();
        for identity in [
            "kube:cluster-b:execution:uid",
            "kube:cluster-a:other:uid",
            "kube:cluster-a:execution:",
        ] {
            let bound = job.clone().with_runtime_id(identity.into()).unwrap();
            assert!(runtime.identity(&bound).is_err());
        }
        let bound = job
            .with_runtime_id("kube:cluster-a:execution:original".into())
            .unwrap();
        assert_eq!(runtime.bound(&bound).unwrap().1, "original");
    }

    #[test]
    fn preparation_accepts_only_the_two_fixed_files() {
        let manifest = Manifest::new(vec![
            ManifestEntry::File {
                path: ".elitea-code.json".into(),
                content: serde_json::to_vec(&json!({"source":"private"})).unwrap(),
            },
            ManifestEntry::File {
                path: ".elitea-job.json".into(),
                content: b"{}".to_vec(),
            },
        ]);
        assert!(files(&manifest).is_ok());
        let mut malicious = manifest.clone();
        malicious.entries[0] = ManifestEntry::File {
            path: "../escape".into(),
            content: vec![],
        };
        assert!(files(&malicious).is_err());
        let mut duplicate = manifest;
        duplicate.entries[1] = duplicate.entries[0].clone();
        assert!(files(&duplicate).is_err());
    }

    /// A fake API server: the `RuntimeClass` read answers `class` (a handler,
    /// or 404 for `None`); every Pod create is counted and refused with 500,
    /// so a test sees whether a code Pod would have been created.
    fn isolation_api(
        class: Option<&'static str>,
    ) -> (kube::Client, std::sync::Arc<std::sync::atomic::AtomicUsize>) {
        use std::sync::atomic::{AtomicUsize, Ordering};
        let creates = std::sync::Arc::new(AtomicUsize::new(0));
        let counted = std::sync::Arc::clone(&creates);
        let client = kube::Client::new(
            tower::service_fn(move |request: http::Request<kube::client::Body>| {
                let counted = std::sync::Arc::clone(&counted);
                async move {
                    let path = request.uri().path().to_owned();
                    let (status, body) = if path == "/apis/node.k8s.io/v1/runtimeclasses/sandbox" {
                        match class {
                            Some(handler) => (
                                200,
                                json!({"apiVersion":"node.k8s.io/v1","kind":"RuntimeClass",
                                       "metadata":{"name":"sandbox"},"handler":handler}),
                            ),
                            None => (
                                404,
                                json!({"kind":"Status","apiVersion":"v1","status":"Failure",
                                       "reason":"NotFound","message":"test","code":404}),
                            ),
                        }
                    } else {
                        assert_eq!(request.method(), http::Method::POST, "{path}");
                        assert_eq!(path, "/api/v1/namespaces/execution/pods");
                        counted.fetch_add(1, Ordering::SeqCst);
                        (
                            500,
                            json!({"kind":"Status","apiVersion":"v1","status":"Failure",
                                   "reason":"InternalError","message":"test","code":500}),
                        )
                    };
                    Ok::<_, std::convert::Infallible>(
                        http::Response::builder()
                            .status(status)
                            .body(http_body_util::Full::new(bytes::Bytes::from(
                                serde_json::to_vec(&body).unwrap(),
                            )))
                            .unwrap(),
                    )
                }
            }),
            "execution",
        );
        (client, creates)
    }

    fn runtime_on(client: kube::Client) -> KubernetesRuntime {
        let mut runtime = runtime();
        runtime.isolation = Gate::new(client.clone(), "sandbox".into(), PodKind::Code);
        runtime.client = KubernetesClient::new(client, "execution".into());
        runtime
    }

    fn code_manifest() -> Manifest {
        Manifest::new(vec![
            ManifestEntry::File {
                path: ".elitea-code.json".into(),
                content: b"{}".to_vec(),
            },
            ManifestEntry::File {
                path: ".elitea-job.json".into(),
                content: b"{}".to_vec(),
            },
        ])
    }

    /// A missing `RuntimeClass` and a non-sandbox handler refuse the code job
    /// before any Pod is created, with the typed isolation error; an approved
    /// handler lets the create go ahead.
    #[tokio::test]
    async fn code_pods_verify_the_runtime_class_before_creation() {
        use std::sync::atomic::Ordering;
        let job = CodeJobIdentity::new("a".repeat(64), "b".repeat(64)).unwrap();
        let isolation = ControlError::Isolation.to_string();
        for class in [None, Some("runc"), Some("crun")] {
            let (client, creates) = isolation_api(class);
            let runtime = runtime_on(client);
            assert!(matches!(
                runtime.isolating().await,
                Err(ControlError::Isolation)
            ));
            let refused = runtime
                .prepare_inner(&job, &code_manifest(), None)
                .await
                .unwrap_err();
            assert!(
                refused.to_string().contains(&isolation),
                "{class:?}: {refused}"
            );
            assert_eq!(creates.load(Ordering::SeqCst), 0, "{class:?}");
        }
        for handler in ["runsc", "gvisor", "kata-qemu"] {
            let (client, creates) = isolation_api(Some(handler));
            let runtime = runtime_on(client);
            assert!(runtime.isolating().await.is_ok(), "{handler}");
            let outcome = runtime
                .prepare_inner(&job, &code_manifest(), None)
                .await
                .unwrap_err();
            // The fake refuses the create itself: the isolation gate passed.
            assert!(
                !outcome.to_string().contains(&isolation),
                "{handler}: {outcome}"
            );
            assert_eq!(creates.load(Ordering::SeqCst), 1, "{handler}");
        }
    }

    fn test_skill_script_spec() -> crate::sandbox::skill_script::SkillScriptSpec {
        crate::sandbox::skill_script::SkillScriptSpec {
            skill_version_id: elitea_object_ids::SkillVersionId::from_test_number(42),
            manifest_sha256: "c".repeat(64),
            script_path: "scripts/plot.py".into(),
            args: vec![],
            input_artifacts: vec![],
            env_empty: true,
            network_none: true,
            dependency_bundle_sha256: None,
            timeout_seconds: 30,
            stdin_sha256: None,
        }
    }

    #[tokio::test]
    async fn skill_script_pods_enforce_runtime_class_and_deny_network_policy() {
        use http_body_util::BodyExt as _;
        use std::sync::{
            Arc,
            atomic::{AtomicUsize, Ordering},
        };
        let spec = test_skill_script_spec();
        let job = CodeJobIdentity::new("a".repeat(64), "b".repeat(64)).unwrap();

        // Non-sandbox RuntimeClass refuses before any NetworkPolicy or Pod API call.
        let (bad_client, bad_creates) = isolation_api(Some("runc"));
        let bad_runtime = runtime_on(bad_client);
        let err = bad_runtime
            .prepare_skill_script(&job, &code_manifest(), &spec, &[], &[], None)
            .await
            .unwrap_err();
        assert!(
            err.to_string()
                .contains(&ControlError::Isolation.to_string())
        );
        assert_eq!(bad_creates.load(Ordering::SeqCst), 0);

        // With gVisor RuntimeClass, NetworkPolicy is applied BEFORE Pod creation.
        let np_creates = Arc::new(AtomicUsize::new(0));
        let pod_creates = Arc::new(AtomicUsize::new(0));
        let np_seen = Arc::clone(&np_creates);
        let pod_seen = Arc::clone(&pod_creates);
        let good_client = kube::Client::new(
            tower::service_fn(move |request: http::Request<kube::client::Body>| {
                let np_seen = Arc::clone(&np_seen);
                let pod_seen = Arc::clone(&pod_seen);
                async move {
                    let path = request.uri().path().to_owned();
                    let (status, body) = if path == "/apis/node.k8s.io/v1/runtimeclasses/sandbox" {
                        (
                            200,
                            json!({"apiVersion":"node.k8s.io/v1","kind":"RuntimeClass",
                                   "metadata":{"name":"sandbox"},"handler":"gvisor"}),
                        )
                    } else if path
                        == "/apis/networking.k8s.io/v1/namespaces/execution/networkpolicies/elitea-code-deny-network"
                    {
                        assert_eq!(request.method(), http::Method::GET);
                        (
                            404,
                            json!({"kind":"Status","apiVersion":"v1","status":"Failure",
                                   "reason":"NotFound","message":"not found","code":404}),
                        )
                    } else if path
                        == "/apis/networking.k8s.io/v1/namespaces/execution/networkpolicies"
                    {
                        assert_eq!(request.method(), http::Method::POST);
                        let raw = request.into_body().collect().await.unwrap().to_bytes();
                        let np: serde_json::Value = serde_json::from_slice(&raw).unwrap();
                        assert_eq!(np["metadata"]["name"], "elitea-skill-script-deny-all");
                        assert_eq!(np["spec"]["policyTypes"], json!(["Ingress", "Egress"]));
                        np_seen.fetch_add(1, Ordering::SeqCst);
                        (201, np)
                    } else if path == "/api/v1/namespaces/execution/pods" {
                        assert_eq!(request.method(), http::Method::POST);
                        assert_eq!(np_seen.load(Ordering::SeqCst), 1);
                        let raw = request.into_body().collect().await.unwrap().to_bytes();
                        let mut pod: serde_json::Value = serde_json::from_slice(&raw).unwrap();
                        assert_eq!(pod["spec"]["runtimeClassName"], "sandbox");
                        assert_eq!(pod["spec"]["initContainers"][0]["name"], "skill-hydrator");
                        assert_eq!(pod["spec"]["containers"][1]["name"], "output-harvester");
                        assert_eq!(pod["spec"]["containers"][0]["env"], json!([]));
                        pod["metadata"]["uid"] = json!("skill-uid-created");
                        pod_seen.fetch_add(1, Ordering::SeqCst);
                        (
                            500,
                            json!({"kind":"Status","apiVersion":"v1","status":"Failure","reason":"StopAfterVerify","code":500}),
                        )
                    } else {
                        panic!("unexpected K8s call: {path}");
                    };
                    Ok::<_, std::convert::Infallible>(
                        http::Response::builder()
                            .status(status)
                            .body(http_body_util::Full::new(bytes::Bytes::from(
                                serde_json::to_vec(&body).unwrap(),
                            )))
                            .unwrap(),
                    )
                }
            }),
            "execution",
        );
        let good_runtime = runtime_on(good_client);
        let err = good_runtime
            .prepare_skill_script(&job, &code_manifest(), &spec, &[], &[], None)
            .await
            .unwrap_err();
        assert!(
            !err.to_string()
                .contains(&ControlError::Isolation.to_string())
        );
        assert_eq!(np_creates.load(Ordering::SeqCst), 1);
        assert_eq!(pod_creates.load(Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn skill_script_pods_reject_mismatched_wheels_platform_before_api_calls() {
        let mut tar_bytes = Vec::new();
        {
            let mut builder = tar::Builder::new(&mut tar_bytes);
            let bundle_json = br#"{"platform":{"os":"linux","arch":"amd64","abi":"gnu"}}"#;
            let mut header = tar::Header::new_gnu();
            header.set_size(bundle_json.len() as u64);
            header.set_mode(0o644);
            header.set_cksum();
            builder
                .append_data(&mut header, "bundle.json", &bundle_json[..])
                .unwrap();
            builder.finish().unwrap();
        }
        let (client, creates) = isolation_api(Some("gvisor"));
        let mut rt = runtime_on(client);
        rt.policy
            .node_selector
            .insert("kubernetes.io/arch".into(), "arm64".into());
        let mut spec = test_skill_script_spec();
        spec.dependency_bundle_sha256 = Some("d".repeat(64));
        let job = CodeJobIdentity::new("a".repeat(64), "b".repeat(64)).unwrap();

        let err = rt
            .prepare_skill_script(&job, &code_manifest(), &spec, &[], &[], Some(&tar_bytes))
            .await
            .unwrap_err();
        assert!(
            err.to_string()
                .contains(&ControlError::Identity.to_string())
        );
        assert_eq!(creates.load(std::sync::atomic::Ordering::SeqCst), 0);

        rt.policy
            .node_selector
            .insert("kubernetes.io/arch".into(), "amd64".into());
        let expected = expected_platform_from_selector(&rt.policy.node_selector)
            .unwrap()
            .unwrap();
        assert!(verify_wheels_tar_platform(&tar_bytes, &expected).is_ok());

        // Missing kubernetes.io/arch returns None; non-linux kubernetes.io/os fails closed.
        rt.policy.node_selector.remove("kubernetes.io/arch");
        assert_eq!(
            expected_platform_from_selector(&rt.policy.node_selector).unwrap(),
            None
        );
        rt.policy
            .node_selector
            .insert("kubernetes.io/os".into(), "windows".into());
        assert!(expected_platform_from_selector(&rt.policy.node_selector).is_err());
        rt.policy
            .node_selector
            .insert("kubernetes.io/os".into(), "linux".into());
        rt.policy
            .node_selector
            .insert("kubernetes.io/arch".into(), "amd64".into());
        assert!(expected_platform_from_selector(&rt.policy.node_selector).is_ok());

        // Duplicate bundle.json inside wheels tar fails closed.
        let mut dup_tar = Vec::new();
        {
            let mut builder = tar::Builder::new(&mut dup_tar);
            let bundle_json = br#"{"platform":{"os":"linux","arch":"amd64","abi":"gnu"}}"#;
            for _ in 0..2 {
                let mut header = tar::Header::new_gnu();
                header.set_size(bundle_json.len() as u64);
                header.set_mode(0o644);
                header.set_cksum();
                builder
                    .append_data(&mut header, "bundle.json", &bundle_json[..])
                    .unwrap();
            }
            builder.finish().unwrap();
        }
        assert!(verify_wheels_tar_platform(&dup_tar, &expected).is_err());

        // Symlink bundle.json inside wheels tar fails closed.
        let mut sym_tar = Vec::new();
        {
            let mut builder = tar::Builder::new(&mut sym_tar);
            let mut header = tar::Header::new_gnu();
            header.set_entry_type(tar::EntryType::Symlink);
            header.set_size(0);
            header.set_mode(0o777);
            header.set_link_name("/etc/passwd").unwrap();
            header.set_cksum();
            builder
                .append_data(&mut header, "bundle.json", std::io::empty())
                .unwrap();
            builder.finish().unwrap();
        }
        assert!(verify_wheels_tar_platform(&sym_tar, &expected).is_err());
    }

    #[test]
    fn verify_wheels_tar_platform_requires_single_dot_slash() {
        let expected = crate::sandbox::native_bundle::NativePlatform {
            os: "linux".into(),
            arch: "amd64".into(),
            abi: "gnu".into(),
        };
        let build_bundle_tar = |name: &str| -> Vec<u8> {
            let mut out = Vec::new();
            {
                let mut builder = tar::Builder::new(&mut out);
                let bundle_json = br#"{"platform":{"os":"linux","arch":"amd64","abi":"gnu"}}"#;
                let mut header = tar::Header::new_gnu();
                header.set_size(bundle_json.len() as u64);
                header.set_mode(0o644);
                // Write the raw header name directly so tar::Builder does not normalize `././`.
                let mut name_bytes = [0_u8; 100];
                let raw = name.as_bytes();
                name_bytes[..raw.len()].copy_from_slice(raw);
                header.as_gnu_mut().unwrap().name = name_bytes;
                header.set_cksum();
                builder.append(&header, &bundle_json[..]).unwrap();
                builder.finish().unwrap();
            }
            out
        };
        assert!(verify_wheels_tar_platform(&build_bundle_tar("./bundle.json"), &expected).is_ok());
        assert!(
            verify_wheels_tar_platform(&build_bundle_tar("././bundle.json"), &expected).is_err()
        );
    }
}
