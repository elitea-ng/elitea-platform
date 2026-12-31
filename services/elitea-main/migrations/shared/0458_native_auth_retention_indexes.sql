-- 0458_native_auth_retention_indexes.sql — indexes for the native sign-in
-- retention sweeper (ADR-0078, issue 4877).
--
-- The sweeper deletes consumed refresh tokens (consumed_at IS NOT NULL) and
-- long-revoked devices (revoked_at IS NOT NULL). The indexes of 0141 cover the
-- other side of both columns, so each pass read the whole table. Partial: only
-- the rows the sweeper looks for are indexed. This file builds the index of the
-- refresh tokens; 0459 builds the one of the sessions, so the lock on one table
-- is not held while the other index builds.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file. Plain CREATE INDEX; it blocks writes to the table while it builds (see
-- the upgrade note), and gives up after 5 seconds if it cannot get its lock.

SELECT set_config('lock_timeout', '5s', true);

DO $migration$
BEGIN
    -- An interrupted CREATE INDEX CONCURRENTLY leaves an INVALID index that
    -- IF NOT EXISTS would accept. It is dropped and built again.
    IF EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass('elitea_auth.native_refresh_tokens_consumed_idx') AND NOT indisvalid) THEN
        DROP INDEX elitea_auth.native_refresh_tokens_consumed_idx;
    END IF;
END
$migration$;

CREATE INDEX IF NOT EXISTS native_refresh_tokens_consumed_idx
    ON elitea_auth.native_refresh_tokens (consumed_at) WHERE consumed_at IS NOT NULL;
