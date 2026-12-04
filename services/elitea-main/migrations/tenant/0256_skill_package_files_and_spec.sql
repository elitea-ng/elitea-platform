-- 0256_skill_package_files_and_spec.sql — skill package files, ref-counted blob
-- tracking, and Agent Skills spec frontmatter / run_settings columns.
--
-- Additive, guarded, and idempotent:
--   - Guarded on to_regclass('skill_versions') so fixtures building a tenant
--     schema without skills tables succeed cleanly.
--   - Unqualified names: the migration runner pins search_path to the tenant
--     schema. No BEGIN/COMMIT: the ledgered runner wraps each file.
--   - Converges with internal/infra/db/migrations/001_initial.sql so fresh dev
--     bootstraps and migrated dumps reach the identical schema.
DO $$
BEGIN
    IF to_regclass('skill_versions') IS NULL THEN
        RETURN;
    END IF;

    ALTER TABLE skill_versions
        ADD COLUMN IF NOT EXISTS manifest_sha256 CHAR(64),
        ADD COLUMN IF NOT EXISTS frontmatter_json JSONB,
        ADD COLUMN IF NOT EXISTS run_settings JSONB;

    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conname = 'chk_skill_versions_manifest_sha256'
          AND conrelid = to_regclass('skill_versions')
    ) THEN
        ALTER TABLE skill_versions
            ADD CONSTRAINT chk_skill_versions_manifest_sha256
            CHECK (manifest_sha256 IS NULL OR manifest_sha256 ~ '^[0-9a-f]{64}$');
    END IF;

    CREATE TABLE IF NOT EXISTS skill_version_files (
        id SERIAL PRIMARY KEY,
        skill_version_id INTEGER NOT NULL REFERENCES skill_versions(id) ON DELETE CASCADE,
        path VARCHAR(1024) NOT NULL,
        path_lower VARCHAR(1024) NOT NULL,
        size_bytes BIGINT NOT NULL,
        sha256 CHAR(64) NOT NULL,
        content_type VARCHAR(255) NOT NULL,
        is_text BOOLEAN NOT NULL DEFAULT false,
        created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
        CONSTRAINT uq_skill_version_files_version_path_lower UNIQUE (skill_version_id, path_lower),
        CONSTRAINT chk_skill_version_files_size CHECK (size_bytes >= 0),
        CONSTRAINT chk_skill_version_files_sha256 CHECK (sha256 ~ '^[0-9a-f]{64}$'),
        CONSTRAINT chk_skill_version_files_path_lower CHECK (path_lower = lower(path))
    );

    CREATE INDEX IF NOT EXISTS ix_skill_version_files_version_id
        ON skill_version_files (skill_version_id);

    CREATE INDEX IF NOT EXISTS ix_skill_version_files_sha256
        ON skill_version_files (sha256);

    CREATE TABLE IF NOT EXISTS skill_file_content_refs (
        project_id BIGINT NOT NULL,
        sha256 CHAR(64) NOT NULL,
        ref_count BIGINT NOT NULL DEFAULT 0,
        orphan_since TIMESTAMPTZ,
        PRIMARY KEY (project_id, sha256),
        CONSTRAINT chk_skill_file_content_refs_sha256 CHECK (sha256 ~ '^[0-9a-f]{64}$'),
        CONSTRAINT chk_skill_file_content_refs_count CHECK (ref_count >= 0)
    );

    CREATE INDEX IF NOT EXISTS ix_skill_file_content_refs_orphans
        ON skill_file_content_refs (orphan_since)
        WHERE orphan_since IS NOT NULL;
END
$$;
