---
date: 2026-12-11
---
## Agents and pipelines work in a chat that has toolkits or MCPs

Adding a toolkit or an MCP to a chat no longer stops its agents and pipelines from answering. Before, every agent turn in such a chat ended with "a toolkit is a participant of this conversation". Now the agents and pipelines of the chat get the chat's toolkits and MCPs on top of their own tools, and you can still run a toolkit tool directly with `/`. If a toolkit in the chat was deleted, the turn stops with a message that says so. See [Chat participants](/menus/chat#participants).
