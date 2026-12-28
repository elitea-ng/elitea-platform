#!/usr/bin/env bash
# trial-build.sh: push HEAD, plus the trial workflow, as the branch trial/graph-quality
# (a branch of its own, never merged), wait for the build and download the binary.
#
#   tools/graph-search-test/quality/trial-build.sh [OUTDIR]
#
# The workflow file is added to the pushed commit only; the branch you work on is not changed.
# The run is polled once in five minutes. The binary (linux arm64) lands in OUTDIR
# (default ./graph-quality-bin) with its SHA-256.
set -euo pipefail

REPO="${REPO:-elitea-ng/elitea-platform}"
OUT="${1:-./graph-quality-bin}"
ROOT="$(git rev-parse --show-toplevel)"
cd "$ROOT"
commit="$(git rev-parse HEAD)"
tmp_index="$(mktemp -u)"
export GIT_INDEX_FILE="$tmp_index"
git read-tree "$commit"
git update-index --add --cacheinfo "100644,$(git hash-object -w tools/graph-search-test/quality/graph-quality-build.yml),.github/workflows/graph-quality-trial.yml"
trial="$(git commit-tree "$(git write-tree)" -p "$commit" -m "ci: trial build of graph-quality (not for merge)")"
rm -f "$tmp_index"
unset GIT_INDEX_FILE
git push -q -f origin "$trial:refs/heads/trial/graph-quality"

id=""
for _ in $(seq 30); do
  sleep 10
  id="$(gh run list -R "$REPO" --branch trial/graph-quality --workflow graph-quality-trial.yml --limit 5 \
    --json databaseId,headSha --jq ".[]|select(.headSha==\"$trial\")|.databaseId" 2>/dev/null | head -1 || true)"
  [ -n "$id" ] && break
done
[ -n "$id" ] || { echo "no run started for $trial"; exit 1; }
echo "run $id of $trial (source ${commit:0:10})"
until [ "$(gh run view "$id" -R "$REPO" --json status --jq .status 2>/dev/null)" = completed ]; do sleep 300; done
echo "conclusion: $(gh run view "$id" -R "$REPO" --json conclusion --jq .conclusion)"
gh run view "$id" -R "$REPO" --json jobs --jq '.jobs[].steps[]|"\(.conclusion)\t\(.name)"'
mkdir -p "$OUT"
gh run download "$id" -R "$REPO" -n graph-quality-linux-arm64 -D "$OUT" || echo "no binary artifact"
ls -la "$OUT"
echo "logs of failed steps: gh run view $id -R $REPO --log-failed"
