---
date: 2026-12-18
---
## Imported agents save again, and a refused save says why

An agent imported from a file or a blueprint with a drawn default avatar (`avatar: default:owl`) could not be saved: every **Save** failed with "Failed to save your changes.", whatever you changed. It now saves and keeps its avatar. A hired sub-agent with a default avatar had the same problem and is fixed too.

When the server refuses what a save sent, the agent editor now shows the server's reason instead of "Failed to save your changes.", with the error code and the support reference under **Details for support**. A run cap above the agent's tier cap (`RUN_CAP_ABOVE_TIER`) also shows its reason under the **Run caps** field it names.

The [factory team setup](/how-tos/agents-pipelines/factory-agents#set-up-the-factory-team) now says to connect each imported GitHub toolkit to a credential, to approve the lead's three delegations (each is refused with `DELEGATION_GRANT_MISSING` until it is approved), and to raise the `high` tier cap and set the tier before you give the lead 400 tool calls.

The factory team's **Factory Reviewer** no longer has the planner. With it, **Factory Lead** did not start (`native_agent.unsupported_capability`). Import the team again, or remove the planner from an imported Factory Reviewer's internal tools.
