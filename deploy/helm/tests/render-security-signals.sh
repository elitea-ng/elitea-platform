#!/usr/bin/env bash
# render-security-signals.sh: the chart keys of the security signal store,
# main.securitySignals (ADR-0058 decision 8, E0.10b #2635, and the address
# keys of E7.4 #2432).
#
#   1. every key maps to its ELITEA_SECURITY_SIGNALS_* variable in the
#      rendered elitea-main ConfigMap, with the documented defaults, and the
#      set of rendered names is exactly the set the Go reader reads
#      (internal/securitysignal/config.go and keys/keys.go);
#   2. defaultIdentityMode=pseudonymous renders pseudonymous, and nothing set
#      renders identified;
#   3. the key file paths reach the Main ConfigMap and the gateway Deployment;
#   4. an invalid value (an unknown identity mode, a negative window, a delay
#      under a day, a category list without platform), an unknown key under
#      the block, and a main.env / llmGateway.env entry of a chart-owned name
#      fail `helm template` with the key named; `helm lint` accepts the block
#      and rejects an unknown key;
#   5. `helm template` twice gives byte-identical output;
#   6. this script is listed in .github/workflows/helm-lint.yml and in the
#      Taskfile's helm lint task.
#
# Usage: deploy/helm/tests/render-security-signals.sh
# Needs: helm, yq. No cluster, no network (charts/ built by helm:deps).
set -euo pipefail

TESTS="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$TESTS/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
HELM_BIN="${HELM:-helm}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

for tool in "$HELM_BIN" yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-security-signals.sh needs $tool on PATH" >&2; exit 2; }
done

BASE=(-n elitea -f "$TESTS/fixtures/features-off.yaml"
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)

render() { "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$CHART" "${BASE[@]}" "$@"; }

passed=0
fail() { echo "render-security-signals: FAIL: $*" >&2; exit 1; }
ok() { passed=$((passed + 1)); echo "  ok: $*"; }

# main_env NAME FILE: the value of NAME in elitea-main's ConfigMap.
main_env() {
  yq "select(.kind == \"ConfigMap\" and .metadata.name == \"elitea-main-config\") | .data.$1" "$2"
}
# gateway_env NAME FILE: the value of NAME on the gateway container.
gateway_env() {
  yq "select(.kind == \"Deployment\" and .metadata.name == \"elitea-llm-gateway\") | .spec.template.spec.containers[0].env[] | select(.name == \"$1\") | .value" "$2"
}

# 6. The CI guard first: a script no workflow runs never runs.
grep -q 'render-security-signals.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run render-security-signals.sh"
grep -q 'render-security-signals.sh' "$REPO/Taskfile.yml" \
  || fail "Taskfile.yml does not run render-security-signals.sh"
ok "the script is wired into helm-lint.yml and Taskfile.yml"

# 1. Defaults.
render >"$TMP/default.yaml" 2>"$TMP/err" || { cat "$TMP/err" >&2; fail "the default render failed"; }
DEFAULTS="$(cat <<'TABLE'
ELITEA_SECURITY_SIGNALS_ENABLED=true
ELITEA_SECURITY_SIGNALS_ENABLED_CATEGORIES=
ELITEA_SECURITY_SIGNALS_NOTICE_SHOW_CONTROL_NAME=false
ELITEA_SECURITY_SIGNALS_COALESCING_WINDOW_SECONDS=60
ELITEA_SECURITY_SIGNALS_CONTENT_LEVEL_CEILING=metadata
ELITEA_SECURITY_SIGNALS_DEFAULT_IDENTITY_MODE=identified
ELITEA_SECURITY_SIGNALS_ADDRESS_TRUNCATION=truncated
ELITEA_SECURITY_SIGNALS_PROJECT_SINKS_ENABLED=false
ELITEA_SECURITY_SIGNALS_PROJECT_SINK_IDENTITY_CEILING=pseudonymous
ELITEA_SECURITY_SIGNALS_PROJECT_SINK_CONTENT_CEILING=metadata
ELITEA_SECURITY_SIGNALS_ADDRESS_LEDGER_DELAY=
ELITEA_SECURITY_SIGNALS_ADDRESS_SWEEP_INTERVAL=300s
ELITEA_SECURITY_SIGNALS_ADDRESS_SWEEP_BATCH=500
ELITEA_SECURITY_SIGNALS_AUTHENTICATED_BUDGET=4096
ELITEA_SECURITY_SIGNALS_PREAUTH_BUDGET=1024
ELITEA_SECURITY_SIGNALS_PREAUTH_TABLE_SIZE=1024
ELITEA_SECURITY_SIGNALS_PREAUTH_PREFIX_KEYS=16
ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_KEY=10
ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_PREFIX=100
ELITEA_SECURITY_SIGNALS_ROW_CAP_KEYS=16384
ELITEA_SECURITY_SIGNALS_WINDOW_SWEEP_INTERVAL=5s
ELITEA_SECURITY_SIGNALS_WINDOW_SWEEP_GRACE=10s
ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED=true
ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT=
ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE=/etc/elitea/security-signal-keys/main/hmac-key.json
ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE=/etc/elitea/security-signal-keys/main/signing-key.json
ELITEA_SECURITY_SIGNALS_GATEWAY_PUBLIC_KEYS_FILE=/etc/elitea/security-signal-keys/main/gateway-public-keys.json
ELITEA_SECURITY_SIGNALS_SINK_KEYS_DIR=
ELITEA_SECURITY_SIGNALS_SINK_NAMES=
TABLE
)"
# check_table TABLE FILE: every NAME=value line of TABLE is the rendered value.
check_table() {
  local line name want got n=0
  while IFS= read -r line; do
    name="${line%%=*}"
    want="${line#*=}"
    got="$(main_env "$name" "$2")"
    [ "$got" = "$want" ] || fail "$name = '$got', want '$want'"
    n=$((n + 1))
  done <<<"$1"
  echo "$n"
}
n="$(check_table "$DEFAULTS" "$TMP/default.yaml")"
ok "every key renders its documented default ($n variables; the key files point into the E0.14c mounts)"

rendered="$(yq 'select(.kind == "ConfigMap" and .metadata.name == "elitea-main-config") | .data | keys | .[]' "$TMP/default.yaml" \
  | grep '^ELITEA_SECURITY_SIGNALS_' | sort)"
read_by_go="$(grep -hoE '"ELITEA_SECURITY_SIGNALS_[A-Z0-9_]+"' \
    "$REPO/services/elitea-main/internal/securitysignal/config.go" \
    "$REPO/services/elitea-main/internal/securitysignal/keys/keys.go" \
    "$REPO/services/elitea-main/internal/auditexport/config.go" | tr -d '"' | sort -u)"
[ "$rendered" = "$read_by_go" ] || fail "the rendered names and the names elitea-main reads differ:
$(diff <(echo "$rendered") <(echo "$read_by_go") || true)"
ok "the rendered names are exactly the names elitea-main reads"
for pair in ELITEA_SECURITY_SIGNALS_CONTENT_DIGEST_KEY_FILE=/etc/elitea/security-signal-keys/gateway/content-digest-key.json \
  ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE=/etc/elitea/security-signal-keys/gateway/signing-key.json; do
  name="${pair%%=*}"
  [ "$(gateway_env "$name" "$TMP/default.yaml")" = "${pair#*=}" ] || fail "gateway $name is not the file in the key mount by default"
  yq "select(.kind == \"Deployment\" and .metadata.name == \"elitea-llm-gateway\") | .spec.template.spec.containers[0].env[] | select(.name == \"$name\") | .name" "$TMP/default.yaml" | grep -q "$name" \
    || fail "the gateway Deployment does not state $name"
done
ok "the gateway states its two key file variables, the files in the key mount by default (E0.14c)"

# 1b. Each key maps to its variable.
render \
  --set main.securitySignals.enabled=false \
  --set 'main.securitySignals.enabledCategories={access,platform}' \
  --set main.securitySignals.noticeShowControlName=true \
  --set main.securitySignals.coalescingWindowSeconds=120 \
  --set main.securitySignals.contentLevelCeiling=reference \
  --set main.securitySignals.addressTruncation.export=full \
  --set main.securitySignals.projectSinks.enabled=true \
  --set main.securitySignals.projectSinks.identityCeiling=identified \
  --set main.securitySignals.projectSinks.contentCeiling=reference \
  --set main.securitySignals.addressTruncation.ledgerDelayHours=72 \
  --set main.securitySignals.addressTruncation.sweepIntervalSeconds=600 \
  --set main.securitySignals.addressTruncation.sweepBatch=50 \
  --set main.securitySignals.buffer.authenticatedBudget=8192 \
  --set main.securitySignals.buffer.preAuthBudget=2048 \
  --set main.securitySignals.preAuthAggregation.tableSize=4096 \
  --set main.securitySignals.preAuthAggregation.prefixKeys=32 \
  --set main.securitySignals.rowCaps.perKey=20 \
  --set main.securitySignals.rowCaps.perPrefix=200 \
  --set main.securitySignals.rowCaps.trackedKeys=32768 \
  --set main.securitySignals.windowSweeper.intervalSeconds=2 \
  --set main.securitySignals.windowSweeper.graceSeconds=0 \
  --set-string main.securitySignals.securityContact=soc@example.test \
  --set-string main.securitySignals.keys.hmacKeyFile=/var/run/elitea/signal-keys/hmac.json \
  --set-string main.securitySignals.keys.signingKeyFile=/var/run/elitea/signal-keys/signing.json \
  --set-string main.securitySignals.keys.gatewayPublicKeysFile=/var/run/elitea/signal-keys/gateway-public.json \
  --set-string main.securitySignals.keys.sinkKeysDir=/var/run/elitea/sink-keys \
  --set-string 'main.securitySignals.keys.sinkNames=siem\,archive' \
  --set-string main.securitySignals.keys.gatewayContentDigestKeyFile=/var/run/elitea/gateway-keys/digest.json \
  --set-string main.securitySignals.keys.gatewaySigningKeyFile=/var/run/elitea/gateway-keys/signing.json \
  >"$TMP/set.yaml" 2>"$TMP/err" || { cat "$TMP/err" >&2; fail "the render with every key set failed"; }
SET="$(cat <<'TABLE'
ELITEA_SECURITY_SIGNALS_ENABLED=false
ELITEA_SECURITY_SIGNALS_ENABLED_CATEGORIES=access,platform
ELITEA_SECURITY_SIGNALS_NOTICE_SHOW_CONTROL_NAME=true
ELITEA_SECURITY_SIGNALS_COALESCING_WINDOW_SECONDS=120
ELITEA_SECURITY_SIGNALS_CONTENT_LEVEL_CEILING=reference
ELITEA_SECURITY_SIGNALS_ADDRESS_TRUNCATION=full
ELITEA_SECURITY_SIGNALS_PROJECT_SINKS_ENABLED=true
ELITEA_SECURITY_SIGNALS_PROJECT_SINK_IDENTITY_CEILING=identified
ELITEA_SECURITY_SIGNALS_PROJECT_SINK_CONTENT_CEILING=reference
ELITEA_SECURITY_SIGNALS_ADDRESS_LEDGER_DELAY=72h
ELITEA_SECURITY_SIGNALS_ADDRESS_SWEEP_INTERVAL=600s
ELITEA_SECURITY_SIGNALS_ADDRESS_SWEEP_BATCH=50
ELITEA_SECURITY_SIGNALS_AUTHENTICATED_BUDGET=8192
ELITEA_SECURITY_SIGNALS_PREAUTH_BUDGET=2048
ELITEA_SECURITY_SIGNALS_PREAUTH_TABLE_SIZE=4096
ELITEA_SECURITY_SIGNALS_PREAUTH_PREFIX_KEYS=32
ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_KEY=20
ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_PREFIX=200
ELITEA_SECURITY_SIGNALS_ROW_CAP_KEYS=32768
ELITEA_SECURITY_SIGNALS_WINDOW_SWEEP_INTERVAL=2s
ELITEA_SECURITY_SIGNALS_WINDOW_SWEEP_GRACE=0s
ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT=soc@example.test
ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE=/var/run/elitea/signal-keys/hmac.json
ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE=/var/run/elitea/signal-keys/signing.json
ELITEA_SECURITY_SIGNALS_GATEWAY_PUBLIC_KEYS_FILE=/var/run/elitea/signal-keys/gateway-public.json
ELITEA_SECURITY_SIGNALS_SINK_KEYS_DIR=/var/run/elitea/sink-keys
ELITEA_SECURITY_SIGNALS_SINK_NAMES=siem,archive
TABLE
)"
n="$(check_table "$SET" "$TMP/set.yaml")"
ok "every main.securitySignals key maps to its variable ($n variables)"
[ "$(gateway_env ELITEA_SECURITY_SIGNALS_CONTENT_DIGEST_KEY_FILE "$TMP/set.yaml")" = /var/run/elitea/gateway-keys/digest.json ] \
  && [ "$(gateway_env ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE "$TMP/set.yaml")" = /var/run/elitea/gateway-keys/signing.json ] \
  || fail "the gateway key file paths did not reach the gateway Deployment"
ok "the gateway key file paths reach the gateway Deployment"

# 2. The identity mode, set and unset.
render --set main.securitySignals.defaultIdentityMode=pseudonymous >"$TMP/pseudo.yaml"
[ "$(main_env ELITEA_SECURITY_SIGNALS_DEFAULT_IDENTITY_MODE "$TMP/pseudo.yaml")" = pseudonymous ] \
  || fail "defaultIdentityMode=pseudonymous did not render pseudonymous"
ok "defaultIdentityMode=pseudonymous renders pseudonymous; unset renders identified"

# 2b. ledgerDelayHours 0 (the default) renders empty, automatic; 24 renders 24h.
render --set main.securitySignals.addressTruncation.ledgerDelayHours=24 >"$TMP/delay.yaml"
[ "$(main_env ELITEA_SECURITY_SIGNALS_ADDRESS_LEDGER_DELAY "$TMP/delay.yaml")" = 24h ] \
  || fail "ledgerDelayHours=24 did not render 24h"
ok "ledgerDelayHours 0 renders empty (automatic) and 24 renders 24h"

# 4. Refusals, each naming its key.
refuses() {
  local description="$1" expected="$2"
  shift 2
  local output
  if output="$(render "$@" 2>&1)"; then
    fail "the chart rendered $description"
  elif grep -qE -- "$expected" <<<"$output"; then
    ok "the chart refuses $description"
  else
    fail "the chart refuses $description but the message does not name '$expected':
$output"
  fi
}
refuses "an unknown identity mode" 'defaultIdentityMode' --set main.securitySignals.defaultIdentityMode=anonymous
refuses "a negative coalescing window" 'coalescingWindowSeconds' --set main.securitySignals.coalescingWindowSeconds=-60
refuses "a window above an hour" 'coalescingWindowSeconds' --set main.securitySignals.coalescingWindowSeconds=3601
refuses "a ledger delay under a day" 'ledgerDelayHours' --set main.securitySignals.addressTruncation.ledgerDelayHours=23
refuses "a ledger delay of one hour" 'ledgerDelayHours' --set main.securitySignals.addressTruncation.ledgerDelayHours=1
refuses "a ledger delay above 30 days" 'ledgerDelayHours' --set main.securitySignals.addressTruncation.ledgerDelayHours=721
refuses "an unknown export form" 'addressTruncation/export|export' --set main.securitySignals.addressTruncation.export=none
refuses "a budget under 64" 'preAuthBudget' --set main.securitySignals.buffer.preAuthBudget=63
refuses "an unknown project sink identity ceiling" 'identityCeiling' --set main.securitySignals.projectSinks.identityCeiling=anonymous
refuses "an unknown project sink content ceiling" 'contentCeiling' --set main.securitySignals.projectSinks.contentCeiling=full
refuses "a negative grace" 'graceSeconds' --set main.securitySignals.windowSweeper.graceSeconds=-1
refuses "a category list without platform" 'enabledCategories' --set 'main.securitySignals.enabledCategories={access}'
refuses "an unknown category" 'enabledCategories' --set 'main.securitySignals.enabledCategories={platform,nonsense}'
refuses "a relative key file path" 'hmacKeyFile' --set-string main.securitySignals.keys.hmacKeyFile=keys/hmac.json
refuses "an unknown key under main.securitySignals" 'securitySignals.*(bogus|additional)|(bogus|additional).*securitySignals' --set main.securitySignals.bogus=1
refuses "a main.env entry of a chart-owned name" 'main.env.ELITEA_SECURITY_SIGNALS_DEFAULT_IDENTITY_MODE' \
  --set-string main.env.ELITEA_SECURITY_SIGNALS_DEFAULT_IDENTITY_MODE=pseudonymous
refuses "an llmGateway.env entry of a chart-owned name" 'llmGateway.env.ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE' \
  --set-string llmGateway.env.ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE=/x

# 4b. helm lint with the schema: the block is accepted, an unknown key is not.
"$HELM_BIN" lint "$CHART" "${BASE[@]}" --set main.securitySignals.defaultIdentityMode=pseudonymous >"$TMP/lint.txt" 2>&1 \
  || { cat "$TMP/lint.txt" >&2; fail "helm lint refused a valid main.securitySignals block"; }
if "$HELM_BIN" lint "$CHART" "${BASE[@]}" --set main.securitySignals.bogus=1 >"$TMP/lint-bad.txt" 2>&1; then
  fail "helm lint accepted an unknown key under main.securitySignals"
fi
ok "helm lint accepts the block and refuses an unknown key under it"

# 5. Two renders, the same bytes.
render >"$TMP/again.yaml"
cmp -s "$TMP/default.yaml" "$TMP/again.yaml" || fail "two renders of the same values differ"
ok "helm template twice gives byte-identical output"

echo "render-security-signals: $passed checks passed"
