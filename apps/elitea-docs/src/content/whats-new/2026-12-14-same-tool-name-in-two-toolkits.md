---
date: 2026-12-14
---
## Agents: two toolkits with the same tool name

**An agent with two toolkits that share a tool name answers.** For example, a GitHub toolkit and an Artifact toolkit both have `read_file`. The model sees each tool under a name with its toolkit name, and each call runs the tool of its own toolkit. Such a name now has at most 64 characters, the limit of the model services, so a long toolkit name no longer makes every chat of the agent fail with "Request refused by policy". See [Attach toolkits, agents, MCPs, and pipelines](/menus/agents#attach-toolkits-agents-mcps-and-pipelines).
