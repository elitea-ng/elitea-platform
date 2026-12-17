# DeepWiki index reads no longer use the repository credential (#4015)

**What changed.** A `wikis_query` call of `search_wiki`, `read_wiki_page` or
`search_code` reads only the index the wiki's generation built, in the
DeepWiki engine's own store. The DeepWiki facade used to expand the wiki's
code-toolkit credential (a vault decrypt) and mint a model callback grant on
every `wikis_query` call, these three included. For these tools it now reads
the wiki's repository and branch from the toolkit rows and sends the provider
an empty repository configuration: no vault is opened, for any run. Any
`llm_settings` the caller sent is dropped. The three still get a callback
grant, valid for at most five minutes: the searches embed their query with
it, and the section sync (#4013) reads the wiki's pages from the bucket with
it before `search_wiki` and `read_wiki_page`. It is a project-bound callback
bearer recorded for DeepWiki; the callback mechanism has no narrower
per-route scope, so it reaches the model gateway, the project's artifacts and
the provider's vector reads for that project. `ask`, `deep_research` (and
`read_source`) still expand the credential and mint the usual grant, as they
read the repository and call the model.

On a governed run (ADR-0039 A1.6) the facade instance the bridge uses mints
no grant at all: its `llm_settings` names the project only. `search_wiki` and
`search_code` rank by keywords there, and the section sync does not run, so
a governed run reads the index as the last sync or generation left it.

**Who is affected.** Callers of those three tools see the same results as
before; a wiki whose code toolkit's credential no longer resolves still
answers its index reads. Governed runs get keyword-ranked searches.

**What to do.** Nothing. No configuration, contract (`v2.yaml`) or migration
change.
