---
date: 2026-12-14
---
## Export positions and the security audit retention window are out of the app role's reach

The position of each audit export sink is what the retention sweeps wait for before they delete a row no sink has received. With separate database roles, the app role can no longer write a position directly: positions move through functions owned by the database owner, which only move a position forward and only onto a row the export has already read. The saved retention window of the security audit outbox can now be changed only through the database owner connection, as the admin audit trail's window already could. See [Audit evidence and retention](/admin/enterprise-controls/audit-evidence-and-retention#export-sinks-and-their-positions).
