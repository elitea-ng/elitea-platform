# Security signals: gateway signals rebuilt from their rows (#2350, ADR-0058)

**What changes.**

- elitea-main rebuilds the gateway security signals that the stream did
  not deliver (a full publisher buffer, NATS away, a full stream) from the
  gateway's own rows: each guardrail verdict row that is not a pass and
  that the gateway signals, and each request the gateway itself refused for
  a rate limit (`error_code` `rate_limit_error`, signal
  `resource.rate_limited`) or a budget (`budget_exceeded`, signal
  `resource.budget_exceeded`). A rebuilt signal has the row's event id and
  the attribution `reconciled`, so it is stored once, whether the stream
  message arrives before it, after it or never.
- It runs only where elitea-main drains the gateway's stream (the
  live-update NATS connection, `ELITEA_EVENTS_NATS_URL`), so an install
  without the stream never turns its gateway history into signals.
- Signals that ingest folded into a coalescing window have no ledger row
  of their own; a row whose event id a window holds, or whose time a
  window of its type and project spans, is left alone, so a signal is
  never counted twice. In a flood of one type and project a lost signal
  may therefore not be rebuilt.
- A row of a deleted project is not rebuilt; a row whose user account no
  longer exists is rebuilt without the person, so an erased person is
  never mapped again.
- Once a minute, one elitea-main replica (an advisory lock) reads the rows
  older than 2 minutes and inside the reconcile window (the stream's
  `max_age`, `ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE`), from 15 minutes
  before its last pass; the whole window when elitea-main starts and every
  6 hours. At most 2,000 rows per source and round, in transactions of 200.
  No request waits for it.
- `elitea_security_signals_reconciled_total` now counts: one per signal
  new to the ledger.
- Not rebuilt: rows written before the event id column existed, a
  provider's own 429 or quota answer, prompt-attack verdicts (the gateway
  does not signal them yet either), and realtime refusals after a session
  opened.

**Who is affected.** Every install with the security signal ledger. After
the upgrade, the first pass reads the whole window once; expect a burst of
reconciled signals if signals were lost before, for example during a NATS
outage. No migration, no new setting.

**What to do.** Nothing. A steady rate of reconciled signals means the
stream is losing signals: see the operations runbook, *Reconciled security
signals*.
