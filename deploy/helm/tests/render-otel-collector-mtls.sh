#!/usr/bin/env bash
# render-otel-collector-mtls.sh — the collector can require a client
# certificate (ADR-0058 §11, E8.6b1, #2440). otelCollector.mtls.enabled is
# true by default (#3649, E8 exit criterion 7: "the chart default requires
# it"): the render fails without the cert-manager API or an issuer name and
# never falls back to plaintext. "auto" (the E8.6b3 default, #2688) stays
# accepted: on where it is known to work (the cert-manager API, and an issuer
# the chart creates or issuerRef names), else plaintext with the install
# NOTES saying why. false is the rollback.
#
#   0. values.yaml ships true; the default and the upgrade cases:
#      d. the DEFAULT render (no mtls value) with the cert-manager API has
#         client_ca_file on the gRPC receiver, the same bytes as explicit
#         true; without the API it fails, naming otelCollector.mtls.enabled;
#      a. explicit true with the pre-E8.6b3 issuer (certManager.issuers
#         .internal, create false, issuerRef empty) renders mTLS and its
#         Certificates name that issuer (the existing mTLS assertions below
#         run on this render); "auto" with the API but neither
#         certManager.issuers.create nor issuerRef.name stays plaintext
#         (that issuer is not known to exist); "auto" with the API and
#         create, or with issuerRef.name, renders byte for byte what
#         explicit true renders with the same values;
#      b. explicit true with no issuer name at all fails, naming
#         otelCollector.mtls.issuerRef;
#      c. "auto" without the cert-manager API renders plaintext (the
#         mtls.enabled=false bytes) and NOTES.txt explains it.
#   1. mtls.enabled=false (the rollback): the collector Deployment,
#      ConfigMap, Service and NetworkPolicy render exactly the goldens in
#      fixtures/otel-collector-default/ (taken before the switch existed;
#      the ConfigMap and the Deployment's checksum retaken for the generated
#      pipelines, E8.15), and
#      no component carries a client certificate, its variables or its mount.
#   2. Explicit true without the cert-manager API: the render fails and names
#      certManager.issuers.create (it never falls back to plaintext).
#   3. mtls.enabled=true with it: the gRPC receiver has a tls block with
#      client_ca_file (a client certificate is required), the collector mounts
#      its server Secret, and every exporting component has its client
#      Certificate, the Secret mount and the three OTLP certificate variables;
#      every endpoint is https on the gRPC port with OTEL_EXPORTER_OTLP_PROTOCOL
#      grpc; elitea-main's browser relay
#      keeps the HTTP port, which the NetworkPolicy admits from elitea-main only.
#   4. Two renders give identical bytes.
#
# Regenerate the goldens only for a deliberate change to the collector's
# default objects: run this script with OTEL_MTLS_UPDATE_GOLDENS=1.
#
# Run: deploy/helm/tests/render-otel-collector-mtls.sh   (helm + python3 + PyYAML)
set -euo pipefail

DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
CHART="$DIR/helm/elitea"
TESTS="$DIR/helm/tests"
GOLDEN="$TESTS/fixtures/otel-collector-default"
HELM="${HELM:-helm}"
PYTHON="${PYTHON:-python3}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

PASS=0
FAIL=0
ok()  { PASS=$((PASS+1)); echo "  ok: $1"; }
bad() { FAIL=$((FAIL+1)); echo "  FAIL: $1" >&2; }

# The goldens' render: the pre-S10 switches (features-off.yaml) plus the
# render-only gateway postures, the same base as the other render tests.
SMALL=(-f "$TESTS/fixtures/features-off.yaml"
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)
# Every exporting component on: the shipped defaults with the operator's
# values, plus the egress proxy.
FULL=(-f "$TESTS/fixtures/operator-values.yaml" -f "$TESTS/fixtures/egress-proxy-values.yaml")
# Explicit true with the pre-E8.6b3 issuer (certManager.issuers.internal):
# what an install that had mTLS on before the "auto" default renders.
MTLS=(--set otelCollector.mtls.enabled=true --api-versions cert-manager.io/v1)
# The rollback: plaintext OTLP/HTTP, the pre-mTLS bytes.
OFF=(--set otelCollector.mtls.enabled=false)
AUTO=(--set-string otelCollector.mtls.enabled=auto)

render() { "$HELM" template elitea "$CHART" -n elitea "$@"; }

echo "== the shipped default is true, and it never falls back"
if "$PYTHON" - "$CHART/values.yaml" <<'PY'
import sys, yaml
values = yaml.safe_load(open(sys.argv[1]))
sys.exit(0 if values["otelCollector"]["mtls"]["enabled"] is True else 1)
PY
then ok "values.yaml: otelCollector.mtls.enabled is true"
else bad "values.yaml: otelCollector.mtls.enabled is not true"; fi
# a. explicit true with the old-style issuer: unchanged, on, that issuer.
render "${FULL[@]}" "${MTLS[@]}" > "$TMP/explicit.yaml"
if grep -q "client_ca_file" "$TMP/explicit.yaml"; then
  ok "explicit true with certManager.issuers.internal renders mTLS"
else bad "explicit true with certManager.issuers.internal does not render mTLS"; fi
# d. the default: a client certificate is required wherever the collector
# runs, or the render fails naming the key.
render "${FULL[@]}" --api-versions cert-manager.io/v1 > "$TMP/default-api.yaml"
if "$PYTHON" - "$TMP/default-api.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
cm = next(d for d in docs if d["kind"] == "ConfigMap" and d["metadata"]["name"] == "elitea-otel-collector-config")
cfg = yaml.safe_load(cm["data"]["otel-collector-config.yaml"])
tls = cfg["receivers"]["otlp"]["protocols"]["grpc"].get("tls") or {}
sys.exit(0 if tls.get("client_ca_file") else 1)
PY
then ok "the default render with the cert-manager API requires a client certificate (client_ca_file on the gRPC receiver)"
else bad "the default render with the cert-manager API has no client_ca_file on the gRPC receiver"; fi
if cmp -s "$TMP/default-api.yaml" "$TMP/explicit.yaml"; then ok "the default renders the same bytes as explicit true"
else bad "the default renders other bytes than explicit true"; fi
if out="$(render "${FULL[@]}" 2>&1)"; then
  bad "the default rendered without the cert-manager API (plaintext fallback)"
elif printf '%s' "$out" | grep -qF "otelCollector.mtls.enabled"; then
  ok "the default without the cert-manager API fails, naming otelCollector.mtls.enabled"
else bad "the default without the cert-manager API failed for another reason: $(printf '%s' "$out" | grep -i error | head -2)"; fi
render "${FULL[@]}" "${AUTO[@]}" --api-versions cert-manager.io/v1 > "$TMP/auto-api.yaml"
if ! grep -q "client_ca_file" "$TMP/auto-api.yaml"; then
  ok "auto with the API but no issuer known to exist (no create, no issuerRef.name) stays plaintext"
else bad "auto turned mTLS on for an issuer nothing says exists"; fi
CREATE=(--api-versions cert-manager.io/v1 --set certManager.issuers.create=true)
render "${FULL[@]}" "${CREATE[@]}" "${AUTO[@]}" > "$TMP/auto-create.yaml"
render "${FULL[@]}" "${CREATE[@]}" --set otelCollector.mtls.enabled=true > "$TMP/true-create.yaml"
if cmp -s "$TMP/auto-create.yaml" "$TMP/true-create.yaml" && grep -q "client_ca_file" "$TMP/auto-create.yaml"; then
  ok "auto with the API and certManager.issuers.create renders mTLS, the same bytes as explicit true"
else bad "auto with the API and certManager.issuers.create does not render what explicit true does"; fi
REF=(--api-versions cert-manager.io/v1 --set otelCollector.mtls.issuerRef.name=elitea-internal-ca --set otelCollector.mtls.issuerRef.kind=ClusterIssuer)
render "${FULL[@]}" "${REF[@]}" "${AUTO[@]}" > "$TMP/auto-ref.yaml"
render "${FULL[@]}" "${REF[@]}" --set otelCollector.mtls.enabled=true > "$TMP/true-ref.yaml"
if cmp -s "$TMP/auto-ref.yaml" "$TMP/true-ref.yaml" && grep -q "client_ca_file" "$TMP/auto-ref.yaml"; then
  ok "auto with the API and otelCollector.mtls.issuerRef.name renders mTLS, the same bytes as explicit true"
else bad "auto with the API and issuerRef.name does not render what explicit true does"; fi
if "$PYTHON" - "$TMP/explicit.yaml" <<'PY'
import sys, yaml
certs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d and d.get("kind") == "Certificate"
         and d["metadata"]["name"].startswith("elitea-otel-collector")]
sys.exit(0 if certs and all(c["spec"]["issuerRef"]["name"] == "elitea-internal-ca"
                            and c["spec"]["issuerRef"]["kind"] == "ClusterIssuer" for c in certs) else 1)
PY
then ok "explicit true: every collector Certificate names certManager.issuers.internal (elitea-internal-ca, ClusterIssuer)"
else bad "explicit true: a collector Certificate names another issuer"; fi
# b. explicit true with no issuer of any kind: refused, not plaintext. The
# values schema already refuses an empty certManager.issuers.internal.name
# (minLength 1), before the collector's own guard (elitea.otelMtls) would.
if out="$(render "${SMALL[@]}" "${MTLS[@]}" --set llmGateway.mtls.enabled=false --set-string certManager.issuers.internal.name= 2>&1)"; then
  bad "explicit true with no issuer rendered"
elif printf '%s' "$out" | grep -qE "otelCollector.mtls.issuerRef|/certManager/issuers/internal/name"; then
  ok "explicit true with no issuer fails (the schema or the collector guard names the missing issuer)"
else
  bad "explicit true with no issuer failed for another reason: $(printf '%s' "$out" | grep -i error | head -2)"
fi
# c. auto without cert-manager: plaintext (checked against the
# mtls.enabled=false bytes below), and the NOTES say why.
if grep -qF 'include "elitea.otelMtlsHeld"' "$CHART/templates/NOTES.txt" \
  && grep -qF "certManager.issuers.create=true" "$CHART/templates/NOTES.txt" \
  && grep -qF "otelCollector.mtls.enabled=false" "$CHART/templates/NOTES.txt" \
  && grep -qF "NOT served by this cluster" "$CHART/templates/NOTES.txt"; then
  ok "NOTES.txt explains a held auto: the missing API, certManager.issuers.create and the rollback"
else bad "NOTES.txt does not explain a held auto"; fi
if out="$(render "${SMALL[@]}" --set otelCollector.mtls.enabled=yes 2>&1)"; then
  bad "otelCollector.mtls.enabled=yes rendered"
elif printf '%s' "$out" | grep -qF 'must be true (the default), false or "auto"'; then ok "an unknown enabled value is refused"
else bad "an unknown enabled value failed for another reason: $(printf '%s' "$out" | grep -i error | head -1)"; fi

echo "== mtls.enabled=false (the rollback) renders the goldens"
for t in deployment configmap service networkpolicy; do
  render "${SMALL[@]}" "${OFF[@]}" --show-only "templates/otelCollector/$t.yaml" > "$TMP/$t.yaml"
  if [ "${OTEL_MTLS_UPDATE_GOLDENS:-0}" = "1" ]; then cp "$TMP/$t.yaml" "$GOLDEN/$t.yaml"; fi
  if cmp -s "$TMP/$t.yaml" "$GOLDEN/$t.yaml"; then
    ok "otelCollector/$t.yaml is byte-identical to its golden"
  else
    bad "otelCollector/$t.yaml differs from fixtures/otel-collector-default/$t.yaml:"
    diff -u "$GOLDEN/$t.yaml" "$TMP/$t.yaml" | head -40 >&2 || true
  fi
done

render "${FULL[@]}" "${OFF[@]}" > "$TMP/off.yaml"
render "${FULL[@]}" "${OFF[@]}" --api-versions cert-manager.io/v1 > "$TMP/off-api.yaml"
if cmp -s "$TMP/off.yaml" "$TMP/off-api.yaml"; then ok "mtls.enabled=false renders the same bytes with or without the cert-manager API"
else bad "mtls.enabled=false depends on the cert-manager API"; fi
render "${FULL[@]}" "${OFF[@]}" > "$TMP/off2.yaml"
if cmp -s "$TMP/off.yaml" "$TMP/off2.yaml"; then ok "two mtls.enabled=false renders are identical"
else bad "two mtls.enabled=false renders differ"; fi

echo "== auto without the cert-manager API renders plaintext; explicit true without it is refused"
render "${FULL[@]}" "${AUTO[@]}" > "$TMP/auto-no-api.yaml"
if cmp -s "$TMP/off.yaml" "$TMP/auto-no-api.yaml" && ! grep -q "client_ca_file" "$TMP/auto-no-api.yaml"; then
  ok "auto without cert-manager.io/v1 renders the mtls.enabled=false bytes"
else bad "auto without cert-manager.io/v1 changed the render"; fi
if out="$(render "${SMALL[@]}" --set otelCollector.mtls.enabled=true 2>&1)"; then
  bad "explicit true rendered without cert-manager.io/v1"
elif printf '%s' "$out" | grep -qF "certManager.issuers.create"; then
  ok "explicit true without cert-manager.io/v1 is refused, naming certManager.issuers.create"
else
  bad "refused without naming certManager.issuers.create: $(printf '%s' "$out" | grep -i error | head -2)"
fi

echo "== mtls on"
render "${FULL[@]}" "${MTLS[@]}" > "$TMP/mtls.yaml"
render "${FULL[@]}" "${MTLS[@]}" > "$TMP/mtls2.yaml"
if cmp -s "$TMP/mtls.yaml" "$TMP/mtls2.yaml"; then ok "two mtls renders are identical"
else bad "two mtls renders differ"; fi

if REPO_ROOT="$(cd "$DIR/.." && pwd)" "$PYTHON" - "$TMP/off.yaml" "$TMP/mtls.yaml" <<'PY'
import os, sys, yaml

COLLECTOR = "elitea-otel-collector"
VARS = {
    # OTLP/gRPC: the endpoint is the gRPC port (E8.6b2, libs/go/observability).
    "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc",
    "OTEL_EXPORTER_OTLP_CERTIFICATE": "/etc/elitea/otel-client/ca.crt",
    "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE": "/etc/elitea/otel-client/tls.crt",
    "OTEL_EXPORTER_OTLP_CLIENT_KEY": "/etc/elitea/otel-client/tls.key",
}
# Deployment name -> the client certificate Secret its pod mounts.
EXPORTERS = {
    "elitea-main": "main",
    "elitea-scheduler": "scheduler",
    "elitea-llm-gateway": "llm-gateway",
    "elitea-worker": "worker",
    "elitea-deepwiki": "deepwiki",
    "elitea-inventory": "inventory",
    "elitea-vector": "vector",
    "elitea-egress-proxy": "egress-proxy",
}
failures = []
def check(cond, msg):
    print(("  ok: " if cond else "  FAIL: ") + msg)
    if not cond:
        failures.append(msg)

def load(path):
    return [d for d in yaml.safe_load_all(open(path)) if d]

def containers(dep):
    spec = dep["spec"]["template"]["spec"]
    # Native sidecars (restartPolicy Always) are init containers.
    return list(spec.get("containers", [])) + [c for c in spec.get("initContainers", []) if c.get("restartPolicy") == "Always"]

def env_of(c, configmaps):
    env = {e["name"]: e.get("value") for e in c.get("env", [])}
    for src in c.get("envFrom", []):
        ref = (src.get("configMapRef") or {}).get("name")
        if ref in configmaps:
            for k, v in (configmaps[ref].get("data") or {}).items():
                env.setdefault(k, v)
    return env

# ── mtls.enabled=false (the rollback) ──────────────────────────────────────
off = load(sys.argv[1])
text = open(sys.argv[1]).read()
for name in VARS:
    check(name not in text, f"off: no {name} anywhere")
check("otel-client-tls" not in text, "off: no otel-client-tls volume anywhere")
check(not [d for d in off if d["kind"] == "Certificate" and d["metadata"]["name"].startswith(COLLECTOR)],
      "off: no collector Certificate")
check("ELITEA_TRACING_COLLECTOR_ENDPOINT" not in text, "off: no relay endpoint override")

# ── mtls on ────────────────────────────────────────────────────────────────
docs = load(sys.argv[2])
by = lambda kind: {d["metadata"]["name"]: d for d in docs if d["kind"] == kind}
deps, cms, certs, nps = by("Deployment"), by("ConfigMap"), by("Certificate"), by("NetworkPolicy")

cfg = yaml.safe_load(cms[f"{COLLECTOR}-config"]["data"]["otel-collector-config.yaml"])
grpc = cfg["receivers"]["otlp"]["protocols"]["grpc"]
tls = grpc.get("tls") or {}
check(bool(tls), "collector: the gRPC receiver has a tls block")
check(tls.get("client_ca_file") == "/etc/otel-collector-tls/ca.crt", "collector: client_ca_file set (client certificate required)")
check(tls.get("cert_file") == "/etc/otel-collector-tls/tls.crt" and tls.get("key_file") == "/etc/otel-collector-tls/tls.key",
      "collector: server pair set")
check("tls" not in cfg["receivers"]["otlp"]["protocols"].get("http", {}), "collector: the HTTP receiver stays plain (browser relay)")

col = deps[COLLECTOR]["spec"]["template"]["spec"]
vols = {v["name"]: v for v in col.get("volumes", [])}
mounts = {m["name"]: m for m in col["containers"][0].get("volumeMounts", [])}
check(vols.get("tls", {}).get("secret", {}).get("secretName") == f"{COLLECTOR}-server-tls", "collector: server Secret is a volume")
check(mounts.get("tls", {}).get("mountPath") == "/etc/otel-collector-tls", "collector: server Secret and CA mounted")
server = certs.get(f"{COLLECTOR}-server-tls")
check(server is not None and "server auth" in server["spec"]["usages"], "collector: server Certificate rendered")
check(server is not None and COLLECTOR in server["spec"]["dnsNames"], "collector: server Certificate names the host the exporters dial")

for dep_name, suffix in EXPORTERS.items():
    secret = f"{COLLECTOR}-client-{suffix}"
    cert = certs.get(secret)
    check(cert is not None and cert["spec"]["usages"] == ["client auth"] and cert["spec"]["secretName"] == secret,
          f"{dep_name}: client Certificate {secret}")
    if cert is not None:
        check(cert["spec"]["issuerRef"] == server["spec"]["issuerRef"], f"{dep_name}: same issuer as the collector")
    dep = deps.get(dep_name)
    check(dep is not None, f"{dep_name}: renders")
    if dep is None:
        continue
    pvols = {v["name"]: v for v in dep["spec"]["template"]["spec"].get("volumes", [])}
    check(pvols.get("otel-client-tls", {}).get("secret", {}).get("secretName") == secret, f"{dep_name}: Secret volume {secret}")
    # The document extractor sidecar is built with the gRPC exporter (#3899)
    # and mounts its OWN pair (checked below), not the worker's.
    exporting = [c for c in containers(dep) if env_of(c, cms).get("OTEL_EXPORTER_OTLP_ENDPOINT")]
    check(bool(exporting), f"{dep_name}: has an exporting container")
    for c in exporting:
        env = env_of(c, cms)
        m = {x["name"]: x for x in c.get("volumeMounts", [])}
        mount = m.get("otel-client-tls-extractor" if c["name"] == "doc-extractor" else "otel-client-tls", {})
        check(mount.get("mountPath") == "/etc/elitea/otel-client", f"{dep_name}/{c['name']}: Secret mounted")
        check(all(env.get(k) == v for k, v in VARS.items()), f"{dep_name}/{c['name']}: the protocol and the three OTLP certificate variables")
        check(env.get("OTEL_EXPORTER_OTLP_ENDPOINT") == f"https://{COLLECTOR}:4317", f"{dep_name}/{c['name']}: endpoint is https on the gRPC port")

# #3899: every container given OTEL_EXPORTER_OTLP_PROTOCOL=grpc runs an image
# built with the OTLP/gRPC exporter. Without it the exporter refuses to start
# ("this build has no OTLP/gRPC exporter") and the container exports nothing.
# A Rust image is named here with the manifest whose features decide it; a
# container whose image is in neither list fails the test until it is classified.
RUST_IMAGES = {
    # image -> (manifest, how it links the exporter: through the sidecar crate's telemetry-grpc feature, or opentelemetry-otlp's grpc-tonic)
    "elitea-doc-extractor": ("services/elitea-doc-extractor/Cargo.toml", "sidecar"),
    "elitea-vector": ("services/elitea-vector/Cargo.toml", "sidecar"),
    "elitea-deepwiki-engine-native": ("services/elitea-deepwiki-engine/Cargo.toml", "sidecar"),
    "elitea-inventory-engine": ("services/elitea-inventory-engine/Cargo.toml", "sidecar"),
    "elitea-worker-rust": ("services/elitea-worker-rust/Cargo.toml", "otlp"),
}
# Images built from a Go module: the Go exporter reads the protocol itself.
GO_IMAGES = {"elitea-main", "elitea-scheduler", "elitea-llm-gateway", "elitea-egress-proxy", "elitea-subapp-host"}
REPO = os.environ["REPO_ROOT"]

def has_grpc_exporter(manifest, how):
    """Whether the manifest links the OTLP/gRPC exporter. The sidecar crate's own default features
    carry telemetry-grpc, so naming the crate without `default-features = false` counts."""
    text = open(os.path.join(REPO, manifest)).read()
    if how == "otlp":
        return any(line.strip().startswith("opentelemetry-otlp") and '"grpc-tonic"' in line for line in text.splitlines())
    for line in text.splitlines():
        if line.strip().startswith("elitea-engine-sidecar"):
            return '"telemetry-grpc"' in line or "default-features = false" not in line
    return False

grpc_containers = 0
for dep_name, dep in deps.items():
    for c in containers(dep):
        if env_of(c, cms).get("OTEL_EXPORTER_OTLP_PROTOCOL") != "grpc":
            continue
        grpc_containers += 1
        image = c.get("image", "").rsplit("/", 1)[-1].split(":")[0].split("@")[0]
        if image in RUST_IMAGES:
            manifest, how = RUST_IMAGES[image]
            check(has_grpc_exporter(manifest, how), f"{dep_name}/{c['name']}: image {image} is built with the OTLP/gRPC exporter ({manifest})")
        else:
            check(image in GO_IMAGES, f"{dep_name}/{c['name']}: image {image} is classified (RUST_IMAGES or GO_IMAGES)")
check(grpc_containers > 0, "the gRPC-protocol containers were found")
check(any(c["name"] == "doc-extractor" and env_of(c, cms).get("OTEL_EXPORTER_OTLP_PROTOCOL") == "grpc"
          for dep in deps.values() for c in containers(dep)), "the document extractor is among them")

# #3899: the extractor has its own client certificate, and only it mounts it.
ext_secret = f"{COLLECTOR}-client-doc-extractor"
ext_cert = certs.get(ext_secret)
check(ext_cert is not None and ext_cert["spec"]["commonName"] == "elitea-doc-extractor"
      and ext_cert["spec"]["usages"] == ["client auth"], "doc-extractor: its own client Certificate (commonName elitea-doc-extractor)")
check(ext_cert is not None and ext_cert["metadata"]["annotations"].get("argocd.argoproj.io/sync-wave")
      == certs[f"{COLLECTOR}-client-worker"]["metadata"]["annotations"].get("argocd.argoproj.io/sync-wave"),
      "doc-extractor: its Certificate is in the same sync wave as the other clients")
wspec = deps["elitea-worker"]["spec"]["template"]["spec"]
wvols = {v["name"]: v.get("secret", {}).get("secretName") or "" for v in wspec.get("volumes", [])}
for c in wspec["containers"]:
    mounted = {wvols.get(x["name"]) for x in c.get("volumeMounts", []) if (wvols.get(x["name"]) or "").startswith(f"{COLLECTOR}-client-")}
    if c["name"] == "doc-extractor":
        check(mounted == {ext_secret}, f"doc-extractor mounts only its own client Secret (got {sorted(mounted)})")
    else:
        check(ext_secret not in mounted, f"{c['name']}: does not mount the extractor's client Secret")
for secret, cert in certs.items():
    if secret.startswith(f"{COLLECTOR}-client-"):
        check(not cert["spec"].get("dnsNames") and not cert["spec"].get("uris"), f"{secret}: no dnsNames and no uris (no other mTLS service accepts it)")

main_env = env_of(deps["elitea-main"]["spec"]["template"]["spec"]["containers"][0], cms)
check(main_env.get("ELITEA_TRACING_COLLECTOR_ENDPOINT") == f"http://{COLLECTOR}:4318", "elitea-main: browser relay keeps the HTTP port")

np = nps[f"{COLLECTOR}-netpol"]["spec"]
rules = {r["ports"][0]["port"]: r for r in np.get("ingress", [])}
check(sorted(rules) == [4317, 4318] and all(len(r["ports"]) == 1 for r in rules.values()), "netpol: one rule per port")
http_from = rules.get(4318, {}).get("from", [])
check(len(http_from) == 1 and http_from[0]["podSelector"]["matchLabels"].get("app.kubernetes.io/name") == "elitea-main",
      "netpol: the HTTP port admits elitea-main only")
grpc_names = set()
for peer in rules.get(4317, {}).get("from", []):
    ps = peer.get("podSelector", {})
    if ps.get("matchLabels", {}).get("app.kubernetes.io/name"):
        grpc_names.add(ps["matchLabels"]["app.kubernetes.io/name"])
    for e in ps.get("matchExpressions", []):
        grpc_names.update(e.get("values", []))
pod_names = {deps[d]["spec"]["template"]["metadata"]["labels"]["app.kubernetes.io/name"] for d in EXPORTERS if d in deps}
check(pod_names <= grpc_names, f"netpol: the gRPC port admits every exporter (missing {sorted(pod_names - grpc_names)})")

sys.exit(1 if failures else 0)
PY
then ok "mtls render assertions"; else bad "mtls render assertions"; fi

echo "== mtls with global.otelEndpoint: the components export to that collector, with no internal client certificate"
render "${FULL[@]}" "${MTLS[@]}" --set-string global.otelEndpoint=https://tempo.example.invalid:4317 > "$TMP/external.yaml"
if grep -q "https://tempo.example.invalid:4317" "$TMP/external.yaml" \
  && ! grep -qE "OTEL_EXPORTER_OTLP_(PROTOCOL|CERTIFICATE|CLIENT_CERTIFICATE|CLIENT_KEY)|ELITEA_TRACING_COLLECTOR_ENDPOINT|otel-collector-client-|otel-client-tls" "$TMP/external.yaml"; then
  ok "external endpoint kept; no client certificate, variable, mount or relay override"
else
  bad "global.otelEndpoint with mtls still renders client certificate material or the relay override: $(grep -nE 'OTEL_EXPORTER_OTLP_(CERTIFICATE|CLIENT_)|ELITEA_TRACING_COLLECTOR_ENDPOINT|otel-collector-client-|otel-client-tls' "$TMP/external.yaml" | head -3)"
fi

echo "== mtls keeps the operator's numbers (the config is re-serialised to add the tls block)"
cat > "$TMP/numbers.yaml" <<'YAML'
otelCollector:
  config: |
    receivers:
      otlp:
        protocols:
          grpc:
            endpoint: 0.0.0.0:4317
    processors:
      batch:
        send_batch_size: 1000000
        send_batch_max_size: 123456789012
    exporters:
      debug: {}
    service:
      pipelines:
        traces: {receivers: [otlp], processors: [batch], exporters: [debug]}
YAML
render "${SMALL[@]}" "${MTLS[@]}" -f "$TMP/numbers.yaml" --show-only templates/otelCollector/configmap.yaml > "$TMP/numbers-out.yaml"
if grep -q "send_batch_size: 1000000$" "$TMP/numbers-out.yaml" && grep -q "send_batch_max_size: 123456789012$" "$TMP/numbers-out.yaml" \
  && ! grep -qE "[0-9]e\+[0-9]" "$TMP/numbers-out.yaml"; then
  ok "large integers survive the re-serialisation"
else
  bad "a number changed form: $(grep -n "send_batch" "$TMP/numbers-out.yaml")"
fi

echo "== otelCollector.mtls.defaultMode sets every certificate volume's mode (288 = 0440; --set reads 0440 as a string)"
render "${FULL[@]}" "${MTLS[@]}" --set otelCollector.mtls.defaultMode=288 > "$TMP/mode.yaml"
if "$PYTHON" - "$TMP/mtls.yaml" "$TMP/mode.yaml" <<'PY'
import sys, yaml
def modes(path):
    out = []
    for d in yaml.safe_load_all(open(path)):
        if not d or d.get("kind") != "Deployment":
            continue
        for v in d["spec"]["template"]["spec"].get("volumes", []):
            secret = v.get("secret") or {}
            name = secret.get("secretName", "")
            if "otel-collector-client-" in name or name.endswith("otel-collector-server-tls"):
                out.append(secret.get("defaultMode"))
    return out
default, tightened = modes(sys.argv[1]), modes(sys.argv[2])
assert len(default) >= 8 and set(default) == {0o444}, default
assert len(tightened) == len(default) and set(tightened) == {0o440}, tightened
PY
then ok "0444 by default, 0440 when set, on the collector and every exporter"
else bad "certificate volume modes do not follow otelCollector.mtls.defaultMode"; fi

echo
echo "render-otel-collector-mtls: $PASS passed, $FAIL failed"
if [ "$PASS" -lt 12 ]; then echo "render-otel-collector-mtls: fewer assertions than expected ran" >&2; exit 1; fi
[ "$FAIL" -eq 0 ]
