# Security signals Export tab (#2412)

**What changes.** The admin console's **Security › Security signals** item has a
new **Export** tab at `/admin/app/security/signals/export`. It reads the
existing routes `GET /api/v2/admin/audit_export/sinks`,
`POST /api/v2/admin/audit_export/sinks/{sink_id}/test` and
`POST /api/v2/admin/audit_export/sinks/{sink_id}/dead_letters/redrive`, which
keep their `security.export.manage` gate. It lists only the operator and
administrator sinks; project sinks are not shown.

The console capability document (`GET /api/v2/admin/console`, client
contract 1.120) adds the action `security_export_manage`, held with
`security.export.manage`; the console shows the tab only to its holders.

**Who is affected.** Holders of `security.export.manage` (`super_admin` and
`admin` by default, or a custom role you gave it) see the new tab. "Send test
event" and "Re-drive dead letters" are new one-click actions for them. Each one
is audited, as the routes already were. The Security auditor does not see the
tab. A client that validates the console document against a closed list of
action ids must accept the new one.

**No action needed.** No migration, no new setting, no route change.
