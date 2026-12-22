# The Orchestrator follows the chat's module switches

Issue: #4109.

What changed: the Orchestrator bound `ask_user` and `run_code` in every chat, whatever the chat's **Modules** said. Now the chat's own list (`meta.internal_tools` of the conversation) decides: a list without `ask_user` or `pyodide` turns that tool off for the run and for the sub-agents it starts. Main sends the result to the worker in the new field `core_tools_off` of `OrchestratorConfigV1`. No public endpoint or contract field changed.

New chats: **Ask User** and **Python sandbox** are now on in **Settings › General › Default Modules** for chats until a person saves another value (`personalization.default_ask_user_enabled`, `personalization.default_pyodide_enabled`; a missing key is on). Only a saved `false` turns one off.

Who is affected: people with **existing** chats. A chat that the web or desktop app made stores its own module list. If that list does not name a tool, the Orchestrator in that chat loses the tool: it no longer asks questions on a card, or no longer runs code, until someone switches the module on in that chat. The upgrade does not change stored lists. A conversation created through the API with no `internal_tools` list keeps both tools. An API client that sends an empty list switches both off.

What to do: tell people to switch **Ask User** and **Python sandbox** on in **+** → **Modules** of the chats where they need them. New chats need no action.

Rollout order: roll out the worker before Main: a worker of an earlier release refuses an Orchestrator run that carries the new field. A new worker with an earlier Main keeps both tools on, as before. To roll back, roll back Main before the worker. Runs that the new Main queued or paused carry the field for their whole life: let them end before you roll the worker back. Runs that started before the upgrade do not carry the field and continue as they were.
