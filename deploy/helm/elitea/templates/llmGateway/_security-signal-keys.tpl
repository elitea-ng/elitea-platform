{{/*
elitea-llm-gateway.securitySignalKeysEnv: the gateway's two security signal
key file variables (ADR-0058 E0.14d #2640), from main.securitySignals.keys,
so every key of the signal store sits in one map. By default they name the
files of the gateway key Secret mount (templates/securitySignals/_keys.tpl,
E0.14c #2639), which is optional: until the Secret exists the key is
missing, its feature is off and the gateway still starts. An
llmGateway.env entry of the same name is refused.
*/}}
{{- define "elitea-llm-gateway.securitySignalKeysEnv" -}}
{{- $k := ((.Values.main.securitySignals | default dict).keys | default dict) -}}
{{- $env := .Values.llmGateway.env | default dict -}}
{{- range $name := list "ELITEA_SECURITY_SIGNALS_CONTENT_DIGEST_KEY_FILE" "ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE" -}}
{{- if hasKey $env $name -}}
{{- fail (printf "llmGateway.env.%s is set by main.securitySignals.keys (ADR-0058 E0.10b): remove it from llmGateway.env and set the main.securitySignals.keys key instead." $name) -}}
{{- end -}}
{{- end }}
{{- $dir := include "elitea.signalKeys.gatewayMountPath" . }}
- name: ELITEA_SECURITY_SIGNALS_CONTENT_DIGEST_KEY_FILE
  value: {{ $k.gatewayContentDigestKeyFile | default (printf "%s/content-digest-key.json" $dir) | quote }}
- name: ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE
  value: {{ $k.gatewaySigningKeyFile | default (printf "%s/signing-key.json" $dir) | quote }}
{{- end }}
