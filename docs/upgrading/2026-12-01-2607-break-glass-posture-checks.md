# Access posture: the break-glass checks (#2607)

**What changed.** `GET /api/v2/admin/access/posture` gains eleven break-glass checks (ADR-0059 R2.14b). Five are
`fail`: `no_emergency_path`, `break_glass_approval_off`, `sealed_without_trusted_proxies`,
`sealed_credential_expired` and `no_notice_channel`. Five are `warn`: `break_glass_too_few_approvers`,
`break_glass_no_independent_reviewer`, `unreviewed_elevations`, `sealed_credential_expiring` and
`unbound_sealed_credential`. One is `info`: `sealed_without_network_range`. Each check's `facts` gains two arrays that
are always present: `credentials` (a sealed credential's id, label, level, whether it is unbound, and its issue and
expiry dates, never its selector) and `elevations` (elevation ids). Shared migration 0289 adds the item kind
`unreviewed` to `elitea_auth.admin_elevation_items`. The elevation reconciler now writes it in the transaction that
moves an elevation to `unreviewed_no_reviewer`, so the posture list knows when the move happened.

**Who is affected.** Operators and holders of `access.roles.view`.

- A deployment where single sign-on is the only way in sees `no_emergency_path` fail until a usable sealed
  credential of the level `super_admin` is issued. That includes Form sign-in enabled beside single sign-on:
  the single sign-on plane owns `/auth`, so the Form sign-in routes are not served.
- A deployment with no mailer and no notice webhook sees `no_notice_channel` fail.
- A deployment where fewer than two people hold `access.breakglass.approve`, or where only administrators hold
  `access.breakglass.review`, sees a warning. A fresh install starts with both.
- A client that reads `facts` with a closed schema sees the two new arrays.

**What to do.** Read the list once after the upgrade and clear what it reports: see
[Posture checks](../../apps/elitea-docs/src/content/docs/admin/break-glass.mdx#posture-checks). To clear
`no_emergency_path`, run `elitea-main break-glass issue --level super_admin` from the main workload and keep the
credential as the runbook says. The migration dates every elevation that is already `unreviewed_no_reviewer` at the
upgrade, so each one is listed for up to 90 days unless a global administrator acknowledges it first.
