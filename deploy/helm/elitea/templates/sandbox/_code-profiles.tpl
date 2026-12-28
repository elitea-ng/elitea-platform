{{- /*
Declarative Code execution and preparation supervisor profiles
(sandboxKubernetes.code), rendered into ConfigMap elitea-sandbox-code-profiles
and projected into /run/elitea-sandbox alongside the material Secret.
*/ -}}
{{- define "elitea-sandbox.codeProfiles" -}}
{{- $s := .Values.sandboxKubernetes -}}
{{- $c := $s.code | default dict -}}
{{- $out := list -}}
{{- if $c.enabled -}}
{{- if not $s.enabled }}{{ fail "sandboxKubernetes.code.enabled requires sandboxKubernetes.enabled" }}{{ end -}}
{{- if not $s.supervisor.enabled }}{{ fail "sandboxKubernetes.code.enabled requires sandboxKubernetes.supervisor.enabled" }}{{ end -}}
{{- if not ($s.runtimeClass | default dict).name }}{{ fail "sandboxKubernetes.code.enabled requires sandboxKubernetes.runtimeClass.name" }}{{ end -}}
{{- $pullPolicy := default "IfNotPresent" $c.imagePullPolicy -}}
{{- if not (has $pullPolicy (list "IfNotPresent" "Never")) }}{{ fail (printf "sandboxKubernetes.code.imagePullPolicy must be IfNotPresent or Never, not %q" $pullPolicy) }}{{ end -}}
{{- $sslMode := default "verify-full" $c.databaseSslMode -}}
{{- if not (has $sslMode (list "verify-full" "verify-ca" "require")) }}{{ fail (printf "sandboxKubernetes.code.databaseSslMode must be verify-full, verify-ca, or require, not %q" $sslMode) }}{{ end -}}
{{- $pyRuntime := default "pyodide" $c.pythonRuntime -}}
{{- if not (has $pyRuntime (list "pyodide" "cpython")) }}{{ fail (printf "sandboxKubernetes.code.pythonRuntime must be pyodide or cpython, not %q" $pyRuntime) }}{{ end -}}
{{- $jsRuntime := default "deno" $c.jsRuntime -}}
{{- if not (has $jsRuntime (list "deno" "node")) }}{{ fail (printf "sandboxKubernetes.code.jsRuntime must be deno or node, not %q" $jsRuntime) }}{{ end -}}
{{- $startup := int (default 180 $c.startupTimeoutSeconds) -}}
{{- if or (lt $startup 15) (gt $startup 600) }}{{ fail "sandboxKubernetes.code.startupTimeoutSeconds must be between 15 and 600" }}{{ end -}}
{{- $cluster := default "sandbox-cluster" $c.cluster -}}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9.-]{0,61}[a-z0-9])?$" $cluster) }}{{ fail "sandboxKubernetes.code.cluster must be a non-empty cluster identifier" }}{{ end -}}
{{- $nodeSelector := $c.nodeSelector | default dict -}}
{{- if gt (len $nodeSelector) 16 }}{{ fail "sandboxKubernetes.code.nodeSelector admits at most 16 entries" }}{{ end -}}
{{- $tolerations := $c.tolerations | default list -}}
{{- if gt (len $tolerations) 16 }}{{ fail "sandboxKubernetes.code.tolerations admits at most 16 entries" }}{{ end -}}
{{- range $tolerations -}}
{{- if not (kindIs "map" .) }}{{ fail "sandboxKubernetes.code.tolerations entries must be maps with key, operator, value, effect" }}{{ end -}}
{{- range $field, $v := . -}}
{{- if not (has $field (list "key" "operator" "value" "effect")) }}{{ fail (printf "sandboxKubernetes.code.tolerations entry has unknown field %q (allowed: key, operator, value, effect)" $field) }}{{ end -}}
{{- if not (kindIs "string" $v) }}{{ fail (printf "sandboxKubernetes.code.tolerations %s must be a string, not %s (quote values such as \"true\" or \"1\")" $field (kindOf $v)) }}{{ end -}}
{{- end -}}
{{- if and (eq (default "Equal" .operator) "Exists") .value }}{{ fail "sandboxKubernetes.code.tolerations: operator Exists must not carry a value" }}{{ end -}}
{{- if and (eq (default "Equal" .operator) "Equal") (not .key) }}{{ fail "sandboxKubernetes.code.tolerations: operator Equal needs a key" }}{{ end -}}
{{- if and .operator (not (has .operator (list "Equal" "Exists"))) }}{{ fail (printf "sandboxKubernetes.code.tolerations operator must be Equal or Exists, not %q" .operator) }}{{ end -}}
{{- if and .effect (not (has .effect (list "NoSchedule" "PreferNoSchedule" "NoExecute"))) }}{{ fail (printf "sandboxKubernetes.code.tolerations effect must be NoSchedule, PreferNoSchedule or NoExecute, not %q" .effect) }}{{ end -}}
{{- end -}}
{{- $pullSecrets := $c.imagePullSecrets | default list -}}
{{- if gt (len $pullSecrets) 8 }}{{ fail "sandboxKubernetes.code.imagePullSecrets admits at most 8 entries" }}{{ end -}}
{{- range $pullSecrets -}}
{{- if not (regexMatch "^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$" (toString .)) }}{{ fail (printf "sandboxKubernetes.code.imagePullSecrets entry %q must be a DNS label" (toString .)) }}{{ end -}}
{{- end -}}
{{- $cm := $c.certManager | default dict -}}
{{- $cmEnabled := eq (toString (default false $cm.enabled)) "true" -}}
{{- $reuseWorker := eq (toString (default false $c.reuseWorkerMaterial)) "true" -}}
{{- if $reuseWorker -}}
{{- if not $cmEnabled }}{{ fail "sandboxKubernetes.code.reuseWorkerMaterial requires sandboxKubernetes.code.certManager.enabled=true" }}{{ end -}}
{{- if ne $sslMode "require" }}{{ fail "sandboxKubernetes.code.reuseWorkerMaterial requires sandboxKubernetes.code.databaseSslMode=require" }}{{ end -}}
{{- if not .Values.worker.materialSecretName }}{{ fail "sandboxKubernetes.code.reuseWorkerMaterial requires worker.materialSecretName" }}{{ end -}}
{{- end -}}
{{- $dir := "/run/elitea-sandbox" -}}
{{- $caPath := printf "%s/%s" $dir $c.material.ca -}}
{{- $contentCaPath := printf "%s/%s" $dir $c.material.contentCa -}}
{{- if $cmEnabled -}}
{{- $caPath = printf "%s/code-runtime-ca.pem" $dir -}}
{{- $contentCaPath = printf "%s/code-runtime-ca.pem" $dir -}}
{{- end -}}
{{- $keyringPath := printf "%s/%s" $dir $c.material.keyring -}}
{{- $databaseUrlPath := printf "%s/%s" $dir $c.material.databaseUrl -}}
{{- if $reuseWorker -}}
{{- $keyringPath = printf "%s/code-command-signing-keyring.json" $dir -}}
{{- $databaseUrlPath = printf "%s/code-database-url" $dir -}}
{{- end -}}
{{- $prep := $c.preparation | default dict -}}
{{- $pyPrepEnabled := ($prep.python | default dict).enabled -}}
{{- $jsPrepEnabled := ($prep.javascript | default dict).enabled -}}
{{- $tsPrepEnabled := ($prep.typescript | default dict).enabled -}}
{{- $rustPrepEnabled := ($prep.rust | default dict).enabled -}}
{{- $denoNativeEnabled := ($c.denoNative | default dict).enabled -}}
{{- $anyPrepEnabled := or $pyPrepEnabled $jsPrepEnabled $tsPrepEnabled $rustPrepEnabled -}}
{{- if and (or $jsPrepEnabled $tsPrepEnabled) (not $denoNativeEnabled) -}}
{{- fail "sandboxKubernetes.code.preparation.javascript/typescript require sandboxKubernetes.code.denoNative.enabled=true" -}}
{{- end -}}
{{- if and (eq $jsRuntime "node") (not $denoNativeEnabled) -}}
{{- fail "sandboxKubernetes.code.jsRuntime=node requires sandboxKubernetes.code.denoNative.enabled=true" -}}
{{- end -}}
{{- if and $anyPrepEnabled (not $s.preparation.enabled) -}}
{{- fail "sandboxKubernetes.code.preparation.* requires sandboxKubernetes.preparation.enabled=true" -}}
{{- end -}}
{{- $initImage := default $s.supervisor.contentStagingInitImage $c.contentStagingInitImage -}}
{{- if and $anyPrepEnabled (not (regexMatch "^[^[:space:]@]+@sha256:[a-f0-9]{64}$" (default "" $initImage))) -}}
{{- fail "sandboxKubernetes.code.preparation.* requires a @sha256: pinned contentStagingInitImage" -}}
{{- end -}}
{{- $stagingSize := int (default 256 $c.contentStagingSizeMiB) -}}
{{- if or (lt $stagingSize 1) (gt $stagingSize 1024) }}{{ fail "sandboxKubernetes.code.contentStagingSizeMiB must be between 1 and 1024" }}{{ end -}}
{{- $contentOrigin := toString (default "" $c.contentOrigin) -}}
{{- if and $anyPrepEnabled (not $contentOrigin) -}}
{{- $contentOrigin = printf "https://%s:%s" (include "elitea-main.fullname" .) (include "elitea-main.runtimePort" .Values.main.runtime.listeners.contentAddress) -}}
{{- end -}}
{{- $audiences := .Values.main.runtime.sandboxAudiences | default list -}}
{{- $codeOwnerReq := toString (default "" $c.codeOwnerRequester) -}}
{{- if and (not $codeOwnerReq) ((.Values.main.runtime.codeOwnerRecovery | default dict).enabled) -}}
{{- $codeOwnerReq = toString (default "" .Values.main.runtime.codeOwnerRecovery.mainWorkloadIdentity) -}}
{{- end -}}
{{- $specs := list -}}
{{- if ($c.deno | default dict).enabled -}}
{{- $denoLangs := $c.deno.languages | default list -}}
{{- if not $denoLangs -}}
{{- $denoLangs = ternary (list "python") (list "python" "javascript" "typescript") $denoNativeEnabled -}}
{{- end -}}
{{- if and $denoNativeEnabled (or (has "javascript" $denoLangs) (has "typescript" $denoLangs)) -}}
{{- fail "sandboxKubernetes.code.deno.languages cannot include javascript or typescript when sandboxKubernetes.code.denoNative.enabled=true" -}}
{{- end -}}
{{- $specs = append $specs (dict "key" "deno" "cfg" $c.deno "purpose" "execution" "languages" $denoLangs "namespace" $s.executionNamespace "defaultImage" $c.deno.image "hasContent" $pyPrepEnabled) -}}
{{- end -}}
{{- if $denoNativeEnabled -}}
{{- $specs = append $specs (dict "key" "deno-native" "cfg" $c.denoNative "purpose" "execution" "languages" ($c.denoNative.languages | default (list "javascript" "typescript")) "namespace" $s.executionNamespace "defaultImage" $c.deno.image "hasContent" (or $jsPrepEnabled $tsPrepEnabled)) -}}
{{- end -}}
{{- if ($c.rust | default dict).enabled -}}
{{- $specs = append $specs (dict "key" "rust" "cfg" $c.rust "purpose" "execution" "languages" (list "rust") "namespace" $s.executionNamespace "defaultImage" $c.rust.image "hasContent" $rustPrepEnabled) -}}
{{- end -}}
{{- range $lang := list "python" "javascript" "typescript" "rust" -}}
{{- $pcfg := get $prep $lang | default dict -}}
{{- if $pcfg.enabled -}}
{{- $fallback := $c.deno.image -}}
{{- if eq $lang "rust" }}{{ $fallback = $c.rust.image }}{{ end -}}
{{- $specs = append $specs (dict "key" (printf "%s-preparation" $lang) "cfg" $pcfg "purpose" "preparation" "languages" (list $lang) "namespace" $s.preparation.namespace "defaultImage" $fallback "hasContent" true) -}}
{{- end -}}
{{- end -}}
{{- range $spec := $specs -}}
{{- $key := $spec.key -}}
{{- $cfg := $spec.cfg -}}
{{- $purpose := $spec.purpose -}}
{{- $langs := $spec.languages -}}
{{- $image := default $spec.defaultImage $cfg.image -}}
{{- if not (regexMatch "^[^[:space:]@]+@sha256:[a-f0-9]{64}$" (default "" $image)) -}}
{{- fail (printf "sandboxKubernetes.code profile %s requires an image pinned by @sha256: digest" $key) -}}
{{- end -}}
{{- $digest := index (splitList "@" $image) 1 -}}
{{- $port := int $cfg.port -}}
{{- if or (lt $port 1024) (gt $port 65535) }}{{ fail (printf "sandboxKubernetes.code profile %s port must be between 1024 and 65535" $key) }}{{ end -}}
{{- $serviceName := toString (default "" $cfg.serviceName) -}}
{{- if or (not (regexMatch "^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$" $serviceName)) (not (hasPrefix "elitea-sandbox-" $serviceName)) (eq $serviceName "elitea-sandbox-supervisor") -}}
{{- fail (printf "sandboxKubernetes.code profile %s serviceName must be a unique elitea-sandbox- DNS label" $key) -}}
{{- end -}}
{{- $audience := toString (default "" $cfg.audience) -}}
{{- if not (has $audience $audiences) -}}
{{- fail (printf "sandboxKubernetes.code profile %s audience %q must be in main.runtime.sandboxAudiences" $key $audience) -}}
{{- end -}}
{{- $owner := toString (default "" $cfg.owner) -}}
{{- if not $owner }}{{ fail (printf "sandboxKubernetes.code profile %s requires an owner" $key) }}{{ end -}}
{{- $backend := dict "kind" "kubernetes" "cluster" $cluster "namespace" $spec.namespace "image" $image "runtime_class" $s.runtimeClass.name "image_pull_policy" $pullPolicy "startup_timeout_seconds" $startup "expanded_harvester_resources" true -}}
{{- /* The worker rejects an empty node selector unless the profile opts in
(Autopilot picks nodes through the runtime class); a pool with a selector
keeps the strict check. */ -}}
{{- if $nodeSelector }}{{ $_ := set $backend "node_selector" $nodeSelector }}{{ else }}{{ $_ := set $backend "allow_empty_node_selector" true }}{{ end -}}
{{- if $tolerations }}{{ $_ := set $backend "tolerations" $tolerations }}{{ end -}}
{{- if $pullSecrets }}{{ $_ := set $backend "image_pull_secrets" $pullSecrets }}{{ end -}}
{{- $certPath := printf "%s/%s" $dir $cfg.material.certificate -}}
{{- $keyPath := printf "%s/%s" $dir $cfg.material.privateKey -}}
{{- $serverSecret := printf "elitea-sandbox-code-%s-server-tls" $key -}}
{{- $contentSecret := printf "elitea-sandbox-code-%s-content-client-tls" $key -}}
{{- if $cmEnabled -}}
{{- $certPath = printf "%s/code-%s-server.crt" $dir $key -}}
{{- $keyPath = printf "%s/code-%s-server.key" $dir $key -}}
{{- end -}}
{{- $policyRevision := toString $cfg.policyRevision -}}
{{- if eq $pyRuntime "cpython" -}}
{{- if eq $key "deno" -}}
{{- if not (has $policyRevision (list "" "python-js-v1" "python-native-v1")) }}{{ fail (printf "sandboxKubernetes.code.pythonRuntime=cpython needs sandboxKubernetes.code.deno.policyRevision python-native-v1 (or unset), not %q. Set it to python-native-v1, or set pythonRuntime to pyodide." $policyRevision) }}{{ end -}}
{{- $policyRevision = "python-native-v1" -}}
{{- else if eq $key "python-preparation" -}}
{{- if not (has $policyRevision (list "" "python-preparation-v1" "python-native-preparation-v1")) }}{{ fail (printf "sandboxKubernetes.code.pythonRuntime=cpython needs sandboxKubernetes.code.preparation.python.policyRevision python-native-preparation-v1 (or unset), not %q. Set it to python-native-preparation-v1, or set pythonRuntime to pyodide." $policyRevision) }}{{ end -}}
{{- $policyRevision = "python-native-preparation-v1" -}}
{{- end -}}
{{- end -}}
{{- if eq $jsRuntime "node" -}}
{{- if eq $key "deno-native" -}}
{{- if not (has $policyRevision (list "" "deno-native-v2" "node-native-v1")) }}{{ fail (printf "sandboxKubernetes.code.jsRuntime=node needs sandboxKubernetes.code.denoNative.policyRevision node-native-v1 (or unset), not %q. Set it to node-native-v1, or set jsRuntime to deno." $policyRevision) }}{{ end -}}
{{- $policyRevision = "node-native-v1" -}}
{{- else if or (eq $key "javascript-preparation") (eq $key "typescript-preparation") -}}
{{- if not (has $policyRevision (list "" "javascript-preparation-v1" "typescript-preparation-v1" "node-preparation-v1")) }}{{ fail (printf "sandboxKubernetes.code.jsRuntime=node needs sandboxKubernetes.code.preparation.%s.policyRevision node-preparation-v1 (or unset), not %q. Set it to node-preparation-v1, or set jsRuntime to deno." (trimSuffix "-preparation" $key) $policyRevision) }}{{ end -}}
{{- $policyRevision = "node-preparation-v1" -}}
{{- end -}}
{{- else -}}
{{- if and (eq $key "deno-native") (eq $policyRevision "node-native-v1") -}}
{{- fail "sandboxKubernetes.code.jsRuntime=deno cannot use sandboxKubernetes.code.denoNative.policyRevision=node-native-v1. Set jsRuntime to node, or set policyRevision to deno-native-v2 (or leave it unset)." -}}
{{- else if and (or (eq $key "javascript-preparation") (eq $key "typescript-preparation")) (eq $policyRevision "node-preparation-v1") -}}
{{- fail (printf "sandboxKubernetes.code.jsRuntime=deno cannot use sandboxKubernetes.code.preparation.%s.policyRevision=node-preparation-v1. Set jsRuntime to node, or set policyRevision to %s-v1 (or leave it unset)." (trimSuffix "-preparation" $key) $key) -}}
{{- end -}}
{{- end -}}
{{- $body := dict
  "revision" 1
  "purpose" $purpose
  "listen_address" (printf "0.0.0.0:%d" $port)
  "owner" $owner
  "audience" $audience
  "ca_path" $caPath
  "certificate_path" $certPath
  "private_key_path" $keyPath
  "verification_keyring_path" $keyringPath
  "database_url_path" $databaseUrlPath
  "database_ssl_mode" $sslMode
  "database_connections" (int64 $cfg.databaseConnections)
  "image_digest" $digest
  "policy_revision" $policyRevision
  "languages" $langs
  "concurrency" (int64 $cfg.concurrency)
  "memory_bytes" (int64 $cfg.memoryBytes)
  "cpu_limit" (float64 $cfg.cpuLimit)
  "timeout_seconds" (int64 $cfg.timeoutSeconds)
  "backend" $backend -}}
{{- if ne $sslMode "require" -}}
{{- $_ := set $body "database_ca_path" (printf "%s/%s" $dir $c.material.databaseCa) -}}
{{- end -}}
{{- if and $codeOwnerReq (eq $purpose "execution") -}}
{{- $_ := set $body "code_owner_requester" $codeOwnerReq -}}
{{- end -}}
{{- $np := $cfg.nativePlatform | default dict -}}
{{- if $np -}}
{{- if has "python" $langs }}{{ fail (printf "sandboxKubernetes.code profile %s cannot set nativePlatform for Python" $key) }}{{ end -}}
{{- $ws := int64 (default 0 $cfg.workspaceBytes) -}}
{{- if or (lt $ws 536870912) (gt $ws 4294967296) }}{{ fail (printf "sandboxKubernetes.code profile %s workspaceBytes must be between 536870912 and 4294967296" $key) }}{{ end -}}
{{- $_ := set $body "native_platform" $np -}}
{{- $_ := set $body "native_workspace_bytes" $ws -}}
{{- end -}}
{{- $stagingName := printf "code-%s" $key -}}
{{- if $spec.hasContent -}}
{{- $ccCertPath := printf "%s/%s" $dir $cfg.material.contentCertificate -}}
{{- $ccKeyPath := printf "%s/%s" $dir $cfg.material.contentPrivateKey -}}
{{- if $cmEnabled -}}
{{- $ccCertPath = printf "%s/code-%s-content-client.crt" $dir $key -}}
{{- $ccKeyPath = printf "%s/code-%s-content-client.key" $dir $key -}}
{{- end -}}
{{- $_ := set $body "dependency_content" (dict
  "origin" $contentOrigin
  "ca_path" $contentCaPath
  "certificate_path" $ccCertPath
  "private_key_path" $ccKeyPath
  "staging_root" (printf "/run/elitea-sandbox-content/%s/private" $stagingName)
  "capacity" (int64 $cfg.concurrency)
  "timeout_seconds" 30) -}}
{{- end -}}
{{- $out = append $out (dict
  "key" $key
  "file" (printf "code-%s.json" $key)
  "owner" $owner
  "port" $port
  "serviceName" $serviceName
  "audience" $audience
  "hasContent" $spec.hasContent
  "stagingName" $stagingName
  "stagingSizeMiB" $stagingSize
  "serverSecretName" $serverSecret
  "contentSecretName" $contentSecret
  "body" $body) -}}
{{- end -}}
{{- end -}}
{{- $out | toJson -}}
{{- end -}}

{{- define "elitea-sandbox.codeProfilesConfigMapData" -}}
{{- $profiles := include "elitea-sandbox.codeProfiles" . | fromJsonArray -}}
{{- $data := dict -}}
{{- range $profiles -}}
{{- $_ := set $data .file (toJson .body) -}}
{{- end -}}
{{- $data | toJson -}}
{{- end -}}
