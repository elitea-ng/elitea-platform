-- 0377_database_gateway_role.sql — the LLM gateway's own database role
-- (issue 2966, epic 2949; ADR-0011 trust zones, ADR-0014 plane separation).
--
-- After shared 0374 the services run as the APP role, which has DML on every
-- table. The LLM gateway needs far less: its budget, ledger and request-log
-- tables in the gateway schema, three elitea_runtime tables it reads, and the
-- provider rows of each project's configuration table. This file adds a
-- narrower role for it.
--
-- elitea_runtime.grant_gateway_role(role)
--               grants the gateway role exactly the list below, on the
--               objects the CURRENT role (the owner) owns, and records the
--               role name in elitea_runtime.gateway_role() so that a tenant
--               schema created later gets its grant too. Idempotent. It
--               refuses a role that does not exist, a superuser or CREATEROLE
--               role, and a member of the owner. It does nothing for the owner
--               itself (one role for everything). It revokes every right on
--               centry.secrets_key and centry.secrets_data from the role:
--               the gateway takes provider secrets from elitea-main (#2974),
--               and in an install with unwrapped project keys that read alone
--               would expose them (coordinator decision on #2966).
--
-- elitea_runtime.grant_gateway_tenant(schema)
--               USAGE on one p_<id> schema and SELECT on its configuration
--               table, for the recorded gateway role. A no-op when no gateway
--               role is recorded. elitea-main's tenant provisioning calls it
--               as the owner right after the tenant history, and
--               grant_gateway_role calls it for every existing tenant schema.
--
-- THE GRANT LIST. Every table the gateway's SQL names, and the right each
-- statement needs; nothing else. services/elitea-llm-gateway's
-- database_role_postgres_test.go scans the gateway's Go sources for the
-- tables its SQL names and fails when the role lacks the right a statement
-- needs, so a new query that needs a new grant fails CI, not production.
-- A later change to the list is a NEW migration that replaces the function.
--
--   gateway.project_budget, user_budget, governance_config, gateway_models,
--   gateway_model_image_prices, metered_operation_prices      SELECT
--   gateway.llm_budget_accumulators                         SELECT INSERT UPDATE
--   gateway.processed_event_ids, llm_usage_events           SELECT INSERT
--   gateway.llm_request_logs, guardrail_verdicts            SELECT INSERT DELETE
--   gateway.security_signal_publish_failures                SELECT INSERT UPDATE
--   elitea_runtime.execution_jobs, agent_execution_jobs,
--   retention_policy                                        SELECT
--   p_<id>.configuration                                    SELECT
--   the sequences of the tables it inserts into             USAGE
--
-- Not granted: gateway.llm_credentials (no gateway query reads it), every
-- centry table, every public (legacy-era) table such as auth_core__user, and
-- CREATE anywhere.
--
-- WHERE THE ROLE NAME COMES FROM. elitea-migrate passes it, from
-- ELITEA_GATEWAY_ROLE or the user of ELITEA_GATEWAY_DATABASE_URL, after every
-- run. This file installs the functions only.
--
-- No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

-- The recorded gateway role. grant_gateway_role replaces this function with
-- one that returns the role's name. A function, not a row: the app role has
-- DML on every table the owner owns (shared 0374), so a row would be one it
-- can rewrite, and the next tenant provisioning would grant the tenant's
-- configuration to a role of its choosing. Only the owner can replace a
-- function it owns.
CREATE OR REPLACE FUNCTION elitea_runtime.gateway_role()
RETURNS name
LANGUAGE sql
STABLE
SET search_path = pg_catalog
AS $fn$ SELECT NULL::name $fn$;

CREATE OR REPLACE FUNCTION elitea_runtime.grant_gateway_tenant(p_schema text)
RETURNS integer
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog
AS $fn$
DECLARE
    v_role name := elitea_runtime.gateway_role();
BEGIN
    IF v_role IS NULL OR v_role = current_user THEN
        RETURN 0;
    END IF;
    IF p_schema IS NULL OR p_schema !~ '^p_[0-9]+$' THEN
        RAISE EXCEPTION 'elitea_runtime.grant_gateway_tenant: % is not a tenant schema', p_schema
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF to_regclass(format('%I.configuration', p_schema)) IS NULL THEN
        RETURN 0;
    END IF;
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I', p_schema, v_role);
    EXECUTE format('GRANT SELECT ON TABLE %I.configuration TO %I', p_schema, v_role);
    RETURN 1;
END
$fn$;

CREATE OR REPLACE FUNCTION elitea_runtime.grant_gateway_role(p_role text)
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
    v_vault   text;
BEGIN
    IF p_role IS NULL OR btrim(p_role) = '' THEN
        RAISE EXCEPTION 'elitea_runtime.grant_gateway_role: the gateway role name is empty'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    SELECT r.rolname INTO v_role FROM pg_roles r WHERE r.rolname = p_role;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'elitea_runtime.grant_gateway_role: role % does not exist; create it first', p_role
            USING ERRCODE = 'undefined_object';
    END IF;
    IF v_role = v_owner THEN
        RETURN 0;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = v_role AND (r.rolsuper OR r.rolcreaterole)) THEN
        RAISE EXCEPTION 'elitea_runtime.grant_gateway_role: role % is a superuser or can create roles', v_role
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF pg_has_role(v_role, v_owner, 'MEMBER') THEN
        RAISE EXCEPTION 'elitea_runtime.grant_gateway_role: role % is a member of the owner role %', v_role, v_owner
            USING ERRCODE = 'invalid_parameter_value';
    END IF;

    EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), v_role);
    EXECUTE format('GRANT USAGE ON SCHEMA gateway TO %I', v_role);
    EXECUTE format('GRANT USAGE ON SCHEMA elitea_runtime TO %I', v_role);

    FOR v_object IN
        SELECT * FROM (VALUES
            ('gateway', 'project_budget', 'SELECT'),
            ('gateway', 'user_budget', 'SELECT'),
            ('gateway', 'governance_config', 'SELECT'),
            ('gateway', 'gateway_models', 'SELECT'),
            ('gateway', 'gateway_model_image_prices', 'SELECT'),
            ('gateway', 'metered_operation_prices', 'SELECT'),
            ('gateway', 'llm_budget_accumulators', 'SELECT, INSERT, UPDATE'),
            ('gateway', 'processed_event_ids', 'SELECT, INSERT'),
            ('gateway', 'llm_usage_events', 'SELECT, INSERT'),
            ('gateway', 'llm_request_logs', 'SELECT, INSERT, DELETE'),
            ('gateway', 'guardrail_verdicts', 'SELECT, INSERT, DELETE'),
            ('gateway', 'security_signal_publish_failures', 'SELECT, INSERT, UPDATE'),
            ('elitea_runtime', 'execution_jobs', 'SELECT'),
            ('elitea_runtime', 'agent_execution_jobs', 'SELECT'),
            ('elitea_runtime', 'retention_policy', 'SELECT')
        ) AS grants(nspname, relname, privileges)
    LOOP
        -- A table an older database does not have yet is skipped: the
        -- gateway already degrades on it, and the next run grants it.
        CONTINUE WHEN to_regclass(format('%I.%I', v_object.nspname, v_object.relname)) IS NULL;
        EXECUTE format('GRANT %s ON TABLE %I.%I TO %I',
                       v_object.privileges, v_object.nspname, v_object.relname, v_role);
        v_granted := v_granted + 1;
    END LOOP;

    -- The sequences behind the serial columns of the tables it inserts into.
    FOR v_object IN
        SELECT s.oid::regclass::text AS sequence_name
          FROM pg_depend d
          JOIN pg_class s ON s.oid = d.objid AND s.relkind = 'S'
          JOIN pg_class t ON t.oid = d.refobjid
          JOIN pg_namespace n ON n.oid = t.relnamespace
         WHERE d.deptype IN ('a', 'i')
           AND n.nspname = 'gateway'
           AND t.relname IN ('llm_budget_accumulators', 'processed_event_ids', 'llm_usage_events',
                             'llm_request_logs', 'guardrail_verdicts', 'security_signal_publish_failures')
    LOOP
        EXECUTE format('GRANT USAGE ON SEQUENCE %s TO %I', v_object.sequence_name, v_role);
    END LOOP;

    -- Never the project vault. A right the role really had is said out loud:
    -- a gateway that still opens project vaults (before #2974) fails every
    -- keyed provider call from here on.
    FOREACH v_vault IN ARRAY ARRAY['centry.secrets_key', 'centry.secrets_data'] LOOP
        CONTINUE WHEN to_regclass(v_vault) IS NULL;
        IF has_table_privilege(v_role, v_vault, 'SELECT') THEN
            RAISE WARNING 'elitea_runtime.grant_gateway_role: revoked % from the gateway role %; a gateway that still reads the project vault (before #2974) now fails every keyed provider call', v_vault, v_role;
        END IF;
        EXECUTE format('REVOKE ALL ON TABLE %s FROM %I', v_vault, v_role);
    END LOOP;

    -- Record the role, so a tenant schema created later is granted too.
    EXECUTE format(
        'CREATE OR REPLACE FUNCTION elitea_runtime.gateway_role() RETURNS name '
        'LANGUAGE sql STABLE SET search_path = pg_catalog AS $body$ SELECT %L::name $body$',
        v_role);

    FOR v_object IN
        SELECT n.nspname
          FROM pg_namespace n
         WHERE n.nspname ~ '^p_[0-9]+$'
           AND n.nspowner = (SELECT oid FROM pg_roles WHERE rolname = v_owner)
    LOOP
        v_granted := v_granted + elitea_runtime.grant_gateway_tenant(v_object.nspname);
    END LOOP;
    RETURN v_granted;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.grant_gateway_role(text) IS
    'Issue 2966: grants the LLM gateway role the tables its queries name and nothing else, never the project vault, and records it for tenant schemas created later. Idempotent; a no-op for the owner itself.';
COMMENT ON FUNCTION elitea_runtime.grant_gateway_tenant(text) IS
    'Issue 2966: USAGE on one tenant schema and SELECT on its configuration table for the recorded gateway role; a no-op when none is recorded.';

-- Only the owner grants. grant_gateway_tenant stays callable by the owner on
-- the app pool of a single-role install, which is the owner.
REVOKE ALL ON FUNCTION elitea_runtime.grant_gateway_role(text) FROM PUBLIC;
REVOKE ALL ON FUNCTION elitea_runtime.grant_gateway_tenant(text) FROM PUBLIC;
