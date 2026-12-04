# Security signals: role, membership and provider route changes (#2510, ADR-0059 R1.6)

**What changes.**

- The signal taxonomy is version **1.1.0**. It adds three types, each derived
  from one `admin.access.changed` security audit event, in the transaction of
  the change:
  - `access.admin_role_changed`: `medium`; `high` (rating `raised`) for
    `super_admin` or `admin`, a locked role, the source `bootstrap` or
    `operator`, or a change that adds `security.signals.reidentify`.
  - `access.admin_membership_granted`: a central membership write that adds a
    role, by an actor who is not a member of the project. `medium`; `high`
    when the new member holds an administration role or the write is a bulk
    invite.
  - `platform.llm_route_changed`: `high`; a floor type.
  - Each is `critical` (rating `break_glass`) when the change was made under
    an elevation. A review confirmation is not: the reviewer is not elevated.
- These three types never coalesce: each change is its own ledger row, with
  its own severity (`no_coalesce: true`, `window_seconds: 0` in
  `signal-taxonomy.json`).
- A signal names its audit event in the label `audit_event:<event id>` and
  carries `rating:<value>`. It is never derived from `grant.changed`.
- A signal that cannot be recorded is counted on
  `elitea.security_signal.ingest` (Prometheus
  `elitea_security_signal_ingest_total`) and dropped. The admin change and its
  audit event always commit.
- **No signal is stored yet.** Signals need the deployment key that ADR-0058
  E0.14a (#2560) loads. Until it ships, each derived signal is refused before
  any write and counted with `result="rejected"`, `reason="digest_key"`.
  Expect that counter to rise with admin changes after this upgrade. It does
  not mean anything is broken.

**Who is affected.** SIEM teams and operators who watch the signal ingest
counter. Once signals are stored, these three types reach the sinks that are
configured to receive signals.

**What to do.** Nothing on upgrade. To prepare rules, key them on
`signal.default_severity` and the `rating:` label, and build them on these
signals or on `admin.access.changed`, not on `grant.changed`.
