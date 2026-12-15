#!/usr/bin/env bash
# render-chart-upgrade-guards.sh — two chart 7.11.0 upgrade traps (#3842),
# each a values file that renders cleanly and leaves pods that never start:
#
#   * a plain-http OTLP endpoint in a component env while otel mTLS mounts the
#     OTLP client certificate (the process refuses to start);
#   * certManager.issuers.create false with namespaced Issuers named per
#     component, while the chart-wide kind of that CA is still ClusterIssuer:
#     the 7.11.0 certificates that take the chart-wide issuer name a
#     ClusterIssuer that does not exist.
#
# Each refusal case is the complete install plus exactly one thing; each
# acceptance case is the nearest shape that must keep rendering.
#
# Usage: deploy/helm/tests/render-chart-upgrade-guards.sh
# Needs: helm. No cluster, no network.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHART="$HERE/../elitea"
HELM="${HELM:-helm}"
base=(-f "$CHART/values-standalone.yaml" --namespace platform
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true
  --set networkPolicies.clusterCIDRs='{10.244.0.0/16,10.96.0.0/12}'
  --set networkPolicies.egressPeers.postgresql.to[0].ipBlock.cidr=10.20.0.5/32)

failures=0
note() { printf '  %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1" >&2; failures=$((failures + 1)); }
render() { "$HELM" template --api-versions cert-manager.io/v1 t "$CHART" "${base[@]}" "$@" 2>&1; }

refuses() { # description, fragment, helm args...
  local d="$1" frag="$2" out; shift 2
  if out="$(render "$@")"; then fail "$d: rendered, expected a refusal"
  elif ! grep -qF -- "$frag" <<<"$out"; then fail "$d: refused for the wrong reason: $(tail -1 <<<"$out")"
  else note "refused: $d"; fi
}
renders() { # description, helm args...
  local d="$1" out; shift
  if out="$(render "$@")"; then note "renders: $d"; else fail "$d: refused: $(grep -m1 -F 'Error' <<<"$out")"; fi
}

echo "== plain-http OTLP override with otel mTLS"
http=http://elitea-otel-collector:4318
refuses "main.env http endpoint" "main.env.OTEL_EXPORTER_OTLP_ENDPOINT" --set "main.env.OTEL_EXPORTER_OTLP_ENDPOINT=$http"
refuses "scheduler.env http endpoint" "Remove scheduler.env.OTEL_EXPORTER_OTLP_ENDPOINT" --set "scheduler.env.OTEL_EXPORTER_OTLP_ENDPOINT=$http"
refuses "vector.env http traces endpoint" "vector.env.OTEL_EXPORTER_OTLP_TRACES_ENDPOINT" --set "vector.env.OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=$http"
renders "http override on a component that is off" --set deepwiki.enabled=false --set "deepwiki.env.OTEL_EXPORTER_OTLP_ENDPOINT=$http"
renders "http override with OTEL_SDK_DISABLED" --set-string main.env.OTEL_SDK_DISABLED=true --set "main.env.OTEL_EXPORTER_OTLP_ENDPOINT=$http"
renders "no override" 
renders "https override" --set "main.env.OTEL_EXPORTER_OTLP_ENDPOINT=https://elitea-otel-collector:4317"
renders "http override with otelCollector.mtls.enabled=false" --set otelCollector.mtls.enabled=false --set "main.env.OTEL_EXPORTER_OTLP_ENDPOINT=$http"
renders "http override with global.otelEndpoint (no client certificate)" --set global.otelEndpoint=http://external:4318 --set "main.env.OTEL_EXPORTER_OTLP_ENDPOINT=$http"

echo "== namespaced Issuers per component, ClusterIssuer chart-wide default"
refuses "internal CA named as an Issuer per component" "certManager.issuers.internal.kind to Issuer" \
  --set llmGateway.mtls.issuerRef.name=elitea-internal-ca --set llmGateway.mtls.issuerRef.kind=Issuer
refuses "runtime CA named as an Issuer per component" "certManager.issuers.runtime.kind to Issuer" \
  --set vector.mtls.issuerRef.name=elitea-runtime-ca --set vector.mtls.issuerRef.kind=Issuer
renders "internal.kind set to Issuer" --set llmGateway.mtls.issuerRef.name=elitea-internal-ca \
  --set llmGateway.mtls.issuerRef.kind=Issuer --set certManager.issuers.internal.kind=Issuer
renders "runtime.kind set to Issuer" --set vector.mtls.issuerRef.name=elitea-runtime-ca \
  --set vector.mtls.issuerRef.kind=Issuer --set certManager.issuers.runtime.kind=Issuer
renders "the collector names its own issuer" --set llmGateway.mtls.issuerRef.name=elitea-internal-ca \
  --set llmGateway.mtls.issuerRef.kind=Issuer --set otelCollector.mtls.issuerRef.name=elitea-internal-ca \
  --set otelCollector.mtls.issuerRef.kind=Issuer
refuses "an Issuer of the operator's own name, the default still ClusterIssuer" "certManager.issuers.internal.kind to Issuer" --set llmGateway.mtls.issuerRef.name=team-issuer --set llmGateway.mtls.issuerRef.kind=Issuer
renders "a NATS Issuer ref is not a CA of these certificates" --set natsClient.tls.issuerRef.name=nats-ca --set natsClient.tls.issuerRef.kind=Issuer
renders "ClusterIssuer per component" --set llmGateway.mtls.issuerRef.name=elitea-internal-ca --set llmGateway.mtls.issuerRef.kind=ClusterIssuer
renders "the chart creates the issuers" --set certManager.issuers.create=true \
  --set certManager.issuers.runtime.caSecretName=elitea-runtime-ca \
  --set llmGateway.mtls.issuerRef.name=elitea-internal-ca --set llmGateway.mtls.issuerRef.kind=Issuer

if [ "$failures" != 0 ]; then echo "$failures failure(s)" >&2; exit 1; fi
echo "chart upgrade guards: ok"
