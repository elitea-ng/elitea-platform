# Client contract 1.72: the blocked notice object (#2421, ADR-0058)

**What changes.**

- The API contract gains `BlockedNotice`, one typed notice for a refusal a
  person was shown: `kind` (`guardrail`, `tool_denied`, `approval_rejected`,
  `rate_limited`, `budget_exceeded`, `suspended`, `cap_reached`,
  `egress_refused`, `access_denied`), `stage` (`input` or `output`, for a
  guardrail), `policy` (the control's display name, only when the tenant
  allows it), `reference` (a support reference of 32 lower-case hex
  characters, never the event id), `retry_after` (seconds, for a throttle)
  and `reported`. It never names the detector, a finding label or a score.
- It may travel as `response_metadata.blocked_notice` on the frames that end
  a failed run (`error`, `llm_error`, `agent_exception`, now in the client
  frame catalogue as `ClientFrameTurnFailure`), as
  `response_metadata.blocked_notice` on an `agent_tool_error` frame, and as
  `blocked_notices` (at most 16) on `GET
  /api/v2/elitea_core/guardrail_notices/prompt_lib/{project_id}/{run_id}`.
- The shared client package parses and words it (`parseBlockedNotice`,
  `blockedNoticeText`). This release only defines the object: Elitea does not
  send it yet, and no client shows it yet.
- `x-elitea-client-contract` and discovery's `client_contract` are `1.72`.

**Who is affected.** Authors of API clients that read the chat stream or the
guardrail notices route. Every addition is optional, so a client that ignores
unknown properties and frames is not affected.

**What to do.** Nothing to deploy. A client that parses the failure frames
strictly should accept a `response_metadata` object on them, and treat a
`blocked_notice` of a `kind` it does not know as no notice.
