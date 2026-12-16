#!/usr/bin/env bash
# scaling-subapp-query-pg.sh — what the sub-app hosts' keda-postgresql trigger
# RETURNS, on a real PostgreSQL (#3904).
#
# render-scaling.sh pins the rendered SQL text. A pin proves the text did not
# change; it cannot prove the text does what the comment beside it says. This
# script renders the DeepWiki and Inventory ScaledObjects, takes each query
# out of the rendered YAML, and runs it against a throwaway PostgreSQL whose
# tables are created by the engines' OWN migrations (so a renamed table or
# column fails here, not in a cluster):
#
#   busy        3 live admitting replicas, 1 unfinished invocation: the value
#               is 3 x the target, so the HPA (ceil(value / target)) keeps 3
#               and never deletes the pod running the last long invocation
#   idle        3 live replicas, nothing unfinished: 0, the fleet scales in
#   scale-out   1 live replica, 5 unfinished: 5, the plain count as before
#   refused     nothing unfinished, 2 fleet_full refusals in the last 5
#               minutes: 2, the plain count as before
#   stale       a replica whose seen_at is older than the host's live window
#               (30 seconds) is not held
#   draining    a replica that no longer admits work is not held
#
# The first case returns 1 x target with the query from before #3904: that is
# the regression this file guards.
#
# Usage: deploy/helm/tests/scaling-subapp-query-pg.sh   (after build-deps.sh)
# Needs: helm, python3 + PyYAML, and the PostgreSQL server binaries (initdb,
# pg_ctl, psql): $PG_BIN, else pg_config --bindir, else a Homebrew
# postgresql@* or a Debian/Ubuntu /usr/lib/postgresql/* install (GitHub's
# ubuntu runners ship one). Missing binaries FAIL: a skipped check is not a
# passed one.
set -euo pipefail

DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
ROOT="$(cd "$DIR/.." && pwd)"
CHART="$DIR/helm/elitea"
OPERATOR="$DIR/helm/tests/fixtures/operator-values.yaml"
HELM="${HELM:-helm}"

find_pg_bin() {
  if [ -n "${PG_BIN:-}" ]; then echo "$PG_BIN"; return; fi
  if command -v pg_config >/dev/null 2>&1 && [ -x "$(pg_config --bindir)/initdb" ]; then pg_config --bindir; return; fi
  local d
  for d in /opt/homebrew/opt/postgresql@*/bin /usr/local/opt/postgresql@*/bin /usr/lib/postgresql/*/bin; do
    if [ -x "$d/initdb" ]; then echo "$d"; return; fi
  done
}
PGB="$(find_pg_bin)"
if [ -z "$PGB" ] || [ ! -x "$PGB/initdb" ]; then
  echo "FAIL: no PostgreSQL server binaries (initdb, pg_ctl, psql); set PG_BIN" >&2
  exit 1
fi

if ! python3 -c 'import yaml' 2>/dev/null; then
  echo "FAIL: python3 has no PyYAML (pip install pyyaml, or put a python3 that has it first on PATH)" >&2
  exit 1
fi

# The chart's 30-second live window is the host's replicaLiveChecks x
# claimCheckInterval (pgstore.go, fleetQuery). If those constants move, the
# scaler and the host disagree on which replicas are alive: fail here.
PGSTORE="$ROOT/services/elitea-subapp-host/internal/spi/pgstore.go"
if ! grep -Eq '^[[:space:]]*claimCheckInterval[[:space:]]*=[[:space:]]*10 \* time\.Second' "$PGSTORE" ||
   ! grep -Eq '^[[:space:]]*replicaLiveChecks[[:space:]]*=[[:space:]]*3$' "$PGSTORE"; then
  echo "FAIL: $PGSTORE no longer has claimCheckInterval = 10s and replicaLiveChecks = 3; update the 30-second window in templates/_scaling.tpl and this test" >&2
  exit 1
fi

TMP="$(mktemp -d)"
PGDATA="$TMP/data"
SOCK="$TMP/sock"
mkdir -p "$SOCK"
cleanup() {
  "$PGB/pg_ctl" -D "$PGDATA" -m immediate stop >/dev/null 2>&1 || true
  rm -rf "${TMP:?}"
}
trap cleanup EXIT

"$PGB/initdb" -D "$PGDATA" -U postgres -A trust --no-sync >/dev/null
# A Unix socket only: no TCP port to collide with anything on the machine.
"$PGB/pg_ctl" -D "$PGDATA" -l "$TMP/pg.log" -w \
  -o "-c listen_addresses='' -k $SOCK -c fsync=off" start >/dev/null
psql_() { "$PGB/psql" -h "$SOCK" -U postgres -X -q -v ON_ERROR_STOP=1 "$@"; }

fails=0
fail() { echo "FAIL: $*"; fails=$((fails + 1)); }
ok() { echo "ok:   $*"; }

# query <app> <slots> -> the rendered keda-postgresql query of elitea-<app>.
query() {
  local app="$1" slots="$2" upper
  upper="$(echo "$app" | tr '[:lower:]' '[:upper:]')"
  "$HELM" template --api-versions cert-manager.io/v1 elitea "$CHART" -n elitea -f "$OPERATOR" \
    --set postgresql.maxConnections=2000 --set scaling.keda.clusterInstalled=true \
    --set "$app.autoscaling.source=keda-postgresql" \
    --set "$app.env.ELITEA_${upper}_MAX_PARALLEL_WORKERS=$slots" > "$TMP/$app.yaml"
  python3 - "$TMP/$app.yaml" "elitea-$app" <<'PY'
import sys, yaml
for d in yaml.safe_load_all(open(sys.argv[1])):
    if d and d.get('kind') == 'ScaledObject' and d['metadata']['name'] == sys.argv[2]:
        print([t for t in d['spec']['triggers'] if t['type'] == 'postgresql'][0]['metadata']['query'])
PY
}

# One database per app, created by the engine's own migration files.
psql_ -d postgres -c "CREATE DATABASE deepwiki" -c "CREATE DATABASE inventory"
psql_ -d deepwiki \
  -f "$ROOT/services/elitea-deepwiki-engine/migrations/0002_invocations.sql" \
  -f "$ROOT/services/elitea-deepwiki-engine/migrations/0009_host_fleet.sql"
# 0001 creates the schema next to the graph tables (and 0004 needs pgvector);
# the host's tables are 0009's alone.
psql_ -d inventory -c "CREATE SCHEMA inventory_graph" \
  -f "$ROOT/services/elitea-inventory-engine/migrations/0009_host_invocations.sql"

# scenario <db> <schema prefix> <replicas: live,stale,draining> <unfinished>
#          <refused recently> <finished long ago>
# Resets the two tables and writes the fixture rows.
scenario() {
  local db="$1" p="$2" live="$3" stale="$4" draining="$5" unfinished="$6" refused="$7" done_="$8"
  psql_ -d "$db" <<SQL
SET client_min_messages TO warning;
TRUNCATE ${p}invocations CASCADE;
TRUNCATE ${p}host_replicas;
INSERT INTO ${p}host_replicas (owner, slots, admitting, seen_at)
  SELECT 'live-' || g, 1, true, now() - interval '5 seconds' FROM generate_series(1, $live) g;
INSERT INTO ${p}host_replicas (owner, slots, admitting, seen_at)
  SELECT 'stale-' || g, 1, true, now() - interval '5 minutes' FROM generate_series(1, $stale) g;
INSERT INTO ${p}host_replicas (owner, slots, admitting, seen_at)
  SELECT 'draining-' || g, 1, false, now() FROM generate_series(1, $draining) g;
INSERT INTO ${p}invocations (invocation_id, toolkit_name, tool_name, status, owner)
  SELECT 'run-' || g, 'tk', 'run_ingestion', 'running', 'live-1' FROM generate_series(1, $unfinished) g;
INSERT INTO ${p}invocations (invocation_id, toolkit_name, tool_name, status, owner, result, finished_at)
  SELECT 'busy-' || g, 'tk', 'generate', 'stopped', 'live-1', '{"busy_reason": "fleet_full"}', now() - interval '1 minute'
  FROM generate_series(1, $refused) g;
INSERT INTO ${p}invocations (invocation_id, toolkit_name, tool_name, status, owner, result, finished_at)
  SELECT 'done-' || g, 'tk', 'run_ingestion', 'stopped', 'live-1', '{}', now() - interval '1 hour'
  FROM generate_series(1, $done_) g;
SQL
}

# expect <app> <db> <prefix> <slots> <what> <want> <scenario args...>
expect() {
  local app="$1" db="$2" p="$3" slots="$4" what="$5" want="$6"; shift 6
  scenario "$db" "$p" "$@"
  local got
  got="$(psql_ -d "$db" -A -t -c "$(cat "$TMP/$app-$slots.sql")")"
  if [ "$got" = "$want" ]; then ok "$app ($slots slot/replica): $what -> $got"
  else fail "$app ($slots slot/replica): $what -> $got, want $want"; fi
}

for app in deepwiki inventory; do
  db="$app"; p=""
  [ "$app" = inventory ] && p="inventory_graph."
  for slots in 1 2; do
    query "$app" "$slots" > "$TMP/$app-$slots.sql"
    if [ ! -s "$TMP/$app-$slots.sql" ]; then fail "$app: no keda-postgresql query rendered"; continue; fi
    #                                                                  live stale drain unfin refused done
    expect "$app" "$db" "$p" "$slots" "busy fleet of 3, 1 unfinished: holds 3 replicas" \
      "$((3 * slots))"                                                 3    0     0     1     0       4
    expect "$app" "$db" "$p" "$slots" "idle fleet of 3: 0, scales in" \
      0                                                                3    0     0     0     0       4
    expect "$app" "$db" "$p" "$slots" "1 replica, 5 unfinished: the plain count, scales out" \
      5                                                                1    0     0     5     0       0
    expect "$app" "$db" "$p" "$slots" "nothing unfinished, 2 recent fleet_full refusals: the plain count" \
      2                                                                3    0     0     0     2       0
    expect "$app" "$db" "$p" "$slots" "1 live + 2 stale replicas, 1 unfinished: only the live one is held" \
      "$slots"                                                         1    2     0     1     0       0
    expect "$app" "$db" "$p" "$slots" "2 live + 1 draining replica, 1 unfinished: the draining one is not held" \
      "$((2 * slots))"                                                 2    0     1     1     0       0
  done
done

if [ "$fails" -gt 0 ]; then echo "scaling-subapp-query-pg: $fails check(s) failed"; exit 1; fi
echo "scaling-subapp-query-pg: every check passed"
