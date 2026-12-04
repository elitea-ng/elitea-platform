# Deleting an account erases the person's security signals (#2334, ADR-0058)

**What changes.**

- The admin bulk delete of accounts (`POST /api/v2/admin/auth_users/administration`
  with `action: delete`, the **Users** page's delete action) erases the deleted
  people's security signals in the same transaction as the account delete. For
  each person: the surrogate mapping row in
  `elitea_runtime.security_signal_subjects` is deleted, the clear client
  addresses on the ledger rows that name the person as actor or target are
  cleared, and, once the signal reviews table exists (a later release), the
  triage notes on the reviews of the person's signals are cleared and the
  person's reviewer id is replaced with their surrogate. Ledger rows and the
  chain are not changed, so verification still passes. If the erasure fails
  the whole delete rolls back and the request answers 500.
- **A legal hold retains the address until release.** While an active `user`
  legal hold names the person, the account is deleted but the mapping row is
  kept and marked `erasure_pending`, and the person's clear client addresses
  stay on the held rows. The notes are cleared and the reviewer id replaced at
  deletion time, hold or not. Such a mapping resolves only for a console
  re-identification that names that hold (the console action is a later
  release), never for an export or a notification.
- `scheduler.security_signal_retention` gains a step: on each pass it deletes
  the erasure-pending mapping rows that no active `user` hold names any more,
  and clears those people's clear client addresses, in one transaction per
  person (and, once the reviews table exists, clears any triage note written
  on their signals meanwhile). One person whose erasure fails does not hold
  back the others. It runs whatever the `security_signal` retention says (keep forever
  included) and pauses in a maintenance window like the rest of the routine.
- A `project` or `agent` hold does not delay erasure. SCIM deactivation
  (`DELETE /Users/{id}`, `active: false`) and removal from a project are not
  deletions and erase nothing.
- No migration, no chart value, no environment variable, no permission.

**Who is affected.** Every deployment that deletes accounts. Accounts deleted
before the upgrade keep their mapping rows; nothing erases them retroactively.

**Order.** Any. An elitea-scheduler older than this release leaves
erasure-pending mappings in place until it is upgraded.

**What to do.** Nothing. Before deleting an account whose signals a matter
needs, place a `user` legal hold on the person first.
