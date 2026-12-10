# Chart: LLM gateway and workers and sandbox Grafana dashboards (#2689, ADR-0058)

**What changes.**

- Two more dashboards under `deploy/helm/elitea/files/dashboards/`, shipped
  by `monitoring.dashboards` (off by default) as the ConfigMaps
  `elitea-dashboard-llm-gateway` and `elitea-dashboard-workers-and-sandbox`:
  - `llm-gateway.json`: `/llm` requests and errors by route class, provider
    and model, provider latency, tokens by provider and model, time to first
    token by provider, refusals by reason, guardrail outcomes and latency.
  - `workers-and-sandbox.json`: pending commands per runtime command stream,
    the wait to claim, claims, run duration and outcomes, tool call outcomes,
    sandbox starts and failures, and the sandbox supervisor's active
    sandboxes, request errors, start duration, start failures and restarts.
- No values key is added or renamed.

**Who is affected.**

- A release with `monitoring.dashboards.enabled: true`: the upgrade adds the
  two ConfigMaps, and your Grafana sidecar loads two more dashboards.
- A release with the dashboards off (the default): nothing changes.

**What to do.**

- To keep either out, set `monitoring.dashboards.select.llm-gateway: false`
  or `monitoring.dashboards.select.workers-and-sandbox: false`.
- The queue depth panel reads the NATS exporter: the chart's PodMonitor of
  the exporter (`nats.metrics.podMonitor`, which follows
  `monitoring.enabled`) scrapes it where the Prometheus Operator runs.
- The supervisor panels read the supervisor's metrics port
  (`sandboxKubernetes.supervisor.metrics`, on by default). Its PodMonitor
  (`sandboxKubernetes.supervisor.metrics.podMonitor`, which follows
  `monitoring.enabled`) scrapes it where the Prometheus Operator runs; the
  NetworkPolicy admits `monitoring.scraper` on that port. Without the
  Operator, scrape the pods' `metrics` port yourself.
