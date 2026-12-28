//! Air-gapped `run_skill_script` supervisor staging, verified TAR assembly,
//! receipt manifest parsing, and crash-safe `/workspace/out` artifact staging.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::{Read as _, Write as _};
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::time::{Duration, SystemTime};

use base64::Engine as _;
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

use super::request::PreparedJob;
use super::skill_script::{
    InspectedOutputEntry, InspectedOutputFile, SKILL_HYDRATION_MAX_CHUNK_BYTES, SKILL_SCRIPT_GID,
    SKILL_SCRIPT_IN_MAX_BYTES, SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES, SKILL_SCRIPT_UID,
    SkillHydrationChunk, SkillScriptSpec, compute_output_manifest_sha256, is_lower_hex_sha256,
    parse_skill_receipt_value, valid_clean_rel_path,
};

pub const SKILL_OUTPUT_TAR_MAX_BYTES: usize = 54 * 1024 * 1024;
pub const SKILL_OUTPUT_STREAM_CHUNK_BYTES: usize = 512 * 1024;
pub const SKILL_PACKAGE_MAX_TOTAL_BYTES: u64 = 16 * 1024 * 1024;
pub const SKILL_INPUT_STAGE_MAX_BYTES_PER_JOB: u64 = 80 * 1024 * 1024;
pub const SKILL_STAGING_GLOBAL_MAX_BYTES: u64 = 180 * 1024 * 1024;
pub const SKILL_STAGING_MAX_AGE_SECS: u64 = 3600;

#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
struct ManifestFileEntry {
    path: String,
    sha256: String,
    size_bytes: u64,
}

#[derive(Clone, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct SkillStagedManifest {
    pub revision: u8,
    pub output_manifest_sha256: String,
    pub files: Vec<InspectedOutputFile>,
}

#[derive(Debug)]
pub struct SkillInputStaging {
    root: PathBuf,
    write_lock: Mutex<()>,
}

impl SkillInputStaging {
    /// Create or open a private staging root for verified skill-script inputs.
    ///
    /// # Errors
    /// Returns an error string if the directory cannot be created securely.
    pub fn new(root: PathBuf) -> Result<Self, &'static str> {
        ensure_private_dir(&root)?;
        Ok(Self {
            root,
            write_lock: Mutex::new(()),
        })
    }

    fn job_dir(&self, job_key: &str, request_digest: &str) -> Result<PathBuf, &'static str> {
        if !is_lower_hex_sha256(job_key) || !is_lower_hex_sha256(request_digest) {
            return Err("invalid_job_identity");
        }
        Ok(self.root.join(format!("{job_key}_{request_digest}")))
    }

    /// Stage one chunk of a skill package or input artifact file after validating
    /// its bounds and digest upon completion.
    ///
    /// # Errors
    /// Returns an error string if the chunk violates bounds, ordering, or SHA-256.
    pub fn stage_chunk(
        &self,
        job_key: &str,
        request_digest: &str,
        chunk: &SkillHydrationChunk,
        expected_sha256: &str,
        expected_size: u64,
    ) -> Result<bool, &'static str> {
        self.stage_chunk_with_limits(
            job_key,
            request_digest,
            chunk,
            expected_sha256,
            expected_size,
            Duration::from_secs(SKILL_STAGING_MAX_AGE_SECS),
            SKILL_STAGING_GLOBAL_MAX_BYTES,
        )
    }

    #[allow(clippy::too_many_arguments)]
    pub(crate) fn stage_chunk_with_limits(
        &self,
        job_key: &str,
        request_digest: &str,
        chunk: &SkillHydrationChunk,
        expected_sha256: &str,
        expected_size: u64,
        max_age: Duration,
        global_max_bytes: u64,
    ) -> Result<bool, &'static str> {
        if chunk.revision != 1
            || !matches!(chunk.target.as_str(), "skill" | "input")
            || !valid_clean_rel_path(&chunk.path, 256, 16)
            || !is_lower_hex_sha256(&chunk.sha256)
            || chunk.sha256 != expected_sha256
            || chunk.total_size != expected_size
            || chunk.total_size > SKILL_SCRIPT_IN_MAX_BYTES
        {
            return Err("invalid_hydration_chunk");
        }
        let decoded = base64::engine::general_purpose::STANDARD
            .decode(&chunk.chunk_base64)
            .map_err(|_| "invalid_chunk_base64")?;
        if decoded.len() > SKILL_HYDRATION_MAX_CHUNK_BYTES {
            return Err("chunk_exceeds_bound");
        }
        let chunk_len = u64::try_from(decoded.len()).map_err(|_| "chunk_exceeds_bound")?;
        let end = chunk
            .offset
            .checked_add(chunk_len)
            .filter(|&end| end <= chunk.total_size)
            .ok_or("chunk_offset_out_of_bounds")?;

        let _guard = self
            .write_lock
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let dir = self.job_dir(job_key, request_digest)?;
        ensure_private_dir(&dir)?;

        let file_key = file_slot_name(&chunk.target, &chunk.sha256, &chunk.path);
        let final_path = dir.join(format!("{file_key}.bin"));
        if final_path.exists() {
            let existing = fs::read(&final_path).map_err(|_| "staged_read_failed")?;
            if u64::try_from(existing.len()).ok() == Some(expected_size)
                && sha256_lower_hex(&existing) == expected_sha256
            {
                return Ok(true);
            }
            return Err("staged_digest_conflict");
        }

        let part_path = dir.join(format!("{file_key}.part"));
        let current_len = if part_path.exists() {
            fs::metadata(&part_path)
                .map_err(|_| "staged_stat_failed")?
                .len()
        } else {
            0
        };
        if chunk.offset == current_len {
            prune_staging_dirs_with_limits(&self.root, Some(&dir), max_age, None, false)?;
            let total_root = tree_regular_bytes(&self.root)?;
            if total_root.saturating_add(chunk_len) > global_max_bytes {
                return Err("global_staging_quota_exceeded");
            }
            let total_dir = dir_regular_bytes(&dir)?;
            if total_dir.saturating_add(chunk_len) > SKILL_INPUT_STAGE_MAX_BYTES_PER_JOB {
                return Err("job_staging_quota_exceeded");
            }
            let mut f = fs::OpenOptions::new()
                .create(true)
                .append(true)
                .open(&part_path)
                .map_err(|_| "staged_open_failed")?;
            f.write_all(&decoded).map_err(|_| "staged_write_failed")?;
            f.sync_data().map_err(|_| "staged_sync_failed")?;
        } else if chunk.offset > current_len {
            return Err("chunk_gap");
        } else if end > current_len {
            return Err("chunk_overlap");
        }

        let new_len = fs::metadata(&part_path)
            .map_err(|_| "staged_stat_failed")?
            .len();
        if new_len < chunk.total_size {
            return Ok(false);
        }
        let bytes = fs::read(&part_path).map_err(|_| "staged_read_failed")?;
        if sha256_lower_hex(&bytes) != expected_sha256 {
            let _ = fs::remove_file(&part_path);
            return Err("staged_sha256_mismatch");
        }
        fs::rename(&part_path, &final_path).map_err(|_| "staged_rename_failed")?;
        Ok(true)
    }

    fn read_staged_file(
        &self,
        job_key: &str,
        request_digest: &str,
        target: &str,
        path: &str,
        expected_sha256: &str,
        expected_size: u64,
    ) -> Result<Option<Vec<u8>>, &'static str> {
        let dir = self.job_dir(job_key, request_digest)?;
        let final_path = dir.join(format!(
            "{}.bin",
            file_slot_name(target, expected_sha256, path)
        ));
        if !final_path.exists() {
            return Ok(None);
        }
        let bytes = fs::read(&final_path).map_err(|_| "staged_read_failed")?;
        if u64::try_from(bytes.len()).ok() != Some(expected_size)
            || sha256_lower_hex(&bytes) != expected_sha256
        {
            return Err("staged_sha256_mismatch");
        }
        Ok(Some(bytes))
    }

    /// Build verified `(skill_tar, input_tar)` archives from inline request entries
    /// and/or pre-staged verified chunks.
    ///
    /// # Errors
    /// Returns an error string if any declared skill/input file is missing, oversized,
    /// has invalid paths, or fails SHA-256 verification.
    pub fn build_skill_script_tars(
        &self,
        job_key: &str,
        request_digest: &str,
        job: &PreparedJob,
        spec: &SkillScriptSpec,
    ) -> Result<(Vec<u8>, Vec<u8>), &'static str> {
        spec.validate().map_err(|_| "invalid_skill_script_spec")?;
        let pkg_manifest = parse_package_manifest(job)?;
        if !pkg_manifest
            .iter()
            .any(|item| item.path == spec.script_path)
        {
            return Err("missing_target_script");
        }
        let inline_skill = parse_inline_b64_map(job.input_field("skill_files_b64"))?;
        let inline_input = parse_inline_b64_map(job.input_field("input_files_b64"))?;

        let mut skill_total = 0_u64;
        let mut skill_files = Vec::with_capacity(pkg_manifest.len());
        for entry in pkg_manifest {
            skill_total = skill_total
                .checked_add(entry.size_bytes)
                .filter(|&sum| sum <= SKILL_PACKAGE_MAX_TOTAL_BYTES)
                .ok_or("skill_package_quota_exceeded")?;
            let bytes = self.resolve_verified_bytes(
                job_key,
                request_digest,
                "skill",
                &entry.path,
                &entry.sha256,
                entry.size_bytes,
                &inline_skill,
            )?;
            let executable = entry.path.starts_with("scripts/")
                && Path::new(&entry.path)
                    .extension()
                    .is_some_and(|ext| ext.eq_ignore_ascii_case("py"));
            skill_files.push((entry.path, bytes, executable));
        }

        let mut input_total = 0_u64;
        let mut input_files = Vec::with_capacity(spec.input_artifacts.len());
        for entry in &spec.input_artifacts {
            input_total = input_total
                .checked_add(entry.size_bytes)
                .filter(|&sum| sum <= SKILL_SCRIPT_IN_MAX_BYTES)
                .ok_or("input_artifacts_quota_exceeded")?;
            let bytes = self.resolve_verified_bytes(
                job_key,
                request_digest,
                "input",
                &entry.path,
                &entry.sha256,
                entry.size_bytes,
                &inline_input,
            )?;
            input_files.push((entry.path.clone(), bytes, false));
        }

        let skill_tar = build_normalized_tar(&skill_files)?;
        let input_tar = build_normalized_tar(&input_files)?;
        Ok((skill_tar, input_tar))
    }

    #[allow(clippy::too_many_arguments)]
    fn resolve_verified_bytes(
        &self,
        job_key: &str,
        request_digest: &str,
        target: &str,
        path: &str,
        expected_sha256: &str,
        expected_size: u64,
        inline: &BTreeMap<String, Vec<u8>>,
    ) -> Result<Vec<u8>, &'static str> {
        if let Some(bytes) = self.read_staged_file(
            job_key,
            request_digest,
            target,
            path,
            expected_sha256,
            expected_size,
        )? {
            return Ok(bytes);
        }
        let Some(bytes) = inline.get(path) else {
            return Err("missing_hydrated_file");
        };
        if u64::try_from(bytes.len()).ok() != Some(expected_size)
            || sha256_lower_hex(bytes) != expected_sha256
        {
            return Err("inline_file_digest_mismatch");
        }
        Ok(bytes.clone())
    }

    /// Remove any temporary staged inputs for `job_key`/`request_digest`.
    pub fn cleanup_job(&self, job_key: &str, request_digest: &str) {
        if let Ok(dir) = self.job_dir(job_key, request_digest) {
            let _ = fs::remove_dir_all(dir);
        }
    }
}

#[derive(Debug)]
pub struct SkillOutputStaging {
    root: PathBuf,
    write_lock: Mutex<()>,
}

impl SkillOutputStaging {
    /// Create or open a private staging root for inspected `/workspace/out` files.
    ///
    /// # Errors
    /// Returns an error string if the directory cannot be created securely.
    pub fn new(root: PathBuf) -> Result<Self, &'static str> {
        ensure_private_dir(&root)?;
        Ok(Self {
            root,
            write_lock: Mutex::new(()),
        })
    }

    fn job_dir(&self, job_key: &str, request_digest: &str) -> Result<PathBuf, &'static str> {
        if !is_lower_hex_sha256(job_key) || !is_lower_hex_sha256(request_digest) {
            return Err("invalid_job_identity");
        }
        Ok(self.root.join(format!("{job_key}_{request_digest}")))
    }

    /// Persist inspected output files atomically before deleting the runtime.
    ///
    /// # Errors
    /// Returns an error string if manifest digests fail or disk persistence fails.
    pub fn stage(
        &self,
        job_key: &str,
        request_digest: &str,
        entries: &[InspectedOutputEntry],
        output_manifest_sha256: &str,
    ) -> Result<(), &'static str> {
        self.stage_with_limits(
            job_key,
            request_digest,
            entries,
            output_manifest_sha256,
            Duration::from_secs(SKILL_STAGING_MAX_AGE_SECS),
            SKILL_STAGING_GLOBAL_MAX_BYTES,
        )
    }

    pub(crate) fn stage_with_limits(
        &self,
        job_key: &str,
        request_digest: &str,
        entries: &[InspectedOutputEntry],
        output_manifest_sha256: &str,
        max_age: Duration,
        global_max_bytes: u64,
    ) -> Result<(), &'static str> {
        let mut sorted_entries = entries.to_vec();
        sorted_entries.sort_by(|a, b| a.file.path.cmp(&b.file.path));
        let manifest_files: Vec<InspectedOutputFile> =
            sorted_entries.iter().map(|e| e.file.clone()).collect();
        let computed = compute_output_manifest_sha256(&manifest_files)?;
        if computed != output_manifest_sha256 {
            return Err("output_manifest_sha256_mismatch");
        }
        let incoming_bytes = sorted_entries
            .iter()
            .try_fold(0_u64, |acc, entry| {
                u64::try_from(entry.bytes.len())
                    .ok()
                    .and_then(|n| acc.checked_add(n))
            })
            .ok_or("global_staging_quota_exceeded")?;
        if incoming_bytes > global_max_bytes {
            return Err("global_staging_quota_exceeded");
        }

        let _guard = self
            .write_lock
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        let final_dir = self.job_dir(job_key, request_digest)?;
        prune_staging_dirs_with_limits(
            &self.root,
            Some(&final_dir),
            max_age,
            Some(global_max_bytes.saturating_sub(incoming_bytes)),
            true,
        )?;
        let tmp_dir = self.root.join(format!(
            "{job_key}_{request_digest}.tmp.{}",
            std::process::id()
        ));
        if tmp_dir.exists() {
            let _ = fs::remove_dir_all(&tmp_dir);
        }
        ensure_private_dir(&tmp_dir)?;
        let files_dir = tmp_dir.join("files");
        ensure_private_dir(&files_dir)?;

        for (idx, entry) in sorted_entries.iter().enumerate() {
            if u64::try_from(entry.bytes.len()).ok() != Some(entry.file.size_bytes)
                || sha256_lower_hex(&entry.bytes) != entry.file.sha256
            {
                let _ = fs::remove_dir_all(&tmp_dir);
                return Err("output_entry_digest_mismatch");
            }
            let file_path = files_dir.join(format!("{idx:04}.bin"));
            write_private_file(&file_path, &entry.bytes)?;
        }

        let manifest = SkillStagedManifest {
            revision: 1,
            output_manifest_sha256: computed,
            files: manifest_files,
        };
        let manifest_bytes =
            serde_json::to_vec(&manifest).map_err(|_| "manifest_serialize_failed")?;
        write_private_file(&tmp_dir.join("manifest.json"), &manifest_bytes)?;

        if final_dir.exists() {
            let _ = fs::remove_dir_all(&final_dir);
        }
        fs::rename(&tmp_dir, &final_dir).map_err(|_| "output_stage_rename_failed")?;
        Ok(())
    }

    /// Read and re-verify a previously staged output manifest.
    ///
    /// # Errors
    /// Returns an error string if staged data is corrupted or tampered.
    pub fn read_manifest(
        &self,
        job_key: &str,
        request_digest: &str,
    ) -> Result<Option<SkillStagedManifest>, &'static str> {
        let dir = self.job_dir(job_key, request_digest)?;
        let manifest_path = dir.join("manifest.json");
        if !manifest_path.exists() {
            return Ok(None);
        }
        let raw = fs::read(&manifest_path).map_err(|_| "output_manifest_read_failed")?;
        let manifest: SkillStagedManifest =
            serde_json::from_slice(&raw).map_err(|_| "output_manifest_corrupt")?;
        if manifest.revision != 1
            || compute_output_manifest_sha256(&manifest.files)? != manifest.output_manifest_sha256
        {
            return Err("output_manifest_sha256_mismatch");
        }
        Ok(Some(manifest))
    }

    /// Read and verify the bytes for a single staged output file before streaming.
    ///
    /// # Errors
    /// Returns an error string if the file is missing, oversized, or fails SHA-256.
    pub fn read_file_verified(
        &self,
        job_key: &str,
        request_digest: &str,
        index: usize,
        expected: &InspectedOutputFile,
    ) -> Result<Vec<u8>, &'static str> {
        let dir = self.job_dir(job_key, request_digest)?;
        let path = dir.join("files").join(format!("{index:04}.bin"));
        let meta = fs::metadata(&path).map_err(|_| "output_file_missing")?;
        if meta.len() > SKILL_SCRIPT_MAX_OUTPUT_FILE_BYTES || meta.len() != expected.size_bytes {
            return Err("output_file_size_mismatch");
        }
        let bytes = fs::read(&path).map_err(|_| "output_file_read_failed")?;
        if u64::try_from(bytes.len()).ok() != Some(expected.size_bytes)
            || sha256_lower_hex(&bytes) != expected.sha256
        {
            return Err("output_file_sha256_mismatch");
        }
        Ok(bytes)
    }
}

/// Extract the verified `output_manifest_sha256` from a completed supervisor or
/// container receipt (supporting both direct `SkillScriptExecutionReceipt` JSON
/// and outer `elitea-code-runner` `Receipt` JSON wrapping `stdout`).
///
/// # Errors
/// Returns an error string if the skill receipt structure or digest fails validation.
pub fn extract_skill_receipt_output_manifest(
    receipt_bytes: &[u8],
) -> Result<Option<(String, Vec<InspectedOutputFile>)>, &'static str> {
    Ok(parse_skill_receipt_value(receipt_bytes)?
        .map(|parsed| (parsed.output_manifest_sha256, parsed.artifacts)))
}

/// Validate a staged chunk upload request against the signed `PreparedJob`.
///
/// # Errors
/// Returns an error string if the target file or digest is not authorized by `job`.
pub fn expected_hydrated_entry(
    job: &PreparedJob,
    spec: &SkillScriptSpec,
    target: &str,
    path: &str,
) -> Result<(String, u64), &'static str> {
    match target {
        "skill" => {
            let pkg = parse_package_manifest(job)?;
            let found = pkg
                .into_iter()
                .find(|item| item.path == path)
                .ok_or("unknown_skill_file")?;
            Ok((found.sha256, found.size_bytes))
        }
        "input" => {
            let found = spec
                .input_artifacts
                .iter()
                .find(|item| item.path == path)
                .ok_or("unknown_input_artifact")?;
            Ok((found.sha256.clone(), found.size_bytes))
        }
        _ => Err("invalid_hydration_target"),
    }
}

fn parse_package_manifest(job: &PreparedJob) -> Result<Vec<ManifestFileEntry>, &'static str> {
    let raw = job
        .input_field("skill_package_files")
        .ok_or("missing_skill_package_files")?;
    let items: Vec<ManifestFileEntry> =
        serde_json::from_value(raw.clone()).map_err(|_| "invalid_skill_package_files")?;
    let mut seen = BTreeSet::new();
    for item in &items {
        if !valid_clean_rel_path(&item.path, 256, 16)
            || !is_lower_hex_sha256(&item.sha256)
            || item.size_bytes > SKILL_PACKAGE_MAX_TOTAL_BYTES
            || !seen.insert(item.path.to_ascii_lowercase())
        {
            return Err("invalid_skill_package_entry");
        }
    }
    Ok(items)
}

fn parse_inline_b64_map(
    raw: Option<&serde_json::Value>,
) -> Result<BTreeMap<String, Vec<u8>>, &'static str> {
    let Some(val) = raw else {
        return Ok(BTreeMap::new());
    };
    let map = val.as_object().ok_or("invalid_inline_files_map")?;
    let mut out = BTreeMap::new();
    for (k, v) in map {
        if !valid_clean_rel_path(k, 256, 16) {
            return Err("invalid_inline_path");
        }
        let b64 = v.as_str().ok_or("invalid_inline_b64")?;
        let bytes = base64::engine::general_purpose::STANDARD
            .decode(b64)
            .map_err(|_| "invalid_inline_b64")?;
        out.insert(k.clone(), bytes);
    }
    Ok(out)
}

fn build_normalized_tar(entries: &[(String, Vec<u8>, bool)]) -> Result<Vec<u8>, &'static str> {
    let mut sorted = entries.to_vec();
    sorted.sort_by(|a, b| a.0.cmp(&b.0));
    let mut builder = tar::Builder::new(Vec::new());
    let mut created_dirs = BTreeSet::new();

    for (rel_path, bytes, executable) in sorted {
        if let Some((parent, _)) = rel_path.rsplit_once('/') {
            let mut prefix = String::new();
            for segment in parent.split('/') {
                if !prefix.is_empty() {
                    prefix.push('/');
                }
                prefix.push_str(segment);
                if created_dirs.insert(prefix.clone()) {
                    let mut dir_hdr = tar::Header::new_gnu();
                    dir_hdr.set_entry_type(tar::EntryType::Directory);
                    dir_hdr.set_size(0);
                    dir_hdr.set_mode(0o755);
                    dir_hdr.set_uid(u64::from(SKILL_SCRIPT_UID));
                    dir_hdr.set_gid(u64::from(SKILL_SCRIPT_GID));
                    dir_hdr.set_mtime(0);
                    dir_hdr.set_cksum();
                    builder
                        .append_data(&mut dir_hdr, &prefix, std::io::empty())
                        .map_err(|_| "tar_append_dir_failed")?;
                }
            }
        }
        let size = u64::try_from(bytes.len()).map_err(|_| "tar_entry_too_large")?;
        let mut hdr = tar::Header::new_gnu();
        hdr.set_entry_type(tar::EntryType::Regular);
        hdr.set_size(size);
        hdr.set_mode(if executable { 0o555 } else { 0o444 });
        hdr.set_uid(u64::from(SKILL_SCRIPT_UID));
        hdr.set_gid(u64::from(SKILL_SCRIPT_GID));
        hdr.set_mtime(0);
        hdr.set_cksum();
        builder
            .append_data(&mut hdr, &rel_path, bytes.as_slice())
            .map_err(|_| "tar_append_file_failed")?;
    }

    builder.into_inner().map_err(|_| "tar_finish_failed")
}

/// Default supervisor skill staging root directory derived from environment or tempdir.
#[must_use]
pub fn default_skill_staging_root(owner: &str) -> PathBuf {
    let sanitized: String = owner
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || matches!(c, '-' | '_') {
                c
            } else {
                '_'
            }
        })
        .take(48)
        .collect();
    let base = std::env::var_os("ELITEA_SANDBOX_STATE_DIR")
        .filter(|v| !v.is_empty())
        .map_or_else(std::env::temp_dir, PathBuf::from);
    base.join(format!("elitea-skill-state-{sanitized}"))
}

fn ensure_private_dir(path: &Path) -> Result<(), &'static str> {
    fs::create_dir_all(path).map_err(|_| "mkdir_failed")?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt as _;
        let _ = fs::set_permissions(path, fs::Permissions::from_mode(0o700));
    }
    Ok(())
}

fn write_private_file(path: &Path, bytes: &[u8]) -> Result<(), &'static str> {
    let mut file = fs::OpenOptions::new()
        .create(true)
        .truncate(true)
        .write(true)
        .open(path)
        .map_err(|_| "file_open_failed")?;
    file.write_all(bytes).map_err(|_| "file_write_failed")?;
    file.sync_data().map_err(|_| "file_sync_failed")?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt as _;
        let _ = fs::set_permissions(path, fs::Permissions::from_mode(0o600));
    }
    Ok(())
}

fn dir_regular_bytes(dir: &Path) -> Result<u64, &'static str> {
    let mut sum = 0_u64;
    for entry in fs::read_dir(dir).map_err(|_| "readdir_failed")? {
        let entry = entry.map_err(|_| "readdir_failed")?;
        if let Ok(meta) = entry.metadata()
            && meta.is_file()
        {
            sum = sum.saturating_add(meta.len());
        }
    }
    Ok(sum)
}

fn tree_regular_bytes(dir: &Path) -> Result<u64, &'static str> {
    let mut sum = 0_u64;
    for entry in fs::read_dir(dir).map_err(|_| "readdir_failed")? {
        let entry = entry.map_err(|_| "readdir_failed")?;
        let Ok(meta) = entry.metadata() else {
            continue;
        };
        if meta.is_file() {
            sum = sum.saturating_add(meta.len());
        } else if meta.is_dir() {
            sum = sum.saturating_add(tree_regular_bytes(&entry.path())?);
        }
    }
    Ok(sum)
}

fn prune_staging_dirs_with_limits(
    root: &Path,
    preserve: Option<&Path>,
    max_age: Duration,
    max_bytes_after_prune: Option<u64>,
    allow_lru: bool,
) -> Result<(), &'static str> {
    let now = SystemTime::now();
    let mut active: Vec<(SystemTime, u64, PathBuf)> = Vec::new();
    let mut total_bytes = 0_u64;

    for entry in fs::read_dir(root).map_err(|_| "readdir_failed")? {
        let entry = entry.map_err(|_| "readdir_failed")?;
        let path = entry.path();
        if preserve == Some(path.as_path()) {
            total_bytes = total_bytes.saturating_add(tree_regular_bytes(&path)?);
            continue;
        }
        let Ok(meta) = entry.metadata() else {
            continue;
        };
        if !meta.is_dir() {
            continue;
        }
        let mtime = meta.modified().unwrap_or(SystemTime::UNIX_EPOCH);
        let age = now.duration_since(mtime).unwrap_or(Duration::ZERO);
        let is_stale_tmp = path
            .file_name()
            .and_then(|n| n.to_str())
            .is_some_and(|n| n.contains(".tmp.") && age >= Duration::from_secs(60));
        if age >= max_age || is_stale_tmp {
            let _ = fs::remove_dir_all(&path);
            continue;
        }
        let bytes = tree_regular_bytes(&path)?;
        total_bytes = total_bytes.saturating_add(bytes);
        active.push((mtime, bytes, path));
    }

    if allow_lru
        && let Some(limit) = max_bytes_after_prune
        && total_bytes > limit
    {
        active.sort_by_key(|(mtime, _, _)| *mtime);
        for (_, bytes, path) in active {
            if total_bytes <= limit {
                break;
            }
            if fs::remove_dir_all(&path).is_ok() {
                total_bytes = total_bytes.saturating_sub(bytes);
            }
        }
    }
    Ok(())
}

fn file_slot_name(target: &str, sha256: &str, path: &str) -> String {
    let mut hasher = Sha256::new();
    hasher.update(target.as_bytes());
    hasher.update(b"\x00");
    hasher.update(sha256.as_bytes());
    hasher.update(b"\x00");
    hasher.update(path.as_bytes());
    sha256_lower_hex_bytes(&hasher.finalize())
}

fn sha256_lower_hex(bytes: &[u8]) -> String {
    sha256_lower_hex_bytes(&Sha256::digest(bytes))
}

fn sha256_lower_hex_bytes(digest: &[u8]) -> String {
    use std::fmt::Write as _;
    let mut out = String::with_capacity(64);
    for b in digest {
        let _ = write!(out, "{b:02x}");
    }
    out
}

type ExpectedWheelsFiles = BTreeMap<String, (u64, String)>;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct LockPlatform {
    os: String,
    arch: String,
    abi: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct LockResolvedPackage {
    name: String,
    version: String,
    wheel_sha256: String,
}

fn validate_wheels_lock_extensions(
    platform: Option<&LockPlatform>,
    resolved_packages: Option<&[LockResolvedPackage]>,
    max_files: usize,
) -> Result<(), &'static str> {
    let valid_tok = |s: &str, max: usize| {
        !s.is_empty() && s.len() <= max && s.bytes().all(|b| (0x21..=0x7e).contains(&b))
    };
    if let Some(platform) = platform
        && (platform.os != "linux"
            || !matches!(platform.arch.as_str(), "amd64" | "arm64")
            || platform.abi != "gnu")
    {
        return Err("invalid_wheels_lock_platform");
    }
    if let Some(packages) = resolved_packages {
        if packages.len() > max_files {
            return Err("invalid_wheels_lock_resolved_limit");
        }
        let mut prev: Option<(&str, &str, &str)> = None;
        for pkg in packages {
            if !valid_tok(&pkg.name, 256)
                || !valid_tok(&pkg.version, 128)
                || !is_lower_hex_sha256(&pkg.wheel_sha256)
            {
                return Err("invalid_wheels_lock_resolved_entry");
            }
            let cur = (
                pkg.name.as_str(),
                pkg.version.as_str(),
                pkg.wheel_sha256.as_str(),
            );
            if prev.is_some_and(|p| cur <= p) {
                return Err("invalid_wheels_lock_resolved_order");
            }
            prev = Some(cur);
        }
    }
    Ok(())
}

fn deserialize_non_null_option<'de, D, T>(deserializer: D) -> Result<Option<T>, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Deserialize<'de>,
{
    T::deserialize(deserializer).map(Some)
}

fn parse_wheels_lock_expected(
    lock_bytes: &[u8],
) -> Result<(ExpectedWheelsFiles, String), &'static str> {
    const MAX_LOCK_BYTES: usize = 4 * 1024 * 1024;
    const MAX_FILES: usize = 4096;
    const MAX_REQUIREMENTS: usize = 128;
    const MAX_UNPACKED_BYTES: u64 = 256 * 1024 * 1024;

    #[derive(Deserialize, Serialize)]
    #[serde(deny_unknown_fields)]
    struct WheelFile {
        bytes: u64,
        path: String,
        sha256: String,
    }
    #[derive(Deserialize)]
    #[serde(deny_unknown_fields)]
    struct LockManifest {
        dependency_bundle_sha256: String,
        files: Vec<WheelFile>,
        #[serde(default, deserialize_with = "deserialize_non_null_option")]
        platform: Option<LockPlatform>,
        #[serde(default)]
        resolved_packages: Option<Vec<LockResolvedPackage>>,
        requirements: Vec<String>,
        revision: u32,
        runtime: String,
    }
    #[derive(Serialize)]
    struct Canonical<'a> {
        files: &'a [WheelFile],
        requirements: &'a [String],
        revision: u32,
        runtime: &'a str,
    }

    if lock_bytes.is_empty() || lock_bytes.len() > MAX_LOCK_BYTES {
        return Err("invalid_wheels_bounds");
    }
    let manifest: LockManifest =
        serde_json::from_slice(lock_bytes).map_err(|_| "invalid_wheels_lock_json")?;
    if manifest.revision != 1
        || manifest.runtime != super::dependency_bundle::SKILL_WHEELS_RUNTIME
        || !is_lower_hex_sha256(&manifest.dependency_bundle_sha256)
        || manifest.files.len() > MAX_FILES
        || manifest.requirements.len() > MAX_REQUIREMENTS
    {
        return Err("invalid_wheels_lock_metadata");
    }
    validate_wheels_lock_extensions(
        manifest.platform.as_ref(),
        manifest.resolved_packages.as_deref(),
        MAX_FILES,
    )?;
    let canonical = serde_json::to_vec(&Canonical {
        files: &manifest.files,
        requirements: &manifest.requirements,
        revision: manifest.revision,
        runtime: &manifest.runtime,
    })
    .map_err(|_| "invalid_wheels_canonical")?;
    if sha256_lower_hex_bytes(&Sha256::digest(&canonical)) != manifest.dependency_bundle_sha256 {
        return Err("invalid_wheels_lock_digest");
    }
    let mut expected: BTreeMap<String, (u64, String)> = BTreeMap::new();
    let mut total_expected = 0_u64;
    let mut prev = String::new();
    for file in &manifest.files {
        if file.path == "bundle.json"
            || !valid_clean_rel_path(&file.path, 256, 32)
            || !is_lower_hex_sha256(&file.sha256)
            || (!prev.is_empty() && file.path <= prev)
        {
            return Err("invalid_wheels_entry");
        }
        prev.clone_from(&file.path);
        total_expected = total_expected
            .checked_add(file.bytes)
            .ok_or("wheels_size_overflow")?;
        if total_expected > MAX_UNPACKED_BYTES {
            return Err("wheels_unpacked_limit");
        }
        expected.insert(file.path.clone(), (file.bytes, file.sha256.clone()));
    }
    Ok((
        expected,
        sha256_lower_hex_bytes(&Sha256::digest(lock_bytes)),
    ))
}

/// Verify unpacked `skill-wheels.tar` entries strictly match `elitea-python-lock.json`
/// (`bundle.json`) without symlinks, traversal, extra files, or digest drift.
pub(crate) fn verify_skill_wheels_tar_against_lock(
    lock_bytes: &[u8],
    tar_bytes: &[u8],
) -> Result<(), &'static str> {
    const MAX_UNPACKED_BYTES: u64 = 256 * 1024 * 1024;
    if tar_bytes.len() > 128 * 1024 * 1024 {
        return Err("invalid_wheels_bounds");
    }
    let (expected, expected_lock_sha) = parse_wheels_lock_expected(lock_bytes)?;
    let mut archive = tar::Archive::new(std::io::Cursor::new(tar_bytes));
    let mut seen = BTreeSet::new();
    let mut saw_bundle_json = false;
    let mut buf = vec![0_u8; 32 * 1024].into_boxed_slice();
    for entry in archive.entries().map_err(|_| "invalid_wheels_tar")? {
        let mut entry = entry.map_err(|_| "invalid_wheels_tar_entry")?;
        let entry_type = entry.header().entry_type();
        let raw_path = entry
            .path()
            .map_err(|_| "wheels_tar_path")?
            .to_str()
            .ok_or("wheels_tar_non_utf8")?
            .to_owned();
        if entry_type.is_dir() {
            if matches!(raw_path.as_str(), "" | "." | "./") {
                continue;
            }
            let normalized = raw_path.strip_prefix("./").unwrap_or(&raw_path);
            let dir_path = normalized.strip_suffix('/').unwrap_or(normalized);
            if !valid_clean_rel_path(dir_path, 256, 32) {
                return Err("wheels_tar_unsafe_path");
            }
            continue;
        }
        if !entry_type.is_file() {
            return Err("wheels_tar_non_regular");
        }
        let path = raw_path.strip_prefix("./").unwrap_or(&raw_path).to_owned();
        if !valid_clean_rel_path(&path, 256, 32) {
            return Err("wheels_tar_unsafe_path");
        }
        let size = entry.header().size().map_err(|_| "wheels_tar_size")?;
        let mut hasher = Sha256::new();
        let mut read_total = 0_u64;
        loop {
            let n = entry.read(&mut buf).map_err(|_| "wheels_tar_read")?;
            if n == 0 {
                break;
            }
            read_total = read_total.saturating_add(n as u64);
            if read_total > size || read_total > MAX_UNPACKED_BYTES {
                return Err("wheels_tar_size_exceeded");
            }
            hasher.update(&buf[..n]);
        }
        if read_total != size {
            return Err("wheels_tar_truncated");
        }
        let actual_sha = sha256_lower_hex_bytes(&hasher.finalize());
        if path == "bundle.json" {
            if saw_bundle_json || size != lock_bytes.len() as u64 || actual_sha != expected_lock_sha
            {
                return Err("wheels_tar_bundle_mismatch");
            }
            saw_bundle_json = true;
            continue;
        }
        let Some((exp_size, exp_sha)) = expected.get(&path) else {
            return Err("wheels_tar_unexpected_file");
        };
        if size != *exp_size || actual_sha != *exp_sha || !seen.insert(path) {
            return Err("wheels_tar_file_mismatch");
        }
    }
    if !saw_bundle_json || seen.len() != expected.len() {
        return Err("wheels_tar_missing_file");
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::sandbox::skill_script::{SkillScriptExecutionReceipt, inspect_skill_output_tar};

    #[test]
    fn normalized_tar_strips_exec_on_non_scripts_and_passes_output_staging_roundtrip() {
        let temp = tempfile::tempdir().unwrap();
        let out_stage = SkillOutputStaging::new(temp.path().join("out")).unwrap();

        let entry = crate::sandbox::skill_script::inspect_single_output_bytes(
            "reports/chart.csv",
            b"col1,col2\n1,2\n".to_vec(),
        )
        .unwrap();
        let manifest_sha =
            compute_output_manifest_sha256(std::slice::from_ref(&entry.file)).unwrap();
        let job_key = "a".repeat(64);
        let req_digest = "b".repeat(64);
        out_stage
            .stage(
                &job_key,
                &req_digest,
                std::slice::from_ref(&entry),
                &manifest_sha,
            )
            .unwrap();

        let loaded = out_stage
            .read_manifest(&job_key, &req_digest)
            .unwrap()
            .unwrap();
        assert_eq!(loaded.output_manifest_sha256, manifest_sha);
        assert_eq!(loaded.files.len(), 1);
        let raw = out_stage
            .read_file_verified(&job_key, &req_digest, 0, &loaded.files[0])
            .unwrap();
        assert_eq!(raw, b"col1,col2\n1,2\n");

        // Verify normalized skill TAR modes (`0o555` for scripts/*.py, `0o444` for references/assets).
        let tar = build_normalized_tar(&[
            ("scripts/run.py".into(), b"print(1)\n".to_vec(), true),
            ("references/guide.md".into(), b"# Guide\n".to_vec(), false),
        ])
        .unwrap();
        let mut archive = tar::Archive::new(std::io::Cursor::new(&tar));
        for next in archive.entries().unwrap() {
            let e = next.unwrap();
            let p = e.path().unwrap().to_string_lossy().into_owned();
            if p == "scripts/run.py" {
                assert_eq!(e.header().mode().unwrap() & 0o777, 0o555);
            } else if p == "references/guide.md" {
                assert_eq!(e.header().mode().unwrap() & 0o777, 0o444);
            }
        }

        // Verify outer elitea-code-runner receipt unwrapping.
        let inner_receipt = SkillScriptExecutionReceipt {
            status: "completed".into(),
            exit_code: 0,
            duration_ms: 11,
            output_manifest_sha256: manifest_sha.clone(),
            stdout_summary: "ok".into(),
            stderr_summary: String::new(),
            artifacts: vec![entry.file],
        };
        let outer = serde_json::json!({
            "revision": 1,
            "status": "completed",
            "exit_code": 0,
            "stdout": serde_json::to_string(&inner_receipt).unwrap(),
            "stderr": "",
        });
        let (parsed_sha, parsed_files) =
            extract_skill_receipt_output_manifest(&serde_json::to_vec(&outer).unwrap())
                .unwrap()
                .unwrap();
        assert_eq!(parsed_sha, manifest_sha);
        assert_eq!(parsed_files.len(), 1);

        // Verify TAR inspector rejects empty symlink/dir anomalies cleanly.
        let mut out_tar_builder = tar::Builder::new(Vec::new());
        let mut hdr = tar::Header::new_gnu();
        hdr.set_entry_type(tar::EntryType::Regular);
        hdr.set_size(raw.len() as u64);
        hdr.set_mode(0o644);
        hdr.set_cksum();
        out_tar_builder
            .append_data(&mut hdr, "out/reports/chart.csv", raw.as_slice())
            .unwrap();
        let out_tar = out_tar_builder.into_inner().unwrap();
        let (inspected, tar_manifest) = inspect_skill_output_tar(&out_tar).unwrap();
        assert_eq!(inspected.len(), 1);
        assert_eq!(tar_manifest, manifest_sha);
    }

    #[test]
    fn chunked_input_staging_verifies_sha256_before_building_tar() {
        let temp = tempfile::tempdir().unwrap();
        let staging = SkillInputStaging::new(temp.path().join("in")).unwrap();
        let job_key = "a".repeat(64);
        let req_digest = "b".repeat(64);

        let script_bytes = b"print('hello')\n".to_vec();
        let script_sha = sha256_lower_hex(&script_bytes);
        let input_bytes = b"0123456789abcdef".to_vec();
        let input_sha = sha256_lower_hex(&input_bytes);

        let chunk1 = SkillHydrationChunk {
            revision: 1,
            target: "input".into(),
            path: "data/large.bin".into(),
            sha256: input_sha.clone(),
            offset: 0,
            total_size: input_bytes.len() as u64,
            chunk_base64: base64::engine::general_purpose::STANDARD.encode(&input_bytes[..8]),
        };
        assert!(
            !staging
                .stage_chunk(
                    &job_key,
                    &req_digest,
                    &chunk1,
                    &input_sha,
                    input_bytes.len() as u64
                )
                .unwrap()
        );
        let chunk2 = SkillHydrationChunk {
            revision: 1,
            target: "input".into(),
            path: "data/large.bin".into(),
            sha256: input_sha.clone(),
            offset: 8,
            total_size: input_bytes.len() as u64,
            chunk_base64: base64::engine::general_purpose::STANDARD.encode(&input_bytes[8..]),
        };
        assert!(
            staging
                .stage_chunk(
                    &job_key,
                    &req_digest,
                    &chunk2,
                    &input_sha,
                    input_bytes.len() as u64
                )
                .unwrap()
        );

        let spec = SkillScriptSpec {
            skill_version_id: elitea_object_ids::SkillVersionId::from_test_number(7),
            manifest_sha256: "c".repeat(64),
            script_path: "scripts/run.py".into(),
            args: vec![],
            input_artifacts: vec![crate::sandbox::skill_script::SkillScriptInputArtifact {
                artifact_id: "att-1".into(),
                path: "data/large.bin".into(),
                sha256: input_sha,
                size_bytes: input_bytes.len() as u64,
            }],
            env_empty: true,
            network_none: true,
            dependency_bundle_sha256: None,
            timeout_seconds: 15,
            stdin_sha256: None,
        };
        let mut input = BTreeMap::new();
        input.insert(
            "skill_package_files".into(),
            serde_json::json!([{"path":"scripts/run.py","sha256":script_sha,"size_bytes":script_bytes.len()}]),
        );
        input.insert(
            "skill_files_b64".into(),
            serde_json::json!({"scripts/run.py": base64::engine::general_purpose::STANDARD.encode(&script_bytes)}),
        );
        let job = PreparedJob::new(
            super::super::request::Language::Python,
            "# script".into(),
            input,
            format!("sha256:{}", "d".repeat(64)),
            "python-v1".into(),
            15,
        )
        .unwrap()
        .with_skill_script(spec.clone())
        .unwrap();

        let (skill_tar, input_tar) = staging
            .build_skill_script_tars(&job_key, &req_digest, &job, &spec)
            .unwrap();
        assert_ne!(skill_tar.len(), 0);
        assert_ne!(input_tar.len(), 0);
    }

    #[test]
    fn chunked_input_staging_rejects_digest_tamper() {
        let temp = tempfile::tempdir().unwrap();
        let staging = SkillInputStaging::new(temp.path().join("in")).unwrap();
        let err = staging
            .stage_chunk(
                &"a".repeat(64),
                &"b".repeat(64),
                &SkillHydrationChunk {
                    revision: 1,
                    target: "input".into(),
                    path: "data/tampered.bin".into(),
                    sha256: "e".repeat(64),
                    offset: 0,
                    total_size: 4,
                    chunk_base64: base64::engine::general_purpose::STANDARD.encode(b"abcd"),
                },
                &"e".repeat(64),
                4,
            )
            .unwrap_err();
        assert_eq!(err, "staged_sha256_mismatch");
    }

    #[test]
    fn input_staging_enforces_global_quota_after_pruning_expired_jobs() {
        let temp = tempfile::tempdir().unwrap();
        let staging = SkillInputStaging::new(temp.path().join("in")).unwrap();
        let old_job = "1".repeat(64);
        let active_job = "2".repeat(64);
        let overflow_job = "3".repeat(64);
        let req_digest = "a".repeat(64);

        let payload = vec![b'x'; 64];
        let payload_sha = sha256_lower_hex(&payload);
        let chunk = |path: &str| SkillHydrationChunk {
            revision: 1,
            target: "input".into(),
            path: path.into(),
            sha256: payload_sha.clone(),
            offset: 0,
            total_size: payload.len() as u64,
            chunk_base64: base64::engine::general_purpose::STANDARD.encode(&payload),
        };

        assert!(
            staging
                .stage_chunk_with_limits(
                    &old_job,
                    &req_digest,
                    &chunk("old.bin"),
                    &payload_sha,
                    payload.len() as u64,
                    Duration::from_secs(3600),
                    96,
                )
                .unwrap()
        );
        std::thread::sleep(Duration::from_millis(25));

        // Expired old job is pruned before admitting active_job, so 96B limit succeeds.
        assert!(
            staging
                .stage_chunk_with_limits(
                    &active_job,
                    &req_digest,
                    &chunk("active.bin"),
                    &payload_sha,
                    payload.len() as u64,
                    Duration::from_millis(10),
                    96,
                )
                .unwrap()
        );

        // With active_job still unexpired, an overflow job fails closed without evicting active_job.
        let err = staging
            .stage_chunk_with_limits(
                &overflow_job,
                &req_digest,
                &chunk("overflow.bin"),
                &payload_sha,
                payload.len() as u64,
                Duration::from_secs(3600),
                96,
            )
            .unwrap_err();
        assert_eq!(err, "global_staging_quota_exceeded");
        assert!(staging.job_dir(&active_job, &req_digest).unwrap().exists());
    }

    #[test]
    fn output_staging_prunes_stale_entries_and_evicts_oldest_on_global_budget() {
        let temp = tempfile::tempdir().unwrap();
        let out_stage = SkillOutputStaging::new(temp.path().join("out")).unwrap();
        let req_digest = "b".repeat(64);
        let stale_tmp =
            temp.path()
                .join("out")
                .join(format!("{}_{}.tmp.999", "0".repeat(64), req_digest));
        fs::create_dir_all(&stale_tmp).unwrap();

        let make_entry = |name: &str, bytes: Vec<u8>| {
            let entry =
                crate::sandbox::skill_script::inspect_single_output_bytes(name, bytes).unwrap();
            let sha = compute_output_manifest_sha256(std::slice::from_ref(&entry.file)).unwrap();
            (entry, sha)
        };

        let (e1, s1) = make_entry("first.csv", vec![b'1'; 60]);
        out_stage
            .stage_with_limits(
                &"1".repeat(64),
                &req_digest,
                &[e1],
                &s1,
                Duration::from_secs(3600),
                100,
            )
            .unwrap();
        std::thread::sleep(Duration::from_millis(15));

        let (e2, s2) = make_entry("second.csv", vec![b'2'; 60]);
        out_stage
            .stage_with_limits(
                &"2".repeat(64),
                &req_digest,
                &[e2],
                &s2,
                Duration::from_secs(3600),
                100,
            )
            .unwrap();

        assert!(
            out_stage
                .read_manifest(&"1".repeat(64), &req_digest)
                .unwrap()
                .is_none()
        );
        assert!(
            out_stage
                .read_manifest(&"2".repeat(64), &req_digest)
                .unwrap()
                .is_some()
        );
    }

    #[test]
    fn skill_wheels_tar_verification_accepts_valid_and_rejects_tampered_or_symlinked() {
        let pkg = b"VALUE = 1\n";
        let pkg_sha = sha256_lower_hex_bytes(&Sha256::digest(pkg));
        let entries = vec![serde_json::json!({
            "bytes": pkg.len(),
            "path": "pkg/__init__.py",
            "sha256": pkg_sha,
        })];
        let reqs = vec!["pkg".to_owned()];
        let canonical = serde_json::to_vec(&serde_json::json!({
            "files": entries,
            "requirements": reqs,
            "revision": 1,
            "runtime": crate::sandbox::dependency_bundle::SKILL_WHEELS_RUNTIME,
        }))
        .unwrap();
        let digest = sha256_lower_hex_bytes(&Sha256::digest(&canonical));
        let lock = serde_json::to_vec(&serde_json::json!({
            "dependency_bundle_sha256": digest,
            "files": entries,
            "requirements": reqs,
            "revision": 1,
            "runtime": crate::sandbox::dependency_bundle::SKILL_WHEELS_RUNTIME,
        }))
        .unwrap();

        let build_tar = |items: &[(&str, &[u8], Option<&str>)]| -> Vec<u8> {
            let mut tar_out = Vec::new();
            {
                let mut builder = tar::Builder::new(&mut tar_out);
                for (path, data, link) in items {
                    let mut header = tar::Header::new_gnu();
                    if let Some(target) = link {
                        header.set_entry_type(tar::EntryType::Symlink);
                        header.set_size(0);
                        header.set_mode(0o777);
                        builder.append_link(&mut header, *path, *target).unwrap();
                    } else {
                        header.set_entry_type(tar::EntryType::Regular);
                        header.set_size(data.len() as u64);
                        header.set_mode(0o644);
                        builder.append_data(&mut header, *path, &data[..]).unwrap();
                    }
                }
                builder.finish().unwrap();
            }
            tar_out
        };

        let good_tar = build_tar(&[("bundle.json", &lock, None), ("pkg/__init__.py", pkg, None)]);
        verify_skill_wheels_tar_against_lock(&lock, &good_tar).unwrap();

        let tampered_tar = build_tar(&[
            ("bundle.json", &lock, None),
            ("pkg/__init__.py", b"VALUE = 2\n", None),
        ]);
        assert!(verify_skill_wheels_tar_against_lock(&lock, &tampered_tar).is_err());

        let symlink_tar = build_tar(&[
            ("bundle.json", &lock, None),
            ("pkg/__init__.py", pkg, None),
            ("evil", b"", Some("/etc/passwd")),
        ]);
        assert!(verify_skill_wheels_tar_against_lock(&lock, &symlink_tar).is_err());
    }

    #[test]
    fn validate_wheels_lock_extensions_enforces_platform_and_order() {
        let valid_plat = LockPlatform {
            os: "linux".to_owned(),
            arch: "arm64".to_owned(),
            abi: "gnu".to_owned(),
        };
        let bad_plat = LockPlatform {
            os: "darwin".to_owned(),
            arch: "arm64".to_owned(),
            abi: "none".to_owned(),
        };
        let sorted_pkgs = [
            LockResolvedPackage {
                name: "alpha".to_owned(),
                version: "1.0.0".to_owned(),
                wheel_sha256: "a".repeat(64),
            },
            LockResolvedPackage {
                name: "beta".to_owned(),
                version: "2.0.0".to_owned(),
                wheel_sha256: "b".repeat(64),
            },
        ];
        let unsorted_pkgs = [sorted_pkgs[1].name.as_str(), sorted_pkgs[0].name.as_str()].map(|n| {
            LockResolvedPackage {
                name: n.to_owned(),
                version: "1.0.0".to_owned(),
                wheel_sha256: "a".repeat(64),
            }
        });
        assert!(validate_wheels_lock_extensions(Some(&valid_plat), Some(&sorted_pkgs), 16).is_ok());
        assert!(validate_wheels_lock_extensions(Some(&bad_plat), None, 16).is_err());
        assert!(validate_wheels_lock_extensions(None, Some(&unsorted_pkgs), 16).is_err());
        assert!(
            validate_wheels_lock_extensions(
                None,
                Some(&[
                    LockResolvedPackage {
                        name: "dup".to_owned(),
                        version: "1.0.0".to_owned(),
                        wheel_sha256: "a".repeat(64),
                    },
                    LockResolvedPackage {
                        name: "dup".to_owned(),
                        version: "1.0.0".to_owned(),
                        wheel_sha256: "a".repeat(64),
                    },
                ]),
                16,
            )
            .is_err()
        );
    }

    #[test]
    fn wheels_lock_and_tar_reject_null_platform_excess_reqs_and_unsafe_paths() {
        let pkg = b"VALUE = 1\n";
        let pkg_sha = sha256_lower_hex_bytes(&Sha256::digest(pkg));
        let entries = vec![serde_json::json!({
            "bytes": pkg.len(),
            "path": "pkg/__init__.py",
            "sha256": pkg_sha,
        })];
        let build_lock = |reqs: Vec<String>, platform: Option<serde_json::Value>| -> Vec<u8> {
            let canonical = serde_json::to_vec(&serde_json::json!({
                "files": entries,
                "requirements": reqs,
                "revision": 1,
                "runtime": crate::sandbox::dependency_bundle::SKILL_WHEELS_RUNTIME,
            }))
            .unwrap();
            let digest = sha256_lower_hex_bytes(&Sha256::digest(&canonical));
            let mut obj = serde_json::json!({
                "dependency_bundle_sha256": digest,
                "files": entries,
                "requirements": reqs,
                "revision": 1,
                "runtime": crate::sandbox::dependency_bundle::SKILL_WHEELS_RUNTIME,
            });
            if let Some(val) = platform {
                obj["platform"] = val;
            }
            serde_json::to_vec(&obj).unwrap()
        };

        let reqs_128: Vec<String> = (0..128).map(|i| format!("pkg{i}")).collect();
        let reqs_129: Vec<String> = (0..129).map(|i| format!("pkg{i}")).collect();
        let lock_ok = build_lock(reqs_128, None);
        assert!(parse_wheels_lock_expected(&lock_ok).is_ok());
        assert!(parse_wheels_lock_expected(&build_lock(reqs_129, None)).is_err());
        assert!(
            parse_wheels_lock_expected(&build_lock(
                vec!["pkg".to_owned()],
                Some(serde_json::Value::Null)
            ))
            .is_err()
        );

        let build_raw_tar = |raw_name: &str, entry_type: tar::EntryType, data: &[u8]| -> Vec<u8> {
            let mut tar_out = Vec::new();
            {
                let mut builder = tar::Builder::new(&mut tar_out);
                let mut header = tar::Header::new_gnu();
                header.set_entry_type(entry_type);
                header.set_size(data.len() as u64);
                header.set_mode(if entry_type.is_dir() { 0o755 } else { 0o644 });
                let mut name_bytes = [0_u8; 100];
                name_bytes[..raw_name.len()].copy_from_slice(raw_name.as_bytes());
                header.as_gnu_mut().unwrap().name = name_bytes;
                header.set_cksum();
                builder.append(&header, data).unwrap();
                let mut bh = tar::Header::new_gnu();
                bh.set_entry_type(tar::EntryType::Regular);
                bh.set_size(lock_ok.len() as u64);
                bh.set_mode(0o644);
                builder
                    .append_data(&mut bh, "bundle.json", lock_ok.as_slice())
                    .unwrap();
                let mut fh = tar::Header::new_gnu();
                fh.set_entry_type(tar::EntryType::Regular);
                fh.set_size(pkg.len() as u64);
                fh.set_mode(0o644);
                builder
                    .append_data(&mut fh, "pkg/__init__.py", &pkg[..])
                    .unwrap();
                builder.finish().unwrap();
            }
            tar_out
        };

        for valid_dir in [".", "./", "pkg/", "./pkg/"] {
            let tar_bytes = build_raw_tar(valid_dir, tar::EntryType::Directory, b"");
            assert!(
                verify_skill_wheels_tar_against_lock(&lock_ok, &tar_bytes).is_ok(),
                "{valid_dir}"
            );
        }
        for bad_dir in ["../escape/", "./../escape/", "././pkg/", "././", "pkg//"] {
            let tar_bytes = build_raw_tar(bad_dir, tar::EntryType::Directory, b"");
            assert!(
                verify_skill_wheels_tar_against_lock(&lock_ok, &tar_bytes).is_err(),
                "{bad_dir}"
            );
        }
        let double_prefix_bundle =
            build_raw_tar("././bundle.json", tar::EntryType::Regular, &lock_ok);
        assert!(verify_skill_wheels_tar_against_lock(&lock_ok, &double_prefix_bundle).is_err());
    }
}
