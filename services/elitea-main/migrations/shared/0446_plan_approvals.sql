-- 0446_plan_approvals.sql — the approval of a critical plan from a client
-- (ADR-0064 section 5, "The approval page of a critical plan"; issues 3836 and
-- 3837).
--
-- A critical plan is applied from the client that made it only when its person
-- signed in again, now, on Main's own page, and approved THIS plan. One row is
-- one such request and, once the person signed in, one approval. The row is
-- never something the client says: the client calls apply_plan with its
-- standing token, and the step that takes the lease of the plan consumes the
-- row in the same transaction (one conditional UPDATE).
--
--   id                the approval; written on every audit row of the apply
--   plan_id           the plan (elitea_auth.admin_plans.id)
--   person_id         the person of the plan, of the browser session that
--                     approved and of the client's token
--   client_id         the registered native client that made the plan
--   token_id          the OAuth grant: the device session of the client (the
--                     `mcp`-kind elitea_auth.native_sessions anchor)
--   session_digest    the digest of the browser session that asked for the
--                     approval (never the cookie)
--   plan_digest       what the person saw: the digest of the plan over its
--                     steps, the server's own diff, the slot fingerprints and
--                     the state hash of every step. Any later change of a slot
--                     or of the state gives the plan another digest, and this
--                     row then matches nothing
--   flow_id           the fresh sign-in flow (elitea_auth.fresh_authentications)
--                     that proved the person is present
--   reason_code, reason, typed_name_ok
--                     what the person gave on the page; the reason goes on
--                     every audit row of the apply
--   requested_at      the start of the request. An authentication instant
--                     earlier than requested_at less 60 seconds is refused
--   authenticated_at  the authentication instant, as the provider stated it.
--                     NULL until the person signed in. One person's instant
--                     approves one plan only (unique)
--   expires_at        authenticated_at + 5 minutes; for a request that was not
--                     answered, the end of the time to sign in
--   consumed_at       set once, by the apply that took the lease
--
-- No foreign key on person_id: the shared corpus also runs where auth_core does
-- not exist; deleting a person removes their rows (approvals.EraseUsers). The
-- plan is a foreign key: the row goes with the plan.
-- Additive and idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

CREATE SCHEMA IF NOT EXISTS elitea_auth;

CREATE TABLE IF NOT EXISTS elitea_auth.plan_approvals (
    id               uuid        PRIMARY KEY,
    plan_id          text        NOT NULL REFERENCES elitea_auth.admin_plans (id) ON DELETE CASCADE,
    person_id        uuid        NOT NULL,
    client_id        text        NOT NULL,
    token_id         text        NOT NULL,
    session_digest   text        NOT NULL,
    plan_digest      text        NOT NULL,
    flow_id          uuid        NOT NULL,
    reason_code      text        NOT NULL,
    reason           text        NOT NULL DEFAULT '',
    requested_at     timestamptz NOT NULL,
    authenticated_at timestamptz,
    expires_at       timestamptz NOT NULL,
    consumed_at      timestamptz,
    CONSTRAINT plan_approvals_client_bounded CHECK (length(client_id) BETWEEN 1 AND 128),
    CONSTRAINT plan_approvals_token_bounded CHECK (length(token_id) BETWEEN 1 AND 64),
    CONSTRAINT plan_approvals_session_digest_shape CHECK (session_digest ~ '^[0-9a-f]{64}$'),
    CONSTRAINT plan_approvals_plan_digest_shape CHECK (plan_digest ~ '^[0-9a-f]{64}$'),
    CONSTRAINT plan_approvals_reason_bounded
        CHECK (length(reason_code) BETWEEN 1 AND 64 AND octet_length(reason) <= 2000),
    CONSTRAINT plan_approvals_state_shape
        CHECK (consumed_at IS NULL OR authenticated_at IS NOT NULL),
    -- The instant may be up to 60 seconds before the request (the clocks of an
    -- identity provider and of Main) and never after the approval expires.
    CONSTRAINT plan_approvals_instant_window
        CHECK (authenticated_at IS NULL
               OR (authenticated_at >= requested_at - interval '60 seconds'
                   AND expires_at = authenticated_at + interval '5 minutes'))
);

-- One authentication instant of one person approves at most one plan.
CREATE UNIQUE INDEX IF NOT EXISTS plan_approvals_instant_key
    ON elitea_auth.plan_approvals (person_id, authenticated_at)
    WHERE authenticated_at IS NOT NULL;

-- One sign-in flow belongs to one request.
CREATE UNIQUE INDEX IF NOT EXISTS plan_approvals_flow_key
    ON elitea_auth.plan_approvals (flow_id);

-- A plan has at most one request or approval that is still open.
CREATE UNIQUE INDEX IF NOT EXISTS plan_approvals_open_plan_key
    ON elitea_auth.plan_approvals (plan_id)
    WHERE consumed_at IS NULL;

CREATE INDEX IF NOT EXISTS plan_approvals_person_idx
    ON elitea_auth.plan_approvals (person_id);

CREATE INDEX IF NOT EXISTS plan_approvals_expiry_idx
    ON elitea_auth.plan_approvals (expires_at);

COMMENT ON TABLE elitea_auth.plan_approvals IS
    'ADR-0064 M3: a person signed in again and approved this content of a critical plan for the grant that made it. Consumed once, by the apply that takes the lease.';
