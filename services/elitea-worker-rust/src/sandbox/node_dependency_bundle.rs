//! Node.js 26-owned native-v2 payload. The outer native envelope owns its root and grant binding.
use super::dependency_bundle::{DependencyBundleFile, InvalidDependencyBundle};
use super::native_bundle::NativePlatform;
use serde::{Deserialize, Serialize};

pub(crate) const NODE_RECORD_LIMIT: u64 = 8 * 1024 * 1024;
pub(crate) const NODE_ARCHIVE_LIMIT: u64 = 128 * 1024 * 1024;

#[derive(Clone, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub(crate) struct NodeProfile {
    pub(crate) preparation_image: String,
    pub(crate) execution_image: String,
    pub(crate) node_revision: String,
    pub(crate) os: String,
    pub(crate) arch: String,
    pub(crate) policy_revision: String,
}

#[derive(Clone, Copy, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(rename_all = "lowercase")]
pub(crate) enum NodeObjectRole {
    Record,
    Archive,
}

#[derive(Clone, Deserialize, Serialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub(crate) struct NodeObject {
    pub(crate) role: NodeObjectRole,
    pub(crate) name: String,
    pub(crate) bytes: u64,
    pub(crate) sha256: String,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct NodePayload {
    pub(crate) revision: u8,
    pub(crate) preparation_sha256: String,
    pub(crate) declaration_sha256: String,
    pub(crate) profile: NodeProfile,
    pub(crate) objects: [NodeObject; 2],
    #[serde(skip)]
    wire_files: Vec<DependencyBundleFile>,
}

fn sha256(value: &str) -> bool {
    value.len() == 64
        && value
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

fn image(value: &str) -> bool {
    value.strip_prefix("sha256:").is_some_and(sha256)
}

fn identifier(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 128
        && value
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
}

/// `X.Y.Z` with no leading zeros and major version `26`: matches
/// `node_bundle.mjs::isNode26Revision` and Go `nativeNodeRevision`.
pub(crate) fn is_node_26_revision(value: &str) -> bool {
    value.starts_with("26.")
        && value.len() <= 32
        && value.split('.').count() == 3
        && value.split('.').all(|part| {
            !part.is_empty()
                && part.bytes().all(|b| b.is_ascii_digit())
                && (part == "0" || !part.starts_with('0'))
        })
}

impl NodePayload {
    /// Decode typed bytes before constructing the root-bound envelope.
    pub(crate) fn from_bytes(bytes: &[u8]) -> Result<Self, InvalidDependencyBundle> {
        if bytes.len() > 128 * 1024 {
            return Err(InvalidDependencyBundle);
        }
        let mut payload: Self =
            serde_json::from_slice(bytes).map_err(|_| InvalidDependencyBundle)?;
        payload.validate()?;
        payload.wire_files = payload
            .objects
            .iter()
            .map(|object| DependencyBundleFile {
                name: object.name.clone(),
                bytes: object.bytes,
                sha256: object.sha256.clone(),
            })
            .collect();
        Ok(payload)
    }

    pub(crate) fn validate(&self) -> Result<(), InvalidDependencyBundle> {
        if self.revision != 1
            || !sha256(&self.preparation_sha256)
            || !sha256(&self.declaration_sha256)
            || !image(&self.profile.preparation_image)
            || !image(&self.profile.execution_image)
            || !is_node_26_revision(&self.profile.node_revision)
            || self.profile.os != "linux"
            || !matches!(self.profile.arch.as_str(), "amd64" | "arm64")
            || !identifier(&self.profile.policy_revision)
        {
            return Err(InvalidDependencyBundle);
        }
        for (index, object) in self.objects.iter().enumerate() {
            let (role, limit) = if index == 0 {
                (NodeObjectRole::Record, NODE_RECORD_LIMIT)
            } else {
                (NodeObjectRole::Archive, NODE_ARCHIVE_LIMIT)
            };
            if object.role != role
                || object.bytes == 0
                || object.bytes > limit
                || !sha256(&object.sha256)
                || object.name != format!("{}.blob", object.sha256)
            {
                return Err(InvalidDependencyBundle);
            }
        }
        if self.objects[0].name == self.objects[1].name {
            return Err(InvalidDependencyBundle);
        }
        Ok(())
    }

    pub(crate) fn parse(value: &serde_json::Value) -> Result<Self, InvalidDependencyBundle> {
        Self::from_bytes(&serde_json::to_vec(value).map_err(|_| InvalidDependencyBundle)?)
    }

    pub(crate) fn files(&self) -> &[DependencyBundleFile] {
        &self.wire_files
    }

    pub(crate) fn validate_binding(
        &self,
        preparation: &str,
        source: &str,
        platform: &NativePlatform,
        execution_image: &str,
        policy: &str,
    ) -> Result<(), InvalidDependencyBundle> {
        self.validate()?;
        if self.preparation_sha256 != preparation
            || self.declaration_sha256 != source
            || self.profile.os != platform.os
            || self.profile.arch != platform.arch
            || platform.abi != "gnu"
            || self.profile.execution_image != execution_image
            || self.profile.policy_revision != policy
        {
            return Err(InvalidDependencyBundle);
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn payload(arch: &str, node_revision: &str) -> NodePayload {
        NodePayload {
            revision: 1,
            preparation_sha256: "e7".repeat(32),
            declaration_sha256: "d3".repeat(32),
            profile: NodeProfile {
                preparation_image: format!("sha256:{}", "a".repeat(64)),
                execution_image: format!("sha256:{}", "b".repeat(64)),
                node_revision: node_revision.into(),
                os: "linux".into(),
                arch: arch.into(),
                policy_revision: "node-native-v1".into(),
            },
            wire_files: Vec::new(),
            objects: [
                NodeObject {
                    role: NodeObjectRole::Record,
                    name: format!("{}.blob", "e".repeat(64)),
                    bytes: 1024,
                    sha256: "e".repeat(64),
                },
                NodeObject {
                    role: NodeObjectRole::Archive,
                    name: format!("{}.blob", "f".repeat(64)),
                    bytes: 4096,
                    sha256: "f".repeat(64),
                },
            ],
        }
    }

    #[test]
    fn validates_node_26_revisions_bounds_and_bindings() {
        for valid in ["26.0.0", "26.1.0", "26.15.1", "26.12.34"] {
            assert!(is_node_26_revision(valid), "{valid}");
        }
        for invalid in [
            "",
            "24.14.0",
            "25.0.0",
            "27.0.0",
            "260.0.0",
            "026.0.0",
            "26.01.0",
            "26.0.01",
            "26.1",
            "26.1.0.0",
            "26.1.0-rc.1",
            "26.1.0 ",
            "latest",
        ] {
            assert!(!is_node_26_revision(invalid), "{invalid:?}");
        }

        for arch in ["amd64", "arm64"] {
            let p = payload(arch, "26.15.1");
            p.validate_binding(
                &"e7".repeat(32),
                &"d3".repeat(32),
                &NativePlatform {
                    os: "linux".into(),
                    arch: arch.into(),
                    abi: "gnu".into(),
                },
                &format!("sha256:{}", "b".repeat(64)),
                "node-native-v1",
            )
            .unwrap();
        }

        let p = payload("amd64", "26.0.0");
        assert!(
            p.validate_binding(
                &"e7".repeat(32),
                &"d3".repeat(32),
                &NativePlatform {
                    os: "linux".into(),
                    arch: "arm64".into(),
                    abi: "gnu".into(),
                },
                &format!("sha256:{}", "b".repeat(64)),
                "node-native-v1",
            )
            .is_err()
        );

        let mut changed = payload("amd64", "26.0.0");
        changed.objects.swap(0, 1);
        assert!(changed.validate().is_err());

        changed = payload("amd64", "26.0.0");
        changed.objects[0].bytes = 0;
        assert!(changed.validate().is_err());

        changed = payload("amd64", "26.0.0");
        changed.objects[0].bytes = NODE_RECORD_LIMIT + 1;
        assert!(changed.validate().is_err());

        changed = payload("amd64", "26.0.0");
        changed.objects[1].bytes = NODE_ARCHIVE_LIMIT + 1;
        assert!(changed.validate().is_err());

        changed = payload("amd64", "26.0.0");
        changed.objects[1].name = changed.objects[0].name.clone();
        changed.objects[1].sha256 = changed.objects[0].sha256.clone();
        assert!(changed.validate().is_err());

        changed = payload("amd64", "26.0.0");
        changed.objects[0].name = "../../record.json".into();
        assert!(changed.validate().is_err());

        changed = payload("amd64", "26.0.0");
        changed.objects[0].bytes = NODE_RECORD_LIMIT;
        changed.objects[1].bytes = NODE_ARCHIVE_LIMIT;
        assert!(changed.validate().is_ok());

        let bytes = serde_json::to_vec(&payload("amd64", "26.0.0")).unwrap();
        let mut with_target: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
        with_target["profile"]["target"] = serde_json::json!("x86_64-unknown-linux-gnu");
        assert!(NodePayload::from_bytes(&serde_json::to_vec(&with_target).unwrap()).is_err());

        let duplicate = String::from_utf8(bytes).unwrap().replacen(
            "\"revision\":1",
            "\"revision\":1,\"revision\":1",
            1,
        );
        assert!(NodePayload::from_bytes(duplicate.as_bytes()).is_err());
    }
}
