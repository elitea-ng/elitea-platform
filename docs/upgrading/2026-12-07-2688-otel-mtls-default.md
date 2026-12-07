# Telemetry to the bundled collector uses mutual TLS wherever it can (#2688, ADR-0058)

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
- `otelCollector.mtls.enabled` takes a third value, `auto`, which is the new
  default:
  - `auto` turns mTLS on when the cluster serves the `cert-manager.io/v1` API
    and the issuer is known to exist: the chart creates it
    (`certManager.issuers.create=true`), or `otelCollector.mtls.issuerRef.name`
    names one. Otherwise telemetry stays plaintext OTLP/HTTP and the install
    notes say what is missing. An issuer you bring under
    `certManager.issuers.internal` does not count, because the chart cannot
    see that it exists: set `true` for it.
  - `true` works exactly as before: mTLS on, certificates from
    `otelCollector.mtls.issuerRef` or `certManager.issuers.internal`. The
    render fails without the cert-manager API or without any issuer name; it
    never falls back to plaintext.
  - `false` is plaintext OTLP/HTTP.
- With mTLS on, the chart creates cert-manager Certificates (the collector's
  server certificate and one client certificate per exporting component), and
  every component exports to `https://<collector>:4317` (gRPC) instead of
  `http://<collector>:4318`.
- The document extractor (the worker pod's sidecar) has no OTLP/gRPC
  exporter: with mTLS on it exports no spans and says so on stderr.
- The compose stacks are unchanged: plaintext OTLP/HTTP.

**Who is affected.**

- Installs that set `otelCollector.mtls.enabled=true`: nothing changes, their
  render is the same as before.
- Installs that left it at the default on a cluster with cert-manager, and
  either `certManager.issuers.create=true` or `otelCollector.mtls.issuerRef.name`
  set: telemetry moves to OTLP/gRPC with mutual TLS on upgrade, with no values
  change.
- Installs that left it at the default and bring their own
  `certManager.issuers.internal` issuer (the one `llmGateway.mtls` already
  uses), or have no cert-manager: no change, plaintext as before; the install
  notes explain how to turn mTLS on (`otelCollector.mtls.enabled=true`).
- Installs that set `OTEL_EXPORTER_OTLP_PROTOCOL` to another value on the
  worker: the worker now stops at start.

**What to do.**

- Nothing, in most cases.
- `helm template` without a cluster (a GitOps render) needs
  `--api-versions cert-manager.io/v1` for `auto` to turn mTLS on. Argo CD
  passes the cluster's API versions itself.
- To stay on plaintext telemetry, set `otelCollector.mtls.enabled=false`.
  This is also the rollback.
