-- 0372_security_signal_daily_digest.sql — the daily e-mail digest of the
-- security signal notification routes (ADR-0058 decision 9, story E5.7,
-- issue 2409).
--
--   security_signal_notification_routes.digest_hour_utc
--       The whole UTC hour (0 to 23, default 8) at which a route that lists
--       the email_digest channel sends its digest. A constant default: no
--       table rewrite, and every existing route reads 8.
--
--   security_signal_notification_deliveries (shared 0338, 0358)
--       The dispatcher claims one row per (route, signal, recipient) of the
--       email_digest channel in the state pending_digest, with
--       next_attempt_at set to the next digest hour of the route and the
--       signal's type and severity in payload. The partial index below is
--       how the digest phase finds the rows that are due. No new column.
--       Two suppression reasons are added: route_changed (the route was
--       disabled or no longer lists email_digest when the digest was due)
--       and not_recipient (the person no longer resolves as a recipient of
--       the route then). The CHECK is replaced; like 0358's, the new CHECK
--       scans the table while the runner holds its lock.
--
--   elitea_runtime.security_signal_notification_digests
--       One row per digest: per (route, recipient, digest hour), unique, so
--       a route sends one digest a day to a recipient however many replicas
--       or passes run. It is written, and the deliveries it counts are
--       marked digested, in ONE transaction; the e-mail is sent after it
--       committed, with no transaction open, through the same states as the
--       immediate e-mail of shared 0358: pending, sending (leased by one
--       pass), sent, failed (the attempts bound, or a send interrupted:
--       never sent twice) and suppressed (not_configured, shadow,
--       no_address). payload holds counts only: by severity, by type, and
--       whether the recipient may open the console. Never a name, an
--       address or a signal id. recipient_user_id is the only column that
--       names a person; the account delete removes the person's rows
--       (internal/securitysignal/notify, erase.go), and the digest phase
--       deletes the digests, and the finished digest deliveries, older than
--       30 days.
--
-- A corpus without the routes table of 0338 (a runner without the ledger)
-- skips the file, as 0358 does. lock_timeout bounds the wait for the routes
-- table's lock. No permission, no grant. Idempotent. No BEGIN/COMMIT: the
-- ledgered runner wraps the file.

DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signal_notification_routes') IS NULL
       OR to_regclass('elitea_runtime.security_signal_notification_deliveries') IS NULL THEN
        RAISE NOTICE '0372: security_signal_notification_routes absent, no digest to add';
        RETURN;
    END IF;
    PERFORM set_config('lock_timeout', '10s', true);

    ALTER TABLE elitea_runtime.security_signal_notification_routes
        ADD COLUMN IF NOT EXISTS digest_hour_utc smallint NOT NULL DEFAULT 8
            CONSTRAINT security_signal_notification_routes_digest_hour_check
            CHECK (digest_hour_utc BETWEEN 0 AND 23);

    ALTER TABLE elitea_runtime.security_signal_notification_deliveries
        DROP CONSTRAINT IF EXISTS security_signal_notification_deliveries_suppressed_reason_check;
    ALTER TABLE elitea_runtime.security_signal_notification_deliveries
        ADD CONSTRAINT security_signal_notification_deliveries_suppressed_reason_check
        CHECK (suppressed_reason IS NULL
               OR suppressed_reason IN ('rate_cap', 'not_configured', 'shadow', 'no_address',
                                        'route_changed', 'not_recipient'));

    -- The digest phase reads the claimed digest deliveries that are due.
    CREATE INDEX IF NOT EXISTS security_signal_notification_deliveries_digest_due
        ON elitea_runtime.security_signal_notification_deliveries (next_attempt_at)
        WHERE channel = 'email_digest' AND state = 'pending_digest';

    CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_notification_digests (
        id                 bigserial PRIMARY KEY,
        route_id           bigint NOT NULL
                           REFERENCES elitea_runtime.security_signal_notification_routes (id) ON DELETE CASCADE,
        recipient_user_id  bigint NOT NULL CHECK (recipient_user_id > 0),
        -- The digest hour this digest is for: a whole UTC hour.
        digest_at          timestamptz NOT NULL CHECK (extract(epoch FROM digest_at) % 3600 = 0),
        state              text NOT NULL
                           CHECK (state IN ('pending', 'sending', 'sent', 'suppressed', 'failed')),
        suppressed_reason  text
                           CHECK (suppressed_reason IS NULL
                                  OR suppressed_reason IN ('not_configured', 'shadow', 'no_address')),
        attempts           integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
        next_attempt_at    timestamptz,
        lease_until        timestamptz,
        payload            jsonb NOT NULL
                           CHECK (jsonb_typeof(payload) = 'object' AND octet_length(payload::text) <= 16384),
        created_at         timestamptz NOT NULL DEFAULT clock_timestamp(),
        updated_at         timestamptz NOT NULL DEFAULT clock_timestamp(),
        CONSTRAINT security_signal_notification_digests_once
            UNIQUE (route_id, recipient_user_id, digest_at)
    );

    -- The send phase reads the digests that are due.
    CREATE INDEX IF NOT EXISTS security_signal_notification_digests_due
        ON elitea_runtime.security_signal_notification_digests (next_attempt_at)
        WHERE state IN ('pending', 'sending');

    -- The digest retention deletes by age.
    CREATE INDEX IF NOT EXISTS security_signal_notification_digests_created
        ON elitea_runtime.security_signal_notification_digests (created_at);

    -- The account delete removes a person's digests.
    CREATE INDEX IF NOT EXISTS security_signal_notification_digests_recipient
        ON elitea_runtime.security_signal_notification_digests (recipient_user_id);
END
$$;
