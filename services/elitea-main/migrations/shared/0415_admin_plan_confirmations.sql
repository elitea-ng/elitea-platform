-- 0415_admin_plan_confirmations.sql — the person's confirmation of an agent's
-- plan (ADR-0064 section 5, "Confirmation"; story M1.2, issue 3821).
--
-- A plan that grants access, adds an outside endpoint or is dangerous is
-- applied by the client only after its person confirmed it. The confirmation is
-- a row here, never something the client says.
--
--   elitea_auth.admin_plan_payloads.target_name, people_reached,
--   projects_reached
--       What the person types to confirm, and how far the plan reaches (null is
--       unknown). With the payload and not in the record: a name can be a
--       person's address, and the payload is deleted when the plan closes.
--
--   elitea_auth.admin_plan_confirmations
--       At most one per open plan. It names the grant it counts for (the person,
--       the client and the token anchor of the plan) and the digest of what the
--       person confirmed: a plan whose content changed afterwards (a slot was
--       filled again) is not confirmed. `method` is where: `page` is Main's plan
--       page, `form` is a form the client answered, which counts for a dangerous
--       plan only. The reason goes on the audit rows of the steps.
--
-- The row belongs to the payload, so every path that closes a plan and deletes
-- its payload deletes the confirmation in the same statement.
--
-- Additive and idempotent. A downgrade leaves the table unused. No BEGIN/COMMIT:
-- the ledgered runner wraps the file.

ALTER TABLE elitea_auth.admin_plan_payloads
    ADD COLUMN IF NOT EXISTS target_name text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS people_reached integer,
    ADD COLUMN IF NOT EXISTS projects_reached integer;

ALTER TABLE elitea_auth.admin_plan_payloads
    DROP CONSTRAINT IF EXISTS admin_plan_payloads_target_check,
    ADD CONSTRAINT admin_plan_payloads_target_check CHECK (
        length(target_name) <= 200
        AND (people_reached IS NULL OR people_reached >= 0)
        AND (projects_reached IS NULL OR projects_reached >= 0));

CREATE TABLE IF NOT EXISTS elitea_auth.admin_plan_confirmations (
    plan_id      text        PRIMARY KEY REFERENCES elitea_auth.admin_plan_payloads (plan_id) ON DELETE CASCADE,
    person_id    bigint      NOT NULL CHECK (person_id > 0),
    client_id    text        NOT NULL CHECK (length(client_id) BETWEEN 1 AND 128),
    token_id     text        NOT NULL CHECK (length(token_id) BETWEEN 1 AND 64),
    method       text        NOT NULL CHECK (method IN ('page', 'form')),
    plan_digest  text        NOT NULL CHECK (plan_digest ~ '^[0-9a-f]{64}$'),
    reason_code  text        NOT NULL CHECK (length(reason_code) BETWEEN 1 AND 64),
    reason       text        NOT NULL DEFAULT '' CHECK (octet_length(reason) <= 2000),
    confirmed_at timestamptz NOT NULL DEFAULT now()
);

COMMENT ON TABLE elitea_auth.admin_plan_confirmations IS
    'ADR-0064 M1.2: the person confirmed this content of an open plan, for the grant that made it. Deleted with the plan payload.';
