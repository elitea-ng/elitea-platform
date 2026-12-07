# Chart: the agent worker serves Prometheus metrics (#2443, ADR-0058)

**What changes.**

- The worker serves `GET /metrics` (the Prometheus text format) on its pod
  address, port `worker.metrics.port` (default `9464`), through the new
  worker setting `ELITEA_WORKER_METRICS_ADDR` (unset: no listener). The
  series: commands claimed and claim failures, the queue wait (stream
  publication to claim), run duration by outcome class, tool calls by tool
  class and outcome class, sandbox starts and sandbox failures by reason.
  No series carries a user, project, run, execution, tenant or agent label.
- The worker Deployment gains a `metrics` container port and the
  `ELITEA_POD_IP` / `ELITEA_WORKER_METRICS_ADDR` variables, so the worker
  pods roll on upgrade.
- The worker's NetworkPolicy admits that port from
  `networkPolicies.metricsFrom` and nothing else. With `metricsFrom` empty
  (the default) the worker still admits no inbound connection.
- New keys: `worker.metrics.enabled` (default `true`) and
  `worker.metrics.port` (1 to 65535).

**Who is affected.** Every install with the worker on: one rollout of the
worker on upgrade. Nothing scrapes the port until you allow a scraper.

**What to do.**

- To scrape it, add your Prometheus to `networkPolicies.metricsFrom` (the
  same list that already admits it to the scheduler and gateway health
  ports) and point a PodMonitor or scrape job at the `metrics` port of pods
  labelled `app.kubernetes.io/component=worker`. A chart PodMonitor follows
  in a later release.
- To keep the port closed, set `worker.metrics.enabled: false`.
