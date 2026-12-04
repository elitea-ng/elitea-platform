-- 0292_admin_access_history_indexes.sql — the indexes of the Access history
-- (GET /api/v2/admin/access/history; ADR-0059 decision 4 "What changes on
-- upgrade" and decision 8 "Reading it"; story R3.17, issue 2621).
--
-- The history reads three sources newest first, each paged by keyset on
-- (time, id):
--
--   centry.audit_events          only the rows with central_override (shared
--                                0268). They are a very small part of a large
--                                table, so a partial index holds exactly them;
--                                without it a page walks the whole trail.
--   elitea_auth.admin_role_grants   every role change, newest first (0260's
--                                index leads on user_id).
--   elitea_auth.admin_elevations    every elevation, newest request first.
--
-- Plain, not CONCURRENTLY: the runner applies the file in a transaction.
-- Building the audit index reads the whole table and holds back audit writes
-- meanwhile; an operator with a very large trail can create it CONCURRENTLY
-- under the same name before the upgrade, and this file then finds it.
--
-- Indexes only. Idempotent. Tolerates a database without centry.audit_events.
-- No BEGIN/COMMIT: the ledgered runner wraps the file.

DO $$
BEGIN
IF to_regclass('centry.audit_events') IS NULL THEN
    RAISE NOTICE '0292: centry.audit_events absent, no central override index';
    RETURN;
END IF;

CREATE INDEX IF NOT EXISTS audit_events_central_override_recent
    ON centry.audit_events (timestamp DESC, id DESC) WHERE central_override IS TRUE;
END
$$;

CREATE INDEX IF NOT EXISTS admin_role_grants_recent_idx
    ON elitea_auth.admin_role_grants (occurred_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS admin_elevations_requested_idx
    ON elitea_auth.admin_elevations (requested_at DESC, id DESC);
