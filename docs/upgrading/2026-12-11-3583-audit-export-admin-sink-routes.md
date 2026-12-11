# Audit export: the routes of administrator sinks and Send test event (#2662)

**What changes.**

- elitea-main serves new admin routes under
  `/api/v2/admin/audit_export/`: `sinks` (list, create), `sinks/{sink_id}`
  (read, change, delete), `sinks/{sink_id}/test` ("Send test event"),
  `sinks/{sink_id}/backfill` and `settings`.
- Every route needs the central permission `security.export.manage` in the
  administration mode. Shared migration 0327 already grants it to the
  `super_admin` and `admin` roles. Every write is refused under a
  break-glass elevation.
- A secret is write-only: no answer returns it.
- "Send test event" sends one `platform.sink_test` event to the sink's
  receiver, through the egress guard and the allowlist. It is limited to
  one test for each sink every 10 seconds on each replica, and each
  test is audited. The operator switch off refuses a test.
- The client contract is 1.109. The web and mobile clients are
  regenerated. No `client` operation changes.

**Who is affected.** Deployments where administrators manage SIEM sinks.
Operator sinks (`main.auditExport.sinks[]` and the two environment sinks)
do not change.

**What to do.** Nothing. There is no migration and no new value. An
administrator can create a sink only when the conditions below are true:

- `main.auditExport.allowedTargets[]` lists the target;
- `main.auditExport.administratorSinks.enabled` is `true` (the default);
- the vault master key is set, for a sink with secrets.

To keep administrators from adding sinks, set
`main.auditExport.administratorSinks.enabled: false`, or remove
`security.export.manage` from the roles.

**Rollback.** An older release does not serve the routes. The sink records
stay and are not changed.
