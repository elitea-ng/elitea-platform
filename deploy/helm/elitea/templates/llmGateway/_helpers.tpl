{{- define "elitea-llm-gateway.name" -}}
{{- default "elitea-llm-gateway" .Values.llmGateway.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Release-INDEPENDENT on purpose. These names are certificate material: the
runtime mTLS server certificates carry DNS SANs for them, the worker dials
control/output/content/platform on `elitea-main` (platform_origin is
`https://elitea-main:9446`). Helm's usual
"<release>-<chart>" would rename them per release and fail every handshake with
an error that reads like a trust problem, nowhere near the rename.

There is exactly one of each per release, so there is nothing for a release
prefix to disambiguate. Override only alongside re-minting the certificate.
*/}}
{{- define "elitea-llm-gateway.fullname" -}}
{{- default "elitea-llm-gateway" .Values.llmGateway.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "elitea-llm-gateway.labels" -}}
helm.sh/chart: {{ include "elitea-llm-gateway.name" . }}-{{ .Chart.Version }}
{{ include "elitea-llm-gateway.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "elitea-llm-gateway.selectorLabels" -}}
app.kubernetes.io/name: {{ include "elitea-llm-gateway.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
elitea-llm-gateway.validateGuards — issue #467.

Two guards in cmd/elitea-llm-gateway/main.go do NOTHING when their variable is
empty, and the chart shipped both empty. Neither can be given a correct default
value, because both name origins and hosts that only the operator knows. So the
chart refuses to render until the operator states each posture.

This is deliberate, and it is the point of the issue: a guard an operator must
remember to arm is a guard that stays off. The chart shipped both empty and both
were off in every Kubernetes install.

Rendered from deployment.yaml, which always renders, so `helm template` runs
these checks on every values file.
*/}}
{{- define "elitea-llm-gateway.validateGuards" -}}
{{- $env := .Values.llmGateway.env | default dict -}}

{{/*
  Guard #1, request time. account.New matches a credential api_base against
  these origins and refuses one that points back at this gateway. With no
  origin the comparison has nothing to compare against and every credential
  passes; main.go says so at startup and then serves anyway.

  There is no legitimate empty posture here, unlike the egress allowlist below.
  A credential whose api_base is the platform's own /llm origin is never valid:
  it is a routing loop, and it sends the tenant's own key back into the gateway.
*/}}
{{- if not (get $env "GATEWAY_SELF_LLM_ORIGINS") -}}
{{- fail "env.GATEWAY_SELF_LLM_ORIGINS is empty, so the request-time SELF_REFERENTIAL_CREDENTIAL guard (spec §2.6 guard #1) does nothing and every credential passes it. List every origin that reaches this deployment's /llm surface, public and in-cluster, comma-separated. Example: \"https://elitea.example.com/llm/v1,http://elitea-main:8080/llm/v1\". This chart cannot supply a default, because only you know the origins; a guessed origin would guard a name nobody uses and read as armed." -}}
{{- end -}}

{{/*
  Guard #2, the egress allowlist. This one HAS two legitimate postures, so the
  chart makes the operator name one instead of inventing a host list.

  Read internal/account/egress.go and account.go: the empty value is not simply
  "off". AllowPrivateNetwork is set from egress.configured(), so the two modes
  differ in BOTH directions:

    empty      any PUBLIC host, no restriction; bifrost's SSRF-safe dialer
               stays armed, so every PRIVATE host is refused. A self-hosted
               vLLM or Ollama on a private network cannot work at all.
    non-empty  only the listed hosts; private hosts become reachable for the
               self-hosted provider classes.

  So "unrestricted" and "closed" are simultaneously true of the empty value,
  for different destinations. An operator has to choose knowingly.
*/}}
{{- $posture := .Values.llmGateway.egressPosture | toString -}}
{{- $allowlist := get $env "GATEWAY_EGRESS_ALLOWLIST" | toString -}}
{{- $allowed := list "allowlist" "public-unrestricted" -}}
{{- if not (has $posture $allowed) -}}
{{- fail (printf "egressPosture must be one of %v, and it is %q. This states which egress policy the deployment runs, because the empty GATEWAY_EGRESS_ALLOWLIST is permissive and restrictive at the same time (issue #467): it accepts ANY public host a tenant names in api_base, and it refuses EVERY private host, so a self-hosted vLLM or Ollama cannot work. Set egressPosture=\"allowlist\" and list your model hosts in env.GATEWAY_EGRESS_ALLOWLIST, or set egressPosture=\"public-unrestricted\" to accept that any tenant may send its own credential to any public address." $allowed $posture) -}}
{{- end -}}
{{- if and (eq $posture "allowlist") (not $allowlist) -}}
{{- fail "egressPosture=\"allowlist\" needs env.GATEWAY_EGRESS_ALLOWLIST. Entries are host, host:port, *.domain or *.domain:port, comma-separated. Example: \"vllm.ml.svc.cluster.local:8000,ollama.ml.svc.cluster.local:11434\". Pin the port where you can." -}}
{{- end -}}
{{- if and (eq $posture "public-unrestricted") $allowlist -}}
{{- fail "egressPosture=\"public-unrestricted\" contradicts env.GATEWAY_EGRESS_ALLOWLIST, which is not empty. A non-empty allowlist makes the gateway restrict api_base hosts and permit private destinations, which is the \"allowlist\" posture. Set egressPosture=\"allowlist\", or clear env.GATEWAY_EGRESS_ALLOWLIST." -}}
{{- end -}}

{{/*
  Guard #3, budget enforcement at startup — issue #304.

  The budget counters live in NATS. A gateway with no GATEWAY_NATS_URL wires no
  budget gate, admits every request, bills nothing, AND reports ready: the
  /readyz gate is scoped to a CONFIGURED NATS, so an unconfigured one looks like
  the deliberate NATS-less posture it also is. Every ceiling an operator authors
  on the governance page is then ignored, with no probe and no log line at the
  moment the ceiling is saved.

  deployment.yaml fills GATEWAY_NATS_URL from the `natsClient` block when
  env does not set it, so the empty case reaches a pod only when that block
  names no service. This refuses that combination at render time.

  LLM_BUDGET_REQUIRE_ENFORCEMENT is checked here as well, because it is the one
  setting that can turn the binary's own startup refusal off. Only three values
  exist; the binary reads any other one as "auto", and a values file that says
  "false" while the operator believes it says "off" is exactly the silent-drift
  shape this file exists to stop.
*/}}
{{- $require := get $env "LLM_BUDGET_REQUIRE_ENFORCEMENT" | toString -}}
{{- $requireAllowed := list "" "auto" "on" "off" -}}
{{- if not (has $require $requireAllowed) -}}
{{- fail (printf "env.LLM_BUDGET_REQUIRE_ENFORCEMENT must be one of auto, on or off, and it is %q. cmd/elitea-llm-gateway reads any other value as \"auto\", so this value does not do what it says. Use \"on\" to refuse to start whenever the budget gate is not wired, \"auto\" (the default) to refuse only when budgets are authored and GATEWAY_NATS_URL is empty, or \"off\" to serve unmetered on purpose (issue #304)." $require) -}}
{{- end -}}
{{- if and (eq $require "off") (not .Values.llmGateway.acknowledgeUnenforcedBudgets) -}}
{{- fail "env.LLM_BUDGET_REQUIRE_ENFORCEMENT=\"off\" turns off the startup refusal, so this gateway starts and serves /llm even when it can enforce no budget at all. Set llmGateway.acknowledgeUnenforcedBudgets=true to state that this deployment accepts unmetered spend, or remove the setting to keep the default \"auto\" posture (issue #304)." -}}
{{- end -}}
{{- if and (not (get $env "GATEWAY_NATS_URL")) (not .Values.natsClient.service) -}}
{{- fail "the gateway would render with an empty GATEWAY_NATS_URL: env.GATEWAY_NATS_URL is unset and natsClient.service names no NATS. The budget counters live in NATS, so that pod enforces no ceiling, bills nothing, and still reports ready — and it refuses to start once a budget row exists (issue #304). Set natsClient.service, or set env.GATEWAY_NATS_URL to the address of a NATS this deployment shares with the scheduler." -}}
{{- end -}}
{{- end }}

{{- define "elitea-llm-gateway.serviceAccountName" -}}
{{- if .Values.llmGateway.serviceAccount.create }}
{{- default (include "elitea-llm-gateway.fullname" .) .Values.llmGateway.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.llmGateway.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
elitea-llm-gateway.refuseVaultKey — the gateway holds NO vault master key.

Since #2974 the gateway receives every provider and guardrail secret from
elitea-main over ProviderCredentialService and opens no vault itself, so a key
in its environment is a second copy of the most sensitive value in the
installation for no reason (#2975). The render fails when one is named, in
llmGateway.env or llmGateway.secrets, rather than ignoring it silently. The key
elitea-main reads lives in vault.masterKey (or main.secrets.SECRETS_MASTER_KEY,
or the vault.keyring mount). The gateway's old development opt-out,
ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS, has nothing left to opt out of and is
refused for the same reason.
*/}}
{{- define "elitea-llm-gateway.refuseVaultKey" -}}
{{- range $name := list "SECRETS_MASTER_KEY" "ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS" -}}
{{- if or (hasKey ($.Values.llmGateway.env | default dict) $name) (hasKey ($.Values.llmGateway.secrets | default dict) $name) -}}
{{- $old := get ($.Values.llmGateway.secrets | default dict) $name -}}
{{- $where := "" -}}
{{- if and $old (kindIs "map" $old) $old.secretName -}}{{- $where = printf " Your entry names Secret %q, key %q: if elitea-main relied on it, move that secretName and key to vault.masterKey." $old.secretName (default "" $old.key) -}}{{- end -}}
{{- fail (printf "llmGateway.env/llmGateway.secrets %s is refused: the LLM gateway holds no vault master key since #2974 (it takes provider secrets from elitea-main). Remove it from llmGateway. elitea-main reads the key from vault.masterKey (default Secret elitea-llm-gateway-secrets, key secrets-master-key), main.secrets.SECRETS_MASTER_KEY or the vault.keyring mount (issue #2975).%s" $name $where) -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea-llm-gateway.workloadIdentity — the resolved keyless-credential wiring
(#3887), as JSON for fromJson. ONE value, llmGateway.workloadIdentity.source,
picks where the gateway's identity comes from; the deployment, the
ServiceAccount, the NetworkPolicy and NOTES.txt all read this one result, so
they cannot disagree.

  enabled      false: the settings of every source are inert and nothing else
               is validated or rendered (a stale source block never fails an
               install that has the mode off)
  source       gcp | kubernetes | aws-irsa | aws-pod-identity |
               azure-workload-identity | azure-managed-identity
  annotations  ServiceAccount annotations the source needs, merged into
               llmGateway.serviceAccount.annotations; a different value already
               there for the same key fails the render rather than silently
               winning
  podLabels    pod labels the source's webhook keys on
  env          extra GATEWAY_WORKLOAD_IDENTITY_* variables
  audiences    kubernetes source: target name -> projected token audience
  expirationSeconds  kubernetes source: projected token lifetime
  metadata     link-local identity endpoint(s) the NetworkPolicy opens:
               gcp (today's two GKE rules), azure-imds, aws-agent, or none
*/}}
{{- define "elitea-llm-gateway.workloadIdentity" -}}
{{- $wi := .Values.llmGateway.workloadIdentity | default dict -}}
{{- if not (kindIs "bool" (get $wi "enabled")) -}}{{- fail "llmGateway.workloadIdentity.enabled must be true or false" -}}{{- end -}}
{{- if not $wi.enabled -}}
{{- dict "enabled" false "annotations" (dict) "podLabels" (dict) "env" (dict) "audiences" (dict) "metadata" "none" | toJson -}}
{{- else -}}
{{- $source := (get $wi "source") | default "gcp" -}}
{{- $sources := list "gcp" "kubernetes" "aws-irsa" "aws-pod-identity" "azure-workload-identity" "azure-managed-identity" -}}
{{- if not (and (kindIs "string" $source) (has $source $sources)) -}}{{- fail (printf "llmGateway.workloadIdentity.source %v is unknown: use one of %s" $source (join ", " $sources)) -}}{{- end -}}
{{- $annotations := dict -}}
{{- $labels := dict -}}
{{- $env := dict -}}
{{- $audiences := dict -}}
{{- $expiry := 3600 -}}
{{- $metadata := "none" -}}
{{- if eq $source "gcp" -}}
{{- $g := get $wi "gcp" | default dict -}}
{{- if $g.serviceAccount -}}{{- $_ := set $annotations "iam.gke.io/gcp-service-account" (toString $g.serviceAccount) -}}{{- end -}}
{{- if $g.awsAudience -}}{{- $_ := set $env "GATEWAY_WORKLOAD_IDENTITY_AWS_AUDIENCE" (toString $g.awsAudience) -}}{{- end -}}
{{- if $g.azureAudience -}}{{- $_ := set $env "GATEWAY_WORKLOAD_IDENTITY_AZURE_AUDIENCE" (toString $g.azureAudience) -}}{{- end -}}
{{- $metadata = "gcp" -}}
{{- else if eq $source "kubernetes" -}}
{{- $k := get $wi "kubernetes" | default dict -}}
{{- $a := get $k "audiences" | default dict -}}
{{- range $t := list "aws" "azure" "gcp" -}}
{{- if get $a $t -}}{{- $_ := set $audiences $t (toString (get $a $t)) -}}{{- end -}}
{{- end -}}
{{- if not $audiences -}}{{- fail "llmGateway.workloadIdentity.source is kubernetes but llmGateway.workloadIdentity.kubernetes.audiences names no target: set at least one of aws, azure or gcp to the audience that target's token exchange expects" -}}{{- end -}}
{{- if $k.expirationSeconds -}}{{- $expiry = int $k.expirationSeconds -}}{{- end -}}
{{- if lt $expiry 600 -}}{{- fail "llmGateway.workloadIdentity.kubernetes.expirationSeconds must be at least 600 (the API server's minimum)" -}}{{- end -}}
{{- $_ := set $env "GATEWAY_WORKLOAD_IDENTITY_TOKEN_DIR" "/var/run/secrets/elitea.ai/workload-identity" -}}
{{- else if eq $source "aws-irsa" -}}
{{- $r := get $wi "awsIrsa" | default dict -}}
{{- if not $r.roleArn -}}{{- fail "llmGateway.workloadIdentity.source is aws-irsa but llmGateway.workloadIdentity.awsIrsa.roleArn is empty: it becomes the eks.amazonaws.com/role-arn ServiceAccount annotation the EKS pod identity webhook acts on" -}}{{- end -}}
{{- $_ := set $annotations "eks.amazonaws.com/role-arn" (toString $r.roleArn) -}}
{{- else if eq $source "aws-pod-identity" -}}
{{- $metadata = "aws-agent" -}}
{{- else if eq $source "azure-workload-identity" -}}
{{- $z := get $wi "azureWorkloadIdentity" | default dict -}}
{{- if not $z.clientId -}}{{- fail "llmGateway.workloadIdentity.source is azure-workload-identity but llmGateway.workloadIdentity.azureWorkloadIdentity.clientId is empty: it becomes the azure.workload.identity/client-id ServiceAccount annotation the AKS webhook acts on" -}}{{- end -}}
{{- $_ := set $annotations "azure.workload.identity/client-id" (toString $z.clientId) -}}
{{- if $z.tenantId -}}{{- $_ := set $annotations "azure.workload.identity/tenant-id" (toString $z.tenantId) -}}{{- end -}}
{{- $_ := set $labels "azure.workload.identity/use" "true" -}}
{{- else if eq $source "azure-managed-identity" -}}
{{- $m := get $wi "azureManagedIdentity" | default dict -}}
{{- if $m.clientId -}}{{- $_ := set $env "GATEWAY_WORKLOAD_IDENTITY_AZURE_CLIENT_ID" (toString $m.clientId) -}}{{- end -}}
{{- $metadata = "azure-imds" -}}
{{- end -}}
{{- $existing := .Values.llmGateway.serviceAccount.annotations | default dict -}}
{{- range $key, $value := $annotations -}}
{{- if and (hasKey $existing $key) (ne (toString (get $existing $key)) $value) -}}{{- fail (printf "llmGateway.serviceAccount.annotations.%q is %q but llmGateway.workloadIdentity (source %s) sets %q: keep one of them" $key (toString (get $existing $key)) $source $value) -}}{{- end -}}
{{- end -}}
{{- dict "enabled" true "source" $source "annotations" $annotations "podLabels" $labels "env" $env "audiences" $audiences "expirationSeconds" $expiry "metadata" $metadata | toJson -}}
{{- end -}}
{{- end }}
