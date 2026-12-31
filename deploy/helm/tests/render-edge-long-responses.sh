#!/usr/bin/env bash
# render-edge-long-responses.sh — long responses at the edge (#4856).
#
# A CDN or a proxy in front of the cluster may end a response that sends no
# bytes for a while. The chart renders nothing about it by default and names no
# provider. Two optional settings carry the operator's choice:
#   main.ingress.streamAnnotations   annotations of the standard Ingress
#   main.ingress.gateway.timeouts    request / backendRequest of the HTTPRoute rule
#
# Asserted on the RENDERED YAML:
#   1. defaults: the Ingress carries no annotation and the HTTPRoute no
#      `timeouts`, so a render without the settings is what it was before;
#   2. streamAnnotations appear on the Ingress, a key in main.ingress.annotations
#      wins over the same key, and the HTTPRoute never takes them;
#   3. timeouts appear on the HTTPRoute rule (one or both), and never on an Ingress.
#
# Usage: deploy/helm/tests/render-edge-long-responses.sh
# Needs: helm, yq. No cluster, no network.
set -euo pipefail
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
  command -v "$tool" >/dev/null 2>&1 || { echo "render-edge-long-responses.sh needs $tool on PATH" >&2; exit 2; }
done

POSTURE=(--set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted
  --set 'networkPolicies.main.ingressFrom[0].podSelector.matchLabels.render-only=gateway')
HTTPROUTE=(--set main.ingress.enabled=true --set main.ingress.gatewayApi=true --set-string main.ingress.gateway.name=elitea)
INGRESS=(--set main.ingress.enabled=true --set main.ingress.gatewayApi=false --set 'main.ingress.hosts[0]=elitea.example.invalid')
STREAM=(--set-string 'main.ingress.streamAnnotations.nginx\.ingress\.kubernetes\.io/proxy-read-timeout=600'
  --set-string 'main.ingress.streamAnnotations.nginx\.ingress\.kubernetes\.io/proxy-buffering=off'
  --set-string 'main.ingress.streamAnnotations.nginx\.ingress\.kubernetes\.io/proxy-body-size=64m')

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
ingress() { yq eval-all "select(.kind == \"Ingress\") | $2" "$1"; }
route() { yq eval-all "select(.kind == \"HTTPRoute\") | $2" "$1"; }

# ── 1. Defaults render what they rendered before ─────────────────────────────
if render ingress-default "${INGRESS[@]}"; then
  expect "default Ingress has no annotations" "$(ingress "$WORK/ingress-default.yaml" '.metadata.annotations')" "null"
fi
if render route-default "${HTTPROUTE[@]}"; then
  expect "default HTTPRoute rule has no timeouts" "$(route "$WORK/route-default.yaml" '.spec.rules[0].timeouts')" "null"
fi
if render route-empty "${HTTPROUTE[@]}" --set-string main.ingress.gateway.timeouts.request= --set-string main.ingress.gateway.timeouts.backendRequest=; then
  expect "empty timeouts render nothing" "$(route "$WORK/route-empty.yaml" '.spec.rules[0].timeouts')" "null"
fi

# ── 2. streamAnnotations ─────────────────────────────────────────────────────
if render ingress-stream "${INGRESS[@]}" "${STREAM[@]}"; then
  f="$WORK/ingress-stream.yaml"
  expect "proxy-read-timeout reaches the Ingress" "$(ingress "$f" '.metadata.annotations["nginx.ingress.kubernetes.io/proxy-read-timeout"]')" "600"
  expect "proxy-buffering reaches the Ingress" "$(ingress "$f" '.metadata.annotations["nginx.ingress.kubernetes.io/proxy-buffering"]')" "off"
  expect "proxy-body-size reaches the Ingress" "$(ingress "$f" '.metadata.annotations["nginx.ingress.kubernetes.io/proxy-body-size"]')" "64m"
fi
if render ingress-clash "${INGRESS[@]}" "${STREAM[@]}" \
    --set-string 'main.ingress.annotations.nginx\.ingress\.kubernetes\.io/proxy-read-timeout=30'; then
  f="$WORK/ingress-clash.yaml"
  expect "main.ingress.annotations wins over streamAnnotations on a clash" "$(ingress "$f" '.metadata.annotations["nginx.ingress.kubernetes.io/proxy-read-timeout"]')" "30"
  expect "the other stream annotation stays" "$(ingress "$f" '.metadata.annotations["nginx.ingress.kubernetes.io/proxy-buffering"]')" "off"
fi
if render route-stream "${HTTPROUTE[@]}" "${STREAM[@]}"; then
  expect "the HTTPRoute takes no stream annotations" "$(route "$WORK/route-stream.yaml" '.metadata.annotations')" "null"
fi

# ── 3. Gateway API timeouts ──────────────────────────────────────────────────
if render route-timeouts "${HTTPROUTE[@]}" --set-string main.ingress.gateway.timeouts.request=600s --set-string main.ingress.gateway.timeouts.backendRequest=590s; then
  f="$WORK/route-timeouts.yaml"
  expect "request timeout on the rule" "$(route "$f" '.spec.rules[0].timeouts.request')" "600s"
  expect "backendRequest timeout on the rule" "$(route "$f" '.spec.rules[0].timeouts.backendRequest')" "590s"
  expect "still one rule" "$(route "$f" '.spec.rules | length')" "1"
fi
if render route-one "${HTTPROUTE[@]}" --set-string main.ingress.gateway.timeouts.request=300s; then
  f="$WORK/route-one.yaml"
  expect "request alone renders request" "$(route "$f" '.spec.rules[0].timeouts.request')" "300s"
  expect "request alone leaves backendRequest out" "$(route "$f" '.spec.rules[0].timeouts.backendRequest')" "null"
fi
if render ingress-timeouts "${INGRESS[@]}" --set-string main.ingress.gateway.timeouts.request=600s; then
  expect "an Ingress carries no Gateway timeouts" "$(grep -c 'timeouts:' "$WORK/ingress-timeouts.yaml" || true)" "0"
fi

if [ "$failures" -ne 0 ]; then
  echo "render-edge-long-responses.sh: $failures assertion(s) failed" >&2
  exit 1
fi
echo "render-edge-long-responses.sh: all assertions passed"
