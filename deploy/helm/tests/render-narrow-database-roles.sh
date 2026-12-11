#!/usr/bin/env bash
# render-narrow-database-roles.sh — the LLM gateway's and the worker's own
# database roles (issue 2966).
#
# postgresql.gatewayExistingSecret: the gateway connects with it, and the
# elitea-main migrate Job reads its user (ELITEA_GATEWAY_DATABASE_URL) to grant
# it the gateway's tables. agentStateMigrations.ownerDatabaseSecret: the
# agent-state migrate Job connects as that owner and reads the worker's user
# (ELITEA_WORKER_DATABASE_URL). dbInit gets both. The release notes warn when
# the worker's DSN is the platform DSN. Without either value, nothing changes.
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
# llmGateway.credentialClient stands for the chart whose gateway takes its
# secrets from elitea-main (#2974): without it gatewayExistingSecret is refused.
GW=(--set postgresql.ownerExistingSecret=elitea-main-db-owner --set postgresql.gatewayExistingSecret=elitea-llm-gateway-db
    --set llmGateway.credentialClient.secretName=elitea-llm-gateway-credential-client)
STATE=(--set agentStateMigrations.enabled=true
       --set agentStateMigrations.databaseSecret.name=elitea-worker-material
       --set agentStateMigrations.databaseSecret.key=agent-checkpoint-connection)
STATE_OWNER=(--set agentStateMigrations.ownerDatabaseSecret.name=elitea-agentstate-owner
             --set agentStateMigrations.ownerDatabaseSecret.key=database-url)

failures=0
fail() { printf 'FAIL: %s\n' "$1" >&2; failures=$((failures + 1)); }
pass() { printf '  ok: %s\n' "$1"; }

render() { helm template roles "$CHART" "${BASE[@]}" "$@"; }
notes() { helm install --dry-run=client roles "$CHART" "${BASE[@]}" "$@" 2>/dev/null | sed -n '/^NOTES:/,$p'; }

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

echo "== an explicit llmGateway.secrets.DATABASE_URL still wins =="
own="$(mktemp)"; render "${GW[@]}" --set llmGateway.secrets.DATABASE_URL.secretName=pooler --set llmGateway.secrets.DATABASE_URL.key=url >"$own"
expect "$own" Deployment elitea-llm-gateway DATABASE_URL pooler/url

echo "== the refusals =="
refused "gatewayExistingSecret = existingSecret" "separate role from the app role" \
  --set postgresql.gatewayExistingSecret=elitea-main-db --set llmGateway.credentialClient.secretName=x
refused "gatewayExistingSecret = ownerExistingSecret" "every owner right" \
  --set postgresql.ownerExistingSecret=elitea-main-db-owner --set postgresql.gatewayExistingSecret=elitea-main-db-owner \
  --set llmGateway.credentialClient.secretName=x
refused "gatewayExistingSecret without the migrate Job" "only the elitea-main migrate Job grants the gateway role" \
  --set postgresql.gatewayExistingSecret=elitea-llm-gateway-db --set main.migrations.enabled=false \
  --set llmGateway.credentialClient.secretName=x
refused "gatewayExistingSecret with a gateway that reads the vault" "still reads provider secrets from the project vault" \
  --set postgresql.gatewayExistingSecret=elitea-llm-gateway-db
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

rm -f "$one" "$gw" "$own"
if [ "$failures" -gt 0 ]; then
  echo "render-narrow-database-roles: $failures failure(s)" >&2
  exit 1
fi
echo "render-narrow-database-roles: all checks passed"
