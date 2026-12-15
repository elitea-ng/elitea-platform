# Inventory: source scope, estimate before a run, and a confirmation threshold (#3889)

**What changed.** An Inventory run is now estimated before it starts, and a
large run needs an explicit confirmation.

- `run_ingestion` has two new optional arguments. `estimate_only: true` clones
  the source, selects its files with the stored scope, compares them with the
  last completed run and chunks them, with no model call. It answers the files
  to read, their bytes, the chunks and the most model calls, and it changes
  nothing. `confirm: true` lets a run above the threshold start.
- A `run_ingestion` call without `confirm: true` is estimated first. Above the
  threshold the engine refuses it with the numbers. It takes no lease and does
  not change the source's status. Below the threshold it runs as before, after
  one more shallow clone for the estimate. While another run holds the graph,
  the call is refused as busy before the estimate, with no clone.
- The threshold is two new engine settings: `ELITEA_INVENTORY_CONFIRM_FILES`
  (default `2000` files to read) and `ELITEA_INVENTORY_CONFIRM_CHUNKS` (default
  `20000` chunks). Set them in `inventory.env`. A value that is not a whole
  number of at least 1 stops the engine at start.
- The web app edits a source's branch, include patterns and exclude patterns
  on the Sources tab. It saves them into the Inventory toolkit's
  `source_configs` with the existing toolkit update. The Run ingestion button
  shows the estimate first, and asks for the confirmation above the threshold.
- The Inventory descriptor (`legacy-v2`) declares the two new `run_ingestion`
  arguments. Nothing else in it changed.

**Who is affected.** Agents and API clients that call `run_ingestion` on a
large source: above the threshold they now get a refusal with the numbers.
Narrow the source's scope, or pass `confirm: true`. Operators whose model
budget needs a lower or higher limit set the two variables.

**What to do.** Nothing is required. No REST API contract (`v2.yaml`),
database or migration change. Engine and host must be upgraded together, as
always (one pod).
