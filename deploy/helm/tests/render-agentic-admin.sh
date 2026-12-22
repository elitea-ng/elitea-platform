#!/usr/bin/env bash
# render-agentic-admin.sh — the boot flag of agentic administration (ADR-0064
# section 9, issue 3809).
#
# Asserts, on rendered output:
#
#   default   the shipped values leave ELITEA_AGENTIC_ADMIN_FORCE_OFF empty in
#             elitea-main's ConfigMap, so the Configuration section decides
#             (it is off on a new install) and the chart forces nothing;
#   forced    main.env.ELITEA_AGENTIC_ADMIN_FORCE_OFF=true reaches the ConfigMap
#             as "true", which Main reads at start (agenticadmin.ParseForceOff).
#
# Run deploy/helm/elitea/build-deps.sh first (CI does). Needs helm, python3 +
# PyYAML.
set -euo pipefail

DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
CHART="$DIR/helm/elitea"
OPERATOR="$DIR/helm/tests/fixtures/operator-values.yaml"
HELM="${HELM:-helm}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

render() {  # render <name> helm-args... -> $TMP/<name>.yaml
  local name="$1"; shift
  "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea -f "$OPERATOR" "$@" > "$TMP/$name.yaml"
}

render default
render forced --set-string main.env.ELITEA_AGENTIC_ADMIN_FORCE_OFF=true

python3 - "$TMP/default.yaml" "$TMP/forced.yaml" <<'PY'
import sys, yaml

def flag(path):
    for doc in yaml.safe_load_all(open(path)):
        if doc and doc.get("kind") == "ConfigMap" and doc["metadata"]["name"] == "elitea-main-config":
            return doc.get("data", {}).get("ELITEA_AGENTIC_ADMIN_FORCE_OFF")
    raise SystemExit(f"FAIL: no elitea-main-config in {path}")

default, forced = flag(sys.argv[1]), flag(sys.argv[2])
assert default in ("", None), f"FAIL: the chart forces the surface off by default: {default!r}"
assert forced == "true", f"FAIL: the boot flag did not reach the ConfigMap: {forced!r}"
print("ok:   the boot flag is empty by default and renders as set")
PY
