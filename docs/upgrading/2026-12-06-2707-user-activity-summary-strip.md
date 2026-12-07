# User activity summary strip (#2707, ADR-0058 E10.4b)

**What changes.**

- A new admin read, `GET /api/v2/elitea_core/user_activity_summary/administration`
  (`getUserActivitySummary`), answers one person's completed model calls and
  the runs that called a model, per UTC day, across projects. It reads the
  gateway request log (`gateway.llm_request_logs`); it adds no table, no index
  and no migration.
- It is gated on `models.admin.audit_trail.view`, the permission of the User
  activity drawer that shows it. It answers counts only. A window longer than
  90 days is refused (`audit.activity_window_invalid`), and a user id with no
  account answers 404 (`audit.activity_user_not_found`). A database without the
  request log answers 501 (`audit.activity_source_absent`).
- The client contract is 1.85. The new operation is an admin operation, not a
  `client` one, so native clients see no change.
- Settings › Analytics accepts `?user_id=<id>` and opens on the Users tab with
  that person's detail, and `date_from`/`date_to` (ISO instants) to open on a
  Custom range.

**Who is affected.** Nobody needs to act. The read is an index range scan of
the request log over the requested window (at most 90 days), filtered by the
person; on very large logs, opening the drawer with a long range costs one such
scan.

**What to do.** Nothing.
