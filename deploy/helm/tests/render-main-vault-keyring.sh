#!/usr/bin/env bash
# render-main-vault-keyring.sh — elitea-main reads the vault master key ring
# from a mounted file when vault.keyring.existingSecret is set (issue 2956).
#
#   * the Secret item is mounted read-only, as a directory (no subPath), with a
#     mode the binary accepts (never writable by group or others, never
#     executable), and ELITEA_VAULT_KEYRING_FILE names the file in it;
#   * elitea-main is then given no SECRETS_MASTER_KEY variable, and an
#     explicit main.secrets.SECRETS_MASTER_KEY beside the ring fails the
#     render;
#   * the main migrate Job carries no master key either way;
#   * the LLM gateway holds no vault key (#2974, #2975);
#   * with the default values nothing changes: no mount, no file variable, the
#     key from vault.masterKey, and the release notes warn that the key
#     is in the process environment.
#
# Every assertion reads the RENDERED manifests.
#
# Usage: deploy/helm/tests/render-main-vault-keyring.sh
# Needs: helm, yq. No cluster, no network.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
# The same reduced install as render-main-master-key.sh: only elitea-main,
# with the network-policy decision every render must carry.
ONLY_MAIN=(-f "$REPO/deploy/helm/tests/fixtures/features-off.yaml"
  --set web.enabled=false --set scheduler.enabled=false --set llmGateway.enabled=false
  --set otelCollector.enabled=false --set worker.enabled=false
  --set networkPolicies.main.noExternalIngress=true)
RING=(--set vault.keyring.existingSecret=elitea-vault-keyring)
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

for tool in helm yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-main-vault-keyring.sh needs $tool on PATH" >&2; exit 2; }
done

render() {
  local out="$1"
  shift
  if ! helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_MAIN[@]}" "$@" >"$out" 2>"$WORK/err.txt"; then
    cat "$WORK/err.txt" >&2
    return 1
  fi
}

main() {
  yq "select(.kind == \"Deployment\" and .metadata.name == \"elitea-main\") | .spec.template.spec | $1" "$2"
}

env_names() {
  main '.containers[0].env[].name' "$1"
}

migrate_env_names() {
  yq 'select(.kind == "Job") | .spec.template.spec | (.containers[], (.initContainers // [])[]) | (.env // [])[].name' "$1"
}

# 1. The ring set: a read-only directory mount of the one item.
if render "$WORK/ring.yaml" "${RING[@]}"; then
  [ "$(main '.containers[0].env[] | select(.name == "ELITEA_VAULT_KEYRING_FILE") | .value' "$WORK/ring.yaml")" = "/etc/elitea/vault-keyring/keyring.json" ] \
    && pass "ELITEA_VAULT_KEYRING_FILE names the mounted file" \
    || fail "ELITEA_VAULT_KEYRING_FILE is not the mounted file's path"
  [ "$(main '.containers[0].volumeMounts[] | select(.name == "vault-keyring") | .readOnly' "$WORK/ring.yaml")" = "true" ] \
    && [ "$(main '.containers[0].volumeMounts[] | select(.name == "vault-keyring") | .mountPath' "$WORK/ring.yaml")" = "/etc/elitea/vault-keyring" ] \
    && pass "the key ring is mounted read-only at its directory" \
    || fail "the key ring is not mounted read-only at /etc/elitea/vault-keyring"
  [ -z "$(main '.containers[0].volumeMounts[] | select(.name == "vault-keyring") | .subPath // ""' "$WORK/ring.yaml")" ] \
    && pass "the key-ring mount is a directory mount (no subPath)" \
    || fail "the key-ring mount uses subPath"
  [ "$(main '.volumes[] | select(.name == "vault-keyring") | .secret.secretName' "$WORK/ring.yaml")" = "elitea-vault-keyring" ] \
    && [ "$(main '.volumes[] | select(.name == "vault-keyring") | .secret.items | length' "$WORK/ring.yaml")" = "1" ] \
    && [ "$(main '.volumes[] | select(.name == "vault-keyring") | .secret.items[0].key' "$WORK/ring.yaml")" = "keyring.json" ] \
    && pass "the volume projects the one keyring.json item of the named Secret" \
    || fail "the key-ring volume is not the one keyring.json item of elitea-vault-keyring"
  mode="$(main '.volumes[] | select(.name == "vault-keyring") | .secret.defaultMode' "$WORK/ring.yaml")"
  # 0o133 = write by group or others, or any execute bit: the reader refuses them.
  if [ -n "$mode" ] && [ $((mode & 8#133)) -eq 0 ]; then
    pass "the key-ring file mode ($(printf '%o' "$mode")) is one elitea-main accepts"
  else
    fail "the key-ring file mode '$mode' is refused by elitea-main"
  fi
  if env_names "$WORK/ring.yaml" | grep -qx SECRETS_MASTER_KEY; then
    fail "elitea-main still carries SECRETS_MASTER_KEY beside the key ring"
  else
    pass "elitea-main carries no SECRETS_MASTER_KEY beside the key ring"
  fi
  if migrate_env_names "$WORK/ring.yaml" | grep -qE '^(SECRETS_MASTER_KEY|ELITEA_VAULT_KEYRING_FILE)$'; then
    fail "a Job carries the vault master key"
  else
    pass "no Job carries the vault master key"
  fi
else
  fail "the chart refused vault.keyring.existingSecret"
fi

# 2. Moved mount path and item name are both honoured.
if render "$WORK/moved.yaml" "${RING[@]}" --set vault.keyring.key=ring --set vault.keyring.mountPath=/var/run/ring/; then
  [ "$(main '.containers[0].env[] | select(.name == "ELITEA_VAULT_KEYRING_FILE") | .value' "$WORK/moved.yaml")" = "/var/run/ring/ring" ] \
    && pass "a moved mount path and item name give the file's path" \
    || fail "ELITEA_VAULT_KEYRING_FILE ignores vault.keyring.mountPath or .key"
else
  fail "the chart refused a moved key-ring mount"
fi

# 3. A second copy of the key in the environment is refused.
if output="$(helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_MAIN[@]}" "${RING[@]}" \
  --set main.secrets.SECRETS_MASTER_KEY.secretName=x --set main.secrets.SECRETS_MASTER_KEY.key=y 2>&1)"; then
  fail "the chart rendered main.secrets.SECRETS_MASTER_KEY beside the key ring"
elif grep -q 'vault.keyring.existingSecret' <<<"$output"; then
  pass "the chart refuses main.secrets.SECRETS_MASTER_KEY beside the key ring"
else
  fail "the refusal does not name vault.keyring.existingSecret:
$output"
fi

# 3b. The env-map refusals hold in key-ring mode too: main.env is rendered
# into the ConfigMap and into the migrate Job's plain env, so a key there
# would land in both.
if output="$(helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_MAIN[@]}" "${RING[@]}" \
  --set main.env.SECRETS_MASTER_KEY=leakme 2>&1)"; then
  fail "the chart rendered main.env.SECRETS_MASTER_KEY beside the key ring"
elif grep -q 'main.env.SECRETS_MASTER_KEY is refused' <<<"$output" && ! grep -q leakme <<<"$output"; then
  pass "the chart refuses main.env.SECRETS_MASTER_KEY beside the key ring, without repeating it"
else
  fail "the main.env.SECRETS_MASTER_KEY refusal is missing or repeats the value:
$output"
fi
if output="$(helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_MAIN[@]}" "${RING[@]}" \
  --set main.env.ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS=true \
  --set main.env.OIDC_ISSUER_URL=https://idp.invalid 2>&1)"; then
  fail "the chart rendered the development opt-out beside a sign-in configuration in key-ring mode"
elif grep -q 'ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS' <<<"$output"; then
  pass "the chart refuses the development opt-out beside a sign-in configuration in key-ring mode"
else
  fail "the opt-out refusal does not name ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS:
$output"
fi

# 4. The defaults are unchanged: no mount, the variable from vault.masterKey,
# a Secret, and a warning in the release notes.
if render "$WORK/default.yaml"; then
  [ -z "$(main '.volumes[] | select(.name == "vault-keyring") | .name' "$WORK/default.yaml")" ] \
    && ! env_names "$WORK/default.yaml" | grep -qx ELITEA_VAULT_KEYRING_FILE \
    && pass "the defaults mount no key ring" \
    || fail "the defaults mount a key ring"
  [ "$(main '.containers[0].env[] | select(.name == "SECRETS_MASTER_KEY") | .valueFrom.secretKeyRef.name' "$WORK/default.yaml")" = "elitea-llm-gateway-secrets" ] \
    && pass "the defaults still hand elitea-main SECRETS_MASTER_KEY" \
    || fail "the defaults no longer hand elitea-main SECRETS_MASTER_KEY"
else
  fail "the chart refused its defaults"
fi
notes() {
# `helm install --dry-run` takes no --api-versions, so the cert-manager API
# the default otelCollector.mtls.enabled=true needs is absent: plaintext
# OTLP here, which these NOTES checks do not read (#3649).
  helm install --dry-run=client --set otelCollector.mtls.enabled=false test-release "$CHART" "${ONLY_MAIN[@]}" "$@" 2>/dev/null | sed -n '/^NOTES:/,$p'
}
grep -q '^WARNING: elitea-main reads the vault master key from the SECRETS_MASTER_KEY' <<<"$(notes)" \
  && pass "the release notes warn when the key is in the environment" \
  || fail "the release notes do not warn about SECRETS_MASTER_KEY in the environment"
grep -q 'SECRETS_MASTER_KEY' <<<"$(notes "${RING[@]}")" \
  && fail "the release notes warn although the key ring is mounted" \
  || pass "the release notes do not warn with the key ring mounted"

# 5. The gateway holds no vault key at all (#2974, #2975), ring or not.
if helm template --api-versions cert-manager.io/v1 test-release "$CHART" -f "$REPO/deploy/helm/tests/fixtures/features-off.yaml" \
  --set networkPolicies.main.noExternalIngress=true \
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1 \
  --set llmGateway.egressPosture=public-unrestricted "${RING[@]}" >"$WORK/gateway.yaml" 2>"$WORK/err.txt"; then
  gw="$(yq 'select(.kind == "Deployment" and .metadata.name == "elitea-llm-gateway") | .spec.template.spec.containers[0].env[] | select(.name == "SECRETS_MASTER_KEY") | .name' "$WORK/gateway.yaml")"
  [ -z "$gw" ] \
    && pass "the LLM gateway has no SECRETS_MASTER_KEY beside elitea-main's key ring" \
    || fail "the LLM gateway carries SECRETS_MASTER_KEY"
  [ -z "$(yq 'select(.kind == "Deployment" and .metadata.name == "elitea-llm-gateway") | .spec.template.spec.volumes[] | select(.name == "vault-keyring") | .name' "$WORK/gateway.yaml")" ] \
    && pass "the LLM gateway mounts no key ring" \
    || fail "the LLM gateway mounts the key ring"
else
  cat "$WORK/err.txt" >&2
  fail "the chart refused the key ring with the gateway on"
fi

if [ "$failures" -gt 0 ]; then
  echo "$failures check(s) failed" >&2
  exit 1
fi
echo "all vault key-ring render checks passed"
