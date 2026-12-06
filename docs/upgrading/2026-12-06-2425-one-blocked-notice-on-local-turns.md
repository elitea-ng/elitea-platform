# One blocked notice on desktop local turns (#2425, ADR-0058)

**What changes.**

- On a Local work turn of the desktop app, a gateway refusal of a control
  (`model_gateway.guardrail_blocked`, `model_gateway.rate_limited`,
  `model_gateway.member_budget_exhausted`,
  `model_gateway.project_budget_exhausted`, `model_gateway.budget_exhausted`,
  `model_gateway.forbidden`) now shows the same blocked notice as the web,
  with the gateway's stage and support reference. The desktop host no longer
  writes its own English sentence for these codes; the turn's `error` event
  carries a neutral message plus the optional `stage`, `reference`,
  `retry_after` and `execution_id` fields (`apps/elitea-desktop/src-tauri/IPC.md`).
- The refusal codes, which codes offer **Retry**, and the gateway's answer do
  not change.
- A desktop cloud thread shows the blocked notice of a refused turn, as the
  web chat does.

- The failed answer saved in the conversation keeps a short reason and,
  when the gateway sent one, the support reference (for example "the
  message was blocked by a content guardrail (reference for your
  administrator: …)"), so a reload or another client still says why.

**Who is affected.** People who use the desktop app. Operators who search
desktop logs or stored answers for the old guardrail sentence ("a content
guardrail of the platform blocked the message") will no longer find it:
search for the code, or ask for the reference the notice shows.

**What to do.** Nothing to configure. The control's name appears in the
notice only when the tenant setting allows the notices route to send it. A
gateway older than ADR-0058 E6.2 sends no stage or reference: the notice then
shows the kind only, until the gateway is upgraded.
