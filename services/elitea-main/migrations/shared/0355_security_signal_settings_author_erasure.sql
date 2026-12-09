-- 0355_security_signal_settings_author_erasure.sql — a deleted person stops
-- being named as the author of a security signal setting (ADR-0058 decision
-- 7 "Erasure", issue 3346).
--
--   elitea_runtime.security_signal_project_settings (shared 0303)
--       updated_by may be NULL. The account delete clears it for the deleted
--       people in its own transaction (internal/securitysignal/erasure.go):
--       the setting stays in force, and its change stays in the security
--       audit trail, which names the author by the principal reference the
--       audit trail keeps. A NULL author reads as "a deleted account". The
--       write path still requires an author (signalconfig
--       SetSecuritySignalProjectOverrideTx), so only erasure writes NULL.
--
-- The platform security_signals section of centry.platform_config has a
-- nullable updated_by already (initial schema): nothing to change there.
-- Erasure clears it too.
--
-- The CHECK (updated_by > 0) of 0303 stays: a NULL passes it. Idempotent
-- (DROP NOT NULL on a nullable column is a no-op). No BEGIN/COMMIT: the
-- ledgered runner wraps the file. No permission.

DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signal_project_settings') IS NOT NULL THEN
        ALTER TABLE elitea_runtime.security_signal_project_settings
            ALTER COLUMN updated_by DROP NOT NULL;
    END IF;
END
$$;
