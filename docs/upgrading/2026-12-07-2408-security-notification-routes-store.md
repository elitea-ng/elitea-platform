# Database: security signal notification routes and the default route (#2408, ADR-0058)

**What changed.** Shared migration `0338_security_signal_notification_routes.sql`
adds three tables in `elitea_runtime`: `security_signal_notification_routes`,
`security_signal_notification_deliveries` and
`security_signal_notification_counters`. It also seeds one default route: floor
types, derived signals, and anything high severity with at least medium
confidence, sent to the holders of `security.signals.view` by bell and e-mail,
capped at 20 per recipient per hour. A rerun adds no second default route. The migration also adds the index
`security_signals_time_id` on `elitea_runtime.security_signals (occurred_at DESC, id DESC)`
for the signal read API; the ledger is young, so the build is short.
Deleting a user account now also removes that user from the routes' named
recipients and deletes their delivery records, in the same transaction.

**Who is affected.** Every deployment gets the tables and the default route. No
notification is sent yet: delivery arrives in a later release.

**What to do.** Nothing.
