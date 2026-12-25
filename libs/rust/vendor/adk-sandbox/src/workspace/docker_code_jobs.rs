//! Runtime identities survive the client's in-memory session map.
//! They supplement, never replace, the supervisor's durable invocation receipt.
use super::*;

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CodeJobIdentity {
    pub(super) job_key: String,
    pub(super) request_digest: String,
    runtime_id: Option<String>,
}

impl CodeJobIdentity {
    /// Caller derives both values from an authorized, durably recorded invocation.
    /// The request digest must cover code/input, runtime, policy and dependency revisions.
    pub fn new(job_key: String, request_digest: String) -> Result<Self, SandboxError> {
        fn valid(value: &str) -> bool {
            value.len() == 64
                && value
                    .bytes()
                    .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        }
        if !valid(&job_key) || !valid(&request_digest) {
            return Err(SandboxError::ExecutionFailed(
                "invalid Code job identity".into(),
            ));
        }
        Ok(Self {
            job_key,
            request_digest,
            runtime_id: None,
        })
    }

    /// Bind a persisted runtime instance. Labels alone do not make a replacement
    /// container equivalent to the original execution.
    pub fn with_runtime_id(mut self, runtime_id: String) -> Result<Self, SandboxError> {
        if runtime_id.is_empty()
            || runtime_id.len() > 512
            || runtime_id
                .chars()
                .any(|c| c.is_whitespace() || c.is_control())
        {
            return Err(SandboxError::ExecutionFailed(
                "invalid Code runtime identity".into(),
            ));
        }
        if self
            .runtime_id
            .as_ref()
            .is_some_and(|bound| bound != &runtime_id)
        {
            return Err(SandboxError::ExecutionFailed(
                "Code runtime identity is already bound".into(),
            ));
        }
        self.runtime_id = Some(runtime_id);
        Ok(self)
    }

    pub fn runtime_id(&self) -> Option<&str> {
        self.runtime_id.as_deref()
    }
    pub fn job_key(&self) -> &str {
        &self.job_key
    }
    pub fn request_digest(&self) -> &str {
        &self.request_digest
    }

    pub(super) fn container_name(&self) -> String {
        format!("elitea-code-{}", self.job_key)
    }
}

/// A container state observation is not proof that user code completed.
/// Even a stopped container requires a durable terminal receipt before replay.
#[derive(Clone, Debug)]
pub struct CodeJobObservation {
    pub container_id: String,
    pub running: bool,
}

impl DockerClient {
    /// Create a named workload once. An existing name is a reconciliation signal,
    /// not permission to restart it or execute its code a second time.
    pub async fn provision_code_job(
        &self,
        identity: &CodeJobIdentity,
        manifest: &Manifest,
    ) -> Result<SessionHandle, SandboxError> {
        for entry in &manifest.entries {
            let path = match entry {
                ManifestEntry::File { path, .. }
                | ManifestEntry::Directory { path }
                | ManifestEntry::GitRepo { path, .. } => path,
            };
            if path
                .split('/')
                .any(|part| matches!(part, ".elitea-dispatch" | ".elitea-ready"))
            {
                return Err(SandboxError::ExecutionFailed(
                    "Code manifest contains a reserved lifecycle path".into(),
                ));
            }
        }
        if !self.code_job_policy {
            return Err(SandboxError::ExecutionFailed(
                "Code jobs require the isolated resource policy".into(),
            ));
        }
        if self.observe_code_job(identity).await?.is_some() {
            return Err(SandboxError::ExecutionFailed(
                "Code job already exists; reconcile its durable receipt before continuing".into(),
            ));
        }
        // Docker's unique name constraint also arbitrates concurrent submissions.
        self.provision_inner(manifest, Some(identity)).await
    }

    /// Inspect by stable name after reconnect/restart; never inserts a new session
    /// or launches a command. A mismatched fingerprint is a hard conflict.
    pub async fn observe_code_job(
        &self,
        identity: &CodeJobIdentity,
    ) -> Result<Option<CodeJobObservation>, SandboxError> {
        let inspected = tokio::time::timeout(
            Duration::from_secs(10),
            self.client
                .inspect_container(&identity.container_name(), None),
        )
        .await
        .map_err(|_| {
            SandboxError::ExecutionFailed(
                "Code job observation timed out; state remains unknown".into(),
            )
        })?;
        let info = match inspected {
            Ok(info) => info,
            Err(bollard::errors::Error::DockerResponseServerError {
                status_code: 404, ..
            }) => return Ok(None),
            Err(_) => {
                return Err(SandboxError::ExecutionFailed(
                    "Code job observation failed; state remains unknown".into(),
                ));
            }
        };
        let labels = info
            .config
            .and_then(|config| config.labels)
            .unwrap_or_default();
        if labels.get("io.elitea.code.job") != Some(&identity.job_key)
            || labels.get("io.elitea.code.request") != Some(&identity.request_digest)
        {
            return Err(SandboxError::ExecutionFailed(
                "Code job identity conflicts with the existing workload".into(),
            ));
        }
        let container_id = info.id.ok_or_else(|| {
            SandboxError::ExecutionFailed("Code job observation has no runtime identity".into())
        })?;
        if identity
            .runtime_id()
            .is_some_and(|expected| expected != container_id)
        {
            return Err(SandboxError::ExecutionFailed(
                "Code job runtime instance conflicts with its durable binding".into(),
            ));
        }
        let running = info.state.and_then(|state| state.running).ok_or_else(|| {
            SandboxError::ExecutionFailed("Code job runtime state is unknown".into())
        })?;
        Ok(Some(CodeJobObservation {
            container_id,
            running,
        }))
    }
}

impl DockerClient {
    /// The caller must hold the current durable lease. Keep the container and
    /// its logs until the terminal ledger write is acknowledged.
    pub async fn terminate_code_job(&self, identity: &CodeJobIdentity) -> Result<(), SandboxError> {
        let Some(job) = self.observe_code_job(identity).await? else {
            return Ok(());
        };
        let terminate = async {
            if job.running {
                // Target the inspected immutable ID, never a name that can be reused.
                let _ = self
                    .client
                    .kill_container(
                        &job.container_id,
                        Some(KillContainerOptions { signal: "SIGKILL" }),
                    )
                    .await;
            }
            match self.client.inspect_container(&job.container_id, None).await {
                Ok(info) if info.state.as_ref().and_then(|state| state.running) == Some(false) => {
                    Ok(())
                }
                Err(bollard::errors::Error::DockerResponseServerError {
                    status_code: 404, ..
                }) => Ok(()),
                _ => Err(SandboxError::ExecutionFailed(
                    "Code job termination is unconfirmed; reconciliation required".into(),
                )),
            }
        };
        tokio::time::timeout(Duration::from_secs(10), terminate)
            .await
            .map_err(|_| {
                SandboxError::ExecutionFailed(
                    "Code job termination timed out; reconciliation required".into(),
                )
            })?
    }

    /// Remove a stopped runtime only after the supervisor persists its terminal
    /// receipt. This does not force termination or depend on an in-memory session.
    pub async fn remove_code_job(&self, identity: &CodeJobIdentity) -> Result<(), SandboxError> {
        let Some(job) = self.observe_code_job(identity).await? else {
            self.sessions
                .write()
                .await
                .remove(&identity.container_name());
            // Remove any leftover wheels volume idempotently (404 is ignored).
            self.remove_code_wheels_volume(identity).await?;
            return Ok(());
        };
        if job.running {
            return Err(SandboxError::ExecutionFailed(
                "Code job is still running; termination must be confirmed before cleanup".into(),
            ));
        }
        let is_skill_script = self
            .client
            .inspect_container(&job.container_id, None)
            .await
            .ok()
            .and_then(|info| info.config)
            .and_then(|cfg| cfg.labels)
            .is_some_and(|labels| {
                labels.get("io.elitea.skill.mode").map(String::as_str) == Some("skill-script")
            });
        let removed = tokio::time::timeout(
            Duration::from_secs(10),
            self.client.remove_container(
                &job.container_id,
                Some(RemoveContainerOptions {
                    force: false,
                    v: true,
                    ..Default::default()
                }),
            ),
        )
        .await
        .map_err(|_| {
            SandboxError::ExecutionFailed(
                "Code job cleanup timed out; reconciliation required".into(),
            )
        })?;
        match removed {
            Ok(())
            | Err(bollard::errors::Error::DockerResponseServerError {
                status_code: 404, ..
            }) => {
                self.sessions
                    .write()
                    .await
                    .remove(&identity.container_name());
                if is_skill_script {
                    self.remove_skill_script_volumes(identity).await?;
                }
                // Always attempt wheels volume cleanup regardless of inspect outcome.
                self.remove_code_wheels_volume(identity).await?;
                Ok(())
            }
            Err(_) => Err(SandboxError::ExecutionFailed(
                "Code job cleanup failed; retry cleanup without replaying code".into(),
            )),
        }
    }

    /// A prepared marker is written only after every manifest entry succeeds.
    /// A new supervisor can inspect it before crossing the durable dispatch fence.
    pub async fn code_job_prepared(
        &self,
        identity: &CodeJobIdentity,
    ) -> Result<bool, SandboxError> {
        let Some(job) = self.observe_code_job(identity).await? else {
            return Ok(false);
        };
        if !job.running {
            return Ok(false);
        }
        let result = tokio::time::timeout(
            Duration::from_secs(10),
            self.exec_in_container(
                &job.container_id,
                vec![
                    "sh",
                    "-c",
                    "test -f /workspace/.elitea-ready && cat /workspace/.elitea-ready",
                ],
                None,
                None,
            ),
        )
        .await
        .map_err(|_| {
            SandboxError::ExecutionFailed(
                "Code preparation observation timed out; reconciliation required".into(),
            )
        })??;
        Ok(result.2 == 0 && result.0 == identity.request_digest)
    }

    /// Call only after the supervisor durably records dispatch. Re-signaling
    /// cannot execute code twice: the container's main process consumes the
    /// marker once and execs the runner; an exited container is never restarted.
    pub async fn dispatch_code_job(&self, identity: &CodeJobIdentity) -> Result<(), SandboxError> {
        let job = self.observe_code_job(identity).await?.ok_or_else(|| {
            SandboxError::ExecutionFailed("Code job is absent; reconcile before dispatch".into())
        })?;
        if !job.running {
            return Err(SandboxError::ExecutionFailed(
                "Code job already stopped; read its receipt".into(),
            ));
        }
        let result = tokio::time::timeout(
            Duration::from_secs(10),
            self.exec_in_container(
                &job.container_id,
                vec![
                    "sh",
                    "-c",
                    "test -f /workspace/.elitea-job.json && test \"$(cat /workspace/.elitea-ready)\" = \"$1\" && : > /workspace/.elitea-dispatch",
                    "sandbox-dispatch",
                    &identity.request_digest,
                ],
                None,
                None,
            ),
        )
        .await
        .map_err(|_| {
            SandboxError::ExecutionFailed(
                "Code dispatch acknowledgement timed out; reconcile the existing job".into(),
            )
        })??;
        if result.2 != 0 {
            return Err(SandboxError::ExecutionFailed(
                "Code job request is not prepared".into(),
            ));
        }
        Ok(())
    }

    /// Read one terminal envelope after reconnect. No user code is launched.
    /// Runtime absence or malformed/missing output is uncertainty, not success.
    /// The returned envelope is untrusted and must pass state projection validation.
    pub async fn read_code_job_receipt(
        &self,
        identity: &CodeJobIdentity,
    ) -> Result<Option<Vec<u8>>, SandboxError> {
        let job = self.observe_code_job(identity).await?.ok_or_else(|| {
            SandboxError::ExecutionFailed(
                "Code job is absent; durable receipt reconciliation required".into(),
            )
        })?;
        if job.running {
            return Ok(None);
        }
        let read = async {
            let mut stream = self.client.logs(
                &job.container_id,
                Some(bollard::container::LogsOptions::<String> {
                    stdout: true,
                    stderr: false,
                    follow: false,
                    tail: "all".into(),
                    ..Default::default()
                }),
            );
            let mut bytes = Vec::new();
            while let Some(chunk) = stream.next().await {
                let chunk = chunk.map_err(|_| {
                    SandboxError::ExecutionFailed("Code receipt log read failed".into())
                })?;
                let data = chunk.into_bytes();
                if bytes.len().saturating_add(data.len()) > 4 * 1024 * 1024 {
                    return Err(SandboxError::ExecutionFailed(
                        "Code receipt envelope exceeds its limit".into(),
                    ));
                }
                bytes.extend_from_slice(&data);
            }
            let receipt: ReceiptEnvelope = serde_json::from_slice(&bytes).map_err(|_| {
                SandboxError::ExecutionFailed(
                    "Code terminal receipt is missing or invalid; completion is unconfirmed".into(),
                )
            })?;
            if receipt.revision != 1
                || receipt.stdout.len().saturating_add(receipt.stderr.len()) > 3 * 512 * 1024
                || !matches!(
                    receipt.status.as_str(),
                    "completed"
                        | "failed"
                        | "timeout"
                        | "output_limit"
                        | "capture_failed"
                        | "launch_failed"
                        | "invalid_request"
                )
                || (receipt.status == "completed"
                    && (receipt.exit_code != Some(0) || receipt.signal.is_some()))
                || receipt.signal.is_some_and(|signal| !(1..=64).contains(&signal))
            {
                return Err(SandboxError::ExecutionFailed(
                    "Code terminal receipt violates its contract".into(),
                ));
            }
            Ok(Some(bytes))
        };
        tokio::time::timeout(Duration::from_secs(10), read)
            .await
            .map_err(|_| {
                SandboxError::ExecutionFailed(
                    "Code receipt read timed out; reconciliation required".into(),
                )
            })?
    }
}

/// How a Code job's runtime ended, from the container runtime itself. The
/// caller decides what it proves; nothing here is read from code output.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum CodeJobExit {
    /// No container carries the job's name.
    Absent,
    /// The container is still running.
    Running,
    /// The container stopped. `wrote_output` says whether its main process
    /// wrote anything to stdout, where the runner writes its one envelope.
    Exited {
        exit_code: Option<i64>,
        oom_killed: bool,
        wrote_output: bool,
    },
}

impl DockerClient {
    /// Observe a Code job's exit after its envelope could not be read. Reads at
    /// most one log chunk, never the output itself.
    pub async fn observe_code_job_exit(
        &self,
        identity: &CodeJobIdentity,
    ) -> Result<CodeJobExit, SandboxError> {
        let Some(job) = self.observe_code_job(identity).await? else {
            return Ok(CodeJobExit::Absent);
        };
        if job.running {
            return Ok(CodeJobExit::Running);
        }
        let observe = async {
            let info = self
                .client
                .inspect_container(&job.container_id, None)
                .await
                .map_err(|_| {
                    SandboxError::ExecutionFailed(
                        "Code job exit observation failed; state remains unknown".into(),
                    )
                })?;
            let state = info.state.ok_or_else(|| {
                SandboxError::ExecutionFailed("Code job runtime state is unknown".into())
            })?;
            if state.running != Some(false) || info.id.as_deref() != Some(&job.container_id) {
                return Err(SandboxError::ExecutionFailed(
                    "Code job exit is unconfirmed; state remains unknown".into(),
                ));
            }
            let mut stream = self.client.logs(
                &job.container_id,
                Some(bollard::container::LogsOptions::<String> {
                    stdout: true,
                    stderr: false,
                    follow: false,
                    tail: "all".into(),
                    ..Default::default()
                }),
            );
            let wrote_output = match stream.next().await {
                None => false,
                Some(Ok(chunk)) => !chunk.into_bytes().is_empty(),
                Some(Err(_)) => {
                    return Err(SandboxError::ExecutionFailed(
                        "Code job log observation failed; state remains unknown".into(),
                    ));
                }
            };
            Ok(CodeJobExit::Exited {
                exit_code: state.exit_code,
                oom_killed: state.oom_killed == Some(true),
                wrote_output,
            })
        };
        tokio::time::timeout(Duration::from_secs(10), observe)
            .await
            .map_err(|_| {
                SandboxError::ExecutionFailed(
                    "Code job exit observation timed out; reconciliation required".into(),
                )
            })?
    }
}

#[derive(serde::Deserialize)]
#[serde(deny_unknown_fields)]
struct ReceiptEnvelope {
    revision: u8,
    status: String,
    exit_code: Option<i32>,
    // The signal that ended the program (Elitea #2381): additive, absent
    // from older runners and from every receipt a signal did not end. The
    // supervisor reads it from the bytes; this check only admits it.
    #[serde(default)]
    signal: Option<i32>,
    stdout: String,
    stderr: String,
}

fn skill_script_volume_names(identity: &CodeJobIdentity) -> [String; 4] {
    [
        format!("elitea-skill-pkg-{}", identity.job_key),
        format!("elitea-skill-in-{}", identity.job_key),
        format!("elitea-skill-out-{}", identity.job_key),
        format!("elitea-skill-wheels-{}", identity.job_key),
    ]
}

const CODE_WHEELS_CHOWN_CMD: [&str; 4] = ["chown", "-hR", "10001:10001", "/workspace/wheels"];

fn code_wheels_volume_name(identity: &CodeJobIdentity) -> String {
    format!("elitea-code-wheels-{}", identity.job_key)
}

fn code_wheels_execution_mount(wheels_vol: String) -> bollard::models::Mount {
    bollard::models::Mount {
        target: Some("/workspace/wheels".into()),
        source: Some(wheels_vol),
        typ: Some(bollard::models::MountTypeEnum::VOLUME),
        read_only: Some(true),
        ..Default::default()
    }
}

fn code_wheels_hydrator_host_config(
    mut hydrator_host: bollard::models::HostConfig,
    wheels_vol: &str,
) -> bollard::models::HostConfig {
    hydrator_host.network_mode = Some("none".into());
    hydrator_host.readonly_rootfs = Some(true);
    hydrator_host.cap_drop = Some(vec!["ALL".into()]);
    hydrator_host.cap_add = Some(vec!["CHOWN".into()]);
    hydrator_host.security_opt = Some(vec!["no-new-privileges:true".into()]);
    hydrator_host.tmpfs = Some(HashMap::from([(
        "/workspace".into(),
        "rw,noexec,nosuid,nodev,size=1m,uid=0,gid=0,mode=0700".into(),
    )]));
    hydrator_host.mounts = Some(vec![bollard::models::Mount {
        target: Some("/workspace/wheels".into()),
        source: Some(wheels_vol.to_owned()),
        typ: Some(bollard::models::MountTypeEnum::VOLUME),
        read_only: Some(false),
        ..Default::default()
    }]);
    hydrator_host
}

fn skill_script_execution_mounts(
    skill_vol: String,
    in_vol: String,
    out_vol: String,
    wheels_vol: Option<String>,
) -> Vec<bollard::models::Mount> {
    let mut mounts = vec![
        bollard::models::Mount {
            target: Some("/workspace/skill".into()),
            source: Some(skill_vol),
            typ: Some(bollard::models::MountTypeEnum::VOLUME),
            read_only: Some(true),
            ..Default::default()
        },
        bollard::models::Mount {
            target: Some("/workspace/in".into()),
            source: Some(in_vol),
            typ: Some(bollard::models::MountTypeEnum::VOLUME),
            read_only: Some(true),
            ..Default::default()
        },
        bollard::models::Mount {
            target: Some("/workspace/out".into()),
            source: Some(out_vol),
            typ: Some(bollard::models::MountTypeEnum::VOLUME),
            read_only: Some(false),
            ..Default::default()
        },
    ];
    if let Some(wheels_vol) = wheels_vol {
        mounts.push(bollard::models::Mount {
            target: Some("/workspace/wheels".into()),
            source: Some(wheels_vol),
            typ: Some(bollard::models::MountTypeEnum::VOLUME),
            read_only: Some(true),
            ..Default::default()
        });
    }
    mounts
}

fn skill_script_tmpfs_config(tmpfs_bytes: u64) -> HashMap<String, String> {
    let tmpfs_mb = (tmpfs_bytes / (1024 * 1024)).clamp(1, 128);
    HashMap::from([
        (
            "/workspace".into(),
            "rw,noexec,nosuid,nodev,size=32m,uid=65534,gid=65534,mode=0700".into(),
        ),
        (
            "/workspace/tmp".into(),
            format!("rw,noexec,nosuid,nodev,size={tmpfs_mb}m,uid=65534,gid=65534,mode=0700"),
        ),
    ])
}

fn skill_script_hydrator_host_config(
    mut hydrator_host: bollard::models::HostConfig,
    skill_vol: &str,
    in_vol: &str,
    out_vol: &str,
    wheels_vol: Option<&str>,
) -> bollard::models::HostConfig {
    hydrator_host.network_mode = Some("none".into());
    hydrator_host.readonly_rootfs = Some(true);
    hydrator_host.cap_drop = Some(vec!["ALL".into()]);
    hydrator_host.cap_add = Some(vec!["CHOWN".into()]);
    hydrator_host.security_opt = Some(vec!["no-new-privileges:true".into()]);
    // Override build_host_config()'s uid=10001 /workspace tmpfs so uid=0 (without CAP_DAC_OVERRIDE)
    // can traverse /workspace to chmod/chown /workspace/out.
    hydrator_host.tmpfs = Some(HashMap::from([(
        "/workspace".into(),
        "rw,noexec,nosuid,nodev,size=1m,uid=0,gid=0,mode=0700".into(),
    )]));
    let mut mounts = vec![
        bollard::models::Mount {
            target: Some("/workspace/skill".into()),
            source: Some(skill_vol.to_owned()),
            typ: Some(bollard::models::MountTypeEnum::VOLUME),
            read_only: Some(false),
            ..Default::default()
        },
        bollard::models::Mount {
            target: Some("/workspace/in".into()),
            source: Some(in_vol.to_owned()),
            typ: Some(bollard::models::MountTypeEnum::VOLUME),
            read_only: Some(false),
            ..Default::default()
        },
        bollard::models::Mount {
            target: Some("/workspace/out".into()),
            source: Some(out_vol.to_owned()),
            typ: Some(bollard::models::MountTypeEnum::VOLUME),
            read_only: Some(false),
            ..Default::default()
        },
    ];
    if let Some(wheels_vol) = wheels_vol {
        mounts.push(bollard::models::Mount {
            target: Some("/workspace/wheels".into()),
            source: Some(wheels_vol.to_owned()),
            typ: Some(bollard::models::MountTypeEnum::VOLUME),
            read_only: Some(false),
            ..Default::default()
        });
    }
    hydrator_host.mounts = Some(mounts);
    hydrator_host
}

impl DockerClient {
    async fn remove_code_wheels_volume(
        &self,
        identity: &CodeJobIdentity,
    ) -> Result<(), SandboxError> {
        let vol = code_wheels_volume_name(identity);
        match self
            .client
            .remove_volume(
                &vol,
                Some(bollard::volume::RemoveVolumeOptions { force: false }),
            )
            .await
        {
            Ok(())
            | Err(bollard::errors::Error::DockerResponseServerError {
                status_code: 404, ..
            }) => Ok(()),
            Err(_) => Err(SandboxError::ExecutionFailed(
                "Code wheels volume cleanup failed; retry cleanup".into(),
            )),
        }
    }

    /// Provision a standard Code execution container with a verified read-only
    /// `/workspace/wheels` volume hydrated offline from `skill-wheels.tar`.
    pub async fn provision_code_job_with_wheels(
        &self,
        identity: &CodeJobIdentity,
        manifest: &Manifest,
        wheels_tar: &[u8],
    ) -> Result<SessionHandle, SandboxError> {
        for entry in &manifest.entries {
            let path = match entry {
                ManifestEntry::File { path, .. }
                | ManifestEntry::Directory { path }
                | ManifestEntry::GitRepo { path, .. } => path,
            };
            if path
                .split('/')
                .any(|part| matches!(part, ".elitea-dispatch" | ".elitea-ready"))
            {
                return Err(SandboxError::ExecutionFailed(
                    "Code manifest contains a reserved lifecycle path".into(),
                ));
            }
        }
        if !self.code_job_policy || identity.runtime_id().is_some() {
            return Err(SandboxError::ExecutionFailed(
                "Code jobs with wheels require isolated resource policy and unbound runtime".into(),
            ));
        }
        self.validate_code_job_policy()?;
        let image = self.check_code_image_ready().await?;
        if self.observe_code_job(identity).await?.is_some() {
            return Err(SandboxError::ExecutionFailed(
                "Code job already exists; reconcile its durable receipt before continuing".into(),
            ));
        }

        let wheels_vol = code_wheels_volume_name(identity);
        let volume_labels = HashMap::from([
            ("io.elitea.code.job".into(), identity.job_key.clone()),
            (
                "io.elitea.code.request".into(),
                identity.request_digest.clone(),
            ),
            ("io.elitea.code.volume".into(), "wheels".into()),
        ]);
        self.client
            .create_volume(bollard::volume::CreateVolumeOptions {
                name: wheels_vol.clone(),
                driver: "local".into(),
                labels: volume_labels,
                ..Default::default()
            })
            .await
            .map_err(|e| {
                SandboxError::ExecutionFailed(format!("Code wheels volume creation failed: {e}"))
            })?;

        let hydrator_name = format!("elitea-code-wheels-hydrate-{}", identity.job_key);
        let _ = self
            .client
            .remove_container(
                &hydrator_name,
                Some(RemoveContainerOptions {
                    force: true,
                    ..Default::default()
                }),
            )
            .await;

        let hydrator_host = code_wheels_hydrator_host_config(self.build_host_config(), &wheels_vol);
        let hydrator = match self
            .client
            .create_container(
                Some(CreateContainerOptions {
                    name: hydrator_name.clone(),
                    platform: None,
                }),
                Config {
                    image: Some(image.clone()),
                    user: Some("0:0".into()),
                    env: Some(Vec::new()),
                    entrypoint: Some(Vec::new()),
                    cmd: Some(vec!["sleep".into(), "60".into()]),
                    host_config: Some(hydrator_host),
                    ..Default::default()
                },
            )
            .await
        {
            Ok(hydrator) => hydrator,
            Err(e) => {
                if let Err(cleanup_err) = self.remove_code_wheels_volume(identity).await {
                    tracing::warn!(
                        volume = %wheels_vol,
                        error = %cleanup_err,
                        "failed to remove code wheels volume after hydrator create error"
                    );
                    return Err(SandboxError::ExecutionFailed(format!(
                        "Code wheels hydrator creation failed: {e}; volume cleanup also failed"
                    )));
                }
                return Err(SandboxError::ExecutionFailed(format!(
                    "Code wheels hydrator creation failed: {e}"
                )));
            }
        };
        let hydrator_id = hydrator.id;
        let hydrate_res = tokio::time::timeout(self.command_timeout, async {
            self.client
                .start_container::<String>(&hydrator_id, None)
                .await
                .map_err(|e| {
                    SandboxError::ExecutionFailed(format!(
                        "Code wheels hydrator start failed: {e}"
                    ))
                })?;
            let (_, _, chmod_exit) = self
                .exec_in_container(
                    &hydrator_id,
                    vec!["chmod", "0755", "/workspace/wheels"],
                    None,
                    None,
                )
                .await?;
            if chmod_exit != 0 {
                return Err(SandboxError::ExecutionFailed(
                    "Code wheels dir mode init failed".into(),
                ));
            }
            self.client
                .upload_to_container(
                    &hydrator_id,
                    Some(bollard::container::UploadToContainerOptions {
                        path: "/workspace/wheels",
                        ..Default::default()
                    }),
                    wheels_tar.to_vec().into(),
                )
                .await
                .map_err(|e| {
                    SandboxError::ExecutionFailed(format!("Code wheels upload failed: {e}"))
                })?;
            let (_, _, chown_exit) = self
                .exec_in_container(
                    &hydrator_id,
                    CODE_WHEELS_CHOWN_CMD.to_vec(),
                    None,
                    None,
                )
                .await?;
            if chown_exit != 0 {
                return Err(SandboxError::ExecutionFailed(
                    "Code wheels dir ownership init failed".into(),
                ));
            }
            Ok::<(), SandboxError>(())
        })
        .await
        .unwrap_or_else(|_| {
            Err(SandboxError::ExecutionFailed(
                "Code wheels hydration timed out".into(),
            ))
        });
        if let Err(rm_err) = self
            .client
            .remove_container(
                &hydrator_id,
                Some(RemoveContainerOptions {
                    force: true,
                    ..Default::default()
                }),
            )
            .await
            && !matches!(
                rm_err,
                bollard::errors::Error::DockerResponseServerError {
                    status_code: 404,
                    ..
                }
            )
        {
            tracing::warn!(
                hydrator = %hydrator_name,
                error = %rm_err,
                "failed to remove code wheels hydrator container"
            );
        }
        if let Err(err) = hydrate_res {
            if let Err(cleanup_err) = self.remove_code_wheels_volume(identity).await {
                tracing::warn!(
                    volume = %wheels_vol,
                    error = %cleanup_err,
                    "failed to remove code wheels volume after hydration failure"
                );
                return Err(SandboxError::ExecutionFailed(format!(
                    "{err}; volume cleanup also failed"
                )));
            }
            return Err(err);
        }

        let mut host_config = self.build_host_config();
        host_config.mounts = Some(vec![code_wheels_execution_mount(wheels_vol.clone())]);
        host_config.log_config = Some(bollard::models::HostConfigLogConfig {
            typ: Some("local".into()),
            config: Some(HashMap::from([
                ("max-size".into(), "8m".into()),
                ("max-file".into(), "1".into()),
                ("compress".into(), "false".into()),
            ])),
        });

        let labels = HashMap::from([
            ("io.elitea.code.job".into(), identity.job_key.clone()),
            (
                "io.elitea.code.request".into(),
                identity.request_digest.clone(),
            ),
            ("io.elitea.code.wheels".into(), "true".into()),
        ]);
        let container = match self
            .client
            .create_container(
                Some(CreateContainerOptions {
                    name: identity.container_name(),
                    platform: None,
                }),
                Config {
                    image: Some(image),
                    labels: Some(labels),
                    user: Some("10001:10001".into()),
                    entrypoint: Some(Vec::new()),
                    cmd: Some(vec![
                        "sh".into(),
                        "-c".into(),
                        "while [ ! -f /workspace/.elitea-dispatch ]; do sleep 0.1; done; exec /usr/local/bin/elitea-code-runner".into(),
                    ]),
                    host_config: Some(host_config),
                    ..Default::default()
                },
            )
            .await
        {
            Ok(container) => container,
            Err(e) => {
                if let Err(cleanup_err) = self.remove_code_wheels_volume(identity).await {
                    tracing::warn!(
                        volume = %wheels_vol,
                        error = %cleanup_err,
                        "failed to remove code wheels volume after container create error"
                    );
                    return Err(SandboxError::ExecutionFailed(format!(
                        "Code container creation failed: {e}; volume cleanup also failed"
                    )));
                }
                return Err(SandboxError::ExecutionFailed(format!(
                    "Code container creation failed: {e}"
                )));
            }
        };
        let container_id = container.id;
        let provision = async {
            self.client
                .start_container::<String>(&container_id, None)
                .await
                .map_err(|e| {
                    SandboxError::ExecutionFailed(format!("Code container start failed: {e}"))
                })?;
            for entry in &manifest.entries {
                self.provision_entry(&container_id, entry).await?;
            }
            let (_, _, status) = self
                .exec_in_container(
                    &container_id,
                    vec![
                        "sh",
                        "-c",
                        "printf '%s' \"$1\" > /workspace/.elitea-ready",
                        "sandbox-ready",
                        &identity.request_digest,
                    ],
                    None,
                    None,
                )
                .await?;
            if status != 0 {
                return Err(SandboxError::ExecutionFailed(
                    "Code readiness marker could not be recorded".into(),
                ));
            }
            Ok::<(), SandboxError>(())
        };
        let failure = match tokio::time::timeout(self.command_timeout, provision).await {
            Ok(Ok(())) => None,
            Ok(Err(error)) => Some(error),
            Err(_) => Some(SandboxError::ExecutionFailed(
                "Code preparation timed out".into(),
            )),
        };
        if let Some(error) = failure {
            DockerSession {
                container_id,
                client: self.client.clone(),
                command_timeout: self.command_timeout,
            }
            .kill_workload()
            .await?;
            return Err(error);
        }

        let session_id = identity.container_name();
        let handle = SessionHandle::new(&session_id);
        self.sessions.write().await.insert(session_id, container_id);
        Ok(handle)
    }

    async fn remove_skill_script_volumes(
        &self,
        identity: &CodeJobIdentity,
    ) -> Result<(), SandboxError> {
        for vol in skill_script_volume_names(identity) {
            match self
                .client
                .remove_volume(
                    &vol,
                    Some(bollard::volume::RemoveVolumeOptions { force: false }),
                )
                .await
            {
                Ok(())
                | Err(bollard::errors::Error::DockerResponseServerError {
                    status_code: 404,
                    ..
                }) => {}
                Err(_) => {
                    return Err(SandboxError::ExecutionFailed(
                        "Skill script volume cleanup failed; retry cleanup".into(),
                    ));
                }
            }
        }
        Ok(())
    }

    /// Provision an air-gapped skill-script execution container with split
    /// read-only `/workspace/skill` + `/workspace/in` volumes, bounded writable
    /// `/workspace/out`, noexec `/workspace/tmp` tmpfs, `network=none`, empty
    /// process environment, `uid/gid 65534`, dropped capabilities, and read-only
    /// root filesystem.
    pub async fn provision_skill_script_job(
        &self,
        identity: &CodeJobIdentity,
        manifest: &Manifest,
        skill_tar: &[u8],
        input_tar: &[u8],
        wheels_tar: Option<&[u8]>,
        tmpfs_bytes: u64,
    ) -> Result<SessionHandle, SandboxError> {
        for entry in &manifest.entries {
            match entry {
                ManifestEntry::File { path, .. }
                    if path == ".elitea-code.json" || path == ".elitea-job.json" => {}
                _ => {
                    return Err(SandboxError::ExecutionFailed(
                        "Skill script launch manifest contains an unexpected path".into(),
                    ));
                }
            }
        }
        if !self.code_job_policy || identity.runtime_id().is_some() {
            return Err(SandboxError::ExecutionFailed(
                "Skill script jobs require isolated Code policy and unbound runtime".into(),
            ));
        }
        self.validate_code_job_policy()?;
        let image = self.check_code_image_ready().await?;
        if self.observe_code_job(identity).await?.is_some() {
            return Err(SandboxError::ExecutionFailed(
                "Code job already exists; reconcile its durable receipt before continuing".into(),
            ));
        }

        let [skill_vol, in_vol, out_vol, wheels_vol] = skill_script_volume_names(identity);
        let volume_labels = HashMap::from([
            ("io.elitea.code.job".into(), identity.job_key.clone()),
            (
                "io.elitea.code.request".into(),
                identity.request_digest.clone(),
            ),
        ]);
        let mut volumes_to_create = vec![(&skill_vol, "skill"), (&in_vol, "in"), (&out_vol, "out")];
        if wheels_tar.is_some() {
            volumes_to_create.push((&wheels_vol, "wheels"));
        }
        for (vol, role) in volumes_to_create {
            let mut labels = volume_labels.clone();
            labels.insert("io.elitea.skill.volume".into(), role.into());
            if let Err(e) = self
                .client
                .create_volume(bollard::volume::CreateVolumeOptions {
                    name: vol.clone(),
                    driver: "local".into(),
                    labels,
                    ..Default::default()
                })
                .await
            {
                let _ = self.remove_skill_script_volumes(identity).await;
                return Err(SandboxError::ExecutionFailed(format!(
                    "Skill volume creation failed: {e}"
                )));
            }
        }

        let hydrator_name = format!("elitea-skill-hydrate-{}", identity.job_key);
        let _ = self
            .client
            .remove_container(
                &hydrator_name,
                Some(RemoveContainerOptions {
                    force: true,
                    ..Default::default()
                }),
            )
            .await;

        let hydrator_host = skill_script_hydrator_host_config(
            self.build_host_config(),
            &skill_vol,
            &in_vol,
            &out_vol,
            wheels_tar.is_some().then_some(wheels_vol.as_str()),
        );
        let hydrator = self
            .client
            .create_container(
                Some(CreateContainerOptions {
                    name: hydrator_name.clone(),
                    platform: None,
                }),
                Config {
                    image: Some(image.clone()),
                    user: Some("0:0".into()),
                    env: Some(Vec::new()),
                    entrypoint: Some(Vec::new()),
                    cmd: Some(vec!["sleep".into(), "60".into()]),
                    host_config: Some(hydrator_host),
                    ..Default::default()
                },
            )
            .await
            .map_err(|e| {
                SandboxError::ExecutionFailed(format!("Skill hydrator creation failed: {e}"))
            })?;
        let hydrator_id = hydrator.id;
        let hydrate_res = async {
            self.client
                .start_container::<String>(&hydrator_id, None)
                .await
                .map_err(|e| {
                    SandboxError::ExecutionFailed(format!("Skill hydrator start failed: {e}"))
                })?;
            // Set 0700 while /workspace/out is still root-owned so CAP_FOWNER is unnecessary,
            // then hand ownership to uid/gid 65534 before hydrating any untrusted tar bytes.
            let (_, _, chmod_exit) = self
                .exec_in_container(&hydrator_id, vec!["chmod", "0700", "/workspace/out"], None, None)
                .await?;
            if chmod_exit != 0 {
                return Err(SandboxError::ExecutionFailed(
                    "Skill out dir mode init failed".into(),
                ));
            }
            let (_, _, chown_exit) = self
                .exec_in_container(
                    &hydrator_id,
                    vec!["chown", "65534:65534", "/workspace/out"],
                    None,
                    None,
                )
                .await?;
            if chown_exit != 0 {
                return Err(SandboxError::ExecutionFailed(
                    "Skill out dir ownership init failed".into(),
                ));
            }
            self.client
                .upload_to_container(
                    &hydrator_id,
                    Some(bollard::container::UploadToContainerOptions {
                        path: "/workspace/skill",
                        ..Default::default()
                    }),
                    skill_tar.to_vec().into(),
                )
                .await
                .map_err(|e| {
                    SandboxError::ExecutionFailed(format!("Skill package upload failed: {e}"))
                })?;
            self.client
                .upload_to_container(
                    &hydrator_id,
                    Some(bollard::container::UploadToContainerOptions {
                        path: "/workspace/in",
                        ..Default::default()
                    }),
                    input_tar.to_vec().into(),
                )
                .await
                .map_err(|e| {
                    SandboxError::ExecutionFailed(format!("Skill input upload failed: {e}"))
                })?;
            if let Some(wheels_bytes) = wheels_tar {
                self.client
                    .upload_to_container(
                        &hydrator_id,
                        Some(bollard::container::UploadToContainerOptions {
                            path: "/workspace/wheels",
                            ..Default::default()
                        }),
                        wheels_bytes.to_vec().into(),
                    )
                    .await
                    .map_err(|e| {
                        SandboxError::ExecutionFailed(format!("Skill wheels upload failed: {e}"))
                    })?;
            }
            Ok::<(), SandboxError>(())
        }
        .await;
        let _ = self
            .client
            .remove_container(
                &hydrator_id,
                Some(RemoveContainerOptions {
                    force: true,
                    ..Default::default()
                }),
            )
            .await;
        if let Err(err) = hydrate_res {
            let _ = self.remove_skill_script_volumes(identity).await;
            return Err(err);
        }

        let mut host_config = self.build_host_config();
        host_config.network_mode = Some("none".into());
        host_config.readonly_rootfs = Some(true);
        host_config.cap_drop = Some(vec!["ALL".into()]);
        host_config.security_opt = Some(vec!["no-new-privileges:true".into()]);
        host_config.tmpfs = Some(skill_script_tmpfs_config(tmpfs_bytes));
        host_config.mounts = Some(skill_script_execution_mounts(
            skill_vol,
            in_vol,
            out_vol,
            wheels_tar.is_some().then_some(wheels_vol),
        ));
        host_config.log_config = Some(bollard::models::HostConfigLogConfig {
            typ: Some("local".into()),
            config: Some(HashMap::from([
                ("max-size".into(), "8m".into()),
                ("max-file".into(), "1".into()),
                ("compress".into(), "false".into()),
            ])),
        });

        let labels = HashMap::from([
            ("io.elitea.code.job".into(), identity.job_key.clone()),
            (
                "io.elitea.code.request".into(),
                identity.request_digest.clone(),
            ),
            ("io.elitea.skill.mode".into(), "skill-script".into()),
        ]);
        let container = match self
            .client
            .create_container(
                Some(CreateContainerOptions {
                    name: identity.container_name(),
                    platform: None,
                }),
                Config {
                    image: Some(image),
                    env: Some(Vec::new()),
                    labels: Some(labels),
                    user: Some("65534:65534".into()),
                    entrypoint: Some(Vec::new()),
                    cmd: Some(vec![
                        "sh".into(),
                        "-c".into(),
                        "while [ ! -f /workspace/.elitea-dispatch ]; do sleep 0.1; done; exec /usr/local/bin/elitea-code-runner".into(),
                    ]),
                    working_dir: Some("/workspace".into()),
                    host_config: Some(host_config),
                    ..Default::default()
                },
            )
            .await
        {
            Ok(container) => container,
            Err(e) => {
                let _ = self.remove_skill_script_volumes(identity).await;
                return Err(SandboxError::ExecutionFailed(format!(
                    "Skill container creation failed: {e}"
                )));
            }
        };
        let container_id = container.id;
        let provision = async {
            self.client
                .start_container::<String>(&container_id, None)
                .await
                .map_err(|e| {
                    SandboxError::ExecutionFailed(format!("Skill container start failed: {e}"))
                })?;
            for entry in &manifest.entries {
                self.provision_entry(&container_id, entry).await?;
            }
            let (_, _, status) = self
                .exec_in_container(
                    &container_id,
                    vec![
                        "sh",
                        "-c",
                        "printf '%s' \"$1\" > /workspace/.elitea-ready",
                        "sandbox-ready",
                        &identity.request_digest,
                    ],
                    None,
                    None,
                )
                .await?;
            if status != 0 {
                return Err(SandboxError::ExecutionFailed(
                    "Skill script readiness marker could not be recorded".into(),
                ));
            }
            Ok::<(), SandboxError>(())
        };
        let failure = match tokio::time::timeout(self.command_timeout, provision).await {
            Ok(Ok(())) => None,
            Ok(Err(error)) => Some(error),
            Err(_) => Some(SandboxError::ExecutionFailed(
                "Skill script preparation timed out".into(),
            )),
        };
        if let Some(error) = failure {
            DockerSession {
                container_id,
                client: self.client.clone(),
                command_timeout: self.command_timeout,
            }
            .kill_workload()
            .await?;
            return Err(error);
        }

        let session_id = identity.container_name();
        let handle = SessionHandle::new(&session_id);
        self.sessions.write().await.insert(session_id, container_id);
        Ok(handle)
    }

    /// Download `/workspace/out` as a raw TAR stream from a stopped skill-script
    /// container before cleanup removes its runtime and volumes.
    pub async fn download_skill_outputs(
        &self,
        identity: &CodeJobIdentity,
        max_bytes: usize,
    ) -> Result<Vec<u8>, SandboxError> {
        let job = self.observe_code_job(identity).await?.ok_or_else(|| {
            SandboxError::ExecutionFailed(
                "Skill script runtime is absent; cannot export outputs".into(),
            )
        })?;
        if job.running {
            return Err(SandboxError::ExecutionFailed(
                "Skill script runtime is still running; outputs are not finalized".into(),
            ));
        }
        let read = async {
            let mut stream = self.client.download_from_container(
                &job.container_id,
                Some(bollard::container::DownloadFromContainerOptions {
                    path: "/workspace/out",
                }),
            );
            let mut tar_bytes = Vec::new();
            while let Some(chunk) = stream.next().await {
                let chunk = chunk.map_err(|e| {
                    SandboxError::ExecutionFailed(format!("Skill output export failed: {e}"))
                })?;
                if tar_bytes.len().saturating_add(chunk.len()) > max_bytes {
                    return Err(SandboxError::ExecutionFailed(
                        "Skill output archive exceeds size bound".into(),
                    ));
                }
                tar_bytes.extend_from_slice(&chunk);
            }
            Ok(tar_bytes)
        };
        tokio::time::timeout(Duration::from_secs(30), read)
            .await
            .map_err(|_| SandboxError::ExecutionFailed("Skill output export timed out".into()))?
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn skill_script_tmpfs_config_sets_uid_gid_mode_and_clamps_bounds() {
        let low = skill_script_tmpfs_config(0);
        assert_eq!(
            low.get("/workspace").map(String::as_str),
            Some("rw,noexec,nosuid,nodev,size=32m,uid=65534,gid=65534,mode=0700")
        );
        assert!(
            low.get("/workspace")
                .is_some_and(|opts| opts.split(',').any(|part| part == "noexec"))
        );
        assert_eq!(
            low.get("/workspace/tmp").map(String::as_str),
            Some("rw,noexec,nosuid,nodev,size=1m,uid=65534,gid=65534,mode=0700")
        );
        assert!(
            low.get("/workspace/tmp")
                .is_some_and(|opts| opts.split(',').any(|part| part == "noexec"))
        );

        let high = skill_script_tmpfs_config(512 * 1024 * 1024);
        assert_eq!(
            high.get("/workspace/tmp").map(String::as_str),
            Some("rw,noexec,nosuid,nodev,size=128m,uid=65534,gid=65534,mode=0700")
        );

        let exact = skill_script_tmpfs_config(64 * 1024 * 1024);
        assert_eq!(
            exact.get("/workspace/tmp").map(String::as_str),
            Some("rw,noexec,nosuid,nodev,size=64m,uid=65534,gid=65534,mode=0700")
        );
    }

    #[test]
    fn skill_script_hydrator_host_config_is_airgapped_ro_and_only_adds_chown() {
        let mut base = host_config(None, None, DEFAULT_NETWORK_MODE, Some(DEFAULT_PIDS_LIMIT));
        base.tmpfs = Some(HashMap::from([(
            "/workspace".into(),
            "rw,noexec,nosuid,nodev,size=256m,uid=10001,gid=10001,mode=0700".into(),
        )]));
        let cfg = skill_script_hydrator_host_config(base, "skill-v", "in-v", "out-v", Some("wheels-v"));
        assert_eq!(cfg.network_mode.as_deref(), Some("none"));
        assert_eq!(cfg.readonly_rootfs, Some(true));
        assert_eq!(cfg.cap_drop.as_deref(), Some(&["ALL".to_owned()][..]));
        assert_eq!(cfg.cap_add.as_deref(), Some(&["CHOWN".to_owned()][..]));
        assert_eq!(
            cfg.security_opt.as_deref(),
            Some(&["no-new-privileges:true".to_owned()][..])
        );
        assert_eq!(
            cfg.tmpfs
                .as_ref()
                .and_then(|m| m.get("/workspace"))
                .map(String::as_str),
            Some("rw,noexec,nosuid,nodev,size=1m,uid=0,gid=0,mode=0700")
        );
        let targets: Vec<Option<&str>> = cfg
            .mounts
            .as_deref()
            .unwrap_or_default()
            .iter()
            .map(|m| m.target.as_deref())
            .collect();
        assert_eq!(
            targets,
            vec![
                Some("/workspace/skill"),
                Some("/workspace/in"),
                Some("/workspace/out"),
                Some("/workspace/wheels"),
            ]
        );

        let exec_mounts = skill_script_execution_mounts(
            "skill-v".into(),
            "in-v".into(),
            "out-v".into(),
            Some("wheels-v".into()),
        );
        let ro_map: Vec<_> = exec_mounts
            .iter()
            .map(|m| (m.target.as_deref(), m.read_only))
            .collect();
        assert_eq!(
            ro_map,
            vec![
                (Some("/workspace/skill"), Some(true)),
                (Some("/workspace/in"), Some(true)),
                (Some("/workspace/out"), Some(false)),
                (Some("/workspace/wheels"), Some(true)),
            ]
        );
    }

    #[test]
    fn code_wheels_mounts_readonly_and_isolates_hydrator() {
        let id = CodeJobIdentity::new("a".repeat(64), "b".repeat(64)).unwrap();
        let vol = code_wheels_volume_name(&id);
        assert_eq!(vol, format!("elitea-code-wheels-{}", "a".repeat(64)));

        let exec_mount = code_wheels_execution_mount(vol.clone());
        assert_eq!(exec_mount.target.as_deref(), Some("/workspace/wheels"));
        assert_eq!(exec_mount.source.as_deref(), Some(vol.as_str()));
        assert_eq!(exec_mount.read_only, Some(true));

        let host = code_wheels_hydrator_host_config(bollard::models::HostConfig::default(), &vol);
        assert_eq!(host.network_mode.as_deref(), Some("none"));
        assert_eq!(host.readonly_rootfs, Some(true));
        assert_eq!(host.cap_drop.as_deref(), Some(&["ALL".to_owned()][..]));
        assert_eq!(host.cap_add.as_deref(), Some(&["CHOWN".to_owned()][..]));
        assert_eq!(
            host.security_opt.as_deref(),
            Some(&["no-new-privileges:true".to_owned()][..])
        );
        let hmounts = host.mounts.unwrap();
        assert_eq!(hmounts.len(), 1);
        assert_eq!(hmounts[0].target.as_deref(), Some("/workspace/wheels"));
        assert_eq!(hmounts[0].read_only, Some(false));
        assert_eq!(
            CODE_WHEELS_CHOWN_CMD,
            ["chown", "-hR", "10001:10001", "/workspace/wheels"]
        );
    }
}
