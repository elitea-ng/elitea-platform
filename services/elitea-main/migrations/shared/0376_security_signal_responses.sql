-- 0376_security_signal_responses.sql — the automatic and manual responses
-- of the security signal rules that restrict a person (ADR-0058 decision 5,
-- stories E5.14a issue 2416 and E5.14b issue 2676).
--
--   elitea_runtime.security_signal_responses
--       One row per response; the row is the state, so a response survives
--       a restart. A response is active while ended_at is NULL. The engine
--       (internal/securitysignal/response) writes and ends them; nothing
--       else does.
--
--       kind               throttle_user (a rate_limit governance entry
--                          with scope.user_ids, ADR-0041 decision 4) or
--                          require_approval (every sensitive tool call of
--                          the person's runs needs an approval)
--       target_user_id     the restricted person while the account exists;
--                          the account delete ends the person's active
--                          responses and sets it NULL (securitysignal.Eraser)
--       cause              rule (a derived signal of a rule that binds the
--                          kind) or manual (an operator's action on a
--                          signal)
--       rule_id            the derived.* type of the rule; NULL for manual
--       cause_event_id     the event id of the signal that caused it: the
--                          derived signal, or the signal the operator acted
--                          on
--       cause_project_id   the ledger partition of that signal (0 is the
--                          platform): the response's signals go there
--       requests_per_min   the throttle's ceiling; NULL for require_approval
--       started_at, expires_at
--                          a response always ends by itself: expires_at is
--                          at most one day after started_at
--       ended_at, ended_by expiry (the sweep, ended_at = expires_at),
--                          operator (an early end), rule (the rule no
--                          longer binds the kind) or erasure (the account
--                          delete: the governance entry that names the
--                          person is deleted in the delete's transaction)
--       started_by_user_id, ended_by_user_id
--                          the operator of a manual start or an early end;
--                          the account delete sets them NULL
--       governance_id      the gateway.governance_config row the throttle
--                          wrote; the end deletes that row. No foreign key:
--                          the gateway schema may be absent from a corpus,
--                          and an entry deleted by hand must not block the
--                          end
--       end_failures       ends that failed and are retried by the sweep
--
--       At most one active response per kind and person (the partial
--       unique index): a second firing while one runs starts nothing. A
--       derived signal starts each kind at most once.
--
--   elitea_runtime.security_signal_response_evaluations
--       One row per derived signal the engine looked at: what it decided
--       (the outcome) and the kinds it started. A derived signal is
--       evaluated once. Kept 7 days.
--
--   elitea_runtime.security_signal_response_cursor
--       One row: the recorded_at of the newest derived ledger row the engine
--       has read. It starts at the migration's time, so the derived signals
--       stored before it are never evaluated.
--
--   elitea_runtime.security_signal_counters.server_origin
--       Whether every signal a member was counted from had origin server
--       (an AND over its signals: one client signal makes it false). A row
--       from before this migration is false: never trusted as server.
--
--   elitea_runtime.security_signal_rule_fires.server_member_count, threshold
--       Of the members a fire counted, those that are server_origin, and
--       the threshold the fire was made at. The engine starts a response
--       only when server_member_count reaches threshold: the threshold met
--       by origin:server signals alone, recounted from the stored members
--       rather than taken from a flag on the signal. NULL on a fire from
--       before this migration: no response.
--
--   elitea_runtime.security_signal_reviews
--       action also takes throttle_user (the manual action of E5.14a), and
--       response_id names the response it started.
--
-- No permission: security.signals.review is shared 0327's. No grant.
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_responses (
    id                 bigserial PRIMARY KEY,
    kind               text NOT NULL CHECK (kind IN ('throttle_user', 'require_approval')),
    target_user_id     bigint CHECK (target_user_id IS NULL OR target_user_id > 0),
    cause              text NOT NULL CHECK (cause IN ('rule', 'manual')),
    rule_id            text CHECK (rule_id IS NULL OR (length(rule_id) <= 128 AND rule_id ~ '^derived\.[a-z][a-z0-9_]*$')),
    cause_event_id     uuid NOT NULL,
    cause_project_id   bigint NOT NULL CHECK (cause_project_id >= 0),
    requests_per_min   integer CHECK (requests_per_min IS NULL OR requests_per_min BETWEEN 1 AND 60),
    started_at         timestamptz NOT NULL,
    expires_at         timestamptz NOT NULL,
    ended_at           timestamptz,
    ended_by           text CHECK (ended_by IS NULL OR ended_by IN ('expiry', 'operator', 'rule', 'erasure')),
    started_by_user_id bigint CHECK (started_by_user_id IS NULL OR started_by_user_id > 0),
    ended_by_user_id   bigint CHECK (ended_by_user_id IS NULL OR ended_by_user_id > 0),
    governance_id      uuid,
    end_failures       integer NOT NULL DEFAULT 0 CHECK (end_failures >= 0),
    CONSTRAINT security_signal_responses_bounded
        CHECK (expires_at > started_at AND expires_at <= started_at + interval '1 day'),
    CONSTRAINT security_signal_responses_ended
        CHECK ((ended_at IS NULL) = (ended_by IS NULL)),
    CONSTRAINT security_signal_responses_rule
        CHECK ((cause = 'rule') = (rule_id IS NOT NULL)),
    CONSTRAINT security_signal_responses_throttle
        CHECK ((kind = 'throttle_user') = (requests_per_min IS NOT NULL))
);

-- A derived signal starts a kind at most once (a manual start from the same
-- signal after the first ended is a new response).
CREATE UNIQUE INDEX IF NOT EXISTS security_signal_responses_rule_cause
    ON elitea_runtime.security_signal_responses (cause_event_id, kind)
    WHERE cause = 'rule';

-- One active response per kind and person.
CREATE UNIQUE INDEX IF NOT EXISTS security_signal_responses_active
    ON elitea_runtime.security_signal_responses (kind, target_user_id)
    WHERE ended_at IS NULL;

-- The sweep reads the active responses by their end.
CREATE INDEX IF NOT EXISTS security_signal_responses_expiry
    ON elitea_runtime.security_signal_responses (expires_at)
    WHERE ended_at IS NULL;

-- The approval policy reads a person's escalations; the list reads by start.
CREATE INDEX IF NOT EXISTS security_signal_responses_user
    ON elitea_runtime.security_signal_responses (target_user_id, kind, started_at);
CREATE INDEX IF NOT EXISTS security_signal_responses_started
    ON elitea_runtime.security_signal_responses (started_at DESC);

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_response_evaluations (
    derived_event_id uuid PRIMARY KEY,
    rule_id          text NOT NULL CHECK (length(rule_id) BETWEEN 1 AND 128),
    outcome          text NOT NULL CHECK (outcome IN (
                         'no_binding', 'notify_only', 'stale', 'no_subject', 'affected', 'client_origin',
                         'unverifiable', 'started', 'already_active', 'failed')),
    started_kinds    text[] NOT NULL DEFAULT '{}',
    evaluated_at     timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS security_signal_response_evaluations_at
    ON elitea_runtime.security_signal_response_evaluations (evaluated_at);

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_response_cursor (
    id          smallint PRIMARY KEY CHECK (id = 1),
    recorded_at timestamptz NOT NULL
);

INSERT INTO elitea_runtime.security_signal_response_cursor (id, recorded_at)
VALUES (1, clock_timestamp())
ON CONFLICT (id) DO NOTHING;

ALTER TABLE elitea_runtime.security_signal_counters
    ADD COLUMN IF NOT EXISTS server_origin boolean NOT NULL DEFAULT false;
ALTER TABLE elitea_runtime.security_signal_rule_fires
    ADD COLUMN IF NOT EXISTS server_member_count integer CHECK (server_member_count IS NULL OR server_member_count >= 0),
    ADD COLUMN IF NOT EXISTS threshold integer CHECK (threshold IS NULL OR threshold >= 1);

-- The manual throttle of E5.14a on the triage history (shared 0361). A
-- corpus without the reviews table skips this part.
DO $$
BEGIN
    IF to_regclass('elitea_runtime.security_signal_reviews') IS NULL THEN
        RAISE NOTICE '0376: security_signal_reviews absent, no throttle_user action to add';
        RETURN;
    END IF;
    ALTER TABLE elitea_runtime.security_signal_reviews
        ADD COLUMN IF NOT EXISTS response_id bigint;
    ALTER TABLE elitea_runtime.security_signal_reviews
        DROP CONSTRAINT IF EXISTS security_signal_reviews_action_check;
    ALTER TABLE elitea_runtime.security_signal_reviews
        ADD CONSTRAINT security_signal_reviews_action_check
        CHECK (action IS NULL OR action IN ('suspend_agent', 'open_user', 'false_positive', 'throttle_user'));
END
$$;
