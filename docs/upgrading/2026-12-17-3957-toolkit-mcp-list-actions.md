# Toolkits and MCPs lists: pins first, Remote label, delete and folder confirmations (#3957, #3958, #3956)

**What changed.**

- `GET /elitea_core/tools/prompt_lib/{project_id}` (the Toolkits and MCPs
  lists) now returns the caller's own pinned toolkits and MCPs first, then the
  rest newest first, as the agents, pipelines and skills lists already do
  (#3957). A pin is per user, so two members can get a different first page.
  `total`, the filters (`mcp`, `query`, `type`) and paging are unchanged. A
  call made with an API token that has no owning user, and the public
  project's list, are ordered by age alone, as before.
- The web MCPs list shows an MCP stored as type `mcp` as **Remote** on its card
  and in the **Types** filter (#3956). The filter still sends `type=mcp`. The
  web app has no **Local** type: local (STDIO) MCP servers run in the desktop
  app only, so that part of the old app's filter is not coming back.
- Deleting a toolkit or an MCP from its page now goes back to the list, which
  confirms the delete; a refused delete stays on the page and shows the
  server's reason (#3958). Creating a folder and moving an item into or out of
  a folder from its folder menu show a confirmation on every list that has
  folders.

**Who is affected.** People using the web app and the desktop app (which wraps
the web build). API clients of the toolkit list that relied on the strict
newest-first order for a signed-in user. The mobile app has no Toolkits or MCPs
list and is not changed.

**What to do.** Nothing. No configuration, migration or contract change.
