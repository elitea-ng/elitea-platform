-- 0369_pat_secret_hash.sql — personal access tokens v2: a random secret,
-- stored as a hash (issue 2960, epic 2949).
--
-- BEFORE. A personal access token is an HS512 JWT over {uuid, expires}, and
-- auth_core__token stores the uuid in clear text. A read of the table and
-- the token signing key together give the bearer token of every live row.
--
-- AFTER, for every token that POST /api/v2/auth/token creates:
--
--   bearer       elitea_pat_<auth_core__token.id>_<43 characters: 32 random
--                bytes, unpadded base64url>. The id is a lookup key, not a
--                secret. The prefix lets secret scanners find a leaked token.
--   secret_hash  bytea, 32 bytes: SHA-256 of the 32 random bytes. The only
--                stored trace of the secret. The validator compares it in
--                constant time.
--   uuid         stays, as a NON-SECRET row key: the token routes
--                (GET and DELETE /api/v2/auth/token/{uuid}) and the token
--                list name a token by it. The legacy validator refuses a
--                JWT that names a row with a secret_hash, so a JWT rebuilt
--                from the row and the signing key does not authenticate.
--
-- EXISTING ROWS keep secret_hash NULL and keep working in the legacy format:
-- no backfill is possible, because no secret exists for them. Issue 2961
-- moves the internal issuers (actor, project system and callback tokens) to
-- the new format and adds the legacy-format sunset switch.
--
-- A replica of the previous release, during a rolling upgrade, does not know
-- the column: it inserts legacy rows (secret_hash NULL) and refuses a v2
-- bearer (it is no JWT). Both are the previous behaviour.
--
-- GUARD. The shared corpus also runs on databases without the auth_core
-- tables; there the file raises a notice and returns. No permission. No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

DO $$
BEGIN
    IF to_regclass('public.auth_core__token') IS NULL THEN
        RAISE NOTICE '0369: public.auth_core__token absent, no secret hash column to add';
        RETURN;
    END IF;

    ALTER TABLE public.auth_core__token
        ADD COLUMN IF NOT EXISTS secret_hash bytea;

    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                   WHERE conrelid = 'public.auth_core__token'::regclass
                     AND conname = 'auth_core__token_secret_hash_sha256') THEN
        ALTER TABLE public.auth_core__token
            ADD CONSTRAINT auth_core__token_secret_hash_sha256
            CHECK (secret_hash IS NULL OR octet_length(secret_hash) = 32);
    END IF;

    COMMENT ON COLUMN public.auth_core__token.secret_hash IS
        'SHA-256 of the random secret of a v2 personal access token (elitea_pat_<id>_<secret>, issue 2960). NULL for a legacy-format token.';
END
$$;
