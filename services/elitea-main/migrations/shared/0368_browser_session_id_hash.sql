-- 0368_browser_session_id_hash.sql — a browser session is stored by the hash
-- of its cookie value (issue 2962, epic 2949).
--
-- BEFORE. elitea_auth.browser_sessions.id (shared 0117) WAS the cookie value:
-- the opaque identifier the `elitea_session` cookie carries after `s1.`. A
-- read of the table (a backup, a replica, a reporting role with too wide a
-- grant) therefore gave a live session cookie for every signed-in person.
--
-- AFTER. The row is found by id_hash, the SHA-256 of the identifier. The
-- identifier itself is not stored anywhere. The Form plane's session table
-- does the same (shared 0153, form_sessions.id_hash).
--
--   id_hash  bytea, 32 bytes: sha256 of the identifier string (the cookie
--            value without its `s1.` prefix). NOT NULL, UNIQUE. Every read,
--            touch, revocation, end mark and step-up of elitea-main finds
--            the row by it (internal/auth/browsersession/postgres.go).
--   id       stays the primary key, but as a RANDOM SURROGATE: 64 hex
--            characters from two gen_random_uuid() values, with no relation
--            to the cookie value. The lifecycle relay and the retention
--            sweep use it as a row key only. It is never a credential.
--
-- BACKFILL, in this file. Every existing row gets id_hash = sha256(id), and
-- then a new surrogate id. So a person signed in before the upgrade stays
-- signed in: the same cookie hashes to the same id_hash.
--
-- ROLLING UPGRADE. A replica of the previous release still writes the
-- plaintext id, and reads by it. The trigger below hashes and replaces an id
-- that arrives without an id_hash (an INSERT of the previous release) or that
-- an UPDATE changes, so no plaintext identifier is stored, whoever wrote the
-- row. A previous-release replica cannot find any session by id after this
-- file: every session read, touch and sign-out it serves finds no row, and a
-- sign-in it serves stores a row it can never read back. So sign-in through
-- an old pod fails until the rollout completes; keep the rollout short. No
-- session row and no data is lost.
--
-- ROLLBACK to the previous release after this file signs every person out
-- once, and needs two statements first (docs/upgrading, issue 2962): drop
-- the trigger and restore the id default. The previous release then writes
-- and reads plaintext ids again; the hashed rows match no cookie it reads.
--
-- LOCK. The file holds ACCESS EXCLUSIVE on browser_sessions from the first
-- ALTER to its commit (the ledgered runner is one transaction): one UPDATE of
-- every row, one NOT NULL scan and one unique index build. Every browser
-- request waits for it, briefly. lock_timeout (10s, as shared 0340) bounds
-- the wait for that lock, so the ALTER cannot queue behind a long
-- transaction and stall every browser request behind it. A migration that
-- times out fails with "canceling statement due to lock timeout", changes
-- nothing, and runs again at the next start; retry it at a quieter time.
--
-- Shared, not tenant (as 0117). No permission. Idempotent. No BEGIN/COMMIT:
-- the ledgered runner executes each file inside one transaction with its
-- ledger row (migrate/runner.go apply).

SELECT set_config('lock_timeout', '10s', true);

ALTER TABLE elitea_auth.browser_sessions
    ADD COLUMN IF NOT EXISTS id_hash bytea;

-- The surrogate. A new row of this release names id_hash only; the default
-- gives it an id with no relation to the cookie value.
ALTER TABLE elitea_auth.browser_sessions
    ALTER COLUMN id SET DEFAULT
        replace(gen_random_uuid()::text, '-', '') || replace(gen_random_uuid()::text, '-', '');

CREATE OR REPLACE FUNCTION elitea_auth.browser_session_hash_id() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.id_hash IS NULL THEN
            -- The previous release: the id is the cookie value.
            NEW.id_hash := sha256(convert_to(NEW.id, 'UTF8'));
            NEW.id := replace(gen_random_uuid()::text, '-', '') || replace(gen_random_uuid()::text, '-', '');
        END IF;
    ELSIF NEW.id IS DISTINCT FROM OLD.id AND NEW.id_hash IS NOT DISTINCT FROM OLD.id_hash THEN
        -- The previous release's step-up writes a new cookie value into id
        -- and knows no id_hash. A writer that sets id_hash itself (this
        -- release, and the backfill below) is left alone.
        NEW.id_hash := sha256(convert_to(NEW.id, 'UTF8'));
        NEW.id := replace(gen_random_uuid()::text, '-', '') || replace(gen_random_uuid()::text, '-', '');
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS browser_session_hash_id ON elitea_auth.browser_sessions;
CREATE TRIGGER browser_session_hash_id
    BEFORE INSERT OR UPDATE OF id ON elitea_auth.browser_sessions
    FOR EACH ROW EXECUTE FUNCTION elitea_auth.browser_session_hash_id();

-- The backfill. Only rows without a hash, so a re-run changes nothing. The
-- statement sets id_hash itself, so the trigger leaves the row alone.
UPDATE elitea_auth.browser_sessions
SET id_hash = sha256(convert_to(id, 'UTF8')),
    id = replace(gen_random_uuid()::text, '-', '') || replace(gen_random_uuid()::text, '-', '')
WHERE id_hash IS NULL;

ALTER TABLE elitea_auth.browser_sessions
    ALTER COLUMN id_hash SET NOT NULL;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'browser_sessions_id_hash_sha256'
          AND conrelid = 'elitea_auth.browser_sessions'::regclass
    ) THEN
        ALTER TABLE elitea_auth.browser_sessions
            ADD CONSTRAINT browser_sessions_id_hash_sha256 CHECK (octet_length(id_hash) = 32);
    END IF;
END
$$;

CREATE UNIQUE INDEX IF NOT EXISTS browser_sessions_id_hash_key
    ON elitea_auth.browser_sessions (id_hash);

COMMENT ON COLUMN elitea_auth.browser_sessions.id_hash IS
    'SHA-256 of the session identifier the elitea_session cookie carries (issue 2962). Every lookup uses it; the identifier is not stored.';
COMMENT ON COLUMN elitea_auth.browser_sessions.id IS
    'Random surrogate row key (shared 0368). Not the cookie value and not a credential.';
