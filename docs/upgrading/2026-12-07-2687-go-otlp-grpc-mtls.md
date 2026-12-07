# Go services export traces over OTLP/gRPC with a client certificate (#2687, ADR-0058)

**What changes.**

- The Go services (elitea-main, the scheduler, the LLM gateway, the
  sub-application hosts and the egress proxy) read
  `OTEL_EXPORTER_OTLP_PROTOCOL` (or `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL`):
  `http/protobuf`, the default and what they did before, or `grpc`. With
  `grpc` they read `OTEL_EXPORTER_OTLP_CERTIFICATE`,
  `OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE` and `OTEL_EXPORTER_OTLP_CLIENT_KEY`,
  and present the client certificate to a collector that requires one.
- A service stops at start, naming the variables to fix, when the protocol
  is neither value; or, with `grpc`, when only one of the client certificate
  and key is set, a file cannot be read, a certificate variable sits next to
  a plaintext `http://` endpoint, or the endpoint has no scheme. A failed TLS
  handshake is an export error; there is no plaintext fallback.
- A client certificate renewed on disk is used on the next connection to the
  collector, with no restart.
- With `otelCollector.mtls.enabled`, the chart also sets
  `OTEL_EXPORTER_OTLP_PROTOCOL=grpc` on every exporting component, beside the
  three certificate variables.

**Who is affected.** Installs that set `OTEL_EXPORTER_OTLP_PROTOCOL` on a Go
service to a value other than `http/protobuf` or `grpc`: the service now
stops at start. Others see no change: the compose stacks and the chart's
default keep OTLP/HTTP.

**What to do.** Nothing, unless a service names an unsupported protocol.
Keep `otelCollector.mtls.enabled` off until the Rust services' exporters speak
OTLP/gRPC as well (a later release).
