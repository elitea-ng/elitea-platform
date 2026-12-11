# Per-purpose signing keys (#2972)

**What changes.**

- `APPLICATION_SECRET_KEY` was the key, or the root of the key, of many
  unrelated values. elitea-main now has a key registry with one key set per
  *purpose*, and the registry is the only code that reads
  `APPLICATION_SECRET_KEY`:
  `pat` (validation of legacy-format personal access tokens), `sso_session`
  (the legacy signed session cookie, the OIDC and SAML sign-in state
  cookies, the shared chat unlock grant), `run_token`, `vector_token`,
  `publish_validation` (agent and skill pre-publish tokens),
  `signin_limiter` (the sign-in attempt limiter and the sealed page's client
  digest) and `internal_obo` (only when `ELITEA_INTERNAL_OBO_SIGNING_KEY` is
  not set).
- New optional `ELITEA_KEYS_FILE`: a JSON file of key ids per purpose, with
  an active key id and an overlap window (`verify_until`) for each earlier
  one. The chart mounts it read-only from `main.keys.existingSecret`. Format
  and rules: deployment/configuration in the docs, "Per-purpose signing
  keys".
- Run, vector and publish-validation tokens now name the key id they were
  signed under. A token from an earlier release names none and is checked
  against the key id `app`, the key derived from `APPLICATION_SECRET_KEY`.
  A publish-validation token is now 152 hexadecimal characters (it was 144).
  Clients treat it as an opaque string.
- The DeepWiki and Inventory callback tokens are random tokens stored as a
  hash (#2961). They have no signing key, and the keys file refuses an entry
  for them.

**Who is affected.** Every deployment, without action. A purpose that the
keys file does not configure keeps deriving its key from
`APPLICATION_SECRET_KEY` exactly as before: every session, cookie, link and
token signed before the upgrade stays valid, and so does every one signed
during a rolling update by either release.

**What to do.**

- Nothing is required.
- To give a purpose its own key (recommended for `run_token`,
  `vector_token`, `publish_validation` and `sso_session`):
  1. generate a key: `openssl rand -base64 32 | tr '+/' '-_'`;
  2. write the file with the new key id active and `app` kept for the
     overlap, for example
     `{"purposes":{"run_token":{"active":"k1","keys":{"k1":{"key":"<key>"},"app":{"verify_until":"<now + 2 days>"}}}}}`;
  3. create a Secret with the item `keys.json`, set
     `main.keys.existingSecret`, and roll out elitea-main;
  4. after `verify_until`, remove the `app` entry.
- To rotate a purpose later, add the new key id as `active`, give the old
  one a `verify_until`, roll out, and remove it after the window. The
  window must outlast the purpose's longest-lived value (run token 24 h,
  legacy session cookie 24 h, vector token 1 h, publish-validation token
  30 min, sign-in state cookie 5 min; a shared chat unlock grant lasts as
  long as the browser session).
- `sso_session` still signs with `APPLICATION_SECRET_KEY` itself in this
  release, because a replica of the previous release verifies nothing else
  during the rolling update; it already verifies the derived key. A later
  release signs with the derived key and keeps verifying the raw secret
  until 2027-03-01. An `sso_session` entry in the keys file separates the
  two at once.
- elitea-main refuses to start on a malformed keys file, an unknown
  purpose, a key shorter than 32 bytes, a key reused across key ids or
  purposes or equal to `APPLICATION_SECRET_KEY`, a non-active key id
  without `verify_until`, or a file that group or others can write. The
  errors never contain a key.
