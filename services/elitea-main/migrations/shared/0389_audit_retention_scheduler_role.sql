-- 0389_audit_retention_scheduler_role.sql — the audit retention sweep runs
-- as elitea-scheduler's own role, the saved audit retention window is the
-- owner's to change, and the audit erasure runs only for a deleted account
-- (issue 3579, follow-up of issue 3486 and shared 0381; ADR-0042 decision 3,
-- ADR-0058 section 7).
--
-- After 0381 the app role cannot delete an audit row itself, but three
-- things were still in its reach:
--
--   1. EXECUTE on elitea_runtime.audit_events_retention_batch, the sweep;
--   2. DML on elitea_runtime.retention_policy, so it could save a 7-day
--      maximum for admin_audit (or delete the saved row, so the
--      deployment's longer AUDIT_RETENTION_DAYS no longer applied) and then
--      run the sweep;
--   3. the erasure entry points of 0345 for a person whose account still
--      exists, which nulls a living person's email on the audit rows.
--
-- This file closes the three.
--
-- 1. THE SCHEDULER ROLE.
--
--   elitea_runtime.scheduler_role()
--               the recorded scheduler role, NULL until one is granted. A
--               function, not a row, for the reason of 0377's gateway_role():
--               the app role can rewrite any row; only the owner can replace
--               a function it owns.
--   elitea_runtime.grant_scheduler_role(role, app_role)
--               refuses a role that does not exist, a superuser or CREATEROLE
--               role, a member of the owner, and the app role itself. It
--               records the role, grants it what the app role has (0374's
--               DML and default privileges, with 0381's append-only audit
--               tables) plus EXECUTE on the retention batch, and revokes that
--               EXECUTE from the app role and from a scheduler role recorded
--               before. Idempotent. elitea-migrate calls it after every run
--               for ELITEA_SCHEDULER_ROLE, or the user of
--               ELITEA_SCHEDULER_DATABASE_URL.
--   elitea_runtime.forget_scheduler_role()
--               clears the record (the rollback): the next grant_app_role,
--               which elitea-migrate runs every time, grants the retention
--               batch to the app role again.
--   elitea_runtime.audit_tables_append_only(role)
--               replaced: the same revokes as 0381, and EXECUTE on the
--               retention batch only while no scheduler role is recorded or
--               role is the recorded one; otherwise it is revoked. So a later
--               grant_app_role run does not hand the sweep back to the app
--               role. The erasure entry points stay granted to both roles.
--
-- 2. THE SAVED AUDIT RETENTION WINDOW IS THE OWNER'S.
--
--   A BEFORE INSERT, UPDATE or DELETE trigger on
--   elitea_runtime.retention_policy refuses (SQLSTATE 42501) a write that
--   creates, changes or removes the platform row of admin_audit unless the
--   connected role is the table's owner or a member of it. That row is the
--   one audit_events_retention_batch and elitea-scheduler read. elitea-main
--   saves it on its owner pool (DATABASE_OWNER_URL), which until now ran the
--   tenant schema DDL only. A single-role install connects as the owner and
--   sees no change. Every other row (other data classes, project overrides)
--   stays the app role's to write.
--
--   current_user decides, so the trigger is SECURITY INVOKER. An owner-owned
--   SECURITY DEFINER function that writes the row would pass for any caller
--   with EXECUTE on it: such a function must never be granted to the app or
--   scheduler role.
--
--   The alternative of the issue, recording each change to the audit chain
--   so a shortened window is detectable, was not taken: it detects, but the
--   rows the sweep deleted in the meantime stay deleted.
--
-- 3. ERASURE ONLY FOR A DELETED ACCOUNT.
--
--   centry.audit_events_erase_person and centry.audit_events_erase_people
--   refuse (SQLSTATE 55006, object_in_use) a person whose account row
--   (public.auth_core__user) still exists. elitea-main's account delete now
--   deletes the account rows first and erases after, in the same
--   transaction. centry.audit_events_finish_erasure keeps a pending erasure
--   of a living account pending and erases nothing.
--   elitea_runtime.audit_events_erase_rows, which all of them and the orphan
--   catch-up call, refuses a living account too. The address of a living
--   account other than the people erased was already never matched by value
--   (0345), so an erasure can no longer touch a living person's rows.
--   Without the account table nothing can be told apart and nothing is
--   refused, as in 0345.
--
--   A deleted account stays deleted. Without that, a role with DML on the
--   account table could delete a living account, erase it, and insert it
--   again with the same id and email in one transaction. An owner-owned
--   AFTER DELETE trigger on public.auth_core__user records every deleted id
--   in elitea_runtime.audit_deleted_accounts (only the owner writes it), and
--   a BEFORE INSERT or UPDATE trigger refuses (SQLSTATE 42501) an account row
--   with a recorded id to every role but the owner. Account ids come from a
--   sequence, so the product never reuses one. An account created again
--   with the same email gets a new id: that is a new account, and the
--   delete of the old one is the destructive step, which the app role could
--   always take.
--
-- WHAT IS NOT HERE. The app role still writes the export positions
-- (elitea_runtime.audit_export_cursors), because the export relay in
-- elitea-main writes them. A forged position can release the export hold on
-- a row that is already past the retention window (the row is deleted
-- without an expiry loss record); it cannot make the sweep delete a row
-- inside the window.
--
-- Rolling upgrade: nothing changes until a scheduler role is granted. A
-- previous-release elitea-main that saves the admin_audit policy as the app
-- role is refused until it is upgraded (the admin sees an error, nothing is
-- lost). A previous-release account delete that erases before it deletes
-- the account is refused and rolls back; the account delete works again
-- once elitea-main is upgraded, which the upgrade note covers.
--
-- Idempotent. Tolerates a database without centry.audit_events, the
-- functions of 0345 or 0381, or the retention policy table. No BEGIN/COMMIT:
-- the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

-- ── 1. The scheduler role ──────────────────────────────────────────────────

DO $do$
BEGIN
    -- Created once: a replay must not forget a recorded role.
    IF to_regprocedure('elitea_runtime.scheduler_role()') IS NULL THEN
        CREATE FUNCTION elitea_runtime.scheduler_role()
        RETURNS name
        LANGUAGE sql
        STABLE
        SET search_path = pg_catalog
        AS $body$ SELECT NULL::name $body$;
    END IF;
END
$do$;

COMMENT ON FUNCTION elitea_runtime.scheduler_role() IS
    'Issue 3579: the database role elitea-scheduler connects as, recorded by grant_scheduler_role; NULL when none is.';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_tables_append_only(p_role text)
RETURNS integer
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog
AS $fn$
DECLARE
    v_table     text;
    v_fn        text;
    v_scheduler name := elitea_runtime.scheduler_role();
    v_sweep     text := 'elitea_runtime.audit_events_retention_batch(timestamptz,integer,bigint,bigint,timestamptz)';
    v_changed   integer := 0;
BEGIN
    IF p_role IS NULL OR btrim(p_role) = '' THEN
        RAISE EXCEPTION 'elitea_runtime.audit_tables_append_only: the app role name is empty'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = p_role) THEN
        RAISE EXCEPTION 'elitea_runtime.audit_tables_append_only: role % does not exist', p_role
            USING ERRCODE = 'undefined_object';
    END IF;
    IF p_role = current_user THEN
        -- One role for everything: the owner keeps its rights.
        RETURN 0;
    END IF;
    IF to_regclass('centry.audit_events') IS NOT NULL THEN
        EXECUTE format('REVOKE UPDATE, DELETE, TRUNCATE ON TABLE centry.audit_events FROM %I', p_role);
        v_changed := v_changed + 1;
    END IF;
    FOREACH v_table IN ARRAY ARRAY[
        'elitea_runtime.audit_events_chain',
        'elitea_runtime.audit_events_chain_heads',
        'elitea_runtime.audit_events_chain_forms',
        'elitea_runtime.audit_events_chain_erasures',
        'elitea_runtime.audit_events_erasure_pending',
        'elitea_runtime.audit_deleted_accounts'
    ] LOOP
        CONTINUE WHEN to_regclass(v_table) IS NULL;
        EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON TABLE %s FROM %I', v_table, p_role);
        v_changed := v_changed + 1;
    END LOOP;
    FOREACH v_fn IN ARRAY ARRAY[
        'centry.audit_events_erase_person(bigint,text)',
        'centry.audit_events_erase_people(bigint[],text[])',
        'centry.audit_events_finish_erasure(bigint)',
        'centry.audit_events_erase_orphans(integer)'
    ] LOOP
        CONTINUE WHEN to_regprocedure(v_fn) IS NULL;
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO %I', v_fn, p_role);
        v_changed := v_changed + 1;
    END LOOP;
    -- The sweep: the recorded scheduler role's alone once one is recorded.
    IF to_regprocedure(v_sweep) IS NOT NULL THEN
        IF v_scheduler IS NULL OR v_scheduler = p_role THEN
            EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO %I', v_sweep, p_role);
        ELSE
            EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM %I', v_sweep, p_role);
        END IF;
        v_changed := v_changed + 1;
    END IF;
    RETURN v_changed;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_tables_append_only(text) IS
    'Issues 3486 and 3579: takes UPDATE, DELETE and TRUNCATE on centry.audit_events, and every write on the chain side tables, from the role, grants it EXECUTE on the erasure functions, and EXECUTE on the retention batch only while no scheduler role is recorded or the role is the recorded one. Idempotent; a no-op for the owner itself.';

REVOKE ALL ON FUNCTION elitea_runtime.audit_tables_append_only(text) FROM PUBLIC;

CREATE OR REPLACE FUNCTION elitea_runtime.grant_scheduler_role(p_role text, p_app_role text)
RETURNS integer
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog
AS $fn$
DECLARE
    v_owner    name := current_user;
    v_role     name;
    v_previous name := elitea_runtime.scheduler_role();
    v_app      text := nullif(btrim(coalesce(p_app_role, '')), '');
    v_sweep    text := 'elitea_runtime.audit_events_retention_batch(timestamptz,integer,bigint,bigint,timestamptz)';
    v_granted  integer;
BEGIN
    IF p_role IS NULL OR btrim(p_role) = '' THEN
        RAISE EXCEPTION 'elitea_runtime.grant_scheduler_role: the scheduler role name is empty'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    SELECT r.rolname INTO v_role FROM pg_roles r WHERE r.rolname = p_role;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'elitea_runtime.grant_scheduler_role: role % does not exist; create it first', p_role
            USING ERRCODE = 'undefined_object';
    END IF;
    IF v_role = v_owner THEN
        RAISE EXCEPTION 'elitea_runtime.grant_scheduler_role: role % is the owner; the scheduler role must be a separate role', v_role
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF v_app IS NOT NULL AND v_role = v_app THEN
        RAISE EXCEPTION 'elitea_runtime.grant_scheduler_role: role % is the app role; the scheduler role must be a separate role', v_role
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = v_role AND (r.rolsuper OR r.rolcreaterole)) THEN
        RAISE EXCEPTION 'elitea_runtime.grant_scheduler_role: role % is a superuser or can create roles', v_role
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF pg_has_role(v_role, v_owner, 'MEMBER') THEN
        RAISE EXCEPTION 'elitea_runtime.grant_scheduler_role: role % is a member of the owner role %', v_role, v_owner
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF v_app IS NOT NULL AND pg_has_role(v_app, v_role, 'MEMBER') THEN
        RAISE EXCEPTION 'elitea_runtime.grant_scheduler_role: the app role % is a member of the scheduler role %', v_app, v_role
            USING ERRCODE = 'invalid_parameter_value';
    END IF;

    -- Record the role first: audit_tables_append_only reads the record.
    EXECUTE format(
        'CREATE OR REPLACE FUNCTION elitea_runtime.scheduler_role() RETURNS name '
        'LANGUAGE sql STABLE SET search_path = pg_catalog AS $body$ SELECT %L::name $body$',
        v_role);

    -- What the app role has (0374 and 0381), the sweep included.
    v_granted := elitea_runtime.grant_app_role(v_role);

    IF to_regprocedure(v_sweep) IS NOT NULL THEN
        IF v_app IS NOT NULL AND v_app <> v_owner
           AND EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = v_app) THEN
            EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM %I', v_sweep, v_app);
        END IF;
        IF v_previous IS NOT NULL AND v_previous <> v_role AND v_previous <> v_owner
           AND EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = v_previous) THEN
            EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM %I', v_sweep, v_previous);
        END IF;
    END IF;
    RETURN v_granted;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.grant_scheduler_role(text, text) IS
    'Issue 3579: records the elitea-scheduler role, grants it what the app role has plus EXECUTE on the audit retention batch, and revokes that EXECUTE from the app role and a previously recorded scheduler role. Idempotent.';

REVOKE ALL ON FUNCTION elitea_runtime.grant_scheduler_role(text, text) FROM PUBLIC;

CREATE OR REPLACE FUNCTION elitea_runtime.forget_scheduler_role()
RETURNS name
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog
AS $fn$
DECLARE
    v_previous name := elitea_runtime.scheduler_role();
BEGIN
    EXECUTE 'CREATE OR REPLACE FUNCTION elitea_runtime.scheduler_role() RETURNS name '
            'LANGUAGE sql STABLE SET search_path = pg_catalog AS $body$ SELECT NULL::name $body$';
    RETURN v_previous;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.forget_scheduler_role() IS
    'Issue 3579: clears the recorded scheduler role and returns it; the next grant_app_role grants the audit retention batch to the app role again.';

REVOKE ALL ON FUNCTION elitea_runtime.forget_scheduler_role() FROM PUBLIC;

-- ── 2. The saved audit retention window is the owner's ─────────────────────

CREATE OR REPLACE FUNCTION elitea_runtime.retention_policy_audit_owner_only()
RETURNS trigger
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog
AS $fn$
DECLARE
    v_owner oid;
    v_audit boolean := false;
BEGIN
    -- OLD only for an UPDATE or DELETE, NEW only for an INSERT or UPDATE.
    IF TG_OP IN ('UPDATE', 'DELETE') THEN
        v_audit := OLD.scope = 'platform' AND OLD.data_class = 'admin_audit';
    END IF;
    IF NOT v_audit AND TG_OP IN ('INSERT', 'UPDATE') THEN
        v_audit := NEW.scope = 'platform' AND NEW.data_class = 'admin_audit';
    END IF;
    IF v_audit THEN
        SELECT c.relowner INTO v_owner FROM pg_class c WHERE c.oid = TG_RELID;
        IF NOT pg_has_role(current_user, v_owner, 'MEMBER') THEN
            RAISE EXCEPTION 'the admin audit retention policy is written by the database owner only (issue 3579)'
                USING ERRCODE = 'insufficient_privilege',
                      HINT = 'elitea-main saves it on its owner pool (DATABASE_OWNER_URL)';
        END IF;
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.retention_policy_audit_owner_only() IS
    'Issue 3579: refuses a write of the platform admin_audit retention row by any role but the table owner, so the app role cannot shorten the audit retention window.';

REVOKE ALL ON FUNCTION elitea_runtime.retention_policy_audit_owner_only() FROM PUBLIC;

DO $$
BEGIN
    IF to_regclass('elitea_runtime.retention_policy') IS NULL THEN
        RAISE NOTICE '0389: elitea_runtime.retention_policy is absent; no policy guard';
        RETURN;
    END IF;
    DROP TRIGGER IF EXISTS retention_policy_audit_owner_only ON elitea_runtime.retention_policy;
    CREATE TRIGGER retention_policy_audit_owner_only
        BEFORE INSERT OR UPDATE OR DELETE ON elitea_runtime.retention_policy
        FOR EACH ROW EXECUTE FUNCTION elitea_runtime.retention_policy_audit_owner_only();
END
$$;

-- ── 3. Erasure only for a deleted account ──────────────────────────────────

-- The ids of p_users whose account row still exists; empty without the
-- account table. Called by the erasure functions below, as the owner.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_live_accounts(p_users bigint[])
RETURNS bigint[]
LANGUAGE plpgsql
STABLE
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_live bigint[];
BEGIN
    IF coalesce(cardinality(p_users), 0) = 0 OR to_regclass('public.auth_core__user') IS NULL THEN
        RETURN ARRAY[]::bigint[];
    END IF;
    SELECT coalesce(array_agg(DISTINCT u.id::bigint ORDER BY u.id::bigint), ARRAY[]::bigint[]) INTO v_live
      FROM public.auth_core__user AS u
     WHERE u.id = ANY (p_users);
    RETURN v_live;
END
$fn$;

REVOKE ALL ON FUNCTION elitea_runtime.audit_events_live_accounts(bigint[]) FROM PUBLIC;

-- A deleted account stays deleted: its id is recorded by the owner, and an
-- account row with a recorded id is refused to every role but the owner.
CREATE TABLE IF NOT EXISTS elitea_runtime.audit_deleted_accounts (
    user_id    bigint      PRIMARY KEY,
    deleted_at timestamptz NOT NULL DEFAULT now()
);

COMMENT ON TABLE elitea_runtime.audit_deleted_accounts IS
    'Issue 3579: every deleted account id, written by the owner trigger on public.auth_core__user only, so a deleted account cannot come back with its id after an audit erasure.';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_record_deleted_account()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
BEGIN
    INSERT INTO elitea_runtime.audit_deleted_accounts (user_id)
    VALUES (OLD.id)
    ON CONFLICT (user_id) DO NOTHING;
    RETURN OLD;
END
$fn$;

CREATE OR REPLACE FUNCTION elitea_runtime.audit_refuse_deleted_account()
RETURNS trigger
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_owner oid;
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.id = OLD.id THEN
        RETURN NEW;
    END IF;
    IF EXISTS (SELECT 1 FROM elitea_runtime.audit_deleted_accounts d WHERE d.user_id = NEW.id) THEN
        SELECT c.relowner INTO v_owner FROM pg_class c WHERE c.oid = TG_RELID;
        IF NOT pg_has_role(current_user, v_owner, 'MEMBER') THEN
            RAISE EXCEPTION 'account % was deleted; a deleted account id is not used again (issue 3579)', NEW.id
                USING ERRCODE = 'insufficient_privilege';
        END IF;
    END IF;
    RETURN NEW;
END
$fn$;

REVOKE ALL ON FUNCTION elitea_runtime.audit_record_deleted_account() FROM PUBLIC;
REVOKE ALL ON FUNCTION elitea_runtime.audit_refuse_deleted_account() FROM PUBLIC;

DO $do$
BEGIN
    IF to_regclass('public.auth_core__user') IS NULL THEN
        RAISE NOTICE '0389: public.auth_core__user is absent; no deleted-account record';
        RETURN;
    END IF;
    DROP TRIGGER IF EXISTS audit_record_deleted_account ON public.auth_core__user;
    CREATE TRIGGER audit_record_deleted_account
        AFTER DELETE ON public.auth_core__user
        FOR EACH ROW EXECUTE FUNCTION elitea_runtime.audit_record_deleted_account();
    DROP TRIGGER IF EXISTS audit_refuse_deleted_account ON public.auth_core__user;
    CREATE TRIGGER audit_refuse_deleted_account
        BEFORE INSERT OR UPDATE OF id ON public.auth_core__user
        FOR EACH ROW EXECUTE FUNCTION elitea_runtime.audit_refuse_deleted_account();
END
$do$;

DO $do$
DECLARE
    v_live_check text := $chk$
    v_live := elitea_runtime.audit_events_live_accounts(%s);
    IF cardinality(v_live) > 0 THEN
        RAISE EXCEPTION 'audit erasure: the account %% still exists; the erasure runs after the account delete', v_live
            USING ERRCODE = 'object_in_use';
    END IF;$chk$;
BEGIN
    IF to_regclass('centry.audit_events') IS NULL
       OR to_regprocedure('elitea_runtime.audit_events_erase_rows(bigint[],text[])') IS NULL THEN
        RAISE NOTICE '0389: no audit erasure path (shared 0345); nothing to change';
        RETURN;
    END IF;

    -- 0345's body, with the live account check first. Its callers run as
    -- the owner (SECURITY DEFINER since 0381); PUBLIC has no EXECUTE.
    EXECUTE $ddl$
CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_erase_rows(p_users bigint[], p_emails text[])
RETURNS bigint
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_emails text[];
    v_re     text;
    v_live   bigint[];
    n        bigint;
BEGIN
    IF to_regclass('centry.audit_events') IS NULL OR coalesce(cardinality(p_users), 0) = 0 THEN
        RETURN 0;
    END IF;$ddl$ || format(v_live_check, 'p_users') || $ddl$
    SELECT array_agg(DISTINCT m.e) INTO v_emails
      FROM (SELECT nullif(lower(btrim(coalesce(x, ''))), '') AS e FROM unnest(p_emails) AS x) m
     WHERE m.e IS NOT NULL;
    IF v_emails IS NOT NULL AND to_regclass('public.auth_core__user') IS NOT NULL THEN
        SELECT array_agg(e) INTO v_emails
          FROM unnest(v_emails) AS e
         WHERE NOT EXISTS (SELECT 1 FROM public.auth_core__user u
                            WHERE lower(u.email) = e AND NOT (u.id = ANY (p_users)));
    END IF;
    IF v_emails IS NOT NULL THEN
        SELECT '(^|[^a-z0-9._%+-])('
               || string_agg(regexp_replace(e, '([^a-z0-9@])', '\\\1', 'g'), '|')
               || ')($|[^a-z0-9.-]|\.($|[^a-z0-9-]))'
          INTO v_re FROM unnest(v_emails) AS e;
    END IF;
    PERFORM set_config('elitea.audit_erasure', 'on', true);
    UPDATE centry.audit_events AS e
       SET user_email = CASE
               WHEN e.user_id = ANY (p_users) OR lower(e.user_email) = ANY (v_emails) THEN NULL
               ELSE e.user_email END,
           entity_name = CASE
               WHEN e.entity_type = 'user' AND e.entity_id = ANY (p_users) AND strpos(e.entity_name, '@') > 0 THEN NULL
               WHEN v_re IS NOT NULL AND lower(e.entity_name) ~ v_re THEN NULL
               ELSE e.entity_name END
     WHERE (e.user_id = ANY (p_users) AND e.user_email IS NOT NULL)
        OR (e.entity_type = 'user' AND e.entity_id = ANY (p_users) AND strpos(e.entity_name, '@') > 0)
        OR (v_emails IS NOT NULL AND lower(e.user_email) = ANY (v_emails))
        OR (v_re IS NOT NULL AND strpos(e.entity_name, '@') > 0 AND lower(e.entity_name) ~ v_re);
    GET DIAGNOSTICS n = ROW_COUNT;
    PERFORM set_config('elitea.audit_erasure', '', true);
    RETURN n;
END
$fn$$ddl$;

    EXECUTE $ddl$
CREATE OR REPLACE FUNCTION centry.audit_events_erase_person(p_user bigint, p_email text,
                                                            OUT erased bigint, OUT deferred boolean)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_live bigint[];
BEGIN
    erased := 0;
    deferred := false;
    IF p_user IS NULL OR p_user <= 0 THEN
        RETURN;
    END IF;$ddl$ || format(v_live_check, 'ARRAY[p_user]') || $ddl$
    IF elitea_runtime.audit_events_user_held(p_user) THEN
        INSERT INTO elitea_runtime.audit_events_erasure_pending AS p (user_id, email)
        VALUES (p_user, nullif(btrim(coalesce(p_email, '')), ''))
        ON CONFLICT (user_id) DO UPDATE SET email = coalesce(EXCLUDED.email, p.email);
        deferred := true;
        RETURN;
    END IF;
    erased := elitea_runtime.audit_events_erase_rows(p_user, p_email);
END
$fn$$ddl$;

    EXECUTE $ddl$
CREATE OR REPLACE FUNCTION centry.audit_events_erase_people(p_users bigint[], p_emails text[],
                                                            OUT erased bigint, OUT deferred bigint[])
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_users  bigint[] := ARRAY[]::bigint[];
    v_emails text[] := ARRAY[]::text[];
    v_live   bigint[];
    i        integer;
BEGIN
    erased := 0;
    deferred := ARRAY[]::bigint[];
    IF coalesce(cardinality(p_users), 0) = 0 THEN
        RETURN;
    END IF;$ddl$ || format(v_live_check, 'p_users') || $ddl$
    FOR i IN 1 .. cardinality(p_users) LOOP
        CONTINUE WHEN p_users[i] IS NULL OR p_users[i] <= 0;
        IF elitea_runtime.audit_events_user_held(p_users[i]) THEN
            INSERT INTO elitea_runtime.audit_events_erasure_pending AS p (user_id, email)
            VALUES (p_users[i], nullif(btrim(coalesce(p_emails[i], '')), ''))
            ON CONFLICT (user_id) DO UPDATE SET email = coalesce(EXCLUDED.email, p.email);
            deferred := deferred || p_users[i];
        ELSE
            v_users := v_users || p_users[i];
            v_emails := v_emails || p_emails[i];
        END IF;
    END LOOP;
    erased := elitea_runtime.audit_events_erase_rows(v_users, v_emails);
END
$fn$$ddl$;

    -- A pending erasure of an account that exists again stays pending; the
    -- hold release that calls this must not fail on it.
    EXECUTE $ddl$
CREATE OR REPLACE FUNCTION centry.audit_events_finish_erasure(p_user bigint)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_email text;
    n       bigint;
BEGIN
    SELECT p.email INTO v_email
      FROM elitea_runtime.audit_events_erasure_pending p
     WHERE p.user_id = p_user
       FOR UPDATE;
    IF NOT FOUND OR elitea_runtime.audit_events_user_held(p_user)
       OR cardinality(elitea_runtime.audit_events_live_accounts(ARRAY[p_user])) > 0 THEN
        RETURN 0;
    END IF;
    n := elitea_runtime.audit_events_erase_rows(p_user, v_email);
    DELETE FROM elitea_runtime.audit_events_erasure_pending WHERE user_id = p_user;
    RETURN n;
END
$fn$$ddl$;
END
$do$;

-- 0381's grants of the replaced functions are kept by CREATE OR REPLACE;
-- PUBLIC stays without EXECUTE.
DO $$
DECLARE
    v_fn text;
BEGIN
    FOREACH v_fn IN ARRAY ARRAY[
        'centry.audit_events_erase_person(bigint,text)',
        'centry.audit_events_erase_people(bigint[],text[])',
        'centry.audit_events_finish_erasure(bigint)',
        'elitea_runtime.audit_events_erase_rows(bigint[],text[])'
    ] LOOP
        CONTINUE WHEN to_regprocedure(v_fn) IS NULL;
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', v_fn);
    END LOOP;
END
$$;
