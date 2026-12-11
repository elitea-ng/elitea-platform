-- 0383_security_signal_project_content.sql — the per-project excerpt switch
-- of the security signal export (ADR-0058 decision 7, story E7.2a, issue
-- 2430).
--
--   elitea_runtime.security_signal_project_content
--       One row per project whose administrator has set the switch. No row
--       means off. excerpt_enabled is the project's half of the two-party
--       opt-in of the excerpt content level: an excerpt also needs the
--       platform ceiling and the sink's level at excerpt
--       (securitysignal.EffectiveContentLevel). updated_by is the user id of
--       the author; the account delete clears it (securitysignal erasure),
--       and the setting stays in force. No tenant table: the store is
--       shared, like the ledger. This is not the severity override store of
--       0303, which has another key.
--
-- The route is GET|PUT /api/v2/elitea_core/security_content/prompt_lib/
-- {project_id} (internal/api/v2/securitycontent). Each write is one
-- config.changed security audit event; turning the switch on raises
-- platform.sink_changed. No permission: the route uses
-- models.project_settings.edit.
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_project_content (
    project_id      bigint PRIMARY KEY CHECK (project_id > 0),
    excerpt_enabled boolean NOT NULL DEFAULT false,
    updated_by      bigint CHECK (updated_by IS NULL OR updated_by > 0),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

COMMENT ON TABLE elitea_runtime.security_signal_project_content IS
    'The per-project excerpt switch of the security signal export (ADR-0058 E7.2a). No row means off.';
