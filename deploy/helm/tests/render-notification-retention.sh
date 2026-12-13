#!/usr/bin/env bash
# render-notification-retention.sh — scheduler.env.NOTIFICATION_RETENTION_DAYS
# reaches the scheduler container (ADR-0058 decision 7, issue 2712).
#
# Renders the chart and checks:
#   - the scheduler ConfigMap carries NOTIFICATION_RETENTION_DAYS "90" by
#     default, and a changed value (including "0", keep forever) as set;
#   - the scheduler Deployment loads that ConfigMap into its container
#     (envFrom), so the value is in the process environment;
#   - this script is run by .github/workflows/helm-lint.yml.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
DIR="$(cd "$(dirname "$0")/../.." && pwd)"
REPO="$(cd "$DIR/.." && pwd)"
HELM_BIN="${HELM:-helm}"

render() {
  local only="$1"
  shift
  "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n elitea -f "$FEATURES_OFF" \
    --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
    --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
    "$@" --show-only "$only"
}

fail() { echo "render-notification-retention: $*" >&2; exit 1; }

grep -q 'render-notification-retention.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run this script"

value() { render templates/scheduler/configmap.yaml "$@" | grep -E '^  NOTIFICATION_RETENTION_DAYS: ' | sed -E 's/^[^:]+: //'; }

[ "$(value)" = '"90"' ] || fail "the scheduler does not get the default NOTIFICATION_RETENTION_DAYS 90"
[ "$(value --set-string scheduler.env.NOTIFICATION_RETENTION_DAYS=30)" = '"30"' ] \
  || fail "scheduler.env.NOTIFICATION_RETENTION_DAYS=30 does not reach the scheduler"
[ "$(value --set-string scheduler.env.NOTIFICATION_RETENTION_DAYS=0)" = '"0"' ] \
  || fail "scheduler.env.NOTIFICATION_RETENTION_DAYS=0 (keep forever) does not reach the scheduler"

deployment="$(render templates/scheduler/deployment.yaml)"
configmap="$(render templates/scheduler/configmap.yaml | grep -E '^  name: ' | head -1 | sed -E 's/^  name: //')"
[ -n "$configmap" ] || fail "the scheduler ConfigMap has no name"
printf '%s\n' "$deployment" | grep -A3 'envFrom:' | grep -q "name: $configmap" \
  || fail "the scheduler container does not load $configmap through envFrom"
echo "render-notification-retention: NOTIFICATION_RETENTION_DAYS reaches the scheduler"
