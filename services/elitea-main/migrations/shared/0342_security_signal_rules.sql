-- 0342_security_signal_rules.sql — the administrator overrides of the
-- security signal correlation rules (ADR-0058 decisions 4, 5 and 8, story
-- E5.13a, issue 2415).
--
--   elitea_runtime.security_signal_rules
--       One row per TUNED rule. The rules themselves are defined in code
--       with their defaults (internal/securitysignal/rules): a rule with no
--       row runs with its code defaults, and a reset deletes the row, never
--       the rule. Nothing deletes a rule. rule_id is the derived.* signal
--       type the rule writes. A NULL threshold, window_seconds or
--       min_confidence keeps the code default; enabled false switches the
--       rule off (it counts and writes nothing, and stays listed). params
--       holds rule-specific values (the baseline multiple of
--       derived.authn_spray); responses is reserved for the response
--       bindings of E5.14 (issues 2416 and 2676) and is empty until then.
--       notify_route_id names the notification route a firing goes to;
--       deleting the route clears it (the foreign key below, added when
--       the routes table of 0338 exists; the rules API checks the route
--       in its transaction either way). updated_by is the user id of the
--       author; the account delete clears it (securitysignal.Eraser, in
--       the delete's transaction), so no row names a deleted person. The
--       change itself stays in the audit trail.
--
-- The bounds are checked twice: the rules API refuses a value outside them,
-- and the evaluator ignores one at load (with a log line), so a row written
-- by hand never makes a rule fire on every signal. The CHECKs below are the
-- outer bounds only (threshold 1..10000, window one minute to seven days).
--
-- Each change writes a config.changed security audit event in its
-- transaction, and a weakening change (a higher threshold, a shorter
-- window, a higher minimum confidence, switching the rule off) raises
-- platform.control_disabled with it. No permission: shared 0327 seeded
-- security.signals.view and security.signals.manage.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_rules (
    rule_id         text PRIMARY KEY
                    CHECK (length(rule_id) <= 128 AND rule_id ~ '^derived\.[a-z][a-z0-9_]*$'),
    enabled         boolean NOT NULL DEFAULT true,
    threshold       integer CHECK (threshold IS NULL OR threshold BETWEEN 1 AND 10000),
    window_seconds  integer CHECK (window_seconds IS NULL OR window_seconds BETWEEN 60 AND 604800),
    min_confidence  text CHECK (min_confidence IS NULL OR min_confidence IN ('low', 'medium', 'high')),
    params          jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(params) = 'object'),
    responses       jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(responses) = 'object'),
    notify_route_id bigint,
    updated_by      bigint CHECK (updated_by IS NULL OR updated_by > 0),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

-- A corpus without the routes (0338, held back with the ledger by the
-- ledger's migration test) skips the foreign key, as 0338 skips its index.
DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signal_notification_routes') IS NULL THEN
        RAISE NOTICE '0342: security_signal_notification_routes absent, no route foreign key to add';
        RETURN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                    WHERE conname = 'security_signal_rules_notify_route_fk'
                      AND conrelid = 'elitea_runtime.security_signal_rules'::regclass) THEN
        ALTER TABLE elitea_runtime.security_signal_rules
            ADD CONSTRAINT security_signal_rules_notify_route_fk FOREIGN KEY (notify_route_id)
            REFERENCES elitea_runtime.security_signal_notification_routes (id) ON DELETE SET NULL;
    END IF;
END
$$;
