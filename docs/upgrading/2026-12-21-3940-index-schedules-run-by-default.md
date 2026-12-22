# Indexing: index schedules and the bucket retention sweep now run by default (#3940)

What changed: elitea-main runs index schedules wherever index ingest dispatch is on. Before, the chart value `main.runtime.indexScheduling.enabled` and the environment variable `ELITEA_RUNTIME_INDEX_SCHEDULING_ENABLED` were off by default. A user could save a schedule as on, and it never ran.

These jobs start with index scheduling, so they also did not run by default and now do:

- artifact retention, which deletes files that are past the retention of their bucket;
- the notice that an access token is about to expire;
- the sweeps that remove agent media with no owner.

`main.runtime.indexScheduling.enabled` now defaults to `null`, which follows `main.runtime.indexIngestDispatch.enabled`. `instanceId` (`ELITEA_RUNTIME_SCHEDULER_INSTANCE_ID`) is optional and defaults to the pod name. When index scheduling is off, a request that turns a schedule on gets 409 `index.scheduling_disabled`; before, it got 200.

Who is affected: every deployment that runs indexing and did not set the value. After the upgrade:

- **Files that are past the retention of their bucket are deleted.** The deletion cannot be undone. This includes files that expired long ago and are still there because the sweep did not run.
- Each index schedule that is on and has missed runs starts one run. Runs that use a model or an embedding provider have a cost.

What to do before the upgrade:

1. Check the retention of the buckets whose files you want to keep. Clear it, or set a longer period, in **Artifacts**, **Edit bucket**.
2. Turn off the index schedules that must not run.
3. To keep the old behavior, set `main.runtime.indexScheduling.enabled: false` (or `ELITEA_RUNTIME_INDEX_SCHEDULING_ENABLED=false`). Index schedules and the jobs above then do not run.

A deployment that already sets `enabled: true` with an `instanceId` needs no change.
