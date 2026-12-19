-- 0395_external_condition_waits.sql — a run waits for an external condition
-- (ADR-0045 Amendment 1, issues 4120 and 4121).
--
-- A run that must wait for CI pauses on a condition, not on a person. It
-- holds no worker and no model while it waits; Main polls GitHub with
-- outbound calls only and resumes the run in the same conversation, thread
-- and response when the condition holds, at its timeout, or on Continue now.
--
--   execution_interrupts.kind      gains external_condition (action continue);
--                                  Main decides it as the system actor that
--                                  0211 already admits (decided_by_system,
--                                  audit system_actor), a person only through
--                                  Continue now.
--   execution_interrupt_wakes      gains a kind: fanout_wake (the 0202 rows) or
--                                  condition_resume, keyed
--                                  continue-condition/{response}/{wait_id}.
--   run_chain_links                gains the link kind condition_resume and
--                                  `counted`: a person's resume is a link that
--                                  does not raise the chain's continuations
--                                  (owner decision (c), A1.11 question 4), so a
--                                  link's position is no longer its count.
--   external_condition_targets     one poll per provider, host, repository,
--                                  commit and credential key (A1.4).
--   external_waits                 one row per wait (A1.1).
--
-- No token and no check output text is stored anywhere. No backfill: no wait
-- exists before this release. No permission. Idempotent; no BEGIN/COMMIT (the
-- ledgered runner wraps the file).

DO $$
BEGIN
    ALTER TABLE elitea_runtime.execution_interrupts
        DROP CONSTRAINT IF EXISTS execution_interrupts_kind_check;
    ALTER TABLE elitea_runtime.execution_interrupts
        ADD CONSTRAINT execution_interrupts_kind_check CHECK (kind IN (
            'tool_guard', 'hitl_node', 'ask_user', 'delegated_auth', 'external_condition'));
    -- A condition card has exactly the action continue.
    ALTER TABLE elitea_runtime.execution_interrupts
        DROP CONSTRAINT IF EXISTS execution_interrupts_external_condition_actions;
    ALTER TABLE elitea_runtime.execution_interrupts
        ADD CONSTRAINT execution_interrupts_external_condition_actions CHECK (
            kind <> 'external_condition' OR available_actions = ARRAY['continue']::TEXT[]);
END
$$;

-- The wake's kind. Every 0202 row is a fan-out wake.
ALTER TABLE elitea_runtime.execution_interrupt_wakes
    ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'fanout_wake',
    ADD COLUMN IF NOT EXISTS wait_id UUID;

DO $$
BEGIN
    ALTER TABLE elitea_runtime.execution_interrupt_wakes
        DROP CONSTRAINT IF EXISTS execution_interrupt_wakes_kind;
    ALTER TABLE elitea_runtime.execution_interrupt_wakes
        ADD CONSTRAINT execution_interrupt_wakes_kind CHECK (
            (kind = 'fanout_wake' AND wait_id IS NULL)
            OR (kind = 'condition_resume' AND wait_id IS NOT NULL));
    -- The key stays derived, never chosen, for both kinds.
    ALTER TABLE elitea_runtime.execution_interrupt_wakes
        DROP CONSTRAINT IF EXISTS execution_interrupt_wakes_key;
    ALTER TABLE elitea_runtime.execution_interrupt_wakes
        ADD CONSTRAINT execution_interrupt_wakes_key CHECK (
            (kind = 'fanout_wake' AND idempotency_key =
                'continue-interrupt/' || root_response_id::text || '/' || decision_revision::text)
            OR (kind = 'condition_resume' AND idempotency_key =
                'continue-condition/' || root_response_id::text || '/' || wait_id::text));
END
$$;

-- The admitters read their own kind's queue.
CREATE INDEX IF NOT EXISTS execution_interrupt_wakes_queued_condition
    ON elitea_runtime.execution_interrupt_wakes (created_at)
    WHERE state = 'QUEUED' AND kind = 'condition_resume';

-- The chain link of a condition resume, and the split of position and count.
ALTER TABLE elitea_runtime.run_chain_links
    ADD COLUMN IF NOT EXISTS counted BOOLEAN NOT NULL DEFAULT TRUE;

DO $$
BEGIN
    ALTER TABLE elitea_runtime.run_chain_links
        DROP CONSTRAINT IF EXISTS run_chain_links_kind_check;
    ALTER TABLE elitea_runtime.run_chain_links
        ADD CONSTRAINT run_chain_links_kind_check CHECK (kind IN (
            'root', 'step_limit', 'output_limit', 'tool_call_cap', 'resume', 'continue', 'goal_not_met',
            'handoff', 'agent_turn', 'condition_resume'));
    -- Only a person's condition resume is uncounted; the root counts as the
    -- position 0 it always was.
    ALTER TABLE elitea_runtime.run_chain_links
        DROP CONSTRAINT IF EXISTS run_chain_links_counted;
    ALTER TABLE elitea_runtime.run_chain_links
        ADD CONSTRAINT run_chain_links_counted CHECK (counted OR kind = 'condition_resume');
END
$$;

CREATE TABLE IF NOT EXISTS elitea_runtime.external_condition_targets (
    target_id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    provider          TEXT NOT NULL CHECK (provider IN ('github')),
    -- The API host the toolkit's saved base URL names (host[:port]).
    host              TEXT NOT NULL CHECK (octet_length(host) BETWEEN 1 AND 255 AND host ~ '^[a-z0-9.:\[\]-]+$'),
    -- The API base URL path ('' for github.com, /api/v3 for GHES).
    api_path          TEXT NOT NULL DEFAULT '' CHECK (api_path IN ('', '/api/v3')),
    repository        TEXT NOT NULL CHECK (octet_length(repository) BETWEEN 3 AND 201
                                           AND repository ~ '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$'),
    sha               TEXT NOT NULL CHECK (sha ~ '^[0-9a-f]{40}$'),
    -- toolkit:<project>:<toolkit> for a token, app:<host>:<app>:<installation>:<repository>
    -- for a GitHub App; a governed run's target adds :run:<execution>, so it
    -- is never shared (A1.6).
    credential_key    TEXT NOT NULL CHECK (octet_length(credential_key) BETWEEN 1 AND 512),
    -- The toolkit whose credential polls, and its project.
    project_id        BIGINT NOT NULL CHECK (project_id > 0),
    toolkit_id        BIGINT NOT NULL CHECK (toolkit_id > 0),
    governed          BOOLEAN NOT NULL DEFAULT FALSE,
    next_poll_at      TIMESTAMPTZ NOT NULL,
    -- The claim lease of one poller pass (FOR UPDATE SKIP LOCKED plus lease).
    leased_until      TIMESTAMPTZ,
    poll_count        INTEGER NOT NULL DEFAULT 0 CHECK (poll_count >= 0),
    -- The same 401, 403 (not a rate limit) or 404 in a row (A1.4 errors).
    error_kind        TEXT CHECK (error_kind IN ('not_installed', 'lacks_permission', 'not_found')),
    error_streak      INTEGER NOT NULL DEFAULT 0 CHECK (error_streak BETWEEN 0 AND 1000),
    -- Network errors and 5xx back off up to 15 minutes.
    transient_streak  INTEGER NOT NULL DEFAULT 0 CHECK (transient_streak BETWEEN 0 AND 1000),
    -- The last ETag per call (If-None-Match), and the last state seen: names,
    -- states, conclusions and links only (no output text), bounded.
    etags             JSONB NOT NULL DEFAULT '{}'::jsonb
                      CHECK (jsonb_typeof(etags) = 'object' AND octet_length(etags::text) <= 4096),
    last_state        JSONB CHECK (last_state IS NULL OR (jsonb_typeof(last_state) = 'object'
                                                          AND octet_length(last_state::text) <= 65536)),
    last_polled_at    TIMESTAMPTZ,
    first_check_seen_at TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT external_condition_targets_key UNIQUE (provider, host, repository, sha, credential_key)
);

-- The poller claims due targets oldest first.
CREATE INDEX IF NOT EXISTS external_condition_targets_due
    ON elitea_runtime.external_condition_targets (next_poll_at);

-- The rate budget of one credential (A1.4 rate limits): the poller uses at
-- most 10% of the hourly limit, and waits for the reset under 20% remaining.
CREATE TABLE IF NOT EXISTS elitea_runtime.external_condition_rate_budgets (
    credential_key    TEXT PRIMARY KEY CHECK (octet_length(credential_key) BETWEEN 1 AND 512),
    window_started_at TIMESTAMPTZ NOT NULL,
    window_reset_at   TIMESTAMPTZ NOT NULL,
    rate_limit        INTEGER NOT NULL DEFAULT 0 CHECK (rate_limit >= 0),
    remaining         INTEGER NOT NULL DEFAULT 0 CHECK (remaining >= 0),
    polls_used        INTEGER NOT NULL DEFAULT 0 CHECK (polls_used >= 0),
    blocked_until     TIMESTAMPTZ,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS elitea_runtime.external_waits (
    wait_id               UUID PRIMARY KEY,
    project_id            BIGINT NOT NULL CHECK (project_id > 0),
    conversation_uuid     UUID NOT NULL,
    root_response_id      UUID NOT NULL,
    -- The execution that asked for the wait and parks on it.
    parked_execution_id   TEXT NOT NULL CHECK (parked_execution_id ~ '^[0-9a-f]{32}$'),
    parked_generation     BIGINT NOT NULL CHECK (parked_generation > 0),
    -- The run's chain, when it has one (ADR-0045 decision 4).
    chain_root_execution_id TEXT CHECK (chain_root_execution_id ~ '^[0-9a-f]{32}$'),
    -- The run's owner: the resume runs as this user.
    actor_user_id         BIGINT NOT NULL CHECK (actor_user_id > 0),
    -- The run's agent (agent_execution_jobs.application_id); NULL for an ad hoc chat.
    application_id        BIGINT CHECK (application_id > 0),
    toolkit_id            BIGINT NOT NULL CHECK (toolkit_id > 0),
    toolkit_type          TEXT NOT NULL CHECK (toolkit_type IN ('github')),
    tool_call_id          TEXT NOT NULL CHECK (octet_length(tool_call_id) BETWEEN 1 AND 512),
    condition_type        TEXT NOT NULL CHECK (condition_type IN ('ci_checks_completed')),
    spec                  JSONB NOT NULL CHECK (jsonb_typeof(spec) = 'object' AND octet_length(spec::text) <= 4096),
    target_id             UUID REFERENCES elitea_runtime.external_condition_targets (target_id) ON DELETE SET NULL,
    governed              BOOLEAN NOT NULL DEFAULT FALSE,
    wait_until            TIMESTAMPTZ NOT NULL,
    -- The timeout the tool asked for was lowered to the administrator's maximum.
    timeout_lowered       BOOLEAN NOT NULL DEFAULT FALSE,
    -- WAITING: armed or arming; DECIDED: the card is decided and a wake is
    -- queued; RESUMED: the continuation is admitted; CANCELLED: stop,
    -- regenerate, a new message, a suspension or the chain's end closed it;
    -- FAILED: the wake could never run (end_reason says why).
    state                 TEXT NOT NULL CHECK (state IN ('WAITING', 'DECIDED', 'RESUMED', 'CANCELLED', 'FAILED')),
    -- The card on the 0157 ledger, once the parked run settled PAUSED_HITL.
    interrupt_key         TEXT CHECK (interrupt_key ~ '^[0-9a-f]{64}$'),
    interrupt_id          TEXT CHECK (octet_length(interrupt_id) BETWEEN 1 AND 512),
    armed_at              TIMESTAMPTZ,
    poll_count            INTEGER NOT NULL DEFAULT 0 CHECK (poll_count >= 0),
    last_checked_at       TIMESTAMPTZ,
    -- Counts by state only; never check text.
    summary               JSONB CHECK (summary IS NULL OR (jsonb_typeof(summary) = 'object'
                                                           AND octet_length(summary::text) <= 1024)),
    -- The tool result the resume answers the paused call with.
    result                BYTEA CHECK (result IS NULL OR octet_length(result) BETWEEN 1 AND 8192),
    -- The parked run's counters (A1.2), from its terminal metadata.
    run_caps_carried      JSONB CHECK (run_caps_carried IS NULL OR (jsonb_typeof(run_caps_carried) = 'object'
                                                                     AND octet_length(run_caps_carried::text) <= 512)),
    resumed_by            TEXT CHECK (resumed_by IN ('condition', 'timeout', 'person')),
    resumed_by_user_id    BIGINT CHECK (resumed_by_user_id > 0),
    end_reason            TEXT CHECK (end_reason ~ '^[a-z][a-z0-9_.]{0,63}$'),
    wake_execution_id     TEXT CHECK (wake_execution_id ~ '^[0-9a-f]{32}$'),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    decided_at            TIMESTAMPTZ,
    closed_at             TIMESTAMPTZ,
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (parked_execution_id, parked_generation)
        REFERENCES elitea_runtime.execution_jobs (execution_id, generation) ON DELETE CASCADE,
    CONSTRAINT external_waits_card CHECK ((interrupt_key IS NULL) = (interrupt_id IS NULL)
                                          AND (interrupt_key IS NULL) = (armed_at IS NULL)),
    CONSTRAINT external_waits_decided CHECK (
        state NOT IN ('DECIDED', 'RESUMED')
        OR (result IS NOT NULL AND resumed_by IS NOT NULL AND decided_at IS NOT NULL AND interrupt_key IS NOT NULL)),
    CONSTRAINT external_waits_person CHECK ((resumed_by = 'person') = (resumed_by_user_id IS NOT NULL)),
    CONSTRAINT external_waits_closed CHECK (
        (state IN ('CANCELLED', 'FAILED', 'RESUMED')) = (closed_at IS NOT NULL)
        AND (state NOT IN ('CANCELLED', 'FAILED') OR end_reason IS NOT NULL)),
    CONSTRAINT external_waits_resumed CHECK ((state = 'RESUMED') = (wake_execution_id IS NOT NULL))
);

-- At most one open wait per response (A1.1, A1.5 "per response").
CREATE UNIQUE INDEX IF NOT EXISTS external_waits_one_open_per_response
    ON elitea_runtime.external_waits (root_response_id)
    WHERE state IN ('WAITING', 'DECIDED');

-- The project cap on parked runs (A1.5) and the suspension close (A1.6).
CREATE INDEX IF NOT EXISTS external_waits_open_by_project
    ON elitea_runtime.external_waits (project_id)
    WHERE state IN ('WAITING', 'DECIDED');

-- The poller reads the open waits of a target, and the timeout sweep the
-- waits past their deadline.
CREATE INDEX IF NOT EXISTS external_waits_waiting_target
    ON elitea_runtime.external_waits (target_id)
    WHERE state = 'WAITING';
CREATE INDEX IF NOT EXISTS external_waits_waiting_until
    ON elitea_runtime.external_waits (wait_until)
    WHERE state = 'WAITING';
-- FK support for job deletes (project deprovisioning).
CREATE INDEX IF NOT EXISTS external_waits_parked_execution
    ON elitea_runtime.external_waits (parked_execution_id, parked_generation);

COMMENT ON TABLE elitea_runtime.external_waits IS
    'One wait of a run on an external condition (ADR-0045 Amendment 1): the run parks with no worker and no model, Main polls and resumes it. No token and no check output text.';
COMMENT ON TABLE elitea_runtime.external_condition_targets IS
    'One outbound poll per provider, host, repository, commit and credential key, shared by every wait with that key (ADR-0045 Amendment 1, A1.4). Deleted when no wait is open.';
COMMENT ON TABLE elitea_runtime.external_condition_rate_budgets IS
    'The poller''s share of one credential''s hourly rate limit (ADR-0045 Amendment 1, A1.4): at most 10%, nothing under 20% remaining.';
