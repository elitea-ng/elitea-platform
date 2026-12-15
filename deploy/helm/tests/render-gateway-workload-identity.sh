#!/usr/bin/env bash
# render-gateway-workload-identity.sh — keyless platform credentials (GKE, and
# the #3887 sources: kubernetes, AWS IRSA / Pod Identity, Azure).
#
# llmGateway.workloadIdentity.enabled lets a PLATFORM provider (vertex_ai or
# ai_dial) sign in with the gateway pod's Google identity instead of a key
# (services/elitea-llm-gateway/internal/account/workload_identity.go). The
# chart's part:
#
#   * it renders GATEWAY_WORKLOAD_IDENTITY_ENABLED from that ONE value, "false"
#     by default, and refuses the same name in llmGateway.env;
#   * it puts llmGateway.serviceAccount.annotations (the GKE binding) on the
#     gateway's ServiceAccount;
#   * the gateway NetworkPolicy opens the GKE metadata server ONLY when the mode
#     is on, as two /32 rules, and keeps 169.254.0.0/16 out of the public rule.
#
# Every assertion reads the RENDERED objects.
#
# Usage: deploy/helm/tests/render-gateway-workload-identity.sh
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
# The same settled guards render-gateway-master-key.sh uses, so every result
# below can only come from the workload-identity logic.
ONLY_GATEWAY=(--set main.enabled=false --set web.enabled=false --set scheduler.enabled=false
  --set otelCollector.enabled=false --set worker.enabled=false
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted
  --set networkPolicies.main.noExternalIngress=true
  --set llmGateway.networkPolicy.enabled=true)
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

for tool in helm yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-gateway-workload-identity.sh needs $tool on PATH" >&2; exit 2; }
done

render() {
  local out="$1"
  shift
  helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_GATEWAY[@]}" "$@" >"$out" 2>"$WORK/err.txt" || {
    cat "$WORK/err.txt" >&2
    return 1
  }
}

# wiEnv <file> — the value of GATEWAY_WORKLOAD_IDENTITY_ENABLED on the gateway.
wiEnv() {
  yq 'select(.kind == "Deployment" and .metadata.name == "elitea-llm-gateway") | .spec.template.spec.containers[0].env[] | select(.name == "GATEWAY_WORKLOAD_IDENTITY_ENABLED") | .value' "$1"
}

# metadataRules <file> — the egress peers of the gateway policy that name a
# 169.254.x address as their CIDR.
metadataRules() {
  yq 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-llm-gateway-egress") | .spec.egress[].to[].ipBlock.cidr | select(. == "169.254.*" or . == "fd00:ec2::*")' "$1"
}

refuses() {
  local description="$1" expected="$2"
  shift 2
  local output
  if output="$(helm template --api-versions cert-manager.io/v1 test-release "$CHART" "${ONLY_GATEWAY[@]}" "$@" 2>&1)"; then
    fail "the chart rendered $description"
  elif grep -qE "$expected" <<<"$output"; then
    pass "the chart refuses $description while it renders"
  else
    fail "the chart refuses $description but the message does not name '$expected':
$output"
  fi
}

# 1. Default: the mode is stated as off, and the metadata server stays closed.
if render "$WORK/default.yaml"; then
  [ "$(wiEnv "$WORK/default.yaml")" = "false" ] \
    && pass "the default renders GATEWAY_WORKLOAD_IDENTITY_ENABLED=false" \
    || fail "the default does not render GATEWAY_WORKLOAD_IDENTITY_ENABLED=false"
  [ -z "$(metadataRules "$WORK/default.yaml")" ] \
    && pass "the default policy opens no metadata address" \
    || fail "the default policy opens a metadata address: $(metadataRules "$WORK/default.yaml")"
  yq 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-llm-gateway-egress") | .spec.egress[].to[] | select(.ipBlock.except) | .ipBlock.except[]' \
    "$WORK/default.yaml" | grep -cE '^169[.]254[.]0[.]0/16( |$)' >/dev/null \
    && pass "the public rule excludes 169.254.0.0/16" \
    || fail "the public rule does not exclude 169.254.0.0/16"
  [ "$(yq 'select(.kind == "ServiceAccount" and .metadata.name == "elitea-llm-gateway") | .metadata.annotations' "$WORK/default.yaml")" = "null" ] \
    && pass "the default ServiceAccount carries no annotations" \
    || fail "the default ServiceAccount carries annotations"
else
  fail "the default values do not render"
fi

# 2. Enabled with a GKE binding: the env says true, the ServiceAccount carries
# the binding, and the policy opens exactly the two metadata /32s.
if render "$WORK/enabled.yaml" --set llmGateway.workloadIdentity.enabled=true \
  --set-string 'llmGateway.serviceAccount.annotations.iam\.gke\.io/gcp-service-account=gw@render.iam.gserviceaccount.com'; then
  [ "$(wiEnv "$WORK/enabled.yaml")" = "true" ] \
    && pass "enabled renders GATEWAY_WORKLOAD_IDENTITY_ENABLED=true" \
    || fail "enabled does not render GATEWAY_WORKLOAD_IDENTITY_ENABLED=true"
  [ "$(yq 'select(.kind == "ServiceAccount" and .metadata.name == "elitea-llm-gateway") | .metadata.annotations["iam.gke.io/gcp-service-account"]' "$WORK/enabled.yaml")" = "gw@render.iam.gserviceaccount.com" ] \
    && pass "the gateway ServiceAccount carries the GKE binding" \
    || fail "the gateway ServiceAccount does not carry the GKE binding"
  [ "$(metadataRules "$WORK/enabled.yaml" | sort | tr '\n' ' ')" = "169.254.169.252/32 169.254.169.254/32 " ] \
    && pass "enabled opens exactly the two GKE metadata /32s" \
    || fail "enabled opens these metadata addresses: $(metadataRules "$WORK/enabled.yaml" | tr '\n' ' ')"
  yq 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-llm-gateway-egress") | .spec.egress[] | select(.to[0].ipBlock.cidr == "169.254.169.254/32") | .ports[].port' \
    "$WORK/enabled.yaml" | grep -cx '80' >/dev/null \
    && pass "the metadata rule opens port 80 only" \
    || fail "the metadata rule does not open port 80"
  yq 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-llm-gateway-egress") | .spec.egress[].to[] | select(.ipBlock.except) | .ipBlock.except[]' \
    "$WORK/enabled.yaml" | grep -cE '^169[.]254[.]0[.]0/16( |$)' >/dev/null \
    && pass "the public rule still excludes 169.254.0.0/16 when enabled" \
    || fail "enabling the mode removed 169.254.0.0/16 from the public exclusions"
else
  fail "the enabled values do not render"
fi

# 3. One source only, and a boolean only.
refuses "GATEWAY_WORKLOAD_IDENTITY_ENABLED set in llmGateway.env" "owned by the chart" \
  --set-string llmGateway.env.GATEWAY_WORKLOAD_IDENTITY_ENABLED=true
refuses "a non-boolean llmGateway.workloadIdentity.enabled" "must be true or false" \
  --set-string llmGateway.workloadIdentity.enabled=yes

# 4. Sources (#3887). gwDep selects the gateway Deployment from a render.
gwDep() { yq 'select(.kind == "Deployment" and .metadata.name == "elitea-llm-gateway") | '"$2" "$1"; }
gwSA() { yq 'select(.kind == "ServiceAccount" and .metadata.name == "elitea-llm-gateway") | '"$2" "$1"; }
envOf() { gwDep "$1" ".spec.template.spec.containers[0].env[] | select(.name == \"$2\") | .value"; }
peers() { yq 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-llm-gateway-egress") | .spec.egress[].to[].ipBlock.cidr | select(. == "169.254.*" or . == "fd00:ec2::*")' "$1" | sort | tr '\n' ' '; }
expect() { # expect <description> <actual> <wanted>
  [ "$2" = "$3" ] && pass "$1" || fail "$1: got '$2', wanted '$3'"
}
WI=(--set llmGateway.workloadIdentity.enabled=true)

# Enabled with no source set: the GKE behaviour, now naming its source.
render "$WORK/gcp.yaml" "${WI[@]}" || fail "gcp default source does not render"
expect "unset source renders SOURCE=gcp" "$(envOf "$WORK/gcp.yaml" GATEWAY_WORKLOAD_IDENTITY_SOURCE)" gcp
expect "gcp sets no audience or token dir" "$(envOf "$WORK/gcp.yaml" GATEWAY_WORKLOAD_IDENTITY_TOKEN_DIR)$(envOf "$WORK/gcp.yaml" GATEWAY_WORKLOAD_IDENTITY_AWS_AUDIENCE)" ""
render "$WORK/gcp2.yaml" "${WI[@]}" --set-string llmGateway.workloadIdentity.gcp.serviceAccount=gw@render.iam.gserviceaccount.com \
  --set-string llmGateway.workloadIdentity.gcp.awsAudience=sts.amazonaws.com \
  --set-string llmGateway.workloadIdentity.gcp.azureAudience=api://AzureADTokenExchange || fail "gcp settings do not render"
expect "gcp.serviceAccount renders the GKE annotation" "$(gwSA "$WORK/gcp2.yaml" '.metadata.annotations["iam.gke.io/gcp-service-account"]')" gw@render.iam.gserviceaccount.com
expect "gcp.awsAudience renders" "$(envOf "$WORK/gcp2.yaml" GATEWAY_WORKLOAD_IDENTITY_AWS_AUDIENCE)" sts.amazonaws.com
expect "gcp.azureAudience renders" "$(envOf "$WORK/gcp2.yaml" GATEWAY_WORKLOAD_IDENTITY_AZURE_AUDIENCE)" api://AzureADTokenExchange

# kubernetes: one projected token per audience, read-only mount, token dir env.
render "$WORK/k8s.yaml" "${WI[@]}" --set llmGateway.workloadIdentity.source=kubernetes \
  --set-string llmGateway.workloadIdentity.kubernetes.audiences.aws=sts.amazonaws.com \
  --set-string llmGateway.workloadIdentity.kubernetes.audiences.gcp=//iam.googleapis.com/render-audience \
  --set llmGateway.workloadIdentity.kubernetes.expirationSeconds=1800 || fail "kubernetes source does not render"
expect "kubernetes renders SOURCE" "$(envOf "$WORK/k8s.yaml" GATEWAY_WORKLOAD_IDENTITY_SOURCE)" kubernetes
expect "kubernetes renders TOKEN_DIR" "$(envOf "$WORK/k8s.yaml" GATEWAY_WORKLOAD_IDENTITY_TOKEN_DIR)" /var/run/secrets/elitea.ai/workload-identity
expect "kubernetes projects exactly the named targets" \
  "$(gwDep "$WORK/k8s.yaml" '.spec.template.spec.volumes[] | select(.name == "workload-identity") | .projected.sources[] | .serviceAccountToken.path' | tr '\n' ' ')" "aws gcp "
expect "kubernetes aws audience" "$(gwDep "$WORK/k8s.yaml" '.spec.template.spec.volumes[] | select(.name == "workload-identity") | .projected.sources[] | select(.serviceAccountToken.path == "aws") | .serviceAccountToken.audience')" sts.amazonaws.com
expect "kubernetes gcp audience" "$(gwDep "$WORK/k8s.yaml" '.spec.template.spec.volumes[] | select(.name == "workload-identity") | .projected.sources[] | select(.serviceAccountToken.path == "gcp") | .serviceAccountToken.audience')" //iam.googleapis.com/render-audience
expect "kubernetes token files readable without an fsGroup" "$(gwDep "$WORK/k8s.yaml" '.spec.template.spec.volumes[] | select(.name == "workload-identity") | .projected.defaultMode')" 0444
expect "kubernetes token lifetime" "$(gwDep "$WORK/k8s.yaml" '.spec.template.spec.volumes[] | select(.name == "workload-identity") | .projected.sources[0].serviceAccountToken.expirationSeconds')" 1800
expect "kubernetes mounts read-only at the token dir" \
  "$(gwDep "$WORK/k8s.yaml" '.spec.template.spec.containers[0].volumeMounts[] | select(.name == "workload-identity") | .mountPath + " " + (.readOnly | tostring)')" "/var/run/secrets/elitea.ai/workload-identity true"
expect "kubernetes opens no link-local address" "$(peers "$WORK/k8s.yaml")" ""
expect "kubernetes adds no ServiceAccount annotation" "$(gwSA "$WORK/k8s.yaml" '.metadata.annotations')" null

# aws-irsa
render "$WORK/irsa.yaml" "${WI[@]}" --set llmGateway.workloadIdentity.source=aws-irsa \
  --set-string llmGateway.workloadIdentity.awsIrsa.roleArn=arn:aws:iam::111122223333:role/render || fail "aws-irsa does not render"
expect "aws-irsa renders SOURCE" "$(envOf "$WORK/irsa.yaml" GATEWAY_WORKLOAD_IDENTITY_SOURCE)" aws-irsa
expect "aws-irsa annotates the role" "$(gwSA "$WORK/irsa.yaml" '.metadata.annotations["eks.amazonaws.com/role-arn"]')" arn:aws:iam::111122223333:role/render
expect "aws-irsa opens no link-local address" "$(peers "$WORK/irsa.yaml")" ""

# aws-pod-identity
render "$WORK/podid.yaml" "${WI[@]}" --set llmGateway.workloadIdentity.source=aws-pod-identity || fail "aws-pod-identity does not render"
expect "aws-pod-identity renders SOURCE" "$(envOf "$WORK/podid.yaml" GATEWAY_WORKLOAD_IDENTITY_SOURCE)" aws-pod-identity
expect "aws-pod-identity opens only the agent /32 and /128" "$(peers "$WORK/podid.yaml")" "169.254.170.23/32 fd00:ec2::23/128 "
expect "aws-pod-identity agent rule is port 80" \
  "$(yq 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-llm-gateway-egress") | .spec.egress[] | select(.to[0].ipBlock.cidr == "169.254.170.23/32") | .ports[].port' "$WORK/podid.yaml")" 80
expect "aws-pod-identity adds no ServiceAccount annotation" "$(gwSA "$WORK/podid.yaml" '.metadata.annotations')" null

# azure-workload-identity
render "$WORK/azwi.yaml" "${WI[@]}" --set llmGateway.workloadIdentity.source=azure-workload-identity \
  --set-string llmGateway.workloadIdentity.azureWorkloadIdentity.clientId=00000000-0000-0000-0000-000000000001 \
  --set-string llmGateway.workloadIdentity.azureWorkloadIdentity.tenantId=00000000-0000-0000-0000-000000000002 || fail "azure-workload-identity does not render"
expect "azure-workload-identity renders SOURCE" "$(envOf "$WORK/azwi.yaml" GATEWAY_WORKLOAD_IDENTITY_SOURCE)" azure-workload-identity
expect "azure-workload-identity client annotation" "$(gwSA "$WORK/azwi.yaml" '.metadata.annotations["azure.workload.identity/client-id"]')" 00000000-0000-0000-0000-000000000001
expect "azure-workload-identity tenant annotation" "$(gwSA "$WORK/azwi.yaml" '.metadata.annotations["azure.workload.identity/tenant-id"]')" 00000000-0000-0000-0000-000000000002
expect "azure-workload-identity pod label" "$(gwDep "$WORK/azwi.yaml" '.spec.template.metadata.labels["azure.workload.identity/use"]')" true
expect "azure-workload-identity opens no link-local address" "$(peers "$WORK/azwi.yaml")" ""
render "$WORK/azwi2.yaml" "${WI[@]}" --set llmGateway.workloadIdentity.source=azure-workload-identity \
  --set-string llmGateway.workloadIdentity.azureWorkloadIdentity.clientId=00000000-0000-0000-0000-000000000001 || fail "azure-workload-identity without tenant does not render"
expect "azure-workload-identity omits an unset tenant annotation" "$(gwSA "$WORK/azwi2.yaml" '.metadata.annotations["azure.workload.identity/tenant-id"]')" null

# azure-managed-identity
render "$WORK/azmi.yaml" "${WI[@]}" --set llmGateway.workloadIdentity.source=azure-managed-identity \
  --set-string llmGateway.workloadIdentity.azureManagedIdentity.clientId=00000000-0000-0000-0000-000000000003 || fail "azure-managed-identity does not render"
expect "azure-managed-identity renders SOURCE" "$(envOf "$WORK/azmi.yaml" GATEWAY_WORKLOAD_IDENTITY_SOURCE)" azure-managed-identity
expect "azure-managed-identity renders the client id" "$(envOf "$WORK/azmi.yaml" GATEWAY_WORKLOAD_IDENTITY_AZURE_CLIENT_ID)" 00000000-0000-0000-0000-000000000003
expect "azure-managed-identity opens only IMDS" "$(peers "$WORK/azmi.yaml")" "169.254.169.254/32 "
render "$WORK/azmi2.yaml" "${WI[@]}" --set llmGateway.workloadIdentity.source=azure-managed-identity || fail "system-assigned azure-managed-identity does not render"
expect "azure-managed-identity omits an unset client id" "$(envOf "$WORK/azmi2.yaml" GATEWAY_WORKLOAD_IDENTITY_AZURE_CLIENT_ID)" ""

# Source settings are inert while the mode is off.
render "$WORK/off.yaml" --set llmGateway.workloadIdentity.source=bogus || fail "an unknown source fails while the mode is off"
expect "disabled renders no SOURCE" "$(envOf "$WORK/off.yaml" GATEWAY_WORKLOAD_IDENTITY_SOURCE)" ""
expect "disabled opens no link-local address" "$(peers "$WORK/off.yaml")" ""

# Refusals.
refuses "an unknown source" "source bogus is unknown" "${WI[@]}" --set llmGateway.workloadIdentity.source=bogus
refuses "the kubernetes source with no audience" "audiences names no target" "${WI[@]}" --set llmGateway.workloadIdentity.source=kubernetes
refuses "a kubernetes token lifetime below the API minimum" "at least 600" "${WI[@]}" --set llmGateway.workloadIdentity.source=kubernetes \
  --set-string llmGateway.workloadIdentity.kubernetes.audiences.aws=sts.amazonaws.com --set llmGateway.workloadIdentity.kubernetes.expirationSeconds=60
refuses "aws-irsa without a role" "awsIrsa.roleArn is empty" "${WI[@]}" --set llmGateway.workloadIdentity.source=aws-irsa
refuses "azure-workload-identity without a client id" "azureWorkloadIdentity.clientId is empty" "${WI[@]}" --set llmGateway.workloadIdentity.source=azure-workload-identity
refuses "a role annotation that contradicts serviceAccount.annotations" "keep one of them" "${WI[@]}" --set llmGateway.workloadIdentity.source=aws-irsa \
  --set-string llmGateway.workloadIdentity.awsIrsa.roleArn=arn:aws:iam::111122223333:role/a \
  --set-string 'llmGateway.serviceAccount.annotations.eks\.amazonaws\.com/role-arn=arn:aws:iam::111122223333:role/b'
refuses "a GKE annotation that contradicts gcp.serviceAccount" "keep one of them" "${WI[@]}" \
  --set-string llmGateway.workloadIdentity.gcp.serviceAccount=a@render.iam.gserviceaccount.com \
  --set-string 'llmGateway.serviceAccount.annotations.iam\.gke\.io/gcp-service-account=b@render.iam.gserviceaccount.com'
refuses "GATEWAY_WORKLOAD_IDENTITY_SOURCE set in llmGateway.env" "owned by the chart" --set-string llmGateway.env.GATEWAY_WORKLOAD_IDENTITY_SOURCE=gcp
refuses "GATEWAY_WORKLOAD_IDENTITY_TOKEN_DIR set in llmGateway.env" "owned by the chart" --set-string llmGateway.env.GATEWAY_WORKLOAD_IDENTITY_TOKEN_DIR=/x
refuses "GATEWAY_WORKLOAD_IDENTITY_AWS_AUDIENCE set in llmGateway.secrets" "owned by the chart" \
  --set-string llmGateway.secrets.GATEWAY_WORKLOAD_IDENTITY_AWS_AUDIENCE.secretName=x --set-string llmGateway.secrets.GATEWAY_WORKLOAD_IDENTITY_AWS_AUDIENCE.key=y

if [ "$failures" -gt 0 ]; then
  echo "$failures check(s) failed" >&2
  exit 1
fi
echo "all workload-identity render checks passed"
