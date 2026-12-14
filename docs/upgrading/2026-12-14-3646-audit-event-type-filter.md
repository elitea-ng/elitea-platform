# Audit Trail: an event-type read, and the reads refuse an unknown type (ADR-0058 E10.8, #3646)

**What changes.**

- New read: `GET /api/v2/admin/audit/event_types` (`listAuditEventTypes`)
  answers the Audit Trail's event types, each with its tab (`user` or
  `system`) and label key, then the legacy types `socketio`, `rpc` and
  `llm` with `legacy: true`. It needs `models.admin.audit_trail.view`, the
  Audit Trail's own permission: no new permission and no grant change.
- The Audit Trail reads (`/elitea_core/audit`, `audit_traces`,
  `audit_heatmap`, `audit_trace_heatmap`) and the Audit Trail export now
  refuse an `event_type` value that read does not answer, with `400`
  `audit.event_type_unknown`. Before, an unknown or misspelt type matched no
  row and answered an empty trail. `event_type` may now also be repeated, as
  well as comma-separated.
- The web Audit Trail's **Type** filter lists the types from that read, the
  legacy types included and marked.

**Who is affected.** Only a caller that filters on a type outside that list.
That includes a type an earlier runtime stored other than `socketio`, `rpc`
and `llm`: such rows still show on the User tab under **All**, in the
unfiltered reads and in an export without `event_type`, but can no longer be
selected by type. To see whether your table holds any, run
`SELECT DISTINCT event_type FROM centry.audit_events` and compare it with the
list.

**What you do.** Check scripts or SIEM pulls that call the Audit Trail reads
with `event_type`: a value outside the list now answers `400`. Use the values
`GET /api/v2/admin/audit/event_types` answers, or drop `event_type` and filter
the rows yourself for a type outside it. No migration.
