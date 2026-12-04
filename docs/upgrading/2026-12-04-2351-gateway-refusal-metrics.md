# Gateway refusal metrics: labelled counters on /metrics (#2351, ADR-0058)

**What changes.**

- The gateway's `/metrics` (same listener, same route) serves five
  labelled families: `gateway_requests_total{route_class,status_class}`,
  the histogram `gateway_request_duration_seconds{route_class}` (buckets
  0.05 to 300 seconds), `gateway_refusals_total{reason}`,
  `gateway_guardrail_outcomes_total{stage,outcome}` and
  `gateway_security_signal_publish_failed_total{type}`. Every label value
  is from a closed list; anything else is `other`. No series has a user,
  project, agent, application, tenant or execution label.
- `gateway_security_signal_publish_failed_total` was a single unlabelled
  line and now has the `type` label. Its sum over `type` is the old value.
- A gateway with no database (no request log) now wraps each `/llm`
  request in a small counting middleware, so its requests and refusals are
  counted too. It still writes no request-log row.

**Who is affected.** Anyone who scrapes the gateway. A dashboard or rule
that reads `gateway_security_signal_publish_failed_total` as one series
should use `sum(...)` over `type`.

**What to do.** Nothing is required: no environment variable, Helm key or
schema changes. The alert rules on these counters come in a later release
(E1.10b, #2650). See *Gateway metrics* on the LLM proxy admin page.
