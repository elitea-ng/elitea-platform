# AgentState: two duplicate indexes are dropped (#4838)

**What changed.** Agentstate migration `0023_drop_duplicate_descending_indexes.sql` drops `agent_graph_checkpoints_thread_order_idx` and `agent_session_events_order_idx`. Each repeated the column list of a unique constraint of its table with the last column descending. The constraint's index serves the same queries, forward and backward, so reads are not slower, and every checkpoint and every event is cheaper to write (one index less, less write-ahead log, less space). No data changes, and no other index is touched.

**Who is affected.** Every installation; the migration runs when the main service starts.

**What to do.** Nothing in the normal case. The drop takes a table lock for a moment, and the migration waits for it at most 5 seconds (`lock_timeout`). If a long transaction holds one of the two tables, the migration stops with a lock timeout and changes nothing: start the upgrade again once the transaction has ended. The main service and the workers can be updated in either order.

A worker of the release before this one still reads the newest checkpoint of many threads at once with a query that was ordered by the dropped index; during a rolling update it sorts those rows and is slower, never wrong. The new release reads them with one backward index probe per thread.
