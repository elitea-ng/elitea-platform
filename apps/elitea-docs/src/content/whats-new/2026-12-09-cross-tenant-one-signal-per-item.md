---
date: 2026-12-09
---
## One cross-tenant signal per foreign item, attachments included

A request for a chat attachment of another project answers the same 404 as an unknown file and raises `access.cross_tenant` in the project that was reached, named by its conversation and with the attachment route. Each foreign conversation or attachment a caller reaches is now its own ledger row, naming its own item; only a repeat of the same item within a minute is folded into its row (taxonomy version 1.18.0). The signal reference lists the attachment case. A new test follows such a request from the 404 to the stored signal and checks that the audit trail is unchanged. See [Cross-tenant refusals](/console/enterprise-controls/audit-evidence-and-retention#cross-tenant-refusals-accesscross_tenant).
