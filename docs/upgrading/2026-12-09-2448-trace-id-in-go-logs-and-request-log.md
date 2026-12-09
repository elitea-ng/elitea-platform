# Trace id in Go logs, the gateway request log and error bodies (#2448, #2692, ADR-0058)

**What changes.**

- Every log line of elitea-main, the scheduler, the egress proxy, the
  sub-application host and the LLM gateway that is written inside a span
  with a valid trace context gains `trace_id` (32 lowercase hex digits) and
  `span_id` (16), beside `support_ref`. A line outside any span has neither
  field.
- Shared migration 0362 adds the nullable column `trace_id` (text, no
  default, no index, no CHECK) to `gateway.llm_request_logs`. The LLM
  gateway fills it with the trace id of the request's span; a request with
  no valid trace context gets NULL. The migration changes only the
  catalogue: it does not rewrite or scan the table.
- An error body of elitea-main's shared error writer that carries
  `support_ref` also carries `trace_id` when the request was traced, and an
  error body of the gateway's `/llm` routes carries `error.trace_id` beside
  `error.support_ref`. An untraced request's body is unchanged. The span id
  is never in a body, and no response header is added.
- Client contract 1.102: `ErrorResponse` documents the optional
  `support_ref` and `trace_id`.
- The web app shows the trace id under the support reference where it
  shows the reference.
- The Rust agent worker keeps a run in the trace its command carried: the
  run span is a child of the delivery span, and the model request span a
  child of the run span. Before, each started a trace of its own, so a
  turn's trace stopped at the worker and the worker's model call was a
  separate trace.

**Who is affected.** Log pipelines see two more string fields on traced
lines; an index or a schema that refuses unknown fields needs them added.
A client that parses error bodies sees one optional field more; `error`,
`code` and `support_ref` are unchanged. Deployments with trace export off
still get the trace id elitea-main passed on to a service, so lines and rows
of one request share it.

**Rolling upgrade.** A gateway that is newer than the database writes its
request-log rows without `trace_id` until elitea-migrate has applied 0362
(it retries the column every five minutes), and loses no row. An older
gateway never names the column.

**What to do.** Nothing is required. To find a request's row from a trace,
bound the query by `occurred_at`: the column has no index (see Logs in the
Day-2 operations guide).
