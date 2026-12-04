-- 0304_security_signal_epoch_retention.sql — retention of the security
-- signal ledger by whole epochs (ADR-0058 decision 4 "Ledger" and decision 7
-- "Retention", story E0.7a2, issue 2631).
--
-- 1. elitea_runtime.security_signal_row_deletable(partition, epoch), which
--    the DELETE trigger of 0294 asks for every row, gains its first case
--    that admits: the epoch is CLOSED (below the partition head's epoch) and
--    EXPIRED (its newest row, the one with the highest partition_seq, was
--    recorded before now() minus the security_signal maximum of the platform
--    retention row). A NULL maximum (keep forever), a missing policy row or
--    a missing head admits nothing, and so does a database without the
--    retention_policy table. The open epoch is never deletable,
--    whatever its age. recorded_at is the ledger's own time column, set by
--    the database under the partition head lock, so the highest
--    partition_seq of an epoch is its newest row.
--
--    The cases stay in one CASE so later stories add theirs: a legal hold
--    pins its epochs (E0.7c, issue 2333, a refusal placed before this case)
--    and a recorded project deletion admits a whole partition (E0.16a, issue
--    2562). Until E0.7c no epoch is held. The trigger itself is not
--    rewritten.
--
-- 2. The seeded platform row of security_signal (0300: keep forever, min 30)
--    moves to the ADR-0058 default of 400 days when no administrator saved
--    it (updated_by IS NULL) and it still keeps forever. A saved row is
--    never changed. The elitea-scheduler epoch sweeper reads this row
--    whether or not it was saved.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_row_deletable(p_partition text, p_epoch bigint)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    -- Without the policy table nothing is deletable: refuse cleanly.
    IF to_regclass('elitea_runtime.retention_policy') IS NULL THEN
        RETURN false;
    END IF;
    RETURN CASE
        -- E0.7a2: a closed epoch whose newest row is older than the maximum.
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

DO $$
BEGIN
    IF to_regclass('elitea_runtime.retention_policy') IS NULL THEN
        RAISE NOTICE '0304: retention_policy absent, no security_signal seed to move';
        RETURN;
    END IF;
    UPDATE elitea_runtime.retention_policy
       SET max_age_days = 400
     WHERE data_class = 'security_signal'
       AND scope = 'platform'
       AND updated_by IS NULL
       AND max_age_days IS NULL;
END
$$;
