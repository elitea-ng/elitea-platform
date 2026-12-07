-- 0340_form_session_lifecycle.sql — Form sign-in, sign-out and expiry on the
-- Audit Trail (ADR-0058 E10.3b, issue 3290).
--
-- The session lifecycle relay (main.browser_session_audit, shared 0200)
-- read elitea_auth.browser_sessions only, which the OIDC and SAML planes and
-- the sealed sign-in write. The Form plane keeps its sessions in
-- elitea_auth.form_sessions (shared 0153, ref since 0266), and that table
-- had nothing the relay needs: no person outside the JSON record, no start
-- or end time, no audit marks, and an end was a DELETE. A Form sign-in,
-- sign-out or expiry therefore left no `session` row.
--
-- This file gives a Form session row what a browser session row has, so a
-- second arm of the same relay records it, with the same one-writer rule:
--
--   user_id           the person of an AUTHENTICATED row; NULL before the
--                     sign-in (the pre-login row a login begin creates) and
--                     for a row a previous release wrote. The relay records
--                     only rows that name a person.
--   created_at        when the session's sign-in happened. A rotation of the
--                     same session (Rotate, a re-entry of the password)
--                     keeps it, as it keeps `ref`. NULL for a row that was
--                     live before this file: its sign-in time is unknown.
--   ended_at          when the session stopped authenticating anybody: the
--   end_reason        sign-out (logout), a deactivation (revoked, in the
--                     deactivation's transaction, nativeauth) or the row's
--                     expires_at (absolute).
--                     The FIRST end wins. A sign-out stamps it, and sets
--                     expires_at to the same moment, instead of deleting the
--                     row, so every reader that filters on expires_at > now()
--                     (the store, the elevation checks) finds it absent
--                     exactly as it found a deleted row absent. The relay
--                     stamps an expiry when it finds the row past expires_at.
--   start_audited_at  the relay's marks, written in the transaction that
--   end_audited_at    writes the centry.audit_events row (lifecycle.go). An
--                     event is therefore written exactly once, and only
--                     after its change committed; a pass that fails leaves
--                     the row for the next one.
--
-- WHEN THE ROW GOES. The retention sweep (elitea-scheduler
-- authstateretention) deletes an expired row once it owes no event: a row
-- without a person, or one whose start and end are both marked. Until then
-- the row stays, however long the relay is down.
--
-- EXISTING ROWS. Every row's start is marked audited now: those sessions
-- started before the event existed, and a burst of back-dated
-- `session.start` events on the first pass would be noise. The person is
-- read from the record (the same `user_id` member the elevation checks
-- read), row by row, so a live session still records its sign-out or
-- expiry; a record that cannot be read leaves that row's user_id NULL, and
-- that session records no end.
-- A row already past expires_at is marked ended (absolute) and audited for
-- the same reason as its start.
--
-- CACHED PLANS. Only columns are added; no column a function or a prepared
-- statement reads changes type, and no reader selects `*` from this table,
-- so a running connection's cached plans stay valid (0336's header has the
-- case that is not). ADD COLUMN takes ACCESS EXCLUSIVE on the table for the
-- length of this file; the table holds one row per live browser session.
--
-- ROLLING UPGRADE. A replica of the previous release writes neither
-- user_id nor the marks: its sign-in has no start event and its sign-out
-- still deletes the row (no end event). The new release records every
-- change from the moment it serves the request.
--
-- Additive only. Idempotent. Tolerates a database without the table. No
-- BEGIN/COMMIT: the ledgered runner wraps the file.

DO $$
DECLARE
    candidate record;
    person    text;
    undecoded integer := 0;
BEGIN
    IF to_regclass('elitea_auth.form_sessions') IS NULL THEN
        RAISE NOTICE '0340: elitea_auth.form_sessions absent, no Form session lifecycle to add';
        RETURN;
    END IF;

    ALTER TABLE elitea_auth.form_sessions
        ADD COLUMN IF NOT EXISTS user_id bigint,
        ADD COLUMN IF NOT EXISTS created_at timestamptz,
        ADD COLUMN IF NOT EXISTS ended_at timestamptz,
        ADD COLUMN IF NOT EXISTS end_reason text,
        ADD COLUMN IF NOT EXISTS start_audited_at timestamptz,
        ADD COLUMN IF NOT EXISTS end_audited_at timestamptz;

    -- Added without a default so that existing rows read NULL (unknown), not
    -- the time of this migration; rows written from now on take the default.
    ALTER TABLE elitea_auth.form_sessions
        ALTER COLUMN created_at SET DEFAULT now();

    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'form_sessions_user_id_positive'
          AND conrelid = 'elitea_auth.form_sessions'::regclass
    ) THEN
        ALTER TABLE elitea_auth.form_sessions
            ADD CONSTRAINT form_sessions_user_id_positive CHECK (user_id IS NULL OR user_id > 0);
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'form_sessions_end_reason_known'
          AND conrelid = 'elitea_auth.form_sessions'::regclass
    ) THEN
        ALTER TABLE elitea_auth.form_sessions
            ADD CONSTRAINT form_sessions_end_reason_known CHECK (
                (ended_at IS NULL AND end_reason IS NULL)
                OR (ended_at IS NOT NULL
                    AND end_reason IN ('idle', 'absolute', 'logout', 'revoked'))
            );
    END IF;

    UPDATE elitea_auth.form_sessions
    SET start_audited_at = now()
    WHERE start_audited_at IS NULL;

    -- The person of each authenticated row, from its record, row by row: a
    -- record that does not decode keeps no person (that session records no
    -- end) and does not stop the others.
    FOR candidate IN
        SELECT id_hash, record FROM elitea_auth.form_sessions WHERE user_id IS NULL
    LOOP
        BEGIN
            person := convert_from(candidate.record, 'UTF8')::jsonb ->> 'user_id';
        EXCEPTION
            WHEN character_not_in_repertoire OR untranslatable_character
                 OR invalid_text_representation OR invalid_parameter_value THEN
                person := NULL;
                undecoded := undecoded + 1;
        END;
        IF person ~ '^[1-9][0-9]{0,17}$' THEN
            UPDATE elitea_auth.form_sessions SET user_id = person::bigint
            WHERE id_hash = candidate.id_hash;
        END IF;
    END LOOP;
    IF undecoded > 0 THEN
        RAISE NOTICE '0340: % Form session record(s) did not decode; those sessions record no end event', undecoded;
    END IF;

    -- Sessions that had already lapsed end here, quietly (as 0200 does for
    -- browser sessions): reporting them now would be a burst of stale
    -- `session.expire` events.
    UPDATE elitea_auth.form_sessions
    SET ended_at = expires_at, end_reason = 'absolute', end_audited_at = now()
    WHERE ended_at IS NULL
      AND expires_at <= now();

    COMMENT ON COLUMN elitea_auth.form_sessions.user_id IS
        'The person of an authenticated Form session (ADR-0058 E10.3b); NULL before the sign-in. What the session audit events name.';
    COMMENT ON COLUMN elitea_auth.form_sessions.created_at IS
        'When the Form sign-in happened; kept across a rotation of the same session. NULL for a session live before shared 0340.';
    COMMENT ON COLUMN elitea_auth.form_sessions.ended_at IS
        'When the Form session stopped authenticating: the sign-out, or expires_at once the relay finds it expired. The first end wins.';
    COMMENT ON COLUMN elitea_auth.form_sessions.start_audited_at IS
        'When main.browser_session_audit wrote this session''s session.start event (or the session predates the event).';
    COMMENT ON COLUMN elitea_auth.form_sessions.end_audited_at IS
        'When main.browser_session_audit wrote this session''s session.logout or session.expire event.';

    -- The relay's queue: authenticated rows that owe an event. It stays
    -- small: a row leaves it the moment its events are written.
    CREATE INDEX IF NOT EXISTS form_sessions_audit_owed
        ON elitea_auth.form_sessions (id_hash)
        WHERE user_id IS NOT NULL
          AND (start_audited_at IS NULL OR (ended_at IS NOT NULL AND end_audited_at IS NULL));
END
$$;
