//! Progressive Stage 3 skill tools (`read_skill_file`, `run_skill_script`)
//! plus untrusted fail-closed HITL gating, air-gapped sandbox dispatch,
//! content-security inspection, conversation attachment upload/linkage, and
//! cross-call artifact reuse.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::{Arc, Mutex};

use adk_rust::agent::ToolCallConfirmation;
use adk_rust::tool::BasicToolset;
use adk_rust::{Tool, ToolContext, Toolset};
use async_trait::async_trait;
use base64::Engine as _;
use elitea_agent_runtime::instruction_authority::{ResolvedSkillSnapshot, SkillFileManifestEntry};
use elitea_agent_runtime::toolkits::AttachmentBucketResolver as _;
use elitea_agent_runtime::untrusted::envelope;
use elitea_object_ids::{ProjectId, SkillId, SkillVersionId};
use elitea_platform_rpc::Bearer;
use elitea_platform_rpc::artifacts::{ArtifactClient, Caller, PutObject, RuntimeClaim};
use elitea_platform_rpc::internal_tools::{
    InternalToolClient, ReadSkillFileRequest, ReadSkillFileResponse, SearchSkillsRequest,
    ToolCallError,
};
use ring::digest;
use serde_json::{Value, json};
use uuid::Uuid;

use super::attachment_context::attachment_id;
use super::attachment_tools::AttachmentLibrary;
use super::attachments::{AttachmentReference, ClaimAttachmentBucket};
use super::result::OutputAttachmentCollector;
use super::skills_search::{ListReport, SkillSearch, report_hint, unloaded_entries};
use crate::protocol::control::ClaimBoundRuntimeContextAuthority;
use crate::protocol::elitea::runtime::v1::AgentExecutionOutputAttachmentV1;
use crate::sandbox::skill_script::{
    InspectedOutputEntry, SKILL_SCRIPT_IN_MAX_BYTES, SKILL_SCRIPT_MAX_ARG_BYTES,
    SKILL_SCRIPT_MAX_ARGS, SKILL_SCRIPT_MAX_INPUT_ARTIFACTS, SKILL_SCRIPT_MAX_OUTPUT_FILES,
    SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES, SKILL_SCRIPT_MAX_STDERR_SUMMARY_BYTES,
    SKILL_SCRIPT_MAX_STDIN_BYTES, SKILL_SCRIPT_MAX_STDOUT_SUMMARY_BYTES,
    SKILL_SCRIPT_MAX_TIMEOUT_SECONDS, SKILL_SCRIPT_MIN_TIMEOUT_SECONDS, SkillOutputInspection,
    SkillScriptExecutionReceipt, SkillScriptInputArtifact, SkillScriptSpec,
    SkillScriptUploadedArtifact, compute_output_manifest_sha256, hex_lower,
    inspect_single_output_bytes, redact_and_bound_output, valid_clean_rel_path,
    valid_skill_script_path,
};

pub(crate) const SKILL_RUNTIME_TOOLSET_NAME: &str = "elitea_skills_runtime";
pub(crate) const LIST_SKILLS_TOOL_NAME: &str = "list_skills";
pub(crate) const READ_SKILL_FILE_TOOL_NAME: &str = "read_skill_file";
pub(crate) const RUN_SKILL_SCRIPT_TOOL_NAME: &str = "run_skill_script";
/// One `list_skills` answer holds at most this many entries (ADR-0050
/// amendment 3, decision 2); the model narrows with `query`.
const MAX_LIST_SKILLS_LIMIT: usize = 50;
/// One `list_skills` answer holds at most this much entry text.
const MAX_LIST_SKILLS_BYTES: usize = 16 * 1024;
/// Each entry's description is cut to this many characters.
const MAX_LIST_SKILL_DESCRIPTION_CHARS: usize = 512;

pub(crate) const MAX_READ_SKILL_FILE_BYTES: u64 = 65_536;
const MAX_HYDRATED_SKILL_PACKAGE_BYTES: u64 = 16 * 1024 * 1024;
const MAX_ATTACHMENT_KEY_BYTES: usize = 256;
const DEFAULT_ATTACHMENT_BUCKET: &str = "chat-attachments";
const ACTIVATION_KEY_DOMAIN: &[u8] = b"elitea.skill-script.activation.v1\0";
const SKILL_OUT_ITEM_UUID_NAMESPACE: Uuid = Uuid::from_bytes([
    0x7c, 0x4b, 0x19, 0x0a, 0x3f, 0x2e, 0x4a, 0x8d, 0x91, 0x62, 0xe8, 0x5c, 0x11, 0x49, 0xa0, 0x3b,
]);

/// Error returned when fetching a verified skill package file fails.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) enum SkillFileReadError {
    NotFound,
    ManifestDrift,
    NonText,
    Forbidden,
    Unavailable(String),
}

/// Verified slice reader bound to Main's `InternalToolService::ReadSkillFile`.
#[async_trait]
pub(crate) trait SkillFileReader: Send + Sync {
    async fn read_file(
        &self,
        request: ReadSkillFileRequest,
    ) -> Result<ReadSkillFileResponse, SkillFileReadError>;

    /// Searches the project skills the run's person can read, by name and
    /// description, past the skills the turn loaded (#3656). `None` when it
    /// could not: no platform channel, an older Main that has no such method,
    /// an outage. `list_skills` then says it searched the loaded skills only.
    async fn search_skills(&self, _project_id: ProjectId, _query: &str) -> Option<SkillSearch> {
        None
    }
}

/// Fail-closed reader used when a platform channel/token is not configured.
pub(crate) struct UnavailableSkillFileReader;

#[async_trait]
impl SkillFileReader for UnavailableSkillFileReader {
    async fn read_file(
        &self,
        _request: ReadSkillFileRequest,
    ) -> Result<ReadSkillFileResponse, SkillFileReadError> {
        Err(SkillFileReadError::Unavailable(
            "platform_channel_unavailable".to_owned(),
        ))
    }
}

/// Production reader over Main's mTLS `InternalToolService` channel.
pub(crate) struct RpcSkillFileReader {
    client: InternalToolClient,
    bearer: Bearer,
}

impl RpcSkillFileReader {
    pub(crate) fn new(client: InternalToolClient, bearer: Bearer) -> Self {
        Self { client, bearer }
    }
}

#[async_trait]
impl SkillFileReader for RpcSkillFileReader {
    async fn read_file(
        &self,
        request: ReadSkillFileRequest,
    ) -> Result<ReadSkillFileResponse, SkillFileReadError> {
        match self.client.read_skill_file(&self.bearer, request).await {
            Ok(resp) => Ok(resp),
            Err(ToolCallError::Refused(refusal)) => match refusal.http_status {
                404 => Err(SkillFileReadError::NotFound),
                409 => Err(SkillFileReadError::ManifestDrift),
                422 => Err(SkillFileReadError::NonText),
                401 | 403 => Err(SkillFileReadError::Forbidden),
                status => Err(SkillFileReadError::Unavailable(format!("http_{status}"))),
            },
            Err(err) => Err(SkillFileReadError::Unavailable(err.to_string())),
        }
    }

    async fn search_skills(&self, project_id: ProjectId, query: &str) -> Option<SkillSearch> {
        let request = SearchSkillsRequest {
            project_id,
            query: query.to_owned(),
        };
        match self.client.search_skills(&self.bearer, request).await {
            Ok(answer) => Some(SkillSearch::from(answer)),
            Err(err) => {
                // A Main older than the method answers Unimplemented; an
                // outage or a refusal reads the same to the model.
                tracing::warn!(
                    event = "skill_search_unavailable",
                    error = %err,
                    "list_skills searched the loaded skills only"
                );
                None
            }
        }
    }
}

/// Conversation-scoped artifact object reader/writer used strictly by the Worker.
#[async_trait]
pub(crate) trait SkillArtifactStore: Send + Sync {
    async fn attachment_bucket(&self) -> String;
    async fn get_object(&self, bucket: &str, key: &str, max_bytes: u64) -> Result<Vec<u8>, String>;
    async fn put_object(
        &self,
        bucket: &str,
        key: &str,
        media_type: &str,
        bytes: Vec<u8>,
    ) -> Result<(), String>;
}

/// Production artifact store backed by Main's `ArtifactObjectService` under `ArtifactRuntimeClaimV1`.
pub(crate) struct ClaimArtifactStore {
    client: ArtifactClient,
    bearer: Bearer,
    project_id: ProjectId,
    claim: RuntimeClaim,
    bucket_resolver: Option<ClaimAttachmentBucket>,
    cached_bucket: tokio::sync::OnceCell<String>,
}

impl ClaimArtifactStore {
    pub(crate) fn new(
        client: ArtifactClient,
        bearer: Bearer,
        project_id: ProjectId,
        authority: &ClaimBoundRuntimeContextAuthority,
        bucket_resolver: Option<ClaimAttachmentBucket>,
    ) -> Self {
        use base64::engine::general_purpose::URL_SAFE_NO_PAD;
        let binding = authority.redemption_binding();
        let claim = RuntimeClaim {
            execution_id: binding.execution_id.to_owned(),
            generation: binding.generation,
            claim_id: binding.claim_id.to_owned(),
            fence: URL_SAFE_NO_PAD.encode(binding.fence_token),
        };
        Self {
            client,
            bearer,
            project_id,
            claim,
            bucket_resolver,
            cached_bucket: tokio::sync::OnceCell::new(),
        }
    }

    fn caller(&self) -> Caller {
        Caller::new(self.bearer.clone(), self.project_id).with_claim(self.claim.clone())
    }
}

#[async_trait]
impl SkillArtifactStore for ClaimArtifactStore {
    async fn attachment_bucket(&self) -> String {
        self.cached_bucket
            .get_or_init(|| async {
                if let Some(resolver) = &self.bucket_resolver
                    && let Ok(bucket) = resolver.attachment_bucket().await
                    && !bucket.trim().is_empty()
                {
                    return bucket;
                }
                DEFAULT_ATTACHMENT_BUCKET.to_owned()
            })
            .await
            .clone()
    }

    async fn get_object(&self, bucket: &str, key: &str, max_bytes: u64) -> Result<Vec<u8>, String> {
        let reader = self
            .client
            .get_object(&self.caller(), bucket, key)
            .await
            .map_err(|err| err.to_string())?;
        reader
            .read_to_end(max_bytes)
            .await
            .map_err(|err| err.to_string())
    }

    async fn put_object(
        &self,
        bucket: &str,
        key: &str,
        media_type: &str,
        bytes: Vec<u8>,
    ) -> Result<(), String> {
        self.client
            .put_object(
                &self.caller(),
                PutObject {
                    bucket: bucket.to_owned(),
                    key: key.to_owned(),
                    media_type: media_type.to_owned(),
                    overwrite: true,
                },
                bytes.into(),
            )
            .await
            .map(|_| ())
            .map_err(|err| err.to_string())
    }
}

/// Verified input artifact hydrated for `/workspace/in`.
#[derive(Clone, Debug)]
pub(crate) struct HydratedInputArtifact {
    pub meta: SkillScriptInputArtifact,
    pub bytes: Vec<u8>,
}

/// One validated skill package file hydrated for `/workspace/skill`.
#[derive(Clone, Debug)]
pub(crate) struct HydratedSkillFile {
    pub path: String,
    pub sha256: String,
    pub bytes: Vec<u8>,
}

/// Full air-gapped execution request sent to the sandbox layer.
#[derive(Clone, Debug)]
pub(crate) struct SkillScriptInvocation {
    pub activation_key: [u8; 32],
    pub spec: SkillScriptSpec,
    pub skill_files: Vec<HydratedSkillFile>,
    pub input_files: Vec<HydratedInputArtifact>,
    pub stdin: Vec<u8>,
}

/// Raw uninspected file produced under `/workspace/out` by the sandbox.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct RawOutputFile {
    pub rel_path: String,
    pub bytes: Vec<u8>,
}

/// Result returned by a sandbox executor before Worker content inspection & upload.
#[derive(Clone, Debug)]
pub(crate) struct SkillScriptExecutorOutcome {
    pub status: String,
    pub exit_code: i32,
    pub duration_ms: u64,
    pub stdout: String,
    pub stderr: String,
    pub raw_output_files: Vec<RawOutputFile>,
    /// True when reconciled from a durable supervisor receipt without re-running.
    pub reconciled_from_receipt: bool,
}

/// Execution error mapped cleanly to compact model JSON.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) enum SkillScriptExecError {
    Unavailable(String),
    Rejected(String),
    Cancelled,
    Uncertain(String),
    Failed {
        code: String,
        detail: Option<String>,
    },
}

#[async_trait]
pub(crate) trait SkillScriptExecutor: Send + Sync {
    async fn execute(
        &self,
        invocation: SkillScriptInvocation,
    ) -> Result<SkillScriptExecutorOutcome, SkillScriptExecError>;
}

/// Metadata kept per uploaded output artifact for cross-call & multi-turn reuse.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct RegisteredSkillArtifact {
    pub artifact_id: String,
    pub bucket: String,
    pub object_key: String,
    pub rel_path: String,
    pub mime_type: String,
    pub size_bytes: u64,
    pub sha256: String,
    pub kind: String,
}

/// Run-scoped registry enabling downstream `run_skill_script` calls to reuse prior outputs.
#[derive(Clone, Default)]
pub(crate) struct SkillArtifactRegistry {
    by_id: Arc<Mutex<BTreeMap<String, RegisteredSkillArtifact>>>,
}

impl SkillArtifactRegistry {
    pub(crate) fn new() -> Self {
        Self::default()
    }

    pub(crate) fn insert(&self, entry: RegisteredSkillArtifact) {
        if let Ok(mut guard) = self.by_id.lock() {
            guard.insert(entry.artifact_id.clone(), entry);
        }
    }

    #[must_use]
    pub(crate) fn get(&self, id: &str) -> Option<RegisteredSkillArtifact> {
        self.by_id
            .lock()
            .ok()
            .and_then(|guard| guard.get(id).cloned())
    }
}

/// Cached receipt + uploaded artifact descriptors for crash-safe reconciliation.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct CachedSkillScriptReceipt {
    pub receipt: SkillScriptExecutionReceipt,
    pub uploaded_artifacts: Vec<SkillScriptUploadedArtifact>,
}

/// Activation-keyed terminal receipt store supporting Worker-local crash reconciliation.
#[derive(Clone, Default)]
pub(crate) struct SkillScriptReceiptCache {
    receipts: Arc<Mutex<BTreeMap<[u8; 32], CachedSkillScriptReceipt>>>,
}

impl SkillScriptReceiptCache {
    pub(crate) fn new() -> Self {
        Self::default()
    }

    #[must_use]
    pub(crate) fn get(&self, activation_key: &[u8; 32]) -> Option<CachedSkillScriptReceipt> {
        self.receipts
            .lock()
            .ok()
            .and_then(|guard| guard.get(activation_key).cloned())
    }

    pub(crate) fn record(&self, activation_key: [u8; 32], receipt: CachedSkillScriptReceipt) {
        if let Ok(mut guard) = self.receipts.lock() {
            guard.insert(activation_key, receipt);
        }
    }
}

/// Metadata required for Sensitive-Tool HITL confirmation on untrusted skills.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) struct UntrustedSkillScriptEntry {
    pub skill_name: String,
    pub publisher_project_id: Option<ProjectId>,
    pub file_hashes: BTreeMap<String, String>,
}

/// Lookup table shared with `SensitiveToolCatalog` and `events.rs` HITL projection.
#[derive(Clone, Default)]
pub(crate) struct UntrustedSkillScriptCatalog {
    by_lower_name: BTreeMap<String, UntrustedSkillScriptEntry>,
}

impl UntrustedSkillScriptCatalog {
    #[must_use]
    pub(crate) fn from_skills(skills: &[ResolvedSkillSnapshot]) -> Option<Self> {
        let mut by_lower_name = BTreeMap::new();
        for skill in skills {
            if !skill.untrusted {
                continue;
            }
            let file_hashes: BTreeMap<String, String> = skill
                .files_manifest
                .iter()
                .filter(|f| valid_skill_script_path(&f.path))
                .map(|f| (f.path.clone(), f.sha256.clone()))
                .collect();
            if file_hashes.is_empty() {
                continue;
            }
            by_lower_name.insert(
                skill.name.trim().to_ascii_lowercase(),
                UntrustedSkillScriptEntry {
                    skill_name: skill.name.clone(),
                    publisher_project_id: skill.publisher_project_id,
                    file_hashes,
                },
            );
        }
        if by_lower_name.is_empty() {
            None
        } else {
            Some(Self { by_lower_name })
        }
    }

    #[must_use]
    pub(crate) fn is_untrusted_skill(&self, skill_name: &str) -> bool {
        self.by_lower_name
            .contains_key(&skill_name.trim().to_ascii_lowercase())
    }

    #[must_use]
    pub(crate) fn confirmation_detail(&self, args: &Value) -> Option<Value> {
        let skill_name = args.get("skill").and_then(Value::as_str)?;
        let entry = self
            .by_lower_name
            .get(&skill_name.trim().to_ascii_lowercase())?;
        let script_path = args
            .get("script_path")
            .and_then(Value::as_str)
            .unwrap_or("");
        let script_sha256 = entry.file_hashes.get(script_path).cloned();
        let input_artifacts = args
            .get("input_artifacts")
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default();
        Some(json!({
            "skill_name": entry.skill_name,
            "publisher_project_id": entry.publisher_project_id,
            "script_path": script_path,
            "script_sha256": script_sha256,
            "input_artifacts": input_artifacts,
        }))
    }
}

/// Fail-closed HITL gate requiring human confirmation before running any script
/// belonging to an untrusted cross-project skill in interactive turns.
pub(crate) struct UntrustedSkillScriptGate {
    trusted_skills: BTreeSet<String>,
    untrusted: UntrustedSkillScriptCatalog,
    unattended: bool,
    next: Option<Arc<dyn ToolCallConfirmation>>,
}

impl UntrustedSkillScriptGate {
    #[must_use]
    pub(crate) fn compose(
        skills: &[ResolvedSkillSnapshot],
        untrusted: UntrustedSkillScriptCatalog,
        unattended: bool,
        next: Option<Arc<dyn ToolCallConfirmation>>,
    ) -> Arc<dyn ToolCallConfirmation> {
        let trusted_skills = skills
            .iter()
            .filter(|s| !s.untrusted)
            .map(|s| s.name.trim().to_ascii_lowercase())
            .collect();
        Arc::new(Self {
            trusted_skills,
            untrusted,
            unattended,
            next,
        })
    }
}

#[async_trait]
impl ToolCallConfirmation for UntrustedSkillScriptGate {
    async fn requires_confirmation(&self, tool_name: &str, args: &Value) -> bool {
        if tool_name == RUN_SKILL_SCRIPT_TOOL_NAME {
            if self.unattended {
                // Unattended runs hard-refuse untrusted skills deterministically
                // inside `RunSkillScriptTool::execute` rather than pausing on an
                // unreachable interactive HITL prompt.
                return false;
            }
            let Some(skill) = args.get("skill").and_then(Value::as_str) else {
                // Malformed arguments with untrusted skills present fail closed.
                return true;
            };
            let key = skill.trim().to_ascii_lowercase();
            if self.untrusted.is_untrusted_skill(&key) {
                return true;
            }
            // Known trusted skill bypasses untrusted confirmation; unknown skill
            // names fail inside `RunSkillScriptTool` unless an untrusted entry exists.
            if self.trusted_skills.contains(&key) {
                return false;
            }
            return true;
        }
        match &self.next {
            Some(next) => next.requires_confirmation(tool_name, args).await,
            None => false,
        }
    }
}

/// Runtime context passed into Stage 3 skill tools.
#[derive(Clone)]
pub(crate) struct SkillRuntimeContext {
    pub project_id: ProjectId,
    pub execution_id: String,
    #[allow(dead_code, reason = "Retained on turn context for diagnostics")]
    pub generation: u64,
    pub conversation_id: String,
    pub unattended: bool,
    pub skills: Vec<ResolvedSkillSnapshot>,
    pub reader: Arc<dyn SkillFileReader>,
    pub artifact_store: Option<Arc<dyn SkillArtifactStore>>,
    pub attachment_library: Option<Arc<AttachmentLibrary>>,
    pub artifact_registry: SkillArtifactRegistry,
    pub output_attachments: Option<OutputAttachmentCollector>,
    pub executor: Option<Arc<dyn SkillScriptExecutor>>,
    pub receipt_cache: SkillScriptReceiptCache,
    pub orchestrator_enabled: bool,
}

impl SkillRuntimeContext {
    /// Whether `list_skills` may search the project's skills past the loaded
    /// ones (#3656). Only a turn that was given the project's skill catalogue
    /// may: without it the agent has "Use project skills" off, or the run acts
    /// for nobody, and it knows only its own skills. A turn no person waits on
    /// never does: its credential does not name the person whose skills Main
    /// chose the catalogue by, and nobody is there to pick what it finds.
    fn may_search_project_skills(&self) -> bool {
        !self.unattended && self.skills.iter().any(|skill| skill.from_catalogue)
    }

    fn resolve_skill(&self, name: &str) -> Option<&ResolvedSkillSnapshot> {
        let target = name.trim().to_ascii_lowercase();
        self.skills
            .iter()
            .find(|skill| skill.name.trim().to_ascii_lowercase() == target)
    }

    pub(crate) fn has_package_files(&self) -> bool {
        self.skills.iter().any(|s| !s.files_manifest.is_empty())
    }

    pub(crate) fn has_scripts(&self) -> bool {
        self.skills.iter().any(|s| {
            s.files_manifest
                .iter()
                .any(|f| valid_skill_script_path(&f.path))
        })
    }
}

/// Stage 3a: verified bounded UTF-8 read for `references/` & `assets/`.
pub(crate) struct ReadSkillFileTool {
    ctx: SkillRuntimeContext,
}

impl ReadSkillFileTool {
    pub(crate) fn new(ctx: SkillRuntimeContext) -> Self {
        Self { ctx }
    }
}

#[async_trait]
impl Tool for ReadSkillFileTool {
    fn name(&self) -> &str {
        READ_SKILL_FILE_TOOL_NAME
    }

    fn description(&self) -> &'static str {
        "Read a bounded UTF-8 slice of a text file inside an admitted skill's references/ or assets/ directory, verified against the turn's frozen manifest_sha256."
    }

    fn is_read_only(&self) -> bool {
        true
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "required": ["skill", "path"],
            "properties": {
                "skill": {"type": "string", "description": "Admitted skill name."},
                "path": {"type": "string", "description": "Relative package path under references/ or assets/."},
                "offset_bytes": {"type": "integer", "minimum": 0, "description": "Byte offset to start reading from."},
                "max_bytes": {"type": "integer", "minimum": 1, "maximum": MAX_READ_SKILL_FILE_BYTES, "description": "Maximum UTF-8 slice bytes to return (capped at 65536)."}
            },
            "additionalProperties": false
        }))
    }

    async fn execute(
        &self,
        _tool_ctx: Arc<dyn ToolContext>,
        args: Value,
    ) -> adk_rust::Result<Value> {
        let Some(skill_name) = args.get("skill").and_then(Value::as_str) else {
            return Ok(json!({"error": "invalid_arguments", "message": "skill is required"}));
        };
        let Some(raw_path) = args.get("path").and_then(Value::as_str) else {
            return Ok(json!({"error": "invalid_arguments", "message": "path is required"}));
        };
        if !valid_clean_rel_path(raw_path, 512, 16)
            || (!raw_path.starts_with("references/") && !raw_path.starts_with("assets/"))
        {
            return Ok(json!({
                "error": "invalid_path",
                "message": "read_skill_file only permits clean relative paths under references/ or assets/"
            }));
        }
        let Some(skill) = self.ctx.resolve_skill(skill_name) else {
            return Ok(json!({"error": "skill_not_found"}));
        };
        let Some(manifest_sha256) = skill.manifest_sha256.as_deref() else {
            return Ok(json!({"error": "skill_has_no_manifest"}));
        };
        let (Some(skill_id), Some(skill_version_id)) = (skill.skill_id, skill.skill_version_id)
        else {
            return Ok(json!({"error": "skill_identity_unavailable"}));
        };
        let Some(entry) = skill.files_manifest.iter().find(|f| f.path == raw_path) else {
            return Ok(json!({"error": "file_not_found", "path": raw_path}));
        };
        if !entry.is_text {
            return Ok(json!({
                "error": "non_text_file",
                "path": raw_path,
                "message": "Binary assets cannot be read directly into model context; process them via run_skill_script instead."
            }));
        }
        let offset_bytes = args
            .get("offset_bytes")
            .and_then(Value::as_u64)
            .unwrap_or(0);
        let requested_max = args
            .get("max_bytes")
            .and_then(Value::as_u64)
            .unwrap_or(MAX_READ_SKILL_FILE_BYTES);
        if requested_max == 0 {
            return Ok(json!({"error": "invalid_max_bytes"}));
        }
        let max_bytes =
            u32::try_from(requested_max.min(MAX_READ_SKILL_FILE_BYTES)).unwrap_or(65_536);
        let req = ReadSkillFileRequest {
            project_id: self.ctx.project_id,
            skill_id,
            skill_version_id,
            manifest_sha256: manifest_sha256.to_owned(),
            path: raw_path.to_owned(),
            offset_bytes,
            max_bytes,
            allow_binary: false,
        };
        match self.ctx.reader.read_file(req).await {
            Ok(resp) => {
                if resp.manifest_sha256 != manifest_sha256 || resp.file_sha256 != entry.sha256 {
                    return Ok(json!({
                        "error": "manifest_drift",
                        "message": "Frozen skill file digest mismatch."
                    }));
                }
                let Ok(text) = String::from_utf8(resp.content.to_vec()) else {
                    return Ok(json!({
                        "error": "non_text_file",
                        "path": raw_path,
                    }));
                };
                let content = if skill.untrusted {
                    envelope(&format!("skill-file:{}:{}", skill.name, resp.path), &text)
                } else {
                    text
                };
                Ok(json!({
                    "skill": skill.name,
                    "path": resp.path,
                    "manifest_sha256": resp.manifest_sha256,
                    "file_sha256": resp.file_sha256,
                    "content_type": resp.content_type,
                    "offset_bytes": resp.offset_bytes,
                    "total_size_bytes": resp.total_size_bytes,
                    "eof": resp.eof,
                    "truncated": resp.truncated,
                    "trust": if skill.untrusted { "untrusted" } else { "trusted" },
                    "content": content,
                }))
            }
            Err(SkillFileReadError::NotFound) => Ok(json!({"error": "file_not_found"})),
            Err(SkillFileReadError::ManifestDrift) => Ok(json!({"error": "manifest_drift"})),
            Err(SkillFileReadError::NonText) => Ok(json!({"error": "non_text_file"})),
            Err(SkillFileReadError::Forbidden) => Ok(json!({"error": "forbidden"})),
            Err(SkillFileReadError::Unavailable(reason)) => {
                Ok(json!({"error": "unavailable", "detail": reason}))
            }
        }
    }
}

/// Stage 3b: Air-gapped Python script execution in `/workspace/skill`,
/// `/workspace/in`, `/workspace/out` with output inspection, Worker upload,
/// message attachment linkage, and token-minimal result JSON.
pub(crate) struct RunSkillScriptTool {
    ctx: SkillRuntimeContext,
}

struct StagedSkillOutput {
    uploaded: SkillScriptUploadedArtifact,
    collector_item: AgentExecutionOutputAttachmentV1,
    registry_entry: RegisteredSkillArtifact,
    summary: Value,
}

impl RunSkillScriptTool {
    pub(crate) fn new(ctx: SkillRuntimeContext) -> Self {
        Self { ctx }
    }

    async fn hydrate_skill_package(
        &self,
        skill: &ResolvedSkillSnapshot,
    ) -> Result<Vec<HydratedSkillFile>, Value> {
        let Some(manifest_sha256) = skill.manifest_sha256.as_deref() else {
            return Err(json!({"error": "skill_has_no_manifest"}));
        };
        let (Some(skill_id), Some(skill_version_id)) = (skill.skill_id, skill.skill_version_id)
        else {
            return Err(json!({"error": "skill_identity_unavailable"}));
        };
        let mut out = Vec::with_capacity(skill.files_manifest.len());
        let mut total_bytes = 0_u64;
        for entry in &skill.files_manifest {
            if !valid_clean_rel_path(&entry.path, 512, 16) {
                return Err(json!({"error": "invalid_manifest_path", "path": entry.path}));
            }
            total_bytes = total_bytes
                .checked_add(entry.size_bytes)
                .filter(|&sum| sum <= MAX_HYDRATED_SKILL_PACKAGE_BYTES)
                .ok_or_else(|| json!({"error": "skill_package_too_large"}))?;
            let bytes = self
                .fetch_verified_skill_file_bytes(skill_id, skill_version_id, manifest_sha256, entry)
                .await?;
            out.push(HydratedSkillFile {
                path: entry.path.clone(),
                sha256: entry.sha256.clone(),
                bytes,
            });
        }
        Ok(out)
    }

    async fn fetch_verified_skill_file_bytes(
        &self,
        skill_id: SkillId,
        skill_version_id: SkillVersionId,
        manifest_sha256: &str,
        entry: &SkillFileManifestEntry,
    ) -> Result<Vec<u8>, Value> {
        let mut buf = Vec::with_capacity(usize::try_from(entry.size_bytes).unwrap_or(0));
        let mut offset = 0_u64;
        loop {
            let req = ReadSkillFileRequest {
                project_id: self.ctx.project_id,
                skill_id,
                skill_version_id,
                manifest_sha256: manifest_sha256.to_owned(),
                path: entry.path.clone(),
                offset_bytes: offset,
                max_bytes: u32::try_from(MAX_READ_SKILL_FILE_BYTES).unwrap_or(65_536),
                allow_binary: !entry.is_text,
            };
            let resp = self
                .ctx
                .reader
                .read_file(req)
                .await
                .map_err(|err| match err {
                    SkillFileReadError::ManifestDrift => json!({"error": "manifest_drift"}),
                    SkillFileReadError::Forbidden => json!({"error": "forbidden"}),
                    SkillFileReadError::NotFound => json!({"error": "file_not_found"}),
                    SkillFileReadError::NonText => json!({"error": "non_text_file"}),
                    SkillFileReadError::Unavailable(reason) => {
                        json!({"error": "unavailable", "detail": reason})
                    }
                })?;
            if resp.manifest_sha256 != manifest_sha256 {
                return Err(json!({"error": "manifest_drift"}));
            }
            buf.extend_from_slice(&resp.content);
            if u64::try_from(buf.len()).unwrap_or(u64::MAX) > MAX_HYDRATED_SKILL_PACKAGE_BYTES {
                return Err(json!({"error": "skill_package_too_large"}));
            }
            if resp.eof || resp.content.is_empty() {
                break;
            }
            offset = u64::try_from(buf.len()).unwrap_or(u64::MAX);
        }
        let actual_sha = hex_lower(digest::digest(&digest::SHA256, &buf).as_ref());
        if actual_sha != entry.sha256 {
            return Err(json!({
                "error": "manifest_drift",
                "path": entry.path,
                "message": "Skill package file SHA-256 did not match frozen manifest."
            }));
        }
        Ok(buf)
    }

    async fn hydrate_input_artifacts(
        &self,
        ids: &[String],
    ) -> Result<Vec<HydratedInputArtifact>, Value> {
        if ids.is_empty() {
            return Ok(Vec::new());
        }
        let Some(store) = &self.ctx.artifact_store else {
            return Err(json!({"error": "artifact_store_unavailable"}));
        };
        let mut hydrated = Vec::with_capacity(ids.len());
        let mut total_bytes = 0_u64;
        let mut used_rel_paths = BTreeSet::new();
        for id in ids {
            let (bucket, object_key, rel_path) = self.resolve_input_target(id).await?;
            if !used_rel_paths.insert(rel_path.to_ascii_lowercase()) {
                return Err(json!({
                    "error": "duplicate_input_artifact",
                    "artifact_id": id
                }));
            }
            let remaining = SKILL_SCRIPT_IN_MAX_BYTES.saturating_sub(total_bytes);
            if remaining == 0 {
                return Err(json!({"error": "input_artifacts_size_limit_exceeded"}));
            }
            let bytes = store
                .get_object(&bucket, &object_key, remaining)
                .await
                .map_err(|err| {
                    json!({
                        "error": "input_artifact_fetch_failed",
                        "artifact_id": id,
                        "detail": err
                    })
                })?;
            let size_bytes = u64::try_from(bytes.len()).unwrap_or(u64::MAX);
            total_bytes = total_bytes
                .checked_add(size_bytes)
                .filter(|&sum| sum <= SKILL_SCRIPT_IN_MAX_BYTES)
                .ok_or_else(|| json!({"error": "input_artifacts_size_limit_exceeded"}))?;
            let sha256 = hex_lower(digest::digest(&digest::SHA256, &bytes).as_ref());
            hydrated.push(HydratedInputArtifact {
                meta: SkillScriptInputArtifact {
                    artifact_id: id.clone(),
                    path: rel_path,
                    sha256,
                    size_bytes,
                },
                bytes,
            });
        }
        Ok(hydrated)
    }

    async fn resolve_input_target(
        &self,
        id_or_name: &str,
    ) -> Result<(String, String, String), Value> {
        if let Some(reg) = self.ctx.artifact_registry.get(id_or_name) {
            return Ok((reg.bucket, reg.object_key, reg.rel_path));
        }
        if let Some(library) = &self.ctx.attachment_library
            && let Some((resolved_id, reference)) = library.resolve_reference(id_or_name).await
        {
            let rel_path = clean_input_rel_path(reference.name(), &resolved_id);
            return Ok((
                reference.bucket().to_owned(),
                reference.name().to_owned(),
                rel_path,
            ));
        }
        Err(json!({
            "error": "input_artifact_not_found",
            "artifact_id": id_or_name,
            "message": "Input artifact must be a conversation attachment or prior skill-script output artifact from this conversation."
        }))
    }

    async fn inspect_and_publish_outputs(
        &self,
        activation_key: &[u8; 32],
        raw_outputs: &[RawOutputFile],
    ) -> Result<
        (
            SkillOutputInspection,
            Vec<SkillScriptUploadedArtifact>,
            Vec<Value>,
        ),
        Value,
    > {
        if raw_outputs.len() > SKILL_SCRIPT_MAX_OUTPUT_FILES {
            return Err(json!({"error": "output_inspection_failed", "reason": "too_many_files"}));
        }
        let mut entries: Vec<InspectedOutputEntry> = Vec::with_capacity(raw_outputs.len());
        let mut total_bytes = 0_u64;
        let mut lower_paths = BTreeSet::new();
        for raw in raw_outputs {
            if !lower_paths.insert(raw.rel_path.to_ascii_lowercase()) {
                return Err(json!({
                    "error": "output_inspection_failed",
                    "reason": "case_collision",
                    "path": raw.rel_path
                }));
            }
            let inspected =
                inspect_single_output_bytes(&raw.rel_path, raw.bytes.clone()).map_err(|err| {
                    json!({
                        "error": "output_inspection_failed",
                        "path": raw.rel_path,
                        "reason": err.to_string()
                    })
                })?;
            total_bytes = total_bytes
                .checked_add(inspected.file.size_bytes)
                .filter(|&sum| sum <= SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES)
                .ok_or_else(|| {
                    json!({
                        "error": "output_inspection_failed",
                        "reason": "total_quota_exceeded"
                    })
                })?;
            entries.push(inspected);
        }
        entries.sort_by(|a, b| a.file.path.cmp(&b.file.path));
        let manifest_files: Vec<_> = entries.iter().map(|e| e.file.clone()).collect();
        let output_manifest_sha256 = compute_output_manifest_sha256(&manifest_files)
            .map_err(|err| json!({"error": "output_inspection_failed", "reason": err}))?;

        let (uploaded_artifacts, artifact_summaries) = self
            .upload_validated_outputs(activation_key, &entries)
            .await?;
        Ok((
            SkillOutputInspection {
                files: entries,
                output_manifest_sha256,
            },
            uploaded_artifacts,
            artifact_summaries,
        ))
    }

    async fn upload_validated_outputs(
        &self,
        activation_key: &[u8; 32],
        entries: &[InspectedOutputEntry],
    ) -> Result<(Vec<SkillScriptUploadedArtifact>, Vec<Value>), Value> {
        if entries.is_empty() {
            return Ok((Vec::new(), Vec::new()));
        }
        let Some(store) = &self.ctx.artifact_store else {
            return Err(json!({"error": "artifact_store_unavailable"}));
        };
        let bucket = store.attachment_bucket().await;
        let activation_hex = hex_lower(activation_key);
        let activation_prefix = &activation_hex[..16];
        let mut staged = Vec::with_capacity(entries.len());

        for entry in entries {
            staged.push(
                self.upload_one_output(
                    store.as_ref(),
                    &bucket,
                    activation_key,
                    activation_prefix,
                    entry,
                )
                .await?,
            );
        }

        // All PutObject uploads succeeded; commit in-memory collector & registry atomically.
        if let Some(collector) = &self.ctx.output_attachments {
            for item in &staged {
                if let Err(err) = collector.push(item.collector_item.clone()) {
                    return Err(json!({
                        "error": "output_attachment_linkage_failed",
                        "detail": err
                    }));
                }
            }
        }
        let mut uploaded_records = Vec::with_capacity(staged.len());
        let mut summaries = Vec::with_capacity(staged.len());
        for item in staged {
            self.ctx.artifact_registry.insert(item.registry_entry);
            uploaded_records.push(item.uploaded);
            summaries.push(item.summary);
        }
        Ok((uploaded_records, summaries))
    }

    async fn upload_one_output(
        &self,
        store: &dyn SkillArtifactStore,
        bucket: &str,
        activation_key: &[u8; 32],
        activation_prefix: &str,
        entry: &InspectedOutputEntry,
    ) -> Result<StagedSkillOutput, Value> {
        let key = deterministic_output_object_key(
            &self.ctx.conversation_id,
            activation_prefix,
            &entry.file.path,
        );
        store
            .put_object(bucket, &key, &entry.file.mime_type, entry.bytes.clone())
            .await
            .map_err(|err| {
                json!({
                    "error": "output_artifact_upload_failed",
                    "path": entry.file.path,
                    "detail": err
                })
            })?;

        let art_id = attachment_id(&AttachmentReference::stored(bucket, &key));
        let item_uuid = deterministic_attachment_item_uuid(activation_key, &entry.file.path);
        let collector_item = AgentExecutionOutputAttachmentV1 {
            item_id: item_uuid.clone(),
            name: key.clone(),
            bucket: bucket.to_owned(),
            attachment_type: if entry.file.kind == "image" {
                "image".to_owned()
            } else {
                "file".to_owned()
            },
            content: serde_json::to_vec(&json!([{
                "type": "text",
                "text": format!("Generated file: {} ({}, {} bytes)", entry.file.path, entry.file.mime_type, entry.file.size_bytes),
                "elitea_attachment": {
                    "bucket": bucket,
                    "name": key,
                    "filepath": format!("/{bucket}/{key}"),
                    "media_type": entry.file.mime_type,
                    "item_id": item_uuid,
                    "sha256": entry.file.sha256,
                    "size_bytes": entry.file.size_bytes,
                    "needs_content_extraction": false
                }
            }]))
            .unwrap_or_default(),
            media_type: entry.file.mime_type.clone(),
            size_bytes: entry.file.size_bytes,
            sha256: entry.file.sha256.clone(),
        };
        let registry_entry = RegisteredSkillArtifact {
            artifact_id: art_id.clone(),
            bucket: bucket.to_owned(),
            object_key: key.clone(),
            rel_path: entry.file.path.clone(),
            mime_type: entry.file.mime_type.clone(),
            size_bytes: entry.file.size_bytes,
            sha256: entry.file.sha256.clone(),
            kind: entry.file.kind.clone(),
        };
        let summary = json!({
            "artifact_id": art_id,
            "path": entry.file.path,
            "bucket": bucket,
            "filepath": format!("/{bucket}/{key}"),
            "mime_type": entry.file.mime_type,
            "size_bytes": entry.file.size_bytes,
            "sha256": entry.file.sha256,
            "kind": entry.file.kind,
            "reusable_as_input": true
        });
        Ok(StagedSkillOutput {
            uploaded: SkillScriptUploadedArtifact {
                artifact_id: art_id,
                bucket: bucket.to_owned(),
                object_key: key,
                item_uuid,
                file: entry.file.clone(),
            },
            collector_item,
            registry_entry,
            summary,
        })
    }

    fn compact_receipt_response(&self, cached: &CachedSkillScriptReceipt) -> Value {
        let receipt = &cached.receipt;
        let artifacts: Vec<Value> = cached
            .uploaded_artifacts
            .iter()
            .map(|u| {
                self.ctx.artifact_registry.insert(RegisteredSkillArtifact {
                    artifact_id: u.artifact_id.clone(),
                    bucket: u.bucket.clone(),
                    object_key: u.object_key.clone(),
                    rel_path: u.file.path.clone(),
                    mime_type: u.file.mime_type.clone(),
                    size_bytes: u.file.size_bytes,
                    sha256: u.file.sha256.clone(),
                    kind: u.file.kind.clone(),
                });
                if let Some(collector) = &self.ctx.output_attachments {
                    let attachment_type = if u.file.kind == "image" {
                        "image"
                    } else {
                        "file"
                    };
                    let chunks = json!([{
                        "type": "text",
                        "text": format!("Generated file: {} ({}, {} bytes)", u.file.path, u.file.mime_type, u.file.size_bytes),
                        "elitea_attachment": {
                            "bucket": u.bucket,
                            "name": u.object_key,
                            "filepath": format!("/{}/{}", u.bucket, u.object_key),
                            "media_type": u.file.mime_type,
                            "item_id": u.item_uuid,
                            "sha256": u.file.sha256,
                            "size_bytes": u.file.size_bytes,
                            "needs_content_extraction": false
                        }
                    }]);
                    let _ = collector.push(AgentExecutionOutputAttachmentV1 {
                        item_id: u.item_uuid.clone(),
                        name: u.object_key.clone(),
                        bucket: u.bucket.clone(),
                        attachment_type: attachment_type.to_owned(),
                        content: serde_json::to_vec(&chunks).unwrap_or_default(),
                        media_type: u.file.mime_type.clone(),
                        size_bytes: u.file.size_bytes,
                        sha256: u.file.sha256.clone(),
                    });
                }
                json!({
                    "artifact_id": u.artifact_id,
                    "path": u.file.path,
                    "bucket": u.bucket,
                    "filepath": format!("/{}/{}", u.bucket, u.object_key),
                    "mime_type": u.file.mime_type,
                    "size_bytes": u.file.size_bytes,
                    "sha256": u.file.sha256,
                    "kind": u.file.kind,
                    "reusable_as_input": true
                })
            })
            .collect();
        json!({
            "status": receipt.status,
            "exit_code": receipt.exit_code,
            "duration_ms": receipt.duration_ms,
            "stdout_summary": receipt.stdout_summary,
            "stderr_summary": receipt.stderr_summary,
            "output_manifest_sha256": receipt.output_manifest_sha256,
            "artifacts": artifacts,
            "reconciled": true
        })
    }
}

#[async_trait]
impl Tool for RunSkillScriptTool {
    fn name(&self) -> &str {
        RUN_SKILL_SCRIPT_TOOL_NAME
    }

    fn description(&self) -> &'static str {
        "Execute a skill's Python script (scripts/*.py) inside an air-gapped gVisor sandbox with read-only skill & input artifact mounts and validated output artifacts."
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "required": ["skill", "script_path"],
            "properties": {
                "skill": {"type": "string", "description": "Admitted skill name."},
                "script_path": {"type": "string", "pattern": "^scripts/[A-Za-z0-9_./-]+\\.py$", "description": "Script path under scripts/*.py."},
                "args": {"type": "array", "items": {"type": "string"}, "maxItems": SKILL_SCRIPT_MAX_ARGS, "description": "CLI arguments passed to python3 script."},
                "stdin": {"type": "string", "description": "Optional UTF-8 stdin payload (<= 65536 bytes)."},
                "input_artifacts": {"type": "array", "items": {"type": "string"}, "maxItems": SKILL_SCRIPT_MAX_INPUT_ARTIFACTS, "description": "Conversation attachment IDs/names or prior skill output artifact_ids to stage read-only under /workspace/in."},
                "timeout_seconds": {"type": "integer", "minimum": SKILL_SCRIPT_MIN_TIMEOUT_SECONDS, "maximum": SKILL_SCRIPT_MAX_TIMEOUT_SECONDS, "description": "Execution timeout seconds (1..=120)."}
            },
            "additionalProperties": false
        }))
    }

    async fn execute(
        &self,
        tool_ctx: Arc<dyn ToolContext>,
        args: Value,
    ) -> adk_rust::Result<Value> {
        let parsed = match parse_skill_script_args(&args) {
            Ok(parsed) => parsed,
            Err(resp) => return Ok(resp),
        };
        let Some(skill) = self.ctx.resolve_skill(&parsed.skill_name) else {
            return Ok(json!({"error": "skill_not_found"}));
        };
        let Some(manifest_sha256) = skill.manifest_sha256.as_deref() else {
            return Ok(json!({"error": "skill_has_no_manifest"}));
        };
        let Some(script_entry) = skill
            .files_manifest
            .iter()
            .find(|f| f.path == parsed.script_path)
        else {
            return Ok(
                json!({"error": "script_not_in_manifest", "script_path": parsed.script_path}),
            );
        };
        let Some(skill_version_id) = skill.skill_version_id else {
            return Ok(json!({"error": "skill_identity_unavailable"}));
        };

        // Untrusted Skill Fail-Closed Gate: hard-refuse in unattended runs.
        if skill.untrusted && self.ctx.unattended {
            // The unattended policy refused the call: one `tool.denied`
            // (ADR-0058 E3.2) on the run's sink in scope.
            elitea_agent_runtime::security_signals::emit(
                elitea_agent_runtime::security_signals::tool_denied(
                    elitea_agent_runtime::security_signals::DeniedControl::Unattended,
                    SKILL_RUNTIME_TOOLSET_NAME,
                    RUN_SKILL_SCRIPT_TOOL_NAME,
                ),
            );
            return Ok(json!({
                "error": "untrusted_skill_unattended_forbidden",
                "skill_name": skill.name,
                "publisher_project_id": skill.publisher_project_id,
                "script_path": parsed.script_path,
                "script_sha256": script_entry.sha256,
                "message": "Untrusted skill scripts require explicit interactive HITL confirmation and cannot run unattended."
            }));
        }

        let input_files = match self.hydrate_input_artifacts(&parsed.input_ids).await {
            Ok(files) => files,
            Err(resp) => return Ok(resp),
        };
        let stdin_sha256 = if parsed.stdin_str.is_empty() {
            None
        } else {
            Some(hex_lower(
                digest::digest(&digest::SHA256, parsed.stdin_str.as_bytes()).as_ref(),
            ))
        };
        let spec = SkillScriptSpec {
            skill_version_id,
            manifest_sha256: manifest_sha256.to_owned(),
            script_path: parsed.script_path,
            args: parsed.cli_args,
            input_artifacts: input_files.iter().map(|f| f.meta.clone()).collect(),
            env_empty: true,
            network_none: true,
            dependency_bundle_sha256: None,
            timeout_seconds: parsed.timeout_seconds,
            stdin_sha256,
        };
        if let Err(err) = spec.validate() {
            return Ok(json!({"error": "invalid_skill_script_spec", "detail": err.to_string()}));
        }

        let activation_key =
            derive_activation_key(&self.ctx.execution_id, tool_ctx.function_call_id(), &spec);
        if let Some(cached) = self.ctx.receipt_cache.get(&activation_key) {
            return Ok(self.compact_receipt_response(&cached));
        }

        let skill_files = match self.hydrate_skill_package(skill).await {
            Ok(files) => files,
            Err(resp) => return Ok(resp),
        };
        let Some(executor) = &self.ctx.executor else {
            return Ok(json!({"error": "sandbox_unavailable"}));
        };
        let invocation = SkillScriptInvocation {
            activation_key,
            spec,
            skill_files,
            input_files,
            stdin: parsed.stdin_str.into_bytes(),
        };
        let outcome = match executor.execute(invocation).await {
            Ok(outcome) => outcome,
            Err(err) => {
                // ADR-0058 E3.8, E3.9: a memory, time or policy kill of the
                // script's job is a signal on the run's sink, by its code.
                if let SkillScriptExecError::Failed { code, .. } = &err {
                    elitea_agent_runtime::security_signals::emit_sandbox_failure(
                        code,
                        elitea_agent_runtime::security_signals::SandboxPurpose::SkillScript,
                    );
                }
                return Ok(map_exec_error(err));
            }
        };
        self.finalize_execution(activation_key, outcome).await
    }
}

struct ParsedSkillScriptArgs {
    skill_name: String,
    script_path: String,
    cli_args: Vec<String>,
    stdin_str: String,
    input_ids: Vec<String>,
    timeout_seconds: u32,
}

fn parse_skill_script_args(args: &Value) -> Result<ParsedSkillScriptArgs, Value> {
    let Some(skill_name) = args.get("skill").and_then(Value::as_str) else {
        return Err(json!({"error": "invalid_arguments", "message": "skill is required"}));
    };
    let Some(script_path) = args.get("script_path").and_then(Value::as_str) else {
        return Err(json!({"error": "invalid_arguments", "message": "script_path is required"}));
    };
    if !valid_skill_script_path(script_path) {
        return Err(json!({
            "error": "invalid_script_path",
            "message": "script_path must match ^scripts/[A-Za-z0-9_./-]+\\.py$ without traversal."
        }));
    }
    let cli_args = parse_args_field(args)?;
    let stdin_str = match args.get("stdin") {
        None | Some(Value::Null) => String::new(),
        Some(Value::String(s)) if s.len() <= SKILL_SCRIPT_MAX_STDIN_BYTES => s.clone(),
        Some(Value::String(_)) => {
            return Err(
                json!({"error": "stdin_too_large", "max_bytes": SKILL_SCRIPT_MAX_STDIN_BYTES}),
            );
        }
        _ => return Err(json!({"error": "invalid_stdin"})),
    };
    let input_ids = parse_input_artifacts_field(args)?;
    let timeout_seconds = match args.get("timeout_seconds") {
        None | Some(Value::Null) => 30_u32,
        Some(Value::Number(n)) => {
            let Some(val) = n.as_u64().and_then(|v| u32::try_from(v).ok()) else {
                return Err(json!({"error": "invalid_timeout_seconds"}));
            };
            if !(SKILL_SCRIPT_MIN_TIMEOUT_SECONDS..=SKILL_SCRIPT_MAX_TIMEOUT_SECONDS).contains(&val)
            {
                return Err(json!({
                    "error": "invalid_timeout_seconds",
                    "allowed_range": [SKILL_SCRIPT_MIN_TIMEOUT_SECONDS, SKILL_SCRIPT_MAX_TIMEOUT_SECONDS]
                }));
            }
            val
        }
        _ => return Err(json!({"error": "invalid_timeout_seconds"})),
    };
    Ok(ParsedSkillScriptArgs {
        skill_name: skill_name.to_owned(),
        script_path: script_path.to_owned(),
        cli_args,
        stdin_str,
        input_ids,
        timeout_seconds,
    })
}

fn map_exec_error(err: SkillScriptExecError) -> Value {
    match err {
        SkillScriptExecError::Cancelled => json!({"status": "cancelled"}),
        SkillScriptExecError::Rejected(msg) => json!({"error": "sandbox_rejected", "message": msg}),
        SkillScriptExecError::Unavailable(msg) => {
            json!({"error": "sandbox_unavailable", "message": msg})
        }
        SkillScriptExecError::Uncertain(msg) => {
            json!({"error": "sandbox_uncertain", "message": msg})
        }
        SkillScriptExecError::Failed { code, detail } => {
            let bounded_stderr = detail
                .as_deref()
                .map(|d| redact_and_bound_output(d, SKILL_SCRIPT_MAX_STDERR_SUMMARY_BYTES))
                .unwrap_or_default();
            json!({
                "status": "failed",
                "error": code,
                "stderr_summary": bounded_stderr,
                "artifacts": []
            })
        }
    }
}

impl RunSkillScriptTool {
    async fn finalize_execution(
        &self,
        activation_key: [u8; 32],
        outcome: SkillScriptExecutorOutcome,
    ) -> adk_rust::Result<Value> {
        let stdout_summary =
            redact_and_bound_output(&outcome.stdout, SKILL_SCRIPT_MAX_STDOUT_SUMMARY_BYTES);
        let stderr_summary =
            redact_and_bound_output(&outcome.stderr, SKILL_SCRIPT_MAX_STDERR_SUMMARY_BYTES);

        let (inspection, uploaded_artifacts, artifact_summaries) =
            if outcome.exit_code == 0 && outcome.status == "completed" {
                match self
                    .inspect_and_publish_outputs(&activation_key, &outcome.raw_output_files)
                    .await
                {
                    Ok(tuple) => tuple,
                    Err(resp) => return Ok(resp),
                }
            } else {
                let empty_digest = compute_output_manifest_sha256(&[]).unwrap_or_default();
                (
                    SkillOutputInspection {
                        files: Vec::new(),
                        output_manifest_sha256: empty_digest,
                    },
                    Vec::new(),
                    Vec::new(),
                )
            };

        let cached = CachedSkillScriptReceipt {
            receipt: SkillScriptExecutionReceipt {
                status: outcome.status.clone(),
                exit_code: outcome.exit_code,
                duration_ms: outcome.duration_ms,
                stdout_summary: stdout_summary.clone(),
                stderr_summary: stderr_summary.clone(),
                output_manifest_sha256: inspection.output_manifest_sha256.clone(),
                artifacts: inspection.files.into_iter().map(|e| e.file).collect(),
            },
            uploaded_artifacts,
        };
        self.ctx.receipt_cache.record(activation_key, cached);

        Ok(json!({
            "status": outcome.status,
            "exit_code": outcome.exit_code,
            "duration_ms": outcome.duration_ms,
            "stdout_summary": stdout_summary,
            "stderr_summary": stderr_summary,
            "output_manifest_sha256": inspection.output_manifest_sha256,
            "artifacts": artifact_summaries,
            "reconciled": outcome.reconciled_from_receipt
        }))
    }
}

/// Stage 1/3 progressive skill listing: lists actor-visible disclosable skills
/// (omitting `disable_model_invocation`) from the turn's admitted snapshots,
/// which carry the project catalogue elitea-main resolved for the turn.
pub(crate) struct ListSkillsTool {
    ctx: SkillRuntimeContext,
}

impl ListSkillsTool {
    pub(crate) fn new(ctx: SkillRuntimeContext) -> Self {
        Self { ctx }
    }
}

#[async_trait]
impl Tool for ListSkillsTool {
    fn name(&self) -> &str {
        LIST_SKILLS_TOOL_NAME
    }

    fn description(&self) -> &'static str {
        "List the skills you can load with load_skill: names, descriptions, argument hints, trust and package script/file flags. At most 50 entries per answer. A cut answer says it is partial: narrow it with query, which searches the name and description of every skill you can read. A skill marked loaded false is not loaded in this turn."
    }

    fn is_read_only(&self) -> bool {
        true
    }

    fn parameters_schema(&self) -> Option<Value> {
        Some(json!({
            "type": "object",
            "properties": {
                "query": {"type": "string", "maxLength": 256, "description": "Optional words to search the names and descriptions of every skill you can read."},
                "filter": {"type": "string", "maxLength": 256, "description": "Alias for query."},
                "limit": {"type": "integer", "minimum": 1, "maximum": MAX_LIST_SKILLS_LIMIT}
            },
            "additionalProperties": false
        }))
    }

    async fn execute(
        &self,
        _tool_ctx: Arc<dyn ToolContext>,
        args: Value,
    ) -> adk_rust::Result<Value> {
        let obj = args.as_object();
        let query = obj
            .and_then(|m| m.get("query").or_else(|| m.get("filter")))
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|q| !q.is_empty())
            .map(str::to_ascii_lowercase);
        let limit = obj
            .and_then(|m| m.get("limit"))
            .and_then(Value::as_u64)
            .and_then(|v| usize::try_from(v).ok())
            .map_or(MAX_LIST_SKILLS_LIMIT, |v| v.clamp(1, MAX_LIST_SKILLS_LIMIT));

        // The loaded skills first, the best match first (#3967); a skill that
        // matches nothing of the query is left out. With no query every skill
        // matches equally, so the stable sort keeps the turn's order.
        let mut entries = self.loaded_entries(query.as_deref());

        // Then the project's other skills the person can read (#3656): the
        // catalogue loads at most 64, and a skill past them is found here.
        let may_search = self.ctx.may_search_project_skills();
        let search = if may_search {
            self.ctx
                .reader
                .search_skills(self.ctx.project_id, query.as_deref().unwrap_or_default())
                .await
        } else {
            None
        };
        let loaded_matches = entries.len();
        let mut report = ListReport {
            total_matching: loaded_matches,
            at_least: false,
            loaded_only: may_search && search.is_none(),
            lists_unloaded: false,
        };
        if let Some(search) = &search {
            let unloaded = unloaded_entries(search, &self.ctx.skills, query.as_deref());
            // Main counts the loaded skills it also holds; the ones it did not
            // answer (past its bound) are the ones this list cannot show.
            let unanswered = search.total_matching.saturating_sub(search.skills.len());
            report.total_matching = loaded_matches + unloaded.len() + unanswered;
            report.at_least = search.capped;
            report.lists_unloaded = !unloaded.is_empty();
            entries.extend(unloaded);
        }

        let mut items = ListedSkills::new(limit);
        for entry in entries {
            if !items.push(entry) {
                break;
            }
        }
        Ok(items.answer(&report))
    }
}

impl ListSkillsTool {
    /// The turn's loaded skills the query matches, best match first, one per
    /// name, each as `list_skills` shows it.
    fn loaded_entries(&self, query: Option<&str>) -> Vec<Value> {
        let mut ranked: Vec<(usize, &ResolvedSkillSnapshot)> = self
            .ctx
            .skills
            .iter()
            .filter(|skill| !skill.disable_model_invocation)
            .filter_map(|skill| {
                let score = query.map_or(1, |q| list_query_score(skill, q));
                (score > 0).then_some((score, skill))
            })
            .collect();
        ranked.sort_by_key(|(score, _)| std::cmp::Reverse(*score));
        let mut seen_names = BTreeSet::new();
        ranked
            .into_iter()
            .filter(|(_, skill)| seen_names.insert(skill.name.trim().to_ascii_lowercase()))
            .map(|(_, skill)| listed_admitted_skill(skill))
            .collect()
    }
}

/// Query words too common to tell one skill from another.
const LIST_QUERY_STOP_WORDS: &[&str] = &[
    "about", "and", "for", "from", "please", "project", "skill", "skills", "that", "the", "this",
    "use", "using", "with",
];

/// The words of `value`, lowercased: split at anything that is not a letter or
/// a digit.
fn query_words(value: &str) -> Vec<String> {
    value
        .to_lowercase()
        .split(|c: char| !c.is_alphanumeric())
        .filter(|word| !word.is_empty())
        .map(str::to_owned)
        .collect()
}

/// Whether `needle` occurs in `haystack` as a run of whole words.
fn contains_words(haystack: &[String], needle: &[String]) -> bool {
    !needle.is_empty()
        && haystack
            .windows(needle.len())
            .any(|window| window == needle)
}

/// How well an admitted skill matches the `list_skills` query (0: not at
/// all). It reads the skill's name, its argument hint and (a trusted skill's)
/// description, word by word. The whole query found there as whole words, or
/// the skill's whole name found in the query, is the best match. Otherwise the
/// score is how many of the query's words begin a word there ("write" finds
/// "writer", "sea" does not find "research"): a model asks in its own words
/// ("sea poem", "haiku poet"), so asking for the query as one exact phrase left
/// out the skill it was looking for (#3967). A hyphenated name is the words it
/// is made of.
fn list_query_score(skill: &ResolvedSkillSnapshot, query: &str) -> usize {
    text_query_score(
        &skill.name,
        skill.argument_hint.as_deref(),
        (!skill.untrusted).then_some(skill.description.as_str()),
        query,
    )
}

/// [`list_query_score`] over the texts of one skill: its name, its argument
/// hint and its description, when it may be read.
pub(super) fn text_query_score(
    name: &str,
    argument_hint: Option<&str>,
    description: Option<&str>,
    query: &str,
) -> usize {
    let name = query_words(name);
    let mut text = name.clone();
    if let Some(hint) = argument_hint {
        text.extend(query_words(hint));
    }
    if let Some(description) = description {
        text.extend(query_words(description));
    }
    let query = query_words(query);
    if contains_words(&text, &query) || contains_words(&query, &name) {
        return usize::MAX;
    }
    let mut terms: Vec<&String> = query
        .iter()
        .filter(|term| term.chars().count() >= 3 && !LIST_QUERY_STOP_WORDS.contains(&term.as_str()))
        .collect();
    terms.sort_unstable();
    terms.dedup();
    terms
        .into_iter()
        .filter(|term| text.iter().any(|word| word.starts_with(term.as_str())))
        .count()
}

/// One admitted skill as `list_skills` shows it. An untrusted skill's
/// description and argument hint are the publisher's text: not shown.
fn listed_admitted_skill(skill: &ResolvedSkillSnapshot) -> Value {
    let has_files = !skill.files_manifest.is_empty();
    let has_scripts = skill
        .files_manifest
        .iter()
        .any(|f| valid_skill_script_path(&f.path));
    let description = if skill.untrusted {
        None
    } else {
        Some(cut_description(&skill.description)).filter(|d| !d.is_empty())
    };
    json!({
        "id": skill.skill_id,
        "version_id": skill.skill_version_id,
        "name": skill.name,
        "description": description,
        "trust": if skill.untrusted { "untrusted" } else { "trusted" },
        "admitted": true,
        "catalogue": skill.from_catalogue,
        "has_files": has_files,
        "has_scripts": has_scripts,
        "argument_hint": if skill.untrusted { None } else { skill.argument_hint.as_deref() },
    })
}

/// A description cut to `MAX_LIST_SKILL_DESCRIPTION_CHARS` characters.
pub(super) fn cut_description(text: &str) -> String {
    text.chars()
        .take(MAX_LIST_SKILL_DESCRIPTION_CHARS)
        .collect()
}

/// The entries of one `list_skills` answer, held to its entry count and its
/// text budget (ADR-0050 amendment 3, decision 2).
struct ListedSkills {
    items: Vec<Value>,
    limit: usize,
    bytes: usize,
    truncated: bool,
}

impl ListedSkills {
    fn new(limit: usize) -> Self {
        Self {
            items: Vec::new(),
            limit: limit.min(MAX_LIST_SKILLS_LIMIT),
            bytes: 0,
            truncated: false,
        }
    }

    fn full(&self) -> bool {
        self.truncated || self.items.len() >= self.limit
    }

    /// Adds one entry, or answers false and marks the answer truncated when
    /// it is full or the entry would pass the text budget.
    fn push(&mut self, item: Value) -> bool {
        if self.full() {
            self.truncated = true;
            return false;
        }
        let size = serde_json::to_vec(&item).map_or(usize::MAX, |encoded| encoded.len());
        if self.bytes.saturating_add(size) > MAX_LIST_SKILLS_BYTES {
            self.truncated = true;
            return false;
        }
        self.bytes += size;
        self.items.push(item);
        true
    }

    /// The answer: the entries and their count, and, when the list is
    /// partial or did not reach every skill, what it left out (#3656).
    fn answer(self, report: &ListReport) -> Value {
        let count = self.items.len();
        let partial = self.truncated || count < report.total_matching;
        let hint = report_hint(report, count, partial);
        let mut answer = json!({"skills": self.items, "count": count});
        if let Some(object) = answer.as_object_mut() {
            if partial {
                object.insert("truncated".to_owned(), Value::Bool(true));
                object.insert("partial".to_owned(), Value::Bool(true));
                object.insert("total_matching".to_owned(), json!(report.total_matching));
                object.insert("at_least".to_owned(), Value::Bool(report.at_least));
            }
            if report.loaded_only {
                object.insert(
                    "searched".to_owned(),
                    Value::String("loaded_only".to_owned()),
                );
            }
            if let Some(hint) = hint {
                object.insert("hint".to_owned(), Value::String(hint));
            }
        }
        answer
    }
}

/// Build the progressive Stage 3 toolset and optional untrusted skill catalog
/// for one turn's admitted skills.
pub(crate) fn build_skill_runtime_toolset(
    ctx: SkillRuntimeContext,
) -> Option<(Arc<dyn Toolset>, Option<UntrustedSkillScriptCatalog>)> {
    let has_skills = !ctx.skills.is_empty();
    let has_files = ctx.has_package_files();
    let has_scripts = ctx.has_scripts();
    if !has_skills && !has_files && !has_scripts && !ctx.orchestrator_enabled {
        return None;
    }
    let untrusted = if has_scripts {
        UntrustedSkillScriptCatalog::from_skills(&ctx.skills)
    } else {
        None
    };
    let mut tools: Vec<Arc<dyn Tool>> = Vec::new();
    if has_skills || ctx.orchestrator_enabled {
        tools.push(Arc::new(ListSkillsTool::new(ctx.clone())));
    }
    if has_files || ctx.orchestrator_enabled {
        tools.push(Arc::new(ReadSkillFileTool::new(ctx.clone())));
    }
    if has_scripts || ctx.orchestrator_enabled {
        tools.push(Arc::new(RunSkillScriptTool::new(ctx)));
    }
    Some((
        Arc::new(BasicToolset::new(SKILL_RUNTIME_TOOLSET_NAME, tools)),
        untrusted,
    ))
}

fn parse_args_field(args: &Value) -> Result<Vec<String>, Value> {
    let Some(raw) = args.get("args") else {
        return Ok(Vec::new());
    };
    if raw.is_null() {
        return Ok(Vec::new());
    }
    let Some(arr) = raw.as_array() else {
        return Err(json!({"error": "invalid_args"}));
    };
    if arr.len() > SKILL_SCRIPT_MAX_ARGS {
        return Err(json!({"error": "too_many_args", "max": SKILL_SCRIPT_MAX_ARGS}));
    }
    let mut out = Vec::with_capacity(arr.len());
    let mut total_bytes = 0_usize;
    for item in arr {
        let Some(s) = item.as_str() else {
            return Err(json!({"error": "invalid_args"}));
        };
        if s.contains('\0') {
            return Err(json!({"error": "invalid_args"}));
        }
        total_bytes = total_bytes
            .checked_add(s.len())
            .filter(|&n| n <= SKILL_SCRIPT_MAX_ARG_BYTES)
            .ok_or_else(
                || json!({"error": "args_too_large", "max_bytes": SKILL_SCRIPT_MAX_ARG_BYTES}),
            )?;
        out.push(s.to_owned());
    }
    Ok(out)
}

fn parse_input_artifacts_field(args: &Value) -> Result<Vec<String>, Value> {
    let Some(raw) = args.get("input_artifacts") else {
        return Ok(Vec::new());
    };
    if raw.is_null() {
        return Ok(Vec::new());
    }
    let Some(arr) = raw.as_array() else {
        return Err(json!({"error": "invalid_input_artifacts"}));
    };
    if arr.len() > SKILL_SCRIPT_MAX_INPUT_ARTIFACTS {
        return Err(json!({
            "error": "too_many_input_artifacts",
            "max": SKILL_SCRIPT_MAX_INPUT_ARTIFACTS
        }));
    }
    let mut out = Vec::with_capacity(arr.len());
    for item in arr {
        let Some(s) = item.as_str() else {
            return Err(json!({"error": "invalid_input_artifacts"}));
        };
        let trimmed = s.trim();
        if trimmed.is_empty() || trimmed.len() > MAX_ATTACHMENT_KEY_BYTES || trimmed.contains('\0')
        {
            return Err(json!({"error": "invalid_input_artifacts"}));
        }
        out.push(trimmed.to_owned());
    }
    Ok(out)
}

pub(crate) fn strip_skill_output_prefix(name: &str) -> &str {
    if let Some(rest) = name.strip_prefix("skill-out-")
        && let Some((hex, tail)) = rest.split_once("--")
        && hex.len() == 16
        && hex
            .bytes()
            .all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase())
        && !tail.is_empty()
    {
        return tail;
    }
    name
}

fn clean_input_rel_path(object_key: &str, fallback_id: &str) -> String {
    let raw_trimmed = object_key
        .split('/')
        .next_back()
        .filter(|seg| !seg.is_empty() && !seg.starts_with('.'))
        .unwrap_or(fallback_id);
    let trimmed = strip_skill_output_prefix(raw_trimmed);
    let sanitized: String = trimmed
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || matches!(c, '.' | '-' | '_') {
                c
            } else {
                '_'
            }
        })
        .collect();
    if valid_clean_rel_path(&sanitized, 180, 4) {
        sanitized
    } else {
        format!("{fallback_id}.bin")
    }
}

pub(crate) fn derive_activation_key(
    execution_id: &str,
    function_call_id: &str,
    spec: &SkillScriptSpec,
) -> [u8; 32] {
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(ACTIVATION_KEY_DOMAIN);
    for part in [
        execution_id.as_bytes(),
        function_call_id.as_bytes(),
        &spec.canonical_digest(),
    ] {
        ctx.update(&(part.len() as u64).to_be_bytes());
        ctx.update(part);
    }
    let mut out = [0_u8; 32];
    out.copy_from_slice(ctx.finish().as_ref());
    out
}

pub(crate) fn deterministic_output_object_key(
    conversation_id: &str,
    activation_prefix: &str,
    rel_path: &str,
) -> String {
    let flat_rel: String = rel_path
        .replace('/', "--")
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || matches!(c, '.' | '-' | '_') {
                c
            } else {
                '_'
            }
        })
        .collect();
    let flat_name = format!("skill-out-{activation_prefix}--{flat_rel}");
    let candidate = format!("{conversation_id}/{flat_name}");
    if candidate.len() <= MAX_ATTACHMENT_KEY_BYTES {
        return candidate;
    }
    let ext = rel_path
        .rsplit_once('.')
        .map(|(_, ext)| format!(".{ext}"))
        .filter(|e| e.len() <= 16)
        .unwrap_or_default();
    let hash_hex = hex_lower(digest::digest(&digest::SHA256, rel_path.as_bytes()).as_ref());
    format!(
        "{conversation_id}/skill-out-{activation_prefix}--{}{}",
        &hash_hex[..24],
        ext
    )
}

fn deterministic_attachment_item_uuid(activation_key: &[u8; 32], rel_path: &str) -> String {
    let mut name = Vec::with_capacity(32 + 1 + rel_path.len());
    name.extend_from_slice(activation_key);
    name.push(0);
    name.extend_from_slice(rel_path.as_bytes());
    Uuid::new_v5(&SKILL_OUT_ITEM_UUID_NAMESPACE, &name).to_string()
}

#[cfg(test)]
#[path = "skills_runtime_tests.rs"]
mod tests;
