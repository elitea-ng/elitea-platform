-- 0272_monitoring_run_reservation.sql — a monitoring run reserves the turns it
-- may judge, and an agent has at most one running run (ADR-0040 Amendment 1,
-- A1.5 and A1.8; issue 4131).
--
-- reserved_count is the number of judged turns the run took from the project's
-- daily cap when it started, under the project lock. While the run is running
-- the cap counts the reservation, not the judged count, so two starts at the
-- same time cannot spend the same turns twice. The partial unique index is the
-- backstop under it: a second running run of one agent in one mode is refused
-- by the database, whichever server tried to start it.
--
-- Two indexes serve the passes that read by time: the day's cap sums the runs
-- of the UTC day, and the evidence sweeper ages results out by created_at every
-- few minutes for every project. Without them each pass reads every row.
--
-- Additive and idempotent (the mode check is replaced by a wider one).

DO $$
BEGIN
    IF to_regclass('monitoring_runs') IS NULL THEN
        RAISE NOTICE '0272: monitoring_runs absent, nothing to alter';
        RETURN;
    END IF;
    ALTER TABLE monitoring_runs
        ADD COLUMN IF NOT EXISTS reserved_count integer NOT NULL DEFAULT 0 CHECK (reserved_count >= 0);
    -- A Live agent's run is a monitoring run too: the evaluation run it started
    -- is linked by live_eval_run_id and the outcome is the monitoring run's
    -- (ADR-0040 A1.7). The check of 0265 names history and hybrid only.
    ALTER TABLE monitoring_runs DROP CONSTRAINT IF EXISTS monitoring_runs_mode_check;
    ALTER TABLE monitoring_runs ADD CONSTRAINT monitoring_runs_mode_check
        CHECK (mode IN ('live', 'history', 'hybrid'));
    CREATE UNIQUE INDEX IF NOT EXISTS monitoring_runs_one_running_per_agent
        ON monitoring_runs (application_id) WHERE status = 'running';
    CREATE INDEX IF NOT EXISTS monitoring_runs_created_idx ON monitoring_runs (created_at);
    CREATE INDEX IF NOT EXISTS monitoring_turn_results_created_idx ON monitoring_turn_results (created_at);
END
$$;
