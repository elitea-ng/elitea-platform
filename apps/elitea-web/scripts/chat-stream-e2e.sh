#!/usr/bin/env bash
# Runs the chat definition-of-done journey (#284) against the FULL standalone
# stack — the only stack where an agent turn can happen at all.
#
#   apps/elitea-web/scripts/chat-stream-e2e.sh            # up + seed + run
#   apps/elitea-web/scripts/chat-stream-e2e.sh --keep     # leave the stack up
#   CHAT_STREAM_REPEAT=3 …/chat-stream-e2e.sh            # flake check
#   COMPOSE_PROFILES=real-llm LLM_PROVIDER=vllm LLM_API_BASE=http://llm-real:8090 \
#     LLM_MODEL=qwen3-0.6b LLM_EMBEDDING_MODEL=vllm/nomic-embed-text-v1.5 \
#     PLAYWRIGHT_PROJECT=chat-stream-real E2E_CHAT_MODEL=vllm/qwen3-0.6b \
#     …/chat-stream-e2e.sh                               # real-model lane
#
# The real-model lane changes nothing in this script's lifecycle: the LLM_*
# variables reach `seed-llm` through the environment every `run_stack` call
# inherits, COMPOSE_PROFILES reaches compose the same way, and the mock stays
# up beside the real model because `check` still asserts against it. What the
# lane DOES change is which Playwright project runs and which model name the
# specs expect (E2E_CHAT_MODEL), both forwarded below. See the `llm-real`
# service in deploy/docker-compose.standalone-full.yml for what this lane can
# and cannot assert.
#
# The worker is always the native Rust runtime: the Python worker was retired,
# and deploy/scripts/standalone-stack.sh applies the Rust overlay
# unconditionally. To run two stacks on one host, use a distinct
# CHAT_STREAM_PROJECT and CHAT_STREAM_PORT, and a distinct E2E_OIDC_PORT with
# them: oidc-mock's published port must EQUAL its container port (its issuer
# comes from the Host header), so the port cannot be remapped — but it can be
# moved on both sides at once, which is what that variable does. It defaults to
# 9400, so continuous integration, which sets nothing, is unchanged; the same
# name is what the E2E stack's compose file, apps/elitea-web/scripts/e2e-stack.sh,
# e2e/auth.setup.ts and e2e/fixtures/session.ts already read.
#
# Why not the E2E stack: `docker-compose.e2e-standalone.yml` has no runtime
# plane, no worker and no model backend, so the journey would fail there for a
# reason that has nothing to do with the code under test.
#
# The stack runs under its own compose project so it can never disturb one
# somebody else started, and the mock LLM is slowed to a human-visible token
# rate so "a partial answer was painted" is a deterministic observation rather
# than a race.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
WEB_DIR="${REPO_ROOT}/apps/elitea-web"

PROJECT="${CHAT_STREAM_PROJECT:-elitea-chatstream}"
PORT="${CHAT_STREAM_PORT:-8084}"
# Per-chunk delay for the mock. 400ms x the mock's word-per-chunk reply keeps
# the whole turn well under the journey's timeouts while making each token a
# separate paint — comfortably longer than a frame, so "a partial answer was
# rendered" is an observation rather than a race.
DELAY_MS="${MOCK_LLM_CHUNK_DELAY_MS:-400}"
KEEP=0
[ "${1:-}" = "--keep" ] && KEEP=1

cleanup() {
  # The exit status of whatever is unwinding, read FIRST: every command below
  # overwrites it.
  status=$?
  if [ "$status" -ne 0 ] && [ "${RECORDER_NOTE_READY:-0}" = "1" ]; then recorder_note || true; fi
  # `${CHECK_LOG:-}` because this function is installed before that variable
  # exists, and `set -u` would abort the trap itself on an early failure.
  rm -f "${CHECK_LOG:-}" 2>/dev/null || true
  # THE STACK'S OWN ACCOUNT OF A FAILURE, BEFORE THE TEARDOWN TAKES IT AWAY.
  #
  # This script owns the whole lifecycle, so a workflow step that runs after it
  # has no stack left to ask — and the browser artefacts cannot answer the
  # questions these journeys fail on. A turn that offered the model no tool
  # looks, in the report, exactly like a turn whose tool was never called: only
  # the worker says which, and only elitea-main says why it refused the call the
  # worker made. Measured cost of not having it: a whole investigation for one
  # refused sub-agent read (#850).
  #
  # `|| true` because a diagnostic that fails the run it is diagnosing replaces
  # one unexplained failure with another.
  if [ "$status" -ne 0 ]; then
    echo "→ Stack logs (${PROJECT}) — the run exited ${status}:"
    STANDALONE_PROJECT="$PROJECT" MOCK_LLM_CHUNK_DELAY_MS="$DELAY_MS" \
      "${REPO_ROOT}/deploy/scripts/standalone-stack.sh" logs 2>&1 || true
  fi
  # The tail above is bounded per service, so it covers the LAST spec of a
  # shard, not one that failed earlier in it — and a spec that failed and then
  # passed on retry ("flaky") exits 0 and gets no dump at all. The complete
  # logs of the services that decide a turn go into the report directory on
  # EVERY run (the workflow uploads it either way), so a failed or flaky turn
  # can be read by its timestamps. #1081's first run failed a chat journey
  # five minutes before the dump; a later run flaked one.
  #
  # The model gateway and the platform edge were two of them (#1082). The
  # `IS_ERROR:MOCK: ` flake is a model stream that ends CLEANLY after its first
  # content chunk with no `[DONE]` (worker: `model_gateway.incomplete_stream`)
  # while elitea-main and the mock log nothing. An abort at any hop reaches the
  # worker as an h2 RST_STREAM(INTERNAL_ERROR) through the edge (measured on
  # the edge proxy since removed, #1359), not as a clean end, so every hop
  # ended its response normally — and the only exits of the gateway's stream loop that end a
  # response without `[DONE]` or an error event are its `settleEarly` paths,
  # which log the reason. The edge's access log records how each hop's
  # response ended. Neither log was captured, so the cause could not be named.
  #
  # The report directory is written by the Playwright CONTAINER in CI, so it is
  # root's until the workflow's chown step; write through `sudo -n tee` when
  # it is not ours (a passwordless sudo, which the CI runner has).
  stack_logs="${WEB_DIR}/playwright-report/stack-logs.txt"
  mkdir -p "${WEB_DIR}/playwright-report" 2>/dev/null || true
  if [ -w "${WEB_DIR}/playwright-report" ]; then
    write_logs() { cat > "$stack_logs"; }
  else
    write_logs() { sudo -n tee "$stack_logs" >/dev/null; }
  fi
  STANDALONE_PROJECT="$PROJECT" MOCK_LLM_CHUNK_DELAY_MS="$DELAY_MS" STANDALONE_LOG_TAIL=all \
    "${REPO_ROOT}/deploy/scripts/standalone-stack.sh" logs elitea-worker elitea-main elitea-llm-gateway llm-mock ${TRACE_RECORDER_LOG_SERVICE:-} ${CHAT_STREAM_EXTRA_LOG_SERVICES:-} \
    2>&1 | write_logs || true
  if [ "$KEEP" -eq 0 ]; then
    echo "→ Tearing down ${PROJECT}…"
    STANDALONE_PROJECT="$PROJECT" MOCK_LLM_CHUNK_DELAY_MS="$DELAY_MS" \
      "${REPO_ROOT}/deploy/scripts/standalone-stack.sh" down -v >/dev/null 2>&1 || true
  else
    echo "→ Leaving ${PROJECT} up (--keep). Tear down with:"
    echo "   STANDALONE_PROJECT=${PROJECT} deploy/scripts/standalone-stack.sh down -v"
  fi
}
trap cleanup EXIT

# The project the journey runs (PLAYWRIGHT_PROJECT, set again below); the
# trace recorder is for the chat-stream project only.
PLAYWRIGHT_PROJECT_FOR_TRACE="${PLAYWRIGHT_PROJECT:-chat-stream}"

run_stack() {
  STANDALONE_PROJECT="$PROJECT" STANDALONE_PORT="$PORT" MOCK_LLM_CHUNK_DELAY_MS="$DELAY_MS" \
    "${REPO_ROOT}/deploy/scripts/standalone-stack.sh" "$@"
}

# The CI trace recorder (ADR-0058 E8.4, issue 2437): on the compose backend,
# deploy/docker-compose.trace-recorder.yml makes the stack's collector write
# every span to CHAT_TRACE_RECORDER_FILE, and after the journey
# scripts/ci/assert-chat-trace.mjs checks the trace chat.trace.spec.ts made.
# The file exporter does not create its file and the collector image has no
# shell, so the file is made here, writable by the collector's user. On the
# native backend (E8.21b, issue 3412) the collector's stand-in,
# deploy/e2e-span-recorder, writes the same format to the file
# deploy/native/standalone-full.mjs passes it from CHAT_TRACE_RECORDER_FILE:
# no overlay there. CHAT_TRACE_RECORDER=0 turns the recorder off on both.
# Every run_stack call must see the same overlays and file, so this comes
# first.
TRACE_RECORDER=0
if [ "${CHAT_TRACE_RECORDER:-1}" = "1" ] && [ "$PLAYWRIGHT_PROJECT_FOR_TRACE" = "chat-stream" ]; then
  CHAT_TRACE_RECORDER_FILE="${CHAT_TRACE_RECORDER_FILE:-$(mktemp "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/chat-trace-spans.XXXXXX")}"
  : > "$CHAT_TRACE_RECORDER_FILE"
  chmod 0666 "$CHAT_TRACE_RECORDER_FILE"
  export CHAT_TRACE_RECORDER_FILE
  if [ "${E2E_STACK:-compose}" != "native" ]; then
    export STANDALONE_OVERLAY="${STANDALONE_OVERLAY:+${STANDALONE_OVERLAY} }${REPO_ROOT}/deploy/docker-compose.trace-recorder.yml"
  fi
  TRACE_RECORDER=1
fi

# The browser-to-provider trace journey (ADR-0058 E8.21, issue 2693,
# e2e/observability/chat-trace.spec.ts) reads the same file from Playwright,
# named by E2E_TRACE_SPANS_FILE. The host run reads it where it is; the
# container run gets it mounted read-only at a fixed path. With no recorder
# nothing is named, and the journey is skipped.
TRACE_SPANS_HOST_ENV=()
TRACE_SPANS_CONTAINER_ARGS=()
if [ "$TRACE_RECORDER" = "1" ]; then
  TRACE_SPANS_HOST_ENV=("E2E_TRACE_SPANS_FILE=${CHAT_TRACE_RECORDER_FILE}")
  TRACE_SPANS_CONTAINER_ARGS=("-v" "${CHAT_TRACE_RECORDER_FILE}:/var/elitea-trace/spans.jsonl:ro" "-e" "E2E_TRACE_SPANS_FILE=/var/elitea-trace/spans.jsonl")
fi

echo "→ Runtime PKI + secrets (idempotent)…"
run_stack certs

echo "→ Bringing up ${PROJECT} on :${PORT} (worker=rust, profiles=${COMPOSE_PROFILES:-none}, mock chunk delay ${DELAY_MS}ms)…"
# `up` reuses an image that already exists, so a source change lands only if
# the build is asked for explicitly. That is not a nicety here: the whole
# incremental-render assertion depends on the mock's per-chunk delay actually
# running, and a stale mock streams the reply in one burst — which reads as
# "the UI does not stream" rather than "the harness did not slow anything
# down". Measured: chunk frames 33ms apart with the delay set to 600.
#
# STANDALONE_SKIP_BUILD=1 is set by the continuous-integration jobs, which
# have already put every image in the local store and asserted each one is
# there: pulled by digest from ci-web-e2e.yml's build-once jobs
# (.github/actions/pull-stack-images), or — on a fork pull request — built in
# the job (.github/actions/build-stack-images). Running `compose build` again
# here would rebuild them from scratch on the daemon's own builder,
# cache-less — the cost those actions exist to remove. Locally the variable is unset and the build
# runs, for the reason above.
if [ "${STANDALONE_SKIP_BUILD:-0}" = "1" ]; then
  echo "→ STANDALONE_SKIP_BUILD=1: images were built and asserted by the caller; not rebuilding"
else
  run_stack build
fi
# `up` exits non-zero when a service declares no healthcheck even though the
# stack is fine, so readiness is asserted below rather than taken from it.
run_stack up || true

echo "→ Waiting for the app to answer on :${PORT}…"
for _ in $(seq 1 60); do
  if curl -sf -o /dev/null "http://localhost:${PORT}/app/"; then break; fi
  sleep 2
done
curl -sf -o /dev/null "http://localhost:${PORT}/app/" || {
  echo "ERROR: the stack never served /app/ on :${PORT}" >&2
  exit 1
}

# The native recorder has no health check (compose's collector has none, and
# the native table mirrors it): a recorder that did not start would read,
# much later, as a turn with no spans. Ask it once here, and fail the leg
# naming it.
if [ "$TRACE_RECORDER" = "1" ] && [ "${E2E_STACK:-compose}" = "native" ]; then
  recorder_up=0
  for _ in $(seq 1 15); do
    if curl -sf -o /dev/null "http://otel-collector:4318/healthz"; then recorder_up=1; break; fi
    sleep 1
  done
  if [ "$recorder_up" != "1" ]; then
    echo "ERROR: the native trace recorder (otel-collector, deploy/e2e-span-recorder) does not answer on otel-collector:4318; see its log in the native stack state" >&2
    exit 1
  fi
  echo "→ The native trace recorder records to ${CHAT_TRACE_RECORDER_FILE}"
  # Its log joins the stack logs the exit trap writes (playwright-report/stack-logs.txt).
  TRACE_RECORDER_LOG_SERVICE=otel-collector
fi

# native_recorder_alive: on the native backend, whether the recorder still
# answers. A recorder that died mid-run leaves a trace with no spans; the
# failure then names the recorder, not the producers.
native_recorder_alive() {
  [ "${E2E_STACK:-compose}" != "native" ] && return 0
  curl -sf -o /dev/null --max-time 5 "http://otel-collector:4318/healthz"
}

run_stack seed
run_stack seed-runtime
run_stack seed-llm
# CHAT_STREAM_EXTRA_SEEDS: further standalone-stack.sh seed subcommands a
# caller needs, space-separated, run in order after the three above. The
# DeepWiki real-engine runner on the native engine names
# `seed-deepwiki-public` here. Empty for every other caller.
for extra_seed in ${CHAT_STREAM_EXTRA_SEEDS:-}; do
  run_stack "$extra_seed"
done

# ── Assert the stack before driving it (#368) ────────────────────────────────
#
# `check` holds the repository's only runtime proof of the #326 identity-header
# strip (an edge middleware, and since #1359 elitea-main's own
# StripClientIdentityHeaders): it forges an X-Auth-ID and requires 401 or 403, it
# requires a real personal access token on the SAME route to answer 200 and to
# echo its own user, and it requires a forged header not to override a genuine
# bearer. Those assertions existed and no continuous-integration job ran them,
# so deleting the middleware from an edge file passed every gate.
#
# This script runs `check` rather than a new workflow job. The full standalone
# stack is the only stack the assertions can run against, this script is the
# only thing in continuous integration that stands one up, and building it takes
# about six minutes. A second job would pay that cost again for the same
# assertions.
#
# KNOW WHAT THAT BUYS AND WHAT IT DOES NOT. The check now starts exactly where
# the `chat-stream-rust` job in .github/workflows/ci-web-e2e.yml starts: on every
# pull request that touches deploy/**, services/elitea-main/**,
# apps/elitea-web/**, docker-bake.hcl or that workflow file.
# The compose files live under deploy/, so an edit to one starts it. A pull
# request that touches none of those paths does not start it — a workflow-only
# or docs-only change, for instance. The static gates in
# services/elitea-main/tests/deployedge/ cover that gap: the No Binaries
# workflow is not path-filtered and runs them on every pull request.
#
# It runs BEFORE the journey on purpose. Every assertion in `check` is a
# precondition of an agent turn — the mTLS listeners, the worker's consumer
# registration, the active personal access token, the model hop. When one of
# them is broken, the journey fails too, with a message about a button.
echo "→ Asserting the stack (gateway mTLS, runtime plane, #326 edge strip)…"
# An explicit template, not `mktemp -t <prefix>`: BSD mktemp reads that form as
# a prefix and GNU mktemp reads it as a template that needs its own X's, so the
# short form works on one platform and fails on the other. This repository has
# already been bitten by that difference.
CHECK_LOG="$(mktemp "${TMPDIR:-/tmp}/chat-stream-check.XXXXXX")"
# `--allow-skips` is a STATED choice, and it is stated here rather than assumed
# inside `check` (#429). This journey seeds the chat plane and not the index
# plane, so `check`'s index-toolkit assertion cannot run. On the real-model
# lane (LLM_PROVIDER=vllm at llm-real) two more are given up, and `check`
# names each: the embedding-path check and the elitea-sdk client check both
# assert against llm-mock's request journal, nonce echo and 1536-wide
# vectors, which a real upstream does not produce; the hops themselves are
# still asserted (completion, vector width, model list). Since #429 an
# unmeasured assertion exits non-zero by default, which is right for an operator
# and wrong for this caller alone.
#
# The flag accepts a SKIP. It does not accept a FAILURE: `check` still exits
# non-zero on any failed assertion, and the loop below still requires the three
# #326 lines by name. Do not add `--allow-skips` anywhere the caller has not
# written down which assertion it gives up, and why.
#
# It does not accept a MISSING assertion either (#422). `check` states how many
# assertions it makes, and a run that reports fewer results than that exits
# non-zero whatever this flag says. That rule matters most on this path: one
# guard inside `check` stands for eleven assertions and raises a single skip, so
# without the count this caller would accept eleven unmeasured assertions as
# one stated skip.
# CHAT_STREAM_SKIP_CHECK: a caller that REPLACES the LLM mock (the DeepWiki
# real-engine runner puts a deterministic engine stub at llm-mock:8090) cannot
# run `check` — its completion, journal and SDK assertions are written against
# the mock's own protocol and fail against any other upstream. That caller
# says so by name, here, and gets the journey alone; every other caller keeps
# the full assertion set.
if [ -n "${CHAT_STREAM_SKIP_CHECK:-}" ]; then
  echo "→ Skipping the stack check (CHAT_STREAM_SKIP_CHECK=${CHAT_STREAM_SKIP_CHECK}: the LLM mock is replaced on this stack)."
else
  if ! run_stack check --allow-skips 2>&1 | tee "$CHECK_LOG"; then
    echo "ERROR: the standalone stack failed its own check; see the output above" >&2
    exit 1
  fi

  # A passing `check` is NOT proof that the header-strip case ran. Every one of
  # its three assertions sits behind `if [ -z "$spoof_uuid" ] … SKIPPED`, and a
  # seeding change that leaves no personal access token turns all three into
  # printed skips while `check` still exits 0. That is this repository's recurring
  # defect: a gate that stops gating and reports success. Require the three
  # success lines by name.
  for marker in \
    "forged X-Auth-ID alone is rejected" \
    "a real PAT still authenticates through the middleware" \
    "a forged X-Auth-ID cannot override a genuine bearer"
  do
    # Reads a FILE and not a pipe, so grep -q cannot make the producer die of
    # SIGPIPE under `set -o pipefail` — the inversion documented in
    # standalone-stack.sh.
    if ! grep -qF "$marker" "$CHECK_LOG"; then
      echo "ERROR: the #326 edge header-strip assertion did not run." >&2
      echo "       Expected this line in the check output: ${marker}" >&2
      echo "       A skipped assertion proves nothing. Fix the seeding, or fix" >&2
      echo "       the check — do not delete this guard." >&2
      exit 1
    fi
  done
  echo "→ The #326 edge header-strip assertions all ran and passed."
fi

echo "→ Running the chat-stream journey…"
cd "$WEB_DIR"
# Built as a flat string, not an array: macOS ships bash 3.2, where expanding
# an EMPTY array under `set -u` is an "unbound variable" error rather than
# nothing — the failure this script hit on its first real run.
REPEAT_ARGS=""
[ -n "${CHAT_STREAM_REPEAT:-}" ] && REPEAT_ARGS="--repeat-each ${CHAT_STREAM_REPEAT}"

# ── PLAYWRIGHT_SHARD — the only lever this lane has on its wall time ─────────
#
# `--workers=1` above is not negotiable (see its note: four concurrent replay
# streams per principal, and every spec signs in as the same persona), so the
# project's ~21 min of turn time is SERIAL inside one job and the only way to
# shorten it is to put fewer specs in each job. Sharding across runners does
# that: each shard brings up its own standalone stack from the shared bake
# cache and runs its slice at one worker, exactly as before.
#
# Unset — every local run, and the real-model lane — is the whole project in
# one pass, which is the behaviour this script has always had.
#
# PWTEST_SHARD_WEIGHTS rides along because `--shard` alone splits by TEST
# COUNT, and this project's per-spec cost spans three orders of magnitude
# (0.1 s to 5.4 min). Forwarded into the container by NAME for the reason the
# LIVE_ENV_ARGS note gives: `docker run` starts from an EMPTY environment, so
# a value exported on the host reaches the host path and silently not the
# container path — and a silently unweighted shard is simply a slower run, not
# a failing one, which is the shape that never gets noticed.
SHARD_ARGS=""
[ -n "${PLAYWRIGHT_SHARD:-}" ] && SHARD_ARGS="--shard=${PLAYWRIGHT_SHARD}"

# E2E_REUSE_STACK=1 stops Playwright's own `webServer` from trying to bring up
# the E2E stack: the stack this journey needs is already up, and that hook
# points at a different compose file entirely.
#
# When PLAYWRIGHT_CONTAINER_IMAGE is set (ci-web-e2e.yml sets it), the tests run
# inside the pinned Playwright container instead of on the host — the same
# mechanism and reasons as that workflow's `e2e` job: the image ships the
# browsers AND their system libraries, so `npx playwright install --with-deps`
# (whose cost is mostly apt fetching ~114 MB the runner then throws away)
# disappears entirely. `--network host` because the stack is up on the HOST; a
# container on the default bridge could not reach localhost:${PORT}. No
# `--user`: playwright-core adds `--no-sandbox` itself when it detects uid 0.
#
# The image TAG is deliberately not written here: it must live in the workflow,
# because scripts/check-playwright-image-tag.mjs only scans .github/workflows/
# when it asserts every container tag matches the pinned @playwright/test — a
# tag hardcoded in this script would escape that gate. Locally the variable is
# normally unset and the host npx path runs; set CONTAINER_BIN=podman alongside
# the image to use the container path off-runner.
#
# ── `--workers=1` is the thing that makes this project serial ────────────────
#
# elitea-main admits FOUR concurrent replay streams per principal
# (services/elitea-main/internal/api/v2/executions/events_admission.go), and
# every chat-stream spec signs in as the same chat persona. Each holds an
# execution stream for the length of a turn while the app also holds its
# notifications stream, so running the specs against each other sits on that
# budget and answers 429 — a failure that reads as "the browser cannot read the
# stream", i.e. as a statement about the feature rather than about the harness.
#
# `fullyParallel: false` on the project in playwright.config.ts does NOT
# achieve this and must not be mistaken for it: it orders tests WITHIN a file,
# and each chat-stream spec holds exactly one test in a file of its own, so the
# config's `workers: 4` under CI still started all three files at once. The
# worker count is the only lever that crosses files, it cannot be set
# per-project in the config, and this script is the single entry point every
# run goes through — the ci-web-e2e.yml job (`chat-stream-rust`) invokes it
# with no Playwright flags of its own. So the pin lives here, once.
# Which Playwright project to run against the stack. `chat-stream` is the
# original; `deepwiki-stack` (scripts/deepwiki-e2e.sh) reuses everything
# above it — the same stack, seeds and assertions — for the provider-backed
# DeepWiki journeys.
PLAYWRIGHT_PROJECT="${PLAYWRIGHT_PROJECT:-chat-stream}"
# E2E_CHAT_MODEL names the model the specs expect the picker to offer. Unset
# or empty, the specs default to the mock's name (they read it with `||`, so
# '' is "unset" — the first version passed '' through and the specs' `??`
# reads took it for a configured real model); the real-model lane sets it to
# the seeded `vllm/<model>` row. Forwarded explicitly because the container
# run below starts from an EMPTY environment — a variable exported on the
# host and not listed here reaches the host path and silently not the
# container path.
# THE LIVE LANES' VARIABLES, forwarded by NAME.
#
# `e2e/live/liveEnv.ts` decides whether the `toolkits-live` and `image-live`
# projects list anything at all, and it decides it from the environment the
# Playwright process sees. The container run below starts from an EMPTY
# environment, so a variable exported on the host reaches the host path and
# silently not the container path — which would show up as a live project that
# listed zero tests inside the container while the operator had just set the
# secret. `-e NAME` with no `=` forwards the host's value, so the list is built
# from whatever `E2E_LIVE_*` names are actually present rather than from a
# hard-coded roster that a new provider would fall off.
LIVE_ENV_ARGS=()
while IFS= read -r live_name; do
  [ -n "$live_name" ] && LIVE_ENV_ARGS+=("-e" "$live_name")
done <<EOF
$(env | sed -n 's/^\(E2E_LIVE_[A-Za-z0-9_]*\)=.*/\1/p')
EOF
# The DeepWiki real-engine journey's variables (E2E_REAL_ENGINE_*: which
# engine, which repository and branch, which commit the wiki must name),
# forwarded by NAME for the same reason: deepwiki-real-engine.sh exports
# them on the host, and the container starts from an empty environment.
while IFS= read -r real_engine_name; do
  [ -n "$real_engine_name" ] && LIVE_ENV_ARGS+=("-e" "$real_engine_name")
done <<EOF
$(env | sed -n 's/^\(E2E_REAL_ENGINE_[A-Za-z0-9_]*\)=.*/\1/p')
EOF

# shellcheck disable=SC2086 -- REPEAT_ARGS and SHARD_ARGS are deliberately word-split
# A failing run with a dead native recorder names the recorder too (cleanup
# calls this on a non-zero exit, before it writes the stack logs).
RECORDER_NOTE_READY=1
recorder_note() {
  if [ "$TRACE_RECORDER" = "1" ] && ! native_recorder_alive; then
    echo "ERROR: the native trace recorder (otel-collector, deploy/e2e-span-recorder) no longer answers on otel-collector:4318: it stopped during the run, so the trace journey had no spans to read; its log is in playwright-report/stack-logs.txt" >&2
  fi
}

if [ -n "${PLAYWRIGHT_CONTAINER_IMAGE:-}" ]; then
  # A caller (ci-web-e2e.yml, nightly-real-llm.yml, deepwiki-real-engine.yml)
  # backgrounds a `docker pull` of this same image earlier in the job so it
  # overlaps the build step, but nothing there waits on it or checks whether
  # it won — a stalled or failed background pull would otherwise fall through
  # to `docker run` pulling inline, once, on the daemon's own timeout, which is
  # exactly the mcr.microsoft.com registry hiccup that broke PR #1001. Calling
  # the retry script here is the wait: `image inspect` returns instantly if
  # the background pull already finished, and if it did not — or failed — this
  # retries with the same 5-attempt, 5s→80s backoff every compose image gets.
  CONTAINER_BIN="${CONTAINER_BIN:-docker}" \
    "${REPO_ROOT}/scripts/ci/pull-third-party-images.sh" --image "$PLAYWRIGHT_CONTAINER_IMAGE"
  "${CONTAINER_BIN:-docker}" run --rm --network host \
    -v "$WEB_DIR":/work -w /work \
    -e CI="${CI:-}" \
    -e E2E_REUSE_STACK=1 \
    -e E2E_CHAT_MODEL="${E2E_CHAT_MODEL:-}" \
    -e E2E_OIDC_PORT="${E2E_OIDC_PORT:-9400}" \
    "${LIVE_ENV_ARGS[@]+"${LIVE_ENV_ARGS[@]}"}" \
    "${TRACE_SPANS_CONTAINER_ARGS[@]+"${TRACE_SPANS_CONTAINER_ARGS[@]}"}" \
    -e PWTEST_SHARD_WEIGHTS="${PWTEST_SHARD_WEIGHTS:-}" \
    -e PLAYWRIGHT_BASE_URL="http://localhost:${PORT}" \
    "$PLAYWRIGHT_CONTAINER_IMAGE" \
    npx playwright test --project="$PLAYWRIGHT_PROJECT" --workers=1 $SHARD_ARGS $REPEAT_ARGS
else
  PLAYWRIGHT_BASE_URL="http://localhost:${PORT}" \
  E2E_REUSE_STACK=1 \
  E2E_CHAT_MODEL="${E2E_CHAT_MODEL:-}" \
  PWTEST_SHARD_WEIGHTS="${PWTEST_SHARD_WEIGHTS:-}" \
    env "${TRACE_SPANS_HOST_ENV[@]+"${TRACE_SPANS_HOST_ENV[@]}"}" \
    npx playwright test --project="$PLAYWRIGHT_PROJECT" --workers=1 $SHARD_ARGS $REPEAT_ARGS
fi

# ── The trace of one chat turn (ADR-0058 E8.4, issue 2437) ───────────────────
# chat.trace.spec.ts wrote the trace id it started its turn with and the
# marker it planted. A shard that did not run the spec has no handoff.
TRACE_HANDOFF="${WEB_DIR}/playwright-results/chat-trace-handoff.json"
if [ -f "$TRACE_HANDOFF" ]; then
  if [ "$TRACE_RECORDER" = "1" ]; then
    echo "→ Asserting the chat turn's trace in the recorder's spans…"
    node "${REPO_ROOT}/scripts/ci/assert-chat-trace.mjs" --spans "$CHAT_TRACE_RECORDER_FILE" --handoff "$TRACE_HANDOFF"
  else
    echo "→ chat.trace.spec.ts ran with the trace recorder off (CHAT_TRACE_RECORDER=0): the trace is not asserted here"
  fi
fi
