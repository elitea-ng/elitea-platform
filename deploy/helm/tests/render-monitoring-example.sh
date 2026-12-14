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
#   - it renders a PodMonitor for each component of the guide's table (Main's
#     metrics listener, the scheduler, the LLM gateway, the worker,
#     elitea-vector, DeepWiki, Inventory, the NATS exporter; the sandbox
#     supervisor, the egress proxy and the audit export's monitor in a second
#     render that turns those opt-in parts on), each dashboard ConfigMap of
#     files/dashboards/ (the agent runs one included), and every alert of the
#     chart's templates except the opt-in ones (the audit export alerts need
#     main.auditExport, the sandbox supervisor's alert sandboxKubernetes, the
#     certificate alert cert-manager's metrics);
#   - the DeepWiki and Inventory PodMonitors scrape both the host's admin
#     port and the engine sidecar's engine-metrics port at /metrics, each
#     once, ports their pods declare (#3649);
#   - every rendered PodMonitor and PrometheusRule carries the file's
#     selector label (release: kube-prometheus-stack), so a default
#     kube-prometheus-stack selects all of them;
#   - with sandboxKubernetes on, the supervisor's PodMonitor and its alert
#     render and carry the label too; with main.auditExport on, its PodMonitor, its
#     rule and the four audit export alerts do;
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
EGRESS="$DIR/helm/tests/fixtures/egress-proxy-values.yaml"
HELM_BIN="${HELM:-helm}"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP:?}"' EXIT

fail() { echo "render-monitoring-example: $*" >&2; exit 1; }

grep -q 'render-monitoring-example.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run this script"

render() { # render <out> <extra args...>
  local out="$1"; shift
  if ! "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea -f "$OPERATOR" -f "$EXAMPLE" \
      --api-versions monitoring.coreos.com/v1 "$@" > "$out" 2> "$TMP/err"; then
    fail "the chart does not render with the example $*: $(tail -3 "$TMP/err" | tr '\n' ' ')"
  fi
}
render "$TMP/render.yaml"
# The opt-in parts the example labels: the sandbox supervisor and the audit
# export (with one sink), each on top of the example.
render "$TMP/optin.yaml" -f "$EGRESS" --set egressProxy.audit.enabled=false \
  --set sandboxKubernetes.enabled=true \
  --set sandboxKubernetes.executionNamespace=code-execution \
  --set sandboxKubernetes.supervisor.enabled=true \
  --set sandboxKubernetes.supervisor.materialSecret=sandbox-material \
  --set 'sandboxKubernetes.supervisor.profiles[0].file=deno.json' \
  --set 'sandboxKubernetes.supervisor.profiles[0].port=9446' \
  --set sandboxKubernetes.supervisor.image=registry/supervisor@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa \
  --set main.auditExport.enabled=true \
  --set-string 'main.auditExport.sinks[0].name=siem' \
  --set-string 'main.auditExport.sinks[0].type=webhook' \
  --set-string 'main.auditExport.sinks[0].url=https://siem.example.invalid/ingest'

python3 - "$CHART" "$EXAMPLE" "$TMP/render.yaml" "$TMP/optin.yaml" <<'PY'
import os, re, sys, yaml

chart, example, render, optin = sys.argv[1:]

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
             "elitea-deepwiki", "elitea-inventory", "elitea-nats"):
    if want not in monitors:
        fail(f"no PodMonitor {want}; rendered {sorted(monitors)}")
for want in ("elitea-deepwiki", "elitea-inventory"):
    pm = next(d for d in docs if d.get("kind") == "PodMonitor" and d["metadata"]["name"] == want)
    eps = [(e["port"], e["path"]) for e in pm["spec"]["podMetricsEndpoints"]]
    if eps != [("admin", "/metrics"), ("engine-metrics", "/metrics")]:
        fail(f"{want}: PodMonitor endpoints {eps}, want admin and engine-metrics at /metrics")
    dep = next(d for d in docs if d.get("kind") == "Deployment" and d["metadata"]["name"] == want)
    sel = pm["spec"]["selector"]["matchLabels"]
    labels = dep["spec"]["template"]["metadata"].get("labels") or {}
    if not all(labels.get(k) == v for k, v in sel.items()):
        fail(f"{want}: the PodMonitor selector {sel} does not match the pods {labels}")
    pod = dep["spec"]["template"]["spec"]
    declared = {p["name"] for c in pod["containers"] + (pod.get("initContainers") or []) for p in c.get("ports") or []}
    if not {"admin", "engine-metrics"} <= declared:
        fail(f"{want}: the pods do not declare admin and engine-metrics: {sorted(declared)}")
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

SANDBOX_ALERTS = ("EliteaSandboxMaterialPreparationFailing",)
OPT_IN = re.compile(r"^EliteaAuditExport|^EliteaCertificateExpiringSoon$|^EliteaSandboxMaterialPreparationFailing$")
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
def unlabelled(objs):
    return sorted(f"{d['kind']}/{d['metadata']['name']}" for d in objs
                  if d.get("kind") in ("PodMonitor", "PrometheusRule")
                  and (d["metadata"].get("labels") or {}).get("release") != "kube-prometheus-stack")
if unlabelled(docs):
    fail(f"objects a default kube-prometheus-stack would not select: {unlabelled(docs)}")

extra = [d for d in yaml.safe_load_all(open(optin)) if d]
if unlabelled(extra):
    fail(f"with the opt-in parts on, unlabelled: {unlabelled(extra)}")
extra_monitors = {d["metadata"]["name"] for d in extra if d.get("kind") == "PodMonitor"}
for want in ("elitea-sandbox-supervisor", "elitea-egress-proxy", "elitea-main-audit-export"):
    if want not in extra_monitors:
        fail(f"the opt-in render has no PodMonitor {want}; rendered {sorted(extra_monitors)}")
extra_alerts = {r["alert"] for d in extra if d.get("kind") == "PrometheusRule"
                for g in d["spec"]["groups"] for r in g["rules"] if "alert" in r}
audit = sorted(a for a in declared if a.startswith("EliteaAuditExport"))
if not audit or not set(audit) <= extra_alerts:
    fail(f"main.auditExport on: want the alerts {audit}, got {sorted(extra_alerts & set(audit))}")
for want in SANDBOX_ALERTS:
    if want not in declared:
        fail(f"the chart no longer declares {want}; update SANDBOX_ALERTS")
    if want not in extra_alerts:
        fail(f"sandboxKubernetes on: the alert {want} does not render")

collector = [d for d in docs if d.get("kind") == "ConfigMap" and "otel-collector" in d["metadata"]["name"]]
config = "\n".join(str(v) for d in collector for v in (d.get("data") or {}).values())
if "tempo.observability:4317" not in config:
    fail("the collector configuration does not export to the example's backend")

print(f"render-monitoring-example: {len(monitors)} PodMonitors, {len(dashboards)} dashboards, "
      f"{len(rendered)} alerts ({len(declared) - len(rendered)} opt-in left out); every key is the chart's")
PY
echo "render-monitoring-example: passed"
