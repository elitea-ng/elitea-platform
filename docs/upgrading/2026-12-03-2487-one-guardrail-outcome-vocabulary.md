# One guardrail outcome vocabulary; the agent scorecard counts warned and error_closed (#2487, ADR-0058)

**What changes.**

- A new shared Go library, `libs/go/guardrailoutcome`, owns the guardrail
  actions, the verdict outcomes, the named groups that readers count and the
  mapping of an outcome to a security signal disposition. The LLM gateway,
  the chat notices, the agent scorecard, the evaluation figures and the
  security signal registry use it. The values do not change: no migration,
  the CHECKs of `gateway.guardrail_verdicts`, the API contract and the stored
  verdicts stay as they are.
- **The agent scorecard counts more guardrail hits.** A hit is now every
  verdict where a detector acted on the request or stopped it: `flagged`,
  `warned`, `masked`, `blocked` and `error_closed`. Before, only `flagged`,
  `masked` and `blocked` counted, which disagreed with the evaluation
  figures. `pass` and `error_open` are still not hits.
- The images of elitea-main and the gateway copy the new library
  (`services/*/Containerfile`); a build from a custom Containerfile must copy
  `libs/go/guardrailoutcome` too.

**Who is affected.** Projects whose agents had `warned` or `error_closed`
verdicts in the last 30 days: from the first daily scorecard after the
upgrade, `guardrail_hits_30d` is higher for those agents. The built-in
`probation_failed` condition (3 hits) and any workforce rule on
`guardrail_hits_30d` can match such an agent sooner, so the ladder may
propose a stage for it.

**What to do.** Review workforce rules that use `guardrail_hits_30d` and
raise their thresholds if they were tuned to the old count. Nothing else.
