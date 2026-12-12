{{/*
  Operator export sinks (ADR-0058 E4.1a, #2388): main.auditExport.sinks[].

  The list is rendered, WITHOUT any secret value, to the file sinks.json of
  the ConfigMap <fullname>-audit-export-sinks, mounted into elitea-main and
  named by ELITEA_AUDIT_EXPORT_SINKS_FILE. Secrets stay in the Secret of
  main.auditExport.secretName: an entry names a FILE of it (keysFile,
  headersFile, hecTokenFile, clientSecretFile, clientKeyFile), and elitea-main reads that file from
  main.auditExport.mountPath. An empty list renders no file, no variable and
  no volume.

  The render refuses what can be refused without the code: a key outside
  the documented set, a missing name or type, a name that is not a sink
  name or that the two environment sinks or the dead-letter label use, a
  name given twice, a secret file name with a directory, and a list that
  names a secret file without main.auditExport.secretName, and a
  splunk_hec entry without options.ack (required or off, no default:
  ADR-0058 E4.7). elitea-main
  checks the rest (types, formats, framings, URLs, the secret files
  themselves) at start and refuses to start, naming the entry.
*/}}

{{- define "elitea-main.auditExportSinks" -}}
{{- $export := .Values.main.auditExport | default dict -}}
{{- $sinks := $export.sinks | default list -}}
{{- if not (kindIs "slice" $sinks) -}}
{{- fail "main.auditExport.sinks must be a list of sink entries" -}}
{{- end -}}
{{- $allowed := list "name" "type" "url" "endpoint" "format" "framing" "maxBatchBytes" "authMode" "identityMode" "signalsEnabled" "options" "keysFile" "headersFile" "hecTokenFile" "clientSecretFile" "clientKeyFile" "filter" "contentLevel" -}}
{{- $filterKeys := list "sources" "minSeverity" "categories" "projects" "types" -}}
{{- $reserved := list "otlp" "webhook" "decode" -}}
{{- $seen := dict -}}
{{- $out := list -}}
{{- range $i, $entry := $sinks -}}
{{- $at := printf "main.auditExport.sinks[%d]" $i -}}
{{- if not (kindIs "map" $entry) -}}
{{- fail (printf "%s must be a map" $at) -}}
{{- end -}}
{{- range $key, $_ := $entry -}}
{{- if not (has $key $allowed) -}}
{{- fail (printf "%s has the key %q, which is not a sink key (%s). Secret values never go here: name a file of main.auditExport.secretName with keysFile, headersFile, hecTokenFile, clientSecretFile or clientKeyFile." $at $key (join ", " $allowed)) -}}
{{- end -}}
{{- end -}}
{{- $name := ($entry.name | default "") | toString -}}
{{- if not (regexMatch "^[a-z0-9_]{1,64}$" $name) -}}
{{- fail (printf "%s: name must be 1 to 64 lower-case letters, digits or '_'" $at) -}}
{{- end -}}
{{- if has $name $reserved -}}
{{- fail (printf "%s: the name %q is reserved (otlp and webhook are the sinks of the ELITEA_AUDIT_EXPORT_* variables, decode labels dead letters)" $at $name) -}}
{{- end -}}
{{- if hasKey $seen $name -}}
{{- fail (printf "%s: the name %q is also used by main.auditExport.sinks[%v]" $at $name (get $seen $name)) -}}
{{- end -}}
{{- $_ := set $seen $name $i -}}
{{- if not $entry.type -}}
{{- fail (printf "%s (%s): type is required" $at $name) -}}
{{- end -}}
{{- range $fileKey := list "keysFile" "headersFile" "hecTokenFile" "clientSecretFile" "clientKeyFile" -}}
{{- with (get $entry $fileKey) -}}
{{- if not (regexMatch "^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$" (toString .)) -}}
{{- fail (printf "%s (%s): %s must be a file name of the Secret main.auditExport.secretName, without a directory" $at $name $fileKey) -}}
{{- end -}}
{{- if not $export.secretName -}}
{{- fail (printf "%s (%s): %s names a file of main.auditExport.secretName, which is not set" $at $name $fileKey) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if eq (($entry.format | default "") | toString) "splunk_hec" -}}
{{- $ack := (dig "ack" "" ($entry.options | default dict)) | toString -}}
{{- if not (has $ack (list "required" "off")) -}}
{{- fail (printf "%s (%s): a splunk_hec sink needs options.ack: required (Splunk Enterprise, the cursor moves on the indexer acknowledgement) or off (Splunk Cloud Platform, the cursor moves on HTTP 200); it has no default" $at $name) -}}
{{- end -}}
{{- end -}}
{{- if hasKey $entry "filter" -}}
{{- if not (kindIs "map" $entry.filter) -}}
{{- fail (printf "%s (%s): filter must be a map of %s" $at $name (join ", " $filterKeys)) -}}
{{- end -}}
{{- range $key, $_ := $entry.filter -}}
{{- if not (has $key $filterKeys) -}}
{{- fail (printf "%s (%s): filter has the key %q, which is not a filter key (%s)" $at $name $key (join ", " $filterKeys)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $out = append $out $entry -}}
{{- end -}}
{{- if $out -}}
{{- dict "secretsDir" (ternary $export.mountPath "" (not (empty $export.secretName))) "sinks" $out | toJson -}}
{{- end -}}
{{- end -}}

{{/* The directory the sinks file is mounted in. */}}
{{- define "elitea-main.auditExportSinksDir" -}}
/etc/elitea/audit-export-sinks
{{- end -}}
