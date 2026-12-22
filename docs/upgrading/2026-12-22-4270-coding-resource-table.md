# Main: the resource table of an MCP sign-in (#4270, ADR-0064)

**What changed.** The sign-in of a client of the kind `mcp` now knows three
protected resources: the administration MCP endpoint (`/mcp/admin`), the project
MCP server of one project (`/app/{project}/mcp`) and the model endpoint (`/llm`).
Each has its own session lifetimes, and a token is accepted only at the resource
it names. The comparison of the `resource` address is stricter and more tolerant
in the same way for everyone: scheme and host in any case, a default port and a
trailing slash name the same resource; dot segments, escaped separators, a
query, a fragment and user information name nothing.

**Nothing opens by itself.** Only the administration endpoint can be signed in
to. A sign-in for the project MCP server or the model endpoint is refused with
`native_auth.resource_disabled`, those routes still refuse every token of the
`mcp` kind, and personal access tokens, the `X-API-Key` header and run tokens
work on them as before. The sign-in for them comes in later releases.

**What to know.**

- **No migration**, no new setting and no new environment variable.
- **Client contract 1.146.** Descriptions only: no field, operation or error is
  added. Clients and servers of 1.145 work together.
- **Administration sessions are unchanged**: an access token of 10 minutes and a
  session of 8 hours. Sessions of the apps (desktop, mobile, Pi) are not part of
  the table and are unchanged.
- **A trailing slash is now accepted.** A client that sent
  `https://<host>/mcp/admin/` was refused with `invalid_target`; it now signs in
  for `/mcp/admin`, and the session stores the form without the slash.
- **A project sign-in needs membership.** Once the project server is opened, the
  person must be a member of the project when they consent, and the role is read
  at every call.
