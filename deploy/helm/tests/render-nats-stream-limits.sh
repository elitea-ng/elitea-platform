#!/usr/bin/env bash
# render-nats-stream-limits.sh - the command streams' limits are settings
# (ADR-0074 S4a): maxMsgs 1..1000000, maxBytes, maxPending, maxWaiting.
#
# Both directions: the defaults render the values the stack always ran with;
# a raised value reaches the bootstrap Job; a value outside its range, and a
# sum of reservations that does not fit the NATS file store, are refused with
# the setting named.
#
# Usage: deploy/helm/tests/render-nats-stream-limits.sh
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
env_of() { # NAME: the value of a bootstrap Job env var in stdin
  awk -v name="$1" '$0 ~ "- name: "name"$" {getline; gsub(/.*value: /,""); gsub(/"/,""); print; exit}'
}

echo "== defaults render the values the stack always ran with =="
if ! output="$(render)"; then
  fail "the default render failed: $output"
else
  for route in VALIDATE AGENT INDEX; do
    for pair in MAX_MSGS=1024 MAX_BYTES=67108864 MAX_PENDING=1024 MAX_WAITING=512; do
      name="NATS_RT_${route}_${pair%%=*}"
      got="$(env_of "$name" <<<"$output")"
      [ "$got" = "${pair#*=}" ] && note "ok: $name=$got" || fail "$name is '$got', want ${pair#*=}"
    done
  done
fi

echo "== a raised limit reaches the bootstrap Job (maxMsgs 16384, maxBytes 1GiB) =="
if ! output="$(render --set natsBootstrap.runtime.agent.maxMsgs=16384 --set natsBootstrap.runtime.agent.maxBytes=1GiB)"; then
  fail "a valid limit was refused: $output"
else
  [ "$(env_of NATS_RT_AGENT_MAX_MSGS <<<"$output")" = 16384 ] && note "ok: maxMsgs" || fail "NATS_RT_AGENT_MAX_MSGS is not 16384"
  [ "$(env_of NATS_RT_AGENT_MAX_BYTES <<<"$output")" = 1073741824 ] && note "ok: maxBytes 1GiB" || fail "NATS_RT_AGENT_MAX_BYTES is not 1073741824"
fi
if ! output="$(render --set natsBootstrap.runtime.agent.maxMsgs=8192)"; then
  fail "maxMsgs 8192 was refused: $output"
else
  note "ok: maxMsgs 8192 renders"
fi

echo "== values outside their ranges are refused, naming the setting =="
refuse() { # LABEL EXPECTED-TEXT --set ...
  local label="$1" want="$2"; shift 2
  if output="$(render "$@")"; then
    fail "$label rendered"
  elif [[ "$output" != *"$want"* ]]; then
    fail "$label was refused without '$want': $output"
  else
    note "ok: $label refused"
  fi
}
refuse "maxMsgs 0" "natsBootstrap.runtime.agent.maxMsgs" --set natsBootstrap.runtime.agent.maxMsgs=0
refuse "maxMsgs 1000001" "natsBootstrap.runtime.agent.maxMsgs" --set natsBootstrap.runtime.agent.maxMsgs=1000001
refuse "maxPending 0" "natsBootstrap.runtime.index.maxPending" --set natsBootstrap.runtime.index.maxPending=0
refuse "maxWaiting 100001" "natsBootstrap.runtime.validate.maxWaiting" --set natsBootstrap.runtime.validate.maxWaiting=100001
refuse "maxBytes 100KiB" "natsBootstrap.runtime.agent.maxBytes" --set natsBootstrap.runtime.agent.maxBytes=100KiB
refuse "maxBytes 2TiB" "natsBootstrap.runtime.agent.maxBytes" --set natsBootstrap.runtime.agent.maxBytes=2TiB
refuse "maxBytes 'lots'" "natsBootstrap.runtime.agent.maxBytes" --set natsBootstrap.runtime.agent.maxBytes=lots

echo "== the reservations must fit the NATS file store =="
refuse "three 4GiB streams on the default 10Gi store" "the JetStream streams reserve" \
  --set natsBootstrap.runtime.validate.maxBytes=4GiB --set natsBootstrap.runtime.agent.maxBytes=4GiB --set natsBootstrap.runtime.index.maxBytes=4GiB
if ! output="$(render --set natsBootstrap.runtime.agent.maxBytes=4GiB --set nats.config.jetstream.fileStore.pvc.size=20Gi)"; then
  fail "4GiB on a 20Gi store was refused: $output"
else
  note "ok: 4GiB fits a 20Gi store"
fi

echo "== the file-store size is read in every form Kubernetes accepts, and a form it cannot read is skipped =="
for size in 12.5Gi 1Pi 21474836480 20G 20000M; do
  if ! output="$(render --set "nats.config.jetstream.fileStore.pvc.size=$size")"; then
    fail "a file-store size of $size was refused: $output"
  else
    note "ok: size $size renders"
  fi
done
# Too small in a form with a fraction: refused, with the sum in the message.
if output="$(render --set natsBootstrap.runtime.agent.maxBytes=4GiB --set natsBootstrap.runtime.validate.maxBytes=4GiB --set nats.config.jetstream.fileStore.pvc.size=1.5Gi)"; then
  fail "a sum of reservations above a 1.5Gi store rendered"
else
  note "ok: 1.5Gi is compared, not skipped"
fi
if ! output="$(render --set natsBootstrap.runtime.agent.maxBytes=4GiB --set nats.config.jetstream.fileStore.pvc.size=abc)"; then
  fail "a form the guard cannot read failed the render: $output"
else
  note "ok: an unreadable size skips the comparison"
fi

if [ "$failures" -gt 0 ]; then
  printf '%d failure(s)\n' "$failures" >&2
  exit 1
fi
echo "render-nats-stream-limits: ok"
