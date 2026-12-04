# Administration roles from SCIM groups (#2550)

**What changed.** A SCIM group binding can now give a central administration role (for example `llm_manager`)
to every member of the group, not only a project role (ADR-0059 R4.4a).

- Shared migration `0291` adds `mode` (`project` or `administration`) to `elitea_auth.scim_group_bindings` and
  lets `project_id` be empty for an administration binding. Every existing binding becomes `mode = 'project'`
  and keeps its id, project, role, external id and members.
- `POST|PUT /api/v2/admin/scim_group_bindings/administration[/{id}]` accept `mode`. A body without `mode` is a
  project binding, as before. An administration binding sends `"mode": "administration"` and no `project_id`.
  The binding view returns `mode`; an administration binding returns `project_id: 0`.
- Only a global administrator (a standing holder of `identity.sso.trust.manage`), without an elevation,
  creates, changes or deletes a binding to an administration role. `super_admin`, `admin` and custom roles
  are never bound. New refusal codes: `scim_admin_binding_trust_required`, `role_not_bindable` (both `403`).
- A member who joins or leaves the group gets or loses the role. Each change is a role change record with the
  source `scim` and the binding id, and an `admin.access.changed` event. A member keeps the role that a console,
  API or operator grant, or a second binding, also gives.
- A SCIM group change that would take the last administrator's role is refused whole with `409`.
- `set_admin_role` and `DELETE /api/v2/admin/modes/administration` refuse to take a role that a binding gives,
  with `409 role_managed_by_group` and a `bindings` list. The operator command `elitea-main admin-role revoke`
  is not refused.
- A `PUT` of an administration binding without `mode` is refused with `400`. The console lists such a binding
  without a project and disables **Edit** for it until #2622.
- A grant of a role that a group already gave, through `POST /api/v2/admin/modes/administration`, the operator
  command or a first sign-in of an initial administrator, now writes a `granted` record, so the role survives
  the group.
- SCIM may now rename, suspend and deprovision an account whose every administration role a group gives.
- A group change that takes `access.breakglass.review` from a reviewer of a pending elevation review is refused
  with `409` until the review ends.
- `PUT /Groups/{id}` applies the rename and the members in one transaction.
- Only a push to an administration binding takes the global role-writes lock; project pushes do not.
- The SCIM group extension `urn:elitea:params:scim:schemas:extension:projectgrant:2.0:Group` adds `mode`.

**Who is affected.** Operators who use SCIM groups, and automation that calls the binding routes or the
assignment routes. Project bindings work as before.

**What to do.** Nothing for existing bindings. Automation that removes administration roles should handle
`409 role_managed_by_group`: remove the person from the group at the identity provider instead.
