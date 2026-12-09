# Security signals: a finding in another participant's message names its author (#3444, ADR-0058)

**What changed.** The Rust worker now writes the provenance kind `message` on
every message of an agent's conversation history that another participant
wrote, and on each people-only message. The gateway types a prompt-attack
finding in such a message as a participant's message:

- read in another person's run, it is `content.prompt_injection` with the
  reader affected and `provenance.kind` `participant_message`; elitea-main
  resolves the author from the message group and stores it as
  `provenance.author`;
- read in the run of the person who wrote it (their own people-only message),
  it is their own `content.jailbreak` with `found_in:self_supplied`, verified
  against Main's records as for an attachment or a skill.

Before, such a finding was a `content.prompt_injection` with
`provenance.kind` `tool_result` and `provenance.toolkit` `message`, with no
author, whoever had written the message.

**Who is affected.** Operators whose SIEM rules or saved searches match
`provenance.toolkit` `message` on security signals: those signals now carry
`provenance.kind` `participant_message` and no toolkit. Signals stored before
the upgrade keep their old provenance. The `derived.injection_author` rule
now also counts injections from participants' messages.

**What to do.** Update SIEM rules that matched the old provenance to match
`provenance.kind` `participant_message`. Nothing else: no migration, no
configuration change, and the envelope grammar version stays 1 (the field
existed already).
