---
date: 2026-12-06
---
## A guardrail refusal names a support reference, not the detector

When a content guardrail blocks a request or an answer, or cannot run under a closed fail mode, the LLM gateway's refusal now says what kind of control refused, at which stage, and gives a support reference: `content guardrail blocked the request (stage input, reference …)`. It no longer names the guardrail entry, the detector or the labels, which would show a caller how to get past the control. The stage and the reference are also in `error.stage` and `error.reference`, and a rate-limit or budget refusal carries its reference in `error.reference`. An administrator resolves the reference to the security signal, which holds the detail. The status and the error code do not change. See [Guardrail pipeline](/console/enterprise-controls/content-controls#guardrail-pipeline).
