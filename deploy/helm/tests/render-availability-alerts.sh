#!/usr/bin/env bash
# render-availability-alerts.sh — the availability and latency alerts render
# where they can fire, and FIRE (ADR-0058 section 11, story E8.17, #2455).
#
# Renders templates/monitoring/availability-alerts.yaml and checks:
#   - with the Prometheus Operator API and every source scraped (the
#     shipped defaults): one PrometheusRule with EliteaApiAvailabilityBurn,
#     EliteaApiDown, EliteaApiLatencyBurn, EliteaRunFailureRate, EliteaCommandQueuePending,
#     EliteaCommandQueueWait, EliteaProviderErrorRate and
#     EliteaGatewayServerErrors; EliteaCertificateExpiringSoon only with
#     monitoring.alerts.certificateExpiry.enabled;
#   - nothing without the Operator API, with monitoring.enabled=false, or
#     with monitoring.alerts.enabled=false;
#   - each rule leaves when its source is not scraped (Main's metrics
#     listener, the worker's metrics port, the NATS exporter, the gateway),
#     and when its own enabled is false; queue pending comes back with
#     queueLag.exporterScrapedExternally;
#   - each alert's labels are severity and component only, it has a summary,
#     a description and a runbook_url into the operations alerts runbook,
#     and no rule groups or filters by a project, agent or person label;
#   - every Main rule selects Main's own container in the release namespace
#     (the other Go servers export the same http_server_* families);
#   - numbers render in decimal (1000000, not 1e+06) and are checked as
#     numbers;
#   - every metric a rule reads is one a service exports
#     (scripts/ci/metric-names.mjs);
#   - thresholds follow their values, and a meaningless one is refused;
#   - two renders give identical bytes;
#   - this script is run by .github/workflows/helm-lint.yml.
# Then, with promtool, `promtool test rules` on
# fixtures/availability-alerts.test.yaml proves each expression against
# recorded series (above the threshold it fires, below it does not; the
# availability burn needs both windows), and mutations of the rendered rule
# make the fixture FAIL.
#
# PROMTOOL names the binary (default: promtool on PATH). CI sets
# AVAILABILITY_ALERTS_REQUIRE_PROMTOOL=1, so a missing promtool fails the job
# instead of reading as a pass.
#
# Needs helm, node, and python3 with PyYAML. No cluster, no network.
set -euo pipefail
FIX="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures"
DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
REPO="$(cd "$DIR/.." && pwd)"
HELM_BIN="${HELM:-helm}"
PROMTOOL="${PROMTOOL:-promtool}"
TEMPLATE=templates/monitoring/availability-alerts.yaml
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP:?}"' EXIT

fail() { echo "render-availability-alerts: $*" >&2; exit 1; }

grep -q 'render-availability-alerts.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run this script"
grep -q 'AVAILABILITY_ALERTS_REQUIRE_PROMTOOL: "1"' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not set AVAILABILITY_ALERTS_REQUIRE_PROMTOOL=1"

# The shipped defaults with every component on (fixtures/operator-values.yaml).
chart() {
  "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n elitea -f "$FIX/operator-values.yaml" "$@"
}
# The template's documents of a full render (--show-only fails on a template
# that renders nothing, and a render failure must not read as "nothing").
render() {
  if ! chart "$@" > "$TMP/full.yaml" 2> "$TMP/err"; then
    fail "the chart does not render with $*: $(tail -3 "$TMP/err" | tr '\n' ' ')"
  fi
  python3 - "$TMP/full.yaml" "$TEMPLATE" <<'PY'
import sys
src = "# Source: elitea/" + sys.argv[2]
print("\n---\n".join(d for d in open(sys.argv[1]).read().split("\n---\n") if src in d), end="")
PY
}
alerts() { { grep -E '^\s*- alert: ' || true; } | sed 's/.*- alert: //' | sort | tr '\n' ' '; }
kinds() { { grep -E '^kind: ' || true; } | sort | tr '\n' ' '; }

OP=(--api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]')
CERT=(--set monitoring.alerts.certificateExpiry.enabled=true)
API="EliteaApiAvailabilityBurn EliteaApiDown EliteaApiLatencyBurn "
RUNS="EliteaRunFailureRate "
PENDING="EliteaCommandQueuePending "
WAIT="EliteaCommandQueueWait "
PROV="EliteaGatewayServerErrors EliteaProviderErrorRate "
sorted() { tr ' ' '\n' <<<"$*" | sed '/^$/d' | sort | tr '\n' ' '; }
ALL="$(sorted "$API $RUNS $PENDING $WAIT $PROV")"

got="$(render "${OP[@]}" | kinds)"
[ "$got" = "kind: PrometheusRule " ] || fail "default render: want one PrometheusRule, got '$got'"
got="$(render "${OP[@]}" | alerts)"
[ "$got" = "$ALL" ] || fail "default render: want '$ALL', got '$got'"
got="$(render "${OP[@]}" "${CERT[@]}" | alerts)"
[ "$got" = "$(sorted "$ALL EliteaCertificateExpiringSoon")" ] || fail "certificateExpiry.enabled: got '$got'"

# Nothing without the Operator API, the switch, or the alerts switch.
got="$(render "${CERT[@]}" | kinds)"
[ -z "$got" ] || fail "without the Operator API: want nothing, got '$got'"
for key in monitoring.enabled monitoring.alerts.enabled; do
  got="$(render "${OP[@]}" "${CERT[@]}" --set "$key=false" | kinds)"
  [ -z "$got" ] || fail "with $key=false: want nothing, got '$got'"
done

# Each source not scraped: its rules leave, the others stay.
want_without() { # want_without <what> <alerts left> <args...>
  local what="$1" left="$2"; shift 2
  local got
  got="$(render "${OP[@]}" "$@" | alerts)"
  [ "$got" = "$(sorted "$left")" ] || fail "$what: want '$(sorted "$left")', got '$got'"
}
want_without "Main's metrics listener off" "$RUNS $PENDING $WAIT $PROV" --set-string main.env.ELITEA_AUDIT_EXPORT_METRICS_ADDR=
want_without "Main's monitors off" "$RUNS $PENDING $WAIT $PROV" --set main.safetyAlerts.podMonitor.enabled=false --set main.auditExport.metrics.podMonitor.enabled=false
want_without "the worker not scraped" "$API $PENDING $PROV" --set worker.metrics.podMonitor.enabled=false
want_without "the worker metrics port off" "$API $PENDING $PROV" --set worker.metrics.enabled=false
want_without "the NATS exporter not scraped" "$API $RUNS $WAIT $PROV" --set nats.metrics.podMonitor.enabled=false
want_without "the NATS exporter scraped elsewhere" "$ALL" --set nats.metrics.podMonitor.enabled=false --set monitoring.alerts.queueLag.exporterScrapedExternally=true
want_without "the gateway not scraped" "$API $RUNS $PENDING $WAIT" --set llmGateway.metrics.podMonitor.enabled=false
want_without "the gateway scraped externally" "$ALL" --set llmGateway.metrics.podMonitor.enabled=false --set llmGateway.metrics.scrapedExternally=true
want_without "availability off" "EliteaApiLatencyBurn $RUNS $PENDING $WAIT $PROV" --set monitoring.alerts.availability.enabled=false
want_without "latency off" "EliteaApiAvailabilityBurn EliteaApiDown $RUNS $PENDING $WAIT $PROV" --set monitoring.alerts.latency.enabled=false
want_without "run failures off" "$API $PENDING $WAIT $PROV" --set monitoring.alerts.runFailures.enabled=false
want_without "queue lag off" "$API $RUNS $PROV" --set monitoring.alerts.queueLag.enabled=false
want_without "provider errors off" "$API $RUNS $PENDING $WAIT" --set monitoring.alerts.providerErrors.enabled=false

# Meaningless thresholds are refused, naming the key: by the values schema or
# by the template.
refused() {
  local key="$1"; shift
  local out
  out="$(chart "${OP[@]}" "${CERT[@]}" "$@" --show-only "$TEMPLATE" 2>&1 || true)"
  out="${out//\//.}"
  case "$out" in
    *"$key"*) ;;
    *) fail "$* was not refused naming $key: $out" ;;
  esac
}
refused availability.objective --set monitoring.alerts.availability.objective=1
refused availability.objective --set-string monitoring.alerts.availability.objective=high
refused availability.burnRate --set monitoring.alerts.availability.burnRate=0
refused availability.longWindow --set-string monitoring.alerts.availability.longWindow=hour
refused latency.thresholdSeconds --set-string monitoring.alerts.latency.thresholdSeconds=2
refused latency.thresholdSeconds --set monitoring.alerts.latency.thresholdSeconds=2
refused latency.objective --set monitoring.alerts.latency.objective=0
refused runFailures.ratio --set monitoring.alerts.runFailures.ratio=20
refused runFailures.minRuns --set monitoring.alerts.runFailures.minRuns=0
refused providerErrors.minRequests --set-string monitoring.alerts.providerErrors.minRequests=many
refused queueLag.pendingMessages --set monitoring.alerts.queueLag.pendingMessages=0
refused queueLag.waitSeconds --set monitoring.alerts.queueLag.waitSeconds=0
refused availability.objective --set monitoring.alerts.availability.objective=-0.5
refused queueLag.for --set-string monitoring.alerts.queueLag.for=soon
refused certificateExpiry.days --set monitoring.alerts.certificateExpiry.days=0
refused certificateExpiry.matchers --set-string 'monitoring.alerts.certificateExpiry.matchers={namespace="x"}'

render "${OP[@]}" "${CERT[@]}" > "$TMP/render.yaml"
render "${OP[@]}" "${CERT[@]}" > "$TMP/render-again.yaml"
[ -s "$TMP/render.yaml" ] || fail "the render is empty"
cmp -s "$TMP/render.yaml" "$TMP/render-again.yaml" || fail "two renders of the rule differ"

# Thresholds from a values file (numbers there; --set makes strings).
cat > "$TMP/custom-values.yaml" <<'EOF'
global:
  publicUrl: https://elitea.example.invalid/
monitoring:
  alerts:
    labels:
      release: prom
      app.kubernetes.io/name: custom
    availability: {objective: 0.00001, burnRate: 1000000, longWindow: 6h, shortWindow: 30m}
    latency: {objective: 0.95, thresholdSeconds: 2.5, burnRate: 2, longWindow: 2h, shortWindow: 10m, excludeRoutes: "/api/v2/slow.*"}
    runFailures: {ratio: 0.5, minRuns: 3, window: 30m}
    queueLag: {pendingMessages: 7, waitSeconds: 15, window: 5m, for: 2m}
    providerErrors: {ratio: 0.1, minRequests: 5, window: 20m}
    certificateExpiry: {enabled: true, days: 3, matchers: 'namespace="elitea"'}
EOF
render "${OP[@]}" -f "$TMP/custom-values.yaml" > "$TMP/custom.yaml"
[ "$(grep -c 'app.kubernetes.io/name:' "$TMP/custom.yaml")" = 1 ] || fail "a user label with a chart label's key renders twice"

python3 - "$TMP" <<'PY'
import json, re, sys, yaml
tmp = sys.argv[1]

def fail(msg):
    sys.exit(f"render-availability-alerts: {msg}")

def rule_of(path):
    rules = [d for d in yaml.safe_load_all(open(path)) if d and d.get("kind") == "PrometheusRule"]
    if len(rules) != 1:
        fail(f"{path}: want one PrometheusRule, got {len(rules)}")
    return rules[0]

def alerts_of(rule):
    return {r["alert"]: r for g in rule["spec"]["groups"] for r in g["rules"] if "alert" in r}

def flat(e):
    return " ".join(e.split())

RUNBOOK = "https://elitea-ng.github.io/elitea-platform/deployment/operations-alerts-runbook/"
COMPONENT = {
    "EliteaApiAvailabilityBurn": ("critical", "main"),
    "EliteaApiDown": ("critical", "main"),
    "EliteaApiLatencyBurn": ("warning", "main"),
    "EliteaRunFailureRate": ("warning", "worker"),
    "EliteaCommandQueuePending": ("warning", "nats"),
    "EliteaCommandQueueWait": ("warning", "worker"),
    "EliteaProviderErrorRate": ("warning", "llm-gateway"),
    "EliteaGatewayServerErrors": ("warning", "llm-gateway"),
    "EliteaCertificateExpiringSoon": ("warning", "cert-manager"),
}
rule = rule_of(f"{tmp}/render.yaml")
alerts = alerts_of(rule)
if set(alerts) != set(COMPONENT):
    fail(f"want {sorted(COMPONENT)}, got {sorted(alerts)}")
exprs = []
for name, a in alerts.items():
    sev, comp = COMPONENT[name]
    if a["labels"] != {"severity": sev, "component": comp}:
        fail(f"{name}: labels {a['labels']}, want severity {sev} and component {comp} only")
    for k in ("summary", "description"):
        if not a["annotations"].get(k):
            fail(f"{name}: no {k} annotation")
    if a["annotations"].get("runbook_url") != RUNBOOK + "#" + name.lower():
        fail(f"{name}: runbook_url {a['annotations'].get('runbook_url')!r}, want {RUNBOOK + '#' + name.lower()!r}")
    e = a["expr"]
    if re.search(r"(project|application|agent|user|person)", e):
        fail(f"{name}: the rule reads a project, agent or person label: {flat(e)}")
    for by in re.findall(r"by \(([^)]*)\)", e):
        if by not in ("le", "le, route", "provider", "stream_name", "name, namespace"):
            fail(f"{name}: groups by ({by}), outside the closed label sets")
    exprs.append({"name": name, "expr": e})
json.dump(exprs, open(f"{tmp}/exprs.json", "w"))

# The default thresholds.
want = {
    "EliteaApiAvailabilityBurn": ['[1h]', '[5m]', '> (14.4 * (1 - 0.995))', 'http_status_code=~"5.."'],
    "EliteaApiDown": ['absent(up{container="elitea-main",namespace="elitea"} == 1)'],
    "EliteaApiLatencyBurn": ['le="1"', '[1h]', '[5m]', '> (14.4 * (1 - 0.99))', 'http_route!~".*/(([a-z0-9]+_)*(events|stream|sse|predict)(_[a-z0-9]+)*|mcp)(/.*)?"'],
    "EliteaRunFailureRate": ['outcome=~"failed|timeout"', '[15m]', '> 0.2', '>= 10)'],
    "EliteaCommandQueuePending": ['stream_name=~"ELITEA_RT_V1_(VALIDATE|AGENT|INDEX)"', '> 100'],
    "EliteaCommandQueueWait": ['sum by (le, route)', '[10m]', '> 60'],
    "EliteaProviderErrorRate": ['outcome="server_error"', '[10m]', '> 0.2', '>= 20)'],
    "EliteaGatewayServerErrors": ['route_class="inference",status_class="5xx"', '> 0.2', '>= 20)'],
    "EliteaCertificateExpiringSoon": ['certmanager_certificate_expiration_timestamp_seconds > 0', '< 604800'],
}
for name, parts in want.items():
    for p in parts:
        if p not in flat(alerts[name]["expr"]):
            fail(f"{name}: the default expression has no {p!r}: {flat(alerts[name]['expr'])}")
for name in ("EliteaCommandQueuePending", "EliteaCommandQueueWait"):
    if alerts[name].get("for") != "10m":
        fail(f"{name}: for is {alerts[name].get('for')!r}, want 10m")
if alerts["EliteaApiDown"].get("for") != "5m":
    fail(f"EliteaApiDown: for is {alerts['EliteaApiDown'].get('for')!r}, want 5m")
# Every selector of Main's http_server_* and up series names Main's container
# in the release namespace.
for name in ("EliteaApiAvailabilityBurn", "EliteaApiDown", "EliteaApiLatencyBurn"):
    e = flat(alerts[name]["expr"])
    sels = re.findall(r"\b(?:http_server_[a-z_]+|up)\{([^}]*)\}", e)
    bare = re.findall(r"\b(?:http_server_[a-z_]+|up)(?![a-z_{])", e)
    if not sels or bare or any(not s.startswith('container="elitea-main",namespace="elitea"') for s in sels):
        fail(f"{name}: a selector does not select Main's container in the release namespace: {e}")

# Thresholds follow their values.
custom = rule_of(f"{tmp}/custom.yaml")
if custom["metadata"]["labels"].get("release") != "prom" or custom["metadata"]["labels"].get("app.kubernetes.io/name") != "custom":
    fail("monitoring.alerts.labels is not on the PrometheusRule")
c = alerts_of(custom)
checks = {
    "EliteaApiAvailabilityBurn": ['[6h]', '[30m]', '> (1000000 * (1 - 0.00001))'],
    "EliteaApiLatencyBurn": ['le="2.5"', '[2h]', '[10m]', '> (2 * (1 - 0.95))', 'http_route!~"/api/v2/slow.*"'],
    "EliteaRunFailureRate": ['[30m]', '> 0.5', '>= 3)'],
    "EliteaCommandQueuePending": ['> 7'],
    "EliteaCommandQueueWait": ['[5m]', '> 15'],
    "EliteaProviderErrorRate": ['[20m]', '> 0.1', '>= 5)'],
    "EliteaGatewayServerErrors": ['[20m]', '> 0.1', '>= 5)'],
    "EliteaCertificateExpiringSoon": ['certmanager_certificate_expiration_timestamp_seconds{namespace="elitea"} > 0', '< 259200'],
}
for name, parts in checks.items():
    for p in parts:
        if p not in flat(c[name]["expr"]):
            fail(f"{name}: does not follow its values, no {p!r}: {flat(c[name]['expr'])}")
for name in ("EliteaCommandQueuePending", "EliteaCommandQueueWait"):
    if c[name].get("for") != "2m":
        fail(f"{name}: for does not follow queueLag.for")
if c["EliteaRunFailureRate"]["annotations"]["runbook_url"] != "https://elitea.example.invalid/docs/deployment/operations-alerts-runbook/#elitearunfailurerate":
    fail("the runbook_url does not follow global.publicUrl")

# The rule for promtool: annotations are checked above, the fixture proves
# the expressions.
for g in rule["spec"]["groups"]:
    for r in g["rules"]:
        r.pop("annotations", None)
yaml.safe_dump({"groups": rule["spec"]["groups"]}, open(f"{tmp}/rules.yaml", "w"))
PY

node "$REPO/scripts/ci/metric-names.mjs" "$TMP/exprs.json" "$REPO" \
  || fail "a rule reads a metric no service exports"
echo "render-availability-alerts: the chart renders the rules where they can fire"

if ! command -v "$PROMTOOL" >/dev/null 2>&1; then
  if [ "${AVAILABILITY_ALERTS_REQUIRE_PROMTOOL:-0}" = "1" ]; then
    fail "AVAILABILITY_ALERTS_REQUIRE_PROMTOOL=1 and $PROMTOOL is not available"
  fi
  echo "render-availability-alerts: render checks passed; promtool tests skipped (set PROMTOOL to a promtool binary)" >&2
  exit 0
fi

mkdir -p "$TMP/default"
cp "$TMP/rules.yaml" "$TMP/default/rules.yaml"
cp "$FIX/availability-alerts.test.yaml" "$TMP/default/"
"$PROMTOOL" check rules "$TMP/default/rules.yaml"
"$PROMTOOL" test rules "$TMP/default/availability-alerts.test.yaml"

# Mutations: each changed rule must fail the fixture.
mutate() {
  local name="$1" from="$2" to="$3"
  rm -rf "${TMP:?}/m" && mkdir -p "$TMP/m"
  python3 - "$TMP/rules.yaml" "$from" "$to" > "$TMP/m/rules.yaml" <<'PY'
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
  cp "$FIX/availability-alerts.test.yaml" "$TMP/m/"
  if "$PROMTOOL" test rules "$TMP/m/availability-alerts.test.yaml" >/dev/null 2>&1; then
    fail "the fixture passes the mutated rule ($name)"
  fi
}
mutate "availability on 4xx" 'http_status_code=~"5.."' 'http_status_code=~"4.."'
mutate "availability budget twice as wide" '> (14.4 * (1 - 0.995))' '> (28.8 * (1 - 0.995))'
mutate "every Go server counts as Main" 'container="elitea-main",' ''
mutate "down reads any up target" 'absent(up{container="elitea-main",namespace="elitea"} == 1)' 'absent(up{namespace="elitea"} == 1)'
mutate "latency counts the event streams" 'http_route!~".*/(([a-z0-9]+_)*(events|stream|sse|predict)(_[a-z0-9]+)*|mcp)(/.*)?"' 'http_route!~"none"'
mutate "latency drops routes that only contain a stream word" 'http_route!~".*/(([a-z0-9]+_)*(events|stream|sse|predict)(_[a-z0-9]+)*|mcp)(/.*)?"' 'http_route!~".*(events|stream|sse|mcp|predict).*"'
mutate "run failures without the minimum" '>= 10)' '>= 0)'
mutate "run failures count cancelled runs" 'outcome=~"failed|timeout"' 'outcome=~"failed|timeout|cancelled"'
mutate "queue pending on every stream" 'stream_name=~"ELITEA_RT_V1_(VALIDATE|AGENT|INDEX)"' 'stream_name=~".+"'
mutate "queue pending threshold raised" ') > 100' ') > 1000'
mutate "queue wait threshold raised" '> 60' '> 600'
mutate "queue wait over every route at once" 'sum by (le, route)' 'sum by (le)'
mutate "gateway 5xx on every route class" 'route_class="inference",status_class="5xx"' 'status_class="5xx"'
mutate "certificates not issued yet count" 'certmanager_certificate_expiration_timestamp_seconds > 0' 'certmanager_certificate_expiration_timestamp_seconds'
echo "render-availability-alerts: passed"
