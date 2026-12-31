#!/usr/bin/env bash
# render-processed-events-setting.sh — the scheduler gets the delta stream's
# MaxAge as ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE (ADR-0078, issue 4872).
#
# The dedup ledger's retention keeps a row twice as long as the stream can
# deliver its delta again, so the scheduler must see the age the bootstrap Job
# gives the stream. Checks:
#   - the scheduler ConfigMap carries the value of natsBootstrap.deltas.maxAge
#     ("72h" by default, a changed value as set), with no second setting;
#   - a value set under scheduler.env wins;
#   - this script is run by .github/workflows/helm-lint.yml.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
DIR="$(cd "$(dirname "$0")/../.." && pwd)"
REPO="$(cd "$DIR/.." && pwd)"
HELM_BIN="${HELM:-helm}"

render() {
  "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n elitea -f "$FEATURES_OFF" \
    --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
    --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
    "$@" --show-only templates/scheduler/configmap.yaml
}

fail() { echo "render-processed-events-setting: $*" >&2; exit 1; }

grep -q 'render-processed-events-setting.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run this script"

value() { render "$@" | grep -E '^  ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE: ' | sed -E 's/^[^:]+: //'; }

[ "$(value)" = '"72h"' ] || fail "the scheduler does not get the default stream age 72h"
[ "$(value --set-string natsBootstrap.deltas.maxAge=240h)" = '"240h"' ] \
  || fail "natsBootstrap.deltas.maxAge=240h does not reach the scheduler"
[ "$(value --set-string natsBootstrap.deltas.maxAge=240h --set-string scheduler.env.ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE=480h)" = '"480h"' ] \
  || fail "scheduler.env.ELITEA_PROCESSED_EVENTS_STREAM_MAX_AGE does not win"
echo "render-processed-events-setting: the stream age reaches the scheduler"
