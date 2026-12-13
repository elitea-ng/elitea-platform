# Chart: engine metrics PodMonitor endpoint, and the collector requires client certificates by default (#3649, ADR-0058)

**What changes.**

- The DeepWiki and Inventory PodMonitors (`elitea-deepwiki`,
  `elitea-inventory`) scrape a second endpoint: the engine sidecar's
  `engine-metrics` port at `/metrics`, beside the host's `admin` port. It is
  there while `<provider>.engine.metrics.enabled` is true (the default), and
  follows `monitoring.enabled` and `<provider>.metrics.podMonitor.enabled`
  like the host endpoint. Each port is scraped once. This is the "chart
  PodMonitor follows in a later release" of
  `2026-12-07-2444-vector-engine-metrics.md`.
- `otelCollector.mtls.enabled` defaults to `true` (it was `auto`). Wherever
  the bundled collector runs (`otelCollector.enabled`, on by default), its
  gRPC receiver requires a client certificate from the internal CA, and
  every component exports OTLP/gRPC over mTLS to
  `https://<collector>:4317`. The certificates come from
  `otelCollector.mtls.issuerRef`, else `certManager.issuers.internal`
  (`elitea-internal-ca`). The render **fails** without the
  `cert-manager.io/v1` API or without any issuer name; it never falls back
  to plaintext. `auto` stays accepted with its old meaning.

**Who is affected.**

- Installs with the Prometheus Operator and DeepWiki or Inventory on: the
  engine series (RPCs, model calls, memory) now reach Prometheus. Your
  scraper must already be admitted to `engine-metrics` (`monitoring.scraper`
  or `networkPolicies.metricsFrom`); it is, if it scrapes the host.
- Installs that kept the `auto` default and ran plaintext telemetry (no
  `certManager.issuers.create` and no `otelCollector.mtls.issuerRef.name`):
  on upgrade the chart issues the collector's server certificate and one
  client certificate per exporting component, and every exporting pod rolls.
  Installs that had mTLS on already render the same objects as before.
- `helm template` without a cluster, and render jobs of your own (CI,
  Argo CD config management plugins), now need
  `--api-versions cert-manager.io/v1`. Argo CD's built-in Helm renderer
  passes the cluster's API list, so a cluster with cert-manager needs
  nothing.

**What to do.**

- Make sure cert-manager is installed and the internal issuer exists:
  `certManager.issuers.create: true` (the chart creates it), the
  `elitea-internal-ca` issuer you already run for the DeepWiki, Inventory
  and gateway hops, or `otelCollector.mtls.issuerRef` naming another one.
- If you render offline, add `--api-versions cert-manager.io/v1`.
- **Rollback:** `otelCollector.mtls.enabled: false` returns plaintext
  OTLP/HTTP, exactly the objects the chart rendered with mTLS off.
  `otelCollector.mtls.enabled: auto` returns the previous default (mTLS only
  where the cert-manager API is served and the chart creates the issuer or
  `issuerRef.name` names one, else plaintext with a note in the install
  output).
- To leave the engines out of Prometheus while keeping the host endpoint,
  set `<provider>.engine.metrics.enabled: false` (the engine then opens no
  metrics port at all).
