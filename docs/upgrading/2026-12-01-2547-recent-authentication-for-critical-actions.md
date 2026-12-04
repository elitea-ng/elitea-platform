# Critical administration actions ask for a recent sign-in (#2547, ADR-0059 R4.1)

**What changed.** Every action that the administration action table marks
`critical` now asks a browser session for a sign-in within the
re-authentication limit of R1.10a, `ELITEA_SESSION_REAUTHENTICATION_MAX_AGE`
(15 minutes by default). This is not a new setting. The list of critical
actions is the generated table in
`docs/upgrading/2026-11-24-2506-tokens-refused-on-critical-actions.md`.

A browser session (OIDC, SAML or Form) whose sign-in is older than the limit,
or whose sign-in time is unknown, gets `401` with the code
`reauthentication_required`. The headers `X-Elitea-Reauthentication-Max-Age`
and `X-Elitea-Reauthentication-Method` are set as for the other
recent-sign-in checks. The admin console handles this answer itself: it sends
the person through the sign-in and back, then offers to finish the action
with the same values and reason.

Some save routes are critical only for some changes, and the request alone
does not show which. Each of these always asks:

- `PUT /api/v2/admin/retention/policies/{dataClass}`, and the project override
  `PUT` and `DELETE`, in case the request shortens a policy;
- `POST`, `PUT` and `DELETE /api/v2/admin/gateway/governance[/{id}]`, in case
  the row is a guardrail;
- `PUT /api/v2/admin/gateway/providers/{configID}`, in case it changes routing;
- `PUT /api/v2/admin/identity_providers/administration/{key}`, in case it
  changes trust or disables the provider.

**Who is affected.**

- People who use the admin console from a session signed in more than 15
  minutes ago: they are asked to sign in again before a critical change.
- Scripts that drive these routes with a browser session cookie: they now get
  the `401`. Personal access tokens are unchanged, because they were already
  refused on critical actions (`token_critical_action_refused`), apart from
  the written identity-trust exception.
- A sealed break-glass session is not asked on the identity-trust repair
  actions, including the identity provider save. Its other critical actions
  answer `401` with no method header: it cannot sign in again.
- **SAML:** the `ForceAuthn` sign-in writes a new session instead of renewing
  the one that asked (follow-up #3178). The action succeeds when it is
  replayed from the new session, as long as the person's standing roles allow
  it. An elevation is bound to the old session, so an action that needed the
  elevation is refused in the new one. Sign in again first, then start the
  elevation and act within the window.

**What to do.** Nothing for most deployments. If your identity provider does
not send `auth_time` (OIDC), or your SAML deployment does not honour
`ForceAuthn`, critical actions cannot be completed from the console; see
"Recent authentication" in the admin authentication guide. The E2E stacks
of this repository set a 24-hour limit for their own journeys. Do not copy
that value into a deployment.
