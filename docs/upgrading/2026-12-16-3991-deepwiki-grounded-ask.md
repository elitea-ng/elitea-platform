# DeepWiki answers search the wiki and cite sections inline (#3991)

**What changed.** A wiki generation now indexes the pages it writes. Each
page is split into its H1 to H3 heading sections (fenced code never splits
a section), and the sections are staged with the code graph and published in
the same transaction. The text goes to a new engine table, `wiki_sections`,
with a full-text column; the vectors go to elitea-vector in the wiki's
existing namespace and generation, marked `chunk_type` `wiki_section`. No new
collection is created.

The wiki chat (`ask` and `deep_research`) has two new tools, `search_wiki`
and `read_wiki_page`, and its prompts ask for inline citation markers:
`<wiki_page: page_key#slug>` for a wiki section and `<code_source: path:Lx-Ly>`
for code. The closing "Files Referenced" list is gone. The section slugs are
the reader's heading anchors, so a marker opens the heading it names. A shared
fixture (`conformance/provider/fixtures/deepwiki/sections/heading_slugs.json`)
keeps the engine and the web reader in step.

The `wikis_query` toolkit also serves `search_wiki` and `read_wiki_page`
directly (descriptor revision `legacy-v1` gains the two tools). Wiki text
reaches the model as tool output inside the untrusted-content envelope, like
code.

**Migration.** The engine applies migration `0011_wiki_sections` at start-up
(the next number after main's `0010`). It adds a table and an unlogged
build-space table. Nothing is backfilled.

**Existing wikis.** A wiki generated before this change has no section
index. Its chat works as before (code tools only): the wiki tools answer
that the wiki has no section index, and those calls do not count against the
ask's tool-call limit. Generate the wiki again to index it. Only the newest generation of a
wiki is indexed. A publish replaces the sections, and deleting a wiki removes
them.

**Operators.** Nothing to configure. A generation makes one more embedding
pass, over the sections, with the wiki's embedding model. Indexing never
fails a generation: if the sections cannot be stored, the wiki is published
without them; if they cannot be embedded, they are published without vectors
and searched by keyword only. Either case is reported in the run's `errors`
and in its progress log.

**Not changed.** No `api/v2.yaml` change and no new internal HTTP. Mobile
has no DeepWiki screen. The desktop app wraps the web build, so it behaves
the same as the web app.
