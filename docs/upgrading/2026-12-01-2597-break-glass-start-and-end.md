# Break-glass: start and end an elevation (#2597, #3087, ADR-0059)

**What changed.** Two new administration routes make break-glass usable:

- `POST /api/v2/admin/access/elevations/{elevationID}/start` starts an
  approved request, in the browser session that made it, after a sign-in
  within the re-authentication window of the Break-glass section (15
  minutes by default and at most). An older sign-in answers `401
  reauthentication_required`. An approval older than the request lifetime
  answers `410 elevation_approval_expired`. The expiry is fixed at the start;
  there is no extension.
- `POST /api/v2/admin/access/elevations/{elevationID}/end` ends an active
  elevation: the holder their own, a standing holder of
  `access.breakglass.approve` anyone's.

The Break-glass section of Configuration is now in force (`in_force: true`):
the request lifetime and the re-authentication window apply to every start.

Under an elevation, a write of a guardrail row of the gateway governance and
a project delete are no longer refused (`elevation_restricted`). Each is
announced in the transaction of the change: one `admin.elevation`
`critical_change` security audit event and the notices of an activation. If
the event cannot be written, the change is rolled back.

A limited sign-in (`/auth/oidc/login?max_age=…`, or SAML with
`ForceAuthn`) now renews the browser session that started it, in place,
when the end of the sign-in presents that same live session of the same
person and the identity provider proves a newer authentication. The session
keeps its reference and its expiry; its cookie value is replaced, and the
security audit event `admin.access.session_reauthenticated` is written in
the same transaction. Before, every limited sign-in wrote a new session
(ADR-0059 R1.10a). Every other sign-in still writes a new session.

There is no migration.

**Who is affected.** After the upgrade, these people can use break-glass
with no other change:

- `access.breakglass.request` (request and start): the `emergency_access`,
  `admin` and `super_admin` roles, and any custom role that holds it.
- `access.breakglass.approve` (approve, deny, and end another person's
  elevation): the `admin` and `super_admin` roles, and any custom role that
  holds it.

A person under an elevation can now write guardrail rows and delete
projects, if the level of the elevation holds the permission.

**What to do.** Review who holds the two permissions above, and remove
`emergency_access` from anyone who must not request an elevation. Configure
outbound e-mail before you rely on break-glass, so that approvers and the
security audience hear of each start. See
[Break-glass access](../../apps/elitea-docs/src/content/docs/admin/break-glass.mdx).
