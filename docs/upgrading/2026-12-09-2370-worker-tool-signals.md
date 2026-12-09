# Worker: tool refusals raise security signals (#2370, ADR-0058 E3.2)

**What changes.** The agent worker now raises a security signal when one of
its tool controls refuses a call: `tool.denied` (labels `control:envelope`,
`control:catalogue`, `control:grant` or `control:unattended`) for a call past
its tool envelope limit, a governed or MCP operation the catalogue does not
serve, a deployment-blocked tool or a sub-agent tool outside its grant, and an
untrusted skill script in an unattended run; `tool.untrusted_read_then_act`
(`approval_required`) when the "read untrusted, then act" rule asks for a
confirmation; and `tool.definition_changed` (`reason:pin_mismatch` or
`reason:undeclared_call`) for a remote MCP tool that no longer matches its
pin and for a model call to a tool the request did not declare. Each names the
tool and its toolkit type, never the call's arguments or result. Main stores
it with the run's agent and conversation.

**Who is affected.** Operators who read the signal ledger or the audit export
(SIEM): these types now have rows. No migration, no setting, no change to
what a refused call answers.

**What to do.** Roll out elitea-main before the workers (any release with
#2369 accepts the frame). Review SIEM rules that key on these types: they had
no producer before.
