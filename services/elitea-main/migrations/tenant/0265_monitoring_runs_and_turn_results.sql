-- 0265_monitoring_runs_and_turn_results.sql — monitoring runs and the scores of
-- real chat turns (ADR-0040 Amendment 1, story 2; issue 4131).
--
-- A monitoring run scores stored chat turns of one agent version. It is NOT a
-- row of eval_runs, and a turn result is NOT a row of eval_results: those are
-- readable under evaluation.run.read, which a project viewer holds, and a
-- result of real traffic must not be. They also need a dataset and a dataset
-- case, which a real turn does not have. Nothing here touches eval_runs or
-- eval_results.
--
-- WHAT IS STORED, AND WHAT IS NOT. A turn result holds a REFERENCE to the turn
-- (the conversation, the two message groups, a digest of the masked text, the
-- answering version), the scores, and the masked and capped rationale of the
-- judge. It holds NO turn text and NO model answer: there is no `raw`, no
-- `evidence`, no `input` and no `output` column, and the judge's answer that
-- does not parse becomes status 'error' with a fixed reason code. The
-- rationale can still quote a name, because the masker does not mask names.
-- So it is keyed to its conversation and message groups (conversation_id,
-- question_group_uuid, response_group_uuid) and is erased with its source:
-- rationale_erased_at records the erase and the text is then NULL. Scores,
-- counts and references stay.
--
-- No foreign key to chat_conversations or chat_message_group, for the reason
-- of tenant/0132's eval_results: the erase of a deleted conversation's text
-- must find the result by its key, and a key that cascaded away could not.
--
-- Idempotent. No BEGIN/COMMIT.
DO $$
BEGIN
    CREATE TABLE IF NOT EXISTS monitoring_runs (
        id bigserial PRIMARY KEY,
        uuid uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
        application_id integer NOT NULL CHECK (application_id > 0),
        -- The version whose answers the run scores.
        application_version_id integer NOT NULL CHECK (application_version_id > 0),
        mode varchar(16) NOT NULL,
        -- A monitoring run has its own trigger; eval_runs.trigger_type is not
        -- widened.
        trigger varchar(16) NOT NULL DEFAULT 'on_demand',
        status varchar(16) NOT NULL DEFAULT 'created',
        -- When a Hybrid run took the Live path: 'live' and the reason code.
        fallback varchar(16) NULL,
        reason varchar(64) NULL,
        -- The consent the run read under (elitea_lifecycle.monitoring_consents,
        -- story 1); no foreign key into the shared schema.
        consent_id bigint NULL CHECK (consent_id IS NULL OR consent_id > 0),
        -- The Live evaluation run a Hybrid fallback started, if any.
        live_eval_run_id bigint NULL,
        -- The counts before and after each cap (ADR-0040 A1.5), so
        -- "History, 3 turns" in a list is a fact.
        eligible_count integer NOT NULL DEFAULT 0 CHECK (eligible_count >= 0),
        after_conversation_cap integer NOT NULL DEFAULT 0 CHECK (after_conversation_cap >= 0),
        after_user_cap integer NOT NULL DEFAULT 0 CHECK (after_user_cap >= 0),
        sampled_count integer NOT NULL DEFAULT 0 CHECK (sampled_count >= 0),
        unmaskable_count integer NOT NULL DEFAULT 0 CHECK (unmaskable_count >= 0),
        guardrail_blocked_count integer NOT NULL DEFAULT 0 CHECK (guardrail_blocked_count >= 0),
        judged_count integer NOT NULL DEFAULT 0 CHECK (judged_count >= 0),
        -- NULL is "no score", not zero.
        headline_score double precision NULL
            CHECK (headline_score IS NULL OR (headline_score >= 0 AND headline_score <= 100)),
        -- A fixed reason code, never a message.
        error_code varchar(64) NULL,
        created_by bigint NULL,
        created_at timestamptz NOT NULL DEFAULT now(),
        started_at timestamptz NULL,
        finished_at timestamptz NULL,
        CONSTRAINT monitoring_runs_mode_check CHECK (mode IN ('history', 'hybrid')),
        CONSTRAINT monitoring_runs_trigger_check CHECK (trigger IN ('on_demand', 'scheduled')),
        CONSTRAINT monitoring_runs_status_check
            CHECK (status IN ('created', 'running', 'finished', 'errored', 'cancelled')),
        CONSTRAINT monitoring_runs_fallback_check CHECK (fallback IS NULL OR fallback = 'live'),
        CONSTRAINT monitoring_runs_cap_order_check
            CHECK (after_conversation_cap <= eligible_count
               AND after_user_cap <= after_conversation_cap
               AND sampled_count <= after_user_cap)
    );

    CREATE INDEX IF NOT EXISTS monitoring_runs_agent_idx
        ON monitoring_runs (application_id, id DESC);

    CREATE TABLE IF NOT EXISTS monitoring_turn_results (
        id bigserial PRIMARY KEY,
        run_id bigint NOT NULL REFERENCES monitoring_runs(id) ON DELETE CASCADE,
        -- The conversation key and the message group keys the erase uses.
        conversation_id integer NOT NULL CHECK (conversation_id > 0),
        conversation_uuid uuid NOT NULL,
        question_group_uuid uuid NOT NULL,
        response_group_uuid uuid NOT NULL,
        -- sha256 of the masked question and answer text.
        text_digest bytea NOT NULL CHECK (octet_length(text_digest) = 32),
        answering_version_id integer NOT NULL CHECK (answering_version_id > 0),
        answering_release_id bigint NULL CHECK (answering_release_id IS NULL OR answering_release_id > 0),
        -- 'User 1': local to the run, with no stored mapping to a person.
        label varchar(16) NOT NULL,
        status varchar(16) NOT NULL,
        -- A fixed reason code for 'error' and 'skipped'.
        reason varchar(64) NULL,
        score double precision NULL
            CHECK (score IS NULL OR (score >= 0 AND score <= 100)),
        -- { "<dimension id>": <0..100> }
        dimension_scores jsonb NOT NULL DEFAULT '{}'::jsonb
            CHECK (jsonb_typeof(dimension_scores) = 'object'),
        -- Masked, at most 1000 characters; NULL once erased.
        rationale text NULL CHECK (rationale IS NULL OR char_length(rationale) <= 1000),
        rationale_erased_at timestamptz NULL,
        created_at timestamptz NOT NULL DEFAULT now(),
        CONSTRAINT monitoring_turn_results_status_check CHECK (status IN ('ok', 'error', 'skipped')),
        CONSTRAINT monitoring_turn_results_ok_has_score_check CHECK (status <> 'ok' OR score IS NOT NULL),
        CONSTRAINT monitoring_turn_results_erased_check
            CHECK (rationale_erased_at IS NULL OR rationale IS NULL),
        CONSTRAINT monitoring_turn_results_turn_unique UNIQUE (run_id, response_group_uuid)
    );

    CREATE INDEX IF NOT EXISTS monitoring_turn_results_conversation_idx
        ON monitoring_turn_results (conversation_id);
    CREATE INDEX IF NOT EXISTS monitoring_turn_results_response_idx
        ON monitoring_turn_results (response_group_uuid);
END
$$;
