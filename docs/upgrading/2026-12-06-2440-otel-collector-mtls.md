# Chart: the OTel collector can require a client certificate (#2440, ADR-0058)

**What changes.**

- A new switch, `otelCollector.mtls.enabled`, default `false`. With it off,
  the chart renders exactly what it rendered before (a render test holds the
  collector's objects byte for byte).
- With it on, the chart:
  - issues the collector's server certificate (`elitea-otel-collector-server-tls`)
    and one client certificate per exporting component
    (`elitea-otel-collector-client-<component>`: main, scheduler,
    llm-gateway, worker, deepwiki, inventory, vector, egress-proxy) from the
    INTERNAL issuer (`certManager.issuers.internal`, or
    `otelCollector.mtls.issuerRef`). The DeepWiki and Inventory host and
    engine containers share their pod's certificate;
  - makes the collector's gRPC receiver (4317) require a client certificate
    that chains to that CA, and re-read its server certificate
    (`reloadInterval`, 1h; the client CA is read at start);
  - points every component at `https://elitea-otel-collector:4317` and sets
    `OTEL_EXPORTER_OTLP_CERTIFICATE`, `OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE`
    and `OTEL_EXPORTER_OTLP_CLIENT_KEY` to the Secret mounted at
    `otelCollector.mtls.clientMountPath` (`/etc/elitea/otel-client`);
  - keeps the plain HTTP port (4318) for elitea-main's browser-trace relay
    only (`ELITEA_TRACING_COLLECTOR_ENDPOINT`, a new elitea-main setting that
    wins over `OTEL_EXPORTER_OTLP_ENDPOINT` for the relay). The collector's
    NetworkPolicy then admits 4317 from the exporting pods and 4318 from
    elitea-main alone; the worker's, the gateway's and the egress proxy's
    egress policies admit the collector on 4317.
  - fails the render without the cert-manager API (`cert-manager.io/v1`),
    naming `certManager.issuers.create`. Rendering offline: pass
    `--api-versions cert-manager.io/v1`.
- With `global.otelEndpoint` set, the components keep exporting to it: no
  client certificate, client-certificate variables or relay override.
- With the switch on, `otelCollector.config` is re-serialised to add the TLS
  block: its comments and key order are not kept (values are).
- New keys under `otelCollector.mtls`: `enabled`, `issuerRef`, `duration`
  (2160h), `renewBefore` (720h), `reloadInterval`, `clientMountPath`,
  `defaultMode` (0444; 0440 with an `fsGroup`).

**Who is affected.** Nobody by default. Do not turn the switch on yet: the
platform's own exporters still speak OTLP/HTTP and learn OTLP/gRPC with a
client certificate in a later release (E8.6b2 and E8.6b3, which also turn the
default on). Until then an install with the switch on exports no traces.

**What to do.**

- Nothing now. When the switch is on, cert-manager renews the certificates in
  place. The collector reloads its files; an exporting pod picks up its
  renewed pair at its next restart, so roll the workloads within
  `renewBefore` of a renewal (any upgrade does).
- A sender of your own that exports to the bundled collector
  (`networkPolicies.otelCollector.extraIngressFrom`) needs a client
  certificate from the same issuer once the switch is on.
