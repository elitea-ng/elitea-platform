{{/* "true" while the sandbox supervisor serves GET /metrics
(sandboxKubernetes.supervisor.metrics, ADR-0058 E8.19). */}}
{{- define "elitea-sandbox-supervisor.metricsEnabled" -}}
{{- if dig "supervisor" "metrics" "enabled" false .Values.sandboxKubernetes -}}true{{- end -}}
{{- end }}

{{/* The supervisor's metrics port, a TCP port number that no profile uses. */}}
{{- define "elitea-sandbox-supervisor.metricsPort" -}}
{{- $s := .Values.sandboxKubernetes -}}
{{- $port := include "elitea.integer" (dict "field" "sandboxKubernetes.supervisor.metrics.port" "value" (dig "supervisor" "metrics" "port" 9465 $s) "min" 1024 "max" 65535) -}}
{{- range $s.supervisor.profiles -}}
{{- if eq (toString .port) $port -}}{{- fail "sandboxKubernetes.supervisor.metrics.port must differ from every profile port" -}}{{- end -}}
{{- end -}}
{{- if and $s.workspaceRuns.enabled (eq (toString $s.workspaceRuns.profile.port) $port) -}}{{- fail "sandboxKubernetes.supervisor.metrics.port must differ from the workspace profile port" -}}{{- end -}}
{{- if and $s.browserSessions.enabled (eq (toString $s.browserSessions.profile.port) $port) -}}{{- fail "sandboxKubernetes.supervisor.metrics.port must differ from the browser profile port" -}}{{- end -}}
{{- $port -}}
{{- end }}
