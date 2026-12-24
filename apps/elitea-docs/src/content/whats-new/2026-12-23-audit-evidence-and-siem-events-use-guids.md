---
date: 2026-12-23
---

## Audit evidence and SIEM events use GUIDs

After the switch to GUIDs, the audit trail starts new hash chains that name projects by GUID. The old chains end at the switch and still verify as before. The audit pages of a project show the rows written after the switch.

Events sent to your SIEM use schema `elitea.audit.v2`. The field names are the same. `tenant.project_id` is a GUID or null, and `chain.partition` of a new chain is a GUID. There is no period when both versions are sent. Legal holds keep the old number next to the GUID, so an old hold still protects old evidence. See [The chains at the switch to GUIDs](/admin/enterprise-controls/audit-evidence-and-retention#the-chains-at-the-switch-to-guids) and the [audit event schema](/reference/audit-event-schema).
