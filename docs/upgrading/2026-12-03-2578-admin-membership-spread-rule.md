# Security signals: a rule for many central membership grants by one actor (#2578, ADR-0059 R1.11)

**What changes.**

- The signal taxonomy is version **1.3.0**. It adds the derived type
  `derived.admin_membership_spread` (`high`, disposition `observed`, not a
  floor type).
- A new default detection rule, `derived.admin_membership_spread`, counts
  `access.admin_membership_granted` signals. Those signals are raised only for
  a central membership write into a project the actor is not a member of. The
  rule raises one derived signal per actor and window when one actor:
  - writes memberships into more than 5 distinct projects within 24 hours, or
  - gives one account memberships in more than 5 distinct projects within 24
    hours.

  The defaults are threshold 6, window 24 hours and minimum confidence
  `medium`. The membership signal has no detector and counts as high
  confidence. Grants by two actors are never added together. A second
  membership in the same project does not count again.
- The derived signal lists up to 20 contributing signals in `folded`. It
  carries the labels `rule:derived.admin_membership_spread` and
  `group:subject`, or `group:subject+target` when the per-account count fired.
  In that case `target` names the account by its surrogate. It belongs to the
  platform partition when the grants span projects.
- **The membership signal now names its recipient.**
  `access.admin_membership_granted` carries
  `target: {"type": "user", "id": "<subject surrogate>"}` for the account
  that received the membership. The id is a surrogate, never a user id. If
  the account is pending erasure under a legal hold, the target is left out
  and the signal is still recorded. Only the content of the signal changes:
  the type, its severity and the envelope schema stay the same.
- The rule can be tuned and cannot be deleted. Its threshold can be 1 to
  10 000 and its window 1 minute to 7 days, and it can be switched off. The
  rules page that does this comes with a later release (ADR-0058 E5.13a). The
  counters are the tables of migration 0298; this change adds no migration.
- **No signal is stored yet.** As for the other signals, the deployment key
  of ADR-0058 E0.14a (#2560) is needed first.

**Who is affected.** SIEM teams that map signal types. Map the new type
(OCSF Detection Finding, class 2004). The membership signal's `target` (OCSF
`user`, the person who got the role) is new content.

**What to do.** Nothing on upgrade. Add `derived.admin_membership_spread` to
the SIEM mapping. Read `target` of `access.admin_membership_granted` as a
surrogate. Resolve it only through an identified export.
