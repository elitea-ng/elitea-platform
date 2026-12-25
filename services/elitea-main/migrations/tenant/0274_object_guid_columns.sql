-- 0274_object_guid_columns.sql — a GUID for every other object of a project
-- and an internal order for the tables that are read in the order of their
-- number (ADR-0068, epic 4672, issue 4673). Shared 0435 does the same for the
-- shared tables and the tokens; read its header for the reasons.
--
-- uuid
--     A random UUID version 4, unique, never null and kept for life, with a
--     random default, so an insert that does not name the column (a server of
--     the previous release, a seed, a fixture) gets one. A table without the
--     column gets it with one ADD COLUMN with a volatile default: the table is
--     written once, no trigger fires, and no row is ever without a GUID. A table
--     that has the column (the chats, messages, participants, folders,
--     configurations and the evaluation tables) is completed as tenant 0266
--     does it: NULL values are filled, the default is set, and NOT NULL is set,
--     or CHECK (uuid IS NOT NULL) NOT VALID on a table of more than 32 MB, which
--     reads nothing and binds every later write. The unique index is made if it
--     is missing. A message table is complete already on every database that
--     the bootstrap built (the column has a default and no row is NULL), so it
--     is not locked more than for the catalog.
--
-- seq
--     "Internal order, not an id, never sent." Its old rows hold their old
--     number, a new row takes the next value of a sequence that starts after
--     the highest. Messages, items, trace steps, mappings, canvas versions,
--     frames, configurations, runs and memory entries are read in the order of
--     their number (ties of `created_at`, "the first configuration of a type",
--     "the latest run"): after the switch they read seq. The column is made as
--     a STORED generated column of id and the expression is dropped at once, so
--     the table is written once with no UPDATE: the sync triggers of the chat
--     tables would stamp every row of an UPDATE and send it to every client.
--
-- NOT HERE. chat_messages_text, _context, _attachment and _canvas share the
-- primary key of chat_message_items, so they take the GUID of their item at the
-- switch. chat_canvas_version_authors, chat_selected_conversations,
-- chat_sync_tombstones, application_variables, index_meta and
-- project_proactivity_settings are join, journal or setting rows.
--
-- LOCKS. As in shared 0435: ACCESS EXCLUSIVE until the history commits, one
-- write of each table that gets a column, one read for each unique index.
-- lock_timeout bounds each wait and the runner repeats a run that hit it.
--
-- IDEMPOTENT, and guarded on each table: a fixture tenant schema without a
-- table has nothing to alter. No permission. No BEGIN/COMMIT.

SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    v_table   text;
    v_rel     regclass;
    v_schema  name;
    v_name    name;
    v_type    regtype;
    v_notnull boolean;
    v_default boolean;
    v_unique  boolean;
    v_isuuid  boolean;
    v_twice   boolean;
    v_max     bigint;
    v_seq     text;
BEGIN
    -- ── the GUID of every object that has none ─────────────────────────────
    FOREACH v_table IN ARRAY ARRAY[
        'chat_canvas_versions', 'chat_message_context_view_frames', 'chat_message_feedback',
        'chat_message_trace_step', 'conversation_skills', 'delegation_grants',
        'eval_case_runs', 'eval_dataset_cases', 'eval_human_scores', 'eval_results',
        'inbound_webhook_deliveries', 'monitoring_turn_results',
        'personal_memory_entries', 'agent_memory_entries',
        'pipeline_schedules', 'pipeline_triggers', 'project_folders', 'skill_trust',
        'skill_version_files', 'social_feedbacks', 'social_likes', 'social_pins', 'tags',
        -- Have the column: they get only what they lack.
        'chat_conversation_folders', 'chat_participants', 'chat_message_group', 'chat_message_items',
        'configuration', 'eval_datasets', 'eval_dimensions', 'eval_runs', 'eval_suites', 'monitoring_runs'
    ] LOOP
        v_rel := to_regclass(v_table);
        CONTINUE WHEN v_rel IS NULL;
        -- A name that is not in the project schema is another schema's table.
        CONTINUE WHEN (SELECT c.relnamespace::regnamespace::text FROM pg_class AS c WHERE c.oid = v_rel) <> quote_ident(current_schema());
        SELECT n.nspname, c.relname INTO v_schema, v_name
          FROM pg_class AS c JOIN pg_namespace AS n ON n.oid = c.relnamespace WHERE c.oid = v_rel;
        SELECT a.atttypid::regtype INTO v_type FROM pg_attribute AS a
         WHERE a.attrelid = v_rel AND a.attname = 'id' AND a.attnum > 0 AND NOT a.attisdropped;
        CONTINUE WHEN v_type IS NULL OR v_type NOT IN ('smallint'::regtype, 'integer'::regtype, 'bigint'::regtype);

        IF NOT EXISTS (SELECT 1 FROM pg_attribute
                        WHERE attrelid = v_rel AND attname = 'uuid' AND attnum > 0 AND NOT attisdropped) THEN
            EXECUTE format('ALTER TABLE %s ADD COLUMN uuid uuid NOT NULL DEFAULT gen_random_uuid()', v_rel);
            EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS %I ON %s (uuid)', v_name || '_uuid_key', v_rel);
            CONTINUE;
        END IF;

        -- The column is there: make it complete, as tenant 0266 does.
        SELECT a.attnotnull, a.atthasdef, a.atttypid::regtype = 'uuid'::regtype INTO v_notnull, v_default, v_isuuid
          FROM pg_attribute AS a WHERE a.attrelid = v_rel AND a.attname = 'uuid' AND NOT a.attisdropped;
        CONTINUE WHEN NOT v_isuuid;  -- not a uuid column: not this file's business
        SELECT EXISTS (SELECT 1 FROM pg_index AS i
                         JOIN pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
                        WHERE i.indrelid = v_rel AND i.indisunique AND i.indisvalid AND i.indnkeyatts = 1
                          AND i.indpred IS NULL AND a.attname = 'uuid') INTO v_unique;
        CONTINUE WHEN v_notnull AND v_default AND v_unique;

        IF NOT v_notnull THEN
            EXECUTE format('UPDATE %s SET uuid = gen_random_uuid() WHERE uuid IS NULL', v_rel);
        END IF;
        EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE', v_rel);
        IF NOT v_default THEN
            EXECUTE format('ALTER TABLE %s ALTER COLUMN uuid SET DEFAULT gen_random_uuid()', v_rel);
        END IF;
        IF NOT v_notnull THEN
            EXECUTE format('UPDATE %s SET uuid = gen_random_uuid() WHERE uuid IS NULL', v_rel);
            IF pg_relation_size(v_rel) <= 32 * 1024 * 1024 THEN
                EXECUTE format('ALTER TABLE %s ALTER COLUMN uuid SET NOT NULL', v_rel);
            ELSIF NOT EXISTS (SELECT 1 FROM pg_constraint
                               WHERE conrelid = v_rel AND conname = v_name || '_uuid_present') THEN
                EXECUTE format('ALTER TABLE %s ADD CONSTRAINT %I CHECK (uuid IS NOT NULL) NOT VALID',
                               v_rel, v_name || '_uuid_present');
            END IF;
        END IF;
        IF NOT v_unique THEN
            -- A GUID that two rows share cannot be indexed: leave it for a
            -- person to settle, and do not fail the upgrade on it.
            EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s GROUP BY uuid HAVING count(*) > 1)', v_rel) INTO v_twice;
            IF NOT v_twice THEN
                EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS %I ON %s (uuid)', v_name || '_uuid_key', v_rel);
            END IF;
        END IF;
    END LOOP;

    -- ── the internal order ─────────────────────────────────────────────────
    FOREACH v_table IN ARRAY ARRAY[
        'chat_message_group', 'chat_message_items', 'chat_message_trace_step', 'chat_participants',
        'chat_participant_mapping', 'entity_tool_mapping', 'entity_skill_mapping',
        'chat_canvas_versions', 'chat_message_context_view_frames', 'configuration',
        'eval_runs', 'eval_case_runs', 'eval_dataset_cases', 'eval_results', 'monitoring_runs',
        'agent_memory_entries', 'personal_memory_entries', 'delegation_grants'
    ] LOOP
        v_rel := to_regclass(v_table);
        CONTINUE WHEN v_rel IS NULL;
        -- A name that is not in the project schema is another schema's table.
        CONTINUE WHEN (SELECT c.relnamespace::regnamespace::text FROM pg_class AS c WHERE c.oid = v_rel) <> quote_ident(current_schema());
        SELECT n.nspname, c.relname INTO v_schema, v_name
          FROM pg_class AS c JOIN pg_namespace AS n ON n.oid = c.relnamespace WHERE c.oid = v_rel;
        SELECT a.atttypid::regtype INTO v_type FROM pg_attribute AS a
         WHERE a.attrelid = v_rel AND a.attname = 'id' AND a.attnum > 0 AND NOT a.attisdropped;
        CONTINUE WHEN v_type IS NULL OR v_type NOT IN ('smallint'::regtype, 'integer'::regtype, 'bigint'::regtype);
        CONTINUE WHEN EXISTS (SELECT 1 FROM pg_attribute
                               WHERE attrelid = v_rel AND attname = 'seq' AND attnum > 0 AND NOT attisdropped);

        EXECUTE format('ALTER TABLE %s ADD COLUMN seq bigint GENERATED ALWAYS AS (id::bigint) STORED NOT NULL', v_rel);
        EXECUTE format('ALTER TABLE %s ALTER COLUMN seq DROP EXPRESSION', v_rel);
        v_seq := format('%I.%I', v_schema, v_name || '_seq_seq');
        EXECUTE format('CREATE SEQUENCE IF NOT EXISTS %s AS bigint OWNED BY %I.%I.seq', v_seq, v_schema, v_name);
        EXECUTE format('SELECT max(seq) FROM %s', v_rel) INTO v_max;
        IF v_max IS NULL THEN
            PERFORM setval(v_seq::regclass, 1, false);
        ELSE
            PERFORM setval(v_seq::regclass, v_max, true);
        END IF;
        EXECUTE format('ALTER TABLE %s ALTER COLUMN seq SET DEFAULT nextval(%L::regclass)', v_rel, v_seq);
        EXECUTE format('CREATE UNIQUE INDEX IF NOT EXISTS %I ON %s (seq)', v_name || '_seq_key', v_rel);
        EXECUTE format('COMMENT ON COLUMN %s.seq IS %L', v_rel,
                       'Internal order, not an id, never sent. The number the row had before the switch to GUIDs; a new row takes the next value. Order and "latest" read it, with the time of the row first.');
    END LOOP;
END
$$;
