{{/*
  The narrow database roles of issue 2966: the LLM gateway's role on the
  platform database and the worker's role on the agent-state database.
  Issue 2965 (templates/main/_helpers.tpl elitea-main.ownerDatabaseRef) split
  the owner from the app role; these two are narrower than the app role.
*/}}

{{/*
elitea-llm-gateway.databaseRef — the DSN the LLM gateway connects with, as
JSON {"secretName", "key"}, or "" when none is configured.

  1. llmGateway.secrets.DATABASE_URL, taken whole (an operator's choice).
  2. postgresql.gatewayExistingSecret: the gateway's narrow role (shared 0377).
  3. postgresql.existingSecret: the app role, as before.

The gateway role must be a separate role from the app role. The render
refuses the same Secret and key as existingSecret or ownerExistingSecret, and
gatewayExistingSecret without the elitea-main migrate Job that grants it.
*/}}
{{- define "elitea-llm-gateway.databaseRef" -}}
{{- $pg := .Values.postgresql | default dict -}}
{{- $own := .Values.llmGateway.secrets | default dict -}}
{{- if hasKey $own "DATABASE_URL" -}}
{{- get $own "DATABASE_URL" | toJson -}}
{{- else if $pg.gatewayExistingSecret -}}
{{- include "elitea.databaseRoles.gatewayRef" . -}}
{{- else if $pg.existingSecret -}}
{{- dict "secretName" $pg.existingSecret "key" (required "postgresql.key is required when postgresql.existingSecret is set" $pg.key) | toJson -}}
{{- end -}}
{{- end }}

{{/*
elitea.databaseRoles.gatewayRef — postgresql.gatewayExistingSecret checked,
as JSON {"secretName", "key"}, or "" when unset. The migrate Job reads the
gateway role from it (ELITEA_GATEWAY_DATABASE_URL, user only).
*/}}
{{- define "elitea.databaseRoles.gatewayRef" -}}
{{- $pg := .Values.postgresql | default dict -}}
{{- with $pg.gatewayExistingSecret -}}
{{- $key := required "postgresql.gatewayKey is required when postgresql.gatewayExistingSecret is set" $pg.gatewayKey -}}
{{- if and (eq . ($pg.existingSecret | default "")) (eq $key ($pg.key | default "")) -}}
{{- fail "postgresql.gatewayExistingSecret and its key name the same DSN as postgresql.existingSecret: the LLM gateway's role must be a separate role from the app role (issue 2966). Point gatewayExistingSecret at the gateway role's DSN, or leave it empty" -}}
{{- end -}}
{{- if and (eq . ($pg.ownerExistingSecret | default "")) (eq $key ($pg.ownerKey | default "")) -}}
{{- fail "postgresql.gatewayExistingSecret names the owner role's DSN (postgresql.ownerExistingSecret): the LLM gateway would run with every owner right" -}}
{{- end -}}
{{- /* The role has no right on the project vault (centry.secrets_*), and
       0377 revokes any it had. A gateway that still opens project vaults
       would start healthy and fail every keyed provider call. The gateway of
       #2974 takes its secrets from elitea-main over llmGateway.credentialClient;
       a chart without that value ships the gateway that reads the vault. */ -}}
{{- if not (hasKey ($.Values.llmGateway | default dict) "credentialClient") -}}
{{- fail "postgresql.gatewayExistingSecret is set, but the LLM gateway of this chart still reads provider secrets from the project vault (centry.secrets_key), which the gateway role may not read: every keyed provider call would fail. Leave it empty until the release whose gateway takes its secrets from elitea-main (#2974, llmGateway.credentialClient)" -}}
{{- end -}}
{{- if not ((($.Values.main | default dict).migrations | default dict).enabled) -}}
{{- fail "postgresql.gatewayExistingSecret is set, but main.migrations.enabled is false: only the elitea-main migrate Job grants the gateway role its rights (shared 0377). Enable it, or grant the role yourself and point llmGateway.secrets.DATABASE_URL at it" -}}
{{- end -}}
{{- dict "secretName" . "key" $key | toJson -}}
{{- end -}}
{{- end }}

{{/*
elitea.databaseRoles.workerDsnRef — where the worker's agent-state DSN comes
from, as JSON {"secretName", "key"}: the agent-checkpoint-connection key of
worker.materialSecretName while the worker is on, else
agentStateMigrations.databaseSecret. "" when neither is set.
*/}}
{{- define "elitea.databaseRoles.workerDsnRef" -}}
{{- if and .Values.worker.enabled .Values.worker.materialSecretName -}}
{{- dict "secretName" .Values.worker.materialSecretName "key" "agent-checkpoint-connection" | toJson -}}
{{- else if and .Values.agentStateMigrations.enabled .Values.agentStateMigrations.databaseSecret.name -}}
{{- dict "secretName" .Values.agentStateMigrations.databaseSecret.name "key" .Values.agentStateMigrations.databaseSecret.key | toJson -}}
{{- end -}}
{{- end }}

{{/*
elitea.databaseRoles.agentStateOwnerRef — agentStateMigrations.ownerDatabaseSecret
checked, as JSON {"name", "key"}, or "" when unset. Set, the agent-state
migrate Job connects as the OWNER with it and grants the worker role, the
user of the worker's DSN (ELITEA_WORKER_DATABASE_URL), DML on that database
(agentstate 0018).
*/}}
{{- define "elitea.databaseRoles.agentStateOwnerRef" -}}
{{- $o := .Values.agentStateMigrations.ownerDatabaseSecret | default dict -}}
{{- with $o.name -}}
{{- $key := required "agentStateMigrations.ownerDatabaseSecret.key is required when agentStateMigrations.ownerDatabaseSecret.name is set" $o.key -}}
{{- if not $.Values.agentStateMigrations.enabled -}}
{{- fail "agentStateMigrations.ownerDatabaseSecret is set, but agentStateMigrations.enabled is false: only the agent-state migrate Job grants the worker role its tables (agentstate 0018), so the worker would run as a role nothing grants. Enable agentStateMigrations, or leave ownerDatabaseSecret empty" -}}
{{- end -}}
{{- $d := $.Values.agentStateMigrations.databaseSecret -}}
{{- if and (eq . $d.name) (eq $key $d.key) -}}
{{- fail "agentStateMigrations.ownerDatabaseSecret and agentStateMigrations.databaseSecret name the same DSN: the owner and the worker role must be different roles (issue 2966). Point ownerDatabaseSecret at the agent-state owner's DSN, and databaseSecret at the worker's" -}}
{{- end -}}
{{- $worker := include "elitea.databaseRoles.workerDsnRef" $ -}}
{{- if $worker -}}
{{- $w := fromJson $worker -}}
{{- if and (eq . $w.secretName) (eq $key $w.key) -}}
{{- fail "agentStateMigrations.ownerDatabaseSecret names the worker's own agent-checkpoint-connection DSN: the worker would run as the agent-state owner. Point it at the owner's DSN" -}}
{{- end -}}
{{- end -}}
{{- dict "name" . "key" $key | toJson -}}
{{- end -}}
{{- end }}

{{/*
elitea.databaseRoles.workerSharesMainDsn — "true" when the worker's
agent-state DSN is read from the SAME Secret and key as a platform-database
DSN (postgresql.existingSecret or ownerExistingSecret). The render cannot see
the users inside the Secrets; dbInit compares them at run time. The release
notes warn on this.
*/}}
{{- define "elitea.databaseRoles.workerSharesMainDsn" -}}
{{- $worker := include "elitea.databaseRoles.workerDsnRef" . -}}
{{- if $worker -}}
{{- $w := fromJson $worker -}}
{{- $pg := .Values.postgresql | default dict -}}
{{- if or (and (eq $w.secretName ($pg.existingSecret | default "")) (eq $w.key ($pg.key | default ""))) (and (eq $w.secretName ($pg.ownerExistingSecret | default "")) (eq $w.key ($pg.ownerKey | default ""))) -}}
true
{{- end -}}
{{- end -}}
{{- end }}
