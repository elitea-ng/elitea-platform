# Toolkit catalogue: DeepWiki and Inventory agent toolkits served as unavailable (#3982)

**What changed.** The toolkit type catalogue
(`GET /elitea_core/toolkits/prompt_lib/{project_id}`) now applies the agent
worker's capability verdict to provider toolkit types too, not only to built-in
types. The agent worker does not run any provider's agent toolkit yet. For the
shipped providers these are `wikis_query`, `wiki_query` (DeepWiki) and
`inventory_search` (Inventory); a toolkit from any other admitted provider is
treated the same way. These types are now served with the same unavailable
shape every other unsupported type has: `metadata.hidden: true`,
`metadata.unavailable: true` and a `metadata.unavailable_reason` sentence.
Before, they were served as available. An agent or chat could attach one, and
at run time the worker left it out: it logged a warning and listed the toolkit
among the run's skipped capabilities. The picker and the attached toolkit gave
no sign of this.

**Who is affected.** Users see these toolkits marked unavailable in the
agent toolkit picker, the chat **+** menu, the Toolkits page, the agent editor
and the chat participant list. Existing toolkits and existing attachments are
not changed or removed. API clients that read the catalogue see the three types
flagged as above. Application provider types (`metadata.application: true`,
such as the `/deepwiki` and `/inventory` apps) are not flagged: they do not go
through the agent worker. The web clients also apply the catalogue's existing
`unavailable` flag for built-in types in the same places, so an existing
toolkit of any type the worker cannot run (for example `localgit`) is now also
refused in the agent and chat pickers and marked where it is attached.

**What to do.** Nothing. No configuration, migration or contract change. The
verdict comes from the worker capability snapshot built into elitea-main, so
the types become available again on their own in the release whose worker runs
them (#3992).
