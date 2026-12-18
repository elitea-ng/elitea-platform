# `wiki_query` stays the project-wide wiki resolver and runs in agents (#3994 L10, #4015)

**What changed.** Decision L10 of #3994: `wiki_query`'s `resolve_and_ask` and
`resolve_and_deep_research` are not folded into `wikis_query`. `wikis_query`
is bound to one wiki and has the search and read tools; `wiki_query` is the
project-wide resolver that picks a wiki by the question and then asks it.
Folding would have put two ways to ask into one toolkit. No tool is renamed or
removed, so no alias is needed and saved agents keep their tools.

Now that the provider bridge exists, `wiki_query` runs in agents, chats,
pipelines, sub-agents and the desktop app through it, like `wikis_query`, with
its read tools only: `list_wikis`, `resolve_and_ask`,
`resolve_and_deep_research`. `delete_wiki` is never listed to or run by an
agent, whatever the toolkit selects. The toolkit pickers no longer mark
`wiki_query` unavailable, and a saved agent that carried one runs it again.
The Rust worker's capability snapshot lists `wiki_query`.

**Who is affected.** Agents with a `wiki_query` toolkit, which were left
out of runs before.

**What to do.** Nothing. The permission is DeepWiki's generate permission in
the conversation's project, as for `wikis_query`. No contract (`v2.yaml`) or
migration change.
