#!/usr/bin/env bash
# The seed of the load test (ADR-0074 S0a) against a fresh standalone stack.
#
#   deploy/scripts/loadgen-seed.sh run           # stack up, seed twice, check, then down -v
#   deploy/scripts/loadgen-seed.sh run --keep    # leave the stack up afterwards
#
# TEST TOOLING. `loadgen seed` writes thousands of rows and may only be pointed
# at a disposable test installation; this script brings one up, fills it and
# throws it away. See apps/elitea-docs/src/content/docs/development/load-test.mdx.
#
# What it proves, in order:
#   1. the guard: a seed with a wrong confirmation is refused and writes nothing;
#   2. the seed fills the stack (users, projects, agents, conversations), and the
#      time it took is printed (and written to the job summary);
#   3. a second run with the same seed makes nothing and leaves the manifest as it was;
#   4. the manifest matches the counts, holds only GUIDs, is mode 0600, and three
#      users, asked with their own token, hold the conversations it lists.
#
# Variables (all optional):
#   LOADGEN_SCALE          size of the set: 1 is 5,000 users (0.01)
#   LOADGEN_CONVERSATIONS  conversations per user (3; the full set has 20)
#   LOADGEN_SEED           the seed of every name and id (7)
#   LOADGEN_CONCURRENCY    users seeded at the same time (4)
#   LOADGEN_ADMIN_EMAIL    the administrator the test identity provider signs in
#   STANDALONE_PROJECT, STANDALONE_PORT, E2E_OIDC_PORT, STANDALONE_SKIP_BUILD,
#   STANDALONE_OVERLAY: as deploy/scripts/native-conformance.sh
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
export STANDALONE_PROJECT="${STANDALONE_PROJECT:-elitea-loadgen}"
export STANDALONE_PORT="${STANDALONE_PORT:-8085}"
# The pool's native stack serves Main on 8080 only (deploy/native/standalone-full.mjs).
[ "${E2E_STACK:-compose}" = native ] && export STANDALONE_PORT=8080
export E2E_OIDC_PORT="${E2E_OIDC_PORT:-9400}"

SCALE="${LOADGEN_SCALE:-0.01}"
CONVERSATIONS="${LOADGEN_CONVERSATIONS:-3}"
SEED="${LOADGEN_SEED:-7}"
CONCURRENCY="${LOADGEN_CONCURRENCY:-4}"
ADMIN_EMAIL="${LOADGEN_ADMIN_EMAIL:-e2e-admin@autotest.local}"
ORIGIN="http://localhost:${STANDALONE_PORT}"
# The address the gateway reaches the mock model at inside the stack (compose and
# native alike name it llm-mock).
MODEL_API_BASE="http://llm-mock:8090"

stack() { "${REPO_ROOT}/deploy/scripts/standalone-stack.sh" "$@"; }

seed_flags() {
  printf '%s\n' --base-url "$ORIGIN" --admin-email "$ADMIN_EMAIL" --model-api-base "$MODEL_API_BASE" \
    --seed "$SEED" --scale "$SCALE" --conversations-per-user "$CONVERSATIONS" --concurrency "$CONCURRENCY"
}

run_seed() {
  WORK="$(mktemp -d "${TMPDIR:-/tmp}/loadgen-seed.XXXXXX")"
  trap 'rm -rf "$WORK"' RETURN
  echo "→ Building loadgen (a Go module of its own, outside go.work)…"
  (cd "${REPO_ROOT}/tools/loadgen" && GOWORK=off go build -o "${WORK}/loadgen" .)
  mapfile -t FLAGS < <(seed_flags)
  host="localhost:${STANDALONE_PORT}"

  echo "→ The guard refuses a seed that is not confirmed, and writes nothing…"
  if "${WORK}/loadgen" seed "${FLAGS[@]}" --manifest "${WORK}/refused.json" >"${WORK}/refused.txt" 2>&1; then
    echo "ERROR: the seed ran without the confirmation" >&2; exit 1
  fi
  grep -q "disposable-test-installation" "${WORK}/refused.txt" || { cat "${WORK}/refused.txt" >&2; echo "ERROR: the refusal does not say why" >&2; exit 1; }
  [ ! -e "${WORK}/refused.json" ] || { echo "ERROR: a refused seed wrote a manifest" >&2; exit 1; }

  echo "→ Plan and guard against the stack (dry run)…"
  "${WORK}/loadgen" seed "${FLAGS[@]}" --disposable-test-installation "$host" --manifest "${WORK}/plan.json" --dry-run | tee "${WORK}/plan.txt"
  read -r USERS PROJECTS AGENTS CONVS < <(sed -n 's/^plan: seed [0-9]*, \([0-9]*\) users, \([0-9]*\) projects, \([0-9]*\) agents, \([0-9]*\) conversations per user$/\1 \2 \3 \4/p' "${WORK}/plan.txt")
  [ -n "${USERS:-}" ] || { echo "ERROR: no plan line in the dry run" >&2; exit 1; }
  [ ! -e "${WORK}/plan.json" ] || { echo "ERROR: a dry run wrote a manifest" >&2; exit 1; }

  echo "→ Seeding ${USERS} users, ${PROJECTS} projects, ${AGENTS} agents, ${CONVS} conversations each…"
  first_start=$(date +%s)
  "${WORK}/loadgen" seed "${FLAGS[@]}" --disposable-test-installation "$host" --manifest "${WORK}/m1.json" | tee "${WORK}/run1.txt"
  first_seconds=$(( $(date +%s) - first_start ))

  echo "→ The same seed again: it must make nothing…"
  cp "${WORK}/m1.json" "${WORK}/m2.json"
  second_start=$(date +%s)
  "${WORK}/loadgen" seed "${FLAGS[@]}" --disposable-test-installation "$host" --manifest "${WORK}/m2.json" | tee "${WORK}/run2.txt"
  second_seconds=$(( $(date +%s) - second_start ))

  echo "→ Checking the manifest and the installation…"
  node "${REPO_ROOT}/tools/loadgen/check/seed-check.mjs" --manifest "${WORK}/m1.json" --again "${WORK}/m2.json" \
    --output "${WORK}/run2.txt" --users "$USERS" --projects "$PROJECTS" --agents "$AGENTS" --conversations "$CONVS" \
    --base-url "$ORIGIN"

  summary="loadgen seed: ${USERS} users, ${PROJECTS} projects, ${AGENTS} agents, ${CONVS} conversations each: first run ${first_seconds} s, second run ${second_seconds} s"
  echo "→ ${summary}"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '## Load test seed\n\n%s\n' "$summary" >>"$GITHUB_STEP_SUMMARY"
  fi
}

case "${1:-}" in
  run)
    KEEP=0
    [ "${2:-}" = "--keep" ] && KEEP=1
    cleanup() {
      status=$?
      if [ "$status" -ne 0 ]; then
        echo "→ Stack logs (${STANDALONE_PROJECT}) — the run exited ${status}:"
        STANDALONE_LOG_TAIL="${STANDALONE_LOG_TAIL:-200}" stack logs elitea-main 2>&1 || true
      fi
      if [ "$KEEP" -eq 0 ]; then
        echo "→ Tearing down ${STANDALONE_PROJECT}…"
        stack down -v >/dev/null 2>&1 || true
      fi
    }
    trap cleanup EXIT
    stack certs
    if [ "${STANDALONE_SKIP_BUILD:-0}" = "1" ]; then
      echo "→ STANDALONE_SKIP_BUILD=1: images were built and asserted by the caller; not rebuilding"
    else
      stack build
    fi
    stack up
    stack seed
    run_seed
    ;;
  *)
    sed -n '2,/^set -euo pipefail/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
    exit 2
    ;;
esac
