#!/usr/bin/env bash
# render-main-pod-labels.sh — main.podLabels puts extra labels on the
# elitea-main pods (#3623), so Azure Workload Identity's webhook (which needs
# azure.workload.identity/use: "true" on the pod) projects the federated
# token an OAuth2 export sink's client_assertion_file reads.
#
# Holds that:
#   1. a label set in main.podLabels renders on the elitea-main pod template,
#      as a string, beside the chart's own labels (a quoted long number
#      unchanged, a boolean as "true"/"false"; an unquoted number is refused);
#   2. the Deployment's selector is unchanged by main.podLabels;
#   3. a key the chart sets (a selector label) cannot be overridden: the
#      render fails and names the key;
#   4. the default render carries the selector labels only.
#
# Usage: deploy/helm/tests/render-main-pod-labels.sh
# Needs: helm, yq. No cluster, no network.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
ONLY_MAIN=(-f "$REPO/deploy/helm/tests/fixtures/features-off.yaml"
  --set web.enabled=false --set scheduler.enabled=false --set llmGateway.enabled=false
  --set otelCollector.enabled=false --set worker.enabled=false
  --set networkPolicies.main.noExternalIngress=true)
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

for tool in helm yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-main-pod-labels.sh needs $tool on PATH" >&2; exit 2; }
done

render() {
  local out="$1"
  shift
  if ! helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_MAIN[@]}" "$@" >"$out" 2>"$WORK/err.txt"; then
    cat "$WORK/err.txt" >&2
    return 1
  fi
}

deployment() {
  yq "select(.kind == \"Deployment\" and .metadata.name == \"elitea-main\") | $1" "$2"
}

# 1 and 2. The Azure Workload Identity label (and a number) on the pod.
cat >"$WORK/labels.yaml" <<'YAML'
main:
  podLabels:
    azure.workload.identity/use: "true"
    cost-centre: "12345678"
    sidecar-injected: false
YAML
if render "$WORK/wi.yaml" -f "$WORK/labels.yaml"; then
  [ "$(deployment '.spec.template.metadata.labels["azure.workload.identity/use"]' "$WORK/wi.yaml")" = "true" ] \
    && [ "$(deployment '.spec.template.metadata.labels["azure.workload.identity/use"] | type' "$WORK/wi.yaml")" = "!!str" ] \
    && pass "azure.workload.identity/use: \"true\" renders on the elitea-main pod as a string" \
    || fail "azure.workload.identity/use is not the string \"true\" on the elitea-main pod"
  [ "$(deployment '.spec.template.metadata.labels["cost-centre"]' "$WORK/wi.yaml")" = "12345678" ] \
    && [ "$(deployment '.spec.template.metadata.labels["cost-centre"] | type' "$WORK/wi.yaml")" = "!!str" ] \
    && pass "a quoted 8-digit number renders unchanged, as a string" \
    || fail "a quoted 8-digit number did not render unchanged as a string"
  [ "$(deployment '.spec.template.metadata.labels["sidecar-injected"]' "$WORK/wi.yaml")" = "false" ] \
    && [ "$(deployment '.spec.template.metadata.labels["sidecar-injected"] | type' "$WORK/wi.yaml")" = "!!str" ] \
    && pass "a boolean renders as the string \"false\"" \
    || fail "a boolean did not render as a string"
  [ "$(deployment '.spec.template.metadata.labels["app.kubernetes.io/name"]' "$WORK/wi.yaml")" = "elitea-main" ] \
    && [ "$(deployment '.spec.template.metadata.labels["app.kubernetes.io/instance"]' "$WORK/wi.yaml")" = "test-release" ] \
    && pass "the chart's selector labels stay on the pod" \
    || fail "the chart's selector labels are missing from the pod"
  [ "$(deployment '.spec.selector.matchLabels | keys | sort | join(",")' "$WORK/wi.yaml")" = "app.kubernetes.io/instance,app.kubernetes.io/name" ] \
    && pass "main.podLabels does not change the Deployment's selector" \
    || fail "main.podLabels changed the Deployment's selector"
else
  fail "the chart refused main.podLabels"
fi

# 2b. An unquoted number is refused by the schema (YAML reads it as a float,
# which would print 12345678 as 1.2345678e+07).
printf 'main:\n  podLabels:\n    build-id: 12345678\n' >"$WORK/number.yaml"
if helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_MAIN[@]}" -f "$WORK/number.yaml" >/dev/null 2>"$WORK/number-err.txt"; then
  fail "the chart rendered an unquoted number in main.podLabels"
elif grep -q "podLabels" "$WORK/number-err.txt"; then
  pass "an unquoted number in main.podLabels is refused"
else
  cat "$WORK/number-err.txt" >&2
  fail "the render failed for an unquoted number, but not on main.podLabels"
fi

# 3. A selector label cannot be overridden.
for key in app.kubernetes.io/name app.kubernetes.io/instance; do
  printf 'main:\n  podLabels:\n    %s: hijacked\n' "$key" >"$WORK/override.yaml"
  if helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_MAIN[@]}" -f "$WORK/override.yaml" >/dev/null 2>"$WORK/override-err.txt"; then
    fail "main.podLabels overrode the chart's $key"
  elif grep -q "main.podLabels.$key" "$WORK/override-err.txt"; then
    pass "main.podLabels cannot override the chart's $key"
  else
    cat "$WORK/override-err.txt" >&2
    fail "the render failed for $key, but not with the podLabels refusal"
  fi
done

# 4. The default: the selector labels only.
if render "$WORK/default.yaml"; then
  [ "$(deployment '.spec.template.metadata.labels | keys | sort | join(",")' "$WORK/default.yaml")" = "app.kubernetes.io/instance,app.kubernetes.io/name" ] \
    && pass "the default pod carries the selector labels only" \
    || fail "the default pod labels changed"
else
  fail "the default render failed"
fi

if [ "$failures" -ne 0 ]; then
  echo "render-main-pod-labels: $failures check(s) failed" >&2
  exit 1
fi
echo "render-main-pod-labels: all checks passed"
