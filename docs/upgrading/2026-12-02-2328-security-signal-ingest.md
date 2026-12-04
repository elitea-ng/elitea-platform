# Security signal ingest: ownership, attribution and redelivery (#2328, ADR-0058)

**What changes.**

- Elitea has one ingest step for security signals. It checks each signal
  against the signal type registry (type, disposition, severity, declared
  detector), stores it in the partition of the project whose control fired
  (the platform partition for a signal with no project, a derived signal
  that spans projects and every `platform.*` signal), and attaches the
  run's agent, release and conversation from the run records.
  `signal.attribution` is `resolved`, `unresolved`, `stale_lease` or
  `reconciled`.
- A second delivery of an event id stores nothing and returns the stored
  row.
- A signal about a person whose account was deleted while a legal hold
  keeps their mapping is stored with the person withheld (actor `unknown`,
  id `erased-subject`).
- A new metric, `elitea_security_signal_ingest_total`, counts every signal
  offered to ingest by `result` (`ingested`, `subject_withheld`,
  `duplicate`, `rejected`, `failed`) and refusal `reason`.
- No producer calls ingest yet, and the deployment key for keyed digests is
  not mounted yet, so no signal is recorded in this release. No schema
  change, no migration, no configuration or Helm value.

**Who is affected.** Operators who scrape Elitea's metrics: one new counter
appears once producers are connected.

**What to do.** Nothing on upgrade. When the deployment key ships, a sustained
`result="rejected", reason="digest_key"` rate means the key is missing and
signals are not being recorded.
