# Audit Trail: one event-type vocabulary, and tabs resolved by the server (#2474, ADR-0058)

**What changes.**

- The Audit Trail event types are one list in elitea-main
  (`internal/audit/event_types.go`): `api`, `agent`, `tool`, `chat`,
  `session`, `retention`, `legal_hold` on the User tab, `schedule` and
  `admin_task` on the System tab. The build fails when a writer uses a type
  outside it. No stored row and no written type changes.
- The four Audit Trail reads (`/elitea_core/audit`, `audit_traces`,
  `audit_heatmap`, `audit_trace_heatmap`) take a new optional query
  parameter, `tab=user|system`. `system` returns the system types. `user`
  returns every other type, including types not in the list, such as
  `llm`, `socketio` or `rpc` rows stored by an earlier runtime. The page
  sends `tab` instead of a list of types, so legal hold, retention, chat and
  browser session rows are now visible.
- The type filter no longer offers `socketio`, `rpc` or `llm`: nothing
  writes them. Their stored rows remain on the User tab.

**Compatibility.** The parameter is additive. A client that sends the old
`event_type` list gets the same answer as before. The reads are not in the
public API contract yet; they are documented with it in a later release.

**Operator action.** None.
