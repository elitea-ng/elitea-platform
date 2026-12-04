# The Access page: roles as areas, comparison, tokens and the break-glass account (#2616, ADR-0059 R3.9c)

**What changed.**

- New read-only tabs on **People and access › Access**: Roles, Compare,
  Tokens, Break-glass account and Posture. They read existing routes
  (`/api/v2/admin/access/role-definitions[/compare]`, `/access/tokens`,
  `/access/sealed_credentials`, `/access/posture`) with their existing gates.
- `GET /api/v2/admin/access/tokens` returns a new field per row,
  `last_used_at` (date-time or `null`), read from the credential inventory's
  last-use record (`elitea_identity.credential_last_use`, shared 0208). It is
  additive: clients that ignore unknown fields are unaffected.
- The Break-glass account tab is shown only to holders of
  `access.breakglass.manage`, because its only source, the sealed credential
  list, needs that permission. Each opening of the tab in a page view reads
  the list once, and each read is recorded as the security audit event
  `admin.elevation.credential_list`; expect one such event per view by a
  holder.
- The Users page no longer shows a row for `break-glass@centry.user` even if
  a server still returns it.

**No migration. No configuration change.**

**Who is affected.** SIEM rules that alert on `admin.elevation.credential_list`:
a holder of `access.breakglass.manage` who opens the tab now produces one
event per view.
