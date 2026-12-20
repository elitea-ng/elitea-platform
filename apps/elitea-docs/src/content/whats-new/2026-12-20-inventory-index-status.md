---
date: 2026-12-20
---
## Inventory says which commit a graph describes, and the factory agents use the graph

Inventory now keeps the commit, the branch and the time of each source's last completed run. `get_sources_status` and `get_ingestion_status` return them, and agents get a new read-only tool, **Get index status**, on an **inventory_search** toolkit. A run under the enterprise credential profile may call it. The factory agents (Triage, Reviewer, Lead and Docs Writer) now carry an **Inventory search** toolkit with the graph search tools, and the repository-rules skill tells them to check the indexed commit against the pull request base and to read the file on their own ref before they rely on the graph. See [See which commit a graph describes](/integrations/apps/inventory#see-which-commit-a-graph-describes) and [Find code with Inventory](/how-tos/agents-pipelines/factory-agents#find-code-with-inventory).
