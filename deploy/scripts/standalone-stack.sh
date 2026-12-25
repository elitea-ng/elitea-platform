#!/usr/bin/env bash
# Wrapper for the full standalone stack (deploy/docker-compose.standalone-full.yml).
#
#   certs        generate local mTLS + runtime-plane material (idempotent)
#   compose ARGS run a raw compose command (exec, restart, ps...) with the
#                stack's project and overlays (compose only)
#   psql ARGS    psql in the postgres service, stdin passed through (both
#                backends; what a caller used `compose exec -T postgres` for)
#   restart SVC  restart one service and wait until it is healthy again
#
# E2E_STACK=native runs the same verbs on the self-hosted pool, which has no
# container runtime: deploy/native/standalone-full.mjs under
# scripts/e2e/native-stack.mjs, with E2E_NATIVE_BIN the build directory
# (apps/elitea-web/scripts/lib/stack-backend.sh). There the browser port is
# 8080, `build` builds nothing, and STANDALONE_OVERLAY may name only the
# overlays that table knows.
#   build        rebuild the stack's images from source (`up` reuses existing
#                tags, so a code change needs this first)
#   up           bring the stack up and wait for healthy. It starts postgres
#                first and runs pg-collation-repair before the rest
#   pg-collation-repair
#                reindex every database whose recorded collation version
#                differs from the C library's, then record the new version.
#                Needed once on a volume that an older image created (the
#                Debian 12 to Debian 13 move changed glibc). Idempotent, and
#                a no-op on a fresh volume
#   seed         E2E/DEV CONVENIENCE, not required for a working stack: schema
#                + OIDC users + RBAC fixtures — delegates to the E2E seeder
#   seed-runtime E2E/DEV CONVENIENCE, not required for a working stack: `up`
#                already authorizes the agent worker's certificate identity
#                through the runtime-session-init service (#281) before the
#                worker starts. This exists as a manual fallback for a
#                database restored from a backup that predates that row, or a
#                stack brought up with `--no-deps`
#   seed-llm     LOCAL-MODEL CONVENIENCE, not required for a working stack:
#                writes a credential the gateway serves completions with, plus
#                the chat model and the embedding model. Defaults to the
#                offline mock (#283) unless OPENAI_API_KEY/ANTHROPIC_API_KEY
#                is set. seed-llm OWNS the embedding model name (#468).
#                It writes every row THROUGH THE PRODUCT API
#                (deploy/scripts/seed-llm-api.py), so it needs elitea-main up
#                and ELITEA_CONFIGURATIONS_ENABLED on, not just postgres. Two
#                database calls survive; both are named in
#                SEED_LLM_SQL_EXCEPTIONS and the subcommand checks its own
#                command trace against that list before it exits.
#                An operator normally does this from the admin UI instead
#                (Configurations → add an LLM provider), once logged in
#   seed-index   LOCAL-MODEL CONVENIENCE, not required for a working stack:
#                embedding model + an indexable toolkit, so the index-start route
#                and its SSE stream can be driven (#93). It creates the
#                embedding model row only when no row exists yet, so it can
#                never overwrite the name seed-llm wrote (#468)
#   seed-native  NATIVE-CLIENT CONFORMANCE CONVENIENCE (ADR-0025 WP7), not
#                required for a working stack: gives the chat persona
#                (NATIVE_CONFORMANCE_USER, default e2e-chat@autotest.local) the
#                notification update and delete grants inside its personal project and
#                one fresh unseen notification there, so the suite's
#                notification delta has a row to change. It registers no
#                native client: the suite does that itself through the admin
#                API, after it has proved the "no client, no endpoints" leg.
#                deploy/scripts/native-conformance.sh calls it
#   seed-deepwiki-public
#                DEEPWIKI NATIVE REAL-ENGINE CONVENIENCE, not required for a
#                working stack: an ANONYMOUS GitHub repository toolkit
#                (configuration 9011 of project e2e-deepwiki, no token) beside the seed's
#                9010, whose literal token GitHub refuses with 401 even for a
#                public repository. Run after `seed`.
#                apps/elitea-web/scripts/deepwiki-real-engine.sh calls it.
#   check       verify the gateway mTLS hop, the runtime plane and the chat
#                critical path (delegates the last to chat-smoke.py), plus the
#                embedding path (embedding-path-check.sh). It counts
#                passes, failures AND skips, and a skipped assertion exits
#                non-zero: add --allow-skips to accept an unmeasured
#                precondition on purpose (#429). It also DERIVES how many
#                assertions it is written to make, and a run that reports a
#                different number exits non-zero whatever the flags say
#                (#422, #534)
#   down         tear down (add -v yourself to drop volumes)
#
# ── Operator quick start (no seeders) ───────────────────────────────────────
# Schema bootstrap, the agentstate database, the artifact bucket, RBAC
# roles, a per-user PAT and a personal project are all automatic — the `db-init`, `elitea-migrate`, `elitea-agentstate-migrate`,
# `rustfs-bucket-init` and `runtime-session-init` compose services, plus
# first-login provisioning in cmd/elitea-main, do them. None of the seed*
# subcommands above are required to reach a working, logged-in stack:
#
#   deploy/scripts/standalone-stack.sh certs
#   deploy/scripts/standalone-stack.sh build
#   deploy/scripts/standalone-stack.sh up
#   # log in through the browser at http://${STANDALONE_HOST:-localhost}:${STANDALONE_PORT:-8084}/app/
#   #   (a second concurrent stack needs its own STANDALONE_HOST=<name>.localhost)
#   #   (oidc-mock accepts any username; ELITEA_INITIAL_GLOBAL_ADMINS on the
#   #   elitea-main service, or E2E_ADMIN_EMAIL-shaped identities via `seed`,
#   #   decides who becomes a global administrator on first login)
#   # configure an LLM provider from the admin UI (Configurations), which
#   #   sets GATEWAY_EGRESS_ALLOWLIST as the bootstrap floor for reaching a
#   #   private model host — see deploy/README.md's compose section
#
# The seed* subcommands below remain useful for local development and CI: a
# scripted admin account and RBAC fixture set (`seed`), a credential typed
# from the shell instead of the UI (`seed-llm`), an indexable toolkit
# (`seed-index`), and a manual fallback for the workload-session row
# (`seed-runtime`).
#
# Typical E2E/dev run (all seeders, none required for the operator path above):
#   deploy/scripts/standalone-stack.sh certs
#   deploy/scripts/standalone-stack.sh up
#   deploy/scripts/standalone-stack.sh seed
#   deploy/scripts/standalone-stack.sh seed-runtime
#   deploy/scripts/standalone-stack.sh seed-llm            # offline mock
#   OPENAI_API_KEY=sk-... deploy/scripts/standalone-stack.sh seed-llm   # real provider
#   LLM_PROVIDER=vllm LLM_API_BASE=http://192.168.1.10:8000 LLM_MODEL=Qwen/Qwen3-8B \
#     deploy/scripts/standalone-stack.sh seed-llm                       # self-hosted
#   deploy/scripts/standalone-stack.sh seed-index          # index plane (#93)
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
# Overridable so a second, disposable stack can be brought up for verification
# without touching a running one. The oidc-mock port cannot be REMAPPED (the
# issuer is derived from the Host header, so published and container port must
# match) but it can be MOVED: `E2E_OIDC_PORT` sets both at once, and it is the
# same variable the E2E stack, its seeder and `e2e/auth.setup.ts` already read.
# Unset it is 9400 and nothing changes. A second stack also needs its own
# browser host, STANDALONE_HOST=<name>.localhost (see HOST below), or the two
# stacks sign each other's browser out.
PROJECT="${STANDALONE_PROJECT:-elitea-standalone}"
# Exported, not merely read: compose interpolates it out of the ENVIRONMENT,
# and the seed step below hands it to apps/elitea-web/scripts/e2e-stack.sh,
# which reads the very same name.
export E2E_OIDC_PORT="${E2E_OIDC_PORT:-9400}"
OIDC_PORT="${E2E_OIDC_PORT}"
COMPOSE_F="-p ${PROJECT} -f ${REPO_ROOT}/deploy/docker-compose.standalone-full.yml"

# The stack's signing secrets and vault master key (#2958). The compose file
# and the native table carry no literal value; every verb below sees the same
# generated set, kept in deploy/.stack-secrets/<project>.env, and a value
# already in the environment wins.
# shellcheck source=lib/stack-secrets.sh
. "${REPO_ROOT}/deploy/scripts/lib/stack-secrets.sh"
stack_secrets_load "$PROJECT"

# Overlay files, applied after the base in the order given. Every subcommand
# has to see the same set: an overlay that replaces a service's image (the Rust
# agent runtime does exactly that) would otherwise be present for `up` and
# absent for `build`, so `build` would rebuild the service the overlay replaced
# and `up` would run whatever stale tag the overlay names.
#
#   deploy/scripts/standalone-stack.sh build
#
# The worker is the native Rust worker (the Python worker was removed);
# STANDALONE_OVERLAY takes an explicit space-separated list of paths for
# anything else.
OVERLAY="${STANDALONE_OVERLAY:-}"

# Shared with apps/elitea-web/scripts/e2e-stack.sh: CI has the docker compose
# v2 plugin, this machine has podman.
# shellcheck source=../../apps/elitea-web/scripts/lib/compose-detect.sh
. "${REPO_ROOT}/apps/elitea-web/scripts/lib/compose-detect.sh"
# shellcheck source=lib/seeded-driver.sh
. "${REPO_ROOT}/deploy/scripts/lib/seeded-driver.sh"
# shellcheck source=lib/test-guids.sh
. "${REPO_ROOT}/deploy/scripts/lib/test-guids.sh"
# shellcheck source=lib/seed-pat.sh
. "${REPO_ROOT}/deploy/scripts/lib/seed-pat.sh"
# shellcheck source=../../scripts/lib/assertion-floor.sh
. "${REPO_ROOT}/scripts/lib/assertion-floor.sh"
# E2E_STACK=compose (default) or native (the self-hosted pool, no container
# runtime): apps/elitea-web/scripts/lib/stack-backend.sh, the backend
# e2e-stack.sh uses. Natively scripts/e2e/native-stack.mjs runs
# deploy/native/standalone-full.mjs (this compose file plus the Rust agent
# overlay, and the overlays it knows) and every call below on a container
# becomes a host call: psql to `postgres`, the probes on the host with the
# certificate directories spelled out, the build directory's binaries.
# shellcheck source=../../apps/elitea-web/scripts/lib/stack-backend.sh
. "${REPO_ROOT}/apps/elitea-web/scripts/lib/stack-backend.sh"
# shellcheck disable=SC2034 # read by lib/stack-backend.sh
E2E_PROJECT="$PROJECT"
export E2E_NATIVE_TABLE="${E2E_NATIVE_TABLE:-${REPO_ROOT}/deploy/native/standalone-full.mjs}"
stack_init

# The stack runs the native Rust worker; the Python worker was removed. A
# leftover STANDALONE_WORKER=python is refused rather than ignored, so a script
# that still asks for the old worker fails loudly instead of testing Rust while
# believing it tested Python. A stack created under the Python worker needs
# `down -v` first: its indexes are not migrated.
case "${STANDALONE_WORKER:-rust}" in
  rust) OVERLAY="${REPO_ROOT}/deploy/docker-compose.standalone-rust-agent.yml ${OVERLAY}" ;;
  *) echo "ERROR: STANDALONE_WORKER must be rust (got '${STANDALONE_WORKER}'); the Python worker was removed." >&2; exit 1 ;;
esac
for overlay_file in $OVERLAY; do
  if [ ! -f "$overlay_file" ]; then
    echo "ERROR: overlay '$overlay_file' does not exist." >&2
    exit 1
  fi
  COMPOSE_F="${COMPOSE_F} -f ${overlay_file}"
done

# The one-SQL-string reader `resolve_seeded_driver` calls, in the same shape
# embedding-path-check.sh already defines for
# themselves. `|| true` keeps a failing read from aborting the caller under
# `set -e`: an empty answer is a state those checks report on, not a crash.
standalone_psql_read() {
  stack_service_psql \
    -U elitea -d elitea -tAc "$1" 2>/dev/null | tr -d '\r' || true
}

PORT="${STANDALONE_PORT:-8084}"
if [ "$E2E_STACK" = native ]; then
  # Internal callers name elitea-main:8080, which compose serves inside its
  # network whatever it publishes; natively that is the one port.
  PORT="${STANDALONE_PORT:-8080}"
  export STANDALONE_PORT="$PORT"
fi
# STANDALONE_HOST: the host the BROWSER uses for this stack. Browsers scope
# cookies by host and ignore the port, so a second stack browsed on
# `localhost:<other port>` overwrites this stack's `elitea_session` on every
# sign-in, and this Main then refuses the browser with `session_unknown`.
# Give each concurrent stack its own `<name>.localhost` (browsers resolve every
# *.localhost name to loopback). Only the browser path uses it: compose puts
# it into OIDC_REDIRECT_URI; the scripted checks below keep calling localhost.
# Anything other than `localhost` or `<label>.localhost` is refused, so the
# callback can never name a host off this machine.
HOST="${STANDALONE_HOST:-localhost}"
# [[ =~ ]] and not grep: grep matches line by line, so a value with an embedded
# newline would pass on its first line.
if ! [[ "$HOST" =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)?localhost$ ]]; then
  echo "ERROR: STANDALONE_HOST must be localhost or <label>.localhost (got '${HOST}')." >&2
  exit 1
fi
export STANDALONE_HOST="$HOST"
# SEED_EXTRA_PROJECTS: comma-separated project ids that `seed-llm` and
# `seed-index` write model rows into IN ADDITION to project 1 and every
# personal project. The gateway resolves a model per project (a row in
# p_<id>.configuration, or a shared row in the public project), so a journey
# that runs a model call under some OTHER seeded project — the DeepWiki
# real-engine run bills project 90200, the E2E seed's — gets nothing but
# `model is not configured for this project` without its own rows.
SEED_EXTRA_PROJECTS="${SEED_EXTRA_PROJECTS:-}"

# How long `check` waits for the agent worker to connect to the command bus.
# The worker has no healthcheck, so `compose up -d --wait` returns before it has
# finished starting; see the wait in the "agent worker" assertion.
WORKER_JOIN_TIMEOUT="${STANDALONE_WORKER_JOIN_TIMEOUT:-90}"

# ─── The embedding model name: one variable, one resolver, one writer (#468) ──
#
# `seed-llm` and `seed-index` both need this name. Both touch ONE row:
# p_<id>.configuration with elitea_title = 'standalone-embedding'.
#
# Until #468 the two steps read two variables — LLM_EMBEDDING_MODEL and
# INDEX_EMBEDDING_MODEL — and both wrote `data`. The step that ran last
# overwrote the other step's name. The two defaults agree only for the `mock`
# provider, so the defect stayed invisible on every default run and on every
# continuous-integration job.
#
# The rule now:
#
#   1. LLM_EMBEDDING_MODEL is the ONLY variable that names the model.
#   2. `seed-llm` OWNS the name. It seeds the credential, so it is the only
#      step that knows which provider must serve the model.
#   3. `seed-index` never overwrites the name. Its conflict action leaves
#      `data` alone. It writes a name only when the row does not exist yet, so
#      it still provisions a complete index plane on its own.
#   4. The toolkit's copy of the name is READ OUT of that row, in SQL. No step
#      copies a shell variable into it, so the two cannot drift apart.
#
# Rules 3 and 4 are what make the order harmless. Do not add a second writer of
# `data` for this row: two writers put the outcome back in the hands of the
# order, and an index run then starts, becomes durable, and dies in the worker
# with a 404.

# stack_is_settled reports whether every container of this project is in its
# final good state: each long-running service running (and healthy where it has
# a healthcheck), each one-shot job exited 0.
#
# It exists because `compose up -d --wait` returns 1 on a stack that is
# COMPLETELY healthy. `--wait` waits for every container to become healthy OR to
# exit, and it counts an exit — any exit, including 0 — as a failure. This stack
# has NINE one-shot jobs (db-init, elitea-migrate, elitea-agentstate-migrate,
# rustfs-bucket-init, runtime-material, nats-bootstrap, runtime-session-init,
# worker-spool-init, mcp-mock-trust), so a perfect `up` ends with:
#
#   Container elitea-standalone-elitea-agentstate-migrate-1  Healthy
#   container elitea-standalone-elitea-agentstate-migrate-1 exited (0)
#   Error: ... exit status 1
#
# Reproduced on Docker Compose v2.40.1 with a two-service project — one long
# runner with a healthcheck, one `echo done` — which is the whole shape.
#
# The post-check reads `compose ps --all --format json`. Measured output on that
# version is ONE JSON OBJECT PER LINE, not an array:
#
#   {"Name":"psprobe-longrunner-1","Service":"longrunner","State":"running",
#    "Health":"healthy","ExitCode":0,"Status":"Up 8 seconds"}
#   {"Name":"psprobe-oneshot-1","Service":"oneshot","State":"exited",
#    "Health":"","ExitCode":0,"Status":"Exited (0) 8 seconds ago"}
#
# Other builds emit a JSON array, so the reader accepts both. `--all` is
# required: without it `ps` hides every exited container, and a one-shot that
# failed would then be INVISIBLE — the check would pass by finding nothing,
# which is the failure mode it exists to prevent.
#
# ExitCode is 0 on a running container too, so it is read only in the exited
# branch. A container whose health is `starting` or `unhealthy` is NOT settled:
# this must never turn a real failure green.
# ── Collation version repair ────────────────────────────────────────────────
#
# PostgreSQL records the C library's collation version per database. When the
# image's glibc changes (the stack's PostgreSQL image, then
# pgvector/pgvector:*-pg18, moved from Debian 12 to `-trixie`, glibc 2.36 to
# 2.41), text indexes built under the old rules can
# be out of order, and the server logs "database ... has a collation version
# mismatch". The repair is REINDEX DATABASE, then ALTER DATABASE ... REFRESH
# COLLATION VERSION, for each database that reports a mismatch.
#
# Idempotent: after the refresh the versions match and the query returns
# nothing. A fresh volume records the current version at initdb, so it is a
# no-op there too. template0 accepts no connections and is skipped; nothing
# builds indexes in it. REINDEX DATABASE reindexes only the database it is
# connected to, so each one is run from inside its own database.
pg_collation_repair() {
  local dbs db
  dbs="$(stack_service_psql \
           -U elitea -d postgres -v ON_ERROR_STOP=1 -tAc \
           "SELECT datname FROM pg_database
             WHERE datallowconn
               AND datcollversion IS DISTINCT FROM pg_database_collation_actual_version(oid)")" || {
    echo "ERROR: could not read collation versions from the postgres service." >&2
    return 1
  }
  if [ -z "$dbs" ]; then
    echo "→ PostgreSQL collation versions match; nothing to reindex."
    return 0
  fi
  while IFS= read -r db; do
    [ -n "$db" ] || continue
    echo "→ Collation version changed for database ${db}: REINDEX, then REFRESH COLLATION VERSION…"
    # psql interpolates :"db" (a quoted identifier) only in input it reads,
    # not in -c, so the statements go in on stdin.
    printf 'REINDEX DATABASE :"db";\n' |
      stack_service_psql \
        -U elitea -d "$db" -v ON_ERROR_STOP=1 -v db="$db" -q || return 1
    printf 'ALTER DATABASE :"db" REFRESH COLLATION VERSION;\n' |
      stack_service_psql \
        -U elitea -d postgres -v ON_ERROR_STOP=1 -v db="$db" -q || return 1
  done <<< "$dbs"
}

stack_is_settled() {
  if [ "$E2E_STACK" = native ]; then
    stack_settled
    return
  fi
  $COMPOSE_BIN $COMPOSE_F ps --all --format json 2>/dev/null | python3 -c '
import json, re, sys

raw = sys.stdin.read().strip()
if not raw:
    print("compose ps returned no containers", file=sys.stderr)
    raise SystemExit(1)

try:
    parsed = json.loads(raw)
    containers = parsed if isinstance(parsed, list) else [parsed]
except json.JSONDecodeError:
    containers = [json.loads(line) for line in raw.splitlines() if line.strip()]

exited = re.compile(r"Exited \((\d+)\)")
unsettled = []
for container in containers:
    name = container.get("Name") or container.get("Service") or "?"
    state = (container.get("State") or "").lower()
    health = (container.get("Health") or "").lower()
    status = container.get("Status") or ""
    if state == "running":
        if health in ("", "healthy"):
            continue
        unsettled.append("%s: running but %s" % (name, health or "health unknown"))
        continue
    if state == "exited":
        code = container.get("ExitCode")
        if code is None:
            match = exited.search(status)
            code = int(match.group(1)) if match else None
        if code == 0:
            continue
        unsettled.append("%s: exited (%s)" % (name, code if code is not None else status))
        continue
    unsettled.append("%s: %s" % (name, state or status or "unknown state"))

for line in unsettled:
    print(line, file=sys.stderr)
raise SystemExit(1 if unsettled else 0)
'
}

# service_is_healthy reports whether ONE service of this project is running and
# healthy. It is narrower than stack_is_settled on purpose: a caller that waits
# on one restarted service must not fail because an unrelated optional service
# of this large compose file is absent or still starting.
service_is_healthy() {
  if [ "$E2E_STACK" = native ]; then
    stack_service_healthy "$1"
    return
  fi
  $COMPOSE_BIN $COMPOSE_F ps --all --format json "$1" 2>/dev/null | python3 -c '
import json, sys

raw = sys.stdin.read().strip()
if not raw:
    raise SystemExit(1)
try:
    parsed = json.loads(raw)
    containers = parsed if isinstance(parsed, list) else [parsed]
except json.JSONDecodeError:
    containers = [json.loads(line) for line in raw.splitlines() if line.strip()]

for container in containers:
    if (container.get("State") or "").lower() != "running":
        continue
    if (container.get("Health") or "").lower() in ("", "healthy"):
        raise SystemExit(0)
raise SystemExit(1)
'
}

# reject_retired_embedding_var stops a run that still sets the retired variable.
# A silent no-op would hide the reason the value stopped taking effect.
# grpc_answer <grpcurl -v output> <trailer name> prints "<trailer|notrailer>+<code>"
# for a call grpcurl reported. grpcurl writes the trailers on stdout and the
# status on stderr, and a container engine relays the two streams separately,
# so the captured text has no fixed order between them; this reads each one
# on its own.
grpc_answer() {
  local seen=notrailer code
  case "$1" in *"$2"*) seen=trailer ;; esac
  code="$(printf '%s\n' "$1" | sed -n 's/^[[:space:]]*Code: //p' | head -n 1)"
  printf '%s+%s' "$seen" "${code:-none}"
}

reject_retired_embedding_var() {
  if [ -n "${INDEX_EMBEDDING_MODEL:-}" ]; then
    echo "ERROR: INDEX_EMBEDDING_MODEL is retired (#468)." >&2
    echo "       Set LLM_EMBEDDING_MODEL instead. One variable names the" >&2
    echo "       embedding model for seed-llm and for seed-index." >&2
    exit 1
  fi
}

# resolve_llm_provider prints the provider this stack seeds a credential for.
# `seed-index` calls it too, so both steps compute ONE default.
resolve_llm_provider() {
  local provider="${LLM_PROVIDER:-}"
  if [ -z "$provider" ] && [ -z "${OPENAI_API_KEY:-}" ] && [ -z "${ANTHROPIC_API_KEY:-}" ]; then
    provider="mock"
  fi
  printf '%s' "${provider:-open_ai}"
}

# resolve_embedding_model prints the embedding model name for one provider.
# An empty result means the provider serves no embeddings API.
resolve_embedding_model() {
  local provider="$1" name
  case "$provider" in
    mock)    name="${LLM_EMBEDDING_MODEL:-vllm/E2E-MOCK-EMBEDDING}" ;;
    # A self-hosted chat server usually serves no embeddings model, and naming
    # one that does not exist is worse than naming none: `seed-index` would
    # write a row the gateway cannot resolve. Opt in with LLM_EMBEDDING_MODEL.
    vllm)    name="${LLM_EMBEDDING_MODEL:-}" ;;
    open_ai) name="${LLM_EMBEDDING_MODEL:-text-embedding-3-small}" ;;
    # Anthropic serves no embeddings API, so there is no default to seed. Set
    # LLM_EMBEDDING_MODEL to name a model some other provider serves.
    anthropic) name="${LLM_EMBEDDING_MODEL:-}" ;;
    # `seed-llm` rejects an unknown provider before it calls this function.
    # `seed-index` calls this function first, so the same refusal must live
    # here too. Without it a typed LLM_PROVIDER makes `seed-index` seed no
    # name at all, and the operator sees only a missing row.
    *) echo "ERROR: LLM_PROVIDER must be mock, vllm, open_ai or anthropic (got '$provider')." >&2
       exit 1 ;;
  esac
  # The mock wire name must carry the provider prefix, for the same reason as
  # the chat model below: bifrost reads the provider from the model string
  # alone (ParseModelString), and its default is EMPTY.
  if [ "$provider" = "mock" ] && [ -n "$name" ]; then
    name="vllm/${name#vllm/}"
  fi
  printf '%s' "$name"
}

# ─── The SQL exception allowlist, and the assertion that enforces it ─────────
#
# `seed-llm` used to be six INSERTs into `p_<id>.configuration`. It is now a
# sequence of calls to the platform's own configuration write route
# (deploy/scripts/seed-llm-api.py). Two database reads/writes survive, and both
# are named here.
#
# A script that quietly keeps one psql call while calling itself API-driven is
# exactly the failure this change exists to remove, so the claim is CHECKED
# rather than stated: the whole subcommand runs under `set -x`, and
# `assert_seed_llm_sql_exceptions` reads that command trace back and refuses any
# line that reached psql without naming an exception on this list.
#
# The two exceptions, and what blocks each of them:
#
#   seed_llm_writer_identities
#       Which projects to seed, and WHOSE credential writes into each one.
#       Blocked on two things at once. (a) The gateway resolves a provider
#       credential from the CALLER's own personal project (#290), so a project
#       per user has to be seeded, and only the database knows which users have
#       one. (b) Writing into user X's personal project needs a token that
#       BELONGS to user X — a project role, not a global admin — and a PAT is
#       stored as an opaque uuid that only its owner ever saw. There is no API
#       that hands an operator another user's token, and there should not be.
#       Set STANDALONE_API_TOKEN to a real operator token to skip the minting
#       half of this; the project list still comes from here.
#
#   seed_llm_toolkit_embedding_repair
#       Bringing `p_<id>.elitea_tools.settings->>'embedding_model'` back into
#       step with the embedding row this step just wrote (#468). Blocked
#       because the toolkit row is not a configuration: no route in
#       internal/api/v2 writes elitea_tools.settings, and the index resolver
#       matches a run on the two names being equal. It runs only where
#       `seed-index` already created the toolkit.
#
# Adding a name here is a deliberate act. Read the two entries above and write
# down what blocks the new one before you add a third.
SEED_LLM_SQL_EXCEPTIONS="seed_llm_writer_identities seed_llm_toolkit_embedding_repair"

# db_exception runs ONE allowlisted database call.
#
# It is the only place `seed-llm` may reach psql. The `-v elitea_sql_exception`
# variable is what makes the call attributable in the command trace — psql
# ignores an unreferenced variable, and the assertion below reads it.
db_exception() {
  local exception_name="$1"
  shift
  # One traced line per invocation, and exactly one. The DEBUG trap records a
  # function CALL twice — once as the command, once on entering the function —
  # so counting the call site would double every call. This no-op is in the
  # body, so it fires once, and assert_seed_llm_sql_exceptions counts it
  # against the psql commands that must follow.
  : db_exception_invocation
  case " ${SEED_LLM_SQL_EXCEPTIONS} " in
    *" ${exception_name} "*) ;;
    *)
      echo "ERROR: '${exception_name}' is not a named SQL exception." >&2
      echo "       Named exceptions: ${SEED_LLM_SQL_EXCEPTIONS}" >&2
      echo "       Write the row through the product API, or add the name to" >&2
      echo "       SEED_LLM_SQL_EXCEPTIONS with the reason that blocks it." >&2
      exit 1
      ;;
  esac
  # The psql command itself, inline per backend, NOT through stack_service_psql:
  # a function call is traced twice and its body's psql line carries no
  # elitea_sql_exception=, so the assertion below would count a surplus and
  # read the shim's line as an offender. Each branch is one traced command
  # holding both psql and the marker, as the assertion expects.
  if [ "$E2E_STACK" = native ]; then
    PGPASSWORD="${E2E_NATIVE_PGPASSWORD:-elitea}" psql -h postgres -p 5432 \
      -v elitea_sql_exception="${exception_name}" -U elitea -d elitea "$@"
  else
    $COMPOSE_BIN $COMPOSE_F exec -T postgres psql \
      -v elitea_sql_exception="${exception_name}" -U elitea -d elitea "$@"
  fi
}

# assert_seed_llm_sql_exceptions reads a command trace and refuses any database
# call that is not one of the named exceptions above.
#
# THIS ASSERTION IS THE DELIVERABLE, not the green line it prints.
#
# HOW THE TRACE IS TAKEN, and why not `set -x`
# A DEBUG trap with `set -T` (functrace), writing $BASH_COMMAND to a file. Three
# reasons that beat the obvious `set -x` into a redirected stderr:
#
#   1. It cannot be suppressed by a redirection. MEASURED on bash 3.2: bash
#      prints an xtrace line for a command BEFORE applying its redirections, so
#      `db_exception … 2>/dev/null` traces the CALL and silently suppresses the
#      trace of everything inside it — including the psql line this assertion
#      exists to read. "No offending line" would then read as a pass. A DEBUG
#      trap fires whatever the command's redirections are.
#   2. It leaves the operator's stderr alone, so a failing seed still prints its
#      own error where the operator is looking.
#   3. $BASH_COMMAND is the command BEFORE expansion, so the trace holds
#      `--api-key "$TARGET_API_KEY"` and never the key itself.
#
# WHAT IT REFUSES
#   * A trace with no line at all. "No psql found" would be a true statement
#     about an empty file — the "absence reads as correctness" shape this
#     repository keeps rediscovering. An empty trace fails.
#   * Any traced command holding `psql` that does not go through db_exception,
#     which is the only place the literal `elitea_sql_exception=` appears.
#   * A `db_exception` call naming something outside the allowlist. db_exception
#     refuses it at runtime too; this is the second lock, on the trace.
#   * A mismatch between the number of db_exception calls and the number of psql
#     commands they produced — one is missing, or one arrived from elsewhere.
assert_seed_llm_sql_exceptions() {
  local trace_file="$1" traced_lines offender_count exception_name
  local call_count psql_count
  traced_lines="$(grep -c . "$trace_file" || true)"
  if [ -z "$traced_lines" ] || [ "$traced_lines" -eq 0 ]; then
    echo "ERROR: the command trace holds no traced command, so this assertion" >&2
    echo "       measured nothing. Tracing did not start." >&2
    exit 1
  fi
  offender_count=0
  while IFS= read -r traced; do
    [ -n "$traced" ] || continue
    case "$traced" in
      *elitea_sql_exception=*) continue ;;
    esac
    echo "ERROR: seed-llm reached psql outside the named exceptions:" >&2
    echo "         ${traced}" >&2
    offender_count=$((offender_count + 1))
  done <<EOF
$(grep -F 'psql' "$trace_file" || true)
EOF
  while IFS= read -r traced; do
    [ -n "$traced" ] || continue
    exception_name="$(printf '%s' "$traced" | awk '{print $2}')"
    case " ${SEED_LLM_SQL_EXCEPTIONS} " in
      *" ${exception_name} "*) ;;
      *)
        echo "ERROR: seed-llm made a database call under the unlisted name" >&2
        echo "       '${exception_name}': ${traced}" >&2
        offender_count=$((offender_count + 1))
        ;;
    esac
  done <<EOF
$(grep -E '^[[:space:]]*db_exception[[:space:]]' "$trace_file" || true)
EOF
  # One db_exception call produces exactly one psql command. The DEBUG trap
  # records both, so the two counts must agree: a shortfall means a call
  # reached the database without being recorded, and a surplus means a psql
  # command arrived from somewhere that is not db_exception.
  call_count="$(grep -cF ': db_exception_invocation' "$trace_file" || true)"
  psql_count="$(grep -cF 'elitea_sql_exception=' "$trace_file" || true)"
  if [ "${call_count:-0}" -ne "${psql_count:-0}" ]; then
    echo "ERROR: ${call_count} allowlisted database call(s) were traced, and" >&2
    echo "       ${psql_count} psql command(s) were. The two must agree." >&2
    offender_count=$((offender_count + 1))
  fi
  if [ "$offender_count" -ne 0 ]; then
    echo "ERROR: ${offender_count} database call(s) bypassed the product API." >&2
    echo "       seed-llm writes configuration rows through" >&2
    echo "       deploy/scripts/seed-llm-api.py. Only these names may reach the" >&2
    echo "       database directly: ${SEED_LLM_SQL_EXCEPTIONS}" >&2
    exit 1
  fi
  echo "→ SQL exception check: ${traced_lines} traced command(s), ${call_count} database"
  echo "  call(s), every one of them named: ${SEED_LLM_SQL_EXCEPTIONS}"
}

# seed_llm_main is the body of `seed-llm`. It is a function, and not the case
# arm itself, because the arm runs it inside a traced subshell so that
# assert_seed_llm_sql_exceptions can read back what it actually ran.
seed_llm_main() {
  reject_retired_embedding_var
  PROVIDER="$(resolve_llm_provider)"
  case "$PROVIDER" in
    mock)
      # `vllm`, not `open_ai`, and that is load-bearing rather than a label:
      # bifrost only lifts its SSRF guard for the self-hosted classes
      # (internal/account/account.go:235 — schemas.VLLM and schemas.Ollama),
      # so a private compose address must be one of them. api_base carries no
      # /v1: bifrost appends /v1/chat/completions itself. A distinct host also
      # keeps it clear of the self-referential-origin guard on the platform's
      # own /llm origin.
      API_KEY="mock-key-not-used"; MODEL="${LLM_MODEL:-E2E-MOCK-MODEL}"
      API_BASE="http://llm-mock:8090"; CRED_TYPE="vllm"
      ;;
    vllm)
      # A REAL self-hosted OpenAI-compatible server (vLLM, Ollama, LM Studio,
      # TGI…) at an address on the operator's own network. Same credential
      # class as `mock` and for the same load-bearing reason — bifrost lifts
      # its SSRF guard only for the self-hosted classes (account.go:235), so a
      # private address MUST be seeded as `vllm`; an `open_ai` credential
      # pointing at 192.168.x.x is refused by the dialer whatever the
      # allowlist says.
      #
      # LLM_API_BASE carries NO /v1 — bifrost appends /v1/chat/completions
      # itself. Passing the /v1 the server's own docs show produces
      # /v1/v1/chat/completions and a 404 that looks like a routing bug.
      #
      # LLM_API_KEY is optional because most self-hosted servers ignore it,
      # but it cannot be EMPTY: the guard below treats an empty key as
      # "operator forgot to pass one" and refuses.
      API_KEY="${LLM_API_KEY:-not-used-by-self-hosted}"; KEY_VAR="LLM_API_KEY"
      MODEL="${LLM_MODEL:-}"; API_BASE="${LLM_API_BASE:-}"; CRED_TYPE="vllm"
      if [ -z "$API_BASE" ] || [ -z "$MODEL" ]; then
        echo "ERROR: LLM_PROVIDER=vllm needs LLM_API_BASE and LLM_MODEL." >&2
        echo "       e.g. LLM_PROVIDER=vllm LLM_API_BASE=http://192.168.1.10:8000 \\" >&2
        echo "            LLM_MODEL=Qwen/Qwen3-8B $0 seed-llm" >&2
        echo "       LLM_API_BASE must NOT end in /v1 — bifrost appends it." >&2
        exit 1
      fi
      case "$API_BASE" in
        */v1|*/v1/) echo "ERROR: strip the trailing /v1 from LLM_API_BASE ('$API_BASE')." >&2; exit 1 ;;
      esac
      ;;
    open_ai)   API_KEY="${OPENAI_API_KEY:-}";    KEY_VAR="OPENAI_API_KEY";    MODEL="${LLM_MODEL:-gpt-4o-mini}"; API_BASE=""; CRED_TYPE="open_ai" ;;
    anthropic) API_KEY="${ANTHROPIC_API_KEY:-}"; KEY_VAR="ANTHROPIC_API_KEY"; MODEL="${LLM_MODEL:-claude-sonnet-4-5}"; API_BASE=""; CRED_TYPE="anthropic" ;;
    *) echo "ERROR: LLM_PROVIDER must be mock, vllm, open_ai or anthropic (got '$PROVIDER')." >&2; exit 1 ;;
  esac
  # One resolver, shared with `seed-index`. Read the block above resolve_llm_provider.
  EMBEDDING_MODEL="$(resolve_embedding_model "$PROVIDER")"
  if [ -z "$API_KEY" ]; then
    echo "ERROR: \$$KEY_VAR is empty. Usage: $KEY_VAR=... $0 seed-llm" >&2
    exit 1
  fi
  if [ "$PROVIDER" = "mock" ] || [ "$PROVIDER" = "vllm" ]; then
    # The wire name must carry the provider prefix. bifrost resolves the
    # provider from the model string alone (ParseModelString) with an EMPTY
    # default, so a bare `E2E-MOCK-MODEL` reaches core with no provider and
    # never gets as far as the credential. The chat model row below is
    # therefore titled `vllm/E2E-MOCK-MODEL`, which is what the model picker
    # hands to the SDK and what the SDK puts on the wire.
    #
    # resolve_embedding_model applies the same prefix to the embedding name.
    MODEL="vllm/${MODEL#vllm/}"
  fi

  # ── How this step talks to the platform ───────────────────────────────────
  #
  # Through the published edge, exactly as any API client would. The write
  # route is mounted only when ELITEA_CONFIGURATIONS_ENABLED is true, which
  # deploy/docker-compose.standalone-full.yml sets; on a Kubernetes install use
  # deploy/helm/elitea/values-auth-minimal.yaml (or values-standalone.yaml),
  # which turn on the same flag and the production authentication it requires.
  API_BASE_URL="${STANDALONE_API_BASE_URL:-http://localhost:${PORT}}"
  # The deployment's PAT signing key. `certs` writes it here; override it when
  # the material lives elsewhere (a Kubernetes Secret, another checkout).
  # Ignored entirely when STANDALONE_API_TOKEN is set.
  PAT_SIGNING_KEY="${STANDALONE_PAT_SIGNING_KEY:-${REPO_ROOT}/deploy/certs/runtime/auth-pat-signing-key}"

  # ── Exception 1 of 2: whose credential writes into which project ──────────
  #
  # Read the SEED_LLM_SQL_EXCEPTIONS block for what blocks this. In short: the
  # gateway resolves a credential from the CALLER's own personal project
  # (#290), so every personal project needs its own rows, and writing into
  # user X's project needs a token that belongs to user X.
  #
  # The row is selected on the PERMISSION the write route gates on, not on a
  # role name: `configurations.configuration.create` resolved in DEFAULT mode
  # is exactly what middleware.RequireResolvedPermissions asks for. A role
  # rename cannot silently empty this list.
  #
  # Restricted to schemas that actually exist, for the same reason as before: a
  # project row whose tenant migrations have not run yet would fail rather than
  # be skipped.
  SEED_WRITERS="$(db_exception seed_llm_writer_identities -tAc \
      "SELECT DISTINCT ON (p.id) p.id || ' ' || t.uuid || ' ' || t.lookup_no || ' ' || (p.id = ($TEST_DEFAULT_PROJECT_ID_SQL))::text
         FROM centry.project p
         JOIN public.auth_core__project_user_role pur ON pur.project_id = p.id
         JOIN public.auth_core__project_role pr
           ON pr.id = pur.role_id AND pr.project_id = p.id
         JOIN public.auth_core__project_role_permission prp
           ON prp.role_id = pr.id AND prp.project_id = p.id
          AND prp.permission = 'configurations.configuration.create'
         JOIN public.auth_core__token t
           ON t.user_id = pur.user_id AND t.uuid IS NOT NULL
          AND t.secret_hash IS NOT NULL
          AND (t.expires IS NULL OR t.expires > (clock_timestamp() AT TIME ZONE 'UTC'))
        WHERE (p.id = ($TEST_DEFAULT_PROJECT_ID_SQL) OR p.name LIKE 'project\_user\_%'
               OR p.id = ANY(string_to_array(NULLIF('${SEED_EXTRA_PROJECTS:-}', ''), ',')::uuid[]))
          AND EXISTS (SELECT 1 FROM pg_catalog.pg_namespace
                       WHERE nspname = 'p_' || replace(p.id::text, '-', ''))
        ORDER BY p.id, pur.user_id, t.lookup_no" | tr -d '\r')"
  if [ -z "$SEED_WRITERS" ]; then
    echo "ERROR: no project has both a tenant schema and a token that may write" >&2
    echo "       configurations into it. Run:  $0 seed" >&2
    echo "       (that step provisions the schemas, the roles and the PATs)" >&2
    exit 1
  fi
  if [ ! -r "$PAT_SIGNING_KEY" ] && [ -z "${STANDALONE_API_TOKEN:-}" ]; then
    echo "ERROR: no PAT signing key at '${PAT_SIGNING_KEY}'." >&2
    echo "       Run '$0 certs', point STANDALONE_PAT_SIGNING_KEY at the file," >&2
    echo "       or set STANDALONE_API_TOKEN to a token you minted in the UI." >&2
    exit 1
  fi

  TARGET_PROJECTS=""
  while IFS= read -r writer_row; do
    [ -n "$writer_row" ] || continue
    TARGET="$(printf '%s' "$writer_row" | awk '{print $1}')"
    WRITER_PAT="$(printf '%s' "$writer_row" | awk '{print $2}')"
    WRITER_PAT_ID="$(printf '%s' "$writer_row" | awk '{print $3}')"
    TARGET_IS_DEFAULT="$(printf '%s' "$writer_row" | awk '{print $4}')"
    [ -n "$TARGET" ] && [ -n "$WRITER_PAT" ] && [ -n "$WRITER_PAT_ID" ] || continue
    TARGET_PROJECTS="${TARGET_PROJECTS} ${TARGET}"

    # The mock's key NAMES THE PROJECT (#470).
    #
    # The gateway resolves the credential from one project's own rows, and the
    # key it then sends upstream is the only part of that decision the upstream
    # can see. The mock records it in its request journal, so a test can assert
    # WHICH PROJECT the gateway resolved, not merely that a vector came back.
    # One shared key for every project would make that unknowable.
    #
    # The value is not a secret, and the mock ignores it for authentication.
    # A real provider keeps one key for all projects: the key belongs to the
    # operator, and this stack gives no project a key of its own.
    TARGET_API_KEY="$API_KEY"
    if [ "$PROVIDER" = "mock" ]; then
      TARGET_API_KEY="mock-key-project-${TARGET}"
    fi

    # The public-project pair (#458, asserted by #470). TWO extra embedding
    # rows, in project 1 only, under titles no other project holds — so a
    # caller in another project can reach them only through the
    # platform-shared scope. They are a matched pair and the pair is the
    # point: `standalone-shared-embedding` (shared) must dispatch for any
    # caller, `standalone-private-embedding` must be invisible to every other
    # project. One row alone would prove only half, and a gateway that read the
    # public project with no `shared` predicate would pass the first assertion
    # and fail the second — a tenant-isolation fault, not a routing one.
    # deploy/scripts/embedding-path-check.sh asserts both directions.
    PUBLIC_PAIR=""
    # The public project of this stack is the default project of the install.
    # The writer query says which row that is: seed-llm makes no other call to
    # the database.
    if [ "$TARGET_IS_DEFAULT" = true ]; then
      PUBLIC_PAIR="--public-embedding-pair"
    fi

    # A token the operator minted in the product wins over re-signing this
    # deployment's own PAT row. It is only useful where ONE identity holds
    # `configurations.configuration.create` in every target project, which a
    # per-user personal project by definition does not — so the minted form
    # stays the default.
    # The seeded row is a v2 token (issue 3523): its bearer is rebuilt from the
    # row id and the secret `seed-runtime` derived from the signing key and the
    # row's uuid (lib/seed-pat.sh).
    if [ -n "${STANDALONE_API_TOKEN:-}" ]; then
      SEED_AUTH_ARGS=(--token "$STANDALONE_API_TOKEN")
    else
      SEED_AUTH_ARGS=(--token "$(seed_pat_bearer_for "$WRITER_PAT_ID" "$PAT_SIGNING_KEY" "$WRITER_PAT")")
    fi

    echo "→ Seeding a $PROVIDER credential (type=$CRED_TYPE) + model rows into project ${TARGET} through the API…"
    python3 "${REPO_ROOT}/deploy/scripts/seed-llm-api.py" \
      --base-url "$API_BASE_URL" \
      --project "$TARGET" \
      "${SEED_AUTH_ARGS[@]}" \
      --credential-title "standalone-${CRED_TYPE}" \
      --credential-type "$CRED_TYPE" \
      --api-key "$TARGET_API_KEY" \
      --api-base "$API_BASE" \
      --model "$MODEL" \
      --embedding-model "$EMBEDDING_MODEL" \
      $PUBLIC_PAIR

    # ── Exception 2 of 2: the toolkit's copy of the embedding model name ────
    #
    # The index plane keeps a SECOND copy of the name, in the toolkit's
    # settings, and `seed-llm` OWNS the name (#468). The resolver matches an
    # index run on configuration.data->>'name'
    # (db/queries/configurations.sql, FindCurrentEmbeddingConfigurations), so a
    # stale toolkit copy admits the run, makes it durable, and then kills it in
    # the worker with a 404.
    #
    # It is SQL because elitea_tools is not a configuration: no route in
    # internal/api/v2 writes elitea_tools.settings. The new value is READ OUT
    # of the row the API just wrote rather than copied from a shell variable,
    # so the two names cannot disagree — `seed-index` builds the same setting
    # the same way.
    if [ -n "$EMBEDDING_MODEL" ]; then
      db_exception seed_llm_toolkit_embedding_repair -v ON_ERROR_STOP=1 \
        -v schema="$(test_schema "${TARGET}")" <<'SQL'
UPDATE :"schema".elitea_tools AS t
   SET settings = jsonb_set(t.settings, '{embedding_model}', to_jsonb(c.data->>'name'))
  FROM :"schema".configuration AS c
 WHERE c.elitea_title = 'standalone-embedding'
   AND t.name = 'standalone-artifact-index'
   AND t.settings ? 'embedding_model'
   AND t.settings->>'embedding_model' IS DISTINCT FROM c.data->>'name';
SQL
    fi
  done <<EOF
$SEED_WRITERS
EOF

  echo "→ Seeded projects:${TARGET_PROJECTS}. Model alias: $MODEL"

  # Name BOTH names (#380). A caller sends the catalogue name; the gateway
  # maps it onto the provider's own name before it dispatches. When the two
  # disagree the failure is a bare 404 that names only one of them.
  if [ -n "$EMBEDDING_MODEL" ]; then
    echo "→ Embedding model: $EMBEDDING_MODEL"
    echo "   The catalogue stores it as elitea_title 'standalone-embedding'"
    echo "   with data.name '${EMBEDDING_MODEL}'. A caller may send either name."
    echo "   The gateway reports the name AFTER it splits the provider prefix,"
    echo "   so a 404 for '${EMBEDDING_MODEL#*/}' names this same row."
  else
    # A self-hosted provider points the credential at a PRIVATE host, and the
    # gateway refuses private egress unless that exact host:port is on its
    # allowlist (SSRF guard). Nothing downstream says so: the turn runs, the
    # agent starts, the model call comes back a bare
    # `500 … EGRESS_HOST_NOT_ALLOWED`, and the UI shows an empty answer. The
    # allowlist lives on the GATEWAY's environment, so seeding cannot set it —
    # but it can say which value is now required, and whether it is missing.
    if [ "$PROVIDER" = "vllm" ] || [ "$PROVIDER" = "ollama" ]; then
      EGRESS_NEEDED="$(printf '%s' "$LLM_API_BASE" | sed -E 's#^https?://##; s#/.*$##')"
      # `ENGINE` is only set inside `check`; derive it the same way here
      # (the container engine is the first word of the compose command).
      EGRESS_HAVE="$(stack_service_env elitea-llm-gateway GATEWAY_EGRESS_ALLOWLIST)"
      case ",${EGRESS_HAVE}," in
        *",${EGRESS_NEEDED},"*)
          echo "→ gateway egress already allows '${EGRESS_NEEDED}'." ;;
        *)
          echo "   ! the gateway does NOT allow egress to '${EGRESS_NEEDED}' (allowlist: '${EGRESS_HAVE:-<unset>}')."
          echo "     Every turn will reach the model and come back 500 EGRESS_HOST_NOT_ALLOWED."
          echo "     Restart the gateway with it allowed:"
          echo "       GATEWAY_EGRESS_ALLOWLIST=\"${EGRESS_HAVE:-llm-mock:8090},${EGRESS_NEEDED},10.0.0.0/8,172.16.0.0/12,192.168.0.0/16\" \\"
          echo "         $0 up          # or: compose up -d --force-recreate elitea-llm-gateway" ;;
      esac
    fi
    echo "→ NO embedding model seeded: provider '$PROVIDER' serves no embeddings API."
    echo "   The embedding hop will answer 404 and '$0 check' will FAIL."
    echo "   Set LLM_EMBEDDING_MODEL to a model some provider serves, then"
    echo "   run '$0 seed-llm' again."
  fi
  if [ "$PROVIDER" = "mock" ]; then
    echo "  (offline mock — no provider key used. Set OPENAI_API_KEY to seed a real one instead.)"
  fi
}

# rewrite_mount <string> <mount, e.g. /m> <host dir>: sets REPLY to <string>
# with every path that STARTS with <mount>/ moved to <host dir>/. A path starts
# at the beginning of the string or after whitespace, a quote, `=` or `(`, so
# a URL or JSON body that merely contains /m/ (/api/v2/m/...) is left alone,
# as compose leaves it. Pure bash: the host dir never passes through sed.
rewrite_mount() {
  local rest="$1" mount="$2/" dir="$3/" out="" pre last
  local boundary='[[:space:]"'"'"'=(]'
  while [[ "$rest" == *"$mount"* ]]; do
    pre="${rest%%"$mount"*}"
    rest="${rest#*"$mount"}"
    last="${pre: -1}"
    if [ -z "$pre" ] || [[ "$last" =~ $boundary ]]; then
      out+="${pre}${dir}"
    else
      out+="${pre}${mount}"
    fi
  done
  REPLY="${out}${rest}"
}
# native_probe <cert dir> <sh script>: the `postgres:18` probe container the
# compose check runs on the stack's network with <cert dir> at /m, as a host
# shell (the pool's openssl; the hostnames resolve through the name map).
native_probe() {
  rewrite_mount "$2" /m "$1"
  sh -c "$REPLY" 2>&1 || true
}
# native_run <cert dir for /m> <cert dir for /c, or -> <cmd> ARGS…: a probe
# image's command run on the host, with the mounts it had spelled out: a path
# under /m/ or /c/ in any argument (rewrite_mount), and an argument that is
# exactly /proto (libs/proto).
native_run() {
  local m="$1" c="$2" a
  shift 2
  local argv=()
  for a in "$@"; do
    rewrite_mount "$a" /m "$m"
    a="$REPLY"
    if [ "$c" != - ]; then
      rewrite_mount "$a" /c "$c"
      a="$REPLY"
    fi
    [ "$a" = /proto ] && a="${REPO_ROOT}/libs/proto"
    argv+=("$a")
  done
  "${argv[@]}" 2>&1 || true
}

case "${1:-}" in
  certs)
    # Two independent trust roots, minted by two scripts: the gateway CA for the
    # elitea-main → Bifrost egress hop, and the runtime CA that signs workload
    # identities authorized to call into elitea-main. Merging them would let an
    # egress client cert authenticate as a workload.
    "${REPO_ROOT}/deploy/scripts/gen-gateway-certs.sh"
    # After the gateway's: the DeepWiki script REUSES a fresh deploy/certs CA
    # and client certificate, and only issues the provider's server cert —
    # one trust root for both mTLS hops out of elitea-main.
    DEEPWIKI_CERT_SANS="DNS:elitea-deepwiki,DNS:localhost,IP:127.0.0.1" \
      "${REPO_ROOT}/deploy/scripts/gen-deepwiki-certs.sh"
    # The second provider's server cert, off the same CA and beside the same
    # client cert. Its own script, because a deployment may run one provider
    # and not the other.
    INVENTORY_CERT_SANS="DNS:elitea-inventory,DNS:localhost,IP:127.0.0.1" \
      "${REPO_ROOT}/deploy/scripts/gen-inventory-certs.sh"
    "${REPO_ROOT}/deploy/scripts/gen-runtime-certs.sh"
    # After the runtime's: elitea-vector's certificate is signed by the
    # runtime CA (elitea-main's control listener trusts only that root for
    # token introspection), and is re-issued when that CA rotates.
    "${REPO_ROOT}/deploy/scripts/gen-vector-certs.sh"
    # Also off the runtime CA: the egress proxy's client certificate for
    # elitea-main's EgressAuditService (docker-compose.egress-proxy.yml).
    exec "${REPO_ROOT}/deploy/scripts/gen-egress-proxy-certs.sh"
    ;;

  up)
    # Fail early with an actionable message rather than letting elitea-main die
    # in a restart loop on a missing client cert.
    if [ ! -f "${REPO_ROOT}/deploy/certs/client.crt" ]; then
      echo "ERROR: mTLS material missing. Run: $0 certs" >&2
      exit 1
    fi
    # Same, for the runtime plane. Without it runtime-material aborts and every
    # dependent service is stuck in `created` with no obvious cause.
    if [ ! -f "${REPO_ROOT}/deploy/certs/runtime/runtime-ca.crt" ]; then
      echo "ERROR: runtime-plane material missing. Run: $0 certs" >&2
      exit 1
    fi
    if [ ! -f "${REPO_ROOT}/deploy/certs/deepwiki-server.crt" ]; then
      echo "ERROR: DeepWiki provider material missing. Run: $0 certs" >&2
      exit 1
    fi
    if [ ! -f "${REPO_ROOT}/deploy/certs/inventory-server.crt" ]; then
      echo "ERROR: Inventory provider material missing. Run: $0 certs" >&2
      exit 1
    fi
    if [ ! -f "${REPO_ROOT}/deploy/certs/vector/vector.crt" ] || [ ! -f "${REPO_ROOT}/deploy/certs/vector/main-client.crt" ]; then
      echo "ERROR: elitea-vector material missing (vector.crt and elitea-main's main-client.crt). Run: $0 certs" >&2
      exit 1
    fi
    # oidc-mock's published port must equal its container port (the issuer is
    # derived from the Host header), so the port cannot be REMAPPED — but it
    # can be MOVED, on both sides at once, and `E2E_OIDC_PORT` does exactly
    # that (see the oidc-mock service in the compose file). Unset, it is 9400
    # and this stack cannot be up at the same time as the E2E stack; set to a
    # free port, the two coexist. Detect the collision here either way: the raw
    # failure is an opaque "proxy already running" from the podman machine.
    #
    # Only a conflict if the listener is NOT this project's own oidc-mock:
    # `compose up -d --wait` is meant to be safely re-runnable, and without
    # this exemption a second `up` against an already-healthy standalone stack
    # would find its own container on the port and misreport it as the E2E
    # stack.
    if [ "$E2E_STACK" = native ]; then
      # A fresh cluster this pod initdb'd: no collation to repair, and the
      # supervisor waits for every health check and one-shot itself.
      echo "→ Bringing up the full standalone stack (native, ${E2E_NATIVE_TABLE#"${REPO_ROOT}/"})…"
      native_stack up --wait
      echo "→ Stack ready on http://${HOST}:${PORT}/app/ (gateway health: http://elitea-llm-gateway:8083/healthz)."
      echo "   Next: $0 seed && $0 seed-runtime && $0 seed-llm && $0 check"
      exit 0
    fi
    if ! $COMPOSE_BIN $COMPOSE_F ps --format '{{.Names}}' 2>/dev/null | grep -q 'oidc-mock' \
       && command -v lsof &>/dev/null && lsof -nP -iTCP:"${OIDC_PORT}" -sTCP:LISTEN &>/dev/null; then
      echo "ERROR: port ${OIDC_PORT} (oidc-mock) is already in use." >&2
      echo "       Another stack holds it. Stop that one, or bring this stack up" >&2
      echo "       on a free port with E2E_OIDC_PORT=<port> (both stacks read the" >&2
      echo "       same variable). The E2E stack stops with:" >&2
      echo "         apps/elitea-web/scripts/e2e-stack.sh down" >&2
      exit 1
    fi
    # PostgreSQL first, alone, so a volume created by an older image gets its
    # collation repair before any service builds on its indexes. A fresh
    # volume makes this a no-op.
    echo "→ Starting PostgreSQL for the collation version check…"
    $COMPOSE_BIN $COMPOSE_F up -d --wait postgres
    pg_collation_repair
    echo "→ Bringing up the full standalone stack (${COMPOSE_BIN})…"
    # `--wait` returns 1 on a stack that is COMPLETELY healthy, because it reads
    # a one-shot job's exit as a failure even when the code is 0. This stack has
    # nine of them, so `up` reported failure on every good run and every caller
    # — an operator, a CI step, a `&&` chain — read a working stack as broken.
    # See stack_is_settled for the measured behaviour and the ps output shape.
    #
    # The exit status is not simply discarded. It is re-derived from the
    # container states, so a REAL failure — a service stuck `starting`, an
    # unhealthy container, a migration that exited non-zero — still exits 1.
    up_status=0
    # --remove-orphans: a stack brought up before #1359 P2 still runs its
    # `traefik` container, which holds STANDALONE_PORT and would refuse
    # elitea-main the browser port it now publishes.
    $COMPOSE_BIN $COMPOSE_F up -d --wait --remove-orphans || up_status=$?
    if [ "$up_status" -ne 0 ]; then
      if stack_is_settled; then
        echo "→ compose --wait exited ${up_status} because a one-shot job finished;"
        echo "   every service is healthy and every job exited 0."
      else
        echo "ERROR: the stack did not come up. The containers above are not settled." >&2
        $COMPOSE_BIN $COMPOSE_F ps --all >&2 || true
        # A one-shot job that failed is named above but its reason is only in
        # its own log, which no caller's log dump includes.
        for failed in $($COMPOSE_BIN $COMPOSE_F ps --all --format '{{.Service}} {{.State}} {{.ExitCode}}' 2>/dev/null \
            | awk '$2 == "exited" && $3 != "0" {print $1}'); do
          echo "→ Log of ${failed}, which exited non-zero:" >&2
          $COMPOSE_BIN $COMPOSE_F logs --no-color --tail 100 "$failed" >&2 || true
        done
        exit "$up_status"
      fi
    fi
    echo "→ Stack ready."
    echo "     web app       http://${HOST}:${PORT}/app/"
    echo "     docs          http://${HOST}:${PORT}/docs/"
    echo "     admin console http://${HOST}:${PORT}/admin/app/"
    echo "     API           http://${HOST}:${PORT}/api/v2"
    echo "     OIDC provider http://localhost:${OIDC_PORT}"
    echo "     gateway       http://localhost:${STANDALONE_GATEWAY_PORT:-8085}/healthz (health and metrics; /llm is internal gRPC)"
    echo "   Next: $0 seed && $0 seed-runtime && $0 seed-llm && $0 check"
    ;;

  pg-collation-repair)
    pg_collation_repair
    ;;

  build)
    # `up` reuses whatever image already carries the tag, so a source change
    # reaches a running stack only when the build is asked for explicitly.
    # Verifying a code change against this stack without it silently tests the
    # PREVIOUS build — which has cost this effort several confusing runs.
    if [ "$E2E_STACK" = native ]; then
      echo "→ Nothing to build natively: the binaries are in E2E_NATIVE_BIN (${E2E_NATIVE_BIN}), built by ci-web-e2e-native.yml's build jobs."
      exit 0
    fi
    $COMPOSE_BIN $COMPOSE_F build "${@:2}"
    ;;

  logs)
    # The stack's own account of a failed run, and the ONLY one for the
    # services no browser artefact can see: what the agent worker did with a
    # turn, what the mock model was asked for, what elitea-main refused.
    #
    # Bounded per service, because a failed chat journey leaves tens of
    # megabytes of streaming frames behind and an unbounded dump buries the
    # twenty lines that name the cause.
    stack_service_logs "${STANDALONE_LOG_TAIL:-400}" "${@:2}"
    ;;

  down)
    if [ "$E2E_STACK" = native ]; then
      native_stack down "${@:2}"
      exit
    fi
    $COMPOSE_BIN $COMPOSE_F down --remove-orphans "${@:2}"
    ;;

  psql)
    stack_service_psql "${@:2}"
    ;;

  restart)
    [ -n "${2:-}" ] || { echo "usage: $0 restart <service>" >&2; exit 1; }
    stack_restart "$2"
    restart_deadline=$(( $(date +%s) + 120 ))
    until service_is_healthy "$2"; do
      if [ "$(date +%s)" -ge "$restart_deadline" ]; then
        echo "ERROR: $2 did not become healthy after the restart." >&2
        exit 1
      fi
      sleep 2
    done
    ;;

  compose)
    if [ "$E2E_STACK" = native ]; then
      echo "ERROR: '$0 compose' has no native counterpart; use $0 psql|restart|logs, or scripts/e2e/native-stack.mjs exec <service> -- <cmd>." >&2
      exit 1
    fi
    # Any other compose verb (exec, restart, ps, ...) against the stack's own
    # project and its one overlay list, so a caller never rebuilds -p/-f.
    $COMPOSE_BIN $COMPOSE_F "${@:2}"
    ;;

  seed)
    # Reuse the E2E seeder verbatim — schema bootstrap, oidc-mock users, RBAC
    # grants and the Fernet vault blobs are identical between the two stacks.
    #
    # It targets a compose project via E2E_PROJECT (#228/#236 renamed this from
    # STACK_PROJECT and dropped STACK_COMPOSE_FILE entirely — the seeder's
    # container lookups run `podman ps` / `docker ps` unscoped and filter by
    # project-name PREFIX via scripts/lib/container-lookup.sh, so which compose
    # file produced the containers never mattered; only the project name does).
    # Passing the old STACK_PROJECT var here would silently no-op: the seeder
    # would fall back to its own E2E_PROJECT default (`elitea-e2e`) and, if an
    # E2E stack happened to be up at the same time, seed ITS database instead of
    # this one's — exactly the hazard this reconciliation exists to close.
    echo "→ Seeding base data via the E2E seeder…"
    E2E_PROJECT="$PROJECT" \
    COMPOSE_BIN="$COMPOSE_BIN" \
      "${REPO_ROOT}/apps/elitea-web/scripts/e2e-stack.sh" seed
    # The seeder inserts projects (the chat personas' personal projects, #290,
    # and the admin fixtures), and a project without its `p_<id>` schema is
    # worse than absent: the resolver hands it out and the very next query
    # fails on a missing relation. elitea-migrate enumerates centry.project, so
    # re-running it here creates exactly the schemas the seed just added —
    # otherwise they appear only after the NEXT `up`, which is what the migrate
    # service's own comment already anticipates.
    echo "→ Applying tenant migrations for newly seeded projects…"
    stack_run_once elitea-migrate -all-tenants
    # The seeded projects also need the X-SECRET value every project gets from
    # projectprovisioning, and the seeder cannot write one: the value is sealed
    # with the project's Fernet key, so only elitea-main can mint it
    # (internal/api/v2/secrets, the one-minter rule). elitea-main runs
    # `BackfillProjectSecretsHeaderValues` before its listeners bind — but it
    # bound BEFORE this seed step ran, so the pass it already did saw none of
    # these projects. Restarting it runs the pass again over the rows the seed
    # just wrote.
    #
    # WITHOUT THIS the projects are complete in every way a journey can see and
    # broken in one it cannot: `PATCH /elitea_core/version/prompt_lib/...` — the
    # call the SDK worker materializes a NESTED AGENT with — refuses every
    # caller in a project that has no value, so an agent attached to another
    # agent, or standing in a conversation as a participant, contributes no
    # callable tool and the turn answers as though it were alone.
    echo "→ Restarting elitea-main so the X-SECRET backfill reaches the seeded projects…"
    stack_restart elitea-main
    restart_deadline=$(( $(date +%s) + 120 ))
    until service_is_healthy elitea-main; do
      if [ "$(date +%s)" -ge "$restart_deadline" ]; then
        echo "ERROR: elitea-main did not become healthy after the seed restart." >&2
        stack_ps --all >&2 || true
        exit 1
      fi
      sleep 2
    done
    ;;

  seed-runtime)
    # Authorize the agent worker's certificate identity.
    #
    # NORMALLY UNNECESSARY: `up` already runs this same authorization through
    # the `runtime-session-init` compose service (deploy/runtime/
    # provision-runtime-session.sh), ordered before the worker starts. This
    # subcommand is a manual fallback for a database restored from a backup
    # that predates that row, or a worker brought up with `--no-deps`, not a
    # required step of a fresh install.
    #
    # Nothing in the repository inserts into elitea_runtime.workload_sessions —
    # by design. WorkloadSessionsRepository "exposes no process-local
    # registration or fallback allowlist"; sessions are provisioned by the
    # deployment control plane before a worker connects, so a worker can never
    # mint its own authority. In this stack the control plane is this command
    # (or, ordinarily, `runtime-session-init`).
    #
    # The tuple must match exactly what workloadauth presents: the identity
    # derived from the client certificate (one SPIFFE URI SAN — see
    # internal/auth/workloadidentity), plus the session and producer ids the
    # worker sends. All three are cross-checked in one query, so a mismatch in
    # any of them is an indistinguishable "unauthorized".
    #
    # Keep these three values in sync with the worker's runtime.json (#282) and
    # with RUNTIME_WORKER_SPIFFE_ID in gen-runtime-certs.sh.
    echo "→ seed-runtime is normally unnecessary: 'up' already authorizes the"
    echo "  worker through the runtime-session-init service. Re-running this"
    echo "  now (harmless — the upsert is idempotent and re-stamps expires_at)…"
    WORKER_IDENTITY="${RUNTIME_WORKER_SPIFFE_ID:-spiffe://elitea.standalone/ns/default/sa/agent-worker}"
    WORKER_SESSION_ID="${RUNTIME_WORKER_SESSION_ID:-standalone-agent-worker-1}"
    WORKER_PRODUCER_ID="${RUNTIME_WORKER_PRODUCER_ID:-standalone-agent-worker-1}"
    echo "→ Authorizing workload identity ${WORKER_IDENTITY}…"
    stack_service_psql \
      -v ON_ERROR_STOP=1 -U elitea -d elitea \
        -v identity="$WORKER_IDENTITY" \
        -v session="$WORKER_SESSION_ID" \
        -v producer="$WORKER_PRODUCER_ID" <<'SQL'
-- issued_at defaults to clock_timestamp(); the verifier requires
-- issued_at <= now() < expires_at AND revoked_at IS NULL.
INSERT INTO elitea_runtime.workload_sessions
    (workload_session_id, workload_identity, producer_id, expires_at)
VALUES
    (:'session', :'identity', :'producer', clock_timestamp() + INTERVAL '365 days')
ON CONFLICT (workload_session_id) DO UPDATE
    SET workload_identity = EXCLUDED.workload_identity,
        producer_id       = EXCLUDED.producer_id,
        expires_at        = EXCLUDED.expires_at,
        revoked_at        = NULL;
SQL
    echo "→ Authorized. session=${WORKER_SESSION_ID} producer=${WORKER_PRODUCER_ID}"

    # Give every seeded user an active PAT.
    #
    # This stack's users do not sign in: the E2E seeder INSERTs them, and
    # `seed-llm` runs before any browser reaches the login page. It reads a PAT
    # per personal-project owner to write that project's credential through the
    # API (see SEED_LLM_SQL_EXCEPTIONS), and the probes of `check` call the API
    # as that owner. Deleting this block makes `seed-llm` fail with "no project
    # has both a tenant schema and a token that may write". A person who SIGNS
    # IN needs nothing from this step: both browser planes issue their own
    # token inside the transaction that provisions the account.
    #
    # THE ROW IS A v2 TOKEN (issue 3523). elitea-main refuses a legacy-format
    # token by default, so each row carries secret_hash and the bearer is
    # `elitea_pat_<id>_<secret>`. The secret is derived from the deployment's
    # PAT signing key and the row's uuid (deploy/scripts/lib/seed-pat.sh), so
    # every script of this stack rebuilds the bearer from the row without
    # keeping a secret of its own. `expires` NULL means no expiry. The name
    # differs from the one a login issues (identityrepo.ActorPATName), which
    # is what tells a seeded key from a signed-in one on /settings/tokens.
    echo "→ Issuing PATs for users without one…"
    SEED_PAT_KEY="${STANDALONE_PAT_SIGNING_KEY:-${REPO_ROOT}/deploy/certs/runtime/auth-pat-signing-key}"
    if [ ! -r "$SEED_PAT_KEY" ]; then
      echo "ERROR: no PAT signing key at '${SEED_PAT_KEY}'." >&2
      echo "       Run '$0 certs', or point STANDALONE_PAT_SIGNING_KEY at the file." >&2
      exit 1
    fi
    # A legacy-format 'standalone-runtime' row of an earlier seed has no
    # secret and authenticates nothing under the default; replace it.
    stack_service_psql -v ON_ERROR_STOP=1 -U elitea -d elitea -tAc \
      "DELETE FROM public.auth_core__token
        WHERE name = 'standalone-runtime' AND secret_hash IS NULL AND uuid IS NOT NULL" >/dev/null
    SEED_PAT_USERS="$(stack_service_psql -U elitea -d elitea -tAc \
      "SELECT u.id FROM public.auth_core__user AS u
        WHERE u.suspended = false
          AND NOT EXISTS (
              SELECT 1 FROM public.auth_core__token AS t
              WHERE t.user_id = u.id AND t.uuid IS NOT NULL AND t.secret_hash IS NOT NULL
                AND (t.expires IS NULL OR t.expires > (clock_timestamp() AT TIME ZONE 'UTC')))
        ORDER BY u.id" </dev/null | tr -d '\r')"
    for seed_pat_user in $SEED_PAT_USERS; do
      seed_pat_uuid="$(stack_service_psql -U elitea -d elitea -tAc 'SELECT gen_random_uuid()' </dev/null | tr -d '[:space:]')"
      seed_pat_hash="$(seed_pat_hash_hex "$SEED_PAT_KEY" "$seed_pat_uuid")"
      stack_service_psql -v ON_ERROR_STOP=1 -U elitea -d elitea -tAc \
        "INSERT INTO public.auth_core__token (id, uuid, expires, user_id, name, secret_hash)
         VALUES ('${seed_pat_uuid}', '${seed_pat_uuid}', NULL, '${seed_pat_user}', 'standalone-runtime',
                 decode('${seed_pat_hash}', 'hex'))" </dev/null >/dev/null
    done
    ;;

  seed-llm)
    # The credential the gateway serves completions with, the chat model, the
    # model-picker row and the embedding model — all written THROUGH THE
    # PRODUCT'S OWN API (deploy/scripts/seed-llm-api.py), not with INSERT.
    #
    # WHAT CHANGED, AND WHY IT IS NOT COSMETIC
    # This step used to run six INSERTs into `p_<id>.configuration`, each of
    # them asserting `status_ok = true`. That column is the platform's own
    # answer to "may a runtime use this row?", reached by expanding the row's
    # declared references and redeeming its hidden secrets. Writing it by hand
    # made a fresh install's seed structurally different from a credential a
    # user saves in the product, and stored `api_key` in a column
    # migrations/shared/0072 grants the project VIEWER role to read.
    #
    # The write route decides `status_ok` inline, in the same request, from the
    # same admission decision the configuration lifecycle reaches (#457). That
    # is what ELITEA_CONFIGURATIONS_ENABLED composes — NOT
    # ELITEA_CONFIGURATIONS_MUTATION_ENABLED, which stays off here and in every
    # deployment file: it composes a second write route that wins the path from
    # this one, takes a different request shape, and makes `status_ok`
    # asynchronous.
    #
    # THE ONE BEHAVIOURAL DIFFERENCE, and it is a required one: every model row
    # now carries a `data.ai_credentials` link to the credential written beside
    # it. A model row that names no credential is unmanaged — admission declines
    # to decide, the row is stored with `status_ok = false`, and every reader
    # ignores it. Measured on a running stack: the same POST with the link
    # answers `"status_ok":true`, without it `"status_ok":false`.
    #
    # THE THREE (now four) SECTIONS are unchanged and still easy to confuse:
    # `ai_credentials` (what the gateway's Account reads), `llm`/`llm_model`
    # (the chat catalogue), `models` (what the web model picker reads) and
    # `embedding` (the embedding route). seed-llm writes all four.
    #
    # Mock mode (#283) is still the DEFAULT when no provider key is present, so
    # a fresh stack completes a model turn offline. With OPENAI_API_KEY (or
    # ANTHROPIC_API_KEY, or an explicit LLM_PROVIDER) set, the real credential
    # is seeded and the mock is not, so nothing can quietly answer a request the
    # operator meant to bill to a provider.
    #
    # Read SEED_LLM_SQL_EXCEPTIONS above for the two database calls that
    # survive and what blocks each of them. The command trace of this whole
    # subcommand is checked against that list before it exits.
    SEED_LLM_TRACE="$(mktemp "${TMPDIR:-/tmp}/elitea-seed-llm-trace.XXXXXX")"
    trap 'rm -f "$SEED_LLM_TRACE"' EXIT
    # `set -T` makes the DEBUG trap fire inside functions, which is where every
    # database call lives. $BASH_COMMAND is the command BEFORE expansion, so
    # this file holds no provider key. Read assert_seed_llm_sql_exceptions for
    # why this rather than `set -x`.
    set -T
    trap 'printf "%s\n" "$BASH_COMMAND" >>"$SEED_LLM_TRACE"' DEBUG
    set +e
    seed_llm_main
    seed_llm_status=$?
    set -e
    trap - DEBUG
    set +T
    assert_seed_llm_sql_exceptions "$SEED_LLM_TRACE"
    exit "$seed_llm_status"
    ;;
  seed-index)
    # Provision the INDEX plane's data (#93 Surface A). The transport half is
    # compose + migrations; this is the three rows without which
    # POST /api/v2/elitea_core/test_toolkit_tool/prompt_lib/{projectID}
    # cannot get past resolution.
    #
    # Project 1 AND every personal project, exactly as `seed-llm` above, and
    # for a related reason. `models.applications.tool.patch` — the index-start
    # route's permission — is checked against the project in the URL, while the
    # embedding hop underneath resolves the CALLER's PERSONAL project. So a run
    # can only complete in a project that is BOTH: the E2E seeder now grants
    # the index permissions inside the driver persona's personal project, and
    # this seeds that project's rows. Seeding project 1 alone left the only
    # permitted callers without a personal project and the run died on
    # `project_not_resolved` before the toolkit was ever loaded.
    #
    # Read the KNOWN LIMIT at the end of this block before concluding that a
    # run which indexes nothing means a broken stack.
    reject_retired_embedding_var
    # ADR-0068: the toolkit is a GUID; the seed names it by the test GUID of 9002.
    TOOLKIT_ID="${INDEX_TOOLKIT_ID:-$(test_guid 9002)}"
    # The SAME resolver `seed-llm` uses (#468). This value is a BOOTSTRAP only:
    # the statement below writes it when the row does not exist yet, and leaves
    # an existing name alone.
    EMBEDDING_MODEL="$(resolve_embedding_model "$(resolve_llm_provider)")"
    INDEX_TARGETS="$(stack_service_psql \
        -U elitea -d elitea -tAc \
        "SELECT p.id FROM centry.project p
          WHERE (p.id = ($TEST_DEFAULT_PROJECT_ID_SQL) OR p.name LIKE 'project\_user\_%'
                 OR p.id = ANY(string_to_array(NULLIF('${SEED_EXTRA_PROJECTS:-}', ''), ',')::uuid[]))
            AND EXISTS (SELECT 1 FROM pg_catalog.pg_namespace
                         WHERE nspname = 'p_' || replace(p.id::text, '-', ''))
          ORDER BY p.id" 2>/dev/null | tr -d '\r')"
    if [ -z "$INDEX_TARGETS" ]; then
      echo "ERROR: no tenant schema to seed into. Run: $0 seed" >&2
      exit 1
    fi
    for TARGET in $INDEX_TARGETS; do
    echo "→ Seeding the index plane into project ${TARGET} (toolkit ${TOOLKIT_ID})…"
    stack_service_psql \
      -v ON_ERROR_STOP=1 -U elitea -d elitea \
        -v toolkit="$TOOLKIT_ID" -v embedding="$EMBEDDING_MODEL" \
        -v pid="$TARGET" -v schema="$(test_schema "${TARGET}")" <<'SQL'
-- 1. The embedding model the resolver binds.
--
-- `seed-llm` OWNS the model NAME in this row (#468). This statement is a
-- BOOTSTRAP: it creates the row when no row exists, so `seed-index` still
-- provisions a complete index plane on its own.
--
-- `data` is deliberately ABSENT from the conflict action below. That absence is
-- the whole fix for #468: it makes an existing name survive this step, so the
-- order of the two steps cannot change the outcome. Do not add `data` back.
--
-- section='embedding' + type='embedding_model' is a FOURTH configuration section,
-- distinct from the three `seed-llm` writes. The gateway reads this section
-- through `addressableModelSections` (#398), so the row serves the embedding
-- route AND appears in GET /llm/v1/models. The web model picker reads
-- elitea-main's catalogue and not that route, so the row can never be selected
-- as a chat model. `label` must be non-null for the same
-- reason as the chat model row: repos/models.go REJECTS an unlabelled row
-- with an error rather than skipping it, emptying the whole catalogue.
--
-- The gateway reads THIS section for POST /llm/v1/embeddings — it is one of the
-- pairs in addressableModelSections (internal/llmproxy/models.go). Do not add a
-- duplicate `llm`/`llm_model` row to make the embedding hop dispatch: that
-- section is the chat catalogue the web model picker reads, and the embedding
-- model would become a selectable chat model.
-- `data` may contain ONLY `name` and optionally `ai_credentials` — the decoder
-- uses DisallowUnknownFields, so any extra key is an invalid binding (503).
INSERT INTO :"schema".configuration
    (project_id, elitea_title, label, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
SELECT :'pid'::uuid, 'standalone-embedding', 'standalone-embedding', 'embedding_model', 'embedding',
       jsonb_build_object('name', :'embedding'), '{}'::jsonb, true, true, 'user', NOW(), NOW()
 WHERE :'embedding' <> ''
ON CONFLICT (elitea_title) DO UPDATE
    SET type = EXCLUDED.type, section = EXCLUDED.section,
        label = EXCLUDED.label, shared = true, status_ok = true, updated_at = NOW();

-- 2. An indexable toolkit.
--
-- `artifact` is the one indexable type in the pinned toolkit schema snapshot
-- that needs no third-party credential and no egress — it indexes this stack's
-- own RustFS bucket. (`memory` is lighter still and starts fine, but it is not a
-- BaseIndexerToolkit and has no index_data tool at all, so a run against it
-- always terminates in error.)
--
-- `bucket` is not in the Go schema snapshot — that snapshot only declares
-- configuration-typed properties — but the SDK toolkit raises KeyError without
-- it. Settings are frozen and forwarded verbatim, so it simply has to be here.
--
-- `embedding_model` is READ OUT of the row above, not copied from the shell
-- variable (#468). The resolver matches an index run on
-- configuration.data->>'name', so these two names must be one name. A SELECT
-- from that row makes them one name by construction. A shell variable here
-- makes them agree only by luck.
--
-- The SELECT also gates the whole statement: with no embedding row there is no
-- toolkit either, and the assertion after this block names the missing row.
INSERT INTO :"schema".elitea_tools (id, name, type, description, owner_id, author_id, meta, settings)
SELECT :'toolkit'::uuid, 'standalone-artifact-index', 'artifact', 'index plane (#93)', :'pid'::uuid,
       (SELECT guid FROM elitea_audit.guid_number_map WHERE kind = 'user' AND old_number = 1), '{}'::jsonb,
       jsonb_build_object(
           'bucket', 'elitea-artifacts',
           'embedding_model', c.data->>'name')
  FROM :"schema".configuration AS c
 WHERE c.elitea_title = 'standalone-embedding'
ON CONFLICT (id) DO UPDATE
    SET settings = EXCLUDED.settings, type = EXCLUDED.type, meta = EXCLUDED.meta;
SQL

    # Assert the invariant this step exists to keep (#468). The two names are
    # stored twice, so read both back and compare them. A seed that leaves them
    # different must stop here, not in the worker on the first index run.
    SEEDED_EMBEDDING="$(stack_service_psql \
        -U elitea -d elitea -tAc \
        "SELECT data->>'name' FROM $(test_schema "${TARGET:-}").configuration
          WHERE elitea_title = 'standalone-embedding'" 2>/dev/null | tr -d '[:space:]')"
    TOOLKIT_EMBEDDING="$(stack_service_psql \
        -U elitea -d elitea -tAc \
        "SELECT settings->>'embedding_model' FROM $(test_schema "${TARGET:-}").elitea_tools
          WHERE id = '${TOOLKIT_ID}'" 2>/dev/null | tr -d '[:space:]')"
    if [ -z "$SEEDED_EMBEDDING" ]; then
      echo "ERROR: project ${TARGET} has no embedding model row, and this step" >&2
      echo "       has no name to write. Run:" >&2
      echo "         LLM_EMBEDDING_MODEL=<model> $0 seed-llm" >&2
      exit 1
    fi
    if [ "$TOOLKIT_EMBEDDING" != "$SEEDED_EMBEDDING" ]; then
      echo "ERROR: project ${TARGET} stores two different embedding model names (#468)." >&2
      echo "       configuration.data->>'name'            = ${SEEDED_EMBEDDING}" >&2
      echo "       elitea_tools.settings.embedding_model  = ${TOOLKIT_EMBEDDING:-<none>}" >&2
      exit 1
    fi
    echo "   embedding model ${SEEDED_EMBEDDING}: catalogue row and toolkit setting agree"
    done
    INDEX_DRIVER_PROJECT="$(stack_service_psql \
        -U elitea -d elitea -tAc \
        "SELECT p.id FROM centry.project p
          JOIN public.auth_core__user u ON u.id = p.owner_id
         WHERE p.name = 'project_user_' || u.id::text
           AND u.email = 'e2e-chat@autotest.local'" 2>/dev/null | tr -d '\r')"
    echo "→ Seeded. Start a run as the driver persona (project ${INDEX_DRIVER_PROJECT:-<none>}):"
    echo "     POST /api/v2/elitea_core/test_toolkit_tool/prompt_lib/${INDEX_DRIVER_PROJECT:-<project>}?await_response=false&execution_contract=index.ingest.v1"
    echo "     {\"toolkit_config\":{\"toolkit_id\":\"${TOOLKIT_ID}\"},\"tool_name\":\"index_data\","
    echo "      \"tool_params\":{\"index_name\":\"smoke\"}}"
    echo "   then GET /api/v2/executions/${INDEX_DRIVER_PROJECT:-<project>}/{task_id}/events"
    echo
    echo "   An EMPTY bucket reaches"
    echo "     event: index.ingest.completed"
    echo "     data: {\"status\":\"ok\",\"message\":\"No new documents to index.\"}"
    echo "   which is green but vacuous. Seed an artifact first (below) and the"
    echo "   same run reaches — measured, 2 files in the bucket —"
    echo "     event: index.ingest.completed"
    echo "     data: {\"status\":\"ok\",\"message\":\"Successfully indexed 2 documents (2 chunks).\"}"
    echo "   with indexed:2 / state:completed on the preceding"
    echo "   agent_index_data_status node event, and the chunk text in"
    echo "   {toolkit_id}.langchain_pg_embedding equal to the files' own bytes."
    echo
    echo "   Both S3-shaped calls the toolkit makes are now served by"
    echo "   elitea-main, root-mounted rather than under /api/v2 — that is"
    echo "   where the SDK asks for them:"
    echo "     GET /artifacts/s3/{bucket}?project_id=…&list-type=2   (listing)"
    echo "     GET /artifacts/s3/{bucket}/{key}?project_id=…         (bytes)"
    echo "   The listing alone was not enough: the toolkit lists the bucket and"
    echo "   then downloads every listed key (elitea-sdk runtime/tools/"
    echo "   artifact.py, _base_loader then _extend_data), and a 404 on the"
    echo "   download is logged and swallowed — so the run used to settle"
    echo "   execution.failed, and a partially-working download would index"
    echo "   files with EMPTY content while still reporting success."
    echo
    echo "   PUT, DELETE and HEAD on {bucket}/{key} are served too. Commit"
    echo "   2ef4f462 added the S3 object write verbs. Measured end to end"
    echo "   through the edge: create bucket 200, PUT 200, GET returns the"
    echo "   same bytes, the listing reports the right size, DELETE 204, and"
    echo "   the GET after the delete 404. An index run needs GET alone; the"
    echo "   SDK uses the others for artifact create/delete and existence checks."
    echo
    echo "   To seed an artifact, use the native route:"
    echo "     POST /api/v2/artifacts/buckets/{projectID}  {\"name\":\"elitea-artifacts\"}"
    echo "     POST /api/v2/artifacts/objects/{projectID}/elitea-artifacts?overwrite=true"
    echo "   The multipart filename IS the key, so a filename of docs/sub/f.txt"
    echo "   seeds a nested key (UploadObject parses Content-Disposition"
    echo "   directly rather than through part.FileName, which would truncate)."
    echo "   Measured separately, and working: POST /llm/v1/embeddings answers"
    echo "   200 with a 1536-wide vector from the offline mock, so the embedding"
    echo "   hop itself is NOT the blocker."
    ;;

  seed-native)
    # The chat persona's personal project (named project_user_<its user id> by the E2E seed) carries HAND-LISTED grants, not the central corpus (see the seed's
    # comment on why: shared/0090's backfill skips any pair a project already
    # overrides). The list grants the notification LIST but not the UPDATE a
    # client needs to mark one seen, nor the DELETE the 1.3 notification
    # deletes need, so both grants are added here, beside the list, rather
    # than widening the E2E seed every journey shares.
    #
    # The notification is inserted per run: the suite marks it seen, so a
    # re-run against the same stack needs a fresh unseen row. Fails loudly
    # when the persona or its personal project is missing — a suite that
    # found no row would otherwise report the seed's absence as a product
    # defect (memory absence-reads-as-correctness).
    NATIVE_USER="${NATIVE_CONFORMANCE_USER:-e2e-chat@autotest.local}"
    echo "→ Seeding the native-client conformance fixtures for ${NATIVE_USER}…"
    # The persona travels as a psql variable (:'native_user' quotes it as a
    # literal), never spliced into the SQL text by the shell.
    stack_service_psql \
      -v ON_ERROR_STOP=1 -v native_user="$NATIVE_USER" -U elitea -d elitea <<'SQL'
SELECT set_config('native.user', :'native_user', false);
DO $$
BEGIN
  IF NOT EXISTS (
      SELECT 1 FROM public.auth_core__user u
      JOIN centry.project p ON p.name = 'project_user_' || u.id::text
      JOIN public.auth_core__project_role r ON r.project_id = p.id AND r.name = 'admin'
      WHERE u.email = current_setting('native.user')) THEN
    RAISE EXCEPTION 'seed-native: % has no personal project (project_user_<id>) with an admin role; run seed first',
      current_setting('native.user');
  END IF;
END $$;
-- update: mark one seen (notification_sync); delete: the 1.3 single and
-- bulk notification deletes (contract_1_3), which require their own grant.
INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission)
SELECT r.project_id, r.id, p.permission
FROM public.auth_core__user u
JOIN centry.project pp ON pp.name = 'project_user_' || u.id::text
JOIN public.auth_core__project_role r ON r.project_id = pp.id AND r.name = 'admin'
CROSS JOIN (VALUES
    ('models.notifications.notification.update'),
    ('models.notifications.notification.delete')
) AS p(permission)
WHERE u.email = current_setting('native.user')
ON CONFLICT DO NOTHING;
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type)
SELECT gen_random_uuid(), false, pp.id, u.id,
       jsonb_build_object('source', 'native-conformance', 'seeded_at', now()),
       'native_conformance'
FROM public.auth_core__user u
JOIN centry.project pp ON pp.name = 'project_user_' || u.id::text
WHERE u.email = current_setting('native.user');
SQL
    ;;

  seed-deepwiki-public)
    # The DeepWiki real-engine journey on the NATIVE engine clones a public
    # repository from github.com (the native clone speaks HTTPS only, so the
    # git daemon the legacy run uses cannot serve it). The seed's repository
    # toolkit 9010 carries the literal token `e2e-not-a-real-token`, and the
    # native clone sends it as Basic auth: GitHub answers 401 for a bad
    # credential even on a public repository, so the clone would fail. This
    # row is the same toolkit with no token at all, which the engine clones
    # anonymously. The journey points its wiki toolkit at it through the
    # settings panel (E2E_REAL_ENGINE_CODE_TOOLKIT). Fails loudly when the
    # seed has not run (no tenant schema), rather than leaving the journey
    # to report a missing row as a product defect.
    # The project is the E2E seed's e2e-deepwiki, the test GUID of 90200; the
    # configuration the test GUID of 9011 (ADR-0068).
    DEEPWIKI_PROJECT="$(test_guid 90200)"
    DEEPWIKI_SCHEMA="$(test_schema "$DEEPWIKI_PROJECT")"
    echo "→ Seeding the anonymous GitHub repository toolkit (${DEEPWIKI_SCHEMA}.configuration 9011)…"
    stack_service_psql \
      -v ON_ERROR_STOP=1 -U elitea -d elitea -v schema="$DEEPWIKI_SCHEMA" -v project="$DEEPWIKI_PROJECT" <<'SQL'
SELECT set_config('seed.schema', :'schema', false);
DO $$
BEGIN
  IF to_regclass(current_setting('seed.schema') || '.configuration') IS NULL THEN
    RAISE EXCEPTION 'seed-deepwiki-public: %.configuration does not exist; run seed first', current_setting('seed.schema');
  END IF;
END $$;
INSERT INTO :"schema".configuration
    (id, project_id, elitea_title, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
VALUES
    ('00000000-0000-4000-8000-000000009011', :'project'::uuid, 'e2e-github-public', 'github', 'toolkits',
     '{"base_url":"https://api.github.com"}',
     '{}', false, true, 'user', NOW(), NOW())
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, section = EXCLUDED.section, data = EXCLUDED.data, updated_at = NOW();
SQL
    ;;

  check)
    CERTS="${REPO_ROOT}/deploy/certs"
    GW_PORT="${STANDALONE_GATEWAY_PORT:-8085}"

    # ── Result accounting (issues #429 and #422) ───────────────────────────────────────
    #
    # Three counters, not one. "Nothing failed" and "something was measured" are
    # different statements, and only the second one is a pass.
    #
    # Every skip arm below used to print `~ SKIPPED`, raise nothing and leave
    # the exit status alone. So a stack with no PAT, one user and no index
    # toolkit printed six skips and reported the runtime plane healthy. Each
    # skip names a precondition the operator was told to seed, so an absent one
    # is a failure of this check, not a soft result.
    #
    # `--allow-skips` restores the old soft behaviour for a caller that wants
    # it. The count and the reasons are printed either way.
    #
    # A FOURTH number, and the reason it is here (#422). The three counters
    # above measure the assertions that reached a counter. They cannot see an
    # assertion that reached none: a deleted block, a `case` whose arms all
    # miss, an early exit, or ONE guard that stands in for many assertions and
    # raises a SINGLE skip.
    #
    # That last shape is not hypothetical here. The `if [ -z "$LLM_PROBE" ]`
    # guard below gates ELEVEN assertions and raises one skip, and
    # `apps/elitea-web/scripts/chat-stream-e2e.sh` calls this subcommand with
    # `--allow-skips`. On that path one skip line stands for eleven unmeasured
    # assertions, and the run passes.
    #
    # EXPECTED_ASSERTIONS is a floor: `passes + failures + skips` must equal
    # it. `--allow-skips` does NOT lift this rule, because that flag accepts a
    # NAMED and COUNTED skip, not an assertion that reported nothing.
    #
    # The number is DERIVED from this file, not written down (issue #534). A
    # stated number is true only when the pull request merges. An assertion
    # that a later merge ADDS, with the number left alone, made the floor
    # under-count in silence for ever — which is worse than the skipped
    # assertion the floor exists to catch.
    #
    # Each assertion in this subcommand holds exactly one accepting arm, so the
    # accepting arms are the assertions. One site sits inside a loop and makes
    # one assertion per listener, so the listener list adds its extra rounds.
    # The edge identity probes hold two sites inside a loop over their targets,
    # so that list adds two assertions per extra target. Both lists are
    # declared here, and counted here, so the lists and the floor cannot
    # disagree. Read scripts/lib/assertion-floor.sh.
    RUNTIME_LISTENERS=("control 9443" "output 9444" "content 9445" "platform 9446")
    # The platform listener (:9446) left this list when it became gRPC-only
    # (#1359 D1); the check asserts it serves no HTTP at all instead.
    IDENTITY_PROBE_TARGETS=("http://elitea-main:8080/api/v2/social/author")
    ASSERTION_SITE_PATTERN='(^|[^[:alnum:]_])ok[[:space:]]+"'
    ASSERTION_SITE_RANGE='/^  check)$/,/^    ;;$/'
    ASSERTION_SITES="$(derive_assertion_floor "$0" "$ASSERTION_SITE_PATTERN" "$ASSERTION_SITE_RANGE")"
    # runtime_service_probe (#1359 U5) holds one accepting arm and is called
    # once per platform service probe: each call site past the first is one
    # more assertion.
    RUNTIME_SERVICE_PROBE_SITES="$(derive_assertion_floor "$0" '^[[:space:]]+runtime_service_probe[[:space:]]+[A-Z]' "$ASSERTION_SITE_RANGE")"
    EXPECTED_ASSERTIONS=$(( ASSERTION_SITES + ${#RUNTIME_LISTENERS[@]} - 1 + 2 * (${#IDENTITY_PROBE_TARGETS[@]} - 1) + RUNTIME_SERVICE_PROBE_SITES - 1 ))
    ALLOW_SKIPS=0
    for check_arg in "${@:2}"; do
      case "$check_arg" in
        --allow-skips) ALLOW_SKIPS=1 ;;
        *) echo "ERROR: unknown option for check: ${check_arg} (only --allow-skips)" >&2; exit 1 ;;
      esac
    done

    # ── Runtime plane (issue #281) ───────────────────────────────────────────
    # Each assertion below distinguishes "provisioned" from "process happens to
    # be running". A healthy elitea-main proves nothing on its own: with the
    # runtime flag off it is equally healthy and every route here 404s.
    runtime_failures=0
    runtime_passes=0
    runtime_skips=0
    ok()   { echo "  ✓ $1"; runtime_passes=$((runtime_passes + 1)); }
    fail() { echo "  ✗ $1" >&2; runtime_failures=$((runtime_failures + 1)); }
    skip() { echo "  ~ SKIPPED: $1" >&2; runtime_skips=$((runtime_skips + 1)); }

    # The verdict runs from an EXIT trap, not from a block at the foot of this
    # subcommand (#422). `set -e` can end `check` before that block is reached,
    # and the run that stops early is the run whose count matters most.
    # Measured on this stack with the database stopped: the first psql read
    # ended the subcommand, and the operator saw no count at all.
    report_check_result() {
      check_status=$?
      check_total=$((runtime_passes + runtime_failures + runtime_skips))
      echo "→ runtime plane: ${runtime_passes} assertion(s) passed, ${runtime_failures} failed, ${runtime_skips} skipped; ${check_total} of ${EXPECTED_ASSERTIONS} expected assertions reported a result."
      if [ "$check_status" -ne 0 ]; then
        echo "→ FAILED: the check ended early with status ${check_status}." >&2
        echo "   Every assertion after that point did not run. Read the last" >&2
        echo "   line of output above this one for the command that ended it." >&2
        exit "$check_status"
      fi
      # The floor, and --allow-skips cannot lift it. A shortfall means an
      # assertion reported NOTHING: it was deleted, it became unreachable, or
      # one guard stood in for many and raised a single result.
      if [ "$check_total" -ne "$EXPECTED_ASSERTIONS" ]; then
        echo "→ FAILED: ${check_total} assertion(s) reported a result, and ${EXPECTED_ASSERTIONS} were expected." >&2
        echo "   An assertion that reports nothing is not a passed assertion." >&2
        echo "   Seed the preconditions the SKIPPED lines name. If you added or" >&2
        echo "   removed an assertion, move EXPECTED_ASSERTIONS with it." >&2
        echo "   --allow-skips does not lift this rule." >&2
        exit 1
      fi
      if [ "$runtime_failures" -ne 0 ]; then
        echo "→ ${runtime_failures} runtime-plane check(s) failed." >&2
        exit 1
      fi
      if [ "$runtime_skips" -ne 0 ]; then
        if [ "$ALLOW_SKIPS" -eq 1 ]; then
          echo "→ ${runtime_skips} check(s) did not run. --allow-skips was given, so they do not fail this run." >&2
        else
          echo "→ FAILED: ${runtime_skips} check(s) did not run. A skipped check is not a passed check." >&2
          echo "   Seed the preconditions the SKIPPED lines name, or state the choice:" >&2
          echo "     $0 check --allow-skips" >&2
          exit 1
        fi
      fi
      echo "→ runtime plane OK."
    }
    trap report_check_result EXIT

    # ── The gateway hops (#1359) ─────────────────────────────────────────────
    # The gateway has two listeners. :8083 (published as ${GW_PORT}) is
    # plaintext infra: /healthz, /readyz and /metrics only. :8443 is the
    # GatewayService gRPC listener that carries every /llm call from
    # elitea-main, over mutual TLS. It is not published; it is probed from
    # inside the compose network below.
    GW_HEALTH_URL="http://localhost:${GW_PORT}/healthz"
    # Natively the gateway's infra listener is on its own address, unpublished.
    [ "$E2E_STACK" = native ] && GW_HEALTH_URL="http://elitea-llm-gateway:8083/healthz"
    echo "→ gateway health on ${GW_HEALTH_URL%/healthz}:"
    # The answer is CAPTURED and compared (#422). A probe that ends in `&& echo`
    # is a non-final member of an AND list, so `set -e` does not act on it and
    # it cannot turn `check` red.
    gw_health="$(curl -sS -w '\nHTTP %{http_code}' \
         "${GW_HEALTH_URL}" 2>&1 || true)"
    case "$gw_health" in
      *'"status":"ok"'*'HTTP 200'*)
        ok "the gateway answers /healthz on its infra listener (HTTP 200)" ;;
      *) fail "the gateway did not answer /healthz: $(printf '%s' "$gw_health" | tr '\n' ' ' | cut -c1-200)" ;;
    esac

    # Live is not ready. After a start the gateway asks elitea-main which project
    # is the public one, and it opens the gRPC listener only with the answer. A
    # restart of elitea-main just before this check makes it ask again.
    for _ in $(seq 1 30); do
      case "$(curl -sS "${GW_HEALTH_URL%/healthz}/readyz" 2>&1 || true)" in
        *'waiting for elitea-main to name the public project'*) sleep 1 ;;
        *) break ;;
      esac
    done

    # One-off container on the stack's network with deploy/certs mounted. It
    # needs the openssl CLI, which debian:trixie-slim does not ship.
    gw_probe() {
      if [ "$E2E_STACK" = native ]; then
        native_probe "$CERTS" "$1"
        return
      fi
      ${COMPOSE_BIN%% *} run --rm --network "${PROJECT}_default" -v "${CERTS}:/m:ro" \
        --entrypoint sh docker.io/library/postgres:18 -c "$1" 2>&1 || true
    }
    echo "→ gateway GatewayService gRPC on elitea-llm-gateway:8443 (mTLS, from inside the network):"
    # The positive half: elitea-main's own material completes a TLS 1.3
    # handshake, the server cert verifies for the name in LLM_GATEWAY_URL, and
    # the listener speaks h2. A wrong SAN or a CA mismatch fails the verify.
    gw_grpc="$(gw_probe "openssl s_client -connect elitea-llm-gateway:8443 -servername elitea-llm-gateway -verify_hostname elitea-llm-gateway -CAfile /m/ca.crt -cert /m/client.crt -key /m/client.key -tls1_3 -alpn h2 </dev/null")"
    case "$gw_grpc" in
      *'ALPN protocol: h2'*'Verify return code: 0'*|*'Verify return code: 0'*'ALPN protocol: h2'*)
        ok "the gateway gRPC listener completes mTLS with elitea-main's certificate (TLS 1.3, h2)" ;;
      *) fail "the gateway gRPC listener did not complete mTLS with elitea-main's certificate: $(printf '%s' "$gw_grpc" | grep -E 'error|Verify return|ALPN|errno' | tr '\n' ' ' | cut -c1-200)" ;;
    esac

    # The negative control. A completed handshake does not prove the listener
    # REQUIRED a certificate: one that loses RequireAndVerifyClientCert
    # completes it too. Under TLS 1.3 the refusal arrives AFTER the client's
    # Finished, so stdin stays open for a second and s_client reads the alert.
    # A dead gateway gives "Connection refused", which is not a pass.
    gw_anon="$(gw_probe "(sleep 1) | openssl s_client -connect elitea-llm-gateway:8443 -servername elitea-llm-gateway -CAfile /m/ca.crt -tls1_3 -alpn h2")"
    case "$gw_anon" in
      *'certificate required'*)
        ok "the gateway gRPC listener refuses a caller with no client certificate" ;;
      *) fail "the gateway gRPC listener did not refuse a caller with no client certificate, so the elitea-main → gateway hop is not proven mutually authenticated: $(printf '%s' "$gw_anon" | grep -E 'alert|error|errno|Verify return' | tr '\n' ' ' | cut -c1-200)" ;;
    esac

    echo "→ browser edge on http://localhost:${PORT} (elitea-main, #1359 P2):"
    # elitea-main IS the browser edge: it redirects `/`, relays /app and /docs
    # to elitea-web (internal/api/webedge) and serves everything else itself.
    # The relayed answers carry elitea-web's Permissions-Policy header and
    # elitea-main's do not, which is what tells the two sides apart here.
    # A browser is not a loopback peer of the edge: natively the probes bind
    # the host's non-loopback address (stack_browser_source), as compose's
    # port forward does, so /readyz below is refused for the same reason.
    edge_curl=(curl -sS)
    if edge_source="$(stack_browser_source)"; then
      [ -n "$edge_source" ] && edge_curl+=(--interface "$edge_source")
    else
      fail "no non-loopback source address for the browser-origin probes"
    fi
    # The third field marks an answer from elitea-web. Not `Server`: the edge
    # drops it from every relayed answer and nginx sends no version (#2955).
    # `Permissions-Policy` is set by elitea-web's nginx (security-headers.conf,
    # docs-security-headers.conf) and by nothing in elitea-main.
    edge_probe() { # $1 path → "<code> <location> <permissions-policy>"
      "${edge_curl[@]}" -o /dev/null -w '%{http_code} %{redirect_url} %header{permissions-policy}' \
           "http://localhost:${PORT}$1" 2>/dev/null || echo "000"
    }
    edge_root="$(edge_probe '/?utm_source=check')"
    case "$edge_root" in
      "302 http://localhost:${PORT}/app/?utm_source=check "*)
        ok "/ redirects to /app/ (302, query kept)" ;;
      *) fail "/ did not answer 302 to /app/?utm_source=check: ${edge_root}" ;;
    esac
    # Two sites, not a loop: the assertion floor counts `ok` sites.
    edge_web="$(edge_probe /app/)"
    case "$edge_web" in
      "200 "*interest-cohort*) ok "/app/ is served by elitea-web through elitea-main (${edge_web%% *})" ;;
      *) fail "/app/ did not come from elitea-web: ${edge_web}" ;;
    esac
    edge_web="$(edge_probe /docs/)"
    case "$edge_web" in
      "200 "*interest-cohort*) ok "/docs/ is served by elitea-web through elitea-main (${edge_web%% *})" ;;
      *) fail "/docs/ did not come from elitea-web: ${edge_web}" ;;
    esac
    edge_mcp="$(edge_probe "/app/$(test_guid 1)/mcp")"
    case "$edge_mcp" in
      000*|*interest-cohort*) fail "/app/<project>/mcp did not reach elitea-main (the MCP carve-out): ${edge_mcp}" ;;
      *) ok "/app/<project>/mcp reaches elitea-main, not the SPA (${edge_mcp%% *})" ;;
    esac
    edge_health="$("${edge_curl[@]}" "http://localhost:${PORT}/healthz" 2>/dev/null || true)"
    case "$edge_health" in
      *'"status":"ok"'*) ok "/healthz is public on the browser origin" ;;
      *) fail "/healthz did not answer {\"status\":\"ok\"}: $(printf '%s' "$edge_health" | cut -c1-200)" ;;
    esac
    edge_ready="$(edge_probe '/readyz')"
    case "$edge_ready" in
      "404 "*) ok "/readyz is withheld from the browser origin (404)" ;;
      *) fail "/readyz answered ${edge_ready%% *} on the browser origin; its body names each dependency's state" ;;
    esac

    echo "→ elitea-main /llm reachability:"
    # NOT a mount check, despite appearances. Auth runs before route matching, so
    # every /api/v2 path answers 401 to an unauthenticated caller whether or not
    # it is registered — measured against a stack with the route absent. A
    # non-401 here means elitea-main is not answering at all.
    #
    # The code is CAPTURED and compared (#422). It used to be printed beside a
    # comment that named 401 and 403 as the passing values, with `|| true`
    # discarding the status and nothing reading the code. A dead elitea-main
    # printed `HTTP 000` and the step passed.
    main_code="$(curl -sS -o /dev/null -w '%{http_code}' \
         "http://localhost:${PORT}/api/v2/llm/v1/models" 2>/dev/null || true)"
    case "$main_code" in
      401|403) ok "elitea-main answers /api/v2/llm/v1/models under auth (HTTP ${main_code})" ;;
      *) fail "elitea-main answered HTTP ${main_code:-000} on /api/v2/llm/v1/models. An unauthenticated caller gets 401 or 403 from a live elitea-main, so this one is not answering" ;;
    esac

    # ── Client identity-header strip (#326, #1359) ──────────────────────────
    # elitea-main USED TO accept X-Auth-Type + X-Auth-Id as a finished identity
    # from any source address inside auth.form.yml's trusted_proxy_cidrs, which
    # is the whole compose network, so without the edge's strip-client-identity
    # middleware a caller with no credential at all picked its own user id.
    # Measured on this stack before the fix: `curl -H 'X-Auth-ID: 4'` returned
    # that user's /social/author record with HTTP 200. That reader is gone
    # (#1359) and elitea-main strips the names itself; these probes keep
    # proving that end to end, through the edge.
    #
    # Written to be DISCRIMINATING. A bare "spoof gets 401" would also pass on a
    # stack where the edge is down, the route is unmounted, or nothing is
    # seeded — every one of those answers 401 too. So each spoof is paired with
    # the same request carrying a real PAT, which must return 200 AND must
    # report the PAT's own user. Two things therefore have to hold: the
    # legitimate path still works through the middleware, and the forged header
    # neither authenticates on its own nor overrides a genuine credential.
    echo "→ client identity-header strip (#326, #1359):"
    spoof_uuid="$(stack_service_psql \
        -U elitea -d elitea -tAc \
        "SELECT uuid FROM public.auth_core__token
          WHERE uuid IS NOT NULL AND secret_hash IS NOT NULL ORDER BY user_id LIMIT 1" 2>/dev/null | tr -d '[:space:]')"
    spoof_user="$(stack_service_psql \
        -U elitea -d elitea -tAc \
        "SELECT user_id FROM public.auth_core__token
          WHERE uuid = '${spoof_uuid}'" 2>/dev/null | tr -d '[:space:]')"
    if [ -z "$spoof_uuid" ] || [ -z "$spoof_user" ]; then
      skip "no PAT to contrast the spoof against (run: $0 seed-runtime)"
    else
      # Spelled out rather than $RUNTIME_CERTS: that variable is assigned below
      # this block, and under `set -u` reading it here aborts the whole check.
      spoof_jwt="$(seed_pat_bearer standalone_psql_read "${REPO_ROOT}/deploy/certs/runtime/auth-pat-signing-key" "$spoof_uuid")"
      # /social/author is the probe because it ECHOES the caller: a status code
      # alone cannot tell "authenticated as the right user" from
      # "authenticated as somebody else", which is the entire defect.
      spoof_route="http://localhost:${PORT}/api/v2/social/author"

      code="$(curl -s -o /dev/null -w '%{http_code}' \
                -H 'X-Auth-Type: user' -H "X-Auth-ID: ${spoof_user}" "$spoof_route" || true)"
      case "$code" in
        401|403) ok "forged X-Auth-ID alone is rejected (HTTP ${code})" ;;
        *) fail "forged X-Auth-ID alone got HTTP ${code} — a client identity header authenticated (#326, #1359)" ;;
      esac

      body="$(curl -s -H "Authorization: Bearer ${spoof_jwt}" "$spoof_route" || true)"
      case "$body" in
        *"\"id\":\"${spoof_user}\""*) ok "a real PAT still authenticates through the middleware" ;;
        *) fail "PAT ${spoof_user} did not authenticate through the edge — the strip broke the legitimate path" ;;
      esac

      # The impersonation that is easiest to miss: the header used to WIN over a
      # genuine bearer, so a real low-privilege user could act as anyone.
      #
      # The victim id is queried rather than hardcoded to `1`. `1` is the lowest
      # user_id, which is also what the PAT query above picks — so a hardcoded
      # `1` forges the caller's OWN identity and the assertion passes against a
      # completely unstripped edge. Verified: it did.
      spoof_other="$(stack_service_psql \
          -U elitea -d elitea -tAc \
          "SELECT id FROM public.auth_core__user
            WHERE id <> '${spoof_user}' ORDER BY id LIMIT 1" 2>/dev/null | tr -d '[:space:]')"
      if [ -z "$spoof_other" ]; then
        skip "only one user exists, so there is nobody to impersonate"
      else
        body="$(curl -s -H "Authorization: Bearer ${spoof_jwt}" \
                  -H 'X-Auth-Type: user' -H "X-Auth-ID: ${spoof_other}" "$spoof_route" || true)"
        case "$body" in
          *"\"id\":\"${spoof_user}\""*) ok "a forged X-Auth-ID cannot override a genuine bearer" ;;
          *) fail "PAT ${spoof_user} + forged X-Auth-ID: ${spoof_other} did not resolve to ${spoof_user} — the header still overrides the credential (#326)" ;;
        esac
      fi
    fi

    # One-off container on the stack's network with the host material mounted.
    # `compose run` is not usable for these probes: both candidate services
    # declare an entrypoint script, and `run` appends the command as arguments
    # to it rather than replacing it.
    ENGINE="${COMPOSE_BIN%% *}"
    NETWORK="${PROJECT}_default"
    RUNTIME_CERTS="${REPO_ROOT}/deploy/certs/runtime"
    # elitea-grpc-health: elitea-main's image's, or the build directory's.
    grpc_health() {
      if [ "$E2E_STACK" = native ]; then
        native_run "$RUNTIME_CERTS" - "${E2E_NATIVE_BIN}/elitea-grpc-health" "$@"
        return
      fi
      $ENGINE run --rm --network "$NETWORK" -v "${RUNTIME_CERTS}:/m:ro" --user 0:0 \
        --entrypoint /elitea-grpc-health ghcr.io/elitea-ng/elitea-main:standalone "$@" 2>&1 || true
    }
    probe() {
      if [ "$E2E_STACK" = native ]; then
        native_probe "$RUNTIME_CERTS" "$1"
        return
      fi
      # postgres:18 rather than the slim helper images: this needs the openssl
      # CLI, and debian:trixie-slim does not ship one.
      $ENGINE run --rm --network "$NETWORK" -v "${RUNTIME_CERTS}:/m:ro" \
        --entrypoint sh docker.io/library/postgres:18 -c "$1" 2>&1 || true
    }

    echo "→ runtime listeners (mTLS, from inside the network):"
    # A TLS 1.3 handshake that gets as far as "certificate required" proves the
    # listener is bound AND enforcing RequireAndVerifyClientCert. A bare TCP
    # connect would also succeed against a half-configured listener.
    for entry in "${RUNTIME_LISTENERS[@]}"; do
      set -- $entry
      name="$1"; port="$2"
      out="$(probe "openssl s_client -connect elitea-main:${port} -CAfile /m/runtime-ca.crt -tls1_3 </dev/null")"
      case "$out" in
        *"certificate required"*|*"peer did not return a certificate"*|*"Verify return code: 0"*)
          ok "${name} :${port} — TLS 1.3 listener up, client cert required" ;;
        *) fail "${name} :${port} — no mTLS listener (runtime disabled or PKI wrong)" ;;
      esac
    done

    echo "→ command bus (JetStream):"
    STREAM="ELITEA_RT_V1_AGENT"
    DURABLE="elitea-agent-worker-v1"
    # The server image is scratch (no shell, no wget), so the monitoring port
    # is read from the nats-health sidecar, which has Python on the same
    # network.
    NATS_HEALTH_CONTAINER=""
    [ "$E2E_STACK" = native ] || NATS_HEALTH_CONTAINER="$($ENGINE ps --format '{{.Names}}' | grep -m1 "${PROJECT}.*-nats-health-[0-9]" || true)"
    # python3 where nats-health runs: in its container, or natively on the host.
    nats_python() {
      if [ "$E2E_STACK" = native ]; then
        python3 "$@"
        return
      fi
      $ENGINE exec "$NATS_HEALTH_CONTAINER" python3 "$@"
    }
    # /jsz?consumers=true from the server's own monitoring port: it names the
    # stream AND its durable, so a stream the bootstrap created without the
    # consumer does not pass.
    jsz="$(nats_python -c \
      "import urllib.request; print(urllib.request.urlopen('http://nats:8222/jsz?consumers=true', timeout=10).read().decode())" 2>&1 || true)"
    case "$jsz" in
      *"${STREAM}"*"${DURABLE}"*) ok "${STREAM} has its durable consumer ${DURABLE}" ;;
      *) fail "${STREAM} or its durable ${DURABLE} is missing — nats-bootstrap did not run" ;;
    esac

    echo "→ runtime composition:"
    # Deliberately a log assertion and NOT an HTTP probe.
    #
    # The obvious check — "POST /api/v2/elitea_core/messages/... must not be
    # 404" — does not discriminate, and measuring it proves it: every /api/v2
    # path answers 401 to an unauthenticated caller on BOTH a runtime-enabled
    # and a runtime-disabled stack, because auth runs before route matching.
    # GET/PUT/DELETE and the events path behave identically. So a passing "not
    # 404" assertion would have said the routes were mounted on a stack where
    # they were never registered.
    #
    # Authenticating would not rescue it either: the runtime routes compose
    # PrincipalValidator + ForwardedIdentityVerifier with no session-cookie
    # fallback (internal/api/production_runtime.go:31-37), so a browser session
    # yields 401 whether or not the route exists.
    #
    # The two signals that DO separate the cases are this log line and the mTLS
    # listeners above — with the runtime off, nothing binds 9443/9444/9445 and
    # the probe gets ECONNREFUSED rather than a handshake.
    if [ "$E2E_STACK" = native ]; then
      MAIN_CONTAINER="$(stack_container elitea-main)"
    else
      MAIN_CONTAINER="$($ENGINE ps --format '{{.Names}}' | grep -m1 "${PROJECT}.*elitea-main" || true)"
    fi
    # Captured rather than piped into `grep -q`: this script runs under
    # `set -o pipefail`, and grep -q closes the pipe on its first match, so the
    # producer dies of SIGPIPE and the pipeline reports failure precisely when
    # the assertion SUCCEEDS — an inverted check that reads as a real failure.
    if [ "$E2E_STACK" = native ]; then
      MAIN_LOGS="$([ -z "$MAIN_CONTAINER" ] || native_stack logs elitea-main 2>&1 || true)"
    else
      MAIN_LOGS="$($ENGINE logs "$MAIN_CONTAINER" 2>&1 || true)"
    fi
    case "$MAIN_LOGS" in
      "") fail "elitea-main container not found in project ${PROJECT}" ;;
      *'"runtime_enabled":true'*)
        ok "elitea-main started with runtime_enabled=true" ;;
      *) fail "elitea-main did not log runtime_enabled=true — the flag or its env block is incomplete" ;;
    esac

    echo "→ workload session row:"
    rows="$(stack_service_psql \
              -U elitea -d elitea -tAc \
              "SELECT count(*) FROM elitea_runtime.workload_sessions
                WHERE revoked_at IS NULL AND expires_at > clock_timestamp()" 2>/dev/null || echo 0)"
    if [ "${rows:-0}" -ge 1 ]; then
      ok "${rows} active workload session(s)"
    else
      fail "no active workload session — run: $0 seed-runtime"
    fi

    echo "→ agent worker:"
    # A NATS connection named with the worker's consumer_id is the
    # discriminating signal. "Container is running" is not: the worker restarts
    # on failure, so a crash-looping one still shows as up between attempts.
    # The worker connects only after binding its durable (it refuses to start
    # without it), so a named connection here means the URL, the stream and
    # the durable all worked.
    #
    # WAITED FOR, not sampled once: the worker has no healthcheck, so
    # `compose up -d --wait` does not wait for it, and it connects only after a
    # start-up that imports the whole SDK. The poll runs in the nats-health
    # sidecar; the last reply is printed either way.
    connz="$(nats_python -c '
import sys, time, urllib.request
deadline = time.time() + float(sys.argv[1])
reply = ""
while True:
    try:
        reply = urllib.request.urlopen("http://nats:8222/connz?limit=1024", timeout=10).read().decode()
    except Exception as exc:
        reply = str(exc)
    if "standalone-agent-worker" in reply or time.time() >= deadline:
        break
    time.sleep(2)
sys.stdout.write(reply)
' "${WORKER_JOIN_TIMEOUT}" 2>&1 || true)"
    case "$connz" in
      *standalone-agent-worker*) ok "worker connected to the command bus" ;;
      *)
        fail "no worker connection on NATS after ${WORKER_JOIN_TIMEOUT}s — the worker never reached the command bus"
        if [ "$E2E_STACK" = native ]; then
          echo "    ── last 40 lines of elitea-worker ──" >&2
          stack_service_logs 40 elitea-worker 2>&1 | sed 's/^/    /' >&2 || true
          WORKER_CONTAINER=""
        else
          WORKER_CONTAINER="$($ENGINE ps -a --format '{{.Names}}' | grep -m1 "${PROJECT}.*elitea-worker" || true)"
        fi
        if [ -n "$WORKER_CONTAINER" ]; then
          echo "    ── last 40 lines of ${WORKER_CONTAINER} ──" >&2
          $ENGINE logs --tail 40 "$WORKER_CONTAINER" 2>&1 | sed 's/^/    /' >&2 || true
        fi
        ;;
    esac

    # The worker's platform_origin is elitea-main's platform listener (#1359).
    # The listener loop above proves it refuses a client with no certificate;
    # this proves the worker's own
    # identity is ADMITTED and the chain verifies for elitea-main against the
    # runtime CA alone, which is exactly what the worker's transport checks.
    # The listener is gRPC only (#1359 D1), so the probe is grpc.health.v1
    # through the elitea-grpc-health tool in the elitea-main image.
    platform="$(grpc_health --addr elitea-main:9446 --ca /m/runtime-ca.crt --server-name elitea-main \
      --cert /m/agent-worker-client.crt --key /m/agent-worker-client.key)"
    case "$platform" in
      SERVING) ok "platform listener :9446 serves gRPC health to the worker identity and verifies as elitea-main" ;;
      *) fail "platform listener :9446 refused the worker identity or did not verify as elitea-main: $(printf '%s' "$platform" | tail -1)" ;;
    esac
    # The content listener (:9445) is gRPC too since #1359 U4
    # (elitea.runtime.v1.RuntimeContentService). Its grpc.health.v1 answers
    # any runtime-CA workload identity, exactly as the worker and the sandbox
    # supervisor reach it.
    content="$(grpc_health --addr elitea-main:9445 --ca /m/runtime-ca.crt --server-name elitea-main \
      --cert /m/agent-worker-client.crt --key /m/agent-worker-client.key)"
    case "$content" in
      SERVING) ok "content listener :9445 serves gRPC health to the worker identity and verifies as elitea-main" ;;
      *) fail "content listener :9445 refused the worker identity or did not verify as elitea-main: $(printf '%s' "$content" | tail -1)" ;;
    esac
    # It used to serve the product HTTP API (the forged-identity probes below
    # ran against it). Now even the worker's own certificate gets no HTTP
    # there: an http/1.1 client completes the handshake with no protocol
    # negotiated — positive evidence the listener does not speak HTTP/1.1 —
    # and the gRPC server closes the connection without answering
    # (runtimegrpc/platform_server_test.go holds the same behaviour).
    platform_http="$(probe "printf 'GET /api/v2/social/author HTTP/1.1\\r\\nHost: elitea-main\\r\\nConnection: close\\r\\n\\r\\n' | openssl s_client -connect elitea-main:9446 -CAfile /m/runtime-ca.crt -servername elitea-main -cert /m/agent-worker-client.crt -key /m/agent-worker-client.key -alpn http/1.1")"
    case "$platform_http" in
      *"HTTP/1."*) fail "platform listener :9446 answered HTTP/1.1: $(printf '%s' "$platform_http" | grep -m1 'HTTP/1.')" ;;
      *"No ALPN negotiated"*) ok "platform listener :9446 serves no HTTP (http/1.1 not negotiated, connection closed)" ;;
      *) fail "platform listener :9446 did not complete a handshake for the http/1.1 probe: $(printf '%s' "$platform_http" | tail -1)" ;;
    esac

    # elitea.llm.v1.ModelService (#1359 U2): the worker's and the engines'
    # model calls. grpcurl reads the service from the repository's own proto
    # (the listener serves no reflection) and calls Embeddings as the engines
    # do: the sub-application callback certificate, a bearer in metadata. The
    # bearer is deliberately invalid, so no model runs and nothing is billed.
    # Admitted, the call reaches the /llm pipeline, whose 401 comes back as
    # Unauthenticated WITH the elitea-model-refusal-bin trailer: proof the
    # service is mounted, the callback identity is in
    # ELITEA_MODEL_SERVICE_CLIENTS, and the pipeline answers. A status without
    # that trailer is the hop failing instead (grpcauth, the gateway).
    model_rpc() { # model_rpc <cert dir> <cert basename>
      if [ "$E2E_STACK" = native ]; then
        native_run "$RUNTIME_CERTS" "$1" "${E2E_NATIVE_BIN}/grpcurl" -v \
          -cacert /m/runtime-ca.crt -cert "/c/$2.crt" -key "/c/$2.key" \
          -import-path /proto -proto elitea/llm/v1/model.proto \
          -H 'authorization: Bearer standalone-stack-invalid-bearer' \
          -d '{"call":{},"body":""}' \
          elitea-main:9446 elitea.llm.v1.ModelService/Embeddings
        return
      fi
      $ENGINE run --rm --network "$NETWORK" --user 0:0 \
        -v "${RUNTIME_CERTS}:/m:ro" -v "$1:/c:ro" -v "${REPO_ROOT}/libs/proto:/proto:ro" \
        docker.io/fullstorydev/grpcurl:v1.9.1 -v \
        -cacert /m/runtime-ca.crt -cert "/c/$2.crt" -key "/c/$2.key" \
        -import-path /proto -proto elitea/llm/v1/model.proto \
        -H 'authorization: Bearer standalone-stack-invalid-bearer' \
        -d '{"call":{},"body":""}' \
        elitea-main:9446 elitea.llm.v1.ModelService/Embeddings 2>&1 || true
    }
    # grpcurl prints the trailers on stdout and the status on stderr, and
    # `docker run` relays the two streams separately, so their order in the
    # captured text is not fixed: each is matched on its own.
    model="$(model_rpc "$RUNTIME_CERTS" subapp-callback-client)"
    case "$(grpc_answer "$model" elitea-model-refusal-bin)" in
      trailer+Unauthenticated)
        ok "ModelService on :9446 admits the callback identity and answers an invalid bearer with the pipeline's 401 (Unauthenticated + refusal trailer)" ;;
      *+PermissionDenied)
        fail "ModelService on :9446 refused dns:elitea-subapp-callback — it is missing from ELITEA_MODEL_SERVICE_CLIENTS" ;;
      *) fail "ModelService on :9446 did not answer as the /llm pipeline: $(printf '%s' "$model" | grep -m3 -E 'Code:|Message:|Failed|error' | tr '\n' ' ')" ;;
    esac
    # And the allowlist is an allowlist: a runtime-CA client certificate that
    # is NOT listed (elitea-main's own elitea-vector client, DNS:elitea-main)
    # is PermissionDenied by grpcauth before the pipeline runs, so with no
    # refusal trailer.
    if [ -f "${REPO_ROOT}/deploy/certs/vector/main-client.crt" ]; then
      unlisted="$(model_rpc "${REPO_ROOT}/deploy/certs/vector" main-client)"
      case "$unlisted" in
        *"elitea-model-refusal-bin"*) fail "ModelService ran the pipeline for dns:elitea-main, which ELITEA_MODEL_SERVICE_CLIENTS does not list" ;;
        *"Code: PermissionDenied"*) ok "ModelService refuses a runtime-CA identity it does not list (PermissionDenied, no refusal trailer)" ;;
        *) fail "ModelService answered an unlisted identity unexpectedly: $(printf '%s' "$unlisted" | grep -m3 -E 'Code:|Message:|Failed|error' | tr '\n' ' ')" ;;
      esac
    else
      skip "no deploy/certs/vector/main-client.crt to probe an unlisted ModelService identity with (run: deploy/scripts/gen-vector-certs.sh)"
    fi

    # elitea.runtime.v1.ArtifactObjectService and InternalToolService (#1359
    # U5): the artifact and internal-MCP hops that used to be HTTP. The same
    # shape as the ModelService probe: an invalid bearer, so nothing is read
    # or run. Admitted, the call reaches the artifact route (or the MCP
    # endpoint), whose 401 comes back WITH the service's refusal trailer;
    # PermissionDenied without it is grpcauth refusing an identity missing
    # from ELITEA_ARTIFACT_SERVICE_CLIENTS / ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS.
    runtime_rpc() { # runtime_rpc <cert basename> <proto> <json> <method>
      if [ "$E2E_STACK" = native ]; then
        native_run "$RUNTIME_CERTS" - "${E2E_NATIVE_BIN}/grpcurl" -v \
          -cacert /m/runtime-ca.crt -cert "/m/$1.crt" -key "/m/$1.key" \
          -import-path /proto -proto "$2" \
          -H 'authorization: Bearer standalone-stack-invalid-bearer' \
          -d "$3" \
          elitea-main:9446 "$4"
        return
      fi
      $ENGINE run --rm --network "$NETWORK" --user 0:0 \
        -v "${RUNTIME_CERTS}:/m:ro" -v "${REPO_ROOT}/libs/proto:/proto:ro" \
        docker.io/fullstorydev/grpcurl:v1.9.1 -v \
        -cacert /m/runtime-ca.crt -cert "/m/$1.crt" -key "/m/$1.key" \
        -import-path /proto -proto "$2" \
        -H 'authorization: Bearer standalone-stack-invalid-bearer' \
        -d "$3" \
        elitea-main:9446 "$4" 2>&1 || true
    }
    runtime_service_probe() { # runtime_service_probe <label> <identity> <clients env> <trailer> <answer>
      case "$(grpc_answer "$5" "$4")" in
        trailer+Unauthenticated)
          ok "$1 on :9446 admits $2 and answers an invalid bearer with the route's 401 (Unauthenticated + $4)" ;;
        *+PermissionDenied)
          fail "$1 on :9446 refused $2 — it is missing from $3" ;;
        *+Unimplemented)
          fail "$1 is not registered on :9446 ($3 is empty?)" ;;
        *) fail "$1 on :9446 did not answer as its route: $(printf '%s' "$5" | grep -m3 -E 'Code:|Message:|Failed|error' | tr '\n' ' ')" ;;
      esac
    }
    # One call per line, no loop: EXPECTED_ASSERTIONS counts these call sites.
    runtime_service_probe ArtifactObjectService subapp-callback-client ELITEA_ARTIFACT_SERVICE_CLIENTS elitea-artifact-refusal-bin \
      "$(runtime_rpc subapp-callback-client elitea/runtime/v1/artifact_object.proto "{\"project_id\":\"$(test_guid 1)\"}" elitea.runtime.v1.ArtifactObjectService/ListBuckets)"
    runtime_service_probe ArtifactObjectService agent-worker-client ELITEA_ARTIFACT_SERVICE_CLIENTS elitea-artifact-refusal-bin \
      "$(runtime_rpc agent-worker-client elitea/runtime/v1/artifact_object.proto "{\"project_id\":\"$(test_guid 1)\"}" elitea.runtime.v1.ArtifactObjectService/ListBuckets)"
    runtime_service_probe InternalToolService agent-worker-client ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS elitea-internal-tool-refusal-bin \
      "$(runtime_rpc agent-worker-client elitea/runtime/v1/internal_tool.proto "{\"scope\":{\"project_id\":\"$(test_guid 1)\",\"scope\":\"applications\"}}" elitea.runtime.v1.InternalToolService/ListTools)"
    # The Inventory engine's `investigate` source-tool calls (InvokeToolkit)
    # are made under the callback identity.
    runtime_service_probe InternalToolService subapp-callback-client ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS elitea-internal-tool-refusal-bin \
      "$(runtime_rpc subapp-callback-client elitea/runtime/v1/internal_tool.proto "{\"project_id\":\"$(test_guid 1)\",\"toolkit_id\":\"$(test_guid 1)\",\"tool_name\":\"probe\"}" elitea.runtime.v1.InternalToolService/InvokeToolkit)"

    # ── Client identity headers, from inside the network ────────────────────
    # The signed X-Auth-* projection an authenticating edge used to add is gone
    # (#1359): elitea-main reads no X-Auth-* header at all, signed or not. These
    # probes run where the worker runs, straight at elitea-main:8080, which
    # compose cannot make unreachable (the platform listener serves no HTTP any
    # more; the check above proves that). Each forged
    # projection must be refused, and the same request with a real PAT must
    # still answer as the PAT's own user — so a down edge or an unmounted route
    # cannot pass for a refusal.
    echo "→ client identity headers (inside the network):"
    if [ -z "${spoof_jwt:-}" ] || [ -z "${spoof_other:-}" ]; then
      for target in "${IDENTITY_PROBE_TARGETS[@]}"; do
        skip "no PAT and second user to contrast the ${target%%/api/*} probes against (run: $0 seed-runtime)"
        skip "no PAT to show a real credential still works at ${target%%/api/*} (run: $0 seed-runtime)"
      done
    else
      identity_probe() {
        if [ "$E2E_STACK" = native ]; then
          local script='
import ssl, sys, urllib.error, urllib.request
context = ssl.create_default_context(cafile="/m/runtime-ca.crt")
headers = dict(item.split(": ", 1) for item in sys.argv[2:])
request = urllib.request.Request(sys.argv[1], headers=headers)
try:
    response = urllib.request.urlopen(request, context=context, timeout=15)
    print(response.status, response.read().decode()[:400])
except urllib.error.HTTPError as error:
    print(error.code)
except Exception as error:
    print("ERR", type(error).__name__)
'
          native_run "$RUNTIME_CERTS" - python3 -c "$script" "$@"
          return
        fi
        $ENGINE run --rm --network "$NETWORK" -v "${RUNTIME_CERTS}:/m:ro" --user 0:0 \
          --entrypoint python3 ghcr.io/elitea-ng/elitea-mock-llm:standalone -c "
import ssl, sys, urllib.error, urllib.request
context = ssl.create_default_context(cafile='/m/runtime-ca.crt')
headers = dict(item.split(': ', 1) for item in sys.argv[2:])
request = urllib.request.Request(sys.argv[1], headers=headers)
try:
    response = urllib.request.urlopen(request, context=context, timeout=15)
    print(response.status, response.read().decode()[:400])
except urllib.error.HTTPError as error:
    print(error.code)
except Exception as error:
    print('ERR', type(error).__name__)
" "$@" 2>&1 || true
      }
      for target in "${IDENTITY_PROBE_TARGETS[@]}"; do
        out="$(identity_probe "$target" 'X-Auth-Type: user' "X-Auth-ID: ${spoof_other}" \
                 "X-Auth-User-ID: ${spoof_other}" 'X-Auth-Signature: v1.0.AAAA')"
        case "$out" in
          401*|403*) ok "forged X-Auth-* projection refused at ${target%%/api/*} (HTTP ${out%% *})" ;;
          *) fail "forged X-Auth-* projection at ${target%%/api/*} answered '${out%% *}', want 401/403" ;;
        esac
        out="$(identity_probe "$target" "Authorization: Bearer ${spoof_jwt}" \
                 'X-Auth-Type: user' "X-Auth-ID: ${spoof_other}")"
        case "$out" in
          200*"\"id\":\"${spoof_user}\""*) ok "a real PAT at ${target%%/api/*} still answers as its own user" ;;
          *) fail "PAT at ${target%%/api/*} did not answer as user ${spoof_user}: '${out:0:80}'" ;;
        esac
      done
    fi

    echo "→ execution actor PATs:"
    # Without an active PAT the worker's claim dies at actor_pat_issuance, long
    # before any model call, so this is a precondition rather than a nicety.
    pats="$(stack_service_psql \
              -U elitea -d elitea -tAc \
              "SELECT count(*) FROM public.auth_core__token
                WHERE uuid IS NOT NULL
                  AND (expires IS NULL OR expires > (clock_timestamp() AT TIME ZONE 'UTC'))" 2>/dev/null || echo 0)"
    if [ "${pats:-0}" -ge 1 ]; then
      ok "${pats} active PAT(s)"
    else
      fail "no active PAT — run: $0 seed-runtime (executions fail at actor_pat_issuance)"
    fi

    echo "→ model completion through the gateway:"
    # The full hop: elitea-main → gateway (mTLS) → llm-mock. Runs as a real
    # caller, because the gateway resolves per-project credentials from the
    # authenticated identity — an unauthenticated probe would only ever prove
    # that auth works.
    #
    # A PAT bearer is minted here from the same material elitea-main validates
    # with, rather than reusing a browser session: the /llm mount takes bearer
    # tokens and this avoids driving an OIDC login from a shell script.
    #
    # `project_not_resolved` is reported as SKIPPED rather than FAILED because
    # it names a different cause: the caller has no personal project, which is a
    # seeding state (`$0 seed`), not a broken LLM path. It is still counted, and
    # a skip still exits non-zero (#429) — the distinction is in the message the
    # operator reads, not in whether the run passes.
    # The caller must OWN a personal project, because that is what the /llm
    # route resolves the provider credential from. A bare `LIMIT 1` picks
    # dev@elitea.ai, who has none, and the hop then reports
    # `project_not_resolved` — a true statement about the wrong caller, which
    # made this check permanently SKIPPED even on a correctly seeded stack.
    #
    # AND IT MUST BE THE SEEDED CALLER, not merely A caller with a personal
    # project. See deploy/scripts/lib/seeded-driver.sh for why the obvious
    # `ORDER BY t.user_id LIMIT 1` stopped naming the seeded persona, and why
    # the selection lives there rather than in each of the three scripts that
    # need it.
    LLM_PROBE_ROW="$(resolve_seeded_driver standalone_psql_read)"
    LLM_PROBE="$(printf '%s' "$LLM_PROBE_ROW" | awk '{print $1}')"
    LLM_PROJECT="$(printf '%s' "$LLM_PROBE_ROW" | awk '{print $2}')"
    if [ -z "$LLM_PROBE" ]; then
      skip "no PAT to authenticate with (run: $0 seed-runtime)"
    else
      LLM_JWT="$(seed_pat_bearer standalone_psql_read "${RUNTIME_CERTS}/auth-pat-signing-key" "$LLM_PROBE")"
      # probe() runs postgres:18, which ships openssl but no python3; the mock
      # image is the only one in the stack with a python runtime, and it runs as
      # an unprivileged uid that cannot read the 0600 host material — so this
      # one probe runs that image as root.
      llm_probe() {
        if [ "$E2E_STACK" = native ]; then
          native_run "$RUNTIME_CERTS" - python3 -c "$1"
          return
        fi
        $ENGINE run --rm --network "$NETWORK" -v "${RUNTIME_CERTS}:/m:ro" --user 0:0 \
          --entrypoint python3 ghcr.io/elitea-ng/elitea-mock-llm:standalone -c "$1" 2>&1 || true
      }
      # ── A credential the PRODUCT created, not the seed (#457) ─────────────
      #
      # Every assertion above this one runs on rows `seed-llm` wrote with SQL,
      # and those statements set status_ok = true themselves. The LLM gateway
      # admits only status_ok = true. So a stack whose write route can never
      # produce a usable credential passes every check above, exactly as it did
      # before #457 was found.
      #
      # This step closes that hole. It writes through the product's own HTTP
      # route, and it makes the model turn depend on what that route stored. It
      # fails when a saved credential is invisible to the gateway.
      #
      # The rows go in the CALLER's personal project, because that is the
      # project the /llm hop resolves the credential from (#290).
      echo "→ configuration write route → gateway visibility (#457):"
      WRITE_USER="$(stack_service_psql \
          -U elitea -d elitea -tAc \
          "SELECT user_id FROM public.auth_core__token WHERE uuid = '${LLM_PROBE}'" 2>/dev/null | tr -d '[:space:]')"
      WRITE_PROJECT="$(stack_service_psql \
          -U elitea -d elitea -tAc \
          "SELECT id FROM centry.project WHERE name = 'project_user_${WRITE_USER}'" 2>/dev/null | tr -d '[:space:]')"
      if [ -z "$WRITE_PROJECT" ]; then
        skip "the probe caller owns no personal project (run: $0 seed)"
      else
        WRITE_CRED="api-created-credential"
        WRITE_MODEL="vllm/API-CREATED-MODEL"
        WRITE_DANGLING="vllm/API-DANGLING-MODEL"
        # Remove the rows of a previous run so the step is repeatable. This
        # deletes; it never writes status_ok. elitea_title is UNIQUE, so a
        # second run would otherwise fail on the insert and say nothing about
        # this defect.
        stack_service_psql \
          -q -U elitea -d elitea -c \
          "DELETE FROM $(test_schema "${WRITE_PROJECT:-}").configuration
            WHERE elitea_title IN ('${WRITE_CRED}', '${WRITE_MODEL}', '${WRITE_DANGLING}')" >/dev/null 2>&1 || true

        write_configuration() {
          curl -sS -X POST \
            -H "Authorization: Bearer ${LLM_JWT}" -H 'Content-Type: application/json' \
            "http://localhost:${PORT}/api/v2/configurations/configurations/${WRITE_PROJECT}" \
            -d "$1" 2>&1 || true
        }

        # 1. The credential. Its shape is the one `seed-llm` writes with SQL:
        # type vllm, a literal api_key and the mock's compose address.
        #
        # `label` is not decoration here either. The create route refuses a
        # body that omits a field the type's own schema requires
        # (services/elitea-main/internal/api/v2/configurations/required_fields.go),
        # and `label` is required by every type. It is also what keeps an
        # llm-section row out of the catalogue reader's error path.
        CRED_OUT="$(write_configuration "{\"elitea_title\":\"${WRITE_CRED}\",\"label\":\"${WRITE_CRED}\",\"type\":\"vllm\",\"section\":\"ai_credentials\",\"data\":{\"api_key\":\"mock-key-not-used\",\"api_base\":\"http://llm-mock:8090\"}}")"
        case "$CRED_OUT" in
          *'"status_ok":true'*) ok "a credential saved through the API is usable" ;;
          *'"status_ok":false'*)
            fail "the API stored the credential with status_ok = false (#457).
       The gateway admits only status_ok = true, so this credential is
       invisible to it. Check that ELITEA_CONFIGURATIONS_ENABLED is \"true\",
       which is what composes the admission decision.
       Raw: $(printf '%s' "$CRED_OUT" | tr '\n' ' ' | cut -c1-200)" ;;
          *) fail "the credential write failed: $(printf '%s' "$CRED_OUT" | tr '\n' ' ' | cut -c1-200)" ;;
        esac

        # 2. The model, bound to that credential. elitea_title is the alias the
        # caller sends; data.name is the wire name the gateway dispatches.
        #
        # data.name must NOT be the seeded model's name. The web chat model
        # picker reads elitea-main's catalogue, which keys a model on
        # data.name, so a second row carrying the seeded name collapses with
        # the seeded row in that list and the picker then offers only one of
        # the two, under this row's label. Measured: the #284 chat journey
        # failed with "the seeded model E2E-MOCK-MODEL must be offered".
        # llm-mock echoes whatever model it is asked for, so a distinct name
        # costs nothing here.
        MODEL_OUT="$(write_configuration "{\"elitea_title\":\"${WRITE_MODEL}\",\"label\":\"${WRITE_MODEL}\",\"type\":\"llm_model\",\"section\":\"llm\",\"data\":{\"name\":\"${WRITE_MODEL}\",\"ai_credentials\":{\"elitea_title\":\"${WRITE_CRED}\"}}}")"
        case "$MODEL_OUT" in
          *'"status_ok":true'*) ok "a model saved through the API is usable" ;;
          *) fail "the API stored the model as unusable (#457): $(printf '%s' "$MODEL_OUT" | tr '\n' ' ' | cut -c1-200)" ;;
        esac

        # 3. The negative control. A model whose credential reference does not
        # resolve must stay refused. Without it, a step that simply stored
        # `true` for everything would also pass step 2.
        DANGLING_OUT="$(write_configuration "{\"elitea_title\":\"${WRITE_DANGLING}\",\"label\":\"${WRITE_DANGLING}\",\"type\":\"llm_model\",\"section\":\"llm\",\"data\":{\"name\":\"${WRITE_DANGLING}\",\"ai_credentials\":{\"elitea_title\":\"no-such-credential\"}}}")"
        case "$DANGLING_OUT" in
          *'"status_ok":false'*) ok "a model whose credential does not resolve stays refused" ;;
          *) fail "an unresolvable model was stored as usable: $(printf '%s' "$DANGLING_OUT" | tr '\n' ' ' | cut -c1-200)" ;;
        esac

        # 4. One completion through the API-created rows. This is the assertion
        # that cannot pass on a seeded row: the alias exists nowhere else.
        #
        # Retried, and for a stated reason. The gateway caches each project's
        # model list for DefaultModelsCacheTTL — 60 s in
        # internal/llmproxy/models.go — so a row created after that cache was
        # filled answers `model_not_found` until the entry expires. A single
        # attempt therefore reports a stale cache as a missing credential. The
        # loop waits the cache out and no longer; a row that is genuinely
        # invisible still fails the step.
        WRITE_LLM_OUT=""
        WRITE_WAITED=0
        while : ; do
          WRITE_LLM_OUT="$(llm_probe "
import json, ssl, urllib.error, urllib.request
context = ssl.create_default_context(cafile='/m/runtime-ca.crt')
body = json.dumps({'model': '${WRITE_MODEL}',
                   'messages': [{'role': 'user', 'content': 'api-created credential check'}]}).encode()
request = urllib.request.Request(
    'http://elitea-main:8080/llm/v1/chat/completions', data=body,
    headers={'Authorization': 'Bearer ${LLM_JWT}', 'Content-Type': 'application/json'})
try:
    print('OK', urllib.request.urlopen(request, context=context, timeout=30).read().decode())
except urllib.error.HTTPError as error:
    print('HTTPERR', error.code, error.read().decode()[:200])
except Exception as error:
    print('ERR', type(error).__name__, error)
")"
          case "$WRITE_LLM_OUT" in
            *model_not_found*)
              [ "$WRITE_WAITED" -ge 70 ] && break
              [ "$WRITE_WAITED" -eq 0 ] && echo "  · waiting for the gateway model cache to expire (up to 70 s)…"
              sleep 10
              WRITE_WAITED=$((WRITE_WAITED + 10))
              ;;
            *) break ;;
          esac
        done
        case "$WRITE_LLM_OUT" in
          *'OK'*'api-created credential check'*)
            ok "a completion ran on a credential and a model the API created" ;;
          *model_not_found*)
            fail "the gateway does not serve the API-created model (#457).
       The row exists, so its status_ok is false or the gateway cannot read it.
       Check it: SELECT elitea_title, status_ok FROM $(test_schema "${WRITE_PROJECT:-}").configuration
         WHERE elitea_title = '${WRITE_MODEL}';
       Raw: $(printf '%s' "$WRITE_LLM_OUT" | tr '\n' ' ' | cut -c1-200)" ;;
          *) fail "the API-created completion failed: $(printf '%s' "$WRITE_LLM_OUT" | tr '\n' ' ' | cut -c1-200)" ;;
        esac

        # 5. Put the project back as it was found. `check` runs before the #284
        # chat journey on a shared stack, and these are real product rows: a
        # model row in the `llm` section is a SELECTABLE chat model, so leaving
        # them behind changes what the next reader sees. The delete goes
        # through the product's own route, so it is one more thing this step
        # proves rather than a side channel. It runs whether or not the
        # assertions above passed.
        #
        # ONE assertion, on the END STATE, and the count is why (#422). The
        # per-row status made the number of results depend on how many rows the
        # writes above happened to create, so a step that wrote nothing reported
        # nothing. It also believed the status code: a 204 that deleted no row
        # passed. Counting what is LEFT in the table answers both.
        write_codes=""
        for write_title in "$WRITE_CRED" "$WRITE_MODEL" "$WRITE_DANGLING"; do
          write_id="$(stack_service_psql \
              -U elitea -d elitea -tAc \
              "SELECT id FROM $(test_schema "${WRITE_PROJECT:-}").configuration
                WHERE elitea_title = '${write_title}'" 2>/dev/null | tr -d '[:space:]')"
          [ -z "$write_id" ] && continue
          write_code="$(curl -s -o /dev/null -w '%{http_code}' -X DELETE \
              -H "Authorization: Bearer ${LLM_JWT}" \
              "http://localhost:${PORT}/api/v2/configurations/configuration/${WRITE_PROJECT}/${write_id}" || true)"
          write_codes="${write_codes}${write_title}=${write_code} "
        done
        write_left="$(stack_service_psql \
            -U elitea -d elitea -tAc \
            "SELECT count(*) FROM $(test_schema "${WRITE_PROJECT:-}").configuration
              WHERE elitea_title IN ('${WRITE_CRED}', '${WRITE_MODEL}', '${WRITE_DANGLING}')" 2>/dev/null | tr -d '[:space:]')"
        if [ "${write_left:-1}" = "0" ]; then
          ok "the API-created rows were removed through the product's own delete route"
        else
          fail "${write_left} API-created row(s) stay in $(test_schema "${WRITE_PROJECT:-}").configuration after the delete (${write_codes:-no delete was attempted}); a leftover row in the llm section stays a selectable chat model"
        fi
      fi

      # Probe the model names the SEED wrote. Read them from the same project
      # the probe authenticates as, because the gateway resolves the model set
      # from the caller's own project.
      #
      # A hardcoded pair of names was wrong in both directions (#468). It made
      # `check` FAIL on a stack an operator seeded correctly with
      # LLM_PROVIDER=open_ai. It made `check` PASS on a stack whose two seed
      # steps had written two different embedding names, because the name it
      # probed was the one `seed-index` happened to write last.
      CHAT_MODEL_TITLE="$(stack_service_psql \
          -U elitea -d elitea -tAc \
          "SELECT elitea_title FROM $(test_schema "${LLM_PROJECT:-}").configuration
            WHERE section = 'llm' AND type = 'llm_model' AND status_ok = true
            ORDER BY id LIMIT 1" 2>/dev/null | tr -d '[:space:]')"
      CHAT_MODEL_NAME="$(stack_service_psql \
          -U elitea -d elitea -tAc \
          "SELECT data->>'name' FROM $(test_schema "${LLM_PROJECT:-}").configuration
            WHERE section = 'llm' AND type = 'llm_model' AND status_ok = true
            ORDER BY id LIMIT 1" 2>/dev/null | tr -d '[:space:]')"
      EMB_MODEL_NAME="$(stack_service_psql \
          -U elitea -d elitea -tAc \
          "SELECT data->>'name' FROM $(test_schema "${LLM_PROJECT:-}").configuration
            WHERE elitea_title = 'standalone-embedding'" 2>/dev/null | tr -d '[:space:]')"
      # Counted in BOTH directions (#422). A bare `if empty then fail` reported
      # nothing on the normal path, so the count could not tell a run that read
      # these rows from a run that never reached this code.
      if [ -n "$CHAT_MODEL_NAME" ]; then
        ok "project ${LLM_PROJECT} holds a usable chat model row ('${CHAT_MODEL_NAME}')"
      else
        fail "project ${LLM_PROJECT} holds no chat model row — run: $0 seed-llm"
      fi
      if [ -n "$EMB_MODEL_NAME" ]; then
        ok "project ${LLM_PROJECT} holds an embedding model row ('${EMB_MODEL_NAME}')"
      else
        fail "project ${LLM_PROJECT} holds no embedding model row — run: $0 seed-llm"
      fi

      LLM_OUT="$(llm_probe "
import json, ssl, urllib.error, urllib.request
context = ssl.create_default_context(cafile='/m/runtime-ca.crt')
body = json.dumps({'model': '${CHAT_MODEL_NAME}',
                   'messages': [{'role': 'user', 'content': 'standalone check'}]}).encode()
request = urllib.request.Request(
    'http://elitea-main:8080/llm/v1/chat/completions', data=body,
    headers={'Authorization': 'Bearer ${LLM_JWT}', 'Content-Type': 'application/json'})
try:
    payload = json.loads(urllib.request.urlopen(request, context=context, timeout=30).read())
    choices = payload.get('choices') or []
    content = ((choices[0].get('message') or {}).get('content') or '') if choices else ''
    print('LEN', len(content), repr(content[:80]))
except urllib.error.HTTPError as error:
    print('HTTPERR', error.code, error.read().decode()[:200])
except Exception as error:
    print('ERR', type(error).__name__, error)
")"
      # Assert on the LENGTH of the answer, not on the mock's echo. A real
      # provider answers a real completion, so an echo assertion made `check`
      # fail on every stack that was not the mock.
      case "$LLM_OUT" in
        *'LEN 0'*)                 fail "completion hop returned an empty answer: $(printf '%s' "$LLM_OUT" | tr '\n' ' ' | cut -c1-160)" ;;
        *'LEN '[1-9]*)             ok "completion returned an answer from '${CHAT_MODEL_NAME}'" ;;
        *project_not_resolved*)    skip "caller has no personal project (run: $0 seed)" ;;
        *'HTTPERR 502'*)           fail "gateway could not reach llm-mock — is GATEWAY_EGRESS_ALLOWLIST set? (see the compose comment)" ;;
        *)                         fail "completion hop failed: $(printf '%s' "$LLM_OUT" | tr '\n' ' ' | cut -c1-160)" ;;
      esac

      # The EMBEDDING hop, over the same edge and gateway (#93 Surface A). It is
      # checked separately from the completion above because it is a different
      # upstream route (`/v1/embeddings`), a different model row and a different
      # response shape — a stack whose completions work can still have no
      # embeddings at all, which is what an index run actually needs.
      #
      # The assertion is on the WIDTH of the returned vector, not on a 200: an
      # OpenAI-shaped error body and an empty `data` list both answer 200, and a
      # vector of the wrong width fails only much later, at insert time, inside
      # the worker. The `openai` client asks for base64 unless told otherwise,
      # so `encoding_format` is pinned to `float` here to keep the probe's own
      # decoding trivial and the failure attributable to the hop.
      EMB_OUT="$(llm_probe "
import json, ssl, urllib.error, urllib.request
context = ssl.create_default_context(cafile='/m/runtime-ca.crt')
body = json.dumps({'model': '${EMB_MODEL_NAME}',
                   'encoding_format': 'float',
                   'input': 'standalone embedding check'}).encode()
request = urllib.request.Request(
    'http://elitea-main:8080/llm/v1/embeddings', data=body,
    headers={'Authorization': 'Bearer ${LLM_JWT}', 'Content-Type': 'application/json'})
try:
    payload = json.loads(urllib.request.urlopen(request, context=context, timeout=30).read())
    vectors = payload.get('data') or []
    print('DIM', len(vectors[0].get('embedding') or []) if vectors else 0)
except urllib.error.HTTPError as error:
    print('HTTPERR', error.code, error.read().decode()[:200])
except Exception as error:
    print('ERR', type(error).__name__, error)
")"
      case "$EMB_OUT" in
        *'DIM 0'*)              fail "embedding hop returned no vector: $(printf '%s' "$EMB_OUT" | tr '\n' ' ' | cut -c1-160)" ;;
        *'DIM '[1-9]*)          ok "embedding hop returned a vector ($(printf '%s' "$EMB_OUT" | tr -dc '0-9 ' | awk '{print $1}') dimensions)" ;;
        *project_not_resolved*) skip "caller has no personal project (run: $0 seed)" ;;
        *model_not_found*)
          # Name the cause (#380). A bare 404 sent people to the gateway's
          # routing when the catalogue simply held no embedding row, or held
          # one the gateway could not read.
          fail "embedding hop: the gateway serves no such embedding model.
       Check the row: SELECT elitea_title, type, section, data->>'name'
         FROM p_<id>.configuration WHERE section = 'embedding';
       It must be type='embedding_model' AND section='embedding'.
       The probe asked for '${EMB_MODEL_NAME}', which is that row's own
       data->>'name' in project ${LLM_PROJECT}.
       No row at all means seed-llm did not seed one — run: $0 seed-llm
       Raw: $(printf '%s' "$EMB_OUT" | tr '\n' ' ' | cut -c1-160)" ;;
        *)                      fail "embedding hop failed: $(printf '%s' "$EMB_OUT" | tr '\n' ' ' | cut -c1-160)" ;;
      esac

      # GET /llm/v1/models must list BOTH models (#398). The gateway reads
      # every pair in `addressableModelSections`, so the list carries the chat
      # model and the embedding model. This is intended, and DECISIONS.md
      # records why: OpenAI's own /v1/models lists embedding models, the legacy
      # LiteLLM list did too, and the BFF.3 parity gate asserts they stay
      # present. The web model picker does NOT read this route — it reads
      # elitea-main's catalogue — so an embedding model here never becomes
      # selectable as a chat model.
      #
      # Assert the list here, because no other check in this repository reads
      # it on a live stack.
      MODELS_OUT="$(llm_probe "
import json, ssl, urllib.error, urllib.request
context = ssl.create_default_context(cafile='/m/runtime-ca.crt')
request = urllib.request.Request(
    'http://elitea-main:8080/llm/v1/models',
    headers={'Authorization': 'Bearer ${LLM_JWT}'})
try:
    payload = json.loads(urllib.request.urlopen(request, context=context, timeout=30).read())
    print('IDS', json.dumps([m.get('id') for m in payload.get('data') or []]))
except urllib.error.HTTPError as error:
    print('HTTPERR', error.code, error.read().decode()[:200])
except Exception as error:
    print('ERR', type(error).__name__, error)
")"
      # Both names are required, so an empty list cannot pass. A list that
      # holds the chat model alone means the embedding section is invisible to
      # the resolver, which is the defect #398 corrected.
      #
      # The list reports elitea_title as `id` (llmproxy/models.go, modelObject),
      # so compare against the TITLES the seed wrote, not against a hardcoded
      # mock name (#468).
      case "$MODELS_OUT" in
        *"${CHAT_MODEL_TITLE}"*)
          case "$MODELS_OUT" in
            *'standalone-embedding'*)
              ok "GET /llm/v1/models lists the chat model and the embedding model" ;;
            *)
              fail "GET /llm/v1/models omits the embedding model (#398).
       The resolver reads every pair in addressableModelSections, so the
       embedding row must appear. Check the row:
         SELECT elitea_title, type, section FROM p_<id>.configuration
           WHERE section = 'embedding';
       Raw: $(printf '%s' "$MODELS_OUT" | tr '\n' ' ' | cut -c1-200)" ;;
          esac ;;
        *) fail "GET /llm/v1/models did not list the seeded chat model '${CHAT_MODEL_TITLE}': $(printf '%s' "$MODELS_OUT" | tr '\n' ' ' | cut -c1-200)" ;;
      esac

      # The two stored names must agree (#468). The catalogue row is what the
      # gateway serves; the toolkit setting is what an index run asks for. Two
      # different names admit the run, make it durable, and then kill it in the
      # worker with a 404, so a static comparison here is worth more than the
      # live hop above.
      #
      # SKIPPED rather than failed when no toolkit row exists: `seed-index` is a
      # separate step and the `chat-stream` job never runs it. It is counted,
      # and a counted skip still exits non-zero unless the caller passes
      # --allow-skips (#429). A caller that deliberately skips seed-index says
      # so on the command line.
      TOOLKIT_EMBEDDING="$(stack_service_psql \
          -U elitea -d elitea -tAc \
          "SELECT settings->>'embedding_model' FROM $(test_schema "${LLM_PROJECT:-}").elitea_tools
            WHERE name = 'standalone-artifact-index'" 2>/dev/null | tr -d '[:space:]')"
      if [ -z "$TOOLKIT_EMBEDDING" ]; then
        skip "project ${LLM_PROJECT} holds no index toolkit (run: $0 seed-index)"
      elif [ "$TOOLKIT_EMBEDDING" != "$EMB_MODEL_NAME" ]; then
        fail "the index toolkit and the catalogue name two different embedding models (#468).
       $(test_schema "${LLM_PROJECT:-}").configuration data->>'name'           = ${EMB_MODEL_NAME}
       $(test_schema "${LLM_PROJECT:-}").elitea_tools settings.embedding_model = ${TOOLKIT_EMBEDDING}
       The index resolver matches on data->>'name', so this run starts, becomes
       durable, and then fails in the worker with a 404.
       Re-run: $0 seed-llm && $0 seed-index"
      else
        ok "the index toolkit and the catalogue name one embedding model ('${EMB_MODEL_NAME}')"
      fi
    fi

    # ── The embedding path (#470) ────────────────────────────────────────────
    # Kept in its own script because it makes 13 assertions and reads the mock's
    # request journal, which no other check does. The probe above asserts a
    # vector WIDTH against one hardcoded model name; a width identifies no model
    # and a 200 identifies no project. Read that script's own assertion lines.
    #
    # It applies only when the MOCK serves the embeddings. Its facts 2 and 3 —
    # "the provider was really called", "with which model name and which
    # project's credential" — are read out of llm-mock's request journal,
    # which is the only record of what went on the wire. A stack whose
    # embedding credential points anywhere else (the `real-llm` profile's
    # llm-real, an operator's own server) keeps no such journal, so the
    # script reports four "no upstream call" failures that are statements
    # about the harness, not the gateway. Measured on the first
    # `chat-stream-real` run: every hop assertion above passed and this one
    # failed on "Journal: COUNT 0".
    #
    # The gate is the seeded credential's api_base, read out of the database
    # through the embedding row's own link — not LLM_PROVIDER, which a
    # mislabelled invocation could set to anything. Same shape as the SDK
    # client gate below (the running image, not $STANDALONE_WORKER). A stack
    # that holds no embedding row at all still runs the script, which aborts
    # with its own message naming the seed step.
    # The api_base of the credential a catalogue row links to, for the row
    # the predicate selects. Through standalone_psql_read, whose `|| true`
    # keeps a failing read from ending `check` under `set -e` with its error
    # hidden; an empty answer takes the first arm below and RUNS the script.
    # Shared by this gate and the SDK gate further down, so the join and the
    # mock's address are spelled once.
    LLM_MOCK_API_BASE="http://llm-mock:8090"
    linked_credential_api_base() {
      standalone_psql_read \
        "SELECT c.data->>'api_base'
           FROM $(test_schema "${LLM_PROJECT:-}").configuration m
           JOIN $(test_schema "${LLM_PROJECT:-}").configuration c
             ON c.section = 'ai_credentials'
            AND c.elitea_title = m.data->'ai_credentials'->>'elitea_title'
          WHERE $1" | tr -d '[:space:]'
    }
    EMB_CRED_API_BASE="$(linked_credential_api_base "m.section = 'embedding' AND m.elitea_title = 'standalone-embedding'")"
    case "${EMB_CRED_API_BASE%/}" in
      ""|"$LLM_MOCK_API_BASE")
        if STANDALONE_PROJECT="$PROJECT" "${REPO_ROOT}/deploy/scripts/embedding-path-check.sh"; then
          ok "the embedding path check passed all of its own assertions"
        else
          fail "the embedding path check failed — read its assertion lines above"
        fi
        ;;
      *)
        skip "the embedding path check does not apply: it reads llm-mock's request journal, and this stack's embedding credential points at ${EMB_CRED_API_BASE}, which keeps none. The hop itself was asserted above (vector width, model list)."
        ;;
    esac

    # (The elitea-sdk client check that ran here drove the SDK inside the
    # Python worker's image; it went with the Python worker.)

    echo "→ chat critical path (#284 smoke):"
    # Precondition first, because the failure it produces is a bare HTTP 500
    # that names nothing. The three tenant chat tables the agent-execution
    # queries depend on come from tenant migration
    # 0123_agent_chat_message_tables.sql (#287 found them missing).
    # The chat driver: a PAT whose user owns a personal project AND holds the
    # start route's permission IN it. That project — not project 1 — is where
    # the turn runs, because the /llm hop resolves the caller's PERSONAL project
    # to find the credential (#290).
    #
    # The permission join is what keeps this probe pointed at the SEEDED
    # persona now that elitea-main provisions a personal project for any caller
    # that lacks one (internal/application/personalproject). Such a project
    # carries project ROLES and no auth_core__project_role_permission rows —
    # projectprovisioning writes roles only, on purpose — so it cannot match
    # here. Read that alongside the LLM probe above, which had no permission
    # join and did start picking those projects.
    CHAT_ROW="$(stack_service_psql \
        -U elitea -d elitea -tAc \
        "SELECT t.uuid || ' ' || t.user_id || ' ' || p.id
           FROM public.auth_core__token t
           JOIN centry.project p ON p.name = 'project_user_' || t.user_id::text
           JOIN public.auth_core__project_user_role pur
             ON pur.project_id = p.id AND pur.user_id = t.user_id
           JOIN public.auth_core__project_role_permission perm
             ON perm.role_id = pur.role_id AND perm.project_id = p.id
            AND perm.permission = 'models.chat.messages.create'
          WHERE t.uuid IS NOT NULL AND t.secret_hash IS NOT NULL
          ORDER BY t.user_id
          LIMIT 1" 2>/dev/null | tr -d '\r')"
    CHAT_PROJECT="$(printf '%s' "$CHAT_ROW" | awk '{print $3}')"
    CHAT_PROJECT="${CHAT_PROJECT:-$(test_guid 1)}"
    MISSING_CHAT_TABLES="$(stack_service_psql \
        -U elitea -d elitea -tAc \
        "SELECT string_agg(missing.name, ',')
           FROM (VALUES ('chat_messages_text'),('chat_messages_context'),('chat_message_trace_step')) AS missing(name)
          WHERE to_regclass('$(test_schema "${CHAT_PROJECT:-}").' || missing.name) IS NULL" 2>/dev/null | tr -d '[:space:]')"
    if [ -n "$MISSING_CHAT_TABLES" ]; then
      # Counted as a SKIP, not reported and forgotten (#429). #287 is a filed
      # product gap, and the gap is real — but the statement this check makes is
      # "the chat critical path was not measured", and that is a skip whatever
      # its cause. It was previously printed and NOT counted, which let a run
      # that never drove a single chat turn report the runtime plane healthy.
      #
      # An operator who knows about #287 and wants the rest of the check as a
      # gate passes --allow-skips. That is a decision the caller states, not one
      # this script makes on the caller's behalf.
      echo "  ! BLOCKED by #287 — $(test_schema "${CHAT_PROJECT:-}") is missing tenant chat tables; agent turns 500 here"
      echo "    (missing: $MISSING_CHAT_TABLES)"
      skip "the chat critical path did not run — see the #287 line above"
    else
      CHAT_PAT="$(printf '%s' "$CHAT_ROW" | awk '{print $1}')"
      CHAT_USER="$(printf '%s' "$CHAT_ROW" | awk '{print $2}')"
      if [ -z "$CHAT_PAT" ] || [ -z "$CHAT_USER" ]; then
        skip "no PAT to drive the turn (run: $0 seed-runtime)"
      else
        # Run INSIDE the compose network, not from the host, against
        # elitea-main's public port: the product API (conversations, the
        # events stream, #289) is HTTP there, and the platform listener
        # (:9446) is gRPC-only since #1359. The mock image is used purely as a
        # python runtime with the runtime material available; --user 0:0 so it
        # can read the 0600 signing key.
        # Drive the turn with the model THIS STACK holds, not chat-smoke.py's
        # compiled-in default.
        #
        # That default names the offline mock. On a stack seeded against any real
        # provider no such model exists upstream, so every turn reached the model
        # call and came back `404 the model does not exist` — which this check
        # reported as "no streamed token chunk". That reads as "chat is broken"
        # when chat is fine and the harness asked for a model nobody serves. Same
        # shape as the hardcoded path that stopped gating: the value was right
        # when it was written and nothing re-checked it.
        #
        # `ORDER BY id LIMIT 1` deliberately matches the other model resolvers in
        # this script, so the check drives the row they would pick. NOTE that this
        # makes a re-seed's model INVISIBLE here: `seed-llm` upserts on the model
        # NAME, so seeding a DIFFERENT model ADDS a row and the first one seeded
        # still wins by id. `seed-llm` now says so when it happens, rather than
        # reporting a re-seed that changed nothing a consumer will read.
        CHAT_SMOKE_MODEL="$(stack_service_psql \
            -U elitea -d elitea -tAc \
            "SELECT data->>'name' FROM $(test_schema "${CHAT_PROJECT:-}").configuration
              WHERE section = 'llm' AND type = 'llm_model' AND status_ok = true
              ORDER BY id LIMIT 1" 2>/dev/null | tr -d '[:space:]')"
        if [ -n "$CHAT_SMOKE_MODEL" ]; then
          echo "  · driving the turn with this stack's chat model '${CHAT_SMOKE_MODEL}'"
        else
          echo "  · no chat model row in $(test_schema "${CHAT_PROJECT:-}"); using chat-smoke.py's default"
        fi
        CHAT_TOKEN="$(seed_pat_bearer standalone_psql_read "${RUNTIME_CERTS}/auth-pat-signing-key" "$CHAT_PAT")"
        set +e
        if [ "$E2E_STACK" = native ]; then
          python3 "${REPO_ROOT}/deploy/scripts/chat-smoke.py" \
            --base-url "http://elitea-main:8080" \
            --token "$CHAT_TOKEN" \
            --user-id "$CHAT_USER" \
            --project "$CHAT_PROJECT" \
            ${CHAT_SMOKE_MODEL:+--model "$CHAT_SMOKE_MODEL"}
        else
        $ENGINE run --rm --network "$NETWORK" \
          -v "${RUNTIME_CERTS}:/m:ro" \
          -v "${REPO_ROOT}/deploy/scripts/chat-smoke.py:/opt/chat-smoke.py:ro" \
          --user 0:0 --entrypoint python3 \
          ghcr.io/elitea-ng/elitea-mock-llm:standalone /opt/chat-smoke.py \
          --base-url "http://elitea-main:8080" \
          --token "$CHAT_TOKEN" \
          --user-id "$CHAT_USER" \
          --project "$CHAT_PROJECT" \
          ${CHAT_SMOKE_MODEL:+--model "$CHAT_SMOKE_MODEL"}
        fi
        smoke_status=$?
        set -e
        # chat-smoke.py's exit codes, counted rather than swallowed (#429).
        # 2 and 3 both mean the turn did not run, and a turn that did not run
        # is not a turn that worked.
        case "$smoke_status" in
          0) ok "the chat critical path ran end to end" ;;
          2) skip "chat smoke reported a missing precondition (exit 2) — read its own lines above" ;;
          3) skip "chat smoke is blocked by a filed platform gap (exit 3) — read its own lines above" ;;
          *) fail "chat smoke failed (exit ${smoke_status})" ;;
        esac
      fi
    fi

    # The count line, the floor and the verdict all live in
    # report_check_result, which the EXIT trap above runs. Read that line, not
    # the exit status alone: it separates "nothing failed" from "everything was
    # measured". The embedding path check reports its own assertions on its own
    # line above; these are this script's.
    exit 0
    ;;

  *)
    # Print the header block: every comment line down to the first line of
    # code. A hardcoded line range stops printing the last option the moment
    # the header grows, and nothing reports that.
    awk 'NR > 1 { if (substr($0, 1, 1) != "#") exit; print }' "$0"
    exit 1
    ;;
esac
