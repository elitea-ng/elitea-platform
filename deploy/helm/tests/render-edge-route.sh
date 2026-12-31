#!/usr/bin/env bash
# render-edge-route.sh — one edge route (#1359 P3).
#
# elitea-main is the browser edge in a cluster too: it redirects `/` to
# `/app/`, relays `/app…` and `/docs…` to elitea-web (ELITEA_WEB_UPSTREAM) and
# keeps the MCP server and its own file servers under `/app`. So the chart's
# Ingress or HTTPRoute must be ONE `/` rule to elitea-main, with no
# RegularExpression match (the MCP carve-out it once needed is Go now) and no
# rule naming elitea-web.
#
# Asserted on the RENDERED YAML:
#   1. the HTTPRoute: one route, one rule, PathPrefix `/`, backend elitea-main,
#      no RegularExpression, no redirect filter, the identity strip kept;
#   2. the Ingress: one path `/` to elitea-main, nothing to elitea-web;
#   3. ELITEA_WEB_UPSTREAM names the web Service when web is rendered, and is
#      absent when it is not;
#   4. with the edge on or off, the startup and readiness probes are httpGets
#      on elitea-main's admin port (no exec probe starts the binary), liveness
#      stays an httpGet on /healthz of the public port, and the admin port is
#      on neither the Service nor the Ingress nor the HTTPRoute (#4847);
#   5. a probe path the admin listener does not answer is refused while
#      rendering, with the edge on or off;
#   6. no plain-Ingress identity-header acknowledgement is demanded any more.
#
# Usage: deploy/helm/tests/render-edge-route.sh
# Needs: helm, yq. No cluster, no network.
set -euo pipefail
# Every `helm template` here starts from the pre-S10 feature switches
# (fixtures/features-off.yaml: runtime, worker, vector, Qdrant, DeepWiki and
# Inventory off), prepended so that any values file or --set a render names
# wins; each render turns on what it tests. render-default-on.sh covers the
# shipped defaults.
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
_helm_bin="${HELM:-helm}"
helm() {
  if [ "${1:-}" = template ]; then shift; command "$_helm_bin" template -f "$FEATURES_OFF" "$@"
  else command "$_helm_bin" "$@"; fi
}
HELM=helm

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

for tool in helm yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-edge-route.sh needs $tool on PATH" >&2; exit 2; }
done

POSTURE=(--set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted
  --set 'networkPolicies.main.ingressFrom[0].podSelector.matchLabels.render-only=gateway')
HTTPROUTE=(--set main.ingress.enabled=true --set main.ingress.gatewayApi=true --set-string main.ingress.gateway.name=elitea)
INGRESS=(--set main.ingress.enabled=true --set main.ingress.gatewayApi=false --set 'main.ingress.hosts[0]=elitea.example.invalid')

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }
expect() { # expect LABEL GOT WANT
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1: got '$2', want '$3'"; fi
}
render() { # render NAME ARGS... -> $WORK/NAME.yaml
  local name="$1"; shift
  helm template --api-versions cert-manager.io/v1 t "$CHART" "${POSTURE[@]}" "$@" >"$WORK/$name.yaml" 2>"$WORK/$name.err" \
    || { fail "$name does not render: $(tail -1 "$WORK/$name.err")"; return 1; }
}
main_container() { # main_container FILE EXPR
  yq eval-all "select(.kind == \"Deployment\" and .metadata.name == \"elitea-main\") | .spec.template.spec.containers[0] | $2" "$1"
}

# ── 1. HTTPRoute ─────────────────────────────────────────────────────────────
if render httproute "${HTTPROUTE[@]}"; then
  f="$WORK/httproute.yaml"
  expect "one HTTPRoute" "$(yq eval-all '[select(.kind == "HTTPRoute")] | length' "$f")" "1"
  expect "one rule" "$(yq eval-all 'select(.kind == "HTTPRoute") | .spec.rules | length' "$f")" "1"
  expect "one match, PathPrefix /" "$(yq eval-all 'select(.kind == "HTTPRoute") | [.spec.rules[0].matches[].path | .type + " " + .value] | join(",")' "$f")" "PathPrefix /"
  expect "no RegularExpression match" "$(yq eval-all '[select(.kind == "HTTPRoute") | .spec.rules[].matches[].path | select(.type == "RegularExpression")] | length' "$f")" "0"
  expect "the only backend is elitea-main:8080" "$(yq eval-all 'select(.kind == "HTTPRoute") | [.spec.rules[].backendRefs[] | .name + ":" + (.port | tostring)] | join(",")' "$f")" "elitea-main:8080"
  expect "no filter but the header strip (the redirect is Go's)" "$(yq eval-all 'select(.kind == "HTTPRoute") | [.spec.rules[].filters[].type] | join(",")' "$f")" "RequestHeaderModifier"
  expect "the strip still removes X-Auth-Type" "$(yq eval-all 'select(.kind == "HTTPRoute") | [.spec.rules[0].filters[0].requestHeaderModifier.remove[] | select(. == "X-Auth-Type")] | length' "$f")" "1"
  expect "nothing routes to elitea-web" "$(grep -c 'name: elitea-web$' <(yq eval-all 'select(.kind == "HTTPRoute")' "$f") || true)" "0"
fi

# ── 2. Ingress ───────────────────────────────────────────────────────────────
if render ingress "${INGRESS[@]}"; then
  f="$WORK/ingress.yaml"
  expect "one Ingress" "$(yq eval-all '[select(.kind == "Ingress")] | length' "$f")" "1"
  expect "one path / to elitea-main" "$(yq eval-all 'select(.kind == "Ingress") | [.spec.rules[].http.paths[] | .path + " " + .pathType + " " + .backend.service.name] | join(",")' "$f")" "/ Prefix elitea-main"
fi

# ── 3 + 4. ELITEA_WEB_UPSTREAM and the probes ───────────────────────────────
if render edge-on "${HTTPROUTE[@]}"; then
  f="$WORK/edge-on.yaml"
  expect "ELITEA_WEB_UPSTREAM names the web Service" "$(main_container "$f" '.env[] | select(.name == "ELITEA_WEB_UPSTREAM") | .value')" "http://elitea-web:80"
  expect "the web Service exists on that port" "$(yq eval-all 'select(.kind == "Service" and .metadata.name == "elitea-web") | .spec.ports[0].port' "$f")" "80"
  expect "startup probe is an httpGet on the admin port" "$(main_container "$f" '.startupProbe.httpGet | .path + " " + .port')" "/startupz admin"
  expect "readiness probe is an httpGet on the admin port" "$(main_container "$f" '.readinessProbe.httpGet | .path + " " + .port')" "/readyz admin"
  expect "liveness stays an httpGet on /healthz of the public port" "$(main_container "$f" '.livenessProbe.httpGet | .path + " " + .port')" "/healthz http"
  expect "no exec probe on elitea-main" "$(main_container "$f" '[.startupProbe.exec, .readinessProbe.exec, .livenessProbe.exec] | map(select(. != null)) | length')" "0"
  expect "the probes' timeouts are the values defaults" "$(main_container "$f" '[.startupProbe.timeoutSeconds, .readinessProbe.timeoutSeconds, .livenessProbe.timeoutSeconds] | join(",")')" "3,3,3"
  expect "the admin port is named and 8081" "$(main_container "$f" '.ports[] | select(.name == "admin") | .containerPort')" "8081"
  expect "ELITEA_ADMIN_ADDR names that port" "$(main_container "$f" '.env[] | select(.name == "ELITEA_ADMIN_ADDR") | .value')" ":8081"
  expect "the admin port is not on the Service" "$(yq eval-all 'select(.kind == "Service" and .metadata.name == "elitea-main") | [.spec.ports[] | select(.name == "admin" or .port == 8081 or .targetPort == "admin" or .targetPort == 8081)] | length' "$f")" "0"
  expect "no route names the admin port" "$(yq eval-all 'select(.kind == "HTTPRoute" or .kind == "Ingress") | [.. | select(. == "admin" or . == 8081)] | length' "$f")" "0"
fi
if render edge-tuned "${HTTPROUTE[@]}" --set main.probes.startup.timeoutSeconds=7 --set main.probes.readiness.timeoutSeconds=9 \
    --set main.probes.liveness.timeoutSeconds=4 --set main.admin.port=9191; then
  f="$WORK/edge-tuned.yaml"
  expect "probe timeouts come from values" "$(main_container "$f" '[.startupProbe.timeoutSeconds, .readinessProbe.timeoutSeconds, .livenessProbe.timeoutSeconds] | join(",")')" "7,9,4"
  expect "main.admin.port moves the container port, the env and the probes together" "$(main_container "$f" '[(.ports[] | select(.name == "admin") | .containerPort), (.env[] | select(.name == "ELITEA_ADMIN_ADDR") | .value)] | join(" ")')" "9191 :9191"
fi
if render edge-port "${HTTPROUTE[@]}" --set web.service.port=8081; then
  expect "the upstream follows web.service.port" "$(main_container "$WORK/edge-port.yaml" '.env[] | select(.name == "ELITEA_WEB_UPSTREAM") | .value')" "http://elitea-web:8081"
fi
if render edge-off "${HTTPROUTE[@]}" --set web.enabled=false; then
  f="$WORK/edge-off.yaml"
  expect "no ELITEA_WEB_UPSTREAM without elitea-web" "$(main_container "$f" '[.env[] | select(.name == "ELITEA_WEB_UPSTREAM")] | length')" "0"
  # #2955: the public /readyz and /startupz answer only inside the container
  # whether or not the edge is on; the probes read the admin port either way.
  expect "readiness reads the admin port without the edge" "$(main_container "$f" '.readinessProbe.httpGet | .path + " " + .port')" "/readyz admin"
  expect "startup reads the admin port without the edge" "$(main_container "$f" '.startupProbe.httpGet | .path + " " + .port')" "/startupz admin"
  expect "no exec probe without the edge" "$(main_container "$f" '[.readinessProbe.exec, .startupProbe.exec] | map(select(. != null)) | length')" "0"
fi

# ── 5. A probe path -healthcheck cannot read ─────────────────────────────────
if helm template --api-versions cert-manager.io/v1 t "$CHART" "${POSTURE[@]}" --set main.probes.readiness.path=/custom >/dev/null 2>"$WORK/probe.err"; then
  fail "a readiness path the admin listener does not answer rendered with the edge on"
elif grep -q "main.probes.readiness.path" "$WORK/probe.err"; then
  pass "a readiness path the admin listener does not answer is refused"
else
  fail "the custom probe path was refused for another reason: $(tail -1 "$WORK/probe.err")"
fi
if helm template --api-versions cert-manager.io/v1 t "$CHART" "${POSTURE[@]}" --set web.enabled=false --set main.probes.readiness.path=/custom >/dev/null 2>"$WORK/probe-no-edge.err"; then
  fail "a readiness path the admin listener does not answer rendered with the edge off"
elif grep -q "main.probes.readiness.path" "$WORK/probe-no-edge.err"; then
  pass "a readiness path the admin listener does not answer is refused with the edge off too"
else
  fail "the custom probe path was refused for another reason: $(tail -1 "$WORK/probe-no-edge.err")"
fi

# ── 5b. The admin port: its own policy rule, its own guards (#4847) ──────────
if render admin-np "${HTTPROUTE[@]}" --set networkPolicies.enabled=true \
    --set 'networkPolicies.probeFrom[0].ipBlock.cidr=10.128.0.0/16'; then
  f="$WORK/admin-np.yaml"
  expect "the policy admits probeFrom to the admin port only" "$(yq eval-all 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-main-netpol") | [.spec.ingress[] | select(.ports[].port == 8081) | .from[].ipBlock.cidr] | join(",")' "$f")" "10.128.0.0/16"
  expect "no other source reaches the admin port" "$(yq eval-all 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-main-netpol") | [.spec.ingress[] | select(.ports[].port == 8081)] | length' "$f")" "1"
fi
if helm template --api-versions cert-manager.io/v1 t "$CHART" "${POSTURE[@]}" --set-string main.env.ELITEA_ADMIN_ADDR=:9999 >/dev/null 2>"$WORK/admin-env.err"; then
  fail "main.env.ELITEA_ADMIN_ADDR rendered next to main.admin.port"
elif grep -q "ELITEA_ADMIN_ADDR" "$WORK/admin-env.err"; then
  pass "main.env.ELITEA_ADMIN_ADDR is refused"
else
  fail "main.env.ELITEA_ADMIN_ADDR was refused for another reason: $(tail -1 "$WORK/admin-env.err")"
fi
if helm template --api-versions cert-manager.io/v1 t "$CHART" "${POSTURE[@]}" --set main.admin.port=8080 >/dev/null 2>"$WORK/admin-port.err"; then
  fail "main.admin.port=8080 (the public port) rendered"
elif grep -q "which is the public port" "$WORK/admin-port.err"; then
  pass "main.admin.port on the public port is refused"
else
  fail "main.admin.port=8080 was refused for another reason: $(tail -1 "$WORK/admin-port.err")"
fi

# Every other port the process listens on is refused, with the listener named.
for refused in "9464:main.auditExport.metrics.port" "9443:main.runtime.listeners.controlAddress" "9444:main.runtime.listeners.outputAddress" "9445:main.runtime.listeners.contentAddress" "9446:main.runtime.listeners.platformAddress"; do
  port=${refused%%:*}; name=${refused#*:}
  if helm template --api-versions cert-manager.io/v1 t "$CHART" "${POSTURE[@]}" --set main.admin.port="$port" >/dev/null 2>"$WORK/admin-port.err"; then
    fail "main.admin.port=$port ($name) rendered"
  elif grep -q "which is $name" "$WORK/admin-port.err"; then
    pass "main.admin.port=$port is refused and names $name"
  else
    fail "main.admin.port=$port was refused for another reason: $(tail -1 "$WORK/admin-port.err")"
  fi
done

# ── 6. A plain Ingress needs no identity-header acknowledgement ──────────────
# values-standalone.yaml turns Form sign-in on, which is what the old guard
# keyed on.
if helm template --api-versions cert-manager.io/v1 t "$CHART" "${POSTURE[@]}" -f "$CHART/values-standalone.yaml" "${INGRESS[@]}" \
    --set networkPolicies.main.noExternalIngress=false >/dev/null 2>"$WORK/plain-form.err"; then
  pass "a plain Ingress with Form sign-in renders with no identity-header acknowledgement"
else
  fail "a plain Ingress with Form sign-in is refused: $(tail -1 "$WORK/plain-form.err")"
fi

if [ "$failures" -ne 0 ]; then
  echo "render-edge-route.sh: $failures assertion(s) failed" >&2
  exit 1
fi
echo "render-edge-route.sh: all assertions passed"
