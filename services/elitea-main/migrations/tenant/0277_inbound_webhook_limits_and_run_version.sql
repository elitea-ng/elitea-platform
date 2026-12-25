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
-- The two id columns are references to objects. THEY TAKE THE TYPE THAT THE
-- REFERENCED ID HAS IN THIS DATABASE NOW, read from the catalog: the switch to
-- GUIDs (issue 4476, ADR-0068) runs once, and a migration that runs after it
-- finds the ids already uuid, with nothing left to convert its columns. Before
-- the switch the type is integer or bigint, the columns are listed in
-- id_columns.json, and the switch converts them with the others. After it the
-- type is uuid. version_id takes the type of inbound_webhooks.version_id;
-- release_id takes the type of elitea_lifecycle.application_releases.id (a
-- database that has no such table has no release to point at and has never been
-- switched: it takes bigint). A type that is neither a number nor uuid stops the
-- migration. No foreign key: a version or a release can be deleted, and the
-- delivery list is a record of what happened.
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

DO $$
DECLARE
    v_version_type text;
    v_release_type text;
    v_release_rel  regclass := to_regclass('elitea_lifecycle.application_releases');
BEGIN
    SELECT format_type(a.atttypid, a.atttypmod) INTO v_version_type
      FROM pg_attribute AS a
     WHERE a.attrelid = to_regclass(quote_ident(current_schema()) || '.inbound_webhooks')
       AND a.attname = 'version_id' AND a.attnum > 0 AND NOT a.attisdropped;
    IF v_release_rel IS NULL THEN
        v_release_type := 'bigint';
    ELSE
        SELECT format_type(a.atttypid, a.atttypmod) INTO v_release_type
          FROM pg_attribute AS a
         WHERE a.attrelid = v_release_rel AND a.attname = 'id' AND a.attnum > 0 AND NOT a.attisdropped;
    END IF;
    IF v_version_type IS NULL OR v_version_type NOT IN ('smallint', 'integer', 'bigint', 'uuid') THEN
        RAISE EXCEPTION '0277: inbound_webhooks.version_id has the type %, which is neither a number nor uuid', v_version_type;
    END IF;
    IF v_release_type IS NULL OR v_release_type NOT IN ('smallint', 'integer', 'bigint', 'uuid') THEN
        RAISE EXCEPTION '0277: elitea_lifecycle.application_releases.id has the type %, which is neither a number nor uuid', v_release_type;
    END IF;
    EXECUTE format('ALTER TABLE inbound_webhook_deliveries ADD COLUMN IF NOT EXISTS version_id %s', v_version_type);
    EXECUTE format('ALTER TABLE inbound_webhook_deliveries ADD COLUMN IF NOT EXISTS release_id %s', v_release_type);
END
$$;

COMMENT ON COLUMN inbound_webhook_deliveries.version_id IS
    'The version the run of this delivery executed (for a release, the version row it was published as). NULL when no run started.';
COMMENT ON COLUMN inbound_webhook_deliveries.release_id IS
    'The release the run of this delivery executed. NULL when the run executed no release.';
