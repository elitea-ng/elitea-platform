# Security signals: failed sign-in burst and egress refusal spike alerts (#2643, ADR-0058)

**What changes.**

- Two more alerts in the PrometheusRule `<release>-security-signals`
  (`templates/main/security-signals-monitoring.yaml`), over the signal
  counter `elitea_security_signals_total` elitea-main already serves:
  - `EliteaAuthFailureBurst`: the detection rule `derived.authn_burst`
    fired within `main.securitySignalAlerts.authFailureBurst.window`
    (default `10m`). It fires on the first derived signal, also for a series
    that appears late, and not on a scrape gap. The rule ships with E2.8
    (#2367): until then the alert has no data and never fires. A request
    without any credential raises no signal, so the alert does not detect
    signed-out traffic.
  - `EliteaEgressRefusalSpike`: more than
    `main.securitySignalAlerts.egressRefusalSpike.above` (default `50`)
    egress refusal signals (`category="egress"`) per
    `main.securitySignalAlerts.egressRefusalSpike.window` (default `10m`),
    platform-wide. No data until the E3 egress producers ship.
- Both are `warning` and carry a `runbook_url` into
  `deployment/security-signals-runbook`.
- `values.schema.json` types the new keys: a window must be a Prometheus
  duration and `above` a whole number of at least 1.

**Who is affected.** Installs with the Prometheus Operator where elitea-main's
metrics port is scraped: the rule gains two alerts on upgrade. No migration,
no environment variable, no API change.

**What to do.** Nothing to keep the defaults, which are conservative policy
choices. To change them, set the values above (see *Tune the thresholds* on
the runbook page). To not ship any signal alert, set
`main.securitySignalAlerts.enabled=false`.
