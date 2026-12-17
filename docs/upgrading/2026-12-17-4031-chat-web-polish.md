# Chat web: server-side "+" menu search, compact Context Budget, saved-agent step names, mention highlight, left-out tool notice (#4031, #4019, #3939, #3931)

**What changed.**

- **"+" menu search (#4031).** The search box of each "+" category (Agents,
  Pipelines, Toolkits, MCPs) now sends the typed text to the list endpoint
  (`query` on `GET /elitea_core/tools/prompt_lib/{project_id}` and
  `GET /elitea_core/applications/prompt_lib/{project_id}`), debounced, and a
  new search starts from the first page. Before, it filtered only the first
  page in the browser (100 toolkits, 20 agents), so an older entity was not
  found. Typing in the menu now issues one list request per pause in typing.
- **Context Budget (#3939).** The panel at the foot of the participants panel
  starts compact (title, token count, percentage, bar); an arrow shows the
  breakdown. The reader's choice is kept in browser storage under the app's
  `el.` namespace (`el.chat.contextBudgetDetailsOpen`) and cleared at logout
  like the rest of it.
- **Saved-agent steps (#4019).** A call to an attached saved agent or pipeline
  (tool name `elitea_agent_<id>_v_<version>`) is labelled with the agent's
  name ("Called saved: <agent>") in the web and mobile apps instead of
  "Toolkit call: <agent> · elitea_agent_<id>_v_<version>". The tool name and
  the trace are unchanged.
- **Mention list (#3931).** The row that Enter picks in the `@` / `#` list has
  a selected background and an outline.
- **Left-out tool notice (#3931, owner decision 2026-12-17).** The "Some tools
  were not available in this reply" notice names a single left-out tool of an
  otherwise served toolkit (`kind: "tool"` in `skipped_capabilities`) only
  when the reply called that tool. Whole toolkits, built-in capabilities and
  attached agents that were left out are still always named. The worker and
  the stored `skipped_capabilities` value are unchanged; the web app decides
  what to show, so replies stored before the upgrade follow the same rule.

**Who is affected.** Users of the web app and the desktop app (which wraps the
web build); the mobile app gets the saved-agent step label. Operators who
watch list-endpoint traffic see `query` requests from the "+" menu. API
clients are not affected: no contract, endpoint or stored data changes.

**What to do.** Nothing. No configuration, migration or contract change.
