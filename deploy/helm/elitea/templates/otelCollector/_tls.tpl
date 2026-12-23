{{/*
OTLP over gRPC with mTLS to the bundled collector (ADR-0058 §11, E8.6b1).

otelCollector.mtls.enabled takes three values (E8.6b3):

  true    the default (#3649, ADR-0058 E8 exit criterion 7): on. The
          certificates come from
          otelCollector.mtls.issuerRef, else certManager.issuers.internal
          (the chart's internal CA with certManager.issuers.create, or the
          issuer of that name brought by the operator). The render fails
          without the cert-manager.io/v1 API or without any issuer name; it
          never falls back to plaintext.
  "auto"  the E8.6b3 default, still accepted: on where mTLS is known to
          work (the cluster serves
          the cert-manager.io/v1 API and the issuer is known to exist: the
          chart creates it with certManager.issuers.create, or
          otelCollector.mtls.issuerRef.name names one), else off, and
          NOTES.txt says why. The default certManager.issuers.internal.name
          alone does not count: nothing says that issuer exists, and a
          Certificate against a missing issuer never becomes ready. An
          operator who brings that issuer sets true.
  false   off: the rollback.

Every helper here renders NOTHING while it is off, so such a render is
exactly what the chart rendered before
(deploy/helm/tests/render-otel-collector-mtls.sh holds that with goldens).
The TLS fragment lives in this file, not in the collector's config string, so
a change to the pipelines (values.yaml otelCollector.config) never touches it.
*/}}

{{/*
elitea.otelMtlsMode — "on", "auto" or "off" from otelCollector.mtls.enabled
(a boolean, or the string "auto"; "true"/"false" strings from --set-string
read as booleans; the default true when unset). Anything else fails the
render.
*/}}
{{- define "elitea.otelMtlsMode" -}}
{{- $c := .Values.otelCollector | default dict -}}
{{- $v := dig "mtls" "enabled" true $c -}}
{{- $s := toString $v | lower -}}
{{- if eq $s "true" -}}on
{{- else if or (eq $s "false") (eq $s "") (eq $s "<nil>") -}}off
{{- else if eq $s "auto" -}}auto
{{- else -}}
{{- fail (printf "otelCollector.mtls.enabled is %q; it must be true (the default), false or \"auto\"." $s) -}}
{{- end -}}
{{- end }}

{{/* The name of the issuer the collector's certificates would come from, "" when none is named. */}}
{{- define "elitea.otelMtlsIssuerName" -}}
{{- $c := .Values.otelCollector | default dict -}}
{{- $issuers := dig "issuers" dict (.Values.certManager | default dict) -}}
{{- dig "mtls" "issuerRef" "name" "" $c | default (dig "internal" "name" "" $issuers) -}}
{{- end }}

{{/* "true" while the bundled collector runs and requires a client certificate. */}}
{{- define "elitea.otelMtls" -}}
{{- $c := .Values.otelCollector | default dict -}}
{{- if $c.enabled -}}
{{- $mode := include "elitea.otelMtlsMode" . -}}
{{- if eq $mode "on" -}}
{{- if not (include "elitea.otelMtlsIssuerName" .) -}}
{{- fail "otelCollector.mtls.enabled is true, but no issuer is named for the collector's certificates: otelCollector.mtls.issuerRef.name and certManager.issuers.internal.name are both empty. Name the issuer (or set certManager.issuers.create=true with an internal name), or set otelCollector.mtls.enabled to false (plaintext, the rollback) or \"auto\" (plaintext until an issuer is known). The chart does not fall back to plaintext telemetry when mTLS was asked for." -}}
{{- end -}}
true
{{- else if and (eq $mode "auto") (include "elitea.otelMtlsAutoReady" .) -}}
true
{{- end -}}
{{- end -}}
{{- end }}

{{/*
"true" while "auto" can turn mTLS on: the cluster serves the
cert-manager.io/v1 API, and the chart creates the issuer
(certManager.issuers.create) or otelCollector.mtls.issuerRef.name names one.
Otherwise mTLS is not known to work, so "auto" stays plaintext.
`helm template` without a cluster passes --api-versions cert-manager.io/v1.
*/}}
{{- define "elitea.otelMtlsAutoReady" -}}
{{- $c := .Values.otelCollector | default dict -}}
{{- $created := dig "issuers" "create" false (.Values.certManager | default dict) -}}
{{- $named := dig "mtls" "issuerRef" "name" "" $c -}}
{{- if and (.Capabilities.APIVersions.Has "cert-manager.io/v1") (or $created $named) -}}true{{- end -}}
{{- end }}

{{/* "true" while "auto" is held off (no cert-manager API, or no issuer known to exist): NOTES.txt explains. */}}
{{- define "elitea.otelMtlsHeld" -}}
{{- $c := .Values.otelCollector | default dict -}}
{{- if and $c.enabled (eq (include "elitea.otelMtlsMode" .) "auto") (not (include "elitea.otelMtlsAutoReady" .)) -}}true{{- end -}}
{{- end }}

{{/*
"true" while the components export to that collector with a client
certificate: elitea.otelMtls, and global.otelEndpoint is not set. With
global.otelEndpoint the components export to that external collector
instead (elitea.otelEndpoint), so they get no internal-CA client
certificate, no client-certificate variables and no relay override: those
would make the external TLS handshake trust only the internal CA.
*/}}
{{- define "elitea.otelMtlsClients" -}}
{{- if and (include "elitea.otelMtls" .) (not (.Values.global | default dict).otelEndpoint) -}}true{{- end -}}
{{- end }}

{{/*
elitea.otelClientComponents — the exporting components that run, as a JSON
object {valuesKey: secretSuffix}. The DeepWiki and Inventory pods (their
sub-application host container and their engine container) share one
certificate per pod: the two containers are one workload.
*/}}
{{- define "elitea.otelClientComponents" -}}
{{- $v := .Values -}}
{{- $out := dict -}}
{{- if $v.main.enabled -}}{{- $_ := set $out "main" "main" -}}{{- end -}}
{{- if $v.scheduler.enabled -}}{{- $_ := set $out "scheduler" "scheduler" -}}{{- end -}}
{{- if $v.llmGateway.enabled -}}{{- $_ := set $out "llmGateway" "llm-gateway" -}}{{- end -}}
{{- if $v.worker.enabled -}}{{- $_ := set $out "worker" "worker" -}}{{- end -}}
{{- /* The document extractor has its OWN certificate (#3899): it parses untrusted documents, so a stolen key must not name the worker, and it is replaced alone. */ -}}
{{- if and $v.worker.enabled (include "elitea.extractorEnabled" .) -}}{{- $_ := set $out "docExtractor" "doc-extractor" -}}{{- end -}}
{{- if $v.deepwiki.enabled -}}{{- $_ := set $out "deepwiki" "deepwiki" -}}{{- end -}}
{{- if $v.inventory.enabled -}}{{- $_ := set $out "inventory" "inventory" -}}{{- end -}}
{{- if $v.vector.enabled -}}{{- $_ := set $out "vector" "vector" -}}{{- end -}}
{{- if $v.egressProxy.enabled -}}{{- $_ := set $out "egressProxy" "egress-proxy" -}}{{- end -}}
{{- $out | toJson -}}
{{- end }}

{{/* The client certificate Secret of one component. Pass (dict "ctx" $ "component" "<valuesKey>"). */}}
{{- define "elitea.otelClientSecretName" -}}
{{- $suffix := get (include "elitea.otelClientComponents" .ctx | fromJson) .component | default (kebabcase .component) -}}
{{- printf "%s-client-%s" (include "otel-collector.fullname" .ctx) $suffix | trunc 63 | trimSuffix "-" -}}
{{- end }}

{{- define "elitea.otelClientMountPath" -}}
{{- trimSuffix "/" (dig "mtls" "clientMountPath" "/etc/elitea/otel-client" .Values.otelCollector) -}}
{{- end }}

{{- define "otel-collector.tlsMountPath" -}}/etc/otel-collector-tls{{- end }}

{{/* The collector's server certificate Secret (tls.crt, tls.key, ca.crt). */}}
{{- define "otel-collector.serverSecretName" -}}
{{- printf "%s-server-tls" (include "otel-collector.fullname" .) -}}
{{- end }}

{{/*
elitea.otelClientEnvMap — the standard OTLP exporter variables, as a dict
(for the components whose env is a map). Every OTel SDK reads them: the
protocol (OTLP/gRPC: the endpoint is the collector's gRPC port; the Go
exporter, libs/go/observability exporter.go, E8.6b2), the CA that signed the
collector's certificate, and the client pair.
*/}}
{{- define "elitea.otelClientEnvMap" -}}
{{- $p := include "elitea.otelClientMountPath" . -}}
OTEL_EXPORTER_OTLP_PROTOCOL: "grpc"
OTEL_EXPORTER_OTLP_CERTIFICATE: {{ printf "%s/ca.crt" $p | quote }}
OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE: {{ printf "%s/tls.crt" $p | quote }}
OTEL_EXPORTER_OTLP_CLIENT_KEY: {{ printf "%s/tls.key" $p | quote }}
{{- end }}

{{/* The same variables as env list items (worker, egress proxy). */}}
{{- define "elitea.otelClientEnv" -}}
{{- range $k, $val := (include "elitea.otelClientEnvMap" . | fromYaml) }}
- name: {{ $k }}
  value: {{ $val | quote }}
{{- end }}
{{- end }}

{{/*
elitea.otelClientVolumeMount / elitea.otelClientVolume — one component's
client certificate Secret, a whole-directory mount: cert-manager renews the
Secret in place and the kubelet swaps the files. The Go exporters read the
pair on every new connection (libs/go/observability exporter.go); an
exporter that reads the files once at start (the Rust services) keeps the
old pair until the pod restarts, so a renewal
(renewBefore ahead of expiry) leaves ample time for the next rollout; the
pods do not restart on renewal by themselves.
Pass (dict "ctx" $ "component" "<valuesKey>").
*/}}
{{- define "elitea.otelClientVolumeMount" -}}
- name: {{ .volume | default "otel-client-tls" }}
  mountPath: {{ include "elitea.otelClientMountPath" .ctx }}
  readOnly: true
{{- end }}

{{/* The file mode of the mounted certificate Secrets (otelCollector.mtls.defaultMode). */}}
{{- define "otel-collector.secretMode" -}}
{{- $mode := dig "mtls" "defaultMode" 292 .Values.otelCollector -}}
{{- include "elitea.integer" (dict "field" "otelCollector.mtls.defaultMode" "value" $mode "min" 256 "max" 292) -}}
{{- end }}

{{- define "elitea.otelClientVolume" -}}
- name: {{ .volume | default "otel-client-tls" }}
  secret:
    secretName: {{ include "elitea.otelClientSecretName" . }}
    # otelCollector.mtls.defaultMode: 0444 by default, because the pods set no
    # fsGroup and each image's non-root user must read the root-owned files.
    defaultMode: {{ include "otel-collector.secretMode" .ctx }}
{{- end }}

{{/*
otel-collector.certificateSyncWave — the Argo CD sync-wave of every collector
Certificate (the server one and each component's client one). elitea-vector
is in wave -5 and mounts its client Secret, and Argo CD waits for a wave to be
healthy before the next, so a Certificate in a later wave deadlocks the sync
(#3842). -5 is the earliest wave of any workload that mounts one of them, and
it is after the internal CA issuers (-15). The collector's Deployment and the
other components, in wave 0 or later, simply find the Secrets ready.
deploy/helm/tests/render-sync-waves.sh holds the rule.
*/}}
{{- define "otel-collector.certificateSyncWave" -}}
argocd.argoproj.io/sync-wave: "-5"
{{- end }}

{{/*
elitea.otelClientCertificate — one exporting component's client Certificate,
from the INTERNAL issuer (certManager.issuers.internal, or
otelCollector.mtls.issuerRef), the CA the collector's server certificate also
comes from, so the collector verifies the client against its own ca.crt.
Pass (dict "ctx" $ "component" "<valuesKey>").
*/}}
{{- define "elitea.otelClientCertificate" -}}
{{- $m := .ctx.Values.otelCollector.mtls -}}
{{- $name := include "elitea.otelClientSecretName" . -}}
{{- $suffix := get (include "elitea.otelClientComponents" .ctx | fromJson) .component | default (kebabcase .component) -}}
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: {{ $name }}
  labels:
    {{- include "otel-collector.labels" .ctx | nindent 4 }}
    app.kubernetes.io/component: otel-client
  annotations:
    {{- include "otel-collector.certificateSyncWave" .ctx | nindent 4 }}
spec:
  secretName: {{ $name }}
  duration: {{ $m.duration | default "2160h" }}
  renewBefore: {{ $m.renewBefore | default "720h" }}
  isCA: false
  usages:
    - client auth
  commonName: {{ printf "elitea-%s" $suffix }}
  privateKey:
    algorithm: ECDSA
    size: 256
    rotationPolicy: Always
  issuerRef:
    {{- include "elitea.issuerRef" (dict "ctx" .ctx "ref" $m.issuerRef "ca" "internal") | nindent 4 }}
    group: cert-manager.io
{{- end }}

{{/*
otel-collector.grpcTls — the receiver's TLS block: the server pair, and the
CA a client certificate must chain to. client_ca_file makes the certificate
REQUIRED: the collector refuses a handshake without one. reload_interval
re-reads the server pair, so a renewed server certificate needs no restart.

No client_ca_file_reload: in collector 0.114 it served the handshake from a
per-connection TLS config without the gRPC ALPN protocol, and every gRPC
client then refused the handshake ("missing selected ALPN property"); 0.158
reworked that reload, but it is not re-proved here. The
client CA (the internal issuer's, 5 years) is read at start; a new CA rolls
the collector.
*/}}
{{- define "otel-collector.grpcTls" -}}
{{- $p := include "otel-collector.tlsMountPath" . -}}
cert_file: {{ printf "%s/tls.crt" $p }}
key_file: {{ printf "%s/tls.key" $p }}
client_ca_file: {{ printf "%s/ca.crt" $p }}
reload_interval: {{ dig "mtls" "reloadInterval" "1h" .Values.otelCollector }}
min_version: "1.3"
{{- end }}

{{/*
otel-collector.config — the collector config the ConfigMap carries. Off: the
source config (otel-collector.sourceConfig, _pipelines.tpl: the operator's
otelCollector.config string byte for byte when set, else the config generated
from otelCollector.exporters). On: the same document with the TLS block set
on receivers.otlp.protocols.grpc. The HTTP receiver
stays plain: only elitea-main's browser-trace relay uses it (it forwards what
a signed-in browser posted; no service exports there), and the NetworkPolicy
admits that port from elitea-main alone.
*/}}
{{- define "otel-collector.config" -}}
{{- if include "elitea.otelMtls" . -}}
{{- $cfg := include "otel-collector.sourceConfig" . | fromYaml -}}
{{- if hasKey $cfg "Error" -}}
{{- fail (printf "otelCollector.config is not valid YAML: %s" (get $cfg "Error")) -}}
{{- end -}}
{{- $grpc := dig "receivers" "otlp" "protocols" "grpc" "" $cfg -}}
{{- if not (kindIs "map" $grpc) -}}
{{- fail "otelCollector.mtls.enabled needs receivers.otlp.protocols.grpc in otelCollector.config as a map (e.g. {endpoint: 0.0.0.0:4317}): the client certificate is required on the gRPC receiver." -}}
{{- end -}}
{{- if hasKey $grpc "tls" -}}
{{- fail "otelCollector.config sets receivers.otlp.protocols.grpc.tls, and otelCollector.mtls.enabled renders that block itself. Remove it from otelCollector.config." -}}
{{- end -}}
{{- $_ := set $grpc "tls" (include "otel-collector.grpcTls" . | fromYaml) -}}
{{- toYaml $cfg -}}
{{- else -}}
{{- include "otel-collector.sourceConfig" . -}}
{{- end -}}
{{- end }}

{{/*
otel-collector.requireCertManager — fails the render while mTLS is on and
the cluster serves no cert-manager API: every Certificate here would be an
object nothing acts on, and the collector would never start. It fires for
otelCollector.mtls.enabled=true (the default) only: "auto" stays off
without the API (elitea.otelMtlsAutoReady).
*/}}
{{- define "otel-collector.requireCertManager" -}}
{{- if not (.Capabilities.APIVersions.Has "cert-manager.io/v1") -}}
{{- fail "otelCollector.mtls.enabled needs cert-manager: the cluster serves no cert-manager.io/v1 API. Install cert-manager, then set certManager.issuers.create=true so the chart creates the internal CA issuer (or create the issuer certManager.issuers.internal.name yourself, or name one in otelCollector.mtls.issuerRef), or set otelCollector.mtls.enabled to false (plaintext, the rollback) or \"auto\" (plaintext while cert-manager is missing). Rendering without a cluster (helm template): pass --api-versions cert-manager.io/v1." -}}
{{- end -}}
{{- end }}
