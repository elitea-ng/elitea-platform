# Database: export positions move through owner functions, and the security_audit retention window is the owner's (#3673)

**What changed.** Shared migration 0391 follows #3579 (shared 0389) and
closes two writes the app role could still make:

- **Export positions.** The retention sweeps hold back every row past the
  slowest export sink's position (`elitea_runtime.audit_export_cursors`).
  With separate database roles, the app role no longer has `INSERT` or
  `UPDATE` on that table. elitea-main's export relays move positions through
  owner functions (`elitea_runtime.audit_export_position_start`,
  `_advance`, `_ack_state`, `_rewind` and
  `audit_export_security_position_advance`). A position only moves forward,
  and only onto a row the export can read (never past a transaction that
  is still open). A backfill moves a position back only. The app role keeps `SELECT` and `DELETE`: a removed
  sink or a deleted partition still releases its positions. The scheduler
  role reads positions and cannot move them. Deleting positions and
  disabling sink records stay with the app role (follow-up #3683).
- **The saved `security_audit` window.** The platform `security_audit` row of
  `elitea_runtime.retention_policy` (Admin › **Data retention**, the security
  audit outbox) is now refused to every role but the owner, like the
  `admin_audit` row since 0389. elitea-main saves it on its owner pool.

**Who is affected.**

- **Two-role installs** (`postgresql.ownerExistingSecret`): saving the
  `security_audit` retention policy now needs elitea-main's owner pool. With
  `main.tenantOwnerPool.enabled: false` the save answers 409; save the row as
  the owner in SQL instead:

  ```sql
  INSERT INTO elitea_runtime.retention_policy (data_class, scope, max_age_days, updated_by)
  VALUES ('security_audit', 'platform', 365, <your user id>)
  ON CONFLICT (data_class) WHERE scope = 'platform'
  DO UPDATE SET max_age_days = EXCLUDED.max_age_days, updated_by = EXCLUDED.updated_by, updated_at = now();
  ```

- **During the rolling upgrade** on a two-role install, an elitea-main
  replica of the previous release can no longer write export positions once
  the migrate Job has run. Its export passes fail and log `permission denied`
  for `audit_export_cursors`. Nothing is skipped or lost: the positions stay
  where they were, and the new release resumes from them. Its `security_audit`
  policy save fails the same way until it is upgraded.
- **Operators who move positions by hand** (for example to skip a stream
  after an incident) must connect as the owner. `DELETE` of positions, which
  the admin guide describes for switching the export off, still works as the
  app role.
- **Single-role installs** see no change.

**What to do.** Nothing beyond the upgrade. Plan `security_audit` retention
changes after every elitea-main replica runs this release.
