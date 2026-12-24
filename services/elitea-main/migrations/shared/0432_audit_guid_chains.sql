-- 0432_audit_guid_chains.sql — the storage of the audit chains that start at
-- the switch to GUIDs (ADR-0068 decision 10, story 20, issue 4480).
--
-- NUMBER. 0432 is the next free number on the branch of the switch. The branch
-- of the switch is merged after the others: renumber this file to the next free
-- number at the merge (nothing else names it, but the order of the files is the
-- order of the changes).
--
-- Old evidence is not changed. A new chain has a new partition name, the GUID of
-- its project in the lower-case hyphenated form; the platform partition is the
-- nil GUID. What this file adds:
--
--   partition_key     of the chain heads, links and forms of centry.audit_events
--                     and of the heads, outbox and store of the security audit
--                     also accept a GUID. The old CHECK is replaced by one that
--                     is NOT VALID: no stored row is scanned (each satisfies the
--                     old form, which the new one contains), every new row is
--                     checked.
--   closed_to         on the head of an old chain (audit_events_chain_heads,
--                     security_audit_heads): the partition that goes on where
--                     this one stopped. NULL until the switch closes the chain.
--                     The audit_events trigger writes to the partition that '0'
--                     is closed to; the appender of the security audit moves a write
--                     to a closed partition to its closed_to chain, and refuses
--                     it when closed_to is the nil GUID of a deleted project.
--   project_guid      on centry.audit_events: the GUID of the project of a row
--                     written after the switch. project_id keeps the old number
--                     of the old rows, hashed as before.
--   entity_guid      on centry.audit_events: the GUID of the entity of a row
--                     written after the switch (a project, agent, version,
--                     toolkit, skill or chat; entity_type tells which).
--                     entity_id keeps the number of the old rows and of the
--                     entities that keep a number (a user, a listing), hashed
--                     as before.
--   canonical form v5 of centry.audit_events: v4 and the GUID of the project and
--                     the GUID of the entity at the end. The form of the nil partition is v5 from its
--                     first row (elitea_runtime.audit_events_chain_forms).
--   retention batch   prunes the partition that '0' is closed to once '0' has
--                     been pruned to its end, with the same rules.
--   legal_holds       project_guid and agent_guid beside the numbers, and a scope
--                     key that accepts either form. The readers of the holds
--                     match by the GUID or by the number (a number still holds
--                     the old evidence, which carries numbers).
--   security_signal_chain_closures
--                     one row for each ledger partition at the switch: what
--                     the partition was called, the GUID of its project, the
--                     SHA-256 of the file of old numbers and the position of the
--                     chain then. A record, not a stop. Append-only.
--
-- LOCKS. centry.audit_events gets a nullable column without a default (the
-- catalog only) and a partial index that holds no row yet. The heads are tiny.
-- lock_timeout bounds each wait and the runner repeats a run that hit it.
--
-- IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    t       text;
    c       record;
    guid_re constant text := '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}';
BEGIN
    FOREACH t IN ARRAY ARRAY[
        'elitea_runtime.audit_events_chain_heads',
        'elitea_runtime.audit_events_chain',
        'elitea_runtime.audit_events_chain_forms',
        'elitea_runtime.security_audit_heads',
        'elitea_runtime.security_audit_outbox',
        'elitea_identity.security_audit_events'
    ] LOOP
        IF to_regclass(t) IS NULL THEN
            CONTINUE;
        END IF;
        FOR c IN
            SELECT con.conname
              FROM pg_constraint con
             WHERE con.conrelid = t::regclass AND con.contype = 'c'
               AND pg_get_constraintdef(con.oid) LIKE '%partition_key%'
               AND pg_get_constraintdef(con.oid) LIKE '%{0,18}%'
               AND pg_get_constraintdef(con.oid) NOT LIKE '%[0-9a-f]{8}%'
        LOOP
            EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I', t, c.conname);
            EXECUTE format('ALTER TABLE %s ADD CONSTRAINT %I CHECK (partition_key ~ %L) NOT VALID',
                           t, c.conname, '^(0|[1-9][0-9]{0,18}|' || guid_re || ')$');
        END LOOP;
    END LOOP;

    IF to_regclass('elitea_runtime.audit_events_chain_heads') IS NOT NULL THEN
        ALTER TABLE elitea_runtime.audit_events_chain_heads ADD COLUMN IF NOT EXISTS closed_to text;
        IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'audit_events_chain_heads_closed_to_check'
                          AND conrelid = 'elitea_runtime.audit_events_chain_heads'::regclass) THEN
            EXECUTE format('ALTER TABLE elitea_runtime.audit_events_chain_heads ADD CONSTRAINT audit_events_chain_heads_closed_to_check CHECK (closed_to IS NULL OR closed_to ~ %L)', '^' || guid_re || '$');
        END IF;
        COMMENT ON COLUMN elitea_runtime.audit_events_chain_heads.closed_to IS
            'ADR-0068: set once by the switch. The partition that goes on where this chain stopped. Rows are written to it from then on.';
    END IF;
    IF to_regclass('elitea_runtime.security_audit_heads') IS NOT NULL THEN
        ALTER TABLE elitea_runtime.security_audit_heads ADD COLUMN IF NOT EXISTS closed_to text;
        IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'security_audit_heads_closed_to_check'
                          AND conrelid = 'elitea_runtime.security_audit_heads'::regclass) THEN
            EXECUTE format('ALTER TABLE elitea_runtime.security_audit_heads ADD CONSTRAINT security_audit_heads_closed_to_check CHECK (closed_to IS NULL OR closed_to ~ %L)', '^' || guid_re || '$');
        END IF;
        COMMENT ON COLUMN elitea_runtime.security_audit_heads.closed_to IS
            'ADR-0068: set once by the switch, after the closing event. The appender moves a write to its closed_to chain; for a deleted project (nil GUID) it refuses.';
    END IF;
END
$$;

DO $$
BEGIN
IF to_regclass('centry.audit_events') IS NULL THEN
    RAISE NOTICE '0432: centry.audit_events absent, no GUID chain';
    RETURN;
END IF;
LOCK TABLE centry.audit_events IN ACCESS EXCLUSIVE MODE;

ALTER TABLE centry.audit_events ADD COLUMN IF NOT EXISTS project_guid uuid;
COMMENT ON COLUMN centry.audit_events.project_guid IS
    'ADR-0068: the GUID of the project of a row written after the switch. Rows before it have the old number in project_id and no GUID. In the v5 chain form.';
CREATE INDEX IF NOT EXISTS audit_events_project_guid_ix
    ON centry.audit_events (project_guid, timestamp DESC, id DESC) WHERE project_guid IS NOT NULL;

ALTER TABLE centry.audit_events ADD COLUMN IF NOT EXISTS entity_guid uuid;
COMMENT ON COLUMN centry.audit_events.entity_guid IS
    'ADR-0068: the GUID of the entity of a row written after the switch; entity_type tells its kind. Rows before it have the old number in entity_id and no GUID; so has an entity that keeps a number. Hashed by the v5 chain form only; an older form does not cover it.';
CREATE INDEX IF NOT EXISTS audit_events_entity_guid_ix
    ON centry.audit_events (entity_guid, timestamp DESC, id DESC) WHERE entity_guid IS NOT NULL;

CREATE OR REPLACE FUNCTION centry.audit_event_canonical_v5(e centry.audit_events, partition_key text, partition_seq bigint)
RETURNS text
LANGUAGE sql
STABLE
SET extra_float_digits = 1
AS $fn$
    SELECT json_build_array(
        'elitea.audit_events.v5',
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
        e.entity_guid::text
    )::text
$fn$;

CREATE OR REPLACE FUNCTION centry.audit_event_canonical(e centry.audit_events, partition_key text, partition_seq bigint)
RETURNS text
LANGUAGE sql
STABLE
SET extra_float_digits = 1
AS $fn$
    SELECT CASE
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
$fn$;

IF to_regclass('elitea_runtime.audit_events_chain_forms') IS NOT NULL THEN
    -- The nil partition is the platform chain after the switch: form v5 from its
    -- first position. The table is append-only, and a re-run finds the row.
    INSERT INTO elitea_runtime.audit_events_chain_forms (partition_key, form_version, from_seq)
    VALUES ('00000000-0000-0000-0000-000000000000', 5, 1)
    ON CONFLICT (partition_key, form_version) DO NOTHING;
END IF;

-- The chain trigger of 0206, with the partition it writes to read from the head
-- of '0': the partition that '0' is closed to, once there is one. SECURITY
-- DEFINER as 0381 made it (CREATE OR REPLACE keeps the grants, not these two).
CREATE OR REPLACE FUNCTION centry.audit_events_chain()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
    part      text := '0';
    closed    text;
    head_seq  bigint;
    head_hash bytea;
    link_hash bytea;
BEGIN
    INSERT INTO elitea_runtime.audit_events_chain_heads AS head (partition_key)
    VALUES ('0')
    ON CONFLICT (partition_key) DO UPDATE SET partition_key = head.partition_key
    RETURNING head.last_seq, head.last_hash, head.closed_to INTO head_seq, head_hash, closed;
    IF closed IS NOT NULL THEN
        part := closed;
        INSERT INTO elitea_runtime.audit_events_chain_heads AS head (partition_key)
        VALUES (part)
        ON CONFLICT (partition_key) DO UPDATE SET partition_key = head.partition_key
        RETURNING head.last_seq, head.last_hash INTO head_seq, head_hash;
    END IF;

    link_hash := sha256(head_hash || convert_to(centry.audit_event_canonical(NEW, part, head_seq + 1), 'UTF8'));
    INSERT INTO elitea_runtime.audit_events_chain (audit_id, partition_key, partition_seq, prev_hash, hash)
    VALUES (NEW.id, part, head_seq + 1, head_hash, link_hash);
    UPDATE elitea_runtime.audit_events_chain_heads
       SET last_seq = head_seq + 1, last_hash = link_hash, updated_at = clock_timestamp()
     WHERE partition_key = part;
    RETURN NULL;
END
$fn$;
END
$$;

-- ── The retention batch, over the partition that is pruned now ─────────────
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
    v_part    text := '0';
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
    -- ADR-0068: after the switch the chain goes on in a new partition (closed_to
    -- of the old head). The old partition is pruned first, because every row of
    -- it is older; the new one from the day the old one is pruned to its end.
    IF v_chained THEN
        SELECT h.closed_to INTO v_part
          FROM elitea_runtime.audit_events_chain_heads AS h
         WHERE h.partition_key = '0' AND h.closed_to IS NOT NULL AND h.pruned_seq >= h.last_seq;
        v_part := coalesce(v_part, '0');
    END IF;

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
             WHERE h.partition_key = v_part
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
             WHERE l.partition_key = v_part AND l.partition_seq > head.pruned_seq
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
             WHERE h.partition_key = v_part AND tip.partition_seq > h.pruned_seq
            RETURNING 1
        ), links_gone AS (
            DELETE FROM elitea_runtime.audit_events_chain AS l
             USING prefix
             WHERE l.partition_key = v_part AND l.partition_seq = prefix.partition_seq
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
         WHERE h.partition_key = v_part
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
         WHERE l.partition_key = v_part AND l.partition_seq > head.pruned_seq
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
         WHERE h.partition_key = v_part AND tip.partition_seq > h.pruned_seq
        RETURNING 1
    ), links_gone AS (
        DELETE FROM elitea_runtime.audit_events_chain AS l
         USING prefix
         WHERE l.partition_key = v_part AND l.partition_seq = prefix.partition_seq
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
    'Issue 3486: one batch of the audit retention sweep as the owner (expired rows, the chain as a prefix with the prune anchor, the export hold and the expiry losses). Refuses a cutoff inside the 7-day floor. ADR-0068: prunes the partition that the old one is closed to once the old one is pruned to its end.';

-- ── Legal holds: the GUIDs beside the numbers ──────────────────────────────

DO $$
BEGIN
IF to_regclass('elitea_runtime.legal_holds') IS NULL THEN
    RETURN;
END IF;
ALTER TABLE elitea_runtime.legal_holds ADD COLUMN IF NOT EXISTS project_guid uuid;
ALTER TABLE elitea_runtime.legal_holds ADD COLUMN IF NOT EXISTS agent_guid uuid;
COMMENT ON COLUMN elitea_runtime.legal_holds.project_guid IS
    'ADR-0068: the GUID of the project of the hold. project_id keeps the old number, as evidence, and is what holds old audit rows.';
COMMENT ON COLUMN elitea_runtime.legal_holds.agent_guid IS
    'ADR-0068: the GUID of the agent of the hold. agent_id keeps the old number, as evidence.';
ALTER TABLE elitea_runtime.legal_holds DROP CONSTRAINT IF EXISTS legal_holds_scope_key;
ALTER TABLE elitea_runtime.legal_holds ADD CONSTRAINT legal_holds_scope_key CHECK (
    (scope = 'project' AND (project_id IS NOT NULL OR project_guid IS NOT NULL)
        AND agent_id IS NULL AND agent_guid IS NULL AND user_id IS NULL)
    OR (scope = 'agent' AND (project_id IS NOT NULL OR project_guid IS NOT NULL)
        AND (agent_id IS NOT NULL OR agent_guid IS NOT NULL) AND user_id IS NULL)
    OR (scope = 'user' AND user_id IS NOT NULL AND project_id IS NULL AND agent_id IS NULL
        AND project_guid IS NULL AND agent_guid IS NULL));
CREATE INDEX IF NOT EXISTS legal_holds_active_guid_ix
    ON elitea_runtime.legal_holds (scope, project_guid, agent_guid) WHERE released_at IS NULL AND project_guid IS NOT NULL;
END
$$;

-- ── The ledger of security signals: the position at the switch ─────────────────

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_chain_closures (
    partition      text        PRIMARY KEY CHECK (partition ~ '^(0|[1-9][0-9]{0,18})$'),
    project_guid   uuid,
    mapping_sha256 text        NOT NULL CHECK (mapping_sha256 = 'none' OR mapping_sha256 ~ '^[0-9a-f]{64}$'),
    last_epoch     bigint      NOT NULL CHECK (last_epoch >= 1),
    last_seq       bigint      NOT NULL CHECK (last_seq >= 0),
    last_hash      bytea       NOT NULL CHECK (octet_length(last_hash) = 32),
    closed_at      timestamptz NOT NULL DEFAULT clock_timestamp()
);
COMMENT ON TABLE elitea_runtime.security_signal_chain_closures IS
    'ADR-0068: one row for each ledger partition at the switch: its name (the old project number), the GUID the number became, and the position and hash of the chain at the switch. It is a record, not a stop: the ledger goes on under the old numbers until its writer moves to GUIDs (#4475). Written once by elitea-migrate. The signed epoch links of the ledger are not written by the switch (it holds no signing key).';

CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_chain_closures_frozen()
RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
    RAISE EXCEPTION 'security signal chain closures are written once by the switch'
        USING ERRCODE = 'integrity_constraint_violation';
END
$fn$;
DROP TRIGGER IF EXISTS security_signal_chain_closures_frozen ON elitea_runtime.security_signal_chain_closures;
CREATE TRIGGER security_signal_chain_closures_frozen
    BEFORE UPDATE OR DELETE ON elitea_runtime.security_signal_chain_closures
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.security_signal_chain_closures_frozen();
DROP TRIGGER IF EXISTS security_signal_chain_closures_no_truncate ON elitea_runtime.security_signal_chain_closures;
CREATE TRIGGER security_signal_chain_closures_no_truncate
    BEFORE TRUNCATE ON elitea_runtime.security_signal_chain_closures
    FOR EACH STATEMENT EXECUTE FUNCTION elitea_runtime.security_signal_chain_closures_frozen();
