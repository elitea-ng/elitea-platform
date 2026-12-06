# elitea-main exports its OpenTelemetry metrics on the metrics port (#2441, ADR-0058)

**What changes.**

- elitea-main installs an OpenTelemetry meter provider with a Prometheus
  reader. Every instrument it already created and that was never exported
  before is now served on the metrics port (`ELITEA_AUDIT_EXPORT_METRICS_ADDR`,
  default `:9464`), after the hand-written families, in the same scrape. This
  covers the HTTP server, the credential broker, the security audit, run
  caps, retention, storage and the security signal internals. Among them are
  `http_server_request_duration_seconds` (histogram), `http_server_requests_total`
  and `http_server_active_requests`, labelled by `http_method`, `http_route`
  and `http_status_code`.
- Every histogram in seconds has fixed buckets from 5 ms to 60 s.
- The metrics port now opens whenever its address is set, with or without
  an audit export. Before this change it opened only with an export
  configured, so an install without one served no safety, break-glass or
  security-signal series, although the chart sets the address and its alert
  rules read them.
- `ELITEA_AUDIT_EXPORT_METRICS_ADDR` is validated whenever it is set: a value
  that is not `host:port` or `:port` (port 1 to 65535) stops elitea-main at
  start. A scrape whose families cannot all be written answers `500` instead
  of a partial `200`.
- `OTEL_SDK_DISABLED=true`, which the chart sets when no collector is
  configured, and an unset OTLP endpoint now turn off trace export only. The
  metrics stay on the local metrics port, which sends nothing anywhere.
- The per-project storage gauge `artifact.storage.project_bytes_used` is not
  exported (no metric is labelled by project). The internal counter
  `elitea.security_signals.dropped` is renamed
  `elitea.security_signal.buffer_dropped`, so it never collides with the
  alerted `elitea_security_signals_dropped_total`. It had never been
  exported, so no series disappears.

**Who is affected.** Installs that scrape elitea-main's metrics port, which
grows by the series above. Installs without an audit export now serve the
port, so their scraper and alert rules start seeing data.

**What to do.** Check that `ELITEA_AUDIT_EXPORT_METRICS_ADDR`, if you set it,
is a listen address (the chart's `:9464` is). No Helm key or schema changes. Expect more series per replica (the HTTP histogram has one
series per route, method and status). See *Metrics* in the configuration
guide.
