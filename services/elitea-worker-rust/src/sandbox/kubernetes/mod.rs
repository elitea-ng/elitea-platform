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

use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use std::collections::BTreeMap;

const FINALIZER: &str = "sandbox.elitea.ai/receipt";
pub const MIN_STARTUP_TIMEOUT_SECONDS: u32 = 15;
pub const MAX_STARTUP_TIMEOUT_SECONDS: u32 = 600;
const MAX_TOLERATIONS: usize = 16;
const MAX_IMAGE_PULL_SECRETS: usize = 8;

/// Allowed pull policies for immutable `@sha256:`-pinned sandbox Pods.
///
/// A profile that does not name a policy keeps `Never` (the behavior before
/// this knob existed); profiles for autoscaling clusters opt in explicitly.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, Serialize)]
pub enum ImagePullPolicy {
    /// Pull only when absent on the node (works on Autopilot, Karpenter, and warm pools).
    IfNotPresent,
    /// Require the image to be pre-cached on the node (`sandboxImageWarmup`).
    #[default]
    Never,
}

impl ImagePullPolicy {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::IfNotPresent => "IfNotPresent",
            Self::Never => "Never",
        }
    }
}

/// Kubernetes toleration operator.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Deserialize, Serialize)]
pub enum TolerationOperator {
    #[default]
    Equal,
    Exists,
}

impl TolerationOperator {
    const fn as_str(self) -> &'static str {
        match self {
            Self::Equal => "Equal",
            Self::Exists => "Exists",
        }
    }
}

/// Kubernetes toleration effect.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Deserialize, Serialize)]
pub enum TolerationEffect {
    NoSchedule,
    PreferNoSchedule,
    NoExecute,
}

impl TolerationEffect {
    const fn as_str(self) -> &'static str {
        match self {
            Self::NoSchedule => "NoSchedule",
            Self::PreferNoSchedule => "PreferNoSchedule",
            Self::NoExecute => "NoExecute",
        }
    }
}

/// Strict operator-supplied Pod toleration for tainted sandbox node pools.
#[derive(Debug, Clone, PartialEq, Eq, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct PodToleration {
    #[serde(default)]
    pub key: Option<String>,
    #[serde(default)]
    pub operator: TolerationOperator,
    #[serde(default)]
    pub value: Option<String>,
    #[serde(default)]
    pub effect: Option<TolerationEffect>,
}

impl PodToleration {
    #[must_use]
    pub fn validate(&self) -> bool {
        let valid_token = |text: &str, max_len: usize| {
            text.len() <= max_len && !text.chars().any(|c| c.is_whitespace() || c.is_control())
        };
        if self
            .key
            .as_deref()
            .is_some_and(|key| key.is_empty() || !valid_token(key, 253))
        {
            return false;
        }
        if self
            .value
            .as_deref()
            .is_some_and(|value| !valid_token(value, 63))
        {
            return false;
        }
        match self.operator {
            TolerationOperator::Exists => self.value.is_none(),
            TolerationOperator::Equal => self.key.is_some(),
        }
    }

    #[must_use]
    pub fn to_json(&self) -> Value {
        let mut obj = serde_json::Map::new();
        if let Some(key) = &self.key {
            obj.insert("key".into(), Value::String(key.clone()));
        }
        obj.insert(
            "operator".into(),
            Value::String(self.operator.as_str().into()),
        );
        if let Some(value) = &self.value {
            obj.insert("value".into(), Value::String(value.clone()));
        }
        if let Some(effect) = self.effect {
            obj.insert("effect".into(), Value::String(effect.as_str().into()));
        }
        Value::Object(obj)
    }
}

/// Deployment policy, never populated from model-generated Code arguments.
pub struct PodPolicy {
    pub namespace: String,
    pub image: String,
    pub runtime_class: String,
    pub node_selector: BTreeMap<String, String>,
    pub tolerations: Vec<PodToleration>,
    pub image_pull_policy: ImagePullPolicy,
    pub image_pull_secrets: Vec<String>,
    /// `None` keeps the fixed waits and Pod deadlines of profiles written
    /// before this knob existed; `Some` is an explicit operator choice.
    pub startup_timeout_seconds: Option<u32>,
    /// Admit an empty `node_selector` (GKE Autopilot picks nodes through the
    /// runtime class). Without this opt-in an empty selector is rejected.
    pub allow_empty_node_selector: bool,
    /// Use the larger output-harvester requests and limits. Profiles written
    /// before this knob existed keep the original, smaller ones.
    pub expanded_harvester_resources: bool,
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
    /// Wait for a cold Pod: the explicit value, else the caller's legacy wait.
    pub(super) fn startup_timeout(&self, legacy: std::time::Duration) -> std::time::Duration {
        self.startup_timeout_seconds.map_or(legacy, |seconds| {
            std::time::Duration::from_secs(u64::from(seconds))
        })
    }

    /// Seconds added to the Pod deadline for scheduling and image pull.
    fn startup_allowance(&self) -> u64 {
        self.startup_timeout_seconds.map_or(0, u64::from)
    }

    fn insert_scheduling(&self, spec: &mut serde_json::Map<String, Value>) {
        if !self.node_selector.is_empty() {
            spec.insert("nodeSelector".into(), json!(self.node_selector));
        }
        if !self.tolerations.is_empty() {
            spec.insert(
                "tolerations".into(),
                Value::Array(
                    self.tolerations
                        .iter()
                        .map(PodToleration::to_json)
                        .collect(),
                ),
            );
        }
        if !self.image_pull_secrets.is_empty() {
            spec.insert(
                "imagePullSecrets".into(),
                Value::Array(
                    self.image_pull_secrets
                        .iter()
                        .map(|name| json!({"name": name}))
                        .collect(),
                ),
            );
        }
    }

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
            || (self.node_selector.is_empty() && !self.allow_empty_node_selector)
            || self.node_selector.len() > 16
            || self
                .node_selector
                .iter()
                .any(|(k, v)| k.is_empty() || k.len() > 253 || v.is_empty() || v.len() > 63)
            || self.tolerations.len() > MAX_TOLERATIONS
            || self.tolerations.iter().any(|t| !t.validate())
            || self.image_pull_secrets.len() > MAX_IMAGE_PULL_SECRETS
            || self.image_pull_secrets.iter().any(|s| !dns_label(s))
            || self.startup_timeout_seconds.is_some_and(|seconds| {
                !(MIN_STARTUP_TIMEOUT_SECONDS..=MAX_STARTUP_TIMEOUT_SECONDS).contains(&seconds)
            })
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
        let active_deadline = u64::from(self.timeout_seconds)
            .saturating_add(self.startup_allowance())
            .saturating_add(60);
        let mut spec = serde_json::Map::new();
        spec.insert("restartPolicy".into(), json!("Never"));
        spec.insert("automountServiceAccountToken".into(), json!(false));
        spec.insert("serviceAccountName".into(), json!("elitea-code"));
        spec.insert("enableServiceLinks".into(), json!(false));
        spec.insert("hostNetwork".into(), json!(false));
        spec.insert("hostPID".into(), json!(false));
        spec.insert("hostIPC".into(), json!(false));
        spec.insert("runtimeClassName".into(), json!(self.runtime_class));
        self.insert_scheduling(&mut spec);
        spec.insert("terminationGracePeriodSeconds".into(), json!(5));
        spec.insert("activeDeadlineSeconds".into(), json!(active_deadline));
        spec.insert(
            "securityContext".into(),
            json!({"runAsNonRoot":true,"runAsUser":10001,"runAsGroup":10001,
                "fsGroup":10001,"seccompProfile":{"type":"RuntimeDefault"}}),
        );
        spec.insert(
            "containers".into(),
            json!([{
                "name":"code", "image":self.image, "imagePullPolicy":self.image_pull_policy.as_str(),
                "command":["/bin/sh","-c","while [ ! -f /workspace/.elitea-dispatch ]; do sleep 0.1; done; exec /usr/local/bin/elitea-code-runner"],
                "resources":{"requests":resources,"limits":resources},
                "env":[
                    {"name":"ELITEA_SANDBOX_POD_UID","valueFrom":{"fieldRef":{"fieldPath":"metadata.uid"}}},
                    {"name":"ELITEA_SANDBOX_REQUEST","valueFrom":{"fieldRef":{"fieldPath":"metadata.annotations['sandbox.elitea.ai/request']"}}}
                ],
                "securityContext":{"allowPrivilegeEscalation":false,"readOnlyRootFilesystem":true,"capabilities":{"drop":["ALL"]}},
                "volumeMounts":[{"name":"workspace","mountPath":"/workspace"},{"name":"tmp","mountPath":"/tmp"}]
            }]),
        );
        spec.insert(
            "volumes".into(),
            json!([{"name":"workspace","emptyDir":{"medium":"Memory","sizeLimit":if self.workspace_bytes==256*1024*1024{"256Mi".into()}else{self.workspace_bytes.to_string()}}},
                {"name":"tmp","emptyDir":{"medium":"Memory","sizeLimit":"64Mi"}}]),
        );
        Ok(json!({
            "apiVersion":"v1", "kind":"Pod",
            "metadata": {
                "name":identity.name, "namespace":self.namespace,
                "labels":{"app.kubernetes.io/component":"sandbox-execution"},
                "annotations":{"sandbox.elitea.ai/job":identity.job,"sandbox.elitea.ai/request":identity.request},
                "finalizers":[FINALIZER]
            },
            "spec": Value::Object(spec)
        }))
    }

    /// Build a standard Code Pod with a read-only `/workspace/wheels` volume
    /// hydrated offline from `skill-wheels.tar` by an unprivileged init container.
    ///
    /// # Errors
    /// Rejects mutable images, missing isolation placement, and unbounded resources.
    pub fn workload_with_wheels(&self, identity: &PodIdentity) -> Result<Value, InvalidWorkload> {
        let mut base = self.workload(identity)?;
        let hydrator_mounts = vec![
            json!({"name": "workspace", "mountPath": "/workspace", "readOnly": false}),
            json!({"name": "wheels", "mountPath": "/workspace/wheels", "readOnly": false}),
        ];
        if let Some(mounts) = base["spec"]["containers"][0]["volumeMounts"].as_array_mut() {
            mounts.push(
                json!({"name": "wheels", "mountPath": "/workspace/wheels", "readOnly": true}),
            );
        }
        if let Some(volumes) = base["spec"]["volumes"].as_array_mut() {
            volumes.push(
                json!({"name": "wheels", "emptyDir": {"medium": "Memory", "sizeLimit": "256Mi"}}),
            );
        }
        base["spec"]["initContainers"] = json!([hydrator_container(
            "wheels-hydrator",
            &self.image,
            self.image_pull_policy.as_str(),
            &hydrator_mounts,
        )]);
        Ok(base)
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
        base["spec"]["activeDeadlineSeconds"] = Value::from(
            u64::from(spec.timeout_seconds)
                .saturating_add(self.startup_allowance())
                .saturating_add(15),
        );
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
        let pull_policy = self.image_pull_policy.as_str();
        base["spec"]["initContainers"] = json!([hydrator_container(
            "skill-hydrator",
            &self.image,
            pull_policy,
            &hydrator_mounts,
        )]);
        if let Some(containers) = base["spec"]["containers"].as_array_mut() {
            containers.push(skill_harvester_container(
                &self.image,
                pull_policy,
                self.expanded_harvester_resources,
            ));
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

fn hydrator_container(
    name: &str,
    image: &str,
    image_pull_policy: &str,
    volume_mounts: &[Value],
) -> Value {
    json!({
        "name": name,
        "image": image,
        "imagePullPolicy": image_pull_policy,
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

fn skill_harvester_container(
    image: &str,
    image_pull_policy: &str,
    expanded_resources: bool,
) -> Value {
    let resources = if expanded_resources {
        json!({
            "requests": {"cpu": "50m", "memory": "64Mi"},
            "limits": {"cpu": "250m", "memory": "128Mi"},
        })
    } else {
        json!({
            "requests": {"cpu": "10m", "memory": "16Mi"},
            "limits": {"cpu": "50m", "memory": "64Mi"},
        })
    };
    json!({
        "name": "output-harvester",
        "image": image,
        "imagePullPolicy": image_pull_policy,
        "env": [],
        "workingDir": "/workspace",
        "command": ["sh", "-c", "while true; do sleep 1; done"],
        "securityContext": {
            "allowPrivilegeEscalation": false,
            "readOnlyRootFilesystem": true,
            "capabilities": {"drop": ["ALL"]},
        },
        "resources": resources,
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
            tolerations: Vec::new(),
            image_pull_policy: ImagePullPolicy::default(),
            image_pull_secrets: Vec::new(),
            startup_timeout_seconds: None,
            allow_empty_node_selector: false,
            expanded_harvester_resources: false,
            memory_bytes: 512 * 1024 * 1024,
            workspace_bytes: 256 * 1024 * 1024,
            cpu_millis: 1000,
            timeout_seconds: 120,
        }
    }
    #[test]
    fn pod_has_no_retry_controller_or_credential_mount_and_keeps_the_pre_existing_profile_policy() {
        let pod = policy()
            .workload(&PodIdentity::new(&[1; 32], &[2; 32]))
            .unwrap();
        assert_eq!(pod["kind"], "Pod");
        assert_eq!(pod["spec"]["restartPolicy"], "Never");
        assert_eq!(pod["spec"]["automountServiceAccountToken"], false);
        assert_eq!(pod["spec"]["serviceAccountName"], "elitea-code");
        // Values a profile without the newer keys produced before the
        // configurable pull policy and startup timeout existed.
        assert_eq!(pod["spec"]["containers"][0]["imagePullPolicy"], "Never");
        assert_eq!(pod["spec"]["activeDeadlineSeconds"], 120 + 60);
        assert_eq!(pod["spec"]["nodeSelector"], json!({"sandbox": "true"}));
        assert_eq!(
            pod["spec"]["containers"][0]["resources"]["limits"]["cpu"],
            "1000m"
        );
        assert!(pod["metadata"]["ownerReferences"].is_null());
        assert_eq!(pod["metadata"]["finalizers"][0], FINALIZER);
        assert!(pod["spec"]["tolerations"].is_null());
        assert!(pod["spec"]["imagePullSecrets"].is_null());

        let mut cold = policy();
        cold.image_pull_policy = ImagePullPolicy::IfNotPresent;
        let cold_pod = cold
            .workload(&PodIdentity::new(&[1; 32], &[2; 32]))
            .unwrap();
        assert_eq!(
            cold_pod["spec"]["containers"][0]["imagePullPolicy"],
            "IfNotPresent"
        );
        assert_eq!(
            serde_json::from_str::<ImagePullPolicy>("\"Never\"").unwrap(),
            ImagePullPolicy::default()
        );
        let mut empty = policy();
        empty.node_selector.clear();
        assert!(
            empty
                .workload(&PodIdentity::new(&[1; 32], &[2; 32]))
                .is_err()
        );
    }
    #[test]
    fn autopilot_allows_empty_node_selector_and_emits_tolerations_and_pull_secrets() {
        let id = PodIdentity::new(&[1; 32], &[2; 32]);
        let mut p = policy();
        p.node_selector.clear();
        p.tolerations.push(PodToleration {
            key: Some("sandbox.gke.io/runtime".into()),
            operator: TolerationOperator::Equal,
            value: Some("gvisor".into()),
            effect: Some(TolerationEffect::NoSchedule),
        });
        p.image_pull_secrets.push("registry-creds".into());
        p.startup_timeout_seconds = Some(240);
        assert!(p.workload(&id).is_err());
        p.allow_empty_node_selector = true;
        let pod = p.workload(&id).unwrap();
        assert!(pod["spec"].get("nodeSelector").is_none());
        assert_eq!(
            pod["spec"]["tolerations"],
            json!([{"key":"sandbox.gke.io/runtime","operator":"Equal","value":"gvisor","effect":"NoSchedule"}])
        );
        assert_eq!(
            pod["spec"]["imagePullSecrets"],
            json!([{"name":"registry-creds"}])
        );
        assert_eq!(pod["spec"]["activeDeadlineSeconds"], 120 + 240 + 60);
    }
    #[test]
    fn workload_with_wheels_mounts_readonly_and_hydrates_unprivileged() {
        let id = PodIdentity::new(&[1; 32], &[2; 32]);
        let pod = policy().workload_with_wheels(&id).unwrap();
        let code_mounts = pod["spec"]["containers"][0]["volumeMounts"]
            .as_array()
            .unwrap();
        assert!(code_mounts.iter().any(|m| {
            m["name"] == "wheels" && m["mountPath"] == "/workspace/wheels" && m["readOnly"] == true
        }));
        let init = &pod["spec"]["initContainers"][0];
        assert_eq!(init["name"], "wheels-hydrator");
        assert_eq!(init["securityContext"]["allowPrivilegeEscalation"], false);
        assert_eq!(init["securityContext"]["readOnlyRootFilesystem"], true);
        assert_eq!(
            init["securityContext"]["capabilities"]["drop"],
            json!(["ALL"])
        );
        let init_mounts = init["volumeMounts"].as_array().unwrap();
        assert!(init_mounts.iter().any(|m| {
            m["name"] == "wheels" && m["mountPath"] == "/workspace/wheels" && m["readOnly"] == false
        }));
        let volumes = pod["spec"]["volumes"].as_array().unwrap();
        assert!(
            volumes
                .iter()
                .any(|v| { v["name"] == "wheels" && v["emptyDir"]["sizeLimit"] == "256Mi" })
        );
    }
    #[test]
    fn rejects_invalid_pull_policy_placement_mutable_image_and_unbounded_resources() {
        assert!(serde_json::from_str::<ImagePullPolicy>("\"Always\"").is_err());
        let id = PodIdentity::new(&[1; 32], &[2; 32]);
        let mut p = policy();
        p.image = "runtime:latest".into();
        assert!(p.workload(&id).is_err());
        let mut p = policy();
        p.node_selector = (0..17).map(|i| (format!("k{i}"), "v".into())).collect();
        assert!(p.workload(&id).is_err());
        let mut p = policy();
        p.tolerations.push(PodToleration {
            key: Some("t".into()),
            operator: TolerationOperator::Exists,
            value: Some("unexpected".into()),
            effect: None,
        });
        assert!(p.workload(&id).is_err());
        let mut p = policy();
        p.tolerations.push(PodToleration {
            key: None,
            operator: TolerationOperator::Equal,
            value: Some("v".into()),
            effect: None,
        });
        assert!(p.workload(&id).is_err());
        let mut p = policy();
        p.image_pull_secrets.push("BAD_SECRET".into());
        assert!(p.workload(&id).is_err());
        let mut p = policy();
        p.startup_timeout_seconds = Some(14);
        assert!(p.workload(&id).is_err());
        let mut p = policy();
        p.startup_timeout_seconds = Some(601);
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
            skill_version_id: elitea_object_ids::SkillVersionId::from_test_number(99),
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
        // Unchanged for a profile without the newer keys.
        assert_eq!(pod["spec"]["activeDeadlineSeconds"], 30 + 15);
        assert_eq!(pod["spec"]["initContainers"][0]["imagePullPolicy"], "Never");
        assert_eq!(pod["spec"]["containers"][1]["imagePullPolicy"], "Never");
        assert_eq!(
            pod["spec"]["containers"][1]["resources"],
            json!({"requests":{"cpu":"10m","memory":"16Mi"},"limits":{"cpu":"50m","memory":"64Mi"}})
        );
        // Explicit configuration opts in to the newer values.
        p.image_pull_policy = ImagePullPolicy::IfNotPresent;
        p.startup_timeout_seconds = Some(180);
        p.expanded_harvester_resources = true;
        let pod = p
            .skill_script_workload(&PodIdentity::new(&[1; 32], &[2; 32]), &spec)
            .unwrap();
        assert_eq!(pod["spec"]["activeDeadlineSeconds"], 30 + 180 + 15);
        assert_eq!(
            pod["spec"]["containers"][1]["imagePullPolicy"],
            "IfNotPresent"
        );
        assert_eq!(
            pod["spec"]["containers"][1]["resources"],
            json!({"requests":{"cpu":"50m","memory":"64Mi"},"limits":{"cpu":"250m","memory":"128Mi"}})
        );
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
            skill_version_id: elitea_object_ids::SkillVersionId::from_test_number(99),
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
