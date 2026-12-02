# Database: the security signal ledger, shared migration 0294 (#2326, ADR-0058)

**What changes.**

- Shared migration **0294** creates two empty tables,
  `elitea_runtime.security_signals` and
  `elitea_runtime.security_signal_heads`, with their indexes, and the
  functions `elitea_runtime.security_signal_row_deletable` and
  `elitea_runtime.security_signal_head_deletable`.
- The ledger is append-only. A database trigger refuses any UPDATE except of
  the clear client address column, refuses every DELETE (the function above
  answers false) and refuses TRUNCATE. The head table is guarded the same
  way: a head only advances by one row or moves to an empty next epoch, and
  it cannot be deleted or truncated.
- Nothing writes to the ledger yet; the ingest and the producers come with
  later releases. Signals never use the security audit outbox.

**Who is affected.** Operators who back up, restore or clean the database by
hand, and scripts that truncate or delete from every table of a schema.

**What to do.**

- Nothing on upgrade: the tables are new and empty, so the migration is fast
  and takes no lock on an existing table.
- Exclude `elitea_runtime.security_signals` from any script that deletes or
  truncates tables: the trigger refuses it, and the statement fails. Removing
  signals is the retention policy's job (a later release).
- Restore the ledger together with `elitea_runtime.security_signal_heads`
  from the same backup. A restore of one without the other makes the chain
  verification report a break.
