# Inventory Ask conversations are saved (#3973)

**What changed.** The Inventory Ask panel now saves each conversation the way
the DeepWiki chat does: as an ordinary hidden conversation in the project,
with `source = 'inventory'` and a `toolkit` participant for the inventory.
The panel lists a user's earlier conversations for that inventory, resumes
one, and deletes one. Before this change the transcript lived only in the
browser tab and was lost on close or reload.

Both turns are written by elitea-main, never by the browser. The question is
written when the `investigate` invoke is accepted, from the body the client
sent. The answer is written when the run's terminal poll passes through the
facade, with the answer text and, in the message's `meta.result`, the
document's `citations`, `entities` and token counts.

**API (additive; client contract stays 1.134 — `invokeInventoryTool` is not part of it).**
`POST /api/v2/inventory/tools/{project_id}/{toolkit_name}/{tool_name}/invoke`
(`invokeInventoryTool`) accepts two optional request headers:

- `X-Elitea-Inventory-Chat`: an opaque key, at most 64 characters, naming the
  conversation. Absent, nothing is saved (the previous behaviour).
- `X-Elitea-Inventory-Toolkit`: the inventory's toolkit row id. It must equal
  the body's `configuration.application_id`, or the turn is not saved.

The facade reads and removes both before calling the engine, and honours them
only for `inventory_search/investigate`. A key resolves only the caller's own
conversation of the same project and toolkit; any other key opens a new
conversation. A failed history write is logged and does not fail the invoke.

The conversation list documents the new `source` value: list saved Ask
conversations with
`GET /api/v2/elitea_core/conversations/prompt_lib/{project_id}?source=inventory&entity_name=toolkit&entity_meta_id={toolkit_id}&hidden=only&mine=true`.
They are hidden, so the main chat list does not show them.

DeepWiki's wiki chat now uses the same recorder. One rule became stricter for
it too: a conversation key is matched together with the toolkit, so a key sent
with another toolkit opens a new conversation instead of adding to the first.

**Who needs to act.**

- Nobody, to keep things working: no migration (the columns are in tenant
  migration 0123) and no configuration. History needs the database pool
  elitea-main already has.
- API clients that call `investigate` and want the conversation saved: send
  both headers.

**Rollback.** Rolling back elitea-main stops saving new Ask turns; the panel
of an older web build shows no history. Conversations already saved stay in
the database as hidden conversations and can be deleted through the
conversation delete.
