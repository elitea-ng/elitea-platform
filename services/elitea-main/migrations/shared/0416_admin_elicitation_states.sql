-- 0416_admin_elicitation_states.sql — the state of an elicitation of the
-- administration MCP endpoint (ADR-0064 section 5, "Elicitation state"; story
-- M1.4, issue 3823).
--
-- A client of protocol version 2026-07-28 answers an elicitation with a new
-- request that repeats `requestState`. The endpoint is stateless, so that value
-- is an opaque random reference to a row here, and the row is what the retry is
-- held to: the plan, the approval where there is one, the person, the client,
-- its grant, the access token of the call that was answered with the
-- elicitation, and an expiry. The state itself says nothing; the decision is in
-- the row.
--
--   state_hash      SHA-256 of the reference. The reference is never stored.
--   approval_id     null until critical plans can be approved from a client.
--   access_token    a digest of the access token, never the token.
--   plan_digest     the content of the plan the person was asked about.
--   decision        what the client answered, once: a state is used one time.
--
-- The row belongs to the payload of the open plan, so every path that closes a
-- plan deletes its states in the same statement.
--
-- Additive and idempotent. A downgrade leaves the table unused. No BEGIN/COMMIT:
-- the ledgered runner wraps the file.

CREATE TABLE IF NOT EXISTS elitea_auth.admin_elicitation_states (
    state_hash   text        PRIMARY KEY CHECK (state_hash ~ '^[0-9a-f]{64}$'),
    plan_id      text        NOT NULL REFERENCES elitea_auth.admin_plan_payloads (plan_id) ON DELETE CASCADE,
    approval_id  text        CHECK (approval_id IS NULL OR length(approval_id) BETWEEN 1 AND 64),
    person_id    bigint      NOT NULL CHECK (person_id > 0),
    client_id    text        NOT NULL CHECK (length(client_id) BETWEEN 1 AND 128),
    token_id     text        NOT NULL CHECK (length(token_id) BETWEEN 1 AND 64),
    access_token text        NOT NULL CHECK (access_token ~ '^[0-9a-f]{64}$'),
    mode         text        NOT NULL CHECK (mode IN ('form', 'url')),
    plan_digest  text        NOT NULL CHECK (plan_digest ~ '^[0-9a-f]{64}$'),
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    decision     text        CHECK (decision IS NULL OR decision IN ('accept', 'decline', 'cancel')),
    decided_at   timestamptz,
    CONSTRAINT admin_elicitation_states_decided_check CHECK ((decision IS NULL) = (decided_at IS NULL))
);

CREATE INDEX IF NOT EXISTS admin_elicitation_states_plan_idx
    ON elitea_auth.admin_elicitation_states (plan_id);

COMMENT ON TABLE elitea_auth.admin_elicitation_states IS
    'ADR-0064 M1.4: one elicitation of an open plan and its single answer. The client holds an opaque reference; the row holds what it is bound to.';
