# Indexing: index schedules now run by default, and bucket retention has its own setting (#3940)

What changed: elitea-main runs index schedules wherever index ingest dispatch is on. Before, the chart value `main.runtime.indexScheduling.enabled` and the environment variable `ELITEA_RUNTIME_INDEX_SCHEDULING_ENABLED` were off by default. A user could save a schedule as on, and it never ran.

| Setting | Default before | Default now |
| --- | --- | --- |
| `main.runtime.indexScheduling.enabled` (`ELITEA_RUNTIME_INDEX_SCHEDULING_ENABLED`) | off | `null`: follows `main.runtime.indexIngestDispatch.enabled` |
| `main.runtime.indexScheduling.instanceId` (`ELITEA_RUNTIME_SCHEDULER_INSTANCE_ID`) | required | optional: the pod name |
| `main.runtime.maintenanceSweeps.enabled` (`ELITEA_RUNTIME_MAINTENANCE_SWEEPS_ENABLED`) | no setting: the jobs ran with index scheduling | `null`: on only where index scheduling is an explicit `true` |

The maintenance sweeps are artifact retention, the notice that an access token is about to expire, and the cleanup of agent media that nothing uses. This upgrade does not start or stop them.

Who is affected: every deployment that runs indexing.

- Index schedules that are on start to run. A schedule does not catch up after the upgrade: it runs at its next regular time, also if it is long overdue. This is so on every deployment, so a run that is due during the upgrade itself is skipped once. After that, a schedule that missed its time in an outage runs once when the platform is back. Runs that use a model or an embedding provider have a cost.
- When index scheduling is off, a request that turns a schedule on gets 409 `index.scheduling_disabled`; before, it got 200.
- **Bucket retention is not enforced until an operator turns the maintenance sweeps on**, unless index scheduling was already an explicit `true`. Expired files stay. elitea-main writes one warning at start, with the number of buckets that have a retention.

What to do:

1. Turn off the index schedules that must not run, or set `main.runtime.indexScheduling.enabled: false` to run none.
2. If your values file has a copy of the old default `indexScheduling.enabled: false`, remove it, or schedules stay off.
3. To enforce bucket retention, first list the files that the first run deletes. The deletion cannot be undone, and it includes files that expired long ago:

   ```sql
   SELECT b.project_id, b.name AS bucket, o.key, o.byte_length, o.expires_at
   FROM elitea_storage.objects o
   JOIN elitea_storage.buckets b ON b.id = o.bucket_id
   WHERE o.expires_at < now()
   ORDER BY b.project_id, b.name, o.key;
   ```

   To keep files, clear the retention of their bucket or set a longer one in **Artifacts**, **Edit bucket**. **That alone does not save the files that are already in the bucket:** each file keeps the expiry it got when it was added. Apply the new retention to them, with your project id and bucket name, and run the query above again:

   ```sql
   UPDATE elitea_storage.objects o
   SET expires_at = o.created_at + make_interval(days => b.retention_days), updated_at = now()
   FROM elitea_storage.buckets b
   WHERE b.id = o.bucket_id AND b.project_id = 1 AND b.name = 'my-bucket' AND b.deleted_at IS NULL;
   ```

   Then set `main.runtime.maintenanceSweeps.enabled: true`.

A deployment that already sets `indexScheduling.enabled: true` keeps its schedules and its sweeps and needs no change.
