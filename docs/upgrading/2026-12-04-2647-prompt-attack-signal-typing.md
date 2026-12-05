# Security signals: prompt attacks typed by origin, with provenance and a keyed content digest (#2647, ADR-0058)

**What changes.**

- A prompt-attack guardrail verdict now raises a security signal. A finding
  only in a tool result or an envelope of a request the agent worker or a
  first-party engine built is `content.prompt_injection`, with the user as
  **affected** and the content's provenance (kind, toolkit, document and
  record ids, keyed content digest). A finding in the caller's own turn,
  alone or with untrusted parts, is the caller's `content.jailbreak`. Any
  prompt attack on a request a client assembled is `content.jailbreak` with
  `origin: client`.
- The gateway stores two new labels on each prompt-attack verdict row,
  `origin:<server|client>` and `found_in:<user_turn|tool_result|envelope>`,
  so reconcile types a row exactly as the stream did. Verdict rows written
  before this release have no `origin:` label and raise no signal, on the
  stream or on reconcile: the reconciled-signal count does not move.
- Taxonomy 1.7.0: `content.prompt_injection` and `content.jailbreak` accept
  the dispositions `warned` and `masked` (severity `medium`).
- No migration.

**Who is affected.** Installs with gateway security signals (NATS) and a
prompt-injection detector. Expect new `content.prompt_injection` and
`content.jailbreak` signals.

**What to do.**

1. **Upgrade elitea-main before the LLM gateway.** An older elitea-main
   misrecords these signals without any rejection count: it ignores the
   actor role and the provenance, so it stores an injection as the reading
   user's own act (subject, no source); it refuses and removes a
   client-origin jailbreak and a `warned` or `masked` prompt attack.
2. To group injections by content, mount the gateway content digest key
   (`ELITEA_SECURITY_SIGNALS_CONTENT_DIGEST_KEY_FILE`) on the gateway.
   Without it, injection signals carry no digest; everything else works.

See *Content controls › Prompt attacks: type follows origin*.
