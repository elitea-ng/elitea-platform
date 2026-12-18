# Toolkits: MCP header values move into the project vault (#4088)

**What changed.** The `headers` of every MCP toolkit (the Remote MCP `mcp`,
a pre-built `mcp_<server>` and the legacy `mcp_config`) are now sealed on
save. A create or update moves each typed header value into the project vault
in the same transaction and stores a `{{secret.NAME}}` reference in its place,
as for the toolkit's `client_secret` (#4043). A value that already names a
reference (`{{secret.my_token}}`, `Bearer {{secret.my_token}}`) is kept as
typed, and an empty, blank or null value is left alone. A read of the toolkit
serves the references, so the edit form sends them back and the next settings
save keeps them. Before, a typed header was stored with the ordinary settings,
a read hid any header with a credential name (`Authorization`, `X-API-Key`,
`X-My-Token`), and the next settings save dropped it with no message (#2131).
A pre-built server's typed credential header, which its catalogue schema does
not declare, was refused as an undeclared credential; it is sealed now.

**Load Tools** (`POST /api/v2/elitea_core/mcp_sync_tools/prompt_lib/{project}`)
now replaces each `{{secret.NAME}}` reference in the request's headers with
the secret from that project's vault (its regular secrets, then the hidden
ones a save sealed; never the admin vault) before it dials the server. Before,
the placeholder was sent as typed and the server answered 401. A sealed
secret (the 32-hex name a save mints) resolves only for the server URL an MCP
toolkit of the project already sends it to, so a saved value is never sent to
another URL the caller types; such a request answers `success: false` asking
for the value again. A reference the project does not hold (or that holds a
non-text value) answers `success: false` with a sentence naming the header and
the secret; a resolved value with a line break is refused; a vault that cannot
be read answers 503. None of these sends anything to the server.

A header value that mixes a typed credential with a reference (for example
`Bearer <token>{{secret.suffix}}`) is refused on save as a plain-text
credential naming `headers.<name>`: it cannot be sealed whole without
breaking its reference. Put the token in a project secret instead. A template
of references and other text (`{{secret.user}}:{{secret.password}}`) is kept.

A toolkit update that replaces a sealed header value leaves the earlier
hidden secret in the vault, as for every other secret toolkit field; its
purge is tracked in #4102.

**Runs** resolve the references in an MCP toolkit's headers from the
project's own vault only, like Load Tools. Before, a run filled a header
reference the project did not hold from the admin (global) vault, so a global
secret could be sent to a server URL a project member chose; the other
settings fields keep the admin fallback. A header that names an admin-only
secret now reaches the worker as its placeholder, and the worker refuses the
toolkit's configuration.

**Import and fork** seal an MCP toolkit's typed header values into the
destination project's vault on the same insert (one transaction per toolkit,
or the team import's transaction), so neither stores a header value in plain
text. Credential-named headers are still dropped on import (#3137). Without a
vault key, such a toolkit is refused and named in the import's errors.

**The move.** Each start, elitea-main moves the typed header values of every
MCP toolkit row in every project into that project's vault, in the MCP step
#4043 added (`elitea-main plaintext-credentials seal --apply`, MCP rows only):
one row per transaction with the row locked while it changes, a reference
skipped, so running it twice, or after an interruption, changes nothing it did
before. One replica runs it (the same session advisory lock as the #4043
step, so replicas of the two releases never run it at once), in the
background, and it logs counts only (`sealed_fields`, `left_fields`), never a
project field, a header name or a value. When the move cannot run (the switch
is `false`, or there is no vault key), the warning's `unmoved_fields` count
includes the header values. It honours
`main.env.ELITEA_SEAL_PLAINTEXT_CREDENTIALS_ON_START` (default `true`) and
needs the vault key the service already uses.

**Who is affected.** Projects with MCP toolkits that carry static headers.
API clients that create or update an MCP toolkit read back
`{{secret.NAME}}` references under `settings.headers` instead of the typed
values. No contract change.

**What to do.**
- Deploy elitea-main as usual; the worker needs no change. Leave
  `ELITEA_SEAL_PLAINTEXT_CREDENTIALS_ON_START` at its default. If you set it
  to `false`, run `elitea-main plaintext-credentials seal --apply` once after
  the upgrade (it now covers MCP header values too).
- A run of a toolkit whose header is still in plain text is not refused; it
  keeps working until the move reaches it.
- **A header that references an admin-only (global) secret must move to the
  project's secrets.** Create a project secret with the same value and point
  the header at it (`{{secret.NAME}}`); until then, Load Tools names the
  missing secret and runs refuse the toolkit.
- `elitea-main plaintext-credentials report` lists a typed MCP header value as
  `secret_field_not_sealed` on `headers.<name>`; before, a credential header
  was listed as `undeclared_credential` and could not be moved.
- A header that was lost to an earlier settings save is not recoverable:
  enter it again on the toolkit.
- Rolling back after the move: runs still work (the earlier release resolves
  the references at claim time), but the earlier release's Load Tools sends
  the references as typed, so loading the tools of a moved toolkit fails until
  you upgrade again. Re-entering a header on the earlier release stores it in
  plain text again.
