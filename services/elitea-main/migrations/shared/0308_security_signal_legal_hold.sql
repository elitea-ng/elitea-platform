-- 0308_security_signal_legal_hold.sql — a legal hold pins the security
-- signal epochs that hold a row it covers (ADR-0058 decision 7 "Legal hold
-- on a surrogate subject" and decision 4 "Ledger", story E0.7c, issue 2333).
--
-- The holds are the existing rows of elitea_runtime.legal_holds (0195):
-- scope project, agent or user, active while released_at IS NULL. Nothing
-- about how a hold is placed, released, permitted or audited changes.
--
-- 1. Hold keys on the ledger. The ledger never stores a user id, and its
--    queryable columns named no person and no agent, so a hold could only
--    find its rows by decoding every chained form. Five nullable columns
--    repeat values of the chained form:
--
--      actor_surrogate   actor.id when actor.type is user or principal
--      target_surrogate  target.id when target.type is user or principal
--      author_surrogate  signal.provenance.author
--      agent_id          target.id when target.type is application
--      actor_agent_id    actor.id when actor.type is agent
--
--    (a surrogate in its lower-case hyphenated uuid form, an id a positive
--    decimal of at most 18 digits; anything else is NULL). Main fills them
--    at insert from the same entry (internal/securitysignal/hold.go, the
--    same rule), and the verifier checks that they agree with the form.
--    elitea_runtime.security_signal_hold_keys(canonical) is the rule in
--    SQL: this file backfills stored rows with it, and a BEFORE INSERT
--    trigger applies it to a row inserted with all five NULL, so a row
--    appended by an elitea-main replica older than this migration (during a
--    rolling upgrade) is never invisible to a hold. An epoch link row
--    (chain.epoch_link) names nobody and keeps all five NULL. Each column
--    has a partial index (column, partition, epoch), so the pin test is an
--    index probe per active hold and never a scan of an epoch. A trigger of
--    their own refuses any later change to them. A corpus without the
--    ledger (0294) skips the columns, their indexes and the triggers.
--
-- 2. elitea_runtime.security_signal_epoch_pinned(partition, epoch) is true
--    when an active hold covers a row of the epoch:
--      - a project hold on the partition's project (never the platform
--        partition '0', whose project id 0 no hold can name);
--      - an agent hold whose project is the partition's and whose agent is
--        the agent_id or actor_agent_id of a row of the epoch;
--      - a user hold whose user maps, through
--        elitea_runtime.security_signal_subjects, to a surrogate that is the
--        actor, target or author surrogate of a row of the epoch. An
--        erasure-pending mapping (E0.7d1) still resolves here: it is kept
--        for exactly this. A user hold placed after the mapping row was
--        deleted (the person is already erased) resolves to nothing.
--    Pinning is evaluated on every call and never cached: a hold placed
--    after the epoch closed pins it, a release unpins it. With no active
--    hold at all it costs one probe of legal_holds. It is
--    security_signal_epoch_held(partition, epoch, false); with true the same
--    test also counts released holds (the verifier's question, below).
--
-- 3. elitea_runtime.security_signal_row_deletable(partition, epoch), which
--    the DELETE trigger of 0294 asks for every row, keeps the E0.7a2 case of
--    0304 (a closed epoch whose newest row is older than the
--    security_signal maximum) and refuses a pinned epoch before it. The
--    elitea-scheduler epoch sweeper asks the same functions; the trigger
--    stays the authority. Project deletion (E0.16a, issue 2562) adds its
--    case to the same function later and uses the same pin test.
--
-- Idempotent: a rerun finds no row left to backfill (the insert trigger
-- fills every new one). No BEGIN/COMMIT: the ledgered runner wraps the
-- file. The indexes are built in the runner's transaction (never
-- CONCURRENTLY); the ledger is young, so the backfill and the builds are
-- short.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

-- The derivation rule. A form that is not a JSON object names nobody.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_hold_keys(
    p_canonical bytea,
    OUT actor_surrogate uuid, OUT target_surrogate uuid, OUT author_surrogate uuid,
    OUT agent_id bigint, OUT actor_agent_id bigint)
LANGUAGE plpgsql IMMUTABLE AS $fn$
DECLARE
    d jsonb;
BEGIN
    IF p_canonical IS NULL OR octet_length(p_canonical) < 2 OR get_byte(p_canonical, 0) <> 123 THEN
        RETURN;
    END IF;
    d := convert_from(p_canonical, 'UTF8')::jsonb;
    IF jsonb_typeof(d) <> 'object' THEN
        RETURN;
    END IF;
    SELECT CASE WHEN d->'actor'->>'type' IN ('user', 'principal')
                     AND d->'actor'->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                    THEN (d->'actor'->>'id')::uuid END,
               CASE WHEN d->'target'->>'type' IN ('user', 'principal')
                     AND d->'target'->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                    THEN (d->'target'->>'id')::uuid END,
               CASE WHEN d->'signal'->'provenance'->>'author' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                    THEN (d->'signal'->'provenance'->>'author')::uuid END,
               CASE WHEN d->'target'->>'type' = 'application'
                     AND d->'target'->>'id' ~ '^[1-9][0-9]{0,17}$'
                    THEN (d->'target'->>'id')::bigint END,
               CASE WHEN d->'actor'->>'type' = 'agent'
                     AND d->'actor'->>'id' ~ '^[1-9][0-9]{0,17}$'
                    THEN (d->'actor'->>'id')::bigint END
      INTO actor_surrogate, target_surrogate, author_surrogate, agent_id, actor_agent_id;
END
$fn$;

-- The columns, their backfill and their indexes, only where the ledger
-- exists. The backfill runs before the triggers below exist. Only rows
-- with every key NULL are read, so a rerun reads nothing it already filled.
DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signals') IS NULL THEN
        RAISE NOTICE '0308: security_signals absent, no legal hold columns to add';
        RETURN;
    END IF;

    ALTER TABLE elitea_runtime.security_signals
        ADD COLUMN IF NOT EXISTS actor_surrogate  uuid,
        ADD COLUMN IF NOT EXISTS target_surrogate uuid,
        ADD COLUMN IF NOT EXISTS author_surrogate uuid,
        ADD COLUMN IF NOT EXISTS agent_id         bigint CHECK (agent_id IS NULL OR agent_id > 0),
        ADD COLUMN IF NOT EXISTS actor_agent_id   bigint CHECK (actor_agent_id IS NULL OR actor_agent_id > 0);

    UPDATE elitea_runtime.security_signals AS s
       SET actor_surrogate  = k.actor_surrogate,
           target_surrogate = k.target_surrogate,
           author_surrogate = k.author_surrogate,
           agent_id         = k.agent_id,
           actor_agent_id   = k.actor_agent_id
      FROM (
            SELECT r.id, (elitea_runtime.security_signal_hold_keys(r.canonical)).*
              FROM elitea_runtime.security_signals AS r
             WHERE r.signal_type <> 'chain.epoch_link'
               AND r.actor_surrogate IS NULL AND r.target_surrogate IS NULL
               AND r.author_surrogate IS NULL AND r.agent_id IS NULL
               AND r.actor_agent_id IS NULL
           ) AS k
     WHERE s.id = k.id
       AND (k.actor_surrogate IS NOT NULL OR k.target_surrogate IS NOT NULL
            OR k.author_surrogate IS NOT NULL OR k.agent_id IS NOT NULL
            OR k.actor_agent_id IS NOT NULL);

    CREATE INDEX IF NOT EXISTS security_signals_hold_actor_surrogate
        ON elitea_runtime.security_signals (actor_surrogate, partition, epoch)
        WHERE actor_surrogate IS NOT NULL;
    CREATE INDEX IF NOT EXISTS security_signals_hold_target_surrogate
        ON elitea_runtime.security_signals (target_surrogate, partition, epoch)
        WHERE target_surrogate IS NOT NULL;
    CREATE INDEX IF NOT EXISTS security_signals_hold_author_surrogate
        ON elitea_runtime.security_signals (author_surrogate, partition, epoch)
        WHERE author_surrogate IS NOT NULL;
    CREATE INDEX IF NOT EXISTS security_signals_hold_agent
        ON elitea_runtime.security_signals (agent_id, partition, epoch)
        WHERE agent_id IS NOT NULL;
    CREATE INDEX IF NOT EXISTS security_signals_hold_actor_agent
        ON elitea_runtime.security_signals (actor_agent_id, partition, epoch)
        WHERE actor_agent_id IS NOT NULL;
END
$$;

-- A row inserted with every hold key NULL gets them from its form: an
-- older elitea-main writes none, and a current one writes NULL only when
-- the form names nobody, which this confirms.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signals_hold_keys_fill()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.signal_type <> 'chain.epoch_link'
       AND NEW.actor_surrogate IS NULL AND NEW.target_surrogate IS NULL
       AND NEW.author_surrogate IS NULL AND NEW.agent_id IS NULL
       AND NEW.actor_agent_id IS NULL THEN
        SELECT k.actor_surrogate, k.target_surrogate, k.author_surrogate, k.agent_id, k.actor_agent_id
          INTO NEW.actor_surrogate, NEW.target_surrogate, NEW.author_surrogate, NEW.agent_id, NEW.actor_agent_id
          FROM elitea_runtime.security_signal_hold_keys(NEW.canonical) AS k;
    END IF;
    RETURN NEW;
END
$$;

-- The hold keys are written once, with the row: a trigger of their own (so
-- a re-run of 0294, which restates its append-only function, never undoes
-- it) refuses any UPDATE that changes one.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signals_hold_keys_immutable()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.actor_surrogate, NEW.target_surrogate, NEW.author_surrogate, NEW.agent_id, NEW.actor_agent_id)
       IS DISTINCT FROM
       (OLD.actor_surrogate, OLD.target_surrogate, OLD.author_surrogate, OLD.agent_id, OLD.actor_agent_id) THEN
        RAISE EXCEPTION 'security signals are append-only'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END
$$;

DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signals') IS NULL THEN
        RETURN;
    END IF;
    DROP TRIGGER IF EXISTS security_signals_hold_keys_fill ON elitea_runtime.security_signals;
    CREATE TRIGGER security_signals_hold_keys_fill
        BEFORE INSERT ON elitea_runtime.security_signals
        FOR EACH ROW EXECUTE FUNCTION elitea_runtime.security_signals_hold_keys_fill();
    DROP TRIGGER IF EXISTS security_signals_hold_keys_immutable ON elitea_runtime.security_signals;
    CREATE TRIGGER security_signals_hold_keys_immutable
        BEFORE UPDATE ON elitea_runtime.security_signals
        FOR EACH ROW EXECUTE FUNCTION elitea_runtime.security_signals_hold_keys_immutable();
END
$$;

-- The hold test. p_released false: an ACTIVE hold covers a row of the
-- epoch (the pin). p_released true: any hold, active or released, does;
-- elitea-main's verifier asks that to tell an epoch cut short by a sweep
-- stopped at a hold from one cut short by anything else.
CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_epoch_held(p_partition text, p_epoch bigint, p_released boolean)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
DECLARE
    v_project bigint;
BEGIN
    -- Without the holds table no hold exists.
    IF to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    IF p_partition IS NULL OR p_partition !~ '^(0|[1-9][0-9]{0,18})$' THEN
        RETURN false;
    END IF;
    -- The common case: no active hold at all, one index probe.
    IF NOT p_released AND NOT EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds WHERE released_at IS NULL) THEN
        RETURN false;
    END IF;
    v_project := p_partition::bigint;
    -- A project or agent hold names a project id above 0, so neither ever
    -- pins the platform partition.
    IF v_project > 0 AND EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds AS lh
         WHERE (lh.released_at IS NULL OR p_released)
           AND lh.scope = 'project'
           AND lh.project_id = v_project) THEN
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

CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_epoch_pinned(p_partition text, p_epoch bigint)
RETURNS boolean LANGUAGE sql STABLE AS $fn$
    SELECT elitea_runtime.security_signal_epoch_held(p_partition, p_epoch, false)
$fn$;

CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_row_deletable(p_partition text, p_epoch bigint)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    -- Without the policy table nothing is deletable: refuse cleanly.
    IF to_regclass('elitea_runtime.retention_policy') IS NULL THEN
        RETURN false;
    END IF;
    RETURN CASE
        -- E0.7c: an epoch an active legal hold pins is never deleted.
        WHEN elitea_runtime.security_signal_epoch_pinned(p_partition, p_epoch)
            THEN false
        -- E0.7a2 (0304, kept as it was): a closed epoch whose newest row is
        -- older than the maximum.
        WHEN EXISTS (
            SELECT 1
              FROM elitea_runtime.security_signal_heads AS h
              JOIN elitea_runtime.retention_policy AS p
                ON p.data_class = 'security_signal' AND p.scope = 'platform'
             WHERE h.partition = p_partition
               AND p_epoch < h.epoch
               AND p.max_age_days IS NOT NULL
               AND (SELECT s.recorded_at
                      FROM elitea_runtime.security_signals AS s
                     WHERE s.partition = p_partition AND s.epoch = p_epoch
                     ORDER BY s.partition_seq DESC
                     LIMIT 1) < now() - make_interval(days => p.max_age_days))
            THEN true
        ELSE false
    END;
END
$fn$;
