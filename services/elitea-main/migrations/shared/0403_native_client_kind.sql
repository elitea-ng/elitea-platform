-- 0403_native_client_kind.sql — the `mcp` kind of a registered native client,
-- and the audience and scopes of its sign-in (ADR-0064 Amendment 1, M0.2,
-- issue 3811).
--
-- native_clients.kind
--     `app` (desktop, mobile, Pi: every client registered before this file) or
--     `mcp` (an agent client of an MCP endpoint). The kind never changes: a
--     change would move every live session of the client across the line
--     between the application API and the administration endpoint. The store
--     refuses the change; a client is deleted and registered again instead.
-- native_clients.metadata_document_url
--     the client ID metadata document of an `mcp` client, NULL for none. The
--     value is also an identity (a client can present it as its client_id), so
--     it is unique.
-- native_authorizations.resource, .scopes
-- native_sessions.resource, .scopes
--     the audience (RFC 8707: one absolute URI) and the scopes of an `mcp`
--     request and of the session it makes. NULL and {} for an `app`.
--
-- THE KIND OF A SESSION is `resource IS NOT NULL`: a client of the file layer
-- (NATIVE_CLIENTS_PATH) has no row to join, and the session must name what it
-- is without one. A session never carries scopes without an audience.
--
-- `resource` is free text on purpose. This file names no endpoint: which
-- audiences exist, and how long a session of each lives, is a table in
-- internal/nativeauth/resource.go. ADR-0064 Amendment 2 adds the project
-- MCP endpoints and the model gateway to that table with no change here.
--
-- revoke_reason gains `setting_off`: the endpoint of the session's audience was
-- switched off.
--
-- LOCKS. Each ALTER TABLE takes ACCESS EXCLUSIVE on its table until this file
-- commits. The added columns have constant defaults, so no row is rewritten
-- and there is no back-fill. Each new CHECK reads its table once.
-- The order is authorizations, sessions, clients. A code exchange locks its
-- authorization first and a refresh locks its session before it reads the
-- client, so this file waits for them while it holds nothing they need. A save
-- or a delete of a client can still cross it; the runner repeats a run that lost
-- a deadlock. lock_timeout (10s, as shared 0340) bounds the wait for the others.
--
-- No permission. IDEMPOTENT. No BEGIN/COMMIT: the ledgered runner wraps each
-- file in one transaction.

SELECT set_config('lock_timeout', '10s', true);

ALTER TABLE elitea_auth.native_authorizations
    ADD COLUMN IF NOT EXISTS resource text,
    ADD COLUMN IF NOT EXISTS scopes text[] NOT NULL DEFAULT '{}';

ALTER TABLE elitea_auth.native_authorizations
    DROP CONSTRAINT IF EXISTS native_authorizations_audience_check,
    ADD CONSTRAINT native_authorizations_audience_check CHECK (
        CASE WHEN resource IS NULL THEN cardinality(scopes) = 0
             ELSE octet_length(resource) BETWEEN 1 AND 512 AND cardinality(scopes) <= 64 END);

ALTER TABLE elitea_auth.native_sessions
    ADD COLUMN IF NOT EXISTS resource text,
    ADD COLUMN IF NOT EXISTS scopes text[] NOT NULL DEFAULT '{}';

ALTER TABLE elitea_auth.native_sessions
    DROP CONSTRAINT IF EXISTS native_sessions_audience_check,
    DROP CONSTRAINT IF EXISTS native_sessions_revoke_reason_check,
    ADD CONSTRAINT native_sessions_audience_check CHECK (
        CASE WHEN resource IS NULL THEN cardinality(scopes) = 0
             ELSE octet_length(resource) BETWEEN 1 AND 512 AND cardinality(scopes) <= 64 END),
    ADD CONSTRAINT native_sessions_revoke_reason_check CHECK (revoke_reason IN
        ('signed_out', 'user', 'admin', 'refresh_reuse', 'code_replay', 'user_deactivated',
         'client_disabled', 'client_removed', 'expired', 'setting_off'));

-- The revocation of every live session of one audience (`setting_off`).
CREATE INDEX IF NOT EXISTS native_sessions_audience_idx
    ON elitea_auth.native_sessions (id) WHERE revoked_at IS NULL AND resource IS NOT NULL;

ALTER TABLE elitea_auth.native_clients
    ADD COLUMN IF NOT EXISTS kind text NOT NULL DEFAULT 'app',
    ADD COLUMN IF NOT EXISTS metadata_document_url text;

ALTER TABLE elitea_auth.native_clients
    DROP CONSTRAINT IF EXISTS native_clients_kind_check,
    DROP CONSTRAINT IF EXISTS native_clients_metadata_document_url_check,
    ADD CONSTRAINT native_clients_kind_check CHECK (kind IN ('app', 'mcp')),
    ADD CONSTRAINT native_clients_metadata_document_url_check CHECK (
        metadata_document_url IS NULL
        OR (kind = 'mcp' AND metadata_document_url LIKE 'https://%'
            AND octet_length(metadata_document_url) <= 512));

CREATE UNIQUE INDEX IF NOT EXISTS native_clients_metadata_document_url_key
    ON elitea_auth.native_clients (metadata_document_url);
