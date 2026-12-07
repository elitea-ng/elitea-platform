# Chart: one monitoring switch and a PodMonitor for every component (#2452, ADR-0058)

**What changes.**

- New top-level block `monitoring`:
  - `monitoring.enabled` (default `true`) turns every PodMonitor of the
    chart on or off. A PodMonitor still renders only where the Prometheus
    Operator's `monitoring.coreos.com/v1` API is served.
  - `monitoring.scraper` (default `[]`) is a list of NetworkPolicyPeer
    entries for your Prometheus pods. The chart adds it to the peers of
    every metrics port's NetworkPolicy rule, after the component's own list,
    and to no other port.
- New PodMonitors: `elitea-worker` (port `metrics`), `elitea-vector` (port
  `health`), `elitea-sandbox-supervisor` (port `metrics`) and `elitea-nats`
  (the exporter's port `prom-metrics`). The egress proxy's PodMonitor now
  follows the switch too.
- The component keys `<component>.metrics.podMonitor.enabled` (and
  `main.safetyAlerts.podMonitor.enabled`,
  `main.auditExport.metrics.podMonitor.enabled`) now default to `null`:
  `null` follows `monitoring.enabled`, and `true` or `false` wins over it.
  New keys of the same form: `worker.metrics.podMonitor`,
  `vector.metrics.podMonitor`,
  `sandboxKubernetes.supervisor.metrics.podMonitor` and
  `nats.metrics.podMonitor`.
- A new guard: with `monitoring.enabled` true, `networkPolicies.enabled`
  true, the Operator API served and at least one PodMonitor on, the render
  stops when no scraper is named. `monitoring.scraper`,
  `networkPolicies.metricsFrom`, `networkPolicies.main.metricsFrom` and
  (while the egress proxy runs) `egressProxy.networkPolicy.adminFrom` each
  name one.
- The switch also decides whether a component counts as scraped for the
  alert rules and for a `keda-prometheus` autoscaling source. With
  `monitoring.enabled: false`, a component whose `podMonitor.enabled` is
  unset is not scraped unless `metrics.scrapeAnnotations` or
  `metrics.scrapedExternally` is true: its alert rules are not rendered,
  and a `keda-prometheus` source is refused.
- With the NATS exporter scraped by the new PodMonitor, the gateway's
  `EliteaSecuritySignalStreamNearlyFull` alert now renders by default.

**Who is affected.**

- A cluster without the Operator API: nothing changes. The rendered
  manifests are the same bytes.
- A cluster with the Operator API: the existing PodMonitors render the same
  bytes. The new PodMonitors are added, and the gateway's stream alert is
  added to its PrometheusRule.
- A cluster with the Operator API, the chart's NetworkPolicies on and no
  `networkPolicies.metricsFrom`: the upgrade stops at the new guard. Before
  this change, each PodMonitor there was a target that Prometheus could not
  reach.
- A values file that sets `nats.promExporter.podMonitor.enabled: true` (the
  upstream chart's PodMonitor): that PodMonitor stays, and the chart's
  `elitea-nats` PodMonitor does not render beside it.

**What to do.**

- Name your Prometheus pods once:

  ```yaml
  monitoring:
    scraper:
      - namespaceSelector:
          matchLabels:
            kubernetes.io/metadata.name: monitoring
        podSelector:
          matchLabels:
            app.kubernetes.io/name: prometheus
  ```

  You can then remove the same peers from `networkPolicies.metricsFrom`,
  `networkPolicies.main.metricsFrom` and `egressProxy.networkPolicy.adminFrom`
  if you added them only for Prometheus. The old lists keep working.
- To keep the PodMonitors you had before and no new ones, set
  `monitoring.enabled: false` and set `podMonitor.enabled: true` on the
  components you want. A component you scrape in your own way keeps its
  alert rules and `keda-prometheus` source only with
  `metrics.scrapedExternally: true` (or `scrapeAnnotations: true`).
- To keep the gateway's stream alert out, set
  `nats.metrics.podMonitor.enabled: false` (and do not set
  `streamNearlyFull.exporterScrapedExternally`).
