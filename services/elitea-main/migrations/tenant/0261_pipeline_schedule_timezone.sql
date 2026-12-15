-- 0261_pipeline_schedule_timezone.sql — a time zone for each pipeline schedule
-- (issue 3782).
--
-- `pipeline_schedules.cron` was always evaluated in UTC, so "0 9 * * *" meant
-- 09:00 UTC whatever the person who typed it had in mind. `timezone` is an IANA
-- zone name ("Europe/Berlin"). NULL means UTC: every row that exists today has
-- no zone, so its behaviour does not change by one second.
--
-- The name is validated by the API with Go's time.LoadLocation when the
-- schedule is saved; the column only refuses an empty string, because a zone
-- database is not something SQL can check. The scheduler treats a name it can no longer
-- load (a zone removed from the IANA database) as UTC rather than as a reason
-- to stop firing.
--
-- Idempotent and guarded on the table like 0159: a fixture tenant schema that
-- has not run 0133 has no table to alter.
DO $$
BEGIN
    IF to_regclass('pipeline_schedules') IS NOT NULL THEN
        ALTER TABLE pipeline_schedules ADD COLUMN IF NOT EXISTS timezone varchar(64) NULL;

        ALTER TABLE pipeline_schedules DROP CONSTRAINT IF EXISTS pipeline_schedules_timezone_check;
        ALTER TABLE pipeline_schedules
            ADD CONSTRAINT pipeline_schedules_timezone_check
            CHECK (timezone IS NULL OR length(timezone) > 0);

        COMMENT ON COLUMN pipeline_schedules.timezone IS
            'IANA time zone the cron is evaluated in. NULL means UTC (issue 3782).';
    END IF;
END
$$;
