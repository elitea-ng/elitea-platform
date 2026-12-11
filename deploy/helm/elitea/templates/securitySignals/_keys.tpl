{{/*
  The security signal key Secrets (ADR-0058 decision 7, E0.14c #2639): their
  names, the mount paths and the volumes of elitea-main and the LLM gateway.
  No template in this directory renders key material or reads the cluster
  at render time (deploy/helm/tests/render-security-signal-keys.sh asserts
  both): the keys
  are created in the cluster by the bootstrap Job (bootstrap-job.yaml), once.

  The Secret names are fixed, not derived from a fullname: a renamed release
  or fullnameOverride must never point the services at a new, empty Secret,
  because a new deployment HMAC key loses the joins with every stored signal.
*/}}

{{/* The values block main.securitySignals.keys, never nil. */}}
{{- define "elitea.signalKeys.values" -}}
{{- toYaml ((.Values.main.securitySignals | default dict).keys | default dict) -}}
{{- end }}

{{/* The main group's Secret: main.existingSecret, else the Job's. */}}
{{- define "elitea.signalKeys.mainSecret" -}}
{{- $k := include "elitea.signalKeys.values" . | fromYaml -}}
{{- dig "main" "existingSecret" "" $k | default "elitea-security-signal-keys" -}}
{{- end }}

{{/* The gateway group's Secret: gateway.existingSecret, else the Job's. */}}
{{- define "elitea.signalKeys.gatewaySecret" -}}
{{- $k := include "elitea.signalKeys.values" . | fromYaml -}}
{{- dig "gateway" "existingSecret" "" $k | default "elitea-security-signal-gateway-keys" -}}
{{- end }}

{{- define "elitea.signalKeys.sinkPrefix" -}}
{{- $k := include "elitea.signalKeys.values" . | fromYaml -}}
{{- dig "sinks" "secretPrefix" "" $k | default "elitea-security-signal-sink-" -}}
{{- end }}

{{- define "elitea.signalKeys.mainMountPath" -}}
{{- $k := include "elitea.signalKeys.values" . | fromYaml -}}
{{- dig "main" "mountPath" "" $k | default "/etc/elitea/security-signal-keys/main" -}}
{{- end }}

{{- define "elitea.signalKeys.gatewayMountPath" -}}
{{- $k := include "elitea.signalKeys.values" . | fromYaml -}}
{{- dig "gateway" "mountPath" "" $k | default "/etc/elitea/security-signal-keys/gateway" -}}
{{- end }}

{{- define "elitea.signalKeys.sinksMountPath" -}}
{{- $k := include "elitea.signalKeys.values" . | fromYaml -}}
{{- dig "sinks" "mountPath" "" $k | default "/etc/elitea/security-signal-keys/sinks" -}}
{{- end }}

{{/*
  The operator sink names, comma separated, trimmed, de-duplicated, in the
  order given. Each must be a DNS label (the rule of elitea-main's loader and
  of the bootstrap tool), so its Secret and file names are safe.
*/}}
{{- define "elitea.signalKeys.sinkNames" -}}
{{- $k := include "elitea.signalKeys.values" . | fromYaml -}}
{{- $names := list -}}
{{- range $raw := splitList "," (($k.sinkNames | default "") | toString) -}}
{{- $name := trim $raw -}}
{{- if and $name (not (has $name $names)) -}}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" $name) -}}
{{- fail (printf "main.securitySignals.keys.sinkNames holds %q, which is not a DNS label (lower-case letters, digits and '-', at most 63)." $name) -}}
{{- end -}}
{{- $names = append $names $name -}}
{{- end -}}
{{- end -}}
{{- join "," $names -}}
{{- end }}

{{/* elitea-main's key volume mounts. */}}
{{- define "elitea.signalKeys.mainVolumeMounts" -}}
- name: security-signal-keys
  mountPath: {{ include "elitea.signalKeys.mainMountPath" . }}
  readOnly: true
{{- if include "elitea.signalKeys.sinkNames" . }}
- name: security-signal-sink-keys
  mountPath: {{ include "elitea.signalKeys.sinksMountPath" . }}
  readOnly: true
{{- end }}
{{- end }}

{{/*
  elitea-main's key volumes. optional: true, so a pod starts before the Job
  ran (or where hooks are skipped) and the loaders report the key missing;
  the kubelet fills the files in once the Secret exists, and the loaders read
  them at their next reload. main.secretDefaultMode (0440): the files are
  root-owned and read through the pod's fsGroup (issue 3463).
*/}}
{{- define "elitea.signalKeys.mainVolumes" -}}
{{- $mode := include "elitea-main.secretMode" (dict "ctx" . "field" "main.secretDefaultMode" "value" .Values.main.secretDefaultMode) }}
- name: security-signal-keys
  secret:
    secretName: {{ include "elitea.signalKeys.mainSecret" . }}
    optional: true
    defaultMode: {{ $mode }}
{{- $sinks := include "elitea.signalKeys.sinkNames" . }}
{{- if $sinks }}
{{- $prefix := include "elitea.signalKeys.sinkPrefix" . }}
- name: security-signal-sink-keys
  projected:
    defaultMode: {{ $mode }}
    sources:
      {{- range $sink := splitList "," $sinks }}
      - secret:
          name: {{ printf "%s%s" $prefix $sink }}
          optional: true
          items:
            - key: {{ printf "%s.json" $sink }}
              path: {{ printf "%s.json" $sink }}
      {{- end }}
{{- end }}
{{- end }}

{{- define "elitea.signalKeys.gatewayVolumeMounts" -}}
- name: security-signal-keys
  mountPath: {{ include "elitea.signalKeys.gatewayMountPath" . }}
  readOnly: true
{{- end }}

{{- define "elitea.signalKeys.gatewayVolumes" -}}
- name: security-signal-keys
  secret:
    secretName: {{ include "elitea.signalKeys.gatewaySecret" . }}
    optional: true
    defaultMode: 0444
{{- end }}
