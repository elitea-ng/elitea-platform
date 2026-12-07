# Client telemetry: forward to the collector and the recent window (#2698, ADR-0058)

**What changes.**

- An accepted client error report (`POST /api/v2/telemetry/client`) is no
  longer discarded. elitea-main sends it to the deployment's telemetry
  collector as one OTLP log record (event name `elitea.client.error`, scope
  `elitea.client`), with the scrubbed fields as attributes and never the
  person's user id or e-mail address.
- The forward is OTLP over gRPC only, with the standard variables the chart
  already sets for traces: `OTEL_EXPORTER_OTLP_PROTOCOL=grpc`,
  `OTEL_EXPORTER_OTLP_ENDPOINT` and, for mutual TLS,
  `OTEL_EXPORTER_OTLP_CERTIFICATE`, `_CLIENT_CERTIFICATE` and `_CLIENT_KEY`.
  With the chart's `otelCollector.mtls.enabled` that is in place. With any
  other protocol (the default `http/protobuf`) Main forwards nothing and
  logs one line at start.
- Shared migration `0347_client_telemetry_recent.sql` creates
  `elitea_runtime.client_telemetry_recent`, the recent window of reports for
  the admin console's Client health card (a later release). It keeps at
  most 5 000 reports and none older than 7 days, trimmed on every write.
  It holds the sender's user id, and deleting an account deletes that
  person's entries in the same transaction.
- Two new counters on Main's metrics listener:
  `client_telemetry_reports_forwarded_total` and
  `client_telemetry_reports_dropped_total{reason}` (`forward_queue_full`,
  `forward_failed`, `forward_stopped`, `window_queue_full`, `window_failed`,
  `window_stopped`). Both sinks work from a bounded queue after the answer,
  so a forward or window failure never fails or slows the request.

**Who is affected.** Every install runs the migration. Reports reach your
collector only where Main exports over OTLP/gRPC, and only once the app
reporters ship.

**What to do.**

- Nothing is required.
- If your collector receives Main's OTLP/gRPC and should take the reports,
  give it a logs pipeline with an exporter (`otelCollector.exporters.<name>.signals`
  including `logs`). Without one the collector refuses the records and Main
  counts them as `forward_failed`.
- The logs pipeline is yours: to keep reports away from a vendor, filter on
  the event name `elitea.client.error` in the collector.
- If you alert on new metric names, add the two counters.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/client-telemetry.mdx`.
