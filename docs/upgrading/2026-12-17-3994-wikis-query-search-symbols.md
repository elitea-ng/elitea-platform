# DeepWiki `wikis_query` gains `search_symbols` (#3994 L4)

**What changed.** The `wikis_query` toolkit declares one more tool,
`search_symbols` (`query`, `k` 1 to 20, default 10), in descriptor revision
`legacy-v1` (the revision that added `search_wiki`, `read_wiki_page` and `search_code`). It
runs the DeepWiki engine's existing symbol search over the code index a
wiki's generation built: full-text search over the indexed symbols, then a
name match. It is read-only and calls no model, so the DeepWiki facade
expands its `wikis_toolkit` without the vault and mints no callback grant for
it, on every run (`WikiModelFreeIndexTools`; the other index reads,
`WikiIndexTools`, keep their short-lived embedding grant). A run under the
enterprise credential profile refuses it with `toolkit_not_governable`: it is
not on ADR-0039 A1.6's governed list. Each hit is one line: the symbol, its kind, its
`<code_source: path:Lx-Ly>` marker, how many symbols refer to it, and the
first line of its docstring. The DeepWiki page's `⌘K` search calls it for its
**Symbols** group.

ADR-0055 G3.5 (#2860) will move symbol search to elitea-graph; the tool name
and its answer stay.

**Who is affected.** Agents, chats, pipelines and API callers of
`wikis_query`: a toolkit with an empty tool selection offers the new tool on
its own. The platform listener lists it among the toolkit's read-only tools.

**What to do.** Nothing. The DeepWiki engine and the sub-application host
must both be from this release for the tool to answer; an older engine
refuses it as an unknown tool. No contract (`v2.yaml`) or migration change.
