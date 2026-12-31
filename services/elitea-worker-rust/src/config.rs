//! Strict file-backed production worker configuration.
//!
//! The deployment document carries only identities, endpoints, limits and
//! paths. Credentials remain in separately permissioned regular files and are
//! loaded by the owning transport when it constructs one dependency
//! generation.

use std::fmt;
use std::fs::File;
use std::io::Read as _;
use std::path::{Path, PathBuf};

use http::Uri;
use rustix::fs::{FileType, Mode, OFlags, fstat, openat};
use rustix::process::geteuid;
use serde::Deserialize;

use elitea_agent_runtime::graph::fanout::admission::{DEFAULT_CODE_SLOTS, MAX_CODE_SLOTS};

use crate::protocol::command::LIMITS_REVISION;

pub const RUNTIME_DEPLOY_SCHEMA_VERSION: &str = "elitea.runtime-deploy.v1";

const MAX_CONFIG_BYTES: usize = 64 * 1024;
const MAX_IDENTITY_BYTES: usize = 256;
const MAX_TARGET_BYTES: usize = 512;
const MAX_ORIGIN_BYTES: usize = 2_048;
const RUNTIME_TRANSPORT_MESSAGE_BYTES: usize =
    crate::transport::command_bus::MAX_TRANSPORT_MESSAGE_BYTES;
const RUNTIME_TRANSPORT_PAYLOAD_BYTES: usize =
    crate::transport::command_bus::MAX_TRANSPORT_PAYLOAD_BYTES;
// Match Main's admitted agent bundle and the claim-bound content contract.
// A smaller fetch limit rejects saved history before compaction can run.
const RUNTIME_INPUT_CONTENT_BYTES: usize = 8 * 1024 * 1024;
const RUNTIME_OUTPUT_FRAME_BYTES: usize = 64 * 1024;
const RUNTIME_GRPC_REQUEST_BYTES: usize = 64 * 1024;
const RUNTIME_GRPC_RESPONSE_BYTES: usize = 80 * 1024;
const MAX_LEASE_POLL_INTERVAL_MILLIS: u64 = 10_000;

/// Stable, data-free deployment configuration failure.
#[derive(Debug)]
pub enum RuntimeConfigError {
    InvalidConfiguration(&'static str),
    ResourceExhausted(&'static str),
    Unavailable {
        message: &'static str,
        source: std::io::Error,
    },
}

impl fmt::Display for RuntimeConfigError {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfiguration(message)
            | Self::ResourceExhausted(message)
            | Self::Unavailable { message, .. } => formatter.write_str(message),
        }
    }
}

impl std::error::Error for RuntimeConfigError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Unavailable { source, .. } => Some(source),
            Self::InvalidConfiguration(_) | Self::ResourceExhausted(_) => None,
        }
    }
}

/// Deployment-selected identities and file locations.
#[derive(Clone, Debug, Eq, PartialEq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RuntimeDeployConfig {
    pub schema_version: String,
    pub limits_revision: String,
    pub workload_session_id: String,
    pub producer_id: String,
    pub consumer_id: String,
    /// `tls://host:port` with the mTLS trio below, `nats://host:port`
    /// without it (compose only). No user information.
    pub nats_url: String,
    /// The `elitea-worker` identity's mTLS material: all three or none.
    pub nats_ca_path: Option<PathBuf>,
    pub nats_certificate_path: Option<PathBuf>,
    pub nats_private_key_path: Option<PathBuf>,
    /// `ELITEA_RT_V1_VALIDATE`, `ELITEA_RT_V1_AGENT` or `ELITEA_RT_V1_INDEX`.
    pub nats_stream: String,
    /// That stream's bootstrap-created durable; any other pairing is refused.
    pub nats_consumer: String,
    pub control_target: String,
    pub output_target: String,
    pub content_origin: String,
    pub platform_origin: String,
    /// The deployment's PUBLIC base URL (`DEPLOYMENT_URL` on elitea-main), an
    /// `http(s)` origin a person's browser can open. `platform_origin` is the
    /// in-cluster edge and is never shown to a person; links the worker puts
    /// in an answer (a chart's Markdown image) use this one, and are
    /// root-relative when it is absent.
    #[serde(default)]
    pub public_base_url: Option<String>,
    /// The egress allowlist the web families' provider calls are held to
    /// (#1238), in the egresslib grammar (`api.tavily.com:443`, ...). Absent,
    /// every provider origin the registry declares. A malformed entry fails
    /// startup.
    #[serde(default)]
    pub web_egress_allowlist: Option<Vec<String>>,
    /// `host:port` of elitea-vector (ADR-0031), reached with this worker's
    /// mTLS identity. Absent, the worker refuses `index.ingest.v1` as
    /// unsupported; an agent-only or validate-only deployment needs none.
    #[serde(default)]
    pub vector_target: Option<String>,
    /// The egress allowlist of the indexing connectors (ADR-0030 decision 3):
    /// hosts, comma or space separated; `*.example.com` for direct
    /// subdomains; `*` disables the control. Absent or blank refuses every
    /// source host (fail-closed), so a deployment names what it indexes.
    #[serde(default)]
    pub index_egress_allowlist: Option<String>,
    /// The gateway embedding model the `memory` toolkit embeds memories and
    /// queries with (worker unit M9). Needs `vector_target`. Absent, the
    /// toolkit is skipped on this worker, as it was before it had a family.
    /// Changing it strands the memories written under the old model: they
    /// stay in the old model's vector space and are not searched.
    #[serde(default)]
    pub memory_embedding_model: Option<String>,
    /// The Unix socket of `elitea-doc-extractor`, the document extraction
    /// sidecar (ADR-0030 I1): where an index run sends a PDF or Office
    /// document to be read, over `elitea.extract.v1`. Absent, such documents
    /// are reported skipped `extractor_not_enabled`. An absolute path in a directory the two containers share.
    #[serde(default)]
    pub extractor_socket: Option<PathBuf>,
    /// The model calls one index run may make in its model steps (a chat
    /// call per proposal window, an embeddings request per batch of the
    /// statistical chunker; ADR-0030 I4). Reaching it stops the run.
    /// Absent, 2000. Zero is refused: use the bounds of the gateway budget
    /// to forbid model use, not a cap that fails every such document.
    #[serde(default)]
    pub index_model_call_cap: Option<u32>,
    /// The model completions one claim's toolkits may make in total (the
    /// step-back index tools, the Office families' prompts). Separate from
    /// the agent's own `max_model_turns`. Absent, 200. Zero is refused.
    #[serde(default)]
    pub toolkit_model_call_cap: Option<u32>,
    /// The image generation model (#1969): the registry name of the
    /// project's `image_generation_model` the `image_generation` internal tool
    /// asks the gateway for. Absent, the tool is not offered and the agent
    /// is told so (the Modules toggle reports it). Bounded text.
    #[serde(default)]
    pub image_generation_model: Option<String>,
    /// How the worker sends tool definitions to a model (ADR-0073):
    /// `automatic` (absent) defers the definitions of a large tool surface
    /// and sends a short index; `full` always sends every definition.
    #[serde(default)]
    pub tool_surface: Option<String>,
    pub ca_path: PathBuf,
    pub certificate_path: PathBuf,
    pub private_key_path: PathBuf,
    pub ed25519_keyring_path: PathBuf,
    pub spool_root: PathBuf,
    pub spool_key_path: PathBuf,
    pub agent_checkpoint_connection_path: Option<PathBuf>,
    #[serde(default)]
    pub agent_model_checkpoint_recovery: bool,
    #[serde(default)]
    pub agent_node_recovery: bool,
    /// Serve the governed execution security context (ADR-0039, #1115):
    /// bind the stream's governed durable beside the legacy one, claim with
    /// `governed_security_context_v1`, and fetch and verify the context of a
    /// governed command before running it. Never read from the deployment
    /// document: [`GOVERNED_CONTEXT_ENVIRONMENT`] alone sets it (see
    /// [`RuntimeDeployConfig::with_governed_context_from_env`]). False is the
    /// legacy worker, byte for byte.
    #[serde(skip)]
    pub governed_security_context: bool,
    /// Private database egress permits for the `sql` toolkit (5e-1), read from
    /// [`DB_EGRESS_ALLOWLIST_ENVIRONMENT`] at startup. Never read from the
    /// deployment document. Empty by default: public databases are allowed,
    /// private ranges are refused unless explicitly permitted here, and a
    /// malformed variable refuses worker startup (fail-closed).
    #[serde(skip)]
    pub db_egress_allowlist: elitea_agent_runtime::toolkits::DbEgressAllowlist,
    #[serde(default)]
    pub sandbox_runtimes: Vec<SandboxRuntimeConfig>,
    /// The cloud executor (ADR-0034 decision 9): the sandbox supervisor's
    /// `workspace` profile and this worker's ceilings. Absent, a handed-off
    /// thread's cloud turn fails with `workspace_run.unavailable`.
    #[serde(default)]
    pub workspace_runs: Option<WorkspaceRunsConfig>,
    /// The cloud browser (ADR-0049): the sandbox supervisor's `browser`
    /// profile and the session shape this worker asks for. Absent, every
    /// browser tool answers `browser_unavailable`.
    #[serde(default)]
    pub browser_sessions: Option<BrowserSessionsConfig>,
    pub limits: RuntimeLimits,
}

/// Where cloud browser sessions start, and the shape of each one.
#[derive(Clone, Debug, Eq, PartialEq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct BrowserSessionsConfig {
    /// `host:port` of the supervisor's browser profile (mTLS).
    pub target: String,
    /// That profile's grant audience.
    pub audience: String,
    /// Each at most the profile's ceiling for the `full` engine (`auto`
    /// sessions use it too: they may end on Chrome).
    pub cpu_millis: u64,
    pub memory_bytes: u64,
    pub wall_seconds: u64,
    pub max_pages: u32,
    /// A `lite` (Moli) session's size, each at most the profile's `lite`
    /// ceiling (ADR-0049 decision 1: 1 CPU and 512 MiB). Both or neither;
    /// absent, a `lite` session asks for the `full` size above, which a
    /// profile with the ADR's ceilings refuses.
    #[serde(default)]
    pub lite_cpu_millis: Option<u64>,
    #[serde(default)]
    pub lite_memory_bytes: Option<u64>,
}

impl BrowserSessionsConfig {
    fn validate(&self) -> Result<(), RuntimeConfigError> {
        validate_grpc_target(&self.target)?;
        if self.audience.is_empty()
            || self.audience.len() > 256
            || self
                .audience
                .chars()
                .any(|c| c.is_control() || c.is_whitespace())
            || !(1..=64_000).contains(&self.cpu_millis)
            || self.memory_bytes < crate::sandbox::browser_session::MIN_MEMORY_BYTES
            || self.memory_bytes > 64 << 30
            || !(60..=crate::sandbox::browser_session::MAX_WALL_SECONDS)
                .contains(&self.wall_seconds)
            || !(1..=crate::sandbox::browser_session::MAX_PAGES).contains(&self.max_pages)
            || self.lite_cpu_millis.is_some() != self.lite_memory_bytes.is_some()
            || self
                .lite_cpu_millis
                .is_some_and(|cpu| !(1..=64_000).contains(&cpu))
            || self.lite_memory_bytes.is_some_and(|memory| {
                !(crate::sandbox::browser_session::MIN_MEMORY_BYTES..=64 << 30).contains(&memory)
            })
        {
            return Err(invalid_config());
        }
        Ok(())
    }
}

/// Where workspace runs start, and this worker's ceilings for them.
#[derive(Clone, Debug, Eq, PartialEq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct WorkspaceRunsConfig {
    /// `host:port` of the supervisor's workspace profile (mTLS).
    pub target: String,
    /// That profile's grant audience.
    pub audience: String,
    /// The worker's own disk for segments and checkouts (an absolute,
    /// private directory).
    pub scratch_root: PathBuf,
    pub cpu_millis: u64,
    pub memory_bytes: u64,
    pub max_disk_bytes: u64,
    pub turn_wall_seconds: u64,
}

impl WorkspaceRunsConfig {
    fn validate(&self) -> Result<(), RuntimeConfigError> {
        if self.target.is_empty()
            || self.target.len() > 512
            || self.audience.is_empty()
            || self.audience.len() > 256
            || self.audience.chars().any(char::is_whitespace)
            || !self.scratch_root.is_absolute()
            || !(1..=256_000).contains(&self.cpu_millis)
            || self.memory_bytes < 64 * 1024 * 1024
            || self.max_disk_bytes < 256 * 1024 * 1024
            || !(1..=86_400).contains(&self.turn_wall_seconds)
        {
            return Err(invalid_config());
        }
        Ok(())
    }
}

/// Deployment-selected Code backend; never supplied by YAML or model output.
#[derive(Clone, Debug, Eq, PartialEq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SandboxRuntimeConfig {
    pub language: crate::sandbox::request::Language,
    pub target: String,
    pub audience: String,
    pub image_digest: String,
    pub policy_revision: String,
    pub timeout_seconds: u32,
    #[serde(default)]
    #[serde(deserialize_with = "non_null_code_platform_config")]
    pub platform_client: Option<CodePlatformRuntimeConfig>,
    #[serde(default)]
    #[serde(deserialize_with = "crate::sandbox::compiled_profile_config::non_null_config")]
    pub compiled_snapshot:
        Option<crate::sandbox::compiled_profile_config::RustCompiledSnapshotConfig>,
    #[serde(default)]
    pub preparation: Option<PythonPreparationConfig>,
    /// W3-1: Code attempts this Worker runs at once on this profile's
    /// Supervisor target, `1..=1024`. Absent: [`DEFAULT_CODE_SLOTS`] (the
    /// shipped Supervisor `concurrency`). Profiles that share one target must
    /// agree. Match it to the Supervisor's `concurrency`.
    #[serde(default)]
    pub code_slots: Option<u32>,
}

impl SandboxRuntimeConfig {
    /// The Code slots this profile's target gets.
    #[must_use]
    pub fn effective_code_slots(&self) -> u32 {
        self.code_slots.unwrap_or(DEFAULT_CODE_SLOTS)
    }
}

/// The Code-slot key of a sandbox target: the Supervisor the client dials
/// (`https://{target}`), with the host in lower case without a trailing dot
/// and the port explicit (443 when absent). Two spellings of one Supervisor
/// share one key, so they share one set of slots (W3-1, C4).
pub(crate) fn code_slot_target(target: &str) -> Result<String, RuntimeConfigError> {
    validate_grpc_target(target)?;
    let uri = format!("https://{target}")
        .parse::<Uri>()
        .map_err(|_| invalid_config())?;
    let host = uri.host().ok_or_else(invalid_config)?;
    let host = host.strip_suffix('.').unwrap_or(host).to_ascii_lowercase();
    if host.is_empty() {
        return Err(invalid_config());
    }
    Ok(format!("{host}:{}", uri.port_u16().unwrap_or(443)))
}

/// Every Code execution target with its slots: each profile's own target and
/// its broker (`platform_client`) target, which inherits the profile's value.
/// Preparation targets are not Code execution targets.
pub(crate) fn code_slot_targets(
    profiles: &[SandboxRuntimeConfig],
) -> Result<std::collections::BTreeMap<String, u32>, RuntimeConfigError> {
    let mut targets = std::collections::BTreeMap::new();
    for profile in profiles {
        let slots = profile.effective_code_slots();
        if !(1..=MAX_CODE_SLOTS).contains(&slots) {
            return Err(RuntimeConfigError::InvalidConfiguration(
                "sandbox_runtimes code_slots must be from 1 to 1024",
            ));
        }
        let execution = std::iter::once(profile.target.as_str()).chain(
            profile
                .platform_client
                .iter()
                .map(|platform| platform.target.as_str()),
        );
        for target in execution {
            if targets
                .insert(code_slot_target(target)?, slots)
                .is_some_and(|prior| prior != slots)
            {
                return Err(RuntimeConfigError::InvalidConfiguration(
                    "sandbox_runtimes that share one Supervisor target must set the same code_slots",
                ));
            }
        }
    }
    Ok(targets)
}

/// Optional operator-selected Code broker route and bounded Main policy.
#[derive(Clone, Debug, Eq, PartialEq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct CodePlatformRuntimeConfig {
    pub target: String,
    pub audience: String,
    pub image_digest: String,
    pub policy_revision: String,
    pub timeout_seconds: u32,
    pub max_calls: u16,
    pub max_total_bytes: u32,
    #[serde(default)]
    #[serde(deserialize_with = "crate::sandbox::compiled_profile_config::non_null_config")]
    pub compiled_snapshot:
        Option<crate::sandbox::compiled_profile_config::RustCompiledSnapshotConfig>,
}

impl CodePlatformRuntimeConfig {
    pub(crate) fn policy(
        &self,
    ) -> Result<crate::sandbox::platform_client_binding::PlatformClientPolicy, RuntimeConfigError>
    {
        crate::sandbox::platform_client_binding::PlatformClientPolicy::new(
            self.max_calls,
            self.max_total_bytes,
        )
        .map_err(|_| invalid_config())
    }

    pub(crate) fn execution_config(&self, base: &SandboxRuntimeConfig) -> SandboxRuntimeConfig {
        let mut config = base.clone();
        config.target.clone_from(&self.target);
        config.audience.clone_from(&self.audience);
        config.image_digest.clone_from(&self.image_digest);
        config.policy_revision.clone_from(&self.policy_revision);
        config.timeout_seconds = self.timeout_seconds;
        config.platform_client = None;
        config.compiled_snapshot.clone_from(&self.compiled_snapshot);
        config
    }

    fn validate(&self, base: &SandboxRuntimeConfig) -> Result<(), RuntimeConfigError> {
        validate_grpc_target(&self.target)?;
        if self.audience.is_empty()
            || self.audience.len() > 256
            || self
                .audience
                .chars()
                .any(|c| c.is_control() || c.is_whitespace())
            || (base.language == crate::sandbox::request::Language::Rust
                && self.policy_revision != "cargo-broker-execute-v1")
        {
            return Err(invalid_config());
        }
        crate::sandbox::request::PreparedJob::new(
            base.language,
            "validate".into(),
            std::collections::BTreeMap::new(),
            self.image_digest.clone(),
            self.policy_revision.clone(),
            self.timeout_seconds,
        )
        .map_err(|_| invalid_config())?;
        self.policy()?;
        if let Some(compiled) = &self.compiled_snapshot {
            if base.language != crate::sandbox::request::Language::Rust {
                return Err(invalid_config());
            }
            compiled.validate().map_err(|_| invalid_config())?;
        }
        Ok(())
    }
}

fn non_null_code_platform_config<'de, D: serde::Deserializer<'de>>(
    deserializer: D,
) -> Result<Option<CodePlatformRuntimeConfig>, D::Error> {
    CodePlatformRuntimeConfig::deserialize(deserializer).map(Some)
}

/// Optional trusted Python preparation backend. Saved source cannot select it.
#[derive(Clone, Debug, Eq, PartialEq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PythonPreparationConfig {
    #[serde(default)]
    pub native_platform: Option<crate::sandbox::native_bundle::NativePlatform>,
    pub target: String,
    pub audience: String,
    pub image_digest: String,
    pub policy_revision: String,
    pub timeout_seconds: u32,
}

impl PythonPreparationConfig {
    fn validate(&self) -> Result<(), RuntimeConfigError> {
        validate_grpc_target(&self.target)?;
        if self.audience.is_empty()
            || self.audience.len() > 256
            || self
                .audience
                .chars()
                .any(|c| c.is_control() || c.is_whitespace())
        {
            return Err(invalid_config());
        }
        crate::sandbox::preparation::PreparationJob::new(
            "validate".into(),
            self.image_digest.clone(),
            self.policy_revision.clone(),
            self.timeout_seconds,
        )
        .map_err(|_| invalid_config())?;
        Ok(())
    }
}

impl SandboxRuntimeConfig {
    fn validate_preparation(&self) -> Result<(), RuntimeConfigError> {
        let Some(preparation) = &self.preparation else {
            return Ok(());
        };
        let is_native_python = self.language == crate::sandbox::request::Language::Python
            && crate::sandbox::preparation::is_native_python_preparation_policy(
                &preparation.policy_revision,
            );
        if self.language == crate::sandbox::request::Language::Python {
            if !is_native_python && preparation.native_platform.is_some() {
                return Err(invalid_config());
            }
        } else if preparation.native_platform.is_none() {
            return Err(invalid_config());
        }
        preparation.validate()?;
        if preparation.native_platform.is_some()
            && preparation.timeout_seconds
                > if self.language == crate::sandbox::request::Language::Rust {
                    600
                } else {
                    120
                }
        {
            return Err(invalid_config());
        }
        if let Some(platform) = &preparation.native_platform {
            platform.validate().map_err(|_| invalid_config())?;
        }
        Ok(())
    }
}

impl RuntimeDeployConfig {
    #[allow(
        clippy::too_many_lines,
        reason = "Keep ordered authority checks and durable phases in one owner operation."
    )]
    fn validate(mut self) -> Result<Self, RuntimeConfigError> {
        if self.schema_version != RUNTIME_DEPLOY_SCHEMA_VERSION
            || self.limits_revision != LIMITS_REVISION
        {
            return Err(invalid_config());
        }
        for identity in [
            &self.workload_session_id,
            &self.producer_id,
            &self.consumer_id,
        ] {
            require_bounded_text(identity, MAX_IDENTITY_BYTES)?;
        }
        if !crate::transport::command_bus::valid_route_pair(&self.nats_stream, &self.nats_consumer)
        {
            return Err(invalid_config());
        }
        let tls_material = [
            &self.nats_ca_path,
            &self.nats_certificate_path,
            &self.nats_private_key_path,
        ];
        let present = tls_material.iter().filter(|path| path.is_some()).count();
        let (_, tls_scheme) = crate::transport::nats_jetstream::parse_server_urls(&self.nats_url)
            .map_err(|_| invalid_config())?;
        if !matches!(present, 0 | 3) || tls_scheme != (present == 3) {
            return Err(invalid_config());
        }
        for path in tls_material.into_iter().flatten() {
            require_absolute_path(path)?;
        }
        validate_grpc_target(&self.control_target)?;
        validate_grpc_target(&self.output_target)?;
        if let Some(target) = &self.vector_target {
            validate_grpc_target(target)?;
        }
        if let Some(model) = &self.image_generation_model {
            require_bounded_text(model, 256)?;
        }
        if let Some(mode) = &self.tool_surface
            && !matches!(mode.as_str(), "automatic" | "full")
        {
            return Err(invalid_config());
        }
        if let Some(model) = &self.memory_embedding_model {
            require_bounded_text(model, 256)?;
            if self.vector_target.is_none() {
                return Err(invalid_config());
            }
        }
        if let Some(allowlist) = &self.index_egress_allowlist {
            require_bounded_text(allowlist, MAX_ORIGIN_BYTES)?;
        }
        if let Some(socket) = &self.extractor_socket {
            require_absolute_path(socket)?;
        }
        if self.index_model_call_cap == Some(0) || self.toolkit_model_call_cap == Some(0) {
            return Err(invalid_config());
        }
        if let Some(runs) = &self.workspace_runs {
            runs.validate()?;
        }
        if let Some(sessions) = &self.browser_sessions {
            sessions.validate()?;
        }
        if self.sandbox_runtimes.len() > 4 {
            return Err(invalid_config());
        }
        for (index, profile) in self.sandbox_runtimes.iter().enumerate() {
            validate_grpc_target(&profile.target)?;
            if profile.audience.is_empty()
                || profile.audience.len() > 256
                || profile
                    .audience
                    .chars()
                    .any(|c| c.is_control() || c.is_whitespace())
                || self.sandbox_runtimes[..index]
                    .iter()
                    .any(|other| other.language == profile.language)
            {
                return Err(invalid_config());
            }
            crate::sandbox::request::PreparedJob::new(
                profile.language,
                "validate".into(),
                std::collections::BTreeMap::new(),
                profile.image_digest.clone(),
                profile.policy_revision.clone(),
                profile.timeout_seconds,
            )
            .map_err(|_| invalid_config())?;
            profile.validate_preparation()?;
            if let Some(platform) = &profile.platform_client {
                if !self.agent_node_recovery || self.agent_checkpoint_connection_path.is_none() {
                    return Err(invalid_config());
                }
                platform.validate(profile)?;
            }
            if let Some(compiled) = &profile.compiled_snapshot {
                if profile.language != crate::sandbox::request::Language::Rust {
                    return Err(RuntimeConfigError::InvalidConfiguration(
                        "compiled snapshots require the Rust execution runtime",
                    ));
                }
                compiled.validate().map_err(|_| {
                    RuntimeConfigError::InvalidConfiguration(
                        "compiled snapshot release settings are incomplete or invalid",
                    )
                })?;
            }
        }

        code_slot_targets(&self.sandbox_runtimes)?;

        // Stop delivery stores audience only. It must select one transport target.
        let mut sandbox_targets = std::collections::BTreeMap::new();
        for profile in &self.sandbox_runtimes {
            let endpoints = std::iter::once((&profile.audience, &profile.target))
                .chain(
                    profile
                        .platform_client
                        .iter()
                        .map(|platform| (&platform.audience, &platform.target)),
                )
                .chain(
                    profile
                        .preparation
                        .iter()
                        .map(|preparation| (&preparation.audience, &preparation.target)),
                );
            for (audience, target) in endpoints {
                if sandbox_targets
                    .insert(audience, target)
                    .is_some_and(|prior| prior != target)
                {
                    return Err(invalid_config());
                }
            }
        }

        self.content_origin = canonical_https_origin(&self.content_origin)?;
        self.platform_origin = canonical_https_origin(&self.platform_origin)?;
        if let Some(public) = &self.public_base_url {
            self.public_base_url = Some(canonical_public_origin(public)?);
        }
        for path in [
            &self.ca_path,
            &self.certificate_path,
            &self.private_key_path,
            &self.ed25519_keyring_path,
            &self.spool_root,
            &self.spool_key_path,
        ] {
            require_absolute_path(path)?;
        }
        if let Some(path) = &self.agent_checkpoint_connection_path {
            require_absolute_path(path)?;
        }
        if (self.agent_model_checkpoint_recovery || self.agent_node_recovery)
            && self.agent_checkpoint_connection_path.is_none()
        {
            return Err(invalid_config());
        }
        self.limits.validate()?;
        Ok(self)
    }
}

/// All bounded queue, transport, lifecycle and shutdown settings.
#[derive(Clone, Copy, Debug, Eq, PartialEq, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RuntimeLimits {
    /// Messages per pull, 1..64 (never more than the free delivery permits).
    pub nats_fetch_batch: usize,
    /// How long one pull waits, 100..30000.
    pub nats_fetch_expires_millis: u64,
    /// The `+WPI` period, 1000..15000 (at most a quarter of `AckWait`).
    pub nats_in_progress_interval_millis: u64,
    /// The retry-later nak delay, 1000..300000.
    pub nats_retry_delay_millis: u64,
    pub dependency_retry_millis: u64,
    pub delivery_max_concurrency: usize,
    pub delivery_queue_capacity: usize,
    /// The maximum `agentstate` pool connections, 1..=`delivery_max_concurrency`.
    /// Optional. When it is not set, the worker uses
    /// [`DEFAULT_AGENTSTATE_MAX_CONNECTIONS`] or `delivery_max_concurrency`,
    /// whichever is smaller. Read it with [`Self::agentstate_max_connections()`].
    /// The pool can be smaller than the delivery cap because each statement
    /// or short transaction returns its connection before a model call, a
    /// tool call or a sandbox job continues.
    #[serde(default)]
    pub agentstate_max_connections: Option<usize>,
    /// How long one `agentstate` statement waits for a pooled connection,
    /// 1000..=300000. Optional, default 30000.
    #[serde(default = "default_agentstate_acquire_timeout_millis")]
    pub agentstate_acquire_timeout_millis: u64,
    pub sync_max_workers: usize,
    pub sync_max_in_flight: usize,
    pub admission_timeout_millis: u64,
    pub grpc_deadline_millis: u64,
    pub content_timeout_millis: u64,
    #[serde(default = "default_model_timeout_millis")]
    pub model_response_header_timeout_millis: u64,
    #[serde(default = "default_model_timeout_millis")]
    pub model_stream_idle_timeout_millis: u64,
    pub http_max_connections: usize,
    pub http_max_keepalive_connections: usize,
    pub output_max_queued_frames: usize,
    pub output_max_queued_bytes: usize,
    pub output_max_sessions: usize,
    /// The concurrent Output streams Main's output listener serves on one
    /// connection (`ELITEA_RUNTIME_GRPC_OUTPUT_MAX_STREAMS`), 1..=256. Optional,
    /// default [`DEFAULT_OUTPUT_MAX_STREAMS`]. Each running delivery holds one
    /// Output stream, so `delivery_max_concurrency` may not exceed it: the
    /// worker refuses to start otherwise. The security signals use a second
    /// connection with a budget of their own and take none of these.
    #[serde(default = "default_output_max_streams")]
    pub output_max_streams: usize,
    pub output_ack_timeout_millis: u64,
    pub output_stream_deadline_millis: u64,
    /// How long the text deltas of a model turn are gathered into one output
    /// frame, 10..=1000 milliseconds, or 0 for one frame per delta. Optional,
    /// default [`DEFAULT_OUTPUT_DELTA_FLUSH_MILLIS`]. Written to the document
    /// only when it is not the default, so a worker of an earlier version
    /// (which rejects an unknown key) can still read the same document during
    /// a rolling update.
    #[serde(default = "default_output_delta_flush_millis")]
    pub output_delta_flush_millis: u64,
    /// The text a gathered frame holds at most before it is sent,
    /// 512..=16384 bytes. Optional, default [`DEFAULT_OUTPUT_DELTA_FLUSH_BYTES`].
    /// Same rule for the document as above.
    #[serde(default = "default_output_delta_flush_bytes")]
    pub output_delta_flush_bytes: usize,
    pub lease_poll_interval_millis: u64,
    pub shutdown_timeout_millis: u64,
}

fn default_model_timeout_millis() -> u64 {
    120_000
}

/// The window in which the text deltas of a turn are gathered into one frame.
pub const DEFAULT_OUTPUT_DELTA_FLUSH_MILLIS: u64 = 100;

/// The text one gathered frame holds at most.
pub const DEFAULT_OUTPUT_DELTA_FLUSH_BYTES: usize = 4096;

const fn default_output_delta_flush_millis() -> u64 {
    DEFAULT_OUTPUT_DELTA_FLUSH_MILLIS
}

const fn default_output_delta_flush_bytes() -> usize {
    DEFAULT_OUTPUT_DELTA_FLUSH_BYTES
}

/// Main's default Output stream limit per connection.
pub const DEFAULT_OUTPUT_MAX_STREAMS: usize = 32;

const fn default_output_max_streams() -> usize {
    DEFAULT_OUTPUT_MAX_STREAMS
}

/// The `agentstate` pool size when the configuration does not set one.
pub const DEFAULT_AGENTSTATE_MAX_CONNECTIONS: usize = 8;

const fn default_agentstate_acquire_timeout_millis() -> u64 {
    30_000
}

impl RuntimeLimits {
    fn validate(self) -> Result<(), RuntimeConfigError> {
        let valid = (1..=64).contains(&self.nats_fetch_batch)
            && (100..=30_000).contains(&self.nats_fetch_expires_millis)
            && (1_000..=15_000).contains(&self.nats_in_progress_interval_millis)
            && (1_000..=300_000).contains(&self.nats_retry_delay_millis)
            && (100..=60_000).contains(&self.dependency_retry_millis)
            && (1..=128).contains(&self.delivery_max_concurrency)
            && (1..=512).contains(&self.delivery_queue_capacity)
            && self.delivery_queue_capacity >= self.delivery_max_concurrency
            && self
                .agentstate_max_connections
                .is_none_or(|value| (1..=self.delivery_max_concurrency).contains(&value))
            && (1_000..=300_000).contains(&self.agentstate_acquire_timeout_millis)
            && (1..=128).contains(&self.sync_max_workers)
            && (1..=512).contains(&self.sync_max_in_flight)
            && self.sync_max_in_flight >= self.sync_max_workers
            && (1..=60_000).contains(&self.admission_timeout_millis)
            && (1..=300_000).contains(&self.grpc_deadline_millis)
            && (1..=300_000).contains(&self.content_timeout_millis)
            && (1..=300_000).contains(&self.model_response_header_timeout_millis)
            && (1..=300_000).contains(&self.model_stream_idle_timeout_millis)
            && (1..=512).contains(&self.http_max_connections)
            && self.http_max_keepalive_connections <= 512
            && self.http_max_keepalive_connections <= self.http_max_connections
            && (1..=128).contains(&self.output_max_queued_frames)
            && (RUNTIME_OUTPUT_FRAME_BYTES..=64 * 1024 * 1024)
                .contains(&self.output_max_queued_bytes)
            && (1..=8).contains(&self.output_max_sessions)
            && (1..=256).contains(&self.output_max_streams)
            && self.delivery_max_concurrency <= self.output_max_streams
            && (1..=300_000).contains(&self.output_ack_timeout_millis)
            && (1..=3_600_000).contains(&self.output_stream_deadline_millis)
            && (self.output_delta_flush_millis == 0
                || (10..=1_000).contains(&self.output_delta_flush_millis))
            && (512..=16_384).contains(&self.output_delta_flush_bytes)
            && (1..=MAX_LEASE_POLL_INTERVAL_MILLIS).contains(&self.lease_poll_interval_millis)
            && (1..=300_000).contains(&self.shutdown_timeout_millis);
        if !valid {
            return Err(invalid_limits());
        }
        Ok(())
    }

    /// The `agentstate` pool size: the configured value, or else
    /// [`DEFAULT_AGENTSTATE_MAX_CONNECTIONS`] capped at the delivery cap.
    #[must_use]
    pub fn agentstate_max_connections(self) -> usize {
        self.agentstate_max_connections.unwrap_or_else(|| {
            DEFAULT_AGENTSTATE_MAX_CONNECTIONS.min(self.delivery_max_concurrency)
        })
    }

    #[must_use]
    pub const fn max_transport_message_bytes(self) -> usize {
        RUNTIME_TRANSPORT_MESSAGE_BYTES
    }

    #[must_use]
    pub const fn max_transport_payload_bytes(self) -> usize {
        RUNTIME_TRANSPORT_PAYLOAD_BYTES
    }

    #[must_use]
    pub const fn content_max_body_bytes(self) -> usize {
        RUNTIME_INPUT_CONTENT_BYTES
    }

    #[must_use]
    pub const fn grpc_max_request_bytes(self) -> usize {
        RUNTIME_GRPC_REQUEST_BYTES
    }

    #[must_use]
    pub const fn grpc_max_response_bytes(self) -> usize {
        RUNTIME_GRPC_RESPONSE_BYTES
    }

    #[must_use]
    pub const fn output_max_frame_bytes(self) -> usize {
        RUNTIME_OUTPUT_FRAME_BYTES
    }
}

/// The environment variable that opts a worker into the governed execution
/// security context (ADR-0039, #1115).
pub const GOVERNED_CONTEXT_ENVIRONMENT: &str = "ELITEA_WORKER_GOVERNED_CONTEXT";

/// The environment variable that permits private database egress targets for
/// the `sql` toolkit (5e-1), in the egresslib CSV grammar (CIDR, `IP[:port]`,
/// `localhost[:port]`). Unset or blank admits public databases only; any
/// malformed entry refuses worker startup (fail-closed).
pub const DB_EGRESS_ALLOWLIST_ENVIRONMENT: &str = "ELITEA_DB_EGRESS_ALLOWLIST";

/// Parse [`DB_EGRESS_ALLOWLIST_ENVIRONMENT`]: unset or blank is empty (public
/// databases only; all private ranges refused). Any malformed entry refuses
/// startup rather than skipping a broken rule.
///
/// # Errors
///
/// Returns [`RuntimeConfigError::InvalidConfiguration`] when any entry is
/// malformed.
pub fn parse_db_egress_allowlist(
    value: Option<&str>,
) -> Result<elitea_agent_runtime::toolkits::DbEgressAllowlist, RuntimeConfigError> {
    let Some(value) = value.map(str::trim).filter(|value| !value.is_empty()) else {
        return Ok(elitea_agent_runtime::toolkits::DbEgressAllowlist::default());
    };
    elitea_agent_runtime::toolkits::DbEgressAllowlist::parse_csv(value).map_err(|_| {
        RuntimeConfigError::InvalidConfiguration(
            "ELITEA_DB_EGRESS_ALLOWLIST is malformed: want comma-separated CIDR, IP[:port], or localhost[:port] entries",
        )
    })
}

fn parse_db_egress_allowlist_env(
    result: Result<String, std::env::VarError>,
) -> Result<elitea_agent_runtime::toolkits::DbEgressAllowlist, RuntimeConfigError> {
    match result {
        Ok(value) => parse_db_egress_allowlist(Some(&value)),
        Err(std::env::VarError::NotPresent) => {
            Ok(elitea_agent_runtime::toolkits::DbEgressAllowlist::default())
        }
        Err(std::env::VarError::NotUnicode(_)) => Err(RuntimeConfigError::InvalidConfiguration(
            "ELITEA_DB_EGRESS_ALLOWLIST must be valid UTF-8",
        )),
    }
}

/// Parse [`GOVERNED_CONTEXT_ENVIRONMENT`]: unset or blank is off; `true`,
/// `1`, `yes`, `on` and `false`, `0`, `no`, `off` (any case, surrounding
/// space ignored) are the only accepted spellings. Anything else refuses
/// startup rather than guessing a security posture.
///
/// # Errors
///
/// Returns [`RuntimeConfigError::InvalidConfiguration`] for any other value.
pub fn parse_governed_context(value: Option<&str>) -> Result<bool, RuntimeConfigError> {
    let Some(value) = value.map(str::trim).filter(|value| !value.is_empty()) else {
        return Ok(false);
    };
    match value.to_ascii_lowercase().as_str() {
        "true" | "1" | "yes" | "on" => Ok(true),
        "false" | "0" | "no" | "off" => Ok(false),
        _ => Err(RuntimeConfigError::InvalidConfiguration(
            "ELITEA_WORKER_GOVERNED_CONTEXT must be true or false",
        )),
    }
}

impl RuntimeDeployConfig {
    /// Apply [`GOVERNED_CONTEXT_ENVIRONMENT`] from the process environment.
    ///
    /// # Errors
    ///
    /// Returns [`RuntimeConfigError::InvalidConfiguration`] for a value
    /// [`parse_governed_context`] refuses.
    pub fn with_governed_context_from_env(mut self) -> Result<Self, RuntimeConfigError> {
        let value = std::env::var(GOVERNED_CONTEXT_ENVIRONMENT).ok();
        self.governed_security_context = parse_governed_context(value.as_deref())?;
        Ok(self)
    }

    /// Apply [`DB_EGRESS_ALLOWLIST_ENVIRONMENT`] from the process environment.
    ///
    /// # Errors
    ///
    /// Returns [`RuntimeConfigError::InvalidConfiguration`] when the variable
    /// is non-UTF-8 or carries any malformed allowlist entry.
    pub fn with_db_egress_allowlist_from_env(mut self) -> Result<Self, RuntimeConfigError> {
        self.db_egress_allowlist =
            parse_db_egress_allowlist_env(std::env::var(DB_EGRESS_ALLOWLIST_ENVIRONMENT))?;
        Ok(self)
    }
}

/// Load one bounded, strict deployment document without following symlinks.
///
/// # Errors
///
/// Returns a stable configuration, resource-limit or filesystem error when
/// the document is unsafe, malformed or outside the runtime-v1 profile.
pub fn load_deploy_config(path: &Path) -> Result<RuntimeDeployConfig, RuntimeConfigError> {
    let raw = read_regular_file(
        path,
        MAX_CONFIG_BYTES,
        false,
        "runtime deployment configuration",
    )?;
    serde_json::from_slice::<RuntimeDeployConfig>(&raw)
        .map_err(|_| invalid_config())?
        .validate()
}

/// Read one regular file under an explicit permission and size policy.
///
/// # Errors
///
/// Returns a stable configuration, resource-limit or filesystem error for an
/// unsafe path, file type, permission profile, size or interrupted read.
pub fn read_regular_file(
    path: &Path,
    max_bytes: usize,
    private: bool,
    description: &'static str,
) -> Result<Vec<u8>, RuntimeConfigError> {
    if max_bytes == 0 || description.is_empty() || !path.is_absolute() {
        return Err(invalid_file(description));
    }
    let canonical = path
        .canonicalize()
        .map_err(|error| unavailable_file(description, error))?;
    if canonical != path {
        return Err(invalid_file(description));
    }
    let descriptor = openat(
        rustix::fs::CWD,
        path,
        OFlags::RDONLY | OFlags::NOFOLLOW | OFlags::CLOEXEC,
        Mode::empty(),
    )
    .map_err(|error| unavailable_file(description, std::io::Error::from(error)))?;
    let stat = fstat(&descriptor)
        .map_err(|error| unavailable_file(description, std::io::Error::from(error)))?;
    let size = usize::try_from(stat.st_size).map_err(|_| exhausted_file(description))?;
    let unsafe_permissions = if private {
        stat.st_mode & 0o077 != 0
    } else {
        stat.st_mode & 0o022 != 0
    };
    if FileType::from_raw_mode(stat.st_mode) != FileType::RegularFile
        || unsafe_permissions
        || size == 0
    {
        return Err(invalid_file(description));
    }
    if size > max_bytes {
        return Err(exhausted_file(description));
    }
    let mut file = File::from(descriptor);
    let mut bytes = Vec::with_capacity(size);
    file.read_to_end(&mut bytes)
        .map_err(|error| unavailable_file(description, error))?;
    if bytes.len() != size {
        return Err(invalid_file(description));
    }
    Ok(bytes)
}

/// Validate an existing canonical owner-private directory.
///
/// # Errors
///
/// Returns a stable configuration or filesystem error when the path is not an
/// exact canonical directory owned by this process with mode `0700` or tighter.
pub fn validate_private_directory(
    path: &Path,
    description: &'static str,
) -> Result<PathBuf, RuntimeConfigError> {
    if description.is_empty() || !path.is_absolute() {
        return Err(invalid_file(description));
    }
    let canonical = path
        .canonicalize()
        .map_err(|error| unavailable_file(description, error))?;
    if canonical != path {
        return Err(invalid_file(description));
    }
    let descriptor = openat(
        rustix::fs::CWD,
        path,
        OFlags::RDONLY | OFlags::DIRECTORY | OFlags::NOFOLLOW | OFlags::CLOEXEC,
        Mode::empty(),
    )
    .map_err(|error| unavailable_file(description, std::io::Error::from(error)))?;
    let stat = fstat(&descriptor)
        .map_err(|error| unavailable_file(description, std::io::Error::from(error)))?;
    if FileType::from_raw_mode(stat.st_mode) != FileType::Directory
        || stat.st_uid != geteuid().as_raw()
        || stat.st_mode & 0o077 != 0
    {
        return Err(invalid_file(description));
    }
    Ok(canonical)
}

fn validate_grpc_target(value: &str) -> Result<(), RuntimeConfigError> {
    require_bounded_text(value, MAX_TARGET_BYTES)?;
    if value.contains("://") || value.contains('/') || value.contains('@') || value.starts_with(':')
    {
        return Err(invalid_config());
    }
    Ok(())
}

fn canonical_https_origin(value: &str) -> Result<String, RuntimeConfigError> {
    require_bounded_text(value, MAX_ORIGIN_BYTES)?;
    let uri = value.parse::<Uri>().map_err(|_| invalid_config())?;
    let authority = uri.authority().ok_or_else(invalid_config)?;
    if uri.scheme_str() != Some("https")
        || authority.as_str().contains('@')
        || uri.query().is_some()
        || !matches!(uri.path(), "" | "/")
    {
        return Err(invalid_config());
    }
    Ok(format!("https://{authority}"))
}

/// An `http` or `https` origin without credentials, path or query: what a
/// browser opens. Unlike the worker's own endpoints it may be plain `http`
/// (a development install behind no TLS).
fn canonical_public_origin(value: &str) -> Result<String, RuntimeConfigError> {
    require_bounded_text(value, MAX_ORIGIN_BYTES)?;
    let uri = value.parse::<Uri>().map_err(|_| invalid_config())?;
    let authority = uri.authority().ok_or_else(invalid_config)?;
    if !matches!(uri.scheme_str(), Some("http" | "https")) {
        return Err(invalid_config());
    }
    let scheme = uri.scheme_str().unwrap_or("https");
    if authority.as_str().contains('@') || uri.query().is_some() || !matches!(uri.path(), "" | "/")
    {
        return Err(invalid_config());
    }
    Ok(format!("{scheme}://{authority}"))
}

fn require_bounded_text(value: &str, maximum: usize) -> Result<(), RuntimeConfigError> {
    if value.is_empty()
        || value.len() > maximum
        || value
            .bytes()
            .any(|byte| matches!(byte, b'\r' | b'\n' | b'\0'))
    {
        return Err(invalid_config());
    }
    Ok(())
}

fn require_absolute_path(path: &Path) -> Result<(), RuntimeConfigError> {
    if !path.is_absolute() {
        return Err(invalid_config());
    }
    Ok(())
}

const fn invalid_config() -> RuntimeConfigError {
    RuntimeConfigError::InvalidConfiguration("the runtime deployment configuration is invalid")
}

const fn invalid_limits() -> RuntimeConfigError {
    RuntimeConfigError::InvalidConfiguration("the runtime deployment limits are invalid")
}

const fn invalid_file(description: &'static str) -> RuntimeConfigError {
    RuntimeConfigError::InvalidConfiguration(description)
}

const fn exhausted_file(description: &'static str) -> RuntimeConfigError {
    RuntimeConfigError::ResourceExhausted(description)
}

fn unavailable_file(description: &'static str, source: std::io::Error) -> RuntimeConfigError {
    RuntimeConfigError::Unavailable {
        message: description,
        source,
    }
}

#[cfg(test)]
mod tests {
    use std::fs;
    use std::os::unix::fs::PermissionsExt as _;
    use std::path::Path;

    use serde_json::{Value, json};
    use tempfile::tempdir;

    use super::{
        RUNTIME_DEPLOY_SCHEMA_VERSION, RuntimeConfigError, load_deploy_config, read_regular_file,
        validate_private_directory,
    };
    use crate::protocol::command::LIMITS_REVISION;

    #[test]
    fn a_lite_session_size_is_both_or_neither_and_bounded() {
        let base = json!({
            "target": "elitea-sandbox-browser:9471", "audience": "dns:elitea-sandbox-browser",
            "cpu_millis": 2000, "memory_bytes": 2_147_483_648_u64,
            "wall_seconds": 3600, "max_pages": 3,
        });
        let parse = |value: &Value| {
            serde_json::from_value::<super::BrowserSessionsConfig>(value.clone())
                .unwrap()
                .validate()
        };
        assert!(parse(&base).is_ok());
        let mut lite = base.clone();
        lite["lite_cpu_millis"] = json!(1000);
        lite["lite_memory_bytes"] = json!(536_870_912);
        assert!(parse(&lite).is_ok());
        let mut half = base.clone();
        half["lite_cpu_millis"] = json!(1000);
        assert!(parse(&half).is_err());
        let mut tiny = lite.clone();
        tiny["lite_memory_bytes"] = json!(1024);
        assert!(parse(&tiny).is_err());
    }

    #[test]
    fn model_timeouts_default_independently_and_reject_unbounded_values() {
        let mut value = config(Path::new("/runtime"))["limits"].clone();
        let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
        assert_eq!(limits.content_timeout_millis, 15_000);
        assert_eq!(limits.model_response_header_timeout_millis, 120_000);
        assert_eq!(limits.model_stream_idle_timeout_millis, 120_000);
        for field in [
            "model_response_header_timeout_millis",
            "model_stream_idle_timeout_millis",
        ] {
            for invalid in [0, 300_001] {
                value[field] = json!(invalid);
                let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
                assert!(limits.validate().is_err());
            }
            value[field] = json!(240_000);
            let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
            assert!(limits.validate().is_ok());
        }
    }

    #[test]
    fn agentstate_pool_defaults_when_old_configurations_omit_it() {
        let mut value = config(Path::new("/runtime"))["limits"].clone();
        assert!(value.get("agentstate_max_connections").is_none());
        assert!(value.get("agentstate_acquire_timeout_millis").is_none());
        // The fixture delivery cap is 4, so the default 8 is capped at 4.
        let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
        assert!(limits.validate().is_ok());
        assert_eq!(limits.agentstate_max_connections, None);
        assert_eq!(limits.agentstate_max_connections(), 4);
        assert_eq!(limits.agentstate_acquire_timeout_millis, 30_000);

        value["delivery_max_concurrency"] = json!(32);
        value["delivery_queue_capacity"] = json!(64);
        let limits: super::RuntimeLimits = serde_json::from_value(value).unwrap();
        assert!(limits.validate().is_ok());
        assert_eq!(
            limits.agentstate_max_connections(),
            super::DEFAULT_AGENTSTATE_MAX_CONNECTIONS
        );
    }

    #[test]
    fn agentstate_pool_accepts_explicit_values_and_rejects_unbounded_values() {
        let mut value = config(Path::new("/runtime"))["limits"].clone();
        value["delivery_max_concurrency"] = json!(32);
        value["delivery_queue_capacity"] = json!(64);
        value["agentstate_max_connections"] = json!(12);
        value["agentstate_acquire_timeout_millis"] = json!(45_000);
        let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
        assert!(limits.validate().is_ok());
        assert_eq!(limits.agentstate_max_connections(), 12);
        assert_eq!(limits.agentstate_acquire_timeout_millis, 45_000);

        for (field, valid, invalid) in [
            ("agentstate_max_connections", [1, 32], [0, 33]),
            (
                "agentstate_acquire_timeout_millis",
                [1_000, 300_000],
                [999, 300_001],
            ),
        ] {
            let mut probe = value.clone();
            for good in valid {
                probe[field] = json!(good);
                let limits: super::RuntimeLimits = serde_json::from_value(probe.clone()).unwrap();
                assert!(limits.validate().is_ok(), "{field}={good}");
            }
            for bad in invalid {
                probe[field] = json!(bad);
                let limits: super::RuntimeLimits = serde_json::from_value(probe.clone()).unwrap();
                assert!(limits.validate().is_err(), "{field}={bad}");
            }
        }
        value["agentstate_max_connections"] = json!(null);
        let limits: super::RuntimeLimits = serde_json::from_value(value).unwrap();
        assert_eq!(limits.agentstate_max_connections, None);
    }

    #[test]
    fn delta_batching_defaults_when_old_configurations_omit_it_and_is_bounded() {
        let mut value = config(Path::new("/runtime"))["limits"].clone();
        assert!(value.get("output_delta_flush_millis").is_none());
        assert!(value.get("output_delta_flush_bytes").is_none());
        let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
        assert!(limits.validate().is_ok());
        assert_eq!(limits.output_delta_flush_millis, 100);
        assert_eq!(limits.output_delta_flush_bytes, 4096);

        for (field, valid, invalid) in [
            (
                "output_delta_flush_millis",
                vec![0, 10, 1_000],
                vec![1, 9, 1_001],
            ),
            (
                "output_delta_flush_bytes",
                vec![512, 16_384],
                vec![0, 511, 16_385],
            ),
        ] {
            let mut probe = value.clone();
            for good in valid {
                probe[field] = json!(good);
                let limits: super::RuntimeLimits = serde_json::from_value(probe.clone()).unwrap();
                assert!(limits.validate().is_ok(), "{field}={good}");
            }
            for bad in invalid {
                probe[field] = json!(bad);
                let limits: super::RuntimeLimits = serde_json::from_value(probe.clone()).unwrap();
                assert!(limits.validate().is_err(), "{field}={bad}");
            }
        }
        value["output_delta_flush_millis"] = json!(250);
        value["output_delta_flush_bytes"] = json!(8192);
        let limits: super::RuntimeLimits = serde_json::from_value(value).unwrap();
        assert_eq!(
            (
                limits.output_delta_flush_millis,
                limits.output_delta_flush_bytes
            ),
            (250, 8192)
        );
    }

    #[test]
    fn output_stream_limit_defaults_and_bounds_the_delivery_cap() {
        let mut value = config(Path::new("/runtime"))["limits"].clone();
        assert!(value.get("output_max_streams").is_none());
        let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
        assert!(limits.validate().is_ok());
        assert_eq!(limits.output_max_streams, super::DEFAULT_OUTPUT_MAX_STREAMS);

        // A delivery cap of 32 fits the default of 32: one stream per delivery.
        value["delivery_max_concurrency"] = json!(32);
        value["delivery_queue_capacity"] = json!(64);
        let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
        assert!(limits.validate().is_ok());

        // One more than the limit is refused at start.
        value["delivery_max_concurrency"] = json!(33);
        let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
        assert!(limits.validate().is_err(), "33 deliveries on 32 streams");

        // Raising the limit with Main's setting makes room.
        value["output_max_streams"] = json!(64);
        let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
        assert!(limits.validate().is_ok());

        for bad in [0, 257] {
            value["output_max_streams"] = json!(bad);
            let limits: super::RuntimeLimits = serde_json::from_value(value.clone()).unwrap();
            assert!(limits.validate().is_err(), "output_max_streams={bad}");
        }
    }

    fn config(root: &Path) -> Value {
        let limits = json!({
            "nats_fetch_batch": 8,
            "nats_fetch_expires_millis": 1000,
            "nats_in_progress_interval_millis": 5000,
            "nats_retry_delay_millis": 60000,
            "dependency_retry_millis": 250,
            "delivery_max_concurrency": 4,
            "delivery_queue_capacity": 8,
            "sync_max_workers": 2,
            "sync_max_in_flight": 4,
            "admission_timeout_millis": 1000,
            "grpc_deadline_millis": 5000,
            "content_timeout_millis": 15000,
            "http_max_connections": 8,
            "http_max_keepalive_connections": 4,
            "output_max_queued_frames": 2,
            "output_max_queued_bytes": 131_072,
            "output_max_sessions": 2,
            "output_ack_timeout_millis": 15000,
            "output_stream_deadline_millis": 300_000,
            "lease_poll_interval_millis": 10000,
            "shutdown_timeout_millis": 30000
        });
        json!({
            "schema_version": RUNTIME_DEPLOY_SCHEMA_VERSION,
            "limits_revision": LIMITS_REVISION,
            "workload_session_id": "session-1",
            "producer_id": "rust-worker-1",
            "consumer_id": "rust-worker-1-consumer",
            "nats_url": "tls://nats.internal:4222",
            "nats_ca_path": root.join("nats-ca.crt"),
            "nats_certificate_path": root.join("nats-worker.crt"),
            "nats_private_key_path": root.join("nats-worker.key"),
            "nats_stream": "ELITEA_RT_V1_AGENT",
            "nats_consumer": "elitea-agent-worker-v1",
            "control_target": "control.internal:9443",
            "output_target": "output.internal:9444",
            "content_origin": "https://content.internal:9445/",
            "platform_origin": "https://platform.internal",
            "ca_path": root.join("ca.pem"),
            "certificate_path": root.join("worker.pem"),
            "private_key_path": root.join("worker-key.pem"),
            "ed25519_keyring_path": root.join("command-keys.json"),
            "spool_root": root.join("spool"),
            "spool_key_path": root.join("spool.key"),
            "agent_checkpoint_connection_path": root.join("agentstate-connection"),
            "limits": limits
        })
    }

    fn write_config(path: &Path, value: &Value) {
        fs::write(path, serde_json::to_vec(value).expect("configuration JSON"))
            .expect("write configuration");
        fs::set_permissions(path, fs::Permissions::from_mode(0o600))
            .expect("configuration permissions");
    }

    #[test]
    fn checkpoint_recovery_requires_explicit_opt_in_and_durable_storage() {
        let root = tempdir().expect("root");
        let mut value = config(root.path());
        let loaded: super::RuntimeDeployConfig =
            serde_json::from_value(value.clone()).expect("config");
        assert!(!loaded.agent_model_checkpoint_recovery);
        value["agent_model_checkpoint_recovery"] = json!(true);
        let loaded: super::RuntimeDeployConfig =
            serde_json::from_value(value.clone()).expect("opt-in");
        assert!(loaded.validate().is_ok());
        value["agent_checkpoint_connection_path"] = Value::Null;
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(value).expect("no storage");
        assert!(loaded.validate().is_err());
    }

    #[test]
    fn governed_context_is_off_unless_the_environment_names_true() {
        for (value, expected) in [
            (None, false),
            (Some(""), false),
            (Some("  "), false),
            (Some("false"), false),
            (Some("0"), false),
            (Some("off"), false),
            (Some("No"), false),
            (Some("true"), true),
            (Some(" TRUE "), true),
            (Some("1"), true),
            (Some("yes"), true),
            (Some("on"), true),
        ] {
            assert_eq!(
                super::parse_governed_context(value).expect("accepted spelling"),
                expected,
                "{value:?}"
            );
        }
        for refused in ["2", "enabled", "truthy", "t"] {
            assert!(super::parse_governed_context(Some(refused)).is_err());
        }
    }

    #[test]
    fn governed_context_is_never_read_from_the_document() {
        let root = tempdir().expect("root");
        let mut value = config(root.path());
        let loaded: super::RuntimeDeployConfig =
            serde_json::from_value(value.clone()).expect("config");
        assert!(!loaded.governed_security_context);
        value["governed_security_context"] = json!(true);
        assert!(serde_json::from_value::<super::RuntimeDeployConfig>(value).is_err());
    }

    #[test]
    fn db_egress_allowlist_parses_valid_entries_and_fails_closed_on_malformed() {
        use std::net::IpAddr;

        for empty in [None, Some(""), Some("   "), Some(" , ")] {
            let parsed = super::parse_db_egress_allowlist(empty).expect("empty allowlist");
            assert!(!parsed.is_configured());
            assert!(parsed.private_permits().is_empty());
        }

        let parsed = super::parse_db_egress_allowlist(Some(
            "10.0.0.0/8, 192.168.1.5:5432, localhost:5432, [fd00::1]:3306,",
        ))
        .expect("valid DB egress allowlist");
        let permits = parsed.private_permits();
        let ip = |text: &str| text.parse::<IpAddr>().expect("ip");
        assert!(permits.admits(ip("10.1.2.3"), 5432));
        assert!(permits.admits(ip("192.168.1.5"), 5432));
        assert!(!permits.admits(ip("192.168.1.5"), 3306));
        assert!(permits.admits(ip("127.0.0.1"), 5432));
        assert!(permits.admits(ip("::1"), 5432));
        assert!(!permits.admits(ip("127.0.0.1"), 3306));
        assert!(permits.admits(ip("fd00::1"), 3306));
        assert!(!permits.admits(ip("fd00::1"), 5432));
        assert!(!permits.admits(ip("172.16.0.1"), 5432));

        for malformed in [
            "https://warehouse.internal",
            "10.0.0.0/33",
            "10.0.0.0/8:5432",
            "db.internal:0",
            "db.internal:70000",
            "a b",
            "*",
            "*:5432",
            "*.",
            "10.0.0.1, bad entry",
        ] {
            assert!(
                super::parse_db_egress_allowlist(Some(malformed)).is_err(),
                "malformed ELITEA_DB_EGRESS_ALLOWLIST must fail closed: {malformed}"
            );
        }

        assert!(
            super::parse_db_egress_allowlist_env(Err(std::env::VarError::NotPresent))
                .expect("absent env defaults empty")
                .private_permits()
                .is_empty()
        );
        assert!(
            super::parse_db_egress_allowlist_env(Err(std::env::VarError::NotUnicode(
                std::ffi::OsString::from("non-utf8"),
            )))
            .is_err(),
            "non-UTF-8 ELITEA_DB_EGRESS_ALLOWLIST must fail closed"
        );
    }

    #[test]
    fn db_egress_allowlist_is_never_read_from_the_document() {
        let root = tempdir().expect("root");
        let mut value = config(root.path());
        let loaded: super::RuntimeDeployConfig =
            serde_json::from_value(value.clone()).expect("config");
        assert!(!loaded.db_egress_allowlist.is_configured());
        value["db_egress_allowlist"] = json!("10.0.0.0/8");
        assert!(serde_json::from_value::<super::RuntimeDeployConfig>(value).is_err());
    }

    #[test]
    fn node_recovery_requires_explicit_opt_in_and_durable_storage() {
        let root = tempdir().expect("root");
        let mut value = config(root.path());
        let loaded: super::RuntimeDeployConfig =
            serde_json::from_value(value.clone()).expect("config");
        assert!(!loaded.agent_node_recovery);
        value["agent_node_recovery"] = json!(true);
        let loaded: super::RuntimeDeployConfig =
            serde_json::from_value(value.clone()).expect("opt-in");
        assert!(loaded.validate().is_ok());
        value["agent_checkpoint_connection_path"] = Value::Null;
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(value).expect("no storage");
        assert!(loaded.validate().is_err());
    }

    #[test]
    fn the_image_generation_model_is_optional_and_bounded() {
        let mut value = config(Path::new("/runtime"));
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(value.clone()).unwrap();
        assert_eq!(loaded.image_generation_model, None);
        assert!(loaded.validate().is_ok());
        value["image_generation_model"] = json!("gpt-image-1");
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(value.clone()).unwrap();
        assert_eq!(
            loaded.image_generation_model.as_deref(),
            Some("gpt-image-1")
        );
        assert!(loaded.validate().is_ok());
        for invalid in [json!(""), json!("a\nb"), json!("m".repeat(257))] {
            value["image_generation_model"] = invalid;
            let loaded: super::RuntimeDeployConfig = serde_json::from_value(value.clone()).unwrap();
            assert!(loaded.validate().is_err());
        }
    }

    #[test]
    fn the_memory_embedding_model_is_optional_bounded_and_needs_a_vector_store() {
        let mut value = config(Path::new("/runtime"));
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(value.clone()).unwrap();
        assert_eq!(loaded.memory_embedding_model, None);
        assert!(loaded.validate().is_ok());
        // A model with no vector store is a misconfiguration, not a quiet no-op.
        value["memory_embedding_model"] = json!("text-embedding-3-small");
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(value.clone()).unwrap();
        assert!(loaded.validate().is_err());
        value["vector_target"] = json!("vector.internal:9470");
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(value.clone()).unwrap();
        assert!(loaded.validate().is_ok());
        for invalid in [json!(""), json!("a\nb"), json!("m".repeat(257))] {
            value["memory_embedding_model"] = invalid;
            let loaded: super::RuntimeDeployConfig = serde_json::from_value(value.clone()).unwrap();
            assert!(loaded.validate().is_err());
        }
    }

    #[test]
    fn sandbox_profiles_are_optional_and_require_bounded_unique_runtime_identity() {
        let base = config(Path::new("/runtime"));
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(base.clone()).unwrap();
        assert_eq!(loaded.sandbox_runtimes, []);
        assert!(loaded.validate().is_ok());
        let profile = json!({
            "language": "python",
            "target": "sandbox.internal:9446",
            "audience": "sandbox-code",
            "image_digest": format!("sha256:{}", "a".repeat(64)),
            "policy_revision": "code-v1",
            "timeout_seconds": 60
        });
        let mut valid = base.clone();
        valid["sandbox_runtimes"] = json!([profile.clone()]);
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(valid.clone()).unwrap();
        assert!(loaded.sandbox_runtimes[0].preparation.is_none());
        assert!(loaded.validate().is_ok());
        for (field, value) in [
            ("target", json!("http://sandbox.internal:9446")),
            ("audience", json!("")),
            ("audience", json!("sandbox other")),
            ("image_digest", json!("runner:latest")),
            ("policy_revision", json!("")),
            ("timeout_seconds", json!(0)),
            ("timeout_seconds", json!(3601)),
        ] {
            let mut invalid = valid.clone();
            invalid["sandbox_runtimes"][0][field] = value;
            let loaded: super::RuntimeDeployConfig = serde_json::from_value(invalid).unwrap();
            assert!(loaded.validate().is_err(), "accepted invalid {field}");
        }
        valid["sandbox_runtimes"] = json!([profile.clone(), profile]);
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(valid).unwrap();
        assert!(
            loaded.validate().is_err(),
            "duplicate language must not select an arbitrary backend"
        );
    }

    /// W3-1 (D2, C4): `code_slots` is optional (default 4), bounded to
    /// 1..=1024, and profiles on one normalised Supervisor target agree.
    #[test]
    fn code_slots_are_bounded_defaulted_and_agree_per_normalised_target() {
        let base = config(Path::new("/runtime"));
        let profile = |language: &str, target: &str| {
            json!({
                "language": language,
                "target": target,
                "audience": format!("sandbox-{language}"),
                "image_digest": format!("sha256:{}", "a".repeat(64)),
                "policy_revision": "code-v1",
                "timeout_seconds": 60
            })
        };
        let load = |runtimes: serde_json::Value| {
            let mut value = base.clone();
            value["sandbox_runtimes"] = runtimes;
            serde_json::from_value::<super::RuntimeDeployConfig>(value)
                .map_err(|_| "unparsed")
                .and_then(|loaded| loaded.validate().map_err(|_| "refused"))
        };
        let defaulted = load(json!([profile("python", "sandbox.internal:9446")])).unwrap();
        assert_eq!(defaulted.sandbox_runtimes[0].code_slots, None);
        assert_eq!(defaulted.sandbox_runtimes[0].effective_code_slots(), 4);
        for (slots, accepted) in [(0, false), (1, true), (1024, true), (1025, false)] {
            let mut entry = profile("python", "sandbox.internal:9446");
            entry["code_slots"] = json!(slots);
            assert_eq!(load(json!([entry])).is_ok(), accepted, "code_slots {slots}");
        }
        for bad in [json!(-1), json!("4"), json!(4.5)] {
            let mut entry = profile("python", "sandbox.internal:9446");
            entry["code_slots"] = bad.clone();
            assert!(load(json!([entry])).is_err(), "code_slots {bad}");
        }
        // Unknown keys stay refused (a misspelt setting never silently defaults).
        let mut misspelt = profile("python", "sandbox.internal:9446");
        misspelt["code_slot"] = json!(2);
        assert_eq!(load(json!([misspelt])).unwrap_err(), "unparsed");
        // javascript and typescript share one Supervisor, spelt two ways.
        let mut javascript = profile("javascript", "Sandbox.Internal.:9450");
        let mut typescript = profile("typescript", "sandbox.internal:9450");
        javascript["code_slots"] = json!(2);
        typescript["code_slots"] = json!(2);
        assert!(load(json!([javascript.clone(), typescript.clone()])).is_ok());
        typescript["code_slots"] = json!(3);
        assert_eq!(
            load(json!([javascript.clone(), typescript.clone()])).unwrap_err(),
            "refused"
        );
        // Absent is the default 4, which disagrees with an explicit 2.
        typescript.as_object_mut().unwrap().remove("code_slots");
        assert_eq!(
            load(json!([javascript.clone(), typescript])).unwrap_err(),
            "refused"
        );
        // Different Supervisors are independent.
        let rust = profile("rust", "sandbox.internal:9447");
        assert!(load(json!([javascript, rust])).is_ok());
        let mut values = base;
        let mut javascript = profile("javascript", "SANDBOX.internal:9450");
        javascript["code_slots"] = json!(2);
        let mut typescript = profile("typescript", "sandbox.internal.:9450");
        typescript["code_slots"] = json!(5);
        values["sandbox_runtimes"] = json!([javascript, typescript]);
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(values).unwrap();
        assert_eq!(
            loaded.validate().unwrap_err().to_string(),
            "sandbox_runtimes that share one Supervisor target must set the same code_slots"
        );
    }

    #[test]
    fn code_slot_targets_are_normalised_like_the_client_dials_them() {
        for (target, key) in [
            ("sandbox.internal:9446", "sandbox.internal:9446"),
            ("Sandbox.INTERNAL:9446", "sandbox.internal:9446"),
            ("sandbox.internal.:9446", "sandbox.internal:9446"),
            ("sandbox.internal", "sandbox.internal:443"),
            ("sandbox.internal:443", "sandbox.internal:443"),
            ("10.0.0.7:9450", "10.0.0.7:9450"),
            ("[::1]:9450", "[::1]:9450"),
        ] {
            assert_eq!(super::code_slot_target(target).unwrap(), key, "{target}");
        }
        for invalid in [
            "",
            "https://sandbox.internal:9446",
            "sandbox/internal",
            ":9446",
        ] {
            assert!(super::code_slot_target(invalid).is_err(), "{invalid}");
        }
    }

    #[test]
    fn compiled_snapshot_settings_are_explicit_and_rust_only() {
        let mut value = config(Path::new("/runtime"));
        value["sandbox_runtimes"] = json!([{
            "language":"rust","target":"sandbox.internal:9447","audience":"sandbox-rust",
            "image_digest":format!("sha256:{}", "a".repeat(64)),"policy_revision":"rust-v1","timeout_seconds":30
        }]);
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(value.clone()).unwrap();
        assert!(loaded.sandbox_runtimes[0].compiled_snapshot.is_none());
        assert!(loaded.validate().is_ok());
        value["sandbox_runtimes"][0]["compiled_snapshot"] = json!({
            "profiles_file":"/runtime/compiled-profiles.json","profiles_sha256":"a".repeat(64),"dependency_bundle_sha256":""
        });
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(value.clone()).unwrap();
        assert!(loaded.validate().is_ok());
        for (field, bad) in [
            ("language", json!("python")),
            (
                "compiled_snapshot",
                json!({"profiles_file":"/runtime/compiled-profiles.json"}),
            ),
            ("compiled_snapshot", serde_json::Value::Null),
        ] {
            let mut invalid = value.clone();
            invalid["sandbox_runtimes"][0][field] = bad;
            assert!(
                serde_json::from_value::<super::RuntimeDeployConfig>(invalid)
                    .map_err(|_| ())
                    .and_then(|config| config.validate().map_err(|_| ()))
                    .is_err()
            );
        }
        value["sandbox_runtimes"][0]["compiled_snapshot"]["profiles_sha256"] =
            json!("A".repeat(64));
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(value).unwrap();
        assert!(loaded.validate().is_err());
    }

    #[test]
    fn python_preparation_is_optional_bounded_and_python_only() {
        let mut enabled = config(Path::new("/runtime"));
        enabled["sandbox_runtimes"] = json!([{
            "language": "python",
            "target": "sandbox.internal:9446",
            "audience": "sandbox-code",
            "image_digest": format!("sha256:{}", "a".repeat(64)),
            "policy_revision": "code-v1",
            "timeout_seconds": 60,
            "preparation": {
                "target": "preparation.internal:9446",
                "audience": "sandbox-preparation",
                "image_digest": format!("sha256:{}", "b".repeat(64)),
                "policy_revision": "python-preparation-v1",
                "timeout_seconds": 120
            }
        }]);
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(enabled.clone()).unwrap();
        assert!(loaded.sandbox_runtimes[0].preparation.is_some());
        assert!(loaded.validate().is_ok());
        for (field, value) in [
            ("target", json!("http://preparation.internal:9446")),
            ("audience", json!("")),
            ("audience", json!("sandbox other")),
            ("image_digest", json!("runner:latest")),
            ("policy_revision", json!("")),
            ("timeout_seconds", json!(0)),
            ("timeout_seconds", json!(3601)),
        ] {
            let mut invalid = enabled.clone();
            invalid["sandbox_runtimes"][0]["preparation"][field] = value;
            let loaded: super::RuntimeDeployConfig = serde_json::from_value(invalid).unwrap();
            assert!(
                loaded.validate().is_err(),
                "accepted invalid preparation {field}"
            );
        }
        for language in ["javascript", "typescript", "rust"] {
            let mut invalid = enabled.clone();
            invalid["sandbox_runtimes"][0]["language"] = json!(language);
            let loaded: super::RuntimeDeployConfig = serde_json::from_value(invalid).unwrap();
            assert!(loaded.validate().is_err());
        }
        let mut ambiguous = enabled.clone();
        ambiguous["sandbox_runtimes"][0]["preparation"]["audience"] = json!("sandbox-code");
        let loaded: super::RuntimeDeployConfig = serde_json::from_value(ambiguous).unwrap();
        assert!(
            loaded.validate().is_err(),
            "one audience cannot select different Stop targets"
        );
        enabled["sandbox_runtimes"][0]["preparation"]["package_list"] = json!(["anything"]);
        assert!(serde_json::from_value::<super::RuntimeDeployConfig>(enabled).is_err());
    }

    #[test]
    fn native_python_preparation_allows_optional_platform_while_pyodide_and_native_do_not() {
        let profile = |language: &str, policy: &str, platform: Option<serde_json::Value>| {
            let mut value = config(Path::new("/runtime"));
            let mut prep = json!({
                "target": "preparation.internal:9446",
                "audience": "sandbox-preparation",
                "image_digest": format!("sha256:{}", "b".repeat(64)),
                "policy_revision": policy,
                "timeout_seconds": 60
            });
            if let Some(p) = platform {
                prep["native_platform"] = p;
            }
            value["sandbox_runtimes"] = json!([{
                "language": language,
                "target": "sandbox.internal:9446",
                "audience": "sandbox-code",
                "image_digest": format!("sha256:{}", "a".repeat(64)),
                "policy_revision": "code-v1",
                "timeout_seconds": 60,
                "preparation": prep
            }]);
            serde_json::from_value::<super::RuntimeDeployConfig>(value)
                .unwrap()
                .validate()
        };
        let arm64 = json!({"os": "linux", "arch": "arm64", "abi": "gnu"});
        assert!(profile("python", "python-native-preparation-v1", None).is_ok());
        assert!(
            profile(
                "python",
                "python-native-preparation-v1",
                Some(arm64.clone())
            )
            .is_ok()
        );
        assert!(profile("python", "python-preparation-v1", None).is_ok());
        assert!(profile("python", "python-preparation-v1", Some(arm64.clone())).is_err());
        for lang in ["javascript", "typescript", "rust"] {
            assert!(profile(lang, "native-prep-v1", None).is_err(), "{lang}");
            assert!(
                profile(lang, "native-prep-v1", Some(arm64.clone())).is_ok(),
                "{lang}"
            );
        }
    }

    #[test]
    fn strict_file_config_normalizes_origins_and_retains_fixed_limits() {
        let root = tempdir().expect("temporary directory");
        let root_path = root
            .path()
            .canonicalize()
            .expect("canonical temporary root");
        let path = root_path.join("runtime.json");
        write_config(&path, &config(&root_path));

        let loaded = load_deploy_config(&path).expect("valid runtime configuration");

        assert_eq!(loaded.content_origin, "https://content.internal:9445");
        assert_eq!(loaded.limits.max_transport_message_bytes(), 64 * 1024);
        assert_eq!(loaded.limits.max_transport_payload_bytes(), 48 * 1024);
        assert_eq!(loaded.nats_stream, "ELITEA_RT_V1_AGENT");
        assert_eq!(loaded.limits.nats_in_progress_interval_millis, 5_000);
        assert_eq!(loaded.limits.content_max_body_bytes(), 8 * 1024 * 1024);
        assert_eq!(loaded.limits.grpc_max_request_bytes(), 64 * 1024);
        assert_eq!(loaded.limits.grpc_max_response_bytes(), 80 * 1024);
        assert_eq!(loaded.limits.output_max_frame_bytes(), 64 * 1024);
    }

    #[test]
    fn the_public_base_url_is_an_optional_http_origin() {
        let root = tempdir().expect("temporary directory");
        let root_path = root.path().canonicalize().expect("canonical root");
        let path = root_path.join("runtime.json");
        // Absent: links are root-relative.
        write_config(&path, &config(&root_path));
        assert_eq!(load_deploy_config(&path).unwrap().public_base_url, None);
        for (given, canonical) in [
            ("https://elitea.example.com", "https://elitea.example.com"),
            ("https://elitea.example.com/", "https://elitea.example.com"),
            ("http://localhost:8082", "http://localhost:8082"),
        ] {
            let mut value = config(&root_path);
            value["public_base_url"] = json!(given);
            write_config(&path, &value);
            assert_eq!(
                load_deploy_config(&path)
                    .unwrap()
                    .public_base_url
                    .as_deref(),
                Some(canonical)
            );
        }
        for bad in [
            "ftp://x.example",
            "https://user@x.example",
            "https://x.example/app",
            "https://x.example?q=1",
            "not a url",
        ] {
            let mut value = config(&root_path);
            value["public_base_url"] = json!(bad);
            write_config(&path, &value);
            assert!(load_deploy_config(&path).is_err(), "{bad}");
        }
    }

    #[test]
    fn unknown_fields_credentials_and_malformed_transport_profiles_fail_closed() {
        let root = tempdir().expect("temporary directory");
        let root_path = root
            .path()
            .canonicalize()
            .expect("canonical temporary root");
        let path = root_path.join("runtime.json");
        let cases = [
            ("nats_password", json!("must-not-be-inline")),
            ("redis_url", json!("rediss://worker@redis.internal:6379/0")),
            ("redis_stream", json!("commands.v1.agent.shared.1.0")),
            ("nats_url", json!("nats://nats.internal:4222")),
            ("nats_url", json!("tls://worker:secret@nats.internal:4222")),
            ("nats_url", json!("tls://token@nats.internal:4222")),
            ("nats_url", json!("rediss://worker@redis.internal:6379/0")),
            ("nats_ca_path", Value::Null),
            ("nats_private_key_path", json!("relative.key")),
            ("nats_stream", json!("ELITEA_RT_V1_INDEX")),
            ("nats_consumer", json!("elitea-rust-workers")),
            ("control_target", json!("https://control.internal:9443")),
            ("content_origin", json!("https://content.internal/path")),
        ];
        for (field, value) in cases {
            let mut document = config(&root_path);
            document[field] = value;
            write_config(&path, &document);
            assert!(
                matches!(
                    load_deploy_config(&path),
                    Err(RuntimeConfigError::InvalidConfiguration(_))
                ),
                "accepted {field}"
            );
        }
    }

    #[test]
    fn plaintext_nats_is_admitted_only_without_any_tls_material() {
        let root = tempdir().expect("temporary directory");
        let root_path = root
            .path()
            .canonicalize()
            .expect("canonical temporary root");
        let path = root_path.join("runtime.json");
        let mut document = config(&root_path);
        document["nats_url"] = json!("nats://nats:4222");
        let object = document.as_object_mut().expect("config object");
        for field in [
            "nats_ca_path",
            "nats_certificate_path",
            "nats_private_key_path",
        ] {
            object.remove(field);
        }
        write_config(&path, &document);
        let loaded = load_deploy_config(&path).expect("compose profile");
        assert!(loaded.nats_ca_path.is_none());
        document["nats_url"] = json!("tls://nats:4222");
        write_config(&path, &document);
        assert!(load_deploy_config(&path).is_err(), "tls:// needs material");
        document["nats_url"] = json!("nats://nats:4222");
        document["nats_ca_path"] = json!(root_path.join("ca.crt"));
        write_config(&path, &document);
        assert!(load_deploy_config(&path).is_err(), "partial material");
    }

    #[test]
    fn related_lifecycle_and_queue_limits_are_validated_together() {
        let root = tempdir().expect("temporary directory");
        let root_path = root
            .path()
            .canonicalize()
            .expect("canonical temporary root");
        let path = root_path.join("runtime.json");
        for (field, value) in [
            ("delivery_queue_capacity", 3),
            ("sync_max_in_flight", 1),
            ("nats_fetch_batch", 0),
            ("nats_fetch_batch", 65),
            ("nats_fetch_expires_millis", 99),
            ("nats_fetch_expires_millis", 30_001),
            ("nats_in_progress_interval_millis", 999),
            ("nats_in_progress_interval_millis", 15_001),
            ("nats_retry_delay_millis", 999),
            ("nats_retry_delay_millis", 300_001),
            ("lease_poll_interval_millis", 10_001),
            ("output_max_queued_bytes", 65_535),
        ] {
            let mut document = config(&root_path);
            document["limits"][field] = json!(value);
            write_config(&path, &document);
            assert!(matches!(
                load_deploy_config(&path),
                Err(RuntimeConfigError::InvalidConfiguration(_))
            ));
        }
    }

    #[test]
    fn file_and_directory_boundaries_reject_symlinks_and_open_permissions() {
        let root = tempdir().expect("temporary directory");
        let root_path = root
            .path()
            .canonicalize()
            .expect("canonical temporary root");
        let private = root_path.join("private");
        fs::write(&private, b"secret").expect("write private fixture");
        fs::set_permissions(&private, fs::Permissions::from_mode(0o640))
            .expect("private permissions");
        assert!(read_regular_file(&private, 64, true, "private fixture").is_err());

        fs::set_permissions(&private, fs::Permissions::from_mode(0o600))
            .expect("private permissions");
        let linked = root_path.join("linked");
        std::os::unix::fs::symlink(&private, &linked).expect("symlink fixture");
        assert!(read_regular_file(&linked, 64, true, "private fixture").is_err());

        let directory = root_path.join("spool");
        fs::create_dir(&directory).expect("spool directory");
        fs::set_permissions(&directory, fs::Permissions::from_mode(0o700))
            .expect("spool permissions");
        assert_eq!(
            validate_private_directory(&directory, "spool fixture")
                .expect("private spool directory"),
            directory
        );
        fs::set_permissions(&directory, fs::Permissions::from_mode(0o750))
            .expect("unsafe spool permissions");
        assert!(validate_private_directory(&directory, "spool fixture").is_err());
    }
}

#[cfg(test)]
#[path = "config_code_platform_tests.rs"]
mod code_platform_tests;
