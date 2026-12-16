---
date: 2026-12-16
---
## MCP node parameters and agent Save

A pipeline MCP node now lists the parameters of its tool, using the schemas that **Load Tools** saved on the MCP toolkit. Before, the mapping was saved empty and the run failed. If a tool has no saved schema, the node keeps its existing mapping instead of clearing it; run **Load Tools** on the toolkit again to list its parameters. In the agent editor, editing only the instructions now turns on **Save** every time. Before, **Save** could stay off until you also edited the description. See [Execution nodes](/how-tos/pipelines/nodes/execution-nodes).
