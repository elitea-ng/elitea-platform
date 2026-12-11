# LLM gateway: latency by model series and dashboard panel (#3483, ADR-0058)

**What changes.**

- The gateway's `/metrics` serves a new histogram,
  `gateway_model_request_duration_seconds{provider,model}`: the time from
  admission to the end of the response of a `/llm` request that resolved a
  provider, as `gateway_provider_request_duration_seconds`, by provider and
  model. The `model` label has the bound of `gateway_tokens_total` and
  `gateway_model_requests_total`: a model of the catalogue, at most 500
  distinct names per replica, any other `other`. Only `{provider="other",
  model="other"}` is served at zero; a pair appears with its first request.
- Its buckets are coarser than the provider latency's: 0.25, 0.5, 1, 2.5, 5,
  10, 30, 60 and 300 seconds (12 samples per provider and model pair).
- `llm-gateway.json` gains the panel "Provider latency by model (top 10)",
  the 10 slowest pairs by p95.

**Who is affected.** Every gateway scraped by Prometheus: a few more series
per model actually served (12 per pair). The bound is the catalogue cap, not
traffic. The theoretical worst case is 12 x 38 provider values (37 built-in
and other) x 501 model values per replica, reached only if one replica served
every catalogue model through every provider. A catalogue model is served by
the provider that hosts it, so the practical bound is 12 samples per
catalogue model (about 6,000 at the 500-name cap).

**What to do.** Nothing. To keep the series out of storage, drop
`gateway_model_request_duration_seconds_.*` with a `metricRelabelings` rule
on the gateway's PodMonitor; the panel is then empty.
