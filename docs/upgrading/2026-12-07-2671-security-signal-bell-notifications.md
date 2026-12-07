# Database: security signal notifications reach the bell (#2671, ADR-0058)

**What changes.**

- Shared migration 0349 adds the table
  `elitea_runtime.security_signal_notification_cursor` (one row) and the
  BRIN index `security_signals_recorded_brin` on the signal ledger.
  Building it reads the whole ledger once; the index itself is small.
- elitea-main now delivers the notification routes to the in-app bell:
  every replica polls the ledger every 5 seconds, one at a time. Bell rows
  use the new notification event type `security_signal`.
- The cursor row is set to the time of the migration. Signals that were in
  the ledger before the upgrade are not notified.
- New counters: `elitea_security_signal_notifications_delivered_total`
  by `channel` and `kind`, and
  `elitea_security_signal_notifications_suppressed_total` by `channel` and
  `reason`.
- New route: `POST /api/v2/admin/background_jobs/administration/security_signal_notifications:run`
  (`platform.operations.manage`) runs one delivery pass.

**Who is affected.** Every deployment. After the upgrade, the recipients
of the default route (the Security auditor holders, or without one the
super_admin and admin holders) start to get bell notifications for new high,
floor-type and derived signals, at most 20 per hour per route, then one
"more signals" notice.

**What to do.**

- To change who hears about signals, edit the default route or add routes
  through the notification routes API before you upgrade.
- On a large ledger, expect the migration to take longer while it builds
  the index.
