# Administration: the permissions `runtime.plugins` and `configuration.governance` are removed (#2553, ADR-0059 R4.7)

**BREAKING CHANGE, major release.** The two overloaded permission names end on the sunset date, brought forward to **2026-12-20** by ADR-0059 amendment 2026-12-20. The 90-day notice is waived. Part of the one removal pull request with #2548 and #2554.

**What changed.** A shared migration (0397) replaces every grant of `runtime.plugins` and `configuration.governance`, in the seeded roles and in custom roles, with the full narrow set that each name stood for:

- `configuration.governance`: `agents.governance.manage`, `agents.governance.view`, `llm.alerts.manage`, `llm.catalogue.manage`, `llm.catalogue.view`, `llm.guardrails.manage`, `llm.policy.manage`, `llm.policy.view`, `llm.usage.view`.
- `runtime.plugins`: `agents.governance.manage`, `agents.governance.view`, `entitlements.export.manage`, `identity.sso.settings.manage`, `identity.sso.view`, `llm.guardrails.manage`, `llm.policy.manage`, `llm.policy.view`, `mcp.catalogue.manage`, `platform.config.manage`, `platform.config.view`, `platform.email.manage`, `platform.maintenance.manage`, `platform.operations.manage`, `platform.operations.view`.

A holder of both names gets the union. The two names leave every route gate, every Configuration section and the permission registry, so the roles matrix no longer lists them, and a write that names either answers 400 `permission_deprecated`. The maintenance bypass and the native-session check now name `platform.maintenance.manage`. A role that held only one of the two names now holds the whole narrow set of that name, which is wider than what it reached before. For example, a role that held only `runtime.plugins` could not reach the gateway policy or agent governance routes and now holds `llm.policy.manage`, `llm.guardrails.manage` and `agents.governance.manage`; a role that held only `configuration.governance` now holds `agents.governance.manage` and can save every agent governance Configuration section, which needed `runtime.plugins` as well. The legacy `system` role of a migrated database is widened the same way. Review custom roles on the **Roles** tab of Access. The governance kinds that had no narrow name (the egress and MCP allowlists, the credential policy) now take `agents.governance.manage` beside the route gate.

**Who is affected.** Every deployment with a role that holds either name, and every API client or script that names them. Nothing is lost: every route a holder could reach before answers the same after.

**What to do BEFORE upgrading.** Replace the names in custom roles yourself (**Replace now** on the **Roles** tab of Access) if you want a narrower set than the full one; otherwise the migration does it. Check your own automation for the names, and the configuration of your identity provider group bindings.

**Rollback.** The previous release gates on the names, which the migration deleted. Restore the grants from a backup taken before the upgrade.
