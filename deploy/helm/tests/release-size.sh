#!/usr/bin/env bash
# release-size.sh — a release of the elitea chart fits into its Secret.
#
# Helm keeps each release in one Secret: the chart's templates, files and
# values, and the rendered manifests, as gzipped JSON in base64. Kubernetes
# refuses a Secret above 1 MiB, and `helm install` then fails with
# "data: Too long: may not be more than 1048576 bytes". The sub-charts are not
# stored, but their manifests are.
#
# This script asks Helm for the release of the kind installation, which has the
# bundled NATS, Qdrant and KEDA and so the largest manifests that CI installs,
# and measures what Helm would store. It fails at a limit below the real limit,
# so that the change that needs room finds out here and not in a cluster.
#
# TWO COPIES of the chart are measured (#4995):
#
#   source   the chart as it is in the repository, with its template comments.
#            What an installation from a clone, or `helm install` of the
#            directory, stores. Limit LIMIT (1 MiB less 16 KiB).
#   packed   the chart that publish.yml packages: the same chart with the Go
#            template comments of templates/ taken out
#            (scripts/ci/pack-chart.mjs). What an installation of the published
#            chart stores, and what the kind installation in CI installs.
#            Limit PACKED_LIMIT (896 KiB), lower, because it is the one that
#            leaves room: it is a sixth smaller, and a growth of the chart is
#            to be seen here long before the Secret is full.
#
# Argo CD does not store a release in a Secret, and a git source is not
# packed: only `helm install` from a clone has the source's size.
#
# To make room in the source: leave a file that no template reads out of the
# chart (.helmignore), or shorten template comments. A comment in values.yaml
# costs nothing: Helm stores the parsed values.
#
# Usage: deploy/helm/tests/release-size.sh
# Needs: helm, node, python3 (standard library only). No cluster, no network.
# Run deploy/helm/elitea/build-deps.sh first (CI does).
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="${CHART:-$REPO/deploy/helm/elitea}"
HELM="${HELM:-helm}"
LIMIT="${LIMIT:-1032192}"               # 1 MiB less 16 KiB: the source
PACKED_LIMIT="${PACKED_LIMIT:-917504}"  # 896 KiB: the published copy
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK:?}"' EXIT

for tool in "$HELM" python3 node; do
  command -v "$tool" >/dev/null 2>&1 || { echo "release-size.sh needs $tool on PATH" >&2; exit 2; }
done

measure() { # name chart limit
  "$HELM" install elitea "$2" --dry-run=client --namespace elitea \
    -f "$REPO/deploy/kind/values-kind.yaml" -o json > "$WORK/release.json"
  python3 -I - "$WORK/release.json" "$3" "$1" <<'PY'
import base64, gzip, json, sys

release = json.load(open(sys.argv[1], encoding="utf-8"))
limit = int(sys.argv[2])
copy = sys.argv[3]


def stored(value):
    raw = json.dumps(value, separators=(",", ":"), ensure_ascii=False).encode()
    return len(base64.b64encode(gzip.compress(raw, 9)))


chart = release.get("chart") or {}
templates, files = chart.get("templates") or [], chart.get("files") or []
if len(templates) < 50 or not release.get("manifest") or not release.get("hooks"):
    sys.exit("FAIL: the release that helm printed holds no templates, manifest or hooks: nothing was measured")

names = {f["name"] for f in files}
developer = sorted(names & {"NATS.md", "build-deps.sh", "env-drift-allowlist.txt"})
if developer:
    sys.exit(f"FAIL: the release holds files that only the chart's developers need: {developer} (.helmignore)")

total = stored(release)
print(f"{copy}: release {total} bytes, allowed here {limit}, the Secret holds 1048576")
for name, part in (("templates", templates), ("files", files), ("values", chart.get("values")),
                   ("schema", chart.get("schema")), ("manifest", release["manifest"]), ("hooks", release["hooks"])):
    print(f"  {name:10}{stored(part):>9}")
if total > limit:
    largest = sorted(((stored(f), f["name"]) for f in templates + files), reverse=True)[:8]
    print("  largest files: " + ", ".join(f"{n} {s}" for s, n in largest))
    sys.exit(f"FAIL: the {copy} release is {total - limit} bytes over what this check allows")
print(f"PASS: the {copy} release fits into its Secret")
PY
}

measure source "$CHART" "$LIMIT"

node "$REPO/scripts/ci/pack-chart.mjs" "$CHART" "$WORK/packed" >/dev/null
measure packed "$WORK/packed/$(basename "$CHART")" "$PACKED_LIMIT"
