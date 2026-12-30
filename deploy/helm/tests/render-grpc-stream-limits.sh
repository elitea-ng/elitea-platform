#!/usr/bin/env bash
# render-grpc-stream-limits.sh - the concurrent-stream limits of the private
# runtime listeners (ADR-0074 S1a).
#
# Asserts both directions: the defaults render 32/32/16 and the worker's output
# limit follows the Output setting; a value outside 1..256 and a delivery cap
# above the Output limit fail with the named setting; a memory request too
# small for the limits fails.
#
# Usage: deploy/helm/tests/render-grpc-stream-limits.sh
# Needs: helm. No cluster, no network.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
CHART="deploy/helm/elitea"
RUNTIME_VALUES="$CHART/values-standalone.yaml"
GATEWAY=(--set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
         --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)

failures=0
note() { printf '  %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1" >&2; failures=$((failures + 1)); }
render() { helm template -f "$FEATURES_OFF" --api-versions cert-manager.io/v1 limits "$CHART" -f "$RUNTIME_VALUES" "${GATEWAY[@]}" "$@" 2>&1; }

echo "== defaults render Output 32, Control 32, Content 16 =="
if ! output="$(render)"; then
  fail "the default render failed: $output"
else
  for want in 'ELITEA_RUNTIME_GRPC_OUTPUT_MAX_STREAMS: "32"' 'ELITEA_RUNTIME_GRPC_CONTROL_MAX_STREAMS: "32"' 'ELITEA_RUNTIME_GRPC_CONTENT_MAX_STREAMS: "16"'; do
    grep -qF "$want" <<<"$output" && note "ok: $want" || fail "missing $want"
  done
fi

echo "== a raised Output limit reaches Main and the worker =="
if ! output="$(render --set main.runtime.grpc.outputMaxStreams=64 --set worker.enabled=true --set main.runtime.indexIngestDispatch.enabled=false)"; then
  fail "a valid Output limit was refused: $output"
else
  grep -qF 'ELITEA_RUNTIME_GRPC_OUTPUT_MAX_STREAMS: "64"' <<<"$output" && note "ok: Main" || fail "Main did not get 64"
  grep -q 'output_max_streams.*64' <<<"$output" && note "ok: worker output_max_streams" || fail "the worker config did not get output_max_streams 64"
fi

echo "== a value outside 1..256 is refused with the setting named =="
for setting in outputMaxStreams controlMaxStreams contentMaxStreams; do
  for value in 0 257; do
    if output="$(render --set "main.runtime.grpc.$setting=$value")"; then
      fail "main.runtime.grpc.$setting=$value rendered"
    elif [[ "$output" != *"main.runtime.grpc.$setting"* ]]; then
      fail "main.runtime.grpc.$setting=$value was refused without naming the setting: $output"
    else
      note "ok: $setting=$value refused"
    fi
  done
done

echo "== a delivery cap above the Output limit is refused =="
if output="$(render --set worker.enabled=true --set main.runtime.indexIngestDispatch.enabled=false --set main.runtime.grpc.outputMaxStreams=16)"; then
  fail "a delivery cap of 32 rendered against an Output limit of 16"
elif [[ "$output" != *"delivery_max_concurrency (32) is above main.runtime.grpc.outputMaxStreams (16)"* ]]; then
  fail "refused without the reason: $output"
else
  note "ok"
fi

echo "== a memory request that cannot hold the frames is refused =="
if output="$(render --set main.resources.requests.memory=16Mi)"; then
  fail "16Mi rendered with 80 streams"
elif [[ "$output" != *"exceed a quarter of main.resources.requests.memory"* ]]; then
  fail "refused without the reason: $output"
else
  note "ok"
fi

if [ "$failures" -gt 0 ]; then
  printf '%d failure(s)\n' "$failures" >&2
  exit 1
fi
echo "render-grpc-stream-limits: ok"
