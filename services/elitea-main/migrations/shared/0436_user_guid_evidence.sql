-- 0436_user_guid_evidence.sql — the storage that the switch of the users to GUIDs
-- needs (ADR-0068 Amendment 3, issue 4674). Shared 0432 and 0433 did the same
-- for the project and the entity; this file follows them.
--
-- Old evidence is not changed. No stored row is rewritten. A sealed row keeps
-- the number of its person and the bytes it was chained with; a row written
-- after the switch holds the GUID beside it.
--
--   gateway.llm_budget_accumulators.scope_id
--                     is widened to 80 characters: the scope of a member is
--                     "<project GUID>:<user GUID>", 73 characters.
--   centry.audit_events.user_guid
--                     the GUID of the person of a row written after the switch,
--                     in the chain form v6 (v5 and the GUID of the person at the
--                     end). The nil partition takes v6 from the first row that
--                     has no form of it yet.
--   elitea_runtime.run_steps.actor_user_guid,
--   elitea_runtime.approval_ledger.actor_user_guid
--                     the GUID of the person of a row written after the switch.
--   elitea_runtime.legal_holds.user_guid
--                     a user hold names the person by the GUID or by the number.
--   audit_events_erasure_pending_guid, audit_deleted_account_guids
--                     the side tables of the erasure, by GUID.
--   elitea_runtime.user_numbers_of(uuid[])
--                     the old numbers of persons, read from the map of the switch
--                     (elitea_audit.guid_number_map, kind user). The map is
--                     readable by the owner role only; every function below runs
--                     as the owner. The hold, the erasure and the finish of an
--                     erasure find the rows of a person by the GUID and by every
--                     number the map gives, so the old and the new rows of one
--                     person are one set.
--
-- IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

DO $$
BEGIN
IF to_regclass('gateway.llm_budget_accumulators') IS NOT NULL THEN
    ALTER TABLE gateway.llm_budget_accumulators ALTER COLUMN scope_id TYPE varchar(80);
END IF;
END
$$;

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

-- ── the numbers of a person ────────────────────────────────────────────────
CREATE OR REPLACE FUNCTION elitea_runtime.user_numbers_of(p_users uuid[])
RETURNS bigint[]
LANGUAGE plpgsql
STABLE
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_numbers bigint[];
BEGIN
    IF coalesce(cardinality(p_users), 0) = 0 OR to_regclass('elitea_audit.guid_number_map') IS NULL THEN
        RETURN ARRAY[]::bigint[];
    END IF;
    SELECT coalesce(array_agg(DISTINCT m.old_number ORDER BY m.old_number), ARRAY[]::bigint[]) INTO v_numbers
      FROM elitea_audit.guid_number_map AS m
     WHERE m.kind = 'user' AND m.old_project_number = 0 AND m.guid = ANY (p_users);
    RETURN v_numbers;
END
$fn$;
REVOKE ALL ON FUNCTION elitea_runtime.user_numbers_of(uuid[]) FROM PUBLIC;

-- ── the legal hold of a person ─────────────────────────────────────────────
DO $$
BEGIN
IF to_regclass('elitea_runtime.legal_holds') IS NOT NULL THEN
    ALTER TABLE elitea_runtime.legal_holds ADD COLUMN IF NOT EXISTS user_guid uuid;
    COMMENT ON COLUMN elitea_runtime.legal_holds.user_guid IS
        'ADR-0068: the GUID of the person of a user hold. user_id keeps the old number, as evidence, and holds the old audit rows, which carry numbers.';
    ALTER TABLE elitea_runtime.legal_holds DROP CONSTRAINT IF EXISTS legal_holds_scope_key;
    ALTER TABLE elitea_runtime.legal_holds ADD CONSTRAINT legal_holds_scope_key CHECK (
        (scope = 'project' AND (project_id IS NOT NULL OR project_guid IS NOT NULL)
            AND agent_id IS NULL AND agent_guid IS NULL AND user_id IS NULL AND user_guid IS NULL)
        OR (scope = 'agent' AND (project_id IS NOT NULL OR project_guid IS NOT NULL)
            AND (agent_id IS NOT NULL OR agent_guid IS NOT NULL) AND user_id IS NULL AND user_guid IS NULL)
        OR (scope = 'user' AND (user_id IS NOT NULL OR user_guid IS NOT NULL) AND project_id IS NULL AND agent_id IS NULL
            AND project_guid IS NULL AND agent_guid IS NULL)) NOT VALID;
    CREATE INDEX IF NOT EXISTS legal_holds_user_guid_ix
        ON elitea_runtime.legal_holds (user_guid) WHERE scope = 'user' AND released_at IS NULL AND user_guid IS NOT NULL;
END IF;
END
$$;

CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_user_held(p_user uuid)
RETURNS boolean
LANGUAGE plpgsql
STABLE
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
BEGIN
    IF p_user IS NULL OR to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    RETURN EXISTS (SELECT 1 FROM elitea_runtime.legal_holds lh
                    WHERE lh.released_at IS NULL AND lh.scope = 'user'
                      AND (lh.user_guid = p_user
                           OR lh.user_id = ANY (elitea_runtime.user_numbers_of(ARRAY[p_user]))));
END
$fn$;
REVOKE ALL ON FUNCTION elitea_runtime.audit_events_user_held(uuid) FROM PUBLIC;

-- ── the sealed tables: the GUID of the person beside the number ────────────
DO $$
BEGIN
IF to_regclass('elitea_runtime.run_steps') IS NOT NULL THEN
    ALTER TABLE elitea_runtime.run_steps ADD COLUMN IF NOT EXISTS actor_user_guid uuid;
    COMMENT ON COLUMN elitea_runtime.run_steps.actor_user_guid IS
        'ADR-0068: the GUID of the person of a step written after the switch. Steps before it have the old number in actor_user_id.';
    ALTER TABLE elitea_runtime.run_steps DROP CONSTRAINT IF EXISTS run_steps_actor_user_form;
    ALTER TABLE elitea_runtime.run_steps ADD CONSTRAINT run_steps_actor_user_form CHECK (
        actor_user_id IS NULL OR actor_user_guid IS NULL) NOT VALID;
    CREATE INDEX IF NOT EXISTS run_steps_actor_user_guid_ix
        ON elitea_runtime.run_steps (actor_user_guid) WHERE actor_user_guid IS NOT NULL;
    CREATE OR REPLACE FUNCTION elitea_runtime.run_steps_chained_columns_immutable()
    RETURNS trigger LANGUAGE plpgsql AS $fn$
    BEGIN
        IF (NEW.id, NEW.run_id, NEW.seq, NEW.step_id, NEW.generation, NEW.project_id, NEW.project_guid,
            NEW.application_id, NEW.application_guid, NEW.release_id, NEW.definition_digest, NEW.kind, NEW.actor,
            NEW.actor_user_id, NEW.actor_user_guid, NEW.conversation_uuid, NEW.node_id, NEW.name, NEW.toolkit_id,
            NEW.started_at, NEW.ended_at, NEW.summary, NEW.retrieval, NEW.cited_step_ids,
            NEW.cited_document_ids, NEW.inputs_digest, NEW.inputs_size, NEW.inputs_original_size,
            NEW.inputs_truncated, NEW.inputs_filtered, NEW.inputs_media_type, NEW.outputs_digest,
            NEW.outputs_size, NEW.outputs_original_size, NEW.outputs_truncated, NEW.outputs_filtered,
            NEW.outputs_media_type, NEW.prev_hash, NEW.hash, NEW.recorded_at, NEW.export_txid)
           IS DISTINCT FROM
           (OLD.id, OLD.run_id, OLD.seq, OLD.step_id, OLD.generation, OLD.project_id, OLD.project_guid,
            OLD.application_id, OLD.application_guid, OLD.release_id, OLD.definition_digest, OLD.kind, OLD.actor,
            OLD.actor_user_id, OLD.actor_user_guid, OLD.conversation_uuid, OLD.node_id, OLD.name, OLD.toolkit_id,
            OLD.started_at, OLD.ended_at, OLD.summary, OLD.retrieval, OLD.cited_step_ids,
            OLD.cited_document_ids, OLD.inputs_digest, OLD.inputs_size, OLD.inputs_original_size,
            OLD.inputs_truncated, OLD.inputs_filtered, OLD.inputs_media_type, OLD.outputs_digest,
            OLD.outputs_size, OLD.outputs_original_size, OLD.outputs_truncated, OLD.outputs_filtered,
            OLD.outputs_media_type, OLD.prev_hash, OLD.hash, OLD.recorded_at, OLD.export_txid) THEN
            RAISE EXCEPTION 'run step records are append-only';
        END IF;
        RETURN NEW;
    END
    $fn$;
END IF;

IF to_regclass('elitea_runtime.approval_ledger') IS NOT NULL THEN
    ALTER TABLE elitea_runtime.approval_ledger ADD COLUMN IF NOT EXISTS actor_user_guid uuid;
    COMMENT ON COLUMN elitea_runtime.approval_ledger.actor_user_guid IS
        'ADR-0068: the GUID of the person of a row written after the switch. Rows before it have the old number in actor_user_id.';
    ALTER TABLE elitea_runtime.approval_ledger DROP CONSTRAINT IF EXISTS approval_ledger_actor;
    ALTER TABLE elitea_runtime.approval_ledger ADD CONSTRAINT approval_ledger_actor CHECK (
        (actor_kind = 'user' AND ((actor_user_id IS NOT NULL) <> (actor_user_guid IS NOT NULL)))
        OR (actor_kind IN ('system', 'erased') AND actor_user_id IS NULL AND actor_user_guid IS NULL)) NOT VALID;
    CREATE INDEX IF NOT EXISTS approval_ledger_actor_user_guid
        ON elitea_runtime.approval_ledger (actor_user_guid) WHERE actor_user_guid IS NOT NULL;
END IF;
END
$$;

CREATE OR REPLACE FUNCTION elitea_runtime.approval_ledger_user_held(p_user uuid)
RETURNS boolean LANGUAGE plpgsql STABLE
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
BEGIN
    IF p_user IS NULL OR to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    RETURN elitea_runtime.audit_events_user_held(p_user);
END
$fn$;
REVOKE ALL ON FUNCTION elitea_runtime.approval_ledger_user_held(uuid) FROM PUBLIC;

-- The append-only trigger of 0315: the erasure names the person by number or GUID.
CREATE OR REPLACE FUNCTION elitea_runtime.approval_ledger_append_only()
RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    v_delete  text := current_setting('elitea.approval_ledger_delete', true);
    v_erasure text := current_setting('elitea.approval_ledger_erasure', true);
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF v_delete IS NOT NULL AND v_delete = 'run:' || OLD.execution_id THEN
            RETURN OLD;
        END IF;
        IF v_delete IS NOT NULL AND v_delete = 'project:' || OLD.project_id::text THEN
            IF elitea_runtime.approval_ledger_held(OLD.project_id, OLD.execution_id, OLD.actor_user_id)
               OR (OLD.actor_user_guid IS NOT NULL AND elitea_runtime.approval_ledger_user_held(OLD.actor_user_guid)) THEN
                RAISE EXCEPTION 'elitea_runtime.approval_ledger row % is under a legal hold', OLD.id
                    USING ERRCODE = 'insufficient_privilege';
            END IF;
            RETURN OLD;
        END IF;
        RAISE EXCEPTION 'elitea_runtime.approval_ledger rows are deleted only with their run or their project'
            USING ERRCODE = 'insufficient_privilege';
    END IF;

    -- UPDATE: only the erasure of a named person no user hold names, and
    -- nothing else. The person is named by the old number (a row before the
    -- switch) or by the GUID (a row after it).
    IF v_erasure IS NOT NULL
       AND OLD.actor_kind = 'user'
       AND v_erasure LIKE 'user:%'
       AND (   (OLD.actor_user_id IS NOT NULL
                AND OLD.actor_user_id::text = ANY (string_to_array(substring(v_erasure FROM 6), ','))
                AND NOT elitea_runtime.approval_ledger_user_held(OLD.actor_user_id))
            OR (OLD.actor_user_guid IS NOT NULL
                AND OLD.actor_user_guid::text = ANY (string_to_array(substring(v_erasure FROM 6), ','))
                AND NOT elitea_runtime.approval_ledger_user_held(OLD.actor_user_guid)))
       AND NEW.actor_kind = 'erased'
       AND NEW.actor_user_id IS NULL
       AND NEW.actor_user_guid IS NULL
       AND (to_jsonb(NEW) - 'actor_kind' - 'actor_user_id' - 'actor_user_guid')
           = (to_jsonb(OLD) - 'actor_kind' - 'actor_user_id' - 'actor_user_guid') THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'elitea_runtime.approval_ledger is append-only'
        USING ERRCODE = 'insufficient_privilege';
END
$$;

-- ── the audit events ───────────────────────────────────────────────────────
DO $$
BEGIN
IF to_regclass('centry.audit_events') IS NULL THEN
    RAISE NOTICE '0436: centry.audit_events absent, no GUID of the person';
    RETURN;
END IF;
LOCK TABLE centry.audit_events IN ACCESS EXCLUSIVE MODE;

ALTER TABLE centry.audit_events ADD COLUMN IF NOT EXISTS user_guid uuid;
COMMENT ON COLUMN centry.audit_events.user_guid IS
    'ADR-0068: the GUID of the person of a row written after the switch. Rows before it have the old number in user_id and no GUID. In the v6 chain form.';
CREATE INDEX IF NOT EXISTS audit_events_user_guid_ix
    ON centry.audit_events (user_guid, timestamp DESC, id DESC) WHERE user_guid IS NOT NULL;

CREATE OR REPLACE FUNCTION centry.audit_event_canonical_v6(e centry.audit_events, partition_key text, partition_seq bigint)
RETURNS text
LANGUAGE sql
STABLE
SET extra_float_digits = 1
AS $fn$
    SELECT json_build_array(
        'elitea.audit_events.v6',
        partition_key,
        partition_seq,
        e.id,
        to_char(e.timestamp AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
        e.user_id,
        e.project_id,
        e.event_type,
        e.action,
        e.http_method,
        e.http_route,
        e.status_code,
        e.duration_ms::text,
        e.is_error,
        e.entity_type,
        e.entity_id,
        e.entity_name,
        e.trace_id,
        e.span_id,
        e.parent_span_id,
        e.acting_roles,
        e.elevation_id,
        e.credential_kind,
        e.central_override,
        e.reason_code,
        e.reason_missing,
        e.elevation_flagged,
        e.actor_label,
        e.via,
        e.mcp_client,
        e.tool,
        e.plan_id,
        e.approval_id,
        e.critical_apply,
        e.conversation_id,
        e.turn_id,
        e.project_guid::text,
        e.entity_guid::text,
        e.user_guid::text
    )::text
$fn$;

IF to_regclass('elitea_runtime.audit_events_chain_forms') IS NOT NULL THEN
    CREATE OR REPLACE FUNCTION centry.audit_event_canonical(e centry.audit_events, partition_key text, partition_seq bigint)
    RETURNS text
    LANGUAGE sql
    STABLE
    SET extra_float_digits = 1
    AS $f$
        SELECT CASE
            WHEN EXISTS (
                SELECT 1 FROM elitea_runtime.audit_events_chain_forms f
                 WHERE f.partition_key = $2 AND f.form_version = 6 AND f.from_seq <= $3)
            THEN centry.audit_event_canonical_v6(e, $2, $3)
            WHEN EXISTS (
                SELECT 1 FROM elitea_runtime.audit_events_chain_forms f
                 WHERE f.partition_key = $2 AND f.form_version = 5 AND f.from_seq <= $3)
            THEN centry.audit_event_canonical_v5(e, $2, $3)
            WHEN EXISTS (
                SELECT 1 FROM elitea_runtime.audit_events_chain_forms f
                 WHERE f.partition_key = $2 AND f.form_version = 4 AND f.from_seq <= $3)
            THEN centry.audit_event_canonical_v4(e, $2, $3)
            WHEN EXISTS (
                SELECT 1 FROM elitea_runtime.audit_events_chain_forms f
                 WHERE f.partition_key = $2 AND f.form_version = 3 AND f.from_seq <= $3)
            THEN centry.audit_event_canonical_v3(e, $2, $3)
            WHEN EXISTS (
                SELECT 1 FROM elitea_runtime.audit_events_chain_forms f
                 WHERE f.partition_key = $2 AND f.form_version = 2 AND f.from_seq <= $3)
            THEN centry.audit_event_canonical_v2(e, $2, $3)
            ELSE centry.audit_event_canonical_v1(e, $2, $3)
        END
    $f$;

    -- The nil partition goes on in form v6 from the row after its head. The
    -- table of the audit is locked, so no row is written between the read and
    -- the insert; a re-run finds the row. A chain with no row yet has the form
    -- v5 from position 1 already (0432), so two forms may begin at one position:
    -- the later form wins (the function above reads the highest version first).
    ALTER TABLE elitea_runtime.audit_events_chain_forms
        DROP CONSTRAINT IF EXISTS audit_events_chain_forms_partition_key_from_seq_key;
    INSERT INTO elitea_runtime.audit_events_chain_forms (partition_key, form_version, from_seq)
    SELECT '00000000-0000-0000-0000-000000000000', 6, coalesce(
        (SELECT h.last_seq FROM elitea_runtime.audit_events_chain_heads h
          WHERE h.partition_key = '00000000-0000-0000-0000-000000000000'), 0) + 1
    ON CONFLICT (partition_key, form_version) DO NOTHING;
END IF;
END
$$;

-- ── the erasure, by GUID ───────────────────────────────────────────────────
CREATE TABLE IF NOT EXISTS elitea_runtime.audit_events_erasure_pending_guid (
    user_guid    uuid PRIMARY KEY,
    email        text CHECK (email IS NULL OR length(email) BETWEEN 1 AND 320),
    requested_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
COMMENT ON TABLE elitea_runtime.audit_events_erasure_pending_guid IS
    'ADR-0068: the pending erasure of a person that a user legal hold names, by GUID (audit_events_erasure_pending has the old numbers).';
REVOKE ALL ON TABLE elitea_runtime.audit_events_erasure_pending_guid FROM PUBLIC;

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_deleted_account_guids (
    user_guid  uuid        PRIMARY KEY,
    deleted_at timestamptz NOT NULL DEFAULT now()
);
COMMENT ON TABLE elitea_runtime.audit_deleted_account_guids IS
    'ADR-0068: every deleted account, by GUID; audit_deleted_accounts has the old numbers.';
REVOKE ALL ON TABLE elitea_runtime.audit_deleted_account_guids FROM PUBLIC;

-- The deleted-account triggers of 0389 read the id as a number; after the switch it
-- is a GUID. The id is read as text, so both forms work.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_record_deleted_account()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_id text := to_jsonb(OLD) ->> 'id';
BEGIN
    IF v_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
        INSERT INTO elitea_runtime.audit_deleted_account_guids (user_guid)
        VALUES (v_id::uuid)
        ON CONFLICT (user_guid) DO NOTHING;
    ELSE
        INSERT INTO elitea_runtime.audit_deleted_accounts (user_id)
        VALUES (v_id::bigint)
        ON CONFLICT (user_id) DO NOTHING;
    END IF;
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
    v_new   text := to_jsonb(NEW) ->> 'id';
    v_gone  boolean;
BEGIN
    IF TG_OP = 'UPDATE' AND v_new = to_jsonb(OLD) ->> 'id' THEN
        RETURN NEW;
    END IF;
    IF v_new ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
        v_gone := EXISTS (SELECT 1 FROM elitea_runtime.audit_deleted_account_guids d WHERE d.user_guid = v_new::uuid);
    ELSE
        v_gone := EXISTS (SELECT 1 FROM elitea_runtime.audit_deleted_accounts d WHERE d.user_id = v_new::bigint);
    END IF;
    IF v_gone THEN
        SELECT c.relowner INTO v_owner FROM pg_class c WHERE c.oid = TG_RELID;
        IF NOT pg_has_role(current_user, v_owner, 'MEMBER') THEN
            RAISE EXCEPTION 'account % was deleted; a deleted account id is not used again (issue 3579)', v_new
                USING ERRCODE = 'insufficient_privilege';
        END IF;
    END IF;
    RETURN NEW;
END
$fn$;
REVOKE ALL ON FUNCTION elitea_runtime.audit_record_deleted_account() FROM PUBLIC;
REVOKE ALL ON FUNCTION elitea_runtime.audit_refuse_deleted_account() FROM PUBLIC;

-- The ids of p_users whose account row still exists.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_live_accounts(p_users uuid[])
RETURNS uuid[]
LANGUAGE plpgsql
STABLE
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_live uuid[];
BEGIN
    IF coalesce(cardinality(p_users), 0) = 0 OR to_regclass('public.auth_core__user') IS NULL THEN
        RETURN ARRAY[]::uuid[];
    END IF;
    SELECT coalesce(array_agg(DISTINCT g ORDER BY g), ARRAY[]::uuid[]) INTO v_live
      FROM unnest(p_users) AS g
     WHERE EXISTS (SELECT 1 FROM public.auth_core__user AS u WHERE u.id::text = g::text);
    RETURN v_live;
END
$fn$;
REVOKE ALL ON FUNCTION elitea_runtime.audit_events_live_accounts(uuid[]) FROM PUBLIC;

-- The rows of the people p_users: the rows of the numbers the map gives and the
-- rows of the GUID. The email of the person leaves the row; the rest stays.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_erase_rows(p_users uuid[], p_emails text[])
RETURNS bigint
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_numbers bigint[];
    v_emails  text[];
    v_re      text;
    v_live    uuid[];
    n         bigint;
BEGIN
    IF to_regclass('centry.audit_events') IS NULL OR coalesce(cardinality(p_users), 0) = 0 THEN
        RETURN 0;
    END IF;
    v_live := elitea_runtime.audit_events_live_accounts(p_users);
    IF cardinality(v_live) > 0 THEN
        RAISE EXCEPTION 'audit erasure: the account % still exists; the erasure runs after the account delete', v_live
            USING ERRCODE = 'object_in_use';
    END IF;
    v_numbers := elitea_runtime.user_numbers_of(p_users);
    SELECT array_agg(DISTINCT m.e) INTO v_emails
      FROM (SELECT nullif(lower(btrim(coalesce(x, ''))), '') AS e FROM unnest(p_emails) AS x) m
     WHERE m.e IS NOT NULL;
    IF v_emails IS NOT NULL AND to_regclass('public.auth_core__user') IS NOT NULL THEN
        SELECT array_agg(e) INTO v_emails
          FROM unnest(v_emails) AS e
         WHERE NOT EXISTS (SELECT 1 FROM public.auth_core__user u
                            WHERE lower(u.email) = e AND NOT (u.id::text = ANY (p_users::text[])));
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
               WHEN e.user_id = ANY (v_numbers) OR e.user_guid = ANY (p_users) OR lower(e.user_email) = ANY (v_emails) THEN NULL
               ELSE e.user_email END,
           entity_name = CASE
               WHEN e.entity_type = 'user' AND (e.entity_id = ANY (v_numbers) OR e.entity_guid = ANY (p_users))
                    AND strpos(e.entity_name, '@') > 0 THEN NULL
               WHEN v_re IS NOT NULL AND lower(e.entity_name) ~ v_re THEN NULL
               ELSE e.entity_name END
     WHERE ((e.user_id = ANY (v_numbers) OR e.user_guid = ANY (p_users)) AND e.user_email IS NOT NULL)
        OR (e.entity_type = 'user' AND (e.entity_id = ANY (v_numbers) OR e.entity_guid = ANY (p_users))
            AND strpos(e.entity_name, '@') > 0)
        OR (v_emails IS NOT NULL AND lower(e.user_email) = ANY (v_emails))
        OR (v_re IS NOT NULL AND strpos(e.entity_name, '@') > 0 AND lower(e.entity_name) ~ v_re);
    GET DIAGNOSTICS n = ROW_COUNT;
    PERFORM set_config('elitea.audit_erasure', '', true);
    RETURN n;
END
$fn$;
REVOKE ALL ON FUNCTION elitea_runtime.audit_events_erase_rows(uuid[], text[]) FROM PUBLIC;

CREATE OR REPLACE FUNCTION centry.audit_events_erase_person(p_user uuid, p_email text,
                                                            OUT erased bigint, OUT deferred boolean)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
BEGIN
    erased := 0;
    deferred := false;
    IF p_user IS NULL OR p_user = '00000000-0000-0000-0000-000000000000'::uuid THEN
        RETURN;
    END IF;
    IF cardinality(elitea_runtime.audit_events_live_accounts(ARRAY[p_user])) > 0 THEN
        RAISE EXCEPTION 'audit erasure: the account % still exists; the erasure runs after the account delete', p_user
            USING ERRCODE = 'object_in_use';
    END IF;
    IF elitea_runtime.audit_events_user_held(p_user) THEN
        INSERT INTO elitea_runtime.audit_events_erasure_pending_guid AS p (user_guid, email)
        VALUES (p_user, nullif(btrim(coalesce(p_email, '')), ''))
        ON CONFLICT (user_guid) DO UPDATE SET email = coalesce(EXCLUDED.email, p.email);
        deferred := true;
        RETURN;
    END IF;
    erased := elitea_runtime.audit_events_erase_rows(ARRAY[p_user], ARRAY[p_email]);
END
$fn$;

CREATE OR REPLACE FUNCTION centry.audit_events_erase_people(p_users uuid[], p_emails text[],
                                                            OUT erased bigint, OUT deferred uuid[])
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_users  uuid[] := ARRAY[]::uuid[];
    v_emails text[] := ARRAY[]::text[];
    i        integer;
BEGIN
    erased := 0;
    deferred := ARRAY[]::uuid[];
    IF coalesce(cardinality(p_users), 0) = 0 THEN
        RETURN;
    END IF;
    IF cardinality(elitea_runtime.audit_events_live_accounts(p_users)) > 0 THEN
        RAISE EXCEPTION 'audit erasure: an account of the list still exists; the erasure runs after the account delete'
            USING ERRCODE = 'object_in_use';
    END IF;
    FOR i IN 1 .. cardinality(p_users) LOOP
        CONTINUE WHEN p_users[i] IS NULL OR p_users[i] = '00000000-0000-0000-0000-000000000000'::uuid;
        IF elitea_runtime.audit_events_user_held(p_users[i]) THEN
            INSERT INTO elitea_runtime.audit_events_erasure_pending_guid AS p (user_guid, email)
            VALUES (p_users[i], nullif(btrim(coalesce(p_emails[i], '')), ''))
            ON CONFLICT (user_guid) DO UPDATE SET email = coalesce(EXCLUDED.email, p.email);
            deferred := deferred || p_users[i];
        ELSE
            v_users := v_users || p_users[i];
            v_emails := v_emails || p_emails[i];
        END IF;
    END LOOP;
    erased := elitea_runtime.audit_events_erase_rows(v_users, v_emails);
END
$fn$;

CREATE OR REPLACE FUNCTION centry.audit_events_finish_erasure(p_user uuid)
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
      FROM elitea_runtime.audit_events_erasure_pending_guid p
     WHERE p.user_guid = p_user
       FOR UPDATE;
    IF NOT FOUND OR elitea_runtime.audit_events_user_held(p_user)
       OR cardinality(elitea_runtime.audit_events_live_accounts(ARRAY[p_user])) > 0 THEN
        RETURN 0;
    END IF;
    n := elitea_runtime.audit_events_erase_rows(ARRAY[p_user], ARRAY[v_email]);
    DELETE FROM elitea_runtime.audit_events_erasure_pending_guid WHERE user_guid = p_user;
    RETURN n;
END
$fn$;

DO $$
DECLARE
    v_fn text;
BEGIN
    FOREACH v_fn IN ARRAY ARRAY[
        'centry.audit_events_erase_person(uuid,text)',
        'centry.audit_events_erase_people(uuid[],text[])',
        'centry.audit_events_finish_erasure(uuid)'
    ] LOOP
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', v_fn);
    END LOOP;
END
$$;

-- ── the grants of the app role ─────────────────────────────────────────────
-- audit_tables_append_only(role) (0381, 0389) names the erasure functions and
-- the side tables by their old signatures. Its body keeps the name _v1 and the
-- function of the same name calls it, then does the same for the GUID forms.
DO $$
BEGIN
    IF to_regprocedure('elitea_runtime.audit_tables_append_only_v1(text)') IS NULL
       AND to_regprocedure('elitea_runtime.audit_tables_append_only(text)') IS NOT NULL THEN
        ALTER FUNCTION elitea_runtime.audit_tables_append_only(text) RENAME TO audit_tables_append_only_v1;
        REVOKE ALL ON FUNCTION elitea_runtime.audit_tables_append_only_v1(text) FROM PUBLIC;
    END IF;
END
$$;

DO $outer$
BEGIN
IF to_regprocedure('elitea_runtime.audit_tables_append_only_v1(text)') IS NOT NULL THEN
    CREATE OR REPLACE FUNCTION elitea_runtime.audit_tables_append_only(p_role text)
    RETURNS integer
    LANGUAGE plpgsql
    AS $fn$
    DECLARE
        v_changed integer;
        v_table   text;
        v_fn      text;
    BEGIN
        v_changed := elitea_runtime.audit_tables_append_only_v1(p_role);
        IF p_role = current_user OR NOT EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = p_role) THEN
            RETURN v_changed;
        END IF;
        FOREACH v_table IN ARRAY ARRAY[
            'elitea_runtime.audit_events_erasure_pending_guid',
            'elitea_runtime.audit_deleted_account_guids'
        ] LOOP
            CONTINUE WHEN to_regclass(v_table) IS NULL;
            EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON TABLE %s FROM %I', v_table, p_role);
            v_changed := v_changed + 1;
        END LOOP;
        FOREACH v_fn IN ARRAY ARRAY[
            'centry.audit_events_erase_person(uuid,text)',
            'centry.audit_events_erase_people(uuid[],text[])',
            'centry.audit_events_finish_erasure(uuid)',
            'elitea_runtime.approval_ledger_user_held(uuid)'
        ] LOOP
            CONTINUE WHEN to_regprocedure(v_fn) IS NULL;
            EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO %I', v_fn, p_role);
            v_changed := v_changed + 1;
        END LOOP;
        RETURN v_changed;
    END
    $fn$;
    REVOKE ALL ON FUNCTION elitea_runtime.audit_tables_append_only(text) FROM PUBLIC;
END IF;
END
$outer$;

-- A person has one personal project: the name is the only link between them
-- (ADR-0068 Amendment 3). A database that already holds two with one name
-- keeps working here; the upgrade creates the index after it renames them.
DO $personal$
BEGIN
    IF to_regclass('centry.project') IS NOT NULL THEN
        BEGIN
            CREATE UNIQUE INDEX IF NOT EXISTS project_personal_name_uq
                ON centry.project (name) WHERE name LIKE 'project\_user\_%';
        EXCEPTION WHEN unique_violation THEN
            RAISE NOTICE 'two personal projects have one name; the upgrade decides';
        END;
    END IF;
END
$personal$;


-- ── functions that still read a person or a token by number ────────────────
-- Each works before and after the switch.

-- The token trigger of 0435: after the switch the GUID is the id itself and the
-- column guid is gone.
CREATE OR REPLACE FUNCTION elitea_runtime.auth_token_object_keys() RETURNS trigger
LANGUAGE plpgsql AS $fn$
DECLARE
    v_row jsonb := to_jsonb(NEW);
    v_id  text  := v_row ->> 'id';
BEGIN
    IF NEW.uuid IS NOT NULL AND NEW.uuid ~ '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$' THEN
        IF v_row ? 'guid' THEN
            NEW.guid := lower(NEW.uuid)::uuid;
        ELSIF v_id !~ '^[0-9]{1,18}$' THEN
            NEW.id := lower(NEW.uuid)::uuid;
        END IF;
    END IF;
    IF v_id ~ '^[0-9]{1,18}$' THEN
        NEW.lookup_no := v_id::bigint;
        IF NEW.lookup_no > (SELECT last_value FROM public.auth_core__token_lookup_no_seq) THEN
            PERFORM setval('public.auth_core__token_lookup_no_seq', NEW.lookup_no, true);
        END IF;
    ELSE
        NEW.lookup_no := nextval('public.auth_core__token_lookup_no_seq');
    END IF;
    RETURN NEW;
END
$fn$;

-- The fresh install test (0305) names the seed account by its number, which is
-- seq after the switch.
DO $outer$
DECLARE
    v_def text;
BEGIN
    IF to_regprocedure('elitea_runtime.is_fresh_install()') IS NOT NULL THEN
        v_def := pg_get_functiondef(to_regprocedure('elitea_runtime.is_fresh_install()'));
        EXECUTE replace(v_def, 'account.id = 1 AND', 'coalesce(to_jsonb(account) ->> ''''seq'''', to_jsonb(account) ->> ''''id'''') = ''''1'''' AND');
    END IF;
END
$outer$;

-- A user hold pins the signals of its person by GUID as well (0433 joined the
-- number of the hold with the id of the subject, which is a uuid after the switch).
DO $outer$
DECLARE
    v_fn  regprocedure := to_regprocedure('elitea_runtime.security_signal_epoch_held(text,bigint,boolean)');
BEGIN
    IF v_fn IS NOT NULL THEN
        EXECUTE replace(pg_get_functiondef(v_fn), 'ON ss.user_id = lh.user_id',
                        'ON ss.user_id::text IN (lh.user_id::text, lh.user_guid::text)');
    END IF;
END
$outer$;
