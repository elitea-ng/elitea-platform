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
-- pending_owner_id and owner_change_requested_by are references to users that
-- are numbers until the switch (issue 4476); they are in id_columns.json. A
-- user that is removed leaves them empty. No foreign key, as for owner_id.
--
-- IDEMPOTENT. No permission. No BEGIN/COMMIT.

ALTER TABLE inbound_webhooks
    ADD COLUMN IF NOT EXISTS pending_owner_id            integer,
    ADD COLUMN IF NOT EXISTS owner_change_requested_by   integer,
    ADD COLUMN IF NOT EXISTS owner_change_requested_at   timestamptz,
    ADD COLUMN IF NOT EXISTS owner_change_previous_state varchar(24);

ALTER TABLE inbound_webhooks DROP CONSTRAINT IF EXISTS inbound_webhooks_owner_change_state_check;
ALTER TABLE inbound_webhooks
    ADD CONSTRAINT inbound_webhooks_owner_change_state_check
        CHECK (owner_change_previous_state IS NULL
               OR owner_change_previous_state IN ('active', 'paused', 'suspended'));
