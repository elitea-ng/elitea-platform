# Spans from the egress proxy and the document extractor, and Rust gRPC trace context (#2438, #2686, ADR-0058)

**What changes.**

- The egress proxy records one span per proxied connection
  (`egress_proxy.connection`). It carries the connection's mode class
  (`connect`, `forward`, `other`), its outcome and its refusal reason, and
  nothing else: never the destination host, a URL, the run token or a run
  or project id. A sandbox's trace context is never read: each connection is
  a new trace.
- The document extractor (`elitea-doc-extractor`) records one span per
  `Extract` call (`elitea.extract.v1.DocumentExtractService/Extract`) with
  the outcome class only, and exports no other span (its own or a
  dependency's), whatever `RUST_LOG` says. The log lines inside a call (file names, content
  types, skip details) stay on stderr and are never exported. The binary now
  links the OTLP span exporter. It is the extractor's one network client, and
  it exists only while a collector endpoint is set.
- In the chart, the `doc-extractor` container of the worker pod gets the
  same collector setting as the worker: `global.otelEndpoint`, else the
  bundled collector while `otelCollector.enabled`, else
  `OTEL_SDK_DISABLED=true`. The worker's NetworkPolicy already admits the
  bundled collector. Compose leaves the extractor with no endpoint and
  `network_mode: none`, so it exports nothing there.
- The compose egress proxy overlay (`deploy/docker-compose.egress-proxy.yml`)
  points the proxy at standalone-full's collector. The chart's egress proxy
  gets no collector setting in this release, so it exports nothing there.
- The Rust gRPC clients and servers carry W3C `traceparent` and `tracestate`
  (never baggage): the worker's calls to elitea-main (the artifact store, the
  internal tools, the output stream), its extractor calls, elitea-vector's
  listener and its token introspection calls, and the engine sidecar's
  listener. elitea-vector continues a trace only from a caller whose client
  certificate the handshake verified. A caller with a bearer token alone
  starts its own trace. Each call is a client span in the caller and a
  server span in the service, named after the gRPC method. The method and
  the status code (none when the connection itself failed) are the only
  attributes taken from the call; the tracing library adds where in the
  service's own code the span was opened (`code.*`, `thread.*`). These hop
  spans are exported whatever `RUST_LOG` says.

**Who is affected.** Installs that export traces: the egress proxy, the
extractor, elitea-vector and the engines now add spans to the traces of the
runs that pass through them. Installs without a collector see no change.

**What to do.** Nothing. The extractor reaches the collector from the worker
pod, which the chart's NetworkPolicy already admits. It has no switch of its
own: it follows the worker's setting. See *How a trace crosses the services*
in the configuration guide.
