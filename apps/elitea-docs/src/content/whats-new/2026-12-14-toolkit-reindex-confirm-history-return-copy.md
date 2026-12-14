---
date: 2026-12-14
---
## Toolkits: Save & Reindex asks first, run history tells the truth, and Create new returns to the agent

**Save & Reindex asks for confirmation.** After you change an index's configuration, **Save & Reindex** opens the same "Reindex confirmation" as **Reindex** before anything is saved or run. **Cancel** changes nothing. See [Use the Indexes tab](/how-tos/indexing/using-indexes-tab-interface).

**Index history shows the run's real counts.** A finished run in an index's History no longer says "by schedule" for a run you started, and no longer shows `undefined`. The first run reads "Successfully indexed", later ones "Successfully reindexed", each with that run's `indexed` and `total`.

**Create new from an agent comes back to the agent.** **Create new** in an agent's or pipeline's **+Toolkit** or **+MCP** picker now returns you to the agent after Save, with the new toolkit attached. See [Agents](/menus/agents).

**Copy a tool test result.** The result in a toolkit's Test tools pane has a copy button and confirms "Text copied to clipboard." See [Test toolkit tools](/how-tos/credentials-toolkits/test-toolkit-tools).

**Create in chat says why nothing happened.** In a chat's toolkit editor, a **Create** refused by the form's validation now says the toolkit was not saved, as **Save** does.
