# DeepWiki keeps its section index in step with edited pages and older wikis (#4013)

**What changed.** Before each wiki question (`ask`, `deep_research`,
`search_wiki`, `read_wiki_page`, and the `wiki_query` family's
`resolve_and_ask` / `resolve_and_deep_research` once they have resolved a
wiki), the DeepWiki host compares the newest wiki
version's pages in the artifact bucket with what the engine's section index
(#3991) last read. It uses each page's modification time and size. Once a
sync has completed, the host remembers a digest of the newest version and its
pages' fingerprints, so a later question that finds the same digest costs one
listing and one manifest read, with no engine call. A page that changed is read and indexed
again: its sections are replaced, and its old section vectors are deleted
from elitea-vector, in one transaction under the wiki's publish lock. So a
page edited in the reader shows up in `search_wiki` on the next question.

A wiki generated before #3991 has no section index. The first question about
it indexes the newest version's pages (a backfill). One question indexes at
most 64 pages, so a large wiki is completed over the next few questions. A
second run finds every page recorded and changes nothing. A page that the
newest version no longer lists (deleted or renamed) loses its sections and
vectors.

A changed page's new sections are embedded with the wiki's embedding model and
the question's credentials, and written under the wiki's current vector
generation. If the model plane refuses (for example, a budget refusal) or
elitea-vector refuses the write, the sections are indexed for keyword search
only and the engine logs a warning. The backfill of a wiki whose index holds
no vectors makes no model call. A sync never fails
the question: if it cannot run (the bucket cannot be listed, a publish holds
the wiki, an engine predates the tool), the question is answered from the
index as it is, and the host logs a warning. An edit to an older version
does not change the index.

**Delete counts.** `DeleteProject` on the sub-app platform service now
reports each wiki's section rows: `WikiDeletion.sections` (field 6) in
`elitea.subapp.v1`. An engine that predates the section index reports 0.

**Migration.** The engine applies migration `0012_wiki_section_pages` at
start-up (the next number after `0011`). It adds one table,
`wiki_section_pages`: one row per synced page, holding the fingerprint it was
synced at. A publish and a wiki deletion clear a wiki's rows.

**Rollout.** Upgrade the engine and the host together. A host that runs
against an older engine does not sync, because that engine does not list
`sync_wiki_sections` among its tools. That skip is silent; to confirm an
engine serves the sync, check that its health document lists the tool. An
older host never calls the tool, so upgrading the engine first is safe.

**Operators.** Nothing to configure. The first question after each generation
reads that version's pages once, to record them. An edited page costs one
embedding call, charged like the question's own. No `api/v2.yaml` change and
no new internal HTTP: the host reaches the engine over its existing socket
and the bucket over its existing artifact callback.
