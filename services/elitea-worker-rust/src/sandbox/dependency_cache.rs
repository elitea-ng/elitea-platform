//! Domain-separated dependency cache keys, lock platform checks, and cached-bundle admission.
use std::collections::{BTreeMap, BTreeSet};

use ring::digest;

use super::code_packages::{CodePackagePolicy, Registries, declared_python};
use super::dependency_bundle::DependencyBundle;
use super::native_bundle::NativePlatform;
use super::preparation::canonical_dependency_spec;
use super::request::Language;

const CACHE_KEY_DOMAIN: &[u8] = b"elitea.sandbox.dep-cache-key.v1\0";
const MAX_LOCK_BYTES: usize = 4 * 1024 * 1024;
const MAX_PYTHON_SCAN_BYTES: usize = 768 * 1024;
const MAX_EXTRACTED_REQS: usize = 128;

pub(crate) const PYODIDE_RUNTIME_KIND: &str = "pyodide-0.29.0";
pub(crate) const SKILL_WHEELS_RUNTIME_KIND: &str = super::dependency_bundle::SKILL_WHEELS_RUNTIME;
pub(crate) const DENO_RUNTIME_KIND: &str = "deno";
pub(crate) const CARGO_RUNTIME_KIND: &str = "cargo";
pub(crate) const NODE_26_RUNTIME_KIND: &str = "node-26";

const SKIP_IMPORTS: &[&str] = &["micropip", "elitea_platform"];

/// Exact alias table from `services/elitea-code-runner/adapters/prepare_skill_python.py`.
const IMPORT_TO_PYPI_ALIASES: &[(&str, &str)] = &[
    ("PIL", "Pillow"),
    ("yaml", "PyYAML"),
    ("bs4", "beautifulsoup4"),
    ("docx", "python-docx"),
    ("pptx", "python-pptx"),
    ("fitz", "PyMuPDF"),
    ("cv2", "opencv-python-headless"),
    ("sklearn", "scikit-learn"),
    ("dateutil", "python-dateutil"),
    ("dotenv", "python-dotenv"),
    ("jwt", "PyJWT"),
    ("Crypto", "pycryptodome"),
    ("magic", "python-magic"),
];

/// Conservative Python 3.12 standard-library root modules (matches `code_remote.rs`).
const PYTHON_STDLIB: &[&str] = &[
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

/// Every identity-bearing field bound into the Wave 7C project dependency cache key.
pub(crate) struct DependencyCacheKeyInput<'a> {
    pub language: Language,
    pub bundle_runtime_kind: &'a str,
    pub platform: Option<&'a NativePlatform>,
    pub preparer_image_digest: &'a str,
    pub preparer_policy_revision: &'a str,
    pub execution_image_digest: &'a str,
    pub execution_policy_revision: &'a str,
    pub dependency_spec: &'a [u8; 32],
    pub packages: &'a CodePackagePolicy,
    pub author_lock: Option<&'a BTreeMap<String, String>>,
}

/// Compute the 32-byte domain-separated SHA-256 dependency cache key with
/// length-prefixed framing on every bound field.
#[must_use]
pub(crate) fn compute_dependency_cache_key(input: &DependencyCacheKeyInput<'_>) -> [u8; 32] {
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(CACHE_KEY_DOMAIN);
    update_lp(&mut ctx, language_label(input.language).as_bytes());
    update_lp(&mut ctx, input.bundle_runtime_kind.as_bytes());
    let platform = format_platform(input.platform);
    update_lp(&mut ctx, platform.as_bytes());
    update_lp(&mut ctx, input.preparer_image_digest.as_bytes());
    update_lp(&mut ctx, input.preparer_policy_revision.as_bytes());
    update_lp(&mut ctx, input.execution_image_digest.as_bytes());
    update_lp(&mut ctx, input.execution_policy_revision.as_bytes());
    update_lp(&mut ctx, input.dependency_spec);
    update_package_policy(&mut ctx, input.packages);
    update_author_lock(&mut ctx, input.author_lock);
    finish_digest(ctx)
}

/// Canonicalize a single-script Python Code dependency spec (excluding script body and timeout).
/// Falls back to hashing the exact source bytes when dynamic/unparseable constructs appear so
/// ambiguous inputs never produce a false cache hit.
#[must_use]
pub(crate) fn canonical_python_dependency_spec(
    runtime: &str,
    policy_revision: &str,
    source: &str,
    platform: Option<&NativePlatform>,
    registries: Option<&Registries>,
) -> [u8; 32] {
    let Some(extracted) = extract_single_script_python_requirements(source) else {
        return raw_spec_digest(b"raw_source", source.as_bytes());
    };
    let req_refs: Vec<&str> = extracted.iter().map(String::as_str).collect();
    let Ok(spec_hash) = canonical_dependency_spec(
        Language::Python,
        runtime,
        policy_revision,
        platform,
        registries,
        &req_refs,
    ) else {
        return raw_spec_digest(b"raw_source", source.as_bytes());
    };
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(b"elitea.sandbox.dep-spec-python-code.v1\0");
    update_lp(&mut ctx, b"python_code");
    update_lp(&mut ctx, &spec_hash);
    finish_digest(ctx)
}

/// Canonicalize a skill's Python dependency spec matching `prepare_skill_python.py`'s
/// Tier 1 (manifest) + Tier 2 (PEP 723) + Tier 3 (static AST + `micropip` minus local stems).
///
/// - When `requirements.txt` or `pyproject.toml` exists: tagged `"manifest"`, binding normalized
///   `requirements.txt` lines (preserving options/markers/hashes verbatim), exact `pyproject.toml`
///   bytes, and any undeclared Tier 2/Tier 3 requirements discovered from `scripts/*.py` so extra
///   script imports can never collide with a manifest-only cache entry.
/// - Otherwise: tagged `"script_ast"`, binding `canonical_dependency_spec(...)` over discovered
///   requirements plus sorted local `.py` module stems under `scripts/`.
#[must_use]
pub(crate) fn canonical_skill_python_dependency_spec(
    _script_path: &str,
    skill_files: &[crate::agents::skills_runtime::HydratedSkillFile],
    policy_revision: &str,
    platform: Option<&NativePlatform>,
    registries: Option<&Registries>,
) -> [u8; 32] {
    let mut sorted_files: Vec<_> = skill_files.iter().collect();
    sorted_files.sort_by(|a, b| a.path.cmp(&b.path));

    let req_txt = sorted_files
        .iter()
        .find(|f| f.path == "requirements.txt")
        .copied();
    let pyproj = sorted_files
        .iter()
        .find(|f| f.path == "pyproject.toml")
        .copied();
    let has_manifest = req_txt.is_some() || pyproj.is_some();

    let local_stems = collect_local_script_stems(sorted_files.iter().map(|f| f.path.as_str()));

    let Some(spec) = build_skill_python_spec(
        &sorted_files,
        req_txt,
        pyproj,
        has_manifest,
        &local_stems,
        policy_revision,
        platform,
        registries,
    ) else {
        return raw_skill_digest(&sorted_files);
    };
    spec
}

/// Verify a cached Python bundle's recorded `requirements` against the active
/// `CodePackagePolicy` and optional `author_lock` shape. Returns `Err(&'static str)`
/// with a safe static reason when admission fails.
///
/// # Errors
/// Returns a static error code when the bundle is not Python, any requirement fails
/// strict PEP 508 validation or is refused by the active package policy/allowlist,
/// or the provided `author_lock` is malformed.
pub(crate) fn verify_cached_python_bundle_allowlist(
    bundle: &DependencyBundle,
    policy: &CodePackagePolicy,
    author_lock: Option<&BTreeMap<String, String>>,
) -> Result<(), &'static str> {
    let DependencyBundle::PythonV1(python) = bundle else {
        return Err("bundle_kind_mismatch");
    };
    if let Some(lock) = author_lock
        && (lock.is_empty()
            || lock.len() > 2048
            || lock.iter().any(|(k, v)| {
                k.is_empty()
                    || k.len() > 512
                    || v.is_empty()
                    || v.len() > 256
                    || !k.bytes().all(|b| (0x21..=0x7e).contains(&b))
                    || !v.bytes().all(|b| (0x21..=0x7e).contains(&b))
            }))
    {
        return Err("author_lock_invalid");
    }
    if python
        .requirements()
        .iter()
        .any(|req| !is_valid_pep508_requirement(req))
    {
        return Err("invalid_cached_requirement");
    }
    if !policy.restricts() {
        return Ok(());
    }
    let declared: Vec<_> = python
        .requirements()
        .iter()
        .map(|req| declared_python(req))
        .collect();
    policy
        .admit(&declared)
        .map_err(|_| "cached_package_not_allowed")
}

/// Validate one PEP 508 name/version specifier matching `prepare_skill_python.py`'s
/// `validate_requirement` grammar (no URLs, VCS, paths, options, markers, or controls).
fn is_valid_pep508_requirement(raw: &str) -> bool {
    if raw.is_empty() || !raw.bytes().all(|b| (0x20..=0x7e).contains(&b)) {
        return false;
    }
    let spec = raw.trim();
    if spec.is_empty()
        || spec.len() > 256
        || spec.starts_with('-')
        || spec.contains([':', '/', '@', ';', '\\'])
        || spec.contains("..")
    {
        return false;
    }
    let bytes = spec.as_bytes();
    let is_name_char = |b: u8| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-');
    if !bytes.first().is_some_and(u8::is_ascii_alphanumeric) {
        return false;
    }
    let mut i = 1;
    while i < bytes.len() && is_name_char(bytes[i]) {
        i += 1;
    }
    if bytes.get(i) == Some(&b'[') {
        i += 1;
        let extras_start = i;
        while i < bytes.len() && (is_name_char(bytes[i]) || bytes[i] == b',') {
            i += 1;
        }
        if i == extras_start || bytes.get(i) != Some(&b']') {
            return false;
        }
        i += 1;
    }
    if i == bytes.len() {
        return true;
    }
    loop {
        while i < bytes.len() && bytes[i].is_ascii_whitespace() {
            i += 1;
        }
        let rest = &spec[i..];
        let op_len = if rest.starts_with("===") {
            3
        } else if ["==", "!=", "<=", ">=", "~="]
            .iter()
            .any(|op| rest.starts_with(op))
        {
            2
        } else if matches!(rest.as_bytes().first(), Some(b'<' | b'>')) {
            1
        } else {
            return false;
        };
        i += op_len;
        while i < bytes.len() && bytes[i].is_ascii_whitespace() {
            i += 1;
        }
        let ver_start = i;
        while i < bytes.len()
            && (bytes[i].is_ascii_alphanumeric()
                || matches!(bytes[i], b'.' | b'_' | b'+' | b'!' | b'*' | b'~' | b'-'))
        {
            i += 1;
        }
        if i == ver_start {
            return false;
        }
        while i < bytes.len() && bytes[i].is_ascii_whitespace() {
            i += 1;
        }
        if i == bytes.len() {
            return true;
        }
        if bytes[i] != b',' {
            return false;
        }
        i += 1;
    }
}

/// Cross-check a `cpython-3.12-skill-wheels` `elitea-python-lock.json` (`bundle.json`)
/// against the configured `NativePlatform`. Fails closed when `platform` is absent,
/// duplicated, malformed, oversized, or mismatched.
#[must_use]
pub(crate) fn matches_lock_platform(lock_bytes: &[u8], expected: &NativePlatform) -> bool {
    if lock_bytes.is_empty() || lock_bytes.len() > MAX_LOCK_BYTES {
        return false;
    }
    parse_lock_platform_unique(lock_bytes).as_ref() == Some(expected)
}

fn parse_lock_platform_unique(lock_bytes: &[u8]) -> Option<NativePlatform> {
    struct LockHeader(Option<NativePlatform>);
    struct HeaderVisitor;

    impl<'de> serde::de::Visitor<'de> for HeaderVisitor {
        type Value = LockHeader;

        fn expecting(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            formatter.write_str("a JSON object with at most one platform field")
        }

        fn visit_map<M: serde::de::MapAccess<'de>>(
            self,
            mut map: M,
        ) -> Result<Self::Value, M::Error> {
            let mut seen_platform = false;
            let mut platform: Option<NativePlatform> = None;
            while let Some(key) = map.next_key::<String>()? {
                if key == "platform" {
                    if seen_platform {
                        return Err(serde::de::Error::custom("duplicate platform field"));
                    }
                    seen_platform = true;
                    platform = map.next_value::<Option<NativePlatform>>()?;
                } else {
                    let _: serde::de::IgnoredAny = map.next_value()?;
                }
            }
            Ok(LockHeader(platform))
        }
    }

    impl<'de> serde::Deserialize<'de> for LockHeader {
        fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
            deserializer.deserialize_map(HeaderVisitor)
        }
    }

    serde_json::from_slice::<LockHeader>(lock_bytes)
        .ok()
        .and_then(|header| header.0)
}

#[allow(clippy::too_many_arguments)]
fn build_skill_python_spec(
    sorted_files: &[&crate::agents::skills_runtime::HydratedSkillFile],
    req_txt: Option<&crate::agents::skills_runtime::HydratedSkillFile>,
    pyproj: Option<&crate::agents::skills_runtime::HydratedSkillFile>,
    has_manifest: bool,
    local_stems: &BTreeSet<String>,
    policy_revision: &str,
    platform: Option<&NativePlatform>,
    registries: Option<&Registries>,
) -> Option<[u8; 32]> {
    let mut declared_pkgs = BTreeSet::new();
    let mut manifest_req_lines = Vec::new();
    if let Some(file) = req_txt {
        let text = valid_utf8_bounded(&file.bytes)?;
        manifest_req_lines = normalize_requirements_txt(text, &mut declared_pkgs)?;
    }
    if let Some(file) = pyproj {
        let text = valid_utf8_bounded(&file.bytes)?;
        collect_pyproject_declared_pkgs(text, &mut declared_pkgs)?;
    }

    let mut script_reqs = BTreeSet::new();
    let mut script_declared = declared_pkgs.clone();
    let mut ast_imports = BTreeSet::new();
    for file in sorted_files {
        if !file.path.starts_with("scripts/") || !has_py_extension(&file.path) {
            continue;
        }
        let text = valid_utf8_bounded(&file.bytes)?;
        let (pep723, micropip, imports) = scan_python_source(text)?;
        for req in pep723 {
            record_explicit_req(&req, &mut script_declared, &mut script_reqs)?;
        }
        for req in micropip {
            record_explicit_req(&req, &mut script_declared, &mut script_reqs)?;
        }
        for root in imports {
            ast_imports.insert(root);
        }
    }
    for root in ast_imports {
        if local_stems.contains(&root)
            || SKIP_IMPORTS.contains(&root.as_str())
            || PYTHON_STDLIB.contains(&root.as_str())
        {
            continue;
        }
        if script_declared.contains(&normalize_pypi_name(&root)) {
            continue;
        }
        let mapped = alias_import(&root);
        let mapped_norm = normalize_pypi_name(mapped);
        if script_declared.insert(mapped_norm) {
            script_reqs.insert(mapped.to_owned());
        }
    }
    if script_reqs.len() > MAX_EXTRACTED_REQS {
        return None;
    }

    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(b"elitea.sandbox.dep-spec-skill-python.v1\0");
    if has_manifest {
        update_lp(&mut ctx, b"manifest");
        update_lp(&mut ctx, b"requirements.txt");
        update_lp(&mut ctx, &(manifest_req_lines.len() as u64).to_be_bytes());
        for line in &manifest_req_lines {
            update_lp(&mut ctx, line.as_bytes());
        }
        update_lp(&mut ctx, b"pyproject.toml");
        match pyproj {
            Some(file) => {
                update_lp(&mut ctx, b"1");
                update_lp(&mut ctx, &file.bytes);
            }
            None => update_lp(&mut ctx, b"0"),
        }
        update_lp(&mut ctx, b"script_extras");
        update_lp(&mut ctx, &(script_reqs.len() as u64).to_be_bytes());
        for req in &script_reqs {
            update_lp(&mut ctx, req.as_bytes());
        }
        return Some(finish_digest(ctx));
    }

    let req_vec: Vec<&str> = script_reqs.iter().map(String::as_str).collect();
    let spec_hash = canonical_dependency_spec(
        Language::Python,
        SKILL_WHEELS_RUNTIME_KIND,
        policy_revision,
        platform,
        registries,
        &req_vec,
    )
    .ok()?;
    update_lp(&mut ctx, b"script_ast");
    update_lp(&mut ctx, &spec_hash);
    update_lp(&mut ctx, &(local_stems.len() as u64).to_be_bytes());
    for stem in local_stems {
        update_lp(&mut ctx, stem.as_bytes());
    }
    Some(finish_digest(ctx))
}

fn extract_single_script_python_requirements(source: &str) -> Option<Vec<String>> {
    if source.len() > MAX_PYTHON_SCAN_BYTES || source.contains('\0') {
        return None;
    }
    let (pep723, micropip, imports) = scan_python_source(source)?;
    let mut declared = BTreeSet::new();
    let mut reqs = BTreeSet::new();
    for req in pep723 {
        record_explicit_req(&req, &mut declared, &mut reqs)?;
    }
    for req in micropip {
        record_explicit_req(&req, &mut declared, &mut reqs)?;
    }
    for root in imports {
        if SKIP_IMPORTS.contains(&root.as_str()) || PYTHON_STDLIB.contains(&root.as_str()) {
            continue;
        }
        if declared.contains(&normalize_pypi_name(&root)) {
            continue;
        }
        let mapped = alias_import(&root);
        let mapped_norm = normalize_pypi_name(mapped);
        if declared.insert(mapped_norm) {
            reqs.insert(mapped.to_owned());
        }
    }
    if reqs.len() > MAX_EXTRACTED_REQS {
        return None;
    }
    Some(reqs.into_iter().collect())
}

fn record_explicit_req(
    raw: &str,
    declared: &mut BTreeSet<String>,
    reqs: &mut BTreeSet<String>,
) -> Option<()> {
    let trimmed = raw.trim();
    let pkg = simple_req_name(trimmed)?;
    declared.insert(normalize_pypi_name(pkg));
    reqs.insert(trimmed.to_owned());
    Some(())
}

fn normalize_requirements_txt(
    content: &str,
    declared_pkgs: &mut BTreeSet<String>,
) -> Option<Vec<String>> {
    let mut lines = Vec::new();
    for raw_line in content.lines() {
        let stripped = strip_python_comment(raw_line).trim();
        if stripped.is_empty() {
            continue;
        }
        if stripped.ends_with('\\') {
            return None;
        }
        if !stripped.starts_with('-')
            && !stripped.contains([':', '/', '@', ';', '\\'])
            && let Some(name) = simple_req_name(stripped)
        {
            declared_pkgs.insert(normalize_pypi_name(name));
        }
        lines.push(stripped.to_owned());
    }
    lines.sort();
    lines.dedup();
    Some(lines)
}

fn collect_pyproject_declared_pkgs(
    content: &str,
    declared_pkgs: &mut BTreeSet<String>,
) -> Option<()> {
    let data: toml::Table = content.parse().ok()?;
    let Some(project_val) = data.get("project") else {
        return Some(());
    };
    let project = project_val.as_table()?;
    let Some(deps_val) = project.get("dependencies") else {
        return Some(());
    };
    let deps = deps_val.as_array()?;
    for item in deps {
        let spec = item.as_str()?.trim();
        if spec.is_empty() {
            return None;
        }
        if !spec.starts_with('-')
            && !spec.contains([':', '/', '@', ';', '\\'])
            && let Some(name) = simple_req_name(spec)
        {
            declared_pkgs.insert(normalize_pypi_name(name));
        }
    }
    Some(())
}

fn strip_python_comment(line: &str) -> &str {
    let bytes = line.as_bytes();
    for (idx, &b) in bytes.iter().enumerate() {
        if b == b'#' && (idx == 0 || bytes[idx - 1].is_ascii_whitespace()) {
            return &line[..idx];
        }
    }
    line
}

fn valid_utf8_bounded(bytes: &[u8]) -> Option<&str> {
    if bytes.len() > MAX_PYTHON_SCAN_BYTES || bytes.contains(&0) {
        return None;
    }
    std::str::from_utf8(bytes).ok()
}

#[expect(
    clippy::case_sensitive_file_extension_comparisons,
    reason = "Match prepare_skill_python.py exact case-sensitive .py suffix check"
)]
fn has_py_extension(path: &str) -> bool {
    path.ends_with(".py")
}

fn collect_local_script_stems<'a>(paths: impl Iterator<Item = &'a str>) -> BTreeSet<String> {
    let mut stems = BTreeSet::new();
    for path in paths {
        let Some(sub) = path.strip_prefix("scripts/") else {
            continue;
        };
        let parts: Vec<&str> = sub.split('/').collect();
        if parts.len() == 1 && has_py_extension(parts[0]) {
            let stem = &parts[0][..parts[0].len() - 3];
            if !stem.is_empty() && stem != "__init__" {
                stems.insert(stem.to_owned());
            }
        } else if parts.len() >= 2 && parts[1] == "__init__.py" {
            stems.insert(parts[0].to_owned());
        }
    }
    stems
}

fn alias_import(root: &str) -> &str {
    IMPORT_TO_PYPI_ALIASES
        .iter()
        .find_map(|(import_name, pypi)| (*import_name == root).then_some(*pypi))
        .unwrap_or(root)
}

fn normalize_pypi_name(name: &str) -> String {
    let mut out = String::with_capacity(name.len());
    let mut sep = false;
    for ch in name.chars() {
        if matches!(ch, '-' | '_' | '.') {
            sep = true;
        } else {
            if sep && !out.is_empty() {
                out.push('-');
            }
            sep = false;
            out.push(ch.to_ascii_lowercase());
        }
    }
    out
}

fn simple_req_name(spec: &str) -> Option<&str> {
    let end = spec
        .find(|c: char| !(c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.')))
        .unwrap_or(spec.len());
    (end > 0).then_some(&spec[..end])
}

fn parse_pep723_blocks(source: &str) -> Option<Vec<String>> {
    let mut deps = Vec::new();
    let lines: Vec<&str> = source.lines().collect();
    let mut idx = 0;
    while idx < lines.len() {
        let trimmed = lines[idx].trim_end();
        if let Some(kind) = trimmed.strip_prefix("# /// ") {
            let kind = kind.trim();
            if kind.is_empty() || !kind.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-') {
                return None;
            }
            idx += 1;
            let mut body_lines = Vec::new();
            let mut closed = false;
            while idx < lines.len() {
                let cur = lines[idx];
                if cur.trim_end() == "# ///" {
                    closed = true;
                    idx += 1;
                    break;
                }
                if let Some(rest) = cur.strip_prefix("# ") {
                    body_lines.push(rest);
                } else if cur == "#" {
                    body_lines.push("");
                } else {
                    return None;
                }
                idx += 1;
            }
            if !closed {
                return None;
            }
            if kind == "script" {
                let table: toml::Table = body_lines.join("\n").parse().ok()?;
                if let Some(val) = table.get("dependencies") {
                    let arr = val.as_array()?;
                    for item in arr {
                        deps.push(item.as_str()?.trim().to_owned());
                    }
                }
            }
            continue;
        }
        idx += 1;
    }
    Some(deps)
}

fn has_bare_cr(source: &str) -> bool {
    let bytes = source.as_bytes();
    bytes
        .iter()
        .enumerate()
        .any(|(idx, &b)| b == b'\r' && bytes.get(idx + 1) != Some(&b'\n'))
}

fn strip_keyword_ws<'a>(stmt: &'a str, keyword: &str) -> Option<&'a str> {
    let rest = stmt.strip_prefix(keyword)?;
    let first = rest.chars().next()?;
    matches!(first, ' ' | '\t' | '\x0c').then(|| rest.trim_start_matches([' ', '\t', '\x0c']))
}

fn is_bare_micropip_import(stmt: &str) -> bool {
    let tokens: Vec<&str> = stmt
        .split([' ', '\t', '\x0c'])
        .filter(|tok| !tok.is_empty())
        .collect();
    matches!(
        tokens.as_slice(),
        ["import", "micropip"] | ["from", "micropip", "import", "install"]
    )
}

/// Extract PEP 723 dependencies, simple literal `micropip.install(...)` specs,
/// and level-0 import roots. Returns `None` on ambiguous syntax so callers fall
/// back safely to hashing exact source bytes.
fn scan_python_source(source: &str) -> Option<(Vec<String>, Vec<String>, Vec<String>)> {
    if has_bare_cr(source) {
        return None;
    }
    let pep723 = parse_pep723_blocks(source)?;
    let statements = split_python_statements(source)?;
    let mut micropip_specs = Vec::new();
    let mut imports = Vec::new();
    let mut seen_imports = BTreeSet::new();

    for stmt in statements {
        let trimmed = stmt.trim_matches([' ', '\t', '\x0c', '\r', '\n']);
        if trimmed.is_empty() {
            continue;
        }
        // Fail safe on aliased/dynamic micropip usage; allow literal `micropip.install(...)`.
        if contains_ident(trimmed, "micropip") {
            if let Some(specs) = parse_literal_micropip_install(trimmed) {
                micropip_specs.extend(specs);
                continue;
            }
            if is_bare_micropip_import(trimmed) {
                continue;
            }
            return None;
        }
        if let Some(rest) = strip_keyword_ws(trimmed, "import") {
            for part in rest.split(',') {
                let ident = part.split_whitespace().next().unwrap_or("");
                let root = ident.split('.').next().unwrap_or("");
                if !is_ascii_ident(root) {
                    return None;
                }
                if seen_imports.insert(root.to_owned()) {
                    imports.push(root.to_owned());
                }
            }
        } else if let Some(rest) = strip_keyword_ws(trimmed, "from") {
            if rest.starts_with('.') {
                continue;
            }
            let module = rest.split_whitespace().next().unwrap_or("");
            let root = module.split('.').next().unwrap_or("");
            if !is_ascii_ident(root) {
                return None;
            }
            if seen_imports.insert(root.to_owned()) {
                imports.push(root.to_owned());
            }
        }
    }
    Some((pep723, micropip_specs, imports))
}

fn split_python_statements(source: &str) -> Option<Vec<String>> {
    let bytes = source.as_bytes();
    let mut stmts = Vec::new();
    let mut cur = String::new();
    let mut i = 0;
    let mut depth: usize = 0;
    while i < bytes.len() {
        let b = bytes[i];
        if b == b'#' {
            while i < bytes.len() && bytes[i] != b'\n' {
                i += 1;
            }
            continue;
        }
        if b == b'\'' || b == b'"' {
            let (end, literal) = scan_python_string(source, i)?;
            cur.push_str(literal);
            i = end;
            continue;
        }
        if b == b'\\' {
            if bytes.get(i + 1) == Some(&b'\n') {
                cur.push(' ');
                i += 2;
                continue;
            }
            if bytes.get(i + 1..i + 3) == Some(b"\r\n") {
                cur.push(' ');
                i += 3;
                continue;
            }
            return None;
        }
        if b == b'\r' {
            if bytes.get(i + 1) != Some(&b'\n') {
                return None;
            }
            if depth == 0 {
                stmts.push(std::mem::take(&mut cur));
            }
            i += 2;
            continue;
        }
        if matches!(b, b'(' | b'[' | b'{') {
            depth += 1;
            cur.push(char::from(b));
            i += 1;
            continue;
        }
        if matches!(b, b')' | b']' | b'}') {
            depth = depth.checked_sub(1)?;
            cur.push(char::from(b));
            i += 1;
            continue;
        }
        if depth == 0 && matches!(b, b'\n' | b';' | b':') {
            stmts.push(std::mem::take(&mut cur));
            i += 1;
            continue;
        }
        let ch = source[i..].chars().next()?;
        cur.push(ch);
        i += ch.len_utf8();
    }
    if depth != 0 {
        return None;
    }
    stmts.push(cur);
    Some(stmts)
}

fn scan_python_string(source: &str, start: usize) -> Option<(usize, &str)> {
    let bytes = source.as_bytes();
    let quote = bytes[start];
    let triple = bytes.get(start..start + 3) == Some(&[quote, quote, quote]);
    let delim_len = if triple { 3 } else { 1 };
    let mut i = start + delim_len;
    while i < bytes.len() {
        if bytes[i] == b'\\' {
            let next = source[i + 1..].chars().next()?;
            i += 1 + next.len_utf8();
            continue;
        }
        if triple {
            if bytes.get(i..i + 3) == Some(&[quote, quote, quote]) {
                return Some((i + 3, &source[start..i + 3]));
            }
        } else if bytes[i] == quote {
            return Some((i + 1, &source[start..=i]));
        } else if bytes[i] == b'\n' {
            return None;
        }
        let ch = source[i..].chars().next()?;
        i += ch.len_utf8();
    }
    None
}

fn parse_literal_micropip_install(stmt: &str) -> Option<Vec<String>> {
    let body = stmt.strip_prefix("await ").unwrap_or(stmt).trim();
    let args = body
        .strip_prefix("micropip.install(")?
        .strip_suffix(')')?
        .trim();
    if args.contains("index_urls") || args.contains("**") {
        return None;
    }
    let args = args.strip_prefix("requirements=").unwrap_or(args).trim();
    if let Some(single) = parse_simple_quoted_str(args) {
        return Some(vec![single]);
    }
    let inner = args
        .strip_prefix('[')
        .and_then(|s| s.strip_suffix(']'))
        .or_else(|| args.strip_prefix('(').and_then(|s| s.strip_suffix(')')))?;
    let mut specs = Vec::new();
    for item in inner.split(',') {
        let trimmed = item.trim();
        if trimmed.is_empty() {
            continue;
        }
        specs.push(parse_simple_quoted_str(trimmed)?);
    }
    Some(specs)
}

fn parse_simple_quoted_str(raw: &str) -> Option<String> {
    let quote = raw.as_bytes().first().copied()?;
    if !matches!(quote, b'"' | b'\'') || raw.len() < 2 || raw.as_bytes().last() != Some(&quote) {
        return None;
    }
    let inner = &raw[1..raw.len() - 1];
    if inner.contains('\\') || inner.contains(char::from(quote)) {
        return None;
    }
    let trimmed = inner.trim();
    (!trimmed.is_empty() && !trimmed.contains([':', '/', '@', ';'])).then(|| trimmed.to_owned())
}

fn contains_ident(text: &str, needle: &str) -> bool {
    for (idx, _) in text.match_indices(needle) {
        let before = text[..idx].chars().next_back();
        let after = text[idx + needle.len()..].chars().next();
        let is_word = |c: char| c.is_ascii_alphanumeric() || c == '_';
        if !before.is_some_and(is_word) && !after.is_some_and(is_word) {
            return true;
        }
    }
    false
}

fn is_ascii_ident(token: &str) -> bool {
    let mut chars = token.chars();
    let Some(first) = chars.next() else {
        return false;
    };
    (first.is_ascii_alphabetic() || first == '_')
        && chars.all(|c| c.is_ascii_alphanumeric() || c == '_')
}

fn raw_spec_digest(tag: &[u8], bytes: &[u8]) -> [u8; 32] {
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(b"elitea.sandbox.dep-spec-python-raw.v1\0");
    update_lp(&mut ctx, tag);
    update_lp(&mut ctx, bytes);
    finish_digest(ctx)
}

fn raw_skill_digest(files: &[&crate::agents::skills_runtime::HydratedSkillFile]) -> [u8; 32] {
    let mut ctx = digest::Context::new(&digest::SHA256);
    ctx.update(b"elitea.sandbox.dep-spec-skill-raw.v1\0");
    update_lp(&mut ctx, b"raw_skill");
    update_lp(&mut ctx, &(files.len() as u64).to_be_bytes());
    for file in files {
        update_lp(&mut ctx, file.path.as_bytes());
        update_lp(&mut ctx, &file.bytes);
    }
    finish_digest(ctx)
}

fn language_label(language: Language) -> &'static str {
    match language {
        Language::Python => "python",
        Language::JavaScript => "javascript",
        Language::TypeScript => "typescript",
        Language::Rust => "rust",
    }
}

fn format_platform(platform: Option<&NativePlatform>) -> String {
    match platform {
        Some(p) => format!("{}/{}/{}", p.os, p.arch, p.abi),
        None => String::new(),
    }
}

fn update_package_policy(ctx: &mut digest::Context, policy: &CodePackagePolicy) {
    let mode = if policy.mirrors().is_some() {
        "mirror"
    } else if policy.canonical_entries().is_some() {
        "allowlist"
    } else {
        "open"
    };
    update_lp(ctx, mode.as_bytes());
    match policy.mirrors() {
        Some(r) => {
            update_lp(ctx, b"1");
            for (name, val) in [
                ("npm", r.npm.as_deref()),
                ("jsr", r.jsr.as_deref()),
                ("crates", r.crates.as_deref()),
                ("pyodide", r.pyodide.as_deref()),
                ("pypi", r.pypi.as_deref()),
            ] {
                update_lp(ctx, name.as_bytes());
                update_lp(ctx, val.unwrap_or("").as_bytes());
            }
        }
        None => update_lp(ctx, b"0"),
    }
    match policy.canonical_entries() {
        Some(entries) => {
            update_lp(ctx, b"1");
            update_lp(ctx, &(entries.len() as u64).to_be_bytes());
            for entry in entries {
                update_lp(ctx, entry.as_bytes());
            }
        }
        None => update_lp(ctx, b"0"),
    }
}

fn update_author_lock(ctx: &mut digest::Context, lock: Option<&BTreeMap<String, String>>) {
    match lock {
        Some(map) => {
            update_lp(ctx, &(map.len() as u64).to_be_bytes());
            for (name, value) in map {
                update_lp(ctx, name.as_bytes());
                update_lp(ctx, value.as_bytes());
            }
        }
        None => update_lp(ctx, &0_u64.to_be_bytes()),
    }
}

fn update_lp(ctx: &mut digest::Context, bytes: &[u8]) {
    ctx.update(&(bytes.len() as u64).to_be_bytes());
    ctx.update(bytes);
}

fn finish_digest(ctx: digest::Context) -> [u8; 32] {
    let mut out = [0_u8; 32];
    out.copy_from_slice(ctx.finish().as_ref());
    out
}

const MAX_JS_SCAN_BYTES: usize = 256 * 1024;
const MAX_JS_TEMPLATE_DEPTH: usize = 32;
const MAX_JS_DELIM_DEPTH: usize = 256;
const MAX_JS_MANIFEST_BYTES: usize = 64 * 1024;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum JsToken<'a> {
    Ident(&'a str),
    String { raw: &'a str, had_escape: bool },
    LParen,
    RParen,
    LBrace,
    RBrace,
    Colon,
    Semi,
    Dot,
    OptionalChain,
    Eq,
    Star,
    Plus,
    Other,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum PrevSig {
    RegexAllowed,
    RegexAfterCloseParen,
    DivisionAllowed,
    Ambiguous,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum BraceKind {
    Normal,
    TemplateExpr,
}

struct JsLexer<'a> {
    source: &'a str,
    bytes: &'a [u8],
    pos: usize,
    prev_sig: PrevSig,
    prev_is_cond_kw: bool,
    prev_member: bool,
    paren_stack: Vec<bool>,
    brace_stack: Vec<BraceKind>,
    template_depth: usize,
    peeked: Option<JsToken<'a>>,
}

fn is_ecmascript_whitespace(ch: char) -> bool {
    // Exact ECMA-262 WhiteSpace + LineTerminator set (all Unicode Zs +
    // \t, \x0b VT, \x0c FF, \n, \r, U+FEFF BOM, U+2028 LS, U+2029 PS).
    matches!(
        ch,
        '\t' | '\x0B' | '\x0C' | ' ' | '\n' | '\r' | '\u{00A0}' | '\u{1680}' | '\u{2000}'
            ..='\u{200A}'
                | '\u{2028}'
                | '\u{2029}'
                | '\u{202F}'
                | '\u{205F}'
                | '\u{3000}'
                | '\u{FEFF}'
    )
}

fn is_js_line_term_at(bytes: &[u8], pos: usize) -> usize {
    match bytes.get(pos) {
        Some(b'\n' | b'\r') => 1,
        Some(0xE2) if bytes.get(pos + 1..pos + 3) == Some(&[0x80, 0xA8]) => 3,
        Some(0xE2) if bytes.get(pos + 1..pos + 3) == Some(&[0x80, 0xA9]) => 3,
        _ => 0,
    }
}

fn has_forbidden_comment_directive(comment: &str) -> bool {
    if comment.contains("deno-lint-ignore")
        || comment.contains("@deno-types")
        || comment.contains("@jsxImportSource")
    {
        return true;
    }
    let bytes = comment.as_bytes();
    let needle = "<reference";
    let mut offset = 0;
    while let Some(rel) = comment[offset..].find(needle) {
        let after = offset + rel + needle.len();
        let boundary = bytes
            .get(after)
            .is_none_or(|b| !(b.is_ascii_alphanumeric() || *b == b'_'));
        if boundary {
            return true;
        }
        offset = after;
    }
    false
}

fn is_js_ident_char(ch: char, start: bool) -> bool {
    if ch.is_ascii() {
        (if start {
            ch.is_ascii_alphabetic()
        } else {
            ch.is_ascii_alphanumeric()
        }) || matches!(ch, '_' | '$')
    } else {
        !is_ecmascript_whitespace(ch)
            && !ch.is_whitespace()
            && !ch.is_control()
            && !matches!(
                ch,
                '\u{180E}' | '\u{200B}'..='\u{200F}' | '\u{202A}'..='\u{202E}' | '\u{2060}'..='\u{206F}'
            )
    }
}

fn is_regex_prefix_keyword(ident: &str) -> bool {
    matches!(
        ident,
        "return"
            | "throw"
            | "case"
            | "delete"
            | "void"
            | "typeof"
            | "yield"
            | "await"
            | "in"
            | "instanceof"
            | "new"
            | "else"
            | "do"
            | "export"
            | "default"
    )
}

impl<'a> JsLexer<'a> {
    fn new(source: &'a str) -> Self {
        Self {
            source,
            bytes: source.as_bytes(),
            pos: 0,
            prev_sig: PrevSig::RegexAllowed,
            prev_is_cond_kw: false,
            prev_member: false,
            paren_stack: Vec::new(),
            brace_stack: Vec::new(),
            template_depth: 0,
            peeked: None,
        }
    }

    fn peek(&mut self) -> Result<Option<JsToken<'a>>, super::request::InvalidRequest> {
        if self.peeked.is_none() {
            self.peeked = self.scan_next()?;
        }
        Ok(self.peeked)
    }

    fn next_token(&mut self) -> Result<Option<JsToken<'a>>, super::request::InvalidRequest> {
        if let Some(tok) = self.peeked.take() {
            return Ok(Some(tok));
        }
        self.scan_next()
    }

    fn skip_ws_and_comments(&mut self) -> Result<(), super::request::InvalidRequest> {
        loop {
            while let Some(ch) = self.source[self.pos..].chars().next() {
                if is_ecmascript_whitespace(ch) {
                    self.pos += ch.len_utf8();
                } else {
                    break;
                }
            }
            if self.bytes.get(self.pos..self.pos + 2) == Some(b"//") {
                self.pos += 2;
                let start = self.pos;
                while self.pos < self.bytes.len() && is_js_line_term_at(self.bytes, self.pos) == 0 {
                    self.pos += 1;
                }
                if has_forbidden_comment_directive(&self.source[start..self.pos]) {
                    return Err(super::request::InvalidRequest);
                }
                continue;
            }
            if self.bytes.get(self.pos..self.pos + 2) == Some(b"/*") {
                self.pos += 2;
                let start = self.pos;
                let Some(rel) = self.source[start..].find("*/") else {
                    return Err(super::request::InvalidRequest);
                };
                let end = start + rel;
                if has_forbidden_comment_directive(&self.source[start..end]) {
                    return Err(super::request::InvalidRequest);
                }
                self.pos = end + 2;
                continue;
            }
            return Ok(());
        }
    }

    fn scan_string(&mut self, quote: u8) -> Result<JsToken<'a>, super::request::InvalidRequest> {
        self.pos += 1;
        let start = self.pos;
        let mut had_escape = false;
        while let Some(&b) = self.bytes.get(self.pos) {
            if b == b'\\' {
                had_escape = true;
                self.pos += 1;
                let Some(&esc) = self.bytes.get(self.pos) else {
                    return Err(super::request::InvalidRequest);
                };
                if esc == b'\r' && self.bytes.get(self.pos + 1) == Some(&b'\n') {
                    self.pos += 2;
                } else {
                    self.pos += 1;
                }
            } else if b == b'\n' || b == b'\r' {
                return Err(super::request::InvalidRequest);
            } else if b == quote {
                let raw = &self.source[start..self.pos];
                self.pos += 1;
                self.prev_sig = PrevSig::DivisionAllowed;
                self.prev_is_cond_kw = false;
                self.prev_member = false;
                return Ok(JsToken::String { raw, had_escape });
            } else {
                self.pos += 1;
            }
        }
        Err(super::request::InvalidRequest)
    }

    fn scan_template_segment(&mut self) -> Result<JsToken<'a>, super::request::InvalidRequest> {
        while let Some(&b) = self.bytes.get(self.pos) {
            if b == b'\\' {
                self.pos += 1;
                let Some(&esc) = self.bytes.get(self.pos) else {
                    return Err(super::request::InvalidRequest);
                };
                if esc == b'\r' && self.bytes.get(self.pos + 1) == Some(&b'\n') {
                    self.pos += 2;
                } else {
                    self.pos += 1;
                }
            } else if b == b'`' {
                self.pos += 1;
                self.prev_sig = PrevSig::DivisionAllowed;
                self.prev_is_cond_kw = false;
                self.prev_member = false;
                return Ok(JsToken::Other);
            } else if b == b'$' && self.bytes.get(self.pos + 1) == Some(&b'{') {
                if self.template_depth >= MAX_JS_TEMPLATE_DEPTH
                    || self.brace_stack.len() >= MAX_JS_DELIM_DEPTH
                {
                    return Err(super::request::InvalidRequest);
                }
                self.pos += 2;
                self.template_depth += 1;
                self.brace_stack.push(BraceKind::TemplateExpr);
                self.prev_sig = PrevSig::RegexAllowed;
                self.prev_is_cond_kw = false;
                self.prev_member = false;
                return Ok(JsToken::Other);
            } else {
                self.pos += 1;
            }
        }
        Err(super::request::InvalidRequest)
    }

    fn scan_regex(&mut self) -> Result<JsToken<'a>, super::request::InvalidRequest> {
        self.pos += 1;
        let mut in_class = false;
        while self.pos < self.bytes.len() {
            if is_js_line_term_at(self.bytes, self.pos) != 0 {
                return Err(super::request::InvalidRequest);
            }
            let b = self.bytes[self.pos];
            if b == b'\\' {
                self.pos += 1;
                if self.pos >= self.bytes.len() || is_js_line_term_at(self.bytes, self.pos) != 0 {
                    return Err(super::request::InvalidRequest);
                }
                self.pos += 1;
            } else if b == b'[' {
                in_class = true;
                self.pos += 1;
            } else if b == b']' {
                in_class = false;
                self.pos += 1;
            } else if b == b'/' && !in_class {
                self.pos += 1;
                while self
                    .bytes
                    .get(self.pos)
                    .is_some_and(u8::is_ascii_alphanumeric)
                {
                    self.pos += 1;
                }
                self.prev_sig = PrevSig::DivisionAllowed;
                self.prev_is_cond_kw = false;
                self.prev_member = false;
                return Ok(JsToken::Other);
            } else {
                self.pos += 1;
            }
        }
        Err(super::request::InvalidRequest)
    }

    fn scan_next(&mut self) -> Result<Option<JsToken<'a>>, super::request::InvalidRequest> {
        self.skip_ws_and_comments()?;
        let Some(&b) = self.bytes.get(self.pos) else {
            return if self.brace_stack.is_empty() && self.paren_stack.is_empty() {
                Ok(None)
            } else {
                Err(super::request::InvalidRequest)
            };
        };
        if b == b'\\' {
            // Reject Unicode-escaped identifiers (e.g. `i\u006dport`) fail-closed.
            return Err(super::request::InvalidRequest);
        }
        if b == b'"' || b == b'\'' {
            return self.scan_string(b).map(Some);
        }
        if b == b'`' {
            self.pos += 1;
            return self.scan_template_segment().map(Some);
        }
        if b == b'/' {
            return match self.prev_sig {
                PrevSig::RegexAllowed | PrevSig::RegexAfterCloseParen => {
                    self.scan_regex().map(Some)
                }
                PrevSig::DivisionAllowed => {
                    self.pos += if self.bytes.get(self.pos + 1) == Some(&b'=') {
                        2
                    } else {
                        1
                    };
                    self.prev_sig = PrevSig::RegexAllowed;
                    self.prev_is_cond_kw = false;
                    self.prev_member = false;
                    Ok(Some(JsToken::Other))
                }
                PrevSig::Ambiguous => Err(super::request::InvalidRequest),
            };
        }
        let Some(first_ch) = self.source[self.pos..].chars().next() else {
            return Err(super::request::InvalidRequest);
        };
        if first_ch.is_control() || (!first_ch.is_ascii() && first_ch.is_whitespace()) {
            return Err(super::request::InvalidRequest);
        }
        if is_js_ident_char(first_ch, true) {
            let start = self.pos;
            self.pos += first_ch.len_utf8();
            while let Some(ch) = self.source[self.pos..].chars().next() {
                if !is_js_ident_char(ch, false) {
                    break;
                }
                self.pos += ch.len_utf8();
            }
            let ident = &self.source[start..self.pos];
            let is_member = self.prev_member;
            self.prev_sig = if !is_member && is_regex_prefix_keyword(ident) {
                PrevSig::RegexAllowed
            } else {
                PrevSig::DivisionAllowed
            };
            self.prev_is_cond_kw = !is_member && matches!(ident, "if" | "while" | "for" | "with");
            self.prev_member = false;
            return Ok(Some(JsToken::Ident(ident)));
        }
        if b.is_ascii_digit() {
            self.pos += 1;
            while self
                .bytes
                .get(self.pos)
                .is_some_and(|ch| ch.is_ascii_alphanumeric() || matches!(ch, b'_' | b'.'))
            {
                self.pos += 1;
            }
            self.prev_sig = PrevSig::DivisionAllowed;
            self.prev_is_cond_kw = false;
            self.prev_member = false;
            return Ok(Some(JsToken::Other));
        }
        if !first_ch.is_ascii() {
            return Err(super::request::InvalidRequest);
        }
        self.scan_punct(b).map(Some)
    }

    fn emit(&mut self, len: usize, sig: PrevSig, tok: JsToken<'a>) -> JsToken<'a> {
        self.pos += len;
        self.prev_sig = sig;
        self.prev_is_cond_kw = false;
        self.prev_member = matches!(tok, JsToken::Dot | JsToken::OptionalChain);
        tok
    }

    fn scan_punct(&mut self, b: u8) -> Result<JsToken<'a>, super::request::InvalidRequest> {
        let next = self.bytes.get(self.pos + 1).copied();
        let next2 = self.bytes.get(self.pos + 2).copied();
        match b {
            b'(' => {
                if self.paren_stack.len() >= MAX_JS_DELIM_DEPTH {
                    return Err(super::request::InvalidRequest);
                }
                self.paren_stack.push(self.prev_is_cond_kw);
                Ok(self.emit(1, PrevSig::RegexAllowed, JsToken::LParen))
            }
            b')' => {
                let cond = self
                    .paren_stack
                    .pop()
                    .ok_or(super::request::InvalidRequest)?;
                let sig = if cond {
                    PrevSig::RegexAfterCloseParen
                } else {
                    PrevSig::DivisionAllowed
                };
                Ok(self.emit(1, sig, JsToken::RParen))
            }
            b'{' => {
                if self.brace_stack.len() >= MAX_JS_DELIM_DEPTH {
                    return Err(super::request::InvalidRequest);
                }
                self.brace_stack.push(BraceKind::Normal);
                Ok(self.emit(1, PrevSig::RegexAllowed, JsToken::LBrace))
            }
            b'}' => {
                let kind = self
                    .brace_stack
                    .pop()
                    .ok_or(super::request::InvalidRequest)?;
                self.pos += 1;
                if kind == BraceKind::TemplateExpr {
                    self.template_depth = self.template_depth.saturating_sub(1);
                    return self.scan_template_segment();
                }
                Ok(self.emit(0, PrevSig::Ambiguous, JsToken::RBrace))
            }
            b']' => Ok(self.emit(1, PrevSig::DivisionAllowed, JsToken::Other)),
            b':' => Ok(self.emit(1, PrevSig::RegexAllowed, JsToken::Colon)),
            b';' => Ok(self.emit(1, PrevSig::RegexAllowed, JsToken::Semi)),
            b'?' if next == Some(b'.') && !next2.is_some_and(|c| c.is_ascii_digit()) => {
                Ok(self.emit(2, PrevSig::RegexAllowed, JsToken::OptionalChain))
            }
            b'.' => Ok(self.emit(1, PrevSig::RegexAllowed, JsToken::Dot)),
            b'=' => {
                let len = match (next, next2) {
                    (Some(b'='), Some(b'=')) => 3,
                    (Some(b'=' | b'>'), _) => 2,
                    _ => 1,
                };
                let tok = if matches!(next, Some(b'=' | b'>')) {
                    JsToken::Other
                } else {
                    JsToken::Eq
                };
                Ok(self.emit(len, PrevSig::RegexAllowed, tok))
            }
            b'+' if next == Some(b'+') => Ok(self.emit(2, PrevSig::Ambiguous, JsToken::Other)),
            b'-' if next == Some(b'-') => Ok(self.emit(2, PrevSig::Ambiguous, JsToken::Other)),
            b'+' if next == Some(b'=') => Ok(self.emit(2, PrevSig::RegexAllowed, JsToken::Other)),
            b'+' => Ok(self.emit(1, PrevSig::RegexAllowed, JsToken::Plus)),
            b'*' => {
                let len = match (next, next2) {
                    (Some(b'*'), Some(b'=')) => 3,
                    (Some(b'*' | b'='), _) => 2,
                    _ => 1,
                };
                let tok = if matches!(next, Some(b'*' | b'=')) {
                    JsToken::Other
                } else {
                    JsToken::Star
                };
                Ok(self.emit(len, PrevSig::RegexAllowed, tok))
            }
            b'#' => {
                // ES2022 private identifiers (`#return`, `#if`, `#delete`) are never keywords.
                let tok = self.emit(1, PrevSig::RegexAllowed, JsToken::Other);
                self.prev_member = true;
                Ok(tok)
            }
            _ => Ok(self.emit(1, PrevSig::RegexAllowed, JsToken::Other)),
        }
    }
}

fn is_node_builtin(spec: &str) -> bool {
    spec.strip_prefix("node:").is_some_and(|rest| {
        rest.bytes().next().is_some_and(|b| b.is_ascii_lowercase())
            && rest
                .bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b"_/-".contains(&b))
    })
}

/// Why the scan refuses the code (#4666). `Import` and `Package` carry one line
/// for the author of the node: it names the import or the package, bounded,
/// and nothing else from the code.
#[derive(Clone, Debug, Eq, PartialEq)]
pub(crate) enum JsImportRefusal {
    /// A form of import the runtime does not support.
    Import(String),
    /// A package the installer cannot take as it is written.
    Package(String),
    /// The scan cannot read the code, so there is no import to name.
    Unreadable,
}

impl JsImportRefusal {
    pub(crate) fn line(&self) -> Option<&str> {
        match self {
            Self::Import(line) | Self::Package(line) => Some(line),
            Self::Unreadable => None,
        }
    }

    fn import(line: &str) -> Self {
        Self::Import(line.to_owned())
    }
}

impl From<super::request::InvalidRequest> for JsImportRefusal {
    fn from(_: super::request::InvalidRequest) -> Self {
        Self::Unreadable
    }
}

/// The most characters of an import name a refusal shows.
const MAX_SHOWN_SPECIFIER_CHARS: usize = 100;

/// An import name as a refusal shows it: printable ASCII with no backtick, cut
/// at [`MAX_SHOWN_SPECIFIER_CHARS`].
fn shown_specifier(spec: &str) -> String {
    let mut shown: String = spec
        .chars()
        .take(MAX_SHOWN_SPECIFIER_CHARS)
        .map(|c| {
            if c == ' ' || (c.is_ascii_graphic() && c != '`') {
                c
            } else {
                '?'
            }
        })
        .collect();
    if spec.chars().nth(MAX_SHOWN_SPECIFIER_CHARS).is_some() {
        shown.push_str("...");
    }
    shown
}

/// The refusal of a specifier that is neither a Node.js module nor a valid
/// package reference. Of an address only the scheme is shown: the rest can
/// hold a credential or, for `data:`, a whole program.
fn refused_specifier(spec: &str) -> JsImportRefusal {
    let shown = shown_specifier(spec);
    let scheme = spec
        .split_once(':')
        .map(|(scheme, _)| scheme)
        .filter(|scheme| !scheme.is_empty() && scheme.bytes().all(|b| b.is_ascii_alphanumeric()));
    match scheme {
        Some("npm" | "jsr") => JsImportRefusal::Package(format!(
            "`{shown}` is not a valid package reference; write `npm:name@version` or `jsr:@scope/name@version`"
        )),
        Some("node") => JsImportRefusal::Import(format!(
            "`{shown}` is not the name of a Node.js module; write for example `node:fs`"
        )),
        Some(scheme) => JsImportRefusal::Import(format!(
            "an import from a `{}:` address is not supported; use a package, for example `npm:name@version`",
            shown_specifier(scheme)
        )),
        None if spec.is_empty() || spec.starts_with(['.', '/', '#']) => {
            JsImportRefusal::Import(format!(
                "the file import `{shown}` is not supported; put the code in the node or use a package, for example `npm:name@version`"
            ))
        }
        None => JsImportRefusal::Package(format!(
            "`{shown}` does not say where it comes from; write `npm:name@version` for a package or `node:name` for a Node.js module"
        )),
    }
}

/// The package of a valid reference and its version text. No version means
/// `latest`, as in `prepare_node_job.mjs::buildPackageJson`.
fn package_and_version(reference: &str) -> (&str, &str) {
    let after_source = reference.find(':').map_or(0, |at| at + 1);
    let name_start = if reference[after_source..].starts_with('@') {
        reference[after_source..]
            .find('/')
            .map_or(reference.len(), |at| after_source + at + 1)
    } else {
        after_source
    };
    let head_end = reference[name_start..]
        .find('/')
        .map_or(reference.len(), |at| name_start + at);
    match reference[name_start..head_end].find('@') {
        Some(at) => (
            &reference[..name_start + at],
            &reference[name_start + at + 1..head_end],
        ),
        None => (&reference[..head_end], "latest"),
    }
}

/// The installer takes one version of a package. Refuse two here, where the
/// package can be named.
fn refuse_two_versions(reqs: &BTreeSet<String>) -> Result<(), JsImportRefusal> {
    let mut versions = std::collections::BTreeMap::new();
    for reference in reqs {
        let (package, version) = package_and_version(reference);
        if versions
            .insert(package, version)
            .is_some_and(|earlier| earlier != version)
        {
            return Err(JsImportRefusal::Package(format!(
                "`{}` is imported with different versions; write the same version in each import",
                shown_specifier(package)
            )));
        }
    }
    Ok(())
}

fn record_js_specifier(spec: &str, reqs: &mut BTreeSet<String>) -> Result<(), JsImportRefusal> {
    if is_node_builtin(spec) {
        return Ok(());
    }
    if !super::request::is_valid_node_package_reference(spec) {
        return Err(refused_specifier(spec));
    }
    reqs.insert(spec.to_owned());
    if reqs.len() > MAX_EXTRACTED_REQS {
        return Err(JsImportRefusal::Package(format!(
            "the code imports more than {MAX_EXTRACTED_REQS} packages"
        )));
    }
    Ok(())
}

fn consume_checked_specifier(
    lexer: &mut JsLexer<'_>,
    reqs: &mut BTreeSet<String>,
) -> Result<(), JsImportRefusal> {
    match lexer.next_token()? {
        Some(JsToken::String {
            raw,
            had_escape: false,
        }) => {
            record_js_specifier(raw, reqs)?;
            if matches!(lexer.peek()?, Some(JsToken::Plus)) {
                return Err(JsImportRefusal::import(NOT_ONE_LITERAL));
            }
            Ok(())
        }
        _ => Err(JsImportRefusal::import(NOT_ONE_LITERAL)),
    }
}

const NOT_ONE_LITERAL: &str = "the name in an `import` or `export ... from` must be one plain text, for example `import name from \"npm:name@version\"`";
const COMPUTED_IMPORT: &str = "`import(...)` with a computed name is not supported; write one plain text, for example `import(\"npm:name@version\")`";
const REQUIRE_CALL: &str =
    "`require(...)` is not supported; write `import name from \"npm:name@version\"`";
const IMPORT_ASSIGNMENT: &str =
    "`import name = ...` is not supported; write `import name from \"npm:name@version\"`";
const OTHER_IMPORT: &str = "this form of `import` is not supported; write `import name from \"npm:name@version\"` or `import(\"npm:name@version\")`";

fn consume_import_stmt(
    lexer: &mut JsLexer<'_>,
    reqs: &mut BTreeSet<String>,
) -> Result<(), JsImportRefusal> {
    match lexer.peek()? {
        Some(JsToken::Colon) => Ok(()),
        // A dynamic import of one literal specifier is read like a static
        // one; any other argument cannot be proven and is refused.
        Some(JsToken::LParen) => {
            let _ = lexer.next_token()?;
            match lexer.next_token()? {
                Some(JsToken::String {
                    raw,
                    had_escape: false,
                }) => {
                    record_js_specifier(raw, reqs)?;
                    if matches!(lexer.next_token()?, Some(JsToken::RParen)) {
                        Ok(())
                    } else {
                        Err(JsImportRefusal::import(COMPUTED_IMPORT))
                    }
                }
                _ => Err(JsImportRefusal::import(COMPUTED_IMPORT)),
            }
        }
        Some(JsToken::OptionalChain) => Err(JsImportRefusal::import(OTHER_IMPORT)),
        None => Err(JsImportRefusal::Unreadable),
        Some(JsToken::Dot) => {
            let _ = lexer.next_token()?;
            if matches!(lexer.next_token()?, Some(JsToken::Ident("meta"))) {
                Ok(())
            } else {
                Err(JsImportRefusal::import(OTHER_IMPORT))
            }
        }
        Some(JsToken::String { .. }) => consume_checked_specifier(lexer, reqs),
        Some(_) => {
            let mut brace_depth = 0_usize;
            let mut saw_binding = false;
            loop {
                match lexer.next_token()? {
                    Some(JsToken::Eq) => {
                        return Err(JsImportRefusal::import(IMPORT_ASSIGNMENT));
                    }
                    None | Some(JsToken::Semi) => return Err(JsImportRefusal::Unreadable),
                    Some(JsToken::LBrace) => {
                        if brace_depth > 0 {
                            return Err(JsImportRefusal::Unreadable);
                        }
                        brace_depth = 1;
                        saw_binding = true;
                    }
                    Some(JsToken::RBrace) => {
                        if brace_depth == 0 {
                            return Err(JsImportRefusal::Unreadable);
                        }
                        brace_depth = 0;
                    }
                    Some(JsToken::Ident("from")) if brace_depth == 0 => {
                        if !saw_binding {
                            return Err(JsImportRefusal::Unreadable);
                        }
                        return consume_checked_specifier(lexer, reqs);
                    }
                    Some(JsToken::String { .. }) if brace_depth == 0 => {
                        return Err(JsImportRefusal::Unreadable);
                    }
                    Some(_) => saw_binding = true,
                }
            }
        }
    }
}

fn consume_export_stmt(
    lexer: &mut JsLexer<'_>,
    reqs: &mut BTreeSet<String>,
) -> Result<(), JsImportRefusal> {
    if matches!(lexer.peek()?, Some(JsToken::Colon)) {
        return Ok(());
    }
    if matches!(lexer.peek()?, Some(JsToken::Ident("type"))) {
        let _ = lexer.next_token()?;
    }
    match lexer.peek()? {
        Some(JsToken::Star) => {
            let _ = lexer.next_token()?;
            if matches!(lexer.peek()?, Some(JsToken::Ident("as"))) {
                let _ = lexer.next_token()?;
                match lexer.next_token()? {
                    Some(JsToken::Ident(_) | JsToken::String { .. }) => {}
                    _ => return Err(JsImportRefusal::Unreadable),
                }
            }
            if !matches!(lexer.next_token()?, Some(JsToken::Ident("from"))) {
                return Err(JsImportRefusal::Unreadable);
            }
            consume_checked_specifier(lexer, reqs)
        }
        Some(JsToken::LBrace) => {
            let _ = lexer.next_token()?;
            loop {
                match lexer.next_token()? {
                    Some(JsToken::RBrace) => break,
                    None | Some(JsToken::LBrace) => return Err(JsImportRefusal::Unreadable),
                    Some(_) => {}
                }
            }
            if matches!(lexer.peek()?, Some(JsToken::Ident("from"))) {
                let _ = lexer.next_token()?;
                consume_checked_specifier(lexer, reqs)?;
            }
            Ok(())
        }
        _ => Ok(()),
    }
}

/// Strict, comment- and string-aware static JS/TS dependency extractor for
/// Wave 7D Node.js 26. A dynamic `import("...")` of one literal specifier is
/// read like a static import. Fails closed on comments carrying Deno/TS
/// directives, `import(` of anything but one literal, bare `require(`, `import x = ...`, escaped identifiers
/// or specifiers, remote/relative/bare specifiers, ambiguous `/` after `}` or
/// `++`/`--`, unterminated literals, excessive nesting, or >128 requirements.
///
/// # Errors
/// Returns `JsImportRefusal` whenever source scanning cannot prove a closed,
/// valid canonical manifest of `npm:`/`jsr:` package references.
pub(crate) fn extract_js_dependency_manifest(
    source: &str,
) -> Result<String, JsImportRefusal> {
    if source.trim().is_empty() || source.len() > MAX_JS_SCAN_BYTES || source.contains('\0') {
        return Err(JsImportRefusal::Unreadable);
    }
    let mut lexer = JsLexer::new(source);
    let mut reqs = BTreeSet::new();
    let mut prev_member = false;
    while let Some(tok) = lexer.next_token()? {
        match tok {
            JsToken::Ident("import") if !prev_member => {
                consume_import_stmt(&mut lexer, &mut reqs)?;
            }
            JsToken::Ident("export") if !prev_member => {
                consume_export_stmt(&mut lexer, &mut reqs)?;
            }
            JsToken::Ident("require") if !prev_member => {
                if matches!(
                    lexer.peek()?,
                    Some(JsToken::LParen | JsToken::OptionalChain)
                ) {
                    return Err(JsImportRefusal::import(REQUIRE_CALL));
                }
            }
            _ => {}
        }
        prev_member = matches!(tok, JsToken::Dot | JsToken::OptionalChain);
    }
    refuse_two_versions(&reqs)?;
    let list: Vec<String> = reqs.into_iter().collect();
    let manifest = serde_json::to_string(&list).map_err(|_| JsImportRefusal::Unreadable)?;
    if manifest.len() > MAX_JS_MANIFEST_BYTES {
        return Err(JsImportRefusal::Unreadable);
    }
    Ok(manifest)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::agents::skills_runtime::HydratedSkillFile;
    use crate::protocol::elitea::runtime::v1::{WorkerCodePackagesModeV1, WorkerCodePackagesV1};
    use crate::sandbox::dependency_bundle::{BundleContent, DependencyBundleFile, hex};

    fn arm64() -> NativePlatform {
        NativePlatform {
            os: "linux".into(),
            arch: "arm64".into(),
            abi: "gnu".into(),
        }
    }

    fn amd64() -> NativePlatform {
        NativePlatform {
            os: "linux".into(),
            arch: "amd64".into(),
            abi: "gnu".into(),
        }
    }

    fn base_input<'a>(
        spec: &'a [u8; 32],
        packages: &'a CodePackagePolicy,
    ) -> DependencyCacheKeyInput<'a> {
        DependencyCacheKeyInput {
            language: Language::Python,
            bundle_runtime_kind: SKILL_WHEELS_RUNTIME_KIND,
            platform: None,
            preparer_image_digest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
            preparer_policy_revision: "python-native-preparation-v1",
            execution_image_digest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
            execution_policy_revision: "python-native-v1",
            dependency_spec: spec,
            packages,
            author_lock: None,
        }
    }

    #[test]
    fn python_code_spec_hits_across_body_comments_and_ignores_strings() {
        let s1 = "import yaml\n# first comment\ndef run(x):\n    return yaml.safe_load(x)\n";
        let s2 = "import json\nimport yaml\n# second comment\ns = \"import numpy\"\ndef run(x):\n    return 42\n";
        let s3 = "import yaml\nimport numpy\ndef run(x): return 42\n";
        let k1 = canonical_python_dependency_spec(
            SKILL_WHEELS_RUNTIME_KIND,
            "python-native-preparation-v1",
            s1,
            Some(&arm64()),
            None,
        );
        let k2 = canonical_python_dependency_spec(
            SKILL_WHEELS_RUNTIME_KIND,
            "python-native-preparation-v1",
            s2,
            Some(&arm64()),
            None,
        );
        let k3 = canonical_python_dependency_spec(
            SKILL_WHEELS_RUNTIME_KIND,
            "python-native-preparation-v1",
            s3,
            Some(&arm64()),
            None,
        );
        assert_eq!(k1, k2);
        assert_ne!(k1, k3);

        // Dynamic micropip call falls back safely to exact source hash.
        let d1 = canonical_python_dependency_spec(
            PYODIDE_RUNTIME_KIND,
            "python-preparation-v1",
            "import micropip\nawait micropip.install(pkg_a)\n",
            None,
            None,
        );
        let d2 = canonical_python_dependency_spec(
            PYODIDE_RUNTIME_KIND,
            "python-preparation-v1",
            "import micropip\nawait micropip.install(pkg_b)\n",
            None,
            None,
        );
        assert_ne!(d1, d2);
    }

    #[test]
    fn skill_python_spec_matches_manifest_and_ast_precedence() {
        let file = |path: &str, content: &str| HydratedSkillFile {
            path: path.into(),
            sha256: "a".repeat(64),
            bytes: content.as_bytes().to_vec(),
        };
        let m1 = vec![
            file(
                "requirements.txt",
                "PyYAML>=6.0  # parser\n\nrequests>=2.31\n",
            ),
            file("scripts/run.py", "import yaml\nprint('one')\n"),
        ];
        let m2 = vec![
            file("requirements.txt", "requests>=2.31\nPyYAML>=6.0\n"),
            file("scripts/run.py", "import json\nprint('two')\n"),
        ];
        let m_extra_import = vec![
            file("requirements.txt", "requests>=2.31\nPyYAML>=6.0\n"),
            file("scripts/run.py", "import yaml\nimport scipy\n"),
        ];
        let manifest_key_one = canonical_skill_python_dependency_spec(
            "scripts/run.py",
            &m1,
            "python-native-preparation-v1",
            Some(&arm64()),
            None,
        );
        let manifest_key_two = canonical_skill_python_dependency_spec(
            "scripts/run.py",
            &m2,
            "python-native-preparation-v1",
            Some(&arm64()),
            None,
        );
        let manifest_key_extra = canonical_skill_python_dependency_spec(
            "scripts/run.py",
            &m_extra_import,
            "python-native-preparation-v1",
            Some(&arm64()),
            None,
        );
        assert_eq!(manifest_key_one, manifest_key_two);
        assert_ne!(manifest_key_one, manifest_key_extra);

        let a1 = vec![file("scripts/run.py", "import yaml\nprint(1)\n")];
        let a2 = vec![file("scripts/run.py", "import yaml\nprint(2)\n")];
        let a_with_helper = vec![
            file("scripts/run.py", "import yaml\nprint(1)\n"),
            file("scripts/helper.py", "def help(): return 1\n"),
        ];
        let ast_key_one = canonical_skill_python_dependency_spec(
            "scripts/run.py",
            &a1,
            "python-native-preparation-v1",
            Some(&arm64()),
            None,
        );
        let ast_key_two = canonical_skill_python_dependency_spec(
            "scripts/run.py",
            &a2,
            "python-native-preparation-v1",
            Some(&arm64()),
            None,
        );
        let ast_key_helper = canonical_skill_python_dependency_spec(
            "scripts/run.py",
            &a_with_helper,
            "python-native-preparation-v1",
            Some(&arm64()),
            None,
        );
        assert_eq!(ast_key_one, ast_key_two);
        assert_ne!(ast_key_one, ast_key_helper);
    }

    #[test]
    fn cache_key_separates_every_bound_field() {
        let spec_a = [1_u8; 32];
        let spec_b = [2_u8; 32];
        let open = CodePackagePolicy::default();
        let allow_yaml = CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Allowlist.into(),
            allow: vec!["pypi:pyyaml".into()],
            ..Default::default()
        }))
        .unwrap();
        let mirror_pypi = CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Mirror.into(),
            pypi_registry: "https://pypi.mirror.example/simple/".into(),
            ..Default::default()
        }))
        .unwrap();
        let mirror_with_allow = CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Mirror.into(),
            pypi_registry: "https://pypi.mirror.example/simple/".into(),
            allow: vec!["pypi:pyyaml".into()],
            ..Default::default()
        }))
        .unwrap();
        let lock = BTreeMap::from([("pyyaml@6.0.2".to_owned(), "f".repeat(64))]);
        let base = compute_dependency_cache_key(&base_input(&spec_a, &open));
        assert_eq!(
            base,
            compute_dependency_cache_key(&base_input(&spec_a, &open))
        );

        let p_arm = arm64();
        let p_amd = amd64();
        let variants = [
            compute_dependency_cache_key(&DependencyCacheKeyInput {
                language: Language::Rust,
                ..base_input(&spec_a, &open)
            }),
            compute_dependency_cache_key(&DependencyCacheKeyInput {
                bundle_runtime_kind: PYODIDE_RUNTIME_KIND,
                ..base_input(&spec_a, &open)
            }),
            compute_dependency_cache_key(&DependencyCacheKeyInput {
                platform: Some(&p_arm),
                ..base_input(&spec_a, &open)
            }),
            compute_dependency_cache_key(&DependencyCacheKeyInput {
                platform: Some(&p_amd),
                ..base_input(&spec_a, &open)
            }),
            compute_dependency_cache_key(&DependencyCacheKeyInput {
                preparer_image_digest: "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
                ..base_input(&spec_a, &open)
            }),
            compute_dependency_cache_key(&DependencyCacheKeyInput {
                preparer_policy_revision: "python-native-preparation-v2",
                ..base_input(&spec_a, &open)
            }),
            compute_dependency_cache_key(&DependencyCacheKeyInput {
                execution_image_digest: "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
                ..base_input(&spec_a, &open)
            }),
            compute_dependency_cache_key(&DependencyCacheKeyInput {
                execution_policy_revision: "python-native-v2",
                ..base_input(&spec_a, &open)
            }),
            compute_dependency_cache_key(&base_input(&spec_b, &open)),
            compute_dependency_cache_key(&base_input(&spec_a, &allow_yaml)),
            compute_dependency_cache_key(&base_input(&spec_a, &mirror_pypi)),
            compute_dependency_cache_key(&base_input(&spec_a, &mirror_with_allow)),
            compute_dependency_cache_key(&DependencyCacheKeyInput {
                author_lock: Some(&lock),
                ..base_input(&spec_a, &open)
            }),
        ];
        for (idx, variant) in variants.iter().enumerate() {
            assert_ne!(*variant, base, "variant {idx} collided with base key");
            for (other_idx, other) in variants.iter().enumerate() {
                if idx != other_idx {
                    assert_ne!(variant, other, "variants {idx} and {other_idx} collided");
                }
            }
        }
    }

    #[test]
    fn cached_python_bundle_allowlist_and_platform_checks_fail_closed() {
        let files = vec![DependencyBundleFile {
            name: "elitea-python-lock.json".to_owned(),
            bytes: 2,
            sha256: "b".repeat(64),
        }];
        let reqs = vec!["pyyaml>=6.0".to_owned(), "requests>=2.31".to_owned()];
        let content = serde_json::to_vec(&BundleContent {
            revision: 1,
            runtime: SKILL_WHEELS_RUNTIME_KIND,
            requirements: &reqs,
            files: &files,
        })
        .unwrap();
        let root = hex(digest::digest(&digest::SHA256, &content).as_ref());
        let bytes = serde_json::to_vec(&serde_json::json!({
            "revision": 1,
            "runtime": SKILL_WHEELS_RUNTIME_KIND,
            "requirements": reqs,
            "files": files,
            "digest": root,
        }))
        .unwrap();
        let bundle = DependencyBundle::parse(&bytes, &root).unwrap();

        let only_yaml = CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Allowlist.into(),
            allow: vec!["pypi:pyyaml".into()],
            ..Default::default()
        }))
        .unwrap();
        assert_eq!(
            verify_cached_python_bundle_allowlist(&bundle, &only_yaml, None),
            Err("cached_package_not_allowed")
        );

        let both = CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Allowlist.into(),
            allow: vec!["pypi:pyyaml".into(), "pypi:requests".into()],
            ..Default::default()
        }))
        .unwrap();
        assert!(verify_cached_python_bundle_allowlist(&bundle, &both, None).is_ok());

        let lock_arm = serde_json::to_vec(&serde_json::json!({
            "platform": {"os": "linux", "arch": "arm64", "abi": "gnu"}
        }))
        .unwrap();
        assert!(matches_lock_platform(&lock_arm, &arm64()));
        assert!(!matches_lock_platform(&lock_arm, &amd64()));
        assert!(!matches_lock_platform(br"{}", &arm64()));
        assert!(!matches_lock_platform(
            br#"{"platform":{"os":"linux","arch":"amd64","abi":"gnu"},"platform":{"os":"linux","arch":"arm64","abi":"gnu"}}"#,
            &arm64()
        ));
        assert!(!matches_lock_platform(
            br#"{"platform":null,"platform":{"os":"linux","arch":"arm64","abi":"gnu"}}"#,
            &arm64()
        ));
    }

    #[test]
    fn python_scanner_handles_ws_crlf_bare_cr_and_case_sensitive_py_ext() {
        let spec = |src: &str| {
            canonical_python_dependency_spec(
                SKILL_WHEELS_RUNTIME_KIND,
                "python-native-preparation-v1",
                src,
                Some(&arm64()),
                None,
            )
        };
        let baseline = spec("import numpy\n");
        assert_eq!(spec("import\tnumpy\n"), baseline);
        assert_eq!(spec("import\x0cnumpy\n"), baseline);
        assert_eq!(spec("from\tnumpy\timport\tarray\n"), baseline);
        assert_eq!(spec("import \\\r\nnumpy\n"), baseline);
        // Bare CR falls back safely to raw source hashing so distinct scripts cannot collide.
        assert_ne!(spec("x = 1\rimport numpy\n"), baseline);
        assert_ne!(spec("x = 1\rimport numpy\n"), spec("x = 2\rimport numpy\n"));

        // Case-sensitive `.py` matching: `scripts/helper.PY` is not a local module stem.
        let file = |path: &str, content: &str| HydratedSkillFile {
            path: path.into(),
            sha256: "a".repeat(64),
            bytes: content.as_bytes().to_vec(),
        };
        let run_only = vec![file("scripts/run.py", "import helper\n")];
        let with_upper = vec![
            file("scripts/run.py", "import helper\n"),
            file("scripts/helper.PY", "import numpy\n"),
        ];
        let with_lower = vec![
            file("scripts/run.py", "import helper\n"),
            file("scripts/helper.py", "VALUE = 1\n"),
        ];
        let k_run = canonical_skill_python_dependency_spec(
            "scripts/run.py",
            &run_only,
            "python-native-preparation-v1",
            Some(&arm64()),
            None,
        );
        let k_upper = canonical_skill_python_dependency_spec(
            "scripts/run.py",
            &with_upper,
            "python-native-preparation-v1",
            Some(&arm64()),
            None,
        );
        let k_lower = canonical_skill_python_dependency_spec(
            "scripts/run.py",
            &with_lower,
            "python-native-preparation-v1",
            Some(&arm64()),
            None,
        );
        assert_eq!(k_upper, k_run);
        assert_ne!(k_lower, k_run);
    }

    #[test]
    fn cached_python_bundle_rejects_non_pep508_requirements_even_in_open_or_mirror_mode() {
        let make_bundle = |reqs: Vec<String>| {
            let files = vec![DependencyBundleFile {
                name: "elitea-python-lock.json".to_owned(),
                bytes: 2,
                sha256: "b".repeat(64),
            }];
            let content = serde_json::to_vec(&BundleContent {
                revision: 1,
                runtime: SKILL_WHEELS_RUNTIME_KIND,
                requirements: &reqs,
                files: &files,
            })
            .unwrap();
            let root = hex(digest::digest(&digest::SHA256, &content).as_ref());
            let bytes = serde_json::to_vec(&serde_json::json!({
                "revision": 1,
                "runtime": SKILL_WHEELS_RUNTIME_KIND,
                "requirements": reqs,
                "files": files,
                "digest": root,
            }))
            .unwrap();
            DependencyBundle::parse(&bytes, &root).unwrap()
        };
        let open = CodePackagePolicy::default();
        let mirror = CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Mirror.into(),
            pypi_registry: "https://pypi.mirror.example/simple/".into(),
            ..Default::default()
        }))
        .unwrap();

        for valid in [
            "requests",
            "PyYAML>=6.0",
            "pkg[extra1,extra-2]>=1.0, <2.0",
            "pkg===1.2.3",
        ] {
            let bundle = make_bundle(vec![valid.to_owned()]);
            assert!(
                verify_cached_python_bundle_allowlist(&bundle, &open, None).is_ok(),
                "{valid}"
            );
            assert!(
                verify_cached_python_bundle_allowlist(&bundle, &mirror, None).is_ok(),
                "{valid}"
            );
        }
        for bad in [
            "requests @ https://evil.example/x.whl",
            "requests; python_version < '4'",
            "../pkg",
            "--extra-index-url",
            "pkg:foo",
            "pkg==",
            "pkg[]",
            "pkg>=1.0,",
        ] {
            let bundle = make_bundle(vec![bad.to_owned()]);
            assert_eq!(
                verify_cached_python_bundle_allowlist(&bundle, &open, None),
                Err("invalid_cached_requirement"),
                "open accepted {bad}"
            );
            assert_eq!(
                verify_cached_python_bundle_allowlist(&bundle, &mirror, None),
                Err("invalid_cached_requirement"),
                "mirror accepted {bad}"
            );
        }
    }
}

#[cfg(test)]
mod node_manifest_tests {
    use super::*;

    #[test]
    fn extracts_js_and_ts_static_imports_and_exports_canonically() {
        let source = r#"
            // Normal comment with <referenceFoo> allowed
            import "node:crypto";
            import fs from "node:fs/promises";
            import { a, type B, from as c } from "npm:@scope/pkg@>=1.0.0 <2.0.0/sub";
            import type { Path } from 'jsr:@std/path@1.0.0';
            import defaultOnly, * as ns from "npm:lodash@4.17.21";
            import "npm:lodash@4.17.21";
            export * from "jsr:@std/fs@1.0.0";
            export * as assert from "jsr:@std/assert@1.0.0";
            export type * from "npm:zod@3.23.0";
            export { x, type Y } from "npm:ms@2.1.3";
            export type { Z } from "npm:bytes@3.1.2";
            export { localOnly };
            const u = import.meta.url;
            const o = { import: 1, export: 2, require: true };
            const custom = o.require("ok");
            const customImp = o.import("ok");
        "#;
        let manifest = extract_js_dependency_manifest(source).unwrap();
        assert_eq!(
            manifest,
            r#"["jsr:@std/assert@1.0.0","jsr:@std/fs@1.0.0","jsr:@std/path@1.0.0","npm:@scope/pkg@>=1.0.0 <2.0.0/sub","npm:bytes@3.1.2","npm:lodash@4.17.21","npm:ms@2.1.3","npm:zod@3.23.0"]"#
        );
        // Zero-dep scripts return "[]".
        assert_eq!(
            extract_js_dependency_manifest("import 'node:path'; export const x = 1;").unwrap(),
            "[]"
        );
    }

    #[test]
    fn ignores_imports_in_strings_templates_comments_and_regex_and_handles_division() {
        let source = r#"
            // import "npm:evil-comment";
            /* export * from "npm:evil-block"; */
            const s1 = "import 'npm:evil-str'";
            const s2 = 'export { a } from "npm:evil-sq"';
            const t1 = `import "npm:evil-tpl" ${1 + `inner ${2 / 1}`}`;
            const r1 = /import "npm:evil-regex"/g;
            function f(a: number, b: number, c: number) {
                if (a > 0) /import "npm:evil-cond"/.test(s1);
                return a / b / c;
            }
            const g = () => /require("evil")/;
            const d = (a + b) / 2;
        "#;
        assert_eq!(extract_js_dependency_manifest(source).unwrap(), "[]");
    }

    #[test]
    fn reads_dynamic_imports_of_one_literal_and_refuses_the_rest() {
        let source = r#"
            const fs = await import("node:fs");
            const ms = (await import("npm:ms@2.1.3")).default;
            const s = "import(npm:evil)"; // import(x)
            const t = `outer ${import("npm:pad")}`;
        "#;
        assert_eq!(
            extract_js_dependency_manifest(source).unwrap(),
            r#"["npm:ms@2.1.3","npm:pad"]"#
        );
        for bad in [
            "const m = await import(name);",
            "const m = await import(\"npm:ms@2.1.3\" + suffix);",
            "const m = await import(\"lodash\");",
            "const m = await import(\"./local.js\");",
            "const m = await import(\"https://example.com/a.js\");",
            "const m = await import(\"npm:ms@2.1.3\", { with: {} });",
            "const m = await import(`node:fs`);",
            "const m = await import();",
        ] {
            assert!(
                extract_js_dependency_manifest(bad).is_err(),
                "accepted: {bad:?}"
            );
        }
    }

    /// #4666: a refused import and a refused package are told apart, and the
    /// line names the one refused.
    #[test]
    fn a_refusal_names_the_import_or_the_package() {
        let refusal = |source: &str| extract_js_dependency_manifest(source).unwrap_err();
        for (source, named) in [
            ("const a = require(\"npm:lodash\");", "`require(...)`"),
            ("const m = await import(name);", "`import(...)`"),
            (
                "const m = await import(\"npm:ms@2.1.3\" + x);",
                "`import(...)`",
            ),
            ("import x = require(\"npm:lodash\");", "`import name = ...`"),
            ("import x from \"./local.js\";", "`./local.js`"),
            ("import x from \"node:FS\";", "`node:FS`"),
            ("import x from target;", "plain text"),
        ] {
            let refused = refusal(source);
            let JsImportRefusal::Import(line) = &refused else {
                panic!("{source:?}: {refused:?}");
            };
            assert!(line.contains(named), "{source:?}: {line}");
        }
        for (source, named) in [
            ("import x from \"lodash\";", "`lodash`"),
            ("const m = await import(\"@scope/pkg\");", "`@scope/pkg`"),
            ("import x from \"npm:Bad\";", "`npm:Bad`"),
            (
                "import a from \"npm:@s/ms@1\"; import b from \"npm:@s/ms@2/sub\";",
                "`npm:@s/ms`",
            ),
            (
                "import a from \"npm:ms\"; import b from \"npm:ms@2\";",
                "`npm:ms`",
            ),
        ] {
            let refused = refusal(source);
            let JsImportRefusal::Package(line) = &refused else {
                panic!("{source:?}: {refused:?}");
            };
            assert!(line.contains(named), "{source:?}: {line}");
        }
        // One version in two imports, and no version twice, stay accepted.
        for source in [
            "import a from \"npm:ms@2\"; import b from \"npm:ms@2/sub\";",
            "import a from \"npm:ms\"; import b from \"npm:ms/sub\";",
        ] {
            assert!(extract_js_dependency_manifest(source).is_ok(), "{source:?}");
        }
        // Code the scan cannot read names nothing.
        assert_eq!(refusal("const s = \"unterminated").line(), None);
    }

    /// #4666: the line fits the terminal's detail, and holds no credential,
    /// no control character and no more of the code than the name.
    #[test]
    fn a_refusal_line_is_bounded_and_holds_only_the_name() {
        let long = "x".repeat(5_000);
        for source in [
            format!("import x from \"{long}\";"),
            format!("import x from \"npm:{long}\";"),
            format!("import x from \"./{long}\";"),
            format!("import x from \"{long}:a\";"),
            "import x from \"https://user:secret@example.com/a.js?token=secret\";".to_owned(),
            "import x from \"data:text/javascript,secret\";".to_owned(),
            "import x from \"a`b\u{1b}[31m\"; const secret = 1;".to_owned(),
        ] {
            let refused = extract_js_dependency_manifest(&source).unwrap_err();
            let line = refused.line().unwrap();
            assert!(
                line.chars().count() <= crate::protocol::pipeline_detail::MAX_DETAIL_CHARS,
                "{} characters",
                line.chars().count()
            );
            assert!(!line.contains("secret"), "{line}");
            assert!(!line.chars().any(char::is_control), "{line}");
        }
    }

    #[test]
    fn rejects_forbidden_directives_dynamic_imports_bad_schemes_and_ambiguous_syntax() {
        for bad in [
            "// deno-lint-ignore\nexport default 1;",
            "// @deno-types=\"./types.d.ts\"\nexport default 1;",
            "/* @jsxImportSource react */\nexport default 1;",
            "/// <reference types=\"node\" />\nexport default 1;",
            "const m = await import?.(\"npm:lodash\");",
            "const r = require(\"npm:lodash\");",
            "const r = require?.(\"npm:lodash\");",
            "import x = require(\"npm:lodash\");",
            "import x from \"https://example.com/a.js\";",
            "import x from \"http://example.com/a.js\";",
            "import x from \"data:text/javascript,export default 1\";",
            "import x from \"file:///etc/passwd\";",
            "import x from \"./local.js\";",
            "import x from \"../parent.js\";",
            "import x from \"lodash\";",
            "import x from \"npm:pkg/../evil\";",
            "import x from \"npm:\\u006codash\";",
            "import x from \"npm:a\" + \"b\";",
            "import x from target;",
            "import from \"npm:lodash\";",
            "i\\u006dport(\"npm:evil\");",
            "const s = `nested ${`deep ${require(\"x\")}`}`;",
            "const s = \"unterminated",
            "/* unterminated",
            "const r = /unterminated",
            "const s = `unterminated",
            "function f() {} /re/.test('x');",
            "const x = a++ / b;",
            "import 'npm:a';\0",
            "",
        ] {
            assert!(
                extract_js_dependency_manifest(bad).is_err(),
                "accepted invalid JS/TS source: {bad:?}"
            );
        }

        // Template nesting limit (32 ok, 33 rejected).
        let make_nested = |depth: usize| {
            let mut s = String::from("const x = ");
            for _ in 0..depth {
                s.push_str("`${");
            }
            s.push('1');
            for _ in 0..depth {
                s.push_str("}`");
            }
            s.push(';');
            s
        };
        assert!(extract_js_dependency_manifest(&make_nested(32)).is_ok());
        assert!(extract_js_dependency_manifest(&make_nested(33)).is_err());

        // Requirement count limit (128 ok, 129 rejected).
        let make_imports = |count: usize| -> String {
            use std::fmt::Write as _;
            (0..count).fold(String::new(), |mut acc, i| {
                writeln!(acc, "import \"npm:pkg-{i:03}\";").unwrap();
                acc
            })
        };
        assert!(extract_js_dependency_manifest(&make_imports(128)).is_ok());
        assert!(extract_js_dependency_manifest(&make_imports(129)).is_err());
    }

    #[test]
    fn closes_sec02_whitespace_and_regex_state_bypasses() {
        for bypass in [
            "export\x0b* from \"pkg\";",
            "export\x0b{ x } from \"npm:evil\";",
            "require\x0b(\"pkg\");",
            "export\u{3000}* from \"pkg\";",
            "import\u{3000}\"npm:evil\";",
            "// comment\u{2028}import(\"npm:evil\");",
            "const of = 2; const x = of / 1; import(\"npm:evil\"); const y = 1 / 2;",
            "const o = { return: 2 }; const x = o.return / 1; import(\"npm:evil\"); const y = 1 / 2;",
            "const o = { if: (x) => x }; const x = o.if(2) / 1; import(\"npm:evil\"); const y = 1 / 2;",
        ] {
            // An import that the scan reads must be in the manifest: a division, a
            // line separator or a space of another kind must not hide it.
            let is_read = bypass.contains("import(\"npm:evil\")")
                || bypass.contains("export\x0b{ x }")
                || bypass.starts_with("import\u{3000}");
            if is_read {
                assert_eq!(
                    extract_js_dependency_manifest(bypass).unwrap(),
                    r#"["npm:evil"]"#,
                    "bypass silently hid npm:evil: {bypass:?}"
                );
            } else {
                assert!(
                    extract_js_dependency_manifest(bypass).is_err(),
                    "accepted SEC-02 bypass: {bypass:?}"
                );
            }
        }
        // Form feed, NBSP, BOM, and member access on other regex-prefix keywords.
        assert_eq!(
            extract_js_dependency_manifest("export\x0c{ x } from \"npm:evil\";").unwrap(),
            r#"["npm:evil"]"#
        );
        assert_eq!(
            extract_js_dependency_manifest("\u{FEFF}import\u{00A0}\"npm:evil\";").unwrap(),
            r#"["npm:evil"]"#
        );
        assert_eq!(
            extract_js_dependency_manifest(
                "const o = { delete: 2 }; const x = o?.delete / 1; import(\"npm:evil\"); const y = 1 / 2;"
            )
            .unwrap(),
            r#"["npm:evil"]"#
        );
        // ES2022 private identifiers named after reserved words must not open regex literals.
        for private_bypass in [
            "class C { #return = 2; m() { const x = this.#return / 1; import(\"npm:evil\"); const y = 1 / 2; } }",
            "class C { #if(x) { return x; } m() { const x = this.#if(2) / 1; import(\"npm:evil\"); const y = 1 / 2; } }",
            "class C { #delete = 2; m() { const x = this.#delete / 1; import(\"npm:evil\"); const y = 1 / 2; } }",
        ] {
            assert_eq!(
                extract_js_dependency_manifest(private_bypass).unwrap(),
                r#"["npm:evil"]"#,
                "bypass silently hid npm:evil: {private_bypass:?}"
            );
        }
        assert!(
            extract_js_dependency_manifest("const x = 1;\u{0085}import(\"npm:evil\");").is_err()
        );
        assert!(
            extract_js_dependency_manifest("const x = 1;\u{200B}import(\"npm:evil\");").is_err()
        );
    }
}
