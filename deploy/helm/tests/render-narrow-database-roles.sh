#!/usr/bin/env bash
# render-narrow-database-roles.sh — the LLM gateway's and the worker's own
# database roles (issue 2966), and elitea-scheduler's (issue 3579).
#
# postgresql.gatewayExistingSecret: the gateway connects with it, and the
# elitea-main migrate Job reads its user (ELITEA_GATEWAY_DATABASE_URL) to grant
# it the gateway's tables. agentStateMigrations.ownerDatabaseSecret: the
# agent-state migrate Job connects as that owner and reads the worker's user
# (ELITEA_WORKER_DATABASE_URL). dbInit gets both. The release notes warn when
# the worker's DSN is the platform DSN. postgresql.schedulerExistingSecret: the
# scheduler connects with it, and the migrate Job reads its user
# (ELITEA_SCHEDULER_DATABASE_URL) to grant it the audit retention sweep alone.
# Without any of these values, nothing changes.
#
# Usage: deploy/helm/tests/render-narrow-database-roles.sh
# Needs: helm, yq. No cluster, no network.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
CHART="deploy/helm/elitea"
VALUES="$CHART/values-standalone.yaml"
BASE=(-f "$FEATURES_OFF" -f "$VALUES"
      --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
      --set llmGateway.egressPosture=public-unrestricted
      --set networkPolicies.main.noExternalIngress=true)
GW=(--set postgresql.ownerExistingSecret=elitea-main-db-owner --set postgresql.gatewayExistingSecret=elitea-llm-gateway-db)
SCHED=(--set postgresql.ownerExistingSecret=elitea-main-db-owner --set postgresql.schedulerExistingSecret=elitea-scheduler-db)
STATE=(--set agentStateMigrations.enabled=true
       --set agentStateMigrations.databaseSecret.name=elitea-worker-material
       --set agentStateMigrations.databaseSecret.key=agent-checkpoint-connection)
STATE_OWNER=(--set agentStateMigrations.ownerDatabaseSecret.name=elitea-agentstate-owner
             --set agentStateMigrations.ownerDatabaseSecret.key=database-url)

failures=0
fail() { printf 'FAIL: %s\n' "$1" >&2; failures=$((failures + 1)); }
pass() { printf '  ok: %s\n' "$1"; }

render() { helm template --api-versions cert-manager.io/v1 roles "$CHART" "${BASE[@]}" "$@"; }
# `helm install --dry-run` takes no --api-versions, so the cert-manager API
# the default otelCollector.mtls.enabled=true needs is absent: plaintext
# OTLP here, which these NOTES checks do not read (#3649).
notes() { helm install --dry-run=client --set otelCollector.mtls.enabled=false roles "$CHART" "${BASE[@]}" "$@" 2>/dev/null | sed -n '/^NOTES:/,$p'; }

# env_of <rendered> <kind> <name> <env> -> "secretName/key", the value, or ""
env_of() {
  yq -r "select(.kind == \"$2\" and .metadata.name == \"$3\")
         | .spec.template.spec.containers[0].env[] | select(.name == \"$4\")
         | if .valueFrom then .valueFrom.secretKeyRef.name + \"/\" + .valueFrom.secretKeyRef.key else .value end" "$1"
}

expect() {
  local got
  got="$(env_of "$1" "$2" "$3" "$4")"
  if [ "$got" = "$5" ]; then pass "$2/$3 $4 = ${5:-<absent>}"; else fail "$2/$3: $4 is '${got:-<absent>}', want '${5:-<absent>}'"; fi
}

refused() { # <name> <reason grep> <helm args...>
  local name="$1" reason="$2"; shift 2
  if out="$(render "$@" 2>&1)"; then
    fail "$name rendered"
  elif grep -q "$reason" <<<"$out"; then
    pass "$name refused with the reason"
  else
    fail "$name refused for another reason: $(tail -1 <<<"$out")"
  fi
}

echo "== the default: the gateway keeps existingSecret, no narrow role anywhere =="
one="$(mktemp)"; render "${STATE[@]}" >"$one"
expect "$one" Deployment elitea-llm-gateway DATABASE_URL elitea-main-db/database-url
expect "$one" Job elitea-main-migrate ELITEA_GATEWAY_DATABASE_URL ""
expect "$one" Job elitea-main-agentstate-migrate AGENTSTATE_DATABASE_URL elitea-worker-material/agent-checkpoint-connection
expect "$one" Job elitea-main-agentstate-migrate ELITEA_WORKER_DATABASE_URL ""
expect "$one" Job elitea-db-init GATEWAY_DSN ""
expect "$one" Deployment elitea-scheduler DATABASE_URL elitea-main-db/database-url
expect "$one" Job elitea-main-migrate ELITEA_SCHEDULER_DATABASE_URL ""
expect "$one" Job elitea-db-init SCHEDULER_DSN ""
expect "$one" Job elitea-db-init WORKER_ROLE_SEPARATE ""

echo "== gatewayExistingSecret: the gateway's own role =="
gw="$(mktemp)"; render "${GW[@]}" "${STATE[@]}" "${STATE_OWNER[@]}" >"$gw"
expect "$gw" Deployment elitea-llm-gateway DATABASE_URL elitea-llm-gateway-db/database-url
expect "$gw" Job elitea-main-migrate ELITEA_GATEWAY_DATABASE_URL elitea-llm-gateway-db/database-url
expect "$gw" Job elitea-main-migrate DATABASE_URL elitea-main-db-owner/database-url
expect "$gw" Deployment elitea-main DATABASE_URL elitea-main-db/database-url
expect "$gw" Deployment elitea-scheduler DATABASE_URL elitea-main-db/database-url
expect "$gw" Job elitea-db-init GATEWAY_DSN elitea-llm-gateway-db/database-url

echo "== ownerDatabaseSecret: the agent-state Job migrates as the owner and grants the worker =="
expect "$gw" Job elitea-main-agentstate-migrate AGENTSTATE_DATABASE_URL elitea-agentstate-owner/database-url
expect "$gw" Job elitea-main-agentstate-migrate ELITEA_WORKER_DATABASE_URL elitea-worker-material/agent-checkpoint-connection
expect "$gw" Job elitea-db-init WORKER_ROLE_SEPARATE true
expect "$gw" Job elitea-db-init AGENT_STATE_OWNER_DSN elitea-agentstate-owner/database-url
expect "$gw" Job elitea-db-init PLATFORM_CONNECT_ROLES ""
roles="$(render "${GW[@]}" "${STATE[@]}" "${STATE_OWNER[@]}" --set 'dbInit.platformConnectRoles={monitoring,backup}')"
expect <(printf '%s\n' "$roles") Job elitea-db-init PLATFORM_CONNECT_ROLES "monitoring backup"

echo "== schedulerExistingSecret: the scheduler's own role (issue 3579) =="
sched="$(mktemp)"; render "${SCHED[@]}" >"$sched"
expect "$sched" Deployment elitea-scheduler DATABASE_URL elitea-scheduler-db/database-url
expect "$sched" Job elitea-main-migrate ELITEA_SCHEDULER_DATABASE_URL elitea-scheduler-db/database-url
expect "$sched" Job elitea-main-migrate DATABASE_URL elitea-main-db-owner/database-url
expect "$sched" Deployment elitea-main DATABASE_URL elitea-main-db/database-url
expect "$sched" Job elitea-db-init SCHEDULER_DSN elitea-scheduler-db/database-url
schedown="$(mktemp)"; render "${SCHED[@]}" --set scheduler.secrets.DATABASE_URL.secretName=pooler --set scheduler.secrets.DATABASE_URL.key=url >"$schedown"
expect "$schedown" Deployment elitea-scheduler DATABASE_URL pooler/url
expect "$schedown" Job elitea-main-migrate ELITEA_SCHEDULER_DATABASE_URL elitea-scheduler-db/database-url
sched_script="$(yq -r 'select(.kind == "Job" and .metadata.name == "elitea-db-init") | .spec.template.spec.containers[0].command[2]' "$sched")"
if grep -qF 'scheduler role $scheduler_role may connect' <<<"$sched_script"; then pass "dbInit creates the scheduler role"; else fail "dbInit script lacks the scheduler role"; fi
if sh -n <<<"$sched_script"; then pass "dbInit script parses with the scheduler role"; else fail "dbInit script with the scheduler role does not parse"; fi
if grep -q "the app role may still run" <<<"$(notes --set postgresql.ownerExistingSecret=elitea-main-db-owner)"; then
  pass "the release notes say the app role keeps the sweep without a scheduler role"
else
  fail "the release notes do not name the scheduler role when two roles run without it"
fi
if grep -q "the app role may still run" <<<"$(notes "${SCHED[@]}")"; then
  fail "the release notes warn although the scheduler has its own role"
else
  pass "no scheduler note with a scheduler role"
fi

if grep -q "main.tenantOwnerPool.enabled is false" <<<"$(notes --set postgresql.ownerExistingSecret=elitea-main-db-owner --set main.tenantOwnerPool.enabled=false)"; then
  pass "the release notes say the admin_audit save needs the owner pool"
else
  fail "the release notes do not warn that tenantOwnerPool.enabled=false refuses the admin_audit save"
fi
if grep -q "main.tenantOwnerPool.enabled is false" <<<"$(notes --set postgresql.ownerExistingSecret=elitea-main-db-owner)"; then
  fail "the release notes warn about the owner pool although it is on"
else
  pass "no owner-pool note with the owner pool on"
fi

echo "== an explicit llmGateway.secrets.DATABASE_URL still wins =="
own="$(mktemp)"; render "${GW[@]}" --set llmGateway.secrets.DATABASE_URL.secretName=pooler --set llmGateway.secrets.DATABASE_URL.key=url >"$own"
expect "$own" Deployment elitea-llm-gateway DATABASE_URL pooler/url

echo "== the refusals =="
refused "gatewayExistingSecret = existingSecret" "separate role from the app role" \
  --set postgresql.gatewayExistingSecret=elitea-main-db
refused "gatewayExistingSecret = ownerExistingSecret" "every owner right" \
  --set postgresql.ownerExistingSecret=elitea-main-db-owner --set postgresql.gatewayExistingSecret=elitea-main-db-owner \
 
refused "gatewayExistingSecret without the migrate Job" "only the elitea-main migrate Job grants the gateway role" \
  --set postgresql.gatewayExistingSecret=elitea-llm-gateway-db --set main.migrations.enabled=false \
 
refused "schedulerExistingSecret = existingSecret" "separate role from the app role" \
  --set postgresql.schedulerExistingSecret=elitea-main-db
refused "schedulerExistingSecret = ownerExistingSecret" "every owner right" \
  --set postgresql.ownerExistingSecret=elitea-main-db-owner --set postgresql.schedulerExistingSecret=elitea-main-db-owner
refused "schedulerExistingSecret = gatewayExistingSecret" "a role of its own" \
  "${GW[@]}" --set postgresql.schedulerExistingSecret=elitea-llm-gateway-db
refused "schedulerExistingSecret without the migrate Job" "only the elitea-main migrate Job grants the scheduler role" \
  --set postgresql.schedulerExistingSecret=elitea-scheduler-db --set main.migrations.enabled=false
refused "ownerDatabaseSecret without the agent-state Job" "only the agent-state migrate Job grants the worker role" \
  "${STATE_OWNER[@]}"
refused "ownerDatabaseSecret = databaseSecret" "must be different roles" \
  "${STATE[@]}" --set agentStateMigrations.ownerDatabaseSecret.name=elitea-worker-material \
  --set agentStateMigrations.ownerDatabaseSecret.key=agent-checkpoint-connection

echo "== External Secrets lists the gateway role's Secret for the migrate Job, gateway on or off =="
eso() { yq -r 'select(.kind == "ExternalSecret") | .metadata.name' <(render "$@" --set externalSecrets.enabled=true --set externalSecrets.secretStoreRef.name=store --set externalSecrets.remoteKey=elitea); }
for gateway in true false; do
  names="$(eso "${GW[@]}" --set llmGateway.enabled="$gateway")"
  if grep -qx elitea-llm-gateway-db <<<"$names"; then
    pass "llmGateway.enabled=$gateway: elitea-llm-gateway-db is synced"
  else
    fail "llmGateway.enabled=$gateway: elitea-llm-gateway-db is not in the External Secrets inventory"
  fi
done

for scheduler in true false; do
  names="$(eso "${SCHED[@]}" --set scheduler.enabled="$scheduler")"
  if grep -qx elitea-scheduler-db <<<"$names"; then
    pass "scheduler.enabled=$scheduler: elitea-scheduler-db is synced"
  else
    fail "scheduler.enabled=$scheduler: elitea-scheduler-db is not in the External Secrets inventory"
  fi
done

echo "== the guard: the worker's DSN is the platform DSN =="
if grep -q "the worker's agent-state DSN is read from the same Secret" <<<"$(notes "${STATE[@]}" \
     --set agentStateMigrations.databaseSecret.name=elitea-main-db --set agentStateMigrations.databaseSecret.key=database-url)"; then
  pass "the release notes warn when the worker and main DSNs are one"
else
  fail "the release notes do not warn when the worker reads the platform DSN"
fi
if grep -q "the worker's agent-state DSN is read from the same Secret" <<<"$(notes "${STATE[@]}")"; then
  fail "the release notes warn although the worker has its own DSN"
else
  pass "no warning when the worker has its own DSN"
fi
# The run-time half of the guard: dbInit compares the users in the DSNs.
script="$(yq -r 'select(.kind == "Job" and .metadata.name == "elitea-db-init") | .spec.template.spec.containers[0].command[2]' "$gw")"
for needle in 'WARNING: the worker'"'"'s agent-checkpoint-connection connects as' \
              'REVOKE CONNECT ON DATABASE :\"db\" FROM PUBLIC;' \
              'gateway role $gateway_role may connect' \
              'GRANT CONNECT, CREATE ON DATABASE' \
              'OWNER_SOURCE="agentStateMigrations.ownerDatabaseSecret"'; do
  if grep -qF "$needle" <<<"$script"; then pass "dbInit: $needle"; else fail "dbInit script lacks: $needle"; fi
done
if sh -n <<<"$script"; then pass "dbInit script parses"; else fail "dbInit script does not parse"; fi

rm -f "$one" "$gw" "$own" "$sched" "$schedown"
if [ "$failures" -gt 0 ]; then
  echo "render-narrow-database-roles: $failures failure(s)" >&2
  exit 1
fi
echo "render-narrow-database-roles: all checks passed"
