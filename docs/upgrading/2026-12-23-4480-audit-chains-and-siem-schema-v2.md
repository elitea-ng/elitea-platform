# Audit evidence and SIEM events at the switch to GUIDs (ADR-0068, #4480)

**What changed.** At the switch, the admin audit chain and every security audit chain end, and new chains start
(partition: the nil GUID for the platform, the project GUID for a project). Old evidence is not changed. The SIEM
envelope becomes `elitea.audit.v2`: the same field names, `tenant.project_id` is a GUID or null, and `chain.partition`
of a new chain is a GUID. The CEF line carries the project as the vendor key `eliteaProjectId`, and the OTLP attribute
`elitea.audit.tenant.project_id` is the GUID. The signed domain labels of chain links and checkpoints
(`elitea.audit.v1/chain.link`, `elitea.audit.v1/chain.checkpoint`) do not change.

**Who is affected.** Operators with a SIEM sink or a rule that reads `schema`, `tenant.project_id` or the CEF `cn1`
project field. There is no period with both versions.

**What to do.** Before the switch: wait until every audit event is delivered and every export position has caught up
(the switch refuses to close otherwise, with no override). Change rules to read `tenant.project_id` as text and to
accept `elitea.audit.v2`. Update `tools/audit-export-verify` (it accepts a GUID partition). After the switch: keep the
mapping file with your evidence. Migration `0432` of this branch is renumbered at the merge.
