---
date: 2026-12-01
---
## The Access page lists every administrator with all their roles

**People and access › Access** now opens on an **Administrators** tab: every person who holds an administration role, with every role they hold, and the same picker as the Users page to give or take several roles at once. A role you may not give or take from that person is shown disabled, with the reason the server gives: only a global administrator assigns the global administrator role, the legacy `system` role is never assigned, you do not hold every permission of the role, or the row is your own. Changing administration roles asks for a reason first, as on the Users page.

The permission matrix is now the **Matrix** tab of Access, for a holder of `configuration.roles.permissions.view`. A built-in role's column is marked **Locked**, and its cells cannot be ticked. The old address `/admin/app/roles` opens the tab. The Users page links to Access. See [The Access page](/console/users-and-roles#the-access-page).
