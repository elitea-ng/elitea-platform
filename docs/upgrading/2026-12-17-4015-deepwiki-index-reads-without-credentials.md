# DeepWiki index reads no longer use the repository credential (#4015)

**What changed.** A `wikis_query` call of `search_wiki`, `read_wiki_page` or
`search_code` reads only the index the wiki's generation built, in the
DeepWiki engine's own store. The DeepWiki facade used to expand the wiki's
code-toolkit credential (a vault decrypt) and mint a model callback grant on
every `wikis_query` call, these three included. For these tools it now reads
the wiki's repository and branch from the toolkit rows and sends the provider
an empty repository configuration: no vault is opened, for any run. Any
`llm_settings` the caller sent is dropped. `search_wiki` and `search_code`
still get a callback grant, now only to embed the query: a project-bound
callback bearer recorded for DeepWiki, valid for at most five minutes (the
callback mechanism has no narrower per-route scope; it reaches the model
gateway and the provider's vector reads for that project). `read_wiki_page`
gets none. `ask`, `deep_research` (and `read_source`) still expand the
credential and mint the usual grant, as they read the repository and call the
model.

On a governed run (ADR-0039 A1.6) the facade instance the bridge uses mints
no grant at all, so `search_wiki` and `search_code` rank by keywords there.

**Who is affected.** Callers of those three tools see the same results as
before; a wiki whose code toolkit's credential no longer resolves still
answers its index reads. Governed runs get keyword-ranked searches.

**What to do.** Nothing. No configuration, contract (`v2.yaml`) or migration
change.
