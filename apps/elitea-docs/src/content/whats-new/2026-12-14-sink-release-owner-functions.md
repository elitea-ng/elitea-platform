---
date: 2026-12-14
---
## Releasing an export sink's hold always leaves a security audit record

Disabling or deleting an audit export sink, or releasing its positions, lets the retention sweeps delete rows the sink has not received. With separate database roles, the app role can no longer do any of these directly. Functions owned by the database owner do them, and only when the same transaction has written a security audit event about the sink: an administrator's or project owner's change, or the export's own retiring of a sink, each with its actor. See [Audit evidence and retention](/console/enterprise-controls/audit-evidence-and-retention#export-sinks-and-their-positions).
