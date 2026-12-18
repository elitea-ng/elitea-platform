# DeepWiki `wikis_query` gains `search_code` (#4015)

**What changed.** The `wikis_query` toolkit declares a fifth tool,
`search_code` (`query`, `k` 1 to 20, default 8), in the same descriptor
revision `legacy-v1` that added `search_wiki` and `read_wiki_page`. It
searches the repository code the wiki's generation indexed (the search deep
research already ran), uses no repository credential (only a short-lived grant to embed the query), and is read-only. Agents, chats and
pipelines reach it through the provider bridge with no worker change.

**Who is affected.** Agents and API callers of `wikis_query`. A toolkit with
an empty tool selection offers the new tool on its own.

**What to do.** Nothing. The deployment's DeepWiki engine and host must be
from this release for the tool to answer. No contract (`v2.yaml`) or
migration change.
