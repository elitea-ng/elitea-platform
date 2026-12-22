-- 0396_end_of_inherit_tokens.sql — the end of `inherit` on personal access
-- tokens (ADR-0059 decision 7 and the amendment "the sunset is brought
-- forward"; story R4.2, issue 2548).
--
-- Shared 0265 gave auth_core__token.admin_access three values: none, scoped and
-- inherit. `inherit` kept an existing administrator's token working by giving
-- it its owner's whole administration set. It ends with this release: every
-- row that still says `inherit` becomes `none`, which holds no administration
-- permission. The owner chooses scopes again (admin_access `scoped`) where the
-- token needs administration rights.
--
-- THE CHECK CONSTRAINT IS KEPT AS IT IS (admin_access IN none, scoped,
-- inherit). During a rolling upgrade a replica of the previous release may
-- still write `inherit`; narrowing the constraint now would turn that write
-- into an error on a replica that cannot know why. This release refuses to
-- write `inherit` (the token handlers answer 400) and reads any row that still
-- says it as `none` (legacyrbac.AdministrationSet treats an unknown access
-- value as holding nothing), so a stray row never widens a token. A later
-- migration may narrow the constraint once no replica of the previous release
-- is left.
--
-- The notice to the owners of `inherit` tokens (R3.15b) has no purpose left. A
-- row of it that was queued and never sent is deleted from the outbox
-- (elitea_auth.admin_access_notices): it would announce an end that has
-- already happened. A row that was sent stays, as history; the sender ignores
-- any such row an older replica writes afterwards.
--
-- The column inherit_notice_delivered_at (shared 0278) stays: it is history of
-- notices already delivered, and a released migration is not edited.
--
-- GUARD. The shared corpus also runs on databases without the auth_core tables;
-- there the file raises a notice and returns. Idempotent: a second run finds no
-- `inherit` row. No BEGIN/COMMIT: the ledgered runner executes each file
-- inside one transaction with its ledger row.
DO $$
DECLARE
    ended bigint;
BEGIN
    IF to_regclass('public.auth_core__token') IS NULL THEN
        RAISE NOTICE '0396: public.auth_core__token absent, no inherit token to end';
        RETURN;
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_attribute
                   WHERE attrelid = 'public.auth_core__token'::regclass
                     AND attname = 'admin_access' AND attnum > 0 AND NOT attisdropped) THEN
        RAISE NOTICE '0396: admin_access absent, no inherit token to end';
        RETURN;
    END IF;

    UPDATE public.auth_core__token
    SET admin_access = 'none'
    WHERE admin_access = 'inherit';
    GET DIAGNOSTICS ended = ROW_COUNT;
    RAISE NOTICE '0396: % inherit token(s) ended (now none)', ended;

    IF to_regclass('elitea_auth.admin_access_notices') IS NOT NULL THEN
        DELETE FROM elitea_auth.admin_access_notices
        WHERE kind = 'inherit_token' AND sent_at IS NULL;
    END IF;
END
$$;
