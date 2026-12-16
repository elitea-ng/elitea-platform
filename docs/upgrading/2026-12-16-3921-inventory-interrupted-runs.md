# Inventory reports an interrupted run as an error (#3921)

**What changed.** When the Inventory engine is stopped hard during an
ingestion (for example, a pod deleted after its drain timeout), the run never
records its end, so its source row in `inventory_graph.sources` stays
`in_progress`. Before this change, `get_ingestion_status` and
`get_sources_status` reported such a row as a running ingestion. The web
Sources tab then said an ingestion was already running and disabled
**Run ingestion**, even though no run was in flight.

Both tools now count an `in_progress` row as running only while some engine
session holds that inventory's ingestion lease (the per-graph PostgreSQL
advisory lock a run holds from start to end). The engine checks the lock in
`pg_locks` without taking it, so a run starting at the same moment is never
refused. If no session holds the lease, the tools report the source as
`error` with an `error_message` that starts with `Interrupted:` and names the
run's start time. `has_active_ingestion` is `false` for it.

**Not changed.** The stored row is not rewritten: the read only reports it
differently, and the next run on that source overwrites the row as before. A
failed or interrupted run still commits nothing but its status. No start-up
sweep was added. The engine opens its database pool lazily and its
migrations run in a separate Job, so a sweep would make start-up depend on the
database, and the read rule above already makes a stale row harmless.

**Operators.** No configuration, migration or API change. The engine's
database role must be able to read `pg_locks` and `pg_database`. Every role
can read them by default; check this only if you have revoked access to these
catalog views. API clients that read `status: "error"` now also see it for
interrupted runs. Before, these showed as `in_progress` indefinitely.
