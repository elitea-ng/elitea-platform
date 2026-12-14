-- 0260_conversation_skill_settings.sql — a conversation's "Let the model use
-- project skills" (ADR-0050 amendment 3, decision 3; issue 3642).
--
-- One row per conversation that changed the setting. No row is the default,
-- on: the conversation's agents and models may get the skill catalogue, under
-- the agent version's own setting. `model_skills` false means pins and picks
-- only, for every agent and model of the conversation, the Orchestrator
-- included (decision 6).
--
-- A table of its own, not a key of chat_conversations.meta: the conversation
-- settings write replaces meta whole, so a key there could be turned back on
-- by a client that sent an older document, with no audit event. This row is
-- written only by its own audited route (decision 8).
--
-- `updated_by` is not a foreign key, as conversation_skills.pinned_by is not:
-- user identity is central. A deleted conversation takes its row with it.
--
-- Guarded like 0251 on the parent. IF NOT EXISTS keeps it idempotent. No
-- BEGIN/COMMIT: the ledgered runner wraps each file. No permission: the route
-- uses models.chat.conversation.update, as the pins do.
DO $$
BEGIN
    IF to_regclass('chat_conversations') IS NULL THEN
        RETURN;
    END IF;

    CREATE TABLE IF NOT EXISTS conversation_skill_settings (
        conversation_id integer PRIMARY KEY REFERENCES chat_conversations (id) ON DELETE CASCADE,
        model_skills boolean NOT NULL,
        updated_by bigint NOT NULL,
        updated_at timestamp NOT NULL DEFAULT (now() AT TIME ZONE 'UTC')
    );
END
$$;
