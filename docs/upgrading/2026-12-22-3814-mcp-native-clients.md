# Main: MCP clients in the native client registry (#3814, ADR-0064)

**What changed.** The console registers, enables and changes native clients of the
kind `mcp` (coding agents). Before, only the clients file could. The kind is chosen
when the client is registered and cannot change.

`PUT /api/v2/admin/native_clients/administration/{client_id}` takes `kind` and
`metadata_document_url`, and the list answers both. An absent field keeps the value
of a registered client; an absent `kind` is `app` for a new one, so a script that
manages app clients needs no change.

**A new dangerous action.** A save that registers, enables or changes an `mcp` client
needs a reason, and `admin.auth.users.super_admin` by a standing role besides
`configuration.native_clients`. A personal access token and a break-glass elevation
cannot do it. It raises the `platform.control_disabled` signal, marked
`agentic_admin_widened`. A save that only switches the client off, and a deletion,
need `configuration.native_clients` only.

**Device lists.** Each row has `kind` (`app` or `mcp`) and `scopes`, what the person
granted an MCP client. The client contract is 1.150 (additive).

**Needs your attention.**

- **No migration.** No MCP client is registered by the upgrade.
- **Before a downgrade**, delete the `mcp` clients. An older release does not know the
  rules of the kind.
- The error code `native_auth.client_kind_not_editable` is gone. A refused save
  answers `403 native_auth.agent_client_permission`.
