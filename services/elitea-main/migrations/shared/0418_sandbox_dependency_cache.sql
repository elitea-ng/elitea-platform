-- 0418_sandbox_dependency_cache.sql — project-scoped sandbox dependency bundle
-- cache metadata and eviction state (Wave 7C).
--
-- Maps a verified (tenant_id, project_id, bundle_kind, cache_key) to an
-- already-committed immutable bundle in shared object storage. Authorization
-- always derives (tenant_id, project_id) from a live execution claim inside
-- the transaction; callers never supply tenant or project scope.
--
-- Additive only. Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.sandbox_dependency_cache (
    tenant_id       TEXT        NOT NULL CHECK (octet_length(tenant_id) BETWEEN 1 AND 256),
    project_id      INTEGER     NOT NULL CHECK (project_id > 0),
    bundle_kind     TEXT        NOT NULL CHECK (bundle_kind IN ('python', 'native')),
    cache_key       BYTEA       NOT NULL CHECK (octet_length(cache_key) = 32),
    bundle_root     BYTEA       NOT NULL CHECK (octet_length(bundle_root) = 32),
    bundle_json     BYTEA       NOT NULL CHECK (octet_length(bundle_json) BETWEEN 1 AND 131072),
    content_bytes   BIGINT      NOT NULL CHECK (content_bytes BETWEEN 1 AND 142737408),
    state           TEXT        NOT NULL CHECK (state IN ('ready', 'evicting')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    last_hit_at     TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at      TIMESTAMPTZ NOT NULL,
    gc_after        TIMESTAMPTZ,
    eviction_owner  TEXT,
    eviction_until  TIMESTAMPTZ,
    eviction_epoch  BIGINT      NOT NULL DEFAULT 0 CHECK (eviction_epoch >= 0),
    PRIMARY KEY (tenant_id, project_id, bundle_kind, cache_key),
    CHECK (
        (state = 'ready' AND gc_after IS NULL AND eviction_owner IS NULL AND eviction_until IS NULL)
        OR (
            state = 'evicting'
            AND gc_after IS NOT NULL
            AND (
                (eviction_owner IS NULL AND eviction_until IS NULL)
                OR (octet_length(eviction_owner) BETWEEN 1 AND 128 AND eviction_until IS NOT NULL)
            )
        )
    ),
    CHECK (expires_at > created_at)
);

CREATE INDEX IF NOT EXISTS sandbox_dependency_cache_project_quota
    ON elitea_runtime.sandbox_dependency_cache (tenant_id, project_id, state, last_hit_at);

CREATE INDEX IF NOT EXISTS sandbox_dependency_cache_expiry
    ON elitea_runtime.sandbox_dependency_cache (expires_at, tenant_id, project_id, bundle_kind, cache_key)
    WHERE state = 'ready';

CREATE INDEX IF NOT EXISTS sandbox_dependency_cache_gc_ready
    ON elitea_runtime.sandbox_dependency_cache (gc_after, tenant_id, project_id, bundle_kind, cache_key)
    WHERE state = 'evicting';

CREATE INDEX IF NOT EXISTS sandbox_dependency_cache_root_ref
    ON elitea_runtime.sandbox_dependency_cache (tenant_id, project_id, bundle_kind, bundle_root);
