-- 0451_project_backups.sql — project backup and restore (issue 3920).
--
-- centry.project_backup_jobs
--     the journal of the work: one row for a backup and one row for a restore.
--     The row is claimed under a lease, the worker renews it (heartbeat_at), a
--     worker that died leaves a lease that runs out and another worker takes
--     the row again. cancel_requested is read between the steps. At most one
--     job of a project is queued or running (the unique index below).
--     sealed_key is the key of an encrypted archive, sealed by the platform's
--     sealer. It is deleted when the job ends, is cancelled or expires. The
--     passphrase is never stored; no column holds it, and no column holds a
--     secret value. report holds counts and names, never a value.
--     applied_at and applied_report are the marker of a restore: the code writes
--     them in the SAME transaction as the objects, so a job that is taken again
--     after a crash never applies twice. The state `partial` ends a restore
--     whose objects were written and whose later parts (passwords and keys,
--     members) failed. Finished rows are deleted after 90 days (the runner).
-- centry.project_backup_archives
--     job_id is the backup job that made the archive (no foreign key: the job
--     rows are deleted after 90 days and the archive is cleaned up on its own
--     clock). The runner uses it to end the half-made archive of a job that was
--     taken again, and to clean up a ready archive of a job that failed.
--     the archives that the server keeps: the output of a backup and the
--     upload of a restore preview. The bytes are in the object store under the
--     project, in the hidden system bucket `project-backups`, so the delete of
--     the project removes them with the other buckets. An archive is kept 7
--     days (expires_at); at most 10 for a project (the code checks it).
--
-- THE PROJECT COLUMN is the GUID of the project: before the switch to GUIDs
-- centry.project.uuid, after it centry.project.id. The DO block reads the
-- catalog, as shared 0439 does, and gives the new columns that type.
-- target_project_id has no cascade: a restore that made a project keeps its
-- history when the project is deleted.
--
-- LOCKS. The foreign keys take SHARE ROW EXCLUSIVE on centry.project until this
-- file commits; the new tables are empty. lock_timeout bounds the wait.
--
-- PERMISSIONS. Three, in `default` mode, granted to the project role `admin`
-- only (the pattern of 0438), and to a project role that was saved with its own
-- permission list:
--   project.backup.create    make, list, read, cancel and delete a backup
--   project.backup.download  download the archive of a backup
--   project.restore.apply    preview and apply a restore, read the restores
-- No role of administration mode holds them. A platform administrator reaches a
-- project through the console's normal administration mode.
--
-- IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps each file.

SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    guid_column name;
    guid_type   text;
BEGIN
    SELECT attname, format_type(atttypid, atttypmod)
      INTO guid_column, guid_type
      FROM pg_attribute
     WHERE attrelid = 'centry.project'::regclass
       AND attname IN ('uuid', 'id')
       AND atttypid = 'uuid'::regtype
       AND NOT attisdropped
     ORDER BY attname = 'uuid' DESC
     LIMIT 1;
    IF guid_column IS NULL THEN
        RAISE EXCEPTION '0451: centry.project has no GUID column (shared 0407 adds it)';
    END IF;

    EXECUTE format($table$
CREATE TABLE IF NOT EXISTS centry.project_backup_archives (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    project_guid   %1$s        NOT NULL,
    origin         text        NOT NULL CHECK (origin IN ('backup', 'upload')),
    state          text        NOT NULL CHECK (state IN ('pending', 'ready', 'failed', 'deleted')),
    created_by     uuid        NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at     timestamptz NOT NULL,
    object_key     text,
    size_bytes     bigint      CHECK (size_bytes IS NULL OR size_bytes >= 0),
    sha256         text        CHECK (sha256 IS NULL OR sha256 ~ '^[0-9a-f]{64}$'),
    encrypted      boolean     NOT NULL DEFAULT false,
    format_schema  text,
    platform_version text,
    categories     text[]      NOT NULL DEFAULT ARRAY['definitions']::text[],
    summary        jsonb       NOT NULL DEFAULT '{}'::jsonb,
    job_id         uuid,
    CONSTRAINT project_backup_archives_project_fkey FOREIGN KEY (project_guid)
        REFERENCES centry.project (%2$I) ON DELETE CASCADE
)$table$, guid_type, guid_column);

    EXECUTE format($table$
CREATE TABLE IF NOT EXISTS centry.project_backup_jobs (
    id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    project_guid      %1$s        NOT NULL,
    kind              text        NOT NULL CHECK (kind IN ('backup', 'restore')),
    state             text        NOT NULL DEFAULT 'queued'
                          CHECK (state IN ('queued', 'running', 'succeeded', 'partial', 'failed', 'canceled')),
    created_by        uuid        NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT clock_timestamp(),
    started_at        timestamptz,
    finished_at       timestamptz,
    lease_owner       text,
    lease_until       timestamptz,
    heartbeat_at      timestamptz,
    attempts          integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    cancel_requested  boolean     NOT NULL DEFAULT false,
    categories        text[]      NOT NULL DEFAULT ARRAY['definitions']::text[],
    encrypted         boolean     NOT NULL DEFAULT false,
    sealed_key        bytea,
    archive_id        uuid        REFERENCES centry.project_backup_archives (id) ON DELETE SET NULL,
    target_mode       text        CHECK (target_mode IS NULL OR target_mode IN ('new_project', 'this_project')),
    target_name       text,
    target_project_guid %1$s,
    progress_done     integer     NOT NULL DEFAULT 0 CHECK (progress_done >= 0),
    progress_total    integer     NOT NULL DEFAULT 0 CHECK (progress_total >= 0),
    report            jsonb       NOT NULL DEFAULT '{}'::jsonb,
    error_reason      text,
    applied_at        timestamptz,
    applied_report    jsonb,
    CONSTRAINT project_backup_jobs_project_fkey FOREIGN KEY (project_guid)
        REFERENCES centry.project (%2$I) ON DELETE CASCADE,
    CONSTRAINT project_backup_jobs_target_fkey FOREIGN KEY (target_project_guid)
        REFERENCES centry.project (%2$I) ON DELETE SET NULL,
    CONSTRAINT project_backup_jobs_restore_target_check
        CHECK (kind = 'backup' OR target_mode IS NOT NULL)
)$table$, guid_type, guid_column);
END
$$;

-- Attempts to open an encrypted archive, per person. The limit holds across
-- replicas because every replica counts here. A row holds a person and a time,
-- never an archive, a project or a passphrase.
CREATE TABLE IF NOT EXISTS centry.project_backup_attempts (
    id     uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    person uuid        NOT NULL,
    at     timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS project_backup_attempts_person_ix
    ON centry.project_backup_attempts (person, at);

-- One job of a project that is not finished.
CREATE UNIQUE INDEX IF NOT EXISTS project_backup_jobs_one_active
    ON centry.project_backup_jobs (project_guid) WHERE state IN ('queued', 'running');
CREATE INDEX IF NOT EXISTS project_backup_jobs_target_ix
    ON centry.project_backup_jobs (target_project_guid) WHERE target_project_guid IS NOT NULL;
CREATE INDEX IF NOT EXISTS project_backup_jobs_claim_ix
    ON centry.project_backup_jobs (lease_until) WHERE state IN ('queued', 'running');
CREATE INDEX IF NOT EXISTS project_backup_archives_project_ix
    ON centry.project_backup_archives (project_guid, created_at DESC);
CREATE INDEX IF NOT EXISTS project_backup_archives_expiry_ix
    ON centry.project_backup_archives (expires_at) WHERE state IN ('pending', 'ready');

COMMENT ON TABLE centry.project_backup_jobs IS
    'The journal of project backups and restores (issue 3920). Holds counts and names, never a secret value or a passphrase.';
COMMENT ON COLUMN centry.project_backup_jobs.sealed_key IS
    'The key of an encrypted archive, sealed by the platform. Deleted when the job ends, is cancelled or expires. The passphrase is never stored.';
COMMENT ON COLUMN centry.project_backup_jobs.created_by IS
    'The GUID of the person who asked.';
COMMENT ON TABLE centry.project_backup_archives IS
    'The archives that the server keeps for 7 days: the output of a backup and the upload of a restore preview. The bytes are in the project bucket project-backups.';

-- ── the permissions ──────────────────────────────────────────────────────────
DO $$
BEGIN

IF to_regclass('public.auth_core__role') IS NULL
   OR to_regclass('public.auth_core__role_permission') IS NULL THEN
    RAISE NOTICE '0451: auth_core tables absent, nothing to grant';
    RETURN;
END IF;

INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT role.id, grant_row.permission
FROM public.auth_core__role AS role
CROSS JOIN (VALUES
    ('project.backup.create'),
    ('project.backup.download'),
    ('project.restore.apply')
) AS grant_row(permission)
WHERE role.mode = 'default' AND role.name = 'admin'
ON CONFLICT (role_id, permission) DO NOTHING;

IF to_regclass('public.auth_core__project_role') IS NULL
   OR to_regclass('public.auth_core__project_role_permission') IS NULL THEN
    RAISE NOTICE '0451: no per-project permission tables, central grants are the whole story here';
    RETURN;
END IF;

INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission)
SELECT DISTINCT overridden.project_id, overridden.role_id, grant_row.permission
FROM (
    SELECT DISTINCT project_id, role_id
    FROM public.auth_core__project_role_permission
    WHERE role_id IS NOT NULL
) AS overridden
JOIN public.auth_core__project_role AS project_role
  ON project_role.id = overridden.role_id
 AND project_role.project_id = overridden.project_id
CROSS JOIN (VALUES
    ('project.backup.create', ARRAY['admin']),
    ('project.backup.download', ARRAY['admin']),
    ('project.restore.apply', ARRAY['admin'])
) AS grant_row(permission, roles)
WHERE project_role.name = ANY (grant_row.roles)
ON CONFLICT (project_id, role_id, permission) DO NOTHING;

END
$$;
