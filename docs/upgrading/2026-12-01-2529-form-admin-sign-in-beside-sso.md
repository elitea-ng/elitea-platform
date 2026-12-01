# Form sign-in by an administrator beside single sign-on (#2529, ADR-0059 R2.15)

**What changed.**

- Behaviour is unchanged by default. A Form session keeps its administration
  permissions, as before.
- **A new security audit event per sign-in.** In a deployment where Form
  sign-in is on (`ELITEA_FORM_LOGIN_ENABLED=true`) and an identity provider is
  enabled, each Form sign-in of a person who holds an administration role
  writes `ai.elitea.security.v1.admin.elevation` with the action
  `admin.elevation.local_admin_signin`, in the transaction that creates the
  session. An identity provider is enabled when OIDC is configured from the
  environment (`OIDC_ISSUER_URL`) or a provider row in Configuration,
  Authentication is enabled. A SIEM mapping may need the new action. If the
  event cannot be written, the sign-in fails with `503`.
- **A new key of the `break_glass` section**, `refuse_form_admin` (boolean,
  default `false`; **Refuse Form administration** in Configuration,
  Break-glass). With it on and an identity provider enabled, a Form session
  resolves no administration permission: administration routes answer `403`
  to it, and the person keeps project access. It is read on each request.
  A Form-only deployment is not affected.
- **A new access posture check**, `form_admin_beside_single_sign_on`
  (`warn`): Form sign-in is on, an identity provider is enabled, the key is
  off and a sealed credential can be used.

**What to do.**

- Nothing is required.
- On a mixed deployment, issue a sealed break-glass credential
  (`elitea-main break-glass issue --user <person> --level super_admin`), then switch
  **Refuse Form administration** on. Administrators then use single sign-on,
  and the sealed sign-in when the identity provider is down. Do not switch
  it on before a sealed credential exists if Form sign-in is your only way
  to repair the identity provider.
