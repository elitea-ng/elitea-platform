# GitHub App credentials: cloud workspace copy and calls that name another repository (#3886)

**What changed.** The last two paths that refused a GitHub App credential
(`app_id` + `app_private_key`, no token) now use installation access tokens:

- **Cloud workspace copy.** Starting a cloud workspace from a GitHub toolkit
  (elitea-main's repository read for the workspace) used to fail with "the
  saved toolkit has no supported repository read capability" for an App-only
  credential. It now looks up the App's installation for the toolkit's
  repository and mints a token limited to that one repository
  (`GET /repos/{owner}/{repo}/installation`, then
  `POST /app/installations/{id}/access_tokens`), once per copy, through the
  same egress-guarded client and host allowlist as the copy itself. The token
  is held for that copy only and is never logged, stored or put in an error.
  The App's own JWT signing moved from the credential check into a shared
  package (`internal/infra/githubapp`), so the credential check and the copy
  sign the same way. elitea-main cannot link the Rust minter that the toolkit,
  indexing, cloud push and Inventory use (#3855, #3892); asking a Rust service
  for the token would move it across a process boundary, so elitea-main
  mints with the same two requests and the same rules.
- **Tool calls that name another repository.** A GitHub toolkit tool call with
  a `repo_name` other than the toolkit's repository used the toolkit
  repository's token, which GitHub answered as "not found". Each request now
  uses a token minted from the installation that covers the repository the
  request names, limited to that repository. A repository the App is not
  installed on is refused before any request for it, and the tool answers
  "The GitHub App is not installed on the repository this call names". This
  applies to every REST call whose path names a repository, to **Search
  issues** with `repo_name`, and to **List project issues** and **Search
  project issues** (the board's repository). **Create issue on project** and
  **Update issue on project** still use the toolkit repository's token.
- A read tool refused because the App is not installed or lacks a permission
  now gives the model that sentence instead of "the requested tool resource
  was not found".

Tokens, the private key and GitHub's response body never appear in an error
or a log; tests check this with a canary token.

**Operators.** No configuration, migration or API change. A GitHub App now
reaches exactly the repositories it is installed on: install it on the
repositories the toolkit's calls name, or those calls are refused. If a
network policy outside the platform limits elitea-main's egress, it now also
calls the GitHub API host for the token when a workspace copy uses an App
(the same host the copy already reads).
