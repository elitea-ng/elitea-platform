---
date: 2026-12-18
---
## A nested agent can ask or wait under an agent with its own tools

An agent that holds its own toolkits and internal tools, such as a GitHub toolkit, `planner` and `ask_user`, can now call nested agents that pause for a person. Before, such an agent did not start at all when one of its nested agents held `planner`, `ask_user`, an MCP toolkit or a sensitive action tool, and the run failed with "Configuration type is not supported." Now only a tool that really waits for a person makes a nested agent pause, and `planner` does not. When a nested agent asks a question or waits for an approval, the whole run waits. The calling agent makes no further call of that turn, and after the answer each of its remaining calls runs once. A nested agent refused by the delegation depth limit is named in the refusal, with its tool. See [Nested pauses](/console/enterprise-controls/runtime-safety#nested-pauses).
