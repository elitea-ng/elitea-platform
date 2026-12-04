-- 0303_security_signal_project_settings.sql — the project severity override
-- store of the security signals (ADR-0058 decisions 2 and 8, story E0.10a,
-- issue 2337).
--
--   elitea_runtime.security_signal_project_settings
--       One row per (project, signal type, row key): the severity a project
--       gives one row of a registry type's severity table, or all its rows
--       (row_key ''). The row key is the disposition, or
--       "disposition:value" for a row of one attribute value
--       (platformconfig.SeverityRowKeys). A project can only raise: the
--       repository refuses a severity below the platform's effective value at
--       write time, and ingest applies the higher of the two at read time.
--       updated_by is the user id of the author. No tenant table: the store
--       is shared, like the ledger.
--
-- The route and the page that write it are E5.11 (issue 2413). No
-- permission: E5.1 (issue 2403) seeds the security permissions.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_project_settings (
    project_id  bigint NOT NULL CHECK (project_id > 0),
    signal_type text NOT NULL CHECK (length(signal_type) <= 128
                    AND signal_type ~ '^[a-z][a-z0-9]*(\.[a-z][a-z0-9_]*)+$'),
    row_key     text NOT NULL DEFAULT '' CHECK (length(row_key) <= 192
                    AND row_key !~ '[=[:space:]]'),
    severity    text NOT NULL CHECK (severity IN ('info', 'low', 'medium', 'high', 'critical')),
    updated_by  bigint NOT NULL CHECK (updated_by > 0),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, signal_type, row_key)
);
