# Security signals: break-glass access (#2518, ADR-0059 R2.4)

**What changes.**

- The signal taxonomy is version **1.2.0**. It adds four types:
  - `access.break_glass_activated`: `critical`. An elevation started, on any
    path, including a sealed sign-in. Never coalesces. Labels `elevation:`,
    `path:`, `level:`, and `approver:none` when no approver was involved.
  - `access.break_glass_refused`: `high`. A refused sealed sign-in, or a
    denied elevation request. A refused sign-in names no person: refusals
    from one client within one 60-second window are one ledger row, and the
    window counts the further ones. A denial is keyed by its requester.
  - `access.break_glass_review_overdue`: `high` once a day while a review is
    overdue; `critical` (rating `terminal`) once, for the move to
    `unreviewed_no_reviewer`. Never coalesces.
  - `access.admin_local_signin`: `high`. An administrator's Form sign-in while
    an identity provider is configured. At most one per person per UTC day;
    every sign-in keeps its audit event.
  - The three `access.break_glass_*` types are floor types.
- Requesting break-glass approval off raises `platform.control_disabled` with
  the change kind `break_glass_approval_off` (`critical`, label
  `change:break_glass_approval_off`), at the request, not when the switch
  takes effect after its delay. Cancelling it does not withdraw the signal.
- The signals are derived from the `admin.elevation` events, the decision
  event of a refused sealed sign-in and the approval switch event, in the
  same transaction. The daily overdue raise has no audit event: the elevation
  reconciler ingests its signal in the transaction of the raise.
- A signal that cannot be recorded is counted on
  `elitea.security_signal.ingest` (Prometheus
  `elitea_security_signal_ingest_total`) and dropped. The step and its audit
  event always commit.
- **No signal is stored yet.** As for the other derived signals, the
  deployment key of ADR-0058 E0.14a (#2560) is needed. Until it ships each
  signal is counted with `result="rejected"`, `reason="digest_key"`.

**Who is affected.** SIEM teams that map signal types: the four new types
(OCSF class 2004 for the three `access.break_glass_*` types, 3002 for
`access.admin_local_signin`, from ADR-0058) may need a mapping, and the rating
value `terminal` is new.

**What to do.** Nothing on upgrade. Add the four types to the SIEM mapping and
key rules on `signal.default_severity` and the `rating:` label.
