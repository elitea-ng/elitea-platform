//! Python dependency preparation identity. This contract does not dispatch a runner.
use std::collections::BTreeMap;

use ring::digest;
use serde::{Deserialize, Serialize};

use super::dependency_bundle::{DependencyBundle, hex};
use super::native_bundle::NativePlatform;
use super::request::{InvalidRequest, Language, PreparedJob};

const MAX_TRANSPORT_BYTES: usize = 1024 * 1024;

/// Execution policy revision that selects native `CPython` 3.12. The container
/// has no network; it does not have the Deno permission layer Pyodide runs under.
pub const PYTHON_NATIVE_POLICY_REVISION: &str = "python-native-v1";
/// Preparation policy revision that selects `prepare_skill_python.py` (rev 3).
pub const PYTHON_NATIVE_PREPARATION_POLICY_REVISION: &str = "python-native-preparation-v1";

/// Whether an execution policy revision selects native `CPython` instead of Pyodide.
#[must_use]
pub fn is_native_python_policy(policy_revision: &str) -> bool {
    policy_revision == PYTHON_NATIVE_POLICY_REVISION
}

/// Whether a preparation policy revision selects native `CPython` wheel preparation.
#[must_use]
pub fn is_native_python_preparation_policy(policy_revision: &str) -> bool {
    policy_revision == PYTHON_NATIVE_PREPARATION_POLICY_REVISION
}

/// Execution policy revision that selects opt-in native Node.js 26.
pub const NODE_NATIVE_POLICY_REVISION: &str = "node-native-v1";
/// Preparation policy revision that selects `prepare_node_job.mjs` (rev 2).
pub const NODE_NATIVE_PREPARATION_POLICY_REVISION: &str = "node-preparation-v1";

/// Whether an execution policy revision selects native Node.js 26 instead of Deno.
#[must_use]
pub fn is_native_node_policy(policy_revision: &str) -> bool {
    policy_revision == NODE_NATIVE_POLICY_REVISION
}

/// Whether a preparation policy revision selects native Node.js 26 preparation.
#[must_use]
pub fn is_native_node_preparation_policy(policy_revision: &str) -> bool {
    policy_revision == NODE_NATIVE_PREPARATION_POLICY_REVISION
}

/// Wave 7C-ready canonical dependency specification input (strictly excludes
/// script `source` body and `timeout_seconds` from the cache key).
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct CanonicalDependencySpec<'a> {
    pub language: Language,
    pub runtime: &'a str,
    pub policy_revision: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub platform: Option<&'a NativePlatform>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub registries: Option<&'a super::code_packages::Registries>,
    pub requirements: Vec<String>,
}

/// Normalize, deduplicate, sort requirements and hash a Wave 7C-ready dependency
/// spec without script `source` or `timeout_seconds`.
///
/// # Errors
/// Returns `InvalidRequest` for invalid runtime/policy tokens, malformed Cargo
/// TOML, control bytes, or oversized specs.
pub fn canonical_dependency_spec(
    language: Language,
    runtime: &str,
    policy_revision: &str,
    platform: Option<&NativePlatform>,
    registries: Option<&super::code_packages::Registries>,
    raw_requirements: &[&str],
) -> Result<[u8; 32], InvalidRequest> {
    let valid_token = |s: &str, max: usize| {
        !s.is_empty()
            && s.len() <= max
            && s.bytes()
                .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-' | b'+'))
    };
    if !valid_token(runtime, 128) || !valid_token(policy_revision, 128) {
        return Err(InvalidRequest);
    }
    if let Some(p) = platform {
        p.validate().map_err(|_| InvalidRequest)?;
    }
    if let Some(r) = registries
        && !r.valid()
    {
        return Err(InvalidRequest);
    }
    let mut normalized = std::collections::BTreeSet::new();
    for raw in raw_requirements {
        let trimmed = raw.trim();
        if trimmed.is_empty() || trimmed.len() > 64 * 1024 || trimmed.contains('\0') {
            return Err(InvalidRequest);
        }
        match language {
            Language::Python => {
                normalized.insert(canonical_python_requirement(trimmed)?);
            }
            Language::JavaScript | Language::TypeScript => {
                if trimmed.len() > 512 || !trimmed.bytes().all(|b| (0x20..=0x7e).contains(&b)) {
                    return Err(InvalidRequest);
                }
                normalized.insert(trimmed.to_owned());
            }
            Language::Rust => {
                let manifest: toml::Table = trimmed.parse().map_err(|_| InvalidRequest)?;
                let dependencies = manifest
                    .get("dependencies")
                    .and_then(toml::Value::as_table)
                    .ok_or(InvalidRequest)?;
                for (key, value) in dependencies {
                    let norm_key = key.to_ascii_lowercase().replace('-', "_");
                    let canon_val = canonical_cargo_dep(value)?;
                    let canon_json =
                        serde_json::to_string(&canon_val).map_err(|_| InvalidRequest)?;
                    normalized.insert(format!("{norm_key}={canon_json}"));
                }
            }
        }
    }
    if normalized.len() > 512 {
        return Err(InvalidRequest);
    }
    let spec = CanonicalDependencySpec {
        language,
        runtime,
        policy_revision,
        platform,
        registries,
        requirements: normalized.into_iter().collect(),
    };
    let bytes = serde_json::to_vec(&spec).map_err(|_| InvalidRequest)?;
    if bytes.len() > MAX_TRANSPORT_BYTES {
        return Err(InvalidRequest);
    }
    let mut hash = digest::Context::new(&digest::SHA256);
    hash.update(b"elitea.sandbox.dependency-spec.v1\0");
    hash.update(&(bytes.len() as u64).to_be_bytes());
    hash.update(&bytes);
    let mut out = [0_u8; 32];
    out.copy_from_slice(hash.finish().as_ref());
    Ok(out)
}

fn canonical_python_requirement(trimmed: &str) -> Result<String, InvalidRequest> {
    if trimmed.len() > 256 || !trimmed.bytes().all(|b| (0x20..=0x7e).contains(&b)) {
        return Err(InvalidRequest);
    }
    let end = trimmed
        .find(|c: char| !(c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.')))
        .unwrap_or(trimmed.len());
    if end == 0 {
        return Err(InvalidRequest);
    }
    let mut name = String::with_capacity(end);
    let mut sep = false;
    for c in trimmed[..end].chars() {
        if matches!(c, '-' | '_' | '.') {
            sep = true;
        } else {
            if sep && !name.is_empty() {
                name.push('-');
            }
            sep = false;
            name.push(c.to_ascii_lowercase());
        }
    }
    let rest: String = trimmed[end..]
        .chars()
        .filter(|c| !c.is_ascii_whitespace())
        .collect();
    if rest.is_empty() {
        Ok(name)
    } else {
        Ok(format!("{name}{rest}"))
    }
}

fn canonical_cargo_dep(value: &toml::Value) -> Result<serde_json::Value, InvalidRequest> {
    match value {
        toml::Value::String(version) => {
            let mut map = serde_json::Map::new();
            map.insert(
                "version".to_owned(),
                serde_json::Value::String(version.clone()),
            );
            Ok(serde_json::Value::Object(map))
        }
        toml::Value::Table(table) => {
            let mut sorted: BTreeMap<String, serde_json::Value> = BTreeMap::new();
            for (k, v) in table {
                let canon = if k == "features" {
                    let arr = v.as_array().ok_or(InvalidRequest)?;
                    let mut features = std::collections::BTreeSet::new();
                    for item in arr {
                        let feat = item.as_str().ok_or(InvalidRequest)?;
                        features.insert(feat.to_owned());
                    }
                    serde_json::Value::Array(
                        features
                            .into_iter()
                            .map(serde_json::Value::String)
                            .collect(),
                    )
                } else {
                    canonical_toml_value(v)?
                };
                sorted.insert(k.clone(), canon);
            }
            Ok(serde_json::Value::Object(sorted.into_iter().collect()))
        }
        _ => Err(InvalidRequest),
    }
}

fn canonical_toml_value(value: &toml::Value) -> Result<serde_json::Value, InvalidRequest> {
    match value {
        toml::Value::String(s) => Ok(serde_json::Value::String(s.clone())),
        toml::Value::Integer(i) => Ok(serde_json::Value::Number((*i).into())),
        toml::Value::Boolean(b) => Ok(serde_json::Value::Bool(*b)),
        toml::Value::Array(arr) => arr
            .iter()
            .map(canonical_toml_value)
            .collect::<Result<Vec<_>, _>>()
            .map(serde_json::Value::Array),
        toml::Value::Table(table) => {
            let mut sorted: BTreeMap<String, serde_json::Value> = BTreeMap::new();
            for (k, v) in table {
                sorted.insert(k.clone(), canonical_toml_value(v)?);
            }
            Ok(serde_json::Value::Object(sorted.into_iter().collect()))
        }
        toml::Value::Float(_) | toml::Value::Datetime(_) => Err(InvalidRequest),
    }
}

/// Literal source and deployment-selected preparation policy, without execution state.
/// No Debug: the source can contain private user data.
#[derive(Serialize)]
pub struct PreparationJob {
    revision: u8,
    language: Language,
    source: String,
    preparer_image_digest: String,
    policy_revision: String,
    timeout_seconds: u32,
    #[serde(skip_serializing_if = "Option::is_none")]
    platform: Option<NativePlatform>,
    #[serde(skip_serializing_if = "Option::is_none")]
    execution_image_digest: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    execution_policy_revision: Option<String>,
    /// The run's package allowlist (#2969), canonical and sorted. Absent is
    /// open, so an open run's request and fingerprint are unchanged.
    #[serde(skip_serializing_if = "Option::is_none")]
    packages: Option<Vec<String>>,
    /// The run's mirror registries for this language (#3490, #3491),
    /// present only in `mirror` mode. Absent keeps the public registries,
    /// and the request and fingerprint of earlier releases.
    #[serde(skip_serializing_if = "Option::is_none")]
    registries: Option<super::code_packages::Registries>,
    /// The node author's package lock (#3493): resolved package to its
    /// expected integrity, sorted by key. Absent when the node declares
    /// none, so such a request and its fingerprint are unchanged.
    #[serde(skip_serializing_if = "Option::is_none")]
    author_lock: Option<BTreeMap<String, String>>,
}

impl PreparationJob {
    /// The JavaScript preparation network grant: the public registries, the
    /// mirror hosts in `mirror` mode, or none at all when `mirror` mode
    /// names no npm or JSR mirror (#3490).
    #[cfg(feature = "sandbox-supervisor")]
    fn javascript_network(&self) -> String {
        match &self.registries {
            None => "--allow-net=jsr.io,registry.npmjs.org".to_owned(),
            Some(registries) => {
                let hosts = registries.javascript_hosts();
                if hosts.is_empty() {
                    "--deny-net".to_owned()
                } else {
                    format!("--allow-net={}", hosts.join(","))
                }
            }
        }
    }

    /// The Python preparation network grant (#3666): the public Pyodide
    /// distribution and `PyPI` hosts, or the Pyodide and `PyPI` mirror hosts in
    /// `mirror` mode, and only them.
    #[cfg(feature = "sandbox-supervisor")]
    fn python_network(&self) -> String {
        match &self.registries {
            None => "--allow-net=cdn.jsdelivr.net,pypi.org,files.pythonhosted.org".to_owned(),
            Some(registries) => {
                let hosts = registries.python_hosts();
                if hosts.is_empty() {
                    "--deny-net".to_owned()
                } else {
                    format!("--allow-net={}", hosts.join(","))
                }
            }
        }
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[must_use]
    pub(crate) fn source(&self) -> &str {
        &self.source
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[must_use]
    pub(crate) fn image_digest(&self) -> &str {
        &self.preparer_image_digest
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[must_use]
    pub(crate) fn policy_revision(&self) -> &str {
        &self.policy_revision
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[must_use]
    pub(crate) fn timeout_seconds(&self) -> u32 {
        self.timeout_seconds
    }

    #[cfg(feature = "sandbox-supervisor")]
    pub(crate) fn within_timeout(&self, maximum: std::time::Duration) -> bool {
        std::time::Duration::from_secs(self.timeout_seconds.into()) <= maximum
    }

    #[cfg(feature = "sandbox-supervisor")]
    pub(crate) fn matches_runtime(&self, image: &str, policy: &str) -> bool {
        let configured_digest = image.rsplit_once('@').map_or(image, |(_, digest)| digest);
        self.preparer_image_digest == configured_digest && self.policy_revision == policy
    }

    /// Select the image-owned holding preparer. Source never supplies command arguments.
    #[cfg(feature = "sandbox-supervisor")]
    pub(crate) fn manifest(&self) -> Result<adk_sandbox::workspace::Manifest, InvalidRequest> {
        use adk_sandbox::workspace::{Manifest, ManifestEntry};
        let runner = if self.revision == 3 {
            if self.language != Language::Python {
                return Err(InvalidRequest);
            }
            serde_json::json!({
                "argv": [
                    "/usr/local/bin/python3",
                    "/opt/elitea-code/prepare_skill_python.py",
                    "--preparation-job"
                ],
                "timeout_seconds": self.timeout_seconds,
            })
        } else if self.revision == 2 {
            let network = self.javascript_network();
            let argv = match self.language {
                Language::JavaScript | Language::TypeScript
                    if is_native_node_preparation_policy(&self.policy_revision) =>
                {
                    vec![
                        "/usr/local/bin/node",
                        "--no-addons",
                        "--disable-proto=throw",
                        "/opt/elitea-code/prepare_node_job.mjs",
                    ]
                }
                Language::JavaScript | Language::TypeScript => vec![
                    "/usr/local/bin/deno",
                    "run",
                    "--no-config",
                    "--cached-only",
                    "--no-prompt",
                    "--deny-ffi",
                    "--allow-run=/usr/local/bin/deno",
                    "--allow-read=/opt/elitea-code,/opt/deno-cache,/workspace",
                    "--allow-write=/workspace",
                    // The job and the native Deno children read no
                    // environment variable: each child gets its own
                    // cleared environment.
                    "--deny-env",
                    network.as_str(),
                    "/opt/elitea-code/javascript_preparation_job.mjs",
                ],
                Language::Rust => vec!["/usr/local/bin/elitea-code-rust-prepare", "--retain"],
                Language::Python => return Err(InvalidRequest),
            };
            serde_json::json!({"argv":argv,"timeout_seconds":self.timeout_seconds})
        } else {
            let network = self.python_network();
            serde_json::json!({
                "argv": [
                    "/usr/local/bin/deno", "run", "--no-config", "--frozen",
                "--lock=/opt/elitea-code/deno.lock", "--cached-only", "--no-prompt",
                    "--deny-run", "--deny-ffi",
                    "--allow-read=/opt/elitea-code,/opt/deno-cache,/workspace",
                    "--allow-write=/workspace", "--allow-env=NODE_DEBUG",
                    network,
                    "/opt/elitea-code/python_preparation_job.mjs"
                ],
                "timeout_seconds": self.timeout_seconds,
            })
        };
        Ok(Manifest::new(vec![
            ManifestEntry::File {
                path: ".elitea-code.json".into(),
                content: self.to_transport()?,
            },
            ManifestEntry::File {
                path: ".elitea-job.json".into(),
                content: serde_json::to_vec(&runner).map_err(|_| InvalidRequest)?,
            },
        ]))
    }

    /// Construct an immutable skill-script `CPython` wheel preparation job (`revision == 3`).
    ///
    /// # Errors
    /// Returns `InvalidRequest` for invalid skill manifest JSON, runtime identity, or timeout.
    pub fn new_skill_python(
        source: String,
        preparer_image_digest: String,
        policy_revision: String,
        timeout_seconds: u32,
    ) -> Result<Self, InvalidRequest> {
        if source.trim().is_empty() || source.len() > 768 * 1024 || source.contains('\0') {
            return Err(InvalidRequest);
        }
        PreparedJob::new(
            Language::Python,
            "skill-python-preparation".to_owned(),
            BTreeMap::new(),
            preparer_image_digest.clone(),
            policy_revision.clone(),
            timeout_seconds,
        )?;
        let job = Self {
            revision: 3,
            language: Language::Python,
            source,
            preparer_image_digest,
            policy_revision,
            timeout_seconds,
            platform: None,
            execution_image_digest: None,
            execution_policy_revision: None,
            packages: None,
            registries: None,
            author_lock: None,
        };
        job.to_transport()?;
        Ok(job)
    }

    /// Select the immutable preparer image and policy before requesting Main authority.
    /// This request does not authorize source execution or supply a package list.
    ///
    /// # Errors
    /// Returns `InvalidRequest` for invalid source, runtime identity, or bounded limits.
    pub fn new(
        source: String,
        preparer_image_digest: String,
        policy_revision: String,
        timeout_seconds: u32,
    ) -> Result<Self, InvalidRequest> {
        // Keep source, image, policy, and timeout rules consistent with execution.
        // This validation job never receives invocation state or leaves this constructor.
        PreparedJob::new(
            Language::Python,
            source.clone(),
            BTreeMap::new(),
            preparer_image_digest.clone(),
            policy_revision.clone(),
            timeout_seconds,
        )?;
        let job = Self {
            revision: 1,
            language: Language::Python,
            source,
            preparer_image_digest,
            policy_revision,
            timeout_seconds,
            platform: None,
            execution_image_digest: None,
            execution_policy_revision: None,
            packages: None,
            registries: None,
            author_lock: None,
        };
        job.to_transport()?;
        Ok(job)
    }

    /// Bind the run's package allowlist (#2969). Open leaves the request
    /// unchanged. Each preparer applies the list to the packages it
    /// discovers before it resolves any of them: the JavaScript preparer to
    /// its exact import list, the Python preparer (#3492) to its discovered
    /// requirements and auto-loaded imports.
    ///
    /// # Errors
    /// Returns `InvalidRequest` for a policy that is already bound, or a
    /// request over the transport limit.
    pub fn with_packages(
        mut self,
        policy: &super::code_packages::CodePackagePolicy,
    ) -> Result<Self, InvalidRequest> {
        let Some(entries) = policy.canonical_entries() else {
            return Ok(self);
        };
        if self.packages.is_some() || self.author_lock.is_some() {
            return Err(InvalidRequest);
        }
        self.packages = Some(entries);
        self.to_transport()?;
        Ok(self)
    }

    /// Bind the node author's package lock (#3493). `None` leaves the
    /// request unchanged. The lock is part of the request bytes, so it is
    /// part of the preparation fingerprint: a changed lock prepares again.
    /// Bind it after the allowlist, which keeps the serialized field order.
    ///
    /// # Errors
    /// Returns `InvalidRequest` for a lock outside its bounds, a lock that is
    /// already bound, or a request over the transport limit.
    pub fn with_author_lock(
        mut self,
        lock: Option<&BTreeMap<String, String>>,
    ) -> Result<Self, InvalidRequest> {
        let Some(lock) = lock else {
            return Ok(self);
        };
        if self.author_lock.is_some() || !author_lock_shape(lock) {
            return Err(InvalidRequest);
        }
        self.author_lock = Some(lock.clone());
        self.to_transport()?;
        Ok(self)
    }

    /// Bind an explicit target platform on a native `CPython` preparation job (rev 3).
    ///
    /// # Errors
    /// Returns `InvalidRequest` for non-rev-3 jobs, already-bound platforms, or invalid triples.
    pub fn with_platform(mut self, platform: NativePlatform) -> Result<Self, InvalidRequest> {
        if self.revision != 3 || self.platform.is_some() {
            return Err(InvalidRequest);
        }
        platform.validate().map_err(|_| InvalidRequest)?;
        self.platform = Some(platform);
        self.to_transport()?;
        Ok(self)
    }

    /// Bind the run's mirror registries (#3490, #3491, #3666): only those
    /// this language's preparation uses. Any other mode leaves the request
    /// unchanged.
    ///
    /// # Errors
    /// Returns `InvalidRequest` for registries that are already bound, a
    /// request over the transport limit, or a Python request in a `mirror`
    /// mode that lacks the required mirrors (native `CPython` rev 3 requires
    /// `pypi`; Pyodide rev 1 requires both `pyodide` and `pypi`).
    pub fn with_registries(
        mut self,
        policy: &super::code_packages::CodePackagePolicy,
    ) -> Result<Self, InvalidRequest> {
        let Some(mirrors) = policy.mirrors() else {
            return Ok(self);
        };
        if self.registries.is_some() {
            return Err(InvalidRequest);
        }
        let registries = match self.language {
            Language::Rust => mirrors.for_rust(),
            Language::JavaScript | Language::TypeScript => mirrors.for_javascript(),
            Language::Python if self.revision == 3 && mirrors.has_native_python() => {
                mirrors.for_native_python()
            }
            Language::Python if self.revision != 3 && mirrors.has_python() => mirrors.for_python(),
            Language::Python => return Err(InvalidRequest),
        };
        self.registries = Some(registries);
        self.to_transport()?;
        Ok(self)
    }

    /// Bind acquisition to the selected platform and both immutable runtime profiles.
    /// # Errors
    /// Rejects unsupported languages, invalid profiles, excessive source, and unsafe time limits.
    #[allow(clippy::too_many_arguments)] // Preserve both complete profile bindings at this boundary.
    pub fn new_native(
        language: Language,
        source: String,
        preparer_image_digest: String,
        policy_revision: String,
        timeout_seconds: u32,
        platform: NativePlatform,
        execution_image_digest: String,
        execution_policy_revision: String,
    ) -> Result<Self, InvalidRequest> {
        if language == Language::Python
            || timeout_seconds > if language == Language::Rust { 600 } else { 120 }
            || language == Language::Rust && source.len() > 64 * 1024
        {
            return Err(InvalidRequest);
        }
        if is_native_node_preparation_policy(&policy_revision) {
            if !matches!(language, Language::JavaScript | Language::TypeScript)
                || execution_policy_revision != NODE_NATIVE_POLICY_REVISION
            {
                return Err(InvalidRequest);
            }
            super::request::validate_node_dependencies_manifest(&source)?;
        } else if is_native_node_policy(&execution_policy_revision) {
            return Err(InvalidRequest);
        }
        platform.validate().map_err(|_| InvalidRequest)?;
        PreparedJob::new(
            language,
            source.clone(),
            BTreeMap::new(),
            execution_image_digest.clone(),
            execution_policy_revision.clone(),
            timeout_seconds,
        )?;
        let mut job = Self::new(
            source,
            preparer_image_digest,
            policy_revision,
            timeout_seconds,
        )?;
        job.revision = 2;
        job.language = language;
        job.platform = Some(platform);
        job.execution_image_digest = Some(execution_image_digest);
        job.execution_policy_revision = Some(execution_policy_revision);
        job.to_transport()?;
        Ok(job)
    }
    #[must_use]
    pub fn language(&self) -> Language {
        self.language
    }
    #[must_use]
    pub fn platform(&self) -> Option<&NativePlatform> {
        self.platform.as_ref()
    }
    #[must_use]
    pub fn native(&self) -> bool {
        self.revision == 2
    }
    #[must_use]
    pub fn matches_bundle(&self, bundle: &DependencyBundle) -> bool {
        match (self.platform.as_ref(), bundle.native()) {
            (None, None) => {
                if self.revision == 3 {
                    bundle.is_skill_wheels()
                } else {
                    self.language == Language::Python && !bundle.is_skill_wheels()
                }
            }
            (Some(_), None) if self.revision == 3 => bundle.is_skill_wheels(),
            (Some(p), Some(b)) => {
                let kind_ok = if is_native_node_preparation_policy(&self.policy_revision) {
                    b.record.kind == super::native_bundle::NativeKind::Node
                        && b.record.payload["profile"]["preparation_image"].as_str()
                            == Some(self.preparer_image_digest.as_str())
                        && b.record.payload["profile"]["node_revision"]
                            .as_str()
                            .is_some_and(super::node_dependency_bundle::is_node_26_revision)
                } else if matches!(self.language, Language::JavaScript | Language::TypeScript) {
                    b.record.kind == super::native_bundle::NativeKind::Deno
                } else {
                    b.record.kind == super::native_bundle::NativeKind::Cargo
                        && b.record.payload["profile"]["preparation_image"].as_str()
                            == Some(self.preparer_image_digest.as_str())
                        && b.record.payload["profile"]["rust_revision"]
                            .as_str()
                            .is_some_and(super::cargo_dependency_bundle::current_rust_revision)
                };
                *p == b.record.platform
                    && self.language == b.record.language
                    && kind_ok
                    && self
                        .fingerprint()
                        .is_ok_and(|v| hex(&v) == b.record.preparation_sha256)
                    && hex(digest::digest(&digest::SHA256, self.source.as_bytes()).as_ref())
                        == b.record.source_sha256
                    && self.execution_image_digest.as_deref()
                        == Some(b.record.execution_image_digest.as_str())
                    && self.execution_policy_revision.as_deref()
                        == Some(b.record.execution_policy_revision.as_str())
            }
            _ => false,
        }
    }
    /// Cross-check a rev-3 job's explicit `platform` against the `platform`
    /// metadata carried inside `elitea-python-lock.json` (`bundle.json`).
    /// Returns `true` when the job has no platform pinned; fails closed when a
    /// platform is pinned and the lock omits, duplicates, or mismatches it.
    #[must_use]
    pub fn matches_bundle_platform(&self, lock_bytes: &[u8]) -> bool {
        let Some(expected) = self.platform.as_ref() else {
            return true;
        };
        self.revision == 3 && super::dependency_cache::matches_lock_platform(lock_bytes, expected)
    }
    fn apply_transport_registries(
        self,
        registries: Option<super::code_packages::Registries>,
    ) -> Result<Self, InvalidRequest> {
        let Some(registries) = registries else {
            return Ok(self);
        };
        let scoped = match self.language {
            Language::Rust => registries.for_rust(),
            Language::JavaScript | Language::TypeScript => registries.for_javascript(),
            Language::Python if self.revision == 3 && registries.has_native_python() => {
                registries.for_native_python()
            }
            Language::Python if self.revision != 3 && registries.has_python() => {
                registries.for_python()
            }
            Language::Python => return Err(InvalidRequest),
        };
        if scoped != registries || !registries.valid() {
            return Err(InvalidRequest);
        }
        Ok(Self {
            registries: Some(registries),
            ..self
        })
    }

    /// Decode strict versioned JSON and reapply constructor validation.
    ///
    /// # Errors
    /// Returns `InvalidRequest` for malformed, unknown, duplicate, or invalid fields.
    pub fn from_transport(bytes: &[u8]) -> Result<Self, InvalidRequest> {
        #[derive(Deserialize)]
        #[serde(deny_unknown_fields)]
        struct WireJob {
            revision: u8,
            language: Language,
            source: String,
            preparer_image_digest: String,
            policy_revision: String,
            timeout_seconds: u32,
            #[serde(default, deserialize_with = "platform_field")]
            platform: Option<NativePlatform>,
            #[serde(default, deserialize_with = "string_field")]
            execution_image_digest: Option<String>,
            #[serde(default, deserialize_with = "string_field")]
            execution_policy_revision: Option<String>,
            #[serde(default, deserialize_with = "packages_field")]
            packages: Option<Vec<String>>,
            #[serde(default, deserialize_with = "registries_field")]
            registries: Option<super::code_packages::Registries>,
            #[serde(default, deserialize_with = "author_lock_field")]
            author_lock: Option<BTreeMap<String, String>>,
        }
        if bytes.len() > MAX_TRANSPORT_BYTES {
            return Err(InvalidRequest);
        }
        let wire: WireJob = serde_json::from_slice(bytes).map_err(|_| InvalidRequest)?;
        let packages = wire.packages;
        let registries = wire.registries;
        let author_lock = wire.author_lock;
        let job = match (
            wire.revision,
            wire.language,
            wire.platform,
            wire.execution_image_digest,
            wire.execution_policy_revision,
        ) {
            (1, Language::Python, None, None, None) => Self::new(
                wire.source,
                wire.preparer_image_digest,
                wire.policy_revision,
                wire.timeout_seconds,
            ),
            (3, Language::Python, None, None, None) => Self::new_skill_python(
                wire.source,
                wire.preparer_image_digest,
                wire.policy_revision,
                wire.timeout_seconds,
            ),
            (3, Language::Python, Some(platform), None, None) => Self::new_skill_python(
                wire.source,
                wire.preparer_image_digest,
                wire.policy_revision,
                wire.timeout_seconds,
            )
            .and_then(|job| job.with_platform(platform)),
            (2, language, Some(platform), Some(image), Some(policy)) => Self::new_native(
                language,
                wire.source,
                wire.preparer_image_digest,
                wire.policy_revision,
                wire.timeout_seconds,
                platform,
                image,
                policy,
            ),
            _ => Err(InvalidRequest),
        }?;
        let job = job.apply_transport_registries(registries)?;
        let Some(entries) = packages else {
            return job.with_author_lock(author_lock.as_ref());
        };
        // Reparse, so only a canonical list in its sorted form decodes.
        let policy = super::code_packages::CodePackagePolicy::from_proto(Some(
            &crate::protocol::elitea::runtime::v1::WorkerCodePackagesV1 {
                mode: crate::protocol::elitea::runtime::v1::WorkerCodePackagesModeV1::Allowlist
                    .into(),
                allow: entries.clone(),
                ..Default::default()
            },
        ))
        .map_err(|_| InvalidRequest)?;
        if policy.canonical_entries().as_ref() != Some(&entries) {
            return Err(InvalidRequest);
        }
        job.with_packages(&policy)?
            .with_author_lock(author_lock.as_ref())
    }

    /// Serialize the bounded preparation request without execution state.
    ///
    /// # Errors
    /// Returns `InvalidRequest` if serialization exceeds the transport limit.
    pub fn to_transport(&self) -> Result<Vec<u8>, InvalidRequest> {
        let bytes = serde_json::to_vec(self).map_err(|_| InvalidRequest)?;
        if bytes.len() > MAX_TRANSPORT_BYTES {
            return Err(InvalidRequest);
        }
        Ok(bytes)
    }

    /// Bind Main authority to the complete immutable preparation request.
    /// The preparation domain cannot identify an execution request.
    ///
    /// # Errors
    /// Returns `InvalidRequest` if bounded serialization fails.
    pub fn fingerprint(&self) -> Result<[u8; 32], InvalidRequest> {
        let bytes = self.to_transport()?;
        let mut hash = digest::Context::new(&digest::SHA256);
        hash.update(b"elitea.sandbox.preparation-job.v1\0");
        hash.update(&(bytes.len() as u64).to_be_bytes());
        hash.update(&bytes);
        let mut fingerprint = [0; 32];
        fingerprint.copy_from_slice(hash.finish().as_ref());
        Ok(fingerprint)
    }
}

/// The supervisor failure code of a preparation the preparer refused
/// because a package is outside the Code package allowlist (#3667).
pub const PREPARATION_PACKAGE_NOT_ALLOWED: &str = "sandbox.preparation_package_not_allowed";
/// The supervisor failure code of a preparation the preparer refused
/// because a resolved package differs from the node author's lock (#3667).
pub const PREPARATION_LOCK_MISMATCH: &str = "sandbox.preparation_lock_mismatch";

/// The longest failure marker line a preparer writes.
const MAX_FAILURE_MARKER_BYTES: usize = 512;

/// The typed refusal a failed preparer reported, as a supervisor failure
/// code, or `None` (#3667). The image-owned preparers end a failed job with
/// one JSON failure marker as the last line of their output: the Deno jobs
/// on stderr (`{"revision":..,"status":"failed","error":"<code>"}`), the
/// Cargo preparer on stdout (`{"revision":1,"status":"failed","code":"<code>",..}`).
/// Only the closed set `package_not_allowed` and `author_lock_mismatch`
/// passes through; any other text, code or shape is `None`, so the job
/// keeps the generic `sandbox.preparation_failed`. `receipt` is the
/// runner envelope, the same bytes from Docker and Kubernetes.
///
/// The marker is read from the job's output, not from a separate channel:
/// output that ends in a well-formed marker line could choose between the
/// two refusal messages instead of the generic one. Preparation runs no
/// package or user code, and the result is at most one of two fixed,
/// registered sentences, never output text, so this is accepted.
#[must_use]
pub fn preparer_failure(receipt: &[u8]) -> Option<&'static str> {
    let envelope: serde_json::Value = serde_json::from_slice(receipt).ok()?;
    if envelope.get("status")?.as_str()? != "failed" {
        return None;
    }
    ["stderr", "stdout"].into_iter().find_map(|stream| {
        let text = envelope.get(stream)?.as_str()?;
        let line = text.trim_end_matches(['\n', '\r']).rsplit('\n').next()?;
        if line.len() > MAX_FAILURE_MARKER_BYTES {
            return None;
        }
        let marker: serde_json::Map<String, serde_json::Value> = serde_json::from_str(line).ok()?;
        if marker.get("status")?.as_str()? != "failed" {
            return None;
        }
        let code = marker
            .get("error")
            .or_else(|| marker.get("code"))?
            .as_str()?;
        match code {
            "package_not_allowed" => Some(PREPARATION_PACKAGE_NOT_ALLOWED),
            "author_lock_mismatch" => Some(PREPARATION_LOCK_MISMATCH),
            _ => None,
        }
    })
}

/// Derive stable preparation identity from the original graph Code activation.
/// Worker replacement and grant renewal do not change this identity.
#[must_use]
pub fn preparation_activation(code_activation: &[u8; 32]) -> [u8; 32] {
    let mut hash = digest::Context::new(&digest::SHA256);
    hash.update(b"elitea.graph.code.preparation-activation.v1\0");
    hash.update(&(code_activation.len() as u64).to_be_bytes());
    hash.update(code_activation);
    let mut activation = [0; 32];
    activation.copy_from_slice(hash.finish().as_ref());
    activation
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fmt::Write as _;

    fn job() -> PreparationJob {
        PreparationJob::new(
            "print(42)".into(),
            format!("sha256:{}", "a".repeat(64)),
            "python-v1".into(),
            30,
        )
        .unwrap()
    }

    fn hex(bytes: &[u8]) -> String {
        bytes.iter().fold(String::new(), |mut output, byte| {
            write!(output, "{byte:02x}").unwrap();
            output
        })
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[test]
    fn manifest_uses_the_image_lock_for_cached_only_preparation() {
        use adk_sandbox::workspace::ManifestEntry;

        let image_cache = include_str!("../../../elitea-code-runner/Containerfile")
            .lines()
            .find(|line| line.contains("deno cache --frozen"))
            .expect("runner image must cache its pinned preparation dependencies");
        let image_lock = image_cache
            .split_ascii_whitespace()
            .find(|argument| argument.starts_with("--lock="))
            .expect("runner image must select its dependency lock");
        let manifest = job().manifest().unwrap();
        let runner = manifest
            .entries
            .iter()
            .find_map(|entry| match entry {
                ManifestEntry::File { path, content } if path == ".elitea-job.json" => {
                    Some(serde_json::from_slice::<serde_json::Value>(content).unwrap())
                }
                _ => None,
            })
            .expect("preparation manifest must contain the trusted runner request");
        let argv: Vec<&str> = runner["argv"]
            .as_array()
            .unwrap()
            .iter()
            .map(|argument| argument.as_str().unwrap())
            .collect();
        assert_eq!(argv[0], "/usr/local/bin/deno");
        assert_eq!(argv[1], "run");
        assert_eq!(
            argv.iter()
                .filter(|argument| **argument == image_lock)
                .count(),
            1
        );
        for restriction in [
            "--no-config",
            "--frozen",
            "--cached-only",
            "--no-prompt",
            "--deny-run",
            "--deny-ffi",
        ] {
            assert!(argv.contains(&restriction), "missing {restriction}");
        }
        assert_eq!(runner["timeout_seconds"], 30);
        assert_eq!(
            argv.last(),
            Some(&"/opt/elitea-code/python_preparation_job.mjs")
        );
    }

    #[test]
    fn transport_roundtrip_has_stable_preparation_identity() {
        let original = job();
        let bytes = original.to_transport().unwrap();
        let expected = format!(
            r#"{{"revision":1,"language":"python","source":"print(42)","preparer_image_digest":"sha256:{}","policy_revision":"python-v1","timeout_seconds":30}}"#,
            "a".repeat(64)
        );
        assert_eq!(bytes, expected.as_bytes());
        let decoded = PreparationJob::from_transport(&bytes).unwrap();
        assert_eq!(decoded.to_transport().unwrap(), bytes);
        assert_eq!(
            decoded.fingerprint().unwrap(),
            original.fingerprint().unwrap()
        );
        assert_eq!(
            hex(&original.fingerprint().unwrap()),
            "7b2089599c4d49bc6d286dadad08944ad78384b873d43776d5f81421ae78dbb0"
        );
        let execution = PreparedJob::new(
            Language::Python,
            "print(42)".into(),
            BTreeMap::new(),
            format!("sha256:{}", "a".repeat(64)),
            "python-v1".into(),
            30,
        )
        .unwrap();
        assert_ne!(
            original.fingerprint().unwrap(),
            execution.fingerprint().unwrap()
        );
        assert!(PreparedJob::from_transport(&bytes).is_err());
        assert!(PreparationJob::from_transport(&execution.to_transport().unwrap()).is_err());
        let source = "text = r\"first\\nsecond\"\nprint(text)\n";
        let literal = PreparationJob::new(
            source.into(),
            format!("sha256:{}", "a".repeat(64)),
            "python-v1".into(),
            30,
        )
        .unwrap();
        let wire: serde_json::Value =
            serde_json::from_slice(&literal.to_transport().unwrap()).unwrap();
        assert_eq!(wire["source"], source);
        let reordered =
            PreparationJob::from_transport(&serde_json::to_vec(&wire).unwrap()).unwrap();
        assert_eq!(
            literal.fingerprint().unwrap(),
            reordered.fingerprint().unwrap()
        );
    }

    #[test]
    fn transport_rejects_execution_material_and_invalid_schema() {
        let bytes = job().to_transport().unwrap();
        for (field, value) in [
            ("revision", serde_json::json!(0)),
            ("revision", serde_json::json!(2)),
            ("language", serde_json::json!("javascript")),
            ("language", serde_json::json!("typescript")),
            ("language", serde_json::json!("rust")),
            ("language", serde_json::json!("shell")),
            ("source", serde_json::json!(null)),
            ("source", serde_json::json!("")),
            ("input", serde_json::json!({})),
            ("argv", serde_json::json!(["python", "-c", "pass"])),
            ("packages", serde_json::json!(["humanize"])),
            ("registries", serde_json::json!({})),
            ("root", serde_json::json!("b".repeat(64))),
            (
                "dependency_bundle_sha256",
                serde_json::json!("b".repeat(64)),
            ),
            ("extra", serde_json::json!(true)),
        ] {
            let mut wire: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
            wire[field] = value;
            assert!(PreparationJob::from_transport(&serde_json::to_vec(&wire).unwrap()).is_err());
        }
        let wire: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
        let text = String::from_utf8(bytes).unwrap();
        for (field, value) in wire.as_object().unwrap() {
            let duplicate = text.replacen('{', &format!("{{\"{field}\":{value},"), 1);
            assert!(PreparationJob::from_transport(duplicate.as_bytes()).is_err());
        }
        assert!(PreparationJob::from_transport(&vec![b' '; MAX_TRANSPORT_BYTES + 1]).is_err());
    }

    #[test]
    fn constructor_and_transport_enforce_the_same_bounds() {
        let bytes = job().to_transport().unwrap();
        for (field, value) in [
            ("source", serde_json::json!(" ")),
            ("source", serde_json::json!("print(42)\0")),
            ("source", serde_json::json!("x".repeat(256 * 1024 + 1))),
            ("source", serde_json::json!("\u{1}".repeat(256 * 1024))),
            ("preparer_image_digest", serde_json::json!("python:latest")),
            (
                "preparer_image_digest",
                serde_json::json!(format!("sha256:{}", "A".repeat(64))),
            ),
            (
                "preparer_image_digest",
                serde_json::json!(format!("sha256:{}", "a".repeat(63))),
            ),
            ("policy_revision", serde_json::json!("")),
            ("policy_revision", serde_json::json!("x".repeat(129))),
            ("policy_revision", serde_json::json!("python v1")),
            ("timeout_seconds", serde_json::json!(0)),
            ("timeout_seconds", serde_json::json!(3601)),
        ] {
            let mut wire: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
            wire[field] = value;
            assert!(PreparationJob::from_transport(&serde_json::to_vec(&wire).unwrap()).is_err());
        }
        for timeout in [1, 3600] {
            assert!(
                PreparationJob::new(
                    "x".repeat(256 * 1024),
                    format!("sha256:{}", "a".repeat(64)),
                    "x".repeat(128),
                    timeout,
                )
                .is_ok()
            );
        }
    }

    #[test]
    fn every_preparation_field_binds_the_fingerprint() {
        let bytes = job().to_transport().unwrap();
        let fingerprint = job().fingerprint().unwrap();
        for (field, value) in [
            ("source", serde_json::json!("print(43)")),
            (
                "preparer_image_digest",
                serde_json::json!(format!("sha256:{}", "b".repeat(64))),
            ),
            ("policy_revision", serde_json::json!("python-v2")),
            ("timeout_seconds", serde_json::json!(31)),
        ] {
            let mut wire: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
            wire[field] = value;
            let changed =
                PreparationJob::from_transport(&serde_json::to_vec(&wire).unwrap()).unwrap();
            assert_ne!(changed.fingerprint().unwrap(), fingerprint);
        }
    }

    fn allowlist(entries: &[&str]) -> crate::sandbox::code_packages::CodePackagePolicy {
        use crate::protocol::elitea::runtime::v1::{
            WorkerCodePackagesModeV1, WorkerCodePackagesV1,
        };
        crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Allowlist.into(),
            allow: entries.iter().map(|e| (*e).to_owned()).collect(),
            ..Default::default()
        }))
        .unwrap()
    }

    fn native(language: Language, source: &str) -> PreparationJob {
        PreparationJob::new_native(
            language,
            source.into(),
            format!("sha256:{}", "a".repeat(64)),
            "native-prepare-v1".into(),
            30,
            NativePlatform {
                os: "linux".into(),
                arch: "amd64".into(),
                abi: "gnu".into(),
            },
            format!("sha256:{}", "b".repeat(64)),
            "native-execute-v1".into(),
        )
        .unwrap()
    }

    #[test]
    fn an_open_policy_leaves_the_request_and_its_fingerprint_unchanged() {
        let job = native(Language::JavaScript, "export default 1;");
        let before = job.fingerprint().unwrap();
        let job = job
            .with_packages(&crate::sandbox::code_packages::CodePackagePolicy::default())
            .unwrap();
        assert_eq!(job.fingerprint().unwrap(), before);
        assert!(
            !String::from_utf8(job.to_transport().unwrap())
                .unwrap()
                .contains("packages")
        );
    }

    #[test]
    fn an_allowlist_binds_the_fingerprint_and_round_trips_only_in_canonical_form() {
        let job = native(Language::Rust, "[dependencies]\nitoa = \"=1.0.18\"\n");
        let open = job.fingerprint().unwrap();
        let listed = job
            .with_packages(&allowlist(&["crates:itoa@=1.0.18", "crates:Serde"]))
            .unwrap();
        assert_ne!(listed.fingerprint().unwrap(), open);
        let bytes = listed.to_transport().unwrap();
        let text = String::from_utf8(bytes.clone()).unwrap();
        assert!(
            text.ends_with(r#","packages":["crates:itoa@=1.0.18","crates:serde"]}"#),
            "{text}"
        );
        let decoded = PreparationJob::from_transport(&bytes).unwrap();
        assert_eq!(
            decoded.fingerprint().unwrap(),
            listed.fingerprint().unwrap()
        );
        // A list that is not canonical (unsorted, unnormalised, empty or
        // malformed) does not decode.
        for packages in [
            serde_json::json!(["crates:serde", "crates:itoa@=1.0.18"]),
            serde_json::json!(["crates:Serde"]),
            serde_json::json!(["serde"]),
            serde_json::json!(null),
        ] {
            let mut wire: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
            wire["packages"] = packages.clone();
            assert!(
                PreparationJob::from_transport(&serde_json::to_vec(&wire).unwrap()).is_err(),
                "{packages}"
            );
        }
        // An empty allowlist (a governed run with no saved entries) admits
        // no package, and still prepares a node that declares none.
        let empty = native(Language::Rust, "[dependencies]\n")
            .with_packages(&allowlist(&[]))
            .unwrap();
        let bytes = empty.to_transport().unwrap();
        assert!(
            String::from_utf8(bytes.clone())
                .unwrap()
                .ends_with(r#","packages":[]}"#)
        );
        assert!(PreparationJob::from_transport(&bytes).is_ok());
    }

    /// #3492: a Python request under an allowlist carries its `packages`,
    /// binds the fingerprint, and round-trips through the transport.
    #[test]
    fn a_python_request_under_an_allowlist_round_trips_with_its_packages() {
        let open = job_python().fingerprint().unwrap();
        let listed = job_python()
            .with_packages(&allowlist(&["pypi:NumPy", "pypi:humanize@==4.9.0"]))
            .unwrap();
        assert_ne!(listed.fingerprint().unwrap(), open);
        let bytes = listed.to_transport().unwrap();
        let text = String::from_utf8(bytes.clone()).unwrap();
        assert!(
            text.ends_with(
                r#","timeout_seconds":30,"packages":["pypi:humanize@==4.9.0","pypi:numpy"]}"#
            ),
            "{text}"
        );
        let decoded = PreparationJob::from_transport(&bytes).unwrap();
        assert_eq!(decoded.language(), Language::Python);
        assert_eq!(
            decoded.fingerprint().unwrap(),
            listed.fingerprint().unwrap()
        );
        assert_eq!(decoded.to_transport().unwrap(), bytes);
    }

    #[test]
    fn skill_python_accepts_allowlist_pypi_mirror_author_lock_and_platform() {
        let skill = || {
            PreparationJob::new_skill_python(
                r#"{"requirements":["pyyaml>=6.0"]}"#.to_owned(),
                format!("sha256:{}", "a".repeat(64)),
                PYTHON_NATIVE_PREPARATION_POLICY_REVISION.to_owned(),
                60,
            )
            .unwrap()
        };
        let lock = BTreeMap::from([("pyyaml@6.0".to_owned(), "a".repeat(64))]);
        let pypi_only = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &crate::protocol::elitea::runtime::v1::WorkerCodePackagesV1 {
                mode: crate::protocol::elitea::runtime::v1::WorkerCodePackagesModeV1::Mirror.into(),
                pypi_registry: "https://pypi.mirror.example/simple/".into(),
                allow: vec!["pypi:pyyaml".into()],
                ..Default::default()
            },
        ))
        .unwrap();
        let platform = NativePlatform {
            os: "linux".into(),
            arch: "arm64".into(),
            abi: "gnu".into(),
        };
        let built = skill()
            .with_platform(platform.clone())
            .unwrap()
            .with_packages(&pypi_only)
            .unwrap()
            .with_registries(&pypi_only)
            .unwrap()
            .with_author_lock(Some(&lock))
            .unwrap();
        let decoded = PreparationJob::from_transport(&built.to_transport().unwrap()).unwrap();
        assert_eq!(decoded.fingerprint().unwrap(), built.fingerprint().unwrap());
        assert_eq!(decoded.platform(), Some(&platform));

        // Pyodide rev-1 job still fails closed when `pyodide_registry` is absent.
        assert!(job_python().with_registries(&pypi_only).is_err());

        // Rev 3 rejects `pyodide` registry in mirror object and non-Python registries.
        let base: serde_json::Value =
            serde_json::from_slice(&skill().to_transport().unwrap()).unwrap();
        for bad_reg in [
            serde_json::json!({
                "pyodide": "https://pyodide.mirror.example/",
                "pypi": "https://pypi.mirror.example/simple/",
            }),
            serde_json::json!({"npm": "https://npm.mirror.example/"}),
            serde_json::json!({"pyodide": "https://pyodide.mirror.example/"}),
        ] {
            let mut tampered = base.clone();
            tampered["registries"] = bad_reg;
            assert!(
                PreparationJob::from_transport(&serde_json::to_vec(&tampered).unwrap()).is_err()
            );
        }
    }

    #[test]
    fn skill_python_matches_bundle_and_platform() {
        let platform = NativePlatform {
            os: "linux".into(),
            arch: "arm64".into(),
            abi: "gnu".into(),
        };
        let built = PreparationJob::new_skill_python(
            r#"{"requirements":["pyyaml>=6.0"]}"#.to_owned(),
            format!("sha256:{}", "a".repeat(64)),
            PYTHON_NATIVE_PREPARATION_POLICY_REVISION.to_owned(),
            60,
        )
        .unwrap()
        .with_platform(platform)
        .unwrap();

        let wheel_files = vec![
            crate::sandbox::dependency_bundle::DependencyBundleFile {
                name: "elitea-python-lock.json".to_owned(),
                bytes: 2,
                sha256: "b".repeat(64),
            },
            crate::sandbox::dependency_bundle::DependencyBundleFile {
                name: "skill-wheels.tar".to_owned(),
                bytes: 10,
                sha256: "c".repeat(64),
            },
        ];
        let reqs = vec!["pyyaml>=6.0".to_owned()];
        let wheel_content = serde_json::to_vec(&crate::sandbox::dependency_bundle::BundleContent {
            revision: 1,
            runtime: "cpython-3.12-skill-wheels",
            requirements: &reqs,
            files: &wheel_files,
        })
        .unwrap();
        let wheel_digest = hex(digest::digest(&digest::SHA256, &wheel_content).as_ref());
        let wheel_bytes = serde_json::to_vec(&serde_json::json!({
            "revision": 1,
            "runtime": "cpython-3.12-skill-wheels",
            "requirements": reqs,
            "files": wheel_files,
            "digest": wheel_digest,
        }))
        .unwrap();
        let wheels_bundle = DependencyBundle::parse(&wheel_bytes, &wheel_digest).unwrap();
        assert!(built.matches_bundle(&wheels_bundle));
        assert!(
            built.matches_bundle_platform(
                &serde_json::to_vec(&serde_json::json!({
                    "platform": {"os": "linux", "arch": "arm64", "abi": "gnu"}
                }))
                .unwrap()
            )
        );
        assert!(
            !built.matches_bundle_platform(
                &serde_json::to_vec(&serde_json::json!({
                    "platform": {"os": "linux", "arch": "amd64", "abi": "gnu"}
                }))
                .unwrap()
            )
        );
        assert!(!built.matches_bundle_platform(br"{}"));
        assert!(
            !built.matches_bundle_platform(
                br#"{"platform":{"os":"linux","arch":"amd64","abi":"gnu"},"platform":{"os":"linux","arch":"arm64","abi":"gnu"}}"#
            )
        );
        assert!(!built.matches_bundle_platform(
            br#"{"platform":null,"platform":{"os":"linux","arch":"arm64","abi":"gnu"}}"#
        ));

        let pyodide_files = vec![crate::sandbox::dependency_bundle::DependencyBundleFile {
            name: "elitea-python-lock.json".to_owned(),
            bytes: 2,
            sha256: "b".repeat(64),
        }];
        let pyodide_content =
            serde_json::to_vec(&crate::sandbox::dependency_bundle::BundleContent {
                revision: 1,
                runtime: "pyodide-0.29.0",
                requirements: &reqs,
                files: &pyodide_files,
            })
            .unwrap();
        let pyodide_digest = hex(digest::digest(&digest::SHA256, &pyodide_content).as_ref());
        let pyodide_bytes = serde_json::to_vec(&serde_json::json!({
            "revision": 1,
            "runtime": "pyodide-0.29.0",
            "requirements": reqs,
            "files": pyodide_files,
            "digest": pyodide_digest,
        }))
        .unwrap();
        let pyodide_bundle = DependencyBundle::parse(&pyodide_bytes, &pyodide_digest).unwrap();
        assert!(!built.matches_bundle(&pyodide_bundle));
    }

    #[test]
    fn canonical_dependency_spec_normalizes_and_excludes_source_and_timeout() {
        let pypi_only = crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(
            &crate::protocol::elitea::runtime::v1::WorkerCodePackagesV1 {
                mode: crate::protocol::elitea::runtime::v1::WorkerCodePackagesModeV1::Mirror.into(),
                pypi_registry: "https://pypi.mirror.example/simple/".into(),
                allow: vec!["pypi:pyyaml".into()],
                ..Default::default()
            },
        ))
        .unwrap();
        let platform = NativePlatform {
            os: "linux".into(),
            arch: "arm64".into(),
            abi: "gnu".into(),
        };
        let k1 = canonical_dependency_spec(
            Language::Python,
            "cpython-3.12-skill-wheels",
            PYTHON_NATIVE_PREPARATION_POLICY_REVISION,
            Some(&platform),
            pypi_only.mirrors(),
            &["PyYAML == 6.0.2", "numpy>=2.0"],
        )
        .unwrap();
        let k2 = canonical_dependency_spec(
            Language::Python,
            "cpython-3.12-skill-wheels",
            PYTHON_NATIVE_PREPARATION_POLICY_REVISION,
            Some(&platform),
            pypi_only.mirrors(),
            &["numpy>=2.0", "pyyaml==6.0.2", "pyyaml==6.0.2"],
        )
        .unwrap();
        assert_eq!(k1, k2);
        let k_other_platform = canonical_dependency_spec(
            Language::Python,
            "cpython-3.12-skill-wheels",
            PYTHON_NATIVE_PREPARATION_POLICY_REVISION,
            Some(&NativePlatform {
                os: "linux".into(),
                arch: "amd64".into(),
                abi: "gnu".into(),
            }),
            pypi_only.mirrors(),
            &["numpy>=2.0", "pyyaml==6.0.2"],
        )
        .unwrap();
        assert_ne!(k1, k_other_platform);
        let k_js = canonical_dependency_spec(
            Language::JavaScript,
            "deno-2.5.4",
            "javascript-preparation-v1",
            None,
            None,
            &["npm:is-number@^7.0.0", "jsr:@std/path@1.0.0"],
        )
        .unwrap();
        let k_rust = canonical_dependency_spec(
            Language::Rust,
            "cargo-1.99",
            "rust-preparation-v1",
            None,
            None,
            &["[dependencies]\nitoa = \"=1.0.18\"\nserde = \"1\"\n"],
        )
        .unwrap();
        let k_rust_reordered = canonical_dependency_spec(
            Language::Rust,
            "cargo-1.99",
            "rust-preparation-v1",
            None,
            None,
            &["[dependencies]\nserde = \"1\"\nitoa = \"=1.0.18\"\n"],
        )
        .unwrap();
        assert_ne!(k_js, k_rust);
        assert_eq!(k_rust, k_rust_reordered);
    }

    #[test]
    fn canonical_dependency_spec_normalizes_cargo_features() {
        let k_rust_feat_a = canonical_dependency_spec(
            Language::Rust,
            "cargo-1.99",
            "rust-preparation-v1",
            None,
            None,
            &["[dependencies]\nserde = { version = \"1\", features = [\"derive\", \"rc\"] }\n"],
        )
        .unwrap();
        let k_rust_feat_a_reordered = canonical_dependency_spec(
            Language::Rust,
            "cargo-1.99",
            "rust-preparation-v1",
            None,
            None,
            &["[dependencies]\nserde = { features = [\"rc\", \"derive\", \"rc\"], version = \"1\" }\n"],
        )
        .unwrap();
        let k_rust_feat_b = canonical_dependency_spec(
            Language::Rust,
            "cargo-1.99",
            "rust-preparation-v1",
            None,
            None,
            &["[dependencies]\nserde = { version = \"1\", features = [\"derive\"] }\n"],
        )
        .unwrap();
        let k_rust_no_default = canonical_dependency_spec(
            Language::Rust,
            "cargo-1.99",
            "rust-preparation-v1",
            None,
            None,
            &["[dependencies]\nserde = { version = \"1\", default-features = false, features = [\"derive\"] }\n"],
        )
        .unwrap();
        assert_eq!(k_rust_feat_a, k_rust_feat_a_reordered);
        assert_ne!(k_rust_feat_a, k_rust_feat_b);
        assert_ne!(k_rust_feat_b, k_rust_no_default);
    }

    /// #3493: the author lock is part of the request bytes, so of the
    /// preparation fingerprint, and it serializes after `packages`.
    #[test]
    fn the_author_lock_is_part_of_the_preparation_fingerprint() {
        let lock = |value: &str| {
            BTreeMap::from([
                ("is-number@7.0.0".to_owned(), value.to_owned()),
                (
                    "https://jsr.io/@std/path/1.0.8/mod.ts".to_owned(),
                    "a".repeat(64),
                ),
            ])
        };
        let job = native(Language::TypeScript, "export default 1;");
        let none = job.fingerprint().unwrap();
        let job = job.with_author_lock(None).unwrap();
        assert_eq!(job.fingerprint().unwrap(), none);
        let locked = native(Language::TypeScript, "export default 1;")
            .with_packages(&allowlist(&["npm:is-number"]))
            .unwrap()
            .with_author_lock(Some(&lock("sha512-one")))
            .unwrap();
        let other = native(Language::TypeScript, "export default 1;")
            .with_packages(&allowlist(&["npm:is-number"]))
            .unwrap()
            .with_author_lock(Some(&lock("sha512-two")))
            .unwrap();
        assert_ne!(locked.fingerprint().unwrap(), none);
        assert_ne!(locked.fingerprint().unwrap(), other.fingerprint().unwrap());
        let bytes = locked.to_transport().unwrap();
        let text = String::from_utf8(bytes.clone()).unwrap();
        assert!(
            text.ends_with(&format!(
                r#","packages":["npm:is-number"],"author_lock":{{"https://jsr.io/@std/path/1.0.8/mod.ts":"{}","is-number@7.0.0":"sha512-one"}}}}"#,
                "a".repeat(64)
            )),
            "{text}"
        );
        let decoded = PreparationJob::from_transport(&bytes).unwrap();
        assert_eq!(
            decoded.fingerprint().unwrap(),
            locked.fingerprint().unwrap()
        );
        // A Python request carries a lock too.
        let python = job_python().with_author_lock(Some(&BTreeMap::from([(
            "numpy@2.2.5".to_owned(),
            "b".repeat(64),
        )])));
        assert!(python.is_ok());
        // Out-of-bounds locks are refused, at binding and at decoding.
        for bad in [
            BTreeMap::new(),
            BTreeMap::from([("1".to_owned(), "x".to_owned())]),
            BTreeMap::from([("left-pad".to_owned(), "x".to_owned())]),
            BTreeMap::from([("a@1".to_owned(), String::new())]),
            BTreeMap::from([("a@1".to_owned(), "x y".to_owned())]),
            BTreeMap::from([("a@1".to_owned(), "x".repeat(257))]),
        ] {
            assert!(job_python().with_author_lock(Some(&bad)).is_err());
            let mut wire: serde_json::Value =
                serde_json::from_slice(&job_python().to_transport().unwrap()).unwrap();
            wire["author_lock"] = serde_json::to_value(&bad).unwrap();
            assert!(PreparationJob::from_transport(&serde_json::to_vec(&wire).unwrap()).is_err());
        }
        // Binding twice is refused.
        assert!(
            locked
                .with_author_lock(Some(&lock("sha512-three")))
                .is_err()
        );
    }

    fn job_python() -> PreparationJob {
        job()
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[test]
    fn the_javascript_argv_has_no_bare_allow_env() {
        use adk_sandbox::workspace::ManifestEntry;
        let manifest = native(Language::TypeScript, "export default 1;")
            .manifest()
            .unwrap();
        let runner = manifest
            .entries
            .iter()
            .find_map(|entry| match entry {
                ManifestEntry::File { path, content } if path == ".elitea-job.json" => {
                    Some(serde_json::from_slice::<serde_json::Value>(content).unwrap())
                }
                _ => None,
            })
            .unwrap();
        let argv: Vec<&str> = runner["argv"]
            .as_array()
            .unwrap()
            .iter()
            .map(|a| a.as_str().unwrap())
            .collect();
        assert!(!argv.contains(&"--allow-env"), "{argv:?}");
        assert!(
            !argv.iter().any(|a| a.starts_with("--allow-env")),
            "{argv:?}"
        );
        assert!(argv.contains(&"--deny-env"), "{argv:?}");
    }

    fn mirror(
        npm: &str,
        jsr: &str,
        crates: &str,
        entries: &[&str],
    ) -> crate::sandbox::code_packages::CodePackagePolicy {
        use crate::protocol::elitea::runtime::v1::{
            WorkerCodePackagesModeV1, WorkerCodePackagesV1,
        };
        crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Mirror.into(),
            allow: entries.iter().map(|e| (*e).to_owned()).collect(),
            npm_registry: npm.into(),
            jsr_registry: jsr.into(),
            crates_registry: crates.into(),
            ..Default::default()
        }))
        .unwrap()
    }

    fn python_mirror(
        pyodide: &str,
        pypi: &str,
        entries: &[&str],
    ) -> crate::sandbox::code_packages::CodePackagePolicy {
        use crate::protocol::elitea::runtime::v1::{
            WorkerCodePackagesModeV1, WorkerCodePackagesV1,
        };
        crate::sandbox::code_packages::CodePackagePolicy::from_proto(Some(&WorkerCodePackagesV1 {
            mode: WorkerCodePackagesModeV1::Mirror.into(),
            allow: entries.iter().map(|e| (*e).to_owned()).collect(),
            npm_registry: "https://npm.mirror.example/".into(),
            pyodide_registry: pyodide.into(),
            pypi_registry: pypi.into(),
            ..Default::default()
        }))
        .unwrap()
    }

    /// #3666: `mirror` mode replaces the Python registry hosts in the
    /// argv: the Pyodide distribution and `PyPI` mirror hosts, and only them.
    #[cfg(feature = "sandbox-supervisor")]
    #[test]
    fn mirror_mode_replaces_the_python_registry_hosts_in_the_argv() {
        let public = runner_argv(&job_python());
        assert!(
            public.contains(
                &"--allow-net=cdn.jsdelivr.net,pypi.org,files.pythonhosted.org".to_owned()
            ),
            "{public:?}"
        );
        let policy = python_mirror(
            "https://pyodide.mirror.example/pyodide/v0.29.0/full/",
            "https://pypi.mirror.example/simple/",
            &["pypi:humanize"],
        );
        let job = job_python()
            .with_packages(&policy)
            .and_then(|job| job.with_registries(&policy))
            .unwrap();
        let argv = runner_argv(&job);
        let network: Vec<&String> = argv.iter().filter(|a| a.contains("-net")).collect();
        assert_eq!(
            network,
            [&"--allow-net=pyodide.mirror.example,pypi.mirror.example".to_owned()]
        );
        for public_host in [
            "cdn.jsdelivr.net",
            "pypi.org",
            "files.pythonhosted.org",
            "npm.mirror.example",
        ] {
            assert!(!argv.iter().any(|a| a.contains(public_host)), "{argv:?}");
        }
        // One mirror host for both: named once.
        let shared = python_mirror(
            "https://mirror.example/pyodide/",
            "https://mirror.example/pypi/simple/",
            &[],
        );
        let job = job_python().with_registries(&shared).unwrap();
        assert!(runner_argv(&job).contains(&"--allow-net=mirror.example".to_owned()));
    }

    /// #3666: the Python mirrors bind the fingerprint, follow `packages`,
    /// round trip, and are the only registries of a Python request.
    #[test]
    fn python_mirrors_bind_the_fingerprint_and_round_trip() {
        let policy = python_mirror(
            "https://pyodide.mirror.example/",
            "https://pypi.mirror.example/simple/",
            &["pypi:humanize"],
        );
        let open = job_python().fingerprint().unwrap();
        let mirrored = job_python()
            .with_packages(&policy)
            .and_then(|job| job.with_registries(&policy))
            .unwrap();
        assert_ne!(mirrored.fingerprint().unwrap(), open);
        let bytes = mirrored.to_transport().unwrap();
        let text = String::from_utf8(bytes.clone()).unwrap();
        assert!(
            text.ends_with(
                r#","packages":["pypi:humanize"],"registries":{"pyodide":"https://pyodide.mirror.example/","pypi":"https://pypi.mirror.example/simple/"}}"#
            ),
            "{text}"
        );
        let decoded = PreparationJob::from_transport(&bytes).unwrap();
        assert_eq!(
            decoded.fingerprint().unwrap(),
            mirrored.fingerprint().unwrap()
        );
        // A JavaScript request of the same run carries only its own mirrors.
        let js = native(Language::JavaScript, "export default 1;")
            .with_registries(&policy)
            .unwrap();
        let text = String::from_utf8(js.to_transport().unwrap()).unwrap();
        assert!(
            text.ends_with(r#","registries":{"npm":"https://npm.mirror.example/"}}"#),
            "{text}"
        );
        for registries in [
            serde_json::json!({}),
            serde_json::json!({"pypi":"https://pypi.mirror.example/simple/"}),
            serde_json::json!({"pyodide":"https://pyodide.mirror.example/"}),
            serde_json::json!({"pyodide":"https://pyodide.mirror.example/","pypi":"http://pypi.mirror.example/"}),
            serde_json::json!({"pyodide":"https://pyodide.mirror.example/","pypi":"https://pypi.mirror.example/simple/","npm":"https://npm.mirror.example/"}),
        ] {
            let mut wire: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
            wire["registries"] = registries.clone();
            assert!(
                PreparationJob::from_transport(&serde_json::to_vec(&wire).unwrap()).is_err(),
                "{registries}"
            );
        }
        // Mirror mode without the Python mirrors refuses a Python request:
        // no public grant is left for the mirror NetworkPolicy to block.
        let npm_only = mirror("https://npm.mirror.example/", "", "", &[]);
        assert!(job_python().with_registries(&npm_only).is_err());
    }

    #[cfg(feature = "sandbox-supervisor")]
    fn runner_argv(job: &PreparationJob) -> Vec<String> {
        use adk_sandbox::workspace::ManifestEntry;
        let manifest = job.manifest().unwrap();
        let runner = manifest
            .entries
            .iter()
            .find_map(|entry| match entry {
                ManifestEntry::File { path, content } if path == ".elitea-job.json" => {
                    Some(serde_json::from_slice::<serde_json::Value>(content).unwrap())
                }
                _ => None,
            })
            .unwrap();
        runner["argv"]
            .as_array()
            .unwrap()
            .iter()
            .map(|a| a.as_str().unwrap().to_owned())
            .collect()
    }

    /// #3490: `mirror` mode replaces the public registry hosts in the
    /// JavaScript preparation argv with the mirror hosts, and only them.
    #[cfg(feature = "sandbox-supervisor")]
    #[test]
    fn mirror_mode_replaces_the_registry_hosts_in_the_argv() {
        let public = runner_argv(&native(Language::JavaScript, "export default 1;"));
        assert!(public.contains(&"--allow-net=jsr.io,registry.npmjs.org".to_owned()));
        let policy = mirror(
            "https://npm.mirror.example/repository/npm/",
            "https://jsr.mirror.example/",
            "sparse+https://crates.mirror.example/index/",
            &[],
        );
        let job = native(Language::TypeScript, "export default 1;")
            .with_packages(&policy)
            .and_then(|job| job.with_registries(&policy))
            .unwrap();
        let argv = runner_argv(&job);
        let network: Vec<&String> = argv.iter().filter(|a| a.contains("-net")).collect();
        assert_eq!(
            network,
            [&"--allow-net=jsr.mirror.example,npm.mirror.example".to_owned()]
        );
        assert!(
            !argv
                .iter()
                .any(|a| a.contains("registry.npmjs.org") || a.contains("jsr.io")),
            "{argv:?}"
        );
        // One mirror host for both: named once.
        let shared = mirror(
            "https://mirror.example/npm/",
            "https://mirror.example/jsr/",
            "",
            &[],
        );
        let job = native(Language::JavaScript, "export default 1;")
            .with_registries(&shared)
            .unwrap();
        assert!(runner_argv(&job).contains(&"--allow-net=mirror.example".to_owned()));
        // Mirror mode without an npm or JSR mirror: no network at all.
        let crates_only = mirror("", "", "sparse+https://crates.mirror.example/", &[]);
        let job = native(Language::JavaScript, "export default 1;")
            .with_registries(&crates_only)
            .unwrap();
        let argv = runner_argv(&job);
        assert!(argv.contains(&"--deny-net".to_owned()), "{argv:?}");
        assert!(
            !argv.iter().any(|a| a.starts_with("--allow-net")),
            "{argv:?}"
        );
    }

    #[test]
    fn mirror_registries_bind_the_fingerprint_per_language_and_round_trip() {
        let policy = mirror(
            "https://npm.mirror.example/",
            "",
            "sparse+https://crates.mirror.example/index/",
            &["crates:itoa"],
        );
        let rust = native(Language::Rust, "[dependencies]\nitoa = \"=1.0.18\"\n");
        let open = rust.fingerprint().unwrap();
        let mirrored = rust
            .with_packages(&policy)
            .and_then(|job| job.with_registries(&policy))
            .unwrap();
        assert_ne!(mirrored.fingerprint().unwrap(), open);
        let bytes = mirrored.to_transport().unwrap();
        let text = String::from_utf8(bytes.clone()).unwrap();
        // `registries` follows `packages`; a Rust request carries only the
        // crates mirror.
        assert!(
            text.ends_with(
                r#","packages":["crates:itoa"],"registries":{"crates":"sparse+https://crates.mirror.example/index/"}}"#
            ),
            "{text}"
        );
        let decoded = PreparationJob::from_transport(&bytes).unwrap();
        assert_eq!(
            decoded.fingerprint().unwrap(),
            mirrored.fingerprint().unwrap()
        );
        // A JavaScript request carries only the npm and JSR mirrors, so a
        // crates mirror change does not re-prepare it.
        let js = native(Language::JavaScript, "export default 1;")
            .with_registries(&policy)
            .unwrap();
        let text = String::from_utf8(js.to_transport().unwrap()).unwrap();
        assert!(
            text.ends_with(r#","registries":{"npm":"https://npm.mirror.example/"}}"#),
            "{text}"
        );
        // Another language's registry, a malformed URL or an unknown key
        // does not decode.
        for registries in [
            serde_json::json!({"npm":"https://npm.mirror.example/"}),
            serde_json::json!({"crates":"https://crates.mirror.example/"}),
            serde_json::json!({"crates":"sparse+http://crates.mirror.example/"}),
            serde_json::json!({"crates":"sparse+https://crates.mirror.example/","pypi":"x"}),
            serde_json::json!(null),
        ] {
            let mut wire: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
            wire["registries"] = registries.clone();
            assert!(
                PreparationJob::from_transport(&serde_json::to_vec(&wire).unwrap()).is_err(),
                "{registries}"
            );
        }
        // No Python mirror in this policy: a Python request is refused.
        assert!(job_python().with_registries(&policy).is_err());
        // Any other mode leaves the request unchanged.
        let before = native(Language::Rust, "[dependencies]\n");
        let fingerprint = before.fingerprint().unwrap();
        let after = before
            .with_registries(&allowlist(&["crates:itoa"]))
            .unwrap();
        assert_eq!(after.fingerprint().unwrap(), fingerprint);
    }

    /// The runner envelope a preparation container leaves: on Docker the
    /// container log line, on Kubernetes the `code` container's log.
    fn envelope(status: &str, stdout: &str, stderr: &str) -> Vec<u8> {
        serde_json::to_vec(&serde_json::json!({
            "revision": 1, "status": status, "exit_code": 1,
            "stdout": stdout, "stderr": stderr,
        }))
        .unwrap()
    }

    /// #3667: the closed set of preparer refusals passes through the
    /// supervisor from each preparer's failure marker (the Deno jobs on
    /// stderr, the Cargo preparer on stdout); any other text does not.
    #[test]
    fn preparer_refusals_pass_through_as_a_closed_set() {
        let python =
            |code: &str| format!("{{\"revision\":1,\"status\":\"failed\",\"error\":\"{code}\"}}\n");
        let javascript =
            |code: &str| format!("{{\"revision\":2,\"status\":\"failed\",\"error\":\"{code}\"}}\n");
        let cargo = |code: &str| {
            format!(
                "{{\"revision\":1,\"status\":\"failed\",\"code\":\"{code}\",\"diagnostic\":\"x\",\"record_sha256\":null,\"archive_sha256\":null}}\n"
            )
        };
        for (code, expected) in [
            ("package_not_allowed", PREPARATION_PACKAGE_NOT_ALLOWED),
            ("author_lock_mismatch", PREPARATION_LOCK_MISMATCH),
        ] {
            assert_eq!(
                preparer_failure(&envelope("failed", "", &python(code))),
                Some(expected)
            );
            assert_eq!(
                preparer_failure(&envelope(
                    "failed",
                    "",
                    &format!("warning\n{}", javascript(code))
                )),
                Some(expected)
            );
            assert_eq!(
                preparer_failure(&envelope("failed", &cargo(code), "")),
                Some(expected)
            );
        }
        for (stdout, stderr) in [
            // Codes outside the set, and other text.
            (String::new(), python("preparation_failed")),
            (String::new(), javascript("native_preparation_failed")),
            (cargo("integrity_mismatch"), String::new()),
            (cargo("invalid_declaration"), String::new()),
            (String::new(), "package_not_allowed\n".to_owned()),
            (
                String::new(),
                "A declared package is outside the Code package allowlist".to_owned(),
            ),
            // The marker is the last line only.
            (
                String::new(),
                format!("{}trailing text\n", python("package_not_allowed")),
            ),
            // A marker that does not say failed.
            (
                String::new(),
                "{\"revision\":1,\"status\":\"resolved\",\"error\":\"package_not_allowed\"}"
                    .to_owned(),
            ),
            // A code with any other spelling.
            (String::new(), python("Package_Not_Allowed")),
            (String::new(), python("package_not_allowed ")),
            // An overlong line.
            (
                String::new(),
                format!(
                    "{{\"revision\":1,\"status\":\"failed\",\"error\":\"package_not_allowed\",\"pad\":\"{}\"}}",
                    "x".repeat(MAX_FAILURE_MARKER_BYTES)
                ),
            ),
        ] {
            assert_eq!(
                preparer_failure(&envelope("failed", &stdout, &stderr)),
                None,
                "{stdout:?} {stderr:?}"
            );
        }
        // Only a failed program's envelope: not a completed, timed-out or
        // memory-limited one, and not a malformed envelope.
        for status in ["completed", "timeout", "memory_limit", "output_limit"] {
            assert_eq!(
                preparer_failure(&envelope(status, "", &python("package_not_allowed"))),
                None
            );
        }
        assert_eq!(preparer_failure(b"not-json"), None);
        // Kubernetes synthesizes a receipt from Pod state when the runner
        // never wrote one: no preparer output, so no typed code.
        let synthesized = crate::sandbox::runtime_loss::envelope("failed", Some(1)).unwrap();
        assert_eq!(preparer_failure(&synthesized), None);
    }

    #[test]
    fn preparation_activation_is_stable_and_separate_from_execution() {
        let code_activation = [7; 32];
        let prepared = preparation_activation(&code_activation);
        assert_eq!(prepared, preparation_activation(&code_activation));
        assert_ne!(prepared, code_activation);
        assert_ne!(prepared, preparation_activation(&[8; 32]));
        assert_eq!(
            hex(&prepared),
            "ed5b8382186f15a8104e2f09c549fc09f147ea2aa2507ecd673ff616a7b5e093"
        );
    }
}

fn platform_field<'de, D: serde::Deserializer<'de>>(
    d: D,
) -> Result<Option<NativePlatform>, D::Error> {
    NativePlatform::deserialize(d).map(Some)
}
fn string_field<'de, D: serde::Deserializer<'de>>(d: D) -> Result<Option<String>, D::Error> {
    String::deserialize(d).map(Some)
}
fn packages_field<'de, D: serde::Deserializer<'de>>(d: D) -> Result<Option<Vec<String>>, D::Error> {
    Vec::<String>::deserialize(d).map(Some)
}
fn author_lock_field<'de, D: serde::Deserializer<'de>>(
    d: D,
) -> Result<Option<BTreeMap<String, String>>, D::Error> {
    BTreeMap::<String, String>::deserialize(d).map(Some)
}

/// The author lock bound (#3493), the same as the node declaration's: 1 to
/// 2048 entries; a key is `<name>@<version>` or an `https://` module URL of
/// at most 512 bytes, a value an integrity text of 1 to 256 printable ASCII
/// bytes.
pub(crate) const MAX_AUTHOR_LOCK_ENTRIES: usize = 2048;
#[must_use]
pub(crate) fn author_lock_shape(lock: &BTreeMap<String, String>) -> bool {
    !lock.is_empty()
        && lock.len() <= MAX_AUTHOR_LOCK_ENTRIES
        && lock.iter().all(|(key, value)| {
            key.len() <= 512
                && key.bytes().all(|b| b.is_ascii_graphic())
                && (key.starts_with("https://")
                    || key.get(1..).is_some_and(|rest| rest.contains('@')))
                && !value.is_empty()
                && value.len() <= 256
                && value.bytes().all(|b| b.is_ascii_graphic())
        })
}
fn registries_field<'de, D: serde::Deserializer<'de>>(
    d: D,
) -> Result<Option<super::code_packages::Registries>, D::Error> {
    super::code_packages::Registries::deserialize(d).map(Some)
}

#[cfg(test)]
mod native_tests {
    use super::*;
    #[test]
    fn native_preparation_fixture_retains_exact_typed_request_domain() {
        let job = PreparationJob::new_native(
            Language::TypeScript,
            "export default 42;".into(),
            format!("sha256:{}", "a".repeat(64)),
            "js-preparation-v2".into(),
            30,
            NativePlatform {
                os: "linux".into(),
                arch: "arm64".into(),
                abi: "gnu".into(),
            },
            format!("sha256:{}", "b".repeat(64)),
            "js-offline-v2".into(),
        )
        .unwrap();
        assert_eq!(
            hex(&job.fingerprint().unwrap()),
            "b43355889c53e4f8019d5997effa97027a82cd63d18f151faafc6294e99c5e1d"
        );
        let raw = include_bytes!("native-deno-v2.json");
        let bundle = DependencyBundle::parse_record(raw).unwrap();
        assert!(job.matches_bundle(&bundle));
        assert!(
            PreparationJob::from_transport(&job.to_transport().unwrap())
                .unwrap()
                .matches_bundle(&bundle)
        );
        let old = PreparationJob::new(
            "print(42)".into(),
            format!("sha256:{}", "a".repeat(64)),
            "python-v1".into(),
            30,
        )
        .unwrap();
        let mut v: serde_json::Value =
            serde_json::from_slice(&old.to_transport().unwrap()).unwrap();
        v["platform"] = serde_json::Value::Null;
        assert!(PreparationJob::from_transport(&serde_json::to_vec(&v).unwrap()).is_err());
    }
}

#[cfg(test)]
pub(crate) mod frozen_lookup_tests {
    use super::*;

    pub(crate) fn fixture() -> (PreparationJob, DependencyBundle) {
        let (request, bytes, root) = fixture_with(|_| {});
        (request, DependencyBundle::parse(&bytes, &root).unwrap())
    }

    /// The fixture's request and digest-bound native metadata after `change`.
    fn fixture_with(
        change: impl FnOnce(&mut serde_json::Value),
    ) -> (PreparationJob, Vec<u8>, String) {
        let request = PreparationJob::new_native(
            Language::Rust,
            "[dependencies]\nitoa = \"=1.0.18\"\n".into(),
            format!("sha256:{}", "a".repeat(64)),
            "cargo-prepare-v1".into(),
            60,
            NativePlatform {
                os: "linux".into(),
                arch: "amd64".into(),
                abi: "gnu".into(),
            },
            format!("sha256:{}", "b".repeat(64)),
            "cargo-execute-v1".into(),
        )
        .unwrap();
        let mut native: serde_json::Value =
            serde_json::from_slice(include_bytes!("native-cargo-v2.json")).unwrap();
        let fingerprint = hex(&request.fingerprint().unwrap());
        let declaration = hex(digest::digest(&digest::SHA256, request.source.as_bytes()).as_ref());
        native["preparation_sha256"] = fingerprint.clone().into();
        native["payload"]["preparation_sha256"] = fingerprint.into();
        native["source_sha256"] = declaration.clone().into();
        native["payload"]["declaration_sha256"] = declaration.into();
        change(&mut native);
        native.as_object_mut().unwrap().remove("digest");
        let content = super::super::native_bundle::canonical(&native).unwrap();
        let root = hex(digest::digest(&digest::SHA256, &content).as_ref());
        native["digest"] = root.clone().into();
        let bytes = super::super::native_bundle::canonical(&native).unwrap();
        (request, bytes, root)
    }

    #[test]
    fn bundle_from_another_toolchain_is_a_stale_miss_not_invalid() {
        // Older (a bundle stored before the pin moved) and newer (a rolling
        // deploy's fresh bundle seen by an older worker) releases alike.
        for release in ["1.97.1", "1.100.0"] {
            let (request, bytes, root) = fixture_with(|native| {
                native["payload"]["profile"]["rust_revision"] = release.into();
            });
            // Well formed and digest-bound, so the lookup is no integrity error...
            let stale = DependencyBundle::parse(&bytes, &root).unwrap();
            // ...and it does not match, so the lookup misses and prepares again.
            assert!(!request.matches_bundle(&stale), "{release}");
        }
        for release in ["", "1.99", "1.99.1-nightly", "01.99.1", "latest"] {
            let (_, bytes, root) = fixture_with(|native| {
                native["payload"]["profile"]["rust_revision"] = release.into();
            });
            assert!(DependencyBundle::parse(&bytes, &root).is_err(), "{release}");
        }
        // The digest still covers the release: changing it alone is tampering.
        let (_, bytes, root) = fixture_with(|_| {});
        let older = "1.97.1";
        let tampered = String::from_utf8(bytes)
            .unwrap()
            .replace("\"1.99.1\"", &format!("\"{older}\""));
        assert!(DependencyBundle::parse(tampered.as_bytes(), &root).is_err());
    }

    #[test]
    fn frozen_cargo_match_binds_declaration_and_every_preparation_profile_field() {
        let (request, bundle) = fixture();
        assert!(request.matches_bundle(&bundle));
        let wire: serde_json::Value =
            serde_json::from_slice(&request.to_transport().unwrap()).unwrap();
        for (field, value) in [
            (
                "source",
                serde_json::json!("[dependencies]\nitoa = \"=1.0.17\"\n"),
            ),
            (
                "preparer_image_digest",
                serde_json::json!(format!("sha256:{}", "c".repeat(64))),
            ),
            ("policy_revision", serde_json::json!("cargo-prepare-v2")),
            ("timeout_seconds", serde_json::json!(61)),
            (
                "platform",
                serde_json::json!({"os":"linux","arch":"arm64","abi":"gnu"}),
            ),
            (
                "execution_image_digest",
                serde_json::json!(format!("sha256:{}", "d".repeat(64))),
            ),
            (
                "execution_policy_revision",
                serde_json::json!("cargo-execute-v2"),
            ),
        ] {
            let mut changed = wire.clone();
            changed[field] = value;
            let changed =
                PreparationJob::from_transport(&serde_json::to_vec(&changed).unwrap()).unwrap();
            assert!(!changed.matches_bundle(&bundle), "{field}");
        }
    }
}

#[cfg(test)]
mod node_native_tests {
    use super::*;

    fn node_job(language: Language, manifest: &str) -> PreparationJob {
        PreparationJob::new_native(
            language,
            manifest.into(),
            format!("sha256:{}", "a".repeat(64)),
            NODE_NATIVE_PREPARATION_POLICY_REVISION.into(),
            60,
            NativePlatform {
                os: "linux".into(),
                arch: "amd64".into(),
                abi: "gnu".into(),
            },
            format!("sha256:{}", "b".repeat(64)),
            NODE_NATIVE_POLICY_REVISION.into(),
        )
        .unwrap()
    }

    fn node_bundle(
        request: &PreparationJob,
        node_revision: &str,
        mutate: impl FnOnce(&mut serde_json::Value),
    ) -> DependencyBundle {
        let prep_sha = hex(&request.fingerprint().unwrap());
        let decl_sha = hex(digest::digest(&digest::SHA256, request.source.as_bytes()).as_ref());
        let rec_sha = "e".repeat(64);
        let arc_sha = "f".repeat(64);
        let mut value = serde_json::json!({
            "revision": 2,
            "kind": "node",
            "language": request.language,
            "platform": request.platform,
            "preparation_sha256": prep_sha,
            "source_sha256": decl_sha,
            "execution_image_digest": request.execution_image_digest,
            "execution_policy_revision": request.execution_policy_revision,
            "payload": {
                "revision": 1,
                "preparation_sha256": prep_sha,
                "declaration_sha256": decl_sha,
                "profile": {
                    "preparation_image": request.preparer_image_digest,
                    "execution_image": request.execution_image_digest,
                    "node_revision": node_revision,
                    "os": "linux",
                    "arch": "amd64",
                    "policy_revision": request.execution_policy_revision,
                },
                "objects": [
                    {"role": "record", "name": format!("{rec_sha}.blob"), "bytes": 128, "sha256": rec_sha},
                    {"role": "archive", "name": format!("{arc_sha}.blob"), "bytes": 256, "sha256": arc_sha},
                ],
            },
        });
        mutate(&mut value);
        let content = super::super::native_bundle::canonical(&value).unwrap();
        let root = hex(digest::digest(&digest::SHA256, &content).as_ref());
        value["digest"] = root.clone().into();
        let bytes = super::super::native_bundle::canonical(&value).unwrap();
        DependencyBundle::parse(&bytes, &root).unwrap()
    }

    #[test]
    fn node_preparation_enforces_manifest_policy_and_round_trips() {
        let job = node_job(Language::TypeScript, r#"["npm:lodash@4.17.21"]"#);
        let decoded = PreparationJob::from_transport(&job.to_transport().unwrap()).unwrap();
        assert_eq!(decoded.fingerprint().unwrap(), job.fingerprint().unwrap());

        // Rejects invalid manifest, wrong language, and mismatched execution policy.
        for (lang, source, prep, exec) in [
            (
                Language::JavaScript,
                "export default 1;",
                NODE_NATIVE_PREPARATION_POLICY_REVISION,
                NODE_NATIVE_POLICY_REVISION,
            ),
            (
                Language::JavaScript,
                r#"["npm:b","npm:a"]"#,
                NODE_NATIVE_PREPARATION_POLICY_REVISION,
                NODE_NATIVE_POLICY_REVISION,
            ),
            (
                Language::Rust,
                "[]",
                NODE_NATIVE_PREPARATION_POLICY_REVISION,
                NODE_NATIVE_POLICY_REVISION,
            ),
            (
                Language::JavaScript,
                "[]",
                NODE_NATIVE_PREPARATION_POLICY_REVISION,
                "deno-native-v2",
            ),
            (
                Language::JavaScript,
                "export default 1;",
                "javascript-preparation-v1",
                NODE_NATIVE_POLICY_REVISION,
            ),
        ] {
            assert!(
                PreparationJob::new_native(
                    lang,
                    source.into(),
                    format!("sha256:{}", "a".repeat(64)),
                    prep.into(),
                    60,
                    NativePlatform {
                        os: "linux".into(),
                        arch: "amd64".into(),
                        abi: "gnu".into(),
                    },
                    format!("sha256:{}", "b".repeat(64)),
                    exec.into(),
                )
                .is_err(),
                "{lang:?} {source} {prep} {exec}"
            );
        }
        // Rejects tampered transport with invalid manifest.
        let mut wire: serde_json::Value =
            serde_json::from_slice(&job.to_transport().unwrap()).unwrap();
        wire["source"] = serde_json::json!(r#"["npm:../escape"]"#);
        assert!(PreparationJob::from_transport(&serde_json::to_vec(&wire).unwrap()).is_err());
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[test]
    fn node_manifest_uses_hardened_node_preparer_argv() {
        use adk_sandbox::workspace::ManifestEntry;
        let job = node_job(Language::JavaScript, r#"["npm:lodash@4.17.21"]"#);
        let manifest = job.manifest().unwrap();
        let runner = manifest
            .entries
            .iter()
            .find_map(|entry| match entry {
                ManifestEntry::File { path, content } if path == ".elitea-job.json" => {
                    Some(serde_json::from_slice::<serde_json::Value>(content).unwrap())
                }
                _ => None,
            })
            .unwrap();
        let argv: Vec<&str> = runner["argv"]
            .as_array()
            .unwrap()
            .iter()
            .map(|a| a.as_str().unwrap())
            .collect();
        assert_eq!(
            argv,
            vec![
                "/usr/local/bin/node",
                "--no-addons",
                "--disable-proto=throw",
                "/opt/elitea-code/prepare_node_job.mjs",
            ]
        );
    }

    #[test]
    fn node_matches_bundle_rejects_cross_kind_and_wrong_preparation_image() {
        // Golden output from node_bundle.mjs::createNodeEnvelope + preparationFingerprint.
        let golden_job_json = br#"{"revision":2,"language":"typescript","source":"[\"jsr:@std/path@1.0.0\",\"npm:@scope/pkg@>=1.0.0 <2.0.0\"]","preparer_image_digest":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","policy_revision":"node-preparation-v1","timeout_seconds":60,"platform":{"os":"linux","arch":"arm64","abi":"gnu"},"execution_image_digest":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","execution_policy_revision":"node-native-v1"}"#;
        let golden_env_json = br#"{"digest":"4512496d0e009486968e516c5cc303482737a88d053f14a74077a26d0823fdda","execution_image_digest":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","execution_policy_revision":"node-native-v1","kind":"node","language":"typescript","payload":{"declaration_sha256":"5aed8274190202b67f6439862786af49dd3fbd0f5797e96869b028c72ef171f5","objects":[{"bytes":14,"name":"d8560b7658c792bdded69837b055e2ed54708be6123b7bb4cc9fadf261ea091f.blob","role":"record","sha256":"d8560b7658c792bdded69837b055e2ed54708be6123b7bb4cc9fadf261ea091f"},{"bytes":13,"name":"0c982986710a026635603031674053ca851fc0e3ea760094a34f59b84f7f6da6.blob","role":"archive","sha256":"0c982986710a026635603031674053ca851fc0e3ea760094a34f59b84f7f6da6"}],"preparation_sha256":"649c74973a9d45c02d2868616a4a58a183fd3b3fb3007c7632efc4eeb0d9315f","profile":{"arch":"arm64","execution_image":"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","node_revision":"26.15.1","os":"linux","policy_revision":"node-native-v1","preparation_image":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"revision":1},"platform":{"abi":"gnu","arch":"arm64","os":"linux"},"preparation_sha256":"649c74973a9d45c02d2868616a4a58a183fd3b3fb3007c7632efc4eeb0d9315f","revision":2,"source_sha256":"5aed8274190202b67f6439862786af49dd3fbd0f5797e96869b028c72ef171f5"}"#;
        let golden_job = PreparationJob::from_transport(golden_job_json).unwrap();
        assert_eq!(golden_job.to_transport().unwrap(), golden_job_json);
        assert_eq!(
            hex(&golden_job.fingerprint().unwrap()),
            "649c74973a9d45c02d2868616a4a58a183fd3b3fb3007c7632efc4eeb0d9315f"
        );
        let golden_bundle = DependencyBundle::parse(
            golden_env_json,
            "4512496d0e009486968e516c5cc303482737a88d053f14a74077a26d0823fdda",
        )
        .unwrap();
        assert_eq!(golden_bundle.record_json(), golden_env_json);
        assert!(golden_job.matches_bundle(&golden_bundle));

        let request = node_job(Language::JavaScript, r#"["npm:lodash@4.17.21"]"#);
        let valid = node_bundle(&request, "26.15.1", |_| {});
        assert!(request.matches_bundle(&valid));

        let wrong_prep = node_bundle(&request, "26.15.1", |v| {
            v["payload"]["profile"]["preparation_image"] =
                serde_json::json!(format!("sha256:{}", "c".repeat(64)));
        });
        assert!(!request.matches_bundle(&wrong_prep));

        // Cross-kind: Deno preparation job refuses Node bundle; Node refuses Deno bundle.
        let deno_job = PreparationJob::new_native(
            Language::JavaScript,
            r#"["npm:lodash@4.17.21"]"#.into(),
            format!("sha256:{}", "a".repeat(64)),
            "javascript-preparation-v1".into(),
            60,
            NativePlatform {
                os: "linux".into(),
                arch: "amd64".into(),
                abi: "gnu".into(),
            },
            format!("sha256:{}", "b".repeat(64)),
            "deno-native-v2".into(),
        )
        .unwrap();
        assert!(!deno_job.matches_bundle(&valid));
        let deno_bundle =
            DependencyBundle::parse_record(include_bytes!("native-deno-v2.json")).unwrap();
        assert!(!request.matches_bundle(&deno_bundle));
    }
}
