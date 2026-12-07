-- 0331_audit_events_chain_form_v3.sql — centry.audit_events stops hashing the
-- email, gets 64-bit ids and an actor label (ADR-0058 section 7 "Redaction,
-- personal data and what never leaves", story E11.1b, issue 2709).
--
-- The chain's canonical forms v1 (shared 0206) and v2 (shared 0276) hash
-- user_email, and the append-only trigger refuses to change a field a row's
-- form hashes, so the email of a chained row can never be blanked. This file
-- records form v3, which leaves it out, for every row chained from now on,
-- and leaves every link already written verifying exactly as it did:
--
--   elitea_runtime.audit_events_chain_forms
--                     one more row: form 3 of partition '0' from the head's
--                     last_seq + 1 (one later when form 2 starts there and
--                     has hashed no row yet), with the head row locked, so
--                     the cut-over is exactly one position (0276 says why).
--   centry.audit_events.actor_label
--                     new, nullable varchar(256): the label of a caller that
--                     is not a user (a SCIM client, "scim:<client name>").
--                     The writers put it here; until now it went into
--                     user_email. The Audit Trail reads it as the actor of a
--                     row with no user id, and user_email for older rows.
--   centry.audit_events.id, entity_id and the id sequence
--                     widened to bigint (owner decision, ADR-0058 section 7:
--                     the second rewrite of a chained table is the expensive
--                     part, so it happens in this one). json_build_array
--                     renders a bigint exactly as the integer it was, so the
--                     v1 and v2 texts of existing rows do not change.
--   centry.audit_event_canonical_v3(row, partition_key, partition_seq)
--                     the tag elitea.audit_events.v3, then v2's columns in
--                     v2's order WITHOUT user_email and without the seven
--                     columns no writer fills (tool_name, model_name,
--                     input_tokens, output_tokens, llm_cost, token_source,
--                     cost_source), then actor_label. Changing user_email (or
--                     a dead column) of a v3 row changes nothing its hash
--                     covers: the append-only trigger lets it through and the
--                     chain still verifies. A v1 or v2 row's email stays
--                     guarded (erasure of those rows is E11.1c, issue 2710).
--   centry.audit_event_canonical(row, partition_key, partition_seq)
--                     the dispatcher of 0276 with one more branch: the
--                     newest form whose from_seq is at or below the position.
--                     The append-only trigger of 0276 already compares the
--                     form of the row's own position.
--
-- Locking. ALTER COLUMN ... TYPE bigint rewrites centry.audit_events and its
-- indexes under ACCESS EXCLUSIVE: audit inserts and the Audit Trail wait for
-- the rewrite. The table holds the admin_audit retention window (7 to 365
-- days) of admin and security requests, single-digit rows per second (0206):
-- about 100 bytes a row, so a million rows is a rewrite of about 100 MB plus
-- the indexes, seconds on ordinary storage. The upgrade note states it. The
-- table lock is taken FIRST, before the head row: an insert holds its table
-- lock while it waits for the head, so the reverse order could deadlock with
-- one. The ledgered runner is transactional, so nothing here is CONCURRENTLY.
--
-- Rolling upgrade: an older binary may still write user_email after the
-- cut-over. Its rows are hashed in v3, so that email is not covered and can
-- be nulled freely. No data is written apart from the forms row. Idempotent
-- (a second run keeps the recorded cut-over and changes no type twice).
-- Tolerates a database without centry.audit_events, and one without the
-- chain forms of 0276 (then only the column and the widening). No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

DO $$
DECLARE
    id_seq text;
BEGIN
IF to_regclass('centry.audit_events') IS NULL THEN
    RAISE NOTICE '0331: centry.audit_events absent, no chain form v3';
    RETURN;
END IF;
LOCK TABLE centry.audit_events IN ACCESS EXCLUSIVE MODE;

ALTER TABLE centry.audit_events
    ADD COLUMN IF NOT EXISTS actor_label varchar(256);
COMMENT ON COLUMN centry.audit_events.actor_label IS
    'ADR-0058 E11.1b: the label of a caller that is not a user (scim:<client name>); in the v3 chain form. user_email is no longer written.';
COMMENT ON COLUMN centry.audit_events.user_email IS
    'Written by releases before ADR-0058 E11.1b only. Hashed in chain forms v1 and v2, not in v3. Readers take the account''s current email.';

IF (SELECT data_type FROM information_schema.columns
     WHERE table_schema = 'centry' AND table_name = 'audit_events' AND column_name = 'id') <> 'bigint' THEN
    ALTER TABLE centry.audit_events ALTER COLUMN id TYPE bigint;
END IF;
IF (SELECT data_type FROM information_schema.columns
     WHERE table_schema = 'centry' AND table_name = 'audit_events' AND column_name = 'entity_id') <> 'bigint' THEN
    ALTER TABLE centry.audit_events ALTER COLUMN entity_id TYPE bigint;
END IF;
id_seq := pg_get_serial_sequence('centry.audit_events', 'id');
IF id_seq IS NOT NULL THEN
    -- The bounds of a sequence at its old type's limits follow the new type.
    EXECUTE format('ALTER SEQUENCE %s AS bigint', id_seq);
END IF;

-- Cached plans. PostgreSQL 18 keeps the plans of SQL functions for the
-- session, and a PL/pgSQL function its statement plans; neither is
-- invalidated by the column type change above. A connection that ran the
-- chain trigger or a canonical form before this file would then fail every
-- later audit insert ("type of parameter ... does not match that when
-- preparing the plan") and every verification ("attribute 1 has wrong
-- type"), until it reconnects. A no-op ALTER (a function's own COST, a
-- procedure's own SECURITY) updates the pg_proc row, which invalidates the
-- routine in every session. Touched: every function or procedure that
-- takes the row type, every user trigger function of the table, and every
-- SQL or PL/pgSQL routine whose body names the table, in any schema except
-- the system ones and extension members, that this role owns. A routine it
-- cannot alter is named in a WARNING and skipped, never fatal: the
-- migration must not fail over a helper someone else owns. The table has no
-- views, rules or partitions in this schema history. Client-side prepared
-- statements are not covered by this (the upgrade note says so).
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
            RAISE WARNING '0331: could not refresh the cached plans of %: %; sessions that used it before this upgrade should reconnect',
                f.signature, SQLERRM;
        END;
    END LOOP;
END;

-- The ledgered runner always applies 0206 and 0276 first. A test schema
-- built from a hand-picked list may lack them: the column and the widening
-- above are applied, and there is no chain to give a form.
IF to_regclass('elitea_runtime.audit_events_chain_forms') IS NULL THEN
    RAISE NOTICE '0331: no audit chain forms (shared 0276), no chain form v3';
    RETURN;
END IF;

-- The cut-over, under the head lock every chained insert takes.
INSERT INTO elitea_runtime.audit_events_chain_heads (partition_key)
VALUES ('0')
ON CONFLICT (partition_key) DO NOTHING;
PERFORM 1 FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0' FOR UPDATE;
-- from_seq is the first position after the head AND after every earlier
-- cut-over of the partition (UNIQUE (partition_key, from_seq)): when form 2
-- was recorded at last_seq + 1 and no row has been chained since (a fresh
-- database, or an idle trail), the next row is still hashed in v2 and v3
-- starts one position later. The dispatcher takes the newest form whose
-- from_seq is at or below a position, so the order of cut-overs holds. A
-- re-run finds form 3 recorded and changes nothing.
INSERT INTO elitea_runtime.audit_events_chain_forms (partition_key, form_version, from_seq)
SELECT '0', 3, greatest(h.last_seq, coalesce(
           (SELECT max(f.from_seq) FROM elitea_runtime.audit_events_chain_forms f WHERE f.partition_key = '0'), 0)) + 1
  FROM elitea_runtime.audit_events_chain_heads h
 WHERE h.partition_key = '0'
ON CONFLICT (partition_key, form_version) DO NOTHING;

CREATE OR REPLACE FUNCTION centry.audit_event_canonical_v3(e centry.audit_events, partition_key text, partition_seq bigint)
RETURNS text
LANGUAGE sql
STABLE
SET extra_float_digits = 1
AS $fn$
    SELECT json_build_array(
        'elitea.audit_events.v3',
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
        e.actor_label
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
