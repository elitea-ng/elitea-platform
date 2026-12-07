{{/*
OTLP over gRPC with mTLS to the bundled collector (ADR-0058 §11, E8.6b1).

otelCollector.mtls.enabled (true by default since E8.6b3) turns it on once
the cluster serves the cert-manager.io/v1 API and the chart has an issuer
for the certificates: certManager.issuers.create (the chart creates the
internal CA) or otelCollector.mtls.issuerRef.name (an issuer that exists).
Without them, mTLS stays off and NOTES.txt says how to turn it on. Every helper here renders NOTHING while it is off, so such a
render is exactly what the chart rendered before
(deploy/helm/tests/render-otel-collector-mtls.sh holds that with goldens).
The TLS fragment lives in this file, not in the collector's config string, so
a change to the pipelines (values.yaml otelCollector.config) never touches it.
*/}}

{{/* "true" while the bundled collector runs and requires a client certificate. */}}
{{- define "elitea.otelMtls" -}}
{{- $c := .Values.otelCollector | default dict -}}
{{- if and $c.enabled (dig "mtls" "enabled" false $c) (include "elitea.otelMtlsIssuer" .) -}}true{{- end -}}
{{- end }}

{{/*
"true" while the certificates can be issued: the cluster serves the
cert-manager.io/v1 API, and the chart creates the internal CA
(certManager.issuers.create) or the operator names an existing issuer
(otelCollector.mtls.issuerRef.name). The guard of the E8.6b3 default flip:
an install without them keeps plaintext telemetry rather than pods waiting
on client certificate Secrets nothing signs. `helm template` without a
cluster passes --api-versions cert-manager.io/v1 to render mTLS.
*/}}
{{- define "elitea.otelMtlsIssuer" -}}
{{- $c := .Values.otelCollector | default dict -}}
{{- $issuer := or (dig "issuers" "create" false (.Values.certManager | default dict)) (dig "mtls" "issuerRef" "name" "" $c) -}}
{{- if and $issuer (.Capabilities.APIVersions.Has "cert-manager.io/v1") -}}true{{- end -}}
{{- end }}

{{/* "true" while mTLS is asked for (the default) but held off by that guard: NOTES.txt explains. */}}
{{- define "elitea.otelMtlsHeld" -}}
{{- $c := .Values.otelCollector | default dict -}}
{{- if and $c.enabled (dig "mtls" "enabled" false $c) (not (include "elitea.otelMtlsIssuer" .)) -}}true{{- end -}}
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
- name: otel-client-tls
  mountPath: {{ include "elitea.otelClientMountPath" .ctx }}
  readOnly: true
{{- end }}

{{/* The file mode of the mounted certificate Secrets (otelCollector.mtls.defaultMode). */}}
{{- define "otel-collector.secretMode" -}}
{{- $mode := dig "mtls" "defaultMode" 292 .Values.otelCollector -}}
{{- include "elitea.integer" (dict "field" "otelCollector.mtls.defaultMode" "value" $mode "min" 256 "max" 292) -}}
{{- end }}

{{- define "elitea.otelClientVolume" -}}
- name: otel-client-tls
  secret:
    secretName: {{ include "elitea.otelClientSecretName" . }}
    # otelCollector.mtls.defaultMode: 0444 by default, because the pods set no
    # fsGroup and each image's non-root user must read the root-owned files.
    defaultMode: {{ include "otel-collector.secretMode" .ctx }}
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

No client_ca_file_reload: in collector 0.114 it serves the handshake from a
per-connection TLS config without the gRPC ALPN protocol, and every gRPC
client then refuses the handshake ("missing selected ALPN property"). The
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
object nothing acts on, and the collector would never start. Since E8.6b3
elitea.otelMtls already requires the API (mTLS stays off without it), so
this is a backstop against a future change to that guard.
*/}}
{{- define "otel-collector.requireCertManager" -}}
{{- if not (.Capabilities.APIVersions.Has "cert-manager.io/v1") -}}
{{- fail "otelCollector.mtls.enabled needs cert-manager: the cluster serves no cert-manager.io/v1 API. Install cert-manager, then set certManager.issuers.create=true so the chart creates the internal CA issuer (or name an existing issuer in otelCollector.mtls.issuerRef.name), or set otelCollector.mtls.enabled=false for plaintext telemetry. Rendering without a cluster (helm template): pass --api-versions cert-manager.io/v1." -}}
{{- end -}}
{{- end }}
