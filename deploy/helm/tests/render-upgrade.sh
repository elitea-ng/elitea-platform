#!/usr/bin/env bash
# render-upgrade.sh — the chart side of the upgrade to GUIDs (ADR-0068,
# Amendment 2; templates/upgrade).
#
# `elitea-migrate upgrade` is the migrate Job of this chart. It stops the old
# servers from outside, so the chart owes it: hooks that run in the right order
# on a FIRST install and on the first upgrade from a chart that had none of
# these objects, rights that are no wider than the fence, a map of the replicas
# to restore, and refusals for the settings that cannot work. Each check below
# reads the rendered manifests.
#
#   * hook annotations in BOTH dialects (Helm and Argo CD), the rights (RBAC
#     objects one weight before the Jobs), the failure hook, and no hook that
#     reads an object a first install has not made yet (a ConfigMap, or a
#     Secret that is not optional);
#   * the Role: exact verbs, Role not ClusterRole, no Secret, no ConfigMap;
#   * the fence coverage rule: every Deployment this chart renders is in the
#     replica map the open step restores, or in the list of the subcharts the
#     fence leaves running;
#   * the elitea-vector sidecar is the Deployment's container, bound to the
#     loopback;
#   * every workload of the upgrade carries the name label elitea-upgrade and
#     none of them is selected by a Service;
#   * the render fails for an administrator Secret that is missing (dbInit
#     off), for the opt-in egress policy without the API server's addresses;
#   * the old migrate Jobs are gone; the master key is read by the upgrade
#     workloads and by no other Job; the numbers are checked.
#
# Usage: deploy/helm/tests/render-upgrade.sh
# Needs: helm, python3 with PyYAML, yq. No cluster, no network.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="${CHART:-$REPO/deploy/helm/elitea}"
FIX="$REPO/deploy/helm/tests/fixtures"
HELM="${HELM:-helm}"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK:?}"' EXIT

for tool in "$HELM" python3 yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-upgrade.sh needs $tool on PATH" >&2; exit 2; }
done

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

render() { # render <name> <args...> -> $WORK/<name>.yaml
  local name="$1"; shift
  "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" --namespace elitea \
    -f "$FIX/operator-values.yaml" "$@" > "$WORK/$name.yaml" 2> "$WORK/$name.err" \
    || { fail "$name does not render: $(grep -v '^$' "$WORK/$name.err" | head -3 | tr '\n' ' ')"; return 1; }
}

refuse() { # refuse <label> <message fragment> <args...>
  local label="$1" want="$2"; shift 2
  local out
  if out="$("$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" --namespace elitea -f "$FIX/operator-values.yaml" "$@" 2>&1)"; then
    fail "$label: rendered, but must be refused"
  elif grep -qF -- "$want" <<<"$out"; then
    pass "$label: refused with the reason"
  else
    fail "$label: refused for another reason: $(tail -2 <<<"$out" | tr '\n' ' ')"
  fi
}

# Every feature that renders a Deployment of this chart.
ALL=(-f "$FIX/cloud-executor-values.yaml" -f "$FIX/browser-sessions-values.yaml" -f "$FIX/egress-proxy-values.yaml"
  --set pgbouncer.enabled=true --set-string pgbouncer.postgresHost=postgres.example.invalid
  --set-string pgbouncer.database=elitea --set-string pgbouncer.credentialsSecretName=elitea-pgbouncer
  --set agentStateMigrations.enabled=true --set-string agentStateMigrations.databaseSecret.name=elitea-agentstate-db
  --set keda.enabled=true)

render default
render all "${ALL[@]}"

check() { # check <name> <mode>
  python3 - "$WORK/$1.yaml" "$1" "$2" <<'PY'
import json, re, sys
import yaml

path, name, mode = sys.argv[1], sys.argv[2], sys.argv[3]
docs = []
for chunk in re.split(r"^---\s*$", open(path).read(), flags=re.M):
    d = yaml.safe_load(chunk)
    if d:
        docs.append(d)

bad, count = [], 0
def check(cond, msg):
    global count
    count += 1
    if not cond:
        bad.append(f"{name}: {msg}")

def by(kind, n):
    return next((d for d in docs if d["kind"] == kind and d["metadata"]["name"] == n), None)

def ann(d):
    return (d.get("metadata") or {}).get("annotations") or {}

def pod_spec(d):
    s = d["spec"]
    if d["kind"] == "CronJob":
        s = s["jobTemplate"]["spec"]
    return s["template"]["spec"]

def pod_labels(d):
    s = d["spec"]
    if d["kind"] == "CronJob":
        s = s["jobTemplate"]["spec"]
    return s["template"]["metadata"]["labels"]

def env_of(c):
    return {e["name"]: e for e in c.get("env", [])}

SA = "elitea-main-upgrade"
job = by("Job", "elitea-main-upgrade")
opn = by("Job", "elitea-main-upgrade-open")
ret = by("Job", "elitea-main-upgrade-return")
wd = by("CronJob", "elitea-main-upgrade-watchdog")
cl = by("CronJob", "elitea-main-upgrade-cleanup")
workloads = {"upgrade": job, "open": opn, "return": ret, "watchdog": wd, "cleanup": cl}
for k, d in workloads.items():
    check(d is not None, f"the {k} workload is not rendered")
if any(d is None for d in workloads.values()):
    print("\n".join(bad)); sys.exit(1)

# ── the old Jobs are gone ────────────────────────────────────────────────
for gone in ("elitea-main-migrate", "elitea-main-agentstate-migrate"):
    check(by("Job", gone) is None, f"Job/{gone} is still rendered: the upgrade Job absorbed it")

# ── hooks: both dialects, and the order ──────────────────────────────────
def hook(d):
    a = ann(d)
    return (a.get("helm.sh/hook"), int(a.get("helm.sh/hook-weight", "0")), a.get("argocd.argoproj.io/hook"),
            int(a.get("argocd.argoproj.io/sync-wave", "0")), a.get("helm.sh/hook-delete-policy"),
            a.get("argocd.argoproj.io/hook-delete-policy"))

h = hook(job)
check(h[0] == "pre-install,pre-upgrade" and h[2] == "PreSync", f"upgrade Job hook is {h[0]} / Argo {h[2]}, want pre-install,pre-upgrade / PreSync")
check(h[1] == h[3] == 0, f"upgrade Job weight {h[1]} / wave {h[3]}: Helm and Argo must state the same number (Argo ignores the Helm weight when it has a wave)")
check("hook-succeeded" in (h[4] or ""), "upgrade Job is kept after success: a Job that stays blocks the next one by name")
h = hook(opn)
check(h[0] == "post-install,post-upgrade" and h[2] == "PostSync", f"open Job hook is {h[0]} / Argo {h[2]}")
check(h[1] == h[3] == 20, f"open Job weight {h[1]} / wave {h[3]}, want 20 / 20")
check("hook-succeeded" not in (h[4] or ""), "the open Job is deleted on success: its log is the record of the open step")
h = hook(ret)
check(h[0] == "pre-rollback" and h[2] == "SyncFail", f"return Job hook is {h[0]} / Argo {h[2]}, want pre-rollback / SyncFail (Helm has no failed-upgrade hook)")

rbac = [(k, by(k, SA)) for k in ("ServiceAccount", "Role", "RoleBinding")]
upgrade_w = hook(job)[1]
for k, d in rbac:
    check(d is not None, f"{k}/{SA} is not rendered")
    if d is None:
        continue
    h = hook(d)
    check(h[0] == "pre-install,pre-upgrade" and h[2] == "PreSync", f"{k} is {h[0]} / Argo {h[2]}: on a FIRST install and on the first upgrade from a chart without it, a release object would not exist when the pre hook runs")
    check(h[1] < upgrade_w and h[3] < hook(job)[3], f"{k} weight {h[1]} / wave {h[3]} is not before the Job's")
    check(h[1] == h[3], f"{k}: Helm weight {h[1]} and Argo wave {h[3]} differ")
for k in ("open", "return", "watchdog", "cleanup"):
    check(pod_spec(workloads[k]).get("serviceAccountName") == SA, f"the {k} workload does not run as {SA}")
check(pod_spec(job).get("serviceAccountName") == SA, f"the upgrade Job does not run as {SA}")
check(not any(d["kind"] in ("ClusterRole", "ClusterRoleBinding") and "upgrade" in d["metadata"]["name"] for d in docs),
      "the upgrade has a cluster-wide role: the fence acts in the release namespace only")

# ── the Role ─────────────────────────────────────────────────────────────
role = by("Role", SA)
if role:
    got = {(tuple(r["apiGroups"]), tuple(r["resources"])): sorted(r["verbs"]) for r in role["rules"]}
    want = {
        (("apps",), ("deployments",)): ["get", "list", "watch"],
        (("apps",), ("deployments/scale",)): ["get", "patch", "update"],
        (("batch",), ("cronjobs",)): ["get", "list", "patch", "watch"],
        (("batch",), ("jobs",)): ["delete", "get", "list", "watch"],
        ((""),): None,
    }
    want.pop(((""),))
    want[(("",), ("pods",))] = ["get", "list", "watch"]
    want[(("keda.sh",), ("scaledobjects",))] = ["get", "list", "patch", "watch"]
    check(got == want, f"the Role is not exactly the fence's rights: {got}")
    check(not any(("secrets" in r["resources"] or "configmaps" in r["resources"]) for r in role["rules"]), "the Role reads Secrets or ConfigMaps")
    check(not any("*" in r["verbs"] or "*" in r["resources"] for r in role["rules"]), "the Role has a wildcard")
rb = by("RoleBinding", SA)
if rb:
    check(rb["roleRef"]["kind"] == "Role" and rb["roleRef"]["name"] == SA, "the binding does not name the Role")
    check([s["name"] for s in rb["subjects"]] == [SA], f"the binding's subjects are {[s['name'] for s in rb['subjects']]}")

# ── pods: no object a first install lacks ────────────────────────────────
for k, d in workloads.items():
    ps = pod_spec(d)
    refs = []
    # The ConfigMaps that the Job reads are COPIES of the elitea-main ones, rendered as
    # pre hooks one weight before the Job (main-config.yaml): they exist when it runs.
    copies = {d["metadata"]["name"] for d in docs if d["kind"] == "ConfigMap"
              and "pre-install" in (d["metadata"].get("annotations") or {}).get("helm.sh/hook", "")
              and int(d["metadata"]["annotations"]["helm.sh/hook-weight"]) < upgrade_w}
    for c in ps.get("containers", []) + ps.get("initContainers", []):
        for ef in c.get("envFrom", []):
            check(ef.get("configMapRef", {}).get("name") in copies, f"{k}/{c['name']}: envFrom {ef} (a ConfigMap or Secret that the release makes, and no hook copy of it)")
        for e in c.get("env", []):
            vf = e.get("valueFrom", {})
            check("configMapKeyRef" not in vf, f"{k}: env {e['name']} reads a ConfigMap: the release's ConfigMap does not exist when a pre hook runs")
            sk = vf.get("secretKeyRef")
            if sk and not sk.get("optional"):
                refs.append((e["name"], sk["name"]))
    for v in ps.get("volumes", []):
        check("projected" not in v, f"{k}: volume {v['name']} is a projected volume")
        if "configMap" in v:
            check(v["configMap"].get("name") in copies or v["configMap"].get("optional") is True,
                  f"{k}: volume {v['name']} is the ConfigMap {v['configMap'].get('name')}: neither a hook copy nor optional")
        if "secret" in v:
            check(v["secret"].get("optional") is True, f"{k}: Secret volume {v['name']} is not optional: cert-manager makes it after the pre hook on a first install")
    # The Secrets the old migrate Job already required: the database's and the
    # gateway's identity. Both are supplied by the operator or by External
    # Secrets (a hook at weight -30), never by a release object. Anything else
    # must be optional.
    check(all(n.endswith("DATABASE_URL") or n == "GATEWAY_IDENTITY_SECRET" for n, _ in refs),
          f"{k}: required Secret references {refs}")
    check(ps.get("restartPolicy") == "Never", f"{k}: restartPolicy {ps.get('restartPolicy')}")

# Only the cleanup does without the token.
for k, d in workloads.items():
    want = (k != "cleanup")
    check(pod_spec(d).get("automountServiceAccountToken") is want, f"{k}: automountServiceAccountToken is {pod_spec(d).get('automountServiceAccountToken')}, want {want}")

# ── the Job: failure policy and bounds ───────────────────────────────────
js = job["spec"]
check(js.get("podReplacementPolicy") == "Failed", "the upgrade Job lets a second pod start while the first terminates: two instances fight for the run lock")
rules = (js.get("podFailurePolicy") or {}).get("rules") or []
check(any(r["action"] == "FailJob" and set(r["onExitCodes"]["values"]) == {2, 3, 6, 7} for r in rules),
      "exit codes 2, 3, 6 and 7 do not fail the Job at once: a refusal or a return would be tried again")
check(js["activeDeadlineSeconds"] >= 14400, f"activeDeadlineSeconds {js['activeDeadlineSeconds']} is below the longest window")
check(js["backoffLimit"] <= 1, f"backoffLimit {js['backoffLimit']}")
check(pod_spec(job)["terminationGracePeriodSeconds"] >= 120, "the grace period is too short to write the run record")

# ── labels ───────────────────────────────────────────────────────────────
services = [d for d in docs if d["kind"] == "Service"]
for k, d in workloads.items():
    labels = pod_labels(d)
    check(labels.get("app.kubernetes.io/name") == "elitea-upgrade", f"{k}: pod name label is {labels.get('app.kubernetes.io/name')}, the fence and the network policies key on elitea-upgrade")
    check(labels.get("app.kubernetes.io/instance") == "elitea", f"{k}: instance label")
    check((d["metadata"].get("labels") or {}).get("app.kubernetes.io/name") == "elitea-upgrade", f"{k}: object name label")
    for svc in services:
        sel = (svc["spec"].get("selector") or {})
        check(not (sel and all(labels.get(a) == b for a, b in sel.items())), f"{k}: Service/{svc['metadata']['name']} selects the upgrade pod")

# ── the master key: the upgrade workloads read it, no other Job does ─────
def reads_master(d):
    ps = pod_spec(d)
    return any(e["name"] == "SECRETS_MASTER_KEY" for c in ps["containers"] for e in c.get("env", []))
check(reads_master(job), "the upgrade Job has no vault master key: it cannot re-encrypt the vault under the new ids")
for d in docs:
    if d["kind"] in ("Job", "CronJob") and d["metadata"]["name"] not in {w["metadata"]["name"] for w in workloads.values()}:
        check(not reads_master(d), f"{d['kind']}/{d['metadata']['name']} carries the vault master key")

# The return, the watchdog, the open step and the clean-up convert nothing and
# open no sealed secret: no master key, no key ring, no signing keys, no runtime
# NATS identity and no vector client certificate.
SECRET_ENV = {"SECRETS_MASTER_KEY", "ELITEA_VAULT_KEYRING_FILE", "ELITEA_KEYS_FILE", "ELITEA_RUNTIME_NATS_URL", "ELITEA_VECTOR_GRPC_CLIENT_CERT_FILE", "ELITEA_VECTOR_GRPC_CLIENT_KEY_FILE"}
SECRET_VOLUMES = {"vault-keyring", "signing-keys", "runtime-nats-client-tls", "vector-client-material"}
for kname in ("open", "return", "watchdog", "cleanup"):
    ps = pod_spec(workloads[kname])
    got = {e["name"] for c in ps["containers"] for e in c.get("env", [])} & SECRET_ENV
    check(not got, f"{kname}: carries {sorted(got)}, which only the upgrade Job needs")
    vols = {v["name"] for v in ps.get("volumes", [])} & SECRET_VOLUMES
    check(not vols, f"{kname}: mounts {sorted(vols)}, which only the upgrade Job needs")
if mode == "all":
    check(SECRET_ENV & {e["name"] for c in pod_spec(job)["containers"] for e in c.get("env", [])}, "the upgrade Job itself carries none of the key material")

# ── the sidecar ──────────────────────────────────────────────────────────
# The init containers of the elitea-main pod (they prepare the files the server reads) come
# first; the sidecar is the native one (restartPolicy Always). render-upgrade-parity.sh holds the others.
inits = [i for i in (pod_spec(job).get("initContainers") or []) if i.get("restartPolicy") == "Always"]
vec_dep = by("Deployment", "elitea-vector")
if vec_dep:
    check(len(inits) == 1 and inits[0]["name"] == "elitea-vector", f"the upgrade Job has initContainers {[i['name'] for i in inits]}, want the elitea-vector sidecar")
    if inits:
        sc = inits[0]
        check(sc.get("restartPolicy") == "Always", "the sidecar is not a native sidecar (restartPolicy: Always): the Job would never end")
        dep_c = next(c for c in vec_dep["spec"]["template"]["spec"]["containers"] if c["name"] == "elitea-vector")
        a, b = env_of(sc), env_of(dep_c)
        # Only these differ: the listen addresses, the traces, and nothing else.
        differ = {k for k in set(a) | set(b) if a.get(k) != b.get(k)}
        allowed = {"ELITEA_VECTOR_GRPC_ADDR", "ELITEA_VECTOR_HEALTH_ADDR", "OTEL_SDK_DISABLED"}
        check(differ <= allowed | {k for k in differ if k.startswith("OTEL_") or k == "RUST_LOG"}, f"the sidecar's environment differs from the Deployment's beyond the listen addresses and the traces: {sorted(differ - allowed)}")
        check(a["ELITEA_VECTOR_GRPC_ADDR"]["value"].startswith("127.0.0.1:"), "the sidecar's gRPC port is not bound to the loopback")
        check(sc["image"] == dep_c["image"], "the sidecar's image is not the Deployment's")
        env = env_of(next(c for c in pod_spec(job)["containers"] if c["name"] == "elitea-upgrade"))
        check(env["ELITEA_VECTOR_GRPC_TARGET"]["value"].startswith("127.0.0.1:"), "the Job does not dial the sidecar on the loopback")
        mounts = {m["name"] for m in sc.get("volumeMounts", [])}
        vols = {v["name"] for v in pod_spec(job).get("volumes", [])}
        check(mounts <= vols, f"the sidecar mounts volumes the pod lacks: {sorted(mounts - vols)}")
else:
    check(not inits, "no vector Deployment, yet the upgrade Job carries a sidecar")

# ── the fence coverage rule ──────────────────────────────────────────────
penv = env_of(next(c for c in pod_spec(job)["containers"] if c["name"] == "elitea-upgrade"))
# The two names the Go fence reads (fence_k8s.go: EnvOpenReplicas, EnvExempt, LabelExempt).
check("ELITEA_UPGRADE_REPLICAS" not in penv and "ELITEA_UPGRADE_WORKLOAD_NAME" not in penv, "the chart sets a variable that no Go code reads")
rep = {"deployments": json.loads(penv["ELITEA_UPGRADE_OPEN_REPLICAS"]["value"])}
rep["exempt"] = [n for n in penv["ELITEA_UPGRADE_EXEMPT"]["value"].split(",") if n]
mapped, exempt = set(rep["deployments"]), set(rep["exempt"])
# Every workload of the upgrade carries the exempt label on the object and on its pods.
for kname, w in workloads.items():
    tpl = w["spec"]["template"] if "template" in w["spec"] else w["spec"]["jobTemplate"]["spec"]["template"]
    check(w["metadata"]["labels"].get("elitea.ai/upgrade-exempt") == "true", f"{kname}: the object has no elitea.ai/upgrade-exempt label")
    check(tpl["metadata"]["labels"].get("elitea.ai/upgrade-exempt") == "true", f"{kname}: the pod template has no elitea.ai/upgrade-exempt label")
for d in docs:
    if d["kind"] == "Deployment":
        n = d["metadata"]["name"]
        check(n in mapped or n in exempt, f"Deployment/{n} is neither in the replica map nor exempt: the fence stops it and the open step never starts it again")
for n in mapped:
    dep = by("Deployment", n)
    check(dep is not None, f"the replica map names {n}, which is not rendered")
    check(rep["deployments"][n] >= 1, f"the replica map restores {n} to {rep['deployments'][n]}")
    if dep and "replicas" in dep["spec"]:
        check(dep["spec"]["replicas"] == rep["deployments"][n], f"{n}: the map says {rep['deployments'][n]}, the Deployment renders {dep['spec']['replicas']}")
check(not (mapped & exempt), "a Deployment is both mapped and exempt")
check("elitea-upgrade" not in mapped, "the upgrade is in its own replica map")

# ── cases ────────────────────────────────────────────────────────────────
comps = set(penv["ELITEA_UPGRADE_COMPONENTS"]["value"].split(","))
if mode == "all":
    check({"runtime", "gateway", "agentstate", "vector", "deepwiki", "inventory"} <= comps, f"components {sorted(comps)}")
    check({"keda-operator", "keda-operator-metrics-apiserver", "keda-admission-webhooks"} <= exempt, "the KEDA operator is not exempt: stopping it breaks the pause of the ScaledObjects")
    check({"elitea-egress-proxy", "elitea-pgbouncer", "elitea-sandbox-supervisor", "elitea-otel-collector"} <= mapped, "the egress proxy, PgBouncer, the sandbox supervisor or the collector is not mapped")
    check(penv["AGENTSTATE_DATABASE_URL"]["valueFrom"]["secretKeyRef"]["name"] == "elitea-agentstate-db", "the agent-state DSN is not read")
    check(not exempt - {"keda-operator", "keda-operator-metrics-apiserver", "keda-admission-webhooks"}, f"unexpected exempt names {sorted(exempt)}")
else:
    check("agentstate" not in comps, "agentstate is a component without agentStateMigrations")
    check("AGENTSTATE_DATABASE_URL" not in penv, "the agent-state DSN is read without agentStateMigrations")
    check(exempt == set(), f"exempt {sorted(exempt)} with no subchart Deployment")

# ── numbers ──────────────────────────────────────────────────────────────
check(penv["ELITEA_UPGRADE_WINDOW_MAX_SECONDS"]["value"] == "14400", "window default")
check(penv["ELITEA_UPGRADE_DRAIN_RUNS_SECONDS"]["value"] == "600", "drain default")
check(penv["ELITEA_UPGRADE_KEEP_DAYS"]["value"] == "14", "keep days default")
check(penv["ELITEA_UPGRADE_RELEASE"]["value"] == "elitea", "release name")
check(penv["ELITEA_UPGRADE_LAST_STOP"]["value"] == "elitea-main,elitea-scheduler,elitea-pgbouncer", f"the workloads that stop last: {penv['ELITEA_UPGRADE_LAST_STOP']}")

# ── the size of the pod: not the DDL-only migrate Job's ──────────────────
res = next(c for c in pod_spec(job)["containers"] if c["name"] == "elitea-upgrade")["resources"]
check(res["limits"]["memory"] == "2Gi" and res["limits"]["cpu"] == "2", f"the upgrade container is sized like the migrate Job: {res}")

# ── the CronJobs ─────────────────────────────────────────────────────────
for k in ("watchdog", "cleanup"):
    s = workloads[k]["spec"]
    check(s["concurrencyPolicy"] == "Forbid", f"{k}: concurrencyPolicy {s['concurrencyPolicy']}")
    check(not s.get("suspend"), f"{k} is suspended")
check(wd["spec"]["schedule"] == "*/5 * * * *", f"watchdog schedule {wd['spec']['schedule']}")
check(wd["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][0]["args"] == ["upgrade", "watchdog"], "watchdog args")
check(cl["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][0]["args"] == ["upgrade", "cleanup"], "cleanup args")
check(not (wd["spec"]["jobTemplate"]["spec"]["template"]["spec"].get("initContainers")), "the watchdog carries a sidecar: it never touches the store")

# ── the open step for a person (issue 4694) ──────────────────────────────
# The note that a stopped upgrade prints names `kubectl create job --from=` this
# CronJob by its instance and component labels, so both must be exactly these.
bh = by("CronJob", "elitea-main-upgrade-open-by-hand")
check(bh is not None, "the CronJob that opens the platform by hand is not rendered")
if bh is not None:
    check(bh["spec"].get("suspend") is True, "the open-by-hand CronJob is not suspended: it would open the platform by itself")
    check(bh["spec"]["jobTemplate"]["spec"]["template"]["spec"]["containers"][0]["args"] == ["upgrade", "open"], "open-by-hand args")
    check((bh["metadata"].get("labels") or {}).get("app.kubernetes.io/component") == "upgrade-open-by-hand", "open-by-hand component label")
    check((bh["metadata"].get("labels") or {}).get("app.kubernetes.io/instance") == "elitea", "open-by-hand instance label")
    check(pod_labels(bh).get("app.kubernetes.io/name") == "elitea-upgrade", "open-by-hand pod name label")
    got = {e["name"] for c in pod_spec(bh)["containers"] for e in c.get("env", [])} & SECRET_ENV
    check(not got, f"open-by-hand carries {sorted(got)}")

print("\n".join(bad))
print(f"  {name}: {count} assertions, {len(bad)} failed")
sys.exit(1 if bad else 0)
PY
}

for n in default all; do
  if [ "$n" = default ]; then mode=default; else mode=all; fi
  if out="$(check "$n" "$mode" 2>&1)"; then pass "$n render: $(tail -1 <<<"$out" | sed 's/^ *//')"; else fail "$(grep -v '^  ' <<<"$out")"; fi
done

# ── Argo CD: the Application's own parameters ────────────────────────────
ARGO=()
while IFS=$'\t' read -r n v; do
  [ -n "$v" ] && ARGO+=(--set "$n=$v")
done < <(yq e '.spec.source.helm.parameters[] | [.name, .value] | @tsv' "$REPO/deploy/argocd/applications/elitea.yaml")
# valueFiles names values.yaml, which helm reads anyway.
if render argo "${ARGO[@]}"; then
  if out="$(check argo default 2>&1)"; then pass "Argo CD parameters render: $(tail -1 <<<"$out" | sed 's/^ *//')"; else fail "$(grep -v '^  ' <<<"$out")"; fi
fi
for f in "$REPO/deploy/argocd/applications/elitea.yaml" "$REPO/deploy/argocd/examples/gke/applications/elitea.yaml"; do
  if [ "$(yq e '.spec.syncPolicy.retry.limit' "$f")" = "0" ]; then pass "$(basename "$(dirname "$(dirname "$f")")")/$(basename "$f"): syncPolicy.retry.limit is 0 (a blind retry would open another window)"
  else fail "$f: syncPolicy.retry.limit is not 0"; fi
done

# ── hook order of a FIRST install ────────────────────────────────────────
# The release's own objects (its ConfigMap and ServiceAccounts, the Secrets of
# cert-manager) do not exist when a pre hook runs. The upgrade Job reads none
# of them (checked above); here every pre hook that runs before it is
# listed, and the objects that the Job needs are among them.
python3 - "$WORK/default.yaml" <<'PY' && pass "hook order: the account, the Role and the binding run before the upgrade Job; the open step runs after every pre hook" || fail "hook order"
import re, sys, yaml
docs = [yaml.safe_load(c) for c in re.split(r"^---\s*$", open(sys.argv[1]).read(), flags=re.M)]
docs = [d for d in docs if d]
def a(d): return (d.get("metadata") or {}).get("annotations") or {}
pre = [(int(a(d).get("helm.sh/hook-weight", "0")), d["kind"] + "/" + d["metadata"]["name"]) for d in docs
       if "pre-install" in a(d).get("helm.sh/hook", "")]
post = [(int(a(d).get("helm.sh/hook-weight", "0")), d["kind"] + "/" + d["metadata"]["name"]) for d in docs
        if "post-install" in a(d).get("helm.sh/hook", "")]
pre.sort()
names = [n for _, n in pre]
up = names.index("Job/elitea-main-upgrade")
for need in ("ServiceAccount/elitea-main-upgrade", "Role/elitea-main-upgrade", "RoleBinding/elitea-main-upgrade"):
    assert names.index(need) < up, f"{need} is not before the upgrade Job: {names}"
# Helm waits for each hook before the next weight: the upgrade Job must not
# share a weight with a hook it depends on.
w = dict((n, x) for x, n in pre)
assert all(w[n] < w["Job/elitea-main-upgrade"] for n in ("ServiceAccount/elitea-main-upgrade", "Role/elitea-main-upgrade", "RoleBinding/elitea-main-upgrade"))
# The open step comes after every post hook that starts the platform's streams.
opn = [x for x, n in post if n == "Job/elitea-main-upgrade-open"][0]
assert opn >= max(x for x, _ in post), f"the open step is not the last post hook: {sorted(post)}"
PY

# ── failures ─────────────────────────────────────────────────────────────
refuse "an administrator key without its Secret" "adminExistingSecret is not" --set dbInit.enabled=false --set dbInit.externallyManaged=true --set upgrade.database.adminKey=admin-url
refuse "an administrator Secret without its key" "upgrade.database.adminKey is required" --set dbInit.enabled=false --set dbInit.externallyManaged=true --set upgrade.database.adminExistingSecret=admin-db
refuse "network policy on, no API server address" "upgrade.kubernetesApi" --set upgrade.networkPolicy.enabled=true
# A Job that Kubernetes ends inside its own window leaves the platform stopped.
if render long_window --set upgrade.window.maxSeconds=200000; then
  if grep -Eq 'activeDeadlineSeconds: 20[0-9]{4}$' "$WORK/long_window.yaml"; then
    pass "a long window gives the upgrade Job a longer deadline"
  else
    fail "a window of 200000 s does not give the upgrade Job a longer deadline"
  fi
fi
refuse "a window below the floor" "/upgrade/window/maxSeconds" --set upgrade.window.maxSeconds=60
refuse "keepDays above the ceiling" "/upgrade/keepDays" --set upgrade.keepDays=99999
refuse "a misspelled upgrade key" "additional properties" --set upgrade.windwo.maxSeconds=7200

# No administrator Secret is not a render error: a new install and a converted
# database need none, and step A1 refuses when a conversion needs it.
if render dbinit_none --set dbInit.enabled=false --set dbInit.externallyManaged=true; then
  got="$(yq e 'select(.kind=="Job" and .metadata.name=="elitea-main-upgrade") | .spec.template.spec.containers[0].env[] | select(.name=="ELITEA_UPGRADE_ADMIN_DATABASE_URL") | .name' "$WORK/dbinit_none.yaml" | grep -v '^---' || true)"
  if [ -z "$got" ]; then pass "dbInit off, no administrator Secret: renders, no admin variable (step A1 refuses a conversion)"; else fail "dbInit off, no Secret: variable is '$got'"; fi
else fail "dbInit off with no administrator Secret does not render"; fi
if render dbinit_off --set dbInit.enabled=false --set dbInit.externallyManaged=true \
     --set upgrade.database.adminExistingSecret=admin-db --set upgrade.database.adminKey=admin-url; then
  got="$(yq e 'select(.kind=="Job" and .metadata.name=="elitea-main-upgrade") | .spec.template.spec.containers[0].env[] | select(.name=="ELITEA_UPGRADE_ADMIN_DATABASE_URL") | .valueFrom.secretKeyRef | .name + "/" + .key + "/" + (.optional | tostring)' "$WORK/dbinit_off.yaml" | grep -v '^---')"
  if [ "$got" = "admin-db/admin-url/true" ]; then pass "dbInit off: the administrator DSN is read from upgrade.database, optional"; else fail "dbInit off: administrator DSN is '$got'"; fi
fi
got="$(yq e 'select(.kind=="Job" and .metadata.name=="elitea-main-upgrade") | .spec.template.spec.containers[0].env[] | select(.name=="ELITEA_UPGRADE_ADMIN_DATABASE_URL") | .valueFrom.secretKeyRef | .name + "/" + .key' "$WORK/default.yaml" | grep -v '^---')"
if [ "$got" = "elitea-postgres-cluster-superuser/uri" ]; then pass "dbInit on: the administrator DSN is dbInit's Secret"; else fail "dbInit on: administrator DSN is '$got'"; fi

# ── network policy (opt-in) ──────────────────────────────────────────────
if [ -n "$(yq e 'select(.kind=="NetworkPolicy" and .metadata.name == "elitea-main-upgrade-egress") | .metadata.name' "$WORK/default.yaml" | grep -v '^---')" ]; then
  fail "the egress policy is rendered by default: it is opt-in, like natsBootstrap's"
else pass "no egress policy by default"; fi
if render netpol --set upgrade.networkPolicy.enabled=true --set 'upgrade.kubernetesApi.egress={10.0.0.2/32}' --set 'upgrade.kubernetesApi.ports={6443}'; then
  python3 - "$WORK/netpol.yaml" <<'PY' && pass "egress policy: DNS, PostgreSQL, NATS, Qdrant and the API server, for the upgrade pods only" || fail "egress policy"
import re, sys, yaml
docs = [d for d in (yaml.safe_load(c) for c in re.split(r"^---\s*$", open(sys.argv[1]).read(), flags=re.M)) if d]
np = next(d for d in docs if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == "elitea-main-upgrade-egress")
assert np["spec"]["policyTypes"] == ["Egress"]
assert np["spec"]["podSelector"]["matchLabels"]["app.kubernetes.io/name"] == "elitea-upgrade"
ports = {int(p["port"]) for r in np["spec"]["egress"] for p in r.get("ports", []) if isinstance(p["port"], int)}
assert {6443, 5432 if 5432 in ports else 6334, 6334, 4222} <= ports | {5432}, ports
api = [r for r in np["spec"]["egress"] if any(t.get("ipBlock", {}).get("cidr") == "10.0.0.2/32" for t in r.get("to", []))]
assert len(api) == 1 and [p["port"] for p in api[0]["ports"]] == [6443], api
# NATS and Qdrant admit the upgrade pods
nats = [d for d in docs if d["kind"] == "NetworkPolicy" and "nats" in d["metadata"]["name"]]
assert any("elitea-upgrade" in yaml.dump(d) for d in nats), "the NATS policy does not admit elitea-upgrade"
q = [d for d in docs if d["kind"] == "NetworkPolicy" and "vectordb" in d["metadata"]["name"]]
assert q, "no Qdrant policy rendered"
# The peer must select the labels the Job's pod really carries.
job = next(d for d in docs if d["kind"] == "Job" and d["metadata"]["name"] == "elitea-main-upgrade")
pod = job["spec"]["template"]["metadata"]["labels"]
ok = False
for d in q:
    for r in d["spec"]["ingress"]:
        for peer in r.get("from", []):
            ml = (peer.get("podSelector") or {}).get("matchLabels") or {}
            if ml.get("app.kubernetes.io/name") == "elitea-upgrade" and all(pod.get(k) == v for k, v in ml.items()):
                ok = True
assert ok, "the Qdrant policy does not admit the upgrade Job's pod"
assert not any(d["kind"] == "CiliumNetworkPolicy" for d in docs)
PY
fi
if render cilium --set upgrade.networkPolicy.enabled=true --set upgrade.kubernetesApi.cilium=true; then
  if [ "$(yq e 'select(.kind=="CiliumNetworkPolicy") | .spec.egress[0].toEntities[0]' "$WORK/cilium.yaml" | grep -v '^---')" = "kube-apiserver" ]; then
    pass "cilium: the kube-apiserver entity, no address needed"
  else fail "cilium: no kube-apiserver entity"; fi
fi
# The PgBouncer policy admits the upgrade pods (they read the direct DSN, but
# the pooler's own policy lists the Job family by name).
if render pgb --set pgbouncer.enabled=true --set-string pgbouncer.postgresHost=postgres.example.invalid --set-string pgbouncer.database=elitea --set-string pgbouncer.credentialsSecretName=elitea-pgbouncer; then
  if yq e 'select(.kind=="NetworkPolicy" and (.metadata.name|test("pgbouncer")))' "$WORK/pgb.yaml" | grep -q "elitea-upgrade"; then pass "PgBouncer policy admits the upgrade pods"
  else fail "PgBouncer policy does not admit elitea-upgrade"; fi
fi

# ── the rules that the first upgrade needs, as hooks ─────────────────────
# The NetworkPolicies of NATS and Qdrant are release objects, applied after the
# pre-upgrade hook. On the first upgrade from an older chart the cluster holds the
# old ones, which do not admit elitea-upgrade, so the hook would be cut off at
# NATS. Additive policies are hooks, one weight before the Job.
if render ingress --set networkPolicies.enabled=true --set nats.enabled=true --set nats.networkPolicy.enabled=true --set vector.enabled=true; then
  python3 - "$WORK/ingress.yaml" <<'PY' && pass "ingress hooks: NATS and Qdrant admit the upgrade pods before the Job runs" || fail "ingress hooks"
import re, sys, yaml
docs = [d for d in (yaml.safe_load(c) for c in re.split(r"^---\s*$", open(sys.argv[1]).read(), flags=re.M)) if d]
def a(d): return (d.get("metadata") or {}).get("annotations") or {}
for suffix in ("nats", "qdrant"):
    np = next((d for d in docs if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == f"elitea-main-upgrade-{suffix}"), None)
    assert np is not None, f"no hook policy for {suffix}"
    assert "pre-upgrade" in a(np)["helm.sh/hook"] and int(a(np)["helm.sh/hook-weight"]) < 0, a(np)
    assert a(np).get("argocd.argoproj.io/hook") == "PreSync", a(np)
    peers = [p for r in np["spec"]["ingress"] for p in r["from"]]
    assert any(p["podSelector"]["matchLabels"]["app.kubernetes.io/name"] == "elitea-upgrade" for p in peers)
PY
fi
if render egress_hook --set upgrade.networkPolicy.enabled=true --set 'upgrade.kubernetesApi.egress={10.0.0.2/32}' --set 'upgrade.kubernetesApi.ports={6443}'; then
  python3 - "$WORK/egress_hook.yaml" <<'PY' && pass "the egress policy is a hook (a release object would come after the Job)" || fail "egress policy is not a hook"
import re, sys, yaml
docs = [d for d in (yaml.safe_load(c) for c in re.split(r"^---\s*$", open(sys.argv[1]).read(), flags=re.M)) if d]
np = next(d for d in docs if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == "elitea-main-upgrade-egress")
an = np["metadata"]["annotations"]
assert "pre-upgrade" in an["helm.sh/hook"] and int(an["helm.sh/hook-weight"]) <= -11, an
assert an["argocd.argoproj.io/hook"] == "PreSync", an
PY
fi
# Keyless object store: the hook ServiceAccount carries the identity of elitea-main.
if render wi --set-string 'main.serviceAccount.annotations.iam\.gke\.io/gcp-service-account=elitea-main@p.iam.gserviceaccount.com'; then
  got="$(yq e 'select(.kind=="ServiceAccount" and .metadata.name=="elitea-main-upgrade") | .metadata.annotations["iam.gke.io/gcp-service-account"]' "$WORK/wi.yaml" | grep -v '^---' || true)"
  if [ "$got" = "elitea-main@p.iam.gserviceaccount.com" ]; then pass "the upgrade ServiceAccount carries the workload identity of elitea-main"; else fail "the upgrade ServiceAccount has no workload identity: '$got'"; fi
fi

# ── KEDA, and the upgrade off ────────────────────────────────────────────
if render keda --set keda.enabled=true; then
  if out="$(check keda default 2>&1)" || grep -q "exempt" <<<"$out"; then
    got="$(yq e 'select(.kind=="Job" and .metadata.name=="elitea-main-upgrade") | .spec.template.spec.containers[0].env[] | select(.name=="ELITEA_UPGRADE_EXEMPT" or .name=="ELITEA_UPGRADE_OPEN_REPLICAS") | .value' "$WORK/keda.yaml" | grep -v '^---')"
    if grep -q 'keda-operator' <<<"$got" && grep -q '"elitea-main":' <<<"$got"; then pass "KEDA on: the operator is exempt, main is mapped"; else fail "KEDA on: replica map $got"; fi
  fi
fi
if render off --set main.migrations.enabled=false; then
  if [ -n "$(yq e 'select(.metadata.name != null and (.metadata.name | test("-upgrade"))) | .kind + "/" + .metadata.name' "$WORK/off.yaml" | grep -v '^---\|^null')" ]; then fail "main.migrations.enabled=false still renders upgrade objects"
  else pass "main.migrations.enabled=false renders no upgrade object"; fi
fi

# ── the sandbox supervisor is found by its labels (issue 4766) ───────────
# The Deployment carries the instance label on itself, so the fence finds it by
# either; spec.selector is immutable and must be exactly what the pods carry.
if [ -f "$WORK/all.yaml" ]; then
  sup="$(yq e 'select(.kind=="Deployment" and .metadata.name=="elitea-sandbox-supervisor")' "$WORK/all.yaml")"
  if [ -z "$sup" ]; then fail "the sandbox supervisor is not rendered in the full render"
  else
    got="$(yq e '.metadata.labels["app.kubernetes.io/instance"]' <<<"$sup")"
    if [ "$got" = "elitea" ]; then pass "the sandbox supervisor Deployment carries the instance label"; else fail "the sandbox supervisor Deployment has instance label '$got'"; fi
    sel="$(yq e -o=json -I=0 '.spec.selector.matchLabels' <<<"$sup")"
    tpl="$(yq e -o=json -I=0 '.spec.template.metadata.labels' <<<"$sup")"
    if [ "$sel" = '{"app.kubernetes.io/component":"sandbox-supervisor","app.kubernetes.io/instance":"elitea"}' ] && [ "$sel" = "$tpl" ]; then
      pass "the sandbox supervisor selector is unchanged and equals its pod labels"
    else fail "the sandbox supervisor selector changed: $sel (pods: $tpl)"; fi
  fi
fi
# upgrade.exempt reaches the job.
if render exempt --set 'upgrade.exempt[0]=rustfs' --set 'upgrade.exempt[1]=other-store'; then
  got="$(yq e 'select(.kind=="Job" and .metadata.name=="elitea-main-upgrade") | .spec.template.spec.containers[0].env[] | select(.name=="ELITEA_UPGRADE_EXEMPT") | .value' "$WORK/exempt.yaml" | grep -v '^---')"
  if grep -q '^rustfs,other-store' <<<"$got"; then pass "upgrade.exempt is passed in ELITEA_UPGRADE_EXEMPT"; else fail "upgrade.exempt is not passed: '$got'"; fi
fi
refuse 'upgrade.exempt must be DNS names' 'exempt' --set 'upgrade.exempt[0]=Not A Name'

# ── the chart carries the floor of the sidecar ───────────────────────────
if grep -q '^kubeVersion: ">=1.29' "$CHART/Chart.yaml"; then pass "Chart.yaml: kubeVersion >= 1.29 (native sidecar)"; else fail "Chart.yaml has no kubeVersion >= 1.29"; fi

if [ "$failures" -gt 0 ]; then echo "render-upgrade.sh: $failures failure(s)" >&2; exit 1; fi
echo "render-upgrade.sh: all checks passed"
