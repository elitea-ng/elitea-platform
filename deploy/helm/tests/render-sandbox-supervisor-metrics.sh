#!/usr/bin/env bash
# render-sandbox-supervisor-metrics.sh — the sandbox supervisor's metrics
# endpoint (ADR-0058 E8.19, #2691) renders as a port on the pod address and
# one NetworkPolicy rule that admits the scraper only.
#
#   * sandboxKubernetes.supervisor.metrics on (the default): the supervisor container
#     declares the `metrics` port beside its profile ports, and
#     ELITEA_SUPERVISOR_METRICS_ADDR binds the POD address (status.podIP).
#   * networkPolicies.metricsFrom set: the supervisor's NetworkPolicy keeps
#     its profile rule unchanged and has ONE more rule, the metrics port from
#     exactly those peers.
#   * metricsFrom empty: no metrics rule (a rule with an empty `from` would
#     admit every source).
#   * metrics off: no port, no variable, no rule, even with
#     metricsFrom set.
#   * a metrics port equal to a profile port is refused.
#   * the same values render the same bytes twice.
#
# Run: deploy/helm/tests/render-sandbox-supervisor-metrics.sh
#      (helm + python3 + PyYAML)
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

# The render-sandbox-kubernetes.sh supervisor base.
RENDER=(
  -f "$CHART/values-standalone.yaml" -f "$CHART/../tests/fixtures/network-peers.yaml" --namespace platform
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true
  --set sandboxKubernetes.enabled=true
  --set sandboxKubernetes.executionNamespace=code-execution
  --set sandboxKubernetes.supervisor.enabled=true
  --set sandboxKubernetes.supervisor.materialSecret=sandbox-material
  --set 'sandboxKubernetes.supervisor.profiles[0].file=deno.json'
  --set 'sandboxKubernetes.supervisor.profiles[0].port=9446'
  --set 'sandboxKubernetes.supervisor.profiles[1].file=rust.json'
  --set 'sandboxKubernetes.supervisor.profiles[1].port=9447'
  --set sandboxKubernetes.supervisor.image=registry/supervisor@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
)
METRICS=(--set sandboxKubernetes.supervisor.metrics.enabled=true)
OFF=(--set sandboxKubernetes.supervisor.metrics.enabled=false)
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
dep = next(d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == "elitea-sandbox-supervisor")
c = next(x for x in dep["spec"]["template"]["spec"]["containers"] if x["name"] == "supervisor")
env = {e["name"]: e for e in c.get("env") or []}
ports = c.get("ports") or []
profile_ports = [p for p in ports if p["name"].startswith("profile-")]
assert [p["containerPort"] for p in profile_ports] == [9446, 9447], f"profile ports changed: {ports}"
metrics = [p for p in ports if p["name"] == "metrics"]
policy = next(d for d in docs if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == "elitea-sandbox-supervisor-netpol")
ingress = policy["spec"].get("ingress") or []
assert ingress, "the profile rule is gone"
profile_rule = ingress[0]
assert [p["port"] for p in profile_rule["ports"]] == [9446, 9447], f"profile rule {profile_rule}"
extra = ingress[1:]
if want_port == "off":
    assert not metrics, f"a metrics port with metrics off: {ports}"
    assert "ELITEA_SUPERVISOR_METRICS_ADDR" not in env, "ELITEA_SUPERVISOR_METRICS_ADDR set with metrics off"
    assert not extra, f"a metrics rule with metrics off: {extra}"
    sys.exit(0)
port = int(want_port)
assert metrics == [{"name": "metrics", "containerPort": port, "protocol": "TCP"}], f"supervisor ports {ports}"
addr = env.get("ELITEA_SUPERVISOR_METRICS_ADDR", {}).get("value")
assert addr == f"$(ELITEA_POD_IP):{port}", f"ELITEA_SUPERVISOR_METRICS_ADDR is {addr}"
pod_ip = env.get("ELITEA_POD_IP", {}).get("valueFrom", {}).get("fieldRef", {}).get("fieldPath")
assert pod_ip == "status.podIP", f"ELITEA_POD_IP is {env.get('ELITEA_POD_IP')}"
names = [e["name"] for e in c["env"]]
assert names.index("ELITEA_POD_IP") < names.index("ELITEA_SUPERVISOR_METRICS_ADDR"), "ELITEA_POD_IP must precede its use"
assert all(port not in [p["port"] for p in rule["ports"]] for rule in ingress[:1]), "the profile rule admits the metrics port"
if want_rule:
    scraper = [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "monitoring"}},
                "podSelector": {"matchLabels": {"app.kubernetes.io/name": "prometheus"}}}]
    assert extra == [{"ports": [{"port": port, "protocol": "TCP"}], "from": scraper}], f"metrics rule {extra}"
else:
    assert not extra, f"a metrics rule without metricsFrom: {extra}"
PY
}

echo "== metrics off, scraper configured =="
if render off "${OFF[@]}" "${SCRAPER[@]}"; then
  if out="$(check "$TMP/off.yaml" off no 2>&1)"; then ok "no port, no variable, no metrics rule"
  else bad "$out"; fi
else bad "the supervisor does not render: $(tail -1 "$TMP/off.err")"; fi

echo "== metrics on (the default), no scraper configured =="
if render plain; then
  if out="$(check "$TMP/plain.yaml" 9465 no 2>&1)"; then ok "the metrics port on the pod address, and no metrics rule"
  else bad "$out"; fi
else bad "the supervisor does not render with metrics on: $(tail -1 "$TMP/plain.err")"; fi

echo "== metrics on, networkPolicies.metricsFrom set =="
if render scraped "${METRICS[@]}" "${SCRAPER[@]}"; then
  if out="$(check "$TMP/scraped.yaml" 9465 yes 2>&1)"; then ok "one more rule: the metrics port from the scraper only"
  else bad "$out"; fi
else bad "the supervisor does not render with metricsFrom: $(tail -1 "$TMP/scraped.err")"; fi

echo "== the same values render the same bytes twice =="
if render again "${METRICS[@]}" "${SCRAPER[@]}" && cmp -s "$TMP/scraped.yaml" "$TMP/again.yaml"; then
  ok "two renders are byte-identical"
else bad "two renders differ: $(diff "$TMP/scraped.yaml" "$TMP/again.yaml" | head -5)"; fi

echo "== sandboxKubernetes.supervisor.metrics.port moves together =="
if render moved "${METRICS[@]}" "${SCRAPER[@]}" --set sandboxKubernetes.supervisor.metrics.port=9500; then
  if out="$(check "$TMP/moved.yaml" 9500 yes 2>&1)"; then ok "port, variable and rule follow the port value"
  else bad "$out"; fi
else bad "the supervisor does not render with port 9500: $(tail -1 "$TMP/moved.err")"; fi

echo "== a metrics port equal to a profile port is refused =="
if render clash "${METRICS[@]}" --set sandboxKubernetes.supervisor.metrics.port=9446; then
  bad "metrics.port=9446 (a profile port) rendered"
elif grep -qF "must differ from every profile port" "$TMP/clash.err"; then
  ok "refused, naming the profile port clash"
else
  bad "refused for another reason: $(tail -1 "$TMP/clash.err")"
fi

echo "== a port that is not a number is refused =="
if render badport "${METRICS[@]}" --set-string sandboxKubernetes.supervisor.metrics.port=metrics; then
  bad "metrics.port=metrics rendered"
elif grep -qF "sandboxKubernetes.supervisor.metrics.port" "$TMP/badport.err"; then
  ok "refused, naming sandboxKubernetes.supervisor.metrics.port"
else
  bad "refused without naming the value: $(tail -1 "$TMP/badport.err")"
fi

echo
echo "render-sandbox-supervisor-metrics: $PASS passed, $FAIL failed (floor $EXPECTED_ASSERTIONS)"
if [ $((PASS + FAIL)) -lt "$EXPECTED_ASSERTIONS" ]; then
  echo "render-sandbox-supervisor-metrics: fewer assertions ran than the source holds" >&2
  exit 1
fi
[ "$FAIL" -eq 0 ]
