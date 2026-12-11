{{/*
The collector's pipelines (ADR-0058 §11, E8.15).

otel-collector.generatedConfig renders the collector config from values
when otelCollector.config is empty (the default):

  receivers   otlp (gRPC 4317, HTTP 4318)
  processors  memory_limiter first, then batch (otelCollector.memoryLimiter)
  exporters   one per otelCollector.exporters entry: otlp_grpc/<name> (gRPC)
              or otlp_http/<name> (HTTP), the type names since collector
              0.144 (otlp and otlphttp are deprecated aliases there); nop
              when the traces pipeline has none
  pipelines   traces always; metrics and logs only while an exporter lists
              that signal

Why traces always and the other two only with an exporter: every service
exports spans to this collector, so the traces pipeline must accept them
(to nop when nothing is configured: spans are best-effort). No first-party
sender uses metrics or logs, and a logs sender that must not lose a record
(the audit export's OTLP sink) acknowledges its source only after the
collector accepted: a logs pipeline into nop would accept and drop it. With
no logs exporter the collector refuses the signal and the sender keeps the
record.

The debug exporter is in no default pipeline: it writes every record in
detail to the collector log. otelCollector.debug.enabled adds it to the
traces pipeline for troubleshooting only.

Header values come from Secrets (otel-collector.headerEnv): the config holds
${env:NAME}, the Deployment sets NAME from the Secret, and the value is never
in the ConfigMap.

The TLS fragment of the receiver is otel-collector.grpcTls (_tls.tpl); this
file never touches it.
*/}}

{{/* The signals a pipeline can carry. */}}
{{- define "otel-collector.signals" -}}traces,metrics,logs{{- end }}

{{/*
otel-collector.headerEnvName — the env var that carries one header value.
Pass (dict "exporter" <name> "index" <int>).
*/}}
{{- define "otel-collector.headerEnvName" -}}
{{- printf "OTELCOL_HEADER_%s_%d" (.exporter | upper | replace "-" "_") (int .index) -}}
{{- end }}

{{/*
otel-collector.validateHeaders — fails the render on a malformed header list
of one exporter. Pass (dict "exporter" <name> "headers" <list>). Every header
needs name, secretName and secretKey, never an inline value, and a name
appears once per exporter (compared case-insensitively, as on the wire).
Both the generated config and the env items (otel-collector.headerEnv) call
it, so the rule holds with an operator's own otelCollector.config too.
*/}}
{{- define "otel-collector.validateHeaders" -}}
{{- $name := .exporter -}}
{{- $list := .headers | default list -}}
{{- if not (kindIs "slice" $list) -}}
{{- fail (printf "otelCollector.exporters.%s.headers must be a list of {name, secretName, secretKey}" $name) -}}
{{- end -}}
{{- $seen := dict -}}
{{- range $i, $h := $list -}}
{{- if not (and (kindIs "map" $h) $h.name $h.secretName $h.secretKey) -}}
{{- fail (printf "otelCollector.exporters.%s.headers[%d] needs name, secretName and secretKey: header values come from a Secret, never from values" $name $i) -}}
{{- end -}}
{{- if hasKey $h "value" -}}
{{- fail (printf "otelCollector.exporters.%s.headers[%d] sets value: put it in a Secret and name it with secretName and secretKey, so it never lands in the ConfigMap" $name $i) -}}
{{- end -}}
{{- $key := $h.name | toString | lower -}}
{{- if hasKey $seen $key -}}
{{- fail (printf "otelCollector.exporters.%s.headers[%d] repeats the header %q (names compare case-insensitively): set each header once" $name $i ($h.name | toString)) -}}
{{- end -}}
{{- $_ := set $seen $key true -}}
{{- end -}}
{{- end }}

{{/*
otel-collector.exporters — the validated exporters, as JSON
{"<id>": {config}, ...} plus "_signals": {"traces": [ids], ...}. Every
value error fails the render with the key to fix.
*/}}
{{- define "otel-collector.exporters" -}}
{{- $c := .Values.otelCollector -}}
{{- $all := $c.exporters | default dict -}}
{{- if not (kindIs "map" $all) -}}
{{- fail "otelCollector.exporters must be a map of named exporters, e.g. {tempo: {endpoint: tempo:4317, signals: [traces]}}" -}}
{{- end -}}
{{- $signals := splitList "," (include "otel-collector.signals" .) -}}
{{- $out := dict -}}
{{- $bySignal := dict "traces" (list) "metrics" (list) "logs" (list) -}}
{{- range $name := keys $all | sortAlpha -}}
{{- $e := get $all $name | default dict -}}
{{- if not (regexMatch "^[a-z0-9][a-z0-9-]{0,40}$" $name) -}}
{{- fail (printf "otelCollector.exporters.%s: the name must be lowercase letters, digits and '-' (at most 41)" $name) -}}
{{- end -}}
{{- if not $e.endpoint -}}
{{- fail (printf "otelCollector.exporters.%s.endpoint is required (host:port for grpc, a URL for http)" $name) -}}
{{- end -}}
{{- $protocol := $e.protocol | default "grpc" -}}
{{- $type := "" -}}
{{- if eq $protocol "grpc" -}}{{- $type = "otlp_grpc" -}}
{{- else if eq $protocol "http" -}}{{- $type = "otlp_http" -}}
{{- else -}}
{{- fail (printf "otelCollector.exporters.%s.protocol is %q: use grpc or http" $name $protocol) -}}
{{- end -}}
{{- $id := printf "%s/%s" $type $name -}}
{{- $cfg := dict "endpoint" ($e.endpoint | toString) -}}
{{- $headers := dict -}}
{{- include "otel-collector.validateHeaders" (dict "exporter" $name "headers" $e.headers) -}}
{{- range $i, $h := $e.headers | default list -}}
{{- $_ := set $headers $h.name (printf "${env:%s}" (include "otel-collector.headerEnvName" (dict "exporter" $name "index" $i))) -}}
{{- end -}}
{{- if $headers -}}{{- $_ := set $cfg "headers" $headers -}}{{- end -}}
{{- with $e.tls -}}
{{- $fields := dict "insecure" "insecure" "insecureSkipVerify" "insecure_skip_verify" "caFile" "ca_file" "certFile" "cert_file" "keyFile" "key_file" "serverNameOverride" "server_name_override" -}}
{{- $tls := dict -}}
{{- range $key := keys . | sortAlpha -}}
{{- if not (hasKey $fields $key) -}}
{{- fail (printf "otelCollector.exporters.%s.tls.%s is not a TLS option: use insecure, insecureSkipVerify, caFile, certFile, keyFile or serverNameOverride" $name $key) -}}
{{- end -}}
{{- $_ := set $tls (get $fields $key) (get $e.tls $key) -}}
{{- end -}}
{{- if $tls -}}{{- $_ := set $cfg "tls" $tls -}}{{- end -}}
{{- end -}}
{{- /* Any other exporter setting (compression, sending_queue, retry_on_failure,
       timeout), as the collector spells it. The keys above win. */ -}}
{{- with $e.settings -}}{{- $cfg = merge $cfg (deepCopy .) -}}{{- end -}}
{{- $listed := $e.signals | default list -}}
{{- if not (kindIs "slice" $listed) -}}
{{- fail (printf "otelCollector.exporters.%s.signals must be a list, e.g. [traces]" $name) -}}
{{- end -}}
{{- if not $listed -}}
{{- fail (printf "otelCollector.exporters.%s.signals is empty: list the signals it receives, any of traces, metrics, logs" $name) -}}
{{- end -}}
{{- range $s := $listed -}}
{{- if not (has $s $signals) -}}
{{- fail (printf "otelCollector.exporters.%s.signals has %q: use traces, metrics or logs" $name $s) -}}
{{- end -}}
{{- $_ := set $bySignal $s (append (get $bySignal $s) $id | uniq) -}}
{{- end -}}
{{- $_ := set $out $id $cfg -}}
{{- end -}}
{{- $_ := set $out "_signals" $bySignal -}}
{{- $out | toJson -}}
{{- end }}

{{/*
otel-collector.generatedConfig — the collector config rendered from values.
toYaml sorts the keys, so two renders are byte-identical.
*/}}
{{- define "otel-collector.generatedConfig" -}}
{{- $c := .Values.otelCollector -}}
{{- $parsed := include "otel-collector.exporters" . | fromJson -}}
{{- $bySignal := get $parsed "_signals" -}}
{{- $exporters := omit $parsed "_signals" -}}
{{- $ml := $c.memoryLimiter | default dict -}}
{{- $processors := dict
      "memory_limiter" (dict
        "check_interval" ($ml.checkInterval | default "1s")
        "limit_percentage" (int ($ml.limitPercentage | default 80))
        "spike_limit_percentage" (int ($ml.spikeLimitPercentage | default 25)))
      "batch" dict -}}
{{- $order := list "memory_limiter" "batch" -}}
{{- $pipelines := dict -}}
{{- $traces := get $bySignal "traces" -}}
{{- if (dig "debug" "enabled" false $c) -}}
{{- $_ := set $exporters "debug" (dict "verbosity" (dig "debug" "verbosity" "detailed" $c)) -}}
{{- $traces = append $traces "debug" -}}
{{- end -}}
{{- if not $traces -}}
{{- $_ := set $exporters "nop" dict -}}
{{- $traces = list "nop" -}}
{{- end -}}
{{- $_ := set $pipelines "traces" (dict "receivers" (list "otlp") "processors" $order "exporters" $traces) -}}
{{- range $s := list "metrics" "logs" -}}
{{- with get $bySignal $s -}}
{{- $_ := set $pipelines $s (dict "receivers" (list "otlp") "processors" $order "exporters" .) -}}
{{- end -}}
{{- end -}}
{{- $config := dict
      "receivers" (dict "otlp" (dict "protocols" (dict
        "grpc" (dict "endpoint" "0.0.0.0:4317")
        "http" (dict "endpoint" "0.0.0.0:4318"))))
      "processors" $processors
      "exporters" $exporters
      "service" (dict "pipelines" $pipelines) -}}
{{- toYaml $config -}}
{{- end }}

{{/*
otel-collector.sourceConfig — the config before the TLS fragment: the
operator's otelCollector.config when set (it replaces the generated one
entirely), else the generated one.
*/}}
{{- define "otel-collector.sourceConfig" -}}
{{- if .Values.otelCollector.config -}}
{{- .Values.otelCollector.config -}}
{{- else -}}
{{- include "otel-collector.generatedConfig" . -}}
{{- end -}}
{{- end }}

{{/*
otel-collector.headerEnv — the collector container's env items, one per
exporter header, each from its Secret key. Rendered whatever the config
source, so an operator's own otelCollector.config may reference the same
${env:OTELCOL_HEADER_<EXPORTER>_<INDEX>} names; the header rules
(otel-collector.validateHeaders) apply either way.
*/}}
{{- define "otel-collector.headerEnv" -}}
{{- $all := .Values.otelCollector.exporters | default dict -}}
{{- if not (kindIs "map" $all) -}}
{{- fail "otelCollector.exporters must be a map of named exporters, e.g. {tempo: {endpoint: tempo:4317, signals: [traces]}}" -}}
{{- end -}}
{{- range $name := keys $all | sortAlpha -}}
{{- $e := get $all $name | default dict -}}
{{- include "otel-collector.validateHeaders" (dict "exporter" $name "headers" $e.headers) -}}
{{- range $i, $h := $e.headers | default list }}
- name: {{ include "otel-collector.headerEnvName" (dict "exporter" $name "index" $i) }}
  valueFrom:
    secretKeyRef:
      name: {{ $h.secretName | quote }}
      key: {{ $h.secretKey | quote }}
{{- end -}}
{{- end -}}
{{- end }}
