# Security signal triage: review states and response actions (#2407, ADR-0058)

**What changes.**

- Shared migration 0361 creates `elitea_runtime.security_signal_reviews`:
  one append-only row per review or response action on a signal (state,
  reason code, an optional note of at most 500 characters, the action, the
  suspension it created, and the reviewer's user id, replaced by the
  reviewer's surrogate when the account is deleted). It adds no permission:
  `security.signals.review` exists since shared 0327.
- Two admin routes, behind `security.signals.review` in the administration
  mode: `PUT /api/v2/admin/security_signals/{signal_id}/review` and
  `POST /api/v2/admin/security_signals/{signal_id}/actions/{action}`
  (`suspend_agent`, which also needs `safety.suspend`; `open_user`;
  `false_positive`). Under a break-glass elevation they are allowed and the
  audit row is flagged.
- The signal list and detail gain `triage_state`, and the list's
  `triage_state` filter, accepted and ignored before, now filters (`open`
  for `new` or `acknowledged`, or one of `new`, `acknowledged`, `resolved`,
  `false_positive`; any other value answers 400).
- The overview counts leave out signals marked `false_positive`, and the
  open high-severity figure counts only `new` and `acknowledged` signals.
- The account delete now finds the reviews table it already handled, and
  the elitea-scheduler deletion of a project's signals deletes their
  reviews: both were written to skip the table while it did not exist.
- Client contract 1.100.

**Rolling upgrade.** The migration only creates a table and its indexes.
A replica of the previous release reads no reviews: while it serves, its
lists show no `triage_state` and its overview counts false positives, and
it answers the new routes with 404. A `triage_state` value other than `open`
and the four states, which the previous release accepted and ignored, is
refused with 400 by the new one; `triage_state=open`, which it ignored,
now leaves out resolved and false-positive signals.

**Action.** None beyond the upgrade. Grant `security.signals.review` to a
custom administration role if people other than the global and platform
administrators triage signals; give them `safety.suspend` too if they
should suspend agents from a signal.
