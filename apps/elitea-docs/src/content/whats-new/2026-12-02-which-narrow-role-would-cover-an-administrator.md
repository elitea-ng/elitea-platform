---
date: 2026-12-02
---
## See which narrow role would cover an administrator

The **Administrators** tab of Access now shows, for each holder of `admin` or `super_admin`, which built-in narrow roles would cover the person's recent administrative actions. Use it to move a person from a broad role to narrow ones.

- The answer reads the person's audit trail of the last 90 days, up to the latest 5000 actions, and says when it reads fewer days.
- Actions that no narrow role allows, and actions that could not be matched to a permission, are listed by method and route. Request bodies and targets are never shown.
- Only changes are in the audit trail, not reads.
- To see it, you need `access.roles.view` and the audit trail permission `models.admin.audit_trail.view`. The page assigns nothing.

See [Which narrow role would cover the actions](/console/users-and-roles#which-narrow-role-would-cover-the-actions).
