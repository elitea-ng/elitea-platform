# Toolkit catalogue: DeepWiki and Inventory agent toolkits served as unavailable (#3982)

**What changed.** The toolkit type catalogue
(`GET /elitea_core/toolkits/prompt_lib/{project_id}`) now applies the agent
worker's capability verdict to provider toolkit types too, not only to built-in
types. The agent worker does not run `wikis_query`, `wiki_query` or
`inventory_search` yet, so these three types are now served with the same
unavailable shape every other unsupported type has: `metadata.hidden: true`,
`metadata.unavailable: true` and a `metadata.unavailable_reason` sentence.
Before, they were served as available, and an agent or chat that used one
skipped it at run time with only a worker log line.

**Who is affected.** Users see the three toolkits marked unavailable in the
agent toolkit picker, the chat **+** menu, the Toolkits page, the agent editor
and the chat participant list. Existing toolkits and existing attachments are
not changed or removed. API clients that read the catalogue see the three types
flagged as above. The DeepWiki and Inventory application types (the
`/deepwiki` and `/inventory` apps) are not flagged: they do not go through the
agent worker.

**What to do.** Nothing. No configuration, migration or contract change. The
verdict comes from the worker capability snapshot built into elitea-main, so
the types become available again on their own in the release whose worker runs
them (#3992).
