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
-- Additive and idempotent.

DO $$
BEGIN
    IF to_regclass('monitoring_runs') IS NULL THEN
        RAISE NOTICE '0272: monitoring_runs absent, nothing to alter';
        RETURN;
    END IF;
    ALTER TABLE monitoring_runs
        ADD COLUMN IF NOT EXISTS reserved_count integer NOT NULL DEFAULT 0 CHECK (reserved_count >= 0);
    CREATE UNIQUE INDEX IF NOT EXISTS monitoring_runs_one_running_per_agent
        ON monitoring_runs (application_id) WHERE status = 'running';
END
$$;
