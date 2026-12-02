# Access review export (#2549)

**What changed.** A new read, `GET /api/v2/admin/entitlements/access_review`, exports an access review (ADR-0059
R4.3): the sets `role_holders`, `role_history`, `tokens` and `elevations`, as one JSON document or one set as CSV,
for a period given by `from` and `to`. The Access page has a control that downloads it. Each export writes a row to
the audit trail (`centry.audit_events`, entity type `access_review`) before it sends data, and answers `503` when
that row cannot be written. No migration.

**Who is affected.** Holders of `access.roles.view`, `admin.auth.users`, `modes.users` or `entitlements.export`,
which includes the built-in `security_auditor` role. Nothing changes for other callers. The project entitlement
export (`GET /api/v2/admin/entitlements`) is unchanged and stays on `entitlements.export`.

**What to do.** Nothing is required. If your review process keeps the file, store it where that process says:
Elitea does not keep a copy. A SIEM that reads the audit trail sees a new action text, `export access review <format>`.
See [Export an access review](../../apps/elitea-docs/src/content/docs/admin/users-and-roles.mdx#export-an-access-review).
