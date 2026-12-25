//! Air-gapped CPython skill-script execution helper (`revision == 6`).
//! Verifies script and input files with `O_NOFOLLOW` + SHA-256 before spawning
//! native Python with `env_clear()`, zero shell, and compact receipt output.

use std::collections::{BTreeMap, BTreeSet};
use std::fs::File;
use std::io::{Read as _, Write as _};
use std::path::Path;
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

use crate::code_prepared_extensions::SkillScriptSpec;

const DEFAULT_PYTHON_BIN: &str = "/usr/local/bin/python3";
const WORKSPACE_SKILL_DIR: &str = "/workspace/skill";
const WORKSPACE_IN_DIR: &str = "/workspace/in";
const WORKSPACE_OUT_DIR: &str = "/workspace/out";
const WORKSPACE_TMP_DIR: &str = "/workspace/tmp";
const WORKSPACE_WHEELS_DIR: &str = "/workspace/wheels";

const MAX_OUTPUT_FILES: usize = 32;
const MAX_OUTPUT_FILE_BYTES: u64 = 25 * 1024 * 1024;
const MAX_OUTPUT_TOTAL_BYTES: u64 = 50 * 1024 * 1024;
const MAX_OUTPUT_DEPTH: usize = 4;
const MAX_OUTPUT_PATH_BYTES: usize = 256;
const MAX_STDOUT_SUMMARY_BYTES: usize = 4096;
const MAX_STDERR_SUMMARY_BYTES: usize = 2048;
const MAX_STDIN_BYTES: usize = 64 * 1024;
const MAX_WHEELS_BUNDLE_JSON_BYTES: u64 = 4 * 1024 * 1024;
const MAX_WHEELS_BUNDLE_FILES: usize = 4096;
const MAX_WHEELS_REQUIREMENTS: usize = 128;
const MAX_WHEELS_BUNDLE_BYTES: u64 = 256 * 1024 * 1024;
const SKILL_WHEELS_RUNTIME: &str = "cpython-3.12-skill-wheels";

#[derive(Serialize)]
pub(crate) struct OutputManifestItem {
    pub(crate) path: String,
    pub(crate) size_bytes: u64,
    pub(crate) sha256: String,
}

#[derive(Serialize)]
pub(crate) struct SkillScriptReceipt {
    pub(crate) revision: u8,
    pub(crate) status: String,
    pub(crate) exit_code: i32,
    pub(crate) duration_ms: u64,
    pub(crate) stdout: String,
    pub(crate) stderr: String,
    pub(crate) output_manifest: Vec<OutputManifestItem>,
}

pub(crate) fn run_from_request(request: &serde_json::Value) -> Result<SkillScriptReceipt, String> {
    let spec: SkillScriptSpec = serde_json::from_value(
        request
            .get("skill_script")
            .cloned()
            .ok_or_else(|| "missing skill_script".to_owned())?,
    )
    .map_err(|_| "invalid skill_script spec".to_owned())?;
    spec.validate().map_err(str::to_owned)?;
    let req_bundle_sha = request
        .get("dependency_bundle_sha256")
        .and_then(serde_json::Value::as_str);
    if let (Some(spec_sha), Some(req_sha)) =
        (spec.dependency_bundle_sha256.as_deref(), req_bundle_sha)
        && spec_sha != req_sha
    {
        return Err("dependency_bundle_sha256 mismatch between request and spec".to_owned());
    }
    let needs_wheels = spec.dependency_bundle_sha256.is_some() || req_bundle_sha.is_some();
    let wheels_dir = if needs_wheels {
        let dir = Path::new(WORKSPACE_WHEELS_DIR);
        let dir_meta = std::fs::symlink_metadata(dir).map_err(|_| {
            "dependency_bundle_sha256 specified but /workspace/wheels is missing".to_owned()
        })?;
        if dir_meta.file_type().is_symlink() || !dir_meta.file_type().is_dir() {
            return Err("wheels directory must be a non-symlink directory".to_owned());
        }
        assert_wheels_dir_readonly(dir)?;
        Some(dir)
    } else {
        None
    };

    execute_in_dirs(
        DEFAULT_PYTHON_BIN,
        request,
        &spec,
        Path::new(WORKSPACE_SKILL_DIR),
        Path::new(WORKSPACE_IN_DIR),
        Path::new(WORKSPACE_OUT_DIR),
        Path::new(WORKSPACE_TMP_DIR),
        wheels_dir,
    )
}

#[allow(clippy::too_many_arguments)]
pub(crate) fn execute_in_dirs(
    python_bin: &str,
    request: &serde_json::Value,
    spec: &SkillScriptSpec,
    skill_dir: &Path,
    in_dir: &Path,
    out_dir: &Path,
    tmp_dir: &Path,
    wheels_dir: Option<&Path>,
) -> Result<SkillScriptReceipt, String> {
    let input_obj = request
        .get("input")
        .and_then(serde_json::Value::as_object)
        .ok_or_else(|| "missing input map".to_owned())?;
    let expected_script_sha = expected_skill_file_sha(input_obj, &spec.script_path)?;
    let script_path =
        open_and_verify_rel(skill_dir, &spec.script_path, &expected_script_sha, None)?;
    for artifact in &spec.input_artifacts {
        open_and_verify_rel(
            in_dir,
            &artifact.path,
            &artifact.sha256,
            Some(artifact.size_bytes),
        )?;
    }

    let stdin_bytes = input_obj
        .get("stdin_utf8")
        .and_then(serde_json::Value::as_str)
        .unwrap_or_default()
        .as_bytes()
        .to_vec();
    if stdin_bytes.len() > MAX_STDIN_BYTES {
        return Err("stdin exceeds 64 KiB".to_owned());
    }
    if let Some(expected_stdin) = &spec.stdin_sha256
        && sha256_hex(&stdin_bytes) != *expected_stdin
    {
        return Err("stdin SHA-256 mismatch".to_owned());
    }
    if spec.dependency_bundle_sha256.is_some() {
        let dir = wheels_dir.ok_or_else(|| {
            "dependency_bundle_sha256 specified without /workspace/wheels".to_owned()
        })?;
        let expected_manifest_sha = input_obj
            .get("wheels_manifest_sha256")
            .and_then(serde_json::Value::as_str);
        verify_wheels_bundle_dir(dir, expected_manifest_sha)?;
    } else if wheels_dir.is_some() {
        return Err("unexpected wheels directory without dependency_bundle_sha256".to_owned());
    }

    let mut cmd = build_python_command(
        python_bin,
        &script_path,
        &spec.args,
        out_dir,
        tmp_dir,
        skill_dir,
        in_dir,
        wheels_dir,
    );
    cmd.stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());

    let started = Instant::now();
    let mut child = cmd
        .spawn()
        .map_err(|err| format!("failed to spawn python3: {err}"))?;
    if let Some(mut stdin) = child.stdin.take() {
        let _ = stdin.write_all(&stdin_bytes);
    }
    let child_stdout = child.stdout.take();
    let child_stderr = child.stderr.take();
    let out_handle = std::thread::spawn(move || read_bounded_stream(child_stdout, 256 * 1024));
    let err_handle = std::thread::spawn(move || read_bounded_stream(child_stderr, 128 * 1024));

    let timeout = Duration::from_secs(u64::from(spec.timeout_seconds));
    let mut timed_out = false;
    let status = loop {
        match child.try_wait() {
            Ok(Some(status)) => break Some(status),
            Ok(None) => {
                if started.elapsed() >= timeout {
                    timed_out = true;
                    let _ = child.kill();
                    let _ = child.wait();
                    break None;
                }
                std::thread::sleep(Duration::from_millis(20));
            }
            Err(_) => {
                let _ = child.kill();
                break None;
            }
        }
    };

    let raw_out = out_handle.join().unwrap_or_default();
    let raw_err = err_handle.join().unwrap_or_default();
    let duration_ms = u64::try_from(started.elapsed().as_millis()).unwrap_or(u64::MAX);
    let stdout = truncate_utf8(&raw_out, MAX_STDOUT_SUMMARY_BYTES);
    let stderr = truncate_utf8(&raw_err, MAX_STDERR_SUMMARY_BYTES);

    if timed_out {
        return Ok(SkillScriptReceipt {
            revision: 1,
            status: "timeout".to_owned(),
            exit_code: -1,
            duration_ms,
            stdout,
            stderr,
            output_manifest: Vec::new(),
        });
    }

    let exit_code = status.and_then(|s| s.code()).unwrap_or(-1);
    let succeeded = exit_code == 0;
    let output_manifest = if succeeded {
        collect_output_manifest(out_dir)?
    } else {
        Vec::new()
    };
    Ok(SkillScriptReceipt {
        revision: 1,
        status: if succeeded {
            "completed".to_owned()
        } else {
            "failed".to_owned()
        },
        exit_code,
        duration_ms,
        stdout,
        stderr,
        output_manifest,
    })
}

#[allow(clippy::too_many_arguments)]
pub(crate) fn build_python_command(
    python_bin: &str,
    script_abs_path: &Path,
    args: &[String],
    out_dir: &Path,
    tmp_dir: &Path,
    skill_dir: &Path,
    in_dir: &Path,
    wheels_dir: Option<&Path>,
) -> Command {
    let mut command = Command::new(python_bin);
    command
        .env_clear()
        .env("PYTHONDONTWRITEBYTECODE", "1")
        .env("PYTHONNOUSERSITE", "1")
        .env("HOME", tmp_dir)
        .env("TMPDIR", tmp_dir)
        .env("ELITEA_SKILL_DIR", skill_dir)
        .env("ELITEA_INPUT_DIR", in_dir)
        .env("ELITEA_OUTPUT_DIR", out_dir)
        .current_dir(out_dir)
        .arg(script_abs_path)
        .args(args);
    if let Some(wheels) = wheels_dir {
        command.env("PYTHONPATH", wheels);
    }
    command
}

fn expected_skill_file_sha(
    input_obj: &serde_json::Map<String, serde_json::Value>,
    script_path: &str,
) -> Result<String, String> {
    let files = input_obj
        .get("skill_package_files")
        .and_then(serde_json::Value::as_array)
        .ok_or_else(|| "missing skill_package_files manifest".to_owned())?;
    for item in files {
        if item.get("path").and_then(serde_json::Value::as_str) == Some(script_path) {
            let sha = item
                .get("sha256")
                .and_then(serde_json::Value::as_str)
                .ok_or_else(|| "missing script sha256".to_owned())?;
            return Ok(sha.to_owned());
        }
    }
    Err("script path missing from frozen skill_package_files".to_owned())
}

fn open_nofollow(path: &Path) -> Result<File, String> {
    let flags = rustix::fs::OFlags::RDONLY | rustix::fs::OFlags::NOFOLLOW;
    let fd = rustix::fs::open(path, flags, rustix::fs::Mode::empty())
        .map_err(|err| format!("failed to open {}: {err}", path.display()))?;
    let file = File::from(fd);
    let meta = file
        .metadata()
        .map_err(|err| format!("failed to stat {}: {err}", path.display()))?;
    if !meta.file_type().is_file() {
        return Err(format!("{} is not a regular file", path.display()));
    }
    Ok(file)
}

fn open_and_verify_rel(
    root: &Path,
    rel_path: &str,
    expected_sha256: &str,
    expected_size: Option<u64>,
) -> Result<std::path::PathBuf, String> {
    if rel_path.is_empty()
        || rel_path.starts_with('/')
        || rel_path.contains('\\')
        || rel_path.contains('\0')
    {
        return Err("invalid relative path".to_owned());
    }
    let mut cur = root.to_path_buf();
    let segments: Vec<&str> = rel_path.split('/').collect();
    for (idx, seg) in segments.iter().enumerate() {
        if seg.is_empty() || matches!(*seg, "." | "..") || seg.starts_with('.') {
            return Err("invalid path segment".to_owned());
        }
        cur.push(seg);
        if idx + 1 < segments.len() {
            let lmeta = std::fs::symlink_metadata(&cur)
                .map_err(|_| format!("missing directory {}", cur.display()))?;
            if lmeta.file_type().is_symlink() || !lmeta.file_type().is_dir() {
                return Err("directory traversal or symlink rejected".to_owned());
            }
        }
    }
    let mut file = open_nofollow(&cur)?;
    let meta = file.metadata().map_err(|e| e.to_string())?;
    if let Some(size) = expected_size
        && meta.len() != size
    {
        return Err(format!("size mismatch on {rel_path}"));
    }
    let mut hasher = Sha256::new();
    let mut buf = [0_u8; 32 * 1024];
    loop {
        let n = file.read(&mut buf).map_err(|e| e.to_string())?;
        if n == 0 {
            break;
        }
        hasher.update(&buf[..n]);
    }
    let actual = hex_lower(&hasher.finalize());
    if actual != expected_sha256 {
        return Err(format!("SHA-256 verification failed on {rel_path}"));
    }
    Ok(cur)
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct WheelBundleFileEntry {
    bytes: u64,
    path: String,
    sha256: String,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct WheelPlatform {
    os: String,
    arch: String,
    abi: String,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct ResolvedWheelPackage {
    name: String,
    version: String,
    wheel_sha256: String,
}

#[cfg(target_os = "linux")]
pub(crate) fn assert_wheels_dir_readonly(path: &Path) -> Result<(), String> {
    let fd = rustix::fs::open(
        path,
        rustix::fs::OFlags::RDONLY
            | rustix::fs::OFlags::NOFOLLOW
            | rustix::fs::OFlags::DIRECTORY
            | rustix::fs::OFlags::CLOEXEC,
        rustix::fs::Mode::empty(),
    )
    .map_err(|err| format!("failed to open wheels dir for mount check: {err}"))?;
    let vfs =
        rustix::fs::fstatvfs(&fd).map_err(|err| format!("failed to statvfs wheels dir: {err}"))?;
    if !vfs.f_flag.contains(rustix::fs::StatVfsMountFlags::RDONLY) {
        return Err("wheels directory must be mounted read-only".to_owned());
    }
    Ok(())
}

#[cfg(not(target_os = "linux"))]
pub(crate) fn assert_wheels_dir_readonly(_path: &Path) -> Result<(), String> {
    Ok(())
}

fn deserialize_non_null_option<'de, D, T>(deserializer: D) -> Result<Option<T>, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Deserialize<'de>,
{
    T::deserialize(deserializer).map(Some)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct WheelBundleManifest {
    dependency_bundle_sha256: String,
    files: Vec<WheelBundleFileEntry>,
    #[serde(default, deserialize_with = "deserialize_non_null_option")]
    platform: Option<WheelPlatform>,
    #[serde(default)]
    resolved_packages: Option<Vec<ResolvedWheelPackage>>,
    requirements: Vec<String>,
    revision: u32,
    runtime: String,
}

#[derive(Serialize)]
struct CanonicalWheelBundle<'a> {
    files: &'a [WheelBundleFileEntry],
    requirements: &'a [String],
    revision: u32,
    runtime: &'a str,
}

fn is_hex_sha256(value: &str) -> bool {
    value.len() == 64
        && value
            .bytes()
            .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
}

fn valid_bundle_entry_path(path: &str) -> bool {
    let segments: Vec<&str> = path.split('/').collect();
    !(path.is_empty()
        || path.len() > 256
        || path == "bundle.json"
        || path.starts_with('/')
        || path.ends_with('/')
        || path.contains('\\')
        || path.bytes().any(|b| b.is_ascii_control())
        || segments.len() > 32
        || segments.iter().any(|seg| {
            seg.is_empty()
                || matches!(*seg, "." | "..")
                || seg.starts_with('.')
                || seg.ends_with('.')
        }))
}

pub(crate) fn verify_wheels_bundle_dir(
    wheels_dir: &Path,
    expected_manifest_sha: Option<&str>,
) -> Result<(), String> {
    let dir_meta = std::fs::symlink_metadata(wheels_dir)
        .map_err(|err| format!("failed to stat wheels dir: {err}"))?;
    if dir_meta.file_type().is_symlink() || !dir_meta.file_type().is_dir() {
        return Err("wheels directory must be a non-symlink directory".to_owned());
    }
    let bundle_file = open_nofollow(&wheels_dir.join("bundle.json"))?;
    let bundle_meta = bundle_file.metadata().map_err(|e| e.to_string())?;
    if bundle_meta.len() > MAX_WHEELS_BUNDLE_JSON_BYTES {
        return Err("wheels bundle.json exceeds size limit".to_owned());
    }
    let mut bundle_bytes = Vec::new();
    bundle_file
        .take(MAX_WHEELS_BUNDLE_JSON_BYTES + 1)
        .read_to_end(&mut bundle_bytes)
        .map_err(|e| e.to_string())?;
    if bundle_bytes.is_empty() || bundle_bytes.len() as u64 > MAX_WHEELS_BUNDLE_JSON_BYTES {
        return Err("wheels bundle.json size out of bounds".to_owned());
    }
    let manifest: WheelBundleManifest = serde_json::from_slice(&bundle_bytes)
        .map_err(|_| "invalid wheels bundle.json".to_owned())?;
    if manifest.revision != 1
        || manifest.runtime != SKILL_WHEELS_RUNTIME
        || !is_hex_sha256(&manifest.dependency_bundle_sha256)
        || manifest.files.len() > MAX_WHEELS_BUNDLE_FILES
        || manifest.requirements.len() > MAX_WHEELS_REQUIREMENTS
    {
        return Err("invalid wheels bundle metadata".to_owned());
    }
    if let Some(platform) = &manifest.platform
        && (platform.os != "linux"
            || !matches!(platform.arch.as_str(), "amd64" | "arm64")
            || platform.abi != "gnu")
    {
        return Err("invalid wheels bundle platform".to_owned());
    }
    if let Some(packages) = &manifest.resolved_packages {
        if packages.len() > MAX_WHEELS_BUNDLE_FILES {
            return Err("invalid wheels bundle resolved_packages bound".to_owned());
        }
        let valid_token = |s: &str, max: usize| {
            !s.is_empty() && s.len() <= max && s.bytes().all(|b| (0x21..=0x7e).contains(&b))
        };
        let mut prev: Option<(&str, &str, &str)> = None;
        for pkg in packages {
            if !valid_token(&pkg.name, 256)
                || !valid_token(&pkg.version, 128)
                || !is_hex_sha256(&pkg.wheel_sha256)
            {
                return Err("invalid wheels bundle resolved package".to_owned());
            }
            let cur = (
                pkg.name.as_str(),
                pkg.version.as_str(),
                pkg.wheel_sha256.as_str(),
            );
            if prev.is_some_and(|p| cur <= p) {
                return Err("unsorted or duplicate wheels bundle resolved package".to_owned());
            }
            prev = Some(cur);
        }
    }
    if let Some(expected) = expected_manifest_sha
        && manifest.dependency_bundle_sha256 != expected
    {
        return Err("wheels bundle digest does not match expected manifest SHA-256".to_owned());
    }
    let canonical = serde_json::to_vec(&CanonicalWheelBundle {
        files: &manifest.files,
        requirements: &manifest.requirements,
        revision: manifest.revision,
        runtime: &manifest.runtime,
    })
    .map_err(|_| "failed to serialize canonical wheels manifest".to_owned())?;
    let computed_sha = sha256_hex(&canonical);
    if computed_sha != manifest.dependency_bundle_sha256 {
        return Err("wheels bundle.json self-digest verification failed".to_owned());
    }

    let mut expected: BTreeMap<String, (u64, String)> = BTreeMap::new();
    let mut total_bytes = 0_u64;
    let mut prev_path = String::new();
    for entry in &manifest.files {
        if !valid_bundle_entry_path(&entry.path)
            || !is_hex_sha256(&entry.sha256)
            || (!prev_path.is_empty() && entry.path <= prev_path)
        {
            return Err("invalid or unsorted entry in wheels bundle.json".to_owned());
        }
        prev_path.clone_from(&entry.path);
        total_bytes = total_bytes
            .checked_add(entry.bytes)
            .ok_or_else(|| "wheels bundle byte overflow".to_owned())?;
        if total_bytes > MAX_WHEELS_BUNDLE_BYTES {
            return Err("wheels bundle exceeds 256 MiB limit".to_owned());
        }
        expected.insert(entry.path.clone(), (entry.bytes, entry.sha256.clone()));
    }

    let mut seen = BTreeSet::new();
    walk_wheels_dir(wheels_dir, "", 1, &expected, &mut seen)?;
    if seen.len() != expected.len() {
        return Err("missing declared file in wheels directory".to_owned());
    }
    Ok(())
}

fn walk_wheels_dir(
    dir: &Path,
    prefix: &str,
    depth: usize,
    expected: &BTreeMap<String, (u64, String)>,
    seen: &mut BTreeSet<String>,
) -> Result<(), String> {
    if depth > 32 {
        return Err("wheels directory depth limit exceeded".to_owned());
    }
    for entry in std::fs::read_dir(dir).map_err(|e| e.to_string())? {
        let entry = entry.map_err(|e| e.to_string())?;
        let name = entry
            .file_name()
            .into_string()
            .map_err(|_| "non-UTF8 filename in wheels directory".to_owned())?;
        let rel = if prefix.is_empty() {
            name
        } else {
            format!("{prefix}/{name}")
        };
        let path = entry.path();
        let lmeta = std::fs::symlink_metadata(&path).map_err(|e| e.to_string())?;
        if lmeta.file_type().is_symlink() {
            return Err("symlink rejected in wheels directory".to_owned());
        }
        if lmeta.file_type().is_dir() {
            walk_wheels_dir(&path, &rel, depth + 1, expected, seen)?;
            continue;
        }
        if !lmeta.file_type().is_file() {
            return Err("non-regular file rejected in wheels directory".to_owned());
        }
        if rel == "bundle.json" {
            continue;
        }
        let Some((exp_bytes, exp_sha)) = expected.get(&rel) else {
            return Err(format!("unexpected file in wheels directory: {rel}"));
        };
        let mut file = open_nofollow(&path)?;
        let meta = file.metadata().map_err(|e| e.to_string())?;
        if meta.len() != *exp_bytes {
            return Err(format!("size mismatch on wheel file {rel}"));
        }
        let mut hasher = Sha256::new();
        let mut buf = [0_u8; 32 * 1024];
        let mut read_total = 0_u64;
        loop {
            let n = file.read(&mut buf).map_err(|e| e.to_string())?;
            if n == 0 {
                break;
            }
            read_total = read_total.saturating_add(n as u64);
            if read_total > *exp_bytes {
                return Err(format!("size mismatch on wheel file {rel}"));
            }
            hasher.update(&buf[..n]);
        }
        if read_total != *exp_bytes {
            return Err(format!("size mismatch on wheel file {rel}"));
        }
        if hex_lower(&hasher.finalize()) != *exp_sha {
            return Err(format!("SHA-256 mismatch on wheel file {rel}"));
        }
        seen.insert(rel);
    }
    Ok(())
}

fn collect_output_manifest(out_dir: &Path) -> Result<Vec<OutputManifestItem>, String> {
    let mut items = Vec::new();
    let mut total_bytes = 0_u64;
    let mut seen_lower = BTreeSet::new();
    walk_output_dir(
        out_dir,
        "",
        1,
        &mut items,
        &mut total_bytes,
        &mut seen_lower,
    )?;
    items.sort_by(|a, b| a.path.cmp(&b.path));
    Ok(items)
}

fn walk_output_dir(
    dir: &Path,
    prefix: &str,
    depth: usize,
    items: &mut Vec<OutputManifestItem>,
    total_bytes: &mut u64,
    seen_lower: &mut BTreeSet<String>,
) -> Result<(), String> {
    if depth > MAX_OUTPUT_DEPTH {
        return Err("output depth exceeds 4".to_owned());
    }
    for entry in std::fs::read_dir(dir).map_err(|e| e.to_string())? {
        let entry = entry.map_err(|e| e.to_string())?;
        let name = entry.file_name();
        let Some(name_str) = name.to_str() else {
            return Err("non-UTF-8 output filename rejected".to_owned());
        };
        if name_str.starts_with('.') || name_str.contains('\0') {
            return Err("hidden dotfile rejected in /workspace/out".to_owned());
        }
        let rel = if prefix.is_empty() {
            name_str.to_owned()
        } else {
            format!("{prefix}/{name_str}")
        };
        if rel.len() > MAX_OUTPUT_PATH_BYTES {
            return Err("output path exceeds 256 bytes".to_owned());
        }
        let meta = std::fs::symlink_metadata(entry.path()).map_err(|e| e.to_string())?;
        if meta.file_type().is_symlink() {
            return Err("symlink rejected in /workspace/out".to_owned());
        }
        if meta.file_type().is_dir() {
            walk_output_dir(
                &entry.path(),
                &rel,
                depth + 1,
                items,
                total_bytes,
                seen_lower,
            )?;
            continue;
        }
        if !meta.file_type().is_file() {
            return Err("special file rejected in /workspace/out".to_owned());
        }
        if !seen_lower.insert(rel.to_ascii_lowercase()) {
            return Err("case-insensitive filename collision in /workspace/out".to_owned());
        }
        if items.len() >= MAX_OUTPUT_FILES {
            return Err("output file count exceeds 32".to_owned());
        }
        if meta.len() > MAX_OUTPUT_FILE_BYTES {
            return Err("output file exceeds 25 MiB".to_owned());
        }
        *total_bytes = total_bytes
            .checked_add(meta.len())
            .filter(|&sum| sum <= MAX_OUTPUT_TOTAL_BYTES)
            .ok_or_else(|| "total output quota exceeds 50 MiB".to_owned())?;
        let mut file = open_nofollow(&entry.path())?;
        let mut hasher = Sha256::new();
        let mut buf = [0_u8; 32 * 1024];
        loop {
            let n = file.read(&mut buf).map_err(|e| e.to_string())?;
            if n == 0 {
                break;
            }
            hasher.update(&buf[..n]);
        }
        items.push(OutputManifestItem {
            path: rel,
            size_bytes: meta.len(),
            sha256: hex_lower(&hasher.finalize()),
        });
    }
    Ok(())
}

fn read_bounded_stream(stream: Option<impl std::io::Read>, cap: usize) -> Vec<u8> {
    let Some(reader) = stream else {
        return Vec::new();
    };
    let mut out = Vec::new();
    let _ = reader.take(cap as u64).read_to_end(&mut out);
    out
}

fn truncate_utf8(bytes: &[u8], max_bytes: usize) -> String {
    let raw = String::from_utf8_lossy(bytes);
    if raw.len() <= max_bytes {
        return raw.into_owned();
    }
    let mut end = max_bytes;
    while end > 0 && !raw.is_char_boundary(end) {
        end -= 1;
    }
    raw[..end].to_owned()
}

fn sha256_hex(bytes: &[u8]) -> String {
    hex_lower(&Sha256::digest(bytes))
}

fn hex_lower(bytes: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for &b in bytes {
        out.push(char::from(HEX[usize::from(b >> 4)]));
        out.push(char::from(HEX[usize::from(b & 0x0f)]));
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::symlink;

    #[test]
    fn python_command_clears_env_sets_minimal_safe_vars_and_cwd() {
        let cmd = build_python_command(
            DEFAULT_PYTHON_BIN,
            Path::new("/workspace/skill/scripts/run.py"),
            &["--mode".to_owned(), "fast".to_owned()],
            Path::new("/workspace/out"),
            Path::new("/workspace/tmp"),
            Path::new("/workspace/skill"),
            Path::new("/workspace/in"),
            None,
        );
        assert_eq!(cmd.get_program(), DEFAULT_PYTHON_BIN);
        assert_eq!(cmd.get_current_dir(), Some(Path::new("/workspace/out")));
        let args: Vec<_> = cmd.get_args().map(|a| a.to_str().unwrap()).collect();
        assert_eq!(args, ["/workspace/skill/scripts/run.py", "--mode", "fast"]);
        let envs: std::collections::BTreeMap<_, _> = cmd
            .get_envs()
            .map(|(k, v)| {
                (
                    k.to_str().unwrap().to_owned(),
                    v.and_then(|s| s.to_str()).unwrap_or("").to_owned(),
                )
            })
            .collect();
        assert_eq!(
            envs.get("PYTHONDONTWRITEBYTECODE").map(String::as_str),
            Some("1")
        );
        assert_eq!(envs.get("PYTHONNOUSERSITE").map(String::as_str), Some("1"));
        assert_eq!(envs.get("HOME").map(String::as_str), Some("/workspace/tmp"));
        assert_eq!(
            envs.get("ELITEA_OUTPUT_DIR").map(String::as_str),
            Some("/workspace/out")
        );
        assert!(!envs.contains_key("PYTHONPATH"));

        let with_wheels = build_python_command(
            DEFAULT_PYTHON_BIN,
            Path::new("/workspace/skill/scripts/run.py"),
            &[],
            Path::new("/workspace/out"),
            Path::new("/workspace/tmp"),
            Path::new("/workspace/skill"),
            Path::new("/workspace/in"),
            Some(Path::new("/workspace/wheels")),
        );
        let envs2: std::collections::BTreeMap<_, _> = with_wheels
            .get_envs()
            .map(|(k, v)| {
                (
                    k.to_str().unwrap().to_owned(),
                    v.and_then(|s| s.to_str()).unwrap_or("").to_owned(),
                )
            })
            .collect();
        assert_eq!(
            envs2.get("PYTHONPATH").map(String::as_str),
            Some("/workspace/wheels")
        );
    }

    #[test]
    fn executes_verified_python3_script_without_shell_and_refuses_symlinks() {
        let dir = tempfile::tempdir().unwrap();
        let skill_dir = dir.path().join("skill");
        let in_dir = dir.path().join("in");
        let out_dir = dir.path().join("out");
        let tmp_dir = dir.path().join("tmp");
        std::fs::create_dir_all(skill_dir.join("scripts")).unwrap();
        std::fs::create_dir_all(&in_dir).unwrap();
        std::fs::create_dir_all(&out_dir).unwrap();
        std::fs::create_dir_all(&tmp_dir).unwrap();

        let script = b"import os, pathlib, sys\nassert os.environ.get('PYTHONDONTWRITEBYTECODE') == '1'\nassert 'SECRET' not in os.environ\ndata = pathlib.Path(os.environ['ELITEA_INPUT_DIR'], 'data.txt').read_text()\npathlib.Path('result.txt').write_text(data.upper() + ':' + sys.argv[1])\nprint('ok-stdout')\n";
        std::fs::write(skill_dir.join("scripts/upper.py"), script).unwrap();
        let input_bytes = b"hello";
        std::fs::write(in_dir.join("data.txt"), input_bytes).unwrap();
        let script_sha = sha256_hex(script);
        let input_sha = sha256_hex(input_bytes);
        let spec_val = serde_json::json!({
            "skill_version_id": "00000000-0000-0000-0000-000000000007",
            "manifest_sha256": "a".repeat(64),
            "script_path": "scripts/upper.py",
            "args": ["arg1"],
            "input_artifacts": [{"artifact_id": "att-1", "path": "data.txt", "sha256": input_sha, "size_bytes": 5}],
            "env_empty": true,
            "network_none": true,
            "timeout_seconds": 15
        });
        let spec: SkillScriptSpec = serde_json::from_value(spec_val).unwrap();
        let request = serde_json::json!({
            "revision": 6,
            "input": {
                "skill_package_files": [{"path": "scripts/upper.py", "sha256": script_sha}],
                "stdin_utf8": ""
            }
        });
        let python = if Path::new(DEFAULT_PYTHON_BIN).exists() {
            DEFAULT_PYTHON_BIN
        } else {
            "python3"
        };
        let receipt = execute_in_dirs(
            python, &request, &spec, &skill_dir, &in_dir, &out_dir, &tmp_dir, None,
        )
        .unwrap();
        assert_eq!(receipt.status, "completed");
        assert_eq!(receipt.exit_code, 0);
        assert!(receipt.stdout.contains("ok-stdout"));
        assert_eq!(receipt.output_manifest.len(), 1);
        assert_eq!(receipt.output_manifest[0].path, "result.txt");
        assert_eq!(
            std::fs::read_to_string(out_dir.join("result.txt")).unwrap(),
            "HELLO:arg1"
        );

        // Symlinked script is rejected with O_NOFOLLOW before spawning python3.
        std::fs::remove_file(skill_dir.join("scripts/upper.py")).unwrap();
        std::fs::write(dir.path().join("outside.py"), script).unwrap();
        symlink(
            dir.path().join("outside.py"),
            skill_dir.join("scripts/upper.py"),
        )
        .unwrap();
        assert!(
            execute_in_dirs(
                python, &request, &spec, &skill_dir, &in_dir, &out_dir, &tmp_dir, None
            )
            .is_err()
        );
    }

    #[test]
    fn verifies_and_imports_wheels_and_fails_closed_on_tampering() {
        let dir = tempfile::tempdir().unwrap();
        let skill_dir = dir.path().join("skill");
        let in_dir = dir.path().join("in");
        let out_dir = dir.path().join("out");
        let tmp_dir = dir.path().join("tmp");
        let wheels_dir = dir.path().join("wheels");
        std::fs::create_dir_all(skill_dir.join("scripts")).unwrap();
        std::fs::create_dir_all(&in_dir).unwrap();
        std::fs::create_dir_all(&out_dir).unwrap();
        std::fs::create_dir_all(&tmp_dir).unwrap();
        std::fs::create_dir_all(wheels_dir.join("demo_pkg")).unwrap();

        let pkg_bytes = b"VALUE = 'from-wheel'\n";
        std::fs::write(wheels_dir.join("demo_pkg/__init__.py"), pkg_bytes).unwrap();
        let pkg_sha = sha256_hex(pkg_bytes);
        let entries = vec![WheelBundleFileEntry {
            bytes: pkg_bytes.len() as u64,
            path: "demo_pkg/__init__.py".to_owned(),
            sha256: pkg_sha,
        }];
        let reqs = vec!["demo_pkg".to_owned()];
        let canonical = serde_json::to_vec(&CanonicalWheelBundle {
            files: &entries,
            requirements: &reqs,
            revision: 1,
            runtime: SKILL_WHEELS_RUNTIME,
        })
        .unwrap();
        let bundle_sha = sha256_hex(&canonical);
        let bundle_json = serde_json::json!({
            "dependency_bundle_sha256": bundle_sha,
            "files": entries,
            "requirements": reqs,
            "revision": 1,
            "runtime": SKILL_WHEELS_RUNTIME,
        });
        std::fs::write(
            wheels_dir.join("bundle.json"),
            serde_json::to_vec(&bundle_json).unwrap(),
        )
        .unwrap();

        let script =
            b"import demo_pkg, pathlib\npathlib.Path('wheel.txt').write_text(demo_pkg.VALUE)\n";
        std::fs::write(skill_dir.join("scripts/use_wheel.py"), script).unwrap();
        let script_sha = sha256_hex(script);

        let spec_val = serde_json::json!({
            "skill_version_id": "00000000-0000-0000-0000-000000000008",
            "manifest_sha256": "b".repeat(64),
            "script_path": "scripts/use_wheel.py",
            "args": [],
            "input_artifacts": [],
            "env_empty": true,
            "network_none": true,
            "dependency_bundle_sha256": "c".repeat(64),
            "timeout_seconds": 15
        });
        let spec: SkillScriptSpec = serde_json::from_value(spec_val).unwrap();
        let request = serde_json::json!({
            "revision": 6,
            "dependency_bundle_sha256": "c".repeat(64),
            "input": {
                "skill_package_files": [{"path": "scripts/use_wheel.py", "sha256": script_sha}],
                "stdin_utf8": "",
                "wheels_manifest_sha256": bundle_sha
            }
        });
        let python = if Path::new(DEFAULT_PYTHON_BIN).exists() {
            DEFAULT_PYTHON_BIN
        } else {
            "python3"
        };

        // Missing wheels_dir when dependency_bundle_sha256 is set must fail closed.
        assert!(
            execute_in_dirs(
                python, &request, &spec, &skill_dir, &in_dir, &out_dir, &tmp_dir, None
            )
            .is_err()
        );

        let receipt = execute_in_dirs(
            python,
            &request,
            &spec,
            &skill_dir,
            &in_dir,
            &out_dir,
            &tmp_dir,
            Some(&wheels_dir),
        )
        .unwrap();
        assert_eq!(receipt.status, "completed");
        assert_eq!(
            std::fs::read_to_string(out_dir.join("wheel.txt")).unwrap(),
            "from-wheel"
        );

        // Tamper with a wheel file -> must reject before running Python.
        std::fs::write(
            wheels_dir.join("demo_pkg/__init__.py"),
            b"VALUE = 'pwned'\n",
        )
        .unwrap();
        assert!(
            execute_in_dirs(
                python,
                &request,
                &spec,
                &skill_dir,
                &in_dir,
                &out_dir,
                &tmp_dir,
                Some(&wheels_dir),
            )
            .is_err()
        );

        // Restore and inject unexpected extra file -> must reject.
        std::fs::write(wheels_dir.join("demo_pkg/__init__.py"), pkg_bytes).unwrap();
        std::fs::write(wheels_dir.join("rogue.py"), b"x = 1\n").unwrap();
        assert!(
            execute_in_dirs(
                python,
                &request,
                &spec,
                &skill_dir,
                &in_dir,
                &out_dir,
                &tmp_dir,
                Some(&wheels_dir),
            )
            .is_err()
        );
    }

    #[test]
    fn verify_wheels_bundle_dir_rejects_null_platform_excess_reqs_and_unsafe_paths() {
        let dir = tempfile::tempdir().unwrap();
        let write_bundle = |wheels_dir: &Path,
                            files: &[WheelBundleFileEntry],
                            reqs: &[String],
                            platform: Option<serde_json::Value>| {
            let canonical = serde_json::to_vec(&CanonicalWheelBundle {
                files,
                requirements: reqs,
                revision: 1,
                runtime: SKILL_WHEELS_RUNTIME,
            })
            .unwrap();
            let digest = sha256_hex(&canonical);
            let mut obj = serde_json::json!({
                "dependency_bundle_sha256": digest,
                "files": files,
                "requirements": reqs,
                "revision": 1,
                "runtime": SKILL_WHEELS_RUNTIME,
            });
            if let Some(val) = platform {
                obj["platform"] = val;
            }
            std::fs::write(
                wheels_dir.join("bundle.json"),
                serde_json::to_vec(&obj).unwrap(),
            )
            .unwrap();
        };

        let wheels = dir.path().join("wheels");
        std::fs::create_dir_all(wheels.join("pkg")).unwrap();
        std::fs::write(wheels.join("pkg/__init__.py"), b"X = 1\n").unwrap();
        let file_entry = WheelBundleFileEntry {
            bytes: 6,
            path: "pkg/__init__.py".to_owned(),
            sha256: sha256_hex(b"X = 1\n"),
        };

        let reqs_128: Vec<String> = (0..128).map(|i| format!("pkg{i}")).collect();
        let reqs_129: Vec<String> = (0..129).map(|i| format!("pkg{i}")).collect();
        write_bundle(&wheels, std::slice::from_ref(&file_entry), &reqs_128, None);
        assert!(verify_wheels_bundle_dir(&wheels, None).is_ok());

        write_bundle(&wheels, std::slice::from_ref(&file_entry), &reqs_129, None);
        assert_eq!(
            verify_wheels_bundle_dir(&wheels, None).unwrap_err(),
            "invalid wheels bundle metadata"
        );

        write_bundle(
            &wheels,
            std::slice::from_ref(&file_entry),
            &["pkg".to_owned()],
            Some(serde_json::Value::Null),
        );
        assert_eq!(
            verify_wheels_bundle_dir(&wheels, None).unwrap_err(),
            "invalid wheels bundle.json"
        );

        let deep_path = (0..33)
            .map(|i| format!("d{i}"))
            .collect::<Vec<_>>()
            .join("/");
        let long_path = format!("pkg/{}.py", "a".repeat(253));
        for bad_path in [
            "pkg/.hidden.py",
            "pkg/trailing.",
            "pkg/bad\nname.py",
            deep_path.as_str(),
            long_path.as_str(),
        ] {
            let bad_entry = WheelBundleFileEntry {
                bytes: 0,
                path: bad_path.to_owned(),
                sha256: sha256_hex(b""),
            };
            write_bundle(&wheels, &[bad_entry], &["pkg".to_owned()], None);
            // The path rule must be what refuses it, not a later missing-file check.
            assert_eq!(
                verify_wheels_bundle_dir(&wheels, None).unwrap_err(),
                "invalid or unsorted entry in wheels bundle.json",
                "{bad_path:?}"
            );
        }
    }
}
