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
  explicitly at startup. The engines use ring, the provider their OTLP/gRPC
  exporter already used. The extractor uses aws-lc-rs, the only provider it
  links. The engines link two providers, and rustls then has no default, so
  a TLS client that relied on the default (the OTLP/HTTP span exporter's)
  could stop the process. Which provider is used does not change.

**Who is affected.** Anyone who parses these services' log lines as text:
grep patterns, log-shipper parsers and alert rules written against the old
`INFO target: message key=value` lines. Nothing changes for a deployment
that only collects and stores the lines. No setting, Helm value or schema
changes.

**What to do.** Parse these services' stderr as JSON lines, as you already do
for the worker. Filter on `service` (`elitea-deepwiki-engine`,
`elitea-inventory-engine`, `elitea-vector`, `elitea-doc-extractor`), and join
the lines to traces on `trace_id`. A field that used to read `key=value` is
now the JSON key `key`. For example, the extractor's start line is
`"msg":"elitea-doc-extractor serving"` with `"span_export":true` or `false`.
