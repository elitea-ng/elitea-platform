//! Air-gapped `run_skill_script` specification, sandbox hardening plans, and
//! pre-upload `/workspace/out` content security inspection gate (RFC PR 7+).

use std::collections::{BTreeMap, BTreeSet};
use std::io::{Cursor, Read as _};
use std::path::Path;

use elitea_object_ids::SkillVersionId;
use prost::Message as _;
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

use crate::protocol::elitea::runtime::v1::{SkillScriptInputArtifactV1, SkillScriptSpecV1};

pub const SKILL_SCRIPT_UID: u32 = 65534;
pub const SKILL_SCRIPT_GID: u32 = 65534;
pub const SKILL_SCRIPT_TMPFS_BYTES: u64 = 64 * 1024 * 1024;
pub const SKILL_SCRIPT_OUT_QUOTA_BYTES: u64 = 50 * 1024 * 1024;
pub const SKILL_SCRIPT_IN_MAX_BYTES: u64 = 64 * 1024 * 1024;
pub const SKILL_SCRIPT_MAX_ARGS: usize = 32;
pub const SKILL_SCRIPT_MAX_ARG_BYTES: usize = 1024;
pub const SKILL_SCRIPT_MAX_INPUT_ARTIFACTS: usize = 16;
pub const SKILL_SCRIPT_MIN_TIMEOUT_SECONDS: u32 = 1;
pub const SKILL_SCRIPT_MAX_TIMEOUT_SECONDS: u32 = 120;
pub const SKILL_SCRIPT_MAX_STDIN_BYTES: usize = 64 * 1024;

pub const SKILL_SCRIPT_MAX_OUTPUT_FILES: usize = 32;
pub const SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES: u64 = 25 * 1024 * 1024;
pub const SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES: u64 = 50 * 1024 * 1024;
pub const SKILL_SCRIPT_MAX_OUTPUT_DEPTH: usize = 4;
pub const SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES: usize = 256;

pub const SKILL_SCRIPT_MAX_ZIP_ENTRIES: usize = 2048;
pub const SKILL_SCRIPT_MAX_ZIP_UNPACKED_BYTES: u64 = 100 * 1024 * 1024;
pub const SKILL_SCRIPT_MAX_ZIP_RATIO: u64 = 200;

pub const SKILL_SCRIPT_MAX_IMAGE_DIM: u32 = 16_384;
pub const SKILL_SCRIPT_MAX_IMAGE_PIXELS: u64 = 64_000_000;

pub const SKILL_SCRIPT_MAX_STDOUT_SUMMARY_BYTES: usize = 4096;
pub const SKILL_SCRIPT_MAX_STDERR_SUMMARY_BYTES: usize = 2048;
pub const SKILL_HYDRATION_MAX_CHUNK_BYTES: usize = 1024 * 1024;

#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct SkillHydrationChunk {
    pub revision: u8,
    pub target: String,
    pub path: String,
    pub sha256: String,
    pub offset: u64,
    pub total_size: u64,
    pub chunk_base64: String,
}

const SKILL_SCRIPT_SPEC_DIGEST_DOMAIN: &[u8] = b"elitea.sandbox.skill-script-spec.v1\x00";
const SKILL_OUTPUT_MANIFEST_DOMAIN: &[u8] = b"elitea.sandbox.skill-output-manifest.v1\x00";

const ALLOWED_OUTPUT_EXTENSIONS: &[(&str, &str, &str)] = &[
    ("pdf", "application/pdf", "file"),
    (
        "pptx",
        "application/vnd.openxmlformats-officedocument.presentationml.presentation",
        "file",
    ),
    (
        "docx",
        "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
        "file",
    ),
    (
        "xlsx",
        "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
        "file",
    ),
    ("csv", "text/csv", "file"),
    ("md", "text/markdown", "file"),
    ("txt", "text/plain", "file"),
    ("json", "application/json", "file"),
    ("yaml", "application/yaml", "file"),
    ("png", "image/png", "image"),
    ("jpg", "image/jpeg", "image"),
    ("webp", "image/webp", "image"),
    ("svg", "image/svg+xml", "image"),
    ("html", "text/html", "file"),
    ("zip", "application/zip", "file"),
];

const BLOCKED_EXECUTABLE_EXTENSIONS: &[&str] = &[
    "exe", "sh", "bash", "zsh", "bat", "cmd", "ps1", "dmg", "so", "dylib", "dll", "jar", "war",
    "ear", "elf", "bin", "com", "msi", "apk", "ipa", "py", "pyc", "pyo", "js", "mjs", "cjs", "vbs",
    "vbe", "wsf", "wsh", "scr", "pif", "xlsm", "pptm", "docm",
];

#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct SkillScriptInputArtifact {
    pub artifact_id: String,
    pub path: String,
    pub sha256: String,
    pub size_bytes: u64,
}

#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct SkillScriptSpec {
    pub skill_version_id: SkillVersionId,
    pub manifest_sha256: String,
    pub script_path: String,
    pub args: Vec<String>,
    pub input_artifacts: Vec<SkillScriptInputArtifact>,
    pub env_empty: bool,
    pub network_none: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub dependency_bundle_sha256: Option<String>,
    pub timeout_seconds: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub stdin_sha256: Option<String>,
}

#[derive(Debug, thiserror::Error, PartialEq, Eq)]
pub enum SkillScriptSpecError {
    #[error("invalid skill version or manifest digest")]
    InvalidManifest,
    #[error("skill script must enforce env_empty=true and network_none=true")]
    AirGapRequired,
    #[error("script_path must match ^scripts/[A-Za-z0-9_./-]+\\.py$ without traversal")]
    InvalidScriptPath,
    #[error("script arguments exceed limits or contain NUL bytes")]
    InvalidArgs,
    #[error("input_artifacts exceed bounds or have malformed paths/digests")]
    InvalidInputArtifacts,
    #[error("timeout_seconds must be within 1..=120")]
    InvalidTimeout,
    #[error("dependency_bundle_sha256 or stdin_sha256 is malformed")]
    InvalidDigest,
}

impl SkillScriptSpec {
    /// Validate every bound and air-gap invariant before signing or execution.
    ///
    /// # Errors
    /// Returns [`SkillScriptSpecError`] if any field breaches bounds or security policy.
    pub fn validate(&self) -> Result<(), SkillScriptSpecError> {
        if !self.skill_version_id.is_valid() || !is_lower_hex_sha256(&self.manifest_sha256) {
            return Err(SkillScriptSpecError::InvalidManifest);
        }
        if !self.env_empty || !self.network_none {
            return Err(SkillScriptSpecError::AirGapRequired);
        }
        if !valid_skill_script_path(&self.script_path) {
            return Err(SkillScriptSpecError::InvalidScriptPath);
        }
        if !(SKILL_SCRIPT_MIN_TIMEOUT_SECONDS..=SKILL_SCRIPT_MAX_TIMEOUT_SECONDS)
            .contains(&self.timeout_seconds)
        {
            return Err(SkillScriptSpecError::InvalidTimeout);
        }
        if let Some(dep) = &self.dependency_bundle_sha256
            && !is_lower_hex_sha256(dep)
        {
            return Err(SkillScriptSpecError::InvalidDigest);
        }
        if let Some(stdin_sha) = &self.stdin_sha256
            && !is_lower_hex_sha256(stdin_sha)
        {
            return Err(SkillScriptSpecError::InvalidDigest);
        }
        if self.args.len() > SKILL_SCRIPT_MAX_ARGS
            || self
                .args
                .iter()
                .any(|arg| arg.len() > SKILL_SCRIPT_MAX_ARG_BYTES || arg.contains('\0'))
        {
            return Err(SkillScriptSpecError::InvalidArgs);
        }
        if self.input_artifacts.len() > SKILL_SCRIPT_MAX_INPUT_ARTIFACTS {
            return Err(SkillScriptSpecError::InvalidInputArtifacts);
        }
        let mut total_bytes = 0_u64;
        let mut seen_paths = BTreeSet::new();
        for item in &self.input_artifacts {
            if item.artifact_id.is_empty()
                || item.artifact_id.len() > 256
                || item
                    .artifact_id
                    .bytes()
                    .any(|b| matches!(b, b'\r' | b'\n' | 0))
                || !valid_clean_rel_path(&item.path, 256, 8)
                || !is_lower_hex_sha256(&item.sha256)
                || !seen_paths.insert(item.path.to_lowercase())
            {
                return Err(SkillScriptSpecError::InvalidInputArtifacts);
            }
            total_bytes = total_bytes
                .checked_add(item.size_bytes)
                .filter(|&sum| sum <= SKILL_SCRIPT_IN_MAX_BYTES)
                .ok_or(SkillScriptSpecError::InvalidInputArtifacts)?;
        }
        Ok(())
    }

    #[must_use]
    pub fn to_proto(&self) -> SkillScriptSpecV1 {
        SkillScriptSpecV1 {
            skill_version_id: self.skill_version_id.to_string(),
            manifest_sha256: self.manifest_sha256.clone(),
            script_path: self.script_path.clone(),
            args: self.args.clone(),
            input_artifacts: self
                .input_artifacts
                .iter()
                .map(|item| SkillScriptInputArtifactV1 {
                    artifact_id: item.artifact_id.clone(),
                    path: item.path.clone(),
                    sha256: item.sha256.clone(),
                    size_bytes: item.size_bytes,
                })
                .collect(),
            env_empty: self.env_empty,
            network_none: self.network_none,
            dependency_bundle_sha256: self.dependency_bundle_sha256.clone().unwrap_or_default(),
            timeout_seconds: self.timeout_seconds,
            stdin_sha256: self.stdin_sha256.clone().unwrap_or_default(),
        }
    }

    /// Reconstruct from protobuf after validating all bounds.
    ///
    /// # Errors
    /// Returns [`SkillScriptSpecError`] if malformed or air-gap invariants fail.
    pub fn from_proto(proto: &SkillScriptSpecV1) -> Result<Self, SkillScriptSpecError> {
        let spec = Self {
            skill_version_id: proto
                .skill_version_id
                .parse::<SkillVersionId>()
                .map_err(|_| SkillScriptSpecError::InvalidManifest)?,
            manifest_sha256: proto.manifest_sha256.clone(),
            script_path: proto.script_path.clone(),
            args: proto.args.clone(),
            input_artifacts: proto
                .input_artifacts
                .iter()
                .map(|item| SkillScriptInputArtifact {
                    artifact_id: item.artifact_id.clone(),
                    path: item.path.clone(),
                    sha256: item.sha256.clone(),
                    size_bytes: item.size_bytes,
                })
                .collect(),
            env_empty: proto.env_empty,
            network_none: proto.network_none,
            dependency_bundle_sha256: (!proto.dependency_bundle_sha256.is_empty())
                .then(|| proto.dependency_bundle_sha256.clone()),
            timeout_seconds: proto.timeout_seconds,
            stdin_sha256: (!proto.stdin_sha256.is_empty()).then(|| proto.stdin_sha256.clone()),
        };
        spec.validate()?;
        Ok(spec)
    }

    /// Domain-separated SHA-256 matching Main's `AuthorizeSandboxJob` claims digest.
    #[must_use]
    pub fn canonical_digest(&self) -> [u8; 32] {
        skill_script_spec_digest(&self.to_proto())
    }
}

/// Compute the domain-separated SHA-256 of a `SkillScriptSpecV1` proto message,
/// matching Go Main's `validateAndDigestSkillScriptSpec`.
#[must_use]
pub fn skill_script_spec_digest(spec: &SkillScriptSpecV1) -> [u8; 32] {
    let encoded = spec.encode_to_vec();
    let mut hasher = Sha256::new();
    hasher.update(SKILL_SCRIPT_SPEC_DIGEST_DOMAIN);
    hasher.update(&encoded);
    let sum = hasher.finalize();
    let mut out = [0_u8; 32];
    out.copy_from_slice(&sum);
    out
}

/// Validate `script_path` against `^scripts/[A-Za-z0-9_./-]+\.py$` with no
/// traversal (`..`), empty segments (`//`), dotfiles, or trailing dot segments.
#[must_use]
pub fn valid_skill_script_path(path: &str) -> bool {
    if path.len() <= "scripts/.py".len()
        || path.len() > 256
        || !path.starts_with("scripts/")
        || !path.as_bytes().ends_with(b".py")
        || !valid_clean_rel_path(path, 256, 16)
    {
        return false;
    }
    path.bytes().all(|b| {
        matches!(
            b,
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'_' | b'.' | b'/' | b'-'
        )
    })
}

/// Validate a clean relative path without traversal, backslashes, NUL, dotfiles,
/// or trailing-dot segments.
#[must_use]
pub fn valid_clean_rel_path(path: &str, max_bytes: usize, max_depth: usize) -> bool {
    if path.is_empty()
        || path.len() > max_bytes
        || path.starts_with('/')
        || path.ends_with('/')
        || path.contains('\\')
        || path.bytes().any(|b| b.is_ascii_control())
    {
        return false;
    }
    let segments: Vec<&str> = path.split('/').collect();
    if segments.is_empty() || segments.len() > max_depth {
        return false;
    }
    segments.iter().all(|seg| {
        !seg.is_empty()
            && *seg != "."
            && *seg != ".."
            && !seg.starts_with('.')
            && !seg.ends_with('.')
    })
}

#[must_use]
pub fn is_lower_hex_sha256(value: &str) -> bool {
    value.len() == 64
        && value
            .bytes()
            .all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// Docker mount specification for one air-gapped `run_skill_script` container.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SkillScriptDockerMount {
    pub destination: String,
    pub read_only: bool,
    pub noexec: bool,
    pub quota_bytes: Option<u64>,
}

/// Hardened Docker execution plan for air-gapped skill scripts.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SkillScriptDockerPlan {
    pub user: String,
    pub network_mode: String,
    pub network_disabled: bool,
    pub read_only_rootfs: bool,
    pub cap_drop: Vec<String>,
    pub security_opt: Vec<String>,
    pub env: Vec<String>,
    pub mounts: Vec<SkillScriptDockerMount>,
    pub tmpfs: BTreeMap<String, String>,
    pub pids_limit: i64,
}

impl SkillScriptDockerPlan {
    /// Construct the fail-closed air-gapped Docker plan for `spec`.
    ///
    /// # Errors
    /// Returns [`SkillScriptSpecError`] if `spec` is invalid or non-air-gapped.
    pub fn for_spec(spec: &SkillScriptSpec) -> Result<Self, SkillScriptSpecError> {
        spec.validate()?;
        let mounts = vec![
            SkillScriptDockerMount {
                destination: "/workspace/skill".to_owned(),
                read_only: true,
                noexec: false,
                quota_bytes: None,
            },
            SkillScriptDockerMount {
                destination: "/workspace/skill/references".to_owned(),
                read_only: true,
                noexec: true,
                quota_bytes: None,
            },
            SkillScriptDockerMount {
                destination: "/workspace/skill/assets".to_owned(),
                read_only: true,
                noexec: true,
                quota_bytes: None,
            },
            SkillScriptDockerMount {
                destination: "/workspace/in".to_owned(),
                read_only: true,
                noexec: true,
                quota_bytes: Some(SKILL_SCRIPT_IN_MAX_BYTES),
            },
            SkillScriptDockerMount {
                destination: "/workspace/out".to_owned(),
                read_only: false,
                noexec: true,
                quota_bytes: Some(SKILL_SCRIPT_OUT_QUOTA_BYTES),
            },
        ];
        let mut tmpfs = BTreeMap::new();
        tmpfs.insert(
            "/workspace/tmp".to_owned(),
            format!(
                "rw,noexec,nosuid,nodev,size={SKILL_SCRIPT_TMPFS_BYTES},uid={SKILL_SCRIPT_UID},gid={SKILL_SCRIPT_GID},mode=0700"
            ),
        );
        Ok(Self {
            user: format!("{SKILL_SCRIPT_UID}:{SKILL_SCRIPT_GID}"),
            network_mode: "none".to_owned(),
            network_disabled: true,
            read_only_rootfs: true,
            cap_drop: vec!["ALL".to_owned()],
            security_opt: vec!["no-new-privileges:true".to_owned()],
            env: Vec::new(),
            mounts,
            tmpfs,
            pids_limit: 64,
        })
    }
}

/// One inspected output file produced inside `/workspace/out`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct InspectedOutputFile {
    pub path: String,
    pub mime_type: String,
    pub kind: String,
    pub size_bytes: u64,
    pub sha256: String,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct InspectedOutputEntry {
    pub file: InspectedOutputFile,
    pub bytes: Vec<u8>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SkillOutputInspection {
    pub files: Vec<InspectedOutputEntry>,
    pub output_manifest_sha256: String,
}

#[derive(Debug, thiserror::Error, PartialEq, Eq)]
pub enum OutputInspectionError {
    #[error("symlink or hardlink or special file forbidden in /workspace/out: {0}")]
    UnsafeFilesystemObject(String),
    #[error("forbidden or invalid output path: {0}")]
    InvalidPath(String),
    #[error("case-insensitive output path collision: {0}")]
    CaseCollision(String),
    #[error("output file count or byte quota exceeded")]
    QuotaExceeded,
    #[error("forbidden file extension or magic signature in output: {0}")]
    ForbiddenExecutableOrType(String),
    #[error("ZIP/OOXML security check failed for {0}: {1}")]
    UnsafeArchive(String, &'static str),
    #[error("image dimensions exceed pixel-flood guard or failed header decode: {0}")]
    UnsafeImage(String),
    #[error("failed reading output directory")]
    Io,
}

/// Inspect every entry in `out_dir` (`/workspace/out`) BEFORE the Worker uploads
/// anything to artifact storage. Rejects symlinks, hardlinks (`nlink != 1`),
/// special files, dotfiles, traversal, case collisions, executables/scripts,
/// ZIP bombs, encrypted archives, VBA macros, and image pixel floods.
///
/// # Errors
/// Returns [`OutputInspectionError`] if any file violates security policy.
pub fn inspect_skill_output_dir(
    out_dir: &Path,
) -> Result<SkillOutputInspection, OutputInspectionError> {
    let meta = std::fs::symlink_metadata(out_dir).map_err(|_| OutputInspectionError::Io)?;
    if meta.file_type().is_symlink() || !meta.file_type().is_dir() {
        return Err(OutputInspectionError::UnsafeFilesystemObject(
            "/workspace/out".to_owned(),
        ));
    }
    let mut entries = Vec::new();
    let mut lower_paths = BTreeSet::new();
    let mut total_bytes = 0_u64;
    walk_output_dir(
        out_dir,
        out_dir,
        0,
        &mut lower_paths,
        &mut total_bytes,
        &mut entries,
    )?;
    entries.sort_by(|a, b| a.file.path.cmp(&b.file.path));
    let manifest_records: Vec<InspectedOutputFile> =
        entries.iter().map(|e| e.file.clone()).collect();
    let output_manifest_sha256 =
        compute_output_manifest_sha256(&manifest_records).map_err(|_| OutputInspectionError::Io)?;
    Ok(SkillOutputInspection {
        files: entries,
        output_manifest_sha256,
    })
}

/// Deterministic digest over a sorted slice of inspected output artifact records.
///
/// # Errors
/// Returns an error if serialization fails.
pub fn compute_output_manifest_sha256(
    artifacts: &[InspectedOutputFile],
) -> Result<String, &'static str> {
    let mut sorted = artifacts.to_vec();
    sorted.sort_by(|a, b| a.path.cmp(&b.path));
    let manifest_json = serde_json::to_vec(&sorted).map_err(|_| "manifest_serialize_failed")?;
    let mut hasher = Sha256::new();
    hasher.update(SKILL_OUTPUT_MANIFEST_DOMAIN);
    hasher.update(&manifest_json);
    Ok(hex_lower(&hasher.finalize()))
}

fn walk_output_dir(
    root: &Path,
    current: &Path,
    depth: usize,
    lower_paths: &mut BTreeSet<String>,
    total_bytes: &mut u64,
    out: &mut Vec<InspectedOutputEntry>,
) -> Result<(), OutputInspectionError> {
    if depth > SKILL_SCRIPT_MAX_OUTPUT_DEPTH {
        return Err(OutputInspectionError::InvalidPath("depth > 4".to_owned()));
    }
    let read_dir = std::fs::read_dir(current).map_err(|_| OutputInspectionError::Io)?;
    let mut children = Vec::new();
    for entry_res in read_dir {
        let entry = entry_res.map_err(|_| OutputInspectionError::Io)?;
        children.push(entry.path());
    }
    children.sort();
    for child in children {
        let meta = std::fs::symlink_metadata(&child).map_err(|_| OutputInspectionError::Io)?;
        let ftype = meta.file_type();
        let rel = child
            .strip_prefix(root)
            .map_err(|_| OutputInspectionError::Io)?;
        let rel_str = rel
            .to_str()
            .ok_or_else(|| OutputInspectionError::InvalidPath("non-utf8 path".to_owned()))?
            .replace('\\', "/");
        if ftype.is_symlink() || (!ftype.is_file() && !ftype.is_dir()) {
            return Err(OutputInspectionError::UnsafeFilesystemObject(rel_str));
        }
        if !valid_clean_rel_path(
            &rel_str,
            SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
            SKILL_SCRIPT_MAX_OUTPUT_DEPTH,
        ) {
            return Err(OutputInspectionError::InvalidPath(rel_str));
        }
        if ftype.is_dir() {
            walk_output_dir(root, &child, depth + 1, lower_paths, total_bytes, out)?;
            continue;
        }
        #[cfg(unix)]
        {
            use std::os::unix::fs::MetadataExt as _;
            if meta.nlink() != 1 {
                return Err(OutputInspectionError::UnsafeFilesystemObject(rel_str));
            }
        }
        if !lower_paths.insert(rel_str.to_lowercase()) {
            return Err(OutputInspectionError::CaseCollision(rel_str));
        }
        if out.len() >= SKILL_SCRIPT_MAX_OUTPUT_FILES {
            return Err(OutputInspectionError::QuotaExceeded);
        }
        let file_len = meta.len();
        if file_len > SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES {
            return Err(OutputInspectionError::QuotaExceeded);
        }
        *total_bytes = total_bytes
            .checked_add(file_len)
            .filter(|&total| total <= SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES)
            .ok_or(OutputInspectionError::QuotaExceeded)?;
        let bytes = read_bounded_regular_file(&child, SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES)?;
        if u64::try_from(bytes.len()).unwrap_or(u64::MAX) > SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES {
            return Err(OutputInspectionError::QuotaExceeded);
        }
        let entry = inspect_single_output_bytes(&rel_str, bytes)?;
        out.push(entry);
    }
    Ok(())
}

fn read_bounded_regular_file(path: &Path, cap: u64) -> Result<Vec<u8>, OutputInspectionError> {
    let mut file = std::fs::File::open(path).map_err(|_| OutputInspectionError::Io)?;
    let mut buf = Vec::new();
    let mut limited = (&mut file).take(cap + 1);
    limited
        .read_to_end(&mut buf)
        .map_err(|_| OutputInspectionError::Io)?;
    if u64::try_from(buf.len()).unwrap_or(u64::MAX) > cap {
        return Err(OutputInspectionError::QuotaExceeded);
    }
    Ok(buf)
}

/// Inspect an in-memory output artifact candidate against the exact same rules
/// applied to `/workspace/out` files.
///
/// # Errors
/// Returns [`OutputInspectionError`] for disallowed extensions, native binaries,
/// archive hazards, or image pixel floods.
pub fn inspect_single_output_bytes(
    rel_path: &str,
    bytes: Vec<u8>,
) -> Result<InspectedOutputEntry, OutputInspectionError> {
    if !valid_clean_rel_path(
        rel_path,
        SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
        SKILL_SCRIPT_MAX_OUTPUT_DEPTH,
    ) {
        return Err(OutputInspectionError::InvalidPath(rel_path.to_owned()));
    }
    let ext = rel_path
        .rsplit_once('.')
        .map(|(_, e)| e.to_ascii_lowercase())
        .ok_or_else(|| OutputInspectionError::ForbiddenExecutableOrType(rel_path.to_owned()))?;
    if BLOCKED_EXECUTABLE_EXTENSIONS.contains(&ext.as_str()) {
        return Err(OutputInspectionError::ForbiddenExecutableOrType(
            rel_path.to_owned(),
        ));
    }
    let (_, mime_type, kind) = ALLOWED_OUTPUT_EXTENSIONS
        .iter()
        .find(|(allowed_ext, _, _)| *allowed_ext == ext)
        .copied()
        .ok_or_else(|| OutputInspectionError::ForbiddenExecutableOrType(rel_path.to_owned()))?;

    if has_executable_magic(&bytes) {
        return Err(OutputInspectionError::ForbiddenExecutableOrType(
            rel_path.to_owned(),
        ));
    }
    verify_magic_and_structure(rel_path, &ext, &bytes)?;

    let size_bytes =
        u64::try_from(bytes.len()).map_err(|_| OutputInspectionError::QuotaExceeded)?;
    if size_bytes > SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES {
        return Err(OutputInspectionError::QuotaExceeded);
    }
    let sha256 = hex_lower(&Sha256::digest(&bytes));
    Ok(InspectedOutputEntry {
        file: InspectedOutputFile {
            path: rel_path.to_owned(),
            mime_type: mime_type.to_owned(),
            kind: kind.to_owned(),
            size_bytes,
            sha256,
        },
        bytes,
    })
}

#[cfg(feature = "sandbox-supervisor")]
pub(crate) fn allowed_output_mime_and_kind(rel_path: &str) -> Option<(&'static str, &'static str)> {
    let ext = rel_path
        .rsplit_once('.')
        .map(|(_, e)| e.to_ascii_lowercase())?;
    ALLOWED_OUTPUT_EXTENSIONS
        .iter()
        .find(|(allowed_ext, _, _)| *allowed_ext == ext)
        .map(|(_, mime_type, kind)| (*mime_type, *kind))
}

fn has_executable_magic(bytes: &[u8]) -> bool {
    bytes.starts_with(b"\x7fELF")
        || bytes.starts_with(b"MZ")
        || bytes.starts_with(b"#!")
        || bytes.starts_with(&[0xfe, 0xed, 0xfa, 0xce])
        || bytes.starts_with(&[0xfe, 0xed, 0xfa, 0xcf])
        || bytes.starts_with(&[0xce, 0xfa, 0xed, 0xfe])
        || bytes.starts_with(&[0xcf, 0xfa, 0xed, 0xfe])
        || bytes.starts_with(&[0xca, 0xfe, 0xba, 0xbe])
        || bytes.starts_with(&[0xbe, 0xba, 0xfe, 0xca])
}

fn verify_magic_and_structure(
    rel_path: &str,
    ext: &str,
    bytes: &[u8],
) -> Result<(), OutputInspectionError> {
    match ext {
        "pdf" => {
            if !bytes.starts_with(b"%PDF-") {
                return Err(OutputInspectionError::ForbiddenExecutableOrType(
                    rel_path.to_owned(),
                ));
            }
        }
        "png" => {
            if !bytes.starts_with(b"\x89PNG\r\n\x1a\n") {
                return Err(OutputInspectionError::ForbiddenExecutableOrType(
                    rel_path.to_owned(),
                ));
            }
            verify_image_dimensions(rel_path, image::ImageFormat::Png, bytes)?;
        }
        "jpg" => {
            if !bytes.starts_with(&[0xff, 0xd8, 0xff]) {
                return Err(OutputInspectionError::ForbiddenExecutableOrType(
                    rel_path.to_owned(),
                ));
            }
            verify_image_dimensions(rel_path, image::ImageFormat::Jpeg, bytes)?;
        }
        "webp" => {
            if bytes.len() < 12 || &bytes[..4] != b"RIFF" || &bytes[8..12] != b"WEBP" {
                return Err(OutputInspectionError::ForbiddenExecutableOrType(
                    rel_path.to_owned(),
                ));
            }
            verify_image_dimensions(rel_path, image::ImageFormat::WebP, bytes)?;
        }
        "zip" | "pptx" | "docx" | "xlsx" => {
            if !bytes.starts_with(b"PK\x03\x04") {
                return Err(OutputInspectionError::ForbiddenExecutableOrType(
                    rel_path.to_owned(),
                ));
            }
            verify_zip_or_ooxml(rel_path, ext, bytes)?;
        }
        "json" => {
            let text = std::str::from_utf8(bytes).map_err(|_| {
                OutputInspectionError::ForbiddenExecutableOrType(rel_path.to_owned())
            })?;
            if text.contains('\0') || serde_json::from_str::<serde_json::Value>(text).is_err() {
                return Err(OutputInspectionError::ForbiddenExecutableOrType(
                    rel_path.to_owned(),
                ));
            }
        }
        "yaml" => {
            let text = std::str::from_utf8(bytes).map_err(|_| {
                OutputInspectionError::ForbiddenExecutableOrType(rel_path.to_owned())
            })?;
            if text.contains('\0') || text.contains("!!python") {
                return Err(OutputInspectionError::ForbiddenExecutableOrType(
                    rel_path.to_owned(),
                ));
            }
        }
        "csv" | "md" | "txt" | "html" => {
            let text = std::str::from_utf8(bytes).map_err(|_| {
                OutputInspectionError::ForbiddenExecutableOrType(rel_path.to_owned())
            })?;
            if text.contains('\0') {
                return Err(OutputInspectionError::ForbiddenExecutableOrType(
                    rel_path.to_owned(),
                ));
            }
        }
        "svg" => {
            let text = std::str::from_utf8(bytes).map_err(|_| {
                OutputInspectionError::ForbiddenExecutableOrType(rel_path.to_owned())
            })?;
            if text.contains('\0') || !text.to_ascii_lowercase().contains("<svg") {
                return Err(OutputInspectionError::ForbiddenExecutableOrType(
                    rel_path.to_owned(),
                ));
            }
        }
        _ => {
            return Err(OutputInspectionError::ForbiddenExecutableOrType(
                rel_path.to_owned(),
            ));
        }
    }
    Ok(())
}

fn verify_image_dimensions(
    rel_path: &str,
    format: image::ImageFormat,
    bytes: &[u8],
) -> Result<(), OutputInspectionError> {
    if format == image::ImageFormat::Png && is_animated_apng(bytes) {
        return Err(OutputInspectionError::UnsafeImage(rel_path.to_owned()));
    }
    if format == image::ImageFormat::WebP && is_animated_webp(bytes) {
        return Err(OutputInspectionError::UnsafeImage(rel_path.to_owned()));
    }
    let reader = image::ImageReader::with_format(Cursor::new(bytes), format);
    let (width, height) = reader
        .into_dimensions()
        .map_err(|_| OutputInspectionError::UnsafeImage(rel_path.to_owned()))?;
    if width == 0
        || height == 0
        || width > SKILL_SCRIPT_MAX_IMAGE_DIM
        || height > SKILL_SCRIPT_MAX_IMAGE_DIM
        || u64::from(width) * u64::from(height) > SKILL_SCRIPT_MAX_IMAGE_PIXELS
    {
        return Err(OutputInspectionError::UnsafeImage(rel_path.to_owned()));
    }
    Ok(())
}

fn is_animated_apng(bytes: &[u8]) -> bool {
    if !bytes.starts_with(b"\x89PNG\r\n\x1a\n") {
        return false;
    }
    let mut pos = 8_usize;
    while pos + 8 <= bytes.len() {
        let len = u32::from_be_bytes([bytes[pos], bytes[pos + 1], bytes[pos + 2], bytes[pos + 3]])
            as usize;
        let kind = &bytes[pos + 4..pos + 8];
        if kind == b"acTL" {
            return true;
        }
        if kind == b"IDAT" || kind == b"IEND" {
            break;
        }
        let Some(next) = pos.checked_add(12).and_then(|v| v.checked_add(len)) else {
            break;
        };
        pos = next;
    }
    false
}

fn is_animated_webp(bytes: &[u8]) -> bool {
    if bytes.len() < 30 || &bytes[..4] != b"RIFF" || &bytes[8..12] != b"WEBP" {
        return false;
    }
    let mut pos = 12_usize;
    while pos + 8 <= bytes.len() {
        let chunk_id = &bytes[pos..pos + 4];
        let chunk_len = u32::from_le_bytes([
            bytes[pos + 4],
            bytes[pos + 5],
            bytes[pos + 6],
            bytes[pos + 7],
        ]) as usize;
        if chunk_id == b"VP8X" {
            if let Some(&flags) = bytes.get(pos + 8)
                && (flags & 0x02) != 0
            {
                return true;
            }
            return false;
        }
        let padded = chunk_len.saturating_add(chunk_len & 1);
        let Some(next) = pos.checked_add(8).and_then(|v| v.checked_add(padded)) else {
            break;
        };
        pos = next;
    }
    false
}

fn valid_ooxml_or_zip_entry_path(path: &str, is_ooxml: bool) -> bool {
    if valid_clean_rel_path(path, 512, 16) {
        return true;
    }
    if !is_ooxml
        || path.is_empty()
        || path.len() > 512
        || path.starts_with('/')
        || path.contains('\\')
        || path.bytes().any(|b| b.is_ascii_control())
    {
        return false;
    }
    let segs: Vec<&str> = path.split('/').collect();
    if segs.is_empty() || segs.len() > 16 {
        return false;
    }
    for (idx, seg) in segs.iter().enumerate() {
        if seg.is_empty() || matches!(*seg, "." | "..") || seg.ends_with('.') {
            return false;
        }
        if seg.starts_with('.') {
            let is_rels_file =
                idx + 1 == segs.len() && *seg == ".rels" && idx > 0 && segs[idx - 1] == "_rels";
            if !is_rels_file {
                return false;
            }
        }
    }
    true
}

fn verify_zip_or_ooxml(
    rel_path: &str,
    ext: &str,
    bytes: &[u8],
) -> Result<(), OutputInspectionError> {
    let is_ooxml = matches!(ext, "docx" | "xlsx" | "pptx");
    let mut archive = zip::ZipArchive::new(Cursor::new(bytes))
        .map_err(|_| OutputInspectionError::UnsafeArchive(rel_path.to_owned(), "invalid_zip"))?;
    if archive.len() > SKILL_SCRIPT_MAX_ZIP_ENTRIES {
        return Err(OutputInspectionError::UnsafeArchive(
            rel_path.to_owned(),
            "too_many_entries",
        ));
    }
    let mut declared_total_unpacked = 0_u64;
    let mut actual_total_unpacked = 0_u64;
    let mut scratch = [0_u8; 8192];
    for idx in 0..archive.len() {
        let mut entry = archive.by_index(idx).map_err(|err| match err {
            zip::result::ZipError::UnsupportedArchive(msg) if msg.contains("encrypted") => {
                OutputInspectionError::UnsafeArchive(rel_path.to_owned(), "encrypted_entry")
            }
            _ => OutputInspectionError::UnsafeArchive(rel_path.to_owned(), "corrupt_entry"),
        })?;
        verify_zip_entry(
            rel_path,
            is_ooxml,
            &mut entry,
            &mut scratch,
            &mut declared_total_unpacked,
            &mut actual_total_unpacked,
        )?;
    }
    Ok(())
}

fn verify_zip_entry<R: std::io::Read>(
    rel_path: &str,
    is_ooxml: bool,
    entry: &mut zip::read::ZipFile<'_, R>,
    scratch: &mut [u8; 8192],
    declared_total_unpacked: &mut u64,
    actual_total_unpacked: &mut u64,
) -> Result<(), OutputInspectionError> {
    let bad =
        |reason: &'static str| OutputInspectionError::UnsafeArchive(rel_path.to_owned(), reason);
    if entry.encrypted() {
        return Err(bad("encrypted_entry"));
    }
    if let Some(mode) = entry.unix_mode()
        && (mode & 0o170_000) == 0o120_000
    {
        return Err(bad("symlink_entry"));
    }
    let name = entry
        .name()
        .map_err(|_| bad("invalid_utf8_entry_name"))?
        .replace('\\', "/");
    let name_trimmed = name.trim_end_matches('/');
    if !name_trimmed.is_empty() && !valid_ooxml_or_zip_entry_path(name_trimmed, is_ooxml) {
        return Err(bad("path_traversal_entry"));
    }
    let lower = name.to_ascii_lowercase();
    let macro_ext = Path::new(&lower)
        .extension()
        .and_then(|e| e.to_str())
        .is_some_and(|e| matches!(e, "xlsm" | "pptm" | "docm"));
    if lower.contains("vbaproject.bin")
        || lower.contains("vbaprojectsignature.bin")
        || lower.contains("/vba/")
        || macro_ext
    {
        return Err(bad("vba_macro_forbidden"));
    }
    let uncompressed = entry.size();
    let compressed = entry.compressed_size().max(1);
    if uncompressed > SKILL_SCRIPT_MAX_ZIP_UNPACKED_BYTES
        || uncompressed / compressed > SKILL_SCRIPT_MAX_ZIP_RATIO
    {
        return Err(bad("zip_bomb_ratio_or_size"));
    }
    *declared_total_unpacked = declared_total_unpacked
        .checked_add(uncompressed)
        .filter(|&sum| sum <= SKILL_SCRIPT_MAX_ZIP_UNPACKED_BYTES)
        .ok_or_else(|| bad("zip_bomb_total_size"))?;

    let check_content_types = is_ooxml && lower == "[content_types].xml";
    let mut content_types_buf = Vec::new();
    let mut entry_actual = 0_u64;
    loop {
        let n = entry.read(scratch).map_err(|_| bad("read_failed"))?;
        if n == 0 {
            break;
        }
        if check_content_types {
            if content_types_buf.len() + n > 512 * 1024 {
                return Err(bad("corrupt_entry"));
            }
            content_types_buf.extend_from_slice(&scratch[..n]);
        }
        let n_u64 = u64::try_from(n).unwrap_or(u64::MAX);
        entry_actual = entry_actual.saturating_add(n_u64);
        *actual_total_unpacked = actual_total_unpacked
            .checked_add(n_u64)
            .filter(|&sum| sum <= SKILL_SCRIPT_MAX_ZIP_UNPACKED_BYTES)
            .ok_or_else(|| bad("zip_bomb_actual_size"))?;
        if entry_actual / compressed > SKILL_SCRIPT_MAX_ZIP_RATIO {
            return Err(bad("zip_bomb_actual_ratio"));
        }
    }
    if check_content_types {
        let ct_lower = String::from_utf8_lossy(&content_types_buf).to_ascii_lowercase();
        if ct_lower.contains("vbaproject") || ct_lower.contains("macroenabled") {
            return Err(bad("vba_macro_forbidden"));
        }
    }
    Ok(())
}

/// Inspect a raw TAR archive exported from a container's `/workspace/out`
/// BEFORE extraction or streaming, rejecting symlinks, hardlinks, FIFOs,
/// device nodes, traversal, dotfiles, depth > 4, case collisions, > 32 files,
/// > 25 MiB/file, and > 50 MiB total.
///
/// # Errors
/// Returns [`OutputInspectionError`] on any unsafe tar entry or quota violation.
pub fn inspect_skill_output_tar(
    tar_bytes: &[u8],
) -> Result<(Vec<InspectedOutputEntry>, String), OutputInspectionError> {
    let mut archive = tar::Archive::new(Cursor::new(tar_bytes));
    let mut entries = archive
        .entries()
        .map_err(|_| OutputInspectionError::UnsafeArchive("out.tar".to_owned(), "invalid_tar"))?;
    let mut out = Vec::new();
    let mut total_bytes = 0_u64;
    let mut lower_paths = BTreeSet::new();

    for next in entries.by_ref() {
        let mut entry = next.map_err(|_| {
            OutputInspectionError::UnsafeArchive("out.tar".to_owned(), "corrupt_tar_entry")
        })?;
        let entry_type = entry.header().entry_type();
        let raw_path = entry
            .path()
            .map_err(|_| {
                OutputInspectionError::UnsafeArchive("out.tar".to_owned(), "invalid_tar_path")
            })?
            .to_string_lossy()
            .replace('\\', "/");
        let stripped = raw_path
            .strip_prefix("./")
            .unwrap_or(&raw_path)
            .strip_prefix("out/")
            .unwrap_or(raw_path.strip_prefix("./").unwrap_or(&raw_path))
            .trim_end_matches('/')
            .to_owned();
        if entry_type.is_dir() {
            if !stripped.is_empty() && stripped != "." && stripped != "out" {
                let depth = stripped.split('/').count();
                if depth > SKILL_SCRIPT_MAX_OUTPUT_DEPTH
                    || !valid_clean_rel_path(
                        &stripped,
                        SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
                        SKILL_SCRIPT_MAX_OUTPUT_DEPTH,
                    )
                {
                    return Err(OutputInspectionError::InvalidPath(stripped));
                }
            }
            continue;
        }
        if entry_type != tar::EntryType::Regular {
            return Err(OutputInspectionError::UnsafeFilesystemObject(stripped));
        }
        if !valid_clean_rel_path(
            &stripped,
            SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
            SKILL_SCRIPT_MAX_OUTPUT_DEPTH,
        ) {
            return Err(OutputInspectionError::InvalidPath(stripped));
        }
        if !lower_paths.insert(stripped.to_ascii_lowercase()) {
            return Err(OutputInspectionError::CaseCollision(stripped));
        }
        if out.len() >= SKILL_SCRIPT_MAX_OUTPUT_FILES {
            return Err(OutputInspectionError::QuotaExceeded);
        }
        let declared_size = entry.size();
        if declared_size > SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES {
            return Err(OutputInspectionError::QuotaExceeded);
        }
        total_bytes = total_bytes
            .checked_add(declared_size)
            .filter(|&sum| sum <= SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES)
            .ok_or(OutputInspectionError::QuotaExceeded)?;
        let mut buf =
            Vec::with_capacity(usize::try_from(declared_size.min(64 * 1024)).unwrap_or(0));
        let n = (&mut entry)
            .take(SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES + 1)
            .read_to_end(&mut buf)
            .map_err(|_| OutputInspectionError::UnsafeFilesystemObject(stripped.clone()))?;
        if u64::try_from(n).unwrap_or(u64::MAX) > SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES {
            return Err(OutputInspectionError::QuotaExceeded);
        }
        out.push(inspect_single_output_bytes(&stripped, buf)?);
    }

    out.sort_by(|a, b| a.file.path.cmp(&b.file.path));
    let manifest_files: Vec<_> = out.iter().map(|e| e.file.clone()).collect();
    let manifest_sha256 = compute_output_manifest_sha256(&manifest_files)
        .map_err(|_| OutputInspectionError::QuotaExceeded)?;
    Ok((out, manifest_sha256))
}

#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct SkillScriptUploadedArtifact {
    pub artifact_id: String,
    pub bucket: String,
    pub object_key: String,
    pub item_uuid: String,
    pub file: InspectedOutputFile,
}

/// Persisted receipt returned by Supervisor & reconciled across Worker crashes.
#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct SkillScriptExecutionReceipt {
    pub status: String,
    pub exit_code: i32,
    pub duration_ms: u64,
    pub stdout_summary: String,
    pub stderr_summary: String,
    pub output_manifest_sha256: String,
    pub artifacts: Vec<InspectedOutputFile>,
}

impl SkillScriptExecutionReceipt {
    /// Validate that a persisted receipt matches the exact SHA-256 of its
    /// declared `artifacts` manifest and obeys output caps.
    ///
    /// # Errors
    /// Returns a stable error tag when manifest or bounds drift.
    pub fn validate_terminal(&self) -> Result<(), &'static str> {
        if !matches!(
            self.status.as_str(),
            "completed" | "failed" | "timeout" | "output_limit"
        ) {
            return Err("invalid_status");
        }
        if !is_lower_hex_sha256(&self.output_manifest_sha256)
            || self.artifacts.len() > SKILL_SCRIPT_MAX_OUTPUT_FILES
        {
            return Err("invalid_manifest");
        }
        for artifact in &self.artifacts {
            if !valid_clean_rel_path(
                &artifact.path,
                SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
                SKILL_SCRIPT_MAX_OUTPUT_DEPTH,
            ) || !is_lower_hex_sha256(&artifact.sha256)
            {
                return Err("invalid_artifact_entry");
            }
        }
        let expected = compute_output_manifest_sha256(&self.artifacts)?;
        if expected != self.output_manifest_sha256 {
            return Err("manifest_digest_mismatch");
        }
        Ok(())
    }
}

/// Output artifact entry emitted by `elitea-code-execute` (`SkillScriptReceipt`).
#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct RunnerOutputManifestItem {
    pub path: String,
    pub size_bytes: u64,
    pub sha256: String,
}

/// Raw inner receipt written by `elitea-code-execute` and wrapped inside PID-1
/// `Receipt.stdout`.
#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct RunnerSkillScriptReceipt {
    pub revision: u8,
    pub status: String,
    pub exit_code: i32,
    pub duration_ms: u64,
    pub stdout: String,
    pub stderr: String,
    pub output_manifest: Vec<RunnerOutputManifestItem>,
}

impl RunnerSkillScriptReceipt {
    /// Validate bounds and path/digest invariants on a raw runner skill receipt.
    ///
    /// # Errors
    /// Returns a stable error tag if any bound, status, path, or digest is invalid.
    pub fn validate(&self) -> Result<(), &'static str> {
        if self.revision != 1
            || !matches!(
                self.status.as_str(),
                "completed" | "failed" | "timeout" | "output_limit"
            )
        {
            return Err("invalid_runner_status");
        }
        if self.output_manifest.len() > SKILL_SCRIPT_MAX_OUTPUT_FILES {
            return Err("too_many_output_manifest_entries");
        }
        let mut total_bytes = 0_u64;
        let mut lower_paths = BTreeSet::new();
        for item in &self.output_manifest {
            if !valid_clean_rel_path(
                &item.path,
                SKILL_SCRIPT_MAX_OUTPUT_PATH_BYTES,
                SKILL_SCRIPT_MAX_OUTPUT_DEPTH,
            ) || !is_lower_hex_sha256(&item.sha256)
                || item.size_bytes > SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES
                || !lower_paths.insert(item.path.to_ascii_lowercase())
            {
                return Err("invalid_runner_manifest_item");
            }
            total_bytes = total_bytes
                .checked_add(item.size_bytes)
                .filter(|&sum| sum <= SKILL_SCRIPT_MAX_OUTPUT_TOTAL_BYTES)
                .ok_or("runner_manifest_quota_exceeded")?;
        }
        Ok(())
    }
}

/// Either a supervisor-normalized `SkillScriptExecutionReceipt` or an inner
/// `elitea-code-execute` `RunnerSkillScriptReceipt`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ParsedSkillReceipt {
    Execution(SkillScriptExecutionReceipt),
    Runner(RunnerSkillScriptReceipt),
}

/// Extract either a normalized `SkillScriptExecutionReceipt` or a raw runner
/// `SkillScriptReceipt` from a sandbox receipt JSON payload.
///
/// # Errors
/// Returns an error tag when JSON parsing or structural validation fails.
pub fn parse_any_skill_receipt(
    receipt_bytes: &[u8],
) -> Result<Option<ParsedSkillReceipt>, &'static str> {
    let value: serde_json::Value =
        serde_json::from_slice(receipt_bytes).map_err(|_| "invalid_receipt_json")?;
    if value.get("output_manifest_sha256").is_some() {
        let parsed: SkillScriptExecutionReceipt =
            serde_json::from_value(value).map_err(|_| "invalid_skill_receipt")?;
        parsed.validate_terminal()?;
        return Ok(Some(ParsedSkillReceipt::Execution(parsed)));
    }
    if let Some(stdout) = value.get("stdout").and_then(serde_json::Value::as_str)
        && let Ok(inner) = serde_json::from_str::<serde_json::Value>(stdout)
    {
        if inner.get("output_manifest_sha256").is_some() {
            let parsed: SkillScriptExecutionReceipt =
                serde_json::from_value(inner).map_err(|_| "invalid_skill_receipt")?;
            parsed.validate_terminal()?;
            return Ok(Some(ParsedSkillReceipt::Execution(parsed)));
        }
        if inner.get("output_manifest").is_some() {
            let parsed: RunnerSkillScriptReceipt =
                serde_json::from_value(inner).map_err(|_| "invalid_runner_skill_receipt")?;
            parsed.validate()?;
            return Ok(Some(ParsedSkillReceipt::Runner(parsed)));
        }
    }
    Ok(None)
}

/// Extract a validated `SkillScriptExecutionReceipt` from supervisor receipt JSON
/// (handling both outer `elitea-code-runner` `stdout` wrappers and direct receipts).
///
/// # Errors
/// Returns an error tag when the JSON is malformed or receipt invariants fail.
pub fn parse_skill_receipt_value(
    receipt_bytes: &[u8],
) -> Result<Option<SkillScriptExecutionReceipt>, &'static str> {
    match parse_any_skill_receipt(receipt_bytes)? {
        Some(ParsedSkillReceipt::Execution(parsed)) => Ok(Some(parsed)),
        Some(ParsedSkillReceipt::Runner(_)) => Err("unnormalized_runner_receipt"),
        None => Ok(None),
    }
}

/// Redact secrets/tokens and bound stdout/stderr summaries cleanly.
#[must_use]
pub fn redact_and_bound_output(raw: &str, max_bytes: usize) -> String {
    let mut cleaned = String::with_capacity(raw.len().min(max_bytes));
    for ch in raw.chars() {
        if ch.is_control() && !matches!(ch, '\n' | '\t') {
            continue;
        }
        cleaned.push(ch);
    }
    let redacted = redact_secret_patterns(&cleaned);
    if redacted.len() <= max_bytes {
        return redacted;
    }
    let mut end = max_bytes;
    while end > 0 && !redacted.is_char_boundary(end) {
        end -= 1;
    }
    let mut out = redacted[..end].to_owned();
    out.push_str("\n...[truncated]");
    out
}

fn redact_secret_patterns(input: &str) -> String {
    let mut out = String::with_capacity(input.len());
    for line in input.split_inclusive('\n') {
        let lower = line.to_ascii_lowercase();
        if lower.contains("bearer ")
            || lower.contains("sk-")
            || lower.contains("ghp_")
            || lower.contains("xoxb-")
            || lower.contains("authorization:")
            || lower.contains("password=")
            || lower.contains("api_key=")
        {
            out.push_str("[REDACTED]\n");
        } else {
            out.push_str(line);
        }
    }
    out
}

#[must_use]
pub fn hex_lower(bytes: &[u8]) -> String {
    use std::fmt::Write as _;
    let mut out = String::with_capacity(bytes.len() * 2);
    for b in bytes {
        let _ = write!(out, "{b:02x}");
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Write as _;

    fn valid_spec() -> SkillScriptSpec {
        SkillScriptSpec {
            skill_version_id: SkillVersionId::from_test_number(42),
            manifest_sha256: "a".repeat(64),
            script_path: "scripts/build_report.py".to_owned(),
            args: vec!["--mode".to_owned(), "fast".to_owned()],
            input_artifacts: vec![SkillScriptInputArtifact {
                artifact_id: "att-1".to_owned(),
                path: "data/input.csv".to_owned(),
                sha256: "b".repeat(64),
                size_bytes: 128,
            }],
            env_empty: true,
            network_none: true,
            dependency_bundle_sha256: None,
            timeout_seconds: 30,
            stdin_sha256: None,
        }
    }

    #[test]
    fn validates_script_path_and_airgap_flags() {
        assert!(valid_spec().validate().is_ok());

        let mut bad = valid_spec();
        bad.script_path = "references/hack.py".to_owned();
        assert_eq!(bad.validate(), Err(SkillScriptSpecError::InvalidScriptPath));

        let mut traversal = valid_spec();
        traversal.script_path = "scripts/../evil.py".to_owned();
        assert_eq!(
            traversal.validate(),
            Err(SkillScriptSpecError::InvalidScriptPath)
        );

        let mut no_airgap = valid_spec();
        no_airgap.network_none = false;
        assert_eq!(
            no_airgap.validate(),
            Err(SkillScriptSpecError::AirGapRequired)
        );

        let mut no_empty_env = valid_spec();
        no_empty_env.env_empty = false;
        assert_eq!(
            no_empty_env.validate(),
            Err(SkillScriptSpecError::AirGapRequired)
        );

        let mut over_timeout = valid_spec();
        over_timeout.timeout_seconds = 121;
        assert_eq!(
            over_timeout.validate(),
            Err(SkillScriptSpecError::InvalidTimeout)
        );
    }

    #[test]
    fn docker_plan_enforces_airgap_ro_skill_noexec_mounts_and_uid_65534() {
        let plan = SkillScriptDockerPlan::for_spec(&valid_spec()).unwrap();
        assert_eq!(plan.network_mode, "none");
        assert!(plan.network_disabled);
        assert!(plan.read_only_rootfs);
        assert_eq!(plan.user, "65534:65534");
        assert_eq!(plan.env, Vec::<String>::new());
        assert_eq!(plan.cap_drop, vec!["ALL"]);
        assert!(
            plan.mounts
                .iter()
                .any(|m| { m.destination == "/workspace/skill" && m.read_only && !m.noexec })
        );
        assert!(plan.mounts.iter().any(|m| {
            m.destination == "/workspace/skill/references" && m.read_only && m.noexec
        }));
        assert!(
            plan.mounts
                .iter()
                .any(|m| { m.destination == "/workspace/skill/assets" && m.read_only && m.noexec })
        );
        assert!(
            plan.mounts
                .iter()
                .any(|m| { m.destination == "/workspace/in" && m.read_only && m.noexec })
        );
        assert!(plan.mounts.iter().any(|m| {
            m.destination == "/workspace/out"
                && !m.read_only
                && m.noexec
                && m.quota_bytes == Some(50 * 1024 * 1024)
        }));
        assert!(plan.tmpfs["/workspace/tmp"].contains("size=67108864"));
        assert!(plan.tmpfs["/workspace/tmp"].contains("noexec"));
        assert!(plan.tmpfs["/workspace/tmp"].contains("nosuid"));
        assert!(plan.tmpfs["/workspace/tmp"].contains("nodev"));
    }

    #[test]
    fn output_inspection_refuses_executables_symlinks_hardlinks_and_collisions() {
        let dir = tempfile::tempdir().unwrap();
        let out = dir.path();

        // Valid CSV passes.
        std::fs::write(out.join("summary.csv"), b"a,b\n1,2\n").unwrap();
        let ok = inspect_skill_output_dir(out).unwrap();
        assert_eq!(ok.files.len(), 1);
        assert_eq!(ok.files[0].file.mime_type, "text/csv");

        // ELF spoofed as .pdf is refused.
        let pdf = out.join("bad.pdf");
        std::fs::write(&pdf, b"\x7fELF\x02\x01\x01\x00").unwrap();
        assert!(matches!(
            inspect_skill_output_dir(out),
            Err(OutputInspectionError::ForbiddenExecutableOrType(_))
        ));
        std::fs::remove_file(&pdf).unwrap();

        // PE MZ spoofed as .txt is refused.
        let pe = out.join("bad.txt");
        std::fs::write(&pe, b"MZ\x90\x00").unwrap();
        assert!(matches!(
            inspect_skill_output_dir(out),
            Err(OutputInspectionError::ForbiddenExecutableOrType(_))
        ));
        std::fs::remove_file(&pe).unwrap();

        // Shebang script spoofed as .md is refused.
        let sh = out.join("bad.md");
        std::fs::write(&sh, b"#!/bin/sh\nid\n").unwrap();
        assert!(matches!(
            inspect_skill_output_dir(out),
            Err(OutputInspectionError::ForbiddenExecutableOrType(_))
        ));
        std::fs::remove_file(&sh).unwrap();

        // Dotfile is refused.
        let dot = out.join(".hidden.txt");
        std::fs::write(&dot, b"hidden").unwrap();
        assert!(matches!(
            inspect_skill_output_dir(out),
            Err(OutputInspectionError::InvalidPath(_))
        ));
        std::fs::remove_file(&dot).unwrap();

        // Hardlink (`nlink != 1`) & symlink are refused on Unix.
        #[cfg(unix)]
        {
            let target = out.join("summary.csv");
            let hard = out.join("hardcopy.csv");
            std::fs::hard_link(&target, &hard).unwrap();
            assert!(matches!(
                inspect_skill_output_dir(out),
                Err(OutputInspectionError::UnsafeFilesystemObject(_))
            ));
            std::fs::remove_file(&hard).unwrap();

            let sym = out.join("link.csv");
            std::os::unix::fs::symlink("/etc/passwd", &sym).unwrap();
            assert!(matches!(
                inspect_skill_output_dir(out),
                Err(OutputInspectionError::UnsafeFilesystemObject(_))
            ));
            std::fs::remove_file(&sym).unwrap();
        }
    }

    #[test]
    fn output_inspection_refuses_vba_macros_zip_bombs_and_pixel_floods() {
        // 1. OOXML with vbaProject.bin macro stream is refused.
        let mut cursor = Cursor::new(Vec::new());
        {
            let mut zw = zip::ZipWriter::new(&mut cursor);
            let opts = zip::write::SimpleFileOptions::default();
            zw.start_file("xl/vbaProject.bin", opts).unwrap();
            zw.write_all(b"macro").unwrap();
            zw.finish().unwrap();
        }
        assert!(matches!(
            inspect_single_output_bytes("report.xlsx", cursor.into_inner()),
            Err(OutputInspectionError::UnsafeArchive(
                _,
                "vba_macro_forbidden"
            ))
        ));

        // 2. Zip bomb (>200:1 ratio) is refused.
        let mut bomb = Cursor::new(Vec::new());
        {
            let mut zw = zip::ZipWriter::new(&mut bomb);
            let opts = zip::write::SimpleFileOptions::default()
                .compression_method(zip::CompressionMethod::Deflated);
            zw.start_file("zeros.txt", opts).unwrap();
            zw.write_all(&vec![b'A'; 2 * 1024 * 1024]).unwrap();
            zw.finish().unwrap();
        }
        assert!(matches!(
            inspect_single_output_bytes("archive.zip", bomb.into_inner()),
            Err(OutputInspectionError::UnsafeArchive(
                _,
                "zip_bomb_ratio_or_size" | "zip_bomb_actual_ratio"
            ))
        ));

        // 3. PNG pixel flood header (> 16,384 width) is refused without OOM decoding.
        let mut fake_png = Vec::new();
        fake_png.extend_from_slice(b"\x89PNG\r\n\x1a\n");
        fake_png.extend_from_slice(&13_u32.to_be_bytes()); // IHDR length
        fake_png.extend_from_slice(b"IHDR");
        fake_png.extend_from_slice(&20_000_u32.to_be_bytes()); // width > 16,384
        fake_png.extend_from_slice(&20_000_u32.to_be_bytes()); // height > 16,384
        fake_png.extend_from_slice(&[8, 2, 0, 0, 0]);
        fake_png.extend_from_slice(&[0, 0, 0, 0]); // dummy CRC
        assert!(matches!(
            inspect_single_output_bytes("huge.png", fake_png),
            Err(OutputInspectionError::UnsafeImage(_))
        ));

        // 4. Valid small PNG passes.
        let mut valid_png = Cursor::new(Vec::new());
        let img = image::RgbaImage::from_pixel(2, 2, image::Rgba([255, 0, 0, 255]));
        img.write_to(&mut valid_png, image::ImageFormat::Png)
            .unwrap();
        let entry =
            inspect_single_output_bytes("chart.png", valid_png.clone().into_inner()).unwrap();
        assert_eq!(entry.file.kind, "image");
        assert_eq!(entry.file.mime_type, "image/png");

        // 5. Real OOXML (.docx/.xlsx/.pptx) with _rels/.rels passes; vbaProjectSignature.bin & [Content_Types].xml macros fail.
        let mut valid_docx = Cursor::new(Vec::new());
        {
            let mut zw = zip::ZipWriter::new(&mut valid_docx);
            let opts = zip::write::SimpleFileOptions::default();
            zw.start_file("_rels/.rels", opts).unwrap();
            zw.write_all(b"<Relationships/>").unwrap();
            zw.start_file("word/_rels/document.xml.rels", opts).unwrap();
            zw.write_all(b"<Relationships/>").unwrap();
            zw.start_file("[Content_Types].xml", opts).unwrap();
            zw.write_all(
                b"<Types><Default Extension=\"xml\" ContentType=\"application/xml\"/></Types>",
            )
            .unwrap();
            zw.start_file("word/document.xml", opts).unwrap();
            zw.write_all(b"<w:document/>").unwrap();
            zw.finish().unwrap();
        }
        assert!(inspect_single_output_bytes("report.docx", valid_docx.into_inner()).is_ok());

        let mut ct_macro = Cursor::new(Vec::new());
        {
            let mut zw = zip::ZipWriter::new(&mut ct_macro);
            let opts = zip::write::SimpleFileOptions::default();
            zw.start_file("[Content_Types].xml", opts).unwrap();
            zw.write_all(b"<Types><Override PartName=\"/xl/vbaProject.bin\" ContentType=\"application/vnd.ms-office.vbaProject\"/></Types>").unwrap();
            zw.finish().unwrap();
        }
        assert!(matches!(
            inspect_single_output_bytes("sneaky.xlsx", ct_macro.into_inner()),
            Err(OutputInspectionError::UnsafeArchive(
                _,
                "vba_macro_forbidden"
            ))
        ));
    }

    #[test]
    fn output_inspection_rejects_animated_images_and_tar_symlinks() {
        let mut valid_png = Cursor::new(Vec::new());
        let img = image::RgbaImage::new(2, 2);
        img.write_to(&mut valid_png, image::ImageFormat::Png)
            .unwrap();
        let raw_png = valid_png.into_inner();
        let mut apng = Vec::new();
        apng.extend_from_slice(&raw_png[..33]);
        apng.extend_from_slice(&8_u32.to_be_bytes());
        apng.extend_from_slice(b"acTL");
        apng.extend_from_slice(&[0_u8; 12]);
        apng.extend_from_slice(&raw_png[33..]);
        assert!(matches!(
            inspect_single_output_bytes("anim.png", apng),
            Err(OutputInspectionError::UnsafeImage(_))
        ));

        let mut anim_webp = Vec::new();
        anim_webp.extend_from_slice(b"RIFF");
        anim_webp.extend_from_slice(&20_u32.to_le_bytes());
        anim_webp.extend_from_slice(b"WEBP");
        anim_webp.extend_from_slice(b"VP8X");
        anim_webp.extend_from_slice(&10_u32.to_le_bytes());
        anim_webp.extend_from_slice(&[0x02, 0, 0, 0, 1, 0, 0, 1, 0, 0]);
        assert!(matches!(
            inspect_single_output_bytes("anim.webp", anim_webp),
            Err(OutputInspectionError::UnsafeImage(_))
        ));

        // 7. Raw TAR export rejects symlinks before inspection.
        let mut tar_buf = Vec::new();
        {
            let mut builder = tar::Builder::new(&mut tar_buf);
            let mut header = tar::Header::new_gnu();
            header.set_entry_type(tar::EntryType::Symlink);
            header.set_size(0);
            header.set_mode(0o777);
            builder
                .append_link(&mut header, "./leak.txt", "/etc/passwd")
                .unwrap();
            builder.finish().unwrap();
        }
        assert!(matches!(
            inspect_skill_output_tar(&tar_buf),
            Err(OutputInspectionError::UnsafeFilesystemObject(_))
        ));
    }
}
