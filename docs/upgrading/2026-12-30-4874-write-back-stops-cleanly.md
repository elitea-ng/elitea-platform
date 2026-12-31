# The budget write-back stops cleanly on SIGTERM and an alert reports a detached drain (ADR-0078, #4874)

**What changed.** When the scheduler is stopped (a rollout, a node drain, `docker compose stop`), the budget write-back consumer now finishes the group of spend deltas it is applying, and acknowledges it, before the scheduler closes NATS and its database pool. A group that has not begun is handed back to the stream at once. Before, the close could cut a transaction in the middle; the database rolled it back and the stream delivered the deltas again, so no spend was lost or counted twice, but the work was thrown away. That is still the guarantee if the wait runs out. The wait is at most 22 seconds.

The scheduler now writes the gauge `budget_writeback_detached_seconds` (seconds since the consumer was last attached to its stream; `0` while attached; not written when the write-back is disabled), and the chart's PrometheusRule has a new alert, `EliteaBudgetWriteBackDetached`, which fires when it is above 300 seconds. It needs the Prometheus Operator and a scrape path, like the two existing write-back alerts.

**Who is affected.** Operators who run the scheduler with the budget write-back. Nothing changes in the settings of the chart: `scheduler.terminationGracePeriodSeconds` stays 30, which covers the 22 second wait. The two compose files now give the scheduler `stop_grace_period: 30s` (it was Docker's default of 10 s). If you run the scheduler yourself, give it at least 30 seconds between SIGTERM and SIGKILL.

**What to do.** Nothing. If you have your own alert rules, you can add one on `budget_writeback_detached_seconds > 300`.
