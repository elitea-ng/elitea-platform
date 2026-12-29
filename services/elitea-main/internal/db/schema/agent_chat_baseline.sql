-- SQLC compiler projection for the current EliteA tenant chat tables used by
-- the first direct agent-execution slice.
--
-- This file is NOT a runtime migration. These tables already exist in each
-- p_<project_id> schema and remain owned by the current tenant-schema lifecycle.
-- Keep this projection aligned with the deployed PostgreSQL shape.

CREATE TABLE chat_conversations (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name varchar NOT NULL,
    is_private boolean NOT NULL DEFAULT TRUE,
    author_id uuid NOT NULL,
    meta jsonb NOT NULL DEFAULT '{}'::jsonb,
    source varchar(64) NOT NULL DEFAULT 'elitea',
    instructions varchar,
    created_at timestamp NOT NULL DEFAULT now(),
    updated_at timestamp
);

CREATE TABLE chat_participants (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    seq bigint NOT NULL,
    entity_name varchar NOT NULL,
    entity_meta jsonb NOT NULL DEFAULT '{}'::jsonb,
    meta json NOT NULL DEFAULT '{}'::json,
    -- tenant/0162
    kind text
);

CREATE TABLE chat_participant_mapping (
    id serial PRIMARY KEY,
    conversation_id uuid NOT NULL REFERENCES chat_conversations(id),
    participant_id uuid NOT NULL REFERENCES chat_participants(id),
    entity_settings jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamp NOT NULL DEFAULT now(),
    updated_at timestamp,
    -- tenant/0162
    persona jsonb,
    UNIQUE (participant_id, conversation_id)
);

CREATE TABLE chat_message_group (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    seq bigint NOT NULL,
    author_participant_id uuid NOT NULL REFERENCES chat_participants(id),
    conversation_id uuid NOT NULL REFERENCES chat_conversations(id),
    sent_to_id uuid REFERENCES chat_participants(id),
    reply_to_id uuid REFERENCES chat_message_group(id),
    meta jsonb NOT NULL DEFAULT '{}'::jsonb,
    is_streaming boolean NOT NULL DEFAULT FALSE,
    created_at timestamp NOT NULL DEFAULT now(),
    updated_at timestamp,
    task_id varchar(64),
    -- tenant/0162
    author_kind text,
    addressed_to uuid[] NOT NULL DEFAULT '{}',
    visibility text NOT NULL DEFAULT 'all',
    cause text
);

CREATE TABLE chat_message_items (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    seq bigint NOT NULL,
    item_type varchar(50) NOT NULL,
    order_index integer NOT NULL,
    meta jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamp NOT NULL DEFAULT now(),
    updated_at timestamp,
    message_group_id uuid NOT NULL REFERENCES chat_message_group(id)
);

CREATE TABLE chat_messages_text (
    id uuid PRIMARY KEY REFERENCES chat_message_items(id) ON DELETE CASCADE,
    content text NOT NULL
);

-- Existing current-schema trace projection. This is a SQLC compiler input,
-- not a migration; the tenant lifecycle remains the table owner.
CREATE TABLE chat_message_trace_step (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    seq bigint NOT NULL,
    message_group_id uuid NOT NULL REFERENCES chat_message_group(id) ON DELETE CASCADE,
    kind text NOT NULL,
    run_id text,
    parent_agent_name text,
    parent_agent_call_id text,
    started_at timestamptz,
    finished_at timestamptz,
    is_error boolean NOT NULL DEFAULT FALSE,
    has_visible_content boolean NOT NULL DEFAULT TRUE,
    tool_name text,
    tool_inputs jsonb,
    tool_output text,
    finish_reason text,
    step_type text,
    text text,
    thinking text,
    model_name text,
    attrs jsonb
);

-- Existing current-schema support-assistant context projection. This is a
-- SQLC compiler input only, not a migration or a replacement schema.
CREATE TABLE chat_messages_context (
    context_data jsonb NOT NULL,
    context_type text,
    id uuid PRIMARY KEY REFERENCES chat_message_items(id) ON DELETE CASCADE
);

-- Chat attachment payload child, the third 1:1 sibling of chat_messages_text
-- and chat_messages_context above. This is a SQLC compiler input only: the
-- tenant migration chain owns the real DDL, in
-- migrations/tenant/0127_chat_message_attachment_items.sql (#606 option 1),
-- and this declaration must never be read as the definition of the table.
--
-- Column-for-column identical to 0127, which in turn is MEASURED from the
-- pg_catalog dump of the live legacy database
-- (testdata/postgres/legacy-centry-catalog.json, schema p_1) rather than
-- transcribed from the legacy SQLAlchemy model. Two details that look like
-- oversights here are load-bearing and are copied deliberately:
--
--   * `content` is `json`, NOT `jsonb`. The deployed column is `json`, and in
--     a deployment where the legacy runtime and this service both touch the
--     row, `jsonb` would normalise whitespace, reorder keys and drop
--     duplicates, so the bytes read back would not be the bytes written. 0127
--     records the same reasoning at length.
--   * There is no index beyond the primary key, because the deployed table has
--     none and the only access path is a join on `id` from chat_message_items.
--
-- The item_type discriminator that selects this payload is the literal
-- `attachment_message` (elitea_core/models/message_items/attachment.py:15-17
-- `polymorphic_identity`), NOT `attachment`.
CREATE TABLE chat_messages_attachment (
    id uuid PRIMARY KEY REFERENCES chat_message_items(id) ON DELETE CASCADE,
    name varchar(256) NOT NULL,
    bucket varchar(256) NOT NULL,
    attachment_type varchar(256) NOT NULL,
    content json
);

-- Canvas payload tables (tenant migration 0129), projected because the turn
-- resolvers read a canvas's NEWEST version into the chat history the model is
-- shown (agent_chat.sql). Same columns as 0129; the authors table is omitted
-- because no query here reads it.
CREATE TABLE chat_messages_canvas (
    name text NOT NULL,
    canvas_type varchar NOT NULL,
    id uuid PRIMARY KEY REFERENCES chat_message_items(id) ON DELETE CASCADE
);

CREATE TABLE chat_canvas_versions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    seq bigint NOT NULL,
    code_language varchar(32),
    canvas_content text NOT NULL,
    canvas_item_id uuid NOT NULL REFERENCES chat_messages_canvas(id) ON DELETE CASCADE,
    created_at timestamp NOT NULL DEFAULT now()
);

-- Current application/tool ownership projection used only to keep admission
-- queries type-checked. The tenant schema lifecycle continues to own this
-- already-existing table; this compiler input is not a migration.
CREATE TABLE entity_tool_mapping (
    id serial PRIMARY KEY,
    tool_id uuid NOT NULL,
    entity_id uuid NOT NULL,
    entity_version_id uuid NOT NULL,
    entity_type varchar NOT NULL,
    created_at timestamp NOT NULL DEFAULT now(),
    updated_at timestamp,
    selected_tools jsonb,
    keep_ready boolean NOT NULL DEFAULT false,
    CONSTRAINT entity_tool_mapping_version_tool_type_unique
        UNIQUE (entity_version_id, tool_id, entity_type)
);

-- Existing current-schema Skills projections used only to keep direct
-- application admission type-checked. These declarations are SQLC compiler
-- inputs, not migrations; the tenant schema lifecycle remains their owner.
CREATE TABLE skills (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name varchar(128) NOT NULL,
    description varchar(2304) NOT NULL,
    owner_id uuid NOT NULL,
    author_id uuid NOT NULL,
    created_at timestamp NOT NULL DEFAULT now(),
    meta jsonb DEFAULT '{}'::jsonb
);

CREATE TABLE skill_versions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    skill_id uuid NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
    name varchar(128) NOT NULL DEFAULT 'base',
    instructions text NOT NULL,
    author_id uuid NOT NULL,
    created_at timestamp NOT NULL DEFAULT now(),
    meta jsonb DEFAULT '{}'::jsonb,
    CONSTRAINT skill_version_name_unique UNIQUE (skill_id, name)
);

CREATE TABLE entity_skill_mapping (
    id serial PRIMARY KEY,
    entity_version_id uuid NOT NULL,
    entity_type varchar(50) NOT NULL,
    skill_id uuid NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
    skill_version_id uuid REFERENCES skill_versions(id),
    created_at timestamp NOT NULL DEFAULT now(),
    updated_at timestamp,
    CONSTRAINT entity_skill_mapping_unique
        UNIQUE (entity_version_id, skill_id, entity_type)
);

-- tenant/0162_chat_participant_kinds.sql: the persona snapshot of a soul.
CREATE FUNCTION chat_persona_of(soul jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(soul) = 'object' THEN
        NULLIF(jsonb_strip_nulls(jsonb_build_object(
            'display_name', soul ->> 'display_name',
            'pronouns', soul ->> 'pronouns',
            'role', soul ->> 'role')), '{}'::jsonb)
    END
$$;
