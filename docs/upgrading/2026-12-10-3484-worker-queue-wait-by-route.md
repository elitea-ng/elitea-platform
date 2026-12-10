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
- The chart's `EliteaCommandQueueWait` alert is unchanged: it sums the routes
  (`sum by (le)`), so it still fires on the p95 over every claimed command.

**Who is affected.**

- A query or recording rule of your own over the queue wait without
  aggregation now returns one series per route: add `sum by (le)` (or
  `by (le, route)`) before `histogram_quantile`.
- The claims counter of a worker on the validate or index route rises from
  zero: an alert of your own on "no claims" may need its threshold revisited.

**What to do.** Review your own queries over the two series above; the
chart's rules and dashboards need nothing.
