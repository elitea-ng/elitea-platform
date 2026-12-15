{{/*
Render guards for two chart 7.11.0 upgrade traps (#3842). Each names a values
file that renders cleanly and then leaves pods that never start.
*/}}

{{/*
elitea.guardOtlpPlainHttp — with otel mTLS on, the chart mounts the OTLP
client certificate variables into every exporting component, and an OTLP
endpoint that is plain http:// with those variables set makes the process
refuse to start. A component env that names such an endpoint (the collector's
old http port, set by hand before mTLS was the default) can only crash the
pod, so the render refuses it. Only the components whose env is a free map are
checked: the worker and the egress proxy take the derived endpoint alone.
*/}}
{{- define "elitea.guardOtlpPlainHttp" -}}
{{- if include "elitea.otelMtlsClients" . -}}
{{- range $c := list "main" "scheduler" "llmGateway" "deepwiki" "inventory" "vector" -}}
{{- $comp := get $.Values $c | default dict -}}
{{- $env := get $comp "env" | default dict -}}
{{- /* A component that is off renders no pod, and OTEL_SDK_DISABLED stops the exporter: nothing can crash. */ -}}
{{- if and (kindIs "map" $env) (get $comp "enabled") (ne (lower (toString (get $env "OTEL_SDK_DISABLED"))) "true") -}}
{{- range $k := list "OTEL_EXPORTER_OTLP_ENDPOINT" "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT" "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT" "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT" -}}
{{- $v := toString (get $env $k | default "") -}}
{{- if hasPrefix "http://" (lower (trim $v)) -}}
{{- fail (printf "%s.env.%s is %q, a plain-http OTLP endpoint, while otelCollector.mtls is on: the chart mounts the OTLP client certificate for %s, and the process refuses to start with a client certificate and an http:// endpoint. Remove %s.env.%s from your values (the chart default is the collector's mTLS endpoint), or set otelCollector.mtls.enabled to false (plaintext, the rollback)." $c $k $v $c $c $k) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea.collectIssuerRefs — every `issuerRef` map under .node that names an
Issuer, appended to .acc.found as {path, name}. Recursive; pass
(dict "node" <values> "path" "" "acc" (dict "found" (list))).
*/}}
{{- define "elitea.collectIssuerRefs" -}}
{{- $path := .path -}}
{{- $acc := .acc -}}
{{- if kindIs "map" .node -}}
{{- range $k, $v := .node -}}
{{- $p := ternary $k (printf "%s.%s" $path $k) (eq $path "") -}}
{{- if and (eq $k "issuerRef") (kindIs "map" $v) (eq (toString (get $v "kind")) "Issuer") (get $v "name") -}}
{{- $_ := set $acc "found" (append $acc.found (dict "path" $p "name" (toString (get $v "name")))) -}}
{{- else if kindIs "map" $v -}}
{{- include "elitea.collectIssuerRefs" (dict "node" $v "path" $p "acc" $acc) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
elitea.guardSharedIssuerKind — with certManager.issuers.create false, the
chart-wide issuer of a CA (certManager.issuers.internal / runtime) defaults to
a ClusterIssuer. The 7.11.0 certificates that name no issuerRef of their own
(the otel collector's server and client certificates, from the internal CA;
the LLM gateway's credential client, from the runtime CA) take that default.
An install that runs namespaced Issuers and set issuerRef per component (kind
Issuer) for the same CA gets those certificates pointing at a ClusterIssuer
that does not exist: they are never issued and the pods that mount them never
start. The render refuses that, and names the setting. It fires only when one
of those certificates relies on the default, so no install whose certificates
all name their issuer is touched, and no certificate's issuer changes.
*/}}
{{- define "elitea.guardSharedIssuerKind" -}}
{{- $issuers := dig "issuers" dict (.Values.certManager | default dict) -}}
{{- if not $issuers.create -}}
{{- $acc := dict "found" (list) -}}
{{- include "elitea.collectIssuerRefs" (dict "node" .Values "path" "" "acc" $acc) -}}
{{- $reliant := dict -}}
{{- if and (include "elitea.otelMtls" .) (not (dig "mtls" "issuerRef" "name" "" (.Values.otelCollector | default dict))) -}}
{{- $_ := set $reliant "internal" "The OTel collector's server and client certificates" -}}
{{- end -}}
{{- if and (.Values.llmGateway | default dict).enabled (include "elitea-main.providerCredentialClients" .) (not (dig "credentialClient" "issuerRef" "name" "" (.Values.llmGateway | default dict))) -}}
{{- $_ := set $reliant "runtime" "The LLM gateway's credential client certificate" -}}
{{- end -}}
{{- range $ca, $what := $reliant -}}
{{- $shared := get $issuers $ca | default dict -}}
{{- $kind := $shared.kind | default "ClusterIssuer" -}}
{{- if eq $kind "ClusterIssuer" -}}
{{- range $f := $acc.found -}}
{{- /* The ref names this CA, or an issuer of the operator's own (neither CA's name): a namespaced install names its issuer on every component, and the CA of such a ref is unknowable. NATS refs are the NATS CA, not these. */ -}}
{{- $other := ternary "runtime" "internal" (eq $ca "internal") -}}
{{- $otherName := toString (get (get $issuers $other | default dict) "name") -}}
{{- if and (or (eq $f.name (toString (get $shared "name"))) (ne $f.name $otherName)) (not (hasPrefix "certManager." $f.path)) (not (hasPrefix "nats" $f.path)) (not (hasPrefix "qdrant" $f.path)) -}}
{{- fail (printf "%s sets an issuerRef of kind Issuer named %q (this CA, or an issuer of your own), while certManager.issuers.create is false and certManager.issuers.%s.kind is still ClusterIssuer (the default). %s take that chart-wide default, so they name a ClusterIssuer %q that does not exist and never be issued. Set certManager.issuers.%s.kind to Issuer (your issuers are namespaced), or set an issuerRef on %s explicitly." $f.path $f.name $ca $what $f.name $ca (ternary "otelCollector.mtls.issuerRef" "llmGateway.credentialClient.issuerRef" (eq $ca "internal"))) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}
