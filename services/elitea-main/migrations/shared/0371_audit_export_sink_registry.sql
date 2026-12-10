-- 0371_audit_export_sink_registry.sql — the sink record becomes the whole
-- definition of a sink (ADR-0058 section 6 "Sink registry", issue #2388,
-- E4.1a).
--
--   audit_export_sinks.target          the receiver: the webhook URL or the
--                             OTLP endpoint. NULL for the two implicit
--                             environment sinks (otlp, webhook), whose target
--                             stays in ELITEA_AUDIT_EXPORT_*. Never a secret:
--                             a URL with credentials is refused by Main.
--   audit_export_sinks.format          the body format, default elitea.
--   audit_export_sinks.framing         the webhook body framing, default
--                             envelope (read by E4.1c, issue 2661).
--   audit_export_sinks.max_batch_bytes the webhook byte limit of one call;
--                             NULL is the default (read by E4.1c).
--   audit_export_sinks.auth_mode       how the sink authenticates: hmac (the
--                             webhook signature, the default) or headers
--                             (OTLP headers from a mounted file).
--   audit_export_sinks.options         non-secret per-type options (the
--                             OTLP protocol, the webhook's private egress
--                             names, the file names of mounted secrets).
--   audit_export_sinks.version         bumped by the trigger below on every
--                             change of the definition, so the relay
--                             rebuilds only a sink whose version moved.
--
-- Types, formats, framings and authentication modes are validated in Go
-- against one registry (internal/auditexport/sink_types.go), not by a CHECK,
-- so a later story adds a type or a format without a migration. The type
-- CHECK of 0305 (otlp, webhook, internal) is therefore replaced by a shape
-- check.
--
-- The existing OTLP records take auth_mode headers (their headers come from
-- ELITEA_AUDIT_EXPORT_OTLP_HEADERS_FILE); every other row keeps the column
-- defaults. No position, counter or switch is touched: an upgrade exports
-- with no gap and no replay.
--
--   audit_export_operator_boot         one row: when the replica that last
--                             synced the operator sink records at start
--                             did so. Only that replica (the newest
--                             configuration in a rollout) re-asserts the
--                             records while it runs, so two replicas with
--                             different sinks files do not undo each other.
--
-- version is bumped when a column the relay builds the sink from changes:
-- type, target, format, framing, max_batch_bytes, auth_mode or options. The
-- delivery counter (every batch), enabled (the set is read per pass),
-- identity_mode and pseudonym_key_id (read per batch), signals_enabled and
-- updated_at are not part of the build and do not bump it. A later
-- migration that adds a build column replaces the function with that
-- column included.
--
-- A database without audit_export_sinks (a template built without 0305,
-- which owns the table) is left unchanged.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file.

DO $$
BEGIN
IF to_regclass('elitea_runtime.audit_export_sinks') IS NULL THEN
    RAISE NOTICE '0371: elitea_runtime.audit_export_sinks absent (shared 0305), nothing to add to';
    RETURN;
END IF;

ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS target text;
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS format text NOT NULL DEFAULT 'elitea';
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS framing text NOT NULL DEFAULT 'envelope';
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS max_batch_bytes integer;
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS auth_mode text NOT NULL DEFAULT 'hmac';
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS options jsonb NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS version bigint NOT NULL DEFAULT 1;

-- The closed type list of 0305 goes; Go validates the value.
ALTER TABLE elitea_runtime.audit_export_sinks DROP CONSTRAINT IF EXISTS audit_export_sinks_type_check;

IF NOT EXISTS (SELECT 1 FROM pg_constraint
                WHERE conrelid = 'elitea_runtime.audit_export_sinks'::regclass
                  AND conname = 'audit_export_sinks_type_shape_check') THEN
    ALTER TABLE elitea_runtime.audit_export_sinks
        ADD CONSTRAINT audit_export_sinks_type_shape_check CHECK (type ~ '^[a-z0-9_]{1,32}$');
END IF;
IF NOT EXISTS (SELECT 1 FROM pg_constraint
                WHERE conrelid = 'elitea_runtime.audit_export_sinks'::regclass
                  AND conname = 'audit_export_sinks_definition_shape_check') THEN
    ALTER TABLE elitea_runtime.audit_export_sinks
        ADD CONSTRAINT audit_export_sinks_definition_shape_check CHECK (
            format ~ '^[a-z0-9_]{1,32}$'
            AND framing ~ '^[a-z0-9_]{1,32}$'
            AND auth_mode ~ '^[a-z0-9_]{1,32}$'
            AND (target IS NULL OR length(target) BETWEEN 1 AND 2048)
            AND (max_batch_bytes IS NULL OR max_batch_bytes > 0)
            AND jsonb_typeof(options) = 'object'
            AND version >= 1);
END IF;

-- Before the trigger exists, so the existing rows keep version 1.
UPDATE elitea_runtime.audit_export_sinks
   SET auth_mode = 'headers'
 WHERE type = 'otlp' AND auth_mode = 'hmac';

COMMENT ON COLUMN elitea_runtime.audit_export_sinks.target IS
    'The receiver URL or endpoint; NULL for the two environment sinks, whose target is in ELITEA_AUDIT_EXPORT_* (ADR-0058 E4.1a, issue 2388). Never a secret.';
COMMENT ON COLUMN elitea_runtime.audit_export_sinks.options IS
    'Non-secret per-type options, validated by Main against its sink type registry (ADR-0058 E4.1a). Secret values are never stored here, only the file names of mounted secrets.';
COMMENT ON COLUMN elitea_runtime.audit_export_sinks.version IS
    'Bumped on every change of the definition (trigger audit_export_sinks_version); the relay rebuilds a sink whose version moved (ADR-0058 E4.1a).';
END
$$;

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_export_operator_boot (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    booted_at timestamptz NOT NULL
);

COMMENT ON TABLE elitea_runtime.audit_export_operator_boot IS
    'When the operator sink records were last synced at a start of elitea-main; only that replica re-asserts them while it runs (ADR-0058 E4.1a, issue 2388).';

CREATE OR REPLACE FUNCTION elitea_runtime.audit_export_sinks_bump_version() RETURNS trigger
    LANGUAGE plpgsql
AS $fn$
BEGIN
    IF NEW.version = OLD.version
       AND (NEW.type, NEW.target, NEW.format, NEW.framing, NEW.max_batch_bytes, NEW.auth_mode, NEW.options)
           IS DISTINCT FROM
           (OLD.type, OLD.target, OLD.format, OLD.framing, OLD.max_batch_bytes, OLD.auth_mode, OLD.options) THEN
        NEW.version := OLD.version + 1;
    END IF;
    RETURN NEW;
END
$fn$;

DO $$
BEGIN
IF to_regclass('elitea_runtime.audit_export_sinks') IS NULL THEN
    RETURN;
END IF;
DROP TRIGGER IF EXISTS audit_export_sinks_version ON elitea_runtime.audit_export_sinks;
-- Only an UPDATE that names a build column fires it: the counter's UPDATE
-- of every delivered batch does not.
CREATE TRIGGER audit_export_sinks_version
    BEFORE UPDATE OF type, target, format, framing, max_batch_bytes, auth_mode, options
    ON elitea_runtime.audit_export_sinks
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.audit_export_sinks_bump_version();
END
$$;
