-- 0291_discovery_clearances.sql: what a person allowed in one chat for the
-- tools that the model found itself, and the questions that were asked
-- (ADR-0080, issue 5040).
--
--   conversation_discovery_clearances
--       One answer of one person that is valid in one conversation:
--         allow_tool   a declared write tool of a toolkit runs without a question
--         allow_agent  the declared write tools of an agent or a pipeline do
--         consent      the person's own sign-in may be used for a toolkit
--         deny         the tool, or the agent, does not run
--       An answer is valid while `fingerprint` is the state of the item: a
--       change of the settings, of the credential, of the account or of the
--       blocked tools makes another fingerprint, and the person is asked again.
--   conversation_discovery_asks
--       Main's own record of each question, one row for each call. An answer is
--       written from this row, so the toolkit, the tool and the fingerprint of a
--       clearance never come from the text of a client or of a worker.
--   chat_participant_mapping.attached_by_discovery
--       The toolkit was attached to the conversation by Auto-discovery, so its
--       calls keep the questions of a found toolkit. Main sets it. It is a
--       column, and not a key of entity_settings, because a client can write
--       that document.
--
-- Both tables go with the conversation (ON DELETE CASCADE), and a deleted
-- account takes its rows (repos.EraseDiscoveryClearances). There is no other
-- retention.
--
-- conversation_id, person_id, toolkit_id and version_id are references to
-- objects. THEY TAKE THE TYPE THAT THE REFERENCED ID HAS IN THIS DATABASE NOW,
-- read from the catalog (as 0277, 0278 and 0282 do): the switch to GUIDs runs
-- once, and a migration that runs after it finds the ids already uuid. Before
-- the switch the columns are listed in id_columns.json, and the switch converts
-- them. toolkit_id and version_id have no foreign key: a toolkit can belong to
-- another project, and a row of a deleted item matches no call.
-- ledger_row_id is the row of elitea_runtime.approval_ledger that holds the
-- decision; that table keeps its numbers.
--
-- The new column has a constant default, so no row is written again. The
-- statements wait at most 5 seconds for a lock.
--
-- IDEMPOTENT. No permission. No BEGIN/COMMIT.

SELECT set_config('lock_timeout', '5s', true);

DO $$
DECLARE
    v_conversation_type text;
    v_user_type         text;
    v_toolkit_type      text;
    v_version_type      text;
    v_type              text;
BEGIN
    IF to_regclass(quote_ident(current_schema()) || '.chat_conversations') IS NULL THEN
        RETURN;
    END IF;

    SELECT max(format_type(a.atttypid, a.atttypmod)) FILTER (WHERE c.relname = 'chat_conversations' AND a.attname = 'id'),
           max(format_type(a.atttypid, a.atttypmod)) FILTER (WHERE c.relname = 'chat_conversations' AND a.attname = 'author_id'),
           max(format_type(a.atttypid, a.atttypmod)) FILTER (WHERE c.relname = 'elitea_tools' AND a.attname = 'id'),
           max(format_type(a.atttypid, a.atttypmod)) FILTER (WHERE c.relname = 'application_versions' AND a.attname = 'id')
      INTO v_conversation_type, v_user_type, v_toolkit_type, v_version_type
      FROM pg_attribute AS a
      JOIN pg_class AS c ON c.oid = a.attrelid
      JOIN pg_namespace AS n ON n.oid = c.relnamespace
     WHERE n.nspname = current_schema()
       AND c.relname IN ('chat_conversations', 'elitea_tools', 'application_versions')
       AND a.attnum > 0 AND NOT a.attisdropped;
    FOREACH v_type IN ARRAY ARRAY[v_conversation_type, v_user_type, v_toolkit_type, v_version_type]
    LOOP
        IF v_type IS NULL OR v_type NOT IN ('smallint', 'integer', 'bigint', 'uuid') THEN
            RAISE EXCEPTION '0291: a referenced id has the type %, which is neither a number nor uuid', v_type;
        END IF;
    END LOOP;

    EXECUTE format($sql$
        CREATE TABLE IF NOT EXISTS conversation_discovery_clearances (
            id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
            conversation_id %1$s NOT NULL REFERENCES chat_conversations (id) ON DELETE CASCADE,
            person_id       %2$s NOT NULL,
            kind            varchar(16) NOT NULL,
            toolkit_id      %3$s,
            version_id      %4$s,
            tool_name       varchar(512) NOT NULL DEFAULT '',
            fingerprint     varchar(71) NOT NULL,
            decision        varchar(16) NOT NULL,
            ledger_row_id   bigint,
            decided_at      timestamptz NOT NULL DEFAULT now(),
            CONSTRAINT conversation_discovery_clearances_item_check
                CHECK ((kind = 'toolkit' AND toolkit_id IS NOT NULL AND version_id IS NULL)
                    OR (kind = 'agent' AND version_id IS NOT NULL AND toolkit_id IS NULL)),
            CONSTRAINT conversation_discovery_clearances_decision_check
                CHECK ((decision = 'allow_tool' AND kind = 'toolkit' AND tool_name <> '')
                    OR (decision = 'allow_agent' AND kind = 'agent' AND tool_name = '')
                    OR (decision = 'consent' AND kind = 'toolkit' AND tool_name = '')
                    OR (decision = 'deny' AND (kind = 'toolkit') = (tool_name <> ''))),
            CONSTRAINT conversation_discovery_clearances_fingerprint_check
                CHECK (fingerprint ~ '^sha256:[0-9a-f]{64}$')
        )$sql$, v_conversation_type, v_user_type, v_toolkit_type, v_version_type);

    EXECUTE format($sql$
        CREATE TABLE IF NOT EXISTS conversation_discovery_asks (
            id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
            conversation_id     %1$s NOT NULL REFERENCES chat_conversations (id) ON DELETE CASCADE,
            person_id           %2$s NOT NULL,
            response_message_id uuid NOT NULL,
            execution_id        varchar(64) NOT NULL,
            call_key            varchar(71) NOT NULL,
            call_id             varchar(1024) NOT NULL,
            kind                varchar(16) NOT NULL,
            toolkit_id          %3$s,
            version_id          %4$s,
            toolkit_name        varchar(512) NOT NULL,
            tool_name           varchar(512) NOT NULL,
            fingerprint         varchar(71) NOT NULL DEFAULT '',
            toolkit_fingerprint varchar(71) NOT NULL DEFAULT '',
            sign_in_name        varchar(512) NOT NULL DEFAULT '',
            may_allow           boolean NOT NULL DEFAULT false,
            needs_consent       boolean NOT NULL DEFAULT false,
            asked_at            timestamptz NOT NULL DEFAULT now(),
            decided_at          timestamptz,
            CONSTRAINT conversation_discovery_asks_kind_check CHECK (kind IN ('toolkit', 'agent', 'platform')),
            CONSTRAINT conversation_discovery_asks_call_key_check CHECK (call_key ~ '^sha256:[0-9a-f]{64}$')
        )$sql$, v_conversation_type, v_user_type, v_toolkit_type, v_version_type);

    -- One answer of a person for each tool (and one consent for each toolkit,
    -- with an empty tool name), and one for each agent or pipeline version.
    CREATE UNIQUE INDEX IF NOT EXISTS conversation_discovery_clearances_toolkit_key
        ON conversation_discovery_clearances (conversation_id, person_id, toolkit_id, tool_name)
        WHERE kind = 'toolkit';
    CREATE UNIQUE INDEX IF NOT EXISTS conversation_discovery_clearances_agent_key
        ON conversation_discovery_clearances (conversation_id, person_id, version_id)
        WHERE kind = 'agent';
    CREATE INDEX IF NOT EXISTS conversation_discovery_clearances_person_idx
        ON conversation_discovery_clearances (person_id);
    -- One question for each call of a turn. The same index counts the questions
    -- of a turn.
    CREATE UNIQUE INDEX IF NOT EXISTS conversation_discovery_asks_call_key
        ON conversation_discovery_asks (response_message_id, call_key);
    CREATE INDEX IF NOT EXISTS conversation_discovery_asks_conversation_idx
        ON conversation_discovery_asks (conversation_id);
    CREATE INDEX IF NOT EXISTS conversation_discovery_asks_person_idx
        ON conversation_discovery_asks (person_id);

    COMMENT ON TABLE conversation_discovery_clearances IS
        'What a person allowed or refused in one chat for the tools that the model found itself (ADR-0080). Valid while the fingerprint is the state of the item.';
    COMMENT ON COLUMN conversation_discovery_clearances.person_id IS
        'USER id. The person whose answer this is. It is valid only for a turn that this person started. A deleted account takes the row.';
    COMMENT ON COLUMN conversation_discovery_clearances.ledger_row_id IS
        'The row of elitea_runtime.approval_ledger that holds the decision.';
    COMMENT ON TABLE conversation_discovery_asks IS
        'The questions of the turns of a chat, one row for each call (ADR-0080). A clearance is written from this row only.';
    COMMENT ON COLUMN conversation_discovery_asks.person_id IS
        'USER id. The person who started the turn and who answers the question. A deleted account takes the row.';
    COMMENT ON COLUMN conversation_discovery_asks.fingerprint IS
        'The state of what an allow answer covers: the toolkit, or the agent or pipeline version. toolkit_fingerprint is the state that a consent covers. Empty for a platform tool.';
    COMMENT ON COLUMN conversation_discovery_asks.sign_in_name IS
        'The name of the personal sign-in that the call would use, when the person has to agree to it first.';
    COMMENT ON COLUMN conversation_discovery_asks.response_message_id IS
        'The GUID of the answer of the turn. It stays the same when a paused turn goes on.';

    IF to_regclass(quote_ident(current_schema()) || '.chat_participant_mapping') IS NOT NULL THEN
        ALTER TABLE chat_participant_mapping
            ADD COLUMN IF NOT EXISTS attached_by_discovery boolean NOT NULL DEFAULT false;
        COMMENT ON COLUMN chat_participant_mapping.attached_by_discovery IS
            'True: Auto-discovery attached this toolkit to the chat, so its calls keep the questions of a found toolkit. Written by Main only.';
    END IF;
END
$$;
