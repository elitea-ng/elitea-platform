# Security signals: a second stream for high-volume gateway signals (#2569, ADR-0058)

**What changes.**

- The NATS bootstrap Job creates a second stream in the `GATEWAY`
  account, `GATEWAY_SECURITY_SIGNALS_VOLUME` (subjects
  `gateway.security.volume.v1.*`, file storage, discard new, 256 MiB,
  `max_age` 24h, a 12 minute duplicate window), and elitea-main's durable
  pull consumer on it, `security-signal-volume-ingest`. The permission
  table, the service exports to `MAIN` and the imports under
  `JS.GATEWAY.API` gain the matching rows; the guards pin them.
- The gateway publishes `resource.*` and `access.authn_*` signals to the
  volume stream and every other type, every `content.*` type included, to
  `GATEWAY_SECURITY_SIGNALS` as before. A flood of refusals fills only the
  volume stream and never makes a content signal refused.
- elitea-main runs a second drain for the volume stream, with its own
  loop, database connection, counters and lag source
  (`elitea_security_signal_ingest_lag_seconds{source="gateway_volume_stream"}`).
  It accepts content-subject messages of every type, so a gateway older
  than this release keeps working during the rollout.
- `gateway_security_signal_publish_failed_total` gains the label `stream`
  (`signal` or `volume`). A query that matched `{type=...}` still works; a
  query that compared the whole label set must add `stream`.
- New chart values `natsBootstrap.securitySignalsVolume.maxAge` (whole
  hours, at least 1h), `maxBytes`, `duplicateWindow` and `ingest.*`.
  elitea-main checks a volume signal's age against the content stream's
  `max_age` (there is no second setting), so the chart refuses to render a
  volume `maxAge` above the content stream's effective `max_age`.

**Who is affected.** Installs with NATS. The volume stream reserves 256 MiB
more of the NATS file store (about 2.25 GiB with the other two reserved
streams); the default 10Gi volume holds it. The default volume `maxAge`
(24h) is never above the content stream's (at least one day), so the
guard only refuses a volume `maxAge` you raised.

**What to do.** Upgrade the chart: the bootstrap Job creates the stream and
the consumer. Roll out the gateway and elitea-main in either order. If you raise
`natsBootstrap.securitySignalsVolume.maxAge`, keep it at most
`natsBootstrap.securitySignals.retentionDays` (or 7) days, or the render
fails with a message saying so.
