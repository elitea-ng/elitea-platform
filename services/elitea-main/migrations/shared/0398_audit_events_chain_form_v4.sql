-- 0398_audit_events_chain_form_v4.sql — centry.audit_events records that an
-- agent made a step and through which client, plan and approval, and the
-- chain hashes the new columns (ADR-0064 section 5 "Audit", story F.3, issue
-- 3806).
--
-- The canonical form is v3 (shared 0336). The append-only trigger refuses to
-- change a field a row's form hashes, so the new columns need a form of their
-- own, recorded the way v2 (0276) and v3 (0336) were, and every link already
-- written keeps verifying exactly as it did:
--
--   centry.audit_events.via, mcp_client, tool, plan_id, approval_id,
--   critical_apply, conversation_id, turn_id
--                     eight new nullable columns, NULL on every row written
--                     before this file and on every row no agentic step
--                     made. via is mcp (an external client) or assistant;
--                     critical_apply is client or console. No secret value
--                     is ever a column: tool is a tool name, the ids are
--                     opaque references, mcp_client is the client's
--                     registered name.
--   centry.audit_event_canonical_v4(row, partition_key, partition_seq)
--                     the tag elitea.audit_events.v4, then v3's columns in
--                     v3's order, then the eight new ones in the order above.
--   centry.audit_event_canonical(row, partition_key, partition_seq)
--                     the dispatcher of 0336 with one more branch: the newest
--                     form whose from_seq is at or below the position. The
--                     append-only trigger already compares the form of the
--                     row's own position.
--   elitea_runtime.audit_events_chain_forms
--                     one more row: form 4 of partition '0' from the head's
--                     last_seq + 1 (one later when an earlier form starts
--                     there and has hashed no row yet), with the head row
--                     locked, so the cut-over is exactly one position (0276
--                     says why).
--
-- Rolling upgrade: an older binary does not write the columns; its rows are
-- hashed in v4 with the eight values NULL, which verifies. No data is
-- written apart from the forms row. Adding nullable columns does not rewrite
-- the table; the lock is taken first and briefly (before the head row, as in
-- 0336: an insert holds its table lock while it waits for the head).
--
-- Cached plans. As in 0336, PostgreSQL keeps the plans of SQL and PL/pgSQL
-- routines per session; the row type of the table changes here, so every
-- routine that takes it, every trigger function of the table and every
-- routine whose body names it is refreshed with a no-op ALTER. One this role
-- does not own is named in a WARNING and skipped, never fatal.
--
-- Idempotent. Tolerates a database without centry.audit_events, and one
-- without the chain forms of 0276 (then only the columns). No BEGIN/COMMIT:
-- the ledgered runner wraps the file.

DO $$
BEGIN
IF to_regclass('centry.audit_events') IS NULL THEN
    RAISE NOTICE '0398: centry.audit_events absent, no chain form v4';
    RETURN;
END IF;
LOCK TABLE centry.audit_events IN ACCESS EXCLUSIVE MODE;

ALTER TABLE centry.audit_events
    ADD COLUMN IF NOT EXISTS via             varchar(16),
    ADD COLUMN IF NOT EXISTS mcp_client      varchar(128),
    ADD COLUMN IF NOT EXISTS tool            varchar(128),
    ADD COLUMN IF NOT EXISTS plan_id         varchar(64),
    ADD COLUMN IF NOT EXISTS approval_id     varchar(64),
    ADD COLUMN IF NOT EXISTS critical_apply  varchar(16),
    ADD COLUMN IF NOT EXISTS conversation_id varchar(128),
    ADD COLUMN IF NOT EXISTS turn_id         varchar(128);

-- NOT VALID: no existing row holds a value in the new columns, so the
-- full-table scan that validating a CHECK needs (under the lock above) is
-- skipped; every new row is still checked.
IF NOT EXISTS (SELECT 1 FROM pg_constraint
                WHERE conrelid = 'centry.audit_events'::regclass AND conname = 'audit_events_via_check') THEN
    ALTER TABLE centry.audit_events
        ADD CONSTRAINT audit_events_via_check CHECK (via IS NULL OR via IN ('mcp', 'assistant')) NOT VALID;
END IF;
IF NOT EXISTS (SELECT 1 FROM pg_constraint
                WHERE conrelid = 'centry.audit_events'::regclass AND conname = 'audit_events_critical_apply_check') THEN
    ALTER TABLE centry.audit_events
        ADD CONSTRAINT audit_events_critical_apply_check CHECK (critical_apply IS NULL OR critical_apply IN ('client', 'console')) NOT VALID;
END IF;

COMMENT ON COLUMN centry.audit_events.via IS
    'ADR-0064 F.3: mcp (an external client) or assistant, on every row an agent made, also a console apply of an agent plan. In the v4 chain form.';
COMMENT ON COLUMN centry.audit_events.mcp_client IS
    'ADR-0064 F.3: the registered name of the MCP client of the step. In the v4 chain form.';
COMMENT ON COLUMN centry.audit_events.tool IS
    'ADR-0064 F.3: the admin tool of the step. In the v4 chain form.';
COMMENT ON COLUMN centry.audit_events.plan_id IS
    'ADR-0064 F.3: the plan the step belongs to. In the v4 chain form.';
COMMENT ON COLUMN centry.audit_events.approval_id IS
    'ADR-0064 F.3: the approval an apply consumed. In the v4 chain form.';
COMMENT ON COLUMN centry.audit_events.critical_apply IS
    'ADR-0064 F.3: client or console, where a critical plan was applied. In the v4 chain form.';
COMMENT ON COLUMN centry.audit_events.conversation_id IS
    'ADR-0064 F.3: the assistant conversation of the step. In the v4 chain form.';
COMMENT ON COLUMN centry.audit_events.turn_id IS
    'ADR-0064 F.3: the assistant turn of the step. In the v4 chain form.';

DECLARE
    f record;
BEGIN
    FOR f IN
        SELECT p.oid::regprocedure AS signature, p.prokind, p.procost, p.prosecdef
          FROM pg_proc p
          JOIN pg_namespace n ON n.oid = p.pronamespace
         WHERE p.prokind IN ('f', 'p')
           AND n.nspname NOT IN ('pg_catalog', 'information_schema')
           AND NOT EXISTS (SELECT 1 FROM pg_depend d
                            WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
           AND pg_has_role(current_user, p.proowner, 'USAGE')
           AND ('centry.audit_events'::regtype = ANY (p.proargtypes::oid[])
                OR p.oid IN (SELECT t.tgfoid FROM pg_trigger t
                              WHERE t.tgrelid = 'centry.audit_events'::regclass AND NOT t.tgisinternal)
                OR (p.prolang IN (SELECT l.oid FROM pg_language l WHERE l.lanname IN ('sql', 'plpgsql'))
                    AND p.prosrc LIKE '%audit_events%'))
    LOOP
        BEGIN
            IF f.prokind = 'p' THEN
                EXECUTE format('ALTER PROCEDURE %s %s', f.signature,
                               CASE WHEN f.prosecdef THEN 'SECURITY DEFINER' ELSE 'SECURITY INVOKER' END);
            ELSE
                EXECUTE format('ALTER FUNCTION %s COST %s', f.signature, f.procost);
            END IF;
        EXCEPTION WHEN insufficient_privilege OR wrong_object_type OR feature_not_supported THEN
            RAISE WARNING '0398: could not refresh the cached plans of %: %; sessions that used it before this upgrade should reconnect',
                f.signature, SQLERRM;
        END;
    END LOOP;
END;

IF to_regclass('elitea_runtime.audit_events_chain_forms') IS NULL THEN
    RAISE NOTICE '0398: no audit chain forms (shared 0276), no chain form v4';
    RETURN;
END IF;

-- The cut-over, under the head lock every chained insert takes. from_seq is
-- the first position after the head AND after every earlier cut-over of the
-- partition (UNIQUE (partition_key, from_seq)). A re-run finds form 4
-- recorded and changes nothing.
INSERT INTO elitea_runtime.audit_events_chain_heads (partition_key)
VALUES ('0')
ON CONFLICT (partition_key) DO NOTHING;
PERFORM 1 FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0' FOR UPDATE;
INSERT INTO elitea_runtime.audit_events_chain_forms (partition_key, form_version, from_seq)
SELECT '0', 4, greatest(h.last_seq, coalesce(
           (SELECT max(f.from_seq) FROM elitea_runtime.audit_events_chain_forms f WHERE f.partition_key = '0'), 0)) + 1
  FROM elitea_runtime.audit_events_chain_heads h
 WHERE h.partition_key = '0'
ON CONFLICT (partition_key, form_version) DO NOTHING;

CREATE OR REPLACE FUNCTION centry.audit_event_canonical_v4(e centry.audit_events, partition_key text, partition_seq bigint)
RETURNS text
LANGUAGE sql
STABLE
SET extra_float_digits = 1
AS $fn$
    SELECT json_build_array(
        'elitea.audit_events.v4',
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
        e.turn_id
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
END
$$;
