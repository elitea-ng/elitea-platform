{{/* "true" while the sandbox supervisor reports its security signals to
elitea-main's SecuritySignalService (ADR-0058 E3.8, #2380): the Kubernetes
supervisor runs, sandboxKubernetes.supervisor.signalReport.enabled is on and
elitea-main serves its platform listener (main.runtime.enabled). */}}
{{- define "elitea-sandbox-supervisor.signalReportEnabled" -}}
{{- $s := .Values.sandboxKubernetes | default dict -}}
{{- $sup := $s.supervisor | default dict -}}
{{- $r := $sup.signalReport | default dict -}}
{{- if and $s.enabled $sup.enabled $r.enabled .Values.main.runtime.enabled -}}true{{- end -}}
{{- end }}

{{/* The supervisor's report identity on ELITEA_SECURITY_SIGNAL_CLIENTS. */}}
{{- define "elitea-sandbox-supervisor.signalReportIdentity" -}}
{{- printf "dns:%s" (lower .Values.sandboxKubernetes.supervisor.signalReport.clientDnsName) -}}
{{- end }}

{{/* host:port of elitea-main's platform listener. */}}
{{- define "elitea-sandbox-supervisor.signalReportTarget" -}}
{{- $r := .Values.sandboxKubernetes.supervisor.signalReport -}}
{{- if $r.target -}}
{{- $r.target -}}
{{- else -}}
{{- printf "%s:%s" (include "elitea-main.fullname" .) (include "elitea-main.runtimePort" .Values.main.runtime.listeners.platformAddress) -}}
{{- end -}}
{{- end }}

{{/* The SAN of elitea-main's platform-server certificate. */}}
{{- define "elitea-sandbox-supervisor.signalReportServerName" -}}
{{- default (include "elitea-sandbox-supervisor.signalReportTarget" . | splitList ":" | first) .Values.sandboxKubernetes.supervisor.signalReport.serverName -}}
{{- end }}
