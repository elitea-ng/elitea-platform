-- 0273_chat_tombstone_group_number.sql — a message tombstone keeps the number
-- of the deleted message group in its own column (ADR-0068).
--
-- The tombstone of a message group named the group by entity_id. After the GUID
-- switch entity_id of every tombstone is a uuid, but a message keeps its number
-- (the wire id of a message and SyncTombstone.id stay integers). group_id holds
-- that number, so a client can still delete the message by it. It is NULL for
-- every other kind.
--
-- Additive and idempotent. Tombstones that exist are filled from entity_id.

DO $migration$
DECLARE
    tenant text := current_schema();
BEGIN
    IF to_regclass('chat_sync_tombstones') IS NULL THEN
        RAISE NOTICE '0273: chat_sync_tombstones absent, nothing to alter';
        RETURN;
    END IF;
    ALTER TABLE chat_sync_tombstones ADD COLUMN IF NOT EXISTS group_id integer;
    UPDATE chat_sync_tombstones SET group_id = entity_id
     WHERE kind = 'message_group' AND group_id IS NULL;

    IF to_regclass('chat_message_group') IS NULL THEN
        RETURN;
    END IF;
    -- 0153's function, with the number of the group written beside its uuid.
    EXECUTE format($fn$
        CREATE OR REPLACE FUNCTION %1$I.chat_sync_group_changed() RETURNS trigger
        LANGUAGE plpgsql AS $body$
        BEGIN
            IF current_setting('elitea.sync_cascade', true) = 'conversation' THEN
                RETURN NULL;
            END IF;
            IF TG_OP = 'DELETE' THEN
                INSERT INTO %1$I.chat_sync_tombstones (kind, entity_id, entity_uuid, conversation_id, group_id)
                VALUES ('message_group', OLD.id, OLD.uuid, OLD.conversation_id, OLD.id);
                PERFORM %1$I.chat_sync_bump_conversation(OLD.conversation_id);
            ELSIF TG_OP = 'INSERT' THEN
                PERFORM %1$I.chat_sync_bump_conversation(NEW.conversation_id);
            ELSIF OLD.conversation_id IS DISTINCT FROM NEW.conversation_id THEN
                -- A move bumps both conversations, whatever else the UPDATE
                -- changes (a move that also settles the turn included).
                PERFORM %1$I.chat_sync_bump_conversation(OLD.conversation_id);
                PERFORM %1$I.chat_sync_bump_conversation(NEW.conversation_id);
            ELSIF OLD.is_streaming IS DISTINCT FROM NEW.is_streaming
                  OR %1$I.chat_group_meta_paused(OLD.meta) IS DISTINCT FROM %1$I.chat_group_meta_paused(NEW.meta) THEN
                PERFORM %1$I.chat_sync_bump_conversation(NEW.conversation_id);
            ELSIF OLD.is_streaming AND NEW.is_streaming THEN
                -- A write inside a running turn: no conversation bump.
                NULL;
            ELSE
                PERFORM %1$I.chat_sync_bump_conversation(NEW.conversation_id);
            END IF;
            RETURN NULL;
        END
        $body$ $fn$, tenant);
END
$migration$;
