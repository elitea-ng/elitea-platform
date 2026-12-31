#!/usr/bin/env bash
# render-upgrade-start.sh — the start hooks of the upgrade (issue 4982).
#
# Argo CD waits for every object of a wave to be Healthy, and its health script
# for keda.sh/ScaledObject (Argo CD 2.14 to 3.x; the script reports Suspended
# for a ScaledObject that is Ready and carries the Paused condition) calls the
# ScaledObject that the upgrade fence holds with autoscaling.keda.sh/paused-
# replicas "Suspended". A pause that only the PostSync open step lifts holds
# the sync, and the open step never starts. The chart starts the servers in
# the order of the sync instead: one Sync hook for each wave
# (templates/upgrade/start-jobs.yaml). This script checks, on the rendered
# manifests:
#
#   * the hooks, their waves and their Helm weights (after the ScaledObject
#     hook of a first KEDA install, before the open step), in both dialects;
#   * the plan: every Deployment of the release has a start wave, the wave
#     matches its sync wave, and the image the plan names is the image that the
#     Deployment renders (the new version is told by the image);
#   * a model of the sync of Argo CD with the old health rule of a paused
#     ScaledObject: no wave waits for an object that only a later wave
#     releases, and no hook waits for a server of a later wave. The model is
#     run on a chart without the hooks too, and must find the deadlock there;
#   * the places where the upgrade pods run (upgrade.nodeSelector,
#     upgrade.tolerations, upgrade.priorityClassName, falling back to main's).
#
# Usage: deploy/helm/tests/render-upgrade-start.sh
# Needs: helm, python3 (standard library only), yq. No cluster, no network.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="${CHART:-$REPO/deploy/helm/elitea}"
FIX="$REPO/deploy/helm/tests/fixtures"
HELM="${HELM:-helm}"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK:?}"' EXIT

for tool in "$HELM" python3 yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-upgrade-start.sh needs $tool on PATH" >&2; exit 2; }
done

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

render() { # render <name> <args...> -> $WORK/<name>.json (one object per line)
  local name="$1"; shift
  "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" --namespace elitea \
    -f "$FIX/operator-values.yaml" "$@" > "$WORK/$name.yaml" 2> "$WORK/$name.err" \
    || { fail "$name does not render: $(grep -v '^$' "$WORK/$name.err" | head -3 | tr '\n' ' ')"; return 1; }
  yq eval-all -o=json -I=0 'select(. != null)' "$WORK/$name.yaml" > "$WORK/$name.json"
}

KEDA=(--api-versions keda.sh/v1alpha1)

# default: KEDA served by the cluster, the worker, DeepWiki and Inventory scaled by it.
render keda "${KEDA[@]}"
# the first install of a KEDA that this release installs: the ScaledObjects are Helm hooks.
render bundled --set keda.enabled=true
# no worker: no wave 1.
render noworker "${KEDA[@]}" --set worker.enabled=false
# with the hooks removed (the chart as it was): the model must find the deadlock.
cp "$WORK/keda.json" "$WORK/nohooks.json"

python3 - "$WORK" <<'PY'
import json, sys

work = sys.argv[1]
failures = []
checks = 0

def check(cond, msg):
    global checks
    checks += 1
    if not cond:
        failures.append(msg)

def load(name):
    return [json.loads(l) for l in open(f"{work}/{name}.json") if l.strip()]

def ann(d):
    return (d.get("metadata") or {}).get("annotations") or {}

def nm(d):
    return d["metadata"]["name"]

def by(docs, kind, name):
    return next((d for d in docs if d["kind"] == kind and nm(d) == name), None)

def pod_spec(d):
    s = d["spec"]
    if d["kind"] == "CronJob":
        s = s["jobTemplate"]["spec"]
    return s["template"]["spec"]

def env_of(d):
    return {e["name"]: e.get("value") for e in pod_spec(d)["containers"][0].get("env", [])}

def sync_wave(d):
    return int(ann(d).get("argocd.argoproj.io/sync-wave", "0"))

def argo_phase(d):
    """Argo CD maps the Helm hooks to its phases only when it has no hook annotation of its own."""
    a = ann(d)
    if "argocd.argoproj.io/hook" in a:
        return a["argocd.argoproj.io/hook"]
    h = a.get("helm.sh/hook", "")
    if "pre-install" in h or "pre-upgrade" in h:
        return "PreSync"
    if "post-install" in h or "post-upgrade" in h:
        return "PostSync"
    return "Sync"

def is_hook(d):
    a = ann(d)
    return "argocd.argoproj.io/hook" in a or "helm.sh/hook" in a

# What a Deployment needs before it is ready, beyond the stores (earlier waves): the worker is
# ready only when elitea-main runs (templates/worker/deployment.yaml), and the gateway waits for
# elitea-main's answer about the public project. elitea-main is ready on the database and NATS.
NEEDS = {"elitea-worker": ["elitea-main"], "elitea-llm-gateway": ["elitea-main"]}

def simulate(docs, label):
    """Argo CD's sync, as far as it matters here. Returns a list of reasons it never ends.

    gitops-engine pkg/sync/sync_context.go: tasks run phase by phase (PreSync, Sync, PostSync) and
    wave by wave; the objects and the hooks of one (phase, wave) are created together; the next
    wave starts when every task of this one is complete: a resource when it is Healthy (a missing
    health check counts as Healthy), a hook when its Job has completed. Health of a ScaledObject
    is the script of Argo CD 2.14 to 3.2: Suspended while it carries the Paused condition, which
    the pause annotation of the fence causes. Suspended is not Healthy."""
    plan = None
    start = {}
    for d in docs:
        if d["kind"] == "Job" and ann(d).get("argocd.argoproj.io/hook") == "Sync" and "upgrade-start" in nm(d):
            e = env_of(d)
            plan = json.loads(e["ELITEA_UPGRADE_OPEN_WAVES"])
            start[sync_wave(d)] = d
    paused = {}   # the live ScaledObjects are paused: the fence did it before the sync
    for d in docs:
        if d["kind"] == "ScaledObject":
            paused[nm(d)] = True
    problems = []
    tasks = [(argo_phase(d), sync_wave(d), d) for d in docs if d["kind"] != "ServiceAccount" or True]
    sync_tasks = [(w, d) for p, w, d in tasks if p == "Sync"]
    waves = sorted({w for w, _ in sync_tasks})
    started = {}  # Deployment -> True once a completed or running start hook brought it up
    done_waves = set()
    for w in waves:
        # the hooks of this wave run now, together with its objects
        running = [d for ww, d in sync_tasks if ww == w and d["kind"] == "Job" and "upgrade-start" in nm(d)]
        for h in running:
            n = int(h["spec"]["template"]["spec"]["containers"][0]["args"][-1])
            for dep, dw in (plan or {}).items():
                if dw == n:
                    started[dep] = True
            # the hook waits for ITS servers to carry the new version: they are applied in a wave <= n
            for dep, dw in (plan or {}).items():
                if dw == n:
                    dd = by(docs, "Deployment", dep)
                    if dd is not None and sync_wave(dd) > w:
                        problems.append(f"{label}: the start hook of wave {w} waits for {dep}, which is applied in wave {sync_wave(dd)}")
                    for need in NEEDS.get(dep, []):
                        if (plan or {}).get(need, 99) > n:
                            problems.append(f"{label}: {dep} (wave {n}) needs {need}, which starts in wave {(plan or {}).get(need)}")
        for ww, d in sync_tasks:
            if ww != w or d["kind"] != "ScaledObject":
                continue
            target = d["spec"]["scaleTargetRef"]["name"]
            if not started.get(target):
                problems.append(f"{label}: wave {w} waits for the ScaledObject {nm(d)}, which is Suspended, and no start hook of wave {w} or before lifts its pause")
        done_waves.add(w)
    return problems

# ── 1. the hooks, in both dialects, with their waves and weights ──────────
for name in ("keda", "bundled", "noworker"):
    docs = load(name)
    starts = {nm(d): d for d in docs if d["kind"] == "Job" and "upgrade-start" in nm(d)}
    opn = by(docs, "Job", "elitea-main-upgrade-open")
    check(opn is not None, f"{name}: the open Job is not rendered")
    want = ["elitea-main-upgrade-start-0"] + ([] if name == "noworker" else ["elitea-main-upgrade-start-1"])
    check(sorted(starts) == want, f"{name}: the start Jobs are {sorted(starts)}, want {want}")
    keda_hook_weights = [int(ann(d)["helm.sh/hook-weight"]) for d in docs
                         if d["kind"] == "ScaledObject" and "post-install" in ann(d).get("helm.sh/hook", "")]
    for n, d in starts.items():
        w = int(n.rsplit("-", 1)[1])
        a = ann(d)
        check(a.get("helm.sh/hook") == "post-install,post-upgrade", f"{n}: Helm hook is {a.get('helm.sh/hook')}")
        check(a.get("argocd.argoproj.io/hook") == "Sync", f"{n}: Argo CD hook is {a.get('argocd.argoproj.io/hook')}, want Sync: PostSync is after the wave that never ends")
        check(a.get("argocd.argoproj.io/sync-wave") == str(w), f"{n}: sync wave {a.get('argocd.argoproj.io/sync-wave')}, want {w}")
        hw = int(a["helm.sh/hook-weight"])
        check(hw == 15 + w, f"{n}: Helm weight {hw}, want {15 + w}")
        check(opn is not None and hw < int(ann(opn)["helm.sh/hook-weight"]), f"{n}: Helm weight {hw} is not before the open step")
        check(all(k < hw for k in keda_hook_weights), f"{n}: Helm weight {hw} is not after the ScaledObject hook of a first KEDA install {keda_hook_weights}")
        check(a.get("helm.sh/hook-delete-policy") == "before-hook-creation" and a.get("argocd.argoproj.io/hook-delete-policy") == "BeforeHookCreation",
              f"{n}: a Job that stays would block the next run by name")
        check(pod_spec(d)["containers"][0]["args"] == ["upgrade", "start", str(w)], f"{n}: args {pod_spec(d)['containers'][0]['args']}")
        check(pod_spec(d).get("serviceAccountName") == "elitea-main-upgrade", f"{n}: not the upgrade's service account")
        check((d["metadata"]["labels"] or {}).get("elitea.ai/upgrade-exempt") == "true" and
              d["spec"]["template"]["metadata"]["labels"].get("elitea.ai/upgrade-exempt") == "true", f"{n}: the fence would stop it")
    sa = by(docs, "ServiceAccount", "elitea-main-upgrade")
    check(sa is not None and argo_phase(sa) == "PreSync" and sync_wave(sa) < 0, f"{name}: the hook's service account is not a PreSync hook before wave 0")

# ── 2. the plan ──────────────────────────────────────────────────────────
for name in ("keda", "bundled", "noworker"):
    docs = load(name)
    s0 = by(docs, "Job", "elitea-main-upgrade-start-0")
    e = env_of(s0)
    waves = json.loads(e["ELITEA_UPGRADE_OPEN_WAVES"])
    images = json.loads(e["ELITEA_UPGRADE_OPEN_IMAGES"])
    replicas = json.loads(e["ELITEA_UPGRADE_OPEN_REPLICAS"])
    exempt = set(filter(None, e["ELITEA_UPGRADE_EXEMPT"].split(",")))
    check(set(waves) == set(replicas), f"{name}: the plan's waves {sorted(waves)} are not the replica map's {sorted(replicas)}")
    for dep in [d for d in docs if d["kind"] == "Deployment"]:
        n = nm(dep)
        if n in exempt:
            continue
        check(n in waves, f"{name}: Deployment {n} has no start wave")
        if n in waves:
            check(max(0, sync_wave(dep)) == waves[n], f"{name}: {n} is applied in wave {sync_wave(dep)} and started in wave {waves[n]}: the hook of its wave would wait for a Deployment that a later wave applies, or start it before its wave")
        if n in images:
            have = [c["image"] for c in pod_spec(dep)["containers"]]
            check(images[n] in have, f"{name}: the plan says {n} runs {images[n]}, the Deployment renders {have}")
    for n in images:
        check(by(docs, "Deployment", n) is not None, f"{name}: the plan names an image for {n}, which is not rendered")
    for key in ("elitea-main", "elitea-worker" if name != "noworker" else "elitea-main"):
        check(key in images, f"{name}: no image for {key}: the open step could not tell its version")
    check(waves.get("elitea-worker", 1) == 1 and waves["elitea-main"] == 0, f"{name}: the main is wave 0 and the worker wave 1")
    # a Deployment whose pod template differs only by the tag is told apart by it
    other = e["ELITEA_UPGRADE_OPEN_IMAGES"]
    check(":" in images["elitea-main"], f"{name}: the image of elitea-main has no tag")

# ── 3. the sync, with the old health rule of a paused ScaledObject ─────────
docs = load("keda")
sos = [d for d in docs if d["kind"] == "ScaledObject"]
check(len(sos) >= 3, f"keda: expected the ScaledObjects of the worker, DeepWiki and Inventory, got {[nm(d) for d in sos]}")
for problem in simulate(docs, "keda"):
    failures.append(problem); checks += 1
for name in ("bundled", "noworker"):
    for problem in simulate(load(name), name):
        failures.append(problem); checks += 1
# The ScaledObject of a first install of bundled KEDA is a Helm hook: Argo CD maps it to PostSync,
# where the open step ends it; it is not part of the Sync phase.
b = load("bundled")
check(all(argo_phase(d) != "Sync" for d in b if d["kind"] == "ScaledObject"), "bundled: a ScaledObject of a first KEDA install is in the Sync phase")

# The model must find the deadlock on the chart as it was: no start hooks.
nohooks = [d for d in load("nohooks") if not ("upgrade-start" in nm(d))]
found = simulate(nohooks, "nohooks")
check(any("Suspended" in p for p in found), "the model does not see the deadlock that the start hooks remove (a ScaledObject waits and nothing lifts it)")
# ...and a worker that is released in wave 1 while its ScaledObject is waited for in wave 0.
moved = json.loads(json.dumps(load("keda")))
for d in moved:
    if d["kind"] == "ScaledObject" and nm(d) == "elitea-worker":
        d["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"] = "0"
found = simulate(moved, "moved")
check(any("elitea-worker" in p and "Suspended" in p for p in found), "the model does not see a ScaledObject in wave 0 whose pause is lifted in wave 1")

if failures:
    print("\n".join("FAIL: " + f for f in failures), file=sys.stderr)
    sys.exit(1)
print(f"{checks} checks")
PY
rc=$?
if [ "$rc" -eq 0 ]; then pass "start hooks: hooks, waves, weights, plan, and the model of the Argo CD sync"; else fail "start hooks (see above)"; fi

# ── 4. where the upgrade pods run ────────────────────────────────────────
render sched_main "${KEDA[@]}" --set-json 'main.nodeSelector={"pool":"servers"}' --set-json 'main.tolerations=[{"key":"servers","operator":"Exists"}]'
render sched_own "${KEDA[@]}" --set-json 'main.nodeSelector={"pool":"servers"}' --set-json 'main.tolerations=[{"key":"servers","operator":"Exists"}]' \
  --set-json 'upgrade.nodeSelector={"pool":"stable"}' --set-json 'upgrade.tolerations=[{"key":"upgrade","operator":"Exists"}]' --set upgrade.priorityClassName=keep-running
render sched_none "${KEDA[@]}"
python3 - "$WORK" <<'PY' && pass "the upgrade pods take upgrade.nodeSelector, tolerations and priorityClassName, else main's, else nothing" || fail "scheduling of the upgrade pods"
import json, sys
work = sys.argv[1]
def load(n): return [json.loads(l) for l in open(f"{work}/{n}.json") if l.strip()]
def spec(d):
    s = d["spec"]
    if d["kind"] == "CronJob": s = s["jobTemplate"]["spec"]
    return s["template"]["spec"]
NAMES = ["elitea-main-upgrade", "elitea-main-upgrade-start-0", "elitea-main-upgrade-start-1", "elitea-main-upgrade-open", "elitea-main-upgrade-return",
         "elitea-main-upgrade-watchdog", "elitea-main-upgrade-cleanup", "elitea-main-upgrade-open-by-hand"]
def pods(n):
    docs = load(n)
    return {nm: spec(next(d for d in docs if d["kind"] in ("Job", "CronJob") and d["metadata"]["name"] == nm)) for nm in NAMES}
for nm, s in pods("sched_main").items():
    assert s.get("nodeSelector") == {"pool": "servers"}, (nm, s.get("nodeSelector"))
    assert s.get("tolerations") == [{"key": "servers", "operator": "Exists"}], (nm, s.get("tolerations"))
    assert "priorityClassName" not in s, nm
for nm, s in pods("sched_own").items():
    assert s.get("nodeSelector") == {"pool": "stable"}, (nm, s.get("nodeSelector"))
    assert s.get("tolerations") == [{"key": "upgrade", "operator": "Exists"}], (nm, s.get("tolerations"))
    assert s.get("priorityClassName") == "keep-running", nm
for nm, s in pods("sched_none").items():
    assert "nodeSelector" not in s and "tolerations" not in s and "priorityClassName" not in s, nm
# the servers themselves still use main's
docs = load("sched_own")
main = next(d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == "elitea-main")
assert spec(main).get("nodeSelector") == {"pool": "servers"}
PY

# ── 5. upgrade.verifyImages ─────────────────────────────────────────────
render verify_default "${KEDA[@]}"
render verify_off "${KEDA[@]}" --set upgrade.verifyImages=false
python3 - "$WORK" <<'PY' && pass "upgrade.verifyImages: on by default, off with false, in every upgrade workload that starts servers" || fail "upgrade.verifyImages"
import json, sys
work = sys.argv[1]
def load(n): return [json.loads(l) for l in open(f"{work}/{n}.json") if l.strip()]
def env(d):
    s = d["spec"]
    if d["kind"] == "CronJob": s = s["jobTemplate"]["spec"]
    return {e["name"]: e.get("value") for c in s["template"]["spec"]["containers"] for e in c.get("env", [])}
for label, want in (("verify_default", "true"), ("verify_off", "false")):
    seen = 0
    for d in load(label):
        if d["kind"] in ("Job", "CronJob") and d["metadata"]["name"] in ("elitea-main-upgrade-start-0", "elitea-main-upgrade-start-1", "elitea-main-upgrade-open", "elitea-main-upgrade-open-by-hand"):
            seen += 1
            assert env(d).get("ELITEA_UPGRADE_VERIFY_IMAGES") == want, (label, d["metadata"]["name"], env(d).get("ELITEA_UPGRADE_VERIFY_IMAGES"))
    assert seen == 4, (label, seen)
PY
if "$HELM" template elitea "$CHART" -f "$FIX/operator-values.yaml" --api-versions cert-manager.io/v1 --set upgrade.verifyImages=maybe >/dev/null 2>&1; then fail "upgrade.verifyImages=maybe is accepted"; else pass "upgrade.verifyImages takes only a boolean"; fi

# ── 6. the CronJobs of the new manifest ──────────────────────────────────
render renew "${KEDA[@]}" --set worker.runtimeSession.enabled=true --set worker.runtimeSession.renew.enabled=true
python3 - "$WORK" <<'PY' && pass "ELITEA_UPGRADE_OPEN_CRONJOBS lists the rendered CronJobs that are not the upgrade's own" || fail "ELITEA_UPGRADE_OPEN_CRONJOBS"
import json, sys
work = sys.argv[1]
def load(n): return [json.loads(l) for l in open(f"{work}/{n}.json") if l.strip()]
def env(d):
    s = d["spec"]
    if d["kind"] == "CronJob": s = s["jobTemplate"]["spec"]
    return {e["name"]: e.get("value") for c in s["template"]["spec"]["containers"] for e in c.get("env", [])}
for label in ("verify_default", "verify_off", "noworker", "renew"):
    docs = load(label)
    if label == "renew":
        assert any(d["kind"] == "CronJob" and d["metadata"]["name"].endswith("runtime-session-renew") for d in docs)
    own = {d["metadata"]["name"] for d in docs if d["kind"] == "CronJob" and "upgrade" in d["metadata"]["name"]}
    rendered = sorted(d["metadata"]["name"] for d in docs if d["kind"] == "CronJob" and d["metadata"]["name"] not in own)
    for d in docs:
        if d["kind"] in ("Job", "CronJob") and d["metadata"]["name"] in ("elitea-main-upgrade-open", "elitea-main-upgrade-open-by-hand"):
            listed = sorted(json.loads(env(d)["ELITEA_UPGRADE_OPEN_CRONJOBS"]))
            assert listed == rendered, (label, d["metadata"]["name"], listed, rendered)
PY

if [ "$failures" -gt 0 ]; then echo "$failures failure(s)" >&2; exit 1; fi
echo "render-upgrade-start.sh: all checks passed"
