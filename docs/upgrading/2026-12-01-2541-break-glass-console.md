# Break-glass: request, approve and start in the console (#2541, ADR-0059 R3.10a)

**What changed.** The admin console has a **Break-glass** page under
Security (`/admin/app/security/break-glass`) and a page for one request at
the link of the request e-mail (`/admin/app/break-glass/requests/<id>`).
A person asks for an elevation, a second person approves or denies it, and
the first person starts it, all in the console. The start asks for a fresh
sign-in when the sign-in of the session is older than the
re-authentication window. On a SAML deployment the page says that the
sign-in cannot renew the session yet (follow-up #3178) and what to do
instead.

The capability document (`GET /api/v2/admin/console`) now opens the
`break-glass` item in the Security area for any holder of an
`access.breakglass.*` permission, and its `elevation` is the active
elevation of the session that reads it, with the new field `server_time`.
`GET .../elevations/mine` adds `default_duration_minutes` and
`max_duration_minutes`, and `GET .../elevations/pending` adds
`approval_level`. The changes to the API add fields only.

On a screen narrower than 600 pixels, the console navigation starts
collapsed, so a page keeps its width on a phone.

There is no migration.

**Who is affected.**

- The `emergency_access` role now sees the console with one item,
  Break-glass, instead of the page that says it has no administration
  access.
- The `security_auditor` role (through `access.breakglass.review`) now sees
  Break-glass in its navigation. The page tells it that its roles do not
  ask for or approve an elevation. The review page comes in a later release.
- The `admin` and `super_admin` roles see Break-glass in Security.

The Break-glass settings stay a section of Configuration.

**What to do.** Nothing is required. Before you rely on the e-mail link,
check that the deployment's public address (`DEPLOYMENT_URL`) is the
address approvers open. See
[Break-glass access](../../apps/elitea-docs/src/content/docs/admin/break-glass.mdx#in-the-console).
