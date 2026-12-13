# Security signals Export tab (#2412)

**What changes.** The admin console's **Security › Security signals** item has a
new **Export** tab at `/admin/app/security/signals/export`. It reads the
existing routes `GET /api/v2/admin/audit_export/sinks`,
`POST /api/v2/admin/audit_export/sinks/{sink_id}/test` and
`POST /api/v2/admin/audit_export/sinks/{sink_id}/dead_letters/redrive`, which
keep their `security.export.manage` gate. It lists only the operator and
administrator sinks; project sinks are not shown.

**Who is affected.** Operators who hand the Security signals item to people
without `security.export.manage` (for example the Security auditor role): they
see the tab, and it says the permission is missing rather than listing sinks.
"Send test event" and "Re-drive dead letters" are new one-click actions for
holders of `security.export.manage`. Each one is audited, as the routes
already were.

**No action needed.** No migration, no new setting, no route change.
