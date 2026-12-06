# Gateway refusal text names a support reference (#2422, ADR-0058)

**What changes.**

- The `message` of a content guardrail refusal from the LLM gateway (every
  `/llm` route, unary or streamed, OpenAI or Anthropic shape) no longer names
  the guardrail entry, the detector or the labels. It is now
  `content guardrail blocked the request (stage input, reference <reference>)`
  for a block and
  `content guardrail unavailable, the request was stopped (stage output, reference <reference>)`
  for a detector that failed under a closed fail mode.
- The error object gains two optional fields next to `scope`: `stage`
  (`input` or `output`) and `reference` (32 lower-case hex characters, a
  random support reference, never the event id).
- A rate-limit, throttle or budget refusal that gives a security signal
  carries the same signal's reference as `error.reference`. Its message does
  not change.
- The HTTP status, `error.type` and `error.code` of every refusal are
  unchanged (`guardrail_error` with `guardrail_blocked` at 400, or
  `guardrail_unavailable` at 503).

**Who is affected.** API callers that parse the refusal `message` to find
the guardrail entry, the detector or the labels. Callers that branch on the
status or `error.code` are not affected.

**What to do.** Branch on `error.code`, not on the message. To find which
entry and detector refused, an administrator resolves the reference from
`error.reference` to the refusal's security signal (see "The support
reference of a refusal" in the audit evidence docs), or
reads the verdict in `gateway.guardrail_verdicts`. A reference given while
the gateway publishes no security signals resolves to nothing. No
configuration or Helm change is needed.
