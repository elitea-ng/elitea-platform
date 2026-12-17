# DeepWiki index reads no longer use the repository credential (#4015)

**What changed.** A `wikis_query` call of `search_wiki`, `read_wiki_page` or
`search_code` reads only the index the wiki's generation built, in the
DeepWiki engine's own store. The DeepWiki facade used to expand the wiki's
code-toolkit credential (a vault decrypt) and mint a model callback grant on
every `wikis_query` call, these three included. For these tools it now reads
the wiki's repository and branch from the toolkit rows, sends the provider an
empty repository configuration, mints no grant, and drops any `llm_settings`
the caller sent. This holds for every run, governed or not. `ask`,
`deep_research` (and `read_source`) still expand the credential and mint a
grant, as they read the repository and call the model.

**Who is affected.** Callers of those three tools. Without a callback grant
the engine has no model to embed the query with, so `search_wiki` and
`search_code` rank by keywords (the lexical half of the search they already
ran); `read_wiki_page` is unchanged. A wiki whose code toolkit's credential
no longer resolves still answers its index reads.

**What to do.** Nothing. No configuration, contract (`v2.yaml`) or migration
change.
