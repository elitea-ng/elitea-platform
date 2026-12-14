#!/usr/bin/env bash
# render-gateway-alerts.sh — the LLM gateway's security alerts render where
# they can fire, and FIRE (ADR-0058 decision 9 and section 4, story E1.10b,
# #2650).
#
# Renders templates/llmGateway/prometheusrule.yaml and checks:
#   - with the Prometheus Operator API and the gateway scraped (its
#     PodMonitor, the prometheus.io annotations or scrapedExternally), one
#     PrometheusRule holding exactly EliteaGuardrailBlockSpike,
#     EliteaGuardrailFailOpen, EliteaGuardrailVerdictsDropped,
#     EliteaGatewaySecuritySignalsDropped and
#     EliteaSecuritySignalStreamNearlyFull, each with its expression, the
#     Alertmanager severity warning and a runbook_url into the runbook page;
#   - without the Operator API, with nothing scraping the gateway, with the
#     gateway off, or with llmGateway.metrics.prometheusRule.enabled=false:
#     nothing (an alert over a metric nothing scrapes could never fire);
#   - the stream alert renders only where the NATS exporter is scraped (the
#     bundled exporter with a PodMonitor, or
#     streamNearlyFull.exporterScrapedExternally): by default (the chart's
#     exporter PodMonitor follows monitoring.enabled, ADR-0058 E8.14), not
#     with that PodMonitor off, not with the exporter off, and the rest of
#     the rule renders either way;
#   - a user label with a chart label's key renders once;
#   - each stream arm's divisor equals the byte limit the NATS bootstrap Job
#     creates that stream with (NATS_SIGNALS_MAX_BYTES,
#     NATS_SIGNALS_VOLUME_MAX_BYTES), also when the two limits are changed
#     apart; a stream without a limit (maxBytes 0 or -1) has no arm;
#   - the label values the rules use are the gateway's vocabularies
#     (guardrail_blocked in internal/metrics, error_open in
#     libs/go/guardrailoutcome) and every metric name is one the gateway
#     serves;
#   - no rule groups or filters by a project, agent or person label;
#   - two renders give identical bytes;
#   - thresholds follow their values, and a meaningless one is refused;
#   - this script is run by .github/workflows/helm-lint.yml.
# Then, with promtool, `promtool test rules` on
# fixtures/gateway-alerts.test.yaml proves each expression against recorded
# series (see the fixture), fixtures/gateway-alerts-floor-only.test.yaml the
# block spike with baselineMultiple 0, and mutations of the rendered rule
# make the fixture FAIL.
#
# PROMTOOL names the binary (default: promtool on PATH). CI sets
# GATEWAY_ALERTS_REQUIRE_PROMTOOL=1, so a missing promtool fails the job
# instead of reading as a pass.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
DIR="$(cd "$(dirname "$0")/../.." && pwd)"
REPO="$(cd "$DIR/.." && pwd)"
HELM_BIN="${HELM:-helm}"
PROMTOOL="${PROMTOOL:-promtool}"
TEMPLATE=templates/llmGateway/prometheusrule.yaml
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

chart() {
  "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n elitea -f "$FEATURES_OFF" \
    --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
    --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
    "$@"
}

render() { chart "$@" --show-only "$TEMPLATE" 2>/dev/null || true; }

kinds() { { grep -E '^kind: ' || true; } | sort | tr '\n' ' '; }

alerts() { { grep -E '^\s*- alert: ' || true; } | sed 's/.*- alert: //' | sort | tr '\n' ' '; }

fail() { echo "render-gateway-alerts: $*" >&2; exit 1; }

OP=(--api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]')
# The bundled NATS exporter SCRAPED by the upstream chart's PodMonitor (the
# chart's own, templates/nats/podmonitor.yaml, then stays out).
SCRAPED=(--set nats.promExporter.podMonitor.enabled=true)
# The bundled NATS exporter NOT scraped: the chart's own PodMonitor off.
UNSCRAPED=(--set nats.metrics.podMonitor.enabled=false)
ALL="EliteaGatewaySecuritySignalsDropped EliteaGuardrailBlockSpike EliteaGuardrailFailOpen EliteaGuardrailVerdictsDropped EliteaSecuritySignalStreamNearlyFull "
NOSTREAM="EliteaGatewaySecuritySignalsDropped EliteaGuardrailBlockSpike EliteaGuardrailFailOpen EliteaGuardrailVerdictsDropped "

grep -q 'render-gateway-alerts.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run this script"
grep -q 'GATEWAY_ALERTS_REQUIRE_PROMTOOL: "1"' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not set GATEWAY_ALERTS_REQUIRE_PROMTOOL=1"

# The vocabularies the label values come from, and the series the gateway serves.
GW="$REPO/services/elitea-llm-gateway"
grep -qE 'ErrorOpen[[:space:]]*=[[:space:]]*"error_open"' "$REPO/libs/go/guardrailoutcome/guardrailoutcome.go" \
  || fail "guardrailoutcome.ErrorOpen is not \"error_open\": EliteaGuardrailFailOpen filters on it"
grep -q '"guardrail_blocked"' "$GW/internal/metrics/gateway.go" \
  || fail "guardrail_blocked is not a refusal reason of internal/metrics: EliteaGuardrailBlockSpike filters on it"
for m in gateway_refusals_total gateway_guardrail_outcomes_total gateway_security_signal_publish_failed_total; do
  grep -q "Name: \"$m\"" "$GW/internal/metrics/gateway.go" || fail "the gateway serves no $m"
done
grep -qE 'MetricGuardrailVerdictWriteFailures[[:space:]]*=[[:space:]]*"gateway_guardrail_verdict_write_failures_total"' "$GW/internal/requestlog/verdicts.go" \
  || fail "the gateway serves no gateway_guardrail_verdict_write_failures_total"
grep -qE 'MetricRequestLogDropped[[:space:]]*=[[:space:]]*"gateway_request_log_dropped_total"' "$GW/internal/requestlog/requestlog.go" \
  || fail "the gateway serves no gateway_request_log_dropped_total"
grep -qE 'MetricDropped[[:space:]]*=[[:space:]]*"gateway_security_signal_dropped_total"' "$GW/internal/signalpub/publisher.go" \
  || fail "the gateway serves no gateway_security_signal_dropped_total"
grep -qE 'SecuritySignalStream[[:space:]]*=[[:space:]]*"GATEWAY_SECURITY_SIGNALS"' "$REPO/libs/go/natsconn/natsconn.go" \
  && grep -qE 'SecuritySignalVolumeStream[[:space:]]*=[[:space:]]*"GATEWAY_SECURITY_SIGNALS_VOLUME"' "$REPO/libs/go/natsconn/natsconn.go" \
  || fail "the signal stream names in libs/go/natsconn changed"

got="$(render "${OP[@]}" | kinds)"
[ "$got" = "kind: PrometheusRule " ] || fail "default render: want one PrometheusRule, got '$got'"
got="$(render "${OP[@]}" | alerts)"
[ "$got" = "$ALL" ] || fail "default render (the exporter scraped by the chart's PodMonitor): want the alerts '$ALL', got '$got'"
got="$(render "${OP[@]}" "${UNSCRAPED[@]}" | alerts)"
[ "$got" = "$NOSTREAM" ] || fail "the exporter not scraped: want the alerts '$NOSTREAM', got '$got'"
got="$(render "${OP[@]}" "${SCRAPED[@]}" | alerts)"
[ "$got" = "$ALL" ] || fail "with the bundled exporter scraped: want the alerts '$ALL', got '$got'"

got="$(render | kinds)"
[ -z "$got" ] || fail "without the Operator API: want nothing, got '$got'"
got="$(render "${OP[@]}" --set llmGateway.metrics.podMonitor.enabled=false | kinds)"
[ -z "$got" ] || fail "with nothing scraping the gateway: want nothing, got '$got'"
got="$(render "${OP[@]}" --set llmGateway.metrics.prometheusRule.enabled=false | kinds)"
[ -z "$got" ] || fail "with the rule off: want nothing, got '$got'"
got="$(render "${OP[@]}" --set llmGateway.enabled=false | kinds)"
[ -z "$got" ] || fail "with the gateway off: want nothing, got '$got'"
got="$(render "${OP[@]}" --set llmGateway.metrics.podMonitor.enabled=false --set llmGateway.metrics.scrapeAnnotations=true | kinds)"
[ "$got" = "kind: PrometheusRule " ] || fail "with scrape annotations: want the rule, got '$got'"
got="$(render "${OP[@]}" --set llmGateway.metrics.podMonitor.enabled=false --set llmGateway.metrics.scrapedExternally=true | kinds)"
[ "$got" = "kind: PrometheusRule " ] || fail "scraped externally: want the rule, got '$got'"

# The stream alert needs the NATS exporter.
got="$(render "${OP[@]}" "${SCRAPED[@]}" --set nats.promExporter.enabled=false --set nats.alerts.enabled=false | alerts)"
[ "$got" = "$NOSTREAM" ] || fail "with the exporter off: want '$NOSTREAM', got '$got'"
got="$(render "${OP[@]}" --set nats.promExporter.enabled=false --set nats.alerts.enabled=false \
  --set llmGateway.metrics.prometheusRule.streamNearlyFull.exporterScrapedExternally=true | alerts)"
[ "$got" = "$ALL" ] || fail "with an external exporter: want '$ALL', got '$got'"
got="$(render "${OP[@]}" "${SCRAPED[@]}" --set llmGateway.metrics.prometheusRule.streamNearlyFull.enabled=false | alerts)"
[ "$got" = "$NOSTREAM" ] || fail "with the stream alert off: want '$NOSTREAM', got '$got'"
got="$(render "${OP[@]}" "${SCRAPED[@]}" --set natsBootstrap.securitySignals.maxBytes=-1 --set natsBootstrap.securitySignalsVolume.maxBytes=0 | alerts)"
[ "$got" = "$NOSTREAM" ] || fail "with neither stream limited: want '$NOSTREAM', got '$got'"

# Meaningless thresholds are refused, naming the key: by the values schema
# (values.schema.json) or, for a value the schema cannot type, the template.
refused() {
  local key="$1"; shift
  local out
  out="$(chart "${OP[@]}" "$@" --show-only "$TEMPLATE" 2>&1 || true)"
  # The schema names the key as a path (/a/b), the template as a.b.
  out="${out//\//.}"
  case "$out" in
    *"$key"*) ;;
    *) fail "$* was not refused naming $key: $out" ;;
  esac
}
refused blockSpike.above --set llmGateway.metrics.prometheusRule.blockSpike.above=0
refused blockSpike.above --set-string llmGateway.metrics.prometheusRule.blockSpike.above=lots
refused blockSpike.baselineMultiple --set llmGateway.metrics.prometheusRule.blockSpike.baselineMultiple=-1
refused blockSpike.baselineMultiple --set-string llmGateway.metrics.prometheusRule.blockSpike.baselineMultiple=three
refused streamNearlyFull.fraction --set llmGateway.metrics.prometheusRule.streamNearlyFull.fraction=0
refused streamNearlyFull.fraction --set llmGateway.metrics.prometheusRule.streamNearlyFull.fraction=1
refused streamNearlyFull.fraction --set llmGateway.metrics.prometheusRule.streamNearlyFull.fraction=80

render "${OP[@]}" "${SCRAPED[@]}" > "$TMP/render.yaml"
render "${OP[@]}" "${SCRAPED[@]}" > "$TMP/render-again.yaml"
[ -s "$TMP/render.yaml" ] || fail "the default render is empty"
cmp -s "$TMP/render.yaml" "$TMP/render-again.yaml" || fail "two renders of the rule differ"

if grep -nE 'project|application_id|agent_id|user_id|person' "$TMP/render.yaml" | grep -E 'by \(|\{.*(project|application|agent|user|person)' >/dev/null; then
  fail "a rule groups or filters by a project, agent or person label"
fi
if grep -E 'by \(' "$TMP/render.yaml" | grep -vE 'by \((stage|type, stream|stream_name)\)' >/dev/null; then
  fail "a rule groups by a label outside stage, type, stream and stream_name"
fi

# The bootstrap Job's byte limits, default and changed apart.
chart --show-only templates/natsBootstrap/job.yaml > "$TMP/job.yaml"
chart --show-only templates/natsBootstrap/job.yaml \
  --set natsBootstrap.securitySignals.maxBytes=2147483648 --set natsBootstrap.securitySignalsVolume.maxBytes=104857600 > "$TMP/job-custom.yaml"
render "${OP[@]}" "${SCRAPED[@]}" --set natsBootstrap.securitySignals.maxBytes=2147483648 --set natsBootstrap.securitySignalsVolume.maxBytes=104857600 \
  > "$TMP/stream-custom.yaml"
render "${OP[@]}" "${SCRAPED[@]}" --set natsBootstrap.securitySignalsVolume.maxBytes=-1 > "$TMP/stream-content-only.yaml"

# Fractions from a values file (where they are numbers; --set makes them strings).
printf 'llmGateway:\n  metrics:\n    prometheusRule:\n      blockSpike: {baselineMultiple: 2.5}\n      streamNearlyFull: {fraction: 0.9}\n' > "$TMP/fractions.yaml"
chart "${OP[@]}" "${SCRAPED[@]}" --show-only "$TEMPLATE" -f "$TMP/fractions.yaml" --set llmGateway.metrics.prometheusRule.labels.release=prom \
  --set 'llmGateway.metrics.prometheusRule.labels.app\.kubernetes\.io/name=custom' \
  --set-string llmGateway.metrics.prometheusRule.blockSpike.window=30m --set llmGateway.metrics.prometheusRule.blockSpike.above=100 \
  --set-string llmGateway.metrics.prometheusRule.failOpen.window=5m --set-string llmGateway.metrics.prometheusRule.evidenceDropped.window=15m \
  --set-string llmGateway.metrics.prometheusRule.streamNearlyFull.for=10m \
  --set-string global.publicUrl=https://elitea.example.invalid > "$TMP/custom.yaml"
render "${OP[@]}" "${SCRAPED[@]}" --set llmGateway.metrics.prometheusRule.blockSpike.baselineMultiple=0 > "$TMP/floor.yaml"
[ "$(grep -c 'app.kubernetes.io/name:' "$TMP/custom.yaml")" = 1 ] || fail "a user label with a chart label's key renders twice"

python3 - "$TMP" <<'PY'
import sys, yaml
tmp = sys.argv[1]

def fail(msg):
    sys.exit(f"render-gateway-alerts: {msg}")

def rule_of(path):
    docs = [d for d in yaml.safe_load_all(open(path)) if d]
    rules = [d for d in docs if d.get("kind") == "PrometheusRule"]
    if len(rules) != 1:
        fail(f"{path}: want one PrometheusRule, got {len(rules)}")
    return rules[0]

def alerts_of(rule):
    return {r["alert"]: r for g in rule["spec"]["groups"] for r in g["rules"] if "alert" in r}

def flat(expr):
    return " ".join(expr.split())

def job_env(path, name):
    for d in yaml.safe_load_all(open(path)):
        if not d or d.get("kind") != "Job":
            continue
        for c in d["spec"]["template"]["spec"].get("containers", []) + d["spec"]["template"]["spec"].get("initContainers", []):
            for e in c.get("env", []):
                if e["name"] == name:
                    return str(e["value"])
    fail(f"{path}: the bootstrap Job has no {name}")

RUNBOOK = "https://elitea-ng.github.io/elitea-platform/deployment/security-signals-runbook/"
BLOCKED = 'gateway_refusals_total{reason="guardrail_blocked"}'
OPEN = 'gateway_guardrail_outcomes_total{outcome="error_open"}'
def first(c, w, by=""):
    g = f"sum by ({by}) " if by else "sum "
    return (f'label_replace({g}(increase({c}[{w}])) > 0, "counter", "{c.split("{")[0]}", "", "") or '
            f'label_replace({g}({c} unless last_over_time({c}[1h] offset {w})) > 0, "counter", "{c.split("{")[0]}", "", "")')
def stream(name, limit, frac="0.8"):
    return f'(max by (stream_name) (nats_stream_total_bytes{{stream_name="{name}"}}) / {limit} > {frac})'

want = {
    "EliteaGuardrailBlockSpike": (
        f'(sum (increase({BLOCKED}[10m])) > 20) and '
        f'(sum (rate({BLOCKED}[10m])) > 3 * (avg_over_time(sum (rate({BLOCKED}[10m]))[1d:10m] offset 10m) or vector(0)))', None),
    "EliteaGuardrailFailOpen": (
        f'(sum by (stage) (increase({OPEN}[10m])) > 0) or '
        f'(sum by (stage) ({OPEN} unless last_over_time(gateway_guardrail_outcomes_total[1h] offset 10m)) > 0)', None),
    "EliteaGuardrailVerdictsDropped": (
        first("gateway_guardrail_verdict_write_failures_total", "10m") + " or " + first("gateway_request_log_dropped_total", "10m"), None),
    "EliteaGatewaySecuritySignalsDropped": (
        first("gateway_security_signal_dropped_total", "10m") + " or "
        + first("gateway_security_signal_publish_failed_total", "10m", "type, stream"), None),
    "EliteaSecuritySignalStreamNearlyFull": (
        stream("GATEWAY_SECURITY_SIGNALS", 1073741824) + " or " + stream("GATEWAY_SECURITY_SIGNALS_VOLUME", 268435456), "5m"),
}

rule = rule_of(f"{tmp}/render.yaml")
alerts = alerts_of(rule)
if set(alerts) != set(want):
    fail(f"want the rules {sorted(want)}, got {sorted(alerts)}")
for name, (expr, hold) in want.items():
    a = alerts[name]
    if flat(a["expr"]) != expr:
        fail(f"{name}: expression\n  {flat(a['expr'])}\nwant\n  {expr}")
    if a.get("for") != hold:
        fail(f"{name}: for is {a.get('for')!r}, want {hold!r}")
    if a["labels"] != {"severity": "warning"}:
        fail(f"{name}: labels {a['labels']}, want only severity: warning")
    for k in ("summary", "description"):
        if not a["annotations"].get(k):
            fail(f"{name}: no {k} annotation")
    anchor = "#" + name.lower()
    if a["annotations"].get("runbook_url") != RUNBOOK + anchor:
        fail(f"{name}: runbook_url {a['annotations'].get('runbook_url')!r}, want {RUNBOOK + anchor!r}")

# The stream alert's divisors are the bootstrap Job's byte limits.
def divisors(path):
    a = alerts_of(rule_of(path)).get("EliteaSecuritySignalStreamNearlyFull")
    out = {}
    for line in (a["expr"].splitlines() if a else []):
        if "stream_name=" in line:
            name = line.split('stream_name="')[1].split('"')[0]
            out[name] = line.split(" / ")[1].split(" ")[0]
    return out
for rendered, job in ((f"{tmp}/render.yaml", f"{tmp}/job.yaml"), (f"{tmp}/stream-custom.yaml", f"{tmp}/job-custom.yaml")):
    d = divisors(rendered)
    exp = {"GATEWAY_SECURITY_SIGNALS": job_env(job, "NATS_SIGNALS_MAX_BYTES"),
           "GATEWAY_SECURITY_SIGNALS_VOLUME": job_env(job, "NATS_SIGNALS_VOLUME_MAX_BYTES")}
    if d != exp:
        fail(f"{rendered}: stream divisors {d}, want the bootstrap's byte limits {exp}")
if divisors(f"{tmp}/stream-custom.yaml") != {"GATEWAY_SECURITY_SIGNALS": "2147483648", "GATEWAY_SECURITY_SIGNALS_VOLUME": "104857600"}:
    fail("the stream divisors do not follow natsBootstrap.*.maxBytes changed apart")
if divisors(f"{tmp}/stream-content-only.yaml") != {"GATEWAY_SECURITY_SIGNALS": "1073741824"}:
    fail("a stream without a byte limit still has an arm")

custom = rule_of(f"{tmp}/custom.yaml")
if custom["metadata"]["labels"].get("release") != "prom" or custom["metadata"]["labels"].get("app.kubernetes.io/name") != "custom":
    fail("llmGateway.metrics.prometheusRule.labels is not on the PrometheusRule")
c = alerts_of(custom)
checks = [
    ("blockSpike", flat(c["EliteaGuardrailBlockSpike"]["expr"]) ==
        f'(sum (increase({BLOCKED}[30m])) > 100) and (sum (rate({BLOCKED}[30m])) > 2.5 * (avg_over_time(sum (rate({BLOCKED}[30m]))[1d:30m] offset 30m) or vector(0)))'),
    ("failOpen.window", "[5m]" in c["EliteaGuardrailFailOpen"]["expr"] and "offset 5m" in c["EliteaGuardrailFailOpen"]["expr"]),
    ("evidenceDropped.window", all("[15m]" in c[n]["expr"] and "offset 15m" in c[n]["expr"] and "10m" not in c[n]["expr"]
        for n in ("EliteaGuardrailVerdictsDropped", "EliteaGatewaySecuritySignalsDropped"))),
    ("streamNearlyFull", flat(c["EliteaSecuritySignalStreamNearlyFull"]["expr"]).count("> 0.9)") == 2
        and c["EliteaSecuritySignalStreamNearlyFull"]["for"] == "10m"),
    ("runbook_url", c["EliteaGuardrailFailOpen"]["annotations"]["runbook_url"]
        == "https://elitea.example.invalid/docs/deployment/security-signals-runbook/#eliteaguardrailfailopen"),
]
for name, ok in checks:
    if not ok:
        fail(f"{name} does not follow its value")
floor = alerts_of(rule_of(f"{tmp}/floor.yaml"))["EliteaGuardrailBlockSpike"]
if flat(floor["expr"]) != f'(sum (increase({BLOCKED}[10m])) > 20)':
    fail(f"baselineMultiple 0 does not drop the baseline arm: {flat(floor['expr'])}")

yaml.safe_dump({"groups": rule["spec"]["groups"]}, open(f"{tmp}/rules.yaml", "w"))
yaml.safe_dump({"groups": rule_of(f"{tmp}/floor.yaml")["spec"]["groups"]}, open(f"{tmp}/rules-floor.yaml", "w"))
PY
echo "render-gateway-alerts: the chart renders the five rules"

if ! command -v "$PROMTOOL" >/dev/null 2>&1; then
  if [ "${GATEWAY_ALERTS_REQUIRE_PROMTOOL:-0}" = "1" ]; then
    fail "GATEWAY_ALERTS_REQUIRE_PROMTOOL=1 and $PROMTOOL is not available"
  fi
  echo "render-gateway-alerts: render checks passed; promtool tests skipped (set PROMTOOL to a promtool binary)" >&2
  exit 0
fi

mkdir -p "$TMP/default" "$TMP/floor"
cp "$TMP/rules.yaml" "$TMP/default/rules.yaml"
cp "$DIR/helm/tests/fixtures/gateway-alerts.test.yaml" "$TMP/default/"
cp "$TMP/rules-floor.yaml" "$TMP/floor/rules.yaml"
cp "$DIR/helm/tests/fixtures/gateway-alerts-floor-only.test.yaml" "$TMP/floor/"
"$PROMTOOL" check rules "$TMP/default/rules.yaml"
"$PROMTOOL" test rules "$TMP/default/gateway-alerts.test.yaml"
"$PROMTOOL" test rules "$TMP/floor/gateway-alerts-floor-only.test.yaml"

# Mutations: each changed rule must fail the fixture.
mutant_fails() {
  local name="$1" rules="$2"
  mkdir -p "$TMP/m"
  cp "$rules" "$TMP/m/rules.yaml"
  cp "$DIR/helm/tests/fixtures/gateway-alerts.test.yaml" "$TMP/m/"
  if "$PROMTOOL" test rules "$TMP/m/gateway-alerts.test.yaml" >/dev/null 2>&1; then
    fail "the fixture passes the mutated rule ($name)"
  fi
}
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
  mutant_fails "$name" "$TMP/mutant.yaml"
}
mutant_fails "block spike without its baseline arm" "$TMP/rules-floor.yaml"
mutate "block spike baseline spread over a whole day" \
  'avg_over_time(sum (rate(gateway_refusals_total{reason="guardrail_blocked"}[10m]))[1d:10m] offset 10m)' \
  'sum (rate(gateway_refusals_total{reason="guardrail_blocked"}[1d] offset 10m))'
mutate "block spike floor lowered" '[10m])) > 20)' '[10m])) > 5)'
mutate "fail-open on error_closed" 'outcome="error_open"' 'outcome="error_closed"'
mutate "fail-open without its late-series arm" \
  'unless last_over_time(gateway_guardrail_outcomes_total[1h] offset 10m)' 'unless gateway_guardrail_outcomes_total offset 10m'
mutate "verdicts dropped without the request log" \
  'label_replace(sum (increase(gateway_request_log_dropped_total[10m])) > 0' 'label_replace(sum (increase(gateway_request_log_dropped_total[10m])) > 1e9'
mutate "signals dropped without publish failures" \
  'sum by (type, stream) (increase(gateway_security_signal_publish_failed_total[10m])) > 0' 'sum by (type, stream) (increase(gateway_security_signal_publish_failed_total[10m])) > 1e9'
mutate "stream divisors swapped" '/ 268435456' '/ 1073741824'
mutate "stream fraction raised" '/ 1073741824 > 0.8' '/ 1073741824 > 0.9'
echo "render-gateway-alerts: passed"
