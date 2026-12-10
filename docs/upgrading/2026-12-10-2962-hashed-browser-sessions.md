# Browser sessions stored by hash; older signed cookies refused by default (#2962)

**What changes.**

- Shared migration 0368 adds `elitea_auth.browser_sessions.id_hash`, the
  SHA-256 of the identifier in the `elitea_session` cookie. It fills the hash
  for every existing row and replaces the stored identifier with a random row
  key. The database then holds no value that signs a browser in.
- `ELITEA_SESSION_REJECT_LEGACY_COOKIES` now defaults to `true`: the older
  signed session cookie (the format from before shared migration 0117) is
  refused. Values: unset or `true` refuses it; `false` accepts it for one more
  release; any other value stops elitea-main at start. The setting applies to
  every deployment with a database, with single sign-on, Form sign-in or both.

**Who is affected.** Every deployment with a database. A deployment with OIDC
or SAML sign-in also sees the rollout and rollback effects below.

**During the migration.** 0368 locks `browser_sessions` while it hashes every
row and builds one index. Browser requests wait for that, usually for less
than a second. The migration waits at most 10 seconds for the lock. If a long
transaction holds it longer, the migration stops with
`canceling statement due to lock timeout`, changes nothing, and runs again at
the next start of elitea-main. Retry at a quieter time if it repeats.

**During the rolling update.**

- A replica of the previous release cannot find any session after the
  migration. A sign-in that an old pod serves stores a session that no pod
  can read, and a request that reaches an old pod is signed out. So sign-in
  fails for some requests until every pod runs the new release.
- Keep the rollout short: let the new pods start together (for example a
  larger `maxSurge`, or `maxUnavailable` high enough that the old pods go
  quickly), and roll out at a quiet time.
- No session row and no data is lost. A person signed in before the upgrade
  stays signed in on the new pods.

**What to do.**

- Roll out quickly, as above. A person who is signed out during the rollout
  signs in again after it.
- A person who still holds an older signed cookie signs in again.
- To accept the older signed cookie for one more release, set
  `ELITEA_SESSION_REJECT_LEGACY_COOKIES=false` (compose) or
  `main.env.ELITEA_SESSION_REJECT_LEGACY_COOKIES: "false"` (Helm). Remove it
  before the next release, which removes the value.

**Rollback.** The previous release cannot read the hashed rows. Before you
start it again, run this SQL on the database:

```sql
DROP TRIGGER IF EXISTS browser_session_hash_id ON elitea_auth.browser_sessions;
ALTER TABLE elitea_auth.browser_sessions ALTER COLUMN id DROP DEFAULT;
ALTER TABLE elitea_auth.browser_sessions ALTER COLUMN id_hash DROP NOT NULL;
```

After the rollback every person signs in again once: their sessions are
stored by hash, and the previous release finds a session only by its
identifier. No other data is affected. Leave the `id_hash` column in place.

The migration ledger still records 0368 as applied, so the next upgrade does
not run it again. Before you upgrade again, run
`services/elitea-main/migrations/shared/0368_browser_session_id_hash.sql` of
the new release by hand on the database. It is idempotent: it restores the
trigger and hashes the sessions the previous release wrote.
