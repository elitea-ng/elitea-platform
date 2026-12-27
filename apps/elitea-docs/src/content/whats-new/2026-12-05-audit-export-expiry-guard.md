---
date: 2026-12-05
---
## Retention no longer waits for ever for a failing export

When an export sink stops receiving, retention used to keep every expired row for it, for as long as it stayed down. Now an enabled sink holds expired rows for 72 hours (`main.auditExport.expiryGrace`), then they are deleted. A loss is never silent: Elitea records the exact rows each sink missed, counts them in `elitea_audit_export_expired_unexported_total`, raises a `platform.export_degraded` signal and fires `EliteaAuditExportExpiredUnexported`. This applies to the audit trail, step records and security signals. A disabled sink never holds rows. See [Expiry before export](/console/enterprise-controls/audit-evidence-and-retention#expiry-before-export).
