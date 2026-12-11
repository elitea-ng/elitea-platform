# Database: the LLM gateway's role and the worker's agent-state role (#2966, epic #2949)

**What changed.** Two services can now run with a database role narrower than
the app role of #2965:

- the **LLM gateway** role reads its budget, model and price tables, writes its
  ledger and request log, reads `elitea_runtime.execution_jobs`,
  `agent_execution_jobs` and `retention_policy`, and reads each project's
  `configuration` table. It has **no right on `centry.secrets_key` or
  `centry.secrets_data`**, no other `centry` or legacy-era table
  (`auth_core__user` included), and no `CREATE`. Shared migration 0377 adds
  `elitea_runtime.grant_gateway_role`; elitea-migrate calls it after every run
  for `ELITEA_GATEWAY_ROLE`, or the user of `ELITEA_GATEWAY_DATABASE_URL`.
  Project provisioning grants a new project's `configuration` table to it.
- the **worker** role connects to the agent-state database only and has DML on
  its tables. Agent-state migration 0018 adds `elitea_runtime.grant_worker_role`;
  `elitea-migrate -agentstate` calls it for `ELITEA_WORKER_ROLE`, or the user of
  `ELITEA_WORKER_DATABASE_URL`. `REVOKE CONNECT ON DATABASE <platform> FROM
  PUBLIC` keeps it out of the platform database.

**Who is affected.** Nobody is changed by the upgrade alone; the dbInit hook
changes no `CONNECT` right without `agentStateMigrations.ownerDatabaseSecret`. Without
`postgresql.gatewayExistingSecret` the gateway keeps `postgresql.existingSecret`;
without `agentStateMigrations.ownerDatabaseSecret` the agent-state Job and the
worker keep one role. `elitea-migrate -agentstate` then logs a warning. The
release notes warn when the worker's DSN is read from the platform database
Secret, and the dbInit hook warns when the worker connects as the platform role.

**Before you start.** The gateway role needs a gateway that takes provider
secrets from elitea-main (#2974). An older gateway reads the project vault, and
as this role every keyed provider call fails with "permission denied for table
secrets_key". The chart refuses `postgresql.gatewayExistingSecret` until it
ships that gateway (`llmGateway.credentialClient`). The migrate Job logs a
warning when the grant takes a vault right away from the role.

The agent-state tables must belong to the owner the agent-state Job connects
as. If an earlier release migrated them as the worker's or the app role, the
Job fails and names the tables. Hand them over first, as their current owner or
a superuser, on the agent-state database:

```sql
DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT c.relname, c.relkind FROM pg_class c
             JOIN pg_namespace n ON n.oid = c.relnamespace
            WHERE n.nspname = 'elitea_runtime' AND c.relkind IN ('r', 'p', 'S')
  LOOP
    EXECUTE format('ALTER %s elitea_runtime.%I OWNER TO elitea_v2',
                   CASE r.relkind WHEN 'S' THEN 'SEQUENCE' ELSE 'TABLE' END, r.relname);
  END LOOP;
END $$;
ALTER SCHEMA elitea_runtime OWNER TO elitea_v2;
```

**What to do (optional, recommended).**

1. Create the two roles as an administrator, and limit `CONNECT` (the SQL is in
   the deployment docs, Deploy from scratch: "The gateway's role and the
   worker's role"; Cloud SQL in "GKE with Argo CD"). With `dbInit.enabled` the
   hook does this itself from the DSNs once `ownerDatabaseSecret` is set (step
   3). It then takes `CONNECT` on the platform database from `PUBLIC` and
   grants it back by name to the app, owner, gateway, administrator and
   PgBouncer roles. List every other role that connects to it (monitoring,
   backup, a DeepWiki or Inventory role with its own DSN) in
   `dbInit.platformConnectRoles` first, or it loses access.
2. Make a Secret `elitea-llm-gateway-db` with the gateway DSN, and set
   `postgresql.gatewayExistingSecret: elitea-llm-gateway-db`.
3. Change `agent-checkpoint-connection` in the worker material Secret to the
   worker role's DSN. Make a Secret with the agent-state database's OWNER DSN
   (the role that owns its tables today, usually `elitea_v2`), and set
   `agentStateMigrations.ownerDatabaseSecret.name` and `.key` to it.
   `agentStateMigrations.enabled` must be true.
4. Upgrade. The migration Jobs grant both roles, then the pods connect with
   them.

Steps 2 to 4 go in one upgrade. Without the grant, the services start and
every query fails with "permission denied".

elitea-main's compiled-snapshot and Code debug pools read the same
`agent-checkpoint-connection` file, so they connect to the agent-state
database as the worker role too; they need nothing more.

**Rollback.** Unset `postgresql.gatewayExistingSecret` and
`agentStateMigrations.ownerDatabaseSecret`, and point
`agent-checkpoint-connection` at the owner again. The grants stay and do no
harm. To let every role connect again: `GRANT CONNECT ON DATABASE elitea_v2 TO
PUBLIC;`.

**Not in this change.** The compose overlay
`deploy/docker-compose.database-roles.yml` and the native runner keep one
role for the gateway and the worker.
