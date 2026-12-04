# Audit Trail: every audit row has a trace identity (#2473, ADR-0058)

**What changes.**

- Shared migration `0301_audit_events_trace_identity.sql` adds a
  `BEFORE INSERT` trigger, `audit_events_trace_identity`, on
  `centry.audit_events`. It fills `trace_id` (32 hex digits) and `span_id`
  (16 hex digits) of a row inserted without a trace id. A row that has a
  trace id keeps it. The trigger fires before the hash chain trigger, so the
  chain covers the filled ids.
- elitea-main gives every audit row a trace identity itself: the
  OpenTelemetry span of the recording code when there is one, otherwise
  random ids. Rows with no request behind them (device sign-in revocations,
  agent and desktop actions, steering, metered tool calls, egress decisions,
  kill switch self-tests) are now one-span traces.
- The Audit Trail trace reads (`audit_traces`, `audit_trace_heatmap`) now
  include rows without a trace id. Such a row is a trace keyed `row-<id>`,
  and the `trace_id` filter accepts that key.

**Existing rows are not rewritten.** `trace_id` is part of the chained
canonical form, and the append-only trigger refuses the update. Rows stored
before this release keep `trace_id` NULL, are shown as `row-<id>` traces and
still verify. Exports of those rows still carry no `correlation` ids.

**Operator action.** None. The migration adds a trigger only; it reads no
rows and takes no long lock. A writer of your own that inserts into
`centry.audit_events` directly gets ids from the trigger.

**Rollback.** Dropping the trigger
(`DROP TRIGGER audit_events_trace_identity ON centry.audit_events`) returns
direct SQL writers to NULL ids; the trace reads still show those rows.
