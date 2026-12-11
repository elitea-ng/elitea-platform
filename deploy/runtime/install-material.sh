#!/bin/sh
# Install the generated runtime material into per-consumer volumes.
#
# Why this indirection instead of bind-mounting deploy/certs/runtime straight
# into each service: internal/security/securefile requires private material to
# carry EXACTLY owner-only bits (0600/0400) and to be readable by the reading
# process. Under rootless podman a bind-mounted host file arrives owned by
# container uid 0, so a 0600 file is unreadable by elitea-main (distroless
# `nonroot`, uid 65532) and by the worker (uid 10001) — and the fix cannot be "chmod
# 644 on the host", because securefile rejects any group/other bit on private
# material. Copying into a named volume is the only place we can set owner AND
# mode independently per consumer.
#
# Each consumer gets ONLY the material it needs. The worker never sees the
# server private keys or the signing key; elitea-main never sees the worker's
# client key.
set -eu

SRC=/src
COMPILED_ENABLED=${ELITEA_RUNTIME_RUST_COMPILED_SNAPSHOTS_ENABLED:-false}
case "$COMPILED_ENABLED" in
  false) [ -z "${ELITEA_RUNTIME_RUST_COMPILED_SNAPSHOTS_PROFILES_SHA256:-}" ] || exit 1 ;;
  true)
    pin=${ELITEA_RUNTIME_RUST_COMPILED_SNAPSHOTS_PROFILES_SHA256:-}
    [ "${#pin}" -eq 64 ] || exit 1
    case "$pin" in *[!a-f0-9]*) exit 1 ;; esac
    for name in rust-compiled-profiles.json agent-checkpoint-connection; do
      [ -f "$SRC/$name" ] && [ ! -L "$SRC/$name" ] || exit 1
    done
    size=$(wc -c < "$SRC/rust-compiled-profiles.json")
    [ "$size" -gt 0 ] && [ "$size" -le 1048576 ] || exit 1
    size=$(wc -c < "$SRC/agent-checkpoint-connection")
    [ "$size" -gt 0 ] && [ "$size" -le 16384 ] || exit 1
    measured=$(sha256sum "$SRC/rust-compiled-profiles.json")
    [ "${measured%% *}" = "$pin" ] || exit 1
    ;;
  *) exit 1 ;;
esac
CODE_OWNER_ENABLED=${ELITEA_RUNTIME_CODE_OWNER_RECOVERY_ENABLED:-false}
CODE_PLATFORM_ENABLED=${ELITEA_RUNTIME_CODE_PLATFORM_ENABLED:-false}
CODE_DEBUG_ENABLED=${ELITEA_RUNTIME_CODE_DEBUG_ARTIFACTS_ENABLED:-false}
for flag in "$CODE_OWNER_ENABLED" "$CODE_PLATFORM_ENABLED" "$CODE_DEBUG_ENABLED"; do
  case "$flag" in true|false) ;; *) exit 1 ;; esac
done
if [ "$CODE_PLATFORM_ENABLED" = true ] || [ "$CODE_DEBUG_ENABLED" = true ]; then
  [ "$CODE_OWNER_ENABLED" = true ] || exit 1
fi
# These files enter Main's volume only. No private broker material enters a runner.
if [ "$CODE_OWNER_ENABLED" = true ]; then
  for name in code-owner-client.crt code-owner-client.key; do
    [ -f "$SRC/$name" ] && [ ! -L "$SRC/$name" ] || exit 1
    size=$(wc -c < "$SRC/$name")
    [ "$size" -gt 0 ] && [ "$size" -le 1048576 ] || exit 1
  done
fi
if [ "$CODE_PLATFORM_ENABLED" = true ]; then
  [ -f "$SRC/code-platform-content-keys.json" ] && [ ! -L "$SRC/code-platform-content-keys.json" ] || exit 1
  size=$(wc -c < "$SRC/code-platform-content-keys.json")
  [ "$size" -gt 0 ] && [ "$size" -le 4096 ] || exit 1
fi
if [ "$CODE_DEBUG_ENABLED" = true ]; then
  [ -f "$SRC/agent-checkpoint-connection" ] && [ ! -L "$SRC/agent-checkpoint-connection" ] || exit 1
  size=$(wc -c < "$SRC/agent-checkpoint-connection")
  [ "$size" -gt 0 ] && [ "$size" -le 16384 ] || exit 1
fi
[ -r "$SRC/runtime-ca.crt" ] || {
  echo "ERROR: $SRC/runtime-ca.crt missing — run deploy/scripts/gen-runtime-certs.sh" >&2
  exit 1
}

# install <dest-dir> <uid:gid> <mode> <name>...
install_files() {
  dest="$1"; owner="$2"; mode="$3"; shift 3
  for name in "$@"; do
    cp "$SRC/$name" "$dest/$name"
    chown "$owner" "$dest/$name"
    chmod "$mode" "$dest/$name"
  done
}

# ── elitea-main (distroless nonroot, uid 65532) ──────────────────────────────
MAIN=/dst/main
mkdir -p "$MAIN"; chown 65532:65532 "$MAIN"; chmod 755 "$MAIN"
# PublicMaterial: readable by anyone, writable by nobody but the owner.
install_files "$MAIN" 65532:65532 0644 \
  runtime-ca.crt \
  control-server.crt output-server.crt content-server.crt \
  command-signing-keyring.json
# PrivateMaterial: owner-only, no exceptions.
install_files "$MAIN" 65532:65532 0600 \
  control-server.key output-server.key content-server.key \
  command-signing-key.pem \
  auth-attempt-key auth-pat-signing-key auth-form-users.json \
  vault-master-key

# ── elitea-worker-python (uid 10001) ─────────────────────────────────────────
# The worker never receives a server private key or the command-signing key: it
# verifies signatures with the public keyring, and reaches
# the command bus over NATS (plaintext in compose; the secured overlay mounts
# its elitea-worker certificate).
WORKER=/dst/worker
mkdir -p "$WORKER"; chown 10001:10001 "$WORKER"; chmod 700 "$WORKER"
install_files "$WORKER" 10001:10001 0644 runtime-ca.crt command-signing-keyring.json
install_files "$WORKER" 10001:10001 0600 \
  agent-worker-client.crt agent-worker-client.key \
  worker-output-spool-key \
  agent-checkpoint-connection

# ── the DeepWiki / Inventory engines (uid 10001) ─────────────────────────────
# Their model calls go over elitea.llm.v1.ModelService on elitea-main's
# platform listener (#1359 U2): they trust the runtime CA and present the
# sub-application callback identity (DNS:elitea-subapp-callback). Only those
# three files. A bind mount would hand the 0600 key to container uid 0 under
# rootless podman, unreadable by the engines' uid. Installed only when the
# compose file mounts the volume.
SUBAPP=/dst/subapp
if [ -d "$SUBAPP" ]; then
  chown 10001:10001 "$SUBAPP"; chmod 700 "$SUBAPP"
  install_files "$SUBAPP" 10001:10001 0644 runtime-ca.crt subapp-callback-client.crt
  install_files "$SUBAPP" 10001:10001 0600 subapp-callback-client.key
fi

# ── the DeepWiki / Inventory HOSTS (distroless nonroot, uid 65532) ─────────
# The same three files for the hosts' artifact calls over
# elitea.runtime.v1.ArtifactObjectService on the platform listener (#1359 U5),
# in a volume of their own: the engines' copy above is owned by 10001 with a
# 0600 key, which uid 65532 cannot read. Installed only when the compose file
# mounts the volume.
SUBAPP_HOST=/dst/subapp-host
if [ -d "$SUBAPP_HOST" ]; then
  chown 65532:65532 "$SUBAPP_HOST"; chmod 700 "$SUBAPP_HOST"
  install_files "$SUBAPP_HOST" 65532:65532 0644 runtime-ca.crt subapp-callback-client.crt
  install_files "$SUBAPP_HOST" 65532:65532 0600 subapp-callback-client.key
fi

# ── the LLM gateway (distroless nonroot, uid 65532) ─────────────────────────
# It resolves provider and guardrail secrets over
# elitea.gateway.v1.ProviderCredentialService on the platform listener
# (#2974): it trusts the runtime CA and presents its own identity
# (DNS:elitea-llm-gateway). Only those three files; no vault key. Installed
# only when the compose file mounts the volume.
LLM_GATEWAY=/dst/llm-gateway
if [ -d "$LLM_GATEWAY" ]; then
  chown 65532:65532 "$LLM_GATEWAY"; chmod 700 "$LLM_GATEWAY"
  install_files "$LLM_GATEWAY" 65532:65532 0644 runtime-ca.crt llm-gateway-client.crt
  install_files "$LLM_GATEWAY" 65532:65532 0600 llm-gateway-client.key
fi

# There is no platform-edge volume any more (#1359): elitea-main serves the
# worker's platform_origin itself, on its mTLS platform listener (:9446), with
# the content listener's keypair above.

if [ "$COMPILED_ENABLED" = true ]; then
  install_files "$MAIN" 65532:65532 0644 rust-compiled-profiles.json
  install_files "$MAIN" 65532:65532 0600 agent-checkpoint-connection
  install_files "$WORKER" 10001:10001 0600 rust-compiled-profiles.json
fi

if [ "$CODE_OWNER_ENABLED" = true ]; then
  install_files "$MAIN" 65532:65532 0644 code-owner-client.crt
  install_files "$MAIN" 65532:65532 0600 code-owner-client.key
fi
if [ "$CODE_PLATFORM_ENABLED" = true ]; then
  install_files "$MAIN" 65532:65532 0600 code-platform-content-keys.json
fi
if [ "$CODE_DEBUG_ENABLED" = true ]; then
  install_files "$MAIN" 65532:65532 0600 agent-checkpoint-connection
fi

echo "runtime material installed"
