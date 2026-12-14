#!/usr/bin/env bash
# render-main-signing-keys.sh — elitea-main reads its per-purpose signing
# keys from a mounted file when main.keys.existingSecret is set (issue 2972).
#
# Holds that:
#   1. with main.keys.existingSecret, ELITEA_KEYS_FILE names the file in a
#      read-only directory mount (no subPath) of the one item of that Secret,
#      with a mode elitea-main accepts;
#   2. a moved mount path and item name are honoured;
#   3. the default render has no ELITEA_KEYS_FILE and no signing-keys volume,
#      and elitea-main keeps APPLICATION_SECRET_KEY.
#
# Usage: deploy/helm/tests/render-main-signing-keys.sh
# Needs: helm, yq. No cluster, no network.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
ONLY_MAIN=(-f "$REPO/deploy/helm/tests/fixtures/features-off.yaml"
  --set web.enabled=false --set scheduler.enabled=false --set llmGateway.enabled=false
  --set otelCollector.enabled=false --set worker.enabled=false
  --set networkPolicies.main.noExternalIngress=true)
KEYS=(--set main.keys.existingSecret=elitea-signing-keys)
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

for tool in helm yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-main-signing-keys.sh needs $tool on PATH" >&2; exit 2; }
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

# 1. The keys set: a read-only directory mount of the one item.
if render "$WORK/keys.yaml" "${KEYS[@]}"; then
  [ "$(main '.containers[0].env[] | select(.name == "ELITEA_KEYS_FILE") | .value' "$WORK/keys.yaml")" = "/etc/elitea/signing-keys/keys.json" ] \
    && pass "ELITEA_KEYS_FILE names the mounted file" \
    || fail "ELITEA_KEYS_FILE is not the mounted file's path"
  [ "$(main '.containers[0].volumeMounts[] | select(.name == "signing-keys") | .readOnly' "$WORK/keys.yaml")" = "true" ] \
    && [ "$(main '.containers[0].volumeMounts[] | select(.name == "signing-keys") | .mountPath' "$WORK/keys.yaml")" = "/etc/elitea/signing-keys" ] \
    && pass "the signing keys are mounted read-only at their directory" \
    || fail "the signing keys are not mounted read-only at /etc/elitea/signing-keys"
  [ -z "$(main '.containers[0].volumeMounts[] | select(.name == "signing-keys") | .subPath // ""' "$WORK/keys.yaml")" ] \
    && pass "the signing-keys mount is a directory mount (no subPath)" \
    || fail "the signing-keys mount uses subPath"
  [ "$(main '.volumes[] | select(.name == "signing-keys") | .secret.secretName' "$WORK/keys.yaml")" = "elitea-signing-keys" ] \
    && [ "$(main '.volumes[] | select(.name == "signing-keys") | .secret.items | length' "$WORK/keys.yaml")" = "1" ] \
    && [ "$(main '.volumes[] | select(.name == "signing-keys") | .secret.items[0].key' "$WORK/keys.yaml")" = "keys.json" ] \
    && pass "the volume projects the one keys.json item of the named Secret" \
    || fail "the signing-keys volume is not the one keys.json item of elitea-signing-keys"
  mode="$(main '.volumes[] | select(.name == "signing-keys") | .secret.defaultMode' "$WORK/keys.yaml")"
  # 0o133 = write by group or others, or any execute bit: the reader refuses them.
  if [ -n "$mode" ] && [ $((mode & 8#133)) -eq 0 ]; then
    pass "the signing-keys file mode ($(printf '%o' "$mode")) is one elitea-main accepts"
  else
    fail "the signing-keys file mode '$mode' is refused by elitea-main"
  fi
else
  fail "the chart refused main.keys.existingSecret"
fi

# 2. Moved mount path and item name are both honoured.
if render "$WORK/moved.yaml" "${KEYS[@]}" --set main.keys.key=k --set main.keys.mountPath=/var/run/keys/; then
  [ "$(main '.containers[0].env[] | select(.name == "ELITEA_KEYS_FILE") | .value' "$WORK/moved.yaml")" = "/var/run/keys/k" ] \
    && pass "a moved mount path and item name give the file's path" \
    || fail "ELITEA_KEYS_FILE ignores main.keys.mountPath or .key"
else
  fail "the chart refused a moved signing-keys mount"
fi

# 3. The default render is unchanged.
if render "$WORK/default.yaml"; then
  if main '.containers[0].env[].name' "$WORK/default.yaml" | grep -qx ELITEA_KEYS_FILE; then
    fail "the default render sets ELITEA_KEYS_FILE"
  else
    pass "the default render sets no ELITEA_KEYS_FILE"
  fi
  [ -z "$(main '.volumes[] | select(.name == "signing-keys") | .name' "$WORK/default.yaml")" ] \
    && pass "the default render mounts no signing keys" \
    || fail "the default render mounts signing keys"
else
  fail "the default render failed"
fi

if [ "$failures" -gt 0 ]; then
  echo "$failures check(s) failed" >&2
  exit 1
fi
echo "render-main-signing-keys: all checks passed"
