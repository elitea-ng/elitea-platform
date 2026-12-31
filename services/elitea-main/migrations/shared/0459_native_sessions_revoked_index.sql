-- 0459_native_sessions_revoked_index.sql — the index of long-revoked devices
-- for the native sign-in retention sweeper (ADR-0078, issue 4877). A file of
-- its own, after 0458, so the lock of one table is not held during the build of
-- the other.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file. Plain CREATE INDEX; it blocks writes to the table while it builds (see
-- the upgrade note), and gives up after 5 seconds if it cannot get its lock.

SELECT set_config('lock_timeout', '5s', true);

DO $migration$
BEGIN
    -- An interrupted CREATE INDEX CONCURRENTLY leaves an INVALID index that
    -- IF NOT EXISTS would accept. It is dropped and built again.
    IF EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass('elitea_auth.native_sessions_revoked_idx') AND NOT indisvalid) THEN
        DROP INDEX elitea_auth.native_sessions_revoked_idx;
    END IF;
END
$migration$;

CREATE INDEX IF NOT EXISTS native_sessions_revoked_idx
    ON elitea_auth.native_sessions (revoked_at) WHERE revoked_at IS NOT NULL;
