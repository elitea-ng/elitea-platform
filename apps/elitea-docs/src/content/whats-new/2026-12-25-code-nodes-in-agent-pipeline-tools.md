---
date: 2026-12-25
---
## An agent can call a saved pipeline that has a Code node

A saved agent can now use a saved pipeline as a tool even when that pipeline contains a **Code** node, in chat and inside a Map item or a Parallel branch. Before, a Map item or a Parallel branch with such an agent was refused before the run started. The Code node keeps the same limits, packages and network rules as everywhere else, and it asks the platform only for the access it declares. A pipeline that holds an **Agent** node, or that is called through another agent, is still refused there.
