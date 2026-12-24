//! Typed Kubernetes control operations. The receipt owner decides when cleanup is safe.
use super::{InvalidWorkload, PodIdentity, PodPolicy, confirmed_terminated};
use k8s_openapi::api::core::v1::Pod;
use k8s_openapi::api::networking::v1::NetworkPolicy;
use kube::{
    Api, Client,
    api::{AttachParams, DeleteParams, LogParams, Patch, PatchParams, PostParams, Preconditions},
};
use std::time::Duration;

const API_TIMEOUT: Duration = Duration::from_secs(15);
const CONFLICT_ATTEMPTS: usize = 5;

#[path = "dependency_content.rs"]
mod dependency_content;
#[path = "platform_client.rs"]
mod platform_client;
#[path = "repository_content.rs"]
mod repository_content;

#[derive(Clone, Copy, Debug, thiserror::Error)]
pub enum ControlError {
    #[error("Kubernetes sandbox workload identity does not match the durable execution")]
    Identity,
    #[error("Kubernetes sandbox API request failed")]
    Api,
    #[error("Kubernetes sandbox API request timed out; its outcome must be reconciled")]
    Timeout,
    #[error("Kubernetes sandbox termination is not confirmed")]
    Running,
    #[error("Kubernetes sandbox helper failed or exceeded its output bound")]
    Helper,
    #[error("Kubernetes sandbox receipt is malformed or exceeds its size limit")]
    Receipt,
    /// The code Pod's `RuntimeClass` is missing, unreadable or not a sandbox
    /// runtime; the supervisor log names the `RuntimeClass` and why.
    #[error(
        "Kubernetes sandbox RuntimeClass does not isolate code Pods; the code job is refused before any Pod exists"
    )]
    Isolation,
}

impl From<InvalidWorkload> for ControlError {
    fn from(_: InvalidWorkload) -> Self {
        Self::Identity
    }
}

#[derive(Clone, Copy)]
pub enum LifecycleCommand {
    Prepare,
    Prepared,
    Dispatch,
}
impl LifecycleCommand {
    fn argument(self) -> &'static str {
        match self {
            Self::Prepare => "--prepare",
            Self::Prepared => "--prepared",
            Self::Dispatch => "--dispatch",
        }
    }
}

/// One pooled client per supervisor profile. Credentials never enter execution Pods.
pub struct KubernetesClient {
    pods: Api<Pod>,
    network_policies: Api<NetworkPolicy>,
    namespace: String,
}

impl KubernetesClient {
    #[must_use]
    pub fn new(client: Client, namespace: String) -> Self {
        Self {
            pods: Api::namespaced(client.clone(), &namespace),
            network_policies: Api::namespaced(client, &namespace),
            namespace,
        }
    }

    /// Observe a workload by name and verify its immutable execution fingerprints.
    /// # Errors
    /// Rejects replacement Pods and unknown API outcomes. Only Kubernetes `NotFound` means absent.
    pub async fn observe(
        &self,
        identity: &PodIdentity,
        uid: Option<&str>,
    ) -> Result<Option<Pod>, ControlError> {
        let pod = tokio::time::timeout(API_TIMEOUT, self.pods.get_opt(&identity.name))
            .await
            .map_err(|_| ControlError::Timeout)?
            .map_err(|_| ControlError::Api)?;
        if let Some(pod) = &pod {
            validate(pod, identity, &self.namespace, uid)?;
        }
        Ok(pod)
    }

    /// Create an inert Pod. A conflict requires observation, never replacement.
    /// # Errors
    /// Timeout has an unknown outcome. Reconcile the same name before another attempt.
    pub async fn create(
        &self,
        policy: &PodPolicy,
        identity: &PodIdentity,
    ) -> Result<Pod, ControlError> {
        self.create_with_compiled_launch(policy, identity, None)
            .await
    }
    pub(crate) async fn create_with_compiled_launch(
        &self,
        policy: &PodPolicy,
        identity: &PodIdentity,
        launch: Option<(&str, &str, &str)>,
    ) -> Result<Pod, ControlError> {
        self.create_with_repository(policy, identity, launch, None)
            .await
    }
    pub(super) async fn create_with_repository(
        &self,
        policy: &PodPolicy,
        identity: &PodIdentity,
        launch: Option<(&str, &str, &str)>,
        repository: Option<&str>,
    ) -> Result<Pod, ControlError> {
        if policy.namespace != self.namespace {
            return Err(ControlError::Identity);
        }
        let mut workload = match repository {
            Some(root) => policy.workload_repository(identity, root)?,
            None => policy.workload(identity)?,
        };
        let expected = launch
            .map(|launch| compiled_launch_values(&policy.image, launch))
            .transpose()?;
        if let Some(env) = &expected {
            workload["spec"]["containers"][0]["env"]
                .as_array_mut()
                .ok_or(ControlError::Identity)?
                .extend(env.iter().cloned());
        }
        let pod: Pod = serde_json::from_value(workload).map_err(|_| ControlError::Identity)?;
        let result =
            tokio::time::timeout(API_TIMEOUT, self.pods.create(&PostParams::default(), &pod))
                .await
                .map_err(|_| ControlError::Timeout)?;
        let created = match result {
            Ok(pod) => pod,
            Err(kube::Error::Api(error)) if error.code == 409 => self
                .observe(identity, None)
                .await?
                .ok_or(ControlError::Identity)?,
            Err(_) => return Err(ControlError::Api),
        };
        validate(&created, identity, &self.namespace, None)?;
        if let Some(expected) = expected {
            validate_compiled_values(&created, &policy.image, &expected)?;
        }
        if let Some(root) = repository {
            let value = serde_json::to_value(&created).map_err(|_| ControlError::Identity)?;
            super::workspace::validate(&value, identity, policy, root)?;
        }
        Ok(created)
    }

    /// Ensure the namespace default-deny egress/ingress `NetworkPolicy` for
    /// skill-script sandboxes exists before creating any skill-script Pod.
    /// # Errors
    /// Rejects invalid namespaces or API failures.
    pub async fn ensure_skill_script_network_policy(
        &self,
        namespace: &str,
    ) -> Result<(), ControlError> {
        if namespace != self.namespace {
            return Err(ControlError::Identity);
        }
        match tokio::time::timeout(
            API_TIMEOUT,
            self.network_policies.get_opt("elitea-code-deny-network"),
        )
        .await
        .map_err(|_| ControlError::Timeout)?
        {
            Ok(Some(_)) => return Ok(()),
            // Helm's `elitea-code-supervisor` Role grants pod/exec/log verbs only
            // because the boundary chart owns `elitea-code-deny-network`.
            Err(kube::Error::Api(error)) if error.code == 403 => return Ok(()),
            Ok(None) => {}
            Err(_) => return Err(ControlError::Api),
        }
        let policy_val = super::skill_script_deny_network_policy(namespace)?;
        let np: NetworkPolicy =
            serde_json::from_value(policy_val).map_err(|_| ControlError::Identity)?;
        let res = tokio::time::timeout(
            API_TIMEOUT,
            self.network_policies.create(&PostParams::default(), &np),
        )
        .await
        .map_err(|_| ControlError::Timeout)?;
        match res {
            Ok(_) => Ok(()),
            Err(kube::Error::Api(error)) if matches!(error.code, 403 | 409) => Ok(()),
            Err(_) => Err(ControlError::Api),
        }
    }

    /// Create an isolated `RuntimeClass: gvisor` skill-script Pod once.
    /// # Errors
    /// Rejects policy/runtime/API errors without falling back to standard Pods.
    pub async fn create_skill_script(
        &self,
        policy: &PodPolicy,
        identity: &PodIdentity,
        spec: &crate::sandbox::skill_script::SkillScriptSpec,
    ) -> Result<Pod, ControlError> {
        if policy.namespace != self.namespace {
            return Err(ControlError::Identity);
        }
        let workload = policy.skill_script_workload(identity, spec)?;
        let pod: Pod = serde_json::from_value(workload).map_err(|_| ControlError::Identity)?;
        let result =
            tokio::time::timeout(API_TIMEOUT, self.pods.create(&PostParams::default(), &pod))
                .await
                .map_err(|_| ControlError::Timeout)?;
        let created = match result {
            Ok(pod) => pod,
            Err(kube::Error::Api(error)) if error.code == 409 => self
                .observe(identity, None)
                .await?
                .ok_or(ControlError::Identity)?,
            Err(_) => return Err(ControlError::Api),
        };
        validate(&created, identity, &self.namespace, None)?;
        if created
            .spec
            .as_ref()
            .and_then(|s| s.runtime_class_name.as_deref())
            != Some(policy.runtime_class.as_str())
        {
            return Err(ControlError::Isolation);
        }
        Ok(created)
    }

    async fn exec_stream(
        &self,
        identity: &PodIdentity,
        uid: &str,
        container: &str,
        cmd: &[&str],
        stdin_bytes: Option<&[u8]>,
        max_stdout: usize,
    ) -> Result<Vec<u8>, ControlError> {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        self.observe(identity, Some(uid))
            .await?
            .ok_or(ControlError::Identity)?;
        let operation = async {
            let params = AttachParams::default()
                .container(container)
                .stdin(stdin_bytes.is_some())
                .stdout(true)
                .stderr(true);
            let mut process = self
                .pods
                .exec(&identity.name, cmd.iter().copied(), &params)
                .await
                .map_err(|_| ControlError::Api)?;
            let mut out = Vec::new();
            let mut err = Vec::new();
            let max_cap = u64::try_from(max_stdout)
                .unwrap_or(u64::MAX)
                .saturating_add(1);
            let mut stdout = process.stdout().ok_or(ControlError::Helper)?.take(max_cap);
            let mut stderr = process.stderr().ok_or(ControlError::Helper)?.take(8193);
            let status = process.take_status().ok_or(ControlError::Helper)?;
            if let Some(input) = stdin_bytes {
                let mut stdin = process.stdin().ok_or(ControlError::Helper)?;
                let write = async {
                    stdin.write_all(input).await?;
                    stdin.shutdown().await
                };
                tokio::try_join!(
                    write,
                    stdout.read_to_end(&mut out),
                    stderr.read_to_end(&mut err)
                )
                .map_err(|_| ControlError::Helper)?;
            } else {
                tokio::try_join!(stdout.read_to_end(&mut out), stderr.read_to_end(&mut err))
                    .map_err(|_| ControlError::Helper)?;
            }
            if out.len() > max_stdout || err.len() > 8192 {
                return Err(ControlError::Helper);
            }
            let status = status.await.ok_or(ControlError::Helper)?;
            let success = status.status.as_deref() == Some("Success");
            drop(process);
            if !success {
                return Err(ControlError::Helper);
            }
            Ok(out)
        };
        tokio::time::timeout(Duration::from_secs(30), operation)
            .await
            .map_err(|_| ControlError::Timeout)?
    }

    /// Create a standard Code Pod with a read-only `/workspace/wheels` volume
    /// populated by `wheels-hydrator` before `code` starts.
    /// # Errors
    /// Rejects policy/runtime/API errors without falling back to standard Pods.
    pub async fn create_with_wheels(
        &self,
        policy: &PodPolicy,
        identity: &PodIdentity,
    ) -> Result<Pod, ControlError> {
        if policy.namespace != self.namespace {
            return Err(ControlError::Identity);
        }
        let workload = policy.workload_with_wheels(identity)?;
        let pod: Pod = serde_json::from_value(workload).map_err(|_| ControlError::Identity)?;
        let result =
            tokio::time::timeout(API_TIMEOUT, self.pods.create(&PostParams::default(), &pod))
                .await
                .map_err(|_| ControlError::Timeout)?;
        let created = match result {
            Ok(pod) => pod,
            Err(kube::Error::Api(error)) if error.code == 409 => self
                .observe(identity, None)
                .await?
                .ok_or(ControlError::Identity)?,
            Err(_) => return Err(ControlError::Api),
        };
        validate(&created, identity, &self.namespace, None)?;
        if created
            .spec
            .as_ref()
            .and_then(|s| s.runtime_class_name.as_deref())
            != Some(policy.runtime_class.as_str())
        {
            return Err(ControlError::Isolation);
        }
        Ok(created)
    }

    async fn wait_for_hydrator_init(
        &self,
        identity: &PodIdentity,
        uid: &str,
        container: &str,
    ) -> Result<bool, ControlError> {
        loop {
            let pod = self
                .observe(identity, Some(uid))
                .await?
                .ok_or(ControlError::Identity)?;
            let statuses = pod
                .status
                .as_ref()
                .and_then(|s| s.init_container_statuses.as_ref());
            if let Some(st) =
                statuses.and_then(|states| states.iter().find(|s| s.name == container))
            {
                if let Some(terminated) = st.state.as_ref().and_then(|s| s.terminated.as_ref()) {
                    if terminated.exit_code == 0 {
                        return Ok(true);
                    }
                    return Err(ControlError::Helper);
                }
                if st.state.as_ref().is_some_and(|s| s.running.is_some()) {
                    return Ok(false);
                }
            }
            tokio::time::sleep(Duration::from_millis(250)).await;
        }
    }

    async fn exec_hydrator_tar(
        &self,
        identity: &PodIdentity,
        uid: &str,
        container: &str,
        tar_bytes: &[u8],
        dest_dir: &str,
    ) -> Result<(), ControlError> {
        self.exec_stream(
            identity,
            uid,
            container,
            &[
                "tar",
                "--no-same-owner",
                "--no-same-permissions",
                "--touch",
                "-xf",
                "-",
                "-C",
                dest_dir,
            ],
            Some(tar_bytes),
            8192,
        )
        .await
        .map(|_| ())
    }

    /// Hydrate read-only `/workspace/wheels` inside `wheels-hydrator` before
    /// a native `CPython` Code container starts.
    /// # Errors
    /// Fails closed on timeout, Pod replacement, or helper failure.
    pub async fn hydrate_wheels(
        &self,
        identity: &PodIdentity,
        uid: &str,
        wheels_tar: &[u8],
        startup_timeout: Duration,
    ) -> Result<(), ControlError> {
        let operation = async {
            if self
                .wait_for_hydrator_init(identity, uid, "wheels-hydrator")
                .await?
            {
                return Ok(());
            }
            self.exec_hydrator_tar(
                identity,
                uid,
                "wheels-hydrator",
                wheels_tar,
                "/workspace/wheels",
            )
            .await?;
            self.exec_stream(
                identity,
                uid,
                "wheels-hydrator",
                &["sh", "-c", ": > /workspace/.elitea-hydrated"],
                None,
                8192,
            )
            .await?;
            Ok(())
        };
        tokio::time::timeout(startup_timeout, operation)
            .await
            .map_err(|_| ControlError::Timeout)?
    }

    /// Hydrate read-only `/workspace/skill` and `/workspace/in` mounts inside the
    /// `skill-hydrator` init container before `code` starts.
    /// # Errors
    /// Fails closed on timeout, Pod replacement, or helper failure.
    pub async fn hydrate_skill_script(
        &self,
        identity: &PodIdentity,
        uid: &str,
        skill_tar: &[u8],
        input_tar: &[u8],
        wheels_tar: Option<&[u8]>,
        startup_timeout: Duration,
    ) -> Result<(), ControlError> {
        let operation = async {
            if self
                .wait_for_hydrator_init(identity, uid, "skill-hydrator")
                .await?
            {
                return Ok(());
            }
            self.exec_hydrator_tar(
                identity,
                uid,
                "skill-hydrator",
                skill_tar,
                "/workspace/skill",
            )
            .await?;
            self.exec_hydrator_tar(identity, uid, "skill-hydrator", input_tar, "/workspace/in")
                .await?;
            if let Some(wheels_bytes) = wheels_tar {
                self.exec_hydrator_tar(
                    identity,
                    uid,
                    "skill-hydrator",
                    wheels_bytes,
                    "/workspace/wheels",
                )
                .await?;
            }
            self.exec_stream(
                identity,
                uid,
                "skill-hydrator",
                &["sh", "-c", ": > /workspace/.elitea-hydrated"],
                None,
                8192,
            )
            .await?;
            Ok(())
        };
        tokio::time::timeout(startup_timeout, operation)
            .await
            .map_err(|_| ControlError::Timeout)?
    }

    /// Export `/workspace/out` TAR bytes from the read-only `output-harvester`
    /// sidecar after the `code` container terminates cleanly.
    /// # Errors
    /// Fails closed if `code` is still running or export exceeds bounds.
    pub async fn export_skill_outputs(
        &self,
        identity: &PodIdentity,
        uid: &str,
        max_bytes: usize,
    ) -> Result<Vec<u8>, ControlError> {
        if !self.terminated(identity, uid).await? {
            return Err(ControlError::Running);
        }
        self.exec_stream(
            identity,
            uid,
            "output-harvester",
            &["tar", "-cf", "-", "-C", "/workspace/out", "."],
            None,
            max_bytes,
        )
        .await
    }

    pub(super) async fn verify_compiled_launch(
        &self,
        policy: &PodPolicy,
        identity: &PodIdentity,
        uid: &str,
        launch: (&str, &str, &str),
    ) -> Result<(), ControlError> {
        if policy.namespace != self.namespace {
            return Err(ControlError::Identity);
        }
        let expected = compiled_launch_values(&policy.image, launch)?;
        let pod = self
            .observe(identity, Some(uid))
            .await?
            .ok_or(ControlError::Identity)?;
        validate_compiled_values(&pod, &policy.image, &expected)
    }

    /// Request graceful deletion of the original Pod. This does not confirm termination.
    /// # Errors
    /// Missing Pods and replacement UIDs leave termination unconfirmed.
    pub async fn request_stop(
        &self,
        identity: &PodIdentity,
        uid: &str,
    ) -> Result<(), ControlError> {
        for _ in 0..CONFLICT_ATTEMPTS {
            let pod = self
                .observe(identity, Some(uid))
                .await?
                .ok_or(ControlError::Running)?;
            let params = DeleteParams {
                grace_period_seconds: Some(5),
                preconditions: Some(Preconditions {
                    uid: Some(uid.to_owned()),
                    resource_version: pod.metadata.resource_version,
                }),
                ..DeleteParams::default()
            };
            match tokio::time::timeout(API_TIMEOUT, self.pods.delete(&identity.name, &params))
                .await
                .map_err(|_| ControlError::Timeout)?
            {
                Ok(_) => return Ok(()),
                Err(kube::Error::Api(error)) if error.code == 409 => {}
                Err(_) => return Err(ControlError::Api),
            }
        }
        Err(ControlError::Api)
    }

    /// Send bounded lifecycle input through exec stdin, never command arguments.
    /// # Errors
    /// A timeout leaves the remote outcome unknown. The helper verifies its own Pod UID.
    pub async fn lifecycle(
        &self,
        identity: &PodIdentity,
        uid: &str,
        command: LifecycleCommand,
        code: Option<&str>,
        job: Option<&str>,
    ) -> Result<bool, ControlError> {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        self.observe(identity, Some(uid))
            .await?
            .ok_or(ControlError::Identity)?;
        let payload = serde_json::to_vec(&serde_json::json!({
            "pod_uid":uid, "request_digest":identity.request, "code":code, "job":job
        }))
        .map_err(|_| ControlError::Identity)?;
        if payload.len() > 8 * 1024 * 1024 {
            return Err(ControlError::Identity);
        }
        let operation = async {
            let params = AttachParams::default()
                .container("code")
                .stdin(true)
                .stdout(true)
                .stderr(true);
            let mut process = self
                .pods
                .exec(
                    &identity.name,
                    ["/usr/local/bin/elitea-code-runner", command.argument()],
                    &params,
                )
                .await
                .map_err(|_| ControlError::Api)?;
            let mut stdin = process.stdin().ok_or(ControlError::Helper)?;
            let stdout = process.stdout().ok_or(ControlError::Helper)?;
            let stderr = process.stderr().ok_or(ControlError::Helper)?;
            let status = process.take_status().ok_or(ControlError::Helper)?;
            let write = async {
                stdin.write_all(&payload).await?;
                stdin.shutdown().await
            };
            let mut out = Vec::new();
            let mut err = Vec::new();
            let mut stdout = stdout.take(8193);
            let mut stderr = stderr.take(8193);
            tokio::try_join!(
                write,
                stdout.read_to_end(&mut out),
                stderr.read_to_end(&mut err)
            )
            .map_err(|_| ControlError::Helper)?;
            if out.len() > 8192 || err.len() > 8192 {
                return Err(ControlError::Helper);
            }
            let status = status.await.ok_or(ControlError::Helper)?;
            // Keep AttachedProcess alive while awaiting completion. Its Drop aborts
            // the transport task if this operation times out or is cancelled.
            let success = status.status.as_deref() == Some("Success");
            drop(process);
            if !success && !matches!(command, LifecycleCommand::Prepared) {
                return Err(ControlError::Helper);
            }
            Ok(success)
        };
        tokio::time::timeout(API_TIMEOUT, operation)
            .await
            .map_err(|_| ControlError::Timeout)?
    }

    /// Read bounded runner output only after the original container terminates.
    /// # Errors
    /// Missing or replacement Pods cannot supply a receipt for this execution.
    pub async fn receipt(
        &self,
        identity: &PodIdentity,
        uid: &str,
    ) -> Result<Option<Vec<u8>>, ControlError> {
        use futures_util::io::AsyncReadExt;
        let pod = self
            .observe(identity, Some(uid))
            .await?
            .ok_or(ControlError::Identity)?;
        let value = serde_json::to_value(&pod).map_err(|_| ControlError::Identity)?;
        if !confirmed_terminated(&value, identity, uid)? {
            return Ok(None);
        }
        // The kernel can kill PID 1 before it writes a receipt. Only the original,
        // identity-checked terminal Pod can establish this failure; never infer it
        // from a transport error, a missing Pod, or untrusted code output.
        if let Some(receipt) = termination_receipt(&pod)? {
            return Ok(Some(receipt));
        }
        let read = async {
            let params = LogParams {
                container: Some("code".into()),
                ..LogParams::default()
            };
            let stream = self
                .pods
                .log_stream(&identity.name, &params)
                .await
                .map_err(|_| ControlError::Api)?;
            let mut bytes = Vec::new();
            stream
                .take(4 * 1024 * 1024 + 1)
                .read_to_end(&mut bytes)
                .await
                .map_err(|_| ControlError::Api)?;
            if bytes.len() > 4 * 1024 * 1024 {
                return Err(ControlError::Receipt);
            }
            self.observe(identity, Some(uid))
                .await?
                .ok_or(ControlError::Identity)?;
            validate_receipt(&bytes)?;
            Ok(Some(bytes))
        };
        tokio::time::timeout(API_TIMEOUT, read)
            .await
            .map_err(|_| ControlError::Timeout)?
    }

    /// Release the receipt finalizer only after durable receipt persistence.
    /// # Errors
    /// Requires confirmed termination and protects concurrent metadata changes.
    pub async fn cleanup(&self, identity: &PodIdentity, uid: &str) -> Result<(), ControlError> {
        let Some(pod) = self.observe(identity, Some(uid)).await? else {
            return Ok(());
        };
        let value = serde_json::to_value(&pod).map_err(|_| ControlError::Identity)?;
        if !confirmed_terminated(&value, identity, uid)? {
            return Err(ControlError::Running);
        }
        // Delete first while the receipt finalizer still retains the Pod.
        if pod.metadata.deletion_timestamp.is_none() {
            match self.request_stop(identity, uid).await {
                Ok(()) => {}
                Err(ControlError::Running) => return Ok(()),
                Err(error) => return Err(error),
            }
        }
        for _ in 0..CONFLICT_ATTEMPTS {
            let Some(pod) = self.observe(identity, Some(uid)).await? else {
                return Ok(());
            };
            let value = serde_json::to_value(&pod).map_err(|_| ControlError::Identity)?;
            if !confirmed_terminated(&value, identity, uid)? {
                return Err(ControlError::Running);
            }
            let existing = pod.metadata.finalizers.unwrap_or_default();
            if !existing.iter().any(|value| value == super::FINALIZER) {
                return Ok(());
            }
            let version = pod
                .metadata
                .resource_version
                .ok_or(ControlError::Identity)?;
            let finalizers: Vec<_> = existing
                .into_iter()
                .filter(|value| value != super::FINALIZER)
                .collect();
            let patch = serde_json::json!({
                "metadata": {
                    "uid": uid,
                    "resourceVersion": version,
                    "finalizers": finalizers
                }
            });
            match tokio::time::timeout(
                API_TIMEOUT,
                self.pods.patch(
                    &identity.name,
                    &PatchParams::default(),
                    &Patch::Merge(&patch),
                ),
            )
            .await
            .map_err(|_| ControlError::Timeout)?
            {
                Ok(_) => return Ok(()),
                Err(kube::Error::Api(error)) if error.code == 409 => {}
                Err(kube::Error::Api(error)) if error.code == 404 => return Ok(()),
                Err(_) => return Err(ControlError::Api),
            }
        }
        Err(ControlError::Api)
    }

    /// Require a kubelet-reported terminal container state on the original Pod.
    /// # Errors
    /// Deletion acknowledgement and Pod absence are not termination evidence.
    pub async fn terminated(
        &self,
        identity: &PodIdentity,
        uid: &str,
    ) -> Result<bool, ControlError> {
        let pod = self
            .observe(identity, Some(uid))
            .await?
            .ok_or(ControlError::Running)?;
        let value = serde_json::to_value(pod).map_err(|_| ControlError::Identity)?;
        Ok(confirmed_terminated(&value, identity, uid)?)
    }
}

fn termination_receipt(pod: &Pod) -> Result<Option<Vec<u8>>, ControlError> {
    let terminated = pod
        .status
        .as_ref()
        .and_then(|status| status.container_statuses.as_ref())
        .and_then(|states| states.iter().find(|state| state.name == "code"))
        .and_then(|state| state.state.as_ref())
        .and_then(|state| state.terminated.as_ref())
        .ok_or(ControlError::Running)?;
    let pod_reason = pod
        .status
        .as_ref()
        .and_then(|status| status.reason.as_deref());
    let disruption = pod
        .status
        .as_ref()
        .and_then(|status| status.conditions.as_ref())
        .and_then(|conditions| {
            conditions.iter().find(|condition| {
                condition.type_ == "DisruptionTarget" && condition.status == "True"
            })
        })
        .map(|condition| condition.reason.as_deref().unwrap_or(""));
    let status = if terminated.reason.as_deref() == Some("OOMKilled") {
        "memory_limit"
    } else if pod_reason == Some("DeadlineExceeded") {
        "timeout"
    } else if crate::sandbox::runtime_loss::kubernetes_lost(
        terminated.exit_code,
        terminated.reason.as_deref(),
        pod_reason,
        disruption,
    ) {
        // Node loss, node shutdown or a platform kill: the runner never finished.
        crate::sandbox::runtime_loss::RECEIPT_STATUS
    } else if policy_killed(terminated.exit_code, terminated.signal) {
        // The system call policy killed the runner (#2381): SIGSYS only,
        // never a guess from SIGKILL.
        return crate::sandbox::runtime_loss::policy_kill_envelope(Some(i64::from(
            terminated.exit_code,
        )))
        .map(Some)
        .map_err(|_| ControlError::Receipt);
    } else if terminated.exit_code != 0 {
        "failed"
    } else {
        return Ok(None);
    };
    crate::sandbox::runtime_loss::envelope(status, Some(i64::from(terminated.exit_code)))
        .map(Some)
        .map_err(|_| ControlError::Receipt)
}

/// Whether a terminated `code` container ended by SIGSYS: the terminated
/// state's signal, or the runtime's exit code for it (128 + 31). Any other
/// exit, SIGKILL included, is not a policy kill.
fn policy_killed(exit_code: i32, signal: Option<i32>) -> bool {
    signal == Some(crate::sandbox::runtime_loss::SIGSYS)
        || exit_code == crate::sandbox::runtime_loss::SIGSYS_EXIT_CODE
}

fn validate_receipt(bytes: &[u8]) -> Result<(), ControlError> {
    #[derive(serde::Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Receipt {
        revision: u8,
        status: String,
        exit_code: Option<i32>,
        // The signal that ended the program (#2381); absent from a runner
        // that predates it and from every receipt a signal did not end.
        #[serde(default)]
        signal: Option<i32>,
        stdout: String,
        stderr: String,
    }
    let receipt: Receipt = serde_json::from_slice(bytes).map_err(|_| ControlError::Receipt)?;
    if receipt.revision != 1
        || receipt.stdout.len().saturating_add(receipt.stderr.len()) > 3 * 512 * 1024
        || !matches!(
            receipt.status.as_str(),
            "completed"
                | "failed"
                | "memory_limit"
                | "timeout"
                | "output_limit"
                | "capture_failed"
                | "launch_failed"
                | "invalid_request"
        )
        || (receipt.status == "completed"
            && (receipt.exit_code != Some(0) || receipt.signal.is_some()))
        || receipt
            .signal
            .is_some_and(|signal| !(1..=64).contains(&signal))
    {
        return Err(ControlError::Receipt);
    }
    Ok(())
}

fn compiled_launch_values(
    image: &str,
    (purpose, hash, policy): (&str, &str, &str),
) -> Result<Vec<serde_json::Value>, ControlError> {
    let (name, digest) = image.rsplit_once('@').ok_or(ControlError::Identity)?;
    let image_hash = digest
        .strip_prefix("sha256:")
        .ok_or(ControlError::Identity)?;
    if name.is_empty()
        || name.chars().any(char::is_whitespace)
        || !crate::sandbox::dependency_bundle::valid_digest(image_hash)
        || !matches!(purpose, "compile" | "execute")
        || !crate::sandbox::dependency_bundle::valid_digest(hash)
        || policy.is_empty()
        || policy.len() > 128
        || !policy
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
    {
        return Err(ControlError::Identity);
    }
    Ok(vec![
        serde_json::json!({"name":"ELITEA_COMPILED_CODE_SNAPSHOTS","value":"1"}),
        serde_json::json!({"name":"ELITEA_COMPILED_CODE_JOB_PURPOSE","value":purpose}),
        serde_json::json!({"name":"ELITEA_COMPILED_CODE_CONTROL_SHA256","value":hash}),
        serde_json::json!({"name":"ELITEA_COMPILED_CODE_IMAGE_DIGEST","value":digest}),
        serde_json::json!({"name":"ELITEA_COMPILED_CODE_POLICY_REVISION","value":policy}),
    ])
}
fn validate_compiled_values(
    pod: &Pod,
    image: &str,
    expected: &[serde_json::Value],
) -> Result<(), ControlError> {
    let spec = pod.spec.as_ref().ok_or(ControlError::Identity)?;
    let mut code = spec
        .containers
        .iter()
        .filter(|container| container.name == "code");
    let container = code.next().ok_or(ControlError::Identity)?;
    if code.next().is_some() || container.image.as_deref() != Some(image) {
        return Err(ControlError::Identity);
    }
    let env = container.env.as_ref().ok_or(ControlError::Identity)?;
    for binding in expected {
        let name = binding["name"].as_str().ok_or(ControlError::Identity)?;
        let mut matches = env.iter().filter(|entry| entry.name == name);
        let entry = matches.next().ok_or(ControlError::Identity)?;
        if matches.next().is_some()
            || entry.value.as_deref() != binding["value"].as_str()
            || entry.value_from.is_some()
        {
            return Err(ControlError::Identity);
        }
    }
    Ok(())
}

fn validate(
    pod: &Pod,
    identity: &PodIdentity,
    namespace: &str,
    uid: Option<&str>,
) -> Result<(), ControlError> {
    let actual_uid = pod
        .metadata
        .uid
        .as_deref()
        .filter(|value| !value.is_empty())
        .ok_or(ControlError::Identity)?;
    if pod.metadata.namespace.as_deref() != Some(namespace)
        || uid.is_some_and(|expected| expected != actual_uid)
    {
        return Err(ControlError::Identity);
    }
    let value = serde_json::to_value(pod).map_err(|_| ControlError::Identity)?;
    confirmed_terminated(&value, identity, actual_uid)?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[tokio::test]
    async fn killed_original_pod_returns_failure_without_runner_logs() {
        for (reason, exit, expected) in [
            ("OOMKilled", 137, "memory_limit"),
            ("Error", 1, "failed"),
            // Node loss: the kubelet lost the container's state.
            ("Unknown", 255, "runtime_lost"),
            // A platform kill from outside the PID namespace.
            ("Error", 137, "runtime_lost"),
        ] {
            let identity = PodIdentity::new(&[1; 32], &[2; 32]);
            let pod = json!({"apiVersion":"v1", "kind":"Pod", "metadata": {
                "name":identity.name,"namespace":"execution","uid":"original",
                "annotations":{"sandbox.elitea.ai/job":identity.job,"sandbox.elitea.ai/request":identity.request}
            }, "status":{"containerStatuses":[{"name":"code","image":"test","imageID":"test","ready":false,"restartCount":0,
                "state":{"terminated":{"exitCode":exit,"reason":reason}}}]}});
            let client = Client::new(
                tower::service_fn(move |request: http::Request<kube::client::Body>| {
                    assert!(!request.uri().path().ends_with("/log"));
                    let pod = pod.clone();
                    async move { Ok::<_, std::convert::Infallible>(response(200, &pod)) }
                }),
                "execution",
            );
            let control = KubernetesClient::new(client, "execution".into());
            let receipt = control
                .receipt(&identity, "original")
                .await
                .unwrap()
                .unwrap();
            // A runner envelope can never claim a lost runtime; only this
            // platform observation synthesizes one.
            assert_eq!(
                validate_receipt(&receipt).is_ok(),
                expected != "runtime_lost"
            );
            let envelope: serde_json::Value = serde_json::from_slice(&receipt).unwrap();
            assert_eq!(envelope["status"], expected);
            assert_eq!(envelope["exit_code"], exit);
            assert!(matches!(
                control.receipt(&identity, "replacement").await,
                Err(ControlError::Identity)
            ));
        }
    }

    /// Node disruption and kubelet eviction are read from the Pod itself: its
    /// reason and the `DisruptionTarget` condition, not only the exit code.
    #[test]
    fn node_disruption_is_loss_and_a_kubelet_eviction_is_not() {
        let pod = |status: serde_json::Value| -> Pod {
            serde_json::from_value(json!({
            "apiVersion":"v1","kind":"Pod","metadata":{"name":"p"},"status":status}))
            .unwrap()
        };
        let terminated = |exit: i32| {
            json!([{"name":"code","image":"t","imageID":"t","ready":false,
            "restartCount":0,"state":{"terminated":{"exitCode":exit,"reason":"Error"}}}])
        };
        let status = |pod: &Pod| -> String {
            let bytes = termination_receipt(pod).unwrap().unwrap();
            serde_json::from_slice::<serde_json::Value>(&bytes).unwrap()["status"]
                .as_str()
                .unwrap()
                .to_owned()
        };
        // A kubelet eviction can be the code's own resource use: not loss.
        assert_eq!(
            status(&pod(
                json!({"reason":"Evicted","conditions":[{"type":"DisruptionTarget",
                "status":"True","reason":"TerminationByKubelet"}],
                "containerStatuses":terminated(137)})
            )),
            "failed"
        );
        // The taint manager deleting the Pod of a lost node is loss.
        assert_eq!(
            status(&pod(
                json!({"conditions":[{"type":"DisruptionTarget","status":"True",
                "reason":"DeletionByTaintManager"}],"containerStatuses":terminated(2)})
            )),
            "runtime_lost"
        );
        // A graceful node shutdown is loss.
        assert_eq!(
            status(&pod(
                json!({"reason":"Terminated","containerStatuses":terminated(143)})
            )),
            "runtime_lost"
        );
        // A false condition and a runner error exit are the code's own failure.
        assert_eq!(
            status(&pod(
                json!({"conditions":[{"type":"DisruptionTarget","status":"False"}],
                "containerStatuses":terminated(2)})
            )),
            "failed"
        );
        // The Pod deadline stays a timeout even when the kubelet killed the runner.
        assert_eq!(
            status(&pod(
                json!({"reason":"DeadlineExceeded","containerStatuses":terminated(137)})
            )),
            "timeout"
        );
        // A clean exit is read from the runner's own envelope, never synthesized.
        assert!(
            termination_receipt(&pod(
                json!({"reason":"Evicted","containerStatuses":terminated(0)})
            ))
            .unwrap()
            .is_none()
        );
    }

    /// ADR-0058 E3.9 (#2381): a `code` container SIGSYS ended (exit code
    /// 159, or the terminated state's signal 31) is the failure code
    /// `sandbox.policy_kill`; a SIGKILL without OOM, SIGTERM, a lost state
    /// and an ordinary error exit are not.
    #[test]
    fn a_sigsys_termination_is_a_policy_kill_and_other_exits_are_not() {
        let pod = |terminated: serde_json::Value| -> Pod {
            serde_json::from_value(json!({
            "apiVersion":"v1","kind":"Pod","metadata":{"name":"p"},"status":{
            "containerStatuses":[{"name":"code","image":"t","imageID":"t","ready":false,
            "restartCount":0,"state":{"terminated":terminated}}]}}))
            .unwrap()
        };
        let failure = |terminated: serde_json::Value| {
            let bytes = termination_receipt(&pod(terminated)).unwrap().unwrap();
            crate::sandbox::docker_supervisor::classify_receipt(&bytes)
                .unwrap()
                .1
        };
        assert_eq!(
            failure(json!({"exitCode":159,"reason":"Error"})),
            Some("sandbox.policy_kill")
        );
        assert_eq!(
            failure(json!({"exitCode":0,"signal":31,"reason":"Error"})),
            Some("sandbox.policy_kill")
        );
        for (exit, expected) in [
            (137, "sandbox.runtime_lost"),
            (143, "sandbox.runtime_lost"),
            (255, "sandbox.runtime_lost"),
            (1, "sandbox.code_failed"),
        ] {
            assert_eq!(
                failure(json!({"exitCode":exit,"reason":"Error"})),
                Some(expected),
                "exit {exit}"
            );
        }
        // SIGKILL by signal is not read as a policy kill either.
        assert_eq!(
            failure(json!({"exitCode":137,"signal":9,"reason":"Error"})),
            Some("sandbox.runtime_lost")
        );
        // An OOM kill and the Pod deadline keep their own codes first.
        assert_eq!(
            failure(json!({"exitCode":159,"reason":"OOMKilled"})),
            Some("sandbox.memory_limit")
        );
    }

    #[test]
    fn runner_receipts_with_and_without_a_signal_validate() {
        let receipt = |extra: &str| {
            format!(
                r#"{{"revision":1,"status":"failed","exit_code":null{extra},"stdout":"","stderr":""}}"#
            )
        };
        assert!(validate_receipt(receipt("").as_bytes()).is_ok());
        assert!(validate_receipt(receipt(r#","signal":31"#).as_bytes()).is_ok());
        assert!(validate_receipt(receipt(r#","signal":0"#).as_bytes()).is_err());
        assert!(validate_receipt(receipt(r#","other":1"#).as_bytes()).is_err());
        assert!(
            validate_receipt(
                br#"{"revision":1,"status":"completed","exit_code":0,"signal":31,"stdout":"","stderr":""}"#
            )
            .is_err()
        );
    }

    /// #3667: the Kubernetes path reads the same runner envelope from the
    /// Pod log, so a preparer's failure marker reaches the preparation
    /// supervisor intact, and only the closed set of codes passes through.
    #[test]
    fn a_preparer_refusal_in_the_pod_log_receipt_passes_through_as_a_closed_set() {
        use crate::sandbox::preparation::{
            PREPARATION_LOCK_MISMATCH, PREPARATION_PACKAGE_NOT_ALLOWED, preparer_failure,
        };
        let log = |stdout: &str, stderr: &str| {
            serde_json::to_vec(&json!({
                "revision": 1, "status": "failed", "exit_code": 1,
                "stdout": stdout, "stderr": stderr,
            }))
            .unwrap()
        };
        for (marker, expected) in [
            (
                r#"{"revision":1,"status":"failed","error":"package_not_allowed"}"#,
                Some(PREPARATION_PACKAGE_NOT_ALLOWED),
            ),
            (
                r#"{"revision":1,"status":"failed","error":"author_lock_mismatch"}"#,
                Some(PREPARATION_LOCK_MISMATCH),
            ),
            (
                r#"{"revision":1,"status":"failed","error":"preparation_failed"}"#,
                None,
            ),
            ("private registry text", None),
        ] {
            let bytes = log("", &format!("{marker}\n"));
            assert!(validate_receipt(&bytes).is_ok());
            assert_eq!(preparer_failure(&bytes), expected, "{marker}");
        }
        let cargo = log(
            r#"{"revision":1,"status":"failed","code":"author_lock_mismatch","diagnostic":"x","record_sha256":null,"archive_sha256":null}"#,
            "",
        );
        assert!(validate_receipt(&cargo).is_ok());
        assert_eq!(preparer_failure(&cargo), Some(PREPARATION_LOCK_MISMATCH));
    }

    #[test]
    fn receipt_requires_a_complete_runner_envelope_and_successful_exit() {
        assert!(validate_receipt(br#"{"status":"completed"}"#).is_err());
        for (status, code, valid) in [
            ("completed", 0, true),
            ("completed", 1, false),
            ("failed", 1, true),
            ("unknown", 0, false),
            ("runtime_lost", 255, false),
        ] {
            let bytes = serde_json::to_vec(&json!({"revision":1,"status":status,"exit_code":code,"stdout":"result","stderr":""})).unwrap();
            assert_eq!(validate_receipt(&bytes).is_ok(), valid);
        }
    }

    fn response(
        status: u16,
        value: &serde_json::Value,
    ) -> http::Response<http_body_util::Full<bytes::Bytes>> {
        http::Response::builder()
            .status(status)
            .body(http_body_util::Full::new(bytes::Bytes::from(
                serde_json::to_vec(value).unwrap(),
            )))
            .unwrap()
    }

    #[tokio::test]
    async fn only_not_found_is_absence_and_forbidden_is_not_replay_permission() {
        for (code, reason, absent) in [
            (404, "NotFound", true),
            (403, "Forbidden", false),
            (500, "InternalError", false),
        ] {
            let client = Client::new(
                tower::service_fn(move |_: http::Request<kube::client::Body>| async move {
                    Ok::<_, std::convert::Infallible>(response(
                        code,
                        &json!({
                            "kind":"Status", "apiVersion":"v1", "status":"Failure",
                            "reason":reason, "message":"Test", "code":code
                        }),
                    ))
                }),
                "execution",
            );
            let result = KubernetesClient::new(client, "execution".into())
                .observe(&PodIdentity::new(&[1; 32], &[2; 32]), None)
                .await;
            if absent {
                assert!(result.unwrap().is_none());
            } else {
                assert!(matches!(result, Err(ControlError::Api)));
            }
        }
    }

    #[tokio::test]
    async fn stop_uses_uid_and_resource_version_preconditions_without_claiming_termination() {
        use http_body_util::BodyExt;
        let identity = PodIdentity::new(&[1; 32], &[2; 32]);
        let pod = json!({"apiVersion":"v1", "kind":"Pod", "metadata": {
            "name": identity.name, "namespace":"execution", "uid":"original", "resourceVersion":"12",
            "annotations":{"sandbox.elitea.ai/job":identity.job,"sandbox.elitea.ai/request":identity.request}
        }, "status":{"phase":"Running"}});
        let deletes = std::sync::Arc::new(std::sync::atomic::AtomicUsize::new(0));
        let seen = deletes.clone();
        let client = Client::new(
            tower::service_fn(move |request: http::Request<kube::client::Body>| {
                let pod = pod.clone();
                let seen = seen.clone();
                async move {
                    if request.method() == http::Method::DELETE {
                        let body = request.into_body().collect().await.unwrap().to_bytes();
                        let params: serde_json::Value = serde_json::from_slice(&body).unwrap();
                        assert_eq!(params["preconditions"]["uid"], "original");
                        assert_eq!(params["preconditions"]["resourceVersion"], "12");
                        assert_eq!(params["gracePeriodSeconds"], 5);
                        seen.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
                    }
                    Ok::<_, std::convert::Infallible>(response(200, &pod))
                }
            }),
            "execution",
        );
        let control = KubernetesClient::new(client, "execution".into());
        control.request_stop(&identity, "original").await.unwrap();
        assert_eq!(deletes.load(std::sync::atomic::Ordering::SeqCst), 1);
        assert!(!control.terminated(&identity, "original").await.unwrap());
        assert!(
            control
                .request_stop(&identity, "replacement")
                .await
                .is_err()
        );
        assert_eq!(deletes.load(std::sync::atomic::Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn cleanup_preserves_other_finalizers_and_requires_terminal_state() {
        use http_body_util::BodyExt;
        for terminated in [false, true] {
            let identity = PodIdentity::new(&[1; 32], &[2; 32]);
            let mut pod = json!({"apiVersion":"v1","kind":"Pod","metadata":{
                "name":identity.name,"namespace":"execution","uid":"original","resourceVersion":"12",
                "annotations":{"sandbox.elitea.ai/job":identity.job,"sandbox.elitea.ai/request":identity.request},
                "finalizers":[super::super::FINALIZER,"other.example/retained"]
            }});
            if terminated {
                pod["status"] = json!({"containerStatuses":[{"name":"code","state":{"terminated":{"exitCode":0}}}]});
            }
            let patches = std::sync::Arc::new(std::sync::atomic::AtomicUsize::new(0));
            let seen = patches.clone();
            let client = Client::new(
                tower::service_fn(move |request: http::Request<kube::client::Body>| {
                    let pod = pod.clone();
                    let seen = seen.clone();
                    async move {
                        if request.method() != http::Method::GET {
                            assert!(terminated);
                        }
                        if request.method() == http::Method::PATCH {
                            let bytes = request.into_body().collect().await.unwrap().to_bytes();
                            let patch: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
                            assert_eq!(patch["metadata"]["uid"], "original");
                            assert_eq!(patch["metadata"]["resourceVersion"], "12");
                            assert_eq!(
                                patch["metadata"]["finalizers"],
                                json!(["other.example/retained"])
                            );
                            seen.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
                        }
                        Ok::<_, std::convert::Infallible>(response(200, &pod))
                    }
                }),
                "execution",
            );
            let result = KubernetesClient::new(client, "execution".into())
                .cleanup(&identity, "original")
                .await;
            assert_eq!(result.is_ok(), terminated);
            assert_eq!(
                patches.load(std::sync::atomic::Ordering::SeqCst),
                usize::from(terminated)
            );
        }
    }

    fn terminated_pod(
        identity: &PodIdentity,
        uid: &str,
        rv: &str,
        finalizers: &[&str],
        deletion_ts: Option<&str>,
    ) -> serde_json::Value {
        let mut metadata = json!({
            "name": identity.name,
            "namespace": "execution",
            "uid": uid,
            "resourceVersion": rv,
            "annotations": {
                "sandbox.elitea.ai/job": identity.job,
                "sandbox.elitea.ai/request": identity.request
            },
            "finalizers": finalizers
        });
        if let Some(ts) = deletion_ts {
            metadata["deletionTimestamp"] = json!(ts);
        }
        json!({
            "apiVersion": "v1",
            "kind": "Pod",
            "metadata": metadata,
            "status": {"containerStatuses": [{"name": "code", "state": {"terminated": {"exitCode": 0}}}]}
        })
    }

    #[tokio::test]
    async fn cleanup_retries_finalizer_patch_on_409_conflict_with_fresh_resource_version() {
        use http_body_util::BodyExt;
        use std::sync::{
            Arc,
            atomic::{AtomicUsize, Ordering},
        };
        let identity = PodIdentity::new(&[1; 32], &[2; 32]);
        let patches = Arc::new(AtomicUsize::new(0));
        let deletes = Arc::new(AtomicUsize::new(0));
        let rv = Arc::new(AtomicUsize::new(12));
        let patches_seen = patches.clone();
        let deletes_seen = deletes.clone();
        let rv_seen = rv.clone();
        let base_pod = terminated_pod(
            &identity,
            "original",
            "12",
            &[super::super::FINALIZER, "other.example/retained"],
            None,
        );
        let client = Client::new(
            tower::service_fn(move |request: http::Request<kube::client::Body>| {
                let mut pod = base_pod.clone();
                let patches_seen = patches_seen.clone();
                let deletes_seen = deletes_seen.clone();
                let rv_seen = rv_seen.clone();
                async move {
                    let current_rv = rv_seen.load(Ordering::SeqCst).to_string();
                    pod["metadata"]["resourceVersion"] = json!(current_rv);
                    if request.method() == http::Method::DELETE {
                        deletes_seen.fetch_add(1, Ordering::SeqCst);
                        return Ok::<_, std::convert::Infallible>(response(200, &pod));
                    }
                    if request.method() == http::Method::PATCH {
                        let attempt = patches_seen.fetch_add(1, Ordering::SeqCst);
                        let bytes = request.into_body().collect().await.unwrap().to_bytes();
                        let patch: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
                        assert_eq!(patch["metadata"]["uid"], "original");
                        assert_eq!(patch["metadata"]["resourceVersion"], current_rv);
                        assert_eq!(
                            patch["metadata"]["finalizers"],
                            json!(["other.example/retained"])
                        );
                        if attempt < 2 {
                            rv_seen.fetch_add(1, Ordering::SeqCst);
                            return Ok(response(
                                409,
                                &json!({"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","message":"optimistic lock","code":409}),
                            ));
                        }
                    }
                    Ok(response(200, &pod))
                }
            }),
            "execution",
        );
        KubernetesClient::new(client, "execution".into())
            .cleanup(&identity, "original")
            .await
            .unwrap();
        assert_eq!(deletes.load(Ordering::SeqCst), 1);
        assert_eq!(patches.load(Ordering::SeqCst), 3);
    }

    #[tokio::test]
    async fn cleanup_stops_after_bounded_409_conflicts_and_rejects_replacement_uid() {
        use std::sync::{
            Arc,
            atomic::{AtomicUsize, Ordering},
        };
        let identity = PodIdentity::new(&[1; 32], &[2; 32]);
        let patches = Arc::new(AtomicUsize::new(0));
        let seen = patches.clone();
        let pod_a = terminated_pod(
            &identity,
            "original",
            "20",
            &[super::super::FINALIZER],
            None,
        );
        let client = Client::new(
            tower::service_fn(move |request: http::Request<kube::client::Body>| {
                let pod = pod_a.clone();
                let seen = seen.clone();
                async move {
                    if request.method() == http::Method::PATCH {
                        seen.fetch_add(1, Ordering::SeqCst);
                        return Ok::<_, std::convert::Infallible>(response(
                            409,
                            &json!({"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","message":"optimistic lock","code":409}),
                        ));
                    }
                    Ok(response(200, &pod))
                }
            }),
            "execution",
        );
        let err = KubernetesClient::new(client, "execution".into())
            .cleanup(&identity, "original")
            .await
            .unwrap_err();
        assert!(matches!(err, ControlError::Api));
        assert_eq!(patches.load(Ordering::SeqCst), CONFLICT_ATTEMPTS);

        // Replacement UID observed during 409 retry fails closed immediately.
        let patches = Arc::new(AtomicUsize::new(0));
        let seen = patches.clone();
        let original_pod = terminated_pod(
            &identity,
            "original",
            "21",
            &[super::super::FINALIZER],
            None,
        );
        let replacement_pod = terminated_pod(
            &identity,
            "replacement",
            "22",
            &[super::super::FINALIZER],
            None,
        );
        let client = Client::new(
            tower::service_fn(move |request: http::Request<kube::client::Body>| {
                let seen = seen.clone();
                let pod = if seen.load(Ordering::SeqCst) == 0 {
                    original_pod.clone()
                } else {
                    replacement_pod.clone()
                };
                async move {
                    if request.method() == http::Method::PATCH {
                        seen.fetch_add(1, Ordering::SeqCst);
                        return Ok::<_, std::convert::Infallible>(response(
                            409,
                            &json!({"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","message":"optimistic lock","code":409}),
                        ));
                    }
                    Ok(response(200, &pod))
                }
            }),
            "execution",
        );
        let err = KubernetesClient::new(client, "execution".into())
            .cleanup(&identity, "original")
            .await
            .unwrap_err();
        assert!(matches!(err, ControlError::Identity));
        assert_eq!(patches.load(Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn cleanup_retries_delete_on_409_and_skips_delete_when_deletion_timestamp_is_set() {
        use std::sync::{
            Arc,
            atomic::{AtomicUsize, Ordering},
        };
        let identity = PodIdentity::new(&[1; 32], &[2; 32]);
        let deletes = Arc::new(AtomicUsize::new(0));
        let patches = Arc::new(AtomicUsize::new(0));
        let d_seen = deletes.clone();
        let p_seen = patches.clone();
        let pod_a = terminated_pod(
            &identity,
            "original",
            "30",
            &[super::super::FINALIZER],
            None,
        );
        let client = Client::new(
            tower::service_fn(move |request: http::Request<kube::client::Body>| {
                let d_seen = d_seen.clone();
                let p_seen = p_seen.clone();
                let pod = pod_a.clone();
                async move {
                    if request.method() == http::Method::DELETE {
                        let attempt = d_seen.fetch_add(1, Ordering::SeqCst);
                        if attempt == 0 {
                            return Ok::<_, std::convert::Infallible>(response(
                                409,
                                &json!({"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","message":"optimistic lock","code":409}),
                            ));
                        }
                    } else if request.method() == http::Method::PATCH {
                        p_seen.fetch_add(1, Ordering::SeqCst);
                    }
                    Ok(response(200, &pod))
                }
            }),
            "execution",
        );
        KubernetesClient::new(client, "execution".into())
            .cleanup(&identity, "original")
            .await
            .unwrap();
        assert_eq!(deletes.load(Ordering::SeqCst), 2);
        assert_eq!(patches.load(Ordering::SeqCst), 1);

        // When deletionTimestamp is already set, cleanup skips DELETE and removes finalizer directly.
        let deletes = Arc::new(AtomicUsize::new(0));
        let patches = Arc::new(AtomicUsize::new(0));
        let d_seen = deletes.clone();
        let p_seen = patches.clone();
        let deleting_pod = terminated_pod(
            &identity,
            "original",
            "31",
            &[super::super::FINALIZER],
            Some("2026-12-01T20:05:25Z"),
        );
        let client = Client::new(
            tower::service_fn(move |request: http::Request<kube::client::Body>| {
                let d_seen = d_seen.clone();
                let p_seen = p_seen.clone();
                let pod = deleting_pod.clone();
                async move {
                    if request.method() == http::Method::DELETE {
                        d_seen.fetch_add(1, Ordering::SeqCst);
                    } else if request.method() == http::Method::PATCH {
                        p_seen.fetch_add(1, Ordering::SeqCst);
                    }
                    Ok::<_, std::convert::Infallible>(response(200, &pod))
                }
            }),
            "execution",
        );
        KubernetesClient::new(client, "execution".into())
            .cleanup(&identity, "original")
            .await
            .unwrap();
        assert_eq!(deletes.load(Ordering::SeqCst), 0);
        assert_eq!(patches.load(Ordering::SeqCst), 1);
    }

    #[test]
    fn observation_rejects_cross_namespace_replacements_and_missing_uids() {
        let identity = PodIdentity::new(&[1; 32], &[2; 32]);
        let mut pod: Pod = serde_json::from_value(json!({
            "metadata": {"name": identity.name, "namespace": "execution", "uid": "original",
                "annotations": {"sandbox.elitea.ai/job": identity.job, "sandbox.elitea.ai/request": identity.request}}
        })).unwrap();
        assert!(validate(&pod, &identity, "execution", Some("original")).is_ok());
        assert!(validate(&pod, &identity, "other", Some("original")).is_err());
        assert!(validate(&pod, &identity, "execution", Some("replacement")).is_err());
        pod.metadata.uid = None;
        assert!(validate(&pod, &identity, "execution", None).is_err());
    }

    #[test]
    fn compiled_launch_binds_configured_image_and_policy_for_both_roles() {
        let image = format!("registry/runner@sha256:{}", "a".repeat(64));
        for purpose in ["compile", "execute"] {
            let values =
                compiled_launch_values(&image, (purpose, &"b".repeat(64), "rust-v2")).unwrap();
            assert_eq!(values.len(), 5);
            assert!(values.contains(&json!({"name":"ELITEA_COMPILED_CODE_IMAGE_DIGEST","value":format!("sha256:{}", "a".repeat(64))})));
            assert!(values.contains(
                &json!({"name":"ELITEA_COMPILED_CODE_POLICY_REVISION","value":"rust-v2"})
            ));
        }
        assert!(
            compiled_launch_values("runner:latest", ("compile", &"b".repeat(64), "rust-v1"))
                .is_err()
        );
        for policy in ["", "x y", "x\n", "x=override"] {
            assert!(compiled_launch_values(&image, ("compile", &"b".repeat(64), policy)).is_err());
        }
    }

    #[test]
    fn compiled_recovery_rejects_missing_duplicate_changed_or_indirect_values() {
        let image = format!("registry/runner@sha256:{}", "a".repeat(64));
        let expected =
            compiled_launch_values(&image, ("compile", &"b".repeat(64), "rust-v1")).unwrap();
        let original =
            json!({"spec":{"containers":[{"name":"code", "image":image, "env":expected}]}});
        let pod: Pod = serde_json::from_value(original.clone()).unwrap();
        assert!(validate_compiled_values(&pod, &image, &expected).is_ok());
        for index in 0..expected.len() {
            for mode in 0..4 {
                let mut changed = original.clone();
                let values = changed["spec"]["containers"][0]["env"]
                    .as_array_mut()
                    .unwrap();
                match mode {
                    0 => {
                        values.remove(index);
                    }
                    1 => values.push(expected[index].clone()),
                    2 => values[index]["value"] = "changed".into(),
                    3 => {
                        values[index]["valueFrom"] =
                            json!({"fieldRef":{"fieldPath":"metadata.name"}});
                    }
                    _ => unreachable!(),
                }
                let pod: Pod = serde_json::from_value(changed).unwrap();
                assert!(validate_compiled_values(&pod, &image, &expected).is_err());
            }
        }
        let mut changed = original;
        changed["spec"]["containers"][0]["image"] =
            format!("registry/runner@sha256:{}", "c".repeat(64)).into();
        let pod: Pod = serde_json::from_value(changed).unwrap();
        assert!(validate_compiled_values(&pod, &image, &expected).is_err());
    }

    #[tokio::test]
    async fn compiled_creation_sets_attested_values_and_refuses_conflicting_original_launch() {
        use http_body_util::BodyExt;
        for conflict in [false, true] {
            let image = format!("registry/runner@sha256:{}", "a".repeat(64));
            let hash = "b".repeat(64);
            let identity = PodIdentity::new(&[1; 32], &[2; 32]);
            let expected = compiled_launch_values(&image, ("compile", &hash, "rust-v1")).unwrap();
            let policy = PodPolicy {
                namespace: "execution".into(),
                image: image.clone(),
                runtime_class: "gvisor".into(),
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
            };
            let mut original = policy.workload(&identity).unwrap();
            original["metadata"]["uid"] = "original".into();
            original["spec"]["containers"][0]["env"]
                .as_array_mut()
                .unwrap()
                .extend(expected.clone());
            if conflict {
                original["spec"]["containers"][0]["env"][6]["value"] = "rust-v2".into();
            }
            let client = Client::new(
                tower::service_fn(move |request: http::Request<kube::client::Body>| {
                    let original = original.clone();
                    let expected = expected.clone();
                    let image = image.clone();
                    async move {
                        if request.method() == http::Method::POST {
                            let bytes = request.into_body().collect().await.unwrap().to_bytes();
                            let created: serde_json::Value =
                                serde_json::from_slice(&bytes).unwrap();
                            assert_eq!(created["spec"]["containers"][0]["image"], image);
                            for value in expected {
                                assert!(
                                    created["spec"]["containers"][0]["env"]
                                        .as_array()
                                        .unwrap()
                                        .contains(&value)
                                );
                            }
                            if conflict {
                                return Ok::<_, std::convert::Infallible>(response(
                                    409,
                                    &json!({"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"already exists","reason":"AlreadyExists","code":409}),
                                ));
                            }
                        } else {
                            assert_eq!(request.method(), http::Method::GET);
                        }
                        Ok::<_, std::convert::Infallible>(response(200, &original))
                    }
                }),
                "execution",
            );
            let control = KubernetesClient::new(client, "execution".into());
            assert_eq!(
                control
                    .create_with_compiled_launch(
                        &policy,
                        &identity,
                        Some(("compile", &hash, "rust-v1"))
                    )
                    .await
                    .is_ok(),
                !conflict
            );
        }
    }

    #[tokio::test]
    async fn compiled_recovery_verifies_original_uid_without_mutating_the_pod() {
        let image = format!("registry/runner@sha256:{}", "a".repeat(64));
        let hash = "b".repeat(64);
        let identity = PodIdentity::new(&[1; 32], &[2; 32]);
        let expected = compiled_launch_values(&image, ("execute", &hash, "rust-v1")).unwrap();
        let pod = json!({"apiVersion":"v1","kind":"Pod","metadata":{
            "name":identity.name,"namespace":"execution","uid":"original",
            "annotations":{"sandbox.elitea.ai/job":identity.job,"sandbox.elitea.ai/request":identity.request}
        },"spec":{"containers":[{"name":"code","image":image,"env":expected}]}});
        let client = Client::new(
            tower::service_fn(move |request: http::Request<kube::client::Body>| {
                assert_eq!(request.method(), http::Method::GET);
                let pod = pod.clone();
                async move { Ok::<_, std::convert::Infallible>(response(200, &pod)) }
            }),
            "execution",
        );
        let control = KubernetesClient::new(client, "execution".into());
        let policy = PodPolicy {
            namespace: "execution".into(),
            image,
            runtime_class: "gvisor".into(),
            node_selector: std::collections::BTreeMap::from([("sandbox".into(), "true".into())]),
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
        };
        assert!(
            control
                .verify_compiled_launch(
                    &policy,
                    &identity,
                    "original",
                    ("execute", &hash, "rust-v1")
                )
                .await
                .is_ok()
        );
        assert!(
            control
                .verify_compiled_launch(
                    &policy,
                    &identity,
                    "replacement",
                    ("execute", &hash, "rust-v1")
                )
                .await
                .is_err()
        );
        assert!(
            control
                .verify_compiled_launch(
                    &policy,
                    &identity,
                    "original",
                    ("execute", &hash, "rust-v2")
                )
                .await
                .is_err()
        );
    }

    #[tokio::test]
    async fn wait_for_hydrator_init_requires_zero_exit_code() {
        for (state, expected) in [
            (
                json!({"terminated":{"exitCode":1}}),
                Err(ControlError::Helper),
            ),
            (json!({"terminated":{"exitCode":0}}), Ok(true)),
            (json!({"running":{}}), Ok(false)),
        ] {
            let identity = PodIdentity::new(&[3; 32], &[4; 32]);
            let pod = json!({
                "apiVersion":"v1",
                "kind":"Pod",
                "metadata":{
                    "name":identity.name,
                    "namespace":"execution",
                    "uid":"hydrator-uid",
                    "annotations":{
                        "sandbox.elitea.ai/job":identity.job,
                        "sandbox.elitea.ai/request":identity.request
                    }
                },
                "status":{
                    "initContainerStatuses":[{"name":"wheels-hydrator","state":state}]
                }
            });
            let hits = std::sync::Arc::new(std::sync::atomic::AtomicUsize::new(0));
            let hits_cb = hits.clone();
            let client = Client::new(
                tower::service_fn(move |request: http::Request<kube::client::Body>| {
                    assert_eq!(request.method(), http::Method::GET);
                    hits_cb.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
                    let pod = pod.clone();
                    async move { Ok::<_, std::convert::Infallible>(response(200, &pod)) }
                }),
                "execution",
            );
            let control = KubernetesClient::new(client, "execution".into());
            let actual = control
                .wait_for_hydrator_init(&identity, "hydrator-uid", "wheels-hydrator")
                .await;
            assert_eq!(hits.load(std::sync::atomic::Ordering::SeqCst), 1);
            match (expected, actual) {
                (Ok(exp), Ok(act)) => assert_eq!(act, exp),
                (Err(ControlError::Helper), Err(ControlError::Helper)) => {}
                other => panic!("unexpected result: {other:?}"),
            }
        }
    }
}

#[path = "compiled_content.rs"]
mod compiled_content;
