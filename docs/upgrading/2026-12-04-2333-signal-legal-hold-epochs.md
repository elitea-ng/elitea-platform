# A legal hold pins security signal epochs (#2333, ADR-0058)

**What changes.**

- An active legal hold (`elitea_runtime.legal_holds`, unchanged) now pins
  the security signal ledger epochs that hold a signal it covers. A
  `project` hold pins every epoch of that project's partition; an `agent`
  hold the epochs of its project with a signal about that agent; a `user`
  hold the epochs, in any partition, with a signal naming the person's
  surrogate as actor, target or content author. A hold in a project never
  pins the platform partition. A `user` hold on the platform partition also
  keeps the other people's signals of each weekly epoch it pins.
- The ledger's delete trigger refuses every row of a pinned epoch, and
  `scheduler.security_signal_retention` skips pinned epochs, deletes the
  expired epochs before and after them, and deletes a pinned epoch on the
  first pass after the last hold on it is released. Its log line gains a
  `pinned` count. The epoch right after a pinned one keeps its signed link
  (the record of the pinned epoch's end) until the pinned epoch is deleted.
- Verification accepts what retention leaves around a held epoch: an epoch
  deleted above the kept link (the later epoch verifies from its signed
  link), and an epoch cut short above a held or kept-link epoch with rows
  older than the 30-day floor. A whole epoch missing between two epochs
  that hold signals is still a break.
- Shared migration 0308 adds five nullable columns to
  `elitea_runtime.security_signals` (`actor_surrogate`, `target_surrogate`,
  `author_surrogate`, `agent_id`, `actor_agent_id`) that repeat values of
  each row's chained form, fills them for stored rows from that form
  (`elitea_runtime.security_signal_hold_keys`), adds one partial index per
  column and two triggers of their own: `security_signals_hold_keys_fill`
  derives the columns for a row inserted without them, and
  `security_signals_hold_keys_immutable` refuses any later change. It
  replaces `elitea_runtime.security_signal_row_deletable` with a version
  that refuses an epoch `elitea_runtime.security_signal_epoch_pinned`
  reports pinned (`security_signal_epoch_held` is the same test, optionally
  counting released holds). The migration reads every stored signal once
  and builds the indexes in its transaction; the ledger is young, so this
  is short. Idempotent: a rerun finds no row to fill.
- How holds are placed and released, who may do it (`legal_hold.manage`)
  and their audit events (`legal_hold.create`, `legal_hold.release`) do not
  change. No chart value and no environment variable.

**Who is affected.** Every deployment with the security signal ledger and
any active legal hold. Holds placed before the upgrade pin their epochs from
the first sweep after it.

**Order.** Run the shared migrations before the new scheduler: a scheduler
that finds no `security_signal_epoch_pinned` function deletes no signal.
elitea-main replicas can roll in any order: a signal appended by a replica
still on the previous release gets its hold columns from the insert
trigger, so a hold finds it.

**What to do.** If you saved the `security_signal` row as keep forever only
to preserve signals for a matter (the advice of the #2631 note), place a
legal hold for the matter instead and save the row back to its maximum
(400 days by default). Holds pin signal epochs from release 7.11.0.

**Limits.** A `user` hold placed after the person's surrogate mapping was
deleted finds nothing. Keeping that mapping, marked erasure-pending, while a
`user` hold names a deleted person, and deleting a deleted project's signal
partition unless a hold pins it, come with later releases (#2334, #2562).
