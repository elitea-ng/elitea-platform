-- 0315_approval_ledger_retention_and_erasure.sql — the approval ledger
-- follows its run's retention, goes with its project, and forgets a deleted
-- person (ADR-0058 decision 7 "Approval ledger", story E11.4, issue #2484).
--
-- 0211 made elitea_runtime.approval_ledger append-only with a BEFORE UPDATE
-- trigger that refuses every update. Nothing guarded DELETE, so a stray
-- DELETE passed without a trace; nothing deleted the rows of an expired run
-- or a deleted project; and actor_user_id kept a deleted person's id. This
-- file closes the three, and changes nothing that 0211 or 0221 wrote (both
-- are applied and immutable):
--
--   1. A third actor_kind, 'erased', with actor_user_id NULL: the tombstone
--      of a person whose account was deleted. The actor CHECK of 0211 and
--      the grant CHECK of 0221 (a grant decision names its owner) are
--      re-created to admit it. A reader that counts outcomes reads the row
--      as before; nothing in elitea-main branches on actor_kind.
--
--   2. The trigger function is replaced and the trigger now fires BEFORE
--      UPDATE OR DELETE. It admits exactly two writes, each through a
--      transaction-local setting (set_config(..., true)) that the deleting
--      or erasing path sets in its own transaction:
--
--        elitea.approval_ledger_delete = 'run:<execution id>'
--            a DELETE of a row whose execution_id is that id. Set by the
--            step_record retention delete (RunSteps.DeleteRun) after its
--            age, legal hold and export checks, in the transaction that
--            deletes the run's step records: the ledger follows the run.
--        elitea.approval_ledger_delete = 'project:<project id>'
--            a DELETE of a row whose project_id is that id and that no
--            active legal hold covers (approval_ledger_held, below). Set by
--            the project deletion's decision transaction
--            (projectprovisioning.deleteProjectRows) and by the step_record
--            retention pass for the rows of a deleted project whose hold
--            was released since (RunSteps.PurgeDeletedProjectApprovals).
--        elitea.approval_ledger_erasure = 'user:<user id>[,<user id>...]'
--            an UPDATE of a row whose actor_user_id is one of those ids
--            that sets actor_kind 'user' -> 'erased' and actor_user_id ->
--            NULL and changes no other column, for a person no active
--            `user` legal hold names. Set by the account delete
--            (internal/api/v2/admin users.go) for the deleted people, and
--            by the step_record retention pass for a deleted person whose
--            last user hold was released since
--            (RunSteps.EraseReleasedApprovalActors). A user hold defers the
--            erasure, as it defers the signal ledger's (0309): the hold is
--            on the person, and the ledger matches a hold on a row without
--            step records by actor_user_id, so erasing it would end the
--            hold's cover.
--
--      Every other UPDATE or DELETE raises, with or without a setting: a
--      setting that names another run, project or person admits nothing,
--      and an UPDATE under the erasure setting that touches any other
--      column is refused.
--
--   3. elitea_runtime.approval_ledger_held(project, execution, actor): true
--      when an active legal hold covers the row. The owner's rule (2026-12-06):
--      a project deletion keeps held ledger rows, as the security signal
--      partition keeps held epochs (0309). The predicate is the one the
--      step_record retention applies to a run (runHeldSQL in
--      internal/infra/db/repos/run_steps.go): when the row's run has a
--      run_step_heads row, a project hold on its project, a user hold on the
--      person it ran for, or an agent hold on its agent. A row whose run has
--      no step records (a desktop turn, a run whose records went first) is
--      held by a project hold on its project or a user hold on the person
--      who decided it. A database without legal_holds holds nothing.
--
--   4. elitea_runtime.approval_ledger_project_deleted(project): true when a
--      centry.project_deletions row records the project's deletion and no
--      centry.project row exists for the id (the test of 0309). The
--      retention pass deletes the released rows of such a project only.
--
-- The settings are scoped to the transaction (set_config is_local true), so
-- a pooled connection never carries one into the next transaction. TRUNCATE
-- is not a row event and stays an owner-only operation, as for every table.
--
-- What is NOT here: the mirrored security audit event (audit_event_id, the
-- 0183 outbox row) is a standing exception of ADR-0058 decision 7 and keeps
-- its own retention. A signal derived from a ledger row (E3.7a, #2377) lives
-- in the signal ledger with its own class and does not need the ledger row
-- after it is raised.
--
-- Rolling upgrade: a replica of the previous release never deletes or
-- updates ledger rows, so the new trigger refuses nothing it does. It writes
-- only 'user' and 'system', which the new CHECKs keep.
--
-- Locks: re-creating the three CHECKs validates every ledger row under an
-- ACCESS EXCLUSIVE lock (approval pauses and decisions wait). The ledger
-- has one row per approval event; the upgrade note says so.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file. No table,
-- no column, no permission; one partial index (actor_user_id).

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

DO $$
DECLARE
    v_constraint text;
BEGIN
    IF to_regclass('elitea_runtime.approval_ledger') IS NULL THEN
        RETURN;
    END IF;

    -- The inline column CHECK of 0211 (actor_kind IN ('user', 'system')) has
    -- a generated name; drop every CHECK that reads actor_kind alone, by
    -- what it tests rather than by a guessed name.
    FOR v_constraint IN
        SELECT c.conname
          FROM pg_constraint AS c
         WHERE c.conrelid = 'elitea_runtime.approval_ledger'::regclass
           AND c.contype = 'c'
           AND c.conname NOT IN ('approval_ledger_actor', 'approval_ledger_grant', 'approval_ledger_actor_kind')
           AND pg_get_constraintdef(c.oid) LIKE '%actor_kind%'
           AND pg_get_constraintdef(c.oid) NOT LIKE '%actor_user_id%'
           AND pg_get_constraintdef(c.oid) NOT LIKE '%grant_id%'
    LOOP
        EXECUTE format('ALTER TABLE elitea_runtime.approval_ledger DROP CONSTRAINT %I', v_constraint);
    END LOOP;

    ALTER TABLE elitea_runtime.approval_ledger
        DROP CONSTRAINT IF EXISTS approval_ledger_actor_kind;
    ALTER TABLE elitea_runtime.approval_ledger
        ADD CONSTRAINT approval_ledger_actor_kind
        CHECK (actor_kind IN ('user', 'system', 'erased'));

    ALTER TABLE elitea_runtime.approval_ledger
        DROP CONSTRAINT IF EXISTS approval_ledger_actor;
    ALTER TABLE elitea_runtime.approval_ledger
        ADD CONSTRAINT approval_ledger_actor CHECK (
            (actor_kind = 'user' AND actor_user_id IS NOT NULL)
            OR (actor_kind IN ('system', 'erased') AND actor_user_id IS NULL));

    -- 0221: a grant decision names the grant's owner. Once that owner is
    -- erased the row keeps its grant id and reads as erased.
    IF EXISTS (SELECT 1 FROM pg_attribute
                WHERE attrelid = 'elitea_runtime.approval_ledger'::regclass
                  AND attname = 'grant_id' AND NOT attisdropped) THEN
        ALTER TABLE elitea_runtime.approval_ledger
            DROP CONSTRAINT IF EXISTS approval_ledger_grant;
        ALTER TABLE elitea_runtime.approval_ledger
            ADD CONSTRAINT approval_ledger_grant CHECK (
                grant_id IS NULL
                OR (reason = 'unattended_grant' AND actor_kind IN ('user', 'erased') AND phase = 'decision'));
    END IF;
END
$$;

CREATE OR REPLACE FUNCTION elitea_runtime.approval_ledger_held(
    p_project bigint, p_execution text, p_actor bigint)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    IF to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    IF to_regclass('elitea_runtime.run_step_heads') IS NOT NULL
       AND EXISTS (SELECT 1 FROM elitea_runtime.run_step_heads h WHERE h.run_id = p_execution) THEN
        RETURN EXISTS (
            SELECT 1
              FROM elitea_runtime.run_step_heads h
              JOIN elitea_runtime.legal_holds lh
                ON lh.released_at IS NULL
               AND (   (lh.scope = 'project' AND lh.project_id IN (h.project_id, p_project))
                    OR (lh.scope = 'user' AND lh.user_id = h.actor_user_id)
                    OR (lh.scope = 'agent' AND lh.project_id = h.project_id AND lh.agent_id = h.application_id))
             WHERE h.run_id = p_execution);
    END IF;
    RETURN EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds lh
         WHERE lh.released_at IS NULL
           AND (   (lh.scope = 'project' AND lh.project_id = p_project)
                OR (lh.scope = 'user' AND p_actor IS NOT NULL AND lh.user_id = p_actor)));
END
$fn$;

CREATE OR REPLACE FUNCTION elitea_runtime.approval_ledger_user_held(p_user bigint)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    IF p_user IS NULL OR to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    RETURN EXISTS (SELECT 1 FROM elitea_runtime.legal_holds lh
                    WHERE lh.released_at IS NULL AND lh.scope = 'user' AND lh.user_id = p_user);
END
$fn$;

CREATE OR REPLACE FUNCTION elitea_runtime.approval_ledger_project_deleted(p_project bigint)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    IF p_project IS NULL OR p_project <= 0
       OR to_regclass('centry.project_deletions') IS NULL
       OR to_regclass('centry.project') IS NULL THEN
        RETURN false;
    END IF;
    RETURN EXISTS (SELECT 1 FROM centry.project_deletions d WHERE d.project_id = p_project)
       AND NOT EXISTS (SELECT 1 FROM centry.project p WHERE p.id = p_project);
END
$fn$;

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
            IF elitea_runtime.approval_ledger_held(OLD.project_id, OLD.execution_id, OLD.actor_user_id) THEN
                RAISE EXCEPTION 'elitea_runtime.approval_ledger row % is under a legal hold', OLD.id
                    USING ERRCODE = 'insufficient_privilege';
            END IF;
            RETURN OLD;
        END IF;
        RAISE EXCEPTION 'elitea_runtime.approval_ledger rows are deleted only with their run or their project'
            USING ERRCODE = 'insufficient_privilege';
    END IF;

    -- UPDATE: only the erasure of a named person no user hold names, and
    -- nothing else.
    IF v_erasure IS NOT NULL
       AND OLD.actor_kind = 'user'
       AND v_erasure LIKE 'user:%'
       AND OLD.actor_user_id::text = ANY (string_to_array(substring(v_erasure FROM 6), ','))
       AND NOT elitea_runtime.approval_ledger_user_held(OLD.actor_user_id)
       AND NEW.actor_kind = 'erased'
       AND NEW.actor_user_id IS NULL
       AND (to_jsonb(NEW) - 'actor_kind' - 'actor_user_id')
           = (to_jsonb(OLD) - 'actor_kind' - 'actor_user_id') THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'elitea_runtime.approval_ledger is append-only'
        USING ERRCODE = 'insufficient_privilege';
END
$$;

DO $$
BEGIN
    IF to_regclass('elitea_runtime.approval_ledger') IS NULL THEN
        RETURN;
    END IF;
    DROP TRIGGER IF EXISTS approval_ledger_append_only ON elitea_runtime.approval_ledger;
    CREATE TRIGGER approval_ledger_append_only
        BEFORE UPDATE OR DELETE ON elitea_runtime.approval_ledger
        FOR EACH ROW EXECUTE FUNCTION elitea_runtime.approval_ledger_append_only();
END
$$;

-- The account delete finds a person's rows by actor_user_id; without an
-- index that is a scan of the whole ledger per deleted account.
CREATE INDEX IF NOT EXISTS approval_ledger_actor_user
    ON elitea_runtime.approval_ledger (actor_user_id)
    WHERE actor_user_id IS NOT NULL;
-- DeleteRun deletes one run's rows by execution_id; the unique index
-- approval_ledger_one_per_phase (execution_id, interrupt_id, phase) serves
-- it. Project deletion uses approval_ledger_project_time (project_id, ...).

COMMENT ON COLUMN elitea_runtime.approval_ledger.actor_kind IS
    'user: a person decided (actor_user_id set); system: Main decided (no person); erased: a person decided whose account was later deleted (actor_user_id cleared by the account delete, ADR-0058 decision 7, issue 2484).';
COMMENT ON TABLE elitea_runtime.approval_ledger IS
    'One row per approval event (ADR-0041 decision 5). Append-only: the trigger admits only the delete of an expired run''s rows (step_record retention), the delete of a deleted project''s unheld rows, and the erasure of a deleted person''s actor_user_id once no user hold names them (0315, issue 2484).';
