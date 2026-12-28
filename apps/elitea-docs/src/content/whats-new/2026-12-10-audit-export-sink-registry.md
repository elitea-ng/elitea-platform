---
date: 2026-12-10
---
## More than one SIEM export sink

**Operator export sinks.** The audit export is no longer limited to one OTLP endpoint and one webhook. List more sinks in the Helm values (`main.auditExport.sinks[]`), each with its own name, target and secret files, and each with its own position, so a sink that is down does not hold the others back. A new sink starts at the newest event. The two sinks of the `ELITEA_AUDIT_EXPORT_*` variables keep working as before. See [Sink records and operator sinks](/console/audit-trail#sink-records-and-operator-sinks).

**Changes without a restart.** Each sink is now a record. A changed or disabled sink takes effect at the next export pass, and removing a sink from the list deletes its record and its positions at the next start, so retention no longer waits for it.
