# Suspension starts and ends become security signals; kill switch self-test failures signalled (#2379, ADR-0058)

**What changes.**

- Every suspension start and end (administrator, circuit breaker,
  certification lapse, dismissal ladder, self-test) now writes
  `resource.suspended` in the transaction that writes or resumes the row,
  with the labels `phase:`, `scope:`, `source:` and `resume_requires:`. A
  start is `high`; an end is a new `observed` disposition at `info`.
- `resource.suspended` gains a closed severity attribute `source`: the
  scheduled kill switch self-test's start is `info`, so the daily self-test
  does not page. Only the self-test writes that source, and only on its
  synthetic agent.
- A failed self-test pass, a synthetic suspension that could not be resumed
  and one an earlier pass left active raise the new floor type
  `platform.kill_switch_selftest_failed` (`high`).
- `resource.suspended` no longer coalesces (taxonomy 1.11.0).
- The audit event schema states that the sources `approval` and
  `suspension` are reserved and never emitted: approvals and suspensions
  reach a SIEM as the signals `tool.approval_rejected` and
  `resource.suspended`. No event changes shape.

**What to check.** SIEM rules that read `resource.suspended` should accept
the `observed` disposition (an end) and the `source:` label. A severity
override of `resource.suspended` now applies per source value. No setting,
migration or chart value changes.

**Rollback.** Roll back the elitea-main image.
