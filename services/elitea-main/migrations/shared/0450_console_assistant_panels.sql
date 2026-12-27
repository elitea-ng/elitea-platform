-- 0450_console_assistant_panels.sql — the panel of the console assistant and the
-- turns it starts.
--
--   elitea_auth.admin_assistant_panels   one open panel of a person on one
--     browser session: the time the sign-in check passed at panel open, and the
--     close. Every grant of the panel ends at most fifteen minutes after
--     opened_at, however often a turn is claimed again.
--
--     The conversation of the panel (in the hidden project) is written once, by the
--     first turn.
--
--   elitea_auth.admin_assistant_turns    one turn of a panel: its id, the panel
--     it belongs to and the execution that runs it, once the execution is known.
--     The worker's redemption of the run token finds the turn by its execution.
--
--   admin_assistant_grants.panel_id      the panel a grant belongs to.
--
-- A panel that is closed issues no further grant: a turn claimed again after
-- the close finds the panel closed. Additive and idempotent. No BEGIN/COMMIT: the
-- ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

CREATE TABLE IF NOT EXISTS elitea_auth.admin_assistant_panels (
    id                  uuid        PRIMARY KEY,
    person_id           uuid        NOT NULL,
    browser_session_ref bigint      NOT NULL,
    opened_at           timestamptz NOT NULL,
    closed_at           timestamptz,
    conversation_id     uuid,
    CONSTRAINT admin_assistant_panels_session_present CHECK (browser_session_ref > 0)
);

CREATE INDEX IF NOT EXISTS admin_assistant_panels_person_idx
    ON elitea_auth.admin_assistant_panels (person_id, browser_session_ref) WHERE closed_at IS NULL;
CREATE INDEX IF NOT EXISTS admin_assistant_panels_opened_idx
    ON elitea_auth.admin_assistant_panels (opened_at);

CREATE TABLE IF NOT EXISTS elitea_auth.admin_assistant_turns (
    turn_id      uuid        PRIMARY KEY,
    panel_id     uuid        NOT NULL REFERENCES elitea_auth.admin_assistant_panels (id) ON DELETE CASCADE,
    person_id    uuid        NOT NULL,
    execution_id text,
    -- The chat message the run answers in, noted once the run is admitted: the
    -- stop of a run that still goes on when its panel closes names it.
    response_message_id text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT admin_assistant_turns_execution_unique UNIQUE (execution_id)
);

CREATE INDEX IF NOT EXISTS admin_assistant_turns_panel_idx
    ON elitea_auth.admin_assistant_turns (panel_id);
CREATE INDEX IF NOT EXISTS admin_assistant_turns_person_idx
    ON elitea_auth.admin_assistant_turns (person_id, created_at) WHERE execution_id IS NULL;

ALTER TABLE elitea_auth.admin_assistant_grants ADD COLUMN IF NOT EXISTS panel_id uuid;
CREATE INDEX IF NOT EXISTS admin_assistant_grants_panel_idx
    ON elitea_auth.admin_assistant_grants (panel_id) WHERE panel_id IS NOT NULL;
