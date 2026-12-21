# Inventory: `get_index_status` on `inventory_search` (#4211)

**What changed.** The Inventory provider descriptor moves to revision
`legacy-v4`. It adds one tool to the `inventory_search` family, right after
`get_entity_content`: `get_index_status`. It takes no arguments and returns,
for each source, the status of the latest run, whether a run is in progress,
and the `commit_sha`, `indexed_at` and `indexed_branch` of the last completed
run. It reads the stored status only: no model call, no file read, no
credential.

Agents, pipelines and chats that attach an **inventory_search** toolkit see the
tool without a change. A toolkit that selects its tools by name must add it.

**Governed runs.** The tool is on the governed provider allowlist, on both the
worker and elitea-main sides, so a run under the enterprise credential profile
may call it. The allowlist grew from five to six `inventory_search` tools.

**Operators.** Deploy the engine, the sub-application host, elitea-main and
the worker together. A host that serves `legacy-v4` with an older engine
refuses the tool as not served.

**Approval categories.** The tool categories contract
(`libs/proto/contracts/tool-categories-v1.json`) now lists the `inventory_search`
tools that read the stored graph: `search_knowledge_graph`,
`get_entity_details`, `get_related_entities`, `query_graph`,
`list_entity_types` and `get_index_status` are `read`. Before, they were
`write` for the approval policy. `read_file`, `search_code`,
`get_entity_content` (they read the repository with the source's credential)
and `investigate` (a model loop) are not listed and stay `write`. A deployment
that sets an approval rule for the `write` category no longer sees the six
graph reads asked about.
