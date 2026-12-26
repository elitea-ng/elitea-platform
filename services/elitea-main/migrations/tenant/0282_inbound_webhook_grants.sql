-- 0282_inbound_webhook_grants.sql: "run without asking" for an inbound webhook,
-- and delivery keys that live as long as the secret (ADR-0069 decision 14;
-- stories 10 and 11 of epic 4546, issues 4559 and 4560).
--
--   inbound_webhooks.keys_for_secret_life
--       The webhook keeps the replay key of each signed delivery for as long as
--       its current secret is valid, not for 72 hours. It is set when a grant
--       is created and it stays set: the secret that was made with the grant
--       still refuses an old body after the grant has lapsed.
--   pipeline_trigger_deliveries.retain_until
--       When the replay key of one delivery may be forgotten. NULL is the
--       usual rule: 72 hours after received_at. 'infinity' is "while the secret
--       is valid" (a rotation sets the end of its overlap, a regeneration sets
--       now), and a time is that time.
--   inbound_webhook_grants
--       One grant of "run without asking", keyed by what it binds (a webhook
--       today, a schedule later) and the id of it. It holds the named tools,
--       the digest of the tool set it was made for, the confirmations of the
--       owner, the expiry, its own limits and its state. Only one grant of a
--       binding is active at a time.
--   inbound_webhook_grant_usage
--       The counters of a grant for one period. The row of an hour holds the
--       runs started with the grant, the row of a day holds its uses. Each
--       increment is one conditional statement, so a limit holds when
--       deliveries arrive together.
--   inbound_webhook_project_settings
--       The project switch webhook_grants. Off by default: a grant can exist
--       only when the platform and the project both allow it.
--
-- version_id, owner_id and created_by are references to objects. THEY TAKE THE
-- TYPE THAT THE REFERENCED COLUMN HAS IN THIS DATABASE NOW, read from the
-- catalog (as 0277 and 0278 do): the switch to GUIDs runs once, and a migration
-- that runs after it finds the ids already uuid. Before the switch the type is
-- a number, the columns are listed in id_columns.json, and the switch converts
-- them. A type that is neither a number nor uuid stops the migration. No
-- foreign key: a revoked webhook and its grant stay as evidence.
--
-- IDEMPOTENT. No permission. No BEGIN/COMMIT.

SELECT set_config('lock_timeout', '5s', true);

ALTER TABLE inbound_webhooks
    ADD COLUMN IF NOT EXISTS keys_for_secret_life boolean NOT NULL DEFAULT false;

ALTER TABLE pipeline_trigger_deliveries
    ADD COLUMN IF NOT EXISTS retain_until timestamptz;

-- The two arms of the prune and of the re-claim each have an index: a key with
-- an end of its own (retain_until < now()), and a key with none (the 72-hour
-- rule, by received_at).
CREATE INDEX IF NOT EXISTS pipeline_trigger_deliveries_retain_idx
    ON pipeline_trigger_deliveries (retain_until)
    WHERE retain_until IS NOT NULL;
CREATE INDEX IF NOT EXISTS pipeline_trigger_deliveries_default_retention_idx
    ON pipeline_trigger_deliveries (received_at)
    WHERE retain_until IS NULL;

DO $$
DECLARE
    v_version_type text;
    v_user_type    text;
BEGIN
    SELECT format_type(a.atttypid, a.atttypmod) INTO v_version_type
      FROM pg_attribute AS a
     WHERE a.attrelid = to_regclass(quote_ident(current_schema()) || '.inbound_webhooks')
       AND a.attname = 'version_id' AND a.attnum > 0 AND NOT a.attisdropped;
    SELECT format_type(a.atttypid, a.atttypmod) INTO v_user_type
      FROM pg_attribute AS a
     WHERE a.attrelid = to_regclass(quote_ident(current_schema()) || '.inbound_webhooks')
       AND a.attname = 'owner_id' AND a.attnum > 0 AND NOT a.attisdropped;
    IF v_version_type IS NULL OR v_version_type NOT IN ('smallint', 'integer', 'bigint', 'uuid') THEN
        RAISE EXCEPTION '0282: inbound_webhooks.version_id has the type %, which is neither a number nor uuid', v_version_type;
    END IF;
    IF v_user_type IS NULL OR v_user_type NOT IN ('smallint', 'integer', 'bigint', 'uuid') THEN
        RAISE EXCEPTION '0282: inbound_webhooks.owner_id has the type %, which is neither a number nor uuid', v_user_type;
    END IF;

    EXECUTE format($sql$
        CREATE TABLE IF NOT EXISTS inbound_webhook_grants (
            id               uuid PRIMARY KEY,
            binding_kind     varchar(16) NOT NULL DEFAULT 'webhook',
            binding_id       uuid NOT NULL,
            version_id       %1$s NOT NULL,
            owner_id         %2$s NOT NULL,
            created_by       %2$s NOT NULL,
            tools            jsonb NOT NULL,
            tool_set_digest  varchar(64) NOT NULL,
            confirmations    jsonb NOT NULL DEFAULT '{}'::jsonb,
            state            varchar(16) NOT NULL DEFAULT 'active',
            lapse_reason     varchar(32),
            expires_at       timestamptz NOT NULL,
            secret_rotated_at timestamptz NOT NULL,
            max_runs_per_hour integer NOT NULL,
            max_uses_per_day  integer NOT NULL,
            max_spend_per_day numeric(18, 4) NOT NULL DEFAULT 0,
            created_at       timestamptz NOT NULL DEFAULT now(),
            renewed_at       timestamptz,
            ended_at         timestamptz,
            ended_by         %2$s,
            CONSTRAINT inbound_webhook_grants_id_v4_check
                CHECK (substring(id::text FROM 15 FOR 1) = '4'),
            CONSTRAINT inbound_webhook_grants_binding_kind_check
                CHECK (binding_kind IN ('webhook')),
            CONSTRAINT inbound_webhook_grants_state_check
                CHECK (state IN ('active', 'lapsed', 'withdrawn')),
            CONSTRAINT inbound_webhook_grants_end_check
                CHECK ((state = 'active') = (ended_at IS NULL)),
            CONSTRAINT inbound_webhook_grants_lapse_reason_check
                CHECK ((state = 'lapsed') = (lapse_reason IS NOT NULL)),
            CONSTRAINT inbound_webhook_grants_tools_check
                CHECK (jsonb_typeof(tools) = 'array' AND jsonb_array_length(tools) BETWEEN 1 AND 16),
            CONSTRAINT inbound_webhook_grants_limits_check
                CHECK (max_runs_per_hour > 0 AND max_uses_per_day > 0 AND max_spend_per_day >= 0)
        )$sql$, v_version_type, v_user_type);
END
$$;

-- One grant of a binding is active at a time. The ended ones stay as evidence.
CREATE UNIQUE INDEX IF NOT EXISTS inbound_webhook_grants_active_key
    ON inbound_webhook_grants (binding_kind, binding_id)
    WHERE state = 'active';

CREATE INDEX IF NOT EXISTS inbound_webhook_grants_binding_idx
    ON inbound_webhook_grants (binding_kind, binding_id, created_at DESC);

CREATE TABLE IF NOT EXISTS inbound_webhook_grant_usage (
    grant_id     uuid NOT NULL REFERENCES inbound_webhook_grants (id) ON DELETE CASCADE,
    period       varchar(8) NOT NULL,
    period_start timestamptz NOT NULL,
    runs         integer NOT NULL DEFAULT 0,
    uses         integer NOT NULL DEFAULT 0,
    -- The owner was told that the limit of this period stopped the grant.
    limit_notified boolean NOT NULL DEFAULT false,
    -- The owner was told the number of uses of this (finished) day.
    count_notified boolean NOT NULL DEFAULT false,
    PRIMARY KEY (grant_id, period, period_start),
    CONSTRAINT inbound_webhook_grant_usage_period_check CHECK (period IN ('hour', 'day')),
    CONSTRAINT inbound_webhook_grant_usage_count_check CHECK (runs >= 0 AND uses >= 0)
);

DO $$
DECLARE
    v_user_type text;
BEGIN
    SELECT format_type(a.atttypid, a.atttypmod) INTO v_user_type
      FROM pg_attribute AS a
     WHERE a.attrelid = to_regclass(quote_ident(current_schema()) || '.inbound_webhooks')
       AND a.attname = 'owner_id' AND a.attnum > 0 AND NOT a.attisdropped;
    IF v_user_type IS NULL OR v_user_type NOT IN ('smallint', 'integer', 'bigint', 'uuid') THEN
        RAISE EXCEPTION '0282: inbound_webhooks.owner_id has the type %, which is neither a number nor uuid', v_user_type;
    END IF;
    EXECUTE format($sql$
        CREATE TABLE IF NOT EXISTS inbound_webhook_project_settings (
            singleton     boolean PRIMARY KEY DEFAULT true,
            webhook_grants boolean NOT NULL DEFAULT false,
            updated_by    %1$s,
            updated_at    timestamptz NOT NULL DEFAULT now(),
            CONSTRAINT inbound_webhook_project_settings_singleton_check CHECK (singleton)
        )$sql$, v_user_type);
END
$$;

COMMENT ON TABLE inbound_webhook_grants IS
    'A grant of "run without asking" (ADR-0069 decision 14): the named tools of a webhook that run without a person, until it lapses, expires or is withdrawn. At most one is active for a binding.';
COMMENT ON COLUMN inbound_webhook_grants.secret_rotated_at IS
    'The rotated_at of the webhook secret the grant was made under. A secret with another rotated_at is a changed secret, and the grant lapses.';
COMMENT ON COLUMN inbound_webhook_grants.tool_set_digest IS
    'The digest of the tool set of the bound version when the grant was made (delegationgrant.GrantSet.Digest). Checked at each delivery.';
COMMENT ON COLUMN pipeline_trigger_deliveries.retain_until IS
    'When the replay key may be forgotten. NULL: 72 hours after received_at. infinity: while the current secret of the webhook is valid.';

-- The meaning of the owner column, in the form migrations/owner_column_meanings_test.go reads.
DO $$
DECLARE
    entry record;
BEGIN
    FOR entry IN
        SELECT *
          FROM (VALUES
            ('inbound_webhook_grants', 'owner_id',
             'USER id. The owner of the webhook when the grant was made; the grant lapses when the owner changes (ADR-0069).')
          ) AS meanings (table_name, column_name, meaning)
    LOOP
        EXECUTE format('COMMENT ON COLUMN %I.%I IS %L',
                       entry.table_name, entry.column_name, entry.meaning);
    END LOOP;
END
$$;
