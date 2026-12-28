//! Content identity for an admitted sandbox job. This is not authorization.
use std::collections::BTreeMap;

use super::dependency_bundle::{hex, valid_digest};
use super::native_bundle::{NativeKind, NativePlatform};
use ring::digest;
use serde::{Deserialize, Serialize};

#[derive(Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct NativeDependencies {
    pub kind: NativeKind,
    pub platform: NativePlatform,
    pub preparation_sha256: String,
    pub source_sha256: String,
    #[serde(
        default,
        skip_serializing_if = "Option::is_none",
        deserialize_with = "dependency_digest"
    )]
    pub dependencies_toml: Option<String>,
    #[serde(
        default,
        skip_serializing_if = "Option::is_none",
        deserialize_with = "dependency_digest"
    )]
    pub dependencies_manifest: Option<String>,
}

#[cfg(feature = "sandbox-supervisor")]
use super::ledger::{JobScope, LedgerError};
#[cfg(feature = "sandbox-supervisor")]
use elitea_object_ids::ProjectId;

#[derive(Clone, Copy, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(rename_all = "lowercase")]
pub enum Language {
    Python,
    JavaScript,
    TypeScript,
    Rust,
}

/// Deployment-selected runtime, never an image or command selected by code.
/// No Debug: the input and source may contain private user data.
#[derive(Serialize)]
pub struct PreparedJob {
    revision: u8,
    language: Language,
    source: String,
    input: BTreeMap<String, serde_json::Value>,
    image_digest: String,
    policy_revision: String,
    timeout_seconds: u32,
    #[serde(skip_serializing_if = "Option::is_none")]
    dependency_bundle_sha256: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    native_dependencies: Option<NativeDependencies>,
    #[serde(skip_serializing_if = "Option::is_none")]
    workspace: Option<super::workspace::WorkspaceBinding>,
    #[serde(skip_serializing_if = "Option::is_none")]
    platform_client: Option<super::platform_client_binding::PlatformClientBinding>,
    #[serde(skip_serializing_if = "Option::is_none")]
    skill_script: Option<super::skill_script::SkillScriptSpec>,
}

#[derive(Debug, thiserror::Error)]
#[error("sandbox request has invalid code, input, runtime identity, or limits")]
pub struct InvalidRequest;

impl PreparedJob {
    /// Check the independently signed whole-Code intent against this admitted request.
    #[cfg(feature = "sandbox-supervisor")]
    pub(crate) fn matches_code_binding(
        &self,
        binding: &super::code_recovery::WholeCodeBinding,
    ) -> bool {
        let language = serde_json::to_value(self.language).ok();
        let input = serde_json::to_vec(&self.input).ok();
        binding.valid()
            && language.as_ref().and_then(serde_json::Value::as_str)
                == Some(binding.language.as_str())
            && binding.source_sha256 == super::code_recovery::sha256(self.source.as_bytes())
            && input
                .is_some_and(|input| binding.input_sha256 == super::code_recovery::sha256(&input))
            && self.to_transport().is_ok_and(|wire| {
                binding.prepared_job_sha256 == super::code_recovery::sha256(&wire)
            })
    }
    /// Construct only after runtime selection and invocation authorization.
    /// Wrappers and baseline dependencies belong to the runtime image/policy revision.
    ///
    /// # Errors
    /// Returns `InvalidRequest` if a field or serialized request exceeds its bound.
    pub fn new(
        language: Language,
        source: String,
        mut input: BTreeMap<String, serde_json::Value>,
        image_digest: String,
        policy_revision: String,
        timeout_seconds: u32,
    ) -> Result<Self, InvalidRequest> {
        let digest = image_digest.strip_prefix("sha256:").ok_or(InvalidRequest)?;
        if source.trim().is_empty()
            || source.len() > 256 * 1024
            || source.contains('\0')
            || input.len() > 256
            || digest.len() != 64
            || !digest
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
            || policy_revision.is_empty()
            || policy_revision.len() > 128
            || !policy_revision
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
            || !(1..=3600).contains(&timeout_seconds)
        {
            return Err(InvalidRequest);
        }
        let mut remaining = 100_000;
        for value in input.values_mut() {
            validate_shape(value, 0, &mut remaining)?;
            value.sort_all_objects();
        }
        let job = Self {
            revision: 1,
            language,
            source,
            input,
            image_digest,
            policy_revision,
            timeout_seconds,
            dependency_bundle_sha256: None,
            native_dependencies: None,
            platform_client: None,
            workspace: None,
            skill_script: None,
        };
        job.bytes()?;
        Ok(job)
    }

    /// Bind resolved Python content before requesting an authorization grant.
    /// The digest comes from a durable preparation receipt, not cache metadata.
    /// # Errors
    /// Returns `InvalidRequest` for another language, an invalid digest, or excessive bytes.
    pub fn with_python_dependency_bundle(mut self, digest: String) -> Result<Self, InvalidRequest> {
        if self.language != Language::Python
            || digest.len() != 64
            || !digest
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        {
            return Err(InvalidRequest);
        }
        self.revision = self.revision.max(2);
        self.dependency_bundle_sha256 = Some(digest);
        self.bytes()?;
        Ok(self)
    }

    /// Bind native content to its acquisition source and immutable preparation identity.
    /// # Errors
    /// Rejects unsupported language bindings, invalid digests, excessive declarations, and source mismatches.
    pub fn with_native_dependency_bundle(
        mut self,
        root: String,
        native: NativeDependencies,
    ) -> Result<Self, InvalidRequest> {
        native.platform.validate().map_err(|_| InvalidRequest)?;
        let acquisition = match (
            self.language,
            native.kind,
            native.dependencies_toml.as_deref(),
            native.dependencies_manifest.as_deref(),
        ) {
            (Language::JavaScript | Language::TypeScript, NativeKind::Deno, None, None) => {
                self.source.as_str()
            }
            (Language::Rust, NativeKind::Cargo, Some(v), None)
                if !v.is_empty() && v.len() <= 64 * 1024 && !v.contains('\0') =>
            {
                v
            }
            (Language::JavaScript | Language::TypeScript, NativeKind::Node, None, Some(m)) => {
                validate_node_dependencies_manifest(m)?;
                m
            }
            _ => return Err(InvalidRequest),
        };
        if !valid_digest(&root)
            || !valid_digest(&native.preparation_sha256)
            || !valid_digest(&native.source_sha256)
            || hex(digest::digest(&digest::SHA256, acquisition.as_bytes()).as_ref())
                != native.source_sha256
        {
            return Err(InvalidRequest);
        }
        self.revision = self.revision.max(3);
        self.dependency_bundle_sha256 = Some(root);
        self.native_dependencies = Some(native);
        self.bytes()?;
        Ok(self)
    }
    /// Bind only an immutable Main snapshot before requesting execution authority.
    /// # Errors
    /// Rejects invalid workspace identity and requests beyond the existing size limit.
    pub fn with_workspace(
        mut self,
        workspace: super::workspace::WorkspaceBinding,
    ) -> Result<Self, InvalidRequest> {
        workspace.validate().map_err(|_| InvalidRequest)?;
        self.revision = self.revision.max(4);
        self.workspace = Some(workspace);
        self.bytes()?;
        Ok(self)
    }
    /// Reconstruct the exact admitted dependency/broker base. Remove only workspace.
    /// # Errors
    /// Rejects any base which exceeds the existing prepared-request limits.
    pub fn pre_workspace(&self) -> Result<Self, InvalidRequest> {
        let revision = if self.skill_script.is_some() {
            6
        } else if self.platform_client.is_some() {
            5
        } else if self.native_dependencies.is_some() {
            3
        } else if self.dependency_bundle_sha256.is_some() {
            2
        } else {
            1
        };
        let base = Self {
            revision,
            language: self.language,
            source: self.source.clone(),
            input: self.input.clone(),
            image_digest: self.image_digest.clone(),
            policy_revision: self.policy_revision.clone(),
            timeout_seconds: self.timeout_seconds,
            dependency_bundle_sha256: self.dependency_bundle_sha256.clone(),
            native_dependencies: self.native_dependencies.clone(),
            workspace: None,
            platform_client: self.platform_client.clone(),
            skill_script: self.skill_script.clone(),
        };
        base.bytes()?;
        Ok(base)
    }
    #[must_use]
    pub fn workspace(&self) -> Option<&super::workspace::WorkspaceBinding> {
        self.workspace.as_ref()
    }
    #[cfg(feature = "sandbox-supervisor")]
    #[must_use]
    pub(crate) fn policy_revision(&self) -> &str {
        &self.policy_revision
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[must_use]
    pub(crate) fn language(&self) -> Language {
        self.language
    }

    #[cfg(feature = "sandbox-supervisor")]
    #[must_use]
    pub(crate) fn input_field(&self, key: &str) -> Option<&serde_json::Value> {
        self.input.get(key)
    }
    #[must_use]
    pub fn native_dependencies(&self) -> Option<&NativeDependencies> {
        self.native_dependencies.as_ref()
    }
    #[must_use]
    pub fn matches_bundle(&self, bundle: &super::dependency_bundle::DependencyBundle) -> bool {
        if self.dependency_bundle_root() != Some(bundle.root()) {
            return false;
        }
        match (self.native_dependencies(), bundle.native()) {
            (None, None) => {
                self.language == Language::Python
                    && if self.skill_script.is_some()
                        || super::preparation::is_native_python_policy(&self.policy_revision)
                    {
                        bundle.is_skill_wheels()
                    } else {
                        !bundle.is_skill_wheels()
                    }
            }
            (Some(n), Some(b)) => {
                n.kind == b.record.kind
                    && n.platform == b.record.platform
                    && self.language == b.record.language
                    && n.preparation_sha256 == b.record.preparation_sha256
                    && n.source_sha256 == b.record.source_sha256
                    && self.image_digest == b.record.execution_image_digest
                    && self.policy_revision == b.record.execution_policy_revision
            }
            _ => false,
        }
    }
    /// Decode bounded transport input and reapply every constructor invariant.
    /// # Errors
    /// Returns `InvalidRequest` for malformed, unknown, duplicate top-level, or invalid fields.
    pub fn from_transport(bytes: &[u8]) -> Result<Self, InvalidRequest> {
        #[derive(Deserialize)]
        #[serde(deny_unknown_fields)]
        struct WireJob {
            revision: u8,
            language: Language,
            source: String,
            input: BTreeMap<String, serde_json::Value>,
            image_digest: String,
            policy_revision: String,
            timeout_seconds: u32,
            #[serde(default, deserialize_with = "dependency_digest")]
            dependency_bundle_sha256: Option<String>,
            #[serde(default, deserialize_with = "native_identity_field")]
            native_dependencies: Option<NativeDependencies>,
            #[serde(default, deserialize_with = "workspace_identity_field")]
            workspace: Option<super::workspace::WorkspaceBinding>,
            #[serde(default, deserialize_with = "platform_client_identity_field")]
            platform_client: Option<super::platform_client_binding::PlatformClientBinding>,
            #[serde(default, deserialize_with = "skill_script_identity_field")]
            skill_script: Option<super::skill_script::SkillScriptSpec>,
        }
        if bytes.len() > 1024 * 1024 {
            return Err(InvalidRequest);
        }
        let wire: WireJob = serde_json::from_slice(bytes).map_err(|_| InvalidRequest)?;
        let job = Self::new(
            wire.language,
            wire.source,
            wire.input,
            wire.image_digest,
            wire.policy_revision,
            wire.timeout_seconds,
        )?;
        let base = match (wire.dependency_bundle_sha256, wire.native_dependencies) {
            (None, None) => job,
            (Some(root), None) => job.with_python_dependency_bundle(root)?,
            (Some(root), Some(native)) => job.with_native_dependency_bundle(root, native)?,
            _ => return Err(InvalidRequest),
        };
        match (
            wire.revision,
            wire.workspace,
            wire.platform_client,
            wire.skill_script,
        ) {
            (6, None, None, Some(skill_script)) => base.with_skill_script(skill_script),
            (5, workspace, Some(platform), None) => {
                let base = match workspace {
                    Some(value) => base.with_workspace(value)?,
                    None => base,
                };
                base.with_platform_client(platform)
            }
            (4, Some(workspace), None, None) => base.with_workspace(workspace),
            (revision, None, None, None) if revision == base.revision => Ok(base),
            _ => Err(InvalidRequest),
        }
    }

    /// Bind an air-gapped skill script execution spec (revision 6).
    ///
    /// # Errors
    /// Returns `InvalidRequest` for non-Python language, workspace/platform-client
    /// mixing, or invalid script specification.
    pub fn with_skill_script(
        mut self,
        spec: super::skill_script::SkillScriptSpec,
    ) -> Result<Self, InvalidRequest> {
        if self.language != Language::Python
            || self.workspace.is_some()
            || self.platform_client.is_some()
            || spec.validate().is_err()
        {
            return Err(InvalidRequest);
        }
        if let Some(dep) = &spec.dependency_bundle_sha256
            && self.dependency_bundle_sha256.as_deref() != Some(dep.as_str())
        {
            return Err(InvalidRequest);
        }
        self.timeout_seconds = spec.timeout_seconds;
        self.skill_script = Some(spec);
        self.revision = 6;
        self.bytes()?;
        Ok(self)
    }

    #[must_use]
    pub const fn skill_script(&self) -> Option<&super::skill_script::SkillScriptSpec> {
        self.skill_script.as_ref()
    }

    /// Bind only the deployment-selected broker policy before grant creation.
    /// The signed prepared fingerprint binds this exact optional capability.
    pub(crate) fn with_platform_client(
        mut self,
        binding: super::platform_client_binding::PlatformClientBinding,
    ) -> Result<Self, InvalidRequest> {
        binding.validate()?;
        self.platform_client = Some(binding);
        self.revision = 5;
        self.bytes()?;
        Ok(self)
    }

    pub(crate) fn platform_client(
        &self,
    ) -> Option<&super::platform_client_binding::PlatformClientBinding> {
        self.platform_client.as_ref()
    }

    /// Serialize the exact prepared request for authenticated supervisor transport.
    /// # Errors
    /// Returns `InvalidRequest` if serialization exceeds the request limit.
    pub fn to_transport(&self) -> Result<Vec<u8>, InvalidRequest> {
        self.bytes()
    }

    #[cfg(feature = "sandbox-supervisor")]
    pub(crate) fn within_timeout(&self, maximum: std::time::Duration) -> bool {
        std::time::Duration::from_secs(self.timeout_seconds.into()) <= maximum
    }

    #[cfg(feature = "sandbox-supervisor")]
    pub(crate) fn matches_runtime(
        &self,
        image: &str,
        policy: &str,
        languages: &[Language],
    ) -> bool {
        let configured_digest = image.rsplit_once('@').map_or(image, |(_, digest)| digest);
        self.image_digest == configured_digest
            && self.policy_revision == policy
            && languages.contains(&self.language)
    }

    #[must_use]
    pub fn dependency_bundle_root(&self) -> Option<&str> {
        self.dependency_bundle_sha256.as_deref()
    }

    /// The image owns the language adapter; no caller supplies executable argv.
    #[cfg(feature = "sandbox-supervisor")]
    pub(crate) fn manifest(&self) -> Result<adk_sandbox::workspace::Manifest, InvalidRequest> {
        use adk_sandbox::workspace::{Manifest, ManifestEntry};
        let runner = serde_json::json!({
            "argv": ["/usr/local/bin/elitea-code-execute", "/workspace/.elitea-code.json"],
            "timeout_seconds": self.timeout_seconds,
        });
        Ok(Manifest::new(vec![
            ManifestEntry::File {
                path: ".elitea-code.json".into(),
                content: self.bytes()?,
            },
            ManifestEntry::File {
                path: ".elitea-job.json".into(),
                content: serde_json::to_vec(&runner).map_err(|_| InvalidRequest)?,
            },
        ]))
    }

    fn bytes(&self) -> Result<Vec<u8>, InvalidRequest> {
        let mut writer = CappedBytes(Vec::new());
        serde_json::to_writer(&mut writer, self).map_err(|_| InvalidRequest)?;
        Ok(writer.0)
    }

    /// Bind a caller-authorized scope to the actual request content. The caller
    /// supplies the stable activation key, but cannot supply its request digest.
    ///
    /// # Errors
    /// Returns `Invalid` for an invalid scope or serialization failure.
    #[cfg(feature = "sandbox-supervisor")]
    pub fn scope(
        &self,
        tenant: String,
        project: ProjectId,
        activation_key: [u8; 32],
    ) -> Result<JobScope, LedgerError> {
        JobScope::new(
            tenant,
            project,
            activation_key,
            self.fingerprint().map_err(|_| LedgerError::Invalid)?,
        )
    }

    /// # Errors
    /// Returns `Invalid` if the bounded serialization fails.
    pub fn fingerprint(&self) -> Result<[u8; 32], InvalidRequest> {
        let bytes = self.bytes()?;
        let mut hash = ring::digest::Context::new(&ring::digest::SHA256);
        hash.update(b"elitea.sandbox.prepared-job.v1\0");
        hash.update(&(bytes.len() as u64).to_be_bytes());
        hash.update(&bytes);
        let digest = hash.finish();
        let mut content_digest = [0; 32];
        content_digest.copy_from_slice(digest.as_ref());
        Ok(content_digest)
    }
}

fn dependency_digest<'de, D: serde::Deserializer<'de>>(
    deserializer: D,
) -> Result<Option<String>, D::Error> {
    String::deserialize(deserializer).map(Some)
}

/// Exact package specifier grammar shared with `node_bundle.mjs::packageReference`.
#[must_use]
pub(crate) fn is_valid_node_package_reference(value: &str) -> bool {
    let valid_npm_ident = |s: &str| {
        s.bytes()
            .next()
            .is_some_and(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
            && s.bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b"._-".contains(&b))
    };
    let valid_jsr_ident = |s: &str| {
        s.bytes()
            .next()
            .is_some_and(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
            && s.bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b"_-".contains(&b))
    };
    let valid_head_and_subpath = |rest: &str, valid_name: &dyn Fn(&str) -> bool| {
        let (head, subpath) = match rest.split_once('/') {
            Some((h, t)) => (h, Some(t)),
            None => (rest, None),
        };
        let (name, version) = match head.split_once('@') {
            Some((n, v)) => (n, Some(v)),
            None => (head, None),
        };
        if !valid_name(name) {
            return false;
        }
        if let Some(v) = version
            && (v.is_empty()
                || v == "."
                || v.starts_with(' ')
                || v.ends_with(' ')
                || !v
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || b"*^~<>=|.+ -".contains(&b)))
        {
            return false;
        }
        subpath.is_none_or(|tail| {
            tail.split('/').all(|seg| {
                !seg.is_empty()
                    && seg
                        .bytes()
                        .all(|b| b.is_ascii_alphanumeric() || b"_.-".contains(&b))
            })
        })
    };

    if value.is_empty()
        || value.len() > 256
        || !value.bytes().all(|b| (0x20..=0x7e).contains(&b))
        || value.split('/').any(|part| part == "." || part == "..")
    {
        return false;
    }
    if let Some(rest) = value.strip_prefix("npm:") {
        let after_scope = if let Some(scoped) = rest.strip_prefix('@') {
            let Some((scope, tail)) = scoped.split_once('/') else {
                return false;
            };
            if !valid_npm_ident(scope) {
                return false;
            }
            tail
        } else {
            rest
        };
        valid_head_and_subpath(after_scope, &valid_npm_ident)
    } else if let Some(rest) = value.strip_prefix("jsr:") {
        let Some(scoped) = rest.strip_prefix('@') else {
            return false;
        };
        let Some((scope, tail)) = scoped.split_once('/') else {
            return false;
        };
        if !valid_jsr_ident(scope) {
            return false;
        }
        valid_head_and_subpath(tail, &valid_jsr_ident)
    } else {
        false
    }
}

/// Strictly validate a canonical Node.js 26 dependencies manifest JSON array.
/// Matches `node_bundle.mjs::parseDependenciesManifest` and Go `codePreparedNodeManifest`.
///
/// # Errors
/// Returns `InvalidRequest` on oversized, non-canonical, unsorted, duplicate,
/// unsafe, or grammar-violating manifests.
pub(crate) fn validate_node_dependencies_manifest(
    manifest: &str,
) -> Result<Vec<String>, InvalidRequest> {
    if manifest.is_empty() || manifest.len() > 64 * 1024 || manifest.contains('\0') {
        return Err(InvalidRequest);
    }
    let list: Vec<String> = serde_json::from_str(manifest).map_err(|_| InvalidRequest)?;
    if list.len() > 128 {
        return Err(InvalidRequest);
    }
    for (index, entry) in list.iter().enumerate() {
        if !is_valid_node_package_reference(entry) {
            return Err(InvalidRequest);
        }
        if index > 0 && entry <= &list[index - 1] {
            return Err(InvalidRequest);
        }
    }
    if serde_json::to_string(&list).ok().as_deref() != Some(manifest) {
        return Err(InvalidRequest);
    }
    Ok(list)
}

fn skill_script_identity_field<'de, D: serde::Deserializer<'de>>(
    deserializer: D,
) -> Result<Option<super::skill_script::SkillScriptSpec>, D::Error> {
    super::skill_script::SkillScriptSpec::deserialize(deserializer).map(Some)
}

fn validate_shape(
    value: &serde_json::Value,
    depth: usize,
    remaining: &mut usize,
) -> Result<(), InvalidRequest> {
    if depth > 64 || *remaining == 0 {
        return Err(InvalidRequest);
    }
    *remaining -= 1;
    match value {
        serde_json::Value::Array(values) => {
            for value in values {
                validate_shape(value, depth + 1, remaining)?;
            }
        }
        serde_json::Value::Object(values) => {
            for value in values.values() {
                validate_shape(value, depth + 1, remaining)?;
            }
        }
        _ => {}
    }
    Ok(())
}

struct CappedBytes(Vec<u8>);
impl std::io::Write for CappedBytes {
    fn write(&mut self, bytes: &[u8]) -> std::io::Result<usize> {
        if bytes.len() > (1024 * 1024_usize).saturating_sub(self.0.len()) {
            return Err(std::io::Error::other(
                "sandbox request exceeds its size bound",
            ));
        }
        self.0.extend_from_slice(bytes);
        Ok(bytes.len())
    }
    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

#[cfg(all(test, feature = "sandbox-supervisor"))]
mod tests {
    use super::*;
    use std::fmt::Write as _;

    fn job() -> PreparedJob {
        PreparedJob::new(
            Language::Python,
            "print(42)".into(),
            BTreeMap::new(),
            format!("sha256:{}", "a".repeat(64)),
            "python-v1".into(),
            30,
        )
        .unwrap()
    }

    #[test]
    fn transport_roundtrip_keeps_signed_fingerprint() {
        let original = job();
        let decoded = PreparedJob::from_transport(&original.to_transport().unwrap()).unwrap();
        assert_eq!(
            original.fingerprint().unwrap(),
            decoded.fingerprint().unwrap()
        );
    }

    #[test]
    fn legacy_request_keeps_exact_bytes_and_receipt_identity() {
        let expected = format!(
            r#"{{"revision":1,"language":"python","source":"print(42)","input":{{}},"image_digest":"sha256:{}","policy_revision":"python-v1","timeout_seconds":30}}"#,
            "a".repeat(64)
        );
        assert_eq!(job().to_transport().unwrap(), expected.as_bytes());
        let fingerprint = job().fingerprint().unwrap();
        let hex = fingerprint
            .iter()
            .fold(String::with_capacity(64), |mut hex, byte| {
                write!(hex, "{byte:02x}").unwrap();
                hex
            });
        assert_eq!(
            hex,
            "fea55852b5400fa8b79583d698826a8ea1807af6ccf7a5cd40dddca99cfae067"
        );
    }

    #[test]
    fn prepared_python_content_binds_authorization_and_receipt_reuse() {
        let original = job().with_python_dependency_bundle("b".repeat(64)).unwrap();
        let decoded = PreparedJob::from_transport(&original.to_transport().unwrap()).unwrap();
        assert_eq!(identity(&original), identity(&decoded));
        assert_ne!(identity(&original), identity(&job()));
        let changed = job().with_python_dependency_bundle("c".repeat(64)).unwrap();
        assert_ne!(identity(&original), identity(&changed));
        assert!(original.to_transport().unwrap().len() < 1024 * 1024);
    }

    #[test]
    fn dependency_transport_rejects_downgrades_and_invalid_content_identity() {
        let original = job().with_python_dependency_bundle("a".repeat(64)).unwrap();
        for (field, value) in [
            ("revision", serde_json::json!(1)),
            ("revision", serde_json::json!(3)),
            ("language", serde_json::json!("javascript")),
            ("dependency_bundle_sha256", serde_json::json!(null)),
            (
                "dependency_bundle_sha256",
                serde_json::json!("A".repeat(64)),
            ),
            (
                "dependency_bundle_sha256",
                serde_json::json!("a".repeat(63)),
            ),
            (
                "dependency_bundle_sha256",
                serde_json::json!(format!("sha256:{}", "a".repeat(64))),
            ),
        ] {
            let mut wire: serde_json::Value =
                serde_json::from_slice(&original.to_transport().unwrap()).unwrap();
            wire[field] = value;
            assert!(PreparedJob::from_transport(&serde_json::to_vec(&wire).unwrap()).is_err());
        }
        let mut wrong_language = job();
        wrong_language.language = Language::Rust;
        assert!(
            wrong_language
                .with_python_dependency_bundle("a".repeat(64))
                .is_err()
        );
    }

    #[test]
    fn transport_rejects_schema_and_constructor_bypasses() {
        let original = job().to_transport().unwrap();
        for (field, value) in [
            ("revision", serde_json::json!(2)),
            ("language", serde_json::json!("shell")),
            ("source", serde_json::json!("")),
            ("timeout_seconds", serde_json::json!(3601)),
            ("dependency_bundle_sha256", serde_json::json!(null)),
            ("extra", serde_json::json!(true)),
        ] {
            let mut value_map: serde_json::Value = serde_json::from_slice(&original).unwrap();
            value_map[field] = value;
            assert!(PreparedJob::from_transport(&serde_json::to_vec(&value_map).unwrap()).is_err());
        }
        let duplicate = String::from_utf8(original)
            .unwrap()
            .replacen('{', "{\"revision\":1,", 1);
        assert!(PreparedJob::from_transport(duplicate.as_bytes()).is_err());
        assert!(PreparedJob::from_transport(&vec![b' '; 1024 * 1024 + 1]).is_err());
    }

    fn identity(job: &PreparedJob) -> adk_sandbox::workspace::docker::CodeJobIdentity {
        job.scope("tenant".into(), ProjectId::from_test_number(2), [1; 32])
            .unwrap()
            .runtime_identity()
            .unwrap()
    }

    #[test]
    fn runtime_profile_binds_language_image_and_policy() {
        let request = job();
        let image = request.image_digest.clone();
        assert!(request.matches_runtime(&image, "python-v1", &[Language::Python]));
        assert!(!request.matches_runtime(&image, "python-v1", &[Language::Rust]));
        assert!(!request.matches_runtime(&image, "python-v2", &[Language::Python]));
        assert!(!request.matches_runtime("other", "python-v1", &[Language::Python]));
    }

    #[test]
    fn changed_execution_material_cannot_reuse_a_cached_receipt() {
        let original = identity(&job());
        for field in 0..6 {
            let mut changed = job();
            match field {
                0 => changed.source = "print(43)".into(),
                1 => {
                    changed.input.insert("value".into(), serde_json::json!(42));
                }
                2 => changed.language = Language::Rust,
                3 => changed.image_digest = format!("sha256:{}", "b".repeat(64)),
                4 => changed.policy_revision = "python-v2".into(),
                _ => changed.timeout_seconds = 31,
            }
            assert_ne!(identity(&changed), original);
        }
        assert_eq!(identity(&job()), original);
    }

    #[test]
    fn map_insertion_order_does_not_change_request_identity() {
        let mut a = job();
        a.input.insert("a".into(), serde_json::json!({"z":1,"a":2}));
        a.input.insert("b".into(), serde_json::json!(3));
        let mut b = job();
        b.input.insert("b".into(), serde_json::json!(3));
        b.input.insert("a".into(), serde_json::json!({"a":2,"z":1}));
        assert_eq!(identity(&a), identity(&b));
    }

    #[test]
    fn rejects_oversized_and_deep_input_before_fingerprinting() {
        let make = |value| {
            PreparedJob::new(
                Language::Python,
                "pass".into(),
                BTreeMap::from([("value".into(), value)]),
                format!("sha256:{}", "a".repeat(64)),
                "v1".into(),
                30,
            )
        };
        assert!(make(serde_json::Value::String("x".repeat(1024 * 1024))).is_err());
        let mut deep = serde_json::Value::Null;
        for _ in 0..66 {
            deep = serde_json::Value::Array(vec![deep]);
        }
        assert!(make(deep).is_err());
    }

    #[test]
    fn rejects_mutable_image_and_unbounded_timeout() {
        assert!(
            PreparedJob::new(
                Language::Python,
                "pass".into(),
                BTreeMap::new(),
                "python:latest".into(),
                "v1".into(),
                30
            )
            .is_err()
        );
        assert!(
            PreparedJob::new(
                Language::Python,
                "pass".into(),
                BTreeMap::new(),
                format!("sha256:{}", "a".repeat(64)),
                "v1".into(),
                3601
            )
            .is_err()
        );
    }

    #[test]
    fn native_python_code_matches_skill_wheels_while_pyodide_does_not() {
        use super::super::dependency_bundle::{
            BundleContent, DependencyBundle, DependencyBundleFile, SKILL_WHEELS_RUNTIME,
        };
        let make_bundle = |runtime: &str, files: Vec<DependencyBundleFile>| {
            let reqs = vec!["pyyaml==6.0.2".to_owned()];
            let content = serde_json::to_vec(&BundleContent {
                revision: 1,
                runtime,
                requirements: &reqs,
                files: &files,
            })
            .unwrap();
            let root = hex(digest::digest(&digest::SHA256, &content).as_ref());
            let record = serde_json::to_vec(&serde_json::json!({
                "revision": 1,
                "runtime": runtime,
                "requirements": reqs,
                "files": files,
                "digest": root,
            }))
            .unwrap();
            DependencyBundle::parse(&record, &root).unwrap()
        };
        let wheels = make_bundle(
            SKILL_WHEELS_RUNTIME,
            vec![
                DependencyBundleFile {
                    name: "elitea-python-lock.json".into(),
                    bytes: 2,
                    sha256: "a".repeat(64),
                },
                DependencyBundleFile {
                    name: "skill-wheels.tar".into(),
                    bytes: 4,
                    sha256: "b".repeat(64),
                },
            ],
        );
        let pyodide = make_bundle(
            "pyodide-0.29.0",
            vec![DependencyBundleFile {
                name: "elitea-python-lock.json".into(),
                bytes: 2,
                sha256: "a".repeat(64),
            }],
        );
        let native_job = PreparedJob::new(
            Language::Python,
            "1 + 1".into(),
            BTreeMap::new(),
            format!("sha256:{}", "a".repeat(64)),
            "python-native-v1".into(),
            30,
        )
        .unwrap()
        .with_python_dependency_bundle(wheels.root().into())
        .unwrap();
        assert!(native_job.matches_bundle(&wheels));
        assert!(!native_job.matches_bundle(&pyodide));

        let js_job = PreparedJob::new(
            Language::Python,
            "1 + 1".into(),
            BTreeMap::new(),
            format!("sha256:{}", "a".repeat(64)),
            "python-js-v1".into(),
            30,
        )
        .unwrap()
        .with_python_dependency_bundle(pyodide.root().into())
        .unwrap();
        assert!(js_job.matches_bundle(&pyodide));
        assert!(!js_job.matches_bundle(&wheels));
    }
}

fn native_identity_field<'de, D: serde::Deserializer<'de>>(
    d: D,
) -> Result<Option<NativeDependencies>, D::Error> {
    NativeDependencies::deserialize(d).map(Some)
}

#[cfg(test)]
mod native_tests {
    use super::*;
    #[test]
    fn native_identity_binds_execution_without_changing_python_bytes() {
        let raw = include_bytes!("native-deno-v2.json");
        let v: serde_json::Value = serde_json::from_slice(raw).unwrap();
        let bundle = super::super::dependency_bundle::DependencyBundle::parse(
            raw,
            v["digest"].as_str().unwrap(),
        )
        .unwrap();
        let job = PreparedJob::new(
            Language::TypeScript,
            "export default 42;".into(),
            BTreeMap::new(),
            format!("sha256:{}", "b".repeat(64)),
            "js-offline-v2".into(),
            30,
        )
        .unwrap();
        let native = NativeDependencies {
            kind: NativeKind::Deno,
            platform: NativePlatform {
                os: "linux".into(),
                arch: "arm64".into(),
                abi: "gnu".into(),
            },
            preparation_sha256: v["preparation_sha256"].as_str().unwrap().into(),
            source_sha256: v["source_sha256"].as_str().unwrap().into(),
            dependencies_toml: None,
            dependencies_manifest: None,
        };
        let job = job
            .with_native_dependency_bundle(bundle.root().into(), native)
            .unwrap();
        assert!(job.matches_bundle(&bundle));
        let bytes = job.to_transport().unwrap();
        assert!(
            PreparedJob::from_transport(&bytes)
                .unwrap()
                .matches_bundle(&bundle)
        );
        let mut wrong: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
        wrong["source"] = serde_json::json!("export default 41;");
        assert!(PreparedJob::from_transport(&serde_json::to_vec(&wrong).unwrap()).is_err());
        let legacy = PreparedJob::new(
            Language::Python,
            "print(42)".into(),
            BTreeMap::new(),
            format!("sha256:{}", "a".repeat(64)),
            "python-v1".into(),
            30,
        )
        .unwrap();
        let mut value: serde_json::Value =
            serde_json::from_slice(&legacy.to_transport().unwrap()).unwrap();
        value["native_dependencies"] = serde_json::Value::Null;
        assert!(PreparedJob::from_transport(&serde_json::to_vec(&value).unwrap()).is_err());
    }
}

fn workspace_identity_field<'de, D>(
    deserializer: D,
) -> Result<Option<super::workspace::WorkspaceBinding>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    super::workspace::WorkspaceBinding::deserialize(deserializer).map(Some)
}

fn platform_client_identity_field<'de, D: serde::Deserializer<'de>>(
    deserializer: D,
) -> Result<Option<super::platform_client_binding::PlatformClientBinding>, D::Error> {
    super::platform_client_binding::PlatformClientBinding::deserialize(deserializer).map(Some)
}

#[cfg(test)]
mod node_manifest_tests {
    use super::*;

    fn node_native(manifest: &str) -> NativeDependencies {
        NativeDependencies {
            kind: NativeKind::Node,
            platform: NativePlatform {
                os: "linux".into(),
                arch: "amd64".into(),
                abi: "gnu".into(),
            },
            preparation_sha256: "4".repeat(64),
            source_sha256: hex(digest::digest(&digest::SHA256, manifest.as_bytes()).as_ref()),
            dependencies_toml: None,
            dependencies_manifest: Some(manifest.into()),
        }
    }

    fn base_job(language: Language, policy: &str) -> PreparedJob {
        PreparedJob::new(
            language,
            "return 7;".into(),
            BTreeMap::new(),
            format!("sha256:{}", "a".repeat(64)),
            policy.into(),
            10,
        )
        .unwrap()
    }

    #[test]
    fn node_manifest_matches_go_prepared_request_wire_bytes() {
        let manifest = r#"["jsr:@std/path@1.0.0","npm:@scope/pkg@>=1.0.0 <2.0.0"]"#;
        let source_sha = hex(digest::digest(&digest::SHA256, manifest.as_bytes()).as_ref());
        let expected = format!(
            r#"{{"revision":3,"language":"typescript","source":"return 7;","input":{{}},"image_digest":"sha256:{}","policy_revision":"node-native-v1","timeout_seconds":10,"dependency_bundle_sha256":"{}","native_dependencies":{{"kind":"node","platform":{{"os":"linux","arch":"arm64","abi":"gnu"}},"preparation_sha256":"{}","source_sha256":"{}","dependencies_manifest":{}}}}}"#,
            "a".repeat(64),
            "3".repeat(64),
            "4".repeat(64),
            source_sha,
            serde_json::to_string(manifest).unwrap(),
        );
        let decoded = PreparedJob::from_transport(expected.as_bytes()).unwrap();
        assert_eq!(decoded.to_transport().unwrap(), expected.as_bytes());
        assert_eq!(
            decoded
                .native_dependencies()
                .unwrap()
                .dependencies_manifest
                .as_deref(),
            Some(manifest)
        );
        assert!(
            decoded
                .native_dependencies()
                .unwrap()
                .dependencies_toml
                .is_none()
        );
    }

    #[test]
    fn node_manifest_validation_accepts_valid_and_rejects_invalid_entries() {
        let max_entry = format!("npm:{}", "a".repeat(252));
        let max_manifest = serde_json::to_string(&vec![max_entry]).unwrap();
        for valid in [
            "[]",
            r#"["npm:lodash@4.17.21"]"#,
            r#"["jsr:@std/path@1.0.0","npm:@scope/pkg@>=1.0.0 <2.0.0"]"#,
            r#"["npm:@scope/pkg/sub/file.js"]"#,
            r#"["npm:pkg@1.0.0-alpha.1+build.2"]"#,
            &max_manifest,
        ] {
            assert!(
                validate_node_dependencies_manifest(valid).is_ok(),
                "{valid}"
            );
        }

        let many: Vec<String> = (0..129).map(|i| format!("npm:pkg-{i:03}")).collect();
        let many_json = serde_json::to_string(&many).unwrap();
        let too_long = serde_json::to_string(&vec![format!("npm:{}", "a".repeat(253))]).unwrap();
        let oversized = format!(r#"["{}"]"#, "a".repeat(64 * 1024));
        for invalid in [
            "",
            "null",
            "{}",
            r#""npm:a""#,
            "[][]",
            r#"["npm:a",null]"#,
            r#"["npm:a", "npm:b"]"#,
            " []",
            "[]\n",
            r#"["npm:a\/b"]"#,
            r#"["\u006epm:a"]"#,
            r#"["npm:b","npm:a"]"#,
            r#"["npm:a","npm:a"]"#,
            r#"["pypi:requests"]"#,
            r#"["npm:"]"#,
            r#"["jsr:"]"#,
            r#"["jsr:unscoped"]"#,
            r#"["jsr:@my.scope/pkg"]"#,
            r#"["npm:.."]"#,
            r#"["npm:."]"#,
            r#"["npm:../evil"]"#,
            r#"["npm:foo/../bar"]"#,
            r#"["npm:foo/./bar"]"#,
            r#"["npm:foo/.."]"#,
            r#"["npm:foo\..\bar"]"#,
            r#"["npm:foo/"]"#,
            r#"["npm:foo//bar"]"#,
            r#"["npm:foo@"]"#,
            r#"["npm:pkg@ "]"#,
            r#"["npm:pkg@   "]"#,
            r#"["npm:pkg@."]"#,
            r#"["npm:pkg@ 1.0.0"]"#,
            r#"["npm:pkg@1.0.0 "]"#,
            r#"["npm:foo@1@2"]"#,
            "[\"npm:foo\nb\"]",
            "[\"npm:foo\0b\"]",
            "[\"npm:foo\x7f\"]",
            r#"["npm:λ"]"#,
            &too_long,
            &many_json,
            &oversized,
        ] {
            assert!(
                validate_node_dependencies_manifest(invalid).is_err(),
                "accepted invalid manifest: {invalid}"
            );
        }
    }

    #[test]
    fn native_dependencies_enforce_kind_language_and_field_mutual_exclusion() {
        let root = "3".repeat(64);
        assert!(
            base_job(Language::JavaScript, "node-native-v1")
                .with_native_dependency_bundle(root.clone(), node_native("[]"))
                .is_ok()
        );
        assert!(
            base_job(Language::TypeScript, "node-native-v1")
                .with_native_dependency_bundle(
                    root.clone(),
                    node_native(r#"["npm:is-number@7.0.0"]"#)
                )
                .is_ok()
        );
        // Wrong languages for Node.
        for lang in [Language::Rust, Language::Python] {
            assert!(
                base_job(lang, "node-native-v1")
                    .with_native_dependency_bundle(root.clone(), node_native("[]"))
                    .is_err()
            );
        }
        // Source digest mismatch (using script body hash instead of manifest hash).
        let mut bad_digest = node_native("[]");
        bad_digest.source_sha256 = hex(digest::digest(&digest::SHA256, b"return 7;").as_ref());
        assert!(
            base_job(Language::JavaScript, "node-native-v1")
                .with_native_dependency_bundle(root.clone(), bad_digest)
                .is_err()
        );
        // Both dependencies_toml and dependencies_manifest.
        let mut both = node_native("[]");
        both.dependencies_toml = Some("[dependencies]".into());
        assert!(
            base_job(Language::JavaScript, "node-native-v1")
                .with_native_dependency_bundle(root.clone(), both)
                .is_err()
        );
        // Node without manifest.
        let mut missing = node_native("[]");
        missing.dependencies_manifest = None;
        assert!(
            base_job(Language::JavaScript, "node-native-v1")
                .with_native_dependency_bundle(root.clone(), missing)
                .is_err()
        );
        // Deno with manifest.
        let mut deno_with_manifest = node_native("[]");
        deno_with_manifest.kind = NativeKind::Deno;
        deno_with_manifest.source_sha256 =
            hex(digest::digest(&digest::SHA256, b"return 7;").as_ref());
        assert!(
            base_job(Language::JavaScript, "deno-native-v2")
                .with_native_dependency_bundle(root.clone(), deno_with_manifest)
                .is_err()
        );
        // Cargo with manifest.
        let mut cargo_with_manifest = NativeDependencies {
            kind: NativeKind::Cargo,
            platform: NativePlatform {
                os: "linux".into(),
                arch: "amd64".into(),
                abi: "gnu".into(),
            },
            preparation_sha256: "4".repeat(64),
            source_sha256: hex(digest::digest(&digest::SHA256, b"[dependencies]").as_ref()),
            dependencies_toml: Some("[dependencies]".into()),
            dependencies_manifest: Some("[]".into()),
        };
        assert!(
            base_job(Language::Rust, "rust-offline-v2")
                .with_native_dependency_bundle(root.clone(), cargo_with_manifest.clone())
                .is_err()
        );
        cargo_with_manifest.dependencies_toml = None;
        assert!(
            base_job(Language::Rust, "rust-offline-v2")
                .with_native_dependency_bundle(root, cargo_with_manifest)
                .is_err()
        );
        // Wire rejects null dependencies_manifest and array value.
        let ok_wire = base_job(Language::JavaScript, "node-native-v1")
            .with_native_dependency_bundle("3".repeat(64), node_native("[]"))
            .unwrap()
            .to_transport()
            .unwrap();
        let mut null_field: serde_json::Value = serde_json::from_slice(&ok_wire).unwrap();
        null_field["native_dependencies"]["dependencies_manifest"] = serde_json::Value::Null;
        assert!(PreparedJob::from_transport(&serde_json::to_vec(&null_field).unwrap()).is_err());
        let mut array_field: serde_json::Value = serde_json::from_slice(&ok_wire).unwrap();
        array_field["native_dependencies"]["dependencies_manifest"] = serde_json::json!(["npm:a"]);
        assert!(PreparedJob::from_transport(&serde_json::to_vec(&array_field).unwrap()).is_err());
    }
}

#[cfg(test)]
#[path = "request_workspace_projection_tests.rs"]
mod workspace_projection_tests;
