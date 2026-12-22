# Main: an MCP client signs in through the native consent page (#3811, #3812, ADR-0064)

**What changed.** A registered client of the kind `mcp` can sign in. The person
approves it on the native consent page, chooses its permissions and gives the
session a name. The client then gets a token for the administration MCP endpoint
(`/mcp/admin`) only.

Nothing changes until you do two things: turn on **Configuration > Agentic
Administration > Enable agentic administration**, which is off by default, and
register a client of the kind `mcp` in the clients file. The endpoint still has
no tools.

**Do not register an `mcp` client too early.** No client of the kind `mcp` may
be in the clients file until every Main replica runs the release that added the
kind (#3810, #3811). An older replica does not start with a `kind` key in that
file, and it treats an `mcp` client as an app, which gets a token for the
application API. This also applies to a rollback: turn the setting off and
remove these clients before you start an older release.

**What to know.**

- **No migration**, and no new setting.
- **Client contract 1.145.** All changes are additions, and they are for `mcp`
  clients. The authorization request takes `resource` and `scope`. The token
  request takes `resource`, and its answer can have `scope`. The errors
  `invalid_target` and `access_denied` are new.
- **App clients.** The desktop, mobile and Pi clients sign in as before. An app
  that sends `resource`, or that asks for an administration permission in
  `scope`, is now refused at the authorization endpoint. The clients of this
  repository send neither.
- **Cross-origin requests.** The native authorization, token and revocation
  endpoints no longer answer with `Access-Control-Allow-Origin: *`. A web page of
  another site can no longer read their answers. A client that runs in a browser
  and calls the token endpoint directly stops working. The clients of this
  repository call it from native code.
- **Outgoing requests.** If a registered client has a `metadata_document_url` and
  uses it as its client id, Main reads that document during the sign-in. It uses
  https and public addresses only, follows no redirect, and no setting can open
  a private address. If your network blocks outgoing traffic, permit that host or
  let the client use its registered id.
