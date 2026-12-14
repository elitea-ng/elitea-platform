# Database: sink disable, sink delete and position release go through owner functions with an audit record (#3683)

**What changed.** Shared migration 0392 follows #3673 (shared 0391). The
retention sweeps hold back the rows the slowest enabled export sink has not
received. Disabling or deleting a sink record, or deleting its positions,
releases that hold. With separate database roles:

- The app role loses `DELETE` on `elitea_runtime.audit_export_cursors` (0391
  already took `INSERT`, `UPDATE` and `TRUNCATE`).
- The app role loses `DELETE`, `TRUNCATE` and `UPDATE` of the `enabled`,
  `name`, `origin` and `project_id` columns (what a retention hold reads)
  and of `id`, `created_at`, `created_by` and `seeded_fresh` on
  `elitea_runtime.audit_export_sinks`. It keeps `INSERT` and `UPDATE` of
  every other column. The column grants are recomputed by
  elitea-migrate on every run, so a column a later migration adds is granted
  too.
- elitea-main disables, deletes and releases through owner functions
  (`elitea_runtime.audit_export_sink_disable`, `audit_export_sink_delete`,
  `audit_export_positions_release`). Each refuses (SQLSTATE 42501) unless the
  same transaction wrote a security audit event about that sink that
  records the operation (`config.changed`, resource type
  `audit_export_sink`): action `audit_export.sink.deleted` for a delete, the
  reason `control_disabled:sink_disabled` for a disable, and either of those
  or action `audit_export.sink.positions_released` for a release. Every product path
  writes one: an administrator's or a project owner's change, the retiring
  of an operator sink no longer configured (`system:operator_sink_retired`),
  the removal of a deleted project's sinks (`system:project_deletion`), and
  the release of a sink's signal positions when its signal switch turns off
  (`system:signal_export_switch`, action
  `audit_export.sink.positions_released`, new).
- `audit_export_sink_enable` enables a record and needs no event (enabling
  releases nothing). `audit_export_release_gone_partitions` releases the
  signal positions of a deleted project's partition and checks that itself.
- The scheduler role gets none of these functions.

The admin and project sink APIs answer as before.

**Who is affected.**

- **During the rolling upgrade** on a two-role install, once the migrate Job
  has run, an elitea-main replica of the previous release is refused every
  statement that names the `enabled` column or deletes a sink record or a
  position. PostgreSQL checks column privileges when it plans a statement,
  even if no row matches. On such a replica:
  - every export pass fails at "ensure sink records" and logs
    `permission denied`, so that replica exports nothing;
  - every administrator or project sink update (of any field, even the
    target) and every sink delete is refused;
  - a restarted replica's operator sink boot sync fails.

  Nothing is lost: positions stay where they are, and the new release
  resumes from them. Keep the rollout short, and make no sink changes
  until every replica runs this release.
- **Operators who release positions by hand** (switching the export off, or
  retiring sink records after an incident, as the admin guide describes)
  must connect as the owner.
- **SIEM rules.** The new action `audit_export.sink.positions_released` and
  the three `system:` principals above may appear in the security audit
  stream.
- **Single-role installs** keep every privilege. The new events (the
  export's retiring of a sink, a signal switch turning off) appear there
  too.

**What to do.** Nothing beyond the upgrade. Plan sink disables and deletes
after every elitea-main replica runs this release.
