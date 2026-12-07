# Form sign-in, sign-out and expiry on the Audit Trail (#3290, ADR-0058)

**What changes.**

- Shared migration 0340 adds to `elitea_auth.form_sessions` the person of a
  signed-in Form session (`user_id`), its sign-in time (`created_at`), its end
  (`ended_at`, `end_reason`) and two audit marks (`start_audited_at`,
  `end_audited_at`), and a partial index of the rows that still owe an event.
- The routine `main.browser_session_audit` (Admin, Routines; every minute by
  default) now also writes `session.start`, `session.logout` and
  `session.expire` audit events for Form sessions, with
  `entity_name` `provider=form` (an expiry adds `reason=absolute`), keyed by
  `form_sessions.ref`. Each event is written exactly once, after its change
  committed.
- A Form sign-out no longer deletes its row at once: the row is marked ended
  and stops authenticating at that moment, exactly as before. The
  elitea-scheduler retention sweep deletes an expired Form row only once its
  events are written. If you pause `main.browser_session_audit`, signed-in
  Form rows stay in the table until it runs again.

**Existing sessions.** The migration marks the start of every existing Form
session as already recorded, so the first pass writes no back-dated
`session.start` events. A session live at the upgrade still gets its
`session.logout` or `session.expire` row (the migration reads its person from
the stored session record). A session that had already lapsed is marked ended
without an event.

**Rolling upgrade.** Upgrade elitea-main and elitea-scheduler together. While
a replica of the previous release still serves Form requests, a sign-in it
completes writes no `session.start` and a sign-out it handles deletes the row
without a `session.logout`. A previous-release scheduler deletes expired Form
rows an hour after expiry whether or not their events are written. The
migration only adds columns, so prepared statements of running replicas stay
valid. It holds an `ACCESS EXCLUSIVE` lock on `elitea_auth.form_sessions`
(one row per browser session) for the length of the migration, so Form
requests wait for that time.

**Action.** None beyond the upgrade.
