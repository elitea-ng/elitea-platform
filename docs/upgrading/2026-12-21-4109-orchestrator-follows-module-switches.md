# The Orchestrator follows the chat's module switches

Issue: #4109.

What changed: the Orchestrator bound `ask_user` and `run_code` in every chat, whatever the chat's **Modules** said. Now the chat's own list (`meta.internal_tools` of the conversation) decides: a list without `ask_user` or `pyodide` turns that tool off for the run and for the sub-agents it starts. Main sends the result to the worker in the new field `core_tools_off` of `OrchestratorConfigV1`. No public endpoint or contract field changed.

Who is affected: people who use the Orchestrator in the web or desktop app and did not switch on **Ask User** or **Python sandbox**. Default Modules are off until a person switches them on, so for these people the Orchestrator no longer asks questions on a card and no longer runs code. A conversation created through the API with no `internal_tools` list keeps both tools. An API client that sends an empty list switches both off.

What to do: tell people to switch the modules on in **+** → **Modules**, or for every new chat in **Settings › General › Default Modules**. Roll out the worker before Main: a worker of an earlier release refuses an Orchestrator run that carries the new field. A new worker with an earlier Main keeps both tools on, as before. To roll back, roll back Main before the worker. Runs that the new Main queued or paused carry the field for their whole life: let them end before you roll the worker back. Runs that started before the upgrade do not carry the field and continue as they were.
