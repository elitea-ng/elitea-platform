---
date: 2026-12-05
---
## Client addresses on security signals are shortened after a day

The security signal ledger keeps the clear client address of an `access.*` signal only for the ledger delay (24 hours by default, never less than the longest rule window), then shortens it to its /24 or /48. Epochs under a legal hold keep the address until the hold is released, and erasing a person still clears theirs. Switching the export to full addresses now raises `platform.sink_changed`. See [Client addresses on signals](/admin/enterprise-controls/audit-evidence-and-retention#client-addresses-on-signals).
