---
date: 2026-12-02
---
## Bind identity provider groups to administration roles in the console

The binding dialog of the **SCIM** page can now give an administration role, for example `llm_manager`, to every member of a group. Before, this needed the API.

- Only a caller who holds `identity.sso.trust.manage` by a standing role, without an elevation, sees the administration target. In practice this is a global administrator (`super_admin`), not a platform administrator (`admin`). `super_admin`, `admin` and custom roles are shown disabled with the reason.
- The save goes through the critical-action dialog with a reason. An administration binding can now be edited.
- The Administrators tab of Access names the group and the binding of a role that a group gives, and disables its removal. **Grant directly** keeps the role when the person leaves the group.

See [Bind a group in the console](/console/authentication#bind-a-group-in-the-console).
