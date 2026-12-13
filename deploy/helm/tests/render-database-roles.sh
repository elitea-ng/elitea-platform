#!/usr/bin/env bash
# render-database-roles.sh — the database owner role and app role (issue 2965).
#
# With postgresql.ownerExistingSecret set, the migrate Jobs connect as the
# OWNER (they create and own every object) and the services connect with
# postgresql.existingSecret as the APP role (DML only). elitea-main also gets
# the owner DSN as DATABASE_OWNER_URL, for the tenant schema DDL of project
# provisioning only. Without it, everything renders as one role, as before.
#
# Usage: deploy/helm/tests/render-database-roles.sh
# Needs: helm, yq. No cluster, no network.
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
CHART="deploy/helm/elitea"
VALUES="$CHART/values-standalone.yaml"
BASE=(-f "$FEATURES_OFF" -f "$VALUES"
      --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
      --set llmGateway.egressPosture=public-unrestricted
      --set networkPolicies.main.noExternalIngress=true)
OWNER=elitea-main-db-owner

failures=0
fail() { printf 'FAIL: %s\n' "$1" >&2; failures=$((failures + 1)); }
pass() { printf '  ok: %s\n' "$1"; }

render() { helm template --api-versions cert-manager.io/v1 roles "$CHART" "${BASE[@]}" "$@"; }

# secret_of <rendered> <kind> <name> <container> <env> -> "secretName/key" or ""
secret_of() {
  yq -r "select(.kind == \"$2\" and .metadata.name == \"$3\")
         | (.spec.template.spec.containers // .spec.jobTemplate.spec.template.spec.containers)[]
         | select(.name == \"$4\") | .env[] | select(.name == \"$5\")
         | .valueFrom.secretKeyRef.name + \"/\" + .valueFrom.secretKeyRef.key" "$1"
}

expect() {
  local got
  got="$(secret_of "$1" "$2" "$3" "$4" "$5")"
  if [ "$got" = "$6" ]; then pass "$2/$3 $5 = ${6:-<absent>}"; else fail "$2/$3 container $4: $5 is '${got:-<absent>}', want '${6:-<absent>}'"; fi
}

echo "== one role (the default): no owner DSN anywhere =="
one="$(mktemp)"; render >"$one"
expect "$one" Job elitea-main-migrate elitea-migrate DATABASE_URL elitea-main-db/database-url
expect "$one" Job elitea-main-migrate elitea-migrate ELITEA_APP_DATABASE_URL ""
expect "$one" Deployment elitea-main elitea-main DATABASE_URL elitea-main-db/database-url
expect "$one" Deployment elitea-main elitea-main DATABASE_OWNER_URL ""
expect "$one" Deployment elitea-scheduler elitea-scheduler DATABASE_URL elitea-main-db/database-url

echo "== ownerExistingSecret set: migrate as owner, run as app =="
two="$(mktemp)"; render --set "postgresql.ownerExistingSecret=$OWNER" >"$two"
expect "$two" Job elitea-main-migrate elitea-migrate DATABASE_URL "$OWNER/database-url"
expect "$two" Job elitea-main-migrate elitea-migrate ELITEA_APP_DATABASE_URL elitea-main-db/database-url
expect "$two" Job elitea-main-migrate elitea-migrate DATABASE_OWNER_URL ""
expect "$two" Deployment elitea-main elitea-main DATABASE_URL elitea-main-db/database-url
expect "$two" Deployment elitea-main elitea-main DATABASE_OWNER_URL "$OWNER/database-url"
expect "$two" Deployment elitea-scheduler elitea-scheduler DATABASE_URL elitea-main-db/database-url
expect "$two" Deployment elitea-scheduler elitea-scheduler DATABASE_OWNER_URL ""
expect "$two" Job elitea-db-init db-init OWNER_DSN "$OWNER/database-url"

echo "== the migrate Job keeps the owner DSN when main points at the pooler =="
pooled="$(mktemp)"; render --set "postgresql.ownerExistingSecret=$OWNER" \
  --set main.secrets.DATABASE_URL.secretName=pooler --set main.secrets.DATABASE_URL.key=url >"$pooled"
expect "$pooled" Job elitea-main-migrate elitea-migrate DATABASE_URL "$OWNER/database-url"
expect "$pooled" Deployment elitea-main elitea-main DATABASE_URL pooler/url

echo "== main.tenantOwnerPool.enabled=false keeps the owner DSN out of main =="
off="$(mktemp)"; render --set "postgresql.ownerExistingSecret=$OWNER" --set main.tenantOwnerPool.enabled=false >"$off"
expect "$off" Deployment elitea-main elitea-main DATABASE_OWNER_URL ""
expect "$off" Job elitea-main-migrate elitea-migrate DATABASE_URL "$OWNER/database-url"

echo "== the same DSN for both roles is refused =="
if out="$(render --set postgresql.ownerExistingSecret=elitea-main-db 2>&1)"; then
  fail "ownerExistingSecret = existingSecret with the same key rendered"
elif grep -q "must be different roles" <<<"$out"; then
  pass "refused with the reason"
else
  fail "refused for another reason: $(tail -1 <<<"$out")"
fi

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

echo "== no migrate Job to grant the app role is refused =="
refused "ownerExistingSecret with main.migrations.enabled=false" "only the elitea-main migrate Job grants" \
  --set "postgresql.ownerExistingSecret=$OWNER" --set main.migrations.enabled=false
refused "ownerExistingSecret without existingSecret" "reads the app role from existingSecret" \
  --set "postgresql.ownerExistingSecret=$OWNER" --set postgresql.existingSecret= \
  --set main.secrets.DATABASE_URL.secretName=pooler --set main.secrets.DATABASE_URL.key=url

rm -f "$one" "$two" "$pooled" "$off"
if [ "$failures" -gt 0 ]; then
  echo "render-database-roles: $failures failure(s)" >&2
  exit 1
fi
echo "render-database-roles: all checks passed"
