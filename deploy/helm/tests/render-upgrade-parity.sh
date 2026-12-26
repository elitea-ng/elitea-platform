#!/usr/bin/env bash
# render-upgrade-parity.sh — the upgrade Job starts the server that will really run.
#
# The self-check of the upgrade (B6) starts a whole elitea-main against the
# converted copy. If the Job's pod lacks something the Deployment has (the
# authentication document and its material, the keys, the object store
# settings), the check stops on a missing file, not on a real fault, and the
# upgrade returns the platform to the old state for nothing. The Job therefore
# takes the pod of the elitea-main Deployment from its own manifest
# (templates/upgrade/_helpers.tpl, elitea.upgrade.mainPod), and this test holds
# the two together on three renders. Every difference that is allowed is listed
# below WITH its reason; an unlisted difference fails, and so does a listed one
# that no longer exists.
#
# Usage: deploy/helm/tests/render-upgrade-parity.sh   (CHART=... to render another copy)
# Needs: helm, yq, python3. No cluster, no network.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="${CHART:-$REPO/deploy/helm/elitea}"
FIX="$REPO/deploy/helm/tests/fixtures"
HELM="${HELM:-helm}"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK:?}"' EXIT
for tool in "$HELM" python3 yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-upgrade-parity.sh needs $tool on PATH" >&2; exit 2; }
done

failures=0
render() { # render <name> <args...>
  local name="$1"; shift
  "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" --namespace elitea --is-upgrade "$@" > "$WORK/$name.yaml" 2> "$WORK/$name.err" \
    || { echo "FAIL: $name does not render: $(grep -v '^$' "$WORK/$name.err" | head -3 | tr '\n' ' ')" >&2; failures=$((failures + 1)); return 1; }
  yq -o=json -I0 '.' "$WORK/$name.yaml" | grep -v '^$' > "$WORK/$name.json"
}

KIND_VALUES="$REPO/deploy/kind/values-kind.yaml"
render default -f "$FIX/operator-values.yaml"
render features -f "$FIX/operator-values.yaml" -f "$FIX/cloud-executor-values.yaml" -f "$FIX/browser-sessions-values.yaml" -f "$FIX/egress-proxy-values.yaml" \
  --set pgbouncer.enabled=true --set-string pgbouncer.postgresHost=postgres.example.invalid \
  --set-string pgbouncer.database=elitea --set-string pgbouncer.credentialsSecretName=elitea-pgbouncer
render kind -f "$KIND_VALUES" --set-string upgrade.database.adminExistingSecret=elitea-db --set-string upgrade.database.adminKey=database-url

for name in default features kind; do
  [ -s "$WORK/$name.json" ] || continue
  python3 - "$WORK/$name.json" "$name" <<'PY' || failures=$((failures + 1))
import json, sys

path, name = sys.argv[1], sys.argv[2]
docs = [json.loads(l) for l in open(path) if l.strip()]
def find(kind, nm):
    for d in docs:
        if d.get("kind") == kind and d["metadata"]["name"] == nm:
            return d
dep = find("Deployment", "elitea-main")
job = find("Job", "elitea-main-upgrade")
errors = []
def err(m): errors.append(m)
if dep is None or job is None:
    print(f"FAIL {name}: no elitea-main Deployment or no upgrade Job"); sys.exit(1)
dp, jp = dep["spec"]["template"]["spec"], job["spec"]["template"]["spec"]
dc = next(c for c in dp["containers"] if c["name"] == "elitea-main")
jc = next(c for c in jp["containers"] if c["name"] == "elitea-upgrade")

# ── the ConfigMaps: the copies are hooks one weight before the Job, with the very data ──
cms = {d["metadata"]["name"]: d for d in docs if d.get("kind") == "ConfigMap"}
def copy_of(n): return cms.get(n + "-upgrade")
for n, d in cms.items():
    if n.startswith("elitea-main-") and n.endswith("-upgrade"):
        continue
for ref in [e["configMapRef"]["name"] for e in dc.get("envFrom", [])]:
    c = copy_of(ref)
    if c is None: err(f"the Deployment reads ConfigMap {ref} and the upgrade has no copy of it"); continue
    if c.get("data") != cms[ref].get("data"): err(f"the copy of ConfigMap {ref} differs from it")
    ann = c["metadata"]["annotations"]
    if ann.get("helm.sh/hook") != "pre-install,pre-upgrade" or int(ann.get("helm.sh/hook-weight")) >= int(job["metadata"]["annotations"]["helm.sh/hook-weight"]):
        err(f"the copy of ConfigMap {ref} is not a pre hook before the Job: {ann}")
    if ann.get("helm.sh/hook-weight") != ann.get("argocd.argoproj.io/sync-wave"):
        err(f"the copy of ConfigMap {ref}: Helm weight and Argo wave differ")
if [e["configMapRef"]["name"] for e in jc.get("envFrom", [])] != [e["configMapRef"]["name"] + "-upgrade" for e in dc.get("envFrom", [])]:
    err("the Job does not read the copies of the ConfigMaps the Deployment reads")

# ── what may differ, with the reason ─────────────────────────────────────
ENV_ALLOWED = {
    # the job's own value, or on purpose none
    "DATABASE_OWNER_URL": "the job connects as the owner through DATABASE_URL and never gets the second owner seam",
    "DATABASE_URL": "the job keeps the direct DSN: the pooler cannot copy or rename a database",
    "ELITEA_APP_DATABASE_URL": "the job sets it itself (the app role whose user it grants)",
    "AGENTSTATE_DATABASE_URL": "the job reads the owner of the agent-state database, not the worker's",
    "ELITEA_WORKER_DATABASE_URL": "the job reads only the user of the worker's DSN",
    "ELITEA_VECTOR_GRPC_TARGET": "the job dials its own elitea-vector sidecar on localhost",
    "ELITEA_VECTOR_GRPC_SERVER_NAME": "the sidecar's certificate names the Service",
    "GATEWAY_NATS_URL": "the job reads the gateway's NATS identity for the budget counters",
    "ELITEA_RUNTIME_NATS_URL": "the job reads the runtime's NATS identity for the command streams",
    "ELITEA_EVENTS_NATS_URL": "the child of the self-check drops the live-update bus (it publishes outside the copy)",
}
def env_names(c): return {e["name"] for e in c.get("env", [])}
cm_keys = set()
for e in dc.get("envFrom", []):
    cm_keys |= set(cms[e["configMapRef"]["name"]].get("data", {}))
dep_env = env_names(dc) | cm_keys
job_cm_keys = set()
for e in jc.get("envFrom", []):
    job_cm_keys |= set((cms.get(e["configMapRef"]["name"]) or {}).get("data", {}))
job_env = env_names(jc) | job_cm_keys
missing = sorted(dep_env - job_env)
for n in missing:
    if n not in ENV_ALLOWED: err(f"the Deployment has the variable {n} and the upgrade Job does not (list it in ENV_ALLOWED with a reason, or fix the Job)")
for n in ENV_ALLOWED:
    if n in missing or n in job_env or n not in dep_env: continue
# The self-check starts the real server with the Job's environment. These are the
# settings that server refuses to start without (the keys of the vaults and of the
# browser session, the public origin once a native client is registered, the plane
# switch that goes with the public project). The Job may never lack one that the
# Deployment has, and none may be listed as allowed: a missing one would stop the
# upgrade after the platform stopped.
SELF_CHECK_ENV = ("SECRETS_MASTER_KEY", "ELITEA_VAULT_KEYRING_FILE", "APPLICATION_SECRET_KEY", "ELITEA_KEYS_FILE",
                  "DEPLOYMENT_URL", "ELITEA_CONFIGURATIONS_ENABLED", "ELITEA_AI_PROJECT_ID")
for n in SELF_CHECK_ENV:
    if n in ENV_ALLOWED: err(f"{n} is needed by the self-check and may not be listed in ENV_ALLOWED")
    if n in dep_env and n not in job_env: err(f"the Deployment has {n}, the self-check needs it, and the upgrade Job does not")
# plain values that both set must agree, except where the job decides
dv = {e["name"]: e.get("value") for e in dc.get("env", []) if "value" in e}
for e in jc.get("env", []):
    if "value" in e and e["name"] in dv and dv[e["name"]] != e["value"] and e["name"] not in ENV_ALLOWED:
        err(f"{e['name']} is {dv[e['name']]!r} in the Deployment and {e['value']!r} in the Job")
for n, v in cms[dc["envFrom"][0]["configMapRef"]["name"]].get("data", {}).items():
    got = next((e["value"] for e in jc.get("env", []) if e["name"] == n and "value" in e), None)
    if got is not None and got != v and n not in ENV_ALLOWED:
        err(f"{n} is {v!r} in the ConfigMap and {got!r} in the Job's own env")
# a secret reference the Deployment has must point at the same Secret and key
ds = {e["name"]: e["valueFrom"]["secretKeyRef"] for e in dc.get("env", []) if "secretKeyRef" in e.get("valueFrom", {})}
for e in jc.get("env", []):
    ref = e.get("valueFrom", {}).get("secretKeyRef")
    if ref and e["name"] in ds and e["name"] not in ENV_ALLOWED and (ds[e["name"]]["name"], ds[e["name"]]["key"]) != (ref["name"], ref["key"]):
        err(f"{e['name']} reads Secret {ref['name']}/{ref['key']} in the Job and {ds[e['name']]['name']}/{ds[e['name']]['key']} in the Deployment")

# ── volumes, mounts, init containers ─────────────────────────────────────
VOL_ALLOWED = {
    "nats-client-tls": "the Job reads the gateway's NATS client certificate (budget counters); the Deployment mounts elitea-main's own at the same path",
    "vector-client-material": "the Job's vector client certificate is the one the sidecar trusts",
}
def vols(p): return {v["name"]: v for v in p.get("volumes", [])}
dvols, jvols = vols(dp), vols(jp)
for n, v in dvols.items():
    if n not in jvols: err(f"the Deployment has the volume {n} and the Job does not"); continue
    j = jvols[n]
    if n in VOL_ALLOWED: continue
    if "configMap" in v:
        if j.get("configMap", {}).get("name") != v["configMap"]["name"] + "-upgrade" and not (j.get("configMap", {}).get("optional") is True):
            err(f"the volume {n} is the ConfigMap {v['configMap']['name']} in the Deployment and {j.get('configMap')} in the Job")
    elif "secret" in v:
        if j.get("secret", {}).get("secretName") != v["secret"]["secretName"]: err(f"the volume {n} is another Secret in the Job")
        if j["secret"].get("optional") is not True: err(f"the Secret volume {n} of the Job is not optional: cert-manager makes it after the pre hook")
    else:
        if {k: x for k, x in j.items() if k != "name"} != {k: x for k, x in v.items() if k != "name"}: err(f"the volume {n} differs: {j} / {v}")
mounts = lambda c: {m["name"]: m for m in c.get("volumeMounts", [])}
dm, jm = mounts(dc), mounts(jc)
for n, m in dm.items():
    if n not in jm: err(f"the Deployment mounts {n} and the Job does not"); continue
    if n in VOL_ALLOWED: continue
    if m["mountPath"] != jm[n]["mountPath"] or m.get("subPath") != jm[n].get("subPath"): err(f"the mount {n} is at {m['mountPath']} in the Deployment and {jm[n]['mountPath']} in the Job")
dinit = {c["name"]: c for c in dp.get("initContainers", [])}
jinit = {c["name"]: c for c in jp.get("initContainers", [])}
for n, c in dinit.items():
    if n not in jinit: err(f"the Deployment has the init container {n} and the Job does not"); continue
    for k in ("command", "args", "image"):
        if c.get(k) != jinit[n].get(k): err(f"the init container {n} differs in {k}")
    if [m["mountPath"] for m in c.get("volumeMounts", [])] != [m["mountPath"] for m in jinit[n].get("volumeMounts", [])]: err(f"the init container {n} mounts other paths")
# the Job's image is the Deployment's, so the same elitea-main runs
if jc["image"].split(":")[0] != dc["image"].split(":")[0] or jc["image"].split(":")[-1] != dc["image"].split(":")[-1]:
    err(f"the Job runs {jc['image']} and the Deployment {dc['image']}")

if errors:
    for e in errors: print(f"FAIL {name}: {e}")
    sys.exit(1)
print(f"ok: {name}: the upgrade Job has the environment ({len(dep_env)} names), the {len(dvols)} volumes, the mounts and the init containers of the elitea-main Deployment")
PY
done
[ "$failures" -eq 0 ] || { echo "$failures failure(s)" >&2; exit 1; }
