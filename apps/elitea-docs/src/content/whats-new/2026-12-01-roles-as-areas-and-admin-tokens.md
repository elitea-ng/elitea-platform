---
date: 2026-12-01
---
## Roles as console pages, role comparison and administration tokens on Access

The Access page has four more tabs:

- **Roles** shows each administration role as the console pages it opens, each at view or change, with its kind and whether its set is locked, instead of raw permission names.
- **Compare** puts two roles side by side: the pages each opens and the permissions only one of them holds.
- **Tokens** lists the personal access tokens that carry administration access, scoped or with all of their owner's access, with the owner, the scopes, the expiry and when each was last used. It never shows a token value.
- **Break-glass account** shows the reserved break-glass account, which no other page lists, and the sealed credentials (metadata only), to holders of `access.breakglass.manage`. Each view of the credential list is recorded in the security audit.

A **Posture** tab shows the access posture checks to holders of `access.roles.view`. See [The Access page](/console/users-and-roles#the-access-page).
