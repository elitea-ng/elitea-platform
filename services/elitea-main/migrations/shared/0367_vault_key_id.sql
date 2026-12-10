-- 0367_vault_key_id.sql — the vault master key id of each wrapped project key
-- (issue 2956).
--
-- centry.secrets_key.data holds a project's Fernet key wrapped under the vault
-- master key. key_id names WHICH master key of the key ring wrapped it, so a
-- row stays readable while newer rows are wrapped under a newer key, and the
-- online re-wrap of issue 2957 can find the rows still on an old key.
--
-- NULL means the kid `legacy`: the one key every row was wrapped under before
-- the ring existed (SECRETS_MASTER_KEY). So no backfill is needed and none is
-- done; every existing row keeps decrypting with the key it decrypts with
-- today. elitea-main writes the active kid on every row it creates.
--
-- Catalogue change only: nullable, no default, no index, no CHECK (the kid
-- format is enforced by the key ring that writes it, and a CHECK here would
-- validate every row under the ALTER's lock).
--
-- Guarded: a database built without the legacy-era schema has no
-- centry.secrets_key, and this migration has nothing to say to it. 001_initial
-- declares the column too, so a fresh install has it before this file runs.
--
-- No BEGIN/COMMIT: the ledgered runner wraps each file.
DO $$
BEGIN
    IF to_regclass('centry.secrets_key') IS NULL THEN
        RETURN;
    END IF;
    ALTER TABLE centry.secrets_key ADD COLUMN IF NOT EXISTS key_id text;
    COMMENT ON COLUMN centry.secrets_key.key_id IS
        'Issue 2956: the vault master key id (kid) that wrapped data. NULL means the kid legacy, the single key of every row stored before the key ring.';
END
$$;
