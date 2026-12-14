#!/usr/bin/env bash
# render-break-glass-alerts.sh — the break-glass alerts render where they can
# fire, and FIRE (ADR-0059 decision 5, "Loud"; story R2.10b, #2605).
#
# Renders templates/main/break-glass-monitoring.yaml and checks:
#   - with the Prometheus Operator API and the default listener, one
#     PrometheusRule holding the rules EliteaBreakGlassActive,
#     EliteaBreakGlassReviewOverdue and EliteaBreakGlassMetricsUnreadable, and no PodMonitor (the safety or the
#     audit export PodMonitor scrapes the port; a second one would double
#     every sum());
#   - with an audit exporter configured, the rule still renders;
#   - with the listener off, with nothing scraping it, without the Operator
#     API, or with main.breakGlass.alerts.enabled=false: nothing (an alert
#     over a metric nothing scrapes could never fire);
#   - both rules take max() of the gauge, never sum(): every replica reports
#     the database's value.
# Then, with promtool, `promtool test rules` on
# fixtures/break-glass-alerts.test.yaml proves, with two replicas reporting:
#   - EliteaBreakGlassActive fires for a gauge of 1, once, and not for 0;
#   - EliteaBreakGlassReviewOverdue fires for an overdue gauge of 1.
#   - EliteaBreakGlassMetricsUnreadable fires when one replica's read fails
#     for 10 minutes, and not for a single failed scrape.
#
# PROMTOOL names the binary (default: promtool on PATH). CI sets
# BREAK_GLASS_ALERTS_REQUIRE_PROMTOOL=1, so a missing promtool fails the job
# instead of reading as a pass.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
DIR="$(cd "$(dirname "$0")/../.." && pwd)"
HELM_BIN="${HELM:-helm}"
PROMTOOL="${PROMTOOL:-promtool}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

render() {
  "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n elitea -f "$FEATURES_OFF" \
    --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
    --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
    "$@" --show-only templates/main/break-glass-monitoring.yaml 2>/dev/null || true
}

kinds() { { grep -E '^kind: ' || true; } | sort | tr '\n' ' '; }

fail() { echo "render-break-glass-alerts: $*" >&2; exit 1; }

got="$(render --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' | kinds)"
[ "$got" = "kind: PrometheusRule " ] || fail "default render: want one PrometheusRule and no PodMonitor, got '$got'"

got="$(render --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' \
  --set-string main.env.ELITEA_AUDIT_EXPORT_WEBHOOK_URL=https://siem.example.invalid/events | kinds)"
[ "$got" = "kind: PrometheusRule " ] || fail "with the audit exporter: want the rule, got '$got'"

got="$(render --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' --set-string main.env.ELITEA_AUDIT_EXPORT_METRICS_ADDR= | kinds)"
[ -z "$got" ] || fail "with the listener off: want nothing, got '$got'"

got="$(render --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' --set main.safetyAlerts.podMonitor.enabled=false | kinds)"
[ -z "$got" ] || fail "with nothing scraping the listener: want nothing, got '$got'"

got="$(render | kinds)"
[ -z "$got" ] || fail "without the Operator API: want nothing, got '$got'"

got="$(render --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' --set main.breakGlass.alerts.enabled=false | kinds)"
[ -z "$got" ] || fail "with the alerts off: want nothing, got '$got'"

render --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' --set main.breakGlass.alerts.labels.release=prom > "$TMP/render.yaml"
python3 - "$TMP/render.yaml" "$TMP/rules.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
rules = [d for d in docs if d.get("kind") == "PrometheusRule"]
if len(rules) != 1:
    sys.exit(f"render-break-glass-alerts: want one PrometheusRule, got {len(rules)}")
rule = rules[0]
if rule["metadata"]["labels"].get("release") != "prom":
    sys.exit("render-break-glass-alerts: main.breakGlass.alerts.labels is not on the PrometheusRule")
alerts = {r["alert"]: r for g in rule["spec"]["groups"] for r in g["rules"] if "alert" in r}
want = {"EliteaBreakGlassActive": ("elitea_admin_elevations_active", "critical"),
        "EliteaBreakGlassReviewOverdue": ("elitea_admin_elevation_reviews_overdue", "warning")}
blind = "EliteaBreakGlassMetricsUnreadable"
if set(alerts) != set(want) | {blind}:
    sys.exit(f"render-break-glass-alerts: want the rules {sorted(set(want) | {blind})}, got {sorted(alerts)}")
# The gauge rules go quiet on a failed read (no sample); this one must not.
if " ".join(alerts[blind]["expr"].split()) != "min(elitea_admin_elevations_read_ok) == 0":
    sys.exit(f"render-break-glass-alerts: {blind} does not take min() of the read-ok gauge: {alerts[blind]['expr']}")
for name, (series, severity) in want.items():
    expr = " ".join(alerts[name]["expr"].split())
    if not expr.startswith(f"max({series})"):
        sys.exit(f"render-break-glass-alerts: {name} does not take max() of {series}: {expr}")
    if "sum" in expr or " by " in expr:
        sys.exit(f"render-break-glass-alerts: {name} sums or groups the gauge: {expr}")
    if alerts[name]["labels"].get("severity") != severity:
        sys.exit(f"render-break-glass-alerts: {name} is not {severity}")
yaml.safe_dump({"groups": rule["spec"]["groups"]}, open(sys.argv[2], "w"))
PY
echo "render-break-glass-alerts: the chart renders the three rules"

if ! command -v "$PROMTOOL" >/dev/null 2>&1; then
  if [ "${BREAK_GLASS_ALERTS_REQUIRE_PROMTOOL:-0}" = "1" ]; then
    fail "BREAK_GLASS_ALERTS_REQUIRE_PROMTOOL=1 and $PROMTOOL is not available"
  fi
  echo "render-break-glass-alerts: render checks passed; promtool tests skipped (set PROMTOOL to a promtool binary)" >&2
  exit 0
fi

cp "$DIR/helm/tests/fixtures/break-glass-alerts.test.yaml" "$TMP/break-glass-alerts.test.yaml"
"$PROMTOOL" check rules "$TMP/rules.yaml"
"$PROMTOOL" test rules "$TMP/break-glass-alerts.test.yaml"
echo "render-break-glass-alerts: passed"
