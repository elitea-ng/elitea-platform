{{/*
elitea-main.securitySignalsEnv: the ELITEA_SECURITY_SIGNALS_* lines of
elitea-main's ConfigMap, one per key of main.securitySignals (ADR-0058
decision 8, E0.10b #2635). values.schema.json holds the bounds and
elitea-main refuses to start on a value outside them
(internal/securitysignal/config.go, ConfigFromEnv). Every line is always
rendered, so the ConfigMap states the effective value of every key and the
start-up digest of E0.15 (#2561, #2641) covers one map.

Durations are whole units in the chart (ledgerDelayHours,
sweepIntervalSeconds, intervalSeconds, graceSeconds) so the schema can bound
them; they are rendered as Go durations ("48h", "300s"). ledgerDelayHours 0
(the default) renders empty: automatic, the longest rule window and at
least 24 hours.

The key file variables point into the key Secret mounts
(templates/securitySignals/_keys.tpl, E0.14c #2639) unless a path override
in main.securitySignals.keys is set. exportEnabled is the whole-feature gate
of the signal stream on the audit export (E0.8a/E0.8b), default true since
E0.9b (#2634). securityContact is the out-of-band security contact mailed on
every floor-type signal (E0.15b #2641), empty for none.

A main.env entry of the same name is refused: two writers of one variable
would leave the effective value to map order.
*/}}
{{- define "elitea-main.securitySignalsEnv" -}}
{{- $s := .Values.main.securitySignals | default dict -}}
{{- $a := $s.addressTruncation | default dict -}}
{{- $b := $s.buffer | default dict -}}
{{- $p := $s.preAuthAggregation | default dict -}}
{{- $r := $s.rowCaps | default dict -}}
{{- $w := $s.windowSweeper | default dict -}}
{{- $k := $s.keys | default dict -}}
{{- $ps := $s.projectSinks | default dict -}}
{{- $env := .Values.main.env | default dict -}}
{{- $mainDir := include "elitea.signalKeys.mainMountPath" . -}}
{{- $sinks := include "elitea.signalKeys.sinkNames" . -}}
{{- range $name := list "ELITEA_SECURITY_SIGNALS_ENABLED" "ELITEA_SECURITY_SIGNALS_ENABLED_CATEGORIES" "ELITEA_SECURITY_SIGNALS_NOTICE_SHOW_CONTROL_NAME" "ELITEA_SECURITY_SIGNALS_COALESCING_WINDOW_SECONDS" "ELITEA_SECURITY_SIGNALS_CONTENT_LEVEL_CEILING" "ELITEA_SECURITY_SIGNALS_DEFAULT_IDENTITY_MODE" "ELITEA_SECURITY_SIGNALS_ADDRESS_TRUNCATION" "ELITEA_SECURITY_SIGNALS_ADDRESS_LEDGER_DELAY" "ELITEA_SECURITY_SIGNALS_ADDRESS_SWEEP_INTERVAL" "ELITEA_SECURITY_SIGNALS_ADDRESS_SWEEP_BATCH" "ELITEA_SECURITY_SIGNALS_AUTHENTICATED_BUDGET" "ELITEA_SECURITY_SIGNALS_PREAUTH_BUDGET" "ELITEA_SECURITY_SIGNALS_PREAUTH_TABLE_SIZE" "ELITEA_SECURITY_SIGNALS_PREAUTH_PREFIX_KEYS" "ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_KEY" "ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_PREFIX" "ELITEA_SECURITY_SIGNALS_ROW_CAP_KEYS" "ELITEA_SECURITY_SIGNALS_WINDOW_SWEEP_INTERVAL" "ELITEA_SECURITY_SIGNALS_WINDOW_SWEEP_GRACE" "ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE" "ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE" "ELITEA_SECURITY_SIGNALS_GATEWAY_PUBLIC_KEYS_FILE" "ELITEA_SECURITY_SIGNALS_SINK_KEYS_DIR" "ELITEA_SECURITY_SIGNALS_SINK_NAMES" "ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT" "ELITEA_SECURITY_SIGNALS_PROJECT_SINKS_ENABLED" "ELITEA_SECURITY_SIGNALS_PROJECT_SINK_IDENTITY_CEILING" "ELITEA_SECURITY_SIGNALS_PROJECT_SINK_CONTENT_CEILING" -}}
{{- if hasKey $env $name -}}
{{- fail (printf "main.env.%s is set by main.securitySignals (ADR-0058 E0.10b): remove it from main.env and set the main.securitySignals key instead." $name) -}}
{{- end -}}
{{- end -}}
{{- $categories := $s.enabledCategories | default list -}}
{{- if and $categories (not (has "platform" $categories)) -}}
{{- fail "main.securitySignals.enabledCategories must include platform: it holds the floor types, which cannot be switched off (ADR-0058 decision 8)." -}}
{{- end }}
ELITEA_SECURITY_SIGNALS_ENABLED: {{ ternary "true" "false" (ne (toString $s.enabled) "false") | quote }}
ELITEA_SECURITY_SIGNALS_ENABLED_CATEGORIES: {{ join "," $categories | quote }}
ELITEA_SECURITY_SIGNALS_NOTICE_SHOW_CONTROL_NAME: {{ ternary "true" "false" (eq (toString $s.noticeShowControlName) "true") | quote }}
ELITEA_SECURITY_SIGNALS_COALESCING_WINDOW_SECONDS: {{ int ($s.coalescingWindowSeconds | default 60) | toString | quote }}
ELITEA_SECURITY_SIGNALS_CONTENT_LEVEL_CEILING: {{ $s.contentLevelCeiling | default "metadata" | quote }}
ELITEA_SECURITY_SIGNALS_DEFAULT_IDENTITY_MODE: {{ $s.defaultIdentityMode | default "identified" | quote }}
ELITEA_SECURITY_SIGNALS_ADDRESS_TRUNCATION: {{ $a.export | default "truncated" | quote }}
ELITEA_SECURITY_SIGNALS_PROJECT_SINKS_ENABLED: {{ ternary "true" "false" (eq (toString $ps.enabled) "true") | quote }}
ELITEA_SECURITY_SIGNALS_PROJECT_SINK_IDENTITY_CEILING: {{ $ps.identityCeiling | default "pseudonymous" | quote }}
ELITEA_SECURITY_SIGNALS_PROJECT_SINK_CONTENT_CEILING: {{ $ps.contentCeiling | default "metadata" | quote }}
ELITEA_SECURITY_SIGNALS_ADDRESS_LEDGER_DELAY: {{ ternary "" (printf "%dh" (int ($a.ledgerDelayHours | default 0))) (eq (int ($a.ledgerDelayHours | default 0)) 0) | quote }}
ELITEA_SECURITY_SIGNALS_ADDRESS_SWEEP_INTERVAL: {{ printf "%ds" (int ($a.sweepIntervalSeconds | default 300)) | quote }}
ELITEA_SECURITY_SIGNALS_ADDRESS_SWEEP_BATCH: {{ int ($a.sweepBatch | default 500) | toString | quote }}
ELITEA_SECURITY_SIGNALS_AUTHENTICATED_BUDGET: {{ int ($b.authenticatedBudget | default 4096) | toString | quote }}
ELITEA_SECURITY_SIGNALS_PREAUTH_BUDGET: {{ int ($b.preAuthBudget | default 1024) | toString | quote }}
ELITEA_SECURITY_SIGNALS_PREAUTH_TABLE_SIZE: {{ int ($p.tableSize | default 1024) | toString | quote }}
ELITEA_SECURITY_SIGNALS_PREAUTH_PREFIX_KEYS: {{ int ($p.prefixKeys | default 16) | toString | quote }}
ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_KEY: {{ int ($r.perKey | default 10) | toString | quote }}
ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_PREFIX: {{ int ($r.perPrefix | default 100) | toString | quote }}
ELITEA_SECURITY_SIGNALS_ROW_CAP_KEYS: {{ int ($r.trackedKeys | default 16384) | toString | quote }}
ELITEA_SECURITY_SIGNALS_WINDOW_SWEEP_INTERVAL: {{ printf "%ds" (int ($w.intervalSeconds | default 5)) | quote }}
ELITEA_SECURITY_SIGNALS_WINDOW_SWEEP_GRACE: {{ printf "%ds" (int (ternary 10 $w.graceSeconds (kindIs "invalid" $w.graceSeconds))) | quote }}
{{- /* The export gate, on unless set to false. A main.env entry of the same
       name (the way the #2335 upgrade note said to set it before this key
       existed) still wins and is rendered by the env map; this line is then
       left out, so the variable has one writer. exportEnabled: false beside
       a main.env entry that is not "false" is refused: the operator turned
       the export off and the old entry would keep it on. */}}
{{- if hasKey $env "ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED" }}
{{- if and (eq (toString $s.exportEnabled) "false") (ne (get $env "ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED" | toString) "false") }}
{{- fail "main.securitySignals.exportEnabled is false but main.env.ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED says otherwise: remove the main.env entry and keep main.securitySignals.exportEnabled (ADR-0058 E0.9b)." }}
{{- end }}
{{- else }}
ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED: {{ ternary "false" "true" (eq (toString $s.exportEnabled) "false") | quote }}
{{- end }}
ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT: {{ $s.securityContact | default "" | quote }}
ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE: {{ $k.hmacKeyFile | default (printf "%s/hmac-key.json" $mainDir) | quote }}
ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE: {{ $k.signingKeyFile | default (printf "%s/signing-key.json" $mainDir) | quote }}
ELITEA_SECURITY_SIGNALS_GATEWAY_PUBLIC_KEYS_FILE: {{ $k.gatewayPublicKeysFile | default (printf "%s/gateway-public-keys.json" $mainDir) | quote }}
ELITEA_SECURITY_SIGNALS_SINK_KEYS_DIR: {{ $k.sinkKeysDir | default (ternary (include "elitea.signalKeys.sinksMountPath" .) "" (ne $sinks "")) | quote }}
ELITEA_SECURITY_SIGNALS_SINK_NAMES: {{ $sinks | quote }}
{{- end }}
