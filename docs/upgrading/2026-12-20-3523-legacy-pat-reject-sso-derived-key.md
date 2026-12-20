# Legacy-format tokens are refused by default; sso_session signs with its derived key (#3523, #2961, #2972)

**What changes.**

- `ELITEA_PAT_LEGACY_FORMAT` now defaults to `reject`. Unset or empty, elitea-main
  refuses a personal access token in the legacy signed format with `401` and the
  reason `legacy_pat_format`. `accept` and `warn` still work as explicit values
  (the chart's `main.env.ELITEA_PAT_LEGACY_FORMAT`; Compose
  `ELITEA_PAT_LEGACY_FORMAT`). The Compose file's default is now `reject`.
  Tokens in the `elitea_pat_` format are not affected.
- New `sso_session` cookies (the browser session cookie, the sign-in state cookies
  and a password-protected shared chat's unlock grant) are signed with the key
  derived from `APPLICATION_SECRET_KEY` for that purpose. `APPLICATION_SECRET_KEY`
  itself keeps verifying older cookies until **2027-03-01**; after that date only
  the derived key verifies. An `sso_session` entry in the keys file separates the
  two keys at once, as before.
- The standalone stack, the kind smoke stack and the governed conformance run seed
  their personal access tokens in the `elitea_pat_` format. Their secret is
  derived from the PAT signing key and the row's uuid, so a throwaway stack holds
  no legacy row.

**Who is affected.** Every deployment that still has a caller using a legacy-format
token (an API client or a CI job that uses a token created before the
`elitea_pat_` format). Those calls fail with `401` after the
upgrade. A replica that is still on the release before this one signs `sso_session`
cookies with the raw secret and verifies only that; a new replica verifies both, so
nobody is signed out by a rolling update.

**Check first.** The Access posture item `legacy_format_tokens` and the metric
`elitea_auth_pat_authentications_total{format="legacy"}`: both should be zero. Each
caller you find needs a new token (Settings, Personal tokens); delete the old one.

**Rollback.** Set `ELITEA_PAT_LEGACY_FORMAT=accept` (or `warn` to also record the use
in the audit log and the metric) and restart elitea-main. That setting is an opt-out
for one more release. There is no rollback setting for the `sso_session` key: it
verifies both keys until 2027-03-01, so a rollback to the previous release keeps
working only for cookies signed before the upgrade.

No migration.
