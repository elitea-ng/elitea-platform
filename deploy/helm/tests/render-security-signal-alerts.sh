#!/usr/bin/env bash
# render-security-signal-alerts.sh — the security signal alerts render where
# they can fire, and FIRE (ADR-0058 decision 9, story E0.11b, #2637).
#
# Renders templates/main/security-signals-monitoring.yaml and checks:
#   - with the Prometheus Operator API and the default listener, one
#     PrometheusRule holding exactly EliteaSecuritySignalHighSeverity,
#     EliteaSecuritySignalsDropped, EliteaSecuritySignalIngestLag,
#     EliteaSecuritySignalsReconciled and (E0.17, #2643)
#     EliteaAuthFailureBurst and EliteaEgressRefusalSpike, and (E3.12,
#     #2386) EliteaSecurityChainBroken, each with its expression, the
#     Alertmanager severity (warning; critical for EliteaSecurityChainBroken)
#     and a runbook_url into the runbook page,
#     and no PodMonitor (the safety or the audit export PodMonitor scrapes
#     the port; a second one would double every sum());
#   - with an audit exporter configured, the rule still renders;
#   - with the listener off, with nothing scraping it, without the Operator
#     API, or with main.securitySignalAlerts.enabled=false: nothing (an alert
#     over a metric nothing scrapes could never fire);
#   - no rule groups or filters by a project, agent or person label;
#   - two renders give identical bytes;
#   - the thresholds and the runbook URL follow their values;
#   - this script is run by .github/workflows/helm-lint.yml.
# Then, with promtool, `promtool test rules` on
# fixtures/security-signal-alerts.test.yaml proves:
#   - a high severity signal of low confidence does not fire
#     EliteaSecuritySignalHighSeverity, one of medium confidence does, a
#     critical one of high confidence does, an info one does not, and a
#     series that appears late is still caught;
#   - EliteaSecuritySignalsDropped fires on the first dropped signal, not on
#     a value removed from a stored signal (field_*), and on shutdown drops
#     (closed, shutdown_deadline) only above dropped.shutdownAbove, and
#     never on a switched-off category (rejected_category_disabled) or
#     store (rejected_store_disabled);
#   - a baseline-only install's high-confidence content.secret fires
#     EliteaSecuritySignalHighSeverity (E1.12, #2353);
#   - a series that only went stale (a scrape gap longer than the window)
#     does not fire on its old total;
#   - EliteaSecuritySignalIngestLag fires above its threshold only;
#   - EliteaSecuritySignalsReconciled fires on a sustained reconciled rate,
#     not on a single event and not on the burst after an upgrade;
#   - EliteaAuthFailureBurst fires on the first derived.authn_burst signal
#     and on a late series, resolves after the window, does not fire on a
#     scrape gap over an old total, and not on raw access.authn_failed
#     signals (the rule decides what a burst is, not the alert);
#   - EliteaEgressRefusalSpike fires above its threshold and not at or below
#     it, summed over the three egress types;
#   - EliteaSecurityChainBroken fires on a platform.chain_broken signal and
#     on a late series, keeps firing across verifier passes, and does not
#     fire without the signal or on another critical type.
# Mutations of the rendered rule (the burst alert's late-series arm or
# its type, the egress threshold, the chain alert's type or window) must
# make the fixture FAIL: a fixture that
# passes whatever the rule says proves nothing.
#
# PROMTOOL names the binary (default: promtool on PATH). CI sets
# SECURITY_SIGNAL_ALERTS_REQUIRE_PROMTOOL=1, so a missing promtool fails the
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
  "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n elitea -f "$FEATURES_OFF" \
    --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
    --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
    "$@" --show-only templates/main/security-signals-monitoring.yaml 2>/dev/null || true
}

kinds() { { grep -E '^kind: ' || true; } | sort | tr '\n' ' '; }

fail() { echo "render-security-signal-alerts: $*" >&2; exit 1; }

grep -q 'render-security-signal-alerts.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run this script"
grep -q 'SECURITY_SIGNAL_ALERTS_REQUIRE_PROMTOOL: "1"' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not set SECURITY_SIGNAL_ALERTS_REQUIRE_PROMTOOL=1"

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

got="$(render --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' --set main.securitySignalAlerts.enabled=false | kinds)"
[ -z "$got" ] || fail "with the alerts off: want nothing, got '$got'"

# A threshold that is no threshold is refused at render time, naming the key.
for bad in 0 -5 2.5 ten; do
  out="$("$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n elitea -f "$FEATURES_OFF" \
    --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
    --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
    --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' --set "main.securitySignalAlerts.egressRefusalSpike.above=$bad" \
    --show-only templates/main/security-signals-monitoring.yaml 2>&1 || true)"
  case "$out" in
    *egressRefusalSpike*) ;;
    *) fail "egressRefusalSpike.above=$bad was not refused: $out" ;;
  esac
done

# The egress category the spike alert reads is a category of the signal
# registry (elitea-main's taxonomy); derived.authn_burst is not registered
# until E2.8 (#2367), and the alert then matches no series (checked by the
# fixture: no error, no alert).
grep -q '"egress\.host_refused"' "$REPO/services/elitea-main/internal/securitysignal/taxonomy_v1.go" \
  || fail "the registry has no egress.host_refused type: EliteaEgressRefusalSpike reads category=\"egress\""

render --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' > "$TMP/render.yaml"
render --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' > "$TMP/render-again.yaml"
[ -s "$TMP/render.yaml" ] || fail "the default render is empty"
cmp -s "$TMP/render.yaml" "$TMP/render-again.yaml" || fail "two renders of the rule differ"

if grep -nE 'project|application_id|agent_id|user_id' "$TMP/render.yaml" | grep -E 'by \(|\{.*(project|application|agent|user)' >/dev/null; then
  fail "a rule groups or filters by a project, agent or person label"
fi

render --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' --set main.securitySignalAlerts.labels.release=prom \
  --set-string main.securitySignalAlerts.highSeverity.window=7m --set main.securitySignalAlerts.ingestLag.seconds=900 \
  --set main.securitySignalAlerts.dropped.shutdownAbove=3 \
  --set-string main.securitySignalAlerts.reconciled.window=1h --set main.securitySignalAlerts.reconciled.above=5 \
  --set-string main.securitySignalAlerts.reconciled.for=3h \
  --set-string main.securitySignalAlerts.authFailureBurst.window=15m \
  --set-string main.securitySignalAlerts.egressRefusalSpike.window=30m --set main.securitySignalAlerts.egressRefusalSpike.above=200 \
  --set-string main.securitySignalAlerts.chainBroken.window=45m \
  --set-string global.publicUrl=https://elitea.example.invalid > "$TMP/custom.yaml"

python3 - "$TMP/render.yaml" "$TMP/rules.yaml" "$TMP/custom.yaml" <<'PY'
import sys, yaml

def rule_of(path):
    docs = [d for d in yaml.safe_load_all(open(path)) if d]
    rules = [d for d in docs if d.get("kind") == "PrometheusRule"]
    if len(rules) != 1:
        sys.exit(f"render-security-signal-alerts: {path}: want one PrometheusRule, got {len(rules)}")
    return rules[0]

def alerts_of(rule):
    return {r["alert"]: r for g in rule["spec"]["groups"] for r in g["rules"] if "alert" in r}

def flat(expr):
    return " ".join(expr.split())

RUNBOOK = "https://elitea-ng.github.io/elitea-platform/deployment/security-signals-runbook/"
SIGNAL = 'elitea_security_signals_total{severity=~"high|critical",confidence=~"medium|high"}'
DROPPED = 'elitea_security_signals_dropped_total{reason!~"field_.*|closed|shutdown_deadline|rejected_category_disabled|rejected_store_disabled"}'
SHUTDOWN = 'elitea_security_signals_dropped_total{reason=~"closed|shutdown_deadline"}'
want = {
    "EliteaSecuritySignalHighSeverity": (
        f'(sum by (type) (increase({SIGNAL}[5m])) > 0) or '
        f'(sum by (type) ({SIGNAL} unless last_over_time(elitea_security_signals_total[1h] offset 5m)) > 0)', None),
    "EliteaSecuritySignalsDropped": (
        f'(sum by (reason) (increase({DROPPED}[10m])) > 0) or '
        f'(sum by (reason) ({DROPPED} unless last_over_time(elitea_security_signals_dropped_total[1h] offset 10m)) > 0) or '
        f'(sum by (reason) (increase({SHUTDOWN}[10m])) > 10)', None),
    "EliteaSecuritySignalIngestLag": (
        "max by (source) (elitea_security_signal_ingest_lag_seconds) > 300", "5m"),
    "EliteaSecuritySignalsReconciled": (
        "sum (increase(elitea_security_signals_reconciled_total[30m])) > 0", "2h"),
    "EliteaAuthFailureBurst": (
        '(sum (increase(elitea_security_signals_total{type="derived.authn_burst"}[10m])) > 0) or '
        '(sum (elitea_security_signals_total{type="derived.authn_burst"} unless last_over_time(elitea_security_signals_total[1h] offset 10m)) > 0)', None),
    "EliteaEgressRefusalSpike": (
        'sum (increase(elitea_security_signals_total{category="egress"}[10m])) > 50', None),
    "EliteaSecurityChainBroken": (
        '(sum (increase(elitea_security_signals_total{type="platform.chain_broken"}[30m])) > 0) or '
        '(sum (elitea_security_signals_total{type="platform.chain_broken"} unless last_over_time(elitea_security_signals_total[1h] offset 30m)) > 0)', None),
}
# The Alertmanager severity of each alert: warning, except the chain break.
severity = {name: "warning" for name in want}
severity["EliteaSecurityChainBroken"] = "critical"

rule = rule_of(sys.argv[1])
alerts = alerts_of(rule)
if set(alerts) != set(want):
    sys.exit(f"render-security-signal-alerts: want the rules {sorted(want)}, got {sorted(alerts)}")
for name, (expr, hold) in want.items():
    a = alerts[name]
    if flat(a["expr"]) != expr:
        sys.exit(f"render-security-signal-alerts: {name}: expression\n  {flat(a['expr'])}\nwant\n  {expr}")
    if a.get("for") != hold:
        sys.exit(f"render-security-signal-alerts: {name}: for is {a.get('for')!r}, want {hold!r}")
    if a["labels"] != {"severity": severity[name]}:
        sys.exit(f"render-security-signal-alerts: {name}: labels {a['labels']}, want only severity: {severity[name]}")
    anchor = "#" + name.lower()
    if a["annotations"].get("runbook_url") != RUNBOOK + anchor:
        sys.exit(f"render-security-signal-alerts: {name}: runbook_url {a['annotations'].get('runbook_url')!r}, want {RUNBOOK + anchor!r}")
# Confidence is the point of the first alert: low confidence never counts.
if 'confidence=~"medium|high"' not in alerts["EliteaSecuritySignalHighSeverity"]["expr"] or "low" in alerts["EliteaSecuritySignalHighSeverity"]["expr"]:
    sys.exit("render-security-signal-alerts: EliteaSecuritySignalHighSeverity does not filter on medium and high confidence")

custom = rule_of(sys.argv[3])
if custom["metadata"]["labels"].get("release") != "prom":
    sys.exit("render-security-signal-alerts: main.securitySignalAlerts.labels is not on the PrometheusRule")
c = alerts_of(custom)
checks = [
    ("EliteaSecuritySignalHighSeverity", "[7m]" in c["EliteaSecuritySignalHighSeverity"]["expr"] and "offset 7m" in c["EliteaSecuritySignalHighSeverity"]["expr"]),
    ("EliteaSecuritySignalsDropped", flat(c["EliteaSecuritySignalsDropped"]["expr"]).endswith("> 3)")),
    ("EliteaSecuritySignalIngestLag", flat(c["EliteaSecuritySignalIngestLag"]["expr"]).endswith("> 900")),
    ("EliteaSecuritySignalsReconciled", flat(c["EliteaSecuritySignalsReconciled"]["expr"]) == "sum (increase(elitea_security_signals_reconciled_total[1h])) > 5"
        and c["EliteaSecuritySignalsReconciled"]["for"] == "3h"),
    ("EliteaAuthFailureBurst", "[15m]" in c["EliteaAuthFailureBurst"]["expr"] and "offset 15m" in c["EliteaAuthFailureBurst"]["expr"]),
    ("EliteaEgressRefusalSpike", flat(c["EliteaEgressRefusalSpike"]["expr"]) == 'sum (increase(elitea_security_signals_total{category="egress"}[30m])) > 200'),
    ("EliteaSecurityChainBroken", "[45m]" in c["EliteaSecurityChainBroken"]["expr"] and "offset 45m" in c["EliteaSecurityChainBroken"]["expr"]),
    ("runbook_url", c["EliteaSecuritySignalsDropped"]["annotations"]["runbook_url"]
        == "https://elitea.example.invalid/docs/deployment/security-signals-runbook/#eliteasecuritysignalsdropped"),
]
for name, ok in checks:
    if not ok:
        sys.exit(f"render-security-signal-alerts: {name} does not follow its value")
yaml.safe_dump({"groups": rule["spec"]["groups"]}, open(sys.argv[2], "w"))
PY
echo "render-security-signal-alerts: the chart renders the seven rules"

if ! command -v "$PROMTOOL" >/dev/null 2>&1; then
  if [ "${SECURITY_SIGNAL_ALERTS_REQUIRE_PROMTOOL:-0}" = "1" ]; then
    fail "SECURITY_SIGNAL_ALERTS_REQUIRE_PROMTOOL=1 and $PROMTOOL is not available"
  fi
  echo "render-security-signal-alerts: render checks passed; promtool tests skipped (set PROMTOOL to a promtool binary)" >&2
  exit 0
fi

cp "$DIR/helm/tests/fixtures/security-signal-alerts.test.yaml" "$TMP/security-signal-alerts.test.yaml"
"$PROMTOOL" check rules "$TMP/rules.yaml"
"$PROMTOOL" test rules "$TMP/security-signal-alerts.test.yaml"

# Mutations: each changed rule must fail the fixture.
mutate() {
  local name="$1" from="$2" to="$3"
  python3 - "$TMP/rules.yaml" "$from" "$to" > "$TMP/mutant.yaml" <<'PY'
import sys, yaml
doc = yaml.safe_load(open(sys.argv[1]))
hit = False
for g in doc["groups"]:
    for r in g["rules"]:
        if sys.argv[2] in r["expr"]:
            r["expr"], hit = r["expr"].replace(sys.argv[2], sys.argv[3]), True
if not hit:
    sys.exit(f"mutation target not in the rule: {sys.argv[2]}")
print(yaml.safe_dump(doc), end="")
PY
  mkdir -p "$TMP/m"
  cp "$TMP/mutant.yaml" "$TMP/m/rules.yaml"
  cp "$TMP/security-signal-alerts.test.yaml" "$TMP/m/"
  if "$PROMTOOL" test rules "$TMP/m/security-signal-alerts.test.yaml" >/dev/null 2>&1; then
    fail "the fixture passes the mutated rule ($name)"
  fi
}
mutate "burst without its late-series arm" \
  'unless last_over_time(elitea_security_signals_total[1h] offset 10m)' 'unless elitea_security_signals_total offset 10m'
mutate "burst on raw authn_failed" 'type="derived.authn_burst"' 'type=~"derived.authn_burst|access.authn_failed"'
mutate "egress threshold lowered" '[10m])) > 50' '[10m])) > 40'
mutate "egress threshold raised" '[10m])) > 50' '[10m])) > 60'
mutate "chain alert on another type" 'type="platform.chain_broken"' 'type="platform.chain_broken_other"'
mutate "chain alert window shorter than a pass" 'platform.chain_broken"}[30m]' 'platform.chain_broken"}[5m]'
mutate "chain alert without its late-series arm" \
  'unless last_over_time(elitea_security_signals_total[1h] offset 30m)' 'unless elitea_security_signals_total offset 30m'
echo "render-security-signal-alerts: passed"
