#!/usr/bin/env bash
# render-gke-budget.sh — deploy/helm/elitea/values-gke.yaml renders, and its
# steady-state REQUESTS fit the budget the file header promises: 5 vCPU and
# 10 GiB for the whole release.
#
# Why a test and not the header's arithmetic: the header is prose. A default
# that changes in values.yaml (a sidecar added to a pod, a replica floor
# raised by a guard) changes the real number without touching this file, and
# the cluster then fails to schedule the release on the reserved nodes — a
# pod Pending with "Insufficient cpu", far from the change that caused it.
#
# What is summed, from the RENDERED manifest:
#   * every Deployment and StatefulSet, every app container's requests, times
#     its replicas — or, when an HPA or a KEDA ScaledObject targets it (the
#     replicas field is then omitted), its minReplicas / minReplicaCount;
#   * NOT init containers (Kubernetes takes the larger of init and app, never
#     the sum), NOT hook Jobs or CronJobs (seconds long, never all at once);
#   * the bundled NATS server from nats.container.merge.resources when this
#     branch renders no NATS StatefulSet itself (the values block is the
#     integration contract; once the chart renders the StatefulSet, it is
#     summed like any other and this fallback stops applying).
#   * the PEAK during a rollout: the steady state plus the largest surge one
#     Deployment adds while it rolls (maxSurge pods of it; Deployments roll
#     one at a time under Argo CD's waves and Helm alike). The peak must fit
#     the budget too: a surge pod with no room is Pending, and the rollout
#     stalls on it.
#
# Also asserted: the ExternalSecrets render, gcs is keyless (no storage key
# ExternalSecret, the elitea-main KSA carries its Google service account), and
# objectInit is off.
#
# Usage: deploy/helm/tests/render-gke-budget.sh
# Needs: helm, python3 + PyYAML. No cluster, no network.
set -euo pipefail

cd "$(dirname "$0")/../../.."

chart=deploy/helm/elitea
values="$chart/values-gke.yaml"
# values-gke.yaml holds <...> placeholders, and the chart refuses to render
# while one is left (elitea.validatePlaceholders): add the operator values.
fixture=deploy/helm/tests/fixtures/gke-operator-values.yaml
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

echo "== values-gke.yaml renders"
if ! helm template --api-versions cert-manager.io/v1 elitea "$chart" --namespace elitea -f "$values" -f "$fixture" > "$work/gke.yaml" 2> "$work/err"; then
  cat "$work/err" >&2
  echo "FAIL: values-gke.yaml does not render" >&2
  exit 1
fi
echo "  rendered"

echo "== steady-state requests"
python3 - "$work/gke.yaml" "$values" <<'PY'
import math, sys, yaml

CPU_BUDGET_M, MEM_BUDGET_MI = 5000, 10 * 1024

def cpu_m(v):
    v = str(v)
    return float(v[:-1]) if v.endswith("m") else float(v) * 1000

def mem_mi(v):
    v = str(v)
    for unit, f in (("Ki", 1 / 1024), ("Mi", 1), ("Gi", 1024), ("Ti", 1024 * 1024)):
        if v.endswith(unit):
            return float(v[: -len(unit)]) * f
    return float(v) / (1024 * 1024)

def requests(containers):
    c = m = 0.0
    for x in containers:
        r = (x.get("resources") or {}).get("requests") or {}
        c += cpu_m(r.get("cpu", 0))
        m += mem_mi(r.get("memory", 0))
    return c, m

docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
values = yaml.safe_load(open(sys.argv[2]))
problems = []

hpa_min = {(d["spec"]["scaleTargetRef"]["kind"], d["spec"]["scaleTargetRef"]["name"]): d["spec"].get("minReplicas", 1)
           for d in docs if d["kind"] == "HorizontalPodAutoscaler"}
# A KEDA ScaledObject owns its target the same way (its scaleTargetRef kind
# defaults to Deployment): count its minReplicaCount.
hpa_min.update({(d["spec"]["scaleTargetRef"].get("kind", "Deployment"), d["spec"]["scaleTargetRef"]["name"]): d["spec"].get("minReplicaCount", 0)
                for d in docs if d["kind"] == "ScaledObject"})
rows, worker, surges = [], None, []
for d in docs:
    if d["kind"] not in ("Deployment", "StatefulSet"):
        continue
    name = d["metadata"]["name"]
    replicas = hpa_min.get((d["kind"], name), d["spec"].get("replicas", 1))
    c, m = requests(d["spec"]["template"]["spec"]["containers"])
    rows.append((name, replicas, c, m))
    if name.endswith("-worker"):
        worker = (c, m)
    strat = d["spec"].get("strategy") or {}
    if d["kind"] == "Deployment" and strat.get("type", "RollingUpdate") == "RollingUpdate":
        ms = (strat.get("rollingUpdate") or {}).get("maxSurge", "25%")
        n = math.ceil(replicas * int(ms[:-1]) / 100) if isinstance(ms, str) and ms.endswith("%") else int(ms)
        if n:
            surges.append((name, n * c, n * m))

if not any("nats" in r[0] for r in rows):
    res = (((values.get("nats") or {}).get("container") or {}).get("merge") or {}).get("resources") or {}
    if not res.get("requests"):
        problems.append("no NATS StatefulSet rendered and no nats.container.merge.resources.requests to count")
    else:
        c, m = requests([{"resources": res}])
        rows.append(("nats (values: nats.container.merge.resources)", 1, c, m))

total_c = sum(r * c for _, r, c, _ in rows)
total_m = sum(r * m for _, r, _, m in rows)
for name, r, c, m in sorted(rows):
    print(f"  {name:48} x{r}  {c * r:7.0f}m  {m * r:7.0f}Mi")
print(f"  {'STEADY STATE':48}     {total_c:7.0f}m  {total_m:7.0f}Mi")
if not worker:
    problems.append("no worker Deployment rendered")
peak = max(surges, key=lambda x: (x[1] / CPU_BUDGET_M + x[2] / MEM_BUDGET_MI), default=("none", 0, 0))
peak_c = total_c + max((x[1] for x in surges), default=0)
peak_m = total_m + max((x[2] for x in surges), default=0)
print(f"  {'PEAK DURING A ROLLOUT (largest surge: ' + peak[0] + ')':48}     {peak_c:7.0f}m  {peak_m:7.0f}Mi")
if peak_c > CPU_BUDGET_M:
    problems.append(f"rollout peak CPU requests {peak_c:.0f}m exceed {CPU_BUDGET_M}m; give the largest surger maxSurge 0 / maxUnavailable 1")
if peak_m > MEM_BUDGET_MI:
    problems.append(f"rollout peak memory requests {peak_m:.0f}Mi exceed {MEM_BUDGET_MI}Mi; give the largest surger maxSurge 0 / maxUnavailable 1")

if total_c > CPU_BUDGET_M:
    problems.append(f"steady-state CPU requests {total_c:.0f}m exceed {CPU_BUDGET_M}m")
if total_m > MEM_BUDGET_MI:
    problems.append(f"steady-state memory requests {total_m:.0f}Mi exceed {MEM_BUDGET_MI}Mi")

# Keyless GCS and the secret source.
kinds = {}
for d in docs:
    kinds.setdefault(d["kind"], {})[d["metadata"]["name"]] = d
ext = kinds.get("ExternalSecret", {})
if "elitea-main-db" not in ext:
    problems.append("no ExternalSecret for the Cloud SQL DSN (elitea-main-db)")
if "elitea-main-storage-secrets" in ext:
    problems.append("gcs is keyless, yet a storage-key ExternalSecret rendered")
sa = kinds.get("ServiceAccount", {}).get("elitea-main") or {}
if not ((sa.get("metadata") or {}).get("annotations") or {}).get("iam.gke.io/gcp-service-account"):
    problems.append("the elitea-main KSA has no iam.gke.io/gcp-service-account annotation")
if any(n.endswith("object-init") for n in kinds.get("Job", {})):
    problems.append("objectInit rendered on gcs")

for p in problems:
    print("FAIL: " + p, file=sys.stderr)
sys.exit(1 if problems else 0)
PY

echo "== web sizing for GKE (estimates until the S0 load test, #4909)"
python3 - "$work/gke.yaml" <<'PY'
import sys, yaml

def cpu_m(v):
    v = str(v)
    return float(v[:-1]) if v.endswith("m") else float(v) * 1000

def mem_mi(v):
    v = str(v)
    for unit, f in (("Ki", 1 / 1024), ("Mi", 1), ("Gi", 1024)):
        if v.endswith(unit):
            return float(v[: -len(unit)]) * f
    return float(v) / (1024 * 1024)

# The floor the estimates stand on: the web container asks for at least this,
# so the HPA's CPU target is computed on a request somebody chose, not on a
# raised one.
WEB_CPU_FLOOR_M, WEB_MEM_FLOOR_MI = 200, 128
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
by = {(d["kind"], d["metadata"]["name"]): d for d in docs}
problems = []
web = by.get(("Deployment", "elitea-web"))
hpa = by.get(("HorizontalPodAutoscaler", "elitea-web"))
if not web or not hpa:
    problems.append("no elitea-web Deployment or HPA rendered")
else:
    c = web["spec"]["template"]["spec"]["containers"][0]
    r = c["resources"]
    if cpu_m(r["requests"]["cpu"]) < WEB_CPU_FLOOR_M:
        problems.append(f"web CPU request {r['requests']['cpu']} is under {WEB_CPU_FLOOR_M}m")
    if mem_mi(r["requests"]["memory"]) < WEB_MEM_FLOOR_MI:
        problems.append(f"web memory request {r['requests']['memory']} is under {WEB_MEM_FLOOR_MI}Mi")
    if cpu_m(r["limits"]["cpu"]) < cpu_m(r["requests"]["cpu"]) or mem_mi(r["limits"]["memory"]) < mem_mi(r["requests"]["memory"]):
        problems.append("a web limit is under its request")
    if (hpa["spec"]["minReplicas"], hpa["spec"]["maxReplicas"]) != (4, 12):
        problems.append(f"web HPA is {hpa['spec']['minReplicas']}..{hpa['spec']['maxReplicas']}, expected 4..12")
    if not hpa["spec"].get("behavior", {}).get("scaleDown"):
        problems.append("the web HPA has no behavior.scaleDown")
    if c["readinessProbe"].get("timeoutSeconds") != 3:
        problems.append("the web readiness probe has no timeoutSeconds 3")
    if c["livenessProbe"].get("timeoutSeconds") != 3:
        problems.append("the web liveness probe has no timeoutSeconds 3")
    pre = " ".join(c["lifecycle"]["preStop"]["exec"]["command"])
    if "sleep 10" not in pre:
        problems.append(f"the web preStop does not sleep 10 seconds: {pre}")
    if web["spec"]["template"]["spec"]["terminationGracePeriodSeconds"] <= 10:
        problems.append("the web grace period is not above its preStop sleep")
for p in problems:
    print("FAIL: " + p, file=sys.stderr)
sys.exit(1 if problems else 0)
PY
echo "  web asks for at least 200m / 128Mi; HPA 4..12 with behavior; readiness and liveness 3 s; preStop 10 s"

echo "== the chart's own web values are unchanged (values-gke.yaml without its web block)"
# The bare chart cannot render without the operator's values, so the same
# values and fixture are used with the `web:` block of values-gke.yaml removed.
python3 - "$values" "$work/no-web.yaml" <<'PY'
import sys, yaml
v = yaml.safe_load(open(sys.argv[1]))
v.pop("web", None)
yaml.safe_dump(v, open(sys.argv[2], "w"))
PY
helm template --api-versions cert-manager.io/v1 elitea "$chart" --namespace elitea -f "$work/no-web.yaml" -f "$fixture" > "$work/default.yaml" 2> "$work/default.err" || { cat "$work/default.err" >&2; echo "FAIL: the chart does not render without the web block" >&2; exit 1; }
python3 - "$work/default.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
by = {(d["kind"], d["metadata"]["name"]): d for d in docs}
web = by[("Deployment", "elitea-web")]["spec"]["template"]["spec"]["containers"][0]
hpa = by[("HorizontalPodAutoscaler", "elitea-web")]["spec"]
problems = []
if web["resources"] != {"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"cpu": "200m", "memory": "128Mi"}}:
    problems.append(f"the default web resources changed: {web['resources']}")
if "timeoutSeconds" in web["readinessProbe"]:
    problems.append("the default web readiness probe has a timeoutSeconds")
if "timeoutSeconds" in web["livenessProbe"]:
    problems.append("the default web liveness probe has a timeoutSeconds")
if web["readinessProbe"]["httpGet"]["path"] != "/app/index.html":
    problems.append("the default web readiness path changed")
if (hpa["minReplicas"], hpa["maxReplicas"]) != (2, 6) or "behavior" in hpa:
    problems.append(f"the default web HPA changed: {hpa}")
if web["lifecycle"]["preStop"]["exec"]["command"] != ["/bin/sh", "-c", "sleep 5 && nginx -s quit"]:
    problems.append("the default web preStop changed")
for p in problems:
    print("FAIL: " + p, file=sys.stderr)
sys.exit(1 if problems else 0)
PY
echo "  unchanged"

echo "== GCS guards"
refuse() {
  local description="$1" fragment="$2" out
  shift 2
  if out="$(helm template --api-versions cert-manager.io/v1 elitea "$chart" --namespace elitea -f "$values" -f "$fixture" "$@" 2>&1)"; then
    echo "FAIL: $description: rendered, expected a refusal" >&2; exit 1
  elif ! grep -qF -- "$fragment" <<<"$out"; then
    echo "FAIL: $description: refused for the wrong reason: $(tail -1 <<<"$out")" >&2; exit 1
  fi
  echo "  refused: $description"
}
refuse "gcs with no Google service account on the elitea-main KSA" "reach the bucket as the NODE's service account" \
  --set main.serviceAccount.annotations=null
refuse "objectInit on gcs" "objectInit creates S3-compatible buckets only" --set objectInit.enabled=true
if helm template --api-versions cert-manager.io/v1 elitea "$chart" --namespace elitea -f "$values" -f "$fixture" --set main.serviceAccount.annotations=null \
    --set main.env.GCS_ENDPOINT=http://gcs-emulator:4443 >/dev/null 2>&1; then
  echo "  an emulator (GCS_ENDPOINT) needs no Google service account"
else
  echo "FAIL: gcs with GCS_ENDPOINT set was refused" >&2; exit 1
fi

echo "== no container requests below the GKE Autopilot minimum"
# Autopilot raises a request under 50m CPU / 52Mi memory, and Argo CD then
# shows the workload OutOfSync for ever (#1460). Two checks:
#   1. the rendered values-gke.yaml: every container of every workload (init
#      containers, hook Jobs and CronJobs included);
#   2. the templates the GKE render does not reach (the sandbox supervisor and
#      image warm-up, which need their own values): any LITERAL request in a
#      template under the floor.
python3 - "$work/gke.yaml" "$chart/templates" <<'PY'
import pathlib, re, sys, yaml

def cpu_m(v):
    v = str(v)
    return float(v[:-1]) if v.endswith("m") else float(v) * 1000

def mem_mi(v):
    v = str(v)
    for unit, f in (("Ki", 1 / 1024), ("Mi", 1), ("Gi", 1024), ("Ti", 1024 * 1024)):
        if v.endswith(unit):
            return float(v[: -len(unit)]) * f
    return float(v) / (1024 * 1024)

bad = []
for d in yaml.safe_load_all(open(sys.argv[1])):
    if not d: continue
    k = d.get("kind")
    if k in ("Deployment", "StatefulSet", "DaemonSet", "Job"): spec = d["spec"]["template"]["spec"]
    elif k == "CronJob": spec = d["spec"]["jobTemplate"]["spec"]["template"]["spec"]
    else: continue
    for c in (spec.get("containers") or []) + (spec.get("initContainers") or []):
        r = (c.get("resources") or {}).get("requests") or {}
        if "cpu" not in r or "memory" not in r or cpu_m(r["cpu"]) < 50 or mem_mi(r["memory"]) < 52:
            bad.append("%s/%s container %s: requests %s" % (k, d["metadata"]["name"], c["name"], r or "none"))

lit = re.compile(r"requests:\s*\{?\s*(?:\n\s*)?cpu:\s*\"?([0-9.]+m?)\"?[,\s]+(?:\n\s*)?memory:\s*\"?([0-9.]+[KMGT]i?)\"?")
for f in sorted(pathlib.Path(sys.argv[2]).rglob("*.yaml")):
    for m in lit.finditer(f.read_text()):
        if cpu_m(m.group(1)) < 50 or mem_mi(m.group(2)) < 52:
            bad.append("%s: literal requests cpu %s memory %s" % (f, m.group(1), m.group(2)))
if bad:
    print("FAIL: below the Autopilot minimum (50m CPU, 52Mi memory):\n  " + "\n  ".join(bad), file=sys.stderr)
    sys.exit(1)
print("  every rendered container and every literal template request is at least 50m / 52Mi")
PY

echo "render-gke-budget: OK"
