# A deleted project's security signal partition is deleted with it (#2562, ADR-0058)

**What changes.**

- Shared migration 0309 adds
  `elitea_runtime.security_signal_project_deleted(partition)`: true when
  `centry.project_deletions` has a row for the project and no `centry.project`
  row exists for its id. It replaces
  `elitea_runtime.security_signal_row_deletable` with a version that keeps the
  legal hold refusal (0308) and the expired-epoch case (0304) and admits every
  other row of a deleted project's partition, of any epoch, open or expired or
  not. It replaces `elitea_runtime.security_signal_head_deletable` so the
  partition's head may be deleted once no ledger row of it is left, and adds an
  index on `elitea_runtime.security_signal_counters (project_id)`. No table, no
  permission. Idempotent.
- `scheduler.security_signal_retention` gains a step: for each deleted project
  that still has signals, it deletes the partition's ledger rows (oldest epoch
  first, newest rows first, in batches of 1000, sharing the 50-batch budget per
  pass), with their notice references (and their reviews once the reviews
  table of a later release exists), then the partition's
  coalescing windows and rule counters, then its head. It does not wait for the
  project's cleanup steps (`completed_at`). It runs whatever the
  `security_signal` retention says (keep forever included), pauses in a
  maintenance window, and logs a `project deletion pass complete` line. A
  partition whose deletion fails does not hold back the others; partitions a
  hold keeps are read a page at a time, so they never crowd out the rest.
- A legal hold wins: a `project` hold keeps the whole partition, an `agent` or
  `user` hold the epochs it pins (with the next epoch's link, the windows,
  counters and head); the rest goes, and the held part goes on the first pass
  after the release. While a `centry.project` row exists for the id (a project
  created again with it) nothing of the partition is deleted.
- The ledger's delete trigger still refuses a delete of the same rows without
  the deletion record or while the project row exists.

**Who is affected.** Deployments that deleted projects with security signals:
the first pass after the upgrade deletes the signal partitions of projects
already deleted, unless a hold pins them.

**Order.** Run the shared migrations before the new scheduler: a scheduler that
finds no `security_signal_project_deleted` function deletes no project
partition.

**What to do.** If a deleted project's signals must be kept for a matter, place
a `project` legal hold on its id before upgrading. The deletion does not wait
for an export sink to receive a deleted project's newest signals: a signal a
sink had not received is not sent. The export wait (#2396) and a final
checkpoint of the partition before the rows go (#2642) come with later
releases.
