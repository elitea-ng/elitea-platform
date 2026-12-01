# Form sign-in by an administrator beside single sign-on (#2529, ADR-0059 R2.15)

**What changed.**

- Behaviour is unchanged by default. A Form session keeps its administration
  permissions, as before.
- **Which plane serves sign-ins.** Main selects the sign-in plane when it
  starts. If an identity provider is configured at start (OIDC from the
  environment, `OIDC_ISSUER_URL`, or an enabled provider in Configuration,
  Authentication), single sign-on owns `/auth` and the Form sign-in page is
  not served. Only Form sessions issued before that restart still
  authenticate. If Main starts with Form only and a provider is enabled later
  in the console, Form keeps serving sign-ins until a restart. This release
  does not change that.
- **A new security audit event per sign-in.** Where Form sign-in is enabled
  (`ELITEA_FORM_LOGIN_ENABLED=true`) and an identity provider is configured,
  each Form sign-in of a person who holds an administration role writes
  `ai.elitea.security.v1.admin.elevation` with the action
  `admin.elevation.local_admin_signin`, in the transaction that creates the
  session. A SIEM mapping may need the new action. If the event cannot be
  written, the sign-in fails with `503`.
- **A new key of the `break_glass` section**, `refuse_form_admin` (boolean,
  default `false`; **Refuse Form administration** in Configuration,
  Break-glass). It is in force, and it is read on each request. With it on
  and single sign-on serving sign-ins (a provider configured and single
  sign-on started at boot), a Form session resolves no administration
  permission: administration routes answer `403` to it, an elevation grants
  it nothing, and it cannot approve a desktop or mobile sign-in. The person
  keeps project access; a `super_admin` keeps access to every project, which
  follows the role name. While Form is the sign-in plane, the key has no
  effect.
- **Switching the key off needs a standing `admin.auth.users.super_admin`.**
  Each change writes `ai.elitea.security.v1.admin.access.changed` of the kind
  `break_glass_form_admin`, with the reason code `form_admin_refusal_on` or
  `form_admin_refusal_off`. A SIEM mapping may need the new kind.
- **A new access posture check**, `form_admin_beside_single_sign_on`
  (`warn`): Form sign-in is enabled, single sign-on serves sign-ins, the key
  is off, and a sealed credential of the level `super_admin` of an active
  account can be used.

**What to do.**

- Nothing is required.
- On a deployment that started single sign-on and still has Form sessions,
  issue a sealed break-glass credential
  (`elitea-main break-glass issue --user <person> --level super_admin`), then
  switch **Refuse Form administration** on. Administrators then use single
  sign-on, and the sealed sign-in when the identity provider is down.
