# Database: a role for elitea-scheduler, the audit retention window is the owner's, erasure only after the account delete (#3579)

**What changed.** Shared migration 0389 closes three things the app role
could still do after #3486 (shared 0381):

- **The sweep.** elitea-scheduler can connect with a role of its own. The
  elitea-main migration Job grants it what the app role has and, alone,
  `EXECUTE` on `elitea_runtime.audit_events_retention_batch`, and takes that
  right from the app role (`elitea_runtime.grant_scheduler_role`). The role is
  recorded in the database, so a later migration run does not give the sweep
  back to the app role.
- **The saved window.** A trigger on `elitea_runtime.retention_policy`
  refuses the platform `admin_audit` row (Admin › **Data retention**, the
  admin audit trail) to every role but the owner. elitea-main saves that row
  on its owner pool (`DATABASE_OWNER_URL`), which until now ran only the
  tenant schema DDL. Every other row is unchanged.
- **Erasure.** The audit erasure functions refuse a person whose account
  still exists. elitea-main's account delete now deletes the account first and
  erases the email after, in the same transaction. A deleted account id is
  recorded by the owner (`elitea_runtime.audit_deleted_accounts`), and an
  account row with a recorded id is refused to every role but the owner, so
  an account cannot be deleted, erased and put back with its id. Account ids
  come from a sequence; the product never reuses one. A restore tool that
  puts deleted accounts back with their ids must run as the owner.

**Who is affected.**

- **Two-role installs** (`postgresql.ownerExistingSecret`, or
  `DATABASE_OWNER_URL` and `ELITEA_APP_ROLE`): saving the `admin_audit`
  retention policy now needs elitea-main's owner pool. With
  `main.tenantOwnerPool.enabled: false` (no `DATABASE_OWNER_URL`), the save
  answers 409; save the row as the owner in SQL instead:

  ```sql
  INSERT INTO elitea_runtime.retention_policy (data_class, scope, max_age_days, updated_by)
  VALUES ('admin_audit', 'platform', 365, <your user id>)
  ON CONFLICT (data_class) WHERE scope = 'platform'
  DO UPDATE SET max_age_days = EXCLUDED.max_age_days, updated_by = EXCLUDED.updated_by, updated_at = now();
  ```

- **During the rolling upgrade**, an elitea-main replica of the previous
  release fails an account delete (it erases before it deletes, which the
  database now refuses; the delete rolls back and nothing is lost) and, on a
  two-role install, the `admin_audit` policy save. Both work once every
  elitea-main replica runs this release. Plan account deletes after the
  rollout.
- **Single-role installs** see no change.
- **Nobody gets a scheduler role from the upgrade alone.** Without one, the
  app role keeps the sweep, as before.

**What to do (recommended for two-role installs).**

1. Create the role, as an administrator:

   ```sql
   CREATE ROLE elitea_v2_scheduler LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT
     PASSWORD '<scheduler-password>';
   GRANT CONNECT ON DATABASE elitea_v2 TO elitea_v2_scheduler;
   ```

   On Cloud SQL, create it with `gcloud sql users create`, then
   `REVOKE cloudsqlsuperuser FROM elitea_v2_scheduler;` and
   `ALTER ROLE elitea_v2_scheduler NOCREATEDB NOCREATEROLE;`. With
   `dbInit.enabled`, the hook creates the role and grants `CONNECT` from the
   DSN itself. If you took `CONNECT` on the platform database from `PUBLIC`
   yourself, grant it to the new role by name.
2. Make a Secret `elitea-scheduler-db` with the scheduler role's DSN, and set
   `postgresql.schedulerExistingSecret: elitea-scheduler-db`
   (`postgresql.schedulerKey` defaults to `database-url`). If the scheduler
   connects through your own PgBouncer, add the role to its users.
3. Upgrade. The migrate Job grants the role and takes the sweep from the app
   role; then the scheduler pods connect with the new role.

Outside the chart: run `elitea-migrate` with `ELITEA_SCHEDULER_ROLE` (or
`ELITEA_SCHEDULER_DATABASE_URL`, whose user is read), and point the
scheduler's `DATABASE_URL` at the role. The full standalone stack does this
with `elitea_scheduler` (`deploy/runtime/database-app-role.sql` creates it).

Steps 2 and 3 go in one upgrade. Between the grant and the new scheduler pods,
a scheduler still on the app role deletes nothing and logs one warning per
pass (`auditretention: the database role may not delete audit rows`), with a
hint that names the scheduler role.

The migration refuses a scheduler role that is the app role, the gateway
role, the owner, or a member of the owner; the chart refuses a
`schedulerExistingSecret` that names the app, owner or gateway DSN, or one
set with `main.migrations.enabled: false`.

**Rollback.** Unset `postgresql.schedulerExistingSecret`. Then, as the owner,
run `SELECT elitea_runtime.forget_scheduler_role();` and run the migrate Job
again: the app role gets the sweep back. Until then the migrate Job logs a
warning that a scheduler role is recorded and none is configured. The
scheduler role's grants stay and do no harm; to remove them:
`REASSIGN OWNED BY elitea_v2_scheduler TO elitea_v2; DROP OWNED BY
elitea_v2_scheduler;`.

**Not in this change.** The app role still writes the audit export positions
(`elitea_runtime.audit_export_cursors`), which elitea-main's export relay
moves. A forged position can release the export hold on a row that is already
past the retention window (the row goes without an expiry loss record); it
cannot make the sweep delete a row inside the window. The `security_audit`
retention row keeps its current rights.
