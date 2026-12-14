-- 0391_audit_export_positions_owner_functions.sql — export positions move
-- through owner functions only, and the saved security_audit retention
-- window is the owner's to change (issue 3673, follow-up of issue 3579 and
-- shared 0389; ADR-0042 decision 3, ADR-0058 sections 6 and 7).
--
-- After 0389 two writes that the retention sweeps depend on were still in
-- the app role's reach:
--
--   1. The export positions (elitea_runtime.audit_export_cursors). The
--      audit retention batch (0381) and elitea-scheduler's sweeps read the
--      slowest enabled sink's position as the export hold, and a row past
--      the hold that expires is recorded as an expiry loss. With direct
--      INSERT and UPDATE the app role could set a position past rows no
--      sink received, so those rows were swept as if delivered, with no
--      loss record.
--   2. The platform security_audit retention row of
--      elitea_runtime.retention_policy, which had no owner-only guard
--      (0389 gave the admin_audit row one).
--
-- This file closes the two.
--
-- 1. POSITIONS THROUGH OWNER FUNCTIONS.
--
--   SECURITY DEFINER, search_path = pg_catalog, pg_temp, EXECUTE revoked
--   from PUBLIC and granted by audit_tables_append_only (below) to the app
--   role, never to the recorded scheduler role (0389), which reads
--   positions and writes none:
--
--   elitea_runtime.audit_export_position_start(stream, sink, partition, txid, id)
--               creates a position that does not exist yet (ON CONFLICT DO
--               NOTHING; an existing position is never changed). The start
--               is (0, 0), or at most the stream's head; a start past it
--               creates nothing and returns false (audit_export_position_
--               at_most_head): the newest row, or the snapshot's xmin for a
--               table stream. Returns whether it created the row.
--   elitea_runtime.audit_export_position_advance(stream, sink, partition,
--               from_txid, from_id, txid, id, delivery_seq, chain_sequence,
--               chain_hash, link_id)
--               the table relays' compare-and-set (relay.go advanceCursorSQL):
--               moves the position from (from_txid, from_id) to (txid, id)
--               and records the delivery and chain values. The target must
--               not be behind the old position, and a move must land on a
--               row of the stream that the export can read (audit_export_
--               position_exported): for admin_audit and run_steps a row whose
--               inserting transaction ended before every transaction still
--               running (the relay's own bound, so no row can still appear
--               behind it); for security_signal a row of the partition's
--               chain. Returns whether the compare-and-set matched.
--   elitea_runtime.audit_export_security_position_advance(sink, partition,
--               sequence, hash, delivery_seq, link_id)
--               the security_audit delivery's record
--               (security_delivery.go advanceSecurityCursorSQL): forward
--               only, to a partition sequence that is in the durable store or
--               the outbox of the partition.
--   elitea_runtime.audit_export_position_ack_state(stream, sink, partition,
--               txid, id, state)
--               the HEC acknowledgement state of a position, guarded by the
--               position (relay.go saveAckStateSQL). It moves no position.
--   elitea_runtime.audit_export_position_rewind(stream, sink, partition, txid, id)
--               the backfill (backfill.go, which appends the audit event of
--               the request in the same transaction): moves a position BACK
--               only, on admin_audit, run_steps or security_signal, and
--               clears its chain values and acknowledgement state. A
--               position further back holds more rows, never fewer. The
--               function writes no audit event itself: a rewind, like the
--               DELETE of a position the app role keeps, re-sends rows and
--               restarts the chain baseline; neither releases a hold.
--
--   A stream other than admin_audit, run_steps, security_signal and
--   security_audit is refused, except to a session of the owner (a relay
--   test that tails a table of its own; the owner may write the positions
--   directly anyway). The four streams are checked for every caller.
--
--   audit_tables_append_only (replaced) also revokes INSERT, UPDATE and
--   TRUNCATE on elitea_runtime.audit_export_cursors from the role it is
--   given. elitea-migrate runs grant_app_role, and grant_scheduler_role for
--   the scheduler role, after every run, so both lose the direct writes. The
--   app role keeps SELECT and DELETE: releasing the positions of a removed
--   sink or a deleted partition is the sink lifecycle, which the app role
--   already controls through elitea_runtime.audit_export_sinks.
--
--   WHAT IS NOT HERE. What the database cannot see is the receiver: a
--   compromised app role can still move a position to any row the export
--   can read, before the sink really received it. It can also still release
--   a hold without moving a position: DELETE a position, or disable or
--   delete the sink record (audit_export_sinks), which the sweeps then skip
--   (issue 3683 moves those behind owner functions). What it can no longer
--   do is move a position past a row the export cannot read yet (a
--   transaction still open), or to a position that names no row.
--
-- 2. THE SAVED SECURITY AUDIT RETENTION WINDOW IS THE OWNER'S.
--
--   elitea_runtime.retention_policy_audit_owner_only, the trigger function
--   of 0389, now guards the platform rows of admin_audit AND security_audit:
--   only the table's owner (or a member of it) creates, changes or removes
--   them. elitea-main saves both on its owner pool, as 0389 set up for
--   admin_audit; without one the save answers 409 conflict.
--
-- Rolling upgrade: on a two-role install, a previous-release elitea-main
-- that writes positions directly is refused (SQLSTATE 42501) once
-- elitea-migrate has granted the roles: its export passes fail and log the
-- error, nothing is skipped or lost, and the new release resumes from the
-- recorded positions. A one-role install sees no change.
--
-- Idempotent. Tolerates a database without the positions, the sink records,
-- the streams' tables or the retention policy table. No BEGIN/COMMIT: the
-- ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

-- ── 1. Positions through owner functions ──────────────────────────────────

-- Whether (txid, id) on a stream's partition names a row the export reads.
-- Owner only: the functions below call it.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_position_exported(
    p_stream text, p_partition text, p_txid bigint, p_id bigint)
RETURNS boolean
LANGUAGE plpgsql
STABLE
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_xmin bigint := pg_snapshot_xmin(pg_current_snapshot())::text::bigint;
    v_found boolean := false;
BEGIN
    IF p_txid IS NULL OR p_id IS NULL THEN
        RETURN false;
    END IF;
    CASE p_stream
    WHEN 'admin_audit' THEN
        IF p_partition <> '' OR to_regclass('centry.audit_events') IS NULL THEN
            RETURN false;
        END IF;
        -- A row from before 0196 has export_txid 0; its set is closed.
        SELECT EXISTS (SELECT 1 FROM centry.audit_events AS e
                        WHERE e.id = p_id AND e.export_txid = p_txid AND e.export_txid < v_xmin)
          INTO v_found;
    WHEN 'run_steps' THEN
        IF p_partition <> '' OR to_regclass('elitea_runtime.run_steps') IS NULL THEN
            RETURN false;
        END IF;
        SELECT EXISTS (SELECT 1 FROM elitea_runtime.run_steps AS s
                        WHERE s.id = p_id AND s.export_txid = p_txid AND s.export_txid < v_xmin)
          INTO v_found;
    WHEN 'security_signal' THEN
        -- Chain order is commit order (the partition's head lock is held to
        -- commit), so a row of the chain has every lower position before it.
        IF p_partition = '' OR to_regclass('elitea_runtime.security_signals') IS NULL THEN
            RETURN false;
        END IF;
        SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s
                        WHERE s.partition = p_partition AND s.epoch = p_txid AND s.partition_seq = p_id)
          INTO v_found;
    WHEN 'security_audit' THEN
        -- The partition sequence is gap-free and appended under the
        -- partition's head lock; the durable store keeps every row, the
        -- outbox the ones not yet pruned.
        IF p_partition = '' OR p_txid <> 0 THEN
            RETURN false;
        END IF;
        IF to_regclass('elitea_identity.security_audit_events') IS NOT NULL THEN
            SELECT EXISTS (SELECT 1 FROM elitea_identity.security_audit_events AS d
                            WHERE d.partition_key = p_partition AND d.partition_seq = p_id)
              INTO v_found;
        END IF;
        IF NOT v_found AND to_regclass('elitea_runtime.security_audit_outbox') IS NOT NULL THEN
            SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_audit_outbox AS o
                            WHERE o.partition_key = p_partition AND o.partition_seq = p_id)
              INTO v_found;
        END IF;
    ELSE
        RETURN false;
    END CASE;
    RETURN coalesce(v_found, false);
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_position_exported(text, text, bigint, bigint) IS
    'Issue 3673: whether a position names a row of the stream that the export reads (a table row whose transaction ended before every running one, a chain row of the partition, a security audit sequence of the partition).';

REVOKE ALL ON FUNCTION elitea_runtime.audit_export_position_exported(text, text, bigint, bigint) FROM PUBLIC;

-- Whether (txid, id) is a start a new position may take on a stream's
-- partition: (0, 0), or at most the stream's head. Owner only.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_position_at_most_head(
    p_stream text, p_partition text, p_txid bigint, p_id bigint)
RETURNS boolean
LANGUAGE plpgsql
STABLE
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_xmin bigint := pg_snapshot_xmin(pg_current_snapshot())::text::bigint;
    v_txid bigint;
    v_id   bigint;
BEGIN
    IF p_txid IS NULL OR p_id IS NULL OR p_txid < 0 OR p_id < 0 THEN
        RETURN false;
    END IF;
    IF p_stream NOT IN ('admin_audit', 'run_steps', 'security_signal', 'security_audit') THEN
        RETURN false;
    END IF;
    IF p_txid = 0 AND p_id = 0 THEN
        RETURN true;
    END IF;
    CASE p_stream
    WHEN 'admin_audit', 'run_steps' THEN
        -- One position per sink. The relay starts a new sink at the newest
        -- row, or at (xmin, 0) when that is later (relay.go ensureCursorsSQL).
        IF p_partition <> '' THEN
            RETURN false;
        END IF;
        IF p_stream = 'admin_audit' AND to_regclass('centry.audit_events') IS NOT NULL THEN
            SELECT e.export_txid, e.id INTO v_txid, v_id
              FROM centry.audit_events AS e
             WHERE e.export_txid <> 0
             ORDER BY e.export_txid DESC, e.id DESC
             LIMIT 1;
        ELSIF p_stream = 'run_steps' AND to_regclass('elitea_runtime.run_steps') IS NOT NULL THEN
            SELECT s.export_txid, s.id INTO v_txid, v_id
              FROM elitea_runtime.run_steps AS s
             ORDER BY s.export_txid DESC, s.id DESC
             LIMIT 1;
        END IF;
        IF v_txid IS NULL OR (v_txid, v_id) < (v_xmin, 0::bigint) THEN
            v_txid := v_xmin;
            v_id := 0;
        END IF;
    WHEN 'security_signal' THEN
        IF p_partition = '' OR to_regclass('elitea_runtime.security_signal_heads') IS NULL THEN
            RETURN false;
        END IF;
        SELECT h.epoch, h.last_seq INTO v_txid, v_id
          FROM elitea_runtime.security_signal_heads AS h
         WHERE h.partition = p_partition;
    WHEN 'security_audit' THEN
        IF p_partition = '' OR p_txid <> 0 OR to_regclass('elitea_runtime.security_audit_heads') IS NULL THEN
            RETURN false;
        END IF;
        SELECT 0::bigint, h.last_seq INTO v_txid, v_id
          FROM elitea_runtime.security_audit_heads AS h
         WHERE h.partition_key = p_partition;
    END CASE;
    RETURN v_txid IS NOT NULL AND (p_txid, p_id) <= (v_txid, v_id);
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_position_at_most_head(text, text, bigint, bigint) IS
    'Issue 3673: whether a new export position may start at a point: (0, 0), or at most the stream''s head (the newest row, or the snapshot''s xmin for a table stream).';

REVOKE ALL ON FUNCTION elitea_runtime.audit_export_position_at_most_head(text, text, bigint, bigint) FROM PUBLIC;

-- Whether a stream is one the position functions check: the four product
-- streams. Any other stream name is refused to every caller but the owner
-- (a test of the relay may tail a table of its own as the owner, who can
-- write the positions directly anyway). Owner only.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_position_unchecked(p_stream text)
RETURNS boolean
LANGUAGE plpgsql
STABLE
SET search_path = pg_catalog, pg_temp
AS $fn$
BEGIN
    IF p_stream IN ('admin_audit', 'run_steps', 'security_signal', 'security_audit') THEN
        RETURN false;
    END IF;
    IF NOT pg_has_role(session_user,
                       (SELECT c.relowner FROM pg_class c WHERE c.oid = 'elitea_runtime.audit_export_cursors'::regclass),
                       'MEMBER') THEN
        RAISE EXCEPTION 'audit export position: % is not an export stream (issue 3673)', p_stream
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN true;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_position_unchecked(text) IS
    'Issue 3673: false for the four export streams, whose positions the functions check; true for another stream when the session is the owner''s; refuses another stream to every other session.';

REVOKE ALL ON FUNCTION elitea_runtime.audit_export_position_unchecked(text) FROM PUBLIC;

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_position_start(
    p_stream text, p_sink uuid, p_partition text, p_txid bigint, p_id bigint)
RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    n bigint;
BEGIN
    IF p_stream IS NULL OR p_sink IS NULL OR p_partition IS NULL THEN
        RAISE EXCEPTION 'audit export position: stream, sink and partition are required'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    -- A start past the head creates nothing and is not an error: the
    -- ensure statements create every sink's and partition's positions in
    -- one statement, and one start that is refused must not stop the rest
    -- (the position is created on a later pass, from a head that moved).
    IF NOT elitea_runtime.audit_export_position_unchecked(p_stream)
       AND NOT elitea_runtime.audit_export_position_at_most_head(p_stream, p_partition, p_txid, p_id) THEN
        RETURN false;
    END IF;
    INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, partition_key, last_txid, last_id)
    VALUES (p_stream, p_sink, p_partition, p_txid, p_id)
    ON CONFLICT (stream, sink_id, partition_key) DO NOTHING;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n = 1;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_position_start(text, uuid, text, bigint, bigint) IS
    'Issue 3673: creates an export position that does not exist yet, at (0, 0) or at most the stream''s head; never changes an existing one. Returns whether it created it (false for a start past the head).';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_position_advance(
    p_stream text, p_sink uuid, p_partition text,
    p_from_txid bigint, p_from_id bigint, p_txid bigint, p_id bigint,
    p_delivery_seq bigint, p_chain_sequence bigint, p_chain_hash bytea, p_link_id bigint)
RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    n bigint;
BEGIN
    IF p_txid IS NULL OR p_id IS NULL OR p_from_txid IS NULL OR p_from_id IS NULL THEN
        RAISE EXCEPTION 'audit export position: the positions are required'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF (p_txid, p_id) < (p_from_txid, p_from_id) THEN
        RAISE EXCEPTION 'audit export position: % (%, %) is behind (%, %); a position only moves forward (issue 3673)',
                p_stream, p_txid, p_id, p_from_txid, p_from_id
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF (p_txid, p_id) > (p_from_txid, p_from_id)
       AND NOT elitea_runtime.audit_export_position_unchecked(p_stream)
       AND NOT elitea_runtime.audit_export_position_exported(p_stream, p_partition, p_txid, p_id) THEN
        RAISE EXCEPTION 'audit export position: % (%, %) on partition "%" is not a row the export can read (issue 3673)',
                p_stream, p_txid, p_id, p_partition
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    UPDATE elitea_runtime.audit_export_cursors AS c
       SET last_txid = p_txid, last_id = p_id,
           delivery_seq = coalesce(p_delivery_seq, c.delivery_seq),
           updated_at = clock_timestamp(),
           last_chain_sequence = coalesce(p_chain_sequence, c.last_chain_sequence),
           last_chain_hash = CASE WHEN p_chain_sequence IS NULL THEN c.last_chain_hash ELSE p_chain_hash END,
           last_link_id = greatest(c.last_link_id, p_link_id),
           ack_state = NULL
     WHERE c.stream = p_stream AND c.sink_id = p_sink AND c.partition_key = p_partition
       AND c.last_txid = p_from_txid AND c.last_id = p_from_id;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n = 1;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_position_advance(text, uuid, text, bigint, bigint, bigint, bigint, bigint, bigint, bytea, bigint) IS
    'Issue 3673: the table relays'' compare-and-set: moves a position forward only, onto a row the export can read, and records the delivery and chain values. Returns whether the compare-and-set matched.';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_security_position_advance(
    p_sink uuid, p_partition text, p_sequence bigint, p_hash bytea, p_delivery_seq bigint, p_link_id bigint)
RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_last bigint;
BEGIN
    SELECT c.last_id INTO v_last
      FROM elitea_runtime.audit_export_cursors AS c
     WHERE c.stream = 'security_audit' AND c.sink_id = p_sink AND c.partition_key = p_partition
       FOR UPDATE;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    IF p_sequence IS NOT NULL AND p_sequence > v_last
       AND NOT elitea_runtime.audit_export_position_exported('security_audit', p_partition, 0, p_sequence) THEN
        RAISE EXCEPTION 'audit export position: security_audit sequence % on partition "%" is not a stored row (issue 3673)',
                p_sequence, p_partition
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    UPDATE elitea_runtime.audit_export_cursors AS c
       SET last_id = greatest(c.last_id, coalesce(p_sequence, c.last_id)),
           last_chain_sequence = CASE WHEN p_sequence IS NULL THEN c.last_chain_sequence
                                      ELSE greatest(coalesce(c.last_chain_sequence, 0), p_sequence) END,
           last_chain_hash = CASE WHEN p_sequence IS NULL OR p_sequence < coalesce(c.last_chain_sequence, 0)
                                  THEN c.last_chain_hash ELSE p_hash END,
           delivery_seq = greatest(c.delivery_seq, p_delivery_seq),
           last_link_id = greatest(c.last_link_id, p_link_id),
           updated_at = clock_timestamp()
     WHERE c.stream = 'security_audit' AND c.sink_id = p_sink AND c.partition_key = p_partition;
    RETURN true;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_security_position_advance(uuid, text, bigint, bytea, bigint, bigint) IS
    'Issue 3673: records what a sink settled on a security_audit partition: forward only, onto a stored partition sequence. Returns whether the position exists.';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_position_ack_state(
    p_stream text, p_sink uuid, p_partition text, p_txid bigint, p_id bigint, p_state jsonb)
RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    n bigint;
BEGIN
    UPDATE elitea_runtime.audit_export_cursors AS c
       SET ack_state = p_state
     WHERE c.stream = p_stream AND c.sink_id = p_sink AND c.partition_key = p_partition
       AND c.last_txid = p_txid AND c.last_id = p_id;
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n = 1;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_position_ack_state(text, uuid, text, bigint, bigint, jsonb) IS
    'Issue 3673: stores the HEC acknowledgement state of an export position, guarded by the position; moves no position.';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_position_rewind(
    p_stream text, p_sink uuid, p_partition text, p_txid bigint, p_id bigint)
RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    n bigint;
BEGIN
    IF p_txid IS NULL OR p_id IS NULL OR p_txid < 0 OR p_id < 0 THEN
        RAISE EXCEPTION 'audit export position: a rewind needs a position'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    -- The streams the backfill repositions (backfill.go backfillStatements
    -- and backfillSignalsSQL); security_audit has no backfill.
    IF p_stream NOT IN ('admin_audit', 'run_steps', 'security_signal')
       AND elitea_runtime.audit_export_position_unchecked(p_stream) IS NOT TRUE THEN
        RAISE EXCEPTION 'audit export position: % has no backfill (issue 3673)', p_stream
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    UPDATE elitea_runtime.audit_export_cursors AS c
       SET last_txid = p_txid, last_id = p_id, last_chain_sequence = NULL, last_chain_hash = NULL,
           ack_state = NULL, updated_at = clock_timestamp()
     WHERE c.stream = p_stream AND c.sink_id = p_sink AND c.partition_key = p_partition
       AND (c.last_txid, c.last_id) > (p_txid, p_id);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n = 1;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_export_position_rewind(text, uuid, text, bigint, bigint) IS
    'Issue 3673: moves an export position back only (the backfill; admin_audit, run_steps and security_signal) and clears its chain values and acknowledgement state. Returns whether it moved.';

DO $$
DECLARE
    v_fn text;
BEGIN
    FOREACH v_fn IN ARRAY ARRAY[
        'elitea_runtime.audit_export_position_start(text,uuid,text,bigint,bigint)',
        'elitea_runtime.audit_export_position_advance(text,uuid,text,bigint,bigint,bigint,bigint,bigint,bigint,bytea,bigint)',
        'elitea_runtime.audit_export_security_position_advance(uuid,text,bigint,bytea,bigint,bigint)',
        'elitea_runtime.audit_export_position_ack_state(text,uuid,text,bigint,bigint,jsonb)',
        'elitea_runtime.audit_export_position_rewind(text,uuid,text,bigint,bigint)'
    ] LOOP
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', v_fn);
    END LOOP;
END
$$;

-- 0389's body, with the positions: INSERT, UPDATE and TRUNCATE revoked, the
-- position functions granted to every role but the recorded scheduler role.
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
    -- The export positions (issue 3673): read and released directly, moved
    -- through the owner functions only.
    IF to_regclass('elitea_runtime.audit_export_cursors') IS NOT NULL THEN
        EXECUTE format('REVOKE INSERT, UPDATE, TRUNCATE ON TABLE elitea_runtime.audit_export_cursors FROM %I', p_role);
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
        'elitea_runtime.audit_export_position_rewind(text,uuid,text,bigint,bigint)'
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
    'Issues 3486, 3579 and 3673: takes UPDATE, DELETE and TRUNCATE on centry.audit_events, every write on the chain side tables, and INSERT, UPDATE and TRUNCATE on the export positions from the role; grants it EXECUTE on the erasure functions, on the export position functions unless it is the recorded scheduler role, and on the retention batch only while no scheduler role is recorded or the role is the recorded one. Idempotent; a no-op for the owner itself.';

REVOKE ALL ON FUNCTION elitea_runtime.audit_tables_append_only(text) FROM PUBLIC;

-- ── 2. The saved security audit retention window is the owner's ───────────

-- 0389's trigger function, for both audit classes. The trigger of 0389
-- calls it by name, so replacing the body is enough.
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
        v_audit := OLD.scope = 'platform' AND OLD.data_class IN ('admin_audit', 'security_audit');
    END IF;
    IF NOT v_audit AND TG_OP IN ('INSERT', 'UPDATE') THEN
        v_audit := NEW.scope = 'platform' AND NEW.data_class IN ('admin_audit', 'security_audit');
    END IF;
    IF v_audit THEN
        SELECT c.relowner INTO v_owner FROM pg_class c WHERE c.oid = TG_RELID;
        IF NOT pg_has_role(current_user, v_owner, 'MEMBER') THEN
            RAISE EXCEPTION 'the admin_audit and security_audit retention policies are written by the database owner only (issues 3579, 3673)'
                USING ERRCODE = 'insufficient_privilege',
                      HINT = 'elitea-main saves them on its owner pool';
        END IF;
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.retention_policy_audit_owner_only() IS
    'Issues 3579 and 3673: refuses a write of the platform admin_audit or security_audit retention row by any role but the table owner, so the app role cannot shorten either audit retention window.';

REVOKE ALL ON FUNCTION elitea_runtime.retention_policy_audit_owner_only() FROM PUBLIC;

DO $$
BEGIN
    IF to_regclass('elitea_runtime.retention_policy') IS NULL THEN
        RAISE NOTICE '0391: elitea_runtime.retention_policy is absent; no policy guard';
        RETURN;
    END IF;
    -- 0389 created it; a database that skipped 0389's guard gets it here.
    DROP TRIGGER IF EXISTS retention_policy_audit_owner_only ON elitea_runtime.retention_policy;
    CREATE TRIGGER retention_policy_audit_owner_only
        BEFORE INSERT OR UPDATE OR DELETE ON elitea_runtime.retention_policy
        FOR EACH ROW EXECUTE FUNCTION elitea_runtime.retention_policy_audit_owner_only();
END
$$;

-- ── The app role, now ──────────────────────────────────────────────────────

DO $$
DECLARE
    v_role text := nullif(btrim(coalesce(current_setting('elitea.app_role', true), '')), '');
BEGIN
    IF v_role IS NULL THEN
        RAISE NOTICE '0391: elitea.app_role is not set; one role for everything, no revoke';
        RETURN;
    END IF;
    PERFORM elitea_runtime.grant_app_role(v_role);
END
$$;
