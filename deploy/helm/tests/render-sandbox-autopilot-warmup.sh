#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../../.."
chart=deploy/helm/elitea
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

base=(-f "$chart/values-standalone.yaml" -f deploy/helm/tests/fixtures/network-peers.yaml --namespace platform
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)

# kubeconform validates every enabled render against the Kubernetes 1.30 schemas
# of deploy/helm/schemas.
# KUBECONFORM names the binary; with NATS_REQUIRE_KUBECONFORM=1 (CI) a missing
# binary is a failure, not a skip.
kc="${KUBECONFORM:-}"
if [ -z "$kc" ] && command -v kubeconform >/dev/null 2>&1; then kc=kubeconform; fi
if [ -z "$kc" ] && [ "${NATS_REQUIRE_KUBECONFORM:-0}" = "1" ]; then
  echo "kubeconform is required (NATS_REQUIRE_KUBECONFORM=1) but is not installed" >&2
  exit 1
fi
validate() {
  if [ -n "$kc" ]; then
    "$kc" -strict -kubernetes-version 1.30.0 \
      -schema-location 'deploy/helm/schemas/kubernetes/{{.ResourceKind}}{{.KindSuffix}}.json' "$1"
  else
    echo "kubeconform skipped for $1 (set KUBECONFORM to validate)"
  fi
}

img_py="registry.example/elitea-code-runner@sha256:$(printf 'a%.0s' {1..64})"
img_rs="registry.example/elitea-code-runner-rust@sha256:$(printf 'b%.0s' {1..64})"

# 1. Default-off (and explicit null) render zero warmup objects.
helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" > "$work/default.yaml"
helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" --set-json sandboxAutopilotWarmup=null > "$work/null.yaml"
for f in "$work/default.yaml" "$work/null.yaml"; do
  python3 - "$f" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
hits = [
    (d.get("kind"), d.get("metadata", {}).get("name"))
    for d in docs
    if "autopilot-warmup" in str(d.get("metadata", {}).get("name", ""))
    or d.get("kind") == "PriorityClass"
]
assert not hits, f"unexpected default-off warmup objects: {hits}"
PY
done

# 2. Enabled renders PriorityClass, Deployment (Guaranteed QoS, restricted PSS), and deny-all NetworkPolicy.
cat > "$work/enabled.yaml" <<YAML
sandboxAutopilotWarmup:
  enabled: true
  images:
    - name: python
      image: ${img_py}
    - name: rust
      image: ${img_rs}
YAML

helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" -f "$work/enabled.yaml" \
  --show-only templates/sandbox/autopilot-warmup.yaml > "$work/enabled-out.yaml"
python3 - "$work/enabled-out.yaml" "$img_py" "$img_rs" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
img_py, img_rs = sys.argv[2], sys.argv[3]
assert len(docs) == 3, [(d["kind"], d["metadata"]["name"]) for d in docs]
by_kind = {d["kind"]: d for d in docs}

pc = by_kind["PriorityClass"]
assert pc["apiVersion"] == "scheduling.k8s.io/v1"
assert pc["metadata"]["name"] == "elitea-sandbox-warmup-platform"
assert "namespace" not in pc["metadata"]
assert pc["value"] == -10
assert pc["globalDefault"] is False
assert pc["preemptionPolicy"] == "Never"

dep = by_kind["Deployment"]
assert dep["metadata"]["name"] == "elitea-sandbox-autopilot-warmup"
assert dep["metadata"]["namespace"] == "platform"
assert dep["spec"]["replicas"] == 1
assert dep["spec"]["strategy"] == {"type": "Recreate"}
sel = dep["spec"]["selector"]["matchLabels"]
assert sel == {"app.kubernetes.io/component": "sandbox-autopilot-warmup", "app.kubernetes.io/instance": "warm"}
assert dep["spec"]["template"]["metadata"]["labels"] == sel

pod = dep["spec"]["template"]["spec"]
assert pod["runtimeClassName"] == "gvisor"
assert pod["priorityClassName"] == "elitea-sandbox-warmup-platform"
assert pod["automountServiceAccountToken"] is False
assert pod["enableServiceLinks"] is False
assert pod["hostNetwork"] is False
assert pod["hostPID"] is False
assert pod["hostIPC"] is False
assert pod["terminationGracePeriodSeconds"] == 1
assert not pod.get("volumes")
assert not pod.get("nodeSelector")
assert pod["securityContext"] == {
    "runAsNonRoot": True,
    "runAsUser": 10001,
    "runAsGroup": 10001,
    "seccompProfile": {"type": "RuntimeDefault"},
}

c0, c1 = pod["containers"]
assert c0["name"] == "python" and c0["image"] == img_py
assert c1["name"] == "rust" and c1["image"] == img_rs
for c, want_res in [
    (c0, {"cpu": "1000m", "memory": "1Gi"}),
    (c1, {"cpu": "50m", "memory": "64Mi"}),
]:
    assert c["imagePullPolicy"] == "IfNotPresent"
    assert c["command"] == ["/bin/sleep", "infinity"]
    assert c["securityContext"] == {
        "allowPrivilegeEscalation": False,
        "readOnlyRootFilesystem": True,
        "capabilities": {"drop": ["ALL"]},
    }
    assert c["resources"] == {"requests": want_res, "limits": want_res}

np = by_kind["NetworkPolicy"]
assert np["metadata"]["name"] == "elitea-sandbox-autopilot-warmup"
assert not np["metadata"]["name"].endswith("-netpol")
assert np["metadata"]["namespace"] == "platform"
assert np["spec"]["podSelector"]["matchLabels"] == sel
assert np["spec"]["policyTypes"] == ["Ingress", "Egress"]
assert np["spec"]["ingress"] == []
assert np["spec"]["egress"] == []
PY

validate "$work/enabled-out.yaml"

# 3. Coexists cleanly with sandboxImageWarmup.enabled=true (zero name or label collisions).
cat > "$work/coexist.yaml" <<YAML
sandboxImageWarmup:
  enabled: true
  nodeSelector:
    sandbox: "true"
  images:
    - name: python
      image: ${img_py}
sandboxAutopilotWarmup:
  enabled: true
  images:
    - name: python
      image: ${img_py}
YAML

helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" -f "$work/coexist.yaml" > "$work/coexist-out.yaml"
python3 - "$work/coexist-out.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
keys = [(d["kind"], d["metadata"].get("namespace", ""), d["metadata"]["name"]) for d in docs]
assert len(keys) == len(set(keys)), "duplicate Kubernetes object keys rendered"
ds = next(d for d in docs if d["kind"] == "DaemonSet" and d["metadata"]["name"] == "elitea-sandbox-image-warmup")
dep = next(d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == "elitea-sandbox-autopilot-warmup")
assert ds["spec"]["selector"]["matchLabels"] != dep["spec"]["selector"]["matchLabels"]
np_names = {d["metadata"]["name"] for d in docs if d["kind"] == "NetworkPolicy"}
assert {"elitea-sandbox-image-warmup", "elitea-sandbox-autopilot-warmup"} <= np_names
PY

# 4. priorityClass.create=false (including value: null) omits PriorityClass and binds priorityClassName.
cat > "$work/existing-pc.yaml" <<YAML
sandboxAutopilotWarmup:
  enabled: true
  priorityClass:
    create: false
    name: custom-low-priority
    value: null
  images:
    - name: python
      image: ${img_py}
YAML

helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" -f "$work/existing-pc.yaml" \
  --show-only templates/sandbox/autopilot-warmup.yaml > "$work/existing-pc-out.yaml"
python3 - "$work/existing-pc-out.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
assert len(docs) == 2, [(d["kind"], d["metadata"]["name"]) for d in docs]
by_kind = {d["kind"]: d for d in docs}
assert set(by_kind) == {"Deployment", "NetworkPolicy"}, by_kind.keys()
dep = by_kind["Deployment"]
assert dep["spec"]["template"]["spec"]["priorityClassName"] == "custom-low-priority"
PY
validate "$work/existing-pc-out.yaml"

# 5. Custom namespace, dotted runtimeClassName, deduplicated pullSecrets, resources, per-image override, tolerations, nodeSelector.
cat > "$work/custom.yaml" <<YAML
image:
  pullSecrets:
    - name: reg-creds
sandboxKubernetes:
  runtimeClass:
    name: kata-vm-isolation
sandboxAutopilotWarmup:
  enabled: true
  replicas: 2
  namespace: warmup-ns
  runtimeClassName: gvisor.runsc
  nodeSelector:
    sandbox.gke.io/runtime: gvisor
    pool: sandbox
  tolerations:
    - key: sandbox
      operator: Equal
      value: "true"
      effect: NoSchedule
    - key: spot
      operator: Exists
      effect: PreferNoSchedule
  imagePullSecrets:
    - reg-creds
    - other-creds
  priorityClass:
    create: true
    value: -1000000
  balloonResources:
    cpu: "2"
    memory: "4Gi"
  secondaryResources:
    cpu: "0.05"
    memory: "53248Ki"
  images:
    - name: python
      image: ${img_py}
    - name: rust
      image: ${img_rs}
    - name: js
      image: ${img_py}
      resources:
        cpu: "250m"
        memory: "256Mi"
YAML

helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" -f "$work/custom.yaml" \
  --show-only templates/sandbox/autopilot-warmup.yaml > "$work/custom-out.yaml"
python3 - "$work/custom-out.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
by_kind = {d["kind"]: d for d in docs}
assert by_kind["PriorityClass"]["value"] == -1000000
dep = by_kind["Deployment"]
assert dep["metadata"]["namespace"] == "warmup-ns"
assert dep["spec"]["replicas"] == 2
pod = dep["spec"]["template"]["spec"]
assert pod["runtimeClassName"] == "gvisor.runsc"
assert pod["nodeSelector"] == {"sandbox.gke.io/runtime": "gvisor", "pool": "sandbox"}
assert pod["imagePullSecrets"] == [{"name": "reg-creds"}, {"name": "other-creds"}]
assert pod["tolerations"] == [
    {"key": "sandbox", "operator": "Equal", "value": "true", "effect": "NoSchedule"},
    {"key": "spot", "operator": "Exists", "effect": "PreferNoSchedule"},
]
c0, c1, c2 = pod["containers"]
assert c0["resources"] == {"requests": {"cpu": "2", "memory": "4Gi"}, "limits": {"cpu": "2", "memory": "4Gi"}}
assert c1["resources"] == {"requests": {"cpu": "0.05", "memory": "53248Ki"}, "limits": {"cpu": "0.05", "memory": "53248Ki"}}
assert c2["resources"] == {"requests": {"cpu": "250m", "memory": "256Mi"}, "limits": {"cpu": "250m", "memory": "256Mi"}}
assert by_kind["NetworkPolicy"]["metadata"]["namespace"] == "warmup-ns"
PY
validate "$work/custom-out.yaml"

# 5b. Names that start with a digit, a dotted Secret name, tolerationSeconds and SI or decimal memory.
cat > "$work/legal.yaml" <<YAML
sandboxAutopilotWarmup:
  enabled: true
  namespace: 7-warmup
  imagePullSecrets:
    - ghcr.io-creds
  priorityClass:
    create: true
    name: 3-warm.low
  tolerations:
    - key: node.kubernetes.io/unreachable
      operator: Exists
      effect: NoExecute
      tolerationSeconds: 300
  balloonResources:
    cpu: "1"
    memory: "1.5Gi"
  secondaryResources:
    cpu: "50m"
    memory: "512M"
  images:
    - name: 3d
      image: ${img_py}
    - name: 9-rust
      image: ${img_rs}
      resources:
        cpu: "100m"
        memory: "200M"
YAML
helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" -f "$work/legal.yaml" \
  --show-only templates/sandbox/autopilot-warmup.yaml > "$work/legal-out.yaml"
python3 - "$work/legal-out.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
by_kind = {d["kind"]: d for d in docs}
assert by_kind["PriorityClass"]["metadata"]["name"] == "3-warm.low"
dep = by_kind["Deployment"]
assert dep["metadata"]["namespace"] == "7-warmup"
pod = dep["spec"]["template"]["spec"]
assert pod["priorityClassName"] == "3-warm.low"
assert pod["imagePullSecrets"] == [{"name": "ghcr.io-creds"}]
assert pod["tolerations"] == [
    {"key": "node.kubernetes.io/unreachable", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": 300}
]
assert isinstance(pod["tolerations"][0]["tolerationSeconds"], int)
assert [c["name"] for c in pod["containers"]] == ["3d", "9-rust"]
assert pod["containers"][0]["resources"]["requests"]["memory"] == "1.5Gi"
assert pod["containers"][1]["resources"]["requests"]["memory"] == "200M"
PY
validate "$work/legal-out.yaml"

# 6. Long namespaces differing only at the end get distinct hashed PriorityClass names <= 63 chars.
long_ns_a="$(printf 'a%.0s' {1..50})01"
long_ns_b="$(printf 'a%.0s' {1..50})02"
helm template --api-versions cert-manager.io/v1 warm "$chart" \
  -f "$chart/values-standalone.yaml" -f deploy/helm/tests/fixtures/network-peers.yaml --namespace "$long_ns_a" \
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1 \
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
  -f "$work/enabled.yaml" --show-only templates/sandbox/autopilot-warmup.yaml > "$work/long-a.yaml"
helm template --api-versions cert-manager.io/v1 warm "$chart" \
  -f "$chart/values-standalone.yaml" -f deploy/helm/tests/fixtures/network-peers.yaml --namespace "$long_ns_b" \
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1 \
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
  -f "$work/enabled.yaml" --show-only templates/sandbox/autopilot-warmup.yaml > "$work/long-b.yaml"
python3 - "$work/long-a.yaml" "$work/long-b.yaml" <<'PY'
import re, sys, yaml
def pc_name(path):
    docs = [d for d in yaml.safe_load_all(open(path)) if d]
    return next(d for d in docs if d["kind"] == "PriorityClass")["metadata"]["name"]
a, b = pc_name(sys.argv[1]), pc_name(sys.argv[2])
label_re = re.compile(r"^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$")
assert a != b, (a, b)
assert len(a) <= 63 and len(b) <= 63, (len(a), len(b))
assert label_re.match(a) and label_re.match(b), (a, b)
PY

# 7. Fail-closed refusals.
refuse() {
  local label="$1" want="$2"; shift 2
  if helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" -f "$work/enabled.yaml" "$@" \
    --show-only templates/sandbox/autopilot-warmup.yaml > "$work/err" 2>&1; then
    echo "Refusal missed for: $label" >&2
    exit 1
  elif ! grep -qF -- "$want" "$work/err"; then
    echo "Refusal for '$label' lacked expected text '$want':" >&2
    cat "$work/err" >&2
    exit 1
  fi
}

nine_images='['
for i in $(seq 0 8); do
  [ "$i" -gt 0 ] && nine_images+=','
  nine_images+="{\"name\":\"img-${i}\",\"image\":\"${img_py}\"}"
done
nine_images+=']'

refuse "enabled string false" "enabled must be a boolean" --set-string sandboxAutopilotWarmup.enabled=false
refuse "unknown top-level key" "unknown field \"extraTop\"" --set-string sandboxAutopilotWarmup.extraTop=x
refuse "unknown priorityClass key" "priorityClass has unknown field \"extraPc\"" --set-string sandboxAutopilotWarmup.priorityClass.extraPc=x
refuse "empty images" "must contain between 1 and 8 pinned runtime images" --set-json 'sandboxAutopilotWarmup.images=[]'
refuse "mutable :latest tag" "must use a registry SHA-256 digest" --set "sandboxAutopilotWarmup.images[0].name=python" --set-string "sandboxAutopilotWarmup.images[0].image=registry.example/code:latest"
refuse "duplicate names" "must be unique" --set-json "sandboxAutopilotWarmup.images=[{\"name\":\"python\",\"image\":\"${img_py}\"},{\"name\":\"python\",\"image\":\"${img_rs}\"}]"
refuse "images > 8" "must contain between 1 and 8 pinned runtime images" --set-json "sandboxAutopilotWarmup.images=${nine_images}"
refuse "priorityClass.value == 0" "must be an integer between -1000000 and -1" --set sandboxAutopilotWarmup.priorityClass.value=0
refuse "priorityClass.value > 0" "must be an integer between -1000000 and -1" --set sandboxAutopilotWarmup.priorityClass.value=10
refuse "priorityClass.value < -1000000" "must be an integer between -1000000 and -1" --set sandboxAutopilotWarmup.priorityClass.value=-1000001
refuse "priorityClass.value fractional" "must be an integer between -1000000 and -1" --set sandboxAutopilotWarmup.priorityClass.value=-10.5
refuse "priorityClass.create=false empty name" "name is required when priorityClass.create is false" --set sandboxAutopilotWarmup.priorityClass.create=false --set-string sandboxAutopilotWarmup.priorityClass.name=
refuse "priorityClass system-node-critical create=false" "reserved system- prefix" --set sandboxAutopilotWarmup.priorityClass.create=false --set-string sandboxAutopilotWarmup.priorityClass.name=system-node-critical
refuse "priorityClass system-cluster-critical create=true" "reserved system- prefix" --set sandboxAutopilotWarmup.priorityClass.create=true --set-string sandboxAutopilotWarmup.priorityClass.name=system-cluster-critical
refuse "pull secret empty dot part" "must be a DNS subdomain" --set-json 'sandboxAutopilotWarmup.imagePullSecrets=["a..b"]'
refuse "pull secret dot-dash part" "must be a DNS subdomain" --set-json 'sandboxAutopilotWarmup.imagePullSecrets=["a.-b"]'
refuse "priorityClass empty dot part" "must be a DNS subdomain" --set sandboxAutopilotWarmup.priorityClass.create=false --set-string sandboxAutopilotWarmup.priorityClass.name=a..b
refuse "replicas: 0" "must be an integer between 1 and 16" --set sandboxAutopilotWarmup.replicas=0
refuse "replicas: 17" "must be an integer between 1 and 16" --set sandboxAutopilotWarmup.replicas=17
refuse "replicas fractional" "must be an integer between 1 and 16" --set sandboxAutopilotWarmup.replicas=1.5
refuse "invalid runtimeClassName" "runtimeClassName \"INVALID_RC\" must be a DNS subdomain" --set-string sandboxAutopilotWarmup.runtimeClassName=INVALID_RC
refuse "invalid namespace" "namespace \"Bad_NS\" must be a DNS label" --set-string sandboxAutopilotWarmup.namespace=Bad_NS
refuse "forbidden namespace kube-system" "must not be default, kube-*" --set-string sandboxAutopilotWarmup.namespace=kube-system
refuse "forbidden namespace default" "must not be default, kube-*" --set-string sandboxAutopilotWarmup.namespace=default
refuse "forbidden namespace executionNamespace" "must not be default, kube-*" --set-string sandboxKubernetes.executionNamespace=code-exec --set-string sandboxAutopilotWarmup.namespace=code-exec
refuse "forbidden namespace preparation.namespace" "must not be default, kube-*" --set-string sandboxKubernetes.preparation.namespace=code-prep --set-string sandboxAutopilotWarmup.namespace=code-prep
refuse "nodeSelector empty key" "keys must be non-empty valid Kubernetes label keys" --set-json 'sandboxAutopilotWarmup.nodeSelector={"":"val"}'
refuse "nodeSelector invalid key" "must be a valid Kubernetes label key" --set-json 'sandboxAutopilotWarmup.nodeSelector={"bad key!":"val"}'
refuse "toleration value bool" "tolerations value must be a string" --set-json 'sandboxAutopilotWarmup.tolerations=[{"key":"k","operator":"Equal","value":true}]'
refuse "toleration Exists with value" "operator Exists must not carry a value" --set-json 'sandboxAutopilotWarmup.tolerations=[{"key":"k","operator":"Exists","value":"v"}]'
refuse "toleration Exists without key" "operator Exists requires a non-empty key" --set-json 'sandboxAutopilotWarmup.tolerations=[{"operator":"Exists","effect":"NoSchedule"}]'
refuse "toleration empty operator" "operator must be Equal or Exists" --set-json 'sandboxAutopilotWarmup.tolerations=[{"key":"k","operator":"","value":"v"}]'
refuse "toleration unknown field" "unknown field \"extra\"" --set-json 'sandboxAutopilotWarmup.tolerations=[{"key":"k","value":"v","extra":"x"}]'
refuse "toleration Equal without key" "operator Equal needs a key" --set-json 'sandboxAutopilotWarmup.tolerations=[{"operator":"Equal","value":"v"}]'
refuse "toleration bad effect" "tolerations effect must be NoSchedule, PreferNoSchedule or NoExecute" --set-json 'sandboxAutopilotWarmup.tolerations=[{"key":"k","effect":"Sometimes","value":"v"}]'
refuse "zero balloon cpu" "cores (<= 3 decimals) or millicores" --set-string sandboxAutopilotWarmup.balloonResources.cpu=0m
refuse "cpu with Gi unit" "cores (<= 3 decimals) or millicores" --set-string sandboxAutopilotWarmup.balloonResources.cpu=100Gi
refuse "cpu 0.0001" "cores (<= 3 decimals) or millicores" --set-string sandboxAutopilotWarmup.balloonResources.cpu=0.0001
refuse "cpu 1m" "between 50m and 64" --set-string sandboxAutopilotWarmup.balloonResources.cpu=1m
refuse "cpu 1000000" "cores (<= 3 decimals) or millicores" --set-string sandboxAutopilotWarmup.balloonResources.cpu=1000000
refuse "memory with m unit" "must be a memory quantity" --set-string sandboxAutopilotWarmup.balloonResources.memory=100m
refuse "memory 1Ki" "between 52Mi and 256Gi" --set-string sandboxAutopilotWarmup.balloonResources.memory=1Ki
refuse "memory 1000Ei" "must be a memory quantity" --set-string sandboxAutopilotWarmup.balloonResources.memory=1000Ei
refuse "memory 0.00001Mi" "must be a memory quantity" --set-string sandboxAutopilotWarmup.balloonResources.memory=0.00001Mi
refuse "memory 1Ti" "between 52Mi and 256Gi" --set-string sandboxAutopilotWarmup.balloonResources.memory=1Ti
refuse "memory 1M below minimum" "between 52Mi and 256Gi" --set-string sandboxAutopilotWarmup.balloonResources.memory=1M
refuse "memory 300G above maximum" "between 52Mi and 256Gi" --set-string sandboxAutopilotWarmup.balloonResources.memory=300G
refuse "memory 1.5Zi" "must be a memory quantity" --set-string sandboxAutopilotWarmup.balloonResources.memory=1.5Zi
refuse "toleration tolerationSeconds without NoExecute" "tolerationSeconds is only valid with effect NoExecute" --set-json 'sandboxAutopilotWarmup.tolerations=[{"key":"k","operator":"Exists","effect":"NoSchedule","tolerationSeconds":10}]'
refuse "toleration tolerationSeconds string" "tolerationSeconds must be an integer" --set-json 'sandboxAutopilotWarmup.tolerations=[{"key":"k","operator":"Exists","effect":"NoExecute","tolerationSeconds":"10"}]'
refuse "toleration tolerationSeconds fractional" "tolerationSeconds must be an integer" --set-json 'sandboxAutopilotWarmup.tolerations=[{"key":"k","operator":"Exists","effect":"NoExecute","tolerationSeconds":1.5}]'
refuse "namespace with a dot" "must be a DNS label" --set-string sandboxAutopilotWarmup.namespace=a.b
refuse "pull secret with a capital" "must be a DNS subdomain" --set-json 'sandboxAutopilotWarmup.imagePullSecrets=["Reg"]'
refuse "container name with a dot" "must be a DNS label" --set-json "sandboxAutopilotWarmup.images=[{\"name\":\"a.b\",\"image\":\"${img_py}\"}]"
refuse "image unknown field" "unknown field \"extra\"" --set-json "sandboxAutopilotWarmup.images=[{\"name\":\"python\",\"image\":\"${img_py}\",\"extra\":\"x\"}]"

echo "Sandbox Autopilot warmup rendering checks passed"
