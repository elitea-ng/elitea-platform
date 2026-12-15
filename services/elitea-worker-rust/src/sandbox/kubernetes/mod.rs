//! Kubernetes workload contract. The API adapter must preserve this identity
//! and must not treat Pod disappearance as proof that execution stopped.
pub mod browser_session;
pub mod client;
#[cfg(test)]
mod live_tests;
pub mod runtime;
pub mod runtime_class;
mod workspace;
pub mod workspace_run;

use serde_json::{Value, json};
use std::collections::BTreeMap;

const FINALIZER: &str = "sandbox.elitea.ai/receipt";

/// Deployment policy, never populated from model-generated Code arguments.
pub struct PodPolicy {
    pub namespace: String,
    pub image: String,
    pub runtime_class: String,
    pub node_selector: BTreeMap<String, String>,
    pub memory_bytes: u64,
    pub workspace_bytes: u64,
    pub cpu_millis: u32,
    pub timeout_seconds: u32,
}

#[derive(Debug, thiserror::Error)]
#[error("Kubernetes sandbox policy or workload identity is invalid")]
pub struct InvalidWorkload;

/// Keep full fingerprints in annotations. Label values cannot hold 64 hex digits.
pub struct PodIdentity {
    name: String,
    job: String,
    request: String,
}

impl PodIdentity {
    #[must_use]
    pub fn new(job: &[u8; 32], request: &[u8; 32]) -> Self {
        let job = hex(job);
        // The full fingerprint below detects the unlikely truncated-name collision.
        let name = format!("elitea-code-{}", &job[..48]);
        Self {
            name,
            job,
            request: hex(request),
        }
    }
}

fn hex(bytes: &[u8; 32]) -> String {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";
    bytes
        .iter()
        .flat_map(|b| {
            [
                char::from(DIGITS[usize::from(b >> 4)]),
                char::from(DIGITS[usize::from(b & 15)]),
            ]
        })
        .collect()
}

fn dns_label(value: &str) -> bool {
    !value.is_empty()
        && value.len() <= 63
        && value.as_bytes()[0].is_ascii_lowercase()
        && value.as_bytes()[value.len() - 1].is_ascii_alphanumeric()
        && value
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
}

impl PodPolicy {
    /// Build an inert Pod. Code and input travel through authenticated exec stdin,
    /// never Pod metadata, environment variables, command arguments, or `ConfigMaps`.
    /// # Errors
    /// Rejects mutable images, missing isolation placement, and unbounded resources.
    pub fn workload(&self, identity: &PodIdentity) -> Result<Value, InvalidWorkload> {
        let pinned = self
            .image
            .rsplit_once("@sha256:")
            .is_some_and(|(name, digest)| {
                !name.is_empty()
                    && !name.chars().any(char::is_whitespace)
                    && digest.len() == 64
                    && digest
                        .bytes()
                        .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
            });
        if !pinned
            || !dns_label(&self.namespace)
            || !dns_label(&self.runtime_class)
            || self.node_selector.is_empty()
            || self.node_selector.len() > 16
            || self
                .node_selector
                .iter()
                .any(|(k, v)| k.is_empty() || k.len() > 253 || v.is_empty() || v.len() > 63)
            || self.memory_bytes < 64 * 1024 * 1024
            || self.memory_bytes > 64 * 1024 * 1024 * 1024
            || !(256 * 1024 * 1024..=4 * 1024 * 1024 * 1024).contains(&self.workspace_bytes)
            || self.workspace_bytes > 256 * 1024 * 1024 && self.workspace_bytes > self.memory_bytes
            || self.cpu_millis == 0
            || self.cpu_millis > 256_000
            || self.timeout_seconds == 0
            || self.timeout_seconds > 3600
        {
            return Err(InvalidWorkload);
        }
        let resources = json!({"cpu": format!("{}m", self.cpu_millis), "memory": self.memory_bytes.to_string()});
        Ok(json!({
            "apiVersion":"v1", "kind":"Pod",
            "metadata": {
                "name":identity.name, "namespace":self.namespace,
                "labels":{"app.kubernetes.io/component":"sandbox-execution"},
                "annotations":{"sandbox.elitea.ai/job":identity.job,"sandbox.elitea.ai/request":identity.request},
                "finalizers":[FINALIZER]
            },
            "spec": {
                "restartPolicy":"Never", "automountServiceAccountToken":false,
                "serviceAccountName":"elitea-code",
                "enableServiceLinks":false, "hostNetwork":false, "hostPID":false, "hostIPC":false,
                "runtimeClassName":self.runtime_class, "nodeSelector":self.node_selector,
                "terminationGracePeriodSeconds":5,
                "activeDeadlineSeconds":self.timeout_seconds + 60,
                "securityContext":{"runAsNonRoot":true,"runAsUser":10001,"runAsGroup":10001,
                    "fsGroup":10001,"seccompProfile":{"type":"RuntimeDefault"}},
                "containers":[{
                    "name":"code", "image":self.image, "imagePullPolicy":"Never",
                    "command":["/bin/sh","-c","while [ ! -f /workspace/.elitea-dispatch ]; do sleep 0.1; done; exec /usr/local/bin/elitea-code-runner"],
                    "resources":{"requests":resources,"limits":resources},
                    "env":[
                        {"name":"ELITEA_SANDBOX_POD_UID","valueFrom":{"fieldRef":{"fieldPath":"metadata.uid"}}},
                        {"name":"ELITEA_SANDBOX_REQUEST","valueFrom":{"fieldRef":{"fieldPath":"metadata.annotations['sandbox.elitea.ai/request']"}}}
                    ],
                    "securityContext":{"allowPrivilegeEscalation":false,"readOnlyRootFilesystem":true,"capabilities":{"drop":["ALL"]}},
                    "volumeMounts":[{"name":"workspace","mountPath":"/workspace"},{"name":"tmp","mountPath":"/tmp"}]
                }],
                "volumes":[{"name":"workspace","emptyDir":{"medium":"Memory","sizeLimit":if self.workspace_bytes==256*1024*1024{"256Mi".into()}else{self.workspace_bytes.to_string()}}},
                    {"name":"tmp","emptyDir":{"medium":"Memory","sizeLimit":"64Mi"}}]
            }
        }))
    }

    /// Build an air-gapped `RuntimeClass: gvisor` Pod for `run_skill_script`.
    ///
    /// # Errors
    /// Rejects non-isolating `runtime_class`, mutable images, invalid bounds, or
    /// malformed skill-script specifications.
    pub fn skill_script_workload(
        &self,
        identity: &PodIdentity,
        spec: &crate::sandbox::skill_script::SkillScriptSpec,
    ) -> Result<Value, InvalidWorkload> {
        if spec.validate().is_err() {
            return Err(InvalidWorkload);
        }
        let mut base = self.workload(identity)?;
        let spec_digest = hex(&spec.canonical_digest());
        base["metadata"]["labels"] = json!({
            "app.kubernetes.io/component": "sandbox-execution",
            "sandbox.elitea.ai/mode": "skill-script",
        });
        base["metadata"]["annotations"]["sandbox.elitea.ai/skill-script-sha256"] =
            Value::String(spec_digest);
        base["metadata"]["annotations"]["sandbox.elitea.ai/manifest-sha256"] =
            Value::String(spec.manifest_sha256.clone());
        base["spec"]["activeDeadlineSeconds"] =
            Value::from(u64::from(spec.timeout_seconds).saturating_add(15));
        base["spec"]["securityContext"] = json!({
            "runAsNonRoot": true,
            "runAsUser": crate::sandbox::skill_script::SKILL_SCRIPT_UID,
            "runAsGroup": crate::sandbox::skill_script::SKILL_SCRIPT_GID,
            "fsGroup": crate::sandbox::skill_script::SKILL_SCRIPT_GID,
            "seccompProfile": {"type": "RuntimeDefault"},
        });
        base["spec"]["containers"][0]["env"] = json!([]);
        base["spec"]["containers"][0]["securityContext"] = json!({
            "allowPrivilegeEscalation": false,
            "readOnlyRootFilesystem": true,
            "capabilities": {"drop": ["ALL"]},
        });
        let (code_mounts, hydrator_mounts, volumes) =
            skill_script_volumes(spec.dependency_bundle_sha256.is_some());
        base["spec"]["containers"][0]["volumeMounts"] = Value::Array(code_mounts);
        base["spec"]["initContainers"] =
            json!([skill_hydrator_container(&self.image, &hydrator_mounts)]);
        if let Some(containers) = base["spec"]["containers"].as_array_mut() {
            containers.push(skill_harvester_container(&self.image));
        }
        base["spec"]["volumes"] = Value::Array(volumes);
        Ok(base)
    }
}

/// Default-deny `NetworkPolicy` applied in the execution namespace for skill
/// script sandboxes (blocks all ingress and egress).
///
/// # Errors
/// Rejects invalid Kubernetes namespace DNS labels.
pub fn skill_script_deny_network_policy(namespace: &str) -> Result<Value, InvalidWorkload> {
    if !dns_label(namespace) {
        return Err(InvalidWorkload);
    }
    Ok(json!({
        "apiVersion": "networking.k8s.io/v1",
        "kind": "NetworkPolicy",
        "metadata": {
            "name": "elitea-skill-script-deny-all",
            "namespace": namespace,
        },
        "spec": {
            "podSelector": {
                "matchLabels": {
                    "sandbox.elitea.ai/mode": "skill-script"
                }
            },
            "policyTypes": ["Ingress", "Egress"],
            "ingress": [],
            "egress": [],
        }
    }))
}

/// Retain the original UID across observation and deletion. A same-name Pod is
/// not an interchangeable execution, even when a controller recreates it.
/// # Errors
/// Rejects a missing or mismatched runtime identity.
pub fn confirmed_terminated(
    pod: &Value,
    identity: &PodIdentity,
    uid: &str,
) -> Result<bool, InvalidWorkload> {
    if uid.is_empty()
        || pod.pointer("/metadata/uid").and_then(Value::as_str) != Some(uid)
        || pod.pointer("/metadata/name").and_then(Value::as_str) != Some(identity.name.as_str())
        || pod
            .pointer("/metadata/annotations/sandbox.elitea.ai~1job")
            .and_then(Value::as_str)
            != Some(identity.job.as_str())
        || pod
            .pointer("/metadata/annotations/sandbox.elitea.ai~1request")
            .and_then(Value::as_str)
            != Some(identity.request.as_str())
    {
        return Err(InvalidWorkload);
    }
    if workspace::stopped_before_code(pod) {
        return Ok(true);
    }
    let Some(statuses) = pod
        .pointer("/status/containerStatuses")
        .and_then(Value::as_array)
    else {
        return Ok(false);
    };
    let is_skill_script = pod
        .pointer("/metadata/labels/sandbox.elitea.ai~1mode")
        .and_then(Value::as_str)
        == Some("skill-script");
    if is_skill_script {
        return Ok(statuses.iter().any(|status| {
            status.get("name").and_then(Value::as_str) == Some("code")
                && status
                    .pointer("/state/terminated/exitCode")
                    .and_then(Value::as_i64)
                    .is_some()
        }));
    }
    Ok(statuses.len() == 1
        && statuses[0].get("name").and_then(Value::as_str) == Some("code")
        && statuses[0]
            .pointer("/state/terminated/exitCode")
            .and_then(Value::as_i64)
            .is_some())
}

fn skill_script_volumes(with_wheels: bool) -> (Vec<Value>, Vec<Value>, Vec<Value>) {
    let mut code_mounts = vec![
        json!({"name": "workspace", "mountPath": "/workspace", "readOnly": false}),
        json!({"name": "skill", "mountPath": "/workspace/skill", "readOnly": true}),
        json!({"name": "in", "mountPath": "/workspace/in", "readOnly": true}),
        json!({"name": "out", "mountPath": "/workspace/out", "readOnly": false}),
        json!({"name": "tmp", "mountPath": "/workspace/tmp", "readOnly": false}),
    ];
    let mut hydrator_mounts = vec![
        json!({"name": "workspace", "mountPath": "/workspace", "readOnly": false}),
        json!({"name": "skill", "mountPath": "/workspace/skill", "readOnly": false}),
        json!({"name": "in", "mountPath": "/workspace/in", "readOnly": false}),
    ];
    let mut volumes = vec![
        json!({"name": "workspace", "emptyDir": {"medium": "Memory", "sizeLimit": "32Mi"}}),
        json!({"name": "skill", "emptyDir": {"medium": "Memory", "sizeLimit": "32Mi"}}),
        json!({"name": "in", "emptyDir": {"medium": "Memory", "sizeLimit": "64Mi"}}),
        json!({"name": "out", "emptyDir": {"medium": "Memory", "sizeLimit": "50Mi"}}),
        json!({"name": "tmp", "emptyDir": {"medium": "Memory", "sizeLimit": "64Mi"}}),
    ];
    if with_wheels {
        code_mounts
            .push(json!({"name": "wheels", "mountPath": "/workspace/wheels", "readOnly": true}));
        hydrator_mounts
            .push(json!({"name": "wheels", "mountPath": "/workspace/wheels", "readOnly": false}));
        volumes.push(
            json!({"name": "wheels", "emptyDir": {"medium": "Memory", "sizeLimit": "256Mi"}}),
        );
    }
    (code_mounts, hydrator_mounts, volumes)
}

fn skill_hydrator_container(image: &str, volume_mounts: &[Value]) -> Value {
    json!({
        "name": "skill-hydrator",
        "image": image,
        "imagePullPolicy": "Never",
        "env": [],
        "workingDir": "/workspace",
        "command": [
            "sh",
            "-c",
            "while [ ! -f /workspace/.elitea-hydrated ]; do sleep 0.1; done"
        ],
        "securityContext": {
            "allowPrivilegeEscalation": false,
            "readOnlyRootFilesystem": true,
            "capabilities": {"drop": ["ALL"]},
        },
        "resources": {
            "requests": {"cpu": "50m", "memory": "64Mi"},
            "limits": {"cpu": "250m", "memory": "128Mi"},
        },
        "volumeMounts": volume_mounts,
    })
}

fn skill_harvester_container(image: &str) -> Value {
    json!({
        "name": "output-harvester",
        "image": image,
        "imagePullPolicy": "Never",
        "env": [],
        "workingDir": "/workspace",
        "command": ["sh", "-c", "while true; do sleep 1; done"],
        "securityContext": {
            "allowPrivilegeEscalation": false,
            "readOnlyRootFilesystem": true,
            "capabilities": {"drop": ["ALL"]},
        },
        "resources": {
            "requests": {"cpu": "10m", "memory": "16Mi"},
            "limits": {"cpu": "50m", "memory": "64Mi"},
        },
        "volumeMounts": [
            {"name": "out", "mountPath": "/workspace/out", "readOnly": true},
        ],
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    fn policy() -> PodPolicy {
        PodPolicy {
            namespace: "sandbox".into(),
            image: format!("registry.example/runtime@sha256:{}", "a".repeat(64)),
            runtime_class: "sandbox".into(),
            node_selector: BTreeMap::from([("sandbox".into(), "true".into())]),
            memory_bytes: 512 * 1024 * 1024,
            workspace_bytes: 256 * 1024 * 1024,
            cpu_millis: 1000,
            timeout_seconds: 120,
        }
    }
    #[test]
    fn pod_has_no_retry_controller_or_credential_mount_and_requires_warm_image() {
        let pod = policy()
            .workload(&PodIdentity::new(&[1; 32], &[2; 32]))
            .unwrap();
        assert_eq!(pod["kind"], "Pod");
        assert_eq!(pod["spec"]["restartPolicy"], "Never");
        assert_eq!(pod["spec"]["automountServiceAccountToken"], false);
        assert_eq!(pod["spec"]["serviceAccountName"], "elitea-code");
        assert_eq!(pod["spec"]["containers"][0]["imagePullPolicy"], "Never");
        assert_eq!(
            pod["spec"]["containers"][0]["resources"]["limits"]["cpu"],
            "1000m"
        );
        assert!(pod["metadata"]["ownerReferences"].is_null());
        assert_eq!(pod["metadata"]["finalizers"][0], FINALIZER);
    }
    #[test]
    fn rejects_missing_placement_mutable_image_and_unbounded_resources() {
        let id = PodIdentity::new(&[1; 32], &[2; 32]);
        let mut p = policy();
        p.image = "runtime:latest".into();
        assert!(p.workload(&id).is_err());
        let mut p = policy();
        p.node_selector.clear();
        assert!(p.workload(&id).is_err());
        let mut p = policy();
        p.cpu_millis = 0;
        assert!(p.workload(&id).is_err());
        let mut p = policy();
        p.timeout_seconds = 3601;
        assert!(p.workload(&id).is_err());
    }
    #[test]
    fn deletion_phase_and_missing_status_do_not_confirm_termination() {
        let id = PodIdentity::new(&[1; 32], &[2; 32]);
        let mut pod = policy().workload(&id).unwrap();
        pod["metadata"]["uid"] = json!("original");
        pod["metadata"]["deletionTimestamp"] = json!("2026-09-29T00:00:00Z");
        pod["status"] = json!({"phase":"Failed"});
        assert!(!confirmed_terminated(&pod, &id, "original").unwrap());
        pod["status"]["containerStatuses"] =
            json!([{"name":"code","state":{"terminated":{"exitCode":137}}}]);
        assert!(confirmed_terminated(&pod, &id, "original").unwrap());
        assert!(confirmed_terminated(&pod, &id, "replacement").is_err());
        assert!(confirmed_terminated(&Value::Null, &id, "original").is_err());
    }

    #[test]
    fn skill_script_workload_enforces_gvisor_non_root_65534_ro_mounts_empty_env_and_network_policy()
    {
        let mut p = policy();
        p.runtime_class = "gvisor".into();
        let spec = crate::sandbox::skill_script::SkillScriptSpec {
            skill_version_id: 99,
            manifest_sha256: "a".repeat(64),
            script_path: "scripts/analyze.py".into(),
            args: vec!["--flag".into()],
            input_artifacts: vec![],
            env_empty: true,
            network_none: true,
            dependency_bundle_sha256: None,
            timeout_seconds: 30,
            stdin_sha256: None,
        };
        let pod = p
            .skill_script_workload(&PodIdentity::new(&[1; 32], &[2; 32]), &spec)
            .unwrap();
        assert_eq!(pod["spec"]["runtimeClassName"], "gvisor");
        assert_eq!(pod["spec"]["automountServiceAccountToken"], false);
        assert_eq!(pod["spec"]["hostNetwork"], false);
        assert_eq!(pod["spec"]["securityContext"]["runAsNonRoot"], true);
        assert_eq!(pod["spec"]["securityContext"]["runAsUser"], 65534);
        assert_eq!(pod["spec"]["securityContext"]["runAsGroup"], 65534);
        assert_eq!(pod["spec"]["securityContext"]["fsGroup"], 65534);
        let container = &pod["spec"]["containers"][0];
        assert_eq!(container["env"], json!([]));
        assert_eq!(container["securityContext"]["readOnlyRootFilesystem"], true);
        assert_eq!(
            container["securityContext"]["allowPrivilegeEscalation"],
            false
        );
        assert_eq!(
            container["securityContext"]["capabilities"]["drop"],
            json!(["ALL"])
        );
        let mounts = container["volumeMounts"].as_array().unwrap();
        for (path, expected_ro) in [
            ("/workspace", false),
            ("/workspace/skill", true),
            ("/workspace/in", true),
            ("/workspace/out", false),
            ("/workspace/tmp", false),
        ] {
            let m = mounts
                .iter()
                .find(|m| m["mountPath"] == path)
                .unwrap_or_else(|| panic!("missing mount {path}"));
            assert_eq!(m["readOnly"], expected_ro, "readOnly mismatch for {path}");
        }
        assert_eq!(mounts.len(), 5, "unexpected mount count on code container");
        let volume_names: Vec<_> = pod["spec"]["volumes"]
            .as_array()
            .unwrap()
            .iter()
            .filter_map(|v| v["name"].as_str())
            .collect();
        assert_eq!(volume_names, vec!["workspace", "skill", "in", "out", "tmp"]);

        let policy = skill_script_deny_network_policy("sandbox").unwrap();
        assert_eq!(policy["kind"], "NetworkPolicy");
        assert_eq!(policy["spec"]["policyTypes"], json!(["Ingress", "Egress"]));
        assert_eq!(policy["spec"]["ingress"], json!([]));
        assert_eq!(policy["spec"]["egress"], json!([]));
    }

    #[test]
    fn skill_script_workload_mounts_wheels_readonly_when_bundle_present() {
        let mut p = policy();
        p.runtime_class = "gvisor".into();
        let spec = crate::sandbox::skill_script::SkillScriptSpec {
            skill_version_id: 99,
            manifest_sha256: "a".repeat(64),
            script_path: "scripts/analyze.py".into(),
            args: vec!["--flag".into()],
            input_artifacts: vec![],
            env_empty: true,
            network_none: true,
            dependency_bundle_sha256: Some("b".repeat(64)),
            timeout_seconds: 30,
            stdin_sha256: None,
        };
        let wheels_pod = p
            .skill_script_workload(&PodIdentity::new(&[1; 32], &[2; 32]), &spec)
            .unwrap();
        let wheels_mount = wheels_pod["spec"]["containers"][0]["volumeMounts"]
            .as_array()
            .unwrap()
            .iter()
            .find(|m| m["mountPath"] == "/workspace/wheels")
            .unwrap();
        assert_eq!(wheels_mount["readOnly"], true);
        let hydrator_wheels = wheels_pod["spec"]["initContainers"][0]["volumeMounts"]
            .as_array()
            .unwrap()
            .iter()
            .find(|m| m["mountPath"] == "/workspace/wheels")
            .unwrap();
        assert_eq!(hydrator_wheels["readOnly"], false);
        assert!(
            wheels_pod["spec"]["volumes"]
                .as_array()
                .unwrap()
                .iter()
                .any(|v| v["name"] == "wheels")
        );
    }
}
