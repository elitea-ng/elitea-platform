# Inventory: Ask history and model, paged lists, bounded subgraph (#3970)

**What changed.** The Inventory tools take new optional arguments. They are
declared in the provider descriptor (still revision `legacy-v2`). Tool
arguments pass through the platform API, so the API contract (`v2.yaml`) does
not change.

- `investigate` takes `history` (earlier turns, oldest first; the last 10
  are kept, each cut to 8 KB) and `llm_model` (the model to answer with). Its
  JSON answer adds `entities` (cited entity ids, at most 50) and
  `duration_ms`. `citations` is unchanged.
- `search_graph` and `list_entities_by_type|layer|source` take `offset` and
  `sort` (`name`, `type`, `degree`, `score`). Their JSON answers add `offset`,
  `limit` and `revision`. They also report `total` as the number of matches
  before the page. The list tools already sent `total`, but it was the length
  of the page. A source-filtered list now fills its page whenever enough
  entities match. Before, it could come back short. Without `offset` and
  `sort`, the answers list the same entities as before.
- New tool `get_subgraph`: a bounded neighbourhood (seeds or a query, depth 1
  to 3, `max_nodes` default 500, never more than 2,000).
- `get_entities_by_ids` takes `max_nodes` (same default and limit) and adds
  `truncated` and `revision` to its JSON answer.

**Model check on Ask.** elitea-main now writes the model into the
callback's `llm_settings` from the tool's own `llm_model` when the call sends
one. Before, it always used the toolkit configuration's model, while the
engine already answered with the tool's. A tool-level model that differs from
the configured one must be in the caller's project model catalogue (the
project's own models and the shared ones). Otherwise the invoke is refused
with HTTP 400 "Model not available", and no callback token is issued. If the
catalogue cannot be read, the invoke is refused with 503. This applies to
every Inventory and DeepWiki tool that elitea-main issues a callback token
for. Calls without a tool-level `llm_model` are unchanged.

**Operators.** No configuration or migration. Redeploy elitea-main, the
subapp host and the Inventory engine together: the host admits
`get_subgraph` only with the new descriptor, and the engine serves it.
