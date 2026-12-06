# Browser session events name the identity provider (#2475, ADR-0058 E10.3)

**What changes.**

- Shared migration `0314_browser_session_identity_provider.sql` adds the
  nullable column `elitea_auth.browser_sessions.idp_id`. It holds the key of
  the identity provider row (`elitea_auth.identity_providers.provider_key`)
  an OIDC or SAML sign-in went through, and a check constraint admits only the
  provider key form. No backfill, no lock beyond the brief `ALTER TABLE`, no
  permission.
- The session lifecycle audit rows (`event_type` `session`, written by the
  routine `main.browser_session_audit`) add ` idp=<key>` to `entity_name`
  after `provider=<plane>` when the session has a provider key, for example
  `provider=oidc idp=corporate_sso reason=idle`. A Form sign-in, a sealed
  break-glass sign-in, the OIDC provider configured by environment variables
  and every session that started before the upgrade write the plane only, as
  before.
- During a rolling upgrade, a replica of the previous release creates
  sessions without the column; their rows show the plane only.

**Who is affected.** Installs that export the audit trail to a SIEM and parse
`entity_name` of `session` events: a new `idp=` entry can appear between
`provider=` and `reason=`.

**What to do.** Parse `entity_name` as space-separated `key=value` entries
rather than by position.
