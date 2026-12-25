-- 0441_release_guid_and_orphan_erasure.sql — what the switch of the releases, the
-- governance objects and the Marketplace to GUIDs needs beside the columns of
-- shared 0435 (ADR-0068, epic 4672, issue 4682).
--
-- Old evidence is not changed: no stored row is rewritten.
--
--   elitea_runtime.run_steps.release_guid
--                     the GUID of the release of a step written after the
--                     switch. A step written before it keeps the number of its
--                     release in release_id and the bytes it was chained with.
--   centry.audit_events_erase_orphans(integer)
--                     the catch-up of the erasure (shared 0345) finds the deleted
--                     people by GUID. A row from before the switch names a person
--                     by the old number: the number is translated with the map of
--                     the switch, and a person who was gone before the switch has
--                     no GUID and is erased by the number. The function reads the
--                     accounts, so it does nothing before the switch (locked is
--                     false, as for a replica that comes second); the scheduler
--                     calls it again on its next pass.
--   elitea_runtime.audit_events_erase_rows_of(uuid[], bigint[], text[])
--                     the update that both erasures share.
--   uuid of centry.project_quota, centry.schedule, centry.statistic and of the
--   windows and digests of the security signals
--                     the column that shared 0435 gave the other tables; it is
--                     their id after the switch (issue 4683).
--
-- IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

-- ── the release of a step ──────────────────────────────────────────────────
DO $$
BEGIN
IF to_regclass('elitea_runtime.run_steps') IS NOT NULL THEN
    ALTER TABLE elitea_runtime.run_steps ADD COLUMN IF NOT EXISTS release_guid uuid;
    COMMENT ON COLUMN elitea_runtime.run_steps.release_guid IS
        'ADR-0068: the GUID of the release of a step written after the switch. Steps before it have the old number in release_id.';
    ALTER TABLE elitea_runtime.run_steps DROP CONSTRAINT IF EXISTS run_steps_release_form;
    ALTER TABLE elitea_runtime.run_steps ADD CONSTRAINT run_steps_release_form CHECK (
        release_id IS NULL OR release_guid IS NULL) NOT VALID;
    CREATE OR REPLACE FUNCTION elitea_runtime.run_steps_chained_columns_immutable()
    RETURNS trigger LANGUAGE plpgsql AS $fn$
    BEGIN
        IF (NEW.id, NEW.run_id, NEW.seq, NEW.step_id, NEW.generation, NEW.project_id, NEW.project_guid,
            NEW.application_id, NEW.application_guid, NEW.release_id, NEW.release_guid, NEW.definition_digest, NEW.kind, NEW.actor,
            NEW.actor_user_id, NEW.actor_user_guid, NEW.conversation_uuid, NEW.node_id, NEW.name, NEW.toolkit_id,
            NEW.started_at, NEW.ended_at, NEW.summary, NEW.retrieval, NEW.cited_step_ids,
            NEW.cited_document_ids, NEW.inputs_digest, NEW.inputs_size, NEW.inputs_original_size,
            NEW.inputs_truncated, NEW.inputs_filtered, NEW.inputs_media_type, NEW.outputs_digest,
            NEW.outputs_size, NEW.outputs_original_size, NEW.outputs_truncated, NEW.outputs_filtered,
            NEW.outputs_media_type, NEW.prev_hash, NEW.hash, NEW.recorded_at, NEW.export_txid)
           IS DISTINCT FROM
           (OLD.id, OLD.run_id, OLD.seq, OLD.step_id, OLD.generation, OLD.project_id, OLD.project_guid,
            OLD.application_id, OLD.application_guid, OLD.release_id, OLD.release_guid, OLD.definition_digest, OLD.kind, OLD.actor,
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
END
$$;

-- ── the GUID of the rows that shared 0435 did not cover (issue 4683) ───────
DO $$
DECLARE
    v_table text;
    v_rel   regclass;
BEGIN
    FOREACH v_table IN ARRAY ARRAY[
        'centry.project_quota', 'centry.schedule', 'centry.statistic',
        'elitea_runtime.security_signal_windows', 'elitea_runtime.security_signal_notification_digests'
    ] LOOP
        v_rel := to_regclass(v_table);
        CONTINUE WHEN v_rel IS NULL;
        -- Only a number id: after the switch the id is the GUID.
        CONTINUE WHEN NOT EXISTS (SELECT 1 FROM pg_attribute
                                   WHERE attrelid = v_rel AND attname = 'id' AND attnum > 0 AND NOT attisdropped
                                     AND atttypid IN ('smallint'::regtype, 'integer'::regtype, 'bigint'::regtype));
        CONTINUE WHEN EXISTS (SELECT 1 FROM pg_attribute
                               WHERE attrelid = v_rel AND attname = 'uuid' AND attnum > 0 AND NOT attisdropped);
        EXECUTE format('ALTER TABLE %s ADD COLUMN uuid uuid NOT NULL DEFAULT gen_random_uuid()', v_rel);
        EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS %I ON %s (uuid)', split_part(v_table, '.', 2) || '_uuid_key', v_rel);
    END LOOP;
END
$$;

-- ── the erasure of rows, by GUID and by old number ─────────────────────────
-- The callers have checked that no account of the list exists. An address that a
-- live account uses now is not searched for in the rows of other people.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_erase_rows_of(p_users uuid[], p_numbers bigint[], p_emails text[])
RETURNS bigint
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_numbers bigint[] := coalesce(p_numbers, ARRAY[]::bigint[]);
    v_emails  text[];
    v_re      text;
    n         bigint;
BEGIN
    IF to_regclass('centry.audit_events') IS NULL
       OR (coalesce(cardinality(p_users), 0) = 0 AND cardinality(v_numbers) = 0) THEN
        RETURN 0;
    END IF;
    SELECT array_agg(DISTINCT m.e) INTO v_emails
      FROM (SELECT nullif(lower(btrim(coalesce(x, ''))), '') AS e FROM unnest(p_emails) AS x) m
     WHERE m.e IS NOT NULL;
    IF v_emails IS NOT NULL AND to_regclass('public.auth_core__user') IS NOT NULL THEN
        SELECT array_agg(e) INTO v_emails
          FROM unnest(v_emails) AS e
         WHERE NOT EXISTS (SELECT 1 FROM public.auth_core__user u
                            WHERE lower(u.email) = e);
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
REVOKE ALL ON FUNCTION elitea_runtime.audit_events_erase_rows_of(uuid[], bigint[], text[]) FROM PUBLIC;

CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_erase_rows(p_users uuid[], p_emails text[])
RETURNS bigint
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_live uuid[];
BEGIN
    IF coalesce(cardinality(p_users), 0) = 0 THEN
        RETURN 0;
    END IF;
    v_live := elitea_runtime.audit_events_live_accounts(p_users);
    IF cardinality(v_live) > 0 THEN
        RAISE EXCEPTION 'audit erasure: the account % still exists; the erasure runs after the account delete', v_live
            USING ERRCODE = 'object_in_use';
    END IF;
    RETURN elitea_runtime.audit_events_erase_rows_of(p_users, elitea_runtime.user_numbers_of(p_users), p_emails);
END
$fn$;
REVOKE ALL ON FUNCTION elitea_runtime.audit_events_erase_rows(uuid[], text[]) FROM PUBLIC;

-- ── the catch-up ───────────────────────────────────────────────────────────
CREATE OR REPLACE FUNCTION centry.audit_events_erase_orphans(p_limit integer,
                                                             OUT locked boolean, OUT people integer, OUT erased bigint)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_person  record;
    v_map     boolean := to_regclass('elitea_audit.guid_number_map') IS NOT NULL;
    v_known   bigint[] := ARRAY[]::bigint[];
    v_guids   uuid[] := ARRAY[]::uuid[];
    v_users   uuid[] := ARRAY[]::uuid[];
    v_numbers bigint[] := ARRAY[]::bigint[];
    v_emails  text[] := ARRAY[]::text[];
    v_own     bigint[];
    v_email   text;
BEGIN
    locked := false;
    people := 0;
    erased := 0;
    IF to_regclass('centry.audit_events') IS NULL OR to_regclass('public.auth_core__user') IS NULL
       OR (SELECT a.atttypid FROM pg_attribute AS a
            WHERE a.attrelid = to_regclass('public.auth_core__user') AND a.attname = 'id' AND NOT a.attisdropped)
          IS DISTINCT FROM 'uuid'::regtype THEN
        RETURN;
    END IF;
    IF NOT pg_try_advisory_xact_lock(hashtextextended('elitea.audit_events_erase_orphans', 0)) THEN
        RETURN;
    END IF;
    locked := true;
    IF v_map THEN
        SELECT coalesce(array_agg(m.old_number ORDER BY m.old_number), v_known),
               coalesce(array_agg(m.guid ORDER BY m.old_number), v_guids)
          INTO v_known, v_guids
          FROM elitea_audit.guid_number_map AS m
         WHERE m.kind = 'user' AND m.old_project_number = 0;
    END IF;
    FOR v_person IN
        WITH named AS (
            SELECT DISTINCT e.user_guid AS guid, e.user_id::bigint AS number
              FROM centry.audit_events e
             WHERE e.user_email IS NOT NULL
            UNION
            SELECT DISTINCT e.entity_guid, e.entity_id::bigint
              FROM centry.audit_events e
             WHERE e.entity_type = 'user' AND strpos(e.entity_name, '@') > 0
            UNION
            SELECT p.user_guid, NULL::bigint FROM elitea_runtime.audit_events_erasure_pending_guid p
            UNION
            SELECT NULL::uuid, p.user_id FROM elitea_runtime.audit_events_erasure_pending p
        ), known AS (
            SELECT u.number, u.guid FROM unnest(v_known, v_guids) AS u(number, guid)
        ), person AS (
            SELECT DISTINCT coalesce(n.guid, k.guid) AS guid,
                   CASE WHEN coalesce(n.guid, k.guid) IS NULL THEN n.number END AS number
              FROM named n
              LEFT JOIN known k ON n.guid IS NULL AND k.number = n.number
             WHERE coalesce(n.guid, k.guid) IS NOT NULL OR n.number > 0
        )
        SELECT p.guid, p.number FROM person p
         WHERE CASE WHEN p.guid IS NOT NULL
                    THEN p.guid <> '00000000-0000-0000-0000-000000000000'::uuid
                         AND NOT EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.id = p.guid)
                         AND NOT elitea_runtime.audit_events_user_held(p.guid)
                    ELSE NOT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds lh
                                      WHERE lh.released_at IS NULL AND lh.scope = 'user' AND lh.user_id = p.number) END
         ORDER BY p.guid, p.number
         LIMIT greatest(coalesce(p_limit, 0), 0)
    LOOP
        people := people + 1;
        IF v_person.guid IS NOT NULL
           AND EXISTS (SELECT 1 FROM elitea_runtime.audit_events_erasure_pending_guid p WHERE p.user_guid = v_person.guid) THEN
            erased := erased + centry.audit_events_finish_erasure(v_person.guid);
            CONTINUE;
        END IF;
        v_own := CASE WHEN v_person.guid IS NULL THEN ARRAY[v_person.number]
                      ELSE elitea_runtime.user_numbers_of(ARRAY[v_person.guid]) END;
        -- The latest address that the rows of the person stored, or the one a
        -- pending erasure kept: it finds the person in the names of other rows.
        SELECT coalesce(
            (SELECT p.email FROM elitea_runtime.audit_events_erasure_pending p
              WHERE p.user_id = ANY (v_own) AND p.email IS NOT NULL LIMIT 1),
            (SELECT e.user_email FROM centry.audit_events e
              WHERE (e.user_guid = v_person.guid OR e.user_id = ANY (v_own)) AND e.user_email IS NOT NULL
              ORDER BY e.timestamp DESC, e.id DESC LIMIT 1)) INTO v_email;
        IF v_person.guid IS NOT NULL THEN
            v_users := v_users || v_person.guid;
        END IF;
        v_numbers := v_numbers || v_own;
        v_emails := v_emails || v_email;
    END LOOP;
    -- The batch in one scan of the table.
    erased := erased + elitea_runtime.audit_events_erase_rows_of(v_users, v_numbers, v_emails);
    DELETE FROM elitea_runtime.audit_events_erasure_pending p WHERE p.user_id = ANY (v_numbers);
END
$fn$;
REVOKE ALL ON FUNCTION centry.audit_events_erase_orphans(integer) FROM PUBLIC;
