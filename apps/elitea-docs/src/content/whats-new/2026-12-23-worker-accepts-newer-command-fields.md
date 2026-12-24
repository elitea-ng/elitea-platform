---
date: 2026-12-23
---

## Two fixes for commands the worker refused

Two kinds of run could fail with an "unknown field" refusal from the worker, because the worker did not yet know a field that Main had started to send. Both work now.

- **Desktop app calling a remote MCP tool.** The call carried the id of the local turn it belongs to, and the worker refused it. The call now runs, and its metered web spend is counted on that turn.
- **Agents and pipelines with a Python package mirror.** When the Code package mirror mode held a Pyodide or PyPI address (Admin, Code packages), every agent run was refused. These runs now start.

The worker's own tests now also compare every field it accepts in a signed command with the protocol files, so a new field cannot be left out again without a failing test.
