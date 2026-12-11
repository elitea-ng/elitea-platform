# Third-party images: OpenBao 2.7, OpenTelemetry Collector 0.166, NATS 2.15 and others (#3525)

**What changes.** The pinned third-party images move to their latest stable
releases, in the chart, the compose stacks, CI and the eng-runner image:

| Image | Was | Now |
|---|---|---|
| `quay.io/openbao/openbao` (compose and CI only) | 2.4.1 | 2.7.3 |
| `otel/opentelemetry-collector-contrib` (`otelCollector.image.tag`) | 0.114.0 | 0.166.0 |
| `nats` (`nats.container.image.tag`, both profiles) | 2.12.0 | 2.15.3 |
| `natsio/nats-box` (`natsBootstrap.image.tag`; natscli) | 0.19.7 (0.4.0) | 0.20.2 (0.5.1) |
| `qdrant/qdrant` (`qdrant.image.tag`) and the qdrant chart | v1.19.2, chart 1.19.2 | v1.20.3, chart 1.20.3 |
| `edoburu/pgbouncer` (`pgbouncer.image.tag`) | v1.25.2-p0 | v1.26.1-p0 |
| `python:3.12.x-slim-trixie` (mocks, `nats-health`, the sandbox runtime installer by digest) | 3.12.14 | 3.12.16 |
| `postgres` in the ETL acceptance stack, by digest | 18.4 | 18.7 |

The upstream NATS chart stays at 1.3.9. Its server image is set by
`nats.container.image.tag`, so the server is 2.15.3 either way.

**OpenTelemetry Collector.** The collector's `otlp` and `otlphttp` exporters
were renamed `otlp_grpc` and `otlp_http` in 0.144. The old names are
deprecated aliases: they still work, but the collector logs a warning on every
start. The configuration the chart generates from `otelCollector.exporters`
now names its exporters `otlp_grpc/<name>` and `otlp_http/<name>` (it was
`otlp/<name>` and `otlphttp/<name>`). The `otlp` receiver keeps its name.
Nothing else the chart generates changed: `memory_limiter`, `batch`, `debug`,
`nop` and the mTLS block on the gRPC receiver validate and run unchanged on
0.166.0.

**OpenBao.** The chart does not run OpenBao; this matters only to the compose
and CI fixtures and to operators who run OpenBao themselves next to the
platform. Since 2.6 the image runs as the `openbao` user, not root, even with
the entrypoint script replaced; the `-dev-tls` fixtures now run `bao` as root
(`user: "0:0"`) so it can write the bind-mounted certificate directory. The
KV v2, JWT auth, mount and ACL policy APIs Elitea calls are unchanged (the
secret store's OpenBao integration tests pass against 2.7.3).

**Who is affected.**

- Installs that set `otelCollector.config` (their own collector
  configuration) and pin their own collector image to 0.166.0, or any release
  from 0.144 on.
- Installs that pin their own image tag for any of the components above
  (`*.image.tag` overrides): those keep the old release.
- Operators who run their own OpenBao and upgrade it to 2.6 or later.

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
- If you run OpenBao 2.6 or later yourself: the container runs as `openbao`.
  A `-dev-tls-cert-dir`, a `file` storage path or a plugin directory on a host
  mount must be writable by that user, or run the container as root. OpenBao
  2.7 removed the `file` storage backend and the built-in LDAP, Kerberos and
  RADIUS auth methods; the platform uses none of them (KV v2 and JWT auth).
- NATS 2.15 gives a new stream a default limit of 1000 consumers. The
  platform's consumers are fixed durable names, far below it; set
  `max_consumers` only if your own tools create many consumers on one stream.
- PgBouncer 1.26 tracks `search_path` and `default_transaction_read_only` as
  session parameters. The platform sets `search_path` per transaction
  (`set_config(..., true)`), which is not affected.
- Qdrant 1.20 needs no data migration; take a snapshot before you upgrade, as
  for any Qdrant release. `qdrant-client` 1.20.0 (elitea-vector) matches the
  server.
- The pods of the collector, NATS, the NATS bootstrap Job, Qdrant and
  PgBouncer roll once on upgrade (their image changed).
