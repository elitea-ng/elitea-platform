-- 0407_project_and_team_guids.sql — a GUID for every project and every agent
-- team, and the record of the last GUID check (issue 4470).
--
-- centry.project.uuid
-- elitea_chat.agent_teams.uuid
--     a random UUID version 4, unique, never null and kept for life. The
--     DEFAULT gives one to every insert that does not name the column, so a
--     server of the previous release, a seed or a fixture keeps working
--     unchanged and its rows get a GUID as well. Nothing reads the columns yet.
-- elitea_runtime.guid_check
--     one row: when elitea-migrate last checked the GUIDs of all objects, how
--     many were missing, and which ones two objects share. The step after the
--     histories (internal/guids) writes it.
--
-- LOCKS. Both tables hold one row per project or team. The column is added
-- without a default, which changes the catalog only, and the rows are then
-- filled by an UPDATE, so the tables are not rewritten. ACCESS EXCLUSIVE is
-- held on both until this file commits: milliseconds for thousands of rows.
-- lock_timeout bounds the wait, and the runner repeats a run that hit it.
--
-- guid_check serves the preparation only: the switch to GUIDs reads the present
-- state itself and drops the table.
--
-- No permission. IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps each
-- file in one transaction.

SELECT set_config('lock_timeout', '5s', true);

ALTER TABLE centry.project ADD COLUMN IF NOT EXISTS uuid uuid;
ALTER TABLE centry.project ALTER COLUMN uuid SET DEFAULT gen_random_uuid();
UPDATE centry.project SET uuid = gen_random_uuid() WHERE uuid IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS project_uuid_key ON centry.project (uuid);
ALTER TABLE centry.project ALTER COLUMN uuid SET NOT NULL;

ALTER TABLE elitea_chat.agent_teams ADD COLUMN IF NOT EXISTS uuid uuid;
ALTER TABLE elitea_chat.agent_teams ALTER COLUMN uuid SET DEFAULT gen_random_uuid();
UPDATE elitea_chat.agent_teams SET uuid = gen_random_uuid() WHERE uuid IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS agent_teams_uuid_key ON elitea_chat.agent_teams (uuid);
ALTER TABLE elitea_chat.agent_teams ALTER COLUMN uuid SET NOT NULL;

CREATE TABLE IF NOT EXISTS elitea_runtime.guid_check (
    only_row   boolean     PRIMARY KEY DEFAULT true CHECK (only_row),
    checked_at timestamptz NOT NULL,
    missing    bigint      NOT NULL CHECK (missing >= 0),
    duplicates jsonb       NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(duplicates) = 'array')
);
