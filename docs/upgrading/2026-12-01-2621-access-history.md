# Admin API: the access history lists elevations and central overrides (#2621, ADR-0059)

**What changes.**

- `GET /api/v2/admin/access/history` lists three kinds of entry in one list,
  newest first: `role_grant`, `elevation` and `central_override`.
- Every row now has a `kind`. A role entry keeps every field it had.
- The answer gains `next_cursor`. The route takes `cursor`, `kind`, `from` and
  `to`.
- `offset` still works, **up to 10000**. The route refuses a larger offset with
  `400`. Use the cursor to page further.
- `user_id` also matches the person elevated and the writer of a central
  override. A `role` filter returns role changes only.
- The admin console has the page **Security › Access history**. In the old
  two-group navigation, **Access history** is beside **Access**.
- Shared migration **0292** adds three indexes. One is a partial index on
  `centry.audit_events` over the central override rows.

**Who is affected.** Scripts that read the route and expect only role changes.
Operators with a very large audit trail.

**What to do.**

- Add `kind=role_grant` to a script that reads role changes only.
- On a very large audit trail, create the audit index before the upgrade. The
  migration reads the whole table to build it, and holds back audit writes.
  Writes that wait more than a few seconds are dropped and logged. Run this
  statement outside a transaction. The migration then finds the index.

  ```sql
  CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_central_override_recent
      ON centry.audit_events (timestamp DESC, id DESC) WHERE central_override IS TRUE;
  ```

  The column `central_override` exists from shared migration 0268. On an older
  deployment, upgrade as usual.
