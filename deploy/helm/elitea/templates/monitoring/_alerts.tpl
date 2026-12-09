{{/* Number helpers of the availability and latency alerts
     (availability-alerts.yaml, ADR-0058 E8.17 #2455). A value is checked as
     a number, not by its %v text: Go writes 1000000 as 1e+06 and 0.00001 as
     1e-05, which a pattern over the text refuses and PromQL reads only by
     luck. */}}

{{/* "true" when the value is a number (a YAML number, or an integer of
     --set). */}}
{{- define "elitea.alerts.isNumber" -}}
{{- if or (kindIs "float64" .) (kindIs "int64" .) (kindIs "int" .) -}}true{{- end -}}
{{- end -}}

{{/* "true" when the value is a number above 0 and below 1. */}}
{{- define "elitea.alerts.fraction" -}}
{{- if and (include "elitea.alerts.isNumber" .) (gt (float64 .) 0.0) (lt (float64 .) 1.0) -}}true{{- end -}}
{{- end -}}

{{/* "true" when the value is a number above 0. */}}
{{- define "elitea.alerts.positive" -}}
{{- if and (include "elitea.alerts.isNumber" .) (gt (float64 .) 0.0) -}}true{{- end -}}
{{- end -}}

{{/* The value in decimal notation, for a PromQL expression or an alert
     text: 1e+06 renders 1000000, 1e-05 renders 0.00001. Other values render
     as they are. */}}
{{- define "elitea.alerts.number" -}}
{{- $s := toString . -}}
{{- if and (include "elitea.alerts.isNumber" .) (contains "e" $s) -}}
{{- $s = regexReplaceAll "\\.?0+$" (printf "%.12f" (float64 .)) "" -}}
{{- end -}}
{{- $s -}}
{{- end -}}
