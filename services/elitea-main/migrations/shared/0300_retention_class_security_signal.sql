-- 0300_retention_class_security_signal.sql — the retention class
-- security_signal (ADR-0058 decision 7 "Retention", story E0.7a1, issue 2331).
--
-- The security signal ledger (0294), its windows and references (0296) and
-- its rule counters (0298) get their own data class. The data_class CHECK of
-- elitea_runtime.retention_policy (0195) is dropped by its generated name and
-- added again with eight classes; 0195 itself is not edited (applied
-- migrations are immutable).
--
-- Seeded platform row: min 30 days, max NULL (keep forever), no project
-- override. ADR-0058 sets a default maximum of 400 days with bounds of 30
-- days to keep forever. Nothing deletes signals until the epoch sweeper of
-- E0.7a2 (issue 2631), and the API refuses a maximum for a class nothing
-- enforces, so the page never shows a limit nothing applies (owner
-- decision 2026-12-03). E0.7a2 marks the class enforced and moves an
-- untouched seed row (updated_by IS NULL) to 400 days.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

DO $$
BEGIN
    IF to_regclass('elitea_runtime.retention_policy') IS NULL THEN
        RAISE NOTICE '0300: retention_policy absent, no security_signal class';
        RETURN;
    END IF;
    ALTER TABLE elitea_runtime.retention_policy
        DROP CONSTRAINT IF EXISTS retention_policy_data_class_check;
    ALTER TABLE elitea_runtime.retention_policy
        ADD CONSTRAINT retention_policy_data_class_check CHECK (data_class IN (
            'conversation', 'attachment', 'step_content', 'step_record',
            'gateway_request_log', 'admin_audit', 'security_audit',
            'security_signal'));
    INSERT INTO elitea_runtime.retention_policy
        (data_class, scope, min_age_days, max_age_days, allow_project_override)
    VALUES
        ('security_signal', 'platform', 30, NULL, false)
    ON CONFLICT (data_class) WHERE scope = 'platform' DO NOTHING;
END
$$;
