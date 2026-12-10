# Attested desktop findings and derived.local_injection (#2703, ADR-0058)

**What changes.**

- A finding only in a tool result or envelope of a desktop Local work
  request whose signature verified (#2573) is now
  `content.prompt_injection` with `origin: client_attested` and the person
  as **affected**, with the tool the request names in
  `provenance.toolkit`, marked claimed. Before, every desktop finding was
  `content.jailbreak` with `origin: client`, and it still is for a finding
  in the person's own turn or on an unsigned request.
- The same holds for a message another participant of a shared
  conversation wrote, which the desktop app seeds from the conversation's
  history: it is now signed as untrusted content, so an injection in it is
  `content.prompt_injection` with `origin: client_attested` and
  `provenance.kind` `participant_message`, the person affected. The
  desktop app also writes any envelope delimiter the person types as plain
  text, so their own message can never pose as another participant's.
- New rule `derived.local_injection`: attested findings in 5 distinct
  desktop turns of one person within 1 hour (threshold 5, window 1 hour,
  minimum confidence `medium`), severity `medium`. It is notify only
  (label `response:notify_only`) and names the person as affected.
- An attested signal counts nowhere else: no `derived.injection_source`,
  `derived.injection_author` or `derived.repeated_prompt_attack` counter,
  no automatic response, and reconcile never rebuilds it.
- Signal taxonomy version 1.17.0.

**Who is affected.** Security teams reading security signals of deployments
with signed desktop builds; people on the desktop app (a new desktop
release is needed for the participant-message part).

**What to do.**

- SIEM: filter on `signal.origin`. `client_attested` is a lead that a
  person's own device fed their model untrusted content; it is not evidence
  against the person or against a third-party source. A rule of your own
  that counts `content.jailbreak` from desktops will see fewer of them, as
  findings in local tool results move to `content.prompt_injection`.
- Route `derived.local_injection` with the notification routes, if you want
  it; nothing else is needed.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/audit-evidence-and-retention.mdx`
  (Detection rules) and `apps/elitea-docs/src/content/docs/reference/security-signal-types.mdx`.
