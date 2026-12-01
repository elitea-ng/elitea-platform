# Admin API: the access history lists elevations and central overrides (#2621, ADR-0059)

**What changes.**

- `GET /api/v2/admin/access/history` lists three kinds of entry in one list,
  newest first: `role_grant` (as before), `elevation` and `central_override`.
  Every row now has a `kind`; a role entry keeps every field it had.
- The answer gains `next_cursor`, and the route takes `cursor`, `kind`, `from`
  and `to`. `offset` still works, now **up to 10000**; a larger offset is
  refused with `400`. Page further with the cursor.
- `user_id` now also matches the person elevated and the writer of a central
  override. A `role` filter still returns role changes only.
- The admin console has the page **Security › Access history** (in the old
  two-group navigation, **Access history** beside **Access**).
- Shared migration **0290** adds three indexes, one of them a partial index on
  `centry.audit_events` over the central override rows.

**Who is affected.** Scripts that read the route: a reader that expects every row
to be a role change must select `kind=role_grant` (or ignore other kinds).
Operators with a very large audit trail.

**What to do.**

- Add `kind=role_grant` to scripts that read role changes only.
- Building the audit index reads the whole of `centry.audit_events` and holds
  back audit writes while it runs; events that wait longer than a few seconds
  are dropped and logged. On a very large trail, create it before the upgrade,
  outside a transaction; the migration then finds it:

  ```sql
  CREATE INDEX CONCURRENTLY IF NOT EXISTS audit_events_central_override_recent
      ON centry.audit_events (timestamp DESC, id DESC) WHERE central_override IS TRUE;
  ```

  The column `central_override` exists from shared migration 0268. On a
  deployment older than that, upgrade as usual.
