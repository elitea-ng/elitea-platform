-- 0366_access_history_access_review_index.sql — the index of the access
-- review exports in the Access history (GET /api/v2/admin/access/history,
-- kind access_review_export; ADR-0059 decision 8 "Reading it" and R4.3,
-- issue 3188).
--
-- Each run of the access review export (GET
-- /api/v2/admin/entitlements/access_review, issue 2549) writes one row of
-- centry.audit_events with entity_type 'access_review'. The history reads
-- those rows newest first, paged by keyset on (timestamp, id). They are a
-- very small part of a large table, so a partial index holds exactly them,
-- as 0292 does for the central override rows; without it a page walks the
-- whole trail.
--
-- Plain, not CONCURRENTLY: the runner applies the file in a transaction.
-- Building the index reads the whole table and holds back audit writes
-- meanwhile; an operator with a very large trail can create it CONCURRENTLY
-- under the same name before the upgrade, and this file then finds it.
--
-- Index only. Idempotent. Tolerates a database without centry.audit_events.
-- No BEGIN/COMMIT: the ledgered runner wraps the file.

DO $$
BEGIN
IF to_regclass('centry.audit_events') IS NULL THEN
    RAISE NOTICE '0366: centry.audit_events absent, no access review index';
    RETURN;
END IF;

CREATE INDEX IF NOT EXISTS audit_events_access_review_recent
    ON centry.audit_events (timestamp DESC, id DESC) WHERE entity_type = 'access_review';
END
$$;
