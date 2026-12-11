# Third-party images: OpenTelemetry Collector 0.166, nats-box 0.20, PgBouncer 1.26 and others (#3525)

**What changes.** The pinned third-party images move to their latest stable
releases, in the chart, the compose stacks and CI:

| Image | Was | Now |
|---|---|---|
| `otel/opentelemetry-collector-contrib` (`otelCollector.image.tag`) | 0.114.0 | 0.166.0 |
| `natsio/nats-box` (`natsBootstrap.image.tag`; natscli) | 0.19.7 (0.4.0) | 0.20.2 (0.5.1) |
| `edoburu/pgbouncer` (`pgbouncer.image.tag`) | v1.25.2-p0 | v1.26.1-p0 |
| `python:3.12.x-slim-trixie` (mocks, `nats-health`, the sandbox runtime installer by digest) | 3.12.14 | 3.12.16 |
| `postgres` in the ETL acceptance stack, by digest | 18.4 | 18.7 |

**Deferred: NATS server 2.15.3, Qdrant 1.20.3 and OpenBao 2.7.3.** These stay
at 2.12.0, v1.19.2 and 2.4.1. CI's self-hosted pool runs those servers as
binaries from its own image, and CI checks that the two versions match. The
next pool image carries the new binaries, and the pins move once that image
is in use (#3527). That change brings its own upgrade note.

**OpenTelemetry Collector.** The collector's `otlp` and `otlphttp` exporters
were renamed `otlp_grpc` and `otlp_http` in 0.144. The old names are
deprecated aliases: they still work, but the collector logs a warning on every
start. The configuration the chart generates from `otelCollector.exporters`
now names its exporters `otlp_grpc/<name>` and `otlp_http/<name>` (it was
`otlp/<name>` and `otlphttp/<name>`). The `otlp` receiver keeps its name.
Nothing else the chart generates changed: `memory_limiter`, `batch`, `debug`,
`nop` and the mTLS block on the gRPC receiver validate and run unchanged on
0.166.0.

**Who is affected.**

- Installs that set `otelCollector.config` (their own collector
  configuration) and pin their own collector image to 0.166.0, or any release
  from 0.144 on.
- Installs that pin their own image tag for any of the components above
  (`*.image.tag` overrides): those keep the old release.

**What to do.**

- If you set `otelCollector.config`: rename `otlp/<name>` exporters to
  `otlp_grpc/<name>` and `otlphttp/<name>` to `otlp_http/<name>`, in
  `exporters` and in every pipeline that lists them. The old names still work
  on 0.166.0, with a deprecation warning. Other keys whose names changed
  between 0.114 and 0.166, if your configuration uses them:
  - `confighttp` client keys `max_idle_conns`, `max_idle_conns_per_host`,
    `idle_conn_timeout` and `disable_keep_alives` moved under `keepalive::`
    (deprecated 0.160, removed 0.165).
  - `confighttp` server keys `idle_timeout` and `keep_alives_enabled` moved
    under `keepalive::` (0.160).
  - The `batcher` block of exporters is gone; use `sending_queue::batch`
    (0.130, and earlier per exporter).
  - `sending_queue::blocking` is gone; use `sending_queue::block_on_overflow`
    (0.129).
  - Internal metrics: the memory limiter's metrics are
    `otelcol_processor_memory_limiter_*` (0.155), and `service_name`,
    `service_instance_id` and `service_version` are no longer labels on every
    internal metric (0.149). Update dashboards that read them.

  Check your file with `otelcol-contrib validate --config=<file>` on the new
  image before you roll.
- The collector's `batch` processor is deprecated from 0.167 (after this
  release) in favour of exporter-side batching. Nothing to do now.
- PgBouncer 1.26 tracks `search_path` and `default_transaction_read_only` as
  session parameters. The platform sets `search_path` per transaction
  (`set_config(..., true)`), which is not affected.
- The collector and PgBouncer pods and the NATS bootstrap Job roll once on
  upgrade (their image changed).
