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
(`libs/proto/contracts/tool-categories-v1.json`) now lists the
`inventory_search` tools. All of them are `read`, except `investigate`, which
keeps the default category `write` because it runs a model loop. Before, every
`inventory_search` tool was `write` for the approval policy. A deployment that
sets an approval rule for the `write` category sees these reads no longer
asked about.
