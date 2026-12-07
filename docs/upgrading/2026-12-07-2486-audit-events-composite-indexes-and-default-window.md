# Audit Trail: composite indexes and a 30-day default window (#2486, ADR-0058)

**What changes.**

- Shared migration 0345 adds two indexes on `centry.audit_events`:
  `ix_audit_events_project_ts (project_id, timestamp DESC NULLS LAST, id DESC)`
  and `ix_audit_events_user_ts (user_id, timestamp DESC NULLS LAST, id DESC)`,
  and drops `ix_audit_events_project_id`, `ix_audit_events_user_id` (the new
  indexes serve their lookups) and `ix_audit_events_model_name` (nothing
  writes `model_name`).
- The Audit Trail rows and traces (`GET /api/v2/elitea_core/audit/administration`,
  `.../audit_traces/administration`) and the project activity read
  (`.../project_user_activity/administration`) read the last 30 days when a
  request names neither `date_from` nor `date_to`: the 30 days up to the
  next UTC midnight, so every page read during one UTC day gets the same
  window. A script that pages across midnight sends the stated
  `date_from`/`date_to` back on its follow-up pages. Before, such a request
  counted the whole retained history (up to 365 days). The responses carry
  the window applied in `date_from` and `date_to` (client contract 1.91). A
  date the request gives is used as it is. The admin pages always send a
  range, so they are unchanged. Export applies no default window.

**Locking.** The migration runner applies the file in one transaction, so
the indexes are built with a plain `CREATE INDEX`, not `CONCURRENTLY`. Each
build reads the whole table under a `SHARE` lock: audit inserts (and the
requests that write an audit row) wait until it finishes. Plan about one to
three seconds per million rows for each of the two indexes on ordinary
storage (count first: `SELECT count(*) FROM centry.audit_events`). On a very
large trail, build them yourself before the upgrade, without blocking
writes, under the same names; the migration then finds them and only drops
the old ones:

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_audit_events_project_ts
    ON centry.audit_events (project_id, timestamp DESC NULLS LAST, id DESC);
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_audit_events_user_ts
    ON centry.audit_events (user_id, timestamp DESC NULLS LAST, id DESC);
```

**Who is affected.** Scripts and integrations that call those reads without
dates now get the last 30 days. Send `date_from` (and `date_to`) to read an
older period. No chart value, no setting and no permission changes.
