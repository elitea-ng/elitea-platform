-- 0408_storage_guid_copies.sql — the state of the storage copy to names with
-- GUIDs (issue 4471).
--
-- The name of a stored object holds the project number. With the setting
-- STORAGE_GUID_COPIES=copy, elitea-main keeps a second copy of every project
-- object under a name with the project's GUID. These tables hold what a restart
-- and another replica need. All of them are empty while the setting is off.
--
-- guid_stores     one row per physical bucket: the setting it runs with and its
--                 last complete pass.
-- guid_projects   one row per bucket and project: the GUID its copies are under
--                 (kept here because the project row is deleted before its
--                 objects are), the counts of the last pass, and
--                 clean_started_at: the start of the last pass that found both
--                 lists equal.
-- guid_copies     one row per object. `name` is the part of the object's name
--                 after the project. A writer marks the row `pending` before it
--                 touches the object and clears the mark when both names agree,
--                 so a process that stops in between leaves the mark. `revision`
--                 grows with every mark: only the last writer can clear it.
--                 source_* and copy_etag identify the two versions that agreed.
--
-- No foreign key to centry.project: the rows must outlive the project until its
-- copies are deleted. None between these tables either: a write of an object must
-- not fail because another replica removes the state at that moment. A deleted object leaves no row, so no name is kept.
--
-- AT THE SWITCH TO GUIDS these tables are not converted: project_id is the
-- number in the old names, and it must stay that number. The switch drops
-- guid_copies, because nothing is written under two names after it. guid_stores
-- and guid_projects stay until the old objects are deleted, since they say which
-- buckets and numbers to delete; the step that deletes them drops both tables.
--
-- No permission. IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps each
-- file in one transaction.

CREATE TABLE IF NOT EXISTS elitea_storage.guid_stores (
    store            text        PRIMARY KEY,
    mode             text        NOT NULL CHECK (mode IN ('off', 'copy', 'remove')),
    pass_started_at  timestamptz,
    pass_finished_at timestamptz,
    updated_at       timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS elitea_storage.guid_projects (
    store            text        NOT NULL,
    project_id       bigint      NOT NULL CHECK (project_id > 0),
    guid             uuid        NOT NULL,
    clean_started_at timestamptz,
    uploads_until    timestamptz,
    objects          bigint      NOT NULL DEFAULT 0,
    bytes            bigint      NOT NULL DEFAULT 0,
    copied           bigint      NOT NULL DEFAULT 0,
    failed           bigint      NOT NULL DEFAULT 0,
    last_error       text        NOT NULL DEFAULT '',
    updated_at       timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (store, project_id)
);

CREATE TABLE IF NOT EXISTS elitea_storage.guid_copies (
    store           text        NOT NULL,
    project_id      bigint      NOT NULL,
    name            text        NOT NULL,
    revision        bigint      NOT NULL DEFAULT 1,
    pending         boolean     NOT NULL DEFAULT true,
    marked_at       timestamptz NOT NULL DEFAULT clock_timestamp(),
    source_etag     text        NOT NULL DEFAULT '',
    source_modified timestamptz,
    copy_etag       text        NOT NULL DEFAULT '',
    PRIMARY KEY (store, project_id, name)
);

CREATE INDEX IF NOT EXISTS guid_copies_pending_idx
    ON elitea_storage.guid_copies (store, project_id) WHERE pending;
