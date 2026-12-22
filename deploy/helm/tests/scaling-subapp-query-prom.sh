#!/usr/bin/env bash
# scaling-subapp-query-prom.sh — what the sub-app hosts' keda-prometheus
# trigger RETURNS, with promtool (#3906).
#
# render-scaling.sh pins the rendered PromQL text. A pin proves the text did
# not change, not that it does what the chart comment says. This script
# renders the DeepWiki and Inventory ScaledObjects, takes the query out of the
# rendered YAML, and evaluates it with `promtool test rules` over hand-written
# series of the host's admin /metrics (2 slots per replica):
#
#   busy        3 replicas admit work, one runs 1 invocation: 6, so the HPA
#               (ceil(value / 2)) keeps 3 and never deletes the pod that runs
#               the last long invocation
#   idle        3 replicas, nothing running: 0, the fleet scales in
#   scale-out   3 replicas run 8, and 4 generations were refused as
#               fleet_full: 12, the plain demand wins over the floor
#   refused     nothing running and nothing refused: 0 (the refusal counter
#               is read with increase())
#   draining    a replica that no longer admits work is not held: 2 admit,
#               1 invocation runs: 4
#   gone        a replica whose series ended is not held
#   older image no admitting series at all (an older host image): the
#               replicas are counted from the slots series, so still held
#   other app   the other app's replicas are not counted
#
# The first case returns 1 with the query from before #3906: the regression
# this file guards.
#
# PROMTOOL names the binary (default: promtool on PATH). CI sets
# SUBAPP_SCALING_REQUIRE_PROMTOOL=1, so a missing promtool fails the job
# instead of reading as a pass. Needs helm and python3 + PyYAML.
set -euo pipefail

DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
CHART="$DIR/helm/elitea"
OPERATOR="$DIR/helm/tests/fixtures/operator-values.yaml"
HELM="${HELM:-helm}"
PROMTOOL="${PROMTOOL:-promtool}"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP:?}"' EXIT

if ! command -v "$PROMTOOL" >/dev/null 2>&1; then
  if [ "${SUBAPP_SCALING_REQUIRE_PROMTOOL:-0}" = "1" ]; then
    echo "scaling-subapp-query-prom: SUBAPP_SCALING_REQUIRE_PROMTOOL=1 and $PROMTOOL is not available" >&2
    exit 1
  fi
  echo "scaling-subapp-query-prom: skipped (set PROMTOOL to a promtool binary)" >&2
  exit 0
fi
if ! python3 -c 'import yaml' 2>/dev/null; then
  echo "FAIL: python3 has no PyYAML" >&2
  exit 1
fi

for app in deepwiki inventory; do
  upper="$(echo "$app" | tr '[:lower:]' '[:upper:]')"
  "$HELM" template --api-versions cert-manager.io/v1 --api-versions monitoring.coreos.com/v1 \
    elitea "$CHART" -n elitea -f "$OPERATOR" --set postgresql.maxConnections=2000 \
    --set scaling.keda.clusterInstalled=true \
    --set-string scaling.prometheus.serverAddress=http://prometheus-operated.monitoring.svc:9090 \
    --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' \
    --set "$app.autoscaling.source=keda-prometheus" \
    --set "$app.env.ELITEA_${upper}_MAX_PARALLEL_WORKERS=2" > "$TMP/$app.yaml"
  python3 - "$TMP/$app.yaml" "$app" "$TMP/$app.test.yaml" <<'PY'
import sys, yaml

rendered, app, out = sys.argv[1:4]
query = None
for d in yaml.safe_load_all(open(rendered)):
    if d and d.get("kind") == "ScaledObject" and d["metadata"]["name"] == f"elitea-{app}":
        query = [t for t in d["spec"]["triggers"] if t["type"] == "prometheus"][0]["metadata"]["query"]
if query is None:
    sys.exit(f"no prometheus trigger rendered for elitea-{app}")

NAME = f"elitea-{app}"
OTHER = "elitea-inventory" if app == "deepwiki" else "elitea-deepwiki"

def s(metric, pod, values, app_name=NAME, **labels):
    extra = "".join(f',{k}="{v}"' for k, v in labels.items())
    return {"series": f'{metric}{{app="{app_name}",namespace="elitea",pod="{pod}",instance="{pod}"{extra}}}', "values": values}

def inflight(pod, values, app_name=NAME): return s("elitea_subapp_invocations_in_flight", pod, values, app_name)
def admitting(pod, values, app_name=NAME): return s("elitea_subapp_replica_admitting", pod, values, app_name)
def slots(pod, values="2x20", app_name=NAME): return s("elitea_subapp_invocation_slots", pod, values, app_name)
def refused(pod, values): return s("elitea_subapp_slot_refusals_total", pod, values, reason="fleet_full")

def case(name, series, want):
    return {
        "interval": "30s",
        "input_series": series,
        "promql_expr_test": [{"expr": query, "eval_time": "5m", "exp_samples": [{"labels": "{}", "value": want}]
                              if want is not None else []}],
        "name": name,
    }

cases = [
    case("busy fleet is held at its replicas",
         [inflight("a", "1x20"), inflight("b", "0x20"), inflight("c", "0x20"),
          slots("a"), slots("b"), slots("c"),
          admitting("a", "1x20"), admitting("b", "1x20"), admitting("c", "1x20")], 6),
    case("idle fleet scales in",
         [inflight("a", "0x20"), inflight("b", "0x20"), inflight("c", "0x20"),
          slots("a"), slots("b"), slots("c"),
          admitting("a", "1x20"), admitting("b", "1x20"), admitting("c", "1x20")], 0),
    case("demand above the floor scales out",
         [inflight("a", "3x20"), inflight("b", "3x20"), inflight("c", "2x20"),
          refused("a", "0x8 4x20"), refused("b", "0x28"),
          slots("a"), slots("b"), slots("c"),
          admitting("a", "1x20"), admitting("b", "1x20"), admitting("c", "1x20")], 12),
    case("nothing running and nothing refused",
         [inflight("a", "0x20"), inflight("b", "0x20"),
          refused("a", "0x28"), refused("b", "0x28"),
          slots("a"), slots("b"),
          admitting("a", "1x20"), admitting("b", "1x20")], 0),
    case("a draining replica is not held",
         [inflight("a", "1x20"), inflight("b", "0x20"), inflight("c", "0x20"),
          slots("a"), slots("b"), slots("c"),
          admitting("a", "1x20"), admitting("b", "1x20"), admitting("c", "0x20")], 4),
    case("a replica whose series ended is not held",
         [inflight("a", "1x20"), inflight("b", "1x20"), inflight("c", "0x4 stale"),
          slots("a"), slots("b"), slots("c", "2x4 stale"),
          admitting("a", "1x20"), admitting("b", "1x20"), admitting("c", "1x4 stale")], 4),
    case("a fleet of an older host image, with no admitting series, is still held",
         [inflight("a", "1x20"), inflight("b", "0x20"), inflight("c", "0x20"),
          slots("a"), slots("b"), slots("c")], 6),
    case("a half-updated fleet holds the old replicas and the new ones",
         [inflight("a", "1x20"), inflight("b", "0x20"), inflight("c", "0x20"),
          slots("a"), slots("b"), slots("c"), admitting("c", "1x20")], 6),
    case("a pod with two series is counted once",
         [inflight("a", "1x20"), inflight("b", "0x20"),
          slots("a"), slots("b"), admitting("a", "1x20"), admitting("b", "1x20"),
          {"series": f'elitea_subapp_invocation_slots{{app="{NAME}",namespace="elitea",pod="a",instance="a",job="two"}}', "values": "2x20"},
          {"series": f'elitea_subapp_invocation_slots{{app="{NAME}",namespace="elitea",pod="a",instance="a",job="three"}}', "values": "2x20"}], 4),
    case("the other app's replicas are not counted",
         [inflight("a", "1x20"), slots("a"), admitting("a", "1x20"),
          inflight("z", "1x20", OTHER), slots("z", "2x20", OTHER), slots("y", "2x20", OTHER),
          slots("x", "2x20", OTHER)], 2),
]
yaml.safe_dump({"rule_files": [], "evaluation_interval": "30s", "tests": cases}, open(out, "w"), width=10000)
PY
  "$PROMTOOL" test rules "$TMP/$app.test.yaml"
  echo "scaling-subapp-query-prom: $app passed"
done
