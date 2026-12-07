# LLM gateway: refusal signals are folded per second and carry a count (#2653, ADR-0058)

**What changes.**

- The gateway folds its rate-limit, budget and sign-in refusal signals
  (`resource.rate_limited`, `resource.budget_exceeded`, `access.authn_*`):
  equal refusals of one key (type, reason, project, user, actor role and
  route) within one second are published as **one**
  signal with `signal.count` (and `signal.last_seen`). A flood of 100,000
  refusals of one user in 10 seconds is now 10 messages, not 100,000.
  `content.*` signals are never folded, and elitea-main refuses a count on
  any other type.
- elitea-main records a folded signal as one ledger row (or adds it to the
  open coalescing window) and moves the window and the detection rules by
  its count. The exported event carries `signal.count`, `signal.first_seen`
  and `signal.last_seen`.
- Every refusal folded into one signal shows that signal's support reference
  and its request-log row carries that signal's event id. Past the gateway's
  key cap (4,096 keys per second per replica) a refusal folds into an
  overflow signal that names no person, and shows no reference. A lost folded
  signal is rebuilt by reconcile once, with the count of those rows.
- `gateway_security_signal_dropped_total` and
  `gateway_security_signal_publish_failed_total` count refusals, not
  messages: a refused folded signal moves them by its count.

**Who is affected.** Every install with the LLM gateway. A SIEM rule or
dashboard that counts rate-limit or budget refusal events must sum
`signal.count` (absent means 1) instead of counting events. No setting, chart
value or schema changes; there is no migration.

**What to do.**

- Upgrade elitea-main and the LLM gateway together, as the chart does. While
  a gateway of this release publishes to an older elitea-main, that
  elitea-main ignores the count and records each folded signal as one
  refusal.
- Change SIEM counts of `resource.rate_limited`, `resource.budget_exceeded`
  and `access.authn_*` events to sum `signal.count`.
- The flood behaviour is described in "A flood of refusals" in
  `apps/elitea-docs/src/content/docs/deployment/security-signals-runbook.mdx`.
