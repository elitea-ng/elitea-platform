#!/usr/bin/env bash
# render-audit-export-sinks.sh — the export grace reaches both processes and
# the expiry-before-export alert renders and FIRES (ADR-0058 E4.9, #2396).
#
# Renders the chart and checks:
#   - main.auditExport.expiryGrace (default 72h) reaches Main's ConfigMap as
#     ELITEA_AUDIT_EXPORT_EXPIRY_GRACE and the scheduler's as
#     AUDIT_RETENTION_EXPORT_GRACE, one value for both; a changed value
#     reaches both; an explicit env entry still wins for its process;
#   - with an audit exporter and the Prometheus Operator API, the export's
#     PrometheusRule holds EliteaAuditExportExpiredUnexported with its
#     expression and severity critical; it groups by stream and sink only;
#   - this script is run by .github/workflows/helm-lint.yml.
# Then, with promtool, `promtool test rules` on
# fixtures/audit-export-alerts.test.yaml proves the alert fires on the first
# loss, on a series that appears late, resolves after the window, and does
# not fire on a series that stays at 0. A mutation of the rule (the
# late-series arm removed) must make the fixture FAIL.
#
# PROMTOOL names the binary (default: promtool on PATH). CI sets
# AUDIT_EXPORT_ALERTS_REQUIRE_PROMTOOL=1, so a missing promtool fails the
# job instead of reading as a pass.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
DIR="$(cd "$(dirname "$0")/../.." && pwd)"
REPO="$(cd "$DIR/.." && pwd)"
HELM_BIN="${HELM:-helm}"
PROMTOOL="${PROMTOOL:-promtool}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

render() {
  local only="$1"
  shift
  "$HELM_BIN" template elitea "$DIR/helm/elitea" -n elitea -f "$FEATURES_OFF" \
    --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
    --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
    "$@" --show-only "$only"
}

fail() { echo "render-audit-export-sinks: $*" >&2; exit 1; }

grep -q 'render-audit-export-sinks.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run this script"
grep -q 'AUDIT_EXPORT_ALERTS_REQUIRE_PROMTOOL: "1"' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not set AUDIT_EXPORT_ALERTS_REQUIRE_PROMTOOL=1"

main_value() { render templates/main/configmap.yaml "${@:2}" | grep -E "^  $1: " | sed -E 's/^[^:]+: //'; }
scheduler_value() { render templates/scheduler/configmap.yaml "${@:2}" | grep -E "^  $1: " | sed -E 's/^[^:]+: //'; }

[ "$(main_value ELITEA_AUDIT_EXPORT_EXPIRY_GRACE)" = '"72h"' ] || fail "Main does not get the default grace 72h"
[ "$(scheduler_value AUDIT_RETENTION_EXPORT_GRACE)" = '"72h"' ] || fail "the scheduler does not get the default grace 72h"
[ "$(main_value ELITEA_AUDIT_EXPORT_EXPIRY_GRACE --set-string main.auditExport.expiryGrace=96h)" = '"96h"' ] \
  || fail "Main does not follow main.auditExport.expiryGrace"
[ "$(scheduler_value AUDIT_RETENTION_EXPORT_GRACE --set-string main.auditExport.expiryGrace=96h)" = '"96h"' ] \
  || fail "the scheduler does not follow main.auditExport.expiryGrace"
[ "$(main_value ELITEA_AUDIT_EXPORT_EXPIRY_GRACE --set-string main.env.ELITEA_AUDIT_EXPORT_EXPIRY_GRACE=5h)" = '"5h"' ] \
  || fail "an explicit main.env entry does not win"
[ "$(scheduler_value AUDIT_RETENTION_EXPORT_GRACE --set-string scheduler.env.AUDIT_RETENTION_EXPORT_GRACE=6h)" = '"6h"' ] \
  || fail "an explicit scheduler.env entry does not win"
[ "$(render templates/main/configmap.yaml | grep -c 'ELITEA_AUDIT_EXPORT_EXPIRY_GRACE')" = 1 ] \
  || fail "Main's ConfigMap names the grace more than once"
echo "render-audit-export-sinks: the grace reaches Main and the scheduler"

render templates/main/audit-export-monitoring.yaml --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' \
  --set-string main.env.ELITEA_AUDIT_EXPORT_WEBHOOK_URL=https://siem.example.invalid/events > "$TMP/render.yaml"

python3 - "$TMP/render.yaml" "$TMP/rules.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
rules = [d for d in docs if d.get("kind") == "PrometheusRule"]
if len(rules) != 1:
    sys.exit(f"render-audit-export-sinks: want one PrometheusRule, got {len(rules)}")
alerts = {r["alert"]: r for g in rules[0]["spec"]["groups"] for r in g["rules"] if "alert" in r}
a = alerts.get("EliteaAuditExportExpiredUnexported")
if a is None:
    sys.exit(f"render-audit-export-sinks: no EliteaAuditExportExpiredUnexported in {sorted(alerts)}")
want = ("(sum by (stream, sink) (increase(elitea_audit_export_expired_unexported_total[15m])) > 0) or "
        "(sum by (stream, sink) (elitea_audit_export_expired_unexported_total unless elitea_audit_export_expired_unexported_total offset 15m) > 0)")
if " ".join(a["expr"].split()) != want:
    sys.exit(f"render-audit-export-sinks: expression\n  {' '.join(a['expr'].split())}\nwant\n  {want}")
if a["labels"] != {"severity": "critical"}:
    sys.exit(f"render-audit-export-sinks: labels {a['labels']}, want severity: critical")
yaml.safe_dump({"groups": rules[0]["spec"]["groups"]}, open(sys.argv[2], "w"))
PY
echo "render-audit-export-sinks: the chart renders EliteaAuditExportExpiredUnexported"

if ! command -v "$PROMTOOL" >/dev/null 2>&1; then
  if [ "${AUDIT_EXPORT_ALERTS_REQUIRE_PROMTOOL:-0}" = "1" ]; then
    fail "AUDIT_EXPORT_ALERTS_REQUIRE_PROMTOOL=1 and $PROMTOOL is not available"
  fi
  echo "render-audit-export-sinks: render checks passed; promtool tests skipped (set PROMTOOL to a promtool binary)" >&2
  exit 0
fi

cp "$DIR/helm/tests/fixtures/audit-export-alerts.test.yaml" "$TMP/audit-export-alerts.test.yaml"
"$PROMTOOL" check rules "$TMP/rules.yaml"
"$PROMTOOL" test rules "$TMP/audit-export-alerts.test.yaml"

mkdir -p "$TMP/m"
python3 - "$TMP/rules.yaml" > "$TMP/m/rules.yaml" <<'PY'
import sys, yaml
doc = yaml.safe_load(open(sys.argv[1]))
hit = False
for g in doc["groups"]:
    for r in g["rules"]:
        if r.get("alert") == "EliteaAuditExportExpiredUnexported":
            r["expr"] = r["expr"].split("\nor\n")[0]
            hit = True
if not hit:
    sys.exit("mutation target not in the rule")
print(yaml.safe_dump(doc), end="")
PY
cp "$TMP/audit-export-alerts.test.yaml" "$TMP/m/"
if "$PROMTOOL" test rules "$TMP/m/audit-export-alerts.test.yaml" >/dev/null 2>&1; then
  fail "the fixture passes the rule without its late-series arm"
fi
echo "render-audit-export-sinks: passed"
