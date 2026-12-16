# Inventory keeps per-file extraction checkpoints; Resume in the Sources tab (#3907, #3926)

**What changed.** An Inventory ingestion commits its graph in one transaction
when it completes. Before this change, a run that failed, was stopped, or was
killed (a rollout, a node scale-down, a crash) lost every model answer it had
paid for, and the next run sent every file to the model again. The engine now
keeps each file's extraction as soon as the file is done:

- Engine migration **0012** (`0012_extraction_checkpoints.sql`) adds two
  tables to the `inventory_graph` schema. `extraction_checkpoints` holds one
  row per file, keyed by the graph, the source, the file path, the file's
  version (hash), the extraction model and the extraction prompt version. It
  holds the file's entities and facts, and the model's answer to the file's
  relation prompt. `extraction_rebuilds` records when a `full_rebuild`'s first
  attempt began. The engine applies the migration at start-up, as it does the
  others. It is additive: no existing table changes. Migration 0011 is
  reserved for a separate change; the migrator applies any missing version,
  so the order in which the two arrive does not matter.
- The next run of the source reuses a row whose key matches instead of calling
  the model. The graph commit is still one transaction, and these rows are
  never read as graph, so a failed or stopped run still leaves the previous
  graph readable. A `full_rebuild` still deletes nothing up front.
- A file whose extraction had failed chunks (the model failed for a passing
  reason, such as a timeout, after its retries: the file the run records as
  incomplete, #3925) is never kept, so the next run reads it again. A
  refusal that stops the run (an exhausted budget, a refused credential)
  keeps the rows of every file finished before it.
- A `full_rebuild` reuses only rows written since its own first attempt
  began, never rows a normal run wrote before it. A normal run in between
  ends the rebuild's attempts, so a later `full_rebuild` starts afresh.
- After the Inventory toolkit is deleted (its tombstone), a run still in
  flight writes no rows.
- A completed run deletes its source's rows in the commit's transaction,
  except those of the files it records as incomplete (#3925): the next run
  reads them again and reuses what was finished of them (for example, a
  file's extraction kept before a refusal in the relation step).
  Removing a source's entities or deleting the Inventory toolkit deletes them
  too. Rows older than 14 days are deleted when any run starts: long enough
  to resume after a weekend or a budget top-up, short enough that an
  abandoned source does not keep its extraction for ever.
- A new `PROMPT_VERSION` constant in the engine's `extract` module is part of
  the key. A change to the extraction prompts must bump it (a test fails
  otherwise), so answers to old prompts are never reused.

The web Sources tab shows **Resume** on a source whose last run ended in
Error, which includes a run read as Interrupted (#3921). It starts an ordinary run through the same path as
**Run ingestion** (estimate first, never a full rebuild). The estimate still
counts every file the run reads.

The live progress (#3930) counts a file a checkpoint answered as done
(`files_done`, out of `files_total`) without a model call; `eta_seconds` is
paced by the files the model read. The `progress` object has no new field.

**Operators.** No configuration change. The engine's database grows by the
extraction of the files of runs that did not complete, at most for 14 days.
Rolling back the engine image leaves the two tables in place; an older engine
ignores them.

**API clients.** No change. `run_ingestion` takes the same arguments; a resume
is an ordinary `run_ingestion` call.
