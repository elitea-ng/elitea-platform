-- 0445_fresh_authentications.sql — the fresh sign-in primitive (ADR-0064 §4,
-- "Fresh sign-in support"; issue 3835).
--
-- One row is one request for a person to prove, now, that they are present.
-- The row is created by the caller (the approval page of a critical plan),
-- completed by a sign-in route of Main (OpenID Connect, SAML or the Form
-- password), and consumed once by the caller. It is NOT a browser session: no
-- row of browser_sessions is written, and no session cookie is set.
--
--   id               the flow; a random GUID that the caller puts in the
--                    address of the sign-in route
--   user_id          the person the flow was started for. The person who
--                    signs in must be this person
--   request_id       what the result is bound to (the caller's own request,
--                    for example a plan). Consuming asks for the same text
--   session_digest   the SHA-256 digest of the browser session that began the
--                    flow (never the cookie value). Every step of the flow,
--                    and the consuming, must come from that session
--   attempts         the password entries counted against this flow (Form)
--   method           oidc | saml | form
--   return_to        the path on Main's own origin that the browser returns to
--   status           pending -> authenticated | refused -> consumed
--   refusal          why a flow was refused (a short code, never text of a
--                    provider)
--   saml_request_id  the ID of the latest SAML authentication request of the
--                    flow; the response must answer it (InResponseTo)
--   started_at       the start of the request. An authentication instant
--                    earlier than started_at less 60 seconds is refused
--   expires_at       the end of the time to sign in
--   authenticated_at the authentication instant as the provider stated it
--                    (a password: the time of the entry), never after the
--                    time of completion
--   completed_at     when the sign-in was recorded
--   consumed_at      set once; the result cannot be read again
--
-- Every change is one UPDATE that names the state it expects, so a flow is
-- completed once and consumed once, also across replicas.
-- No foreign key on user_id: the shared corpus also runs where auth_core does
-- not exist. Rows are short lived: the routine main.fresh_sign_in_housekeeping
-- removes those a day past their end, and deleting a user removes theirs
-- (freshauth.EraseUsers). No BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '5s', true);

CREATE SCHEMA IF NOT EXISTS elitea_auth;

CREATE TABLE IF NOT EXISTS elitea_auth.fresh_authentications (
    id               uuid        PRIMARY KEY,
    user_id          uuid        NOT NULL,
    request_id       text        NOT NULL,
    session_digest   text        NOT NULL,
    attempts         integer     NOT NULL DEFAULT 0,
    method           text        NOT NULL,
    return_to        text        NOT NULL,
    status           text        NOT NULL DEFAULT 'pending',
    refusal          text,
    saml_request_id  text,
    started_at       timestamptz NOT NULL,
    expires_at       timestamptz NOT NULL,
    authenticated_at timestamptz,
    completed_at     timestamptz,
    consumed_at      timestamptz,
    CONSTRAINT fresh_authentications_request_bounded
        CHECK (length(request_id) BETWEEN 1 AND 128),
    CONSTRAINT fresh_authentications_return_bounded
        CHECK (length(return_to) BETWEEN 1 AND 512),
    CONSTRAINT fresh_authentications_session_digest_shape
        CHECK (session_digest ~ '^[0-9a-f]{64}$'),
    CONSTRAINT fresh_authentications_attempts_bounded
        CHECK (attempts >= 0),
    CONSTRAINT fresh_authentications_method_known
        CHECK (method IN ('oidc', 'saml', 'form')),
    CONSTRAINT fresh_authentications_status_known
        CHECK (status IN ('pending', 'authenticated', 'refused', 'consumed')),
    CONSTRAINT fresh_authentications_window
        CHECK (expires_at > started_at),
    CONSTRAINT fresh_authentications_state_shape
        CHECK (
            (status = 'pending'       AND authenticated_at IS NULL AND completed_at IS NULL AND consumed_at IS NULL AND refusal IS NULL)
         OR (status = 'authenticated' AND authenticated_at IS NOT NULL AND completed_at IS NOT NULL AND consumed_at IS NULL AND refusal IS NULL)
         OR (status = 'refused'       AND authenticated_at IS NULL AND consumed_at IS NULL AND refusal IS NOT NULL)
         OR (status = 'consumed'      AND authenticated_at IS NOT NULL AND completed_at IS NOT NULL AND consumed_at IS NOT NULL AND refusal IS NULL)
        )
);

-- One SAML authentication request belongs to one flow.
CREATE UNIQUE INDEX IF NOT EXISTS fresh_authentications_saml_request_key
    ON elitea_auth.fresh_authentications (saml_request_id)
    WHERE saml_request_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS fresh_authentications_expiry_idx
    ON elitea_auth.fresh_authentications (expires_at);

-- The open flows of one person are counted at every start.
CREATE INDEX IF NOT EXISTS fresh_authentications_user_idx
    ON elitea_auth.fresh_authentications (user_id, expires_at);

COMMENT ON TABLE elitea_auth.fresh_authentications IS
    'A request for a person to sign in again now (ADR-0064 fresh sign-in). Not a browser session. Completed once by a sign-in route, consumed once by the caller.';
