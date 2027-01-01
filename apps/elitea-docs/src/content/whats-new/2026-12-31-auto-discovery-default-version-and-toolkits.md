---
date: 2026-12-31
---

## Auto-discovery uses the default version of an agent, and an MCP toolkit starts with it off

The Auto-discovery switch of an MCP toolkit is now off until somebody who can edit the toolkit switches it on, and an imported or copied MCP toolkit starts with it off again. Every other toolkit, agent and pipeline keeps its value, and a toolkit that is off still works when you attach it by hand.

Two rules apply only after an administrator moves the release guard in Console › Agents › Agent rules › Approvals › Auto-discovery. With **Governed**, a chat finds and starts the default version of an agent or a pipeline of its own project, never a draft, a retired item or an item of another project. With **Governed, with toolkits** it also finds the toolkits that the person may see, and reads their names, types, descriptions and tool names, never their settings or credentials. The guard starts at **Legacy**, which keeps today's behavior.
