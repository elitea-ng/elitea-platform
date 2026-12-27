# A client applies an approved critical plan (#3837, ADR-0064)

**What changed.** `apply_plan` from an administration MCP client now applies a critical plan that its person approved on the plan page, when *Apply critical plans from a client* is on (off by default). Without the setting, and for a plan with a step only the console may do, `apply_plan` still answers with the link of the page, as before. Each such apply raises the new security signal `access.agent_admin_critical_applied` (high), and the audit rows of its steps say that the client applied the plan, with the client, the plan and the approval.

**Migrations.** None beyond #3836 (shared 0446).

**What to do.** If you forward security signals to a SIEM, allow the new type `access.agent_admin_critical_applied`. New refusal codes: `admin_mcp.plan_approval_required`, `_expired`, `_used`, `_changed`, `_other_grant`, `_off`, `_sign_in_reused`, `_sign_in_refused`, `_other_person`, `_unavailable`, and `admin_mcp.plan_console_only`.
