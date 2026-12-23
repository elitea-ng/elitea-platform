-- 0264_chat_message_group_answering_version.sql — the agent version that
-- answered a chat turn (ADR-0040 Amendment 1, story 0; issue 4131).
--
-- Today no chat table records which version of an agent answered a turn. The
-- job's release_id covers published runs only, and the conversation's
-- version_id is the version the conversation points to now, not the version
-- that answered. Monitoring of real chat traffic scores the answers of one
-- version, so it needs the answering version on the answer itself.
--
-- The admission of a chat turn writes both columns on the RESPONSE group, in
-- the transaction that writes the group (a regeneration writes them again).
-- NULL means "not recorded": every turn that was admitted before this
-- migration, an ad-hoc turn (it has no agent version), and a turn that a
-- fan-out wake started. A reader that needs a version treats NULL as
-- ineligible. The columns are never back-filled: a guess would score an answer
-- against a version that did not give it.
--
--   answering_version_id   the application_versions row of the version the turn
--                          ran. For a release run this is the version row the
--                          release was published as.
--   answering_release_id   elitea_lifecycle.application_releases.id when the run
--                          executed a release, NULL otherwise. No foreign key:
--                          that table is in the shared schema.
--
-- Idempotent and guarded on the table: a fixture tenant schema without the
-- chat tables has nothing to alter. No BEGIN/COMMIT.
DO $$
BEGIN
    IF to_regclass('chat_message_group') IS NOT NULL THEN
        ALTER TABLE chat_message_group
            ADD COLUMN IF NOT EXISTS answering_version_id integer NULL,
            ADD COLUMN IF NOT EXISTS answering_release_id bigint NULL;

        IF NOT EXISTS (
            SELECT 1 FROM pg_constraint
            WHERE conrelid = 'chat_message_group'::regclass
              AND conname = 'chat_message_group_answering_ids_check'
        ) THEN
            ALTER TABLE chat_message_group
                ADD CONSTRAINT chat_message_group_answering_ids_check
                CHECK ((answering_version_id IS NULL OR answering_version_id > 0)
                   AND (answering_release_id IS NULL OR answering_release_id > 0)
                   AND (answering_release_id IS NULL OR answering_version_id IS NOT NULL))
                NOT VALID;
        END IF;

        -- The turn reader reads the answers of one version, newest first.
        CREATE INDEX IF NOT EXISTS chat_message_group_answering_version_idx
            ON chat_message_group (answering_version_id, created_at DESC)
            WHERE answering_version_id IS NOT NULL;
    END IF;
END
$$;
