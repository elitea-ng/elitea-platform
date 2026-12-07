# Agent circuit breaker trips become security signals (#2378, ADR-0058)

**What changes.**

- Each breaker trip now writes `resource.breaker_tripped` (`high`), in the
  same transaction as the breaker suspension and its audit event, with the
  labels `rule:`, `unit:`, `observed:` and `threshold:`, on the agent in its
  project. A `tool_failure_streak` trip also writes `tool.failure_streak`
  (`low`) with the tool name and the run.
- `resource.breaker_tripped` no longer coalesces: every trip is its own
  ledger row (taxonomy 1.11.0).

**What to check.** A trip now also pages through any route that matches
`high` security signals; owners' notifications are unchanged. A signal that
cannot be stored is counted and dropped; the trip stands. No setting,
migration or chart value changes.

**Rollback.** Roll back the elitea-main image.
