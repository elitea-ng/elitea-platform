# MCP: project secret values are entered in Settings, not passed to tools (#3798)

**What changed.** The project MCP secret tools no longer accept a secret's
plaintext value. A value passed as a tool argument has already gone through
the model provider and is kept in the conversation's history and traces.

- `post_secrets_secrets` (create) and `put_secrets_secret` (replace) have no
  `value` property in their input schemas. They store nothing. They answer with
  `status: "needs_user_input"`, `stored: false`, the secret's `name`, its
  `secret_name` reference (`{{secret.NAME}}`), a `link` to the project's
  Settings › Secrets page
  (`/app/settings/secrets?createSecret=1&name=NAME&project_id=ID` to create,
  `/app/settings/secrets?name=NAME&project_id=ID` to replace) and a `tell_user` line
  for the model to relay. The person types the value on that page.
- A call that still sends `value` (any type, including `null`) is refused with
  the tool error code `CREDENTIALS_VIA_FORM`, the code the agent builder uses
  for raw credentials. Nothing is stored, and the refusal carries the link but
  never the value.
- Create for a name the project already has answers 409 `status: "exists"`
  with the replace link; replace for a name it does not have answers 404
  `status: "not_found"` with the create link.
- Agent runs with an internal run token that holds the `credentials` scope can
  now call create and replace (they get the link to relay). Before, these tools
  were refused to run tokens as secret material. Any other secrets mutator is
  still refused with `CREDENTIALS_VIA_FORM`.
- `get_secrets_secrets` (list) is unchanged: names and references only.
- The Secrets settings page reads `?name=NAME`: it starts filtered to that
  name, and with `?createSecret=1` the new row is named NAME. It also reads
  `?project_id=ID`: while another project is selected, it names both projects,
  offers to switch, and opens no pre-filled row until the person switches or
  dismisses the link.

**Who is affected.** MCP clients and agents that created or rotated project
secrets by passing the value to these tools. Change them to relay the link to
the person and to use the returned `{{secret.NAME}}` reference. Treat a value
that was sent through these tools before the upgrade as exposed and rotate it.
No REST API, client contract, database or configuration change. The server's
MCP protocol versions are unchanged (up to `2025-06-18`), so the link is
returned in the tool result rather than through URL-mode elicitation.
