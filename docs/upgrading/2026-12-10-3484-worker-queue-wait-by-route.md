# Worker: command queue wait by route; toolkit claims counted (#3484, ADR-0058)

**What changes.**

- `elitea_worker_command_queue_wait_seconds` gains the label `route`:
  `validate`, `agent`, `index` (the command stream the claim came through),
  or `other` for a stream outside the contract. Every route's series exists
  at zero from the first scrape.
- The claim of a toolkit read, a configuration validation or an index ingest
  is now counted in `elitea_worker_commands_claimed_total` and
  `elitea_worker_command_claim_failures_total`, and its wait in the
  histogram. Before, only agent runs were counted, so a worker that serves the
  validate or index route showed no claims at all.
- The "Wait to claim" panel of `workers-and-sandbox.json` is now "Wait to
  claim by route", p50 and p95 per route.
- The chart's `EliteaCommandQueueWait` alert is evaluated per route
  (`sum by (le, route)`) and carries the `route` label: a slow index backlog
  fires for `route="index"` and no longer hides behind (or pages for) fast
  agent claims. The threshold (`monitoring.alerts.queueLag.waitSeconds`, 60)
  and the window are unchanged.

**Who is affected.**

- A query or recording rule of your own over the queue wait without
  aggregation now returns one series per route: add `sum by (le)` (or
  `by (le, route)`) before `histogram_quantile`.
- The claims counter of a worker on the validate or index route rises from
  zero: an alert of your own on "no claims" may need its threshold revisited.

- An Alertmanager route or silence that matches `EliteaCommandQueueWait` by
  its labels: the alert now also has `route`; one alert may fire per route.

**What to do.** Review your own queries over the two series above. If long
index waits are normal during a reindex, raise
`monitoring.alerts.queueLag.waitSeconds`; the dashboards need nothing.
