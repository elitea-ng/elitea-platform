-- 0018_worker_role.sql — the worker's own role on the agent-state database
-- (issue 2966, epic 2949; ADR-0011 trust zones).
--
-- The worker runs tenant toolkits and templates in its own process, so its
-- database credential must reach the agent-state store and nothing else.
-- Before this file the agent-state DSN named the platform role, which can also
-- open the platform database.
--
-- elitea_runtime.grant_worker_role(role)
--               grants the worker role CONNECT on this database, USAGE on
--               elitea_runtime, SELECT, INSERT, UPDATE and DELETE on every
--               table of it the CURRENT role (the owner) owns, and USAGE,
--               SELECT and UPDATE on its sequences. It sets default
--               privileges so the tables a later agent-state migration
--               creates are covered. The migration ledger
--               (elitea_runtime.schema_migrations, which elitea-migrate keeps
--               in this database too) is SELECT only. Idempotent. It refuses a
--               role that does not exist, a superuser or CREATEROLE role, and
--               a member of the owner. It does nothing for the owner itself.
--
-- WHAT IS NOT HERE. Keeping the worker role out of the PLATFORM database is
-- not a grant in this database: it is `REVOKE CONNECT ON DATABASE <platform>
-- FROM PUBLIC` there, which the chart's dbInit Job runs and the deployment
-- docs give for managed servers. Shared 0374 and 0377 grant CONNECT to the
-- app and gateway roles by name, so they keep it.
--
-- WHERE THE ROLE NAME COMES FROM. elitea-migrate -agentstate passes it, from
-- ELITEA_WORKER_ROLE or the user of ELITEA_WORKER_DATABASE_URL, after every
-- run. This file installs the function only.
--
-- No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE OR REPLACE FUNCTION elitea_runtime.grant_worker_role(p_role text)
RETURNS integer
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog
AS $fn$
DECLARE
    v_owner   name := current_user;
    v_role    name;
    v_object  record;
    v_granted integer := 0;
BEGIN
    IF p_role IS NULL OR btrim(p_role) = '' THEN
        RAISE EXCEPTION 'elitea_runtime.grant_worker_role: the worker role name is empty'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    SELECT r.rolname INTO v_role FROM pg_roles r WHERE r.rolname = p_role;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'elitea_runtime.grant_worker_role: role % does not exist; create it first', p_role
            USING ERRCODE = 'undefined_object';
    END IF;
    IF v_role = v_owner THEN
        RETURN 0;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = v_role AND (r.rolsuper OR r.rolcreaterole)) THEN
        RAISE EXCEPTION 'elitea_runtime.grant_worker_role: role % is a superuser or can create roles', v_role
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF pg_has_role(v_role, v_owner, 'MEMBER') THEN
        RAISE EXCEPTION 'elitea_runtime.grant_worker_role: role % is a member of the owner role %', v_role, v_owner
            USING ERRCODE = 'invalid_parameter_value';
    END IF;

    EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), v_role);
    EXECUTE format('GRANT USAGE ON SCHEMA elitea_runtime TO %I', v_role);

    FOR v_object IN
        SELECT c.relname, c.relkind
          FROM pg_class c
          JOIN pg_namespace n ON n.oid = c.relnamespace
         WHERE n.nspname = 'elitea_runtime'
           AND c.relowner = (SELECT oid FROM pg_roles WHERE rolname = v_owner)
           AND c.relkind IN ('r', 'p', 'S')
    LOOP
        IF v_object.relkind = 'S' THEN
            EXECUTE format('GRANT USAGE, SELECT, UPDATE ON SEQUENCE elitea_runtime.%I TO %I', v_object.relname, v_role);
        ELSIF v_object.relname = 'schema_migrations' THEN
            EXECUTE format('GRANT SELECT ON TABLE elitea_runtime.%I TO %I', v_object.relname, v_role);
            EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON TABLE elitea_runtime.%I FROM %I', v_object.relname, v_role);
        ELSE
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE elitea_runtime.%I TO %I', v_object.relname, v_role);
        END IF;
        v_granted := v_granted + 1;
    END LOOP;

    EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA elitea_runtime GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO %I', v_owner, v_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA elitea_runtime GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO %I', v_owner, v_role);
    RETURN v_granted;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.grant_worker_role(text) IS
    'Issue 2966: grants the worker role DML on the agent-state tables the calling owner owns, and default privileges for later ones. Idempotent; a no-op for the owner itself.';

REVOKE ALL ON FUNCTION elitea_runtime.grant_worker_role(text) FROM PUBLIC;
