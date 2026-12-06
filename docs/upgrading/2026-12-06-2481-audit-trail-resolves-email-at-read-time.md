# Audit Trail and audit export resolve the email at read time (#2481, ADR-0058 E11.1a)

**What changes.**

- The Audit Trail (spans, traces, heatmap search), the Users page's User
  activity drawer and the Projects page's activity drawer show the account's
  current email, read from `public.auth_core__user` when the page is read,
  instead of `centry.audit_events.user_email`. An event whose user id names no
  account (the account was deleted) has no email; the page shows
  "Deleted user" and the id. An event with no user id keeps the label it was
  recorded with (a SCIM client, a system task).
- The search and the `user_email` sort use that email. The trace listing
  also returns `user_id` (the user of the trace's first span that names one),
  so a deleted person's trace shows "Deleted user" and the id.
- The audit export's `admin_audit` stream sets `actor.email` the same way,
  when the event is sent. For a live account the two built-in sinks receive the
  envelope they received before, unless the person changed their email since
  the event was recorded: they then receive the new address. An event of a
  deleted account is sent with no `actor.email`.
- The stored column is still written; a later release (E11.1b) stops writing
  it. Nothing in the database changes, and no migration runs.

**Who is affected.** Installs that read the Audit Trail or export the audit
trail to a SIEM. A SIEM rule that matches `actor.email` on old events sees the
account's current address; an event exported after its account was deleted
carries only `actor.id`.

**What to do.** Nothing. Match people on `actor.id` rather than
`actor.email` where you can: `actor.email` is not stable per `event_id`, so a
re-sent event (a replay, a re-export from the beginning) can carry a
different address than the first delivery, or none.
