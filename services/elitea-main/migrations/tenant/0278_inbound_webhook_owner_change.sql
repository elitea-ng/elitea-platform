-- 0278_inbound_webhook_owner_change.sql: the request to change the owner of a
-- webhook, while it waits for the new owner (ADR-0069 decision 7a; story 5 of
-- epic 4546, issue 4554).
--
--   pending_owner_id             the member who must accept. Set only while the
--                                state is pending_acceptance.
--   owner_change_requested_by    the administrator who asked.
--   owner_change_requested_at    when. The list shows how long the request has
--                                waited. A request does not expire by itself.
--   owner_change_previous_state  the state the webhook had when the request
--                                was made (active, paused or suspended). A
--                                decline or a cancel returns the webhook there
--                                when its owner still has access.
--
-- The state `pending_acceptance` is already in the state check of 0272.
-- pending_owner_id and owner_change_requested_by are references to users. THEY
-- TAKE THE TYPE THAT inbound_webhooks.owner_id HAS IN THIS DATABASE NOW, read
-- from the catalog: the switch to GUIDs (issue 4476, ADR-0068) runs once, and a
-- migration that runs after it finds the ids already uuid, with nothing left to
-- convert its columns. Before the switch the type is integer, the columns are
-- listed in id_columns.json, and the switch converts them with the others.
-- After it the type is uuid. A type that is neither a number nor uuid stops the
-- migration. A user that is removed leaves them empty. No foreign key, as for
-- owner_id.
--
-- IDEMPOTENT. No permission. No BEGIN/COMMIT.

DO $$
DECLARE
    v_user_type text;
BEGIN
    SELECT format_type(a.atttypid, a.atttypmod) INTO v_user_type
      FROM pg_attribute AS a
     WHERE a.attrelid = to_regclass(quote_ident(current_schema()) || '.inbound_webhooks')
       AND a.attname = 'owner_id' AND a.attnum > 0 AND NOT a.attisdropped;
    IF v_user_type IS NULL OR v_user_type NOT IN ('smallint', 'integer', 'bigint', 'uuid') THEN
        RAISE EXCEPTION '0278: inbound_webhooks.owner_id has the type %, which is neither a number nor uuid', v_user_type;
    END IF;
    EXECUTE format('ALTER TABLE inbound_webhooks ADD COLUMN IF NOT EXISTS pending_owner_id %s', v_user_type);
    EXECUTE format('ALTER TABLE inbound_webhooks ADD COLUMN IF NOT EXISTS owner_change_requested_by %s', v_user_type);
END
$$;

ALTER TABLE inbound_webhooks
    ADD COLUMN IF NOT EXISTS owner_change_requested_at   timestamptz,
    ADD COLUMN IF NOT EXISTS owner_change_previous_state varchar(24);

ALTER TABLE inbound_webhooks DROP CONSTRAINT IF EXISTS inbound_webhooks_owner_change_state_check;
ALTER TABLE inbound_webhooks
    ADD CONSTRAINT inbound_webhooks_owner_change_state_check
        CHECK (owner_change_previous_state IS NULL
               OR owner_change_previous_state IN ('active', 'paused', 'suspended'));
