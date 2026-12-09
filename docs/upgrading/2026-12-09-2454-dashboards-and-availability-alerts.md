# Chart: Grafana dashboards and availability and latency alerts (#2454, #2455, ADR-0058)

**What changes.**

- New block `monitoring.dashboards` (off by default): every dashboard under
  `deploy/helm/elitea/files/dashboards/` except `agent-runs.json` renders as
  one ConfigMap `elitea-dashboard-<name>` labelled `grafana_dashboard: "1"`,
  for a Grafana dashboard sidecar. The first one is the platform overview
  (`platform-overview.json`): API availability and latency, sign-in
  refusals, chat time to first token and agent run outcomes. Keys:
  `enabled` (default `false`), `labels`, `annotations` and `select` (a map
  of dashboard name to `false` to leave one out). The agent runs dashboard
  keeps `main.grafanaDashboard` and does not change.
- New block `monitoring.alerts` (on by default): one PrometheusRule,
  `elitea-availability-alerts`, with `EliteaApiAvailabilityBurn`,
  `EliteaApiDown`, `EliteaApiLatencyBurn`, `EliteaRunFailureRate`,
  `EliteaCommandQueuePending`, `EliteaCommandQueueWait`,
  `EliteaProviderErrorRate`, `EliteaGatewayServerErrors` and (off by
  default) `EliteaCertificateExpiringSoon`. Each rule renders only where the
  Prometheus Operator API is served, `monitoring.enabled` is true and its
  source is scraped. Thresholds are values (`availability`, `latency`,
  `runFailures`, `queueLag`, `providerErrors`, `certificateExpiry`), and
  each alert links its section of the new
  [Operations alerts runbook](https://elitea-ng.github.io/elitea-platform/deployment/operations-alerts-runbook/).
  The API rules and panels read only elitea-main's container
  (`container="elitea-main"`, a target label the Prometheus Operator adds);
  the other Go servers export the same `http_server_*` families.

**Who is affected.**

- A cluster without the Prometheus Operator API: nothing changes. The
  dashboards render only when you turn them on.
- A cluster with the Operator API and the chart's PodMonitors on (the
  default): the upgrade adds the PrometheusRule `elitea-availability-alerts`.
  Your Prometheus loads it if its rule selector matches the rule's labels;
  the critical `EliteaApiAvailabilityBurn` and `EliteaApiDown` then reach
  your Alertmanager.
- A values file with `monitoring.enabled: false`: no rule is added.

**What to do.**

- Route the new alerts: `severity` and `component` are their labels. If your
  Prometheus selects rules by a label, add it with `monitoring.alerts.labels`.
- To keep the rule out, set `monitoring.alerts.enabled: false`; to drop one
  alert, set its `enabled: false` (for example
  `monitoring.alerts.latency.enabled: false`).
- `monitoring.alerts.latency.thresholdSeconds` must be a bucket bound of
  elitea-main's request duration histogram (0.005 to 60 seconds); another
  value fails the render, naming the key.
- `monitoring.alerts.latency.excludeRoutes` is matched against the whole
  route pattern. The default leaves out whole path segments (`events`,
  `mcp`, `*_stream`, `predict*`); anchor your own value the same way, or it
  can leave out routes such as `assets`.
- Certificate expiry: scrape cert-manager's controller metrics, then set
  `monitoring.alerts.certificateExpiry.enabled: true` and, to keep the rule
  to your release, `matchers: 'namespace="<your namespace>"'`.
- Dashboards: with a Grafana dashboard sidecar, set
  `monitoring.dashboards.enabled: true` (and the label your sidecar selects
  in `monitoring.dashboards.labels`).
