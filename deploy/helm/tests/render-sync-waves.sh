#!/usr/bin/env bash
# render-sync-waves.sh — Argo CD sync-wave order (#3842).
#
# Argo CD applies a wave and waits for it to be healthy before the next. A
# workload in an early wave (elitea-vector is in -5) whose pod mounts a Secret
# that a Certificate, an ExternalSecret or a Secret in a LATER wave produces
# never becomes healthy, so the sync never reaches that later wave: a
# deadlock. chart 7.11.0 shipped the otel collector's client certificates in
# wave 0 while elitea-vector, in -5, mounted one. A plain `helm upgrade` has no
# waves and never shows it.
#
# For every render below, the test reads the RENDERED manifests and fails when
#   * a workload with a negative sync-wave mounts (volume, projected volume,
#     env secretKeyRef, envFrom) a Secret whose producer is in a later wave;
#   * a Certificate is in an earlier wave than the chart's own Issuer it names.
# The renders: the shipped default; otel mTLS on with the chart-made issuers;
# the egress proxy on.
#
# Usage: deploy/helm/tests/render-sync-waves.sh
# Needs: helm, python3 with PyYAML. No cluster, no network.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHART="$HERE/../elitea"
HELM="${HELM:-helm}"
work=$(mktemp -d)
trap 'rm -rf "${work:?}"' EXIT

base=(-f "$CHART/values-standalone.yaml" --namespace platform
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true
  --set networkPolicies.clusterCIDRs='{10.244.0.0/16,10.96.0.0/12}'
  --set networkPolicies.egressPeers.postgresql.to[0].ipBlock.cidr=10.20.0.5/32)
issuers=(--set certManager.issuers.create=true --set certManager.issuers.runtime.caSecretName=elitea-runtime-ca)

render() { # name, args...
  local name="$1"; shift
  "$HELM" template --api-versions cert-manager.io/v1 t "$CHART" "${base[@]}" "$@" > "$work/$name.yaml"
}
render default
render mtls "${issuers[@]}" --set otelCollector.enabled=true --set otelCollector.mtls.enabled=true
render extractor "${issuers[@]}" --set worker.enabled=true --set worker.implementation=rust --set worker.indexingRuntime=rust --set worker.extractor.enabled=true
render egress "${issuers[@]}" -f "$HERE/fixtures/egress-proxy-values.yaml" --set otelCollector.enabled=true

python3 - "$work"/default.yaml "$work"/mtls.yaml "$work"/extractor.yaml "$work"/egress.yaml <<'PY'
import sys
import yaml

WORKLOADS = {"Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob"}

def wave(doc):
    ann = (doc.get("metadata") or {}).get("annotations") or {}
    return int(ann.get("argocd.argoproj.io/sync-wave", 0))

def pod_spec(doc):
    spec = doc.get("spec") or {}
    if doc["kind"] == "CronJob":
        spec = ((spec.get("jobTemplate") or {}).get("spec") or {})
    return ((spec.get("template") or {}).get("spec")) or {}

def mounted_secrets(ps):
    names = set()
    for v in ps.get("volumes") or []:
        if "secret" in v and not v["secret"].get("optional"):
            names.add(v["secret"].get("secretName"))
        for src in ((v.get("projected") or {}).get("sources")) or []:
            if "secret" in src and not src["secret"].get("optional"):
                names.add(src["secret"].get("name"))
    for c in (ps.get("containers") or []) + (ps.get("initContainers") or []):
        for e in c.get("env") or []:
            ref = ((e.get("valueFrom") or {}).get("secretKeyRef")) or {}
            if ref and not ref.get("optional"):
                names.add(ref.get("name"))
        for ef in c.get("envFrom") or []:
            ref = ef.get("secretRef") or {}
            if ref and not ref.get("optional"):
                names.add(ref.get("name"))
    return {n for n in names if n}

failures = 0
for path in sys.argv[1:]:
    docs = [d for d in yaml.safe_load_all(open(path)) if d]
    producers = {}
    issuers = {}
    for d in docs:
        k, n = d["kind"], d["metadata"]["name"]
        if k == "Certificate":
            producers.setdefault(d["spec"]["secretName"], []).append((k, n, wave(d)))
        elif k == "Secret":
            producers.setdefault(n, []).append((k, n, wave(d)))
        elif k == "ExternalSecret":
            target = ((d["spec"].get("target") or {}).get("name")) or n
            producers.setdefault(target, []).append((k, n, wave(d)))
        elif k == "Issuer":
            issuers[n] = wave(d)
    checked = 0
    for d in docs:
        if d["kind"] in WORKLOADS and wave(d) < 0:
            for secret in sorted(mounted_secrets(pod_spec(d))):
                for k, n, w in producers.get(secret, []):
                    checked += 1
                    if w > wave(d):
                        failures += 1
                        print(f"FAIL [{path.rsplit('/', 1)[-1]}]: {d['kind']}/{d['metadata']['name']} "
                              f"(wave {wave(d)}) mounts Secret {secret}, produced by {k}/{n} in wave {w}",
                              file=sys.stderr)
    for d in docs:
        if d["kind"] == "Certificate":
            ref = d["spec"]["issuerRef"]
            if ref.get("kind", "Issuer") == "Issuer" and ref["name"] in issuers and issuers[ref["name"]] > wave(d):
                failures += 1
                print(f"FAIL [{path.rsplit('/', 1)[-1]}]: Certificate/{d['metadata']['name']} (wave {wave(d)}) "
                      f"names Issuer {ref['name']} in wave {issuers[ref['name']]}", file=sys.stderr)
    # Absence must not read as correctness: the vector Deployment mounting the
    # otel client Secret, and its Certificate, have to be in every render.
    if not any(k == "Certificate" and n == "elitea-otel-collector-client-vector"
               for ps in producers.values() for k, n, _ in ps):
        failures += 1
        print(f"FAIL [{path.rsplit('/', 1)[-1]}]: no Certificate/elitea-otel-collector-client-vector rendered; the test checks nothing", file=sys.stderr)
    if checked == 0:
        failures += 1
        print(f"FAIL [{path.rsplit('/', 1)[-1]}]: no negative-wave workload mounted a produced Secret; the test checks nothing", file=sys.stderr)
    print(f"  {path.rsplit('/', 1)[-1]}: {checked} negative-wave Secret mounts checked")
sys.exit(1 if failures else 0)
PY
echo "sync waves: ok"
