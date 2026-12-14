#!/usr/bin/env bash
# render-worker-metrics.sh — the worker's metrics endpoint (ADR-0058 E8.9,
# #2443) renders as a port on the pod address and one NetworkPolicy rule.
#
#   * worker.metrics on (the default): the worker container declares the
#     `metrics` port, and ELITEA_WORKER_METRICS_ADDR binds the POD address
#     (status.podIP), not every interface.
#   * networkPolicies.metricsFrom set: the worker's NetworkPolicy has exactly
#     ONE ingress rule, that port from exactly those peers. Nothing else.
#   * metricsFrom empty: no ingress rule at all (a rule with an empty `from`
#     would admit every source).
#   * worker.metrics.enabled=false: no port, no variable, no rule, even with
#     metricsFrom set.
#   * worker.metrics.port moves the port, the variable and the rule together.
#
# Run: deploy/helm/tests/render-worker-metrics.sh   (helm + python3 + PyYAML)
set -euo pipefail

DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
REPO_ROOT="$(cd "$DIR/.." && pwd)"
# shellcheck source=../../../scripts/lib/assertion-floor.sh
. "${REPO_ROOT}/scripts/lib/assertion-floor.sh"

HELM="${HELM:-helm}"
PYTHON="${PYTHON:-python3}"
CHART="$DIR/helm/elitea"
PASS=0
FAIL=0

# Each assertion below holds exactly one accepting arm (see
# scripts/lib/assertion-floor.sh), so the accepting arms are the assertions.
ASSERTION_SITE_PATTERN='(^|[^[:alnum:]_])ok[[:space:]]+"'
EXPECTED_ASSERTIONS="$(derive_assertion_floor "$0" "$ASSERTION_SITE_PATTERN")"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

ok()  { PASS=$((PASS+1)); echo "  ok: $1"; }
bad() { FAIL=$((FAIL+1)); echo "  FAIL: $1" >&2; }

# The render-worker.sh base: values-standalone.yaml supplies the runtime plane
# the worker requires; the gateway postures are render-only values.
RENDER=(
  -f "$CHART/values-standalone.yaml" -f "$CHART/../tests/fixtures/network-peers.yaml"
  --set worker.enabled=true
  --set main.runtime.indexIngestDispatch.enabled=false --set-string main.runtime.indexIngestDispatch.commandStream=
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://ci-render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true
)
SCRAPER=(--set 'networkPolicies.metricsFrom[0].namespaceSelector.matchLabels.kubernetes\.io/metadata\.name=monitoring'
  --set 'networkPolicies.metricsFrom[0].podSelector.matchLabels.app\.kubernetes\.io/name=prometheus')

render() {  # render <name> args...
  local name="$1"; shift
  "$HELM" template --api-versions cert-manager.io/v1 t "$CHART" "${RENDER[@]}" "$@" >"$TMP/$name.yaml" 2>"$TMP/$name.err"
}

# check <file> <want port or "off"> <want rule: yes|no>
check() {
  "$PYTHON" - "$@" <<'PY'
import sys, yaml
path, want_port, want_rule = sys.argv[1], sys.argv[2], sys.argv[3] == "yes"
docs = [d for d in yaml.safe_load_all(open(path)) if d]
dep = next(d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == "elitea-worker")
c = next(x for x in dep["spec"]["template"]["spec"]["containers"] if x["name"] == "worker")
env = {e["name"]: e for e in c.get("env", [])}
ports = c.get("ports") or []
policy = next(d for d in docs if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == "elitea-worker-netpol")
ingress = policy["spec"].get("ingress") or []
if want_port == "off":
    assert not ports, f"the worker declares ports with metrics off: {ports}"
    assert "ELITEA_WORKER_METRICS_ADDR" not in env, "ELITEA_WORKER_METRICS_ADDR set with metrics off"
    assert not ingress, f"ingress rules with metrics off: {ingress}"
    sys.exit(0)
port = int(want_port)
assert ports == [{"name": "metrics", "containerPort": port, "protocol": "TCP"}], f"worker ports {ports}"
addr = env.get("ELITEA_WORKER_METRICS_ADDR", {}).get("value")
assert addr == f"$(ELITEA_POD_IP):{port}", f"ELITEA_WORKER_METRICS_ADDR is {addr}"
pod_ip = env.get("ELITEA_POD_IP", {}).get("valueFrom", {}).get("fieldRef", {}).get("fieldPath")
assert pod_ip == "status.podIP", f"ELITEA_POD_IP is {env.get('ELITEA_POD_IP')}"
names = [e["name"] for e in c["env"]]
assert names.index("ELITEA_POD_IP") < names.index("ELITEA_WORKER_METRICS_ADDR"), "ELITEA_POD_IP must precede its use"
if want_rule:
    scraper = [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "monitoring"}},
                "podSelector": {"matchLabels": {"app.kubernetes.io/name": "prometheus"}}}]
    assert ingress == [{"ports": [{"port": port, "protocol": "TCP"}], "from": scraper}], f"ingress {ingress}"
else:
    assert not ingress, f"ingress rules without metricsFrom: {ingress}"
assert "Ingress" in policy["spec"]["policyTypes"], policy["spec"]["policyTypes"]
PY
}

echo "== metrics on, no scraper configured =="
if render plain; then
  if out="$(check "$TMP/plain.yaml" 9464 no 2>&1)"; then ok "the metrics port on the pod address, and no ingress rule"
  else bad "$out"; fi
else bad "the worker does not render: $(tail -1 "$TMP/plain.err")"; fi

echo "== metrics on, networkPolicies.metricsFrom set =="
if render scraped "${SCRAPER[@]}"; then
  if out="$(check "$TMP/scraped.yaml" 9464 yes 2>&1)"; then ok "one ingress rule: the metrics port from the scraper only"
  else bad "$out"; fi
else bad "the worker does not render with metricsFrom: $(tail -1 "$TMP/scraped.err")"; fi

echo "== worker.metrics.port moves together =="
if render moved "${SCRAPER[@]}" --set worker.metrics.port=9500; then
  if out="$(check "$TMP/moved.yaml" 9500 yes 2>&1)"; then ok "port, variable and rule follow worker.metrics.port"
  else bad "$out"; fi
else bad "the worker does not render with worker.metrics.port=9500: $(tail -1 "$TMP/moved.err")"; fi

echo "== metrics off =="
if render off "${SCRAPER[@]}" --set worker.metrics.enabled=false; then
  if out="$(check "$TMP/off.yaml" off no 2>&1)"; then ok "no port, no variable, no ingress rule"
  else bad "$out"; fi
else bad "the worker does not render with metrics off: $(tail -1 "$TMP/off.err")"; fi

echo "== a port that is not a number is refused =="
if render badport --set-string worker.metrics.port=metrics; then
  bad "worker.metrics.port=metrics rendered"
elif grep -qF "worker.metrics.port" "$TMP/badport.err"; then
  ok "refused, naming worker.metrics.port"
else
  bad "refused without naming worker.metrics.port: $(tail -1 "$TMP/badport.err")"
fi

echo "== a port above 65535 is refused"
if render bigport --set worker.metrics.port=90000; then
  bad "worker.metrics.port=90000 rendered"
elif grep -qF "worker.metrics.port must be at most 65535" "$TMP/bigport.err"; then
  ok "refused, naming worker.metrics.port and its limit"
else
  bad "refused for another reason: $(tail -1 "$TMP/bigport.err")"
fi

echo
echo "render-worker-metrics: $PASS passed, $FAIL failed (floor $EXPECTED_ASSERTIONS)"
if [ $((PASS + FAIL)) -lt "$EXPECTED_ASSERTIONS" ]; then
  echo "render-worker-metrics: fewer assertions ran than the source holds" >&2
  exit 1
fi
[ "$FAIL" -eq 0 ]
