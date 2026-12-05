# Trusted assemblers and the untrusted content scope: assembler signing on by default (#2347, ADR-0058)

**Before you upgrade: every LLM gateway replica must already run the
release that added the signed assembler (#3249, upgrade note
`2026-12-04-2567-signed-assembler-in-gateway-identity`) or a later one.**
This release turns on assembler signing in elitea-main by default. A gateway
older than #3249 refuses every request signed with the `v3` scheme with
`403 invalid identity signature`: every model call of the agent worker and of
the DeepWiki and Inventory engines fails, so agent runs, wiki generation and
inventory investigations fail until the gateway is upgraded. Direct `/llm`
calls (SDK, personal access tokens, the desktop's local loop) keep working.
Upgrade the gateway first, then elitea-main.

**What changes.**

- `ELITEA_GATEWAY_SIGN_ASSEMBLER` (chart value
  `main.runtime.modelService.signAssembler`) is now `true` by default, and an
  empty value means `true`. `false` signs every call as before (`v1`/`v2`).
- The gateway honours envelopes and tool-role parts only on a request that a
  trusted assembler built (`worker`, or an engine in
  `GATEWAY_FIRST_PARTY_ENGINES`). On such a request a tool-role message is a
  tool result part, each untrusted envelope inside a message is its own
  envelope part, and the text outside every envelope is the caller's own
  turn. Every other request is caller text: each message is scanned whole,
  envelope-shaped text included, as before.
- A guardrail detector of an input entry accepts the new content scope
  `untrusted`: the tool results and every envelope of a trusted request, the
  tool-role messages of any other request. `tool_results` keeps its meaning
  on a request that is not trusted and is an alias of `untrusted` on a
  trusted one. A prompt-injection slot detector may now declare `all`,
  `untrusted` or `tool_results` (it needed `tool_results` before).
- On a request that is not trusted, a verdict with a finding in a tool-role
  message or in envelope-shaped text carries the new label
  `claimed_part:<kind>` (`tool_result` or `envelope`): the kind the client
  claimed for the parts that hold a finding. It never changes the verdict's
  type or outcome. A finding in ordinary message text gets no new label, so
  most existing verdicts keep their labels; reports that compare labels
  exactly see the new label only on those findings.

**What stays the same.** Existing guardrail entries keep their scope and
their behaviour on a request that is not trusted. Nothing is switched on in
the guardrail configuration. On a request a trusted assembler built, a
`tool_results` detector now also reads the envelopes inside messages
(attachments, other participants' messages, skills from another project),
and `regex` and `http` detectors make one call for each part kind present
instead of one call for the whole request.

**What to do.**

1. Check that every LLM gateway replica runs #3249 or later.
2. Upgrade elitea-main. If you must upgrade elitea-main first, set
   `main.runtime.modelService.signAssembler: false` (or
   `ELITEA_GATEWAY_SIGN_ASSEMBLER=false`) for that rollout, and remove it
   once the gateway is upgraded.
3. To recover from a 403 after upgrading too early: upgrade the gateway, or
   set the signing to `false`. No data is lost, and failed runs can be
   started again.
