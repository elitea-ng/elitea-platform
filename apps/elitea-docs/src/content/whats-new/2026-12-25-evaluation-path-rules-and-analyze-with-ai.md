---
date: 2026-12-25
---
## Path rules in three scores, Analyze with AI on real traffic, and pickers by name

The expected tool path of a test case is now scored by three dimensions of its own: Required tool calls, Forbidden tools and Tool call budget. A case that breaks one rule fails only the dimension that owns the rule, and the run page shows each rule next to what the agent did (Expected vs actual). A rule that cannot be judged says why. A group that a case has no rule for reads **Not applicable**: it is not a gap in the run or the release gate, and the three together weigh as much as the one Expected path dimension did. A run may not select Expected path together with one of the three groups.

In Settings > Monitoring, a project admin can open a run that was scored from chat history and select **Analyze with AI**. The project's own model reads the judge's notes on the lowest-scoring turns, ranks what goes wrong, cites the turns, and may propose a new text for the instructions. It reads only what the run stored, under the project's agreement, with personal data masked. It saves nothing: **Save as a new draft version** is a separate click and publishes nothing. See [Monitoring](/menus/settings/monitoring) and [Agents](/menus/agents).

After you save the proposed instructions, **Evaluate the new version now** opens the agent's evaluation on that version, and you start the run yourself. **Update in place** is offered only for a draft version that is not released. Analyze is offered on the newest run on chat history only, and only while the instructions are still the ones that run judged. A proposed text that adds a web address, e-mail address or domain that the instructions do not have is not shown. A save that would overwrite a newer edit is refused, and the page shows the new text.

In the admin console, the dialogs for agent identities, credential grants and mandates now choose the project, agent, version and toolkit by name, with a search, instead of asking you to type ids. See [Governed agents](/console/enterprise-controls/governed-agents).
