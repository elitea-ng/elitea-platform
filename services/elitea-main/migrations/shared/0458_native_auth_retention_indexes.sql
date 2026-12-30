-- 0458_native_auth_retention_indexes.sql — indexes for the native sign-in
-- retention sweeper (ADR-0078, issue 4877).
--
-- The sweeper deletes consumed refresh tokens (consumed_at IS NOT NULL) and
-- long-revoked devices (revoked_at IS NOT NULL). The indexes of 0141 cover the
-- other side of both columns (revoked_at IS NULL), so each pass read the whole
-- table. Partial: only the rows the sweeper looks for are indexed, which is the
-- smaller part of each table.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file. Plain CREATE INDEX; it blocks writes to the table while it builds (see
-- the upgrade note), and gives up after 5 seconds if it cannot get its lock.

SELECT set_config('lock_timeout', '5s', true);

CREATE INDEX IF NOT EXISTS native_refresh_tokens_consumed_idx
    ON elitea_auth.native_refresh_tokens (consumed_at) WHERE consumed_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS native_sessions_revoked_idx
    ON elitea_auth.native_sessions (revoked_at) WHERE revoked_at IS NOT NULL;
