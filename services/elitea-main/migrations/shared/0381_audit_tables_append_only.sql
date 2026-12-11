-- 0381_audit_tables_append_only.sql — the audit tables are append-only for
-- the database app role (issue 3486, follow-up of issue 2965; ADR-0042
-- decision 3, ADR-0058 section 7).
--
-- After shared 0374 the app role has SELECT, INSERT, UPDATE and DELETE on
-- every table the owner owns, the audit tables included. Two runtime paths
-- needed those rights: the scheduler's audit retention sweep (DELETE of
-- expired rows and their chain links, UPDATE of the chain head's prune
-- anchor) and the erasure path of shared 0345 (UPDATE of centry.audit_events).
-- The row triggers of 0206 and 0345 refuse a change of a chained row, but a
-- role with DELETE could still delete any row. This file moves both paths
-- into owner-owned functions and takes the rights from the app role.
--
-- SECURITY DEFINER, search_path = pg_catalog, pg_temp:
--
--   centry.audit_events_chain()          the AFTER INSERT trigger of 0206.
--                     It writes the row's link and moves the chain head. As
--                     the owner, an INSERT by the app role still chains the
--                     row, and the app role needs no write right on the
--                     chain tables.
--   centry.audit_events_erase_person, centry.audit_events_erase_people,
--   centry.audit_events_finish_erasure, centry.audit_events_erase_orphans
--                     the erasure entry points of 0345, unchanged. Their
--                     inner helpers run as the owner because the caller does.
--   elitea_runtime.audit_events_retention_batch(cutoff, batch, hold_txid,
--                                               hold_id, grace_end)
--                     NEW. One batch of the retention sweep, the statements
--                     elitea-scheduler sent before this file
--                     (internal/auditretention sweeper.go): the rows older
--                     than the cutoff, the chained rows only as a contiguous
--                     prefix with the prune anchor moved, the export hold
--                     when hold_txid is set, and the expiry loss rows when
--                     grace_end is set. It reads the export hold itself
--                     and applies the tighter of its own and the caller's,
--                     so a caller cannot delete a row no sink has received
--                     by passing no hold. It reads the administrator's
--                     saved retention policy for admin_audit too: keep
--                     forever deletes nothing, and a cutoff newer than the
--                     saved maximum age is refused. It returns (deleted,
--                     lost). It
--                     refuses a cutoff inside the 7-day floor
--                     (auditretention.MinimumRetentionDays; one hour of
--                     slack for a scheduler clock ahead of the database
--                     clock) and a grace end
--                     less than one hour before the cutoff
--                     (auditretention.MinExportGrace), so a caller cannot
--                     delete the last week of the trail.
--
-- Every body names its objects with their schema; the fixed search_path
-- keeps a caller's own schema out of the name lookup. EXECUTE is revoked
-- from PUBLIC on every function above and granted to the app role only, so
-- the LLM gateway role and any other role cannot call them.
--
-- THE GRANTS. elitea_runtime.audit_tables_append_only(role) revokes from the
-- app role:
--
--   centry.audit_events                       UPDATE, DELETE, TRUNCATE
--                                             (keeps SELECT and INSERT)
--   elitea_runtime.audit_events_chain,
--   audit_events_chain_heads, audit_events_chain_forms,
--   audit_events_chain_erasures, audit_events_erasure_pending
--                                             INSERT, UPDATE, DELETE, TRUNCATE
--                                             (keeps SELECT: only the owner's
--                                             trigger and functions write them)
--
-- and grants EXECUTE on the functions above. elitea_runtime.grant_app_role
-- becomes a wrapper: the DML grant of 0374 (renamed
-- elitea_runtime.grant_app_role_dml), then audit_tables_append_only. So a
-- later elitea-migrate run, which calls grant_app_role after every run, does
-- not grant the rights again.
--
-- WHAT IS NOT HERE. The app role keeps DML on the retention policy and the
-- export positions (elitea_runtime.retention_policy, audit_export_cursors,
-- audit_export_sinks), which the product writes. A compromised app role can
-- therefore still shorten the saved window (to the 7-day floor) or move an
-- export position, and then call the retention function; it can no longer
-- delete a row newer than the floor, delete a chained row out of order,
-- or change a row. A role for the scheduler alone, with no write on those
-- tables, is what closes that; it is a follow-up. The erasure entry points
-- cannot require that the account is gone (the account delete calls them
-- before it deletes the account row). They null only user_email and
-- entity_name, which the readers resolve from user_id, and every use writes
-- an erasure record that the chain verifier reports.
--
-- Rolling upgrade: a scheduler of the previous release sends its DELETE as
-- the app role, which is now refused. Its pass fails and logs the error;
-- nothing is deleted until the new scheduler runs (the upgrade note says
-- so). A single-role install (no elitea.app_role) gets the functions and no
-- revoke. Idempotent. Tolerates a database without centry.audit_events or
-- the chain of 0206. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

-- ── The chain trigger and the erasure entry points as the owner ────────────

DO $$
DECLARE
    v_fn text;
BEGIN
    FOREACH v_fn IN ARRAY ARRAY[
        'centry.audit_events_chain()',
        'centry.audit_events_erase_person(bigint,text)',
        'centry.audit_events_erase_people(bigint[],text[])',
        'centry.audit_events_finish_erasure(bigint)',
        'centry.audit_events_erase_orphans(integer)'
    ] LOOP
        IF to_regprocedure(v_fn) IS NULL THEN
            RAISE NOTICE '0381: % is absent; nothing to change', v_fn;
            CONTINUE;
        END IF;
        EXECUTE format('ALTER FUNCTION %s SECURITY DEFINER', v_fn);
        EXECUTE format('ALTER FUNCTION %s SET search_path = pg_catalog, pg_temp', v_fn);
        EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', v_fn);
    END LOOP;
    -- The inner helpers: only the functions above call them.
    FOREACH v_fn IN ARRAY ARRAY[
        'elitea_runtime.audit_events_erase_rows(bigint[],text[])',
        'elitea_runtime.audit_events_erase_rows(bigint,text)'
    ] LOOP
        IF to_regprocedure(v_fn) IS NOT NULL THEN
            EXECUTE format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', v_fn);
        END IF;
    END LOOP;
END
$$;

-- ── One batch of the retention sweep ──────────────────────────────────────
--
-- The four statements are the ones of elitea-scheduler's sweeper.go, with
-- its export hold condition written once:
--
--   hold_txid IS NULL                          no export hold
--   (export_txid, id) <= (hold_txid, hold_id)  at or before the slowest sink
--   timestamp < grace_end                      expired past the export grace
--
-- A PL/pgSQL statement is planned when it first runs, so the branch for a
-- table that does not exist (no chain, no loss table) is never planned.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_retention_batch(
    p_cutoff timestamptz, p_batch integer, p_hold_txid bigint, p_hold_id bigint, p_grace_end timestamptz,
    OUT deleted bigint, OUT lost bigint)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    v_chained boolean;
    v_txid    bigint;
    v_id      bigint;
    v_found   boolean := false;
    v_policy  boolean := false;
    v_max     integer;
BEGIN
    deleted := 0;
    lost := 0;
    -- The floor, with one hour of slack: the cutoff comes from the
    -- scheduler's clock, the check from the database's.
    IF p_cutoff IS NULL OR p_cutoff > clock_timestamp() - interval '7 days' + interval '1 hour' THEN
        RAISE EXCEPTION 'audit retention: the cutoff % is inside the 7-day floor', p_cutoff
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF p_batch IS NULL OR p_batch < 1 THEN
        RAISE EXCEPTION 'audit retention: the batch size must be at least 1'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF (p_hold_txid IS NULL) <> (p_hold_id IS NULL) THEN
        RAISE EXCEPTION 'audit retention: the export hold needs both its transaction id and its row id'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF p_grace_end IS NOT NULL AND p_grace_end > p_cutoff - interval '1 hour' THEN
        RAISE EXCEPTION 'audit retention: the export grace end must be at least one hour before the cutoff'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF to_regclass('centry.audit_events') IS NULL THEN
        RETURN;
    END IF;
    -- The administrator's saved retention policy for the admin audit trail
    -- (shared 0195; only a row an administrator saved counts, as in
    -- elitea-scheduler's retentionpolicy reader). Keep forever deletes
    -- nothing; a cutoff newer than the saved maximum age is refused. Without
    -- a saved row the deployment value (AUDIT_RETENTION_DAYS) applies, which
    -- the database cannot see: then only the floor above is enforced here.
    IF to_regclass('elitea_runtime.retention_policy') IS NOT NULL THEN
        SELECT true, rp.max_age_days INTO v_policy, v_max
          FROM elitea_runtime.retention_policy AS rp
         WHERE rp.scope = 'platform' AND rp.data_class = 'admin_audit' AND rp.updated_by IS NOT NULL
         LIMIT 1;
        IF coalesce(v_policy, false) THEN
            IF v_max IS NULL THEN
                RETURN;
            END IF;
            IF p_cutoff > clock_timestamp() - make_interval(days => v_max) + interval '1 hour' THEN
                RAISE EXCEPTION 'audit retention: the cutoff % is inside the saved retention window of % days', p_cutoff, v_max
                    USING ERRCODE = 'invalid_parameter_value';
            END IF;
        END IF;
    END IF;
    -- The export hold is read here, not only taken from the caller: the
    -- slowest enabled sink's position (any sink's before 0305 made sinks
    -- records), as the scheduler reads it. The tighter of the two holds
    -- applies, so a caller that passes no hold, or one past the slowest
    -- sink, still keeps the rows no sink has received.
    IF to_regclass('elitea_runtime.audit_export_cursors') IS NOT NULL THEN
        IF to_regclass('elitea_runtime.audit_export_sinks') IS NOT NULL THEN
            SELECT c.last_txid, c.last_id INTO v_txid, v_id
              FROM elitea_runtime.audit_export_cursors AS c
              JOIN elitea_runtime.audit_export_sinks AS k ON k.id = c.sink_id AND k.enabled
             WHERE c.stream = 'admin_audit'
             ORDER BY c.last_txid, c.last_id
             LIMIT 1;
            v_found := FOUND;
        ELSE
            SELECT c.last_txid, c.last_id INTO v_txid, v_id
              FROM elitea_runtime.audit_export_cursors AS c
             WHERE c.stream = 'admin_audit'
             ORDER BY c.last_txid, c.last_id
             LIMIT 1;
            v_found := FOUND;
        END IF;
        IF v_found AND (p_hold_txid IS NULL OR (v_txid, v_id) < (p_hold_txid, p_hold_id)) THEN
            p_hold_txid := v_txid;
            p_hold_id := v_id;
        END IF;
    END IF;
    -- A grace end bounds a hold; with no hold there is nothing to bound.
    -- Without the loss table the hold stays unbounded, as before.
    IF p_grace_end IS NOT NULL AND (p_hold_txid IS NULL
       OR to_regclass('elitea_runtime.audit_export_expiry_losses') IS NULL) THEN
        p_grace_end := NULL;
    END IF;
    v_chained := to_regclass('elitea_runtime.audit_events_chain_heads') IS NOT NULL;

    IF NOT v_chained AND p_grace_end IS NULL THEN
        WITH doomed AS (
            SELECT e.id
              FROM centry.audit_events AS e
             WHERE e.timestamp < p_cutoff
               AND (p_hold_txid IS NULL OR (e.export_txid, e.id) <= (p_hold_txid, p_hold_id))
             ORDER BY e.timestamp
             LIMIT p_batch
               FOR UPDATE SKIP LOCKED
        )
        DELETE FROM centry.audit_events AS victim
         USING doomed
         WHERE victim.id = doomed.id;
        GET DIAGNOSTICS deleted = ROW_COUNT;
        RETURN;
    END IF;

    IF NOT v_chained THEN
        WITH doomed AS (
            SELECT e.id
              FROM centry.audit_events AS e
             WHERE e.timestamp < p_cutoff
               AND ((e.export_txid, e.id) <= (p_hold_txid, p_hold_id) OR e.timestamp < p_grace_end)
             ORDER BY e.timestamp
             LIMIT p_batch
               FOR UPDATE SKIP LOCKED
        ), gone AS (
            DELETE FROM centry.audit_events AS victim
             USING doomed
             WHERE victim.id = doomed.id
            RETURNING victim.id, victim.export_txid, victim.timestamp
        ), losses AS (
            INSERT INTO elitea_runtime.audit_export_expiry_losses (stream, sink_id, sink_name, rows, oldest_at, newest_at)
            SELECT 'admin_audit', k.id, k.name, count(*), min(g.timestamp), max(g.timestamp)
              FROM gone AS g
              JOIN elitea_runtime.audit_export_cursors AS c ON c.stream = 'admin_audit'
              JOIN elitea_runtime.audit_export_sinks AS k ON k.id = c.sink_id AND k.enabled
             WHERE (g.export_txid, g.id) > (c.last_txid, c.last_id)
             GROUP BY k.id, k.name
            RETURNING rows
        )
        SELECT (SELECT count(*) FROM gone), (SELECT coalesce(sum(rows), 0) FROM losses)::bigint
          INTO deleted, lost;
        RETURN;
    END IF;

    IF p_grace_end IS NULL THEN
        WITH head AS (
            SELECT h.pruned_seq
              FROM elitea_runtime.audit_events_chain_heads AS h
             WHERE h.partition_key = '0'
               FOR UPDATE
        ), unchained AS (
            SELECT e.id
              FROM centry.audit_events AS e
             WHERE e.timestamp < p_cutoff
               AND (p_hold_txid IS NULL OR (e.export_txid, e.id) <= (p_hold_txid, p_hold_id))
               AND NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_events_chain AS l WHERE l.audit_id = e.id)
             ORDER BY e.timestamp
             LIMIT p_batch
               FOR UPDATE OF e SKIP LOCKED
        ), next_links AS (
            SELECT l.audit_id, l.partition_seq, l.hash,
                   (e.id IS NULL OR (e.timestamp < p_cutoff
                       AND (p_hold_txid IS NULL OR (e.export_txid, e.id) <= (p_hold_txid, p_hold_id)))) AS expired
              FROM elitea_runtime.audit_events_chain AS l
              CROSS JOIN head
              LEFT JOIN centry.audit_events AS e ON e.id = l.audit_id
             WHERE l.partition_key = '0' AND l.partition_seq > head.pruned_seq
             ORDER BY l.partition_seq
             LIMIT GREATEST(p_batch - (SELECT count(*) FROM unchained), 0)
        ), prefix AS (
            SELECT walked.audit_id, walked.partition_seq, walked.hash
              FROM (SELECT n.audit_id, n.partition_seq, n.hash,
                           bool_and(n.expired) OVER (ORDER BY n.partition_seq) AS unbroken
                      FROM next_links AS n) AS walked
             WHERE walked.unbroken
        ), anchor AS (
            UPDATE elitea_runtime.audit_events_chain_heads AS h
               SET pruned_seq = tip.partition_seq, pruned_hash = tip.hash, pruned_at = clock_timestamp()
              FROM (SELECT p.partition_seq, p.hash FROM prefix AS p ORDER BY p.partition_seq DESC LIMIT 1) AS tip
             WHERE h.partition_key = '0' AND tip.partition_seq > h.pruned_seq
            RETURNING 1
        ), links_gone AS (
            DELETE FROM elitea_runtime.audit_events_chain AS l
             USING prefix
             WHERE l.partition_key = '0' AND l.partition_seq = prefix.partition_seq
            RETURNING 1
        ), doomed AS (
            SELECT u.id FROM unchained AS u
            UNION ALL
            SELECT p.audit_id FROM prefix AS p
        )
        DELETE FROM centry.audit_events AS victim
         USING doomed
         WHERE victim.id = doomed.id;
        GET DIAGNOSTICS deleted = ROW_COUNT;
        RETURN;
    END IF;

    WITH head AS (
        SELECT h.pruned_seq
          FROM elitea_runtime.audit_events_chain_heads AS h
         WHERE h.partition_key = '0'
           FOR UPDATE
    ), unchained AS (
        SELECT e.id
          FROM centry.audit_events AS e
         WHERE e.timestamp < p_cutoff
           AND ((e.export_txid, e.id) <= (p_hold_txid, p_hold_id) OR e.timestamp < p_grace_end)
           AND NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_events_chain AS l WHERE l.audit_id = e.id)
         ORDER BY e.timestamp
         LIMIT p_batch
           FOR UPDATE OF e SKIP LOCKED
    ), next_links AS (
        SELECT l.audit_id, l.partition_seq, l.hash,
               (e.id IS NULL OR (e.timestamp < p_cutoff
                   AND ((e.export_txid, e.id) <= (p_hold_txid, p_hold_id) OR e.timestamp < p_grace_end))) AS expired
          FROM elitea_runtime.audit_events_chain AS l
          CROSS JOIN head
          LEFT JOIN centry.audit_events AS e ON e.id = l.audit_id
         WHERE l.partition_key = '0' AND l.partition_seq > head.pruned_seq
         ORDER BY l.partition_seq
         LIMIT GREATEST(p_batch - (SELECT count(*) FROM unchained), 0)
    ), prefix AS (
        SELECT walked.audit_id, walked.partition_seq, walked.hash
          FROM (SELECT n.audit_id, n.partition_seq, n.hash,
                       bool_and(n.expired) OVER (ORDER BY n.partition_seq) AS unbroken
                  FROM next_links AS n) AS walked
         WHERE walked.unbroken
    ), anchor AS (
        UPDATE elitea_runtime.audit_events_chain_heads AS h
           SET pruned_seq = tip.partition_seq, pruned_hash = tip.hash, pruned_at = clock_timestamp()
          FROM (SELECT p.partition_seq, p.hash FROM prefix AS p ORDER BY p.partition_seq DESC LIMIT 1) AS tip
         WHERE h.partition_key = '0' AND tip.partition_seq > h.pruned_seq
        RETURNING 1
    ), links_gone AS (
        DELETE FROM elitea_runtime.audit_events_chain AS l
         USING prefix
         WHERE l.partition_key = '0' AND l.partition_seq = prefix.partition_seq
        RETURNING 1
    ), doomed AS (
        SELECT u.id FROM unchained AS u
        UNION ALL
        SELECT p.audit_id FROM prefix AS p
    ), gone AS (
        DELETE FROM centry.audit_events AS victim
         USING doomed
         WHERE victim.id = doomed.id
        RETURNING victim.id, victim.export_txid, victim.timestamp
    ), losses AS (
        INSERT INTO elitea_runtime.audit_export_expiry_losses (stream, sink_id, sink_name, rows, oldest_at, newest_at)
        SELECT 'admin_audit', k.id, k.name, count(*), min(g.timestamp), max(g.timestamp)
          FROM gone AS g
          JOIN elitea_runtime.audit_export_cursors AS c ON c.stream = 'admin_audit'
          JOIN elitea_runtime.audit_export_sinks AS k ON k.id = c.sink_id AND k.enabled
         WHERE (g.export_txid, g.id) > (c.last_txid, c.last_id)
         GROUP BY k.id, k.name
        RETURNING rows
    )
    SELECT (SELECT count(*) FROM gone), (SELECT coalesce(sum(rows), 0) FROM losses)::bigint
      INTO deleted, lost;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_events_retention_batch(timestamptz, integer, bigint, bigint, timestamptz) IS
    'Issue 3486: one batch of the audit retention sweep as the owner (expired rows, the chain as a prefix with the prune anchor, the export hold and the expiry losses). Refuses a cutoff inside the 7-day floor.';

REVOKE ALL ON FUNCTION elitea_runtime.audit_events_retention_batch(timestamptz, integer, bigint, bigint, timestamptz) FROM PUBLIC;

-- ── The grants ─────────────────────────────────────────────────────────────

CREATE OR REPLACE FUNCTION elitea_runtime.audit_tables_append_only(p_role text)
RETURNS integer
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog
AS $fn$
DECLARE
    v_table   text;
    v_fn      text;
    v_changed integer := 0;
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
        'elitea_runtime.audit_events_erasure_pending'
    ] LOOP
        CONTINUE WHEN to_regclass(v_table) IS NULL;
        EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON TABLE %s FROM %I', v_table, p_role);
        v_changed := v_changed + 1;
    END LOOP;
    FOREACH v_fn IN ARRAY ARRAY[
        'centry.audit_events_erase_person(bigint,text)',
        'centry.audit_events_erase_people(bigint[],text[])',
        'centry.audit_events_finish_erasure(bigint)',
        'centry.audit_events_erase_orphans(integer)',
        'elitea_runtime.audit_events_retention_batch(timestamptz,integer,bigint,bigint,timestamptz)'
    ] LOOP
        CONTINUE WHEN to_regprocedure(v_fn) IS NULL;
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO %I', v_fn, p_role);
        v_changed := v_changed + 1;
    END LOOP;
    RETURN v_changed;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.audit_tables_append_only(text) IS
    'Issue 3486: takes UPDATE, DELETE and TRUNCATE on centry.audit_events, and every write on the chain side tables, from the app role, and grants it EXECUTE on the retention and erasure functions. Idempotent; a no-op for the owner itself.';

REVOKE ALL ON FUNCTION elitea_runtime.audit_tables_append_only(text) FROM PUBLIC;

-- grant_app_role of 0374 keeps its body under a new name, and grant_app_role
-- calls it and then audit_tables_append_only, so no later run grants the
-- audit writes again. The rename is skipped when it was already done.
DO $$
BEGIN
    IF to_regprocedure('elitea_runtime.grant_app_role_dml(text)') IS NULL
       AND to_regprocedure('elitea_runtime.grant_app_role(text)') IS NOT NULL THEN
        ALTER FUNCTION elitea_runtime.grant_app_role(text) RENAME TO grant_app_role_dml;
    END IF;
END
$$;

CREATE OR REPLACE FUNCTION elitea_runtime.grant_app_role(p_role text)
RETURNS integer
LANGUAGE plpgsql
SECURITY INVOKER
SET search_path = pg_catalog
AS $fn$
DECLARE
    v_granted integer;
BEGIN
    v_granted := elitea_runtime.grant_app_role_dml(p_role);
    IF p_role <> current_user THEN
        PERFORM elitea_runtime.audit_tables_append_only(p_role);
    END IF;
    RETURN v_granted;
END
$fn$;

COMMENT ON FUNCTION elitea_runtime.grant_app_role(text) IS
    'Issues 2965 and 3486: the DML grant of grant_app_role_dml (shared 0374), then audit_tables_append_only. Idempotent; a no-op for the owner itself.';

REVOKE ALL ON FUNCTION elitea_runtime.grant_app_role(text) FROM PUBLIC;

DO $$
BEGIN
    -- The ledgered runner always applies 0374 first; a test schema built
    -- from a hand-picked list may lack it.
    IF to_regprocedure('elitea_runtime.grant_app_role_dml(text)') IS NOT NULL THEN
        REVOKE ALL ON FUNCTION elitea_runtime.grant_app_role_dml(text) FROM PUBLIC;
    END IF;
END
$$;

DO $$
DECLARE
    v_role text := nullif(btrim(coalesce(current_setting('elitea.app_role', true), '')), '');
BEGIN
    IF v_role IS NULL THEN
        RAISE NOTICE '0381: elitea.app_role is not set; one role for everything, no revoke';
        RETURN;
    END IF;
    PERFORM elitea_runtime.grant_app_role(v_role);
END
$$;
