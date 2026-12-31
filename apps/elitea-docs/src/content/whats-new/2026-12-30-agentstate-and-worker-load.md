---
date: 2026-12-30
---
## Lighter load on the database and a gentler worker fleet

The agent worker puts less load on the AgentState database. Its connections work behind PgBouncer in transaction mode, a recent connection is not tested again at every checkout, an event that changes no session state no longer rewrites the session row, and a repeated event is recognised by a stored digest instead of by comparing its payload. The size checks of a long session no longer read its events. Two indexes that repeated the order of a unique constraint are dropped, so every checkpoint and every event is cheaper to write. A short outage of the main service no longer ends a running agent: the worker waits and tries again while its lease is still valid. The chart slows the worker's scale-down and keeps the cluster autoscaler from moving worker pods. Operators find the details in the upgrade notes and in the scaling guide.
