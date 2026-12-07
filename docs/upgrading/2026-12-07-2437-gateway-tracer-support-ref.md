# LLM gateway: its own spans and a support reference on every response (#2437, ADR-0058)

**What changes.**

- The LLM gateway exports spans of its own to the OTLP endpoint the chart
  already sets for it (`global.otelEndpoint` or the bundled collector):
  - one server span per gRPC call, a child of elitea-main's client span;
  - one client span `llm.provider_call` per call to a model provider, a
    child of the server span. A streamed response ends its span when the
    stream ends.
- The provider span carries only the provider class, the catalogue model
  name (or `other`), the outcome, the streaming flag, the status class and
  the retry count. It never carries a prompt, a completion, a tool argument
  or result, a credential or a key name.
- The gateway reads only `traceparent` and `tracestate`, and only from a
  caller whose client certificate it verified. Its process-wide propagator
  no longer handles baggage.
- Every response of the gateway's `/llm` routes carries the header
  `X-Elitea-Support-Ref` (`sr-` and 16 hex characters). An error body
  carries the same value in `error.support_ref`, and the request's log
  lines carry it as `support_ref`. The gateway never takes the value from a
  client header.

**Who is affected.** Every deployment whose gateway has an OTLP endpoint
(the chart default with the bundled collector): the collector receives more
spans. A deployment with no endpoint, or with `OTEL_SDK_DISABLED=true` in
`llmGateway.env`, exports nothing, as before. A client that parses gateway
error bodies sees one new optional field, `error.support_ref`; `code`,
`type` and `message` are unchanged.

**What to do.** Nothing is required. To keep the gateway's spans out, set
`llmGateway.env.OTEL_SDK_DISABLED: "true"`. To keep one trace in ten, set
the sampler variables in `llmGateway.env` (see Trace sampling in the
configuration guide).
