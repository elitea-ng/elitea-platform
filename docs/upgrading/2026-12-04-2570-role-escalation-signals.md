# Role policy refusals raise access.escalation_refused signals (#2570, ADR-0058)

**What changes.**

- Each refusal of the no-escalation rule (`role_permission_not_held`,
  `role_own_set_locked`, `role_permission_reserved`,
  `role_super_admin_required`, `role_self_escalation`,
  `role_caller_unresolved`, `role_self_assignment`, `role_set_locked`) now also
  raises one `access.escalation_refused` signal. It is raised where the 403 is
  written and the Audit Trail row is annotated with `role.escalation_refused`.
- The severity follows the refusal code through the signal registry: `high`
  for `role_self_escalation`, `role_permission_reserved` and
  `role_self_assignment`, `medium` for the others. A severity override can
  change a row.
- An administration-plane refusal is in the platform partition; a project
  member changing a project's roles is in that project's partition. The
  signal carries the code, the role and the permissions involved as labels
  (a string that is not a permission name is recorded as
  `unknown_permission`).
- The other refusals of the same writer (the last administrator, a role
  managed by a SCIM group, the reserved break-glass account) stay audit rows
  only.
- The 403 body and the Audit Trail row are unchanged; the signal goes through
  the request-path buffer and the refusal does not wait for it.

**Who is affected.** SIEM and audit consumers of the signal export: the new
signals reach the ledger and, with the export switch on, the SIEM. No
migration, no Helm key, no contract change.

**What to do.** Nothing. Signals are recorded only once the deployment key is
in place.
