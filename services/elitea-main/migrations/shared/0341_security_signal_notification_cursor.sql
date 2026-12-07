-- 0341_security_signal_notification_cursor.sql — the high-water mark of the
-- security signal notification dispatcher and the index its poll reads
-- (ADR-0058 decision 9, story E5.6b, issue 2671).
--
--   elitea_runtime.security_signal_notification_cursor
--       One row (id 1): the recorded_at of the newest ledger row the
--       delivery engine (internal/securitysignal/notify, dispatch.go) has
--       read. A pass reads the committed rows from this mark minus an
--       overlap, so a row whose transaction committed late is still read;
--       the delivery rows of shared 0338 make a row read twice send nothing
--       twice. The row is seeded at the time this migration runs, so the
--       signals already in the ledger on upgrade are not notified: they are
--       in the console and the export, and a burst of old notifications
--       would bury the new ones. No column can hold a user id.
--
--   security_signals_recorded_id
--       The poll reads the ledger in (recorded_at, id) order after a
--       position; without the index every pass, every five seconds, would
--       scan the ledger. A corpus without the ledger (0294) skips it, as
--       0338 skips its index.
--
-- No permission, no grant. Idempotent. No BEGIN/COMMIT: the ledgered runner
-- wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_notification_cursor (
    id          smallint PRIMARY KEY CHECK (id = 1),
    high_water  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT clock_timestamp()
);

INSERT INTO elitea_runtime.security_signal_notification_cursor (id, high_water)
VALUES (1, clock_timestamp())
ON CONFLICT (id) DO NOTHING;

DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signals') IS NULL THEN
        RAISE NOTICE '0341: security_signals absent, no notification poll index to add';
        RETURN;
    END IF;
    CREATE INDEX IF NOT EXISTS security_signals_recorded_id
        ON elitea_runtime.security_signals (recorded_at, id);
END
$$;
