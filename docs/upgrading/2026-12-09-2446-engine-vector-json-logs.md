# Engines, vector service and document extractor: JSON log lines with trace ids (#2446, #2447, #3365)

**What changes.**

- The DeepWiki engine, the inventory engine, the vector service
  (`elitea-vector`) and the document extractor (`elitea-doc-extractor`) now
  write one JSON object per log event, the same schema as the agent worker
  (ADR-0058 section 11). They used to write plain text lines.
  - Keys, in this order: `time` (UTC, RFC 3339 with microseconds), `level`,
    `msg`, `target`, `span` (when the line is inside a span), `trace_id` and
    `span_id` (only inside a span with a valid trace context, so the line
    joins its trace), `service` and `version`, then the event's and the
    span's fields.
  - Every message and string field goes through the shared secret patterns
    before it is written. A match is replaced with `[REDACTED]`.
- The lines still go to **stderr**, not stdout. `RUST_LOG` is still the
  filter, with `info` as the default. The DeepWiki engine's generation child
  still writes to its parent's stderr.
- An `Extract` call from the worker now continues the worker's trace. The
  extractor reads the call's `traceparent`, and only from a configured worker
  uid. With span export on, its span and its log lines carry the run's
  `trace_id`.
- The two engines and the extractor now pick their TLS crypto provider
  explicitly at startup.
  - The extractor uses aws-lc-rs, the only provider it links. Nothing
    changes for it.
  - The engines install ring as the process default, the provider their
    OTLP/gRPC exporter already installed when span export over gRPC was on
    (the chart's default with the collector). The engines link two
    providers, so rustls has no default of its own.
  - What changes for the engines: with span export off or over OTLP/HTTP,
    their reqwest HTTPS clients (the OTLP/HTTP exporter's among them) used
    to fall back to aws-lc-rs and now use ring. Their Postgres connections
    keep aws-lc-rs, which sqlx selects itself. Both providers speak TLS 1.2
    and 1.3. A build of aws-lc-rs with rustls' post-quantum preference can
    offer the hybrid X25519MLKEM768 key exchange, which ring does not, so
    such a connection now negotiates a classical key exchange. Neither is a
    FIPS build.

**Who is affected.** Anyone who parses these services' log lines as text:
grep patterns, log-shipper parsers and alert rules written against the old
`INFO target: message key=value` lines. Nothing changes for a deployment
that only collects and stores the lines. A deployment that runs the
engines with span export off or over OTLP/HTTP also gets the TLS provider
change above for their HTTPS clients. No setting, Helm value or schema
changes.

**What to do.** Parse these services' stderr as JSON lines, as you already do
for the worker. Filter on `service` (`elitea-deepwiki-engine`,
`elitea-inventory-engine`, `elitea-vector`, `elitea-doc-extractor`), and join
the lines to traces on `trace_id`. A field that used to read `key=value` is
now the JSON key `key`. For example, the extractor's start line is
`"msg":"elitea-doc-extractor serving"` with `"span_export":true` or `false`.
