# Run-wide fanout budget and checkpoint writer root thread (#4725)

- **What changed.**
  - Migration `services/elitea-main/migrations/agentstate/0021_checkpoint_writer_run_root_thread.sql` adds a nullable `run_root_thread_id` column (`octet_length BETWEEN 1 AND 1024`) and a partial composite index on `elitea_runtime.agent_graph_checkpoint_writers`. The migration is idempotent and needs no backfill.
  - `elitea-worker-rust` enforces the `MAX_CHILD_THREADS` (`129`) limit across continuations and concurrent writer activations for each `run_root_thread_id`.
  - A run can now hold at most 129 distinct checkpoint threads in all (its root, every Parallel branch and Map item, their saved Agents and nested pipeline calls). A run that needs more stops with the resource-exhausted error `the run's child thread limit is exceeded`. Before, the limit applied to each branch or item alone, so a run with several Parallel or Map nodes, or a loop around one, could pass this number.
  - Existing `ContainsParallel` and `CodeBelowRoot` refusals stay unchanged.
- **Who is affected.** Operators deploying `elitea-main` and `elitea-worker-rust` with the `agentstate` database.
- **What to do.** Apply the `agentstate` migration `0021` before you deploy the updated workers. No configuration setting changes are required.
  - During a rolling upgrade, rows written by a worker that predates `0021` keep a NULL `run_root_thread_id`, so such a run counts fewer threads than it holds until a new worker activates them again. New workers on a database without `0021` fail at the first fan-out.
