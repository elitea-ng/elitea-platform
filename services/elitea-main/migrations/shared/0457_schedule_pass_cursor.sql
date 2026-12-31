-- 0457_schedule_pass_cursor.sql — where the next pipeline schedule pass starts
-- (ADR-0078, issue 4875).
--
-- pipeline.schedule.scan.v1 visits the tenant schemas in name order and stops
-- after 256 due schedules. A run that the platform refuses is never stamped
-- (last_run moves only on a dispatch), so it stays due, and a pass that always
-- started at the first tenant could spend all of its 256 on the same tenants
-- for ever. The pass now remembers where it stopped:
--
--   elitea_runtime.schedule_pass_cursors
--     job_id        the job (pipeline.schedule.scan.v1).
--     after_schema  the name of the last tenant schema the pass finished; the
--                   next pass starts with the first schema after it and wraps
--                   around. No row means "start at the beginning", which is what
--                   every pass did before. The row is removed when a pass visits
--                   every tenant.
--
-- The cursor is a hint, never a fact the money or the schedules depend on: a
-- lost or unreadable row makes the next pass start at the beginning. The table
-- has no id column that names an object. Additive and idempotent. No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

CREATE TABLE IF NOT EXISTS elitea_runtime.schedule_pass_cursors (
    job_id       text        PRIMARY KEY,
    after_schema text        NOT NULL,
    updated_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT schedule_pass_cursors_job_length CHECK (octet_length(job_id) BETWEEN 1 AND 128),
    CONSTRAINT schedule_pass_cursors_schema_length CHECK (octet_length(after_schema) BETWEEN 1 AND 128)
);

COMMENT ON TABLE elitea_runtime.schedule_pass_cursors IS
    'ADR-0078: where the next pipeline schedule pass starts (the last tenant schema it finished). Absent row: the beginning.';
