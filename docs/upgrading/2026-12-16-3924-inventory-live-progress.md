# Inventory: live ingestion progress on the source status (#3924)

**What changed.** A running ingestion now writes its progress on the
source's status row, at most every three seconds. Before, the row said
"Starting ingestion..." for the whole run, and the progress lines reached only
the first poller of the run's invocation, so a reloaded tab or a second viewer
saw nothing and could not stop the run.

- **Engine migration 0011** (`services/elitea-inventory-engine/migrations/0011_source_progress.sql`)
  adds two nullable columns to `inventory_graph.sources`: `progress` (jsonb)
  and `heartbeat_at` (timestamptz). The engine applies it at start, like the
  earlier engine migrations. It only adds columns, and no released migration
  was changed.
- While a source is `in_progress`, the engine writes `progress`,
  `progress_message` and `heartbeat_at` every three seconds. A run that
  completes or fails clears `progress`. `last_updated` still changes only
  when the status changes.
- The engine now also reads the host's invocation rows
  (`inventory_graph.invocations`, migration 0009) to find the invocation of the
  running `run_ingestion`. It only reads them.
- The model's token usage is now counted per run (it was dropped before).

**API clients.** `v2.yaml` does not change: the tool results are JSON
strings. With `output_format: "json"`:

- `get_ingestion_status`: `current_ingestion` gains `progress`,
  `heartbeat_at`, `invocation_id` and `stop_requested` (the run was asked to
  stop and has not ended yet; `invocation_id` still names it), and `progress_message` now moves during
  the run.
- `get_sources_status`: each source gains `progress` and `heartbeat_at`.
- A source whose run was interrupted (#3921, answered as `error` with an
  "Interrupted: …" message) has `progress` null; the message names the step
  the run was in and when it was last heard from.
- The text answers gain a progress line, and the token count and time left
  for the running source.

The progress object and its keys are documented under "Watch a running
ingestion" on the Inventory page. A reader should ignore keys it does not
know. `invocation_id` lets a client with the invoke permission stop a run that
it did not start, through the existing
`DELETE /api/v2/inventory/invocations/{project_id}/inventory/run_ingestion/{invocation_id}`.
When the host keeps its invocations in memory instead of PostgreSQL,
`invocation_id` is null.

**Web.** The Sources tab reads the ingestion status every four seconds while
a run is going (and not at all otherwise), shows a progress row under the
running source, and offers **Stop ingestion** after a reload. The Add Source
dialog warns when a toolkit reads the repository and branch of a configured
source.

**Operators.** No configuration change. The engine's database role already
owns the `inventory_graph` schema, so the migration needs no grant.
