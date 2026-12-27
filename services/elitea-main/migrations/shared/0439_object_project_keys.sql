-- 0439_object_project_keys.sql — the keys of the encryption of private files
-- (ADR-0063, story 2 of epic 4513, issue 4515). Nothing writes these tables on
-- its own yet: encryption is not switched on.
--
-- elitea_storage.project_keys
--     one row per project and key version. wrapped_kek is the project key,
--     encrypted under the root of the deployment (`provider`, `root_key_id`);
--     no column holds a key in the clear. One version per project is active and
--     wraps new objects, the others only open old ones. The row goes with its
--     project: the foreign key removes it in the transaction that deletes the
--     project, and refuses a key for a project that does not exist. So a write
--     that comes late cannot make a new key.
-- elitea_storage.key_shreds
--     the record of keys that were destroyed. It holds no key material and has
--     no foreign key, because it outlives the project. A project can have more
--     than one row: a single version can be destroyed too. finished_at is set
--     when no process can hold the key in memory any more. actor is the GUID of
--     the user, or NULL when the platform did it.
-- elitea_storage.closed_classes
--     the data classes of a project that refuse a file that is not encrypted.
--
-- THE PROJECT COLUMN is the GUID of the project. Before the switch to GUIDs that
-- is centry.project.uuid, after it centry.project.id (the uuid column is gone).
-- Migrations run on both, so the DO block reads from the catalog which column
-- holds the GUID, and gives the new columns its type. The switch itself moves a
-- foreign key to centry.project(uuid) to centry.project(id).
--
-- LOCKS. The two foreign keys take SHARE ROW EXCLUSIVE on centry.project until
-- this file commits: the new tables are empty, so that is milliseconds.
-- lock_timeout bounds the wait, and the runner repeats a run that hit it.
--
-- No permission. IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps each
-- file in one transaction.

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
        RAISE EXCEPTION '0439: centry.project has no GUID column (shared 0407 adds it)';
    END IF;

    EXECUTE format($table$
CREATE TABLE IF NOT EXISTS elitea_storage.project_keys (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    project_guid %1$s        NOT NULL,
    version      integer     NOT NULL CHECK (version >= 1),
    state        text        NOT NULL CHECK (state IN ('active', 'retired')),
    provider     text        NOT NULL CHECK (provider IN ('ring', 'transit', 'awskms', 'gcpkms', 'azurekv')),
    root_key_id  text        NOT NULL CHECK (root_key_id <> ''),
    wrapped_kek  bytea       NOT NULL CHECK (octet_length(wrapped_kek) > 0),
    created_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
    retired_at   timestamptz,
    CONSTRAINT project_keys_project_guid_fkey FOREIGN KEY (project_guid)
        REFERENCES centry.project (%2$I) ON DELETE CASCADE,
    CONSTRAINT project_keys_project_guid_version_key UNIQUE (project_guid, version),
    CONSTRAINT project_keys_retired_at_check CHECK ((state = 'retired') = (retired_at IS NOT NULL))
)$table$, guid_type, guid_column);

    EXECUTE format($table$
CREATE TABLE IF NOT EXISTS elitea_storage.key_shreds (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    project_guid %1$s        NOT NULL,
    versions     integer[]   NOT NULL CHECK (cardinality(versions) > 0),
    shredded_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    finished_at  timestamptz CHECK (finished_at >= shredded_at),
    actor        uuid
)$table$, guid_type);

    EXECUTE format($table$
CREATE TABLE IF NOT EXISTS elitea_storage.closed_classes (
    project_guid %1$s        NOT NULL,
    class        text        NOT NULL CHECK (class ~ '^[a-z][a-z0-9_]{0,62}$'),
    closed_at    timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (project_guid, class),
    CONSTRAINT closed_classes_project_guid_fkey FOREIGN KEY (project_guid)
        REFERENCES centry.project (%2$I) ON DELETE CASCADE
)$table$, guid_type, guid_column);
END
$$;

CREATE UNIQUE INDEX IF NOT EXISTS project_keys_one_active
    ON elitea_storage.project_keys (project_guid) WHERE state = 'active';
CREATE INDEX IF NOT EXISTS key_shreds_project_guid_ix
    ON elitea_storage.key_shreds (project_guid);
CREATE INDEX IF NOT EXISTS key_shreds_unfinished_ix
    ON elitea_storage.key_shreds (shredded_at) WHERE finished_at IS NULL;

COMMENT ON COLUMN elitea_storage.project_keys.wrapped_kek IS
    'The project key, encrypted under the root key named by provider and root_key_id. Never in the clear.';
COMMENT ON TABLE elitea_storage.key_shreds IS
    'Destroyed project keys. No key material. Outlives the project on purpose, so it has no foreign key.';
