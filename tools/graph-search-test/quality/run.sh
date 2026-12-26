#!/usr/bin/env bash
# run.sh: the quality run of the graph search test (ADR-0055 Amendment 2, Q0.5), in containers.
#
#   run.sh prepare SCOPE                         the documents of a scope (tune | core | full)
#   run.sh up                                    start Qdrant (container graphtest-qdrant, volume graphtest-qdrant)
#   run.sh corpus SCOPE                          chunks and tokens of the scope (no model)
#   run.sh extract SCOPE SETTINGS                read every chunk with the chat model (detached)
#   run.sh run SCOPE SETTINGS SPLIT [NAME] [...] the questions through A to F (detached); extra arguments go to the runner
#   run.sh repeat SCOPE PREFIX SPLIT NAME        three repeats with other sampling seeds (settings PREFIX-s1, -s2, -s3), one after
#                                                the other, then the report over the three (noise)
#   run.sh report NAME [REPEAT_NAME...]          statistics, report and the sample of verdicts for a person; with repeats, over all of them
#   run.sh all SCOPE SETTINGS SPLIT [NAME]       prepare, up, extract, run, report, one after the other
#   run.sh status                                the progress files of the runs in flight
#   run.sh down                                  remove the graphtest-* containers (the volume and the cache stay)
#
# SETTINGS is a file name in tools/graph-search-test/quality/settings/ without .json.
# SPLIT is tune, final or all; final and all need frozen settings (see settings/README.md).
#
# Environment:
#   GQ_DATA  state outside the repository: cache of model answers, documents, runs (default ~/graphtest-data)
#   GQ_BIN   the linux arm64 binary (default $GQ_DATA/bin/graph-quality; built by trial-build.sh)
#
# It touches only containers and the volume named graphtest-*, and talks to the two model addresses in the settings.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../../.." && pwd)"
GQ_DATA="${GQ_DATA:-$HOME/graphtest-data}"
GQ_BIN="${GQ_BIN:-$GQ_DATA/bin/graph-quality}"
IMAGE="${GQ_IMAGE:-docker.io/library/debian:trixie-slim}"
QDRANT_IMAGE="${GQ_QDRANT_IMAGE:-docker.io/qdrant/qdrant:v1.19.2}"
QDRANT_PORT="${GQ_QDRANT_PORT:-16334}"
COLLECTION="${GQ_COLLECTION:-graphtest_quality}"
mkdir -p "$GQ_DATA"/{cache,docs,runs,bin}

need_binary() { [ -x "$GQ_BIN" ] || { echo "no binary at $GQ_BIN: run trial-build.sh and copy graph-quality there" >&2; exit 1; }; }

up() {
  if [ "$(podman container inspect -f '{{.State.Running}}' graphtest-qdrant 2>/dev/null || echo false)" != true ]; then
    podman container rm -f graphtest-qdrant >/dev/null 2>&1 || true
    podman volume exists graphtest-qdrant || podman volume create graphtest-qdrant >/dev/null
    podman run -d --name graphtest-qdrant -v graphtest-qdrant:/qdrant/storage \
      -p "127.0.0.1:${QDRANT_PORT}:6334" "$QDRANT_IMAGE" >/dev/null
    sleep 5
  fi
  echo "qdrant: graphtest-qdrant on 127.0.0.1:${QDRANT_PORT} (inside the VM)"
}

# runner NAME ARGS...: the binary in a container of its own, detached, on the VM's network
# (so it reaches Qdrant on 127.0.0.1 and the models on the LAN).
runner() {
  local name="$1"; shift
  need_binary
  podman container rm -f "graphtest-$name" >/dev/null 2>&1 || true
  podman run -d --name "graphtest-$name" --network host \
    -v "$GQ_DATA:/data" -v "$ROOT/tools/graph-search-test:/set:ro" -v "$GQ_BIN:/usr/local/bin/graph-quality:ro" \
    "$IMAGE" graph-quality "$@" >/dev/null
  echo "started graphtest-$name; logs: podman logs -f graphtest-$name"
}

wait_for() { # NAME
  podman logs -f "graphtest-$1" 2>&1 | tail -n 20 || true
  local code; code="$(podman wait "graphtest-$1")"
  [ "$code" = 0 ] || { echo "graphtest-$1 ended with $code" >&2; exit 1; }
}

prepare() { node "$HERE/prepare.mjs" --scope "$1" --out "$GQ_DATA/docs/$1" --repo "$ROOT"; }

extract() { # SCOPE SETTINGS
  runner "extract-$1" extract --docs "/data/docs/$1/docs.jsonl" --settings "/set/quality/settings/$2.json" \
    --cache /data/cache --out "/data/runs/extract-$1-$2"
}

run_questions() { # SCOPE SETTINGS SPLIT NAME [extra...]
  local scope="$1" settings="$2" split="$3" name="$4"
  shift 4
  if [ "$split" != tune ]; then final_checks "$settings" "$name"; fi
  up
  runner "run-$name" run --docs "/data/docs/$scope/docs.jsonl" --questions /set/questions.jsonl \
    --settings "/set/quality/settings/$settings.json" --cache /data/cache --out "/data/runs/$name" \
    --qdrant-url "http://127.0.0.1:${QDRANT_PORT}" --collection "$COLLECTION" --split "$split" \
    --revision "$(git -C "$ROOT" rev-parse HEAD)" "$@"
}

# The final split runs once, on settings that are committed and unchanged.
final_checks() { # SETTINGS NAME
  local file="tools/graph-search-test/quality/settings/$1.json"
  git -C "$ROOT" ls-files --error-unmatch "$file" >/dev/null 2>&1 || { echo "refused: $file is not committed" >&2; exit 1; }
  git -C "$ROOT" diff --quiet HEAD -- "$file" || { echo "refused: $file differs from the committed one" >&2; exit 1; }
  grep -q '"frozen": *true' "$ROOT/$file" || { echo "refused: $file is not frozen" >&2; exit 1; }
  if [ -e "$GQ_DATA/final.lock" ] && [ -z "${GQ_FINAL_AGAIN:-}" ]; then
    echo "refused: the final split ran already ($(cat "$GQ_DATA/final.lock")); set GQ_FINAL_AGAIN=1 to repeat it on purpose" >&2; exit 1
  fi
  echo "$2 at $(git -C "$ROOT" rev-parse HEAD)" > "$GQ_DATA/final.lock"
}

report() { # NAME [REPEAT_NAME...]
  local dirs=() n
  for n in "$@"; do dirs+=("$GQ_DATA/runs/$n"); done
  node "$HERE/report.mjs" "${dirs[@]}"
}

repeat() { # SCOPE PREFIX SPLIT NAME
  local scope="$1" prefix="$2" split="$3" name="$4" i
  for i in 1 2 3; do
    # The repeats of one final run are one run: the lock is taken by the first.
    if [ "$i" -gt 1 ]; then export GQ_FINAL_AGAIN=1; fi
    run_questions "$scope" "$prefix-s$i" "$split" "$name-r$i"; wait_for "run-$name-r$i"
  done
  report "$name-r1" "$name-r1" "$name-r2" "$name-r3"
}

case "${1:-}" in
  prepare) prepare "$2" ;;
  up) up ;;
  corpus) need_binary; podman run --rm -v "$GQ_DATA:/data:ro" -v "$GQ_BIN:/usr/local/bin/graph-quality:ro" "$IMAGE" \
            graph-quality corpus --docs "/data/docs/$2/docs.jsonl" ;;
  extract) extract "$2" "$3" ;;
  run) run_questions "$2" "$3" "$4" "${5:-$2-$3-$4}" "${@:6}" ;;
  repeat) repeat "$2" "$3" "$4" "$5" ;;
  report) shift; report "$@" ;;
  all)
    scope="$2"; settings="$3"; split="$4"; name="${5:-$scope-$settings-$split}"
    prepare "$scope"; up
    extract "$scope" "$settings"; wait_for "extract-$scope"
    run_questions "$scope" "$settings" "$split" "$name"; wait_for "run-$name"
    report "$name" ;;
  status) for f in "$GQ_DATA"/runs/*/progress.json; do echo "$f"; cat "$f"; echo; done ;;
  down) for c in $(podman ps -a --format '{{.Names}}' | grep '^graphtest-'); do podman rm -f "$c" >/dev/null; echo "removed $c"; done ;;
  *) sed -n '2,24p' "$0"; exit 2 ;;
esac
