# Desktop local turns: device signals from the commit (#2700, ADR-0058)

**What changes.**

- A desktop local turn commit at `signal_contract: 1` now gives security
  signals, in the commit's transaction: one per refused step,
  `device.secure_field_refused` (medium) for a refused password or card
  field, and `device.computer_use_denied`, `device.browser_action_rejected`
  or `device.local_tool_rejected` (low) for a step a policy, a scheme or a
  host rule refused. Each has `origin: client`, the person who committed the
  turn as actor, the run, and the labels `tool`, `toolkit`, `outcome_kind`
  and, for a computer step with a valid bundle id, `bundle`. No typed text,
  window title, element name, address or screenshot.
- A desktop approval rejected in such a commit gives `tool.approval_rejected`
  with `origin: client`, as before. A commit with no `signal_contract` (an
  older desktop app) now gives neither: its rejections stay in the approval
  ledger and the audit trail, but raise no signal.
- New counter `elitea_local_turn_signals_skipped_total{reason="old_contract"}`:
  one per commit from an older desktop app.
- A signal that cannot be stored never fails the commit.

**Who is affected.** Installs whose people use the desktop app's agent with
computer use, the browser pane or local tools. No schema, Helm or
configuration change; no client contract change.

**What to do.** Nothing is required. Desktop signals appear in the security
signal console and export once people run a desktop app at client contract
1.79 or later. If you alert on unknown metric names, add
`elitea_local_turn_signals_skipped_total`; a value that keeps growing means
people still run an older desktop app, which gives no device signals.
