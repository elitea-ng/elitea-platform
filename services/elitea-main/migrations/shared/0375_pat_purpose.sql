-- 0375_pat_purpose.sql — the platform's own personal access tokens say what
-- they were issued for, and the audit row of a warned legacy token says so
-- (issue 2961, epic 2949).
--
-- BEFORE. Four platform paths gave a worker, an internal MCP toolkit, a
-- scheduled run or a provider callback a bearer by SIGNING a stored row
-- again: the actor's auto-issued legacy token, the project system user's
-- `api` token, or a callback row. A read of auth_core__token together with
-- the signing key gave a working credential for each of them.
--
-- AFTER. Each of those paths mints a NEW token in the v2 format of shared
-- 0369 (a random secret, only its hash stored), with an expiry, and marks
-- the row with what it is for:
--
--   public.auth_core__token.purpose
--             text, NULL for a token a person created. Otherwise one of:
--               run             a token of the execution actor for one run:
--                               the worker's client token, or the bearer of
--                               an internal MCP toolkit of the run;
--               project_system  the client token of one scheduled run, for
--                               the project system identity;
--               callback        a provider callback token (DeepWiki,
--                               Inventory), bound to one project.
--             A CHECK requires a purpose row to be a v2 row with an expiry.
--
--   centry.audit_events.credential_format
--             text, NULL on every row except a request that a personal
--             access token in the legacy format authenticated while
--             ELITEA_PAT_LEGACY_FORMAT=warn: then 'legacy'. The column is
--             outside every canonical form of the audit chain (0206, 0276,
--             0336), so the chain of an existing row does not change. A
--             replica of the previous release writes NULL.
--
-- The column is not caller text: only the minting code writes it, and the
-- token routes never accept it. So the credential validator may read it
-- for the bounded `issuer` label of elitea.auth.pat.authentications, and
-- the token list, the expiry notices and the credential inventory may hide
-- these short-lived rows. The expired ones are deleted by the scheduler's
-- auth state sweep (the partial index below serves it).
--
-- EXISTING ROWS keep purpose NULL. No backfill: a legacy row has no
-- secret hash and nothing in it proves which path made it.
--
-- A replica of the previous release, during a rolling upgrade, does not
-- know the column. It writes no purpose, and lists the new rows as
-- ordinary tokens until the rollout completes.
--
-- Locking. ADD COLUMN with no default is a catalogue change on both tables,
-- and the index build reads a table of personal access tokens (thousands of
-- rows, not millions). Each holds its lock to the commit of this file. lock_timeout
-- (10s, as shared 0368) bounds the wait for it; on a timeout the file fails,
-- changes nothing, and runs again at the next start.
--
-- GUARD. The shared corpus also runs on databases without the auth_core
-- tables or without centry.audit_events; for each absent table the file
-- raises a notice and changes nothing there. No permission. No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

SELECT set_config('lock_timeout', '10s', true);

DO $$
BEGIN
    IF to_regclass('centry.audit_events') IS NULL THEN
        RAISE NOTICE '0375: centry.audit_events absent, no credential_format column to add';
    ELSE
        ALTER TABLE centry.audit_events
            ADD COLUMN IF NOT EXISTS credential_format text;
        COMMENT ON COLUMN centry.audit_events.credential_format IS
            'legacy when a legacy-format personal access token authenticated the request under ELITEA_PAT_LEGACY_FORMAT=warn (issue 2961); NULL otherwise. Not in the chain hash.';
    END IF;

    IF to_regclass('public.auth_core__token') IS NULL THEN
        RAISE NOTICE '0375: public.auth_core__token absent, no purpose column to add';
        RETURN;
    END IF;

    ALTER TABLE public.auth_core__token
        ADD COLUMN IF NOT EXISTS purpose text;

    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                   WHERE conrelid = 'public.auth_core__token'::regclass
                     AND conname = 'auth_core__token_purpose_check') THEN
        ALTER TABLE public.auth_core__token
            ADD CONSTRAINT auth_core__token_purpose_check
            CHECK (purpose IS NULL
                   OR (purpose IN ('run', 'project_system', 'callback')
                       AND secret_hash IS NOT NULL
                       AND expires IS NOT NULL));
    END IF;

    CREATE INDEX IF NOT EXISTS auth_core__token_purpose_expires
        ON public.auth_core__token (expires)
        WHERE purpose IS NOT NULL;

    COMMENT ON COLUMN public.auth_core__token.purpose IS
        'What the platform issued this token for (run, project_system, callback; issue 2961). NULL for a token a person created.';
END
$$;
