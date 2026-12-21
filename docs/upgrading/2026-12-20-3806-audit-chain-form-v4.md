# Audit Trail: chain form v4 and the fields of an agent's step (#3806, ADR-0064)

**What changes.**

- Shared migration 0399 records the Audit Trail chain form
  `elitea.audit_events.v4` from the chain head's next position. v4 hashes
  v3's fields in v3's order and then eight new ones: `via`, `mcp_client`,
  `tool`, `plan_id`, `approval_id`, `critical_apply`, `conversation_id` and
  `turn_id`. The migration adds them as nullable columns of
  `centry.audit_events`. They are empty until the administration MCP endpoint
  and the assistant write them (later releases); no row is changed.
- Every row written before the upgrade keeps its v1, v2 or v3 hash and still
  verifies, and its canonical text is unchanged. The chain verification
  route picks the form by the row's position, so a chain that spans the
  change verifies end to end.
- `mcp` becomes a known `credential_kind`, and the admin audit row of the
  export (`elitea.audit.v1`, source `admin_audit`) carries the eight fields
  in `details` after `elevation_flagged`, each omitted when empty.
  `conversation_id` is marked `x-personal` in the schema, so a receiver that
  treats personal fields specially sees one new field to handle.

**Downtime.** None to speak of. Adding nullable columns does not rewrite the
table, and the two CHECK constraints are added `NOT VALID` (every existing
row is empty in those columns), so no full-table scan runs under the lock; the migration takes a short `ACCESS EXCLUSIVE` lock on
`centry.audit_events` and the chain head, so an audit insert waits for it.
Unlike 0336 it widens no column.

**Rolling upgrade.** A replica still on the previous release does not write
the new columns; its rows are chained in v4 with the eight values empty,
which verifies. The migration refreshes the database functions that read the
table, so open connections do not keep stale plans; a migration that cannot
refresh a function it does not own logs a WARNING naming it, and the sessions
that use it should reconnect. Replace the old replicas promptly after the
migration, as for any migration that changes a table.

**Order of rollout.** Apply the migration before any release that records an
agent's step: a replica that names the new columns before 0399 is applied
fails the audit batch it is in. This release writes none.

**What does not change.** No setting, chart value or permission changes, and
nothing writes the new fields yet. A receiver of the export does not need to
act.
