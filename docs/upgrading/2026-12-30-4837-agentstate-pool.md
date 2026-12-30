# Worker: the AgentState pool sends unnamed statements and skips a test per checkout (#4837)

**What changed.** The worker's AgentState connections no longer keep named (prepared) statements, so the pool works behind PgBouncer in transaction mode. A connection used a moment ago is handed out without a test round trip, and a transaction that finds its connection closed begins again on another one. The worker has three new series on its metrics port: `db_pool_acquire_wait_seconds`, `db_pool_acquired_connections`, and the existing pool gauges stay. An event that changes no session state no longer reads and rewrites the session row.

**Who is affected.** Operators who read the worker's pool metrics, and installations that put PgBouncer in front of the AgentState database.

**What to do.** Nothing. The main service and the workers can be updated in either order. Behind PgBouncer, keep `pool_mode = transaction`; `max_prepared_statements` is no longer needed for the worker.
