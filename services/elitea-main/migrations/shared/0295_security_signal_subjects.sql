-- 0295_security_signal_subjects.sql — the subject surrogates of the security
-- signal ledger (ADR-0058 decision 7, story E0.3, issue 2327).
--
--   elitea_runtime.security_signal_subjects
--       One row per user that a signal has named: the user id and a random
--       surrogate (128 random bits, written as a uuid, never derived from
--       the user id). The ledger and its chain hold the surrogate only; this
--       row is the only link between a person and their signals. Erasure
--       deletes the row: the surrogate then resolves to nobody and the chain
--       still verifies, because the chain never covered the user id.
--
--       erasure_pending is set by user deletion while an active legal hold
--       of kind 'user' names the person (E0.7d1): the account is gone but
--       the row stays so the held signals remain findable for the hold. Such
--       a row resolves for nothing else, and no new signal may name it.
--
-- The mapping never changes once written: an UPDATE may change
-- erasure_pending only. No foreign key to the users table, which the auth
-- side owns (a user row is deleted before or after this one, in another
-- service's transaction).
--
-- The deployment HMAC key of the keyed digests is NOT stored here or in any
-- table (a mounted Secret of Main, E0.14).
--
-- Idempotent. No BEGIN/COMMIT: the ledgered runner wraps the file.

CREATE SCHEMA IF NOT EXISTS elitea_runtime;

CREATE TABLE IF NOT EXISTS elitea_runtime.security_signal_subjects (
    user_id         bigint PRIMARY KEY CHECK (user_id > 0),
    surrogate       uuid NOT NULL,
    erasure_pending boolean NOT NULL DEFAULT false,
    created_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT security_signal_subjects_surrogate_key UNIQUE (surrogate)
);

CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_subjects_mapping_immutable()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.user_id, NEW.surrogate, NEW.created_at)
       IS DISTINCT FROM (OLD.user_id, OLD.surrogate, OLD.created_at) THEN
        RAISE EXCEPTION 'a security signal subject mapping may not change'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS security_signal_subjects_mapping_immutable ON elitea_runtime.security_signal_subjects;
CREATE TRIGGER security_signal_subjects_mapping_immutable
    BEFORE UPDATE ON elitea_runtime.security_signal_subjects
    FOR EACH ROW EXECUTE FUNCTION elitea_runtime.security_signal_subjects_mapping_immutable();
