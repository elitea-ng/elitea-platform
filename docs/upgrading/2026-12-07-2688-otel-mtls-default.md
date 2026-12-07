# Telemetry to the bundled collector uses mutual TLS by default (#2688, ADR-0058)

**What changes.**

- The Rust exporters (the worker, elitea-vector and the DeepWiki and
  Inventory engines) now read `OTEL_EXPORTER_OTLP_PROTOCOL` (or
  `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL`): `http/protobuf`, the default and
  what they did before, or `grpc`. With `grpc` they read
  `OTEL_EXPORTER_OTLP_CERTIFICATE`, `OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE`
  and `OTEL_EXPORTER_OTLP_CLIENT_KEY`, the variables the Go services read
  since #2687, and present the client certificate to the collector.
- The worker stops at start, naming the variables to fix, when the protocol
  is neither value; or, with `grpc`, when only one of the client certificate
  and key is set, a file cannot be read, a certificate variable sits next to
  a plaintext `http://` endpoint, or the endpoint has no `https` or `http`
  scheme. The engines and elitea-vector write the same message to stderr and
  run without exporting spans. A failed TLS handshake is an export error;
  there is no plaintext fallback.
- The chart default of `otelCollector.mtls.enabled` is now `true`. It takes
  effect only when the cluster serves the `cert-manager.io/v1` API and the
  chart has an issuer: `certManager.issuers.create=true`, or
  `otelCollector.mtls.issuerRef.name`. Without them telemetry stays plaintext
  OTLP/HTTP and the install notes say what is missing.
- With mTLS in effect the chart creates new cert-manager Certificates (the
  collector's server certificate and one client certificate per exporting
  component), and every component exports to
  `https://<collector>:4317` (gRPC) instead of `http://<collector>:4318`.
- The document extractor (the worker pod's sidecar) has no OTLP/gRPC
  exporter: with mTLS on it exports no spans and says so on stderr.
- The compose stacks are unchanged: plaintext OTLP/HTTP.

**Who is affected.**

- Chart installs with `certManager.issuers.create=true` and cert-manager
  installed: telemetry moves to OTLP/gRPC with mutual TLS on upgrade, with no
  values change.
- Chart installs that already set `otelCollector.mtls.enabled=true` with an
  internal CA issuer created outside the chart (`certManager.issuers.create`
  false, `otelCollector.mtls.issuerRef` empty): mTLS now stays OFF until the
  issuer is named.
- Installs that set `OTEL_EXPORTER_OTLP_PROTOCOL` to another value on the
  worker: the worker now stops at start.

**What to do.**

- With an internal CA issuer created outside the chart, set
  `otelCollector.mtls.issuerRef.name` (and `kind`, if it is not a
  ClusterIssuer) to that issuer, for example `elitea-internal-ca`, to turn on
  mTLS (or keep it on).
- `helm template` without a cluster (a GitOps render) needs
  `--api-versions cert-manager.io/v1` to render mTLS. Argo CD passes the
  cluster's API versions itself.
- Rollback: `otelCollector.mtls.enabled=false` returns to plaintext OTLP/HTTP
  on port 4318.
