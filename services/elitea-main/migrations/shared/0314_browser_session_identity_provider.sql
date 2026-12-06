-- 0314_browser_session_identity_provider.sql — the identity provider of a
-- browser session (ADR-0058 E10.3, issue 2475).
--
-- The session lifecycle relay (shared 0200, internal/auth/browsersession
-- lifecycle.go) writes one centry.audit_events row per sign-in, sign-out,
-- revocation and expiry, and names the sign-in plane only
-- (`provider=oidc|saml|form`). One column, so the row can also name WHICH
-- configured identity provider signed the person in:
--
--   elitea_auth.browser_sessions.idp_id
--       the provider_key of the elitea_auth.identity_providers row (shared
--       0095) the OIDC or SAML sign-in went through: a lower-case slug,
--       never a secret. NULL when the plane has no provider row (a Form
--       sign-in, or the OIDC provider configured by environment variables),
--       for every session that exists today, and for a row a replica of the
--       previous release writes during a rolling upgrade. The relay then
--       writes the plane only, as before.
--
-- The check admits exactly the form identityproviders.NormalizeKey produces,
-- so the value can never carry a space, a separator of the audit row's
-- `key=value` entity name, or anything that was not a provider key.
--
-- Additive only, no backfill, no permission. Idempotent. No BEGIN/COMMIT: the
-- ledgered runner wraps the file.

ALTER TABLE elitea_auth.browser_sessions
    ADD COLUMN IF NOT EXISTS idp_id text
        CONSTRAINT browser_sessions_idp_id_key_form CHECK (idp_id ~ '^[a-z0-9]+(_[a-z0-9]+)*$' AND length(idp_id) <= 128);

COMMENT ON COLUMN elitea_auth.browser_sessions.idp_id IS
    'The provider_key of the identity provider (elitea_auth.identity_providers) the sign-in went through; NULL for a Form sign-in, an environment-configured provider, or a session written before ADR-0058 E10.3. Named on the session lifecycle audit rows as idp=<id>.';
