# Main: the project MCP server and the model endpoint read MCP client tokens (#4272, ADR-0064)

**What changed.** A sign-in of an MCP client (the `mcp` client kind) can now be
used at two more endpoints: the project MCP server of one project
(`/app/<project id>/mcp`) and the model endpoint (`/llm`). Each token is read at
the endpoint it was issued for and refused everywhere else, with `403
auth.mcp_token_not_accepted` before any handler runs. The scopes are
`project.mcp.tools` and `project.mcp.agents` for the project MCP server, and
`llm.invoke` for the model endpoint. A scope only cuts what the person may already
do; a token without the scope a request needs is answered `403
native_auth.insufficient_scope` with the scope in `WWW-Authenticate`.

**Off by default.** Nothing changes for you unless you set
`ELITEA_CODING_CLIENTS_ENABLED=true` in elitea-main. It is one start-up setting
for both endpoints; empty or `false` keeps both closed (no sign-in is issued for
them, they refuse every MCP client token as before, and their discovery documents
answer `404`). A value that is not a boolean stops elitea-main at start with a
message that names the variable. The project MCP server also needs
`ELITEA_CODING_CLIENTS_PROJECT_MCP_ISSUER` to be `native`; a deployment that uses
governed inbound MCP keeps that route for its own issuer. The Configuration
section for coding clients, with a switch for each endpoint, comes in a later
release; this variable then stays as the setting that can only keep both closed.

**Unchanged.** Personal access tokens, `X-API-Key` and run tokens work on both
endpoints exactly as before, and the administration endpoint still accepts no
personal access token. The model endpoint serves an MCP client token on chat,
completions, responses, messages, token counting, embeddings and the model list
only; provider checks, images, audio, realtime and metered routes refuse it.

**What to know.**

- **No migration**, no contract change, no new setting in the console.
- A new error code, `native_auth.insufficient_scope`, appears in the error guide.
- The sign-in of a client for these endpoints needs a registered `mcp` client
  (the clients file) and the consent page, which offers the three scopes with
  `project.mcp.agents` not preselected.
- With the setting on, a session ends at the next call when it is revoked, its
  client is disabled, the person is suspended or leaves the project, or the project
  is suspended.
