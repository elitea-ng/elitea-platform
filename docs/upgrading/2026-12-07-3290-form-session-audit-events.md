# Form sign-in, sign-out and expiry on the Audit Trail (#3290, ADR-0058)

**What changes.**

- Shared migration 0340 adds to `elitea_auth.form_sessions` the person of a
  signed-in Form session (`user_id`), its sign-in time (`created_at`), its end
  (`ended_at`, `end_reason`) and two audit marks (`start_audited_at`,
  `end_audited_at`), and a partial index of the rows that still owe an event.
- The routine `main.browser_session_audit` (Admin, Routines; every minute by
  default) now also writes `session.start`, `session.logout`,
  `session.revoke` and `session.expire` audit events for Form sessions, with
  `entity_name` `provider=form` (an expiry adds `reason=absolute`), keyed by
  `form_sessions.ref`. Each event is written exactly once, after its change
  committed.
- A deactivation (an administrator's suspension, SCIM deprovisioning) now
  also ends the person's Form sessions in its own transaction, as it already
  ended their single sign-on sessions, and each gets a `session.revoke` row.
  Before, the Form session row lived on until its expiry (requests were
  already refused).
- A Form sign-out no longer deletes its row at once: the row is marked ended
  and stops authenticating at that moment, exactly as before. The
  elitea-scheduler retention sweep deletes an expired Form row only once its
  events are written. If you pause `main.browser_session_audit`, signed-in
  Form rows stay in the table until it runs again.

**Existing sessions.** The migration touches only the Form sessions that are
signed in and live at the upgrade: it reads each one's person from the stored
session record and marks its start as already recorded, so the first pass
writes no back-dated `session.start` events. Such a session still gets its
`session.logout`, `session.revoke` or `session.expire` row. Every other row
(pre-login, already expired) is left as it is and removed by the retention
sweep as before.

**Rolling upgrade.** Upgrade elitea-main and elitea-scheduler together. While
a replica of the previous release still serves Form requests, a sign-in it
completes writes no `session.start` and a sign-out it handles deletes the row
without a `session.logout`. A previous-release scheduler deletes expired Form
rows an hour after expiry whether or not their events are written. The
migration only adds columns, so prepared statements of running replicas stay
valid. It holds an `ACCESS EXCLUSIVE` lock on `elitea_auth.form_sessions` for
the length of the migration, so Form requests wait for that time. Under the
lock it changes the catalog, updates the live signed-in rows once and scans
the table once to build a small index; its CHECKs are added without a table
scan. It waits at most 10 seconds for the lock: if a long transaction holds
the table, the migration fails without changing anything and runs again at
the next start of elitea-main. A deactivation during the rolling window also
ends a Form session that an old replica signed in.

**Action.** None beyond the upgrade.
