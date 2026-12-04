# LLM gateway: provider safety filter results become the signal content.provider_refusal (#2354, ADR-0058)

**What changes.**

- With `GATEWAY_NATS_URL` set, an answer or error in which the model
  provider's own safety filter stopped or refused the content is reported
  as one `content.provider_refusal` signal per request (disposition
  `blocked`, severity `low`): an OpenAI or Azure `content_filter` finish
  reason or prompt filter error, an Anthropic `refusal`, a Gemini or
  Vertex AI filter finish reason or blocked prompt, a Bedrock
  `content_filtered` or `guardrail_intervened`. The answer the caller gets
  does not change.
- The signal carries the provider, the model and the reason as labels, the
  stage, the route pattern and the ids, never text. Its detector is
  `gateway-provider-filter` with one name per provider family, confidence
  `medium`. Its event id is the request's request-log `event_id`.
- Elitea's signal registry, taxonomy **1.6.0**, declares these detectors.
- The admin guide states which gateway routes and request parts the
  guardrails do not inspect, and a test keeps that list in step with the
  gateway's routes.

**Who is affected.** Installs with NATS. A new signal type appears in the
ledger and in export sinks whose filter includes `content.*`.

**What to do.** Upgrade elitea-main with or before the gateway: an older
elitea-main refuses these signals (`rejected:detector`), and a provider
refusal has no row to be rebuilt from. See the admin guide, *Content
controls*, sections *What the gateway does not inspect* and *Provider
refusals*.
