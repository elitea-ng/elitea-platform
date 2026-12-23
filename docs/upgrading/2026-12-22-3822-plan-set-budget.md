# Agentic administration: the plan_set_budget tool

What changed: the administration MCP endpoint gains `plan_set_budget`, the first tool that makes a plan. It prepares a change of a project's or a member's monthly limit, enforcement and alert threshold, or of the platform alert default, and is listed only while *Allow plans* is on. Applying the plan sets the budget through the same code as the Budgets page, so validation, permission and audit are the same, and the audit event of each step names the client, the plan and the tool. A plan expires, and `apply_plan` answers `admin_mcp.plan_stale`, when the budget changed after the plan was made. `apply_plan` also answers `admin_mcp.plan_stale`, not `admin_mcp.plan_terminal`, for a plan that expired because the state it rested on changed. The Budgets routes' request validation moved into a function both paths call; their answers are unchanged.

Who is affected: deployments with *Allow plans* on. With it off nothing changes. No migration, no change to the REST contract, no change for the desktop or mobile apps.

What to do: nothing. A client that only has the read scope of the area can plan, and its apply is refused with 403 `insufficient_scope`; give it the write scope, or apply the plan in the console, to set the budget.
