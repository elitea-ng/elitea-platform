{{/*
Cross-component helpers. Everything here answers a question more than one
component asks, which is the same rule that decides what lives at the top of
values.yaml.
*/}}

{{/*
An in-cluster service address, namespace-relative by default.

`namespace: ""` means THIS release's namespace, which is the only default a
chart installable into any namespace can honestly have. A hardcoded namespace
in a shipped default is worse than a missing one: installing into `elitea-prod`
while the default still says `.elitea.svc` silently points the new release at
another environment's NATS — sharing its budget counters and rate
limits — and nothing reports it as a misconfiguration.

Usage: {{ include "elitea.serviceHost" (dict "svc" .Values.natsClient "ctx" .) }}
*/}}
{{- define "elitea.serviceHost" -}}
{{- $svc := .svc -}}
{{- $ns := $svc.namespace | default .ctx.Release.Namespace -}}
{{- printf "%s.%s.svc.cluster.local" $svc.service $ns -}}
{{- end }}

{{- define "elitea.serviceAddr" -}}
{{- $svc := .svc -}}
{{- printf "%s:%v" (include "elitea.serviceHost" .) $svc.port -}}
{{- end }}

{{/*
elitea.eventsNatsUrl — the NATS URL elitea-main's live-update plane
(ELITEA_EVENTS_NATS_URL) gets when main.env does not state one: the SAME
effective NATS the LLM gateway uses, because the gateway publishes
budget.soft_alert onto the subject the project SSE stream reads. Deriving it
from the `natsClient` block alone, while the gateway honours an explicit
llmGateway.env.GATEWAY_NATS_URL, sent main to a host that may not exist
(CrashLoop: a configured but unreachable NATS stops elitea-main) and split
soft alerts onto a broker nobody streams from.

Order: llmGateway.env.GATEWAY_NATS_URL (gateway enabled), then
scheduler.env.GATEWAY_NATS_URL (scheduler enabled), then the `natsClient` block.
Empty when none names a NATS — elitea-main then runs with no live-update plane.

A GATEWAY_NATS_URL the gateway reads from a Secret (llmGateway.secrets) is not
visible here, so elitea-main.validateEventsNats refuses that shape unless main
names its own URL too.
*/}}
{{- define "elitea.eventsNatsUrl" -}}
{{- $gw := .Values.llmGateway.env | default dict -}}
{{- $sched := .Values.scheduler.env | default dict -}}
{{- if and .Values.llmGateway.enabled (get $gw "GATEWAY_NATS_URL") -}}
{{- get $gw "GATEWAY_NATS_URL" -}}
{{- else if and .Values.scheduler.enabled (get $sched "GATEWAY_NATS_URL") -}}
{{- get $sched "GATEWAY_NATS_URL" -}}
{{- else if .Values.natsClient.service -}}
{{- include "elitea.natsUrl" . -}}
{{- end -}}
{{- end }}

{{/*
elitea.natsUrl — the URL every component gets from the `natsClient` block:
tls:// when natsClient.tls.enabled (the NATS server requires TLS, #1076), nats://
only in the acknowledged plaintext posture. Never a credential.
*/}}
{{- define "elitea.natsUrl" -}}
{{- printf "%s://%s" (ternary "tls" "nats" (.Values.natsClient.tls.enabled | default false)) (include "elitea.serviceAddr" (dict "svc" .Values.natsClient "ctx" .)) -}}
{{- end }}

{{/*
elitea.natsClientFile — one file of the mounted NATS client certificate
(ca.crt, tls.crt or tls.key). Each component writes its three
<PREFIX>_NATS_TLS_*_FILE names literally in its own template. The code does
NOT name them literally: libs/go/natsconn builds them by concatenation
(EnvNames(prefix)), which the env-drift gate
(services/elitea-llm-gateway/scripts/env-drift-check.sh) cannot see. So
deploy/helm/tests/render-nats-security.sh reads every prefix the code passes
to natsconn and asserts the rendered chart sets all three names for it.
*/}}
{{- define "elitea.natsClientFile" -}}
{{- printf "%s/%s" (trimSuffix "/" .ctx.Values.natsClient.tls.mountPath) .file | quote -}}
{{- end }}

{{/*
elitea.natsClientVolumeMount / elitea.natsClientVolume — the client
certificate Secret (tls.crt, tls.key, ca.crt) cert-manager writes for one
component. A whole-directory mount: natsconn reads the files with
tls.LoadX509KeyPair / os.ReadFile on every handshake, so the Secret volume's
symlink swap on renewal is exactly what it should see.
*/}}
{{- define "elitea.natsClientVolumeMount" -}}
- name: nats-client-tls
  mountPath: {{ .Values.natsClient.tls.mountPath }}
  readOnly: true
{{- end }}

{{- define "elitea.natsClientVolume" -}}
- name: nats-client-tls
  secret:
    secretName: {{ .secretName }}
    {{- with .defaultMode }}
    defaultMode: {{ . }}
    {{- end }}
{{- end }}

{{/*
elitea-main.usesNats — "true" when elitea-main dials NATS at all: a URL from
its own env, from a Secret, or derived from the gateway / the `natsClient` block.
*/}}
{{- define "elitea-main.usesNats" -}}
{{- $env := .Values.main.env | default dict -}}
{{- if or (get $env "ELITEA_EVENTS_NATS_URL") (hasKey (.Values.main.secrets | default dict) "ELITEA_EVENTS_NATS_URL") (include "elitea.eventsNatsUrl" .) -}}
true
{{- end -}}
{{- end }}

{{/*
Image pull secrets, applied to every component's pod spec.

Defined here rather than per component because a private registry is a property
of the deployment, not of one service — and because a pull-secret setting that
is declared and read by nothing produces ImagePullBackOff on every pod while
the values file claims it is applied.
*/}}
{{- define "elitea.imagePullSecrets" -}}
{{- $all := concat (.local | default list) (.global | default list) -}}
{{- if $all }}
imagePullSecrets:
{{- range $all }}
  - name: {{ .name }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Chart-level labels, for resources that belong to the release rather than to any
one component (the database bootstrap, the guards). Component resources keep
their own <component>.labels helpers, so the labels an existing object carries
do not change.
*/}}
{{- define "elitea.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{ include "elitea.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "elitea.selectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
elitea.automountToken — "true" or "false" for automountServiceAccountToken,
from a component's serviceAccount block (#2953). Only the boolean true (or the
string "true") mounts the token; unset is false: the component does not call
the Kubernetes API.
*/}}
{{- define "elitea.automountToken" -}}
{{- ternary "true" "false" (eq (toString (dig "automountToken" false (. | default dict))) "true") -}}
{{- end }}

{{/*
elitea.aiProjectId — the ONE id of the platform's public ("shared") project.

# THE PROBLEM

The same project was named by four keys across this chart, and nothing checked
that they agreed:

  * `main.env.ELITEA_AI_PROJECT_ID` — the project whose configurations are
    public, and the schema the admin provider surface WRITES a shared
    credential into.
  * `llmGateway.env.ELITEA_AI_PROJECT_ID` — the schema the gateway RESOLVES a
    shared credential out of.
  * `web.env.VITE_PUBLIC_PROJECT_ID` — the id the SPA compares the selected
    project against.

Two different values do not produce an error. The credential is stored, listed,
reported healthy — and resolves for nobody. The SPA offers the shared models the
gateway cannot find. Every probe stays green, so the operator learns about it
from a user whose chat turn failed.

`deploy/helm/tests/render-llm-path.sh` compared the first two, over two
renders, and only because they used to be separate charts. They are one chart
now, so a template can see all three, and a check that runs at `helm template`
time runs for every operator rather than only in this repository's CI.

# THE RULE

Set `platform.aiProjectId` ONCE. Every component below takes it.

A values file that still sets a component key keeps working, as long as the
values AGREE — that is the whole backward-compatibility contract here, and it
covers every values file in this repository. Two that disagree stop the render
with the message below, which costs the operator one message instead of a
debugging session.

The value is a GUID. An old number is accepted only so that an upgrade of a
platform that still names its project by number can render: see
elitea.aiProjectGuid.

Returns "" when nothing names a project. "" is a real state, not a missing one:
with the Configurations plane off, elitea-main REFUSES to start when
ELITEA_AI_PROJECT_ID is present at all
(cmd/elitea-main/configurations_config.go), so this helper must never invent a
value for a deployment that did not ask for one.
*/}}
{{- define "elitea.aiProjectId" -}}
{{- $sources := list
      (dict "key" "platform.aiProjectId"                "value" ((.Values.platform | default dict).aiProjectId | default "" | toString))
      (dict "key" "main.env.ELITEA_AI_PROJECT_ID"       "value" (get (.Values.main.env | default dict) "ELITEA_AI_PROJECT_ID" | default "" | toString))
      (dict "key" "llmGateway.env.ELITEA_AI_PROJECT_ID" "value" (get (.Values.llmGateway.env | default dict) "ELITEA_AI_PROJECT_ID" | default "" | toString))
      (dict "key" "web.env.VITE_PUBLIC_PROJECT_ID"      "value" (get (.Values.web.env | default dict) "VITE_PUBLIC_PROJECT_ID" | default "" | toString))
-}}
{{- $chosen := "" -}}
{{- $chosenKey := "" -}}
{{- range $source := $sources -}}
{{- if $source.value -}}
{{- if not (regexMatch "^([1-9][0-9]*|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$" $source.value) -}}
{{- fail (printf "%s must be the GUID of the public project (lower case, with dashes), got %q. A project has no number any more (ADR-0068). Read the GUID of the project from the database (SELECT id, name FROM centry.project ORDER BY name) or from the Projects page of the admin area." $source.key $source.value) -}}
{{- end -}}
{{- if not $chosen -}}
{{- $chosen = $source.value -}}
{{- $chosenKey = $source.key -}}
{{- else if ne $chosen $source.value -}}
{{- fail (printf "%s=%s and %s=%s name different public projects, and they are ONE setting. elitea-main WRITES a shared credential into the schema of that project, the LLM gateway RESOLVES it out of the same schema, and the SPA decides which project is public with a third copy of the same id — so a disagreement stores a credential nobody can resolve, with every pod Ready and nothing logged. Set platform.aiProjectId once and remove the component keys." $chosenKey $chosen $source.key $source.value) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $chosen -}}
{{- end }}

{{/*
elitea.aiProjectGuid — the public project, only when it is a GUID.

A project is a GUID (ADR-0068). The value of `platform.aiProjectId` may still be
an OLD NUMBER on a platform that has not been upgraded yet: the upgrade job
reads it (templates/upgrade/_helpers.tpl) and elitea-main translates it with
the answer the upgrade stored. The LLM gateway and the SPA read the value
themselves and cannot translate, and the gateway refuses to start on a number,
so they get this helper: the GUID, or "" while the value is still a number.
After the upgrade, put the GUID in `platform.aiProjectId`; the log of
elitea-main names it.
*/}}
{{- define "elitea.aiProjectGuid" -}}
{{- $id := include "elitea.aiProjectId" . -}}
{{- if regexMatch "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$" $id -}}{{- $id -}}{{- end -}}
{{- end }}

{{/*
  The indexing runtime this release uses (ADR-0030 decision 6): always rust,
  the only implementation since the Python worker was removed. guards.yaml
  refuses any other worker.indexingRuntime (in particular the retired python).
  Written to elitea-main as ELITEA_INDEXING_RUNTIME.
*/}}
{{- define "elitea.indexingRuntime" -}}rust{{- end }}

{{/*
  "true" when this release indexes: the runtime plane with index ingest
  dispatch (main.runtime.enabled and main.runtime.indexIngestDispatch.enabled)
  — exactly elitea-main's own decision (runtimecomposition Config.RustIndexing).
  The worker's vector_target, index_egress_allowlist, the model-call cap, the
  memory model and the extractor guard all key on it.
*/}}
{{- define "elitea.indexingEnabled" -}}
{{- if and .Values.main.runtime.enabled ((.Values.main.runtime.indexIngestDispatch | default dict).enabled) -}}true{{- end -}}
{{- end }}

{{/*
  "true" when the worker pod carries the document extraction sidecar
  (elitea-doc-extractor). worker.extractor.enabled is tri-state: unset (null)
  follows indexing, so every deployment that indexes can read PDF and Office
  documents; true and false are the operator's explicit choice. Explicit true
  without indexing is refused by guards.yaml.
*/}}
{{- define "elitea.extractorEnabled" -}}
{{- $v := (.Values.worker.extractor | default dict).enabled -}}
{{- if kindIs "bool" $v -}}
{{- if $v -}}true{{- end -}}
{{- else if and .Values.worker.enabled (include "elitea.indexingEnabled" .) -}}true{{- end -}}
{{- end }}

{{/*
  What indexing is missing, one requirement per line; empty when it has
  everything. Checked when this release runs the worker with indexing on
  (guards.yaml): the worker needs a vector store, and elitea-main its
  elitea-vector client.
*/}}
{{- define "elitea.rustIndexingMissing" -}}
{{- $missing := list -}}
{{- if not (or .Values.vector.enabled ((.Values.worker.runtime | default dict).vectorTarget)) -}}
{{- $missing = append $missing "a vector store: vector.enabled=true (this chart's elitea-vector, <vector.service.name>:<vector.service.port>) or worker.runtime.vectorTarget=<host:port> of one deployed elsewhere (without it the worker refuses every index.ingest.v1 run)" -}}
{{- end -}}
{{- if not (or (include "elitea-vector.mainClientEnabled" .) (get (.Values.main.env | default dict) "ELITEA_VECTOR_GRPC_TARGET")) -}}
{{- $missing = append $missing "elitea-main's elitea-vector client: vector.mainClient.enabled=true with this chart's elitea-vector, or main.env.ELITEA_VECTOR_GRPC_TARGET (plus the three ELITEA_VECTOR_GRPC_*_FILE paths and main.fileConfig.vectorClientMaterial) for one deployed elsewhere (without it a deleted index keeps its vectors)" -}}
{{- end -}}
{{- join "\n" $missing -}}
{{- end }}

{{/*
elitea.integer — a values number rendered as a base-10 integer, or a refusal
naming the field. Helm reads every number in a values file as a float64, and
a bare toString prints one of a million or more in scientific notation
("2.147483648e+09"), which the consuming service refuses. Accepts a whole
number or a base-10 digit string (no leading zero, no 0x: sprig's int64 would
read those as octal or hex), and refuses anything else instead of letting
int64 turn it into 0. Pass: dict "field" "a.b.c" "value" $v "min" 1, and
optionally "max" 65535.
*/}}
{{- define "elitea.integer" -}}
{{- $value := .value -}}
{{- $text := "" -}}
{{- if or (kindIs "float64" $value) (kindIs "int64" $value) (kindIs "int" $value) -}}
{{- if ne (float64 $value) (float64 (int64 $value)) -}}
{{- fail (printf "%s must be a whole number, and it is %v" .field $value) -}}
{{- end -}}
{{- $text = printf "%d" (int64 $value) -}}
{{- else if and (kindIs "string" $value) (regexMatch "^(0|-?[1-9][0-9]*)$" $value) -}}
{{- $text = $value -}}
{{- else -}}
{{- fail (printf "%s must be a whole number, and it is %v" .field $value) -}}
{{- end -}}
{{- if lt (int64 $text) (int64 .min) -}}
{{- fail (printf "%s must be at least %d, and it is %s" .field (int64 .min) $text) -}}
{{- end -}}
{{- if and (hasKey . "max") (gt (int64 $text) (int64 .max)) -}}
{{- fail (printf "%s must be at most %d, and it is %s" .field (int64 .max) $text) -}}
{{- end -}}
{{- $text -}}
{{- end }}
