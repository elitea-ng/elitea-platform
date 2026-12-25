-- 0277_inbound_webhook_limits_and_run_version.sql: the limit of runs that wait
-- for an approval, and the version and release of each run (ADR-0069 decision
-- 8 and 11; story 8 of epic 4546, issue 4557).
--
--   inbound_webhooks.max_waiting_approval
--       The most runs of this webhook that may wait for an approval at the
--       same time. NULL takes the platform default. max_in_flight and
--       max_per_window (tenant 0272) are the other two limits a webhook can set
--       for itself. None of them can pass the ceiling of the platform (the
--       approvals section), and the check reads the transcript of the runs.
--   inbound_webhook_deliveries.version_id
--       The version the run executed. For a release it is the version row the
--       release was published as. Empty when the delivery started no run.
--   inbound_webhook_deliveries.release_id
--       The release the run executed (elitea_lifecycle.application_releases),
--       when it executed one. Empty for a run of a version that is not a release.
--
-- The two id columns are references to objects that are numbers until the
-- switch (issue 4476); they are listed in id_columns.json, and the switch
-- converts them with the others. No foreign key: a version or a release can be
-- deleted, and the delivery list is a record of what happened.
--
-- IDEMPOTENT. No permission. No BEGIN/COMMIT.

ALTER TABLE inbound_webhooks
    ADD COLUMN IF NOT EXISTS max_waiting_approval integer;

ALTER TABLE inbound_webhooks DROP CONSTRAINT IF EXISTS inbound_webhooks_limits_check;
ALTER TABLE inbound_webhooks
    ADD CONSTRAINT inbound_webhooks_limits_check
        CHECK ((max_in_flight IS NULL OR max_in_flight > 0)
           AND (max_per_window IS NULL OR max_per_window > 0)
           AND (max_waiting_approval IS NULL OR max_waiting_approval > 0));

ALTER TABLE inbound_webhook_deliveries
    ADD COLUMN IF NOT EXISTS version_id integer,
    ADD COLUMN IF NOT EXISTS release_id bigint;

COMMENT ON COLUMN inbound_webhook_deliveries.version_id IS
    'The version the run of this delivery executed (for a release, the version row it was published as). NULL when no run started.';
COMMENT ON COLUMN inbound_webhook_deliveries.release_id IS
    'The release the run of this delivery executed. NULL when the run executed no release.';
