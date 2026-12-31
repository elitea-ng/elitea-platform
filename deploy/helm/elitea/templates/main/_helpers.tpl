{{- define "elitea-main.name" -}}
{{- default "elitea-main" .Values.main.nameOverride | trunc 63 | trimSuffix "-" }}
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
{{- define "elitea-main.fullname" -}}
{{- default "elitea-main" .Values.main.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "elitea-main.labels" -}}
helm.sh/chart: {{ include "elitea-main.name" . }}-{{ .Chart.Version }}
{{ include "elitea-main.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "elitea-main.selectorLabels" -}}
app.kubernetes.io/name: {{ include "elitea-main.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
elitea-main.podLabels — the pod template's labels: the selector labels plus
main.podLabels (#3623, for example azure.workload.identity/use: "true"). The
chart's labels win: a key of main.podLabels the chart sets fails the render
rather than being dropped in silence, because a changed selector label would
orphan the pods from their Deployment, Service, NetworkPolicy and PDB. A value
is a string or a boolean (values.schema.json refuses a number, which YAML
reads as a float and toString would print in exponent form); a boolean
renders as "true" or "false".
*/}}
{{- define "elitea-main.podLabels" -}}
{{- $labels := include "elitea-main.selectorLabels" . | fromYaml -}}
{{- $extra := .Values.main.podLabels | default dict -}}
{{- range $key, $value := $extra -}}
{{- if hasKey $labels $key -}}
{{- fail (printf "main.podLabels.%s: the chart sets this pod label (a selector label of elitea-main); remove it from main.podLabels" $key) -}}
{{- end -}}
{{- end -}}
{{- range $key, $value := $extra -}}
{{- $_ := set $labels $key (toString $value) -}}
{{- end -}}
{{- toYaml $labels -}}
{{- end }}

{{/*
elitea-main.webUpstream — ELITEA_WEB_UPSTREAM, the origin elitea-main relays
`/app…` and `/docs…` to (internal/api/webedge, #1359 P3). Empty when the chart
renders no elitea-web, which turns the relay and the `/` → `/app/` redirect
off and leaves elitea-main serving its own routes only.

elitea-main is the ONLY browser edge: the Ingress or HTTPRoute
(templates/main/ingress.yaml) is one `/` rule to it, and the path decisions a
split route used to make — the SPA, the docs, the MCP server inside `/app`, the
root redirect — are made in Go. The hop is browser traffic relayed, not a
service-to-service call, so it is plain HTTP to the web Service, the same
Service a browser-facing route once named directly.
*/}}
{{/*
elitea-main.goMemLimit — the GOMEMLIMIT value in bytes: main.goMemLimitPercent
percent of main.resources.limits.memory. Empty while the percent is 0 (the
default), so the Go runtime keeps its own behaviour and the pod's env is
unchanged. Go sets no soft limit by itself, so a pod that nears its limit
meets the kernel's OOM killer before the collector works harder; a soft limit
below the hard one makes it work harder first. Only Gi and Mi limits are read
(the same rule as the DeepWiki worker's cap), and a percent above 0 needs one.
*/}}
{{- define "elitea-main.goMemLimit" -}}
{{- $pct := (.Values.main.goMemLimitPercent | default 0) | int -}}
{{- if lt $pct 0 -}}
{{- fail (printf "main.goMemLimitPercent is %d; use 0 (off) or a percent from 1 to 100." $pct) -}}
{{- end -}}
{{- if gt $pct 100 -}}
{{- fail (printf "main.goMemLimitPercent is %d; use 0 (off) or a percent from 1 to 100." $pct) -}}
{{- end -}}
{{- if gt $pct 0 -}}
{{- $limit := (((.Values.main.resources | default dict).limits | default dict).memory | default "") | toString -}}
{{- $bytes := 0 -}}
{{- if regexMatch "^[0-9]+Gi$" $limit -}}
{{- $bytes = mul (trimSuffix "Gi" $limit | atoi) 1073741824 -}}
{{- else if regexMatch "^[0-9]+Mi$" $limit -}}
{{- $bytes = mul (trimSuffix "Mi" $limit | atoi) 1048576 -}}
{{- else -}}
{{- fail (printf "main.goMemLimitPercent is %d, so main.resources.limits.memory must be a whole number of Gi or Mi to derive GOMEMLIMIT from, got %q" $pct $limit) -}}
{{- end -}}
{{- div (mul (int64 $bytes) (int64 $pct)) 100 -}}
{{- end -}}
{{- end }}

{{- define "elitea-main.webUpstream" -}}
{{- if .Values.web.enabled -}}
{{- printf "http://%s:%v" (include "elitea-web.fullname" .) .Values.web.service.port -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.gkeIngress — "true" when the standard Ingress is a GKE one
(main.ingress.gke): gke.enabled, or className / the kubernetes.io/ingress.class
annotation naming gce or gce-internal. Empty otherwise, and always empty on
the HTTPRoute path (BackendConfig and FrontendConfig apply to a GKE Ingress
only; templates/guards.yaml refuses gke.enabled with gatewayApi).
*/}}
{{- define "elitea-main.gkeIngress" -}}
{{- $i := .Values.main.ingress -}}
{{- if and .Values.main.enabled $i.enabled (not $i.gatewayApi) -}}
{{- $class := index ($i.annotations | default dict) "kubernetes.io/ingress.class" | default "" -}}
{{- if or $i.gke.enabled (has $i.className (list "gce" "gce-internal")) (has $class (list "gce" "gce-internal")) -}}
true
{{- end -}}
{{- end -}}
{{- end }}

{{/* The BackendConfig the Service names: the chart's own, or the operator's. */}}
{{- define "elitea-main.gkeBackendConfigName" -}}
{{- $b := .Values.main.ingress.gke.backendConfig -}}
{{- if $b.create -}}{{- default (include "elitea-main.fullname" .) $b.name -}}{{- else -}}{{- $b.name -}}{{- end -}}
{{- end }}

{{/* The FrontendConfig the Ingress names: the chart's own, or the operator's. */}}
{{- define "elitea-main.gkeFrontendConfigName" -}}
{{- $f := .Values.main.ingress.gke.frontendConfig -}}
{{- if $f.create -}}{{- default (include "elitea-main.fullname" .) $f.name -}}{{- else -}}{{- $f.name -}}{{- end -}}
{{- end }}

{{/*
elitea-main.serviceAnnotations — the Service's annotations as a YAML map: the
GKE wiring (container-native load balancing and the BackendConfig binding on
the `http` port only — the runtime listeners on the same Service are gRPC
over mTLS and never sit behind the load balancer), then main.service.annotations,
which wins on a clash.
*/}}
{{- define "elitea-main.serviceAnnotations" -}}
{{- $out := dict -}}
{{- if include "elitea-main.gkeIngress" . -}}
{{- $_ := set $out "cloud.google.com/neg" (dict "ingress" true | toJson) -}}
{{- with include "elitea-main.gkeBackendConfigName" . -}}
{{- $_ := set $out "cloud.google.com/backend-config" (dict "ports" (dict "http" .) | toJson) -}}
{{- end -}}
{{- end -}}
{{- $out = merge (deepCopy (.Values.main.service.annotations | default dict)) $out -}}
{{- if $out }}{{ toYaml $out }}{{ end -}}
{{- end }}

{{/*
elitea-main.ingressAnnotations — the Ingress's annotations as a YAML map:
the GKE class, the FrontendConfig binding and the cert-manager issuer, then
main.ingress.annotations, which wins on a clash, and main.ingress.streamAnnotations
(long responses, #4856), which loses to every other source.

GKE's ingress controller is selected by the kubernetes.io/ingress.class
ANNOTATION. GKE ships no IngressClass object named gce or gce-internal, so an
Ingress with spec.ingressClassName: gce is ignored: no load balancer, and the
BackendConfig and FrontendConfig never apply. A className of gce or
gce-internal is therefore rendered as the annotation (elitea-main.ingressClassName
drops it from spec); gke.enabled with no class at all means gce.
*/}}
{{- define "elitea-main.ingressAnnotations" -}}
{{- $i := .Values.main.ingress -}}
{{- $out := dict -}}
{{- if include "elitea-main.gkeIngress" . -}}
{{- if not (hasKey ($i.annotations | default dict) "kubernetes.io/ingress.class") -}}
{{- $_ := set $out "kubernetes.io/ingress.class" (has $i.className (list "gce" "gce-internal") | ternary $i.className "gce") -}}
{{- end -}}
{{- with include "elitea-main.gkeFrontendConfigName" . -}}
{{- $_ := set $out "networking.gke.io/v1beta1.FrontendConfig" . -}}
{{- end -}}
{{- end -}}
{{- with $i.certManager -}}
{{- if .issuer }}{{ $_ := set $out "cert-manager.io/issuer" .issuer }}{{ end -}}
{{- if .clusterIssuer }}{{ $_ := set $out "cert-manager.io/cluster-issuer" .clusterIssuer }}{{ end -}}
{{- if .issuerKind }}{{ $_ := set $out "cert-manager.io/issuer-kind" .issuerKind }}{{ end -}}
{{- if .issuerGroup }}{{ $_ := set $out "cert-manager.io/issuer-group" .issuerGroup }}{{ end -}}
{{- end -}}
{{- $out = merge (deepCopy ($i.annotations | default dict)) $out (deepCopy ($i.streamAnnotations | default dict)) -}}
{{- if $out }}{{ toYaml $out }}{{ end -}}
{{- end }}

{{/*
elitea-main.ingressClassName — spec.ingressClassName, or empty: a GKE class
(gce, gce-internal) is an annotation, never an IngressClass name
(elitea-main.ingressAnnotations).
*/}}
{{- define "elitea-main.ingressClassName" -}}
{{- $c := .Values.main.ingress.className | default "" -}}
{{- if not (has $c (list "gce" "gce-internal")) }}{{ $c }}{{ end -}}
{{- end }}

{{- define "elitea-main.serviceAccountName" -}}
{{- if .Values.main.serviceAccount.create }}
{{- default (include "elitea-main.fullname" .) .Values.main.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.main.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
elitea-main.authenticationComposed — does this install authenticate at all?

"true" when the chart composes ANY credential plane, empty otherwise. Two
planes qualify, and neither is more real than the other:

  * fileConfig.authConfig — the Form authentication document. It is what
    cmd/elitea-main turns into a FormGraph.
  * env.OIDC_ISSUER_URL — the OIDC browser-session plane. A SAML or typed
    identity provider composes through the SAME session plane, so an install
    that federates SAML sets this too.

This helper exists because the chart used to spell "authenticated" as
"fileConfig.authConfig.enabled", which silently meant "Form only".
*/}}
{{- define "elitea-main.authenticationComposed" -}}
{{- $env := .Values.main.env | default dict -}}
{{- if or .Values.main.fileConfig.authConfig.enabled (get $env "OIDC_ISSUER_URL" | toString) -}}
true
{{- end -}}
{{- end -}}

{{/*
elitea-main.configurationsEnabled — the EFFECTIVE ELITEA_CONFIGURATIONS_ENABLED.

An operator's stated value always wins. values.yaml ships the key EMPTY, which
means "follow this deployment": the plane comes on when the install has both
prerequisites the chart can see — authentication, and the public project id
the binary requires — and stays off otherwise.

Why not ship a literal "true": the default values file has no authentication
and no public project id, so a literal would turn `helm template` with no
overrides into a failure and, past that, a CrashLoopBackOff. Why not keep the
literal "false": that is the gap. An install that HAS single sign-on and HAS
named its public project was still shipped a dark configuration plane, and had
to discover the flag to get credential and model-catalogue routes at all.

The rendered ConfigMap and every check below read this one helper, so the
manifest and the guards cannot disagree about what the plane is doing.
*/}}
{{- define "elitea-main.configurationsEnabled" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $stated := get $env "ELITEA_CONFIGURATIONS_ENABLED" | toString -}}
{{- if $stated -}}
{{- $stated -}}
{{- else if and (eq (include "elitea-main.authenticationComposed" .) "true") (include "elitea.aiProjectId" .) -}}
true
{{- else -}}
false
{{- end -}}
{{- end -}}

{{/*
elitea-main.indexTypesEnabled — the EFFECTIVE ELITEA_INDEX_TYPES_ENABLED.
elitea-main.applicationSkillsEnabled — the same, for the attached-skills read.

Both follow elitea-main.configurationsEnabled: an operator's stated value
always wins, values.yaml ships the key EMPTY, and empty means "follow this
deployment". The capability comes on when the install authenticates, and stays
off otherwise.

Why they must DERIVE and not stay a literal "false" (issues #394 and #395):
each route is now the ONLY handler for its path. The prototype fallbacks in
internal/api/router.go are deleted, so a shipped "false" is not a safe default
any more — it is a 404 on a path the published contract declares. A literal
"true" is equally wrong: the default values file has no authentication, and
cmd/elitea-main refuses to start without one.

The predicate is elitea-main.authenticationComposed, the same one the
Configurations plane uses, because the composition root now asks
productionAuthenticationComposed for these two capabilities as well. Form and
single sign-on both satisfy it; an install with neither does not.
*/}}
{{- define "elitea-main.indexTypesEnabled" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $stated := get $env "ELITEA_INDEX_TYPES_ENABLED" | toString -}}
{{- if $stated -}}
{{- $stated -}}
{{- else if eq (include "elitea-main.authenticationComposed" .) "true" -}}
true
{{- else -}}
false
{{- end -}}
{{- end -}}

{{- define "elitea-main.applicationSkillsEnabled" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $stated := get $env "ELITEA_APPLICATION_SKILLS_ENABLED" | toString -}}
{{- if $stated -}}
{{- $stated -}}
{{- else if eq (include "elitea-main.authenticationComposed" .) "true" -}}
true
{{- else -}}
false
{{- end -}}
{{- end -}}

{{/*
elitea-main.validateEventsNats — refuse a render where elitea-main cannot know
the NATS the gateway uses. When the gateway reads GATEWAY_NATS_URL from a Secret
(llmGateway.secrets), the chart cannot see the value, so deriving main's URL
from the `natsClient` block could point it at a different broker: soft alerts would
never reach the project stream, or main would crash on a host that does not
exist. The operator names main's URL as well — main.secrets (preferred when it
carries credentials) or main.env.
*/}}
{{- define "elitea-main.validateEventsNats" -}}
{{- $mainEnv := .Values.main.env | default dict -}}
{{- $mainSecrets := .Values.main.secrets | default dict -}}
{{- $gwSecrets := .Values.llmGateway.secrets | default dict -}}
{{- if and .Values.llmGateway.enabled (hasKey $gwSecrets "GATEWAY_NATS_URL") (not (get $mainEnv "ELITEA_EVENTS_NATS_URL")) (not (hasKey $mainSecrets "ELITEA_EVENTS_NATS_URL")) -}}
{{- fail "llmGateway.secrets supplies GATEWAY_NATS_URL from a Secret, so the chart cannot derive elitea-main's ELITEA_EVENTS_NATS_URL from it, and the `natsClient` block may name a different broker (budget soft alerts would never reach the project stream, or elitea-main would refuse to start on an unreachable host). Set main.secrets.ELITEA_EVENTS_NATS_URL to the same Secret and key." -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.validateCapabilities — issue #382.

The composition root gates whole capabilities on environment variables, and it
REFUSES TO START when a gated capability does not get its prerequisites. Before
this chart set the flags at all, every one of those refusals was unreachable,
because no Kubernetes install ever turned a capability on. Now that the chart
can turn them on, each refusal becomes a CrashLoopBackOff — a pod that starts,
fails, restarts, and reports the cause only in a log line.

This helper moves each of those refusals to `helm template` time. The operator
reads the reason on the terminal that ran the command, before any object
reaches the cluster.

Each check below names the exact Go source that would otherwise refuse at boot.
Keep them in step: a check that drifts from its source is worse than no check,
because it passes a manifest the binary then rejects.
*/}}
{{- define "elitea-main.validateCapabilities" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $runtime := .Values.main.runtime | default dict -}}

{{/*
  cmd/elitea-main/main.go: "ELITEA_CONFIGURATIONS_ENABLED requires an
  authenticated deployment".

  This check used to demand fileConfig.authConfig — the Form authentication
  DOCUMENT — because the composition root tested the FormGraph. That was never
  the requirement, and it made an install with real corporate single sign-on
  unable to turn the plane on at all: OIDC builds no FormGraph, so the whole
  credential and model-catalogue surface was unreachable and every LLM setup
  step fell back to deploy/scripts/seed-llm-api.py or raw SQL.

  cmd/elitea-main now asks productionAuthenticationComposed, which wants a
  reader of the caller's credential plus a principal validator. The OIDC
  session plane carries both, and the SAML/typed-provider plane composes with
  it. So this check asks for SOME authentication: fileConfig.authConfig (the
  Form document) or env.OIDC_ISSUER_URL (the single-sign-on plane).

  A deployment with NEITHER is still refused, in the chart and in the binary.
  The composition root hands the zero AuthConfig to that shape, and mounting
  credential write routes behind no credential is the failure this stops.
*/}}
{{- if eq (include "elitea-main.configurationsEnabled" .) "true" -}}
{{- if ne (include "elitea-main.authenticationComposed" .) "true" -}}
{{- fail "env.ELITEA_CONFIGURATIONS_ENABLED=\"true\" needs an authenticated deployment. Set fileConfig.authConfig.enabled=true and point fileConfig.authConfig.configMapName at an auth configuration ConfigMap, OR set env.OIDC_ISSUER_URL for a single-sign-on install. Without either, cmd/elitea-main refuses to start with \"ELITEA_CONFIGURATIONS_ENABLED requires an authenticated deployment\"." -}}
{{- end -}}
{{/*
  No public project id is needed here. An empty id means the first project, and
  the upgrade job (which every install and upgrade runs) stores its GUID in the
  database. elitea-main reads it there, and the gateway asks elitea-main. A chart cannot know
  that GUID, so it must not ask for it. Without the upgrade job and without an
  id, cmd/elitea-main still stops with "ELITEA_AI_PROJECT_ID is required".
*/}}
{{- end -}}

{{/*
  Same refusal, same source, for the project-information route.
*/}}
{{- if eq (get $env "ELITEA_PROJECT_INFO_ENABLED" | toString) "true" -}}
{{- if not .Values.main.fileConfig.authConfig.enabled -}}
{{- fail "env.ELITEA_PROJECT_INFO_ENABLED=\"true\" needs production authentication. Set fileConfig.authConfig.enabled=true and point fileConfig.authConfig.configMapName at an auth configuration ConfigMap." -}}
{{- end -}}
{{- end -}}

{{/*
  Same refusal again, for two more capabilities that need an authenticated
  deployment.

  The check used to ask for fileConfig.authConfig — the Form authentication
  DOCUMENT — because the composition root tested the FormGraph. #394 and #395
  changed that test to productionAuthenticationComposed, for the reason gap G2
  gives above: OIDC and SAML authenticate the same caller and build no
  FormGraph. So this asks for SOME authentication, through the same helper the
  Configurations plane uses.

  Both values are DERIVED when the operator states nothing. Reading the helper
  rather than the raw env key is what makes the check see a derived "true":
  reading the map would let a derived capability start with no authentication
  and fail at pod start instead of here.

  A deployment with NEITHER plane is still refused, in the chart and in the
  binary.
*/}}
{{- $capabilityGates := dict "ELITEA_INDEX_TYPES_ENABLED" (include "elitea-main.indexTypesEnabled" .) "ELITEA_APPLICATION_SKILLS_ENABLED" (include "elitea-main.applicationSkillsEnabled" .) -}}
{{- range $name, $effective := $capabilityGates -}}
{{- if eq $effective "true" -}}
{{- if ne (include "elitea-main.authenticationComposed" $) "true" -}}
{{- fail (printf "env.%s=\"true\" needs an authenticated deployment. Set fileConfig.authConfig.enabled=true and point fileConfig.authConfig.configMapName at an auth configuration ConfigMap, OR set env.OIDC_ISSUER_URL for a single-sign-on install. Without either, cmd/elitea-main refuses to start." $name) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
  ELITEA_CONFIGURATIONS_MUTATION_ENABLED is read inside the Configurations
  block: cmd/elitea-main/configurations_config.go refuses the mutation flag
  when the capability itself is off.
*/}}
{{- if eq (get $env "ELITEA_CONFIGURATIONS_MUTATION_ENABLED" | toString) "true" -}}
{{- if ne (include "elitea-main.configurationsEnabled" .) "true" -}}
{{- fail "env.ELITEA_CONFIGURATIONS_MUTATION_ENABLED=\"true\" needs env.ELITEA_CONFIGURATIONS_ENABLED=\"true\". cmd/elitea-main/configurations_config.go rejects the mutation flag on its own." -}}
{{- end -}}
{{/*
  cmd/elitea-main/runtime_composition_validation.go: "current Configurations
  mutation requires the production runtime". The write routes dispatch a
  validation command, so they need the runtime plane to dispatch it on.
*/}}
{{- if not $runtime.enabled -}}
{{- fail "env.ELITEA_CONFIGURATIONS_MUTATION_ENABLED=\"true\" needs runtime.enabled=true. cmd/elitea-main refuses the pair with \"current Configurations mutation requires the production runtime\", because the write routes dispatch a configuration-validation command." -}}
{{- end -}}
{{- end -}}

{{/*
  Before the ELITEA_RUNTIME_* ownership check below, so a retired name is
  refused with its migration message rather than the generic one.
*/}}
{{- include "elitea-main.validateRetiredCallbacks" . -}}
{{/*
  The runtime block is rendered by elitea-main.runtimeEnv, and the env map is
  rendered beside it into the same ConfigMap. A name in both produces a
  duplicate key, which Kubernetes rejects on apply — long after `helm template`
  looked clean. Own the whole prefix here instead.
*/}}
{{- range $name, $value := $env -}}
{{- if hasPrefix "ELITEA_RUNTIME_" $name -}}
{{- fail (printf "env.%s must not be set. The chart owns every ELITEA_RUNTIME_* name through the runtime: block, and a name in both maps makes a duplicate ConfigMap key. Move the setting to runtime: in values.yaml." $name) -}}
{{- end -}}
{{- end -}}

{{- include "elitea-main.validateLLMGateway" . -}}
{{- include "elitea-main.validateDeepWiki" . -}}
{{- include "elitea-main.validateInventory" . -}}
{{- include "elitea-main.validateVectorClient" . -}}
{{- include "elitea-main.validateSelfLLMOrigins" . -}}
{{- include "elitea-main.validateRuntime" . -}}
{{- include "elitea-main.validateModelService" . -}}
{{- include "elitea-main.validatePlatformServices" . -}}
{{- include "elitea-main.validateProviderCredentialService" . -}}
{{- include "elitea-main.validateConnectionBudget" . -}}
{{- include "elitea-main.validateAuthMaterial" . -}}
{{- end }}

{{/*
elitea-main.authConfigMapName — the ConfigMap that carries the authentication
configuration document.

Two shapes, and exactly one of them (issue #444):

  * fileConfig.authConfig.document — the document is a chart value, so this
    chart renders the ConfigMap and KNOWS the three material paths. It checks
    them while it renders.
  * fileConfig.authConfig.configMapName — the document stays outside the
    chart. The chart cannot read it, so cmd/elitea-auth-material is the only
    gate.
*/}}
{{- define "elitea-main.authConfigMapName" -}}
{{- $auth := .Values.main.fileConfig.authConfig -}}
{{- if $auth.document -}}
{{- printf "%s-auth-config" (include "elitea-main.fullname" .) -}}
{{- else -}}
{{- required "fileConfig.authConfig.enabled=true needs fileConfig.authConfig.document or fileConfig.authConfig.configMapName" $auth.configMapName -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.authMaterialSourcePath — where the init container reads the raw
Kubernetes Secret that carries the authentication material (issue #444).

DERIVED from fileConfig.authConfig.material.mountPath rather than configured,
so the two can never disagree. The suffix also guarantees the two paths are
siblings: a directory and that same directory plus a suffix cannot contain each
other, so the raw Secret mount can never shadow, or be shadowed by, the
installed material.

The elitea-main container never mounts this path. Only the init container reads
the Secret; the service reads the copies.
*/}}
{{- define "elitea-main.authMaterialSourcePath" -}}
{{- printf "%s-source" (.Values.main.fileConfig.authConfig.material.mountPath | toString | trimSuffix "/") -}}
{{- end }}

{{/*
elitea-main.authMaterialPaths — the three file paths, one per line.

internal/authcomposition/material.go opens exactly these three, and
Config.MaterialFiles is the Go list of the same three. Keep the two in step: a
fourth file added there must appear here, or the chart mounts a directory that
misses it.

An absent key produces an empty line. validateAuthMaterial below refuses that,
so every other caller of this helper receives three usable paths.
*/}}
{{- define "elitea-main.authMaterialPaths" -}}
{{- $document := .Values.main.fileConfig.authConfig.document | default dict -}}
{{- $credentials := get $document "credentials" | default dict -}}
{{- $form := get (get $document "provider" | default dict) "form" | default dict -}}
{{- $paths := list
  (get $credentials "attempt_key_file" | toString)
  (get $credentials "pat_signing_key_file" | toString)
  (get $form "users_json_file" | toString) -}}
{{- join "\n" $paths -}}
{{- end }}

{{/*
elitea-main.validateAuthMaterial — the authentication material (issue #444).

internal/authcomposition/material.go reads three files through
internal/security/securefile. Their paths come from the operator's
authentication-configuration document, NOT from a chart value. So the chart
rendered no volume and no mount for them, and a Kubernetes install of the
runtime plane could not start from the chart alone.

The answer has two halves, and this helper is the first one:

  1. RENDER TIME, here. With the document as a chart value the chart reads the
     three paths, and it refuses a path that the mounted directory cannot serve.
     The operator reads the reason on the terminal.
  2. POD START, in cmd/elitea-auth-material. It reads the SAME document the
     service reads, it derives the same three paths, and it refuses a
     disagreement with the mounted directory. That half is the only one
     available while the document stays in an external ConfigMap.

This helper does NOT validate the whole document.
internal/authcomposition/config.go owns that schema, and a second copy of it
here would drift from it.
*/}}
{{- define "elitea-main.validateAuthMaterial" -}}
{{- $auth := .Values.main.fileConfig.authConfig | default dict -}}
{{- $material := $auth.material | default dict -}}
{{- $runtime := .Values.main.runtime | default dict -}}

{{- if not $auth.enabled -}}
{{/*
  Authentication OFF. cmd/elitea-main composes no FormGraph, so it opens none
  of the three files, and a setting here is silently dead rather than active.
  That is the failure class this chart exists to end, so say it now.
*/}}
{{- if $auth.document -}}
{{- fail "fileConfig.authConfig.document is set but fileConfig.authConfig.enabled is false, so cmd/elitea-main reads no authentication configuration and the document does nothing. Set fileConfig.authConfig.enabled=true, or clear fileConfig.authConfig.document." -}}
{{- end -}}
{{- if $material.secretName -}}
{{- fail "fileConfig.authConfig.material.secretName is set but fileConfig.authConfig.enabled is false. Set fileConfig.authConfig.enabled=true, or clear fileConfig.authConfig.material.secretName." -}}
{{- end -}}
{{- if $material.volume -}}
{{- fail "fileConfig.authConfig.material.volume is set but fileConfig.authConfig.enabled is false. Set fileConfig.authConfig.enabled=true, or clear fileConfig.authConfig.material.volume." -}}
{{- end -}}
{{- else -}}

{{/* One document, from one place. */}}
{{- if and $auth.document $auth.configMapName -}}
{{- fail "set fileConfig.authConfig.document OR fileConfig.authConfig.configMapName, not both. The first makes this chart render the ConfigMap and check the three material paths while it renders. The second points at a ConfigMap you provision, and this chart cannot read its contents." -}}
{{- end -}}
{{- if not (or $auth.document $auth.configMapName) -}}
{{- fail "fileConfig.authConfig.enabled=true needs fileConfig.authConfig.document, the authentication configuration itself. Read internal/authcomposition/config.go for the schema, and deploy/runtime/auth.form.yml for an example. Use fileConfig.authConfig.configMapName instead to keep the document in a ConfigMap that you provision." -}}
{{- end -}}

{{/*
  The retired schema. elitea.auth.form.v1 carried a `redis:` block for the
  auth Redis that held the Form sign-in state. That state is in PostgreSQL
  now (elitea-main shared migration 0153), and cmd/elitea-main refuses a v1
  document at boot. Refuse it here, while the operator is at the terminal. A
  v1 document in an external ConfigMap is still caught at pod start by
  cmd/elitea-auth-material, which uses the same loader.
*/}}
{{- if $auth.document -}}
{{- if hasKey $auth.document "redis" -}}
{{- fail "fileConfig.authConfig.document has a redis block, and the auth Redis is gone: the Form sign-in state is in PostgreSQL (elitea-main shared migration 0153). Delete document.redis, move document.redis.attempt_key_file to document.credentials.attempt_key_file, and set document.schema_version to elitea.auth.form.v2. Remove the redis-auth-password and Redis CA keys from the material Secret; they are not read." -}}
{{- end -}}
{{- if ne (get $auth.document "schema_version" | toString) "elitea.auth.form.v2" -}}
{{- fail (printf "fileConfig.authConfig.document.schema_version is %q, and cmd/elitea-main accepts only elitea.auth.form.v2. A v1 document must drop its redis block and move redis.attempt_key_file to credentials.attempt_key_file." (get $auth.document "schema_version" | toString)) -}}
{{- end -}}
{{- end -}}

{{/* The directory that carries the three files. */}}
{{- $mountPath := $material.mountPath | toString | trimSuffix "/" -}}
{{- if not $mountPath -}}
{{- fail "fileConfig.authConfig.enabled=true needs fileConfig.authConfig.material.mountPath. internal/authcomposition/material.go reads three files from that directory: the browser-attempt key, the PAT signing key and the Form users JSON." -}}
{{- end -}}
{{- if not (hasPrefix "/" $mountPath) -}}
{{- fail (printf "fileConfig.authConfig.material.mountPath must be absolute. internal/security/securefile refuses a relative path. Got %q." ($material.mountPath | toString)) -}}
{{- end -}}
{{/*
  Two directories, never one. Each material install container removes anything
  in its own directory that its own Secret does not carry. One shared directory
  would make the two delete each other's files on every pod start.
*/}}
{{- if $runtime.enabled -}}
{{- $runtimeMount := (($runtime.material | default dict).mountPath | toString | trimSuffix "/") -}}
{{- if eq $mountPath $runtimeMount -}}
{{- fail (printf "fileConfig.authConfig.material.mountPath and runtime.material.mountPath are both %q, and they must differ. Each material install container removes anything in its directory that its own Secret does not carry, so one shared directory makes the two delete each other's files. Give the authentication material its own directory." $mountPath) -}}
{{- end -}}
{{- end -}}
{{- if eq $mountPath ($auth.mountPath | toString | trimSuffix "/") -}}
{{- fail (printf "fileConfig.authConfig.material.mountPath and fileConfig.authConfig.mountPath are both %q. The first is a directory of secret material. The second is the configuration file itself." $mountPath) -}}
{{- end -}}

{{/*
  Two sources, and exactly one of them. Same shape as runtime.material, and
  the same reason: issue #404 found that securefile refuses a Secret volume
  itself, so the supported source needs an init container that copies it.
*/}}
{{- if and $material.secretName $material.volume -}}
{{- fail "set fileConfig.authConfig.material.secretName OR fileConfig.authConfig.material.volume, not both. The first makes the chart copy a Kubernetes Secret into an emptyDir; the second mounts a volume that you supply. Two sources for one mount path cannot both apply." -}}
{{- end -}}
{{- if not (or $material.secretName $material.volume) -}}
{{- fail "fileConfig.authConfig.enabled=true needs fileConfig.authConfig.material.secretName, a Kubernetes Secret that carries the three authentication files. Its keys are the last component of each of the three paths in the authentication configuration. Use fileConfig.authConfig.material.volume instead only when another mechanism already writes those files as real, owner-owned files." -}}
{{- end -}}
{{- if $material.secretName -}}
{{/*
  The init container has to READ the Secret, and the kubelet owns each key as
  root. So the mode must carry the read bit for other users, or the read bit
  for the group together with a pod fsGroup that puts this pod in that group.
  Neither one, and the init container stops on a permission error.
*/}}
{{- $mode := $material.secretDefaultMode | int -}}
{{- $otherRead := div (mod $mode 8) 4 -}}
{{- $groupRead := div (mod (div $mode 8) 8) 4 -}}
{{- $fsGroup := get (.Values.main.podSecurityContext | default dict) "fsGroup" -}}
{{- if and (eq $otherRead 0) (or (eq $groupRead 0) (not $fsGroup)) -}}
{{- fail (printf "fileConfig.authConfig.material.secretDefaultMode %v does not let this pod read the Secret. The kubelet owns each key as root, so the mode needs the read bit for other users (0444), or the read bit for the group (0440) together with podSecurityContext.fsGroup. The init container would stop on a permission error." $material.secretDefaultMode) -}}
{{- end -}}
{{- if not $material.sizeLimit -}}
{{- fail "fileConfig.authConfig.material.secretName needs fileConfig.authConfig.material.sizeLimit, the bound on the memory-backed emptyDir that holds the installed material." -}}
{{- end -}}
{{- end -}}

{{/*
  The three paths. They are reachable only with the document in this values
  file. An external ConfigMap keeps them out of reach, and
  cmd/elitea-auth-material checks them at pod start instead.
*/}}
{{- if $auth.document -}}
{{- $names := list -}}
{{- range $path := splitList "\n" (include "elitea-main.authMaterialPaths" .) -}}
{{- if not $path -}}
{{- fail "fileConfig.authConfig.document must name all three material files: credentials.attempt_key_file, credentials.pat_signing_key_file and provider.form.users_json_file. internal/authcomposition/config.go refuses a document without them, and cmd/elitea-main then exits at boot." -}}
{{- end -}}
{{- if ne (dir $path | trimSuffix "/") $mountPath -}}
{{- fail (printf "the authentication configuration reads %s, which is outside fileConfig.authConfig.material.mountPath %s. One volume mount serves one directory, so the chart would render cleanly and the pod would then fail to open that file. Move the path into %s, or set the mount path to %s." $path $mountPath $mountPath (dir $path | trimSuffix "/")) -}}
{{- end -}}
{{- $name := base $path -}}
{{/*
  Every file has to arrive as a Secret KEY, and a Kubernetes Secret key is a
  bounded name. A name that no Secret can carry renders cleanly and then leaves
  the pod without that file.
*/}}
{{- if or (not (regexMatch "^[-._a-zA-Z0-9]+$" $name)) (hasPrefix ".." $name) -}}
{{- fail (printf "the authentication configuration reads %s, and %q cannot be a Kubernetes Secret key. A key holds only letters, digits, '-', '_' and '.', and it cannot start with two dots." $path $name) -}}
{{- end -}}
{{- if has $name $names -}}
{{- fail (printf "the authentication configuration names %q twice. internal/authcomposition/config.go refuses two material references that resolve to one file, and one Secret key cannot serve two purposes." $name) -}}
{{- end -}}
{{- $names = append $names $name -}}
{{- end -}}
{{- end -}}

{{- end -}}
{{- end }}

{{/*
elitea-main.validateLLMGateway — issue #463.

The /llm proxy is all-or-nothing, and the failure it produces when half
configured is a CrashLoopBackOff rather than a disabled feature.

internal/llmproxy/gateway_client.go (#1359: gRPC over mutual TLS to the
gateway's GatewayService) always loads the client certificate; the only
seam for other material is a struct field with no environment binding, so it
is test-only. With LLM_GATEWAY_URL set and any of the three material paths
empty, NewGatewayClient fails, and cmd/elitea-main returns
"compose llm gateway client" as a fatal boot error.

LLM_GATEWAY_URL names the gateway gRPC listener: https://<host>:<port>, no
path. The gateway HTTP port (llmGateway.service.port) serves health and
metrics only, so a URL on that port is refused here too.

So this refuses the half-configured values file at `helm template` time.

The reverse direction is NOT an error. A deployment may legitimately run without
the /llm path. That state is no longer silent: with no URL the router answers
503 llm_gateway_not_configured, which names this variable.
*/}}
{{- define "elitea-main.validateLLMGateway" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $clientMaterial := .Values.main.fileConfig.llmGatewayClientMaterial | default dict -}}
{{- $mountPath := $clientMaterial.mountPath | default "" | toString -}}
{{- $url := get $env "LLM_GATEWAY_URL" | toString -}}
{{- $material := dict
  "LLM_GATEWAY_CLIENT_CERT" (get $env "LLM_GATEWAY_CLIENT_CERT" | toString)
  "LLM_GATEWAY_CLIENT_KEY" (get $env "LLM_GATEWAY_CLIENT_KEY" | toString)
  "LLM_GATEWAY_CA_FILE" (get $env "LLM_GATEWAY_CA_FILE" | toString) -}}
{{- if $url -}}
{{- $parsed := urlParse $url -}}
{{- if or (ne $parsed.scheme "https") (not $parsed.host) (and $parsed.path (ne $parsed.path "/")) -}}
{{- fail (printf "env.LLM_GATEWAY_URL must be https://<host>:<port> of the gateway gRPC listener, with no path. internal/llmproxy/gateway_client.go refuses anything else: got %q (missing scheme or host, or not https)." $url) -}}
{{- end -}}
{{- $infraPort := printf ":%v" (.Values.llmGateway.service.port | default 8083) -}}
{{- if hasSuffix $infraPort $parsed.host -}}
{{- fail (printf "env.LLM_GATEWAY_URL is %q, the gateway HTTP port (llmGateway.service.port). That listener serves health and metrics only; /llm is the gRPC listener (llmGateway.service.grpcPort, default 8443) behind llmGateway.service.grpcName." $url) -}}
{{- end -}}
{{- range $name, $value := $material -}}
{{- if not $value -}}
{{- fail (printf "env.LLM_GATEWAY_URL is set, so env.%s must be set too. internal/llmproxy/gateway_client.go always loads mutual TLS material and reads this value as a FILE PATH; an empty path makes cmd/elitea-main exit at boot with \"compose llm gateway client\". Set all three of LLM_GATEWAY_CLIENT_CERT, LLM_GATEWAY_CLIENT_KEY and LLM_GATEWAY_CA_FILE, and mount the material at those paths." $name) -}}
{{- end -}}
{{- if not (hasPrefix "/" $value) -}}
{{- fail (printf "env.%s must be an absolute file path, not certificate text. Got %q. internal/llmproxy/gateway_client.go passes it to tls.LoadX509KeyPair / os.ReadFile." $name $value) -}}
{{- end -}}
{{- if and $clientMaterial.enabled (not (hasPrefix $mountPath $value)) -}}
{{- fail (printf "env.%s is %q, which fileConfig.llmGatewayClientMaterial does not serve: its mountPath is %q. A path outside the mounted directory is a file that does not exist in the container, and the pod exits at boot with \"compose llm gateway client\"." $name $value $mountPath) -}}
{{- end -}}
{{- end -}}
{{- if not $clientMaterial.enabled -}}
{{- fail "env.LLM_GATEWAY_URL is set, so fileConfig.llmGatewayClientMaterial.enabled must be true. Issue #463 moved the three material variables from secretKeyRef entries to file paths but mounted nothing at them, so the paths named files that no volume served and the pod exited at boot. Set fileConfig.llmGatewayClientMaterial.secretName (a cert-manager Certificate issued INTO THIS namespace gives tls.crt / tls.key / ca.crt), or fileConfig.llmGatewayClientMaterial.volume for material that already exists as files." -}}
{{- end -}}
{{- if and $clientMaterial.secretName $clientMaterial.volume -}}
{{- fail "fileConfig.llmGatewayClientMaterial.secretName and .volume are mutually exclusive: one Deployment volume cannot have two sources. Use secretName for a Kubernetes Secret, or volume for a CSI secret driver." -}}
{{- end -}}
{{- else -}}
{{- range $name, $value := $material -}}
{{- if $value -}}
{{- fail (printf "env.%s is set but env.LLM_GATEWAY_URL is empty, so no gateway client is composed and the material is never read. Set env.LLM_GATEWAY_URL, or clear env.%s." $name $name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.validateDeepWiki — the same all-or-nothing shape as the /llm hop
above, for the same reason (ADR-0022 P2/P3).

internal/api/v2/deepwiki/config.go's Validate() refuses an enabled facade that
is missing the base URL or any of the three certificate paths, and
cmd/elitea-main turns that into a fatal boot error. So a
half-configured values file is a CrashLoopBackOff, not a disabled feature, and
this refuses it while the operator is still looking at their terminal.

The reverse direction is checked too, and it is the one that would otherwise be
silent: material configured with the flag off is a mounted Secret nothing
reads, which looks configured and does nothing.
*/}}
{{- define "elitea-main.validateDeepWiki" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $clientMaterial := .Values.main.fileConfig.deepwikiClientMaterial | default dict -}}
{{- $mountPath := $clientMaterial.mountPath | default "" | toString -}}
{{- $enabled := get $env "ELITEA_DEEPWIKI_ENABLED" | toString -}}
{{- $on := has (lower $enabled) (list "1" "true" "yes" "on") -}}
{{- $material := dict
  "ELITEA_DEEPWIKI_CLIENT_CERT_FILE" (get $env "ELITEA_DEEPWIKI_CLIENT_CERT_FILE" | toString)
  "ELITEA_DEEPWIKI_CLIENT_KEY_FILE" (get $env "ELITEA_DEEPWIKI_CLIENT_KEY_FILE" | toString)
  "ELITEA_DEEPWIKI_CA_FILE" (get $env "ELITEA_DEEPWIKI_CA_FILE" | toString) -}}
{{- if get $env "ELITEA_DEEPWIKI_BASE_URL" -}}
{{- fail "env.ELITEA_DEEPWIKI_BASE_URL was retired with the provider's HTTPS SPI (#1359): elitea-main reaches it over gRPC at env.ELITEA_DEEPWIKI_PLATFORM_GRPC_TARGET (host:port, derived by the chart when deepwiki.enabled). Remove BASE_URL; cmd/elitea-main refuses it at boot too (docs/UPGRADING.md)." -}}
{{- end -}}
{{- if and $enabled (not $on) (not (has (lower $enabled) (list "0" "false" "no" "off"))) -}}
{{- fail (printf "env.ELITEA_DEEPWIKI_ENABLED is %q, which is neither true nor false. internal/api/v2/deepwiki/config.go refuses an unrecognised spelling rather than reading it as off, so a typo here is a boot failure and never a quietly disabled feature." $enabled) -}}
{{- end -}}
{{- if $on -}}
{{- if not (or (get $env "ELITEA_DEEPWIKI_PLATFORM_GRPC_TARGET") (include "elitea-deepwiki.platformGrpcTarget" .)) -}}
{{- fail "env.ELITEA_DEEPWIKI_ENABLED is on, but there is no provider to dial: deepwiki.enabled is false here, so the chart derives no env.ELITEA_DEEPWIKI_PLATFORM_GRPC_TARGET. Turn deepwiki.enabled on, or set the target to the host:port of a provider deployed elsewhere (#1359)." -}}
{{- end -}}
{{- if not (get $env "ELITEA_DEEPWIKI_GIT_ALLOWLIST") -}}
{{- fail "env.ELITEA_DEEPWIKI_ENABLED is on, so env.ELITEA_DEEPWIKI_GIT_ALLOWLIST must name the git hosts this deployment may clone from. It is fail-closed: empty refuses every repository, at the point a user asks for a wiki. It must hold the SAME value as deepwiki.env.ELITEA_DEEPWIKI_GIT_ALLOWLIST — this side checks it before opening the vault, that side before building a clone URL, and two that disagree mean an invocation that starts and then fails." -}}
{{- end -}}
{{- range $name, $value := $material -}}
{{- if not $value -}}
{{- fail (printf "env.ELITEA_DEEPWIKI_ENABLED is on, so env.%s must be set too. The provider terminates mTLS with CERT_REQUIRED, so all three of the client certificate, its key and the CA bundle are mandatory; Config.Validate() names the missing one and cmd/elitea-main exits at boot." $name) -}}
{{- end -}}
{{- if not (hasPrefix "/" $value) -}}
{{- fail (printf "env.%s must be an absolute file path, not certificate text. Got %q — it is passed to tls.LoadX509KeyPair / os.ReadFile." $name $value) -}}
{{- end -}}
{{- if and $clientMaterial.enabled (not (hasPrefix $mountPath $value)) -}}
{{- fail (printf "env.%s is %q, which fileConfig.deepwikiClientMaterial does not serve: its mountPath is %q. A path outside the mounted directory is a file that does not exist in the container." $name $value $mountPath) -}}
{{- end -}}
{{- end -}}
{{- if not $clientMaterial.enabled -}}
{{- fail "env.ELITEA_DEEPWIKI_ENABLED is on, so fileConfig.deepwikiClientMaterial.enabled must be true — otherwise the three paths above name files no volume serves. Set fileConfig.deepwikiClientMaterial.secretName to the Secret the deepwiki chart's facade-client Certificate issues (deepwiki.mtls.clientSecretName, default elitea-main-deepwiki-client-tls), which must exist in THIS namespace." -}}
{{- end -}}
{{- if and $clientMaterial.secretName $clientMaterial.volume -}}
{{- fail "fileConfig.deepwikiClientMaterial.secretName and .volume are mutually exclusive: one Deployment volume cannot have two sources." -}}
{{- end -}}
{{- else -}}
{{- if $clientMaterial.enabled -}}
{{- fail "fileConfig.deepwikiClientMaterial.enabled is true but env.ELITEA_DEEPWIKI_ENABLED is off, so the material is mounted and never read. That is the state that looks configured and does nothing. Turn the facade on, or disable the material." -}}
{{- end -}}
{{- if get $env "ELITEA_DEEPWIKI_PLATFORM_GRPC_TARGET" -}}
{{- fail "env.ELITEA_DEEPWIKI_PLATFORM_GRPC_TARGET is set but env.ELITEA_DEEPWIKI_ENABLED is off. The platform gRPC client presents the facade's client certificate, so it cannot exist without the facade; cmd/elitea-main refuses the same at boot. Turn the facade on, or clear the target." -}}
{{- end -}}
{{- range $name, $value := $material -}}
{{- if $value -}}
{{- fail (printf "env.%s is set but env.ELITEA_DEEPWIKI_ENABLED is off, so no facade is composed and the material is never read. Turn it on, or clear env.%s." $name $name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.validateVectorClient — elitea-main's client of elitea-vector
(ADR-0031 decision 4), all-or-nothing like the hops above.

cmd/elitea-main/vector_client_config.go refuses a target without its three
material paths, and material beside no target. Two sources can supply them:
this chart's own elitea-vector (vector.enabled + vector.mainClient.enabled
derives all four into the ConfigMap and mounts the issued certificate), or an
explicit env block with fileConfig.vectorClientMaterial for an elitea-vector
deployed elsewhere. Mixing the two would mount one certificate and name
another's paths, so it is refused.
*/}}
{{- define "elitea-main.validateVectorClient" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $material := dict "ELITEA_VECTOR_GRPC_CLIENT_CERT_FILE" (get $env "ELITEA_VECTOR_GRPC_CLIENT_CERT_FILE" | toString)
                      "ELITEA_VECTOR_GRPC_CLIENT_KEY_FILE" (get $env "ELITEA_VECTOR_GRPC_CLIENT_KEY_FILE" | toString)
                      "ELITEA_VECTOR_GRPC_CA_FILE" (get $env "ELITEA_VECTOR_GRPC_CA_FILE" | toString) -}}
{{- $clientMaterial := .Values.main.fileConfig.vectorClientMaterial -}}
{{- $mountPath := $clientMaterial.mountPath | toString -}}
{{- $target := get $env "ELITEA_VECTOR_GRPC_TARGET" | toString -}}
{{- $chartClient := include "elitea-vector.mainClientEnabled" . -}}
{{- /* ELITEA_VECTOR_CLEANUP_ABANDON is for a deployment WITHOUT a vector client; beside one it would be read as permission to skip deletions a working client can make. The accepted "true" forms are strconv.ParseBool's. */ -}}
{{- $abandon := get $env "ELITEA_VECTOR_CLEANUP_ABANDON" | toString | lower -}}
{{- if and (has $abandon (list "1" "t" "true")) (or $target $chartClient) -}}
{{- fail "env.ELITEA_VECTOR_CLEANUP_ABANDON=true while elitea-main has an elitea-vector client (vector.mainClient.enabled with vector.enabled, or env.ELITEA_VECTOR_GRPC_TARGET): a vector store that is dialled is not abandoned, and cmd/elitea-main refuses the same at boot. Clear the switch, or remove the client to abandon the store." -}}
{{- end -}}
{{- if and $chartClient $clientMaterial.enabled -}}
{{- fail "fileConfig.vectorClientMaterial.enabled is true while vector.enabled and vector.mainClient.enabled already issue and mount elitea-main's elitea-vector client certificate. One Deployment volume cannot have two sources: disable fileConfig.vectorClientMaterial, or set vector.mainClient.enabled=false and name the external elitea-vector in env.ELITEA_VECTOR_GRPC_TARGET." -}}
{{- end -}}
{{- if $target -}}
{{- if contains "://" $target -}}
{{- fail (printf "env.ELITEA_VECTOR_GRPC_TARGET must be host:port, not a URL, got %q: the transport is always gRPC over mutual TLS." $target) -}}
{{- end -}}
{{- range $name, $value := $material -}}
{{- if not $value -}}
{{- fail (printf "env.ELITEA_VECTOR_GRPC_TARGET is set, so env.%s must be set too. elitea-vector requires a client certificate issued by the runtime CA and admits elitea-main by its identity; without the material every deletion is refused, and cmd/elitea-main exits at boot." $name) -}}
{{- end -}}
{{- if not (hasPrefix "/" $value) -}}
{{- fail (printf "env.%s must be an absolute file path, not certificate text. Got %q — it is passed to tls.LoadX509KeyPair / os.ReadFile." $name $value) -}}
{{- end -}}
{{- /* The ONE directory that is mounted: the chart's own client material or the operator's. The prefix carries the trailing slash, so /run/elitea-vector-client-other/tls.crt is outside /run/elitea-vector-client. */ -}}
{{- if and $clientMaterial.enabled (not (hasPrefix (printf "%s/" (trimSuffix "/" $mountPath)) $value)) -}}
{{- fail (printf "env.%s is %q, which fileConfig.vectorClientMaterial does not serve: its mountPath is %q. A path outside the mounted directory is a file that does not exist in the container." $name $value $mountPath) -}}
{{- end -}}
{{- if and $chartClient (not (hasPrefix (printf "%s/" (trimSuffix "/" ($.Values.vector.mainClient.mountPath | toString))) $value)) -}}
{{- fail (printf "env.%s is %q, but vector.mainClient mounts elitea-main's elitea-vector client material at %q and nothing else is mounted for it. Leave the three ELITEA_VECTOR_GRPC_*_FILE entries empty (the chart derives them), or point them inside that directory." $name $value $.Values.vector.mainClient.mountPath) -}}
{{- end -}}
{{- end -}}
{{- if not (or $clientMaterial.enabled $chartClient) -}}
{{- fail "env.ELITEA_VECTOR_GRPC_TARGET is set, so the three paths need a volume: enable fileConfig.vectorClientMaterial (a Secret holding a client certificate with one DNS SAN, issued by the runtime CA that elitea-vector trusts), or use this chart's elitea-vector with vector.mainClient.enabled and leave the env entries empty." -}}
{{- end -}}
{{- if and $clientMaterial.secretName $clientMaterial.volume -}}
{{- fail "fileConfig.vectorClientMaterial.secretName and .volume are mutually exclusive: one Deployment volume cannot have two sources." -}}
{{- end -}}
{{- else -}}
{{- if $clientMaterial.enabled -}}
{{- fail "fileConfig.vectorClientMaterial.enabled is true but env.ELITEA_VECTOR_GRPC_TARGET is empty, so the material is mounted and never read. That is the state that looks configured and does nothing. Set the target, or disable the material." -}}
{{- end -}}
{{- range $name, $value := $material -}}
{{- if $value -}}
{{- fail (printf "env.%s is set but env.ELITEA_VECTOR_GRPC_TARGET is empty, so no client is composed and the material is never read; cmd/elitea-main refuses the same at boot. Set the target, or clear env.%s." $name $name) -}}
{{- end -}}
{{- end -}}
{{- if get $env "ELITEA_VECTOR_GRPC_SERVER_NAME" -}}
{{- fail "env.ELITEA_VECTOR_GRPC_SERVER_NAME is set but env.ELITEA_VECTOR_GRPC_TARGET is empty (and this chart's elitea-vector derives its own name). Set the target, or clear the server name." -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.validateInventory — the same all-or-nothing shape as the DeepWiki
facade above (ADR-0023 H4c).

internal/providerhost/facade's ConfigFromEnv refuses an enabled facade that is
missing the base URL, any of the three certificate paths or the identity
secret, and cmd/elitea-main turns that into a fatal boot error. So a
half-configured values file is a CrashLoopBackOff, not a disabled feature.

TWO THINGS ARE DELIBERATELY NOT REQUIRED HERE, and both are differences from
DeepWiki rather than omissions:

  * a source-expansion origin. There is none any more (#1359 U5): the
    provider reads and writes artifacts over ArtifactObjectService on
    elitea-main's platform listener, so expansion depends only on the
    Configurations plane. ELITEA_INVENTORY_CALLBACK_BASE_URL is retired and
    refused (elitea-main.validateRetiredCallbacks).
  * ELITEA_INVENTORY_GIT_ALLOWLIST. It is fail-closed on the facade side alone;
    the provider has no allowlist to keep in step with, because Inventory has
    no request-supplied clone URL. An unset one refuses every source, at the
    point a user asks for an ingestion — a warning below rather than a refusal,
    so a graph-read-only deployment is still expressible.

The reverse direction is checked, and it is the one that would otherwise be
silent: material configured with the flag off is a mounted Secret nothing
reads, which looks configured and does nothing.
*/}}
{{- define "elitea-main.validateInventory" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $clientMaterial := .Values.main.fileConfig.inventoryClientMaterial | default dict -}}
{{- $mountPath := $clientMaterial.mountPath | default "" | toString -}}
{{- $enabled := get $env "ELITEA_INVENTORY_ENABLED" | toString -}}
{{- $on := has (lower $enabled) (list "1" "true" "yes" "on") -}}
{{- $material := dict
  "ELITEA_INVENTORY_CLIENT_CERT_FILE" (get $env "ELITEA_INVENTORY_CLIENT_CERT_FILE" | toString)
  "ELITEA_INVENTORY_CLIENT_KEY_FILE" (get $env "ELITEA_INVENTORY_CLIENT_KEY_FILE" | toString)
  "ELITEA_INVENTORY_CA_FILE" (get $env "ELITEA_INVENTORY_CA_FILE" | toString) -}}
{{- if get $env "ELITEA_INVENTORY_BASE_URL" -}}
{{- fail "env.ELITEA_INVENTORY_BASE_URL was retired with the provider's HTTPS SPI (#1359): elitea-main reaches it over gRPC at env.ELITEA_INVENTORY_PLATFORM_GRPC_TARGET (host:port, derived by the chart when inventory.enabled). Remove BASE_URL; cmd/elitea-main refuses it at boot too (docs/UPGRADING.md)." -}}
{{- end -}}
{{- if and $enabled (not $on) (not (has (lower $enabled) (list "0" "false" "no" "off"))) -}}
{{- fail (printf "env.ELITEA_INVENTORY_ENABLED is %q, which is neither true nor false. facade.ConfigFromEnv refuses an unrecognised spelling rather than reading it as off, so a typo here is a boot failure and never a quietly disabled feature." $enabled) -}}
{{- end -}}
{{- if $on -}}
{{- if not (or (get $env "ELITEA_INVENTORY_PLATFORM_GRPC_TARGET") (include "elitea-inventory.platformGrpcTarget" .)) -}}
{{- fail "env.ELITEA_INVENTORY_ENABLED is on, but there is no provider to dial: inventory.enabled is false here, so the chart derives no env.ELITEA_INVENTORY_PLATFORM_GRPC_TARGET. Turn inventory.enabled on, or set the target to the host:port of a provider deployed elsewhere (#1359)." -}}
{{- end -}}
{{- if not (get $env "ELITEA_INVENTORY_IDENTITY_SECRET") -}}
{{- if not (hasKey (.Values.main.secrets | default dict) "ELITEA_INVENTORY_IDENTITY_SECRET") -}}
{{- fail "env.ELITEA_INVENTORY_ENABLED is on, so ELITEA_INVENTORY_IDENTITY_SECRET must be supplied — as a secrets: entry (the default) or in env. It signs the identity headers the provider verifies; without it ConfigFromEnv refuses at boot. It must hold the SAME value as inventory.secrets.ELITEA_INVENTORY_IDENTITY_SECRET." -}}
{{- end -}}
{{- end -}}
{{- range $name, $value := $material -}}
{{- if not $value -}}
{{- fail (printf "env.ELITEA_INVENTORY_ENABLED is on, so env.%s must be set too. The provider terminates mTLS with CERT_REQUIRED, so all three of the client certificate, its key and the CA bundle are mandatory; ConfigFromEnv names every missing one at once and cmd/elitea-main exits at boot." $name) -}}
{{- end -}}
{{- if not (hasPrefix "/" $value) -}}
{{- fail (printf "env.%s must be an absolute file path, not certificate text. Got %q — it is passed to tls.LoadX509KeyPair / os.ReadFile." $name $value) -}}
{{- end -}}
{{- if and $clientMaterial.enabled (not (hasPrefix $mountPath $value)) -}}
{{- fail (printf "env.%s is %q, which fileConfig.inventoryClientMaterial does not serve: its mountPath is %q. A path outside the mounted directory is a file that does not exist in the container." $name $value $mountPath) -}}
{{- end -}}
{{- end -}}
{{- if not $clientMaterial.enabled -}}
{{- fail "env.ELITEA_INVENTORY_ENABLED is on, so fileConfig.inventoryClientMaterial.enabled must be true — otherwise the three paths above name files no volume serves. Set fileConfig.inventoryClientMaterial.secretName to the Secret the inventory chart's facade-client Certificate issues (inventory.mtls.clientSecretName, default elitea-main-inventory-client-tls), which must exist in THIS namespace." -}}
{{- end -}}
{{- if and $clientMaterial.secretName $clientMaterial.volume -}}
{{- fail "fileConfig.inventoryClientMaterial.secretName and .volume are mutually exclusive: one Deployment volume cannot have two sources." -}}
{{- end -}}
{{- else -}}
{{- if get $env "ELITEA_INVENTORY_PLATFORM_GRPC_TARGET" -}}
{{- fail "env.ELITEA_INVENTORY_PLATFORM_GRPC_TARGET is set but env.ELITEA_INVENTORY_ENABLED is off. The platform gRPC client presents the facade's client certificate, so it cannot exist without the facade; cmd/elitea-main refuses the same at boot. Turn the facade on, or clear the target." -}}
{{- end -}}
{{- if $clientMaterial.enabled -}}
{{- fail "fileConfig.inventoryClientMaterial.enabled is true but env.ELITEA_INVENTORY_ENABLED is off, so the material is mounted and never read. That is the state that looks configured and does nothing. Turn the facade on, or disable the material." -}}
{{- end -}}
{{- range $name, $value := $material -}}
{{- if $value -}}
{{- fail (printf "env.%s is set but env.ELITEA_INVENTORY_ENABLED is off, so no facade is composed and the material is never read. Turn it on, or clear env.%s." $name $name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.validateSelfLLMOrigins — issue #467, guard #1 at upsert time.

internal/api/v2/configurations/selfref.go builds the self-origin list from
ELITEA_SELF_LLM_ORIGINS plus DEPLOYMENT_URL with "/llm" appended. When the list
is empty, validateNotSelfReferential returns nil for EVERY credential, so a
credential whose api_base points back at this platform's own /llm origin is
saved. The gateway's request-time check is the backstop, and issue #467 ships
that one empty too.

The chart shipped both names empty, so the guard was inert in every Kubernetes
install. It is NOT given a default value: this chart cannot know the
deployment's public origin, and a guessed origin would guard a name nobody uses
while leaving the real one open, which reads as armed and is not.

DEPLOYMENT_URL alone satisfies this. That is the zero-extra-configuration path
selfref.go already promises for a single-domain deployment.

Checked only when the Configurations plane is on, because that plane owns the
credential write routes this guard runs on. With the plane off there is no
upsert to guard.
*/}}
{{- define "elitea-main.validateSelfLLMOrigins" -}}
{{- $env := .Values.main.env | default dict -}}
{{- if eq (include "elitea-main.configurationsEnabled" .) "true" -}}
{{- if not (or (get $env "ELITEA_SELF_LLM_ORIGINS") (get $env "DEPLOYMENT_URL")) -}}
{{- fail "env.ELITEA_CONFIGURATIONS_ENABLED=\"true\" needs env.DEPLOYMENT_URL or env.ELITEA_SELF_LLM_ORIGINS. With both empty, internal/api/v2/configurations/selfref.go builds an empty self-origin list and the SELF_REFERENTIAL_CREDENTIAL guard (spec §2.6 guard #1) admits every credential, including one whose api_base points back at this platform's own /llm origin. Set env.DEPLOYMENT_URL to this deployment's public base URL (the guard then appends \"/llm\" itself), or list the origins explicitly in env.ELITEA_SELF_LLM_ORIGINS." -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.validateRuntime — the all-or-nothing runtime plane (issue #382).

internal/runtimecomposition/config.go builds the runtime configuration with a
`required()` helper. Every name it asks for must be present and non-empty, or
ConfigFromEnv returns an error and the process exits. It also REJECTS settings
that belong to a dispatch plane which is not explicitly enabled. So a values
file that turns the runtime on and leaves one field blank produces a pod that
cannot boot.

This helper refuses that values file at render time instead.
*/}}
{{/*
elitea-main.validateConnectionBudget — the ceiling nothing enforced, for EVERY
component that opens PostgreSQL connections (S11; it counted elitea-main
alone before).

THE RULE: Σ (replica ceiling × connections per replica) over every component
≤ postgresql.maxConnections − postgresql.reservedConnections.

The replica ceiling is the autoscaler's maxReplicas while one owns the
Deployment, else replicaCount: the question is what this release may consume
WITHOUT anybody doing anything, and `replicaCount` would check a state the
autoscaler is free to leave. Per component:

  elitea-main      ELITEA_DATABASE_MAX_CONNS, plus the six runtime-plane pools
                   when the runtime plane is on (36; validateDependencies
                   forbids them sharing capacity), plus elitea-vector's token
                   introspection pool (2) when vector.enabled, plus the
                   AgentState receipt pool (4) per DISTINCT DSN file the
                   compiled snapshots and Code debug artifacts read (8 when the
                   two files differ). Behind pgbouncer the server side is
                   poolSize + reservePoolSize ONCE, plus the AgentState pools,
                   which never go through the pooler.
  llm-gateway      GATEWAY_DATABASE_MAX_CONNS.
  scheduler        its ELITEA_DATABASE_MAX_CONNS.
  deepwiki host    ELITEA_DEEPWIKI_DATABASE_MAX_CONNS + 1 (the owner claim's
                   own connection), when the host has its invocation store.
  deepwiki engine  2 + 2 + ELITEA_DEEPWIKI_QUERY_POOL_SIZE
                   + 4 × ELITEA_DEEPWIKI_MAX_PARALLEL_WORKERS, when the engine
                   sidecar runs with a database.
  inventory host   ELITEA_INVENTORY_DATABASE_MAX_CONNS + 1 (the owner claim),
                   when it has its database (inventory_graph.invocations).
  inventory engine ELITEA_INVENTORY_POOL_SIZE, when the engine sidecar runs
                   with a database.
  worker           limits.agentstate_max_connections AgentState connections
                   (unset: min(8, delivery_max_concurrency), as the worker
                   applies), when postgresql.agentStateSharesServer (the
                   agent-state database lives on this server; dbInit creates
                   it there). Before the pool had its own size it was
                   delivery_max_concurrency, and 10 autoscaled replicas held
                   320 connections.

A pool size that is unset is not "small": every one of these services falls
back to pgx's max(4, numCPU), which depends on the node the pod lands on. A
budget computed around an unknowable term reports a number it cannot stand
behind, so the guard refuses to compute one and names the setting instead.

Exhaustion does not surface on the component that caused it: the NEXT one to
connect — usually a migration Job or the scheduler — fails with 'sorry, too
many clients already'. So the refusal lists every component's share.

`reservedConnections` covers what this chart does not model: the hook Jobs,
interactive psql, backups, and anything else sharing the server.
*/}}
{{- define "elitea-main.validateConnectionBudget" -}}
{{- $main := .Values.main -}}
{{- $pg := .Values.postgresql | default dict -}}
{{- $maxConn := int (default 100 $pg.maxConnections) -}}
{{- $reserved := int (default 25 $pg.reservedConnections) -}}
{{- $available := sub $maxConn $reserved -}}
{{- $env := $main.env | default dict -}}
{{- $runtimeOn := and $main.runtime $main.runtime.enabled -}}
{{- $pb := .Values.pgbouncer | default dict -}}
{{- $parts := list -}}
{{- $total := 0 -}}

{{- /* ── elitea-main ─────────────────────────────────────────────────────── */ -}}
{{- $primary := get $env "ELITEA_DATABASE_MAX_CONNS" | toString -}}
{{- if not $primary -}}
{{- fail (printf "main.env.ELITEA_DATABASE_MAX_CONNS is unset, so this release's connection use cannot be computed. cmd/elitea-main/database_pool.go returns early when it is unset and pgx then applies max(4, numCPU) — a value that depends on the node the pod lands on.%s Set it explicitly (1..64)." (ternary " With the runtime plane on, each replica ALSO opens 36 isolated runtime-plane connections that may not share capacity, so at autoscaling.maxReplicas the total is the number that exhausts the server." "" (not (not $runtimeOn)))) -}}
{{- end -}}
{{- $mainReplicas := int (include "elitea.scaling.maxReplicas" $main) -}}
{{- $perReplica := int $primary -}}
{{- if $runtimeOn -}}
{{/* The compiled phase-one limits, overridable per pool. Kept in the same
     order as PhaseOneDatabasePoolLimits so a reader can diff the two. */}}
{{- $perReplica = add $perReplica
      (int (default 10 (get $env "ELITEA_RUNTIME_DB_ADMISSION_MAX_CONNS")))
      (int (default 8  (get $env "ELITEA_RUNTIME_DB_CONTROL_MAX_CONNS")))
      (int (default 8  (get $env "ELITEA_RUNTIME_DB_OUTPUT_MAX_CONNS")))
      (int (default 4  (get $env "ELITEA_RUNTIME_DB_REPLAY_MAX_CONNS")))
      (int (default 2  (get $env "ELITEA_RUNTIME_DB_TERMINAL_MAX_CONNS")))
      (int (default 4  (get $env "ELITEA_RUNTIME_DB_CONTENT_MAX_CONNS"))) -}}
{{- if .Values.vector.enabled -}}
{{/* The seventh pool, opened only when ELITEA_VECTOR_INTROSPECTION_CLIENTS is
     rendered (vector.enabled): elitea-vector's token introspection reads the
     claim-token table on its own bounded pool. */}}
{{- $perReplica = add $perReplica (int (default 2 (get $env "ELITEA_RUNTIME_DB_VECTOR_INTROSPECTION_MAX_CONNS"))) -}}
{{- end -}}
{{- end -}}
{{- /*
  The AgentState receipt pool: four connections per DISTINCT DSN file. The
  compiled snapshots and the Code debug artifacts share one pool when they read
  the same file, and open one each when the files differ.
*/ -}}
{{- $dsnFiles := list -}}
{{- $materialDir := ($main.runtime.material | default dict).mountPath | default "" | toString | trimSuffix "/" -}}
{{- if ($main.runtime.rustCompiledSnapshots | default dict).enabled -}}
{{- $dsnFiles = append $dsnFiles (printf "%s/agent-checkpoint-connection" $materialDir) -}}
{{- end -}}
{{- if ($main.runtime.codeDebugArtifacts | default dict).enabled -}}
{{- $dsnFiles = append $dsnFiles (printf "%s/agent-checkpoint-connection" $materialDir) -}}
{{- end -}}
{{- $agentStateDirect := mul 4 (len (uniq $dsnFiles)) -}}
{{- /* The tenant owner pool (issue 2965): 2 direct connections per replica,
       never through the pooler; counted with the direct AgentState pools. */ -}}
{{- if and (include "elitea-main.ownerDatabaseRef" .) (($main.tenantOwnerPool | default dict).enabled | default false) -}}
{{- $agentStateDirect = add $agentStateDirect 2 -}}
{{- end -}}
{{- $perReplica = add $perReplica $agentStateDirect -}}

{{- if $pb.enabled -}}
{{/*
  With the pooler in the path, main's server-side cost is poolSize +
  reservePoolSize ONCE for the whole cluster (max_db_connections caps the
  pooler at exactly that sum), plus the AgentState pools, which are direct.
  The client side keeps every replica's pools under pgbouncer.maxClientConn,
  or the pooler refuses main's own connections.
*/}}
{{- $poolServer := add (int $pb.poolSize) (int $pb.reservePoolSize) -}}
{{- if gt $poolServer $available -}}
{{- fail (printf "pgbouncer.poolSize + pgbouncer.reservePoolSize is %d server-side connections for the whole cluster, but only %d are available (postgresql.maxConnections %d minus reservedConnections %d). The pooler cannot open more than poolSize + reserve (its max_db_connections is their sum), so raising it does not help: lower pgbouncer.poolSize, raise postgresql.maxConnections to match the server you actually run, or reserve fewer connections for the direct consumers." $poolServer $available $maxConn $reserved) -}}
{{- end -}}
{{- $client := mul (sub $perReplica $agentStateDirect) $mainReplicas -}}
{{- if gt $client (int $pb.maxClientConn) -}}
{{- fail (printf "this release's elitea-main pools can open %d client connections (%d per replica x %d replicas), but pgbouncer.maxClientConn allows %d. The pooler refuses the excess and main loses its own database: lower main.env.ELITEA_DATABASE_MAX_CONNS or the ELITEA_RUNTIME_DB_*_MAX_CONNS pools, lower autoscaling.maxReplicas, or raise pgbouncer.maxClientConn." $client (sub $perReplica $agentStateDirect) $mainReplicas (int $pb.maxClientConn)) -}}
{{- end -}}
{{- $mainServer := add $poolServer (mul $agentStateDirect $mainReplicas) -}}
{{- $total = add $total $mainServer -}}
{{- $parts = append $parts (printf "elitea-main %d PostgreSQL server connections (%d PgBouncer%s)" $mainServer $poolServer (ternary (printf " plus %d direct connections (Code receipts, tenant owner pool) across %d Main replicas" (mul $agentStateDirect $mainReplicas) $mainReplicas) "" (gt $agentStateDirect 0))) -}}
{{- else -}}
{{- $mainTotal := mul $perReplica $mainReplicas -}}
{{- $total = add $total $mainTotal -}}
{{- $parts = append $parts (printf "elitea-main %d PostgreSQL connections (%d per elitea-main replica x %d replicas)" $mainTotal $perReplica $mainReplicas) -}}
{{- end -}}

{{- /* ── the other components, each: replica ceiling × per replica ─────── */ -}}
{{- $rows := list -}}
{{- if .Values.llmGateway.enabled -}}
{{- $rows = append $rows (dict "name" "llm-gateway" "field" "llmGateway.env.GATEWAY_DATABASE_MAX_CONNS" "pool" (get (.Values.llmGateway.env | default dict) "GATEWAY_DATABASE_MAX_CONNS") "extra" 0 "replicas" (include "elitea.scaling.maxReplicas" .Values.llmGateway)) -}}
{{- end -}}
{{- if .Values.scheduler.enabled -}}
{{- $rows = append $rows (dict "name" "scheduler" "field" "scheduler.env.ELITEA_DATABASE_MAX_CONNS" "pool" (get (.Values.scheduler.env | default dict) "ELITEA_DATABASE_MAX_CONNS") "extra" 0 "replicas" (.Values.scheduler.replicaCount | default 1)) -}}
{{- end -}}
{{- if .Values.deepwiki.enabled -}}
{{- $dwEnv := .Values.deepwiki.env | default dict -}}
{{- $dwDb := get (fromJson (include "elitea.provider.databaseSecret" (dict "ctx" . "provider" "deepwiki" "urlKey" "ELITEA_DEEPWIKI_DATABASE_URL"))) "ELITEA_DEEPWIKI_DATABASE_URL" -}}
{{- if $dwDb -}}
{{- $dwReplicas := include "elitea.scaling.maxReplicas" .Values.deepwiki -}}
{{- $rows = append $rows (dict "name" "deepwiki host" "field" "deepwiki.env.ELITEA_DEEPWIKI_DATABASE_MAX_CONNS" "pool" (get $dwEnv "ELITEA_DEEPWIKI_DATABASE_MAX_CONNS") "extra" 1 "replicas" $dwReplicas) -}}
{{- if eq (include "elitea-deepwiki.sidecar" .) "native" -}}
{{- $workers := include "elitea.integer" (dict "field" "deepwiki.env.ELITEA_DEEPWIKI_MAX_PARALLEL_WORKERS" "value" (get $dwEnv "ELITEA_DEEPWIKI_MAX_PARALLEL_WORKERS" | default "1" | toString) "min" 1) | int -}}
{{- $rows = append $rows (dict "name" "deepwiki engine" "field" "deepwiki.env.ELITEA_DEEPWIKI_QUERY_POOL_SIZE" "pool" (get $dwEnv "ELITEA_DEEPWIKI_QUERY_POOL_SIZE") "extra" (add 4 (mul 4 $workers)) "replicas" $dwReplicas) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if and .Values.inventory.enabled (fromJson (include "elitea-inventory.databaseSecrets" .)) -}}
{{- $invReplicas := include "elitea.scaling.maxReplicas" .Values.inventory -}}
{{- $rows = append $rows (dict "name" "inventory host" "field" "inventory.env.ELITEA_INVENTORY_DATABASE_MAX_CONNS" "pool" (get (.Values.inventory.env | default dict) "ELITEA_INVENTORY_DATABASE_MAX_CONNS") "extra" 1 "replicas" $invReplicas) -}}
{{- if include "elitea-inventory.sidecar" . -}}
{{- $rows = append $rows (dict "name" "inventory engine" "field" "inventory.env.ELITEA_INVENTORY_POOL_SIZE" "pool" (get (.Values.inventory.env | default dict) "ELITEA_INVENTORY_POOL_SIZE") "extra" 0 "replicas" $invReplicas) -}}
{{- end -}}
{{- end -}}
{{- if and .Values.worker.enabled (dig "agentStateSharesServer" true $pg) -}}
{{- /*
  The worker's AgentState pool is limits.agentstate_max_connections; unset,
  the worker uses min(8, delivery_max_concurrency) (src/config.rs), and so
  does this count.
*/ -}}
{{- $wl := .Values.worker.runtime.limits -}}
{{- $agentPool := $wl.agentstate_max_connections -}}
{{- if or (kindIs "invalid" $agentPool) (eq (toString $agentPool) "") -}}
{{- $agentPool = min 8 (int $wl.delivery_max_concurrency) -}}
{{- else if gt (int $agentPool) (int $wl.delivery_max_concurrency) -}}
{{- fail (printf "worker.runtime.limits.agentstate_max_connections (%d) is above delivery_max_concurrency (%d): the worker refuses it at start. A pool larger than the turns that can use it only holds idle connections." (int $agentPool) (int $wl.delivery_max_concurrency)) -}}
{{- end -}}
{{- $rows = append $rows (dict "name" "worker AgentState" "field" "worker.runtime.limits.agentstate_max_connections" "pool" $agentPool "extra" 0 "replicas" (include "elitea.scaling.maxReplicas" .Values.worker)) -}}
{{- end -}}
{{- range $rows -}}
{{- $raw := .pool | toString | trim -}}
{{- if or (eq $raw "") (eq $raw "<nil>") -}}
{{- fail (printf "%s is unset, so the %s's connection use cannot be computed: the service then applies pgx's max(4, numCPU), which depends on the node the pod lands on. Set it explicitly; postgresql.maxConnections is checked against it." .field .name) -}}
{{- end -}}
{{- $per := add (include "elitea.integer" (dict "field" .field "value" $raw "min" 1) | int) (int .extra) -}}
{{- $n := int .replicas -}}
{{- $sum := mul $per $n -}}
{{- $total = add $total $sum -}}
{{- $parts = append $parts (printf "%s %d (%d x %d)" .name $sum $per $n) -}}
{{- end -}}

{{- if gt $total $available -}}
{{- fail (printf "this release can open %d PostgreSQL connections at its replica ceilings, but only %d are available (postgresql.maxConnections %d minus reservedConnections %d). By component: %s. Exhaustion does not surface on the component that caused it: the next one to connect — usually a migration Job or the scheduler — fails with 'sorry, too many clients already'. Lower a pool (main.env.ELITEA_DATABASE_MAX_CONNS, the ELITEA_RUNTIME_DB_*_MAX_CONNS pools, the per-component *_MAX_CONNS / *_POOL_SIZE) or a replica ceiling (autoscaling.maxReplicas), put elitea-main behind the pgbouncer component, or raise postgresql.maxConnections to match the server you actually run. The Scaling page of the deployment docs has the formula." $total $available $maxConn $reserved (join ", " $parts)) -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.subappCallbackIdentity — the workload identity the DeepWiki and
Inventory engines present on elitea-main's platform listener: the one DNS SAN
of the sub-application callback client certificate
(deploy/scripts/gen-runtime-certs.sh mints it as subapp-callback-client.crt,
the Secret deepwiki.callbackClient / inventory.callbackClient names). The
chart cannot read that certificate, so the name is the minting script's; a
certificate minted with another SAN is admitted through
main.runtime.modelService.extraClients instead.
*/}}
{{- define "elitea-main.subappCallbackIdentity" -}}dns:elitea-subapp-callback{{- end -}}

{{/*
elitea-main.modelServiceOrigin — the origin a DeepWiki/Inventory engine dials
for elitea.llm.v1.ModelService: elitea-main's platform listener, the same
origin the worker is handed (worker.runtime.platformOrigin), so the two
cannot name different listeners.
*/}}
{{- define "elitea-main.modelServiceOrigin" -}}{{- .Values.worker.runtime.platformOrigin | toString -}}{{- end -}}

{{/*
elitea-main.modelServiceClients — ELITEA_MODEL_SERVICE_CLIENTS, the workload
identities admitted to elitea.llm.v1.ModelService (#1359 U2), comma-separated:

  * the agent worker's SPIFFE ID, worker.runtimeSession.expectedIdentity, when
    this release runs the worker. The chart cannot read the certificate, and
    that value is the one the runtime-session Job asserts against the
    certificate itself, so the allowlist and the certificate cannot disagree
    without that Job failing;
  * the sub-application callback identity, when a DeepWiki or Inventory
    engine sidecar makes model calls (elitea-deepwiki.modelCalls,
    elitea-inventory.modelCalls);
  * main.runtime.modelService.extraClients, for callers deployed elsewhere.
*/}}
{{- define "elitea-main.modelServiceClients" -}}
{{- $clients := list -}}
{{- if .Values.worker.enabled -}}
{{- with ((.Values.worker.runtimeSession | default dict).expectedIdentity | default "" | toString) -}}
{{- $clients = append $clients . -}}
{{- end -}}
{{- end -}}
{{- if or (include "elitea-deepwiki.modelCalls" .) (include "elitea-inventory.modelCalls" .) -}}
{{- $clients = append $clients (include "elitea-main.subappCallbackIdentity" .) -}}
{{- end -}}
{{- range ((.Values.main.runtime.modelService | default dict).extraClients | default list) -}}
{{- $clients = append $clients (toString .) -}}
{{- end -}}
{{- join "," ($clients | uniq) -}}
{{- end }}

{{/*
elitea-main.modelServiceWorkerIdentity — ELITEA_MODEL_SERVICE_WORKER_IDENTITY,
the peer identity whose ModelService calls carry the assembler "worker" in the
signed identity tuple (ADR-0058 E1.19): main.runtime.modelService.
workerIdentity, else the worker's SPIFFE ID when this release runs the worker,
else empty (no call is marked as the worker's).
*/}}
{{- define "elitea-main.modelServiceWorkerIdentity" -}}
{{- $modelService := (.Values.main.runtime | default dict).modelService | default dict -}}
{{- with ($modelService.workerIdentity | default "" | toString) -}}
{{- . -}}
{{- else -}}
{{- if .Values.worker.enabled -}}
{{- (.Values.worker.runtimeSession | default dict).expectedIdentity | default "" | toString -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.modelServiceEngineIdentity — ELITEA_MODEL_SERVICE_ENGINE_IDENTITY,
the peer identity whose ModelService calls carry "engine:<grant provider>"
once their callback execution verified (ADR-0058 E1.19):
main.runtime.modelService.engineIdentity, else the sub-application callback
identity when a DeepWiki or Inventory engine makes model calls, else empty.
*/}}
{{- define "elitea-main.modelServiceEngineIdentity" -}}
{{- $modelService := (.Values.main.runtime | default dict).modelService | default dict -}}
{{- with ($modelService.engineIdentity | default "" | toString) -}}
{{- . -}}
{{- else -}}
{{- if or (include "elitea-deepwiki.modelCalls" $) (include "elitea-inventory.modelCalls" $) -}}
{{- include "elitea-main.subappCallbackIdentity" $ -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.validateModelService — the ModelService allowlist (#1359 U2).

cmd/elitea-main refuses to start while the platform listener is open
(runtime.enabled, which requires listeners.platformAddress) and
ELITEA_MODEL_SERVICE_CLIENTS names nobody, and refuses an entry that is not a
"dns:" or "spiffe://" identity. Both are a CrashLoopBackOff, so both are
refused here. The quieter failure is a worker the list does not name: elitea-
main boots (DeepWiki's identity keeps the list non-empty) and every model call
the worker makes is PermissionDenied, so every chat turn fails. That is why
the worker's identity is required, not optional, whenever the worker runs.
*/}}
{{- define "elitea-main.validateModelService" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $modelService := (.Values.main.runtime | default dict).modelService | default dict -}}
{{- if hasKey $env "ELITEA_MODEL_SERVICE_CLIENTS" -}}
{{- fail "main.env.ELITEA_MODEL_SERVICE_CLIENTS must not be set: the chart renders it from the worker's identity (worker.runtimeSession.expectedIdentity), the sub-application callback identity (when DeepWiki or Inventory runs) and main.runtime.modelService.extraClients. A name in both maps makes a duplicate ConfigMap key. Move extra identities to main.runtime.modelService.extraClients." -}}
{{- end -}}
{{- $extra := $modelService.extraClients | default list -}}
{{- if not (kindIs "slice" $extra) -}}
{{- fail (printf "main.runtime.modelService.extraClients must be a list of identities, got %v." $extra) -}}
{{- end -}}
{{- range $extra -}}
{{- $id := toString . -}}
{{- if not (or (regexMatch "^dns:[a-z0-9]([a-z0-9.-]*[a-z0-9])?$" $id) (hasPrefix "spiffe://" $id)) -}}
{{- fail (printf "main.runtime.modelService.extraClients entry %q is not a workload identity: write dns:<lower-case DNS SAN> or a spiffe:// URI (internal/transport/grpcauth). cmd/elitea-main refuses anything else at boot." $id) -}}
{{- end -}}
{{- end -}}
{{- $admitted := splitList "," (include "elitea-main.modelServiceClients" .) -}}
{{- range $key := list "workerIdentity" "engineIdentity" -}}
{{- with (get $modelService $key | default "" | toString) -}}
{{- if not (or (regexMatch "^dns:[a-z0-9]([a-z0-9.-]*[a-z0-9])?$" .) (hasPrefix "spiffe://" .)) -}}
{{- fail (printf "main.runtime.modelService.%s %q is not a workload identity: write dns:<lower-case DNS SAN> or a spiffe:// URI (internal/transport/grpcauth). cmd/elitea-main refuses anything else at boot." $key .) -}}
{{- end -}}
{{- if not (has . $admitted) -}}
{{- fail (printf "main.runtime.modelService.%s %q is not admitted to the model service (ELITEA_MODEL_SERVICE_CLIENTS renders %q): no admitted caller can present it, so it would map nobody and its calls would carry no assembler. Add it to main.runtime.modelService.extraClients." $key . (join "," $admitted)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $sign := true -}}
{{- if and (hasKey $modelService "signAssembler") (not (kindIs "invalid" $modelService.signAssembler)) -}}
{{- $sign = $modelService.signAssembler -}}
{{- end -}}
{{- if not (kindIs "bool" $sign) -}}
{{- fail (printf "main.runtime.modelService.signAssembler must be true or false, got %v." $sign) -}}
{{- end -}}
{{- if .Values.main.runtime.enabled -}}
{{- if .Values.worker.enabled -}}
{{- $worker := (.Values.worker.runtimeSession | default dict).expectedIdentity | default "" | toString -}}
{{- if not $worker -}}
{{- fail "worker.enabled=true needs worker.runtimeSession.expectedIdentity: the SPIFFE ID in the worker certificate's one URI SAN (deploy/scripts/gen-runtime-certs.sh: RUNTIME_WORKER_SPIFFE_ID, default spiffe://elitea.standalone/ns/default/sa/agent-worker). The worker makes its model calls over elitea.llm.v1.ModelService (#1359 U2), which admits only the identities in ELITEA_MODEL_SERVICE_CLIENTS, and the chart cannot read the certificate to find it. Without it every model call the worker makes is refused and every chat turn fails. The runtime-session Job checks the value against the certificate, so a wrong one fails the install instead of the first turn." -}}
{{- end -}}
{{- if not (hasPrefix "spiffe://" $worker) -}}
{{- fail (printf "worker.runtimeSession.expectedIdentity is %q, but the worker certificate carries exactly one spiffe:// URI SAN (internal/auth/workloadidentity), so nothing else can name it." $worker) -}}
{{- end -}}
{{- end -}}
{{- if not (include "elitea-main.modelServiceClients" .) -}}
{{- fail "main.runtime.enabled=true opens elitea-main's platform listener, and ELITEA_MODEL_SERVICE_CLIENTS would be empty: no worker (worker.enabled), no DeepWiki or Inventory engine, and no main.runtime.modelService.extraClients. cmd/elitea-main refuses to start with a ModelService nobody may call. Run the worker in this release, or list the identities of the callers deployed elsewhere (dns:<name> or spiffe:// URIs) in main.runtime.modelService.extraClients." -}}
{{- end -}}
{{- else if $extra -}}
{{- fail "main.runtime.modelService.extraClients is set but main.runtime.enabled is false, so elitea-main opens no platform listener and serves no ModelService. Turn the runtime on, or clear the list." -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.artifactServiceClients — ELITEA_ARTIFACT_SERVICE_CLIENTS, the
workload identities admitted to elitea.runtime.v1.ArtifactObjectService on the
platform listener (#1359 U5), comma-separated:

  * the agent worker's SPIFFE ID (worker.runtimeSession.expectedIdentity) when
    this release runs the worker: the Office toolkits' object host and the
    indexing artifact source;
  * the sub-application callback identity whenever DeepWiki or Inventory runs
    at all: the HOST container uploads what a run produced and the engine
    reads artifact folders, both presenting the callback client certificate;
  * main.runtime.artifactService.extraClients.

Empty is legal: elitea-main then does not register the service, and every
caller is refused.
*/}}
{{- define "elitea-main.artifactServiceClients" -}}
{{- $clients := list -}}
{{- if .Values.worker.enabled -}}
{{- with ((.Values.worker.runtimeSession | default dict).expectedIdentity | default "" | toString) -}}
{{- $clients = append $clients . -}}
{{- end -}}
{{- end -}}
{{- if or .Values.deepwiki.enabled .Values.inventory.enabled -}}
{{- $clients = append $clients (include "elitea-main.subappCallbackIdentity" .) -}}
{{- end -}}
{{- range (((.Values.main.runtime | default dict).artifactService | default dict).extraClients | default list) -}}
{{- $clients = append $clients (toString .) -}}
{{- end -}}
{{- join "," ($clients | uniq) -}}
{{- end }}

{{/*
elitea-main.internalToolServiceClients — ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS,
the workload identities admitted to elitea.runtime.v1.InternalToolService
(#1359 U5): the worker's SPIFFE ID when the worker runs (its internal MCP
toolkits), the sub-application callback identity when Inventory runs (the
engine's investigate source-tool calls, which replaced its HTTP test_tool
hop), plus main.runtime.internalToolService.extraClients. Empty is legal: the
service is not registered.
*/}}
{{- define "elitea-main.internalToolServiceClients" -}}
{{- $clients := list -}}
{{- if .Values.worker.enabled -}}
{{- with ((.Values.worker.runtimeSession | default dict).expectedIdentity | default "" | toString) -}}
{{- $clients = append $clients . -}}
{{- end -}}
{{- end -}}
{{- if .Values.inventory.enabled -}}
{{- $clients = append $clients (include "elitea-main.subappCallbackIdentity" .) -}}
{{- end -}}
{{- range (((.Values.main.runtime | default dict).internalToolService | default dict).extraClients | default list) -}}
{{- $clients = append $clients (toString .) -}}
{{- end -}}
{{- join "," ($clients | uniq) -}}
{{- end }}

{{/*
elitea-main.securitySignalClients — ELITEA_SECURITY_SIGNAL_CLIENTS, the
workload identities admitted to elitea.security.v1.SecuritySignalService
(ADR-0058 E2.4a, #2360): the sub-application callback identity when DeepWiki
or Inventory runs (the sub-application host's refusal reports), the sandbox
supervisor's report identity while it reports (ADR-0058 E3.8, #2380:
sandboxKubernetes.supervisor.signalReport), plus
main.runtime.securitySignalService.extraClients (the scheduler's identity
once it has one, E3.12). Empty is legal: the service is not registered and
nobody may report.
*/}}
{{- define "elitea-main.securitySignalClients" -}}
{{- $clients := list -}}
{{- if or .Values.deepwiki.enabled .Values.inventory.enabled -}}
{{- $clients = append $clients (include "elitea-main.subappCallbackIdentity" .) -}}
{{- end -}}
{{- if include "elitea-sandbox-supervisor.signalReportEnabled" . -}}
{{- $clients = append $clients (include "elitea-sandbox-supervisor.signalReportIdentity" .) -}}
{{- end -}}
{{- range (((.Values.main.runtime | default dict).securitySignalService | default dict).extraClients | default list) -}}
{{- $clients = append $clients (toString .) -}}
{{- end -}}
{{- join "," ($clients | uniq) -}}
{{- end }}

{{/*
elitea-main.providerCredentialClients — ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS
(issue #2973), the workload identity admitted to
elitea.gateway.v1.ProviderCredentialService: the LLM gateway's
(llmGateway.credentialClientIdentity, default dns:elitea-llm-gateway). Empty
while the gateway is off or the value is "".
*/}}
{{- define "elitea-main.providerCredentialClients" -}}
{{- if and .Values.main.enabled .Values.llmGateway.enabled -}}
{{- toString (.Values.llmGateway.credentialClientIdentity | default "") -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.platformListenerEnabled — "true" when elitea-main opens its
platform listener: the runtime plane is on, or the LLM gateway resolves
provider credentials on it (issue #2973) with the runtime off.
*/}}
{{- define "elitea-main.platformListenerEnabled" -}}
{{- if or .Values.main.runtime.enabled (include "elitea-main.providerCredentialClients" .) -}}true{{- end -}}
{{- end }}

{{/*
elitea-main.platformOnlyEnv — the platform listener's ConfigMap names with
the runtime plane off (issue #2973): the address, the content keypair and the
runtime CA, from the same runtime material Secret. elitea-main.runtimeEnv
writes the same names when the runtime is on.
*/}}
{{- define "elitea-main.platformOnlyEnv" -}}
{{- if and (not .Values.main.runtime.enabled) (include "elitea-main.platformListenerEnabled" .) -}}
{{- $dir := .Values.main.runtime.material.mountPath | toString | trimSuffix "/" -}}
ELITEA_RUNTIME_PLATFORM_ADDRESS: {{ .Values.main.runtime.listeners.platformAddress | quote }}
ELITEA_RUNTIME_PLATFORM_TLS_CERT_FILE: {{ printf "%s/content-server.crt" $dir | quote }}
ELITEA_RUNTIME_PLATFORM_TLS_KEY_FILE: {{ printf "%s/content-server.key" $dir | quote }}
ELITEA_RUNTIME_PLATFORM_TLS_CLIENT_CA_FILE: {{ printf "%s/runtime-ca.crt" $dir | quote }}
ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS: {{ include "elitea-main.providerCredentialClients" . | quote }}
{{- end -}}
{{- end }}

{{/*
elitea-main.validateProviderCredentialService — issue #2973: main.env may
not set the allowlist (the chart renders it), the identity must be one
cmd/elitea-main accepts, and a platform listener opened with the runtime off
still needs the runtime material Secret (its three TLS files) and a
mountPath.
*/}}
{{- define "elitea-main.validateProviderCredentialService" -}}
{{- $env := .Values.main.env | default dict -}}
{{- if hasKey $env "ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS" -}}
{{- fail "main.env.ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS must not be set: the chart renders it from llmGateway.credentialClientIdentity. A name in both maps makes a duplicate ConfigMap key." -}}
{{- end -}}
{{- $id := include "elitea-main.providerCredentialClients" . -}}
{{- if and $id (not (or (regexMatch "^dns:[a-z0-9]([a-z0-9.-]*[a-z0-9])?$" $id) (regexMatch "^spiffe://[^,[:space:]]+$" $id))) -}}
{{- fail (printf "llmGateway.credentialClientIdentity %q is not one workload identity: write one dns:<lower-case DNS SAN> or one spiffe:// URI (internal/transport/grpcauth), or \"\" to serve no provider credential service. cmd/elitea-main refuses anything else at boot." $id) -}}
{{- end -}}
{{- if and $id (not .Values.main.runtime.enabled) -}}
{{- $material := .Values.main.runtime.material -}}
{{- if not (hasPrefix "/" ($material.mountPath | toString)) -}}
{{- fail "llmGateway.credentialClientIdentity opens elitea-main's platform listener, and main.runtime.material.mountPath must be an absolute path for its TLS files." -}}
{{- end -}}
{{- if and $material.secretName $material.volume -}}
{{- fail "set main.runtime.material.secretName OR main.runtime.material.volume, not both." -}}
{{- end -}}
{{- if not (or $material.secretName $material.volume) -}}
{{- fail "llmGateway.credentialClientIdentity opens elitea-main's platform listener (issue #2973), which reads runtime-ca.crt, content-server.crt and content-server.key from main.runtime.material.secretName (default elitea-runtime-material; deploy/scripts/gen-runtime-certs.sh mints them). Name the Secret, or set llmGateway.credentialClientIdentity to \"\" to keep the listener closed." -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.validatePlatformServices — the ArtifactObjectService and
InternalToolService allowlists (#1359 U5), checked like ModelService's:
main.env may not set them (the chart renders them), every extraClients entry
must be a workload identity cmd/elitea-main accepts, and extraClients without
the runtime is a list nothing reads.
*/}}
{{- define "elitea-main.validatePlatformServices" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $runtime := .Values.main.runtime | default dict -}}
{{- range $pair := list (list "ELITEA_ARTIFACT_SERVICE_CLIENTS" "artifactService" "ArtifactObjectService") (list "ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS" "internalToolService" "InternalToolService") (list "ELITEA_SECURITY_SIGNAL_CLIENTS" "securitySignalService" "SecuritySignalService") -}}
{{- $name := index $pair 0 -}}
{{- $key := index $pair 1 -}}
{{- $service := index $pair 2 -}}
{{- if hasKey $env $name -}}
{{- $sources := "the worker's identity (worker.runtimeSession.expectedIdentity), the sub-application callback identity (when DeepWiki or Inventory runs)" -}}
{{- if eq $key "internalToolService" -}}
{{- $sources = "the worker's identity (worker.runtimeSession.expectedIdentity), the sub-application callback identity (when Inventory runs)" -}}
{{- else if eq $key "securitySignalService" -}}
{{- $sources = "the sub-application callback identity (when DeepWiki or Inventory runs), the sandbox supervisor's identity (sandboxKubernetes.supervisor.signalReport)" -}}
{{- end -}}
{{- fail (printf "main.env.%s must not be set: the chart renders it from %s and main.runtime.%s.extraClients. A name in both maps makes a duplicate ConfigMap key. Move extra identities to main.runtime.%s.extraClients." $name $sources $key $key) -}}
{{- end -}}
{{- $extra := (get $runtime $key | default dict).extraClients | default list -}}
{{- if not (kindIs "slice" $extra) -}}
{{- fail (printf "main.runtime.%s.extraClients must be a list of identities, got %v." $key $extra) -}}
{{- end -}}
{{- range $extra -}}
{{- $id := toString . -}}
{{- if not (or (regexMatch "^dns:[a-z0-9]([a-z0-9.-]*[a-z0-9])?$" $id) (hasPrefix "spiffe://" $id)) -}}
{{- fail (printf "main.runtime.%s.extraClients entry %q is not a workload identity: write dns:<lower-case DNS SAN> or a spiffe:// URI (internal/transport/grpcauth). cmd/elitea-main refuses anything else at boot." $key $id) -}}
{{- end -}}
{{- end -}}
{{- if and $extra (not $runtime.enabled) -}}
{{- fail (printf "main.runtime.%s.extraClients is set but main.runtime.enabled is false, so elitea-main opens no platform listener and serves no %s. Turn the runtime on, or clear the list." $key $service) -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea-main.validateRetiredCallbacks — the HTTP callback origins #1359 U5
retired. elitea-main refuses each at boot (a set value would mean an operator
still expects an HTTP hop that no longer exists), so the render refuses them
too, whatever the value:

  * ELITEA_RUNTIME_CURRENT_MAIN_BASE_URL, the internal MCP origin handed to the
    worker: its internal MCP calls are InternalToolService on the platform
    listener now;
  * ELITEA_DEEPWIKI_CALLBACK_BASE_URL / ELITEA_INVENTORY_CALLBACK_BASE_URL, the
    artifact origin handed to the engines as llm_settings.api_base: artifacts
    are ArtifactObjectService on the platform listener, models ModelService,
    and api_base is a fixed route name elitea-main writes itself.
*/}}
{{- define "elitea-main.validateRetiredCallbacks" -}}
{{- $env := .Values.main.env | default dict -}}
{{- if hasKey $env "ELITEA_RUNTIME_CURRENT_MAIN_BASE_URL" -}}
{{- fail "main.env.ELITEA_RUNTIME_CURRENT_MAIN_BASE_URL was retired (#1359 U5): the worker's internal MCP calls go over elitea.runtime.v1.InternalToolService on elitea-main's platform gRPC listener. Remove it; cmd/elitea-main refuses it at boot (docs/UPGRADING.md)." -}}
{{- end -}}
{{- range $name := list "ELITEA_DEEPWIKI_CALLBACK_BASE_URL" "ELITEA_INVENTORY_CALLBACK_BASE_URL" -}}
{{- if hasKey $env $name -}}
{{- fail (printf "main.env.%s was retired (#1359 U5): the provider reads and writes artifacts over elitea.runtime.v1.ArtifactObjectService and makes its model calls over elitea.llm.v1.ModelService, both on elitea-main's platform gRPC listener (worker.runtime.platformOrigin), so there is no HTTP callback origin to configure. Remove it; cmd/elitea-main refuses it at boot (docs/UPGRADING.md)." $name) -}}
{{- end -}}
{{- end -}}
{{- end }}

{{- define "elitea-main.validateRuntime" -}}
{{- include "elitea.codeNodes.validate" . -}}
{{- include "elitea.browserView.validate" . -}}
{{- $runtime := .Values.main.runtime | default dict -}}
{{- $agent := $runtime.agentExecutionDispatch | default dict -}}
{{- $ingest := $runtime.indexIngestDispatch | default dict -}}
{{- $discovery := $runtime.toolkitDiscovery | default dict -}}
{{- $scheduling := $runtime.indexScheduling | default dict -}}
{{- $runtimeNats := $runtime.nats | default dict -}}
{{- $listeners := $runtime.listeners | default dict -}}
{{- $material := $runtime.material | default dict -}}
{{- $env := .Values.main.env | default dict -}}
{{- $streams := list "ELITEA_RT_V1_VALIDATE" "ELITEA_RT_V1_AGENT" "ELITEA_RT_V1_INDEX" -}}

{{- if not $runtime.enabled -}}
{{/*
  Runtime OFF. config.go returns an empty configuration and ignores every other
  ELITEA_RUNTIME_* name, and so does this chart: elitea-main.runtimeEnv emits
  nothing and no listener, port or material volume renders.

  The sub-settings are NOT refused here any more (S10). They ship populated —
  the streams, the dispatch planes, signingKeyId, material.secretName — because
  the runtime is on by default, so `main.runtime.enabled=false` has to be the
  ONE switch that turns it off; making the operator also clear six defaults
  would make it six switches. What depends on the runtime (the worker,
  elitea-vector, DeepWiki, Inventory) is still refused beside it, by
  elitea.featureDependencies and each component's own guard.
*/}}
{{- else -}}

{{/*
  cmd/elitea-main/main.go refuses to compose the runtime without a principal
  validator and a forwarded-identity verifier. Both come from production
  authentication, and this chart builds it only from the auth configuration
  file. This is the first prerequisite issue #382 asks the chart to state.
*/}}
{{- if not .Values.main.fileConfig.authConfig.enabled -}}
{{- fail "runtime.enabled=true needs production authentication. Set fileConfig.authConfig.enabled=true and point fileConfig.authConfig.configMapName at an auth configuration ConfigMap. cmd/elitea-main refuses to compose the runtime without a PrincipalValidator and a ForwardedIdentityVerifier, and both are built from that file." -}}
{{- end -}}

{{/* The base plane. config.go asks for both unconditionally. The stream is
     one of the command bus's three (docs/runtime-command-bus.md); its
     capacity is the nats-bootstrap chart's runtime.*.maxMsgs, not main's. */}}
{{- if not $runtime.commandStream -}}
{{- fail "runtime.enabled=true needs runtime.commandStream (ELITEA_RUNTIME_COMMAND_STREAM). internal/runtimecomposition/config.go requires it and the process exits without it." -}}
{{- end -}}
{{- if not (has ($runtime.commandStream | toString) $streams) -}}
{{- fail (printf "runtime.commandStream is %q. The command bus has three streams, %v, created by the nats-bootstrap chart and named in the NATS permission table; config.go refuses any other name." ($runtime.commandStream | toString) $streams) -}}
{{- end -}}
{{- if not $runtime.maxOutstanding -}}
{{- fail "runtime.enabled=true needs runtime.maxOutstanding (ELITEA_RUNTIME_MAX_OUTSTANDING), a positive integer no greater than 4096 (#966)." -}}
{{- end -}}
{{- range $legacy := list "streamMaxEntries" "redis" -}}
{{- if hasKey $runtime $legacy -}}
{{- fail (printf "runtime.%s is gone: the runtime command bus is NATS JetStream (docs/runtime-command-bus.md). A stream's capacity is the nats-bootstrap chart's runtime.<route>.maxMsgs, and the connection is runtime.nats (default: the top-level nats block). Remove runtime.%s." $legacy $legacy) -}}
{{- end -}}
{{- end -}}

{{/* The SSE stream caps. Optional: the built-in defaults (16/4/8) stay when
     runtime.sse is absent. config.go refuses a non-canonical value and a
     per-principal or per-project cap above the global cap at boot. */}}
{{- $sse := $runtime.sse | default dict -}}
{{- $sseGlobal := int (default 16 (get $sse "maxStreams")) -}}
{{- $ssePrincipal := int (default 4 (get $sse "maxStreamsPerPrincipal")) -}}
{{- $sseProject := int (default 8 (get $sse "maxStreamsPerProject")) -}}
{{- if or (lt $sseGlobal 1) (lt $ssePrincipal 1) (lt $sseProject 1) -}}
{{- fail "runtime.sse caps must be positive integers. internal/runtimecomposition/config.go refuses a non-canonical ELITEA_RUNTIME_SSE_* value at boot." -}}
{{- end -}}
{{- if gt $ssePrincipal $sseGlobal -}}
{{- fail (printf "runtime.sse.maxStreamsPerPrincipal (%d) exceeds runtime.sse.maxStreams (%d). internal/runtimecomposition/config.go refuses it at boot: \"ELITEA_RUNTIME_SSE_MAX_STREAMS_PER_PRINCIPAL must not exceed ELITEA_RUNTIME_SSE_MAX_STREAMS\"." $ssePrincipal $sseGlobal) -}}
{{- end -}}
{{- if gt $sseProject $sseGlobal -}}
{{- fail (printf "runtime.sse.maxStreamsPerProject (%d) exceeds runtime.sse.maxStreams (%d). internal/runtimecomposition/config.go refuses it at boot: \"ELITEA_RUNTIME_SSE_MAX_STREAMS_PER_PROJECT must not exceed ELITEA_RUNTIME_SSE_MAX_STREAMS\"." $sseProject $sseGlobal) -}}
{{- end -}}

{{/* The concurrent-stream limits of the three private runtime listeners
     (1..256, the transport's maximum). One worker holds one connection per
     listener and streams one run per Output stream, so its delivery cap must
     fit the Output limit; the worker refuses a larger cap at start as well. */}}
{{- $grpc := $runtime.grpc | default dict -}}
{{- $grpcOutput := int (include "elitea.integer" (dict "field" "main.runtime.grpc.outputMaxStreams" "value" (ternary (get $grpc "outputMaxStreams") 32 (hasKey $grpc "outputMaxStreams")) "min" 1 "max" 256)) -}}
{{- $grpcControl := int (include "elitea.integer" (dict "field" "main.runtime.grpc.controlMaxStreams" "value" (ternary (get $grpc "controlMaxStreams") 32 (hasKey $grpc "controlMaxStreams")) "min" 1 "max" 256)) -}}
{{- $grpcContent := int (include "elitea.integer" (dict "field" "main.runtime.grpc.contentMaxStreams" "value" (ternary (get $grpc "contentMaxStreams") 16 (hasKey $grpc "contentMaxStreams")) "min" 1 "max" 256)) -}}
{{- if .Values.worker.enabled -}}
{{- $workerDelivery := int (dig "runtime" "limits" "delivery_max_concurrency" 32 .Values.worker) -}}
{{- if gt $workerDelivery $grpcOutput -}}
{{- fail (printf "worker.runtime.limits.delivery_max_concurrency (%d) is above main.runtime.grpc.outputMaxStreams (%d). One worker streams one run per Output stream over one connection, so a larger delivery cap leaves runs waiting for a stream. Raise main.runtime.grpc.outputMaxStreams (at most 256) or lower the delivery cap." $workerDelivery $grpcOutput) -}}
{{- end -}}
{{- end -}}
{{- /* Memory bound: every stream may hold one largest request frame (64 KiB),
     so the three limits together must stay within a quarter of Main's memory
     request. Checked only when the request is a whole number of Gi, Mi or Ki. */ -}}
{{- $mainRequest := (((.Values.main.resources | default dict).requests | default dict).memory | default "") | toString -}}
{{- $mainBytes := 0 -}}
{{- if regexMatch "^[0-9]+Gi$" $mainRequest -}}
{{- $mainBytes = mul (trimSuffix "Gi" $mainRequest | atoi) 1073741824 -}}
{{- else if regexMatch "^[0-9]+Mi$" $mainRequest -}}
{{- $mainBytes = mul (trimSuffix "Mi" $mainRequest | atoi) 1048576 -}}
{{- else if regexMatch "^[0-9]+Ki$" $mainRequest -}}
{{- $mainBytes = mul (trimSuffix "Ki" $mainRequest | atoi) 1024 -}}
{{- end -}}
{{- $grpcFrameBytes := mul (add $grpcOutput $grpcControl $grpcContent) 65536 -}}
{{- if and (gt (int64 $mainBytes) 0) (gt (int64 $grpcFrameBytes) (div (int64 $mainBytes) 4)) -}}
{{- fail (printf "main.runtime.grpc stream limits (output %d + control %d + content %d streams, each up to one 64 KiB frame = %d bytes) exceed a quarter of main.resources.requests.memory (%s). Raise the memory request or lower the limits." $grpcOutput $grpcControl $grpcContent (int64 $grpcFrameBytes) $mainRequest) -}}
{{- end -}}

{{/* The runtime plane's NATS connection (ELITEA_RUNTIME_NATS_URL), as the
     elitea-main-runtime identity. Empty means the `natsClient` block;
     templates/natsClient.yaml issues the certificate and refuses a URL that
     disagrees with natsClient.tls. */}}
{{- if not (or (get $runtimeNats "url") .Values.natsClient.service) -}}
{{- fail "main.runtime.enabled=true needs a NATS: main.runtime.nats.url, or natsClient.service. The runtime plane publishes every command onto the JetStream command bus; with neither, ELITEA_RUNTIME_NATS_URL would render as tls://.<namespace>.svc.cluster.local:4222 and elitea-main would fail to start (or, worse, dial whatever that resolves to)." -}}
{{- end -}}
{{- if and (get $runtimeNats "url") (contains "@" (get $runtimeNats "url" | toString)) -}}
{{- fail "runtime.nats.url carries user information. With mTLS the client certificate is the identity, and this URL is rendered into a ConfigMap." -}}
{{- end -}}

{{/* Command signing. composition.go cross-checks the key id against the
     keyring file and refuses to start on a mismatch. */}}
{{- if not $runtime.signingKeyId -}}
{{- fail "runtime.enabled=true needs runtime.signingKeyId (ELITEA_RUNTIME_SIGNING_KEY_ID). It must equal the key id inside command-signing-keyring.json, or startup fails on the mismatch." -}}
{{- end -}}

{{/* Four listeners, four distinct addresses: control, output, content and
     the platform listener (#1359), which serves the product API over mTLS to
     the worker and the sub-applications. */}}
{{- $addresses := list ($listeners.controlAddress | toString) ($listeners.outputAddress | toString) ($listeners.contentAddress | toString) ($listeners.platformAddress | toString) -}}
{{- range $address := $addresses -}}
{{- if not $address -}}
{{- fail "runtime.enabled=true needs runtime.listeners.controlAddress, runtime.listeners.outputAddress, runtime.listeners.contentAddress and runtime.listeners.platformAddress, each with a numeric TCP port." -}}
{{- end -}}
{{- end -}}
{{- if ne (len ($addresses | uniq)) 4 -}}
{{- fail (printf "runtime.listeners needs four distinct addresses. internal/runtimecomposition/config.go refuses a repeat: \"runtime listeners require distinct addresses\". Got %v." $addresses) -}}
{{- end -}}
{{- if eq (include "elitea-main.runtimePort" $listeners.platformAddress) "8080" -}}
{{- fail "runtime.listeners.platformAddress uses port 8080, the public HTTP listener's port. config.go refuses it: the platform listener serves TLS." -}}
{{- end -}}

{{/* The material volume. Every remaining runtime name is a FILE PATH, and the
     chart resolves all of them under runtime.material.mountPath, so the
     operator supplies one source rather than thirteen paths. */}}
{{- if not $material.mountPath -}}
{{- fail "runtime.enabled=true needs runtime.material.mountPath. Every runtime key, password and certificate is read from a file under it." -}}
{{- end -}}
{{- if not (hasPrefix "/" ($material.mountPath | toString)) -}}
{{- fail (printf "runtime.material.mountPath must be absolute. internal/security/securefile refuses a relative path. Got %q." ($material.mountPath | toString)) -}}
{{- end -}}
{{- if eq ($material.mountPath | toString | trimSuffix "/") "" -}}
{{- fail "runtime.material.mountPath cannot be the filesystem root. The material needs its own directory, and Config.MaterialDirectory in internal/runtimecomposition refuses the root for the same reason." -}}
{{- end -}}
{{/*
  Two sources, and exactly one of them (issue #404).

  runtime.material.secretName is the supported answer: a plain Kubernetes
  Secret, which is how every other secret in this platform arrives. The chart
  adds an init container that copies the Secret into a memory-backed emptyDir
  with owner-only bits, because internal/security/securefile refuses the Secret
  volume itself — it is a symlink farm, and its files belong to root while this
  pod runs as nonroot.

  runtime.material.volume stays for a deployment that already materialises the
  files by another mechanism, such as a CSI secret driver.
*/}}
{{- if and $material.secretName $material.volume -}}
{{- fail "set runtime.material.secretName OR runtime.material.volume, not both. The first makes the chart copy a Kubernetes Secret into an emptyDir; the second mounts a volume that you supply. Two sources for one mount path cannot both apply." -}}
{{- end -}}
{{- if not (or $material.secretName $material.volume) -}}
{{- fail "runtime.enabled=true needs runtime.material.secretName, a Kubernetes Secret that carries the runtime material. Read the runtime.material comment in values.yaml for the key names it must hold. Use runtime.material.volume instead only when another mechanism already writes those files as real, owner-owned files." -}}
{{- end -}}
{{- if $material.secretName -}}
{{/*
  The init container has to READ the Secret, and the kubelet owns each key as
  root. So the mode must carry the read bit for other users, or the read bit
  for the group together with a pod fsGroup that puts this pod in that group.
  Neither one, and the init container stops on a permission error.
*/}}
{{- $mode := $material.secretDefaultMode | int -}}
{{- $otherRead := div (mod $mode 8) 4 -}}
{{- $groupRead := div (mod (div $mode 8) 8) 4 -}}
{{- $fsGroup := get (.Values.main.podSecurityContext | default dict) "fsGroup" -}}
{{- if and (eq $otherRead 0) (or (eq $groupRead 0) (not $fsGroup)) -}}
{{- fail (printf "runtime.material.secretDefaultMode %v does not let this pod read the Secret. The kubelet owns each key as root, so the mode needs the read bit for other users (0444), or the read bit for the group (0440) together with podSecurityContext.fsGroup. The init container would stop on a permission error." $material.secretDefaultMode) -}}
{{- end -}}
{{- if not $material.sizeLimit -}}
{{- fail "runtime.material.secretName needs runtime.material.sizeLimit, the bound on the memory-backed emptyDir that holds the installed material." -}}
{{- end -}}
{{- end -}}

{{- if and $discovery.enabled (not $agent.enabled) -}}
{{- fail "runtime.toolkitDiscovery.enabled=true needs an active agentExecutionDispatch: discovery goes over the agent command stream." -}}
{{- end -}}

{{- range $block := list (list "agentExecutionDispatch" $agent) (list "indexIngestDispatch" $ingest) -}}
{{- range $legacy := list "consumerGroup" "streamMaxEntries" -}}
{{- if hasKey (index $block 1) $legacy -}}
{{- fail (printf "runtime.%s.%s is gone: a command stream's durable consumer is fixed by the stream (docs/runtime-command-bus.md) and its capacity is the nats-bootstrap chart's runtime.<route>.maxMsgs. Remove it." (index $block 0) $legacy) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
  currentMainBaseUrl retired with #1359 U5. It named the internal MCP origin
  elitea-main handed the worker; the worker's internal MCP calls are now
  elitea.runtime.v1.InternalToolService on the platform gRPC listener, which
  the worker already dials (worker.runtime.platformOrigin), so there is no
  origin left to configure. cmd/elitea-main refuses
  ELITEA_RUNTIME_CURRENT_MAIN_BASE_URL at boot, so the key is refused here
  whatever its value.
*/}}
{{- if hasKey $agent "currentMainBaseUrl" -}}
{{- fail "main.runtime.agentExecutionDispatch.currentMainBaseUrl was retired (#1359 U5): the worker's internal MCP calls go over elitea.runtime.v1.InternalToolService on elitea-main's platform gRPC listener, which the worker already reaches at worker.runtime.platformOrigin. Remove the key; cmd/elitea-main refuses ELITEA_RUNTIME_CURRENT_MAIN_BASE_URL at boot (docs/UPGRADING.md)." -}}
{{- end -}}
{{/* Agent-execution dispatch: the four agent turn routes. */}}
{{- if $agent.enabled -}}
{{- if not $agent.commandStream -}}
{{- fail "runtime.agentExecutionDispatch.enabled=true needs runtime.agentExecutionDispatch.commandStream." -}}
{{- end -}}
{{- if not (has ($agent.commandStream | toString) $streams) -}}
{{- fail (printf "runtime.agentExecutionDispatch.commandStream is %q, not one of the command bus's streams %v." ($agent.commandStream | toString) $streams) -}}
{{- end -}}
{{- if eq ($agent.commandStream | toString) ($runtime.commandStream | toString) -}}
{{- fail "runtime.agentExecutionDispatch.commandStream must differ from runtime.commandStream. config.go: \"runtime agent execution cannot share the configuration-validation stream\"." -}}
{{- end -}}
{{- else -}}
{{- /* Off: the stream name is NOT refused (S10). It ships populated, so
       enabled=false must be the one switch; runtimeEnv writes the stream only
       beside ENABLED=true, so config.go never sees the combination it
       refuses. */ -}}
{{- end -}}

{{/* Index-ingest dispatch: index start, index cancel, index metadata. */}}
{{- if $ingest.enabled -}}
{{/*
  Issue #382 acceptance criterion 4 asks the chart to state this prerequisite.
  The index-ingest handlers compose through the Configurations dependency, so
  the flag is useless without it.
*/}}
{{- if ne (include "elitea-main.configurationsEnabled" .) "true" -}}
{{- fail "runtime.indexIngestDispatch.enabled=true needs env.ELITEA_CONFIGURATIONS_ENABLED=\"true\". The index-ingest handlers compose through the Configurations dependency, and the embedding binding resolves from the same configuration rows." -}}
{{- end -}}
{{- if not $ingest.commandStream -}}
{{- fail "runtime.indexIngestDispatch.enabled=true needs runtime.indexIngestDispatch.commandStream." -}}
{{- end -}}
{{- if not (has ($ingest.commandStream | toString) $streams) -}}
{{- fail (printf "runtime.indexIngestDispatch.commandStream is %q, not one of the command bus's streams %v." ($ingest.commandStream | toString) $streams) -}}
{{- end -}}
{{- if eq ($ingest.commandStream | toString) ($runtime.commandStream | toString) -}}
{{- fail "runtime.indexIngestDispatch.commandStream must differ from runtime.commandStream. config.go: \"runtime index ingest requires a dedicated command stream\"." -}}
{{- end -}}
{{/*
  Sharing ONE stream with the agent plane is supported, and the standalone
  compose stack does exactly that so a single worker serves both capabilities:
  one stream has one durable consumer, so they share it by construction.
*/}}
{{- else -}}
{{- /* Off: the stream name is not refused, as for agentExecutionDispatch
       above (S10: enabled=false is the one switch). */ -}}
{{- end -}}

{{/* Index scheduling: the job that runs index schedules. `enabled` unset follows
     indexIngestDispatch. The maintenance sweeps run on the same runner. */}}
{{- if and $scheduling.enabled (not $ingest.enabled) -}}
{{- fail "runtime.indexScheduling.enabled=true needs runtime.indexIngestDispatch.enabled=true. config.go: \"runtime index scheduling requires index ingest dispatch\"." -}}
{{- end -}}
{{- if and $scheduling.instanceId (or (not $ingest.enabled) (eq (toString $scheduling.enabled) "false")) -}}
{{- fail "runtime.indexScheduling.instanceId is set but index scheduling is off. config.go: \"runtime scheduler instance ID requires index scheduling\"." -}}
{{- end -}}
{{- if and (eq (toString ($runtime.maintenanceSweeps | default dict).enabled) "true") (or (not $ingest.enabled) (eq (toString $scheduling.enabled) "false")) -}}
{{- fail "runtime.maintenanceSweeps.enabled=true needs index scheduling, which is off. config.go: \"runtime maintenance sweeps require index scheduling\"." -}}
{{- end -}}

{{- end -}}
{{- end }}

{{/*
elitea-main.runtimeEnv — the ELITEA_RUNTIME_* block, rendered as ConfigMap data.

Emits nothing while runtime.enabled is false, because config.go refuses a
dispatch setting whose plane is off. Every file path resolves under
runtime.material.mountPath, and the file NAMES match what
deploy/scripts/gen-runtime-certs.sh writes — so the Secret or CSI object that
carries the material must use those names as its keys.
*/}}
{{- define "elitea-main.runtimeEnv" -}}
{{- $runtime := .Values.main.runtime | default dict -}}
{{- if $runtime.enabled -}}
{{- $agent := $runtime.agentExecutionDispatch | default dict -}}
{{- $ingest := $runtime.indexIngestDispatch | default dict -}}
{{- $scheduling := $runtime.indexScheduling | default dict -}}
{{- $runtimeNats := $runtime.nats | default dict -}}
{{- $listeners := $runtime.listeners | default dict -}}
{{- $dir := $runtime.material.mountPath | toString | trimSuffix "/" -}}
{{- $sse := $runtime.sse | default dict -}}
{{- $compiled := $runtime.rustCompiledSnapshots | default dict -}}
{{- with (include "elitea.codeNodes.env" .) }}
{{ . }}
{{- end }}
{{- with (include "elitea.browserView.env" .) }}
{{ . }}
{{- end }}
{{- if $compiled.enabled }}
ELITEA_RUNTIME_RUST_COMPILED_SNAPSHOTS_ENABLED: "true"
ELITEA_RUNTIME_RUST_COMPILED_SNAPSHOTS_PROFILES_FILE: {{ printf "%s/rust-compiled-profiles.json" $dir | quote }}
ELITEA_RUNTIME_RUST_COMPILED_SNAPSHOTS_PROFILES_SHA256: {{ $compiled.profilesSha256 | quote }}
ELITEA_RUST_COMPILED_AGENTSTATE_DSN_FILE: {{ printf "%s/agent-checkpoint-connection" $dir | quote }}
{{- range $field, $suffix := dict "globalEntries" "GLOBAL_ENTRIES" "globalBytes" "GLOBAL_BYTES" "tenantEntries" "TENANT_ENTRIES" "tenantBytes" "TENANT_BYTES" "publishingTtlSeconds" "PUBLISHING_TTL_SECONDS" "readyTtlSeconds" "READY_TTL_SECONDS" }}
ELITEA_RUNTIME_RUST_COMPILED_SNAPSHOTS_{{ $suffix }}: {{ include "elitea.compiledSnapshots.integer" (dict "value" (get $compiled $field) "maximum" 1099511627776) | quote }}
{{- end }}
{{- end }}
ELITEA_RUNTIME_ENABLED: "true"
ELITEA_RUNTIME_COMMAND_STREAM: {{ $runtime.commandStream | quote }}
ELITEA_RUNTIME_MAX_OUTSTANDING: {{ $runtime.maxOutstanding | toString | quote }}
ELITEA_RUNTIME_TOOLKIT_DISCOVERY_ENABLED: {{ ((get $runtime "toolkitDiscovery" | default dict).enabled | default false) | toString | quote }}
{{/* The SSE stream caps. Optional: the built-in defaults (16/4/8) stay when
     runtime.sse is absent. The cap is process-local, so the cluster admits
     maxStreams x replicas streams at once. */}}
ELITEA_RUNTIME_SSE_MAX_STREAMS: {{ $sse.maxStreams | default 16 | toString | quote }}
ELITEA_RUNTIME_SSE_MAX_STREAMS_PER_PRINCIPAL: {{ $sse.maxStreamsPerPrincipal | default 4 | toString | quote }}
ELITEA_RUNTIME_SSE_MAX_STREAMS_PER_PROJECT: {{ $sse.maxStreamsPerProject | default 8 | toString | quote }}
{{- $grpc := $runtime.grpc | default dict }}
ELITEA_RUNTIME_GRPC_OUTPUT_MAX_STREAMS: {{ include "elitea.integer" (dict "field" "main.runtime.grpc.outputMaxStreams" "value" (ternary (get $grpc "outputMaxStreams") 32 (hasKey $grpc "outputMaxStreams")) "min" 1 "max" 256) | quote }}
ELITEA_RUNTIME_GRPC_CONTROL_MAX_STREAMS: {{ include "elitea.integer" (dict "field" "main.runtime.grpc.controlMaxStreams" "value" (ternary (get $grpc "controlMaxStreams") 32 (hasKey $grpc "controlMaxStreams")) "min" 1 "max" 256) | quote }}
ELITEA_RUNTIME_GRPC_CONTENT_MAX_STREAMS: {{ include "elitea.integer" (dict "field" "main.runtime.grpc.contentMaxStreams" "value" (ternary (get $grpc "contentMaxStreams") 16 (hasKey $grpc "contentMaxStreams")) "min" 1 "max" 256) | quote }}
{{- if $agent.enabled }}
ELITEA_RUNTIME_AGENT_EXECUTION_DISPATCH_ENABLED: "true"
ELITEA_RUNTIME_AGENT_EXECUTION_COMMAND_STREAM: {{ $agent.commandStream | quote }}
{{- end }}
{{- if $ingest.enabled }}
ELITEA_RUNTIME_INDEX_INGEST_DISPATCH_ENABLED: "true"
ELITEA_RUNTIME_INDEX_INGEST_COMMAND_STREAM: {{ $ingest.commandStream | quote }}
{{- end }}
{{- if kindIs "bool" $scheduling.enabled }}
ELITEA_RUNTIME_INDEX_SCHEDULING_ENABLED: {{ $scheduling.enabled | toString | quote }}
{{- end }}
{{- with $scheduling.instanceId }}
ELITEA_RUNTIME_SCHEDULER_INSTANCE_ID: {{ . | quote }}
{{- end }}
{{- $sweeps := $runtime.maintenanceSweeps | default dict }}
{{- if kindIs "bool" $sweeps.enabled }}
ELITEA_RUNTIME_MAINTENANCE_SWEEPS_ENABLED: {{ $sweeps.enabled | toString | quote }}
{{- end }}
{{/* The runtime command bus (docs/runtime-command-bus.md), as the
     elitea-main-runtime NATS identity (templates/natsClient.yaml). */}}
ELITEA_RUNTIME_NATS_URL: {{ include "elitea-main.runtimeNatsUrl" . | quote }}
{{- if .Values.natsClient.tls.enabled }}
ELITEA_RUNTIME_NATS_TLS_CA_FILE: {{ printf "%s/ca.crt" (include "elitea-main.runtimeNatsMountPath" .) | quote }}
ELITEA_RUNTIME_NATS_TLS_CERT_FILE: {{ printf "%s/tls.crt" (include "elitea-main.runtimeNatsMountPath" .) | quote }}
ELITEA_RUNTIME_NATS_TLS_KEY_FILE: {{ printf "%s/tls.key" (include "elitea-main.runtimeNatsMountPath" .) | quote }}
{{- end }}
ELITEA_RUNTIME_SANDBOX_AUDIENCES: {{ join "," ($runtime.sandboxAudiences | default list) | quote }}
ELITEA_RUNTIME_SIGNING_KEY_ID: {{ $runtime.signingKeyId | quote }}
ELITEA_RUNTIME_SIGNING_KEY_FILE: {{ printf "%s/command-signing-key.pem" $dir | quote }}
ELITEA_RUNTIME_VERIFICATION_KEYRING_FILE: {{ printf "%s/command-signing-keyring.json" $dir | quote }}
ELITEA_RUNTIME_CONTROL_ADDRESS: {{ $listeners.controlAddress | quote }}
ELITEA_RUNTIME_CONTROL_TLS_CERT_FILE: {{ printf "%s/control-server.crt" $dir | quote }}
ELITEA_RUNTIME_CONTROL_TLS_KEY_FILE: {{ printf "%s/control-server.key" $dir | quote }}
ELITEA_RUNTIME_CONTROL_TLS_CLIENT_CA_FILE: {{ printf "%s/runtime-ca.crt" $dir | quote }}
ELITEA_RUNTIME_OUTPUT_ADDRESS: {{ $listeners.outputAddress | quote }}
ELITEA_RUNTIME_OUTPUT_TLS_CERT_FILE: {{ printf "%s/output-server.crt" $dir | quote }}
ELITEA_RUNTIME_OUTPUT_TLS_KEY_FILE: {{ printf "%s/output-server.key" $dir | quote }}
ELITEA_RUNTIME_OUTPUT_TLS_CLIENT_CA_FILE: {{ printf "%s/runtime-ca.crt" $dir | quote }}
ELITEA_RUNTIME_CONTENT_ADDRESS: {{ $listeners.contentAddress | quote }}
ELITEA_RUNTIME_CONTENT_TLS_CERT_FILE: {{ printf "%s/content-server.crt" $dir | quote }}
ELITEA_RUNTIME_CONTENT_TLS_KEY_FILE: {{ printf "%s/content-server.key" $dir | quote }}
ELITEA_RUNTIME_CONTENT_TLS_CLIENT_CA_FILE: {{ printf "%s/runtime-ca.crt" $dir | quote }}
{{/* The platform listener (#1359): elitea-main's internal gRPC port (gRPC
     only, no HTTP), the worker's platform_origin. It reuses the content listener's keypair (its SAN is
     this Service's name) and, like every runtime listener, requires a client
     certificate the runtime CA signed. */}}
ELITEA_RUNTIME_PLATFORM_ADDRESS: {{ $listeners.platformAddress | quote }}
ELITEA_RUNTIME_PLATFORM_TLS_CERT_FILE: {{ printf "%s/content-server.crt" $dir | quote }}
ELITEA_RUNTIME_PLATFORM_TLS_KEY_FILE: {{ printf "%s/content-server.key" $dir | quote }}
ELITEA_RUNTIME_PLATFORM_TLS_CLIENT_CA_FILE: {{ printf "%s/runtime-ca.crt" $dir | quote }}
{{/* #1359 U2: who may call elitea.llm.v1.ModelService on that listener.
     cmd/elitea-main refuses to start without one while the listener is open;
     elitea-main.validateModelService refuses the empty list at render. */}}
ELITEA_MODEL_SERVICE_CLIENTS: {{ include "elitea-main.modelServiceClients" . | quote }}
{{/* ADR-0058 E1.19: the verified peers whose model calls carry an assembler
     in the identity tuple signed for the LLM gateway. Empty maps nobody. */}}
ELITEA_MODEL_SERVICE_WORKER_IDENTITY: {{ include "elitea-main.modelServiceWorkerIdentity" . | quote }}
ELITEA_MODEL_SERVICE_ENGINE_IDENTITY: {{ include "elitea-main.modelServiceEngineIdentity" . | quote }}
ELITEA_GATEWAY_SIGN_ASSEMBLER: {{ include "elitea-main.signAssembler" . | quote }}
{{/* #1359 U5: who may call elitea.runtime.v1.ArtifactObjectService and
     elitea.runtime.v1.InternalToolService on that listener. An empty list
     leaves the service unregistered (elitea-main.validatePlatformServices). */}}
ELITEA_ARTIFACT_SERVICE_CLIENTS: {{ include "elitea-main.artifactServiceClients" . | quote }}
ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS: {{ include "elitea-main.internalToolServiceClients" . | quote }}
{{/* ADR-0058 E2.4a (#2360): who may call
     elitea.security.v1.SecuritySignalService (security signal reports) on
     that listener. An empty list leaves the service unregistered. */}}
ELITEA_SECURITY_SIGNAL_CLIENTS: {{ include "elitea-main.securitySignalClients" . | quote }}
{{/* Issue #2973: who may call elitea.gateway.v1.ProviderCredentialService
     (the LLM gateway's provider credential resolution) on that listener.
     Empty leaves the service unregistered. */}}
ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS: {{ include "elitea-main.providerCredentialClients" . | quote }}
{{- if .Values.vector.enabled }}
{{/* ADR-0031: the client identities admitted to TokenIntrospectionService on
     the control listener above — elitea-vector's client certificate, whose
     one DNS SAN is vector.mtls.clientDnsName. */}}
ELITEA_VECTOR_INTROSPECTION_CLIENTS: {{ include "elitea-vector.clientIdentity" . | quote }}
{{- end }}
{{- if include "elitea-egress-proxy.auditEnabled" . }}
{{/* ADR-0034 decision 9: the egress proxy's client identity, admitted to
     EgressAuditService on the control listener above. */}}
ELITEA_EGRESS_AUDIT_CLIENTS: {{ printf "dns:%s" (lower .Values.egressProxy.audit.clientDnsName) | quote }}
{{- end }}
{{- end -}}
{{- end }}

{{/*
elitea-main.runtimePort — the numeric port of a runtime listener address.
The address is a listen address such as ":9443", so the port follows the last
colon. Kubernetes needs the number on both the container port and the Service.
*/}}
{{- define "elitea-main.runtimePort" -}}
{{- $parts := splitList ":" (. | toString) -}}
{{- index $parts (sub (len $parts) 1) -}}
{{- end }}

{{/*
elitea-main.runtimeMaterialSourcePath — where the init container reads the raw
Kubernetes Secret (issue #404).

DERIVED from runtime.material.mountPath rather than configured, so the two can
never disagree. The suffix also guarantees the two paths are siblings: a
directory and that same directory plus a suffix cannot contain each other, so
the raw Secret mount can never shadow, or be shadowed by, the installed
material.

The elitea-main container never mounts this path. Only the init container
reads the Secret; the service reads the copies.
*/}}
{{- define "elitea-main.runtimeMaterialSourcePath" -}}
{{- printf "%s-source" (.Values.main.runtime.material.mountPath | toString | trimSuffix "/") -}}
{{- end }}

{{/*
elitea-main.runtimeNatsUrl — the runtime plane's NATS URL: runtime.nats.url,
else the `natsClient` block (the same broker as every other client; the
runtime is a separate identity, not a separate server).
*/}}
{{- define "elitea-main.runtimeNatsUrl" -}}
{{- $runtimeNats := (.Values.main.runtime | default dict).nats | default dict -}}
{{- get $runtimeNats "url" | default (include "elitea.natsUrl" .) -}}
{{- end }}

{{/*
elitea-main.runtimeNatsMountPath — where elitea-main-runtime's client
certificate Secret is mounted. A directory of its own: the live-update plane's
identity sits at natsClient.tls.mountPath in the same pod.
*/}}
{{- define "elitea-main.runtimeNatsMountPath" -}}
{{- $runtimeNats := (.Values.main.runtime | default dict).nats | default dict -}}
{{- get $runtimeNats "mountPath" | default "/etc/elitea/runtime-nats-client" | trimSuffix "/" -}}
{{- end }}

{{/*
elitea-main.vaultKeyringEnabled — "true" when vault.keyring.existingSecret names
the Secret that holds the vault master key ring (issue 2956). elitea-main then
reads ELITEA_VAULT_KEYRING_FILE, a read-only file mount, and is given no
SECRETS_MASTER_KEY variable.
*/}}
{{- define "elitea-main.vaultKeyringEnabled" -}}
{{- if (((.Values.vault | default dict).keyring | default dict).existingSecret) -}}true{{- end -}}
{{- end }}

{{/*
elitea-main.signingKeysEnabled — "true" when main.keys.existingSecret names the
Secret that holds the per-purpose signing keys (issue 2972). elitea-main then
reads ELITEA_KEYS_FILE, a read-only file mount.
*/}}
{{- define "elitea-main.signingKeysEnabled" -}}
{{- if ((.Values.main.keys | default dict).existingSecret) -}}true{{- end -}}
{{- end }}

{{/*
elitea-main.signingKeysFile — the path elitea-main reads the signing keys from.
*/}}
{{- define "elitea-main.signingKeysFile" -}}
{{- $k := .Values.main.keys | default dict -}}
{{- printf "%s/%s" ($k.mountPath | default "/etc/elitea/signing-keys" | trimSuffix "/") ($k.key | default "keys.json") -}}
{{- end }}

{{/*
elitea-main.secretMode — the file mode of one Secret volume of the elitea-main
pod, as a decimal integer (issue 3463). Pass (dict "ctx" $ "field" "<values
key>" "value" <mode>). The kubelet owns each file of a Secret volume as root,
and with main.podSecurityContext.fsGroup it gives the files that group. So the
pod's non-root user can read a file only through the read bit for others
(0444), or the read bit for the group (0440) together with an fsGroup. Any
other mode fails the render here, not at start-up with "permission denied".
*/}}
{{- define "elitea-main.secretMode" -}}
{{- $mode := include "elitea.integer" (dict "field" .field "value" .value "min" 0 "max" 511) | int -}}
{{- $pod := .ctx.Values.main.podSecurityContext | default dict -}}
{{- $fsGroup := and (hasKey $pod "fsGroup") (not (kindIs "invalid" (get $pod "fsGroup"))) -}}
{{- $otherRead := div (mod $mode 8) 4 -}}
{{- $groupRead := div (mod (div $mode 8) 8) 4 -}}
{{- if and (eq $otherRead 0) (or (eq $groupRead 0) (not $fsGroup)) -}}
{{- fail (printf "%s %#o does not let the elitea-main pod read the Secret. The kubelet owns each file as root, so the mode needs the read bit for the group (0440) together with main.podSecurityContext.fsGroup, or the read bit for other users (0444) when the pod sets no fsGroup." .field $mode) -}}
{{- end -}}
{{- $mode -}}
{{- end }}

{{/*
elitea-main.vaultKeyringFile — the path elitea-main reads the key ring from.
*/}}
{{- define "elitea-main.vaultKeyringFile" -}}
{{- $k := (.Values.vault | default dict).keyring | default dict -}}
{{- printf "%s/%s" ($k.mountPath | default "/etc/elitea/vault-keyring" | trimSuffix "/") ($k.key | default "keyring.json") -}}
{{- end }}

{{/*
elitea-main.masterKeyRef — the Secret reference SECRETS_MASTER_KEY is read from,
as JSON, or "" when there is none and the development opt-out is set.

elitea-main refuses to start without the key (cmd/elitea-main/
master_key_gate.go): it stores every project vault key wrapped with it, and it
will not store them in the clear. The chart therefore fails the RENDER when
nothing would supply the key, rather than leaving the operator a pod that
restarts with the reason in its log.

Source, in order: an explicit main.secrets.SECRETS_MASTER_KEY; otherwise
vault.masterKey (default Secret elitea-llm-gateway-secrets, key
secrets-master-key; the Secret keeps its historical name). The LLM gateway holds
no vault key since #2974 and the chart refuses any llmGateway SECRETS_MASTER_KEY
(#2975). The key is never accepted as a plaintext value: main.env lands in a
ConfigMap.

The development opt-out is main.env.ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS=true.
It does not remove the reference, only makes it optional, so an install that
has the Secret still wraps its keys. */}}
{{- define "elitea-main.masterKeyRef" -}}
{{- $env := .Values.main.env | default dict -}}
{{- /* Both refusals hold in either mode, so they come before the split. */ -}}
{{- if hasKey $env "SECRETS_MASTER_KEY" -}}
{{- fail "main.env.SECRETS_MASTER_KEY is refused: main.env is rendered into a ConfigMap, and the vault master key must not be. Reference a Secret instead: main.secrets.SECRETS_MASTER_KEY.secretName / .key, or mount the key ring (vault.keyring.existingSecret)." -}}
{{- end -}}
{{- $optOut := eq (toString (get $env "ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS")) "true" -}}
{{- /* #2958: the opt-out is a development flag, and a real sign-in
       configuration is never a development machine. elitea-main refuses the
       pair at start-up (cmd/elitea-main/master_key_gate.go); the chart refuses
       it while rendering. */ -}}
{{- $authFile := (((.Values.main.fileConfig | default dict).authConfig | default dict).enabled) -}}
{{- if and $optOut (or $authFile (get $env "OIDC_ISSUER_URL") (get $env "ELITEA_AUTH_CONFIG_FILE")) -}}
{{- fail "main.env.ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS=\"true\" is refused next to a sign-in configuration (main.fileConfig.authConfig.enabled, main.env.OIDC_ISSUER_URL or main.env.ELITEA_AUTH_CONFIG_FILE): the opt-out is for a throwaway local install only. Remove it and reference a SECRETS_MASTER_KEY Secret (main.secrets.SECRETS_MASTER_KEY) or mount the key ring (vault.keyring.existingSecret)." -}}
{{- end -}}
{{- $secrets := .Values.main.secrets | default dict -}}
{{- if include "elitea-main.vaultKeyringEnabled" . -}}
{{- /* The mounted key ring replaces the variable (issue 2956). */ -}}
{{- if hasKey $secrets "SECRETS_MASTER_KEY" -}}
{{- fail "main.secrets.SECRETS_MASTER_KEY is set beside vault.keyring.existingSecret: elitea-main reads the vault master key from the mounted key ring, and the variable would be a second copy of it in the process environment. Remove main.secrets.SECRETS_MASTER_KEY (the ring's \"legacy\" key must be the value it held)." -}}
{{- end -}}
{{- else -}}
{{- $ref := get $secrets "SECRETS_MASTER_KEY" -}}
{{- if not (hasKey $secrets "SECRETS_MASTER_KEY") -}}
{{- $ref = (.Values.vault.masterKey | default dict) -}}
{{- end -}}
{{- if $ref -}}
{{- if or (not $ref.secretName) (not $ref.key) -}}
{{- fail "main.secrets.SECRETS_MASTER_KEY (or, when unset, vault.masterKey) needs both secretName and key." -}}
{{- end -}}
{{- toJson (dict "secretName" $ref.secretName "key" $ref.key "optional" $optOut) -}}
{{- else if not $optOut -}}
{{- fail "elitea-main has no SECRETS_MASTER_KEY source and refuses to start without one: it will not store project vault keys unwrapped. Set main.secrets.SECRETS_MASTER_KEY.secretName / .key (a Secret holding a base64url 32-byte Fernet key), set vault.masterKey, mount the key ring (vault.keyring.existingSecret), or, for a throwaway local install only, set main.env.ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS=\"true\"." -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
The Microsoft Default apps seed (ADR-0057 decision 5). `microsoftOAuthApps` renders
ONE env var, ELITEA_MICROSOFT_OAUTH_APPS, a JSON array that carries no secret, and
one secretKeyRef env var per entry, ELITEA_MICROSOFT_OAUTH_APP_SECRET_<KEY>, bound
to the Kubernetes Secret the entry names. <KEY> is the entry's key upper-cased with
every character outside A-Z and 0-9 turned into an underscore (the same rule
microsoftapps.SeedSecretEnv applies). Renders nothing for the default empty list.
*/}}
{{- define "elitea-main.microsoftOAuthApps" -}}
{{- $apps := .Values.microsoftOAuthApps | default list }}
{{- if $apps }}
{{- $seed := list }}
{{- $keys := dict }}
{{- range $i, $app := $apps }}
{{- $key := required (printf "microsoftOAuthApps[%d].key is required" $i) $app.key }}
{{- if hasKey $keys $key }}{{ fail (printf "microsoftOAuthApps: key %q is listed twice" $key) }}{{ end }}
{{- $_ := set $keys $key true }}
{{- $entry := omit $app "secret" }}
{{- $seed = append $seed $entry }}
{{- end }}
- name: ELITEA_MICROSOFT_OAUTH_APPS
  value: {{ toJson $seed | quote }}
{{- range $i, $app := $apps }}
{{- with $app.secret }}
- name: {{ printf "ELITEA_MICROSOFT_OAUTH_APP_SECRET_%s" (regexReplaceAll "[^A-Z0-9]" ($app.key | upper) "_") }}
  valueFrom:
    secretKeyRef:
      name: {{ required (printf "microsoftOAuthApps[%d].secret.existingSecret is required" $i) .existingSecret }}
      key: {{ required (printf "microsoftOAuthApps[%d].secret.key is required" $i) .key }}
{{- end }}
{{- end }}
{{- end }}
{{- end -}}

{{- /*
  elitea-main.metricsScraped: "true" when something scrapes elitea-main's main
  metrics listener (ELITEA_AUDIT_EXPORT_METRICS_ADDR, port audit-metrics) and
  the Prometheus Operator API exists, empty otherwise. A PrometheusRule over
  those metrics renders only then: an alert over a series nothing scrapes
  could never fire.

  The scrape path is the audit export's PodMonitor when it renders
  (audit-export-monitoring.yaml), else the safety alerts' own PodMonitor
  (safety-monitoring.yaml). Every rule file over the listener
  (safety-monitoring.yaml, break-glass-monitoring.yaml and
  security-signals-monitoring.yaml) reads this one answer.
*/ -}}
{{- define "elitea-main.metricsScraped" -}}
{{- $env := .Values.main.env | default dict -}}
{{- $listener := index $env "ELITEA_AUDIT_EXPORT_METRICS_ADDR" -}}
{{- $exportConfigured := or (index $env "ELITEA_AUDIT_EXPORT_OTLP_ENDPOINT") (index $env "ELITEA_AUDIT_EXPORT_WEBHOOK_URL") (include "elitea-main.auditExportSinks" .) -}}
{{- $exportScrapes := and $exportConfigured (include "elitea.monitoring.on" (dict "ctx" . "pm" .Values.main.auditExport.metrics.podMonitor)) -}}
{{- $ownPodMonitor := and $listener (not $exportScrapes) (include "elitea.monitoring.on" (dict "ctx" . "pm" .Values.main.safetyAlerts.podMonitor)) -}}
{{- if and .Values.main.enabled (.Capabilities.APIVersions.Has "monitoring.coreos.com/v1") $listener (or $exportScrapes $ownPodMonitor) -}}true{{- end -}}
{{- end -}}

{{/* ADR-0058 E1.6a (#2347): main.runtime.modelService.signAssembler, ON when
     unset or null. Written with hasKey because `default` would turn an
     explicit false into the default. elitea-main.validateModelService
     refuses a value that is not a boolean. */}}
{{- define "elitea-main.signAssembler" -}}
{{- $modelService := (.Values.main.runtime | default dict).modelService | default dict -}}
{{- if and (hasKey $modelService "signAssembler") (not (kindIs "invalid" $modelService.signAssembler)) -}}
{{- $modelService.signAssembler | toString -}}
{{- else -}}
true
{{- end -}}
{{- end -}}

{{/*
elitea-main.ownerDatabaseRef — the DATABASE OWNER role's DSN reference
(issue 2965), as JSON {"secretName", "key"}, or "" when
postgresql.ownerExistingSecret is unset (one role for everything).
*/}}
{{- define "elitea-main.ownerDatabaseRef" -}}
{{- $pg := .Values.postgresql | default dict -}}
{{- if $pg.ownerExistingSecret -}}
{{- if eq $pg.ownerExistingSecret ($pg.existingSecret | default "") -}}
{{- if eq ($pg.ownerKey | default "database-url") ($pg.key | default "") -}}
{{- fail "postgresql.ownerExistingSecret and its key name the same DSN as postgresql.existingSecret: the owner role and the app role must be different roles. Point ownerExistingSecret at the owner's DSN, or leave it empty for one role" -}}
{{- end -}}
{{- end -}}
{{- /* Only the elitea-main migrate Job grants the app role its rights, and
       it reads the app role from existingSecret. Without either, the install
       renders, the services connect as a role with no grants, and every query
       fails later with "permission denied". */ -}}
{{- if not $pg.existingSecret -}}
{{- fail "postgresql.ownerExistingSecret is set, but postgresql.existingSecret is empty: the migrate Job reads the app role from existingSecret to grant it its rights. Set existingSecret to the app role's DSN" -}}
{{- end -}}
{{- if not ((.Values.main | default dict).migrations | default dict).enabled -}}
{{- fail "postgresql.ownerExistingSecret is set, but main.migrations.enabled is false: only the elitea-main migrate Job grants the app role its rights. Enable it, or leave ownerExistingSecret empty and grant the app role yourself" -}}
{{- end -}}
{{- dict "secretName" $pg.ownerExistingSecret "key" (required "postgresql.ownerKey is required when postgresql.ownerExistingSecret is set" $pg.ownerKey) | toJson -}}
{{- end -}}
{{- end }}
