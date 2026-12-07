# Collector pipelines from values, and no debug exporter by default (#2453, ADR-0058)

**What changes.**

- The chart generates the OpenTelemetry Collector's configuration from
  values. `otelCollector.config` now defaults to empty; set, it still
  replaces the generated configuration entirely.
- The generated configuration has the `memory_limiter` and `batch`
  processors and the pipelines `traces` (always), `metrics` and `logs` (each
  only while an exporter lists it).
- The `debug` exporter is in no default pipeline. It wrote every span in
  detail to the collector's log. With no exporter configured, the traces
  pipeline now ends in `nop`: the collector accepts the services' spans and
  keeps nothing. `otelCollector.debug.enabled: true` puts `debug` back on the
  traces pipeline for troubleshooting.
- New values: `otelCollector.exporters` (named OTLP exporters: `protocol`,
  `endpoint`, `signals`, `headers` from Secrets, `tls`, `settings`),
  `otelCollector.memoryLimiter` and `otelCollector.debug`. A header value is
  read from its Secret into an environment variable of the collector and
  never appears in the ConfigMap; an inline header value is refused.
- `deploy/otel-collector-config.yaml` (the compose stacks) has the same
  pipeline names and processors, and keeps `debug` as its only exporter.

**Who is affected.** Installs that read spans from the collector's log, and
installs that set `otelCollector.config`.

**What to do.**

- To keep traces, name your backend in `otelCollector.exporters` (see
  *Collector pipelines and exporters* in the configuration guide). If you
  replaced `otelCollector.config` only to add an exporter, move that exporter
  to `otelCollector.exporters` and remove `otelCollector.config`: your copy
  keeps the old pipeline and its `debug` exporter.
- If you read spans from the collector's log, set
  `otelCollector.debug.enabled: true` while you need it.
- An exporter without a `tls` block connects with TLS. For a backend that
  listens without TLS (an in-cluster Tempo or Jaeger on 4317), set
  `tls: {insecure: true}`.
- A header value is read when the collector starts: after rotating its
  Secret, run `kubectl rollout restart deployment/elitea-otel-collector`
  (or your `otelCollector.fullnameOverride`).
- The collector pod rolls once on upgrade (its configuration changed).
