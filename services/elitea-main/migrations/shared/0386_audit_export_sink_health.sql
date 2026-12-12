-- 0386_audit_export_sink_health.sql — the health of an export sink and the
-- re-drive mark of a dead letter (ADR-0058 section 6 "A refused credential
-- is an outage, not a rejection" and "Re-drive", story E4.16, issue 2572).
--
--   audit_export_sinks.health           ok (default) or paused. A sink is
--                             paused when its receiver refuses the
--                             credential (HTTP 401 or 403, a gRPC
--                             Unauthenticated or PermissionDenied, or a
--                             token request the token endpoint refused).
--                             The transition ok -> paused is one conditional
--                             UPDATE (WHERE health = 'ok'), so two replicas
--                             raise platform.export_degraded once per pause
--                             episode. The first delivery that succeeds
--                             sets it back to ok. The cursor never moves
--                             for a refused batch, so nothing is lost.
--   audit_export_sinks.paused_reason    credential_refused while paused,
--                             else NULL.
--   audit_export_sinks.paused_since     when the episode started, else NULL.
--   audit_export_sinks.last_error_class credential_refused, transient or
--                             permanent: the class of the last failure
--                             recorded. Written on a change of class, and
--                             at most once a minute otherwise.
--   audit_export_sinks.last_error_at    when that failure was recorded.
--   audit_export_sinks.last_success_at  the last recorded delivery; written
--                             at most once a minute, and on the delivery
--                             that ends a pause.
--   audit_export_dead_letters.redrive_requested_at
--                             set by the audited re-drive action
--                             (POST /admin/audit_export/sinks/{sink_id}/dead_letters/redrive);
--                             the relay of the dead letter's stream sends a
--                             marked row first at its next pass, once:
--                             delivered, the row is deleted; refused again,
--                             the mark is cleared and attempts goes up.
--
-- None of these columns is a build column: the version trigger of 0371 is
-- unchanged, so a health write rebuilds no sink. No column holds a secret,
-- a receiver answer body or personal data.
--
-- A database without the tables (a template built without 0196 or 0305) is
-- left unchanged. Additive and idempotent. No BEGIN/COMMIT: the ledgered
-- runner wraps the file.

DO $$
BEGIN
IF to_regclass('elitea_runtime.audit_export_sinks') IS NULL THEN
    RAISE NOTICE '0386: elitea_runtime.audit_export_sinks absent (shared 0305), nothing to add to';
ELSE
    ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS health text NOT NULL DEFAULT 'ok';
    ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS paused_reason text;
    ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS paused_since timestamptz;
    ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS last_error_class text;
    ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS last_error_at timestamptz;
    ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS last_success_at timestamptz;

    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                    WHERE conname = 'audit_export_sinks_health_check'
                      AND conrelid = 'elitea_runtime.audit_export_sinks'::regclass) THEN
        ALTER TABLE elitea_runtime.audit_export_sinks
            ADD CONSTRAINT audit_export_sinks_health_check
            CHECK ((health = 'ok' AND paused_reason IS NULL AND paused_since IS NULL)
                   OR (health = 'paused' AND paused_reason = 'credential_refused' AND paused_since IS NOT NULL));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                    WHERE conname = 'audit_export_sinks_last_error_class_check'
                      AND conrelid = 'elitea_runtime.audit_export_sinks'::regclass) THEN
        ALTER TABLE elitea_runtime.audit_export_sinks
            ADD CONSTRAINT audit_export_sinks_last_error_class_check
            CHECK (last_error_class IS NULL OR last_error_class IN ('credential_refused', 'transient', 'permanent'));
    END IF;

    COMMENT ON COLUMN elitea_runtime.audit_export_sinks.health IS
        'ok or paused: paused while the receiver refuses the credential (401/403); the first success clears it (ADR-0058 E4.16, issue 2572).';
    COMMENT ON COLUMN elitea_runtime.audit_export_sinks.paused_reason IS
        'credential_refused while the sink is paused, else NULL (ADR-0058 E4.16).';
    COMMENT ON COLUMN elitea_runtime.audit_export_sinks.paused_since IS
        'When the current pause episode started, else NULL (ADR-0058 E4.16).';
    COMMENT ON COLUMN elitea_runtime.audit_export_sinks.last_error_class IS
        'credential_refused, transient or permanent: the class of the last recorded failure (ADR-0058 E4.16).';
    COMMENT ON COLUMN elitea_runtime.audit_export_sinks.last_error_at IS
        'When the last failure was recorded; written on a change of class, else at most once a minute (ADR-0058 E4.16).';
    COMMENT ON COLUMN elitea_runtime.audit_export_sinks.last_success_at IS
        'The last recorded delivery; written at most once a minute and when a pause ends (ADR-0058 E4.16).';
END IF;

IF to_regclass('elitea_runtime.audit_export_dead_letters') IS NULL THEN
    RAISE NOTICE '0386: elitea_runtime.audit_export_dead_letters absent (shared 0196), nothing to add to';
ELSE
    ALTER TABLE elitea_runtime.audit_export_dead_letters ADD COLUMN IF NOT EXISTS redrive_requested_at timestamptz;
    -- The sink read counts a sink's dead letters, the re-drive marks a
    -- sink's dead letters by time, and the relay reads a sink's marked rows.
    CREATE INDEX IF NOT EXISTS audit_export_dead_letters_sink_time
        ON elitea_runtime.audit_export_dead_letters (sink, dead_lettered_at);
    -- Each relay pass asks whether a sink has marked rows on its stream.
    CREATE INDEX IF NOT EXISTS audit_export_dead_letters_redrive
        ON elitea_runtime.audit_export_dead_letters (sink, stream, id)
        WHERE redrive_requested_at IS NOT NULL;
    COMMENT ON COLUMN elitea_runtime.audit_export_dead_letters.redrive_requested_at IS
        'Set by the audited re-drive action; the relay sends the row first at its next pass, once (ADR-0058 E4.16, issue 2572).';
END IF;
END
$$;
