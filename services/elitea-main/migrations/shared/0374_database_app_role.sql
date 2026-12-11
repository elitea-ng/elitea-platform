-- 0374_database_app_role.sql — the database owner role and the application
-- role (issue 2965, epic 2949; ADR-0011 trust zones, ADR-0042 audit
-- evidence).
--
-- Before this file every service, the migration Job and the provisioning path
-- connected as ONE role, and that role owned every object. A compromise of any
-- one component then gave DDL rights over every table. This file adds the
-- grants for a split:
--
--   owner role  runs elitea-migrate and the tenant provisioning DDL. It owns
--               every object, as it did before.
--   app role    runs elitea-main, elitea-scheduler and the other services. It
--               gets SELECT, INSERT, UPDATE and DELETE on tables, USAGE on
--               schemas and USAGE, SELECT and UPDATE on sequences. It gets no
--               CREATE right and owns nothing, so it cannot CREATE, ALTER or
--               DROP an object.
--
-- elitea_runtime.grant_app_role(role)
--               grants the app role those rights on every schema, table,
--               view and sequence the CURRENT role (the owner) owns, outside
--               the system schemas, and sets ALTER DEFAULT PRIVILEGES FOR
--               ROLE <owner> so that every object the owner creates later (a
--               new shared table, a new p_<id> tenant schema and its tables)
--               gets the same rights. It grants CONNECT on the database too.
--               The migration ledger (elitea_runtime.schema_migrations) is
--               the one exception: SELECT only, so no service can rewrite
--               the record of which migrations ran.
--               Idempotent. It refuses a role that does not exist and does
--               nothing for the owner itself (a single-role install). It is
--               SECURITY INVOKER: it grants only what the caller owns.
--
-- WHERE THE ROLE NAME COMES FROM. Not from this file: the setting
-- elitea.app_role, which elitea-migrate sets on its connections from
-- ELITEA_APP_ROLE or from the user of ELITEA_APP_DATABASE_URL. When the
-- setting is absent (an install that still runs as one role) this file only
-- installs the function. elitea-migrate also calls the function after every
-- run when the setting is present, so an install that switches to two roles
-- later gets the grants on its next migration, without a new file.
--
-- WHAT IS NOT HERE. The append-only grants for the audit tables (no UPDATE
-- and no DELETE on centry.audit_events for the app role) need the retention
-- sweeper and the erasure path to run through owner-defined functions first;
-- that is a follow-up story. The gateway and worker narrow roles are #2966.
--
-- No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE OR REPLACE FUNCTION elitea_runtime.grant_app_role(p_role text)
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
        RAISE EXCEPTION 'elitea_runtime.grant_app_role: the app role name is empty'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    SELECT r.rolname INTO v_role FROM pg_roles r WHERE r.rolname = p_role;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'elitea_runtime.grant_app_role: role % does not exist; create it first', p_role
            USING ERRCODE = 'undefined_object';
    END IF;
    IF v_role = v_owner THEN
        -- One role for everything: nothing to grant.
        RETURN 0;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = v_role AND (r.rolsuper OR r.rolcreaterole)) THEN
        RAISE EXCEPTION 'elitea_runtime.grant_app_role: role % is a superuser or can create roles; the app role must have neither', v_role
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF pg_has_role(v_role, v_owner, 'MEMBER') THEN
        RAISE EXCEPTION 'elitea_runtime.grant_app_role: role % is a member of the owner role %; it would inherit DDL rights', v_role, v_owner
            USING ERRCODE = 'invalid_parameter_value';
    END IF;

    EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), v_role);

    FOR v_object IN
        SELECT n.nspname
          FROM pg_namespace n
         WHERE n.nspowner = (SELECT oid FROM pg_roles WHERE rolname = v_owner)
           AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
           AND n.nspname NOT LIKE 'pg\_temp\_%' AND n.nspname NOT LIKE 'pg\_toast\_temp\_%'
    LOOP
        EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I', v_object.nspname, v_role);
        v_granted := v_granted + 1;
    END LOOP;

    -- The public schema is owned by pg_database_owner on PostgreSQL 15 and
    -- later, and the legacy-era tables live there (auth_core__user and the
    -- like). USAGE only; CREATE is never granted.
    EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', v_role);

    FOR v_object IN
        SELECT n.nspname, c.relname, c.relkind
          FROM pg_class c
          JOIN pg_namespace n ON n.oid = c.relnamespace
         WHERE c.relowner = (SELECT oid FROM pg_roles WHERE rolname = v_owner)
           AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
           AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
           AND n.nspname NOT LIKE 'pg\_temp\_%' AND n.nspname NOT LIKE 'pg\_toast\_temp\_%'
    LOOP
        IF v_object.relkind = 'S' THEN
            EXECUTE format('GRANT USAGE, SELECT, UPDATE ON SEQUENCE %I.%I TO %I',
                           v_object.nspname, v_object.relname, v_role);
        ELSIF v_object.relkind = 'm'
           OR (v_object.nspname = 'elitea_runtime' AND v_object.relname = 'schema_migrations') THEN
            -- A materialized view, or the migration ledger: the services read
            -- the ledger (the head check, the admin version) and never write
            -- it. Only the owner records or removes a migration.
            EXECUTE format('GRANT SELECT ON TABLE %I.%I TO %I',
                           v_object.nspname, v_object.relname, v_role);
        ELSE
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE %I.%I TO %I',
                           v_object.nspname, v_object.relname, v_role);
        END IF;
        v_granted := v_granted + 1;
    END LOOP;

    -- Every object the owner creates from now on: shared tables of later
    -- migrations, and the p_<id> schema and tables that tenant provisioning
    -- creates while the platform serves traffic. Global (no IN SCHEMA), so a
    -- schema that does not exist yet is covered.
    EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I GRANT USAGE ON SCHEMAS TO %I', v_owner, v_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO %I', v_owner, v_role);
    EXECUTE format('ALTER DEFAULT PRIVILEGES FOR ROLE %I GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO %I', v_owner, v_role);
    -- An install whose app role was granted before this rule: take the write
    -- rights on the ledger back. Idempotent.
    IF to_regclass('elitea_runtime.schema_migrations') IS NOT NULL THEN
        EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON TABLE elitea_runtime.schema_migrations FROM %I', v_role);
    END IF;
    RETURN v_granted;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.grant_app_role(text) IS
    'Issue 2965: grants the app role DML on every object the calling owner role owns, and default privileges for every object it creates later. Idempotent; a no-op for the owner itself.';

-- The app role cannot grant itself anything through this function: it owns
-- nothing, so the loops above find nothing, and ALTER DEFAULT PRIVILEGES FOR
-- ROLE <owner> needs membership in the owner role. Revoked from PUBLIC all the
-- same, so only the owner calls it.
REVOKE ALL ON FUNCTION elitea_runtime.grant_app_role(text) FROM PUBLIC;

DO $$
DECLARE
    v_role text := nullif(btrim(coalesce(current_setting('elitea.app_role', true), '')), '');
BEGIN
    IF v_role IS NULL THEN
        RAISE NOTICE '0374: elitea.app_role is not set; one role for everything, no grants';
        RETURN;
    END IF;
    PERFORM elitea_runtime.grant_app_role(v_role);
END
$$;
