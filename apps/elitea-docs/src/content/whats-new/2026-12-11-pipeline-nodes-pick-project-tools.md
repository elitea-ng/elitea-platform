---
date: 2026-12-11
---
## Pipeline nodes pick any tool of the project

**Nodes list the whole project.** In the pipeline editor, a Toolkit, MCP or LLM node lists every toolkit or MCP of the project, and an Agent node lists every agent and pipeline. Before, a node offered only tools already added to the pipeline, and **Tools** had no way to add one. A tool you pick is added to the pipeline, and **Tools** lists what the nodes use.

**Save keeps the tools in line with the nodes.** Save adds the tools the nodes picked and removes the ones no node uses any more, for example after you clear a node's toolkit. For a toolkit, it stores only the tools its nodes call. **Discard** puts back the tools the version had.

**Too-deep agents are disabled with the reason.** Agent nesting is limited to 6 tiers, and the pipeline counts as the first. The Agent node shows an agent whose default version already uses 6 tiers disabled, with the reason. A new version that copies its tools from another version now gets the same nesting check. See [Pipelines](/menus/pipelines#attach-toolkits-agents-mcps-and-nested-pipelines).
