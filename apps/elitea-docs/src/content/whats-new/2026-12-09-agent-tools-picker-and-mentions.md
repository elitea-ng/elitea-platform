---
date: 2026-12-09
---
## Agent editor: mentions in Instructions, Swarm Mode agents in the picker

Three fixes in the agent editor:

- Typing `/` in **Instructions** on a saved agent lists the toolkits, MCPs, agents and pipelines attached to it, and `~` lists its skills. Neither list opened before.
- In **Tools** › **+Agent**, an agent with Swarm Mode on shows disabled, and pointing at it says why: swarm agents run only in direct chat. It used to look selectable and was refused only after the click. The **Swarm Mode** switch stays disabled until the page knows the deployment can run it.
- The **+Pipeline** and **+Agent** lists close once the pipeline or agent is attached. The **+Pipeline** list used to stay open over the form.

See [Agents](/menus/agents#attach-toolkits-agents-mcps-and-pipelines).
