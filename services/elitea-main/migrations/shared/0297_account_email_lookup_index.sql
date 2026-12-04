-- 0297_account_email_lookup_index.sql — an index for the case-insensitive
-- account lookup of security signal ingest (ADR-0058 decision 7, story
-- E0.4b, issue 2628).
--
-- Ingest keeps the account a sign-in attempt named only when it matches
-- exactly one existing account by email, ignoring case
-- (internal/securitysignal/author.go: lower(email) = lower($1)). The plain
-- index on auth_core__user(email) cannot serve lower(email), so without this
-- index every failed sign-in for an address that does not exist would scan
-- the whole account table inside the ingest transaction, and a burst of such
-- attempts would load the primary database.
--
-- auth_core__user is created by the bootstrap schema, not by this corpus
-- (see 0096 and 0111), so the index is created only where the table exists.
-- A plain CREATE INDEX: the ledgered runner applies every pending file in one
-- transaction, so CONCURRENTLY is impossible; the account table is small and
-- written only on sign-up, sign-in and provisioning. IF NOT EXISTS keeps the
-- file idempotent. No BEGIN/COMMIT: the ledgered runner wraps each file.
DO $$
BEGIN
    IF to_regclass('public.auth_core__user') IS NULL THEN
        RAISE NOTICE '0297: public.auth_core__user is absent, no index';
        RETURN;
    END IF;
    CREATE INDEX IF NOT EXISTS idx_auth_core_user_lower_email
        ON public.auth_core__user (lower(email));
END
$$;
