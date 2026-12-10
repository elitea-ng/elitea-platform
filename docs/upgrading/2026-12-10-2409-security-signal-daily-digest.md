# Daily e-mail digest of the security signal notification routes (#2409, ADR-0058)

**What changes.**

- Shared migration 0372 adds the column `digest_hour_utc` (smallint, 0 to
  23, default 8) to `elitea_runtime.security_signal_notification_routes`,
  a partial index of the due `email_digest` deliveries on
  `elitea_runtime.security_signal_notification_deliveries`, and the table
  `elitea_runtime.security_signal_notification_digests`: one row per daily
  digest (route, recipient, hour), with counts only as payload and the same
  send states as the immediate e-mail. The deliveries' suppression-reason
  CHECK gains `route_changed` and `not_recipient`; like 0358's, it scans
  the deliveries table while the migration holds its lock.
- At the digest hour, the route and its recipients are checked again: a
  disabled route, a route without `email_digest`, and a person who is no
  longer a recipient get no digest. Finished digests and digest deliveries
  are deleted after 30 days.
- The notification dispatcher of elitea-main now delivers the
  `email_digest` channel: a route that lists it records each matched
  signal for each recipient as `pending_digest`, and at the route's digest
  hour (08:00 UTC unless set otherwise) sends each recipient one e-mail
  with the counts by severity and type and, for holders of
  `security.signals.view`, a link to the signal list. An empty digest is
  never sent. The digest is outside the route's hourly rate cap.
- The run-now route
  (`POST /api/v2/admin/background_jobs/administration/security_signal_notifications:run`)
  answers a new `digest` object with the digest counts.
- The delivered counter gains `channel="email_digest"` with
  `kind="digest"`; the suppressed counter gains the `email_digest` channel;
  `elitea_security_signal_notification_email_failures_total` also counts
  failed digests.

**Rolling upgrade.** The new column has a constant default (no table
rewrite); the migration waits at most 10 seconds for the routes table's
lock and otherwise fails without changing anything, and runs again at the
next start. The default route does not list `email_digest`, so nothing
changes for it. A replica of the previous release ignores the
`email_digest` channel; a new replica claims the digest deliveries of the
signals it reads.

**Action.** None. To use the digest, list `email_digest` on a route (the
route editor arrives in a later release). Outbound e-mail (Admin, E-mail)
must be configured, or the digests are recorded as suppressed.
