-- 0417_admin_plan_slots.sql — the credential slots of agent plans (ADR-0064
-- section 6, "Secrets"; story M1.4, issue 3824).
--
-- A plan step that needs a secret has a slot. The person of the plan fills it on
-- a page of Main; the value never goes through the client or the model. Until
-- the apply it is a STAGED ENTRY here:
--
--   sealed         AES-256-GCM under a key derived from the vault master key ring
--                  (internal/vaultseal), with the plan, the step, the person and
--                  the sealer as additional data: a row copied to another plan,
--                  step or person does not open. NULL once the step stored it.
--   sealer         which setting the value is for (the step kind names it).
--   is_reference   the entry names a secret that is in the vault already.
--   fingerprint    a truncated HMAC of the value. Its key is derived from the
--                  same ring and is in no table.
--
-- The entry belongs to the payload of the open plan, so EVERY path that closes a
-- plan (discard, expiry, the end of an apply, the switch, the sweep of the
-- scheduler) deletes it in the same statement.
--
-- admin_plan_slot_events is the outbox of the audit rows. The triggers write it,
-- so no path can stage, promote or delete an entry without a trace, the scheduler
-- and a cascade included. elitea-main turns each row into an audit row and
-- removes it. It holds the fingerprint and never the value.
--
-- No permission is added.

CREATE TABLE IF NOT EXISTS elitea_auth.admin_plan_slots (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    plan_id       text        NOT NULL REFERENCES elitea_auth.admin_plan_payloads (plan_id) ON DELETE CASCADE,
    step_index    integer     NOT NULL CHECK (step_index >= 0),
    person_id     bigint      NOT NULL CHECK (person_id > 0),
    sealer        text        NOT NULL CHECK (length(sealer) BETWEEN 1 AND 64),
    is_reference  boolean     NOT NULL DEFAULT false,
    sealed        bytea,
    fingerprint   text        NOT NULL CHECK (fingerprint ~ '^fp_[0-9a-f]{16}$'),
    created_at    timestamptz NOT NULL DEFAULT now(),
    promoted_at   timestamptz,
    CONSTRAINT admin_plan_slots_one_per_step UNIQUE (plan_id, step_index),
    -- A promoted entry keeps no value, and an entry that waits has one.
    CONSTRAINT admin_plan_slots_value_until_promoted CHECK ((sealed IS NULL) = (promoted_at IS NOT NULL))
);

CREATE TABLE IF NOT EXISTS elitea_auth.admin_plan_slot_events (
    id          bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event       text        NOT NULL CHECK (event IN ('staged', 'promoted', 'deleted')),
    plan_id     text        NOT NULL,
    step_index  integer     NOT NULL,
    person_id   bigint      NOT NULL,
    sealer      text        NOT NULL,
    fingerprint text        NOT NULL CHECK (fingerprint ~ '^fp_[0-9a-f]{16}$'),
    occurred_at timestamptz NOT NULL DEFAULT now()
);

CREATE OR REPLACE FUNCTION elitea_auth.admin_plan_slot_event() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    entry elitea_auth.admin_plan_slots;
    what  text;
BEGIN
    IF TG_OP = 'INSERT' THEN
        entry := NEW;
        what := 'staged';
    ELSIF TG_OP = 'UPDATE' THEN
        IF OLD.promoted_at IS NOT NULL OR NEW.promoted_at IS NULL THEN
            RETURN NULL;
        END IF;
        entry := NEW;
        what := 'promoted';
    ELSE
        -- A promoted entry is in its setting: what goes now is an empty row.
        IF OLD.promoted_at IS NOT NULL THEN
            RETURN NULL;
        END IF;
        entry := OLD;
        what := 'deleted';
    END IF;
    INSERT INTO elitea_auth.admin_plan_slot_events (event, plan_id, step_index, person_id, sealer, fingerprint)
    VALUES (what, entry.plan_id, entry.step_index, entry.person_id, entry.sealer, entry.fingerprint);
    RETURN NULL;
END
$$;

DROP TRIGGER IF EXISTS admin_plan_slots_event ON elitea_auth.admin_plan_slots;
CREATE TRIGGER admin_plan_slots_event
    AFTER INSERT OR UPDATE OR DELETE ON elitea_auth.admin_plan_slots
    FOR EACH ROW EXECUTE FUNCTION elitea_auth.admin_plan_slot_event();

COMMENT ON TABLE elitea_auth.admin_plan_slots IS
    'ADR-0064 M1.4: a secret that waits for the step of an open plan, sealed and bound to the plan, the step and the person. Deleted with the plan payload.';
COMMENT ON TABLE elitea_auth.admin_plan_slot_events IS
    'ADR-0064 M1.4: outbox of the audit rows of staged entries, written by the triggers of admin_plan_slots. Never a value.';
