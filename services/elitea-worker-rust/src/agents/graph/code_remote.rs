//! Invocation-bound supervisor execution; graph state never selects the runtime.

use super::code_trace::{CodePhase, observe};
use super::{
    code::{CodeLanguage, CodeProvenance},
    code_runtime::{CodeInvocation, CodeSandboxRuntime},
};
use crate::agents::graph::code_timing;
use crate::{
    protocol::control::{AgentControlClient, ClaimBoundSandboxAuthority},
    sandbox::{
        client::{SandboxCallError, SandboxClient, SandboxOutcome},
        request::{Language, PreparedJob},
    },
    transport::control_grpc::TonicControlRpc,
};
use adk_rust::graph::GraphError;
use async_trait::async_trait;
use elitea_agent_runtime::graph::fanout::admission::{
    CodeDeadlineRefusal, CodeRefusalCause, CodeSlot, CodeSlots, StartedSlotRefusal,
    code_attempt_scope, required_window,
};
use std::{collections::BTreeMap, sync::Arc, time::Duration};
#[path = "code_attempt_remote.rs"]
pub(in crate::agents::graph) mod attempt_remote;
#[path = "code_compiled.rs"]
mod compiled;
use elitea_agent_runtime::graph::code_platform_drive as platform_drive;
use elitea_object_ids::ProjectId;
#[path = "code_preparation.rs"]
mod preparation;

/// The project of the startup check of a compiled profile. It names no stored
/// project; the check only proves that the profile accepts a binding.
const STARTUP_VALIDATION_PROJECT: ProjectId = ProjectId::from_uuid(uuid::Uuid::from_u128(1));

#[derive(Clone)]
pub(super) struct CodeRuntimeProfile {
    pub(super) language: CodeLanguage,
    pub(super) platform_client:
        Option<crate::sandbox::platform_client_binding::PlatformClientBinding>,
    pub(super) image_digest: String,
    pub(super) policy_revision: String,
    pub(super) timeout_seconds: u32,
    pub(super) client: SandboxClient,
    preparation: Option<crate::config::PythonPreparationConfig>,
    preparation_client: Option<SandboxClient>,
    compiled_profile: Option<Arc<crate::sandbox::compiled_snapshot::SnapshotProfile>>,
    /// W3-1: the slots of this profile's Supervisor target, shared with every
    /// profile on the same normalised target.
    pub(super) slots: CodeSlots,
    /// The normalised Supervisor target `slots` belongs to, for the lines an
    /// operator reads.
    pub(super) slot_target: Arc<str>,
}

pub(super) struct RemoteCodeRuntime {
    saved_child_scope: Option<
        Arc<dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider>,
    >,
    pub(super) intent_content: Option<Arc<crate::transport::InputContentClient>>,
    pub(super) control: Arc<AgentControlClient<TonicControlRpc>>,
    pub(super) authority: Arc<ClaimBoundSandboxAuthority>,
    pub(super) profiles: Arc<[CodeRuntimeProfile]>,
    journal: Arc<crate::sandbox::dispatch::DispatchJournal>,
    compiled_profile: Option<Arc<crate::sandbox::compiled_snapshot::SnapshotProfile>>,
    debug_sink: Option<Arc<dyn super::code_debug::CodeDebugArtifactSink>>,
    /// The run's deadline (the signed command's), which every fresh Code
    /// attempt is admitted against (W3-1).
    pub(super) execution_deadline: tokio::time::Instant,
}

pub(crate) struct CodeRuntimeFactory {
    intent_content: Option<Arc<crate::transport::InputContentClient>>,
    control: Arc<AgentControlClient<TonicControlRpc>>,
    profiles: Arc<[CodeRuntimeProfile]>,
    journal: Arc<crate::sandbox::dispatch::DispatchJournal>,
    compiled_profile: Option<Arc<crate::sandbox::compiled_snapshot::SnapshotProfile>>,
    debug_sink: Option<Arc<dyn super::code_debug::CodeDebugArtifactSink>>,
    /// One set of Code slots per normalised Supervisor target (W3-1, C4).
    code_slots: BTreeMap<String, CodeSlots>,
}

/// The slots of `target`: the existing set of its normalised Supervisor, or
/// a new one of `capacity`. `RuntimeDeployConfig::validate` has already
/// refused a target that does not normalise and profiles on one target that
/// disagree, so the first capacity is every profile's.
fn slots_for(table: &mut BTreeMap<String, CodeSlots>, target: &str, capacity: u32) -> CodeSlots {
    table
        .entry(slot_key(target).to_string())
        .or_insert_with(|| CodeSlots::new(capacity))
        .clone()
}

/// The normalised Supervisor target (`crate::config::code_slot_target`).
fn slot_key(target: &str) -> Arc<str> {
    crate::config::code_slot_target(target)
        .unwrap_or_else(|_| target.to_owned())
        .into()
}
impl CodeRuntimeFactory {
    pub(crate) fn new(
        control: Arc<AgentControlClient<TonicControlRpc>>,
        profiles: Vec<(
            crate::config::SandboxRuntimeConfig,
            SandboxClient,
            Option<SandboxClient>,
        )>,
        state: sqlx::PgPool,
    ) -> Self {
        let mut code_slots = BTreeMap::new();
        let profiles = profiles
            .into_iter()
            .map(|(config, client, preparation_client)| CodeRuntimeProfile {
                slots: slots_for(
                    &mut code_slots,
                    &config.target,
                    config.effective_code_slots(),
                ),
                slot_target: slot_key(&config.target),
                language: match config.language {
                    Language::Python => CodeLanguage::Python,
                    Language::JavaScript => CodeLanguage::JavaScript,
                    Language::TypeScript => CodeLanguage::TypeScript,
                    Language::Rust => CodeLanguage::Rust,
                },
                platform_client: None,
                image_digest: config.image_digest,
                policy_revision: config.policy_revision,
                timeout_seconds: config.timeout_seconds,
                client,
                preparation: config.preparation,
                preparation_client,
                compiled_profile: None,
            })
            .collect::<Vec<_>>()
            .into();
        Self {
            intent_content: None,
            control,
            profiles,
            journal: {
                let journal = Arc::new(crate::sandbox::dispatch::DispatchJournal::new(state));
                // #2234: the terminal path refills a run's failure output
                // from the journal's durable copy after a restart.
                crate::protocol::terminal_detail::install_durable(journal.clone());
                journal
            },
            compiled_profile: None,
            debug_sink: None,
            code_slots,
        }
    }

    /// One startup INFO line per Supervisor target: the Code slots in force
    /// (D2: the default is the shipped Supervisor concurrency, so an operator
    /// sees what to match).
    pub(crate) fn log_code_slots(&self) {
        for (target, slots) in &self.code_slots {
            tracing::info!(
                event = "code_slots_configured",
                supervisor_target = target.as_str(),
                code_slots = slots.capacity(),
            );
        }
    }
    /// Add one exact operator/image broker profile. Existing pure profiles stay
    /// unchanged; saved YAML selects only the capability boolean.
    #[allow(
        clippy::needless_pass_by_value,
        reason = "Preserve existing ownership and caller contracts."
    )]
    pub(crate) fn with_platform_client(
        mut self,
        config: crate::config::SandboxRuntimeConfig,
        client: SandboxClient,
        preparation_client: Option<SandboxClient>,
        policy: crate::sandbox::platform_client_binding::PlatformClientPolicy,
        compiled_profile: Option<Arc<crate::sandbox::compiled_snapshot::SnapshotProfile>>,
    ) -> Result<Self, GraphError> {
        let language = match config.language {
            Language::Python => CodeLanguage::Python,
            Language::JavaScript => CodeLanguage::JavaScript,
            Language::TypeScript => CodeLanguage::TypeScript,
            Language::Rust => CodeLanguage::Rust,
        };
        if compiled_profile.is_some() && language != CodeLanguage::Rust {
            return Err(failed("Compiled broker profiles require Rust execution."));
        }
        if language == CodeLanguage::Rust && config.policy_revision != "cargo-broker-execute-v1" {
            return Err(failed(
                "Rust broker execution requires its fixed measured profile.",
            ));
        }
        if self
            .profiles
            .iter()
            .any(|profile| profile.language == language && profile.platform_client.is_some())
        {
            return Err(failed("The broker profile binding is ambiguous."));
        }
        let binding = policy
            .binding()
            .map_err(|_| failed("The broker operator policy is invalid."))?;
        let validation_job = PreparedJob::new(
            config.language,
            "validate".into(),
            std::collections::BTreeMap::new(),
            config.image_digest.clone(),
            config.policy_revision.clone(),
            config.timeout_seconds,
        )
        .map_err(|_| failed("The broker execution profile is invalid."))?;
        if let Some(profile) = &compiled_profile {
            profile
                .binding(
                    &validation_job,
                    "startup-validation",
                    STARTUP_VALIDATION_PROJECT,
                )
                .map_err(|_| {
                    failed("The broker compiled attestation does not match its execution profile.")
                })?;
        }
        let mut profiles = self.profiles.iter().cloned().collect::<Vec<_>>();
        profiles.push(CodeRuntimeProfile {
            slots: slots_for(
                &mut self.code_slots,
                &config.target,
                config.effective_code_slots(),
            ),
            slot_target: slot_key(&config.target),
            language,
            platform_client: Some(binding),
            image_digest: config.image_digest,
            policy_revision: config.policy_revision,
            timeout_seconds: config.timeout_seconds,
            client,
            preparation: config.preparation,
            preparation_client,
            compiled_profile,
        });
        self.profiles = profiles.into();
        Ok(self)
    }
    pub(crate) fn with_code_intents(
        mut self,
        input: Arc<crate::transport::InputContentClient>,
    ) -> Self {
        self.intent_content = Some(input);
        self
    }
    pub(crate) fn with_debug_artifacts(
        mut self,
        sink: Arc<dyn super::code_debug::CodeDebugArtifactSink>,
    ) -> Self {
        self.debug_sink = Some(sink);
        self
    }
    /// Attach only after Main profile attestation and supervisor assembly are verified.
    /// Default construction leaves compiled snapshots disabled.
    #[allow(dead_code)] // Deployment assembly remains gated on verified profile producers.
    pub(crate) fn with_compiled_snapshots(
        mut self,
        profile: Arc<crate::sandbox::compiled_snapshot::SnapshotProfile>,
    ) -> Self {
        self.compiled_profile = Some(profile);
        self
    }
    /// `execution_deadline` is the run's (`OrdinaryNativeAgentPlan::execution_deadline`):
    /// every fresh Code attempt of this runtime is admitted against it.
    pub(crate) fn attach(
        &self,
        nodes: super::compiler::PipelineNodeRuntimes,
        authority: Arc<ClaimBoundSandboxAuthority>,
        execution_deadline: tokio::time::Instant,
    ) -> super::compiler::PipelineNodeRuntimes {
        nodes.with_code(self.bind(authority, execution_deadline))
    }

    pub(in crate::agents) fn bind(
        &self,
        authority: Arc<ClaimBoundSandboxAuthority>,
        execution_deadline: tokio::time::Instant,
    ) -> Arc<dyn CodeSandboxRuntime> {
        Arc::new(RemoteCodeRuntime {
            saved_child_scope: None,
            intent_content: self.intent_content.clone(),
            control: self.control.clone(),
            authority,
            profiles: self.profiles.clone(),
            journal: self.journal.clone(),
            compiled_profile: self.compiled_profile.clone(),
            debug_sink: self.debug_sink.clone(),
            execution_deadline,
        })
    }

    /// Build a supervisor-backed executor for air-gapped `run_skill_script` runs.
    pub(in crate::agents) fn skill_script_executor(
        &self,
        authority: Arc<ClaimBoundSandboxAuthority>,
        execution_deadline: tokio::time::Instant,
    ) -> Arc<dyn crate::agents::skills_runtime::SkillScriptExecutor> {
        Arc::new(RemoteSkillScriptExecutor {
            intent_content: self.intent_content.clone(),
            control: Arc::clone(&self.control),
            authority,
            profiles: Arc::clone(&self.profiles),
            journal: Arc::clone(&self.journal),
            execution_deadline,
        })
    }
}

struct RemoteSkillScriptExecutor {
    intent_content: Option<Arc<crate::transport::InputContentClient>>,
    control: Arc<AgentControlClient<TonicControlRpc>>,
    authority: Arc<ClaimBoundSandboxAuthority>,
    profiles: Arc<[CodeRuntimeProfile]>,
    journal: Arc<crate::sandbox::dispatch::DispatchJournal>,
    execution_deadline: tokio::time::Instant,
}

#[async_trait]
impl crate::agents::skills_runtime::SkillScriptExecutor for RemoteSkillScriptExecutor {
    async fn execute(
        &self,
        invocation: crate::agents::skills_runtime::SkillScriptInvocation,
    ) -> Result<
        crate::agents::skills_runtime::SkillScriptExecutorOutcome,
        crate::agents::skills_runtime::SkillScriptExecError,
    > {
        use crate::agents::skills_runtime::SkillScriptExecError;
        let mut matching = self.profiles.iter().filter(|profile| {
            profile.language == CodeLanguage::Python && profile.platform_client.is_none()
        });
        let Some(profile) = matching.next() else {
            return Err(SkillScriptExecError::Unavailable(
                "No Python sandbox runtime is configured.".to_owned(),
            ));
        };
        if matching.next().is_some() {
            return Err(SkillScriptExecError::Unavailable(
                "Multiple Python sandbox runtimes are configured.".to_owned(),
            ));
        }

        let _slot = profile
            .slots
            .acquire_until(self.execution_deadline)
            .await
            .map_err(|_| {
                SkillScriptExecError::Rejected(
                    "Insufficient remaining run deadline for skill script slot.".to_owned(),
                )
            })?;
        let now = tokio::time::Instant::now();
        let effective_timeout = effective_skill_script_timeout_seconds(
            invocation.spec.timeout_seconds,
            profile.timeout_seconds,
        );
        let required = Duration::from_secs(u64::from(effective_timeout))
            .saturating_add(Duration::from_secs(10));
        if now
            .checked_add(required)
            .is_none_or(|end| end > self.execution_deadline)
        {
            return Err(SkillScriptExecError::Rejected(
                "Insufficient remaining run deadline for skill script execution.".to_owned(),
            ));
        }

        let mut effective_invocation = invocation;
        let bundle = if skill_requires_wheel_preparation(&effective_invocation.skill_files) {
            let prepared_bundle = prepare_skill_python_dependencies(
                self.intent_content.as_deref(),
                &self.control,
                &self.authority,
                &self.journal,
                profile,
                &effective_invocation,
                self.execution_deadline,
            )
            .await?;
            effective_invocation.spec.dependency_bundle_sha256 =
                Some(prepared_bundle.root().to_owned());
            Some(prepared_bundle)
        } else {
            None
        };

        let (job, chunked_hydration) = build_skill_script_job(&effective_invocation, profile)?;
        let scope = self
            .authority
            .dispatch_scope()
            .map_err(|err| SkillScriptExecError::Rejected(err.to_string()))?;
        let digest = job
            .fingerprint()
            .map_err(|_| SkillScriptExecError::Rejected("invalid_job_digest".to_owned()))?;
        self.journal
            .register(
                &scope,
                &effective_invocation.activation_key,
                &digest,
                profile.client.audience(),
            )
            .await
            .map_err(|err| SkillScriptExecError::Unavailable(err.to_string()))?;

        poll_skill_script_execution(
            &self.control,
            &self.authority,
            &self.journal,
            profile,
            &scope,
            &effective_invocation.activation_key,
            digest,
            &job,
            bundle.as_ref(),
            chunked_hydration.then_some(&effective_invocation),
        )
        .await
    }
}

pub(super) fn effective_skill_script_timeout_seconds(requested: u32, profile_limit: u32) -> u32 {
    requested.min(profile_limit).clamp(
        crate::sandbox::skill_script::SKILL_SCRIPT_MIN_TIMEOUT_SECONDS,
        crate::sandbox::skill_script::SKILL_SCRIPT_MAX_TIMEOUT_SECONDS,
    )
}

fn build_skill_script_input(
    invocation: &crate::agents::skills_runtime::SkillScriptInvocation,
    effective_spec: &crate::sandbox::skill_script::SkillScriptSpec,
) -> Result<
    (BTreeMap<String, serde_json::Value>, bool),
    crate::agents::skills_runtime::SkillScriptExecError,
> {
    use crate::agents::skills_runtime::SkillScriptExecError;
    use base64::Engine as _;

    let mut input = BTreeMap::new();
    input.insert(
        "skill_script_spec".to_owned(),
        serde_json::to_value(effective_spec)
            .map_err(|_| SkillScriptExecError::Rejected("invalid_spec".to_owned()))?,
    );
    input.insert(
        "stdin_utf8".to_owned(),
        serde_json::Value::String(String::from_utf8_lossy(&invocation.stdin).into_owned()),
    );
    let package_entries: Vec<serde_json::Value> = invocation
        .skill_files
        .iter()
        .map(|file| {
            serde_json::json!({
                "path": file.path,
                "sha256": file.sha256,
                "size_bytes": file.bytes.len(),
            })
        })
        .collect();
    let input_entries: Vec<serde_json::Value> = invocation
        .input_files
        .iter()
        .map(|file| {
            serde_json::json!({
                "artifact_id": file.meta.artifact_id,
                "path": file.meta.path,
                "sha256": file.meta.sha256,
                "size_bytes": file.bytes.len(),
            })
        })
        .collect();
    input.insert(
        "skill_package_files".to_owned(),
        serde_json::Value::Array(package_entries),
    );
    input.insert(
        "input_artifacts_manifest".to_owned(),
        serde_json::Value::Array(input_entries),
    );

    let total_raw_bytes: usize = invocation
        .skill_files
        .iter()
        .map(|f| f.bytes.len())
        .chain(invocation.input_files.iter().map(|f| f.bytes.len()))
        .sum();
    let chunked_hydration = total_raw_bytes > 450 * 1024;
    if !chunked_hydration {
        let mut skill_b64 = serde_json::Map::with_capacity(invocation.skill_files.len());
        for file in &invocation.skill_files {
            skill_b64.insert(
                file.path.clone(),
                serde_json::Value::String(
                    base64::engine::general_purpose::STANDARD.encode(&file.bytes),
                ),
            );
        }
        let mut input_b64 = serde_json::Map::with_capacity(invocation.input_files.len());
        for file in &invocation.input_files {
            input_b64.insert(
                file.meta.path.clone(),
                serde_json::Value::String(
                    base64::engine::general_purpose::STANDARD.encode(&file.bytes),
                ),
            );
        }
        input.insert(
            "skill_files_b64".to_owned(),
            serde_json::Value::Object(skill_b64),
        );
        input.insert(
            "input_files_b64".to_owned(),
            serde_json::Value::Object(input_b64),
        );
    }
    Ok((input, chunked_hydration))
}

pub(super) fn build_skill_script_job(
    invocation: &crate::agents::skills_runtime::SkillScriptInvocation,
    profile: &CodeRuntimeProfile,
) -> Result<(PreparedJob, bool), crate::agents::skills_runtime::SkillScriptExecError> {
    use crate::agents::skills_runtime::SkillScriptExecError;
    let mut effective_spec = invocation.spec.clone();
    effective_spec.timeout_seconds = effective_skill_script_timeout_seconds(
        invocation.spec.timeout_seconds,
        profile.timeout_seconds,
    );
    let launcher = format!("# elitea-skill-script:{}\n", effective_spec.script_path);
    let (input, chunked_hydration) = build_skill_script_input(invocation, &effective_spec)?;
    let base = PreparedJob::new(
        Language::Python,
        launcher,
        input,
        profile.image_digest.clone(),
        profile.policy_revision.clone(),
        effective_spec.timeout_seconds,
    )
    .map_err(|_| SkillScriptExecError::Rejected("invalid_prepared_skill_job".to_owned()))?;
    let base = if let Some(bundle_sha) = &effective_spec.dependency_bundle_sha256 {
        base.with_python_dependency_bundle(bundle_sha.clone())
            .map_err(|_| SkillScriptExecError::Rejected("invalid_skill_wheels_bundle".to_owned()))?
    } else {
        base
    };
    let prepared = base
        .with_skill_script(effective_spec)
        .map_err(|_| SkillScriptExecError::Rejected("invalid_prepared_skill_job".to_owned()))?;
    Ok((prepared, chunked_hydration))
}

fn has_py_extension(path: &str) -> bool {
    std::path::Path::new(path)
        .extension()
        .is_some_and(|ext| ext.eq_ignore_ascii_case("py"))
}

/// Conservatively determine whether a frozen skill package needs isolated wheel preparation.
/// Never executes any skill code: inspects only manifest file presence and static import tokens.
pub(super) fn skill_requires_wheel_preparation(
    skill_files: &[crate::agents::skills_runtime::HydratedSkillFile],
) -> bool {
    let mut local_stems = std::collections::BTreeSet::new();
    for file in skill_files {
        if let Some(sub) = file.path.strip_prefix("scripts/") {
            let mut parts = sub.split('/');
            if let Some(first) = parts.next() {
                if parts.next().is_none() && has_py_extension(first) {
                    let stem = &first[..first.len() - 3];
                    if !stem.is_empty() && stem != "__init__" {
                        local_stems.insert(stem.to_owned());
                    }
                } else if sub.ends_with("/__init__.py") {
                    local_stems.insert(first.to_owned());
                }
            }
        }
    }
    for file in skill_files {
        if file.path == "requirements.txt" || file.path == "pyproject.toml" {
            if !file.bytes.iter().all(u8::is_ascii_whitespace) {
                return true;
            }
            continue;
        }
        if file.path.starts_with("scripts/")
            && has_py_extension(&file.path)
            && let Ok(text) = std::str::from_utf8(&file.bytes)
        {
            if text.contains("# /// script") {
                return true;
            }
            for raw_line in text.lines() {
                let line = raw_line.trim_start();
                if let Some(rest) = line.strip_prefix("import ") {
                    for part in rest.split(',') {
                        let root = part
                            .split_whitespace()
                            .next()
                            .unwrap_or("")
                            .split('.')
                            .next()
                            .unwrap_or("");
                        if is_potential_third_party_import(root, &local_stems) {
                            return true;
                        }
                    }
                } else if let Some(rest) = line.strip_prefix("from ")
                    && !rest.starts_with('.')
                {
                    let root = rest
                        .split_whitespace()
                        .next()
                        .unwrap_or("")
                        .split('.')
                        .next()
                        .unwrap_or("");
                    if is_potential_third_party_import(root, &local_stems) {
                        return true;
                    }
                }
            }
        }
    }
    false
}

fn is_potential_third_party_import(
    root: &str,
    local_stems: &std::collections::BTreeSet<String>,
) -> bool {
    const STDLIB: &[&str] = &[
        "__future__",
        "abc",
        "argparse",
        "array",
        "ast",
        "asyncio",
        "base64",
        "binascii",
        "bisect",
        "builtins",
        "calendar",
        "cmath",
        "collections",
        "concurrent",
        "configparser",
        "contextlib",
        "copy",
        "csv",
        "dataclasses",
        "datetime",
        "decimal",
        "difflib",
        "email",
        "enum",
        "errno",
        "fnmatch",
        "fractions",
        "functools",
        "gc",
        "getopt",
        "getpass",
        "glob",
        "gzip",
        "hashlib",
        "heapq",
        "hmac",
        "html",
        "http",
        "importlib",
        "inspect",
        "io",
        "ipaddress",
        "itertools",
        "json",
        "keyword",
        "logging",
        "lzma",
        "math",
        "mimetypes",
        "multiprocessing",
        "numbers",
        "operator",
        "os",
        "pathlib",
        "pickle",
        "platform",
        "pprint",
        "queue",
        "random",
        "re",
        "secrets",
        "shlex",
        "shutil",
        "signal",
        "socket",
        "sqlite3",
        "ssl",
        "stat",
        "statistics",
        "string",
        "struct",
        "subprocess",
        "sys",
        "tarfile",
        "tempfile",
        "textwrap",
        "threading",
        "time",
        "timeit",
        "tomllib",
        "traceback",
        "types",
        "typing",
        "unicodedata",
        "unittest",
        "urllib",
        "uuid",
        "warnings",
        "weakref",
        "xml",
        "zipfile",
        "zlib",
    ];
    !root.is_empty()
        && !local_stems.contains(root)
        && root.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'_')
        && !STDLIB.contains(&root)
}

fn build_skill_preparation_source_json(
    script_path: &str,
    skill_files: &[crate::agents::skills_runtime::HydratedSkillFile],
) -> Result<String, crate::agents::skills_runtime::SkillScriptExecError> {
    use crate::agents::skills_runtime::SkillScriptExecError;
    let mut files = serde_json::Map::new();
    for file in skill_files {
        let relevant = file.path == "requirements.txt"
            || file.path == "pyproject.toml"
            || (file.path.starts_with("scripts/") && has_py_extension(&file.path));
        if !relevant {
            continue;
        }
        let text = std::str::from_utf8(&file.bytes).map_err(|_| {
            SkillScriptExecError::Rejected(
                "Skill Python manifest/script is not valid UTF-8.".to_owned(),
            )
        })?;
        if text.contains('\0') || text.len() > 256 * 1024 {
            return Err(SkillScriptExecError::Rejected(
                "Skill Python manifest/script exceeds 256 KiB or contains NUL.".to_owned(),
            ));
        }
        files.insert(
            file.path.clone(),
            serde_json::Value::String(text.to_owned()),
        );
    }
    let json = serde_json::to_string(&serde_json::json!({
        "script_path": script_path,
        "files": files,
    }))
    .map_err(|_| SkillScriptExecError::Rejected("invalid_skill_prep_source".to_owned()))?;
    if json.len() > 768 * 1024 {
        return Err(SkillScriptExecError::Rejected(
            "Skill Python manifests exceed 768 KiB preparation budget.".to_owned(),
        ));
    }
    Ok(json)
}

#[allow(clippy::too_many_arguments)]
async fn step_skill_wheel_publication(
    control: &AgentControlClient<TonicControlRpc>,
    authority: &ClaimBoundSandboxAuthority,
    journal: &crate::sandbox::dispatch::DispatchJournal,
    scope: &crate::sandbox::dispatch::DispatchScope,
    activation: &[u8; 32],
    digest: [u8; 32],
    prep_client: &SandboxClient,
    job: &crate::sandbox::preparation::PreparationJob,
    recorded: &crate::sandbox::dependency_bundle::DependencyBundle,
    index: &mut usize,
    deadline: tokio::time::Instant,
) -> Result<(bool, bool), crate::agents::skills_runtime::SkillScriptExecError> {
    use crate::agents::skills_runtime::SkillScriptExecError;
    use crate::sandbox::client::PublicationOutcome;

    let attempt = control.publish_sandbox_dependencies(
        prep_client,
        authority,
        activation,
        job,
        recorded,
        *index,
    );
    match tokio::time::timeout_at(deadline, attempt)
        .await
        .map_err(|_| SkillScriptExecError::Uncertain("preparation_timeout".to_owned()))?
    {
        Ok(PublicationOutcome::Completed) => {
            journal
                .resolve(scope, activation, &digest, prep_client.audience())
                .await
                .map_err(|err| SkillScriptExecError::Unavailable(err.to_string()))?;
            Ok((true, false))
        }
        Ok(PublicationOutcome::Pending) => {
            let mut wait = true;
            if *index < recorded.file_count() {
                *index += 1;
                wait = false;
            }
            Ok((false, wait))
        }
        Ok(PublicationOutcome::Failed { code }) => {
            let _ = journal
                .resolve(scope, activation, &digest, prep_client.audience())
                .await;
            Err(SkillScriptExecError::Failed {
                code,
                detail: Some("Skill Python dependency wheel preparation failed.".to_owned()),
            })
        }
        Ok(PublicationOutcome::Cancelled) => {
            let _ = journal
                .resolve(scope, activation, &digest, prep_client.audience())
                .await;
            Err(SkillScriptExecError::Cancelled)
        }
        Ok(PublicationOutcome::Uncertain { code }) => Err(SkillScriptExecError::Uncertain(code)),
        Err(err) if preparation::retryable(&err) => Ok((false, true)),
        Err(err) => Err(SkillScriptExecError::Rejected(err.to_string())),
    }
}

#[allow(clippy::too_many_arguments)]
async fn step_skill_wheel_preparation(
    control: &AgentControlClient<TonicControlRpc>,
    authority: &ClaimBoundSandboxAuthority,
    journal: &crate::sandbox::dispatch::DispatchJournal,
    scope: &crate::sandbox::dispatch::DispatchScope,
    activation: &[u8; 32],
    digest: [u8; 32],
    prep_timeout_seconds: u32,
    prep_client: &SandboxClient,
    job: &crate::sandbox::preparation::PreparationJob,
    deadline: &mut tokio::time::Instant,
) -> Result<
    (
        Option<crate::sandbox::dependency_bundle::DependencyBundle>,
        bool,
        bool,
    ),
    crate::agents::skills_runtime::SkillScriptExecError,
> {
    use crate::agents::skills_runtime::SkillScriptExecError;
    use crate::sandbox::client::PreparationOutcome;

    let attempt = control.prepare_sandbox_dependencies(prep_client, authority, activation, job);
    match tokio::time::timeout_at(*deadline, attempt)
        .await
        .map_err(|_| SkillScriptExecError::Uncertain("preparation_timeout".to_owned()))?
    {
        Ok(PreparationOutcome::Completed(recorded)) => {
            journal
                .resolve(scope, activation, &digest, prep_client.audience())
                .await
                .map_err(|err| SkillScriptExecError::Unavailable(err.to_string()))?;
            if !job.matches_bundle(&recorded) {
                return Err(SkillScriptExecError::Rejected(
                    "Skill wheel bundle failed verification.".to_owned(),
                ));
            }
            Ok((Some(recorded), true, false))
        }
        Ok(PreparationOutcome::Pending(recorded)) => {
            let wait = recorded.is_none();
            if recorded.is_some() {
                *deadline = observation_deadline(prep_timeout_seconds);
            }
            if recorded.as_ref().is_some_and(|v| !job.matches_bundle(v)) {
                return Err(SkillScriptExecError::Rejected(
                    "Skill wheel bundle failed verification.".to_owned(),
                ));
            }
            Ok((recorded, false, wait))
        }
        Ok(PreparationOutcome::Failed { code }) => {
            let _ = journal
                .resolve(scope, activation, &digest, prep_client.audience())
                .await;
            Err(SkillScriptExecError::Failed {
                code,
                detail: Some("Skill Python dependency wheel preparation failed.".to_owned()),
            })
        }
        Ok(PreparationOutcome::Cancelled) => {
            let _ = journal
                .resolve(scope, activation, &digest, prep_client.audience())
                .await;
            Err(SkillScriptExecError::Cancelled)
        }
        Ok(PreparationOutcome::Uncertain { code }) => Err(SkillScriptExecError::Uncertain(code)),
        Err(err) if preparation::retryable(&err) => Ok((None, false, true)),
        Err(err) => Err(SkillScriptExecError::Rejected(err.to_string())),
    }
}

fn build_skill_preparation_job(
    packages: &crate::sandbox::code_packages::CodePackagePolicy,
    prep_cfg: &crate::config::PythonPreparationConfig,
    invocation: &crate::agents::skills_runtime::SkillScriptInvocation,
) -> Result<
    crate::sandbox::preparation::PreparationJob,
    crate::agents::skills_runtime::SkillScriptExecError,
> {
    use crate::agents::skills_runtime::SkillScriptExecError;
    use crate::sandbox::preparation::PreparationJob;

    let source =
        build_skill_preparation_source_json(&invocation.spec.script_path, &invocation.skill_files)?;
    if packages
        .mirrors()
        .is_some_and(|mirrors| !mirrors.has_native_python())
    {
        return Err(SkillScriptExecError::Rejected(
            "code_package_not_allowed".to_owned(),
        ));
    }
    let base = PreparationJob::new_skill_python(
        source,
        prep_cfg.image_digest.clone(),
        prep_cfg.policy_revision.clone(),
        prep_cfg.timeout_seconds,
    );
    let base = match &prep_cfg.native_platform {
        Some(platform) => base.and_then(|job| job.with_platform(platform.clone())),
        None => base,
    };
    base.and_then(|job| job.with_packages(packages))
        .and_then(|job| job.with_registries(packages))
        .map_err(|_| SkillScriptExecError::Rejected("invalid_skill_preparation_job".to_owned()))
}

fn skill_wheel_cache_key(
    packages: &crate::sandbox::code_packages::CodePackagePolicy,
    prep_cfg: &crate::config::PythonPreparationConfig,
    profile: &CodeRuntimeProfile,
    job: &crate::sandbox::preparation::PreparationJob,
    invocation: &crate::agents::skills_runtime::SkillScriptInvocation,
) -> [u8; 32] {
    use crate::sandbox::dependency_cache::{
        DependencyCacheKeyInput, SKILL_WHEELS_RUNTIME_KIND, canonical_skill_python_dependency_spec,
        compute_dependency_cache_key,
    };
    let registries = packages
        .mirrors()
        .map(crate::sandbox::code_packages::Registries::for_native_python);
    let dep_spec = canonical_skill_python_dependency_spec(
        &invocation.spec.script_path,
        &invocation.skill_files,
        &prep_cfg.policy_revision,
        job.platform(),
        registries.as_ref(),
    );
    compute_dependency_cache_key(&DependencyCacheKeyInput {
        language: job.language(),
        bundle_runtime_kind: SKILL_WHEELS_RUNTIME_KIND,
        platform: job.platform(),
        preparer_image_digest: &prep_cfg.image_digest,
        preparer_policy_revision: &prep_cfg.policy_revision,
        execution_image_digest: &profile.image_digest,
        execution_policy_revision: &profile.policy_revision,
        dependency_spec: &dep_spec,
        packages,
        author_lock: None,
    })
}

#[allow(clippy::too_many_arguments)]
async fn run_skill_wheel_prepare_loop(
    control: &AgentControlClient<TonicControlRpc>,
    authority: &ClaimBoundSandboxAuthority,
    journal: &crate::sandbox::dispatch::DispatchJournal,
    scope: &crate::sandbox::dispatch::DispatchScope,
    activation: &[u8; 32],
    digest: [u8; 32],
    prep_timeout_seconds: u32,
    prep_client: &SandboxClient,
    job: &crate::sandbox::preparation::PreparationJob,
) -> Result<
    crate::sandbox::dependency_bundle::DependencyBundle,
    crate::agents::skills_runtime::SkillScriptExecError,
> {
    use crate::agents::skills_runtime::SkillScriptExecError;
    let mut deadline = observation_deadline(prep_timeout_seconds);
    let mut bundle: Option<crate::sandbox::dependency_bundle::DependencyBundle> = None;
    let mut index = 0;
    loop {
        let wait = if let Some(recorded) = &bundle {
            let (done, should_wait) = step_skill_wheel_publication(
                control,
                authority,
                journal,
                scope,
                activation,
                digest,
                prep_client,
                job,
                recorded,
                &mut index,
                deadline,
            )
            .await?;
            if done {
                return bundle.ok_or_else(|| {
                    SkillScriptExecError::Uncertain("preparation_bundle_missing".to_owned())
                });
            }
            should_wait
        } else {
            let (next_bundle, completed, should_wait) = step_skill_wheel_preparation(
                control,
                authority,
                journal,
                scope,
                activation,
                digest,
                prep_timeout_seconds,
                prep_client,
                job,
                &mut deadline,
            )
            .await?;
            if completed {
                return next_bundle.ok_or_else(|| {
                    SkillScriptExecError::Uncertain("preparation_bundle_missing".to_owned())
                });
            }
            bundle = next_bundle;
            should_wait
        };
        if tokio::time::Instant::now() >= deadline {
            return Err(SkillScriptExecError::Uncertain(
                "preparation_timeout".to_owned(),
            ));
        }
        if wait {
            tokio::time::sleep_until(
                (tokio::time::Instant::now() + code_timing::CODE_RECONCILE_INTERVAL).min(deadline),
            )
            .await;
        }
    }
}

async fn prepare_skill_python_dependencies(
    intent_content: Option<&crate::transport::InputContentClient>,
    control: &AgentControlClient<TonicControlRpc>,
    authority: &ClaimBoundSandboxAuthority,
    journal: &crate::sandbox::dispatch::DispatchJournal,
    profile: &CodeRuntimeProfile,
    invocation: &crate::agents::skills_runtime::SkillScriptInvocation,
    execution_deadline: tokio::time::Instant,
) -> Result<
    crate::sandbox::dependency_bundle::DependencyBundle,
    crate::agents::skills_runtime::SkillScriptExecError,
> {
    use crate::agents::skills_runtime::SkillScriptExecError;
    use crate::protocol::elitea::runtime::v1::SandboxBundleKindV1;
    use crate::sandbox::preparation::preparation_activation;

    let (Some(prep_cfg), Some(prep_client)) = (&profile.preparation, &profile.preparation_client)
    else {
        return Err(SkillScriptExecError::Unavailable(
            "Skill requires Python wheel preparation, but no preparation sandbox is configured."
                .to_owned(),
        ));
    };
    let packages = authority
        .code_packages()
        .map_err(|_| SkillScriptExecError::Rejected("allowlist_invalid".to_owned()))?;
    let job = build_skill_preparation_job(&packages, prep_cfg, invocation)?;
    let digest = job.fingerprint().map_err(|_| {
        SkillScriptExecError::Rejected("invalid_skill_preparation_digest".to_owned())
    })?;
    let scope = authority
        .dispatch_scope()
        .map_err(|err| SkillScriptExecError::Rejected(err.to_string()))?;
    let activation = preparation_activation(&invocation.activation_key);
    let recorded = journal
        .contains_activation(&scope, &activation)
        .await
        .map_err(|err| SkillScriptExecError::Unavailable(err.to_string()))?;
    let cache_key = skill_wheel_cache_key(&packages, prep_cfg, profile, &job, invocation);
    let allow_record = if recorded {
        false
    } else {
        match preparation::lookup_dependency_cache_step(
            intent_content,
            authority,
            SandboxBundleKindV1::Python,
            &cache_key,
            &job,
            &packages,
            None,
            execution_deadline,
        )
        .await
        {
            preparation::CacheLookupDisposition::Hit(bundle) => return Ok(bundle),
            preparation::CacheLookupDisposition::FailClosed => {
                return Err(SkillScriptExecError::Rejected(
                    "sandbox_dependency_cache_rejected".to_owned(),
                ));
            }
            preparation::CacheLookupDisposition::Miss { allow_record } => allow_record,
        }
    };
    journal
        .register(&scope, &activation, &digest, prep_client.audience())
        .await
        .map_err(|err| SkillScriptExecError::Unavailable(err.to_string()))?;

    let completed = run_skill_wheel_prepare_loop(
        control,
        authority,
        journal,
        &scope,
        &activation,
        digest,
        prep_cfg.timeout_seconds,
        prep_client,
        &job,
    )
    .await?;
    if !job.matches_bundle(&completed) {
        return Err(SkillScriptExecError::Rejected(
            "Skill wheel bundle failed verification.".to_owned(),
        ));
    }
    if allow_record {
        preparation::record_dependency_cache_best_effort(
            intent_content,
            authority,
            SandboxBundleKindV1::Python,
            &cache_key,
            completed.root(),
        )
        .await;
    }
    Ok(completed)
}

#[allow(clippy::too_many_arguments)]
async fn poll_skill_script_execution(
    control: &AgentControlClient<TonicControlRpc>,
    authority: &ClaimBoundSandboxAuthority,
    journal: &crate::sandbox::dispatch::DispatchJournal,
    profile: &CodeRuntimeProfile,
    scope: &crate::sandbox::dispatch::DispatchScope,
    activation_key: &[u8; 32],
    digest: [u8; 32],
    job: &PreparedJob,
    bundle: Option<&crate::sandbox::dependency_bundle::DependencyBundle>,
    mut pending_hydration: Option<&crate::agents::skills_runtime::SkillScriptInvocation>,
) -> Result<
    crate::agents::skills_runtime::SkillScriptExecutorOutcome,
    crate::agents::skills_runtime::SkillScriptExecError,
> {
    use crate::agents::skills_runtime::SkillScriptExecError;
    let deadline = observation_deadline(job.skill_script().map_or(30, |s| s.timeout_seconds));
    loop {
        if let Some(invocation) = pending_hydration {
            if hydrate_pending_skill_inputs(
                control,
                authority,
                profile,
                activation_key,
                job,
                invocation,
                deadline,
            )
            .await?
            {
                pending_hydration = None;
            } else {
                continue;
            }
        }

        let attempt = control.submit_skill_script_job(
            &profile.client,
            authority,
            activation_key,
            job,
            bundle,
        );
        let outcome = tokio::time::timeout_at(deadline, attempt)
            .await
            .map_err(|_| SkillScriptExecError::Uncertain("deadline_exceeded".to_owned()))?;
        if matches!(
            &outcome,
            Ok(SandboxOutcome::Completed(_)
                | SandboxOutcome::Failed { .. }
                | SandboxOutcome::Cancelled)
        ) {
            journal
                .resolve(scope, activation_key, &digest, profile.client.audience())
                .await
                .map_err(|err| SkillScriptExecError::Unavailable(err.to_string()))?;
        }
        match outcome {
            Ok(SandboxOutcome::Completed(receipt_bytes)) => {
                return handle_completed_skill_outcome(
                    control,
                    authority,
                    profile,
                    activation_key,
                    job,
                    &receipt_bytes,
                    deadline,
                )
                .await;
            }
            Ok(SandboxOutcome::Failed { code, detail }) => {
                return Err(SkillScriptExecError::Failed { code, detail });
            }
            Ok(SandboxOutcome::Cancelled) => return Err(SkillScriptExecError::Cancelled),
            Ok(SandboxOutcome::Uncertain { code }) => {
                return Err(SkillScriptExecError::Uncertain(code));
            }
            Ok(SandboxOutcome::Pending)
            | Err(
                SandboxCallError::Authorization(
                    crate::transport::control_grpc::ControlGrpcError::Unavailable(_),
                )
                | SandboxCallError::Submission {
                    code:
                        tonic::Code::Unavailable
                        | tonic::Code::DeadlineExceeded
                        | tonic::Code::Aborted
                        | tonic::Code::ResourceExhausted,
                    ..
                },
            ) => {}
            Err(err) => return Err(SkillScriptExecError::Rejected(err.to_string())),
        }
        if tokio::time::Instant::now() >= deadline {
            return Err(SkillScriptExecError::Uncertain(
                "observation_timeout".to_owned(),
            ));
        }
        tokio::time::sleep_until(
            (tokio::time::Instant::now() + code_timing::CODE_RECONCILE_INTERVAL).min(deadline),
        )
        .await;
    }
}

async fn hydrate_pending_skill_inputs(
    control: &AgentControlClient<TonicControlRpc>,
    authority: &ClaimBoundSandboxAuthority,
    profile: &CodeRuntimeProfile,
    activation_key: &[u8; 32],
    job: &PreparedJob,
    invocation: &crate::agents::skills_runtime::SkillScriptInvocation,
    deadline: tokio::time::Instant,
) -> Result<bool, crate::agents::skills_runtime::SkillScriptExecError> {
    use crate::agents::skills_runtime::SkillScriptExecError;
    let hydrate = async {
        for file in &invocation.skill_files {
            control
                .hydrate_skill_script_file(
                    &profile.client,
                    authority,
                    activation_key,
                    job,
                    "skill",
                    &file.path,
                    &file.sha256,
                    &file.bytes,
                )
                .await?;
        }
        for file in &invocation.input_files {
            control
                .hydrate_skill_script_file(
                    &profile.client,
                    authority,
                    activation_key,
                    job,
                    "input",
                    &file.meta.path,
                    &file.meta.sha256,
                    &file.bytes,
                )
                .await?;
        }
        Ok::<(), SandboxCallError>(())
    };
    match tokio::time::timeout_at(deadline, hydrate).await {
        Ok(Ok(())) => Ok(true),
        Ok(Err(
            SandboxCallError::Authorization(
                crate::transport::control_grpc::ControlGrpcError::Unavailable(_),
            )
            | SandboxCallError::Submission {
                code:
                    tonic::Code::Unavailable
                    | tonic::Code::DeadlineExceeded
                    | tonic::Code::Aborted
                    | tonic::Code::ResourceExhausted,
                ..
            },
        )) => {
            if tokio::time::Instant::now() >= deadline {
                return Err(SkillScriptExecError::Uncertain(
                    "hydration_timeout".to_owned(),
                ));
            }
            tokio::time::sleep_until(
                (tokio::time::Instant::now() + code_timing::CODE_RECONCILE_INTERVAL).min(deadline),
            )
            .await;
            Ok(false)
        }
        Ok(Err(err)) => Err(SkillScriptExecError::Rejected(err.to_string())),
        Err(_) => Err(SkillScriptExecError::Uncertain(
            "hydration_timeout".to_owned(),
        )),
    }
}

async fn handle_completed_skill_outcome(
    control: &AgentControlClient<TonicControlRpc>,
    authority: &ClaimBoundSandboxAuthority,
    profile: &CodeRuntimeProfile,
    activation_key: &[u8; 32],
    job: &PreparedJob,
    receipt_bytes: &[u8],
    deadline: tokio::time::Instant,
) -> Result<
    crate::agents::skills_runtime::SkillScriptExecutorOutcome,
    crate::agents::skills_runtime::SkillScriptExecError,
> {
    use crate::agents::skills_runtime::{
        RawOutputFile, SkillScriptExecError, SkillScriptExecutorOutcome,
    };
    if let Some(skill_receipt) =
        crate::sandbox::skill_script::parse_skill_receipt_value(receipt_bytes)
            .map_err(|_| SkillScriptExecError::Uncertain("invalid_skill_receipt".to_owned()))?
    {
        let mut raw_output_files = Vec::new();
        if skill_receipt.status == "completed" && !skill_receipt.artifacts.is_empty() {
            let harvested = tokio::time::timeout_at(
                deadline,
                control.fetch_skill_script_outputs(
                    &profile.client,
                    authority,
                    activation_key,
                    job,
                    &skill_receipt.output_manifest_sha256,
                ),
            )
            .await
            .map_err(|_| SkillScriptExecError::Uncertain("output_fetch_timeout".to_owned()))?
            .map_err(|err| SkillScriptExecError::Uncertain(err.to_string()))?;
            for (rel_path, bytes) in harvested {
                raw_output_files.push(RawOutputFile { rel_path, bytes });
            }
        }
        return Ok(SkillScriptExecutorOutcome {
            status: skill_receipt.status,
            exit_code: skill_receipt.exit_code,
            duration_ms: skill_receipt.duration_ms,
            stdout: skill_receipt.stdout_summary,
            stderr: skill_receipt.stderr_summary,
            raw_output_files,
            reconciled_from_receipt: false,
        });
    }

    let parsed: serde_json::Value = serde_json::from_slice(receipt_bytes)
        .map_err(|_| SkillScriptExecError::Uncertain("invalid_receipt_json".to_owned()))?;
    let stdout = parsed["stdout"].as_str().unwrap_or_default().to_owned();
    let stderr = parsed["stderr"].as_str().unwrap_or_default().to_owned();
    let exit_code = i32::try_from(parsed["exit_code"].as_i64().unwrap_or(0)).unwrap_or(0);
    let duration_ms = parsed["duration_ms"].as_u64().unwrap_or(0);
    let mut raw_output_files = Vec::new();
    if let Some(files) = parsed
        .get("output_files")
        .and_then(serde_json::Value::as_array)
    {
        for item in files {
            let Some(rel_path) = item.get("path").and_then(serde_json::Value::as_str) else {
                continue;
            };
            let Some(b64) = item
                .get("content_base64")
                .and_then(serde_json::Value::as_str)
            else {
                continue;
            };
            if let Ok(bytes) =
                base64::Engine::decode(&base64::engine::general_purpose::STANDARD, b64)
            {
                raw_output_files.push(RawOutputFile {
                    rel_path: rel_path.to_owned(),
                    bytes,
                });
            }
        }
    }
    Ok(SkillScriptExecutorOutcome {
        status: "completed".to_owned(),
        exit_code,
        duration_ms,
        stdout,
        stderr,
        raw_output_files,
        reconciled_from_receipt: parsed
            .get("reconciled")
            .and_then(serde_json::Value::as_bool)
            .unwrap_or(false),
    })
}

impl RemoteCodeRuntime {
    /// Keep the failed program's output for this run's terminal (#2227): in the
    /// per-run slot, and durably (#2234) so a worker restart before the
    /// terminal keeps it. Blank or absent output leaves what was kept alone.
    /// The durable write is a courtesy: a database error is not the node's.
    pub(super) async fn keep_failure_detail(&self, detail: Option<&str>) {
        let (execution_id, generation) = self.authority.trace_identity();
        crate::protocol::terminal_detail::note(execution_id, generation, detail);
        let Some(bounded) = detail.and_then(crate::protocol::terminal_detail::bounded) else {
            return;
        };
        let Ok(scope) = self.authority.dispatch_scope() else {
            return;
        };
        // Bounded: a slow database must not hold the node's failure.
        match tokio::time::timeout(
            std::time::Duration::from_secs(5),
            self.journal.record_failure_detail(&scope, &bounded),
        )
        .await
        {
            Ok(Ok(())) => {}
            Ok(Err(error)) => tracing::warn!(
                event = "code_failure_detail_not_kept",
                error = %error,
            ),
            Err(_) => tracing::warn!(event = "code_failure_detail_not_kept", error = "timeout"),
        }
    }

    /// Hydrate the prepared dependencies for the raw `execute` path. A failure
    /// happens before any submission, so the runtime this attempt hydrated is
    /// released with the claim-bound stop instead of waiting out the
    /// supervisor's retention sweep.
    async fn hydrate_or_release(
        &self,
        profile: &CodeRuntimeProfile,
        activation: &[u8; 32],
        digest: &[u8; 32],
        job: &crate::sandbox::request::PreparedJob,
        bundle: &crate::sandbox::dependency_bundle::DependencyBundle,
    ) -> Result<(), GraphError> {
        let hydrated = self
            .hydrate_python_dependencies(profile, activation, job, bundle, None)
            .await
            .map_err(super::code_runtime::CodePreparationFailure::graph_error);
        if hydrated.is_err() {
            self.release_hydrated_job(profile, activation, digest).await;
        }
        hydrated
    }

    /// W3-1: admit a fresh attempt (nothing of it started) on `profile`'s
    /// target. The slot is held until the attempt's terminal receipt or typed
    /// failure; a refusal holds nothing and is logged as one WARN fault line.
    pub(super) async fn admit_fresh(
        &self,
        profile: &CodeRuntimeProfile,
        timeout_ms: Option<u64>,
        node_id: Option<&str>,
    ) -> Result<CodeSlot, CodeDeadlineRefusal> {
        let effective = effective_timeout_seconds(profile.timeout_seconds, timeout_ms);
        let required = required_window(
            1,
            1,
            profile.slots.capacity(),
            Duration::from_secs(u64::from(effective)),
        );
        let admitted = profile
            .slots
            .admit_fresh(self.execution_deadline, required)
            .await;
        match &admitted {
            Ok(slot) => self.note_slot_wait(slot, profile),
            Err(refusal) => self.log_deadline_refusal(refusal, profile, node_id),
        }
        admitted
    }

    /// A slot for an attempt that may already have started (C2): no deadline
    /// admission, bounded by the run's deadline.
    pub(super) async fn admit_started(
        &self,
        profile: &CodeRuntimeProfile,
    ) -> Result<CodeSlot, StartedSlotRefusal> {
        let admitted = profile.slots.admit_started(self.execution_deadline).await;
        match &admitted {
            Ok(slot) => self.note_slot_wait(slot, profile),
            Err(StartedSlotRefusal::NestedSlot) => self.log_nested_slot(profile),
            Err(StartedSlotRefusal::Expired(_)) => {}
        }
        admitted
    }

    /// N3 (W3-2): a fresh attempt is re-admitted after its preparation and
    /// hydration, before its first submission. Never applied to an attempt
    /// that may already have started (C2): the caller checks that first.
    pub(super) fn recheck_after_preparation(
        &self,
        profile: &CodeRuntimeProfile,
        timeout_ms: Option<u64>,
        node_id: Option<&str>,
    ) -> Result<(), CodeDeadlineRefusal> {
        let effective = effective_timeout_seconds(profile.timeout_seconds, timeout_ms);
        let required = required_window(
            1,
            1,
            profile.slots.capacity(),
            Duration::from_secs(u64::from(effective)),
        );
        let checked = elitea_agent_runtime::graph::fanout::admission::recheck_after_preparation(
            self.execution_deadline,
            required,
            tokio::time::Instant::now(),
        );
        if let Err(refusal) = &checked {
            self.log_deadline_refusal(refusal, profile, node_id);
        }
        checked
    }

    /// Q2 and Q3 (W3-2): the Code time of one fan-out child, the sum of the
    /// timeouts of its Code nodes (each node once), and the smallest
    /// `code_slots` among the Supervisor targets they use. `None` when no
    /// node has a profile here: each such attempt then fails typed itself.
    pub(super) fn child_code_window(
        &self,
        nodes: &[(CodeLanguage, bool)],
    ) -> Option<(Duration, u32)> {
        let mut time = Duration::ZERO;
        let mut slots: Option<u32> = None;
        for (language, platform_client) in nodes {
            let Some(profile) = self.profiles.iter().find(|profile| {
                profile.language == *language
                    && profile.platform_client.is_some() == *platform_client
            }) else {
                continue;
            };
            time = time.saturating_add(Duration::from_secs(u64::from(profile.timeout_seconds)));
            slots = Some(slots.map_or(profile.slots.capacity(), |slots| {
                slots.min(profile.slots.capacity())
            }));
        }
        slots.map(|slots| (time, slots))
    }

    /// R1: one ERROR line, operator only, when an attempt holding a Code slot
    /// asked for a second one. Nothing user-supplied.
    fn log_nested_slot(&self, profile: &CodeRuntimeProfile) {
        let (support_ref, _) = self.authority.trace_identity();
        elitea_faults::fault!(
            tracing::Level::ERROR,
            code = elitea_faults::codes::PIPELINE_CODE_NESTED_SLOT,
            event = "code_nested_slot",
            slots_capacity = profile.slots.capacity(),
            supervisor_target = &*profile.slot_target,
            support_ref = support_ref
        );
    }

    /// One INFO line when a slot wait passed [`SLOT_WAIT_NOTICE_AFTER`]: the
    /// Worker was full, an operator signal. An uncontended acquire logs
    /// nothing. Nothing user-supplied.
    fn note_slot_wait(&self, slot: &CodeSlot, profile: &CodeRuntimeProfile) {
        if slot.waited() <= SLOT_WAIT_NOTICE_AFTER {
            return;
        }
        let (execution_id, _) = self.authority.trace_identity();
        elitea_faults::fault!(
            tracing::Level::INFO,
            code = elitea_faults::codes::PIPELINE_CODE_SLOT_WAITED,
            event = "code_slot_waited",
            slot_wait_ms = u64::try_from(slot.waited().as_millis()).unwrap_or(u64::MAX),
            slots_capacity = profile.slots.capacity(),
            supervisor_target = &*profile.slot_target,
            execution_id = execution_id
        );
    }

    fn log_deadline_refusal(
        &self,
        refusal: &CodeDeadlineRefusal,
        profile: &CodeRuntimeProfile,
        node_id: Option<&str>,
    ) {
        let millis = |duration: Duration| u64::try_from(duration.as_millis()).unwrap_or(u64::MAX);
        let (support_ref, _) = self.authority.trace_identity();
        let code = elitea_faults::codes::PIPELINE_CODE_DEADLINE_INSUFFICIENT;
        match refusal.cause {
            CodeRefusalCause::NestedSlot => self.log_nested_slot(profile),
            CodeRefusalCause::Preparation => elitea_faults::fault!(
                tracing::Level::WARN,
                code = code,
                event = "code_deadline_insufficient",
                node_id = node_id.unwrap_or_default(),
                required_ms = millis(refusal.required),
                remaining_ms = millis(refusal.remaining),
                slots = profile.slots.capacity(),
                support_ref = support_ref,
                cause = "preparation"
            ),
            CodeRefusalCause::Clock => elitea_faults::fault!(
                tracing::Level::WARN,
                code = code,
                event = "code_deadline_insufficient",
                node_id = node_id.unwrap_or_default(),
                required_ms = millis(refusal.required),
                remaining_ms = millis(refusal.remaining),
                slots = profile.slots.capacity(),
                support_ref = support_ref
            ),
            CodeRefusalCause::SlotWait => elitea_faults::fault!(
                tracing::Level::WARN,
                code = code,
                event = "code_deadline_insufficient",
                node_id = node_id.unwrap_or_default(),
                required_ms = millis(refusal.required),
                remaining_ms = millis(refusal.remaining),
                slots = profile.slots.capacity(),
                support_ref = support_ref,
                cause = "slot_wait",
                slot_wait_ms = millis(refusal.slot_wait)
            ),
        }
    }

    fn selected_compiled_profile<'a>(
        &'a self,
        profile: &'a CodeRuntimeProfile,
    ) -> Option<&'a Arc<crate::sandbox::compiled_snapshot::SnapshotProfile>> {
        if profile.platform_client.is_some() {
            profile.compiled_profile.as_ref()
        } else {
            self.compiled_profile.as_ref()
        }
    }
}

impl RemoteCodeRuntime {
    /// The raw invocation. `report`, when given, receives the typed cause of
    /// a failure the caller (a tool) wants as a value.
    #[allow(clippy::too_many_lines)] // Keep ordered authority checks and durable phase fences visible together.
    async fn execute_reporting(
        &self,
        invocation: CodeInvocation<'_>,
        report: Option<&std::sync::Mutex<Option<super::code_runtime::ToolCodeError>>>,
    ) -> Result<Vec<u8>, GraphError> {
        let note = |cause: super::code_runtime::ToolCodeError| {
            if let Some(slot) = report
                && let Ok(mut slot) = slot.lock()
            {
                *slot = Some(cause);
            }
        };
        validate_invocation(&invocation)?;
        if invocation.original.is_some()
            || self.saved_child_scope.is_some()
            || invocation.debug.is_some()
            || invocation.workspace.is_some()
            || invocation.platform_client
        {
            return Err(failed(
                "Code original-visit authority is unavailable on the raw invocation path.",
            ));
        }
        let mut matching = self.profiles.iter().filter(|profile| {
            profile.language == invocation.language && profile.platform_client.is_none()
        });
        let profile = matching.next().ok_or_else(|| {
            note(super::code_runtime::ToolCodeError::Unavailable);
            failed("No sandbox runtime is configured for this Code language.")
        })?;
        if matching.next().is_some() {
            return Err(failed(
                "Multiple sandbox runtimes are configured for this Code language.",
            ));
        }
        // W3-1: one slot for the whole attempt, taken before its first effect
        // (preparation, journal registration, submission); refused typed
        // when the run's time left cannot hold the timeout plus the margin.
        let _slot = self
            .admit_fresh(profile, invocation.timeout_ms, None)
            .await
            .map_err(|refusal| {
                if refusal.cause == CodeRefusalCause::NestedSlot {
                    // R1: an internal fault, never a deadline the user can fix.
                    note(super::code_runtime::ToolCodeError::Refused);
                    return failed(NESTED_SLOT_MESSAGE);
                }
                note(super::code_runtime::ToolCodeError::DeadlineInsufficient);
                deadline_insufficient()
            })?;
        let trace = invocation
            .trace
            .as_ref()
            .map(|trace| trace.bind(self.authority.trace_identity()))
            .transpose()?;
        let (job, bundle) = observe(
            trace.as_ref(),
            CodePhase::Preparation,
            self.prepare_execution_job(&invocation, profile),
        )
        .await?;
        let selected = Box::pin(self.select_compiled_snapshot_typed(
            &invocation,
            profile,
            &job,
            bundle.as_ref(),
            None,
        ))
        .await
        .map_err(|failure| {
            // The compiler failed the program (#2228): its diagnostic is
            // the cause the caller reads, as for an execution failure.
            if let Some((code, detail)) = failure.compile_failure() {
                note(super::code_runtime::ToolCodeError::Sandbox {
                    code: code.to_owned(),
                    detail: detail.map(str::to_owned),
                });
            }
            failure.into_graph_error()
        })?;
        let scope = self
            .authority
            .dispatch_scope()
            .map_err(|error| failed(&error.to_string()))?;
        let digest = if let Some(selected) = &selected {
            selected
                .control
                .intent_digest(crate::sandbox::compiled_snapshot::Purpose::Execute)
                .map_err(|_| failed("Compiled snapshot intent is invalid."))?
        } else {
            job.fingerprint()
                .map_err(|_| failed("Sandbox request identity is invalid."))?
        };
        self.journal
            .register(
                &scope,
                &invocation.activation,
                &digest,
                profile.client.audience(),
            )
            .await
            .map_err(|error| failed(&error.to_string()))?;
        if let Some(selected) = &selected {
            self.journal
                .record_descriptor(
                    &scope,
                    &invocation.activation,
                    &digest,
                    profile.client.audience(),
                    &selected.descriptor_bytes,
                )
                .await
                .map_err(|error| failed(&error.to_string()))?;
        }
        if selected.is_none()
            && let Some(bundle) = &bundle
        {
            observe(
                trace.as_ref(),
                CodePhase::Hydration,
                self.hydrate_or_release(profile, &invocation.activation, &digest, &job, bundle),
            )
            .await?;
        }
        // Hydration remains inert and has its own fixed observation budget.
        // Execution observation starts only after readiness. The recovery
        // allowance does not change the supervisor's execution deadline.
        // Boxed (clippy::large_futures): the execution loop holds the whole
        // sandbox submission future.
        Box::pin(observe(trace.as_ref(), CodePhase::Execution, async {
        let deadline = observation_deadline(effective_timeout_seconds(
            profile.timeout_seconds,
            invocation.timeout_ms,
        ));
        let mut busy = SupervisorBusyNotice::default();
        loop {
            let attempt = async {
                if let Some(selected) = &selected {
                    self.control
                        .submit_compiled_snapshot(
                            &profile.client,
                            &self.authority,
                            &invocation.activation,
                            &job,
                            selected,
                            bundle.as_ref(),
                        )
                        .await
                } else {
                    self.submit_prepared_job(profile, &invocation.activation, &job, bundle.as_ref())
                        .await
                }
            };
            let outcome = tokio::time::timeout_at(deadline, attempt)
                .await
                .map_err(|_| {
                    note(super::code_runtime::ToolCodeError::Uncertain);
                    uncertain()
                })?;
            if matches!(
                &outcome,
                Ok(SandboxOutcome::Completed(_)
                    | SandboxOutcome::Failed { .. }
                    | SandboxOutcome::Cancelled)
            ) {
                self.journal
                    .resolve(
                        &scope,
                        &invocation.activation,
                        &digest,
                        profile.client.audience(),
                    )
                    .await
                    .map_err(|error| failed(&error.to_string()))?;
            }
            match outcome {
                Ok(SandboxOutcome::Completed(receipt)) => return Ok(receipt),
                Ok(SandboxOutcome::Failed { code, detail }) => {
                    // The tool path reads the program's stderr from `detail`
                    // (#2223), and a pipeline Code node's run ends with it
                    // (#2227, `execute_node`).
                    note(super::code_runtime::ToolCodeError::Sandbox {
                        code: code.clone(),
                        detail,
                    });
                    return Err(failed(&format!(
                        "Sandbox execution failed ({code}); dependent pipeline nodes were not run."
                    )));
                }
                Ok(SandboxOutcome::Cancelled) => {
                    note(super::code_runtime::ToolCodeError::Cancelled);
                    return Err(failed(
                        "Sandbox execution was cancelled; dependent pipeline nodes were not run.",
                    ));
                }
                Ok(SandboxOutcome::Uncertain { .. }) => {
                    note(super::code_runtime::ToolCodeError::Uncertain);
                    return Err(uncertain());
                }
                Err(SandboxCallError::Submission {
                    code: code @ tonic::Code::ResourceExhausted,
                    ..
                }) => busy.note(code, self, profile),
                Ok(SandboxOutcome::Pending)
                | Err(
                    SandboxCallError::Authorization(
                        crate::transport::control_grpc::ControlGrpcError::Unavailable(_),
                    )
                    | SandboxCallError::Submission { code:
                            tonic::Code::Unavailable
                            | tonic::Code::DeadlineExceeded
                            | tonic::Code::Aborted, .. },
                ) => {}
                Err(error) => {
                    note(match &error {
                        SandboxCallError::Invalid
                        | SandboxCallError::Rejected
                        | SandboxCallError::Authorization(_) => {
                            super::code_runtime::ToolCodeError::Refused
                        }
                        SandboxCallError::InvalidReceipt => {
                            super::code_runtime::ToolCodeError::Uncertain
                        }
                        SandboxCallError::Submission { .. } => {
                            super::code_runtime::ToolCodeError::Submission
                        }
                    });
                    return Err(failed(&error.to_string()));
                }
            }
            if tokio::time::Instant::now() >= deadline {
                note(super::code_runtime::ToolCodeError::Uncertain);
                return Err(uncertain());
            }
            // Every retry uses a fresh Main grant and the identical prepared
            // request/activation. No replacement sandbox identity is generated.
            tokio::time::sleep_until(
                (tokio::time::Instant::now() + code_timing::CODE_RECONCILE_INTERVAL).min(deadline),
            )
            .await;
        }
        })).await
    }
}

#[async_trait]
impl CodeSandboxRuntime for RemoteCodeRuntime {
    fn served_languages(&self) -> Vec<CodeLanguage> {
        // The same filter `execute_reporting` applies to a tool's invocation:
        // one profile per language, none with a platform client.
        let mut languages = Vec::new();
        for profile in self.profiles.iter() {
            if profile.platform_client.is_none() && !languages.contains(&profile.language) {
                languages.push(profile.language);
            }
        }
        languages
    }

    /// W3-2 (D3): `items` children with Code need
    /// `ceil(items / min(concurrency, slots)) × item time + margin` before the
    /// run's deadline. The item time is the longest child's Code time (Q2)
    /// and `slots` the smallest among every target used (Q3). A refusal is
    /// one WARN fault line; nothing user-supplied.
    fn admit_fanout(
        &self,
        request: &super::code_runtime::FanoutCodeAdmission<'_>,
    ) -> Result<
        Option<elitea_agent_runtime::graph::fanout::run_budget::CodeFanoutDemandGuard>,
        elitea_agent_runtime::graph::fanout::admission::FanoutDeadlineInsufficient,
    > {
        let mut items = 0_u32;
        let mut item_time = Duration::ZERO;
        let mut slots = u32::MAX;
        for child in &request.children {
            if let Some((time, child_slots)) = self.child_code_window(child) {
                items = items.saturating_add(1);
                item_time = item_time.max(time);
                slots = slots.min(child_slots);
            }
        }
        if items == 0 {
            return Ok(None);
        }
        let now = tokio::time::Instant::now();
        let admitted = match request.run_budget {
            Some(budget) => budget.try_reserve_code_fanout(
                items,
                request.concurrency,
                slots,
                item_time,
                self.execution_deadline,
                now,
            ),
            None => elitea_agent_runtime::graph::fanout::admission::admit_fanout_window(
                items,
                request.concurrency,
                slots,
                item_time,
                self.execution_deadline,
                now,
            )
            .map(|()| None),
        };
        if let Err(refusal) = &admitted {
            let millis =
                |duration: Duration| u64::try_from(duration.as_millis()).unwrap_or(u64::MAX);
            let (support_ref, _) = self.authority.trace_identity();
            elitea_faults::fault!(
                tracing::Level::WARN,
                code = elitea_faults::codes::GRAPH_FANOUT_DEADLINE_INSUFFICIENT,
                event = "fanout_deadline_insufficient",
                node_id = request.node_id,
                items = items,
                concurrency = request.concurrency,
                slots = slots,
                required_ms = millis(refusal.required),
                remaining_ms = millis(refusal.remaining),
                support_ref = support_ref
            );
        }
        admitted
    }

    fn retry_deadline_budget(
        &self,
        language: CodeLanguage,
        platform_client: bool,
        timeout_ms: Option<u64>,
    ) -> Option<(u64, u64)> {
        let mut matching = self.profiles.iter().filter(|profile| {
            profile.language == language && profile.platform_client.is_some() == platform_client
        });
        let profile = matching.next()?;
        if matching.next().is_some() {
            return None;
        }
        let timeout_secs = effective_timeout_seconds(profile.timeout_seconds, timeout_ms);
        let required = required_window(
            1,
            1,
            profile.slots.capacity(),
            Duration::from_secs(u64::from(timeout_secs)),
        );
        let remaining = self
            .execution_deadline
            .saturating_duration_since(tokio::time::Instant::now());
        let millis = |d: Duration| u64::try_from(d.as_millis()).unwrap_or(u64::MAX);
        Some((millis(remaining), millis(required)))
    }

    fn bind_saved_child_scope(
        &self,
        provider: Arc<
            dyn crate::agents::pipeline::saved_child_scope_provider::SavedChildScopeProvider,
        >,
    ) -> Result<Arc<dyn CodeSandboxRuntime>, GraphError> {
        Ok(Arc::new(Self {
            saved_child_scope: Some(provider),
            intent_content: self.intent_content.clone(),
            control: self.control.clone(),
            authority: self.authority.clone(),
            profiles: self.profiles.clone(),
            journal: self.journal.clone(),
            compiled_profile: self.compiled_profile.clone(),
            debug_sink: self.debug_sink.clone(),
            execution_deadline: self.execution_deadline,
        }))
    }
    #[allow(
        clippy::large_futures,
        reason = "Keep the bounded owner future lexical without adding allocations."
    )]
    async fn execute_attempt(
        &self,
        invocation: CodeInvocation<'_>,
        authority: &super::node_recovery_runtime::NodeAttemptAuthority,
    ) -> Result<Vec<u8>, super::code_runtime::CodeAttemptFailure> {
        // R1: the marker wraps this one attempt only (C3).
        code_attempt_scope(self.execute_recovery_attempt(invocation, authority)).await
    }

    async fn execute_tool(
        &self,
        invocation: CodeInvocation<'_>,
    ) -> Result<Vec<u8>, super::code_runtime::ToolCodeError> {
        let report = std::sync::Mutex::new(None);
        match Box::pin(code_attempt_scope(
            self.execute_reporting(invocation, Some(&report)),
        ))
        .await
        {
            Ok(receipt) => Ok(receipt),
            Err(error) => Err(report
                .lock()
                .ok()
                .and_then(|mut slot| slot.take())
                .unwrap_or_else(|| super::code_runtime::ToolCodeError::Untyped(error.to_string()))),
        }
    }

    async fn execute(&self, invocation: CodeInvocation<'_>) -> Result<Vec<u8>, GraphError> {
        Box::pin(code_attempt_scope(self.execute_reporting(invocation, None))).await
    }

    async fn record_terminal_failure_detail(&self, code: &'static str, detail: Option<&str>) {
        // #4666: one line for the author, after the refusal's own sentence. It
        // is no program output, so it stays out of that slot.
        if code == elitea_faults::codes::PIPELINE_CODE_IMPORT_REFUSED.as_str()
            || code == elitea_faults::codes::PIPELINE_CODE_PACKAGE_REFUSED.as_str()
        {
            if let Some(line) = detail {
                let (execution_id, _) = self.authority.trace_identity();
                crate::protocol::pipeline_detail::note(execution_id, line);
            }
            return;
        }
        self.keep_failure_detail(detail).await;
    }

    async fn execute_node(
        &self,
        invocation: CodeInvocation<'_>,
    ) -> Result<Vec<u8>, (GraphError, Option<&'static str>)> {
        let report = std::sync::Mutex::new(None);
        let outcome = Box::pin(code_attempt_scope(
            self.execute_reporting(invocation, Some(&report)),
        ))
        .await;
        let error = match outcome {
            Ok(bytes) => return Ok(bytes),
            Err(error) => error,
        };
        let cause = report.lock().ok().and_then(|mut slot| slot.take());
        // ADR-0058 E3.8, E3.9: a memory, time or policy kill of the node's
        // job is a signal on the run's sink, by the supervisor's code alone.
        if let Some(super::code_runtime::ToolCodeError::Sandbox { code, .. }) = &cause {
            elitea_agent_runtime::security_signals::emit_sandbox_failure(
                code,
                elitea_agent_runtime::security_signals::SandboxPurpose::CodeNode,
            );
        }
        // #2227: the failed program's output ends the run after the
        // registered sentence (`protocol::terminal_detail`).
        self.keep_failure_detail(match &cause {
            Some(super::code_runtime::ToolCodeError::Sandbox { detail, .. }) => detail.as_deref(),
            _ => None,
        })
        .await;
        let refused = matches!(
            cause,
            Some(super::code_runtime::ToolCodeError::DeadlineInsufficient)
        );
        Err((
            error,
            refused.then_some(crate::protocol::output::CODE_DEADLINE_INSUFFICIENT_UPSTREAM_CODE),
        ))
    }
}

fn validate_invocation(invocation: &CodeInvocation<'_>) -> Result<(), GraphError> {
    if invocation.dependencies_toml.is_some() && invocation.language != CodeLanguage::Rust {
        return Err(failed("Cargo dependencies require the Rust Code language."));
    }
    // The authorized saved pipeline declares this resolver. Its selected state
    // remains untrusted. Main signs the actual prepared source/input fingerprint
    // and activation for every submission; provenance never supplies a grant.
    // This contract applies only to graph Code nodes, not chat Code tools.
    match invocation.provenance {
        CodeProvenance::SavedLiteral
        | CodeProvenance::StateVariable
        | CodeProvenance::StateTemplate => Ok(()),
    }
}

fn failed(message: &str) -> GraphError {
    GraphError::Other(format!("graph.code.execution_failed: {message}"))
}
/// The raw path's refusal: the registered user sentence, nothing else.
fn deadline_insufficient() -> GraphError {
    failed(crate::protocol::output::CODE_DEADLINE_INSUFFICIENT_MESSAGE)
}

/// R1: an attempt that already holds a Code slot asked for another.
const NESTED_SLOT_MESSAGE: &str = "A Code attempt cannot take a second Code slot.";

/// A slot wait longer than this gets one INFO line.
const SLOT_WAIT_NOTICE_AFTER: Duration = Duration::from_secs(1);

/// Supervisor Busy (`RESOURCE_EXHAUSTED`) on a Code submission: one INFO
/// line per attempt, however many retries follow, so "no Busy" is provable
/// from the log. The attempt keeps its slot and its existing backoff.
#[derive(Default)]
pub(super) struct SupervisorBusyNotice {
    logged: bool,
}

impl SupervisorBusyNotice {
    pub(super) fn note(
        &mut self,
        code: tonic::Code,
        runtime: &RemoteCodeRuntime,
        profile: &CodeRuntimeProfile,
    ) {
        if code != tonic::Code::ResourceExhausted || self.logged {
            return;
        }
        self.logged = true;
        let (execution_id, _) = runtime.authority.trace_identity();
        elitea_faults::fault!(
            tracing::Level::INFO,
            code = elitea_faults::codes::PIPELINE_CODE_SUPERVISOR_BUSY,
            event = "code_supervisor_busy",
            slots_capacity = profile.slots.capacity(),
            supervisor_target = &*profile.slot_target,
            execution_id = execution_id
        );
    }
}

fn uncertain() -> GraphError {
    failed(
        "Sandbox completion could not be confirmed. The job was not restarted; reconcile its durable status before retrying the pipeline.",
    )
}

fn observation_deadline(timeout_seconds: u32) -> tokio::time::Instant {
    tokio::time::Instant::now()
        + Duration::from_secs(u64::from(timeout_seconds))
        + code_timing::OBSERVATION_MARGIN
}

#[async_trait]
impl crate::sandbox::dispatch::SandboxStopDelivery for CodeRuntimeFactory {
    async fn stop(
        &self,
        authority: &crate::protocol::control::SandboxStopAuthority,
    ) -> Result<bool, crate::sandbox::dispatch::DispatchError> {
        use crate::protocol::elitea::runtime::v1::SandboxJobStatusV1;
        use crate::sandbox::dispatch::DispatchError;
        let scope = authority.scope()?;
        for pending in self.journal.pending(&scope).await? {
            let client = self
                .profiles
                .iter()
                .find_map(|profile| {
                    if profile.client.audience() == pending.audience {
                        Some(&profile.client)
                    } else {
                        profile
                            .preparation_client
                            .as_ref()
                            .filter(|client| client.audience() == pending.audience)
                    }
                })
                .ok_or(DispatchError::TargetUnavailable)?;
            let status = self
                .control
                .stop_sandbox_job(client, authority, &pending.activation, &pending.digest)
                .await?;
            match status {
                SandboxJobStatusV1::Completed
                | SandboxJobStatusV1::Failed
                | SandboxJobStatusV1::Cancelled => {
                    self.journal
                        .resolve(
                            &scope,
                            &pending.activation,
                            &pending.digest,
                            &pending.audience,
                        )
                        .await?;
                }
                _ => return Ok(false),
            }
        }
        Ok(self.journal.pending(&scope).await?.is_empty())
    }
}

/// Effective Code execution timeout in seconds (5b-1 PR B):
/// `min(profile.timeout_seconds, ceil(timeout_ms / 1000))`. Never exceeds the
/// sandbox profile ceiling and never drops below 1 second.
pub(super) fn effective_timeout_seconds(
    profile_timeout_seconds: u32,
    timeout_ms: Option<u64>,
) -> u32 {
    match timeout_ms {
        Some(ms) => profile_timeout_seconds
            .min(u32::try_from(ms.div_ceil(1_000)).unwrap_or(u32::MAX).max(1)),
        None => profile_timeout_seconds,
    }
}

fn prepare_job(
    invocation: &CodeInvocation<'_>,
    profile: &CodeRuntimeProfile,
) -> Result<PreparedJob, GraphError> {
    let language = match invocation.language {
        CodeLanguage::Python => Language::Python,
        CodeLanguage::JavaScript => Language::JavaScript,
        CodeLanguage::TypeScript => Language::TypeScript,
        CodeLanguage::Rust => Language::Rust,
    };
    let effective_timeout =
        effective_timeout_seconds(profile.timeout_seconds, invocation.timeout_ms);
    PreparedJob::new(
        language,
        invocation.source.to_owned(),
        serde_json::from_slice(&invocation.input_json)
            .map_err(|_| failed("Code input is invalid."))?,
        profile.image_digest.clone(),
        profile.policy_revision.clone(),
        effective_timeout,
    )
    .map_err(|_| {
        failed("Code input or sandbox runtime configuration exceeds its supported limits.")
    })
}

#[cfg(test)]
pub(super) fn original_prepared_job_fixture(
    invocation: &CodeInvocation<'_>,
) -> Result<PreparedJob, GraphError> {
    let profile = CodeRuntimeProfile {
        platform_client: None,
        language: invocation.language,
        image_digest: format!("sha256:{}", "a".repeat(64)),
        policy_revision: "fixture-v1".into(),
        timeout_seconds: 30,
        client: SandboxClient::from_channel(
            tonic::transport::Endpoint::from_static("http://127.0.0.1:1").connect_lazy(),
            "dns:supervisor.fixture".into(),
            Duration::from_secs(30),
        )
        .map_err(|_| failed("Code fixture supervisor profile is invalid."))?,
        preparation: None,
        preparation_client: None,
        compiled_profile: None,
        slots: CodeSlots::new(1),
        slot_target: "supervisor.fixture:443".into(),
    };
    prepare_job(invocation, &profile)
}

#[cfg(test)]
#[path = "code_remote_authority_tests.rs"]
mod authority_tests;

#[cfg(test)]
#[path = "code_slots_tests.rs"]
mod slots_tests;

#[cfg(all(test, feature = "sandbox-supervisor"))]
impl CodeRuntimeFactory {
    /// The Code slots of `target`'s normalised Supervisor (W3-1 tests).
    pub(in crate::agents) fn code_slots_for_tests(&self, target: &str) -> Option<CodeSlots> {
        self.code_slots
            .get(&crate::config::code_slot_target(target).ok()?)
            .cloned()
    }

    /// Drive the raw-path hydration step with a bundle and no preparation
    /// profile, so hydration fails before any submission (review L6).
    pub(in crate::agents) async fn raw_hydration_failure_fixture(
        &self,
        authority: Arc<ClaimBoundSandboxAuthority>,
        activation: [u8; 32],
        digest: [u8; 32],
    ) -> Result<(), GraphError> {
        let runtime = RemoteCodeRuntime {
            saved_child_scope: None,
            intent_content: self.intent_content.clone(),
            control: self.control.clone(),
            authority,
            profiles: self.profiles.clone(),
            journal: self.journal.clone(),
            compiled_profile: self.compiled_profile.clone(),
            debug_sink: self.debug_sink.clone(),
            execution_deadline: tokio::time::Instant::now() + Duration::from_secs(3600),
        };
        let profile = runtime
            .profiles
            .iter()
            .find(|profile| profile.platform_client.is_none())
            .expect("a pure profile");
        let job = original_prepared_job_fixture(&CodeInvocation {
            activation,
            language: profile.language,
            platform_client: false,
            source: "return 41",
            dependencies_toml: None,
            package_lock: None,
            provenance: super::code::CodeProvenance::SavedLiteral,
            input_json: b"{}".to_vec(),
            trace: None,
            original: None,
            debug: None,
            workspace: None,
            timeout_ms: None,
        })?;
        let bundle = crate::sandbox::preparation::frozen_lookup_tests::fixture().1;
        runtime
            .hydrate_or_release(profile, &activation, &digest, &job, &bundle)
            .await
    }
}

#[path = "code_workspace_remote.rs"]
mod workspace_remote;

#[cfg(test)]
#[path = "code_platform_startup_tests.rs"]
mod platform_startup_tests;

#[cfg(test)]
mod skill_wheels_tests {
    use super::*;
    use crate::agents::skills_runtime::HydratedSkillFile;
    use crate::sandbox::preparation::PreparationJob;

    #[test]
    fn skill_requires_wheel_preparation_distinguishes_stdlib_local_and_third_party() {
        let stdlib_only = vec![
            HydratedSkillFile {
                path: "scripts/local_helper.py".into(),
                sha256: "a".repeat(64),
                bytes: b"X = 1\n".to_vec(),
            },
            HydratedSkillFile {
                path: "scripts/run.py".into(),
                sha256: "b".repeat(64),
                bytes: b"import json, sys\nfrom pathlib import Path\nimport local_helper\nfrom .local_helper import X\n".to_vec(),
            },
        ];
        assert!(!skill_requires_wheel_preparation(&stdlib_only));

        let with_yaml = vec![HydratedSkillFile {
            path: "scripts/run.py".into(),
            sha256: "c".repeat(64),
            bytes: b"import yaml\n".to_vec(),
        }];
        assert!(skill_requires_wheel_preparation(&with_yaml));

        let with_reqs = vec![HydratedSkillFile {
            path: "requirements.txt".into(),
            sha256: "d".repeat(64),
            bytes: b"requests>=2.31\n".to_vec(),
        }];
        assert!(skill_requires_wheel_preparation(&with_reqs));

        let with_pep723 = vec![HydratedSkillFile {
            path: "scripts/run.py".into(),
            sha256: "e".repeat(64),
            bytes: b"# /// script\n# dependencies = [\"httpx\"]\n# ///\n".to_vec(),
        }];
        assert!(skill_requires_wheel_preparation(&with_pep723));
    }

    #[test]
    fn skill_preparation_job_binds_code_packages_and_enforces_pypi_mirror() {
        use crate::agents::skills_runtime::{HydratedSkillFile, SkillScriptInvocation};
        use crate::protocol::elitea::runtime::v1::{
            WorkerCodePackagesModeV1, WorkerCodePackagesV1,
        };
        use crate::sandbox::code_packages::CodePackagePolicy;
        use crate::sandbox::skill_script::SkillScriptSpec;

        let prep_cfg = crate::config::PythonPreparationConfig {
            target: "elitea-sandbox-preparation:9448".into(),
            audience: "dns:elitea-sandbox-preparation".into(),
            image_digest: format!("sha256:{}", "a".repeat(64)),
            policy_revision: "python-native-preparation-v1".into(),
            timeout_seconds: 60,
            native_platform: None,
        };
        let invocation = SkillScriptInvocation {
            activation_key: [7; 32],
            spec: SkillScriptSpec {
                skill_version_id: elitea_object_ids::SkillVersionId::from_test_number(1),
                manifest_sha256: "b".repeat(64),
                script_path: "scripts/run.py".into(),
                args: vec![],
                input_artifacts: vec![],
                env_empty: true,
                network_none: true,
                dependency_bundle_sha256: None,
                timeout_seconds: 30,
                stdin_sha256: None,
            },
            skill_files: vec![HydratedSkillFile {
                path: "scripts/run.py".into(),
                sha256: "c".repeat(64),
                bytes: b"import yaml\n".to_vec(),
            }],
            input_files: vec![],
            stdin: Vec::new(),
        };

        let npm_only = CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Mirror.into(),
            npm_registry: "https://npm.mirror.example/".into(),
            ..Default::default()
        }))
        .unwrap();
        assert!(matches!(
            build_skill_preparation_job(&npm_only, &prep_cfg, &invocation),
            Err(crate::agents::skills_runtime::SkillScriptExecError::Rejected(msg))
                if msg == "code_package_not_allowed"
        ));

        let pypi_mirror = CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Mirror.into(),
            pypi_registry: "https://pypi.mirror.example/simple/".into(),
            allow: vec!["pypi:PyYAML".into()],
            ..Default::default()
        }))
        .unwrap();
        let job = build_skill_preparation_job(&pypi_mirror, &prep_cfg, &invocation).unwrap();
        let wire: serde_json::Value = serde_json::from_slice(&job.to_transport().unwrap()).unwrap();
        assert_eq!(wire["packages"], serde_json::json!(["pypi:pyyaml"]));
        assert_eq!(
            wire["registries"],
            serde_json::json!({"pypi": "https://pypi.mirror.example/simple/"})
        );
        assert!(wire.get("platform").is_none());

        let platform = crate::sandbox::native_bundle::NativePlatform {
            os: "linux".into(),
            arch: "arm64".into(),
            abi: "gnu".into(),
        };
        let pinned_cfg = crate::config::PythonPreparationConfig {
            native_platform: Some(platform.clone()),
            ..prep_cfg
        };
        let pinned_job =
            build_skill_preparation_job(&pypi_mirror, &pinned_cfg, &invocation).unwrap();
        assert_eq!(pinned_job.platform(), Some(&platform));
    }

    #[test]
    fn preparation_job_skill_python_round_trips_and_selects_cpython_preparer() {
        let digest = format!("sha256:{}", "a".repeat(64));
        let source =
            r#"{"script_path":"scripts/run.py","files":{"scripts/run.py":"import yaml\n"}}"#
                .to_owned();
        let job =
            PreparationJob::new_skill_python(source.clone(), digest, "rev1".into(), 60).unwrap();
        let wire = job.to_transport().unwrap();
        let decoded = PreparationJob::from_transport(&wire).unwrap();
        assert_eq!(decoded.fingerprint().unwrap(), job.fingerprint().unwrap());

        #[cfg(feature = "sandbox-supervisor")]
        {
            let manifest = decoded.manifest().unwrap();
            let job_entry = manifest
                .entries
                .iter()
                .find_map(|e| match e {
                    adk_sandbox::workspace::ManifestEntry::File { path, content }
                        if path == ".elitea-job.json" =>
                    {
                        Some(content)
                    }
                    _ => None,
                })
                .unwrap();
            let parsed: serde_json::Value = serde_json::from_slice(job_entry).unwrap();
            assert_eq!(
                parsed["argv"],
                serde_json::json!([
                    "/usr/local/bin/python3",
                    "/opt/elitea-code/prepare_skill_python.py",
                    "--preparation-job"
                ])
            );
        }
    }
}
