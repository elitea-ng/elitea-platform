-- 0345_audit_events_erasure_and_indexes.sql — a deleted person's email
-- leaves the older audit rows through a recorded chain exception (ADR-0058
-- section 7 "Redaction, personal data and what never leaves", story E11.1c,
-- issue 2710), and centry.audit_events gets the composite indexes its
-- activity reads need (ADR-0058 third review round, data model finding F7,
-- story E11.6a, issue 2486).
--
-- ERASURE. Chain forms v1 (0206) and v2 (0276) hash user_email and every
-- form hashes entity_name, so the append-only trigger refused to blank the
-- email of a row written before form v3 (0336). This file gives those rows
-- one recorded way out:
--
--   elitea_runtime.audit_events_chain_erasures
--                     one row per chained audit row whose hashed content was
--                     erased: audit_id, erased_columns (a subset of
--                     user_email and entity_name), residual_hash (sha256 of
--                     the row's canonical form after the erasure, so a later
--                     change of any other column is still detected) and
--                     erased_at. Written only by the append-only trigger
--                     below (a direct write is refused: the guard requires
--                     the trigger depth of the erasing UPDATE), in the
--                     erasing transaction. It goes with the row's link when
--                     retention deletes the link (ON DELETE CASCADE); no
--                     other path deletes or edits it.
--   elitea_runtime.audit_events_erasure_pending
--                     the people whose account was deleted while an active
--                     `user` legal hold named them: user_id and the email the
--                     account had. The hold wins over the erasure (as for the
--                     security signals of E0.7d1, issue 2334): their rows keep
--                     the email until the last such hold is released, and the
--                     release finishes the erasure in its own transaction
--                     (internal/infra/db/repos ReleaseHold), then deletes the
--                     pending row.
--   centry.audit_events_append_only()
--                     unchanged for every UPDATE that leaves what the row's
--                     form hashes as it was (export_txid, a v3 row's email, a
--                     column a v1 row's hash does not cover). A change of a
--                     hashed field is still refused, except under the
--                     transaction-local setting elitea.audit_erasure = 'on',
--                     and then only when user_email or entity_name turns NULL
--                     and nothing else the form hashes changes. That UPDATE
--                     writes (or extends) the row's erasure record. The
--                     setting is not an access control (any session that can
--                     UPDATE the table can set it), it is the repository's way
--                     to admit a named path through a trigger (0144's
--                     elitea.sync_cascade); the erasure record is what makes
--                     every use visible to the verifier.
--   centry.audit_events_erase_person(user_id, email)
--                     the account delete calls it in its own transaction,
--                     before the account row goes (the email is read from it
--                     first). Under an active `user` hold it records the
--                     person as pending and changes nothing (deferred =
--                     true). Otherwise it nulls user_email on the person's own
--                     rows and on any row that holds the email, and nulls
--                     entity_name where it holds the email, or where the row
--                     targets the person (entity_type 'user', entity_id the
--                     user id) and the name holds an address. Matching is
--                     case-insensitive. Rows of every form; a v3 row's email
--                     is outside its hash and gets no erasure record.
--   centry.audit_events_finish_erasure(user_id)
--                     the pending erasure of one person, when no active
--                     `user` hold names them any more; a no-op otherwise.
--
-- What the verifier does with an erased row (internal/audit/chain.go): it
-- cannot recompute the row's content hash (the erased value is gone), so it
-- checks only that the link's prev_hash continues the chain, takes the
-- stored hash as the next row's anchor (whose own content hash is still
-- recomputed, so a forged stored hash is a break at the next row) and counts
-- the row as erased, not checked. A record whose columns are not NULL in the
-- row is ignored and the row is checked in full. A later change of any
-- other column of an erased row is NOT detected by content: the
-- documentation says so.
--
-- The erasure UPDATE matches the email in two columns that have no index,
-- so it reads the whole table once per deleted person: seconds on a table of
-- the retained size (about a million rows, 0336). An account delete is rare
-- and already one transaction.
--
-- INDEXES. The Audit Trail and the project activity reads filter by project
-- or by user and sort by time, newest first, with the row id as the final
-- key (internal/api/v2/eliteacore audit_query.go orderBy: timestamp DESC
-- NULLS LAST, id DESC). This file adds
--     ix_audit_events_project_ts (project_id, timestamp DESC NULLS LAST, id DESC)
--     ix_audit_events_user_ts    (user_id,    timestamp DESC NULLS LAST, id DESC)
-- (NULLS LAST so the index order is the reads' order; timestamp is NOT NULL,
-- so it changes nothing else) and drops ix_audit_events_model_name (no
-- writer fills model_name) and the single-column ix_audit_events_project_id
-- and ix_audit_events_user_id, whose lookups the new indexes serve with
-- their leading column.
--
-- Locking. The ledgered runner applies a file in one transaction, so
-- nothing here is CONCURRENTLY. Each CREATE INDEX reads the whole table
-- under a SHARE lock: audit inserts (and the reads that refuse when their
-- audit row cannot be written) wait for the build. 0336 rewrote the table
-- one migration earlier, so this is the only full read after it. On the
-- retained size (about a million rows of about 100 bytes) each build takes
-- seconds; the upgrade note states it, and an operator with a very large
-- trail can build both indexes CONCURRENTLY under these names before the
-- upgrade (this file then finds them, as 0292 allows).
--
-- Rolling upgrade: an older binary never calls the new functions and never
-- sets the erasure setting, so the trigger behaves for it exactly as 0336
-- left it. Idempotent. Tolerates a database without centry.audit_events
-- (then only the side tables) and one without the chain of 0206. No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_events_erasure_pending (
    user_id      bigint PRIMARY KEY CHECK (user_id > 0),
    email        text CHECK (email IS NULL OR length(email) BETWEEN 1 AND 320),
    requested_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

COMMENT ON TABLE elitea_runtime.audit_events_erasure_pending IS
    'ADR-0058 E11.1c: people deleted while an active user legal hold named them; their audit rows keep the email until the hold is released, then the release erases it and deletes this row.';

DO $$
BEGIN
IF to_regclass('elitea_runtime.audit_events_chain') IS NULL THEN
    RAISE NOTICE '0345: no audit chain (shared 0206), no chain erasure record';
ELSE
    CREATE TABLE IF NOT EXISTS elitea_runtime.audit_events_chain_erasures (
        audit_id       bigint PRIMARY KEY
                       REFERENCES elitea_runtime.audit_events_chain (audit_id) ON DELETE CASCADE,
        erased_columns text[] NOT NULL
                       CHECK (cardinality(erased_columns) >= 1
                              AND erased_columns <@ ARRAY['entity_name', 'user_email']::text[]),
        residual_hash  bytea NOT NULL CHECK (length(residual_hash) = 32),
        erased_at      timestamptz NOT NULL DEFAULT clock_timestamp()
    );
    COMMENT ON TABLE elitea_runtime.audit_events_chain_erasures IS
        'ADR-0058 E11.1c: the recorded chain exception. A chained audit row whose hashed user_email or entity_name was erased; the verifier checks its link and its residual_hash (the canonical form after the erasure), and counts it as erased.';
END IF;
END
$$;

-- The record is written by the append-only trigger only: under the erasure
-- setting AND from inside a trigger (pg_trigger_depth() > 1: the guard
-- fires for the trigger's own INSERT), so a session that merely sets the
-- setting cannot write or rewrite one. It is deleted only with its link
-- (the retention prune).
CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_chain_erasures_guard()
RETURNS trigger
LANGUAGE plpgsql
AS $fn$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF EXISTS (SELECT 1 FROM elitea_runtime.audit_events_chain l WHERE l.audit_id = OLD.audit_id) THEN
            RAISE EXCEPTION 'an audit chain erasure record goes only with its link'
                USING ERRCODE = 'integrity_constraint_violation';
        END IF;
        RETURN OLD;
    END IF;
    IF coalesce(current_setting('elitea.audit_erasure', true), '') <> 'on' OR pg_trigger_depth() < 2 THEN
        RAISE EXCEPTION 'an audit chain erasure record is written by the erasure path only'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END
$fn$;

DO $$
BEGIN
IF to_regclass('elitea_runtime.audit_events_chain_erasures') IS NOT NULL THEN
    DROP TRIGGER IF EXISTS audit_events_chain_erasures_guard ON elitea_runtime.audit_events_chain_erasures;
    CREATE TRIGGER audit_events_chain_erasures_guard
        BEFORE INSERT OR UPDATE OR DELETE ON elitea_runtime.audit_events_chain_erasures
        FOR EACH ROW EXECUTE FUNCTION elitea_runtime.audit_events_chain_erasures_guard();
END IF;
END
$$;

-- True when an active `user` legal hold names the person. A database without
-- legal holds holds nothing.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_user_held(p_user bigint)
RETURNS boolean
LANGUAGE plpgsql
STABLE
AS $fn$
BEGIN
    IF p_user IS NULL OR to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    RETURN EXISTS (SELECT 1 FROM elitea_runtime.legal_holds lh
                    WHERE lh.released_at IS NULL AND lh.scope = 'user' AND lh.user_id = p_user);
END
$fn$;

DO $$
BEGIN
IF to_regclass('centry.audit_events') IS NULL THEN
    RAISE NOTICE '0345: centry.audit_events absent, no erasure path and no indexes';
    RETURN;
END IF;

IF to_regclass('elitea_runtime.audit_events_chain') IS NOT NULL
   AND to_regprocedure('centry.audit_event_canonical(centry.audit_events,text,bigint)') IS NOT NULL THEN
    CREATE OR REPLACE FUNCTION centry.audit_events_append_only()
    RETURNS trigger
    LANGUAGE plpgsql
    AS $fn$
    DECLARE
        link_key  text;
        link_seq  bigint;
        old_text  text;
        probe     centry.audit_events;
        erased    text[] := ARRAY[]::text[];
    BEGIN
        SELECT l.partition_key, l.partition_seq INTO link_key, link_seq
          FROM elitea_runtime.audit_events_chain l
         WHERE l.audit_id = OLD.id;
        IF NOT FOUND THEN
            RETURN NEW;
        END IF;
        old_text := centry.audit_event_canonical(OLD, link_key, link_seq);
        IF centry.audit_event_canonical(NEW, link_key, link_seq) IS NOT DISTINCT FROM old_text THEN
            RETURN NEW;
        END IF;
        -- A change of what the row's form hashes: only the erasure path.
        IF coalesce(current_setting('elitea.audit_erasure', true), '') <> 'on' THEN
            RAISE EXCEPTION 'a chained audit event is append-only'
                USING ERRCODE = 'integrity_constraint_violation';
        END IF;
        IF (NEW.user_email IS NOT NULL AND NEW.user_email IS DISTINCT FROM OLD.user_email)
           OR (NEW.entity_name IS NOT NULL AND NEW.entity_name IS DISTINCT FROM OLD.entity_name) THEN
            RAISE EXCEPTION 'the audit erasure path only sets user_email and entity_name to NULL'
                USING ERRCODE = 'integrity_constraint_violation';
        END IF;
        probe := NEW;
        probe.user_email := OLD.user_email;
        probe.entity_name := OLD.entity_name;
        IF centry.audit_event_canonical(probe, link_key, link_seq) IS DISTINCT FROM old_text THEN
            RAISE EXCEPTION 'the audit erasure path changes no hashed column but user_email and entity_name'
                USING ERRCODE = 'integrity_constraint_violation';
        END IF;
        IF OLD.entity_name IS NOT NULL AND NEW.entity_name IS NULL THEN
            erased := erased || 'entity_name'::text;
        END IF;
        IF OLD.user_email IS NOT NULL AND NEW.user_email IS NULL THEN
            erased := erased || 'user_email'::text;
        END IF;
        IF to_regclass('elitea_runtime.audit_events_chain_erasures') IS NULL THEN
            RAISE EXCEPTION 'the audit chain erasure record (shared 0345) is not installed'
                USING ERRCODE = 'integrity_constraint_violation';
        END IF;
        -- residual_hash: the content after the erasure, so the verifier
        -- still checks every other column of the row.
        INSERT INTO elitea_runtime.audit_events_chain_erasures AS x (audit_id, erased_columns, residual_hash)
        VALUES (OLD.id, erased,
                sha256(convert_to(centry.audit_event_canonical(NEW, link_key, link_seq), 'UTF8')))
        ON CONFLICT (audit_id) DO UPDATE
           SET erased_columns = ARRAY(SELECT DISTINCT c FROM unnest(x.erased_columns || EXCLUDED.erased_columns) AS c ORDER BY c),
               residual_hash = EXCLUDED.residual_hash,
               erased_at = clock_timestamp();
        RETURN NEW;
    END
    $fn$;
END IF;

CREATE INDEX IF NOT EXISTS ix_audit_events_project_ts
    ON centry.audit_events (project_id, timestamp DESC NULLS LAST, id DESC);
CREATE INDEX IF NOT EXISTS ix_audit_events_user_ts
    ON centry.audit_events (user_id, timestamp DESC NULLS LAST, id DESC);
DROP INDEX IF EXISTS centry.ix_audit_events_model_name;
DROP INDEX IF EXISTS centry.ix_audit_events_project_id;
DROP INDEX IF EXISTS centry.ix_audit_events_user_id;
END
$$;

-- The erasure of the audit rows of a set of people in ONE scan of the
-- table, under the erasure setting, which is cleared again before
-- returning so the rest of the caller's transaction is not admitted.
-- p_users and p_emails are parallel; an email may be NULL (an account with
-- no email): then only the person's own rows and their target rows that
-- hold an address are erased.
--
-- What is matched. The person's own rows (user_id) and the rows that
-- target them (entity type `user`, their id) by id. Their address
-- elsewhere only as a whole address: user_email equal to it, or entity_name
-- holding it between non-address characters (deleting al@x.io leaves
-- val@x.io and al@x.io.uk alone). An address a living account other than
-- the people erased now holds is not matched by value at all: it is that
-- account's (an address re-registered after an old delete).
CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_erase_rows(p_users bigint[], p_emails text[])
RETURNS bigint
LANGUAGE plpgsql
AS $fn$
DECLARE
    v_emails text[];
    v_re     text;
    n        bigint;
BEGIN
    IF to_regclass('centry.audit_events') IS NULL OR coalesce(cardinality(p_users), 0) = 0 THEN
        RETURN 0;
    END IF;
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
        -- Every character but letters, digits and @ escaped, so the address
        -- is matched literally; the boundaries are the characters an
        -- address cannot continue with (a trailing full stop ends it).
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
$fn$;

-- One person: the array form with one element.
CREATE OR REPLACE FUNCTION elitea_runtime.audit_events_erase_rows(p_user bigint, p_email text)
RETURNS bigint
LANGUAGE sql
AS $fn$
    SELECT elitea_runtime.audit_events_erase_rows(ARRAY[p_user], ARRAY[p_email]);
$fn$;

CREATE OR REPLACE FUNCTION centry.audit_events_erase_person(p_user bigint, p_email text,
                                                            OUT erased bigint, OUT deferred boolean)
LANGUAGE plpgsql
AS $fn$
BEGIN
    erased := 0;
    deferred := false;
    IF p_user IS NULL OR p_user <= 0 THEN
        RETURN;
    END IF;
    IF elitea_runtime.audit_events_user_held(p_user) THEN
        INSERT INTO elitea_runtime.audit_events_erasure_pending AS p (user_id, email)
        VALUES (p_user, nullif(btrim(coalesce(p_email, '')), ''))
        ON CONFLICT (user_id) DO UPDATE SET email = coalesce(EXCLUDED.email, p.email);
        deferred := true;
        RETURN;
    END IF;
    erased := elitea_runtime.audit_events_erase_rows(p_user, p_email);
END
$fn$;

-- The account delete of several people at once (the admin bulk delete):
-- the held ones go to the pending table, the rest are erased in one scan.
-- deferred lists the held user ids.
CREATE OR REPLACE FUNCTION centry.audit_events_erase_people(p_users bigint[], p_emails text[],
                                                            OUT erased bigint, OUT deferred bigint[])
LANGUAGE plpgsql
AS $fn$
DECLARE
    v_users  bigint[] := ARRAY[]::bigint[];
    v_emails text[] := ARRAY[]::text[];
    i        integer;
BEGIN
    erased := 0;
    deferred := ARRAY[]::bigint[];
    IF coalesce(cardinality(p_users), 0) = 0 THEN
        RETURN;
    END IF;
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
$fn$;

CREATE OR REPLACE FUNCTION centry.audit_events_finish_erasure(p_user bigint)
RETURNS bigint
LANGUAGE plpgsql
AS $fn$
DECLARE
    v_email text;
    n       bigint;
BEGIN
    SELECT p.email INTO v_email
      FROM elitea_runtime.audit_events_erasure_pending p
     WHERE p.user_id = p_user
       FOR UPDATE;
    IF NOT FOUND OR elitea_runtime.audit_events_user_held(p_user) THEN
        RETURN 0;
    END IF;
    n := elitea_runtime.audit_events_erase_rows(p_user, v_email);
    DELETE FROM elitea_runtime.audit_events_erasure_pending WHERE user_id = p_user;
    RETURN n;
END
$fn$;

-- CATCH-UP. An account deleted before this file ran, or by a replica still
-- on the previous release during the rollout, left its email on the audit
-- rows with no pending record. elitea-scheduler's audit retention routine
-- calls this function on every pass (internal/auditretention
-- orphan_erasure.go): it finds at most p_limit people whose account no
-- longer exists and whose rows still hold an address (user_email on their
-- own rows, or an address in entity_name of a row that targets them), plus
-- pending erasures whose hold is gone (a release by an older binary), and
-- erases them through the same path as the account delete, so the chain
-- erasure records are written. A person an active `user` hold names is
-- skipped. Idempotent: an erased row no longer matches. Safe on every
-- replica: a transaction-level advisory lock that a second caller does not
-- wait for (locked = false, nothing done). Without the account table
-- nothing can be told apart, so nothing is done.
DO $$
BEGIN
IF to_regclass('centry.audit_events') IS NOT NULL THEN
    -- The orphan scan reads only rows that still store an email; the index
    -- empties as those rows age out (no current writer stores one).
    CREATE INDEX IF NOT EXISTS ix_audit_events_stored_email
        ON centry.audit_events (user_id) WHERE user_email IS NOT NULL;
    -- The target branch: rows naming a user target by an address.
    CREATE INDEX IF NOT EXISTS ix_audit_events_user_target_named
        ON centry.audit_events (entity_id) WHERE entity_type = 'user' AND strpos(entity_name, '@') > 0;
END IF;
END
$$;

CREATE OR REPLACE FUNCTION centry.audit_events_erase_orphans(p_limit integer,
                                                             OUT locked boolean, OUT people integer, OUT erased bigint)
LANGUAGE plpgsql
AS $fn$
DECLARE
    v_user   bigint;
    v_users  bigint[] := ARRAY[]::bigint[];
    v_emails text[] := ARRAY[]::text[];
    v_email  text;
BEGIN
    locked := false;
    people := 0;
    erased := 0;
    IF to_regclass('centry.audit_events') IS NULL OR to_regclass('public.auth_core__user') IS NULL THEN
        RETURN;
    END IF;
    IF NOT pg_try_advisory_xact_lock(hashtextextended('elitea.audit_events_erase_orphans', 0)) THEN
        RETURN;
    END IF;
    locked := true;
    FOR v_user IN
        SELECT o.user_id FROM (
            SELECT DISTINCT e.user_id::bigint AS user_id
              FROM centry.audit_events e
             WHERE e.user_email IS NOT NULL AND e.user_id IS NOT NULL
               AND NOT EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.id = e.user_id)
            UNION
            SELECT DISTINCT e.entity_id::bigint
              FROM centry.audit_events e
             WHERE e.entity_type = 'user' AND strpos(e.entity_name, '@') > 0 AND e.entity_id IS NOT NULL
               AND NOT EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.id = e.entity_id)
            UNION
            SELECT p.user_id FROM elitea_runtime.audit_events_erasure_pending p
             WHERE NOT EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.id = p.user_id)
        ) o
         WHERE o.user_id > 0 AND NOT elitea_runtime.audit_events_user_held(o.user_id)
         ORDER BY o.user_id
         LIMIT greatest(coalesce(p_limit, 0), 0)
    LOOP
        IF EXISTS (SELECT 1 FROM elitea_runtime.audit_events_erasure_pending p WHERE p.user_id = v_user) THEN
            erased := erased + centry.audit_events_finish_erasure(v_user);
        ELSE
            -- The latest address the person's own rows stored, to find it in
            -- entity names elsewhere; their own rows are erased by id.
            SELECT e.user_email INTO v_email
              FROM centry.audit_events e
             WHERE e.user_id = v_user AND e.user_email IS NOT NULL
             ORDER BY e.timestamp DESC, e.id DESC
             LIMIT 1;
            v_users := v_users || v_user;
            v_emails := v_emails || v_email;
        END IF;
        people := people + 1;
    END LOOP;
    -- The batch in one scan of the table.
    erased := erased + elitea_runtime.audit_events_erase_rows(v_users, v_emails);
END
$fn$;
