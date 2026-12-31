#!/usr/bin/env bash
# render-main-perf.sh — the performance settings of the elitea-main chart
# (ADR-0075, ADR-0076). Asserted on the RENDERED YAML.
#
#   #4849  ELITEA_EGRESS_IDLE_PER_HOST is 32 by default and follows main.egressIdlePerHost.
#   #4848  the HPA holds a scale-down back for 300 s by default and renders
#          main.autoscaling.behavior as written; GOMEMLIMIT is main.goMemLimitPercent
#          percent of main.resources.limits.memory, absent while the percent is
#          0, refused for a limit that cannot be read.
#
# Usage: deploy/helm/tests/render-main-perf.sh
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
expect() { # expect LABEL GOT WANT
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1: got '$2', want '$3'"; fi
}

for tool in helm yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-main-perf.sh needs $tool on PATH" >&2; exit 2; }
done

# render NAME ARGS... -> $WORK/NAME.yaml; returns 1 (and keeps the error) when helm refuses.
render() {
  local name="$1"
  shift
  helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_MAIN[@]}" "$@" >"$WORK/$name.yaml" 2>"$WORK/$name.err"
}
main_env() { # main_env FILE NAME -> the env value of elitea-main's container, "" when absent
  yq eval-all "select(.kind == \"Deployment\" and .metadata.name == \"elitea-main\") | .spec.template.spec.containers[0].env[] | select(.name == \"$2\") | .value" "$1" | head -1
}
refused() { # refused NAME MESSAGE-PART ARGS... -> the render must fail and name MESSAGE-PART
  local name="$1" part="$2"
  shift 2
  if render "$name" "$@"; then fail "$name rendered"; elif grep -qF -- "$part" "$WORK/$name.err"; then pass "$name is refused, naming its cause"; else fail "$name was refused for another reason: $(tail -1 "$WORK/$name.err")"; fi
}
hpa() { yq eval-all "select(.kind == \"HorizontalPodAutoscaler\" and .metadata.name == \"elitea-main\") | $2" "$1"; }

# ── #4848: the HPA's behavior ────────────────────────────────────────────────
if render hpa-default; then
  f="$WORK/hpa-default.yaml"
  expect "the HPA holds a scale-down back for 300 s by default" "$(hpa "$f" '.spec.behavior.scaleDown.stabilizationWindowSeconds')" "300"
  expect "scale-up gets no rule of its own" "$(hpa "$f" '.spec.behavior.scaleUp')" "null"
  expect "the targets stay 70 and 80" "$(hpa "$f" '[.spec.metrics[].resource.target.averageUtilization] | join(",")')" "70,80"
else
  fail "the default render failed: $(tail -1 "$WORK/hpa-default.err")"
fi
if render hpa-set --set main.autoscaling.behavior.scaleDown.stabilizationWindowSeconds=120 --set main.autoscaling.behavior.scaleUp.stabilizationWindowSeconds=0; then
  f="$WORK/hpa-set.yaml"
  expect "behavior is rendered as written" "$(hpa "$f" '[.spec.behavior.scaleDown.stabilizationWindowSeconds, .spec.behavior.scaleUp.stabilizationWindowSeconds] | join(",")')" "120,0"
else
  fail "a set behavior failed to render: $(tail -1 "$WORK/hpa-set.err")"
fi
if render hpa-null --set main.autoscaling.behavior=null; then
  expect "behavior: null renders no behavior" "$(hpa "$WORK/hpa-null.yaml" '.spec.behavior')" "null"
else
  fail "behavior null failed to render: $(tail -1 "$WORK/hpa-null.err")"
fi

# ── #4848: GOMEMLIMIT ────────────────────────────────────────────────────────
if render mem-default; then
  expect "GOMEMLIMIT is not set by default" "$(yq eval-all 'select(.kind == "Deployment" and .metadata.name == "elitea-main") | [.spec.template.spec.containers[0].env[] | select(.name == "GOMEMLIMIT")] | length' "$WORK/mem-default.yaml")" "0"
else
  fail "the default render failed: $(tail -1 "$WORK/mem-default.err")"
fi
if render mem-gi --set main.goMemLimitPercent=85 --set main.resources.limits.memory=1Gi; then
  expect "85 percent of 1Gi is 912680550 bytes" "$(main_env "$WORK/mem-gi.yaml" GOMEMLIMIT)" "912680550"
else
  fail "goMemLimitPercent with a Gi limit failed: $(tail -1 "$WORK/mem-gi.err")"
fi
if render mem-mi --set main.goMemLimitPercent=50 --set main.resources.limits.memory=768Mi; then
  expect "50 percent of 768Mi is 402653184 bytes" "$(main_env "$WORK/mem-mi.yaml" GOMEMLIMIT)" "402653184"
else
  fail "goMemLimitPercent with a Mi limit failed: $(tail -1 "$WORK/mem-mi.err")"
fi
if render mem-zero --set main.goMemLimitPercent=0 --set main.resources.limits.memory=1Gi; then
  expect "0 percent sets no variable" "$(yq eval-all 'select(.kind == "Deployment" and .metadata.name == "elitea-main") | [.spec.template.spec.containers[0].env[] | select(.name == "GOMEMLIMIT")] | length' "$WORK/mem-zero.yaml")" "0"
else
  fail "goMemLimitPercent 0 failed: $(tail -1 "$WORK/mem-zero.err")"
fi
# values-gke.yaml holds placeholders; the operator fixture fills them (render-gke-budget.sh does the same).
if helm template --api-versions cert-manager.io/v1 test-release "$CHART" --namespace elitea -f "$CHART/values-gke.yaml" \
    -f "$REPO/deploy/helm/tests/fixtures/gke-operator-values.yaml" >"$WORK/mem-gke.yaml" 2>"$WORK/mem-gke.err"; then
  expect "values-gke.yaml sets GOMEMLIMIT to 75 percent of its 1Gi limit" "$(main_env "$WORK/mem-gke.yaml" GOMEMLIMIT)" "805306368"
else
  fail "values-gke.yaml does not render: $(tail -1 "$WORK/mem-gke.err")"
fi
for bad in "main.goMemLimitPercent=101" "main.goMemLimitPercent=-1"; do
  if render mem-bad --set "$bad"; then fail "$bad rendered"; else pass "$bad is refused"; fi
done
if render mem-nolimit --set main.goMemLimitPercent=85 --set main.resources.limits.memory=1000M; then
  fail "a limit in M rendered with a percent"
elif grep -q "main.resources.limits.memory" "$WORK/mem-nolimit.err"; then
  pass "a limit the percent cannot be derived from is refused, naming it"
else
  fail "refused for another reason: $(tail -1 "$WORK/mem-nolimit.err")"
fi

# ── #4849: the egress transport's idle connections ──────────────────────────
if render idle-default; then
  expect "ELITEA_EGRESS_IDLE_PER_HOST is 32 by default" "$(main_env "$WORK/idle-default.yaml" ELITEA_EGRESS_IDLE_PER_HOST)" "32"
else
  fail "the default render failed: $(tail -1 "$WORK/idle-default.err")"
fi
if render idle-set --set main.egressIdlePerHost=64; then
  expect "main.egressIdlePerHost reaches the env" "$(main_env "$WORK/idle-set.yaml" ELITEA_EGRESS_IDLE_PER_HOST)" "64"
else
  fail "a set egressIdlePerHost failed to render: $(tail -1 "$WORK/idle-set.err")"
fi

# ── #4855: the browser edge's idle connections ──────────────────────────────
if render webedge-default --set web.enabled=true; then
  expect "ELITEA_WEBEDGE_IDLE_PER_HOST is 256 by default" "$(main_env "$WORK/webedge-default.yaml" ELITEA_WEBEDGE_IDLE_PER_HOST)" "256"
else
  fail "a render with the web container failed: $(tail -1 "$WORK/webedge-default.err")"
fi
if render webedge-set --set web.enabled=true --set main.webEdgeIdlePerHost=512; then
  expect "main.webEdgeIdlePerHost reaches the env" "$(main_env "$WORK/webedge-set.yaml" ELITEA_WEBEDGE_IDLE_PER_HOST)" "512"
else
  fail "a set webEdgeIdlePerHost failed to render: $(tail -1 "$WORK/webedge-set.err")"
fi

# ── #4859: the notification stream caps ─────────────────────────────────────
expect "ELITEA_NOTIFICATION_SSE_MAX_STREAMS is 64 by default" "$(main_env "$WORK/idle-default.yaml" ELITEA_NOTIFICATION_SSE_MAX_STREAMS)" "64"
expect "ELITEA_NOTIFICATION_SSE_MAX_PER_USER is 4 by default" "$(main_env "$WORK/idle-default.yaml" ELITEA_NOTIFICATION_SSE_MAX_PER_USER)" "4"
if render sse-set --set notifications.sse.maxStreams=200 --set notifications.sse.maxStreamsPerUser=8; then
  expect "notifications.sse.maxStreams reaches the env" "$(main_env "$WORK/sse-set.yaml" ELITEA_NOTIFICATION_SSE_MAX_STREAMS)" "200"
  expect "notifications.sse.maxStreamsPerUser reaches the env" "$(main_env "$WORK/sse-set.yaml" ELITEA_NOTIFICATION_SSE_MAX_PER_USER)" "8"
else
  fail "set notification stream caps failed to render: $(tail -1 "$WORK/sse-set.err")"
fi
refused sse-per-user-above "notifications.sse.maxStreamsPerUser (9) exceeds notifications.sse.maxStreams (8)" \
  --set notifications.sse.maxStreams=8 --set notifications.sse.maxStreamsPerUser=9
refused sse-zero "must be positive whole numbers" --set notifications.sse.maxStreams=0
refused sse-env "ELITEA_NOTIFICATION_SSE_MAX_STREAMS; the chart renders it" --set main.env.ELITEA_NOTIFICATION_SSE_MAX_STREAMS=5

if [ "$failures" -ne 0 ]; then
  echo "render-main-perf.sh: $failures assertion(s) failed" >&2
  exit 1
fi
echo "render-main-perf.sh: all assertions passed"
