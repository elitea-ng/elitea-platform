-- 0358_security_signal_email_deliveries.sql — the immediate e-mail channel
-- of the security signal notification routes (ADR-0058 decision 9, story
-- E5.6c, issue 2672).
--
-- An e-mail is sent with no transaction open, so its delivery row of
-- shared 0338 is written first, in the page transaction that decides the
-- rate cap, and its outcome after the send:
--
--   pending    claimed, not sent yet; next_attempt_at says when to try
--   sending    leased by one pass for one send; a pass that finds a row
--              still sending after its lease marks it failed and never
--              sends it again (at most once: the transport may have
--              accepted the message before the crash)
--   sent       the transport accepted the message
--   failed     the transport refused it attempts times (the bound is the
--              dispatcher's), or a send was interrupted
--   suppressed with suppressed_reason: rate_cap (over the route's cap, as
--              the bell), not_configured (no mail transport), shadow (a
--              shadow deployment renders and sends nothing) or no_address
--              (the recipient has no e-mail address)
--
--   payload    the fields of the e-mail, built from the bell's meta at
--              claim time: the signal id, type, category, severity,
--              confidence, the project id and name (or none: the
--              platform), the time, the deep link and whether a person is
--              involved. Never a name, an e-mail address or a user id: the
--              recipient's address is read at send time.
--
-- The state CHECK is replaced (dropped and added NOT VALID, then
-- validated, so the validation does not block writes). The new columns
-- have constant defaults: no table rewrite. A corpus without the
-- deliveries table of 0338 (a runner without the ledger) skips the file,
-- as 0353 skips its index. No permission, no grant.
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signal_notification_deliveries') IS NULL THEN
        RAISE NOTICE '0358: security_signal_notification_deliveries absent, no e-mail states to add';
        RETURN;
    END IF;
    -- Wait at most 10 seconds for the table lock; a long transaction then
    -- fails the migration, which runs again at the next start.
    PERFORM set_config('lock_timeout', '10s', true);

    ALTER TABLE elitea_runtime.security_signal_notification_deliveries
        ADD COLUMN IF NOT EXISTS attempts integer NOT NULL DEFAULT 0,
        ADD COLUMN IF NOT EXISTS next_attempt_at timestamptz,
        ADD COLUMN IF NOT EXISTS lease_until timestamptz,
        ADD COLUMN IF NOT EXISTS suppressed_reason text,
        ADD COLUMN IF NOT EXISTS payload jsonb;

    ALTER TABLE elitea_runtime.security_signal_notification_deliveries
        DROP CONSTRAINT IF EXISTS security_signal_notification_deliveries_state_check;
    ALTER TABLE elitea_runtime.security_signal_notification_deliveries
        ADD CONSTRAINT security_signal_notification_deliveries_state_check
        CHECK (state IN ('sent', 'suppressed', 'pending_digest', 'digested', 'pending', 'sending', 'failed'))
        NOT VALID;
    ALTER TABLE elitea_runtime.security_signal_notification_deliveries
        VALIDATE CONSTRAINT security_signal_notification_deliveries_state_check;

    ALTER TABLE elitea_runtime.security_signal_notification_deliveries
        DROP CONSTRAINT IF EXISTS security_signal_notification_deliveries_attempts_check;
    ALTER TABLE elitea_runtime.security_signal_notification_deliveries
        ADD CONSTRAINT security_signal_notification_deliveries_attempts_check
        CHECK (attempts >= 0);

    ALTER TABLE elitea_runtime.security_signal_notification_deliveries
        DROP CONSTRAINT IF EXISTS security_signal_notification_deliveries_suppressed_reason_check;
    ALTER TABLE elitea_runtime.security_signal_notification_deliveries
        ADD CONSTRAINT security_signal_notification_deliveries_suppressed_reason_check
        CHECK (suppressed_reason IS NULL
               OR suppressed_reason IN ('rate_cap', 'not_configured', 'shadow', 'no_address'));

    -- The send phase reads the e-mail rows that are due.
    CREATE INDEX IF NOT EXISTS security_signal_notification_deliveries_email_due
        ON elitea_runtime.security_signal_notification_deliveries (next_attempt_at)
        WHERE channel = 'email' AND state IN ('pending', 'sending');
END
$$;
