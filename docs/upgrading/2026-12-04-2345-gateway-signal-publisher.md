# LLM gateway: asynchronous security signal publisher (#2345, ADR-0058)

**What changes.**

- With `GATEWAY_NATS_URL` set, the gateway runs a security signal
  publisher. A signal is one message on
  `gateway.security.signal.v1.<category>_<name>` in the stream
  `GATEWAY_SECURITY_SIGNALS`, with the event id as `Nats-Msg-Id`, signed
  with the gateway signing key (#2344). Its body holds identifiers, closed
  sets of values, counts and short labels only: never a prompt, an answer,
  matched text or a credential.
- Publishing never delays a model call: a buffer of 4,096 signals, two
  workers, one publish per signal (2 s bound), no retry.
- New counters on the gateway's `/metrics`:
  `gateway_security_signal_dropped_total` (the buffer was full, the signal
  did not match its format, or the gateway was stopping) and
  `gateway_security_signal_publish_failed_total` (the stream refused the
  publish, the publish failed, or there is no signing key).
- At shutdown the gateway publishes what is still buffered, for up to 3
  seconds, before it closes NATS.

**Who is affected.** Installs with NATS. Nothing is published yet: turning
guardrail verdicts and refusals into signals ships in later releases
(ADR-0058 E1.4b, E1.5). Both counters stay at 0 until then. A gateway
without NATS has no publisher, and one without a signing key publishes
nothing.

**What to do.** Nothing. Once signals flow, alert on
`gateway_security_signal_publish_failed_total` rising: for
`content.provider_refusal`, sign-in refusals at the edge and gateway egress
refusals it is the only record of a lost signal. See the admin guide, *LLM
proxy*, section *Gateway security signals*.
