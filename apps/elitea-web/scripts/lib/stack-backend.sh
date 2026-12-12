# shellcheck shell=bash
# stack-backend.sh — every call a stack script makes on its running stack, in
# one place, for two backends:
#
#   E2E_STACK=compose (default)  docker/podman compose, exactly as before: the
#                                same commands, flags and container lookups.
#   E2E_STACK=native             the self-hosted pool, which has no container
#                                runtime: scripts/e2e/native-stack.mjs runs the
#                                compose services as processes from a table in
#                                deploy/native/ (E2E_NATIVE_TABLE), and the
#                                in-container commands become host commands
#                                (psql to `postgres`, the binaries from
#                                E2E_NATIVE_BIN, rc on the host).
#
# Sourced by apps/elitea-web/scripts/e2e-stack.sh. The caller sets REPO_ROOT,
# E2E_PROJECT and COMPOSE_F (compose's project and files) before calling
# stack_init, and sources lib/container-lookup.sh and lib/compose-detect.sh
# first. deploy/scripts/standalone-stack.sh (and embedding-path-check.sh) set
# E2E_NATIVE_TABLE to deploy/native/standalone-full.mjs and use the same
# functions, plus the service-addressed ones at the end of this file (a psql
# in `postgres`, a one-shot run again, one service's health, logs and
# environment, every service settled).

E2E_STACK="${E2E_STACK:-compose}"
NATIVE_STACK="${REPO_ROOT}/scripts/e2e/native-stack.mjs"
# The object store as a probe reaches it: rustfs on the compose network, and
# 127.0.0.1:9000 natively, where rustfs binds loopback only (it refuses its
# name-map alias as a bind host; RUSTFS_BIND in deploy/native/e2e-standalone.mjs).
if [ "$E2E_STACK" = native ]; then
  STACK_S3_ENDPOINT="http://127.0.0.1:9000"
else
  STACK_S3_ENDPOINT="http://rustfs:9000"
fi
export STACK_S3_ENDPOINT

# stack_browser_source: the source address a browser-origin probe connects
# from. elitea-main's edge withholds /readyz and /startupz from every peer but
# a loopback one (internal/api/webedge fromLoopback). On compose the host's
# curl arrives through the port forward from a non-loopback address, so the
# check sees what a browser sees. Natively every service listens on loopback
# only, and a plain curl would be a trusted loopback peer. So the probe binds
# the host's own non-loopback IPv4 as its source: Linux delivers that to a
# 127.0.0.x listener, which then sees a non-loopback peer, as on compose, and
# nothing has to listen off loopback. Compose: empty (no binding). Native with
# no such address: exits non-zero, because a loopback probe would pass for the
# wrong reason.
stack_browser_source() {
  [ "$E2E_STACK" = native ] || return 0
  node -e '
    const os = require("node:os");
    const a = Object.values(os.networkInterfaces()).flat()
      .find((i) => i && i.family === "IPv4" && !i.internal);
    if (!a) { console.error("no non-loopback IPv4 address to probe the browser origin from"); process.exit(1); }
    console.log(a.address);'
}

# stack_init: pick the backend. Compose mode needs a compose binary; native
# mode needs node (the supervisor) and must not look for docker or podman.
stack_init() {
  case "$E2E_STACK" in
    compose)
      detect_compose_bin
      # The first word of COMPOSE_BIN: podman or docker, for exec/run/ps.
      EXEC_BIN="${COMPOSE_BIN%% *}"
      ;;
    native)
      command -v node >/dev/null || { echo "ERROR: E2E_STACK=native needs node on PATH (the supervisor)" >&2; exit 1; }
      export E2E_NATIVE_TABLE="${E2E_NATIVE_TABLE:-${REPO_ROOT}/deploy/native/e2e-standalone.mjs}"
      : "${E2E_NATIVE_BIN:?E2E_STACK=native needs E2E_NATIVE_BIN, the build directory of the native binaries}"
      export E2E_NATIVE_BIN
      COMPOSE_BIN="native-stack"
      EXEC_BIN="native-stack"
      ;;
    *)
      echo "ERROR: E2E_STACK must be compose or native (got ${E2E_STACK})" >&2
      exit 1
      ;;
  esac
}

native_stack() {
  node "$NATIVE_STACK" "$@"
}

# stack_up: start every service and wait until each is healthy. On failure,
# print the state and the tail of every service that is not running and
# healthy into the job log, then fail.
stack_up() {
  if [ "$E2E_STACK" = native ]; then
    native_stack up --wait
    return
  fi
  # --wait: wait for every healthcheck to report healthy before returning.
  # elitea-main runs migrations on startup; postgres is its dependency.
  # --remove-orphans drops the `traefik` container a pre-#1359 stack still
  # runs; it holds E2E_PORT, which elitea-main now publishes itself.
  # A service that dies before it is healthy fails `up --wait` with only
  # "container ... exited (1)"; its reason is in its own log, and the
  # `logs` step's file is an artifact nobody opens first (#1359: elitea-main
  # refused its platform key and the job log said nothing). So on this
  # failure print, into the job log, the tail of every service that is not
  # running or not healthy, then fail as before. Never fatal itself.
  # shellcheck disable=SC2086 # COMPOSE_BIN and COMPOSE_F are word lists.
  if ! $COMPOSE_BIN $COMPOSE_F up -d --wait --remove-orphans; then
    echo "✗ The E2E stack did not come up. Services that are not running and healthy:" >&2
    # shellcheck disable=SC2086
    $COMPOSE_BIN $COMPOSE_F ps -a >&2 || true
    # A one-shot that exited 0 (bucket init, NATS bootstrap) is fine.
    # shellcheck disable=SC2086
    for service in $($COMPOSE_BIN $COMPOSE_F ps -a --format '{{.Service}} {{.State}} {{.ExitCode}} {{.Health}}' 2>/dev/null \
        | awk '($2 != "running" && $3 != "0") || ($2 == "running" && $4 != "" && $4 != "healthy") { print $1 }' \
        | sort -u); do
      echo "=== ${service}: last 80 log lines ===" >&2
      # shellcheck disable=SC2086
      $COMPOSE_BIN $COMPOSE_F logs --no-color --tail 80 "$service" >&2 || true
    done
    return 1
  fi
}

# stack_down: stop the stack and drop its data (compose's volumes).
stack_down() {
  if [ "$E2E_STACK" = native ]; then
    native_stack down -v
    return
  fi
  # shellcheck disable=SC2086
  $COMPOSE_BIN $COMPOSE_F down --remove-orphans -v
}

# stack_restart <service>: restart one service; does not wait for it.
stack_restart() {
  if [ "$E2E_STACK" = native ]; then
    native_stack restart "$@"
    return
  fi
  # shellcheck disable=SC2086
  $COMPOSE_BIN $COMPOSE_F restart "$@"
}

# stack_stop_service <service>: stop one service and leave it stopped (compose
# `stop`: `restart: unless-stopped` does not bring it back). Compose only: the
# native supervisor has no single-service stop, so this refuses there rather
# than reporting a stop that did not happen.
stack_stop_service() {
  if [ "$E2E_STACK" = native ]; then
    echo "stack_stop_service: compose only (the native supervisor stops no single service)" >&2
    return 2
  fi
  # shellcheck disable=SC2086
  $COMPOSE_BIN $COMPOSE_F stop "$@"
}

# stack_start_service <service>: start a stopped service again; does not wait.
stack_start_service() {
  if [ "$E2E_STACK" = native ]; then
    echo "stack_start_service: compose only" >&2
    return 2
  fi
  # shellcheck disable=SC2086
  $COMPOSE_BIN $COMPOSE_F start "$@"
}

# stack_recreate_wait <service…>: recreate services with the CURRENT
# environment (a compose `${VAR}` or a native table's env.VAR read now) and
# wait until each is healthy. Compose: `up --no-deps --force-recreate --wait`,
# and a profiled service (saml-idp) is named, which starts it. Native: a
# `restart --wait` of each, whose table is read again with this environment.
stack_recreate_wait() {
  if [ "$E2E_STACK" = native ]; then
    local service
    for service in "$@"; do
      native_stack restart "$service" --wait || return 1
    done
    return
  fi
  # shellcheck disable=SC2086
  $COMPOSE_BIN $COMPOSE_F up -d --no-deps --force-recreate --wait "$@"
}

# stack_ps [--all]: the services and their state, for a log.
stack_ps() {
  if [ "$E2E_STACK" = native ]; then
    native_stack ps
    return
  fi
  # shellcheck disable=SC2086
  $COMPOSE_BIN $COMPOSE_F ps "$@"
}

# stack_logs: every service's log, with timestamps, uncoloured.
stack_logs() {
  if [ "$E2E_STACK" = native ]; then
    native_stack logs --timestamps
    return
  fi
  # shellcheck disable=SC2086
  $COMPOSE_BIN $COMPOSE_F logs --no-color --timestamps
}

# stack_container <service> [pattern]: a handle for stack_psql/stack_exec_main,
# empty when the service is not running. Compose: the container name, found
# among `ps` names by pattern (default the service), preferring this project's
# (container-lookup.sh). Native: the service name, when the supervisor has it
# running.
stack_container() {
  local service="$1" pattern="${2:-$1}"
  if [ "$E2E_STACK" = native ]; then
    native_stack ps --running "$service" 2>/dev/null || true
    return
  fi
  resolve_container_name "$E2E_PROJECT" "$pattern" "$($EXEC_BIN ps --format '{{.Names}}' 2>/dev/null || true)"
}

# stack_psql <container> <psql args…>: psql in the stack's database, stdin
# passed through. Compose: inside the postgres container (its socket, trust).
# Native: to `postgres` over TCP as the compose service's user.
stack_psql() {
  local container="$1"
  shift
  if [ "$E2E_STACK" = native ]; then
    PGPASSWORD="${E2E_NATIVE_PGPASSWORD:-elitea}" psql -h postgres -p 5432 "$@"
    return
  fi
  $EXEC_BIN exec -i "$container" psql "$@"
}

# stack_exec_main <container> /<binary> [args…]: one of elitea-main's image
# binaries (/elitea-migrate, /elitea-main -healthcheck) with elitea-main's
# environment. Native: the same binary from E2E_NATIVE_BIN, under the
# supervisor's `exec`, which gives it elitea-main's table environment.
stack_exec_main() {
  local container="$1" binary="$2"
  shift 2
  if [ "$E2E_STACK" = native ]; then
    native_stack exec elitea-main -- "${E2E_NATIVE_BIN}/${binary#/}" "$@"
    return
  fi
  $EXEC_BIN exec "$container" "$binary" "$@"
}

# stack_exec_main_env <container> <K=V>… -- /<binary> [args…]: stack_exec_main
# with the variables set over elitea-main's environment. The seed's
# elitea-migrate passes use it to run as the database OWNER (issue 3488):
# elitea-main itself serves as the app role.
stack_exec_main_env() {
  local container="$1"
  shift
  local vars=()
  while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do
    vars+=("$1")
    shift
  done
  [ "${1:-}" = "--" ] || { echo "stack_exec_main_env: missing -- before the binary" >&2; return 2; }
  shift
  local binary="$1"
  shift
  if [ "$E2E_STACK" = native ]; then
    native_stack exec elitea-main -- env "${vars[@]}" "${E2E_NATIVE_BIN}/${binary#/}" "$@"
    return
  fi
  local flags=()
  local v
  for v in "${vars[@]}"; do
    flags+=(-e "$v")
  done
  $EXEC_BIN exec "${flags[@]}" "$container" "$binary" "$@"
}

# stack_probe <image> <host dir|""> <script>: a one-off tool on the stack's
# network, the host directory (if any) at $PROBE_SRC. Compose: `run --rm` of
# the image on the project network, the directory mounted read-only at /src.
# Native: the same script with sh on the host, whose names resolve through
# the pod's hostAliases; the image's tool must be on PATH (the runner image
# carries rc, psql, openssl).
stack_probe() {
  local image="$1" dir="$2" script="$3"
  if [ "$E2E_STACK" = native ]; then
    PROBE_SRC="$dir" sh -c "$script"
    return
  fi
  if [ -n "$dir" ]; then
    $EXEC_BIN run --rm --network "${E2E_PROJECT}_default" -v "${dir}:/src:ro" -e PROBE_SRC=/src \
      --entrypoint sh "$image" -c "$script"
  else
    $EXEC_BIN run --rm --network "${E2E_PROJECT}_default" --entrypoint sh "$image" -c "$script"
  fi
}

# ── Service-addressed calls (standalone-stack.sh) ────────────────────────────
# Compose's `<compose> exec -T postgres psql`, `run --rm --no-deps`, `ps`,
# `logs` and `inspect`, addressed by SERVICE name rather than container name.

# stack_service_psql ARGS…: psql in the postgres service (stdin passes through).
stack_service_psql() {
  if [ "$E2E_STACK" = native ]; then
    PGPASSWORD="${E2E_NATIVE_PGPASSWORD:-elitea}" psql -h postgres -p 5432 "$@"
    return
  fi
  $COMPOSE_BIN $COMPOSE_F exec -T postgres psql "$@"
}

# stack_run_once SERVICE [ARGS…]: run a one-shot again, without its
# dependencies, and wait for it. Natively the table's own arguments run: ARGS
# must be exactly those (the caller states them for the compose call).
stack_run_once() {
  local service="$1"
  shift
  if [ "$E2E_STACK" = native ]; then
    native_stack run-init "$service"
    return
  fi
  $COMPOSE_BIN $COMPOSE_F run --rm --no-deps "$service" "$@"
}

# stack_service_healthy SERVICE: exit 0 when SERVICE runs and is healthy (or
# has no health check). Native only: standalone-stack.sh keeps its compose
# `ps --format json` reader for compose.
stack_service_healthy() {
  if [ "$E2E_STACK" = native ]; then
    native_stack ps --json 2>/dev/null | node -e '
      const rows = JSON.parse(require("fs").readFileSync(0, "utf8"));
      const r = rows.find((x) => x.service === process.argv[1]);
      process.exit(r && r.state === "running" && (r.health === "" || r.health === "healthy") ? 0 : 1);
    ' "$1"
    return
  fi
  echo "stack_service_healthy: native only" >&2
  return 2
}

# stack_settled: exit 0 when every service runs healthy and every one-shot
# exited 0; print the others on stderr. Native only, as stack_service_healthy.
stack_settled() {
  if [ "$E2E_STACK" = native ]; then
    native_stack ps --json 2>/dev/null | node -e '
      const rows = JSON.parse(require("fs").readFileSync(0, "utf8"));
      const bad = rows.filter((r) => (r.init ? !(r.state === "exited" && r.exit === 0) : !(r.state === "running" && (r.health === "" || r.health === "healthy"))));
      for (const r of bad) console.error(`${r.service}: ${r.state}${r.exit === null || r.exit === undefined ? "" : ` (${r.exit})`}${r.health ? ` ${r.health}` : ""}`);
      process.exit(bad.length ? 1 : 0);
    '
    return
  fi
  echo "stack_settled: native only" >&2
  return 2
}

# stack_service_logs TAIL [SERVICE…]: the last TAIL lines of each service.
stack_service_logs() {
  local tail="$1"
  shift
  if [ "$E2E_STACK" = native ]; then
    native_stack logs --tail "$tail" "$@"
    return
  fi
  $COMPOSE_BIN $COMPOSE_F logs --no-color --tail "$tail" "$@"
}

# stack_service_env SERVICE VAR: the value VAR has in SERVICE's environment.
stack_service_env() {
  if [ "$E2E_STACK" = native ]; then
    native_stack exec "$1" -- printenv "$2" 2>/dev/null || true
    return
  fi
  "${COMPOSE_BIN%% *}" inspect "${E2E_PROJECT}-$1-1" \
    --format '{{range .Config.Env}}{{println .}}{{end}}' 2>/dev/null \
    | sed -n "s/^$2=//p"
}
