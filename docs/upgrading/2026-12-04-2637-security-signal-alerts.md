# Security signals: base alerts and the runbook (#2637, ADR-0058)

**What changes.**

- New chart template `templates/main/security-signals-monitoring.yaml`: a
  PrometheusRule `<release>-security-signals` with four alerts over the
  signal metrics elitea-main serves on its metrics port:
  `EliteaSecuritySignalHighSeverity` (a `high` or `critical` signal of
  `medium` or `high` confidence in 5 minutes; `low` confidence never
  counts), `EliteaSecuritySignalsDropped` (a signal lost before the ledger
  or refused by ingest; shutdown drops only above
  `dropped.shutdownAbove`), `EliteaSecuritySignalIngestLag` (the oldest waiting
  signal is older than 300 seconds for 5 minutes) and
  `EliteaSecuritySignalsReconciled` (reconciled signals keep arriving for 2
  hours; the burst after an upgrade or a NATS outage does not fire it). All
  four are `warning`.
- It renders only where the Prometheus Operator API exists and something
  already scrapes elitea-main's metrics port (the runtime safety PodMonitor
  or the audit export's). It adds no PodMonitor.
- Every alert has a `runbook_url` annotation into the new docs page
  `deployment/security-signals-runbook`.
- New values under `main.securitySignalAlerts`: `enabled` (default `true`),
  `labels`, `runbookUrl` (empty: the page under `global.publicUrl`, else the
  public docs site), `highSeverity.window` (`5m`), `dropped.window` (`10m`),
  `dropped.shutdownAbove` (`10`),
  `ingestLag.seconds` (`300`) and `ingestLag.for` (`5m`),
  `reconciled.window` (`30m`), `reconciled.above` (`0`) and
  `reconciled.for` (`2h`).

**Who is affected.** Installs with the Prometheus Operator: a new
PrometheusRule appears on upgrade. No migration, no environment variable,
no API change.

**What to do.** Add the labels your Prometheus selects rules by to
`main.securitySignalAlerts.labels`, and route the alerts to your on-call. To
not ship them, set `main.securitySignalAlerts.enabled=false`.
