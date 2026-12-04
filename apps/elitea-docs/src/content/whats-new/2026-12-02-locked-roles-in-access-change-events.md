---
date: 2026-12-02
---
## Access change events name locked roles and operator changes

The `admin.access.changed` security audit event now says which of the roles a change touched were locked built-in roles when it was made (`locked_roles`), so a SIEM rule can rate a change from the event alone. The operator command `elitea-main admin-role` (`grant`, `revoke`, `reset`) now writes this event too, with the source `operator`, beside the `grant.changed` event it already wrote. Build rules on `admin.access.changed` only, so an operator change is not counted twice. See [`admin.access.changed`](/reference/audit-event-schema#adminaccesschanged).
