# GitHub toolkit: milestone tools, and issue tools for the factory agents (issue 4193)

**What changed.**

- Three new GitHub tools of the toolkit's own (not SDK tools): `list_milestones` (category `read`), and `create_milestone` and `update_milestone` (category `write`, like `create_issue`). A milestone description gets the AI disclosure marker, as an issue body does.
- `create_issue` and `update_issue` take an optional `milestone`, a milestone number. On `update_issue`, `0` removes the issue from its milestone, and leaving the argument out keeps it. (The platform drops an explicit `null` of an optional argument before a tool runs, so `null` cannot be the signal.) A request without it is the same request as before.
- The Factory Lead blueprint now selects `create_issue`, `update_issue`, `list_milestones`, `create_milestone` and `update_milestone`, with per-turn caps in its tool envelope. The Factory Triage blueprint selects `create_issue`.
- The toolkit editor lists the new tools and the `milestone` argument in the tool picker and the test pane.

**Who is affected.** Operators who run the GitHub toolkit, and operators who imported the factory agents. Saved toolkits and agents keep working, and no tool changed its name or required arguments. A GitHub toolkit saved with no tools selected means every tool the Worker serves, so after the upgrade its agents are offered the three new tools too. The milestone tools need the **Issues** permission: read for `list_milestones`, read and write for the other two. A GitHub App set up as in the toolkit page already has it.

**What to do.** Factory agents that you imported before this release keep the tool list they were imported with. Re-importing is not required. To give an imported agent the new tools, open its GitHub toolkit and switch the tools on by hand: Factory Lead gets **Create issue**, **Update issue**, **List milestones**, **Create milestone** and **Update milestone**, and Factory Triage gets **Create issue**. Then set the matching per-turn limits in each agent's tool envelope (for example `github/create_issue: 3`). If you named the GitHub write tools as sensitive action tools, add the three new ones to that list. Roll the Worker together with Main as usual.
