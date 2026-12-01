# Break-glass alert rules and a new gauge (#2605, ADR-0059 R2.10b)

**What changed.**

- elitea-main reports a new gauge on its metrics listener (port `9464`):
  `elitea_admin_elevation_reviews_overdue`, the ended break-glass elevations
  whose review is past its review time. It is read from PostgreSQL at each
  scrape, like `elitea_admin_elevations_active`, and
  `elitea_admin_elevations_read_ok` now covers both gauges.
- **New PrometheusRule, on by default.** Where the Prometheus Operator API
  exists and Main's metrics port is scraped (the safety or audit export
  `PodMonitor`), the chart renders a `PrometheusRule` (`elitea-main-break-glass` for the release name `elitea`) with
  three alerts: `EliteaBreakGlassActive` (`critical`, an elevation is
  active), `EliteaBreakGlassReviewOverdue` (`warning`, a review is overdue)
  and `EliteaBreakGlassMetricsUnreadable` (`warning`, a replica could not
  read the gauges for 10 minutes, so the other two cannot fire). Every
  use of break-glass, including the quarterly drill, now pages the route that
  takes `severity: critical`.
- New chart keys `main.breakGlass.alerts.enabled` (default `true`) and
  `main.breakGlass.alerts.labels` (extra labels on the rule, for a Prometheus
  `ruleSelector`).

**No migration.**

**Who is affected.** Operators with the Prometheus Operator: route the alerts
to the on-call through a route that does not depend on the identity provider,
or set `main.breakGlass.alerts.enabled: false` and load your own rules. See
the [break-glass runbook](../../apps/elitea-docs/src/content/docs/deployment/break-glass-runbook.mdx#alerts).

**Rollback.** The previous chart removes the PrometheusRule; the previous
Main does not report the overdue gauge.
