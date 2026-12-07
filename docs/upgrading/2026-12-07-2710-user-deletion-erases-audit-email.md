# Audit Trail: deleting a user erases their email from older rows (#2710, ADR-0058)

**What changes.**

- Shared migration 0345 adds a recorded chain exception for the admin Audit
  Trail (`centry.audit_events`). Deleting a user account now clears the
  person's email in the same transaction: `user_email` on the rows they
  wrote and on any row that stores the address, and `entity_name` where it
  holds the whole address (`al@x.io` does not match `val@x.io`) or names the
  deleted person as the target. An address another living account holds
  now is not matched by value. Rows of
  every chain form are covered, including rows written before chain form
  v3, whose hash covers the email. The rows stay, with the user id.
- The append-only trigger allows exactly this change (those two columns
  turning empty, under a setting only the erasure path uses) and records it
  per row in the new table `elitea_runtime.audit_events_chain_erasures`,
  with a hash of the row's content after the erasure. Only the trigger can
  write that record.
  Any other change of a chained row is still refused.
- The chain verification route (`GET
  /api/v2/elitea_core/audit_chain_verify/administration`) returns the new
  field `erased`: rows whose original content cannot be rechecked, because
  the erased value is gone. Their link and their content after the erasure
  are checked, so a later change of another column is still a break. They
  are not counted in `checked`. Client contract 1.91.
- An active `user` legal hold wins: the account is deleted, the audit rows
  keep the email, and the person is listed in the new table
  `elitea_runtime.audit_events_erasure_pending` (user id and address).
  Releasing the last `user` hold that names the person erases the rows in
  the release's transaction.

**Who is affected.** Every deployment that deletes user accounts. Auditors
who verify the chain see `erased` rise after a delete. A SIEM that already
received the email keeps it: erase it there under your own procedure.

**Cost.** The address is matched in columns without an index, so a delete
reads `centry.audit_events` once inside its transaction (one scan for all
the accounts of a bulk delete): seconds for a million rows. Migration 0345
also builds two small partial indexes for the catch-up below.

**Catch-up for earlier deletes.** elitea-scheduler's audit retention routine
now also erases, on every pass, the addresses that accounts deleted before
this release left behind: pre-existing leftovers, and accounts that a
replica still on the previous release deleted during a mixed rollout. It
finds rows whose user no longer exists and that still hold `user_email`,
or an address in `entity_name` of a row that targets that user, skips
anyone an active `user` legal hold names, and erases them through the same
path as the delete, so `elitea_runtime.audit_events_chain_erasures` records
each one. It also finishes a pending erasure whose hold was released by an
older binary. It works in batches of 10 people per statement (one scan each, each
committed on its own), under its own timeout, after the pass has logged its
sweep; a failed catch-up is logged and continued by the next pass. It is
safe to run on every replica (a transaction-level advisory lock; a replica
that does not get it skips the step), runs even when the retention policy
keeps rows forever, and is paused by maintenance mode like the rest of the
pass. An address a living account now holds (re-registered after the old
delete) is left alone. The first pass after the upgrade may erase many rows; the log
line `auditretention: erasure catch-up complete` gives the counts. Limit:
for an account deleted before this release, an address that appears only
in another person's row (for example an invitation's `entity_name`) is
found only if one of the person's own rows still stores it.

**Rolling upgrade.** No ordering is needed: whatever an old replica's delete
leaves, the catch-up erases on the next pass after the migration. No chart
value, no setting and no permission changes.
