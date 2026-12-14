#!/usr/bin/env bash
# render-gateway-master-key.sh — elitea-llm-gateway holds NO vault master key.
#
# Since #2974 the gateway takes every provider and guardrail secret from
# elitea-main's ProviderCredentialService and opens no vault (#2975). The chart's
# part:
#
#   * the rendered gateway Deployment, ConfigMap and ExternalSecret inventory
#     carry no SECRETS_MASTER_KEY and no ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS;
#   * it refuses, while rendering, either name in llmGateway.env or
#     llmGateway.secrets (an old values file does not silently keep a key in
#     the process environment);
#   * elitea-main still gets its own key, from vault.masterKey.
#
# Every assertion reads the RENDERED output.
#
# Usage: deploy/helm/tests/render-gateway-master-key.sh
# Needs: helm, yq. No cluster, no network.
set -euo pipefail
# Every `helm template` here starts from the pre-S10 feature switches
# (fixtures/features-off.yaml: runtime, worker, vector, Qdrant, DeepWiki and
# Inventory off), prepended so that any values file or --set a render names
# wins; each render turns on what it tests. render-default-on.sh covers the
# shipped defaults.
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
_helm_bin="${HELM:-helm}"
helm() {
  if [ "${1:-}" = template ]; then shift; command "$_helm_bin" template -f "$FEATURES_OFF" "$@"
  else command "$_helm_bin" "$@"; fi
}
HELM=helm

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
# The gateway's own guards (GATEWAY_SELF_LLM_ORIGINS, egressPosture) refuse a
# render that does not decide them, and guards.yaml demands the elitea-main
# ingress decision whenever network policies are on. These values settle them
# so every refusal below can only come from the master-key logic; each guard is
# asserted by its own script (render-llm-path.sh, render-network-policies.sh).
ONLY_GATEWAY=(--set main.enabled=false --set web.enabled=false --set scheduler.enabled=false
  --set otelCollector.enabled=false --set worker.enabled=false
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted
  --set networkPolicies.main.noExternalIngress=true)
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

for tool in helm yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-gateway-master-key.sh needs $tool on PATH" >&2; exit 2; }
done

# render <out file> [helm args...]
render() {
  local out="$1"
  shift
  helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_GATEWAY[@]}" "$@" >"$out" 2>"$WORK/err.txt"
}

refuses() {
  local description="$1" expected="$2"
  shift 2
  local output
  if output="$(helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_GATEWAY[@]}" "$@" 2>&1)"; then
    fail "the chart rendered $description, and the gateway would then hold a vault key"
  elif grep -qE "$expected" <<<"$output"; then
    pass "the chart refuses $description while it renders"
  else
    fail "the chart refuses $description but the message does not name '$expected':
$output"
  fi
}

gatewayEnvNames() {
  yq 'select(.kind == "Deployment" and .metadata.name == "elitea-llm-gateway") | .spec.template.spec.containers[].env[].name' "$1"
}

# 1. Defaults: the gateway Deployment has neither name, and the key appears
# nowhere in a gateway ConfigMap.
if render "$WORK/default.yaml"; then
  [ -n "$(gatewayEnvNames "$WORK/default.yaml")" ] \
    && pass "the gateway Deployment rendered" \
    || fail "no gateway Deployment env was rendered; the checks below would prove nothing"
  if gatewayEnvNames "$WORK/default.yaml" | grep -qE '^(SECRETS_MASTER_KEY|ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS)$'; then
    fail "the gateway Deployment carries a vault key variable"
  else
    pass "the gateway Deployment carries no SECRETS_MASTER_KEY or unwrapped opt-out"
  fi
  if yq 'select(.kind == "ConfigMap") | .data | keys | .[]' "$WORK/default.yaml" | grep -qE '^(SECRETS_MASTER_KEY|ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS)$'; then
    fail "a ConfigMap carries a vault key variable"
  else
    pass "no ConfigMap carries a vault key variable"
  fi
  if grep -q 'secrets-master-key' "$WORK/default.yaml"; then
    fail "a gateway-only render references the secrets-master-key Secret key"
  else
    pass "a gateway-only render never references secrets-master-key"
  fi
else
  fail "the default render failed: $(cat "$WORK/err.txt")"
fi

# 2. The external-secrets inventory lists no master key for the gateway.
if render "$WORK/es.yaml" --set externalSecrets.enabled=true --set externalSecrets.secretStoreRef.name=render-only --set externalSecrets.remoteKey=render-only; then
  grep -q 'secrets-master-key\|SECRETS_MASTER_KEY' "$WORK/es.yaml" \
    && fail "the external-secrets render of a gateway-only release names the master key" \
    || pass "the external-secrets render of a gateway-only release names no master key"
else
  fail "the external-secrets render failed: $(cat "$WORK/err.txt")"
fi

# 3. Refusals: any source of the key for the gateway, old or new.
refuses "a plaintext SECRETS_MASTER_KEY in llmGateway.env" 'SECRETS_MASTER_KEY is refused' \
  --set-string llmGateway.env.SECRETS_MASTER_KEY=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
refuses "an llmGateway.secrets SECRETS_MASTER_KEY reference" 'SECRETS_MASTER_KEY is refused' \
  --set llmGateway.secrets.SECRETS_MASTER_KEY.secretName=elitea-llm-gateway-secrets \
  --set llmGateway.secrets.SECRETS_MASTER_KEY.key=secrets-master-key
refuses "a custom Secret and says where it moves" 'move that secretName and key to vault.masterKey' \
  --set llmGateway.secrets.SECRETS_MASTER_KEY.secretName=my-vault \
  --set llmGateway.secrets.SECRETS_MASTER_KEY.key=fernet
refuses "the gateway development opt-out" 'ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS is refused' \
  --set-string llmGateway.env.ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS=true

# 4. elitea-main still gets its key, from vault.masterKey.
if helm template --api-versions cert-manager.io/v1 test-release "$CHART" --set llmGateway.enabled=false --set web.enabled=false \
  --set scheduler.enabled=false --set otelCollector.enabled=false --set worker.enabled=false \
  --set networkPolicies.main.noExternalIngress=true >"$WORK/main.yaml" 2>"$WORK/err.txt"; then
  [ "$(yq 'select(.kind == "Deployment" and .metadata.name == "elitea-main") | .spec.template.spec.containers[0].env[] | select(.name == "SECRETS_MASTER_KEY") | .valueFrom.secretKeyRef.key' "$WORK/main.yaml")" = "secrets-master-key" ] \
    && pass "elitea-main reads SECRETS_MASTER_KEY from vault.masterKey" \
    || fail "elitea-main has no SECRETS_MASTER_KEY from vault.masterKey"
else
  fail "the elitea-main render failed: $(cat "$WORK/err.txt")"
fi

echo
if [ "$failures" -eq 0 ]; then
  echo "render-gateway-master-key: all checks passed"
else
  echo "render-gateway-master-key: $failures check(s) failed" >&2
  exit 1
fi
