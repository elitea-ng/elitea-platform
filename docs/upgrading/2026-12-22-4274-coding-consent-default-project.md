# Main: consent page for the project MCP server and the model endpoint, default project for the model endpoint (#4274, ADR-0064)

**What changed.** When an MCP client signs in for the project MCP server or the
model endpoint, the consent page now has a paragraph for that endpoint, one line
for each permission (`project.mcp.tools` and `llm.invoke` selected,
`project.mcp.agents` not), the lifetime of the session and an editable session
name. The administration endpoint keeps its own page and rules.

**Default project for the model endpoint.** The page asks the person to choose
the project the calls are billed to (their personal project is offered first).
The choice is stored on the session as its default project and is used when a
call sends neither `X-Project-Id` nor `OpenAI-Organization`; a header that names a
project the person belongs to still wins. The default project is checked again at
every call: the person must still belong to it and it must be active. If not, the
call is refused with `403 native_auth.default_project_unavailable` and is never
billed to the personal project instead. Personal access tokens and browser
sessions resolve their project exactly as before.

**Recent sign-in.** The administration endpoint keeps its 15 minutes. The two
other endpoints accept a browser sign-in up to 8 hours old. Set
`ELITEA_CODING_CLIENTS_CONSENT_MAX_AGE` in elitea-main to a duration such as `4h`
or `90m` to change it; it must be between 15 minutes and 24 hours, and a value
outside that range, or one that is not a duration, stops elitea-main at start with
a message that names the variable. The answer to the consent page of these two
endpoints must now carry the page's own token and be sent from this server's own
address; an answer that does not is refused and nothing is issued.

**Needs your attention.**

- **A migration** adds a nullable `default_project_id` column to
  `elitea_auth.native_authorizations` and `elitea_auth.native_sessions`
  (`shared/0405_native_default_project.sql`). Nothing is rewritten.
- The wording of the error `native_auth.recent_sign_in_required` no longer says
  "15 minutes", because the window now depends on the endpoint. The code is the
  same. A new error code, `native_auth.default_project_unavailable`, is in the error guide.
- Nothing changes while `ELITEA_CODING_CLIENTS_ENABLED` is off (the default): no
  sign-in is issued for either endpoint.
- The device lists do not show the endpoint and the project of a session yet.

Project requests follow the name rule that creating and renaming a project follow: a name that starts with `project_user_` is refused with 400. A pending request with such a name cannot be approved (409); reject it and ask for another name.
