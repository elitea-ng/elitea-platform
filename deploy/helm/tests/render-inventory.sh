#!/usr/bin/env bash
# render-inventory.sh — the Inventory provider component (ADR-0023 H4c).
#
# The shape render-deepwiki.sh settled on, for the same reason: a chart that
# renders the feature is only half the claim, and the half that rots silently is
# the refusal. Every assertion reads the RENDERED manifest — a values file that
# sets a key proves nothing on its own, because the key still has to survive
# into an env list and the container still has to consume it.
#
# WHAT IS DIFFERENT FROM DEEPWIKI, and asserted here BECAUSE it is different:
#
#   * the engine sidecar is the Rust-native image (ADR-0027): distroless, no
#     command override, probed by the binary itself, with its OWN database
#     (the inventory_graph schema, migrated by a pre-install Job from the same
#     image) and its OWN fail-closed git allowlist, because it clones
#     repositories itself. The database URL reaches the engine and the Job,
#     never the host.
#   * there is no callback origin at all (#1359 U5): the host reads and
#     writes graph artifacts over ArtifactObjectService on elitea-main's
#     platform listener, and the engine runs its `investigate` source tools
#     over InternalToolService.InvokeToolkit there, so elitea-main admits the
#     callback identity to BOTH services and the Inventory pods on 9446 only.
#
# Usage: deploy/helm/tests/render-inventory.sh
# Needs: helm, yq. No cluster, no network.
set -euo pipefail
# Every `helm template` here starts from the pre-S10 feature switches
# (fixtures/features-off.yaml: runtime, worker, vector, Qdrant, DeepWiki and
# Inventory off), prepended so that any values file or --set a render names
# wins; each render turns on what it tests. render-default-on.sh covers the
# shipped defaults.
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
_helm_bin="${HELM:-helm}"
helm() {
  if [ "${1:-}" = template ]; then shift; command "$_helm_bin" template -f "$FEATURES_OFF" "$@"
  else command "$_helm_bin" "$@"; fi
}
HELM=helm

CHART="deploy/helm/elitea"

# The chart's LLM gateway refuses to render until an operator states its two
# postures, so every render below supplies them. Render-only values (.invalid is
# reserved by RFC 2606).
GATEWAY_POSTURES="--set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1"

# A complete, correct Inventory install. Every refusal case below is this minus
# exactly one thing, so a case can never pass because of a second omission.
RUNTIME="-f $CHART/values-standalone.yaml"
# The native engine keeps its entity vectors in elitea-vector (ADR-0031), so the
# chart refuses a native runner without one. A complete install names an
# external elitea-vector here: this chart's own (vector.enabled) needs the
# runtime plane, which the refusal cases below turn off one at a time, and it
# is asserted on its own at the end ("the engine reaches elitea-vector").
VECTOR="--set inventory.env.ELITEA_INVENTORY_VECTOR_URL=https://vector.elsewhere.invalid:9470"
# $RUNTIME (the standalone profile's runtime plane) is part of a complete
# install: the host's artifact calls and the engine sidecar's model and
# source-tool calls go over gRPC on elitea-main's platform listener (#1359
# U2/U5).
COMPLETE="\
$RUNTIME \
$VECTOR \
--set inventory.enabled=true \
--set main.fileConfig.inventoryClientMaterial.enabled=true \
--set main.fileConfig.inventoryClientMaterial.secretName=elitea-main-inventory-client-tls \
--set main.env.ELITEA_INVENTORY_ENABLED=true \
--set main.env.ELITEA_INVENTORY_GIT_ALLOWLIST=github.com \
--set inventory.env.ELITEA_INVENTORY_GIT_ALLOWLIST=github.com \
--set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL.secretName=elitea-inventory-db \
--set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL.key=url \
--set main.env.ELITEA_INVENTORY_CLIENT_CERT_FILE=/run/elitea-inventory/tls.crt \
--set main.env.ELITEA_INVENTORY_CLIENT_KEY_FILE=/run/elitea-inventory/tls.key \
--set main.env.ELITEA_INVENTORY_CA_FILE=/run/elitea-inventory/ca.crt"

failures=0
note() { printf '  %s\n' "$1"; }
fail() { printf 'FAIL: %s\n' "$1" >&2; failures=$((failures + 1)); }

render() { helm template --api-versions cert-manager.io/v1 test "$CHART" $GATEWAY_POSTURES "$@" 2>&1; }

select_one() {
  # kind, name, expression
  printf '%s' "$3" | yq eval-all "select(.kind == \"$1\" and .metadata.name == \"$2\") | $4" -
}

# ── 1. The component renders, and renders the things it needs ────────────────

echo "== the enabled component renders its objects =="
manifest="$(render $COMPLETE)" || fail "a complete install does not render: $manifest"

for kind_name in \
  "Deployment/elitea-inventory" \
  "Service/elitea-inventory-svc" \
  "ServiceAccount/elitea-inventory" \
  "Job/elitea-inventory-migrate" \
  "Certificate/elitea-inventory-server" \
  "Certificate/elitea-inventory-facade-client"
do
  kind="${kind_name%%/*}"
  name="${kind_name##*/}"
  if ! printf '%s' "$manifest" \
      | yq eval-all "select(.kind == \"$kind\" and .metadata.name == \"$name\") | .metadata.name" - \
      | grep -qx "$name"; then
    fail "$kind/$name is not in the render"
  else
    note "$kind/$name"
  fi
done

echo "== the migrate Job runs the engine image's migrate subcommand =="
job_image="$(select_one Job elitea-inventory-migrate "$manifest" '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].image')"
job_args="$(select_one Job elitea-inventory-migrate "$manifest" '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].args | join(" ")')"
job_secret="$(select_one Job elitea-inventory-migrate "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_DATABASE_URL") | .valueFrom.secretKeyRef.name')"
case "$job_image" in
  ghcr.io/elitea-ng/elitea-inventory-engine:*) note "job image: $job_image" ;;
  *) fail "the migrate Job runs '$job_image', not the engine image" ;;
esac
[ "$job_args" = "migrate" ] || fail "the migrate Job args are '$job_args'; without them the image's default CMD starts a second engine and Helm waits forever"
[ "$job_secret" = "elitea-inventory-db" ] || fail "the migrate Job reads the database URL from '$job_secret'"

echo "== mTLS material reaches the provider container =="
env_names="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[].name')"
for required in ELITEA_INVENTORY_TLS_CERTFILE ELITEA_INVENTORY_TLS_KEYFILE ELITEA_INVENTORY_TLS_CA_FILE; do
  if ! printf '%s' "$env_names" | grep -qx "$required"; then
    fail "$required is not in the provider's environment; without it the service serves plain HTTP and its own refusal of non-mTLS traffic has nothing to enforce"
  else
    note "$required"
  fi
done

echo "== the identity secret reaches the provider from a Secret, not plaintext =="
secret_ref="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_IDENTITY_SECRET") | .valueFrom.secretKeyRef.name')"
if [ "$secret_ref" != "elitea-inventory-secrets" ]; then
  fail "the provider reads its identity secret from '$secret_ref'; it must come from a Secret, and it must hold the same value the facade signs with"
else
  note "identity secret from: $secret_ref"
fi

echo "== the facade's client material is mounted where its paths point =="
mount_path="$(printf '%s' "$manifest" \
  | yq eval-all 'select(.kind == "Deployment" and .metadata.name == "elitea-main")
      | ((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[]
      | select(.volumeMounts[]?.name == "inventory-client-material")
      | .volumeMounts[] | select(.name == "inventory-client-material") | .mountPath' -)"
if [ "$mount_path" != "/run/elitea-inventory" ]; then
  fail "the material is mounted at '$mount_path' but the three env paths point at /run/elitea-inventory; a path outside the mount is a file that does not exist in the container"
else
  note "mountPath: $mount_path"
fi

echo "== the mount and its volume are a PAIR =="
volume="$(printf '%s' "$manifest" \
  | yq eval-all 'select(.kind == "Deployment" and .metadata.name == "elitea-main")
      | .spec.template.spec.volumes[] | select(.name == "inventory-client-material") | .secret.secretName' -)"
if [ "$volume" != "elitea-main-inventory-client-tls" ]; then
  fail "the inventory-client-material volume names '$volume'; a mount with no volume is a pod that will not schedule"
else
  note "volume secret: $volume"
fi

echo "== the provider pod is the Go host plus the engine sidecar over one socket =="
containers="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[].name' | tr '\n' ' ')"
if [ "$containers" != "elitea-inventory engine " ]; then
  fail "the provider pod's containers are '$containers'; expected the host and the engine sidecar"
else
  note "containers: $containers"
fi
host_image="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].image')"
case "$host_image" in
  ghcr.io/elitea-ng/elitea-subapp-host:*) note "host image: $host_image" ;;
  *) fail "the host container runs '$host_image', not the sub-application host" ;;
esac
engine_image="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].image')"
case "$engine_image" in
  ghcr.io/elitea-ng/elitea-inventory-engine:*) note "engine image: $engine_image" ;;
  *) fail "the engine sidecar runs '$engine_image', not the native engine image" ;;
esac
engine_command="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].command // "" | tostring')"
if [ -n "$engine_command" ] && [ "$engine_command" != "null" ] && [ "$engine_command" != "" ]; then
  fail "the engine sidecar overrides its command ('$engine_command'); the image's ENTRYPOINT is the sidecar"
else
  note "engine command: image ENTRYPOINT"
fi
# A here-string, not `printf | grep -q`: under pipefail grep's early exit on a
# match kills printf with SIGPIPE and the pipeline reads as "no match".
inventory_objects="$(printf '%s' "$manifest" | yq eval-all \
  'select(.metadata.name != null and (.metadata.name | test("inventory"))) | ... comments=""' -)"
if grep -qi 'python' <<<"$inventory_objects"; then
  fail "the Inventory objects still mention python; the Python engine is gone: $(grep -i -m3 python <<<"$inventory_objects")"
else
  note "no python in the Inventory objects"
fi
for probe in livenessProbe readinessProbe; do
  probe_cmd="$(select_one Deployment elitea-inventory "$manifest" \
    "((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].$probe.exec.command | join(\" \")")"
  if [ "$probe_cmd" != "/usr/local/bin/elitea-inventory-engine healthcheck" ]; then
    fail "the engine's $probe is '$probe_cmd'; distroless has no shell, so the binary must probe itself"
  else
    note "$probe: $probe_cmd"
  fi
done
engine_runner="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].env[] | select(.name == "ELITEA_INVENTORY_RUNNER") | .value')"
[ "$engine_runner" = "native" ] && note "engine runner: native" || fail "the engine's runner is '$engine_runner', expected native (the host's word 'sidecar' must not reach it)"
engine_allow="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].env[] | select(.name == "ELITEA_INVENTORY_GIT_ALLOWLIST") | .value')"
[ "$engine_allow" = "github.com" ] && note "engine git allowlist: $engine_allow" || fail "the engine's git allowlist is '$engine_allow'; unset, every clone is refused"
engine_db="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].env[] | select(.name == "ELITEA_INVENTORY_DATABASE_URL") | .valueFrom.secretKeyRef.name')"
[ "$engine_db" = "elitea-inventory-db" ] && note "engine database URL from Secret $engine_db" || fail "the engine's database URL comes from '$engine_db'"
# The host reads the engine's database for its invocation store
# (inventory_graph.invocations), so every replica shares the invocations. It
# reads the URL from the same Secret as the engine.
host_db="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_DATABASE_URL") | .valueFrom.secretKeyRef.name')"
[ "$host_db" = "elitea-inventory-db" ] && note "host database URL (invocation store) from Secret $host_db" || fail "the host's database URL comes from '$host_db', expected elitea-inventory-db (the engine's Secret); without it the host has no invocation store"
host_db_plain="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_DATABASE_URL") | .value')"
[ -z "$host_db_plain" ] || [ "$host_db_plain" = "null" ] && note "the host's database URL is not plaintext" || fail "the host's database URL is plaintext: $host_db_plain"
engine_identity="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].env[] | select(.name == "ELITEA_INVENTORY_IDENTITY_SECRET") | .name')"
[ -z "$engine_identity" ] && note "the engine container has no identity secret" || fail "the engine container receives the identity secret"
for container in 0 1; do
  socket_mount="$(select_one Deployment elitea-inventory "$manifest" \
    "((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[$container].volumeMounts[] | select(.name == \"engine-socket\") | .mountPath")"
  if [ "$socket_mount" != "/run/inventory" ]; then
    fail "container $container does not mount the engine socket at /run/inventory (got '$socket_mount')"
  else
    note "container $container mounts the socket at $socket_mount"
  fi
done
host_socket="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_ENGINE_SOCKET") | .value')"
if [ "$host_socket" != "/run/inventory/engine.sock" ]; then
  fail "the host's ELITEA_INVENTORY_ENGINE_SOCKET is '$host_socket', which is not inside the shared mount"
else
  note "host socket: $host_socket"
fi

echo "== the Service selects the Deployment's pods =="
selector="$(select_one Service elitea-inventory-svc "$manifest" \
  '.spec.selector["app.kubernetes.io/name"]')"
pod_label="$(select_one Deployment elitea-inventory "$manifest" \
  '.spec.template.metadata.labels["app.kubernetes.io/name"]')"
if [ "$selector" != "$pod_label" ] || [ -z "$selector" ]; then
  fail "the Service selects '$selector' and the pods are labelled '$pod_label'; a Service with no endpoints fails every call at connect"
else
  note "selector: $selector"
fi

echo "== the certificate SANs name the Service elitea-main verifies =="
san="$(select_one Certificate elitea-inventory-server "$manifest" '.spec.dnsNames[0]')"
service_name="$(select_one Service elitea-inventory-svc "$manifest" '.metadata.name')"
if [ "$san" != "$service_name" ]; then
  fail "the server certificate's first SAN is '$san' and the Service is '$service_name'; a mismatch fails every handshake with an error that reads like a trust problem"
else
  note "SAN: $san"
fi

echo "== the two hops use SEPARATE certificates =="
inventory_secret="$(select_one Certificate elitea-inventory-facade-client "$manifest" '.spec.secretName')"
if [ "$inventory_secret" = "elitea-main-deepwiki-client-tls" ]; then
  fail "the Inventory facade client certificate reuses DeepWiki's Secret; one provider's certificate must be revocable without touching the other's"
else
  note "facade client secret: $inventory_secret"
fi

# ── 2. The refusals still fire ───────────────────────────────────────────────

echo "== the guards refuse a half-configured install =="
refuses() {
  local description="$1"; shift
  local output
  if output="$(render $COMPLETE "$@" 2>&1)"; then
    fail "accepted: $description"
  else
    case "$output" in
      *Error*) note "refused: $description" ;;
      *) fail "failed for the wrong reason ($description): $output" ;;
    esac
  fi
}

refuses "the retired base URL (#1359)"         --set main.env.ELITEA_INVENTORY_BASE_URL=https://elitea-inventory-svc:8443
refuses "facade with no provider to dial"       --set inventory.enabled=false
refuses "facade with a path outside the mount"  --set main.env.ELITEA_INVENTORY_CA_FILE=/elsewhere/ca.crt
refuses "facade with certificate TEXT"          --set main.env.ELITEA_INVENTORY_CA_FILE=-----BEGIN
refuses "facade with its material switched off" --set main.fileConfig.inventoryClientMaterial.enabled=false
refuses "a facade allowlist unlike the provider's" --set main.env.ELITEA_INVENTORY_GIT_ALLOWLIST=gitlab.com
refuses "the facade switched off beside the provider" --set main.env.ELITEA_INVENTORY_ENABLED=false
refuses "an unrecognised ENABLED spelling"      --set main.env.ELITEA_INVENTORY_ENABLED=ture
refuses "the retired -engine python image tag"  --set inventory.engine.image.tag=1.2.3-engine
refuses "the retired python image repository"   --set inventory.engine.image.repository=ghcr.io/elitea-ng/elitea-inventory
refuses "sidecar runner legacy"                 --set inventory.engine.runner=legacy
refuses "native engine with no database secret" --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL=null --set postgresql.existingSecret= --set inventory.autoscaling.enabled=false
# More than one replica needs the invocation store. Without the database each
# replica keeps its invocations in memory, and a poll that reaches another
# replica answers not-found. The fixture runner reads no database, so it
# isolates this guard from the native runner's guard.
refuses "more than one replica (autoscaling) with no invocation store" --set inventory.engine.runner=fixture --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL=null --set postgresql.existingSecret=
refuses "more than one replica (replicaCount) with no invocation store" --set inventory.engine.runner=fixture --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL=null --set postgresql.existingSecret= --set inventory.autoscaling.enabled=false --set inventory.replicaCount=2
if output="$(render $COMPLETE --set inventory.engine.runner=fixture --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL=null --set postgresql.existingSecret= 2>&1)"; then
  :
elif grep -q 'has no invocation store' <<<"$output" && grep -q 'inventory.autoscaling.enabled=false' <<<"$output"; then
  note "the refusal names the missing store and the one-replica way out"
else
  fail "the multi-replica refusal does not name the store and inventory.autoscaling.enabled=false: $output"
fi
refuses "native engine with no git allowlist"   --set inventory.env.ELITEA_INVENTORY_GIT_ALLOWLIST=
refuses "sidecar runner with no engine socket"  --set inventory.env.ELITEA_INVENTORY_ENGINE_SOCKET=
refuses "a socket with no sidecar to answer"    --set inventory.env.ELITEA_INVENTORY_RUNNER=fixture

# The reverse direction: material configured with the facade off is a mounted
# Secret nothing reads, which looks configured and does nothing.
if output="$(render \
      --set main.fileConfig.inventoryClientMaterial.enabled=true \
      --set main.fileConfig.inventoryClientMaterial.secretName=s 2>&1)"; then
  fail "accepted: material mounted with the facade off"
else
  note "refused: material mounted with the facade off"
fi
if output="$(render --set main.env.ELITEA_INVENTORY_CA_FILE=/run/elitea-inventory/ca.crt 2>&1)"; then
  fail "accepted: a certificate path with the facade off"
else
  note "refused: a certificate path with the facade off"
fi

# ── 3. Off by default ────────────────────────────────────────────────────────

echo "== the default install ships the component off =="
default_manifest="$(render)" || fail "the default install does not render"
if printf '%s' "$default_manifest" | grep -q "name: elitea-inventory$"; then
  fail "the default install renders Inventory objects; it is off by default because the published image refuses every engine tool"
else
  note "no Inventory objects in the default render"
fi

# ── 4. The permitted combinations ARE permitted ──────────────────────────────
#
# A guard that refuses everything is indistinguishable from a broken template,
# so each refusal above is paired with the render it must allow.

echo "== the fixture sidecar needs neither database nor allowlist, and gets no Job =="
# One replica: with no database the host has no invocation store (refused
# above for more than one replica).
fx="$(render $COMPLETE --set inventory.engine.runner=fixture \
  --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL=null --set postgresql.existingSecret= \
  --set inventory.autoscaling.enabled=false \
  --set inventory.env.ELITEA_INVENTORY_GIT_ALLOWLIST=)" \
  || fail "the fixture sidecar does not render without a database: $fx"
fx_host_db="$(select_one Deployment elitea-inventory "$fx" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_DATABASE_URL") | .name')"
[ -z "$fx_host_db" ] && note "no database: the host gets no database URL" || fail "the host gets a database URL with no database secret"
echo "== more than one replica renders with the database =="
multi="$(render $COMPLETE --set inventory.autoscaling.enabled=false --set inventory.replicaCount=2)" \
  || fail "two replicas with the database do not render: $multi"
multi_replicas="$(select_one Deployment elitea-inventory "$multi" '.spec.replicas')"
[ "$multi_replicas" = "2" ] && note "two replicas with the database" || fail "two replicas with the database render $multi_replicas replicas"
echo "== the host gets the database URL only while the migrate Job creates its tables =="
# Engine migration 0009 creates the host's tables. Without the Job a host that
# got the URL would fail at its first query and restart for ever.
host_url() { select_one Deployment elitea-inventory "$1" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_DATABASE_URL") | .name'; }
nomig="$(render $COMPLETE --set inventory.migrate.enabled=false --set inventory.autoscaling.enabled=false)" \
  || fail "migrate.enabled=false with one replica does not render: $nomig"
[ -z "$(host_url "$nomig")" ] && note "migrate.enabled=false: the host gets no database URL" \
  || fail "migrate.enabled=false: the host gets a database URL, but no Job creates its tables"
nomig_engine="$(select_one Deployment elitea-inventory "$nomig" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].env[] | select(.name == "ELITEA_INVENTORY_DATABASE_URL") | .name')"
[ -n "$nomig_engine" ] && note "migrate.enabled=false: the engine still gets its database URL" \
  || fail "migrate.enabled=false: the engine lost its database URL"
printf '%s' "$nomig" | grep -q "name: elitea-inventory-migrate" \
  && fail "migrate.enabled=false renders the migrate Job" || note "migrate.enabled=false: no migrate Job"
hostfx="$(render $COMPLETE --set inventory.env.ELITEA_INVENTORY_RUNNER=fixture --set inventory.env.ELITEA_INVENTORY_ENGINE_SOCKET= --set inventory.autoscaling.enabled=false)" \
  || fail "the host fixture runner with a database secret does not render: $hostfx"
[ -z "$(host_url "$hostfx")" ] && note "host runner fixture: the host gets no database URL" \
  || fail "host runner fixture: the host gets a database URL, but no Job creates its tables"
refuses "more than one replica with migrate.enabled=false (no Job creates the store)" --set inventory.migrate.enabled=false
refuses "more than one replica with the host fixture runner (no Job creates the store)" --set inventory.env.ELITEA_INVENTORY_RUNNER=fixture --set inventory.env.ELITEA_INVENTORY_ENGINE_SOCKET=
if printf '%s' "$fx" | grep -q "name: elitea-inventory-migrate"; then
  fail "a migrate Job rendered with no database secret"
else
  note "fixture sidecar renders, no migrate Job"
fi

echo "== the host's runner is sidecar by default, and the legacy alias still renders the same pod =="
host_runner="$(select_one Deployment elitea-inventory "$manifest" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_RUNNER") | .value')"
[ "$host_runner" = "sidecar" ] && note "host runner: sidecar" || fail "the host's runner is '$host_runner', expected sidecar"
aliased="$(render $COMPLETE --set inventory.env.ELITEA_INVENTORY_RUNNER=legacy)" \
  || fail "the legacy alias does not render"
aliased_containers="$(select_one Deployment elitea-inventory "$aliased" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[].name' | tr '\n' ' ')"
aliased_engine_runner="$(select_one Deployment elitea-inventory "$aliased" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].env[] | select(.name == "ELITEA_INVENTORY_RUNNER") | .value')"
if [ "$aliased_containers" = "elitea-inventory engine " ] && [ "$aliased_engine_runner" = "native" ]; then
  note "legacy alias: $aliased_containers, engine runner native"
else
  fail "runner=legacy renders '$aliased_containers' with engine runner '$aliased_engine_runner'"
fi

echo "== the host's own fixture runner renders ONE container and no sidecar =="
solo="$(render $COMPLETE \
  --set inventory.env.ELITEA_INVENTORY_RUNNER=fixture \
  --set inventory.env.ELITEA_INVENTORY_ENGINE_SOCKET= \
  --set inventory.autoscaling.enabled=false)" \
  || fail "runner=fixture does not render"
solo_containers="$(select_one Deployment elitea-inventory "$solo" \
  '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[].name' | tr '\n' ' ')"
if [ "$solo_containers" != "elitea-inventory " ]; then
  fail "runner=fixture still renders '$solo_containers'; the sidecar belongs to runner=sidecar alone"
else
  note "containers: $solo_containers"
fi

echo "== the retired HTTP callback origin is refused, set or empty (#1359 U5) =="
# cmd/elitea-main refuses any non-empty value at boot; the chart refuses the
# key even when empty, because an empty value once meant "source expansion
# off" and now means nothing.
for value in http://elitea-main:8080 ""; do
  if output="$(render $COMPLETE --set main.env.ELITEA_INVENTORY_CALLBACK_BASE_URL=$value 2>&1)"; then
    fail "accepted: ELITEA_INVENTORY_CALLBACK_BASE_URL='$value'"
  elif printf '%s' "$output" | grep -q 'ELITEA_INVENTORY_CALLBACK_BASE_URL was retired' && printf '%s' "$output" | grep -q 'docs/UPGRADING.md'; then
    note "refused with the migration note: ELITEA_INVENTORY_CALLBACK_BASE_URL='$value'"
  else
    fail "ELITEA_INVENTORY_CALLBACK_BASE_URL='$value' refused for another reason: $(printf '%s' "$output" | grep Error | tail -1)"
  fi
done

# ── The platform gRPC service (elitea.subapp.v1.PlatformOperations) ─────────
#
# Graph deletion for a deleted toolkit and a deleted project (issue #1244).
# Off (every render above): no port, no env, nothing exposed. On: a second
# listener, its allowlist and address in the HOST container's environment (not
# the engine's), a Service port, and a NetworkPolicy rule that admits
# elitea-main only. Refused: the allowlist without mutual TLS, a port that
# collides with the SPI's, and the two settings written by hand.

echo "== the provider serves one port: gRPC over mutual TLS (#1359) =="
expect() { # expect <what> <got> <want>
  if [ "$2" = "$3" ]; then note "$1"; else fail "$1: got '$2', want '$3'"; fi
}

# S10: inventory.enabled is ONE switch. The facade's enable flag, the three
# certificate paths, its client material and the git allowlist are derived
# from the provider's settings, so leaving them out renders the same facade.
echo "== inventory.enabled alone composes elitea-main's facade =="
derived="$(render $RUNTIME $VECTOR --set inventory.enabled=true --set inventory.env.ELITEA_INVENTORY_GIT_ALLOWLIST=github.com \
  --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL.secretName=elitea-inventory-db --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL.key=url 2>&1)" \
  || fail "inventory.enabled with the provider's settings alone does not render: $derived"
derived_env() { printf '%s' "$derived" | yq eval-all "select(.kind == \"ConfigMap\" and .metadata.name == \"elitea-main-config\") | .data.$1" -; }
expect "derived ELITEA_INVENTORY_ENABLED" "$(derived_env ELITEA_INVENTORY_ENABLED)" "true"
expect "derived ELITEA_INVENTORY_GIT_ALLOWLIST (copied from inventory.env)" "$(derived_env ELITEA_INVENTORY_GIT_ALLOWLIST)" "github.com"
expect "derived ELITEA_INVENTORY_CLIENT_CERT_FILE" "$(derived_env ELITEA_INVENTORY_CLIENT_CERT_FILE)" "/run/elitea-inventory/tls.crt"
expect "derived ELITEA_INVENTORY_CLIENT_KEY_FILE" "$(derived_env ELITEA_INVENTORY_CLIENT_KEY_FILE)" "/run/elitea-inventory/tls.key"
expect "derived ELITEA_INVENTORY_CA_FILE" "$(derived_env ELITEA_INVENTORY_CA_FILE)" "/run/elitea-inventory/ca.crt"
expect "derived client material Secret (the facade-client Certificate's)" \
  "$(printf '%s' "$derived" | yq eval-all 'select(.kind == "Deployment" and .metadata.name == "elitea-main") | .spec.template.spec.volumes[] | select(.name == "inventory-client-material") | .secret.secretName' -)" \
  "elitea-main-inventory-client-tls"
dep() { printf '%s' "$manifest" | yq eval-all "select(.kind == \"Deployment\" and .metadata.name == \"elitea-inventory\") | $1" -; }
expect "two container ports: the gRPC listener and the admin port" "$(dep '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].ports[].name' | tr '\n' ' ')" "platform-grpc admin "
expect "the admin address" "$(dep '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_ADMIN_ADDR") | .value')" ":9090"
expect "the admin container port" "$(dep '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].ports[] | select(.name == "admin") | .containerPort')" "9090"
expect "the default allowlist is elitea-main" "$(dep '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_PLATFORM_CLIENTS") | .value')" "elitea-main"
expect "the listener address" "$(dep '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_PLATFORM_GRPC_ADDR") | .value')" ":9443"
# The probes ask the plain-HTTP admin port: the gRPC listener needs a client
# certificate the kubelet does not have, and readiness must carry the owner
# claim (#1359), which a TCP accept cannot.
for probe in livenessProbe readinessProbe; do
  expect "host $probe: httpGet on the admin port" "$(dep "((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].$probe.httpGet.port")" "admin"
  expect "host $probe: no tcpSocket" "$(dep "((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].$probe.tcpSocket")" "null"
done
expect "host liveness path" "$(dep '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].livenessProbe.httpGet.path')" "/healthz"
expect "host readiness path" "$(dep '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].readinessProbe.httpGet.path')" "/readyz"
expect "the Service exposes the gRPC port only" "$(printf '%s' "$manifest" | yq eval-all 'select(.kind == "Service" and .metadata.name == "elitea-inventory-svc") | .spec.ports[] | .name + ":" + (.port | tostring)' - | tr '\n' ' ')" "platform-grpc:9443 "
expect "the NetworkPolicy admits one port" "$(printf '%s' "$manifest" | yq eval-all 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-inventory-netpol") | .spec.ingress[].ports[].port' - | tr '\n' ' ')" "9443 "

echo "== the engine metrics port: on the engine sidecar, the scraper only (ADR-0058 E8.10) =="
engine() { printf '%s' "$1" | yq eval-all "select(.kind == \"Deployment\" and .metadata.name == \"elitea-inventory\") | ((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[] | select(.name == \"engine\") | $2" -; }
netpol_ports() { printf '%s' "$1" | yq eval-all 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-inventory-netpol") | .spec.ingress[].ports[].port' - | tr '\n' ' '; }
expect "the engine container port" "$(engine "$manifest" '.ports[] | .name + ":" + (.containerPort | tostring)' | tr '\n' ' ')" "engine-metrics:9464 "
expect "the engine listens on the pod address" "$(engine "$manifest" '.env[] | select(.name == "ELITEA_ENGINE_METRICS_ADDR") | .value')" '$(ELITEA_POD_IP):9464'
expect "the pod address comes from the downward API" "$(engine "$manifest" '.env[] | select(.name == "ELITEA_POD_IP") | .valueFrom.fieldRef.fieldPath')" "status.podIP"
expect "the host container does not carry the engine address" "$(dep '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_ENGINE_METRICS_ADDR") | .name')" ""
# The scraper: networkPolicies.metricsFrom. It is admitted to the engine port
# and to the host's admin port, and to nothing else; the probe peers are not
# admitted to the engine port.
scraped="$(render $COMPLETE \
  --set 'networkPolicies.metricsFrom[0].namespaceSelector.matchLabels.kubernetes\.io/metadata\.name=monitoring' \
  --set 'networkPolicies.probeFrom[0].namespaceSelector.matchLabels.kubernetes\.io/metadata\.name=probes')" \
  || fail "a render with a scraper fails: $scraped"
expect "with a scraper: the gRPC, admin and engine ports" "$(netpol_ports "$scraped")" "9443 9090 9464 "
expect "the engine port admits the scraper only" "$(printf '%s' "$scraped" | yq eval-all 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-inventory-netpol") | .spec.ingress[] | select(.ports[0].port == 9464) | .from[] | .namespaceSelector.matchLabels."kubernetes.io/metadata.name"' - | tr '\n' ' ')" "monitoring "
off="$(render $COMPLETE --set inventory.engine.metrics.enabled=false \
  --set 'networkPolicies.metricsFrom[0].namespaceSelector.matchLabels.kubernetes\.io/metadata\.name=monitoring')" \
  || fail "a render with the engine metrics off fails: $off"
expect "off: no engine port" "$(engine "$off" '.ports')" "null"
expect "off: no engine address" "$(engine "$off" '.env[] | select(.name == "ELITEA_ENGINE_METRICS_ADDR") | .name')" ""
expect "off: no engine rule" "$(netpol_ports "$off")" "9443 9090 "
moved="$(render $COMPLETE --set inventory.engine.metrics.port=9465)" || fail "a render with another engine port fails: $moved"
expect "another engine port" "$(engine "$moved" '.env[] | select(.name == "ELITEA_ENGINE_METRICS_ADDR") | .value')" '$(ELITEA_POD_IP):9465'
refuses "the engine metrics port on the host's admin port" --set inventory.engine.metrics.port=9090
refuses "the engine metrics port on the host's gRPC port" --set inventory.engine.metrics.port=9443
refuses "engine metrics port 0 (not a way to turn it off)" --set inventory.engine.metrics.port=0

echo "== the cancellation fan-out: the host dials NATS as elitea-inventory (#1359) =="
expect "NATS URL" "$(dep '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_NATS_URL") | .value')" "tls://elitea-nats.default.svc.cluster.local:4222"
for f in CA:ca.crt CERT:tls.crt KEY:tls.key; do
  expect "NATS ${f%%:*} file in the mount" "$(dep "((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == \"ELITEA_INVENTORY_NATS_TLS_${f%%:*}_FILE\") | .value")" "$(dep '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].volumeMounts[] | select(.name == "nats-client-tls") | .mountPath')/${f#*:}"
done
expect "the NATS client Secret is mounted" "$(dep '.spec.template.spec.volumes[] | select(.name == "nats-client-tls") | .secret.secretName')" "elitea-inventory-nats-client-tls"
expect "its Certificate names the SUBAPP user" "$(printf '%s' "$manifest" | yq eval-all 'select(.kind == "Certificate" and .metadata.name == "elitea-inventory-nats-client") | .spec.uris[0]' -)" "spiffe://elitea.internal/nats/elitea-inventory"

echo "== the platform gRPC service is configured, exposed and admitted together =="
grpc="$(render $COMPLETE --set 'inventory.platformGrpc.clients={elitea-main,elitea-main.ns.svc}' --set inventory.platformGrpc.port=9555)" \
  || fail "the platform gRPC service does not render: $grpc"
gp() { printf '%s' "$grpc" | yq eval-all "select(.kind == \"Deployment\" and .metadata.name == \"elitea-inventory\") | $1" -; }
expect "gRPC container port" "$(gp '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].ports[] | select(.name == "platform-grpc") | .containerPort')" "9555"
expect "gRPC allowlist" "$(gp '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_PLATFORM_CLIENTS") | .value')" "elitea-main,elitea-main.ns.svc"
expect "gRPC address" "$(gp '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_PLATFORM_GRPC_ADDR") | .value')" ":9555"
expect "the engine container gets neither" "$(gp '((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].env[].name' | grep -c 'PLATFORM_CLIENTS\|PLATFORM_GRPC_ADDR' || true)" "0"
expect "the Service port" "$(printf '%s' "$grpc" | yq eval-all 'select(.kind == "Service" and .metadata.name == "elitea-inventory-svc") | .spec.ports[] | select(.name == "platform-grpc") | .port' -)" "9555"
expect "the Service targets the named port" "$(printf '%s' "$grpc" | yq eval-all 'select(.kind == "Service" and .metadata.name == "elitea-inventory-svc") | .spec.ports[] | select(.name == "platform-grpc") | .targetPort' -)" "platform-grpc"
# The headless Service that elitea-main dials: no cluster IP, the same port and
# the same pods. DNS gives one address for each ready replica.
hl() { printf '%s' "$grpc" | yq eval-all "select(.kind == \"Service\" and .metadata.name == \"elitea-inventory-grpc\") | $1" -; }
expect "the headless Service has no cluster IP" "$(hl '.spec.clusterIP')" "None"
expect "the headless Service port" "$(hl '.spec.ports[] | select(.name == "platform-grpc") | .port')" "9555"
expect "the headless Service selects the Deployment's pods" "$(hl '.spec.selector."app.kubernetes.io/name"')" "elitea-inventory"
expect "NetworkPolicy ports" "$(printf '%s' "$grpc" | yq eval-all 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-inventory-netpol") | .spec.ingress[].ports[].port' - | tr '\n' ' ')" "9555 "
expect "NetworkPolicy peers on the gRPC port: elitea-main only" "$(printf '%s' "$grpc" | yq eval-all 'select(.kind == "NetworkPolicy" and .metadata.name == "elitea-inventory-netpol") | .spec.ingress[] | select(.ports[0].port == 9555) | .from[].podSelector.matchLabels."app.kubernetes.io/name"' - | tr '\n' ' ')" "elitea-main "
refuses "the provider without mutual TLS" --set inventory.mtls.enabled=false
refuses "an empty allowlist: a listener that admits nobody" --set 'inventory.platformGrpc.clients={}'
refuses "the retired HTTPS service port" --set inventory.service.port=8443
refuses "the platform env set by hand beside the values" --set 'inventory.platformGrpc.clients={elitea-main}' --set inventory.env.ELITEA_INVENTORY_PLATFORM_CLIENTS=elitea-main
refuses "the admin address set by hand beside the values" --set inventory.env.ELITEA_INVENTORY_ADMIN_ADDR=:9091
refuses "the admin port on the gRPC port" --set inventory.admin.port=9443
refuses "an allowlist that does not name elitea-main" --set 'inventory.platformGrpc.clients={someone-else}'
# The expected name follows the client material. Chart-issued (the default):
# elitea-main, and a stated main.platformClientName that differs is refused.
# Operator-supplied (main mounts a Secret the chart did not issue): the
# allowlist is checked against main.platformClientName instead.
refuses "a custom main.platformClientName while the chart issues the certificate" --set 'inventory.platformGrpc.clients={platform-main}' --set main.platformClientName=platform-main
refuses "operator material whose allowlist does not name main.platformClientName" --set 'inventory.platformGrpc.clients={elitea-main}' --set main.platformClientName=platform-main --set main.fileConfig.inventoryClientMaterial.secretName=my-own-material
operator="$(render $COMPLETE --set 'inventory.platformGrpc.clients={platform-main}' --set main.platformClientName=platform-main --set main.fileConfig.inventoryClientMaterial.secretName=my-own-material)" \
  || fail "operator-supplied client material with its own name does not render: $operator"
expect "operator material: the allowlist carries the operator's name" "$(printf '%s' "$operator" | yq eval-all 'select(.kind == "Deployment" and .metadata.name == "elitea-inventory") | ((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == "ELITEA_INVENTORY_PLATFORM_CLIENTS") | .value' -)" "platform-main"

# ── elitea-main's side of the platform service (#1244) ───────────────────────
#
# The caller is configured WITH the service: when the engine serves it and the
# facade is on, elitea-main's ConfigMap carries the target without the operator
# stating it. The target is the HEADLESS Service (<grpcName>:<port>), so
# elitea-main balances its calls over all replicas (round_robin). The server
# name stays the ClusterIP Service, which the certificate SAN names. Off,
# nothing is derived; an explicit value wins and then the chart sets no server
# name; and a target beside a facade that is off is refused, as cmd/elitea-main
# refuses it at boot.

echo "== elitea-main is told where the platform service is =="
main_env() { printf '%s' "$1" | yq eval-all "select(.kind == \"ConfigMap\" and .metadata.name == \"elitea-main-config\") | .data.$2" -; }
expect "the default: derived from the Service and the gRPC port" "$(main_env "$manifest" ELITEA_INVENTORY_PLATFORM_GRPC_TARGET)" "elitea-inventory-grpc:9443"
expect "the default: the server name is the ClusterIP Service (the SAN)" "$(main_env "$manifest" ELITEA_INVENTORY_SERVER_NAME)" "elitea-inventory-svc"
expect "on: the target is the Service and the platform port" "$(main_env "$grpc" ELITEA_INVENTORY_PLATFORM_GRPC_TARGET)" "elitea-inventory-grpc:9555"
explicit="$(render $COMPLETE --set 'inventory.platformGrpc.clients={elitea-main}' --set main.env.ELITEA_INVENTORY_PLATFORM_GRPC_TARGET=inventory.elsewhere:9443)" \
  || fail "an explicit target does not render: $explicit"
expect "an explicit target wins" "$(main_env "$explicit" ELITEA_INVENTORY_PLATFORM_GRPC_TARGET)" "inventory.elsewhere:9443"
expect "an explicit target: the chart sets no server name" "$(main_env "$explicit" ELITEA_INVENTORY_SERVER_NAME)" ""
if render --set main.env.ELITEA_INVENTORY_PLATFORM_GRPC_TARGET=elitea-inventory-svc:9443 >/dev/null 2>&1; then
  fail "a platform target beside a facade that is off renders"
else
  note "refused: a target with the facade off"
fi

# ── The platform listener: the only way back to elitea-main (#1359 U2/U5) ──
#
# BOTH containers trust the runtime CA (that one key of the worker's material
# Secret) and present inventory.callbackClient. The host dials
# ArtifactObjectService at ARTIFACT_SERVICE_URL; the engine dials ModelService,
# ArtifactObjectService and InternalToolService.InvokeToolkit at
# MODEL_SERVICE_URL. elitea-main admits dns:elitea-subapp-callback to all three
# services, and the Inventory pods on the platform port and NOT on 8080 (the
# HTTP test_tool hop is gone).

echo "== the host and the engine reach elitea-main over gRPC on the platform listener =="
ie() { printf '%s' "$manifest" | yq eval-all "select(.kind == \"Deployment\" and .metadata.name == \"elitea-inventory\") | $1" -; }
ienv() { ie "((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[1].env[] | select(.name == \"$1\") | .value"; }
expect "engine MODEL_SERVICE_URL" "$(ienv ELITEA_INVENTORY_MODEL_SERVICE_URL)" "https://elitea-main:9446"
expect "engine callback CA" "$(ienv ELITEA_INVENTORY_CALLBACK_CA_FILE)" "/run/elitea-runtime-ca/runtime-ca.crt"
expect "engine callback certificate" "$(ienv ELITEA_INVENTORY_CALLBACK_CERT_FILE)" "/run/elitea-callback-client/tls.crt"
expect "engine callback key" "$(ienv ELITEA_INVENTORY_CALLBACK_KEY_FILE)" "/run/elitea-callback-client/tls.key"
hostenv() { ie "((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[0].env[] | select(.name == \"$1\") | .value"; }
expect "host ARTIFACT_SERVICE_URL" "$(hostenv ELITEA_INVENTORY_ARTIFACT_SERVICE_URL)" "https://elitea-main:9446"
expect "host callback CA" "$(hostenv ELITEA_INVENTORY_CALLBACK_CA_FILE)" "/run/elitea-runtime-ca/runtime-ca.crt"
expect "host callback certificate" "$(hostenv ELITEA_INVENTORY_CALLBACK_CERT_FILE)" "/run/elitea-callback-client/tls.crt"
expect "host callback key" "$(hostenv ELITEA_INVENTORY_CALLBACK_KEY_FILE)" "/run/elitea-callback-client/tls.key"
expect "the host dials no model" "$(hostenv ELITEA_INVENTORY_MODEL_SERVICE_URL)" ""
for c in 0 1; do
  expect "container $c mounts" "$(ie "((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[$c].volumeMounts[] | select(.name == \"runtime-ca\" or .name == \"callback-client\") | .mountPath" | tr '\n' ' ')" "/run/elitea-runtime-ca /run/elitea-callback-client "
done
expect "only runtime-ca.crt leaves the worker Secret" "$(ie '.spec.template.spec.volumes[] | select(.name == "runtime-ca") | .secret.items[].key' | tr '\n' ' ')" "runtime-ca.crt "
expect "the callback client comes from its own Secret" "$(ie '.spec.template.spec.volumes[] | select(.name == "callback-client") | .secret.secretName')" "elitea-inventory-callback-client"
for var in ELITEA_MODEL_SERVICE_CLIENTS ELITEA_ARTIFACT_SERVICE_CLIENTS ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS ELITEA_SECURITY_SIGNAL_CLIENTS; do
  expect "elitea-main's $var admits the callback identity" \
    "$(main_env "$manifest" $var | tr ',' '\n' | grep -cx 'dns:elitea-subapp-callback')" "1"
done
expect "no HTTP callback origin is rendered" "$(main_env "$manifest" ELITEA_INVENTORY_CALLBACK_BASE_URL)" "null"
inp() { printf '%s' "$manifest" | yq eval-all "select(.kind == \"NetworkPolicy\" and .metadata.name == \"elitea-main-netpol\") | .spec.ingress[] | select(.ports[0].port == $1) | .from[].podSelector.matchLabels.\"app.kubernetes.io/name\"" - | grep -cx elitea-inventory || true; }
expect "elitea-main admits Inventory on the platform port" "$(inp 9446)" "1"
expect "elitea-main does NOT admit Inventory on 8080" "$(inp 8080)" "0"
refuses_with() {
  local description="$1" text="$2"; shift 2
  local output
  if output="$(render "$@" 2>&1)"; then
    fail "accepted: $description"
  elif printf '%s' "$output" | grep -q -- "$text"; then
    note "refused: $description"
  else
    fail "refused for another reason ($description): $(printf '%s' "$output" | grep Error | tail -1)"
  fi
}
refuses_with "Inventory without the runtime plane" "inventory.enabled needs main.runtime.enabled" \
  ${COMPLETE#"$RUNTIME "}
refuses_with "Inventory without a callback client Secret" "inventory.enabled needs inventory.callbackClient.secretName" \
  $COMPLETE --set inventory.callbackClient.secretName=
# The host's own fixture runner (no sidecar, no model calls) still uploads its
# graph over ArtifactObjectService, so it needs the runtime plane too.
refuses_with "a fixture-runner Inventory without the runtime plane" "inventory.enabled needs main.runtime.enabled" \
  ${COMPLETE#"$RUNTIME "} --set inventory.env.ELITEA_INVENTORY_RUNNER=fixture --set inventory.env.ELITEA_INVENTORY_ENGINE_SOCKET=
refuses_with "the retired engine.callbackCa" "inventory.engine.callbackCa was removed" \
  $COMPLETE --set inventory.engine.callbackCa.secretName=private-ca
for name in ELITEA_INVENTORY_MODEL_SERVICE_URL ELITEA_INVENTORY_ARTIFACT_SERVICE_URL ELITEA_INVENTORY_CALLBACK_CA_FILE ELITEA_INVENTORY_CALLBACK_CERT_FILE ELITEA_INVENTORY_CALLBACK_KEY_FILE; do
  refuses_with "inventory.env.$name set by hand" "inventory.env sets $name" $COMPLETE --set inventory.env.$name=x
done

# ── The engine reaches elitea-vector (ADR-0031) ──────────────────────────────
#
# The native engine keeps its entity vectors in elitea-vector and refuses to start
# without ELITEA_INVENTORY_VECTOR_URL. With this chart's elitea-vector the chart
# derives it from the Service; with neither that nor an explicit value the
# render is refused; an explicit value wins.

echo "== the engine reaches elitea-vector =="
CHART_VECTOR="--set vector.enabled=true --set qdrant.enabled=true "
engine_vector_url() {
  printf '%s' "$1" | yq eval-all 'select(.kind == "Deployment" and .metadata.name == "elitea-inventory") | ((.spec.template.spec.containers // []) + (.spec.template.spec.initContainers // []))[] | select(.name == "engine") | .env[] | select(.name == "ELITEA_INVENTORY_VECTOR_URL") | .value' -
}
with_chart_vector="$(render ${COMPLETE/"$VECTOR"/} $CHART_VECTOR --set inventory.env.ELITEA_INVENTORY_RUNNER=sidecar)" \
  || fail "the native engine beside this chart's elitea-vector does not render: $with_chart_vector"
expect "derived from this chart's elitea-vector" "$(engine_vector_url "$with_chart_vector")" "https://elitea-vector:9470"
explicit_vector="$(render $COMPLETE $CHART_VECTOR --set inventory.env.ELITEA_INVENTORY_RUNNER=sidecar)" \
  || fail "an explicit elitea-vector beside this chart's does not render: $explicit_vector"
expect "an explicit elitea-vector wins" "$(engine_vector_url "$explicit_vector" | sort -u)" "https://vector.elsewhere.invalid:9470"
refuses_with "a native engine with no elitea-vector" "inventory.env.ELITEA_INVENTORY_VECTOR_URL for an elitea-vector deployed elsewhere" \
  ${COMPLETE/"$VECTOR"/} --set inventory.env.ELITEA_INVENTORY_RUNNER=sidecar
if fixture_novector="$(render ${COMPLETE/"$VECTOR"/} --set inventory.env.ELITEA_INVENTORY_RUNNER=sidecar --set inventory.engine.runner=fixture 2>&1)"; then
  expect "the fixture runner needs no elitea-vector" "$(engine_vector_url "$fixture_novector")" ""
else
  fail "a fixture engine with no elitea-vector does not render: $fixture_novector"
fi

# #4870: subapps.safeToEvict. The default leaves the pod as it is; true asks
# the cluster autoscaler to leave the nodes of both hosts alone.
echo "== subapps.safeToEvict =="
evict_annotation() {
  printf '%s' "$1" | yq eval-all 'select(.kind == "Deployment" and .metadata.name == "elitea-inventory") | .spec.template.metadata.annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"]' -
}
default_evict="$(render $COMPLETE)" || fail "the default does not render: $default_evict"
expect "by default the inventory pod has no safe-to-evict annotation" "$(evict_annotation "$default_evict")" "null"
guarded="$(render $COMPLETE --set subapps.safeToEvict=true)" || fail "subapps.safeToEvict=true does not render: $guarded"
expect "subapps.safeToEvict=true marks the inventory pod not safe to evict" "$(evict_annotation "$guarded")" "false"
# Nothing else changes: the two renders differ in the annotation lines only.
changed="$(diff <(printf '%s\n' "$default_evict") <(printf '%s\n' "$guarded") | grep '^[<>]' | grep -v 'annotations:\|safe-to-evict' || true)"
[ -z "$changed" ] || fail "subapps.safeToEvict=true changes more than the annotation of the inventory pod: $changed"

if [ "$failures" -ne 0 ]; then
  echo "render-inventory: $failures assertion(s) failed" >&2
  exit 1
fi
echo "render-inventory: every assertion passed"
