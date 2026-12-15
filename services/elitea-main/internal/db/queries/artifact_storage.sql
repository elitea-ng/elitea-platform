-- name: ListArtifactBuckets :many
SELECT id, project_id, name, display_name, bucket_type, is_pinned, tags,
       retention_days, expires_at, notified_at, created_at, updated_at, deleted_at
FROM elitea_storage.buckets
-- The hidden workspace bucket (ADR-0034 decision 3, shared/0168) is never
-- listed, read or resolved by an artifact query: every artifact path answers
-- it as absent.
WHERE project_id = $1 AND deleted_at IS NULL AND bucket_type <> 'workspace'
ORDER BY name;

-- name: GetArtifactBucket :one
SELECT id, project_id, name, display_name, bucket_type, is_pinned, tags,
       retention_days, expires_at, notified_at, created_at, updated_at, deleted_at
FROM elitea_storage.buckets
WHERE project_id = $1 AND name = $2 AND deleted_at IS NULL AND bucket_type <> 'workspace';

-- name: GetArtifactBucketByID :one
-- ListExpiredArtifactObjects (below) has no request-bound project scope — it
-- scans elitea_storage.objects across every project, which only carries
-- bucket_id, not project_id/name. The retention sweeper (S14) uses this to
-- resolve the (project_id, bucket name) a physical ObjectRef needs before it
-- can delete an expired object's bytes from the ObjectStore backend.
SELECT id, project_id, name, display_name, bucket_type, is_pinned, tags,
       retention_days, expires_at, notified_at, created_at, updated_at, deleted_at
FROM elitea_storage.buckets
WHERE id = $1 AND deleted_at IS NULL AND bucket_type <> 'workspace';

-- name: CreateArtifactBucket :one
INSERT INTO elitea_storage.buckets (
    project_id, name, display_name, bucket_type, retention_days, expires_at
) VALUES (
    $1, $2, $3, $4, $5, $6
)
RETURNING id, project_id, name, display_name, bucket_type, is_pinned, tags,
    retention_days, expires_at, notified_at, created_at, updated_at, deleted_at;

-- name: UpdateArtifactBucketRetention :one
-- notified_at resets to NULL on every retention change: a bucket already
-- notified once for an earlier expires_at must be eligible for a fresh
-- notification against whatever new expires_at this update just set,
-- otherwise ListArtifactBucketsNeedingExpiryNotice's `notified_at IS NULL`
-- filter would permanently exclude it after the first notice.
UPDATE elitea_storage.buckets
SET retention_days = $2, expires_at = $3, notified_at = NULL, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING id, project_id, name, display_name, bucket_type, is_pinned, tags,
    retention_days, expires_at, notified_at, created_at, updated_at, deleted_at;

-- name: SetArtifactBucketPinned :one
UPDATE elitea_storage.buckets
SET is_pinned = $2, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING id, project_id, name, display_name, bucket_type, is_pinned, tags,
    retention_days, expires_at, notified_at, created_at, updated_at, deleted_at;

-- name: UpdateArtifactBucketTags :one
UPDATE elitea_storage.buckets
SET tags = $2, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING id, project_id, name, display_name, bucket_type, is_pinned, tags,
    retention_days, expires_at, notified_at, created_at, updated_at, deleted_at;

-- name: SoftDeleteArtifactBucket :execrows
UPDATE elitea_storage.buckets
SET deleted_at = now(), updated_at = now()
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListArtifactBucketsNeedingExpiryNotice :many
SELECT id, project_id, name, display_name, bucket_type, is_pinned, tags,
       retention_days, expires_at, notified_at, created_at, updated_at, deleted_at
FROM elitea_storage.buckets
WHERE deleted_at IS NULL
  AND bucket_type <> 'workspace'
  AND expires_at IS NOT NULL
  AND expires_at <= $1
  AND notified_at IS NULL
ORDER BY expires_at
LIMIT $2;

-- name: MarkArtifactBucketNotified :execrows
UPDATE elitea_storage.buckets
SET notified_at = now()
WHERE id = $1;

-- name: ListArtifactProjectIDsWithBuckets :many
-- Required by S18's per-project byte-usage gauge: the retention sweeper
-- (S14) needs to enumerate every project that owns at least one non-deleted
-- bucket before it can call SumArtifactProjectBytes per project. This
-- service owns no "projects" table of its own (see elitea_storage.buckets'
-- own project_id column, a bare BIGINT with no local FK) — the set of
-- known projects is defined operationally as "has at least one bucket."
SELECT DISTINCT project_id
FROM elitea_storage.buckets
WHERE deleted_at IS NULL AND bucket_type <> 'workspace'
ORDER BY project_id;

-- name: UpsertArtifactObject :one
-- created_at is NULL for an ordinary write (a new row is born now, an
-- existing row keeps its birth). A rename passes the source's created_at so
-- the object keeps its age under the new name (#2015).
INSERT INTO elitea_storage.objects (
    bucket_id, key, byte_length, media_type, digest_alg, digest,
    classification, scan_state, expires_at, created_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE(sqlc.narg('created_at')::timestamptz, now())
)
ON CONFLICT (bucket_id, key) DO UPDATE SET
    byte_length = EXCLUDED.byte_length,
    media_type = EXCLUDED.media_type,
    digest_alg = EXCLUDED.digest_alg,
    digest = EXCLUDED.digest,
    classification = EXCLUDED.classification,
    scan_state = EXCLUDED.scan_state,
    expires_at = EXCLUDED.expires_at,
    created_at = COALESCE(sqlc.narg('created_at')::timestamptz, elitea_storage.objects.created_at),
    updated_at = now()
RETURNING id, bucket_id, key, byte_length, media_type, digest_alg, digest,
    classification, scan_state, expires_at, created_at, updated_at;

-- name: ReserveArtifactObjectKey :execrows
-- Claims (bucket_id, key) for a write that has not happened yet, and never
-- touches a row that already holds the key: objects_bucket_key_uniq decides
-- between two concurrent claims, so exactly one of them affects a row. The
-- placeholder is overwritten by UpsertArtifactObject once the bytes are
-- stored (#1059).
INSERT INTO elitea_storage.objects (bucket_id, key, byte_length, media_type, expires_at)
VALUES ($1, $2, 0, $3, $4)
ON CONFLICT (bucket_id, key) DO NOTHING;

-- name: ListArtifactObjects :many
SELECT id, bucket_id, key, byte_length, media_type, digest_alg, digest,
       classification, scan_state, expires_at, created_at, updated_at
FROM elitea_storage.objects
WHERE bucket_id = $1
  AND (sqlc.arg('key_prefix')::text = '' OR key LIKE sqlc.arg('key_prefix')::text || '%')
ORDER BY key;

-- name: DeleteArtifactObjects :execrows
DELETE FROM elitea_storage.objects
WHERE bucket_id = $1 AND key = ANY(sqlc.arg('keys')::text[]);

-- name: SumArtifactBucketBytes :one
SELECT COALESCE(SUM(o.byte_length), 0)::bigint
FROM elitea_storage.objects o
JOIN elitea_storage.buckets b ON b.id = o.bucket_id
WHERE o.bucket_id = $1 AND b.deleted_at IS NULL;

-- name: CountArtifactBucketObjects :one
SELECT COUNT(*)::bigint
FROM elitea_storage.objects o
JOIN elitea_storage.buckets b ON b.id = o.bucket_id
WHERE o.bucket_id = $1 AND b.deleted_at IS NULL;

-- name: SumArtifactProjectBytes :one
-- The workspace bucket does not count against the artifact quota (ADR-0034
-- decision 3): its size is bounded by max_project_workspace_gb instead.
SELECT COALESCE(SUM(o.byte_length), 0)::bigint
FROM elitea_storage.objects o
JOIN elitea_storage.buckets b ON b.id = o.bucket_id
WHERE b.project_id = $1 AND b.deleted_at IS NULL AND b.bucket_type <> 'workspace';

-- name: GetArtifactProjectStoragePolicy :one
SELECT project_id, max_object_bytes, max_total_bytes, retention_default_days,
       retention_max_days, attachment_bucket, updated_at
FROM elitea_storage.project_storage_policy
WHERE project_id = $1;

-- name: ListExpiredArtifactObjects :many
SELECT id, bucket_id, key, byte_length, media_type, digest_alg, digest,
       classification, scan_state, expires_at, created_at, updated_at
FROM elitea_storage.objects
WHERE expires_at IS NOT NULL AND expires_at < $1
ORDER BY expires_at
LIMIT $2;

-- name: DeleteArtifactObjectRows :execrows
DELETE FROM elitea_storage.objects WHERE id = ANY(sqlc.arg('ids')::bigint[]);

-- name: GetArtifactBucketOwningProjectUserID :one
-- elitea_storage.buckets has no user-identifying column of its own (S8 never
-- captured a creating user) — the retention sweeper (S14) resolves a
-- notification recipient via centry.project.owner_id instead, the only
-- existing project->user mapping that needs no new schema. See
-- docs/plans/storage-migration-plan.md S14's note on this open question.
SELECT owner_id FROM centry.project WHERE id = $1;

-- name: InsertArtifactBucketExpiryNotification :execrows
INSERT INTO centry.notifications (
    uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at
) VALUES (
    sqlc.arg('notification_uuid')::text::uuid, FALSE,
    sqlc.arg('project_id')::integer, sqlc.arg('user_id')::integer,
    sqlc.arg('meta')::jsonb, 'artifact_bucket_expiring', now(), now()
) ON CONFLICT (uuid) DO NOTHING;

-- name: ListProjectBucketsForTeardown :many
-- The ONE definition of "the buckets project deletion owns": every live bucket
-- row of the project, the hidden workspace bucket (shared/0168) and the system
-- buckets (reports, tasks, index-artifacts) included. Every artifact read
-- above hides the workspace bucket; deletion must not, or its objects leak and
-- the step that counts what is left never reaches zero (#3530).
-- CountProjectBucketsForTeardown below counts exactly this set.
SELECT id, project_id, name, display_name, bucket_type, is_pinned, tags,
       retention_days, expires_at, notified_at, created_at, updated_at, deleted_at
FROM elitea_storage.buckets
WHERE project_id = $1 AND deleted_at IS NULL
ORDER BY name;

-- name: CountProjectBucketsForTeardown :one
-- Counts the rows ListProjectBucketsForTeardown lists: what project deletion
-- still has to purge.
SELECT count(*)::bigint
FROM elitea_storage.buckets
WHERE project_id = $1 AND deleted_at IS NULL;
