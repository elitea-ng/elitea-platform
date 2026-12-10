# Browser sessions stored by hash; older signed cookies refused by default (#2962)

**What changes.**

- Shared migration 0368 adds `elitea_auth.browser_sessions.id_hash`, the
  SHA-256 of the identifier in the `elitea_session` cookie. It fills the hash
  for every existing row and replaces the stored identifier with a random row
  key. The database then holds no value that signs a browser in.
- `ELITEA_SESSION_REJECT_LEGACY_COOKIES` now defaults to `true`: the older
  signed session cookie (the format from before shared migration 0117) is
  refused. Values: unset or `true` refuses it; `false` accepts it for one more
  release; any other value stops elitea-main at start.

**Who is affected.** Every deployment with OIDC or SAML sign-in and a database.

**What to do.**

- Expect one sign-out during the rolling update. A replica of the previous
  release cannot find a session after the migration, so a person whose request
  reaches an old pod signs in again. No session row and no data is lost, and a
  person already signed in before the upgrade stays signed in on the new pods.
- A person who still holds an older signed cookie signs in again.
- To accept the older signed cookie for one more release, set
  `ELITEA_SESSION_REJECT_LEGACY_COOKIES=false` (compose) or
  `main.env.ELITEA_SESSION_REJECT_LEGACY_COOKIES: "false"` (Helm). Remove it
  before the next release, which removes the value.
