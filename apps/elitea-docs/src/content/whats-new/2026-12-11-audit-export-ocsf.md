---
date: 2026-12-11
---
## Send the audit export as OCSF

**A webhook sink can send OCSF.** Set a webhook sink's format to `ocsf` and every event arrives as pure OCSF 1.1.0 JSON. It goes in a bare JSON array or one event per line, ready for Google SecOps, an Amazon Security Lake pipeline or any other OCSF consumer. The signature still covers the exact bytes. A pseudonymous sink still sends pseudonyms only.

**Every source, one class each.** Security signals get the class of their type. The security audit, the administration audit and the run steps get the class they are stored with. Egress refusals are Network Activity, with the refused destination and the workload that dialled. An event that cannot fill a required attribute is a Detection Finding, never a placeholder. See [Webhook body format](/console/audit-trail#webhook-body-format) and [OCSF classes](/reference/audit-event-schema#ocsf-classes).
