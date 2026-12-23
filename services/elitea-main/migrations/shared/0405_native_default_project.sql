-- 0405_native_default_project.sql — the default project of a model endpoint
-- sign-in (ADR-0064 Amendment 2, A2.8, issue 4274).
--
-- native_authorizations.default_project_id, native_sessions.default_project_id
--     the project that the calls of an `mcp` session for the model endpoint are
--     billed to when the call names none (no X-Project-Id and no
--     OpenAI-Organization header). The person chooses it on the consent page
--     among the projects they belong to. NULL for every other session.
--
-- The column is a claim of the person at consent and is NOT trusted at a call:
-- the model endpoint reads the person's membership and the project's state
-- again on every call (internal/api/middleware/project.go) and refuses a
-- project that is no longer usable. A project id is an int4, as
-- centry.project.id. There is no foreign key: a deleted project must leave the
-- session refusing its calls, not make the delete fail or erase the session.
--
-- A default project exists only with an audience, and is positive.
--
-- LOCKS. Each ALTER TABLE takes ACCESS EXCLUSIVE until this file commits; the
-- column has no default, so no row is rewritten and nothing is back-filled.
-- The order is authorizations, then sessions, as in 0403. lock_timeout (10s)
-- bounds the wait.
--
-- No permission. IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps each
-- file in one transaction.

SELECT set_config('lock_timeout', '10s', true);

ALTER TABLE elitea_auth.native_authorizations
    ADD COLUMN IF NOT EXISTS default_project_id integer;

ALTER TABLE elitea_auth.native_authorizations
    DROP CONSTRAINT IF EXISTS native_authorizations_default_project_check,
    ADD CONSTRAINT native_authorizations_default_project_check CHECK (
        default_project_id IS NULL OR (default_project_id > 0 AND resource IS NOT NULL));

ALTER TABLE elitea_auth.native_sessions
    ADD COLUMN IF NOT EXISTS default_project_id integer;

ALTER TABLE elitea_auth.native_sessions
    DROP CONSTRAINT IF EXISTS native_sessions_default_project_check,
    ADD CONSTRAINT native_sessions_default_project_check CHECK (
        default_project_id IS NULL OR (default_project_id > 0 AND resource IS NOT NULL));
