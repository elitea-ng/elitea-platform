-- 0416_vector_guid_keys.sql — the state of the pass that adds the GUID keys to
-- the points of the vector store (issue 4472).
--
-- Every point in the vector store holds the NUMBER of its project in the
-- payload key `project_id`. The pass in elitea-main adds the GUID of the project
-- (`project_guid`) and, for the points of a toolkit or an agent, the GUID of
-- that object (`toolkit_guid`, `agent_guid`). The vectors and the text are not
-- touched, and nothing is embedded again. The GUIDs are read from this
-- database; the pass never takes one from a point.
--
-- The vector store itself shows what is left to do, so these tables hold only
-- what a restart, another replica and the status command need:
--
-- vector_guid_pass      one row. started_at / finished_at tell whether the last
--                       pass ended: a pass that was stopped is continued by the
--                       next one, which skips the projects it had checked.
--                       orphan_* count the points of projects that no longer
--                       exist: they get no GUID.
-- vector_guid_projects  one row per project. verified_started_at is the start
--                       of the last comparison that found no point of the project
--                       without its keys; a write after that moment by a server
--                       of the previous release is found by the next pass.
--                       unresolved_points counts the points of an agent or
--                       toolkit that no longer exists: they hold the project's
--                       GUID and no other.
--
-- project_id is the number: the table serves the preparation only, and the
-- switch to GUIDs drops it. No foreign key: a project's row must not block its
-- deletion, and a pass settles the rows of projects that are gone.
--
-- No permission. IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps each
-- file in one transaction.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.vector_guid_pass (
    singleton        boolean     PRIMARY KEY DEFAULT true CHECK (singleton),
    started_at       timestamptz,
    finished_at      timestamptz,
    stamped          bigint      NOT NULL DEFAULT 0,
    orphan_projects  bigint      NOT NULL DEFAULT 0,
    orphan_points    bigint      NOT NULL DEFAULT 0,
    updated_at       timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS elitea_runtime.vector_guid_projects (
    project_id          bigint      PRIMARY KEY CHECK (project_id > 0),
    guid                uuid        NOT NULL,
    verified_started_at timestamptz,
    stamped             bigint      NOT NULL DEFAULT 0,
    unresolved_points   bigint      NOT NULL DEFAULT 0,
    last_error          text        NOT NULL DEFAULT '',
    updated_at          timestamptz NOT NULL DEFAULT clock_timestamp()
);
