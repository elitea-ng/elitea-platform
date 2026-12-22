# Main: the administration MCP endpoint and the `mcp` client kind (#3810, #3811, ADR-0064)

**What changed.** Main serves `POST /mcp/admin` and two discovery documents,
`/.well-known/oauth-protected-resource/mcp/admin` and
`/.well-known/oauth-authorization-server`. All three answer 404 until a global
administrator turns on **Configuration > Agentic Administration > Enable agentic
administration**. The endpoint has no tools, and no client can sign in to it yet,
so nothing is issued by this release.

A registered native client has a kind: `app` or `mcp`. Every client that exists
reads as `app`. The sign-in, the token lifetimes and the access of the desktop,
mobile and Pi clients do not change.

**The migration.** `shared/0403_native_client_kind.sql` adds columns to
`elitea_auth.native_clients`, `elitea_auth.native_authorizations` and
`elitea_auth.native_sessions`, and one revoke reason (`setting_off`).

- **Locks.** Each table is locked (`ACCESS EXCLUSIVE`) until the migration
  commits. Native sign-in, token refresh and requests with an app token wait for
  that time. The migration waits at most 10 seconds for a table. If it cannot get
  one, the new Main stops at the start and tries again when it is started again.
- **Back-fill.** None. The new columns have constant defaults, so no row is
  rewritten. The new checks read each table once, and two small indexes are
  built. The tables hold one row per client, sign-in and device, so this takes
  well under a second on a normal deployment.

**One difference for app developers.** The token endpoint now refuses the
`resource` parameter from an `app` client with `invalid_target`. It ignored the
parameter before. The clients of this repository do not send it.

**What to do.** Nothing, if you do not use agentic administration.

- If your edge forwards a fixed list of paths to Main, add the three paths above
  before you turn the setting on. The Helm chart needs no change.
- **Older Main replicas do not know the kind.** An older replica does not start
  with a `kind` key in the clients file, and it treats an `mcp` client as an app.
  Do not add such an entry to a clients file that older replicas also read, until
  every replica runs this release.
- **Before a downgrade**, turn the setting off, delete every client of the kind
  `mcp` in the console, and remove such entries from the clients file. An older
  release does not start with a `kind` key in that file, and it would treat an
  `mcp` client in the database as an app.
