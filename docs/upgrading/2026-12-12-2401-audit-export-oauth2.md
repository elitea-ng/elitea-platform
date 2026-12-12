# Audit export: OAuth2 client credentials for webhook sinks (#2401)

**What changes.**

- A webhook export sink takes the new `authMode`
  `oauth2_client_credentials` (ADR-0058 E4.14): a bearer token from the
  token endpoint `options.tokenUrl` for `options.clientId` (and
  `options.scope`), with `options.clientAuth` one of `client_secret`,
  `client_assertion_certificate` (an RS256 or ES256 JWT assertion, RFC
  7523) or `client_assertion_file` (a workload identity token file on the
  pod, operator sinks only, an absolute path).
- New secrets: the sealed `oauth_client_secret` and `oauth_client_key` of
  an administrator sink, or the files of `main.auditExport.secretName`
  named by the new entry keys `clientSecretFile` and `clientKeyFile`. They
  are never logged, audited or returned.
- The token request dials through the audit export egress guard and
  follows no redirect. For an administrator sink the token host must pass
  `main.auditExport.allowedTargets[]`, at save and before every request.
- A 401 from the intake refreshes the token and retries once; a second
  401, or a token request the identity provider refuses (400, 401, 403), is
  a refused credential: not retried within the pass, the refused token
  request not repeated for 30 seconds. An unreachable or overloaded token
  endpoint is an ordinary transient failure. Either way the events stay
  pending and nothing is dead-lettered.
- The client contract is 1.112 (shared with the syslog change):
  `auth_mode` takes `oauth2_client_credentials` and the write-only
  `secrets` object takes `oauth_client_secret` and `oauth_client_key`. No
  `client` operation changes.
- No migration.

**Who is affected.** Deployments whose intake takes OAuth2 tokens. Existing
sinks do not change.

**What to do.** Nothing for existing sinks. To use it, see "OAuth2 client
credentials" on the Audit trail page of the admin docs. For an
administrator sink, add the token endpoint's host to
`main.auditExport.allowedTargets[]`.

**Rollback.** An older release refuses an operator entry with
`authMode: oauth2_client_credentials`, `clientSecretFile` or
`clientKeyFile` at start: remove it before rolling back. An administrator
record with the mode is not built by an older release; its events wait.
