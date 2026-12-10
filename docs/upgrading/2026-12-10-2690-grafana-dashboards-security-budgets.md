# Chart: security signals and NATS and PostgreSQL budget Grafana dashboards (#2690, ADR-0058)

**What changes.**

- Two more dashboards under `deploy/helm/elitea/files/dashboards/`, shipped
  by `monitoring.dashboards` (off by default) as the ConfigMaps
  `elitea-dashboard-security-signals` and
  `elitea-dashboard-nats-postgres-budgets`:
  - `security-signals.json`: signals by category, type, severity and
    confidence, by component and disposition; dropped, reconciled and capped
    signals and ingest lag; the gateway's signal publishing; audit export
    deliveries, failures and dead letters; breaker trips and active
    suspensions. It links the agent runs dashboard for the export lag and
    backlog.
  - `nats-postgres-budgets.json`: PostgreSQL pool use per pool against each
    pool's maximum (the worker's `agentstate` pool exports none) and against the chart's connection budget, acquire waits;
    NATS client connections against the server limit, stream bytes against
    each stream's byte limit, and the runtime command streams' messages.
- No values key is added or renamed.

**Who is affected.**

- A release with `monitoring.dashboards.enabled: true`: the upgrade adds the
  two ConfigMaps, and your Grafana sidecar loads two more dashboards.
- A release with the dashboards off (the default): nothing changes.

**What to do.**

- To keep either out, set `monitoring.dashboards.select.security-signals: false`
  or `monitoring.dashboards.select.nats-postgres-budgets: false`.
- The connection budget line is a dashboard variable, not a series: type
  `postgresql.maxConnections` minus `postgresql.reservedConnections` from
  your values (digits only; empty, the default, hides the line) into
  **PostgreSQL connection budget**, or open the dashboard
  with `?var-pg_connection_budget=<number>` in a bookmarked link (a
  dashboard the sidecar provisions resets its variables on reload).
- The NATS panels read the chart's NATS exporter (`nats.promExporter`, on
  by default): its PodMonitor (`nats.metrics.podMonitor`, which follows
  `monitoring.enabled`) scrapes it where the Prometheus Operator runs;
  elsewhere scrape port 7777 yourself.
