-- 0309_security_signal_project_deletion.sql — a recorded project deletion
-- admits the delete of that project's security signal partition (ADR-0058
-- decision 7 "Project deletion" and decision 4 "Ledger", story E0.16a,
-- issue 2562).
--
-- 1. elitea_runtime.security_signal_project_deleted(partition) is true when
--    the partition is a project's (never the platform partition '0'), a
--    row of centry.project_deletions (0161) records that project's deletion
--    AND no centry.project row exists for the id. The deciding transaction
--    of Deprovision deletes the project row and inserts the journal row
--    together, so the test is true as soon as the project is gone, not
--    after the slow cleanup steps (completed_at is not read). An id can come
--    back: while a centry.project row exists for it (a project created again
--    with that id), the test is false, whatever the journal says. A database
--    without either table admits nothing.
--
-- 2. elitea_runtime.security_signal_row_deletable(partition, epoch), which
--    the DELETE trigger of 0294 asks for every row, is replaced with the
--    same cases as 0308 plus this one, in this order:
--      - E0.7c (0308): an epoch an active legal hold pins is never deleted
--        (security_signal_epoch_pinned: a project hold on the project, an
--        agent hold in it, or a user hold whose person has a row in the
--        epoch);
--      - E0.16a (this file): every other row of a deleted project's
--        partition, of any epoch, open or closed, expired or not;
--      - E0.7a2 (0304, kept as it was): a closed epoch whose newest row is
--        older than the security_signal maximum. Only this case needs the
--        retention_policy table; a database without it still refuses it.
--    A DELETE of the same rows without the journal row, or for a project
--    whose row still exists, is refused by the trigger as before.
--
-- 3. elitea_runtime.security_signal_head_deletable(partition), which the
--    head guard of 0294 asks before a head row is deleted (created there
--    returning false), admits the head of a deleted project's partition once
--    no ledger row of that partition is left. A partition a hold keeps
--    (partly or whole) keeps its head, so the held rows still verify
--    against it.
--
-- 4. An index on elitea_runtime.security_signal_counters (project_id) (0298),
--    for the elitea-scheduler pass that deletes a deleted project's
--    counters; skipped where the counters table is absent.
--
-- The elitea-scheduler (internal/securitysignalretention) runs the deletion
-- in bounded batches and asks the same functions; the triggers stay the
-- authority. Its windows, counters, references and reviews go with the
-- partition (references cascade from their signal or window). Sending the
-- final checkpoint with the status deleted first is E0.16b (issue 2642).
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file. No
-- permission, no table.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_project_deleted(p_partition text)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
DECLARE
    v_project bigint;
BEGIN
    -- A project partition only: a positive id that fits a bigint.
    IF p_partition IS NULL OR p_partition !~ '^[1-9][0-9]{0,18}$'
       OR (length(p_partition) = 19 AND p_partition > '9223372036854775807') THEN
        RETURN false;
    END IF;
    IF to_regclass('centry.project_deletions') IS NULL OR to_regclass('centry.project') IS NULL THEN
        RETURN false;
    END IF;
    v_project := p_partition::bigint;
    RETURN EXISTS (SELECT 1 FROM centry.project_deletions AS d WHERE d.project_id = v_project)
       AND NOT EXISTS (SELECT 1 FROM centry.project AS p WHERE p.id = v_project);
END
$fn$;

CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_row_deletable(p_partition text, p_epoch bigint)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    -- E0.7c: an epoch an active legal hold pins is never deleted.
    IF elitea_runtime.security_signal_epoch_pinned(p_partition, p_epoch) THEN
        RETURN false;
    END IF;
    -- E0.16a: a recorded project deletion admits the whole partition.
    IF elitea_runtime.security_signal_project_deleted(p_partition) THEN
        RETURN true;
    END IF;
    -- E0.7a2 (0304, kept as it was). Without the policy table nothing
    -- expires.
    IF to_regclass('elitea_runtime.retention_policy') IS NULL THEN
        RETURN false;
    END IF;
    RETURN EXISTS (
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
                 LIMIT 1) < now() - make_interval(days => p.max_age_days));
END
$fn$;

CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_head_deletable(p_partition text)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    IF to_regclass('elitea_runtime.security_signals') IS NULL THEN
        RETURN false;
    END IF;
    RETURN elitea_runtime.security_signal_project_deleted(p_partition)
       AND NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS s
                        WHERE s.partition = p_partition);
END
$fn$;

DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signal_counters') IS NULL THEN
        RETURN;
    END IF;
    CREATE INDEX IF NOT EXISTS security_signal_counters_project_idx
        ON elitea_runtime.security_signal_counters (project_id);
END
$$;
