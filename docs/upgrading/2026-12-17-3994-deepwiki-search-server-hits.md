# DeepWiki ⌘K search asks the server too (#3994 L3)

**What changed.** The DeepWiki page's search palette still searches the open
wiki version in the browser first. When the user pauses typing (300 ms, two
characters or more), it now also runs two `wikis_query` tools through the
existing DeepWiki facade, `search_wiki` (the wiki's section index, ranked by
meaning where the run carries an embedding grant) and `search_symbols` (see
the note for #3994 L4), as `POST /api/v2/deepwiki/tools/{project}/wikis_query/{tool}/invoke`
followed by polls of the invocation. The polls start after 100 ms and back off
to 1 s; a search that has not finished after 20 s is abandoned. Answers are
cached in the browser for five minutes per version and query. The server is
asked only while the newest version is open (the engine keeps one index per
wiki, the newest generation's), and the symbol search only where a code-host
link can be built.

No synchronous search operation was added to the contract: the
invoke-then-poll round trip is short enough for a debounced palette.

**Who is affected.** Operators: each pause in typing in an open palette is
two short provider invocations, permission-checked like the page's other
DeepWiki invocations, under the caller's own project membership.
A `search_wiki` call that embeds the query bills the embedding to the
project.

**What to do.** Nothing. A deployment whose engine does not serve
`search_symbols` yet shows no **Symbols** group; the browser results are
unaffected by any server failure.
