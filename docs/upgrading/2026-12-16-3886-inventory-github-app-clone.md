# Inventory sources can use GitHub App credentials (#3886)

**What changed.** Before this change, the Inventory engine refused a GitHub
source whose `github` credential is a GitHub App (`app_id` +
`app_private_key`, no token), with "authenticates as a GitHub App, which this
engine cannot clone with yet". The engine now clones such a source with an
installation access token. It gets the token from the same connectors client
that PR #3856 (#3855) added for the GitHub toolkit, indexing and cloud push, so
there is still one implementation:

- The engine first checks the source's git host against
  `ELITEA_INVENTORY_GIT_ALLOWLIST`. The token request is checked against that
  same allowlist and needs no entry of its own: the git host is derived from
  the credential's `base_url` (`https://api.github.com` clones from
  `github.com`; an Enterprise `https://<host>/api/v3` clones from `<host>`),
  and the token is asked for only from the admitted host, or from
  `api.github.com` when `github.com` is admitted. With the usual
  `github.com` entry, a github.com App source works. Then it looks up the App's installation
  for the source repository (`GET /repos/{owner}/{repo}/installation`) and
  mints a token limited to that one repository
  (`POST /app/installations/{id}/access_tokens`). Both requests go only to the
  credential's `base_url`, which is `https://api.github.com` or a GitHub
  Enterprise Server `https://<host>/api/v3`.
- git receives the token as the `Authorization: Basic` header of the clone's
  HTTPS requests, user `x-access-token`. It is never put in the clone URL or
  `.git/config` and never written to disk. It is not logged or shown in errors.
  The engine keeps it in memory until five minutes before it expires, and
  wipes the clone's copy when the clone is done.
- Each failure has its own error: the App is not installed on the repository
  (lookup 404); the App lacks a permission (mint 403); GitHub refused the App's
  own credential (401). If git refuses the clone, the clone's own error is
  kept, and a reminder is added to check the installation and the Contents
  read and Metadata read permissions. The cached token is dropped, so the next
  run mints a new one. GitHub's response body is never echoed. A stop request
  also ends the wait for GitHub.
- If a credential has both a token (or a username and password) and an App,
  the token is used, as before.

**Operators.** You do not need to change configuration, run a migration or
update API clients. The engine container now also calls the GitHub API host
(`api.github.com`, or your Enterprise Server host), not only the git host.
`ELITEA_INVENTORY_GIT_ALLOWLIST` needs no new entry. If a network policy or
firewall outside the platform limits the engine's egress, allow
`api.github.com` there as well. The installation token carries every
permission the App has on the repository, so an App used only for Inventory
should have read permissions only. For a source used
only by Inventory, the App needs these repository permissions: **Contents:
read** and **Metadata: read**.

**Not covered yet (rest of #3886).** These still need a token: the Go-side
workspace upload from a GitHub toolkit, and a toolkit tool call that names a
repository other than the toolkit's own.
