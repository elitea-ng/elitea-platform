# LLM gateway: one security signal per guardrail verdict (#2646, ADR-0058)

**What changes.**

- With `GATEWAY_NATS_URL` set, each guardrail verdict that is not a `pass`
  is published as one security signal, with the verdict's `event_id` as
  its event id. Its type follows the detector type and the outcome:
  `content.guardrail_unavailable` for a failed detector,
  `content.secret`, `content.pii` or `content.policy_violation` otherwise.
  Prompt-injection verdicts publish no signal yet.
- Each signal carries the declared confidence of its detector class
  (`signal.confidence` and the label `confidence:<level>`) and, for a
  request, a locator (part index and byte range of the first finding).
  The guardrail verdict labels in the request log and in
  `gateway.guardrail_verdicts` now also hold `confidence:<level>`.
- Elitea's signal registry, taxonomy **1.5.0**, declares the gateway's
  detector classes (component `gateway-guardrail`) and adds the
  dispositions `warned` (secret, personal data, policy violation),
  `masked` (policy violation) and `flagged` (personal data), so these
  signals are stored instead of refused with `rejected:detector`.

**Who is affected.** Installs with NATS and guardrail entries. Signals now
reach the ledger and the audit export. A tool that matched guardrail
verdict labels exactly should allow the extra `confidence:` label.

**What to do.** Upgrade elitea-main with or before the gateway: an older
elitea-main refuses these signals (`rejected:detector`,
`rejected:disposition`), and the reconcile routine rebuilds them later.
See the admin guide, *Content controls*, section *Security signal of a
verdict*.
