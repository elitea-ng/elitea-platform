-- 0286_pipeline_trigger_conversation_indexes.sql — index the conversations
-- that scheduled and webhook runs create, by the schedule or the trigger that
-- made them (ADR-0078, issue 4877).
--
-- Three checks read chat_conversations by `source = 'pipeline_trigger'` and by
-- one key of `meta`: the overlap check of a schedule (meta ->> 'schedule_id',
-- every minute for every due schedule), the run limit of an agent trigger and
-- the run counts of a webhook (meta ->> 'trigger_id', every run). With no index
-- each of them reads the whole table of the project.
--
-- The overlap check of a schedule also asks which message groups are still
-- streaming. No index covered `is_streaming`, so it read every message group of
-- the project. chat_message_group_streaming_idx holds only the streaming rows
-- (a handful at any time), by conversation.
--
-- Partial: only the conversations that a schedule or a trigger made are
-- indexed, which is a small part of the table. The queries name the source as
-- a literal, so the planner can match it to the index predicate (a bound
-- parameter would hide it in a reused plan).
--
-- GUARDED, as tenant 0255: created only where the table and its columns exist.
-- IDEMPOTENT (IF NOT EXISTS; an INVALID index left by an interrupted
-- CONCURRENTLY build is dropped and built again). No BEGIN/COMMIT: the ledgered runner wraps each
-- file. Plain CREATE INDEX rather than CONCURRENTLY, which cannot run inside
-- that transaction: it blocks writes to chat_conversations of the project while
-- it builds (see the upgrade note).

SELECT set_config('lock_timeout', '5s', true);

DO $migration$
BEGIN
    IF to_regclass('chat_conversations') IS NOT NULL
       AND (
           SELECT count(*)
           FROM pg_attribute
           WHERE attrelid = to_regclass('chat_conversations')
             AND attname IN ('source', 'meta')
             AND NOT attisdropped
       ) = 2 THEN
        IF EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass('chat_conversations_pipeline_schedule_idx') AND NOT indisvalid) THEN
            DROP INDEX chat_conversations_pipeline_schedule_idx;
        END IF;
        CREATE INDEX IF NOT EXISTS chat_conversations_pipeline_schedule_idx
            ON chat_conversations ((meta ->> 'schedule_id'))
            WHERE source = 'pipeline_trigger';
        IF EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass('chat_conversations_pipeline_trigger_idx') AND NOT indisvalid) THEN
            DROP INDEX chat_conversations_pipeline_trigger_idx;
        END IF;
        CREATE INDEX IF NOT EXISTS chat_conversations_pipeline_trigger_idx
            ON chat_conversations ((meta ->> 'trigger_id'))
            WHERE source = 'pipeline_trigger';
    END IF;

    IF to_regclass('chat_message_group') IS NOT NULL
       AND (
           SELECT count(*)
           FROM pg_attribute
           WHERE attrelid = to_regclass('chat_message_group')
             AND attname IN ('conversation_id', 'is_streaming')
             AND NOT attisdropped
       ) = 2 THEN
        IF EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass('chat_message_group_streaming_idx') AND NOT indisvalid) THEN
            DROP INDEX chat_message_group_streaming_idx;
        END IF;
        CREATE INDEX IF NOT EXISTS chat_message_group_streaming_idx
            ON chat_message_group (conversation_id)
            WHERE is_streaming;
    END IF;
END
$migration$;
