#!/usr/bin/env bash
# render-dashboards.sh — the Grafana dashboards of templates/monitoring/
# dashboards.yaml (ADR-0058 E8.16a #2454, E8.16b #2689, E8.16c #2690).
#
# Checks:
#   - by default no ConfigMap of that template renders (and the agent runs
#     dashboard stays behind its own key, main.grafanaDashboard);
#   - monitoring.dashboards.enabled=true renders one ConfigMap per file under
#     files/dashboards/ but agent-runs.json, each labelled
#     grafana_dashboard: "1", with one data key whose value equals the file
#     byte for byte;
#   - the five dashboards of ADR-0058 section 11 are all there (platform
#     overview, LLM gateway, workers and sandbox, security signals, NATS and
#     Postgres budgets: E8.16a #2454, E8.16b #2689, E8.16c #2690);
#   - monitoring.dashboards.select.<name>=false leaves that one out, and only
#     that one (and two such keys leave out exactly those two);
#   - monitoring.dashboards.labels and .annotations reach every ConfigMap; a
#     label with a chart label's key renders once, and grafana_dashboard stays
#     "1";
#   - the template does not need the Prometheus Operator API;
#   - two renders are the same bytes;
#   - this script is run by .github/workflows/helm-lint.yml.
#
# Needs helm and python3 with PyYAML. No cluster, no network.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
REPO="$(cd "$DIR/.." && pwd)"
CHART="$DIR/helm/elitea"
HELM_BIN="${HELM:-helm}"
TEMPLATE=templates/monitoring/dashboards.yaml
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP:?}"' EXIT

fail() { echo "render-dashboards: $*" >&2; exit 1; }

grep -q 'render-dashboards.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run this script"

render() { # render <out> <args...>: the template only; an empty render is an empty file
  local out="$1"; shift
  if ! "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea -f "$FEATURES_OFF" \
      --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
      --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
      "$@" > "$TMP/full.yaml" 2> "$TMP/err"; then
    fail "the chart does not render with $*: $(tail -3 "$TMP/err" | tr '\n' ' ')"
  fi
  # --show-only fails on a template that renders nothing: select its
  # documents from the full render instead.
  python3 - "$TMP/full.yaml" "$TEMPLATE" > "$out" <<'PY'
import sys
src = "# Source: elitea/" + sys.argv[2]
docs = open(sys.argv[1]).read().split("\n---\n")
print("\n---\n".join(d for d in docs if src in d), end="")
PY
}

render "$TMP/default.yaml"
render "$TMP/on.yaml" --set monitoring.dashboards.enabled=true \
  --set monitoring.dashboards.labels.release=prom \
  --set 'monitoring.dashboards.labels.app\.kubernetes\.io/name=custom' \
  --set-string monitoring.dashboards.labels.grafana_dashboard=0 \
  --set-string monitoring.dashboards.annotations.grafana_folder=Elitea
render "$TMP/on-again.yaml" --set monitoring.dashboards.enabled=true \
  --set monitoring.dashboards.labels.release=prom \
  --set 'monitoring.dashboards.labels.app\.kubernetes\.io/name=custom' \
  --set-string monitoring.dashboards.labels.grafana_dashboard=0 \
  --set-string monitoring.dashboards.annotations.grafana_folder=Elitea
render "$TMP/plain.yaml" --set monitoring.dashboards.enabled=true
render "$TMP/api.yaml" --set monitoring.dashboards.enabled=true --api-versions monitoring.coreos.com/v1 \
  --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]'
render "$TMP/deselected.yaml" --set monitoring.dashboards.enabled=true --set monitoring.dashboards.select.platform-overview=false
render "$TMP/selected.yaml" --set monitoring.dashboards.enabled=true --set monitoring.dashboards.select.platform-overview=true
render "$TMP/deselected-pair.yaml" --set monitoring.dashboards.enabled=true \
  --set monitoring.dashboards.select.llm-gateway=false --set monitoring.dashboards.select.security-signals=false

cmp -s "$TMP/on.yaml" "$TMP/on-again.yaml" || fail "two renders differ"
[ -s "$TMP/on.yaml" ] || fail "monitoring.dashboards.enabled=true rendered nothing"

python3 - "$TMP" "$CHART/files/dashboards" <<'PY'
import os, sys, yaml

tmp, files = sys.argv[1], sys.argv[2]

def fail(msg):
    sys.exit(f"render-dashboards: {msg}")

def cms(name):
    docs = [d for d in yaml.safe_load_all(open(f"{tmp}/{name}.yaml")) if d]
    for d in docs:
        if d.get("kind") != "ConfigMap":
            fail(f"{name}: the template rendered a {d.get('kind')}")
    return {d["metadata"]["name"]: d for d in docs}

want = sorted(f[:-5] for f in os.listdir(files) if f.endswith(".json") and f != "agent-runs.json")
if not want:
    fail("files/dashboards/ holds no dashboard for this template")
# The five dashboards of ADR-0058 section 11 (E8.16a #2454, E8.16b #2689,
# E8.16c #2690): a file that goes missing fails here, not silently.
for required in ("platform-overview", "llm-gateway", "workers-and-sandbox", "security-signals", "nats-postgres-budgets"):
    if required not in want:
        fail(f"files/dashboards/{required}.json is missing")

if cms("default"):
    fail("the default render has a dashboard ConfigMap: monitoring.dashboards.enabled must default to false")

for case in ("on", "plain", "api", "selected"):
    got = cms(case)
    names = sorted(got)
    if names != [f"elitea-dashboard-{n}" for n in want]:
        fail(f"{case}: want one ConfigMap per dashboard {want}, got {names}")
    for n in want:
        cm = got[f"elitea-dashboard-{n}"]
        labels = cm["metadata"]["labels"]
        if labels.get("grafana_dashboard") != "1":
            fail(f"{case}/{n}: the grafana_dashboard label is {labels.get('grafana_dashboard')!r}, want \"1\"")
        data = cm.get("data") or {}
        if list(data) != [f"elitea-{n}.json"]:
            fail(f"{case}/{n}: want the one data key elitea-{n}.json, got {sorted(data)}")
        raw = open(os.path.join(files, f"{n}.json"), encoding="utf-8").read()
        if data[f"elitea-{n}.json"] != raw:
            fail(f"{case}/{n}: the embedded JSON is not the file's bytes")

on = cms("on")
for n, cm in on.items():
    labels = cm["metadata"]["labels"]
    if labels.get("release") != "prom" or labels.get("app.kubernetes.io/name") != "custom":
        fail(f"{n}: monitoring.dashboards.labels did not reach the ConfigMap: {labels}")
    if (cm["metadata"].get("annotations") or {}).get("grafana_folder") != "Elitea":
        fail(f"{n}: monitoring.dashboards.annotations did not reach the ConfigMap")
raw = open(f"{tmp}/on.yaml").read()
if raw.count("app.kubernetes.io/name:") != len(on):
    fail("a label with a chart label's key renders twice")

left = cms("deselected")
if "elitea-dashboard-platform-overview" in left:
    fail("monitoring.dashboards.select.platform-overview=false still renders it")
if sorted(left) != [f"elitea-dashboard-{n}" for n in want if n != "platform-overview"]:
    fail(f"select left out more than the one dashboard: {sorted(left)}")
pair = cms("deselected-pair")
if sorted(pair) != [f"elitea-dashboard-{n}" for n in want if n not in ("llm-gateway", "security-signals")]:
    fail(f"select.llm-gateway=false and select.security-signals=false: want every other dashboard, got {sorted(pair)}")
print(f"render-dashboards: {len(want)} dashboard(s): {', '.join(want)}")
PY

# The agent runs dashboard keeps its own key: this template never ships it.
if grep -q 'elitea-agent-runs.json' "$TMP/on.yaml"; then
  fail "the agent runs dashboard is shipped by templates/monitoring/dashboards.yaml; it keeps main.grafanaDashboard"
fi
echo "render-dashboards: passed"
