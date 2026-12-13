#!/usr/bin/env bash
# render-otel-collector.sh — the collector's pipelines come from values
# (ADR-0058 §11, E8.15, #2453).
#
#   1. Exporters for every signal: three pipelines (traces, metrics, logs),
#      each otlp -> memory_limiter, batch -> the listed exporters; no debug
#      exporter anywhere.
#   2. No exporter: only the traces pipeline, into nop; no debug exporter.
#   3. otelCollector.config set: the ConfigMap carries that string and
#      nothing generated.
#   4. A header from a Secret: the config holds ${env:NAME}, the collector
#      container sets NAME from the Secret key, and no literal header value
#      can be rendered (a `value` is refused).
#   5. otelCollector.debug.enabled adds debug to the traces pipeline only.
#   6. Bad values are refused with the key to fix, including a header
#      repeated within one exporter and, with otelCollector.config set, a
#      malformed header (its env item still renders).
#   7. Two renders are byte-identical; a changed exporter changes the pod's
#      config checksum.
#   8. deploy/otel-collector-config.yaml (compose) names the same pipelines.
#
# The collector's own `validate` of these configs is
# scripts/ci/otel-collector-validate.mjs (needs docker).
#
# Run: deploy/helm/tests/render-otel-collector.sh   (helm + python3 + PyYAML)
set -euo pipefail

DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
CHART="$DIR/helm/elitea"
TESTS="$DIR/helm/tests"
HELM="${HELM:-helm}"
PYTHON="${PYTHON:-python3}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

PASS=0
FAIL=0
ok()  { PASS=$((PASS+1)); echo "  ok: $1"; }
bad() { FAIL=$((FAIL+1)); echo "  FAIL: $1" >&2; }

BASE=(-f "$TESTS/fixtures/features-off.yaml"
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)

render() { "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea "${BASE[@]}" "$@" --show-only templates/otelCollector/configmap.yaml --show-only templates/otelCollector/deployment.yaml; }

cat > "$TMP/all.yaml" <<'YAML'
otelCollector:
  exporters:
    tempo:
      endpoint: tempo.example.invalid:4317
      signals: [traces]
      tls: {insecure: true}
    vendor:
      protocol: http
      endpoint: https://otlp.vendor.example.invalid
      signals: [traces, metrics, logs]
      headers:
        - name: Authorization
          secretName: otlp-vendor
          secretKey: authorization
      settings:
        compression: gzip
YAML

render > "$TMP/none.yaml"
render -f "$TMP/all.yaml" > "$TMP/all-out.yaml"
render -f "$TMP/all.yaml" > "$TMP/all-out2.yaml"
render --set otelCollector.debug.enabled=true > "$TMP/debug.yaml"
render -f "$TMP/all.yaml" --set-string otelCollector.exporters.tempo.endpoint=tempo2.example.invalid:4317 > "$TMP/changed.yaml"
cat > "$TMP/hatch.yaml" <<'YAML'
otelCollector:
  exporters:
    vendor:
      endpoint: otlp.vendor.example.invalid:4317
      signals: [traces]
  config: |
    receivers:
      otlp:
        protocols:
          grpc:
            endpoint: 0.0.0.0:4317
    exporters:
      otlp/operator-own:
        endpoint: operator.example.invalid:4317
    service:
      pipelines:
        traces:
          receivers: [otlp]
          exporters: [otlp/operator-own]
YAML
render -f "$TMP/hatch.yaml" > "$TMP/hatch-out.yaml"

if cmp -s "$TMP/all-out.yaml" "$TMP/all-out2.yaml"; then ok "two renders are byte-identical"; else bad "two renders differ"; fi

if "$PYTHON" - "$TMP" "$DIR/otel-collector-config.yaml" <<'PY'
import os, sys, yaml

tmp, compose_path = sys.argv[1], sys.argv[2]
failures = []
def check(cond, msg):
    print(("  ok: " if cond else "  FAIL: ") + msg)
    if not cond:
        failures.append(msg)

def load(name):
    docs = [d for d in yaml.safe_load_all(open(os.path.join(tmp, name))) if d]
    cm = next(d for d in docs if d["kind"] == "ConfigMap")
    dep = next(d for d in docs if d["kind"] == "Deployment")
    raw = cm["data"]["otel-collector-config.yaml"]
    return raw, yaml.safe_load(raw), dep

def exporters_in_pipelines(cfg):
    return {name: p.get("exporters", []) for name, p in cfg["service"]["pipelines"].items()}

# 1. every signal
raw, cfg, dep = load("all-out.yaml")
pipes = cfg["service"]["pipelines"]
check(sorted(pipes) == ["logs", "metrics", "traces"], f"all: three pipelines (got {sorted(pipes)})")
for name, p in pipes.items():
    check(p["receivers"] == ["otlp"], f"all/{name}: receives otlp")
    check(p["processors"] == ["memory_limiter", "batch"], f"all/{name}: memory_limiter first, then batch")
check(pipes["traces"]["exporters"] == ["otlp_grpc/tempo", "otlp_http/vendor"], "all/traces: both exporters")
check(pipes["metrics"]["exporters"] == ["otlp_http/vendor"] and pipes["logs"]["exporters"] == ["otlp_http/vendor"],
      "all/metrics, logs: the exporter that lists them")
check("debug" not in cfg["exporters"] and all("debug" not in e for e in exporters_in_pipelines(cfg).values()),
      "all: no debug exporter")
check(cfg["exporters"]["otlp_grpc/tempo"] == {"endpoint": "tempo.example.invalid:4317", "tls": {"insecure": True}},
      "all: the gRPC exporter with its TLS option")
check(cfg["exporters"]["otlp_http/vendor"].get("compression") == "gzip", "all: an extra setting reaches the exporter")

# 4. the Secret header
check(cfg["exporters"]["otlp_http/vendor"]["headers"] == {"Authorization": "${env:OTELCOL_HEADER_VENDOR_0}"},
      "header: the config holds an env reference")
container = dep["spec"]["template"]["spec"]["containers"][0]
env = {e["name"]: e for e in container.get("env", [])}
ref = env.get("OTELCOL_HEADER_VENDOR_0", {}).get("valueFrom", {}).get("secretKeyRef", {})
check(ref == {"name": "otlp-vendor", "key": "authorization"}, "header: the container sets it from the Secret key")
check("otlp-vendor" not in raw and "secretKey" not in raw, "header: the ConfigMap names no Secret")

# 2. no exporter
raw, cfg, dep = load("none.yaml")
check(sorted(cfg["service"]["pipelines"]) == ["traces"], "none: the traces pipeline only")
check(cfg["service"]["pipelines"]["traces"]["exporters"] == ["nop"], "none: traces export to nop")
check(sorted(cfg["exporters"]) == ["nop"], "none: no debug exporter, nop only")
check("env" not in dep["spec"]["template"]["spec"]["containers"][0], "none: no header env")

# 5. debug for troubleshooting
raw, cfg, dep = load("debug.yaml")
check(cfg["service"]["pipelines"]["traces"]["exporters"] == ["debug"], "debug.enabled: debug on traces (no nop needed)")
check(sorted(cfg["service"]["pipelines"]) == ["traces"], "debug.enabled: no other pipeline")

# 3. the escape hatch
raw, cfg, dep = load("hatch-out.yaml")
check(sorted(cfg["exporters"]) == ["otlp/operator-own"], "config set: only the operator's exporter")
check("memory_limiter" not in raw and "otlp_http/vendor" not in raw, "config set: nothing generated")
env = {e["name"] for e in dep["spec"]["template"]["spec"]["containers"][0].get("env", [])}
check(env == set(), "config set: the exporters without headers add no env")

# 7. checksum
def checksum(name):
    _, _, d = load(name)
    return d["spec"]["template"]["metadata"]["annotations"]["checksum/config"]
check(checksum("all-out.yaml") != checksum("changed.yaml"), "a changed exporter changes the config checksum")
check(checksum("all-out.yaml") != checksum("none.yaml"), "adding exporters changes the config checksum")

# 8. compose agrees
compose = yaml.safe_load(open(compose_path))
check(sorted(compose["service"]["pipelines"]) == ["logs", "metrics", "traces"],
      "compose: the same pipeline names as the chart")
check(all(p["processors"] == ["memory_limiter", "batch"] for p in compose["service"]["pipelines"].values()),
      "compose: the same processors")

sys.exit(1 if failures else 0)
PY
then ok "pipeline render assertions"; else bad "pipeline render assertions"; fi

echo "== bad values are refused with the key to fix"
refused() {
  local want="$1"; shift
  local show="${SHOW:-templates/otelCollector/configmap.yaml}"
  if out="$("$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea "${BASE[@]}" "$@" --show-only "$show" 2>&1)"; then
    bad "rendered: $*"
  elif printf '%s' "$out" | grep -qF "$want"; then
    ok "refused naming $want"
  else
    bad "refused without naming $want: $(printf '%s' "$out" | grep -i error | head -2)"
  fi
}
refused "headers[0] sets value" -f "$TMP/all.yaml" --set-string 'otelCollector.exporters.vendor.headers[0].value=Bearer literal-token'
refused "otelCollector.exporters.bad.signals is empty" --set-string otelCollector.exporters.bad.endpoint=x:4317
refused "otelCollector.exporters.bad.signals has" --set-string otelCollector.exporters.bad.endpoint=x:4317 --set 'otelCollector.exporters.bad.signals={spans}'
refused "otelCollector.exporters.bad.protocol" --set-string otelCollector.exporters.bad.endpoint=x:4317 --set 'otelCollector.exporters.bad.signals={traces}' --set-string otelCollector.exporters.bad.protocol=udp
refused "otelCollector.exporters.bad.endpoint is required" --set 'otelCollector.exporters.bad.signals={traces}'
refused "otelCollector.exporters.bad.tls.verify" --set-string otelCollector.exporters.bad.endpoint=x:4317 --set 'otelCollector.exporters.bad.signals={traces}' --set otelCollector.exporters.bad.tls.verify=true
refused "the name must be" --set-string otelCollector.exporters.Bad_Name.endpoint=x:4317 --set 'otelCollector.exporters.Bad_Name.signals={traces}'
refused "otelCollector.exporters.bad.signals must be a list" --set-string otelCollector.exporters.bad.endpoint=x:4317 --set-string otelCollector.exporters.bad.signals=traces
refused "repeats the header" -f "$TMP/all.yaml" --set-string 'otelCollector.exporters.vendor.headers[1].name=authorization' --set-string 'otelCollector.exporters.vendor.headers[1].secretName=other' --set-string 'otelCollector.exporters.vendor.headers[1].secretKey=k'
# With otelCollector.config set the header env items still render, so the
# header rules hold there too.
SHOW=templates/otelCollector/deployment.yaml refused "headers[0] sets value" -f "$TMP/hatch.yaml" --set-string 'otelCollector.exporters.vendor.headers[0].name=Authorization' --set-string 'otelCollector.exporters.vendor.headers[0].secretName=s' --set-string 'otelCollector.exporters.vendor.headers[0].secretKey=k' --set-string 'otelCollector.exporters.vendor.headers[0].value=literal'
SHOW=templates/otelCollector/deployment.yaml refused "headers[0] needs name, secretName and secretKey" -f "$TMP/hatch.yaml" --set-string 'otelCollector.exporters.vendor.headers[0].name=Authorization'

echo
echo "render-otel-collector: $PASS passed, $FAIL failed"
if [ "$PASS" -lt 9 ]; then echo "render-otel-collector: fewer assertions than expected ran" >&2; exit 1; fi
[ "$FAIL" -eq 0 ]
