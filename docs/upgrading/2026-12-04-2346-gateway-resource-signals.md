# LLM gateway: rate-limit, throttle and budget refusals become security signals (#2346, ADR-0058)

**What changes.**

- With `GATEWAY_NATS_URL` set, each refusal the gateway delivers for a rate
  limit, a throttle or a budget is published as one security signal on
  `GATEWAY_SECURITY_SIGNALS`: `resource.rate_limited` (disposition
  `throttled`) for the loop breaker, an authored rate limit, an agent or
  user throttle and a full realtime session pool; `resource.budget_exceeded`
  (disposition `blocked`) for the project and the member ceiling, an image
  estimate that does not fit included. A realtime session refused after it
  opened gives one signal per refusal.
- The signal's event id is the `event_id` of the refused request's
  request-log row. A gateway without a request log publishes none. The
  budget outage 503, an unpriced model and a guardrail block give no
  `resource.*` signal.
- The signal carries the refusal code, the limit, the budget scope, the
  rate-limit class and bucket as labels, the detector `gateway-admission`
  (`rate_limit` or `budget`, confidence `high`), the project, user and
  execution ids and the route pattern. Elitea stores the route as
  `signal.api` when it is one of the gateway's routes.
- Elitea's signal registry, taxonomy **1.6.0**, declares the
  `gateway-admission` detectors, so these signals are stored instead of
  refused with `rejected:detector`.
- The OCSF export still maps these two types to Detection Finding: they
  carry `api` but no `src_endpoint` yet.

**Who is affected.** Installs with NATS. Every delivered refusal is one
message: a client that is refused often adds that many messages to the
stream and rows to the ledger (low and info severity). Aggregation of a
flood per caller comes in a later release.

**What to do.** Upgrade elitea-main with or before the gateway: an older
elitea-main refuses these signals (`rejected:detector`). Sinks that filter
on type receive `resource.rate_limited` only when their filter asks for
it. See the admin guide, *LLM proxy*, section *Rate, throttle and budget
refusals*.
