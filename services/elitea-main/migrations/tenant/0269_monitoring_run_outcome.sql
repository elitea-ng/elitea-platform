-- 0269_monitoring_run_outcome.sql — the outcome of a monitoring run
-- (ADR-0040 Amendment 1, A1.6 "Status"; issue 4129).
--
-- monitoring_runs.outcome is the status the list of watched agents shows for a
-- finished run: `failed` when an aggregate dimension missed its target,
-- `warning` when every target was met and the headline score fell at least 10
-- points against the previous run of the same mode, `passed` otherwise. NULL
-- for a run that has not finished or that ended without a score. It is set by
-- the run that finishes (story 3); the list reads it and never computes it.
-- Additive and idempotent. No permission. No BEGIN/COMMIT.

DO $$
BEGIN
    ALTER TABLE monitoring_runs ADD COLUMN IF NOT EXISTS outcome varchar(16) NULL;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                   WHERE conname = 'monitoring_runs_outcome_check'
                     AND conrelid = 'monitoring_runs'::regclass) THEN
        ALTER TABLE monitoring_runs ADD CONSTRAINT monitoring_runs_outcome_check
            CHECK (outcome IS NULL OR outcome IN ('passed', 'warning', 'failed'));
    END IF;
END
$$;
