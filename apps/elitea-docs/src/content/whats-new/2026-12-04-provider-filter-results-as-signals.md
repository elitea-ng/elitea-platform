---
date: 2026-12-04
---
## Provider filter results and limit refusals are security signals

When a model provider's own safety filter refuses or cuts an answer, Elitea now records it as the security signal `content.provider_refusal`, with the provider, the model and the reason, never the text. Each rate-limit, throttle and budget refusal of the LLM gateway is recorded too, as `resource.rate_limited` or `resource.budget_exceeded`, tied to its request-log row. The admin guide now lists every gateway route and request part that the guardrails do not inspect. See [What the gateway does not inspect](/console/enterprise-controls/content-controls#what-the-gateway-does-not-inspect).
