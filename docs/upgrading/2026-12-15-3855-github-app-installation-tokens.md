# GitHub App credentials now work for tools, indexing and cloud push (#3855)

**What changed.** A `github` credential with an App id and private key
(`app_id` + `app_private_key`) used to pass Test connection and then fail every
real request ("authentication mode is not supported for this operation"), refuse
indexing, and refuse the cloud workspace `git_push`. It now works everywhere a
token does.

- The worker signs a JWT with the private key, looks up the App's installation
  for the toolkit's repository (`GET /repos/{owner}/{repo}/installation`) and
  mints an installation access token narrowed to that one repository
  (`POST /app/installations/{id}/access_tokens`). GitHub Enterprise Server uses
  the same endpoints under the credential's `base_url`.
- The token is cached in worker memory per credential, host and repository until
  five minutes before it expires, zeroized when dropped, replaced after a 401,
  and never logged, returned to a tool or audited. It is the `Bearer` token for
  all GitHub requests (toolkit tools, indexing) and the git credential
  (`x-access-token`) for the cloud workspace push.
- Test connection on a credential still reads only `/app` (a credential names no
  repository). The toolkit-level check (the worker probe) reads `/app`, then checks that the App is
  installed on the toolkit's repository. Errors: "not installed on the
  configured repository" (404 on the lookup) and "lacks permission" (403 on the
  mint). GitHub's response body is not echoed.

The get-authenticated-user tool answers "not supported" for an App (an
installation has no user).

**Operators.** No configuration, migration or API change. The worker's egress
allowlist must already admit the GitHub host (the lookup and mint go to the same
host). An App needs Metadata read, Contents, Pull requests and Issues, and
Actions read (no Workflows, no Administration), installed on selected
repositories only; see the GitHub toolkit page.

**Not covered.** The Go-side code-workspace upload from a GitHub toolkit and the
inventory engine's repository clone still refuse an App-only credential; use a
token for those until they are moved onto the same minting.
