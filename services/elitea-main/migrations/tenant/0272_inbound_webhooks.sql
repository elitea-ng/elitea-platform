-- 0272_inbound_webhooks.sql: inbound webhooks as a resource of their own, and
-- the list of what they received (ADR-0069 decision 1 and 9; story 1 of epic
-- 4546).
--
-- THE NAME. public.webhooks and public.webhook_deliveries are the OUTBOUND
-- webhooks (shared 0122): the platform calls a URL. These tables are the
-- inbound ones, so they are called inbound_webhooks and
-- inbound_webhook_deliveries.
--
-- WHAT IS NEW AGAINST pipeline_triggers (0133 and its successors).
--
--   * Several webhooks per version. The name is unique per version among the
--     webhooks that are not revoked.
--   * The id is a random uuid (version 4). It is the primary key and the whole
--     address, so there is no project number in it and nothing in it goes
--     stale at the switch to GUIDs. The shared table
--     elitea_runtime.inbound_webhook_directory (shared 0419) says which
--     project it belongs to.
--   * An owner. owner_id is the member whose authority and credentials a run
--     uses; created_by is who made the row.
--   * A state: active, paused, pending_acceptance, suspended, revoked.
--   * The secret of the previous rotation, valid until previous_valid_until.
--   * on_approval_required is stored here, so that two webhooks on one version
--     can differ. NULL means the platform default.
--
-- application_id and version_id are integers until the switch (issue 4476)
-- and are listed in id_columns.json. They carry NO foreign key on purpose: a
-- revoked webhook is evidence and stays when its version goes, and a webhook
-- whose version is gone is refused by the route as version_gone.
--
-- The secret is not in this table. Only the SHA-256 digests of the current and
-- the previous secret are. The plaintext is in the hidden bucket of the global
-- vault under the names in secret_name and previous_secret_name.
--
-- inbound_webhook_deliveries holds METADATA only: no body and no header apart
-- from the sender's own delivery id. Only a delivery that passed the
-- authentication is written.
--
-- Table names are unqualified: tenant migrations run with the search_path
-- pinned to the tenant schema.

CREATE TABLE IF NOT EXISTS inbound_webhooks (
    id                       uuid PRIMARY KEY,
    name                     varchar(128) NOT NULL,
    description              text NOT NULL DEFAULT '',
    application_id           integer NOT NULL,
    version_id               integer NOT NULL,
    target_kind              varchar(32) NOT NULL,
    target_conversation_uuid uuid,
    target_prompt            text,
    target_grant             jsonb,
    owner_id                 integer NOT NULL,
    state                    varchar(24) NOT NULL DEFAULT 'active',
    suspended_reason         varchar(32),
    auth_mode                varchar(32) NOT NULL DEFAULT 'token',
    provider                 varchar(32) NOT NULL DEFAULT 'custom',
    signature_header         varchar(128) NOT NULL DEFAULT '',
    secret_name              varchar(255) NOT NULL,
    secret_hash              bytea NOT NULL,
    previous_secret_name     varchar(255),
    previous_secret_hash     bytea,
    previous_valid_until     timestamptz,
    event_filter             text[],
    allow_variable_overrides boolean NOT NULL DEFAULT false,
    mandate_id               text,
    on_approval_required     varchar(24),
    max_in_flight            integer,
    max_per_window           integer,
    created_by               integer NOT NULL,
    created_at               timestamptz NOT NULL DEFAULT now(),
    rotated_at               timestamptz,
    revoked_at               timestamptz,
    revoked_by               integer,
    suspended_at             timestamptz,
    last_used_at             timestamptz,
    last_execution_id        varchar(64),

    CONSTRAINT inbound_webhooks_id_v4_check
        CHECK (substring(id::text FROM 15 FOR 1) = '4'),
    CONSTRAINT inbound_webhooks_name_check
        CHECK (char_length(btrim(name)) BETWEEN 1 AND 128),
    CONSTRAINT inbound_webhooks_target_kind_check
        CHECK (target_kind IN ('pipeline', 'agent', 'workspace_thread', 'external_condition_recheck')),
    CONSTRAINT inbound_webhooks_target_check
        CHECK (
            (target_kind = 'workspace_thread'
                AND target_conversation_uuid IS NOT NULL
                AND target_prompt IS NOT NULL
                AND char_length(target_prompt) BETWEEN 1 AND 32768)
            OR (target_kind <> 'workspace_thread'
                AND target_conversation_uuid IS NULL
                AND target_prompt IS NULL
                AND target_grant IS NULL)
        ),
    CONSTRAINT inbound_webhooks_state_check
        CHECK (state IN ('active', 'paused', 'pending_acceptance', 'suspended', 'revoked')),
    -- A row that is revoked says when, and a row that says when is revoked.
    CONSTRAINT inbound_webhooks_revoked_check
        CHECK ((state = 'revoked') = (revoked_at IS NOT NULL)),
    CONSTRAINT inbound_webhooks_suspended_check
        CHECK ((state = 'suspended') = (suspended_at IS NOT NULL)),
    CONSTRAINT inbound_webhooks_auth_mode_check
        CHECK (auth_mode IN ('token', 'hmac_sha256', 'standard_webhooks_hmac')),
    CONSTRAINT inbound_webhooks_provider_check
        CHECK (provider IN ('custom', 'github', 'gitlab')),
    -- A signature mode without a header to read it from is unusable.
    CONSTRAINT inbound_webhooks_signature_header_check
        CHECK (auth_mode = 'token' OR signature_header <> ''),
    CONSTRAINT inbound_webhooks_secret_hash_check
        CHECK (octet_length(secret_hash) = 32),
    CONSTRAINT inbound_webhooks_previous_secret_check
        CHECK (
            (previous_secret_hash IS NULL
                AND previous_secret_name IS NULL
                AND previous_valid_until IS NULL)
            OR (octet_length(previous_secret_hash) = 32
                AND previous_secret_name IS NOT NULL
                AND previous_valid_until IS NOT NULL)
        ),
    -- An empty filter would admit nothing; NULL is every event.
    CONSTRAINT inbound_webhooks_event_filter_check
        CHECK (event_filter IS NULL OR cardinality(event_filter) > 0),
    CONSTRAINT inbound_webhooks_on_approval_required_check
        CHECK (on_approval_required IS NULL OR on_approval_required IN ('fail', 'skip', 'notify_and_wait')),
    CONSTRAINT inbound_webhooks_limits_check
        CHECK ((max_in_flight IS NULL OR max_in_flight > 0)
           AND (max_per_window IS NULL OR max_per_window > 0))
);

-- The name of a webhook is unique per version. A revoked webhook stays as
-- evidence and does not hold its name.
CREATE UNIQUE INDEX IF NOT EXISTS inbound_webhooks_version_name_key
    ON inbound_webhooks (version_id, lower(name))
    WHERE revoked_at IS NULL;

CREATE INDEX IF NOT EXISTS inbound_webhooks_version_idx
    ON inbound_webhooks (version_id);

CREATE INDEX IF NOT EXISTS inbound_webhooks_owner_idx
    ON inbound_webhooks (owner_id);

CREATE TABLE IF NOT EXISTS inbound_webhook_deliveries (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    webhook_id         uuid NOT NULL REFERENCES inbound_webhooks (id) ON DELETE CASCADE,
    received_at        timestamptz NOT NULL DEFAULT now(),
    outcome            varchar(32) NOT NULL,
    http_status        smallint NOT NULL,
    event              varchar(128),
    sender_delivery_id varchar(128),
    body_bytes         integer NOT NULL DEFAULT 0,
    execution_id       varchar(64),
    signature_result   varchar(16) NOT NULL,

    CONSTRAINT inbound_webhook_deliveries_outcome_check
        CHECK (outcome IN ('accepted', 'duplicate', 'ignored', 'refused', 'refused_owner_access',
                           'too_many_runs', 'start_failed')),
    CONSTRAINT inbound_webhook_deliveries_signature_result_check
        CHECK (signature_result IN ('verified', 'not_signed')),
    CONSTRAINT inbound_webhook_deliveries_http_status_check
        CHECK (http_status BETWEEN 100 AND 599),
    CONSTRAINT inbound_webhook_deliveries_body_bytes_check
        CHECK (body_bytes >= 0)
);

CREATE INDEX IF NOT EXISTS inbound_webhook_deliveries_webhook_idx
    ON inbound_webhook_deliveries (webhook_id, received_at DESC, id DESC);

COMMENT ON TABLE inbound_webhooks IS
    'An inbound webhook (ADR-0069): a resource of its own with a uuid id that is also its address, an owner and a state. The row of a revoked webhook stays.';
COMMENT ON COLUMN inbound_webhooks.secret_hash IS
    'SHA-256 of the current secret. Compared in constant time so the inbound path never opens the vault.';
COMMENT ON TABLE inbound_webhook_deliveries IS
    'Metadata of the deliveries that passed authentication. No body, and no header but the sender''s own delivery id. The last 100 per webhook, kept 30 days.';

-- What the owner column holds, in the form of the table of meanings of 0128:
-- migrations/owner_column_meanings_test.go reads the (table, column) pairs.
DO $$
DECLARE
    entry record;
BEGIN
    FOR entry IN
        SELECT *
          FROM (VALUES
            ('inbound_webhooks', 'owner_id',
             'USER id. The member whose authority and credentials a run of the webhook uses. The run permission of this user is read on every delivery (ADR-0069).')
          ) AS meanings (table_name, column_name, meaning)
    LOOP
        EXECUTE format('COMMENT ON COLUMN %I.%I IS %L',
                       entry.table_name, entry.column_name, entry.meaning);
    END LOOP;
END
$$;
