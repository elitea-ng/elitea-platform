#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../../.."
chart=deploy/helm/elitea
base=(-f "$chart/values-standalone.yaml" -f deploy/helm/tests/fixtures/network-peers.yaml
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
image=registry/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
warm=(--set sandboxImageWarmup.enabled=true
  --set-string sandboxImageWarmup.nodeSelector.sandbox=true
  --set sandboxImageWarmup.images[0].name=python
  --set-string "sandboxImageWarmup.images[0].image=$image")
helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" > "$work/default.yaml"
helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" \
  --set-string 'main.runtime.sandboxAudiences[0]=dns:sandbox.test' \
  --set-string 'main.runtime.sandboxAudiences[1]=spiffe://elitea.test/sandbox/rust' > "$work/audiences.yaml"
python3 - "$work/default.yaml" "$work/audiences.yaml" <<'PYTEST'
import sys, yaml
for filename, expected in zip(sys.argv[1:], ["", "dns:sandbox.test,spiffe://elitea.test/sandbox/rust"]):
    # The upgrade Job reads a hook copy of Main's ConfigMap (templates/upgrade/main-config.yaml):
    # the copy must hold the same value, and is not a second source.
    docs = [doc for doc in yaml.safe_load_all(open(filename)) if doc and doc.get("kind") == "ConfigMap"]
    sources = [doc for doc in docs if not doc["metadata"]["name"].endswith("-upgrade")]
    copies = [doc for doc in docs if doc["metadata"]["name"].endswith("-upgrade")]
    values = [doc["data"]["ELITEA_RUNTIME_SANDBOX_AUDIENCES"] for doc in sources
              if "ELITEA_RUNTIME_SANDBOX_AUDIENCES" in doc.get("data", {})]
    assert values == [expected], values
    for doc in copies:
        assert doc.get("data", {}).get("ELITEA_RUNTIME_SANDBOX_AUDIENCES", expected) == expected, doc["metadata"]["name"]
PYTEST
if grep -Fq 'kind: DaemonSet' "$work/default.yaml"; then
  echo "Unexpected default DaemonSet" >&2; exit 1
fi
helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" "${warm[@]}" --show-only templates/sandbox/image-warmup.yaml > "$work/warm.yaml"
python3 - "$work/warm.yaml" <<'PY'
import sys, yaml
docs = {doc["kind"]: doc for doc in yaml.safe_load_all(open(sys.argv[1]))}
ds, network = docs["DaemonSet"], docs["NetworkPolicy"]
assert ds["kind"] == "DaemonSet"
pod = ds["spec"]["template"]["spec"]
assert pod["nodeSelector"] == {"sandbox": "true"}
assert pod["automountServiceAccountToken"] is False
assert not pod.get("volumes")
assert pod["securityContext"]["runAsNonRoot"]
container = pod["containers"][0]
assert container["imagePullPolicy"] == "IfNotPresent"
assert container["securityContext"]["readOnlyRootFilesystem"]
assert container["securityContext"]["allowPrivilegeEscalation"] is False
assert network["spec"]["egress"] == []
assert network["spec"]["ingress"] == []
PY
if helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" "${warm[@]}" --set-string sandboxImageWarmup.images[0].image=runtime:latest > "$work/invalid" 2>&1; then
  echo "Mutable image accepted" >&2; exit 1
fi
grep -Fq 'must use registry SHA-256 digests' "$work/invalid"
if helm template --api-versions cert-manager.io/v1 warm "$chart" "${base[@]}" --set sandboxImageWarmup.enabled=true --set sandboxImageWarmup.images[0].name=python --set-string "sandboxImageWarmup.images[0].image=$image" > "$work/invalid" 2>&1; then
  echo "Missing sandbox node selection accepted" >&2; exit 1
fi
grep -Fq 'must select sandbox nodes explicitly' "$work/invalid"
echo 'Sandbox image warmup rendering checks passed'
