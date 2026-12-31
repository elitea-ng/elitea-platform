-- Two indexes repeat the column list of a UNIQUE constraint with the last
-- column descending: agent_graph_checkpoints_thread_order_idx (0001) beside
-- UNIQUE (..., thread_id, save_ordinal), and agent_session_events_order_idx
-- (0002) beside UNIQUE (..., session_id, event_ordinal). A btree is read
-- backwards as well as forwards, so each query that wants the newest row first
-- is served by the constraint's index (the planner picks it already on a table
-- with a million rows); the second index only costs write time, log volume and
-- space on every checkpoint and every event (ADR-0074, issue 4838).
--
-- The ledgered runner wraps the file in one transaction, so a drop that lets
-- readers and writers go on is not possible: each DROP INDEX takes the table
-- lock exclusively, for a moment (a catalog change, no data is read). The
-- lock_timeout bounds the wait for it: when a busy table does not give the
-- lock in 5 seconds the migration stops without a change and runs again at the
-- next start; while it waits, new statements on that table wait behind it. No data changes. Idempotent. No BEGIN/COMMIT.
SELECT set_config('lock_timeout', '5s', true);

DROP INDEX IF EXISTS elitea_runtime.agent_graph_checkpoints_thread_order_idx;
DROP INDEX IF EXISTS elitea_runtime.agent_session_events_order_idx;
