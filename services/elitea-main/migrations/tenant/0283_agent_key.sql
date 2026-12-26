-- 0283_agent_key.sql — the stable identity of an agent inside a project
-- (ADR-0070 decision 2, issue 4562), and the lock that lets an apply of an
-- agent file keep a new webhook out while it checks (issue 4565).
--
-- applications."key"
--   Optional. 1 to 64 characters: lower-case letters, digits, "-" and "_".
--   Unique in the project (this schema) where it is set. An agent file names
--   the agent by this key, never by its name (not unique) or its GUID (new on
--   every import, fork and install). A copy of an agent has no key: no path
--   that makes a copy names the column, so the copy starts with NULL. A row
--   that has no key stays valid, and the index is partial, so any number of
--   agents can have none.
--
-- inbound_webhooks_lock_version
--   An apply of an agent file reads the live bindings of a draft and writes
--   the draft in one transaction with the version row locked FOR UPDATE. A
--   schedule and an old trigger have a foreign key to the version, so making
--   one takes FOR KEY SHARE on that row and waits for the apply. A webhook has
--   no foreign key, so this trigger takes the same lock when a row is made or
--   moved to another version. The webhook then either commits first, and the
--   apply sees it, or waits for the apply to end. The trigger changes no
--   value.
--
-- Additive and idempotent. No BEGIN/COMMIT. A fixture tenant without the
-- tables has nothing to alter.

SELECT set_config('lock_timeout', '5s', true);

DO $$
BEGIN
    IF to_regclass(quote_ident(current_schema()) || '.applications') IS NULL THEN
        RETURN;
    END IF;

    ALTER TABLE applications ADD COLUMN IF NOT EXISTS "key" varchar(64);

    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
         WHERE conrelid = to_regclass(quote_ident(current_schema()) || '.applications')
           AND conname = 'applications_key_format_check'
    ) THEN
        ALTER TABLE applications
            ADD CONSTRAINT applications_key_format_check
            CHECK ("key" IS NULL OR "key" ~ '^[a-z0-9_-]{1,64}$');
    END IF;

    CREATE UNIQUE INDEX IF NOT EXISTS applications_key_unique
        ON applications ("key") WHERE "key" IS NOT NULL;

    COMMENT ON COLUMN applications."key" IS
        'ADR-0070: the stable identity of the agent inside this project. NULL for an agent that has none and for every copy. Unique where set.';
END
$$;

CREATE OR REPLACE FUNCTION inbound_webhooks_lock_version() RETURNS trigger
LANGUAGE plpgsql AS $function$
BEGIN
    EXECUTE format('SELECT 1 FROM %I.application_versions WHERE id = $1 FOR KEY SHARE', TG_TABLE_SCHEMA)
        USING NEW.version_id;
    RETURN NEW;
END
$function$;

DO $$
BEGIN
    IF to_regclass(quote_ident(current_schema()) || '.inbound_webhooks') IS NULL
       OR to_regclass(quote_ident(current_schema()) || '.application_versions') IS NULL THEN
        RETURN;
    END IF;
    DROP TRIGGER IF EXISTS inbound_webhooks_lock_version ON inbound_webhooks;
    CREATE TRIGGER inbound_webhooks_lock_version
        BEFORE INSERT OR UPDATE OF version_id ON inbound_webhooks
        FOR EACH ROW EXECUTE FUNCTION inbound_webhooks_lock_version();
END
$$;
