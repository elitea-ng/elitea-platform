#!/usr/bin/env bash
# render-monitoring-example.sh — the reference monitoring values file
# deploy/helm/examples/monitoring-values.yaml (ADR-0058 E8.18, #2456).
#
# Checks:
#   - every key of the file is a key of values.yaml (a map key the chart does
#     not have fails, so the file never documents a setting that does
#     nothing; values.schema.json refuses some at render too); the values of a list or of a free map (labels, annotations,
#     env, exporters) are the operator's own and are not compared;
#   - helm template with operator-values.yaml and the file succeeds where the
#     Prometheus Operator API is served;
#   - it renders a PodMonitor for each component it scrapes (Main's metrics
#     listener, the scheduler, the LLM gateway, the worker, elitea-vector,
#     the NATS exporter; the sandbox supervisor's follows the same switch
#     once sandboxKubernetes is on), each dashboard ConfigMap of
#     files/dashboards/ (the agent runs one included), and every alert of the
#     chart's templates except the opt-in ones (the audit export alerts need
#     main.auditExport, the certificate alert cert-manager's metrics);
#   - the alert rules carry the file's monitoring.alerts.labels;
#   - the collector configuration exports traces to the file's backend;
#   - this script is run by .github/workflows/helm-lint.yml.
#
# Needs helm and python3 with PyYAML. No cluster, no network.
set -euo pipefail
DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
REPO="$(cd "$DIR/.." && pwd)"
CHART="$DIR/helm/elitea"
EXAMPLE="$DIR/helm/examples/monitoring-values.yaml"
OPERATOR="$DIR/helm/tests/fixtures/operator-values.yaml"
HELM_BIN="${HELM:-helm}"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP:?}"' EXIT

fail() { echo "render-monitoring-example: $*" >&2; exit 1; }

grep -q 'render-monitoring-example.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run this script"

if ! "$HELM_BIN" template elitea "$CHART" -n elitea -f "$OPERATOR" -f "$EXAMPLE" \
    --api-versions monitoring.coreos.com/v1 > "$TMP/render.yaml" 2> "$TMP/err"; then
  fail "the chart does not render with the example: $(tail -3 "$TMP/err" | tr '\n' ' ')"
fi

python3 - "$CHART" "$EXAMPLE" "$TMP/render.yaml" <<'PY'
import os, re, sys, yaml

chart, example, render = sys.argv[1:]

def fail(msg):
    sys.exit(f"render-monitoring-example: {msg}")

values = yaml.safe_load(open(os.path.join(chart, "values.yaml")))
ex = yaml.safe_load(open(example))

# Maps whose keys are the operator's own: compared as a whole, not by key.
FREE = {"labels", "annotations", "env", "exporters", "matchLabels"}

def walk(have, want, path):
    for key, value in want.items():
        here = f"{path}.{key}" if path else key
        if not isinstance(have, dict) or key not in have:
            fail(f"{here} is not a key of values.yaml")
        if key in FREE or not isinstance(value, dict):
            continue
        walk(have[key], value, here)

walk(values, ex, "")

docs = [d for d in yaml.safe_load_all(open(render)) if d]
def named(kind):
    return {d["metadata"]["name"] for d in docs if d.get("kind") == kind}

monitors = named("PodMonitor")
for want in ("elitea-scheduler", "elitea-llm-gateway", "elitea-worker", "elitea-vector",
             "elitea-nats"):
    if want not in monitors:
        fail(f"no PodMonitor {want}; rendered {sorted(monitors)}")
if not any(m.startswith("elitea-main") for m in monitors):
    fail(f"no PodMonitor of elitea-main's metrics listener; rendered {sorted(monitors)}")

files = sorted(f[:-5] for f in os.listdir(os.path.join(chart, "files/dashboards")) if f.endswith(".json"))
dashboards = {d["metadata"]["name"] for d in docs
              if d.get("kind") == "ConfigMap" and (d["metadata"].get("labels") or {}).get("grafana_dashboard") == "1"}
if len(dashboards) != len(files):
    fail(f"{len(dashboards)} dashboard ConfigMaps for {len(files)} files: {sorted(dashboards)}")
for d in docs:
    if d.get("kind") == "ConfigMap" and d["metadata"]["name"] in dashboards:
        if (d["metadata"].get("annotations") or {}).get("grafana_folder") != "Elitea":
            fail(f"{d['metadata']['name']}: the folder annotation did not reach it")

OPT_IN = re.compile(r"^EliteaAuditExport|^EliteaCertificateExpiringSoon$")
declared = set()
for root, _, names in os.walk(os.path.join(chart, "templates")):
    for n in names:
        if n.endswith((".yaml", ".tpl")):
            declared |= set(re.findall(r"^\s*- alert:\s*(\S+)\s*$", open(os.path.join(root, n)).read(), re.M))
rendered = set()
for d in docs:
    if d.get("kind") != "PrometheusRule":
        continue
    for g in d["spec"]["groups"]:
        for r in g["rules"]:
            if "alert" in r:
                rendered.add(r["alert"])
missing = sorted(a for a in declared - rendered if not OPT_IN.search(a))
if missing:
    fail(f"the example does not render the alerts {missing}")
if not rendered:
    fail("no alert rendered")
avail = [d for d in docs if d.get("kind") == "PrometheusRule" and d["metadata"]["name"] == "elitea-availability-alerts"]
if not avail or avail[0]["metadata"]["labels"].get("release") != "kube-prometheus-stack":
    fail("monitoring.alerts.labels did not reach elitea-availability-alerts")

collector = [d for d in docs if d.get("kind") == "ConfigMap" and "otel-collector" in d["metadata"]["name"]]
config = "\n".join(str(v) for d in collector for v in (d.get("data") or {}).values())
if "tempo.observability:4317" not in config:
    fail("the collector configuration does not export to the example's backend")

print(f"render-monitoring-example: {len(monitors)} PodMonitors, {len(dashboards)} dashboards, "
      f"{len(rendered)} alerts ({len(declared) - len(rendered)} opt-in left out); every key is the chart's")
PY
echo "render-monitoring-example: passed"
