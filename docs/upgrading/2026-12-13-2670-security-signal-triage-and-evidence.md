# Security signal triage and run evidence in the console (#2670, #2669)

**What changes.** The signal drawer of **Security › Security signals ›
Signals** gains two sections, over existing routes that keep their gates:

- **Triage**: a form for `PUT /api/v2/admin/security_signals/{signal_id}/review`
  and the actions Suspend agent, Open user and Mark as false positive, over
  `POST /api/v2/admin/security_signals/{signal_id}/actions/{action}`. The list
  shows the triage state as a chip.
- **Run evidence**: for a signal that points to a run step, the run's step
  list and the referenced step for a project member who reads evidence
  there, through the project routes; for anyone else, the central
  `POST /api/v2/admin/evidence_references/administration/resolve` after a
  reason code.

The signal detail (`GET /api/v2/admin/security_signals/{signal_id}` and the
project form) now carries `signal.evidence.ref`, the signed, expiring step
reference that the export's reference level already mints, when the step's
content is stored or expired, the signal key set has a signing key, and the
caller holds `runs.evidence.read` on that surface (in the administration
mode centrally, in the project for the project route). A view-only caller
gets no reference. The field was already in the contract; it was always
absent from the detail before.

Client contract 1.122 adds the console actions `security_signals_review`,
`safety_suspend`, `runs_evidence_read` and `security_signals_reidentify` to
`GET /api/v2/admin/console`, and the console disables each control whose
action the caller lacks. The actions are presentation only: every route
keeps its own gate. The contract also documents when the detail carries the
reference.

**Who is affected.** Holders of `security.signals.review` can triage from the
console; Suspend agent also needs `safety.suspend`, and Open user needs
`security.signals.reidentify`, which no built-in role holds. Holders of
`runs.evidence.read`, such as the Security auditor, see the evidence link.
Each central read is audited and raises an `access.evidence_read` signal, as
it already did through the API. A client that stores signal details must not
keep the reference: it is a capability that expires after 7 days.

**No action needed.** No migration and no new setting. Without the signal
signing key no reference is minted and the drawer says there is no link.
