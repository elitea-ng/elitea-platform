# Audit Trail: dropped rows are counted, a changed cached plan is retried once (#3370, ADR-0058)

**What changed.** elitea-main writes admin audit rows (`centry.audit_events`)
in background batches. A row it could not store was counted only in memory
and in a rate-limited log line. It is now also counted on elitea-main's
metrics port (9464, `ELITEA_AUDIT_EXPORT_METRICS_ADDR`) as
`elitea_audit_rows_dropped_total{reason}`, with `reason` one of `queue_full`,
`write_failed`, `retry_failed` or `closed` (recorded after shutdown began;
rows already queued at shutdown are written first). The label carries the reason only, never row
content. A batch the database refuses with SQLSTATE `0A000` ("cached plan must
not change result type", seen after a migration changes a column type while a
replica keeps its connections) is sent once more and is stored when the second
attempt succeeds; the retry is logged with the row count only. No other error
is retried.

**The loss of the 0336 upgrade note.** `2026-12-07-2709-audit-chain-v3-form-and-64-bit-ids.md`
says that during the rolling upgrade to shared migration 0336 an audit batch
that fails with "cached plan must not change result type" is lost. From this
release elitea-main resends such a batch once, and any row it still loses is
counted on `elitea_audit_rows_dropped_total`: watch the metric during that
kind of rollout.

**Who is affected.** Operators who monitor the Audit Trail's completeness. No
migration, no setting, no chart value and no route change. The metric is a new
family on the existing listener; the chart ships no alert for it yet.

**What to do.** Add an alert on any increase of
`elitea_audit_rows_dropped_total` (for example
`increase(elitea_audit_rows_dropped_total[15m]) > 0`): each increase is a gap
in the Audit Trail for that replica and time. A migration that changes the
column type of a table elitea-main inserts into refreshes the database's
cached function plans (as shared migration 0336 does); the resend covers the
statement the replica itself prepared.
