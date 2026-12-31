#!/usr/bin/env bash
# render-worker-delta-batching.sh - the two text-gathering settings of the
# worker (ADR-0074 S6a): worker.runtime.outputDeltaFlushMillis and
# worker.runtime.outputDeltaFlushBytes.
#
# Asserts: the defaults write neither key (a worker of an earlier version
# refuses an unknown key, and one runs beside a newer chart during an upgrade);
# a changed value is written as an integer, also under --set-string; 0 for the
# window is written (it turns gathering off); a value outside its range is
# refused with the setting named.
#
# Usage: deploy/helm/tests/render-worker-delta-batching.sh
# Needs: helm. No cluster, no network.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
CHART="deploy/helm/elitea"
RUNTIME_VALUES="$CHART/values-standalone.yaml"
GATEWAY=(--set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
         --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)
WORKER=(--set worker.enabled=true --set main.runtime.indexIngestDispatch.enabled=false)

failures=0
note() { printf '  %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1" >&2; failures=$((failures + 1)); }
render() { helm template -f "$FEATURES_OFF" --api-versions cert-manager.io/v1 delta "$CHART" -f "$RUNTIME_VALUES" "${GATEWAY[@]}" "${WORKER[@]}" "$@" 2>&1; }

echo "== the defaults write neither key =="
if ! output="$(render)"; then
  fail "the default worker render failed: $output"
elif grep -q 'output_delta_flush' <<<"$output"; then
  fail "the default worker config carries a delta flush key: $(grep output_delta_flush <<<"$output")"
else
  note "ok: no output_delta_flush_* at the defaults"
fi

echo "== the explicit defaults write nothing either =="
if ! output="$(render --set worker.runtime.outputDeltaFlushMillis=100 --set worker.runtime.outputDeltaFlushBytes=4096)"; then
  fail "the explicit defaults were refused: $output"
elif grep -q 'output_delta_flush' <<<"$output"; then
  fail "an explicit default is written to the worker config"
else
  note "ok: explicit defaults write nothing"
fi

echo "== a changed value is written as an integer =="
if ! output="$(render --set worker.runtime.outputDeltaFlushMillis=250 --set-string worker.runtime.outputDeltaFlushBytes=8192)"; then
  fail "valid values were refused: $output"
else
  grep -Eq '"output_delta_flush_millis": *250($|[^0-9"])' <<<"$output" && note "ok: millis 250" || fail "output_delta_flush_millis is not the integer 250: $(grep output_delta_flush_millis <<<"$output")"
  grep -Eq '"output_delta_flush_bytes": *8192($|[^0-9"])' <<<"$output" && note "ok: bytes 8192 under --set-string" || fail "output_delta_flush_bytes is not the integer 8192: $(grep output_delta_flush_bytes <<<"$output")"
fi

echo "== 0 turns gathering off and is written =="
if ! output="$(render --set worker.runtime.outputDeltaFlushMillis=0)"; then
  fail "a window of 0 was refused: $output"
elif ! grep -Eq '"output_delta_flush_millis": *0($|[^0-9"])' <<<"$output"; then
  fail "a window of 0 is not written: it would be read as the default"
else
  note "ok: millis 0 written"
fi

echo "== a value outside its range is refused with the setting named =="
for case in "outputDeltaFlushMillis=1" "outputDeltaFlushMillis=9" "outputDeltaFlushMillis=1001" \
            "outputDeltaFlushBytes=0" "outputDeltaFlushBytes=511" "outputDeltaFlushBytes=16385"; do
  name="${case%%=*}"
  if output="$(render --set "worker.runtime.$case")"; then
    fail "worker.runtime.$case rendered"
  elif [[ "$output" != *"worker.runtime.$name"* ]]; then
    fail "worker.runtime.$case was refused without naming the setting: $output"
  else
    note "ok: $case refused"
  fi
done

if ((failures > 0)); then
  echo "$failures failure(s)" >&2
  exit 1
fi
echo "ok"
