# Desktop local turns: closed outcome kinds in the step records (#2465, ADR-0058)

**What changes.**

- Client contract 1.79: a desktop local turn commit may carry
  `signal_contract` (integer, `1`), and its `computer_step` and
  `browser_step` records an `outcome_kind` from a closed list (`ok`,
  `declined`, `refused_secure_field`, `refused_policy`, `refused_scheme`,
  `refused_egress`, `rejected`, `failed`). A refused local tool call carries
  a `local_step` record (`{v, tool, outcome_kind}`), stored with toolkit
  `local`.
- elitea-main keeps a valid kind, and drops an unknown one from the stored
  record without refusing the commit. Each drop counts on the new counter
  `local_turn_outcome_kind_dropped_total`. A negative `signal_contract` is
  refused with 400 `invalid_local_turn`.
- A commit from an older desktop app, without these fields, is accepted
  exactly as before.

**Who is affected.** Installs whose people use the desktop app's agent with
computer use, the browser pane or local tools. No schema, Helm or
configuration change.

**What to do.** Nothing is required. If you alert on unknown metric names,
add `local_turn_outcome_kind_dropped_total`; a value above zero means a
desktop app sends a kind this server does not know (a newer app).
