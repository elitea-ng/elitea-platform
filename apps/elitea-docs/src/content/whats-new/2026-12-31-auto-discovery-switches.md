---
date: 2026-12-31
---
## An administrator and a project administrator can switch Auto-discovery in chats off

An administrator can now end Auto-discovery in chats for the whole deployment, in Console › Agents › Agent rules › Approvals › Auto-discovery, and a project administrator can switch it off for one project, in Settings › General › Auto-discovery in chats. Where it is off, the Orchestrator button is hidden in the chat and every message is answered as a plain model chat. An answer that is already running finds and starts nothing new, and what it already started goes on. Nothing changes for a project that switches nothing off: Auto-discovery stays on, and the deployment's release guard starts at its default, which keeps today's behavior.
