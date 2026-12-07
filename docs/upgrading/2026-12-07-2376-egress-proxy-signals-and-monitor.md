# Egress proxy: refusal signals while the run is live, and a PodMonitor (#2376, ADR-0058)

**What changes.**

- The egress proxy now reports each refusal reason as a security signal
  while the run is live, one per refusal reason per run per minute with its
  count, through a new method `ReportSignals` of the existing
  `EgressAuditService` on Main's control listener. The types are
  `egress.host_refused`, `egress.volume_limit` and `egress.token_invalid`.
  The connection, the client certificate and `ELITEA_EGRESS_AUDIT_CLIENTS`
  are the ones the run summaries already use: nothing new to configure. The
  run summaries and the per-turn audit event are unchanged.
- New chart keys: `egressProxy.metrics.podMonitor.enabled` (default `true`),
  `egressProxy.metrics.podMonitor.interval` (default `30s`) and
  `egressProxy.metrics.podMonitor.labels` (default `{}`). The PodMonitor
  scrapes `/metrics` on the proxy's `admin` port and renders only when the
  cluster serves the Prometheus Operator API (`monitoring.coreos.com/v1`),
  the proxy is on, and the scrape can pass: the proxy's NetworkPolicy is off,
  or `egressProxy.networkPolicy.adminFrom` (or `networkPolicies.probeFrom`)
  names a peer.
- New proxy gauges: `egress_proxy_signals_delivered`,
  `egress_proxy_signals_dropped`, `egress_proxy_signal_overflow` and
  `egress_proxy_signal_unkeyed`. The existing
  `egress_proxy_audit_reports_delivered` and `_dropped` keep counting run
  summaries only.

**Who is affected.** Deployments with `egressProxy.enabled: true`. With the
Prometheus Operator installed and an admin peer named, the chart now renders
a PodMonitor for the proxy.

**What to do.**

- Roll Main before the proxy. An older Main has no `ReportSignals`: the
  proxy drops its signals and counts them on `egress_proxy_signals_dropped`
  until Main is upgraded; its refusals and run summaries are not affected.
- With the Prometheus Operator, add your Prometheus pods to
  `egressProxy.networkPolicy.adminFrom`: the proxy's NetworkPolicy admits the
  admin port only from that list, and with no peer named the chart renders
  no PodMonitor (rather than a target that is always down).
  Set `egressProxy.metrics.podMonitor.labels` to the labels your Prometheus
  selects PodMonitors by, or turn the monitor off with
  `egressProxy.metrics.podMonitor.enabled: false`.
