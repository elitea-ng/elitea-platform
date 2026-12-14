#!/usr/bin/env bash
# render-monitoring.sh — the monitoring switch and the PodMonitors of every
# component (ADR-0058 E8.14, #2452).
#
# Checks:
#   - with monitoring.enabled=true and the Operator API served, the worker,
#     elitea-vector, the egress proxy, the sandbox supervisor and the NATS
#     exporter each render ONE PodMonitor with the selector of their pods, the
#     port name their pods declare and the path /metrics;
#   - without the Operator API, or with monitoring.enabled=false, none of them
#     renders (and no PodMonitor of this chart at all);
#   - a component's <component>.metrics.podMonitor.enabled wins over the
#     switch in both directions;
#   - the NATS monitor does not render beside the upstream chart's own
#     (nats.promExporter.podMonitor.enabled): one port, one PodMonitor;
#   - a component whose metrics port is not declared gets no PodMonitor;
#   - the DeepWiki and Inventory PodMonitors scrape the host's admin port and,
#     with <provider>.engine.metrics.enabled (the default), the engine
#     sidecar's engine-metrics port at /metrics, each port once, on the pods
#     that declare it; with the engine metrics off, no engine endpoint (#3649);
#   - the existing PodMonitors (scheduler, gateway, Main's audit export and
#     safety monitors) render the same bytes as the committed goldens in
#     fixtures/monitoring-golden/ (rendered from the chart before the
#     switch existed);
#   - two renders are the same bytes;
#   - the guard refuses monitoring.enabled=true with the NetworkPolicies on,
#     the Operator served and no scraper named, with its message.
#
# To regenerate the goldens after an INTENDED change to one of those four
# templates, run this script with UPDATE_GOLDENS=1 and review the diff.
#
# Needs: helm, python3 with PyYAML. No cluster, no network.
set -euo pipefail

DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
CHART="$DIR/helm/elitea"
FIX="$DIR/helm/tests/fixtures"
GOLDEN="$FIX/monitoring-golden"
HELM="${HELM:-helm}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

failures=0
ok() { echo "ok:   $*"; }
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }

API=(--api-versions monitoring.coreos.com/v1)
SCRAPER=(--set-json 'monitoring.scraper=[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"monitoring"}},"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]')

# Every component on: the shipped defaults (worker, elitea-vector, NATS) plus
# the egress proxy and the sandbox supervisor.
FULL=(-f "$FIX/operator-values.yaml" -f "$FIX/egress-proxy-values.yaml" --set egressProxy.audit.enabled=false
  --set sandboxKubernetes.enabled=true
  --set sandboxKubernetes.executionNamespace=code-execution
  --set sandboxKubernetes.supervisor.enabled=true
  --set sandboxKubernetes.supervisor.materialSecret=sandbox-material
  --set 'sandboxKubernetes.supervisor.profiles[0].file=deno.json'
  --set 'sandboxKubernetes.supervisor.profiles[0].port=9446'
  --set sandboxKubernetes.supervisor.image=registry/supervisor@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa)

render() { # render <name> <args...> -> $TMP/<name>.yaml
  local name="$1"; shift
  if ! "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea "${FULL[@]}" "$@" > "$TMP/$name.yaml" 2> "$TMP/$name.err"; then
    fail "$name does not render: $(tail -3 "$TMP/$name.err" | tr '\n' ' ')"
    return 1
  fi
}

# monitors <file>: the PodMonitor names, sorted, one line.
monitors() {
  python3 - "$1" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
print(" ".join(sorted(d["metadata"]["name"] for d in docs if d["kind"] == "PodMonitor")))
PY
}

has_monitor() { # has_monitor <file> <name>
  [[ " $(monitors "$1") " == *" $2 "* ]]
}

NEW_MONITORS=(elitea-worker elitea-vector elitea-egress-proxy elitea-sandbox-supervisor elitea-nats)

# ── 1. Each new monitor: selector, port and path ─────────────────────────────
echo "== the new PodMonitors =="
if render on "${API[@]}" "${SCRAPER[@]}"; then
  if out="$(python3 - "$TMP/on.yaml" <<'PY' 2>&1
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
mons = {}
for d in docs:
    if d["kind"] == "PodMonitor":
        assert d["metadata"]["name"] not in mons, f"two PodMonitors named {d['metadata']['name']}"
        mons[d["metadata"]["name"]] = d

def workloads():
    return [d for d in docs if d["kind"] in ("Deployment", "StatefulSet")]

# name -> (the container port name, the workload whose pods it selects)
WANT = {
    "elitea-worker": ("metrics", "Deployment/elitea-worker"),
    "elitea-vector": ("health", "Deployment/elitea-vector"),
    "elitea-egress-proxy": ("admin", "Deployment/elitea-egress-proxy"),
    "elitea-sandbox-supervisor": ("metrics", "Deployment/elitea-sandbox-supervisor"),
    "elitea-nats": ("prom-metrics", "StatefulSet/elitea-nats"),
}
for name, (port, workload) in WANT.items():
    assert name in mons, f"no PodMonitor {name}; got {sorted(mons)}"
    m = mons[name]
    eps = m["spec"]["podMetricsEndpoints"]
    assert len(eps) == 1, f"{name}: want one endpoint, got {eps}"
    assert eps[0]["port"] == port and eps[0]["path"] == "/metrics", f"{name}: endpoint {eps[0]}"
    assert eps[0].get("interval") == "30s", f"{name}: interval {eps[0].get('interval')}"
    sel = m["spec"]["selector"]["matchLabels"]
    kind, wname = workload.split("/")
    w = next((d for d in workloads() if d["kind"] == kind and d["metadata"]["name"] == wname), None)
    assert w is not None, f"{name}: the workload {workload} did not render"
    labels = w["spec"]["template"]["metadata"].get("labels") or {}
    assert all(labels.get(k) == v for k, v in sel.items()), f"{name}: selector {sel} does not match the pods {labels}"
    ports = {p["name"] for c in w["spec"]["template"]["spec"]["containers"] for p in c.get("ports") or []}
    assert port in ports, f"{name}: the pods declare no port {port}: {sorted(ports)}"
    # The selector picks the pods of this component only.
    for other in workloads():
        if other is w:
            continue
        ol = other["spec"]["template"]["metadata"].get("labels") or {}
        assert not all(ol.get(k) == v for k, v in sel.items()), f"{name}: selector {sel} also matches {other['kind']}/{other['metadata']['name']}"
print(f"{len(WANT)} new PodMonitors: selector, port and path match their pods")
PY
)"; then ok "$out"; else fail "new PodMonitors: $out"; fi
fi

# ── 1b. The supervisor's scrape reaches the workers and sandbox dashboard ────
# ADR-0058 E8.16b (#2689): the dashboard's supervisor panels read the series
# its PodMonitor scrapes. On the defaults (monitoring.enabled, the Operator
# served, monitoring.scraper set) the PodMonitor renders AND the supervisor's
# NetworkPolicy admits monitoring.scraper on that same metrics port, so the
# panels fill without any other setting.
if [ -s "$TMP/on.yaml" ]; then
  if out="$(python3 - "$TMP/on.yaml" <<'PY' 2>&1
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
mon = next(d for d in docs if d["kind"] == "PodMonitor" and d["metadata"]["name"] == "elitea-sandbox-supervisor")
port_name = mon["spec"]["podMetricsEndpoints"][0]["port"]
dep = next(d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == "elitea-sandbox-supervisor")
number = next(p["containerPort"] for c in dep["spec"]["template"]["spec"]["containers"] for p in c.get("ports") or [] if p["name"] == port_name)
sel = mon["spec"]["selector"]["matchLabels"]
pols = [d for d in docs if d["kind"] == "NetworkPolicy"
        and all((d["spec"].get("podSelector", {}).get("matchLabels") or {}).get(k) == v for k, v in sel.items())]
assert pols, f"no NetworkPolicy selects the supervisor pods {sel}"
scraper = {"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "monitoring"}}, "podSelector": {"matchLabels": {"app.kubernetes.io/name": "prometheus"}}}
admitted = any(
    scraper in (rule.get("from") or [])
    and any(p.get("port") in (number, port_name) for p in rule.get("ports") or [])
    for pol in pols for rule in pol["spec"].get("ingress") or [])
assert admitted, f"no ingress rule of {[p['metadata']['name'] for p in pols]} admits monitoring.scraper on the metrics port {port_name}/{number}"
print(f"the supervisor PodMonitor scrapes {port_name} ({number}) and its NetworkPolicy admits monitoring.scraper there")
PY
)"; then ok "$out"; else fail "supervisor scrape: $out"; fi
fi

# ── 1c. The engine sidecars: a second endpoint on the provider monitors ──────
# ADR-0058 E8.10 / #3649: the DeepWiki and Inventory engine sidecars serve
# GET /metrics on the container port engine-metrics; the provider PodMonitor
# scrapes it next to the host's admin port.
engine_check() { # engine_check <file> <want engine endpoint: 1|0>
  python3 - "$1" "$2" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
want_engine = sys.argv[2] == "1"
for name in ("elitea-deepwiki", "elitea-inventory"):
    mons = [d for d in docs if d["kind"] == "PodMonitor" and d["metadata"]["name"] == name]
    assert len(mons) == 1, f"{name}: want one PodMonitor, got {len(mons)}"
    m = mons[0]
    eps = m["spec"]["podMetricsEndpoints"]
    ports = [e["port"] for e in eps]
    assert len(ports) == len(set(ports)), f"{name}: a port is scraped twice: {ports}"
    want = ["admin", "engine-metrics"] if want_engine else ["admin"]
    assert ports == want, f"{name}: endpoints {ports}, want {want}"
    for e in eps:
        assert e["path"] == "/metrics", f"{name}: {e['port']} path {e['path']}"
        assert e.get("interval") == "30s", f"{name}: {e['port']} interval {e.get('interval')}"
    sel = m["spec"]["selector"]["matchLabels"]
    matched = [d for d in docs if d["kind"] in ("Deployment", "StatefulSet")
               and all((d["spec"]["template"]["metadata"].get("labels") or {}).get(k) == v for k, v in sel.items())]
    assert [f"{d['kind']}/{d['metadata']['name']}" for d in matched] == [f"Deployment/{name}"], \
        f"{name}: selector {sel} matches {[d['metadata']['name'] for d in matched]}"
    spec = matched[0]["spec"]["template"]["spec"]
    declared = {p["name"] for c in spec["containers"] + (spec.get("initContainers") or []) for p in c.get("ports") or []}
    for p in want:
        assert p in declared, f"{name}: the pods declare no port {p}: {sorted(declared)}"
    if not want_engine:
        assert "engine-metrics" not in declared, f"{name}: engine metrics off, but the pods still declare engine-metrics"
# Another monitor scraping the engine port would be a second scrape of it.
others = [d["metadata"]["name"] for d in docs if d["kind"] == "PodMonitor"
          and d["metadata"]["name"] not in ("elitea-deepwiki", "elitea-inventory")
          and any(e["port"] == "engine-metrics" for e in d["spec"]["podMetricsEndpoints"])]
assert not others, f"engine-metrics is also scraped by {others}"
print("DeepWiki and Inventory: " + ("admin and engine-metrics at /metrics, each once, on the pods that declare them" if want_engine else "admin only, no engine endpoint"))
PY
}
echo "== the engine sidecars =="
if [ -s "$TMP/on.yaml" ]; then
  if out="$(engine_check "$TMP/on.yaml" 1 2>&1)"; then ok "$out"; else fail "engine endpoints: $out"; fi
fi
if render engine-off "${API[@]}" "${SCRAPER[@]}" --set deepwiki.engine.metrics.enabled=false --set inventory.engine.metrics.enabled=false; then
  if out="$(engine_check "$TMP/engine-off.yaml" 0 2>&1)"; then ok "engine metrics off: $out"; else fail "engine metrics off: $out"; fi
fi
for c in deepwiki inventory; do
  if render "engine-pm-off-$c" "${API[@]}" "${SCRAPER[@]}" --set "$c.metrics.podMonitor.enabled=false"; then
    # One monitor carries both endpoints: no monitor, no engine scrape.
    if has_monitor "$TMP/engine-pm-off-$c.yaml" "elitea-$c"; then
      fail "$c.metrics.podMonitor.enabled=false: elitea-$c still has a PodMonitor"
    else ok "$c.metrics.podMonitor.enabled=false: no host and no engine endpoint"; fi
  fi
  if render "engine-pm-on-$c" "${API[@]}" --set monitoring.enabled=false --set "$c.metrics.podMonitor.enabled=true"; then
    got="$(monitors "$TMP/engine-pm-on-$c.yaml")"
    [ "$got" = "elitea-$c" ] && ok "$c.metrics.podMonitor.enabled=true under monitoring.enabled=false: elitea-$c (with its engine endpoint) only" \
      || fail "$c.metrics.podMonitor.enabled=true under monitoring.enabled=false: want elitea-$c, got '$got'"
  fi
done

# ── 2. No Operator API, or the switch off: none ──────────────────────────────
echo "== the switch and the API =="
if render noapi "${SCRAPER[@]}"; then
  [ -z "$(monitors "$TMP/noapi.yaml")" ] && ok "without the Operator API: no PodMonitor" \
    || fail "without the Operator API: PodMonitors $(monitors "$TMP/noapi.yaml")"
fi
if render switch-off "${API[@]}" --set monitoring.enabled=false; then
  [ -z "$(monitors "$TMP/switch-off.yaml")" ] && ok "monitoring.enabled=false: no PodMonitor" \
    || fail "monitoring.enabled=false: PodMonitors $(monitors "$TMP/switch-off.yaml")"
fi

# ── 3. The per-component override wins, both directions ──────────────────────
echo "== the per-component override =="
OVERRIDES=(
  elitea-worker=worker.metrics.podMonitor.enabled
  elitea-vector=vector.metrics.podMonitor.enabled
  elitea-egress-proxy=egressProxy.metrics.podMonitor.enabled
  elitea-sandbox-supervisor=sandboxKubernetes.supervisor.metrics.podMonitor.enabled
  elitea-nats=nats.metrics.podMonitor.enabled
  elitea-scheduler=scheduler.metrics.podMonitor.enabled
  elitea-llm-gateway=llmGateway.metrics.podMonitor.enabled
  elitea-main-safety=main.safetyAlerts.podMonitor.enabled
)
for pair in "${OVERRIDES[@]}"; do
  name="${pair%%=*}"
  key="${pair#*=}"
  # Switch on, component false: only this one is missing.
  if render "ov-off-$name" "${API[@]}" "${SCRAPER[@]}" --set "$key=false"; then
    if has_monitor "$TMP/ov-off-$name.yaml" "$name"; then
      fail "$key=false under monitoring.enabled=true: $name still renders"
    else
      ok "$key=false wins over monitoring.enabled=true"
    fi
  fi
  # Switch off, component true: only this one renders.
  if render "ov-on-$name" "${API[@]}" --set monitoring.enabled=false --set "$key=true"; then
    got="$(monitors "$TMP/ov-on-$name.yaml")"
    if [ "$got" = "$name" ]; then
      ok "$key=true wins over monitoring.enabled=false"
    else
      fail "$key=true under monitoring.enabled=false: want only $name, got '$got'"
    fi
  fi
done

# ── 4. The NATS exporter: one port, one PodMonitor ───────────────────────────
echo "== NATS =="
if render nats-upstream "${API[@]}" "${SCRAPER[@]}" --set nats.promExporter.podMonitor.enabled=true; then
  n="$(grep -c '^# Source: elitea/templates/nats/podmonitor.yaml' "$TMP/nats-upstream.yaml" || true)"
  u="$(grep -c '^# Source: elitea/charts/nats/templates/pod-monitor.yaml' "$TMP/nats-upstream.yaml" || true)"
  if [ "$n" = 0 ] && [ "$u" = 1 ]; then
    ok "the upstream PodMonitor on: the chart's own does not render beside it"
  else
    fail "the upstream PodMonitor on: chart's=$n upstream=$u, want 0 and 1"
  fi
fi
if render nats-noexporter "${API[@]}" "${SCRAPER[@]}" --set nats.promExporter.enabled=false --set nats.alerts.enabled=false; then
  has_monitor "$TMP/nats-noexporter.yaml" elitea-nats && fail "the exporter off: a NATS PodMonitor rendered" \
    || ok "the exporter off: no NATS PodMonitor"
fi

# ── 5. No declared port, no monitor ──────────────────────────────────────────
echo "== undeclared ports =="
if render no-ports "${API[@]}" "${SCRAPER[@]}" --set worker.metrics.enabled=false --set sandboxKubernetes.supervisor.metrics.enabled=false; then
  for name in elitea-worker elitea-sandbox-supervisor; do
    has_monitor "$TMP/no-ports.yaml" "$name" && fail "$name: the metrics port is not declared, but a PodMonitor rendered" \
      || ok "$name: no metrics port, no PodMonitor"
  done
fi

# ── 6. The existing PodMonitors: the goldens ─────────────────────────────────
echo "== the existing PodMonitors =="
GOLDEN_ARGS=(-f "$FIX/features-off.yaml"
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true
  "${API[@]}" --set-json 'monitoring.scraper=[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"monitoring"}}}]')
golden() { # golden <template> [args...]
  local t="$1"; shift
  local file
  file="$GOLDEN/$(echo "$t" | tr / -)"
  if ! "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea "${GOLDEN_ARGS[@]}" "$@" --show-only "templates/$t" > "$TMP/golden.yaml" 2> "$TMP/golden.err"; then
    fail "$t does not render: $(tail -3 "$TMP/golden.err" | tr '\n' ' ')"
    return
  fi
  if [ "${UPDATE_GOLDENS:-0}" = 1 ]; then
    cp "$TMP/golden.yaml" "$file"
    ok "$t: golden written"
  elif cmp -s "$TMP/golden.yaml" "$file"; then
    ok "$t: the same bytes as the golden"
  else
    fail "$t differs from $file:
$(diff "$file" "$TMP/golden.yaml" | head -20)"
  fi
}
golden scheduler/monitoring.yaml
golden llmGateway/monitoring.yaml
golden main/safety-monitoring.yaml
golden main/audit-export-monitoring.yaml --set-string main.env.ELITEA_AUDIT_EXPORT_WEBHOOK_URL=https://siem.example.invalid/events

# ── 7. Two renders, the same bytes ───────────────────────────────────────────
echo "== determinism =="
if render on-again "${API[@]}" "${SCRAPER[@]}"; then
  cmp -s "$TMP/on.yaml" "$TMP/on-again.yaml" && ok "two renders are the same bytes" \
    || fail "two renders differ"
fi

# ── 8. The guard ─────────────────────────────────────────────────────────────
echo "== the guard =="
WANT_MSG="monitoring.enabled is true, networkPolicies.enabled is true and the Prometheus Operator API (monitoring.coreos.com/v1) is served, but no scraper is named"
NO_SCRAPER=(--set-json 'monitoring.scraper=[]' --set-json 'networkPolicies.metricsFrom=[]'
  --set-json 'networkPolicies.main.metricsFrom=[]' --set-json 'egressProxy.networkPolicy.adminFrom=[]')
if "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea "${FULL[@]}" "${API[@]}" "${NO_SCRAPER[@]}" > /dev/null 2> "$TMP/guard.err"; then
  fail "the guard: no scraper with the policies on and the Operator served rendered"
elif grep -qF "$WANT_MSG" "$TMP/guard.err"; then
  ok "the guard refuses the switch on with no scraper"
else
  fail "the guard refused with another message: $(tail -2 "$TMP/guard.err" | tr '\n' ' ')"
fi
# The same shape with a reason not to refuse: each renders.
# Each of the lists that admitted the scraper before the switch counts, and
# a values file with every PodMonitor off is left alone.
ALL_OFF="--set monitoring.enabled=true --set main.safetyAlerts.podMonitor.enabled=false --set main.auditExport.metrics.podMonitor.enabled=false"
for c in scheduler llmGateway deepwiki inventory vector egressProxy worker nats; do
  ALL_OFF="$ALL_OFF --set $c.metrics.podMonitor.enabled=false"
done
ALL_OFF="$ALL_OFF --set sandboxKubernetes.supervisor.metrics.podMonitor.enabled=false"
for args in "--set monitoring.enabled=false" "--set networkPolicies.enabled=false --set networkPolicies.externallyManaged=true" \
    "--set-json networkPolicies.metricsFrom=[{\"podSelector\":{}}]" \
    "--set-json networkPolicies.main.metricsFrom=[{\"podSelector\":{}}]" \
    "--set-json egressProxy.networkPolicy.adminFrom=[{\"podSelector\":{}}]" \
    "$ALL_OFF"; do
  # shellcheck disable=SC2086
  if "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea "${FULL[@]}" "${API[@]}" "${NO_SCRAPER[@]}" $args > /dev/null 2> "$TMP/guard-ok.err"; then
    ok "the guard admits: ${args:0:80}"
  elif grep -qF "$WANT_MSG" "$TMP/guard-ok.err"; then
    fail "the guard refused a render it must admit: $args"
  else
    ok "the guard admits: $args (another check refused it: $(tail -1 "$TMP/guard-ok.err"))"
  fi
done
if "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea "${FULL[@]}" --set-json 'monitoring.scraper=[]' > /dev/null 2> "$TMP/guard-noapi.err"; then
  ok "the guard admits a cluster without the Operator API"
else
  fail "without the Operator API the render failed: $(tail -2 "$TMP/guard-noapi.err" | tr '\n' ' ')"
fi

echo
if [ "$failures" -ne 0 ]; then
  echo "render-monitoring: $failures failure(s)" >&2
  exit 1
fi
echo "render-monitoring: every PodMonitor follows the switch, and the guard refuses a monitor nothing can reach"
