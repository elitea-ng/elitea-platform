# Inventory: the commit, branch and time of the last completed run (#4210)

**What changed.** Each Inventory source now records, in the same transaction
that commits its graph, the branch it read (`indexed_branch`) and the time
(`indexed_at`), beside the commit it already recorded (`commit_sha`).
`get_sources_status` and `get_ingestion_status` return them on each source. The text of `get_sources_status` has an **Indexed commit**
line. A run that starts, stops or fails leaves all three as the last completed
run wrote them. They are null for a source that has not completed a run.

The tool results are additive: a client that ignores a key it does not know
is not affected. The REST contract is unchanged.

**Operators.** The Inventory engine applies migration
`0013_source_indexed_commit.sql` at start: two nullable columns on
`inventory_graph.sources`, and a one-time fill of a completed source with its
own `last_updated` and `branch`. No action is needed. A source's commit is
known only from its next completed run if it completed before the engine
recorded commits.
