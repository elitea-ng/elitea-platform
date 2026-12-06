-- 0316_notifications_platform_scope.sql — a notification can belong to the
-- platform, and its timestamps carry a zone (ADR-0058 "Third round: data
-- model" finding D-8, story E11.5a, issue #2485).
--
--   centry.notifications.project_id
--       NOT NULL is dropped. NULL is a platform notification: one that no
--       project owns, such as a security signal for a holder of a central
--       permission who belongs to no project (E5.6, #2408), or a personal
--       access token about to expire. Writers used to borrow a project (the
--       PAT expiry notice picked the owner's project, else any membership,
--       else 0); they now write NULL. Ownership is unchanged: every read of
--       this table is scoped to the user (user_id), and the project in the
--       notification routes is authorization context only. A query that
--       filters on a project (project_id = $1) never matches a platform row.
--
--   centry.notifications.created_at, updated_at
--       timestamp -> timestamptz. The stored values are UTC (the writers
--       stamp now() AT TIME ZONE 'UTC', or now() on a UTC server), so each
--       is read as UTC: USING col AT TIME ZONE 'UTC' keeps every instant.
--       sync_at (0144) is already timestamptz; the sync cursor (sync_at,
--       id) is unaffected. A column that is already timestamptz is left as
--       it is, so the file is idempotent.
--
-- The type change rewrites the table under an ACCESS EXCLUSIVE lock: one
-- row per notification ever kept for a user, so seconds on a large
-- deployment, during which notification writes wait. The upgrade note
-- says so.
--
-- Rolling upgrade: a replica of the previous release writes a project and
-- a zone-less UTC timestamp, which PostgreSQL reads in the session zone.
-- Where that zone is UTC (the default of the chart's database) the instant
-- is kept; on a server in another zone, rows an old replica writes during
-- the rollout are off by the offset. An old replica reads project_id into a
-- non-null integer, so it fails to read a platform row: the only writer of
-- one in this release is the PAT expiry notice, sent through the new Main,
-- and the owner's notification list on an old replica fails until the
-- rollout ends.
--
-- No BEGIN/COMMIT: the ledgered runner wraps the file. No table, no index,
-- no permission.

DO $$
DECLARE
    v_column text;
BEGIN
    IF to_regclass('centry.notifications') IS NULL THEN
        RAISE NOTICE 'centry.notifications is absent; notification platform scope skipped';
        RETURN;
    END IF;

    ALTER TABLE centry.notifications ALTER COLUMN project_id DROP NOT NULL;

    FOREACH v_column IN ARRAY ARRAY['created_at', 'updated_at'] LOOP
        IF EXISTS (SELECT 1 FROM information_schema.columns
                    WHERE table_schema = 'centry' AND table_name = 'notifications'
                      AND column_name = v_column
                      AND data_type = 'timestamp without time zone') THEN
            EXECUTE format(
                'ALTER TABLE centry.notifications ALTER COLUMN %1$I TYPE timestamptz USING %1$I AT TIME ZONE ''UTC''',
                v_column);
        END IF;
    END LOOP;

    -- The defaults of the dev baseline (now()) are zone-aware already; the
    -- legacy shape has none on updated_at. Set the instant explicitly.
    ALTER TABLE centry.notifications ALTER COLUMN created_at SET DEFAULT clock_timestamp();

    COMMENT ON COLUMN centry.notifications.project_id IS
        'The project the notification is about, or NULL for a platform notification that no project owns (0316, issue 2485). Reads are scoped to user_id; a project filter never matches a NULL.';
END
$$;
