-- 0277_chat_order_by_seq.sql — the indexes of a chat end in seq, not in id
-- (ADR-0068 Amendment 3, issue 4679).
--
-- The id of a message, a trace step, a canvas version and a context frame becomes
-- a GUID, and a GUID has no order. The order of rows with the same time, and
-- "the latest row", is read from seq (0274): the old number of an old row, and
-- the next value for a new one. An index that ended in id cannot give that order
-- any more, so each one is replaced by the same index with seq.
--
-- Additive before subtractive, idempotent: the new index is made first. A
-- table without seq (a schema that has only part of the chat tables) is left.
SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    v_table text;
    v_new   text;
    v_cols  text;
    v_old   text;
BEGIN
    FOR v_table, v_new, v_cols, v_old IN VALUES
        ('chat_message_group', 'chat_message_group_conversation_newest_seq_idx', 'conversation_id, created_at DESC, seq DESC', 'chat_message_group_conversation_newest_idx'),
        ('chat_message_group', 'chat_message_group_conversation_sync_seq_idx', 'conversation_id, sync_at, seq', 'chat_message_group_conversation_sync_idx'),
        ('chat_message_group', 'chat_message_group_conversation_seq_idx', 'conversation_id, seq', 'chat_message_group_conversation_id_idx'),
        ('chat_message_trace_step', 'chat_message_trace_step_group_seq_idx', 'message_group_id, seq', 'chat_message_trace_step_message_group_id_idx'),
        ('chat_canvas_versions', 'chat_canvas_versions_item_newest_seq_idx', 'canvas_item_id, created_at DESC, seq DESC', 'chat_canvas_versions_item_newest_idx'),
        ('chat_message_context_view_frames', 'chat_message_context_view_frames_reader_newest_seq', 'conversation_id, reader_participant_id, seq DESC', 'chat_message_context_view_frames_reader_newest')
    LOOP
        -- Every named column is there, and the table is this project's own.
        CONTINUE WHEN (SELECT c.relnamespace::regnamespace::text FROM pg_class AS c WHERE c.oid = to_regclass(v_table)) IS DISTINCT FROM quote_ident(current_schema());
        CONTINUE WHEN EXISTS (
            SELECT 1 FROM unnest(string_to_array(replace(v_cols, ' DESC', ''), ', ')) AS want(name)
             WHERE NOT EXISTS (SELECT 1 FROM pg_attribute AS a
                                WHERE a.attrelid = to_regclass(v_table) AND a.attname = want.name AND NOT a.attisdropped));
        EXECUTE format('CREATE INDEX IF NOT EXISTS %I ON %I (%s)', v_new, v_table, v_cols);
        EXECUTE format('DROP INDEX IF EXISTS %I.%I', current_schema(), v_old);
    END LOOP;
END
$$;
