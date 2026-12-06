# Audit export: retention waits for a sink for 72 hours, then counts the loss (#2396, ADR-0058)

**What changes.** This reverses the old rule "retention never deletes past
the slowest export position".

- Before: an expired row of the admin audit trail or a run's step records
  that an export sink had not received was kept for ever, so a dead sink
  grew the tables without bound.
- Now: an expired row (admin audit trail, run step records, or a closed
  epoch of the security signal ledger) that an **enabled** sink record has
  not received is held for the **export grace**, then deleted. A disabled or
  deleted sink record never holds. The delete records the exact loss per
  sink in the new table `elitea_runtime.audit_export_expiry_losses` (shared
  migration 0312) in the same transaction. elitea-main raises one
  `platform.export_degraded` signal per loss row and adds the rows to the new
  counter `elitea_audit_export_expired_unexported_total{stream,sink}`.
- New chart value `main.auditExport.expiryGrace`, default `72h` (1h to
  2160h). It renders `ELITEA_AUDIT_EXPORT_EXPIRY_GRACE` for elitea-main and
  `AUDIT_RETENTION_EXPORT_GRACE` for elitea-scheduler. An explicit env entry
  for either still wins. A value that does not parse or is outside the
  bounds is refused, even with export off (elitea-main refuses to start; the
  scheduler logs the refusal and skips both sweeps that use it); it never
  falls back to the default.
- New alert `EliteaAuditExportExpiredUnexported` (critical) in the export's
  PrometheusRule, firing on any increase of the counter.

**Who is affected.** Installs with an audit export configured whose sink has
been failing for longer than the retention window plus 72 hours: on the first
passes after the upgrade those rows are deleted and counted as lost, and the
alert fires. Installs that switched the export off but kept the sink records
and positions are affected the same way. Installs without export sink
records: no change.

**What to do.**

1. Before upgrading, check for positions that are behind and not moving:
   `SELECT k.name, c.stream, c.updated_at FROM elitea_runtime.audit_export_cursors c JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id WHERE k.enabled ORDER BY c.updated_at`.
   Fix the receiver, or retire the sink (see "Export sinks and their
   positions" in the admin guide) if it is gone.
2. If your SIEM outages can last longer than 72 hours, set
   `main.auditExport.expiryGrace` before upgrading.
3. Route `EliteaAuditExportExpiredUnexported` to your on-call. When it fires,
   read `elitea_runtime.audit_export_expiry_losses` for the time range your
   SIEM is missing.

Upgrade order: the scheduler keeps the old unlimited hold until elitea-main
has applied migration 0312, so either order is safe.
