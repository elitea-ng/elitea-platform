-- 0434_notification_held_guid.sql — the hold test of a notification that takes
-- the project as a GUID (ADR-0068).
--
-- Shared 0325 made centry.notification_held(project bigint, user bigint). After
-- the switch the project of a notification is a uuid, and a legal hold names its
-- project by project_guid (shared 0432; project_id keeps the old number as
-- evidence). A call with a uuid finds no function, so the retention sweep of the
-- scheduler and the erasure of an account would stop on the first notification.
-- This adds the overload for a uuid; the number form stays for the days before
-- the switch and is not changed.
--
-- It also drops three indexes of centry.audit_events that shared 0345 dropped
-- before: a deployment that ran the first schema file again has them back.
--
-- Idempotent. No table, no permission.

CREATE OR REPLACE FUNCTION centry.notification_held(p_project uuid, p_user bigint)
RETURNS boolean LANGUAGE plpgsql STABLE AS $fn$
BEGIN
    IF to_regclass('elitea_runtime.legal_holds') IS NULL THEN
        RETURN false;
    END IF;
    RETURN EXISTS (
        SELECT 1 FROM elitea_runtime.legal_holds lh
         WHERE lh.released_at IS NULL
           AND (   (lh.scope = 'project' AND p_project IS NOT NULL AND lh.project_guid = p_project)
                OR (lh.scope = 'user' AND p_user IS NOT NULL AND lh.user_id = p_user)));
END
$fn$;

DROP INDEX IF EXISTS centry.ix_audit_events_project_id;
DROP INDEX IF EXISTS centry.ix_audit_events_user_id;
DROP INDEX IF EXISTS centry.ix_audit_events_model_name;
