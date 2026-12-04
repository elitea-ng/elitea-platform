# Guardrail row changes are audited and raise platform.control_disabled (#2636, ADR-0058)

**What changes.**

- Every create, update and delete of a guardrail row under
  `/gateway/governance` writes one `ai.elitea.security.v1.config.changed`
  security audit event (actions `config.guardrail.created`, `.updated`,
  `.deleted`) in the same transaction as the change. It names the row id,
  the kind, the name when it is a reason code, the fields that changed and
  the effective fail mode, never a pattern, term list, adapter URL or
  secret reference.
- Disabling an enabled guardrail row, deleting it or changing it into
  another kind raises the security signal `platform.control_disabled` with
  the change kind `guardrail_row_disabled`; an effective fail mode that goes
  from `closed` to `open` raises it with `fail_mode_open`. Both are `high`.
- `platform.control_disabled` no longer coalesces: each detection-weakening
  change is its own ledger row and its own exported signal. The signal
  taxonomy version is now 1.4.0.
- A governance write now runs in one transaction that locks the stored row.
  If the audit event cannot be written, the change is refused with HTTP 500
  and nothing is changed.

**Who is affected.** Administrators who edit guardrail rows, and SIEM rules
on `platform.control_disabled` or on `signal.taxonomy_version`. No schema
change, no Helm key and no migration. Signals are recorded only once the
deployment key is in place.

**What to do.** Nothing. A SIEM that keyed alerts on the coalesced window
of `platform.control_disabled` now receives one signal per change.
