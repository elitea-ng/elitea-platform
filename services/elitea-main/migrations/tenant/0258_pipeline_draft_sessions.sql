-- 0258_pipeline_draft_sessions.sql — tenant-scoped stateful draft sessions
-- for multi-step token-efficient pipeline authoring (RFC §4 / PR 3-D).
--
-- Additive, guarded, and idempotent:
--   - Unqualified names: the migration runner pins search_path to the tenant
--     schema. No BEGIN/COMMIT: the ledgered runner wraps each file.
--   - Converges with internal/infra/db/migrations/001_initial.sql so fresh dev
--     bootstraps and migrated dumps reach the identical schema.
CREATE TABLE IF NOT EXISTS pipeline_draft_sessions (
    id UUID PRIMARY KEY,
    project_id BIGINT NOT NULL,
    user_id BIGINT NOT NULL,
    revision INT NOT NULL DEFAULT 1,
    doc_json JSONB NOT NULL,
    trigger_type VARCHAR(32) NOT NULL DEFAULT 'chat',
    application_id BIGINT,
    version_id BIGINT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT chk_pipeline_draft_sessions_project_id CHECK (project_id > 0),
    CONSTRAINT chk_pipeline_draft_sessions_user_id CHECK (user_id > 0),
    CONSTRAINT chk_pipeline_draft_sessions_revision CHECK (revision >= 1 AND revision <= 10000),
    CONSTRAINT chk_pipeline_draft_sessions_doc_size CHECK (octet_length(doc_json::text) <= 1048576),
    CONSTRAINT chk_pipeline_draft_sessions_trigger CHECK (trigger_type IN ('chat', 'schedule', 'webhook')),
    CONSTRAINT chk_pipeline_draft_sessions_expiry CHECK (expires_at > created_at)
);

CREATE INDEX IF NOT EXISTS ix_pipeline_draft_sessions_owner
    ON pipeline_draft_sessions (project_id, user_id, expires_at);

CREATE INDEX IF NOT EXISTS ix_pipeline_draft_sessions_expires_at
    ON pipeline_draft_sessions (expires_at);
