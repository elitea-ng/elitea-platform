# Security signals: a finding in another participant's message names its author (#3444, ADR-0058)

**What changed.** The Rust worker and the desktop app now write the
provenance kind `message` on each history message that another participant
wrote. This includes people-only messages. The gateway types a
prompt-attack finding in such a message as a participant's message:

- In another person's run, the finding is `content.prompt_injection`. The
  reader is affected, and `provenance.kind` is `participant_message`.
  elitea-main resolves the author from the message group and stores it as
  `provenance.author`.
- In the run of the person who wrote the message, the finding is their own
  `content.jailbreak` with `found_in:self_supplied`. elitea-main verifies the
  claim against its records, as for an attachment or a skill.

Before, such a finding was `content.prompt_injection` with
`provenance.kind` `tool_result` and `provenance.toolkit` `message`. It had
no author, whoever wrote the message.

**Who is affected.** Operators whose SIEM rules or saved searches match
`provenance.toolkit` `message` on security signals. New signals of this kind
carry `provenance.kind` `participant_message` and no toolkit. The
`derived.injection_author` rule now also counts injections from
participants' messages.

Two things keep the earlier form:

- Signals stored before the upgrade keep their old provenance.
- An agent session stores each history message once. A message that a
  session stored before the upgrade keeps the earlier envelope when a later
  turn reads it again. A finding in it stays a `tool_result` named
  `message`. Messages that a session stores after the upgrade use the new
  form.

**What to do.** Change SIEM rules that match the old provenance to match
`provenance.kind` `participant_message`. Keep the old match while existing
conversations are in use. Nothing else: no migration, no configuration
change, and the envelope grammar version stays 1 (the field existed
already).
