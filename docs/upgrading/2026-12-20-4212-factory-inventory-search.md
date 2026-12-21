# Factory blueprints: an Inventory search toolkit for each agent (#4212)

**What changed.** Factory Triage, Reviewer and Lead each get an
`inventory_search` toolkit with `search_knowledge_graph`, `get_entity_details`,
`get_related_entities`, `query_graph`, `list_entity_types`, `get_index_status`,
`read_file` and `search_code`. Factory Docs Writer gets `search_knowledge_graph`,
`query_graph` and `get_index_status`, and `get_commits` on its GitHub toolkit.
No agent has `investigate`. The `elitea-repo-rules` skill has a new section,
**Finding code**: the graph describes the indexed commit, so compare it with the
pull request base and read the file on your own ref before you rely on it.
Each blueprint lists an `inventory` requirement.

**Operators.** Only for an installation that imports the factory blueprints
again. The imported **Inventory search** toolkit has no Inventory toolkit: open
it and select one in **Inventory Toolkit**, then save. Until you do, its tools
cannot answer and the agents use the GitHub tools. Add the new toolkit to each
member's delegation and approve the delegation again. An agent imported before
this change is not changed.
