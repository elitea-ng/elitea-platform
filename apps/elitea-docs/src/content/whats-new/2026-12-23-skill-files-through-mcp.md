---
date: 2026-12-23
---

## A builder can write the files of a skill

The skills tools of the internal MCP server can now list, read, write, rename and delete the files of a draft skill version (`references/`, `assets/` and `scripts/`), and `builder_propose` can create a skill with files or change many files in one proposal. A proposal shows which existing files it replaces, an apply never overwrites a file that someone saved after the proposal, and a partly failed apply lists the files that are left. See [Agent & Pipeline Builder](/how-tos/chat-conversations/elitea-mcp-tools).
