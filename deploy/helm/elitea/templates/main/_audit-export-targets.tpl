{{/*
  The operator allowlist of export sink targets (ADR-0058 E4.2, #2389):
  main.auditExport.allowedTargets[].

  An administrator or project sink may send only to a target an entry of
  this list admits; operator sinks (main.auditExport.sinks[] and the
  ELITEA_AUDIT_EXPORT_* variables) are not subject to it. An entry names a
  tenant, not a vendor: a tenant-specific host with the ids that pin it, or a
  host shared by every tenant of a vendor together with the keyed
  fingerprints of the credentials the operator approved.

  The list is rendered to the file allowed-targets.json of the ConfigMap
  <fullname>-audit-export-targets, mounted into elitea-main and named by
  ELITEA_AUDIT_EXPORT_ALLOWED_TARGETS_FILE. An empty list renders no file,
  no variable and no volume: then only operator sinks exist.

  The render refuses a key outside the documented set, a host that is not a
  lower-case host name (or *. and one), a wildcard on a multi-tenant vendor
  domain, a Logs Ingestion host without both ids, a host on a multi-tenant
  vendor domain (other than Logs Ingestion) without credentialFingerprints,
  and a malformed fingerprint. elitea-main checks the same at start and refuses to start.

  $vendorSuffixes is the list of multi-tenant vendor domains. The same list
  is multiTenantVendorSuffixes in
  services/elitea-main/internal/auditexport/targetpolicy.go; the CI guard
  scripts/ci/check-audit-export-suffixes.mjs fails when the two differ.
*/}}

{{- define "elitea-main.auditExportTargets" -}}
{{- $export := .Values.main.auditExport | default dict -}}
{{- $targets := $export.allowedTargets | default list -}}
{{- if not (kindIs "slice" $targets) -}}
{{- fail "main.auditExport.allowedTargets must be a list of target entries" -}}
{{- end -}}
{{- $vendorSuffixes := list "splunkcloud.com" "datadoghq.com" "datadoghq.eu" "ingest.monitor.azure.com" "elastic-cloud.com" "chronicle.security" "googleapis.com" -}}
{{- $allowed := list "host" "dataCollectionRuleId" "entraTenantId" "credentialFingerprints" -}}
{{- $hostRe := "^(\\*\\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" -}}
{{- $out := list -}}
{{- range $i, $entry := $targets -}}
{{- if not (kindIs "map" $entry) -}}
{{- fail (printf "main.auditExport.allowedTargets[%d] must be a map" $i) -}}
{{- end -}}
{{- $host := ($entry.host | default "") | toString -}}
{{- $at := printf "main.auditExport.allowedTargets[%d] (%s)" $i $host -}}
{{- range $key, $_ := $entry -}}
{{- if not (has $key $allowed) -}}
{{- fail (printf "%s has the key %q, which is not a target key (%s)" $at $key (join ", " $allowed)) -}}
{{- end -}}
{{- end -}}
{{- if or (gt (len $host) 253) (not (regexMatch $hostRe $host)) -}}
{{- fail (printf "%s: host must be a lower-case host name or *. and a host name, without a scheme, port or path" $at) -}}
{{- end -}}
{{- $bare := trimPrefix "*." $host -}}
{{- if hasPrefix "*." $host -}}
{{- range $suffix := $vendorSuffixes -}}
{{- if or (eq $bare $suffix) (hasSuffix (printf ".%s" $suffix) $bare) -}}
{{- fail (printf "%s: a wildcard on the multi-tenant vendor domain %s admits every tenant of that vendor; name the tenant's own host (and pin its ids or credential fingerprints)" $at $suffix) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $rule := ($entry.dataCollectionRuleId | default "") | toString -}}
{{- $tenant := ($entry.entraTenantId | default "") | toString -}}
{{- if or (eq $bare "ingest.monitor.azure.com") (hasSuffix ".ingest.monitor.azure.com" $bare) -}}
{{- if or (not $rule) (not $tenant) -}}
{{- fail (printf "%s: a Logs Ingestion API host needs both dataCollectionRuleId and entraTenantId, the ids that pin the tenant" $at) -}}
{{- end -}}
{{- end -}}
{{- $fps := $entry.credentialFingerprints | default list -}}
{{- if not (kindIs "slice" $fps) -}}
{{- fail (printf "%s: credentialFingerprints must be a list" $at) -}}
{{- end -}}
{{- $logsIngestion := or (eq $bare "ingest.monitor.azure.com") (hasSuffix ".ingest.monitor.azure.com" $bare) -}}
{{- if and (not (hasPrefix "*." $host)) (not $logsIngestion) (not $fps) -}}
{{- range $suffix := $vendorSuffixes -}}
{{- if or (eq $bare $suffix) (hasSuffix (printf ".%s" $suffix) $bare) -}}
{{- fail (printf "%s: a host on the multi-tenant vendor domain %s needs credentialFingerprints (elitea-main audit-export fingerprint), which pin the tenant" $at $suffix) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $fp := $fps -}}
{{- if not (regexMatch "^[A-Za-z0-9._-]{1,64}:[0-9a-f]{64}$" (toString $fp)) -}}
{{- fail (printf "%s: a credential fingerprint must be <key id>:<64 hex digits>, the output of elitea-main audit-export fingerprint" $at) -}}
{{- end -}}
{{- end -}}
{{- $item := dict "host" $host -}}
{{- with $rule }}{{- $_ := set $item "dataCollectionRuleId" . -}}{{- end -}}
{{- with $tenant }}{{- $_ := set $item "entraTenantId" . -}}{{- end -}}
{{- if $fps }}{{- $_ := set $item "credentialFingerprints" $fps -}}{{- end -}}
{{- $out = append $out $item -}}
{{- end -}}
{{- if $out -}}
{{- dict "targets" $out | toJson -}}
{{- end -}}
{{- end -}}

{{/* The directory the allowed targets file is mounted in. */}}
{{- define "elitea-main.auditExportTargetsDir" -}}
/etc/elitea/audit-export-targets
{{- end -}}
