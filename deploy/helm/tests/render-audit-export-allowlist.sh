#!/usr/bin/env bash
# render-audit-export-allowlist.sh — the operator allowlist of export sink
# targets (ADR-0058 E4.2, #2389) and the backfill bound (E4.1b, #2660).
#
# Renders the chart and checks:
#   - an empty main.auditExport.allowedTargets renders no file, no variable
#     and no volume;
#   - a list with a Splunk stack host, a Logs Ingestion host with both ids
#     and a Datadog intake host with a credential fingerprint renders the
#     ConfigMap file (its JSON), the variable, the volume, its mount and a
#     checksum annotation that rolls the pods, next to the sinks checksum;
#   - a wildcard on a multi-tenant vendor domain (*.splunkcloud.com,
#     *.datadoghq.com) fails the render with a message that names the entry;
#   - a host on a vendor domain without credentialFingerprints (other than
#     a Logs Ingestion host, which its ids pin) fails the render;
#     so do a Logs Ingestion host without its ids, an unknown key, a bad host
#     and a malformed fingerprint;
#   - main.auditExport.backfillMaxAge (default 720h) reaches Main's ConfigMap
#     as ELITEA_AUDIT_EXPORT_BACKFILL_MAX_AGE, and an explicit env entry wins;
#   - main.auditExport.administratorSinks.enabled (default true, E4.3a)
#     reaches Main's ConfigMap as ELITEA_AUDIT_EXPORT_ADMIN_SINKS_ENABLED,
#     false renders "false", an explicit env entry wins and a value that is
#     not a boolean fails the render;
#   - this script is run by .github/workflows/helm-lint.yml.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
DIR="$(cd "$(dirname "$0")/../.." && pwd)"
REPO="$(cd "$DIR/.." && pwd)"
HELM_BIN="${HELM:-helm}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

render() {
  local only="$1"
  shift
  "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n elitea -f "$FEATURES_OFF" \
    --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
    --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
    "$@" --show-only "$only"
}

fail() { echo "render-audit-export-allowlist: $*" >&2; exit 1; }

grep -q 'render-audit-export-allowlist.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run this script"

main_value() { render templates/main/configmap.yaml "${@:2}" | grep -E "^  $1: " | sed -E 's/^[^:]+: //'; }

[ "$(main_value ELITEA_AUDIT_EXPORT_BACKFILL_MAX_AGE)" = '"720h"' ] || fail "Main does not get the default backfill bound 720h"
[ "$(main_value ELITEA_AUDIT_EXPORT_BACKFILL_MAX_AGE --set-string main.auditExport.backfillMaxAge=48h)" = '"48h"' ] \
  || fail "Main does not follow main.auditExport.backfillMaxAge"
[ "$(main_value ELITEA_AUDIT_EXPORT_BACKFILL_MAX_AGE --set-string main.env.ELITEA_AUDIT_EXPORT_BACKFILL_MAX_AGE=5h)" = '"5h"' ] \
  || fail "an explicit main.env entry does not win"
[ "$(render templates/main/configmap.yaml | grep -c 'ELITEA_AUDIT_EXPORT_BACKFILL_MAX_AGE')" = 1 ] \
  || fail "Main's ConfigMap names the backfill bound more than once"
echo "render-audit-export-allowlist: the backfill bound reaches Main"

[ "$(main_value ELITEA_AUDIT_EXPORT_ADMIN_SINKS_ENABLED)" = '"true"' ] || fail "Main does not get the default administrator sinks switch true"
[ "$(main_value ELITEA_AUDIT_EXPORT_ADMIN_SINKS_ENABLED --set main.auditExport.administratorSinks.enabled=false)" = '"false"' ] \
  || fail "Main does not follow main.auditExport.administratorSinks.enabled=false"
[ "$(main_value ELITEA_AUDIT_EXPORT_ADMIN_SINKS_ENABLED --set-string main.env.ELITEA_AUDIT_EXPORT_ADMIN_SINKS_ENABLED=false)" = '"false"' ] \
  || fail "an explicit main.env administrator sinks switch does not win"
[ "$(render templates/main/configmap.yaml | grep -c 'ELITEA_AUDIT_EXPORT_ADMIN_SINKS_ENABLED')" = 1 ] \
  || fail "Main's ConfigMap names the administrator sinks switch more than once"
if render templates/main/configmap.yaml --set-string main.auditExport.administratorSinks.enabled=yes >/dev/null 2>&1; then
  fail "a non-boolean administrator sinks switch renders"
fi
echo "render-audit-export-allowlist: the administrator sinks switch reaches Main"

render templates/main/configmap.yaml > "$TMP/cm-empty.yaml"
render templates/main/deployment.yaml > "$TMP/dep-empty.yaml"
! grep -q 'ELITEA_AUDIT_EXPORT_ALLOWED_TARGETS_FILE' "$TMP/cm-empty.yaml" || fail "an empty list renders ELITEA_AUDIT_EXPORT_ALLOWED_TARGETS_FILE"
! grep -q 'audit-export-targets' "$TMP/dep-empty.yaml" || fail "an empty list renders the targets volume or its checksum"
if render templates/main/audit-export-targets.yaml >/dev/null 2>&1; then
  fail "an empty list renders the targets ConfigMap"
fi

FP="hmac-2026-01:$(printf 'a%.0s' $(seq 1 64))"
TARGETS='[{"host":"siem.acme.example"},{"host":"acme-dce.westeurope-1.ingest.monitor.azure.com","dataCollectionRuleId":"dcr-0123","entraTenantId":"00000000-0000-0000-0000-000000000001"},{"host":"http-intake.logs.datadoghq.eu","credentialFingerprints":["'"$FP"'"]}]'
SINKS='[{"name":"otel","type":"otlp","endpoint":"https://otel.example.invalid","filter":{"minSeverity":"low","types":["resource.rate_limited"]},"contentLevel":"metadata"}]'
with=(--set-json "main.auditExport.allowedTargets=$TARGETS" --set-json "main.auditExport.sinks=$SINKS")
render templates/main/audit-export-targets.yaml "${with[@]}" > "$TMP/targets.yaml"
render templates/main/configmap.yaml "${with[@]}" > "$TMP/cm.yaml"
render templates/main/deployment.yaml "${with[@]}" > "$TMP/dep.yaml"
python3 - "$TMP/targets.yaml" "$TMP/cm.yaml" "$TMP/dep.yaml" "$FP" <<'PY'
import json, sys, yaml
targets = yaml.safe_load(open(sys.argv[1]))
cm = yaml.safe_load(open(sys.argv[2]))
dep = yaml.safe_load(open(sys.argv[3]))
fp = sys.argv[4]
def die(msg): sys.exit("render-audit-export-allowlist: " + msg)
doc = json.loads(targets["data"]["allowed-targets.json"])
want = {"targets": [
    {"host": "siem.acme.example"},
    {"host": "acme-dce.westeurope-1.ingest.monitor.azure.com", "dataCollectionRuleId": "dcr-0123",
     "entraTenantId": "00000000-0000-0000-0000-000000000001"},
    {"host": "http-intake.logs.datadoghq.eu", "credentialFingerprints": [fp]},
]}
if doc != want:
    die(f"the targets file is {doc}, want {want}")
if cm["data"].get("ELITEA_AUDIT_EXPORT_ALLOWED_TARGETS_FILE") != "/etc/elitea/audit-export-targets/allowed-targets.json":
    die("Main's ConfigMap does not name the targets file")
spec = dep["spec"]["template"]["spec"]
vols = {v["name"]: v for v in spec["volumes"]}
if vols.get("audit-export-targets", {}).get("configMap", {}).get("name") != targets["metadata"]["name"]:
    die("the targets ConfigMap is not a volume of the pod")
main = [c for c in spec["containers"] if c["name"] == "elitea-main" or c["name"].endswith("main")][0]
mounts = {m["name"]: m for m in main["volumeMounts"]}
m = mounts.get("audit-export-targets", {})
if m.get("mountPath") != "/etc/elitea/audit-export-targets" or not m.get("readOnly"):
    die("the targets volume is not mounted read-only into elitea-main")
annotations = dep["spec"]["template"]["metadata"].get("annotations") or {}
for key in ("checksum/audit-export-targets", "checksum/audit-export-sinks"):
    if key not in annotations:
        die(f"no {key} annotation rolls the pods")
PY
echo "render-audit-export-allowlist: the allowlist renders to the file, the variable and the volume"

refuse() {
  local why="$1" targets="$2" want="$3"
  if out="$(render templates/main/configmap.yaml --set-json "main.auditExport.allowedTargets=$targets" 2>&1)"; then
    fail "the render accepted $why"
  fi
  grep -qF "$want" <<<"$out" || fail "the refusal of $why does not say: $want (got: $out)"
}
refuse "a wildcard on splunkcloud.com" '[{"host":"siem.acme.example"},{"host":"*.splunkcloud.com"}]' \
  'main.auditExport.allowedTargets[1] (*.splunkcloud.com): a wildcard on the multi-tenant vendor domain splunkcloud.com'
refuse "a wildcard on datadoghq.com" '[{"host":"*.datadoghq.com"}]' \
  'main.auditExport.allowedTargets[0] (*.datadoghq.com): a wildcard on the multi-tenant vendor domain datadoghq.com'
refuse "a wildcard under datadoghq.com" '[{"host":"*.logs.datadoghq.com"}]' \
  'main.auditExport.allowedTargets[0] (*.logs.datadoghq.com): a wildcard on the multi-tenant vendor domain datadoghq.com'
refuse "a vendor-domain host without fingerprints" '[{"host":"http-intake.logs.datadoghq.com"}]' \
  'main.auditExport.allowedTargets[0] (http-intake.logs.datadoghq.com): a host on the multi-tenant vendor domain datadoghq.com needs credentialFingerprints'
refuse "a bare vendor domain without fingerprints" '[{"host":"splunkcloud.com"}]' \
  'a host on the multi-tenant vendor domain splunkcloud.com needs credentialFingerprints'
refuse "a Logs Ingestion host without its ids" '[{"host":"acme.westeurope-1.ingest.monitor.azure.com","dataCollectionRuleId":"dcr-1"}]' \
  'needs both dataCollectionRuleId and entraTenantId'
refuse "an unknown key" '[{"host":"siem.example.com","apiKey":"x"}]' 'has the key "apiKey", which is not a target key'
refuse "a host with a scheme" '[{"host":"https://siem.example.com"}]' 'host must be a lower-case host name'
refuse "a malformed fingerprint" '[{"host":"siem.example.com","credentialFingerprints":["sha256:abc"]}]' 'a credential fingerprint must be'
if out="$(render templates/main/configmap.yaml --set-json 'main.auditExport.sinks=[{"name":"s","type":"otlp","endpoint":"https://x.invalid","filter":{"severity":"low"}}]' 2>&1)"; then
  fail "the render accepted a sink filter with an unknown key"
fi
grep -q 'not a filter key' <<<"$out" || fail "the refusal of a bad sink filter does not name the key"
echo "render-audit-export-allowlist: passed"
