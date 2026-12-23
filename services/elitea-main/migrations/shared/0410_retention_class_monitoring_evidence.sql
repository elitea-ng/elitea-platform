-- 0410_retention_class_monitoring_evidence.sql — the retention class
-- monitoring_evidence (ADR-0040 Amendment 1, A1.7; issue 4131).
--
-- The class covers the masked rationale and the references of the monitoring
-- results of real chat turns. The platform default is 180 days and a project
-- may only shorten it (the existing override rule: a project value is never
-- longer than the platform's). The class is not a detection-weakening one: the
-- retention_shortened signal still covers security_signal and
-- gateway_request_log only.
--
-- The CHECK keeps every class 0300 listed. Idempotent. No BEGIN/COMMIT: the
-- ledgered runner wraps the file.

DO $$
BEGIN
    IF to_regclass('elitea_runtime.retention_policy') IS NULL THEN
        RAISE NOTICE '0410: retention_policy absent, no monitoring_evidence class';
        RETURN;
    END IF;
    ALTER TABLE elitea_runtime.retention_policy
        DROP CONSTRAINT IF EXISTS retention_policy_data_class_check;
    ALTER TABLE elitea_runtime.retention_policy
        ADD CONSTRAINT retention_policy_data_class_check CHECK (data_class IN (
            'conversation', 'attachment', 'step_content', 'step_record',
            'gateway_request_log', 'admin_audit', 'security_audit',
            'security_signal', 'monitoring_evidence'));
    INSERT INTO elitea_runtime.retention_policy
        (data_class, scope, min_age_days, max_age_days, allow_project_override)
    VALUES
        ('monitoring_evidence', 'platform', 1, 180, true)
    ON CONFLICT (data_class) WHERE scope = 'platform' DO NOTHING;
END
$$;
