-- 0380_audit_export_sink_secrets.sql — the sealed secrets of the
-- administrator export sinks, and who created and changed a sink (ADR-0058
-- section 6 "Sink registry", story E4.3a, issue #2390).
--
--   elitea_runtime.audit_export_sink_secrets
--       One row per secret of a sink: (sink_id, name). The name is a stable
--       name per kind (hmac_keys, otlp_headers, pseudonym_key; later stories
--       add static_headers, oauth_client_secret, hec_token, client_key).
--       ciphertext is AES-256-GCM under a key that elitea-main derives from
--       the vault master key ring (internal/vaultseal), in the envelope that
--       names the key id, with the additional data
--       "sink id | secret name | key version": a ciphertext copied to another
--       sink or another name does not open. The plaintext is never stored,
--       logged or returned; a read says only whether a secret is set and
--       when it changed. id is the row key of the vault key rotation
--       (internal/vaultrotation), which re-seals one column per row key.
--       Deleting the sink deletes its secrets (ON DELETE CASCADE).
--   audit_export_sinks.created_by, updated_by
--       the user id of the administrator who created the record and of the
--       last one who changed it; NULL for an operator record (the sinks file
--       and the environment) and for a record written before this migration.
--
-- No permission is seeded: security.export.manage is E5.1's (#2403). No
-- existing row changes, and nothing is exported differently.
--
-- A database without audit_export_sinks (a template built without 0305,
-- which owns the table) is left unchanged. Additive and idempotent. No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

DO $$
BEGIN
IF to_regclass('elitea_runtime.audit_export_sinks') IS NULL THEN
    RAISE NOTICE '0380: elitea_runtime.audit_export_sinks absent (shared 0305), nothing to add to';
    RETURN;
END IF;

ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS created_by integer;
ALTER TABLE elitea_runtime.audit_export_sinks ADD COLUMN IF NOT EXISTS updated_by integer;

CREATE TABLE IF NOT EXISTS elitea_runtime.audit_export_sink_secrets (
    sink_id     uuid        NOT NULL REFERENCES elitea_runtime.audit_export_sinks (id) ON DELETE CASCADE,
    name        text        NOT NULL CHECK (name ~ '^[a-z][a-z0-9_]{0,31}$'),
    id          uuid        NOT NULL DEFAULT gen_random_uuid() UNIQUE,
    ciphertext  bytea       NOT NULL CHECK (octet_length(ciphertext) BETWEEN 29 AND 65536),
    key_version integer     NOT NULL DEFAULT 1 CHECK (key_version >= 1),
    updated_by  integer,
    updated_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (sink_id, name)
);

COMMENT ON TABLE elitea_runtime.audit_export_sink_secrets IS
    'The sealed secrets of the administrator export sinks: AES-256-GCM under a key derived from the vault master key ring, bound to sink id, secret name and key version. Never plaintext (ADR-0058 E4.3a, issue 2390).';
COMMENT ON COLUMN elitea_runtime.audit_export_sinks.created_by IS
    'The administrator who created the record; NULL for an operator record (ADR-0058 E4.3a, issue 2390).';
COMMENT ON COLUMN elitea_runtime.audit_export_sinks.updated_by IS
    'The administrator who last changed the record; NULL for an operator record (ADR-0058 E4.3a, issue 2390).';
END
$$;
