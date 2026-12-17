---
date: 2026-12-16
---
## Pipelines mark toolkits the agent runner cannot run

The toolkit pickers in pipeline nodes now list a toolkit the agent runner cannot run (such as the DeepWiki and Inventory agent toolkits, for now) as unavailable, with the reason, and do not let you pick it. Before, you could pick one and the run left it out without telling you. A pipeline that already uses one keeps it, and its entry under **Tools** shows the reason. Once the runner supports the toolkit, it becomes available on its own. See [Pipelines](/menus/pipelines).
