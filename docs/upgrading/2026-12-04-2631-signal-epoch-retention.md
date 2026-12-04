# Security signal epochs and their retention (#2631, ADR-0058)

**What changes.**

- elitea-main opens a new epoch in a partition of the security signal ledger
  on the first signal once the open epoch is a week old (the platform
  partition) or a calendar month old (a project partition). The new epoch's
  chain starts at position 1.
- Shared migration 0304 replaces
  `elitea_runtime.security_signal_row_deletable` so the ledger's delete
  trigger admits a row of a closed epoch whose newest row is older than the
  `security_signal` maximum. The open epoch is never deletable. The same
  migration moves the `security_signal` platform row to 400 days when nobody
  saved it (`updated_by` empty) and it still keeps forever. A saved row is
  never changed. The migration is quick and idempotent.
- elitea-scheduler runs a new routine, `scheduler.security_signal_retention`
  (hourly, paused in a maintenance window). It deletes whole closed, expired
  epochs, a partition's oldest first, in batches of at most 1000 rows and 50
  batches a pass. It reads the platform row whether or not it was saved and
  reads no environment variable.
- The `security_signal` class is now enforced: the Data retention page and
  the API accept a maximum of 30 to 36500 days, or keep forever.

**Limits.**

- Closed from release 7.11.0 (#2332, see
  `2026-12-04-2332-signal-epoch-links.md`): elitea-main's idle rotation
  closes an idle partition's open epoch once it is past its boundary. Before
  that, a partition with no new signal kept its open epoch past the maximum
  until its next write.
- Closed from release 7.11.0 (#2333, see
  `2026-12-04-2333-signal-legal-hold-epochs.md`): a legal hold pins the
  security signal epochs that hold a signal it covers. Before that, the
  sweep treated no epoch as held.
- Coalescing window rows are not deleted by this routine yet.
- Rows that outlive the maximum name people only by surrogates and keyed
  digests. A signal with no signed-in person can carry the clear client
  address until the address truncation of a later release.

**Who is affected.** This changes the default from keep forever to deletion
after 400 days on every deployment that never saved the `security_signal`
row. Nothing can be deleted before an epoch is closed and its newest signal
is 400 days old, and the ledger was introduced in December 2026, so no signal
is deleted for more than a year after the ledger started recording. A
deployment that saved the class (keep forever or another maximum) keeps its
saved value.

**What to do.** To keep signals for longer, save the `security_signal` row on
**Data retention** with a larger maximum, or keep forever. To preserve
signals for a matter, place a legal hold: from release 7.11.0 (#2333) it pins
the signal epochs it covers, so keep forever is no longer needed for that.
Watch `scheduler.security_signal_retention` on **Schedules & Tasks**.
