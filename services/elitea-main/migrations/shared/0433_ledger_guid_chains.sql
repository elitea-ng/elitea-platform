-- 0433_ledger_guid_chains.sql — the storage of the two hashed ledgers that
-- start a new form at the switch to GUIDs: the security signal ledger and the
-- step records of a run (ADR-0068 decision 10, issue 4480). Shared 0432 did the
-- same for the audit events; this file follows it.
--
-- Old evidence is not changed. No stored row is rewritten, none is scanned by
-- a new constraint (each one is NOT VALID: every old row satisfies the old form,
-- which the new one contains, and every new row is checked), and the hash of
-- an old row is still the hash of the bytes it was chained with.
--
-- THE SECURITY SIGNAL LEDGER (elitea_runtime.security_signals)
--
--   partition         of the heads, the ledger and the windows also accepts a
--                     GUID: the lower-case hyphenated GUID of the project. The
--                     platform partition after the switch is the nil GUID.
--                     The old partitions "0" and "<n>" keep their rows.
--   project_guid      on the ledger: the GUID of the project of a row written
--                     after the switch. project_id keeps the old number of the
--                     old rows and is NULL on a new row (one of the two is set,
--                     and the partition names it).
--   agent_guid,
--   actor_agent_guid  the legal hold keys of a new row (hold.go), beside the
--                     numbers of the old rows. Written once, with the row.
--   closed_to         on the head of an old partition: the partition that goes
--                     on where this one stopped (the project's GUID, the nil
--                     GUID for the platform; the nil GUID also for a project
--                     that is gone, which has no new chain). NULL until the
--                     switch closes the partition. A closed head takes no
--                     append, no epoch and no further change.
--   canonical form v2 of a ledger row hashes the GUID of its project
--                     (internal/securitysignal/ledger.go); a row of the old
--                     form keeps the bytes it was chained with. The first row
--                     of the chain of a GUID that follows a closed partition
--                     takes the hash of the closure record
--                     (elitea_runtime.security_signal_chain_closures, shared
--                     0432) as its prev_hash, so the new chain is the old one
--                     continued and the verifier checks the join.
--   legal holds       match the new partition by project_guid and agent_guid
--                     (shared 0432), the old one by the numbers.
--   project deletion  asks centry.project_deletions by the GUID for a GUID
--                     partition.
--
-- THE STEP RECORDS (elitea_runtime.run_steps)
--
--   project_guid,
--   application_guid  of a row written after the switch. project_id and
--                     application_id keep the numbers of the old rows, which
--                     were hashed over them; a new row has them NULL. toolkit_id
--                     is text and holds the GUID of the toolkit in a new row,
--                     as its hash form (internal/application/runevidence) writes
--                     a string for it anyway.
--   run_step_heads    needs nothing here: the head is not hashed and the switch
--                     converts it with the other object columns. The chain of a
--                     run ends with the run, so no old chain is closed.
--
-- LOCKS. Columns are added without a default (the catalog only), the NOT NULL
-- of the project number is dropped (the catalog only), and the constraints are
-- NOT VALID. The partial indexes hold no old row; building them reads the table
-- once. lock_timeout bounds each wait and the runner repeats a run that hit it.
--
-- IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps the file. A database
-- without a table skips what is about it.

SELECT set_config('lock_timeout', '5s', true);

-- ── the security signal ledger ─────────────────────────────────────────────

DO $$
DECLARE
    t       text;
    c       record;
    guid_re constant text := '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}';
BEGIN
    FOREACH t IN ARRAY ARRAY[
        'elitea_runtime.security_signal_heads',
        'elitea_runtime.security_signals',
        'elitea_runtime.security_signal_windows'
    ] LOOP
        IF to_regclass(t) IS NULL THEN
            CONTINUE;
        END IF;
        FOR c IN
            SELECT con.conname
              FROM pg_constraint con
             WHERE con.conrelid = t::regclass AND con.contype = 'c'
               AND pg_get_constraintdef(con.oid) LIKE '%partition ~%'
               AND pg_get_constraintdef(con.oid) LIKE '%{0,18}%'
               AND pg_get_constraintdef(con.oid) NOT LIKE '%[0-9a-f]{8}%'
        LOOP
            EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I', t, c.conname);
            EXECUTE format('ALTER TABLE %s ADD CONSTRAINT %I CHECK (partition ~ %L) NOT VALID',
                           t, c.conname, '^(0|[1-9][0-9]{0,18}|' || guid_re || ')$');
        END LOOP;
    END LOOP;

    IF to_regclass('elitea_runtime.security_signal_heads') IS NOT NULL THEN
        ALTER TABLE elitea_runtime.security_signal_heads ADD COLUMN IF NOT EXISTS closed_to text;
        IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'security_signal_heads_closed_to_check'
                          AND conrelid = 'elitea_runtime.security_signal_heads'::regclass) THEN
            EXECUTE format('ALTER TABLE elitea_runtime.security_signal_heads ADD CONSTRAINT security_signal_heads_closed_to_check CHECK (closed_to IS NULL OR (closed_to ~ %L AND partition ~ %L))',
                           '^' || guid_re || '$', '^(0|[1-9][0-9]{0,18})$');
        END IF;
        COMMENT ON COLUMN elitea_runtime.security_signal_heads.closed_to IS
            'ADR-0068: set once by the switch, on the head of an old partition (a project number). The partition that goes on where this one stopped; the nil GUID for the platform and for a project that is gone. A closed head takes no append.';
    END IF;
END
$$;

DO $$
BEGIN
IF to_regclass('elitea_runtime.security_signals') IS NULL THEN
    RAISE NOTICE '0433: security_signals absent, no GUID chain of signals';
    RETURN;
END IF;

ALTER TABLE elitea_runtime.security_signals ALTER COLUMN project_id DROP NOT NULL;
ALTER TABLE elitea_runtime.security_signals ADD COLUMN IF NOT EXISTS project_guid uuid;
ALTER TABLE elitea_runtime.security_signals ADD COLUMN IF NOT EXISTS agent_guid uuid;
ALTER TABLE elitea_runtime.security_signals ADD COLUMN IF NOT EXISTS actor_agent_guid uuid;
COMMENT ON COLUMN elitea_runtime.security_signals.project_guid IS
    'ADR-0068: the GUID of the project of a row written after the switch (the nil GUID is the platform). Rows before it have the old number in project_id and no GUID; a new row has no number. In the v2 chained form.';
COMMENT ON COLUMN elitea_runtime.security_signals.agent_guid IS
    'ADR-0068: target.id when the target is an application and its id is a GUID. The legal hold key of a new row, beside agent_id of the old rows. Written once.';
COMMENT ON COLUMN elitea_runtime.security_signals.actor_agent_guid IS
    'ADR-0068: actor.id when the actor is an agent and its id is a GUID. The legal hold key of a new row, beside actor_agent_id of the old rows. Written once.';

-- A row is of one form: the old number and no GUID (the partition is the
-- number), or the GUID and no number (the partition is the GUID).
ALTER TABLE elitea_runtime.security_signals DROP CONSTRAINT IF EXISTS security_signals_partition_is_project;
ALTER TABLE elitea_runtime.security_signals ADD CONSTRAINT security_signals_partition_is_project CHECK (
    (project_id IS NOT NULL AND project_guid IS NULL AND partition = project_id::text)
    OR (project_id IS NULL AND project_guid IS NOT NULL AND partition = project_guid::text)) NOT VALID;

CREATE INDEX IF NOT EXISTS security_signals_project_guid_time
    ON elitea_runtime.security_signals (project_guid, occurred_at DESC) WHERE project_guid IS NOT NULL;
CREATE INDEX IF NOT EXISTS security_signals_hold_agent_guid
    ON elitea_runtime.security_signals (agent_guid, partition, epoch) WHERE agent_guid IS NOT NULL;
CREATE INDEX IF NOT EXISTS security_signals_hold_actor_agent_guid
    ON elitea_runtime.security_signals (actor_agent_guid, partition, epoch) WHERE actor_agent_guid IS NOT NULL;

-- The GUID columns are written once with the row, as the number columns are.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signals_guid_columns_immutable()
RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
    IF (NEW.project_guid, NEW.agent_guid, NEW.actor_agent_guid)
       IS DISTINCT FROM (OLD.project_guid, OLD.agent_guid, OLD.actor_agent_guid) THEN
        RAISE EXCEPTION 'security signals are append-only'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END
$fn$;
DROP TRIGGER IF EXISTS security_signals_guid_columns_immutable ON elitea_runtime.security_signals;
CREATE TRIGGER security_signals_guid_columns_immutable
    BEFORE UPDATE ON elitea_runtime.security_signals
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.security_signals_guid_columns_immutable();

-- The rule of the hold keys in SQL, with the two GUID keys (the rule of
-- hold.go). The v1 function of shared 0308 stays for the backfill it ran.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_hold_keys_v2(
    p_canonical bytea,
    OUT actor_surrogate uuid, OUT target_surrogate uuid, OUT author_surrogate uuid,
    OUT agent_id bigint, OUT actor_agent_id bigint, OUT agent_guid uuid, OUT actor_agent_guid uuid)
LANGUAGE plpgsql IMMUTABLE AS $fn$
DECLARE
    d  jsonb;
    re constant text := '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
BEGIN
    IF p_canonical IS NULL OR octet_length(p_canonical) < 2 OR get_byte(p_canonical, 0) <> 123 THEN
        RETURN;
    END IF;
    d := convert_from(p_canonical, 'UTF8')::jsonb;
    IF jsonb_typeof(d) <> 'object' THEN
        RETURN;
    END IF;
    SELECT CASE WHEN d->'actor'->>'type' IN ('user', 'principal') AND d->'actor'->>'id' ~ re
                    THEN (d->'actor'->>'id')::uuid END,
           CASE WHEN d->'target'->>'type' IN ('user', 'principal') AND d->'target'->>'id' ~ re
                    THEN (d->'target'->>'id')::uuid END,
           CASE WHEN d->'signal'->'provenance'->>'author' ~ re
                    THEN (d->'signal'->'provenance'->>'author')::uuid END,
           CASE WHEN d->'target'->>'type' = 'application' AND d->'target'->>'id' ~ '^[1-9][0-9]{0,17}$'
                    THEN (d->'target'->>'id')::bigint END,
           CASE WHEN d->'actor'->>'type' = 'agent' AND d->'actor'->>'id' ~ '^[1-9][0-9]{0,17}$'
                    THEN (d->'actor'->>'id')::bigint END,
           CASE WHEN d->'target'->>'type' = 'application' AND d->'target'->>'id' ~ re
                    THEN (d->'target'->>'id')::uuid END,
           CASE WHEN d->'actor'->>'type' = 'agent' AND d->'actor'->>'id' ~ re
                    THEN (d->'actor'->>'id')::uuid END
      INTO actor_surrogate, target_surrogate, author_surrogate, agent_id, actor_agent_id, agent_guid, actor_agent_guid;
END
$fn$;

-- A row inserted with every hold key NULL gets them from its form.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signals_hold_keys_fill()
RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
    IF NEW.signal_type <> 'chain.epoch_link'
       AND NEW.actor_surrogate IS NULL AND NEW.target_surrogate IS NULL
       AND NEW.author_surrogate IS NULL AND NEW.agent_id IS NULL
       AND NEW.actor_agent_id IS NULL AND NEW.agent_guid IS NULL AND NEW.actor_agent_guid IS NULL THEN
        SELECT k.actor_surrogate, k.target_surrogate, k.author_surrogate, k.agent_id, k.actor_agent_id,
               k.agent_guid, k.actor_agent_guid
          INTO NEW.actor_surrogate, NEW.target_surrogate, NEW.author_surrogate, NEW.agent_id, NEW.actor_agent_id,
               NEW.agent_guid, NEW.actor_agent_guid
          FROM elitea_runtime.security_signal_hold_keys_v2(NEW.canonical) AS k;
    END IF;
    RETURN NEW;
END
$fn$;

-- The head: an advance by one row, a rotation to an empty next epoch (both as
-- shared 0294 made them), and once the closing of an old partition by the
-- switch. A closed head takes nothing else.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_heads_guard()
RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF NOT coalesce(elitea_runtime.security_signal_head_deletable(OLD.partition), false) THEN
            RAISE EXCEPTION 'security signal head % may not be deleted', OLD.partition
                USING ERRCODE = 'integrity_constraint_violation';
        END IF;
        RETURN OLD;
    END IF;
    IF NEW.partition IS DISTINCT FROM OLD.partition THEN
        RAISE EXCEPTION 'security signal heads may only advance or rotate'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    IF NEW.closed_to IS DISTINCT FROM OLD.closed_to THEN
        IF OLD.closed_to IS NULL AND NEW.closed_to IS NOT NULL
           AND (NEW.epoch, NEW.last_seq, NEW.last_hash) IS NOT DISTINCT FROM (OLD.epoch, OLD.last_seq, OLD.last_hash) THEN
            RETURN NEW;
        END IF;
        RAISE EXCEPTION 'security signal heads may only advance or rotate'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    IF OLD.closed_to IS NOT NULL THEN
        RAISE EXCEPTION 'security signal partition % is closed to %', OLD.partition, OLD.closed_to
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    IF NEW.epoch = OLD.epoch AND NEW.last_seq = OLD.last_seq + 1 THEN
        RETURN NEW;
    END IF;
    IF NEW.epoch = OLD.epoch + 1 AND NEW.last_seq = 0
       AND NEW.last_hash = decode(repeat('00', 32), 'hex') THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'security signal heads may only advance or rotate'
        USING ERRCODE = 'integrity_constraint_violation';
END
$fn$;

-- A closed partition takes no row either, though the head would refuse the move:
-- the refusal is at the row, so a writer that skips the head still fails.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signals_closed_partition_guard()
RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
    IF EXISTS (SELECT 1 FROM elitea_runtime.security_signal_heads h
                WHERE h.partition = NEW.partition AND h.closed_to IS NOT NULL) THEN
        RAISE EXCEPTION 'security signal partition % is closed', NEW.partition
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END
$fn$;
DROP TRIGGER IF EXISTS security_signals_closed_partition_guard ON elitea_runtime.security_signals;
CREATE TRIGGER security_signals_closed_partition_guard
    BEFORE INSERT ON elitea_runtime.security_signals
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.security_signals_closed_partition_guard();
END
$$;

-- ── the windows of the coalescing: the partition and the project ───────────
-- A window of an old partition has the number as its partition; a window after
-- the switch has the GUID of its project, whose column the switch converts
-- (the platform is the nil GUID, which the column may hold or be NULL for).
-- The old constraint compared the two as text and is replaced by one that also
-- knows the old numbers. It reads both column types.

DO $$
BEGIN
IF to_regclass('elitea_runtime.security_signal_windows') IS NULL THEN
    RETURN;
END IF;
ALTER TABLE elitea_runtime.security_signal_windows DROP CONSTRAINT IF EXISTS security_signal_windows_partition_is_project;
ALTER TABLE elitea_runtime.security_signal_windows ADD CONSTRAINT security_signal_windows_partition_is_project CHECK (
    partition ~ '^(0|[1-9][0-9]{0,18})$'
    OR partition = coalesce(project_id::text, '00000000-0000-0000-0000-000000000000')) NOT VALID;
END
$$;

-- ── legal holds and project deletion for a GUID partition ──────────────────

CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_epoch_held(p_partition text, p_epoch bigint, p_released boolean)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
DECLARE
    v_project bigint;
    v_guid    uuid;
    v_closed  text;
    v_old     uuid;
BEGIN
    -- Without the holds table no hold exists.
    IF to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    IF p_partition IS NULL THEN
        RETURN false;
    END IF;
    IF p_partition ~ '^(0|[1-9][0-9]{0,18})$' THEN
        v_project := CASE WHEN length(p_partition) = 19 AND p_partition > '9223372036854775807' THEN NULL
                          ELSE p_partition::bigint END;
    ELSIF p_partition ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
        v_guid := p_partition::uuid;
    ELSE
        RETURN false;
    END IF;
    -- The common case: no active hold at all, one index probe.
    IF NOT p_released AND NOT EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds WHERE released_at IS NULL) THEN
        RETURN false;
    END IF;
    -- An old partition that the switch closed belongs to the project of the GUID
    -- it is closed to. A hold made after the switch names that project by GUID
    -- only, so the old epochs are pinned through the closure.
    IF v_project > 0 AND to_regclass('elitea_runtime.security_signal_heads') IS NOT NULL THEN
        SELECT h.closed_to INTO v_closed FROM elitea_runtime.security_signal_heads h WHERE h.partition = p_partition;
        IF v_closed ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
           AND v_closed <> '00000000-0000-0000-0000-000000000000' THEN
            v_old := v_closed::uuid;
        END IF;
    END IF;
    IF v_old IS NOT NULL THEN
        IF EXISTS (SELECT 1 FROM elitea_runtime.legal_holds AS lh
                    WHERE (lh.released_at IS NULL OR p_released)
                      AND lh.scope = 'project' AND lh.project_guid = v_old) THEN
            RETURN true;
        END IF;
        -- An agent hold carries the agent GUID only and an old row only the
        -- number, so any agent hold of the project pins the whole old partition.
        IF EXISTS (SELECT 1 FROM elitea_runtime.legal_holds AS lh
                    WHERE (lh.released_at IS NULL OR p_released)
                      AND lh.scope = 'agent' AND lh.project_guid = v_old) THEN
            RETURN true;
        END IF;
    END IF;
    -- A project or agent hold names a project above 0 (a number) or a GUID that
    -- is not the nil GUID, so neither ever pins the platform partition.
    IF v_project > 0 AND EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds AS lh
         WHERE (lh.released_at IS NULL OR p_released)
           AND lh.scope = 'project'
           AND lh.project_id = v_project) THEN
        RETURN true;
    END IF;
    IF v_guid IS NOT NULL AND v_guid <> '00000000-0000-0000-0000-000000000000'::uuid AND EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds AS lh
         WHERE (lh.released_at IS NULL OR p_released)
           AND lh.scope = 'project'
           AND lh.project_guid = v_guid) THEN
        RETURN true;
    END IF;
    IF v_project > 0 AND EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds AS lh
         WHERE (lh.released_at IS NULL OR p_released)
           AND lh.scope = 'agent'
           AND lh.project_id = v_project
           AND (EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s
                         WHERE s.agent_id = lh.agent_id
                           AND s.partition = p_partition AND s.epoch = p_epoch)
                OR EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s
                            WHERE s.actor_agent_id = lh.agent_id
                              AND s.partition = p_partition AND s.epoch = p_epoch))) THEN
        RETURN true;
    END IF;
    IF v_guid IS NOT NULL AND v_guid <> '00000000-0000-0000-0000-000000000000'::uuid AND EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds AS lh
         WHERE (lh.released_at IS NULL OR p_released)
           AND lh.scope = 'agent'
           AND lh.project_guid = v_guid
           AND lh.agent_guid IS NOT NULL
           AND (EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s
                         WHERE s.agent_guid = lh.agent_guid
                           AND s.partition = p_partition AND s.epoch = p_epoch)
                OR EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s
                            WHERE s.actor_agent_guid = lh.agent_guid
                              AND s.partition = p_partition AND s.epoch = p_epoch))) THEN
        RETURN true;
    END IF;
    IF to_regclass('elitea_runtime.security_signal_subjects') IS NULL THEN
        RETURN false;
    END IF;
    RETURN EXISTS (
        SELECT 1
          FROM elitea_runtime.legal_holds AS lh
          JOIN elitea_runtime.security_signal_subjects AS ss ON ss.user_id = lh.user_id
         WHERE (lh.released_at IS NULL OR p_released)
           AND lh.scope = 'user'
           AND (EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s
                         WHERE s.actor_surrogate = ss.surrogate
                           AND s.partition = p_partition AND s.epoch = p_epoch)
                OR EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s
                            WHERE s.target_surrogate = ss.surrogate
                              AND s.partition = p_partition AND s.epoch = p_epoch)
                OR EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s
                            WHERE s.author_surrogate = ss.surrogate
                              AND s.partition = p_partition AND s.epoch = p_epoch)));
END
$fn$;

-- A project partition is deleted when the journal records its deletion and no
-- project of the id is left. The partition is a GUID (a chain after the switch,
-- against the GUID columns the switch converted) or a number (an old chain). An
-- old chain that the switch closed answers through the partition it is closed
-- to: the GUID of its project, or the nil GUID for a project the switch found
-- gone, which is a project that no longer exists. The columns are numbers until
-- the switch and GUIDs after it, so the lookups are dynamic and never run
-- against the wrong type: a GUID partition exists only after the switch.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_project_deleted(p_partition text)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
DECLARE
    v_closed text;
    v_type   text;
    v_found  boolean;
BEGIN
    IF p_partition IS NULL THEN
        RETURN false;
    END IF;
    IF to_regclass('centry.project_deletions') IS NULL OR to_regclass('centry.project') IS NULL THEN
        RETURN false;
    END IF;
    IF p_partition ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
        -- The nil GUID is the platform, never a project.
        IF p_partition = '00000000-0000-0000-0000-000000000000' THEN
            RETURN false;
        END IF;
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM centry.project_deletions d WHERE d.project_id = $1)'
                ' AND NOT EXISTS (SELECT 1 FROM centry.project p WHERE p.id = $1)'
           INTO v_found USING p_partition::uuid;
        RETURN v_found;
    END IF;
    -- A number partition: a positive id that fits a bigint.
    IF p_partition !~ '^[1-9][0-9]{0,18}$'
       OR (length(p_partition) = 19 AND p_partition > '9223372036854775807') THEN
        RETURN false;
    END IF;
    IF to_regclass('elitea_runtime.security_signal_heads') IS NOT NULL
       AND EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'elitea_runtime.security_signal_heads'::regclass
                      AND attname = 'closed_to' AND NOT attisdropped) THEN
        EXECUTE 'SELECT h.closed_to FROM elitea_runtime.security_signal_heads h WHERE h.partition = $1'
           INTO v_closed USING p_partition;
        IF v_closed IS NOT NULL THEN
            IF v_closed = '00000000-0000-0000-0000-000000000000' THEN
                RETURN true;
            END IF;
            RETURN elitea_runtime.security_signal_project_deleted(v_closed);
        END IF;
    END IF;
    SELECT format_type(a.atttypid, a.atttypmod) INTO v_type
      FROM pg_attribute a
     WHERE a.attrelid = 'centry.project'::regclass AND a.attname = 'id' AND NOT a.attisdropped;
    IF v_type IS NULL OR v_type NOT IN ('bigint', 'integer') THEN
        RETURN false;
    END IF;
    EXECUTE 'SELECT EXISTS (SELECT 1 FROM centry.project_deletions d WHERE d.project_id = $1)'
            ' AND NOT EXISTS (SELECT 1 FROM centry.project p WHERE p.id = $1)'
       INTO v_found USING p_partition::bigint;
    RETURN v_found;
END
$fn$;

-- ── the agents of the old rows ──────────────────────────────────────────────
-- An old row names its agent by number; the switch writes, for each agent of an
-- old partition, the GUID the number became, so that a read by agent GUID finds
-- the old rows too. The rows themselves are not changed. Written once by the
-- switch, never changed.

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_agent_guids (
    project_guid uuid   NOT NULL,
    agent_id     bigint NOT NULL,
    agent_guid   uuid   NOT NULL,
    PRIMARY KEY (project_guid, agent_id)
);
COMMENT ON TABLE elitea_runtime.security_signal_agent_guids IS
    'ADR-0068: the GUID that the number of an agent became, for each project the switch closed an old partition to. Lets a read by agent GUID find the old rows of the ledger.';
CREATE INDEX IF NOT EXISTS security_signal_agent_guids_guid_ix ON elitea_runtime.security_signal_agent_guids (agent_guid);

-- ── the step records of a run ──────────────────────────────────────────────

DO $$
BEGIN
IF to_regclass('elitea_runtime.run_steps') IS NULL THEN
    RAISE NOTICE '0433: run_steps absent, no GUID form of step records';
    RETURN;
END IF;

ALTER TABLE elitea_runtime.run_steps ALTER COLUMN project_id DROP NOT NULL;
ALTER TABLE elitea_runtime.run_steps ADD COLUMN IF NOT EXISTS project_guid uuid;
ALTER TABLE elitea_runtime.run_steps ADD COLUMN IF NOT EXISTS application_guid uuid;
COMMENT ON COLUMN elitea_runtime.run_steps.project_guid IS
    'ADR-0068: the GUID of the project of a step written after the switch. Steps before it have the old number in project_id and no GUID; a new step has no number. Hashed (form v2) as its lower-case text.';
COMMENT ON COLUMN elitea_runtime.run_steps.application_guid IS
    'ADR-0068: the GUID of the agent of a step written after the switch, NULL for a step with none. Steps before it have the old number in application_id.';

-- A step is of one form: the numbers, or the GUIDs. A step of the old form has
-- a project number, a step of the new form a project GUID; the agent likewise.
ALTER TABLE elitea_runtime.run_steps DROP CONSTRAINT IF EXISTS run_steps_id_form;
ALTER TABLE elitea_runtime.run_steps ADD CONSTRAINT run_steps_id_form CHECK (
    ((project_id IS NOT NULL) <> (project_guid IS NOT NULL))
    AND (application_id IS NULL OR application_guid IS NULL)
    AND (project_guid IS NULL OR application_id IS NULL)
    AND (project_id IS NULL OR application_guid IS NULL)) NOT VALID;

-- The sweeps and the console read the steps of a project by age or by chat.
CREATE INDEX IF NOT EXISTS run_steps_content_age_guid
    ON elitea_runtime.run_steps (project_guid, recorded_at)
    WHERE project_guid IS NOT NULL AND content_expired_at IS NULL
      AND (inputs_object_key IS NOT NULL OR outputs_object_key IS NOT NULL);
CREATE INDEX IF NOT EXISTS run_steps_conversation_guid
    ON elitea_runtime.run_steps (project_guid, conversation_uuid)
    WHERE project_guid IS NOT NULL AND conversation_uuid IS NOT NULL;

CREATE OR REPLACE FUNCTION elitea_runtime.run_steps_chained_columns_immutable()
RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
    IF (NEW.id, NEW.run_id, NEW.seq, NEW.step_id, NEW.generation, NEW.project_id, NEW.project_guid,
        NEW.application_id, NEW.application_guid, NEW.release_id, NEW.definition_digest, NEW.kind, NEW.actor,
        NEW.actor_user_id, NEW.conversation_uuid, NEW.node_id, NEW.name, NEW.toolkit_id,
        NEW.started_at, NEW.ended_at, NEW.summary, NEW.retrieval, NEW.cited_step_ids,
        NEW.cited_document_ids, NEW.inputs_digest, NEW.inputs_size, NEW.inputs_original_size,
        NEW.inputs_truncated, NEW.inputs_filtered, NEW.inputs_media_type, NEW.outputs_digest,
        NEW.outputs_size, NEW.outputs_original_size, NEW.outputs_truncated, NEW.outputs_filtered,
        NEW.outputs_media_type, NEW.prev_hash, NEW.hash, NEW.recorded_at, NEW.export_txid)
       IS DISTINCT FROM
       (OLD.id, OLD.run_id, OLD.seq, OLD.step_id, OLD.generation, OLD.project_id, OLD.project_guid,
        OLD.application_id, OLD.application_guid, OLD.release_id, OLD.definition_digest, OLD.kind, OLD.actor,
        OLD.actor_user_id, OLD.conversation_uuid, OLD.node_id, OLD.name, OLD.toolkit_id,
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
END
$$;
