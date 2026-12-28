#!/usr/bin/env bash
# E2E stack wrapper (issue #60, unit V1).
# Usage:
#   ./scripts/e2e-stack.sh up       — bring up the full E2E stack (waits for healthy)
#   ./scripts/e2e-stack.sh seed     — provision oidc-mock users + DB rows
#   ./scripts/e2e-stack.sh down     — tear down the stack
#   ./scripts/e2e-stack.sh sealed-break-glass -- <playwright command>
#                                    — the sealed break-glass journey with the
#                                      identity provider stopped (compose only)
#   ./scripts/e2e-stack.sh saml -- <playwright command>
#                                    — the SAML journeys against the saml-idp
#                                      mock, elitea-main on secure cookies
#
# Podman/docker detection:
#   CI (GitHub Actions ubuntu-latest) has `docker compose` (v2 plugin).
#   Local dev on this machine uses podman compose (podman is installed, docker is not).
#   Override with: COMPOSE_BIN="docker compose" ./scripts/e2e-stack.sh up
#
# E2E_STACK=native runs the same stack without containers, on the self-hosted
# pool: every call on the running stack goes through lib/stack-backend.sh,
# which drives scripts/e2e/native-stack.mjs over deploy/native/
# e2e-standalone.mjs instead of compose (E2E_NATIVE_BIN names the built
# binaries). The default, E2E_STACK=compose, runs exactly the compose
# commands it always did.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"

# resolve_container_name() — see scripts/lib/container-lookup.sh for why the
# `cmd | grep -m1 A || cmd | grep -m1 B` idiom this replaces returned TWO
# names under `set -o pipefail` (#228).
# shellcheck source=lib/container-lookup.sh
. "$(dirname "$0")/lib/container-lookup.sh"
# shellcheck source=lib/compose-detect.sh
. "$(dirname "$0")/lib/compose-detect.sh"
# shellcheck source=lib/stack-backend.sh
. "$(dirname "$0")/lib/stack-backend.sh"
# test_guid, test_schema, test_default_project_query: the ids that the seed
# gives to what it creates (ADR-0068). The same formula is in
# lib/e2e-seed-prelude.sql (SQL) and lib/test-guids.mjs (the tests).
# shellcheck source=../../../deploy/scripts/lib/test-guids.sh
. "${REPO_ROOT}/deploy/scripts/lib/test-guids.sh"
# What every block of seed SQL starts with: pg_temp.e2e_guid(n) and the psql
# variables default_project, default_schema and schema_<n>.
SEED_PRELUDE="$(cd "$(dirname "$0")" && pwd)/lib/e2e-seed-prelude.sql"

# seed_psql <stack_psql arguments>: stack_psql with the prelude in front of the
# SQL that arrives on the standard input.
seed_psql() {
  { cat "$SEED_PRELUDE"; cat; } | stack_psql "$@"
}
# Standalone file: self-contained, no port conflicts with the centry dev stack.
# In CI set E2E_PORT=8080 (free on ubuntu-latest); locally defaults to 8082.
# -p elitea-e2e: explicit project name avoids clashing with the deploy- project.
#
# E2E_PROJECT overrides it so a second stack can run beside the first — set it
# together with E2E_PORT, E2E_PG_PORT and E2E_OIDC_PORT, all of
# which must differ. It is a variable rather than a constant because the
# container lookups below GREP for it: with a hardcoded name and a differently
# named stack running, those greps fell through to their "any container called
# postgres" fallback and the seed would have been applied to the other stack's
# database.
E2E_PROJECT="${E2E_PROJECT:-elitea-e2e}"
# shellcheck disable=SC2034 # read by lib/stack-backend.sh (compose mode)
COMPOSE_F="-p ${E2E_PROJECT} -f ${REPO_ROOT}/deploy/docker-compose.e2e-standalone.yml"

# The stack's signing secrets and vault master key (#2958). The compose file
# and the native table carry no literal value: every verb sees the same
# generated set, kept in deploy/.stack-secrets/<project>.env. A value already
# in the environment wins (deploy/scripts/standalone-stack.sh exports its own
# before it calls `seed` here).
# shellcheck source=../../../deploy/scripts/lib/stack-secrets.sh
. "${REPO_ROOT}/deploy/scripts/lib/stack-secrets.sh"
stack_secrets_load "$E2E_PROJECT"

# The IANA zone this seed computes its calendar-day boundaries in (issue #214).
#
# It must be the SAME zone playwright.config.ts pins the browser to, because a
# fixture anchored on the database's day and read through a filter computed from
# the browser's day only agree while the two zones do. `E2E_TIMEZONE` in
# playwright.config.ts reads this same variable and carries the full argument;
# the audit trail fixture below is what consumes it here.
#
# UTC by default on both sides, so CI and every existing local invocation keep
# the boundary they already had — but now by declaration, not by inheriting
# whatever the runner and the postgres session happened to be set to.
E2E_TZ="${E2E_TZ:-UTC}"

# ── backend: compose (binary detection) or native ────────────────────────────
stack_init

CMD="${1:-}"

case "$CMD" in
  up)
    # The facade → provider hop is mTLS with no plaintext fallback on either
    # side; the script is idempotent and keeps fresh material.
    echo "→ Generating the provider mTLS material…"
    DEEPWIKI_CERT_SANS="DNS:elitea-deepwiki,DNS:localhost,IP:127.0.0.1" \
      bash "${REPO_ROOT}/deploy/scripts/gen-deepwiki-certs.sh"
    # The second provider's server cert, off the same CA and the same client
    # certificate. Issued after DeepWiki's, so a CA this run created is already
    # in place and neither hop is signed by a root the other does not trust.
    INVENTORY_CERT_SANS="DNS:elitea-inventory,DNS:localhost,IP:127.0.0.1" \
      bash "${REPO_ROOT}/deploy/scripts/gen-inventory-certs.sh"
    # elitea-main's platform gRPC listener (#1359 U5), where the hosts store
    # their artifacts: its server certificate and the hosts' callback client
    # certificate, off the same CA.
    bash "${REPO_ROOT}/deploy/scripts/gen-platform-listener-certs.sh"
    echo "→ Bringing up E2E stack (${COMPOSE_BIN})…"
    # stack_up (lib/stack-backend.sh) waits for every healthcheck and, when a
    # service does not come up, prints the tail of each one that is not
    # running and healthy into the job log before it fails.
    if ! stack_up; then
      exit 1
    fi
    echo "→ Stack ready."
    ;;

  down)
    echo "→ Tearing down E2E stack…"
    stack_down
    ;;

  seed)
    echo "→ Seeding E2E users…"

    # Drop last run's audit fixture anchor BEFORE anything can fail (#214).
    # Journey 29 freezes its clock to the day named in this file. A seed that
    # dies halfway would otherwise leave yesterday's file in place, and the
    # journey would run against a day this stack no longer holds rows for — a
    # green-looking seed followed by an unreadable failure. Absent, the journey
    # says which command to run.
    rm -f "$(cd "$(dirname "$0")/.." && pwd)/.playwright-state/audit-fixture.json"
    # The same for the project the tests work in (rig.json, written below).
    RIG_DIR="${E2E_STATE_DIR:-$(cd "$(dirname "$0")/.." && pwd)/.playwright-state}"
    rm -f "${RIG_DIR}/rig.json"

    # ── 0. The database: migrations and the conversion to GUIDs ───────────────
    # `elitea-migrate upgrade` is the migrate job of every platform (ADR-0068,
    # Amendment 2). On an empty database it applies the legacy-era schema and
    # every migration and then converts in place, so a fresh install ends with
    # GUIDs for projects, chats, agents, versions, toolkits and skills, and a
    # tenant schema p_<32 hex digits> for each project. On a database that is
    # converted already it runs the ordinary migrations. It replaces what this
    # step did before: apply 001_initial.sql with psql, then the shared history.
    # The seed SQL below is written for that shape.
    #
    # The installation creates one project itself, "Default Project", with a
    # random GUID. The seed reads it from the mapping of the upgrade (project
    # number 1; the prelude puts it into the psql variable default_project) and
    # writes it to rig.json for the tests. It never looks for a name: the seed
    # makes projects of its own, and the public project (number 99) is one of them.
    MAIN_CONTAINER=$(stack_container elitea-main "${E2E_PROJECT}.*elitea-main")
    # Absence used to be silent (`if [ -n "$MAIN_CONTAINER" ]`), which is the
    # same failure the postgres lookup below refuses to accept: a seed that
    # cannot find the container cannot migrate, and every consequence of that
    # surfaces hours later as a 500 from a route naming a missing relation.
    if [ -z "$MAIN_CONTAINER" ]; then
      echo "ERROR: could not locate the elitea-main container. Is the stack up?" >&2
      echo "  Without it neither migration pass can run, and the tenant schemas" >&2
      echo "  keep the shape 001_initial.sql left them in." >&2
      exit 1
    fi

    # Both passes go through this, and a failure is PRINTED and FATAL.
    #
    # The shared pass used to end in `>/dev/null 2>&1 || true`. That is how the
    # tenant history came to be missing from this stack with nothing reporting
    # it, and it is what would hide a refusing `-all-tenants` preflight — the
    # one failure mode the ordering above exists to avoid, made invisible by
    # the way the call was written. A migration that does not run must say so.
    # The owner DSN, as elitea-main's DATABASE_OWNER_URL names it
    # (deploy/docker-compose.e2e-standalone.yml).
    E2E_OWNER_DATABASE_URL="postgres://elitea:elitea@postgres:5432/elitea?sslmode=disable"
    run_elitea_migrate() {
      local label="$1"
      shift
      local out
      local status=0
      # As the OWNER (issue 3488): elitea-main serves as the app role
      # `elitea_app`, which has no DDL right. ELITEA_APP_ROLE makes the run
      # grant it DML on what the run creates, and keeps the audit tables
      # append-only for it (shared 0374, 0381).
      out=$(stack_exec_main_env "$MAIN_CONTAINER" \
        "DATABASE_URL=${E2E_OWNER_DATABASE_URL}" "ELITEA_APP_ROLE=elitea_app" \
        -- /elitea-migrate "$@" 2>&1) || status=$?
      if [ "$status" -ne 0 ]; then
        echo "ERROR: elitea-migrate ${label} failed (exit ${status})." >&2
        echo "  command: /elitea-migrate $*" >&2
        printf '%s\n' "$out" >&2
        exit 1
      fi
    }

    echo "  → Running elitea-migrate upgrade (migrations and GUIDs; a fresh install is converted in place)…"
    # The admin DSN makes the small state database of the upgrade; the owner
    # role of this stack is a superuser. Nothing is stopped and no socket is
    # needed: the run is a fresh install, or the ordinary migrations.
    E2E_ADMIN_DATABASE_URL="postgres://elitea:elitea@postgres:5432/postgres?sslmode=disable"
    upgrade_out=""
    upgrade_status=0
    # ELITEA_AI_PROJECT_ID is cleared for this one command: elitea-main has the GUID of the
    # public project in it (the seed creates that project, number 99), and a fresh install
    # gives its first project the GUID of that setting. The personas' project and the
    # public project must be two projects.
    upgrade_out=$(stack_exec_main_env "$MAIN_CONTAINER" \
      "DATABASE_URL=${E2E_OWNER_DATABASE_URL}" "ELITEA_APP_ROLE=elitea_app" \
      "ELITEA_AI_PROJECT_ID=" \
      "ELITEA_UPGRADE_ADMIN_DATABASE_URL=${E2E_ADMIN_DATABASE_URL}" \
      -- /elitea-migrate upgrade 2>&1) || upgrade_status=$?
    if [ "$upgrade_status" -ne 0 ]; then
      echo "ERROR: elitea-migrate upgrade failed (exit ${upgrade_status})." >&2
      printf '%s\n' "$upgrade_out" >&2
      exit 1
    fi

    # Resolve postgres container name.
    # Project name is `${E2E_PROJECT}` so the container is <project>-postgres-1.
    # Fallback: probe by name pattern in case the compose tool normalises differently.
    POSTGRES_CONTAINER=$(stack_container postgres)
    if [ -z "$POSTGRES_CONTAINER" ]; then
      echo "ERROR: could not locate the postgres container. Is the stack up?" >&2
      exit 1
    fi

    # ── 1. Provision oidc-mock users via REST API ─────────────────────────
    # Must match the compose file's ${E2E_OIDC_PORT:-9400} — the seed talks to
    # the mock over the PUBLISHED port, so a stack brought up on a different one
    # would be seeded through a hole in the wall that is not there.
    OIDC_PORT="${E2E_OIDC_PORT:-9400}"
    OIDC_BASE="http://localhost:${OIDC_PORT}"

    # Wait for the mock to be reachable (up already handles healthcheck,
    # but the seed command may be called independently).
    for _ in $(seq 1 20); do
      if curl -sf "${OIDC_BASE}/.well-known/openid-configuration" >/dev/null 2>&1; then
        break
      fi
      sleep 1
    done

    # persona: member (normal project member)
    curl -sf -X PUT "${OIDC_BASE}/users/e2e-member@autotest.local" \
      -H "Content-Type: application/json" \
      -d '{"email":"e2e-member@autotest.local","name":"E2E Member"}' >/dev/null
    echo "  ✓ oidc-mock user: e2e-member@autotest.local"

    # persona: admin (needs admin role — journey 27/28)
    curl -sf -X PUT "${OIDC_BASE}/users/e2e-admin@autotest.local" \
      -H "Content-Type: application/json" \
      -d '{"email":"e2e-admin@autotest.local","name":"E2E Admin"}' >/dev/null
    echo "  ✓ oidc-mock user: e2e-admin@autotest.local"

    # persona: viewer (restricted project member — Bucket D, issue #940
    # D4/D6: `viewer`-role coverage for Project Context and the Secrets
    # CREATE-section gate needed a genuinely restricted persona, and this
    # harness had only member (editor) and admin.)
    curl -sf -X PUT "${OIDC_BASE}/users/e2e-viewer@autotest.local" \
      -H "Content-Type: application/json" \
      -d '{"email":"e2e-viewer@autotest.local","name":"E2E Viewer"}' >/dev/null
    echo "  ✓ oidc-mock user: e2e-viewer@autotest.local"

    # personas: one per built-in administration role (ADR-0059 R3.13a). Each
    # holds exactly that role and nothing else (the SQL block "built-in role
    # personas" below); auth.setup.ts signs each in once and saves a storage
    # state. The project administrator is `e2e-project-administrator`, not
    # `e2e-project-admin`: that address is the team-project admin of the admin
    # Projects fixture (journey 31), a project member this persona must not be.
    # The list is kept in step with that block, with
    # e2e/fixtures/adminPersonas.ts and with auth.setup.ts by
    # scripts/e2e-journey-shape.test.mjs ("ADR-0059 R3.13a").
    for persona in \
      'e2e-global-admin@autotest.local|E2E Global Admin' \
      'e2e-platform-admin@autotest.local|E2E Platform Admin' \
      'e2e-llm-manager@autotest.local|E2E LLM Manager' \
      'e2e-project-administrator@autotest.local|E2E Project Administrator' \
      'e2e-auditor@autotest.local|E2E Auditor' \
      'e2e-emergency@autotest.local|E2E Emergency'; do
      persona_email="${persona%%|*}"
      persona_name="${persona#*|}"
      curl -sf -X PUT "${OIDC_BASE}/users/${persona_email}" \
        -H "Content-Type: application/json" \
        -d "{\"email\":\"${persona_email}\",\"name\":\"${persona_name}\"}" >/dev/null
      echo "  ✓ oidc-mock user: ${persona_email}"
    done

    # ── 2. Insert matching DB rows ─────────────────────────────────────────
    # DB: elitea (local compose default), user: elitea, host: postgres.
    # Write SQL to a temp file — avoids bash 3.x heredoc-in-subshell limits.
    # The X placeholders must be the LAST characters of the template: BSD mktemp
    # (macOS) rejects anything after them, so `…-XXXXXX.sql` created a file
    # LITERALLY named `e2e-seed-XXXXXX.sql` on the first run and then failed
    # `mkstemp failed: File exists` on every run after it — with `set -e`, the
    # seed aborted before a single row was written while still printing its
    # oidc-mock successes. GNU mktemp accepts the suffix, so CI never saw it and
    # only a second local seed did.
    SEED_TMP="$(mktemp "${TMPDIR:-/tmp}/e2e-seed-XXXXXX")"
    trap 'rm -f "$SEED_TMP"' EXIT
    # Quoted delimiter: the SQL below contains backticks inside its comments
    # (`configuration.artifacts.artifacts.*` and friends). With an UNQUOTED
    # heredoc the shell ran those as command substitutions — every seed printed
    # `configuration.artifacts.artifacts.*: command not found` three times and
    # silently rewrote the comments in the SQL it then executed. Nothing in this
    # body is meant to expand: there is not a single `$` in it.
    cat "$SEED_PRELUDE" > "$SEED_TMP"
    cat >> "$SEED_TMP" <<'ENDSQL'
-- E2E seed (issue #60): member + admin personas.
-- Idempotent via ON CONFLICT DO NOTHING.

-- FIRST statement, deliberately: it is the only one that reads `:'e2e_tz'`
-- besides the audit trail fixture ~900 lines below, and an unknown zone name
-- must stop the seed here rather than after everything else has landed.
-- Postgres answers `invalid value for parameter "TimeZone"` and ON_ERROR_STOP=1
-- halts. It also prints the wall clock the fixtures will be anchored against,
-- which is the one number a "why is journey 29 empty" investigation wants.
\echo '  → audit fixture day boundary:'
SELECT :'e2e_tz' AS e2e_tz, now() AT TIME ZONE :'e2e_tz' AS seed_local_now;

-- Ensure suspended column exists (001_initial.sql predates this column).
ALTER TABLE auth_core__user ADD COLUMN IF NOT EXISTS suspended BOOLEAN NOT NULL DEFAULT false;

-- member persona
INSERT INTO auth_core__user (email, name)
VALUES ('e2e-member@autotest.local', 'E2E Member')
ON CONFLICT (email) DO NOTHING;

INSERT INTO auth_core__user_role (user_id, role_id)
SELECT u.id, r.id
FROM auth_core__user u
JOIN auth_core__role r ON r.name = 'admin'
WHERE u.email = 'e2e-member@autotest.local'
  AND r.mode = 'default'
ON CONFLICT (user_id, role_id) DO NOTHING;

-- admin persona
INSERT INTO auth_core__user (email, name)
VALUES ('e2e-admin@autotest.local', 'E2E Admin')
ON CONFLICT (email) DO NOTHING;

INSERT INTO auth_core__user_role (user_id, role_id)
SELECT u.id, r.id
FROM auth_core__user u
JOIN auth_core__role r ON r.name = 'admin'
WHERE u.email = 'e2e-admin@autotest.local'
  AND r.mode = 'default'
ON CONFLICT (user_id, role_id) DO NOTHING;

-- viewer persona (issue #940 D4/D6). DELIBERATELY no `auth_core__user_role`
-- row: member and admin both hold the CENTRAL 'admin' role (mode='default'),
-- which is what makes their OWN personal projects (no per-project override
-- rows) resolve broad default-mode permissions. Granting the same to viewer
-- would not by itself break the project-1 assertions below (project 1's
-- per-project rows always win there), but this persona exists to be the
-- least-privileged one the rig has, so it gets nothing beyond what signing in
-- and holding project 1's `viewer` role produce on their own.
INSERT INTO auth_core__user (email, name)
VALUES ('e2e-viewer@autotest.local', 'E2E Viewer')
ON CONFLICT (email) DO NOTHING;

-- ── suspension fixtures (issue #519) ─────────────────────────────────────
-- Journey 28 suspends a user, reloads, and unsuspends it. It used to do that
-- to the MEMBER PERSONA, which is the identity ~110 of the 125 journeys
-- authenticate as. A suspended principal is refused by
-- `authsvc.PrincipalValidator` (`GetActiveUserPrincipalByID` filters on
-- `suspended = false`), so for the whole window every concurrent request of
-- every other journey answered 401 "authenticated principal is inactive".
-- `fullyParallel` is on, so that window overlapped a different set of tests
-- on every run — which is exactly the "same code, different failures" report
-- of issue #519. Measured in this repository: journey 33, in the same file,
-- reads the user listing as the member and asserts 403; it received 401.
--
-- These rows exist so journey 28 can suspend a user that NOTHING signs in as.
-- Every assertion of that journey is unchanged; only its subject moves.
--
-- ONE ROW PER BROWSER PROJECT, for the reason `admin.features.spec.ts`
-- documents for its Help Center card: chromium and webkit run the same file
-- against the same rows when the suite is run locally with both projects, and
-- one shared row would have each engine observing the other's window.
--
-- They hold no role and belong to no project: journey 28 needs a row in
-- `auth_core__user` that the admin listing shows, and nothing else. A plain
-- `@autotest.local` address is a PLATFORM user for `systemUserPredicate`
-- (services/elitea-main/internal/api/v2/admin/users.go), so both appear on the
-- tab the journey opens.
INSERT INTO auth_core__user (email, name)
VALUES
    ('e2e-suspend-chromium@autotest.local', 'E2E Suspend Fixture chromium'),
    ('e2e-suspend-webkit@autotest.local', 'E2E Suspend Fixture webkit'),
    -- The administration MCP conformance client suspends and reactivates this one
    -- through a plan (conformance/adminmcp, the dangerous plan of every role).
    ('e2e-suspend-mcp@autotest.local', 'E2E Suspend Fixture mcp')
ON CONFLICT (email) DO NOTHING;

-- Re-run safety: a run that was killed between the suspend and the unsuspend
-- leaves the fixture suspended, and journey 28 asserts it STARTS from Active.
-- The seed is the only place that can put it back without weakening that
-- precondition into "suspend it if it is not suspended already".
UPDATE auth_core__user
SET suspended = false
WHERE email IN (
    'e2e-suspend-chromium@autotest.local',
    'e2e-suspend-webkit@autotest.local',
    'e2e-suspend-mcp@autotest.local'
);

-- ── administration role fixtures (ADR-0059 R0.8c, R0.16) ─────────────────
-- admin.users-roles.spec.ts gives one of the first two a set of roles from
-- the Users page, one row per browser project for the reason the suspension
-- fixtures above give. admin.llm-manager-nav.spec.ts gives one of the other
-- two the llm_manager role and signs in as it in a context of its own (the mock takes
-- any subject; auth.setup.ts never signs it in, so no other journey holds its
-- session). Each journey sets the roles it needs
-- and takes them back, so the seed gives none.
INSERT INTO auth_core__user (email, name)
VALUES
    ('e2e-roles-chromium@autotest.local', 'E2E Roles Fixture chromium'),
    ('e2e-roles-webkit@autotest.local', 'E2E Roles Fixture webkit'),
    ('e2e-llm-manager-chromium@autotest.local', 'E2E LLM Manager chromium'),
    ('e2e-llm-manager-webkit@autotest.local', 'E2E LLM Manager webkit')
ON CONFLICT (email) DO NOTHING;

-- ── recent sign-in fixtures (ADR-0059 R4.1, issue 2547) ──────────────────
-- critical-action-reauth.spec.ts gives one of these a role from the Users
-- page through the sign-in round trip of a critical action, one row per
-- browser project. It takes the role back, so the seed gives none.
INSERT INTO auth_core__user (email, name)
VALUES
    ('e2e-reauth-chromium@autotest.local', 'E2E Recent Sign-in chromium'),
    ('e2e-reauth-webkit@autotest.local', 'E2E Recent Sign-in webkit')
ON CONFLICT (email) DO NOTHING;

-- ── administration-mode RBAC (unit A14) ──────────────────────────────────
-- The ROLES are not created here any more. When A14 wrote this block,
-- 001_initial.sql seeded `default`-mode roles only, so no persona held a single
-- administration-mode permission and every admin-panel WRITE answered 403 for
-- everyone — while the user listing, then ungated, made the page LOOK fine.
-- Creating the roles here fixed this stack and left every other deployment
-- broken, which is why A14 could not gate the READS.
--
-- That is fixed at the source now: 001_initial.sql seeds the four
-- administration roles and their legacy-parity grants on a fresh database, and
-- migrations/shared/0060_admin_central_rbac.sql back-fills databases that
-- predate it. Both run before this seed (see `up`), so the roles already exist
-- by the time this file runs, and the assertions at the end of `seed` check
-- what those migrations produced.
--
-- The grants below stay, and are deliberately a SUPERSET of what the migrations
-- seed. The migrations seed the legacy-parity baseline for the routes the
-- server gates; this list is what the JOURNEYS need the admin persona to hold,
-- which includes permissions no migration grants to `admin` (the audit, secrets
-- and project-member ones below) and one it grants only to `super_admin`. Every
-- statement is ON CONFLICT DO NOTHING, so the overlap is inert.
--
-- Since ADR-0059 `admin` is a built-in role with a declared set, and this
-- block may only repeat names of that set: the platform-admin persona holds
-- `admin` alone and must resolve exactly what a deployment's `admin` does
-- (e2e_seed_grant_parity_test.go fails on a name outside the set). The two
-- names the journeys need beyond it live on the custom role
-- `e2e_admin_extras` below, which only the admin persona holds.
--
-- The rows below are what the SERVER resolves per request, and they are the
-- only thing that authorises anything; the console shows what the capability
-- document derives from them.
INSERT INTO auth_core__role_permission (role_id, permission)
SELECT r.id, p.permission
FROM auth_core__role r
CROSS JOIN (VALUES
    ('admin.auth.users'),
    -- Unit A14, Audit Trail: all four `/elitea_core/audit*` READS are gated on
    -- this, matching the legacy originals. Unlike the user LISTING, the audit
    -- listing is gated rather than open — an audit row names the user, the
    -- project and the action taken, so the listing itself is the sensitive
    -- part. Without this row the page renders with four 403s.
    ('models.admin.audit_trail.view'),
    -- Unit A14, Roles: the permission matrix. The READ is gated too — it is the
    -- deployment's authorisation model, and which role holds which privilege is
    -- itself sensitive — so without these two rows the page renders 403 and the
    -- journey cannot tell that apart from an unwired route.
    ('configuration.roles.permissions.view'),
    ('configuration.roles.permissions.edit'),
    -- Unit A14, Projects. The listing is gated for the same reason the audit
    -- listing is: a project row names the project, its owner and its admins
    -- across every tenant. `.edit` gates the suspend write.
    ('projects.projects.projects.view'),
    ('projects.projects.projects.edit'),
    -- The admin Projects page's member dialog posts to
    -- `/console/users/console/{projectID}`, whose administration-mode
    -- routes resolve these two CENTRALLY — a global administrator is not a
    -- member of the project they are acting on, so the default-mode grant
    -- above cannot authorise them.
    ('configuration.users.users.create'),
    ('configuration.users.users.edit'),
    -- Unit A14, Secrets: the GLOBAL vault. `.view` gates BOTH reads (the
    -- listing and the single-value reveal), matching the legacy AdminAPI, and
    -- it is a different grant from `.list` — the admin SPA's sidebar has always
    -- gated the page on `.list` while the server checks `.view`, and on the
    -- reference deployment the administration-mode `editor` role holds the
    -- first and not the second. Both are granted (`.list` on e2e_admin_extras
    -- below) so journey 32 exercises the working path; the refusal path is
    -- covered by the Go integration tests, which can withhold either.
    ('configuration.secrets.secret.view'),
    ('configuration.secrets.secret.create'),
    ('configuration.secrets.secret.edit'),
    ('configuration.secrets.secret.delete'),
    -- Unit A14, Schedules & Tasks. The READ is gated because the listing names
    -- every internal RPC the platform invokes on a timer, which is
    -- reconnaissance on its own; `.edit` gates the switch that enables and
    -- disables those platform jobs.
    ('configuration.scheduling.schedules.view'),
    ('configuration.scheduling.schedules.edit'),
    -- Unit A14, App Requests. The queue lists every tenant's access requests,
    -- each naming a user, a project and what they asked for, so the listing
    -- itself is the sensitive part; `.edit` gates the approve/reject decision,
    -- which notifies the requester. Before this unit the queue route was
    -- mounted UNGATED on a stub returning a fixed empty page, and the decision
    -- had no route at all.
    ('admin.moderation'),
    ('admin.moderation.edit'),
    -- Unit A14, Configuration. The legacy runtime declared ONE permission for
    -- every handler in that set, which ADR-0059 R4.7 removed: the narrow names
    -- that replaced it open the schemas, values, suggestions, restart,
    -- maintenance and the runtime_* endpoints. Without these rows the page
    -- renders a 403 for the section list, which a journey must be able to tell
    -- apart from an unwired route.
    ('platform.config.view'),
    ('platform.config.manage'),
    ('platform.email.manage'),
    ('platform.maintenance.manage'),
    ('platform.operations.view'),
    ('platform.operations.manage'),
    ('mcp.catalogue.manage'),
    ('identity.sso.view'),
    ('identity.sso.settings.manage'),
    ('entitlements.export.manage'),
    ('agents.governance.view'),
    ('agents.governance.manage'),
    ('llm.catalogue.view'),
    ('llm.catalogue.manage'),
    ('llm.policy.view'),
    ('llm.policy.manage'),
    ('llm.guardrails.manage'),
    ('llm.usage.view'),
    ('llm.alerts.manage'),
    -- Unit A14, Service Descriptors. Both routes answer 501 — this platform has
    -- no provider hub — and the gate runs BEFORE the refusal, so without these
    -- rows the page would render a 403 and the journey could not tell "the
    -- deployment declines to serve this, and says why" from "the admin persona
    -- lost a permission". `runtime.airun.serviceproviders` gates the listing
    -- (elitea_core/api/v2/admin.py) and `provider_hub.descriptor.register` the
    -- two registration verbs (elitea_core/api/v2/register_descriptor.py).
    ('runtime.airun.serviceproviders'),
    ('provider_hub.descriptor.register'),
    -- ADR-0023 S3, migration 0109. Activation is gated SEPARATELY from
    -- registration — every facade registrar files a registration at boot, so
    -- `.register` is handed out freely, while `.activate` is the switch that
    -- lets agents call the provider. The migration grants it to this same
    -- administration `admin` role; the row is repeated here for the reason the
    -- whole block exists, which the header above states: this seed supplies
    -- permissions directly and SUPPRESSES the central default-mode fallback, so
    -- a string missing from here is a 403 on a stack the migration would have
    -- covered. The Activate control is on the Service Descriptors page and
    -- DWIKI-013c drives it; without this row the journey would fail on a
    -- permission rather than on the behaviour it measures.
    ('provider_hub.descriptor.activate')
) AS p(permission)
WHERE r.name = 'admin' AND r.mode = 'administration'
ON CONFLICT (role_id, permission) DO NOTHING;

-- ── the admin persona's two extra names (ADR-0059 R3.13a) ───────────────
-- `admin.auth.users.super_admin` is the deliberate divergence: the legacy
-- runtime and the migrations both make it super_admin-only, and the admin
-- persona holds it so the journeys can exercise the role-assignment path (the
-- escalation guard it gates is covered by the Go integration tests, which can
-- revoke it). `configuration.secrets.secret.list` is the Secrets name above.
-- Both were granted to the built-in `admin` role itself until the built-in
-- role personas below needed `admin` to be exactly its declared set; they
-- moved to this custom role, which the admin persona holds beside `admin`, so
-- what that persona resolves is unchanged. The DELETE takes them back off
-- `admin` on a database an earlier seed wrote.
INSERT INTO auth_core__role (name, mode) VALUES ('e2e_admin_extras', 'administration')
ON CONFLICT (name, mode) DO NOTHING;

INSERT INTO auth_core__role_permission (role_id, permission)
SELECT r.id, p.permission
FROM auth_core__role r
CROSS JOIN (VALUES
    ('admin.auth.users.super_admin'),
    ('configuration.secrets.secret.list')
) AS p(permission)
WHERE r.name = 'e2e_admin_extras' AND r.mode = 'administration'
ON CONFLICT (role_id, permission) DO NOTHING;

DELETE FROM auth_core__role_permission grant_row
USING auth_core__role r
WHERE r.id = grant_row.role_id
  AND r.name = 'admin' AND r.mode = 'administration'
  AND grant_row.permission IN ('admin.auth.users.super_admin', 'configuration.secrets.secret.list');

INSERT INTO auth_core__user_role (user_id, role_id)
SELECT u.id, r.id
FROM auth_core__user u
JOIN auth_core__role r ON r.name = 'e2e_admin_extras' AND r.mode = 'administration'
WHERE u.email = 'e2e-admin@autotest.local'
ON CONFLICT (user_id, role_id) DO NOTHING;

-- ── built-in role personas (ADR-0059 R3.13a) ─────────────────────────────
-- One user per built-in administration role with a declared set, each
-- holding exactly that role: no other administration role, no default-mode
-- role and no project membership (signing in provisions a personal project,
-- and that is all). The persona journeys of the console (R3.4b, R3.5b,
-- R3.10b, R3.13b) sign in as them through the storage states auth.setup.ts
-- saves. The existing admin persona keeps its own roles and meaning.
--
-- Roles are found by NAME, after the migrations ran: shared 0263 creates the
-- four narrow roles and records all six as built-in. A missing one stops the
-- seed here (ON_ERROR_STOP) rather than seeding a persona that holds nothing,
-- which every persona journey would then read as a refusal.
--
-- e2e_seed_grant_parity_test.go reads the VALUES list below; keep one row per
-- line.
CREATE TEMP TABLE IF NOT EXISTS e2e_admin_personas (email text PRIMARY KEY, name text NOT NULL, role text NOT NULL);
TRUNCATE e2e_admin_personas;
INSERT INTO e2e_admin_personas (email, name, role) VALUES
    ('e2e-global-admin@autotest.local', 'E2E Global Admin', 'super_admin'),
    ('e2e-platform-admin@autotest.local', 'E2E Platform Admin', 'admin'),
    ('e2e-llm-manager@autotest.local', 'E2E LLM Manager', 'llm_manager'),
    ('e2e-project-administrator@autotest.local', 'E2E Project Administrator', 'project_administrator'),
    ('e2e-auditor@autotest.local', 'E2E Auditor', 'security_auditor'),
    ('e2e-emergency@autotest.local', 'E2E Emergency', 'emergency_access');

DO $personas$
DECLARE
    missing text;
BEGIN
    SELECT string_agg(persona.role, ', ' ORDER BY persona.role) INTO missing
    FROM e2e_admin_personas persona
    WHERE NOT EXISTS (
        SELECT 1
        FROM auth_core__role r
        JOIN elitea_auth.admin_role_seeds seed ON seed.role_id = r.id
        WHERE r.name = persona.role AND r.mode = 'administration'
    );
    IF missing IS NOT NULL THEN
        RAISE EXCEPTION 'built-in administration role(s) missing or not recorded as built-in: %. '
            'The persona seed runs after the migrations; shared 0263 creates them.', missing;
    END IF;
END
$personas$;

INSERT INTO auth_core__user (email, name)
SELECT email, name FROM e2e_admin_personas
ON CONFLICT (email) DO NOTHING;

-- Exactly one role: take back any other role a journey or an earlier run left
-- on a persona, in every mode, and any project membership.
DELETE FROM auth_core__user_role assignment
USING auth_core__user u, e2e_admin_personas persona, auth_core__role r
WHERE assignment.user_id = u.id AND u.email = persona.email
  AND r.id = assignment.role_id
  AND NOT (r.name = persona.role AND r.mode = 'administration');

DELETE FROM auth_core__project_user_role membership
USING auth_core__user u, e2e_admin_personas persona, centry.project project
WHERE membership.user_id = u.id AND u.email = persona.email
  AND project.id = membership.project_id
  AND project.name <> 'project_user_' || u.id;

INSERT INTO auth_core__user_role (user_id, role_id)
SELECT u.id, r.id
FROM e2e_admin_personas persona
JOIN auth_core__user u ON u.email = persona.email
JOIN auth_core__role r ON r.name = persona.role AND r.mode = 'administration'
ON CONFLICT (user_id, role_id) DO NOTHING;

UPDATE auth_core__user SET suspended = false
WHERE email IN (SELECT email FROM e2e_admin_personas);

-- Schedules (#1369): one routine per browser project, for the journey to read,
-- switch and re-time.
--
-- `elitea_runtime.platform_routines` is the registry the owning processes
-- register into when they start. These rows are owned by `scheduler`, and the
-- E2E stack runs no elitea-scheduler (compose has no such service), so nothing
-- ever executes them. ONE ROW PER BROWSER PROJECT: `fullyParallel` is on and
-- chromium and webkit run the same spec at the same time, so a shared row would
-- have one engine's toggle land between the other's write and its re-read.
-- The upsert resets what a previous, interrupted run left behind.
INSERT INTO elitea_runtime.platform_routines
    (id, owner, description, default_schedule, min_interval_seconds, schedule_override, enabled)
VALUES
    ('e2e.schedule.probe.chromium', 'scheduler', 'End-to-end probe routine (never runs).', '24h', 60, NULL, true),
    ('e2e.schedule.probe.webkit',   'scheduler', 'End-to-end probe routine (never runs).', '24h', 60, NULL, true)
ON CONFLICT (id) DO UPDATE
SET schedule_override = NULL, enabled = true, last_run_at = NULL, last_outcome = NULL, next_run_at = NULL;

-- Unit A14, App Requests: one PENDING access request per browser project, for
-- the journey to read and decide.
--
-- ONE ROW PER BROWSER PROJECT, for the same reason the schedule probe above is
-- partitioned: `fullyParallel` is on and chromium and webkit run the same spec
-- concurrently, while `describe.configure({ mode: 'serial' })` orders tests
-- only WITHIN a project. A single shared row would have one engine's approval
-- landing between the other's "assert pending" and its own decision.
--
-- Authored by the MEMBER persona, not the admin one: an operator answering
-- their own request would not exercise the join that resolves the requester's
-- address, and that column is the whole point of the queue.
-- Remove what earlier runs left behind (issue #544).
--
-- Journey 34 files a run-unique row per decision it proves
-- (`e2e_app_request_probe_<engine>_<action>_<run>`), and NOTHING can remove
-- one: `moderation_status` has a POST, a GET and a decision PUT, and no DELETE
-- at any mode. So the table grows by three rows per browser project per run on
-- a stack that is not re-created. Measured: 20 runs left 111 rows, and the
-- UPDATE below then returned every one of them to `pending`, which fills the
-- operator's Pending tab with a hundred dead probes.
--
-- The two SEEDED rows are named exactly and kept: they are the read-only rows
-- journeys 34 and 34c assert against.
DELETE FROM centry.moderation_state
WHERE entity_id LIKE 'e2e_app_request_probe%'
  AND entity_id NOT IN ('e2e_app_request_probe_chromium', 'e2e_app_request_probe_webkit');

INSERT INTO centry.moderation_state
    (user_id, project_id, issue_type, entity_id, description, status, created_at)
SELECT u.id, :'default_project'::uuid, p.label, p.entity, 'E2E probe: please enable this catalogue entry.', 'pending',
       now() - p.age -- a time each: the queue is ordered by time, and a tie would fall to a random id
FROM auth_core__user u
CROSS JOIN (VALUES
    ('E2E Probe chromium', 'e2e_app_request_probe_chromium', interval '1 minute'),
    ('E2E Probe webkit',   'e2e_app_request_probe_webkit',   interval '0')
) AS p(label, entity, age)
WHERE u.email = 'e2e-member@autotest.local'
  AND NOT EXISTS (
      SELECT 1 FROM centry.moderation_state existing WHERE existing.entity_id = p.entity
  );

-- Idempotent re-seed: each journey approves or rejects its row, so a second run
-- would start from a decided one and the first assertion is that it is pending.
UPDATE centry.moderation_state
SET status = 'pending', rejection_comment = NULL
WHERE entity_id LIKE 'e2e_app_request_probe_%';
-- Unit A14, Configuration: the resources section starts from its SCHEMA
-- DEFAULTS, so the journeys assert against a known baseline and can prove the
-- value they write was not already there.
--
-- ONE CARD PER BROWSER PROJECT rather than one row: `fullyParallel` is on and
-- chromium and webkit run the same spec concurrently against a single,
-- platform-wide configuration table. `describe.configure({ mode: 'serial' })`
-- orders tests within a project and does nothing across them, so both engines
-- editing `resources_documentation_*` would race. chromium owns the
-- Documentation card and webkit owns Tutorials (see admin.features.spec.ts,
-- journey 36g — the section moved to Console > Features with unit A14).
DELETE FROM centry.platform_config
WHERE section = 'resources'
  AND (key LIKE 'resources_documentation_%' OR key LIKE 'resources_tutorials_%');

-- The Features page's three LIVE flag sections start unconfigured, so the
-- schema defaults are the baseline the journey asserts against.
--
-- This matters more than clearing a text field: `mcp_enabled` left `false` by an
-- interrupted run would 403 every MCP route for the whole stack, and
-- `is_publish_blocked` left `true` would refuse every publish, and
-- `vite_voice_features_enabled` left `false` would hide the chat voice button
-- for every user -- all three silently, as platform-wide behaviour changes that
-- look like a different bug in whichever journey trips over them next. Journey 36 restores its
-- own rows in a `finally`; this is the second line of defence for the run that
-- was killed before the `finally` ran.
DELETE FROM centry.platform_config
WHERE section IN ('mcp_configuration', 'agent_publishing', 'voice_features');

-- Agentic administration is on in this stack (ADR-0064 M0.3): the consent
-- journey (admin.agent-consent.spec.ts) needs the endpoint, and turning it off
-- ends every agent session, so two browser projects cannot toggle it. Writes are
-- on for the plan page journey (admin.agent-plan-page.spec.ts). Personal data
-- is open to a client too, so the conformance client (conformance/adminmcp)
-- reads the views of people, projects and audit rows as every built-in role.
-- The plan and apply limits are at their ceilings: the write journeys of that
-- client plan and apply in a few minutes what a person does in an hour.
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('agentic_administration', 'enabled', 'true'::jsonb, now() AT TIME ZONE 'UTC'),
       ('agentic_administration', 'writes_enabled', 'true'::jsonb, now() AT TIME ZONE 'UTC'),
       ('agentic_administration', 'personal_data_external', 'true'::jsonb, now() AT TIME ZONE 'UTC'),
       ('agentic_administration', 'rate_limit_plans_per_hour', '120'::jsonb, now() AT TIME ZONE 'UTC'),
       ('agentic_administration', 'rate_limit_applies_per_hour', '40'::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at;

-- A permission that exists ONLY in the database, granted to the administration
-- `viewer` role. The Roles matrix derives its rows from the recorded grants
-- rather than from any compiled-in list, so this string appearing on the page
-- is proof the matrix is the deployment's own — it is in no bundle, and the
-- journey toggles it on `editor` to exercise the write end to end.
INSERT INTO auth_core__role_permission (role_id, permission)
SELECT r.id, 'e2e.roles.probe'
FROM auth_core__role r
WHERE r.name = 'viewer' AND r.mode = 'administration'
ON CONFLICT (role_id, permission) DO NOTHING;

-- …and it must NOT already be on `editor` or on `e2e_custom`: journey 30
-- asserts it is absent from `editor`, and 30b grants it to `e2e_custom`,
-- re-reads, then revokes it again so the run is repeatable.
--
-- 30b writes a CUSTOM role, not `editor`: `editor` is a built-in role since
-- shared 0263 (ADR-0059 R0.7), and the roles API refuses to edit the set of a
-- built-in role. `e2e_custom` has no seed row, so it is an ordinary custom
-- role.
INSERT INTO auth_core__role (name, mode) VALUES ('e2e_custom', 'administration')
ON CONFLICT (name, mode) DO NOTHING;

DELETE FROM auth_core__role_permission grant_row
USING auth_core__role r
WHERE r.id = grant_row.role_id
  AND r.name IN ('editor', 'e2e_custom') AND r.mode = 'administration'
  AND grant_row.permission = 'e2e.roles.probe';

-- Only the ADMIN persona gets it. The member persona deliberately does not, so
-- the difference between the two is a real server-side authorisation
-- difference and not a UI-visibility one — and since A14 that difference is
-- visible on the LISTING too, not just on the writes: `GET
-- /console/auth_users/console` is gated on `admin.auth.users`, so the
-- member persona is refused the global user list outright.
INSERT INTO auth_core__user_role (user_id, role_id)
SELECT u.id, r.id
FROM auth_core__user u
JOIN auth_core__role r ON r.name = 'admin' AND r.mode = 'administration'
WHERE u.email = 'e2e-admin@autotest.local'
ON CONFLICT (user_id, role_id) DO NOTHING;

-- Project-scoped roles for project 1 (Default Project).
-- ListCurrentUserProjects JOINs on auth_core__project_user_role so users
-- see "No projects" until they have at least one row here.
INSERT INTO auth_core__project_role (project_id, name)
VALUES (:'default_project'::uuid, 'admin'), (:'default_project'::uuid, 'editor'), (:'default_project'::uuid, 'viewer')
ON CONFLICT (project_id, name) DO NOTHING;

-- Grant a comprehensive permission set to all three project roles.
-- The RBAC resolver checks auth_core__project_role_permission first;
-- without these rows the permission list comes back empty.
-- Permissions needed by E2E tests:
--   projects.*                     → project list endpoint auth + project switcher
--   models.applications.*          → agents/pipelines/skills create+list nav
--   models.applications.tools.*    → toolkits/mcps/applications create+list nav
--   models.chat.*                  → chat create + conversation list
--   configuration.*                → credentials/secrets/users/settings nav
--   configurations.configuration.* → model-configuration page
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT :'default_project'::uuid, r.id, p.permission
FROM auth_core__project_role r
CROSS JOIN (VALUES
    ('projects.projects.project.view'),
    ('projects.projects.project.edit'),
    ('projects.projects.project.create'),
    ('projects.projects.project.delete'),
    ('models.applications.public_applications.list'),
    ('models.applications.applications.create'),
    ('models.applications.application.update'),
    ('models.applications.application.delete'),
    ('models.applications.publish.post'),
    ('models.applications.export_import.export'),
    ('models.applications.fork.post'),
    ('models.applications.tools.list'),
    ('models.applications.tools.create'),
    ('models.applications.tool.update'),
    ('models.applications.tool.delete'),
    ('models.applications.tool.details'),
    ('models.applications.tool.patch'),
    -- ADR-0029 decision 5b: the desktop's remote toolkit call (shared 0156).
    ('models.applications.tool.execute'),
    ('models.applications.tools.export'),
    -- ADR-0050 decision 1b (#1608): reading an agent's memory (shared 0229
    -- grants it to all three roles centrally; project 1's per-project rows
    -- suppress that fallback). The manage strings are admin-only, below.
    ('models.applications.memory.list'),
    -- ADR-0050 decision 8 (issue 1620): reading the project's saved teams
    -- (shared 0233 grants it to all three roles centrally). The writes are
    -- admin and editor only, below.
    ('models.teams.list'),
    -- #6885: the MCP OAuth and DCR proxies (`mcp_oauth_proxy`,
    -- `mcp_dcr_proxy`) are gated on the agent RUN permission, which shared
    -- 0105 grants to all three roles centrally. Project 1 carries per-project
    -- rows, which suppress that central fallback, so it is listed here too.
    -- Absent, every persona gets 403 from the gate before the handler's own
    -- "MCP exposure is disabled" answer (admin.features journey).
    ('models.applications.predict.post'),
    -- `.details` is the LIST permission for the indexes rail
    -- (`internal/api/v2/indexing/index_meta.go:18`) and a DIFFERENT string
    -- from `.edit`. Project 1 carries per-project rows, so the central
    -- default-mode fallback that shared/0066 grants is suppressed here and the
    -- string has to be listed explicitly; without it the rail 403s while the
    -- Indexes tab still renders, which reads as a hung fetch — measured.
    ('models.applications.index_meta.details'),
    ('models.applications.index_meta.edit'),
    ('models.chat.conversations.list'),
    ('models.chat.conversations.create'),
    ('models.chat.folders.get'),
    ('models.chat.folders.create'),
    ('models.chat.folders.update'),
    ('models.chat.folders.delete'),
    -- Starting an agent turn. `agentexecution/route.go:32` requires
    -- `models.chat.messages.create` and the regenerate route its sibling;
    -- without them a seeded stack answers 403 to the first message ever sent,
    -- which is a seed gap that reads exactly like a broken chat backend.
    ('models.chat.messages.create'),
    ('models.chat.conversations.regenerate'),
    ('models.project_context.view'),
    ('models.project_context.edit'),
    ('configuration.users.users.view'),
    ('configuration.users.users.edit'),
    ('configuration.users.users.create'),
    ('configuration.users.users.delete'),
    ('configuration.secrets.secret.view'),
    ('configuration.secrets.secret.list'),
    ('configuration.secrets.secret.edit'),
    ('configuration.secrets.secret.create'),
    ('configuration.secrets.secret.delete'),
    -- The project secrets routes are gated in-package on the permission each
    -- legacy `ProjectAPI` method declares (internal/api/v2/secrets/handler.go).
    -- `.unsecret` gates the two routes that return a secret VALUE in plaintext
    -- — the mode-ful GET and the mode-less one elitea-sdk's `unsecret()` calls
    -- — and `.hide` gates POST /secrets/hide/…, which the Secrets page's row
    -- menu invokes. Neither was in this list, because until the gate landed
    -- neither route checked anything; absent, they 403.
    ('configuration.secrets.secret.unsecret'),
    ('configuration.secrets.secret.hide'),
    -- mountArtifactRoutes (services/elitea-main/internal/api/router.go:255-262)
    -- gates EVERY artifact route — buckets included — on the four
    -- `configuration.artifacts.artifacts.*` strings. `edit` (PATCH: retention,
    -- pin) and `delete` (DELETE, :batchDelete) were missing here, so every
    -- destructive artifact route 403'd and the specs could not clean up after
    -- themselves. The `buckets.*` pair mirrors the legacy permission catalogue;
    -- the Go router does not read it.
    ('configuration.artifacts.artifacts.create'),
    ('configuration.artifacts.artifacts.view'),
    ('configuration.artifacts.artifacts.edit'),
    ('configuration.artifacts.artifacts.delete'),
    ('configuration.artifacts.buckets.create'),
    ('configuration.artifacts.buckets.view'),
    ('configuration.artifacts.buckets.edit'),
    ('configuration.artifacts.buckets.delete'),
    -- The per-bucket ACCESS LIST routes (`/api/v2/artifacts/bucket_permissions/
    -- {projectID}`) are gated on the two strings the artifacts plugin declares
    -- for them, which are DISTINCT from the four above: the legacy runtime
    -- keeps the access map inside an `s3_api_credentials` row, so it gates it
    -- on that resource. Shared migration 0118 grants both centrally; project 1
    -- carries per-project rows, which SUPPRESS that central fallback, so they
    -- have to be listed here as well or the "Manage access" dialog 403s.
    ('configuration.artifacts.s3_credentials.view'),
    ('configuration.artifacts.s3_credentials.edit'),
    -- #496 gated the whole /api/v2/configurations mount, which until then
    -- applied no permission of any kind. Project 1 carries per-project rows,
    -- so the central default-mode fallback shared/0072 seeds is SUPPRESSED
    -- here and every string has to be listed explicitly.
    --
    -- Only `update` and `delete` were listed, and both were inert: the routes
    -- they name checked nothing. The three below are what the browser actually
    -- calls, and each one 403s without its row:
    --
    --   `configurations.configurationS.list` — the plural is the route's, not
    --   a typo. It gates the credential LIST the AI-configuration page reads,
    --   the model catalogue `GET /configurations/models/{id}` the chat picker
    --   and the tokens page read, `GET /configurations/types/{id}`, and
    --   `GET /configurations/tts_voices/{id}`.
    --   `configurations.configuration.details` — the singular is a DIFFERENT
    --   permission (one credential's row). useFormSeeding reads it to fill the
    --   edit dialog.
    --   `configurations.configuration.create` — the credential save, and the
    --   pre-save "Test connection" probe beside it.
    ('configurations.configurations.list'),
    ('configurations.configuration.details'),
    ('configurations.configuration.create'),
    ('configurations.configuration.update'),
    ('configurations.configuration.delete'),
    -- `GET /api/v2/elitea_core/chat_config/prompt_lib/{projectID}` resolves
    -- this exact string in promptcontextreads' RequireResolvedPermissionsForProject
    -- (CurrentChatConfigPermission). It is the endpoint
    -- features/artifacts' chatConfigApi calls on every artifacts page load to
    -- learn the project's upload limits (#194).
    ('models.chat.conversation.details'),
    -- The notification SSE stream
    -- (GET /api/v2/notifications/events/prompt_lib/{projectID}) resolves this
    -- exact string in `currentNotificationEventsHandler.authorize`. Absent, the
    -- stream answers 403 — which is what it did the moment the route was first
    -- mounted (#152), and which is indistinguishable in the browser from the
    -- 404 it used to answer, since useNotificationsSSE treats every failed
    -- stream the same way.
    ('models.notifications.notifications.list'),
    -- Unit A14, App Requests: the PRODUCT side of the same table the admin
    -- queue reads. The application catalogue's "Request Access" button resolves
    -- `admin.moderation.create` against the caller's membership of the project,
    -- and reading back one's own requests resolves `admin.moderation.view`.
    -- Both were unreachable before A14 — the routes existed but answered from a
    -- constant — so neither string had ever needed to be granted anywhere.
    ('admin.moderation.view'),
    ('admin.moderation.create'),
    -- #302/#313: the /elitea_core group no longer enforces membership alone —
    -- every route now resolves the permission its legacy module declares
    -- (services/elitea-main/internal/api/router.go). This project carries
    -- per-project rows, which SUPPRESSES the central default-mode fallback
    -- that shared/0068 seeds, so each of those strings has to be listed here
    -- explicitly or the route 403s for every persona. Same reasoning, and the
    -- same measured symptom, as the index_meta pair above.
    ('configuration.roles.roles.view'),
    ('models.applications.application.details'),
    ('models.applications.application_relation.patch'),
    ('models.applications.applications.details'),
    ('models.applications.applications.list'),
    ('models.applications.export_import.import'),
    ('models.applications.export_toolkit.export'),
    ('models.applications.index_meta.delete'),
    ('models.applications.index_types.details'),
    ('models.applications.skills.create'),
    ('models.applications.skills.delete'),
    ('models.applications.skills.details'),
    ('models.applications.skills.export'),
    ('models.applications.skills.list'),
    ('models.applications.skills.publish'),
    ('models.applications.skills.update'),
    ('models.applications.skills.upload_icon.delete'),
    ('models.applications.skills.upload_icon.get'),
    ('models.applications.skills.upload_icon.post'),
    ('models.applications.skills.upload_icon.update'),
    ('models.applications.task.delete'),
    ('models.applications.toolkit_validator.check'),
    ('models.applications.toolkits.details'),
    ('models.applications.trending_authors.list'),
    ('models.applications.unpublish.post'),
    ('models.applications.upload_icon.delete'),
    ('models.applications.upload_icon.get'),
    ('models.applications.upload_icon.post'),
    ('models.applications.upload_icon.update'),
    ('models.applications.version.delete'),
    ('models.applications.version.details'),
    ('models.applications.version.update'),
    ('models.applications.version_validator.check'),
    ('models.applications.versions.create'),
    ('models.applications.versions.get'),
    ('models.chat.attachments.create'),
    ('models.chat.attachments.delete'),
    ('models.chat.canvas.create'),
    ('models.chat.canvas.details'),
    ('models.chat.canvas.update'),
    ('models.chat.conversation.edit'),
    ('models.chat.conversation.update'),
    ('models.chat.conversations.delete'),
    ('models.chat.entity_settings.update'),
    ('models.chat.messages.delete'),
    ('models.chat.messages.details'),
    ('models.chat.messages.list'),
    ('models.chat.participant.delete'),
    ('models.chat.participants.create'),
    ('models.monitoring.tracing.view'),
    ('models.promptlib_shared.search'),
    ('models.promptlib_shared.tags.list')
) AS p(permission)
WHERE r.project_id = :'default_project'::uuid
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

-- ADR-0050 decision 1b (#1608): editing, deleting and approving an agent's
-- memory, which shared/0229 grants to the default-mode ADMIN only. Like
-- the settings write below, project 1's admin role only.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT :'default_project'::uuid, r.id, p.permission
FROM auth_core__project_role r
CROSS JOIN (VALUES
    ('models.applications.memory.update'),
    ('models.applications.memory.delete'),
    ('models.applications.memory.approve')
) AS p(permission)
WHERE r.project_id = :'default_project'::uuid AND r.name = 'admin'
ON CONFLICT DO NOTHING;

-- ADR-0050 decision 8 (issue 1620): saving, editing and deleting a team,
-- which shared/0233 grants to the default-mode admin and editor.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT :'default_project'::uuid, r.id, p.permission
FROM auth_core__project_role r
CROSS JOIN (VALUES
    ('models.teams.create'),
    ('models.teams.update'),
    ('models.teams.delete')
) AS p(permission)
WHERE r.project_id = :'default_project'::uuid AND r.name IN ('admin', 'editor')
ON CONFLICT DO NOTHING;

-- #6789: the project settings writes (name, icon) are gated on
-- `models.project_settings.edit`, which shared/0136 grants to the
-- default-mode ADMIN only. 0136's per-project delivery runs before this seed,
-- so it cannot reach the rows written above. This block grants it to project
-- 1's admin role only, the same split 0136 makes. The editor and viewer stay
-- without it. Project 99 copies project 1's rows below, so it inherits this.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT :'default_project'::uuid, r.id, 'models.project_settings.edit'
FROM auth_core__project_role r
WHERE r.project_id = :'default_project'::uuid AND r.name = 'admin'
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

-- ADR-0058 E5.11 (#2413): Settings › Security reads the selected project's
-- signals under `security.signals.project.view`. Shared 0327 grants it to the
-- central default-mode admin role and to the `admin` role of every project
-- that carried per-project rows WHEN IT RAN; project 1's rows are written by
-- this seed afterwards, and per-project rows suppress the central fallback,
-- so the string is listed here for project 1's admin role, as 0327 would have
-- given it. Without it the settings drawer has no Security row, a direct link
-- redirects to General, and the project route answers 403.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT :'default_project'::uuid, r.id, 'security.signals.project.view'
FROM auth_core__project_role r
WHERE r.project_id = :'default_project'::uuid AND r.name = 'admin'
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

-- ADR-0069 decision 12 (#4554, #4589): the owner filter and the project
-- switch of Settings > Inbound webhooks need
-- `models.applications.webhooks.manage`. Shared 0438 grants it to the central
-- default-mode admin role and to the `admin` role of every project that had
-- per-project rows when it ran. This seed writes project 1's rows afterwards,
-- so it grants the permission here, as 0438 would have.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT :'default_project'::uuid, r.id, 'models.applications.webhooks.manage'
FROM auth_core__project_role r
WHERE r.project_id = :'default_project'::uuid AND r.name = 'admin'
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

-- Issue 3920: the three permissions of project backup and restore. Shared 0451
-- grants them to the `admin` role of projects that had per-project rows when it
-- ran; this seed writes project 1's rows afterwards, so it grants them here.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT :'default_project'::uuid, r.id, p.permission
FROM auth_core__project_role r
CROSS JOIN (VALUES ('project.backup.create'), ('project.backup.download'), ('project.restore.apply')) AS p(permission)
WHERE r.project_id = :'default_project'::uuid AND r.name = 'admin'
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

-- Assign e2e-admin as project admin, e2e-member as project editor.
INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT :'default_project'::uuid, u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = :'default_project'::uuid AND r.name = 'admin'
WHERE u.email = 'e2e-admin@autotest.local'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT :'default_project'::uuid, u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = :'default_project'::uuid AND r.name = 'editor'
WHERE u.email = 'e2e-member@autotest.local'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

-- Assign e2e-viewer as project VIEWER (issue #940 D4/D6).
INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT :'default_project'::uuid, u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = :'default_project'::uuid AND r.name = 'viewer'
WHERE u.email = 'e2e-viewer@autotest.local'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

-- ── the viewer must NOT inherit the broad grant above ────────────────────
--
-- The CROSS JOIN a few dozen lines up grants its whole permission list to
-- ALL THREE of project 1's roles — admin, editor AND viewer alike — because
-- until this file the only personas that ever held ANY of those roles were
-- e2e-admin (project 'admin') and e2e-member (project 'editor'), and the
-- broad grant is what keeps ~230 shared journeys green. Nothing ever assigned
-- a real user project 1's 'viewer' role before, so that role's copy of the
-- grant was always inert — until the INSERT above gave it a holder.
--
-- A genuinely restricted viewer is the whole point of ELITEA-0941 (Project
-- Context read-only) and ELITEA-1072 (no Secrets CREATE section), so the two
-- permissions those cases are ABOUT are revoked from 'viewer' specifically,
-- here, rather than narrowing the CROSS JOIN itself — which would also
-- change what e2e-admin/e2e-member hold if a future edit ever added 'viewer'
-- to their own role list by mistake. `configuration.secrets.secret.list`
-- stays granted: migration 0083 deliberately gives the default-mode viewer
-- that one (see its own header) precisely so the SAVED SECRETS dropdown can
-- show names to a viewer while hiding values — ELITEA-1072's own expectation
-- that a viewer sees NONE of that list is the one part of that case this
-- product does not implement, on purpose, and the journey documents the
-- delta instead of re-widening the restriction here.
DELETE FROM auth_core__project_role_permission
WHERE project_id = :'default_project'::uuid
  AND role_id = (SELECT id FROM auth_core__project_role WHERE project_id = :'default_project'::uuid AND name = 'viewer')
  AND permission IN ('models.project_context.edit', 'configuration.secrets.secret.create');

-- ── project 99 — the PUBLIC project (issue #940 D5) ──────────────────────
--
-- `apps/elitea-web`'s `isPublicProject` (entities/project) is a bare id
-- comparison against `VITE_PUBLIC_PROJECT_ID`, which
-- `deploy/docker-compose.e2e-standalone.yml`'s `elitea-web` service pins to
-- "99" — DELIBERATELY not "1", per that file's own comment: pinning both to
-- the seeded working project made every agents/pipelines/skills page render
-- the PUBLIC view and made the private one unreachable (measured, journey
-- J14). That comment also names the gap this fills: "99 is an id no fixture
-- creates" — nothing before this block ever seeded a project 99, so the
-- switcher had no public-classified project to offer and D5's case
-- (ELITEA-1024, the Public-project sidebar precondition) could not run.
--
-- (Since #3962 project 99 is ALSO the backend's public project:
-- `ELITEA_AI_PROJECT_ID=99` in the e2e compose files, so the server's
-- `public_project_id` and the front end's agree. Project 1 is an ordinary
-- private project. The paragraph below is the history of the front-end half.)
--
-- This did NOT touch project 1 or its `ELITEA_AI_PROJECT_ID=1` backend
-- setting (see that file's own comment on the elitea-main service) — the two
-- "public project" concepts are independent: the backend's is which project
-- id `internal/publicproject` resolves (used by the publish/catalogue
-- mirror, unaffected by anything here), and the frontend's is purely this
-- id comparison the sidebar/agents/pipelines pages make. Project 99 only
-- ever needs to satisfy the FRONTEND'S comparison.
--
-- POSITIONED HERE — right after project 1's own setup, and well before
-- 90500's `e2e-publish-author` block below — ON PURPOSE, and not merely for
-- reading order. `scripts/e2e-journey-shape.test.mjs`'s `publishTenancySeeded`
-- finds `e2e-publish-author`'s creation, slices the seed from there to the
-- tenant-schema loop, and checks THAT SLICE for both personas' emails. A
-- project-99 block placed AFTER `e2e-publish-author`'s creation (it was,
-- originally — moved here for exactly this reason) but before the schema
-- loop would fall INSIDE that slice, and its own admin/editor grants
-- mention both persona emails too — which made the shape test's NEGATIVE
-- fixture (one that deliberately strips e2e-admin from the 90500 grant
-- alone) pass regardless, since the slice found the emails again from THIS
-- block instead. Keeping every project-99 statement before the
-- `e2e-publish-author` marker avoids the overlap entirely.
-- The GUID of this project is fixed: ELITEA_AI_PROJECT_ID in the e2e compose
-- files and in the browser tests is 00000000-0000-4000-8000-000000000099 (a v4
-- GUID, so the checks that read the version bits accept it). The GUID of a
-- project is its `uuid` column until the conversion to GUIDs makes it the id
-- (ADR-0068), so the seed sets that column, and sets it again on a second run.
INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success, suspended)
SELECT pg_temp.e2e_guid(99), 'e2e-public', u.id, '{}', true, false
FROM auth_core__user u
WHERE u.email = 'e2e-admin@autotest.local'
ON CONFLICT (id) DO UPDATE
    SET name = EXCLUDED.name, owner_id = EXCLUDED.owner_id, suspended = EXCLUDED.suspended;

INSERT INTO auth_core__project_role (project_id, name) VALUES
    (pg_temp.e2e_guid(99), 'admin'), (pg_temp.e2e_guid(99), 'editor'), (pg_temp.e2e_guid(99), 'viewer')
ON CONFLICT (project_id, name) DO NOTHING;

-- Copied from project 1's CURRENT overrides — i.e. AFTER the viewer-revoke
-- DELETE above — for the same reason 90500's block gives: a hand-written
-- subset drifts, and copying after the revoke means project 99's viewer role
-- is exactly as restricted as project 1's.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT pg_temp.e2e_guid(99), target.id, source.permission
FROM auth_core__project_role_permission source
JOIN auth_core__project_role origin
  ON origin.id = source.role_id AND origin.project_id = :'default_project'::uuid
JOIN auth_core__project_role target
  ON target.project_id = pg_temp.e2e_guid(99) AND target.name = origin.name
WHERE source.project_id = :'default_project'::uuid
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

-- All three personas get a role here, so any of them can switch to it.
INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT pg_temp.e2e_guid(99), u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = pg_temp.e2e_guid(99) AND r.name = 'admin'
WHERE u.email = 'e2e-admin@autotest.local'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT pg_temp.e2e_guid(99), u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = pg_temp.e2e_guid(99) AND r.name = 'editor'
WHERE u.email = 'e2e-member@autotest.local'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT pg_temp.e2e_guid(99), u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = pg_temp.e2e_guid(99) AND r.name = 'viewer'
WHERE u.email = 'e2e-viewer@autotest.local'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

-- The empty vault pair, copied from project 1 exactly as 90500's block copies
-- it and for the same measured reason (`CurrentModelCatalogReader` 500s on
-- ABSENT rows, not on empty ones).
INSERT INTO centry.secrets_key (id, data)
SELECT 'project-' || pg_temp.e2e_guid(99)::text, data FROM centry.secrets_key WHERE id = 'project-' || :'default_project'
ON CONFLICT (id) DO NOTHING;
INSERT INTO centry.secrets_data (id, data)
SELECT 'project-' || pg_temp.e2e_guid(99)::text, data FROM centry.secrets_data WHERE id = 'project-' || :'default_project'
ON CONFLICT (id) DO NOTHING;

-- A dedicated chat-driver persona and its personal project (#290).
--
-- Every server-side model call is authenticated as the ACTOR — the worker
-- carries the user's PAT — and `middleware.Project` resolves that user's
-- PERSONAL project to find the provider credential
-- (`db/queries/auth_projects.sql:5-37`). Without one the LLM hop answers
-- `project_not_resolved` and an agent turn streams `agent_llm_start` straight
-- to `pipeline_finish` with no token ever produced: admitted, streamed, empty.
--
-- A SEPARATE persona rather than driving chat as `e2e-member`/`e2e-admin`.
--
-- THE PERSONAS ALL HAVE A PERSONAL PROJECT NOW, AND THIS SEED NO LONGER
-- DECIDES THAT. Sign-in provisions one for every account that reaches it
-- (`ensurePersonalProject`, services/elitea-main/internal/api/v2/auth/
-- signin.go), which is the product behaviour: a new user lands in Private.
-- So the property this comment used to rely on — that only the chat driver
-- owns a `project_user_%` row — is gone, and anything written on top of it is
-- gone with it.
--
-- IT USED TO BE TRUE ONLY BECAUSE `auth.setup.ts` MADE IT TRUE. "Sign-in
-- provisions one" was what sign-in ASKED for, not what it guaranteed: the
-- provisioner ran one attempt at a time and DROPPED the rest
-- (`maxConcurrentProvisions = 1`, internal/application/personalproject/
-- ensurer.go), and the three sign-ins used to run in parallel. One persona won
-- the slot; the others got nothing, and `GET /social/author` hid it by
-- answering the lowest-id project they hold a role in — project 1 — so nothing
-- ever asked again. Two self-consistent worlds per run, decided by worker
-- scheduling (issue #839).
--
-- Issue 843 fixed both halves in the product: the ensurer now QUEUES the
-- callers beyond its one slot instead of discarding them, and the resolver no
-- longer answers a shared project as somebody's personal one — it answers ""
-- and provisioning re-arms. `auth.setup.ts` still signs the personas in
-- sequentially and waits for each persona's own project, which keeps the
-- harness independent of how long a queued attempt takes.
--
-- What is still true is why the chat driver is a persona of its own: the
-- permissions below are granted INSIDE its personal project, and the `/llm`
-- hop resolves the caller's personal project for the provider credential
-- (#290). Granting the same list inside `e2e-member`'s personal project would
-- widen a persona that ~230 journeys share, for one journey's benefit.
--
-- WHY THE OTHER PERSONAS STILL WORK IN PROJECT 1. Every journey and every
-- visual baseline is written against the seeded project 1, and the app selects
-- the caller's personal project when nothing is selected. `auth.setup.ts`
-- therefore PINS project 1 for those two personas — through the switcher, the
-- product's own path — and records that in the storage state, instead of
-- deriving it from whether a personal project happens to exist yet. It used to
-- derive it, and the answer changed per continuous-integration job (the
-- provisioning wait is bounded at three seconds), which moved fifty journeys
-- and forty-three screenshots off project 1 in three jobs out of four.
--
-- The resolver needs BOTH halves — a `project_user_<uid>` project AND a
-- project-role assignment on it — so the pair is created together; the project
-- alone resolves to nothing. The id is derived from the
-- user's GUID (pg_temp.e2e_personal_project), because that GUID is random and
-- the scripts must find the project from it.
INSERT INTO auth_core__user (email, name)
VALUES ('e2e-chat@autotest.local', 'E2E Chat Driver')
ON CONFLICT (email) DO NOTHING;

INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success, suspended)
SELECT pg_temp.e2e_personal_project(u.id), 'project_user_' || u.id, u.id, '{}', true, false
FROM auth_core__user u
WHERE u.email = 'e2e-chat@autotest.local'
ON CONFLICT (id) DO UPDATE
    SET name = EXCLUDED.name, owner_id = EXCLUDED.owner_id, suspended = EXCLUDED.suspended;

INSERT INTO auth_core__project_role (project_id, name)
SELECT pg_temp.e2e_personal_project(u.id), 'admin'
FROM auth_core__user u
WHERE u.email = 'e2e-chat@autotest.local'
ON CONFLICT (project_id, name) DO NOTHING;

INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT r.project_id, u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = pg_temp.e2e_personal_project(u.id) AND r.name = 'admin'
WHERE u.email = 'e2e-chat@autotest.local'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

-- The chat driver acts INSIDE its personal project, so the permissions the chat
-- routes check have to exist there too — the project-1 grants above do not
-- reach it.
--
-- The INDEX permissions below (#93 Surface A) are on this SAME persona rather
-- than on a fourth one, and that is the smaller change of the two available:
--   * The index-start route resolves `models.applications.tool.patch` against
--     the project in its URL, while the embedding hop underneath it resolves
--     the CALLER's PERSONAL project for the provider credential — so the one
--     caller who can drive an index run end to end is a caller who has both.
--     Only this persona has a personal project the SEED can name (sign-in
--     provisions one for the others, with an id nothing here can predict), and
--     only project 1 grants `tool.patch` — the two never met, which is why an
--     index run used to die on `project_not_resolved` before the permission
--     was even consulted.
--   * Granting the same list inside `e2e-member`/`e2e-admin`'s personal
--     project is the option the comment above rules out: it widens a persona
--     ~230 journeys share, and the seed cannot address those projects anyway.
--   * A fourth persona would need its own OIDC login, storageState, Playwright
--     project, `social_users` row, vault blob and tenant schema — and would
--     still end up with exactly this permission list. Widening one autotest
--     persona's rights INSIDE ITS OWN personal project changes nothing any
--     other persona can see or assert: no journey reads this project, and the
--     project-1 grant list is untouched.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT r.project_id, r.id, p.permission
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = pg_temp.e2e_personal_project(u.id) AND r.name = 'admin'
CROSS JOIN (VALUES
    ('projects.projects.project.view'),
    ('models.chat.conversations.list'),
    ('models.chat.conversations.create'),
    ('models.chat.conversations.regenerate'),
    ('models.chat.conversation.details'),
    ('models.chat.messages.create'),
    ('models.chat.folders.get'),
    -- The notification bell mounts on EVERY page, including chat, and its poll
    -- and its SSE stream both resolve this string against the project in the
    -- URL — which, for this persona, is its PERSONAL project, not project 1.
    --
    -- Hand-listed for the same reason `index_meta.details` below is, but the
    -- mechanism is worth stating because it is counter-intuitive: project 1
    -- already carries this pair as an override (see the grant near the top of
    -- this file), and shared/0090's backfill deliberately SKIPS any
    -- (role, permission) pair that some project already overrides — it cannot
    -- tell "never delivered" from "deliberately revoked here". So granting it on
    -- project 1 is precisely what stops it reaching this project, and adding it
    -- to the central corpus would not help either.
    --
    -- Measured symptom when absent: the bell's poll is refused on every page,
    -- and because `http.ts` escalated a 401 into re-auth, the whole app became
    -- an unbreakable login redirect loop. The client no longer escalates a
    -- background poll's 401, but the permission is still what the bell needs to
    -- work rather than merely fail quietly.
    ('models.notifications.notifications.list'),
    -- #93 Surface A. `tool.patch` is the index-start route's own permission
    -- (`internal/api/v2/indexing/route.go:15`); the rest are what the browser
    -- needs to REACH the run control — list the toolkits, open one, read and
    -- write its index_meta rows.
    ('models.applications.tools.list'),
    ('models.applications.tools.create'),
    ('models.applications.tool.details'),
    ('models.applications.tool.update'),
    ('models.applications.tool.patch'),
    ('models.applications.tool.execute'),
    -- `.details` is the LIST permission for `GET .../index_meta/...`
    -- (`internal/api/v2/indexing/index_meta.go:18`), and it is a different
    -- string from `.edit`. Without it the indexes rail 403s and renders
    -- loading skeletons forever, which looks like a hung fetch rather than a
    -- refusal — measured.
    ('models.applications.index_meta.details'),
    ('models.applications.index_meta.edit'),
    ('models.applications.index_meta.delete'),
    -- The `artifact` toolkit indexes an artifact bucket, so the driver has to
    -- be able to create one and put a document in it.
    ('configuration.artifacts.artifacts.view'),
    ('configuration.artifacts.artifacts.create'),
    ('configuration.artifacts.artifacts.edit'),
    ('configuration.artifacts.artifacts.delete'),
    -- `configurations.configurationS.list` — the plural is the route's, not a
    -- typo: handler.go:102 requires it for the model catalogue the picker
    -- reads. The singular form below is a DIFFERENT permission (one config's
    -- details), and granting only that leaves the picker empty behind a 403.
    ('configurations.configurations.list'),
    ('configurations.configuration.details'),
    -- The three configuration WRITES, for the same reason as the two reads
    -- above and for one more that is specific to this project (#496).
    --
    -- deploy/scripts/standalone-stack.sh reuses this seeder verbatim, and its
    -- own `#457` check writes a credential and two model rows through the
    -- product route — POST /api/v2/configurations/configurations/{projectID} —
    -- as THIS persona, in THIS project, then deletes them again through the
    -- product's delete route. That mount applied no permission at all until
    -- #496, so the write needed no grant. It does now, and without these three
    -- rows the check reports "the credential write failed: insufficient
    -- permissions" — measured.
    ('configurations.configuration.create'),
    ('configurations.configuration.update'),
    ('configurations.configuration.delete'),
    -- #302/#313: the /elitea_core group no longer enforces membership alone —
    -- every route now resolves the permission its legacy module declares
    -- (services/elitea-main/internal/api/router.go). This project carries
    -- per-project rows, which SUPPRESSES the central default-mode fallback
    -- that shared/0068 seeds, so each of those strings has to be listed here
    -- explicitly or the route 403s for every persona. Same reasoning, and the
    -- same measured symptom, as the index_meta pair above.
    ('configuration.roles.roles.view'),
    ('configuration.users.users.view'),
    ('models.applications.application.delete'),
    ('models.applications.application.details'),
    ('models.applications.application.update'),
    ('models.applications.application_relation.patch'),
    -- The delegation journey reads the run's step records (`runs.evidence.read`,
    -- ADR-0042) to assert the grant id and digest a delegation step records.
    ('runs.evidence.read'),
    ('models.applications.applications.create'),
    ('models.applications.applications.details'),
    ('models.applications.applications.list'),
    ('models.applications.export_import.export'),
    ('models.applications.export_import.import'),
    ('models.applications.export_toolkit.export'),
    ('models.applications.fork.post'),
    ('models.applications.index_types.details'),
    ('models.applications.publish.post'),
    ('models.applications.skills.create'),
    ('models.applications.skills.delete'),
    ('models.applications.skills.details'),
    ('models.applications.skills.export'),
    ('models.applications.skills.list'),
    ('models.applications.skills.publish'),
    -- Agent Evaluation: code-sandbox.evaluation-code-dimension.spec.ts creates a
    -- dataset, two dimensions and a run in this project (#4128). A real personal
    -- project has no override rows and takes these from the central grants.
    ('models.applications.evaluation.dataset.create'),
    ('models.applications.evaluation.dataset.delete'),
    ('models.applications.evaluation.dataset.read'),
    ('models.applications.evaluation.dataset.update'),
    ('models.applications.evaluation.dimension.create'),
    ('models.applications.evaluation.dimension.delete'),
    ('models.applications.evaluation.dimension.read'),
    ('models.applications.evaluation.dimension.update'),
    ('models.applications.evaluation.run.create'),
    ('models.applications.evaluation.run.read'),
    ('models.applications.skills.update'),
    ('models.applications.skills.upload_icon.delete'),
    ('models.applications.skills.upload_icon.get'),
    ('models.applications.skills.upload_icon.post'),
    ('models.applications.skills.upload_icon.update'),
    ('models.applications.task.delete'),
    ('models.applications.tool.delete'),
    ('models.applications.toolkit_validator.check'),
    ('models.applications.toolkits.details'),
    ('models.applications.trending_authors.list'),
    ('models.applications.unpublish.post'),
    ('models.applications.upload_icon.delete'),
    ('models.applications.upload_icon.get'),
    ('models.applications.upload_icon.post'),
    ('models.applications.upload_icon.update'),
    ('models.applications.version.delete'),
    ('models.applications.version.details'),
    ('models.applications.version.update'),
    ('models.applications.version_validator.check'),
    ('models.applications.versions.create'),
    ('models.applications.versions.get'),
    ('models.chat.attachments.create'),
    ('models.chat.attachments.delete'),
    ('models.chat.canvas.create'),
    ('models.chat.canvas.details'),
    ('models.chat.canvas.update'),
    ('models.chat.conversation.edit'),
    ('models.chat.conversation.update'),
    ('models.chat.conversations.delete'),
    ('models.chat.entity_settings.update'),
    ('models.chat.folders.create'),
    ('models.chat.folders.delete'),
    ('models.chat.folders.update'),
    ('models.chat.messages.delete'),
    ('models.chat.messages.details'),
    ('models.chat.messages.list'),
    ('models.chat.participant.delete'),
    ('models.chat.participants.create'),
    -- STOP. `models.chat.task.delete` gates DELETE
    -- /elitea_core/task/prompt_lib/{projectID}/{responseMessageID}
    -- (`internal/api/v2/agentexecution/cancel.go:17`), which is the route the
    -- composer's Stop button calls.
    --
    -- Hand-listed for the third time in this file and for the same mechanism as
    -- `index_meta.details` and the notification string above: shared/0072
    -- grants it CENTRALLY to default-mode admin/editor/viewer, this project
    -- carries per-project rows, and per-project rows suppress the central
    -- fallback wholesale. shared/0090's backfill does not reach it either --
    -- 0090 runs at stack-up and this project's override rows are written by
    -- THIS seeder afterwards, so there is nothing for the backfill to
    -- reconcile when it runs.
    --
    -- Measured symptom when absent, and why nothing caught it: the cancel is
    -- fired as `void stopChatTask(...).catch(() => undefined)`
    -- (`features/chat-messages/model/useChatStreamTransport.ts`), so the 403 is
    -- swallowed. The browser detaches its own stream and the spinner clears, so
    -- Stop LOOKS like it worked while the execution keeps running server-side.
    -- `e2e/streaming/chat.stop.spec.ts` requires the 204 for exactly that
    -- reason.
    ('models.chat.task.delete'),
    ('models.monitoring.tracing.view'),
    -- `e2e/streaming/chat.pipeline-ai-draft.spec.ts` creates one secret in
    -- this project, because a draft may refer only to a secret that the caller
    -- can list in the project it is drafted in.
    ('configuration.secrets.secret.list'),
    ('configuration.secrets.secret.create'),
    ('configuration.secrets.secret.delete'),
    ('models.project_context.edit'),
    ('models.project_context.view'),
    ('models.promptlib_shared.search'),
    ('models.promptlib_shared.tags.list')
) AS p(permission)
WHERE u.email = 'e2e-chat@autotest.local'
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

-- social_users rows (needed for personal_project_id resolution).
--
-- The chat driver is in this list and must stay in it: `/social/author` reads
-- these rows to answer `personal_project_id`, and WITHOUT one it falls back to
-- project 1. The app then opens the chat in a project the driver holds no chat
-- permission in and the turn 403s — measured, and indistinguishable from a
-- broken start route until you look at which project the request names.
INSERT INTO centry.social_users (user_id, title)
SELECT u.id, u.name
FROM auth_core__user u
WHERE u.email IN ('e2e-admin@autotest.local', 'e2e-member@autotest.local', 'e2e-chat@autotest.local')
ON CONFLICT (user_id) DO NOTHING;

-- p_1.configuration: one mock model config so the personal-token create button is
-- enabled (tokens.tsx: isAddButtonDisabled = configurations.length === 0). This
-- row is the CREDENTIAL, section='models', which is what
-- /configurations/configurations/{id}?section=models lists. The key is empty:
-- nothing calls this mock, and a seeded row must hold no plain-text key
-- (issue 3720).
INSERT INTO :"default_schema".configuration
    (project_id, elitea_title, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
VALUES
    (:'default_project'::uuid, 'e2e-mock-model', 'azure_open_ai', 'models',
     '{"api_key":"","api_base":"http://localhost/mock","api_version":"2024-02-01","model":"gpt-4o"}',
     '{}', false, true, 'user', NOW(), NOW())
ON CONFLICT (elitea_title) DO UPDATE SET section = EXCLUDED.section, updated_at = NOW();

-- The row the MODEL PICKER reads, and a DIFFERENT section from the credential
-- above. The picker was moved off the credentials list onto the model
-- CATALOGUE (`/configurations/models/{projectId}`), and that route selects
-- `section = 'llm'` (CurrentModelSectionLLM, application/configurations/models.go)
-- — so the section='models' credential row alone leaves the picker with nothing
-- to show and it renders "NONE".
--
-- Caught by the @visual chat snapshots, which are the only place the picker's
-- resolved label is asserted: no unit test covers it, because the seed and the
-- route live on opposite sides of the wire. The three sections are genuinely
-- distinct and easy to conflate — `ai_credentials` (what the gateway resolves),
-- `models` (the credentials list), and `llm`/`llm_model` (the catalogue the
-- picker and GET /llm/v1/models read). deploy/scripts/standalone-stack.sh seeds
-- all three for the same reason.
INSERT INTO :"default_schema".configuration
    (project_id, elitea_title, label, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
VALUES
    (:'default_project'::uuid, 'e2e-mock-model-llm', 'E2E-MOCK-MODEL', 'llm_model', 'llm',
     '{"name":"E2E-MOCK-MODEL"}',
     '{}', false, true, 'user', NOW(), NOW())
ON CONFLICT (elitea_title) DO UPDATE
    SET data = EXCLUDED.data, section = EXCLUDED.section, type = EXCLUDED.type,
        label = EXCLUDED.label, status_ok = true, updated_at = NOW();

-- centry secret vaults for the admin scope and project 1.
--
-- `GET /elitea_core/chat_config/prompt_lib/{projectID}` reads the project's
-- upload limits out of the Fernet-encrypted centry vault
-- (promptcontextreads' CurrentChatConfigVaultReader loads BOTH the admin and
-- the project snapshot, and errors if either row is absent). Nothing in this
-- stack creates those rows — centry's `create_project_space` does it in the
-- legacy world, and the Go project-create path has no equivalent — so without
-- this the route answers 500 and the artifacts page silently falls back to the
-- client's own 150 MB default (#194).
--
-- The blobs are deliberate, deterministic, NON-SECRET test material: a
-- fixed 32-byte Fernet key stored in centry's own 44-byte URL-safe base64
-- form, over a vault whose entire contents are five upload-limit integers in a
-- throwaway E2E database. They are written as literals because Fernet
-- (AES-128-CBC + HMAC-SHA256) cannot be produced from psql, and they are
-- stable because Fernet carries no TTL that this reader enforces.
--
-- The five values live in the ADMIN vault, not project 1's, and project 1's is
-- seeded EMPTY. Two reasons, both measured:
--   * `lookupCurrentChatInteger` resolves project-regular → project-hidden →
--     admin-regular, so the admin vault is the documented shared fallback and
--     putting them there exercises that precedence path rather than the
--     trivial one.
--   * these are ordinary project secrets. Seeding them into project 1's vault
--     made all five appear as rows on Settings > Secrets — verified against the
--     running stack, GET /secrets/secrets/default/1 returned them — which
--     changed the `settings-secrets` visual baseline and gave J21 a non-empty
--     list to start from. The admin vault is not listed by that page.
--
-- The five values are all DIFFERENT from
-- promptcontextreads' built-in defaults (10/150/150/10/3), which is what makes
-- J20f discriminating: a client that never receives this config renders the
-- default limit instead, and the assertion fails.
--   chat_max_upload_count         4   (default 10)
--   chat_max_upload_size_mb       5   (default 150)
--   chat_max_file_upload_size_mb  1   (default 150)
--   chat_max_image_upload_count   2   (default 10)
--   chat_max_image_upload_size_mb 6   (default 3)
--
-- Stored as JSON STRINGS, not numbers, on purpose: the secrets API handler
-- (internal/api/v2/secrets/handler.go) round-trips a vault blob through
-- `map[string]string`, and a JSON number would fail that unmarshal.
-- centrysecrets' Python-int contract accepts either.
--
-- That format now matters MORE than when this was written. Unit A14 gave the
-- `admin` row an HTTP surface of its own — `internal/api/v2/secrets/admin.go`,
-- the global vault behind Console > Secrets — so these five entries are rows on
-- that page and journey 32 asserts they are. They are also why that handler
-- refuses to write a vault it could not read rather than replacing it with an
-- empty one: on THIS row, "replace with empty" would silently delete the
-- deployment's shared secrets and, here, break J20f.
--
-- J21 (Settings > Secrets) reads `project-1`, and this pair leaves it EMPTY.
-- It does not stay empty: the restart at the end of this seed makes
-- elitea-main write one entry into it, `secrets_header_value` — the single row
-- of the `settings-secrets` visual baseline. That entry is the whole content
-- of project 1's vault, and it is written by the stack rather than by a test,
-- which is what makes the baseline reproducible. Adding the five upload limits
-- here would put five MORE rows on that page; that is why they live in the
-- `admin` vault, which the page does not list.
INSERT INTO centry.secrets_key (id, data) VALUES
    ('admin', '\x6f4b47696f36536c7071656f71617172724b32757237437873724f3074626133754c6d36753779397672383d'::bytea),
    ('project-' || :'default_project', '\x45424553457851564668635947526f62484230654879416849694d6b4a53596e4b436b714b7977744c69383d'::bytea)
ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data;

INSERT INTO centry.secrets_data (id, data) VALUES
    ('admin', '\x674141414141426f6d544b4141414543417751464267634943516f4c4441304f44795765516b54395f515053716d754d506d585f5855576e6d566257494b58314e4d596146712d62386d6f67337145556e76336642595252484135475a666278576974436943364e764b37616c4d4f365346505558364277714c4672714546357146314b424a384d35723667426843363361625648764c32344a6d75705a434e49546c4c53674635725357726e4f333169386b4d506f4e686a4839704444333146784374726c645f4779635f6132713356735446756562786a614b313831664152715065535f5a553034776578617a74426b7a4458427977456f306e4b367a7449625f527851654c655353327a4971594c6e435a6a494b794743786e645267694968436c776874493132424f73487059774942653755527444515a772d307671617a4538706e4c4e7a45464f4c37384d527459717454392d352d37596b6a6b4864673d3d'::bytea),
    ('project-' || :'default_project', '\x674141414141426f6d544b4141414543417751464267634943516f4c4441304f447738384e6179597230503157334c364279534e5257346647764e5f6778596831726f472d386d646b77547a5155666a42735a785366694a62304f35726a4b2d455a707971362d5436704c7252674a4c6851395935376753595546446955383237486a36634473756a4b2d78'::bytea)
ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data;

-- The same EMPTY vault for every personal project this seed creates.
--
-- `CurrentModelCatalogReader` loads the project's model defaults out of the
-- centry vault and fails the whole read when the rows are ABSENT — not when
-- they are empty. So a project without them answers 500 to
-- `GET /configurations/models/{project}`, which is what the chat page asks for
-- its model catalogue: the picker then presents nothing and a turn cannot name
-- a model (#293).
--
-- The pair is COPIED from project-1 rather than generated: the blobs are Fernet
-- (AES-128-CBC + HMAC-SHA256), which psql cannot produce, and project-1's vault
-- is deliberately empty — so copying key AND data together yields a valid,
-- consistent, empty vault under a key that decrypts it. The five real upload
-- limits live in the ADMIN vault, which stays the shared fallback for every
-- project exactly as before.
INSERT INTO centry.secrets_key (id, data)
SELECT 'project-' || p.id::text, source.data
FROM centry.project p
CROSS JOIN (SELECT data FROM centry.secrets_key WHERE id = 'project-' || :'default_project') AS source
WHERE p.name LIKE 'project\_user\_%'
ON CONFLICT (id) DO NOTHING;

INSERT INTO centry.secrets_data (id, data)
SELECT 'project-' || p.id::text, source.data
FROM centry.project p
CROSS JOIN (SELECT data FROM centry.secrets_data WHERE id = 'project-' || :'default_project') AS source
WHERE p.name LIKE 'project\_user\_%'
ON CONFLICT (id) DO NOTHING;

-- ── admin projects fixture (unit A14) ────────────────────────────────────
-- 001_initial.sql seeds ONE project ("Default Project"), which is not enough
-- to tell a working listing from a broken one: with a single row, the tab
-- counts, the personal/team split, the search filter and the sort are all
-- indistinguishable from constants. These rows give journey 31 a set where
-- each of those has a wrong answer that differs from the right one.
--
--   e2e-team-suspended   suspended, so the status chip has two values to
--                        distinguish and the unsuspend path has a target
--   e2e-team-active      two project admins besides the owner, so a listing
--                        that JOINs rather than aggregates emits it twice
--   project_user_90001   PERSONAL by the legacy `project_user_%` rule, so the
--                        two tabs return different sets — a client-side tab
--                        that filtered nothing would show it on both
--
-- Ids are in the 9xxxx range, above anything the stack creates, so the seed is
-- re-runnable and never collides with a real row.
INSERT INTO auth_core__user (id, email, name, suspended) VALUES
    (pg_temp.e2e_guid(90001), 'e2e-project-owner@autotest.local', 'E2E Project Owner', false),
    (pg_temp.e2e_guid(90002), 'e2e-project-admin@autotest.local', 'E2E Project Admin', false)
ON CONFLICT (id) DO NOTHING;

INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success, suspended) VALUES
    (pg_temp.e2e_guid(90001), 'e2e-team-active',    pg_temp.e2e_guid(90001), '{}', true, false),
    (pg_temp.e2e_guid(90002), 'e2e-team-suspended', pg_temp.e2e_guid(90001), '{}', true, true),
    (pg_temp.e2e_guid(90003), 'project_user_' || pg_temp.e2e_guid(90001), pg_temp.e2e_guid(90001), '{}', true, false)
ON CONFLICT (id) DO UPDATE
    SET name = EXCLUDED.name, owner_id = EXCLUDED.owner_id, suspended = EXCLUDED.suspended;

INSERT INTO auth_core__project_role (project_id, name) VALUES
    (pg_temp.e2e_guid(90001), 'admin'), (pg_temp.e2e_guid(90001), 'editor'), (pg_temp.e2e_guid(90001), 'viewer')
ON CONFLICT (project_id, name) DO NOTHING;

-- Two admins on e2e-team-active. Both must appear in ONE row's Admins cell; a
-- join-based lookup would instead emit the project twice.
INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT pg_temp.e2e_guid(90001), u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = pg_temp.e2e_guid(90001) AND r.name = 'admin'
WHERE u.email IN ('e2e-project-admin@autotest.local', 'e2e-admin@autotest.local')
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

-- ITS OWN PROJECT, and that is not tidiness (issue #519's lesson, and #290's).
--
-- The first version put this toolkit in project 1, the shared one every
-- persona lands in. J17.1 ("an empty toolkit list redirects to the create
-- page") polls until project 1's toolkit list reports `total: 0`, because
-- sibling journeys create and delete toolkits there. A PERMANENT toolkit makes
-- that condition unreachable, so J17.1 could only ever time out — a journey
-- broken by a fixture it never mentions.
--
-- The chat work hit the same wall and answered it the same way: a dedicated
-- persona and project (#290). Here only the project is dedicated; the member
-- persona is granted editor on it and the journey selects it.
INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success, suspended)
VALUES (pg_temp.e2e_guid(90200), 'e2e-deepwiki', :'first_user'::uuid, '{}', true, false)
ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, suspended = EXCLUDED.suspended;

INSERT INTO auth_core__project_role (project_id, name) VALUES
    (pg_temp.e2e_guid(90200), 'admin'), (pg_temp.e2e_guid(90200), 'editor'), (pg_temp.e2e_guid(90200), 'viewer')
ON CONFLICT (project_id, name) DO NOTHING;

-- The permissions this project's journey needs, copied from what project 1's
-- editor role holds. Copied rather than restated: a hand-written subset drifts
-- from the real role the moment a permission is added, and the journey would
-- fail on a permission nobody thought about.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT pg_temp.e2e_guid(90200), target.id, source.permission
FROM auth_core__project_role_permission source
JOIN auth_core__project_role origin
  ON origin.id = source.role_id AND origin.project_id = :'default_project'::uuid
JOIN auth_core__project_role target
  ON target.project_id = pg_temp.e2e_guid(90200) AND target.name = origin.name
WHERE source.project_id = :'default_project'::uuid
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT pg_temp.e2e_guid(90200), u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = pg_temp.e2e_guid(90200) AND r.name = 'editor'
WHERE u.email = 'e2e-member@autotest.local'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

-- ── the bulk-invite journey's own projects and accounts (issue 247) ──────────
--
-- ONE PROJECT PER BROWSER ENGINE, for the reason `suspendFixture` in
-- admin.users.spec.ts gives: `fullyParallel` is on, chromium and webkit run the
-- same spec against ONE platform-wide table, and a shared project would have
-- each engine observing the other's membership writes.
--
-- NOT project 1 and NOT 90001. Project 1 is where every persona lands, and
-- 90001 (`e2e-team-active`) is the row admin.projects.spec.ts asserts an exact
-- Admins cell for — a bulk invite into either would break a journey that never
-- mentions this one, which is the trap the DeepWiki project's own comment
-- above records.
--
-- The two invitees are permanent, invite-only accounts. They sign in nowhere
-- and hold no role anywhere else, so no other journey can observe them.
INSERT INTO auth_core__user (id, email, name, suspended) VALUES
    (pg_temp.e2e_guid(90401), 'e2e-bulkinvite-a@autotest.local', 'E2E Bulk Invitee A', false),
    (pg_temp.e2e_guid(90402), 'e2e-bulkinvite-b@autotest.local', 'E2E Bulk Invitee B', false)
ON CONFLICT (id) DO NOTHING;

INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success, suspended) VALUES
    (pg_temp.e2e_guid(90401), 'e2e-bulkinvite-chromium', pg_temp.e2e_guid(90401), '{}', true, false),
    (pg_temp.e2e_guid(90402), 'e2e-bulkinvite-webkit',   pg_temp.e2e_guid(90401), '{}', true, false)
ON CONFLICT (id) DO UPDATE
    SET name = EXCLUDED.name, owner_id = EXCLUDED.owner_id, suspended = EXCLUDED.suspended;

INSERT INTO auth_core__project_role (project_id, name) VALUES
    (pg_temp.e2e_guid(90401), 'admin'), (pg_temp.e2e_guid(90401), 'editor'), (pg_temp.e2e_guid(90401), 'viewer'),
    (pg_temp.e2e_guid(90402), 'admin'), (pg_temp.e2e_guid(90402), 'editor'), (pg_temp.e2e_guid(90402), 'viewer')
ON CONFLICT (project_id, name) DO NOTHING;

-- ── the budget-warning journey's own project (issue 312) ─────────────────────
--
-- The banner needs SPEND, and spend is not writable through any API: the
-- accumulator is the gateway's write-back target, and the budgets API only
-- authors the ceiling and the threshold. So the accrued cost is seeded here and
-- the journey sets the limit through the admin PUT, which is the half a product
-- surface owns.
--
-- One project per engine again, and for a second reason on top of parallelism:
-- the journey PUTs and then DELETEs a budget on its project, and two engines
-- doing that to one row would each see the other's window.
--
-- `period_start` is the CURRENT month, computed rather than written: the read
-- resolves the period from the clock, and a fixed date would make this fixture
-- work in the month it was authored and silently stop warning in the next one.
INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success, suspended) VALUES
    (pg_temp.e2e_guid(90411), 'e2e-budget-chromium', pg_temp.e2e_guid(90401), '{}', true, false),
    (pg_temp.e2e_guid(90412), 'e2e-budget-webkit',   pg_temp.e2e_guid(90401), '{}', true, false)
ON CONFLICT (id) DO UPDATE
    SET name = EXCLUDED.name, owner_id = EXCLUDED.owner_id, suspended = EXCLUDED.suspended;

INSERT INTO auth_core__project_role (project_id, name) VALUES
    (pg_temp.e2e_guid(90411), 'admin'), (pg_temp.e2e_guid(90411), 'editor'), (pg_temp.e2e_guid(90411), 'viewer'),
    (pg_temp.e2e_guid(90412), 'admin'), (pg_temp.e2e_guid(90412), 'editor'), (pg_temp.e2e_guid(90412), 'viewer')
ON CONFLICT (project_id, name) DO NOTHING;

-- Project 1's permission matrix, copied for the same reason 90200 copies it: a
-- hand-written subset drifts the moment a permission is added, and the journey
-- would then fail on a permission nobody thought about.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT target.project_id, target.id, source.permission
FROM auth_core__project_role_permission source
JOIN auth_core__project_role origin
  ON origin.id = source.role_id AND origin.project_id = :'default_project'::uuid
JOIN auth_core__project_role target
  ON target.project_id IN (pg_temp.e2e_guid(90411), pg_temp.e2e_guid(90412)) AND target.name = origin.name
WHERE source.project_id = :'default_project'::uuid
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

-- The admin persona is an ADMIN of both, so the project switcher lists them and
-- the budget read is not redacted for that caller.
INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT r.project_id, u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id IN (pg_temp.e2e_guid(90411), pg_temp.e2e_guid(90412)) AND r.name = 'admin'
WHERE u.email = 'e2e-admin@autotest.local'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

INSERT INTO gateway.llm_budget_accumulators
    (project_id, scope, scope_id, period_start, period_end, accumulated_cost)
VALUES
    (pg_temp.e2e_guid(90411), 'project', pg_temp.e2e_guid(90411)::text, date_trunc('month', now()),
     date_trunc('month', now()) + interval '1 month', 9.00),
    (pg_temp.e2e_guid(90412), 'project', pg_temp.e2e_guid(90412)::text, date_trunc('month', now()),
     date_trunc('month', now()) + interval '1 month', 9.00)
ON CONFLICT (scope, scope_id, period_start) DO UPDATE
    SET accumulated_cost = EXCLUDED.accumulated_cost,
        period_end       = EXCLUDED.period_end;

-- ── the Inventory journeys' own project (INV-001..010) ───────────────────────
--
-- A SECOND dedicated project, and NOT 90200. The two applications are
-- independent — an Inventory toolkit is `type = 'inventory'` and a wiki one is
-- `type = 'wikis'` — but `/inventory` RESOLVES ITS OWN TOOLKIT and renders the
-- chooser only when the project holds more than one. Sharing 90200 would make
-- the count of Inventory toolkits a function of what the DeepWiki fixtures
-- happen to seed, so INV-001's chooser assertion would break for a change
-- nobody made to Inventory.
--
-- Its rows are HERE and not beside the toolkit block below for the reason the
-- comment under the schema loop gives: `centry.project` must exist before the
-- loop runs, or `p_90300` is never created and the tenant migration pass that
-- follows refuses the WHOLE stack on its preflight.
INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success, suspended)
VALUES (pg_temp.e2e_guid(90300), 'e2e-inventory', :'first_user'::uuid, '{}', true, false)
ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, suspended = EXCLUDED.suspended;

INSERT INTO auth_core__project_role (project_id, name) VALUES
    (pg_temp.e2e_guid(90300), 'admin'), (pg_temp.e2e_guid(90300), 'editor'), (pg_temp.e2e_guid(90300), 'viewer')
ON CONFLICT (project_id, name) DO NOTHING;

-- Copied from project 1's overrides, not restated — 90200's block above says
-- why: a hand-written subset drifts the moment a permission is added.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT pg_temp.e2e_guid(90300), target.id, source.permission
FROM auth_core__project_role_permission source
JOIN auth_core__project_role origin
  ON origin.id = source.role_id AND origin.project_id = :'default_project'::uuid
JOIN auth_core__project_role target
  ON target.project_id = pg_temp.e2e_guid(90300) AND target.name = origin.name
WHERE source.project_id = :'default_project'::uuid
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT pg_temp.e2e_guid(90300), u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = pg_temp.e2e_guid(90300) AND r.name = 'editor'
WHERE u.email = 'e2e-member@autotest.local'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

-- ── the publish journeys' author project (project 90500) ────────────────────
--
-- WHY A SECOND PROJECT IS THE PREREQUISITE, and not a convenience. Publishing
-- is a CROSS-PROJECT operation: the clone stays in the author's own schema and
-- a TWIN is written into the public project's schema, which is the only schema
-- ELITEA Catalog reads (internal/api/v2/eliteacore/catalog_mirror.go). On this
-- rig the public project is project 99 (`e2e-public`, `ELITEA_AI_PROJECT_ID=99`,
-- the same project the web image calls public — #3962). This project is kept
-- apart from project 1 on purpose: it holds the NON-shared model the refusal
-- journeys name. It used to be a necessity too: when the public project WAS
-- project 1 and every persona stood there, a publish issued from project 1
-- therefore took the
-- `isPublicProject` short circuit and writes no twin at all, so the two halves
-- of a publish cannot be told apart from inside it: the author-side clone and
-- the catalogue row are the same row.
--
-- This project supplies the missing half. It is NOT the public project, so a
-- publish from here crosses schemas exactly as a real author's does, the twin
-- is written, and withdrawing has something to remove. It is also what makes
-- "the moderator publishes from inside the catalogue project" a DIFFERENT
-- case from "the author publishes into it" rather than the same request twice.
--
-- ITS OWN PROJECT, and not 90200 / 90300 / 90401 / 90411, for the reason the
-- DeepWiki block above states: each of those is asserted on by journeys that
-- never mention this one, and a published agent is a row their listings count.
--
-- OWNED BY THE MEMBER PERSONA, and both personas hold the admin role in it.
-- `owner_id` is the member so the project is a member-owned team project — the
-- ordinary shape, not an operator's — while the API journeys run on the admin
-- storage state (e2e/journeys/api/*.spec.ts), so the admin persona needs a
-- membership here or every request from those journeys is refused before the
-- publish route is reached.
INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success, suspended)
SELECT pg_temp.e2e_guid(90500), 'e2e-publish-author', u.id, '{}', true, false
FROM auth_core__user u
WHERE u.email = 'e2e-member@autotest.local'
ON CONFLICT (id) DO UPDATE
    SET name = EXCLUDED.name, owner_id = EXCLUDED.owner_id, suspended = EXCLUDED.suspended;

INSERT INTO auth_core__project_role (project_id, name) VALUES
    (pg_temp.e2e_guid(90500), 'admin'), (pg_temp.e2e_guid(90500), 'editor'), (pg_temp.e2e_guid(90500), 'viewer')
ON CONFLICT (project_id, name) DO NOTHING;

-- Copied from project 1's overrides rather than restated, for the reason
-- 90200's block gives: a hand-written subset drifts the moment a permission is
-- added, and the journey then fails on a permission nobody thought about. The
-- publish path alone resolves five of them
-- (`models.applications.publish.post`, `.unpublish.post`, `.version.*`,
-- `.applications.*`), and the catalogue reads resolve more.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT pg_temp.e2e_guid(90500), target.id, source.permission
FROM auth_core__project_role_permission source
JOIN auth_core__project_role origin
  ON origin.id = source.role_id AND origin.project_id = :'default_project'::uuid
JOIN auth_core__project_role target
  ON target.project_id = pg_temp.e2e_guid(90500) AND target.name = origin.name
WHERE source.project_id = :'default_project'::uuid
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT pg_temp.e2e_guid(90500), u.id, r.id
FROM auth_core__user u
JOIN auth_core__project_role r ON r.project_id = pg_temp.e2e_guid(90500) AND r.name = 'admin'
WHERE u.email IN ('e2e-member@autotest.local', 'e2e-admin@autotest.local')
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

-- The empty vault pair, copied from project 1 exactly as the personal projects
-- above copy it and for the same measured reason: `CurrentModelCatalogReader`
-- fails the WHOLE read when the rows are ABSENT, not when they are empty, so a
-- project without them answers 500 to `GET /configurations/models/{project}` —
-- the read that tells a journey which model it may name.
INSERT INTO centry.secrets_key (id, data)
SELECT 'project-' || pg_temp.e2e_guid(90500)::text, data FROM centry.secrets_key WHERE id = 'project-' || :'default_project'
ON CONFLICT (id) DO NOTHING;
INSERT INTO centry.secrets_data (id, data)
SELECT 'project-' || pg_temp.e2e_guid(90500)::text, data FROM centry.secrets_data WHERE id = 'project-' || :'default_project'
ON CONFLICT (id) DO NOTHING;

-- Tenant schemas for every project this seed created.
--
-- POSITION IS LOAD-BEARING: this must run after EVERY `centry.project` insert,
-- including the admin fixtures below-that-were-above. Placed earlier it
-- provisions only the rows that happen to exist yet, and the next migrate call
-- fails its preflight on the rest — a FIRST seed then breaks while a second
-- one "fixes" it, which is exactly how this was found.
--
-- In a real deployment the project provisioner creates `p_<id>` with the
-- project; this seeder is that provisioner's stand-in, so it owes the same
-- schema. elitea-migrate VALIDATES the schema and never creates one
-- (`migrate/runner.go:50`), and its `-all-tenants` preflight ERRORS on any
-- create_success project that lacks one — so a project row seeded without a
-- schema does not merely miss migrations, it makes the next `up` fail for the
-- whole stack. The admin fixtures (90001-90003) have always been in that state;
-- they only escaped notice because migrate runs before the seeder on a first
-- `up` and nobody re-ran it afterwards.
DO $schemas$
DECLARE
    target RECORD;
BEGIN
    FOR target IN
        -- Every create_success project, not only those missing a schema:
        -- `create_tenant_schema` is idempotent — every CREATE TABLE in it is
        -- an IF NOT EXISTS and so is every CREATE INDEX — so running it
        -- unconditionally also repairs a schema that exists but is empty, the
        -- state a bare CREATE SCHEMA would have left behind.
        --
        -- The table COUNT that used to be in that sentence ("all 47 tables")
        -- is gone on purpose. It was already stale — 001_initial.sql holds 51
        -- CREATE TABLE statements now — and a number narrated in a comment
        -- cannot notice when it stops being true. The property that actually
        -- has to hold is asserted instead, after the tenant migration pass
        -- below, against the migration ledger.
        SELECT p.id
        FROM centry.project p
        WHERE p.create_success = TRUE
        ORDER BY p.id
    LOOP
        -- `create_tenant_schema` is the stack's own tenant DDL, defined by
        -- 001_initial.sql and used there to build p_1. A bare CREATE SCHEMA is
        -- NOT enough: the tenant migration history expands tables the baseline
        -- is expected to have already created, so an empty schema fails on
        -- `relation "configuration" does not exist`.
        PERFORM create_tenant_schema('p_' || replace(target.id::text, '-', ''));
    END LOOP;
END
$schemas$;

-- ── audit trail fixture (unit A14) ───────────────────────────────────────
-- `centry.audit_events` is written by the legacy tracing plugin, which the Go
-- E2E stack does not run — so without these rows the Audit Trail page is
-- correctly empty and journey 29 could only ever assert an empty state, which
-- the pre-A14 STUB (an unconditional `{"items":[],"total":0}`) would also have
-- passed. These rows are what make "the page reads the database" a claim with
-- a failure mode.
--
-- Timestamps are relative to now() so they land inside the page's default
-- "Today" window — a window the BROWSER computes, from `DEFAULT_PRESET` in
-- src/pages/admin/auditFormat.ts, as local midnight to local end of day.
--
-- `now() - interval '20 minutes'` alone does NOT land inside it in the twenty
-- minutes after midnight: a row stamped 23:5x belongs to yesterday, and
-- journey 29 fails with "element not found" on a row that is plainly in the
-- table. Seen for real at 00:15 local. So the four rows anchor on a BASE that
-- is never earlier than the start of the current day, and run forward from it
-- (+0/+1/+2/+10 min) to preserve the ordering the span tree needs. Away from
-- midnight the base is `now() - 20 minutes` and the timestamps are unchanged.
--
-- WHICH day, though, is the whole of issue #214. `date_trunc('day', now())`
-- takes the day boundary from the postgres session's zone; the browser takes
-- it from the runner's. Clamping to a day the browser does not agree is today
-- only moves the failure: at UTC+10 and 00:10 local, a UTC clamp yields a base
-- that is still yesterday for that browser. So both sides now name ONE zone —
-- `E2E_TZ`, which playwright.config.ts pins the browser to as `E2E_TIMEZONE`
-- and psql receives below as `:'e2e_tz'`. `now() AT TIME ZONE :'e2e_tz'` is
-- the wall clock the browser reads, `date_trunc('day', …)` is that browser's
-- midnight, and the second `AT TIME ZONE :'e2e_tz'` returns it as the instant
-- the page will send as `date_from`. The two boundaries are then the same
-- instant by construction, at every time of day, in every zone.
--
-- One trace of three spans, and one single-span trace. The counts are chosen
-- so the two views CANNOT agree by accident: 4 spans, 2 traces.
--
-- The rows are shaped like the Go writers' (ADR-0058 E10.5b, issue 2708): an
-- administrative request (`api`, its route as the action) with the
-- `legal_hold` row it recorded and a refused (403) request beneath it, and a
-- browser `session` row of its own. No `llm` or `tool` type and no tool name:
-- no Go writer produces those, and a fixture shaped like the legacy writer is
-- how the trace-id and vocabulary defects of epic 2472 passed CI. The row with
-- no trace id is the separate block below.
DELETE FROM centry.audit_events WHERE trace_id IN ('e2e-trace-alpha', 'e2e-trace-beta');
INSERT INTO centry.audit_events
    (timestamp, user_guid, user_email, project_guid, event_type, action, http_method,
     status_code, duration_ms, is_error, trace_id, span_id, parent_span_id)
SELECT base.ts + seeded.offset_minutes, actor.user_id, actor.user_email, proj.project_id, seeded.event_type,
       seeded.action, seeded.http_method, seeded.status_code, seeded.duration_ms,
       seeded.is_error, seeded.trace_id, seeded.span_id, seeded.parent_span_id
FROM (VALUES
    (interval '0 minutes',  'api',        'POST /console/legal_holds/e2e',         'POST', 201::smallint, 25.0, false, 'e2e-trace-alpha', 'e2ealpharoot', NULL),
    (interval '1 minutes',  'legal_hold', 'legal_hold.create/e2e',               NULL,   201::smallint, 4.0,  false, 'e2e-trace-alpha', 'e2ealphac1',   'e2ealpharoot'),
    (interval '2 minutes',  'api',        'PUT /console/retention/e2e', 'PUT',  403::smallint, 2.0,  true,  'e2e-trace-alpha', 'e2ealphac2',   'e2ealpharoot'),
    (interval '10 minutes', 'session',    'session.start/e2e',                   NULL,   200::smallint, 1.0,  false, 'e2e-trace-beta',  'e2ebetaroot',  NULL)
) AS seeded(offset_minutes, event_type, action, http_method, status_code, duration_ms, is_error, trace_id, span_id, parent_span_id)
CROSS JOIN LATERAL (
    SELECT greatest(
        now() - interval '20 minutes',
        date_trunc('day', now() AT TIME ZONE :'e2e_tz') AT TIME ZONE :'e2e_tz'
    ) AS ts
) AS base
CROSS JOIN LATERAL (
    SELECT id AS user_id, email AS user_email FROM auth_core__user WHERE email = 'e2e-admin@autotest.local'
) AS actor
CROSS JOIN LATERAL (SELECT :'default_project'::uuid AS project_id) AS proj;

-- One row an agent made (ADR-0064 section 5): outside the '/e2e' token, so the
-- four-row counts of journey 29 stay as they are.
DELETE FROM centry.audit_events WHERE action = 'budget set by an agent e2e-agent-row';
INSERT INTO centry.audit_events
    (timestamp, user_guid, event_type, action, status_code, duration_ms, is_error, trace_id, span_id,
     via, mcp_client, tool, plan_id)
SELECT greatest(
           now() - interval '20 minutes',
           date_trunc('day', now() AT TIME ZONE :'e2e_tz') AT TIME ZONE :'e2e_tz'
       ) + interval '3 minutes',
       id, 'api', 'budget set by an agent e2e-agent-row', 200::smallint, 3.0, false, 'e2e-trace-agent', 'e2eagentroot',
       'mcp', 'E2E Agent', 'plan_set_budget', 'e2e-plan'
FROM auth_core__user WHERE email = 'e2e-admin@autotest.local';

-- ── one audit row stored with NO trace id (ADR-0058 E10.1, issue 2473) ────
--
-- Shared 0301's BEFORE INSERT trigger gives every new row a trace id, so a
-- row without one can only be a row written before it. Journey 29d asserts
-- that such a row is still a trace in the default Traces view (keyed
-- 'row-<id>'), so it is inserted here with that trigger off, for this one
-- statement. Its action carries no '/e2e' (the token journey 29 scopes its
-- counts by) and the same base instant as the fixture, so it is inside the
-- default Today window and outside the four-row counts.
-- One DO block is one statement and one transaction: if the insert fails,
-- the DISABLE rolls back with it and the trigger is never left off. psql does
-- not interpolate `:'e2e_tz'` inside a dollar-quoted body, so the instant is
-- handed in through a session setting.
SELECT set_config('e2e.untraced_at', (greatest(
           now() - interval '20 minutes',
           date_trunc('day', now() AT TIME ZONE :'e2e_tz') AT TIME ZONE :'e2e_tz'
       ) + interval '5 minutes')::text, false);
DO $$
DECLARE
    has_trigger boolean := EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'audit_events_trace_identity');
BEGIN
    IF has_trigger THEN
        ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_trace_identity;
    END IF;
    DELETE FROM centry.audit_events WHERE action = 'device sign-in revoked e2e-untraced';
    INSERT INTO centry.audit_events (timestamp, event_type, action, status_code, duration_ms, is_error)
    VALUES (current_setting('e2e.untraced_at')::timestamptz,
            'api', 'device sign-in revoked e2e-untraced', 200::smallint, 3.0, false);
    IF has_trigger THEN
        ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_trace_identity;
    END IF;
END
$$;

-- ── one retention row, as the retention handler writes it (issue 3645) ────
--
-- ADR-0058 E10 exit criterion 1: a `retention` row is in the default Traces
-- view with no filter changed. The fixture's `PUT /console/retention/e2e` above
-- is an `api` row; this one is what `SetPlatformPolicy`
-- (services/elitea-main/internal/api/v2/retention/handler.go) annotates onto
-- its request row: event_type `retention`, action `retention.policy.update`,
-- entity `retention_policy` named "<class> max <n> days", the route pattern,
-- no project, and no stored email (the recorder names the person by user id
-- and the reads resolve the email). A trace of its own, at the fixture's base + 6 minutes, so it is
-- inside the default Today window. Its entity name carries the token journey
-- 29g searches for ("max 4242 days"), and nothing in it carries '/e2e', so
-- journey 29's four-row counts do not see it.
DELETE FROM centry.audit_events WHERE trace_id = 'e2e-trace-retention';
INSERT INTO centry.audit_events
    (timestamp, user_guid, project_guid, event_type, action, http_method, http_route,
     status_code, duration_ms, is_error, entity_type, entity_name, trace_id, span_id, parent_span_id)
SELECT greatest(
           now() - interval '20 minutes',
           date_trunc('day', now() AT TIME ZONE :'e2e_tz') AT TIME ZONE :'e2e_tz'
       ) + interval '6 minutes',
       u.id, NULL::uuid, 'retention', 'retention.policy.update', 'PUT',
       '/api/v2/console/retention/policies/{dataClass}', 200::smallint, 7.5, false,
       'retention_policy', 'security_signal max 4242 days', 'e2e-trace-retention', 'e2eretentionroot', NULL::text
FROM auth_core__user AS u
WHERE u.email = 'e2e-admin@autotest.local';

-- ── a legacy-format personal access token (issue 2961) ───────────────────
--
-- A row with a uuid and no secret hash is a token of the legacy signed
-- format, as a release before issue 2960 wrote it. No route creates one now,
-- so the settings journey needs it seeded to see the "Legacy format" badge
-- the token list shows on such a token. The name is fixed; the journey
-- finds the row by it. Nothing signs the row: it authenticates nothing here.
INSERT INTO public.auth_core__token (id, uuid, user_id, name)
SELECT 'e2e00000-2961-4000-8000-000000000001', 'e2e00000-2961-4000-8000-000000000001', u.id, 'e2e-legacy-format-token'
FROM public.auth_core__user AS u
WHERE u.email = 'e2e-member@autotest.local'
  AND NOT EXISTS (SELECT 1 FROM public.auth_core__token
                  WHERE uuid = 'e2e00000-2961-4000-8000-000000000001');

-- ── the project id sequence must start ABOVE every id seeded by hand ──────
--
-- Everything above inserts `centry.project` rows with an EXPLICIT id (1, 99,
-- 90001, 90500, …) so the fixtures can name them. The column's sequence does
-- not move when an id is supplied, so it stays at 1 — and the provisioning
-- pipeline, which does NOT name an id (`INSERT INTO centry.project (name,
-- owner_id, …) RETURNING id`), then walks up from there through ids the seed
-- already used. Measured: after enough projects were provisioned in one
-- session, `create_project` answered 500 with
-- `insert project: duplicate key value violates unique constraint
-- "project_pkey"` on reaching id 99 (`e2e-public`) — a failure with nothing to
-- do with the caller, and one a journey that provisions a project per test
-- (`e2e/fixtures/scratchProject.ts`) meets sooner than anything else.
--
-- `setval` puts the sequence past the highest seeded id, so provisioning
-- allocates 90501+ and cannot collide. `pg_get_serial_sequence` answers NULL
-- if the column is ever redefined without one, and `setval` is strict, so this
-- degrades to a no-op rather than an error.


ENDSQL

    # ON_ERROR_STOP=1: without it psql reports a failed statement on stderr and
    # then carries on to the next one, exiting 0 — so the script printed
    #   ERROR:  duplicate key value violates unique constraint "auth_core__user_pkey"
    #   ✓ DB rows seeded.
    # back to back, and the only thing that noticed was the postcondition below,
    # several statements later and with none of the context. A statement that
    # fails here must stop the seed at the statement that failed.
    # `-v e2e_tz`: the heredoc above is quoted (`<<'ENDSQL'`), so the shell does
    # not expand anything inside it and the zone must arrive as a psql variable.
    # The audit trail fixture reads it as `:'e2e_tz'`, which psql expands to a
    # quoted SQL literal. An unknown zone name raises `invalid value for
    # parameter "TimeZone"` and ON_ERROR_STOP=1 halts the seed there, which is
    # the correct outcome: a seed that fell back to the session's zone would
    # reintroduce exactly the disagreement #214 is about, silently.
    stack_psql "$POSTGRES_CONTAINER" -v ON_ERROR_STOP=1 -v e2e_tz="$E2E_TZ" \
      -U elitea -d elitea < "$SEED_TMP"
    rm -f "$SEED_TMP"
    echo "  ✓ DB rows seeded (calendar-day fixtures anchored in ${E2E_TZ})."

    # The project the installation created. Its GUID is random on every fresh
    # install, so the seed reads it by name and hands it to the tests in
    # rig.json (`readRigFile` in lib/test-guids.mjs; fixtures/project.ts reads it).
    DEFAULT_PROJECT=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "$(test_default_project_query)" | tr -d '[:space:]')
    if [ -z "$DEFAULT_PROJECT" ]; then
      echo "ERROR: the database does not name the project of the installation (project number 1 in elitea_audit.guid_number_map)." >&2
      echo "  A fresh install creates it (elitea-migrate upgrade); the personas work in it." >&2
      exit 1
    fi
    mkdir -p "$RIG_DIR"
    printf '{"defaultProjectId":"%s"}\n' "$DEFAULT_PROJECT" > "${RIG_DIR}/rig.json"
    echo "  ✓ the personas' project is ${DEFAULT_PROJECT} (written to ${RIG_DIR}/rig.json)"
    # The vault key rows above are written in the clear; this stack runs with
    # a generated SECRETS_MASTER_KEY (#2958), so wrap them now. It runs again
    # before the restart below, for the rows the later blocks copy.
    stack_wrap_seeded_vault_keys stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea

    # ── tenant migrations, the SECOND migrate pass ───────────────────────────
    #
    # HERE and not at the shared pass, because only now does every
    # `create_success` project have the `p_<id>` schema `-all-tenants` demands:
    # the `DO $schemas$` loop at the end of the seed SQL above has just
    # provisioned them, the admin fixtures 90001-90003 included. Run before it,
    # the flag's preflight refuses for the whole deployment and NOTHING is
    # migrated — not even project 1, whose schema has been there since
    # 001_initial.sql.
    #
    # Without this pass the tenant chain never ran on this stack at all. The
    # shared pass applies migrations/shared/; the tenant history is only
    # reached under `-tenant-project` or `-all-tenants`
    # (cmd/elitea-migrate/main.go), the compose file has no migrate service,
    # and elitea-main runs SKIP_MIGRATIONS=1 — so the tenant schemas kept
    # exactly the shape 001_initial.sql gave them. MEASURED consequences on
    # this stack before this call existed: `configuration_revisions` and
    # `configuration_validation_projection` absent (tenant/0120),
    # `elitea_tools.shared_id` / `.shared_owner_id` / `.updated_at` absent
    # (0124), `entity_tool_mapping.entity_id` absent (0125). Any Go read path
    # naming one of them answers 42P01/42703, which reaches the browser as a
    # 500 — the same shape the transcript route had before the chat tables
    # landed in the baseline.
    #
    # `-all-tenants` matches what the two other deployments of this binary
    # pass: deploy/scripts/standalone-stack.sh and the Helm pre-install hook in
    # deploy/helm/elitea/values.yaml. Both flags are idempotent — an applied
    # migration is skipped by version+checksum — so re-seeding re-runs nothing.
    echo "  → Running elitea-migrate -all-tenants (tenant history)…"
    run_elitea_migrate "tenant history (-all-tenants)" -all-tenants

    # ── postcondition: the tenant history reached EVERY tenant schema ────────
    #
    # Asserted against the migration ledger rather than narrated, and asserted
    # per project rather than in aggregate: `-all-tenants` applies the chain in
    # a loop and exits on the first failure, so a run that stopped halfway
    # leaves the projects it reached complete and the rest untouched.
    #
    # The expected number is DERIVED from the shipped chain, not restated. A
    # literal here would be the "all 47 tables" comment again — correct when
    # written, silently wrong at the next migration, and with no way to notice.
    # The image under test is built from this same tree, so the files on disk
    # are the files inside the container.
    TENANT_MIGRATIONS=$(find "${REPO_ROOT}/services/elitea-main/migrations/tenant" \
      -name '*.sql' -type f 2>/dev/null | wc -l | tr -d ' ')
    # A path that stopped resolving must not read as "nothing to check". This
    # gate has been defeated that way before (check-playwright-image-tag, #157):
    # the directory moved, the lookup found nothing, and the "nothing found →
    # OK" branch passed everything from then on.
    if [ "${TENANT_MIGRATIONS:-0}" -lt 1 ]; then
      echo "ERROR: found no tenant migrations under" >&2
      echo "  ${REPO_ROOT}/services/elitea-main/migrations/tenant" >&2
      echo "  The chain cannot be empty; the path has moved and this assertion" >&2
      echo "  would otherwise pass on every stack, migrated or not." >&2
      exit 1
    fi
    TENANT_LEDGER_GAPS=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
      SELECT COALESCE(string_agg(id::text || ':' || applied::text, ', ' ORDER BY id), '')
      FROM (
        SELECT p.id AS id,
               (SELECT COUNT(*)
                  FROM elitea_runtime.schema_migrations m
                 WHERE m.target_kind = 'tenant'
                   AND m.target_id = p.id::text) AS applied
        FROM centry.project p
        WHERE p.create_success = TRUE
      ) AS ledger
      WHERE applied <> ${TENANT_MIGRATIONS};")
    if [ -n "$TENANT_LEDGER_GAPS" ]; then
      echo "ERROR: the tenant migration history did not reach every tenant schema." >&2
      echo "  expected ${TENANT_MIGRATIONS} tenant migration(s) per project" >&2
      echo "  projects short of that (id:applied): ${TENANT_LEDGER_GAPS}" >&2
      echo "  A p_<id> schema left at the 001_initial.sql baseline is missing" >&2
      echo "  configuration_revisions, configuration_validation_projection and" >&2
      echo "  the 0124/0125 columns, and every route that names one answers 500." >&2
      echo "  If every project is short by the SAME small number, suspect a stale" >&2
      echo "  image instead: the expected count is read from this tree, the applied" >&2
      echo "  ones come from the chain embedded in the running elitea-main image." >&2
      echo "  Rebuild it (compose build / standalone-stack.sh build) and re-seed." >&2
      exit 1
    fi
    TENANT_SCHEMAS=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
      SELECT COUNT(*) FROM centry.project WHERE create_success = TRUE;")
    echo "  ✓ tenant history verified: ${TENANT_MIGRATIONS} migration(s) applied to all ${TENANT_SCHEMAS} tenant schema(s)."

    # ── postcondition: two database roles, as production runs them (#3488) ──
    # elitea-main serves as `elitea_app`, which owns nothing, has no CREATE on
    # the database and cannot change an audit row (shared 0374, 0381). Every
    # journey that provisions a project (e2e/fixtures/scratchProject.ts)
    # then runs its schema DDL through the owner pool. A stack that silently
    # fell back to one role would pass those journeys for the wrong reason.
    APP_ROLE_SHAPE=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
SELECT (SELECT count(*) FROM pg_class WHERE relowner = r.oid)
       || '|' || has_database_privilege(r.oid, current_database(), 'CREATE')
       || '|' || has_table_privilege(r.oid, 'centry.audit_events', 'INSERT')
       || '|' || has_table_privilege(r.oid, 'centry.audit_events', 'DELETE')
       || '|' || has_table_privilege(r.oid, 'centry.project', 'UPDATE')
  FROM pg_roles r WHERE r.rolname = 'elitea_app'" | tr -d '[:space:]')
    if [ "$APP_ROLE_SHAPE" != "0|false|true|false|true" ]; then
      echo "ERROR: the app role elitea_app does not have the production shape." >&2
      echo "  want owned=0|CREATE=false|audit INSERT=true|audit DELETE=false|project UPDATE=true" >&2
      echo "  got  ${APP_ROLE_SHAPE:-<no elitea_app role>}" >&2
      echo "  deploy/runtime/database-app-role.sql creates the role on a fresh volume;" >&2
      echo "  run \`e2e-stack.sh down\` (drops the volume) and \`up\` again." >&2
      exit 1
    fi
    echo "  ✓ elitea-main's database role is the DML-only app role (audit tables append-only)"

    # ── postcondition: the personas must actually resolve permissions ────────
    #
    # Every statement above is `ON CONFLICT DO NOTHING` over a `SELECT`, so a
    # row whose join finds nothing inserts nothing AND reports success. That is
    # exactly what happened on a fresh volume: `auth_core__project_user_role`
    # came out empty, `/auth/permissions/prompt_lib/1` returned `[]`, and the
    # entire UI came up with every create affordance disabled — with `seed`
    # having printed "Seed complete."
    #
    # A second `seed` run fixed it, and this comment used to read that as "the
    # signature of an ordering dependency". It was not. The cause was
    # 001_initial.sql seeding `auth_core__user` at an explicit id 1 without
    # advancing `auth_core__user_id_seq`: the first persona INSERT drew nextval
    # = 1, collided on the primary key, and was swallowed by psql; the second
    # drew 2 and landed. Re-running dragged the sequence past the collision,
    # which is why the bug could only ever be seen on a database created from
    # scratch — i.e. on CI, the first time the job actually ran (issue #154).
    # Fixed at the source in 001_initial.sql; this assertion is what caught it.
    #
    # Assert the end state rather than trusting the exit codes. A stack that
    # cannot authorise anything must fail here, loudly, instead of handing every
    # downstream journey a mystery.
    GRANTS=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
      SELECT COUNT(*)
      FROM auth_core__project_user_role pur
      JOIN auth_core__user u ON u.id = pur.user_id
      WHERE pur.project_id = '${DEFAULT_PROJECT}'
        AND u.email IN ('e2e-admin@autotest.local','e2e-member@autotest.local');")
    PERMS=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
      SELECT COUNT(*) FROM auth_core__project_role_permission WHERE project_id = '${DEFAULT_PROJECT}';")

    if [ "${GRANTS:-0}" -lt 2 ] || [ "${PERMS:-0}" -lt 1 ]; then
      echo "ERROR: seed did not grant both personas a project role." >&2
      echo "  project_user_role rows for the two personas: ${GRANTS:-0} (want 2)" >&2
      echo "  project_role_permission rows for the project: ${PERMS:-0} (want >0)" >&2
      echo "  Without these, /auth/permissions/prompt_lib/<project> returns [] and every" >&2
      echo "  create button in the app is permanently disabled." >&2
      exit 1
    fi
    echo "  ✓ RBAC verified: ${GRANTS} persona grant(s), ${PERMS} project permission(s)."

    # Same posture for the administration mode, and now for BOTH sides of it.
    #
    # The grants no longer come from this script — 001_initial.sql seeds them on
    # a fresh database and migrations/shared/0060_admin_central_rbac.sql
    # back-fills an existing one. So this assertion has a second job: if either
    # migration failed to run or failed to seed, `admin.auth.users` resolves
    # nowhere, and since the listing GET is gated the admin Users page is 403
    # for everyone. Asserted as the RESOLVED permission — the exact join
    # legacyrbac.PostgresResolver performs — not as "the rows were inserted".
    resolves_admin_users() {
      stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
        SELECT COUNT(DISTINCT rp.permission)
        FROM auth_core__user u
        JOIN auth_core__user_role ur ON ur.user_id = u.id
        JOIN auth_core__role r ON r.id = ur.role_id AND r.mode = 'administration'
        JOIN auth_core__role_permission rp ON rp.role_id = r.id
        WHERE u.email = '$1'
          AND rp.permission = 'admin.auth.users';"
    }
    ADMIN_PERMS=$(resolves_admin_users 'e2e-admin@autotest.local')
    MEMBER_PERMS=$(resolves_admin_users 'e2e-member@autotest.local')

    if [ "${ADMIN_PERMS:-0}" -lt 1 ]; then
      echo "ERROR: the admin persona does not resolve 'admin.auth.users' in administration mode." >&2
      echo "  Every /console/auth_users and /console/user_suspend request — READ and write —" >&2
      echo "  answers 403, so the admin Users page is empty for everyone. Check that" >&2
      echo "  001_initial.sql and shared/0060_admin_central_rbac.sql both applied." >&2
      exit 1
    fi
    # The negative half is what makes the difference a real authorisation
    # boundary. A migration that promoted "everyone who looks like an admin"
    # would hand it to the member persona and quietly delete the distinction the
    # admin journeys rest on — and now that the user LISTING is gated too, J33
    # asserts exactly this refusal over HTTP.
    if [ "${MEMBER_PERMS:-0}" -ne 0 ]; then
      echo "ERROR: the member persona resolves 'admin.auth.users' in administration mode." >&2
      echo "  The two personas must differ in SERVER-SIDE authorisation, not just in" >&2
      echo "  what the UI renders. Something granted the member an administration role." >&2
      exit 1
    fi

    # Same again for the Roles matrix (unit A14). Its READ is gated, so without
    # this grant the page is a 403 and the journey would be asserting against an
    # authorisation failure rather than against the matrix.
    ROLES_GRANT=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
      SELECT COUNT(DISTINCT rp.permission)
      FROM auth_core__user u
      JOIN auth_core__user_role ur ON ur.user_id = u.id
      JOIN auth_core__role r ON r.id = ur.role_id AND r.mode = 'administration'
      JOIN auth_core__role_permission rp ON rp.role_id = r.id
      WHERE u.email = 'e2e-admin@autotest.local'
        AND rp.permission IN ('configuration.roles.permissions.view',
                              'configuration.roles.permissions.edit');")
    if [ "${ROLES_GRANT:-0}" -lt 2 ]; then
      echo "ERROR: seed did not grant the admin persona the roles-matrix permissions." >&2
      echo "  resolved: ${ROLES_GRANT:-0} of 2" >&2
      exit 1
    fi

    echo "  ✓ administration RBAC verified: admin persona resolves admin.auth.users"
    echo "    (member does not) and the roles-matrix view/edit pair."

    # The built-in role personas (ADR-0059 R3.13a): six, each holding exactly
    # one role, the built-in one its row names. Asserted on the end state, as
    # the blocks above are: a persona with a second role, or none, would make
    # every persona journey test the wrong role.
    PERSONA_ROLES=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
      SELECT u.email || '=' || string_agg(r.name || '/' || r.mode, ',' ORDER BY r.name)
      FROM auth_core__user u
      LEFT JOIN auth_core__user_role ur ON ur.user_id = u.id
      LEFT JOIN auth_core__role r ON r.id = ur.role_id
      WHERE u.email IN ('e2e-global-admin@autotest.local', 'e2e-platform-admin@autotest.local',
                        'e2e-llm-manager@autotest.local', 'e2e-project-administrator@autotest.local',
                        'e2e-auditor@autotest.local', 'e2e-emergency@autotest.local')
      GROUP BY u.email ORDER BY u.email;")
    PERSONA_WANT='e2e-auditor@autotest.local=security_auditor/administration
e2e-emergency@autotest.local=emergency_access/administration
e2e-global-admin@autotest.local=super_admin/administration
e2e-llm-manager@autotest.local=llm_manager/administration
e2e-platform-admin@autotest.local=admin/administration
e2e-project-administrator@autotest.local=project_administrator/administration'
    if [ "$PERSONA_ROLES" != "$PERSONA_WANT" ]; then
      echo "ERROR: the built-in role personas do not each hold exactly their role." >&2
      echo "  got:" >&2
      echo "$PERSONA_ROLES" | sed 's/^/    /' >&2
      echo "  want:" >&2
      echo "$PERSONA_WANT" | sed 's/^/    /' >&2
      exit 1
    fi
    echo "  ✓ built-in role personas verified: six, one administration role each."

    # The two names that moved off the built-in `admin` role onto
    # e2e_admin_extras: the admin persona must still resolve both, and the
    # platform-admin persona (built-in `admin` alone) neither.
    resolves_extras() {
      stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
        SELECT COUNT(DISTINCT rp.permission)
        FROM auth_core__user u
        JOIN auth_core__user_role ur ON ur.user_id = u.id
        JOIN auth_core__role r ON r.id = ur.role_id AND r.mode = 'administration'
        JOIN auth_core__role_permission rp ON rp.role_id = r.id
        WHERE u.email = '$1'
          AND rp.permission IN ('admin.auth.users.super_admin', 'configuration.secrets.secret.list');"
    }
    ADMIN_EXTRAS=$(resolves_extras 'e2e-admin@autotest.local')
    PLATFORM_EXTRAS=$(resolves_extras 'e2e-platform-admin@autotest.local')
    if [ "${ADMIN_EXTRAS:-0}" -ne 2 ] || [ "${PLATFORM_EXTRAS:-0}" -ne 0 ]; then
      echo "ERROR: e2e_admin_extras is not where it belongs: the admin persona resolves" >&2
      echo "  ${ADMIN_EXTRAS:-0} of its two extra names (want 2), the platform-admin persona" >&2
      echo "  ${PLATFORM_EXTRAS:-0} (want 0, the built-in admin role is its declared set)." >&2
      exit 1
    fi
    echo "  ✓ admin persona keeps its two extra names; built-in admin holds neither."

    # The admin PROJECTS surface (unit A14). Its listing is gated, as the user
    # listing now is too, so a missing grant here is a 403 on the page itself
    # rather than a write that quietly fails — but the failure mode is the same
    # class, so it is asserted the same way: as the resolved permission, not as
    # an inserted row.
    PROJECT_PERMS=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
      SELECT COUNT(DISTINCT rp.permission)
      FROM auth_core__user u
      JOIN auth_core__user_role ur ON ur.user_id = u.id
      JOIN auth_core__role r ON r.id = ur.role_id AND r.mode = 'administration'
      JOIN auth_core__role_permission rp ON rp.role_id = r.id
      WHERE u.email = 'e2e-admin@autotest.local'
        AND rp.permission IN (
          'projects.projects.projects.view',
          'projects.projects.projects.edit',
          'configuration.users.users.create',
          'configuration.users.users.edit'
        );")
    if [ "${PROJECT_PERMS:-0}" -lt 4 ]; then
      echo "ERROR: seed did not grant the admin persona the four administration-mode" >&2
      echo "  project permissions (got ${PROJECT_PERMS:-0} of 4)." >&2
      echo "  Without them /console/projects/console answers 403 and the admin" >&2
      echo "  Projects page renders its load error instead of the table." >&2
      exit 1
    fi

    SEEDED_PROJECTS=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
      SELECT COUNT(*) FROM centry.project WHERE id IN ('$(test_guid 90001)', '$(test_guid 90002)', '$(test_guid 90003)');")
    if [ "${SEEDED_PROJECTS:-0}" -lt 3 ]; then
      echo "ERROR: seed did not create the three admin-projects fixture rows (got ${SEEDED_PROJECTS:-0})." >&2
      echo "  Journey 31 asserts the team/personal split and the suspended status against them;" >&2
      echo "  with only 'Default Project' present it could assert neither." >&2
      exit 1
    fi
    echo "  ✓ admin projects fixture verified: ${SEEDED_PROJECTS} project(s), ${PROJECT_PERMS}/4 permission(s)."

    # The suspension fixtures (issue #519). Asserted here rather than trusted,
    # for the reason every other block on this page is asserted: journey 28
    # would otherwise report "the row is not on the page", which reads as a
    # broken listing and not as a seed that wrote nothing. Both rows must
    # exist AND both must start Active, because that journey asserts the
    # Active precondition before it suspends.
    SUSPEND_FIXTURES=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc "
      SELECT COUNT(*) FROM auth_core__user
      WHERE email IN (
        'e2e-suspend-chromium@autotest.local',
        'e2e-suspend-webkit@autotest.local'
      ) AND suspended = false;")
    if [ "${SUSPEND_FIXTURES:-0}" -lt 2 ]; then
      echo "ERROR: seed did not leave the two suspension fixture users Active (got ${SUSPEND_FIXTURES:-0} of 2)." >&2
      echo "  Journey 28 suspends one of them. It must not suspend the member persona:" >&2
      echo "  a suspended principal answers 401 for every concurrent journey (issue #519)." >&2
      exit 1
    fi
    echo "  ✓ suspension fixtures verified: ${SUSPEND_FIXTURES}/2 active."

    # ── postcondition: publish the audit fixture's DAY to the test run (#214) ──
    #
    # One zone (above) stops the browser and the database disagreeing about when
    # a day STARTS. It does not stop them disagreeing about WHICH day it is: the
    # seed runs once, at the front of the run, and journey 29 asserts minutes or
    # hours later. A run that seeds at 23:59 and reaches that journey at 00:01
    # has four rows on yesterday and a page filtering on today, which is the
    # failure #214 reports and the one no clamp can reach — the two events are
    # simply on different days.
    #
    # So the seed states which day it wrote, and journey 29 pins its browser
    # clock to it (`page.clock.setFixedTime`). Neither side then reads the wall
    # clock at assertion time, and the window contains the rows by construction.
    #
    # The values are READ BACK from the rows, not recomputed here. A restatement
    # of the same expression would agree with a broken INSERT; this cannot.
    # `.playwright-state/` is where the run already keeps per-run provisioning
    # output (the persona storageState files), it is gitignored, and in CI it is
    # inside the directory the Playwright container mounts at /work. The path is
    # `AUDIT_FIXTURE_ANCHOR` in playwright.config.ts; a shell script cannot
    # import it, so the two must be changed together.
    APP_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
    AUDIT_FIXTURE_FILE="${APP_ROOT}/.playwright-state/audit-fixture.json"
    # Over stdin, not `-c`: psql does NOT interpolate `-v` variables into a `-c`
    # command string. Measured — `-c "… :'e2e_tz' …"` answers
    #   ERROR:  syntax error at or near ":"
    # so the zone would have had to be pasted in by the shell instead.
    AUDIT_FIXTURE=$(stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAq \
      -v ON_ERROR_STOP=1 -v e2e_tz="$E2E_TZ" <<'ENDFIXTURE'
SELECT json_build_object(
  'timeZone', :'e2e_tz',
  'rows', COUNT(*),
  'firstRow', MIN(timestamp),
  'lastRow', MAX(timestamp),
  'localDay', to_char(MIN(timestamp) AT TIME ZONE :'e2e_tz', 'YYYY-MM-DD')
)::text
FROM centry.audit_events
WHERE trace_id IN ('e2e-trace-alpha', 'e2e-trace-beta');
ENDFIXTURE
    )
    # `"rows":4` is the whole postcondition. An empty table answers
    # `{"rows":0,"firstRow":null,…}` — valid JSON, and a file journey 29 would
    # read and then fail against for a reason it could not name.
    case "$AUDIT_FIXTURE" in
      *'"rows" : 4'*|*'"rows":4'*) ;;
      *)
        echo "ERROR: the audit trail fixture did not write its four rows." >&2
        echo "  psql answered: ${AUDIT_FIXTURE:-<nothing>}" >&2
        echo "  Journey 29 asserts 2 traces over 4 spans against them; without the rows" >&2
        echo "  the page is correctly empty and the journey cannot tell that from a stub." >&2
        exit 1
        ;;
    esac
    mkdir -p "${APP_ROOT}/.playwright-state"
    printf '%s\n' "$AUDIT_FIXTURE" > "$AUDIT_FIXTURE_FILE"
    echo "  ✓ audit trail fixture verified and published: ${AUDIT_FIXTURE}"

    # ── DeepWiki: one wiki toolkit and one generated wiki (DWIKI-001..003) ───
    #
    # WHY THIS IS SEEDED AND NOT PRODUCED. Nothing in this service creates a
    # wiki toolkit row: `toolkitTypeSchemas` (internal/api/v2/toolkits) is a
    # hand-written map plus the pinned SDK snapshot, and neither carries a
    # provider-supplied type — that is the provider hub, ADR-0012 phase P3. And
    # nothing here can GENERATE a wiki either: this stack runs no DeepWiki
    # provider service, so every invocation would fail at the facade's mTLS hop.
    #
    # So the journey covers what this stack can actually serve — listing and
    # reading a wiki that already exists — and the wiki is put there the way
    # the provider would: objects in the artifact store, under the key layout
    # the provider writes and the browser reads.
    echo "  → Seeding a DeepWiki toolkit and one wiki…"

    # The toolkit. `type = 'wikis'` is the provider's own toolkit name
    # lowercased — the descriptor names it `Wikis` and the SPI addresses it as
    # `wikis` in /tools/{toolkit_name}/{tool_name}/invoke. entities/wiki's
    # WIKI_TOOLKIT_TYPE is the reader that has to agree with this line.
    #
    # `code_toolkit` is deliberately ABSENT. Following that reference needs a
    # github toolkit with a resolvable credential, and this stack has none; the
    # repository is set directly instead, which is the other branch of the same
    # resolver and the one a project without a code toolkit uses.
    seed_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -v ON_ERROR_STOP=1 >/dev/null <<'DEEPWIKI_SQL'
-- `owner_id` AND `author_id`, both NOT NULL. Measured against a running stack:
-- omitting owner_id fails with a null-constraint violation naming a column the
-- INSERT never mentioned, because the positional row it prints is the table's
-- order and not the statement's.
--
-- `max_tokens` is NOT seeded. The reason recorded here before is no longer
-- true and must not be copied: it said the read endpoint STRIPS the key,
-- because `isSensitiveSettingKey` matched the substring "token". Issue #705
-- replaced that substring rule with a whole-word rule
-- (services/elitea-main/internal/api/v2/toolkits/secret_settings_key.go), so
-- `max_tokens` and `toolkit_configuration_max_tokens` now survive every read
-- and only a credential is removed.
--
-- The key stays out of this fixture for a different reason:
-- src/widgets/deepwiki/api/wikiChatApi.ts reads it and puts it in
-- `llm_settings.max_tokens`, so seeding it changes the request every DeepWiki
-- journey sends. Seed it in a test that asserts that request, not here.
INSERT INTO :"schema_90200".elitea_tools (id, name, type, description, owner_id, author_id, settings)
VALUES (
    pg_temp.e2e_guid(9001),
    'E2E Wiki',
    'wikis',
    'Seeded by scripts/e2e-stack.sh for the DeepWiki journeys',
    pg_temp.e2e_guid(90200),
    :'first_user'::uuid,
    '{"repository": "acme/e2e-service", "branch": "main",
      "llm_model": "gpt-4o-mini", "code_toolkit": "00000000-0000-4000-8000-000000009010"}'::jsonb
)
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, name = EXCLUDED.name, settings = EXCLUDED.settings;

-- A SECOND wiki toolkit, for the journeys that MUTATE: generate, settings,
-- delete. Its repository is different, so the wiki the fixture runner
-- generates for it (acme--e2e-generated--main) never touches the seeded
-- read-only wiki above that DWIKI-001–003 and the quick-fix/edit journeys
-- read — spec files run in any order and in parallel.
INSERT INTO :"schema_90200".elitea_tools (id, name, type, description, owner_id, author_id, settings)
VALUES (
    pg_temp.e2e_guid(9002),
    'E2E Generated Wiki',
    'wikis',
    'Seeded by scripts/e2e-stack.sh for the DeepWiki generation journeys',
    pg_temp.e2e_guid(90200),
    :'first_user'::uuid,
    '{"repository": "acme/e2e-generated", "branch": "main",
      "llm_model": "gpt-4o-mini", "code_toolkit": "00000000-0000-4000-8000-000000009010"}'::jsonb
)
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, name = EXCLUDED.name, settings = EXCLUDED.settings;

-- A THIRD wiki toolkit, for the reader-tools journey (DWIKI-026, issue 3994
-- R5b). No objects are seeded for it: the journey writes two versions of
-- acme--e2e-compare--main itself (a comparison needs two, and the read-only
-- wiki above must keep exactly one), saves its settings through the form and
-- puts them back, and deletes what it wrote.
INSERT INTO :"schema_90200".elitea_tools (id, name, type, description, owner_id, author_id, settings)
VALUES (
    pg_temp.e2e_guid(9003),
    'E2E Compare Wiki',
    'wikis',
    'Seeded by scripts/e2e-stack.sh for the DeepWiki reader-tools journey',
    pg_temp.e2e_guid(90200),
    :'first_user'::uuid,
    '{"repository": "acme/e2e-compare", "branch": "main",
      "llm_model": "gpt-4o-mini", "code_toolkit": "00000000-0000-4000-8000-000000009010"}'::jsonb
)
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, name = EXCLUDED.name, settings = EXCLUDED.settings;

-- The DeepWiki permissions, on THIS project's roles. Migration 0106 grants
-- them centrally and to every project that had role overrides at migration
-- time; 90200 is created afterwards and copies project 1's overrides, which
-- predate 0106 too — so without these rows every facade call answers 403
-- (the standalone run of DWIKI-005 saw exactly that, on a member who is an
-- editor here). Project 1 gets them for the same reason.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT r.project_id, r.id, grant_row.permission
FROM auth_core__project_role r
JOIN (VALUES
    ('admin',  'models.applications.deepwiki.read'),
    ('editor', 'models.applications.deepwiki.read'),
    ('viewer', 'models.applications.deepwiki.read'),
    ('admin',  'models.applications.deepwiki.generate'),
    ('editor', 'models.applications.deepwiki.generate')
) AS grant_row(role_name, permission) ON grant_row.role_name = r.name
WHERE r.project_id IN (:'default_project'::uuid, pg_temp.e2e_guid(90200))
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

-- The repository toolkit `code_toolkit` names. THE FACADE REQUIRES IT: every
-- generate/ask resolves `configuration.parameters.code_toolkit` — an integer
-- naming a p_<project>.configuration row of a repository type — through the
-- project's vault before the request reaches the provider (credentials.go,
-- ADR-0022 decision 6). A toolkit without one cannot generate at all.
--
-- The token is a literal, not a {{secret.NAME}} reference: the unsecreter
-- leaves plain values as they are, and the fixture runner never clones, so
-- nothing ever presents it to GitHub.
INSERT INTO :"schema_90200".configuration
    (id, project_id, elitea_title, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
VALUES
    (pg_temp.e2e_guid(9010), pg_temp.e2e_guid(90200), 'e2e-github', 'github', 'toolkits',
     '{"base_url":"https://api.github.com","access_token":"e2e-not-a-real-token"}',
     '{}', false, true, 'user', NOW(), NOW())
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, section = EXCLUDED.section, data = EXCLUDED.data, updated_at = NOW();

-- The project's MODEL CATALOGUE row (`section = 'llm'`), for DWIKI-031
-- (issue 3990): the wiki chat's model picker offers "Default (<the toolkit's
-- model>)" and then this catalogue, and a choice goes out as `llm_model`,
-- which elitea-main checks against the same catalogue before it answers with
-- it. INV-012's row for project 90300 below is the same thing for Inventory.
INSERT INTO :"schema_90200".configuration
    (project_id, elitea_title, label, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
VALUES
    (pg_temp.e2e_guid(90200), 'e2e-deepwiki-model-llm', 'E2E-DEEPWIKI-MODEL', 'llm_model', 'llm',
     '{"name":"E2E-DEEPWIKI-MODEL"}',
     '{}', false, true, 'user', NOW(), NOW())
ON CONFLICT (elitea_title) DO UPDATE
    SET data = EXCLUDED.data, section = EXCLUDED.section, type = EXCLUDED.type,
        label = EXCLUDED.label, shared = false, status_ok = true, updated_at = NOW();

-- The PUBLIC project's model catalogue (#3962). The server's public project is
-- 99, so the catalogue the publish and model-grant journeys read
-- (`readCatalogueModels`, `/configurations/models/99`) is p_99's. It used to be
-- project 1's, which served these two rows; project 1 keeps them (the personal
-- token button and the model picker stand on them) and 99 gets the same two.
-- Copied rather than restated, so a change to project 1's rows reaches both.
INSERT INTO :"schema_99".configuration
    (project_id, elitea_title, label, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
SELECT pg_temp.e2e_guid(99), elitea_title, label, type, section, data, meta, shared, status_ok, source, NOW(), NOW()
FROM :"default_schema".configuration
WHERE elitea_title IN ('e2e-mock-model', 'e2e-mock-model-llm')
ON CONFLICT (elitea_title) DO UPDATE
    SET data = EXCLUDED.data, section = EXCLUDED.section, type = EXCLUDED.type,
        label = EXCLUDED.label, status_ok = true, updated_at = NOW();

-- The project vault the resolver opens to read that row. COPIED from
-- project-1 for the reason the personal-project clone above gives: the
-- blobs are Fernet, psql cannot mint them, and project-1's pair is a valid,
-- consistent, empty vault. A project with NO vault rows fails the whole
-- resolve ("vault that will not open" → ErrCredentialsUnavailable → 503),
-- which on screen is a Generate button that always fails.
INSERT INTO centry.secrets_key (id, data)
SELECT 'project-' || pg_temp.e2e_guid(90200)::text, data FROM centry.secrets_key WHERE id = 'project-' || :'default_project'
ON CONFLICT (id) DO NOTHING;
INSERT INTO centry.secrets_data (id, data)
SELECT 'project-' || pg_temp.e2e_guid(90200)::text, data FROM centry.secrets_data WHERE id = 'project-' || :'default_project'
ON CONFLICT (id) DO NOTHING;

-- The bucket the wiki objects live in. The artifacts surface refuses every
-- object route for a bucket with no row (requireBucket), so the objects below
-- would be invisible without it — a listing that answers 404 and reads on
-- screen as "you have no wikis".
INSERT INTO elitea_storage.buckets (project_id, name, display_name, bucket_type)
VALUES (pg_temp.e2e_guid(90200), 'wiki-artifacts', 'Wiki artifacts', 'local')
ON CONFLICT (project_id, name) WHERE deleted_at IS NULL DO NOTHING;
DEEPWIKI_SQL

    # The wiki objects, written straight into the object store.
    #
    # The physical layout is elitea-main's, not an invention:
    # `[prefix/]p/{project}/b/{bucket}/o/{key}` (internal/infra/storage/ref.go),
    # and this stack sets no STORAGE_KEY_PREFIX. The LISTING reads the store
    # directly (`h.store.List`) rather than elitea_storage.objects, so objects
    # placed here are listed; the bucket row above is what admits the request.
    WIKI_ID="acme--e2e-service--main"
    WIKI_TMP="$(mktemp -d)"
    mkdir -p "${WIKI_TMP}/${WIKI_ID}/wiki_pages/architecture"
    cat > "${WIKI_TMP}/${WIKI_ID}/wiki_manifest_1.json" <<WIKI_MANIFEST
{
  "schema_version": 1,
  "wiki_id": "${WIKI_ID}",
  "wiki_title": "E2E Service Wiki",
  "description": "A wiki seeded for the DeepWiki journeys.",
  "wiki_version_id": "1",
  "created_at": "2026-01-01T00:00:00Z",
  "canonical_repo_identifier": "acme/e2e-service",
  "repository": "acme/e2e-service",
  "branch": "main",
  "provider_type": "github",
  "commit_hash": "0123456789abcdef0123456789abcdef01234567",
  "pages": ["wiki_pages/architecture/router.md", "wiki_pages/architecture/request-flow.md", "wiki_pages/architecture/components.md"]
}
WIKI_MANIFEST
    # A page whose diagram does not parse: what the mermaid quick-fix journey
    # (DWIKI-007/008) repairs, saves over, and undoes — against a wiki that
    # exists before any generation has run on this stack.
    cat > "${WIKI_TMP}/${WIKI_ID}/wiki_pages/architecture/request-flow.md" <<'WIKI_PAGE'
# Request flow

The diagram below is deliberately broken. It exists so the quick fix has
something to repair.

```mermaid
graph TD
  A[Client] -->
```

After the diagram.
WIKI_PAGE
    cat > "${WIKI_TMP}/${WIKI_ID}/wiki_pages/architecture/router.md" <<'WIKI_PAGE'
# Router

The HTTP router is assembled in `internal/api/router.go`.

## Notes

This page is a seeded fixture. It exists so the DeepWiki journey can read a
wiki page that a provider would have written, on a stack that runs no provider.
WIKI_PAGE
    # Every citation form the engine writes, a code block with a `# From:`
    # header, a fenced `#` line that is not a heading, and a diagram that
    # parses: what the reader journey (DWIKI-021/022, issues 3986 and 3987)
    # clicks, navigates and zooms. The manifest's commit pins every link.
    cat > "${WIKI_TMP}/${WIKI_ID}/wiki_pages/architecture/components.md" <<'WIKI_PAGE'
# Components

The `Router` (L12-L40) in `<code_source: internal/api/router.go>` wires every route.
Handlers live in <code_source: internal/api/handlers.go:L5-L30>; the design is in <document_source: docs/architecture.md:L1-L20>.

## Request handling

```go
// From: <code_source: internal/api/router.go>
// Router.Handle (L20-L28)
func (r *Router) Handle() {}
```

```bash
# Not a heading
make run
```

### Middleware

Every request passes the middleware chain first.

## Request diagram

```mermaid
graph TD
  A[Client] --> B[Router]
  B --> C[Handler]
```

## Storage

Pages are stored as objects.
WIKI_PAGE

    # mktemp -d creates WIKI_TMP mode 0700, owned by this user. The rc
    # image runs as non-root (uid 100), which cannot read a 0700 dir
    # owned by another uid, so `rc cp` would fail with "Permission
    # denied" on the bind mount. Make the fixture tree readable first.
    chmod -R a+rX "${WIKI_TMP}"

    # `rc` is the tool the compose file already uses to create the S3 bucket
    # (rustfs-bucket-init), so this adds no new dependency to the stack.
    # stack_probe mounts WIKI_TMP at $PROBE_SRC (compose), or runs rc on the
    # host with PROBE_SRC=WIKI_TMP (native).
    stack_probe rustfs/rc:latest "${WIKI_TMP}" "
        rc alias set rustfs ${STACK_S3_ENDPOINT} elitea elitea-dev-secret >/dev/null &&
        rc cp --recursive \"\$PROBE_SRC/${WIKI_ID}\" rustfs/elitea-artifacts/p/$(test_guid 90200)/b/wiki-artifacts/o/${WIKI_ID}/ >/dev/null
      " || {
        echo "ERROR: could not write the seeded wiki objects into rustfs." >&2
        echo "  The DeepWiki journey would then find an empty bucket, which is" >&2
        echo "  indistinguishable on screen from a project with no wikis." >&2
        rm -rf "$WIKI_TMP"
        exit 1
      }
    rm -rf "$WIKI_TMP"

    # ── postcondition: the objects are READABLE through the API's own layout ──
    #
    # Not "rc reported success": a copy into the wrong prefix succeeds and
    # leaves the browser empty. This lists the exact prefix elitea-main derives
    # for (the DeepWiki project, bucket wiki-artifacts) and requires the manifest in it.
    WIKI_OBJECTS=$(stack_probe rustfs/rc:latest "" "
        rc alias set rustfs ${STACK_S3_ENDPOINT} elitea elitea-dev-secret >/dev/null &&
        rc ls --recursive rustfs/elitea-artifacts/p/$(test_guid 90200)/b/wiki-artifacts/o/ 2>/dev/null
      " || true)
    case "$WIKI_OBJECTS" in
      *wiki_manifest_1.json*) ;;
      *)
        echo "ERROR: the seeded wiki manifest is not under the prefix elitea-main reads." >&2
        echo "  Expected p/$(test_guid 90200)/b/wiki-artifacts/o/${WIKI_ID}/wiki_manifest_1.json" >&2
        echo "  rc listed: ${WIKI_OBJECTS:-<nothing>}" >&2
        exit 1
        ;;
    esac
    echo "  ✓ DeepWiki project $(test_guid 90200), toolkit $(test_guid 9001) and wiki ${WIKI_ID} seeded"

    # ── Inventory: two toolkits and one source (INV-001..010) ────────────────
    #
    # NOTHING IS PRE-SEEDED INTO THE BUCKET, and that is the difference from
    # the DeepWiki block above. A wiki is READ AS OBJECTS — the browser fetches
    # `wiki_manifest_1.json` through the artifacts API — so a stack with no
    # provider still needs the objects put there by hand. Every Inventory read
    # is an INVOCATION instead (`get_stats`, `search_graph`, `get_entity`, …),
    # and this stack DOES run a provider: `elitea-inventory` with
    # `ELITEA_INVENTORY_RUNNER=fixture`, whose canned graph
    # (services/elitea-subapp-host/internal/apps/inventory/run/fixture.go) is
    # what answers. So the browsing journeys need no graph in the bucket: the
    # six entities and five relations they assert on come from the runner.
    #
    # The bucket rows below are still required — `run_ingestion` UPLOADS
    # graph.json, sources_status.json and the checkpoint through the artifacts
    # surface, and `requireBucket` 404s every object route for a bucket with no
    # row (the same trap the DeepWiki block records).
    echo "  → Seeding two Inventory toolkits and their source…"

    seed_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -v ON_ERROR_STOP=1 >/dev/null <<'INVENTORY_SQL'
-- `type = 'inventory'` is the provider's own toolkit name lowercased, the way
-- the SPI addresses it in /tools/{toolkit_name}/{tool_name}/invoke. It is also
-- what `entities/inventory`'s INVENTORY_TOOLKIT_TYPE filters the project's
-- toolkit listing by, so a different spelling here empties `/inventory`.
--
-- `inventory_search` is deliberately NOT seeded as a second toolkit row. That
-- family is served by the SAME toolkit — the ask drawer sends `investigate` to
-- family `inventory_search` for toolkit 9101 — and a row of that type would
-- only add an entry to the chooser that owns no graph.
--
-- `owner_id` AND `author_id`, both NOT NULL: see the DeepWiki block's note.
INSERT INTO :"schema_90300".elitea_tools (id, name, type, description, owner_id, author_id, settings)
VALUES (
    pg_temp.e2e_guid(9101),
    'E2E Inventory',
    'inventory',
    'Seeded by scripts/e2e-stack.sh for the Inventory browsing journeys',
    pg_temp.e2e_guid(90300),
    :'first_user'::uuid,
    jsonb_build_object('bucket', 'inventory-graph', 'llm_model', 'gpt-4o-mini',
      'sources', jsonb_build_array(pg_temp.e2e_guid(9110)::text),
      'source_configs', jsonb_build_object(pg_temp.e2e_guid(9110)::text, jsonb_build_object('branch', 'main')))
)
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, name = EXCLUDED.name, settings = EXCLUDED.settings;

-- The MUTABLE one, for INV-009. Its bucket differs from 9101's so the objects
-- an ingestion lands can never overwrite anything a browsing journey reads —
-- spec files run in any order and in parallel, the same rule 9002 follows for
-- DeepWiki.
INSERT INTO :"schema_90300".elitea_tools (id, name, type, description, owner_id, author_id, settings)
VALUES (
    pg_temp.e2e_guid(9102),
    'E2E Inventory Mutable',
    'inventory',
    'Seeded by scripts/e2e-stack.sh for the Inventory ingestion journey',
    pg_temp.e2e_guid(90300),
    :'first_user'::uuid,
    jsonb_build_object('bucket', 'inventory-graph-mutable', 'llm_model', 'gpt-4o-mini',
      'sources', jsonb_build_array(pg_temp.e2e_guid(9110)::text),
      'source_configs', jsonb_build_object(pg_temp.e2e_guid(9110)::text, jsonb_build_object('branch', 'main')))
)
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, name = EXCLUDED.name, settings = EXCLUDED.settings;

-- An Inventory toolkit in the DeepWiki project 90200, for DWIKI-024: an
-- agent there attaches a wikis_query toolkit AND an inventory_search one over
-- this toolkit, and calls an Inventory read tool through the provider bridge
-- (#4008, #4015). The fixture runner answers read_file and search_code from
-- its canned files whatever the sources, so it names none. 90300's chooser
-- count (INV-001) is untouched: this row is another project's.
INSERT INTO :"schema_90200".elitea_tools (id, name, type, description, owner_id, author_id, settings)
VALUES (
    pg_temp.e2e_guid(9120),
    'E2E Inventory For Agents',
    'inventory',
    'Seeded by scripts/e2e-stack.sh for the DeepWiki agent journey (DWIKI-024)',
    pg_temp.e2e_guid(90200),
    :'first_user'::uuid,
    '{"bucket": "inventory-graph", "llm_model": "gpt-4o-mini", "sources": []}'::jsonb
)
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, name = EXCLUDED.name, settings = EXCLUDED.settings;

-- The Inventory permissions, on THIS project's roles. Migration 0108 grants
-- them centrally and to every project that had role overrides at migration
-- time; 90300 is created afterwards and copies project 1's overrides, which
-- predate 0108 too — so without these rows every facade call answers 403.
-- Project 1 gets them for the same reason. The read/invoke split is 0108's:
-- read for admin+editor+viewer, invoke for admin+editor.
INSERT INTO auth_core__project_role_permission (project_id, role_id, permission)
SELECT r.project_id, r.id, grant_row.permission
FROM auth_core__project_role r
JOIN (VALUES
    ('admin',  'models.applications.inventory.read'),
    ('editor', 'models.applications.inventory.read'),
    ('viewer', 'models.applications.inventory.read'),
    ('admin',  'models.applications.inventory.invoke'),
    ('editor', 'models.applications.inventory.invoke')
) AS grant_row(role_name, permission) ON grant_row.role_name = r.name
WHERE r.project_id IN (:'default_project'::uuid, pg_temp.e2e_guid(90200), pg_temp.e2e_guid(90300))
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

-- The source toolkit both Inventory toolkits name in `sources`. THE FACADE
-- REQUIRES IT: `run_ingestion` is one of the three ExpandingTools, and the
-- expander reads the source as a TOOLKIT row of an admitted type (a toolkit id
-- is a GUID, ADR-0068), expands the configuration that row names through the
-- project's vault, and only then the request reaches the provider
-- (internal/api/v2/inventory/sources.go). An id naming no row is refused with
-- 403 "not one of this Inventory toolkit's configured sources", and an id that
-- is not a GUID with 400 "cannot expand". The configuration row below is the
-- one the toolkit row references by title.
--
-- `github`, because SourceKinds wires exactly two types and its DefaultHost
-- (https://api.github.com) is what the stack's ELITEA_INVENTORY_GIT_ALLOWLIST
-- (`github.com,*.github.com`) admits. A type outside that pair, or a base_url
-- outside that allowlist, turns INV-009 into an egress refusal.
--
-- The token is a literal rather than a {{secret.NAME}} reference, for the
-- reason the DeepWiki row gives: the unsecreter leaves plain values alone, and
-- the fixture runner never clones, so nothing presents it to GitHub.
INSERT INTO :"schema_90300".configuration
    (id, project_id, elitea_title, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
VALUES
    (pg_temp.e2e_guid(9110), pg_temp.e2e_guid(90300), 'e2e-inventory-source', 'github', 'toolkits',
     '{"base_url":"https://api.github.com","access_token":"e2e-not-a-real-token"}',
     '{}', false, true, 'user', NOW(), NOW())
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, section = EXCLUDED.section, data = EXCLUDED.data, updated_at = NOW();

INSERT INTO :"schema_90300".elitea_tools (id, name, type, description, owner_id, author_id, settings)
VALUES (
    pg_temp.e2e_guid(9110),
    'E2E Inventory Source',
    'github',
    'Seeded by scripts/e2e-stack.sh as the source of the Inventory journeys',
    pg_temp.e2e_guid(90300),
    :'first_user'::uuid,
    '{"github_configuration": {"elitea_title": "e2e-inventory-source"},
      "repository": "acme/e2e-source", "active_branch": "main"}'::jsonb
)
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, name = EXCLUDED.name, settings = EXCLUDED.settings;

-- The project's MODEL CATALOGUE row (`section = 'llm'`), for INV-012: the Ask
-- panel's model picker offers "Default (<the toolkit's model>)" and then this
-- catalogue, and a choice is sent as `llm_model`, which elitea-main checks
-- against the same catalogue. Without a row here the picker offers only the
-- default and the journey has nothing to choose. The project-1 pair above
-- states why `llm` is a different section from the `models` credential.
INSERT INTO :"schema_90300".configuration
    (project_id, elitea_title, label, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
VALUES
    (pg_temp.e2e_guid(90300), 'e2e-inventory-model-llm', 'E2E-INVENTORY-MODEL', 'llm_model', 'llm',
     '{"name":"E2E-INVENTORY-MODEL"}',
     '{}', false, true, 'user', NOW(), NOW())
ON CONFLICT (elitea_title) DO UPDATE
    SET data = EXCLUDED.data, section = EXCLUDED.section, type = EXCLUDED.type,
        label = EXCLUDED.label, shared = false, status_ok = true, updated_at = NOW();

-- The project vault the resolver opens to read that row. Copied from
-- project-1: the blobs are Fernet, psql cannot mint them, and project-1's pair
-- is a valid, consistent, empty vault. A project with NO vault rows fails the
-- whole resolve (ErrCredentialsUnavailable → 503), which on screen is a "Run
-- ingestion" button that always fails.
INSERT INTO centry.secrets_key (id, data)
SELECT 'project-' || pg_temp.e2e_guid(90300)::text, data FROM centry.secrets_key WHERE id = 'project-' || :'default_project'
ON CONFLICT (id) DO NOTHING;
INSERT INTO centry.secrets_data (id, data)
SELECT 'project-' || pg_temp.e2e_guid(90300)::text, data FROM centry.secrets_data WHERE id = 'project-' || :'default_project'
ON CONFLICT (id) DO NOTHING;

-- One bucket per toolkit. `requireBucket` refuses every object route for a
-- bucket with no row, so an ingestion would run, compose its three artifacts
-- and fail on the upload — a run that streams six progress lines and then
-- reports a transport error.
INSERT INTO elitea_storage.buckets (project_id, name, display_name, bucket_type)
VALUES
    (pg_temp.e2e_guid(90300), 'inventory-graph', 'Inventory graph', 'local'),
    (pg_temp.e2e_guid(90300), 'inventory-graph-mutable', 'Inventory graph (mutable)', 'local')
ON CONFLICT (project_id, name) WHERE deleted_at IS NULL DO NOTHING;

-- ── postcondition, in SQL, because every one of these is silent on screen ──
--
-- A missing permission is a 403 the workspace renders as "this toolkit could
-- not be loaded"; a missing bucket is a 404 the ingestion reports as a
-- transport error; a missing source row is a 403 on the run. None of them can
-- be told apart from the other by a journey, so they are asserted here where
-- the failure names itself.
DO $inventory$
DECLARE
    toolkits INTEGER;
    grants INTEGER;
    buckets INTEGER;
    sources INTEGER;
    source_toolkits INTEGER;
    vaults INTEGER;
BEGIN
    EXECUTE format('SELECT count(*) FROM %I.elitea_tools WHERE id IN ($1, $2) AND type = ''inventory''',
                   pg_temp.e2e_schema(90300))
      INTO toolkits USING pg_temp.e2e_guid(9101), pg_temp.e2e_guid(9102);
    SELECT count(*) INTO grants
      FROM auth_core__project_role_permission
     WHERE project_id = pg_temp.e2e_guid(90300) AND permission LIKE 'models.applications.inventory.%';
    SELECT count(*) INTO buckets
      FROM elitea_storage.buckets
     WHERE project_id = pg_temp.e2e_guid(90300) AND name IN ('inventory-graph', 'inventory-graph-mutable');
    EXECUTE format('SELECT count(*) FROM %I.configuration WHERE id = $1 AND type = ''github''',
                   pg_temp.e2e_schema(90300))
      INTO sources USING pg_temp.e2e_guid(9110);
    EXECUTE format('SELECT count(*) FROM %I.elitea_tools WHERE id = $1 AND type = ''github''',
                   pg_temp.e2e_schema(90300))
      INTO source_toolkits USING pg_temp.e2e_guid(9110);
    SELECT count(*) INTO vaults
      FROM centry.secrets_key WHERE id = 'project-' || pg_temp.e2e_guid(90300)::text;

    IF toolkits <> 2 OR grants < 5 OR buckets <> 2 OR sources <> 1 OR source_toolkits <> 1 OR vaults <> 1 THEN
        RAISE EXCEPTION
            'Inventory seed incomplete: % toolkits (want 2), % grants (want >=5), % buckets (want 2), % sources (want 1), % source toolkits (want 1), % vaults (want 1)',
            toolkits, grants, buckets, sources, source_toolkits, vaults;
    END IF;
END
$inventory$;
INVENTORY_SQL

    echo "  ✓ Inventory project $(test_guid 90300), toolkits $(test_guid 9101) and $(test_guid 9102) and source $(test_guid 9110) seeded"
    echo "    (no graph objects: the fixture runner answers every read from its canned graph)"

    # ── the publish journeys' project-private model (project 90500) ─────────
    #
    # POSITION IS LOAD-BEARING, like the two blocks above: `p_90500` is created
    # by the `DO $schemas$` loop inside the seed SQL, so a row written into that
    # schema has to be written AFTER it. Placed with the project rows it would
    # fail on `relation "p_90500.configuration" does not exist` on a first seed.
    #
    # WHAT THIS ROW IS FOR. Publishing refuses an agent whose model belongs to
    # any project other than the public one — `llm_not_shared`, decided against
    # `llm_settings.model_project_id` alone (internal/api/v2/eliteacore/
    # handler.go) — and the pre-publish check raises the same finding as a
    # critical issue. Until now this rig held exactly ONE model and it lived in
    # the public project, so the refusal could only be provoked by naming a
    # project id that exists nowhere. That is a different test: it proves the
    # guard refuses an UNKNOWN project, not that it refuses a REAL private
    # model, and a guard that compared against "any project the caller can see"
    # would pass it.
    #
    # `shared = false` in a project that is not the public one is what makes it
    # private in the sense the catalogue means: `internal/infra/db/repos/
    # models.go` serves a project its OWN rows plus the public project's SHARED
    # rows, so this model is visible in 90500 and in no other project.
    echo "  → Seeding the project-private model in project $(test_guid 90500)…"

    seed_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -v ON_ERROR_STOP=1 >/dev/null <<'PUBLISH_SQL'
-- The MODEL CATALOGUE row, `section = 'llm'` — the section the picker and
-- `GET /configurations/models/{project}` read, and a different section from
-- the `models` credential row. The project-1 pair above states why the three
-- sections must not be conflated.
INSERT INTO :"schema_90500".configuration
    (project_id, elitea_title, label, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
VALUES
    (pg_temp.e2e_guid(90500), 'e2e-private-model-llm', 'E2E-PRIVATE-MODEL', 'llm_model', 'llm',
     '{"name":"E2E-PRIVATE-MODEL"}',
     '{}', false, true, 'user', NOW(), NOW())
ON CONFLICT (elitea_title) DO UPDATE
    SET data = EXCLUDED.data, section = EXCLUDED.section, type = EXCLUDED.type,
        label = EXCLUDED.label, shared = false, status_ok = true, updated_at = NOW();

-- ── postcondition, in SQL, because every one of these is silent on screen ──
--
-- A missing membership is a 403 the journey reads as "publish is broken"; a
-- missing permission row is the same 403 one layer down; a missing model row
-- makes the private-model refusal pass for the wrong reason — the id names
-- nothing rather than naming something private. None of them can be told apart
-- from the others by a journey, so they are asserted here, where the failure
-- names itself.
DO $publish$
DECLARE
    memberships INTEGER;
    grants INTEGER;
    private_models INTEGER;
    vaults INTEGER;
BEGIN
    SELECT count(*) INTO memberships
      FROM auth_core__project_user_role pur
      JOIN auth_core__user u ON u.id = pur.user_id
     WHERE pur.project_id = pg_temp.e2e_guid(90500)
       AND u.email IN ('e2e-member@autotest.local', 'e2e-admin@autotest.local');
    SELECT count(*) INTO grants
      FROM auth_core__project_role_permission
     WHERE project_id = pg_temp.e2e_guid(90500)
       AND permission IN ('models.applications.publish.post',
                          'models.applications.unpublish.post',
                          'models.applications.applications.create');
    EXECUTE format('SELECT count(*) FROM %I.configuration '
                   'WHERE elitea_title = ''e2e-private-model-llm'' AND section = ''llm'' AND shared = false',
                   pg_temp.e2e_schema(90500))
      INTO private_models;
    SELECT count(*) INTO vaults
      FROM centry.secrets_key WHERE id = 'project-' || pg_temp.e2e_guid(90500)::text;

    IF memberships <> 2 OR grants < 3 OR private_models <> 1 OR vaults <> 1 THEN
        RAISE EXCEPTION
            'publish tenancy seed incomplete: % memberships (want 2), % publish grants (want >=3), % private model(s) (want 1), % vault(s) (want 1)',
            memberships, grants, private_models, vaults;
    END IF;
END
$publish$;
PUBLISH_SQL

    echo "  ✓ Publish author project $(test_guid 90500) and its non-shared model seeded"

    # ── the one thing this seed cannot write, and the restart that writes it ──
    #
    # WHAT IS MISSING. Every project needs a `secrets_header_value` in its own
    # vault: it is the `X-SECRET` the expanded version-details read compares
    # against (`PATCH /elitea_core/version/prompt_lib/...`), which is the call
    # the SDK worker materializes a NESTED AGENT with, and it is the value the
    # API journeys authenticate that read with. A project without one refuses
    # every caller — 403 `This project has no secrets_header_value secret`.
    #
    # WHY SQL CANNOT WRITE IT. The value is sealed into the project's vault with
    # that project's Fernet key, and the one-minter rule puts every vault write
    # inside elitea-main (internal/api/v2/secrets). psql can write the blob only
    # by producing Fernet ciphertext, which it cannot do. So the seed writes the
    # EMPTY vault pair above and nothing else.
    #
    # WHY A RESTART IS THE WRITE. elitea-main runs
    # `BackfillProjectSecretsHeaderValues` before its listeners bind, over every
    # row of `centry.project`. On this stack it bound BEFORE this seed ran — at
    # `up`, against a database that had no `centry` schema at all — so the pass
    # it already did saw nothing. Restarting it here runs the pass over the rows
    # this seed has just written: project 1, the admin fixtures, the DeepWiki,
    # Inventory and publish projects, and any personal project a previous run
    # left behind (whose vault the block above has just reset to empty).
    #
    # WHAT DEPENDED ON THIS BEFORE. `e2e/auth.setup.ts` pre-minted project 1's
    # value through the API, best-effort, with the failure swallowed to a
    # console warning. That put a WRITE on the critical path of a screenshot:
    # a mint that failed for any reason of its own — a persona without
    # `configuration.secrets.secret.create`, a route not in the image under
    # test — left Settings > Secrets empty, and the run then reported a visual
    # diff on the Secrets page instead of the failed mint. The value is a
    # property of the stack, so the stack makes it, and the setup only asserts.
    stack_wrap_seeded_vault_keys stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea
    echo "  → Restarting elitea-main so the X-SECRET backfill reaches the seeded projects…"

    # The vault's digest, not its content: the blob is Fernet ciphertext with a
    # random IV, so "the pass wrote something" is exactly "the digest changed".
    # Read through a function because it is read once before and once per poll.
    project_one_vault_digest() {
      stack_psql "$POSTGRES_CONTAINER" -U elitea -d elitea -tAc \
        "SELECT md5(data) FROM centry.secrets_data WHERE id = 'project-${DEFAULT_PROJECT}';" 2>/dev/null \
        | tr -d '[:space:]'
    }

    VAULT_BEFORE=$(project_one_vault_digest || true)
    if [ -z "$VAULT_BEFORE" ]; then
      echo "ERROR: the default project has no vault row in centry.secrets_data." >&2
      echo "  The seed writes that pair itself (the 'centry secret vaults' block above)," >&2
      echo "  so its absence means the seed SQL did not reach that statement." >&2
      exit 1
    fi

    stack_restart elitea-main

    # The digest has to CHANGE, and waiting for the container to report healthy
    # is not the same assertion. The backfill runs before the listeners bind, so
    # a healthy container proves the pass finished — it does not prove the pass
    # reached project 1, and a pass that skipped it (a vault it cannot open, an
    # advisory lock another replica holds) logs a warning and returns success.
    # This is the postcondition the rest of the run depends on, so it is checked
    # rather than assumed.
    SECRET_DEADLINE=$(( $(date +%s) + 180 ))
    VAULT_AFTER="$VAULT_BEFORE"
    while [ "$VAULT_AFTER" = "$VAULT_BEFORE" ]; do
      if [ "$(date +%s)" -ge "$SECRET_DEADLINE" ]; then
        echo "ERROR: the default project's vault still holds no secrets_header_value after the restart." >&2
        echo "  elitea-main writes it in BackfillProjectSecretsHeaderValues" >&2
        echo "  (services/elitea-main/internal/api/v2/secrets/secrets_header_value.go)," >&2
        echo "  which runs before its listeners bind. Read that container's log for the" >&2
        echo "  'skipped' count: a vault it cannot open is reported there and nowhere else." >&2
        echo "  Without the value, every expanded version-details read for the default project is" >&2
        echo "  refused 403 and Settings > Secrets shows an empty table." >&2
        exit 1
      fi
      sleep 2
      VAULT_AFTER=$(project_one_vault_digest || true)
      [ -n "$VAULT_AFTER" ] || VAULT_AFTER="$VAULT_BEFORE"
    done
    echo "  ✓ the default project carries a secrets_header_value (written by the boot backfill)"

    # And it has to be SERVING again before the browser arrives. The same probe
    # the compose healthcheck runs, so "healthy" means here what it means there.
    HEALTH_DEADLINE=$(( $(date +%s) + 120 ))
    until stack_exec_main "$MAIN_CONTAINER" /elitea-main -healthcheck >/dev/null 2>&1; do
      if [ "$(date +%s)" -ge "$HEALTH_DEADLINE" ]; then
        echo "ERROR: elitea-main did not become healthy after the seed restart." >&2
        stack_ps --all >&2 || true
        exit 1
      fi
      sleep 2
    done
    echo "  ✓ elitea-main is serving again"

    echo "→ Seed complete."
    ;;

  sealed-break-glass)
    # The sealed break-glass journey (ADR-0059 R2.7c, #2601): sign in with a
    # sealed credential while the identity provider is DOWN.
    #
    #   ./scripts/e2e-stack.sh sealed-break-glass -- <the Playwright command>
    #
    # The journey (e2e/journeys/admin/break-glass.sealed.spec.ts, project
    # `sealed-break-glass`) runs in a container with no container runtime in
    # CI, so it cannot issue a credential in the Main container or stop the
    # mock identity provider itself. This verb does both around the command it
    # is given, and the spec asserts what the browser sees:
    #
    #   1. a person of its own (e2e-sealed@autotest.local, no role), and the
    #      break_glass section's sealed duration at its minimum, 1 minute, so
    #      the journey can wait out the expiry;
    #   2. `elitea-main break-glass issue` in the Main container, the operator
    #      path; the credentials (two: each works once, the second for the
    #      End now journey) go to the command as E2E_SEALED_CREDENTIAL and
    #      E2E_SEALED_CREDENTIAL_END, never to a file or the log;
    #   3. `stop oidc-mock`, so nothing the journey does can reach it;
    #   4. the command; then, from the database, the facts the browser cannot
    #      read: the two `started` admin.elevation events with the path
    #      `sealed` for that person, and their activation notice rows;
    #   5. ALWAYS (an EXIT trap, a failure included): oidc-mock started and
    #      answering again, and the duration row removed. Without the first,
    #      no later sign-in in this stack works.
    #
    # Compose only: the native supervisor cannot stop one service.
    shift
    [ "${1:-}" = "--" ] && shift
    if [ "$#" -eq 0 ]; then
      echo "Usage: $0 sealed-break-glass -- <playwright command…>" >&2
      exit 2
    fi
    if [ "$E2E_STACK" != compose ]; then
      echo "ERROR: sealed-break-glass needs E2E_STACK=compose: it stops oidc-mock, and the native supervisor stops no single service." >&2
      exit 2
    fi
    SEALED_MAIN=$(stack_container elitea-main "${E2E_PROJECT}.*elitea-main")
    SEALED_PG=$(stack_container postgres)
    if [ -z "$SEALED_MAIN" ] || [ -z "$SEALED_PG" ]; then
      echo "ERROR: could not locate the elitea-main or the postgres container. Is the stack up and seeded?" >&2
      exit 1
    fi
    SEALED_EMAIL="e2e-sealed@autotest.local"
    SEALED_OIDC="http://localhost:${E2E_OIDC_PORT:-9400}/.well-known/openid-configuration"
    sealed_psql() { stack_psql "$SEALED_PG" -v ON_ERROR_STOP=1 -U elitea -d elitea -qtA "$@"; }

    sealed_restore() {
      local status=$?
      trap - EXIT
      echo "→ Restoring the identity provider and the break_glass section…"
      stack_start_service oidc-mock >/dev/null 2>&1 || true
      local deadline=$(( $(date +%s) + 90 ))
      until curl -sf "$SEALED_OIDC" >/dev/null 2>&1; do
        if [ "$(date +%s)" -ge "$deadline" ]; then
          echo "ERROR: oidc-mock does not answer again after the sealed journey; later sign-ins in this stack fail." >&2
          status=1
          break
        fi
        sleep 2
      done
      sealed_psql -c "DELETE FROM centry.platform_config WHERE section = 'break_glass' AND key = 'sealed_default_minutes' AND updated_by = 'e2e-sealed-journey'" \
        || status=1
      exit "$status"
    }
    trap sealed_restore EXIT

    echo "→ Preparing the sealed break-glass journey…"
    SEALED_SINCE=$(sealed_psql <<ENDSQL
INSERT INTO auth_core__user (email, name) VALUES ('${SEALED_EMAIL}', 'E2E Sealed')
ON CONFLICT (email) DO NOTHING;
UPDATE auth_core__user SET suspended = false WHERE email = '${SEALED_EMAIL}';
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ('break_glass', 'sealed_default_minutes', '1'::jsonb, now() AT TIME ZONE 'UTC', 'e2e-sealed-journey')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value, updated_by = EXCLUDED.updated_by;
SELECT clock_timestamp();
ENDSQL
)
    # The credential is printed once, on stdout, on its own line.
    SEALED_ISSUE=$(stack_exec_main "$SEALED_MAIN" /elitea-main break-glass issue \
      --user "$SEALED_EMAIL" --label "e2e sealed journey" --expires 1d) || {
      echo "ERROR: elitea-main break-glass issue failed." >&2
      exit 1
    }
    E2E_SEALED_CREDENTIAL=$(printf '%s\n' "$SEALED_ISSUE" | grep -oE 'bg_[0-9a-f]{24}\.[0-9a-f]{64}' | head -n1 || true)
    unset SEALED_ISSUE
    if [ -z "$E2E_SEALED_CREDENTIAL" ]; then
      echo "ERROR: break-glass issue printed no credential of the form bg_<selector>.<verifier>." >&2
      exit 1
    fi
    # A second credential for the End now journey: each works once.
    SEALED_ISSUE=$(stack_exec_main "$SEALED_MAIN" /elitea-main break-glass issue \
      --user "$SEALED_EMAIL" --label "e2e sealed journey, end now" --expires 1d) || {
      echo "ERROR: elitea-main break-glass issue failed (the End now credential)." >&2
      exit 1
    }
    E2E_SEALED_CREDENTIAL_END=$(printf '%s\n' "$SEALED_ISSUE" | grep -oE 'bg_[0-9a-f]{24}\.[0-9a-f]{64}' | head -n1 || true)
    unset SEALED_ISSUE
    if [ -z "$E2E_SEALED_CREDENTIAL_END" ]; then
      echo "ERROR: break-glass issue printed no End now credential of the form bg_<selector>.<verifier>." >&2
      exit 1
    fi
    export E2E_SEALED_CREDENTIAL E2E_SEALED_CREDENTIAL_END
    echo "  ✓ sealed credential issued for ${SEALED_EMAIL} (the value is not printed)"

    stack_stop_service oidc-mock
    if curl -sf --max-time 3 "$SEALED_OIDC" >/dev/null 2>&1; then
      echo "ERROR: oidc-mock still answers after the stop; the journey would not prove anything." >&2
      exit 1
    fi
    echo "  ✓ oidc-mock is stopped"

    SEALED_STATUS=0
    "$@" || SEALED_STATUS=$?
    unset E2E_SEALED_CREDENTIAL E2E_SEALED_CREDENTIAL_END
    if [ "$SEALED_STATUS" -ne 0 ]; then
      echo "ERROR: the sealed break-glass journey failed (exit ${SEALED_STATUS})." >&2
      exit "$SEALED_STATUS"
    fi

    # What the journey must have left in the database: one started sealed
    # elevation of that person since the preparation, with its event and its
    # activation notices.
    SEALED_FACTS=$(sealed_psql -v since="$SEALED_SINCE" -v email="$SEALED_EMAIL" <<'ENDSQL'
WITH person AS (
    SELECT id FROM auth_core__user WHERE email = :'email'
), elevation AS (
    SELECT e.id FROM elitea_auth.admin_elevations e, person
    WHERE e.user_id = person.id AND e.path = 'sealed' AND e.started_at >= :'since'::timestamptz
)
SELECT (SELECT count(*) FROM elevation) || ' ' ||
       (SELECT count(*) FROM elitea_runtime.security_audit_outbox o, elevation
        WHERE o.event_type = 'ai.elitea.security.v1.admin.elevation'
          AND o.event -> 'data' ->> 'action' = 'admin.elevation.started'
          AND o.event -> 'data' -> 'elevation' ->> 'path' = 'sealed'
          AND o.event -> 'data' -> 'elevation' ->> 'elevation_id' = elevation.id::text) || ' ' ||
       (SELECT count(*) FROM elitea_auth.admin_access_notices n, elevation
        WHERE n.elevation_id = elevation.id AND n.kind = 'activation');
ENDSQL
)
    read -r SEALED_ELEVATIONS SEALED_EVENTS SEALED_NOTICES <<< "$SEALED_FACTS"
    if [ "${SEALED_ELEVATIONS:-0}" -ne 2 ] || [ "${SEALED_EVENTS:-0}" -ne 2 ] || [ "${SEALED_NOTICES:-0}" -lt 2 ]; then
      echo "ERROR: after the sealed journey the database holds ${SEALED_ELEVATIONS:-?} sealed elevation(s) of ${SEALED_EMAIL}," >&2
      echo "  ${SEALED_EVENTS:-?} 'started' event(s) with the path sealed and ${SEALED_NOTICES:-?} activation notice row(s);" >&2
      echo "  want exactly 2 (the expiry journey and the End now journey), exactly 2 and at least 2." >&2
      exit 1
    fi
    echo "  ✓ two sealed elevations, their 'started' events (path sealed) and ${SEALED_NOTICES} activation notice row(s)"
    ;;

  saml)
    # The SAML journeys (issue 3459): an ordinary SAML sign-in, and a
    # break-glass start whose re-authentication is a SAML ForceAuthn sign-in
    # through the same-site hop of #3178.
    #
    #   ./scripts/e2e-stack.sh saml -- <the Playwright command>
    #
    # The journeys (e2e/journeys/admin/saml/, project `saml`) register the
    # SAML provider themselves through the admin identity-provider API. This
    # verb does what a journey in a container cannot:
    #
    #   1. the `saml-idp` service started (compose profile `saml`; natively it
    #      always runs) and elitea-main recreated with E2E_COOKIE_SECURE=true:
    #      the SAML request cookie must be SameSite=None, and so Secure, to
    #      come back on the IdP's cross-site POST to the ACS;
    #   2. the journey's person, e2e-saml-emergency-<epoch>@autotest.local
    #      (new each run, handed over as E2E_SAML_PERSON), holding
    #      `emergency_access` and nothing else (the SAML sign-in journey
    #      provisions its own person, e2e-saml-user@autotest.local, by
    #      signing in);
    #   3. the command; then, from the database, what the browser cannot
    #      read: that person has exactly ONE session row, and the elevation
    #      started since the preparation is bound to that row's reference
    #      (the re-authentication renewed the session in place);
    #   4. ALWAYS (an EXIT trap, a failure included): elitea-main recreated
    #      with E2E_COOKIE_SECURE unset, healthy again, and the person's
    #      session rows removed. Without the first, the other journeys'
    #      storage states (no Secure cookie) would not be sent back.
    shift
    [ "${1:-}" = "--" ] && shift
    if [ "$#" -eq 0 ]; then
      echo "Usage: $0 saml -- <playwright command…>" >&2
      exit 2
    fi
    SAML_PG=$(stack_container postgres)
    if [ -z "$SAML_PG" ]; then
      echo "ERROR: could not locate the postgres container. Is the stack up and seeded?" >&2
      exit 1
    fi
    # A person of its own per run: an elevation an earlier failed run left
    # approved and unstarted cannot be withdrawn and would refuse this run's
    # request (409 elevation_request_pending); the audit rows stay as they are.
    SAML_EMAIL="e2e-saml-emergency-$(date +%s)@autotest.local"
    export E2E_SAML_PERSON="$SAML_EMAIL"
    SAML_STATUS_URL="http://127.0.0.1:${E2E_SAML_PORT:-9410}/status"
    saml_psql() { stack_psql "$SAML_PG" -v ON_ERROR_STOP=1 -U elitea -d elitea -qtA "$@"; }

    saml_restore() {
      local status=$?
      trap - EXIT
      echo "→ Restoring elitea-main (plain cookies) and removing the SAML person's sessions…"
      unset E2E_COOKIE_SECURE
      stack_recreate_wait elitea-main >/dev/null || {
        echo "ERROR: elitea-main is not healthy again after the SAML journeys; later journeys in this stack fail." >&2
        status=1
      }
      saml_psql -v email="$SAML_EMAIL" <<'ENDSQL' || status=1
DELETE FROM elitea_auth.browser_sessions s USING auth_core__user u
WHERE s.user_id = u.id AND u.email = :'email';
ENDSQL
      exit "$status"
    }
    trap saml_restore EXIT

    echo "→ Preparing the SAML journeys…"
    export E2E_COOKIE_SECURE=true
    if [ "$E2E_STACK" = native ]; then
      stack_recreate_wait elitea-main
    else
      stack_recreate_wait saml-idp elitea-main
    fi
    curl -sf --max-time 5 "$SAML_STATUS_URL" >/dev/null || {
      echo "ERROR: saml-idp does not answer ${SAML_STATUS_URL}." >&2
      exit 1
    }
    echo "  ✓ saml-idp answers; elitea-main runs with secure cookies"

    SAML_SINCE=$(saml_psql -v email="$SAML_EMAIL" <<'ENDSQL'
INSERT INTO auth_core__user (email, name) VALUES (:'email', 'E2E SAML Emergency')
ON CONFLICT (email) DO NOTHING;
UPDATE auth_core__user SET suspended = false WHERE email = :'email';
-- emergency_access and nothing else, in every mode; no session left over.
DELETE FROM auth_core__user_role assignment
USING auth_core__user u, auth_core__role r
WHERE assignment.user_id = u.id AND u.email = :'email' AND r.id = assignment.role_id
  AND NOT (r.name = 'emergency_access' AND r.mode = 'administration');
INSERT INTO auth_core__user_role (user_id, role_id)
SELECT u.id, r.id FROM auth_core__user u, auth_core__role r
WHERE u.email = :'email' AND r.name = 'emergency_access' AND r.mode = 'administration'
ON CONFLICT (user_id, role_id) DO NOTHING;
DELETE FROM elitea_auth.browser_sessions s USING auth_core__user u
WHERE s.user_id = u.id AND u.email = :'email';
SELECT clock_timestamp();
ENDSQL
)
    echo "  ✓ ${SAML_EMAIL} holds emergency_access and has no session"

    SAML_RUN=0
    "$@" || SAML_RUN=$?
    if [ "$SAML_RUN" -ne 0 ]; then
      echo "ERROR: the SAML journeys failed (exit ${SAML_RUN})." >&2
      exit "$SAML_RUN"
    fi

    # One session row for the person, and the elevation started since the
    # preparation bound to its reference: the re-authentication renewed the
    # session that requested it rather than writing a second one.
    SAML_FACTS=$(saml_psql -v since="$SAML_SINCE" -v email="$SAML_EMAIL" <<'ENDSQL'
WITH person AS (
    SELECT id FROM auth_core__user WHERE email = :'email'
), sessions AS (
    SELECT s.ref FROM elitea_auth.browser_sessions s, person WHERE s.user_id = person.id
), started AS (
    SELECT e.browser_session_ref FROM elitea_auth.admin_elevations e, person
    WHERE e.user_id = person.id AND e.requested_at >= :'since'::timestamptz AND e.started_at IS NOT NULL
)
SELECT (SELECT count(*) FROM sessions) || ' ' ||
       (SELECT count(*) FROM started) || ' ' ||
       (SELECT count(*) FROM started WHERE browser_session_ref IN (SELECT ref FROM sessions));
ENDSQL
)
    read -r SAML_SESSIONS SAML_STARTED SAML_BOUND <<< "$SAML_FACTS"
    if [ "${SAML_SESSIONS:-0}" -ne 1 ] || [ "${SAML_STARTED:-0}" -ne 1 ] || [ "${SAML_BOUND:-0}" -ne 1 ]; then
      echo "ERROR: after the SAML journeys ${SAML_EMAIL} has ${SAML_SESSIONS:-?} session row(s) and ${SAML_STARTED:-?} started" >&2
      echo "  elevation(s), ${SAML_BOUND:-?} of them bound to one of those rows; want exactly 1, 1 and 1." >&2
      exit 1
    fi
    echo "  ✓ one session row for ${SAML_EMAIL}, and the started elevation is bound to it"
    ;;

  logs)
    # Every service's log, for a failure that only the SERVER can explain.
    #
    # WHY THIS EXISTS. A journey failed with "Failed to load users." on the
    # screen after a write, and the job captured a screenshot, a video and an
    # accessibility tree — none of which can say whether the listing answered
    # 500, timed out, or was refused. The stack was torn down in the next step
    # and the answer went with it. A failure nobody can diagnose gets retried
    # until it passes, which is how a real defect becomes "flaky".
    #
    # Written to a FILE rather than the job log: `docker compose logs` for a
    # nine-service stack is tens of thousands of lines, and burying the
    # Playwright output under it costs more than it gives. The file is uploaded
    # beside the report.
    #
    # THE COMPOSE CALLS ARE NEVER FATAL, THE RESULT IS. This runs on the
    # failure path, and a compose call that fails the job it is diagnosing
    # would replace one unexplained failure with another — so `ps` and `logs`
    # each end in `|| true`. But the command as a whole exits non-zero when it
    # collected NOTHING: an unwritable output file, or zero log lines. Issue
    # #859: the output directory came back root-owned from the Playwright
    # container, `> "$OUT"` failed, `|| true` swallowed it, and "0 line(s)
    # collected" printed in green on every failed run for months. The caller
    # (ci-web-e2e.yml) keeps the job's outcome unchanged with
    # `continue-on-error`; the exit code is there so the step is VISIBLY
    # failed rather than quietly empty.
    #
    # APP_ROOT is set inside the `seed` branch, so it is derived here rather
    # than borrowed: a default that silently resolved to "." would write the
    # file next to wherever the caller happened to stand.
    LOGS_APP_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
    OUT="${2:-${LOGS_APP_ROOT}/playwright-results/stack-logs.txt}"
    mkdir -p "$(dirname "$OUT")" 2>/dev/null || true
    echo "→ Collecting stack logs into ${OUT}…"
    # Open the file FIRST, and loudly. This is the write that failed silently
    # in #859; the message names the likely cause so the fix is one step away.
    # (stderr is redirected FIRST: redirections apply left to right, and the
    # shell's own "Permission denied" for the `>` would otherwise print above
    # the message that explains it.)
    if ! : 2>/dev/null > "$OUT"; then
      echo "✗ stack logs: cannot write ${OUT}" >&2
      echo "  $(ls -ld "$(dirname "$OUT")" 2>&1)" >&2
      echo "  The Playwright container runs as root and leaves playwright-results/ root-owned;" >&2
      echo "  chown it back to the runner user before collecting (see ci-web-e2e.yml)." >&2
      exit 1
    fi
    {
      echo "=== compose ps ==="
      stack_ps 2>&1 || true
      echo
      echo "=== compose logs (--no-color, timestamps) ==="
    } >> "$OUT" 2>&1
    # Only the `compose logs` payload counts. The headers and `compose ps`
    # always print something (a column header for an empty project), so a
    # count over the whole file could never reach 0 and the warning below
    # would never fire.
    LOGS_HEADER_LINES="$(wc -l < "$OUT" | tr -d ' ')"
    LOGS_STDERR="$(mktemp)"
    stack_logs >> "$OUT" 2> "$LOGS_STDERR" || true
    LOGS_LINES=$(( $(wc -l < "$OUT" | tr -d ' ') - LOGS_HEADER_LINES ))
    if [ -s "$LOGS_STDERR" ]; then
      { echo; echo "=== compose logs stderr ==="; cat "$LOGS_STDERR"; } >> "$OUT"
    fi
    rm -f "$LOGS_STDERR"
    # The count is printed so a caller can tell "collected nothing" from
    # "collected and there was nothing wrong" — an empty file that nobody
    # noticed is the same dead end this command exists to remove.
    if [ "$LOGS_LINES" -eq 0 ]; then
      echo "⚠ stack logs: 0 lines collected — check container names / ownership" >&2
      echo "  project: ${E2E_PROJECT}  compose: ${COMPOSE_BIN}" >&2
      exit 1
    fi
    echo "  ✓ ${LOGS_LINES} line(s) collected"
    ;;

  *)
    echo "Usage: $0 {up|down|seed|logs [outfile]|sealed-break-glass -- <command…>|saml -- <command…>}" >&2
    exit 1
    ;;
esac
