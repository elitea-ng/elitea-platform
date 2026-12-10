# Database: an owner role for migrations and provisioning, an app role at runtime (#2965, epic #2949)

**What changed.** The platform can now run with two PostgreSQL roles instead of
one:

- the **owner** role runs the migration Jobs (elitea-main, DeepWiki,
  Inventory) and owns every object, as the one role did before;
- the **app** role runs elitea-main, the scheduler, the LLM gateway and the
  DeepWiki and Inventory hosts. It has `SELECT`, `INSERT`, `UPDATE` and
  `DELETE` on tables and nothing else: no `CREATE`, and it owns nothing.

Shared migration 0370 adds `elitea_runtime.grant_app_role`. After every run,
elitea-migrate calls it for the app role (`ELITEA_APP_ROLE`, or the user of
`ELITEA_APP_DATABASE_URL`). It grants the rights on every existing object and
sets the default privileges, so every later table gets the same rights. Every
new per-project schema (`p_<id>`) gets them too.

elitea-main creates a project's schema while it serves traffic. It does this
DDL, and the schema drop of a deleted project, on a separate pool of 2 owner
connections per replica (`DATABASE_OWNER_URL`). Each of those operations
writes an audit event (`tenant_schema.create`, `tenant_schema.migrate`,
`tenant_schema.drop`) with the project id. Every other statement runs as the
app role.

**Who is affected.** Nobody is changed by the upgrade alone. Without
`postgresql.ownerExistingSecret` (the chart) or `DATABASE_OWNER_URL` and
`ELITEA_APP_ROLE` (compose and other installs), everything runs as one role, as
before. elitea-migrate and elitea-main then log a warning at start.

**What to do (optional, recommended).** To move an existing install to two
roles:

1. Create the app role, as an administrator. Do not make it a member of the
   owner role.

   ```sql
   CREATE ROLE elitea_v2_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT
     PASSWORD '<app-password>';
   GRANT CONNECT ON DATABASE elitea_v2 TO elitea_v2_app;
   ```

   On Cloud SQL, create it with `gcloud sql users create`, then
   `REVOKE cloudsqlsuperuser FROM elitea_v2_app;`. With `dbInit.enabled`, the
   hook creates the role and grants `CONNECT` from the app DSN itself.
2. Make a new Secret, `elitea-main-db-owner`, with the DSN that
   `elitea-main-db` holds today (the owner).
3. Change `elitea-main-db` to the app DSN (`postgres://elitea_v2_app:...`).
   If elitea-main uses the chart's PgBouncer, put the app role's user and
   password in the pooler's credentials Secret (`pgbouncer.credentialsSecretName`)
   as well. The owner DSN goes straight to PostgreSQL, not through the pooler.
4. Set `postgresql.ownerExistingSecret: elitea-main-db-owner` and upgrade.
   The migrate Job connects as the owner and grants the app role. The new
   pods then connect as the app role.

The chart refuses `ownerExistingSecret` when `postgresql.existingSecret` is
empty or `main.migrations.enabled` is false: then nothing grants the app role.
The app role can read the migration ledger (`elitea_runtime.schema_migrations`)
and cannot change it. elitea-main does not start when `DATABASE_OWNER_URL`
cannot connect.

Steps 2 to 4 go in one upgrade. If the app role exists but the grant has not
run yet, the services start and every query fails with "permission denied".

The DeepWiki and Inventory migrate Jobs connect as the owner too, unless
`deepwiki.secrets` or `inventory.secrets` name their own database. In the
chart the LLM gateway reads `postgresql.existingSecret`, so it moves to the app
role with elitea-main; it runs no DDL. The worker's agent-state database keeps
its role until #2966. The compose overlay
`deploy/docker-compose.database-roles.yml` moves only elitea-main and the
scheduler; there the gateway keeps the owner DSN until #2966.

To roll back, point `elitea-main-db` at the owner DSN again and unset
`postgresql.ownerExistingSecret`. The grants stay and do no harm. To remove
them: `REASSIGN OWNED BY elitea_v2_app TO elitea_v2; DROP OWNED BY
elitea_v2_app;` (the app role owns nothing, so this drops only its grants).

**Not in this change.** The audit tables are not append-only at the grant
level yet: the app role can still `UPDATE` and `DELETE` `centry.audit_events`,
because the retention sweep and the erasure path run as that role. The
triggers that refuse a change of a chained row are unchanged. A follow-up
story moves those paths to owner functions and revokes the rights.
