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
# And the operator export sinks (ADR-0058 E4.1a, #2388):
#   - an empty main.auditExport.sinks renders no file, no variable and no
#     volume;
#   - a two-entry list renders the ConfigMap file, the variable, the volume
#     and its mount, and a checksum annotation that rolls the pods;
#   - no secret value reaches the ConfigMap (an entry only names a file of
#     the Secret), and an entry with a secret-looking key, a reserved name, a
#     duplicate name or a secret file without main.auditExport.secretName
#     fails the render.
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
  "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n elitea -f "$FEATURES_OFF" \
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

SECRET='sinks-secret-value-must-never-render-7f3a'
TWO_SINKS='[{"name":"siem_eu","type":"webhook","url":"https://siem.example.invalid/in","keysFile":"siem-eu-keys.json"},{"name":"otel","type":"otlp","endpoint":"https://otel.example.invalid","headersFile":"otel-headers.json","options":{"protocol":"http"}}]'
render templates/main/configmap.yaml > "$TMP/cm-empty.yaml"
render templates/main/deployment.yaml > "$TMP/dep-empty.yaml"
! grep -q 'ELITEA_AUDIT_EXPORT_SINKS_FILE' "$TMP/cm-empty.yaml" || fail "an empty sinks list renders ELITEA_AUDIT_EXPORT_SINKS_FILE"
! grep -q 'audit-export-sinks' "$TMP/dep-empty.yaml" || fail "an empty sinks list renders the sinks volume or its checksum"
if render templates/main/audit-export-sinks.yaml >/dev/null 2>&1; then
  fail "an empty sinks list renders the sinks ConfigMap"
fi

with_sinks=(--set main.auditExport.secretName=audit-export --set-string "main.env.ELITEA_AUDIT_EXPORT_WEBHOOK_KEYS_FILE=" --set-json "main.auditExport.sinks=$TWO_SINKS")
render templates/main/audit-export-sinks.yaml "${with_sinks[@]}" > "$TMP/sinks.yaml"
render templates/main/configmap.yaml "${with_sinks[@]}" > "$TMP/cm.yaml"
render templates/main/deployment.yaml "${with_sinks[@]}" > "$TMP/dep.yaml"
python3 - "$TMP/sinks.yaml" "$TMP/cm.yaml" "$TMP/dep.yaml" "$SECRET" <<'PY'
import json, sys, yaml
sinks = yaml.safe_load(open(sys.argv[1]))
cm = yaml.safe_load(open(sys.argv[2]))
dep = yaml.safe_load(open(sys.argv[3]))
def die(msg): sys.exit("render-audit-export-sinks: " + msg)
doc = json.loads(sinks["data"]["sinks.json"])
if [s["name"] for s in doc["sinks"]] != ["siem_eu", "otel"]:
    die(f"sinks file lists {doc['sinks']}")
if doc["secretsDir"] != "/etc/elitea/audit-export":
    die(f"secretsDir is {doc['secretsDir']!r}, want main.auditExport.mountPath")
if cm["data"].get("ELITEA_AUDIT_EXPORT_SINKS_FILE") != "/etc/elitea/audit-export-sinks/sinks.json":
    die("Main's ConfigMap does not name the sinks file")
spec = dep["spec"]["template"]["spec"]
vols = {v["name"]: v for v in spec["volumes"]}
if vols.get("audit-export-sinks", {}).get("configMap", {}).get("name") != sinks["metadata"]["name"]:
    die("the sinks ConfigMap is not a volume of the pod")
main = [c for c in spec["containers"] if c["name"] == "elitea-main" or c["name"].endswith("main")][0]
mounts = {m["name"]: m for m in main["volumeMounts"]}
if mounts.get("audit-export-sinks", {}).get("mountPath") != "/etc/elitea/audit-export-sinks":
    die("the sinks volume is not mounted into elitea-main")
if "checksum/audit-export-sinks" not in (dep["spec"]["template"]["metadata"].get("annotations") or {}):
    die("no checksum annotation rolls the pods on a changed list")
PY
for f in sinks cm; do
  ! grep -q "$SECRET" "$TMP/$f.yaml" || fail "a secret value reached $f"
done
echo "render-audit-export-sinks: the operator sinks render to the file, the variable and the volume"

# The ocsf format (ADR-0058 E4.6) passes to the sinks file as written:
# elitea-main checks it (webhook only, json_array or ndjson framing).
OCSF_SINK='[{"name":"secops","type":"webhook","format":"ocsf","framing":"ndjson","url":"https://secops.example.invalid/in","keysFile":"secops-keys.json"}]'
render templates/main/audit-export-sinks.yaml --set main.auditExport.secretName=audit-export --set-json "main.auditExport.sinks=$OCSF_SINK" > "$TMP/ocsf.yaml"
python3 - "$TMP/ocsf.yaml" <<'PY'
import json, sys, yaml
doc = json.loads(yaml.safe_load(open(sys.argv[1]))["data"]["sinks.json"])
s = doc["sinks"][0]
if (s.get("format"), s.get("framing")) != ("ocsf", "ndjson"):
    sys.exit(f"render-audit-export-sinks: the ocsf sink renders as {s}")
PY
echo "render-audit-export-sinks: an ocsf sink renders its format and framing"

refuse() {
  local why="$1" sinks="$2" secret="${3-audit-export}"
  if out="$(render templates/main/configmap.yaml --set "main.auditExport.secretName=$secret" --set-json "main.auditExport.sinks=$sinks" 2>&1)"; then
    fail "the render accepted $why"
  fi
  ! grep -q "$SECRET" <<<"$out" || fail "the refusal of $why echoes a secret value"
}
refuse "a secret value under an unknown key" '[{"name":"siem","type":"webhook","url":"https://x.invalid","secret":"'"$SECRET"'"}]'
refuse "a reserved name" '[{"name":"webhook","type":"webhook","url":"https://x.invalid","keysFile":"k.json"}]'
refuse "a duplicate name" '[{"name":"siem","type":"otlp","endpoint":"https://x.invalid"},{"name":"siem","type":"otlp","endpoint":"https://y.invalid"}]'
refuse "an invalid name" '[{"name":"Siem-EU","type":"otlp","endpoint":"https://x.invalid"}]'
refuse "a key file with a directory" '[{"name":"siem","type":"webhook","url":"https://x.invalid","keysFile":"../k.json"}]'
refuse "a secret file without secretName" '[{"name":"siem","type":"webhook","url":"https://x.invalid","keysFile":"k.json"}]' ""
refuse "a splunk_hec sink without ack" '[{"name":"splunk","type":"webhook","format":"splunk_hec","url":"https://splunk.x.invalid:8088/services/collector/event","hecTokenFile":"hec.token"}]'
refuse "a splunk_hec sink with another ack" '[{"name":"splunk","type":"webhook","format":"splunk_hec","url":"https://splunk.x.invalid:8088/services/collector/event","hecTokenFile":"hec.token","options":{"ack":"on"}}]'
refuse "a HEC token file with a directory" '[{"name":"splunk","type":"webhook","format":"splunk_hec","url":"https://splunk.x.invalid:8088/services/collector/event","hecTokenFile":"../hec.token","options":{"ack":"off"}}]'
HEC_SINK='[{"name":"splunk","type":"webhook","format":"splunk_hec","url":"https://splunk.x.invalid:8088/services/collector/event","hecTokenFile":"hec.token","options":{"ack":"required","ack_timeout":"5m"}}]'
render templates/main/audit-export-sinks.yaml --set main.auditExport.secretName=audit-export --set-json "main.auditExport.sinks=$HEC_SINK" > "$TMP/hec.yaml" \
  || fail "a splunk_hec sink with ack and a token file does not render"
python3 - "$TMP/hec.yaml" <<'PY' || fail "the HEC token file name or options.ack is not in the sinks file"
import json, sys, yaml
entry = json.loads(yaml.safe_load(open(sys.argv[1]))["data"]["sinks.json"])["sinks"][0]
sys.exit(0 if entry.get("hecTokenFile") == "hec.token" and entry["options"]["ack"] == "required" else 1)
PY
refuse "an OAuth2 client secret file with a directory" '[{"name":"siem","type":"webhook","url":"https://x.invalid","authMode":"oauth2_client_credentials","clientSecretFile":"../oauth.secret","options":{"tokenUrl":"https://login.x.invalid/token","clientId":"c","clientAuth":"client_secret"}}]'
refuse "a client key file without secretName" '[{"name":"logs","type":"syslog","url":"syslog+tls://syslog.x.invalid:6514","clientKeyFile":"client.pem"}]' ""
OAUTH_SINKS='[{"name":"siem","type":"webhook","url":"https://x.invalid","authMode":"oauth2_client_credentials","clientSecretFile":"oauth.secret","options":{"tokenUrl":"https://login.x.invalid/token","clientId":"c","clientAuth":"client_secret"}},{"name":"logs","type":"syslog","url":"syslog+tls://syslog.x.invalid:6514","format":"cef","clientKeyFile":"client.pem"}]'
render templates/main/audit-export-sinks.yaml --set main.auditExport.secretName=audit-export --set-json "main.auditExport.sinks=$OAUTH_SINKS" > "$TMP/oauth.yaml" \
  || fail "an OAuth2 webhook sink and a syslog sink with secret files do not render"
python3 - "$TMP/oauth.yaml" <<'PY' || fail "the OAuth2 client secret file or the syslog client key file is not in the sinks file"
import json, sys, yaml
siem, logs = json.loads(yaml.safe_load(open(sys.argv[1]))["data"]["sinks.json"])["sinks"]
sys.exit(0 if siem.get("clientSecretFile") == "oauth.secret" and logs.get("clientKeyFile") == "client.pem" and logs.get("type") == "syslog" else 1)
PY
echo "render-audit-export-sinks: bad sink entries fail the render"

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
