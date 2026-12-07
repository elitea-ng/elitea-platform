# Audit Trail: deleting a user erases their email from older rows (#2710, ADR-0058)

**What changes.**

- Shared migration 0345 adds a recorded chain exception for the admin Audit
  Trail (`centry.audit_events`). Deleting a user account now clears the
  person's email in the same transaction: `user_email` on the rows they
  wrote and on any row that stores the address, and `entity_name` where it
  holds the address or names the deleted person as the target. Rows of
  every chain form are covered, including rows written before chain form
  v3, whose hash covers the email. The rows stay, with the user id.
- The append-only trigger allows exactly this change (those two columns
  turning empty, under a setting only the erasure path uses) and records it
  per row in the new table `elitea_runtime.audit_events_chain_erasures`.
  Any other change of a chained row is still refused.
- The chain verification route (`GET
  /api/v2/elitea_core/audit_chain_verify/administration`) returns the new
  field `erased`: rows whose link was checked but whose content cannot be,
  because the erased value is gone. They are not counted in `checked`. A
  later change of another column of an erased row is not detected by
  content. Client contract 1.91.
- An active `user` legal hold wins: the account is deleted, the audit rows
  keep the email, and the person is listed in the new table
  `elitea_runtime.audit_events_erasure_pending` (user id and address).
  Releasing the last `user` hold that names the person erases the rows in
  the release's transaction.

**Who is affected.** Every deployment that deletes user accounts. Auditors
who verify the chain see `erased` rise after a delete. A SIEM that already
received the email keeps it: erase it there under your own procedure.

**Cost.** The address is matched in columns without an index, so each
deleted account reads `centry.audit_events` once inside the delete's
transaction: seconds for a million rows. Bulk deletes of many accounts take
proportionally longer.

**Rolling upgrade.** An account that a replica still on the previous release
deletes keeps the email on its audit rows, and nothing erases it later.
Finish the rollout before you delete accounts that must be erased. No chart
value, no setting and no permission changes.
