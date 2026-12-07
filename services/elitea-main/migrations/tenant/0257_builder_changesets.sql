-- 0257_builder_changesets.sql — durable per-project changesets for the unified
-- elitea_core/builder internal MCP category (#7383, #7214).
--
-- Additive, guarded, and idempotent:
--   - Unqualified names: the migration runner pins search_path to the tenant
--     schema. No BEGIN/COMMIT: the ledgered runner wraps each file.
--   - Converges with internal/infra/db/migrations/001_initial.sql so fresh dev
--     bootstraps and migrated dumps reach the identical schema.
CREATE TABLE IF NOT EXISTS builder_changesets (
    id CHAR(32) PRIMARY KEY,
    project_id BIGINT NOT NULL,
    user_id BIGINT NOT NULL,
    fingerprint CHAR(64) NOT NULL,
    entity_type VARCHAR(64) NOT NULL,
    op VARCHAR(32) NOT NULL,
    entity_id BIGINT,
    version_id BIGINT,
    before_json JSONB,
    after_json JSONB,
    raw_sha CHAR(64),
    destructive BOOLEAN NOT NULL DEFAULT FALSE,
    confirmed_by BIGINT,
    applying_at TIMESTAMPTZ,
    applying_lease_id CHAR(32),
    applied BOOLEAN NOT NULL DEFAULT FALSE,
    applied_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT chk_builder_changesets_id CHECK (id ~ '^[0-9a-f]{32}$'),
    CONSTRAINT chk_builder_changesets_project_id CHECK (project_id > 0),
    CONSTRAINT chk_builder_changesets_user_id CHECK (user_id > 0),
    CONSTRAINT chk_builder_changesets_fingerprint CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
    CONSTRAINT chk_builder_changesets_raw_sha CHECK (raw_sha IS NULL OR raw_sha ~ '^[0-9a-f]{64}$'),
    CONSTRAINT chk_builder_changesets_lease CHECK (applying_lease_id IS NULL OR applying_lease_id ~ '^[0-9a-f]{32}$'),
    CONSTRAINT chk_builder_changesets_entity_type CHECK (entity_type <> ''),
    CONSTRAINT chk_builder_changesets_op CHECK (op <> ''),
    CONSTRAINT chk_builder_changesets_expiry CHECK (expires_at > created_at)
);

CREATE INDEX IF NOT EXISTS ix_builder_changesets_pending
    ON builder_changesets (project_id, user_id, fingerprint, expires_at)
    WHERE NOT applied;

CREATE INDEX IF NOT EXISTS ix_builder_changesets_expires_at
    ON builder_changesets (expires_at);
