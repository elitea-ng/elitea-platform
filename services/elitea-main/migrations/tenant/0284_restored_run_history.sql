-- 0284_restored_run_history.sql — the run history that a project restore brings
-- back (issue 3920, category run_history).
--
-- The rows are HISTORY ONLY. Nothing reads this table to run, resume, retry, bill
-- or count anything: it is not the execution kernel, the eval runtime, the
-- schedule table, the usage ledger or the budget counters. A restored run is a
-- line that says "this was run in the source project, with this result". The
-- only reader is the history list of the project (listRestoredRuns).
--
-- No person is named: the restore job says who restored, and erasing a person
-- never has to touch this table. The table goes with the project (the tenant
-- schema is dropped with it). The live run tables carry no retention class, so
-- the restored lines follow the lifetime of the project too.
--
-- No id of the source is kept. `application_id` is the id of the restored agent
-- (made by the same restore), without a foreign key, so deleting the agent does
-- not delete its past. The text columns went through the secret scanner when the
-- backup was made and again when the restore read them.
--
-- Additive and idempotent. No BEGIN/COMMIT. A fixture tenant needs nothing else.

SELECT set_config('lock_timeout', '5s', true);

CREATE TABLE IF NOT EXISTS restored_run_history (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    kind varchar(16) NOT NULL,
    application_id uuid,
    title varchar(512) NOT NULL DEFAULT '',
    status varchar(32) NOT NULL DEFAULT '',
    origin varchar(32) NOT NULL DEFAULT '',
    started_at timestamptz,
    finished_at timestamptz,
    score double precision,
    progress_done integer,
    progress_total integer,
    error_text text NOT NULL DEFAULT '',
    restored_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT restored_run_history_kind_check CHECK (kind IN ('pipeline_run', 'eval_run'))
);

CREATE INDEX IF NOT EXISTS restored_run_history_listing_idx
    ON restored_run_history (restored_at DESC, id);

COMMENT ON TABLE restored_run_history IS
    'Issue 3920: run history brought back by a project restore. History only: nothing runs, resumes, retries, bills or counts from it.';
