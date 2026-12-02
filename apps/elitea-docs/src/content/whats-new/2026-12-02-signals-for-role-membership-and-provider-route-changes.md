---
date: 2026-12-02
---
## Security signals for role, membership and provider route changes

Three security signal types join the taxonomy (version 1.1.0): `access.admin_role_changed`, `access.admin_membership_granted` and `platform.llm_route_changed`. Each is derived from the `admin.access.changed` event of the change, in the same transaction, names that event, and is rated `default`, `raised` or `break_glass` from facts the event carries: a change to an administrator or locked role, a membership written into a project by someone outside it, a provider endpoint moved, and anything done under a break-glass elevation. A signal never blocks the change. Signals are stored once the deployment key of a later release is in place; until then they are counted and dropped. See [Security signal types](/reference/security-signal-types#administration-types).
