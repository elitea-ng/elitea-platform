# The `mcp` credential kind, area scopes and `console_only` actions (#3808, ADR-0064 F.2)

**What changed.** The server knows a new credential kind, `mcp`, for the admin MCP endpoint of ADR-0064. Nothing issues one yet, so no deployment holds such a session after this upgrade.

- **Administration set.** An `mcp` session holds the owner's standing set cut to the area scopes granted to the client (`admin:<area>:read`, `admin:<area>:write` for the six console areas, and `admin:personal_data`). A scope admits only a permission a personal access token may hold: never `admin.auth.users.super_admin`, `identity.sso.trust.manage`, an `access.breakglass.*` permission or a legacy name, and never an elevation.
- **Critical actions.** An `mcp` session is refused on every critical action, whatever the entry's `token` value, including the identity trust repair actions that still accept an `inherit` token of a standing global administrator. The way in is applying a plan with a confirmed approval, which a later release adds.
- **`X-API-Key`.** A request that sends an `mcp` token in the `X-API-Key` header gets `403` with the code `auth.mcp_token_not_accepted`. A personal access token on that header is unchanged.
- **Action table.** Each entry has a `console_only` mark. It is set on the actions that assign or remove an administrator role, edit a role or the role matrix, bind a SCIM group to an administration role, or change identity trust. It changes nothing for the console or the API.
- **Audit.** The admin audit row's `credential_kind` can now be `mcp`.

**Who is affected.** Nobody on upgrade: no route, setting, permission or migration changed, and the REST answers are the same. An integration that reads `credential_kind` as a closed list should accept `mcp`.

**Rollback.** Nothing to undo; there is no schema change.
