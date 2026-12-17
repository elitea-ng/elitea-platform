# Pipeline toolkit pickers apply the toolkit catalogue's unavailable flag (#3998)

**What changed.** The web pipeline editor now reads the same toolkit type
catalogue verdict the agent editor and chat read since #3982
(`GET /elitea_core/toolkits/prompt_lib/{project_id}`, `metadata.unavailable`
and `metadata.unavailable_reason`). In the toolkit and MCP pickers of Toolkit,
MCP, LLM and other tool nodes, a toolkit whose type the agent worker cannot run
is listed disabled with the server's reason and cannot be picked. A pipeline
that already uses one keeps it: its entry in the pipeline's **Tools** list shows
the reason in a banner, an LLM node can still take it off, and an entry no node
uses can still be removed. Before, such a toolkit could be picked and the run
left it out without saying so.

**Who is affected.** Pipeline authors in the web app and the desktop app (which
wraps the web build). Existing pipelines and their attachments are not changed.
The mobile app is not changed here: marking an unavailable toolkit in its
chat participant list follows in #4010.

API clients that read the catalogue see new wording in
`metadata.unavailable_reason` for provider toolkit types (DeepWiki, Inventory
and any other provider's agent toolkits). It now begins "Agents, chats and
pipelines can't use this toolkit yet: …" instead of "Agents and chats cannot
use this toolkit yet: …". The sentence is for display; the `unavailable` flag
is the field to test.

**What to do.** Nothing. No configuration, migration or contract change. The
flag comes from the worker capability snapshot built into elitea-main, so a type
the worker learns to run (the DeepWiki and Inventory bridge, #3992) loses the
mark on its own.
