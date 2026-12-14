-- 0392_audit_export_sink_release_owner_functions.sql — releasing an export
-- position, and disabling or deleting an export sink, go through owner
-- functions that require a security audit record of the change in the same
-- transaction (issue 3683, follow-up of issue 3673 and shared 0391;
-- ADR-0042 decision 3, ADR-0058 sections 6 and 7).
--
-- After 0391 the app role could no longer create or move a position, but it
-- could still release a sink's hold on the retention sweeps without a trace
-- the database checks: DELETE a position, or set the sink record's enabled
-- to false or DELETE the record (the sweeps read the enabled sinks'
-- positions only). This file closes those writes.
--
-- THE RECORD. elitea-main writes a config.changed security audit event for
-- the sink (resource_type audit_export_sink, resource_id the sink id) in
-- the transaction of every disable, delete and position release: an
-- administrator's or a project owner's change (sinkstore.go), the retiring
-- of an operator sink no longer configured, the removal of a deleted
-- project's sinks, and the release of a sink's signal positions when its
-- signal switch turns off (each with a "system:" principal). The functions
-- below refuse (SQLSTATE 42501) unless the security audit outbox holds such
-- an event that THIS transaction wrote and that records the operation: a
-- delete needs action audit_export.sink.deleted, a disable the reason
-- control_disabled:sink_disabled, a release either of those or action
-- audit_export.sink.positions_released (elitea_runtime.audit_export_sink_
-- change_recorded: an outbox row the transaction can see whose writing
-- transaction is still in progress is its own, savepoints included). The
-- event is chained, stored and exported like every security audit event,
-- so a release leaves an owner-checked record of who did it and why.
--
-- SECURITY DEFINER, search_path = pg_catalog, pg_temp, EXECUTE revoked from
-- PUBLIC and granted by audit_tables_append_only to every role but the
-- recorded scheduler role:
--
--   elitea_runtime.audit_export_sink_disable(sink)    enabled := false (record
--                                                      required)
--   elitea_runtime.audit_export_sink_delete(sink)     the record, its positions,
--                                                      checkpoints and secrets
--                                                      cascade (record required)
--   elitea_runtime.audit_export_positions_release(sink, stream)
--                                                      the sink's positions on
--                                                      stream, or on every stream
--                                                      when stream is NULL (record
--                                                      required)
--   elitea_runtime.audit_export_sink_enable(sink)     enabled := true; an
--                                                      "internal" record never.
--                                                      Enabling releases nothing,
--                                                      so it needs no record; the
--                                                      product records it anyway
--                                                      where a person does it.
--   elitea_runtime.audit_export_release_gone_partitions(stream)
--                                                      the security_signal
--                                                      positions of partitions
--                                                      whose chain head is gone
--                                                      (a deleted project). It
--                                                      checks that condition
--                                                      itself and needs no record.
--
-- audit_tables_append_only (replaced) revokes DELETE on
-- elitea_runtime.audit_export_cursors too (0391 revoked INSERT, UPDATE and
-- TRUNCATE), and DELETE, TRUNCATE and table-level UPDATE on
-- elitea_runtime.audit_export_sinks, then grants UPDATE on every column of
-- the sink records but enabled, name, origin and project_id (what a
-- retention hold reads) and id, created_at, created_by and seeded_fresh
-- (which no write changes). Inserting a sink record stays the app role's: a
-- new record holds no rows back.
--
-- WHAT IS NOT HERE. The app role still writes the other columns of a sink
-- record (its target, filter and switches), which the product audits as
-- sink changes; a filter that admits nothing narrows what a sink receives,
-- but releases no hold. The receiver is not checked (0391).
--
-- Rolling upgrade: on a two-role install, once elitea-migrate has granted
-- the roles, an elitea-main of the previous release is refused (42501)
-- every statement that names the enabled column or deletes a sink record
-- or a position. PostgreSQL checks a column grant when it plans the
-- statement, whether or not a row matches. So on such a replica every
-- export pass fails at "ensure sink records", every administrator or
-- project sink update (of any field) and delete is refused, and a restarted
-- replica's operator boot sync fails. Nothing is lost: positions stay where
-- they are and the new release resumes from them. A one-role install sees
-- no change.
--
-- Idempotent. Tolerates a database without the sink records, the positions
-- or the security audit outbox. No BEGIN/COMMIT: the ledgered runner wraps
-- the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

-- Whether a row whose xmin is p_xmin, and that the caller can see, was
-- written by the caller's own transaction (or one of its subtransactions):
-- a visible row whose writing transaction is still in progress is one.
-- Owner only.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_written_here(p_xmin xid)
RETURNS boolean
LANGUAGE plpgsql
VOLATILE
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    -- This transaction's own id: its subtransactions' ids follow it, and
    -- every id that can still be in progress is within 2^31 of it.
    v_top  bigint := pg_current_xact_id()::text::bigint;
    v_full bigint;
BEGIN
    IF p_xmin IS NULL THEN
        RETURN false;
    END IF;
    -- The 64-bit id of p_xmin: the one in the window around v_top.
    v_full := ((v_top >> 32) << 32) | p_xmin::text::bigint;
    IF v_full > v_top + 2147483648 THEN
        v_full := v_full - 4294967296;
    ELSIF v_full < v_top - 2147483648 THEN
        v_full := v_full + 4294967296;
    END IF;
    IF v_full < 3 THEN
        RETURN false;
    END IF;
    RETURN pg_xact_status(v_full::text::xid8) = 'in progress';
END
$fn$;

REVOKE ALL ON FUNCTION elitea_runtime.audit_written_here(xid) FROM PUBLIC;

-- Whether this transaction wrote a security audit event about the sink
-- that records the operation p_kind (owner only):
--
--   delete   a config.changed event with action audit_export.sink.deleted;
--   disable  a config.changed event marked control_disabled:sink_disabled
--            (the sink disabled, ClassifyChange in elitea-main);
--   release  either of those, or a config.changed event with action
--            audit_export.sink.positions_released.
--
-- So the record names what the operation released, and the SIEM rule of
-- the hardening checklist (those action and reason markers) matches every
-- release.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_sink_change_recorded(p_sink uuid, p_kind text)
RETURNS boolean
LANGUAGE plpgsql
VOLATILE
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_found boolean := false;
BEGIN
    IF p_sink IS NULL OR p_kind IS NULL OR p_kind NOT IN ('delete', 'disable', 'release')
       OR to_regclass('elitea_runtime.security_audit_outbox') IS NULL THEN
        RETURN false;
    END IF;
    -- An event of this transaction is not stored yet: the relay copies
    -- only committed rows, so the unstored partial index finds it.
    SELECT EXISTS (
        SELECT 1 FROM elitea_runtime.security_audit_outbox AS o
         WHERE o.stored_at IS NULL
           AND o.event_type = 'ai.elitea.security.v1.config.changed'
           AND o.event -> 'data' ->> 'resource_type' = 'audit_export_sink'
           AND o.event -> 'data' ->> 'resource_id' = p_sink::text
           AND CASE p_kind
                 WHEN 'delete' THEN o.event -> 'data' ->> 'action' = 'audit_export.sink.deleted'
                 WHEN 'disable' THEN coalesce(o.event -> 'data' -> 'reasons', '[]'::jsonb) ? 'control_disabled:sink_disabled'
                 ELSE o.event -> 'data' ->> 'action' IN ('audit_export.sink.deleted', 'audit_export.sink.positions_released')
                      OR coalesce(o.event -> 'data' -> 'reasons', '[]'::jsonb) ? 'control_disabled:sink_disabled'
               END
           AND elitea_runtime.audit_written_here(o.xmin))
      INTO v_found;
    RETURN v_found;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_sink_change_recorded(uuid, text) IS
    'Issue 3683: whether the current transaction wrote a security audit event about the export sink that records a delete, a disable or a position release (p_kind).';

REVOKE ALL ON FUNCTION elitea_runtime.audit_export_sink_change_recorded(uuid, text) FROM PUBLIC;

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_sink_require_record(p_sink uuid, p_kind text)
RETURNS void
LANGUAGE plpgsql
VOLATILE
SET search_path = pg_catalog, pg_temp
AS $fn$
BEGIN
    IF NOT elitea_runtime.audit_export_sink_change_recorded(p_sink, p_kind) THEN
        RAISE EXCEPTION 'audit export sink %: a % needs a security audit event that records it, in the same transaction (issue 3683)',
                p_sink, p_kind
            USING ERRCODE = 'insufficient_privilege';
    END IF;
END
$fn$;

REVOKE ALL ON FUNCTION elitea_runtime.audit_export_sink_require_record(uuid, text) FROM PUBLIC;

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_sink_disable(p_sink uuid)
RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    n bigint;
BEGIN
    PERFORM elitea_runtime.audit_export_sink_require_record(p_sink, 'disable');
    UPDATE elitea_runtime.audit_export_sinks AS k
       SET enabled = false, updated_at = clock_timestamp()
     WHERE k.id = p_sink AND k.enabled;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n = 1;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_sink_disable(uuid) IS
    'Issue 3683: disables an export sink, only with a security audit event of the change in the same transaction. Returns whether it changed the record.';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_sink_delete(p_sink uuid)
RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    n bigint;
BEGIN
    PERFORM elitea_runtime.audit_export_sink_require_record(p_sink, 'delete');
    DELETE FROM elitea_runtime.audit_export_sinks AS k WHERE k.id = p_sink;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n = 1;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_sink_delete(uuid) IS
    'Issue 3683: deletes an export sink record (its positions, checkpoints and secrets cascade), only with a security audit event of the change in the same transaction. Returns whether it deleted it.';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_positions_release(p_sink uuid, p_stream text)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    n bigint;
BEGIN
    PERFORM elitea_runtime.audit_export_sink_require_record(p_sink, 'release');
    DELETE FROM elitea_runtime.audit_export_cursors AS c
     WHERE c.sink_id = p_sink AND (p_stream IS NULL OR c.stream = p_stream);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_positions_release(uuid, text) IS
    'Issue 3683: deletes an export sink''s positions on a stream (every stream when NULL), only with a security audit event of the change in the same transaction. Returns how many.';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_sink_enable(p_sink uuid)
RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    n bigint;
BEGIN
    UPDATE elitea_runtime.audit_export_sinks AS k
       SET enabled = true, updated_at = clock_timestamp()
     WHERE k.id = p_sink AND NOT k.enabled AND k.type <> 'internal';
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n = 1;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_sink_enable(uuid) IS
    'Issue 3683: enables an export sink record (never an internal one). Enabling releases no hold, so it needs no record. Returns whether it changed the record.';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_release_gone_partitions(p_stream text)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    n bigint := 0;
BEGIN
    IF p_stream IS DISTINCT FROM 'security_signal' THEN
        RAISE EXCEPTION 'audit export positions: only security_signal has partitions that go (issue 3683)'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF to_regclass('elitea_runtime.security_signal_heads') IS NULL THEN
        RETURN 0;
    END IF;
    DELETE FROM elitea_runtime.audit_export_cursors AS c
     WHERE c.stream = 'security_signal' AND c.partition_key <> ''
       AND NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signal_heads AS h WHERE h.partition = c.partition_key);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_release_gone_partitions(text) IS
    'Issue 3683: deletes the security_signal positions of partitions whose chain head is gone (a deleted project). Returns how many.';

DO $$
DECLARE
    v_fn text;
BEGIN
    FOREACH v_fn IN ARRAY ARRAY[
        'elitea_runtime.audit_export_sink_enable(uuid)',
        'elitea_runtime.audit_export_sink_disable(uuid)',
        'elitea_runtime.audit_export_sink_delete(uuid)',
        'elitea_runtime.audit_export_positions_release(uuid,text)',
        'elitea_runtime.audit_export_release_gone_partitions(text)'
    ] LOOP
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', v_fn);
    END LOOP;
END
$$;

-- 0391's body, with the sink records and the release functions.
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
    v_columns   text;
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
    -- The export positions (issues 3673, 3683): read directly, created,
    -- moved and released through the owner functions only.
    IF to_regclass('elitea_runtime.audit_export_cursors') IS NOT NULL THEN
        EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON TABLE elitea_runtime.audit_export_cursors FROM %I', p_role);
        v_changed := v_changed + 1;
    END IF;
    -- The sink records (issue 3683): no DELETE, and UPDATE on every column
    -- but the ones a retention hold or a record's identity reads: enabled
    -- (the sweeps count enabled sinks only), name and origin (the run_steps
    -- hold counts an operator sink by name, an administrator sink by
    -- origin), project_id (a project sink's tenant), and id, created_at,
    -- created_by and seeded_fresh, which no write changes. The column list
    -- is read now, so a later column is granted by the next run
    -- (elitea-migrate runs this after every run).
    IF to_regclass('elitea_runtime.audit_export_sinks') IS NOT NULL THEN
        SELECT string_agg(quote_ident(a.attname), ', ' ORDER BY a.attnum) INTO v_columns
          FROM pg_attribute AS a
         WHERE a.attrelid = 'elitea_runtime.audit_export_sinks'::regclass
           AND a.attnum > 0 AND NOT a.attisdropped
           AND a.attname NOT IN ('enabled', 'name', 'origin', 'project_id', 'id', 'created_at', 'created_by', 'seeded_fresh');
        EXECUTE format('REVOKE UPDATE, DELETE, TRUNCATE ON TABLE elitea_runtime.audit_export_sinks FROM %I', p_role);
        EXECUTE format('GRANT UPDATE (%s) ON TABLE elitea_runtime.audit_export_sinks TO %I', v_columns, p_role);
        v_changed := v_changed + 1;
    END IF;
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
    -- The position functions: elitea-main's export relays call them; the
    -- scheduler role reads positions and moves none.
    FOREACH v_fn IN ARRAY ARRAY[
        'elitea_runtime.audit_export_position_start(text,uuid,text,bigint,bigint)',
        'elitea_runtime.audit_export_position_advance(text,uuid,text,bigint,bigint,bigint,bigint,bigint,bigint,bytea,bigint)',
        'elitea_runtime.audit_export_security_position_advance(uuid,text,bigint,bytea,bigint,bigint)',
        'elitea_runtime.audit_export_position_ack_state(text,uuid,text,bigint,bigint,jsonb)',
        'elitea_runtime.audit_export_position_rewind(text,uuid,text,bigint,bigint)',
        'elitea_runtime.audit_export_sink_enable(uuid)',
        'elitea_runtime.audit_export_sink_disable(uuid)',
        'elitea_runtime.audit_export_sink_delete(uuid)',
        'elitea_runtime.audit_export_positions_release(uuid,text)',
        'elitea_runtime.audit_export_release_gone_partitions(text)'
    ] LOOP
        CONTINUE WHEN to_regprocedure(v_fn) IS NULL;
        IF v_scheduler IS NOT NULL AND v_scheduler = p_role THEN
            EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM %I', v_fn, p_role);
        ELSE
            EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO %I', v_fn, p_role);
        END IF;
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
    'Issues 3486, 3579, 3673 and 3683: takes UPDATE, DELETE and TRUNCATE on centry.audit_events, every write on the chain side tables, every write on the export positions, and DELETE, TRUNCATE and UPDATE of enabled, name, origin, project_id, id, created_at, created_by and seeded_fresh on the export sink records from the role; grants it EXECUTE on the erasure functions, on the export position and sink functions unless it is the recorded scheduler role, and on the retention batch only while no scheduler role is recorded or the role is the recorded one. Idempotent; a no-op for the owner itself.';

REVOKE ALL ON FUNCTION elitea_runtime.audit_tables_append_only(text) FROM PUBLIC;

-- ── The app role, now ──────────────────────────────────────────────────────

DO $$
DECLARE
    v_role text := nullif(btrim(coalesce(current_setting('elitea.app_role', true), '')), '');
BEGIN
    IF v_role IS NULL THEN
        RAISE NOTICE '0392: elitea.app_role is not set; one role for everything, no revoke';
        RETURN;
    END IF;
    PERFORM elitea_runtime.grant_app_role(v_role);
END
$$;
