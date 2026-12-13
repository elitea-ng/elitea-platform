#!/usr/bin/env bash
# render-main-secret-modes.sh — elitea-main's pod and the Jobs that share its
# pod security context set an fsGroup, and the Secret files of the pod are
# mounted 0440 (issue 3463).
#
#   * the elitea-main Deployment, the main migrate Job and the agent-state
#     migrate Job set main.podSecurityContext.fsGroup (65532 by default, the
#     distroless nonroot user and group);
#   * every Secret and projected volume of the elitea-main pod is 0440
#     (288) by default: the vault key ring, the signing keys, the client
#     material, the runtime and sign-in material sources, the egress, export,
#     assertion, signal and NATS keys;
#   * the vault key ring's mode is one elitea-main's reader accepts (no write
#     bit for group or others, no execute bit);
#   * an operator value still wins (fsGroup and a mode), and a 0440 mode
#     without an fsGroup fails the render with the value named, because the
#     pod's non-root user could not read the root-owned file;
#   * without an fsGroup and with 0444 modes the chart still renders (an
#     admission policy that forbids fsGroup).
#
# Every assertion reads the RENDERED manifests.
#
# Usage: deploy/helm/tests/render-main-secret-modes.sh
# Needs: helm, python3 with PyYAML. No cluster, no network.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

for tool in helm python3; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-main-secret-modes.sh needs $tool on PATH" >&2; exit 2; }
done
python3 -c 'import yaml' 2>/dev/null || { echo "render-main-secret-modes.sh needs PyYAML" >&2; exit 2; }

# The operator-values install (the same base as render-pod-security.sh), with
# every optional Secret volume of the elitea-main pod turned on.
BASE=(--namespace platform -f "$REPO/deploy/helm/tests/fixtures/operator-values.yaml"
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)
ALL=(--set vault.keyring.existingSecret=elitea-vault-keyring
  --set main.keys.existingSecret=elitea-signing-keys
  --set main.auditExport.secretName=elitea-audit-export
  --set main.agentAssertion.keysSecret=elitea-agent-keys
  -f "$REPO/deploy/helm/tests/fixtures/egress-proxy-values.yaml")

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

render() {
  local out="$1"
  shift
  if ! helm template --api-versions cert-manager.io/v1 test "$CHART" "${BASE[@]}" "$@" >"$out" 2>"$WORK/err.txt"; then
    cat "$WORK/err.txt" >&2
    return 1
  fi
}

# check <rendered file> <expected fsGroup or "none"> <expected mode or "any">
check() {
  python3 - "$@" <<'PY'
import sys
import yaml

path, want_group, want_mode = sys.argv[1], sys.argv[2], sys.argv[3]
docs = [d for d in yaml.safe_load_all(open(path)) if d]
problems = []

def pod(kind, name):
    for d in docs:
        if d.get("kind") == kind and d["metadata"]["name"] == name:
            return d["spec"]["template"]["spec"]
    return None

pods = {
    "Deployment elitea-main": pod("Deployment", "elitea-main"),
    "Job elitea-main-migrate": pod("Job", "elitea-main-migrate"),
    "Job elitea-main-agentstate-migrate": pod("Job", "elitea-main-agentstate-migrate"),
}
for name, spec in pods.items():
    if spec is None:
        if name == "Deployment elitea-main":
            problems.append(f"{name} is not rendered")
        continue
    group = (spec.get("securityContext") or {}).get("fsGroup")
    if want_group == "none":
        if group is not None:
            problems.append(f"{name}: fsGroup {group}, want none")
    elif str(group) != want_group:
        problems.append(f"{name}: fsGroup {group}, want {want_group}")
    else:
        print(f"ok: {name} sets fsGroup {group}")

main = pods["Deployment elitea-main"] or {}
volumes = {v["name"]: v for v in main.get("volumes", [])}
secret_volumes = {}
for name, v in volumes.items():
    if "secret" in v:
        secret_volumes[name] = v["secret"].get("defaultMode")
    elif "projected" in v and any("secret" in s for s in v["projected"].get("sources", [])):
        secret_volumes[name] = v["projected"].get("defaultMode")

for required in ("vault-keyring", "signing-keys", "egress-token-signing-key", "audit-export",
                 "agent-assertion-keys", "security-signal-keys"):
    if required not in secret_volumes:
        problems.append(f"the elitea-main pod has no {required} Secret volume in this render")

# The OTLP client certificate (otelCollector.mtls, on by default since #3649)
# follows otelCollector.mtls.defaultMode, the one mode of every exporting
# pod's client material (0444 by default; render-otel-collector-mtls.sh
# holds it), not main's 0440: asserted here on its own key.
otel = secret_volumes.pop("otel-client-tls", None)
if otel is not None and want_mode != "any" and otel != 0o444:
    problems.append(f"Secret volume otel-client-tls: mode {otel:#o}, want otelCollector.mtls.defaultMode 0444")
if otel is not None and otel & 0o133:
    problems.append(f"Secret volume otel-client-tls: mode {otel:#o} is writable by group or others, or executable")

for name, mode in sorted(secret_volumes.items()):
    if mode is None:
        problems.append(f"Secret volume {name}: no defaultMode (the kubelet would use 0644)")
        continue
    if mode & 0o133:
        problems.append(f"Secret volume {name}: mode {mode:#o} is writable by group or others, or executable")
    if want_mode != "any" and mode != int(want_mode, 8):
        problems.append(f"Secret volume {name}: mode {mode:#o}, want {want_mode}")
print(f"ok: {len(secret_volumes)} Secret volumes of elitea-main checked: "
      + ", ".join(f"{n}={m:#o}" for n, m in sorted(secret_volumes.items()) if m is not None))

ring = secret_volumes.get("vault-keyring")
if ring is not None and want_mode != "any" and ring == int(want_mode, 8):
    print(f"ok: the vault key ring mounts {ring:#o} ({ring})")

for p in problems:
    print("FAIL: " + p, file=sys.stderr)
sys.exit(1 if problems else 0)
PY
}

echo "== defaults: fsGroup 65532, every Secret file of elitea-main 0440"
if render "$WORK/defaults.yaml" "${ALL[@]}"; then
  check "$WORK/defaults.yaml" 65532 0440 && pass "the defaults" || fail "the defaults"
  if grep -q "^kind: Job" "$WORK/defaults.yaml" && python3 - "$WORK/defaults.yaml" <<'PY'
import sys, yaml
names = [d["metadata"]["name"] for d in yaml.safe_load_all(open(sys.argv[1])) if d and d.get("kind") == "Job"]
sys.exit(0 if "elitea-main-migrate" in names else 1)
PY
  then pass "the main migrate Job is rendered and checked"
  else fail "the main migrate Job is not rendered"; fi
else
  fail "the defaults did not render"
fi

echo "== an operator fsGroup reaches the pod and the Jobs"
if render "$WORK/group.yaml" "${ALL[@]}" --set main.podSecurityContext.fsGroup=1000700000; then
  check "$WORK/group.yaml" 1000700000 0440 && pass "main.podSecurityContext.fsGroup" || fail "main.podSecurityContext.fsGroup"
else
  fail "an operator fsGroup did not render"
fi

echo "== no fsGroup: 0440 is refused with the value named"
if helm template --api-versions cert-manager.io/v1 test "$CHART" "${BASE[@]}" "${ALL[@]}" --set main.podSecurityContext.fsGroup=null \
    >/dev/null 2>"$WORK/refused.txt"; then
  fail "a 0440 Secret mode rendered without an fsGroup"
elif grep -q "podSecurityContext.fsGroup" "$WORK/refused.txt" && grep -qE "defaultMode|secretDefaultMode" "$WORK/refused.txt"; then
  pass "a 0440 mode without an fsGroup fails the render and names the setting"
else
  cat "$WORK/refused.txt" >&2
  fail "the refusal does not name the mode and main.podSecurityContext.fsGroup"
fi

echo "== no fsGroup and 0444 everywhere: still renders (a policy that forbids fsGroup)"
NO_GROUP=(--set main.podSecurityContext.fsGroup=null
  --set vault.keyring.defaultMode=292 --set main.keys.defaultMode=292 --set main.secretDefaultMode=292
  --set main.runtime.material.secretDefaultMode=292
  --set main.fileConfig.authConfig.material.secretDefaultMode=292
  --set main.fileConfig.llmGatewayClientMaterial.defaultMode=292
  --set main.fileConfig.deepwikiClientMaterial.defaultMode=292
  --set main.fileConfig.inventoryClientMaterial.defaultMode=292
  --set main.fileConfig.vectorClientMaterial.defaultMode=292
  --set vector.mainClient.defaultMode=292)
if render "$WORK/nogroup.yaml" "${ALL[@]}" "${NO_GROUP[@]}"; then
  check "$WORK/nogroup.yaml" none any && pass "0444 without an fsGroup" || fail "0444 without an fsGroup"
else
  fail "0444 without an fsGroup did not render"
fi

echo "== a key-ring mode the pod cannot read (0010) is refused with the value named"
if helm template --api-versions cert-manager.io/v1 test "$CHART" "${BASE[@]}" "${ALL[@]}" --set vault.keyring.defaultMode=8 \
    >/dev/null 2>"$WORK/unreadable.txt"; then
  fail "vault.keyring.defaultMode 0010 rendered"
elif grep -q "vault.keyring.defaultMode" "$WORK/unreadable.txt"; then
  pass "an unreadable key-ring mode fails the render with the value named"
else
  cat "$WORK/unreadable.txt" >&2
  fail "the refusal does not name vault.keyring.defaultMode"
fi

if [ "$failures" -ne 0 ]; then
  echo "render-main-secret-modes.sh: ${failures} failure(s)" >&2
  exit 1
fi
echo "render-main-secret-modes.sh: all checks passed"
