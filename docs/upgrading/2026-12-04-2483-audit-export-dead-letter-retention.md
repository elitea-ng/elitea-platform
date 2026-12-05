# elitea-main and elitea-scheduler: export dead letters follow the retention of their source and are erased with the project and the person (#2483, ADR-0058)

**What changes.**

- Shared migration 0310 gives `elitea_runtime.audit_export_dead_letters` two
  columns: `stream` (the relay stream: `admin_audit`, `run_steps` or
  `security_audit`), filled for every existing row from its `source_ref`, and
  `project_id` (the event's tenant project, empty for a platform event),
  filled from the stored envelope. It adds an index on
  `(project_id, dead_lettered_at)` and a new table,
  `elitea_runtime.audit_export_dead_letter_classes`. That table maps each
  stream to the data class whose retention its dead letters follow:
  `admin_audit` to `admin_audit`, `run_steps` to `step_record`, and
  `security_audit` to `security_audit`.
- A new elitea-scheduler routine, `scheduler.export_dead_letter_retention`,
  runs hourly. It deletes dead letters older than the maximum of their class,
  resolved the way that class's own sweep resolves it. For `admin_audit` and
  `security_audit`, the saved platform row applies, and until one is saved,
  `AUDIT_RETENTION_DAYS` and `SECURITY_AUDIT_OUTBOX_RETENTION_DAYS`. For
  `step_record`, the platform row applies, together with the project
  overrides. It deletes in batches and pauses during a maintenance window.
- **`security_audit` dead letters are still kept forever by default.** That
  class has no maximum unless you set one.
- Deleting a project deletes its dead letters.
- Deleting a user account deletes, in the same transaction, every dead
  letter whose stored envelope names the person: their user id as the actor
  or as a `user` target, their principal reference `user:<id>`, or their
  e-mail address anywhere in the envelope. A legal hold does not keep these
  copies. The events stay in their source tables, where the hold applies.
- Once the last dead letter that names a disabled sink record is gone, the
  next export pass deletes that record.

**Who is affected.** Every install runs the migration. The first sweep after
the upgrade deletes the existing dead letters that are older than their
class's maximum. With the defaults, that means `admin_audit` dead letters
older than 365 days (or your `AUDIT_RETENTION_DAYS`). `run_steps` and
`security_audit` dead letters are kept unless you set a maximum.

During a rolling upgrade, a replica of the previous release still writes dead
letters without the new columns. A trigger fills them from the row, so those
dead letters follow their class too.

**What to do.** Nothing. If you need a dead letter beyond its class's
maximum, export it before the upgrade, or raise the maximum of its class.
See the admin guide, *Audit evidence and retention*, section *Export dead
letters: retention and erasure*.
