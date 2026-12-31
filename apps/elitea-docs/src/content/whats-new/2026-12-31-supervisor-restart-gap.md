---
date: 2026-12-31
---
## The sandbox supervisor is found ready sooner after a restart, and the restart can be measured

When the sandbox supervisor restarts, no code run starts until it is ready again. The supervisor is still one pod, which stops before the next one starts, so two supervisors never run together. It is now checked every second while it starts and every 2 seconds after, so it takes part in the work again within a few seconds of listening. A run that arrives during a restart asks again after half a second, then waits longer each time, and runs when the supervisor is back; it fails only if its own time limit ends first.

Each stop writes the number of runs it ended (`jobs_aborted`) and each listener writes the time it took to start (`since_start_ms`). The scaling guide has a table of the steps of a restart and the queries that read the gap and the runs lost in a load test.
