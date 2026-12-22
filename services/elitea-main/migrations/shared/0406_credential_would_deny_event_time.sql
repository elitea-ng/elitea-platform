-- 0406_credential_would_deny_event_time.sql — when the last audit event of a
-- would-deny group was written (ADR-0039 Amendment 2, A2.2; issue 4224).
--
-- The Audit only evaluation records one security audit decision event per
-- (project, agent version, toolkit, reason set) per 24 hours, and keeps the
-- aggregate row beside it. The aggregate row's last_seen moves with every
-- occurrence, so it cannot say when the last EVENT was written; this column
-- does. NULL means no event was written yet.
--
-- Additive and idempotent (the constraint swap is repeatable). The table stays EMPTY with the credential
-- governance flag off. No BEGIN/COMMIT: the ledgered runner wraps the file.
ALTER TABLE elitea_runtime.credential_would_deny
    ADD COLUMN IF NOT EXISTS last_event_at timestamptz NULL;

-- The reason_key check of 0404 uses the repetition {0,1023}, which the
-- database refuses (a repetition count is at most 255): every insert into the
-- table failed with "invalid regular expression". The same rule is stated
-- again with a length bound beside the pattern. A dropped constraint that was
-- never satisfiable removes no row.
ALTER TABLE elitea_runtime.credential_would_deny
    DROP CONSTRAINT IF EXISTS credential_would_deny_reason_key_check;
ALTER TABLE elitea_runtime.credential_would_deny
    ADD CONSTRAINT credential_would_deny_reason_key_check
    CHECK (char_length(reason_key) BETWEEN 1 AND 1024 AND reason_key ~ '^[a-z0-9][a-z0-9_.:,-]*$');
