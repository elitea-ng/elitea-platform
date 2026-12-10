# Immediate e-mail of the security signal notification routes (#2672, ADR-0058)

**What changes.**

- Shared migration 0358 extends
  `elitea_runtime.security_signal_notification_deliveries` for the e-mail
  channel: the states `pending`, `sending` and `failed`, and the columns
  `attempts`, `next_attempt_at`, `lease_until`, `suppressed_reason`
  (`rate_cap`, `not_configured`, `shadow`, `no_address`) and `payload` (the
  fields of the e-mail; never a name, an address or a user id), with a
  partial index of the e-mails that are due.
- The notification dispatcher of elitea-main now sends one e-mail per
  (route, signal, recipient) for every route that lists the `email`
  channel. The default route lists it, so after the upgrade the holders of
  `security.signals.view` receive an e-mail for every signal the default
  route matches, as well as the bell notification. The bell and the e-mail
  share the route's hourly cap.
- A refused send is retried after 1, 2, 4 and 8 minutes and marked `failed`
  after 5 attempts. A deployment without outbound e-mail, and a shadow
  deployment, record the e-mail as `suppressed`.
- New counter `elitea_security_signal_notification_email_failures_total`
  (`outcome` `retried` or `failed`); the delivered and suppressed counters
  gain the `email` channel.

**Rolling upgrade.** The migration adds columns with constant defaults (no
table rewrite) and replaces the state CHECK, which scans the deliveries
table (one row per notification delivered) while it holds the table's
lock, so the dispatcher's writes wait for that scan. It waits at most 10
seconds for the table lock; if a long
transaction holds the table, the migration fails without changing anything
and runs again at the next start of elitea-main. While a replica of the
previous release still runs, a pass it makes writes the bell only; a new
replica's pass that reads the same signals again within its one-minute
overlap still queues their e-mails, and the other signals of that pass get
none. Signals already in the ledger at the
upgrade are not notified.

**Action.** Configure outbound e-mail (Admin, E-mail) if you want the
e-mails; without it the deliveries are recorded as suppressed and nothing
is sent. The route editor, which can take `email` off a route, arrives in a
later release.
