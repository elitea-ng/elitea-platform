# Toolkits: an MCP toolkit's client secret moves into the project vault (#4043)

**What changed.** The `client_secret` setting of a Remote MCP toolkit (type
`mcp`) is now a secret field. A create or update of the toolkit moves the value
into the project vault in the same transaction and stores a
`{{secret.NAME}}` reference in the settings, as for every other secret toolkit
field. A pre-built MCP toolkit (`mcp_<server>`) saved with a `client_secret`
is sealed the same way; before, its catalogue schema did not declare the field
and the value was stored as typed. A read of the toolkit serves the reference, never the value, so the edit
form sends it back and the next settings save keeps it. Before, the served
schema did not mark the field secret: the value was stored with the ordinary
settings, reads hid it, and the next settings save dropped it.

The run-time settings reader now also treats `client_secret` of every MCP
toolkit type (`mcp`, pre-built `mcp_<server>` and the legacy `mcp_config`) as
a secret. A run freezes the reference and the worker receives the value from
the vault at claim time; Main's OAuth token exchange (the authorization-code
and refresh grants of a pre-registered client) reads the value from the vault.
A run of an MCP toolkit whose `client_secret` is still in plain text is
refused with `secret_not_sealed` rather than copying the plain text into the
run's frozen input.

**The move.** Each start, elitea-main moves the plain-text `client_secret` of
every MCP toolkit row in every project into that project's vault and clears
the plain copy, with the step that already seals AI provider credentials
(`elitea-main plaintext-credentials seal --apply`): one row per transaction,
the row locked while it changes, a field that already holds a reference
skipped. Running it twice, or after an interruption, changes nothing it did
before. One replica runs it (its own session advisory lock), in the
background (before the AI provider seal, in the same goroutine), and it logs
counts only (`sealed_fields`, `left_fields`, for client secrets alone), never
a project field or a value. A row whose `client_secret` is empty, null or
absent is left alone. When the move cannot run (the switch is `false`, or
there is no vault key), elitea-main logs a warning at start with the number of
client secrets still in plain text (`unmoved_fields`) and the command to run. It honours
`main.env.ELITEA_SEAL_PLAINTEXT_CREDENTIALS_ON_START` (default `true`) and needs
the vault key the service already uses.

**Who is affected.** Projects with MCP toolkits that hold a pre-registered
OAuth client secret. API clients that create or update a Remote MCP toolkit
read back a `{{secret.NAME}}` reference under `settings.client_secret` instead
of nothing. No contract change.

**What to do.**
- Deploy elitea-main as usual; the worker needs no change. Leave
  `ELITEA_SEAL_PLAINTEXT_CREDENTIALS_ON_START` at its default. If you set it to
  `false`, run `elitea-main plaintext-credentials seal --apply` once after the
  upgrade (it now covers the MCP toolkit rows too), or runs of the affected
  toolkits are refused until you do.
- Between the start of the new release and the move reaching a row (normally
  seconds), a run of that toolkit is refused; retry it.
- `elitea-main plaintext-credentials report` lists any MCP `client_secret`
  still in plain text as `secret_field_not_sealed`.
- A client secret that was lost to an earlier settings save is not
  recoverable: enter it again on the toolkit.
- Rolling back after the move: a run still works (the earlier worker path
  redeems the reference at claim time), but the earlier release's OAuth token
  exchange passes the reference on instead of the value, so a pre-registered
  client's authorization fails until you upgrade again. Re-entering the client
  secret on the earlier release stores it in plain text again.
