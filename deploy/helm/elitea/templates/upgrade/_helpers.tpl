{{- /*
  The one automatic upgrade to GUIDs (ADR-0068, Amendment 2): helpers for the
  workloads that run `elitea-migrate upgrade`.

  Five workloads, one pod spec:

    <main>-upgrade            pre-install / pre-upgrade hook (Argo CD: PreSync)
    <main>-upgrade-open       post-install / post-upgrade hook (Argo CD: PostSync)
    <main>-upgrade-return     pre-rollback hook (Argo CD: SyncFail)
    <main>-upgrade-watchdog   CronJob, every 5 minutes
    <main>-upgrade-cleanup    CronJob, daily

  Every one of them has the label app.kubernetes.io/name=elitea-upgrade and the
  label elitea.ai/upgrade-exempt=true on its Job or CronJob and on its pods. The
  fence of the upgrade stops "every Deployment, CronJob and running Job of the
  release", so it leaves the workloads with the second label alone. The NetworkPolicies of NATS and Qdrant admit
  the pods by the same name.

  Hook order. The upgrade is a hook, so it runs before the release's own
  objects exist. On a FIRST install, and on the first upgrade from a chart that
  did not have this one, nothing that this chart renders as an ordinary object
  is there yet: no ServiceAccount, no ConfigMap, no certificate Secret. So:

    * the ServiceAccount, Role and RoleBinding are hooks too, one weight
      before the Job (-10 against 0, and the Argo CD waves say the same);
    * the Job reads no ConfigMap, and every Secret it mounts or reads that
      THIS chart (or cert-manager) makes is optional. A Secret that the
      operator must provide (the database) is not optional, as before;
    * the Job needs the Kubernetes API and an administrator DSN only in the
      window. A fresh or a converted database is migrated with neither.
*/ -}}

{{- /* "true" when the upgrade workloads render at all. */ -}}
{{- define "elitea.upgrade.enabled" -}}
{{- if and .Values.main.enabled .Values.main.migrations.enabled -}}true{{- end -}}
{{- end }}

{{- /*
  elitea.upgrade.fullname — <elitea-main fullname>-<suffix>, short enough for a
  CronJob (52 characters: the controller adds 11 to make a Job name).
*/ -}}
{{- define "elitea.upgrade.fullname" -}}
{{- $max := sub 52 (add1 (len .suffix)) | int -}}
{{- printf "%s-%s" (include "elitea-main.fullname" .ctx | trunc $max | trimSuffix "-") .suffix -}}
{{- end }}

{{- define "elitea.upgrade.serviceAccountName" -}}
{{- include "elitea.upgrade.fullname" (dict "ctx" . "suffix" "upgrade") -}}
{{- end }}

{{- /* The value of the label that names every upgrade workload. */ -}}
{{- define "elitea.upgrade.appName" -}}elitea-upgrade{{- end }}

{{- define "elitea.upgrade.selectorLabels" -}}
app.kubernetes.io/name: {{ include "elitea.upgrade.appName" .ctx }}
app.kubernetes.io/instance: {{ .ctx.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{ include "elitea.upgrade.exemptLabel" . }}
{{- end }}

{{- /*
  The label the fence of the upgrade reads (fence_k8s.go, LabelExempt): a
  workload that carries it is never stopped and never counted as a writer. It is
  on the Job or CronJob and on its pods, so the running upgrade does not stop
  itself and the watchdog and the clean-up keep running in the window.
*/ -}}
{{- define "elitea.upgrade.exemptLabel" -}}
elitea.ai/upgrade-exempt: "true"
{{- end }}

{{- define "elitea.upgrade.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .ctx.Chart.Name .ctx.Chart.Version | replace "+" "_" }}
{{ include "elitea.upgrade.selectorLabels" . }}
app.kubernetes.io/version: {{ .ctx.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .ctx.Release.Service }}
{{- end }}

{{- /*
  elitea.upgrade.hookAnnotations — the hook in both dialects, always together
  (Argo CD ignores helm.sh/hook-weight when its own annotation is present).
  Takes (dict "helm" "pre-install,pre-upgrade" "weight" "0" "policy"
  "before-hook-creation" "argo" "PreSync" "argoPolicy" "BeforeHookCreation").
  "wave" (a string) is the Argo CD wave when it is not the Helm weight: the
  start hooks run in the wave of the servers they start (0, 1), and as Helm
  post-upgrade hooks in the weights 15 and 16, before the open step (20).
*/ -}}
{{- define "elitea.upgrade.hookAnnotations" -}}
helm.sh/hook: {{ .helm }}
helm.sh/hook-weight: {{ .weight | quote }}
helm.sh/hook-delete-policy: {{ .policy }}
argocd.argoproj.io/hook: {{ .argo }}
argocd.argoproj.io/sync-wave: {{ .wave | default .weight | quote }}
{{- if .argoPolicy }}
argocd.argoproj.io/hook-delete-policy: {{ .argoPolicy }}
{{- end }}
{{- end }}

{{- /*
  elitea.upgrade.admin — the administrator DSN's Secret reference, as JSON
  {"name","key"}. The Secret of dbInit by default (it needs CREATE DATABASE, which
  is exactly what the copy of the database needs). With dbInit off the chart
  cannot guess it, and it is NOT a render error: a new install and a database
  that is converted already need no admin DSN, and the variable is optional in
  the pod. Step A1 of a conversion refuses, with this message, before anything
  stops. A key given without a Secret, or a Secret without its key, is refused
  here: that is a typo and not an absence.
*/ -}}
{{- define "elitea.upgrade.admin" -}}
{{- $u := .Values.upgrade | default dict -}}
{{- $db := $u.database | default dict -}}
{{- $name := $db.adminExistingSecret | default "" -}}
{{- $key := $db.adminKey | default "" -}}
{{- if and (not $name) .Values.dbInit.enabled -}}
{{- $name = .Values.dbInit.database.existingSecret -}}
{{- $key = $key | default .Values.dbInit.database.key -}}
{{- end -}}
{{- if and $name (not $key) -}}
{{- fail "upgrade.database.adminKey is required with upgrade.database.adminExistingSecret: the key of the administrator DSN in that Secret." -}}
{{- end -}}
{{- if and $key (not $name) -}}
{{- fail "upgrade.database.adminKey is set and upgrade.database.adminExistingSecret is not: name the Secret that holds the administrator DSN (a role with CREATEDB and membership in the owner role of the database)." -}}
{{- end -}}
{{- if $name -}}
{{- dict "name" $name "key" $key | toJson -}}
{{- end -}}
{{- end }}

{{- /* The image: the elitea-main image (it carries /elitea-migrate), or the pin of main.migrations.image. */ -}}
{{- define "elitea.upgrade.image" -}}
{{ .Values.main.migrations.image.repository | default .Values.main.image.repository }}:{{ .Values.main.migrations.image.tag | default .Values.image.tag }}
{{- end }}

{{- /*
  elitea.upgrade.replicas — JSON {"deployments": {<name>: <replicas>}, "exempt":
  [<name>]}: what each Deployment of this chart has when the upgrade is open, which is what the NEW
  manifest renders. The open step scales to these numbers; the saved counts
  serve only the return. With an autoscaler the Deployment renders no
  `replicas`, so the floor of the autoscaler is the number: the autoscaler takes
  over once the target is above zero.
  "exempt" lists the Deployments of the subcharts (KEDA, the metrics adapter):
  they carry the instance label, and the fence leaves them running.
  A test (render-upgrade.sh) checks that every Deployment of the chart is here.
*/ -}}
{{- define "elitea.upgrade.replicas" -}}
{{- $v := .Values -}}
{{- $d := dict -}}
{{- if $v.main.enabled }}{{- $_ := set $d (include "elitea-main.fullname" .) (include "elitea.scaling.minReplicas" $v.main | int) }}{{- end -}}
{{- if $v.web.enabled }}{{- $_ := set $d (include "elitea-web.fullname" .) (include "elitea.scaling.minReplicas" $v.web | int) }}{{- end -}}
{{- if $v.scheduler.enabled }}{{- $_ := set $d (include "elitea-scheduler.fullname" .) (include "elitea.integer" (dict "field" "scheduler.replicaCount" "value" $v.scheduler.replicaCount "min" 1) | int) }}{{- end -}}
{{- if $v.llmGateway.enabled }}{{- $_ := set $d (include "elitea-llm-gateway.fullname" .) (include "elitea.scaling.minReplicas" $v.llmGateway | int) }}{{- end -}}
{{- if $v.worker.enabled }}{{- $_ := set $d (include "elitea-worker.fullname" .) (include "elitea.scaling.minReplicas" $v.worker | int) }}{{- end -}}
{{- if $v.deepwiki.enabled }}{{- $_ := set $d (include "elitea-deepwiki.fullname" .) (include "elitea.scaling.minReplicas" $v.deepwiki | int) }}{{- end -}}
{{- if $v.inventory.enabled }}{{- $_ := set $d (include "elitea-inventory.fullname" .) (include "elitea.scaling.minReplicas" $v.inventory | int) }}{{- end -}}
{{- if $v.vector.enabled }}{{- $_ := set $d (include "elitea-vector.fullname" .) (include "elitea.scaling.minReplicas" $v.vector | int) }}{{- end -}}
{{- if $v.egressProxy.enabled }}{{- $_ := set $d (include "elitea-egress-proxy.fullname" .) (include "elitea.scaling.minReplicas" $v.egressProxy | int) }}{{- end -}}
{{- if $v.otelCollector.enabled }}{{- $_ := set $d (include "otel-collector.fullname" .) (include "elitea.scaling.minReplicas" $v.otelCollector | int) }}{{- end -}}
{{- if $v.pgbouncer.enabled }}{{- $_ := set $d (include "elitea-pgbouncer.fullname" .) 1 }}{{- end -}}
{{- if and $v.sandboxKubernetes.enabled $v.sandboxKubernetes.supervisor.enabled }}{{- $_ := set $d "elitea-sandbox-supervisor" 1 }}{{- end -}}
{{- /* The Deployments of the subcharts carry the instance label of the release, and the fence selects on it. Scaling KEDA's operator to zero would stop the pause of the ScaledObjects from working, and the metrics adapters answer the HPAs: they are not part of the platform that the conversion must stop. */ -}}
{{- $x := list -}}
{{- range ($v.upgrade.exempt | default list) }}{{- $x = append $x . }}{{- end -}}
{{- if $v.keda.enabled }}{{- $x = concat $x (list "keda-admission-webhooks" "keda-operator" "keda-operator-metrics-apiserver") }}{{- end -}}
{{- if $v.prometheusAdapter.enabled }}{{- $x = append $x (ternary .Release.Name (printf "%s-prometheus-adapter" .Release.Name) (contains "prometheus-adapter" .Release.Name)) }}{{- end -}}
{{- dict "deployments" $d "exempt" $x | toJson -}}
{{- end }}

{{- /*
  elitea.upgrade.cronJobs — JSON list of the names of the CronJobs of this chart that
  the new manifest renders, apart from the upgrade's own (they carry the exempt
  label and the fence never touches them). The open step unsuspends only these: a
  saved CronJob that is not in the list is not part of the new manifest (an old name,
  a switched-off component) and stays suspended, because it may still be the old
  version. render-upgrade-start.sh checks the list against the rendered CronJobs.
*/ -}}
{{- define "elitea.upgrade.cronJobs" -}}
{{- $v := .Values -}}
{{- $l := list -}}
{{- if and $v.worker.enabled $v.worker.runtimeSession.enabled $v.worker.runtimeSession.renew.enabled }}{{- $l = append $l (printf "%s-runtime-session-renew" (include "elitea-worker.fullname" .)) }}{{- end -}}
{{- $l | toJson -}}
{{- end }}

{{- /*
  elitea.upgrade.startPlan — JSON {"waves": {<name>: <wave>}, "images": {<name>:
  <image>}} for the start hooks (issue 4982). Every Deployment of
  elitea.upgrade.replicas has a wave: 0 for everything that Argo CD applies in
  wave 0 or earlier, and 1 for the worker, which is the only Deployment in the
  sync wave 1 (templates/worker/deployment.yaml). The start hook of a wave
  starts only its Deployments, and lifts only the pauses of the ScaledObjects
  that scale them.
  "images" is the image of the main container of each Deployment that runs
  code of this release, exactly as the Deployment renders it. A Deployment
  whose pod template does not carry that image is the OLD version: the start
  hook waits for it and the open step refuses it. A label would not do: the
  chart label and the app version stay the same across builds, and the image
  tag is what really changes. The infrastructure Deployments (the connection
  pooler, the collector, the sandbox supervisor) run an image that is not this
  release's, so they have no entry and nothing to compare.
  render-upgrade-start.sh checks every entry against the rendered Deployment.
*/ -}}
{{- define "elitea.upgrade.startPlan" -}}
{{- $v := .Values -}}
{{- $waves := dict -}}
{{- range $name, $n := (include "elitea.upgrade.replicas" . | fromJson).deployments }}{{- $_ := set $waves $name 0 }}{{- end -}}
{{- if $v.worker.enabled }}{{- $_ := set $waves (include "elitea-worker.fullname" .) 1 }}{{- end -}}
{{- $img := dict -}}
{{- if $v.main.enabled }}{{- $_ := set $img (include "elitea-main.fullname" .) (printf "%s:%s" $v.main.image.repository (toString $v.image.tag)) }}{{- end -}}
{{- if $v.web.enabled }}{{- $_ := set $img (include "elitea-web.fullname" .) (printf "%s:%s" $v.web.image.repository (toString $v.image.tag)) }}{{- end -}}
{{- if $v.scheduler.enabled }}{{- $_ := set $img (include "elitea-scheduler.fullname" .) (printf "%s:%s" $v.scheduler.image.repository (toString $v.image.tag)) }}{{- end -}}
{{- if $v.llmGateway.enabled }}{{- $_ := set $img (include "elitea-llm-gateway.fullname" .) (printf "%s:%s" $v.llmGateway.image.repository (toString $v.image.tag)) }}{{- end -}}
{{- if $v.worker.enabled }}{{- $_ := set $img (include "elitea-worker.fullname" .) (printf "%s:%s" (include "elitea-worker.imageRepository" .) (toString $v.image.tag)) }}{{- end -}}
{{- if $v.deepwiki.enabled }}{{- $_ := set $img (include "elitea-deepwiki.fullname" .) (printf "%s:%s" $v.deepwiki.image.repository (toString ($v.deepwiki.image.tag | default $v.image.tag))) }}{{- end -}}
{{- if $v.inventory.enabled }}{{- $_ := set $img (include "elitea-inventory.fullname" .) (printf "%s:%s" $v.inventory.image.repository (toString ($v.inventory.image.tag | default $v.image.tag))) }}{{- end -}}
{{- if $v.vector.enabled }}{{- $_ := set $img (include "elitea-vector.fullname" .) (printf "%s:%s" $v.vector.image.repository (toString ($v.vector.image.tag | default $v.image.tag))) }}{{- end -}}
{{- if $v.egressProxy.enabled }}{{- $_ := set $img (include "elitea-egress-proxy.fullname" .) (printf "%s:%s" $v.egressProxy.image.repository (toString ($v.egressProxy.image.tag | default $v.image.tag))) }}{{- end -}}
{{- dict "waves" $waves "images" $img | toJson -}}
{{- end }}

{{- /*
  elitea.upgrade.startWaves — the waves that have a Deployment, as a list of
  strings, lowest first: ["0"] or ["0","1"].
*/ -}}
{{- define "elitea.upgrade.startWaves" -}}
{{- $seen := dict -}}
{{- range $name, $w := (include "elitea.upgrade.startPlan" . | fromJson).waves }}{{- $_ := set $seen (toString (int $w)) true }}{{- end -}}
{{- keys $seen | sortAlpha | toJson -}}
{{- end }}

{{- /*
  elitea.upgrade.components — the components this release runs, comma separated,
  for ELITEA_UPGRADE_COMPONENTS. A component that is listed and has no input is a
  refusal in step A1; a component that is not listed is skipped. Words:
    runtime    the command bus of elitea-main (ELITEA_RUNTIME_NATS_*)
    gateway    the budget counters of the LLM gateway (GATEWAY_NATS_*)
    agentstate the separate agent-state database
    vector     elitea-vector with its store
    deepwiki, inventory   the two sub-application hosts
*/ -}}
{{- define "elitea.upgrade.components" -}}
{{- $c := list -}}
{{- if (.Values.main.runtime | default dict).enabled }}{{- $c = append $c "runtime" }}{{- end -}}
{{- if .Values.llmGateway.enabled }}{{- $c = append $c "gateway" }}{{- end -}}
{{- if include "elitea.upgrade.agentState" . }}{{- $c = append $c "agentstate" }}{{- end -}}
{{- if .Values.vector.enabled }}{{- $c = append $c "vector" }}{{- end -}}
{{- if .Values.deepwiki.enabled }}{{- $c = append $c "deepwiki" }}{{- end -}}
{{- if .Values.inventory.enabled }}{{- $c = append $c "inventory" }}{{- end -}}
{{- join "," $c -}}
{{- end }}

{{- /*
  elitea.upgrade.agentState — "true" when the agent-state database is in scope:
  agentStateMigrations.enabled with a database Secret (the same condition the
  agent-state migrate Job had; the Job is gone, the upgrade job migrates that
  database).
*/ -}}
{{- define "elitea.upgrade.agentState" -}}
{{- if .Values.agentStateMigrations.enabled -}}
{{- if not .Values.agentStateMigrations.databaseSecret.name -}}
{{- fail "agentStateMigrations.enabled=true needs agentStateMigrations.databaseSecret.name" -}}
{{- end -}}
{{- if not .Values.agentStateMigrations.databaseSecret.key -}}
{{- fail "agentStateMigrations.enabled=true needs agentStateMigrations.databaseSecret.key" -}}
{{- end -}}
true
{{- end -}}
{{- end }}

{{- /*
  elitea.upgrade.mainEnv — the plain environment of elitea-main as the migrate
  Job always had it (main.env, with the vector client entries that are empty
  left out and the public project filled), as JSON.
*/ -}}
{{- define "elitea.upgrade.mainEnv" -}}
{{- $env := .Values.main.env | default dict -}}
{{- range $key := list "ELITEA_VECTOR_GRPC_TARGET" "ELITEA_VECTOR_GRPC_CLIENT_CERT_FILE" "ELITEA_VECTOR_GRPC_CLIENT_KEY_FILE" "ELITEA_VECTOR_GRPC_CA_FILE" "ELITEA_VECTOR_GRPC_SERVER_NAME" "ELITEA_VECTOR_CLEANUP_ABANDON" -}}
{{- if and (hasKey $env $key) (eq (get $env $key | toString) "") }}{{- $env = omit $env $key }}{{- end -}}
{{- end -}}
{{- $aiProjectId := include "elitea.aiProjectId" . -}}
{{- if and $aiProjectId (not (get $env "ELITEA_AI_PROJECT_ID")) }}{{- $env = merge (deepCopy $env) (dict "ELITEA_AI_PROJECT_ID" $aiProjectId) }}{{- end -}}
{{- $env | toJson -}}
{{- end }}

{{- /*
  elitea.upgrade.mainSecrets — the Secret references of the job, as JSON. What the
  migrate Job read, and the vault master key (not with a key ring: that is a
  file mount): the upgrade opens sealed secrets to check them and to convert
  their digests.

  With the pooler on, main.secrets.DATABASE_URL points elitea-main at it, and
  that entry must NOT reach the job: the pool is sized for requests, and the
  upgrade copies and renames databases, which no pooled session can do. The job
  keeps the direct DSN of postgresql.existingSecret.
*/ -}}
{{- define "elitea.upgrade.mainSecrets" -}}
{{- $secrets := .Values.main.secrets | default dict -}}
{{- $pg := .Values.postgresql | default dict -}}
{{- if and (.Values.pgbouncer | default dict).enabled $pg.existingSecret }}
{{- $secrets = omit $secrets "DATABASE_URL" }}
{{- end }}
{{- /* Two roles (issue 2965): the job connects as the OWNER, which creates and owns every object, and reads the app role's user to grant it DML. */ -}}
{{- $ownerRef := include "elitea-main.ownerDatabaseRef" . }}
{{- if $ownerRef }}
{{- $secrets = merge (omit $secrets "DATABASE_URL" "DATABASE_OWNER_URL") (dict "DATABASE_URL" (fromJson $ownerRef)) }}
{{- if $pg.existingSecret }}
{{- $secrets = merge (deepCopy $secrets) (dict "ELITEA_APP_DATABASE_URL" (dict "secretName" $pg.existingSecret "key" (required "postgresql.key is required when postgresql.existingSecret is set" $pg.key))) }}
{{- end }}
{{- end }}
{{- if and $pg.existingSecret (not (hasKey $secrets "DATABASE_URL")) }}
{{- $secrets = merge (deepCopy $secrets) (dict "DATABASE_URL" (dict "secretName" $pg.existingSecret "key" (required "postgresql.key is required when postgresql.existingSecret is set" $pg.key))) }}
{{- end }}
{{- $secrets = omit $secrets "DATABASE_OWNER_URL" }}
{{- /* The gateway's and the scheduler's narrow roles (issues 2966, 3579): only the user of each DSN is read, to grant the role its tables. */ -}}
{{- with include "elitea.databaseRoles.gatewayRef" . }}
{{- $secrets = merge (omit $secrets "ELITEA_GATEWAY_DATABASE_URL") (dict "ELITEA_GATEWAY_DATABASE_URL" (fromJson .)) }}
{{- end }}
{{- with include "elitea.databaseRoles.schedulerRef" . }}
{{- $secrets = merge (omit $secrets "ELITEA_SCHEDULER_DATABASE_URL") (dict "ELITEA_SCHEDULER_DATABASE_URL" (fromJson .)) }}
{{- end }}
{{- /* The vault master key. optional: a deployment with no key reads none, and step A1 of a conversion refuses the missing input. */ -}}
{{- $masterKeyRef := include "elitea-main.masterKeyRef" . }}
{{- if and $masterKeyRef (not (hasKey $secrets "SECRETS_MASTER_KEY")) }}
{{- $master := fromJson $masterKeyRef }}
{{- $_ := set $master "optional" true }}
{{- $secrets = merge (deepCopy $secrets) (dict "SECRETS_MASTER_KEY" $master) }}
{{- end }}
{{- $secrets | toJson -}}
{{- end }}

{{- /*
  elitea.upgrade.ownEnv — the variables that the upgrade job decides itself,
  as a JSON list. A main.env or main.secrets entry of one of these names is a
  second writer and is dropped, and the environment that is taken over from the
  elitea-main Deployment (elitea.upgrade.mainPod) never brings one in: the job
  has its own value, or on purpose none. DATABASE_OWNER_URL is on the list because
  the job connects as the owner through DATABASE_URL and is never given the
  second owner seam.
*/ -}}
{{- define "elitea.upgrade.ownEnv" -}}
{{- list "ELITEA_UPGRADE_ADMIN_DATABASE_URL" "ELITEA_UPGRADE_RELEASE" "ELITEA_UPGRADE_LAST_STOP" "ELITEA_UPGRADE_COMPONENTS" "ELITEA_UPGRADE_OPEN_REPLICAS" "ELITEA_UPGRADE_OPEN_WAVES" "ELITEA_UPGRADE_OPEN_IMAGES" "ELITEA_UPGRADE_VERIFY_IMAGES" "ELITEA_UPGRADE_OPEN_CRONJOBS" "ELITEA_UPGRADE_EXEMPT" "ELITEA_UPGRADE_WINDOW_MAX_SECONDS" "ELITEA_UPGRADE_DRAIN_RUNS_SECONDS" "ELITEA_UPGRADE_KEEP_DAYS" "AGENTSTATE_DATABASE_URL" "ELITEA_WORKER_DATABASE_URL" "ELITEA_DEEPWIKI_DATABASE_URL" "ELITEA_INVENTORY_DATABASE_URL" "GATEWAY_NATS_URL" "ELITEA_RUNTIME_NATS_URL" "ELITEA_VAULT_KEYRING_FILE" "ELITEA_KEYS_FILE" "DATABASE_OWNER_URL" | toJson -}}
{{- end }}

{{- /*
  elitea.upgrade.configDocs — the ConfigMaps of elitea-main that this chart
  renders, as JSON {name: document}. The upgrade is a hook and runs before the
  release's own objects exist, so the Job cannot read these; it reads a copy
  that is a hook one weight before it (main-config.yaml), rendered from the
  very same files.
*/ -}}
{{- define "elitea.upgrade.configDocs" -}}
{{- $ctx := . -}}
{{- $docs := dict -}}
{{- if $ctx.Values.main.enabled -}}
{{- range $f := list "configmap.yaml" "auth-config.yaml" "audit-export-sinks.yaml" "audit-export-targets.yaml" -}}
{{- $d := include (print $ctx.Template.BasePath "/main/" $f) $ctx | fromYaml -}}
{{- if eq (toString (get $d "kind")) "ConfigMap" -}}
{{- $_ := set $docs (get (get $d "metadata") "name") $d -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $docs | toJson -}}
{{- end }}

{{- define "elitea.upgrade.configCopyName" -}}{{ printf "%s-upgrade" . }}{{- end }}

{{- /*
  elitea.upgrade.mainPod — the pod spec of the elitea-main Deployment, as JSON,
  made fit for the upgrade Job: the self-check starts the server that will really
  run, so the Job takes what the Deployment has (the environment, the files, the
  init containers that prepare them) from the Deployment's own manifest and
  cannot drift from it. What is changed:

    * a ConfigMap that this chart renders is read from its hook copy;
    * every other ConfigMap or Secret volume is optional: a Secret that
      cert-manager makes does not exist yet on a first upgrade, and a missing
      one then shows as the error of the feature that lacks it and does not
      hold the pod.
*/ -}}
{{- define "elitea.upgrade.mainPod" -}}
{{- $ctx := . -}}
{{- $doc := dict -}}
{{- if $ctx.Values.main.enabled }}{{- $doc = include (print $ctx.Template.BasePath "/main/deployment.yaml") $ctx | fromYaml -}}{{- end -}}
{{- $pod := dig "spec" "template" "spec" (dict "containers" (list (dict "name" "elitea-main")) "volumes" (list)) $doc -}}
{{- $docs := include "elitea.upgrade.configDocs" $ctx | fromJson -}}
{{- range $vol := ($pod.volumes | default list) }}
{{- if $vol.secret }}{{- $_ := set $vol.secret "optional" true }}{{- end }}
{{- if $vol.configMap }}
{{- if hasKey $docs $vol.configMap.name }}{{- $_ := set $vol.configMap "name" (include "elitea.upgrade.configCopyName" $vol.configMap.name) }}
{{- else }}{{- $_ := set $vol.configMap "optional" true }}{{- end }}
{{- end }}
{{- end }}
{{- range $c := concat ($pod.initContainers | default list) $pod.containers }}
{{- range $from := ($c.envFrom | default list) }}
{{- if and $from.configMapRef (hasKey $docs $from.configMapRef.name) }}{{- $_ := set $from.configMapRef "name" (include "elitea.upgrade.configCopyName" $from.configMapRef.name) }}{{- end }}
{{- end }}
{{- end }}
{{- $pod | toJson -}}
{{- end }}

{{- /*
  elitea.upgrade.envAll / mountsAll / volumesAll / initAll / envFrom — what the
  upgrade container has: its own (the templates above and below) and, for the
  Job that runs the self-check ("stored"), everything the elitea-main pod has
  that the Job does not set itself. A name that both have keeps the Job's.
  render-upgrade-parity.sh holds the two together and lists every difference.
*/ -}}
{{- define "elitea.upgrade.envAll" -}}
{{- /* With the ConfigMap copy (stored) main.env is not rendered a second time: the copy is the Deployment's settings, derived values included, and an env entry wins over envFrom, so an empty main.env entry would clobber the derived one. */ -}}
{{- $own := include "elitea.upgrade.env" (dict "ctx" .ctx "stored" .stored "noMainEnv" .stored) | fromYamlArray -}}
{{- $out := $own -}}
{{- if .stored }}
{{- $have := dict -}}
{{- range $e := $own }}{{- $_ := set $have $e.name true }}{{- end }}
{{- range $n := (include "elitea.upgrade.ownEnv" .ctx | fromJsonArray) }}{{- $_ := set $have $n true }}{{- end }}
{{- $pod := include "elitea.upgrade.mainPod" .ctx | fromJson -}}
{{- range $e := (index $pod.containers 0).env }}
{{- if not (hasKey $have $e.name) }}{{- $out = append $out $e }}{{- end }}
{{- end }}
{{- end }}
{{- $out | toYaml -}}
{{- end }}

{{- define "elitea.upgrade.envFromAll" -}}
{{- if .stored }}
{{- $pod := include "elitea.upgrade.mainPod" .ctx | fromJson -}}
{{- with (index $pod.containers 0).envFrom }}{{ toYaml . }}{{- end }}
{{- end }}
{{- end }}

{{- define "elitea.upgrade.mountsAll" -}}
{{- $own := include "elitea.upgrade.volumeMounts" . | fromYamlArray -}}
{{- $out := $own -}}
{{- if .stored }}
{{- $name := dict -}}
{{- $path := dict -}}
{{- range $m := $own }}{{- $_ := set $name $m.name true }}{{- $_ := set $path $m.mountPath true }}{{- end }}
{{- $pod := include "elitea.upgrade.mainPod" .ctx | fromJson -}}
{{- range $m := (index $pod.containers 0).volumeMounts }}
{{- if not (or (hasKey $name $m.name) (hasKey $path $m.mountPath)) }}{{- $out = append $out $m }}{{- end }}
{{- end }}
{{- end }}
{{- $out | toYaml -}}
{{- end }}

{{- define "elitea.upgrade.volumesAll" -}}
{{- $own := include "elitea.upgrade.volumes" . | fromYamlArray -}}
{{- $out := $own -}}
{{- if .stored }}
{{- $have := dict -}}
{{- range $v := $own }}{{- $_ := set $have $v.name true }}{{- end }}
{{- $pod := include "elitea.upgrade.mainPod" .ctx | fromJson -}}
{{- range $v := ($pod.volumes | default list) }}
{{- if not (hasKey $have $v.name) }}{{- $out = append $out $v }}{{- end }}
{{- end }}
{{- end }}
{{- $out | toYaml -}}
{{- end }}

{{- /* The init containers of the elitea-main pod (they prepare the files the server reads), then the elitea-vector sidecar. */ -}}
{{- define "elitea.upgrade.initAll" -}}
{{- $out := list -}}
{{- $pod := include "elitea.upgrade.mainPod" .ctx | fromJson -}}
{{- range $c := ($pod.initContainers | default list) }}{{- $out = append $out $c }}{{- end }}
{{- if $.ctx.Values.vector.enabled }}
{{- range $c := (include "elitea.upgrade.sidecar" .ctx | fromYamlArray) }}{{- $out = append $out $c }}{{- end }}
{{- end }}
{{- if $out }}{{ dict "initContainers" $out | toYaml }}{{- end }}
{{- end }}

{{- /*
  elitea.upgrade.env — the container's env list. Takes (dict "ctx" $ "stored"
  <bool>): with stored true (the upgrade itself) the vector client dials the
  elitea-vector sidecar of the pod on localhost; without it, the Service.
*/ -}}
{{- define "elitea.upgrade.env" -}}
{{- $ctx := .ctx -}}
{{- $v := $ctx.Values -}}
{{- $env := include "elitea.upgrade.mainEnv" $ctx | fromJson -}}
{{- if .noMainEnv }}{{- $env = dict }}{{- end -}}
{{- $secrets := include "elitea.upgrade.mainSecrets" $ctx | fromJson -}}
{{- /* Only the upgrade job itself (stored) converts, opens sealed secrets and
       signs: the return, the watchdog, the open step and the clean-up never read
       the vault master key, so they do not get it. */ -}}
{{- if not .stored }}{{- $secrets = omit $secrets "SECRETS_MASTER_KEY" }}{{- end }}
{{- /* What this template sets itself: a main.env or main.secrets entry of the same name would be a second writer. */ -}}
{{- range $key := (include "elitea.upgrade.ownEnv" $ctx | fromJsonArray) }}
{{- $env = omit $env $key }}
{{- $secrets = omit $secrets $key }}
{{- end }}
{{- range $key := list "GATEWAY_NATS_TLS_CA_FILE" "GATEWAY_NATS_TLS_CERT_FILE" "GATEWAY_NATS_TLS_KEY_FILE" "ELITEA_RUNTIME_NATS_TLS_CA_FILE" "ELITEA_RUNTIME_NATS_TLS_CERT_FILE" "ELITEA_RUNTIME_NATS_TLS_KEY_FILE" }}
{{- $env = omit $env $key }}
{{- $secrets = omit $secrets $key }}
{{- end }}
{{- $vectorClient := or (include "elitea-vector.mainClientEnabled" $ctx) (get $env "ELITEA_VECTOR_GRPC_TARGET") }}
{{- if include "elitea-vector.mainClientEnabled" $ctx }}
{{- range $key := list "ELITEA_VECTOR_GRPC_TARGET" "ELITEA_VECTOR_GRPC_CLIENT_CERT_FILE" "ELITEA_VECTOR_GRPC_CLIENT_KEY_FILE" "ELITEA_VECTOR_GRPC_CA_FILE" "ELITEA_VECTOR_GRPC_SERVER_NAME" }}
{{- $env = omit $env $key }}
{{- end }}
{{- end }}
{{- range $key, $value := $env }}
{{- if not (hasKey $secrets $key) }}
- name: {{ $key }}
  value: {{ $value | toString | quote }}
{{- end }}
{{- end }}
{{- range $name, $ref := $secrets }}
- name: {{ $name }}
  valueFrom:
    secretKeyRef:
      name: {{ $ref.secretName }}
      key: {{ $ref.key }}
      optional: {{ $ref.optional | default false }}
{{- end }}
{{- /* ── Where the job runs, for the fence and the open step ── */}}
- name: ELITEA_UPGRADE_RELEASE
  value: {{ $ctx.Release.Name | quote }}
- name: ELITEA_UPGRADE_COMPONENTS
  value: {{ include "elitea.upgrade.components" $ctx | quote }}
# What the fence reads (fence_k8s.go): the replica counts of the new manifest, the
# Deployments of the subcharts that it must leave running, and the workloads that stop
# last, by the names of this release (a fullnameOverride changes them).
- name: ELITEA_UPGRADE_OPEN_REPLICAS
  value: {{ (include "elitea.upgrade.replicas" $ctx | fromJson).deployments | toJson | quote }}
- name: ELITEA_UPGRADE_OPEN_WAVES
  value: {{ (include "elitea.upgrade.startPlan" $ctx | fromJson).waves | toJson | quote }}
- name: ELITEA_UPGRADE_OPEN_IMAGES
  value: {{ (include "elitea.upgrade.startPlan" $ctx | fromJson).images | toJson | quote }}
- name: ELITEA_UPGRADE_OPEN_CRONJOBS
  value: {{ include "elitea.upgrade.cronJobs" $ctx | quote }}
- name: ELITEA_UPGRADE_VERIFY_IMAGES
  value: {{ ternary "true" "false" (ne (toString (dig "verifyImages" true ($v.upgrade | default dict))) "false") | quote }}
- name: ELITEA_UPGRADE_EXEMPT
  value: {{ (include "elitea.upgrade.replicas" $ctx | fromJson).exempt | join "," | quote }}
- name: ELITEA_UPGRADE_LAST_STOP
  value: {{ list (include "elitea-main.fullname" $ctx) (include "elitea-scheduler.fullname" $ctx) (include "elitea-pgbouncer.fullname" $ctx) | join "," | quote }}
- name: ELITEA_UPGRADE_WINDOW_MAX_SECONDS
  value: {{ include "elitea.integer" (dict "field" "upgrade.window.maxSeconds" "value" (dig "window" "maxSeconds" 14400 ($v.upgrade | default dict)) "min" 600 "max" 604800) | quote }}
- name: ELITEA_UPGRADE_DRAIN_RUNS_SECONDS
  value: {{ include "elitea.integer" (dict "field" "upgrade.drain.runsSeconds" "value" (dig "drain" "runsSeconds" 600 ($v.upgrade | default dict)) "min" 0 "max" 86400) | quote }}
- name: ELITEA_UPGRADE_KEEP_DAYS
  value: {{ include "elitea.integer" (dict "field" "upgrade.keepDays" "value" (dig "keepDays" 14 ($v.upgrade | default dict)) "min" 1 "max" 3650) | quote }}
{{- /* ── The administrator DSN. optional: a converted or a new database needs none. ── */}}
{{- with include "elitea.upgrade.admin" $ctx }}
{{- $admin := . | fromJson }}
- name: ELITEA_UPGRADE_ADMIN_DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ $admin.name }}
      key: {{ $admin.key }}
      optional: true
{{- end }}
{{- /* ── The agent-state database, as the retired agent-state Job read it ── */}}
{{- if include "elitea.upgrade.agentState" $ctx }}
{{- $ownerRef := include "elitea.databaseRoles.agentStateOwnerRef" $ctx }}
{{- $state := $v.agentStateMigrations.databaseSecret }}
{{- if $ownerRef }}
{{- $owner := fromJson $ownerRef }}
- name: AGENTSTATE_DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ $owner.name }}
      key: {{ $owner.key }}
      optional: false
# Only its user is read: the role the job grants (issue 2966).
- name: ELITEA_WORKER_DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ $state.name }}
      key: {{ $state.key }}
      optional: false
{{- else }}
- name: AGENTSTATE_DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ $state.name }}
      key: {{ $state.key }}
      optional: false
{{- end }}
{{- end }}
{{- /* ── The sub-application hosts that keep their own database ── */}}
{{- range $p := list (dict "provider" "deepwiki" "urlKey" "ELITEA_DEEPWIKI_DATABASE_URL") (dict "provider" "inventory" "urlKey" "ELITEA_INVENTORY_DATABASE_URL") }}
{{- if (index $v $p.provider).enabled }}
{{- $ref := get (fromJson (include "elitea.provider.migrateDatabaseSecret" (dict "ctx" $ctx "provider" $p.provider "urlKey" $p.urlKey))) $p.urlKey }}
{{- if $ref }}
- name: {{ $p.urlKey }}
  valueFrom:
    secretKeyRef:
      name: {{ $ref.secretName }}
      key: {{ $ref.key }}
      optional: true
{{- end }}
{{- end }}
{{- end }}
{{- /* ── The vault key ring and the signing keys: read-only file mounts ── */}}
{{- if and .stored (include "elitea-main.vaultKeyringEnabled" $ctx) }}
- name: ELITEA_VAULT_KEYRING_FILE
  value: {{ include "elitea-main.vaultKeyringFile" $ctx | quote }}
{{- end }}
{{- if and .stored (include "elitea-main.signingKeysEnabled" $ctx) }}
- name: ELITEA_KEYS_FILE
  value: {{ include "elitea-main.signingKeysFile" $ctx | quote }}
{{- end }}
{{- /* ── NATS: the two identities (the gateway's, for the budget counters; the runtime's, for the command streams) ── */}}
{{- if $v.llmGateway.enabled }}
{{- $gwRef := get ($v.llmGateway.secrets | default dict) "GATEWAY_NATS_URL" }}
- name: GATEWAY_NATS_URL
  {{- if $gwRef }}
  valueFrom:
    secretKeyRef:
      name: {{ $gwRef.secretName }}
      key: {{ $gwRef.key }}
      optional: true
  {{- else }}
  value: {{ get ($v.llmGateway.env | default dict) "GATEWAY_NATS_URL" | default (include "elitea.natsUrl" $ctx) | quote }}
  {{- end }}
{{- if $v.natsClient.tls.enabled }}
- name: GATEWAY_NATS_TLS_CA_FILE
  value: {{ include "elitea.natsClientFile" (dict "file" "ca.crt" "ctx" $ctx) }}
- name: GATEWAY_NATS_TLS_CERT_FILE
  value: {{ include "elitea.natsClientFile" (dict "file" "tls.crt" "ctx" $ctx) }}
- name: GATEWAY_NATS_TLS_KEY_FILE
  value: {{ include "elitea.natsClientFile" (dict "file" "tls.key" "ctx" $ctx) }}
{{- end }}
{{- end }}
{{- if and .stored ($v.main.runtime | default dict).enabled }}
- name: ELITEA_RUNTIME_NATS_URL
  value: {{ include "elitea-main.runtimeNatsUrl" $ctx | quote }}
{{- if $v.natsClient.tls.enabled }}
- name: ELITEA_RUNTIME_NATS_TLS_CA_FILE
  value: {{ printf "%s/ca.crt" (include "elitea-main.runtimeNatsMountPath" $ctx) | quote }}
- name: ELITEA_RUNTIME_NATS_TLS_CERT_FILE
  value: {{ printf "%s/tls.crt" (include "elitea-main.runtimeNatsMountPath" $ctx) | quote }}
- name: ELITEA_RUNTIME_NATS_TLS_KEY_FILE
  value: {{ printf "%s/tls.key" (include "elitea-main.runtimeNatsMountPath" $ctx) | quote }}
{{- end }}
{{- end }}
{{- /* ── elitea-vector: the administrator client of elitea-main (ADR-0031 decision 4) ── */}}
{{- if and .stored (include "elitea-vector.mainClientEnabled" $ctx) }}
{{- $mount := $v.vector.mainClient.mountPath }}
- name: ELITEA_VECTOR_GRPC_TARGET
  {{- if .stored }}
  # The elitea-vector sidecar of this pod, the NEW image: the old Deployment has no stamp call.
  value: {{ printf "127.0.0.1:%v" $v.vector.service.port | quote }}
  {{- else }}
  value: {{ include "elitea-vector.grpcTarget" $ctx | quote }}
  {{- end }}
- name: ELITEA_VECTOR_GRPC_CLIENT_CERT_FILE
  value: {{ printf "%s/tls.crt" $mount | quote }}
- name: ELITEA_VECTOR_GRPC_CLIENT_KEY_FILE
  value: {{ printf "%s/tls.key" $mount | quote }}
- name: ELITEA_VECTOR_GRPC_CA_FILE
  value: {{ printf "%s/ca.crt" $mount | quote }}
# The certificate names the Service, not the address the job dials.
- name: ELITEA_VECTOR_GRPC_SERVER_NAME
  value: {{ $v.vector.service.name | quote }}
{{- end }}
{{- end }}

{{- /*
  elitea.upgrade.volumeMounts / elitea.upgrade.volumes — the files of the job.
  Every Secret that this chart or cert-manager makes is optional (see the top of
  this file). Takes (dict "ctx" $ "stored" <bool>). The key ring, the signing
  keys, the runtime NATS identity and the vector client certificate are for the
  upgrade job itself (stored): the return, the watchdog, the open step and the
  clean-up do not mount them.
*/ -}}
{{- define "elitea.upgrade.volumeMounts" -}}
{{- $ctx := .ctx -}}
{{- $v := $ctx.Values -}}
- name: tmp
  mountPath: /tmp
{{- if and .stored (include "elitea-main.vaultKeyringEnabled" $ctx) }}
- name: vault-keyring
  mountPath: {{ $v.vault.keyring.mountPath | default "/etc/elitea/vault-keyring" }}
  readOnly: true
{{- end }}
{{- if and .stored (include "elitea-main.signingKeysEnabled" $ctx) }}
- name: signing-keys
  mountPath: {{ ($v.main.keys.mountPath | default "/etc/elitea/signing-keys") }}
  readOnly: true
{{- end }}
{{- if and $v.natsClient.tls.enabled $v.llmGateway.enabled }}
{{- include "elitea.natsClientVolumeMount" $ctx | nindent 0 }}
{{- end }}
{{- if and .stored $v.natsClient.tls.enabled ($v.main.runtime | default dict).enabled }}
- name: runtime-nats-client-tls
  mountPath: {{ include "elitea-main.runtimeNatsMountPath" $ctx }}
  readOnly: true
{{- end }}
{{- if and .stored (include "elitea-vector.mainClientEnabled" $ctx) }}
- name: vector-client-material
  mountPath: {{ $v.vector.mainClient.mountPath }}
  readOnly: true
{{- else if and .stored $v.main.fileConfig.vectorClientMaterial.enabled }}
- name: vector-client-material
  mountPath: {{ $v.main.fileConfig.vectorClientMaterial.mountPath }}
  readOnly: true
{{- end }}
{{- end }}

{{- define "elitea.upgrade.volumes" -}}
{{- $ctx := .ctx -}}
{{- $v := $ctx.Values -}}
- name: tmp
  emptyDir: {}
{{- if and .stored (include "elitea-main.vaultKeyringEnabled" $ctx) }}
- name: vault-keyring
  secret:
    secretName: {{ $v.vault.keyring.existingSecret }}
    optional: true
    defaultMode: {{ include "elitea-main.secretMode" (dict "ctx" $ctx "field" "vault.keyring.defaultMode" "value" ($v.vault.keyring.defaultMode | default 288)) }}
    items:
      - key: {{ $v.vault.keyring.key | default "keyring.json" }}
        path: {{ $v.vault.keyring.key | default "keyring.json" }}
{{- end }}
{{- if and .stored (include "elitea-main.signingKeysEnabled" $ctx) }}
- name: signing-keys
  secret:
    secretName: {{ $v.main.keys.existingSecret }}
    optional: true
    defaultMode: {{ include "elitea-main.secretMode" (dict "ctx" $ctx "field" "main.keys.defaultMode" "value" ($v.main.keys.defaultMode | default 288)) }}
    items:
      - key: {{ $v.main.keys.key | default "keys.json" }}
        path: {{ $v.main.keys.key | default "keys.json" }}
{{- end }}
{{- if and $v.natsClient.tls.enabled $v.llmGateway.enabled }}
- name: nats-client-tls
  secret:
    secretName: {{ printf "%s-nats-client-tls" (include "elitea-llm-gateway.fullname" $ctx) }}
    optional: true
{{- end }}
{{- if and .stored $v.natsClient.tls.enabled ($v.main.runtime | default dict).enabled }}
- name: runtime-nats-client-tls
  secret:
    secretName: {{ printf "%s-runtime-nats-client-tls" (include "elitea-main.fullname" $ctx) }}
    optional: true
{{- end }}
{{- if and .stored (include "elitea-vector.mainClientEnabled" $ctx) }}
- name: vector-client-material
  secret:
    secretName: {{ $v.vector.mainClient.secretName }}
    optional: true
    defaultMode: {{ include "elitea-main.secretMode" (dict "ctx" $ctx "field" "vector.mainClient.defaultMode" "value" $v.vector.mainClient.defaultMode) }}
{{- else if and .stored $v.main.fileConfig.vectorClientMaterial.enabled }}
- name: vector-client-material
  {{- with $v.main.fileConfig.vectorClientMaterial.volume }}
  {{- toYaml . | nindent 2 }}
  {{- else }}
  secret:
    secretName: {{ required "fileConfig.vectorClientMaterial.enabled=true needs secretName or volume" $v.main.fileConfig.vectorClientMaterial.secretName }}
    optional: true
    defaultMode: {{ include "elitea-main.secretMode" (dict "ctx" $ctx "field" "main.fileConfig.vectorClientMaterial.defaultMode" "value" $v.main.fileConfig.vectorClientMaterial.defaultMode) }}
  {{- end }}
{{- end }}
{{- if and .stored $v.vector.enabled }}
- name: vector-server-tls
  secret:
    secretName: {{ $v.vector.mtls.serverSecretName }}
    optional: true
    defaultMode: 0440
- name: vector-client-tls
  secret:
    secretName: {{ $v.vector.mtls.clientSecretName }}
    optional: true
    defaultMode: 0440
- name: vector-qdrant-api-key
  secret:
    secretName: {{ $v.vector.qdrant.apiKeySecret.name }}
    optional: true
    defaultMode: 0440
    items:
      - key: {{ $v.vector.qdrant.apiKeySecret.key }}
        path: api-key
{{- if and (not (include "elitea-vector.qdrantTls" $ctx)) $v.vector.qdrant.external.caSecretName }}
- name: vector-qdrant-ca
  secret:
    secretName: {{ $v.vector.qdrant.external.caSecretName }}
    optional: true
    items:
      - key: ca.crt
        path: ca.crt
{{- end }}
{{- end }}
{{- end }}

{{- /*
  elitea.upgrade.sidecar — the NEW elitea-vector, as a native sidecar
  (initContainers with restartPolicy Always, Kubernetes 1.29), for the pass that
  stamps the GUID keys on the vector points. The old elitea-vector Deployment
  has no stamp call and runs while the window needs it, so the pod brings its
  own, on localhost, against the same Qdrant. It mirrors containers[0] of
  templates/vector/deployment.yaml; render-upgrade.sh fails when the two
  environments differ in anything but the listen addresses.

  No startup probe, on purpose: on a new install or on a converted database the
  Secrets here do not exist (they are optional) and the sidecar cannot start.
  A sidecar with a startup probe that never passes would hold the pod in Init
  for good. The job waits for the sidecar itself, and only when it needs it.
*/ -}}
{{- define "elitea.upgrade.sidecar" -}}
{{- $ctx := . -}}
{{- $v := $ctx.Values -}}
{{- $external := not (include "elitea-vector.qdrantTls" $ctx) }}
- name: elitea-vector
  image: "{{ $v.vector.image.repository }}:{{ $v.vector.image.tag | default $v.image.tag }}"
  imagePullPolicy: {{ $v.vector.image.pullPolicy }}
  restartPolicy: Always
  {{- with $v.vector.securityContext }}
  securityContext:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  env:
    # The traces of the platform are not this pod's business.
    - name: OTEL_SDK_DISABLED
      value: "true"
    # Loopback only: nothing but the job of this pod dials it. The health port
    # is plain HTTP, as in the Deployment.
    - name: ELITEA_VECTOR_GRPC_ADDR
      value: {{ printf "127.0.0.1:%v" $v.vector.service.port | quote }}
    - name: ELITEA_VECTOR_HEALTH_ADDR
      value: {{ printf "0.0.0.0:%v" $v.vector.healthPort | quote }}
    - name: ELITEA_VECTOR_TLS_CERT_FILE
      value: {{ $v.vector.mtls.mountPath }}/tls.crt
    - name: ELITEA_VECTOR_TLS_KEY_FILE
      value: {{ $v.vector.mtls.mountPath }}/tls.key
    - name: ELITEA_VECTOR_TLS_CLIENT_CA_FILE
      value: {{ $v.vector.mtls.mountPath }}/ca.crt
    - name: ELITEA_VECTOR_CLIENT_CERT_FILE
      value: {{ $v.vector.mtls.clientMountPath }}/tls.crt
    - name: ELITEA_VECTOR_CLIENT_KEY_FILE
      value: {{ $v.vector.mtls.clientMountPath }}/tls.key
    - name: ELITEA_VECTOR_ADMIN_IDENTITIES
      value: {{ include "elitea-vector.adminIdentities" $ctx | quote }}
    - name: ELITEA_VECTOR_INTROSPECTION_URL
      value: {{ include "elitea-vector.introspectionUrl" $ctx | quote }}
    - name: ELITEA_VECTOR_INTROSPECTION_CA_FILE
      value: {{ $v.vector.mtls.clientMountPath }}/ca.crt
    {{- with $v.vector.introspection.serverName }}
    - name: ELITEA_VECTOR_INTROSPECTION_SERVER_NAME
      value: {{ . | quote }}
    {{- end }}
    - name: ELITEA_VECTOR_INTROSPECTION_TIMEOUT_MS
      value: {{ $v.vector.introspection.timeoutMs | toString | quote }}
    - name: ELITEA_VECTOR_QDRANT_URL
      value: {{ include "elitea-vector.qdrantUrl" $ctx | quote }}
    - name: ELITEA_VECTOR_QDRANT_API_KEY_FILE
      value: /etc/elitea-vector/qdrant/api-key
    - name: ELITEA_VECTOR_MAX_MESSAGE_BYTES
      value: {{ $v.vector.limits.maxMessageBytes | int64 | toString | quote }}
    - name: ELITEA_VECTOR_MAX_PARALLEL_UPSERTS
      value: {{ $v.vector.limits.maxParallelUpserts | int64 | toString | quote }}
    - name: ELITEA_VECTOR_COLLECTION_REPLICATION_FACTOR
      value: {{ $v.vector.collection.replicationFactor | toString | quote }}
    - name: ELITEA_VECTOR_COLLECTION_SHARD_NUMBER
      value: {{ $v.vector.collection.shardNumber | toString | quote }}
    - name: ELITEA_VECTOR_ALLOWED_SPACES
      value: {{ join "," ($v.vector.allowedSpaces | default list) | quote }}
    {{- if and $external $v.vector.qdrant.external.caSecretName }}
    - name: SSL_CERT_FILE
      value: /etc/elitea-vector/qdrant-ca/ca.crt
    {{- else if include "elitea-vector.qdrantTls" $ctx }}
    - name: SSL_CERT_FILE
      value: {{ $v.vector.mtls.mountPath }}/ca.crt
    {{- end }}
  volumeMounts:
    - name: vector-server-tls
      mountPath: {{ $v.vector.mtls.mountPath }}
      readOnly: true
    - name: vector-client-tls
      mountPath: {{ $v.vector.mtls.clientMountPath }}
      readOnly: true
    - name: vector-qdrant-api-key
      mountPath: /etc/elitea-vector/qdrant
      readOnly: true
    {{- if and $external $v.vector.qdrant.external.caSecretName }}
    - name: vector-qdrant-ca
      mountPath: /etc/elitea-vector/qdrant-ca
      readOnly: true
    {{- end }}
  {{- with $v.vector.resources }}
  resources:
    {{- toYaml . | nindent 4 }}
  {{- end }}
{{- end }}

{{- /*
  elitea.upgrade.podSpec — the pod spec shared by every upgrade workload, from
  restartPolicy on. Takes (dict "ctx" $ "args" <list> "stored" <bool>).
  `stored` is true for the upgrade job itself, which carries the vector sidecar.
*/ -}}
{{- define "elitea.upgrade.podSpec" -}}
{{- $ctx := .ctx -}}
{{- $v := $ctx.Values -}}
{{- $own := include "elitea.upgrade.serviceAccountName" $ctx -}}
restartPolicy: Never
# Time to write the run record after SIGTERM. The program does not start a
# return on SIGTERM (a repeated `helm upgrade` or a drained node sends it): the
# next instance resumes from the record.
terminationGracePeriodSeconds: 180
{{- if .noApi }}
# The cleanup only talks to the databases and the stores: no token (#2953).
automountServiceAccountToken: false
{{- else }}
# The fence scales workloads and reads pods through the Kubernetes API (the
# Role in rbac.yaml), so this pod keeps its token. This is a deliberate
# exception to #2953, and it is listed in render-service-account-tokens.sh.
automountServiceAccountToken: true
{{- end }}
{{- /* main.migrations.serviceAccountName is for a cloud identity (the bucket, IAM database login): the job runs as it, and the Role is bound to it as well. */}}
serviceAccountName: {{ $v.main.migrations.serviceAccountName | default $own }}
{{- include "elitea.imagePullSecrets" (dict "local" $v.main.imagePullSecrets "global" $v.image.pullSecrets) | nindent 0 }}
{{- with $v.main.podSecurityContext }}
securityContext:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- if .stored }}
{{- include "elitea.upgrade.initAll" (dict "ctx" $ctx) | nindent 0 }}
{{- end }}
containers:
  - name: elitea-upgrade
    # The same image as elitea-main by default: the one image carries
    # /elitea-main and /elitea-migrate.
    image: {{ include "elitea.upgrade.image" $ctx | quote }}
    imagePullPolicy: {{ $v.main.image.pullPolicy }}
    {{- with $v.main.securityContext }}
    securityContext:
      {{- toYaml . | nindent 6 }}
    {{- end }}
    command: ["/elitea-migrate"]
    args:
      {{- range (concat (list "upgrade") .args) }}
      - {{ . | quote }}
      {{- end }}
    # Rendered from main.env and the Secrets, not from the ConfigMap: this is
    # a hook, and the ConfigMap of the release does not exist before it runs.
    {{- with include "elitea.upgrade.envFromAll" (dict "ctx" $ctx "stored" .stored) }}
    envFrom:
      {{- . | nindent 6 }}
    {{- end }}
    env:
      {{- include "elitea.upgrade.envAll" (dict "ctx" $ctx "stored" .stored) | nindent 6 }}
    resources:
      {{- /* The upgrade runs the conversion (8 units at once), the object copy, the row counts and a whole elitea-main for the self-check: not the DDL-only migrate job that main.migrations.resources was sized for. */}}
      {{- toYaml (dig "resources" $v.main.migrations.resources ($v.upgrade | default dict)) | nindent 6 }}
    volumeMounts:
      {{- include "elitea.upgrade.mountsAll" (dict "ctx" $ctx "stored" .stored) | nindent 6 }}
volumes:
  {{- include "elitea.upgrade.volumesAll" (dict "ctx" $ctx "stored" .stored) | nindent 2 }}
{{- /*
  Where the upgrade pods run. They have their own values (upgrade.nodeSelector,
  upgrade.tolerations, upgrade.priorityClassName), and use elitea-main's
  nodeSelector and tolerations only while the upgrade's own are not set: the
  job must not be tied to the node pool of the servers it stops.
*/ -}}
{{- with (include "elitea.upgrade.nodeSelector" $ctx | fromYaml) }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with (include "elitea.upgrade.tolerations" $ctx | fromJsonArray) }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with (include "elitea.upgrade.priorityClassName" $ctx) }}
priorityClassName: {{ . | quote }}
{{- end }}
{{- end }}

{{- define "elitea.upgrade.nodeSelector" -}}
{{- $u := .Values.upgrade | default dict -}}
{{- $sel := $u.nodeSelector | default dict -}}
{{- if not $sel }}{{- $sel = .Values.main.nodeSelector | default dict }}{{- end -}}
{{- toYaml $sel -}}
{{- end }}

{{- define "elitea.upgrade.tolerations" -}}
{{- $u := .Values.upgrade | default dict -}}
{{- $tol := $u.tolerations | default list -}}
{{- if not $tol }}{{- $tol = .Values.main.tolerations | default list }}{{- end -}}
{{- toJson $tol -}}
{{- end }}

{{- define "elitea.upgrade.priorityClassName" -}}
{{- $u := .Values.upgrade | default dict -}}
{{- $u.priorityClassName | default (dig "priorityClassName" "" .Values.main) -}}
{{- end }}

{{- /*
  elitea.upgrade.validate — render-time refusals, run from rbac.yaml (which
  renders whenever the upgrade does).
*/ -}}
{{- define "elitea.upgrade.validate" -}}
{{- $u := .Values.upgrade | default dict -}}
{{- $np := $u.networkPolicy | default dict -}}
{{- $api := $u.kubernetesApi | default dict -}}
{{- include "elitea.upgrade.admin" . -}}
{{- if $np.enabled -}}
{{- if and (not $api.egress) (not $api.cilium) -}}
{{- fail "upgrade.networkPolicy.enabled is true and upgrade.kubernetesApi.egress is empty. The upgrade pods call the Kubernetes API server to stop and start the servers of the release, and this policy would block it. List the API server's endpoint addresses (kubectl get endpointslice -n default -l kubernetes.io/service-name=kubernetes), each as a /32 (or /128), and the port in upgrade.kubernetesApi.ports; or, on Cilium, set upgrade.kubernetesApi.cilium=true." -}}
{{- end -}}
{{- range ($api.egress | default list) -}}
{{- if not (regexMatch "^([0-9]{1,3}\\.){3}[0-9]{1,3}/[0-9]{1,2}$|^[0-9A-Fa-f:]+/[0-9]{1,3}$" (toString .)) -}}
{{- fail (printf "upgrade.kubernetesApi.egress holds %q, which is not a CIDR: write each API server endpoint address with its prefix, e.g. 10.0.0.2/32 (or /128)." (toString .)) -}}
{{- end -}}
{{- end -}}
{{- if and $api.egress (not $api.ports) -}}
{{- fail "upgrade.kubernetesApi.ports is empty: name the API server endpoints' port (6443 on many clusters, 443 on others)." -}}
{{- end -}}
{{- end -}}
{{- end }}
