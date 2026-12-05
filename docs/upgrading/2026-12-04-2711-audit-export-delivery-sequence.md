# elitea-main: audit export positions per partition and a delivery_seq on every exported audit trail and step record event (#2711, ADR-0058)

**What changes.**

- Each export sink now has one `delivery_seq` counter on its record
  (`elitea_runtime.audit_export_sinks.delivery_seq_next`, from shared
  migration 0305). Every `admin_audit` and `run_step` event the sink
  receives carries the next value in the new envelope field `delivery_seq`
  (and, over OTLP, the attribute `elitea.audit.delivery_seq`). The values
  start at 1 and have no gap, across both streams, every chain partition and
  every Main replica. The counter holds the highest value handed out. Each
  position (`elitea_runtime.audit_export_cursors.delivery_seq`) records the
  value of the last event it delivered.
- A value is used only when its event is settled: accepted, or dead-lettered.
  A dead-lettered event leaves a gap in the sequence on purpose. A retry
  after an outage carries the same value.
- When two Main replicas record a delivery at the same moment, the one that
  loses sends its batch again with new values. It never renumbers what was
  recorded. A receiver may therefore see one value on two different events.
  It counts every delivery when it looks for gaps, and deduplicates on
  `event_id` as before.
- The webhook delivery id (`X-Elitea-Delivery`) now also covers the
  `delivery_seq` values. A retry of the same batch keeps its id. A batch sent
  again with new values gets a new id.
- `security_audit` events carry no `delivery_seq` yet. Their stream is
  acknowledged per outbox row, not through a position, so they are not in
  the sequence.
- The relay keeps one position per chain partition. `admin_audit` and
  `run_steps` still have a single position per sink. A stream with several
  partitions (the security signal stream, in a later release) serves them
  round robin, and a partition whose batch fails stops for that pass while
  the others keep moving.

**Who is affected.** Installs that export audit evidence to a SIEM.
Receivers that validate events strictly against `elitea.audit.v1` already
accept the optional field. No migration runs for this change.

During a rolling upgrade a replica of the previous release still exports
without `delivery_seq` and without recording the counter. Until every replica
runs this release, some events may arrive without the field. The sequence
starts once the new release records its first delivery.

**What to do.** Nothing for the upgrade. To detect withheld events, track
`delivery_seq` per sink in your receiver and compare its gaps with the dead
letters. See the reference *Audit event schema*, section *delivery_seq and
finding a gap*.
