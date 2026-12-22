-- 0408_chat_templates.sql — chat templates of a project (issue 4237).
--
-- A TEMPLATE is a project's saved set of chat participants: agents,
-- pipelines, toolkits, MCPs and skills. A project keeps at most five. One of
-- them can be the default: a new chat the web opens starts with the default
-- template's participants, added through the same participant path a person
-- uses by hand (so the person's own permissions, archived or unavailable
-- agents and the limits apply, and a participant the person may not use is
-- left out). A template grants nothing; it only names things.
--
-- elitea_chat.chat_templates
--   slot        1..5, unique per project. THE LIMIT OF FIVE IS THIS COLUMN:
--               the CHECK bounds it and the UNIQUE key allows one row per
--               slot, so no number of concurrent saves can store a sixth
--               template. A save takes the lowest free slot and retries when
--               a concurrent save took it first (the handler's loop); a full
--               project answers a refusal, never a constraint error.
--   name        unique per project, case-insensitively.
--   is_default  at most one per project: the partial unique index below. A
--               save that makes a template the default clears the previous
--               one in the same transaction; two saves racing for it leave
--               one winner and a conflict for the other.
--   created_by  the user who saved it. Not a foreign key: users are central
--               (auth_core__user), and a template outlives nobody's account.
--
-- elitea_chat.chat_template_participants
--   One row per participant, in order. The participant is stored by ID, never
--   by name: kind (agent | pipeline | toolkit | mcp | skill), the entity's id
--   and the project that owns it (the template's own project, or the public
--   project for an agent or pipeline of the shared catalogue). A name is
--   READ when the template is listed, so a rename shows at once. There is no
--   foreign key: the entity lives in a tenant schema. A deleted entity is not
--   found when the template is read and drops out of the answer, and the next
--   save of the template removes the row.
--
-- WHY SHARED, NOT TENANT. As 0233 records for agent teams: one central table
-- keyed by project keeps the feature in one file, project_id is a column and
-- never a schema name, and deleting the project deletes its templates. No new
-- permission: writes take the project settings permission and reads take the
-- project read permission, both seeded long ago.
--
-- Additive only. Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_chat;

CREATE TABLE IF NOT EXISTS elitea_chat.chat_templates (
    id          bigserial   PRIMARY KEY,
    project_id  integer     NOT NULL REFERENCES centry.project (id) ON DELETE CASCADE,
    slot        smallint    NOT NULL CHECK (slot BETWEEN 1 AND 5),
    name        text        NOT NULL CHECK (btrim(name) <> '' AND char_length(name) <= 128),
    is_default  boolean     NOT NULL DEFAULT false,
    created_by  bigint      NOT NULL CHECK (created_by > 0),
    created_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT chat_templates_project_slot_key UNIQUE (project_id, slot)
);

CREATE UNIQUE INDEX IF NOT EXISTS chat_templates_project_name_key
    ON elitea_chat.chat_templates (project_id, lower(name));

CREATE UNIQUE INDEX IF NOT EXISTS chat_templates_one_default_key
    ON elitea_chat.chat_templates (project_id) WHERE is_default;

CREATE TABLE IF NOT EXISTS elitea_chat.chat_template_participants (
    template_id        bigint   NOT NULL REFERENCES elitea_chat.chat_templates (id) ON DELETE CASCADE,
    position           smallint NOT NULL CHECK (position BETWEEN 1 AND 20),
    kind               text     NOT NULL CHECK (kind IN ('agent', 'pipeline', 'toolkit', 'mcp', 'skill')),
    entity_id          bigint   NOT NULL CHECK (entity_id > 0),
    entity_project_id  bigint   NOT NULL CHECK (entity_project_id > 0),
    PRIMARY KEY (template_id, position),
    CONSTRAINT chat_template_participants_entity_key
        UNIQUE (template_id, kind, entity_project_id, entity_id)
);
