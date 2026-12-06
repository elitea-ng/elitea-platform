-- 0324_audit_export_sink_identity_mode.sql — the identity mode of an export
-- sink (ADR-0058 decision 7 "The identity mode applies to every source on
-- the sink", issue #2336 E0.9a).
--
--   audit_export_sinks.identity_mode     identified (the default) or
--                             pseudonymous. An identified sink receives the
--                             user ids and, where a stream has it, the
--                             email. A pseudonymous sink receives, for every
--                             source on it (security audit, admin audit, run
--                             steps, signals), HMAC(per-sink key, surrogate)
--                             in place of each person, no email, and its own
--                             keyed form of every stable digest of a signal.
--                             The relay reads the column for every batch
--                             (short cache), so a change applies to the next
--                             batch. Every existing row, the two implicit
--                             environment sinks included, reads identified:
--                             the export is unchanged by this migration.
--   audit_export_sinks.pseudonym_key_id  nullable. NULL: the newest key of
--                             the sink's key file (a mounted file named after
--                             the sink, ELITEA_SECURITY_SIGNALS_SINK_KEYS_DIR).
--                             Set: the key with that id, and a sink whose
--                             file does not hold it sends nothing. Never key
--                             material: an id in the key id grammar of the
--                             key files.
--
-- Defaults per sink origin, the deployment default, the change guard,
-- platform.sink_changed and key rotation are E0.9b (#2634).
--
-- No personal data. A NOT NULL column with a constant default and a nullable
-- column are catalogue changes: no row is rewritten. The CHECKs scan the
-- table once (a handful of rows).
--
-- A database without audit_export_sinks (a template built without 0305,
-- which owns the table) is left unchanged: the whole file is a no-op there.
--
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the
-- file.

DO $$
BEGIN
IF to_regclass('elitea_runtime.audit_export_sinks') IS NULL THEN
    RETURN; -- 0305 owns the table; nothing to add to
END IF;

ALTER TABLE elitea_runtime.audit_export_sinks
    ADD COLUMN IF NOT EXISTS identity_mode text NOT NULL DEFAULT 'identified';
ALTER TABLE elitea_runtime.audit_export_sinks
    ADD COLUMN IF NOT EXISTS pseudonym_key_id text;

IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'elitea_runtime.audit_export_sinks'::regclass
       AND conname = 'audit_export_sinks_identity_mode_check'
) THEN
    ALTER TABLE elitea_runtime.audit_export_sinks
        ADD CONSTRAINT audit_export_sinks_identity_mode_check
        CHECK (identity_mode IN ('identified', 'pseudonymous'));
END IF;
IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
     WHERE conrelid = 'elitea_runtime.audit_export_sinks'::regclass
       AND conname = 'audit_export_sinks_pseudonym_key_id_check'
) THEN
    ALTER TABLE elitea_runtime.audit_export_sinks
        ADD CONSTRAINT audit_export_sinks_pseudonym_key_id_check
        CHECK (pseudonym_key_id IS NULL OR pseudonym_key_id ~ '^[A-Za-z0-9._-]{1,32}$');
END IF;

COMMENT ON COLUMN elitea_runtime.audit_export_sinks.identity_mode IS
    'identified or pseudonymous: how every source on the sink names a person (ADR-0058 E0.9a, issue 2336).';
COMMENT ON COLUMN elitea_runtime.audit_export_sinks.pseudonym_key_id IS
    'The id of the per-sink pseudonym key to use; NULL is the newest key of the sink''s key file. Never key material (ADR-0058 E0.9a).';
END
$$;
