# Database: coalescing windows for security signals, shared migration 0296 (#2329, ADR-0058)

**What changes.**

- Shared migration **0296** creates two empty tables:
  - `elitea_runtime.security_signal_windows`: one row per coalescing window
    of a grouping key. The first signal of a key in a window goes to the
    ledger. Later signals of that key in the window only update this row: a
    count, the last time seen, and at most 20 folded event, run and
    conversation ids.
  - `elitea_runtime.security_signal_references`: the index from a notice
    reference (a random 128-bit value) to its ledger row or its window. It
    holds two ids and a time. Deleting a ledger row or a window removes its
    references.
- Ingest now coalesces. Windows are fixed and aligned to UTC (60 seconds by
  default; a signal type can set up to 7 days and a per-person key), and
  Elitea's clock picks the window. The metric
  `elitea_security_signal_ingest_total` gains the result `coalesced`.
- No configuration or Helm value changes. The sweeper that closes windows
  and writes summary signals comes with a later release. Until then window
  rows stay open: they take no more than one row per key per window.

**Who is affected.** Operators who back up, restore or clean the database by
hand, and anyone who alerts on `elitea_security_signal_ingest_total`.

**What to do.**

- Nothing on upgrade. The tables are new and empty, so the migration is
  fast. Creating their foreign keys briefly locks
  `elitea_runtime.security_signals` against writes: signal writes wait for
  the migration's transaction, which takes well under a second.
- Back up and restore both tables together with
  `elitea_runtime.security_signals`. Without its window rows, a ledger
  holds only the first signal of each flood and loses the count of the rest.
- An alert that sums `result="ingested"` to count detections should also add
  `result="coalesced"`: a folded signal is a real detection that wrote no
  ledger row. A folded signal whose person is pending erasure is counted
  as `subject_withheld`, as before.
